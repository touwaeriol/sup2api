package codex

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// wsTurn is body as a WebSocket client sends it: a response.create message.
func wsTurn(body []byte) []byte {
	out, err := json.Marshal(json.RawMessage(`{"type":"response.create",` + strings.TrimPrefix(string(body), "{")))
	if err != nil {
		panic(err)
	}
	return out
}

// topLevelKeys are the keys of a JSON object in wire order.
func topLevelKeys(t *testing.T, raw []byte) []string {
	t.Helper()
	var keys []string
	gjson.ParseBytes(raw).ForEach(func(k, _ gjson.Result) bool {
		keys = append(keys, k.Str)
		return true
	})
	return keys
}

// codexCLITurn is a turn of the official Codex CLI over WebSocket: the
// client_metadata keys of a root thread, a continuation and a warmup.
const codexCLITurn = `{"type":"response.create","model":"gpt-6-sol","stream":true,"previous_response_id":"resp_prev1",` +
	`"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}],` +
	`"tool_choice":"auto","parallel_tool_calls":false,"reasoning":{"effort":"medium","summary":"auto"},"store":false,` +
	`"include":["reasoning.encrypted_content"],"prompt_cache_key":"019bfe9b-0000-7000-8000-000000000001","generate":false,` +
	`"instructions":"be brief","temperature":0.3,` +
	`"client_metadata":{"x-codex-installation-id":"client-install","session_id":"019bfe9b-0000-7000-8000-000000000001",` +
	`"thread_id":"019bfe9b-0000-7000-8000-000000000001","turn_id":"019bfe9b-0000-7000-8000-0000000000aa",` +
	`"x-codex-window-id":"019bfe9b-0000-7000-8000-000000000001:0","x-codex-turn-state":"ts-from-client",` +
	`"ws_request_header_traceparent":"00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",` +
	`"ws_request_header_tracestate":"vendor=trace","ws_request_header_oai_client_session":"sess-client",` +
	`"x-codex-ws-stream-request-start-ms":"1700000000000","unknown_key":"x"}}`

// codexCLIUserTurn is codexCLITurn as a user turn (codexCLITurn carries
// generate:false, which only the session's prewarm sends).
var codexCLIUserTurn = strings.Replace(codexCLITurn, `"generate":false,`, "", 1)

// wsInbound are the handshake headers of the official Codex CLI the core
// passes to the plugin (manifest passHeaders).
var wsInbound = map[string]string{
	"session-id":           "019bfe9b-0000-7000-8000-000000000001",
	"thread-id":            "019bfe9b-0000-7000-8000-000000000001",
	"x-client-request-id":  "019bfe9b-0000-7000-8000-000000000001",
	"x-codex-window-id":    "019bfe9b-0000-7000-8000-000000000001:0",
	"x-codex-routing-hint": "model=client-model",
	"x-codex-turn-state":   "ts-handshake",
	"user-agent":           "codex_cli_rs/0.178.0 (client)",
}

func wsRequest(body string) *pluginv1.ExecuteRequest {
	in := execRequest(TypeDevice, ProtocolResponsesWS, body)
	in.Meta.Stream = false
	in.InboundHeaders = maps.Clone(wsInbound)
	return in
}

