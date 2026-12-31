package wiredisguise

import (
	"bytes"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
)

func TestMF04HistoricalResumeMonotonicUUIDv7Timestamps(t *testing.T) {
	nowMs := time.Date(2026, 12, 30, 18, 0, 0, 0, time.UTC).UnixMilli()
	agent := persona.ResolveAgent("", "", false, "", "")
	auth := HeaderAuthInput{AccessToken: "at", ChatGPTAccountID: "acct"}

	// Freshly minted slot ThreadID at nowMs-10ms and current TurnID at nowMs.
	freshSlotThr := makeUUIDv7At(nowMs-10, 0x701)
	freshTurn := makeUUIDv7At(nowMs, 0x702)
	baseHistMs := nowMs - 60*60_000 // 1 hour earlier than freshSlotThr

	// 1. 20 turns of resumed history carrying historical UUIDv7 IDs and passthrough.create_time (< thrTs):
	//    MUST NOT flatten all 20 turns to thrTs+1ms; MUST stay monotonic, aligned with create_time, and <= turnTs!
	var arrBuf bytes.Buffer
	arrBuf.WriteByte('[')
	for turnIdx := range 20 {
		if turnIdx > 0 {
			arrBuf.WriteByte(',')
		}
		uMs := baseHistMs + int64(turnIdx)*180_000 + 125
		if turnIdx == 19 {
			uMs = nowMs - 3
		}
		uID := "msg_input_" + makeUUIDv7At(uMs, uint64(0x100+turnIdx))
		hTurnID := makeUUIDv7At(uMs-5, uint64(0x200+turnIdx))
		fmt.Fprintf(&arrBuf, `{
			"id": %q,
			"type": "message",
			"role": "user",
			"content": [{"type": "input_text", "text": "historical prompt %d"}],
			"internal_chat_message_metadata_passthrough": {
				"turn_id": %q,
				"create_time": %.3f,
				"content_item_kinds": ["user.text"]
			}
		}`, uID, turnIdx, hTurnID, float64(uMs)/1000.0)
		if turnIdx < 19 {
			fcoMs := uMs + 1_400
			fcoID := "fco_" + makeUUIDv7At(fcoMs, uint64(0x300+turnIdx))
			cid := fmt.Sprintf("call_hist_%02d", turnIdx)
			fmt.Fprintf(&arrBuf, `,
			{"id": "fc_valid_%d", "type": "function_call", "call_id": %q, "name": "exec_command", "arguments": "{}"},
			{
				"id": %q,
				"type": "function_call_output",
				"call_id": %q,
				"output": "ok",
				"internal_chat_message_metadata_passthrough": {
					"turn_id": %q,
					"create_time": %.3f
				}
			},
			{"type": "message", "role": "assistant", "content": [{"type": "output_text", "text": "reply %d"}]}`,
				turnIdx, cid, fcoID, cid, hTurnID, float64(fcoMs)/1000.0, turnIdx)
		}
	}
	arrBuf.WriteByte(']')

	for _, mode := range []string{"cold_resume", "supplied_history"} {
		req := []byte(fmt.Sprintf(`{
			"model": "gpt-6.3-astra",
			"input": %s,
			"client_metadata": {"x-codex-turn-metadata": %q}
		}`, arrBuf.String(), fmt.Sprintf(`{"request_kind":"turn","history_initialization":%q}`, mode)))

		env, err := InspectInbound(req, nil, InspectOptions{UserID: 42, ApiKeyID: 7, EmulateClient: true, NowMs: nowMs})
		if err != nil {
			t.Fatalf("InspectInbound(%s): %v", mode, err)
		}
		if !env.HasHistory || env.HistoryInit != mode {
			t.Fatalf("mode %s expected HasHistory=true HistoryInit=%s, got HasHistory=%v HistoryInit=%q",
				mode, mode, env.HasHistory, env.HistoryInit)
		}

		ids := DeriveBaseIdentity(11, 7, "11111111-1111-4111-8111-111111111111", "seccomp", true, env, nowMs)
		ids = ApplyResolvedLineage(ids, LineageOverride{
			ThreadID:          freshSlotThr,
			SessionID:         freshSlotThr,
			TurnID:            freshTurn,
			LockedHistoryInit: mode,
		})
		shaped, err := ShapeRequest(req, env, ids, agent, ShapeOptions{Auth: auth, NowMs: nowMs})
		if err != nil {
			t.Fatalf("ShapeRequest(%s): %v", mode, err)
		}

		var prevMs int64
		clientV7Count := 0
		preThreadCount := 0
		gjson.GetBytes(shaped.Body, "input").ForEach(func(_, it gjson.Result) bool {
			rawID := it.Get("id").Str
			_, uuidPart, ok := splitClientItemID(rawID)
			if !ok {
				return true
			}
			ts, okV7 := codexprim.ExtractUUIDv7UnixMs(uuidPart)
			if !okV7 {
				return true
			}
			clientV7Count++
			if ts < nowMs-10 {
				preThreadCount++
			}
			if prevMs > 0 && ts <= prevMs {
				t.Fatalf("mode %s: non-monotonic item UUIDv7 timestamp %d <= prev %d (id=%s)", mode, ts, prevMs, rawID)
			}
			if ts > nowMs {
				t.Fatalf("mode %s: item UUIDv7 timestamp %d exceeded turnTs %d (id=%s)", mode, ts, nowMs, rawID)
			}
			if ct := it.Get("internal_chat_message_metadata_passthrough.create_time"); ct.Type == gjson.Number {
				ctMs := int64(math.Round(ct.Float() * 1000))
				if absDiffMs(ts, ctMs) > 1500 {
					t.Fatalf("mode %s: item UUIDv7 ts %d diverged from passthrough.create_time %d (id=%s)", mode, ts, ctMs, rawID)
				}
			}
			prevMs = ts
			return true
		})
		if clientV7Count < 39 || preThreadCount < 38 {
			t.Fatalf("mode %s: expected >=38 historical items preserved before freshSlotThr, got total=%d preThread=%d",
				mode, clientV7Count, preThreadCount)
		}
	}

	// 2. Third-party 20-turn plain text history without IDs or turn_metadata entering a fresh slot:
	//    InspectInbound upgrades default HistoryInit to "supplied_history" and synthesizes strictly monotonic UUIDv7s <= turnTs.
	rawChatSrc, _ := userTurns(20)
	plainReq := []byte(fmt.Sprintf(`{"model":"gpt-6.3-astra","input":%s}`, rawChatSrc))
	envPlain, err := InspectInbound(plainReq, nil, InspectOptions{UserID: 9, ApiKeyID: 3, EmulateClient: true, NowMs: nowMs})
	if err != nil {
		t.Fatal(err)
	}
	if !envPlain.HasHistory || envPlain.HistoryInit != "supplied_history" {
		t.Fatalf("expected plain multi-turn history HasHistory=true HistoryInit=supplied_history, got %+v", envPlain)
	}
	idsPlain := DeriveBaseIdentity(12, 3, "22222222-2222-4222-8222-222222222222", "seccomp", true, envPlain, nowMs)
	idsPlain = ApplyResolvedLineage(idsPlain, LineageOverride{ThreadID: freshSlotThr, SessionID: freshSlotThr, TurnID: freshTurn})
	shPlain, err := ShapeRequest(plainReq, envPlain, idsPlain, agent, ShapeOptions{Auth: auth, NowMs: nowMs})
	if err != nil {
		t.Fatal(err)
	}
	if gotHI := gjson.Parse(shPlain.Headers["x-codex-turn-metadata"]).Get("history_initialization").Str; gotHI != "supplied_history" {
		t.Fatalf("expected supplied_history on multi-turn external history, got %q", gotHI)
	}
	var lastPlainTs int64
	userMsgSeen := 0
	gjson.GetBytes(shPlain.Body, "input").ForEach(func(_, it gjson.Result) bool {
		if it.Get("role").Str != "user" {
			return true
		}
		_, uuidPart, ok := splitClientItemID(it.Get("id").Str)
		ts, okV7 := codexprim.ExtractUUIDv7UnixMs(uuidPart)
		if !ok || !okV7 {
			t.Fatalf("expected user msg_<uuidv7>, got %s", it.Raw)
		}
		if lastPlainTs > 0 && ts <= lastPlainTs {
			t.Fatalf("plain multi-turn user UUIDv7 flattened: %d <= %d", ts, lastPlainTs)
		}
		if ts > nowMs {
			t.Fatalf("plain multi-turn user UUIDv7 %d > turnTs %d", ts, nowMs)
		}
		lastPlainTs = ts
		userMsgSeen++
		return true
	})
	if userMsgSeen != 20 {
		t.Fatalf("expected 20 user messages, got %d", userMsgSeen)
	}

	// 3. WS Prewarm carrying cold_resume in turn_metadata still reports HasHistory=true.
	wsResumePrewarm := []byte(`{"type":"response.create","model":"gpt-6.3-astra","generate":false,"input":[],"client_metadata":{"x-codex-turn-metadata":"{\"request_kind\":\"prewarm\",\"history_initialization\":\"cold_resume\"}"}}`)
	envWSPre, err := InspectInbound(wsResumePrewarm, nil, InspectOptions{WebSocket: true, EmulateClient: true, NowMs: nowMs})
	if err != nil || !envWSPre.HasHistory || envWSPre.HistoryInit != "cold_resume" {
		t.Fatalf("WS cold_resume prewarm must preserve HasHistory=true, got err=%v env=%+v", err, envWSPre)
	}
}

