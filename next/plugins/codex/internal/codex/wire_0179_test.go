package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/bgtelemetry"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/simstate"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// findDuplicateJSONKey scans raw JSON tokens to assert that no object at any
// nesting depth contains duplicate member keys.
func findDuplicateJSONKey(t *testing.T, raw []byte) string {
	t.Helper()
	if !json.Valid(raw) {
		t.Fatalf("invalid JSON output: %s", raw)
	}
	type frame struct {
		keys    map[string]bool
		path    string
		wantKey bool
	}
	var stack []*frame
	curPath := ""
	dec := json.NewDecoder(bytes.NewReader(raw))
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return ""
		}
		if err != nil {
			t.Fatalf("decode JSON token: %v", err)
		}
		var top *frame
		if len(stack) > 0 {
			top = stack[len(stack)-1]
		}
		if key, ok := tok.(string); ok && top != nil && top.wantKey {
			if top.keys[key] {
				return strings.TrimPrefix(top.path+"."+key, ".")
			}
			top.keys[key] = true
			top.wantKey = false
			curPath = top.path + "." + key
			continue
		}
		switch tok {
		case json.Delim('{'):
			stack = append(stack, &frame{keys: map[string]bool{}, path: curPath, wantKey: true})
			continue
		case json.Delim('['):
			stack = append(stack, nil)
			continue
		case json.Delim('}'), json.Delim(']'):
			stack = stack[:len(stack)-1]
		}
		if len(stack) > 0 && stack[len(stack)-1] != nil {
			stack[len(stack)-1].wantKey = true
			curPath = stack[len(stack)-1].path
		}
	}
}

func assertNoDuplicateKeys(t *testing.T, label string, raw []byte) {
	t.Helper()
	if dup := findDuplicateJSONKey(t, raw); dup != "" {
		t.Fatalf("%s emitted duplicate JSON key at %q: %s", label, dup, raw)
	}
}

func TestWire0179FullOfficialCodexTUIRequestAndCaseAPassthrough(t *testing.T) {
	p := newTestPlugin(testEndpoints("https://chatgpt.com"))
	cred := credentials{
		AccessToken:      "at-acct-1",
		ChatGPTAccountID: "acct-1",
		InstallationID:   "44444444-4444-4444-8444-444444444444",
	}

	const (
		thrID     = "019ab740-0000-7111-8222-333344445555"
		histTurn1 = "019ab740-0100-7111-8222-333344445555"
		curTurn2  = "019ab740-0500-7111-8222-333344445555"
		msgIn1    = "msg_input_019ab740-0101-7111-8222-333344445555"
		fcoID1    = "fco_019ab740-0150-7111-8222-333344445555"
		msgIn2    = "msg_input_019ab740-0501-7111-8222-333344445555"
		baseInstr = "You are Codex, a coding agent based on GPT-5."
	)
	baseMsgID := "msg_" + threadContentUUIDv5(thrID, []byte(baseInstr))

	inbound := map[string]string{
		"user-agent":                             "codex-tui/0.177.3 (Linux; x86_64) kitty",
		"originator":                             "custom-client",
		"session-id":                             thrID,
		"thread-id":                              thrID,
		"x-codex-window-id":                      thrID + ":1",
		"x-codex-installation-id":                "99999999-9999-4999-8999-999999999999",
		"x-openai-internal-codex-responses-lite": "true",
		"traceparent":                            "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
		"tracestate":                             "vendor=trace",
	}

	reqBody := []byte(`{
		"model": "gpt-6-sol",
		"stream": true,
		"reasoning": {"effort": "medium", "summary": "auto", "context": "all_turns"},
		"prompt_cache_key": "` + thrID + `",
		"request_country": "US",
		"input": [
			{
				"id": "` + baseMsgID + `",
				"type": "message",
				"role": "developer",
				"content": [{"type": "input_text", "text": "` + baseInstr + `"}],
				"internal_chat_message_metadata_passthrough": {
					"content_item_kinds": ["model.base_instructions"],
					"content_item_metadata": [{"provenance": {"type": "harness", "hook": false}}]
				}
			},
			{
				"id": "` + msgIn1 + `",
				"type": "message",
				"role": "user",
				"content": [{"type": "input_text", "text": "inspect repo"}],
				"internal_chat_message_metadata_passthrough": {
					"turn_id": "` + histTurn1 + `",
					"create_time": 1764011100.257,
					"content_item_kinds": ["user.text"],
					"content_item_metadata": [{"provenance": {"type": "user"}}]
				}
			},
			{
				"id": "fc_srv_01",
				"type": "function_call",
				"call_id": "call_1",
				"name": "shell",
				"arguments": "{}"
			},
			{
				"id": "` + fcoID1 + `",
				"type": "function_call_output",
				"call_id": "call_1",
				"output": "clean",
				"internal_chat_message_metadata_passthrough": {
					"turn_id": "` + histTurn1 + `",
					"create_time": 1764011100.336
				}
			},
			{
				"id": "` + msgIn2 + `",
				"type": "message",
				"role": "user",
				"content": [{"type": "input_text", "text": "ship it"}],
				"internal_chat_message_metadata_passthrough": {
					"turn_id": "` + curTurn2 + `",
					"create_time": 1764011101.281,
					"content_item_kinds": ["user.text"],
					"content_item_metadata": [{"provenance": {"type": "user"}}]
				}
			}
		],
		"client_metadata": {
			"x-codex-installation-id": "99999999-9999-4999-8999-999999999999",
			"originator": "custom-client",
			"session_id": "` + thrID + `",
			"thread_id": "` + thrID + `",
			"turn_id": "` + curTurn2 + `",
			"root_turn_id": "` + curTurn2 + `",
			"x-codex-window-id": "` + thrID + `:1",
			"traceparent": "00-1111",
			"tracestate": "ts=1",
			"ws_request_header_traceparent": "00-2222",
			"ws_request_header_tracestate": "ts=2",
			"ws_request_header_oai_client_session": "sess-secret",
			"x-codex-turn-metadata": "{\"installation_id\":\"99999999-9999-4999-8999-999999999999\",\"session_id\":\"` + thrID + `\",\"thread_id\":\"` + thrID + `\",\"turn_id\":\"` + curTurn2 + `\",\"root_turn_id\":\"` + curTurn2 + `\",\"window_id\":\"` + thrID + `:1\",\"window_number\":1,\"request_kind\":\"turn\",\"codex_version\":\"0.177.3\",\"workspaces\":{\"/Users/alice/secret\":{}},\"tool_namespaces_info\":{\"functions\":{\"tools\":{}}},\"sampling_request_id\":\"sr_0180\",\"predecessor_response_ids\":[\"resp_1\"]}"
		}
	}`)

	hdrs, out, err := p.buildResponsesPayloadForClient(cred, 10, 5, ProtocolResponses, inbound, reqBody, true)
	if err != nil {
		t.Fatal(err)
	}
	assertNoDuplicateKeys(t, "official TUI 0.179.0 request", out)

	// Mandatory client identity fields replaced; valid canonical UUIDv7s preserved verbatim on same account.
	if hdrs["x-codex-installation-id"] != cred.InstallationID ||
		hdrs["user-agent"] != UserAgent ||
		hdrs["originator"] != Originator ||
		hdrs["version"] != "0.179.0" ||
		hdrs["thread-id"] != thrID ||
		hdrs["session-id"] != thrID ||
		hdrs["x-codex-window-id"] != thrID+":1" {
		t.Fatalf("unexpected headers: %v", hdrs)
	}

	g := gjson.ParseBytes(out)
	cm := g.Get("client_metadata")
	if cm.Get("x-codex-installation-id").Str != cred.InstallationID ||
		cm.Get("originator").Str != Originator ||
		cm.Get("thread_id").Str != thrID ||
		cm.Get("session_id").Str != thrID ||
		cm.Get("turn_id").Str != curTurn2 ||
		cm.Get("root_turn_id").Str != curTurn2 {
		t.Fatalf("client_metadata mismatch: %s", cm.Raw)
	}
	for _, stripped := range []string{
		"traceparent", "tracestate",
		"ws_request_header_traceparent", "ws_request_header_tracestate",
		"ws_request_header_oai_client_session",
	} {
		if cm.Get(stripped).Exists() {
			t.Fatalf("client_metadata leaked %s: %s", stripped, cm.Raw)
		}
	}

	bodyTM := gjson.Parse(cm.Get("x-codex-turn-metadata").Str)
	hdrTM := gjson.Parse(hdrs["x-codex-turn-metadata"])
	assertNoDuplicateKeys(t, "body turn_metadata", []byte(bodyTM.Raw))
	assertNoDuplicateKeys(t, "header turn_metadata", []byte(hdrTM.Raw))
	for _, forbidden := range []string{"workspaces", "codex_version", "sampling_request_id", "predecessor_response_ids"} {
		if bodyTM.Get(forbidden).Exists() || hdrTM.Get(forbidden).Exists() {
			t.Fatalf("turn_metadata leaked forbidden field %q: body=%s hdr=%s", forbidden, bodyTM.Raw, hdrTM.Raw)
		}
	}
	// Downstream tool_namespaces_info is unconditionally discarded; with no additional_tools in reqBody, both body and header omit it.
	if bodyTM.Get("tool_namespaces_info").Exists() || hdrTM.Get("tool_namespaces_info").Exists() {
		t.Fatalf("fake downstream tool_namespaces_info without additional_tools must be omitted: body=%s hdr=%s", bodyTM.Raw, hdrTM.Raw)
	}

	// Geolocation request_country is unconditionally stripped so it never contradicts account proxy egress IP.
	if g.Get("request_country").Exists() {
		t.Fatalf("request_country must be unconditionally stripped, got %s", g.Get("request_country").Raw)
	}

	// Case A: historical turn_id on input[1] and input[3] MUST stay histTurn1 (never overwritten with curTurn2!),
	// and server function_call input[2] MUST NOT gain a passthrough key.
	if g.Get("input.0.id").Str != baseMsgID ||
		g.Get("input.1.id").Str != msgIn1 ||
		g.Get("input.3.id").Str != fcoID1 ||
		g.Get("input.4.id").Str != msgIn2 {
		t.Fatalf("canonical item IDs altered on same account: %s", g.Get("input").Raw)
	}
	if g.Get("input.1.internal_chat_message_metadata_passthrough.turn_id").Str != histTurn1 ||
		g.Get("input.3.internal_chat_message_metadata_passthrough.turn_id").Str != histTurn1 ||
		g.Get("input.4.internal_chat_message_metadata_passthrough.turn_id").Str != curTurn2 {
		t.Fatalf("historical passthrough.turn_id overwritten: in1=%q in3=%q in4=%q",
			g.Get("input.1.internal_chat_message_metadata_passthrough.turn_id").Str,
			g.Get("input.3.internal_chat_message_metadata_passthrough.turn_id").Str,
			g.Get("input.4.internal_chat_message_metadata_passthrough.turn_id").Str)
	}
	if g.Get("input.2.internal_chat_message_metadata_passthrough").Exists() {
		t.Fatalf("server function_call must not receive passthrough: %s", g.Get("input.2").Raw)
	}
}

