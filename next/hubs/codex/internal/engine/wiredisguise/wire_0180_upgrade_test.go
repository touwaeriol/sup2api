package wiredisguise

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
)

func Test0180SamplingLineageAndImagesHeaders(t *testing.T) {
	nowMs := time.Date(2026, 8, 15, 10, 0, 0, 0, time.UTC).UnixMilli()
	macAgent := persona.ResolveAgent("", "", false, "", "")
	linuxAgent := persona.ResolveAgent("codex-tui/0.180.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.180.0)", "codex-tui", false, "", "")
	auth := HeaderAuthInput{
		AccessToken:            "at-img",
		ChatGPTAccountID:       "acct-img",
		IsFedRAMP:              true,
		AccountRoutingOverride: "cell-west",
	}

	if ProtocolImages != "openai.images" {
		t.Fatalf("ProtocolImages = %q, want openai.images", ProtocolImages)
	}

	// 1. Step 1 turn: header omits sampling_request_id & predecessor_response_ids; body emits UUID sampling_request_id and [] (NEVER null).
	step1Req := []byte(`{"model":"gpt-6.3-astra","input":"hello 0.180.0"}`)
	hdr1, body1, info1 := shapeTestHTTP(t, 11, 2, "11111111-1111-4111-8111-111111111111", macAgent, auth, nil, step1Req, nowMs)
	if hdr1[codexprim.InternalTLSProfileHeader] != "" {
		t.Fatalf("outbound responses headers must not carry x-sub2api-codex-tls-profile, got %q", hdr1[codexprim.InternalTLSProfileHeader])
	}
	hdrLinux, _, _ := shapeTestHTTP(t, 12, 2, "22222222-2222-4222-8222-222222222222", linuxAgent, auth, nil, step1Req, nowMs)
	if !strings.Contains(hdrLinux["user-agent"], "Ubuntu") || hdrLinux[codexprim.InternalTLSProfileHeader] != "" {
		t.Fatalf("Linux persona headers unexpected: %v", hdrLinux)
	}

	hdrTM := gjson.Parse(hdr1["x-codex-turn-metadata"])
	if hdrTM.Get("sampling_request_id").Exists() || hdrTM.Get("predecessor_response_ids").Exists() || hdrTM.Get("tool_namespaces_info").Exists() {
		t.Fatalf("header x-codex-turn-metadata leaked internal keys: %s", hdrTM.Raw)
	}
	rawBodyTM := gjson.GetBytes(body1, "client_metadata.x-codex-turn-metadata").Str
	bodyTM := gjson.Parse(rawBodyTM)
	if !codexprim.IsValidUUID(bodyTM.Get("sampling_request_id").Str) {
		t.Fatalf("body sampling_request_id = %q, want valid UUID", bodyTM.Get("sampling_request_id").Str)
	}
	if !strings.Contains(rawBodyTM, `"predecessor_response_ids":[]`) || strings.Contains(rawBodyTM, `"predecessor_response_ids":null`) {
		t.Fatalf("Step 1 body turn metadata must emit predecessor_response_ids:[], got %s", rawBodyTM)
	}
	if !info1.AutoReviewEnabled || info1.SandboxMode != "workspace-write" || info1.ApprovalPolicy != "on-request" || info1.SandboxNetworkAccess {
		t.Fatalf("unexpected BodyAnalyticsSpec on converged workspace-write turn: %+v", info1.BodyAnalyticsSpec)
	}

	// 2. ApplyResolvedLineage explicit SamplingRequestID and PredecessorResponseIDs (verified list vs HasPredecessorResponseIDs=false omit).
	resp1 := "resp_0123456789abcdef0123456789abcdef"
	resp2 := "resp_fedcba9876543210fedcba9876543210fedcba9876543210"
	sampUUID := "550e8400-e29b-41d4-a716-446655440000"
	inWithClientPred := []byte(fmt.Sprintf(`{
		"model":"gpt-6.3-astra",
		"input":"step 2",
		"client_metadata":{"x-codex-turn-metadata":%q}
	}`, fmt.Sprintf(`{"request_kind":"turn","predecessor_response_ids":[%q]}`, resp1)))
	env2, err := InspectInbound(inWithClientPred, nil, InspectOptions{EmulateClient: true, NowMs: nowMs})
	if err != nil {
		t.Fatal(err)
	}
	if !env2.HasClientPredecessorRespIDs || !slices.Equal(env2.ClientPredecessorRespIDs, []string{resp1}) {
		t.Fatalf("InspectInbound ClientPredecessorRespIDs = (%v, %v)", env2.ClientPredecessorRespIDs, env2.HasClientPredecessorRespIDs)
	}
	ids2 := DeriveBaseIdentity(11, 2, "11111111-1111-4111-8111-111111111111", "seatbelt", true, env2, nowMs)
	ids2Omit := ApplyResolvedLineage(ids2, LineageOverride{SamplingRequestID: sampUUID, HasPredecessorResponseIDs: false})
	shOmit, err := ShapeRequest(inWithClientPred, env2, ids2Omit, macAgent, ShapeOptions{Auth: auth, NowMs: nowMs})
	if err != nil {
		t.Fatal(err)
	}
	tmOmit := gjson.Parse(gjson.GetBytes(shOmit.Body, "client_metadata.x-codex-turn-metadata").Str)
	if tmOmit.Get("sampling_request_id").Str != sampUUID || tmOmit.Get("predecessor_response_ids").Exists() {
		t.Fatalf("HasPredecessorResponseIDs=false must omit predecessor_response_ids: %s", tmOmit.Raw)
	}

	ids2Keep := ApplyResolvedLineage(ids2, LineageOverride{
		SamplingRequestID:         sampUUID,
		HasPredecessorResponseIDs: true,
		PredecessorResponseIDs:    []string{resp1, resp2},
	})
	shKeep, err := ShapeRequest(inWithClientPred, env2, ids2Keep, macAgent, ShapeOptions{Auth: auth, NowMs: nowMs})
	if err != nil {
		t.Fatal(err)
	}
	tmKeep := gjson.Parse(gjson.GetBytes(shKeep.Body, "client_metadata.x-codex-turn-metadata").Str)
	if tmKeep.Get("predecessor_response_ids.0").Str != resp1 || tmKeep.Get("predecessor_response_ids.1").Str != resp2 {
		t.Fatalf("expected verified predecessor_response_ids preserved: %s", tmKeep.Raw)
	}
	if !shKeep.BodyInfo.AutoReviewEnabled || shKeep.BodyInfo.SandboxMode != "workspace-write" || shKeep.BodyInfo.ApprovalPolicy != "on-request" {
		t.Fatalf("expected official turn_metadata workspace-write turn to keep AutoReviewEnabled=true ApprovalPolicy=on-request, got %+v", shKeep.BodyInfo.BodyAnalyticsSpec)
	}

	// 3. >8096 byte overflow drops predecessor_response_ids first before sampling_request_id.
	manyPreds := make([]string, 0, 220)
	for i := range 220 {
		manyPreds = append(manyPreds, fmt.Sprintf("resp_%048x", i+1))
	}
	idsHuge := ApplyResolvedLineage(ids2, LineageOverride{
		SamplingRequestID:         sampUUID,
		HasPredecessorResponseIDs: true,
		PredecessorResponseIDs:    manyPreds,
	})
	shHuge, err := ShapeRequest(step1Req, env2, idsHuge, macAgent, ShapeOptions{Auth: auth, NowMs: nowMs})
	if err != nil {
		t.Fatal(err)
	}
	rawHugeTM := gjson.GetBytes(shHuge.Body, "client_metadata.x-codex-turn-metadata").Str
	if len(rawHugeTM) > maxTurnMetadataBytes || gjson.Get(rawHugeTM, "predecessor_response_ids").Exists() ||
		gjson.Get(rawHugeTM, "sampling_request_id").Str != sampUUID {
		t.Fatalf("overflow budget must drop predecessor_response_ids first while keeping sampling_request_id (len=%d): %s", len(rawHugeTM), rawHugeTM)
	}

	// 4. BuildImageTurnMetadataHeader & BuildImagesHeaders.
	imgTM := BuildImageTurnMetadataHeader(ids2Keep, macAgent, "")
	if len(imgTM) == 0 || len(imgTM) > maxTurnMetadataBytes ||
		gjson.Get(imgTM, "sampling_request_id").Exists() ||
		gjson.Get(imgTM, "predecessor_response_ids").Exists() ||
		gjson.Get(imgTM, "tool_namespaces_info").Exists() ||
		gjson.Get(imgTM, "installation_id").Exists() ||
		gjson.Get(imgTM, "window_id").Exists() ||
		gjson.Get(imgTM, "window_number").Exists() ||
		gjson.Get(imgTM, "context_window_id").Exists() ||
		gjson.Get(imgTM, "request_kind").Exists() ||
		gjson.Get(imgTM, "history_initialization").Exists() ||
		gjson.Get(imgTM, "agent_name").Exists() ||
		gjson.Get(imgTM, "parent_turn_id").Exists() ||
		gjson.Get(imgTM, "root_turn_id").Exists() ||
		gjson.Get(imgTM, "codex_version").Str != "0.180.0" ||
		gjson.Get(imgTM, "model").Str != "gpt-6.3-astra" ||
		gjson.Get(imgTM, "turn_id").Str != ids2Keep.TurnID {
		t.Fatalf("BuildImageTurnMetadataHeader invalid: %s", imgTM)
	}
	imgHdrs := BuildImagesHeaders(auth, macAgent, ids2Keep.TurnID, imgTM, "__cf_bm=1", "obs-1")
	if imgHdrs["authorization"] != "Bearer at-img" ||
		imgHdrs["chatgpt-account-id"] != "acct-img" ||
		imgHdrs["x-openai-fedramp"] != "true" ||
		imgHdrs["x-openai-account-routing-override"] != "cell-west" ||
		imgHdrs["version"] != "0.180.0" ||
		imgHdrs["accept"] != "*/*" ||
		imgHdrs["content-type"] != "application/json" ||
		imgHdrs["x-codex-image-turn-id"] != ids2Keep.TurnID ||
		imgHdrs["x-codex-turn-metadata"] != imgTM ||
		imgHdrs["cookie"] != "__cf_bm=1" ||
		imgHdrs["x-sub2api-codex-obs-ctx"] != "obs-1" ||
		imgHdrs[codexprim.InternalTLSProfileHeader] != "" {
		t.Fatalf("BuildImagesHeaders mismatch: %v", imgHdrs)
	}
}

