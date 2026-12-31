package wiredisguise

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
)

func locateCodexRSSourceRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd failed: %v", err)
	}
	dir := wd
	for range 12 {
		cand := filepath.Join(dir, "third_party", "openai-codex", "codex-rs")
		if st, err := os.Stat(filepath.Join(cand, "core", "src", "responses_metadata.rs")); err == nil && !st.IsDir() {
			return cand
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	t.Skipf("third_party/openai-codex/codex-rs checkout not present in archive/CI walking up from %s", wd)
	return ""
}

func extractRustBlock(t *testing.T, src, headerPrefix string) string {
	t.Helper()
	idx := strings.Index(src, headerPrefix)
	if idx < 0 {
		t.Fatalf("could not find %q in Rust source", headerPrefix)
	}
	open := strings.IndexByte(src[idx:], '{')
	if open < 0 {
		t.Fatalf("could not find opening '{' after %q", headerPrefix)
	}
	start := idx + open + 1
	depth := 1
	for i := start; i < len(src); i++ {
		switch src[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return src[start:i]
			}
		}
	}
	t.Fatalf("unclosed brace block for %q", headerPrefix)
	return ""
}

var (
	rustStructFieldRE = regexp.MustCompile(`^(?:pub(?:\([^)]*\))?\s+)?(?:r#)?([a-zA-Z0-9_]+)\s*:`)
	rustEnumVariantRE = regexp.MustCompile(`^([A-Z][a-zA-Z0-9]*)\b`)
)

func parseRustStructWireFields(t *testing.T, block string) []string {
	t.Helper()
	var fields []string
	skipNext, flattenNext, inAttr := false, false, false
	var attrBuf strings.Builder

	for rawLine := range strings.SplitSeq(block, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "//") {
			continue
		}
		if inAttr {
			attrBuf.WriteString(line)
			if strings.Contains(line, "]") {
				inAttr = false
				attr := attrBuf.String()
				if strings.Contains(attr, "serde(") {
					if strings.Contains(attr, "skip)") || strings.Contains(attr, "skip,") {
						skipNext = true
					}
					if strings.Contains(attr, "flatten") {
						flattenNext = true
					}
				}
				attrBuf.Reset()
			}
			continue
		}
		if strings.HasPrefix(line, "#[") {
			if strings.Contains(line, "]") {
				if strings.Contains(line, "serde(") {
					if strings.Contains(line, "skip)") || strings.Contains(line, "skip,") {
						skipNext = true
					}
					if strings.Contains(attrOrLine(line), "flatten") {
						flattenNext = true
					}
				}
			} else {
				inAttr = true
				attrBuf.Reset()
				attrBuf.WriteString(line)
			}
			continue
		}
		if m := rustStructFieldRE.FindStringSubmatch(line); len(m) == 2 {
			if !skipNext && !flattenNext {
				fields = append(fields, m[1])
			}
			skipNext, flattenNext = false, false
		}
	}
	return fields
}

func attrOrLine(s string) string { return s }

