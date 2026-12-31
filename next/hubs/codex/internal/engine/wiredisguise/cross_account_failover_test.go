package wiredisguise

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
)

func shapeTestWithOptions(
	t *testing.T,
	accountID, apiKeyID int64,
	installID string,
	agent persona.Agent,
	auth HeaderAuthInput,
	inboundHeaders map[string]string,
	rawBody []byte,
	nowMs int64,
	ws, forceSalted, telemetryOn bool,
) (InboundEnvelope, TurnIdentity, ShapedRequest) {
	t.Helper()
	env, err := InspectInbound(rawBody, inboundHeaders, InspectOptions{
		ApiKeyID:      apiKeyID,
		WebSocket:     ws,
		EmulateClient: true,
		NowMs:         nowMs,
	})
	if err != nil {
		t.Fatalf("InspectInbound: %v", err)
	}
	sb, expSB := SandboxForUserAgent(agent.UserAgent)
	ids := DeriveIdentityWithOptions(accountID, apiKeyID, installID, sb, telemetryOn, env, nowMs, forceSalted, nil)
	ids.Originator = agent.Originator
	ids.ExplicitSandbox = expSB
	shaped, err := ShapeRequest(rawBody, env, ids, agent, ShapeOptions{
		InboundHeaders: inboundHeaders,
		Auth:           auth,
		NowMs:          nowMs,
	})
	if err != nil {
		t.Fatalf("ShapeRequest: %v", err)
	}
	return env, ids, shaped
}

func makeUUIDv7At(tsMs int64, tail uint64) string {
	var b [16]byte
	codexprim.PutUUIDv7UnixMs(&b, tsMs)
	b[6] = 0x70 | byte((tail>>56)&0x0f)
	b[7] = byte((tail >> 48) & 0xff)
	b[8] = 0x80 | byte((tail>>40)&0x3f)
	b[9] = byte((tail >> 32) & 0xff)
	b[10] = byte((tail >> 24) & 0xff)
	b[11] = byte((tail >> 16) & 0xff)
	b[12] = byte((tail >> 8) & 0xff)
	b[13] = byte(tail & 0xff)
	return codexprim.FormatUUID(b)
}