func TestWire0179RelayNonStandardAndChatNonRLitePassthrough(t *testing.T) {
	p := newTestPlugin(testEndpoints("https://chatgpt.com"))
	cred := credentials{
		AccessToken:      "at-acct-1",
		ChatGPTAccountID: "acct-1",
		InstallationID:   "55555555-5555-4555-8555-555555555555",
	}

	// 1. Bare /v1/chat/completions converted request with non-RLite model `gpt-5.5`,
	//    base instructions ("You are Codex..."), developer instructions, `<environment_context>`,
	//    multi-part user message (text + image), server replay items, and all 5 tool output types.
	chatNonRLite := []byte(`{
		"model": "gpt-5.5",
		"instructions": "Follow repository style strictly.",
		"prompt_cache_key": "chatcmpl-non-uuid-key",
		"request_country": "usa-invalid",
		"input": [
			{
				"id": "msg_fake_dev",
				"type": "message",
				"role": "system",
				"content": "You are Codex, an assistant."
			},
			{
				"id": "msg_01XYZ",
				"type": "message",
				"role": "user",
				"content": [
					{"type": "input_text", "text": "<environment_context>\n<cwd>/app</cwd>\n</environment_context>"},
					{"type": "input_text", "text": "Look at this screenshot"},
					{"type": "input_image", "image_url": "https://example.com/a.png"}
				]
			},
			{
				"id": "rs_fake",
				"type": "reasoning",
				"summary": [{"type": "summary_text", "text": "thinking"}]
			},
			{
				"id": "msg_asst_1",
				"type": "message",
				"role": "assistant",
				"content": [{"type": "output_text", "text": "Running tools"}]
			},
			{
				"id": "ws_01",
				"type": "web_search_call",
				"status": "completed"
			},
			{
				"id": "fc_01",
				"type": "function_call",
				"call_id": "c_fn",
				"name": "fn1",
				"arguments": "{}"
			},
			{
				"id": "item_fake_fco",
				"type": "function_call_output",
				"call_id": "c_fn",
				"output": "out1"
			},
			{
				"type": "custom_tool_call_output",
				"call_id": "c_ct",
				"output": "out2"
			},
			{
				"type": "mcp_tool_call_output",
				"call_id": "c_mcp",
				"output": "out3"
			},
			{
				"type": "local_shell_call_output",
				"call_id": "c_sh",
				"output": "out4"
			},
			{
				"type": "tool_search_output",
				"call_id": "c_ts",
				"output": "out5"
			},
			{
				"id": "msg_existing_rlite",
				"type": "message",
				"role": "user",
				"content": [{"type": "input_text", "text": "Follow up with stale RLite metadata"}],
				"internal_chat_message_metadata_passthrough": {
					"turn_id": "non-uuid-turn",
					"create_time": 1800000000.5,
					"content_item_kinds": ["user.text"],
					"content_item_metadata": [{"provenance": {"type": "user"}}]
				}
			}
		],
		"client_metadata": {
			"thread_id": "chatcmpl-123",
			"x-codex-turn-metadata": "{\"tool_namespaces_info\":{\"functions\":{\"tools\":{}}}}"
		}
	}`)

	hdrs, out1, err := p.buildResponsesPayloadForClient(cred, 10, 5, ProtocolChat, nil, chatNonRLite, true)
	if err != nil {
		t.Fatal(err)
	}
	_, out2, err := p.buildResponsesPayloadForClient(cred, 10, 5, ProtocolChat, nil, chatNonRLite, true)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out1, out2) {
		t.Fatalf("non-deterministic output across identical runs:\n1=%s\n2=%s", out1, out2)
	}
	assertNoDuplicateKeys(t, "chat non-RLite gpt-5.5", out1)

	if hdrs["x-openai-internal-codex-responses-lite"] != "" {
		t.Fatalf("gpt-5.5 must not enable responses-lite: %v", hdrs)
	}
	if _, ok := canonicalUUIDv7(hdrs["thread-id"]); !ok {
		t.Fatalf("non-standard thread_id chatcmpl-123 was not mapped to canonical UUIDv7: %q", hdrs["thread-id"])
	}

	g := gjson.ParseBytes(out1)
	if g.Get("request_country").Exists() {
		t.Fatalf("invalid request_country must be omitted: %s", g.Get("request_country").Raw)
	}
	if _, ok := canonicalUUIDv7(g.Get("prompt_cache_key").Str); !ok {
		t.Fatalf("non-UUID prompt_cache_key must be mapped to UUIDv7: %q", g.Get("prompt_cache_key").Str)
	}
	// tool_namespaces_info MUST be stripped from Body TM as well when !responsesLite!
	bodyTM := gjson.Parse(g.Get("client_metadata.x-codex-turn-metadata").Str)
	if bodyTM.Get("tool_namespaces_info").Exists() {
		t.Fatalf("tool_namespaces_info must not exist when !responsesLite: %s", bodyTM.Raw)
	}

	// input[0] is promoted non-official custom top-level `instructions` -> `generic.developer_instructions`
	// (msg_<uuidv5>, NO turn_id, NO create_time, NO content_item_metadata on !RLite), while official
	// "You are Codex..." top-level `instructions` classifies as `model.base_instructions`.
	pt0 := g.Get("input.0.internal_chat_message_metadata_passthrough")
	if pt0.Get("turn_id").Exists() || pt0.Get("create_time").Exists() ||
		pt0.Get("content_item_kinds").Raw != `["generic.developer_instructions"]` ||
		pt0.Get("content_item_metadata").Exists() {
		t.Fatalf("input[0] promoted custom instructions passthrough wrong on !RLite: %s", pt0.Raw)
	}
	_, outOfficialBase, err := p.buildResponsesPayload(cred, 10, 5, []byte(`{"model":"gpt-6-sol","instructions":"You are Codex, an AI coding agent.","input":"hi"}`))
	if err != nil {
		t.Fatal(err)
	}
	ptBase := gjson.GetBytes(outOfficialBase, "input.0.internal_chat_message_metadata_passthrough")
	if ptBase.Get("content_item_kinds").Raw != `["model.base_instructions"]` ||
		ptBase.Get("content_item_metadata.0.provenance.type").Str != "harness" {
		t.Fatalf("official Codex base instructions passthrough wrong: %s", ptBase.Raw)
	}

	// input[1] is historical `system` message inside `input[]` -> `msg_<uuidv7>` + `turn_id` + `create_time` +
	// `generic.developer_instructions` (never guessed from `"You are Codex"`, NO content_item_metadata on !RLite).
	if _, ver, ok := parseUUIDBytes(strings.TrimPrefix(g.Get("input.1.id").Str, "msg_")); !ok || ver != 7 {
		t.Fatalf("input[1] historical developer id = %q, want msg_<uuidv7>", g.Get("input.1.id").Str)
	}
	pt1 := g.Get("input.1.internal_chat_message_metadata_passthrough")
	if pt1.Get("turn_id").Str == "" || pt1.Get("create_time").Type != gjson.Number ||
		pt1.Get("content_item_kinds").Raw != `["generic.developer_instructions"]` ||
		pt1.Get("content_item_metadata").Exists() {
		t.Fatalf("input[1] historical developer passthrough wrong on !RLite: %s", pt1.Raw)
	}

	// input[2] is 3-part user message -> kinds ["environments.environment_context","user.text","user.image"], NO content_item_metadata on !RLite.
	pt2 := g.Get("input.2.internal_chat_message_metadata_passthrough")
	if pt2.Get("turn_id").Str == "" || pt2.Get("create_time").Type != gjson.Number ||
		pt2.Get("content_item_kinds").Raw != `["environments.environment_context","user.text","user.image"]` ||
		pt2.Get("content_item_metadata").Exists() {
		t.Fatalf("input[2] user message passthrough wrong on !RLite: %s", pt2.Raw)
	}

	// input[3..6] are server replay items (reasoning, assistant, web_search_call, function_call): NONE may have passthrough!
	for _, srvIdx := range []string{"3", "4", "5", "6"} {
		if g.Get("input." + srvIdx + ".internal_chat_message_metadata_passthrough").Exists() {
			t.Fatalf("server replay item input[%s] must not have passthrough: %s", srvIdx, g.Get("input."+srvIdx).Raw)
		}
	}

	// input[7..11] are the 5 tool output types: ONLY {"turn_id", "create_time"}, NO content_item_kinds or content_item_metadata!
	wantPrefixes := []string{"fco_", "ctco_", "mtco_", "lsco_", "tso_"}
	for off, pfx := range wantPrefixes {
		path := "input." + itoa(7+off)
		id := g.Get(path + ".id").Str
		if !strings.HasPrefix(id, pfx) {
			t.Fatalf("%s.id = %q, want prefix %s", path, id, pfx)
		}
		if _, ok := canonicalUUIDv7(strings.TrimPrefix(id, pfx)); !ok {
			t.Fatalf("%s.id = %q does not carry canonical UUIDv7", path, id)
		}
		pt := g.Get(path + ".internal_chat_message_metadata_passthrough")
		if pt.Get("turn_id").Str == "" || pt.Get("create_time").Type != gjson.Number ||
			pt.Get("content_item_kinds").Exists() || pt.Get("content_item_metadata").Exists() {
			t.Fatalf("%s tool output passthrough must only have turn_id & create_time: %s", path, pt.Raw)
		}
	}

	// input[12] Case A on !responsesLite: strips `content_item_metadata` and salts non-UUID `turn_id` into UUIDv7!
	pt12 := g.Get("input.12.internal_chat_message_metadata_passthrough")
	if pt12.Get("content_item_metadata").Exists() {
		t.Fatalf("Case A must strip content_item_metadata when !responsesLite: %s", pt12.Raw)
	}
	if _, ok := canonicalUUIDv7(pt12.Get("turn_id").Str); !ok {
		t.Fatalf("Case A non-UUID turn_id not mapped to UUIDv7: %s", pt12.Raw)
	}

	// 2. Verify explicit `"request_country": null` and missing `request_country` are both unconditionally stripped.
	_, outNullRC, err := p.buildResponsesPayload(cred, 10, 5, []byte(`{"model":"gpt-6-sol","input":"hi","request_country":null}`))
	if err != nil {
		t.Fatal(err)
	}
	assertNoDuplicateKeys(t, "explicit null request_country", outNullRC)
	if rc := gjson.GetBytes(outNullRC, "request_country"); rc.Exists() {
		t.Fatalf("explicit request_country:null must be stripped, got %v in %s", rc, outNullRC)
	}
	_, outOmittedRC, err := p.buildResponsesPayload(cred, 10, 5, []byte(`{"model":"gpt-6-sol","input":"hi"}`))
	if err != nil {
		t.Fatal(err)
	}
	if gjson.GetBytes(outOmittedRC, "request_country").Exists() {
		t.Fatalf("default request_country must be omitted: %s", outOmittedRC)
	}

	// Verify RLite user message DOES synthesize content_item_metadata 1:1 with content_item_kinds.
	gRLite := gjson.ParseBytes(outOmittedRC)
	ptRLite := gRLite.Get("input.0.internal_chat_message_metadata_passthrough")
	if ptRLite.Get("content_item_kinds").Raw != `["user.text"]` ||
		ptRLite.Get("content_item_metadata").Raw != `[{"provenance":{"type":"user"}}]` {
		t.Fatalf("RLite user passthrough mismatch: %s", ptRLite.Raw)
	}
}