func pascalToSnake(s string) string {
	var sb strings.Builder
	for i, r := range s {
		if unicode.IsUpper(r) {
			if i > 0 {
				sb.WriteByte('_')
			}
			sb.WriteRune(unicode.ToLower(r))
		} else {
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

func parseRustEnumSnakeVariants(t *testing.T, block string) []string {
	t.Helper()
	var out []string
	for rawLine := range strings.SplitSeq(block, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "//") || strings.HasPrefix(line, "#[") {
			continue
		}
		if m := rustEnumVariantRE.FindStringSubmatch(line); len(m) == 2 {
			out = append(out, pascalToSnake(m[1]))
		}
	}
	return out
}

func shapeTestHTTP(
	t *testing.T,
	accountID, apiKeyID int64,
	installID string,
	agent persona.Agent,
	auth HeaderAuthInput,
	inboundHeaders map[string]string,
	rawBody []byte,
	nowMs int64,
) (map[string]string, []byte, BodyInfo) {
	t.Helper()
	env, err := InspectInbound(rawBody, inboundHeaders, InspectOptions{
		ApiKeyID:      apiKeyID,
		EmulateClient: true,
		NowMs:         nowMs,
	})
	if err != nil {
		t.Fatalf("InspectInbound: %v", err)
	}
	sb, expSB := SandboxForUserAgent(agent.UserAgent)
	ids := DeriveBaseIdentity(accountID, apiKeyID, installID, sb, true, env, nowMs)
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
	return shaped.Headers, shaped.Body, shaped.BodyInfo
}

func TestOfficialCodexRSSourceWireParity(t *testing.T) {
	codexRS := locateCodexRSSourceRoot(t)

	respMetaBytes, err := os.ReadFile(filepath.Join(codexRS, "core", "src", "responses_metadata.rs"))
	if err != nil {
		t.Fatalf("read responses_metadata.rs: %v", err)
	}
	respMetaSrc := string(respMetaBytes)

	// 1. CodexTurnMetadataPayload field order === turnMetadataFieldOrder.
	tmBlock := extractRustBlock(t, respMetaSrc, "struct CodexTurnMetadataPayload")
	gotTMFields := parseRustStructWireFields(t, tmBlock)
	if !slices.Equal(turnMetadataFieldOrder, gotTMFields) {
		t.Fatalf("turnMetadataFieldOrder mismatch vs codex-rs CodexTurnMetadataPayload:\ngot:  %v\nwant: %v",
			turnMetadataFieldOrder, gotTMFields)
	}

	// 2. CodexResponsesRequestKind 4-enum === request_kind whitelist.
	rkBlock := extractRustBlock(t, respMetaSrc, "enum CodexResponsesRequestKind")
	gotRK := parseRustEnumSnakeVariants(t, rkBlock)
	wantRK := []string{"turn", "prewarm", "compaction", "memory"}
	if !slices.Equal(gotRK, wantRK) {
		t.Fatalf("CodexResponsesRequestKind variants = %v, want %v", gotRK, wantRK)
	}
	for _, v := range gotRK {
		if got := NormalizeTurnRequestKind(v); got != v {
			t.Fatalf("NormalizeTurnRequestKind(%q) = %q, want %q", v, got, v)
		}
	}
	for _, nonEnum := range []string{"thread_title", "bogus", ""} {
		if got := NormalizeTurnRequestKind(nonEnum); got != "turn" {
			t.Fatalf("NormalizeTurnRequestKind(%q) = %q, want \"turn\"", nonEnum, got)
		}
	}

	// 3. HistoryInitialization 6-enum === history_initialization whitelist.
	histInitBytes, err := os.ReadFile(filepath.Join(codexRS, "history", "src", "initialization.rs"))
	if err != nil {
		t.Fatalf("read history/src/initialization.rs: %v", err)
	}
	hiBlock := extractRustBlock(t, string(histInitBytes), "pub enum HistoryInitialization")
	gotHI := parseRustEnumSnakeVariants(t, hiBlock)
	wantHI := []string{"new", "cleared", "cold_resume", "warm_fork", "cold_fork", "supplied_history"}
	if !slices.Equal(gotHI, wantHI) {
		t.Fatalf("HistoryInitialization variants = %v, want %v", gotHI, wantHI)
	}
	for _, v := range gotHI {
		if norm, ok := NormalizeHistoryInitialization(v); !ok || norm != v {
			t.Fatalf("NormalizeHistoryInitialization(%q) = (%q, %v), want (%q, true)", v, norm, ok, v)
		}
	}
	if norm, ok := NormalizeHistoryInitialization("resumed"); !ok || norm != "cold_resume" {
		t.Fatalf("legacy resumed mapped to (%q, %v), want (\"cold_resume\", true)", norm, ok)
	}
	if norm, ok := NormalizeHistoryInitialization("forked"); !ok || norm != "warm_fork" {
		t.Fatalf("legacy forked mapped to (%q, %v), want (\"warm_fork\", true)", norm, ok)
	}

	// 4. ResponsesApiRequest === httpFieldOrder & ResponseCreateWsRequest === wsFieldOrder.
	commonBytes, err := os.ReadFile(filepath.Join(codexRS, "codex-api", "src", "common.rs"))
	if err != nil {
		t.Fatalf("read codex-api/src/common.rs: %v", err)
	}
	commonSrc := string(commonBytes)
	gotHTTPFields := parseRustStructWireFields(t, extractRustBlock(t, commonSrc, "pub struct ResponsesApiRequest"))
	if !slices.Equal(httpFieldOrder.keys, gotHTTPFields) {
		t.Fatalf("httpFieldOrder.keys mismatch:\ngot:  %v\nwant: %v", httpFieldOrder.keys, gotHTTPFields)
	}
	gotWSFields := append([]string{"type"}, parseRustStructWireFields(t, extractRustBlock(t, commonSrc, "pub struct ResponseCreateWsRequest"))...)
	if !slices.Equal(wsFieldOrder.keys, gotWSFields) {
		t.Fatalf("wsFieldOrder.keys mismatch:\ngot:  %v\nwant: %v", wsFieldOrder.keys, gotWSFields)
	}

	// 5. Context fragment ContentItemKind strings match codex-rs 0.179.0 (including [P2] F-8 4 new fragments).
	for _, tc := range []struct {
		relFile  string
		text     string
		wantKind string
		wantProv string
	}{
		{"core/src/context/current_time_reminder.rs", "<current_time_reminder>It is 2026-06-17 17:34:15 UTC.</current_time_reminder>", "current_time.reminder", "tool"},
		{"core/src/context/current_time_reminder.rs", "<current_time_unavailable>failed to read current time</current_time_unavailable>", "current_time.unavailable", "tool"},
		{"prompts/src/permissions_instructions.rs", "<permissions instructions>sandbox rules</permissions instructions>", "permissions.instructions", "harness"},
		{"core/src/context/world_state/collaboration_mode.rs", "<collaboration_mode>plan mode</collaboration_mode>", "collaboration_mode.instructions", "harness"},
		{"ext/skills/src/fragments.rs", "<skills_instructions>catalog</skills_instructions>", "skills.catalog", "skills"},
		{"ext/skills/src/fragments.rs", "<skill>selected skill</skill>", "skills.selected_skill_instructions", "skills"},
		{"core/src/context/subagent_notification.rs", "<subagent_notification>done</subagent_notification>", "multi_agent.subagent_notification", "harness"},
		{"core/src/context/user_shell_command.rs", "<user_shell_command>ls -la</user_shell_command>", "shell.user_command", "harness"},
	} {
		rawRS, err := os.ReadFile(filepath.Join(codexRS, filepath.FromSlash(tc.relFile)))
		if err != nil {
			t.Fatalf("read %s: %v", tc.relFile, err)
		}
		if !strings.Contains(string(rawRS), `ContentItemKind("`+tc.wantKind+`"`) {
			t.Fatalf("%s no longer contains ContentItemKind(%q)", tc.relFile, tc.wantKind)
		}
		kDev, metaDev := classifyDeveloperTextKindAndMeta(tc.text)
		if kDev != tc.wantKind || gjson.GetBytes(metaDev, "provenance.type").Str != tc.wantProv {
			t.Fatalf("classifyDeveloperTextKindAndMeta(%q) = (%q, %s), want (%q, %q)", tc.text, kDev, metaDev, tc.wantKind, tc.wantProv)
		}
	}

	// 6. All 15 models in models-manager/models.json match ModelProfileFor(slug).
	modelsJSONBytes, err := os.ReadFile(filepath.Join(codexRS, "models-manager", "models.json"))
	if err != nil {
		t.Fatalf("read models-manager/models.json: %v", err)
	}
	modelsArr := gjson.GetBytes(modelsJSONBytes, "models").Array()
	if len(modelsArr) != 15 {
		t.Fatalf("models-manager/models.json models count = %d, want 15", len(modelsArr))
	}
	for _, m := range modelsArr {
		slug := m.Get("slug").Str
		prof := ModelProfileFor(slug)
		if prof.DefaultReasoningEffort != m.Get("default_reasoning_level").Str {
			t.Fatalf("model %s DefaultReasoningEffort = %q, want %q", slug, prof.DefaultReasoningEffort, m.Get("default_reasoning_level").Str)
		}
		var wantLevels []string
		m.Get("supported_reasoning_levels").ForEach(func(_, lv gjson.Result) bool {
			wantLevels = append(wantLevels, lv.Get("effort").Str)
			return true
		})
		if gotLevels := prof.SupportedReasoningLevels(); !slices.Equal(gotLevels, wantLevels) {
			t.Fatalf("model %s SupportedReasoningLevels = %v, want %v", slug, gotLevels, wantLevels)
		}
		if prof.UseResponsesLite != m.Get("use_responses_lite").Bool() {
			t.Fatalf("model %s UseResponsesLite = %v", slug, prof.UseResponsesLite)
		}
		if prof.SupportsReasoningSummaries != m.Get("supports_reasoning_summaries").Bool() {
			t.Fatalf("model %s SupportsReasoningSummaries = %v", slug, prof.SupportsReasoningSummaries)
		}
		if prof.SupportsReasoningEffortUpdates != m.Get("supports_reasoning_effort_updates").Bool() {
			t.Fatalf("model %s SupportsReasoningEffortUpdates = %v", slug, prof.SupportsReasoningEffortUpdates)
		}
		var bundledTiers []string
		m.Get("service_tiers").ForEach(func(_, tier gjson.Result) bool {
			id := tier.Str
			if tier.IsObject() {
				id = tier.Get("id").Str
			}
			bundledTiers = append(bundledTiers, id)
			return true
		})
		// Nothing but the documented server catalog additions may differ, and an
		// addition the bundled catalog has caught up with must be removed.
		for _, tier := range serverCatalogTiers[slug] {
			if slices.Contains(bundledTiers, tier) {
				t.Fatalf("model %s: serverCatalogTiers repeats bundled tier %q", slug, tier)
			}
		}
		wantTiers := slices.Concat(bundledTiers, serverCatalogTiers[slug])
		if !slices.Equal(prof.ServiceTiers, wantTiers) {
			t.Fatalf("model %s ServiceTiers = %v, want %v", slug, prof.ServiceTiers, wantTiers)
		}
		if prof.DefaultVerbosity != m.Get("default_verbosity").Str || prof.SupportsVerbosity != m.Get("support_verbosity").Bool() {
			t.Fatalf("model %s verbosity mismatch: %+v", slug, prof)
		}
	}
}

func TestWireDisguiseEndToEndAndClaudeSubagentIsolation(t *testing.T) {
	nowMs := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC).UnixMilli()
	agentTUI := persona.ResolveAgent("", "", false, "", "")
	agentExec := persona.ResolveAgent("codex_cli_rs/0.179.0 (Ubuntu 24.4.0; x86_64) dumb", "codex_cli_rs", false, "", "")
	agentDesktop := persona.ResolveAgent("Codex Desktop/0.179.0 (Mac OS 15.3.0; arm64) Electron (Codex Desktop; 0.179.0)", "Codex Desktop", false, "", "")
	auth := HeaderAuthInput{AccessToken: "at-tui", ChatGPTAccountID: "acct-tui"}

	disguisedReq := []byte(`{
		"model": "gpt-6.3-astra",
		"instructions": "You are Claude Code, Anthropic's official CLI for Claude.",
		"tool_choice": {"type": "auto"},
		"tools": [
			{
				"type": "function",
				"name": "Bash",
				"parameters": {
					"$schema": "http://json-schema.org/draft-07/schema#",
					"type": "object",
					"properties": {
						"opts": {
							"$schema": "http://json-schema.org/draft-07/schema#",
							"type": "object"
						}
					}
				}
			}
		],
		"input": [
			{"role": "developer", "content": "You are Codex in historical context."},
			{"role": "developer", "content": "<permissions instructions>workspace-write</permissions instructions>"},
			{"role": "developer", "content": "<collaboration_mode>default</collaboration_mode>"},
			{"role": "developer", "content": "<current_time_reminder>It is 2026-07-01 12:00:00 UTC.</current_time_reminder>"},
			{
				"role": "user",
				"content": [
					{"type": "input_text", "text": "Inspect image", "prompt_cache_breakpoint": true},
					{"type": "input_image", "image_url": "https://example.com/x.png", "detail": "high", "prompt_cache_breakpoint": true}
				]
			},
			{"id": "lsh_valid_1", "type": "local_shell_call", "call_id": "call_legacy_99", "status": "completed", "action": {"type": "exec"}},
			{"type": "local_shell_call_output", "call_id": "call_legacy_99", "output": "done"},
			{"id": "fc_valid_1", "type": "function_call", "call_id": "toolu_01ClaudeCall", "name": "Bash", "arguments": "{}"},
			{
				"type": "function_call_output",
				"call_id": "toolu_01ClaudeCall",
				"output": [
					{"type": "input_image", "image_url": "https://example.com/tool.png", "detail": "original", "prompt_cache_breakpoint": "ephemeral"}
				]
			},
			{"role": "assistant", "content": "Checked.", "id": "msg_asst_easy"},
			{
				"id": "msg_input_0197c520-0000-7000-8000-000000000099",
				"type": "message",
				"role": "user",
				"content": [{"type": "input_text", "text": "Next step"}],
				"internal_chat_message_metadata_passthrough": {
					"turn_id": "0197c520-0000-7000-8000-000000000088",
					"create_time": 1782907200.0,
					"cell_id": "cell_abc",
					"content_item_kinds": ["user.text"],
					"content_item_metadata": [{"provenance": {"type": "user"}}],
					"executed_tool_calls": [{"name": "Bash", "arguments": "{}"}],
					"tool_calls_complete": true
				}
			}
		]
	}`)

	hdr1, out1, _ := shapeTestHTTP(t, 42, 7, "11111111-1111-4111-8111-111111111111", agentTUI, auth, nil, disguisedReq, nowMs)
	if hdr1["x-openai-internal-codex-responses-lite"] != "true" || hdr1["version"] != "0.180.0" {
		t.Fatalf("expected RLite and version=0.180.0 headers, got %v", hdr1)
	}
	if strings.Contains(string(out1), "$schema") || strings.Contains(string(out1), "prompt_cache_breakpoint") ||
		strings.Contains(string(out1), "toolu_01ClaudeCall") || strings.Contains(string(out1), "call_legacy_99") {
		t.Fatalf("leaked disguised protocol fingerprint: %s", out1)
	}
	g1 := gjson.ParseBytes(out1)
	if g1.Get("tool_choice").Str != "auto" || g1.Get("stream_options.reasoning_summary_delivery").Str != "sequential_cutoff" {
		t.Fatalf("expected tool_choice=auto and stream_options sequential_cutoff: %s", out1)
	}
	if g1.Get("input.1.content.0.text").Str != "You are Claude Code, Anthropic's official CLI for Claude." {
		t.Fatalf("promoted instructions text unexpectedly altered: %q", g1.Get("input.1.content.0.text").Str)
	}
	if _, ver, ok := codexprim.ParseUUIDBytes(strings.TrimPrefix(g1.Get("input.1.id").Str, "msg_")); !ok || ver != 7 {
		t.Fatalf("promoted custom instructions id = %q, want msg_<uuidv7>", g1.Get("input.1.id").Str)
	}
	ptBase := g1.Get("input.1.internal_chat_message_metadata_passthrough")
	if !ptBase.Get("turn_id").Exists() || !ptBase.Get("create_time").Exists() ||
		ptBase.Get("content_item_kinds.0").Str != "generic.developer_instructions" ||
		ptBase.Get("content_item_metadata.0.provenance.type").Str != "developer_instructions" {
		t.Fatalf("non-Codex custom instructions passthrough mismatch: %s", ptBase.Raw)
	}
	if _, ver, ok := codexprim.ParseUUIDBytes(strings.TrimPrefix(g1.Get("input.2.id").Str, "msg_")); !ok || ver != 7 {
		t.Fatalf("historical developer item id = %q, want msg_<uuidv7>", g1.Get("input.2.id").Str)
	}
	if g1.Get("input.6.content.1.detail").Exists() || g1.Get("input.10.output.0.detail").Exists() {
		t.Fatalf("RLite must strip input_image.detail")
	}
	mappedLshCID := g1.Get("input.7.call_id").Str
	mappedFnCID := g1.Get("input.9.call_id").Str
	if !strings.HasPrefix(mappedLshCID, "call_") || len(mappedLshCID) != 29 || mappedLshCID != g1.Get("input.8.call_id").Str ||
		!strings.HasPrefix(mappedFnCID, "call_") || len(mappedFnCID) != 29 || mappedFnCID != g1.Get("input.10.call_id").Str {
		t.Fatalf("paired call_id mapping mismatch")
	}
	for _, arrIdx := range []string{"input.0", "input.1", "input.2", "input.6", "input.12"} {
		arrItemKeys := topLevelJSONKeys(t, []byte(g1.Get(arrIdx).Raw))
		if len(arrItemKeys) < 2 || arrItemKeys[0] != "type" || arrItemKeys[1] != "id" {
			t.Fatalf("[F-6] %s must emit [type, id, ...] outer key order, got %v (%s)", arrIdx, arrItemKeys, g1.Get(arrIdx).Raw)
		}
	}
	pt7 := g1.Get("input.12.internal_chat_message_metadata_passthrough")
	for _, key := range []string{"turn_id", "create_time", "cell_id", "content_item_kinds", "content_item_metadata", "executed_tool_calls", "tool_calls_complete"} {
		if !pt7.Get(key).Exists() {
			t.Fatalf("7-key passthrough dropped %q: %s", key, pt7.Raw)
		}
	}

	// Persona-aware turn_trigger & workspace_kind.
	hExec, _, _ := shapeTestHTTP(t, 43, 7, "22222222-2222-4222-8222-222222222222", agentExec, auth, nil, []byte(`{"model":"gpt-6-sol","input":"run"}`), nowMs)
	tmExec := gjson.Parse(hExec["x-codex-turn-metadata"])
	if tmExec.Get("turn_trigger").Str != "exec" || tmExec.Get("workspace_kind").Exists() {
		t.Fatalf("codex_cli_rs persona mismatch: %s", tmExec.Raw)
	}
	hDesk, _, _ := shapeTestHTTP(t, 44, 7, "33333333-3333-4333-8333-333333333333", agentDesktop, auth, nil,
		[]byte(`{"model":"gpt-6-sol","input":"run","client_metadata":{"x-codex-turn-metadata":"{\"request_kind\":\"turn\",\"history_initialization\":\"resumed\",\"guardian_recorded_items\":false,\"history_ingest_requested\":false}"}}`), nowMs)
	tmDesk := gjson.Parse(hDesk["x-codex-turn-metadata"])
	if tmDesk.Get("request_kind").Str != "turn" || tmDesk.Get("thread_source").Str != "user" ||
		tmDesk.Get("history_initialization").Str != "cold_resume" || tmDesk.Get("sandbox").Str != "seatbelt" ||
		tmDesk.Get("workspace_kind").Str != "projectless" {
		t.Fatalf("Desktop normalization mismatch: %s", tmDesk.Raw)
	}
	hTitle, _, _ := shapeTestHTTP(t, 44, 7, "33333333-3333-4333-8333-333333333333", agentDesktop, auth, nil,
		[]byte(`{"model":"gpt-6-sol","input":"run","client_metadata":{"x-codex-turn-metadata":"{\"request_kind\":\"thread_title\",\"history_initialization\":\"resumed\",\"guardian_recorded_items\":false,\"history_ingest_requested\":false}"}}`), nowMs)
	if hTitle["x-codex-turn-metadata"] != `{"thread_source":"thread_title"}` {
		t.Fatalf("thread_title minimal metadata mismatch: %s", hTitle["x-codex-turn-metadata"])
	}

	// ApplyResolvedLineage aligns prompt_cache_key, MinWindowNumber, and LockedHistoryInit.
	baseIDs := TurnIdentity{
		TurnSaltingSpec: TurnSaltingSpec{
			Salt:     "test-salt",
			ApiKeyID: 1,
			NowMs:    nowMs,
		},
		TurnLineageSpec: TurnLineageSpec{
			ThreadID:        "0197c520-0000-7000-8000-000000000001",
			SessionID:       "0197c520-0000-7000-8000-000000000001",
			HeaderSessionID: "0197c520-0000-7000-8000-000000000001",
			PromptCacheKey:  "0197c520-0000-7000-8000-999999999999",
			WindowNumber:    0,
			WindowID:        "0197c520-0000-7000-8000-000000000001:0",
			ContextWindowID: "0197c520-0000-7000-8000-000000000002",
		},
	}
	pooledSlot := "0197c520-0000-7000-8000-0000000000aa"
	overridden := ApplyResolvedLineage(baseIDs, LineageOverride{
		ThreadID:          pooledSlot,
		SessionID:         pooledSlot,
		MinWindowNumber:   3,
		LockedHistoryInit: "cold_resume",
		ReplayTurnState:   "ts-pooled",
	})
	if overridden.PromptCacheKey != pooledSlot || overridden.WindowNumber != 3 ||
		overridden.WindowID != pooledSlot+":3" || overridden.LockedHistoryInit != "cold_resume" ||
		overridden.ReplayTurnState != "ts-pooled" {
		t.Fatalf("ApplyResolvedLineage mismatch: %+v", overridden)
	}

	// Claude Code parallel Task subagent isolation.
	ccHeaders := map[string]string{"x-claude-code-session-id": "550e8400-e29b-41d4-a716-446655440000"}
	ccMain := []byte(`{"model":"gpt-6-sol","tools":[{"type":"function","name":"Bash"},{"type":"function","name":"Task"}],"input":[{"role":"user","content":"coordinate"}]}`)
	ccSubA := []byte(`{"model":"gpt-6-sol","instructions":"You are a file search specialist for Claude Code.","tools":[{"type":"function","name":"Bash"},{"type":"function","name":"Grep"}],"input":[{"role":"user","content":"subagent A"}]}`)
	ccSubB := []byte(`{"model":"gpt-6-sol","instructions":"You are a command execution specialist for Claude Code.","tools":[{"type":"function","name":"Bash"},{"type":"function","name":"Read"}],"input":[{"role":"user","content":"subagent B"}]}`)

	hMain, _, _ := shapeTestHTTP(t, 42, 7, "11111111-1111-4111-8111-111111111111", agentTUI, auth, ccHeaders, ccMain, nowMs)
	hSubA, _, _ := shapeTestHTTP(t, 42, 7, "11111111-1111-4111-8111-111111111111", agentTUI, auth, ccHeaders, ccSubA, nowMs)
	hSubB, _, _ := shapeTestHTTP(t, 42, 7, "11111111-1111-4111-8111-111111111111", agentTUI, auth, ccHeaders, ccSubB, nowMs)
	parentThr := hMain["thread-id"]
	if hSubA["x-codex-parent-thread-id"] != "" || hSubB["x-codex-parent-thread-id"] != "" ||
		hSubA["x-openai-subagent"] != "" || hSubB["x-openai-subagent"] != "" ||
		hSubA["session-id"] != hSubA["thread-id"] || hSubB["session-id"] != hSubB["thread-id"] ||
		gjson.Get(hSubA["x-codex-turn-metadata"], "thread_source").Str != "user" ||
		hSubA["thread-id"] == parentThr || hSubB["thread-id"] == parentThr || hSubA["thread-id"] == hSubB["thread-id"] {
		t.Fatalf("Claude Code subagent root-session isolation failed: main=%v subA=%v subB=%v", hMain, hSubA, hSubB)
	}
}
