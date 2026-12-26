package codex

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"
)

type modelParityExpectation struct {
	model            string
	useRLite         bool
	defaultEffort    string
	defaultVerbosity string
	replAutoReview   bool
}

var allCodexModelExpectations = []modelParityExpectation{
	{"gpt-6.3-astra", true, "low", "low", true},
	{"gpt-6.2-astra", true, "low", "low", true},
	{"gpt-6.2-sol", true, "low", "low", true},
	{"gpt-6.1-sol", true, "low", "low", true},
	{"gpt-6.1-terra", true, "low", "low", true},
	{"gpt-6-astra", true, "low", "low", true},
	{"gpt-6-sol", true, "medium", "low", true},
	{"gpt-6-luna", true, "medium", "low", false},
	{"gpt-5.6-sol", true, "low", "low", false},
	{"gpt-5.6-terra", true, "medium", "low", false},
	{"gpt-5.6-luna", true, "medium", "low", false},
	{"gpt-5.5", false, "medium", "low", false},
	{"codex-auto-review", true, "medium", "low", false},
	{"gpt-daybreak-blue-latest", true, "low", "low", false},
	{"gpt-daybreak-red-latest", true, "medium", "high", false},
}

func topLevelJSONKeys(t *testing.T, raw []byte) []string {
	t.Helper()
	var keys []string
	gjson.ParseBytes(raw).ForEach(func(k, _ gjson.Result) bool {
		keys = append(keys, k.Str)
		return true
	})
	return keys
}

func sortedMapKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// TestEveryManifestModelCoveredInParityMatrix ensures every model declared in
// `manifest.json` (`codex_device` and `codex_oauth` `defaultModels`) is covered
// by the continuous multi-turn + tool-call parity matrix (and `gpt-image-2` by
// image protocol tests).
func TestEveryManifestModelCoveredInParityMatrix(t *testing.T) {
	covered := make(map[string]bool, len(allCodexModelExpectations))
	for _, m := range allCodexModelExpectations {
		covered[m.model] = true
	}

	var mf struct {
		AccountTypes []struct {
			ID            string   `json:"id"`
			DefaultModels []string `json:"defaultModels"`
		} `json:"accountTypes"`
	}
	mustJSON(t, testManifest, &mf)
	if len(mf.AccountTypes) == 0 {
		t.Fatal("no accountTypes in manifest.json")
	}
	for _, at := range mf.AccountTypes {
		for _, model := range at.DefaultModels {
			if model == "gpt-image-2" {
				// Verify `gpt-image-2` under `openai.images` (generations and edits):
				// must NOT enable RLite or inject synthetic Codex coding prompts.
				p := newTestPlugin(testEndpoints("https://chatgpt.com"))
				acc := credentials{AccessToken: "at-1", ChatGPTAccountID: "acct-1", InstallationID: "11111111-1111-4111-8111-111111111111"}
				imgReq := []byte(`{"model":"gpt-6-luna","instructions":"1024x1024","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"draw a cat"}]}],"tools":[{"type":"image_generation","model":"gpt-image-2"}],"tool_choice":{"type":"image_generation"}}`)
				hd, bd, err := p.buildResponsesPayloadForClient(acc, 10, 5, ProtocolImages, map[string]string{"user-agent": "Go-http-client/2.0"}, imgReq, true)
				if err != nil {
					t.Fatalf("%s: %v", at.ID, err)
				}
				gd := gjson.ParseBytes(bd)
				if hd["x-openai-internal-codex-responses-lite"] != "" || gd.Get("tools.0.model").Str != "gpt-image-2" || gd.Get("input.#").Int() != 2 {
					t.Fatalf("%s unexpected image payload: headers=%v body=%s", at.ID, hd, bd)
				}
				continue
			}
			if !covered[model] {
				t.Errorf("accountType %q defaultModel %q is missing from allCodexModelExpectations", at.ID, model)
			}
		}
	}
}