func TestWire0179TelemetrySettingAndCompactionMetadata(t *testing.T) {
	p := newTestPlugin(testEndpoints("https://chatgpt.com"))
	cred := credentials{AccessToken: "at-1", ChatGPTAccountID: "acct-1", InstallationID: "11111111-1111-4111-8111-111111111111"}

	reqWithAnalyticsTrue := []byte(`{
		"model": "gpt-6-sol",
		"input": "hello",
		"client_metadata": {
			"x-codex-turn-metadata": "{\"analytics_enabled\":true,\"request_kind\":\"turn\"}"
		}
	}`)

	// Default (`{}` without telemetry_enabled): analytics_enabled stays true.
	if err := p.Configure(context.Background(), pluginsdk.Config{JSON: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	hOn, _, err := p.buildResponsesPayload(cred, 1, 1, reqWithAnalyticsTrue)
	if err != nil {
		t.Fatal(err)
	}
	if !gjson.Get(hOn["x-codex-turn-metadata"], "analytics_enabled").Bool() {
		t.Fatalf("default telemetry_enabled must emit analytics_enabled:true, got %s", hOn["x-codex-turn-metadata"])
	}

	// Explicit `telemetry_enabled: false`: forces analytics_enabled: false even if client sent true!
	if err := p.Configure(context.Background(), pluginsdk.Config{JSON: []byte(`{"telemetry_enabled":false}`)}); err != nil {
		t.Fatal(err)
	}
	hOff, bOff, err := p.buildResponsesPayload(cred, 1, 1, reqWithAnalyticsTrue)
	if err != nil {
		t.Fatal(err)
	}
	hdrAnalytics := gjson.Get(hOff["x-codex-turn-metadata"], "analytics_enabled")
	bodyAnalytics := gjson.Get(gjson.GetBytes(bOff, "client_metadata.x-codex-turn-metadata").Str, "analytics_enabled")
	if !hdrAnalytics.Exists() || hdrAnalytics.Bool() || !bodyAnalytics.Exists() || bodyAnalytics.Bool() {
		t.Fatalf("telemetry_enabled:false must force analytics_enabled:false, hdr=%s body=%s",
			hOff["x-codex-turn-metadata"], gjson.GetBytes(bOff, "client_metadata.x-codex-turn-metadata").Str)
	}

	// Compaction request omits synthesized model/reasoning_effort in x-codex-turn-metadata.
	compactReq := []byte(`{
		"model": "gpt-6-sol",
		"input": [{"type": "compaction_trigger"}],
		"client_metadata": {
			"x-codex-turn-metadata": "{\"request_kind\":\"compaction\"}"
		}
	}`)
	hCmp, bCmp, err := p.buildResponsesPayload(cred, 1, 1, compactReq)
	if err != nil {
		t.Fatal(err)
	}
	cmpTM := gjson.Parse(hCmp["x-codex-turn-metadata"])
	if cmpTM.Get("model").Exists() || cmpTM.Get("reasoning_effort").Exists() {
		t.Fatalf("compaction turn_metadata must not synthesize model/reasoning_effort: %s", cmpTM.Raw)
	}
	if gjson.GetBytes(bCmp, "input.0.internal_chat_message_metadata_passthrough").Exists() {
		t.Fatalf("compaction_trigger must not receive passthrough: %s", bCmp)
	}
}

func TestSimulatorPluginLifecycleAndEndToEndIntegration(t *testing.T) {
	t.Setenv("SUB2API_PLUGIN_BIN_DIR", "")
	t.Setenv("SUB2API_CODEX_CLI", "")

	const restoredFernet = "gAAAAABn9x0y1z2a3b4c5d6e7f8g9h0i1j2k3l4m5n6o7p8q9r0s1t2u3v4w5x6y7z8A9B0C1D2E3F4G=="
	const sharedClientThread = "019ab740-0000-7111-8222-333344445555"

	p := newTestPlugin(DefaultEndpoints)
	h := startPlugin(t, p)
	h.Configure(map[string]any{"telemetry_enabled": true}, nil)

	accOwner := account(TypeOAuth, `{"access_token":"at-owner","chatgpt_account_id":"acct-owner","installation_id":"11111111-1e60-4600-a1fa-60a6bfea118e"}`)
	accOwner.Id = 6
	acc := account(TypeOAuth, `{"access_token":"at-hook","chatgpt_account_id":"acct-hook","installation_id":"489dac31-1e60-4600-a1fa-60a6bfea118e"}`)
	acc.Id = 7

	// 1. Account 6 claims sharedClientThread; Account 7 cross-account failover salts it,
	//    while wire observations populate cookies, sticky x-codex-turn-state, and reasoning cache.
	_, err := p.BuildUpstream(context.Background(), &pluginv1.ExecuteRequest{
		Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponses, Model: "gpt-6-sol", Stream: true, ApiKeyId: 9},
		Account: accOwner,
		Body:    []byte(`{"model":"gpt-6-sol","input":"claim thread","client_metadata":{"thread_id":"` + sharedClientThread + `"}}`),
	})
	if err != nil {
		t.Fatal(err)
	}

	upSeed, err := p.BuildUpstream(context.Background(), &pluginv1.ExecuteRequest{
		Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponses, Model: "gpt-6-sol", Stream: true, ApiKeyId: 9},
		Account: acc,
		Body: []byte(`{
			"model": "gpt-6-sol",
			"input": [{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "hello"}]}],
			"client_metadata": {"thread_id": "` + sharedClientThread + `"}
		}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	saltedThr := upSeed.GetHeaders()["thread-id"]
	saltedTurn := gjson.GetBytes(upSeed.GetBody(), "client_metadata.turn_id").Str
	if saltedThr == "" || saltedThr == sharedClientThread {
		t.Fatalf("cross-account failover did not salt thread-id: %v", upSeed.GetHeaders())
	}
	for _, retired := range []string{"x-sub2api-codex-pool-size", "x-sub2api-codex-wham-ua"} {
		if _, has := upSeed.GetHeaders()[retired]; has {
			t.Fatalf("retired helper header %s must not be emitted: %v", retired, upSeed.GetHeaders())
		}
	}

	hdrObs, _ := json.Marshal(bgtelemetry.BridgeWireObservation{
		Kind:      bgtelemetry.ObsKindHeaders,
		Transport: "http",
		URL:       "https://chatgpt.com/backend-api/codex/responses",
		Status:    200,
		AccountID: acc.GetId(),
		ProxyFP:   "direct",
		ThreadID:  saltedThr,
		TurnID:    saltedTurn,
		TurnState: "replayed-ts-42",
		SetCookies: []string{
			"__cf_bm=cf_bm_tok; Path=/; Secure; HttpOnly",
		},
	})
	doneObs, _ := json.Marshal(bgtelemetry.BridgeWireObservation{
		Kind:            bgtelemetry.ObsKindTurnDone,
		Transport:       "http",
		Status:          200,
		AccountID:       acc.GetId(),
		ProxyFP:         "direct",
		ThreadID:        saltedThr,
		TurnID:          saltedTurn,
		ResponseID:      "resp_prev_99",
		TurnState:       "replayed-ts-42",
		CompletedStatus: "completed",
		ObsPayloadWire: bgtelemetry.ObsPayloadWire{
			HasPendingToolCalls: true,
			ReasoningItems: []simstate.ReasoningObservedItem{{
				AnchorKind: simstate.ReasoningAnchorCallDirect,
				Anchor:     "call_99",
				RawJSON:    `{"id":"rs_99","type":"reasoning","summary":[],"encrypted_content":"` + restoredFernet + `"}`,
			}},
		},
	})
	p.Simulator().ObserveBridgeLine(hdrObs)
	p.Simulator().ObserveBridgeLine(doneObs)
	if err := p.Simulator().Flush(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Stateless continuation on Account 7 replays sticky x-codex-turn-state, cookies, and splices cached reasoning!
	upHTTP, err := p.BuildUpstream(context.Background(), &pluginv1.ExecuteRequest{
		Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponses, Model: "gpt-6-sol", Stream: true, ApiKeyId: 9},
		Account: acc,
		Body: []byte(`{
			"model": "gpt-6-sol",
			"input": [
				{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "hello"}]},
				{"type": "function_call", "call_id": "call_99", "name": "sh", "arguments": "{}"},
				{"type": "function_call_output", "call_id": "call_99", "output": "ok"}
			],
			"client_metadata": {"thread_id": "` + sharedClientThread + `"}
		}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	assertNoDuplicateKeys(t, "simulated HTTP continuation", upHTTP.GetBody())
	if upHTTP.GetHeaders()["x-codex-turn-state"] != "replayed-ts-42" ||
		!strings.Contains(upHTTP.GetHeaders()[CookieHeader], "__cf_bm=cf_bm_tok") ||
		gjson.GetBytes(upHTTP.GetBody(), "input.1.encrypted_content").Str != restoredFernet {
		t.Fatalf("continuation cookie/turn-state/reasoning backfill mismatch: hdr=%v body=%s", upHTTP.GetHeaders(), upHTTP.GetBody())
	}

	// 2. WebSocket tool-output continuation with `previous_response_id` and NO `user` message:
	upWS, err := p.BuildUpstream(context.Background(), &pluginv1.ExecuteRequest{
		Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponsesWS, Model: "gpt-6-sol", ApiKeyId: 9},
		Account: acc,
		Body: []byte(`{
			"type": "response.create",
			"model": "gpt-6-sol",
			"previous_response_id": "resp_prev_99",
			"input": [{"type": "function_call_output", "call_id": "call_99", "output": "ok"}]
		}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	assertNoDuplicateKeys(t, "simulated WS continuation", upWS.GetBody())
	gWS := gjson.ParseBytes(upWS.GetBody())
	if upWS.GetHeaders()["thread-id"] != saltedThr ||
		gWS.Get("client_metadata.thread_id").Str != saltedThr ||
		gWS.Get("client_metadata.turn_id").Str != saltedTurn ||
		gWS.Get("input.0.internal_chat_message_metadata_passthrough.turn_id").Str != saltedTurn {
		t.Fatalf("WS previous_response_id lineage restoration failed: hdr=%v body=%s", upWS.GetHeaders(), upWS.GetBody())
	}

	// 3. Aux Cookie decoration on BuildTestRequest, BuildQuotaRequest, and resetcredits (Background == false):
	testResp, err := p.BuildTestRequest(context.Background(), &pluginv1.BuildTestRequestRequest{Account: acc})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(testResp.GetHeaders()[CookieHeader], "__cf_bm=cf_bm_tok") {
		t.Fatalf("BuildTestRequest missing synced Cookie header: %v", testResp.GetHeaders())
	}
	quotaResp, err := p.BuildQuotaRequest(context.Background(), &pluginv1.BuildQuotaRequestRequest{Account: acc})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(quotaResp.GetHeaders()[CookieHeader], "__cf_bm=cf_bm_tok") {
		t.Fatalf("BuildQuotaRequest missing synced Cookie header: %v", quotaResp.GetHeaders())
	}

	e := newResetEnv(t)
	e.backend = func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"available_count":0,"credits":[]}`)
	}
	e.host.accounts[resetDeviceID] = resetAccountRow(resetDeviceID, TypeDevice, `{"access_token":"`+resetToken+`","installation_id":"489dac31-1e60-4600-a1fa-60a6bfea118e"}`)
	if r := e.h.Do("POST", "/reset-credits/list", nil, map[string]int64{"account_id": resetDeviceID}); r.GetStatus() != 200 {
		t.Fatalf("reset-credits/list = %d %s", r.GetStatus(), r.GetBody())
	}
	reqs := e.client.requests()
	if reqs[len(reqs)-1].background {
		t.Fatal("sendBackend must keep Background: false for audit logging")
	}

	// 4. BroadcastHandler & Shutdown:
	if _, err := p.OnBroadcast(context.Background(), &pluginv1.OnBroadcastRequest{
		Topic:        simstate.BroadcastTopic,
		Payload:      []byte(`{}`),
		SourceNodeId: "node-a",
	}); err != nil {
		t.Fatal(err)
	}
	if err := p.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestWire0179SanitizationSubagentFutureTimestampAndTurnHistory(t *testing.T) {
	p := newTestPlugin(testEndpoints("https://chatgpt.com"))
	cred := credentials{
		AccessToken:      "at-acct-1",
		ChatGPTAccountID: "acct-1",
		InstallationID:   "550e8400-e29b-41d4-a716-446655440000",
	}

	nowMs := p.currentTime().UnixMilli() // testNow = 1_800_000_000_000
	farFutureMs := nowMs + 30*60_000
	var futureBytes [16]byte
	putUUIDv7TimestampMs(&futureBytes, farFutureMs)
	futureBytes[6] = (futureBytes[6] & 0x0f) | 0x70
	futureBytes[8] = (futureBytes[8] & 0x3f) | 0x80
	farFutureUUID := formatUUIDBytes(futureBytes)

	// 1. Unknown top-level keys, invalid reasoning/text/include/stream_options/parallel_tool_calls/tools,
	//    future UUIDv7 & future turn_started_at_unix_ms, Case A passthrough 4-key whitelist + bad create_time repair,
	//    and collab_spawn subagent enrichment.
	rawSubagent := []byte(`{
		"model": "gpt-6-sol",
		"custom_sdk_private_key": {"leak": true},
		"metadata": {"sdk": "third-party"},
		"top_p": 0.9,
		"max_output_tokens": 4096,
		"tools": "not-an-array",
		"parallel_tool_calls": "yes",
		"reasoning": {
			"effort": "super_ultra",
			"summary": "invalid_summary_mode",
			"extra_reasoning_key": true
		},
		"text": {
			"verbosity": "extreme",
			"extra_text_key": 1
		},
		"include": ["invalid.item", 99, "reasoning.encrypted_content", "message.encrypted_content"],
		"stream_options": {"reasoning_summary_delivery": "auto", "include_usage": true},
		"input": [
			{
				"id": "msg_input_019ab740-0101-7111-8222-333344445555",
				"type": "message",
				"role": "user",
				"content": [{"type": "input_text", "text": "hello subagent"}],
				"internal_chat_message_metadata_passthrough": {
					"turn_id": "019ab740-0100-7111-8222-333344445555",
					"create_time": -12.5,
					"content_item_kinds": ["user.text"],
					"content_item_metadata": [{"provenance": {"type": "user"}}],
					"rogue_passthrough_key": "must_drop"
				}
			}
		],
		"client_metadata": {
			"thread_id": "` + farFutureUUID + `",
			"x-openai-subagent": "collab_spawn",
			"x-codex-turn-metadata": "{\"request_kind\":\"bogus_kind\",\"sandbox_mode\":\"bogus_mode\",\"history_initialization\":\"bogus_init\",\"analytics_enabled\":\"not_bool\",\"agent_name\":\"/root/worker\",\"subagent_kind\":\"bogus_subagent_kind\",\"turn_started_at_unix_ms\":1800099999999,\"forked_from_ordinal_exclusive\":5,\"guardian_recorded_items\":true,\"history_ingest_requested\":true,\"subagent_source\":\"must_strip_0180\"}"
		}
	}`)

	hdrSub, outSub, err := p.buildResponsesPayload(cred, 1, 1, rawSubagent)
	if err != nil {
		t.Fatal(err)
	}
	assertNoDuplicateKeys(t, "0.179.0 sanitized subagent request", outSub)
	gSub := gjson.ParseBytes(outSub)

	for _, dropped := range []string{"custom_sdk_private_key", "metadata", "top_p", "max_output_tokens", "tools", "stream_options"} {
		if gSub.Get(dropped).Exists() {
			t.Fatalf("expected invalid/unknown top-level key %q dropped, got %s", dropped, outSub)
		}
	}
	// gpt-6-sol has DefaultVerbosity=="low": invalid verbosity "extreme" + unknown subkey are stripped and replaced by clean {"verbosity":"low"}.
	if gSub.Get("text").Raw != `{"verbosity":"low"}` {
		t.Fatalf("expected gpt-6-sol invalid text rewritten to clean default verbosity low, got %s", gSub.Get("text").Raw)
	}
	// A model without verbosity support (gpt-4.1) omits empty sanitized `text` completely.
	_, outNoDefVerb, err := p.buildResponsesPayload(cred, 1, 1, []byte(`{"model":"gpt-4.1","input":"hi","text":{"verbosity":"extreme","extra_text_key":1}}`))
	if err != nil {
		t.Fatal(err)
	}
	if gjson.GetBytes(outNoDefVerb, "text").Exists() {
		t.Fatalf("expected empty sanitized text omitted on gpt-4.1, got %s", gjson.GetBytes(outNoDefVerb, "text").Raw)
	}
	if ptc := gSub.Get("parallel_tool_calls"); ptc.Type != gjson.False {
		t.Fatalf("non-bool parallel_tool_calls must rewrite to false, got %s", ptc.Raw)
	}
	if gSub.Get("reasoning").Raw != `{"effort":"medium","summary":"auto"}` {
		t.Fatalf("reasoning sanitization mismatch: %s", gSub.Get("reasoning").Raw)
	}
	if gSub.Get("include").Raw != `["reasoning.encrypted_content","message.encrypted_content"]` {
		t.Fatalf("include sanitization mismatch: %s", gSub.Get("include").Raw)
	}

	// Non-root subagent without explicit prefixed session-id header keeps bare UUID session-id header!
	if strings.Contains(hdrSub["session-id"], ":") {
		t.Fatalf("non-root subagent session-id header must remain bare UUID, got %q", hdrSub["session-id"])
	}
	outThrBytes, ver, ok := parseUUIDBytes(hdrSub["thread-id"])
	if !ok || ver != 7 || extractUUIDv7TimestampMs(outThrBytes) > nowMs+maxFutureUUIDv7SkewMs {
		t.Fatalf("future thread_id was not bounded: %q", hdrSub["thread-id"])
	}

	// Case A passthrough: rogue key stripped and negative create_time repaired to positive float seconds.
	pt0 := gSub.Get("input.0.internal_chat_message_metadata_passthrough")
	if pt0.Get("rogue_passthrough_key").Exists() || pt0.Get("create_time").Float() <= 0 {
		t.Fatalf("Case A passthrough sanitization failed: %s", pt0.Raw)
	}

	tmSub := gjson.Parse(gSub.Get("client_metadata.x-codex-turn-metadata").Str)
	if tmSub.Get("request_kind").Str != "turn" ||
		tmSub.Get("sandbox_mode").Str != "workspace-write" ||
		tmSub.Get("history_initialization").Str != "new" ||
		!tmSub.Get("analytics_enabled").Bool() ||
		tmSub.Get("agent_name").Str != "/root/worker" ||
		tmSub.Get("subagent_kind").Str != "thread_spawn" ||
		tmSub.Get("forked_from_ordinal_exclusive").Exists() ||
		!tmSub.Get("guardian_recorded_items").Bool() ||
		!tmSub.Get("history_ingest_requested").Bool() ||
		tmSub.Get("subagent_source").Exists() ||
		tmSub.Get("turn_started_at_unix_ms").Int() > nowMs+maxFutureUUIDv7SkewMs {
		t.Fatalf("subagent turn_metadata validation/enrichment failed: %s", tmSub.Raw)
	}

	// 2. stream_options with sequential_cutoff, non-object reasoning, valid text.verbosity,
	//    root user turn invalid workspace_kind -> projectless & stray subagent_kind removal.
	rawRoot := []byte(`{
		"model": "gpt-6.3-astra",
		"input": "root turn",
		"reasoning": 123,
		"text": {"verbosity": "low", "rogue_text": true},
		"stream_options": {"reasoning_summary_delivery": "sequential_cutoff", "include_usage": true},
		"client_metadata": {
			"x-openai-subagent": "bogus_subagent_header",
			"x-codex-turn-metadata": "{\"workspace_kind\":\"bogus_ws\",\"agent_name\":\"not_a_root_path\",\"subagent_kind\":\"thread_spawn\",\"turn_started_at_unix_ms\":1799999999123.75}"
		}
	}`)
	hdrRoot, outRoot, err := p.buildResponsesPayload(cred, 1, 1, rawRoot)
	if err != nil {
		t.Fatal(err)
	}
	gRoot := gjson.ParseBytes(outRoot)
	if hdrRoot["x-openai-subagent"] != "" {
		t.Fatalf("invalid x-openai-subagent must be stripped, got %q", hdrRoot["x-openai-subagent"])
	}
	if gRoot.Get("reasoning").Raw != `{"effort":"low","summary":"auto","context":"all_turns"}` {
		t.Fatalf("non-object reasoning rebuild on gpt-6.3-astra failed: %s", gRoot.Get("reasoning").Raw)
	}
	if gRoot.Get("text").Raw != `{"verbosity":"low"}` {
		t.Fatalf("text.verbosity sanitization failed: %s", gRoot.Get("text").Raw)
	}
	if gRoot.Get("stream_options").Raw != `{"reasoning_summary_delivery":"sequential_cutoff"}` {
		t.Fatalf("sequential_cutoff stream_options must be kept clean: %s", gRoot.Get("stream_options").Raw)
	}
	tmRoot := gjson.Parse(hdrRoot["x-codex-turn-metadata"])
	if tmRoot.Get("workspace_kind").Exists() ||
		tmRoot.Get("turn_trigger").Exists() ||
		tmRoot.Get("sandbox").Str != "seatbelt" ||
		tmRoot.Get("agent_name").Str != "/root" ||
		tmRoot.Get("subagent_kind").Exists() ||
		tmRoot.Get("turn_started_at_unix_ms").Raw != "1799999999123" {
		t.Fatalf("root turn_metadata sanitization failed: %s", tmRoot.Raw)
	}

	// 3. Guardian turn (`W-04`): sets `x-codex-guardian: reviewer`, `thread_source="guardian_review"`,
	//    `turn_trigger="guardian_review"`, `agent_name="/root"`, omits `subagent_kind`, preserves
	//    `client_metadata.parent_response_id`, and strips top-level `service_tier`, `x-codex-routing-hint`,
	//    and `guardian_credits_requested`.
	rawGuardian := []byte(`{
		"model": "gpt-6-sol",
		"service_tier": "fast",
		"input": "guardian check",
		"client_metadata": {
			"x-openai-subagent": "guardian",
			"parent_response_id": "resp_parent_123",
			"x-codex-turn-metadata": "{}"
		}
	}`)
	hdrGuard, outGuard, err := p.buildResponsesPayload(cred, 1, 1, rawGuardian)
	if err != nil {
		t.Fatal(err)
	}
	gGuard := gjson.ParseBytes(outGuard)
	if gGuard.Get("service_tier").Exists() || hdrGuard["x-codex-routing-hint"] != "" ||
		hdrGuard["x-codex-guardian"] != "reviewer" ||
		gGuard.Get("client_metadata.parent_response_id").Str != "resp_parent_123" ||
		gGuard.Get("client_metadata.guardian_credits_requested").Exists() {
		t.Fatalf("guardian turn header/client_metadata mismatch: hdr=%v body=%s", hdrGuard, outGuard)
	}
	tmGuard := gjson.Parse(hdrGuard["x-codex-turn-metadata"])
	if tmGuard.Get("thread_source").Str != "guardian_review" ||
		tmGuard.Get("turn_trigger").Str != "guardian_review" ||
		tmGuard.Get("subagent_kind").Exists() ||
		tmGuard.Get("agent_name").Str != "/root" {
		t.Fatalf("guardian turn_metadata mismatch: %s", tmGuard.Raw)
	}

	// 4a. Stage-1 Memory turn (`request_kind: "memory"`, `W-05`): exact 6 keys in `x-codex-turn-metadata`,
	//     keeps `x-codex-window-id` (`<thread_id>:0`, `memories/write/src/runtime.rs:354-360`), omits
	//     `x-codex-beta-features` and `x-openai-memgen-request`, and keeps bare UUID `prompt_cache_key`
	//     when `parent_thread_id` is absent.
	rawMemStage1 := []byte(`{
		"model": "gpt-6-sol",
		"input": "extract stage-1 memories",
		"client_metadata": {
			"x-codex-turn-metadata": "{\"request_kind\":\"memory\",\"agent_name\":\"/root\",\"subagent_kind\":\"memory_consolidation\"}"
		}
	}`)
	hdrMem1, outMem1, err := p.buildResponsesPayload(cred, 1, 1, rawMemStage1)
	if err != nil {
		t.Fatal(err)
	}
	gMem1 := gjson.ParseBytes(outMem1)
	wantMem1Win := hdrMem1["thread-id"] + ":0"
	if strings.Contains(hdrMem1["session-id"], ":") ||
		gMem1.Get("prompt_cache_key").Str != hdrMem1["session-id"] ||
		hdrMem1["x-codex-window-id"] != wantMem1Win ||
		gMem1.Get("client_metadata.x-codex-window-id").Str != wantMem1Win ||
		hdrMem1["x-codex-beta-features"] != "" ||
		hdrMem1["x-openai-memgen-request"] != "" {
		t.Fatalf("Stage-1 memory header/PCK mismatch: hdr=%v pck=%q cm=%s",
			hdrMem1, gMem1.Get("prompt_cache_key").Str, gMem1.Get("client_metadata").Raw)
	}
	tmMem1 := gjson.Parse(hdrMem1["x-codex-turn-metadata"])
	if tmMem1.Get("sandbox_mode").Str != "read-only" ||
		tmMem1.Get("thread_source").Str != "memory_consolidation" ||
		tmMem1.Get("turn_trigger").Str != "memory_consolidation" ||
		tmMem1.Get("root_turn_id").Str != tmMem1.Get("turn_id").Str ||
		tmMem1.Get("turn_started_at_unix_ms").Exists() ||
		tmMem1.Get("sandbox").Exists() ||
		tmMem1.Get("model").Exists() ||
		tmMem1.Get("reasoning_effort").Exists() ||
		tmMem1.Get("agent_name").Exists() ||
		tmMem1.Get("subagent_kind").Exists() {
		t.Fatalf("Stage-1 memory turn_metadata mismatch: %s", tmMem1.Raw)
	}

	// 4b. Stage-2 Memory consolidation subagent (`subagent: "memory_consolidation"`, `request_kind: "turn"`):
	//     sends `x-openai-memgen-request: "true"` and prefixes `prompt_cache_key` with `memory_consolidation:<parent_thread_id>`.
	rawMemStage2 := []byte(`{
		"model": "gpt-6-sol",
		"input": "consolidate stage-2 memories",
		"client_metadata": {
			"x-openai-subagent": "memory_consolidation",
			"x-codex-parent-thread-id": "019ab73f-ef00-7abc-8def-0123456789ab",
			"x-codex-turn-metadata": "{\"request_kind\":\"turn\"}"
		}
	}`)
	hdrMem2, outMem2, err := p.buildResponsesPayload(cred, 1, 1, rawMemStage2)
	if err != nil {
		t.Fatal(err)
	}
	gMem2 := gjson.ParseBytes(outMem2)
	if hdrMem2["x-openai-memgen-request"] != "true" ||
		hdrMem2["x-codex-window-id"] != "" ||
		gMem2.Get("client_metadata.x-codex-window-id").Exists() ||
		strings.Contains(hdrMem2["session-id"], ":") ||
		gMem2.Get("prompt_cache_key").Str != "memory_consolidation:"+hdrMem2["x-codex-parent-thread-id"] {
		t.Fatalf("Stage-2 memory_consolidation header/PCK mismatch: hdr=%v pck=%q cm=%s",
			hdrMem2, gMem2.Get("prompt_cache_key").Str, gMem2.Get("client_metadata").Raw)
	}

	// 5. WebSocket first frame strips untrusted body client_metadata["x-codex-turn-state"] and unknown WS keys,
	//    while core-verified inbound x-codex-turn-state rides only inside WS client_metadata ([P2] F-3).
	wsFirstFrame := []byte(`{
		"type": "response.create",
		"model": "gpt-6-sol",
		"generate": true,
		"rogue_ws_field": "drop_me",
		"input": "ws hello",
		"client_metadata": {
			"x-codex-turn-state": "forged-first-frame-ts"
		}
	}`)
	wsHdrsNoIn, wsOutNoIn, err := p.buildPayloadWithForceSalted(
		cred, 1, 1, ProtocolResponses, nil, wsFirstFrame, true, true, false,
	)
	if err != nil {
		t.Fatal(err)
	}
	gWSFirst := gjson.ParseBytes(wsOutNoIn)
	if wsHdrsNoIn["x-codex-turn-state"] != "" || gWSFirst.Get("client_metadata.x-codex-turn-state").Exists() {
		t.Fatalf("WS first frame failed to strip forged body x-codex-turn-state: hdr=%v body=%s", wsHdrsNoIn, wsOutNoIn)
	}
	if gWSFirst.Get("rogue_ws_field").Exists() || gWSFirst.Get("type").Str != "response.create" || !gWSFirst.Get("generate").Bool() {
		t.Fatalf("WS top-level field filtering broken: %s", wsOutNoIn)
	}
	wsHdrsVerified, wsOutVerified, err := p.buildPayloadWithForceSalted(
		cred, 1, 1, ProtocolResponses,
		map[string]string{"x-codex-turn-state": "verified-header-ts"},
		wsFirstFrame, true, true, false,
	)
	if err != nil {
		t.Fatal(err)
	}
	if wsHdrsVerified["x-codex-turn-state"] != "" ||
		gjson.GetBytes(wsOutVerified, "client_metadata."+gjson.Escape("x-codex-turn-state")).Str != "verified-header-ts" {
		t.Fatalf("WS verified inbound x-codex-turn-state [P2] F-3 mismatch: hdr=%v body=%s", wsHdrsVerified, wsOutVerified)
	}

	// 6. TurnHistory (`TurnEpochs`) priority in `planInputTurnIDs` across 3 consecutive turns on a real Simulator.
	t.Setenv("SUB2API_PLUGIN_BIN_DIR", "")
	t.Setenv("SUB2API_CODEX_CLI", "")
	pSim := newTestPlugin(DefaultEndpoints)
	_ = startPlugin(t, pSim)
	acc := account(TypeOAuth, `{"access_token":"at-th","chatgpt_account_id":"acct-th","installation_id":"489dac31-1e60-4600-a1fa-60a6bfea118e"}`)
	runChatEpoch := func(body string) *pluginv1.UpstreamRequest {
		up, err := pSim.BuildUpstream(context.Background(), &pluginv1.ExecuteRequest{
			Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponses, ClientProtocol: ProtocolChat, Model: "gpt-6-sol", Stream: true, ApiKeyId: 1},
			Account: acc,
			Body:    []byte(body),
		})
		if err != nil {
			t.Fatal(err)
		}
		return up
	}
	upE0 := runChatEpoch(`{"model":"gpt-6-sol","prompt_cache_key":"chat-epochs-1","instructions":"Follow rules.","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"turn zero"}]}]}`)
	epochTurn0 := gjson.GetBytes(upE0.GetBody(), "client_metadata.turn_id").Str
	upE1 := runChatEpoch(`{"model":"gpt-6-sol","prompt_cache_key":"chat-epochs-1","instructions":"Follow rules.","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"turn zero"}]},{"type":"message","role":"assistant","id":"msg_a0","content":[{"type":"output_text","text":"reply zero"}]},{"type":"message","role":"user","content":[{"type":"input_text","text":"turn one"}]}]}`)
	epochTurn1 := gjson.GetBytes(upE1.GetBody(), "client_metadata.turn_id").Str
	upMT := runChatEpoch(`{
		"model": "gpt-6-sol",
		"prompt_cache_key": "chat-epochs-1",
		"instructions": "Follow rules.",
		"input": [
			{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "turn zero"}]},
			{"type": "message", "role": "assistant", "id": "msg_a0", "content": [{"type": "output_text", "text": "reply zero"}]},
			{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "turn one"}]},
			{"type": "message", "role": "assistant", "id": "msg_a1", "content": [{"type": "output_text", "text": "reply one"}]},
			{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "turn two"}]}
		]
	}`)
	gMT := gjson.ParseBytes(upMT.GetBody())
	activeTurn := gMT.Get("client_metadata.turn_id").Str
	if epochTurn0 == "" || epochTurn1 == "" || activeTurn == "" || epochTurn0 == epochTurn1 || epochTurn1 == activeTurn {
		t.Fatalf("expected 3 distinct epoch turn IDs, got %q, %q, %q", epochTurn0, epochTurn1, activeTurn)
	}
	if gMT.Get("input.0.internal_chat_message_metadata_passthrough.turn_id").Exists() ||
		gMT.Get("input.0.internal_chat_message_metadata_passthrough.content_item_kinds.0").Str != "generic.developer_instructions" ||
		gMT.Get("input.0.internal_chat_message_metadata_passthrough.content_item_metadata.0.provenance.type").Str != "developer_instructions" ||
		gMT.Get("input.1.internal_chat_message_metadata_passthrough.turn_id").Str != epochTurn0 ||
		gMT.Get("input.3.internal_chat_message_metadata_passthrough.turn_id").Str != epochTurn1 ||
		gMT.Get("input.5.internal_chat_message_metadata_passthrough.turn_id").Str != activeTurn {
		t.Fatalf("planInputTurnIDs failed to apply TurnHistory epochs: %s", gMT.Get("input").Raw)
	}

	// Subagent omitting `thread-id` while sending `session-id == x-codex-parent-thread-id` must NEVER derive thread-id == parent-thread-id.
	parentUUID := "019ab740-0000-7000-8000-000000000900"
	subCred := credentials{AccessToken: "at-sub", ChatGPTAccountID: "acct-sub", InstallationID: "489dac31-1e60-4600-a1fa-60a6bfea118e"}
	subHdrs, _, err := p.buildPayloadWithForceSalted(
		subCred, 1, 1, ProtocolResponses,
		map[string]string{
			"session-id":               parentUUID,
			"x-codex-parent-thread-id": parentUUID,
			"x-openai-subagent":        "review",
		},
		[]byte(`{"model":"gpt-6-sol","input":"review diff"}`),
		false, true, false,
	)
	if err != nil {
		t.Fatal(err)
	}
	if subHdrs["thread-id"] == "" || strings.EqualFold(subHdrs["thread-id"], subHdrs["x-codex-parent-thread-id"]) {
		t.Fatalf("subagent without thread-id derived thread-id == parent-thread-id: thread=%q parent=%q",
			subHdrs["thread-id"], subHdrs["x-codex-parent-thread-id"])
	}
	if !strings.EqualFold(subHdrs["session-id"], subHdrs["x-codex-parent-thread-id"]) {
		t.Fatalf("subagent session-id should preserve parent session UUID: got %q, parent=%q",
			subHdrs["session-id"], subHdrs["x-codex-parent-thread-id"])
	}
}

func TestWire0179ModelProfilePersistentUltraRequestCountryAndDistroSandbox(t *testing.T) {
	p := newTestPlugin(testEndpoints("https://chatgpt.com"))
	cred := credentials{
		AccessToken:      "at-acct-082",
		ChatGPTAccountID: "acct-082",
		InstallationID:   "66666666-6666-4666-8666-666666666666",
	}

	// 1. Raspberry Pi OS User-Agent -> explicit sandbox "seccomp", request_country "XX" -> JSON null,
	//    gpt-6.3-astra reasoning.effort "persistent" -> "disabled" with NO summary:"auto" and NO stream_options,
	//    and RLite model forces parallel_tool_calls:true -> false.
	credRpi := cred
	credRpi.UserAgent = "codex-tui/0.179.0 (Raspberry Pi OS 12.0.0; aarch64) xterm-256color (codex-tui; 0.179.0)"
	rpiBody := []byte(`{
		"model": "gpt-6.3-astra",
		"input": "check persistent effort",
		"parallel_tool_calls": true,
		"request_country": "xx",
		"reasoning": {"effort": "persistent"},
		"stream_options": {"include_usage": true}
	}`)
	hdrRpi, outRpi, err := p.buildResponsesPayloadForClient(credRpi, 1, 1, ProtocolResponses, nil, rpiBody, true)
	if err != nil {
		t.Fatal(err)
	}
	assertNoDuplicateKeys(t, "0.8.2 rpi persistent request", outRpi)
	gRpi := gjson.ParseBytes(outRpi)
	tmRpi := gjson.Parse(hdrRpi["x-codex-turn-metadata"])
	if tmRpi.Get("sandbox").Str != "seccomp" {
		t.Fatalf("expected Raspberry Pi OS sandbox=seccomp, got %q (tm=%s)", tmRpi.Get("sandbox").Str, tmRpi.Raw)
	}
	if gRpi.Get("reasoning.effort").Str != "disabled" || gRpi.Get("reasoning.summary").Str != "auto" {
		t.Fatalf("expected persistent->disabled with summary:auto ([P1] F-1) on gpt-6.3-astra, got %s", gRpi.Get("reasoning").Raw)
	}
	if gRpi.Get("stream_options").Exists() {
		t.Fatalf("expected invalid include_usage-only stream_options omitted, got %s", gRpi.Get("stream_options").Raw)
	}
	if ptc := gRpi.Get("parallel_tool_calls"); ptc.Type != gjson.False {
		t.Fatalf("expected RLite gpt-6.3-astra parallel_tool_calls forced to false, got %s", ptc.Raw)
	}
	if rc := gRpi.Get("request_country"); rc.Exists() {
		t.Fatalf("expected request_country 'xx' unconditionally stripped, got raw=%s", rc.Raw)
	}

	// 2. Effort aliases: ultra -> xhigh on gpt-6.3, ultra -> max on gpt-6-sol, max -> xhigh on gpt-5.5;
	//    request_country "us" stripped unconditionally; non-RLite gpt-5.5 preserves parallel_tool_calls:true.
	cases := []struct {
		model      string
		inEffort   string
		wantEffort string
		wantPTC    bool
	}{
		{model: "gpt-6.3", inEffort: "ultra", wantEffort: "xhigh", wantPTC: false},
		{model: "gpt-6-sol", inEffort: "ultra", wantEffort: "max", wantPTC: false},
		{model: "gpt-5.5", inEffort: "max", wantEffort: "xhigh", wantPTC: true},
	}
	for _, tc := range cases {
		raw := []byte(`{
			"model": "` + tc.model + `",
			"input": "effort check",
			"parallel_tool_calls": true,
			"request_country": "us",
			"reasoning": {"effort": "` + tc.inEffort + `"}
		}`)
		_, out, err := p.buildResponsesPayload(cred, 1, 1, raw)
		if err != nil {
			t.Fatalf("%s(%s): %v", tc.model, tc.inEffort, err)
		}
		g := gjson.ParseBytes(out)
		if got := g.Get("reasoning.effort").Str; got != tc.wantEffort {
			t.Fatalf("%s effort(%s) = %q, want %q (reasoning=%s)", tc.model, tc.inEffort, got, tc.wantEffort, g.Get("reasoning").Raw)
		}
		if g.Get("reasoning.summary").Str != "auto" {
			t.Fatalf("%s effort(%s) missing summary=auto: %s", tc.model, tc.inEffort, g.Get("reasoning").Raw)
		}
		if gotPTC := g.Get("parallel_tool_calls").Bool(); gotPTC != tc.wantPTC {
			t.Fatalf("%s parallel_tool_calls = %v, want %v", tc.model, gotPTC, tc.wantPTC)
		}
		if g.Get("request_country").Exists() {
			t.Fatalf("%s request_country must be stripped, got %s", tc.model, g.Get("request_country").Raw)
		}
	}

	// 3. Memory turn unconditionally strips any incoming thread/window identity keys from turn_metadata.
	rawMemDirty := []byte(`{
		"model": "gpt-6-sol",
		"input": "consolidate",
		"client_metadata": {
			"x-openai-subagent": "memory_consolidation",
			"x-codex-turn-metadata": "{\"request_kind\":\"memory\",\"installation_id\":\"66666666-6666-4666-8666-666666666666\",\"session_id\":\"019ab740-0000-7111-8222-333344445555\",\"thread_id\":\"019ab740-0000-7111-8222-333344445555\",\"window_id\":\"019ab740-0000-7111-8222-333344445555:0\",\"window_number\":0,\"context_window_id\":1}"
		}
	}`)
	hdrMem, _, err := p.buildResponsesPayload(cred, 1, 1, rawMemDirty)
	if err != nil {
		t.Fatal(err)
	}
	tmMem := gjson.Parse(hdrMem["x-codex-turn-metadata"])
	for _, stripped := range []string{"installation_id", "session_id", "thread_id", "window_id", "window_number", "context_window_id"} {
		if tmMem.Get(stripped).Exists() {
			t.Fatalf("memory turn_metadata leaked %q: %s", stripped, tmMem.Raw)
		}
	}
}

func TestWire0179Part1AuditFixes(t *testing.T) {
	p := newTestPlugin(testEndpoints("https://chatgpt.com"))
	cred := credentials{
		AccessToken:      "at-p1",
		ChatGPTAccountID: "acct-p1",
		InstallationID:   "77777777-7777-4777-8777-777777777777",
	}

	// 1. [A1-P0-1] Tool JSON Schema literal protection (`default`, `const`, `enum`, `examples` untouched),
	//    `type: ["object", "null"]` gets `"properties": {}`, and `type: "custom"` `format` backfills `syntax`/`definition`.
	rawToolsBody := []byte(`{
		"model": "gpt-5.5",
		"input": "schema literal check",
		"tools": [
			{
				"type": "function",
				"name": "write_config",
				"parameters": {
					"$schema": "http://json-schema.org/draft-07/schema#",
					"type": "object",
					"properties": {
						"nullable_obj": {"type": ["object", "null"]},
						"sample": {
							"type": "object",
							"default": {"$schema": "keep-in-default", "type": "object"},
							"const": {"$schema": "keep-in-const", "type": "object"},
							"enum": [{"$schema": "keep-in-enum", "type": "object"}],
							"examples": [{"$schema": "keep-in-examples", "type": "object"}]
						}
					}
				}
			},
			{
				"type": "custom",
				"name": "patch_tool",
				"format": {"type": "grammar"}
			}
		]
	}`)
	_, outTools, err := p.buildResponsesPayload(cred, 1, 1, rawToolsBody)
	if err != nil {
		t.Fatal(err)
	}
	gTools := gjson.ParseBytes(outTools)
	params := gTools.Get("tools.0.parameters")
	if params.Get("$schema").Exists() || !params.Get("properties.nullable_obj.properties").IsObject() {
		t.Fatalf("expected top-level $schema stripped and nullable_obj properties:{} injected: %s", params.Raw)
	}
	sample := params.Get("properties.sample")
	if !sample.Get("properties").IsObject() {
		t.Fatalf("expected sample schema to receive properties:{}: %s", sample.Raw)
	}
	for _, litKey := range []string{"default", "const", "enum.0", "examples.0"} {
		lit := sample.Get(litKey)
		if !strings.HasPrefix(lit.Get("$schema").Str, "keep-in-") || lit.Get("properties").Exists() {
			t.Fatalf("data literal %s was corrupted by schema recursion: %s", litKey, lit.Raw)
		}
	}
	customFmt := gTools.Get("tools.1.format")
	if !customFmt.Get("syntax").Exists() || customFmt.Get("syntax").Str != "" ||
		!customFmt.Get("definition").Exists() || customFmt.Get("definition").Str != "" {
		t.Fatalf("custom tool format failed to backfill syntax/definition: %s", customFmt.Raw)
	}

	// 2. [A1-P0-2] Pre-existing `additional_tools` normalizes tools without `$schema`, computes `at_<uuidv5>`
	//    from normalized bytes, and [A1-P1-2] places injected `base_instructions` AFTER `input[0]=additional_tools`.
	preATBody := []byte(`{
		"model": "gpt-6.3-astra",
		"instructions": "Base instructions after AT.",
		"input": [
			{
				"id": "at_019ab740-0000-5111-8222-333344445555",
				"type": "additional_tools",
				"role": "developer",
				"tools": [{"type": "function", "name": "ping", "parameters": {"type": ["object", "null"]}}]
			},
			{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "go"}]}
		]
	}`)
	hdrAT, outAT, err := p.buildResponsesPayload(cred, 1, 1, preATBody)
	if err != nil {
		t.Fatal(err)
	}
	gAT := gjson.ParseBytes(outAT)
	if gAT.Get("input.0.type").Str != "additional_tools" ||
		gAT.Get("input.1.role").Str != "developer" ||
		gAT.Get("input.1.internal_chat_message_metadata_passthrough.content_item_kinds.0").Str != "generic.developer_instructions" ||
		gAT.Get("input.1.internal_chat_message_metadata_passthrough.content_item_metadata.0.provenance.type").Str != "developer_instructions" {
		t.Fatalf("expected input[0]=additional_tools and input[1]=generic.developer_instructions: %s", gAT.Get("input").Raw)
	}
	bodyATTM := gjson.Parse(gAT.Get("client_metadata.x-codex-turn-metadata").Str)
	hdrATTM := gjson.Parse(hdrAT["x-codex-turn-metadata"])
	if bodyATTM.Get("tool_namespaces_info.functions.functions.ping.source.kind").Str != "harness" ||
		hdrATTM.Get("tool_namespaces_info").Exists() {
		t.Fatalf("expected synthesized tool_namespaces_info in body TM only: body=%s hdr=%s", bodyATTM.Raw, hdrATTM.Raw)
	}
	normATTools := gAT.Get("input.0.tools").Raw
	if !gAT.Get("input.0.tools.0.parameters.properties").IsObject() {
		t.Fatalf("pre-existing additional_tools without $schema was not normalized: %s", normATTools)
	}
	wantATID := "at_" + threadContentUUIDv5(hdrAT["thread-id"], []byte(normATTools))
	if gotATID := gAT.Get("input.0.id").Str; gotATID != wantATID {
		t.Fatalf("pre-existing additional_tools id = %q, want %q (from normalized tools)", gotATID, wantATID)
	}

	// 3. [A1-P0-3] `service_tier` stripping ("auto", "default", and "priority" on daybreak models; "flex" preserved).
	for _, tc := range []struct {
		model    string
		inTier   string
		wantTier string
	}{
		{"gpt-6-sol", "auto", ""},
		{"gpt-6-sol", "default", ""},
		{"gpt-6-sol", "fast", "priority"},
		{"gpt-daybreak-blue-latest", "priority", ""},
		{"gpt-daybreak-red-latest", "fast", ""},
		{"gpt-daybreak-blue-latest", "flex", "flex"},
	} {
		h, b, err := p.buildResponsesPayload(cred, 1, 1, []byte(`{"model":"`+tc.model+`","service_tier":"`+tc.inTier+`","input":"hi"}`))
		if err != nil {
			t.Fatal(err)
		}
		got := gjson.GetBytes(b, "service_tier").Str
		if got != tc.wantTier {
			t.Fatalf("%s service_tier(%q) = %q, want %q", tc.model, tc.inTier, got, tc.wantTier)
		}
		if tc.wantTier == "" && strings.Contains(h["x-codex-routing-hint"], ";tier=") {
			t.Fatalf("%s routing hint leaked tier for stripped %q: %q", tc.model, tc.inTier, h["x-codex-routing-hint"])
		}
	}

	// 4. [A1-P0-4] `x-claude-code-parent-session-id` detects subagent and is stripped before egress.
	acc := account(TypeOAuth, `{"access_token":"at-cc","chatgpt_account_id":"acct-cc","installation_id":"77777777-7777-4777-8777-777777777777"}`)
	ccUp, err := p.BuildUpstream(context.Background(), &pluginv1.ExecuteRequest{
		Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponses, ClientProtocol: "anthropic.messages", Model: "gpt-6-sol", Stream: true, ApiKeyId: 1},
		Account: acc,
		InboundHeaders: map[string]string{
			"x-claude-code-session-id":        "22222222-2222-4333-8444-555555555555",
			"x-claude-code-parent-session-id": "11111111-2222-4333-8444-555555555555",
		},
		Body: []byte(`{"model":"gpt-6-sol","input":"subagent task"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if ccUp.GetHeaders()["x-openai-subagent"] == "" || ccUp.GetHeaders()["x-codex-parent-thread-id"] == "" {
		t.Fatalf("x-claude-code-parent-session-id failed to derive subagent lineage: %v", ccUp.GetHeaders())
	}
	if v, ok := ccUp.GetHeaders()["x-claude-code-parent-session-id"]; !ok || v != "" {
		t.Fatalf("x-claude-code-parent-session-id must carry empty removal tombstone before egress: ok=%v v=%q hdrs=%v", ok, v, ccUp.GetHeaders())
	}

	// 5. [A1-P0-5] `rewriteInclude` RLite vs standard allowlists, [A1-P1-3] `input_file` disables RLite auto-upgrade,
	//    [A1-P1-4] `prompt_cache_options` & `access_programs`, [A1-P1-7] `response_format` -> `text.format` + default name,
	//    [A1-P1-8] probe disables telemetry, and [A1-P1-9] `guardian_credits_requested`=="true" & `turn_trigger` <= 128 cap.
	longTrigger := strings.Repeat("x", 129)
	nonRLiteBody := []byte(`{
		"model": "gpt-6-sol",
		"prompt_cache_options": {"ttl": "12h", "rogue": 1},
		"access_programs": {"cyber": "daybreak_blue", "rogue": 2},
		"response_format": {"type": "json_schema", "json_schema": {"strict": true, "schema": {"type": "object"}}},
		"include": ["foo.encrypted_content", "web_search_call.action.sources", "output.encrypted_content"],
		"input": [{"type": "message", "role": "user", "content": [{"type": "input_file", "file_id": "file-1"}, {"type": "input_text", "text": "read pdf"}]}],
		"client_metadata": {
			"guardian_credits_requested": "false",
			"x-codex-turn-metadata": "{\"turn_trigger\":\"` + longTrigger + `\"}"
		}
	}`)
	probeUp, err := p.BuildUpstream(context.Background(), &pluginv1.ExecuteRequest{
		Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponses, Model: "gpt-6-sol", RequestId: "probe-check-1"},
		Account: acc,
		Body:    nonRLiteBody,
	})
	if err != nil {
		t.Fatal(err)
	}
	if probeUp.GetHeaders()["x-openai-internal-codex-responses-lite"] != "" {
		t.Fatalf("input_file request must NOT auto-upgrade to Responses Lite: %v", probeUp.GetHeaders())
	}
	gNonRL := gjson.ParseBytes(probeUp.GetBody())
	if gNonRL.Get("include").Raw != `["reasoning.encrypted_content","web_search_call.action.sources","output.encrypted_content"]` {
		t.Fatalf("standard rewriteInclude mismatch: %s", gNonRL.Get("include").Raw)
	}
	if gNonRL.Get("prompt_cache_options").Raw != `{"ttl":"12h"}` || gNonRL.Get("access_programs").Exists() {
		t.Fatalf("prompt_cache_options keep / access_programs unconditional strip failed: pco=%s ap=%s",
			gNonRL.Get("prompt_cache_options").Raw, gNonRL.Get("access_programs").Raw)
	}
	if gNonRL.Get("text.format.name").Str != "codex_output_schema" || !gNonRL.Get("text.format.schema.properties").IsObject() {
		t.Fatalf("response_format -> text.format migration failed: %s", gNonRL.Get("text").Raw)
	}
	if gNonRL.Get("client_metadata.guardian_credits_requested").Str != "true" {
		t.Fatalf("non-guardian guardian_credits_requested must always be 'true', got %q", gNonRL.Get("client_metadata.guardian_credits_requested").Str)
	}
	tmProbe := gjson.Parse(probeUp.GetHeaders()["x-codex-turn-metadata"])
	if !tmProbe.Get("analytics_enabled").Bool() || tmProbe.Get("turn_trigger").Exists() || tmProbe.Get("workspace_kind").Exists() {
		t.Fatalf("system probe analytics_enabled (follows EffectiveTelemetryEnabled=true) / Codex Desktop omits turn_trigger & workspace_kind failed: %s", tmProbe.Raw)
	}

	// Invalid prompt_cache_options & access_programs are deleted, and RLite drops standard-only include items.
	_, outBadOpts, err := p.buildResponsesPayload(cred, 1, 1, []byte(`{
		"model": "gpt-6-sol",
		"prompt_cache_options": {"ttl": "5m"},
		"access_programs": {"cyber": "invalid_prog"},
		"include": ["web_search_call.action.sources", "foo.encrypted_content", "output.encrypted_content"],
		"input": "hi"
	}`))
	if err != nil {
		t.Fatal(err)
	}
	gBadOpts := gjson.ParseBytes(outBadOpts)
	if gBadOpts.Get("prompt_cache_options").Exists() || gBadOpts.Get("access_programs").Exists() {
		t.Fatalf("invalid prompt_cache_options/access_programs must be deleted: %s", outBadOpts)
	}
	if gBadOpts.Get("include").Raw != `["reasoning.encrypted_content","output.encrypted_content"]` {
		t.Fatalf("RLite rewriteInclude must strip web_search_call.action.sources & foo.encrypted_content: %s", gBadOpts.Get("include").Raw)
	}

	// 6. [A1-P1-1] Guardian preserves top-level `tools` alongside `input[0]=additional_tools`.
	_, outGuardTools, err := p.buildResponsesPayload(cred, 1, 1, []byte(`{
		"model": "gpt-6-sol",
		"tools": [{"type": "function", "name": "approve", "parameters": {"type": "object"}}],
		"input": "review tool call",
		"client_metadata": {"x-openai-subagent": "guardian"}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	gGT := gjson.ParseBytes(outGuardTools)
	if !gGT.Get("tools").IsArray() || gGT.Get("input.0.type").Str != "additional_tools" {
		t.Fatalf("Guardian request must preserve top-level tools alongside input[0]=additional_tools: %s", outGuardTools)
	}

	// 7. [A1-P1-5] `configuration_update` gating & consecutive collapsing, plus [A1-P1-10] item ID & passthrough hygiene.
	_, outNoCU, err := p.buildResponsesPayload(cred, 1, 1, []byte(`{
		"model": "gpt-6-sol",
		"input": [
			{"type": "configuration_update", "reasoning": {"effort": "high"}},
			{"type": "context_compaction", "id": "cmp_ok_1", "internal_chat_message_metadata_passthrough": {"turn_id": "t1"}},
			{"type": "context_compaction", "id": "cmpNoUnderscore"},
			{"type": "agent_message", "id": "amsg_ok_1", "content": []},
			{"type": "agent_message", "id": "amsgNoUnderscore", "content": []},
			{"type": "function_call", "id": "fcNoUnderscore", "call_id": "call_1", "name": "sh", "arguments": "{}"},
			{"type": "message", "role": "user", "content": []}
		]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	gNoCU := gjson.ParseBytes(outNoCU)
	for _, it := range gNoCU.Get("input").Array() {
		if it.Get("type").Str == "configuration_update" {
			t.Fatalf("gpt-6-sol (!supportsReasoningEffortUpdates) must strip configuration_update: %s", outNoCU)
		}
	}
	cmpPT := gNoCU.Get("input.0.internal_chat_message_metadata_passthrough.turn_id").Str
	if gNoCU.Get("input.0.id").Str != "cmp_ok_1" || cmpPT == "" || cmpPT == "t1" ||
		gNoCU.Get("input.1.id").Exists() ||
		gNoCU.Get("input.2.id").Str != "amsg_ok_1" ||
		gNoCU.Get("input.3.id").Exists() ||
		gNoCU.Get("input.4.id").Exists() ||
		gNoCU.Get("input.5.internal_chat_message_metadata_passthrough.content_item_metadata").Exists() {
		t.Fatalf("item ID <prefix>_ or context_compaction/empty-content passthrough hygiene failed: %s", gNoCU.Get("input").Raw)
	}

	_, outCollapseCU, err := p.buildResponsesPayload(cred, 1, 1, []byte(`{
		"model": "gpt-6.3-astra",
		"input": [
			{"type": "configuration_update", "reasoning": {"effort": "low"}},
			{"type": "configuration_update", "reasoning": {"effort": "xhigh"}},
			{"type": "message", "role": "user", "content": "run"}
		]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	gCCU := gjson.ParseBytes(outCollapseCU)
	if len(gCCU.Get("input").Array()) != 2 ||
		gCCU.Get("input.0.type").Str != "configuration_update" ||
		gCCU.Get("input.0.reasoning.effort").Str != "xhigh" {
		t.Fatalf("consecutive configuration_update items must collapse keeping last: %s", gCCU.Get("input").Raw)
	}
}

func TestReasoningReplayIDVerificationRepairAndColdFallback(t *testing.T) {
	t.Setenv("SUB2API_PLUGIN_BIN_DIR", "")
	t.Setenv("SUB2API_CODEX_CLI", "")

	p := newTestPlugin(DefaultEndpoints)
	h := startPlugin(t, p)
	h.Configure(map[string]any{"telemetry_enabled": true}, nil)

	acc := account(TypeDevice, `{"access_token":"at-rs-verify","chatgpt_account_id":"acct-rs-verify","installation_id":"11111111-1111-4111-8111-111111111111"}`)
	acc.Id = 35

	const (
		clientThr   = "01a29000-0000-7000-8000-000000000001"
		trueRsBF    = "rs_0a11223344556677016b2a0100000087d0bd2e92e6b751c400"
		trueRsA     = "rs_0f49a508f4038132016b2a01169e6c87d0bd2e92e6b751c485"
		trueRsUnanc = "rs_0925667d60b77fd8016b2a0151203c87d1a7dd0d959b331d6d"
		wrongRealRs = "rs_0cb8b0d8b354524f016b29c38d9b30dc9376f5406d1f4caff4"
		fakeHexRs   = "rs_748ffca0622324149d6128a27de886f9ced8fe3dcafd29ed27"
		encBF       = "gAAAAABnBF01uJ0yzmX7oYaXjo2r8x0ZuGSiSMqoN6ZkdjjSC7MSHNBDO5BMUI1KrIAr2E-yEsigBlwXF0rhgq11"
		encA        = "gAAAAABoIPOHuJ0yzmX7oYaXjo2r8x0ZuGSiSMqoN6ZkdjjSC7MSHNBDO5BMUI1KrIAr2E-yEsigBlwXF0rhgq6Y"
		encUnanc    = "gAAAAABpKLMNuJ0yzmX7oYaXjo2r8x0ZuGSiSMqoN6ZkdjjSC7MSHNBDO5BMUI1KrIAr2E-yEsigBlwXF0rhgq99"
		encCold     = "gAAAAABqXYZ1uJ0yzmX7oYaXjo2r8x0ZuGSiSMqoN6ZkdjjSC7MSHNBDO5BMUI1KrIAr2E-yEsigBlwXF0rhgq00"
	)

	// Step 1: Dispatch Turn 1 so logicalThreadID is registered, then observe tool-anchored
	// reasoning (encBF -> trueRsBF), message-anchored reasoning (encA -> trueRsA), and unanchored id_binding (encUnanc -> trueRsUnanc).
	up1, err := p.BuildUpstream(context.Background(), &pluginv1.ExecuteRequest{
		Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponses, Model: "gpt-6.3-astra", Stream: true, ApiKeyId: 9},
		Account: acc,
		Body: []byte(`{
			"model": "gpt-6.3-astra",
			"input": [{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "step 1"}]}],
			"client_metadata": {"thread_id": "` + clientThr + `"}
		}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	saltedThr := up1.GetHeaders()["thread-id"]
	saltedTurn := gjson.Parse(up1.GetHeaders()["x-codex-turn-metadata"]).Get("turn_id").Str

	doneObs, _ := json.Marshal(bgtelemetry.BridgeWireObservation{
		Kind:            bgtelemetry.ObsKindTurnDone,
		Transport:       "http",
		Status:          200,
		AccountID:       acc.GetId(),
		ProxyFP:         "direct",
		ThreadID:        saltedThr,
		LogicalThreadID: saltedThr,
		TurnID:          saltedTurn,
		ResponseID:      "resp_step_1",
		CompletedStatus: "completed",
		ObsPayloadWire: bgtelemetry.ObsPayloadWire{
			HasPendingToolCalls: true,
			ReasoningItems: []simstate.ReasoningObservedItem{
				{
					AnchorKind: simstate.ReasoningAnchorCallDirect,
					Anchor:     "call_step_1",
					RawJSON:    `{"type":"reasoning","summary":[],"encrypted_content":"` + encBF + `"}`,
					ItemID:     trueRsBF,
				},
				{
					AnchorKind: simstate.ReasoningAnchorMsgHash,
					Anchor:     "deadbeefdeadbeefdeadbeefdeadbeef",
					RawJSON:    `{"type":"reasoning","summary":[],"encrypted_content":"` + encA + `"}`,
					ItemID:     trueRsA,
				},
				{
					AnchorKind: simstate.ReasoningAnchorIDBinding,
					Anchor:     codexprim.ShortSHA256Hex(encUnanc, 16),
					ItemID:     trueRsUnanc,
				},
			},
		},
	})
	p.Simulator().ObserveBridgeLine(doneObs)
	if err := p.Simulator().Flush(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Step 2: Replay on the same thread testing all 4 cases in one input[]:
	//   - [1] Backfilled reasoning before call_step_1 (client omitted reasoning entirely) -> restored with "type" 1st, "id": trueRsBF 2nd!
	//   - [4] Mismatched real Flake ID (wrongRealRs + encA) -> repaired to trueRsA!
	//   - [5] Synthetic 50-hex ID (fakeHexRs + encUnanc) -> repaired to trueRsUnanc!
	//   - [6] Cold/cross-channel unknown ciphertext (wrongRealRs + encCold) -> outer "id" stripped, encCold preserved!
	up2, err := p.BuildUpstream(context.Background(), &pluginv1.ExecuteRequest{
		Meta:    &pluginv1.RequestMeta{Protocol: ProtocolResponses, Model: "gpt-6.3-astra", Stream: true, ApiKeyId: 9},
		Account: acc,
		Body: []byte(`{
			"model": "gpt-6.3-astra",
			"input": [
				{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "step 1"}]},
				{"type": "function_call", "call_id": "call_step_1", "name": "sh", "arguments": "{}"},
				{"type": "function_call_output", "call_id": "call_step_1", "output": "ok"},
				{"type": "reasoning", "id": "` + wrongRealRs + `", "summary": [], "encrypted_content": "` + encA + `"},
				{"type": "reasoning", "id": "` + fakeHexRs + `", "summary": [], "encrypted_content": "` + encUnanc + `"},
				{"type": "reasoning", "id": "` + wrongRealRs + `", "summary": [], "encrypted_content": "` + encCold + `"},
				{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "step 2"}]}
			],
			"client_metadata": {"thread_id": "` + clientThr + `"}
		}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	assertNoDuplicateKeys(t, "reasoning replay verification", up2.GetBody())
	g2 := gjson.ParseBytes(up2.GetBody())

	// [1] Backfilled reasoning item gets authentic trueRsBF with "type" 1st and "id" 2nd.
	bf := g2.Get("input.1")
	if bf.Get("type").Str != "reasoning" || bf.Get("id").Str != trueRsBF || bf.Get("encrypted_content").Str != encBF ||
		!strings.HasPrefix(bf.Raw, `{"type":"reasoning","id":"`+trueRsBF+`"`) {
		t.Fatalf("backfilled reasoning ID/order mismatch: %s", bf.Raw)
	}
	// [4] Mismatched real Flake ID (wrongRealRs + encA) repaired to trueRsA.
	if got := g2.Get("input.4.id").Str; got != trueRsA {
		t.Fatalf("mismatched real Flake rs_ ID not repaired: got %q, want %q (raw=%s)", got, trueRsA, g2.Get("input.4").Raw)
	}
	// [5] Synthetic 50-hex ID (fakeHexRs + encUnanc) repaired via unanchored id_binding to trueRsUnanc.
	if got := g2.Get("input.5.id").Str; got != trueRsUnanc {
		t.Fatalf("unanchored id_binding rs_ ID not repaired: got %q, want %q (raw=%s)", got, trueRsUnanc, g2.Get("input.5").Raw)
	}
	// [6] Cold/cross-channel unverified empty-summary reasoning item (wrongRealRs + encCold) is safely filtered out
	// so orphan foreign ciphertexts never trigger upstream decryption warnings, while same-account thr:rs items stay intact.
	if strings.Contains(string(up2.GetBody()), encCold) || len(g2.Get("input").Array()) != 7 ||
		g2.Get("input.6.role").Str != "user" || g2.Get("input.6.content.0.text").Str != "step 2" {
		t.Fatalf("cold unverified orphan reasoning item must be filtered out while keeping step 2 user message: %s", g2.Get("input").Raw)
	}
}
