package codex

import (
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"
)

func TestNoDefaultPromptOrEnvironmentContextInjectionWithStableCachePrefix(t *testing.T) {
	p := newTestPlugin(testEndpoints("https://chatgpt.com"))
	acc1 := credentials{AccessToken: "at-1", ChatGPTAccountID: "acct-1", InstallationID: "11111111-1111-4111-8111-111111111111"}
	acc2 := credentials{AccessToken: "at-2", ChatGPTAccountID: "acct-2", InstallationID: "22222222-2222-4222-8222-222222222222"}

	nonCodexHeaders := map[string]string{
		"user-agent": "claude-cli/2.1.0 (external, cli)",
	}

	turn1 := []byte(`{"model":"gpt-6-sol","prompt_cache_key":"conv-cache-1","instructions":"Reply in JSON.","input":[{"role":"system","content":"Schema v1"},{"role":"user","content":"first turn"}]}`)
	turn2 := []byte(`{"model":"gpt-6-sol","prompt_cache_key":"conv-cache-1","instructions":"Reply in JSON.","input":[{"role":"system","content":"Schema v1"},{"role":"user","content":"first turn"},{"role":"assistant","content":[{"type":"output_text","text":"{\"ok\":true}"}]},{"role":"user","content":"second turn"}]}`)

	_, b1, err := p.buildResponsesPayloadWithHeaders(acc1, 10, 5, nonCodexHeaders, turn1)
	if err != nil {
		t.Fatal(err)
	}
	_, b2, err := p.buildResponsesPayloadWithHeaders(acc1, 10, 5, nonCodexHeaders, turn2)
	if err != nil {
		t.Fatal(err)
	}
	_, bAcc2, err := p.buildResponsesPayloadWithHeaders(acc2, 20, 5, nonCodexHeaders, turn1)
	if err != nil {
		t.Fatal(err)
	}

	g1 := gjson.ParseBytes(b1)
	g2 := gjson.ParseBytes(b2)
	gAcc2 := gjson.ParseBytes(bAcc2)

	// No default `You are Codex...` or `<environment_context>` items are injected;
	// only caller's `instructions` (promoted to `developer`), `system` -> `developer`,
	// and `user` items appear.
	if strings.Contains(string(b1), "You are Codex") || strings.Contains(string(b1), "<environment_context>") {
		t.Fatalf("must not inject synthetic prompt or environment_context: %s", b1)
	}
	if g1.Get("input.#").Int() != 3 ||
		g1.Get("input.0.role").Str != "developer" || g1.Get("input.0.content.0.text").Str != "Reply in JSON." ||
		g1.Get("input.1.type").Str != "message" || g1.Get("input.1.role").Str != "developer" || g1.Get("input.1.content.0.text").Str != "Schema v1" ||
		g1.Get("input.2.type").Str != "message" || g1.Get("input.2.role").Str != "user" || g1.Get("input.2.content.0.text").Str != "first turn" {
		t.Fatalf("unexpected input layout: %s", b1)
	}

	// Prefix IDs (input[0..2]) stay byte-for-byte identical across Turn 1 and Turn 2 on acc1
	// while remaining strictly isolated on acc2.
	for i := range 3 {
		path := "input." + string(rune('0'+i))
		if g1.Get(path).Raw != g2.Get(path).Raw {
			t.Fatalf("turn1 vs turn2 prefix mismatch at %s:\nturn1=%s\nturn2=%s", path, g1.Get(path).Raw, g2.Get(path).Raw)
		}
		if g1.Get(path+".id").Str == gAcc2.Get(path+".id").Str {
			t.Fatalf("account 1 and account 2 shared %s.id = %q", path, g1.Get(path+".id").Str)
		}
	}
}

