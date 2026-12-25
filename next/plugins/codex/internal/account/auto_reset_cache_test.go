package account

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

type countingAutoResetKV struct {
	pluginsdk.KV
	getCalls     atomic.Int64
	getManyCalls atomic.Int64
	getManyKeys  atomic.Int64
	failReads    atomic.Bool

	hookMu       sync.Mutex
	afterGetMany func(keys []string)
}

func (k *countingAutoResetKV) Get(ctx context.Context, ns, key string) ([]byte, bool, error) {
	if ns == KVAutoResetNamespace {
		k.getCalls.Add(1)
		if k.failReads.Load() {
			return nil, false, errors.New("simulated kv read outage")
		}
	}
	return k.KV.Get(ctx, ns, key)
}

func (k *countingAutoResetKV) GetMany(ctx context.Context, ns string, keys []string) ([]pluginsdk.KVValue, error) {
	if ns == KVAutoResetNamespace {
		k.getManyCalls.Add(1)
		k.getManyKeys.Add(int64(len(keys)))
		if k.failReads.Load() {
			return nil, errors.New("simulated kv batch read outage")
		}
	}
	vals, err := pluginsdk.KVGetMany(ctx, k.KV, ns, keys)
	if ns == KVAutoResetNamespace {
		k.hookMu.Lock()
		fn := k.afterGetMany
		k.hookMu.Unlock()
		if fn != nil {
			fn(keys)
		}
	}
	return vals, err
}

func (k *countingAutoResetKV) SetMany(ctx context.Context, ns string, items []pluginsdk.KVItem) error {
	return pluginsdk.KVSetMany(ctx, k.KV, ns, items)
}

func (k *countingAutoResetKV) DeleteMany(ctx context.Context, ns string, keys []string) error {
	return pluginsdk.KVDeleteMany(ctx, k.KV, ns, keys)
}

func (k *countingAutoResetKV) CompareAndSwap(ctx context.Context, ns, key string, req pluginsdk.KVCASRequest) (pluginsdk.KVCASResult, error) {
	return pluginsdk.KVCompareAndSwap(ctx, k.KV, ns, key, req)
}

type broadcastAutoResetHost struct {
	pluginsdk.Host
	kv        pluginsdk.KV
	client    pluginv1.HostServiceClient
	acc       *pluginv1.Account
	onPublish func(topic string, payload []byte)
}

func (h *broadcastAutoResetHost) KV() pluginsdk.KV                   { return h.kv }
func (h *broadcastAutoResetHost) Client() pluginv1.HostServiceClient { return h.client }
func (h *broadcastAutoResetHost) Account(context.Context, int64) (*pluginv1.Account, error) {
	return h.acc, nil
}

func (h *broadcastAutoResetHost) Publish(ctx context.Context, topic string, payload []byte) error {
	if h.onPublish != nil {
		h.onPublish(topic, payload)
	}
	return h.Host.Publish(ctx, topic, payload)
}

