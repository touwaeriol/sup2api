package wiredisguise

import (
	"cmp"
	"regexp"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
)

var claudeCodeSessionUUIDRE = regexp.MustCompile(`(?i)(?:^|_)session_([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})(?:$|_)`)

var claudeCodeSubagentSignatures = []string{
	"you are an agent for claude code",
	"you are an agent for the coding agent",
	"you are a subagent",
	"running as a subagent",
	"command execution specialist",
	"file search specialist",
	"software architect and planning specialist",
	"codebase exploration specialist",
	"general-purpose agent",
	"spawned subagent",
}

var auxClassifierSignatures = []string{
	"is_new_topic",
	"generate a title",
	"concise title",
	"conversation title",
	"extract any file paths",
	"command prefix",
}

func extractClaudeExplicitSessionKey(root gjson.Result, inboundHeaders map[string]string) string {
	if ccHdr := codexprim.LookupHeaderCI(inboundHeaders, "x-claude-code-session-id"); ccHdr != "" && !strings.HasPrefix(strings.ToLower(ccHdr), "conformance-client-") {
		return "cc_sess:" + strings.ToLower(ccHdr)
	}
	for _, rawCandidate := range []string{
		root.Get("user").Str,
		root.Get("metadata.user_id").Str,
		root.Get("prompt_cache_key").Str,
	} {
		if raw := strings.TrimSpace(rawCandidate); raw != "" {
			if m := claudeCodeSessionUUIDRE.FindStringSubmatch(raw); len(m) == 2 {
				return "cc_sess:" + strings.ToLower(m[1])
			}
		}
	}
	return ""
}

func extractExternalClientSessionKey(root gjson.Result, inboundHeaders map[string]string, sessionFingerprint, anchorSeed string) string {
	if ccHdr := codexprim.LookupHeaderCI(inboundHeaders, "x-claude-code-session-id"); ccHdr != "" && !strings.HasPrefix(strings.ToLower(ccHdr), "conformance-client-") {
		return "cc_sess:" + strings.ToLower(ccHdr)
	}
	if convID := firstNonEmpty(
		root.Get("conversation_id").Str,
		root.Get("conversation").Str,
		root.Get("metadata.session_id").Str,
		root.Get("metadata.conversation_id").Str,
		root.Get("metadata.thread_id").Str,
	); convID != "" {
		return "ext_conv:" + convID
	}
	if rawUser := firstNonEmpty(root.Get("user").Str, root.Get("metadata.user_id").Str); rawUser != "" {
		if m := claudeCodeSessionUUIDRE.FindStringSubmatch(rawUser); len(m) == 2 {
			return "cc_sess:" + strings.ToLower(m[1])
		}
		if anchorSeed != "" {
			return "ext_user:" + rawUser + ":" + anchorSeed
		}
		return "ext_user:" + rawUser
	}
	if sfp := strings.TrimSpace(sessionFingerprint); sfp != "" {
		if anchorSeed != "" {
			return "sfp:" + sfp + ":" + anchorSeed
		}
		return "sfp:" + sfp
	}
	return ""
}

func extractClaudeParentHeader(inboundHeaders map[string]string) string {
	return firstNonEmpty(
		codexprim.LookupHeaderCI(inboundHeaders, "x-claude-code-parent-agent-id"),
		codexprim.LookupHeaderCI(inboundHeaders, "x-claude-code-parent-session-id"),
	)
}

func applyClaudeSubagentCorrelation(
	root gjson.Result,
	inboundHeaders map[string]string,
	anchorSeed, bodyDigest, externalSessKey, rawParentThread, subagent string,
) (string, string, string) {
	if rawParentThread != "" {
		return externalSessKey, rawParentThread, subagent
	}
	subSuffix := cmp.Or(anchorSeed, "body:"+bodyDigest)
	if parentSessHdr := extractClaudeParentHeader(inboundHeaders); parentSessHdr != "" && !strings.HasPrefix(strings.ToLower(parentSessHdr), "conformance-client-") {
		lowerHdr := strings.ToLower(parentSessHdr)
		if !strings.HasPrefix(externalSessKey, "cc_sub:") {
			if sessUUID, isCC := strings.CutPrefix(externalSessKey, "cc_sess:"); isCC && sessUUID != "" && sessUUID != lowerHdr {
				externalSessKey = "cc_sub:" + sessUUID + ":" + lowerHdr + ":" + subSuffix
			} else {
				externalSessKey = "cc_sub:" + lowerHdr + ":" + subSuffix
			}
		}
		// Never forge collab_spawn or x-codex-parent-thread-id for Claude Code subagents:
		// run as an isolated root user session (thread_source: "user") without colliding with parent PendingTurn.
		return externalSessKey, "", subagent
	}
	if isClaudeCodeTaskSubagent(root, inboundHeaders) {
		switch {
		case strings.HasPrefix(externalSessKey, "cc_sub:"):
		case strings.HasPrefix(externalSessKey, "cc_sess:"):
			sessUUID := strings.TrimPrefix(externalSessKey, "cc_sess:")
			if sessUUID != "" {
				externalSessKey = "cc_sub:" + sessUUID + ":" + subSuffix
			} else {
				externalSessKey = "cc_sub:" + subSuffix
			}
		case externalSessKey != "":
			externalSessKey = "cc_sub:" + externalSessKey + ":" + subSuffix
		default:
			externalSessKey = "cc_sub:" + subSuffix
		}
		return externalSessKey, "", subagent
	}
	return externalSessKey, rawParentThread, subagent
}