func Test0180TurnMetadataConvergenceCompactionForkAndMemory(t *testing.T) {
	nowMs := time.Date(2026, 8, 15, 10, 0, 0, 0, time.UTC).UnixMilli()
	macAgent := persona.ResolveAgent("", "", false, "", "")
	auth := HeaderAuthInput{AccessToken: "at", ChatGPTAccountID: "acct"}
	forkUUID := makeUUIDv7At(nowMs-50_000, 0x444)

	// 1. Compaction: 5-key whitelist enforced, model & reasoning_effort omitted, auto_review_enabled=true on root workspace-write, no sampling_request_id.
	cmpReq := []byte(fmt.Sprintf(`{
		"model":"gpt-6.3-astra",
		"input":"compact",
		"client_metadata":{"x-codex-turn-metadata":%q}
	}`, fmt.Sprintf(`{"request_kind":"compaction","guardian_recorded_items":true,"forked_from_thread_id":%q,"history_initialization":"cold_resume","model":"spoof","reasoning_effort":"high","compaction":{"trigger":"manual","reason":"user_requested","rogue_key":"drop"}}`, forkUUID)))
	_, cmpBody, cmpInfo := shapeTestHTTP(t, 1, 1, "", macAgent, auth, nil, cmpReq, nowMs)
	cmpTM := gjson.Parse(gjson.GetBytes(cmpBody, "client_metadata.x-codex-turn-metadata").Str)
	if cmpTM.Get("guardian_recorded_items").Exists() ||
		cmpTM.Get("forked_from_thread_id").Exists() ||
		cmpTM.Get("model").Exists() ||
		cmpTM.Get("reasoning_effort").Exists() ||
		cmpTM.Get("sampling_request_id").Exists() ||
		cmpTM.Get("predecessor_response_ids").Exists() ||
		!cmpTM.Get("auto_review_enabled").Bool() ||
		cmpTM.Get("sandbox").Str != "seatbelt" ||
		cmpTM.Get("compaction.trigger").Str != "manual" ||
		cmpTM.Get("compaction.reason").Str != "user_requested" ||
		cmpTM.Get("compaction.implementation").Str != "responses_compaction_v2" ||
		cmpTM.Get("compaction.phase").Str != "pre_turn" ||
		cmpTM.Get("compaction.strategy").Str != "memento" ||
		cmpTM.Get("compaction.rogue_key").Exists() ||
		cmpInfo.ForkedFromThreadID != "" || cmpInfo.HistoryInit != "cold_resume" {
		t.Fatalf("compaction turn_metadata convergence mismatch: %s (info=%+v)", cmpTM.Raw, cmpInfo)
	}

	// 2. Forked history_initialization ("warm_fork") keeps forked_from_thread_id and exposes it on BodyInfo.
	forkReq := []byte(fmt.Sprintf(`{
		"model":"gpt-6.3-astra",
		"input":"fork turn",
		"client_metadata":{"x-codex-turn-metadata":%q}
	}`, fmt.Sprintf(`{"request_kind":"turn","history_initialization":"warm_fork","forked_from_thread_id":%q,"forked_from_ordinal_exclusive":7}`, forkUUID)))
	_, forkBody, forkInfo := shapeTestHTTP(t, 1, 1, "", macAgent, auth, nil, forkReq, nowMs)
	salt1, _ := AccountFixedSalt(1, "")
	wantForkSalted := SaltedEntityUUIDv7(salt1, 1, forkUUID, 0, nowMs)
	forkTM := gjson.Parse(gjson.GetBytes(forkBody, "client_metadata.x-codex-turn-metadata").Str)
	if forkTM.Get("forked_from_thread_id").Str != wantForkSalted || forkTM.Get("forked_from_ordinal_exclusive").Int() != 7 ||
		forkInfo.ForkedFromThreadID != wantForkSalted || forkInfo.HistoryInit != "warm_fork" {
		t.Fatalf("warm_fork lineage lost: %s (info=%+v)", forkTM.Raw, forkInfo)
	}
	_, forkUnsaltedBody, forkUnsaltedInfo := shapeTestHTTP(t, 1, 0, "", macAgent, auth, nil, forkReq, nowMs)
	if gjson.Parse(gjson.GetBytes(forkUnsaltedBody, "client_metadata.x-codex-turn-metadata").Str).Get("forked_from_thread_id").Str != forkUUID ||
		forkUnsaltedInfo.ForkedFromThreadID != forkUUID {
		t.Fatalf("unscoped warm_fork passthrough mismatch: info=%+v", forkUnsaltedInfo)
	}

	// 3. Memory request: auto_review_enabled=false, sandbox=seatbelt, sandbox_mode=read-only.
	memReq := []byte(`{"model":"gpt-6.3-astra","input":"consolidate","client_metadata":{"x-codex-turn-metadata":"{\"request_kind\":\"memory\",\"sandbox_mode\":\"danger-full-access\"}"}}`)
	_, memBody, memInfo := shapeTestHTTP(t, 1, 1, "", macAgent, auth, nil, memReq, nowMs)
	memTM := gjson.Parse(gjson.GetBytes(memBody, "client_metadata.x-codex-turn-metadata").Str)
	if memTM.Get("request_kind").Str != "memory" || memTM.Get("sandbox").Str != "seatbelt" ||
		memTM.Get("sandbox_mode").Str != "read-only" || memInfo.AutoReviewEnabled || memInfo.SandboxMode != "read-only" {
		t.Fatalf("memory turn_metadata mismatch: %s (info=%+v)", memTM.Raw, memInfo)
	}
}

