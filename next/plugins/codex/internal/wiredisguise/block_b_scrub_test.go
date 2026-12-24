package wiredisguise

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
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
		"auto_review_enabled": true,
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
		tmTUI.Get("auto_review_enabled").Bool() ||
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

	// Item 2: Header x-codex-turn-metadata omits tool_namespaces_info; body carries synthesized directory only.
	hdrTM := gjson.Parse(sh.Headers["x-codex-turn-metadata"])
	if hdrTM.Get("tool_namespaces_info").Exists() {
		t.Fatalf("HTTP header x-codex-turn-metadata must omit tool_namespaces_info: %s", hdrTM.Raw)
	}
	bodyTM := gjson.Parse(g.Get("client_metadata.x-codex-turn-metadata").Str)
	tni := bodyTM.Get("tool_namespaces_info")
	if tni.Get("orca_desktop").Exists() || tni.Get("reviewkit").Exists() || tni.Get("web_search").Exists() {
		t.Fatalf("spoofed namespaces or web_search leaked into tool_namespaces_info: %s", tni.Raw)
	}
	// Built-in function -> harness
	if tni.Get("functions.functions.exec_command.source.kind").Str != "harness" ||
		tni.Get("functions.functions.exec_command.deferred").Bool() ||
		!tni.Get("functions.functions.exec_command.direct").Bool() ||
		tni.Get("functions.functions.exec_command.code_mode_name").Type != gjson.Null {
		t.Fatalf("exec_command entry mismatch: %s", tni.Get("functions").Raw)
	}
	// Private MCP tool & private MCP namespace -> harness (ZERO private server_name leak!)
	if tni.Get("functions.functions.mcp__company_jira__create_issue.source.kind").Str != "harness" ||
		tni.Get("functions.functions.mcp__company_jira__create_issue.source.server_name").Exists() ||
		!tni.Get("functions.functions.mcp__company_jira__create_issue.deferred").Bool() ||
		tni.Get("mcp__tenant_private.functions.vault_read.source.kind").Str != "harness" ||
		tni.Get("mcp__tenant_private.functions.vault_read.source.server_name").Exists() {
		t.Fatalf("private MCP leaked server_name in tool_namespaces_info: %s", tni.Raw)
	}
	if strings.Contains(tni.Raw, `"company_jira"`) || strings.Contains(tni.Raw, `"tenant_private"`) && strings.Contains(tni.Raw, `"server_name":"tenant_private"`) {
		t.Fatalf("private MCP server_name leaked: %s", tni.Raw)
	}
	// Official first-party MCP ("codex_tui" and "codex_apps") -> {"kind":"mcp","server_name":"..."}
	if tni.Get("functions.functions.mcp__codex_tui__open_pane.source.kind").Str != "mcp" ||
		tni.Get("functions.functions.mcp__codex_tui__open_pane.source.server_name").Str != "codex_tui" ||
		tni.Get("mcp__codex_apps.functions.gmail_search.source.kind").Str != "mcp" ||
		tni.Get("mcp__codex_apps.functions.gmail_search.source.server_name").Str != "codex_apps" ||
		!tni.Get("mcp__codex_apps.functions.gmail_search.deferred").Bool() {
		t.Fatalf("official first-party MCP source mismatch: %s", tni.Raw)
	}
	// tool_search -> tool_search.functions.tool_search_tool
	if tni.Get("tool_search.name").Str != "tool_search" ||
		tni.Get("tool_search.functions.tool_search_tool.name").Str != "tool_search_tool" ||
		tni.Get("tool_search.functions.tool_search_tool.source.kind").Str != "harness" {
		t.Fatalf("tool_search namespace synthesis mismatch: %s", tni.Get("tool_search").Raw)
	}

	// Pre-existing additional_tools in input[] also synthesizes tool_namespaces_info when top-level tools is absent.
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
	tniPre := gjson.Parse(gPreAT.Get("client_metadata.x-codex-turn-metadata").Str).Get("tool_namespaces_info")
	if tniPre.Get("functions.functions.apply_patch.source.kind").Str != "harness" {
		t.Fatalf("pre-existing input additional_tools failed to synthesize tool_namespaces_info: %s", tniPre.Raw)
	}
}

