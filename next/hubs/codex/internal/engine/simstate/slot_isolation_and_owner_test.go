package simstate

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestMultiKeyCrossAccountPrecheckSingleBatch(t *testing.T) {
	uValid := "01970000-0000-7000-8000-000000000111"
	ckUpper := "ck_0123456789ABCDEF0123456789ABCDEF"
	if got, ok := KeyThreadOwner(uValid); !ok || got != "thr:owner:"+uValid {
		t.Fatalf("KeyThreadOwner(uuid) = (%q, %v)", got, ok)
	}
	if got, ok := KeyThreadOwner(ckUpper); !ok || got != "thr:owner:"+strings.ToLower(ckUpper) {
		t.Fatalf("KeyThreadOwner(ck) = (%q, %v)", got, ok)
	}
	for _, invalid := range []string{
		"", "not-a-uuid", "ck_short", "ck_0123456789abcdef0123456789abcdeg",
		"ck_0123456789abcdef0123456789abcdef0",
	} {
		if k, ok := KeyThreadOwner(invalid); ok || k != "" || IsValidOwnerKey(invalid) {
			t.Fatalf("expected invalid owner key %q to be rejected", invalid)
		}
	}

	ctx := context.Background()
	curNow := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	_, baseHost := newTestHost(t)
	ckv := &countingGetManyKV{KV: baseHost.KV()}
	host := &countingHost{Host: baseHost, kv: ckv}

	mgrA := NewManager(Config{Host: host, Clock: func() time.Time { return curNow }, NodeID: "node-a"})
	defer func() { _ = mgrA.Shutdown(ctx) }()
	mgrB := NewManager(Config{Host: host, Clock: func() time.Time { return curNow }, NodeID: "node-b"})
	defer func() { _ = mgrB.Shutdown(ctx) }()

	// 1. Non-UUIDv7 "ck_<32hex>" session ownership across accounts.
	ckMain := "ck_fedcba9876543210fedcba9876543210"
	failA, knownA := mgrA.PrecheckRequestFull(ctx, 10, ckMain, "", "", "")
	if failA || knownA != nil {
		t.Fatalf("first claim on acct 10 should not fail over: fail=%v known=%+v", failA, knownA)
	}
	failB, _ := mgrB.PrecheckRequestFull(ctx, 20, ckMain, "", "", "")
	if !failB {
		t.Fatal("expected cross-account failover for ck_<32hex> owned by acct 10 when arriving on acct 20")
	}

	// 2. Single GetMany batch read for kMain + kParent + kFork + kPrev, read-only on parent/fork!
	parentThr := MintUUIDv7WithMinTs(curNow.UnixMilli())
	forkThr := MintUUIDv7WithMinTs(curNow.UnixMilli() + 5)
	if f, _ := mgrA.PrecheckRequestFull(ctx, 10, parentThr, "", "", ""); f {
		t.Fatal("unexpected failover seeding parentThr on acct 10")
	}
	if f, _ := mgrA.PrecheckRequestFull(ctx, 10, forkThr, "", "", ""); f {
		t.Fatal("unexpected failover seeding forkThr on acct 10")
	}
	mgrA.PersistResponseLineage(ctx, 20, "resp_prev_b", ResponseLineage{ThreadID: parentThr, TurnID: forkThr})

	childThr := MintUUIDv7WithMinTs(curNow.UnixMilli() + 20)
	ckv.resetFetched()
	beforeBatch := ckv.getManyCalls.Load()
	failChild, knownPrev := mgrB.PrecheckRequestFull(ctx, 20, childThr, parentThr, forkThr, "resp_prev_b")
	afterBatch := ckv.getManyCalls.Load()
	if afterBatch-beforeBatch != 1 {
		t.Fatalf("expected exactly 1 GetMany batch RPC on cold node B, got %d (keys=%v)", afterBatch-beforeBatch, ckv.snapshotFetched())
	}
	if !failChild || knownPrev == nil || knownPrev.ThreadID != parentThr {
		t.Fatalf("expected failover=true and non-nil knownPrev, got fail=%v known=%+v", failChild, knownPrev)
	}
	// On cold node C when childThr is already claimed, total KV reads (Get + GetMany) == 1!
	mgrC := NewManager(Config{Host: host, Clock: func() time.Time { return curNow }, NodeID: "node-c"})
	defer func() { _ = mgrC.Shutdown(ctx) }()
	beforeTotal := ckv.getCalls.Load()
	if fC, prevC := mgrC.PrecheckRequestFull(ctx, 20, childThr, parentThr, forkThr, "resp_prev_b"); !fC || prevC == nil {
		t.Fatalf("expected cold node C failover=true and non-nil prevC, got fail=%v prev=%+v", fC, prevC)
	}
	if gotReads := ckv.getCalls.Load() - beforeTotal; gotReads != 1 {
		t.Fatalf("expected 1 total KV read RPC on cold node C when owner exists, got %d", gotReads)
	}
	// Verify childThr was claimed by acct 20 while parentThr and forkThr remained owned by acct 10!
	kChild, _ := KeyThreadOwner(childThr)
	kParent, _ := KeyThreadOwner(parentThr)
	kFork, _ := KeyThreadOwner(forkThr)
	for _, tc := range []struct {
		key      string
		wantAcct string
	}{
		{kChild, "20"},
		{kParent, "10"},
		{kFork, "10"},
	} {
		raw, found, err := baseHost.KV().Get(ctx, Namespace, tc.key)
		if err != nil || !found || string(raw) != tc.wantAcct {
			t.Fatalf("owner key %s = %q (found=%v err=%v), want %q", tc.key, raw, found, err, tc.wantAcct)
		}
	}

	// 3. Fork-only cross-account failover via PrepareTurnState forces salted non-passthrough IDs.
	forkChild := MintUUIDv7WithMinTs(curNow.UnixMilli() + 30)
	forkTurn := MintUUIDv7WithMinTs(curNow.UnixMilli() + 31)
	out, err := mgrB.PrepareTurnState(ctx, PrepareInput{
		AccountID: 20, LogicalThreadID: forkChild, RawClientThreadUUID: forkChild,
		RawClientTurnID: forkTurn, TurnID: forkTurn, RootTurnID: forkTurn,
		RawClientForkedUUID: forkThr, SessionPoolSize: 4, TurnPoolSize: 5,
	})
	if err != nil || !out.CrossAccountFailover || out.PoolDecision.ThreadID == forkChild || out.PoolDecision.TurnID == forkTurn {
		t.Fatalf("expected fork cross-account failover to salt IDs: err=%v failover=%v dec=%+v", err, out.CrossAccountFailover, out.PoolDecision)
	}
}

