package account

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
)

const testTicket = "sealed-proxy-ticket"

type testHarnessPlugin struct {
	*pluginsdk.Router
	host pluginsdk.Host
	svc  *Service
}

func (p *testHarnessPlugin) Init(_ context.Context, h pluginsdk.Host) error {
	p.host = h
	return nil
}

func (p *testHarnessPlugin) AccountTypes() []string { return []string{TypeDevice, TypeOAuth} }

func (p *testHarnessPlugin) ValidateCredentials(_ context.Context, in *pluginv1.ValidateCredentialsRequest) (*pluginv1.ValidateCredentialsResponse, error) {
	return ValidateCredentials(in), nil
}

func (p *testHarnessPlugin) BuildTestRequest(context.Context, *pluginv1.BuildTestRequestRequest) (*pluginv1.BuildTestRequestResponse, error) {
	return &pluginv1.BuildTestRequestResponse{Method: "POST", Url: "https://chatgpt.com/backend-api/codex/responses"}, nil
}

func (p *testHarnessPlugin) CheckModelAvailability(ctx context.Context, in *pluginv1.CheckModelAvailabilityRequest) (*pluginv1.CheckModelAvailabilityResponse, error) {
	return p.svc.CheckModelAvailability(ctx, in)
}

func (p *testHarnessPlugin) ClassifyError(ctx context.Context, in *pluginv1.ClassifyErrorRequest) (*pluginv1.ClassifyErrorResponse, error) {
	qh, _ := QuotaHeadersFromManifest(testManifest)
	return p.svc.ClassifyError(ctx, in, qh)
}

func (p *testHarnessPlugin) Execute(context.Context, *pluginv1.ExecuteRequest) (*pluginv1.ExecuteResponse, error) {
	return nil, status.Error(codes.Unimplemented, "unused")
}

func (p *testHarnessPlugin) OnBroadcast(context.Context, *pluginv1.OnBroadcastRequest) (*pluginv1.OnBroadcastResponse, error) {
	return &pluginv1.OnBroadcastResponse{}, nil
}

func (p *testHarnessPlugin) OnEvents(context.Context, *pluginv1.OnEventsRequest) (*pluginv1.OnEventsResponse, error) {
	return &pluginv1.OnEventsResponse{}, nil
}

func (p *testHarnessPlugin) ValidateSettings(context.Context, *pluginv1.ValidateSettingsRequest) (*pluginv1.ValidateSettingsResponse, error) {
	return &pluginv1.ValidateSettingsResponse{}, nil
}

func (p *testHarnessPlugin) Configure(context.Context, *pluginv1.ConfigureRequest) error {
	return nil
}

func (p *testHarnessPlugin) BuildRefreshRequest(_ context.Context, in *pluginv1.BuildRefreshRequestRequest) (*pluginv1.BuildRefreshRequestResponse, error) {
	return BuildRefreshRequest(in, p.svc.ep.Auth, p.svc.settings())
}

func (p *testHarnessPlugin) ParseRefreshResponse(_ context.Context, in *pluginv1.ParseRefreshResponseRequest) (*pluginv1.RefreshResult, error) {
	out, err := ParseRefreshResponse(in, p.svc.now())
	return out.Result, err
}

func (p *testHarnessPlugin) BuildQuotaRequest(ctx context.Context, in *pluginv1.BuildQuotaRequestRequest) (*pluginv1.BuildQuotaRequestResponse, error) {
	return BuildQuotaRequest(ctx, in, p.svc.ep.ChatGPT, p.svc.settings(), p.svc.decorateAux)
}

func (p *testHarnessPlugin) ParseQuotaResponse(ctx context.Context, in *pluginv1.ParseQuotaResponseRequest) (*pluginv1.QuotaResult, error) {
	out, err := p.svc.ParseAndCacheQuotaResponse(ctx, in)
	return out.Result, err
}

type recordedFetch struct {
	URL     string
	Headers map[string]string
	Body    string
}

type accountTestHarness struct {
	*pluginsdktest.Harness
	svc     *Service
	mu      sync.Mutex
	now     time.Time
	fetches []recordedFetch
}

func (h *accountTestHarness) currentTime() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.now
}

func (h *accountTestHarness) advance(d time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.now = h.now.Add(d)
}

