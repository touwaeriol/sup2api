package simstate

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
)

type stubPlugin struct{ host pluginsdk.Host }

func (p *stubPlugin) Init(_ context.Context, h pluginsdk.Host) error {
	p.host = h
	return nil
}

func newTestHost(t *testing.T) (*pluginsdktest.FakeHost, pluginsdk.Host) {
	t.Helper()
	fh := pluginsdktest.NewFakeHost()
	var sp stubPlugin
	_ = pluginsdktest.Start(t, &sp, pluginsdktest.Options{
		Host: fh,
		SDK:  []pluginsdk.Option{pluginsdk.WithInfo("codex", "0.8.4")},
	})
	return fh, sp.host
}

// TestF01StatelessMultiStepToolLoopWithFullTurnSlots verifies [P0] F-01:
//   - Dual-indexing TurnRoutes under BOTH "turn:"+lower(p.TurnID) and "turn:"+lower(finalTurnID)
//     so stateless Step 2 & Step 3 continuations hit Slot 0 immediately (0 extra slots burned, 0 false borrow);
//   - Unconditional restoration of ParentTurnID = meta.LastParentTurnID (even when "") so
//     parent_turn_id == turn_id self-parent loops are mathematically impossible;
//   - Consistent ThreadID / SessionID / ParentThreadID / BorrowedSubagent preservation even if L1 is cold!
func TestF01StatelessMultiStepToolLoopWithFullTurnSlots(t *testing.T) {
	ctx := context.Background()
	curNow := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	_, host := newTestHost(t)
	mgr := NewManager(Config{
		Host:   host,
		Clock:  func() time.Time { return curNow },
		NodeID: "node-a",
	})
	defer func() { _ = mgr.Shutdown(ctx) }()

	const acctID int64 = 101
	mainLogical := "conv-stateless-main"

	// Step 1 of stateless tool loop (SynthesizedThreadUUID=true, SynthesizedTurnUUID=true):
	// Client provides hashed TurnID T_hash_1; pool mints random UUIDv7 R0 in Slot 0.
	synthTurnStep1 := MintUUIDv7WithMinTs(curNow.UnixMilli() - 100)
	step1, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID:             acctID,
		LogicalThreadID:       mainLogical,
		SynthesizedThreadUUID: true,
		SynthesizedTurnUUID:   true,
		TurnID:                synthTurnStep1,
		ActiveTurnAnchor:      "anchor-u1",
		SessionPoolSize:       4,
		TurnPoolSize:          5,
		TurnTTLMinutes:        10,
	})
	if err != nil {
		t.Fatalf("step1: %v", err)
	}
	r0 := step1.PoolDecision.TurnID
	thr0 := step1.PoolDecision.ThreadID
	if r0 == "" || r0 == synthTurnStep1 || step1.PoolDecision.RootTurnID != r0 || step1.PoolDecision.ParentTurnID != "" {
		t.Fatalf("unexpected step1 lineage: %+v", step1.PoolDecision)
	}

	// Fill the remaining 4 RootTurnSlots (Slots 1..4) with 4 other conversations so ALL 5 slots are LIVE!
	// Clear slot 1's soft in-flight lease once its stream finishes so conversation 4 cleanly evicts idle
	// SessionSlot 1 (leaving active SessionSlot 0 untouched) and claims TurnSlot 4.
	for i := 1; i < 5; i++ {
		curNow = curNow.Add(10 * time.Millisecond)
		otherThr := MintUUIDv7WithMinTs(curNow.UnixMilli())
		otherTurn := MintUUIDv7WithMinTs(curNow.UnixMilli() + 1)
		res, err := mgr.PrepareTurnState(ctx, PrepareInput{
			AccountID:           acctID,
			LogicalThreadID:     otherThr,
			RawClientThreadUUID: otherThr,
			TurnID:              otherTurn,
			RootTurnID:          otherTurn,
			SessionPoolSize:     4,
			TurnPoolSize:        5,
			TurnTTLMinutes:      10,
		})
		if err != nil || res.PoolDecision.TurnBorrowed {
			t.Fatalf("fill slot %d failed: err=%v dec=%+v", i, err, res.PoolDecision)
		}
		if i == 1 {
			mgr.ClearPoolSlotInFlight(ctx, acctID, res.PoolDecision.ThreadID)
		}
	}

	// Persist TurnState from Step 1 upstream response.
	_, _, err = mgr.UpdateThreadMetaCAS(ctx, acctID, mainLogical, curNow.UnixMilli(), nil, func(meta *ThreadMeta, _ bool) bool {
		meta.TurnState = "ts-step1-sticky"
		return true
	})
	if err != nil {
		t.Fatalf("UpdateThreadMetaCAS: %v", err)
	}

	// Step 2: Stateless tool continuation arrives with a DIFFERENT synthesized TurnID (T_hash_2) while all 5 slots are FULL!
	curNow = curNow.Add(50 * time.Millisecond)
	synthTurnStep2 := MintUUIDv7WithMinTs(curNow.UnixMilli())
	step2, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID:             acctID,
		LogicalThreadID:       mainLogical,
		SynthesizedThreadUUID: true,
		SynthesizedTurnUUID:   true,
		TurnID:                synthTurnStep2,
		ActiveTurnAnchor:      "anchor-u1",
		IsToolContinuation:    true,
		SessionPoolSize:       4,
		TurnPoolSize:          5,
		TurnTTLMinutes:        10,
	})
	if err != nil {
		t.Fatalf("step2: %v", err)
	}
	if step2.PoolDecision.TurnID != r0 || step2.PoolDecision.RootTurnID != r0 {
		t.Fatalf("step2 drifted TurnID/RootTurnID: got (%s, %s), want (%s, %s)",
			step2.PoolDecision.TurnID, step2.PoolDecision.RootTurnID, r0, r0)
	}
	if step2.PoolDecision.ParentTurnID != "" {
		t.Fatalf("F-01 regression: step2 fabricated self/false ParentTurnID=%q (turn_id=%q)!",
			step2.PoolDecision.ParentTurnID, step2.PoolDecision.TurnID)
	}
	if step2.PoolDecision.TurnBorrowed || step2.PoolDecision.TurnSlotNew || step2.PoolDecision.BorrowedSubagent != "" {
		t.Fatalf("F-01 regression: step2 falsely borrowed/allocated turn slot: %+v", step2.PoolDecision)
	}
	if step2.PoolDecision.ThreadID != thr0 || step2.ReplayTurnState != "ts-step1-sticky" {
		t.Fatalf("step2 lost ThreadID or ReplayTurnState: thr=%s ts=%s", step2.PoolDecision.ThreadID, step2.ReplayTurnState)
	}

	// Step 3 on a cold peer node B (empty L1): must STILL hit dual-indexed "turn:"+lower(r0) in Valkey with 0 self-parent!
	mgrB := NewManager(Config{
		Host:   host,
		Clock:  func() time.Time { return curNow },
		NodeID: "node-b",
	})
	defer func() { _ = mgrB.Shutdown(ctx) }()

	curNow = curNow.Add(50 * time.Millisecond)
	synthTurnStep3 := MintUUIDv7WithMinTs(curNow.UnixMilli())
	step3, err := mgrB.PrepareTurnState(ctx, PrepareInput{
		AccountID:             acctID,
		LogicalThreadID:       mainLogical,
		SynthesizedThreadUUID: true,
		SynthesizedTurnUUID:   true,
		TurnID:                synthTurnStep3,
		ActiveTurnAnchor:      "anchor-u1",
		IsToolContinuation:    true,
		SessionPoolSize:       4,
		TurnPoolSize:          5,
		TurnTTLMinutes:        10,
	})
	if err != nil {
		t.Fatalf("step3 on cold peer: %v", err)
	}
	if step3.PoolDecision.TurnID != r0 || step3.PoolDecision.RootTurnID != r0 || step3.PoolDecision.ParentTurnID != "" ||
		step3.PoolDecision.ThreadID != thr0 || step3.PoolDecision.TurnBorrowed || step3.ReplayTurnState != "ts-step1-sticky" {
		t.Fatalf("step3 on cold peer mismatched Step 1 lineage: %+v (replayTS=%q)", step3.PoolDecision, step3.ReplayTurnState)
	}
}

