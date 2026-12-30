package simstate

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"sync"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/kvstore"
)

const maxTrackedProbeAccounts = 4096

type probeTurnClock struct {
	mu     sync.Mutex
	lastTs map[int64]int64
}

func (c *probeTurnClock) nextTs(accountID, minTsMs int64) int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lastTs == nil {
		c.lastTs = make(map[int64]int64)
	} else if len(c.lastTs) >= maxTrackedProbeAccounts {
		if _, ok := c.lastTs[accountID]; !ok {
			clear(c.lastTs)
		}
	}
	ts := max(minTsMs, c.lastTs[accountID]+1)
	c.lastTs[accountID] = ts
	return ts
}

func (s *AccountPoolState) hasLiveProbeThread(effNowMs, ttlMs int64) bool {
	if s.ProbeThreadID == "" || s.ProbeUpdatedAtMs <= 0 || !IsPlausibleUUIDv7At(s.ProbeThreadID, effNowMs) {
		return false
	}
	if ttlMs > 0 && effNowMs-s.ProbeUpdatedAtMs >= ttlMs {
		return false
	}
	return !s.sessionSlotOrRouteUsesID(s.ProbeThreadID)
}

func (s *AccountPoolState) allocateProbeThread(effNowMs int64) string {
	oldProbe := s.ProbeThreadID
	s.ProbeThreadID = ""
	thrTs := max(effNowMs, minPoolUUIDv7Ms)
	newProbe := s.mintUniqueThreadUUID(oldProbe, thrTs)
	s.ProbeThreadID = newProbe
	s.ProbeUpdatedAtMs = effNowMs
	s.SessionSeq++
	return newProbe
}

func (m *Manager) resolveReadOnlyProbeLineage(ctx context.Context, accountID, nowMs int64, pCfg PoolConfig) PoolDecision {
	effNowMs := nowMs
	if effNowMs < minPoolUUIDv7Ms {
		effNowMs = codexprim.FallbackEpoch2026Ms
	}
	ttlMs := pCfg.SessionTTL.Milliseconds()
	var probeThr string
	var slotNew, reused bool
	if accountID > 0 {
		probeThr, slotNew, reused = m.resolveAccountProbeThread(ctx, accountID, effNowMs, ttlMs)
	}

	minTurnTs := max(effNowMs, UUIDv7TimestampMs(probeThr)+1, minPoolUUIDv7Ms+1)
	turnTs := m.probeClock.nextTs(accountID, minTurnTs)
	if probeThr == "" {
		thrTs := max(min(effNowMs, turnTs-1), minPoolUUIDv7Ms)
		probeThr, slotNew = MintUUIDv7WithMinTs(thrTs), true
	}
	probeTurn := MintDistinctUUIDv7(probeThr, turnTs)
	return PoolDecision{
		SessionPooled:  pCfg.SessionPoolSize > 0,
		TurnPooled:     pCfg.TurnPoolSize > 0,
		ThreadID:       probeThr,
		SessionID:      probeThr,
		TurnID:         probeTurn,
		RootTurnID:     probeTurn,
		SessionSlotNew: slotNew,
		SessionReused:  reused,
	}
}

