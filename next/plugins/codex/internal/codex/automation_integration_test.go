package codex

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	acctpkg "github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/account"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
	"google.golang.org/grpc"
)

type autoIntegrationClient struct {
	pluginv1.HostServiceClient
	consumeCalls   atomic.Int32
	accountsChecks atomic.Int32
}

func (c *autoIntegrationClient) SendAccountRequest(_ context.Context, in *pluginv1.SendAccountRequestRequest, _ ...grpc.CallOption) (*pluginv1.ExecutionHTTPResponse, error) {
	u := in.GetUrl()
	switch {
	case strings.HasSuffix(u, "/rate-limit-reset-credits/consume"):
		c.consumeCalls.Add(1)
		return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte(`{"code":"reset","windows_reset":2}`)}, nil
	case strings.Contains(u, "/wham/accounts/check"):
		c.accountsChecks.Add(1)
		return &pluginv1.ExecutionHTTPResponse{
			Status: 200,
			Body: []byte(`{
				"accounts": {
					"acct-int": {
						"account": {"plan_type": "pro"}
					}
				},
				"account_ordering": ["acct-int"]
			}`),
		}, nil
	default:
		return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte(`{}`)}, nil
	}
}

func (c *autoIntegrationClient) RefreshAccountQuota(_ context.Context, _ *pluginv1.RefreshAccountQuotaRequest, _ ...grpc.CallOption) (*pluginv1.RefreshAccountQuotaResponse, error) {
	return &pluginv1.RefreshAccountQuotaResponse{}, nil
}

func (c *autoIntegrationClient) SetAccountAutomaticState(_ context.Context, _ *pluginv1.SetAccountAutomaticStateRequest, _ ...grpc.CallOption) (*pluginv1.SetAccountAutomaticStateResponse, error) {
	return &pluginv1.SetAccountAutomaticStateResponse{Status: "active"}, nil
}

type autoIntegrationHost struct {
	pluginsdk.Host
	client *autoIntegrationClient
	acc    *pluginv1.Account
}

func (h *autoIntegrationHost) Client() pluginv1.HostServiceClient { return h.client }

func (h *autoIntegrationHost) Account(_ context.Context, _ int64) (*pluginv1.Account, error) {
	return h.acc, nil
}

func (h *autoIntegrationHost) ListAccounts(_ context.Context, _ pluginsdk.AccountQuery) ([]pluginsdk.AccountSummary, string, error) {
	return []pluginsdk.AccountSummary{{
		ID:           h.acc.GetId(),
		Type:         h.acc.GetType(),
		Status:       "active",
		Enabled:      true,
		SettingsJSON: h.acc.GetSettingsJson(),
	}}, "", nil
}