func TestInputItemIDSanitizationAndAccountSaltedHashing(t *testing.T) {
	p := newTestPlugin(testEndpoints("https://chatgpt.com"))
	acc1 := credentials{AccessToken: "at-1", ChatGPTAccountID: "acct-1", InstallationID: "11111111-1111-4111-8111-111111111111"}
	acc2 := credentials{AccessToken: "at-2", ChatGPTAccountID: "acct-2", InstallationID: "22222222-2222-4222-8222-222222222222"}

	// Simulate a request containing non-standard client IDs (`item_fake_ttft_*`, `chatcmpl-*`, numeric, wrong prefix)
	// alongside server replay items with both invalid (`item_fake_ttft_*`, unencrypted `rs_*`, overlong) and valid IDs.
	overlongMsgID := "msg_" + strings.Repeat("a", 65)
	req := []byte(`{
		"model": "gpt-6-sol",
		"client_metadata": {"session_id": "019ab73f-ef00-7abc-8def-0123456789ab"},
		"input": [
			{"id": "item_fake_ttft_dev001", "type": "message", "role": "system", "content": "sys"},
			{"id": "item_fake_ttft_dn96w503ga5c", "type": "message", "role": "user", "content": "hello"},
			{"id": "at_019ab73f-ef00-7abc-8def-0123456789ab", "type": "message", "role": "user", "content": "wrong prefix on user"},
			{"id": 12345, "type": "message", "role": "user", "content": "numeric id"},
			{"id": "item_fake_ttft_asst1", "call_id": "stray_call", "type": "message", "role": "assistant", "content": [{"type": "output_text", "text": "hi"}]},
			{"id": "` + overlongMsgID + `", "type": "message", "role": "assistant", "content": [{"type": "output_text", "text": "too long"}]},
			{"id": "msg_valid_assistant_1", "type": "message", "role": "assistant", "content": [{"type": "output_text", "text": "kept"}]},
			{"id": "item_fake_ttft_rs1", "type": "reasoning", "summary": []},
			{"id": "rs_unencrypted_404", "type": "reasoning", "summary": []},
			{"id": "rs_corrupted_downstream_id", "type": "reasoning", "summary": [], "encrypted_content": "gAAAAABoIPOHuJ0yzmX7oYaXjo2r8x0ZuGSiSMqoN6ZkdjjSC7MSHNBDO5BMUI1KrIAr2E-yEsigBlwXF0rhgq6Y"},
			{"id": "item_fake_ttft_fc1", "type": "function_call", "call_id": "call_keep_1", "name": "bash", "arguments": "{}"},
			{"id": "fc_valid_1", "type": "function_call", "call_id": "call_keep_2", "name": "bash", "arguments": "{}"},
			{"id": "item_fake_ttft_fco1", "type": "function_call_output", "call_id": "call_keep_1", "output": "ok"},
			{"id": "bad_ctc", "type": "custom_tool_call", "call_id": "ctc_1", "name": "edit", "input": "x"},
			{"id": "ctc_valid_1", "type": "custom_tool_call", "call_id": "ctc_2", "name": "edit", "input": "x"},
			{"id": "bad_ws", "type": "web_search_call", "status": "completed"},
			{"id": "ws_valid_1", "type": "web_search_call", "status": "completed"},
			{"id": "rs_foreign_provider", "type": "reasoning", "encrypted_content": "EqgfCioIARgBIiQ3YTAwMjY1Mi1mZjM5LTQ1NGUtODgxNC1kNjNjNTk1ZWI3Y2MSDOm"}
		]
	}`)

	_, b1, err := p.buildResponsesPayload(acc1, 10, 5, req)
	if err != nil {
		t.Fatal(err)
	}
	_, b1Again, err := p.buildResponsesPayload(acc1, 10, 5, req)
	if err != nil {
		t.Fatal(err)
	}
	_, b2, err := p.buildResponsesPayload(acc2, 20, 5, req)
	if err != nil {
		t.Fatal(err)
	}

	g1 := gjson.ParseBytes(b1)
	g1Again := gjson.ParseBytes(b1Again)
	g2 := gjson.ParseBytes(b2)

	// 1. Client items with non-standard IDs are deterministically hashed into `msg_<uuidv5>` / `msg_<uuidv7>` and salted per account.
	devID := g1.Get("input.0.id").Str
	userFakeID := g1.Get("input.1.id").Str
	userWrongPfxID := g1.Get("input.2.id").Str
	userNumID := g1.Get("input.3.id").Str

	if !strings.HasPrefix(devID, "msg_") || len(devID) != 40 || devID != g1Again.Get("input.0.id").Str || devID == g2.Get("input.0.id").Str {
		t.Fatalf("developer non-standard id mapping failed: acc1=%q acc2=%q", devID, g2.Get("input.0.id").Str)
	}
	for idx, gotID := range map[int]string{1: userFakeID, 2: userWrongPfxID, 3: userNumID} {
		pStr := "input." + string(rune('0'+idx)) + ".id"
		if !strings.HasPrefix(gotID, "msg_") || strings.HasPrefix(gotID, "msg_input_") || len(gotID) != 40 {
			t.Fatalf("%s = %q, want msg_<uuidv7>", pStr, gotID)
		}
		if _, ver, ok := parseUUIDBytes(strings.TrimPrefix(gotID, "msg_")); !ok || ver != 7 {
			t.Fatalf("%s = %q is not valid UUIDv7", pStr, gotID)
		}
		if gotID != g1Again.Get(pStr).Str || gotID == g2.Get(pStr).Str {
			t.Fatalf("%s determinism/isolation failed: run1=%q run2=%q acc2=%q", pStr, gotID, g1Again.Get(pStr).Str, g2.Get(pStr).Str)
		}
	}

	// 2. Client-allocated `function_call_output` (index 12) maps non-standard id -> `fco_<uuidv7>`;
	//    server/replay items strip invalid/unencrypted/overlong IDs and stray `call_id` on messages while keeping valid IDs.
	fcoID := g1.Get("input.12.id").Str
	if !strings.HasPrefix(fcoID, "fco_") || len(fcoID) != 40 || fcoID != g1Again.Get("input.12.id").Str || fcoID == g2.Get("input.12.id").Str {
		t.Fatalf("function_call_output non-standard id mapping failed: acc1=%q acc2=%q", fcoID, g2.Get("input.12.id").Str)
	}
	for _, strippedIdx := range []int{4, 5, 7, 9, 10, 13, 15, 17} {
		item := g1.Get("input").Array()[strippedIdx]
		if item.Get("id").Exists() {
			t.Fatalf("input[%d].id = %q should have been stripped: %s", strippedIdx, item.Get("id").Raw, item.Raw)
		}
	}
	if gotEnc := g1.Get("input.9.encrypted_content").Str; !strings.HasPrefix(gotEnc, "gAAAAABoIPOH") {
		t.Fatalf("valid OpenAI encrypted_content should be preserved on rs_* item, got %s", g1.Get("input.9").Raw)
	}
	if g1.Get("input.7.encrypted_content").Type != gjson.Null || g1.Get("input.8.encrypted_content").Type != gjson.Null {
		t.Fatalf("unencrypted reasoning items must serialize encrypted_content: null, got %s / %s", g1.Get("input.7").Raw, g1.Get("input.8").Raw)
	}
	if g1.Get("input.17.encrypted_content").Type != gjson.Null || !g1.Get("input.17.summary").IsArray() {
		t.Fatalf("foreign provider encrypted_content must become null and summary initialized to [], got %s", g1.Get("input.17").Raw)
	}
	if g1.Get("input.4.call_id").Exists() {
		t.Fatalf("stray call_id on assistant message should be stripped: %s", g1.Get("input.4").Raw)
	}
	wantKept := map[int]string{
		6:  "msg_valid_assistant_1",
		8:  "rs_unencrypted_404",
		11: "fc_valid_1",
		14: "ctc_valid_1",
		16: "ws_valid_1",
	}
	for idx, wantID := range wantKept {
		if got := g1.Get("input").Array()[idx].Get("id").Str; got != wantID {
			t.Fatalf("input[%d].id = %q, want %q", idx, got, wantID)
		}
	}
	if g1.Get("input.10.call_id").Str != "call_keep_1" || g1.Get("input.12.call_id").Str != "call_keep_1" {
		t.Fatalf("tool call_id must be preserved when stripping invalid item id: %s / %s", g1.Get("input.10").Raw, g1.Get("input.12").Raw)
	}
}