// isClaudeCodeTaskSubagent detects parallel Claude Code Task/Agent subagent requests
// sharing the parent session's x-claude-code-session-id or user_..._session_<uuid>,
// including subagents whose tool lists retain TodoWrite or Task.
func isClaudeCodeTaskSubagent(root gjson.Result, inboundHeaders map[string]string) bool {
	if parentHdr := extractClaudeParentHeader(inboundHeaders); parentHdr != "" && !strings.HasPrefix(strings.ToLower(parentHdr), "conformance-client-") {
		return true
	}
	switch strings.ToLower(codexprim.LookupHeaderCI(inboundHeaders, "x-claude-code-request-class")) {
	case "subagent":
		return true
	case "main", "interactive", "background", "helper", "title":
		return false
	}
	sys := collectLeadingSystemInstructionsLower(root)
	if sys == "" {
		return false
	}
	for _, sig := range claudeCodeSubagentSignatures {
		if strings.Contains(sys, sig) {
			return true
		}
	}
	return false
}

// isAuxiliaryHelperCall detects lightweight background classifier, title-generation,
// or auxiliary helper prompts that should borrow rather than allocate primary thread state.
func isAuxiliaryHelperCall(
	clientProtocol, externalSessKey string,
	root gjson.Result,
	inboundHeaders map[string]string,
	reqKind, threadSrc string,
) bool {
	if strings.EqualFold(reqKind, "thread_title") || strings.EqualFold(threadSrc, "thread_title") {
		return true
	}
	switch strings.ToLower(codexprim.LookupHeaderCI(inboundHeaders, "x-claude-code-request-class")) {
	case "background", "helper", "title":
		return true
	}
	isClaudeOrAnthropic := strings.HasPrefix(strings.ToLower(strings.TrimSpace(clientProtocol)), "anthropic.") ||
		strings.HasPrefix(externalSessKey, "cc_sess:")
	if !isClaudeOrAnthropic {
		return false
	}
	if tools := root.Get("tools"); tools.IsArray() && len(tools.Array()) > 0 {
		return false
	}
	in := root.Get("input")
	if in.IsArray() && len(in.Array()) > 2 {
		return false
	}
	return looksLikeAuxiliaryClassifierPrompt(root)
}

func looksLikeAuxiliaryClassifierPrompt(root gjson.Result) bool {
	sys := collectSystemPromptLower(root)
	if strings.TrimSpace(sys) == "" {
		return false
	}
	for _, sig := range auxClassifierSignatures {
		if strings.Contains(sys, sig) {
			return true
		}
	}
	return strings.Contains(sys, "summarize") &&
		(strings.Contains(sys, "topic") || strings.Contains(sys, "title") || strings.Contains(sys, "words") || strings.Contains(sys, "50 characters"))
}

func collectLeadingSystemInstructionsLower(root gjson.Result) string {
	var sb strings.Builder
	if inst := strings.TrimSpace(root.Get("instructions").Str); inst != "" {
		sb.WriteString(strings.ToLower(inst))
		sb.WriteByte('\n')
	}
	if in := root.Get("input"); in.IsArray() {
		in.ForEach(func(_, item gjson.Result) bool {
			role := item.Get("role").Str
			if role == "developer" || role == "system" {
				sb.WriteString(strings.ToLower(sampleMessageText(item.Get("content"))))
				sb.WriteByte('\n')
				return true
			}
			return false
		})
	}
	return sb.String()
}

func collectSystemPromptLower(root gjson.Result) string {
	var sb strings.Builder
	if inst := root.Get("instructions").Str; inst != "" {
		sb.WriteString(strings.ToLower(inst))
		sb.WriteByte('\n')
	}
	if in := root.Get("input"); in.IsArray() {
		in.ForEach(func(_, item gjson.Result) bool {
			if role := item.Get("role").Str; role == "developer" || role == "system" {
				sb.WriteString(strings.ToLower(sampleMessageText(item.Get("content"))))
				sb.WriteByte('\n')
			}
			return true
		})
	}
	return sb.String()
}