func TestBridgeRateLimitsPreemptiveAutoResetRotatesSessionSlotsAndAccountsCheckVerifiesPlan(t *testing.T) {
	t.Setenv("SUB2API_PLUGIN_BIN_DIR", "")
	t.Setenv("SUB2API_CODEX_CLI", "")

	p, err := New(testManifest)
	if err != nil {
		t.Fatal(err)
	}
	p.fixedNowUnixNano.Store(testNow.UnixNano())
	h := pluginsdktest.Start(t, p, pluginsdktest.Options{Manifest: testManifest})
	t.Cleanup(func() { _ = p.Shutdown(context.Background()) })

	ctx := context.Background()
	pastUntil := "2026-12-20T09:04:31Z"
	idt := fakeJWT(map[string]any{
		"email": "pro@example.com",
		authClaim: map[string]any{
			"chatgpt_account_id":                "acct-int",
			"chatgpt_plan_type":                 "plus",
			"chatgpt_subscription_active_until": pastUntil,
		},
	})
	acc := &pluginv1.Account{
		Id:              88,
		Platform:        PlatformID,
		Type:            TypeOAuth,
		CredentialsJson: `{"access_token":"at-88","id_token":"` + idt + `","chatgpt_account_id":"acct-int","plan_type":"plus","subscription_active_until":"` + pastUntil + `"}`,
		SettingsJson:    `{"auto_reset_mode":"on","auto_reset_threshold_dir":"gte","auto_reset_days":3,"auto_credits_mode":"on"}`,
		Properties:      &pluginv1.AccountProperties{Status: "active"},
	}

	ic := &autoIntegrationClient{HostServiceClient: p.host.Client()}
	ih := &autoIntegrationHost{Host: p.host, client: ic, acc: acc}
	p.host = ih
	_ = p.sim.Init(ctx, ih)
	p.acct.SyncAccountPolicies(ctx)

	// 1. Dispatch a turn via BuildUpstream to allocate a pooled SessionSlot and activate background telemetry.
	req1 := &pluginv1.ExecuteRequest{
		Account: acc,
		Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponses, ClientProtocol: ProtocolChat, ApiKeyId: 9, SessionFingerprint: "sess-a"},
		Body:    []byte(`{"model":"gpt-6.3-astra","input":[{"role":"user","content":"hello"}]}`),
	}
	up1, err := p.BuildUpstream(ctx, req1)
	if err != nil {
		t.Fatalf("BuildUpstream 1: %v", err)
	}
	firstSessionID := up1.GetHeaders()["session-id"]
	if firstSessionID == "" {
		t.Fatalf("expected pooled session-id on first turn")
	}

	// Seed a ChatGPT cookie via bridge stdout observation and verify cookie is stored.
	cookieLine, _ := json.Marshal(map[string]any{
		"kind":        "headers",
		"account_id":  88,
		"status":      200,
		"url":         "https://chatgpt.com/backend-api/codex/responses",
		"set_cookies": []string{"__oailb=keep-me; Path=/; Domain=chatgpt.com; Secure; HttpOnly"},
	})
	p.sim.ObserveBridgeLine(cookieLine)
	_ = p.sim.WaitAsync(ctx)

	// 2. Trigger background owner tick so wham/accounts/check runs and verifies real-time plan "pro".
	p.sim.TriggerOwnerTick(ctx)
	if ic.accountsChecks.Load() == 0 {
		t.Fatalf("expected wham/accounts/check to run during owner boot")
	}
	subResp, err := p.HandleHTTP(ctx, &pluginv1.HTTPRequest{
		Method:    http.MethodPost,
		Path:      "/subscription/summary",
		RoutePath: "/subscription/summary",
		Caller:    &pluginv1.Caller{UserId: 1},
		Body:      []byte(`{"account_ids":[88]}`),
	})
	if err != nil || subResp.GetStatus() != http.StatusOK {
		t.Fatalf("subscription summary = %d %s (%v)", subResp.GetStatus(), subResp.GetBody(), err)
	}
	var subOut struct {
		Data acctpkg.SubscriptionSummaryResponse `json:"data"`
	}
	if err := json.Unmarshal(subResp.GetBody(), &subOut); err != nil {
		t.Fatal(err)
	}
	gotSub := subOut.Data.Accounts["88"]
	if gotSub.Plan != "pro" || gotSub.ActiveUntil != pastUntil || gotSub.VerifiedAt != testNow.Unix() {
		t.Fatalf("expected accounts/check to verify plan=pro while preserving ActiveUntil: %+v", gotSub)
	}

	// 3. Emit passive bridge rate_limits observation with 7d = 100% (5 days left) and Credits balance "19.90".
	reset7d := testNow.Unix() + 5*86400
	obsLine, _ := json.Marshal(map[string]any{
		"kind":             "turn_done",
		"account_id":       88,
		"status":           200,
		"completed_status": "completed",
		"rate_limits": map[string]any{
			"primary_window_minutes":   300,
			"primary_used_percent":     45.0,
			"primary_reset_at":         testNow.Unix() + 3600,
			"secondary_window_minutes": 10080,
			"secondary_used_percent":   100.0,
			"secondary_reset_at":       reset7d,
			"credits_has_credits":      true,
			"credits_unlimited":        false,
			"credits_balance":          "19.90",
		},
	})
	p.sim.ObserveBridgeLine(obsLine)
	if err := p.acct.WaitAsync(ctx); err != nil {
		t.Fatalf("WaitAsync: %v", err)
	}
	if ic.consumeCalls.Load() != 1 {
		t.Fatalf("expected preemptive auto-reset /consume call from bridge rate_limits, got %d", ic.consumeCalls.Load())
	}

	// 4. Verify pooled SessionSlot was rotated (new session-id on new thread) while CookieJar cookie survived!
	req2 := &pluginv1.ExecuteRequest{
		Account: acc,
		Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponses, ClientProtocol: ProtocolChat, ApiKeyId: 9, SessionFingerprint: "sess-a"},
		Body:    []byte(`{"model":"gpt-6.3-astra","input":[{"role":"user","content":"new conversation after reset"}]}`),
	}
	up2, err := p.BuildUpstream(ctx, req2)
	if err != nil {
		t.Fatalf("BuildUpstream 2: %v", err)
	}
	if up2.GetHeaders()["session-id"] == firstSessionID {
		t.Fatalf("expected SessionSlot rotation after reset, session-id stayed %q", firstSessionID)
	}
	if !strings.Contains(up2.GetHeaders()[CookieHeader], "__oailb=keep-me") {
		t.Fatalf("expected CookieJar to remain intact across SessionSlot rotation, got cookie=%q", up2.GetHeaders()[CookieHeader])
	}

	// 5. Verify GET /automation/defaults and POST /automation/summary via gRPC router.
	defHTTP, err := h.HTTP.HandleHTTP(ctx, &pluginv1.HTTPRequest{
		Method:    http.MethodGet,
		Path:      AutomationDefaultsPath,
		RoutePath: AutomationDefaultsPath,
		Caller:    &pluginv1.Caller{UserId: 1},
	})
	if err != nil || defHTTP.GetStatus() != http.StatusOK {
		t.Fatalf("GET /automation/defaults = %d %s (%v)", defHTTP.GetStatus(), defHTTP.GetBody(), err)
	}

	sumHTTP, err := h.HTTP.HandleHTTP(ctx, &pluginv1.HTTPRequest{
		Method:    http.MethodPost,
		Path:      AutomationSummaryPath,
		RoutePath: AutomationSummaryPath,
		Caller:    &pluginv1.Caller{UserId: 1},
		Body:      []byte(`{"account_ids":[` + strconv.FormatInt(acc.GetId(), 10) + `],"include_history":true}`),
	})
	if err != nil || sumHTTP.GetStatus() != http.StatusOK {
		t.Fatalf("POST /automation/summary = %d %s (%v)", sumHTTP.GetStatus(), sumHTTP.GetBody(), err)
	}
	var sumEnv struct {
		Data AutomationSummaryResponse `json:"data"`
	}
	if err := json.Unmarshal(sumHTTP.GetBody(), &sumEnv); err != nil {
		t.Fatal(err)
	}
	s88 := sumEnv.Data.Accounts["88"]
	if !s88.Policy.EffectiveAutoReset || !s88.Policy.EffectiveAutoCredits ||
		s88.Credits == nil || s88.Credits.Balance != "19.90" ||
		s88.LastEvent == nil || s88.LastEvent.Kind != acctpkg.HistoryKindResetOK || len(s88.History) != 1 {
		t.Fatalf("unexpected automation summary for 88: %+v", s88)
	}
}