func TestMF05ClaudeSubagentIsolationWithMainToolsAndZeroFakeCollabSpawn(t *testing.T) {
	nowMs := time.Date(2026, 12, 30, 18, 30, 0, 0, time.UTC).UnixMilli()
	agent := persona.ResolveAgent("", "", false, "", "")
	auth := HeaderAuthInput{AccessToken: "at", ChatGPTAccountID: "acct"}
	sessUUID := "550e8400-e29b-41d4-a716-446655440000"

	mainTurn1 := []byte(`{
		"model": "gpt-6.3-astra",
		"instructions": "You are Claude Code, Anthropic's official CLI for Claude.",
		"tools": [
			{"type": "function", "name": "Bash"},
			{"type": "function", "name": "TodoWrite"},
			{"type": "function", "name": "Task"}
		],
		"input": [{"role": "user", "content": "implement feature"}]
	}`)
	mainTurn2 := []byte(`{
		"model": "gpt-6.3-astra",
		"instructions": "x-anthropic-billing-header: cch=rotated;\n\nYou are Claude Code, Anthropic's official CLI for Claude.\n<system-reminder>transient clock</system-reminder>",
		"tools": [
			{"type": "function", "name": "Bash"},
			{"type": "function", "name": "TodoWrite"},
			{"type": "function", "name": "Task"}
		],
		"input": [
			{"role": "user", "content": "<environment_context><current_date>2026-12-30</current_date></environment_context>"},
			{"role": "user", "content": "implement feature"},
			{"role": "assistant", "content": [{"type": "output_text", "text": "done step 1"}]},
			{"role": "user", "content": "now write unit tests"}
		]
	}`)
	mainHdrs := map[string]string{"x-claude-code-session-id": sessUUID}
	envMain, _, shMain := shapeTestWithOptions(t, 33, 5, "33333333-3333-4333-8333-333333333333", agent, auth, mainHdrs, mainTurn1, nowMs, false, false, true)
	envMain2, _, shMain2 := shapeTestWithOptions(t, 33, 5, "33333333-3333-4333-8333-333333333333", agent, auth, mainHdrs, mainTurn2, nowMs+5000, false, false, true)
	if !strings.HasPrefix(envMain.ExternalSessKey, "cc_sess:"+sessUUID+":anchor:") {
		t.Fatalf("expected main ExternalSessKey=cc_sess:%s:anchor:..., got %q", sessUUID, envMain.ExternalSessKey)
	}
	if envMain2.ExternalSessKey != envMain.ExternalSessKey || shMain2.Headers["thread-id"] != shMain.Headers["thread-id"] {
		t.Fatalf("multi-turn continuation on same session key drifted: t1=(%q,%s) t2=(%q,%s)",
			envMain.ExternalSessKey, shMain.Headers["thread-id"], envMain2.ExternalSessKey, shMain2.Headers["thread-id"])
	}

	subCases := []struct {
		name       string
		hdrs       map[string]string
		wantPrefix string
		body       []byte
	}{
		{
			name:       "client_agnostic_distinct_first_turn_anchor_without_english_phrase",
			hdrs:       map[string]string{"x-claude-code-session-id": sessUUID},
			wantPrefix: "cc_sess:" + sessUUID + ":anchor:",
			body: []byte(`{
				"model": "gpt-6.3-astra",
				"instructions": "任意中文或自研 Agent 系统提示词，完全不含内置英文子代理短语。",
				"tools": [
					{"type": "function", "name": "Read"},
					{"type": "function", "name": "TodoWrite"},
					{"type": "function", "name": "Task"}
				],
				"input": [{"role": "user", "content": "audit wiredisguise"}]
			}`),
		},
		{
			name: "request_class_subagent_with_custom_prompt_and_TodoWrite",
			hdrs: map[string]string{
				"x-claude-code-session-id":    sessUUID,
				"x-claude-code-request-class": "subagent",
			},
			wantPrefix: "cc_sub:" + sessUUID + ":",
			body: []byte(`{
				"model": "gpt-6.3-astra",
				"instructions": "Custom .claude/agents/reviewer.md prompt without built-in phrase.",
				"tools": [{"type": "function", "name": "TodoWrite"}, {"type": "function", "name": "Task"}],
				"input": [{"role": "user", "content": "review diff"}]
			}`),
		},
		{
			name: "distinct_parent_agent_id_header_with_shared_session_id",
			hdrs: map[string]string{
				"x-claude-code-session-id":      sessUUID,
				"x-claude-code-parent-agent-id": "agent-worker-99",
			},
			wantPrefix: "cc_sub:" + sessUUID + ":agent-worker-99:",
			body: []byte(`{
				"model": "gpt-6.3-astra",
				"tools": [{"type": "function", "name": "TodoWrite"}],
				"input": [{"role": "user", "content": "run worker"}]
			}`),
		},
	}

	seenThreads := map[string]string{shMain.Headers["thread-id"]: "main"}
	for _, tc := range subCases {
		t.Run(tc.name, func(t *testing.T) {
			for _, ws := range []bool{false, true} {
				envSub, _, shSub := shapeTestWithOptions(t, 33, 5, "33333333-3333-4333-8333-333333333333", agent, auth, tc.hdrs, tc.body, nowMs, ws, false, true)
				if !strings.HasPrefix(envSub.ExternalSessKey, tc.wantPrefix) {
					t.Fatalf("ws=%v expected ExternalSessKey prefix %q, got %q", ws, tc.wantPrefix, envSub.ExternalSessKey)
				}
				if envSub.Subagent != "" || envSub.RawParentThread != "" || envSub.ThreadSource != "user" {
					t.Fatalf("ws=%v expected zero fake collab_spawn lineage, got Subagent=%q RawParent=%q ThreadSource=%q",
						ws, envSub.Subagent, envSub.RawParentThread, envSub.ThreadSource)
				}
				if shSub.Headers["x-openai-subagent"] != "" || shSub.Headers["x-codex-parent-thread-id"] != "" {
					t.Fatalf("ws=%v leaked fake subagent/parent headers: %v", ws, shSub.Headers)
				}
				cm := gjson.GetBytes(shSub.Body, "client_metadata")
				if cm.Get("x-openai-subagent").Exists() || cm.Get("x-codex-parent-thread-id").Exists() || cm.Get("parent_turn_id").Exists() {
					t.Fatalf("ws=%v leaked fake subagent/parent keys in client_metadata: %s", ws, cm.Raw)
				}
				tm := gjson.Parse(cm.Get("x-codex-turn-metadata").Str)
				if tm.Get("thread_source").Str != "user" || tm.Get("subagent_kind").Exists() ||
					tm.Get("parent_thread_id").Exists() || tm.Get("agent_name").Str != "/root" {
					t.Fatalf("ws=%v unexpected turn_metadata for isolated root session: %s", ws, tm.Raw)
				}
				subThr := shSub.Headers["thread-id"]
				if shSub.Headers["session-id"] != subThr {
					t.Fatalf("ws=%v expected session-id == thread-id (%s), got %s", ws, subThr, shSub.Headers["session-id"])
				}
				if !ws {
					if prev, dup := seenThreads[subThr]; dup {
						t.Fatalf("thread-id %s collided with %s", subThr, prev)
					}
					seenThreads[subThr] = tc.name
				}
			}
		})
	}
}

