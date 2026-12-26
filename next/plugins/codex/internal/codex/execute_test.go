package codex

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
)

// Untrusted inbound client headers never leak upstream: the plugin emits a
// self-consistent official Codex CLI header set on every request.
var clientHeaders = map[string]string{
	"user-agent":       "OpenAI/Python 1.99.0",
	"openai-beta":      "responses=experimental",
	"x-stainless-lang": "python",
	"session_id":       "client-session",
	"session-id":       "client-hyphen-session",
}

const userHello = `[{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}]`

type executeCase struct {
	name string
	in   *pluginv1.ExecuteRequest
}

func executeCases() []executeCase {
	var out []executeCase
	for _, typ := range accountTypes {
		metaCase := execRequest(typ, ProtocolResponses,
			`{"model":"gpt-6-sol","stream":true,"reasoning":{"context":"all_turns"},"input":"hello","client_metadata":{"session_id":"cli-sess","thread_id":"cli-thr","turn_id":"cli-turn","x-codex-window-id":"cli-thr:2","x-openai-subagent":"review","x-openai-memgen-request":"true","x-codex-parent-thread-id":"cli-parent","x-codex-turn-state":"body-ignored"}}`)
		metaCase.InboundHeaders = maps.Clone(clientHeaders)
		metaCase.InboundHeaders["x-codex-turn-state"] = "ts-1"
		out = append(out,
			executeCase{typ + "/http", execRequest(typ, ProtocolResponses,
				`{"model":"gpt-6-sol","stream":true,"input":"hello","temperature":0.2,"prompt_cache_key":"conv-1"}`)},
			executeCase{typ + "/http-codex-meta", metaCase},
		)
	}
	// A FedRAMP account (its id_token marks it) sends x-openai-fedramp.
	fed := execRequest(TypeOAuth, ProtocolResponses, `{"model":"gpt-6-sol","stream":true,"input":"hello"}`)
	fed.Account = account(TypeOAuth, `{"access_token":"at-fed","chatgpt_account_id":"acct-fed","id_token":"`+
		fakeJWT(map[string]any{authClaim: map[string]any{"chatgpt_account_is_fedramp": true}})+`"}`)
	out = append(out, executeCase{TypeOAuth + "/http-fedramp", fed})
	return out
}

const keptAbove = "official Codex CLI 0.179.0 header written authoritatively above operator settings"

// authoritativeHeaders lists every header the plugin writes authoritatively on
// HTTP relays, verified by `TestConformance` (`04_headers`).
var authoritativeHeaders = map[string]string{
	"authorization":                          "credential",
	"chatgpt-account-id":                     "credential: the ChatGPT account the token acts for",
	"originator":                             keptAbove + "; account/plugin/built-in originator (agent.go)",
	"user-agent":                             keptAbove + "; account/plugin/built-in User-Agent (agent.go)",
	"version":                                keptAbove + "; Codex CLI provider version",
	"accept":                                 keptAbove + "; HTTP SSE accept header",
	"content-type":                           keptAbove + "; HTTP JSON content-type header",
	"session-id":                             keptAbove + "; Codex salted session UUID",
	"thread-id":                              keptAbove + "; Codex salted thread UUID",
	"x-client-request-id":                    keptAbove + "; Codex salted thread request correlation UUID",
	"x-codex-installation-id":                keptAbove + "; Codex per-account installation UUID (0.175.0 add_responses_installation_id)",
	"x-codex-window-id":                      keptAbove + "; Codex salted context window identifier",
	"x-codex-turn-metadata":                  keptAbove + "; Codex ASCII turn metadata JSON",
	"x-codex-beta-features":                  keptAbove + "; Codex session beta features",
	"x-codex-routing-hint":                   keptAbove + "; Codex model/tier routing hint",
	"x-codex-exclude":                        keptAbove + "; Codex response exclusions",
	"x-codex-exclude-stream-fields":          keptAbove + "; Codex stream field exclusions",
	"x-openai-subagent":                      keptAbove + "; Codex subagent role from client_metadata or inbound header",
	"x-openai-memgen-request":                keptAbove + "; Codex memory consolidation marker",
	"x-codex-parent-thread-id":               keptAbove + "; Codex salted parent thread UUID from client_metadata or inbound header",
	"x-codex-turn-state":                     keptAbove + "; Codex sticky turn-state routing token on HTTP",
	"x-openai-internal-codex-responses-lite": keptAbove + "; Codex responses-lite flag when client sends lite input",
	"x-codex-guardian":                       keptAbove + "; Codex Guardian reviewer attribution header",
	"x-claude-code-session-id":               keptAbove + "; inbound Claude Code session header stripped before upstream",
	"x-claude-code-parent-session-id":        keptAbove + "; inbound Claude Code parent session header stripped before upstream",
	"x-claude-code-request-class":            keptAbove + "; inbound Claude Code request class header stripped before upstream",
	"x-openai-fedramp":                       keptAbove + "; a FedRAMP account's marker",
	"openai-beta":                            keptAbove + "; WebSocket handshake responses_websockets beta",
	"x-sub2api-codex-ws-max-conns":           keptAbove + "; internal Rust CLI per-account upstream WebSocket connection cap (stripped before upstream)",
}