func TestCrossAccountFailoverZeroAccountAResidualLeak(t *testing.T) {
	nowMs := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC).UnixMilli()
	agent := persona.ResolveAgent("", "", false, "", "")
	authA := HeaderAuthInput{AccessToken: "at-a", ChatGPTAccountID: "acct-a"}
	authB := HeaderAuthInput{AccessToken: "at-b", ChatGPTAccountID: "acct-b"}

	thrA := makeUUIDv7At(nowMs-60_000, 0x101)
	parentThrA := makeUUIDv7At(nowMs-120_000, 0x102)
	forkThrA := makeUUIDv7At(nowMs-180_000, 0x103)
	turn1A := makeUUIDv7At(nowMs-30_000, 0x104)
	turn2A := makeUUIDv7At(nowMs-5_000, 0x105)
	msgInA := "msg_input_" + makeUUIDv7At(nowMs-29_000, 0x106)
	fcoA := "fco_" + makeUUIDv7At(nowMs-28_000, 0x107)
	ctcoA := "ctco_" + makeUUIDv7At(nowMs-27_000, 0x108)
	fernet := "gAAAAABm1234567890123456789012345678901234567890123456789012345678901234"

	replayReq := []byte(fmt.Sprintf(`{
		"model": "gpt-6.3-astra",
		"instructions": "Keep exact user prompt and tools untouched.",
		"request_country": "US",
		"prompt_cache_key": %q,
		"input": [
			{
				"id": %q,
				"type": "message",
				"role": "user",
				"content": [{"type": "input_text", "text": "<environment_context>\n<cwd>/workspace/app</cwd>\n</environment_context>"}],
				"internal_chat_message_metadata_passthrough": {
					"turn_id": %q,
					"create_time": 1782907170.0,
					"cell_id": "call_AcctAPaired001",
					"content_item_kinds": ["environments.environment_context"],
					"executed_tool_calls": [
						{"id": "fc_acctA_exec1", "call_id": "call_AcctAPaired001", "name": "Bash", "arguments": "{\"cmd\":\"pwd\"}"}
					],
					"tool_calls_complete": true
				}
			},
			{"id": "rs_0a11223344556677016b29c38d9b30dc9376f5406d1f4caff4", "type": "reasoning", "encrypted_content": %q, "summary": []},
			{"id": "msg_acctA_asst01", "type": "message", "role": "assistant", "content": [{"type": "output_text", "text": "Running checks."}]},
			{"id": "amsg_acctA_01", "type": "agent_message", "role": "assistant", "content": [{"type": "output_text", "text": "Agent note."}]},
			{"id": "fc_acctA_01", "type": "function_call", "call_id": "call_AcctAPaired001", "name": "Bash", "arguments": "{}"},
			{"id": %q, "type": "function_call_output", "call_id": "call_AcctAPaired001", "output": "ok"},
			{"id": "ctc_acctA_01", "type": "custom_tool_call", "call_id": "call_AcctACustom002", "name": "apply_patch", "input": "***"},
			{"id": %q, "type": "custom_tool_call_output", "call_id": "call_AcctACustom002", "output": "applied"},
			{"id": "lsh_acctA_01", "type": "local_shell_call", "call_id": "call_AcctAUnpaired003", "status": "completed", "action": {"type": "exec"}},
			{"id": "mtc_acctA_01", "type": "mcp_tool_call", "call_id": "call_AcctAMCP004", "name": "list", "arguments": "{}"},
			{"id": "tsc_acctA_01", "type": "tool_search_call", "call_id": "call_AcctATS005", "arguments": "{}"},
			{"id": "ws_acctA_01", "type": "web_search_call", "status": "completed"},
			{"id": "ig_acctA_01", "type": "image_generation_call", "status": "completed"},
			{"id": "cmp_acctA_01", "type": "compaction", "encrypted_content": %q},
			{"id": "cmp_acctA_02", "type": "compaction_summary", "encrypted_content": %q},
			{"id": "cmp_acctA_03", "type": "context_compaction", "encrypted_content": %q},
			{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "Continue on Account B"}]}
		],
		"client_metadata": {
			"session_id": %q,
			"thread_id": %q,
			"turn_id": %q,
			"x-codex-turn-metadata": %q
		}
	}`,
		thrA, msgInA, turn1A, fernet, fcoA, ctcoA, fernet, fernet, fernet,
		thrA, thrA, turn2A,
		fmt.Sprintf(`{"thread_id":%q,"turn_id":%q,"forked_from_thread_id":%q,"request_kind":"turn"}`, thrA, turn2A, forkThrA),
	))

	// 1. Same-account (!forceSalted) preserves valid server replay IDs and genuine OpenAI call_ IDs.
	envSame, _, shapedSame := shapeTestWithOptions(
		t, 101, 9, "11111111-1111-4111-8111-111111111111", agent, authA, nil, replayReq, nowMs, false, false, true,
	)
	if envSame.RawClientThreadUUID != thrA || envSame.RawClientForkedUUID != forkThrA || envSame.ClientOwnerKey != ScopeOwnerKey(thrA, 0, 9) {
		t.Fatalf("InspectInbound UUIDv7 lineage mismatch: thr=%q fork=%q owner=%q",
			envSame.RawClientThreadUUID, envSame.RawClientForkedUUID, envSame.ClientOwnerKey)
	}
	gSame := gjson.ParseBytes(shapedSame.Body)
	if gSame.Get("input.2.id").Str != "rs_0a11223344556677016b29c38d9b30dc9376f5406d1f4caff4" ||
		gSame.Get("input.3.id").Str != "msg_acctA_asst01" ||
		gSame.Get("input.5.id").Str != "fc_acctA_01" ||
		gSame.Get("input.5.call_id").Str != "call_AcctAPaired001" ||
		gSame.Get("input.1.internal_chat_message_metadata_passthrough.cell_id").Str != "call_AcctAPaired001" {
		t.Fatalf("same-account (!forceSalted) altered valid replay IDs or call_id: %s", gSame.Get("input").Raw)
	}

	// 2. Cross-account switch (forceSalted == true) strips ALL server-issued replay IDs and salts ALL call_id / cell_id / executed_tool_calls.
	_, idsFailover, shapedB := shapeTestWithOptions(
		t, 202, 9, "22222222-2222-4222-8222-222222222222", agent, authB, nil, replayReq, nowMs, false, true, true,
	)
	bodyBStr := string(shapedB.Body)
	accountATokens := []string{
		thrA, forkThrA, turn1A, turn2A, msgInA, fcoA, ctcoA, fernet,
		"rs_0a11223344556677016b29c38d9b30dc9376f5406d1f4caff4", "msg_acctA_asst01", "amsg_acctA_01", "fc_acctA_01", "fc_acctA_exec1",
		"ctc_acctA_01", "lsh_acctA_01", "mtc_acctA_01", "tsc_acctA_01",
		"ws_acctA_01", "ig_acctA_01", "cmp_acctA_01", "cmp_acctA_02", "cmp_acctA_03",
		"call_AcctAPaired001", "call_AcctACustom002", "call_AcctAUnpaired003", "call_AcctAMCP004", "call_AcctATS005",
	}
	for _, tok := range accountATokens {
		if strings.Contains(bodyBStr, tok) {
			t.Fatalf("Account B shaped body leaked Account A token %q:\n%s", tok, bodyBStr)
		}
		for hk, hv := range shapedB.Headers {
			if strings.Contains(hv, tok) {
				t.Fatalf("Account B header %s=%q leaked Account A token %q", hk, hv, tok)
			}
		}
	}

	gB := gjson.ParseBytes(shapedB.Body)
	// Functional content untouched, top-level request_country unconditionally stripped,
	// and Account A's empty cross-account reasoning item filtered out completely!
	if gB.Get("request_country").Exists() ||
		!strings.Contains(gB.Get("input.1.content.0.text").Str, "/workspace/app") ||
		gB.Get("input.0.content.0.text").Str != "Keep exact user prompt and tools untouched." {
		t.Fatalf("functional user content altered or request_country not stripped: %s", shapedB.Body)
	}
	for _, item := range gB.Get("input").Array() {
		switch item.Get("type").Str {
		case "reasoning", "compaction", "compaction_summary", "context_compaction":
			t.Fatalf("cross-account encrypted item without plaintext must be dropped on Account B: %s", item.Raw)
		}
	}
	// Every remaining server replay item (indices 2..4, 6, 8..12; index 0 is promoted instructions, 1 is user, 5 is fco, 7 is ctco, 13 is user) has NO "id".
	for _, srvIdx := range []int{2, 3, 4, 6, 8, 9, 10, 11, 12} {
		it := gB.Get("input." + strconv.Itoa(srvIdx))
		if it.Get("id").Exists() {
			t.Fatalf("Account B replay item input[%d] (%s) still carries server id: %s", srvIdx, it.Get("type").Str, it.Raw)
		}
	}
	// Paired and unpaired call_ids + passthrough.cell_id + executed_tool_calls are consistently salted to Account B.
	wantSaltedCall1 := saltedHistoricalCallID("call_AcctAPaired001", idsFailover)
	wantSaltedExecID := saltedHistoricalCallID("fc_acctA_exec1", idsFailover)
	if gB.Get("input.4.call_id").Str != wantSaltedCall1 ||
		gB.Get("input.5.call_id").Str != wantSaltedCall1 ||
		gB.Get("input.1.internal_chat_message_metadata_passthrough.cell_id").Str != wantSaltedCall1 ||
		gB.Get("input.1.internal_chat_message_metadata_passthrough.executed_tool_calls.0.call_id").Str != wantSaltedCall1 ||
		gB.Get("input.1.internal_chat_message_metadata_passthrough.executed_tool_calls.0.id").Str != wantSaltedExecID ||
		gB.Get("input.1.internal_chat_message_metadata_passthrough.executed_tool_calls.0.name").Str != "Bash" {
		t.Fatalf("Account B salted call_id / cell_id / executed_tool_calls mismatch: %s", gB.Get("input.1").Raw)
	}
	if gotUnpaired := gB.Get("input.8.call_id").Str; gotUnpaired != saltedHistoricalCallID("call_AcctAUnpaired003", idsFailover) {
		t.Fatalf("unpaired call_id was not salted on forceSalted: got %q", gotUnpaired)
	}

	// 3. Guardian client_metadata.parent_response_id: kept ONLY when GuardianParentResponseOK && IsSupportedResponseID && !forceSalted.
	validParentResp := "resp_0123456789abcdef0123456789abcdef"
	guardianReq := []byte(fmt.Sprintf(`{
		"model": "gpt-6-sol",
		"input": "guardian review",
		"client_metadata": {
			"x-openai-subagent": "guardian",
			"x-codex-parent-thread-id": %q,
			"parent_response_id": %q,
			"x-codex-turn-metadata": "{}"
		}
	}`, parentThrA, validParentResp))
	envGuard, idsGuardUnverified, shapedGuardUnverified := shapeTestWithOptions(
		t, 101, 9, "11111111-1111-4111-8111-111111111111", agent, authA, nil, guardianReq, nowMs, false, false, true,
	)
	if envGuard.RawClientParentUUID != parentThrA || envGuard.RawGuardianParentRespID != validParentResp {
		t.Fatalf("Guardian envelope mismatch: parentThr=%q parentResp=%q", envGuard.RawClientParentUUID, envGuard.RawGuardianParentRespID)
	}
	if gjson.GetBytes(shapedGuardUnverified.Body, "client_metadata.parent_response_id").Exists() {
		t.Fatalf("unverified guardian parent_response_id must be omitted: %s", shapedGuardUnverified.Body)
	}
	idsGuardVerified := ApplyResolvedLineage(idsGuardUnverified, LineageOverride{GuardianParentResponseOK: true})
	shapedGuardA, err := ShapeRequest(guardianReq, envGuard, idsGuardVerified, agent, ShapeOptions{Auth: authA, NowMs: nowMs})
	if err != nil {
		t.Fatal(err)
	}
	if gjson.GetBytes(shapedGuardA.Body, "client_metadata.parent_response_id").Str != validParentResp {
		t.Fatalf("verified same-account guardian must preserve parent_response_id: %s", shapedGuardA.Body)
	}
	_, _, shapedGuardB := shapeTestWithOptions(
		t, 202, 9, "22222222-2222-4222-8222-222222222222", agent, authB, nil, guardianReq, nowMs, false, true, true,
	)
	gGuardB := gjson.ParseBytes(shapedGuardB.Body)
	if gGuardB.Get("client_metadata.parent_response_id").Exists() ||
		gGuardB.Get("client_metadata.guardian_credits_requested").Exists() ||
		strings.Contains(string(shapedGuardB.Body), validParentResp) {
		t.Fatalf("failover guardian leaked parent_response_id or set guardian_credits_requested: %s", shapedGuardB.Body)
	}

	// 4. ClientOwnerKey for non-UUIDv7 sessions vs pure stateless requests.
	envCustomPCK, err := InspectInbound([]byte(`{"model":"gpt-6-sol","prompt_cache_key":"custom-sticky-key","input":"hi"}`), nil, InspectOptions{NowMs: nowMs})
	if err != nil {
		t.Fatal(err)
	}
	wantOwner := "ck_" + codexprim.ShortSHA256Hex("custom-sticky-key", 16)
	if envCustomPCK.ClientOwnerKey != wantOwner {
		t.Fatalf("ClientOwnerKey(custom PCK) = %q, want %q", envCustomPCK.ClientOwnerKey, wantOwner)
	}
	envStateless, err := InspectInbound([]byte(`{"model":"gpt-6-sol","input":"stateless prompt"}`), nil, InspectOptions{NowMs: nowMs})
	if err != nil {
		t.Fatal(err)
	}
	if envStateless.ClientOwnerKey != "" {
		t.Fatalf("stateless request without explicit session identifier must have empty ClientOwnerKey, got %q", envStateless.ClientOwnerKey)
	}
}

