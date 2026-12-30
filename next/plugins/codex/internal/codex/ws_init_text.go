package codex

import (
	"strings"
	"unicode/utf8"

	"github.com/tidwall/gjson"
)

const (
	systemReminderOpen  = "<system-reminder>"
	systemReminderClose = "</system-reminder>"
	agentsMDHeader      = "# AGENTS.md instructions"
	instructionsOpen    = "<INSTRUCTIONS>"
	instructionsClose   = "</INSTRUCTIONS>"
)

var syntheticDelimitedPairs = [...][2]string{
	{"<local-command-caveat>", "</local-command-caveat>"},
	{"<context_note>", "</context_note>"},
	{"<environment_context>", "</environment_context>"},
	{"<environment_context ", "</environment_context>"},
	{"<time_reminder>", "</time_reminder>"},
	{"<current_time_reminder>", "</current_time_reminder>"},
	{"<current_time_unavailable>", "</current_time_unavailable>"},
	{"<permissions instructions>", "</permissions instructions>"},
	{"<collaboration_mode>", "</collaboration_mode>"},
	{"<turn_aborted>", "</turn_aborted>"},
	{"<skill>", "</skill>"},
	{"<skills_instructions>", "</skills_instructions>"},
	{"<plugins_instructions>", "</plugins_instructions>"},
	{"<app-context>", "</app-context>"},
	{"<app-context ", "</app-context>"},
	{"<apps_instructions>", "</apps_instructions>"},
	{"<realtime_conversation>", "</realtime_conversation>"},
	{"<realtime_conversation ", "</realtime_conversation>"},
	{"<subagent_notification>", "</subagent_notification>"},
	{"<user_shell_command>", "</user_shell_command>"},
	{"<budget_reminder>", "</budget_reminder>"},
	{"<rollout_budget>", "</rollout_budget>"},
	{"<context_window_reminder>", "</context_window_reminder>"},
	{"<context_window>", "</context_window>"},
	{agentsMDHeader, instructionsClose},
	{instructionsOpen, instructionsClose},
}

var syntheticUserBlockPrefixes = [...]string{
	"<environment_context>",
	"<environment_context ",
	agentsMDHeader,
	instructionsOpen,
	"<permissions instructions>",
	"<collaboration_mode>",
	"<skill>",
	"<skills_instructions>",
	"<plugins_instructions>",
	"<app-context>",
	"<app-context ",
	"<apps_instructions>",
	"<realtime_conversation>",
	"<realtime_conversation ",
	"<turn_aborted>",
	"<subagent_notification>",
	"<user_shell_command>",
	"<budget_reminder>",
	"<rollout_budget>",
	"<context_window_reminder>",
	"<context_window>",
	"<time_reminder>",
	"<current_time_reminder>",
	"<current_time_unavailable>",
	"<local-command-caveat>",
	"<context_note>",
}

func isSyntheticUserContextBlock(s string) bool {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return false
	}
	if isWSMediaWrapperText(trimmed) {
		return true
	}
	for _, prefix := range syntheticUserBlockPrefixes {
		if strings.HasPrefix(trimmed, prefix) {
			return true
		}
	}
	return false
}

func isWSMediaWrapperText(trimmed string) bool {
	if trimmed == "<image>" || trimmed == "</image>" || trimmed == "<audio>" || trimmed == "</audio>" {
		return true
	}
	return (strings.HasPrefix(trimmed, "<image name=") || strings.HasPrefix(trimmed, "<audio name=")) &&
		strings.HasSuffix(trimmed, ">") && !strings.Contains(trimmed, "\n")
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

func cleanWSUserText(raw string) string {
	s := stripSystemReminders(raw)
	for _, pair := range syntheticDelimitedPairs {
		s = stripDelimitedSpan(s, pair[0], pair[1])
	}
	cleaned := strings.TrimSpace(s)
	if cleaned == "" || isSyntheticUserContextBlock(cleaned) {
		return ""
	}
	return cleaned
}

func stripSystemReminders(s string) string {
	lower := strings.ToLower(s)
	if !strings.Contains(lower, systemReminderOpen) {
		return s
	}
	var sb strings.Builder
	sb.Grow(len(s))
	rem := s
	for {
		idx := indexCaseInsensitive(rem, systemReminderOpen)
		if idx < 0 {
			sb.WriteString(rem)
			break
		}
		sb.WriteString(rem[:idx])
		afterOpen := rem[idx+len(systemReminderOpen):]
		closeIdx := indexCaseInsensitive(afterOpen, systemReminderClose)
		if closeIdx < 0 {
			break
		}
		rem = afterOpen[closeIdx+len(systemReminderClose):]
	}
	return sb.String()
}

func indexCaseInsensitive(s, needleLower string) int {
	if len(s) < len(needleLower) {
		return -1
	}
	return strings.Index(strings.ToLower(s), needleLower)
}

func extractCleanUserTurnSample(content gjson.Result) string {
	if content.Type == gjson.String {
		cleaned := cleanWSUserText(content.Str)
		if cleaned == "" {
			return ""
		}
		return utf8Prefix(cleaned, maxWSSampleBytes)
	}
	if !content.IsArray() {
		return ""
	}
	var sb strings.Builder
	for _, part := range content.Array() {
		raw := extractWSContentPartText(part)
		if raw == "" {
			continue
		}
		cleaned := cleanWSUserText(raw)
		if cleaned == "" {
			continue
		}
		if sb.Len() > 0 {
			sb.WriteByte('\n')
		}
		sb.WriteString(cleaned)
		if sb.Len() >= maxWSSampleBytes {
			break
		}
	}
	return utf8Prefix(strings.TrimSpace(sb.String()), maxWSSampleBytes)
}

func extractWSAnchorContentSample(content gjson.Result) string {
	if content.Type == gjson.String {
		return utf8Prefix(strings.TrimSpace(content.Str), maxWSSampleBytes)
	}
	if !content.IsArray() {
		return ""
	}
	var sb strings.Builder
	for _, part := range content.Array() {
		txt := extractWSContentPartText(part)
		if txt == "" {
			continue
		}
		if sb.Len() > 0 {
			sb.WriteByte('\n')
		}
		sb.WriteString(txt)
		if sb.Len() >= maxWSSampleBytes {
			break
		}
	}
	return utf8Prefix(strings.TrimSpace(sb.String()), maxWSSampleBytes)
}

func extractWSContentPartText(part gjson.Result) string {
	if part.Type == gjson.String {
		return strings.TrimSpace(part.Str)
	}
	if !part.IsObject() {
		return ""
	}
	pt := strings.TrimSpace(part.Get("type").Str)
	if pt == "" || pt == "input_text" || pt == "text" {
		return strings.TrimSpace(part.Get("text").Str)
	}
	return ""
}

func utf8Prefix(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	for maxBytes > 0 && !utf8.RuneStart(s[maxBytes]) {
		maxBytes--
	}
	return s[:maxBytes]
}
