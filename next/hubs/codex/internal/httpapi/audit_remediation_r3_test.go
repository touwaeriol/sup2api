package httpapi_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/store"
)

func TestR3DataplaneStreamRequiredHeaderScrubCancelAndMidStreamSSEError(t *testing.T) {
	env := bootHubTestEnv(t)
	adminTok := loginTestAdmin(t, env)
	accID, ak := importTestAccount(t, env, adminTok, nil)

	// 1. [D3-06] Explicit "stream": false on POST /v1/responses -> 400 stream_required, 0 total_requests!
	st, _, raw := env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil, map[string]any{
		"model":  "gpt-5.4-codex",
		"input":  "non-stream direct call",
		"stream": false,
	})
	if st != http.StatusBadRequest || gjson.GetBytes(raw, "error.code").Str != "stream_required" || !strings.Contains(gjson.GetBytes(raw, "error.message").Str, " / ") {
		t.Fatalf("POST /v1/responses stream=false = %d %s, want 400 stream_required bilingual", st, raw)
	}
	view0, _ := env.st.GetAccountViewByID(context.Background(), accID)
	if view0.TotalRequests != 0 {
		t.Fatalf("TotalRequests after rejected stream=false = %d, want 0", view0.TotalRequests)
	}

	// 2. [Dim4A P1-2] Downstream Cookie, User-Agent, and Accept-Encoding must be stripped from inbound headers!
	st, _, _ = env.doJSON(t, http.MethodPost, "/v1/responses", ak, map[string]string{
		"Cookie":          "downstream_session=leak_me_not",
		"User-Agent":      "CustomDownstreamSDK/9.9",
		"Accept-Encoding": "br",
	}, map[string]any{
		"model": "gpt-5.4-codex",
		"input": "check header scrub",
	})
	if st != http.StatusOK {
		t.Fatalf("POST /v1/responses = %d, want 200", st)
	}
	upReq, ok := env.upstream.lastRequestForPath("/backend-api/codex/responses")
	if !ok {
		t.Fatal("missing upstream /responses request")
	}
	if strings.Contains(upReq.Headers.Get("Cookie"), "downstream_session") {
		t.Fatalf("downstream Cookie leaked to upstream: %q", upReq.Headers.Get("Cookie"))
	}
	if strings.Contains(upReq.Headers.Get("User-Agent"), "CustomDownstreamSDK") {
		t.Fatalf("downstream User-Agent leaked to upstream: %q", upReq.Headers.Get("User-Agent"))
	}

	// 3. [Dim5 P1-3] Client context cancellation mid-request MUST NOT write "context canceled" to last_error!
	inUpstream := make(chan struct{})
	upstreamDone := make(chan struct{})
	slowHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(upstreamDone)
		close(inUpstream)
		select {
		case <-r.Context().Done():
			return
		case <-time.After(5 * time.Second):
			w.WriteHeader(http.StatusGatewayTimeout)
		}
	})
	env.upstream.responsesOverride.Store(&slowHandler)

	reqCtx, cancelReq := context.WithCancel(context.Background())
	httpReq, _ := http.NewRequestWithContext(reqCtx, http.MethodPost, env.httpSrv.URL+"/v1/responses", strings.NewReader(`{"model":"gpt-5.4-codex","input":"cancel me"}`))
	httpReq.Header.Set("Authorization", "Bearer "+ak)
	httpReq.Header.Set("Content-Type", "application/json")
	doneCancel := make(chan struct{})
	go func() {
		defer close(doneCancel)
		resp, err := http.DefaultClient.Do(httpReq)
		if err == nil && resp != nil {
			_ = resp.Body.Close()
		}
	}()
	<-inUpstream
	cancelReq()
	<-doneCancel
	<-upstreamDone
	env.upstream.responsesOverride.Store(nil)
	time.Sleep(40 * time.Millisecond)

	viewAfterCancel, _ := env.st.GetAccountViewByID(context.Background(), accID)
	if strings.Contains(strings.ToLower(viewAfterCancel.LastError), "canceled") {
		t.Fatalf("client cancellation polluted account LastError: %q", viewAfterCancel.LastError)
	}

	// 4. [Dim5 P2-3] Mid-stream HTTP 200 SSE response.failed / event: error MUST NOT recover rate_limited -> active!
	if _, err := env.st.TransitionAccountStatus(context.Background(), accID, store.StatusRateLimited, "window full"); err != nil {
		t.Fatalf("set rate_limited: %v", err)
	}
	midStreamFail := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("event: response.created\ndata: {\"type\":\"response.created\"}\n\n"))
		_, _ = w.Write([]byte("event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\"}}\n\n"))
	})
	env.upstream.responsesOverride.Store(&midStreamFail)
	stFail, _, _ := env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil, map[string]any{
		"model": "gpt-5.4-codex",
		"input": "mid-stream fail",
	})
	env.upstream.responsesOverride.Store(nil)
	if stFail != http.StatusOK {
		t.Fatalf("expected 200 SSE header before mid-stream failure, got %d", stFail)
	}
	time.Sleep(50 * time.Millisecond)
	viewAfterMidFail, _ := env.st.GetAccountViewByID(context.Background(), accID)
	if viewAfterMidFail.Status != store.StatusRateLimited {
		t.Fatalf("mid-stream SSE response.failed falsely transitioned status to %q (want rate_limited)", viewAfterMidFail.Status)
	}
}

