package wiredisguise

import (
	"slices"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
)

func topLevelJSONKeys(t *testing.T, raw []byte) []string {
	t.Helper()
	var keys []string
	gjson.ParseBytes(raw).ForEach(func(k, _ gjson.Result) bool {
		keys = append(keys, k.Str)
		return true
	})
	return keys
}

// TestF1PersistentDisabledAndExplicitReasoningSummary verifies Wire Audit [P1] F-1:
//   - "persistent" -> "disabled" on gpt-6.3* sends "summary": "auto" and stream_options sequential_cutoff.
//   - Explicitly supplied valid reasoning.summary ("auto", "concise", "detailed") is NEVER wiped
//     even when effectiveEffort is "disabled" or "none".
//   - Only effectiveEffort == "none" without explicit summary omits default-populated summary & stream_options.
func TestF1PersistentDisabledAndExplicitReasoningSummary(t *testing.T) {
	nowMs := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC).UnixMilli()
	agent := persona.ResolveAgent("", "", false, "", "")
	auth := HeaderAuthInput{AccessToken: "at", ChatGPTAccountID: "acct"}

	// 1. gpt-6.3-astra with effort="persistent" (and no explicit summary) -> effort="disabled", summary="auto", stream_options present.
	for _, inBody := range []string{
		`{"model":"gpt-6.3-astra","reasoning":{"effort":"persistent"},"input":"hello"}`,
		`{"model":"gpt-6.3-astra","reasoning_effort":"persistent","input":"hello"}`,
		`{"model":"gpt-6.3-astra","reasoning":{"effort":"disabled"},"input":"hello"}`,
	} {
		_, body, info := shapeTestHTTP(t, 1, 1, "", agent, auth, nil, []byte(inBody), nowMs)
		g := gjson.ParseBytes(body)
		if g.Get("reasoning.effort").Str != "disabled" ||
			g.Get("reasoning.summary").Str != "auto" ||
			g.Get("stream_options.reasoning_summary_delivery").Str != "sequential_cutoff" ||
			info.ReasoningEffort != "disabled" || info.ReasoningSummary != "auto" {
			t.Fatalf("[F-1] persistent/disabled on gpt-6.3-astra must populate summary=auto & stream_options:\nin=%s\nout=%s", inBody, body)
		}
	}

	// 2. Explicit valid summary ("concise" / "detailed") with effort="none" or "disabled" MUST be preserved!
	for _, tc := range []struct {
		body        string
		wantEffort  string
		wantSummary string
	}{
		{`{"model":"gpt-6.3-astra","reasoning":{"effort":"disabled","summary":"detailed"},"input":"hi"}`, "disabled", "detailed"},
		{`{"model":"gpt-6.3-astra","reasoning":{"effort":"none","summary":"concise"},"input":"hi"}`, "none", "concise"},
		{`{"model":"codex-auto-review","reasoning":{"effort":"none","summary":"auto"},"input":"hi"}`, "none", "auto"},
	} {
		_, body, info := shapeTestHTTP(t, 1, 1, "", agent, auth, nil, []byte(tc.body), nowMs)
		g := gjson.ParseBytes(body)
		if g.Get("reasoning.effort").Str != tc.wantEffort ||
			g.Get("reasoning.summary").Str != tc.wantSummary ||
			g.Get("stream_options.reasoning_summary_delivery").Str != "sequential_cutoff" ||
			info.ReasoningSummary != tc.wantSummary {
			t.Fatalf("[F-1] explicit summary wiped on %s:\nout=%s", tc.body, body)
		}
	}

	// 3. effort="none" without explicit summary omits default-populated summary & stream_options.
	_, bodyNone, infoNone := shapeTestHTTP(t, 1, 1, "", agent, auth, nil,
		[]byte(`{"model":"codex-auto-review","reasoning":{"effort":"none"},"input":"review"}`), nowMs)
	gNone := gjson.ParseBytes(bodyNone)
	if gNone.Get("reasoning.effort").Str != "none" ||
		gNone.Get("reasoning.summary").Exists() ||
		gNone.Get("stream_options").Exists() ||
		infoNone.ReasoningSummary != "" {
		t.Fatalf("[F-1] effort=none without explicit summary must omit summary & stream_options: %s", bodyNone)
	}
}

