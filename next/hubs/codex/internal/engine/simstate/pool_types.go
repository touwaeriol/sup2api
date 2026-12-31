package simstate

import (
	"encoding/json"
	"maps"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
)

const (
	maxPoolRoutesPerMap        = 256
	maxEvictedSessionRoutes    = 64
	maxTurnIDMapEntries        = 256
	maxPoolStateBytes          = 48 * 1024
	evictedSessionRouteSlotIdx = -2
	evictedRouteRetentionMs    = int64(4 * time.Hour / time.Millisecond)
	minPoolUUIDv7Ms            = 946_684_800_000 // 2000-01-01T00:00:00Z floor for client UUIDv7 plausibility
	maxFutureUUIDv7Skew        = codexprim.MaxFutureUUIDv7SkewMs
	maxTurnPassthroughPastSkew = 60_000
	maxTurnPassthroughJitterMs = 250
)

// PoolConfig holds normalized session-pool and root-turn-pool dimensions.
type PoolConfig struct {
	SessionPoolSize int
	SessionTTL      time.Duration
	TurnPoolSize    int
	TurnTTL         time.Duration
}

// NormalizePoolConfig clamps pool settings to safe operational ranges.
// Negative sizes normalize to defaults; 0 disables the respective pool.
func NormalizePoolConfig(sessionSize, sessionTTLMins, turnSize, turnTTLMins int) PoolConfig {
	sSize := sessionSize
	switch {
	case sSize < 0:
		sSize = codexprim.DefaultSessionPoolSize
	case sSize > codexprim.MaxSessionPoolSize:
		sSize = codexprim.MaxSessionPoolSize
	}
	sMins := sessionTTLMins
	switch {
	case sMins <= 0:
		sMins = codexprim.DefaultSessionTTLMinutes
	case sMins < codexprim.MinSessionTTLMinutes:
		sMins = codexprim.MinSessionTTLMinutes
	case sMins > codexprim.MaxSessionTTLMinutes:
		sMins = codexprim.MaxSessionTTLMinutes
	}

	tSize := turnSize
	switch {
	case tSize < 0:
		tSize = codexprim.DefaultTurnPoolSize
	case tSize > codexprim.MaxTurnPoolSize:
		tSize = codexprim.MaxTurnPoolSize
	}
	tMins := turnTTLMins
	switch {
	case tMins <= 0:
		tMins = codexprim.DefaultTurnTTLMinutes
	case tMins < codexprim.MinTurnTTLMinutes:
		tMins = codexprim.MinTurnTTLMinutes
	case tMins > codexprim.MaxSessionTTLMinutes:
		tMins = codexprim.MaxSessionTTLMinutes
	}
	return PoolConfig{
		SessionPoolSize: sSize,
		SessionTTL:      time.Duration(sMins) * time.Minute,
		TurnPoolSize:    tSize,
		TurnTTL:         time.Duration(tMins) * time.Minute,
	}
}

// PoolDecision contains the resolved session, thread, and turn lineage produced by pool resolution.
type PoolDecision struct {
	SessionPooled         bool
	TurnPooled            bool
	ThreadID              string
	SessionID             string
	ParentThreadID        string
	BorrowedSubagent      string
	SubagentDepth         int
	OrphanSubagentDropped bool
	RootTurnID            string
	ParentTurnID          string
	TurnID                string
	SessionSlotNew        bool
	SessionReused         bool
	CollisionForked       bool
	ClaimedFirstTurn      bool
	MinWindowNumber       int
	LockedHistoryInit     string
	TurnSlotNew           bool
	TurnBorrowed          bool
	TurnIDMap             map[string]string
}

// LookupTurnID returns the rewritten effective turn_id for origTurnID when non-identity.
func (d PoolDecision) LookupTurnID(origTurnID string) (string, bool) {
	if len(d.TurnIDMap) == 0 {
		return "", false
	}
	v, ok := d.TurnIDMap[strings.ToLower(strings.TrimSpace(origTurnID))]
	return v, ok && v != ""
}

