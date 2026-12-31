package simstate

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

func TestOrphanSubagentDemotesWithoutGhostParentSlot(t *testing.T) {
	ctx := context.Background()
	curNow := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	_, host := newTestHost(t)
	mgr := NewManager(Config{Host: host, Clock: func() time.Time { return curNow }, NodeID: "node-orphan"})
	defer func() { _ = mgr.Shutdown(ctx) }()

	// 1. Orphan collab_spawn subagent landing on acct 601 with non-existent ParentThreadID:
	// MUST NOT mint a 1ms ghost parent thread in SessionSlots; MUST demote to clean root user session!
	const orphanAcct int64 = 601
	ghostParentCand := MintUUIDv7WithMinTs(curNow.UnixMilli() - 5_000)
	orphanOut, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID:             orphanAcct,
		LogicalThreadID:       "orphan-child-logical",
		ParentThreadID:        ghostParentCand,
		ParentTurnID:          MintUUIDv7WithMinTs(curNow.UnixMilli() - 4_000),
		RootTurnID:            MintUUIDv7WithMinTs(curNow.UnixMilli() - 4_500),
		SynthesizedThreadUUID: true,
		SynthesizedTurnUUID:   true,
		IsSubagent:            true,
		ThreadSource:          "subagent",
		TurnID:                MintUUIDv7WithMinTs(curNow.UnixMilli()),
		SessionPoolSize:       4,
		TurnPoolSize:          5,
		PrepareTurnContext: PrepareTurnContext{
			LogicalSessionID: ghostParentCand,
			Subagent:         "collab_spawn",
			ForceSalted:      true,
		},
	})
	if err != nil {
		t.Fatalf("orphan subagent PrepareTurnState: %v", err)
	}
	dec := orphanOut.PoolDecision
	if !dec.OrphanSubagentDropped || dec.ParentThreadID != "" || dec.BorrowedSubagent != "" || dec.SubagentDepth != 0 {
		t.Fatalf("expected orphan subagent parent lineage stripped, got dec=%+v", dec)
	}
	if dec.TurnBorrowed || dec.ParentTurnID != "" || dec.RootTurnID != dec.TurnID {
		t.Fatalf("expected orphan subagent demoted to independent root turn, got dec=%+v", dec)
	}
	if orphanOut.Meta.EffectiveIsSubagent || orphanOut.Meta.EffectiveSubagent != "" || orphanOut.Meta.EffectiveThreadSource != "user" {
		t.Fatalf("expected PreparedMeta demoted to root user session, got meta=%+v", orphanOut.Meta)
	}
	if gotActive := mgr.ActiveSessionCount(ctx, orphanAcct, curNow.UnixMilli()); gotActive != 1 {
		t.Fatalf("expected exactly 1 SessionSlot allocated (0 ghost parent slot), got %d", gotActive)
	}
	rawPool, _, _ := host.KV().Get(ctx, Namespace, KeyPool(orphanAcct))
	var ps AccountPoolState
	_ = json.Unmarshal(rawPool, &ps)
	if _, hasGhost := ps.SessionRoutes[ghostParentCand]; hasGhost {
		t.Fatalf("ghost parent route was unexpectedly minted in SessionRoutes: %+v", ps.SessionRoutes)
	}

	// 2. Same-account subagent where parent WAS established (even after parent was LRU-evicted into 4h SessionRoutes!)
	// MUST preserve full parent-child lineage!
	const sameAcct int64 = 602
	parentOut, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: sameAcct, LogicalThreadID: "real-parent", SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli()), SessionPoolSize: 2, TurnPoolSize: 5,
	})
	if err != nil {
		t.Fatalf("seed real parent: %v", err)
	}
	mgr.ClearPoolSlotInFlightTurn(ctx, sameAcct, parentOut.PoolDecision.ThreadID, parentOut.PoolDecision.TurnID)
	// Evict real-parent out of active 2-slot SessionSlots into 4h retained SessionRoutes.
	for i := range 2 {
		curNow = curNow.Add(10 * time.Millisecond)
		filler, err := mgr.PrepareTurnState(ctx, PrepareInput{
			AccountID: sameAcct, LogicalThreadID: fmt.Sprintf("filler-%d", i),
			SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
			TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli()), SessionPoolSize: 2, TurnPoolSize: 5,
		})
		if err != nil {
			t.Fatalf("filler %d: %v", i, err)
		}
		mgr.ClearPoolSlotInFlightTurn(ctx, sameAcct, filler.PoolDecision.ThreadID, filler.PoolDecision.TurnID)
	}
	curNow = curNow.Add(10 * time.Millisecond)
	validSub, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: sameAcct, LogicalThreadID: "real-child", ParentThreadID: "real-parent",
		SynthesizedThreadUUID: true, SynthesizedTurnUUID: true, IsSubagent: true, ThreadSource: "subagent",
		TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli()), SessionPoolSize: 2, TurnPoolSize: 5,
		PrepareTurnContext: PrepareTurnContext{LogicalSessionID: "real-parent", Subagent: "collab_spawn"},
	})
	if err != nil {
		t.Fatalf("valid same-account subagent: %v", err)
	}
	if validSub.PoolDecision.OrphanSubagentDropped ||
		validSub.PoolDecision.ParentThreadID != parentOut.PoolDecision.ThreadID ||
		validSub.PoolDecision.RootTurnID != parentOut.PoolDecision.RootTurnID ||
		!validSub.PoolDecision.TurnBorrowed {
		t.Fatalf("same-account subagent lost real parent lineage: got=%+v parent=%+v",
			validSub.PoolDecision, parentOut.PoolDecision)
	}
}

