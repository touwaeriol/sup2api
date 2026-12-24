package simstate

import (
	"context"
	"encoding/json"
	"math"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/kvstore"
)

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