func execRequest(typ, protocol, body string) *pluginv1.ExecuteRequest {
	return &pluginv1.ExecuteRequest{
		Meta:           &pluginv1.RequestMeta{Protocol: protocol, Model: "gpt-6-sol", Stream: protocol == ProtocolResponses, ApiKeyId: 7},
		Account:        account(typ, deviceCreds),
		Body:           []byte(body),
		InboundHeaders: clientHeaders,
	}
}

type failDial struct{ t testing.TB }

func (f failDial) RoundTrip(r *http.Request) (*http.Response, error) {
	f.t.Errorf("the request path opened a connection to %s", r.URL)
	return nil, errors.New("no connections on the request path")
}

func startExecuting(t *testing.T, ep Endpoints) *pluginsdktest.Harness {
	t.Helper()
	p := newTestPlugin(ep)
	saved := http.DefaultTransport
	http.DefaultTransport = failDial{t}
	t.Cleanup(func() { http.DefaultTransport = saved })
	return startPlugin(t, p)
}

func relayed(t *testing.T, h *pluginsdktest.Harness, in *pluginv1.ExecuteRequest) *pluginv1.UpstreamRequest {
	t.Helper()
	ex := h.Execute(context.Background(), in)
	r := ex.Relayed(t)
	if r.Wait || !proto.Equal(ex.Response, pluginsdk.ReportHostUsage()) {
		t.Fatalf("wait = %v, response = %v; want no wait and host_usage", r.Wait, ex.Response)
	}
	return r.Request
}

func TestExecuteCases(t *testing.T) {
	h := startExecuting(t, DefaultEndpoints)
	for _, tc := range executeCases() {
		r := relayed(t, h, tc.in)
		body := r.GetBody()
		if !json.Valid(body) || gjson.GetBytes(body, "model").String() != gjson.GetBytes(tc.in.GetBody(), "model").String() {
			t.Errorf("%s: body = %s", tc.name, body)
		}
		if !gjson.GetBytes(body, "stream").Bool() || gjson.GetBytes(body, "store").Bool() {
			t.Errorf("%s: stream/store mismatch: %s", tc.name, body)
		}
		if gjson.GetBytes(body, "instructions").Exists() {
			t.Errorf("%s: top-level instructions must not exist: %s", tc.name, body)
		}
		if len(r.GetDefaultHeaders()) != 0 {
			t.Errorf("%s: default headers %v; every header stays authoritative", tc.name, r.GetDefaultHeaders())
		}
		if got := r.GetHeaders()["x-codex-installation-id"]; got == "" || got != gjson.GetBytes(body, "client_metadata.x-codex-installation-id").Str {
			t.Errorf("%s: x-codex-installation-id header = %q, want client_metadata value", tc.name, got)
		}
		for name, value := range r.GetHeaders() {
			if _, ok := authoritativeHeaders[name]; !ok {
				t.Errorf("%s: %s is authoritative without a reason", tc.name, name)
			}
			if slices.Contains(slices.Collect(maps.Values(clientHeaders)), value) {
				t.Errorf("%s: client header value %q leaked as %s", tc.name, value, name)
			}
		}
		if again := relayed(t, h, tc.in); !proto.Equal(again, r) {
			t.Errorf("%s: two builds differ:\n%v\n%v", tc.name, r, again)
		}
		retry := proto.Clone(tc.in).(*pluginv1.ExecuteRequest)
		retry.Attempt = 1
		retry.Account = account(tc.in.GetAccount().GetType(), `{"access_token":"at-other","chatgpt_account_id":"acct-2"}`)
		retry.Account.Id = 99
		other := relayed(t, h, retry)
		if other.GetHeaders()["authorization"] != "Bearer at-other" || other.GetHeaders()["chatgpt-account-id"] != "acct-2" {
			t.Errorf("%s: attempt 1 on another account = %v", tc.name, other)
		}
	}
}

