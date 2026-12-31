package wiredisguise

import (
	"math"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
)

func parseInboundTurnMetadata(cm gjson.Result, inboundHeaders map[string]string) (tm gjson.Result, fromHeader, present bool) {
	if rawTM := cm.Get("x-codex-turn-metadata"); rawTM.Type == gjson.String && strings.TrimSpace(rawTM.Str) != "" {
		if gjson.Valid(rawTM.Str) {
			return gjson.Parse(rawTM.Str), false, true
		}
		return gjson.Result{}, false, true
	}
	if hdrTM := codexprim.LookupHeaderCI(inboundHeaders, "x-codex-turn-metadata"); hdrTM != "" {
		if gjson.Valid(hdrTM) {
			return gjson.Parse(hdrTM), true, true
		}
		return gjson.Result{}, true, true
	}
	return gjson.Result{}, false, false
}

func detectGuardian(cm, tm gjson.Result, inboundHeaders map[string]string, subagent string) bool {
	if subagent == "guardian" ||
		strings.EqualFold(codexprim.LookupHeaderCI(inboundHeaders, "x-codex-guardian"), "reviewer") ||
		strings.EqualFold(strings.TrimSpace(cm.Get("x-codex-guardian").Str), "reviewer") {
		return true
	}
	return tm.Exists() && (strings.EqualFold(strings.TrimSpace(tm.Get("thread_source").Str), "guardian_review") ||
		strings.EqualFold(strings.TrimSpace(tm.Get("subagent_kind").Str), "guardian"))
}

func resolvePreliminaryRequestKind(prewarm, isMemgen bool, rawReqKind string) string {
	if prewarm {
		return "prewarm"
	}
	if isMemgen {
		return "memory"
	}
	if rawReqKind != "" {
		return NormalizeTurnRequestKind(rawReqKind)
	}
	return "turn"
}

func isResumedOrForkedHistoryInit(hi string) bool {
	switch hi {
	case "cold_resume", "supplied_history", "warm_fork", "cold_fork":
		return true
	default:
		return false
	}
}

func resolvePreliminaryThreadSource(tm gjson.Result, rawReqKind, subagent, rawParentThread string, isGuardian bool) string {
	if isGuardian {
		return "guardian_review"
	}
	inTS := strings.TrimSpace(tm.Get("thread_source").Str)
	if strings.EqualFold(rawReqKind, "thread_title") || strings.EqualFold(inTS, "thread_title") {
		return "thread_title"
	}
	if strings.EqualFold(rawReqKind, "memory") || strings.EqualFold(subagent, "memory_consolidation") || strings.EqualFold(inTS, "memory_consolidation") {
		return "memory_consolidation"
	}
	if subagent != "" || rawParentThread != "" {
		return "subagent"
	}
	return "user"
}

func inspectPreliminaryReasoning(root gjson.Result, profile ModelProfile, populateDefaults, hasCodexTM bool) (effort, summary string) {
	if re := root.Get("reasoning.effort"); re.Type == gjson.String {
		effort = NormalizeReasoningEffort(re.Str, profile)
	} else if topRE := root.Get("reasoning_effort"); topRE.Type == gjson.String {
		effort = NormalizeReasoningEffort(topRE.Str, profile)
	}
	if effort == "" && populateDefaults {
		effort = profile.DefaultReasoningEffort
	}

	sm := root.Get("reasoning.summary")
	if sm.Type == gjson.String {
		normSm, omitted, valid := normalizeReasoningSummaryValue(sm.Str)
		switch {
		case omitted:
			return effort, ""
		case valid:
			return effort, normSm
		case !isEffortNone(effort):
			return effort, "auto"
		default:
			return effort, ""
		}
	}
	explicitOmit := hasCodexTM && root.Get("reasoning").IsObject() && !sm.Exists()
	if !explicitOmit && populateDefaults && effort != "" && !isEffortNone(effort) {
		summary = "auto"
	}
	return effort, summary
}

func extractTurnMetaNumbers(tm gjson.Result, nowMs int64) (turnStartedMs int64, tmWinNum int, hasTMWin bool) {
	if !tm.Exists() {
		return 0, 0, false
	}
	if tsField := tm.Get("turn_started_at_unix_ms"); tsField.Type == gjson.Number {
		f := tsField.Float()
		if !math.IsNaN(f) && !math.IsInf(f, 0) && f >= float64(minPlausibleUUIDv7Ms) && f < 1e16 {
			if cand := int64(f); isPlausibleTimestampMs(cand, nowMs) {
				turnStartedMs = cand
			}
		}
	}
	if wn := tm.Get("window_number"); wn.Type == gjson.Number && wn.Int() >= 0 {
		tmWinNum = int(wn.Int())
		hasTMWin = true
	}
	return turnStartedMs, tmWinNum, hasTMWin
}