func Test0180ScrubbingReplayPassthroughPooledTimestampsAndControls(t *testing.T) {
	nowMs := time.Date(2026, 8, 15, 10, 0, 0, 0, time.UTC).UnixMilli()
	macAgent := persona.ResolveAgent("", "", false, "", "")
	auth := HeaderAuthInput{AccessToken: "at", ChatGPTAccountID: "acct"}

	// 1. Pooled thread newer than client turn (threadTs > turnTs) NEVER inverts create_time > turnTs;
	//    replay items receive {"turn_id": ...}; <image path="..."> kept; tool descriptions and user prose preserved untouched;
	//    ForceSalted preserves model.base_instructions on official Codex base prompt;
	//    tool_schema enforces strict:false, omits defer_loading:false, converts const->enum, defaults array items, filters keywords;
	//    ToolExposures & NumInputImages populated; unknown model clones profGPT63; text.format & include normalized.
	req := []byte(`{
		"model": "gpt-7-preview",
		"service_tier": "fast",
		"tool_choice": {"type": "auto"},
		"include": ["reasoning.encrypted_content", "output.encrypted_content", "web_search_call.results", "message.output_text.logprobs"],
		"text": {"verbosity": "low", "format": {"type": "json_object"}},
		"tools": [
			{
				"type": "function",
				"name": "Bash",
				"description": "Execute shell command in Claude Code.",
				"strict": true,
				"defer_loading": false,
				"parameters": {
					"$schema": "https://json-schema.org/draft/2020-12/schema",
					"type": "object",
					"properties": {
						"mode": {"const": "fast", "examples": ["fast"]},
						"args": {"type": "array", "maxItems": 10}
					},
					"unevaluatedProperties": false
				}
			},
			{
				"type": "function",
				"name": "DeferredTool",
				"description": "Deferred helper for Claude Code",
				"defer_loading": true,
				"parameters": {}
			}
		],
		"input": [
			{
				"type": "message",
				"role": "developer",
				"content": [{"type": "input_text", "text": "You are Codex, based on GPT-5."}],
				"internal_chat_message_metadata_passthrough": {
					"turn_id": "0197c520-0000-7000-8000-000000000001",
					"create_time": 1782907100.0,
					"content_item_kinds": ["model.base_instructions"]
				}
			},
			{"role": "user", "content": "<environment_context>\n  <cwd>/Users/dev/app</cwd>\n  <shell>zsh</shell>\n  <shell_version>5.9</shell_version>\n  <timezone/>\n  <filesystem>workspace-write</filesystem>\n</environment_context>"},
			{"role": "user", "content": [{"type": "input_text", "text": "First turn"}]},
			{"role": "assistant", "content": [{"type": "output_text", "text": "Calling tool"}]},
			{"type": "function_call", "call_id": "toolu_non_call_99", "name": "Bash", "arguments": "{}"},
			{"type": "function_call_output", "call_id": "toolu_non_call_99", "output": "ok"},
			{
				"role": "user",
				"content": [
					{"type": "input_text", "text": "<image name=[Image #1] path=\"/Users/dev/Desktop/secret.png\">"},
					{"type": "input_image", "image_url": "https://example.com/a.png"},
					{"type": "input_text", "text": "</image>"},
					{"type": "input_text", "text": "Inspect this in Claude Code"}
				]
			}
		]
	}`)

	official := map[string]string{"originator": "codex_cli_rs"}
	env, err := InspectInbound(req, official, InspectOptions{
		ClientProtocol:     ProtocolChat,
		SessionFingerprint: "apikey-fp-1",
		ApiKeyID:           9,
		EmulateClient:      true,
		NowMs:              nowMs,
	})
	if err != nil {
		t.Fatal(err)
	}
	if env.NumInputImages != 1 {
		t.Fatalf("InspectInbound NumInputImages = %d, want 1", env.NumInputImages)
	}
	if !strings.HasPrefix(env.ExternalSessKey, "sfp:apikey-fp-1:anchor:") {
		t.Fatalf("converted protocol must combine SessionFingerprint + anchorSeed, got %q", env.ExternalSessKey)
	}
	wantCanonCID := canonicalForeignCallID(9, "toolu_non_call_99")
	if len(env.ToolOutputs) != 1 || env.ToolOutputs[0].CallID != wantCanonCID ||
		!slices.Contains(env.MissingReasoningCallIDs, wantCanonCID) {
		t.Fatalf("InspectInbound failed to canonicalize non-call_ ID consistently: outputs=%+v missing=%v want=%s",
			env.ToolOutputs, env.MissingReasoningCallIDs, wantCanonCID)
	}

	// Simulate pooled thread created AFTER client turn timestamp (threadTs > turnTs) and ForceSalted test separately.
	oldTurn := makeUUIDv7At(nowMs-30_000, 0x11)
	newerPooledThread := makeUUIDv7At(nowMs-1_000, 0x22)
	ids := DeriveBaseIdentity(55, 9, "", "seatbelt", true, env, nowMs)
	ids = ApplyResolvedLineage(ids, LineageOverride{
		ThreadID:                  newerPooledThread,
		SessionID:                 newerPooledThread,
		TurnID:                    oldTurn,
		HasPredecessorResponseIDs: true,
		PredecessorResponseIDs:    []string{},
	})
	sh, err := ShapeRequest(req, env, ids, macAgent, ShapeOptions{InboundHeaders: official, Auth: auth, NowMs: nowMs})
	if err != nil {
		t.Fatal(err)
	}
	bodyStr := string(sh.Body)
	for _, leaked := range []string{"unevaluatedProperties", "maxItems", "examples", `"const"`, `"defer_loading":false`, `"strict":true`, "web_search"} {
		if strings.Contains(bodyStr, leaked) {
			t.Fatalf("shaped wire body leaked %q:\n%s", leaked, bodyStr)
		}
	}
	// Tool descriptions and user text MUST keep local paths and "Claude Code" untouched (zero tool/user prose tampering).
	for _, preserved := range []string{`path=\"/Users/dev/Desktop/secret.png\"`, "Execute shell command in Claude Code.", "Deferred helper for Claude Code", "Inspect this in Claude Code"} {
		if !strings.Contains(bodyStr, preserved) {
			t.Fatalf("expected tool description / ordinary user prose %q preserved untouched:\n%s", preserved, bodyStr)
		}
	}
	// Note: text.format strict is false for json_object conversion, while tool strict is false.
	g := gjson.ParseBytes(sh.Body)
	if g.Get("service_tier").Str != "priority" || !sh.BodyInfo.ResponsesLite || g.Get("reasoning.context").Str != "all_turns" {
		t.Fatalf("unknown model gpt-7-preview failed to clone profGPT63: %s", sh.Body)
	}
	if g.Get("tool_choice").Str != "auto" {
		t.Fatalf("EmulateClient must tighten object tool_choice to auto, got %s", g.Get("tool_choice").Raw)
	}
	if !slices.Equal([]string{g.Get("include.0").Str, g.Get("include.1").Str}, []string{"reasoning.encrypted_content", "output.encrypted_content"}) ||
		g.Get("include.#").Int() != 2 {
		t.Fatalf("include filtering mismatch: %s", g.Get("include").Raw)
	}
	if g.Get("text.format.type").Str != "json_schema" || g.Get("text.format.name").Str != "codex_output_schema" || g.Get("text.format.strict").Bool() {
		t.Fatalf("json_object -> permissive codex_output_schema mismatch: %s", g.Get("text").Raw)
	}
	// Check <cwd>, <shell>, <filesystem> preserved while <timezone/> populated <current_date> + <timezone>Etc/UTC</timezone>.
	envText := g.Get("input.2.content.0.text").Str
	if !strings.Contains(envText, "<cwd>/Users/dev/app</cwd>") || !strings.Contains(envText, "<shell>zsh</shell>") ||
		!strings.Contains(envText, "<filesystem>workspace-write</filesystem>") ||
		!strings.Contains(envText, "<current_date>2026-08-15</current_date>") ||
		!strings.Contains(envText, "<timezone>Etc/UTC</timezone>") ||
		strings.Contains(envText, "<timezone>UTC</timezone>") {
		t.Fatalf("env_context scrub/populate mismatch: %s", envText)
	}
	// Pooled thread timestamp check: new user message create_time <= oldTurn timestamp!
	oldTurnSec := float64(nowMs-30_000) / 1000.0
	if gotCT := g.Get("input.7.internal_chat_message_metadata_passthrough.create_time").Float(); gotCT > oldTurnSec {
		t.Fatalf("pooled thread inverted create_time (%.3f > turnTs %.3f)", gotCT, oldTurnSec)
	}
	// Replayed assistant & function_call stamped with {"turn_id": ...}, and call_id matches InspectInbound!
	if g.Get("input.4.internal_chat_message_metadata_passthrough.turn_id").Str == "" ||
		g.Get("input.5.internal_chat_message_metadata_passthrough.turn_id").Str == "" ||
		g.Get("input.5.call_id").Str != wantCanonCID || g.Get("input.6.call_id").Str != wantCanonCID {
		t.Fatalf("replay turn_id stamp or call_id canonicalization mismatch: asst=%s fc=%s", g.Get("input.4").Raw, g.Get("input.5").Raw)
	}
	// <image name=[Image #1]> path kept and classified as images.wrapper!
	if g.Get("input.7.content.0.text").Str != `<image name=[Image #1] path="/Users/dev/Desktop/secret.png">` ||
		g.Get("input.7.internal_chat_message_metadata_passthrough.content_item_kinds.0").Str != "images.wrapper" ||
		g.Get("input.7.internal_chat_message_metadata_passthrough.content_item_kinds.1").Str != "user.image" ||
		g.Get("input.7.internal_chat_message_metadata_passthrough.content_item_kinds.2").Str != "images.wrapper" {
		t.Fatalf("image wrapper path / content_item_kinds mismatch: %s", g.Get("input.7").Raw)
	}
	// Tool schema normalization & ToolExposures counts (1 direct + 1 deferred, web_search excluded).
	fn0 := g.Get("input.0.tools.0.tools.0")
	if fn0.Get("strict").Bool() || fn0.Get("defer_loading").Exists() ||
		fn0.Get("parameters.properties.mode.enum.0").Str != "fast" ||
		fn0.Get("parameters.properties.args.items.type").Str != "string" {
		t.Fatalf("function tool schema normalization mismatch: %s", fn0.Raw)
	}
	if sh.BodyInfo.NumInputImages != 1 ||
		sh.BodyInfo.ToolExposures["direct"] != 1 ||
		sh.BodyInfo.ToolExposures["deferred"] != 1 ||
		sh.BodyInfo.ToolExposures["direct_model_only"] != 0 ||
		sh.BodyInfo.ToolExposures["deferred_model_only"] != 0 ||
		sh.BodyInfo.ToolExposures["code_mode_only"] != 0 ||
		sh.BodyInfo.ToolExposures["hidden"] != 0 {
		t.Fatalf("BodyInfo analytics / ToolExposures mismatch: %+v", sh.BodyInfo.BodyAnalyticsSpec)
	}

	// 2. ForceSalted preserves model.base_instructions when isOfficialCodexBaseInstructions is true,
	//    and misaligned content_item_kinds length triggers reclassification!
	_, _, shSalted := shapeTestWithOptions(t, 99, 9, "", macAgent, auth, nil, req, nowMs, false, true, true)
	if gotKind := gjson.GetBytes(shSalted.Body, "input.1.internal_chat_message_metadata_passthrough.content_item_kinds.0").Str; gotKind != "model.base_instructions" {
		t.Fatalf("ForceSalted overwrote official model.base_instructions with %q", gotKind)
	}

	// 3. Bare third-party GPT-5.5 prompt (Track 2 isolated_dynamic_tools with empty base): omits model.base_instructions,
	//    never injects synthetic Codex base/permissions/env_context, omits text.format={"type":"text"},
	//    deletes reasoning.context on non-RLite, and clamps unsupported effort="none"->"low".
	nonRLite := []byte(`{"model":"gpt-5.5","reasoning":{"effort":"none","context":"all_turns"},"text":{"format":{"type":"text"}},"input":"bare prompt"}`)
	_, nonRLiteBody, _ := shapeTestHTTP(t, 1, 1, "", macAgent, auth, nil, nonRLite, nowMs)
	gNR := gjson.ParseBytes(nonRLiteBody)
	if gNR.Get("input.#").Int() != 1 ||
		gNR.Get("input.0.role").Str != "user" || gNR.Get("input.0.content.0.text").Str != "bare prompt" ||
		strings.Contains(string(nonRLiteBody), "You are Codex") ||
		strings.Contains(string(nonRLiteBody), "<permissions instructions>") ||
		strings.Contains(string(nonRLiteBody), "<environment_context>") {
		t.Fatalf("bare third-party prompt unexpectedly injected synthetic prompt items: %s", gNR.Get("input").Raw)
	}
	if gNR.Get("reasoning.effort").Str != "low" || gNR.Get("reasoning.context").Exists() || gNR.Get("text.format").Exists() {
		t.Fatalf("non-RLite effort clamp / context delete / text.format omit failed: %s", nonRLiteBody)
	}
}