func TestStatelessSingleTurnScatterProtectsMultiTurnSlots(t *testing.T) {
	ctx := context.Background()
	curNow := time.Date(2026, 12, 29, 11, 0, 0, 0, time.UTC)
	_, host := newTestHost(t)
	mgr := NewManager(Config{Host: host, Clock: func() time.Time { return curNow }, NodeID: "node-scatter"})
	defer func() { _ = mgr.Shutdown(ctx) }()

	const acctID int64 = 610
	multiIDs := make([]string, 3)
	// Seed 3 multi-turn conversations in Slots 0, 1, 2 (each runs Turn 1 + Turn 2 with HasHistory=true), then go idle.
	for i := range 3 {
		logical := fmt.Sprintf("multi-conv-%d", i)
		curNow = curNow.Add(10 * time.Millisecond)
		t1, err := mgr.PrepareTurnState(ctx, PrepareInput{
			AccountID: acctID, LogicalThreadID: logical, ExplicitSessionAnchor: true,
			SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
			TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli()), SessionPoolSize: 4, TurnPoolSize: 5,
		})
		if err != nil {
			t.Fatalf("multi %d turn 1: %v", i, err)
		}
		mgr.ClearPoolSlotInFlightTurn(ctx, acctID, t1.PoolDecision.ThreadID, t1.PoolDecision.TurnID)
		curNow = curNow.Add(10 * time.Millisecond)
		t2, err := mgr.PrepareTurnState(ctx, PrepareInput{
			AccountID: acctID, LogicalThreadID: logical, ExplicitSessionAnchor: true,
			SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
			TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli()), SessionPoolSize: 4, TurnPoolSize: 5,
			PrepareTurnContext: PrepareTurnContext{HasHistory: true},
		})
		if err != nil {
			t.Fatalf("multi %d turn 2: %v", i, err)
		}
		multiIDs[i] = t2.PoolDecision.ThreadID
		mgr.ClearPoolSlotInFlightTurn(ctx, acctID, t2.PoolDecision.ThreadID, t2.PoolDecision.TurnID)
	}

	// Slot 3 gets an initial single-turn conversation and goes idle.
	curNow = curNow.Add(10 * time.Millisecond)
	s0, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: "scatter-init",
		SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli()), SessionPoolSize: 4, TurnPoolSize: 5,
	})
	if err != nil {
		t.Fatalf("scatter init: %v", err)
	}
	mgr.ClearPoolSlotInFlightTurn(ctx, acctID, s0.PoolDecision.ThreadID, s0.PoolDecision.TurnID)

	// Send 300 stateless single-turn scatter requests:
	// Slots 0, 1, 2 (multi-turn) MUST NEVER be evicted; all 300 scatter requests reuse Slot 3,
	// TurnPoolSize=5 recycles cleanly, and SessionRoutes stays bounded <= maxPoolRoutesPerMap (256)!
	for i := range 300 {
		curNow = curNow.Add(5 * time.Millisecond)
		scOut, err := mgr.PrepareTurnState(ctx, PrepareInput{
			AccountID: acctID, LogicalThreadID: fmt.Sprintf("scatter-req-%d", i),
			SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
			TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli()), SessionPoolSize: 4, TurnPoolSize: 5,
		})
		if err != nil {
			t.Fatalf("scatter %d: %v", i, err)
		}
		if scOut.PoolDecision.TurnBorrowed || scOut.PoolDecision.RootTurnID != scOut.PoolDecision.TurnID {
			t.Fatalf("scatter %d polluted root turn lineage: %+v", i, scOut.PoolDecision)
		}
		mgr.ClearPoolSlotInFlightTurn(ctx, acctID, scOut.PoolDecision.ThreadID, scOut.PoolDecision.TurnID)
	}

	rawPool, _, _ := host.KV().Get(ctx, Namespace, KeyPool(acctID))
	var ps AccountPoolState
	if err := json.Unmarshal(rawPool, &ps); err != nil {
		t.Fatalf("unmarshal pool: %v", err)
	}
	for i := range 3 {
		if ps.SessionSlots[i] == nil || ps.SessionSlots[i].ID != multiIDs[i] {
			t.Fatalf("multi-turn SessionSlot %d was washed out by single-turn scatter! got=%+v wantID=%s",
				i, ps.SessionSlots[i], multiIDs[i])
		}
	}
	if len(ps.SessionRoutes) > maxPoolRoutesPerMap {
		t.Fatalf("SessionRoutes exceeded bounded cap %d: got %d", maxPoolRoutesPerMap, len(ps.SessionRoutes))
	}
}

