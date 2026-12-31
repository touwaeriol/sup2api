package codex

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
)

// The hub judges the tier from the seed before it dials the upstream, so a value
// it would refuse must not get lost on the way.
func TestWSInitSeedKeepsServiceTier(t *testing.T) {
	seedOf := func(t *testing.T, model, tier string) gjson.Result {
		t.Helper()
		body := `{"type":"response.create","input":"hi"}`
		if tier != "" {
			body = fmt.Sprintf(`{"type":"response.create","input":"hi","service_tier":%s}`, tier)
		}
		raw, err := base64.RawURLEncoding.DecodeString(encodeWSInitHeader([]byte(body), gjson.Parse(body), model))
		if err != nil || len(raw) > maxWSSeedJSONBytes || !gjson.ValidBytes(raw) {
			t.Fatalf("seed of tier %.40s: %d bytes, err %v: %s", tier, len(raw), err, raw)
		}
		return gjson.GetBytes(raw, "service_tier")
	}
	long := strings.Repeat("9", 4000)
	for _, model := range []string{
		"gpt-6-sol",
		strings.Repeat("\"\x01\x02\\", 1024), // only the last-resort seed fits
	} {
		for _, tc := range []struct{ tier, want string }{
			{"", ""},
			{"null", ""},
			{`""`, ""},
			{`" ultrafast "`, `"ultrafast"`},
			{"5", "5"},
			{"false", "false"},
			{"true", "true"},
			{long, "0"},
			{`["fast"]`, "0"},
			{`{"tier":"` + long + `"}`, "0"},
			{`"` + long + `"`, `"` + long[:maxWSShortTokenBytes] + `"`},
		} {
			if got := seedOf(t, model, tc.tier).Raw; got != tc.want {
				t.Errorf("model %.8q, tier %.40s: seed carries %q, want %q", model, tc.tier, got, tc.want)
			}
		}
		if got := seedOf(t, model, `"`+strings.Repeat(`\u0001`, 4000)+`"`); got.Type != gjson.String || got.Str == "" {
			t.Errorf("model %.8q: an escaped tier is lost: %s", model, got.Raw)
		}
	}
}

func TestWSInitSkipsAndStripsAlignedSyntheticContextBlocks(t *testing.T) {
	bigPad := strings.Repeat("x", 1200)
	body := `{
		"type": "response.create",
		"model": "gpt-6.3-astra",
		"input": [
			{"role":"developer","content":"base instructions"},
			{"role":"user","content":"<environment_context>` + bigPad + `</environment_context>"},
			{"role":"user","content":"<permissions instructions>sandbox-mode: workspace-write</permissions instructions>"},
			{"role":"user","content":"<collaboration_mode>plan</collaboration_mode>"},
			{"role":"user","content":"<skill>git</skill>"},
			{"role":"user","content":"<skills_instructions>` + bigPad + `</skills_instructions>"},
			{"role":"user","content":"<plugins_instructions>` + bigPad + `</plugins_instructions>"},
			{"role":"user","content":"<app-context editor=\"cursor\">` + bigPad + `</app-context>"},
			{"role":"user","content":"<apps_instructions>` + bigPad + `</apps_instructions>"},
			{"role":"user","content":"<realtime_conversation mode=\"voice\">active</realtime_conversation>"},
			{"role":"user","content":"<turn_aborted>user hit esc</turn_aborted>"},
			{"role":"user","content":"<time_reminder>2026-12-30</time_reminder>"},
			{"role":"user","content":"<current_time_reminder>20:00Z</current_time_reminder>"},
			{"role":"user","content":"<current_time_unavailable>none</current_time_unavailable>"},
			{"role":"user","content":"<user_shell_command>ls -la</user_shell_command>"},
			{"role":"user","content":"<budget_reminder>80%</budget_reminder>"},
			{"role":"user","content":"<rollout_budget>100</rollout_budget>"},
			{"role":"user","content":"<context_window_reminder>50k</context_window_reminder>"},
			{"role":"user","content":"<context_window>200k</context_window>"},
			{"role":"user","content":"<local-command-caveat>Caveat: local slash command output</local-command-caveat>"},
			{"role":"user","content":"<context_note>auto-injected note</context_note>"},
			{"role":"user","content":"<image name=\"screen.png\">"},
			{"role":"user","content":"<local-command-caveat>inline caveat</local-command-caveat>\n<context_note>inline note</context_note>\nFix the sticky routing bug in gateway"},
			{"role":"assistant","content":[{"type":"output_text","text":"working on it"}]},
			{"role":"user","content":[{"type":"input_text","text":"<skills_instructions>unclosed truncated block ` + bigPad + `"},{"type":"input_text","text":"Run all unit tests"}]}
		]
	}`

	encoded := encodeWSInitHeader([]byte(body), gjson.Parse(body), "gpt-6.3-astra")
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || len(raw) > maxWSSeedJSONBytes || !gjson.ValidBytes(raw) {
		t.Fatalf("ws-init seed invalid or over %dB: len=%d err=%v raw=%s", maxWSSeedJSONBytes, len(raw), err, raw)
	}
	doc := gjson.ParseBytes(raw)
	if got := doc.Get("first_user_sample").Str; got != "Fix the sticky routing bug in gateway" {
		t.Fatalf("first_user_sample = %q, want clean user prompt; full seed=%s", got, raw)
	}
	turns := doc.Get("user_turn_texts").Array()
	if len(turns) != 2 || turns[0].Str != "Fix the sticky routing bug in gateway" || turns[1].Str != "Run all unit tests" {
		t.Fatalf("user_turn_texts = %v, want exact 2 real user prompts; full seed=%s", turns, raw)
	}
}