func TestR3ActiveWSRevocationWSInitFullSeedReauthAndValkeyPTTL(t *testing.T) {
	env := bootHubTestEnv(t)
	adminTok := loginTestAdmin(t, env)
	accID, ak := importTestAccount(t, env, adminTok, map[string]any{
		"originator": "codex_vscode",
		"user_agent": "codex_vscode/0.180.0 (Windows 11; x86_64)",
	})

	// Enable WebSocket
	st, _, raw := env.doJSON(t, http.MethodPut, "/api/v1/settings", adminTok, nil, map[string]any{
		"native_websocket_enabled": true,
		"ws_max_connections":       8,
	})
	if st != http.StatusOK {
		t.Fatalf("PUT settings: %d %s", st, raw)
	}

	// 1. [R5 Seam] Full wsInitSeedPayload with FirstUserSample + MetadataUserID
	hasInput := true
	genTrue := true
	seedBytes, _ := json.Marshal(map[string]any{
		"type":                "response.create",
		"model":               "gpt-6.3-astra",
		"service_tier":        "priority",
		"metadata_user_id":    "user_test_account_session_550e8400-e29b-41d4-a716-446655440000",
		"generate":            genTrue,
		"reasoning":           map[string]any{"effort": "high"},
		"has_turn_input":      hasInput,
		"instructions_sample": "Custom sub-task prompt. Search files carefully.",
		"first_user_sample":   "find all handlers",
	})
	wsInitB64 := base64.RawURLEncoding.EncodeToString(seedBytes)
	wsURL := "ws" + strings.TrimPrefix(env.httpSrv.URL, "http") + "/v1/responses"

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization":       []string{"Bearer " + ak},
			"X-Codex-Hub-WS-Init": []string{wsInitB64},
		},
	})
	if err != nil {
		t.Fatalf("WS Dial with rich wsInitSeedPayload failed: %v", err)
	}
	defer conn.CloseNow()

	// Verify 101 handshake runs external sub-task WS-Init as an isolated root user session without fake collab_spawn / parent-thread headers.
	_, wsHeaders := env.upstream.recordedWSFrames()
	if len(wsHeaders) == 0 {
		t.Fatalf("expected recorded WS handshake headers, got none")
	}
	lastWSHdr := wsHeaders[len(wsHeaders)-1]
	if lastWSHdr.Get("X-Openai-Subagent") != "" || lastWSHdr.Get("X-Codex-Parent-Thread-Id") != "" {
		t.Fatalf("external sub-task WS-Init must NOT forge X-Openai-Subagent or X-Codex-Parent-Thread-Id, got %+v", lastWSHdr)
	}
	if gotTS := gjson.Get(lastWSHdr.Get("X-Codex-Turn-Metadata"), "thread_source").Str; gotTS != "user" {
		t.Fatalf("expected external sub-task WS-Init thread_source=user, got %q (tm=%s)", gotTS, lastWSHdr.Get("X-Codex-Turn-Metadata"))
	}

	// 2. [BIZ-15] Rotating cxh_ak_... key MUST immediately close the active WebSocket connection!
	rotSt, _, rotRaw := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/accounts/%d/rotate-key", accID), adminTok, nil, nil)
	if rotSt != http.StatusOK {
		t.Fatalf("rotate-key: %d %s", rotSt, rotRaw)
	}
	newAK := gjson.GetBytes(rotRaw, "data.account_api_key").Str

	readCtx, readCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer readCancel()
	_, _, wsReadErr := conn.Read(readCtx)
	if wsReadErr == nil {
		t.Fatal("expected active WS connection to be closed immediately upon rotate-key")
	}
	if closeCode := websocket.CloseStatus(wsReadErr); closeCode != websocket.StatusPolicyViolation {
		t.Fatalf("expected WS close code 1008 (StatusPolicyViolation) on key rotation, got %d (err=%v)", closeCode, wsReadErr)
	}

	// 3. [BIZ-11 & BIZ-13] A rotated account_api_key is refused even next to remote_account_id; re-auth via OAuth PKCE with the active one
	//    and clear_client_identity=true on start -> resets originator & user_agent to "" and returns active newAK!
	env.upstream.setNextOAuthIdentity("remed@example.com", "org-remed-01", "pro", "at_remed_clear", "rt_remed_clear")
	reauth := map[string]any{"remote_account_id": accID, "account_api_key": ak, "clear_client_identity": true}
	if st, _, raw := env.doJSON(t, http.MethodPost, "/api/v1/oauth/codex/start", adminTok, nil, reauth); st != http.StatusNotFound || gjson.GetBytes(raw, "error.code").Str != "account_not_found" {
		t.Fatalf("oauth start with a revoked key + remote_account_id: %d %s", st, raw)
	}
	reauth["account_api_key"] = newAK
	stStart, _, startRaw := env.doJSON(t, http.MethodPost, "/api/v1/oauth/codex/start", adminTok, nil, reauth)
	if stStart != http.StatusOK {
		t.Fatalf("oauth start with active key + remote_account_id: %d %s", stStart, startRaw)
	}
	sessID := gjson.GetBytes(startRaw, "data.session_id").Str
	authURL, _ := url.Parse(gjson.GetBytes(startRaw, "data.authorize_url").Str)
	cbURL := "http://localhost:1455/auth/callback?code=code_clear_id&state=" + url.QueryEscape(authURL.Query().Get("state"))

	stExch, _, exchRaw := env.doJSON(t, http.MethodPost, "/api/v1/oauth/codex/exchange", adminTok, nil, map[string]any{
		"session_id":   sessID,
		"callback_url": cbURL,
	})
	if stExch != http.StatusOK {
		t.Fatalf("oauth exchange: %d %s", stExch, exchRaw)
	}
	if gjson.GetBytes(exchRaw, "data.account_api_key").Str != newAK {
		t.Fatalf("expected active rotated key %q, got %s", newAK, exchRaw)
	}
	if gjson.GetBytes(exchRaw, "data.account.originator").Str != "" || gjson.GetBytes(exchRaw, "data.account.user_agent").Str != "" {
		t.Fatalf("expected clear_client_identity to reset originator & user_agent to empty, got %s", exchRaw)
	}

	// 4. [Dim2 P2-1] Invalid proxy URL via PATCH returns sanitized bilingual error (no "store: invalid input:" prefix!)
	badPatchSt, _, badPatchRaw := env.doJSON(t, http.MethodPatch, fmt.Sprintf("/api/v1/accounts/%d", accID), adminTok, nil, map[string]any{
		"proxy_url": "ftp://bad-scheme:21",
	})
	if badPatchSt != http.StatusBadRequest {
		t.Fatalf("bad proxy PATCH status = %d, want 400", badPatchSt)
	}
	errMsg := gjson.GetBytes(badPatchRaw, "error.message").Str
	if strings.Contains(errMsg, "store:") || !strings.Contains(errMsg, " / ") {
		t.Fatalf("expected sanitized bilingual error without internal store prefix, got %q", errMsg)
	}

	// 5. [Dim4B P1-2] ValkeyEngineAdapter.LoadAll preserves Valkey PTTL in DurableKVEntry.ExpiresAt!
	vkAdapter := httpapi.NewValkeyEngineAdapter(env.vk)
	if err := vkAdapter.Set(context.Background(), "auto_reset", "999", []byte(`{"inflight":true}`), 3*time.Minute); err != nil {
		t.Fatalf("vkAdapter.Set: %v", err)
	}
	entries, err := vkAdapter.LoadAll(context.Background())
	if err != nil {
		t.Fatalf("vkAdapter.LoadAll: %v", err)
	}
	var foundTTL time.Time
	for _, e := range entries {
		if e.Namespace == "auto_reset" && e.Key == "999" && bytes.Contains(e.Value, []byte("inflight")) {
			foundTTL = e.ExpiresAt
		}
	}
	if foundTTL.IsZero() || time.Until(foundTTL) <= 2*time.Minute {
		t.Fatalf("expected preloaded DurableKVEntry.ExpiresAt ~3m in future, got %v", foundTTL)
	}

	// 6. [BIZ-15] Direct-client WS connection (without WS-Init) is also immediately closed when the account is deleted!
	directConn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer " + newAK}},
	})
	if err != nil {
		t.Fatalf("direct WS Dial failed: %v", err)
	}
	defer directConn.CloseNow()

	delSt, _, delRaw := env.doJSON(t, http.MethodDelete, fmt.Sprintf("/api/v1/accounts/%d", accID), adminTok, nil, nil)
	if delSt != http.StatusOK {
		t.Fatalf("DELETE account: %d %s", delSt, delRaw)
	}
	delReadCtx, delReadCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer delReadCancel()
	_, _, delErr := directConn.Read(delReadCtx)
	if websocket.CloseStatus(delErr) != websocket.StatusPolicyViolation {
		t.Fatalf("expected direct WS close code 1008 on account deletion, got %d (err=%v)", websocket.CloseStatus(delErr), delErr)
	}
}