func TestFastClockClientUUIDv7NeverPoisonsPoolTimestamps(t *testing.T) {
	ctx := context.Background()
	curNow := time.Date(2026, 12, 21, 11, 0, 0, 0, time.UTC)
	_, host := newTestHost(t)
	mgr := NewManager(Config{Host: host, Clock: func() time.Time { return curNow }, NodeID: "node-1"})
	defer func() { _ = mgr.Shutdown(ctx) }()

	const acctID int64 = 510
	nowMs := curNow.UnixMilli()
	fastThread := MintUUIDv7WithMinTs(nowMs + 90_000)
	fastTurn := MintUUIDv7WithMinTs(nowMs + 90_050)

	out1, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: fastThread, RawClientThreadUUID: fastThread,
		RawClientTurnID: fastTurn, TurnID: fastTurn, RootTurnID: fastTurn,
		SessionPoolSize: 4, TurnPoolSize: 5, TurnTTLMinutes: 10,
	})
	if err != nil {
		t.Fatalf("fast-clock PrepareTurnState: %v", err)
	}
	if out1.PoolDecision.ThreadID == fastThread || out1.PoolDecision.TurnID == fastTurn {
		t.Fatalf("fast-clock +90s UUIDv7 must not pass through: dec=%+v", out1.PoolDecision)
	}
	if ts := UUIDv7TimestampMs(out1.PoolDecision.ThreadID); ts > nowMs+100 {
		t.Fatalf("minted ThreadID timestamp poisoned into future: %d (now=%d)", ts, nowMs)
	}
	if ts := UUIDv7TimestampMs(out1.PoolDecision.TurnID); ts > nowMs+100 {
		t.Fatalf("minted TurnID timestamp poisoned into future: %d (now=%d)", ts, nowMs)
	}

	// Next normal-clock conversation 10ms later must also mint timestamps near nowMs+10, not +90s!
	curNow = curNow.Add(10 * time.Millisecond)
	out2, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: "normal-conv-2",
		SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli()), SessionPoolSize: 4, TurnPoolSize: 5,
	})
	if err != nil {
		t.Fatalf("second PrepareTurnState: %v", err)
	}
	if UUIDv7TimestampMs(out2.PoolDecision.ThreadID) > curNow.UnixMilli()+100 ||
		UUIDv7TimestampMs(out2.PoolDecision.TurnID) > curNow.UnixMilli()+100 {
		t.Fatalf("pool SessionLastTs/TurnLastTs was poisoned by earlier fast-clock client: dec=%+v", out2.PoolDecision)
	}
}