func TestExecuteHTTP(t *testing.T) {
	h := startExecuting(t, DefaultEndpoints)
	in := execRequest(TypeDevice, ProtocolResponses,
		`{"model":"gpt-6-sol","stream":true,"service_tier":"priority","reasoning":{"effort":"high"},"instructions":"be concise","input":"hello","previous_response_id":"resp_prev","temperature":0.2,"metadata":{"a":1},"tools":[{"type":"function","name":"f"}]}`)
	in.Meta.ClientProtocol = "openai.chat"
	r := relayed(t, h, in)
	if r.GetMethod() != http.MethodPost || r.GetUrl() != "https://chatgpt.com/backend-api/codex/responses" || r.GetUpstreamModel() != "gpt-6-sol" {
		t.Fatalf("request = %s %s %s", r.GetMethod(), r.GetUrl(), r.GetUpstreamModel())
	}

	hd := r.GetHeaders()
	if hd["authorization"] != "Bearer at-device" ||
		hd["chatgpt-account-id"] != "acct-1" ||
		hd["originator"] != Originator ||
		hd["user-agent"] != UserAgent ||
		hd["version"] != OfficialVersion ||
		hd["accept"] != "text/event-stream" ||
		hd["content-type"] != "application/json" ||
		hd["x-codex-beta-features"] != OfficialBetaFeatures ||
		hd["x-codex-routing-hint"] != "model=gpt-6-sol;tier=priority" ||
		hd["x-codex-exclude"] != OfficialExclude ||
		hd["x-codex-exclude-stream-fields"] != OfficialExcludeStreamFields ||
		hd["x-openai-internal-codex-responses-lite"] != "true" {
		t.Fatalf("unexpected HTTP headers = %v", hd)
	}
	if _, hasBeta := hd["openai-beta"]; hasBeta {
		t.Fatalf("HTTP /responses must not carry openai-beta: %v", hd)
	}
	if _, hasUnderscore := hd["session_id"]; hasUnderscore {
		t.Fatalf("HTTP /responses must use hyphenated session-id only: %v", hd)
	}
	if !strings.HasPrefix(string(r.GetBody()), `{"model":"gpt-6-sol","stream":true,"service_tier":"priority","input":[`) {
		t.Fatalf("top-level fields not ordered per ResponsesApiRequest: %s", r.GetBody())
	}

	doc := gjson.ParseBytes(r.GetBody())
	if doc.Get("instructions").Exists() || doc.Get("previous_response_id").Exists() ||
		doc.Get("temperature").Exists() || doc.Get("metadata").Exists() || doc.Get("tools").Exists() {
		t.Fatalf("removed fields still present: %s", r.GetBody())
	}
	if doc.Get("input.0.type").Str != "additional_tools" || doc.Get("input.0.role").Str != "developer" ||
		!strings.HasPrefix(doc.Get("input.0.id").Str, "at_") ||
		doc.Get("input.0.tools.0.type").Str != "namespace" || doc.Get("input.0.tools.0.name").Str != "functions" ||
		doc.Get("input.0.tools.0.tools.0.name").Str != "f" ||
		doc.Get("input.1.role").Str != "developer" || doc.Get("input.1.content.0.text").Str != "be concise" ||
		doc.Get("input.2.role").Str != "user" || doc.Get("input.2.content.0.text").Str != "hello" {
		t.Fatalf("RLite additional_tools + instructions -> input failed: %s", r.GetBody())
	}
	if doc.Get("store").Raw != "false" || doc.Get("stream").Raw != "true" ||
		doc.Get("tool_choice").Str != "auto" || doc.Get("parallel_tool_calls").Raw != "false" ||
		doc.Get("reasoning.effort").Str != "high" || doc.Get("reasoning.summary").Str != "auto" ||
		doc.Get("reasoning.context").Str != "all_turns" ||
		doc.Get("stream_options.reasoning_summary_delivery").Str != "sequential_cutoff" ||
		doc.Get("text.verbosity").Str != "low" ||
		doc.Get("include.0").Str != "reasoning.encrypted_content" {
		t.Fatalf("default Codex fields missing: %s", r.GetBody())
	}
	if doc.Get("client_metadata.session_id").Str != hd["session-id"] ||
		doc.Get("client_metadata.thread_id").Str != hd["thread-id"] ||
		doc.Get("client_metadata.root_turn_id").Str != doc.Get("client_metadata.turn_id").Str ||
		doc.Get("client_metadata.x-codex-window-id").Str != hd["x-codex-window-id"] ||
		doc.Get("prompt_cache_key").Str != hd["session-id"] {
		t.Fatalf("metadata correlation mismatch: headers=%v body=%s", hd, r.GetBody())
	}
	turnMeta := gjson.Parse(hd["x-codex-turn-metadata"])
	bodyTurnMeta := gjson.Parse(doc.Get("client_metadata.x-codex-turn-metadata").Str)
	if turnMeta.Get("tool_namespaces_info").Exists() ||
		bodyTurnMeta.Get("tool_namespaces_info.functions.functions.f.source.kind").Str != "harness" {
		t.Fatalf("RLite tool_namespaces_info split mismatch: hdrTM=%s bodyTM=%s", turnMeta.Raw, bodyTurnMeta.Raw)
	}
	if turnMeta.Get("request_kind").Str != "turn" || turnMeta.Get("agent_name").Str != "/root" ||
		turnMeta.Get("root_turn_id").Str != turnMeta.Get("turn_id").Str ||
		turnMeta.Get("model").Str != "gpt-6-sol" || turnMeta.Get("reasoning_effort").Str != "high" ||
		!turnMeta.Get("node_repl_auto_review_required").Bool() ||
		turnMeta.Get("sandbox").Str != "seatbelt" ||
		turnMeta.Get("turn_trigger").Exists() || turnMeta.Get("workspace_kind").Exists() ||
		turnMeta.Get("turn_started_at_unix_ms").Int() != testNow.UnixMilli() ||
		len(turnMeta.Get("context_window_id").Str) != 36 {
		t.Fatalf("turn metadata = %s", hd["x-codex-turn-metadata"])
	}
}