func TestR3InternalErrorStructuredLogging(t *testing.T) {
	env := bootHubTestEnv(t)
	adminTok := loginTestAdmin(t, env)

	var logMu sync.Mutex
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&syncWriter{mu: &logMu, buf: &logBuf}, nil))

	srv, err := httpapi.NewServer(context.Background(), httpapi.Config{
		Store:            env.st,
		Valkey:           env.vk,
		Enforcer:         env.enf,
		Engine:           env.eng,
		SkipSettingsSync: true,
		Logger:           logger,
	})
	if err != nil {
		t.Fatalf("httpapi.NewServer: %v", err)
	}
	defer func() { _ = srv.Shutdown(context.Background()) }()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Close underlying store pool to trigger a real 500 internal database error on GET /api/v1/overview.
	_ = env.st.Close()

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/overview", nil)
	req.Header.Set("Authorization", "Bearer "+adminTok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /api/v1/overview: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", resp.StatusCode)
	}

	logMu.Lock()
	logged := logBuf.String()
	logMu.Unlock()
	if !strings.Contains(logged, `"msg":"codex-hub internal error"`) || !strings.Contains(logged, `"/api/v1/overview"`) {
		t.Fatalf("expected an internal error log entry with path=/api/v1/overview, got: %s", logged)
	}
}