func TestIdleSessionSlotEvictionMintsFreshThreadAndLocksHistoryInit(t *testing.T) {
	ctx := context.Background()
	curNow := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	_, host := newTestHost(t)
	mgr := NewManager(Config{Host: host, Clock: func() time.Time { return curNow }, NodeID: "node-1"})
	defer func() { _ = mgr.Shutdown(ctx) }()

	const acctID int64 = 520
	slotIDs := make([]string, 4)
	seen := make(map[string]bool, 6)
	for i := range 4 {
		curNow = curNow.Add(10 * time.Millisecond)
		u := fmt.Sprintf("user-conv-%d", i)
		out, err := mgr.PrepareTurnState(ctx, PrepareInput{
			AccountID: acctID, LogicalThreadID: u, SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
			TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli()), SessionPoolSize: 4, TurnPoolSize: 5,
		})
		if err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
		slotIDs[i] = out.PoolDecision.ThreadID
		seen[slotIDs[i]] = true
		if !out.PoolDecision.SessionSlotNew || out.MinWindowNumber != 0 || out.LockedHistoryInit != "" {
			t.Fatalf("initial slot %d expected new slot window 0, got new=%v win=%d hist=%q",
				i, out.PoolDecision.SessionSlotNew, out.MinWindowNumber, out.LockedHistoryInit)
		}
		mgr.ClearPoolSlotInFlightTurn(ctx, acctID, slotIDs[i], out.PoolDecision.TurnID)
	}

	// [P0-3] User 4 arrives when all 4 slots are IDLE -> evicts LRU Slot 0, MUST mint a brand-new ThreadID
	// (NEVER reusing user-conv-0's slotIDs[0]!), reset WindowNumber=0,HistoryInit="new", SessionSlotNew=true!
	curNow = curNow.Add(20 * time.Millisecond)
	out4, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: "user-conv-4", SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli()), SessionPoolSize: 4, TurnPoolSize: 5,
		PrepareTurnContext: PrepareTurnContext{HistoryInit: "new"},
	})
	if err != nil {
		t.Fatalf("evict idle slot: %v", err)
	}
	if seen[out4.PoolDecision.ThreadID] || !out4.PoolDecision.SessionSlotNew || out4.PoolDecision.SessionReused ||
		out4.PoolDecision.BorrowedSubagent != "" || out4.MinWindowNumber != 0 || out4.LockedHistoryInit != "new" {
		t.Fatalf("[P0-3] expected fresh ThreadID with win=0 hist=new SessionSlotNew=true, got thr=%s (oldS0=%s) win=%d hist=%q dec=%+v",
			out4.PoolDecision.ThreadID, slotIDs[0], out4.MinWindowNumber, out4.LockedHistoryInit, out4.PoolDecision)
	}
	seen[out4.PoolDecision.ThreadID] = true

	// Subsequent turn on user-conv-4 attempting to flip HistoryInit="forked" MUST keep LockedHistoryInit="new"!
	curNow = curNow.Add(15 * time.Millisecond)
	out4Turn2, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: "user-conv-4", SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli()), SessionPoolSize: 4, TurnPoolSize: 5,
		PrepareTurnContext: PrepareTurnContext{HistoryInit: "forked"},
	})
	if err != nil {
		t.Fatalf("user-conv-4 turn 2: %v", err)
	}
	if out4Turn2.PoolDecision.ThreadID != out4.PoolDecision.ThreadID || out4Turn2.LockedHistoryInit != "new" {
		t.Fatalf("expected immutable LockedHistoryInit=new on same SessionSlot, got thr=%s hist=%q",
			out4Turn2.PoolDecision.ThreadID, out4Turn2.LockedHistoryInit)
	}
	mgr.ClearPoolSlotInFlightTurn(ctx, acctID, out4Turn2.PoolDecision.ThreadID, out4Turn2.PoolDecision.TurnID)

	rawPool, _, _ := host.KV().Get(ctx, Namespace, KeyPool(acctID))
	var ps AccountPoolState
	if err := json.Unmarshal(rawPool, &ps); err != nil {
		t.Fatalf("unmarshal pool: %v", err)
	}
	ret0, hasRet0 := ps.SessionRoutes["user-conv-0"]
	if !hasRet0 || ret0.SlotIdx != evictedSessionRouteSlotIdx || ret0.ID != slotIDs[0] || ret0.HistoryInit != "cold_resume" {
		t.Fatalf("expected SessionRoutes[user-conv-0] retained for 4h with original ID=%s and cold_resume, got ok=%v route=%+v",
			slotIDs[0], hasRet0, ret0)
	}
	if ps.SessionSlots[0].BoundLogical != "user-conv-4" || ps.SessionSlots[0].ID != out4.PoolDecision.ThreadID ||
		ps.SessionSlots[0].MaxWindowNumber != 0 || ps.SessionSlots[0].HistoryInit != "new" {
		t.Fatalf("unexpected evicted slot 0 state: %+v", ps.SessionSlots[0])
	}

	// User 0 returns within 4h (even with default HistoryInit="new") -> reloads onto idle Slot 1
	// REUSING original slotIDs[0] and locking HistoryInit="cold_resume"!
	curNow = curNow.Add(20 * time.Millisecond)
	out0Return, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: "user-conv-0", SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli()), SessionPoolSize: 4, TurnPoolSize: 5,
		PrepareTurnContext: PrepareTurnContext{HistoryInit: "new", HasHistory: true},
	})
	if err != nil {
		t.Fatalf("user 0 return within 4h: %v", err)
	}
	if out0Return.PoolDecision.ThreadID != slotIDs[0] || !out0Return.PoolDecision.SessionReused ||
		out0Return.PoolDecision.SessionSlotNew || out0Return.LockedHistoryInit != "cold_resume" {
		t.Fatalf("expected user 0 returning within 4h to reuse ThreadID %s with cold_resume, got thr=%s dec=%+v hist=%q",
			slotIDs[0], out0Return.PoolDecision.ThreadID, out0Return.PoolDecision, out0Return.LockedHistoryInit)
	}
	mgr.ClearPoolSlotInFlightTurn(ctx, acctID, out0Return.PoolDecision.ThreadID, out0Return.PoolDecision.TurnID)

	// User 1 (displaced into 4h SessionRoutes when User 0 reloaded onto Slot 1) returns AFTER >4h TTL -> mints fresh ThreadID!
	curNow = curNow.Add(4*time.Hour + time.Minute)
	out1Expired, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: "user-conv-1", SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli()), SessionPoolSize: 4, TurnPoolSize: 5,
		PrepareTurnContext: PrepareTurnContext{HistoryInit: "resumed"},
	})
	if err != nil {
		t.Fatalf("user 1 return after >4h: %v", err)
	}
	if seen[out1Expired.PoolDecision.ThreadID] || !out1Expired.PoolDecision.SessionSlotNew ||
		out1Expired.LockedHistoryInit != "resumed" {
		t.Fatalf("expected user 1 returning after >4h TTL to mint fresh ThreadID, got thr=%s (oldS1=%s) dec=%+v hist=%q",
			out1Expired.PoolDecision.ThreadID, slotIDs[1], out1Expired.PoolDecision, out1Expired.LockedHistoryInit)
	}

	// Prewarm-only slot leaves HistoryInit unlocked until Turn 1 claims it.
	var unclaimedPool AccountPoolState
	pCfg := NormalizePoolConfig(4, 30, 5, 10)
	prewarmDec, _ := unclaimedPool.Resolve(PoolResolveParams{
		Cfg: pCfg, NowMs: curNow.UnixMilli() + 40, LogicalThreadID: "prewarm-then-resume",
		SynthesizedThreadUUID: true, IsPrewarm: true, RequestKind: "prewarm", HistoryInit: "new",
	})
	firstRealTurn, _ := unclaimedPool.Resolve(PoolResolveParams{
		Cfg: pCfg, NowMs: curNow.UnixMilli() + 50, LogicalThreadID: "prewarm-then-resume",
		SynthesizedThreadUUID: true, SynthesizedTurnUUID: true, TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli() + 50),
		ClaimFirstTurn: true, HistoryInit: "resumed",
	})
	if firstRealTurn.ThreadID != prewarmDec.ThreadID || firstRealTurn.MinWindowNumber != 0 || firstRealTurn.LockedHistoryInit != "resumed" {
		t.Fatalf("Turn 1 after prewarm must lock HistoryInit=resumed on prewarmed slot, got %+v", firstRealTurn)
	}
}

