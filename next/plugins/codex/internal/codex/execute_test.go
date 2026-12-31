package codex

import (
	"context"
	"encoding/base64"
	"errors"
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

var clientHeaders = map[string]string{
	"user-agent":         "codex-cli/0.180.0",
	"originator":         "codex_cli_rs",
	"session_id":         "client-session-1",
	"x-codex-turn-state": "ts-1",
}

type executeCase struct {
	name string
	in   *pluginv1.ExecuteRequest
}

func executeCases() []executeCase {
	var out []executeCase
	for _, typ := range accountTypes {
		metaCase := execRequest(typ, ProtocolResponses,
			`{"model":"gpt-6-sol","stream":true,"input":"hello","prompt_cache_key":"pck-1","client_metadata":{"session_id":"cli-sess","turn_id":"cli-turn"}}`)
		metaCase.InboundHeaders = maps.Clone(clientHeaders)
		out = append(out,
			executeCase{typ + "/http", execRequest(typ, ProtocolResponses,
				`{"model":"gpt-6-sol","stream":true,"input":"hello","temperature":0.2,"prompt_cache_key":"conv-1"}`)},
			executeCase{typ + "/http-codex-meta", metaCase},
		)
	}
	return out
}

func execRequest(typ, protocol, body string) *pluginv1.ExecuteRequest {
	return &pluginv1.ExecuteRequest{
		Meta: &pluginv1.RequestMeta{
			RequestId:          "req-trace-42",
			Protocol:           protocol,
			ClientProtocol:     "openai.chat",
			UpstreamEndpoint:   "responses",
			Model:              "gpt-6-sol",
			Stream:             protocol == ProtocolResponses,
			ApiKeyId:           7,
			UserId:             12,
			SessionFingerprint: "fp-sticky-01",
		},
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

func startExecuting(t *testing.T, hubBase string) *pluginsdktest.Harness {
	t.Helper()
	p := newTestPlugin(hubBase)
	saved := http.DefaultTransport
	http.DefaultTransport = failDial{t}
	t.Cleanup(func() { http.DefaultTransport = saved })
	return startPlugin(t, p)
}

func testSigV1(accountKey string, isProbe bool) string {
	return subhubclient.ComputeGatewaySigV1("codex-hub-gw-v1", defaultHubAdminKey, accountKey, isProbe)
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

func TestExecuteHTTPAndModelOverride(t *testing.T) {
	h := startExecuting(t, defaultHubURL)
	in := execRequest(TypeOAuth, ProtocolResponses,
		`{"model":"gpt-4o","stream":true,"input":"hello","prompt_cache_key":"conv-1"}`)
	in.Meta.Model = "gpt-5.3-codex"
	r := relayed(t, h, in)

	if r.GetMethod() != http.MethodPost || r.GetUrl() != defaultHubURL+"/v1/responses" || r.GetUpstreamModel() != "gpt-5.3-codex" {
		t.Fatalf("request = %s %s model=%s", r.GetMethod(), r.GetUrl(), r.GetUpstreamModel())
	}
	// Both signatures, so that a codex-hub that knows v1 alone keeps working; who calls is
	// authoritative, and "" removes a probe flag a client or an operator might add.
	if want := map[string]string{
		"authorization":       "Bearer cxh_ak_device_test_key",
		HeaderHubGatewaySig:   testSigV1("cxh_ak_device_test_key", false),
		HeaderHubGatewaySigV2: subhubclient.ComputeGatewaySigV2("codex-hub-gw-v2", defaultHubAdminKey, "cxh_ak_device_test_key", false, 12, 7),
		HeaderHubAPIKeyID:     "7",
		HeaderHubUserID:       "12",
		HeaderHubIsProbe:      "",
	}; !maps.Equal(r.GetHeaders(), want) {
		t.Fatalf("authoritative headers = %v, want %v", r.GetHeaders(), want)
	}
	dh := r.GetDefaultHeaders()
	if dh["content-type"] != "application/json" ||
		dh["accept"] != "text/event-stream" ||
		dh[HeaderHubRequestID] != "req-trace-42" ||
		dh[HeaderHubClientProtocol] != "openai.chat" ||
		dh[HeaderHubSessionFingerprint] != "fp-sticky-01" ||
		dh[HeaderHubUpstreamModel] != "gpt-5.3-codex" ||
		dh[HeaderHubEndpoint] != "responses" ||
		dh["x-codex-turn-state"] != "ts-1" ||
		dh["session_id"] != "client-session-1" {
		t.Fatalf("unexpected default headers: %v", dh)
	}
	if gjson.GetBytes(r.GetBody(), "model").Str != "gpt-5.3-codex" || !gjson.GetBytes(r.GetBody(), "stream").Bool() {
		t.Fatalf("model override failed: %s", r.GetBody())
	}

	// Single-hub plugin setting bare IP:Port hub_base_url normalizes to http://...
	pBare := newTestPlugin("198.51.100.10:18900")
	hBare := startPlugin(t, pBare)
	inCustom := proto.Clone(in).(*pluginv1.ExecuteRequest)
	inCustom.Account = account(TypeDevice, `{"account_api_key":"cxh_ak_custom_node"}`)
	rCustom := relayed(t, hBare, inCustom)
	if rCustom.GetUrl() != "http://198.51.100.10:18900/v1/responses" ||
		rCustom.GetHeaders()["authorization"] != "Bearer cxh_ak_custom_node" {
		t.Fatalf("plugin settings hub_base_url bare IP:Port normalization failed: url=%s headers=%v", rCustom.GetUrl(), rCustom.GetHeaders())
	}
}

func TestExecuteWebSocketWithWSInitHeader(t *testing.T) {
	h := startExecuting(t, defaultHubURL)
	bloatedWorkspaces := `{"/workspace":{"git":"` + strings.Repeat("w", 4096) + `"}}`
	bloatedNamespaces := `{"mcp":{"tools":["` + strings.Repeat("n", 4096) + `"]}}`
	turnMetaJSON := `{"turn_id":"t1","sandbox":"workspace-write","workspaces":` + bloatedWorkspaces + `,"tool_namespaces_info":` + bloatedNamespaces + `}`
	escapedTM, _ := gjson.Parse(`{}`).Value().(map[string]any)
	_ = escapedTM

	in := &pluginv1.ExecuteRequest{
		Meta: &pluginv1.RequestMeta{
			Protocol:           ProtocolResponsesWS,
			ClientProtocol:     ProtocolResponsesWS,
			UpstreamEndpoint:   "responses_websocket",
			Model:              "gpt-5.3-codex",
			ApiKeyId:           9,
			UserId:             3,
			SessionFingerprint: "ws-fp-99",
		},
		Account: account(TypeOAuth, deviceCreds),
		InboundHeaders: map[string]string{
			"x-claude-code-parent-agent-id": "agent-parent-7",
		},
		Body: []byte(`{
			"type":"response.create",
			"model":"gpt-4o-mini",
			"service_tier":"fast",
			"prompt_cache_key":"pck-ws-42",
			"previous_response_id":"resp_prev_1",
			"conversation_id":"conv-1",
			"conversation":"conv-obj-1",
			"user":"user-123",
			"metadata":{"user_id":"meta-u-9"},
			"generate":false,
			"reasoning":{"effort":"high"},
			"instructions":"You are an agent for Claude Code. Given the user's request, use Read.",
			"tools":[{"type":"function","name":"Read"}],
			"client_metadata":{"x-codex-turn-metadata":` + strconvQuote(turnMetaJSON) + `},
			"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hello ws world"}]}]
		}`),
	}
	r := relayed(t, h, in)
	if r.GetMethod() != http.MethodGet || r.GetUrl() != "wss://hub.codex.test/v1/responses" {
		t.Fatalf("ws upstream = %s %s", r.GetMethod(), r.GetUrl())
	}
	if r.GetDefaultHeaders()["x-claude-code-parent-agent-id"] != "agent-parent-7" {
		t.Fatalf("x-claude-code-parent-agent-id not forwarded: %v", r.GetDefaultHeaders())
	}
	if gjson.GetBytes(r.GetBody(), "model").Str != "gpt-5.3-codex" {
		t.Fatalf("ws turn body model was not rewritten: %s", r.GetBody())
	}
	wsInitB64 := r.GetDefaultHeaders()[HeaderHubWSInit]
	if wsInitB64 == "" || len(wsInitB64) > 3400 {
		t.Fatalf("unexpected %s header len=%d", HeaderHubWSInit, len(wsInitB64))
	}
	rawSeed, err := base64.RawURLEncoding.DecodeString(wsInitB64)
	if err != nil {
		t.Fatalf("decode ws-init: %v", err)
	}
	seedDoc := gjson.ParseBytes(rawSeed)
	if seedDoc.Get("type").Str != "response.create" ||
		seedDoc.Get("model").Str != "gpt-5.3-codex" ||
		seedDoc.Get("service_tier").Str != "fast" ||
		seedDoc.Get("prompt_cache_key").Str != "pck-ws-42" ||
		seedDoc.Get("previous_response_id").Str != "resp_prev_1" ||
		seedDoc.Get("conversation_id").Str != "conv-1" ||
		seedDoc.Get("conversation").Str != "conv-obj-1" ||
		seedDoc.Get("user").Str != "user-123" ||
		seedDoc.Get("metadata_user_id").Str != "meta-u-9" ||
		seedDoc.Get("generate").Raw != "false" ||
		seedDoc.Get("reasoning.effort").Str != "high" ||
		!seedDoc.Get("has_turn_input").Bool() ||
		seedDoc.Get("first_user_sample").Str != "hello ws world" ||
		!strings.Contains(seedDoc.Get("instructions_sample").Str, "Claude Code") ||
		!seedDoc.Get("claude_task_subagent").Bool() ||
		!seedDoc.Get("client_metadata").IsObject() {
		t.Fatalf("unexpected ws-init JSON: %s", rawSeed)
	}
	innerTM := gjson.Parse(seedDoc.Get("client_metadata.x-codex-turn-metadata").Str)
	if innerTM.Get("turn_id").Str != "t1" || innerTM.Get("workspaces").Exists() || innerTM.Get("tool_namespaces_info").Exists() {
		t.Fatalf("expected workspaces & tool_namespaces_info stripped from ws-init client_metadata: %s", rawSeed)
	}

	// Empty WS body (e.g. initial HTTP GET upgrade without body) MUST NOT emit X-Codex-Hub-WS-Init,
	// whereas non-text JSON object turn input gets deterministic __ws_body__:<sha256> digest sample!
	rEmpty := relayed(t, h, &pluginv1.ExecuteRequest{
		Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponsesWS, Model: "gpt-6-luna"},
		Account: account(TypeOAuth, deviceCreds),
		Body:    nil,
	})
	if gotInit := rEmpty.GetDefaultHeaders()[HeaderHubWSInit]; gotInit != "" {
		t.Fatalf("empty WS body must omit %s, got %q", HeaderHubWSInit, gotInit)
	}

	rToolOnly := relayed(t, h, &pluginv1.ExecuteRequest{
		Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponsesWS, Model: "gpt-6-luna"},
		Account: account(TypeOAuth, deviceCreds),
		Body:    []byte(`{"model":"gpt-6-luna","input":[{"type":"function_call_output","call_id":"call_1","output":"ok"}]}`),
	})
	toolSeed, _ := base64.RawURLEncoding.DecodeString(rToolOnly.GetDefaultHeaders()[HeaderHubWSInit])
	if !gjson.GetBytes(toolSeed, "has_turn_input").Bool() || !strings.HasPrefix(gjson.GetBytes(toolSeed, "first_user_sample").Str, "__ws_body__:") {
		t.Fatalf("expected __ws_body__:<sha256> fallback sample on tool-only WS input: %s", toolSeed)
	}

	// Lossless multi-turn WS-Init: leading_anchor_items, user_turn_texts skipping synthetic blocks
	// and stripping <system-reminder>, has_tools, metadata, and reasoning_effort!
	rLossless := relayed(t, h, &pluginv1.ExecuteRequest{
		Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponsesWS, Model: "gpt-6.3-astra"},
		Account: account(TypeOAuth, deviceCreds),
		Body: []byte(`{
			"model": "gpt-6.3-astra",
			"reasoning_effort": "xhigh",
			"metadata": {"user_id":"u1","session_id":"s1","conversation_id":"c1","thread_id":"th1","ignored":"x"},
			"tools": [{"type":"function","name":"Edit"}],
			"input": [
				{"role":"developer","content":"Anchor dev rule"},
				{"role":"system","content":[{"type":"input_text","text":"Anchor sys rule"}]},
				{"role":"user","content":"<environment_context>\n<cwd>/app</cwd>\n</environment_context>"},
				{"role":"user","content":"# AGENTS.md instructions for /app\n<INSTRUCTIONS>rules</INSTRUCTIONS>"},
				{"role":"user","content":"<permissions instructions>sandbox</permissions instructions>"},
				{"role":"user","content":"<collaboration_mode>default</collaboration_mode>"},
				{"role":"user","content":"<app-context>ide</app-context>"},
				{"role":"user","content":"<turn_aborted>aborted</turn_aborted>"},
				{"role":"user","content":"<subagent_notification>done</subagent_notification>"},
				{"role":"user","content":"<system-reminder>secret reminder</system-reminder>\nReal user turn 1"},
				{"role":"assistant","content":[{"type":"output_text","text":"ok"}]},
				{"role":"user","content":[{"type":"input_text","text":"<system-reminder>only reminder</system-reminder>"},{"type":"input_text","text":"Real user turn 2"}]}
			]
		}`),
	})
	losslessRaw, _ := base64.RawURLEncoding.DecodeString(rLossless.GetDefaultHeaders()[HeaderHubWSInit])
	ld := gjson.ParseBytes(losslessRaw)
	if ld.Get("reasoning_effort").Str != "xhigh" || !ld.Get("has_tools").Bool() ||
		ld.Get("metadata.session_id").Str != "s1" || ld.Get("metadata.conversation_id").Str != "c1" ||
		ld.Get("metadata.thread_id").Str != "th1" || ld.Get("metadata.ignored").Exists() ||
		len(ld.Get("leading_anchor_items").Array()) != 2 ||
		ld.Get("leading_anchor_items.0.role").Str != "developer" ||
		ld.Get("leading_anchor_items.1.role").Str != "system" ||
		len(ld.Get("user_turn_texts").Array()) != 2 ||
		ld.Get("user_turn_texts.0").Str != "Real user turn 1" ||
		ld.Get("user_turn_texts.1").Str != "Real user turn 2" ||
		ld.Get("first_user_sample").Str != "Real user turn 1" {
		t.Fatalf("lossless WS-Init extraction mismatch: %s", losslessRaw)
	}
}

func strconvQuote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

func TestExecuteImagesAndBuildTestRequest(t *testing.T) {
	p := newTestPlugin(defaultHubURL)
	h := startPlugin(t, p)

	genUp := relayed(t, h, &pluginv1.ExecuteRequest{
		Meta:    &pluginv1.RequestMeta{Protocol: ProtocolImages, UpstreamEndpoint: "images_generations", Model: "gpt-image-2", ApiKeyId: 7},
		Account: account(TypeDevice, deviceCreds),
		Body:    []byte(`{"model":"dall-e-3","prompt":"a green triangle","size":"1024x1024"}`),
	})
	if genUp.GetUrl() != defaultHubURL+"/v1/images/generations" ||
		gjson.GetBytes(genUp.GetBody(), "model").Str != "gpt-image-2" ||
		genUp.GetDefaultHeaders()["accept"] != "application/json" {
		t.Fatalf("images_generations mismatch: %s %s %v", genUp.GetUrl(), genUp.GetBody(), genUp.GetDefaultHeaders())
	}

	editUp := relayed(t, h, &pluginv1.ExecuteRequest{
		Meta:    &pluginv1.RequestMeta{Protocol: ProtocolImages, UpstreamEndpoint: "images_edits", Model: "gpt-image-2", Stream: true, ApiKeyId: 7},
		Account: account(TypeOAuth, deviceCreds),
		Body:    []byte(`{"model":"gpt-image-2","prompt":"add a hat","images":[{"image_url":"data:image/png;base64,Zm9v"}],"stream":true}`),
	})
	if editUp.GetUrl() != defaultHubURL+"/v1/images/edits" ||
		!gjson.GetBytes(editUp.GetBody(), "stream").Bool() ||
		editUp.GetDefaultHeaders()["accept"] != "text/event-stream" {
		t.Fatalf("images_edits stream mismatch: %s %s %v", editUp.GetUrl(), editUp.GetBody(), editUp.GetDefaultHeaders())
	}

	wantProbeSig := testSigV1("cxh_ak_device_test_key", true)
	wantProbeSigV2 := subhubclient.ComputeGatewaySigV2("codex-hub-gw-v2", defaultHubAdminKey, "cxh_ak_device_test_key", true, 0, 0)
	if wantProbeSig == testSigV1("cxh_ak_device_test_key", false) {
		t.Fatal("probe gateway sig must differ from dataplane gateway sig")
	}
	chatTest, err := p.BuildTestRequest(context.Background(), &pluginv1.BuildTestRequestRequest{
		Account: account(TypeOAuth, deviceCreds),
		Model:   "gpt-5.3-codex",
	})
	if err != nil || chatTest.GetUrl() != defaultHubURL+"/v1/responses" ||
		chatTest.GetHeaders()[HeaderHubIsProbe] != "1" ||
		chatTest.GetHeaders()[HeaderHubGatewaySig] != wantProbeSig ||
		chatTest.GetHeaders()[HeaderHubGatewaySigV2] != wantProbeSigV2 ||
		!gjson.Get(chatTest.GetBodyJson(), "stream").Bool() ||
		gjson.Get(chatTest.GetBodyJson(), "input").Str != DefaultTestPrompt {
		t.Fatalf("BuildTestRequest chat mismatch: %+v err=%v", chatTest, err)
	}

	defaultTest, err := p.BuildTestRequest(context.Background(), &pluginv1.BuildTestRequestRequest{
		Account: account(TypeOAuth, deviceCreds),
	})
	if err != nil || defaultTest.GetModel() != "gpt-6.3-astra" ||
		defaultTest.GetHeaders()[HeaderHubUpstreamModel] != "gpt-6.3-astra" ||
		gjson.Get(defaultTest.GetBodyJson(), "model").Str != "gpt-6.3-astra" ||
		gjson.Get(defaultTest.GetBodyJson(), "input").Str != "Reply with OK only." {
		t.Fatalf("BuildTestRequest default model/prompt mismatch: %+v err=%v", defaultTest, err)
	}

	imgTest, err := p.BuildTestRequest(context.Background(), &pluginv1.BuildTestRequestRequest{
		Account:   account(TypeOAuth, deviceCreds),
		Model:     "gpt-image-2",
		Protocols: []string{ProtocolImages},
	})
	if err != nil || imgTest.GetUrl() != defaultHubURL+"/v1/images/generations" ||
		imgTest.GetHeaders()[HeaderHubIsProbe] != "1" ||
		imgTest.GetHeaders()[HeaderHubGatewaySig] != wantProbeSig ||
		imgTest.GetUsageProtocol() != ProtocolImages ||
		gjson.Get(imgTest.GetBodyJson(), "quality").Str != "low" {
		t.Fatalf("BuildTestRequest image mismatch: %+v err=%v", imgTest, err)
	}

	// [S3-F1] When hub_api_key is unset, X-Codex-Hub-Gateway-Sig is omitted cleanly.
	pNoAdmin := newTestPlugin(defaultHubURL)
	stNoAdmin := *pNoAdmin.Settings()
	stNoAdmin.HubAPIKey = ""
	pNoAdmin.settings.Store(&stNoAdmin)
	upNoAdmin, err := pNoAdmin.BuildUpstream(context.Background(), execRequest(TypeOAuth, ProtocolResponses, `{"model":"gpt-6-sol","stream":true}`))
	if err != nil || upNoAdmin.GetHeaders()[HeaderHubGatewaySig] != "" {
		t.Fatalf("expected %s omitted without hub_api_key, got %v err=%v", HeaderHubGatewaySig, upNoAdmin.GetHeaders(), err)
	}
	testNoAdmin, err := pNoAdmin.BuildTestRequest(context.Background(), &pluginv1.BuildTestRequestRequest{Account: account(TypeOAuth, deviceCreds)})
	if err != nil || testNoAdmin.GetHeaders()[HeaderHubGatewaySig] != "" {
		t.Fatalf("expected %s omitted on BuildTestRequest without hub_api_key, got %v err=%v", HeaderHubGatewaySig, testNoAdmin.GetHeaders(), err)
	}
}

func TestExecuteErrorsAndLargeBody(t *testing.T) {
	h := startExecuting(t, defaultHubURL)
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
		{"no account_api_key", ProtocolResponses, account(TypeDevice, `{"email":"a@b.com"}`), `{}`, codes.FailedPrecondition},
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

	// Unconfigured hub_base_url returns FailedPrecondition.
	unconfigured := newTestPlugin("")
	hNoHub := startPlugin(t, unconfigured)
	exNoHub := hNoHub.Execute(context.Background(), execRequest(TypeOAuth, ProtocolResponses, `{"model":"gpt-6-sol","stream":true}`))
	if status.Code(exNoHub.Err) != codes.FailedPrecondition {
		t.Fatalf("expected FailedPrecondition when hub_base_url is empty, got %v", exNoHub.Err)
	}

	// 24 MiB body passes through zero-copy when model already matches.
	big := strings.Repeat("x", 24<<20)
	rawBig := `{"model":"gpt-6-sol","stream":true,"input":"` + big + `"}`
	rBig := relayed(t, h, execRequest(TypeDevice, ProtocolResponses, rawBig))
	if len(rBig.GetBody()) != len(rawBig) {
		t.Fatalf("large body length changed: got %d, want %d", len(rBig.GetBody()), len(rawBig))
	}
}

func TestWSInitHard2500ByteCapOnOversizedInputs(t *testing.T) {
	h := startExecuting(t, defaultHubURL)

	var inputItems []string
	for i := range 8 {
		devText := strings.Repeat("Developer anchor instruction \"quoted\" 汉字 ", 60)
		inputItems = append(inputItems, `{"type":"message","role":"developer","content":`+strconvQuote(devText)+`}`)
		_ = i
	}
	for i := range 10 {
		userText := strings.Repeat("User turn prompt \"escaped\" 🚀 ", 80)
		inputItems = append(inputItems, `{"type":"message","role":"user","content":[{"type":"input_text","text":`+strconvQuote(userText)+`}]}`)
		_ = i
	}

	huge4K := strings.Repeat("meta-val-\"x\"-", 340) // > 4KB
	turnMeta := `{"turn_id":"` + strings.Repeat("t", 600) + `","session_id":"` + strings.Repeat("s", 600) + `","sandbox":"workspace-write"}`
	body := `{
		"type": "response.create",
		"model": "gpt-6.3-astra",
		"service_tier": "` + strings.Repeat("priority-", 20) + `",
		"prompt_cache_key": "` + strings.Repeat("pck-", 300) + `",
		"previous_response_id": "` + strings.Repeat("resp_", 300) + `",
		"conversation_id": "` + strings.Repeat("conv_", 300) + `",
		"user": "` + strings.Repeat("usr_", 300) + `",
		"instructions": "` + strings.Repeat("You are an agent for Claude Code. ", 120) + `",
		"metadata": {
			"user_id": ` + strconvQuote(huge4K) + `,
			"session_id": ` + strconvQuote(huge4K) + `,
			"conversation_id": ` + strconvQuote(huge4K) + `,
			"thread_id": ` + strconvQuote(huge4K) + `
		},
		"client_metadata": {
			"x-codex-turn-metadata": ` + strconvQuote(turnMeta) + `,
			"extra_a": "` + strings.Repeat("a", 200) + `",
			"extra_b": "` + strings.Repeat("b", 200) + `"
		},
		"tools": [{"type":"function","name":"Read"}],
		"input": [` + strings.Join(inputItems, ",") + `]
	}`

	r := relayed(t, h, &pluginv1.ExecuteRequest{
		Meta: &pluginv1.RequestMeta{
			Protocol:         ProtocolResponsesWS,
			ClientProtocol:   ProtocolResponsesWS,
			UpstreamEndpoint: "responses_websocket",
			Model:            "gpt-6.3-astra",
		},
		Account: account(TypeOAuth, deviceCreds),
		Body:    []byte(body),
	})
	wsInitB64 := r.GetDefaultHeaders()[HeaderHubWSInit]
	if wsInitB64 == "" {
		t.Fatalf("missing %s header", HeaderHubWSInit)
	}
	rawSeed, err := base64.RawURLEncoding.DecodeString(wsInitB64)
	if err != nil {
		t.Fatalf("decode %s: %v", HeaderHubWSInit, err)
	}
	if len(rawSeed) > maxWSSeedJSONBytes {
		t.Fatalf("decoded WS-Init raw JSON = %d bytes, MUST be strictly <= %d bytes! raw=%s", len(rawSeed), maxWSSeedJSONBytes, rawSeed)
	}
	if !gjson.ValidBytes(rawSeed) {
		t.Fatalf("decoded WS-Init is not valid JSON: %s", rawSeed)
	}
	parsed := gjson.ParseBytes(rawSeed)
	if parsed.Get("type").Str != "response.create" ||
		parsed.Get("model").Str != "gpt-6.3-astra" ||
		!parsed.Get("has_turn_input").Bool() ||
		!parsed.Get("has_tools").Bool() ||
		!parsed.Get("claude_task_subagent").Bool() {
		t.Fatalf("unexpected trimmed WS-Init seed fields: %s", rawSeed)
	}

	// Worst-case JSON quote-expansion stress test (every character expands 2x-6x in JSON).
	quoteBomb := strings.Repeat("\"\x01\x02\\", 1024)
	bombRaw := encodeWSInitHeader([]byte(body), gjson.Parse(body), quoteBomb, nil)
	decodedBomb, err := base64.RawURLEncoding.DecodeString(bombRaw)
	if err != nil || len(decodedBomb) > maxWSSeedJSONBytes || !gjson.ValidBytes(decodedBomb) {
		t.Fatalf("quote-expansion stress WS-Init exceeded %d bytes: len=%d err=%v", maxWSSeedJSONBytes, len(decodedBomb), err)
	}
}

func TestExecuteSignsIsProbeForModelcheckAndOmitsForUserTraffic(t *testing.T) {
	h := startExecuting(t, defaultHubURL)
	const acctKey = "cxh_ak_device_test_key"

	probeCases := []struct {
		name  string
		proto string
		meta  *pluginv1.RequestMeta
	}{
		{
			name:  "modelcheck session_fingerprint prefix over HTTP",
			proto: ProtocolResponses,
			meta: &pluginv1.RequestMeta{
				RequestId:          "req-mc-1",
				Protocol:           ProtocolResponses,
				UpstreamEndpoint:   "responses",
				Model:              "gpt-6.3-astra",
				Stream:             true,
				SessionFingerprint: "probe-modelcheck-run-42",
			},
		},
		{
			name:  "system probe request_id prefix with zero caller IDs over WS",
			proto: ProtocolResponsesWS,
			meta: &pluginv1.RequestMeta{
				RequestId:        "probe-ws-99",
				Protocol:         ProtocolResponsesWS,
				UpstreamEndpoint: "responses_websocket",
				Model:            "gpt-6.3-astra",
				UserId:           0,
				ApiKeyId:         0,
			},
		},
		{
			name:  "probe session_fingerprint over images",
			proto: ProtocolImages,
			meta: &pluginv1.RequestMeta{
				RequestId:          "req-img-probe",
				Protocol:           ProtocolImages,
				UpstreamEndpoint:   "images_generations",
				Model:              "gpt-image-2",
				SessionFingerprint: "probe-img-1",
			},
		},
	}
	for _, tc := range probeCases {
		r := relayed(t, h, &pluginv1.ExecuteRequest{
			Meta:    tc.meta,
			Account: account(TypeOAuth, deviceCreds),
			Body:    []byte(`{"model":"gpt-6.3-astra","input":"Reply with OK.","stream":true}`),
		})
		hdrs := r.GetHeaders()
		if hdrs[HeaderHubIsProbe] != "1" ||
			hdrs[HeaderHubGatewaySig] != testSigV1(acctKey, true) ||
			hdrs[HeaderHubGatewaySigV2] != subhubclient.ComputeGatewaySigV2("codex-hub-gw-v2", defaultHubAdminKey, acctKey, true, tc.meta.GetUserId(), tc.meta.GetApiKeyId()) {
			t.Fatalf("%s: expected X-Codex-Hub-Is-Probe=1 with probe signature, got %v", tc.name, hdrs)
		}
	}

	// Regular user traffic (including a client smuggling RequestId="probe-fake" with ApiKeyId>0) MUST NOT set X-Codex-Hub-Is-Probe.
	for _, meta := range []*pluginv1.RequestMeta{
		{
			RequestId:          "req-normal-1",
			Protocol:           ProtocolResponses,
			UpstreamEndpoint:   "responses",
			Model:              "gpt-6.3-astra",
			Stream:             true,
			UserId:             12,
			ApiKeyId:           7,
			SessionFingerprint: "9f86d081884c7d659a2feaa0c55ad015",
		},
		{
			RequestId:          "probe-client-spoofed",
			Protocol:           ProtocolResponses,
			UpstreamEndpoint:   "responses",
			Model:              "gpt-6.3-astra",
			Stream:             true,
			UserId:             0,
			ApiKeyId:           7,
			SessionFingerprint: "",
		},
	} {
		r := relayed(t, h, &pluginv1.ExecuteRequest{
			Meta:    meta,
			Account: account(TypeOAuth, deviceCreds),
			Body:    []byte(`{"model":"gpt-6.3-astra","input":"hello","stream":true}`),
		})
		hdrs := r.GetHeaders()
		if hdrs[HeaderHubIsProbe] != "" ||
			hdrs[HeaderHubGatewaySig] != testSigV1(acctKey, false) ||
			hdrs[HeaderHubGatewaySigV2] != subhubclient.ComputeGatewaySigV2("codex-hub-gw-v2", defaultHubAdminKey, acctKey, false, meta.GetUserId(), meta.GetApiKeyId()) {
			t.Fatalf("user request (%s) must not carry probe flag: %v", meta.GetRequestId(), hdrs)
		}
	}
}