func TestNonCodexAutoResponsesLiteAndModelDefaults(t *testing.T) {
	p := newTestPlugin(testEndpoints("https://chatgpt.com"))
	acc := credentials{AccessToken: "at-1", ChatGPTAccountID: "acct-1", InstallationID: "11111111-1111-4111-8111-111111111111"}
	nonCodexHeaders := map[string]string{"user-agent": "Go-http-client/2.0"}

	// 1. GPT-6.2-sol non-Codex request with function + custom tools and parallel_tool_calls=true:
	//    auto-enables RLite (`x-openai-internal-codex-responses-lite: true`), packs tools into
	//    `input[0]` `additional_tools`, removes top-level `tools`, forces `parallel_tool_calls: false`,
	//    populates `reasoning` (`effort: "low"`, `summary: "auto"`, `context: "all_turns"`),
	//    `stream_options.reasoning_summary_delivery: "sequential_cutoff"`, and `text.verbosity: "low"`.
	rliteReq := []byte(`{
		"model": "gpt-6.2-sol",
		"parallel_tool_calls": true,
		"text": {"format": {"type": "json_object"}},
		"tools": [
			{"type": "function", "name": "read_file", "description": "Read file", "parameters": {"type": "object", "properties": {"path": {"type": "string"}}}},
			{"type": "custom", "name": "apply_patch", "description": "Patch file"}
		],
		"input": [{"role": "user", "content": "inspect main.go"}]
	}`)
	hLite, bLite, err := p.buildResponsesPayloadWithHeaders(acc, 10, 5, nonCodexHeaders, rliteReq)
	if err != nil {
		t.Fatal(err)
	}
	gLite := gjson.ParseBytes(bLite)
	if hLite["x-openai-internal-codex-responses-lite"] != "true" {
		t.Fatalf("expected x-openai-internal-codex-responses-lite=true, got %v", hLite)
	}
	if gLite.Get("tools").Exists() || gLite.Get("parallel_tool_calls").Raw != "false" {
		t.Fatalf("RLite must omit top-level tools and force parallel_tool_calls=false: %s", bLite)
	}
	if gLite.Get("input.0.type").Str != "additional_tools" ||
		gLite.Get("input.0.role").Str != "developer" ||
		!strings.HasPrefix(gLite.Get("input.0.id").Str, "at_") ||
		gLite.Get("input.0.tools.0.type").Str != "namespace" ||
		gLite.Get("input.0.tools.0.name").Str != "functions" ||
		gLite.Get("input.0.tools.0.tools.#").Int() != 2 ||
		gLite.Get("input.0.tools.0.tools.0.name").Str != "read_file" ||
		gLite.Get("input.0.tools.0.tools.1.name").Str != "apply_patch" {
		t.Fatalf("unexpected RLite additional_tools item: %s", gLite.Get("input.0").Raw)
	}
	if gLite.Get("reasoning.effort").Str != "low" ||
		gLite.Get("reasoning.summary").Str != "auto" ||
		gLite.Get("reasoning.context").Str != "all_turns" ||
		gLite.Get("stream_options.reasoning_summary_delivery").Str != "sequential_cutoff" ||
		gLite.Get("text.verbosity").Str != "low" ||
		gLite.Get("text.format.type").Str != "json_object" {
		t.Fatalf("unexpected model defaults on gpt-6.2-sol: %s", bLite)
	}
	tmLite := gjson.Parse(hLite["x-codex-turn-metadata"])
	if !tmLite.Get("node_repl_auto_review_required").Bool() ||
		tmLite.Get("model").Str != "gpt-6.2-sol" ||
		tmLite.Get("reasoning_effort").Str != "low" ||
		tmLite.Get("agent_name").Str != "/root" ||
		tmLite.Get("root_turn_id").Str != tmLite.Get("turn_id").Str {
		t.Fatalf("unexpected turn_metadata on gpt-6.2-sol: %s", tmLite.Raw)
	}

	// 2. Forced `tool_choice` ("required") or hosted `web_search` tool or `gpt-5.5` (`use_responses_lite: false`)
	//    stays on standard Responses while still populating model defaults (`effort` + `summary` + `verbosity`).
	for _, tc := range []struct {
		name       string
		body       string
		wantEffort string
		wantReplAR bool
	}{
		{
			name:       "forced tool_choice required",
			body:       `{"model":"gpt-6.2-sol","tool_choice":"required","tools":[{"type":"function","name":"f"}],"input":"run f"}`,
			wantEffort: "low",
			wantReplAR: true,
		},
		{
			name:       "hosted web_search tool",
			body:       `{"model":"gpt-6.2-sol","tools":[{"type":"web_search"}],"input":"search"}`,
			wantEffort: "low",
			wantReplAR: true,
		},
		{
			name:       "gpt-5.5 non-RLite model",
			body:       `{"model":"gpt-5.5","tools":[{"type":"function","name":"f"}],"input":"hi"}`,
			wantEffort: "medium",
			wantReplAR: false,
		},
	} {
		hd, bd, err := p.buildResponsesPayloadWithHeaders(acc, 10, 5, nonCodexHeaders, []byte(tc.body))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		gd := gjson.ParseBytes(bd)
		if hd["x-openai-internal-codex-responses-lite"] != "" {
			t.Fatalf("%s: must not enable RLite, got headers=%v", tc.name, hd)
		}
		if !gd.Get("tools").IsArray() || gd.Get("input.0.type").Str == "additional_tools" || gd.Get("reasoning.context").Exists() {
			t.Fatalf("%s: expected standard Responses tools, got %s", tc.name, bd)
		}
		if gd.Get("reasoning.effort").Str != tc.wantEffort ||
			gd.Get("reasoning.summary").Str != "auto" ||
			gd.Get("stream_options.reasoning_summary_delivery").Str != "sequential_cutoff" ||
			gd.Get("text.verbosity").Str != "low" {
			t.Fatalf("%s: model defaults mismatch: %s", tc.name, bd)
		}
		if gotAR := gjson.Get(hd["x-codex-turn-metadata"], "node_repl_auto_review_required").Bool(); gotAR != tc.wantReplAR {
			t.Fatalf("%s: node_repl_auto_review_required = %v, want %v", tc.name, gotAR, tc.wantReplAR)
		}
	}

	// 3. Explicit `reasoning.effort = "none"` never injects `summary: "auto"` or `stream_options`.
	_, bNone, err := p.buildResponsesPayloadWithHeaders(acc, 10, 5, nonCodexHeaders, []byte(`{"model":"gpt-6.2-sol","reasoning":{"effort":"none"},"input":"quick"}`))
	if err != nil {
		t.Fatal(err)
	}
	gNone := gjson.ParseBytes(bNone)
	if gNone.Get("reasoning.effort").Str != "none" || gNone.Get("reasoning.summary").Exists() || gNone.Get("stream_options").Exists() {
		t.Fatalf("effort=none must not inject summary or stream_options: %s", bNone)
	}

	// 4. Legacy GPT-5 `effort = "minimal"` (or top-level `reasoning_effort = "minimal"`)
	// clamps to `"low"` on GPT-6 / GPT-5.6 models (preventing upstream 400), while staying
	// `"minimal"` on GPT-5.5.
	hMin6, bMin6, err := p.buildResponsesPayloadWithHeaders(acc, 10, 5, nonCodexHeaders, []byte(`{"model":"gpt-6.2-sol","reasoning":{"effort":"minimal"},"input":"quick"}`))
	if err != nil {
		t.Fatal(err)
	}
	gMin6 := gjson.ParseBytes(bMin6)
	if gMin6.Get("reasoning.effort").Str != "low" ||
		gMin6.Get("reasoning.summary").Str != "auto" ||
		gjson.Get(hMin6["x-codex-turn-metadata"], "reasoning_effort").Str != "low" {
		t.Fatalf("expected minimal -> low on gpt-6.2-sol, got headers=%v body=%s", hMin6, bMin6)
	}
	_, bTopMin6, err := p.buildResponsesPayloadWithHeaders(acc, 10, 5, nonCodexHeaders, []byte(`{"model":"gpt-6.2-astra","reasoning_effort":"minimal","input":"quick"}`))
	if err != nil {
		t.Fatal(err)
	}
	if gjson.GetBytes(bTopMin6, "reasoning.effort").Str != "low" || gjson.GetBytes(bTopMin6, "reasoning_effort").Exists() {
		t.Fatalf("expected top-level reasoning_effort=minimal -> reasoning.effort=low, got %s", bTopMin6)
	}
	_, bMin55, err := p.buildResponsesPayloadWithHeaders(acc, 10, 5, nonCodexHeaders, []byte(`{"model":"gpt-5.5","reasoning":{"effort":"minimal"},"input":"quick"}`))
	if err != nil {
		t.Fatal(err)
	}
	if gjson.GetBytes(bMin55, "reasoning.effort").Str != "minimal" {
		t.Fatalf("expected minimal preserved on gpt-5.5, got %s", bMin55)
	}
}