func (m *Manager) resolveAccountProbeThread(ctx context.Context, accountID, effNowMs, ttlMs int64) (probeThr string, slotNew, reused bool) {
	kPool := KeyPool(accountID)
	raw, ok := m.store.PeekL1(kPool)
	if !ok {
		raw, _ = m.store.GetFresh(ctx, kPool, TTLPool)
	}
	var ps AccountPoolState
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &ps)
	}
	if ps.hasLiveProbeThread(effNowMs, ttlMs) {
		return ps.ProbeThreadID, false, true
	}
	if m.store.Host() == nil || m.store.Host().KV() == nil {
		thr := ps.allocateProbeThread(effNowMs)
		m.store.PutL1AndClearDirty(kPool, ps.MarshalBounded(), TTLPool)
		return thr, true, false
	}
	committed, _, _ := kvstore.CASUpdateJSON(ctx, m.store, kPool, TTLPool, kvstore.CASOptions[AccountPoolState]{
		InitialKnown:     len(raw) > 0,
		InitialRaw:       raw,
		BroadcastEvent:   BroadcastEventPoolSlotAssigned,
		BroadcastAcctID:  accountID,
		Marshal:          func(p *AccountPoolState) ([]byte, error) { return p.MarshalBounded(), nil },
		BroadcastPayload: func(p *AccountPoolState) []byte { return p.MarshalBounded() },
	}, func(p *AccountPoolState, _ bool) (bool, error) {
		if p.hasLiveProbeThread(effNowMs, ttlMs) {
			probeThr, slotNew, reused = p.ProbeThreadID, false, true
			return false, nil
		}
		probeThr, slotNew, reused = p.allocateProbeThread(effNowMs), true, false
		return true, nil
	})
	if probeThr == "" && committed.ProbeThreadID != "" {
		probeThr, reused = committed.ProbeThreadID, true
	}
	return probeThr, slotNew, reused
}

// ClearIdleSessionSlots clears pooled SessionSlots idle at or before idleCutoffMs and not in flight.
func (s *AccountPoolState) ClearIdleSessionSlots(idleCutoffMs, nowMs int64) bool {
	changed, hasRemaining := false, false
	forceReset := idleCutoffMs == math.MaxInt64
	for i, sl := range s.SessionSlots {
		if sl == nil {
			continue
		}
		if max(sl.LastSeenAtMs, sl.CreatedAtMs) <= idleCutoffMs && nowMs >= sl.InFlightUntilMs {
			s.SessionSlots[i], changed = nil, true
			if !forceReset {
				s.demoteSlotToRetainedRoute(i, sl, "", max(sl.LastSeenAtMs, sl.CreatedAtMs), nowMs)
			}
		} else {
			hasRemaining = true
		}
	}
	if !hasRemaining && len(s.SessionSlots) > 0 {
		s.SessionSlots, changed = nil, true
	}
	for k, r := range s.SessionRoutes {
		if r.SlotIdx < 0 {
			if forceReset || (nowMs > 0 && nowMs >= r.ExpiresAtMs) {
				delete(s.SessionRoutes, k)
				changed = true
			}
			continue
		}
		if r.SlotIdx >= len(s.SessionSlots) || s.SessionSlots[r.SlotIdx] == nil || s.SessionSlots[r.SlotIdx].ID != r.ID {
			delete(s.SessionRoutes, k)
			changed = true
		}
	}
	if forceReset && (s.ProbeThreadID != "" || s.ProbeUpdatedAtMs != 0) {
		s.ProbeThreadID, s.ProbeUpdatedAtMs, changed = "", 0, true
	}
	return changed
}

// RollbackPoolFirstTurn rolls back FirstTurnClaimed on transport failure before reaching upstream.
func (m *Manager) RollbackPoolFirstTurn(ctx context.Context, accountID int64, finalThreadID string) {
	if accountID <= 0 || strings.TrimSpace(finalThreadID) == "" {
		return
	}
	_, _, _ = kvstore.CASUpdateJSON(ctx, m.store, KeyPool(accountID), TTLPool, kvstore.CASOptions[AccountPoolState]{
		BroadcastEvent:  BroadcastEventPoolSlotAssigned,
		BroadcastAcctID: accountID,
		Marshal:         func(ps *AccountPoolState) ([]byte, error) { return ps.MarshalBounded(), nil },
	}, func(ps *AccountPoolState, exists bool) (bool, error) {
		return exists && ps.RollbackFirstTurnClaimed(finalThreadID), nil
	})
}

// ClearPoolSlotInFlight clears the soft InFlightUntilMs lease when a turn completes.
func (m *Manager) ClearPoolSlotInFlight(ctx context.Context, accountID int64, finalThreadID string) {
	m.ClearPoolSlotInFlightTurn(ctx, accountID, finalThreadID, "")
}

