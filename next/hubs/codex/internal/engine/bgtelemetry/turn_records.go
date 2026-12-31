package bgtelemetry

import (
	"cmp"
	"strconv"
	"strings"
	"sync"
)

const (
	MaxActiveTurnRecords  = 4096
	ActiveTurnRecordTTLMs = 10 * 60 * 1000
)

type activeTurnRecord struct {
	AccountID          int64
	LogicalThreadID    string
	FinalThreadID      string
	SessionID          string
	TurnID             string
	WSPendingKey       string
	RootTurnID         string
	ParentTurnID       string
	ParentThreadID     string
	Model              string
	MultiAgentVersion  string
	ServiceTier        string
	Effort             string
	Summary            string
	ThreadSource       string
	RequestKind        string
	AuxHelper          bool
	Subagent           string
	MultiAgentTurnKind string
	IsSubagent         bool
	SubagentDepth      int
	IsPrewarm          bool
	IsFirstTurn        bool
	TelemetryEnabled   bool
	CallerScope        string
	WireAccessToken    string
	Auth               accountAuthSnapshot
	CreatedAtMs        int64
	prev               *activeTurnRecord
	activeTurnWireState
}

func (r *activeTurnRecord) zeroAll() {
	for cur := r; cur != nil; {
		next := cur.prev
		cur.prev = nil
		cur.WireAccessToken = ""
		cur.Auth.zero()
		cur = next
	}
}

func recString(r *activeTurnRecord, fn func(*activeTurnRecord) string) string {
	if r == nil {
		return ""
	}
	return fn(r)
}

func turnRecordKey(accountID int64, threadID, turnID string) string {
	return strconv.FormatInt(accountID, 10) + "|" + threadID + "|" + turnID
}

func turnMemoKey(accountID int64, turnID string) string {
	return strconv.FormatInt(accountID, 10) + "|" + turnID
}

// TurnRecordStore maintains bounded in-memory per-turn metadata, wire config memos,
// terminal dedup entries, and auth snapshots between request dispatch and stdout wire-observation ingestion.
type TurnRecordStore struct {
	mu      sync.Mutex
	turns   map[string]*activeTurnRecord
	memos   map[string]*turnWireMemo
	settled map[string]settledTurnEntry
}

// NewTurnRecordStore constructs an empty TurnRecordStore.
func NewTurnRecordStore() *TurnRecordStore {
	return &TurnRecordStore{
		turns:   make(map[string]*activeTurnRecord),
		memos:   make(map[string]*turnWireMemo),
		settled: make(map[string]settledTurnEntry),
	}
}

func (s *TurnRecordStore) deleteLocked(r *activeTurnRecord) {
	if r == nil {
		return
	}
	mThr := cmp.Or(r.LogicalThreadID, r.FinalThreadID)
	keys := [4]string{
		turnRecordKey(r.AccountID, mThr, r.TurnID),
		turnRecordKey(r.AccountID, r.FinalThreadID, r.TurnID),
		turnRecordKey(r.AccountID, mThr, ""),
		turnRecordKey(r.AccountID, r.FinalThreadID, ""),
	}
	for _, k := range keys {
		if s.turns[k] == r {
			delete(s.turns, k)
		}
	}
}

func (s *TurnRecordStore) purgeReplacedInPlaceLocked(rec *activeTurnRecord, metaThr string) {
	for _, old := range s.turns {
		if old == nil || old == rec || old.AccountID != rec.AccountID {
			continue
		}
		oldMeta := cmp.Or(old.LogicalThreadID, old.FinalThreadID)
		sameThread := (rec.FinalThreadID != "" && (old.FinalThreadID == rec.FinalThreadID || oldMeta == rec.FinalThreadID)) ||
			(metaThr != "" && (oldMeta == metaThr || old.FinalThreadID == metaThr))
		if !sameThread {
			continue
		}
		s.deleteLocked(old)
		old.zeroAll()
	}
}

func (s *TurnRecordStore) sweepMemosLocked(cutoff int64) {
	for k, m := range s.memos {
		if m.UpdatedAtMs < cutoff {
			delete(s.memos, k)
		}
	}
	if len(s.memos) > MaxActiveTurnRecords {
		clear(s.memos)
	}
}

// Store inserts rec, sweeping expired entries and capping map cardinality to MaxActiveTurnRecords.
func (s *TurnRecordStore) Store(rec *activeTurnRecord) {
	s.StoreWithMode(rec, false)
}