func TestStatelessChatMultiTurnAnchorAndItemIDStability(t *testing.T) {
	p := newTestPlugin(testEndpoints("https://chatgpt.com"))
	acc := credentials{AccessToken: "at-1", ChatGPTAccountID: "acct-1", InstallationID: "11111111-1111-4111-8111-111111111111"}
	chatHeaders := map[string]string{"user-agent": "Go-http-client/2.0"}

	// Simulate Core-converted `/v1/chat/completions` multi-turn requests WITHOUT `prompt_cache_key`,
	// `thread_id`, or `session_id`, arriving 45 seconds apart.
	turn1 := []byte(`{
		"model": "gpt-6.2-sol",
		"tools": [{"type": "function", "name": "lookup", "parameters": {"type": "object", "properties": {}}}],
		"input": [
			{"type": "message", "role": "system", "content": [{"type": "input_text", "text": "You are a helpful assistant."}]},
			{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "Explain Go channels."}]}
		]
	}`)
	turn2 := []byte(`{
		"model": "gpt-6.2-sol",
		"tools": [{"type": "function", "name": "lookup", "parameters": {"type": "object", "properties": {}}}],
		"input": [
			{"type": "message", "role": "system", "content": [{"type": "input_text", "text": "You are a helpful assistant."}]},
			{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "Explain Go channels."}]},
			{"type": "message", "role": "assistant", "content": [{"type": "output_text", "text": "Channels are typed conduits."}]},
			{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "Now show buffered vs unbuffered."}]}
		]
	}`)
	otherConv := []byte(`{
		"model": "gpt-6.2-sol",
		"tools": [{"type": "function", "name": "lookup", "parameters": {"type": "object", "properties": {}}}],
		"input": [
			{"type": "message", "role": "system", "content": [{"type": "input_text", "text": "You are a helpful assistant."}]},
			{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "Explain Rust lifetimes."}]}
		]
	}`)

	p.now = func() time.Time { return testNow }
	h1, b1, err := p.buildResponsesPayloadForClient(acc, 20, 1, ProtocolChat, chatHeaders, turn1, true)
	if err != nil {
		t.Fatal(err)
	}
	p.now = func() time.Time { return testNow.Add(45 * time.Second) }
	h2, b2, err := p.buildResponsesPayloadForClient(acc, 20, 1, ProtocolChat, chatHeaders, turn2, true)
	if err != nil {
		t.Fatal(err)
	}
	hOther, _, err := p.buildResponsesPayloadForClient(acc, 20, 1, ProtocolChat, chatHeaders, otherConv, true)
	if err != nil {
		t.Fatal(err)
	}

	g1 := gjson.ParseBytes(b1)
	g2 := gjson.ParseBytes(b2)
	tm1 := gjson.Parse(h1["x-codex-turn-metadata"])
	tm2 := gjson.Parse(h2["x-codex-turn-metadata"])

	// `thread-id`, `session-id`, `prompt_cache_key`, `x-codex-window-id`, and `context_window_id`
	// stay 100% identical across Turn 1 and Turn 2, while `turn_id` advances!
	if h1["thread-id"] != h2["thread-id"] ||
		h1["session-id"] != h2["session-id"] ||
		h1["x-codex-window-id"] != h2["x-codex-window-id"] ||
		g1.Get("prompt_cache_key").Str != g2.Get("prompt_cache_key").Str ||
		tm1.Get("context_window_id").Str != tm2.Get("context_window_id").Str {
		t.Fatalf("stateless multi-turn cache identity drifted:\nh1=%v\nh2=%v", h1, h2)
	}
	if tm1.Get("turn_id").Str == tm2.Get("turn_id").Str {
		t.Fatalf("turn_id must advance between turns: %q", tm1.Get("turn_id").Str)
	}
	if hOther["thread-id"] == h1["thread-id"] {
		t.Fatalf("distinct conversations collided on thread-id %q", h1["thread-id"])
	}

	// All 3 prefix items (`additional_tools`, `system->developer`, AND historical
	// first `user` message `msg_input_<uuidv7>`) MUST stay 100% byte-for-byte
	// identical across Turn 1 and Turn 2!
	if g1.Get("input.#").Int() != 3 || g2.Get("input.#").Int() != 5 {
		t.Fatalf("unexpected input item counts: turn1=%d turn2=%d", g1.Get("input.#").Int(), g2.Get("input.#").Int())
	}
	for i := range 3 {
		path := "input." + string(rune('0'+i))
		if g1.Get(path).Raw != g2.Get(path).Raw {
			t.Fatalf("prefix item %s drifted across stateless turns:\nturn1=%s\nturn2=%s", path, g1.Get(path).Raw, g2.Get(path).Raw)
		}
	}
}