func TestAutoResetL1PositiveNegativeCacheTTLBroadcastAndSingleWaitLivePoll(t *testing.T) {
	st := persona.DefaultSettings()
	st.AutoResetEnabled = true
	st.AutoResetThresholdDir = "gte"
	st.AutoResetDays = 3
	st.AutoCreditsEnabled = false

	env := newAutoResetEnv(t, st)
	svcA := env.h.svc
	ctx := context.Background()

	curNow := testNow
	nowFn := func() time.Time { return curNow }
	svcA.nowFn = nowFn

	baseHost := svcA.host()
	ckv := &countingAutoResetKV{KV: baseHost.KV()}

	var svcB *Service
	var publishedTopics []string
	bHost := &broadcastAutoResetHost{
		Host:   baseHost,
		kv:     ckv,
		client: env.client,
		acc: &pluginv1.Account{
			Id:              42,
			Platform:        "openai",
			Type:            TypeOAuth,
			CredentialsJson: `{"access_token":"at-42","chatgpt_account_id":"acct-42"}`,
			Properties:      &pluginv1.AccountProperties{Status: "active"},
		},
	}
	bHost.onPublish = func(topic string, payload []byte) {
		publishedTopics = append(publishedTopics, topic)
		_ = svcA.HandleBroadcast(ctx, topic, payload)
		if svcB != nil {
			_ = svcB.HandleBroadcast(ctx, topic, payload)
		}
	}
	svcA.hostFn = func() pluginsdk.Host { return bHost }

	zero := time.Duration(0)
	svcB = NewService(ServiceConfig{
		Endpoints:        DefaultEndpoints,
		Host:             func() pluginsdk.Host { return bHost },
		Settings:         func() *persona.Settings { return st },
		Now:              nowFn,
		UsageRetryDelays: []time.Duration{0},
		AutoResetDelay:   &zero,
	})
	defer svcB.Shutdown(ctx)

	t5h := curNow.Unix() + 2*3600
	t7d := curNow.Unix() + 5*86400
	mkHealthyCand := func(id int64) *pluginv1.ModelAvailabilityCandidate {
		return &pluginv1.ModelAvailabilityCandidate{
			AccountId:   id,
			AccountType: TypeOAuth,
			Model:       "gpt-6.3-astra",
			Quota: &pluginv1.AccountQuotaSnapshot{
				UpdatedAtUnix: curNow.Unix(),
				Windows: []*pluginv1.QuotaWindow{
					{Key: "5h", Utilization: 20, ResetsAtUnix: t5h},
					{Key: "7d", Utilization: 35, ResetsAtUnix: t7d},
				},
			},
		}
	}

	// Seed 1 positive ("no_credit") record on account 101; accounts 102..104 have no record (negative).
	noCreditRaw, _ := json.Marshal(autoResetRecord{
		CycleResetAt: t7d,
		State:        autoResetStateNoCredit,
		UpdatedAt:    curNow.Unix(),
	})
	_ = ckv.Set(ctx, KVAutoResetNamespace, "101", noCreditRaw, 0)

	batch4 := []*pluginv1.ModelAvailabilityCandidate{
		mkHealthyCand(101), mkHealthyCand(102), mkHealthyCand(103), mkHealthyCand(104),
	}

	// 1. First call primes positive (101) + negative (102..104) L1 in 1 KVGetMany(4 keys).
	if _, err := svcB.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
		NowUnix: curNow.Unix(), Candidates: batch4,
	}); err != nil {
		t.Fatal(err)
	}
	if ckv.getManyCalls.Load() != 1 || ckv.getManyKeys.Load() != 4 {
		t.Fatalf("expected 1 KVGetMany of 4 keys on cold batch, got calls=%d keys=%d", ckv.getManyCalls.Load(), ckv.getManyKeys.Load())
	}

	// Repeated calls within 3s TTL (e.g. +1s, +2.5s) make ZERO KVGetMany and ZERO KV.Get calls!
	curNow = curNow.Add(1 * time.Second)
	for range 8 {
		res, err := svcB.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
			NowUnix: curNow.Unix(), Candidates: batch4,
		})
		if err != nil || len(res.GetResults()) != 4 {
			t.Fatalf("warm CheckModelAvailability failed: %v", err)
		}
	}
	if ckv.getManyCalls.Load() != 1 || ckv.getCalls.Load() != 0 {
		t.Fatalf("expected 0 KV calls on warm positive+negative L1 hits, got getMany=%d get=%d", ckv.getManyCalls.Load(), ckv.getCalls.Load())
	}

	// Partial miss: adding unseen candidate 105 queries ONLY ["105"] (1 key, not 5!).
	batch5 := append(append([]*pluginv1.ModelAvailabilityCandidate(nil), batch4...), mkHealthyCand(105))
	_, _ = svcB.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{NowUnix: curNow.Unix(), Candidates: batch5})
	if ckv.getManyCalls.Load() != 2 || ckv.getManyKeys.Load() != 5 {
		t.Fatalf("expected partial miss to fetch only 1 key (total 5), got calls=%d keys=%d", ckv.getManyCalls.Load(), ckv.getManyKeys.Load())
	}

	// 2. Advancing clock >= 3s expires L1 TTL and re-fetches via KVGetMany.
	curNow = curNow.Add(3 * time.Second)
	_, _ = svcB.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
		NowUnix: curNow.Unix(), Candidates: batch4,
	})
	if ckv.getManyCalls.Load() != 3 || ckv.getManyKeys.Load() != 9 {
		t.Fatalf("expected TTL expiry >=3s to re-fetch 4 keys, got calls=%d keys=%d", ckv.getManyCalls.Load(), ckv.getManyKeys.Load())
	}

	// 3. Immediate broadcast invalidation across nodes (with 0ms clock advance!) AND self-echo immunity.
	_, _ = svcA.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
		NowUnix: curNow.Unix(), Candidates: []*pluginv1.ModelAvailabilityCandidate{mkHealthyCand(42), mkHealthyCand(102)},
	})
	_, _ = svcB.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
		NowUnix: curNow.Unix(), Candidates: []*pluginv1.ModelAvailabilityCandidate{mkHealthyCand(42), mkHealthyCand(102)},
	})
	gmBeforeClaim := ckv.getManyCalls.Load()

	// Node A claims inflight on account 42 (pausing consume so it stays inflight while Node B checks!).
	env.client.consumeDelay = 120 * time.Millisecond
	if stClaim := svcA.MaybeTriggerAutoReset(ctx, 42, t7d); stClaim != autoResetStateInflight {
		t.Fatalf("expected inflight claim on svcA, got %q", stClaim)
	}
	if len(publishedTopics) == 0 || publishedTopics[len(publishedTopics)-1] != AutoResetBroadcastTopic {
		t.Fatalf("expected %s broadcast on claim, got %v", AutoResetBroadcastTopic, publishedTopics)
	}

	// Node A ignored its own self-echo, so Node A's L1 stays warm (0 KVGetMany calls)!
	resSelf, _ := svcA.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
		NowUnix:    curNow.Unix(),
		Candidates: []*pluginv1.ModelAvailabilityCandidate{mkHealthyCand(42), mkHealthyCand(102)},
	})
	if resSelf.GetResults()[0].GetReason() != availReasonResetInflight {
		t.Fatalf("expected svcA to see local inflight, got %+v", resSelf.GetResults()[0])
	}
	if ckv.getManyCalls.Load() != gmBeforeClaim {
		t.Fatalf("svcA self-echo must not invalidate svcA's own fresh L1: getMany %d -> %d", gmBeforeClaim, ckv.getManyCalls.Load())
	}

	// Node B's L1 for 42 was immediately invalidated by Node A's broadcast (at the exact same timestamp!),
	// so Node B re-fetches 42 and diverts multi-candidate traffic with auto_reset_inflight!
	resPeer, _ := svcB.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
		NowUnix:    curNow.Unix(),
		Candidates: []*pluginv1.ModelAvailabilityCandidate{mkHealthyCand(42), mkHealthyCand(102)},
	})
	if resPeer.GetResults()[0].GetState() != pluginv1.ModelAvailability_UNAVAILABLE ||
		resPeer.GetResults()[0].GetReason() != availReasonResetInflight {
		t.Fatalf("svcB failed to observe peer inflight after broadcast invalidation: %+v", resPeer.GetResults()[0])
	}
	if ckv.getManyCalls.Load() != gmBeforeClaim+1 {
		t.Fatalf("expected svcB to re-fetch invalidated account 42 once, getMany %d -> %d", gmBeforeClaim, ckv.getManyCalls.Load())
	}

	_ = svcA.WaitAsync(ctx)
	env.client.consumeDelay = 0

	// 4. Single-candidate waitSingleCandidateInflight MUST poll live KV every 50ms (bypassing L1 TTL!)
	//    even when clock is frozen and no broadcast arrives!
	inflight77, _ := json.Marshal(autoResetRecord{
		CycleResetAt:    t7d,
		State:           autoResetStateInflight,
		AttemptID:       "remote-node-attempt",
		RedeemRequestID: "remote-node-redeem",
		LeaseUntil:      curNow.Unix() + 60,
		UpdatedAt:       curNow.Unix(),
	})
	_ = ckv.Set(ctx, KVAutoResetNamespace, "77", inflight77, 0)

	// Prime svcB's L1 with the remote inflight state first.
	_, _ = svcB.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
		NowUnix:    curNow.Unix(),
		Candidates: []*pluginv1.ModelAvailabilityCandidate{mkHealthyCand(77), mkHealthyCand(102)},
	})

	// After 75ms, write "done" directly into KV WITHOUT sending any broadcast and WITHOUT advancing curNow!
	done77, _ := json.Marshal(autoResetRecord{
		CycleResetAt:    t7d,
		State:           autoResetStateDone,
		AttemptID:       "remote-node-attempt",
		RedeemRequestID: "remote-node-redeem",
		UpdatedAt:       curNow.Unix(),
	})
	go func() {
		time.Sleep(75 * time.Millisecond)
		_ = ckv.Set(ctx, KVAutoResetNamespace, "77", done77, 0)
	}()

	getsBeforeWait := ckv.getCalls.Load()
	staleFullCand77 := &pluginv1.ModelAvailabilityCandidate{
		AccountId:   77,
		AccountType: TypeOAuth,
		Model:       "gpt-6.3-astra",
		Quota: &pluginv1.AccountQuotaSnapshot{
			UpdatedAtUnix: curNow.Unix(),
			Windows: []*pluginv1.QuotaWindow{
				{Key: "5h", Utilization: 100, ResetsAtUnix: t5h},
				{Key: "7d", Utilization: 100, ResetsAtUnix: t7d},
			},
		},
	}
	singleWaitRes, err := svcB.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
		NowUnix:    curNow.Unix(),
		Candidates: []*pluginv1.ModelAvailabilityCandidate{staleFullCand77},
	})
	if err != nil {
		t.Fatal(err)
	}
	if singleWaitRes.GetResults()[0].GetState() != pluginv1.ModelAvailability_AVAILABLE {
		t.Fatalf("waitSingleCandidateInflight failed to poll live KV bypassing L1 TTL: got %+v", singleWaitRes.GetResults()[0])
	}
	if ckv.getCalls.Load() <= getsBeforeWait {
		t.Fatalf("expected live KV.Get polling during waitSingleCandidateInflight, gets=%d -> %d", getsBeforeWait, ckv.getCalls.Load())
	}
}