// TestF02AuxHelpersNeverCorruptActiveMainConversationThreadMeta verifies [P0] F-02 & [P2] F-12:
// Concurrent "memory", "memory_consolidation", and Claude Code PreferBorrow auxiliary requests
// carrying the main conversation's LogicalThreadID NEVER read, create, overwrite, or clear thr:meta!
func TestF02AuxHelpersNeverCorruptActiveMainConversationThreadMeta(t *testing.T) {
	ctx := context.Background()
	curNow := time.Date(2026, 12, 20, 13, 0, 0, 0, time.UTC)
	_, host := newTestHost(t)
	mgr := NewManager(Config{
		Host:   host,
		Clock:  func() time.Time { return curNow },
		NodeID: "node-1",
	})
	defer func() { _ = mgr.Shutdown(ctx) }()

	const acctID int64 = 202
	// 1. Pure aux request on a fresh account must NOT create any thr:meta key ([P2] F-12).
	pureAux, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID:             acctID,
		LogicalThreadID:       "pure-aux-logical",
		SynthesizedThreadUUID: true,
		SynthesizedTurnUUID:   true,
		RequestKind:           "memory_consolidation",
		SessionPoolSize:       4,
		TurnPoolSize:          5,
	})
	if err != nil {
		t.Fatalf("pureAux: %v", err)
	}
	if !pureAux.Meta.AuxHelper {
		t.Fatal("expected pureAux.Meta.AuxHelper == true")
	}
	if keys := mgr.DiscoverAccountThreadMetaKeys(ctx, acctID); len(keys) != 0 {
		t.Fatalf("IsAuxHelper created unexpected thr:meta keys: %v", keys)
	}

	// 2. Start an active multi-step tool turn on mainThread with PendingTurn and TurnState.
	mainLogical := MintUUIDv7WithMinTs(curNow.UnixMilli())
	mainTurn := MintUUIDv7WithMinTs(curNow.UnixMilli() + 10)
	step1, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID:           acctID,
		LogicalThreadID:     mainLogical,
		RawClientThreadUUID: mainLogical,
		TurnID:              mainTurn,
		RootTurnID:          mainTurn,
		ActiveTurnAnchor:    "main-anchor-1",
		WindowNumber:        4,
		SessionPoolSize:     4,
		TurnPoolSize:        5,
	})
	if err != nil {
		t.Fatalf("main step1: %v", err)
	}
	_, _, err = mgr.UpdateThreadMetaCAS(ctx, acctID, mainLogical, curNow.UnixMilli(), nil, func(meta *ThreadMeta, _ bool) bool {
		meta.TurnState = "ts-main-live"
		meta.PendingTurn = &PendingTurnAggregate{
			PendingTurnMeta: PendingTurnMeta{
				TurnID:   mainTurn,
				ThreadID: step1.PoolDecision.ThreadID,
			},
			PendingTurnStats: PendingTurnStats{
				PendingTools: []PendingToolRecord{
					{CallID: "call_bash_1", ToolName: "shell", Kind: "command", StartedAtMs: curNow.UnixMilli()},
				},
			},
		}
		return true
	})
	if err != nil {
		t.Fatalf("seed PendingTurn: %v", err)
	}
	rawBefore, foundBefore, _ := host.KV().Get(ctx, Namespace, KeyThreadMeta(acctID, mainLogical))
	if !foundBefore {
		t.Fatal("expected main thr:meta to exist")
	}

	// 3. Fire "memory", "memory_consolidation", and Claude Code PreferBorrow helper calls WITH mainLogical!
	for idx, auxIn := range []PrepareInput{
		{
			AccountID: acctID, LogicalThreadID: mainLogical, SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
			RequestKind: "memory", ActiveTurnAnchor: "different-aux-anchor", WindowNumber: 99,
			TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli() + 100), SessionPoolSize: 4, TurnPoolSize: 5,
		},
		{
			AccountID: acctID, LogicalThreadID: mainLogical, SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
			ThreadSource: "memory_consolidation", ActiveTurnAnchor: "different-aux-anchor-2",
			TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli() + 200), SessionPoolSize: 4, TurnPoolSize: 5,
		},
		{
			AccountID: acctID, LogicalThreadID: mainLogical, SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
			PreferBorrow: true, RequestKind: "", ActiveTurnAnchor: "claude-code-title-helper",
			TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli() + 300), SessionPoolSize: 4, TurnPoolSize: 5,
		},
	} {
		auxOut, err := mgr.PrepareTurnState(ctx, auxIn)
		if err != nil {
			t.Fatalf("aux %d: %v", idx, err)
		}
		if auxOut.PoolDecision.ThreadID == step1.PoolDecision.ThreadID {
			t.Fatalf("aux %d hijacked main conversation SessionSlot %q!", idx, step1.PoolDecision.ThreadID)
		}
		obs, ok := ParseObsContext(auxOut.ObsHeaderValue)
		if !ok || !obs.AuxHelper || !IsAuxHelper(obs.RequestKind, "", obs.AuxHelper, false) {
			t.Fatalf("aux %d ObsContext failed to round-trip AuxHelper status: %+v", idx, obs)
		}
		if obs.LogicalThreadID == mainLogical {
			t.Fatalf("aux %d ObsContext leaked mainLogical %q into LogicalThreadID!", idx, obs.LogicalThreadID)
		}
	}

	// Verify main conversation's thr:meta is byte-for-byte untouched!
	rawAfter, _, _ := host.KV().Get(ctx, Namespace, KeyThreadMeta(acctID, mainLogical))
	if string(rawAfter) != string(rawBefore) {
		t.Fatalf("F-02 regression: aux helpers mutated main thr:meta!\nbefore: %s\nafter:  %s", rawBefore, rawAfter)
	}

	// Step 2 continuation of main conversation still gets exact TurnState, TurnID, and WindowNumber=4 (not 99)!
	cont, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID:             acctID,
		LogicalThreadID:       mainLogical,
		SynthesizedThreadUUID: true,
		SynthesizedTurnUUID:   true,
		TurnID:                MintUUIDv7WithMinTs(curNow.UnixMilli() + 500),
		IsToolContinuation:    true,
		SessionPoolSize:       4,
		TurnPoolSize:          5,
	})
	if err != nil {
		t.Fatalf("main step2 continuation: %v", err)
	}
	if cont.ReplayTurnState != "ts-main-live" || cont.PoolDecision.TurnID != mainTurn || cont.MinWindowNumber != 4 {
		t.Fatalf("main continuation corrupted: ts=%q turn=%q win=%d", cont.ReplayTurnState, cont.PoolDecision.TurnID, cont.MinWindowNumber)
	}
}