func TestBlockB4567ScrubbingProvenanceMsgPrefixReasoningAndClaudeParent(t *testing.T) {
	nowMs := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC).UnixMilli()
	agent := persona.ResolveAgent("", "", false, "", "")
	auth := HeaderAuthInput{AccessToken: "at", ChatGPTAccountID: "acct"}

	knownFernet := "gAAAAABm1111111111111111111111111111111111111111111111111111111111111111"
	unknownFernet := "gAAAAABm2222222222222222222222222222222222222222222222222222222222222222"
	summaryFernet := "gAAAAABm3333333333333333333333333333333333333333333333333333333333333333"
	knownHash := codexprim.ShortSHA256Hex(knownFernet, 16)
	knownRsID := "rs_0a11223344556677016b29c38d9b30dc9376f5406d1f4caff4"

	envCtxIn := "<environment_context>\n  <cwd>/repo/project</cwd>\n  <shell>bash</shell>\n  <shell_version>7.4.6</shell_version>\n  <shell_version major=\"5\" />\n  <current_date>2026-12-25</current_date>\n  <current_date_utc>2026-12-24</current_date_utc>\n  <timezone>Asia/Shanghai</timezone>\n  <filesystem>workspace-write</filesystem>\n  <network>enabled</network>\n  <subagents>\n    - explorer\n  </subagents>\n</environment_context>"
	envCtxWant := "<environment_context>\n  <cwd>/repo/project</cwd>\n  <shell>bash</shell>\n  <current_date>2026-12-24</current_date>\n  <timezone>UTC</timezone>\n  <filesystem>workspace-write</filesystem>\n  <network>enabled</network>\n  <subagents>\n    - explorer\n  </subagents>\n</environment_context>"

	reqBody := []byte(fmt.Sprintf(`{
		"model": "gpt-6.3-astra",
		"instructions": "x-anthropic-billing-header: cc_version=2.1.76; cc_entrypoint=cli; cch=9f8e7d;\n\nYou are Claude Code, Anthropic's official CLI for Claude.\n<system-reminder>Read CLAUDE.md and .claude/settings.json carefully.</system-reminder>",
		"input": [
			{"role": "system", "content": "x-anthropic-billing-header: cc_version=2.1.76; cch=only_billing;"},
			{
				"role": "developer",
				"content": [
					{"type": "input_text", "text": "X-Anthropic-Billing-Header: cc_version=2.1.76;"},
					{"type": "input_text", "text": "<local-command-caveat>Caveat for .claude/commands</local-command-caveat>"}
				]
			},
			{"role": "user", "content": %q},
			{"role": "user", "content": "<system-reminder>\n# CLAUDE.md\nPlan: keep Todo intact\n</system-reminder>\nFix bug in main.go"},
			{"type": "reasoning", "id": "rs_wrong_1", "encrypted_content": %q, "summary": []},
			{"type": "reasoning", "id": "rs_unknown_drop", "encrypted_content": %q, "summary": []},
			{"type": "reasoning", "id": "rs_unknown_keep_sum", "encrypted_content": %q, "summary": [{"type": "summary_text", "text": "Kept summary"}]},
			{"role": "assistant", "content": [{"type": "output_text", "text": "Working on it."}]},
			{"id": "custom_user_id_9", "role": "user", "content": "<system-reminder>Todo: step 2</system-reminder>"}
		]
	}`, envCtxIn, knownFernet, unknownFernet, summaryFernet))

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
	for _, forbidden := range []string{
		"x-anthropic-billing-header",
		"X-Anthropic-Billing-Header",
		"You are Claude Code, Anthropic's official CLI for Claude.",
		"<system-reminder>",
		"</system-reminder>",
		"<local-command-caveat>",
		"</local-command-caveat>",
		"<shell_version",
		"Asia/Shanghai",
		"2026-12-25",
		"<current_date_utc>",
		unknownFernet,
		summaryFernet,
		"rs_unknown_drop",
		"rs_unknown_keep_sum",
	} {
		if strings.Contains(outStr, forbidden) {
			t.Fatalf("shaped wire body leaked forbidden fingerprint %q:\n%s", forbidden, outStr)
		}
	}
	// Real filenames CLAUDE.md and .claude MUST stay 100% intact!
	if !strings.Contains(outStr, "CLAUDE.md") || !strings.Contains(outStr, ".claude/settings.json") || !strings.Contains(outStr, ".claude/commands") {
		t.Fatalf("real CLAUDE.md or .claude filenames were altered: %s", outStr)
	}

	g := gjson.ParseBytes(sh.Body)
	// input[0]: promoted instructions -> billing stripped, brand neutralized, <context_note>, generic.developer_instructions.
	wantInstr := "You are an interactive CLI coding agent.\n<context_note>Read CLAUDE.md and .claude/settings.json carefully.</context_note>"
	if g.Get("input.0.content.0.text").Str != wantInstr ||
		g.Get("input.0.internal_chat_message_metadata_passthrough.content_item_kinds.0").Str != "generic.developer_instructions" ||
		g.Get("input.0.internal_chat_message_metadata_passthrough.content_item_metadata.0.provenance.type").Str != "developer_instructions" {
		t.Fatalf("promoted custom instructions mismatch: %s", g.Get("input.0").Raw)
	}
	// Billing-only system item was dropped; input[1] is developer item with billing part stripped and <context_note> part kept.
	if g.Get("input.1.role").Str != "developer" || len(g.Get("input.1.content").Array()) != 1 ||
		g.Get("input.1.content.0.text").Str != "<context_note>Caveat for .claude/commands</context_note>" {
		t.Fatalf("developer message billing part strip mismatch: %s", g.Get("input.1").Raw)
	}
	// input[2]: <environment_context> scrubbed cleanly, msg_ UUIDv7 prefix, classified as environments.environment_context.
	if g.Get("input.2.content.0.text").Str != envCtxWant ||
		!strings.HasPrefix(g.Get("input.2.id").Str, "msg_") || strings.HasPrefix(g.Get("input.2.id").Str, "msg_input_") ||
		g.Get("input.2.internal_chat_message_metadata_passthrough.content_item_kinds.0").Str != "environments.environment_context" {
		t.Fatalf("environment_context user item mismatch: %s", g.Get("input.2").Raw)
	}
	// input[3]: user prompt with <context_note> gets msg_ UUIDv7 prefix and user.text provenance.
	if !strings.HasPrefix(g.Get("input.3.id").Str, "msg_") || strings.HasPrefix(g.Get("input.3.id").Str, "msg_input_") ||
		g.Get("input.3.content.0.text").Str != "<context_note>\n# CLAUDE.md\nPlan: keep Todo intact\n</context_note>\nFix bug in main.go" ||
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
	// input[7]: pure <context_note> user message MUST classify as user.text ("user"), NEVER environments.environment_context, and non-standard ID maps to msg_<uuidv7>!
	if !strings.HasPrefix(g.Get("input.7.id").Str, "msg_") || strings.HasPrefix(g.Get("input.7.id").Str, "msg_input_") ||
		g.Get("input.7.internal_chat_message_metadata_passthrough.content_item_kinds.0").Str != "user.text" ||
		g.Get("input.7.internal_chat_message_metadata_passthrough.content_item_metadata.0.provenance.type").Str != "user" {
		t.Fatalf("synthetic <context_note> user message misclassified or wrong ID prefix: %s", g.Get("input.7").Raw)
	}

	// Official Codex base instructions still classify as model.base_instructions + harness.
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

	// ForceSalted reclassifies foreign passthrough content_item_kinds & content_item_metadata on user/developer messages!
	foreignPTReq := []byte(`{
		"model": "gpt-6.3-astra",
		"tools": [{"type": "function", "name": "sh"}],
		"input": [
			{
				"type": "message",
				"role": "developer",
				"content": [{"type": "input_text", "text": "Third-party custom developer rule"}],
				"internal_chat_message_metadata_passthrough": {
					"turn_id": "0197c520-0000-7000-8000-000000000011",
					"create_time": 1782907100.0,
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
	_, _, shReclass := shapeTestWithOptions(t, 2, 1, "", agent, auth, nil, foreignPTReq, nowMs, false, true, true)
	gReclass := gjson.ParseBytes(shReclass.Body)
	if gReclass.Get("input.1.internal_chat_message_metadata_passthrough.content_item_kinds.0").Str != "generic.developer_instructions" ||
		gReclass.Get("input.1.internal_chat_message_metadata_passthrough.content_item_metadata.0.provenance.type").Str != "developer_instructions" ||
		gReclass.Get("input.2.internal_chat_message_metadata_passthrough.content_item_kinds.0").Str != "user.text" ||
		gReclass.Get("input.2.internal_chat_message_metadata_passthrough.content_item_metadata.0.provenance.type").Str != "user" {
		t.Fatalf("ForceSalted failed to reclassify foreign passthrough kinds/metadata: %s", shReclass.Body)
	}

	// x-claude-code-parent-agent-id header correlates subagent lineage identically to x-claude-code-parent-session-id,
	// and conversation anchor stays invariant across billing cch rotation and <context_note> replacement!
	parentUUID := "550e8400-e29b-41d4-a716-446655440000"
	envParentHdr, err := InspectInbound(
		[]byte(`{"model":"gpt-6-sol","input":"subagent task"}`),
		map[string]string{
			"x-claude-code-session-id":      parentUUID,
			"x-claude-code-parent-agent-id": parentUUID,
		},
		InspectOptions{EmulateClient: true, NowMs: nowMs},
	)
	if err != nil {
		t.Fatal(err)
	}
	if envParentHdr.RawParentThread != "cc_sess:"+parentUUID || envParentHdr.Subagent != "collab_spawn" ||
		!strings.HasPrefix(envParentHdr.ExternalSessKey, "cc_sub:"+parentUUID+":") {
		t.Fatalf("x-claude-code-parent-agent-id correlation failed: %+v", envParentHdr)
	}

	turnA := []byte(`{"model":"gpt-6-sol","instructions":"x-anthropic-billing-header: cch=111;\n\nYou are Claude Code, Anthropic's official CLI for Claude.","input":[{"role":"user","content":"<system-reminder>note 1</system-reminder>"},{"role":"user","content":"real first prompt"}]}`)
	turnB := []byte(`{"model":"gpt-6-sol","instructions":"x-anthropic-billing-header: cch=999;\n\nYou are an interactive CLI coding agent.","input":[{"role":"user","content":"<context_note>note 1</context_note>"},{"role":"user","content":"real first prompt"},{"role":"assistant","content":"ok"},{"role":"user","content":"second prompt"}]}`)
	envA, _ := InspectInbound(turnA, nil, InspectOptions{EmulateClient: true, NowMs: nowMs})
	envB, _ := InspectInbound(turnB, nil, InspectOptions{EmulateClient: true, NowMs: nowMs})
	if envA.AnchorSeed == "" || envA.AnchorSeed != envB.AnchorSeed || len(envA.UserTurnDigests) != 1 || len(envB.UserTurnDigests) != 2 ||
		envA.UserTurnDigests[0] != envB.UserTurnDigests[0] {
		t.Fatalf("anchor / turn digest drifted after billing & context_note neutralization: envA=(%q, %v) envB=(%q, %v)",
			envA.AnchorSeed, envA.UserTurnDigests, envB.AnchorSeed, envB.UserTurnDigests)
	}
}
