package account

import (
	"context"
	"encoding/json"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

const (
	// AutoResetBroadcastTopic invalidates peer nodes' in-memory auto_reset L1 cache entries.
	AutoResetBroadcastTopic = "codex.auto_reset.v1"

	autoResetCacheTTL               = 3 * time.Second
	autoResetRemoteInflightCacheTTL = 250 * time.Millisecond
	autoResetBroadcastTimeout       = 2 * time.Second
	maxAutoResetCacheEntries        = 16384
)

type autoResetCacheEntry struct {
	rec       autoResetRecord
	present   bool
	checkedAt time.Time
	seq       uint64
}

type autoResetBroadcastMsg struct {
	AccountID int64  `json:"account_id"`
	Origin    string `json:"origin,omitempty"`
}

func (s *Service) isAutoResetEntryFreshLocked(id int64, entry autoResetCacheEntry, now time.Time) bool {
	if entry.checkedAt.IsZero() {
		return false
	}
	age := now.Sub(entry.checkedAt)
	if age < 0 {
		return false
	}
	ttl := autoResetCacheTTL
	if entry.present && entry.rec.activeInflight(now.Unix()) && s.resetFlights[id] == nil {
		ttl = autoResetRemoteInflightCacheTTL
	}
	return age < ttl
}

func (s *Service) putAutoResetCacheLocked(id int64, rec autoResetRecord, present bool, checkedAt time.Time) {
	if _, exists := s.resetCache[id]; !exists && len(s.resetCache) >= maxAutoResetCacheEntries {
		s.pruneAutoResetCacheLocked(checkedAt, maxAutoResetCacheEntries-1)
	}
	s.putAutoResetCacheNoPruneLocked(id, rec, present, checkedAt)
}

func (s *Service) putAutoResetCacheNoPruneLocked(id int64, rec autoResetRecord, present bool, checkedAt time.Time) {
	s.resetSeq++
	s.resetCache[id] = autoResetCacheEntry{
		rec:       rec,
		present:   present,
		checkedAt: checkedAt,
		seq:       s.resetSeq,
	}
}

func (s *Service) pruneAutoResetCacheLocked(now time.Time, maxKeep int) {
	pruned := false
	for id, e := range s.resetCache {
		if !s.isAutoResetEntryFreshLocked(id, e, now) {
			delete(s.resetCache, id)
			pruned = true
		}
	}
	if len(s.resetCache) > maxKeep {
		clear(s.resetCache)
		pruned = true
	}
	if pruned {
		s.resetEpoch++
	}
}

func (s *Service) setLocalResetState(id int64, rec autoResetRecord) {
	now := s.now()
	s.resetMu.Lock()
	s.putAutoResetCacheLocked(id, rec, true, now)
	s.resetMu.Unlock()
}

func (s *Service) clearLocalResetState(id int64) {
	now := s.now()
	s.resetMu.Lock()
	s.putAutoResetCacheLocked(id, autoResetRecord{}, false, now)
	s.resetMu.Unlock()
}

func (s *Service) clearLocalResetStateIfAttempt(id int64, attemptID string) {
	now := s.now()
	s.resetMu.Lock()
	if cur, ok := s.resetCache[id]; !ok || !cur.present || cur.rec.AttemptID == attemptID {
		s.putAutoResetCacheLocked(id, autoResetRecord{}, false, now)
	}
	s.resetMu.Unlock()
}

func (s *Service) clearLocalResetStateIfState(id int64, state string) {
	now := s.now()
	s.resetMu.Lock()
	if cur, ok := s.resetCache[id]; !ok || !cur.present || cur.rec.State == state {
		s.putAutoResetCacheLocked(id, autoResetRecord{}, false, now)
	}
	s.resetMu.Unlock()
}

func (s *Service) invalidateLocalResetState(id int64) {
	if s == nil || id <= 0 {
		return
	}
	now := s.now()
	s.resetMu.Lock()
	if _, ok := s.resetCache[id]; !ok && len(s.resetCache) >= maxAutoResetCacheEntries {
		s.pruneAutoResetCacheLocked(now, maxAutoResetCacheEntries-1)
	}
	s.resetSeq++
	s.resetCache[id] = autoResetCacheEntry{seq: s.resetSeq}
	s.resetMu.Unlock()
}

func (s *Service) publishAutoResetBroadcast(ctx context.Context, id int64) {
	if s == nil || id <= 0 {
		return
	}
	h := s.host()
	if h == nil {
		return
	}
	payload, err := json.Marshal(autoResetBroadcastMsg{
		AccountID: id,
		Origin:    s.instanceID,
	})
	if err != nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoResetBroadcastTimeout)
	defer cancel()
	_ = h.Publish(pctx, AutoResetBroadcastTopic, payload)
}