// TestF3WebSocketReplayTurnStateInClientMetadata verifies Wire Audit [P2] F-3:
//   - Trusted ids.ReplayTurnState (on both hasPrevResp and !hasPrevResp WS reconnect / HTTP->WS switch)
//     and inbound x-codex-turn-state header are written to client_metadata["x-codex-turn-state"].
//   - Untrusted raw client body client_metadata["x-codex-turn-state"] is stripped when neither is present.
//   - x-codex-turn-state is always deleted from HTTP Upgrade wsHandshakeHeaders.
func TestF3WebSocketReplayTurnStateInClientMetadata(t *testing.T) {
	nowMs := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC).UnixMilli()
	agent := persona.ResolveAgent("", "", false, "", "")
	auth := HeaderAuthInput{AccessToken: "at-ws", ChatGPTAccountID: "acct-ws"}

	// 1. WS reconnect / HTTP->WS switch (!hasPrevResp) with trusted ids.ReplayTurnState.
	wsFirstFrame := []byte(`{
		"type": "response.create",
		"model": "gpt-6-sol",
		"input": "ws reconnect turn",
		"client_metadata": {"x-codex-turn-state": "untrusted-client-body-ts"}
	}`)
	env1, err := InspectInbound(wsFirstFrame, nil, InspectOptions{WebSocket: true, EmulateClient: true, NowMs: nowMs})
	if err != nil {
		t.Fatal(err)
	}
	ids1 := DeriveBaseIdentity(1, 1, "", "seccomp", true, env1, nowMs)
	ids1 = ApplyResolvedLineage(ids1, LineageOverride{ReplayTurnState: "ts-trusted-simstate"})
	shaped1, err := ShapeRequest(wsFirstFrame, env1, ids1, agent, ShapeOptions{Auth: auth, NowMs: nowMs})
	if err != nil {
		t.Fatal(err)
	}
	g1 := gjson.ParseBytes(shaped1.Body)
	if got := g1.Get("client_metadata.x-codex-turn-state").Str; got != "ts-trusted-simstate" {
		t.Fatalf("[F-3] expected ReplayTurnState in WS client_metadata on !hasPrevResp reconnect, got %q (%s)", got, g1.Get("client_metadata").Raw)
	}
	if shaped1.Headers["x-codex-turn-state"] != "" {
		t.Fatalf("[F-3] WS HTTP Upgrade handshake headers must NOT carry x-codex-turn-state: %v", shaped1.Headers)
	}
	cmKeys := topLevelJSONKeys(t, []byte(g1.Get("client_metadata").Raw))
	if cmKeys[0] != "x-codex-installation-id" || cmKeys[len(cmKeys)-1] != wsStreamRequestStartKey {
		t.Fatalf("WS client_metadata key order broken: %v", cmKeys)
	}

	// 2. WS frame with core-verified inbound x-codex-turn-state header.
	hdrIn := map[string]string{"x-codex-turn-state": "ts-inbound-header"}
	env2, _ := InspectInbound(wsFirstFrame, hdrIn, InspectOptions{WebSocket: true, EmulateClient: true, NowMs: nowMs})
	ids2 := DeriveBaseIdentity(1, 1, "", "seccomp", true, env2, nowMs)
	shaped2, err := ShapeRequest(wsFirstFrame, env2, ids2, agent, ShapeOptions{InboundHeaders: hdrIn, Auth: auth, NowMs: nowMs})
	if err != nil {
		t.Fatal(err)
	}
	if got := gjson.GetBytes(shaped2.Body, "client_metadata.x-codex-turn-state").Str; got != "ts-inbound-header" {
		t.Fatalf("[F-3] expected inbound x-codex-turn-state in WS client_metadata, got %q", got)
	}
	if shaped2.Headers["x-codex-turn-state"] != "" {
		t.Fatalf("[F-3] WS handshake headers leaked x-codex-turn-state: %v", shaped2.Headers)
	}

	// 3. Untrusted raw client body client_metadata["x-codex-turn-state"] stripped when neither ReplayTurnState nor inbound header exists.
	ids3 := DeriveBaseIdentity(1, 1, "", "seccomp", true, env1, nowMs)
	shaped3, err := ShapeRequest(wsFirstFrame, env1, ids3, agent, ShapeOptions{Auth: auth, NowMs: nowMs})
	if err != nil {
		t.Fatal(err)
	}
	if gjson.GetBytes(shaped3.Body, "client_metadata.x-codex-turn-state").Exists() {
		t.Fatalf("[F-3] failed to strip untrusted body client_metadata.x-codex-turn-state: %s", shaped3.Body)
	}
}