func TestDownstreamRelayWithOriginatorAndCorruptedRsIDIsRepairedAndCompleted(t *testing.T) {
	p := newTestPlugin(testEndpoints("https://chatgpt.com"))
	acc := credentials{AccessToken: "at-1", ChatGPTAccountID: "acct-1", InstallationID: "11111111-1111-4111-8111-111111111111"}

	// Simulate a partially-wrapped downstream Go relay (`User-Agent: Go-http-client/2.0`)
	// that injects `originator: codex_cli_rs` + `client_metadata`, passes
	// `reasoning: {"effort": "high"}` WITHOUT `summary`, passes top-level `tools`
	// WITHOUT `Responses Lite`, and corrupts outer `rs_*` ID!
	relayHeaders := map[string]string{
		"user-agent": "Go-http-client/2.0",
		"originator": "codex_cli_rs",
	}
	validFernet := "gAAAAABoIPOHuJ0yzmX7oYaXjo2r8x0ZuGSiSMqoN6ZkdjjSC7MSHNBDO5BMUI1KrIAr2E-yEsigBlwXF0rhgq6Y"
	relayBody := []byte(`{
		"model": "gpt-6.1-sol",
		"prompt_cache_key": "019ab73f-ef00-7abc-8def-0123456789ab",
		"reasoning": {"effort": "high"},
		"tools": [{"type": "function", "name": "read_file", "parameters": {"type": "object", "properties": {}}}],
		"client_metadata": {"session_id": "019ab73f-ef00-7abc-8def-0123456789ab"},
		"input": [
			{"type": "message", "role": "developer", "content": [{"type": "input_text", "text": "You are Codex, custom downstream prompt."}]},
			{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "Turn 1 question"}]},
			{"id": "rs_0e88285508d70202016b0fb8740b0087d08891dde37cd6f55d", "type": "reasoning", "summary": [{"type": "summary_text", "text": "thought"}], "encrypted_content": "` + validFernet + `"},
			{"id": "msg_asst_1", "type": "message", "role": "assistant", "content": [{"type": "output_text", "text": "Turn 1 answer"}]},
			{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "Turn 2 follow-up"}]}
		]
	}`)

	hd, bd, err := p.buildResponsesPayloadWithHeaders(acc, 35, 1, relayHeaders, relayBody)
	if err != nil {
		t.Fatal(err)
	}
	gd := gjson.ParseBytes(bd)

	// 1. Auto-upgraded to `Responses Lite` (`additional_tools` at `input[0]`, no top-level `tools`).
	if hd["x-openai-internal-codex-responses-lite"] != "true" || gd.Get("tools").Exists() || gd.Get("input.0.type").Str != "additional_tools" {
		t.Fatalf("expected Responses Lite upgrade for downstream relay: headers=%v body=%s", hd, bd)
	}
	// 2. Existing developer prompt stays at `input[1]` and user prompt at `input[2]` without any injected blocks.
	if gd.Get("input.1.role").Str != "developer" || !strings.Contains(gd.Get("input.1.content.0.text").Str, "custom downstream prompt") ||
		gd.Get("input.2.role").Str != "user" || gd.Get("input.2.content.0.text").Str != "Turn 1 question" {
		t.Fatalf("expected caller prompt items untouched without synthetic injection: %s", bd)
	}
	// 3. `reasoning.effort: "high"` preserved AND missing `summary: "auto"` + `context: "all_turns"` + `text.verbosity: "low"` filled!
	if gd.Get("reasoning.effort").Str != "high" ||
		gd.Get("reasoning.summary").Str != "auto" ||
		gd.Get("reasoning.context").Str != "all_turns" ||
		gd.Get("text.verbosity").Str != "low" {
		t.Fatalf("expected missing reasoning/text defaults filled: reasoning=%s text=%s", gd.Get("reasoning").Raw, gd.Get("text").Raw)
	}
	// 4. Valid `rs_*` ID and OpenAI Fernet `encrypted_content` are both preserved on same-account replay!
	if gd.Get("input.3.type").Str != "reasoning" ||
		gd.Get("input.3.id").Str != "rs_0e88285508d70202016b0fb8740b0087d08891dde37cd6f55d" ||
		gd.Get("input.3.encrypted_content").Str != validFernet {
		t.Fatalf("expected valid rs_* ID and encrypted_content preserved: %s", gd.Get("input.3").Raw)
	}
}