type failingCASKV struct {
	pluginsdk.KV
	mu          sync.Mutex
	forceReject bool
}

func (f *failingCASKV) CompareAndSwap(ctx context.Context, ns, key string, req pluginsdk.KVCASRequest) (pluginsdk.KVCASResult, error) {
	f.mu.Lock()
	reject := f.forceReject && strings.HasPrefix(key, "cli:pool:")
	f.mu.Unlock()
	if reject {
		cur, found, err := f.KV.Get(ctx, ns, key)
		return pluginsdk.KVCASResult{Swapped: false, Found: found, Current: cur}, err
	}
	return pluginsdk.KVCompareAndSwap(ctx, f.KV, ns, key, req)
}

type failingCASHost struct {
	pluginsdk.Host
	kv *failingCASKV
}

func (h *failingCASHost) KV() pluginsdk.KV { return h.kv }

// TestF11CASContentionBorrowsCommittedTurnSlot verifies [P2] F-11:
// When CAS retries exhaust against cli:pool:<acct> while node B's local L1 is empty,
// BorrowReadOnlyOnContention borrows an authoritative committed RootTurnSlot from Valkey
// instead of minting an uncommitted 6th root_turn_id!
func TestF11CASContentionBorrowsCommittedTurnSlot(t *testing.T) {
	ctx := context.Background()
	curNow := time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC)
	_, baseHost := newTestHost(t)

	// Seed 1 committed RootTurnSlot in Valkey via Node A.
	mgrA := NewManager(Config{Host: baseHost, Clock: func() time.Time { return curNow }, NodeID: "node-a"})
	defer func() { _ = mgrA.Shutdown(ctx) }()
	const acctID int64 = 303
	seedThr := MintUUIDv7WithMinTs(curNow.UnixMilli())
	seedTurn := MintUUIDv7WithMinTs(curNow.UnixMilli() + 5)
	seeded, err := mgrA.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: seedThr, RawClientThreadUUID: seedThr,
		TurnID: seedTurn, RootTurnID: seedTurn, SessionPoolSize: 4, TurnPoolSize: 5,
	})
	if err != nil {
		t.Fatalf("seed turn: %v", err)
	}

	// Node B starts with empty L1 and encounters 100% CAS contention on cli:pool:303.
	fkv := &failingCASKV{KV: baseHost.KV(), forceReject: true}
	mgrB := NewManager(Config{Host: &failingCASHost{Host: baseHost, kv: fkv}, Clock: func() time.Time { return curNow }, NodeID: "node-b"})
	defer func() { _ = mgrB.Shutdown(ctx) }()

	candThr := MintUUIDv7WithMinTs(curNow.UnixMilli() + 100)
	candTurn := MintUUIDv7WithMinTs(curNow.UnixMilli() + 110)
	contOut, err := mgrB.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: candThr, RawClientThreadUUID: candThr,
		TurnID: candTurn, RootTurnID: candTurn, SessionPoolSize: 4, TurnPoolSize: 5,
	})
	if err != nil {
		t.Fatalf("contention PrepareTurnState: %v", err)
	}
	if contOut.PoolDecision.RootTurnID != seeded.PoolDecision.RootTurnID || !contOut.PoolDecision.TurnBorrowed ||
		contOut.PoolDecision.TurnID == contOut.PoolDecision.RootTurnID {
		t.Fatalf("F-11 regression: expected read-only borrow of committed RootTurnID %q, got %+v",
			seeded.PoolDecision.RootTurnID, contOut.PoolDecision)
	}
}

