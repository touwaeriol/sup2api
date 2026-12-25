package simstate

import (
	"cmp"
	"context"
	"encoding/json"
	"math"
	"strings"
	"sync"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/kvstore"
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

func (m *Manager) resolveReadOnlyProbeLineage(ctx context.Context, accountID, nowMs int64, pCfg PoolConfig) PoolDecision {
	effNowMs := nowMs
	if effNowMs < minPoolUUIDv7Ms {
		effNowMs = codexprim.FallbackEpoch2026Ms
	}
	var ps AccountPoolState
	if accountID > 0 {
		kPool := KeyPool(accountID)
		raw, ok := m.store.PeekL1(kPool)
		if !ok {
			raw, _ = m.store.GetFresh(ctx, kPool, TTLPool)
		}
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &ps)
		}
	}
	borrowedSess, borrowedTurn := pickReadOnlyProbeBorrow(ps, nowMs)
	if borrowedTurn != nil {
		rootTurnID := borrowedTurn.ID
		parentTurnID := cmp.Or(borrowedTurn.LastTurnID, borrowedTurn.ID)
		minTurnTs := max(effNowMs, UUIDv7TimestampMs(rootTurnID)+1, UUIDv7TimestampMs(parentTurnID)+1, UUIDv7TimestampMs(borrowedSess)+1, minPoolUUIDv7Ms+1)
		turnTs := m.probeClock.nextTs(accountID, minTurnTs)
		probeThr := borrowedSess
		if probeThr == "" {
			thrTs := max(min(effNowMs, turnTs-1), minPoolUUIDv7Ms)
			probeThr = MintDistinctUUIDv7(rootTurnID, thrTs)
		}
		probeTurn := mintDistinctFromBoth(rootTurnID, parentTurnID, turnTs)
		for strings.EqualFold(probeTurn, probeThr) {
			probeTurn = mintDistinctFromBoth(rootTurnID, parentTurnID, turnTs)
		}
		return PoolDecision{
			SessionPooled: pCfg.SessionPoolSize > 0, TurnPooled: pCfg.TurnPoolSize > 0,
			ThreadID: probeThr, SessionID: probeThr, TurnID: probeTurn,
			RootTurnID: rootTurnID, ParentTurnID: parentTurnID,
			SessionReused: borrowedSess != "", TurnBorrowed: true,
		}
	}
	minTurnTs := max(effNowMs, UUIDv7TimestampMs(borrowedSess)+1, minPoolUUIDv7Ms+1)
	turnTs := m.probeClock.nextTs(accountID, minTurnTs)
	probeThr := borrowedSess
	if probeThr == "" {
		thrTs := max(min(effNowMs, turnTs-1), minPoolUUIDv7Ms)
		probeThr = MintUUIDv7WithMinTs(thrTs)
	}
	probeTurn := MintDistinctUUIDv7(probeThr, turnTs)
	return PoolDecision{
		SessionPooled: pCfg.SessionPoolSize > 0, TurnPooled: pCfg.TurnPoolSize > 0,
		ThreadID: probeThr, SessionID: probeThr, TurnID: probeTurn, RootTurnID: probeTurn,
		SessionReused: borrowedSess != "",
	}
}

func pickReadOnlyProbeBorrow(ps AccountPoolState, nowMs int64) (sessionID string, turnSlot *RootTurnSlot) {
	liveSessions := make(map[string]string, len(ps.SessionSlots))
	var bestSessSeq uint64
	for _, sl := range ps.SessionSlots {
		if sl == nil || sl.ID == "" || nowMs >= sl.IdleDeadlineMs || nowMs >= sl.HardDeadlineMs {
			continue
		}
		liveSessions[strings.ToLower(sl.ID)] = sl.ID
		if sessionID == "" || sl.LastUsedSeq >= bestSessSeq {
			sessionID, bestSessSeq = sl.ID, sl.LastUsedSeq
		}
	}
	var pairedTurn, anyTurn *RootTurnSlot
	var pairedSess string
	for _, tsl := range ps.TurnSlots {
		if tsl == nil || tsl.ID == "" || nowMs >= tsl.ExpiresAtMs {
			continue
		}
		if anyTurn == nil || tsl.LastUsedSeq >= anyTurn.LastUsedSeq {
			anyTurn = tsl
		}
		if ownerID, ok := liveSessions[strings.ToLower(tsl.OwnerSession)]; ok {
			if pairedTurn == nil || tsl.LastUsedSeq >= pairedTurn.LastUsedSeq {
				pairedTurn, pairedSess = tsl, ownerID
			}
		}
	}
	if pairedTurn != nil {
		return pairedSess, pairedTurn
	}
	if ps.HelperTurn != nil && ps.HelperTurn.ID != "" && nowMs < ps.HelperTurn.ExpiresAtMs {
		if sessionID != "" {
			return sessionID, ps.HelperTurn
		}
		for _, r := range ps.SessionRoutes {
			if r.SlotIdx == -1 && r.ID != "" && strings.EqualFold(r.ID, ps.HelperTurn.OwnerSession) && nowMs < r.ExpiresAtMs {
				return r.ID, ps.HelperTurn
			}
		}
		return "", ps.HelperTurn
	}
	return sessionID, anyTurn
}

// ClearSessionSlots clears all pooled SessionSlots and slot-backed SessionRoutes unconditionally.
func (s *AccountPoolState) ClearSessionSlots() bool {
	return s.ClearIdleSessionSlots(math.MaxInt64, math.MaxInt64)
}

// ClearIdleSessionSlots clears pooled SessionSlots idle at or before idleCutoffMs and not in flight.
func (s *AccountPoolState) ClearIdleSessionSlots(idleCutoffMs, nowMs int64) bool {
	changed, hasRemaining := false, false
	for i, sl := range s.SessionSlots {
		if sl == nil {
			continue
		}
		if max(sl.LastSeenAtMs, sl.CreatedAtMs) <= idleCutoffMs && nowMs >= sl.InFlightUntilMs {
			s.SessionSlots[i], changed = nil, true
		} else {
			hasRemaining = true
		}
	}
	if !hasRemaining && len(s.SessionSlots) > 0 {
		s.SessionSlots, changed = nil, true
	}
	for k, r := range s.SessionRoutes {
		if r.SlotIdx != -1 && (r.SlotIdx < 0 || r.SlotIdx >= len(s.SessionSlots) || s.SessionSlots[r.SlotIdx] == nil || s.SessionSlots[r.SlotIdx].ID != r.ID) {
			delete(s.SessionRoutes, k)
			changed = true
		}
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
	if accountID <= 0 || strings.TrimSpace(finalThreadID) == "" {
		return
	}
	kPool := KeyPool(accountID)
	l1Raw, hasL1 := m.store.PeekL1(kPool)
	if hasL1 && len(l1Raw) > 0 {
		var check AccountPoolState
		if json.Unmarshal(l1Raw, &check) == nil && !check.ClearSlotInFlight(finalThreadID) {
			return
		}
	}
	_, _, _ = kvstore.CASUpdateJSON(ctx, m.store, kPool, TTLPool, kvstore.CASOptions[AccountPoolState]{
		InitialKnown: hasL1 && len(l1Raw) > 0,
		InitialRaw:   l1Raw,
		Marshal:      func(ps *AccountPoolState) ([]byte, error) { return ps.MarshalBounded(), nil },
	}, func(ps *AccountPoolState, exists bool) (bool, error) {
		return exists && ps.ClearSlotInFlight(finalThreadID), nil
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