// TestF4ContextCompactionPassthroughAndDeadPrefix verifies Wire Audit [P2] F-4:
//   - "context_compaction" preserves and sanitizes internal_chat_message_metadata_passthrough.
//   - "additional_tools", "configuration_update", and "compaction_trigger" strip passthrough.
//   - Dead "cu_" prefix is removed from splitClientItemID.
func TestF4ContextCompactionPassthroughAndDeadPrefix(t *testing.T) {
	if _, _, ok := splitClientItemID("cu_0197c520-0000-7000-8000-000000000001"); ok {
		t.Fatal("[F-4] dead cu_ prefix must not be matched by splitClientItemID")
	}
	nowMs := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC).UnixMilli()
	agent := persona.ResolveAgent("", "", false, "", "")
	auth := HeaderAuthInput{AccessToken: "at", ChatGPTAccountID: "acct"}

	raw := []byte(`{
		"model": "gpt-6.3-astra",
		"input": [
			{
				"type": "context_compaction",
				"id": "cmp_valid_1",
				"encrypted_content": "gAAAAABm1234567890123456789012345678901234567890123456789012345678901234",
				"internal_chat_message_metadata_passthrough": {
					"turn_id": "raw-turn-cc",
					"create_time": 1782907199.5,
					"rogue_field": "drop"
				}
			},
			{
				"type": "configuration_update",
				"id": "cu_0197c520-0000-7000-8000-000000000001",
				"reasoning_effort": "high",
				"internal_chat_message_metadata_passthrough": {"turn_id": "drop-me", "create_time": 1.0}
			},
			{"role": "user", "content": "continue"}
		]
	}`)
	_, out, _ := shapeTestHTTP(t, 10, 2, "", agent, auth, nil, raw, nowMs)
	g := gjson.ParseBytes(out)
	ccItem := g.Get("input.0")
	if ccItem.Get("type").Str != "context_compaction" {
		t.Fatalf("expected input.0 context_compaction, got %s", ccItem.Raw)
	}
	ccPT := ccItem.Get("internal_chat_message_metadata_passthrough")
	if !ccPT.Exists() || ccPT.Get("turn_id").Str == "" || ccPT.Get("turn_id").Str == "raw-turn-cc" ||
		ccPT.Get("create_time").Float() != 1782907199.5 || ccPT.Get("rogue_field").Exists() {
		t.Fatalf("[F-4] context_compaction passthrough must be preserved & sanitized, got %s", ccItem.Raw)
	}
	cuItem := g.Get("input.1")
	if cuItem.Get("id").Exists() || cuItem.Get("internal_chat_message_metadata_passthrough").Exists() {
		t.Fatalf("[F-4] configuration_update must strip id and passthrough, got %s", cuItem.Raw)
	}
}