func TestExecuteImagesReportNoModel(t *testing.T) {
	h := startExecuting(t, DefaultEndpoints)
	const body = `{"model":"gpt-6-luna","instructions":"1024x1024","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"a dot"}]}],` +
		`"tools":[{"type":"image_generation","model":"gpt-image-2","action":"generate"}],"tool_choice":{"type":"image_generation"},"stream":true}`
	for _, client := range []string{"/v1/images/generations", "/v1/images/edits"} {
		in := execRequest(TypeDevice, ProtocolResponses, body)
		in.Meta.ClientProtocol, in.Meta.Endpoint = ProtocolImages, client
		r := relayed(t, h, in)
		if r.GetUpstreamModel() != "" {
			t.Errorf("%s: upstream model = %q", client, r.GetUpstreamModel())
		}
		doc := gjson.ParseBytes(r.GetBody())
		if doc.Get("store").Raw != "false" || doc.Get("instructions").Exists() ||
			doc.Get("input.0.role").Str != "developer" || doc.Get("input.0.content.0.text").Str != "1024x1024" ||
			doc.Get("input.1.role").Str != "user" ||
			doc.Get("tools.0.model").Str != "gpt-image-2" ||
			doc.Get("tool_choice.type").Str != "image_generation" {
			t.Errorf("%s: body = %s", client, r.GetBody())
		}
	}
}

func TestExecuteOAuthIsDevice(t *testing.T) {
	h := startExecuting(t, DefaultEndpoints)
	body := `{"model":"gpt-6-sol","input":"  ","prompt_cache_key":"k"}`
	device := relayed(t, h, execRequest(TypeDevice, ProtocolResponses, body))
	oauth := relayed(t, h, execRequest(TypeOAuth, ProtocolResponses, body))
	if !proto.Equal(device, oauth) {
		t.Fatalf("codex_oauth = %v, want the device request %v", oauth, device)
	}
	if gjson.GetBytes(oauth.GetBody(), "input").Raw != "[]" {
		t.Fatalf("blank input = %s", oauth.GetBody())
	}
}

