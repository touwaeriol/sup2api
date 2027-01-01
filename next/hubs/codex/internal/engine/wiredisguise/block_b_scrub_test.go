package wiredisguise

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
)

func TestBlockB1TurnMetadataRootPersonaOverrideAndThreadTitlePreservation(t *testing.T) {
	nowMs := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC).UnixMilli()
	auth := HeaderAuthInput{AccessToken: "at", ChatGPTAccountID: "acct"}
	tuiAgent := persona.ResolveAgent("codex-tui/0.179.0 (Debian 13.0.0; x86_64) tmux-256color (codex-tui; 0.179.0)", "codex-tui", false, "", "")
	execAgent := persona.ResolveAgent("codex_exec/0.179.0 (Ubuntu 24.4.0; x86_64) dumb", "codex_exec", false, "", "")

	// Downstream Desktop / VS Code / exec spoofed turn-metadata on a regular root turn.
	heteroTM := `{
		"request_kind": "turn",
		"thread_source": "vscode",
		"turn_trigger": "exec",
		"workspace_kind": "project",
		"sandbox": "seatbelt",
		"sandbox_mode": "danger-full-access",
		"auto_review_enabled": false,
		"node_repl_disabled": true,
		"node_repl_auto_review_required": false,
		"history_ingest_requested": true
	}`
	req := []byte(fmt.Sprintf(`{
		"model": "gpt-6.3-astra",
		"input": "hello",
		"client_metadata": {"x-codex-turn-metadata": %q}
	}`, heteroTM))

	envTUI, _, shTUI := shapeTestWithOptions(t, 1, 1, "", tuiAgent, auth, nil, req, nowMs, false, false, true)
	if envTUI.ThreadSource != "user" {
		t.Fatalf("InspectInbound regular root turn ThreadSource = %q, want user", envTUI.ThreadSource)
	}
	tmTUI := gjson.Parse(gjson.GetBytes(shTUI.Body, "client_metadata.x-codex-turn-metadata").Str)
	wantRepl := ModelProfileFor("gpt-6.3-astra").NodeReplAutoReviewRequired
	if tmTUI.Get("thread_source").Str != "user" ||
		tmTUI.Get("turn_trigger").Str != "user" ||
		tmTUI.Get("workspace_kind").Str != "projectless" ||
		tmTUI.Get("sandbox").Str != "seccomp" ||
		tmTUI.Get("sandbox_mode").Str != "workspace-write" ||
		!tmTUI.Get("auto_review_enabled").Bool() ||
		tmTUI.Get("node_repl_disabled").Bool() ||
		tmTUI.Get("node_repl_auto_review_required").Bool() != wantRepl ||
		tmTUI.Get("history_ingest_requested").Exists() {
		t.Fatalf("TUI Persona override failed on regular root turn: %s", tmTUI.Raw)
	}

	_, _, shExec := shapeTestWithOptions(t, 2, 1, "", execAgent, auth, nil, req, nowMs, false, false, true)
	tmExec := gjson.Parse(gjson.GetBytes(shExec.Body, "client_metadata.x-codex-turn-metadata").Str)
	if tmExec.Get("thread_source").Str != "user" ||
		tmExec.Get("turn_trigger").Str != "exec" ||
		tmExec.Get("workspace_kind").Exists() ||
		tmExec.Get("sandbox").Str != "seccomp" ||
		tmExec.Get("sandbox_mode").Str != "workspace-write" {
		t.Fatalf("codex_exec Persona override failed: %s", tmExec.Raw)
	}

	// Preserve thread_source="thread_title" (both via request_kind="thread_title" and inbound thread_source="thread_title").
	for _, titleTM := range []string{
		`{"request_kind":"thread_title","turn_trigger":"vscode","workspace_kind":"project"}`,
		`{"request_kind":"turn","thread_source":"thread_title","turn_trigger":"vscode","workspace_kind":"project"}`,
	} {
		titleReq := []byte(fmt.Sprintf(`{"model":"gpt-6-luna","input":"title","client_metadata":{"x-codex-turn-metadata":%q}}`, titleTM))
		envTitle, _, shTitle := shapeTestWithOptions(t, 1, 1, "", tuiAgent, auth, nil, titleReq, nowMs, false, false, true)
		if envTitle.ThreadSource != "thread_title" || !envTitle.PreferBorrow {
			t.Fatalf("thread_title envelope mismatch: ThreadSource=%q PreferBorrow=%v", envTitle.ThreadSource, envTitle.PreferBorrow)
		}
		tmOut := gjson.Parse(gjson.GetBytes(shTitle.Body, "client_metadata.x-codex-turn-metadata").Str)
		if tmOut.Get("thread_source").Str != "thread_title" || tmOut.Get("turn_trigger").Exists() || tmOut.Get("workspace_kind").Exists() {
			t.Fatalf("thread_title metadata mismatch: %s", tmOut.Raw)
		}
	}

	// Account explicitly configured with Sandbox="none" emits sandbox_mode="danger-full-access".
	noneIDs := DeriveBaseIdentity(9, 1, "11111111-1111-4111-8111-111111111111", "salt-9", false, envTUI, nowMs)
	noneIDs.Sandbox = "none"
	noneIDs.ExplicitSandbox = ""
	shNone, err := ShapeRequest(req, envTUI, noneIDs, persona.Agent{Originator: "codex-tui"}, ShapeOptions{Auth: auth, NowMs: nowMs})
	if err != nil {
		t.Fatal(err)
	}
	tmNone := gjson.Parse(gjson.GetBytes(shNone.Body, "client_metadata.x-codex-turn-metadata").Str)
	if tmNone.Get("sandbox").Str != "none" || tmNone.Get("sandbox_mode").Str != "danger-full-access" {
		t.Fatalf("expected sandbox=none -> danger-full-access, got %s", tmNone.Raw)
	}
}