// TestAllModelsContinuousMultiTurnAndToolCallParityAcrossCodexChatAndResponses
// verifies that for EVERY supported Codex model:
//  1. A simulated official Codex CLI continuous 3-step session (matching the
//     real `codex exec` + tool call + tool output + `codex exec resume` wire trace),
//  2. A non-Codex `openai.chat` (`/v1/chat/completions` -> Core `chatResponses` shape)
//     continuous 3-step session (with simulated assistant replies & tool calls/outputs), and
//  3. A non-Codex `openai.responses` (`/v1/responses`) continuous 3-step session
//
// produce identical outbound wire shapes, header sets, top-level JSON key ordering,
// model defaults (`RLite` vs standard Responses, `reasoning`, `text.verbosity`,
// `x-codex-turn-metadata`), same-turn `turn_id` + `x-codex-turn-state` continuity
// during tool loops, new `turn_id` on Turn 2, and 100% byte-identical prefix items.
func TestAllModelsContinuousMultiTurnAndToolCallParityAcrossCodexChatAndResponses(t *testing.T) {
	p := newTestPlugin(testEndpoints("https://chatgpt.com"))
	acc1 := credentials{AccessToken: "at-1", ChatGPTAccountID: "acct-1", InstallationID: "11111111-1111-4111-8111-111111111111"}
	acc2 := credentials{AccessToken: "at-2", ChatGPTAccountID: "acct-2", InstallationID: "22222222-2222-4222-8222-222222222222"}

	const (
		rawCodexInst   = "9250a863-6302-416a-b761-a4f7579ea262"
		rawCodexThread = "01a23545-0ab5-70a2-b3fb-4533d6d58241"
		rawCodexCtxWin = "01a23545-0aba-7e42-aa34-695a102491e5"
		rawCodexTurn1  = "01a23545-0ad7-7510-bf2c-4d8a5ed6461e"
		rawCodexTurn2  = "01a23545-160b-7323-af4b-35e62f1e306c"
		rawAtUUID      = "01a23545-0af6-7861-b025-57dcf4351eef"
		rawDev2UUID    = "01a23545-0af6-7861-b025-57f6eb031f3e"
		rawUser1UUID   = "01a23545-0aff-7d81-aa6c-1e311f55cd0e"
		rawFcoUUID     = "01a23545-0b0c-7682-be07-fdf7f79d5332"
		rawUser2UUID   = "01a23545-161a-75d2-b1cf-e04168020ca0"

		serverRsID  = "rs_0e88285508d70202016b0fb8740b0087d08891dde37cd6f55d"
		serverFcID  = "fc_019ac000-0000-7000-8000-000000000002"
		serverMsgID = "msg_019ac000-0000-7000-8000-000000000012"
	)

	for _, exp := range allCodexModelExpectations {
		t.Run(exp.model, func(t *testing.T) {
			// ------------------------------------------------------------------
			// Track A: Real Codex CLI 3-step session (`exec` -> tool output -> `resume`)
			// ------------------------------------------------------------------
			buildCodexReq := func(turnID, histInit string, extraItems []string) []byte {
				var items []string
				var topToolsField string
				var rliteHdrField string
				reasoningJSON := `{"effort":` + quoteJSON(exp.defaultEffort) + `,"summary":"auto"}`
				if exp.useRLite {
					items = append(items, `{"id":"at_`+rawAtUUID+`","type":"additional_tools","role":"developer","tools":[{"type":"namespace","name":"functions","description":"","tools":[{"type":"function","name":"run_check","description":"Run repo check","strict":false,"parameters":{"type":"object","properties":{"target":{"type":"string"}}}}]}]}`)
					reasoningJSON = `{"effort":` + quoteJSON(exp.defaultEffort) + `,"summary":"auto","context":"all_turns"}`
					rliteHdrField = `,"x-openai-internal-codex-responses-lite":"true"`
				} else {
					topToolsField = `"tools":[{"type":"function","name":"run_check","description":"Run repo check","strict":false,"parameters":{"type":"object","properties":{"target":{"type":"string"}}}}],`
				}
				items = append(items,
					`{"id":"msg_`+rawDev2UUID+`","type":"message","role":"developer","content":[{"type":"input_text","text":"Be concise and accurate."}]}`,
					`{"id":"msg_`+rawUser1UUID+`","type":"message","role":"user","content":[{"type":"input_text","text":"Check main.go status."}],"internal_chat_message_metadata_passthrough":{"turn_id":`+quoteJSON(rawCodexTurn1)+`}}`,
				)
				items = append(items, extraItems...)

				tmObj := map[string]any{
					"installation_id":                rawCodexInst,
					"session_id":                     rawCodexThread,
					"thread_id":                      rawCodexThread,
					"agent_name":                     "/root",
					"turn_id":                        turnID,
					"root_turn_id":                   turnID,
					"window_id":                      rawCodexThread + ":0",
					"window_number":                  0,
					"context_window_id":              rawCodexCtxWin,
					"request_kind":                   "turn",
					"history_initialization":         histInit,
					"thread_source":                  "user",
					"turn_trigger":                   "user",
					"sandbox":                        "none",
					"auto_review_enabled":            false,
					"node_repl_auto_review_required": exp.replAutoReview,
					"node_repl_disabled":             false,
					"turn_started_at_unix_ms":        testNow.UnixMilli(),
					"analytics_enabled":              true,
					"model":                          exp.model,
					"reasoning_effort":               exp.defaultEffort,
					"workspace_kind":                 "projectless",
				}
				tmBytes, _ := json.Marshal(tmObj)
				wantPTC := "false"
				if !exp.useRLite {
					wantPTC = "true"
				}
				return []byte(`{` +
					`"model":` + quoteJSON(exp.model) + `,` +
					`"stream":true,` +
					`"input":[` + strings.Join(items, ",") + `],` +
					topToolsField +
					`"tool_choice":"auto",` +
					`"parallel_tool_calls":` + wantPTC + `,` +
					`"reasoning":` + reasoningJSON + `,` +
					`"store":false,` +
					`"stream_options":{"reasoning_summary_delivery":"sequential_cutoff"},` +
					`"include":["reasoning.encrypted_content"],` +
					`"prompt_cache_key":` + quoteJSON(rawCodexThread) + `,` +
					`"text":{"verbosity":` + quoteJSON(exp.defaultVerbosity) + `},` +
					`"client_metadata":{` +
					`"x-codex-installation-id":` + quoteJSON(rawCodexInst) + `,` +
					`"session_id":` + quoteJSON(rawCodexThread) + `,` +
					`"thread_id":` + quoteJSON(rawCodexThread) + `,` +
					`"turn_id":` + quoteJSON(turnID) + `,` +
					`"root_turn_id":` + quoteJSON(turnID) + `,` +
					`"x-codex-window-id":` + quoteJSON(rawCodexThread+":0") + `,` +
					`"mcp_attribution":"{\"status\":\"none\"}",` +
					`"x-codex-turn-metadata":` + quoteJSON(string(tmBytes)) +
					rliteHdrField +
					`}}`)
			}

			const validFernet = "gAAAAABoIPOHuJ0yzmX7oYaXjo2r8x0ZuGSiSMqoN6ZkdjjSC7MSHNBDO5BMUI1KrIAr2E-yEsigBlwXF0rhgq6Y"
			codexReplayToolItems := []string{
				`{"id":` + quoteJSON(serverRsID) + `,"type":"reasoning","summary":[{"type":"summary_text","text":"Checking main.go."}],"encrypted_content":"` + validFernet + `","internal_chat_message_metadata_passthrough":{"turn_id":` + quoteJSON(rawCodexTurn1) + `}}`,
				`{"id":` + quoteJSON(serverFcID) + `,"type":"function_call","status":"completed","call_id":"call_chk_1","name":"run_check","arguments":"{\"target\":\"main.go\"}","internal_chat_message_metadata_passthrough":{"turn_id":` + quoteJSON(rawCodexTurn1) + `}}`,
				`{"id":"fco_` + rawFcoUUID + `","type":"function_call_output","call_id":"call_chk_1","output":"ok: 0 issues","internal_chat_message_metadata_passthrough":{"turn_id":` + quoteJSON(rawCodexTurn1) + `}}`,
			}
			codexTurn2Items := append(slices.Clone(codexReplayToolItems),
				`{"id":`+quoteJSON(serverMsgID)+`,"type":"message","status":"completed","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"main.go has 0 issues.","annotations":[]}],"internal_chat_message_metadata_passthrough":{"turn_id":`+quoteJSON(rawCodexTurn1)+`}}`,
				`{"id":"msg_`+rawUser2UUID+`","type":"message","role":"user","content":[{"type":"input_text","text":"Summarize in 5 words."}],"internal_chat_message_metadata_passthrough":{"turn_id":`+quoteJSON(rawCodexTurn2)+`}}`,
			)

			codexHdr1 := map[string]string{
				"user-agent":        "codex_exec/0.169.0 (Windows 10.0.26300; x86_64) dumb (codex_exec; 0.169.0)",
				"originator":        "codex_exec",
				"session-id":        rawCodexThread,
				"thread-id":         rawCodexThread,
				"x-codex-window-id": rawCodexThread + ":0",
			}
			if exp.useRLite {
				codexHdr1["x-openai-internal-codex-responses-lite"] = "true"
			}
			codexHdr2 := make(map[string]string, len(codexHdr1)+1)
			for k, v := range codexHdr1 {
				codexHdr2[k] = v
			}
			codexHdr2["x-codex-turn-state"] = "ts-step-1"

			p.now = func() time.Time { return testNow }
			hCodex1, bCodex1, err := p.buildResponsesPayloadForClient(acc1, 10, 5, ProtocolResponses, codexHdr1, buildCodexReq(rawCodexTurn1, "new", nil), true)
			if err != nil {
				t.Fatalf("codex step 1: %v", err)
			}
			p.now = func() time.Time { return testNow.Add(2 * time.Second) }
			hCodex2, bCodex2, err := p.buildResponsesPayloadForClient(acc1, 10, 5, ProtocolResponses, codexHdr2, buildCodexReq(rawCodexTurn1, "new", codexReplayToolItems), true)
			if err != nil {
				t.Fatalf("codex step 2: %v", err)
			}
			p.now = func() time.Time { return testNow.Add(30 * time.Second) }
			hCodex3, bCodex3, err := p.buildResponsesPayloadForClient(acc1, 10, 5, ProtocolResponses, codexHdr1, buildCodexReq(rawCodexTurn2, "cold_resume", codexTurn2Items), true)
			if err != nil {
				t.Fatalf("codex step 3: %v", err)
			}
			// Cross-account failover check (`forceSalted == true`) on step 2 to verify `fco_` + `passthrough.turn_id` salting:
			_, bCodex2Acc2, err := p.buildPayloadWithForceSalted(acc2, 20, 5, ProtocolResponses, codexHdr2, buildCodexReq(rawCodexTurn1, "new", codexReplayToolItems), true, false, true)
			if err != nil {
				t.Fatalf("codex step 2 acc2: %v", err)
			}

			verifyRealCodexInvariants(t, exp, hCodex1, bCodex1, hCodex2, bCodex2, hCodex3, bCodex3, bCodex2Acc2, rawCodexTurn1)

			// ------------------------------------------------------------------
			// Track B: `openai.chat` (`/v1/chat/completions` -> Core `chatResponses` shape)
			// Stateless continuous 3-step session (no `prompt_cache_key`, no `thread_id`)
			// ------------------------------------------------------------------
			chatTools := `[{"type":"function","name":"run_check","description":"Run repo check","strict":false,"parameters":{"type":"object","properties":{"target":{"type":"string"}}}}]`
			buildChatConverted := func(inputItems ...string) []byte {
				return []byte(`{` +
					`"store":false,` +
					`"stream":true,` +
					`"temperature":0.3,` +
					`"max_output_tokens":4096,` +
					`"instructions":"Be concise and accurate.",` +
					`"tools":` + chatTools + `,` +
					`"input":[` + strings.Join(inputItems, ",") + `],` +
					`"model":` + quoteJSON(exp.model) +
					`}`)
			}
			chatUser1 := `{"type":"message","role":"user","content":[{"type":"input_text","text":"Check main.go status."}]}`
			chatAsstToolCall := `{"type":"function_call","call_id":"call_chk_1","name":"run_check","arguments":"{\"target\":\"main.go\"}"}`
			chatToolResult := `{"type":"function_call_output","call_id":"call_chk_1","output":"ok: 0 issues"}`
			chatAsstReply := `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"main.go has 0 issues."}]}`
			chatUser2 := `{"type":"message","role":"user","content":[{"type":"input_text","text":"Summarize in 5 words."}]}`

			chatHdr1 := map[string]string{"user-agent": "Go-http-client/2.0"}
			chatHdr2 := map[string]string{"user-agent": "Go-http-client/2.0", "x-codex-turn-state": "ts-step-1"}

			p.now = func() time.Time { return testNow }
			hChat1, bChat1, err := p.buildResponsesPayloadForClient(acc1, 10, 5, ProtocolChat, chatHdr1, buildChatConverted(chatUser1), true)
			if err != nil {
				t.Fatalf("chat step 1: %v", err)
			}
			p.now = func() time.Time { return testNow.Add(2 * time.Second) }
			hChat2, bChat2, err := p.buildResponsesPayloadForClient(acc1, 10, 5, ProtocolChat, chatHdr2, buildChatConverted(chatUser1, chatAsstToolCall, chatToolResult), true)
			if err != nil {
				t.Fatalf("chat step 2: %v", err)
			}
			p.now = func() time.Time { return testNow.Add(30 * time.Second) }
			hChat3, bChat3, err := p.buildResponsesPayloadForClient(acc1, 10, 5, ProtocolChat, chatHdr1, buildChatConverted(chatUser1, chatAsstToolCall, chatToolResult, chatAsstReply, chatUser2), true)
			if err != nil {
				t.Fatalf("chat step 3: %v", err)
			}

			// ------------------------------------------------------------------
			// Track C: `openai.responses` (`/v1/responses` non-Codex API client)
			// Continuous 3-step session with `reasoning` (`encrypted_content`),
			// `function_call` + `custom_tool_call`, outputs, and assistant reply
			// ------------------------------------------------------------------
			respTools := `[{"type":"function","name":"run_check","description":"Run repo check","parameters":{"type":"object","properties":{"target":{"type":"string"}}}},{"type":"custom","name":"apply_patch","description":"Apply patch"}]`
			buildRespAPI := func(inputItems ...string) []byte {
				return []byte(`{` +
					`"input":[` + strings.Join(inputItems, ",") + `],` +
					`"tools":` + respTools + `,` +
					`"instructions":"Be concise and accurate.",` +
					`"max_output_tokens":4096,` +
					`"previous_response_id":"resp_ignored",` +
					`"model":` + quoteJSON(exp.model) +
					`}`)
			}
			respRs := `{"id":` + quoteJSON(serverRsID) + `,"type":"reasoning","summary":[{"type":"summary_text","text":"Checking."}],"encrypted_content":"` + validFernet + `"}`
			respCustomCall := `{"id":"ctc_valid_01","type":"custom_tool_call","call_id":"call_patch_1","name":"apply_patch","input":"*** Begin Patch"}`
			respCustomOut := `{"type":"custom_tool_call_output","call_id":"call_patch_1","output":"patched"}`

			apiHdr1 := map[string]string{"user-agent": "OpenAI/Python 1.99.0"}
			apiHdr2 := map[string]string{"user-agent": "OpenAI/Python 1.99.0", "x-codex-turn-state": "ts-step-1"}

			p.now = func() time.Time { return testNow }
			hResp1, bResp1, err := p.buildResponsesPayloadForClient(acc1, 10, 5, ProtocolResponses, apiHdr1, buildRespAPI(chatUser1), true)
			if err != nil {
				t.Fatalf("responses step 1: %v", err)
			}
			p.now = func() time.Time { return testNow.Add(2 * time.Second) }
			hResp2, bResp2, err := p.buildResponsesPayloadForClient(acc1, 10, 5, ProtocolResponses, apiHdr2, buildRespAPI(chatUser1, respRs, chatAsstToolCall, chatToolResult, respCustomCall, respCustomOut), true)
			if err != nil {
				t.Fatalf("responses step 2: %v", err)
			}
			p.now = func() time.Time { return testNow.Add(30 * time.Second) }
			hResp3, bResp3, err := p.buildResponsesPayloadForClient(acc1, 10, 5, ProtocolResponses, apiHdr1, buildRespAPI(chatUser1, respRs, chatAsstToolCall, chatToolResult, respCustomCall, respCustomOut, chatAsstReply, chatUser2), true)
			if err != nil {
				t.Fatalf("responses step 3: %v", err)
			}

			// ------------------------------------------------------------------
			// Cross-Compare Both `openai.chat` & `openai.responses` Against Real Codex CLI!
			// ------------------------------------------------------------------
			verifyAPIvsCodexParity(t, "openai.chat", exp, hCodex1, bCodex1, hCodex2, hCodex3, hChat1, bChat1, hChat2, bChat2, hChat3, bChat3)
			verifyAPIvsCodexParity(t, "openai.responses", exp, hCodex1, bCodex1, hCodex2, hCodex3, hResp1, bResp1, hResp2, bResp2, hResp3, bResp3)

			// Verify custom_tool_call_output on `openai.responses` step 2 & step 3 got deterministic `ctco_<uuidv7>`!
			gResp2 := gjson.ParseBytes(bResp2)
			gResp3 := gjson.ParseBytes(bResp3)
			var ctco2, ctco3 string
			gResp2.Get("input").ForEach(func(_, it gjson.Result) bool {
				if it.Get("type").Str == "custom_tool_call_output" {
					ctco2 = it.Get("id").Str
				}
				return true
			})
			gResp3.Get("input").ForEach(func(_, it gjson.Result) bool {
				if it.Get("type").Str == "custom_tool_call_output" {
					ctco3 = it.Get("id").Str
				}
				return true
			})
			if !strings.HasPrefix(ctco2, "ctco_") || ctco2 != ctco3 {
				t.Fatalf("%s: custom_tool_call_output ID = %q / %q, want stable ctco_<uuidv7>", exp.model, ctco2, ctco3)
			}
		})
	}
}

func quoteJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func verifyRealCodexInvariants(
	t *testing.T,
	exp modelParityExpectation,
	h1 map[string]string, b1 []byte,
	h2 map[string]string, b2 []byte,
	h3 map[string]string, b3 []byte,
	b2Acc2 []byte,
	rawTurn1 string,
) {
	t.Helper()
	g1, g2, g3 := gjson.ParseBytes(b1), gjson.ParseBytes(b2), gjson.ParseBytes(b3)
	g2Acc2 := gjson.ParseBytes(b2Acc2)

	// 1. No synthetic prompt or environment_context items are injected:
	//    Step 1 has 3 items (RLite) or 2 items (standard Responses).
	wantStep1Items := 2
	if exp.useRLite {
		wantStep1Items = 3
	}
	if got := int(g1.Get("input.#").Int()); got != wantStep1Items {
		t.Fatalf("%s codex step 1 item count = %d, want %d: %s", exp.model, got, wantStep1Items, b1)
	}

	// 2. Thread/session/PCK constant across all 3 steps; Turn 1 == Step 2 turn_id != Step 3 turn_id;
	//    `x-codex-turn-state` present ONLY on Step 2!
	if h1["thread-id"] != h2["thread-id"] || h1["thread-id"] != h3["thread-id"] ||
		h1["session-id"] != h1["thread-id"] || g1.Get("prompt_cache_key").Str != h1["thread-id"] {
		t.Fatalf("%s codex thread/session continuity broken: h1=%v h2=%v h3=%v", exp.model, h1, h2, h3)
	}
	t1ID := g1.Get("client_metadata.turn_id").Str
	t2ID := g2.Get("client_metadata.turn_id").Str
	t3ID := g3.Get("client_metadata.turn_id").Str
	if t1ID != t2ID || t3ID == t1ID {
		t.Fatalf("%s codex turn_id progression broken: step1=%q step2=%q step3=%q", exp.model, t1ID, t2ID, t3ID)
	}
	if h1["x-codex-turn-state"] != "" || h2["x-codex-turn-state"] != "ts-step-1" || h3["x-codex-turn-state"] != "" {
		t.Fatalf("%s codex turn-state headers = [%q, %q, %q]", exp.model, h1["x-codex-turn-state"], h2["x-codex-turn-state"], h3["x-codex-turn-state"])
	}

	// 3. Valid canonical UUIDv7 `turn_id` and `fco_<uuidv7>` are preserved on the same account
	//    (`t1ID == rawTurn1`), historical `passthrough.turn_id` stays `t1ID` even on Step 3 (`t3ID`),
	//    and cross-account failover (`b2Acc2`) salts both `fco_` and `passthrough.turn_id` so `rawTurn1` never leaks!
	if t1ID != rawTurn1 {
		t.Fatalf("%s same-account canonical UUIDv7 turn_id = %q, want preserved %q", exp.model, t1ID, rawTurn1)
	}
	if strings.Contains(string(b2Acc2), rawTurn1) {
		t.Fatalf("%s failover acc2 leaked unsalted raw turn_id %q in body", exp.model, rawTurn1)
	}
	fcoIdx := wantStep1Items + 2
	fcoPath := "input." + itoa(fcoIdx)
	gotFco1 := g2.Get(fcoPath + ".id").Str
	gotFcoAcc2 := g2Acc2.Get(fcoPath + ".id").Str
	gotPtTurn := g2.Get(fcoPath + ".internal_chat_message_metadata_passthrough.turn_id").Str
	gotPtTurnStep3 := g3.Get(fcoPath + ".internal_chat_message_metadata_passthrough.turn_id").Str
	if !strings.HasPrefix(gotFco1, "fco_") || gotFco1 == gotFcoAcc2 || gotFco1 != g3.Get(fcoPath+".id").Str {
		t.Fatalf("%s fco_ salting/stability failed: acc1_step2=%q acc2_step2=%q acc1_step3=%q", exp.model, gotFco1, gotFcoAcc2, g3.Get(fcoPath+".id").Str)
	}
	if gotPtTurn != t1ID || gotPtTurnStep3 != t1ID {
		t.Fatalf("%s passthrough.turn_id = step2:%q step3:%q, want historical turn_id %q", exp.model, gotPtTurn, gotPtTurnStep3, t1ID)
	}

	// 4. `history_initialization` preserved (`"new"` -> `"cold_resume"`).
	if got := gjson.Get(h1["x-codex-turn-metadata"], "history_initialization").Str; got != "new" {
		t.Fatalf("%s step 1 history_initialization = %q, want new", exp.model, got)
	}
	if got := gjson.Get(h3["x-codex-turn-metadata"], "history_initialization").Str; got != "cold_resume" {
		t.Fatalf("%s step 3 history_initialization = %q, want cold_resume", exp.model, got)
	}
}

