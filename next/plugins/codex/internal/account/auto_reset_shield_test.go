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

	"github.com/tidwall/gjson"
	"google.golang.org/grpc"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

type autoResetTestEnv struct {
	h              *accountTestHarness
	client         *fakeAutoClient
	consumeStatus  atomic.Int32
	consumeBody    atomic.Value
	consumeCalls   atomic.Int32
	lastRedeemID   atomic.Value
	sessionRotated atomic.Int32
}

type autoResetFakeHost struct {
	pluginsdk.Host
	kv     pluginsdk.KV
	client pluginv1.HostServiceClient
	acc    *pluginv1.Account
}

func (f *autoResetFakeHost) KV() pluginsdk.KV                   { return f.kv }
func (f *autoResetFakeHost) Client() pluginv1.HostServiceClient { return f.client }
func (f *autoResetFakeHost) Account(context.Context, int64) (*pluginv1.Account, error) {
	return f.acc, nil
}

type fakeAutoClient struct {
	pluginv1.HostServiceClient
	env          *autoResetTestEnv
	consumeDelay time.Duration
	clearCalls   atomic.Int32
	quotaCalls   atomic.Int32
}

func (c *fakeAutoClient) SendAccountRequest(ctx context.Context, in *pluginv1.SendAccountRequestRequest, _ ...grpc.CallOption) (*pluginv1.ExecutionHTTPResponse, error) {
	if c.consumeDelay > 0 {
		select {
		case <-time.After(c.consumeDelay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	c.env.consumeCalls.Add(1)
	rid := gjson.GetBytes(in.GetBody(), "redeem_request_id").String()
	c.env.lastRedeemID.Store(rid)
	st := c.env.consumeStatus.Load()
	body, _ := c.env.consumeBody.Load().(string)
	return &pluginv1.ExecutionHTTPResponse{Status: st, Body: []byte(body)}, nil
}

func (c *fakeAutoClient) RefreshAccountQuota(_ context.Context, _ *pluginv1.RefreshAccountQuotaRequest, _ ...grpc.CallOption) (*pluginv1.RefreshAccountQuotaResponse, error) {
	c.quotaCalls.Add(1)
	return &pluginv1.RefreshAccountQuotaResponse{}, nil
}

func (c *fakeAutoClient) SetAccountAutomaticState(_ context.Context, _ *pluginv1.SetAccountAutomaticStateRequest, _ ...grpc.CallOption) (*pluginv1.SetAccountAutomaticStateResponse, error) {
	c.clearCalls.Add(1)
	return &pluginv1.SetAccountAutomaticStateResponse{Status: "active"}, nil
}

func newAutoResetEnv(t *testing.T, settings *persona.Settings) *autoResetTestEnv {
	t.Helper()
	h := startAccountHarness(t, DefaultEndpoints, nil)
	env := &autoResetTestEnv{h: h}
	env.consumeStatus.Store(200)
	env.consumeBody.Store(`{"code":"reset","windows_reset":2}`)

	h.svc.settingsFn = func() *persona.Settings { return settings }
	h.svc.onSessionReset = func(_ context.Context, _ int64) {
		env.sessionRotated.Add(1)
	}

	baseHost := h.svc.host()
	rc := &fakeAutoClient{
		HostServiceClient: baseHost.Client(),
		env:               env,
	}
	env.client = rc
	fh := &autoResetFakeHost{
		Host:   baseHost,
		kv:     baseHost.KV(),
		client: rc,
		acc: &pluginv1.Account{
			Id:              42,
			Platform:        "openai",
			Type:            TypeOAuth,
			CredentialsJson: `{"access_token":"at-42","chatgpt_account_id":"acct-42"}`,
			Properties:      &pluginv1.AccountProperties{Status: "active"},
		},
	}
	h.svc.hostFn = func() pluginsdk.Host { return fh }
	return env
}

// falseNegativeCASKV simulates a network timeout after the KV server already applied CompareAndSwap.
type falseNegativeCASKV struct {
	pluginsdk.KV
	failOnce atomic.Bool
}

func (k *falseNegativeCASKV) CompareAndSwap(ctx context.Context, ns, key string, req pluginsdk.KVCASRequest) (pluginsdk.KVCASResult, error) {
	res, err := pluginsdk.KVCompareAndSwap(ctx, k.KV, ns, key, req)
	if ns == KVAutoResetNamespace && k.failOnce.CompareAndSwap(true, false) {
		return pluginsdk.KVCASResult{}, errors.New("simulated RPC deadline exceeded after server swap")
	}
	return res, err
}

func TestCheckModelAvailabilityCreditsShieldAndInflight(t *testing.T) {
	st := persona.DefaultSettings()
	env := newAutoResetEnv(t, st)
	svc := env.h.svc
	ctx := context.Background()
	nowUnix := testNow.Unix()
	t5h := nowUnix + 2*3600
	t7d := nowUnix + 5*86400

	mkCand := func(id int64, u5h float64, r5h int64, u7d float64, r7d int64) *pluginv1.ModelAvailabilityCandidate {
		return &pluginv1.ModelAvailabilityCandidate{
			AccountId:   id,
			AccountType: TypeOAuth,
			Model:       "gpt-6.3-astra",
			Quota: &pluginv1.AccountQuotaSnapshot{
				UpdatedAtUnix: nowUnix,
				Windows: []*pluginv1.QuotaWindow{
					{Key: "5h", Utilization: u5h, ResetsAtUnix: r5h},
					{Key: "7d", Utilization: u7d, ResetsAtUnix: r7d},
				},
			},
		}
	}

	// 1. Healthy candidate -> AVAILABLE.
	res, err := svc.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
		NowUnix:    nowUnix,
		Candidates: []*pluginv1.ModelAvailabilityCandidate{mkCand(42, 45, t5h, 70, t7d)},
	})
	if err != nil || res.GetResults()[0].GetState() != pluginv1.ModelAvailability_AVAILABLE {
		t.Fatalf("healthy candidate should be AVAILABLE: %+v %v", res, err)
	}

	// 2. auto_credits=false, only 5h full -> UNAVAILABLE with RetryAtUnix = t5h.
	res, _ = svc.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
		NowUnix:    nowUnix,
		Candidates: []*pluginv1.ModelAvailabilityCandidate{mkCand(42, 100, t5h, 70, t7d)},
	})
	got := res.GetResults()[0]
	if got.GetState() != pluginv1.ModelAvailability_UNAVAILABLE || got.GetReason() != "credits_disabled" || got.GetRetryAtUnix() != t5h {
		t.Fatalf("5h full shield mismatch: %+v", got)
	}

	// 3. auto_credits=false, both 5h and 7d full (auto_reset=false) -> RetryAtUnix = max(t5h, t7d) = t7d, history deduped!
	for range 6 {
		res, _ = svc.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
			NowUnix:    nowUnix,
			Candidates: []*pluginv1.ModelAvailabilityCandidate{mkCand(43, 100, t5h, 100, t7d)},
		})
		g := res.GetResults()[0]
		if g.GetState() != pluginv1.ModelAvailability_UNAVAILABLE || g.GetReason() != "credits_disabled" || g.GetRetryAtUnix() != t7d {
			t.Fatalf("both full shield mismatch: %+v", g)
		}
	}
	if err := svc.WaitAsync(ctx); err != nil {
		t.Fatal(err)
	}
	hMap, err := svc.LoadAutoHistories(ctx, []int64{43})
	if err != nil || len(hMap["43"]) != 1 || hMap["43"][0].Kind != HistoryKindCreditsShielded {
		t.Fatalf("expected 1 deduped credits_shielded history entry, got %+v (err=%v)", hMap["43"], err)
	}

	// 4. Enable auto_credits on account 43 -> AVAILABLE + 1 deduped credits_active entry!
	svc.UpsertAccountSettingsJSON(43, `{"auto_credits_mode":"on"}`)
	for range 6 {
		res, _ = svc.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
			NowUnix:    nowUnix,
			Candidates: []*pluginv1.ModelAvailabilityCandidate{mkCand(43, 100, t5h, 100, t7d)},
		})
		if res.GetResults()[0].GetState() != pluginv1.ModelAvailability_AVAILABLE {
			t.Fatalf("auto_credits=on should be AVAILABLE: %+v", res.GetResults()[0])
		}
	}
	_ = svc.WaitAsync(ctx)
	hMap, _ = svc.LoadAutoHistories(ctx, []int64{43})
	if len(hMap["43"]) != 2 || hMap["43"][0].Kind != HistoryKindCreditsActive {
		t.Fatalf("expected credits_active prepended once, got %+v", hMap["43"])
	}

	// 5. Multi-candidate inflight diverts seamlessly with RetryAtUnix = now + 5.
	st.AutoResetEnabled = true
	env.client.consumeDelay = 120 * time.Millisecond
	if state := svc.MaybeTriggerAutoReset(ctx, 42, t7d); state != autoResetStateInflight {
		t.Fatalf("expected inflight, got %q", state)
	}
	multiRes, _ := svc.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
		NowUnix: nowUnix,
		Candidates: []*pluginv1.ModelAvailabilityCandidate{
			mkCand(42, 100, t5h, 100, t7d),
			mkCand(44, 10, t5h, 20, t7d),
		},
	})
	if multiRes.GetResults()[0].GetState() != pluginv1.ModelAvailability_UNAVAILABLE ||
		multiRes.GetResults()[0].GetReason() != "auto_reset_inflight" ||
		multiRes.GetResults()[0].GetRetryAtUnix() != nowUnix+5 ||
		multiRes.GetResults()[1].GetState() != pluginv1.ModelAvailability_AVAILABLE {
		t.Fatalf("multi-candidate inflight diversion mismatch: %+v", multiRes.GetResults())
	}

	// 6. Single-candidate (e.g. wsSession.reuse) waits <= 500ms for inflight completion and bypasses stale pre-reset snapshot!
	singleRes, _ := svc.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
		NowUnix:    nowUnix,
		Candidates: []*pluginv1.ModelAvailabilityCandidate{mkCand(42, 100, t5h, 100, t7d)},
	})
	if singleRes.GetResults()[0].GetState() != pluginv1.ModelAvailability_AVAILABLE {
		t.Fatalf("single-candidate after fast reset completion should be AVAILABLE (stale snapshot bypassed): %+v", singleRes.GetResults()[0])
	}
	_ = svc.WaitAsync(ctx)
	env.client.consumeDelay = 0

	// 7. Single-candidate remote inflight exceeding 500ms returns UNAVAILABLE (RetryAtUnix = now + 3).
	remoteRec, _ := json.Marshal(autoResetRecord{
		CycleResetAt:    t7d,
		State:           autoResetStateInflight,
		AttemptID:       "remote-attempt",
		RedeemRequestID: "remote-redeem",
		LeaseUntil:      nowUnix + 60,
		UpdatedAt:       nowUnix,
	})
	_ = svc.host().KV().Set(ctx, KVAutoResetNamespace, "99", remoteRec, 0)
	shortCtx, cancel := context.WithTimeout(ctx, 120*time.Millisecond)
	defer cancel()
	timeoutRes, _ := svc.CheckModelAvailability(shortCtx, &pluginv1.CheckModelAvailabilityRequest{
		NowUnix:    nowUnix,
		Candidates: []*pluginv1.ModelAvailabilityCandidate{mkCand(99, 100, t5h, 100, t7d)},
	})
	if timeoutRes.GetResults()[0].GetState() != pluginv1.ModelAvailability_UNAVAILABLE ||
		timeoutRes.GetResults()[0].GetRetryAtUnix() != nowUnix+3 {
		t.Fatalf("single-candidate remote inflight timeout mismatch: %+v", timeoutRes.GetResults()[0])
	}
}