// SessionSlot represents one active root user session/thread slot in SessionSlotPool.
type SessionSlot struct {
	ID               string `json:"id"`
	BoundLogical     string `json:"bound_logical"`
	CreatedAtMs      int64  `json:"created_at_ms"`
	LastSeenAtMs     int64  `json:"seen_ms,omitempty"`
	IdleDeadlineMs   int64  `json:"idle_deadline_ms"`
	HardDeadlineMs   int64  `json:"hard_deadline_ms"`
	LastUsedSeq      uint64 `json:"last_used_seq"`
	FirstTurnClaimed bool   `json:"ft,omitempty"`
	InFlightUntilMs  int64  `json:"inf,omitempty"`
	ActiveTurnID     string `json:"act_turn,omitempty"`
	MaxWindowNumber  int    `json:"max_win,omitempty"`
	HistoryInit      string `json:"hist_init,omitempty"`
	TurnCount        int    `json:"tc,omitempty"`
	HasHistory       bool   `json:"hh,omitempty"`
}

// SessionRoute maps a logical conversation ID to a session slot (SlotIdx >= 0),
// a non-slot route (SlotIdx == -1), or an LRU-evicted 4h retained route (SlotIdx == -2).
type SessionRoute struct {
	SlotIdx          int    `json:"slot_idx"`
	ID               string `json:"id"`
	SeenAtMs         int64  `json:"seen_at_ms"`
	ExpiresAtMs      int64  `json:"expires_at_ms,omitempty"`
	FirstTurnClaimed bool   `json:"ft,omitempty"`
	MaxWindowNumber  int    `json:"max_win,omitempty"`
	HistoryInit      string `json:"hist_init,omitempty"`
	Depth            int    `json:"depth,omitempty"`
	TurnCount        int    `json:"tc,omitempty"`
	HasHistory       bool   `json:"hh,omitempty"`
}

// RootTurnSlot represents one fixed-window root_turn_id quota slot.
type RootTurnSlot struct {
	ID           string `json:"id"`
	OwnerSession string `json:"owner_session"`
	LastTurnID   string `json:"last_turn_id,omitempty"`
	CreatedAtMs  int64  `json:"created_at_ms"`
	LastSeenMs   int64  `json:"seen_ms,omitempty"`
	ExpiresAtMs  int64  `json:"expires_at_ms"`
	LastUsedSeq  uint64 `json:"last_used_seq"`
	IsHelper     bool   `json:"is_helper,omitempty"`
}

// RootTurnRoute maps an active logical turn key to its resolved root_turn_id and turn_id.
type RootTurnRoute struct {
	SlotIdx          int    `json:"slot_idx"`
	RootTurnID       string `json:"root_turn_id"`
	TurnID           string `json:"turn_id"`
	ParentTurnID     string `json:"parent_turn_id,omitempty"`
	ParentThreadID   string `json:"parent_thread_id,omitempty"`
	BorrowedSubagent string `json:"borrowed_subagent,omitempty"`
	ExpiresAtMs      int64  `json:"expires_at_ms"`
	SeenAtMs         int64  `json:"seen_at_ms"`
}

// RootLineageEntry remembers which root_turn_id slot owns a subagent tree.
type RootLineageEntry struct {
	SlotIdx     int    `json:"slot_idx"`
	RootTurnID  string `json:"root_turn_id"`
	ExpiresAtMs int64  `json:"expires_at_ms"`
	SeenAtMs    int64  `json:"seen_at_ms"`
}

// MappedTurnEntry records non-identity orig_turn_id -> effective_turn_id rewrites.
type MappedTurnEntry struct {
	TurnID      string `json:"turn_id"`
	RootTurnID  string `json:"root_turn_id,omitempty"`
	ExpiresAtMs int64  `json:"expires_at_ms"`
	SeenAtMs    int64  `json:"seen_at_ms"`
}

