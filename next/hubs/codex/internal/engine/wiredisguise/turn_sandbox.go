package wiredisguise

import (
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
)

var officialSandboxTags = map[string]bool{
	"none":             true,
	"external":         true,
	"seatbelt":         true,
	"seccomp":          true,
	"windows_sandbox":  true,
	"windows_elevated": true,
	"windows_mxc":      true,
}

// SandboxForUserAgent derives the effective and explicit sandbox tags for ua,
// falling back to "seccomp" matching the built-in Linux · CLI default identity.
func SandboxForUserAgent(ua string) (sandbox, explicit string) {
	if strings.Contains(ua, "(") {
		if exp := codexprim.DefaultSandboxForOSFamily(codexprim.ClassifyOSFamily(ua)); exp != "" {
			return exp, exp
		}
	}
	return "seccomp", ""
}

func sandboxOSFamily(s string) string {
	switch s {
	case "seatbelt":
		return "macos"
	case "windows_sandbox", "windows_elevated", "windows_mxc":
		return "windows"
	case "seccomp":
		return "linux"
	default:
		return ""
	}
}

// NormalizeSubagentHeader normalizes inbound x-openai-subagent values.
func NormalizeSubagentHeader(raw string) string {
	switch s := strings.ToLower(strings.TrimSpace(raw)); s {
	case "collab", "thread_spawn":
		return "collab_spawn"
	case "collab_spawn", "review", "compact", "memory_consolidation", "guardian":
		return s
	default:
		return ""
	}
}

func subagentKindForHeader(subagent string) string {
	switch subagent {
	case "collab_spawn":
		return "thread_spawn"
	case "review", "compact", "memory_consolidation":
		return subagent
	default:
		return ""
	}
}

func isValidSubagentKind(s string) bool {
	switch s {
	case "thread_spawn", "review", "compact", "memory_consolidation", "other":
		return true
	default:
		return false
	}
}

// NormalizeTurnRequestKind normalizes request_kind to one of the 4 official CodexResponsesRequestKind variants.
func NormalizeTurnRequestKind(raw string) string {
	switch s := strings.ToLower(strings.TrimSpace(raw)); s {
	case "turn", "prewarm", "compaction", "memory":
		return s
	default:
		return "turn"
	}
}

// NormalizeHistoryInitialization normalizes history_initialization to one of the 6 official variants.
func NormalizeHistoryInitialization(v any) (string, bool) {
	s, ok := v.(string)
	if !ok {
		return "", false
	}
	switch norm := strings.ToLower(strings.TrimSpace(s)); norm {
	case "new", "cleared", "cold_resume", "warm_fork", "cold_fork", "supplied_history":
		return norm, true
	case "resumed":
		return "cold_resume", true
	case "forked":
		return "warm_fork", true
	default:
		return "", false
	}
}

func normalizeThreadSource(v any) string {
	s, ok := v.(string)
	if !ok {
		return ""
	}
	trimmed := strings.TrimSpace(s)
	if trimmed == "" || len(trimmed) > 64 {
		return ""
	}
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			return ""
		}
	}
	return trimmed
}

func isValidRootAgentPath(s string) bool {
	if s == "/root" || s == "/morpheus" {
		return true
	}
	rest, ok := strings.CutPrefix(s, "/root/")
	if !ok || rest == "" || strings.HasSuffix(rest, "/") {
		return false
	}
	for _, seg := range strings.Split(rest, "/") {
		if seg == "" || seg == "." || seg == ".." || seg == "root" {
			return false
		}
		for i := 0; i < len(seg); i++ {
			c := seg[i]
			if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_') {
				return false
			}
		}
	}
	return true
}

func isValidChildAgentPath(s string) bool {
	return strings.HasPrefix(s, "/root/") && isValidRootAgentPath(s)
}

func shortAlnumLower(seed string) string {
	return codexprim.ShortSHA256Hex("sub2api-agent-seg:"+strings.ToLower(strings.TrimSpace(seed)), 4)
}