func TestAutoResetCASDedupTakeoverFalseNegativeLockAndOutcomes(t *testing.T) {
	st := persona.DefaultSettings()
	st.AutoResetEnabled = true
	st.AutoResetThresholdDir = "gte"
	st.AutoResetDays = 3
	env := newAutoResetEnv(t, st)
	svc := env.h.svc
	ctx := context.Background()
	nowUnix := testNow.Unix()

	// 1. 5h=100% with 7d=85% NEVER triggers auto-reset; 7d remaining < 3 days with "gte 3" does not trigger.
	svc.ObserveRateLimits(42, ObservedRateLimits{
		PrimaryWindowMinutes:   ptrInt64(300),
		PrimaryUsedPercent:     ptrFloat(100),
		PrimaryResetAt:         ptrInt64(nowUnix + 3600),
		SecondaryWindowMinutes: ptrInt64(10080),
		SecondaryUsedPercent:   ptrFloat(85),
		SecondaryResetAt:       ptrInt64(nowUnix + 5*86400),
	})
	_ = svc.WaitAsync(ctx)
	if env.consumeCalls.Load() != 0 {
		t.Fatalf("5h full with 7d<100 must never consume a reset card, calls=%d", env.consumeCalls.Load())
	}
	if got := svc.MaybeTriggerAutoReset(ctx, 42, nowUnix+2*86400); got != "" || env.consumeCalls.Load() != 0 {
		t.Fatalf("remDays=2 with gte 3 must not trigger: state=%q calls=%d", got, env.consumeCalls.Load())
	}

	// 2. Two-node concurrent CAS deduplication with +-120s cycle jitter -> only 1 upstream /consume!
	zero := time.Duration(0)
	peerSvc := NewService(ServiceConfig{
		Endpoints:        DefaultEndpoints,
		Host:             svc.hostFn,
		Settings:         svc.settingsFn,
		Now:              svc.nowFn,
		OnSessionReset:   svc.onSessionReset,
		UsageRetryDelays: []time.Duration{0},
		AutoResetDelay:   &zero,
	})
	defer peerSvc.Shutdown(ctx)

	svc.StoreResetCount(ctx, 42, 3)
	cycle1 := nowUnix + 5*86400
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Add(1)
		targetSvc := svc
		if i%2 == 1 {
			targetSvc = peerSvc
		}
		jitter := int64((i%5 - 2) * 40) // -80s .. +80s within +-120s
		go func(sv *Service, rUnix int64) {
			defer wg.Done()
			sv.MaybeTriggerAutoReset(ctx, 42, rUnix)
		}(targetSvc, cycle1+jitter)
	}
	wg.Wait()
	_ = svc.WaitAsync(ctx)
	_ = peerSvc.WaitAsync(ctx)

	if env.consumeCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 /consume across concurrent multi-node jittered triggers, got %d", env.consumeCalls.Load())
	}
	if env.sessionRotated.Load() != 1 {
		t.Fatalf("expected OnSessionReset called once, got %d", env.sessionRotated.Load())
	}
	if counts, _ := svc.LoadResetCounts(ctx, []int64{42}); len(counts) != 0 {
		t.Fatalf("expected reset_count cache evicted after reset_ok, got %+v", counts)
	}
	hist, _ := svc.LoadAutoHistories(ctx, []int64{42})
	if len(hist["42"]) != 1 || hist["42"][0].Kind != HistoryKindResetOK || hist["42"][0].WindowsReset != 2 {
		t.Fatalf("expected reset_ok history entry, got %+v", hist["42"])
	}

	// 3. Crash lease takeover reuses the exact same RedeemRequestID!
	cycle2 := nowUnix + 6*86400
	expiredClaim, _ := json.Marshal(autoResetRecord{
		CycleResetAt:    cycle2,
		State:           autoResetStateInflight,
		AttemptID:       "crashed-node-attempt",
		RedeemRequestID: "fixed-idempotent-redeem-id",
		LeaseUntil:      nowUnix - 10,
		UpdatedAt:       nowUnix - 105,
	})
	_ = svc.host().KV().Set(ctx, KVAutoResetNamespace, "42", expiredClaim, 0)
	svc.invalidateLocalResetState(42)

	svc.MaybeTriggerAutoReset(ctx, 42, cycle2)
	_ = svc.WaitAsync(ctx)
	if env.consumeCalls.Load() != 2 || env.lastRedeemID.Load() != "fixed-idempotent-redeem-id" {
		t.Fatalf("crash takeover failed to reuse RedeemRequestID: calls=%d lastRedeemID=%v", env.consumeCalls.Load(), env.lastRedeemID.Load())
	}

	// 4. CAS network timeout false-negative read-back verification.
	fnKV := &falseNegativeCASKV{KV: svc.host().KV()}
	fnKV.failOnce.Store(true)
	origHost := svc.host()
	svc.hostFn = func() pluginsdk.Host {
		return &autoResetFakeHost{
			Host:   origHost,
			kv:     fnKV,
			client: env.client,
			acc:    &pluginv1.Account{Id: 42, Platform: "openai", Type: TypeOAuth, CredentialsJson: `{"access_token":"at-42"}`, Properties: &pluginv1.AccountProperties{Status: "active"}},
		}
	}
	cycle3 := nowUnix + 4*86400
	if stClaim := svc.MaybeTriggerAutoReset(ctx, 42, cycle3); stClaim != autoResetStateInflight {
		t.Fatalf("expected false-negative CAS read-back to recover inflight claim, got %q", stClaim)
	}
	_ = svc.WaitAsync(ctx)
	if env.consumeCalls.Load() != 3 {
		t.Fatalf("expected worker to run after false-negative CAS recovery, calls=%d", env.consumeCalls.Load())
	}
	svc.hostFn = func() pluginsdk.Host { return origHost }

	// 5. Mutual exclusion with manual reset lock (codex-reset:<id>).
	manualLock, ok, err := svc.host().Locks().TryAcquire(ctx, ResetLockName(42), resetLockTTL)
	if err != nil || !ok {
		t.Fatalf("acquire manual lock: ok=%v err=%v", ok, err)
	}
	cycle4 := nowUnix + int64(3.5*86400)
	svc.MaybeTriggerAutoReset(ctx, 42, cycle4)
	_ = svc.WaitAsync(ctx)
	_ = manualLock.Release(ctx)
	if env.consumeCalls.Load() != 3 {
		t.Fatalf("auto-reset must not call /consume while manual lock is held, calls=%d", env.consumeCalls.Load())
	}
	if _, stillClaimed := svc.refreshAutoResetState(ctx, 42); stillClaimed {
		t.Fatalf("expected yielded auto-reset to release inflight KV claim")
	}

	// 6. Outcome "no_credit" sets reset_count to 0 and skips repeat attempts in same cycle.
	env.consumeBody.Store(`{"code":"no_credit","windows_reset":0}`)
	svc.MaybeTriggerAutoReset(ctx, 42, cycle4)
	_ = svc.WaitAsync(ctx)
	if counts, _ := svc.LoadResetCounts(ctx, []int64{42}); counts["42"].AvailableCount != 0 {
		t.Fatalf("expected reset_count=0 after no_credit, got %+v", counts)
	}
	svc.MaybeTriggerAutoReset(ctx, 42, cycle4+30)
	_ = svc.WaitAsync(ctx)
	if env.consumeCalls.Load() != 4 {
		t.Fatalf("expected no_credit cycle not to retry /consume, calls=%d", env.consumeCalls.Load())
	}

	// 7. Outcome "nothing_to_reset" & "lte" direction + upstream 502 "failed" 30s backoff.
	svc.UpsertAccountSettingsJSON(42, `{"auto_reset_mode":"on","auto_reset_threshold_dir":"lte","auto_reset_days":2}`)
	env.consumeBody.Store(`{"code":"nothing_to_reset","windows_reset":0}`)
	cycle5 := nowUnix + int64(1.5*86400)
	svc.MaybeTriggerAutoReset(ctx, 42, cycle5)
	_ = svc.WaitAsync(ctx)
	hist, _ = svc.LoadAutoHistories(ctx, []int64{42})
	if hist["42"][0].Kind != HistoryKindResetNothing {
		t.Fatalf("expected reset_nothing, got %+v", hist["42"][0])
	}

	env.consumeStatus.Store(502)
	env.consumeBody.Store(`{"error":{"message":"bad gateway"}}`)
	cycle6 := nowUnix + 86400
	svc.MaybeTriggerAutoReset(ctx, 42, cycle6)
	_ = svc.WaitAsync(ctx)
	callsAfterFail := env.consumeCalls.Load()
	// Within 30s backoff: must not storm-retry.
	svc.MaybeTriggerAutoReset(ctx, 42, cycle6)
	_ = svc.WaitAsync(ctx)
	if env.consumeCalls.Load() != callsAfterFail {
		t.Fatalf("expected 30s backoff after reset_failed, calls=%d -> %d", callsAfterFail, env.consumeCalls.Load())
	}
}