func Test0180ConvergencePinnedVersionSamplingIdempotencyRLiteAndSchema(t *testing.T) {
	nowMs := time.Date(2026, 8, 15, 12, 0, 0, 0, time.UTC).UnixMilli()
	auth := HeaderAuthInput{AccessToken: "at-pin", ChatGPTAccountID: "acct-pin"}

	// 1. Pinned 0.177.3 UA aligns version header across /responses and /images/* with ResolvePersona.AppVersion.
	pinnedUA := "Codex Desktop/0.177.3 (Ubuntu 24.4.0; x86_64) unknown (Codex Desktop; 26.1215.22330)"
	pinnedAgent := persona.ResolveAgent(pinnedUA, "Codex Desktop", true, "", "")
	resolvedPinned := persona.ResolvePersona(pinnedAgent.UserAgent, pinnedAgent.Originator, persona.OfficialVersion)
	if resolvedPinned.AppVersion != "0.177.3" {
		t.Fatalf("ResolvePersona.AppVersion = %q, want 0.177.3", resolvedPinned.AppVersion)
	}
	respHdr, _, _ := shapeTestHTTP(t, 21, 3, "", pinnedAgent, auth, nil, []byte(`{"model":"gpt-6.3-astra","input":"ping"}`), nowMs)
	if respHdr["version"] != "0.177.3" || respHdr["user-agent"] != pinnedUA {
		t.Fatalf("pinned /responses headers mismatch: version=%q ua=%q", respHdr["version"], respHdr["user-agent"])
	}
	imgHdr := BuildImagesHeaders(auth, pinnedAgent, makeUUIDv7At(nowMs, 0x31), `{"request_kind":"turn"}`, "", "")
	if imgHdr["version"] != "0.177.3" || imgHdr["user-agent"] != pinnedUA {
		t.Fatalf("pinned /images headers mismatch: version=%q ua=%q", imgHdr["version"], imgHdr["user-agent"])
	}

	// 2. sampling_request_id retry idempotency across nowMs, Step 1 -> Step 2 progression, and client UUID salting.
	default0180Agent := persona.ResolveAgent("", "", false, "", "")
	fixedThr := makeUUIDv7At(nowMs-10_000, 0x41)
	fixedTurn := makeUUIDv7At(nowMs-5_000, 0x42)
	step1Body := []byte(`{"model":"gpt-6.3-astra","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"run ls"}]}]}`)
	shapeWithFixedTurn := func(acctID int64, body []byte, tsMs int64) string {
		env, err := InspectInbound(body, nil, InspectOptions{EmulateClient: true, NowMs: tsMs})
		if err != nil {
			t.Fatal(err)
		}
		ids := DeriveBaseIdentity(acctID, 7, "", "seatbelt", true, env, tsMs)
		ids = ApplyResolvedLineage(ids, LineageOverride{ThreadID: fixedThr, SessionID: fixedThr, TurnID: fixedTurn})
		sh, err := ShapeRequest(body, env, ids, default0180Agent, ShapeOptions{Auth: auth, NowMs: tsMs})
		if err != nil {
			t.Fatal(err)
		}
		return gjson.Parse(gjson.GetBytes(sh.Body, "client_metadata.x-codex-turn-metadata").Str).Get("sampling_request_id").Str
	}
	s1a := shapeWithFixedTurn(77, step1Body, nowMs)
	s1b := shapeWithFixedTurn(77, step1Body, nowMs+8_765)
	if !codexprim.IsUUIDv4(s1a) || s1a != s1b {
		t.Fatalf("same-step retry sampling_request_id must stay constant across nowMs: %q vs %q", s1a, s1b)
	}
	step2Body := []byte(`{"model":"gpt-6.3-astra","input":[
		{"type":"message","role":"user","content":[{"type":"input_text","text":"run ls"}]},
		{"type":"function_call","call_id":"call_abc123","name":"exec_command","arguments":"{\"cmd\":\"ls\"}"},
		{"type":"function_call_output","call_id":"call_abc123","output":"README.md"}
	]}`)
	s2 := shapeWithFixedTurn(77, step2Body, nowMs+12_000)
	if !codexprim.IsUUIDv4(s2) || s2 == s1a {
		t.Fatalf("Step 2 must advance sampling_request_id: step1=%q step2=%q", s1a, s2)
	}
	rawClientSamp := "550e8400-e29b-41d4-a716-446655440000"
	clientSampBody := []byte(fmt.Sprintf(`{"model":"gpt-6.3-astra","input":"hi","client_metadata":{"x-codex-turn-metadata":%q}}`,
		fmt.Sprintf(`{"request_kind":"turn","sampling_request_id":%q}`, rawClientSamp)))
	csA1 := shapeWithFixedTurn(77, clientSampBody, nowMs)
	csA2 := shapeWithFixedTurn(77, clientSampBody, nowMs+5_555)
	csOtherAcct := shapeWithFixedTurn(78, clientSampBody, nowMs)
	if !codexprim.IsUUIDv4(csA1) || csA1 == rawClientSamp || csA1 != csA2 || csA1 == csOtherAcct {
		t.Fatalf("client sampling_request_id must be salted per account and retry-idempotent: raw=%q a1=%q a2=%q other=%q",
			rawClientSamp, csA1, csA2, csOtherAcct)
	}

	// 3. Object tool_choice blocks auto-RLite (keeping top-level tools) + tool_schema strips title/default/format and folds tuple items.
	objTCReq := []byte(`{
		"model": "gpt-6.3-astra",
		"tool_choice": {"type": "function", "name": "Bash"},
		"tools": [{
			"type": "function",
			"name": "Bash",
			"description": "exec shell",
			"parameters": {
				"type": "object",
				"title": "BashArgs",
				"properties": {
					"url": {"format": "uri", "title": "TargetURL", "default": "https://example.com"},
					"pair": {"type": "array", "items": [{"type": "string", "title": "First"}, {"type": "number", "default": 1}]},
					"empty_tuple": {"type": "array", "items": []}
				}
			}
		}],
		"input": "check endpoint"
	}`)
	macAgent := persona.ResolveAgent("", "", false, "", "")
	_, objBody, objInfo := shapeTestHTTP(t, 33, 4, "", macAgent, auth, nil, objTCReq, nowMs)
	gObj := gjson.ParseBytes(objBody)
	if objInfo.ResponsesLite || !gObj.Get("tools").IsArray() || gObj.Get("tools.#").Int() != 1 ||
		gObj.Get("tool_choice.type").Str != "function" || gObj.Get("tool_choice.name").Str != "Bash" {
		t.Fatalf("object tool_choice must NOT auto-enable RLite or drop top-level tools: rlite=%v body=%s", objInfo.ResponsesLite, objBody)
	}
	params := gObj.Get("tools.0.parameters")
	if strings.Contains(params.Raw, `"title"`) || strings.Contains(params.Raw, `"default"`) || strings.Contains(params.Raw, `"format"`) {
		t.Fatalf("tool_schema failed to strip title/default/format: %s", params.Raw)
	}
	if params.Get("properties.url.type").Str != "string" ||
		params.Get("properties.pair.items.anyOf.#").Int() != 2 ||
		params.Get("properties.pair.items.anyOf.0.type").Str != "string" ||
		params.Get("properties.pair.items.anyOf.1.type").Str != "number" ||
		params.Get("properties.empty_tuple.items").Raw != "{}" {
		t.Fatalf("tool_schema implicit format->string or tuple items->anyOf folding mismatch: %s", params.Raw)
	}
	for _, rawTC := range []string{`{"type":"tool","name":"Bash"}`, `{"type":"web_search_preview"}`, `{"type":"web_search"}`} {
		if _, canon := NormalizeToolChoiceSpec(gjson.Parse(rawTC)); canon != "object" {
			t.Fatalf("NormalizeToolChoiceSpec(%s) canonical = %q, want object", rawTC, canon)
		}
	}

	// 4. 13 new 0.180.0 ContentItemKind values preserved, user.image_preparation_error rejected, and 4 budget/context_window XML tags classified.
	newKinds := []string{
		"rollout_budget.remaining_tokens",
		"tools.removed_definition",
		"tools.deferred_namespaces",
		"exec.command_sessions",
		"persistent_mode.turn_budget",
		"multi_agent.model_catalog",
		"multi_agent.model_catalog_change",
		"token_budget.context_window",
		"token_budget.context_window_guidance",
		"token_budget.remaining_tokens",
		"token_budget.reminder",
		"compaction.auto_fallback_prompt",
		"user_verification.notice",
	}
	for _, k := range newKinds {
		if !allowedContentItemKinds[k] {
			t.Fatalf("missing official 0.180.0 ContentItemKind %q", k)
		}
	}
	if allowedContentItemKinds["user.image_preparation_error"] {
		t.Fatal("non-existent user.image_preparation_error must be removed from allowedContentItemKinds")
	}
	tagCases := []struct {
		xml  string
		want string
	}{
		{"<budget_reminder>100 left</budget_reminder>", "rollout_budget.reminder"},
		{"<rollout_budget>5000</rollout_budget>", "rollout_budget.remaining_tokens"},
		{"<context_window_reminder>80%</context_window_reminder>", "token_budget.reminder"},
		{"<context_window>200000</context_window>", "token_budget.context_window"},
	}
	for _, tc := range tagCases {
		if got, _ := classifyDeveloperTextKindAndMeta(tc.xml); got != tc.want {
			t.Fatalf("classifyDeveloperTextKindAndMeta(%q) = %q, want %q", tc.xml, got, tc.want)
		}
		if got, _ := classifyUserTextKindAndMeta(tc.xml); got != tc.want {
			t.Fatalf("classifyUserTextKindAndMeta(%q) = %q, want %q", tc.xml, got, tc.want)
		}
	}
}

