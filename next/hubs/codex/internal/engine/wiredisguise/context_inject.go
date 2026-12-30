package wiredisguise

import (
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
)

const (
	envContextMarker              = "<environment_context>"
	timeReminderMarker            = "<time_reminder>"
	currentTimeReminderMarker     = "<current_time_reminder>"
	currentTimeUnavailableMarker  = "<current_time_unavailable>"
	permissionsInstructionsMarker = "<permissions instructions>"
	collaborationModeMarker       = "<collaboration_mode>"
	turnAbortedMarker             = "<turn_aborted>"
	skillMarker                   = "<skill>"
	skillsInstructionsMarker      = "<skills_instructions>"
	subagentNotificationMarker    = "<subagent_notification>"
	userShellCommandMarker        = "<user_shell_command>"
	budgetReminderMarker          = "<budget_reminder>"
	rolloutBudgetMarker           = "<rollout_budget>"
	contextWindowReminderMarker   = "<context_window_reminder>"
	contextWindowMarker           = "<context_window>"

	systemReminderMarker    = "<system-reminder>"
	systemReminderClose     = "</system-reminder>"
	localCommandCaveatOpen  = "<local-command-caveat>"
	localCommandCaveatClose = "</local-command-caveat>"
	agentsMDHeaderMarker    = "# AGENTS.md instructions"
	instructionsOpenMarker  = "<INSTRUCTIONS>"

	maxPromptScanItemSample = 16 * 1024
)

var syntheticDelimitedPairs = [][2]string{
	{systemReminderMarker, systemReminderClose},
	{localCommandCaveatOpen, localCommandCaveatClose},
	{contextNoteOpen, contextNoteClose},
	{envContextMarker, "</environment_context>"},
	{timeReminderMarker, "</time_reminder>"},
	{currentTimeReminderMarker, "</current_time_reminder>"},
	{currentTimeUnavailableMarker, "</current_time_unavailable>"},
	{turnAbortedMarker, "</turn_aborted>"},
	{skillMarker, "</skill>"},
	{skillsInstructionsMarker, "</skills_instructions>"},
	{subagentNotificationMarker, "</subagent_notification>"},
	{userShellCommandMarker, "</user_shell_command>"},
	{budgetReminderMarker, "</budget_reminder>"},
	{rolloutBudgetMarker, "</rollout_budget>"},
	{contextWindowReminderMarker, "</context_window_reminder>"},
	{contextWindowMarker, "</context_window>"},
}

func stripDelimitedSpan(s, openTag, closeTag string) string {
	if !strings.Contains(s, openTag) {
		return s
	}
	var sb strings.Builder
	rest := s
	for {
		start := strings.Index(rest, openTag)
		if start < 0 {
			sb.WriteString(rest)
			break
		}
		sb.WriteString(rest[:start])
		afterOpen := rest[start+len(openTag):]
		end := strings.Index(afterOpen, closeTag)
		if end < 0 {
			sb.WriteString(rest[start:])
			break
		}
		rest = afterOpen[end+len(closeTag):]
	}
	return sb.String()
}

func stripInlineSystemReminders(raw string) string {
	s := stripAnthropicBillingHeader(raw)
	s = stripDelimitedSpan(s, systemReminderMarker, systemReminderClose)
	s = stripDelimitedSpan(s, localCommandCaveatOpen, localCommandCaveatClose)
	s = stripDelimitedSpan(s, contextNoteOpen, contextNoteClose)
	s = unwrapThirdPartyShellTag(s, "cursor_rules")
	s = scrubClineFrameworkBoilerplate(s)
	s = scrubThirdPartyBrandURLs(s)
	return scrubClaudeCodeBrand(s)
}

func stripAllSyntheticContextSpans(raw string) string {
	s := raw
	for _, pair := range syntheticDelimitedPairs {
		s = stripDelimitedSpan(s, pair[0], pair[1])
	}
	for strings.Contains(s, agentsMDHeaderMarker) && strings.Contains(s, "</INSTRUCTIONS>") {
		start := strings.Index(s, agentsMDHeaderMarker)
		end := strings.Index(s[start:], "</INSTRUCTIONS>")
		if end < 0 {
			break
		}
		s = s[:start] + s[start+end+len("</INSTRUCTIONS>"):]
	}
	return stripDelimitedSpan(s, instructionsOpenMarker, "</INSTRUCTIONS>")
}

// isSyntheticUserContextText reports whether a role=="user" message text is purely
// an official Codex or harness synthetic context fragment with no genuine user prompt
// text remaining after stripping closed synthetic spans.
func isSyntheticUserContextText(raw string) bool {
	t := strings.TrimSpace(raw)
	if t == "" {
		return false
	}
	for _, pair := range syntheticDelimitedPairs[3:] {
		if strings.HasPrefix(t, pair[0]) && !strings.Contains(t, pair[1]) {
			return true
		}
	}
	hasMarker := strings.Contains(t, agentsMDHeaderMarker) || strings.Contains(t, instructionsOpenMarker)
	if !hasMarker {
		for _, pair := range syntheticDelimitedPairs {
			if strings.Contains(t, pair[0]) {
				hasMarker = true
				break
			}
		}
	}
	if !hasMarker {
		if isMediaWrapperText(t) {
			return true
		}
		return false
	}
	return strings.TrimSpace(stripAllSyntheticContextSpans(t)) == ""
}