type rpcCountingKV struct {
	pluginsdk.KV
	getCalls     atomic.Int64
	getManyCalls atomic.Int64
	setCalls     atomic.Int64
	casCalls     atomic.Int64
	mu           sync.Mutex
	getKeys      []string
}

func (k *rpcCountingKV) reset() {
	k.getCalls.Store(0)
	k.getManyCalls.Store(0)
	k.setCalls.Store(0)
	k.casCalls.Store(0)
	k.mu.Lock()
	k.getKeys = nil
	k.mu.Unlock()
}

func (k *rpcCountingKV) total() int64 {
	return k.getCalls.Load() + k.getManyCalls.Load() + k.setCalls.Load() + k.casCalls.Load()
}

func (k *rpcCountingKV) Get(ctx context.Context, ns, key string) ([]byte, bool, error) {
	k.getCalls.Add(1)
	k.mu.Lock()
	k.getKeys = append(k.getKeys, ns+":"+key)
	k.mu.Unlock()
	return k.KV.Get(ctx, ns, key)
}

func (k *rpcCountingKV) GetMany(ctx context.Context, ns string, keys []string) ([]pluginsdk.KVValue, error) {
	k.getManyCalls.Add(1)
	return pluginsdk.KVGetMany(ctx, k.KV, ns, keys)
}