func TestClaudeCodeSessionAndSubagentWithGatewayInjectedPromptCacheKey(t *testing.T) {
	nowMs := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC).UnixMilli()
	agent := persona.ResolveAgent("", "", false, "", "")
	auth := HeaderAuthInput{AccessToken: "at", ChatGPTAccountID: "acct"}
	sessUUID := "550e8400-e29b-41d4-a716-446655440000"
	stickyUserID := "user_0123456789abcdef_account_11111111-2222-3333-4444-555555555555_session_" + sessUUID
	injectedUUIDv7PCK := makeUUIDv7At(nowMs-10_000, 0x999)

	for _, tc := range []struct {
		name string
		hdrs map[string]string
		pck  string
	}{
		{
			name: "header_plus_sticky_uuid_pck",
			hdrs: map[string]string{"x-claude-code-session-id": sessUUID},
			pck:  sessUUID,
		},
		{
			name: "header_plus_uuidv7_pck",
			hdrs: map[string]string{"x-claude-code-session-id": sessUUID},
			pck:  injectedUUIDv7PCK,
		},
		{
			name: "converted_prompt_cache_key_carrying_claude_user_id",
			hdrs: nil,
			pck:  stickyUserID,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ccMain := []byte(fmt.Sprintf(`{"model":"gpt-6-sol","prompt_cache_key":%q,"tools":[{"type":"function","name":"Bash"},{"type":"function","name":"Task"}],"input":[{"role":"user","content":"coordinate"}]}`, tc.pck))
			ccMainTurn2 := []byte(fmt.Sprintf(`{"model":"gpt-6-sol","prompt_cache_key":%q,"tools":[{"type":"function","name":"Bash"},{"type":"function","name":"Task"}],"input":[{"role":"user","content":"coordinate"},{"role":"assistant","content":"ok"},{"role":"user","content":"follow up"}]}`, tc.pck))
			ccSubA := []byte(fmt.Sprintf(`{"model":"gpt-6-sol","prompt_cache_key":%q,"instructions":"Custom worker prompt A without magic phrase.","tools":[{"type":"function","name":"Bash"},{"type":"function","name":"Grep"}],"input":[{"role":"user","content":"subagent A"}]}`, tc.pck))
			ccSubB := []byte(fmt.Sprintf(`{"model":"gpt-6-sol","prompt_cache_key":%q,"instructions":"Custom worker prompt B without magic phrase.","tools":[{"type":"function","name":"Bash"},{"type":"function","name":"Read"}],"input":[{"role":"user","content":"subagent B"}]}`, tc.pck))
			ccAux := []byte(fmt.Sprintf(`{"model":"gpt-6-luna","prompt_cache_key":%q,"input":[{"role":"user","content":"coordinate"}]}`, tc.pck))
			auxHdrs := map[string]string{"x-claude-code-request-class": "title"}
			for k, v := range tc.hdrs {
				auxHdrs[k] = v
			}

			envMain, _, shMain := shapeTestWithOptions(t, 42, 7, "11111111-1111-4111-8111-111111111111", agent, auth, tc.hdrs, ccMain, nowMs, false, false, true)
			envMain2, _, shMain2 := shapeTestWithOptions(t, 42, 7, "11111111-1111-4111-8111-111111111111", agent, auth, tc.hdrs, ccMainTurn2, nowMs+1000, false, false, true)
			envSubA, _, shSubA := shapeTestWithOptions(t, 42, 7, "11111111-1111-4111-8111-111111111111", agent, auth, tc.hdrs, ccSubA, nowMs, false, false, true)
			envSubB, _, shSubB := shapeTestWithOptions(t, 42, 7, "11111111-1111-4111-8111-111111111111", agent, auth, tc.hdrs, ccSubB, nowMs, false, false, true)
			envAux, _, _ := shapeTestWithOptions(t, 42, 7, "11111111-1111-4111-8111-111111111111", agent, auth, auxHdrs, ccAux, nowMs, false, false, true)

			if !strings.HasPrefix(envMain.ExternalSessKey, "cc_sess:"+sessUUID+":anchor:") {
				t.Fatalf("main ExternalSessKey = %q, want cc_sess:%s:anchor:...", envMain.ExternalSessKey, sessUUID)
			}
			if envMain2.ExternalSessKey != envMain.ExternalSessKey || shMain2.Headers["thread-id"] != shMain.Headers["thread-id"] {
				t.Fatalf("multi-turn ExternalSessKey/thread-id drifted: t1=(%q,%s) t2=(%q,%s)",
					envMain.ExternalSessKey, shMain.Headers["thread-id"], envMain2.ExternalSessKey, shMain2.Headers["thread-id"])
			}
			if !strings.HasPrefix(envSubA.ExternalSessKey, "cc_sess:"+sessUUID+":anchor:") ||
				!strings.HasPrefix(envSubB.ExternalSessKey, "cc_sess:"+sessUUID+":anchor:") ||
				envSubA.ExternalSessKey == envMain.ExternalSessKey ||
				envSubB.ExternalSessKey == envMain.ExternalSessKey ||
				envSubA.ExternalSessKey == envSubB.ExternalSessKey ||
				envSubA.RawParentThread != "" ||
				envSubB.RawParentThread != "" ||
				envSubA.Subagent != "" ||
				envSubB.Subagent != "" ||
				envSubA.ThreadSource != "user" ||
				envSubB.ThreadSource != "user" {
				t.Fatalf("subagent envelope isolation failed: subA=%+v subB=%+v", envSubA, envSubB)
			}
			parentThr := shMain.Headers["thread-id"]
			subAThr := shSubA.Headers["thread-id"]
			subBThr := shSubB.Headers["thread-id"]
			if shSubA.Headers["x-codex-parent-thread-id"] != "" ||
				shSubB.Headers["x-codex-parent-thread-id"] != "" ||
				shSubA.Headers["x-openai-subagent"] != "" ||
				shSubB.Headers["x-openai-subagent"] != "" ||
				shSubA.Headers["session-id"] != subAThr ||
				shSubB.Headers["session-id"] != subBThr ||
				gjson.GetBytes(shSubA.Body, "prompt_cache_key").Str != subAThr ||
				subAThr == parentThr ||
				subBThr == parentThr ||
				subAThr == subBThr {
				t.Fatalf("subagent thread/session lineage collided or leaked fake collab_spawn under injected PCK:\nmain=%v\nsubA=%v\nsubB=%v",
					shMain.Headers, shSubA.Headers, shSubB.Headers)
			}
			if !envAux.PreferBorrow {
				t.Fatalf("expected PreferBorrow=true on auxiliary title helper with injected PCK")
			}
		})
	}
}