// The handshake: GET wss://…/backend-api/codex/responses with the official
// WebSocket header values (codex-ws-design §2.3, §3.1); the helper orders them.
func TestWebSocketHandshakeHeaders(t *testing.T) {
	h := startExecuting(t, DefaultEndpoints)
	r := relayed(t, h, wsRequest(codexCLITurn))
	if r.GetMethod() != http.MethodGet || r.GetUrl() != "wss://chatgpt.com/backend-api/codex/responses" {
		t.Fatalf("handshake = %s %s", r.GetMethod(), r.GetUrl())
	}
	hd := r.GetHeaders()
	body := gjson.ParseBytes(r.GetBody())
	cm := body.Get("client_metadata")
	want := map[string]string{
		"authorization":                 "Bearer at-device",
		"chatgpt-account-id":            "acct-1",
		"originator":                    Originator,
		"user-agent":                    UserAgent,
		"version":                       OfficialVersion,
		"openai-beta":                   WebSocketBeta,
		"x-codex-beta-features":         OfficialBetaFeatures,
		"x-codex-exclude":               OfficialExclude,
		"x-codex-exclude-stream-fields": OfficialExcludeStreamFields,
		"x-codex-routing-hint":          "model=gpt-6-sol",
		"thread-id":                     cm.Get("thread_id").Str,
		"x-client-request-id":           cm.Get("thread_id").Str,
		"x-codex-installation-id":       cm.Get("x-codex-installation-id").Str,
		"session-id":                    cm.Get("session_id").Str,
		"x-codex-window-id":             cm.Get("x-codex-window-id").Str,
		WSMaxConnsHeader:                "8",
	}
	for k, v := range want {
		if hd[k] != v || v == "" {
			t.Errorf("handshake %s = %q, want %q", k, hd[k], v)
		}
	}
	if hd["thread-id"] != wsInbound["thread-id"] {
		t.Errorf("valid client UUIDv7 thread-id should be preserved on same account: got %q, want %q", hd["thread-id"], wsInbound["thread-id"])
	}
	if hd["x-codex-installation-id"] == "client-install" || hd["user-agent"] == wsInbound["user-agent"] || hd["x-codex-routing-hint"] == wsInbound["x-codex-routing-hint"] {
		t.Errorf("client installation/user-agent/routing-hint leaked into the handshake: %v", hd)
	}
	if !strings.Contains(hd["x-codex-turn-metadata"], `"turn_id"`) {
		t.Errorf("x-codex-turn-metadata = %q", hd["x-codex-turn-metadata"])
	}
	// No body framing, no turn state (the helper's), no responses-lite
	// header (a client_metadata key on WebSocket): present only as cleared
	// passHeaders.
	for _, k := range []string{"accept", "content-type", "x-openai-internal-codex-responses-lite", "x-codex-turn-state"} {
		if hd[k] != "" {
			t.Errorf("handshake carries %s = %q", k, hd[k])
		}
	}
	for _, k := range []string{"accept", "content-type"} {
		if _, ok := hd[k]; ok {
			t.Errorf("handshake declares %s", k)
		}
	}

	// The per-account connection cap follows the setting.
	h.Configure(map[string]any{"ws_max_connections": 3}, nil)
	if got := relayed(t, h, wsRequest(codexCLITurn)).GetHeaders()[WSMaxConnsHeader]; got != "3" {
		t.Errorf("%s = %q after the setting, want 3", WSMaxConnsHeader, got)
	}
}

// The message: `ResponseCreateWsRequest` in its field order, type first, with
// previous_response_id and generate kept and no instructions.
func TestWebSocketMessageShape(t *testing.T) {
	h := startExecuting(t, DefaultEndpoints)
	r := relayed(t, h, wsRequest(codexCLITurn))
	raw := r.GetBody()
	keys := topLevelKeys(t, raw)
	wantOrder := []string{"type", "model", "stream", "previous_response_id", "input", "tool_choice", "parallel_tool_calls",
		"reasoning", "store", "stream_options", "include", "prompt_cache_key", "text", "generate", "client_metadata"}
	if !slices.Equal(keys, wantOrder) {
		t.Fatalf("keys = %v\nwant   %v\n%s", keys, wantOrder, raw)
	}
	b := gjson.ParseBytes(raw)
	if b.Get("type").Str != "response.create" || b.Get("previous_response_id").Str != "resp_prev1" ||
		b.Get("generate").Raw != "false" || b.Get("stream").Raw != "true" || b.Get("store").Raw != "false" {
		t.Fatalf("message = %s", raw)
	}
	if b.Get("input.0.role").Str != "developer" || b.Get("input.0.content.0.text").Str != "be brief" {
		t.Fatalf("instructions must become the leading developer message: %s", raw)
	}

	// A minimal message from another client gets the same shape: type
	// added, defaults filled, reasoning null like serde, unsupported fields
	// and invalid previous_response_id / generate dropped.
	r = relayed(t, h, wsRequest(`{"model":"gpt-6-sol","input":"hi","previous_response_id":7,"generate":"no","max_output_tokens":5}`))
	b = gjson.ParseBytes(r.GetBody())
	if b.Get("type").Str != "response.create" || b.Get("previous_response_id").Exists() || b.Get("generate").Exists() ||
		b.Get("max_output_tokens").Exists() || b.Get("tool_choice").Str != "auto" || !b.Get("client_metadata.thread_id").Exists() {
		t.Fatalf("message = %s", r.GetBody())
	}
	if ks := topLevelKeys(t, r.GetBody()); ks[0] != "type" || ks[1] != "model" {
		t.Fatalf("keys = %v", ks)
	}
}