func (h *accountTestHarness) lastFetchHeaders(pathSuffix string) map[string]string {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := len(h.fetches) - 1; i >= 0; i-- {
		if strings.HasSuffix(h.fetches[i].URL, pathSuffix) {
			return h.fetches[i].Headers
		}
	}
	return nil
}

func startAccountHarness(t *testing.T, ep Endpoints, decorate AuxHeaderDecorator) *accountTestHarness {
	t.Helper()
	ah := &accountTestHarness{now: testNow}
	tp := &testHarnessPlugin{Router: pluginsdk.NewRouter()}
	zero := time.Duration(0)
	svc := NewService(ServiceConfig{
		Endpoints:        ep,
		Host:             func() pluginsdk.Host { return tp.host },
		Settings:         persona.DefaultSettings,
		Now:              ah.currentTime,
		DecorateAux:      decorate,
		UsageRetryDelays: []time.Duration{0, 0},
		AutoResetDelay:   &zero,
	})
	t.Cleanup(func() { svc.Shutdown(context.Background()) })
	tp.svc = svc
	ah.svc = svc
	tp.Handle(http.MethodPost, "/auth/device/start", svc.HandleDeviceStart)
	tp.Handle(http.MethodPost, "/auth/device/poll", svc.HandleDevicePoll)
	tp.Handle(http.MethodPost, "/auth/codex/start", svc.HandleCodexStart)
	tp.Handle(http.MethodPost, "/auth/codex/exchange", svc.HandleCodexExchange)
	tp.Handle(http.MethodPost, "/reset-credits/list", svc.HandleResetList)
	tp.Handle(http.MethodPost, "/reset-credits/consume", svc.HandleResetConsume)
	tp.Handle(http.MethodPost, "/reset-credits/summary", svc.HandleResetSummary)
	tp.Handle(http.MethodPost, "/subscription/summary", svc.HandleSubscriptionSummary)
	tp.Handle(http.MethodGet, AutomationDefaultsPath, svc.HandleAutomationDefaults)
	tp.Handle(http.MethodPost, AutomationSummaryPath, svc.HandleAutomationSummary)
	tp.Handle(http.MethodGet, DefaultAgentPath, svc.HandleDefaultAgent)

	ph := pluginsdktest.Start(t, tp, pluginsdktest.Options{
		Manifest: testManifest,
		SDK:      []pluginsdk.Option{pluginsdk.WithInfo("codex", "0.8.4")},
	})
	ph.Host.ExternalServices = []string{"auth.openai.com", "chatgpt.com", "127.0.0.1"}
	ph.Host.ExecuteHTTPFunc = func(ctx context.Context, in *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		hdrCopy := make(map[string]string, len(in.GetHeaders()))
		for k, v := range in.GetHeaders() {
			hdrCopy[k] = v
		}
		ah.mu.Lock()
		ah.fetches = append(ah.fetches, recordedFetch{
			URL:     in.GetUrl(),
			Headers: hdrCopy,
			Body:    string(in.GetBody()),
		})
		ah.mu.Unlock()

		req, err := http.NewRequestWithContext(ctx, in.GetMethod(), in.GetUrl(), bytes.NewReader(in.GetBody()))
		if err != nil {
			return nil, err
		}
		for k, v := range in.GetHeaders() {
			req.Header.Set(k, v)
		}
		client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := client.Do(req)
		if err != nil {
			return &pluginv1.ExecutionHTTPResponse{TransportError: "execution HTTP request failed"}, nil
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return &pluginv1.ExecutionHTTPResponse{Status: int32(resp.StatusCode), Body: body}, nil
	}
	ah.Harness = ph
	return ah
}

// TestF5AuthHeaderParityAndOAuthFlows verifies Device Code, PKCE Sign in with Codex
// (including .onboarding_entrypoint=life_sciences suffix), and [P2] F-5 raw auth headers
// (NO Originator, NO User-Agent, NO Accept: application/json on Device Code & PKCE Exchange).
func TestF5AuthHeaderParityAndOAuthFlows(t *testing.T) {
	var mu sync.Mutex
	pollStep := 0
	var lastTokenForm string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bodyBytes, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/accounts/deviceauth/usercode":
			_, _ = io.WriteString(w, `{"device_auth_id":"dev-1","user_code":"ABCD-1234","interval":"5"}`)
		case "/api/accounts/deviceauth/token":
			mu.Lock()
			pollStep++
			step := pollStep
			mu.Unlock()
			if step == 1 {
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, `{"error":"authorization_pending"}`)
				return
			}
			if step == 2 {
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = io.WriteString(w, `{"error":"slow_down"}`)
				return
			}
			_, _ = io.WriteString(w, `{"authorization_code":"dev_code_99","code_verifier":"dev_verifier_99"}`)
		case "/oauth/token":
			mu.Lock()
			lastTokenForm = string(bodyBytes)
			mu.Unlock()
			idt := makeIDToken("dev@example.com", "acct-dev", "plus", false)
			_, _ = io.WriteString(w, `{"access_token":"at-exchanged","refresh_token":"rt-exchanged","id_token":"`+idt+`","expires_in":3600}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	h := startAccountHarness(t, Endpoints{Auth: srv.URL, ChatGPT: srv.URL}, nil)

	// 0. Non-Linux user_agent on login routes is strictly rejected with 400 linux_only.
	rNonLinux := h.Do("POST", "/auth/device/start", nil, map[string]string{
		"proxy_ticket": testTicket,
		"user_agent":   "Codex Desktop/0.179.0 (Mac OS 15.3.0; arm64) Electron",
		"originator":   "Codex Desktop",
	})
	if rNonLinux.GetStatus() != 400 || !strings.Contains(string(rNonLinux.GetBody()), `"linux_only"`) {
		t.Fatalf("expected 400 linux_only for macOS user_agent, got %d %s", rNonLinux.GetStatus(), rNonLinux.GetBody())
	}

	// 1. Device Start + F-5 header check with explicit Linux user_agent.
	const explicitLinuxUA = "codex-tui/0.179.0 (Debian 13.0.0; x86_64) tmux-256color (codex-tui; 0.179.0)"
	startReq := map[string]string{
		"proxy_ticket": testTicket,
		"user_agent":   explicitLinuxUA,
		"originator":   "codex-tui",
	}
	rStart := h.Do("POST", "/auth/device/start", nil, startReq)
	if rStart.GetStatus() != 200 {
		t.Fatalf("device start failed: %d %s", rStart.GetStatus(), rStart.GetBody())
	}
	var ds DeviceStartResponse
	mustData(t, rStart.GetBody(), &ds)
	assertRawAuthHeaders(t, "device/usercode", h.lastFetchHeaders("/api/accounts/deviceauth/usercode"), "application/json")

	// 2. Device Poll pending -> slow_down (+5s) -> approved + exchanged.
	doPoll := func() DevicePollResponse {
		t.Helper()
		rp := h.Do("POST", "/auth/device/poll", nil, map[string]string{
			"proxy_ticket": ds.SessionID[:0] + testTicket,
			"session_id":   ds.SessionID,
			"user_agent":   explicitLinuxUA,
			"originator":   "codex-tui",
		})
		if rp.GetStatus() != 200 {
			t.Fatalf("device poll status=%d body=%s", rp.GetStatus(), rp.GetBody())
		}
		var out DevicePollResponse
		mustData(t, rp.GetBody(), &out)
		return out
	}

	p1 := doPoll()
	if p1.Status != "pending" || p1.Interval != 5 {
		t.Fatalf("poll 1 = %+v", p1)
	}
	assertRawAuthHeaders(t, "device/token", h.lastFetchHeaders("/api/accounts/deviceauth/token"), "application/json")

	h.advance(6 * time.Second)
	p2 := doPoll()
	if p2.Status != "pending" || p2.Interval != 10 {
		t.Fatalf("poll 2 slow_down = %+v, want interval=10", p2)
	}

	h.advance(11 * time.Second)
	p3 := doPoll()
	if p3.Status != "done" || p3.Credentials == nil || p3.Credentials.AccessToken != "at-exchanged" ||
		p3.Credentials.UserAgent != explicitLinuxUA || p3.Credentials.Originator != "codex-tui" || p3.Credentials.Email != "dev@example.com" {
		t.Fatalf("poll 3 done = %+v", p3)
	}
	assertRawAuthHeaders(t, "device/oauth-token", h.lastFetchHeaders("/oauth/token"), "application/x-www-form-urlencoded")

	// 3. PKCE Sign in with Codex without explicit user_agent -> deterministically populates Linux codex-tui UA from installation_id!
	rCS := h.Do("POST", "/auth/codex/start", nil, map[string]string{
		"proxy_ticket": testTicket,
	})
	if rCS.GetStatus() != 200 {
		t.Fatalf("codex start = %d %s", rCS.GetStatus(), rCS.GetBody())
	}
	var cs CodexStartResponse
	mustData(t, rCS.GetBody(), &cs)
	parsedAuthURL, err := url.Parse(cs.AuthorizeURL)
	if err != nil {
		t.Fatalf("parse authorize_url: %v", err)
	}
	if parsedAuthURL.Query().Get("originator") != "codex-tui" {
		t.Fatalf("authorize_url originator = %q, want codex-tui", parsedAuthURL.Query().Get("originator"))
	}
	stateWithLifeSciences := parsedAuthURL.Query().Get("state") + LifeSciencesOAuthStateSuffix
	cbURL := "http://127.0.0.1:1455/auth/callback?code=pkce_code_77&state=" + url.QueryEscape(stateWithLifeSciences)

	rEx := h.Do("POST", "/auth/codex/exchange", nil, map[string]string{
		"proxy_ticket": testTicket,
		"session_id":   cs.SessionID,
		"callback_url": cbURL,
	})
	if rEx.GetStatus() != 200 {
		t.Fatalf("codex exchange = %d %s", rEx.GetStatus(), rEx.GetBody())
	}
	var ex CodexExchangeResponse
	mustData(t, rEx.GetBody(), &ex)
	if ex.Credentials.AccessToken != "at-exchanged" || !codexprim.IsUUIDv4(ex.Credentials.InstallationID) {
		t.Fatalf("codex exchange creds = %+v", ex.Credentials)
	}
	wantAutoUA := persona.DeterministicLinuxUserAgent(ex.Credentials.InstallationID)
	if ex.Credentials.UserAgent != wantAutoUA || !codexprim.IsLinuxUserAgent(ex.Credentials.UserAgent) || ex.Credentials.Originator != "codex-tui" {
		t.Fatalf("expected deterministic Linux codex-tui persona on new OAuth login, got UA=%q Orig=%q wantUA=%q",
			ex.Credentials.UserAgent, ex.Credentials.Originator, wantAutoUA)
	}
	assertRawAuthHeaders(t, "pkce/oauth-token", h.lastFetchHeaders("/oauth/token"), "application/x-www-form-urlencoded")

	mu.Lock()
	formBody := lastTokenForm
	mu.Unlock()
	var gotKeys []string
	for part := range strings.SplitSeq(formBody, "&") {
		k, _, _ := strings.Cut(part, "=")
		gotKeys = append(gotKeys, k)
	}
	wantKeys := []string{"grant_type", "client_id", "code", "redirect_uri", "code_verifier"}
	if !slices.Equal(gotKeys, wantKeys) {
		t.Fatalf("PKCE token form key order = %v, want %v", gotKeys, wantKeys)
	}
}

func assertRawAuthHeaders(t *testing.T, label string, hdrs map[string]string, wantContentType string) {
	t.Helper()
	if hdrs == nil {
		t.Fatalf("%s: no fetch recorded", label)
	}
	if hdrs["Content-Type"] != wantContentType {
		t.Fatalf("%s: Content-Type = %q, want %q", label, hdrs["Content-Type"], wantContentType)
	}
	for k, v := range hdrs {
		lk := strings.ToLower(k)
		if lk == "originator" || lk == "user-agent" {
			t.Fatalf("[F-5] %s must NOT send %s (%q) on raw auth client, got headers=%v", label, k, v, hdrs)
		}
		if lk == "accept" && strings.Contains(strings.ToLower(v), "application/json") {
			t.Fatalf("[F-5] %s must NOT send Accept: application/json, got headers=%v", label, hdrs)
		}
	}
}

// TestF5RefreshHeadersAndDecoupledOutcome verifies [P2] F-5 on BuildRefreshRequest
// (sends Content-Type: application/json, Originator, User-Agent, WITHOUT Accept: application/json)
// and pure decoupled ParseRefreshResponse (RefreshOutcome + SyncInfo).
func TestF5RefreshHeadersAndDecoupledOutcome(t *testing.T) {
	credsJSON := `{"access_token":"at-old","refresh_token":"rt-old","plan_type":"plus","chatgpt_account_id":"acct-old"}`
	req, err := BuildRefreshRequest(&pluginv1.BuildRefreshRequestRequest{
		Account: testAccount(TypeOAuth, credsJSON),
		Reason:  pluginv1.BuildRefreshRequestRequest_REASON_UNAUTHORIZED,
	}, DefaultAuthBase, persona.DefaultSettings())
	if err != nil {
		t.Fatalf("BuildRefreshRequest: %v", err)
	}
	hdrs := req.GetHeaders()
	if hdrs["Content-Type"] != "application/json" ||
		hdrs["Originator"] != persona.DefaultOriginator ||
		hdrs["User-Agent"] != persona.DefaultUserAgent {
		t.Fatalf("unexpected refresh headers: %v", hdrs)
	}
	for k := range hdrs {
		if strings.EqualFold(k, "Accept") {
			t.Fatalf("[F-5] BuildRefreshRequest must NOT send explicit Accept header, got %v", hdrs)
		}
	}
	if !strings.Contains(req.GetBodyJson(), `"refresh_reason":"unauthorized_recovery"`) {
		t.Fatalf("unexpected refresh body: %s", req.GetBodyJson())
	}

	// Success outcome + SyncInfo + legacy installation_id backfill.
	newIDT := makeIDToken("new@example.com", "acct-new", "pro", false)
	outOK, err := ParseRefreshResponse(&pluginv1.ParseRefreshResponseRequest{
		Account: testAccount(TypeOAuth, credsJSON),
		Status:  200,
		Body:    []byte(`{"access_token":"at-new","refresh_token":"rt-new","id_token":"` + newIDT + `","expires_in":3600}`),
	}, testNow)
	if err != nil {
		t.Fatalf("ParseRefreshResponse success: %v", err)
	}
	if outOK.Sync.PermanentRejected || outOK.Sync.PreviousAccessToken != "at-old" ||
		outOK.Sync.NewAccessToken != "at-new" || outOK.Sync.NewPlanType != "pro" ||
		outOK.Sync.NewChatGPTAccountID != "acct-new" || outOK.Sync.InstallationID != codexprim.AccountInstallationID(7) {
		t.Fatalf("unexpected SyncInfo on refresh success: %+v", outOK.Sync)
	}
	if strings.Contains(outOK.Result.GetCredentialsPatchJson(), `"user_agent"`) {
		t.Fatalf("token refresh must never alter an existing empty-UA account's user_agent: %s", outOK.Result.GetCredentialsPatchJson())
	}

	// Permanent rejection outcome + SyncInfo + secret redaction.
	outRej, err := ParseRefreshResponse(&pluginv1.ParseRefreshResponseRequest{
		Account: testAccount(TypeDevice, credsJSON),
		Status:  400,
		Body:    []byte(`{"error":"invalid_grant","error_description":"revoked token rt-old"}`),
	}, testNow)
	if err != nil {
		t.Fatalf("ParseRefreshResponse rejected: %v", err)
	}
	if outRej.Result.GetErrorType() != pluginv1.RefreshResult_ERROR_TYPE_AUTH_REJECTED ||
		!outRej.Sync.PermanentRejected || outRej.Sync.RejectedToken != "rt-old" {
		t.Fatalf("unexpected SyncInfo on permanent rejection: res=%v sync=%+v", outRej.Result, outRej.Sync)
	}
	if strings.Contains(outRej.Result.GetErrorMessage(), "rt-old") {
		t.Fatalf("refresh error message leaked refresh_token: %s", outRej.Result.GetErrorMessage())
	}

	// Transient error does NOT mark PermanentRejected.
	outTrans, err := ParseRefreshResponse(&pluginv1.ParseRefreshResponseRequest{
		Account: testAccount(TypeDevice, credsJSON),
		Status:  503,
		Body:    []byte(`upstream unavailable`),
	}, testNow)
	if err != nil || outTrans.Result.GetErrorType() != pluginv1.RefreshResult_ERROR_TYPE_TRANSIENT || outTrans.Sync.PermanentRejected {
		t.Fatalf("unexpected transient outcome: res=%v sync=%+v err=%v", outTrans.Result, outTrans.Sync, err)
	}
}
