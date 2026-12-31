package wiredisguise

import (
	"cmp"
	"regexp"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
)

var externalSessionUUIDRE = regexp.MustCompile(`(?i)(?:^|_)session_([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})(?:$|_)`)

func isNonConformanceHeaderVal(v string) bool {
	return v != "" && !strings.HasPrefix(strings.ToLower(v), "conformance-client-")
}

func extractExplicitSessionUUIDKey(root gjson.Result, inboundHeaders map[string]string) string {
	if ccHdr := codexprim.LookupHeaderCI(inboundHeaders, "x-claude-code-session-id"); isNonConformanceHeaderVal(ccHdr) {
		return "cc_sess:" + strings.ToLower(ccHdr)
	}
	for _, rawCandidate := range []string{
		root.Get("user").Str,
		root.Get("metadata.user_id").Str,
		root.Get("prompt_cache_key").Str,
	} {
		if raw := strings.TrimSpace(rawCandidate); raw != "" {
			if m := externalSessionUUIDRE.FindStringSubmatch(raw); len(m) == 2 {
				return "cc_sess:" + strings.ToLower(m[1])
			}
		}
	}
	return ""
}

func extractBaseExternalSessionKey(root gjson.Result, inboundHeaders map[string]string, sessionFingerprint string) string {
	if ccHdr := codexprim.LookupHeaderCI(inboundHeaders, "x-claude-code-session-id"); isNonConformanceHeaderVal(ccHdr) {
		return "cc_sess:" + strings.ToLower(ccHdr)
	}
	if convID := firstNonEmpty(
		root.Get("conversation_id").Str,
		root.Get("conversation").Str,
		root.Get("conversation.id").Str,
		root.Get("metadata.session_id").Str,
		root.Get("metadata.conversation_id").Str,
		root.Get("metadata.thread_id").Str,
	); convID != "" {
		return "ext_conv:" + convID
	}
	if rawUser := firstNonEmpty(root.Get("user").Str, root.Get("metadata.user_id").Str); rawUser != "" {
		if m := externalSessionUUIDRE.FindStringSubmatch(rawUser); len(m) == 2 {
			return "cc_sess:" + strings.ToLower(m[1])
		}
		return "ext_user:" + rawUser
	}
	if sfp := strings.TrimSpace(sessionFingerprint); sfp != "" {
		return "sfp:" + sfp
	}
	return ""
}

func extractExternalParentHeader(inboundHeaders map[string]string) string {
	return firstNonEmpty(
		codexprim.LookupHeaderCI(inboundHeaders, "x-claude-code-parent-agent-id"),
		codexprim.LookupHeaderCI(inboundHeaders, "x-claude-code-parent-session-id"),
	)
}

// resolveExternalSessionCorrelation extracts a client-agnostic external session key combined
// with the read-only first-turn conversation anchor (anchorSeed), incorporating explicit
// structured parent/subagent headers without scanning prompt text or forging collab_spawn.
func resolveExternalSessionCorrelation(
	root gjson.Result,
	inboundHeaders map[string]string,
	clientPCK, sessionFingerprint, anchorSeed, bodyDigest, rawParentThread string,
) (externalSessKey, resolvedParentThread string) {
	var baseKey string
	if clientPCK == "" {
		baseKey = extractBaseExternalSessionKey(root, inboundHeaders, sessionFingerprint)
	} else {
		baseKey = extractExplicitSessionUUIDKey(root, inboundHeaders)
	}
	if rawParentThread != "" {
		if baseKey != "" && anchorSeed != "" {
			baseKey += ":" + anchorSeed
		}
		return baseKey, rawParentThread
	}

	subSuffix := cmp.Or(anchorSeed, "body:"+bodyDigest)
	if parentHdr := extractExternalParentHeader(inboundHeaders); isNonConformanceHeaderVal(parentHdr) {
		lowerHdr := strings.ToLower(parentHdr)
		if sessUUID, isCC := strings.CutPrefix(baseKey, "cc_sess:"); isCC && sessUUID != "" && sessUUID != lowerHdr {
			return "cc_sub:" + sessUUID + ":" + lowerHdr + ":" + subSuffix, ""
		}
		if baseKey != "" && !strings.HasPrefix(baseKey, "cc_sess:") {
			return "cc_sub:" + baseKey + ":" + lowerHdr + ":" + subSuffix, ""
		}
		return "cc_sub:" + lowerHdr + ":" + subSuffix, ""
	}
	if strings.EqualFold(codexprim.LookupHeaderCI(inboundHeaders, "x-claude-code-request-class"), "subagent") {
		if sessUUID, isCC := strings.CutPrefix(baseKey, "cc_sess:"); isCC && sessUUID != "" {
			return "cc_sub:" + sessUUID + ":" + subSuffix, ""
		}
		if baseKey != "" {
			return "cc_sub:" + baseKey + ":" + subSuffix, ""
		}
		return "cc_sub:" + subSuffix, ""
	}

	if baseKey != "" && anchorSeed != "" {
		baseKey += ":" + anchorSeed
	}
	return baseKey, rawParentThread
}

// isAuxiliaryHelperCall reports whether explicit structured metadata or request headers
// classify the request as a lightweight background/helper/title call that should borrow
// rather than allocate primary thread state.
func isAuxiliaryHelperCall(inboundHeaders map[string]string, reqKind, threadSrc string) bool {
	if strings.EqualFold(reqKind, "thread_title") || strings.EqualFold(threadSrc, "thread_title") {
		return true
	}
	switch strings.ToLower(codexprim.LookupHeaderCI(inboundHeaders, "x-claude-code-request-class")) {
	case "background", "helper", "title":
		return true
	default:
		return false
	}
}