// AccountPoolState is the JSON document persisted at cli:pool:<acct_id> (TTL 12h).
type AccountPoolState struct {
	SessionSeq       uint64                  `json:"s_seq"`
	SessionLastTs    int64                   `json:"s_last_ts"`
	SessionSlots     []*SessionSlot          `json:"s_slots"`
	SessionRoutes    map[string]SessionRoute `json:"s_routes,omitempty"`
	ProbeThreadID    string                  `json:"p_thr,omitempty"`
	ProbeUpdatedAtMs int64                   `json:"p_ts,omitempty"`

	TurnSeq     uint64                      `json:"t_seq"`
	TurnLastTs  int64                       `json:"t_last_ts"`
	TurnSlots   []*RootTurnSlot             `json:"t_slots"`
	HelperTurn  *RootTurnSlot               `json:"h_turn,omitempty"`
	TurnRoutes  map[string]RootTurnRoute    `json:"t_routes,omitempty"`
	RootLineage map[string]RootLineageEntry `json:"t_lineage,omitempty"`
	TurnIDMap   map[string]MappedTurnEntry  `json:"t_map,omitempty"`
}

// Clone returns a deep copy of AccountPoolState.
func (s AccountPoolState) Clone() AccountPoolState {
	out := AccountPoolState{
		SessionSeq: s.SessionSeq, SessionLastTs: s.SessionLastTs,
		ProbeThreadID: s.ProbeThreadID, ProbeUpdatedAtMs: s.ProbeUpdatedAtMs,
		TurnSeq: s.TurnSeq, TurnLastTs: s.TurnLastTs,
	}
	if len(s.SessionSlots) > 0 {
		out.SessionSlots = make([]*SessionSlot, len(s.SessionSlots))
		for i, sl := range s.SessionSlots {
			if sl != nil {
				cp := *sl
				out.SessionSlots[i] = &cp
			}
		}
	}
	out.SessionRoutes = maps.Clone(s.SessionRoutes)
	if len(s.TurnSlots) > 0 {
		out.TurnSlots = make([]*RootTurnSlot, len(s.TurnSlots))
		for i, sl := range s.TurnSlots {
			if sl != nil {
				cp := *sl
				out.TurnSlots[i] = &cp
			}
		}
	}
	if s.HelperTurn != nil {
		cp := *s.HelperTurn
		out.HelperTurn = &cp
	}
	out.TurnRoutes = maps.Clone(s.TurnRoutes)
	out.RootLineage = maps.Clone(s.RootLineage)
	out.TurnIDMap = maps.Clone(s.TurnIDMap)
	return out
}

// MarshalBounded serializes AccountPoolState to JSON guaranteed <= 48 KiB.
func (s *AccountPoolState) MarshalBounded() []byte {
	for {
		b, err := json.Marshal(s)
		if err != nil {
			return []byte(`{}`)
		}
		if len(b) <= maxPoolStateBytes || !s.dropOneOldestRoute() {
			return b
		}
	}
}

func (s *AccountPoolState) dropOneOldestRoute() bool {
	return evictOneOldestRetainedSessionRoute(s.SessionRoutes) ||
		evictOldestBySeenAt(s.TurnRoutes, func(v RootTurnRoute) int64 { return v.SeenAtMs }) ||
		evictOldestBySeenAt(s.RootLineage, func(v RootLineageEntry) int64 { return v.SeenAtMs }) ||
		evictOldestBySeenAt(s.TurnIDMap, func(v MappedTurnEntry) int64 { return v.SeenAtMs }) ||
		evictOldestBySeenAt(s.SessionRoutes, func(v SessionRoute) int64 { return v.SeenAtMs })
}