func TestImageTurnIDPassHeaderForwardedAcrossGatewayAndBuildUpstream(t *testing.T) {
	if !slices.Contains(PassHeaders, "x-codex-image-turn-id") {
		t.Fatalf("PassHeaders missing x-codex-image-turn-id: %v", PassHeaders)
	}
	var m manifest.Manifest
	if err := json.Unmarshal(testManifest, &m); err != nil {
		t.Fatalf("unmarshal manifest.json: %v", err)
	}
	for _, at := range m.AccountTypes {
		clientHdrs := at.Platforms[0].ClientHeaders(nil)
		if !slices.Contains(clientHdrs, "x-codex-image-turn-id") {
			t.Fatalf("accountType %s ClientHeaders missing x-codex-image-turn-id: %v", at.ID, clientHdrs)
		}
	}

	p := newTestPlugin(defaultHubURL)
	turnID := "01970000-0000-7000-8000-000000009999"
	inbound := map[string]string{
		"X-Codex-Image-Turn-Id": turnID,
		"X-Codex-Turn-Metadata": `{"thread_id":"01970000-0000-7000-8000-000000001111","turn_id":"` + turnID + `"}`,
	}
	for _, acctType := range []string{TypeOAuth, TypeDevice} {
		for _, ep := range []string{"images_generations", "images_edits"} {
			up, err := p.BuildUpstream(context.Background(), &pluginv1.ExecuteRequest{
				Account: account(acctType, deviceCreds),
				Meta: &pluginv1.RequestMeta{
					RequestId:        "req-img-1",
					Protocol:         ProtocolImages,
					ClientProtocol:   ProtocolImages,
					Endpoint:         ep,
					UpstreamEndpoint: ep,
					Model:            DefaultImageModel,
					UserId:           11,
					ApiKeyId:         22,
				},
				InboundHeaders: inbound,
				Body:           []byte(`{"model":"gpt-image-2","prompt":"draw a cat"}`),
			})
			if err != nil {
				t.Fatalf("BuildUpstream(%s, %s): %v", acctType, ep, err)
			}
			if got := up.GetDefaultHeaders()["x-codex-image-turn-id"]; got != turnID {
				t.Fatalf("BuildUpstream(%s, %s) defaultHeaders[x-codex-image-turn-id] = %q, want %q (defaultHeaders=%v)",
					acctType, ep, got, turnID, up.GetDefaultHeaders())
			}
		}
	}
}