type syncWriter struct {
	mu  *sync.Mutex
	buf *bytes.Buffer
}

func (w *syncWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func TestR3RateLimitShield429TransientRefresh503AndWSCapacity426(t *testing.T) {
	env := bootHubTestEnv(t)
	adminTok := loginTestAdmin(t, env)
	accID, ak := importTestAccount(t, env, adminTok, nil)
	ctx := context.Background()

	// 1. [BIZ-01] 429 with full 7d window + auto_reset_mode="on" claims inflight reset, sets X-Codex-Hub-Rate-Limit-Shield, and keeps status=active!
	nowUnix := env.upstream.now.Unix()
	stMode, _, rawMode := env.doJSON(t, http.MethodPatch, fmt.Sprintf("/api/v1/accounts/%d", accID), adminTok, nil, map[string]any{
		"auto_reset_mode": "on",
	})
	if stMode != http.StatusOK {
		t.Fatalf("PATCH auto_reset_mode=on: %d %s", stMode, rawMode)
	}
	reset7d := nowUnix + 5*86400
	rl429 := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("x-codex-secondary-used-percent", "100")
		w.Header().Set("x-codex-secondary-window-minutes", "10080")
		w.Header().Set("x-codex-secondary-reset-at", fmt.Sprintf("%d", reset7d))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(fmt.Sprintf(`{"error":{"code":"usage_limit_reached","resets_at":%d}}`, reset7d)))
	})
	env.upstream.responsesOverride.Store(&rl429)
	st429, hdr429, _ := env.doJSON(t, http.MethodPost, "/v1/responses", ak, nil, map[string]any{
		"model": "gpt-5.4-codex",
		"input": "shielded 429",
	})
	env.upstream.responsesOverride.Store(nil)
	if st429 != http.StatusTooManyRequests {
		t.Fatalf("POST /v1/responses status = %d, want 429", st429)
	}
	if got := hdr429.Get(engine.HeaderRateLimitShield); got != engine.RateLimitShieldAutoReset {
		t.Fatalf("%s = %q, want %q", engine.HeaderRateLimitShield, got, engine.RateLimitShieldAutoReset)
	}
	viewAfterShield, _ := env.st.GetAccountViewByID(ctx, accID)
	if viewAfterShield.Status != store.StatusActive {
		t.Fatalf("shielded 429 degraded account status to %q (want active)", viewAfterShield.Status)
	}

	// 2. [BIZ-07] Transient OAuth refresh 5xx returns 503 upstream_refresh_transient and NEVER sets auth_expired!
	expTok := makeSyntheticJWT("exp@example.com", "org-exp-01", "pro", "2027-06-01T00:00:00Z", "n2", nowUnix-7200, nowUnix-3600)
	expAccID, expAK := importTestAccount(t, env, adminTok, map[string]any{
		"name":         "expired-transient-acc",
		"access_token": expTok,
		"id_token":     expTok,
	})
	oauth502 := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"error":"bad_gateway"}`))
	})
	env.upstream.rejectTokenOnce.Store(expTok)
	env.upstream.oauthOverride.Store(&oauth502)
	stTrans, _, rawTrans := env.doJSON(t, http.MethodPost, "/v1/responses", expAK, nil, map[string]any{
		"model": "gpt-5.4-codex",
		"input": "trigger transient refresh failure",
	})
	env.upstream.oauthOverride.Store(nil)
	if stTrans != http.StatusServiceUnavailable || gjson.GetBytes(rawTrans, "error.code").Str != "upstream_refresh_transient" {
		t.Fatalf("transient refresh failure = %d %s, want 503 upstream_refresh_transient", stTrans, rawTrans)
	}
	expView, _ := env.st.GetAccountViewByID(ctx, expAccID)
	if expView.Status != store.StatusActive {
		t.Fatalf("transient refresh failure falsely transitioned status to %q (want active)", expView.Status)
	}

	// 3. [BIZ-05] Local WS capacity exhaustion returns 426 local_ws_capacity (not generic 503 transport error)!
	stSet, _, rawSet := env.doJSON(t, http.MethodPut, "/api/v1/settings", adminTok, nil, map[string]any{
		"native_websocket_enabled": true,
		"ws_max_connections":       1,
	})
	if stSet != http.StatusOK {
		t.Fatalf("PUT settings: %d %s", stSet, rawSet)
	}
	wsURL := "ws" + strings.TrimPrefix(env.httpSrv.URL, "http") + "/v1/responses"
	wsInit := base64.RawURLEncoding.EncodeToString([]byte(`{"model":"gpt-5.4-codex"}`))
	wsHeaders := http.Header{
		"Authorization":       []string{"Bearer " + ak},
		"X-Codex-Hub-WS-Init": []string{wsInit},
	}
	dialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	c1, _, err := websocket.Dial(dialCtx, wsURL, &websocket.DialOptions{
		HTTPHeader: wsHeaders,
	})
	if err != nil {
		t.Fatalf("first WS dial failed: %v", err)
	}
	defer c1.CloseNow()

	c2, resp2, err2 := websocket.Dial(dialCtx, wsURL, &websocket.DialOptions{
		HTTPHeader: wsHeaders,
	})
	if err2 == nil {
		c2.CloseNow()
		t.Fatal("expected second WS dial to fail at ws_max_connections=1")
	}
	if resp2 == nil || resp2.StatusCode != http.StatusUpgradeRequired {
		code := 0
		if resp2 != nil {
			code = resp2.StatusCode
		}
		t.Fatalf("second WS dial status = %d, want 426", code)
	}
	body2, _ := io.ReadAll(resp2.Body)
	if gjson.GetBytes(body2, "error.code").Str != "local_ws_capacity" || !strings.Contains(gjson.GetBytes(body2, "error.message").Str, " / ") {
		t.Fatalf("expected 426 local_ws_capacity bilingual error, got: %s", body2)
	}
}

func TestWSInitSeedAndFirstFrameDeriveIdenticalThreadIDEndToEnd(t *testing.T) {
	env := bootHubTestEnv(t)
	adminTok := loginTestAdmin(t, env)
	_, ak := importTestAccount(t, env, adminTok, nil)

	st, _, raw := env.doJSON(t, http.MethodPut, "/api/v1/settings", adminTok, nil, map[string]any{
		"native_websocket_enabled": true,
		"ws_max_connections":       8,
	})
	if st != http.StatusOK {
		t.Fatalf("PUT settings: %d %s", st, raw)
	}
	wsURL := "ws" + strings.TrimPrefix(env.httpSrv.URL, "http") + "/v1/responses"
	const sessUUID = "550e8400-e29b-41d4-a716-446655440000"

	cases := []struct {
		name      string
		hdrs      map[string]string
		seedJSON  string
		frameJSON string
		httpBody  map[string]any
	}{
		{
			name: "claude_code_main_session_header",
			hdrs: map[string]string{"x-claude-code-session-id": sessUUID},
			seedJSON: `{
				"type": "response.create",
				"model": "gpt-5.4-codex",
				"has_turn_input": true,
				"has_tools": true,
				"instructions_sample": "You are Claude Code, Anthropic's official CLI for Claude.",
				"leading_anchor_items": [{"role": "developer", "text": "Follow AGENTS.md strictly."}],
				"user_turn_texts": ["implement general session anchor"]
			}`,
			frameJSON: `{
				"type": "response.create",
				"model": "gpt-5.4-codex",
				"instructions": "x-anthropic-billing-header: cc_version=2.1.76; cch=abc;\n\nYou are Claude Code, Anthropic's official CLI for Claude.",
				"tools": [{"type": "function", "name": "Bash", "parameters": {"type": "object"}}],
				"input": [
					{"role": "developer", "content": "Follow AGENTS.md strictly."},
					{"role": "user", "content": "<system-reminder>today is 2026-12-30</system-reminder>\nimplement general session anchor"}
				]
			}`,
			httpBody: map[string]any{
				"model":        "gpt-5.4-codex",
				"instructions": "x-anthropic-billing-header: cc_version=2.1.76; cch=abc;\n\nYou are Claude Code, Anthropic's official CLI for Claude.",
				"tools":        []map[string]any{{"type": "function", "name": "Bash", "parameters": map[string]any{"type": "object"}}},
				"input": []map[string]any{
					{"role": "developer", "content": "Follow AGENTS.md strictly."},
					{"role": "user", "content": "<system-reminder>today is 2026-12-31</system-reminder>\nimplement general session anchor"},
					{"role": "assistant", "content": []map[string]any{{"type": "output_text", "text": "done"}}},
					{"role": "user", "content": "turn 2 follow-up"},
				},
			},
		},
		{
			name: "concurrent_custom_subtask_sharing_session_header",
			hdrs: map[string]string{"x-claude-code-session-id": sessUUID},
			seedJSON: `{
				"type": "response.create",
				"model": "gpt-5.4-codex",
				"has_turn_input": true,
				"instructions_sample": "自研子代理：专注扫描 SQL 索引。",
				"first_user_sample": "check idx_accounts_status"
			}`,
			frameJSON: `{
				"type": "response.create",
				"model": "gpt-5.4-codex",
				"instructions": "自研子代理：专注扫描 SQL 索引。",
				"input": [{"role": "user", "content": "check idx_accounts_status"}]
			}`,
			httpBody: map[string]any{
				"model":        "gpt-5.4-codex",
				"instructions": "自研子代理：专注扫描 SQL 索引。",
				"input": []map[string]any{
					{"role": "user", "content": "check idx_accounts_status"},
					{"role": "assistant", "content": []map[string]any{{"type": "output_text", "text": "checked"}}},
					{"role": "user", "content": "now check idx_users"},
				},
			},
		},
		{
			name: "external_conversation_id_multi_turn",
			seedJSON: `{
				"type": "response.create",
				"model": "gpt-5.4-codex",
				"conversation_id": "cursor-conv-88",
				"has_turn_input": true,
				"instructions_sample": "You are Cline.",
				"user_turn_texts": ["step 1 refactor", "step 2 add tests"]
			}`,
			frameJSON: `{
				"type": "response.create",
				"model": "gpt-5.4-codex",
				"conversation_id": "cursor-conv-88",
				"instructions": "You are Cline.",
				"input": [
					{"role": "user", "content": "step 1 refactor"},
					{"role": "assistant", "content": [{"type": "output_text", "text": "refactored"}]},
					{"role": "user", "content": "step 2 add tests"}
				]
			}`,
			httpBody: map[string]any{
				"model":           "gpt-5.4-codex",
				"conversation_id": "cursor-conv-88",
				"instructions":    "You are Cline.",
				"input": []map[string]any{
					{"role": "user", "content": "step 1 refactor"},
					{"role": "assistant", "content": []map[string]any{{"type": "output_text", "text": "refactored"}}},
					{"role": "user", "content": "step 2 add tests"},
				},
			},
		},
		{
			name: "non_uuidv7_prompt_cache_key",
			seedJSON: `{
				"type": "response.create",
				"model": "gpt-5.4-codex",
				"prompt_cache_key": "sticky-pck-alpha",
				"has_turn_input": true,
				"instructions_sample": "Review code.",
				"first_user_sample": "check pending_reaper.go"
			}`,
			frameJSON: `{
				"type": "response.create",
				"model": "gpt-5.4-codex",
				"prompt_cache_key": "sticky-pck-alpha",
				"instructions": "Review code.",
				"input": "check pending_reaper.go"
			}`,
			httpBody: map[string]any{
				"model":            "gpt-5.4-codex",
				"prompt_cache_key": "sticky-pck-alpha",
				"instructions":     "Review code.",
				"input":            "check pending_reaper.go",
			},
		},
	}

	seenThreads := make(map[string]string, len(cases))
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()

			dialHdr := http.Header{
				"Authorization":       []string{"Bearer " + ak},
				"X-Codex-Hub-WS-Init": []string{base64.RawURLEncoding.EncodeToString([]byte(tc.seedJSON))},
			}
			for k, v := range tc.hdrs {
				dialHdr.Set(k, v)
			}
			conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: dialHdr})
			if err != nil {
				t.Fatalf("WS Dial failed: %v", err)
			}
			if err := conn.Write(ctx, websocket.MessageText, []byte(tc.frameJSON)); err != nil {
				conn.CloseNow()
				t.Fatalf("WS Write failed: %v", err)
			}
			for {
				_, msg, rErr := conn.Read(ctx)
				if rErr != nil {
					conn.CloseNow()
					t.Fatalf("WS Read failed: %v", rErr)
				}
				if gjson.GetBytes(msg, "type").Str == "response.completed" {
					break
				}
			}
			_ = conn.Close(websocket.StatusNormalClosure, "done")

			wsFrames, wsHdrs := env.upstream.recordedWSFrames()
			hs := wsHdrs[len(wsHdrs)-1]
			wsFrame := gjson.ParseBytes(wsFrames[len(wsFrames)-1])
			wsThr := hs.Get("Thread-Id")
			if wsThr == "" || wsFrame.Get("client_metadata.thread_id").Str != wsThr || wsFrame.Get("client_metadata.session_id").Str != wsThr {
				t.Fatalf("WS handshake Thread-Id %q mismatched first frame (meta=%s)",
					wsThr, wsFrame.Get("client_metadata").Raw)
			}
			if hs.Get("X-Openai-Subagent") != "" || hs.Get("X-Codex-Parent-Thread-Id") != "" ||
				gjson.Get(hs.Get("X-Codex-Turn-Metadata"), "thread_source").Str != "user" {
				t.Fatalf("expected root user session with zero fake subagent headers, got %+v", hs)
			}
			if prev, dup := seenThreads[wsThr]; dup {
				t.Fatalf("thread-id %s collided with %s", wsThr, prev)
			}
			seenThreads[wsThr] = tc.name

			// Independent HTTP POST /v1/responses without X-Codex-Hub-WS-Init must derive the exact same Thread-Id!
			stHTTP, _, rawHTTP := env.doJSON(t, http.MethodPost, "/v1/responses", ak, tc.hdrs, tc.httpBody)
			if stHTTP != http.StatusOK {
				t.Fatalf("HTTP POST /v1/responses = %d %s", stHTTP, rawHTTP)
			}
			upReq, ok := env.upstream.lastRequestForPath("/backend-api/codex/responses")
			if !ok || upReq.Headers.Get("Thread-Id") != wsThr {
				t.Fatalf("independent HTTP POST Thread-Id = %q, want identical %q derived by X-Codex-Hub-WS-Init",
					upReq.Headers.Get("Thread-Id"), wsThr)
			}
			if strings.Contains(string(upReq.Body), "x-anthropic-billing-header:") {
				t.Fatalf("expected x-anthropic-billing-header stripped from outbound body: %s", upReq.Body)
			}
		})
	}
}