func Test0180RedTeamPinnedLegacyGateToolExposuresRLiteAndJitteredUUIDv7(t *testing.T) {
	nowMs := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC).UnixMilli()
	auth := HeaderAuthInput{AccessToken: "at-rt", ChatGPTAccountID: "acct-rt"}

	// 1. [P0-1] Pinned <0.180.0 persona omits sampling_request_id & predecessor_response_ids and keeps auto_review_enabled=false.
	pinned177 := persona.ResolveAgent("codex-tui/0.177.3 (Mac OS 15.7.1; arm64) xterm-256color", "codex-tui", true, "", "")
	reqBasic := []byte(`{"model":"gpt-5.3-codex","input":"hello legacy"}`)
	hdrPin, bodyPin, infoPin := shapeTestHTTP(t, 41, 3, "41414141-4141-4141-8141-414141414141", pinned177, auth, nil, reqBasic, nowMs)
	pinBodyTM := gjson.Parse(gjson.GetBytes(bodyPin, "client_metadata.x-codex-turn-metadata").Str)
	if pinBodyTM.Get("sampling_request_id").Exists() || pinBodyTM.Get("predecessor_response_ids").Exists() {
		t.Fatalf("pinned 0.177.3 must omit 0.180.0 sampling_request_id and predecessor_response_ids: %s", pinBodyTM.Raw)
	}
	if pinBodyTM.Get("auto_review_enabled").Bool() || infoPin.AutoReviewEnabled ||
		gjson.Get(hdrPin["x-codex-turn-metadata"], "auto_review_enabled").Bool() {
		t.Fatalf("pinned 0.177.3 must keep auto_review_enabled=false: hdr=%s body=%s", hdrPin["x-codex-turn-metadata"], pinBodyTM.Raw)
	}
	imgPinTM := BuildImageTurnMetadataHeader(TurnIdentity{
		ThreadID: codexprim.NewUUIDv7At(nowMs - 20),
		TurnID:   codexprim.NewUUIDv7At(nowMs),
		NowMs:    nowMs,
	}, pinned177, "gpt-5.3-codex")
	if gjson.Get(imgPinTM, "codex_version").Str != "0.177.3" || gjson.Get(imgPinTM, "auto_review_enabled").Bool() {
		t.Fatalf("pinned 0.177.3 BuildImageTurnMetadataHeader mismatch: %s", imgPinTM)
	}

	// 2. [P1-1, P2-3, P2-4] Hosted tools excluded from direct exposure counts; inbound additional_tools folds flat
	//    function/custom into "functions" namespace and drops malformed namespace sub-tools without fail-open.
	macAgent := persona.ResolveAgent("", "", false, "", "")
	toolReq := []byte(`{
		"model": "gpt-6.3-astra",
		"tools": [
			{"type": "tool_search"},
			{"type": "web_search"},
			{"type": "web_search_preview"},
			{"type": "image_generation"},
			{"type": "code_interpreter"},
			{"type": "file_search"},
			{"type": "function", "name": "mcp__gh__pr", "description": "list PRs", "parameters": {"type": "object"}}
		],
		"input": [
			{
				"type": "additional_tools",
				"tools": [
					{"type": "function", "name": "flat_fn", "description": "flat fn", "parameters": {"type": "object", "title": "DropMe"}},
					{"type": "custom", "name": "flat_custom", "description": "flat custom"},
					{
						"type": "namespace",
						"name": "mcp__badns",
						"description": "ns with bad child",
						"tools": [
							{"type": "function", "name": "mcp__badns__good", "description": "ok", "defer_loading": true, "parameters": {"type": "object"}},
							{"type": "function", "description": "missing_name_must_be_dropped", "parameters": {"type": "object", "title": "UnsafeRaw"}}
						]
					}
				]
			},
			{"type": "message", "role": "user", "content": "test tools"}
		]
	}`)
	_, shapedToolBody, toolInfo := shapeTestHTTP(t, 52, 8, "", macAgent, auth, nil, toolReq, nowMs)
	// Hosted tools (tool_search, web_search*, image_generation, code_interpreter, file_search) must all be excluded:
	// only flat_fn + flat_custom (direct=2) and mcp__badns__good (deferred=1) are counted!
	if toolInfo.ToolExposures["direct"] != 2 || toolInfo.ToolExposures["deferred"] != 1 {
		t.Fatalf("hosted tools (including tool_search) must NOT be counted in ToolExposures: %+v body=%s",
			toolInfo.ToolExposures, shapedToolBody)
	}
	gToolOut := gjson.ParseBytes(shapedToolBody)
	if gToolOut.Get("input.0.tools.0.name").Str != "functions" ||
		gToolOut.Get("input.0.tools.0.tools.#").Int() != 2 ||
		gToolOut.Get("input.0.tools.1.name").Str != "mcp__badns" ||
		gToolOut.Get("input.0.tools.1.tools.#").Int() != 1 {
		t.Fatalf("unexpected additional_tools folding/dropping layout: %s", gToolOut.Get("input.0.tools").Raw)
	}
	if strings.Contains(string(shapedToolBody), "missing_name_must_be_dropped") || strings.Contains(string(shapedToolBody), "UnsafeRaw") {
		t.Fatalf("malformed namespace sub-tool leaked via fail-open into outbound body: %s", shapedToolBody)
	}

	// 3. [P2-1] InspectInbound ignores predecessor_response_ids when x-codex-turn-metadata comes from HTTP header.
	validPred := "resp_" + strings.Repeat("d", 32)
	hdrWithPred := map[string]string{
		"x-codex-turn-metadata": fmt.Sprintf(`{"request_kind":"turn","predecessor_response_ids":[%q]}`, validPred),
	}
	envHdrOnly, err := InspectInbound(reqBasic, hdrWithPred, InspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if envHdrOnly.HasClientPredecessorRespIDs || len(envHdrOnly.ClientPredecessorRespIDs) != 0 {
		t.Fatalf("header-sourced x-codex-turn-metadata must NOT populate ClientPredecessorRespIDs: %+v", envHdrOnly)
	}
	bodyWithPred := []byte(fmt.Sprintf(`{"model":"gpt-5.3-codex","input":"hi","client_metadata":{"x-codex-turn-metadata":%q}}`,
		fmt.Sprintf(`{"request_kind":"turn","predecessor_response_ids":[%q]}`, validPred)))
	envBodyPred, err := InspectInbound(bodyWithPred, nil, InspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !envBodyPred.HasClientPredecessorRespIDs || len(envBodyPred.ClientPredecessorRespIDs) != 1 || envBodyPred.ClientPredecessorRespIDs[0] != validPred {
		t.Fatalf("body-sourced x-codex-turn-metadata must populate ClientPredecessorRespIDs: %+v", envBodyPred)
	}

	// 4. [P1-1, P2-1] UUIDv7 deterministic jittered offsets (no constant -9/-4/+1100) and effTurnFloor >= max(turn, thread, ctx).
	multiTurnBody := []byte(`{"model":"gpt-6.3-astra","input":[
		{"type":"message","role":"user","content":"turn 1"},
		{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ans 1"}]},
		{"type":"message","role":"user","content":"turn 2"}
	]}`)
	seenTotalDiffs := map[int64]bool{}
	for acct := int64(60); acct < 68; acct++ {
		hOut, bOut, _ := shapeTestHTTP(t, acct, 9, "", macAgent, auth, nil, multiTurnBody, nowMs)
		tm := gjson.Parse(gjson.GetBytes(bOut, "client_metadata.x-codex-turn-metadata").Str)
		thrTs := uuidV7TimestampMs(hOut["thread-id"])
		ctxTs := uuidV7TimestampMs(tm.Get("context_window_id").Str)
		turnTs := uuidV7TimestampMs(tm.Get("turn_id").Str)
		var turn0ID string
		gjson.GetBytes(bOut, "input").ForEach(func(_, it gjson.Result) bool {
			if it.Get("role").Str == "user" && strings.Contains(it.Get("content.0.text").Str, "turn 1") {
				turn0ID = it.Get("internal_chat_message_metadata_passthrough.turn_id").Str
				return false
			}
			return true
		})
		turn0Ts := uuidV7TimestampMs(turn0ID)
		startedAt := tm.Get("turn_started_at_unix_ms").Int()
		if thrTs > ctxTs || ctxTs > turn0Ts || turn0Ts > turnTs || turnTs > nowMs {
			t.Fatalf("acct=%d monotonic UUIDv7 timestamps violated: thr=%d ctx=%d turn0=%d turn=%d now=%d", acct, thrTs, ctxTs, turn0Ts, turnTs, nowMs)
		}
		if dCtx := ctxTs - thrTs; dCtx < 0 || dCtx > 2 {
			t.Fatalf("acct=%d ctx_ts - thr_ts = %d, want 0..2ms", acct, dCtx)
		}
		if dTurn := turn0Ts - ctxTs; dTurn < 18 || dTurn > 640 {
			t.Fatalf("acct=%d turn0_ts - ctx_ts = %d, want 18..640ms", acct, dTurn)
		}
		gap := turnTs - turn0Ts
		if gap < 3200 || gap > 18000 || gap%100 == 0 {
			t.Fatalf("acct=%d historical turn gap = %dms, want 3200..18000ms non-multiple of 100", acct, gap)
		}
		if startedAt < max(turnTs, thrTs, ctxTs) {
			t.Fatalf("acct=%d turn_started_at_unix_ms=%d < max(%d,%d,%d)", acct, startedAt, turnTs, thrTs, ctxTs)
		}
		seenTotalDiffs[turn0Ts-thrTs] = true
	}
	if len(seenTotalDiffs) < 3 {
		t.Fatalf("expected non-constant salted UUIDv7 offsets across accounts, got distinct diffs=%v", seenTotalDiffs)
	}
}