func TestUpstreamTransportNilWithoutExecEnv(t *testing.T) {
	t.Setenv("SUB2API_PLUGIN_BIN_DIR", "")
	t.Setenv("SUB2API_CODEX_CLI", "")
	p := newTestPlugin(DefaultEndpoints)
	var _ pluginsdk.UpstreamTransportProvider = p
	var _ pluginsdk.HealthChecker = p
	var _ pluginsdk.Shutdowner = p
	h := pluginsdktest.Start(t, p, pluginsdktest.Options{
		Manifest:      testManifest,
		SDK:           []pluginsdk.Option{pluginsdk.WithInfo("codex", Version)},
		SkipHandshake: true,
	})
	initResp, err := h.Plugin.InitHost(context.Background(), &pluginv1.InitHostRequest{
		HostBrokerId:   pluginsdktest.HostBrokerID,
		HostApiVersion: protocol.HostAPIVersion,
		NodeId:         "node-1",
		BootId:         "boot-1",
		HostVersion:    "0.1.305",
	})
	if err != nil || !initResp.GetReady() {
		t.Fatalf("InitHost: resp=%v err=%v", initResp, err)
	}
	if initResp.GetUpstreamTransport() != nil || p.UpstreamTransport() != nil {
		t.Fatalf("expected nil UpstreamTransport without exec env, got resp=%v plugin=%v", initResp.GetUpstreamTransport(), p.UpstreamTransport())
	}
	if healthResp, err := h.Plugin.Health(context.Background(), &pluginv1.HealthRequest{}); err != nil || !healthResp.GetHealthy() {
		t.Fatalf("Health: resp=%v err=%v", healthResp, err)
	}
	if err := p.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
}

func TestExecuteSessionIsolation(t *testing.T) {
	h := startExecuting(t, DefaultEndpoints)
	build := func(accountID, apiKeyID int64, body string) *pluginv1.UpstreamRequest {
		in := execRequest(TypeDevice, ProtocolResponses, body)
		in.Account.Id = accountID
		in.Meta.ApiKeyId = apiKeyID
		return relayed(t, h, in)
	}
	conv := `{"model":"gpt-6-sol","prompt_cache_key":"conv-1"}`
	r1 := build(7, 7, conv)
	tid := r1.GetHeaders()["thread-id"]
	sid := r1.GetHeaders()["session-id"]
	if len(tid) != 36 || tid[14] != '7' || len(sid) != 36 || sid[14] != '7' || strings.Contains(tid, "conv-1") {
		t.Fatalf("unexpected UUIDs: thread=%q session=%q", tid, sid)
	}
	// Different API key gets isolated thread-id and session-id
	rKey8 := build(7, 8, conv)
	if rKey8.GetHeaders()["thread-id"] == tid || rKey8.GetHeaders()["session-id"] == sid {
		t.Fatal("two API keys must not share thread-id or session-id")
	}
	// Different account gets isolated thread-id, session-id, and installation-id
	rAcc8 := build(8, 7, conv)
	if rAcc8.GetHeaders()["thread-id"] == tid ||
		gjson.GetBytes(rAcc8.GetBody(), "client_metadata.x-codex-installation-id").Str == gjson.GetBytes(r1.GetBody(), "client_metadata.x-codex-installation-id").Str {
		t.Fatal("two accounts must not share thread-id or installation-id")
	}
	// Explicit installation_id saved on account credentials overrides derived UUIDv4
	customIn := execRequest(TypeDevice, ProtocolResponses, conv)
	customIn.Account = account(TypeOAuth, `{"access_token":"at-1","installation_id":"550e8400-e29b-41d4-a716-446655440000"}`)
	rCustom := relayed(t, h, customIn)
	if gotInst := gjson.GetBytes(rCustom.GetBody(), "client_metadata.x-codex-installation-id").Str; gotInst != "550e8400-e29b-41d4-a716-446655440000" {
		t.Fatalf("custom installation_id = %q", gotInst)
	}
	if tmInst := gjson.Get(rCustom.GetHeaders()["x-codex-turn-metadata"], "installation_id").Str; tmInst != "550e8400-e29b-41d4-a716-446655440000" {
		t.Fatalf("turn_metadata custom installation_id = %q", tmInst)
	}
	// Raw account ID never appears anywhere in headers, URL, or body
	rBig := build(987654321, 7, conv)
	for k, v := range rBig.GetHeaders() {
		if strings.Contains(k+v, "987654321") {
			t.Fatalf("header %s leaks account ID", k)
		}
	}
	if strings.Contains(string(rBig.GetBody())+rBig.GetUrl(), "987654321") {
		t.Fatal("request leaks account ID")
	}
}