type rpcCountingHost struct {
	pluginsdk.Host
	kv     pluginsdk.KV
	client pluginv1.HostServiceClient
	acc    *pluginv1.Account
}

func (h *rpcCountingHost) KV() pluginsdk.KV                   { return h.kv }
func (h *rpcCountingHost) Client() pluginv1.HostServiceClient { return h.client }
func (h *rpcCountingHost) Account(_ context.Context, _ int64) (*pluginv1.Account, error) {
	return h.acc, nil
}

func (h *rpcCountingHost) ListAccounts(_ context.Context, _ pluginsdk.AccountQuery) ([]pluginsdk.AccountSummary, string, error) {
	return []pluginsdk.AccountSummary{{
		ID:      h.acc.GetId(),
		Type:    h.acc.GetType(),
		Status:  "active",
		Enabled: true,
	}}, "", nil
}

func (k *rpcCountingKV) Set(ctx context.Context, ns, key string, val []byte, ttl time.Duration) error {
	k.setCalls.Add(1)
	return k.KV.Set(ctx, ns, key, val, ttl)
}

func (k *rpcCountingKV) SetMany(ctx context.Context, ns string, items []pluginsdk.KVItem) error {
	k.setCalls.Add(1)
	return pluginsdk.KVSetMany(ctx, k.KV, ns, items)
}

func (k *rpcCountingKV) DeleteMany(ctx context.Context, ns string, keys []string) error {
	return pluginsdk.KVDeleteMany(ctx, k.KV, ns, keys)
}

func (k *rpcCountingKV) CompareAndSwap(ctx context.Context, ns, key string, req pluginsdk.KVCASRequest) (pluginsdk.KVCASResult, error) {
	k.casCalls.Add(1)
	return pluginsdk.KVCompareAndSwap(ctx, k.KV, ns, key, req)
}