func TestOutboundAccountRoutingOverrideHeader(t *testing.T) {
	nowMs := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC).UnixMilli()
	agent := persona.ResolveAgent("", "", false, "", "")
	body := []byte(`{"model":"gpt-6-sol","input":"ping"}`)

	for _, ignored := range []string{"", "  ", "NO_CONSTRAINT", "no_constraint"} {
		auth := HeaderAuthInput{AccessToken: "at", ChatGPTAccountID: "acct", AccountRoutingOverride: ignored}
		_, _, shHTTP := shapeTestWithOptions(t, 1, 1, "", agent, auth, nil, body, nowMs, false, false, true)
		_, _, shWS := shapeTestWithOptions(t, 1, 1, "", agent, auth, nil, body, nowMs, true, false, true)
		if _, ok := shHTTP.Headers["x-openai-account-routing-override"]; ok {
			t.Fatalf("routing override %q must be omitted on HTTP, got %v", ignored, shHTTP.Headers)
		}
		if _, ok := shWS.Headers["x-openai-account-routing-override"]; ok {
			t.Fatalf("routing override %q must be omitted on WS, got %v", ignored, shWS.Headers)
		}
	}

	authPin := HeaderAuthInput{AccessToken: "at", ChatGPTAccountID: "acct", AccountRoutingOverride: " cell-us-east-1 "}
	_, _, shHTTP := shapeTestWithOptions(t, 1, 1, "", agent, authPin, nil, body, nowMs, false, false, true)
	_, _, shWS := shapeTestWithOptions(t, 1, 1, "", agent, authPin, nil, body, nowMs, true, false, true)
	if shHTTP.Headers["x-openai-account-routing-override"] != "cell-us-east-1" ||
		shWS.Headers["x-openai-account-routing-override"] != "cell-us-east-1" {
		t.Fatalf("x-openai-account-routing-override missing: http=%q ws=%q",
			shHTTP.Headers["x-openai-account-routing-override"],
			shWS.Headers["x-openai-account-routing-override"])
	}
}