func TestClassifyErrorAntiDisableProtections(t *testing.T) {
	st := persona.DefaultSettings()
	env := newAutoResetEnv(t, st)
	svc := env.h.svc
	ctx := context.Background()
	qh, err := QuotaHeadersFromManifest(testManifest)
	if err != nil {
		t.Fatal(err)
	}
	nowUnix := testNow.Unix()

	// 1. Protection A1: transient RPM 429 during Credits usage must NOT trigger UsedUpUntil ACTION_DISABLE.
	accCredits := &pluginv1.Account{
		Id:           51,
		Type:         TypeOAuth,
		SettingsJson: `{"auto_credits_mode":"on"}`,
	}
	fullAndCreditsHeaders := map[string]string{
		"x-codex-primary-window-minutes": "300",
		"x-codex-primary-used-percent":   "100",
		"x-codex-primary-reset-at":       strconv.FormatInt(nowUnix+3600, 10),
		"x-codex-credits-has-credits":    "true",
		"x-codex-credits-balance":        "9.25",
	}
	rTransient, err := svc.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{
		Account:    accCredits,
		Status:     429,
		Headers:    fullAndCreditsHeaders,
		BodyPrefix: []byte(`{"error":{"message":"Too many requests","code":"rate_limit_exceeded"}}`),
	}, qh)
	if err != nil {
		t.Fatal(err)
	}
	if rTransient.GetAutomaticState() != nil {
		t.Fatalf("transient 429 with active Credits must NOT disable account: %+v", rTransient)
	}

	// Cached KV Credits without credits headers on 429 also shields against UsedUpUntil false disable.
	svc.StoreCredits(ctx, 51, CreditsSnapshot{HasCredits: true, Balance: "5.00", UpdatedAt: nowUnix})
	rCachedCredits, _ := svc.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{
		Account: accCredits,
		Status:  429,
		Headers: map[string]string{
			"x-codex-primary-window-minutes": "300",
			"x-codex-primary-used-percent":   "100",
			"x-codex-primary-reset-at":       strconv.FormatInt(nowUnix+3600, 10),
		},
		BodyPrefix: []byte(`{"error":{"message":"slow down"}}`),
	}, qh)
	if rCachedCredits.GetAutomaticState() != nil {
		t.Fatalf("transient 429 with cached Credits must NOT disable account: %+v", rCachedCredits)
	}

	// Explicit zero balance on 429 headers DOES fall through to UsedUpUntil disable.
	rZeroBal, _ := svc.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{
		Account: accCredits,
		Status:  429,
		Headers: map[string]string{
			"x-codex-primary-window-minutes": "300",
			"x-codex-primary-used-percent":   "100",
			"x-codex-primary-reset-at":       strconv.FormatInt(nowUnix+3600, 10),
			"x-codex-credits-has-credits":    "true",
			"x-codex-credits-balance":        "0.00",
		},
		BodyPrefix: []byte(`{"error":{"message":"slow down"}}`),
	}, qh)
	if rZeroBal.GetAutomaticState().GetAction() != pluginv1.AccountAutomaticState_ACTION_DISABLE {
		t.Fatalf("zero credits balance 429 should disable until reset: %+v", rZeroBal)
	}

	// 2. Protection A2: spend_limit_reached / credit_balance_exhausted unlocks at earliest free quota recovery (now+2h, NOT 24h or 20d!).
	recoverAt := nowUnix + 2*3600
	rSpend, _ := svc.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{
		Account: accCredits,
		Status:  429,
		Headers: map[string]string{
			"x-codex-primary-window-minutes":   "300",
			"x-codex-primary-used-percent":     "100",
			"x-codex-primary-reset-at":         strconv.FormatInt(recoverAt, 10),
			"x-codex-secondary-window-minutes": "10080",
			"x-codex-secondary-used-percent":   "40",
			"x-codex-secondary-reset-at":       strconv.FormatInt(nowUnix+5*86400, 10),
		},
		BodyPrefix: []byte(`{"error":{"code":"credit_balance_exhausted","resets_at":` + strconv.FormatInt(nowUnix+20*86400, 10) + `}}`),
	}, qh)
	if rSpend.GetAutomaticState().GetAction() != pluginv1.AccountAutomaticState_ACTION_DISABLE ||
		rSpend.GetAutomaticState().GetUntilUnix() != recoverAt {
		t.Fatalf("credit_balance_exhausted should unlock at free window recovery %d, got %+v", recoverAt, rSpend.GetAutomaticState())
	}

	// 3. Protection B: auto_reset eligible 429 returns FAILOVER + 15s Cooldown + AutomaticState == nil, and falls back to DISABLE if no_credit.
	reset7d := nowUnix + 5*86400
	accAutoReset := &pluginv1.Account{
		Id:           42,
		Type:         TypeOAuth,
		SettingsJson: `{"auto_reset_mode":"on","auto_reset_threshold_dir":"gte","auto_reset_days":3}`,
	}
	env.consumeBody.Store(`{"code":"no_credit","windows_reset":0}`)
	rAuto, err := svc.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{
		Account: accAutoReset,
		Status:  429,
		Headers: map[string]string{
			"x-codex-primary-window-minutes":   "300",
			"x-codex-primary-used-percent":     "30",
			"x-codex-primary-reset-at":         strconv.FormatInt(nowUnix+3600, 10),
			"x-codex-secondary-window-minutes": "10080",
			"x-codex-secondary-used-percent":   "100",
			"x-codex-secondary-reset-at":       strconv.FormatInt(reset7d, 10),
		},
		BodyPrefix: []byte(`{"error":{"type":"usage_limit_reached","message":"Weekly limit reached"}}`),
	}, qh)
	if err != nil {
		t.Fatal(err)
	}
	if rAuto.GetAction() != pluginv1.ClassifyErrorResponse_ACTION_FAILOVER ||
		rAuto.GetCooldownUntilUnix() != nowUnix+15 ||
		rAuto.GetAutomaticState() != nil {
		t.Fatalf("auto-reset 429 must return FAILOVER + 15s cooldown + nil AutomaticState, got %+v", rAuto)
	}
	_ = svc.WaitAsync(ctx)

	// Now that background worker saw "no_credit" for reset7d, a subsequent 429 falls back to ACTION_DISABLE!
	rFallback, _ := svc.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{
		Account: accAutoReset,
		Status:  429,
		Headers: map[string]string{
			"x-codex-secondary-window-minutes": "10080",
			"x-codex-secondary-used-percent":   "100",
			"x-codex-secondary-reset-at":       strconv.FormatInt(reset7d, 10),
		},
		BodyPrefix: []byte(`{"error":{"type":"usage_limit_reached"}}`),
	}, qh)
	if rFallback.GetAutomaticState().GetAction() != pluginv1.AccountAutomaticState_ACTION_DISABLE ||
		rFallback.GetAutomaticState().GetUntilUnix() != reset7d {
		t.Fatalf("expected fallback ACTION_DISABLE after no_credit, got %+v", rFallback.GetAutomaticState())
	}
}