func TestExecuteErrors(t *testing.T) {
	h := startExecuting(t, DefaultEndpoints)
	for _, tc := range []struct {
		name     string
		protocol string
		acc      *pluginv1.Account
		body     string
		code     codes.Code
	}{
		{"chat protocol", "openai.chat", account(TypeDevice, deviceCreds), `{}`, codes.InvalidArgument},
		{"websocket bad credentials", ProtocolResponsesWS, account(TypeDevice, `{`), `{}`, codes.InvalidArgument},
		{"websocket array body", ProtocolResponsesWS, account(TypeDevice, deviceCreds), `[1]`, codes.InvalidArgument},
		{"embeddings", "openai.embeddings", account(TypeOAuth, deviceCreds), `{}`, codes.InvalidArgument},
		{"foreign type", ProtocolResponses, account("apikey", deviceCreds), `{}`, codes.FailedPrecondition},
		{"no token", ProtocolResponses, account(TypeDevice, `{"refresh_token":"x"}`), `{}`, codes.FailedPrecondition},
		{"bad credentials", ProtocolResponses, account(TypeDevice, `{`), `{}`, codes.InvalidArgument},
		{"array body", ProtocolResponses, account(TypeDevice, deviceCreds), `[1]`, codes.InvalidArgument},
		{"no body", ProtocolResponses, account(TypeDevice, deviceCreds), ``, codes.InvalidArgument},
	} {
		in := execRequest(TypeDevice, tc.protocol, tc.body)
		in.Account = tc.acc
		ex := h.Execute(context.Background(), in)
		if status.Code(ex.Err) != tc.code || len(ex.Relays()) != 0 || len(ex.RelayErrors()) != 0 {
			t.Errorf("%s: %v (relays %d), want %v and no relay", tc.name, ex.Err, len(ex.Relays()), tc.code)
		}
	}
}

func TestExecuteLargeBody(t *testing.T) {
	h := startExecuting(t, DefaultEndpoints)
	big := strings.Repeat("x", 24<<20)
	head := `{"model":"gpt-6-sol","stream":true,"input":[{"role":"system","content":"s"},{"role":"user","content":"`
	r := relayed(t, h, execRequest(TypeDevice, ProtocolResponses, head+big+`"}],"temperature":1,"instructions":""}`))
	doc := gjson.ParseBytes(r.GetBody())
	if doc.Get("input.0.type").Str != "message" || doc.Get("input.0.role").Str != "developer" || doc.Get("input.0.content.0.text").Str != "s" ||
		doc.Get("input.1.type").Str != "message" || len(doc.Get("input.1.content.0.text").Str) != len(big) ||
		doc.Get("instructions").Exists() || doc.Get("temperature").Exists() || doc.Get("store").Raw != "false" {
		t.Fatalf("large body rewrite failed (len %d)", len(r.GetBody()))
	}
}

// The client's x-codex-turn-state (manifest passHeaders, accountBoundHeaders)
// is forwarded authoritatively over HTTP when present, and explicitly cleared
// via RemoveHeader (empty authoritative entry) when absent (such as after
// failover to another account).
func TestInboundTurnStatePassed(t *testing.T) {
	h := startExecuting(t, DefaultEndpoints)
	in := execRequest(TypeDevice, ProtocolResponses, `{"model":"gpt-6-sol","input":"hello","client_metadata":{"x-codex-turn-state":"body-turn-bypass"}}`)
	in.InboundHeaders = maps.Clone(clientHeaders)
	in.InboundHeaders["X-Codex-Turn-State"] = "turn-1"
	r := relayed(t, h, in)
	if got := r.GetHeaders()["x-codex-turn-state"]; got != "turn-1" {
		t.Errorf("headers x-codex-turn-state = %q, want turn-1", got)
	}

	// On failover to another account, Core strips accountBoundHeaders from InboundHeaders,
	// and body.client_metadata["x-codex-turn-state"] MUST NOT bypass it into an HTTP header!
	delete(in.InboundHeaders, "X-Codex-Turn-State")
	r2 := relayed(t, h, in)
	if val, present := r2.GetHeaders()["x-codex-turn-state"]; !present || val != "" {
		t.Errorf("absent inbound x-codex-turn-state should be cleared via RemoveHeader even if present in body.client_metadata: present=%v val=%q", present, val)
	}
}
