package httpapi_test

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/store"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
)

func TestNativeModelProbeWSAutoFallbackHTTPImagesErrorsAndTransitions(t *testing.T) {
	env := bootHubTestEnv(t)
	ctx := context.Background()
	adminTok := loginTestAdmin(t, env)
	accID, _ := importTestAccount(t, env, adminTok, map[string]any{
		"user_agent": "codex_cli_rs/0.180.0 (Mac OS 15.3.0; arm64) Apple_Terminal/455",
	})

	// 0. Invalid transport must return 400 invalid_transport.
	st, _, badTrBody := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/accounts/%d/test", accID), adminTok, nil, map[string]any{
		"transport": "grpc",
	})
	if st != http.StatusBadRequest || gjson.GetBytes(badTrBody, "error.code").Str != "invalid_transport" {
		t.Fatalf("invalid transport = %d %s, want 400 invalid_transport", st, badTrBody)
	}

	// 1. Native "auto" (when native_websocket=true) and explicit "ws" dial real WebSocket /backend-api/codex/responses
	//    with 0.180.0 client_metadata, <environment_context>, session_id from cli:pool, and return usage + output_text.
	var wsCalls atomic.Int32
	wsCustom := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wsCalls.Add(1)
		env.upstream.mu.Lock()
		env.upstream.wsHeaders = append(env.upstream.wsHeaders, r.Header.Clone())
		env.upstream.mu.Unlock()

		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
			CompressionMode:    websocket.CompressionDisabled,
			InsecureSkipVerify: true,
		})
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")

		_, frame, err := conn.Read(r.Context())
		if err != nil {
			return
		}
		env.upstream.mu.Lock()
		env.upstream.wsFrames = append(env.upstream.wsFrames, bytes.Clone(frame))
		env.upstream.mu.Unlock()

		rlFrame := fmt.Sprintf(
			`{"type":"codex.rate_limits","rate_limits":{"primary":{"used_percent":33.5,"window_minutes":300,"reset_at":%d}}}`,
			env.upstream.now.Add(2*time.Hour).Unix(),
		)
		_ = conn.Write(r.Context(), websocket.MessageText, []byte(rlFrame))
		_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"type":"response.output_text.delta","delta":"OK"}`))
		_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"type":"response.completed","response":{"id":"resp_ws_probe_1","model":"gpt-6.3-astra-2026-12","status":"completed","usage":{"input_tokens":145,"output_tokens":9,"output_tokens_details":{"reasoning_tokens":7}}}}`))
	})
	env.upstream.wsOverride.Store(&wsCustom)
	defer env.upstream.wsOverride.Store(nil)

	st, _, wsResBody := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/accounts/%d/test", accID), adminTok, nil, map[string]any{
		"transport": "auto",
	})
	if st != http.StatusOK {
		t.Fatalf("POST /test (auto->ws) status = %d body = %s", st, wsResBody)
	}
	wsData := gjson.GetBytes(wsResBody, "data")
	if !wsData.Get("ok").Bool() ||
		wsData.Get("status").Str != "ok" ||
		wsData.Get("status_code").Int() != http.StatusOK ||
		wsData.Get("transport").Str != "ws" ||
		wsData.Get("model").Str != engine.DefaultNativeTestModel ||
		wsData.Get("response_model").Str != "gpt-6.3-astra-2026-12" ||
		wsData.Get("output_text").Str != "OK" ||
		wsData.Get("input_tokens").Int() != 145 ||
		wsData.Get("output_tokens").Int() != 9 ||
		wsData.Get("reasoning_tokens").Int() != 7 ||
		wsData.Get("latency_ms").Int() <= 0 {
		t.Fatalf("unexpected WS native probe response: %s", wsResBody)
	}

	wsFrames, wsHdrs := env.upstream.recordedWSFrames()
	if len(wsFrames) != 1 || len(wsHdrs) != 1 {
		t.Fatalf("expected 1 WS handshake & frame, got frames=%d hdrs=%d", len(wsFrames), len(wsHdrs))
	}
	wsFrameDoc := gjson.ParseBytes(wsFrames[0])
	wsSessID := wsFrameDoc.Get("client_metadata.session_id").Str
	wsTurnMeta := wsFrameDoc.Get("client_metadata.x-codex-turn-metadata").Str
	wsEnvText := wsFrameDoc.Get("input.0.content.0.text").Str
	wsPromptText := wsFrameDoc.Get("input.1.content.0.text").Str
	if wsFrameDoc.Get("type").Str != "response.create" ||
		wsFrameDoc.Get("model").Str != engine.DefaultNativeTestModel ||
		wsSessID == "" ||
		gjson.Get(wsTurnMeta, "request_kind").Str != "turn" ||
		gjson.Get(wsTurnMeta, "session_id").Str != wsSessID ||
		!strings.Contains(wsHdrs[0].Get("User-Agent"), engine.OfficialVersion) ||
		!strings.Contains(wsEnvText, "<environment_context>") ||
		!strings.Contains(wsEnvText, "<shell>zsh</shell>") ||
		wsPromptText != engine.DefaultNativeTestPrompt {
		t.Fatalf("WS frame missing 0.180.0 native disguise fields: %s", wsFrames[0])
	}
	if hdrSess := wsHdrs[0].Get("Session-Id"); !strings.Contains(hdrSess, wsSessID) {
		t.Fatalf("WS handshake Session-Id %q did not match client_metadata.session_id %q", hdrSess, wsSessID)
	}
	poolKey := fmt.Sprintf("cli:pool:%d", accID)
	poolRaw, foundPool, err := env.eng.Host().KV().Get(ctx, "telemetry", poolKey)
	if err != nil || !foundPool || !bytes.Contains(poolRaw, []byte(wsSessID)) {
		t.Fatalf("expected WS session_id %q in %s, found=%v raw=%s err=%v", wsSessID, poolKey, foundPool, poolRaw, err)
	}

	// Confirm codex.rate_limits WS frame was observed via ObserveWSServerFrame!
	env.eng.FlushQuotaSnapshots(ctx)
	viewAfterWS, err := env.st.GetAccountViewByID(ctx, accID)
	if err != nil || viewAfterWS.Quota5hPercent == nil || *viewAfterWS.Quota5hPercent != 33.5 || viewAfterWS.TotalRequests < 1 {
		t.Fatalf("expected quota_5h=33.5 and total_requests>=1 after WS probe, got %+v err=%v", viewAfterWS, err)
	}

	// Explicit transport="ws" also dials WebSocket directly.
	st, _, expWSBody := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/accounts/%d/test", accID), adminTok, nil, map[string]any{
		"model":     "gpt-5.4-codex",
		"prompt":    "Respond with PONG.",
		"transport": "ws",
	})
	if st != http.StatusOK || !gjson.GetBytes(expWSBody, "data.ok").Bool() ||
		gjson.GetBytes(expWSBody, "data.transport").Str != "ws" || wsCalls.Load() != 2 {
		t.Fatalf("explicit WS probe failed: st=%d calls=%d body=%s", st, wsCalls.Load(), expWSBody)
	}

	// 2. Native "auto" automatically falls back to HTTP SSE when upstream WS returns 426,
	//    and explicit "http" directly uses HTTP SSE with x-codex-turn-metadata, <environment_context>, and cli:pool session-id!
	env.upstream.wsOverride.Store(nil)
	env.upstream.refuseWS426Once.Store(true)

	httpSSECustom := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, rErr := readUpstreamBody(r)
		if rErr != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		env.upstream.recordRequest(r, body)
		// Real ChatGPT /backend-api/codex/responses sends SSE under Content-Type: text/plain; charset=utf-8.
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"HTTP_OK\"}\n\n"))
		_, _ = w.Write([]byte("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_http_probe_1\",\"model\":\"gpt-5.4-codex-snap\",\"status\":\"completed\",\"usage\":{\"input_tokens\":88,\"output_tokens\":4,\"output_tokens_details\":{\"reasoning_tokens\":2}}}}\n\n"))
	})
	env.upstream.responsesOverride.Store(&httpSSECustom)
	defer env.upstream.responsesOverride.Store(nil)

	st, _, autoFallbackBody := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/accounts/%d/test", accID), adminTok, nil, map[string]any{
		"model":     "gpt-5.4-codex",
		"prompt":    "Check fallback.",
		"transport": "auto",
	})
	if st != http.StatusOK || !gjson.GetBytes(autoFallbackBody, "data.ok").Bool() ||
		gjson.GetBytes(autoFallbackBody, "data.transport").Str != "http" ||
		gjson.GetBytes(autoFallbackBody, "data.output_text").Str != "HTTP_OK" ||
		gjson.GetBytes(autoFallbackBody, "data.response_model").Str != "gpt-5.4-codex-snap" ||
		gjson.GetBytes(autoFallbackBody, "data.input_tokens").Int() != 88 ||
		gjson.GetBytes(autoFallbackBody, "data.output_tokens").Int() != 4 ||
		gjson.GetBytes(autoFallbackBody, "data.reasoning_tokens").Int() != 2 {
		t.Fatalf("auto 426->http fallback failed: st=%d body=%s", st, autoFallbackBody)
	}

	st, _, directHTTPBody := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/accounts/%d/test", accID), adminTok, nil, map[string]any{
		"model":     "gpt-5.4-codex",
		"prompt":    "Direct HTTP turn.",
		"transport": "http",
	})
	if st != http.StatusOK || !gjson.GetBytes(directHTTPBody, "data.ok").Bool() ||
		gjson.GetBytes(directHTTPBody, "data.transport").Str != "http" {
		t.Fatalf("direct http probe failed: st=%d body=%s", st, directHTTPBody)
	}
	httpReq, ok := env.upstream.lastRequestForPath("/backend-api/codex/responses")
	if !ok {
		t.Fatal("missing recorded HTTP /backend-api/codex/responses request")
	}
	httpSessHdr := strings.TrimSpace(httpReq.Headers.Get("Session-Id"))
	_, bareHTTPSess := splitSessionHeaderForTest(httpSessHdr)
	poolRawHTTP, _, _ := env.eng.Host().KV().Get(ctx, "telemetry", poolKey)
	httpBodyDoc := gjson.ParseBytes(httpReq.Body)
	if gjson.Get(httpReq.Headers.Get("X-Codex-Turn-Metadata"), "request_kind").Str != "turn" ||
		!strings.Contains(httpReq.Headers.Get("User-Agent"), engine.OfficialVersion) ||
		bareHTTPSess == "" || !bytes.Contains(poolRawHTTP, []byte(bareHTTPSess)) ||
		!strings.Contains(httpBodyDoc.Get("input.0.content.0.text").Str, "<environment_context>") ||
		httpBodyDoc.Get("input.1.content.0.text").Str != "Direct HTTP turn." {
		t.Fatalf("HTTP SSE probe missing x-codex-turn-metadata, cli:pool session-id (%q), or <environment_context>: hdr=%v body=%s",
			httpSessHdr, httpReq.Headers, httpReq.Body)
	}

	// 3. "gpt-image-2" routes natively to /backend-api/codex/images/generations (transport: "images_http"),
	//    and automatically substitutes DefaultNativeImageTestPrompt when the Web UI sends DefaultNativeTestPrompt!
	st, _, imgResBody := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/accounts/%d/test", accID), adminTok, nil, map[string]any{
		"model":  "gpt-image-2",
		"prompt": engine.DefaultNativeTestPrompt,
	})
	if st != http.StatusOK || !gjson.GetBytes(imgResBody, "data.ok").Bool() ||
		gjson.GetBytes(imgResBody, "data.transport").Str != "images_http" ||
		gjson.GetBytes(imgResBody, "data.model").Str != "gpt-image-2" ||
		gjson.GetBytes(imgResBody, "data.output_text").Str != "[image generated]" {
		t.Fatalf("gpt-image-2 native probe failed: st=%d body=%s", st, imgResBody)
	}
	imgReq, ok := env.upstream.lastRequestForPath("/backend-api/codex/images/generations")
	if !ok || gjson.GetBytes(imgReq.Body, "model").Str != "gpt-image-2" ||
		gjson.GetBytes(imgReq.Body, "prompt").Str != engine.DefaultNativeImageTestPrompt ||
		gjson.Get(imgReq.Headers.Get("X-Codex-Turn-Metadata"), "codex_version").Str != engine.OfficialVersion {
		t.Fatalf("unexpected /backend-api/codex/images/generations request: ok=%v hdr=%v body=%s", ok, imgReq.Headers, imgReq.Body)
	}

	// 4. Upstream model unsupported (400 model_not_found), terminal 429 -> rate_limited -> recovery -> active,
	//    and 401 upstream_auth_rejected -> auth_expired!
	err400Handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"type":"invalid_request_error","code":"model_not_found","message":"The model gpt-99-nonexistent is not supported for this account"}}`))
	})
	env.upstream.responsesOverride.Store(&err400Handler)

	st, _, modErrBody := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/accounts/%d/test", accID), adminTok, nil, map[string]any{
		"model":     "gpt-99-nonexistent",
		"transport": "http",
	})
	if st != http.StatusOK ||
		gjson.GetBytes(modErrBody, "data.ok").Bool() ||
		gjson.GetBytes(modErrBody, "data.status").Str != "error" ||
		gjson.GetBytes(modErrBody, "data.status_code").Int() != http.StatusBadRequest ||
		gjson.GetBytes(modErrBody, "data.error_code").Str != "model_not_found" ||
		!strings.Contains(gjson.GetBytes(modErrBody, "data.message").Str, "gpt-99-nonexistent") {
		t.Fatalf("400 model_not_found probe mismatch: st=%d body=%s", st, modErrBody)
	}

	// Terminal 429 quota exhaustion transitions account to rate_limited; subsequent 200 OK transitions back to active!
	err429Handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Codex-Primary-Window-Minutes", "300")
		w.Header().Set("X-Codex-Primary-Used-Percent", "100")
		w.Header().Set("X-Codex-Primary-Reset-At", strconv.FormatInt(env.upstream.now.Add(2*time.Hour).Unix(), 10))
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"type":"usage_limit_reached","code":"usage_limit_reached","message":"You have hit your Codex usage limit"}}`))
	})
	env.upstream.responsesOverride.Store(&err429Handler)

	st, _, rlBody := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/accounts/%d/test", accID), adminTok, nil, map[string]any{
		"transport": "http",
	})
	if st != http.StatusOK || gjson.GetBytes(rlBody, "data.ok").Bool() ||
		gjson.GetBytes(rlBody, "data.status_code").Int() != http.StatusTooManyRequests ||
		gjson.GetBytes(rlBody, "data.error_code").Str != "usage_limit_reached" {
		t.Fatalf("429 probe mismatch: st=%d body=%s", st, rlBody)
	}
	view429, err := env.st.GetAccountViewByID(ctx, accID)
	if err != nil || view429.Status != store.StatusRateLimited || view429.LastError == "" {
		t.Fatalf("expected account status=%q and non-empty last_error after terminal 429, got %+v err=%v", store.StatusRateLimited, view429, err)
	}

	env.upstream.responsesOverride.Store(&httpSSECustom)
	st, _, recoverBody := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/accounts/%d/test", accID), adminTok, nil, map[string]any{
		"transport": "http",
	})
	if st != http.StatusOK || !gjson.GetBytes(recoverBody, "data.ok").Bool() {
		t.Fatalf("recovery probe failed: st=%d body=%s", st, recoverBody)
	}
	viewRecovered, err := env.st.GetAccountViewByID(ctx, accID)
	if err != nil || viewRecovered.Status != store.StatusActive {
		t.Fatalf("expected account status to recover to active, got %+v err=%v", viewRecovered, err)
	}

	// Permanent OAuth refresh rejection (IsAuthRejected) returns structured 401 upstream_auth_rejected (HTTP 200) and transitions to auth_expired!
	deadJWT := makeSyntheticJWT("dead@example.com", "org-dead-01", "plus", "2027-06-01T00:00:00Z", "ndead", env.upstream.now.Add(-5*time.Hour).Unix(), env.upstream.now.Add(-2*time.Hour).Unix())
	deadAccID, _ := importTestAccount(t, env, adminTok, map[string]any{
		"name":          "dead-auth-acc",
		"access_token":  deadJWT,
		"id_token":      deadJWT,
		"refresh_token": "rt_revoked_secret_999",
	})
	oauthReject := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"code":"refresh_token_reused","message":"refresh token rt_revoked_secret_999 is permanently revoked"}}`))
	})
	env.upstream.oauthOverride.Store(&oauthReject)
	defer env.upstream.oauthOverride.Store(nil)

	st, _, authErrBody := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/accounts/%d/test", deadAccID), adminTok, nil, map[string]any{
		"transport": "ws",
	})
	if st != http.StatusOK ||
		gjson.GetBytes(authErrBody, "data.ok").Bool() ||
		gjson.GetBytes(authErrBody, "data.status").Str != "error" ||
		gjson.GetBytes(authErrBody, "data.status_code").Int() != http.StatusUnauthorized ||
		gjson.GetBytes(authErrBody, "data.transport").Str != "ws" ||
		gjson.GetBytes(authErrBody, "data.error_code").Str != "upstream_auth_rejected" ||
		bytes.Contains(authErrBody, []byte("rt_revoked_secret_999")) {
		t.Fatalf("401 upstream_auth_rejected structured probe mismatch or secret leak: st=%d body=%s", st, authErrBody)
	}
	viewDead, err := env.st.GetAccountViewByID(ctx, deadAccID)
	if err != nil || viewDead.Status != store.StatusAuthExpired {
		t.Fatalf("expected dead account status=%q, got %+v err=%v", store.StatusAuthExpired, viewDead, err)
	}
}

func splitSessionHeaderForTest(hdr string) (prefix, bare string) {
	if idx := strings.IndexByte(hdr, ':'); idx > 0 {
		return hdr[:idx], hdr[idx+1:]
	}
	return "", hdr
}

func TestProbeAndTestAccountNeverEvictUserSessionSlots(t *testing.T) {
	env := bootHubTestEnv(t)
	ctx := context.Background()
	adminTok := loginTestAdmin(t, env)
	accID, accKey := importTestAccount(t, env, adminTok, nil)

	sseHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := readUpstreamBody(r)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		env.upstream.recordRequest(r, body)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_slot_1\",\"model\":\"gpt-6.3-astra\",\"status\":\"completed\",\"usage\":{\"input_tokens\":10,\"output_tokens\":2}}}\n\n"))
	})
	env.upstream.responsesOverride.Store(&sseHandler)
	defer env.upstream.responsesOverride.Store(nil)

	// Fill all 4 SessionSlots with distinct real user conversations.
	userThreadIDs := make([]string, 4)
	for i := range 4 {
		pck := fmt.Sprintf("user-session-anchor-%d", i)
		st, _, raw := env.doJSON(t, http.MethodPost, "/v1/responses", accKey, nil, map[string]any{
			"model":            "gpt-6.3-astra",
			"stream":           true,
			"prompt_cache_key": pck,
			"input":            fmt.Sprintf("user turn %d", i),
		})
		if st != http.StatusOK {
			t.Fatalf("seed user slot %d failed: %d %s", i, st, raw)
		}
		req, ok := env.upstream.lastRequestForPath("/backend-api/codex/responses")
		if !ok {
			t.Fatalf("missing recorded request for user slot %d", i)
		}
		userThreadIDs[i] = req.Headers.Get("Thread-Id")
	}

	// 1. Signed gateway probe identified by X-Request-Id: probe-* (claims.IsProbe=false, claims.UserID=0, claims.APIKeyID=0)
	//    must be detected BEFORE p.APIKeyID overwrites meta.APIKeyID (MF-01), inject Linux <environment_context>,
	//    not increment TotalRequests, and never evict any of the 4 user SessionSlots!
	_, admKey, err := env.st.CreateAdminAPIKey(ctx, "probe-gw-sig", "")
	if err != nil {
		t.Fatal(err)
	}
	sigV2 := hubhttp.ComputeGatewaySigV2(identity.CodexIdentity.GatewaySigV2Tag, admKey, accKey, false, 0, 0)
	viewBefore, err := env.st.GetAccountViewByID(ctx, accID)
	if err != nil {
		t.Fatal(err)
	}
	st, _, probeRaw := env.doJSON(t, http.MethodPost, "/v1/responses", accKey, map[string]string{
		"X-Request-Id": "probe-modelcheck-99",
		identity.CodexIdentity.HeaderGatewaySigV2(): sigV2,
	}, map[string]any{
		"model":  "gpt-6.3-astra",
		"stream": true,
		"input":  "Reply OK",
	})
	if st != http.StatusOK {
		t.Fatalf("probe request failed: %d %s", st, probeRaw)
	}
	probeReq, _ := env.upstream.lastRequestForPath("/backend-api/codex/responses")
	if !strings.Contains(gjson.GetBytes(probeReq.Body, "input.0.content.0.text").Str, "<cwd>/home/user</cwd>") {
		t.Fatalf("bare probe missing Persona-matched Linux environment_context: %s", probeReq.Body)
	}
	viewAfterProbe, err := env.st.GetAccountViewByID(ctx, accID)
	if err != nil || viewAfterProbe.TotalRequests != viewBefore.TotalRequests {
		t.Fatalf("probe request wrongly incremented TotalRequests: before=%d after=%d", viewBefore.TotalRequests, viewAfterProbe.TotalRequests)
	}

	// 2. Admin TestAccount (both HTTP and WS) must also leave all 4 user SessionSlots intact!
	for _, tr := range []string{"http", "ws"} {
		st, _, testRaw := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/accounts/%d/test", accID), adminTok, nil, map[string]any{
			"transport": tr,
		})
		if st != http.StatusOK || !gjson.GetBytes(testRaw, "data.ok").Bool() {
			t.Fatalf("TestAccount(%s) failed: %d %s", tr, st, testRaw)
		}
	}

	poolKey := fmt.Sprintf("cli:pool:%d", accID)
	poolRaw, found, err := env.eng.Host().KV().Get(ctx, "telemetry", poolKey)
	if err != nil || !found {
		t.Fatalf("missing pool state %s: found=%v err=%v", poolKey, found, err)
	}
	for i, thr := range userThreadIDs {
		slotID := gjson.GetBytes(poolRaw, fmt.Sprintf("s_slots.%d.id", i)).Str
		if slotID != thr {
			t.Fatalf("user SessionSlot %d was evicted by probe/TestAccount! got=%q want=%q pool=%s", i, slotID, thr, poolRaw)
		}
	}
}