// HandleBroadcast invalidates an account's cached auto_reset L1 entry when a peer node mutates KV state.
func (s *Service) HandleBroadcast(_ context.Context, topic string, payload []byte) error {
	if s == nil || topic != AutoResetBroadcastTopic || len(payload) == 0 {
		return nil
	}
	var msg autoResetBroadcastMsg
	if err := json.Unmarshal(payload, &msg); err != nil {
		return err
	}
	if msg.AccountID <= 0 || (msg.Origin != "" && msg.Origin == s.instanceID) {
		return nil
	}
	s.invalidateLocalResetState(msg.AccountID)
	return nil
}

func (s *Service) applyFetchedAutoResetLocked(
	id int64,
	raw []byte,
	found, sameEpoch bool,
	beforeSeq uint64,
	fillNow time.Time,
) (autoResetRecord, bool) {
	var rec autoResetRecord
	present := found && len(raw) > 0 && json.Unmarshal(raw, &rec) == nil
	if sameEpoch && s.resetCache[id].seq == beforeSeq {
		s.putAutoResetCacheNoPruneLocked(id, rec, present, fillNow)
	} else if cur := s.resetCache[id]; !cur.checkedAt.IsZero() {
		rec, present = cur.rec, cur.present
	}
	return rec, present
}

func (s *Service) refreshAutoResetState(ctx context.Context, id int64) (autoResetRecord, bool) {
	if s == nil || id <= 0 {
		return autoResetRecord{}, false
	}
	s.resetMu.RLock()
	beforeEpoch := s.resetEpoch
	beforeSeq := s.resetCache[id].seq
	s.resetMu.RUnlock()

	if kv, err := s.kv(); err == nil && kv != nil {
		raw, found, kvErr := kv.Get(ctx, KVAutoResetNamespace, accountKey(id))
		if kvErr == nil {
			fillNow := s.now()
			s.resetMu.Lock()
			rec, present := s.applyFetchedAutoResetLocked(id, raw, found, s.resetEpoch == beforeEpoch, beforeSeq, fillNow)
			if len(s.resetCache) > maxAutoResetCacheEntries {
				s.pruneAutoResetCacheLocked(fillNow, maxAutoResetCacheEntries)
			}
			s.resetMu.Unlock()
			return rec, present
		}
	}
	s.resetMu.RLock()
	entry, ok := s.resetCache[id]
	s.resetMu.RUnlock()
	if ok && entry.present {
		return entry.rec, true
	}
	return autoResetRecord{}, false
}

func (s *Service) loadAutoResetStates(ctx context.Context, ids []int64) map[int64]autoResetRecord {
	out := make(map[int64]autoResetRecord, len(ids))
	if s == nil || len(ids) == 0 {
		return out
	}
	now := s.now()
	var missIDs []int64
	var missKeys []string
	var missSeqs []uint64
	s.resetMu.RLock()
	beforeEpoch := s.resetEpoch
	for _, id := range ids {
		entry, ok := s.resetCache[id]
		if ok && s.isAutoResetEntryFreshLocked(id, entry, now) {
			if entry.present {
				out[id] = entry.rec
			}
			continue
		}
		missIDs = append(missIDs, id)
		missKeys = append(missKeys, accountKey(id))
		missSeqs = append(missSeqs, entry.seq)
	}
	s.resetMu.RUnlock()
	if len(missIDs) == 0 {
		return out
	}

	if kv, err := s.kv(); err == nil && kv != nil {
		if vals, err := pluginsdk.KVGetMany(ctx, kv, KVAutoResetNamespace, missKeys); err == nil && len(vals) == len(missIDs) {
			fillNow := s.now()
			s.resetMu.Lock()
			sameEpoch := s.resetEpoch == beforeEpoch
			for i, v := range vals {
				id := missIDs[i]
				if rec, present := s.applyFetchedAutoResetLocked(id, v.Value, v.Found, sameEpoch, missSeqs[i], fillNow); present {
					out[id] = rec
				}
			}
			if len(s.resetCache) > maxAutoResetCacheEntries {
				s.pruneAutoResetCacheLocked(fillNow, maxAutoResetCacheEntries)
			}
			s.resetMu.Unlock()
			return out
		}
	}
	s.resetMu.RLock()
	for _, id := range missIDs {
		if entry, ok := s.resetCache[id]; ok && entry.present {
			out[id] = entry.rec
		}
	}
	s.resetMu.RUnlock()
	return out
}
