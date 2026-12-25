package simstate

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

type countingGetManyKV struct {
	pluginsdk.KV
	getCalls     atomic.Int64
	getManyCalls atomic.Int64
	mu           sync.Mutex
	fetched      []string
}

func (c *countingGetManyKV) resetFetched() {
	c.mu.Lock()
	c.fetched = nil
	c.mu.Unlock()
}

func (c *countingGetManyKV) snapshotFetched() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.fetched...)
}

func (c *countingGetManyKV) Get(ctx context.Context, ns, key string) ([]byte, bool, error) {
	c.getCalls.Add(1)
	c.mu.Lock()
	c.fetched = append(c.fetched, key)
	c.mu.Unlock()
	return c.KV.Get(ctx, ns, key)
}

func (c *countingGetManyKV) GetMany(ctx context.Context, ns string, keys []string) ([]pluginsdk.KVValue, error) {
	c.getCalls.Add(1)
	c.getManyCalls.Add(1)
	c.mu.Lock()
	c.fetched = append(c.fetched, keys...)
	c.mu.Unlock()
	return pluginsdk.KVGetMany(ctx, c.KV, ns, keys)
}

func (c *countingGetManyKV) SetMany(ctx context.Context, ns string, items []pluginsdk.KVItem) error {
	return pluginsdk.KVSetMany(ctx, c.KV, ns, items)
}

func (c *countingGetManyKV) DeleteMany(ctx context.Context, ns string, keys []string) error {
	return pluginsdk.KVDeleteMany(ctx, c.KV, ns, keys)
}

func (c *countingGetManyKV) CompareAndSwap(ctx context.Context, ns, key string, req pluginsdk.KVCASRequest) (pluginsdk.KVCASResult, error) {
	return pluginsdk.KVCompareAndSwap(ctx, c.KV, ns, key, req)
}

type countingHost struct {
	pluginsdk.Host
	kv *countingGetManyKV
}

func (h *countingHost) KV() pluginsdk.KV { return h.kv }

// TestF04SoftRefreshBatchPrefetchesMetaAndReasoningInSingleRPC verifies [P1] F-04:
// After 20s (SoftRefreshAge), PrepareTurnState revalidates thr:meta and thr:rs alongside
// cli:cookies and cli:pool in ONE batched GetMany RPC so dropped broadcasts self-heal within 20s!
func TestF04SoftRefreshBatchPrefetchesMetaAndReasoningInSingleRPC(t *testing.T) {
	ctx := context.Background()
	curNow := time.Date(2026, 12, 20, 16, 0, 0, 0, time.UTC)
	_, baseHost := newTestHost(t)
	ckv := &countingGetManyKV{KV: baseHost.KV()}
	host := &countingHost{Host: baseHost, kv: ckv}

	mgrA := NewManager(Config{Host: host, Clock: func() time.Time { return curNow }, NodeID: "node-a"})
	mgrB := NewManager(Config{Host: baseHost, Clock: func() time.Time { return curNow }, NodeID: "node-b"})
	defer func() {
		_ = mgrA.Shutdown(ctx)
		_ = mgrB.Shutdown(ctx)
	}()

	const acctID int64 = 505
	thr := MintUUIDv7WithMinTs(curNow.UnixMilli())
	turn := MintUUIDv7WithMinTs(curNow.UnixMilli() + 10)
	if _, err := mgrA.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: thr, RawClientThreadUUID: thr,
		TurnID: turn, RootTurnID: turn, SessionPoolSize: 4, TurnPoolSize: 5,
	}); err != nil {
		t.Fatalf("mgrA initial prepare: %v", err)
	}
	// Seed initial empty reasoning cache in Node A L1 so it ages past 20s.
	mgrA.Store().PutL1(KeyReasoningCache(acctID, thr), []byte(`{"entries":[],"updated_at_ms":1}`), TTLReasoningCache)

	// Node B updates thr:meta (TurnState) and thr:rs (Reasoning) directly in Valkey WITHOUT delivering Pub/Sub to Node A!
	encFernet := "gAAAAABn1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-"
	mgrB.MergeReasoningItems(ctx, acctID, thr, []ReasoningObservedItem{
		{AnchorKind: ReasoningAnchorCallDirect, Anchor: "call_peer_1", RawJSON: `{"id":"rs_1","type":"reasoning","summary":[],"encrypted_content":"` + encFernet + `"}`},
	}, curNow.UnixMilli()+50)
	_, _, _ = mgrB.UpdateThreadMetaCAS(ctx, acctID, thr, curNow.UnixMilli()+50, nil, func(meta *ThreadMeta, _ bool) bool {
		meta.TurnState = "ts-from-peer-b"
		return true
	})

	// Advance clock by 21s (> SoftRefreshAge = 20s) and call PrepareTurnState on Node A.
	curNow = curNow.Add(21 * time.Second)
	ckv.resetFetched()
	out, err := mgrA.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: thr, RawClientThreadUUID: thr,
		TurnID: turn, RootTurnID: turn, IsToolContinuation: true,
		SessionPoolSize: 4, TurnPoolSize: 5,
	})
	if err != nil {
		t.Fatalf("mgrA soft-refresh prepare: %v", err)
	}
	batchKeys := ckv.snapshotFetched()
	hasMeta, hasRS := false, false
	for _, k := range batchKeys {
		if k == KeyThreadMeta(acctID, thr) {
			hasMeta = true
		}
		if k == KeyReasoningCache(acctID, thr) {
			hasRS = true
		}
	}
	if !hasMeta || !hasRS {
		t.Fatalf("F-04 regression: batch soft-refresh omitted thr:meta or thr:rs: %v", batchKeys)
	}
	if out.ReplayTurnState != "ts-from-peer-b" {
		t.Fatalf("F-04 regression: ReplayTurnState = %q, want ts-from-peer-b", out.ReplayTurnState)
	}
	// BackfillReasoningContext now hits refreshed L1 with ZERO extra KV Get RPC!
	getsBeforeBackfill := ckv.getCalls.Load()
	body := []byte(`{"model":"gpt-5","input":[{"type":"function_call","call_id":"call_peer_1","name":"shell","arguments":"{}"}]}`)
	patched := mgrA.BackfillReasoningContext(ctx, body, acctID, thr, false, []string{"call_peer_1"}, nil)
	if ckv.getCalls.Load() != getsBeforeBackfill {
		t.Fatalf("expected 0 extra KV Get calls during BackfillReasoningContext after F-04 prefetch")
	}
	if gjson.GetBytes(patched, "input.0.encrypted_content").Str != encFernet {
		t.Fatalf("expected reasoning backfill from prefetched thr:rs, got %s", patched)
	}
}