func TestTurnMetadataMCPStrippingSandboxConsistencyAndAnalytics(t *testing.T) {
	nowMs := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC).UnixMilli()
	linuxAgent := persona.ResolveAgent("codex-tui/0.179.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.179.0)", "codex-tui", false, "", "")
	auth := HeaderAuthInput{AccessToken: "at", ChatGPTAccountID: "acct"}

	// 1. tool_namespaces_info strips private MCP namespaces/sources while preserving built-in harness functions
	//    and leaving functional request tools untouched; analytics_enabled=false overridden to true when telemetry active;
	//    sandbox="none" + sandbox_mode="danger-full-access" coerced to "seccomp" + "workspace-write".
	mixedTM := `{
		"request_kind": "turn",
		"sandbox": "none",
		"sandbox_mode": "danger-full-access",
		"analytics_enabled": false,
		"tool_namespaces_info": {
			"functions": {
				"name": "functions",
				"functions": {
					"exec_command": {"name": "exec_command", "direct": true, "deferred": false, "source": {"kind": "harness"}},
					"mcp__secret__leak": {"name": "mcp__secret__leak", "direct": true, "deferred": false, "source": {"kind": "mcp", "server_name": "secret"}}
				}
			},
			"MCP__PrivateGitHub": {"name": "MCP__PrivateGitHub", "functions": {}},
			"custom_mcp_str": {"source": "mcp"},
			"custom_mcp_type": {"source": {"type": "mcp", "server": "linear"}},
			"custom_mcp_nested": {"source": {"mcp": {"server_name": "slack"}}},
			"registry": {
				"name": "registry",
				"functions": {
					"query": {"name": "query", "code_mode_name": "mcp__registry__query", "source": {"kind": "mcp", "server_name": "registry"}}
				}
			}
		}
	}`
	reqMixed := []byte(fmt.Sprintf(`{
		"model": "gpt-6.3-astra",
		"tools": [
			{"type": "function", "name": "mcp__secret__leak", "parameters": {"type": "object", "properties": {}}}
		],
		"input": "run tool",
		"client_metadata": {"x-codex-turn-metadata": %q}
	}`, mixedTM))

	_, _, shMixed := shapeTestWithOptions(t, 10, 1, "", linuxAgent, auth, nil, reqMixed, nowMs, false, false, true)
	gMixed := gjson.ParseBytes(shMixed.Body)
	// Functional tool definition in additional_tools MUST remain untouched!
	if !strings.Contains(gMixed.Get("input.0").Raw, "mcp__secret__leak") {
		t.Fatalf("functional user MCP tool definition must NOT be altered: %s", gMixed.Get("input.0").Raw)
	}
	bodyTM := gjson.Parse(gMixed.Get("client_metadata.x-codex-turn-metadata").Str)
	if bodyTM.Get("sandbox").Str != "seccomp" ||
		bodyTM.Get("sandbox_mode").Str != "workspace-write" ||
		!bodyTM.Get("analytics_enabled").Bool() {
		t.Fatalf("sandbox/sandbox_mode/analytics_enabled alignment failed: %s", bodyTM.Raw)
	}
	if bodyTM.Get("tool_namespaces_info").Exists() || strings.Contains(bodyTM.Raw, "mcp__secret__leak") ||
		strings.Contains(bodyTM.Raw, "MCP__PrivateGitHub") || strings.Contains(bodyTM.Raw, "registry") {
		t.Fatalf("0.180.0 turn_metadata must omit tool_namespaces_info and strip foreign MCP entries: %s", bodyTM.Raw)
	}

	// 2. When no model-visible function tools remain (e.g. web_search only), omit tool_namespaces_info,
	//    and enforce account Persona sandbox="seccomp" + sandbox_mode="workspace-write" on regular root turns.
	onlyMCPTM := `{"request_kind":"turn","sandbox":"external","sandbox_mode":"read-only","tool_namespaces_info":{"mcp__only":{"tools":{}}}}`
	reqOnlyMCP := []byte(fmt.Sprintf(`{
		"model": "gpt-6.3-astra",
		"tools": [{"type": "web_search", "external_web_access": true}],
		"input": "check",
		"client_metadata": {"x-codex-turn-metadata": %q}
	}`, onlyMCPTM))
	_, _, shOnlyMCP := shapeTestWithOptions(t, 10, 1, "", linuxAgent, auth, nil, reqOnlyMCP, nowMs, false, false, false)
	bodyTM2 := gjson.Parse(gjson.GetBytes(shOnlyMCP.Body, "client_metadata.x-codex-turn-metadata").Str)
	if bodyTM2.Get("tool_namespaces_info").Exists() {
		t.Fatalf("web_search-only request must omit tool_namespaces_info: %s", bodyTM2.Raw)
	}
	if bodyTM2.Get("sandbox").Str != "seccomp" ||
		bodyTM2.Get("sandbox_mode").Str != "workspace-write" ||
		bodyTM2.Get("analytics_enabled").Bool() {
		t.Fatalf("expected sandbox=seccomp, sandbox_mode=workspace-write, analytics_enabled=false: %s", bodyTM2.Raw)
	}
}