func TestPostResetCreditsShieldPreservedAndManualResetCleanup(t *testing.T) {
	st := persona.DefaultSettings()
	st.AutoResetEnabled = true
	st.AutoCreditsEnabled = false
	env := newAutoResetEnv(t, st)
	svc := env.h.svc
	ctx := context.Background()

	curNow := testNow
	svc.nowFn = func() time.Time { return curNow }
	t0 := curNow.Unix()
	t5h := t0 + 2*3600
	t7d := t0 + 5*86400

	mkCandAt := func(updatedAt int64, u5h, u7d float64) *pluginv1.ModelAvailabilityCandidate {
		return &pluginv1.ModelAvailabilityCandidate{
			AccountId:   42,
			AccountType: TypeOAuth,
			Model:       "gpt-6.3-astra",
			Quota: &pluginv1.AccountQuotaSnapshot{
				UpdatedAtUnix: updatedAt,
				Windows: []*pluginv1.QuotaWindow{
					{Key: "5h", Utilization: u5h, ResetsAtUnix: t5h},
					{Key: "7d", Utilization: u7d, ResetsAtUnix: t7d},
				},
			},
		}
	}

	// 1. Trigger auto-reset to "done" at t0.
	if stClaim := svc.MaybeTriggerAutoReset(ctx, 42, t7d); stClaim != autoResetStateInflight {
		t.Fatalf("expected inflight, got %q", stClaim)
	}
	_ = svc.WaitAsync(ctx)
	rec, ok := svc.refreshAutoResetState(ctx, 42)
	if !ok || rec.State != autoResetStateDone {
		t.Fatalf("expected done record, got ok=%v rec=%+v", ok, rec)
	}

	// 2. [M2.1] Fresh core snapshot captured AFTER reset (UpdatedAtUnix > ar.UpdatedAt) with 5h=100%
	// MUST trigger UNAVAILABLE ("credits_disabled") shield instead of being wiped!
	curNow = curNow.Add(5 * time.Second)
	resFreshSnap, err := svc.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
		NowUnix:    curNow.Unix(),
		Candidates: []*pluginv1.ModelAvailabilityCandidate{mkCandAt(t0+3, 100, 12)},
	})
	if err != nil {
		t.Fatal(err)
	}
	gotSnap := resFreshSnap.GetResults()[0]
	if gotSnap.GetState() != pluginv1.ModelAvailability_UNAVAILABLE || gotSnap.GetReason() != availReasonCreditsDisabled || gotSnap.GetRetryAtUnix() != t5h {
		t.Fatalf("fresh post-reset 5h=100%% snapshot must engage credits shield, got %+v", gotSnap)
	}

	// 3. [M2.1] Passive ObserveRateLimits after reset reporting 5h=100% (even when core snapshot is stale)
	// MUST also engage the credits shield throughout the remaining week!
	svc.ObserveRateLimits(42, ObservedRateLimits{
		PrimaryWindowMinutes:   ptrInt64(300),
		PrimaryUsedPercent:     ptrFloat(100),
		PrimaryResetAt:         ptrInt64(t5h),
		SecondaryWindowMinutes: ptrInt64(10080),
		SecondaryUsedPercent:   ptrFloat(15),
		SecondaryResetAt:       ptrInt64(t7d),
	})
	_ = svc.WaitAsync(ctx)
	resObs, _ := svc.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
		NowUnix:    curNow.Unix(),
		Candidates: []*pluginv1.ModelAvailabilityCandidate{mkCandAt(t0, 20, 100)},
	})
	gotObs := resObs.GetResults()[0]
	if gotObs.GetState() != pluginv1.ModelAvailability_UNAVAILABLE || gotObs.GetReason() != availReasonCreditsDisabled || gotObs.GetRetryAtUnix() != t5h {
		t.Fatalf("post-reset observed 5h=100%% must engage credits shield, got %+v", gotObs)
	}

	// 4. [M2.2] Manual HandleResetConsume clears observedWindows, evicts reset_count & auto_reset record, and calls OnSessionReset!
	svc.StoreResetCount(ctx, 42, 2)
	rotBefore := env.sessionRotated.Load()
	httpResp, err := svc.HandleResetConsume(ctx, &pluginv1.HTTPRequest{
		Caller: &pluginv1.Caller{UserId: 1},
		Body:   []byte(`{"account_ids":[42]}`),
	})
	if err != nil || httpResp.GetStatus() != 200 {
		t.Fatalf("manual HandleResetConsume = %d %s (err=%v)", httpResp.GetStatus(), httpResp.GetBody(), err)
	}
	if env.sessionRotated.Load() != rotBefore+1 {
		t.Fatalf("expected manual HandleResetConsume to rotate session slots: %d -> %d", rotBefore, env.sessionRotated.Load())
	}
	if _, hasRec := svc.refreshAutoResetState(ctx, 42); hasRec {
		t.Fatalf("expected manual HandleResetConsume to clear prior auto_reset record")
	}
	if counts, _ := svc.LoadResetCounts(ctx, []int64{42}); len(counts) != 0 {
		t.Fatalf("expected manual HandleResetConsume to evict reset_count cache, got %+v", counts)
	}
	// Stale observedWindows 5h=100% was cleared, so healthy snapshot now routes AVAILABLE immediately.
	resAfterManual, _ := svc.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
		NowUnix:    curNow.Unix(),
		Candidates: []*pluginv1.ModelAvailabilityCandidate{mkCandAt(curNow.Unix(), 5, 10)},
	})
	if resAfterManual.GetResults()[0].GetState() != pluginv1.ModelAvailability_AVAILABLE {
		t.Fatalf("expected AVAILABLE immediately after manual reset cleared observedWindows, got %+v", resAfterManual.GetResults()[0])
	}
}