func TestAutoResetInvalidationOutageMaxCapEpochFenceAndPositivePrune(t *testing.T) {
	st := persona.DefaultSettings()
	st.AutoResetEnabled = true
	st.AutoCreditsEnabled = false

	env := newAutoResetEnv(t, st)
	ctx := context.Background()
	curNow := testNow
	nowFn := func() time.Time { return curNow }

	baseHost := env.h.svc.host()
	ckv := &countingAutoResetKV{KV: baseHost.KV()}
	bHost := &broadcastAutoResetHost{
		Host:   baseHost,
		kv:     ckv,
		client: env.client,
	}
	zero := time.Duration(0)
	svc := NewService(ServiceConfig{
		Endpoints:        DefaultEndpoints,
		Host:             func() pluginsdk.Host { return bHost },
		Settings:         func() *persona.Settings { return st },
		Now:              nowFn,
		UsageRetryDelays: []time.Duration{0},
		AutoResetDelay:   &zero,
	})
	defer svc.Shutdown(ctx)

	t5h := curNow.Unix() + 2*3600
	t7d := curNow.Unix() + 5*86400
	mkCand := func(id int64) *pluginv1.ModelAvailabilityCandidate {
		return &pluginv1.ModelAvailabilityCandidate{
			AccountId:   id,
			AccountType: TypeOAuth,
			Model:       "gpt-6.3-astra",
			Quota: &pluginv1.AccountQuotaSnapshot{
				UpdatedAtUnix: curNow.Unix(),
				Windows: []*pluginv1.QuotaWindow{
					{Key: "5h", Utilization: 20, ResetsAtUnix: t5h},
					{Key: "7d", Utilization: 35, ResetsAtUnix: t7d},
				},
			},
		}
	}

	// (i) KV outage after HandleBroadcast invalidation MUST NOT resurrect the invalidated stale autoResetRecord.
	inflight501, _ := json.Marshal(autoResetRecord{
		CycleResetAt: t7d,
		State:        autoResetStateInflight,
		AttemptID:    "peer-attempt-501",
		LeaseUntil:   curNow.Unix() + 60,
		UpdatedAt:    curNow.Unix(),
	})
	_ = ckv.Set(ctx, KVAutoResetNamespace, "501", inflight501, 0)

	primeRes, err := svc.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
		NowUnix:    curNow.Unix(),
		Candidates: []*pluginv1.ModelAvailabilityCandidate{mkCand(501), mkCand(502)},
	})
	if err != nil || primeRes.GetResults()[0].GetReason() != availReasonResetInflight {
		t.Fatalf("expected initial inflight diversion on 501, got %+v err=%v", primeRes, err)
	}

	// Peer deletes 501 in KV and broadcasts invalidation, then a transient KV read error hits.
	_ = ckv.Delete(ctx, KVAutoResetNamespace, "501")
	if err := svc.HandleBroadcast(ctx, AutoResetBroadcastTopic, []byte(`{"account_id":501,"origin":"peer-node"}`)); err != nil {
		t.Fatal(err)
	}
	ckv.failReads.Store(true)
	outageRes, err := svc.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
		NowUnix:    curNow.Unix(),
		Candidates: []*pluginv1.ModelAvailabilityCandidate{mkCand(501), mkCand(502)},
	})
	if err != nil || outageRes.GetResults()[0].GetState() != pluginv1.ModelAvailability_AVAILABLE {
		t.Fatalf("KV outage after broadcast invalidation resurrected stale inflight record: %+v err=%v", outageRes, err)
	}
	if rec, ok := svc.refreshAutoResetState(ctx, 501); ok {
		t.Fatalf("refreshAutoResetState resurrected invalidated stale record on KV error: %+v", rec)
	}
	ckv.failReads.Store(false)

	// (ii) Broadcast invalidation when cache is at maxAutoResetCacheEntries (all fresh) MUST fence out
	//      an in-flight KVGetMany (even across clear(s.resetCache) epoch bumps!).
	sampleRec := autoResetRecord{CycleResetAt: t7d, State: autoResetStateNoCredit, UpdatedAt: curNow.Unix()}
	svc.resetMu.Lock()
	clear(svc.resetCache)
	svc.resetMu.Unlock()
	for i := range maxAutoResetCacheEntries {
		id := int64(10000 + i)
		if i%2 == 0 {
			svc.setLocalResetState(id, sampleRec)
		} else {
			svc.clearLocalResetState(id)
		}
	}
	svc.resetMu.RLock()
	capBefore := len(svc.resetCache)
	svc.resetMu.RUnlock()
	if capBefore != maxAutoResetCacheEntries {
		t.Fatalf("expected cache filled to %d, got %d", maxAutoResetCacheEntries, capBefore)
	}

	// Account 9001 is NOT in resetCache while resetCache is at maxAutoResetCacheEntries.
	inflight9001, _ := json.Marshal(autoResetRecord{
		CycleResetAt: t7d,
		State:        autoResetStateInflight,
		AttemptID:    "peer-attempt-9001",
		LeaseUntil:   curNow.Unix() + 60,
		UpdatedAt:    curNow.Unix(),
	})
	_ = ckv.Set(ctx, KVAutoResetNamespace, "9001", inflight9001, 0)

	readPaused := make(chan struct{})
	releaseGetMany := make(chan struct{})
	var hooked atomic.Bool
	ckv.hookMu.Lock()
	ckv.afterGetMany = func(keys []string) {
		for _, k := range keys {
			if k == "9001" && hooked.CompareAndSwap(false, true) {
				close(readPaused)
				<-releaseGetMany
				return
			}
		}
	}
	ckv.hookMu.Unlock()

	inflightFetchDone := make(chan struct{})
	go func() {
		defer close(inflightFetchDone)
		_, _ = svc.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
			NowUnix:    curNow.Unix(),
			Candidates: []*pluginv1.ModelAvailabilityCandidate{mkCand(9001), mkCand(502)},
		})
	}()

	<-readPaused
	// While KVGetMany(["9001", ...]) is paused holding pre-broadcast stale "inflight" bytes:
	// 1. Peer deletes 9001 in KV and broadcasts invalidation while cache is at maxAutoResetCacheEntries!
	_ = ckv.Delete(ctx, KVAutoResetNamespace, "9001")
	if err := svc.HandleBroadcast(ctx, AutoResetBroadcastTopic, []byte(`{"account_id":9001,"origin":"peer-node"}`)); err != nil {
		t.Fatal(err)
	}
	// 2. Also churn another maxAutoResetCacheEntries+1 fresh entries to force another clear() + resetEpoch bump!
	for i := range maxAutoResetCacheEntries + 1 {
		svc.setLocalResetState(int64(30000+i), sampleRec)
	}

	ckv.hookMu.Lock()
	ckv.afterGetMany = nil
	ckv.hookMu.Unlock()
	close(releaseGetMany)
	<-inflightFetchDone

	// The fenced-out pre-broadcast KVGetMany MUST NOT have written stale "inflight" into L1!
	postFenceRes, err := svc.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
		NowUnix:    curNow.Unix(),
		Candidates: []*pluginv1.ModelAvailabilityCandidate{mkCand(9001), mkCand(502)},
	})
	if err != nil || postFenceRes.GetResults()[0].GetState() != pluginv1.ModelAvailability_AVAILABLE {
		t.Fatalf("stale in-flight KVGetMany leaked past max-capacity broadcast/epoch fence: %+v err=%v", postFenceRes, err)
	}

	// (iii) pruneAutoResetCacheLocked sweeps expired positive entries without evicting still-fresh entries.
	curNow = curNow.Add(4 * time.Second)
	svc.setLocalResetState(88881, sampleRec)
	svc.resetMu.Lock()
	// Fill remaining slots with expired positive entries so len == maxAutoResetCacheEntries.
	for i := range maxAutoResetCacheEntries - 1 {
		svc.resetSeq++
		svc.resetCache[int64(70000+i)] = autoResetCacheEntry{
			rec:       sampleRec,
			present:   true,
			checkedAt: curNow.Add(-4 * time.Second),
			seq:       svc.resetSeq,
		}
	}
	svc.resetMu.Unlock()

	// Inserting 1 more fresh positive entry triggers pruneAutoResetCacheLocked, sweeping the 16383 expired
	// positive entries while keeping both fresh entries (88881 and 88882).
	svc.setLocalResetState(88882, sampleRec)
	svc.resetMu.RLock()
	lenAfterPrune := len(svc.resetCache)
	_, has81 := svc.resetCache[88881]
	_, has82 := svc.resetCache[88882]
	svc.resetMu.RUnlock()
	if lenAfterPrune != 2 || !has81 || !has82 {
		t.Fatalf("expected expired positive sweep to leave 2 fresh entries (88881, 88882), got len=%d has81=%v has82=%v", lenAfterPrune, has81, has82)
	}
}