// TestF6F7F8ToolsSchemaOrderAndFragments verifies Wire Audit [P2] F-6, F-7, and F-8:
//   - F-6: "type" precedes "id" on ResponseItem::AdditionalTools and ResponseItem::Message.
//   - F-7: "tool_search" and Codex-shaped "web_search" enable RLite and stay at top-level of additional_tools.tools.
//   - F-8a: Implicit object tool schema without explicit "type" normalizes to "type":"object", "properties":{} without touching data literals.
//   - F-8b: <skill>, <skills_instructions>, <subagent_notification>, and <user_shell_command> fragments.
func TestF6F7F8ToolsSchemaOrderAndFragments(t *testing.T) {
	nowMs := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC).UnixMilli()
	agent := persona.ResolveAgent("", "", false, "", "")
	auth := HeaderAuthInput{AccessToken: "at", ChatGPTAccountID: "acct"}

	req := []byte(`{
		"model": "gpt-6.2-sol",
		"instructions": "Follow system rules.",
		"tools": [
			{
				"type": "tool_search",
				"execution": "client",
				"description": "Search deferred tools",
				"parameters": {"required": ["query"], "properties": {"query": {"type": "string"}}}
			},
			{
				"type": "function",
				"name": "run_cmd",
				"parameters": {
					"properties": {
						"env": {"additionalProperties": {"type": "string"}},
						"literal_default": {"type": "string", "default": {"required": ["do_not_touch"]}}
					},
					"required": ["env"]
				}
			}
		],
		"input": "hello string input"
	}`)

	hdr, out, info := shapeTestHTTP(t, 5, 3, "", agent, auth, nil, req, nowMs)
	if !info.ResponsesLite || hdr["x-openai-internal-codex-responses-lite"] != "true" {
		t.Fatalf("[F-7] expected RLite enabled for tool_search + function, got hdr=%v", hdr)
	}
	g := gjson.ParseBytes(out)

	// F-6: "type" MUST come BEFORE "id" on input[0] (additional_tools), input[1] (base instructions messageItem), and input[2] (string input message)!
	for idx, wantType := range []string{"additional_tools", "message", "message"} {
		itemRaw := []byte(g.Get("input." + string(rune('0'+idx))).Raw)
		keys := topLevelJSONKeys(t, itemRaw)
		if len(keys) < 2 || keys[0] != "type" || keys[1] != "id" || g.Get("input."+string(rune('0'+idx))+".type").Str != wantType {
			t.Fatalf("[F-6] input[%d] keys = %v (want [type id ...]), raw=%s", idx, keys, itemRaw)
		}
	}

	// F-6 (Array & Object input items + [P2-3] model override when body omits "model"):
	// Verify items lacking "type"/"id" ({"role":"user","content":"hi"}) and items where "id" preceded "type"
	// emit "type" 1st and "id" 2nd on array/object input items, and env.Model populates missing body "model".
	arrOrderBody := []byte(`{
		"input": [
			{"id": "at_0197c520-0000-5000-8000-000000000001", "role": "developer", "type": "additional_tools", "tools": [{"type": "function", "name": "ping", "parameters": {"type": "object", "properties": {}}}]},
			{"role": "user", "content": "hi from chat completions"},
			{"id": "msg_input_0197c520-0000-7000-8000-000000000009", "role": "user", "type": "message", "content": [{"type": "input_text", "text": "id before type"}]}
		]
	}`)
	envArr, err := InspectInbound(arrOrderBody, nil, InspectOptions{ModelOverride: "gpt-6.2-sol", EmulateClient: true, NowMs: nowMs})
	if err != nil {
		t.Fatal(err)
	}
	idsArr := DeriveBaseIdentity(5, 3, "", "seccomp", true, envArr, nowMs)
	shapedArr, err := ShapeRequest(arrOrderBody, envArr, idsArr, agent, ShapeOptions{Auth: auth, NowMs: nowMs})
	if err != nil {
		t.Fatal(err)
	}
	gArr := gjson.ParseBytes(shapedArr.Body)
	if gArr.Get("model").Str != "gpt-6.2-sol" || shapedArr.BodyInfo.Model != "gpt-6.2-sol" {
		t.Fatalf("[P2-3] expected missing body model populated from env.Model, got body=%s info=%+v", shapedArr.Body, shapedArr.BodyInfo)
	}
	for idx, wantType := range []string{"additional_tools", "message", "message"} {
		itemRaw := []byte(gArr.Get("input." + string(rune('0'+idx))).Raw)
		keys := topLevelJSONKeys(t, itemRaw)
		if len(keys) < 2 || keys[0] != "type" || keys[1] != "id" || gArr.Get("input."+string(rune('0'+idx))+".type").Str != wantType {
			t.Fatalf("[F-6] array input[%d] keys = %v (want [type id ...]), raw=%s", idx, keys, itemRaw)
		}
	}

	// F-7 (0.180.0 spec_plan.rs:963): RLite strips hosted web_search tools; additional_tools.tools has [0] tool_search, [1] namespace("functions").
	atTools := g.Get("input.0.tools").Array()
	if len(atTools) != 2 ||
		atTools[0].Get("type").Str != "tool_search" ||
		atTools[1].Get("type").Str != "namespace" || atTools[1].Get("name").Str != "functions" {
		t.Fatalf("[F-7] unexpected 0.180.0 RLite additional_tools.tools layout: %s", g.Get("input.0.tools").Raw)
	}

	// F-8a: implicit object schemas normalized to "type":"object" + "properties":{}, while default literal is untouched!
	tsParams := atTools[0].Get("parameters")
	if tsParams.Get("type").Str != "object" || !tsParams.Get("properties.query").IsObject() {
		t.Fatalf("[F-8] tool_search implicit object parameters not normalized: %s", tsParams.Raw)
	}
	fnParams := atTools[1].Get("tools.0.parameters")
	if fnParams.Get("type").Str != "object" ||
		fnParams.Get("properties.env.type").Str != "object" ||
		!fnParams.Get("properties.env.properties").IsObject() {
		t.Fatalf("[F-8] nested implicit object schema (additionalProperties without type) not normalized: %s", fnParams.Raw)
	}
	defLit := fnParams.Get("properties.literal_default.default")
	if defLit.Get("type").Exists() || defLit.Get("properties").Exists() {
		t.Fatalf("[F-8] schema sanitizer mutated default data literal: %s", defLit.Raw)
	}

	// B6: Explicit hosted {"type":"web_search"} in top-level tools[] without native additional_tools
	// MUST NOT auto-enable RLite so top-level web_search is preserved intact.
	bareWS := []byte(`{"model":"gpt-6.2-sol","tools":[{"type":"web_search"}],"input":"search"}`)
	hdrBare, bodyBare, infoBare := shapeTestHTTP(t, 5, 3, "", agent, auth, nil, bareWS, nowMs)
	if infoBare.ResponsesLite || hdrBare["x-openai-internal-codex-responses-lite"] != "" ||
		gjson.GetBytes(bodyBare, "tools.0.type").Str != "web_search" {
		t.Fatalf("explicit hosted web_search must skip auto-RLite and preserve top-level web_search: hdr=%v body=%s", hdrBare, bodyBare)
	}
	nonRLiteWS := []byte(`{"model":"gpt-5.5","tools":[{"type":"web_search_preview"}],"input":"search"}`)
	_, bodyNonRLite, infoNonRLite := shapeTestHTTP(t, 5, 3, "", agent, auth, nil, nonRLiteWS, nowMs)
	if infoNonRLite.ResponsesLite || gjson.GetBytes(bodyNonRLite, "tools.0.type").Str != "web_search" {
		t.Fatalf("non-RLite model must retain normalized top-level web_search: %s", bodyNonRLite)
	}

	// F-8b: 4 new synthetic context fragments in user messages: pure fragment does NOT count as user turn,
	// and passthrough classifies exact ContentItemKind + provenance.
	fragBody := []byte(`{
		"model": "gpt-6.2-sol",
		"input": [
			{"role": "user", "content": "real user turn 1"},
			{"role": "user", "content": "<skill>\nname: demo\n</skill>"},
			{"role": "user", "content": "<skills_instructions>\ncatalog\n</skills_instructions>"},
			{"role": "user", "content": "<subagent_notification>\n{\"status\":\"done\"}\n</subagent_notification>"},
			{"role": "user", "content": "<user_shell_command>\nls\n</user_shell_command>"}
		]
	}`)
	envFrag, err := InspectInbound(fragBody, nil, InspectOptions{EmulateClient: true, NowMs: nowMs})
	if err != nil {
		t.Fatal(err)
	}
	if len(envFrag.UserTurnDigests) != 1 || envFrag.ActiveTurnIdx != 0 {
		t.Fatalf("[F-8] synthetic fragments must not advance UserTurnDigests/ActiveTurnIdx: digests=%v idx=%d",
			envFrag.UserTurnDigests, envFrag.ActiveTurnIdx)
	}
	_, outFrag, _ := shapeTestHTTP(t, 5, 3, "", agent, auth, nil, fragBody, nowMs)
	gFrag := gjson.ParseBytes(outFrag)
	wantKinds := []struct {
		idx      string
		wantKind string
		wantProv string
	}{
		{"input.1", "skills.selected_skill_instructions", "skills"},
		{"input.2", "skills.catalog", "skills"},
		{"input.3", "multi_agent.subagent_notification", "harness"},
		{"input.4", "shell.user_command", "harness"},
	}
	for _, wk := range wantKinds {
		pt := gFrag.Get(wk.idx + ".internal_chat_message_metadata_passthrough")
		if pt.Get("content_item_kinds.0").Str != wk.wantKind ||
			pt.Get("content_item_metadata.0.provenance.type").Str != wk.wantProv {
			t.Fatalf("[F-8] %s passthrough = %s, want kind=%q prov=%q", wk.idx, pt.Raw, wk.wantKind, wk.wantProv)
		}
	}
	// Real user prompt following a closed <skill> tag is NOT swallowed.
	if isSyntheticUserContextText("<skill>demo</skill>\nNow implement feature X") {
		t.Fatal("[F-8] real user text following closed <skill> must not be treated as synthetic")
	}
}