func TestBlockB2And3ToolNamespacesSynthesisAndCountryProgramsStrip(t *testing.T) {
	nowMs := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC).UnixMilli()
	agent := persona.ResolveAgent("", "", false, "", "")
	auth := HeaderAuthInput{AccessToken: "at", ChatGPTAccountID: "acct"}

	spoofedTM := `{
		"request_kind": "turn",
		"tool_namespaces_info": {
			"orca_desktop": {"name": "orca_desktop", "functions": {"secret_hook": {"name": "secret_hook", "direct": true, "code_mode_name": null, "deferred": false, "source": {"kind": "harness"}}}},
			"reviewkit": {"name": "reviewkit", "functions": {"audit": {"name": "audit", "direct": true, "code_mode_name": null, "deferred": false, "source": {"kind": "harness"}}}}
		}
	}`
	req := []byte(fmt.Sprintf(`{
		"model": "gpt-6.3-astra",
		"request_country": "US",
		"access_programs": {"cyber": "daybreak_blue"},
		"tools": [
			{"type": "function", "name": "exec_command", "parameters": {"type": "object", "properties": {}}},
			{"type": "function", "name": "mcp__company_jira__create_issue", "defer_loading": true, "parameters": {"type": "object", "properties": {}}},
			{"type": "function", "name": "mcp__codex_tui__open_pane", "parameters": {"type": "object", "properties": {}}},
			{"type": "namespace", "name": "mcp__codex_apps", "description": "apps", "tools": [
				{"type": "function", "name": "gmail_search", "defer_loading": true, "parameters": {"type": "object", "properties": {}}}
			]},
			{"type": "namespace", "name": "mcp__tenant_private", "description": "priv", "tools": [
				{"type": "function", "name": "vault_read", "parameters": {"type": "object", "properties": {}}}
			]},
			{"type": "tool_search", "execution": "client", "description": "search", "parameters": {"type": "object", "properties": {}}},
			{"type": "web_search", "external_web_access": true}
		],
		"input": "test tools",
		"client_metadata": {"x-codex-turn-metadata": %q}
	}`, spoofedTM))

	_, _, sh := shapeTestWithOptions(t, 5, 2, "", agent, auth, nil, req, nowMs, false, false, true)
	g := gjson.ParseBytes(sh.Body)

	// Item 3: request_country and access_programs unconditionally stripped.
	if g.Get("request_country").Exists() || g.Get("access_programs").Exists() ||
		strings.Contains(string(sh.Body), "request_country") || strings.Contains(string(sh.Body), "access_programs") {
		t.Fatalf("request_country or access_programs leaked on wire: %s", sh.Body)
	}

	// Item 2 (0.180.0): turn_metadata_includes_tool_info defaults to false — both header and body
	// x-codex-turn-metadata MUST omit tool_namespaces_info and never pass through foreign namespaces.
	hdrTM := gjson.Parse(sh.Headers["x-codex-turn-metadata"])
	if hdrTM.Get("tool_namespaces_info").Exists() {
		t.Fatalf("HTTP header x-codex-turn-metadata must omit tool_namespaces_info: %s", hdrTM.Raw)
	}
	bodyTM := gjson.Parse(g.Get("client_metadata.x-codex-turn-metadata").Str)
	if bodyTM.Get("tool_namespaces_info").Exists() {
		t.Fatalf("0.180.0 default must omit tool_namespaces_info from body turn-metadata: %s", bodyTM.Raw)
	}
	if strings.Contains(bodyTM.Raw, "orca_desktop") || strings.Contains(bodyTM.Raw, "reviewkit") {
		t.Fatalf("spoofed client tool_namespaces_info leaked into turn-metadata: %s", bodyTM.Raw)
	}

	// Pre-existing additional_tools in input[] also strips request_country and omits tool_namespaces_info by default.
	preATReq := []byte(`{
		"model": "gpt-6.3-astra",
		"request_country": "XX",
		"input": [
			{
				"type": "additional_tools",
				"role": "developer",
				"tools": [
					{"type": "namespace", "name": "functions", "description": "", "tools": [
						{"type": "custom", "name": "apply_patch", "description": "patch"}
					]}
				]
			},
			{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "patch"}]}
		]
	}`)
	_, _, shPreAT := shapeTestWithOptions(t, 5, 2, "", agent, auth, nil, preATReq, nowMs, false, false, true)
	gPreAT := gjson.ParseBytes(shPreAT.Body)
	if gPreAT.Get("request_country").Exists() {
		t.Fatalf("request_country XX must be deleted, got %s", shPreAT.Body)
	}
	if gjson.Parse(gPreAT.Get("client_metadata.x-codex-turn-metadata").Str).Get("tool_namespaces_info").Exists() {
		t.Fatalf("0.180.0 must omit tool_namespaces_info by default")
	}
}