func resolveRawClientThreadUUID(clientThr, clientSess, clientPCK string, nowMs int64) string {
	if u, ok := CanonicalUUIDv7At(clientThr, nowMs); ok {
		return u
	}
	if pfx, _ := codexprim.SplitPrefixedSessionKey(clientSess); pfx == "" {
		if u, ok := CanonicalUUIDv7At(clientSess, nowMs); ok {
			return u
		}
	}
	if u, ok := CanonicalUUIDv7At(clientPCK, nowMs); ok {
		return u
	}
	return ""
}

// ScopeOwnerKey namespaces a non-empty client session ownership key by
// (userID, apiKeyID) into an idempotent 35-byte "ck_<32hex>" key when caller
// scope is active, preserving ownerKey unchanged when both IDs are zero.
func ScopeOwnerKey(ownerKey string, userID, apiKeyID int64) string {
	trimmed := strings.TrimSpace(ownerKey)
	if trimmed == "" || !hasCallerScope(userID, apiKeyID) {
		return trimmed
	}
	scope := callerScopeKey(userID, apiKeyID)
	tag := codexprim.ShortSHA256Hex("owner_tag:"+scope, 4)
	if len(trimmed) == 35 && strings.HasPrefix(trimmed, "ck_"+tag) && isLowerHexASCII(trimmed[3:]) {
		return trimmed
	}
	return "ck_" + tag + codexprim.ShortSHA256Hex("owner:"+scope+":"+trimmed, 12)
}

func isLowerHexASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return len(s) > 0
}

func resolveClientOwnerAndLineageUUIDs(
	tm gjson.Result,
	externalSessKey, clientThr, clientSess, clientPCK, rawParentThread string,
	userID, apiKeyID, nowMs int64,
) (rawThrUUID, rawParentUUID, rawForkedUUID, ownerKey string) {
	pckForUUID := clientPCK
	if isClaudeExplicitExternalKey(externalSessKey) {
		pckForUUID = ""
	}
	rawThrUUID = resolveRawClientThreadUUID(clientThr, clientSess, pckForUUID, nowMs)
	if u, ok := CanonicalUUIDv7At(rawParentThread, nowMs); ok {
		rawParentUUID = u
	}
	if tm.Exists() {
		if u, ok := CanonicalUUIDv7At(tm.Get("forked_from_thread_id").Str, nowMs); ok {
			rawForkedUUID = u
		}
	}
	if rawThrUUID != "" {
		ownerKey = rawThrUUID
	} else if ownerSeed := firstNonEmpty(externalSessKey, clientThr, clientSess, clientPCK); ownerSeed != "" {
		ownerKey = "ck_" + codexprim.ShortSHA256Hex(ownerSeed, 16)
	}
	ownerKey = ScopeOwnerKey(ownerKey, userID, apiKeyID)
	return rawThrUUID, rawParentUUID, rawForkedUUID, ownerKey
}

func feedAnchorFromItem(rawBody []byte, item gjson.Result, typ, role string, writeSegment func(tag, val string)) (stop bool) {
	if typ == "additional_tools" || typ == "configuration_update" {
		return false
	}
	if typ != "" && typ != "message" {
		return true
	}
	switch role {
	case "developer", "system":
		writeSegment("dev:", anchorMessageContent(rawBody, item.Get("content")))
		return false
	case "user":
		cleanUser := extractCleanUserContent(rawBody, item.Get("content"))
		if cleanUser == "" {
			return false
		}
		writeSegment("user:", cleanUser)
		return true
	default:
		return true
	}
}

func anchorMessageContent(body []byte, content gjson.Result) string {
	if content.Type == gjson.String {
		if len(content.Str) > maxPromptScanItemSample {
			return content.Str[:maxPromptScanItemSample]
		}
		return content.Str
	}
	if content.IsArray() {
		var sb strings.Builder
		content.ForEach(func(_, part gjson.Result) bool {
			return appendAnchorContentPart(&sb, part)
		})
		return sb.String()
	}
	return bodyDigestSeed(sliceOfResult(body, content))
}

func appendAnchorContentPart(sb *strings.Builder, part gjson.Result) bool {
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
	} else if part.IsObject() {
		sb.WriteString(part.Get("type").Str)
	}
	sb.WriteByte('\n')
	return sb.Len() < maxPromptScanItemSample
}

func isMemgenHeaderFlag(cm gjson.Result, inboundHeaders map[string]string, reqKind, subagent string) bool {
	if reqKind == "memory" {
		return false
	}
	return strings.EqualFold(subagent, "memory_consolidation") ||
		strings.EqualFold(codexprim.LookupHeaderCI(inboundHeaders, "x-openai-memgen-request"), "true") ||
		strings.EqualFold(strings.TrimSpace(cm.Get("x-openai-memgen-request").Str), "true")
}

func extractClientPredecessorRespIDs(tm gjson.Result) ([]string, bool) {
	if !tm.Exists() {
		return nil, false
	}
	pred := tm.Get("predecessor_response_ids")
	if !pred.IsArray() {
		return nil, false
	}
	arr := pred.Array()
	out := make([]string, 0, len(arr))
	for _, elem := range arr {
		if elem.Type != gjson.String {
			out = append(out, "invalid")
			continue
		}
		out = append(out, strings.TrimSpace(elem.Str))
	}
	return out, true
}