func TestPoolProbeOverflowSubagentAndFailoverParity(t *testing.T) {
	ctx := context.Background()
	curNow := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)
	_, host := newTestHost(t)
	mgr := NewManager(Config{Host: host, Clock: func() time.Time { return curNow }, NodeID: "node-1"})
	defer func() { _ = mgr.Shutdown(ctx) }()

	// 1. 16 concurrent probes on a cold account mint 16 distinct monotonic real-time UUIDv7 TurnIDs with 0 cli:pool writes.
	const probeAcct int64 = 401
	seenProbeTurns := make(map[string]struct{}, 16)
	var prevProbeTs int64
	for i := range 16 {
		out, err := mgr.PrepareTurnState(ctx, PrepareInput{
			AccountID: probeAcct, LogicalThreadID: fmt.Sprintf("p-%d", i), IsProbe: true,
			SessionPoolSize: 4, TurnPoolSize: 5,
		})
		if err != nil {
			t.Fatalf("probe %d: %v", i, err)
		}
		thrID, turnID := out.PoolDecision.ThreadID, out.PoolDecision.TurnID
		if !IsPlausibleUUIDv7(thrID) || !IsPlausibleUUIDv7(turnID) {
			t.Fatalf("probe %d produced non-UUIDv7 IDs: thr=%q turn=%q", i, thrID, turnID)
		}
		if _, dup := seenProbeTurns[turnID]; dup {
			t.Fatalf("probe %d collided TurnID %q", i, turnID)
		}
		seenProbeTurns[turnID] = struct{}{}
		turnTs := UUIDv7TimestampMs(turnID)
		if UUIDv7TimestampMs(thrID) >= turnTs || turnTs <= prevProbeTs || turnTs < curNow.UnixMilli() {
			t.Fatalf("probe %d broke timestamp monotonicity: thrTs=%d turnTs=%d prev=%d now=%d",
				i, UUIDv7TimestampMs(thrID), turnTs, prevProbeTs, curNow.UnixMilli())
		}
		prevProbeTs = turnTs
	}
	if _, found, _ := host.KV().Get(ctx, Namespace, KeyPool(probeAcct)); found {
		t.Fatal("IsProbe must never write cli:pool")
	}

	// 2. 6 user turns on same thread: first 5 passthrough, 6th borrows turn 0 without fake collab_spawn;
	// probes on active userAcct read-only borrow active SessionSlot & RootTurnSlot with 0 cli:pool CAS writes;
	// cross-account failover on account 403 isolates thread & turn IDs!
	const userAcct int64 = 402
	uThr := MintUUIDv7WithMinTs(curNow.UnixMilli())
	turns := make([]string, 6)
	activeRoots := make(map[string]bool, 5)
	for i := range 6 {
		turns[i] = MintUUIDv7WithMinTs(curNow.UnixMilli() + int64(10+i*10))
		out, err := mgr.PrepareTurnState(ctx, PrepareInput{
			AccountID: userAcct, LogicalThreadID: uThr, RawClientThreadUUID: uThr,
			RawClientTurnID: turns[i], TurnID: turns[i], RootTurnID: turns[i],
			SessionPoolSize: 4, TurnPoolSize: 5, TurnTTLMinutes: 10,
		})
		if err != nil {
			t.Fatalf("turn %d: %v", i, err)
		}
		if i < 5 {
			activeRoots[turns[i]] = true
		}
		if i < 5 && (out.PoolDecision.TurnBorrowed || out.PoolDecision.TurnID != turns[i]) {
			t.Fatalf("turn %d should pass through unchanged: %+v", i, out.PoolDecision)
		}
		if i == 5 && (!out.PoolDecision.TurnBorrowed || out.PoolDecision.RootTurnID != turns[0] || out.PoolDecision.BorrowedSubagent != "") {
			t.Fatalf("turn 5 overflow should borrow turns[0] on same thread without fake collab_spawn: %+v", out.PoolDecision)
		}
	}

	rawPoolBeforeProbe, foundPool, _ := host.KV().Get(ctx, Namespace, KeyPool(userAcct))
	if !foundPool {
		t.Fatal("expected active cli:pool on userAcct")
	}
	peerMgr := NewManager(Config{Host: host, Clock: func() time.Time { return curNow }, NodeID: "node-peer-ro"})
	defer func() { _ = peerMgr.Shutdown(ctx) }()
	for idx, m := range []*Manager{mgr, peerMgr} {
		pOut, err := m.PrepareTurnState(ctx, PrepareInput{
			AccountID: userAcct, LogicalThreadID: fmt.Sprintf("active-probe-%d", idx), IsProbe: true,
			SessionPoolSize: 4, TurnPoolSize: 5,
		})
		if err != nil {
			t.Fatalf("active probe %d: %v", idx, err)
		}
		dec := pOut.PoolDecision
		if dec.ThreadID != uThr || !dec.TurnBorrowed || !activeRoots[dec.RootTurnID] || dec.ParentTurnID == "" ||
			dec.TurnID == dec.RootTurnID || UUIDv7TimestampMs(dec.TurnID) <= UUIDv7TimestampMs(dec.RootTurnID) {
			t.Fatalf("active probe %d failed to read-only borrow active SessionSlot/RootTurnSlot: %+v", idx, dec)
		}
	}
	rawPoolAfterProbe, _, _ := host.KV().Get(ctx, Namespace, KeyPool(userAcct))
	if string(rawPoolAfterProbe) != string(rawPoolBeforeProbe) {
		t.Fatalf("active IsProbe mutated cli:pool!\nbefore: %s\nafter:  %s", rawPoolBeforeProbe, rawPoolAfterProbe)
	}

	failover, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: 403, LogicalThreadID: uThr, RawClientThreadUUID: uThr,
		TurnID: turns[0], RootTurnID: turns[0], SessionPoolSize: 4, TurnPoolSize: 5,
	})
	if err != nil || !failover.CrossAccountFailover || failover.PoolDecision.ThreadID == uThr || failover.PoolDecision.TurnID == turns[0] {
		raw, _ := json.Marshal(failover.PoolDecision)
		t.Fatalf("expected cross-account failover isolation, err=%v failover=%v dec=%s", err, failover.CrossAccountFailover, raw)
	}
}