// client_metadata on WebSocket: the account's salted identities, the
// WebSocket keys (responses-lite, send time), no client turn state, trace
// or unknown keys; written in the CLI's insertion order, not sorted (the
// helper re-serializes it with a Rust HashMap).
func TestWebSocketClientMetadata(t *testing.T) {
	h := startExecuting(t, DefaultEndpoints)
	body := strings.Replace(codexCLIUserTurn, `"reasoning":{"effort":"medium","summary":"auto"}`, `"reasoning":{"effort":"medium","summary":"auto","context":"all_turns"}`, 1)
	reqNoVerifiedTS := wsRequest(body)
	delete(reqNoVerifiedTS.InboundHeaders, "x-codex-turn-state")
	r := relayed(t, h, reqNoVerifiedTS)
	cm := gjson.GetBytes(r.GetBody(), "client_metadata")
	for _, k := range []string{"x-codex-installation-id", "originator", "session_id", "thread_id", "turn_id", "x-codex-window-id", "x-codex-turn-metadata", "guardian_credits_requested"} {
		if cm.Get(gjson.Escape(k)).Str == "" {
			t.Errorf("client_metadata lacks %s: %s", k, cm.Raw)
		}
	}
	if cm.Get("originator").Str != Originator {
		t.Errorf("client_metadata.originator = %q, want %q", cm.Get("originator").Str, Originator)
	}
	if cm.Get(gjson.Escape(wsResponsesLiteKey)).Str != "true" {
		t.Errorf("responses-lite key missing: %s", cm.Raw)
	}
	if got := cm.Get(gjson.Escape(wsStreamRequestStartKey)).Str; got != "1800000000000" {
		t.Errorf("%s = %q, want the plugin's clock", wsStreamRequestStartKey, got)
	}
	for _, k := range []string{
		"x-codex-turn-state",
		"ws_request_header_traceparent",
		"ws_request_header_tracestate",
		"ws_request_header_oai_client_session",
		"unknown_key",
	} {
		if cm.Get(gjson.Escape(k)).Exists() {
			t.Errorf("client_metadata keeps %s: %s", k, cm.Raw)
		}
	}
	// When Core passes a verified inbound x-codex-turn-state header ([P2] F-3),
	// WebSocket non-prewarm frames forward that verified token in client_metadata
	// (never the untrusted body token and never on the HTTP Upgrade handshake).
	rWithVerifiedTS := relayed(t, h, wsRequest(body))
	if got := gjson.GetBytes(rWithVerifiedTS.GetBody(), "client_metadata."+gjson.Escape("x-codex-turn-state")).Str; got != "ts-handshake" {
		t.Errorf("verified inbound x-codex-turn-state in WS client_metadata = %q, want ts-handshake", got)
	}
	if rWithVerifiedTS.GetHeaders()["x-codex-turn-state"] != "" {
		t.Errorf("WS Upgrade headers must omit x-codex-turn-state, got %q", rWithVerifiedTS.GetHeaders()["x-codex-turn-state"])
	}
	if cm.Get(gjson.Escape("x-codex-installation-id")).Str == "client-install" || cm.Get("thread_id").Str != "019bfe9b-0000-7000-8000-000000000001" {
		t.Errorf("installation_id must be replaced while valid UUIDv7 thread_id is preserved: %s", cm.Raw)
	}
	// The full turn metadata (tool_namespaces_info allowed) in the official
	// field order, installation id first.
	if tm := cm.Get(gjson.Escape("x-codex-turn-metadata")).Str; !strings.HasPrefix(tm, `{"installation_id":`) {
		t.Errorf("turn metadata order: %s", tm)
	}
	keys := topLevelKeys(t, []byte(cm.Raw))
	if slices.IsSorted(keys) {
		t.Errorf("client_metadata keys are sorted: %v", keys)
	}
	if keys[0] != "x-codex-installation-id" || keys[len(keys)-1] != wsStreamRequestStartKey {
		t.Errorf("client_metadata keys = %v, want the CLI's insertion order", keys)
	}

	// HTTP carries neither WebSocket key; responses-lite stays a header.
	in := execRequest(TypeDevice, ProtocolResponses, body)
	hr := relayed(t, h, in)
	hcm := gjson.GetBytes(hr.GetBody(), "client_metadata")
	if hcm.Get(gjson.Escape(wsResponsesLiteKey)).Exists() || hcm.Get(gjson.Escape(wsStreamRequestStartKey)).Exists() ||
		hr.GetHeaders()["x-openai-internal-codex-responses-lite"] != "true" {
		t.Errorf("HTTP client_metadata = %s headers = %v", hcm.Raw, hr.GetHeaders())
	}
}