func TestWSInitGenericBoundedSeedExtractionAndSessionHeaderPassthrough(t *testing.T) {
	p := newTestPlugin(defaultHubURL)
	hugePad := strings.Repeat(" padding-text", 350) // forces marshalBoundedWSInitSeed sample truncation

	buildWS := func(t *testing.T, hdrs map[string]string, body string) (*pluginv1.UpstreamRequest, gjson.Result) {
		t.Helper()
		up, err := p.BuildUpstream(context.Background(), &pluginv1.ExecuteRequest{
			Account: account(TypeOAuth, deviceCreds),
			Meta: &pluginv1.RequestMeta{
				RequestId:      "req-ws-seed",
				Protocol:       ProtocolResponsesWS,
				ClientProtocol: ProtocolResponsesWS,
				Endpoint:       "responses_websocket",
				Model:          "gpt-6.3-astra",
				UserId:         11,
				ApiKeyId:       22,
			},
			InboundHeaders: hdrs,
			Body:           []byte(body),
		})
		if err != nil {
			t.Fatalf("BuildUpstream(ws): %v", err)
		}
		enc := up.GetDefaultHeaders()[HeaderHubWSInit]
		raw, err := base64.RawURLEncoding.DecodeString(enc)
		if err != nil || len(raw) > maxWSSeedJSONBytes || !gjson.ValidBytes(raw) {
			t.Fatalf("invalid WS-Init header (len=%d err=%v): %s", len(raw), err, raw)
		}
		return up, gjson.ParseBytes(raw)
	}

	t.Run("lossless_generic_session_keys_and_anchors", func(t *testing.T) {
		hdrs := map[string]string{
			"X-Claude-Code-Session-Id":        "550e8400-e29b-41d4-a716-446655440000",
			"X-Claude-Code-Parent-Agent-Id":   "agent-worker-42",
			"X-Claude-Code-Parent-Session-Id": "11111111-2222-4333-8444-555555555555",
		}
		body := `{
			"type": "response.create",
			"model": "gpt-6.3-astra",
			"prompt_cache_key": "pck-generic-01",
			"conversation_id": "conv-generic-01",
			"instructions": "You are a codebase exploration specialist. Keep answers concise.",
			"input": [
				{"role":"developer","content":"Workspace rule: run tests before committing."},
				{"role":"system","content":[{"type":"input_text","text":"System anchor context."}]},
				{"role":"user","content":"<environment_context>cwd=/repo</environment_context>"},
				{"role":"user","content":"Inspect sticky session routing in gateway"}
			]
		}`
		up, doc := buildWS(t, hdrs, body)
		if doc.Get("claude_task_subagent").Exists() {
			t.Fatalf("ws_init must stay client-agnostic and omit claude_task_subagent: %s", doc.Raw)
		}
		if doc.Get("prompt_cache_key").Str != "pck-generic-01" ||
			doc.Get("conversation_id").Str != "conv-generic-01" ||
			doc.Get("first_user_sample").Str != "Inspect sticky session routing in gateway" ||
			len(doc.Get("leading_anchor_items").Array()) != 2 ||
			doc.Get("leading_anchor_items.0.role").Str != "developer" ||
			doc.Get("leading_anchor_items.0.text").Str != "Workspace rule: run tests before committing." ||
			doc.Get("leading_anchor_items.1.role").Str != "system" ||
			doc.Get("leading_anchor_items.1.text").Str != "System anchor context." {
			t.Fatalf("unexpected generic anchor extraction: %s", doc.Raw)
		}
		// Inbound session headers are forwarded verbatim through passHeaders without prompt sniffing.
		dh := up.GetDefaultHeaders()
		if dh["x-claude-code-session-id"] != "550e8400-e29b-41d4-a716-446655440000" ||
			dh["x-claude-code-parent-agent-id"] != "agent-worker-42" ||
			dh["x-claude-code-parent-session-id"] != "11111111-2222-4333-8444-555555555555" {
			t.Fatalf("inbound session passHeaders not forwarded verbatim: %v", dh)
		}
	})

	t.Run("bounded_under_2500B_preserves_keys_and_trimmed_anchors", func(t *testing.T) {
		body := `{
			"type": "response.create",
			"model": "gpt-6.3-astra",
			"prompt_cache_key": "pck-bounded-02",
			"conversation_id": "conv-bounded-02",
			"instructions": "General project instructions.` + hugePad + `",
			"tools": [{"type":"function","name":"Read"},{"type":"function","name":"Task"}],
			"input": [
				{"role":"developer","content":"Developer anchor prefix` + hugePad + `"},
				{"role":"user","content":"Audit repository boundaries` + hugePad + `"}
			]
		}`
		_, doc := buildWS(t, nil, body)
		if doc.Get("claude_task_subagent").Exists() {
			t.Fatalf("ws_init must omit claude_task_subagent: %s", doc.Raw)
		}
		if doc.Get("prompt_cache_key").Str != "pck-bounded-02" ||
			doc.Get("conversation_id").Str != "conv-bounded-02" ||
			!doc.Get("has_tools").Bool() ||
			!strings.HasPrefix(doc.Get("leading_anchor_items.0.text").Str, "Developer anchor prefix") ||
			!strings.HasPrefix(doc.Get("first_user_sample").Str, "Audit repository boundaries") {
			t.Fatalf("bounded WS-Init lost session keys or anchor prefixes: %s", doc.Raw)
		}
	})
}