// StoreWithMode inserts rec and, when replaceInPlace is true, zeroes any prior
// synthetic handshake turn record at the same key instead of retaining rec.prev.
func (s *TurnRecordStore) StoreWithMode(rec *activeTurnRecord, replaceInPlace bool) {
	if rec == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.turns) >= MaxActiveTurnRecords/2 || len(s.memos) >= MaxActiveTurnRecords/2 || len(s.settled) >= MaxActiveTurnRecords/2 {
		cutoff := rec.CreatedAtMs - ActiveTurnRecordTTLMs
		for k, v := range s.turns {
			if v.CreatedAtMs < cutoff {
				v.zeroAll()
				delete(s.turns, k)
			}
		}
		s.sweepMemosLocked(cutoff)
		s.sweepSettledLocked(rec.CreatedAtMs - MaxPendingTurnIdleMs)
	}

	metaThr := cmp.Or(rec.LogicalThreadID, rec.FinalThreadID)
	if rec.AuxHelper && rec.FinalThreadID != "" {
		metaThr = rec.FinalThreadID
	}
	keysNeeded := 1
	if rec.TurnID != "" {
		keysNeeded++
		if rec.FinalThreadID != "" && rec.FinalThreadID != metaThr {
			keysNeeded++
		}
	}
	for len(s.turns) >= MaxActiveTurnRecords || len(s.turns)+keysNeeded > MaxActiveTurnRecords {
		if !s.evictOldestTurnRecordLocked() {
			break
		}
	}

	if rec.TurnID != "" {
		if memo := s.memos[turnMemoKey(rec.AccountID, rec.TurnID)]; memo != nil && !rec.AuxHelper {
			rec.activeTurnWireState.mergeFrom(memo.activeTurnWireState)
		}
		primaryKey := turnRecordKey(rec.AccountID, metaThr, rec.TurnID)
		old := s.turns[primaryKey]
		if replaceInPlace {
			s.purgeReplacedInPlaceLocked(rec, metaThr)
		} else {
			linkReplacedTurnRecord(rec, old)
		}
		s.turns[primaryKey] = rec
		if rec.FinalThreadID != "" && rec.FinalThreadID != metaThr {
			s.turns[turnRecordKey(rec.AccountID, rec.FinalThreadID, rec.TurnID)] = rec
		}
	}
	if !rec.AuxHelper || rec.FinalThreadID != "" {
		s.turns[turnRecordKey(rec.AccountID, metaThr, "")] = rec
	}
}

// DistinctCount returns the number of distinct activeTurnRecord instances currently stored.
func (s *TurnRecordStore) DistinctCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	seen := make(map[*activeTurnRecord]struct{}, len(s.turns))
	for _, r := range s.turns {
		if r != nil {
			seen[r] = struct{}{}
		}
	}
	return len(seen)
}

func (s *TurnRecordStore) evictOldestTurnRecordLocked() bool {
	var oldestKey string
	var oldestRec *activeTurnRecord
	for k, v := range s.turns {
		if oldestRec == nil || v.CreatedAtMs < oldestRec.CreatedAtMs {
			oldestKey, oldestRec = k, v
		}
	}
	if oldestRec == nil {
		return false
	}
	s.deleteLocked(oldestRec)
	delete(s.turns, oldestKey)
	oldestRec.zeroAll()
	return true
}

func linkReplacedTurnRecord(rec, old *activeTurnRecord) {
	if old == nil || old == rec {
		return
	}
	if rec.CreatedAtMs-old.CreatedAtMs >= 60_000 {
		old.zeroAll()
		return
	}
	if old.prev != nil {
		old.prev.zeroAll()
		old.prev = nil
	}
	rec.prev = old
}

func (s *TurnRecordStore) resolveLookupHitLocked(head *activeTurnRecord, consume, preferPrev, allowDelete bool) *activeTurnRecord {
	if head == nil {
		return nil
	}
	if preferPrev && head.prev != nil {
		target := head.prev
		out := target.snapshotLocked()
		if consume {
			head.prev = nil
			target.zeroAll()
		}
		return out
	}
	out := head.snapshotLocked()
	if consume && allowDelete {
		s.deleteLocked(head)
		head.zeroAll()
	}
	return out
}

// Lookup returns a private copy of the matching activeTurnRecord, optionally consuming the stored one on final
// turn_done. Request goroutines keep writing to stored records, so callers never get the stored pointer.
func (s *TurnRecordStore) Lookup(accountID int64, logicalThreadID, finalThreadID, turnID string, consume, preferPrev bool) *activeTurnRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	primaryThr := cmp.Or(logicalThreadID, finalThreadID)
	if turnID != "" {
		for _, thr := range []string{primaryThr, finalThreadID} {
			if thr == "" {
				continue
			}
			if r, ok := s.turns[turnRecordKey(accountID, thr, turnID)]; ok {
				return s.resolveLookupHitLocked(r, consume, preferPrev, true)
			}
		}
	}
	r := s.turns[turnRecordKey(accountID, primaryThr, "")]
	return s.resolveLookupHitLocked(r, consume, preferPrev, turnID == "" || (r != nil && r.TurnID == turnID))
}

// UpdateAuth atomically updates rec.Auth under the store mutex.
func (s *TurnRecordStore) UpdateAuth(rec *activeTurnRecord, auth accountAuthSnapshot) {
	if rec == nil {
		return
	}
	s.mu.Lock()
	if rec.TelemetryEnabled {
		rec.Auth = auth
	}
	s.mu.Unlock()
}

// SweepExpired zeroes and deletes turn records and memos older than ActiveTurnRecordTTLMs.
func (s *TurnRecordStore) SweepExpired(nowMs int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cutoff := nowMs - ActiveTurnRecordTTLMs
	for k, v := range s.turns {
		if v.CreatedAtMs < cutoff {
			v.zeroAll()
			delete(s.turns, k)
		}
	}
	s.sweepMemosLocked(cutoff)
	s.sweepSettledLocked(nowMs - MaxPendingTurnIdleMs)
}

// PurgeAccount zeroes and deletes all stored turn records and wire memos belonging to accountID.
func (s *TurnRecordStore) PurgeAccount(accountID int64) {
	if accountID <= 0 {
		return
	}
	prefix := strconv.FormatInt(accountID, 10) + "|"
	s.mu.Lock()
	for k, r := range s.turns {
		if (r != nil && r.AccountID == accountID) || strings.HasPrefix(k, prefix) {
			if r != nil {
				r.zeroAll()
			}
			delete(s.turns, k)
		}
	}
	for k := range s.memos {
		if strings.HasPrefix(k, prefix) {
			delete(s.memos, k)
		}
	}
	for k := range s.settled {
		if strings.HasPrefix(k, prefix) {
			delete(s.settled, k)
		}
	}
	s.mu.Unlock()
}