// Every broadcast is lost: the node keeps its cached "no record" while a peer rewrites the shared record.
func TestAvailabilityReevaluatesWithRecordReadByLostClaim(t *testing.T) {
	const peerDelay = 2 * time.Second // still inside the 3s negative TTL
	for _, tc := range []struct {
		name        string
		state       string
		doneAgo     time.Duration
		snapshotAgo time.Duration
		failReads   bool
		wantState   pluginv1.ModelAvailability_State
		wantReason  string
	}{
		{name: "peer reset done", state: autoResetStateDone, snapshotAgo: time.Second,
			wantState: pluginv1.ModelAvailability_AVAILABLE},
		{name: "snapshot newer than the reset", state: autoResetStateDone, doneAgo: time.Second,
			wantState: pluginv1.ModelAvailability_UNAVAILABLE, wantReason: availReasonCreditsDisabled},
		{name: "reset outside the grace window", state: autoResetStateDone, doneAgo: 20 * time.Second, snapshotAgo: 21 * time.Second,
			wantState: pluginv1.ModelAvailability_UNAVAILABLE, wantReason: availReasonCreditsDisabled},
		{name: "peer had no card", state: autoResetStateNoCredit, snapshotAgo: time.Second,
			wantState: pluginv1.ModelAvailability_UNAVAILABLE, wantReason: availReasonCreditsDisabled},
		{name: "peer still resetting", state: autoResetStateInflight, snapshotAgo: time.Second,
			wantState: pluginv1.ModelAvailability_UNAVAILABLE, wantReason: availReasonResetInflight},
		{name: "KV read fails", state: autoResetStateDone, snapshotAgo: time.Second, failReads: true,
			wantState: pluginv1.ModelAvailability_UNAVAILABLE, wantReason: availReasonCreditsDisabled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := persona.DefaultSettings()
			st.AutoResetEnabled, st.AutoResetThresholdDir, st.AutoResetDays = true, "gte", 3
			st.AutoCreditsEnabled = false
			env := newAutoResetEnv(t, st)
			svc := env.h.svc
			ctx := context.Background()
			curNow := testNow
			svc.nowFn = func() time.Time { return curNow }
			host := svc.host().(*autoResetFakeHost)
			ckv := &countingAutoResetKV{KV: host.kv}
			host.kv = ckv

			t7d := testNow.Unix() + 5*86400
			check := func(util7d float64, snapshotAt time.Time) *pluginv1.ModelAvailability {
				t.Helper()
				cand := func(id int64, util float64) *pluginv1.ModelAvailabilityCandidate {
					return &pluginv1.ModelAvailabilityCandidate{
						AccountId: id, AccountType: TypeOAuth, Model: "gpt-6.3-astra",
						Quota: &pluginv1.AccountQuotaSnapshot{
							UpdatedAtUnix: snapshotAt.Unix(),
							Windows:       []*pluginv1.QuotaWindow{{Key: "7d", Utilization: util, ResetsAtUnix: t7d}},
						},
					}
				}
				res, err := svc.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
					NowUnix:    curNow.Unix(),
					Candidates: []*pluginv1.ModelAvailabilityCandidate{cand(42, util7d), cand(99, 10)},
				})
				if err != nil {
					t.Fatal(err)
				}
				return res.GetResults()[0]
			}

			check(50, curNow) // caches "no record"
			curNow = curNow.Add(peerDelay)
			rec := autoResetRecord{
				CycleResetAt: t7d, State: tc.state, AttemptID: "peer", RedeemRequestID: "peer-redeem",
				UpdatedAt: curNow.Add(-tc.doneAgo).Unix(),
			}
			if tc.state == autoResetStateInflight {
				rec.LeaseUntil = curNow.Unix() + autoResetLeaseSec
			}
			raw, _ := json.Marshal(rec)
			if err := ckv.Set(ctx, KVAutoResetNamespace, "42", raw, 0); err != nil {
				t.Fatal(err)
			}
			ckv.failReads.Store(tc.failReads)
			batchReads := ckv.getManyCalls.Load()

			check(50, curNow)
			if got := ckv.getCalls.Load() + ckv.getManyCalls.Load() - batchReads; got != 0 {
				t.Errorf("steady state made %d KV reads, want 0", got)
			}

			got := check(100, curNow.Add(-tc.snapshotAgo))
			if got.GetState() != tc.wantState || got.GetReason() != tc.wantReason {
				t.Errorf("availability = %v %q, want %v %q", got.GetState(), got.GetReason(), tc.wantState, tc.wantReason)
			}
			if gets, many := ckv.getCalls.Load(), ckv.getManyCalls.Load()-batchReads; gets != 1 || many != 0 {
				t.Errorf("lost claim made %d Get and %d GetMany, want only the claim's own Get", gets, many)
			}
			if err := svc.WaitAsync(ctx); err != nil {
				t.Fatal(err)
			}
			if n := env.consumeCalls.Load(); n != 0 {
				t.Errorf("redeemed %d cards after the peer's attempt", n)
			}
		})
	}
}