func TestNothingToResetFallbackAndSecondCardInSameWeek(t *testing.T) {
	st := persona.DefaultSettings()
	st.AutoResetEnabled = true
	st.AutoResetThresholdDir = "gte"
	st.AutoResetDays = 3
	env := newAutoResetEnv(t, st)
	svc := env.h.svc
	ctx := context.Background()
	qh, err := QuotaHeadersFromManifest(testManifest)
	if err != nil {
		t.Fatal(err)
	}

	curNow := testNow
	svc.nowFn = func() time.Time { return curNow }
	acc := &pluginv1.Account{Id: 42, Type: TypeOAuth}

	// 1. [M3.1 & M3.3] outcomeNothingToReset records "nothing_to_reset" (NOT "done") and subsequent 429 disables instead of 15s loop!
	cycleNothing := curNow.Unix() + 5*86400
	env.consumeBody.Store(`{"code":"nothing_to_reset","windows_reset":0}`)
	svc.MaybeTriggerAutoReset(ctx, 42, cycleNothing)
	_ = svc.WaitAsync(ctx)

	recNothing, ok := svc.refreshAutoResetState(ctx, 42)
	if !ok || recNothing.State != autoResetStateNothing {
		t.Fatalf("expected state=%q, got ok=%v rec=%+v", autoResetStateNothing, ok, recNothing)
	}
	rAfterNothing, err := svc.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{
		Account: acc,
		Status:  429,
		Headers: map[string]string{
			"x-codex-secondary-window-minutes": "10080",
			"x-codex-secondary-used-percent":   "100",
			"x-codex-secondary-reset-at":       strconv.FormatInt(cycleNothing, 10),
		},
		BodyPrefix: []byte(`{"error":{"type":"usage_limit_reached"}}`),
	}, qh)
	if err != nil {
		t.Fatal(err)
	}
	if rAfterNothing.GetAutomaticState().GetAction() != pluginv1.AccountAutomaticState_ACTION_DISABLE ||
		rAfterNothing.GetAutomaticState().GetUntilUnix() != cycleNothing {
		t.Fatalf("429 after nothing_to_reset MUST fall back to ACTION_DISABLE (no 15s loop), got %+v", rAfterNothing)
	}

	// 2. [M3.2 & M3.3] Same-week 2nd reset card unlock & post-15s grace loop prevention.
	env.consumeBody.Store(`{"code":"reset","windows_reset":2}`)
	cycleWeek := curNow.Unix() + 6*86400
	callsBefore := env.consumeCalls.Load()

	// Card #1 redeemed at curNow.
	if st1 := svc.MaybeTriggerAutoReset(ctx, 42, cycleWeek); st1 != autoResetStateInflight {
		t.Fatalf("card #1 expected inflight, got %q", st1)
	}
	_ = svc.WaitAsync(ctx)
	firstRedeemID, _ := env.lastRedeemID.Load().(string)
	if env.consumeCalls.Load() != callsBefore+1 || firstRedeemID == "" {
		t.Fatalf("card #1 consume mismatch: calls=%d rid=%q", env.consumeCalls.Load(), firstRedeemID)
	}

	// Within <= 15s post-done grace: late concurrent 429 is still shielded from ACTION_DISABLE.
	curNow = curNow.Add(10 * time.Second)
	rLateInflight, _ := svc.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{
		Account: acc,
		Status:  429,
		Headers: map[string]string{
			"x-codex-secondary-window-minutes": "10080",
			"x-codex-secondary-used-percent":   "100",
			"x-codex-secondary-reset-at":       strconv.FormatInt(cycleWeek, 10),
		},
		BodyPrefix: []byte(`{"error":{"type":"usage_limit_reached"}}`),
	}, qh)
	if rLateInflight.GetAutomaticState() != nil || rLateInflight.GetCooldownUntilUnix() != curNow.Unix()+15 {
		t.Fatalf("late 429 within 15s post-done grace should suppress disable, got %+v", rLateInflight)
	}

	// Past 15s grace (and past 120s) WITHOUT QuotaRecovered (<100% never seen):
	// MUST NOT burn a 2nd card, and persistent 429 MUST trigger ACTION_DISABLE!
	curNow = curNow.Add(180 * time.Second)
	rPersistent429, _ := svc.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{
		Account: acc,
		Status:  429,
		Headers: map[string]string{
			"x-codex-secondary-window-minutes": "10080",
			"x-codex-secondary-used-percent":   "100",
			"x-codex-secondary-reset-at":       strconv.FormatInt(cycleWeek, 10),
		},
		BodyPrefix: []byte(`{"error":{"type":"usage_limit_reached"}}`),
	}, qh)
	_ = svc.WaitAsync(ctx)
	if env.consumeCalls.Load() != callsBefore+1 {
		t.Fatalf("must NOT spend 2nd card when 7d never recovered below 100%%, calls=%d", env.consumeCalls.Load())
	}
	if rPersistent429.GetAutomaticState().GetAction() != pluginv1.AccountAutomaticState_ACTION_DISABLE {
		t.Fatalf("persistent 429 past 15s grace without new reset MUST fall back to ACTION_DISABLE, got %+v", rPersistent429)
	}

	// Now observe real quota recovery (7d drops to 8% < 100%) -> marks QuotaRecovered = true!
	svc.ObserveRateLimits(42, ObservedRateLimits{
		SecondaryWindowMinutes: ptrInt64(10080),
		SecondaryUsedPercent:   ptrFloat(8),
		SecondaryResetAt:       ptrInt64(cycleWeek),
	})
	_ = svc.WaitAsync(ctx)
	recRecovered, ok := svc.refreshAutoResetState(ctx, 42)
	if !ok || !recRecovered.QuotaRecovered {
		t.Fatalf("expected QuotaRecovered=true after observing 7d<100%%, got %+v", recRecovered)
	}

	// Later in the SAME week (UpdatedAt > 120s ago and QuotaRecovered == true), 7d hits 100% a 2nd time -> unlocks Card #2!
	rSecondCard, _ := svc.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{
		Account: acc,
		Status:  429,
		Headers: map[string]string{
			"x-codex-secondary-window-minutes": "10080",
			"x-codex-secondary-used-percent":   "100",
			"x-codex-secondary-reset-at":       strconv.FormatInt(cycleWeek+20, 10),
		},
		BodyPrefix: []byte(`{"error":{"type":"usage_limit_reached"}}`),
	}, qh)
	if rSecondCard.GetAutomaticState() != nil || rSecondCard.GetAction() != pluginv1.ClassifyErrorResponse_ACTION_FAILOVER {
		t.Fatalf("2nd card claim on 429 should suppress ACTION_DISABLE while resetting, got %+v", rSecondCard)
	}
	_ = svc.WaitAsync(ctx)
	secondRedeemID, _ := env.lastRedeemID.Load().(string)
	if env.consumeCalls.Load() != callsBefore+2 || secondRedeemID == firstRedeemID {
		t.Fatalf("expected 2nd reset card redeemed with fresh RedeemRequestID: calls=%d rid1=%q rid2=%q", env.consumeCalls.Load(), firstRedeemID, secondRedeemID)
	}
}