func verifyAPIvsCodexParity(
	t *testing.T,
	protoLabel string,
	exp modelParityExpectation,
	hCodex1 map[string]string, bCodex1 []byte,
	hCodex2, hCodex3 map[string]string,
	hAPI1 map[string]string, bAPI1 []byte,
	hAPI2 map[string]string, bAPI2 []byte,
	hAPI3 map[string]string, bAPI3 []byte,
) {
	t.Helper()

	// 1. Exact same outbound HTTP header key sets across all 3 steps!
	if !slices.Equal(sortedMapKeys(hCodex1), sortedMapKeys(hAPI1)) {
		t.Fatalf("%s [%s] step 1 header keys = %v, want %v", exp.model, protoLabel, sortedMapKeys(hAPI1), sortedMapKeys(hCodex1))
	}
	if !slices.Equal(sortedMapKeys(hCodex2), sortedMapKeys(hAPI2)) {
		t.Fatalf("%s [%s] step 2 header keys = %v, want %v", exp.model, protoLabel, sortedMapKeys(hAPI2), sortedMapKeys(hCodex2))
	}
	if !slices.Equal(sortedMapKeys(hCodex3), sortedMapKeys(hAPI3)) {
		t.Fatalf("%s [%s] step 3 header keys = %v, want %v", exp.model, protoLabel, sortedMapKeys(hAPI3), sortedMapKeys(hCodex3))
	}

	// 2. Exact same top-level JSON key list & order as real Codex CLI!
	codexKeys := topLevelJSONKeys(t, bCodex1)
	for stepIdx, rawBody := range [][]byte{bAPI1, bAPI2, bAPI3} {
		apiKeys := topLevelJSONKeys(t, rawBody)
		if !slices.Equal(codexKeys, apiKeys) {
			t.Fatalf("%s [%s] step %d top-level JSON keys = %v, want exact Codex CLI order %v",
				exp.model, protoLabel, stepIdx+1, apiKeys, codexKeys)
		}
	}

	gCodex1 := gjson.ParseBytes(bCodex1)
	g1, g2, g3 := gjson.ParseBytes(bAPI1), gjson.ParseBytes(bAPI2), gjson.ParseBytes(bAPI3)

	// 3. Exact same `reasoning`, `text.verbosity`, `tool_choice`, `parallel_tool_calls`, `store`, `stream`, `include`, and RLite state!
	wantRLiteHdr := ""
	if exp.useRLite {
		wantRLiteHdr = "true"
	}
	if hAPI1["x-openai-internal-codex-responses-lite"] != wantRLiteHdr {
		t.Fatalf("%s [%s] rlite header = %q, want %q", exp.model, protoLabel, hAPI1["x-openai-internal-codex-responses-lite"], wantRLiteHdr)
	}
	if g1.Get("reasoning").Raw != gCodex1.Get("reasoning").Raw {
		t.Fatalf("%s [%s] reasoning = %s, want %s", exp.model, protoLabel, g1.Get("reasoning").Raw, gCodex1.Get("reasoning").Raw)
	}
	if g1.Get("text").Raw != gCodex1.Get("text").Raw {
		t.Fatalf("%s [%s] text = %s, want %s", exp.model, protoLabel, g1.Get("text").Raw, gCodex1.Get("text").Raw)
	}
	wantParallel := "false"
	if !exp.useRLite {
		wantParallel = "true"
	}
	if g1.Get("tool_choice").Raw != `"auto"` || g1.Get("parallel_tool_calls").Raw != wantParallel ||
		g1.Get("store").Raw != "false" || g1.Get("stream").Raw != "true" ||
		g1.Get("stream_options.reasoning_summary_delivery").Str != "sequential_cutoff" ||
		g1.Get("include").Raw != `["reasoning.encrypted_content"]` {
		t.Fatalf("%s [%s] core wire flags mismatch: %s", exp.model, protoLabel, bAPI1)
	}

	// 4. `x-codex-turn-metadata` full 21-key parity (Codex Desktop root turn) (`request_kind`, `agent_name`, `sandbox_mode`,
	//    `history_initialization`, `thread_source`, `analytics_enabled`, `model`, `reasoning_effort`,
	//    `node_repl_auto_review_required`, `root_turn_id == turn_id`; `turn_trigger` and `workspace_kind` omitted).
	tmCodex1 := gjson.Parse(hCodex1["x-codex-turn-metadata"])
	tm1 := gjson.Parse(hAPI1["x-codex-turn-metadata"])
	tm2 := gjson.Parse(hAPI2["x-codex-turn-metadata"])
	tm3 := gjson.Parse(hAPI3["x-codex-turn-metadata"])
	codexTMKeys := topLevelJSONKeys(t, []byte(tmCodex1.Raw))
	apiTMKeys := topLevelJSONKeys(t, []byte(tm1.Raw))
	slices.Sort(codexTMKeys)
	slices.Sort(apiTMKeys)
	if !slices.Equal(codexTMKeys, apiTMKeys) {
		t.Fatalf("%s [%s] turn_metadata key set = %v, want exact Codex Desktop 21-key set %v",
			exp.model, protoLabel, apiTMKeys, codexTMKeys)
	}
	if tm1.Get("request_kind").Str != "turn" ||
		tm1.Get("agent_name").Str != "/root" ||
		tm1.Get("sandbox").Str != "seatbelt" ||
		tm1.Get("sandbox_mode").Str != "workspace-write" ||
		tm1.Get("history_initialization").Str != "new" ||
		tm1.Get("thread_source").Str != "user" ||
		tm1.Get("turn_trigger").Exists() ||
		tm1.Get("workspace_kind").Exists() ||
		!tm1.Get("analytics_enabled").Bool() ||
		tm1.Get("model").Str != exp.model ||
		tm1.Get("reasoning_effort").Str != exp.defaultEffort ||
		tm1.Get("node_repl_auto_review_required").Bool() != exp.replAutoReview ||
		tm1.Get("root_turn_id").Str != tm1.Get("turn_id").Str ||
		g1.Get("client_metadata.root_turn_id").Str != g1.Get("client_metadata.turn_id").Str {
		t.Fatalf("%s [%s] turn_metadata mismatch: %s", exp.model, protoLabel, tm1.Raw)
	}

	// 5. Stateless session & turn continuity parity with real Codex CLI:
	//    - `thread-id == session-id == prompt_cache_key` stays identical across Steps 1, 2, 3!
	//    - `turn_id` on Step 2 (tool continuation) == Step 1 `turn_id`, and advances with a strictly greater UUIDv7 timestamp on Step 3 (Turn 2)!
	if hAPI1["thread-id"] != hAPI2["thread-id"] || hAPI1["thread-id"] != hAPI3["thread-id"] ||
		hAPI1["session-id"] != hAPI1["thread-id"] ||
		g1.Get("prompt_cache_key").Str != hAPI1["thread-id"] ||
		g2.Get("prompt_cache_key").Str != hAPI1["thread-id"] ||
		g3.Get("prompt_cache_key").Str != hAPI1["thread-id"] ||
		tm1.Get("context_window_id").Str != tm2.Get("context_window_id").Str ||
		tm1.Get("context_window_id").Str != tm3.Get("context_window_id").Str {
		t.Fatalf("%s [%s] stateless thread/session/PCK/context_window_id drifted across 3 steps:\nh1=%v\nh2=%v\nh3=%v",
			exp.model, protoLabel, hAPI1, hAPI2, hAPI3)
	}
	turn1 := tm1.Get("turn_id").Str
	turn2 := tm2.Get("turn_id").Str
	turn3 := tm3.Get("turn_id").Str
	if turn1 != turn2 {
		t.Fatalf("%s [%s] tool continuation changed turn_id within Turn 1: step1=%q step2=%q", exp.model, protoLabel, turn1, turn2)
	}
	if turn3 == turn1 {
		t.Fatalf("%s [%s] Turn 2 did not advance turn_id: %q", exp.model, protoLabel, turn3)
	}
	t1Bytes, v1, ok1 := parseUUIDBytes(turn1)
	t3Bytes, v3, ok3 := parseUUIDBytes(turn3)
	if !ok1 || !ok3 || v1 != 7 || v3 != 7 || extractUUIDv7TimestampMs(t3Bytes) <= extractUUIDv7TimestampMs(t1Bytes) {
		t.Fatalf("%s [%s] Turn 2 UUIDv7 timestamp (%q) not > Turn 1 (%q)", exp.model, protoLabel, turn3, turn1)
	}

	// 6. `input` item layout & 100% byte-for-byte prefix cache stability across Steps 1 -> 2 -> 3!
	step1Count := int(g1.Get("input.#").Int())
	wantStep1Count := 2 // [instructions->developer, user1]
	if exp.useRLite {
		wantStep1Count = 3 // [additional_tools, instructions->developer, user1]
	}
	if step1Count != wantStep1Count {
		t.Fatalf("%s [%s] step 1 input count = %d, want %d: %s", exp.model, protoLabel, step1Count, wantStep1Count, bAPI1)
	}
	for i := range step1Count {
		path := "input." + itoa(i)
		if g1.Get(path).Raw != g2.Get(path).Raw || g1.Get(path).Raw != g3.Get(path).Raw {
			t.Fatalf("%s [%s] prefix %s drifted across steps:\nstep1=%s\nstep2=%s\nstep3=%s",
				exp.model, protoLabel, path, g1.Get(path).Raw, g2.Get(path).Raw, g3.Get(path).Raw)
		}
		// Compare item type & role directly against real Codex CLI's `input[i]`!
		if g1.Get(path+".type").Str != gCodex1.Get(path+".type").Str ||
			g1.Get(path+".role").Str != gCodex1.Get(path+".role").Str {
			t.Fatalf("%s [%s] %s type/role = (%q,%q), want Codex CLI (%q,%q)",
				exp.model, protoLabel, path,
				g1.Get(path+".type").Str, g1.Get(path+".role").Str,
				gCodex1.Get(path+".type").Str, gCodex1.Get(path+".role").Str)
		}
	}

	// Step 2's entire input prefix (including generated `fco_<uuidv7>` on `function_call_output`!)
	// must ALSO stay 100% byte-for-byte identical when replayed inside Step 3 (Turn 2)!
	step2Count := int(g2.Get("input.#").Int())
	var sawFco bool
	for i := range step2Count {
		path := "input." + itoa(i)
		if g2.Get(path).Raw != g3.Get(path).Raw {
			t.Fatalf("%s [%s] step 2 -> step 3 replay item %s drifted:\nstep2=%s\nstep3=%s",
				exp.model, protoLabel, path, g2.Get(path).Raw, g3.Get(path).Raw)
		}
		if g2.Get(path+".type").Str == "function_call_output" {
			sawFco = true
			if id := g2.Get(path + ".id").Str; !strings.HasPrefix(id, "fco_") {
				t.Fatalf("%s [%s] function_call_output missing fco_<uuidv7> id: %s", exp.model, protoLabel, g2.Get(path).Raw)
			}
		}
	}
	if !sawFco {
		t.Fatalf("%s [%s] step 2 missing function_call_output: %s", exp.model, protoLabel, bAPI2)
	}
}

func itoa(n int) string {
	if n < 10 {
		return string(rune('0' + n))
	}
	return string(rune('0'+n/10)) + string(rune('0'+n%10))
}