// A responses-lite value the downstream client gave under the WebSocket key
// (ws_request_header_x_openai_internal_codex_responses_lite) is respected:
// "true" turns it on without anything inferring it, "false" turns it off
// where it would be inferred (design §3.2).
func TestWebSocketExplicitResponsesLite(t *testing.T) {
	h := startExecuting(t, DefaultEndpoints)
	withLite := func(body, value string) string {
		return strings.Replace(body, `"client_metadata":{`, `"client_metadata":{"`+wsResponsesLiteKey+`":"`+value+`",`, 1)
	}
	lite := func(body string) gjson.Result {
		t.Helper()
		return gjson.GetBytes(relayed(t, h, wsRequest(body)).GetBody(), "client_metadata."+gjson.Escape(wsResponsesLiteKey))
	}
	// tool_choice "none": nothing infers responses-lite.
	plain := strings.Replace(codexCLITurn, `"tool_choice":"auto"`, `"tool_choice":"none"`, 1)
	if got := lite(plain); got.Exists() {
		t.Fatalf("responses-lite without a reason: %s", got.Raw)
	}
	if got := lite(withLite(plain, "true")); got.Str != "true" {
		t.Fatalf("explicit true: %q", got.Raw)
	}
	if got := lite(codexCLITurn); got.Str != "true" {
		t.Fatalf("inferred: %q", got.Raw)
	}
	if got := lite(withLite(codexCLITurn, "false")); got.Exists() {
		t.Fatalf("explicit false overridden: %s", got.Raw)
	}
}