func TestAllSessionSlotsInFlightConcurrentOverflowZeroHijack(t *testing.T) {
	ctx := context.Background()
	curNow := time.Date(2026, 12, 21, 13, 0, 0, 0, time.UTC)
	_, baseHost := newTestHost(t)
	var poolCAS int
	host := &casCountingHost{Host: baseHost, kv: &casCountingKV{KV: baseHost.KV(), poolCAS: func() { poolCAS++ }}}
	mgr := NewManager(Config{Host: host, Clock: func() time.Time { return curNow }, NodeID: "node-1"})
	defer func() { _ = mgr.Shutdown(ctx) }()

	const acctID int64 = 530
	seenThreads := make(map[string]struct{}, 8)
	seenRoots := make(map[string]struct{}, 8)
	decisions := make([]PoolDecision, 8)

	// Launch 8 simultaneous active root streams without clearing InFlightUntilMs on slots 0..3:
	// Slots 0..3 MUST NEVER be hijacked; streams 4..7 get clean sticky overflow ThreadIDs in SessionRoutes,
	// and regular root user turns NEVER borrow cross-thread RootTurnID / ParentTurnID!
	for i := range 8 {
		curNow = curNow.Add(5 * time.Millisecond)
		logical := fmt.Sprintf("active-stream-%d", i)
		out, err := mgr.PrepareTurnState(ctx, PrepareInput{
			AccountID: acctID, LogicalThreadID: logical, SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
			TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli()), ActiveTurnAnchor: "anc-" + logical,
			SessionPoolSize: 4, TurnPoolSize: 8, TurnTTLMinutes: 10,
		})
		if err != nil {
			t.Fatalf("stream %d: %v", i, err)
		}
		dec := out.PoolDecision
		decisions[i] = dec
		if dec.BorrowedSubagent != "" || dec.ParentThreadID != "" || out.Meta.EffectiveIsSubagent {
			t.Fatalf("stream %d fabricated fake subagent on root user request: dec=%+v meta=%+v", i, dec, out.Meta)
		}
		if dec.TurnBorrowed || dec.RootTurnID != dec.TurnID || dec.ParentTurnID != "" {
			t.Fatalf("root user stream %d polluted RootTurnID/ParentTurnID: %+v", i, dec)
		}
		if !dec.SessionSlotNew {
			t.Fatalf("stream %d expected SessionSlotNew=true: %+v", i, dec)
		}
		seenThreads[dec.ThreadID] = struct{}{}
		seenRoots[dec.RootTurnID] = struct{}{}
	}
	if len(seenThreads) != 8 {
		t.Fatalf("expected 8 non-colliding ThreadIDs (4 in-flight slots + 4 sticky overflow routes), got %d", len(seenThreads))
	}
	if len(seenRoots) != 8 {
		t.Fatalf("expected 8 distinct root user RootTurnIDs without cross-thread borrowing, got %d", len(seenRoots))
	}

	rawPool, _, _ := baseHost.KV().Get(ctx, Namespace, KeyPool(acctID))
	var ps AccountPoolState
	_ = json.Unmarshal(rawPool, &ps)
	for i := range 4 {
		if ps.SessionSlots[i] == nil || ps.SessionSlots[i].ID != decisions[i].ThreadID || ps.SessionSlots[i].BoundLogical != fmt.Sprintf("active-stream-%d", i) {
			t.Fatalf("in-flight SessionSlot %d was hijacked! got=%+v wantThr=%s", i, ps.SessionSlots[i], decisions[i].ThreadID)
		}
	}

	// Complete stream 0 so SessionSlot 0 becomes idle; Step 2 tool continuation of overflow stream 7
	// MUST satisfy 100% from L1 (0 cli:pool CAS) and stay sticky to overflow decisions[7].ThreadID!
	mgr.ClearPoolSlotInFlightTurn(ctx, acctID, decisions[0].ThreadID, decisions[0].TurnID)
	casBefore := poolCAS
	curNow = curNow.Add(30 * time.Millisecond)
	cont7, err := mgr.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: "active-stream-7", SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
		IsToolContinuation: true, TurnID: MintUUIDv7WithMinTs(curNow.UnixMilli()), ActiveTurnAnchor: "anc-active-stream-7",
		SessionPoolSize: 4, TurnPoolSize: 5, TurnTTLMinutes: 10,
	})
	if err != nil {
		t.Fatalf("stream 7 continuation: %v", err)
	}
	if poolCAS != casBefore {
		t.Fatalf("expected stream 7 Step 2 continuation to satisfy from L1 with 0 cli:pool CAS, got %d", poolCAS-casBefore)
	}
	if cont7.PoolDecision.ThreadID != decisions[7].ThreadID || cont7.PoolDecision.TurnID != decisions[7].TurnID ||
		cont7.PoolDecision.RootTurnID != decisions[7].RootTurnID || cont7.PoolDecision.ParentTurnID != "" ||
		cont7.PoolDecision.BorrowedSubagent != "" || cont7.PoolDecision.ParentThreadID != "" {
		t.Fatalf("stream 7 continuation drifted lineage:\ngot:  %+v\nwant: %+v", cont7.PoolDecision, decisions[7])
	}
}