// ParseCanonicalUUID strictly validates an exact 36-byte canonical RFC 9562 UUID.
func ParseCanonicalUUID(raw string) ([16]byte, byte, bool) {
	if len(raw) != 36 {
		return [16]byte{}, 0, false
	}
	return codexprim.ParseUUIDBytes(raw)
}

// IsCanonicalUUID reports whether raw is an exact 36-byte canonical RFC 9562 UUID.
func IsCanonicalUUID(raw string) bool {
	_, _, ok := ParseCanonicalUUID(raw)
	return ok
}

// IsPlausibleUUIDv7At reports whether raw is a canonical RFC 9562 UUIDv7 within 5m future skew.
func IsPlausibleUUIDv7At(raw string, nowMs int64) bool {
	ts, ok := codexprim.ExtractUUIDv7UnixMs(raw)
	if !ok || ts < minPoolUUIDv7Ms {
		return false
	}
	return nowMs < minPoolUUIDv7Ms || ts <= nowMs+maxFutureUUIDv7Skew
}

func isNonFutureUUIDv7At(raw string, nowMs int64) bool {
	ts, ok := codexprim.ExtractUUIDv7UnixMs(raw)
	if !ok || ts < minPoolUUIDv7Ms {
		return false
	}
	return nowMs < minPoolUUIDv7Ms || ts <= nowMs
}

func isTurnPassthroughUUIDv7At(raw string, nowMs int64) bool {
	ts, ok := codexprim.ExtractUUIDv7UnixMs(raw)
	if !ok || ts < minPoolUUIDv7Ms {
		return false
	}
	return nowMs < minPoolUUIDv7Ms || (ts >= nowMs-maxTurnPassthroughPastSkew && ts <= nowMs+maxTurnPassthroughJitterMs)
}

func clampTurnLastTs(curLastTs, turnIDTs, floorTs int64) int64 {
	return max(curLastTs, min(turnIDTs, floorTs))
}

// UUIDv7TimestampMs extracts the 48-bit Unix millisecond timestamp from a UUIDv7 string.
func UUIDv7TimestampMs(raw string) int64 {
	ts, _ := codexprim.ExtractUUIDv7UnixMs(raw)
	return ts
}

func plausibleUUIDv7TsAt(raw string, nowMs int64) int64 {
	if !IsPlausibleUUIDv7At(raw, nowMs) {
		return 0
	}
	return UUIDv7TimestampMs(raw)
}

// MintUUIDv7WithMinTs generates a fresh random RFC 9562 UUIDv7 with timestamp >= minTsMs.
func MintUUIDv7WithMinTs(minTsMs int64) string {
	return codexprim.NewUUIDv7At(max(minTsMs, minPoolUUIDv7Ms))
}

// MintDistinctUUIDv7 mints a UUIDv7 distinct from avoidID.
func MintDistinctUUIDv7(avoidID string, minTsMs int64) string {
	for {
		id := MintUUIDv7WithMinTs(minTsMs)
		if avoidID == "" || !strings.EqualFold(id, avoidID) {
			return id
		}
	}
}

// AlignUUIDv7MinTs ensures a canonical UUIDv7 has timestamp >= minTsMs.
func AlignUUIDv7MinTs(raw string, minTsMs int64) string {
	if minTsMs <= 0 {
		return raw
	}
	ts, ok := codexprim.ExtractUUIDv7UnixMs(raw)
	if !ok {
		return raw
	}
	if ts >= minTsMs {
		return strings.ToLower(strings.TrimSpace(raw))
	}
	if rewritten, ok := codexprim.RewriteUUIDv7Timestamp(raw, minTsMs); ok {
		return rewritten
	}
	return raw
}

func normalizeHistoryInit(raw string) string {
	switch norm := strings.ToLower(strings.TrimSpace(raw)); norm {
	case "new", "resumed", "forked", "cleared", "cold_resume", "warm_fork", "cold_fork", "supplied_history":
		return norm
	default:
		return ""
	}
}