// #102: a 429 during a peer's reset must not disable the account even when its broadcast was lost.
func TestClassify429DuringPeerResetKeepsAccountActiveWithoutBroadcast(t *testing.T) {
	st := persona.DefaultSettings()
	st.AutoResetEnabled, st.AutoResetThresholdDir, st.AutoResetDays = true, "gte", 3
	st.AutoCreditsEnabled = false
	env := newAutoResetEnv(t, st)
	svc := env.h.svc
	ctx := context.Background()
	svc.nowFn = func() time.Time { return testNow }
	host := svc.host().(*autoResetFakeHost)
	t7d := testNow.Unix() + 5*86400

	svc.loadAutoResetStates(ctx, []int64{42}) // caches "no record"
	raw, _ := json.Marshal(autoResetRecord{
		CycleResetAt: t7d, State: autoResetStateInflight, AttemptID: "peer", RedeemRequestID: "peer-redeem",
		LeaseUntil: testNow.Unix() + autoResetLeaseSec, UpdatedAt: testNow.Unix(),
	})
	if err := host.kv.Set(ctx, KVAutoResetNamespace, "42", raw, 0); err != nil {
		t.Fatal(err)
	}

	quotaHeaders, err := QuotaHeadersFromManifest(testManifest)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := svc.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{
		Account: host.acc,
		Status:  429,
		Headers: map[string]string{
			"x-codex-secondary-window-minutes": "10080",
			"x-codex-secondary-used-percent":   "100",
			"x-codex-secondary-reset-at":       strconv.FormatInt(t7d, 10),
		},
		BodyPrefix: []byte(`{"error":{"type":"usage_limit_reached","message":"limit"}}`),
	}, quotaHeaders)
	if err != nil {
		t.Fatal(err)
	}
	if resp.GetAction() != pluginv1.ClassifyErrorResponse_ACTION_FAILOVER || resp.GetAutomaticState() != nil {
		t.Errorf("429 during a peer reset = %v state=%v, want failover without a state change", resp.GetAction(), resp.GetAutomaticState())
	}
	if err := svc.WaitAsync(ctx); err != nil {
		t.Fatal(err)
	}
	if n := env.consumeCalls.Load(); n != 0 {
		t.Errorf("redeemed %d cards while the peer holds the lease", n)
	}
}