func TestPluginOnBroadcastAutoResetAndWarmExecuteKVRPCBudget(t *testing.T) {
	t.Setenv("SUB2API_PLUGIN_BIN_DIR", "")
	t.Setenv("SUB2API_CODEX_CLI", "")

	p, err := New(testManifest)
	if err != nil {
		t.Fatal(err)
	}
	p.fixedNowUnixNano.Store(testNow.UnixNano())
	_ = pluginsdktest.Start(t, p, pluginsdktest.Options{Manifest: testManifest})
	t.Cleanup(func() { _ = p.Shutdown(context.Background()) })

	acc := &pluginv1.Account{
		Id:              91,
		Platform:        PlatformID,
		Type:            TypeOAuth,
		CredentialsJson: `{"access_token":"at-91","chatgpt_account_id":"acct-91","plan_type":"pro"}`,
		Properties:      &pluginv1.AccountProperties{Status: "active"},
	}
	ctx := context.Background()
	ckv := &rpcCountingKV{KV: p.host.KV()}
	ch := &rpcCountingHost{
		Host:   p.host,
		kv:     ckv,
		client: &autoIntegrationClient{HostServiceClient: p.host.Client()},
		acc:    acc,
	}
	p.host = ch
	if err := p.sim.Init(ctx, ch); err != nil {
		t.Fatal(err)
	}

	// 1. Prime CheckModelAvailability L1 -> repeat calls take 0 KV RPCs, and OnBroadcast invalidates immediately.
	cand := &pluginv1.ModelAvailabilityCandidate{
		AccountId:   91,
		AccountType: TypeOAuth,
		Model:       "gpt-6.3-astra",
		Quota: &pluginv1.AccountQuotaSnapshot{
			UpdatedAtUnix: testNow.Unix(),
			Windows: []*pluginv1.QuotaWindow{
				{Key: "5h", Utilization: 15, ResetsAtUnix: testNow.Unix() + 3600},
				{Key: "7d", Utilization: 20, ResetsAtUnix: testNow.Unix() + 5*86400},
			},
		},
	}
	if _, err := p.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
		NowUnix: testNow.Unix(), Candidates: []*pluginv1.ModelAvailabilityCandidate{cand},
	}); err != nil {
		t.Fatal(err)
	}
	ckv.reset()
	if _, err := p.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
		NowUnix: testNow.Unix(), Candidates: []*pluginv1.ModelAvailabilityCandidate{cand},
	}); err != nil {
		t.Fatal(err)
	}
	if ckv.total() != 0 {
		t.Fatalf("expected 0 KV RPCs on warm CheckModelAvailability, got total=%d", ckv.total())
	}

	// Simulate remote peer writing inflight to KV and delivering OnBroadcast(AutoResetBroadcastTopic).
	_ = p.host.KV().Set(ctx, acctpkg.KVAutoResetNamespace, "91", []byte(`{"cycle_reset_at":`+strconv.FormatInt(testNow.Unix()+5*86400, 10)+`,"state":"inflight","lease_until":`+strconv.FormatInt(testNow.Unix()+60, 10)+`}`), 0)
	if _, err := p.OnBroadcast(ctx, &pluginv1.OnBroadcastRequest{
		Topic:   acctpkg.AutoResetBroadcastTopic,
		Payload: []byte(`{"account_id":91}`),
	}); err != nil {
		t.Fatalf("OnBroadcast: %v", err)
	}
	availAfterBcast, err := p.CheckModelAvailability(ctx, &pluginv1.CheckModelAvailabilityRequest{
		NowUnix:    testNow.Unix(),
		Candidates: []*pluginv1.ModelAvailabilityCandidate{cand, {AccountId: 92, AccountType: TypeOAuth, Model: "gpt-6.3-astra"}},
	})
	if err != nil || availAfterBcast.GetResults()[0].GetState() != pluginv1.ModelAvailability_UNAVAILABLE {
		t.Fatalf("expected OnBroadcast invalidation to expose remote inflight immediately, got %+v (err=%v)", availAfterBcast, err)
	}

	// 2. Warm account + session BuildUpstream -> 0 redundant KV.Get calls (only 1 GetMany for AlwaysRevalidate cookies + 0..2 CAS)!
	execReq := &pluginv1.ExecuteRequest{
		Account: acc,
		Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponses, ClientProtocol: ProtocolChat, ApiKeyId: 12, SessionFingerprint: "bench-sess"},
		Body:    []byte(`{"model":"gpt-6.3-astra","prompt_cache_key":"bench-pck","input":[{"role":"user","content":"turn 1"}]}`),
	}
	if _, err := p.BuildUpstream(ctx, execReq); err != nil {
		t.Fatalf("cold BuildUpstream: %v", err)
	}
	p.sim.TriggerOwnerTick(ctx)

	ckv.reset()
	execReq2 := &pluginv1.ExecuteRequest{
		Account: acc,
		Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponses, ClientProtocol: ProtocolChat, ApiKeyId: 12, SessionFingerprint: "bench-sess"},
		Body:    []byte(`{"model":"gpt-6.3-astra","prompt_cache_key":"bench-pck","input":[{"role":"user","content":"turn 1"},{"role":"assistant","content":"hi"},{"role":"user","content":"turn 2"}]}`),
	}
	if _, err := p.BuildUpstream(ctx, execReq2); err != nil {
		t.Fatalf("warm BuildUpstream: %v", err)
	}
	if gotGet := ckv.getCalls.Load(); gotGet != 0 {
		t.Fatalf("expected 0 KV.Get calls during warm BuildUpstream, got %d keys=%v (getMany=%d cas=%d)", gotGet, ckv.getKeys, ckv.getManyCalls.Load(), ckv.casCalls.Load())
	}
	if gotTotal := ckv.total(); gotTotal > 3 {
		t.Fatalf("expected <= 3 total synchronous KV RPCs on warm BuildUpstream, got %d (get=%d getMany=%d cas=%d set=%d)",
			gotTotal, ckv.getCalls.Load(), ckv.getManyCalls.Load(), ckv.casCalls.Load(), ckv.setCalls.Load())
	}
}