func TestCreditsHeaderBoolParityAndSymmetricalFailedRetryCap(t *testing.T) {
	st := persona.DefaultSettings()
	st.AutoResetEnabled = true
	st.AutoResetDays = 3
	env := newAutoResetEnv(t, st)
	svc := env.h.svc
	ctx := context.Background()
	qh, err := QuotaHeadersFromManifest(testManifest)
	if err != nil {
		t.Fatal(err)
	}

	// 1. [S1] parseHeaderBool & hasUsableCreditsFor429 parity with Rust wire_tap parse_bool_str ("1"/"0", balance-only).
	for _, tc := range []struct {
		in     string
		wantV  bool
		wantOK bool
	}{
		{"true", true, true},
		{" TRUE ", true, true},
		{"1", true, true},
		{" 1 ", true, true},
		{"false", false, true},
		{" FALSE ", false, true},
		{"0", false, true},
		{" 0 ", false, true},
		{"", false, false},
		{"yes", false, false},
	} {
		if v, ok := parseHeaderBool(tc.in); v != tc.wantV || ok != tc.wantOK {
			t.Fatalf("parseHeaderBool(%q) = (%v, %v), want (%v, %v)", tc.in, v, ok, tc.wantV, tc.wantOK)
		}
	}

	nowUnix := testNow.Unix()
	accCredits := &pluginv1.Account{Id: 77, Type: TypeOAuth, SettingsJson: `{"auto_credits_mode":"on"}`}
	// Positive balance header alone (without has-credits header or KV cache) shields transient 429.
	rBalOnly, _ := svc.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{
		Account: accCredits,
		Status:  429,
		Headers: map[string]string{
			"x-codex-primary-window-minutes": "300",
			"x-codex-primary-used-percent":   "100",
			"x-codex-primary-reset-at":       strconv.FormatInt(nowUnix+3600, 10),
			"x-codex-credits-balance":        "4.20",
		},
		BodyPrefix: []byte(`{"error":{"message":"transient rpm"}}`),
	}, qh)
	if rBalOnly.GetAutomaticState() != nil {
		t.Fatalf("positive balance header alone must shield transient 429, got %+v", rBalOnly)
	}

	// "x-codex-credits-has-credits: 0" must NOT fall through to stale cached KV Credits!
	svc.StoreCredits(ctx, 77, CreditsSnapshot{HasCredits: true, Balance: "10.00", UpdatedAt: nowUnix})
	rZeroFlag, _ := svc.ClassifyError(ctx, &pluginv1.ClassifyErrorRequest{
		Account: accCredits,
		Status:  429,
		Headers: map[string]string{
			"x-codex-primary-window-minutes": "300",
			"x-codex-primary-used-percent":   "100",
			"x-codex-primary-reset-at":       strconv.FormatInt(nowUnix+3600, 10),
			"x-codex-credits-has-credits":    "0",
		},
		BodyPrefix: []byte(`{"error":{"message":"exhausted"}}`),
	}, qh)
	if rZeroFlag.GetAutomaticState().GetAction() != pluginv1.AccountAutomaticState_ACTION_DISABLE {
		t.Fatalf("has-credits=0 must override stale KV cache and disable, got %+v", rZeroFlag)
	}

	// 2. [S2] Symmetrical single retry after 30s backoff across CheckModelAvailability & MaybeTriggerAutoReset, capped at FailCount == 2.
	curNow := testNow
	svc.nowFn = func() time.Time { return curNow }
	env.consumeStatus.Store(502)
	env.consumeBody.Store(`{"error":{"message":"upstream gateway timeout"}}`)

	cycleFail := curNow.Unix() + 5*86400
	cand := &pluginv1.ModelAvailabilityCandidate{
		AccountId:   42,
		AccountType: TypeOAuth,
		Model:       "gpt-6.3-astra",
		Quota: &pluginv1.AccountQuotaSnapshot{
			UpdatedAtUnix: curNow.Unix(),
			Windows: []*pluginv1.QuotaWindow{
				{Key: "7d", Utilization: 100, ResetsAtUnix: cycleFail},
			},
		},
	}

	// Failure #1 via CheckModelAvailability.
	avail1, _ := svc.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
		NowUnix:    curNow.Unix(),
		Candidates: []*pluginv1.ModelAvailabilityCandidate{cand, {AccountId: 43, AccountType: TypeOAuth, Model: "gpt-6.3-astra"}},
	})
	if avail1.GetResults()[0].GetReason() != availReasonResetInflight {
		t.Fatalf("attempt #1 should enter auto_reset_inflight, got %+v", avail1.GetResults()[0])
	}
	_ = svc.WaitAsync(ctx)
	rec1, _ := svc.refreshAutoResetState(ctx, 42)
	if rec1.State != autoResetStateFailed || rec1.FailCount != 1 || env.consumeCalls.Load() != 1 {
		t.Fatalf("expected FailCount=1 after first failure, got rec=%+v calls=%d", rec1, env.consumeCalls.Load())
	}

	// Within 30s backoff (+15s): CheckModelAvailability does NOT retry and falls through to credits_disabled shield.
	curNow = curNow.Add(15 * time.Second)
	availBackoff, _ := svc.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
		NowUnix:    curNow.Unix(),
		Candidates: []*pluginv1.ModelAvailabilityCandidate{cand},
	})
	if availBackoff.GetResults()[0].GetReason() != availReasonCreditsDisabled || env.consumeCalls.Load() != 1 {
		t.Fatalf("within 30s backoff must shield without retry: %+v calls=%d", availBackoff.GetResults()[0], env.consumeCalls.Load())
	}

	// At >= 30s (+31s total): CheckModelAvailability symmetrically triggers Retry #2!
	curNow = curNow.Add(16 * time.Second)
	availRetry, _ := svc.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
		NowUnix:    curNow.Unix(),
		Candidates: []*pluginv1.ModelAvailabilityCandidate{cand, {AccountId: 43, AccountType: TypeOAuth, Model: "gpt-6.3-astra"}},
	})
	if availRetry.GetResults()[0].GetReason() != availReasonResetInflight {
		t.Fatalf("after 30s backoff CheckModelAvailability must symmetrically retry once, got %+v", availRetry.GetResults()[0])
	}
	_ = svc.WaitAsync(ctx)
	rec2, _ := svc.refreshAutoResetState(ctx, 42)
	if rec2.State != autoResetStateFailed || rec2.FailCount != 2 || env.consumeCalls.Load() != 2 {
		t.Fatalf("expected terminal FailCount=2 after second failure, got rec=%+v calls=%d", rec2, env.consumeCalls.Load())
	}

	// Past another 60s with FailCount == 2: BOTH CheckModelAvailability and MaybeTriggerAutoReset treat as terminal!
	curNow = curNow.Add(60 * time.Second)
	availTerminal, _ := svc.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
		NowUnix:    curNow.Unix(),
		Candidates: []*pluginv1.ModelAvailabilityCandidate{cand},
	})
	stTerminal := svc.MaybeTriggerAutoReset(ctx, 42, cycleFail)
	_ = svc.WaitAsync(ctx)
	if availTerminal.GetResults()[0].GetReason() != availReasonCreditsDisabled || stTerminal != autoResetStateFailed || env.consumeCalls.Load() != 2 {
		t.Fatalf("FailCount>=2 must terminate retries symmetrically: avail=%+v st=%q calls=%d", availTerminal.GetResults()[0], stTerminal, env.consumeCalls.Load())
	}
}

func ptrInt64(v int64) *int64     { return &v }
func ptrFloat(v float64) *float64 { return &v }