type casCountingKV struct {
	pluginsdk.KV
	poolCAS func()
}

func (c *casCountingKV) CompareAndSwap(ctx context.Context, ns, key string, req pluginsdk.KVCASRequest) (pluginsdk.KVCASResult, error) {
	if strings.HasPrefix(key, "cli:pool:") && c.poolCAS != nil {
		c.poolCAS()
	}
	return pluginsdk.KVCompareAndSwap(ctx, c.KV, ns, key, req)
}

type casCountingHost struct {
	pluginsdk.Host
	kv *casCountingKV
}

func (h *casCountingHost) KV() pluginsdk.KV { return h.kv }

// TestStatelessSubagentMultiStepToolLoopsZeroMisses verifies [P1] #1:
// 3-step stateless subagent tool loops (IsSubagent == true && SynthesizedTurnUUID == true)
// BOTH with ParentThreadID (Claude Code Task subagent) AND without ParentThreadID/ParentTurnID
// (x-openai-subagent: review) hit CanSatisfyFromL1, TurnRoutes, and RootLineage on Step 2 & Step 3
// with 0 L1 MISS, 0 extra cli:pool CAS writes, and 0 extra RootTurnSlot burned!
func TestStatelessSubagentMultiStepToolLoopsZeroMisses(t *testing.T) {
	ctx := context.Background()
	curNow := time.Date(2026, 12, 20, 15, 30, 0, 0, time.UTC)
	_, baseHost := newTestHost(t)
	var poolCASCount int
	ckv := &casCountingKV{KV: baseHost.KV(), poolCAS: func() { poolCASCount++ }}
	host := &casCountingHost{Host: baseHost, kv: ckv}

	mgr := NewManager(Config{
		Host:   host,
		Clock:  func() time.Time { return curNow },
		NodeID: "node-sub",
	})
	defer func() { _ = mgr.Shutdown(ctx) }()

	countLiveTurnSlots := func(acctID int64) int {
		raw, found, err := baseHost.KV().Get(ctx, Namespace, KeyPool(acctID))
		if err != nil || !found {
			t.Fatalf("read pool %d: found=%v err=%v", acctID, found, err)
		}
		var ps AccountPoolState
		if err := json.Unmarshal(raw, &ps); err != nil {
			t.Fatalf("unmarshal pool: %v", err)
		}
		live := 0
		for _, sl := range ps.TurnSlots {
			if sl != nil {
				live++
			}
		}
		return live
	}

	// Case 1: With ParentThreadID (Claude Code Task subagent).
	t.Run("WithParentThreadID_ClaudeCodeTaskSubagent", func(t *testing.T) {
		const acctID int64 = 801
		parentLogical := "cc-main-thread-logical"
		subLogical := "cc-task-subagent-logical"

		// Seed active parent thread in Slot 0.
		parentStep, err := mgr.PrepareTurnState(ctx, PrepareInput{
			AccountID:             acctID,
			LogicalThreadID:       parentLogical,
			SynthesizedThreadUUID: true,
			SynthesizedTurnUUID:   true,
			TurnID:                MintUUIDv7WithMinTs(curNow.UnixMilli() - 200),
			ActiveTurnAnchor:      "parent-anchor",
			SessionPoolSize:       4,
			TurnPoolSize:          5,
			TurnTTLMinutes:        10,
		})
		if err != nil {
			t.Fatalf("parentStep: %v", err)
		}
		if got := countLiveTurnSlots(acctID); got != 1 {
			t.Fatalf("expected 1 live RootTurnSlot after parent, got %d", got)
		}

		// Step 1 of Claude Code Task subagent.
		curNow = curNow.Add(20 * time.Millisecond)
		step1, err := mgr.PrepareTurnState(ctx, PrepareInput{
			AccountID:             acctID,
			LogicalThreadID:       subLogical,
			ParentThreadID:        parentLogical,
			SynthesizedThreadUUID: true,
			SynthesizedTurnUUID:   true,
			IsSubagent:            true,
			TurnID:                MintUUIDv7WithMinTs(curNow.UnixMilli()),
			ActiveTurnAnchor:      "sub-task-anchor-1",
			SessionPoolSize:       4,
			TurnPoolSize:          5,
			TurnTTLMinutes:        10,
			PrepareTurnContext: PrepareTurnContext{
				LogicalSessionID: parentLogical,
				Subagent:         "collab_spawn",
			},
		})
		if err != nil {
			t.Fatalf("sub step1: %v", err)
		}
		if step1.PoolDecision.ParentThreadID != parentStep.PoolDecision.ThreadID ||
			step1.PoolDecision.RootTurnID != parentStep.PoolDecision.RootTurnID ||
			step1.PoolDecision.TurnID == step1.PoolDecision.RootTurnID {
			t.Fatalf("unexpected sub step1 lineage: sub=%+v parent=%+v", step1.PoolDecision, parentStep.PoolDecision)
		}
		slotsAfterStep1 := countLiveTurnSlots(acctID)
		if slotsAfterStep1 != 1 {
			t.Fatalf("sub step1 should reuse parent RootTurnSlot (want 1 live slot, got %d)", slotsAfterStep1)
		}

		// Steps 2 & 3: stateless tool continuations with fresh synthesized TurnIDs MUST hit L1 with 0 cli:pool CAS and 0 extra slots!
		casBeforeCont := poolCASCount
		for stepNum := 2; stepNum <= 3; stepNum++ {
			curNow = curNow.Add(30 * time.Millisecond)
			stepN, err := mgr.PrepareTurnState(ctx, PrepareInput{
				AccountID:             acctID,
				LogicalThreadID:       subLogical,
				ParentThreadID:        parentLogical,
				SynthesizedThreadUUID: true,
				SynthesizedTurnUUID:   true,
				IsSubagent:            true,
				IsToolContinuation:    true,
				TurnID:                MintUUIDv7WithMinTs(curNow.UnixMilli()),
				ActiveTurnAnchor:      "sub-task-anchor-1",
				SessionPoolSize:       4,
				TurnPoolSize:          5,
				TurnTTLMinutes:        10,
				PrepareTurnContext: PrepareTurnContext{
					LogicalSessionID: parentLogical,
					Subagent:         "collab_spawn",
				},
			})
			if err != nil {
				t.Fatalf("sub step%d: %v", stepNum, err)
			}
			if stepN.PoolDecision.ThreadID != step1.PoolDecision.ThreadID ||
				stepN.PoolDecision.SessionID != step1.PoolDecision.SessionID ||
				stepN.PoolDecision.ParentThreadID != step1.PoolDecision.ParentThreadID ||
				stepN.PoolDecision.RootTurnID != step1.PoolDecision.RootTurnID ||
				stepN.PoolDecision.TurnID != step1.PoolDecision.TurnID ||
				stepN.PoolDecision.ParentTurnID != step1.PoolDecision.ParentTurnID {
				t.Fatalf("sub step%d lineage drifted:\ngot:  %+v\nwant: %+v", stepNum, stepN.PoolDecision, step1.PoolDecision)
			}
			if poolCASCount != casBeforeCont {
				t.Fatalf("sub step%d missed CanSatisfyFromL1 / dirty=false (triggered %d cli:pool CAS writes, want 0)", stepNum, poolCASCount-casBeforeCont)
			}
			if got := countLiveTurnSlots(acctID); got != 1 {
				t.Fatalf("sub step%d burned extra RootTurnSlot (got %d live slots, want 1)", stepNum, got)
			}
		}
	})

	// Case 2: Without ParentThreadID / ParentTurnID (x-openai-subagent: review).
	t.Run("WithoutParentThreadOrTurn_SubagentReview", func(t *testing.T) {
		const acctID int64 = 802
		reviewLogical := "stateless-review-subagent"

		curNow = curNow.Add(20 * time.Millisecond)
		step1, err := mgr.PrepareTurnState(ctx, PrepareInput{
			AccountID:             acctID,
			LogicalThreadID:       reviewLogical,
			SynthesizedThreadUUID: true,
			SynthesizedTurnUUID:   true,
			IsSubagent:            true,
			TurnID:                MintUUIDv7WithMinTs(curNow.UnixMilli()),
			ActiveTurnAnchor:      "review-anchor-1",
			ThreadSource:          "subagent",
			SessionPoolSize:       4,
			TurnPoolSize:          5,
			TurnTTLMinutes:        10,
			PrepareTurnContext: PrepareTurnContext{
				Subagent: "review",
			},
		})
		if err != nil {
			t.Fatalf("review step1: %v", err)
		}
		if step1.PoolDecision.RootTurnID == "" || step1.PoolDecision.TurnID == "" ||
			step1.PoolDecision.TurnID == step1.PoolDecision.RootTurnID {
			t.Fatalf("unexpected review step1 decision: %+v", step1.PoolDecision)
		}
		if got := countLiveTurnSlots(acctID); got != 1 {
			t.Fatalf("expected exactly 1 RootTurnSlot used on review step1, got %d", got)
		}

		casBeforeCont := poolCASCount
		for stepNum := 2; stepNum <= 3; stepNum++ {
			curNow = curNow.Add(30 * time.Millisecond)
			stepN, err := mgr.PrepareTurnState(ctx, PrepareInput{
				AccountID:             acctID,
				LogicalThreadID:       reviewLogical,
				SynthesizedThreadUUID: true,
				SynthesizedTurnUUID:   true,
				IsSubagent:            true,
				IsToolContinuation:    true,
				TurnID:                MintUUIDv7WithMinTs(curNow.UnixMilli()),
				ActiveTurnAnchor:      "review-anchor-1",
				ThreadSource:          "subagent",
				SessionPoolSize:       4,
				TurnPoolSize:          5,
				TurnTTLMinutes:        10,
				PrepareTurnContext: PrepareTurnContext{
					Subagent: "review",
				},
			})
			if err != nil {
				t.Fatalf("review step%d: %v", stepNum, err)
			}
			if stepN.PoolDecision.ThreadID != step1.PoolDecision.ThreadID ||
				stepN.PoolDecision.RootTurnID != step1.PoolDecision.RootTurnID ||
				stepN.PoolDecision.TurnID != step1.PoolDecision.TurnID ||
				stepN.PoolDecision.ParentTurnID != step1.PoolDecision.ParentTurnID {
				t.Fatalf("review step%d lineage drifted:\ngot:  %+v\nwant: %+v", stepNum, stepN.PoolDecision, step1.PoolDecision)
			}
			if poolCASCount != casBeforeCont {
				t.Fatalf("review step%d missed CanSatisfyFromL1 / dirty=false (triggered %d cli:pool CAS writes, want 0)", stepNum, poolCASCount-casBeforeCont)
			}
			if got := countLiveTurnSlots(acctID); got != 1 {
				t.Fatalf("review step%d burned extra RootTurnSlot (got %d live slots, want 1)", stepNum, got)
			}
		}
	})
}