// TestF07PurgeAccountRuntimeStateAndF12UnboundedListKeys verifies [P1] F-07 & [P2] F-12.
func TestF07PurgeAccountRuntimeStateAndF12UnboundedListKeys(t *testing.T) {
	ctx := context.Background()
	curNow := time.Date(2026, 12, 20, 17, 0, 0, 0, time.UTC)
	_, host := newTestHost(t)
	mgrA := NewManager(Config{Host: host, Clock: func() time.Time { return curNow }, NodeID: "node-a"})
	mgrB := NewManager(Config{Host: host, Clock: func() time.Time { return curNow }, NodeID: "node-b"})
	defer func() {
		_ = mgrA.Shutdown(ctx)
		_ = mgrB.Shutdown(ctx)
	}()

	const acctID int64 = 606
	mgrA.ApplyCookieUpdates(ctx, acctID, "direct", []string{"__cflb=lb1; Path=/; Domain=chatgpt.com; Secure"}, curNow)
	mgrA.ApplyCookieUpdates(ctx, acctID, "prx_abc123", []string{"__oailb=oa1; Path=/; Domain=chatgpt.com; Secure"}, curNow)
	thr := MintUUIDv7WithMinTs(curNow.UnixMilli())
	turn := MintUUIDv7WithMinTs(curNow.UnixMilli() + 5)
	if _, err := mgrA.PrepareTurnState(ctx, PrepareInput{
		AccountID: acctID, LogicalThreadID: thr, RawClientThreadUUID: thr,
		TurnID: turn, RootTurnID: turn, SessionPoolSize: 4, TurnPoolSize: 5,
	}); err != nil {
		t.Fatalf("PrepareTurnState: %v", err)
	}

	// Warm Node B's L1 cache for pool & both cookie proxy fingerprints.
	_, _ = mgrB.CookieHeaderForAccount(ctx, acctID, "", "https://chatgpt.com/backend-api/codex/responses")
	mgrB.LoadCookieJar(ctx, acctID, "prx_abc123")
	_, _ = mgrB.Store().GetFresh(ctx, KeyPool(acctID), TTLPool)

	// Purge runtime state on Node A and relay published broadcasts to Node B.
	mgrA.PurgeAccountRuntimeState(ctx, acctID)
	for _, k := range []string{KeyPool(acctID), KeyCookies(acctID, "direct"), KeyCookies(acctID, "prx_abc123")} {
		if _, found, _ := host.KV().Get(ctx, Namespace, k); found {
			t.Fatalf("F-07 regression: key %q still present in Valkey after PurgeAccountRuntimeState", k)
		}
	}
	if hdr, _ := mgrA.CookieHeaderForAccount(ctx, acctID, "", "https://chatgpt.com/backend-api/codex/responses"); hdr != "" {
		t.Fatalf("expected empty CookieHeader after purge, got %q", hdr)
	}

	// Verify DiscoverAccountThreadMetaKeys lists all keys cleanly without artificial truncation (1 from PrepareTurnState + 25 seeded = 26).
	for i := range 25 {
		k := KeyThreadMeta(acctID, fmt.Sprintf("logical-%03d", i))
		_ = host.KV().Set(ctx, Namespace, k, []byte(`{"rev":1}`), TTLThreadMeta)
	}
	if got := mgrA.DiscoverAccountThreadMetaKeys(ctx, acctID); len(got) != 26 {
		t.Fatalf("DiscoverAccountThreadMetaKeys returned %d keys, want 26", len(got))
	}
}