// ClearPoolSlotInFlightTurn clears InFlightUntilMs only when turnID is empty,
// the slot's ActiveTurnID is empty, or ActiveTurnID matches turnID.
func (m *Manager) ClearPoolSlotInFlightTurn(ctx context.Context, accountID int64, finalThreadID, turnID string) {
	if accountID <= 0 || strings.TrimSpace(finalThreadID) == "" {
		return
	}
	kPool := KeyPool(accountID)
	l1Raw, hasL1 := m.store.PeekL1(kPool)
	if hasL1 && len(l1Raw) > 0 {
		var check AccountPoolState
		if json.Unmarshal(l1Raw, &check) == nil && !check.ClearSlotInFlightTurn(finalThreadID, turnID) {
			return
		}
	}
	if m.store.Host() == nil || m.store.Host().KV() == nil {
		if hasL1 && len(l1Raw) > 0 {
			var check AccountPoolState
			if json.Unmarshal(l1Raw, &check) == nil && check.ClearSlotInFlightTurn(finalThreadID, turnID) {
				m.store.PutL1AndClearDirty(kPool, check.MarshalBounded(), TTLPool)
			}
		}
		return
	}
	_, _, _ = kvstore.CASUpdateJSON(ctx, m.store, kPool, TTLPool, kvstore.CASOptions[AccountPoolState]{
		InitialKnown: hasL1 && len(l1Raw) > 0,
		InitialRaw:   l1Raw,
		Marshal:      func(ps *AccountPoolState) ([]byte, error) { return ps.MarshalBounded(), nil },
	}, func(ps *AccountPoolState, exists bool) (bool, error) {
		return exists && ps.ClearSlotInFlightTurn(finalThreadID, turnID), nil
	})
}

// ClearIdleSessionSlots clears pooled SessionSlots idle at or before idleCutoffMs.
func (m *Manager) ClearIdleSessionSlots(ctx context.Context, accountID, idleCutoffMs, nowMs int64) {
	if accountID <= 0 {
		return
	}
	_, _, _ = kvstore.CASUpdateJSON(ctx, m.store, KeyPool(accountID), TTLPool, kvstore.CASOptions[AccountPoolState]{
		BroadcastEvent:  BroadcastEventPoolSlotAssigned,
		BroadcastAcctID: accountID,
		Marshal:         func(ps *AccountPoolState) ([]byte, error) { return ps.MarshalBounded(), nil },
	}, func(ps *AccountPoolState, exists bool) (bool, error) {
		return exists && ps.ClearIdleSessionSlots(idleCutoffMs, nowMs), nil
	})
}

// ActiveSessionCount returns the number of live non-expired SessionSlots for accountID.
func (m *Manager) ActiveSessionCount(ctx context.Context, accountID, nowMs int64) int {
	if m == nil || accountID <= 0 {
		return 0
	}
	kPool := KeyPool(accountID)
	raw, ok := m.store.PeekL1(kPool)
	if !ok && ctx != nil {
		res := m.store.GetMany(ctx, []string{kPool}, nil)
		if val, exists := res[kPool]; exists && len(val) > 0 {
			raw, ok = val, true
		}
	}
	if !ok || len(raw) == 0 {
		return 0
	}
	var ps AccountPoolState
	if json.Unmarshal(raw, &ps) != nil {
		return 0
	}
	return countLiveSessionSlots(ps.SessionSlots, nowMs)
}

func countLiveSessionSlots(slots []*SessionSlot, nowMs int64) int {
	count := 0
	for _, sl := range slots {
		if isLiveSessionSlot(sl, nowMs) {
			count++
		}
	}
	return count
}

func isLiveSessionSlot(sl *SessionSlot, nowMs int64) bool {
	if sl == nil || sl.ID == "" {
		return false
	}
	if sl.IdleDeadlineMs > 0 && nowMs >= sl.IdleDeadlineMs {
		return false
	}
	return sl.HardDeadlineMs <= 0 || nowMs < sl.HardDeadlineMs
}
