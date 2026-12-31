package simstate

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

func TestScatterEvictionProtectsTurnRoutesAndMultiTurnRetainedRoutes(t *testing.T) {
	ctx := context.Background()
	curNow := time.Date(2026, 12, 31, 4, 0, 0, 0, time.UTC)
	_, host := newTestHost(t)
	mgr := NewManager(Config{Host: host, Clock: func() time.Time { return curNow }, NodeID: "node-1"})
	defer func() { _ = mgr.Shutdown(ctx) }()

	const acctID int64 = 960

	// 1. Verify unclaimed empty slot & conv_anchor:/sfp: historyless single-turn slots do NOT demote to -2.
	var unitPool AccountPoolState
	unitPool.ensureSessionSlotsSize(2)
	unitPool.SessionRoutes = map[string]SessionRoute{
		"empty-prewarm":      {SlotIdx: 0, ID: "019c0000-0000-7000-8000-000000000001", SeenAtMs: 100},
		"sfp:key:anchor:abc": {SlotIdx: 1, ID: "019c0000-0000-7000-8000-000000000002", SeenAtMs: 100},
	}
	unitPool.SessionSlots[0] = &SessionSlot{
		ID: "019c0000-0000-7000-8000-000000000001", BoundLogical: "empty-prewarm",
		FirstTurnClaimed: false, TurnCount: 0,
	}
	unitPool.SessionSlots[1] = &SessionSlot{
		ID: "019c0000-0000-7000-8000-000000000002", BoundLogical: "sfp:key:anchor:abc",
		FirstTurnClaimed: true, TurnCount: 1, HasHistory: false,
	}
	unitPool.demoteSlotToRetainedRoute(0, unitPool.SessionSlots[0], "next-0", 200, 200)
	unitPool.demoteSlotToRetainedRoute(1, unitPool.SessionSlots[1], "next-1", 200, 200)
	if len(unitPool.SessionRoutes) != 0 {
		t.Fatalf("expected unclaimed and sfp: single-turn scatter slots omitted from -2 retention, got %+v", unitPool.SessionRoutes)
	}

	// Also verify conv_anchor: single-turn scatter is omitted from -2 retention.
	unitPool.SessionSlots[0] = &SessionSlot{
		ID: "019c0000-0000-7000-8000-000000000003", BoundLogical: "conv_anchor:deadbeef",
		FirstTurnClaimed: true, TurnCount: 1, HasHistory: false,
	}
	unitPool.SessionRoutes["conv_anchor:deadbeef"] = SessionRoute{SlotIdx: 0, ID: "019c0000-0000-7000-8000-000000000003", SeenAtMs: 250}
	unitPool.demoteSlotToRetainedRoute(0, unitPool.SessionSlots[0], "next-2", 300, 300)
	if len(unitPool.SessionRoutes) != 0 {
		t.Fatalf("expected conv_anchor: single-turn scatter slot omitted from -2 retention, got %+v", unitPool.SessionRoutes)
	}

	// 2. Establish 5 multi-turn conversations on a 4-slot pool so conv-multi is genuinely displaced into a 4h -2 route,
	//    plus conv-pinned with an active TurnRoutes entry for idempotency verification.
	multiTurn1, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: "conv-multi", ExplicitSessionAnchor: true,
		SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli()), SessionPoolSize: 4, TurnPoolSize: 5,
		PrepareTurnContext: PrepareTurnContext{HistoryInit: "new", UserTurnDigests: []string{"u1"}},
	})
	if err != nil {
		t.Fatalf("conv-multi turn 1: %v", err)
	}
	origMultiThr := multiTurn1.PoolDecision.ThreadID
	mgr.ClearPoolSlotInFlightTurn(ctx, acctID, origMultiThr, multiTurn1.PoolDecision.TurnID)

	curNow = curNow.Add(100 * time.Millisecond)
	multiTurn2, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: "conv-multi", ExplicitSessionAnchor: true,
		SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli()), SessionPoolSize: 4, TurnPoolSize: 5,
		PrepareTurnContext: PrepareTurnContext{HasHistory: true, UserTurnDigests: []string{"u1", "u2"}},
	})
	if err != nil {
		t.Fatalf("conv-multi turn 2: %v", err)
	}
	if multiTurn2.PoolDecision.ThreadID != origMultiThr {
		t.Fatalf("conv-multi turn 2 drifted from %s to %s", origMultiThr, multiTurn2.PoolDecision.ThreadID)
	}
	mgr.ClearPoolSlotInFlightTurn(ctx, acctID, origMultiThr, multiTurn2.PoolDecision.TurnID)

	curNow = curNow.Add(100 * time.Millisecond)
	pinnedSynthTurn := MintUUIDv7WithMinTs(curNow.UnixMilli())
	pinnedOut, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: "conv-pinned", ExplicitSessionAnchor: true,
		SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		TurnID: pinnedSynthTurn, ActiveTurnAnchor: "uturn:1:pinned-anchor",
		SessionPoolSize: 4, TurnPoolSize: 5,
		PrepareTurnContext: PrepareTurnContext{HasHistory: true, UserTurnDigests: []string{"p1", "p2"}},
	})
	if err != nil {
		t.Fatalf("conv-pinned turn: %v", err)
	}
	mgr.ClearPoolSlotInFlightTurn(ctx, acctID, pinnedOut.PoolDecision.ThreadID, pinnedOut.PoolDecision.TurnID)

	for idx := range 3 {
		curNow = curNow.Add(50 * time.Millisecond)
		peerKey := fmt.Sprintf("conv-peer-%d", idx)
		peerOut, err := mgr.PrepareTurnState(ctx, PrepareInput{
			AccountID: acctID, LogicalThreadID: peerKey, ExplicitSessionAnchor: true,
			SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
			TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli()), SessionPoolSize: 4, TurnPoolSize: 5,
			PrepareTurnContext: PrepareTurnContext{HasHistory: true, UserTurnDigests: []string{"m1", "m2"}},
		})
		if err != nil {
			t.Fatalf("%s: %v", peerKey, err)
		}
		mgr.ClearPoolSlotInFlightTurn(ctx, acctID, peerOut.PoolDecision.ThreadID, peerOut.PoolDecision.TurnID)
	}

	// 3. Fire 150 distinct single-turn scatter requests (sfp:, conv_anchor:, and synthesized UUID keys)
	//    cycling through the 4-slot pool and verifying -2 cap + multi-turn route & TurnRoutes preservation.
	for i := range 150 {
		curNow = curNow.Add(20 * time.Millisecond)
		var scatterThr string
		switch i % 3 {
		case 0:
			scatterThr = fmt.Sprintf("sfp:apikey-1:anchor:%04d", i)
		case 1:
			scatterThr = fmt.Sprintf("conv_anchor:%04d", i)
		default:
			scatterThr = MintUUIDv7WithMinTs(curNow.UnixMilli())
		}
		scatterTurn := MintUUIDv7WithMinTs(curNow.UnixMilli() + 1)
		scOut, err := mgr.PrepareTurnState(ctx, PrepareInput{
			AccountID:             acctID,
			LogicalThreadID:       scatterThr,
			ExplicitSessionAnchor: false,
			SynthesizedThreadUUID: true,
			SynthesizedTurnUUID:   true,
			TurnID:                scatterTurn,
			SessionPoolSize:       4,
			TurnPoolSize:          5,
			PrepareTurnContext:    PrepareTurnContext{UserTurnDigests: []string{fmt.Sprintf("sc-%d", i)}},
		})
		if err != nil {
			t.Fatalf("scatter %d: %v", i, err)
		}
		mgr.ClearPoolSlotInFlightTurn(ctx, acctID, scOut.PoolDecision.ThreadID, scOut.PoolDecision.TurnID)
	}

	// Verify -2 retained routes are bounded <= maxEvictedSessionRoutes (64).
	rawPool, _, _ := host.KV().Get(ctx, Namespace, KeyPool(acctID))
	var ps AccountPoolState
	if err := json.Unmarshal(rawPool, &ps); err != nil {
		t.Fatalf("unmarshal pool: %v", err)
	}
	evictedCount := 0
	for _, r := range ps.SessionRoutes {
		if r.SlotIdx == evictedSessionRouteSlotIdx {
			evictedCount++
		}
	}
	if evictedCount > maxEvictedSessionRoutes {
		t.Fatalf("evicted -2 SessionRoutes count = %d, exceeds cap %d", evictedCount, maxEvictedSessionRoutes)
	}

	// Verify dropOneOldestRoute evicts -2 SessionRoutes BEFORE touching TurnRoutes / RootLineage / TurnIDMap.
	psCopy := ps.Clone()
	origTurnRoutesLen := len(psCopy.TurnRoutes)
	if origTurnRoutesLen == 0 {
		t.Fatal("expected non-empty TurnRoutes after 150 requests")
	}
	if evictedCount > 0 {
		if !psCopy.dropOneOldestRoute() {
			t.Fatal("expected dropOneOldestRoute to drop an entry")
		}
		if len(psCopy.TurnRoutes) != origTurnRoutesLen {
			t.Fatalf("dropOneOldestRoute dropped TurnRoutes (%d -> %d) while %d -2 SessionRoutes existed",
				origTurnRoutesLen, len(psCopy.TurnRoutes), evictedCount)
		}
	}

	// 4. Idempotent retry of conv-pinned's synthesized turn MUST still hit TurnRoutes (TurnSlotNew=false) and preserve exact TurnID & RootTurnID!
	curNow = curNow.Add(20 * time.Millisecond)
	pinnedRetry, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: "conv-pinned", ExplicitSessionAnchor: true,
		SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		TurnID: pinnedSynthTurn, ActiveTurnAnchor: "uturn:1:pinned-anchor",
		SessionPoolSize: 4, TurnPoolSize: 5,
		PrepareTurnContext: PrepareTurnContext{HasHistory: true, UserTurnDigests: []string{"p1", "p2"}},
	})
	if err != nil {
		t.Fatalf("conv-pinned idempotent retry: %v", err)
	}
	if pinnedRetry.PoolDecision.TurnSlotNew ||
		pinnedRetry.PoolDecision.ThreadID != pinnedOut.PoolDecision.ThreadID ||
		pinnedRetry.PoolDecision.TurnID != pinnedOut.PoolDecision.TurnID ||
		pinnedRetry.PoolDecision.RootTurnID != pinnedOut.PoolDecision.RootTurnID {
		t.Fatalf("conv-pinned TurnRoutes / SessionRoutes lost under 150 scatter requests (rawBytes=%d sRoutes=%d evicted=%d tRoutes=%d rLin=%d hasPinnedSess=%v hasMultiSess=%v): before=%+v retry=%+v",
			len(rawPool), len(ps.SessionRoutes), evictedCount, len(ps.TurnRoutes), len(ps.RootLineage),
			ps.SessionRoutes["conv-pinned"].ID != "", ps.SessionRoutes["conv-multi"].ID != "",
			pinnedOut.PoolDecision, pinnedRetry.PoolDecision)
	}

	// 5. Multi-turn conv-multi returning within 4h MUST still reload its original ThreadID with cold_resume!
	curNow = curNow.Add(20 * time.Millisecond)
	multiTurn3, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: "conv-multi", ExplicitSessionAnchor: true,
		SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli()), SessionPoolSize: 4, TurnPoolSize: 5,
		PrepareTurnContext: PrepareTurnContext{HasHistory: true, UserTurnDigests: []string{"u1", "u2", "u3"}},
	})
	if err != nil {
		t.Fatalf("conv-multi turn 3 resume: %v", err)
	}
	if multiTurn3.PoolDecision.ThreadID != origMultiThr || multiTurn3.LockedHistoryInit != "cold_resume" {
		t.Fatalf("conv-multi 4h retained route lost under 150 scatter requests: got thr=%s (want %s) hist=%q",
			multiTurn3.PoolDecision.ThreadID, origMultiThr, multiTurn3.LockedHistoryInit)
	}
}