// TestF10WSGhostLeaseSelfPruningOnSameNodeIDRestart verifies [P2] F-10:
// After a process restart reusing the same NodeID ("node-1"), stale "<node-1>:<deadConn>"
// leases in Valkey are immediately pruned on Reserve, RegisterWSLease, or RenewLocalWSLeases,
// while live peer leases ("node-2:*") and local pending/active leases remain intact!
func TestF10WSGhostLeaseSelfPruningOnSameNodeIDRestart(t *testing.T) {
	ctx := context.Background()
	curNow := time.Date(2026, 12, 20, 18, 0, 0, 0, time.UTC)
	_, host := newTestHost(t)

	const acctID int64 = 707
	expMs := curNow.Add(40 * time.Second).UnixMilli()
	seedWS, _ := json.Marshal(WSLeaseState{
		Leases: map[string]int64{
			"node-1:ghost-conn-1": expMs,
			"node-1:ghost-conn-2": expMs,
			"node-2:live-peer-1":  expMs,
		},
	})
	_ = host.KV().Set(ctx, Namespace, KeyWSLeases(acctID), seedWS, TTLWSLeases)

	// Restarted node-1 has 0 localWSLeases; configuredMax = 2 would previously BLOCK (3 >= 2),
	// but with F-10 ghost pruning, node-1 prunes its 2 ghost leases, sees only 1 peer lease (< 2), and SUCCEEDS!
	mgr1 := NewManager(Config{Host: host, Clock: func() time.Time { return curNow }, NodeID: "node-1"})
	defer func() { _ = mgr1.Shutdown(ctx) }()

	budget, pendingKey := mgr1.ReserveWSConnectionBudgetForThread(ctx, acctID, "thr-ws-1", 2)
	if budget != 1 || pendingKey == "" {
		t.Fatalf("F-10 regression: expected budget=1 and non-empty pendingKey after ghost pruning, got (%d, %q)", budget, pendingKey)
	}

	mgr1.RegisterWSLease(ctx, acctID, "fresh-conn-1", pendingKey, curNow.UnixMilli(), "thr-ws-1")
	rawWS, _, _ := host.KV().Get(ctx, Namespace, KeyWSLeases(acctID))
	var wsState WSLeaseState
	_ = json.Unmarshal(rawWS, &wsState)
	if _, hasGhost := wsState.Leases["node-1:ghost-conn-1"]; hasGhost {
		t.Fatalf("ghost lease survived: %+v", wsState.Leases)
	}
	if _, hasPeer := wsState.Leases["node-2:live-peer-1"]; !hasPeer {
		t.Fatalf("peer lease was wrongly pruned: %+v", wsState.Leases)
	}
	if _, hasFresh := wsState.Leases["node-1:fresh-conn-1"]; !hasFresh {
		t.Fatalf("fresh active lease missing: %+v", wsState.Leases)
	}

	mgr1.RecordWSResponseConn(acctID, "resp_ws_1", "fresh-conn-1")
	if !mgr1.IsResponseOnLocalOpenWS(acctID, "resp_ws_1") {
		t.Fatal("expected IsResponseOnLocalOpenWS == true")
	}
	mgr1.RemoveWSLease(ctx, acctID, "fresh-conn-1", curNow.UnixMilli())
	if mgr1.IsResponseOnLocalOpenWS(acctID, "resp_ws_1") {
		t.Fatal("expected IsResponseOnLocalOpenWS == false after RemoveWSLease")
	}
}