// The same client turn over HTTP and WebSocket gets the same salted
// identities, item ids and header values (design D3: one salt, one mapping),
// so a session falling back from WebSocket to HTTP stays coherent upstream.
func TestWebSocketSaltingMatchesHTTP(t *testing.T) {
	h := startExecuting(t, DefaultEndpoints)
	ws := relayed(t, h, wsRequest(codexCLIUserTurn))
	httpIn := execRequest(TypeDevice, ProtocolResponses, codexCLIUserTurn)
	httpIn.InboundHeaders = maps.Clone(wsInbound)
	hr := relayed(t, h, httpIn)
	wb, hb := gjson.ParseBytes(ws.GetBody()), gjson.ParseBytes(hr.GetBody())
	for _, k := range []string{"x-codex-installation-id", "session_id", "thread_id", "turn_id", "x-codex-window-id", "root_turn_id", "x-codex-turn-metadata"} {
		key := "client_metadata." + gjson.Escape(k)
		if wb.Get(key).Str != hb.Get(key).Str {
			t.Errorf("%s: ws %q, http %q", k, wb.Get(key).Str, hb.Get(key).Str)
		}
	}
	for _, k := range []string{"prompt_cache_key", "input.0.id", "input.1.id"} {
		if wb.Get(k).Str == "" || wb.Get(k).Str != hb.Get(k).Str {
			t.Errorf("%s: ws %q, http %q", k, wb.Get(k).Str, hb.Get(k).Str)
		}
	}
	for _, k := range []string{"session-id", "thread-id", "x-client-request-id", "x-codex-window-id", "x-codex-turn-metadata", "x-codex-installation-id", "user-agent", "originator"} {
		if ws.GetHeaders()[k] != hr.GetHeaders()[k] {
			t.Errorf("header %s: ws %q, http %q", k, ws.GetHeaders()[k], hr.GetHeaders()[k])
		}
	}
	// The HTTP message keeps its own shape: no type, no
	// previous_response_id / generate.
	if hb.Get("type").Exists() || hb.Get("previous_response_id").Exists() || hb.Get("generate").Exists() {
		t.Errorf("HTTP body = %s", hr.GetBody())
	}
}

// Codex 0.175.0 sends the account's installation id both in client_metadata
// and as the x-codex-installation-id header (`add_responses_installation_id`)
// on HTTP and WebSocket /responses.
func TestInstallationIDHeader(t *testing.T) {
	h := startExecuting(t, DefaultEndpoints)
	for _, protocol := range []string{ProtocolResponses, ProtocolResponsesWS} {
		in := execRequest(TypeDevice, protocol, `{"model":"gpt-6-sol","input":"hi"}`)
		r := relayed(t, h, in)
		cmInst := gjson.GetBytes(r.GetBody(), "client_metadata."+gjson.Escape("x-codex-installation-id")).Str
		if cmInst == "" {
			t.Errorf("%s: client_metadata lacks the installation id: %s", protocol, r.GetBody())
		}
		if v := r.GetHeaders()["x-codex-installation-id"]; v != cmInst {
			t.Errorf("%s: x-codex-installation-id header = %q, want %q", protocol, v, cmInst)
		}
	}
}