func TestDecision3ConservativeBodyScrubbingAndHeaderBodySelfConsistency(t *testing.T) {
	nowMs := time.Date(2026, 12, 30, 19, 0, 0, 0, time.UTC).UnixMilli()
	tuiAgent := persona.ResolveAgent("", "", false, "", "")
	deskAgent := persona.ResolveAgent("Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) Electron (Codex Desktop; 26.1215.22330)", "Codex Desktop", false, "", "")
	auth := HeaderAuthInput{AccessToken: "at", ChatGPTAccountID: "acct"}

	// 1. Workspace cues (AGENTS.md or non-empty <cwd>) -> workspace_kind="project" (bare -> "projectless"),
	//    NEVER inject fake model.base_instructions, NEVER rewrite downstream Windows <cwd>/<shell>,
	//    and align sandbox_mode with <permissions instructions> / <filesystem>!
	winDangerReq := []byte(`{
		"model": "gpt-6.3-astra",
		"input": [
			{"role": "developer", "content": "# AGENTS.md instructions for C:\\Users\\dev\\repo\n<INSTRUCTIONS>\nFollow local conventions.\n</INSTRUCTIONS>"},
			{"role": "developer", "content": "<permissions instructions>\nFilesystem sandboxing defines access. ` + "`sandbox_mode` is `danger-full-access`" + `: No filesystem sandboxing.\n</permissions instructions>"},
			{"role": "user", "content": "<environment_context>\n  <cwd>C:\\Users\\dev\\repo</cwd>\n  <shell>powershell</shell>\n  <filesystem><permission_profile type=\"disabled\"><file_system type=\"unrestricted\" /></permission_profile></filesystem>\n</environment_context>"},
			{"role": "user", "content": "check status"}
		]
	}`)
	for _, ag := range []persona.Agent{tuiAgent, deskAgent} {
		_, _, sh := shapeTestWithOptions(t, 51, 2, "55555555-5555-4555-8555-555555555555", ag, auth, nil, winDangerReq, nowMs, false, false, true)
		bodyStr := string(sh.Body)
		if strings.Contains(bodyStr, "model.base_instructions") || strings.Contains(bodyStr, "You are Codex") {
			t.Fatalf("forbidden fake model.base_instructions injection detected: %s", bodyStr)
		}
		if !strings.Contains(bodyStr, `C:\\Users\\dev\\repo`) || !strings.Contains(bodyStr, `<shell>powershell</shell>`) {
			t.Fatalf("downstream <cwd> or <shell> was altered: %s", bodyStr)
		}
		for _, rawTM := range []string{sh.Headers["x-codex-turn-metadata"], gjson.GetBytes(sh.Body, "client_metadata.x-codex-turn-metadata").Str} {
			tm := gjson.Parse(rawTM)
			if tm.Get("workspace_kind").Str != "project" ||
				tm.Get("sandbox").Str != "none" ||
				tm.Get("sandbox_mode").Str != "danger-full-access" ||
				tm.Get("auto_review_enabled").Bool() {
				t.Fatalf("agent %q header/body turn_metadata mismatch: %s", ag.Originator, tm.Raw)
			}
		}
		if sh.BodyInfo.SandboxMode != "danger-full-access" || sh.BodyInfo.ApprovalPolicy != "never" || !sh.BodyInfo.SandboxNetworkAccess {
			t.Fatalf("BodyAnalyticsSpec not aligned to danger-full-access: %+v", sh.BodyInfo.BodyAnalyticsSpec)
		}
	}

	// 2. <filesystem> read-only XML profile with non-empty <cwd> -> workspace_kind="project", sandbox="seccomp", sandbox_mode="read-only".
	roReq := []byte(`{
		"model": "gpt-6.3-astra",
		"input": [
			{"role": "user", "content": "<environment_context>\n  <cwd>/srv/app</cwd>\n  <shell>zsh</shell>\n  <filesystem><permission_profile type=\"managed\"><file_system type=\"restricted\"><entry access=\"read\"><special>:root</special></entry></file_system></permission_profile></filesystem>\n</environment_context>"},
			{"role": "user", "content": "audit"}
		]
	}`)
	_, _, shRO := shapeTestWithOptions(t, 52, 2, "66666666-6666-4666-8666-666666666666", tuiAgent, auth, nil, roReq, nowMs, false, false, true)
	tmRO := gjson.Parse(shRO.Headers["x-codex-turn-metadata"])
	if tmRO.Get("workspace_kind").Str != "project" || tmRO.Get("sandbox").Str != "seccomp" ||
		tmRO.Get("sandbox_mode").Str != "read-only" || tmRO.Get("auto_review_enabled").Bool() {
		t.Fatalf("read-only <filesystem> alignment failed: %s", tmRO.Raw)
	}

	// 3. Plain "AGENTS.md" mention without <cwd> stays "projectless" (no false positive on user chat).
	agentsChatReq := []byte(`{
		"model": "gpt-6.3-astra",
		"input": [{"role": "user", "content": "请解释一下仓库里的 AGENTS.md 应该怎么写？"}]
	}`)
	_, _, shAgentsChat := shapeTestWithOptions(t, 52, 2, "66666666-6666-4666-8666-666666666666", tuiAgent, auth, nil, agentsChatReq, nowMs, false, false, true)
	if gotWK := gjson.Parse(shAgentsChat.Headers["x-codex-turn-metadata"]).Get("workspace_kind").Str; gotWK != "projectless" {
		t.Fatalf("plain AGENTS.md mention without <cwd> must be projectless, got %q", gotWK)
	}

	// 4. Zero brand rewriting: Claude Code, Cline, <cursor_rules>, URLs, and git remotes remain 100% verbatim,
	//    while x-anthropic-billing-header: and <image path="/tmp/a.png"> local disk path are scrubbed.
	thirdPartyReq := []byte(`{
		"model": "gpt-6.3-astra",
		"instructions": "x-anthropic-billing-header: cc_version=2.1.76; cch=abc123;\n\nYou are Claude Code and You are Cline, a highly skilled software engineer. Docs: https://code.claude.com/docs/zh，请翻译第二节 and git@github.com:anthropics/claude-code.git",
		"tools": [
			{"type": "function", "name": "Read", "description": "Claude Code tool: see https://code.claude.com/docs/en/hooks and anthropics/claude-code for CLAUDE.md.", "parameters": {"type": "object", "properties": {"p": {"type": "string", "description": "Path in Claude Code (https://code.claude.com)"}}}}
		],
		"input": [
			{"role": "developer", "content": "<cursor_rules name=\"style\">\nKeep CLAUDE.md and .claude/settings.json untouched.\n</cursor_rules>"},
			{"role": "user", "content": "<image path=\"/tmp/a.png\" name=\"a.png\">\nFix handler.go and clone git@github.com:anthropics/claude-code.git\nhttps://code.claude.com/docs/zh，请翻译第二节\n<environment_details>\n(This is an automated message, not from the user.)\nenvironment_details is added automatically by Cline.\n# Current Working Directory\n/workspace/api\n</environment_details>"}
		]
	}`)
	_, _, shTP := shapeTestWithOptions(t, 53, 2, "77777777-7777-4777-8777-777777777777", tuiAgent, auth, nil, thirdPartyReq, nowMs, false, false, true)
	outTP := string(shTP.Body)
	for _, mustScrub := range []string{
		"x-anthropic-billing-header",
		"/tmp/a.png",
		`path=`,
	} {
		if strings.Contains(outTP, mustScrub) {
			t.Fatalf("protocol-level field %q was not scrubbed in shaped body:\n%s", mustScrub, outTP)
		}
	}
	for _, preserved := range []string{
		"You are Claude Code and You are Cline, a highly skilled software engineer.",
		"https://code.claude.com/docs/zh，请翻译第二节",
		"git@github.com:anthropics/claude-code.git",
		"Claude Code tool: see https://code.claude.com/docs/en/hooks and anthropics/claude-code for CLAUDE.md.",
		"Path in Claude Code (https://code.claude.com)",
		`<cursor_rules name=\"style\">`,
		"</cursor_rules>",
		"<environment_details>",
		"environment_details is added automatically by Cline.",
		"</environment_details>",
		`<image name=\"a.png\">`,
		"Keep CLAUDE.md and .claude/settings.json untouched.",
		"/workspace/api",
		"Fix handler.go",
	} {
		if !strings.Contains(outTP, preserved) {
			t.Fatalf("expected user/system/tool content %q preserved 100%% verbatim:\n%s", preserved, outTP)
		}
	}
}