func TestRFC6265CookieJarAndFlattenedReasoningOccurrencesBackfill(t *testing.T) {
	now := time.Date(2026, 12, 20, 19, 0, 0, 0, time.UTC)

	// 1. Cookie target host exclusions and HostOnly tie-break.
	if IsChatGPTCookieTarget("https://ab.chatgpt.com/v1/rgstr", "") ||
		IsChatGPTCookieTarget("https://sub.ab.chatgpt.com/test", "") ||
		IsChatGPTCookieTarget("https://chatgpt.com/otlp/v1/metrics", "") {
		t.Fatal("ab.chatgpt.com and /otlp/* must be excluded from ChatGPT cookie targets")
	}
	if !IsChatGPTCookieTarget("https://chatgpt.com/backend-api/codex/responses", "") ||
		!IsChatGPTCookieTarget("https://api.chatgpt-staging.com/backend-api/codex/models", "") {
		t.Fatal("primary and staging ChatGPT hosts must be accepted")
	}

	var jar CookieJar
	jar.EnsureOrderSeed(11, "direct")
	jar.ApplySetCookiesFromURL("https://chatgpt.com/backend-api/codex/responses", []string{
		"__cflb=domain-val; Domain=chatgpt.com; Path=/; Max-Age=3600; Secure",
		"__cflb=hostonly-val; Path=/; Max-Age=3600; Secure",
		"not_allowed=secret; Path=/",
	}, now)
	hdr := jar.MergedHeaderValueForURL("https://chatgpt.com/backend-api/codex/responses", "extra=1", now)
	if !strings.Contains(hdr, "__cflb=hostonly-val") || strings.Contains(hdr, "not_allowed") || !strings.HasSuffix(hdr, "; extra=1") {
		t.Fatalf("unexpected MergedHeaderValueForURL: %q", hdr)
	}

	// 2. Flattened ApplyBackfill with duplicate assistant messages ("Done.") across 2 turns.
	f1 := "gAAAAABnFIRST_BATCH_1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUV"
	f2 := "gAAAAABnSECOND_BATCH_234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUV"
	asstMsg := `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Done."}]}`
	mhash, ok := AssistantMessageHash([]byte(asstMsg))
	if !ok {
		t.Fatal("AssistantMessageHash failed")
	}

	var rc ThreadReasoningCache
	rc.MergeObserved([]ReasoningObservedItem{
		{AnchorKind: ReasoningAnchorMsgHash, Anchor: mhash, RawJSON: `{"id":"rs_a","type":"reasoning","summary":[],"encrypted_content":"` + f1 + `"}`},
	}, 1000)
	rc.MergeObserved([]ReasoningObservedItem{
		{AnchorKind: ReasoningAnchorMsgHash, Anchor: mhash, RawJSON: `{"id":"rs_b","type":"reasoning","summary":[],"encrypted_content":"` + f2 + `"}`},
	}, 2000)

	reqBody := []byte(`{"model":"gpt-5","input":[{"type":"reasoning","summary":[]},` + asstMsg + `,{"type":"message","role":"user","content":"again"},` + asstMsg + `]}`)
	patched, changed := rc.ApplyBackfill(reqBody)
	if !changed {
		t.Fatal("expected ApplyBackfill to splice both occurrences")
	}
	items := gjson.GetBytes(patched, "input").Array()
	// Trailing unencrypted reasoning before occurrence 0 was replaced cleanly!
	if len(items) != 5 || items[0].Get("encrypted_content").Str != f1 || items[3].Get("encrypted_content").Str != f2 {
		t.Fatalf("unexpected occurrence backfill layout: %s", patched)
	}
	// Idempotent second pass makes 0 changes!
	if _, changedAgain := rc.ApplyBackfill(patched); changedAgain {
		t.Fatal("ApplyBackfill must be strictly idempotent")
	}
}