// The "native WebSocket" switch (default on) and the helper decide the
// capability reported after Configure; the settings are checked.
func TestNativeWebSocketSetting(t *testing.T) {
	p := newTestPlugin(DefaultEndpoints)
	if p.UpstreamWebSocket() {
		t.Fatal("no helper: no native WebSocket")
	}
	p.helperWS = func() bool { return true }
	if !p.UpstreamWebSocket() {
		t.Fatal("default settings: native WebSocket on")
	}
	ctx := context.Background()
	for _, tc := range []struct {
		cfg     string
		ws      bool
		maxConn int
	}{
		{`{}`, true, 8},
		{`{"native_websocket":false}`, false, 8},
		{`{"native_websocket":true,"ws_max_connections":16}`, true, 16},
	} {
		if err := p.Configure(ctx, pluginsdk.Config{JSON: json.RawMessage(tc.cfg)}); err != nil {
			t.Fatalf("%s: %v", tc.cfg, err)
		}
		if p.UpstreamWebSocket() != tc.ws || p.Settings().EffectiveWSMaxConnections() != tc.maxConn {
			t.Errorf("%s: ws = %v, max = %d", tc.cfg, p.UpstreamWebSocket(), p.Settings().EffectiveWSMaxConnections())
		}
	}
	for _, bad := range []string{`{"native_websocket":"yes"}`, `{"ws_max_connections":0}`, `{"ws_max_connections":1025}`} {
		if _, err := p.ValidateSettings(ctx, pluginsdk.Config{JSON: json.RawMessage(bad)}); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
	p.helperWS = func() bool { return false }
	if err := p.Configure(ctx, pluginsdk.Config{JSON: json.RawMessage(`{"native_websocket":true}`)}); err != nil || p.UpstreamWebSocket() {
		t.Errorf("helper without WebSocket: ws = %v (%v)", p.UpstreamWebSocket(), err)
	}
}

// The prewarm (generate:false) carries the session's metadata from before
// any turn, as the official TUI sends it (golden-0.174.0/codex-tui/ws-direct):
// request_kind prewarm, an empty turn_id, no root turn, trigger, start time
// or workspace kind; the user turn after it has them all.
func TestWebSocketPrewarmMetadata(t *testing.T) {
	h := startExecuting(t, DefaultEndpoints)
	pre := gjson.ParseBytes(relayed(t, h, wsRequest(codexCLITurn)).GetBody())
	cm := pre.Get("client_metadata")
	if !cm.Get("turn_id").Exists() || cm.Get("turn_id").Str != "" || cm.Get("root_turn_id").Exists() {
		t.Errorf("prewarm client_metadata: %s", cm.Raw)
	}
	tm := gjson.Parse(cm.Get(gjson.Escape("x-codex-turn-metadata")).Str)
	if tm.Get("request_kind").Str != "prewarm" || tm.Get("turn_id").Str != "" || !tm.Get("turn_id").Exists() {
		t.Errorf("prewarm turn metadata: %s", tm.Raw)
	}
	want := []string{"installation_id", "session_id", "thread_id", "agent_name", "turn_id", "window_id", "window_number",
		"context_window_id", "request_kind", "history_initialization", "thread_source", "sandbox", "sandbox_mode",
		"auto_review_enabled", "node_repl_auto_review_required", "node_repl_disabled", "analytics_enabled", "model", "reasoning_effort"}
	if got := topLevelKeys(t, []byte(tm.Raw)); !slices.Equal(got, want) {
		t.Errorf("prewarm turn metadata keys = %v, want %v", got, want)
	}

	turn := gjson.ParseBytes(relayed(t, h, wsRequest(codexCLIUserTurn)).GetBody())
	tm = gjson.Parse(turn.Get("client_metadata." + gjson.Escape("x-codex-turn-metadata")).Str)
	want = []string{"installation_id", "session_id", "thread_id", "agent_name", "turn_id", "window_id", "window_number",
		"context_window_id", "request_kind", "history_initialization", "root_turn_id", "thread_source",
		"sandbox", "sandbox_mode", "auto_review_enabled", "node_repl_auto_review_required", "node_repl_disabled",
		"turn_started_at_unix_ms", "analytics_enabled", "model", "reasoning_effort"}
	if got := topLevelKeys(t, []byte(tm.Raw)); !slices.Equal(got, want) {
		t.Errorf("turn metadata keys = %v, want %v", got, want)
	}
	if tm.Get("workspace_kind").Exists() || tm.Get("turn_trigger").Exists() || tm.Get("sandbox").Str != "seatbelt" || tm.Get("request_kind").Str != "turn" {
		t.Errorf("turn metadata: %s", tm.Raw)
	}
	if !turn.Get("client_metadata.root_turn_id").Exists() {
		t.Errorf("turn client_metadata lacks root_turn_id")
	}

	// An explicit codex-tui account still emits turn_trigger="user" and workspace_kind="projectless" (23 keys).
	tuiReq := wsRequest(codexCLIUserTurn)
	tuiReq.Account = account(TypeOAuth, `{"access_token":"at-tui","refresh_token":"rt-tui","chatgpt_account_id":"acct-tui","user_agent":"codex-tui/0.179.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.179.0)"}`)
	tuiTurn := gjson.ParseBytes(relayed(t, h, tuiReq).GetBody())
	tuiTM := gjson.Parse(tuiTurn.Get("client_metadata." + gjson.Escape("x-codex-turn-metadata")).Str)
	if tuiTM.Get("workspace_kind").Str != "projectless" || tuiTM.Get("turn_trigger").Str != "user" || tuiTM.Get("sandbox").Str != "seccomp" {
		t.Errorf("explicit TUI turn metadata: %s", tuiTM.Raw)
	}

	// A helper thread (the TUI's title generation) keeps no trigger and no
	// workspace kind.
	title := strings.Replace(codexCLIUserTurn, `"unknown_key":"x"`,
		`"x-codex-turn-metadata":"{\"thread_source\":\"thread_title\",\"request_kind\":\"turn\"}"`, 1)
	tm = gjson.Parse(gjson.GetBytes(relayed(t, h, wsRequest(title)).GetBody(), "client_metadata."+gjson.Escape("x-codex-turn-metadata")).Str)
	if tm.Get("thread_source").Str != "thread_title" || tm.Get("turn_trigger").Exists() || tm.Get("workspace_kind").Exists() {
		t.Errorf("title turn metadata: %s", tm.Raw)
	}
}

// codex-rs 0.178.0 (PR #67074): a turn may claim the socket the startup
// prewarm opened before the empty warmup is sent. The upgrade then carries
// the prewarm's x-codex-turn-metadata and the first frame the turn's (golden
// codex-0.178.0/codex-tui/ws-direct, the title thread): the handshake header
// keeps the prewarm form while the body keeps the turn's.
func TestWebSocketTurnClaimingPrewarmSocketKeepsPrewarmHandshakeMetadata(t *testing.T) {
	h := startExecuting(t, DefaultEndpoints)
	in := wsRequest(codexCLIUserTurn)
	in.InboundHeaders["x-codex-turn-metadata"] = `{"session_id":"019bfe9b-0000-7000-8000-000000000001","thread_id":"019bfe9b-0000-7000-8000-000000000001","turn_id":"","request_kind":"prewarm","thread_source":"thread_title","sandbox":"seccomp","sandbox_mode":"read-only"}`
	r := relayed(t, h, in)
	hdr := gjson.Parse(r.GetHeaders()["x-codex-turn-metadata"])
	want := []string{"installation_id", "session_id", "thread_id", "agent_name", "turn_id", "window_id", "window_number",
		"context_window_id", "request_kind", "history_initialization", "thread_source", "sandbox", "sandbox_mode",
		"auto_review_enabled", "node_repl_auto_review_required", "node_repl_disabled", "analytics_enabled", "model", "reasoning_effort"}
	if got := topLevelKeys(t, []byte(hdr.Raw)); !slices.Equal(got, want) {
		t.Errorf("handshake turn metadata keys = %v, want %v", got, want)
	}
	if hdr.Get("request_kind").Str != "prewarm" || hdr.Get("turn_id").Str != "" || hdr.Get("thread_source").Str != "thread_title" {
		t.Errorf("handshake turn metadata: %s", hdr.Raw)
	}
	body := gjson.ParseBytes(r.GetBody())
	tm := gjson.Parse(body.Get("client_metadata." + gjson.Escape("x-codex-turn-metadata")).Str)
	if tm.Get("request_kind").Str != "turn" || !tm.Get("root_turn_id").Exists() || !tm.Get("turn_started_at_unix_ms").Exists() ||
		tm.Get("turn_id").Str == "" || tm.Get("session_id").Str != hdr.Get("session_id").Str {
		t.Errorf("first frame turn metadata: %s (handshake %s)", tm.Raw, hdr.Raw)
	}

	// An upgrade a turn opened itself (request_kind turn) keeps the turn's
	// metadata on the handshake, as before.
	in = wsRequest(codexCLIUserTurn)
	in.InboundHeaders["x-codex-turn-metadata"] = `{"turn_id":"t","request_kind":"turn"}`
	hdr = gjson.Parse(relayed(t, h, in).GetHeaders()["x-codex-turn-metadata"])
	if hdr.Get("request_kind").Str != "turn" || !hdr.Get("root_turn_id").Exists() {
		t.Errorf("turn-opened handshake turn metadata: %s", hdr.Raw)
	}
}