func TestFindLogicalByFinalThreadSkipsSubAndAuxAndPicksDeterministicWinner(t *testing.T) {
	const targetThr = "019c9999-0000-7000-8000-000000000999"

	for range 50 {
		ps := AccountPoolState{
			SessionRoutes: map[string]SessionRoute{
				"sub_thr:child-newest": {SlotIdx: -1, ID: targetThr, SeenAtMs: 999},
				"aux_thr:title-newest": {SlotIdx: -1, ID: targetThr, SeenAtMs: 998},
				"conv-older":           {SlotIdx: -2, ID: targetThr, SeenAtMs: 100},
				"conv-tie-b":           {SlotIdx: -2, ID: targetThr, SeenAtMs: 200},
				"conv-tie-a":           {SlotIdx: -2, ID: targetThr, SeenAtMs: 200},
			},
		}
		if got := ps.findLogicalByFinalThread(targetThr); got != "conv-tie-a" {
			t.Fatalf("findLogicalByFinalThread tie-break = %q, want conv-tie-a", got)
		}
		ps.SessionRoutes["conv-latest"] = SessionRoute{SlotIdx: -2, ID: targetThr, SeenAtMs: 300}
		if got := ps.findLogicalByFinalThread(targetThr); got != "conv-latest" {
			t.Fatalf("findLogicalByFinalThread latest = %q, want conv-latest", got)
		}
	}
}