func TestSinglePassInspectInboundFacts(t *testing.T) {
	nowMs := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC).UnixMilli()
	fernet := "gAAAAABm1234567890123456789012345678901234567890123456789012345678901234"

	// 1. Continuation with tool outputs + missing reasoning target on call_2.
	body := []byte(`{
		"model": "gpt-6.3-astra",
		"input": [
			{"role": "user", "content": "first question"},
			{"type": "reasoning", "encrypted_content": "` + fernet + `", "summary": []},
			{"type": "function_call", "call_id": "call_1", "name": "f", "arguments": "{}"},
			{"type": "function_call_output", "call_id": "call_1", "duration_ms": 45, "output": "ok_result"},
			{"role": "user", "content": "second question"},
			{"type": "function_call", "call_id": "call_2", "name": "f", "arguments": "{}"},
			{"type": "custom_tool_call_output", "call_id": "call_2", "status": "failed", "output": [{"type": "input_text", "text": "err"}, {"type": "input_image", "image_url": "https://example.com/e.png"}]}
		]
	}`)
	env, err := InspectInbound(body, nil, InspectOptions{
		SessionFingerprint: "probe-health-1",
		EmulateClient:      true,
		NowMs:              nowMs,
	})
	if err != nil {
		t.Fatalf("InspectInbound: %v", err)
	}
	if !env.IsProbe || !env.IsToolContinuation || len(env.UserTurnDigests) != 2 {
		t.Fatalf("unexpected flags/digests: probe=%v cont=%v digests=%v", env.IsProbe, env.IsToolContinuation, env.UserTurnDigests)
	}
	if !env.HasMissingReasoningTargets || !slices.Equal(env.MissingReasoningCallIDs, []string{"call_2"}) {
		t.Fatalf("expected missing reasoning target only for call_2, got has=%v calls=%v msgs=%v",
			env.HasMissingReasoningTargets, env.MissingReasoningCallIDs, env.MissingReasoningMsgHashes)
	}
	wantEncHash := codexprim.ShortSHA256Hex(fernet, 16)
	if !slices.Equal(env.PresentReasoningEncHashes, []string{wantEncHash}) {
		t.Fatalf("PresentReasoningEncHashes = %v, want [%s]", env.PresentReasoningEncHashes, wantEncHash)
	}
	if len(env.ToolOutputs) != 2 ||
		env.ToolOutputs[0].CallID != "call_1" || env.ToolOutputs[0].Failed || env.ToolOutputs[0].DurationMs != 45 || env.ToolOutputs[0].ByteLen != len("ok_result") ||
		env.ToolOutputs[1].CallID != "call_2" || !env.ToolOutputs[1].Failed || env.ToolOutputs[1].TotalItems != 2 || env.ToolOutputs[1].ImageItems != 1 {
		t.Fatalf("unexpected ToolOutputs: %+v", env.ToolOutputs)
	}

	// 2. PreferBorrow honors explicit structured x-claude-code-request-class header and never sniffs English prompt text.
	auxBody := []byte(`{
		"model": "gpt-6-luna",
		"instructions": "Generate a concise title (at most 5 words) for this conversation.",
		"input": [{"role": "user", "content": "Help me debug Postgres locks"}]
	}`)
	envNoHdr, err := InspectInbound(auxBody, map[string]string{
		"x-claude-code-session-id": "550e8400-e29b-41d4-a716-446655440000",
	}, InspectOptions{EmulateClient: true, NowMs: nowMs})
	if err != nil {
		t.Fatal(err)
	}
	if envNoHdr.PreferBorrow {
		t.Fatalf("PreferBorrow must not sniff English prompt phrases without explicit metadata, got %+v", envNoHdr)
	}
	envAux, err := InspectInbound(auxBody, map[string]string{
		"x-claude-code-session-id":    "550e8400-e29b-41d4-a716-446655440000",
		"x-claude-code-request-class": "title",
	}, InspectOptions{EmulateClient: true, NowMs: nowMs})
	if err != nil {
		t.Fatal(err)
	}
	if !envAux.PreferBorrow {
		t.Fatalf("expected PreferBorrow=true for explicit x-claude-code-request-class=title, got %+v", envAux)
	}
}