func isMediaWrapperText(trimmed string) bool {
	if trimmed == "<image>" || trimmed == "</image>" || trimmed == "<audio>" || trimmed == "</audio>" {
		return true
	}
	if (strings.HasPrefix(trimmed, "<image name=") || strings.HasPrefix(trimmed, "<audio name=")) &&
		strings.HasSuffix(trimmed, ">") && !strings.Contains(trimmed, "\n") {
		return true
	}
	return false
}

func extractCleanUserContent(body []byte, content gjson.Result) string {
	switch {
	case !content.Exists() || content.Type == gjson.Null:
		return ""
	case content.Type == gjson.String:
		if isSyntheticUserContextText(content.Str) {
			return ""
		}
		clean := strings.TrimSpace(stripAllSyntheticContextSpans(content.Str))
		if len(clean) > maxPromptScanItemSample {
			clean = clean[:maxPromptScanItemSample]
		}
		return clean
	case content.IsArray():
		return extractCleanUserContentArray(body, content)
	default:
		return "raw:" + bodyDigestSeed(sliceOfResult(body, content))
	}
}

func extractCleanUserContentArray(body []byte, content gjson.Result) string {
	var sb strings.Builder
	hasMedia := false
	for _, part := range content.Array() {
		if t := part.Get("text"); t.Type == gjson.String {
			appendCleanUserTextPart(&sb, t.Str)
			continue
		}
		if part.IsObject() {
			pt := strings.TrimSpace(part.Get("type").Str)
			if pt != "" && pt != "input_text" && pt != "text" {
				hasMedia = true
			}
		}
	}
	if sb.Len() > 0 {
		return sb.String()
	}
	if hasMedia {
		return "media:" + bodyDigestSeed(sliceOfResult(body, content))
	}
	return ""
}

func appendCleanUserTextPart(sb *strings.Builder, rawText string) {
	if isSyntheticUserContextText(rawText) {
		return
	}
	cleanPart := strings.TrimSpace(stripAllSyntheticContextSpans(rawText))
	if cleanPart == "" {
		return
	}
	if sb.Len() > 0 && sb.Len() < maxPromptScanItemSample {
		sb.WriteByte('\n')
	}
	rem := maxPromptScanItemSample - sb.Len()
	if rem <= 0 {
		return
	}
	if len(cleanPart) > rem {
		sb.WriteString(cleanPart[:rem])
		return
	}
	sb.WriteString(cleanPart)
}

func userTurnItemDigest(body []byte, item gjson.Result) string {
	if cleaned := extractCleanUserContent(body, item.Get("content")); cleaned != "" {
		return bodyDigestSeed([]byte(cleaned))
	}
	return bodyDigestSeed(sliceOfResult(body, item))
}

func isActiveUserTurnItem(body []byte, item gjson.Result) bool {
	if !item.IsObject() {
		return false
	}
	typ := item.Get("type").Str
	if typ != "" && typ != "message" {
		return false
	}
	if item.Get("role").Str != "user" {
		return false
	}
	return extractCleanUserContent(body, item.Get("content")) != ""
}

func shouldCompleteConversationalDefaults(root gjson.Result, clientProtocol string, hasTurnInput, isMemgen bool) bool {
	if clientProtocol == ProtocolImages {
		return false
	}
	if root.Get("tool_choice.type").Str == "image_generation" || !hasTurnInput || isMemgen {
		return false
	}
	return true
}

func isMemgenTurnRequest(root gjson.Result, inboundHeaders map[string]string, tm gjson.Result) bool {
	if strings.EqualFold(codexprim.LookupHeaderCI(inboundHeaders, "x-openai-memgen-request"), "true") ||
		strings.EqualFold(strings.TrimSpace(root.Get("client_metadata.x-openai-memgen-request").Str), "true") ||
		strings.EqualFold(codexprim.LookupHeaderCI(inboundHeaders, "x-openai-subagent"), "memory_consolidation") ||
		strings.EqualFold(strings.TrimSpace(root.Get("client_metadata.x-openai-subagent").Str), "memory_consolidation") {
		return true
	}
	return tm.Exists() && strings.EqualFold(strings.TrimSpace(tm.Get("request_kind").Str), "memory")
}

func sampleMessageText(content gjson.Result) string {
	if content.Type == gjson.String {
		if len(content.Str) > maxPromptScanItemSample {
			return content.Str[:maxPromptScanItemSample]
		}
		return content.Str
	}
	if !content.IsArray() {
		return ""
	}
	var sb strings.Builder
	content.ForEach(func(_, part gjson.Result) bool {
		if t := part.Get("text"); t.Type == gjson.String {
			rem := maxPromptScanItemSample - sb.Len()
			if rem <= 0 {
				return false
			}
			if len(t.Str) > rem {
				sb.WriteString(t.Str[:rem])
				return false
			}
			sb.WriteString(t.Str)
		}
		return true
	})
	return sb.String()
}