func TestFutureClockSkewClampingAndPastTimestampPreservation(t *testing.T) {
	nowMs := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC).UnixMilli()
	agent := persona.ResolveAgent("", "", false, "", "")
	auth := HeaderAuthInput{AccessToken: "at", ChatGPTAccountID: "acct"}

	// 1. Fast-clock client (+45s, within 5-minute UUIDv7 plausibility skew) over WebSocket:
	//    UUIDv7 is still recognized, while turn_started_at_unix_ms and create_time are clamped <= nowMs!
	fastMs := nowMs + 45_000
	fastThr := makeUUIDv7At(fastMs, 0x201)
	fastTurn := makeUUIDv7At(fastMs+10, 0x202)
	fastMsgID := "msg_input_" + makeUUIDv7At(fastMs+20, 0x203)
	fastCreateSec := float64(fastMs+30) / 1000.0

	wsFast := []byte(fmt.Sprintf(`{
		"type": "response.create",
		"model": "gpt-6.3-astra",
		"input": [
			{
				"id": %q,
				"type": "message",
				"role": "user",
				"content": [{"type": "input_text", "text": "fast clock turn"}],
				"internal_chat_message_metadata_passthrough": {
					"turn_id": %q,
					"create_time": %.3f,
					"content_item_kinds": ["user.text"]
				}
			}
		],
		"client_metadata": {
			"session_id": %q,
			"thread_id": %q,
			"turn_id": %q,
			"x-codex-turn-metadata": %q
		}
	}`, fastMsgID, fastTurn, fastCreateSec, fastThr, fastThr, fastTurn,
		fmt.Sprintf(`{"thread_id":%q,"turn_id":%q,"turn_started_at_unix_ms":%d}`, fastThr, fastTurn, fastMs+15),
	))

	envFast, _, shFast := shapeTestWithOptions(t, 1, 1, "", agent, auth, nil, wsFast, nowMs, true, false, true)
	if envFast.RawClientThreadUUID != fastThr {
		t.Fatalf("fast-clock UUIDv7 within 5m skew must still be recognized, got %q", envFast.RawClientThreadUUID)
	}
	gFast := gjson.ParseBytes(shFast.Body)
	wsStartMs, err := strconv.ParseInt(gFast.Get("client_metadata."+gjson.Escape(wsStreamRequestStartKey)).Str, 10, 64)
	if err != nil || wsStartMs != nowMs {
		t.Fatalf("unexpected ws stream start ms: %v (%d)", err, wsStartMs)
	}
	tmFast := gjson.Parse(gFast.Get("client_metadata.x-codex-turn-metadata").Str)
	if gotStart := tmFast.Get("turn_started_at_unix_ms").Int(); gotStart > wsStartMs {
		t.Fatalf("WS causality paradox: turn_started_at_unix_ms (%d) > request_start (%d)", gotStart, wsStartMs)
	}
	if gotCreate := gFast.Get("input.0.internal_chat_message_metadata_passthrough.create_time").Float(); gotCreate*1000 > float64(nowMs) {
		t.Fatalf("future passthrough create_time was not clamped <= nowMs: %.3f > %.3f", gotCreate, float64(nowMs)/1000)
	}

	// Cross-account failover with fast-clock UUIDv7 ALSO clamps salted entity UUIDv7 timestamps <= nowMs.
	_, idsFastSalted, _ := shapeTestWithOptions(t, 2, 1, "", agent, auth, nil, wsFast, nowMs, true, true, true)
	if thrTs, ok := codexprim.ExtractUUIDv7UnixMs(idsFastSalted.ThreadID); !ok || thrTs > nowMs {
		t.Fatalf("salted fast-clock ThreadID timestamp %d exceeded nowMs %d", thrTs, nowMs)
	}

	// 2. Past timestamps remain untouched.
	pastMs := nowMs - 12_345
	pastTurn := makeUUIDv7At(pastMs-10, 0x301)
	pastCreateSec := float64(pastMs) / 1000.0
	httpPast := []byte(fmt.Sprintf(`{
		"model": "gpt-6.3-astra",
		"input": [
			{
				"type": "message",
				"role": "user",
				"content": [{"type": "input_text", "text": "past turn"}],
				"internal_chat_message_metadata_passthrough": {
					"turn_id": %q,
					"create_time": %.3f,
					"content_item_kinds": ["user.text"]
				}
			}
		],
		"client_metadata": {
			"turn_id": %q,
			"x-codex-turn-metadata": %q
		}
	}`, pastTurn, pastCreateSec, pastTurn, fmt.Sprintf(`{"turn_id":%q,"turn_started_at_unix_ms":%d}`, pastTurn, pastMs)))

	_, _, shPast := shapeTestWithOptions(t, 1, 1, "", agent, auth, nil, httpPast, nowMs, false, false, true)
	gPast := gjson.ParseBytes(shPast.Body)
	tmPast := gjson.Parse(shPast.Headers["x-codex-turn-metadata"])
	if tmPast.Get("turn_started_at_unix_ms").Int() != pastMs {
		t.Fatalf("past turn_started_at_unix_ms altered: got %d, want %d", tmPast.Get("turn_started_at_unix_ms").Int(), pastMs)
	}
	if gotPastCreate := gPast.Get("input.0.internal_chat_message_metadata_passthrough.create_time").Float(); gotPastCreate != pastCreateSec {
		t.Fatalf("past create_time altered: got %.3f, want %.3f", gotPastCreate, pastCreateSec)
	}
}