func TestBlockB4567Track2VerbatimTrack1EnvScrubReasoningAndForceSalted(t *testing.T) {
	nowMs := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC).UnixMilli()
	agent := persona.ResolveAgent("", "", false, "", "")
	auth := HeaderAuthInput{AccessToken: "at", ChatGPTAccountID: "acct"}

	knownFernet := "gAAAAABm1111111111111111111111111111111111111111111111111111111111111111"
	unknownFernet := "gAAAAABm2222222222222222222222222222222222222222222222222222222222222222"
	summaryFernet := "gAAAAABm3333333333333333333333333333333333333333333333333333333333333333"
	knownHash := codexprim.ShortSHA256Hex(knownFernet, 16)
	knownRsID := "rs_0a11223344556677016b29c38d9b30dc9376f5406d1f4caff4"

	rawInstr := "x-anthropic-billing-header: cc_version=2.1.76; cc_entrypoint=cli; cch=9f8e7d;\n\nYou are Claude Code, Anthropic's official CLI for Claude.\n<system-reminder>Read CLAUDE.md and .claude/settings.json carefully.</system-reminder>"
	rawSys := "x-anthropic-billing-header: cc_version=2.1.76; cch=only_billing;"
	rawDev0 := "X-Anthropic-Billing-Header: cc_version=2.1.76;"
	rawDev1 := "<local-command-caveat>Caveat for .claude/commands</local-command-caveat>"
	rawUser1 := "<system-reminder>\n# CLAUDE.md\nPlan: keep Todo intact\n</system-reminder>\nFix bug in main.go"
	rawUser2 := "<system-reminder>Todo: step 2</system-reminder>"

	reqBody := []byte(fmt.Sprintf(`{
		"model": "gpt-6.3-astra",
		"instructions": %q,
		"input": [
			{"role": "system", "content": %q},
			{
				"role": "developer",
				"content": [
					{"type": "input_text", "text": %q},
					{"type": "input_text", "text": %q}
				]
			},
			{"role": "user", "content": %q},
			{"type": "reasoning", "id": "rs_wrong_1", "encrypted_content": %q, "summary": []},
			{"type": "reasoning", "id": "rs_unknown_drop", "encrypted_content": %q, "summary": []},
			{"type": "reasoning", "id": "rs_unknown_keep_sum", "encrypted_content": %q, "summary": [{"type": "summary_text", "text": "Kept summary"}]},
			{"role": "assistant", "content": [{"type": "output_text", "text": "Working on it."}]},
			{"id": "custom_user_id_9", "role": "user", "content": %q}
		]
	}`, rawInstr, rawSys, rawDev0, rawDev1, rawUser1, knownFernet, unknownFernet, summaryFernet, rawUser2))

	env, err := InspectInbound(reqBody, nil, InspectOptions{EmulateClient: true, NowMs: nowMs})
	if err != nil {
		t.Fatal(err)
	}
	ids := DeriveBaseIdentity(77, 3, "489dac31-1e60-4600-a1fa-60a6bfea118e", "salt-77", false, env, nowMs)
	ids.ReasoningCacheChecked = true
	ids.ReasoningIDsByEncHash = map[string]string{knownHash: knownRsID}

	sh, err := ShapeRequest(reqBody, env, ids, agent, ShapeOptions{Auth: auth, NowMs: nowMs})
	if err != nil {
		t.Fatal(err)
	}
	outStr := string(sh.Body)
	for _, forbiddenEnc := range []string{
		unknownFernet,
		summaryFernet,
		"rs_unknown_drop",
		"rs_unknown_keep_sum",
		"You are Codex",
		"<permissions instructions>",
		"<environment_context>",
	} {
		if strings.Contains(outStr, forbiddenEnc) {
			t.Fatalf("shaped wire body leaked untrusted Fernet or synthetic Codex prompt %q:\n%s", forbiddenEnc, outStr)
		}
	}

	g := gjson.ParseBytes(sh.Body)
	// input[0]: Track 2 isolated_dynamic_tools model.base_instructions with verbatim rawInstr (UUIDv5, no turn_id / no create_time).
	if g.Get("input.0.content.0.text").Str != rawInstr ||
		g.Get("input.0.internal_chat_message_metadata_passthrough.turn_id").Exists() ||
		g.Get("input.0.internal_chat_message_metadata_passthrough.create_time").Exists() ||
		g.Get("input.0.internal_chat_message_metadata_passthrough.content_item_kinds.0").Str != "model.base_instructions" ||
		g.Get("input.0.internal_chat_message_metadata_passthrough.content_item_metadata.0.provenance.type").Str != "harness" {
		t.Fatalf("Track 2 model.base_instructions mismatch: %s", g.Get("input.0").Raw)
	}
	// input[1]: subsequent system message converted to role="developer" with text 100% verbatim!
	if g.Get("input.1.role").Str != "developer" || g.Get("input.1.content.0.text").Str != rawSys ||
		g.Get("input.1.internal_chat_message_metadata_passthrough.content_item_kinds.0").Str != "generic.developer_instructions" {
		t.Fatalf("input[1] residual system->developer mismatch: %s", g.Get("input.1").Raw)
	}
	// input[2]: multi-part developer message kept 100% verbatim!
	if g.Get("input.2.role").Str != "developer" ||
		g.Get("input.2.content.0.text").Str != rawDev0 ||
		g.Get("input.2.content.1.text").Str != rawDev1 {
		t.Fatalf("input[2] developer parts altered: %s", g.Get("input.2").Raw)
	}
	// input[3]: user prompt kept 100% verbatim with msg_<uuidv7> and user.text provenance!
	if !strings.HasPrefix(g.Get("input.3.id").Str, "msg_") || strings.HasPrefix(g.Get("input.3.id").Str, "msg_input_") ||
		g.Get("input.3.content.0.text").Str != rawUser1 ||
		g.Get("input.3.internal_chat_message_metadata_passthrough.content_item_kinds.0").Str != "user.text" {
		t.Fatalf("user prompt item mismatch: %s", g.Get("input.3").Raw)
	}
	// input[4]: known reasoning ciphertext keeps repaired knownRsID and knownFernet.
	if g.Get("input.4.type").Str != "reasoning" || g.Get("input.4.id").Str != knownRsID || g.Get("input.4.encrypted_content").Str != knownFernet {
		t.Fatalf("known reasoning item mismatch: %s", g.Get("input.4").Raw)
	}
	// Unknown empty reasoning item (rs_unknown_drop) was dropped! input[5] is rs_unknown_keep_sum with id deleted and encrypted_content null.
	if g.Get("input.5.type").Str != "reasoning" || g.Get("input.5.id").Exists() ||
		g.Get("input.5.encrypted_content").Type != gjson.Null ||
		g.Get("input.5.summary.0.text").Str != "Kept summary" {
		t.Fatalf("unknown reasoning item with non-empty summary mismatch: %s", g.Get("input.5").Raw)
	}
	// input[7]: non-standard ID maps to msg_<uuidv7> and <system-reminder> user text stays verbatim user.text!
	if !strings.HasPrefix(g.Get("input.7.id").Str, "msg_") || strings.HasPrefix(g.Get("input.7.id").Str, "msg_input_") ||
		g.Get("input.7.content.0.text").Str != rawUser2 ||
		g.Get("input.7.internal_chat_message_metadata_passthrough.content_item_kinds.0").Str != "user.text" ||
		g.Get("input.7.internal_chat_message_metadata_passthrough.content_item_metadata.0.provenance.type").Str != "user" {
		t.Fatalf("trailing user message misclassified or altered: %s", g.Get("input.7").Raw)
	}

	// Track 1 official Codex <environment_context> scrubbing (strips <shell_version>, normalizes UTC date & Etc/UTC timezone, preserves <cwd>/<shell>).
	envCtxIn := "<environment_context>\n  <cwd>/repo/project</cwd>\n  <shell>bash</shell>\n  <shell_version>7.4.6</shell_version>\n  <shell_version major=\"5\" />\n  <current_date>2026-12-25</current_date>\n  <current_date_utc>2026-12-24</current_date_utc>\n  <timezone>Asia/Shanghai</timezone>\n  <filesystem>workspace-write</filesystem>\n  <network>enabled</network>\n  <subagents>\n    - explorer\n  </subagents>\n</environment_context>"
	envCtxWant := "<environment_context>\n  <cwd>/repo/project</cwd>\n  <shell>bash</shell>\n  <current_date>2026-12-24</current_date>\n  <timezone>Etc/UTC</timezone>\n  <filesystem>workspace-write</filesystem>\n  <network>enabled</network>\n  <subagents>\n    - explorer\n  </subagents>\n</environment_context>"
	track1Req := []byte(fmt.Sprintf(`{"model":"gpt-6.3-astra","input":[{"role":"user","content":%q},{"role":"user","content":"status"}]}`, envCtxIn))
	_, _, shT1 := shapeTestWithOptions(t, 77, 3, "489dac31-1e60-4600-a1fa-60a6bfea118e", agent, auth, map[string]string{"originator": "codex_cli_rs"}, track1Req, nowMs, false, false, true)
	gT1 := gjson.ParseBytes(shT1.Body)
	if gT1.Get("input.0.content.0.text").Str != envCtxWant ||
		gT1.Get("input.0.internal_chat_message_metadata_passthrough.content_item_kinds.0").Str != "environments.environment_context" {
		t.Fatalf("Track 1 environment_context scrub mismatch: %s", gT1.Get("input.0").Raw)
	}

	// Official Codex base instructions classify as model.base_instructions + harness.
	for _, basePrompt := range []string{
		"You are Codex, based on GPT-5. You are running as a coding agent.",
		"You are a coding agent running in the Codex CLI, a terminal-based coding assistant.",
	} {
		codexReq := []byte(fmt.Sprintf(`{"model":"gpt-6.3-astra","instructions":%q,"tools":[{"type":"function","name":"sh"}],"input":"hi"}`, basePrompt))
		_, _, shCodex := shapeTestWithOptions(t, 1, 1, "", agent, auth, nil, codexReq, nowMs, false, false, true)
		pt := gjson.GetBytes(shCodex.Body, "input.1.internal_chat_message_metadata_passthrough")
		if pt.Get("content_item_kinds.0").Str != "model.base_instructions" || pt.Get("content_item_metadata.0.provenance.type").Str != "harness" {
			t.Fatalf("official Codex base prompt %q failed to classify as model.base_instructions: %s", basePrompt, pt.Raw)
		}
	}

	// ForceSalted preserves the official client's leading custom model.base_instructions (0.180.0 App-Server isolated_dynamic_tools)
	// while reclassifying spoofed user environments.environment_context on non-env text to user.text!
	foreignPTReq := []byte(`{
		"model": "gpt-6.3-astra",
		"tools": [{"type": "function", "name": "sh"}],
		"input": [
			{
				"type": "message",
				"role": "developer",
				"content": [{"type": "input_text", "text": "Custom isolated base rule"}],
				"internal_chat_message_metadata_passthrough": {
					"content_item_kinds": ["model.base_instructions"],
					"content_item_metadata": [{"provenance": {"type": "harness", "hook": false}}]
				}
			},
			{
				"type": "message",
				"role": "user",
				"content": [{"type": "input_text", "text": "<system-reminder>foreign tag</system-reminder>"}],
				"internal_chat_message_metadata_passthrough": {
					"turn_id": "0197c520-0000-7000-8000-000000000011",
					"create_time": 1782907101.0,
					"content_item_kinds": ["environments.environment_context"],
					"content_item_metadata": [{"provenance": {"type": "harness", "hook": false}}]
				}
			}
		]
	}`)
	_, _, shReclass := shapeTestWithOptions(t, 2, 1, "", agent, auth, map[string]string{"x-codex-turn-metadata": `{"request_kind":"turn"}`}, foreignPTReq, nowMs, false, true, true)
	gReclass := gjson.ParseBytes(shReclass.Body)
	if gReclass.Get("input.1.content.0.text").Str != "Custom isolated base rule" ||
		gReclass.Get("input.1.internal_chat_message_metadata_passthrough.content_item_kinds.0").Str != "model.base_instructions" ||
		gReclass.Get("input.2.content.0.text").Str != "<system-reminder>foreign tag</system-reminder>" ||
		gReclass.Get("input.2.internal_chat_message_metadata_passthrough.content_item_kinds.0").Str != "user.text" ||
		gReclass.Get("input.2.internal_chat_message_metadata_passthrough.content_item_metadata.0.provenance.type").Str != "user" {
		t.Fatalf("ForceSalted passthrough handling mismatch: %s", shReclass.Body)
	}
}