func TestResumeHistoryInitUpgradePendingTurnIsolationAndDynamicMultiAgentVersion(t *testing.T) {
	ctx := context.Background()
	curNow := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	_, host := newTestHost(t)
	mgr := NewManager(Config{Host: host, Clock: func() time.Time { return curNow }, NodeID: "node-c2"})
	defer func() { _ = mgr.Shutdown(ctx) }()

	const acctID int64 = 620
	// 1. Turn 1 starts on gpt-5.6-luna (MultiAgentVersion="v1") and seeds an active PendingTurn waiting on tool call.
	t1, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: "parent-cc-sess", ExplicitSessionAnchor: true,
		SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli()), SessionPoolSize: 4, TurnPoolSize: 5,
		PrepareTurnContext: PrepareTurnContext{Model: "gpt-5.6-luna", TelemetryEnabled: true, HistoryInit: "new"},
	})
	if err != nil {
		t.Fatalf("parent turn 1: %v", err)
	}
	if t1.Meta.MultiAgentVersion != "v1" || t1.LockedHistoryInit != "new" {
		t.Fatalf("expected turn 1 MultiAgentVersion=v1 LockedHistoryInit=new, got meta=%+v hist=%q", t1.Meta, t1.LockedHistoryInit)
	}
	_, _, _ = mgr.UpdateThreadMetaCAS(ctx, acctID, "parent-cc-sess", curNow.UnixMilli(), nil, func(meta *ThreadMeta, _ bool) bool {
		meta.PendingTurn = &PendingTurnAggregate{
			PendingTurnMeta: PendingTurnMeta{TurnID: t1.Meta.FinalTurnID, ThreadID: t1.Meta.FinalThreadID, Model: "gpt-5.6-luna", MultiAgentVersion: "v1"},
			PendingTurnStats: PendingTurnStats{
				StartedAtMs:  curNow.UnixMilli(),
				PendingTools: []PendingToolRecord{{CallID: "call_task_1", ToolName: "Task", StartedAtMs: curNow.UnixMilli()}},
			},
		}
		return true
	})

	// 2. Concurrent isolated Claude subagent (cc_sub:* -> distinct LogicalThreadID) runs as root user session
	//    without superseding or killing parent-cc-sess's in-flight PendingTurn!
	curNow = curNow.Add(15 * time.Millisecond)
	subOut, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: "isolated-cc-sub-1", ExplicitSessionAnchor: true,
		SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli()), SessionPoolSize: 4, TurnPoolSize: 5,
		ThreadSource:       "user",
		PrepareTurnContext: PrepareTurnContext{Model: "gpt-6.3-astra", TelemetryEnabled: true, HistoryInit: "new"},
	})
	if err != nil {
		t.Fatalf("isolated subagent turn: %v", err)
	}
	if subOut.Meta.SupersededPending != nil || subOut.Meta.FinalThreadID == t1.Meta.FinalThreadID {
		t.Fatalf("isolated subagent collided with parent session: sub=%+v parentThr=%s", subOut.Meta, t1.Meta.FinalThreadID)
	}

	// 3. Parent turn 1 completes and Turn 2 switches model mid-session to gpt-6.3-astra ("v2") ->
	//    MultiAgentVersion updates dynamically to "v2" while same-slot HistoryInit stays "new"!
	mgr.ClearPoolSlotInFlightTurn(ctx, acctID, t1.Meta.FinalThreadID, t1.Meta.FinalTurnID)
	curNow = curNow.Add(20 * time.Millisecond)
	t2, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: "parent-cc-sess", ExplicitSessionAnchor: true,
		SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli()), SessionPoolSize: 4, TurnPoolSize: 5,
		PrepareTurnContext: PrepareTurnContext{Model: "gpt-6.3-astra", TelemetryEnabled: true, HistoryInit: "new", HasHistory: true},
	})
	if err != nil {
		t.Fatalf("parent turn 2 model switch: %v", err)
	}
	if t2.Meta.SupersededPending == nil || t2.Meta.SupersededPending.TurnID != t1.Meta.FinalTurnID {
		t.Fatalf("expected parent PendingTurn preserved until parent's own Turn 2, got superseded=%+v", t2.Meta.SupersededPending)
	}
	if t2.Meta.MultiAgentVersion != "v2" || t2.LockedHistoryInit != "new" {
		t.Fatalf("expected dynamic MultiAgentVersion=v2 and same-slot LockedHistoryInit=new, got ver=%q hist=%q",
			t2.Meta.MultiAgentVersion, t2.LockedHistoryInit)
	}

	// Switching back to gpt-5.1-codex ("v1") updates MultiAgentVersion back to "v1".
	mgr.ClearPoolSlotInFlightTurn(ctx, acctID, t2.Meta.FinalThreadID, t2.Meta.FinalTurnID)
	curNow = curNow.Add(20 * time.Millisecond)
	t3, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: "parent-cc-sess", ExplicitSessionAnchor: true,
		SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli()), SessionPoolSize: 4, TurnPoolSize: 5,
		PrepareTurnContext: PrepareTurnContext{Model: "gpt-5.1-codex", TelemetryEnabled: true, HistoryInit: "new", HasHistory: true},
	})
	if err != nil || t3.Meta.MultiAgentVersion != "v1" {
		t.Fatalf("expected MultiAgentVersion dynamically updated back to v1, got err=%v ver=%q", err, t3.Meta.MultiAgentVersion)
	}

	// 4. Fresh slot with HasHistory=true upgrades default "new" to "cold_resume" (same account) and "supplied_history" (failover).
	curNow = curNow.Add(20 * time.Millisecond)
	sameResume, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: "brand-new-slot-with-history", ExplicitSessionAnchor: true,
		SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli()), SessionPoolSize: 4, TurnPoolSize: 5,
		PrepareTurnContext: PrepareTurnContext{Model: "gpt-6.3-astra", HistoryInit: "new", HasHistory: true},
	})
	if err != nil || sameResume.LockedHistoryInit != "cold_resume" {
		t.Fatalf("expected fresh slot with HasHistory=true to upgrade to cold_resume, got err=%v hist=%q", err, sameResume.LockedHistoryInit)
	}

	failoverResume, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID + 1, LogicalThreadID: "failover-slot-with-history", ExplicitSessionAnchor: true,
		SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli()), SessionPoolSize: 4, TurnPoolSize: 5,
		PrepareTurnContext: PrepareTurnContext{Model: "gpt-6.3-astra", HistoryInit: "new", HasHistory: true, ForceSalted: true},
	})
	if err != nil || failoverResume.LockedHistoryInit != "supplied_history" {
		t.Fatalf("expected cross-account failover slot with HasHistory=true to upgrade to supplied_history, got err=%v hist=%q",
			err, failoverResume.LockedHistoryInit)
	}
}
