package httpapi

import (
	"encoding/base64"
	"testing"

	"github.com/tidwall/gjson"
)

func TestBuildSyntheticWSInitPayloadPreservesRawJSONObjects(t *testing.T) {
	t.Parallel()

	rawSeed := `{
		"type": "response.create",
		"model": "gpt-5.4-codex",
		"service_tier": "priority",
		"prompt_cache_key": "pck-123",
		"previous_response_id": "resp_prev_1",
		"conversation_id": "conv_id_1",
		"conversation": {"id": "conv_obj_1"},
		"user": "usr_1",
		"metadata_user_id": "user_acc_session_550e8400-e29b-41d4-a716-446655440000",
		"generate": true,
		"reasoning": {"effort": "high", "summary": "auto"},
		"has_turn_input": true,
		"instructions_sample": "Focus on correctness.",
		"first_user_sample": "inspect main.go",
		"claude_task_subagent": true,
		"client_metadata": {"x-codex-turn-metadata": "{\"turn_id\":\"t1\"}", "ide": "vscode"}
	}`
	encoded := base64.RawURLEncoding.EncodeToString([]byte(rawSeed))

	synth, err := buildSyntheticWSInitPayload(encoded)
	if err != nil {
		t.Fatalf("buildSyntheticWSInitPayload error: %v", err)
	}
	if !gjson.ValidBytes(synth) {
		t.Fatalf("synthetic payload is not valid JSON: %s", synth)
	}

	reasoning := gjson.GetBytes(synth, "reasoning")
	if !reasoning.IsObject() || reasoning.Get("effort").Str != "high" || reasoning.Get("summary").Str != "auto" {
		t.Fatalf("reasoning must be preserved as JSON object (not base64 string), got type=%v raw=%s", reasoning.Type, reasoning.Raw)
	}

	clientMeta := gjson.GetBytes(synth, "client_metadata")
	if !clientMeta.IsObject() || clientMeta.Get("ide").Str != "vscode" || clientMeta.Get("x-codex-turn-metadata").Str != `{"turn_id":"t1"}` {
		t.Fatalf("client_metadata must be preserved as JSON object (not base64 string), got type=%v raw=%s", clientMeta.Type, clientMeta.Raw)
	}

	conv := gjson.GetBytes(synth, "conversation")
	if !conv.IsObject() || conv.Get("id").Str != "conv_obj_1" {
		t.Fatalf("conversation must be preserved as JSON object (not base64 string), got type=%v raw=%s", conv.Type, conv.Raw)
	}

	if got := gjson.GetBytes(synth, "metadata.user_id").Str; got != "user_acc_session_550e8400-e29b-41d4-a716-446655440000" {
		t.Fatalf("metadata.user_id = %q", got)
	}
	if got := gjson.GetBytes(synth, "input.0.content.0.text").Str; got != "inspect main.go" {
		t.Fatalf("input[0].content[0].text = %q, want %q", got, "inspect main.go")
	}
	if got := gjson.GetBytes(synth, "tools.0.name").Str; got != "Read" {
		t.Fatalf("claude_task_subagent tools[0].name = %q, want Read", got)
	}

	// Also verify prewarm / has_turn_input=false produces empty input array [].
	noInputEncoded := base64.RawURLEncoding.EncodeToString([]byte(`{"model":"gpt-5.4-codex","has_turn_input":false,"reasoning":null}`))
	noInputSynth, err := buildSyntheticWSInitPayload(noInputEncoded)
	if err != nil {
		t.Fatalf("buildSyntheticWSInitPayload(noInput) error: %v", err)
	}
	inRes := gjson.GetBytes(noInputSynth, "input")
	if !inRes.IsArray() || len(inRes.Array()) != 0 {
		t.Fatalf("expected empty input array [], got %s", inRes.Raw)
	}
	if gjson.GetBytes(noInputSynth, "reasoning").Exists() {
		t.Fatalf("expected null reasoning to be omitted, got %s", noInputSynth)
	}

	// Lossless WS-Init parity fields: leading_anchor_items, user_turn_texts, has_tools, metadata map, reasoning_effort.
	losslessSeed := `{
		"model": "gpt-5.4-codex",
		"reasoning_effort": "xhigh",
		"has_tools": true,
		"instructions_sample": "Summarize the topic in 3 words.",
		"metadata": {
			"user_id": "usr_meta_1",
			"session_id": "sess_meta_1",
			"conversation_id": "conv_meta_1",
			"thread_id": "thr_meta_1"
		},
		"leading_anchor_items": [
			{"role": "developer", "text": "Follow repository rules."},
			{"role": "system", "text": "Never use unsafe pointers."}
		],
		"user_turn_texts": [
			"first real user prompt",
			"second real user follow-up"
		]
	}`
	losslessSynth, err := buildSyntheticWSInitPayload(base64.RawURLEncoding.EncodeToString([]byte(losslessSeed)))
	if err != nil {
		t.Fatalf("buildSyntheticWSInitPayload(lossless) error: %v", err)
	}
	if gjson.GetBytes(losslessSynth, "reasoning_effort").Str != "xhigh" {
		t.Fatalf("expected top-level reasoning_effort=xhigh, got %s", losslessSynth)
	}
	if gjson.GetBytes(losslessSynth, "tools.0.name").Str != "workspace_tool" {
		t.Fatalf("expected has_tools placeholder workspace_tool, got %s", losslessSynth)
	}
	if gjson.GetBytes(losslessSynth, "metadata.session_id").Str != "sess_meta_1" ||
		gjson.GetBytes(losslessSynth, "metadata.conversation_id").Str != "conv_meta_1" ||
		gjson.GetBytes(losslessSynth, "metadata.thread_id").Str != "thr_meta_1" ||
		gjson.GetBytes(losslessSynth, "metadata.user_id").Str != "usr_meta_1" {
		t.Fatalf("metadata map was not preserved: %s", losslessSynth)
	}
	inItems := gjson.GetBytes(losslessSynth, "input").Array()
	if len(inItems) != 4 ||
		inItems[0].Get("role").Str != "developer" || inItems[0].Get("content.0.text").Str != "Follow repository rules." ||
		inItems[1].Get("role").Str != "system" || inItems[1].Get("content.0.text").Str != "Never use unsafe pointers." ||
		inItems[2].Get("role").Str != "user" || inItems[2].Get("content.0.text").Str != "first real user prompt" ||
		inItems[3].Get("role").Str != "user" || inItems[3].Get("content.0.text").Str != "second real user follow-up" {
		t.Fatalf("unexpected lossless input items: %s", losslessSynth)
	}

	// Fallback to first_user_text when user_turn_texts is absent.
	fallbackSeed := base64.RawURLEncoding.EncodeToString([]byte(`{"model":"gpt-5.4-codex","first_user_text":"fallback user turn"}`))
	fallbackSynth, err := buildSyntheticWSInitPayload(fallbackSeed)
	if err != nil || gjson.GetBytes(fallbackSynth, "input.0.content.0.text").Str != "fallback user turn" {
		t.Fatalf("first_user_text fallback failed: err=%v body=%s", err, fallbackSynth)
	}

	// Empty object {} with no real turn and no instructions/model must NOT synthesize "__ws_turn__".
	emptySynth, err := buildSyntheticWSInitPayload(base64.RawURLEncoding.EncodeToString([]byte(`{}`)))
	if err != nil || len(emptySynth) != 0 {
		t.Fatalf("expected empty seed {} to produce nil payload (no __ws_turn__), got err=%v body=%s", err, emptySynth)
	}

	// Explicit has_history=true on a single-sample seed preserves history signal for WS handshake slot resolution,
	// and claude_task_subagent=true preserves caller tools array when explicitly provided.
	histSubSeed := base64.RawURLEncoding.EncodeToString([]byte(`{
		"model": "gpt-5.4-codex",
		"first_user_sample": "continue tool loop",
		"has_history": true,
		"claude_task_subagent": true,
		"tools": [{"type": "function", "name": "TodoWrite"}]
	}`))
	histSubSynth, err := buildSyntheticWSInitPayload(histSubSeed)
	if err != nil {
		t.Fatalf("buildSyntheticWSInitPayload(histSubSeed) error: %v", err)
	}
	if gjson.GetBytes(histSubSynth, "tools.0.name").Str != "TodoWrite" {
		t.Fatalf("expected explicit TodoWrite tool preserved on claude_task_subagent seed, got %s", histSubSynth)
	}
	histItems := gjson.GetBytes(histSubSynth, "input").Array()
	if len(histItems) != 2 || histItems[1].Get("role").Str != "assistant" {
		t.Fatalf("expected synthetic assistant history item when has_history=true, got %s", histSubSynth)
	}

	// Expanded 10-signature parity with wiredisguise/claude_subagent.go: existing signature in instructions_sample
	// must not be double-prefixed with claudeSubagentPromptMarker.
	for _, sig := range []string{
		"You are an agent for the coding agent.",
		"You are a subagent working on tests.",
		"Context: running as a subagent.",
		"Role: codebase exploration specialist.",
	} {
		sigSeed := base64.RawURLEncoding.EncodeToString([]byte(`{"model":"gpt-5.4-codex","claude_task_subagent":true,"instructions_sample":"` + sig + `"}`))
		sigSynth, err := buildSyntheticWSInitPayload(sigSeed)
		if err != nil {
			t.Fatalf("buildSyntheticWSInitPayload(%q) error: %v", sig, err)
		}
		if gotInstr := gjson.GetBytes(sigSynth, "instructions").Str; gotInstr != sig {
			t.Fatalf("expected recognized subagent signature %q preserved verbatim without duplicate marker prefix, got %q", sig, gotInstr)
		}
	}
}
