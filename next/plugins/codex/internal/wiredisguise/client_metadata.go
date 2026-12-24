package wiredisguise

import (
	"bytes"
	"cmp"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
)

const (
	wsResponsesLiteKey      = "ws_request_header_x_openai_internal_codex_responses_lite"
	wsStreamRequestStartKey = "x-codex-ws-stream-request-start-ms"
)

// clientMetadataInsertOrder matches the insertion order of codex-rs ModelClient
// client_metadata keys (keeping x-codex-ws-stream-request-start-ms last).
var clientMetadataInsertOrder = []string{
	"x-codex-installation-id",
	"originator",
	"session_id",
	"thread_id",
	"x-codex-window-id",
	"turn_id",
	"x-openai-subagent",
	"x-codex-parent-thread-id",
	"parent_turn_id",
	"root_turn_id",
	"x-codex-turn-metadata",
	wsResponsesLiteKey,
	"guardian_credits_requested",
	"parent_response_id",
	"x-codex-turn-state",
	WSObsCtxMetadataKey,
	wsStreamRequestStartKey,
}

func isValidASCIIHeaderString(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < ' ' || s[i] >= 0x7f {
			return false
		}
	}
	return true
}

func marshalClientMetadata(cm map[string]string) []byte {
	var buf bytes.Buffer
	buf.WriteByte('{')
	first := true
	write := func(k string) {
		v, ok := cm[k]
		if !ok {
			return
		}
		if !first {
			buf.WriteByte(',')
		}
		first = false
		buf.Write(marshalJSONNoEscape(k))
		buf.WriteByte(':')
		buf.Write(marshalJSONNoEscape(v))
	}
	for _, k := range clientMetadataInsertOrder {
		write(k)
	}
	rest := make([]string, 0, len(cm))
	for k := range cm {
		if !slices.Contains(clientMetadataInsertOrder, k) {
			rest = append(rest, k)
		}
	}
	slices.Sort(rest)
	for _, k := range rest {
		write(k)
	}
	buf.WriteByte('}')
	return buf.Bytes()
}

func explicitResponsesLite(extra, inboundHeaders map[string]string, value string) bool {
	return strings.EqualFold(strings.TrimSpace(extra["x-openai-internal-codex-responses-lite"]), value) ||
		strings.EqualFold(strings.TrimSpace(extra[wsResponsesLiteKey]), value) ||
		strings.EqualFold(inboundHeader(inboundHeaders, "x-openai-internal-codex-responses-lite"), value)
}

func explicitResponsesLiteDisabled(root gjson.Result, inboundHeaders map[string]string) bool {
	if strings.EqualFold(inboundHeader(inboundHeaders, "x-openai-internal-codex-responses-lite"), "false") {
		return true
	}
	for _, key := range []string{"x-openai-internal-codex-responses-lite", wsResponsesLiteKey} {
		cmLite := root.Get("client_metadata." + gjson.Escape(key))
		if cmLite.Type == gjson.False || (cmLite.Type == gjson.String && strings.EqualFold(strings.TrimSpace(cmLite.Str), "false")) {
			return true
		}
	}
	return false
}

func explicitResponsesLiteEnabled(root gjson.Result, inboundHeaders map[string]string) bool {
	if strings.EqualFold(inboundHeader(inboundHeaders, "x-openai-internal-codex-responses-lite"), "true") {
		return true
	}
	for _, key := range []string{"x-openai-internal-codex-responses-lite", wsResponsesLiteKey} {
		cmLite := root.Get("client_metadata." + gjson.Escape(key))
		if cmLite.Type == gjson.True || (cmLite.Type == gjson.String && strings.EqualFold(strings.TrimSpace(cmLite.Str), "true")) {
			return true
		}
	}
	return false
}

type mergedMetadata struct {
	HeaderTurnMeta string
	ClientMetaJSON []byte
	Subagent       string
	ParentThreadID string
	TurnState      string
	RequestKind    string
	ResponsesLite  bool
	MemgenRequest  bool
	IsGuardian     bool
}

func extractInboundClientMetaExtras(existing gjson.Result, inboundHeaders map[string]string, prewarm bool) (extra map[string]string, tmMap map[string]any) {
	extra = make(map[string]string)
	var rawTurnMeta string
	if existing.IsObject() {
		existing.ForEach(func(k, v gjson.Result) bool {
			key := strings.TrimSpace(k.Str)
			if key == "" || v.Type != gjson.String {
				return true
			}
			switch key {
			case "x-codex-installation-id", "originator", "session_id", "thread_id", "turn_id", "x-codex-window-id",
				"x-codex-parent-thread-id", "parent_turn_id", "root_turn_id", "x-codex-turn-state", WSObsCtxMetadataKey:
			case "x-codex-turn-metadata":
				rawTurnMeta = v.Str
			default:
				extra[key] = v.Str
			}
			return true
		})
	}
	fromHeader := strings.TrimSpace(rawTurnMeta) == ""
	if fromHeader {
		rawTurnMeta = inboundHeader(inboundHeaders, "x-codex-turn-metadata")
	}
	if trimmed := strings.TrimSpace(rawTurnMeta); trimmed != "" && gjson.Valid(trimmed) {
		_ = json.Unmarshal([]byte(trimmed), &tmMap)
	}
	if fromHeader && !prewarm && tmMap != nil {
		if rk, _ := tmMap["request_kind"].(string); strings.EqualFold(strings.TrimSpace(rk), "prewarm") {
			delete(tmMap, "request_kind")
		}
	}
	return extra, tmMap
}

func classifyTurnMetaFlags(tmMap map[string]any, extra, inboundHeaders map[string]string, subagent string) (isMemKind, isGuardian bool) {
	isGuardian = subagent == "guardian" ||
		strings.EqualFold(inboundHeader(inboundHeaders, "x-codex-guardian"), "reviewer") ||
		strings.EqualFold(strings.TrimSpace(extra["x-codex-guardian"]), "reviewer")
	if tmMap == nil {
		return false, isGuardian
	}
	if rk, _ := tmMap["request_kind"].(string); strings.EqualFold(strings.TrimSpace(rk), "memory") {
		isMemKind = true
	}
	if ts, _ := tmMap["thread_source"].(string); strings.EqualFold(strings.TrimSpace(ts), "guardian_review") {
		isGuardian = true
	}
	if sk, _ := tmMap["subagent_kind"].(string); strings.EqualFold(strings.TrimSpace(sk), "guardian") {
		isGuardian = true
	}
	return isMemKind, isGuardian
}

func mergeClientMetadata(
	existing gjson.Result,
	inboundHeaders map[string]string,
	ids TurnIdentity,
	model, reasoningEffort string,
	synthesizedTNI map[string]toolNamespaceEntry,
	inferredLite bool,
	nowMs int64,
	ws, prewarm bool,
) mergedMetadata {
	extra, tmMap := extractInboundClientMetaExtras(existing, inboundHeaders, prewarm)
	subagent := NormalizeSubagentHeader(firstNonEmpty(ids.Subagent, extra["x-openai-subagent"], inboundHeader(inboundHeaders, "x-openai-subagent")))
	isMemKind, isGuardian := classifyTurnMetaFlags(tmMap, extra, inboundHeaders, subagent)

	effRootTurn := ids.SaltedRootTurn
	if prewarm {
		effRootTurn = ""
	} else if isMemKind {
		effRootTurn = cmp.Or(ids.SaltedRootTurn, ids.TurnID)
	}

	var turnState string
	if !prewarm {
		turnState = cmp.Or(inboundHeader(inboundHeaders, "x-codex-turn-state"), strings.TrimSpace(ids.ReplayTurnState))
	}
	explicitLiteOff := explicitResponsesLite(extra, inboundHeaders, "false")
	responsesLite := !explicitLiteOff && (inferredLite || explicitResponsesLite(extra, inboundHeaders, "true"))

	headerTurnMeta, bodyTurnMeta, effReqKind := mergeTurnMetadataMap(
		tmMap, ids, ids.SaltedParentThread, ids.SaltedParentTurn, effRootTurn,
		subagent, model, reasoningEffort, synthesizedTNI, responsesLite, nowMs, prewarm, isGuardian,
	)
	memgenRequest := effReqKind != "memory" && (strings.EqualFold(subagent, "memory_consolidation") ||
		(ids.ExplicitPrefixedSession && ids.SessionPrefix == "memory_consolidation") ||
		strings.EqualFold(strings.TrimSpace(extra["x-openai-memgen-request"]), "true") ||
		strings.EqualFold(inboundHeader(inboundHeaders, "x-openai-memgen-request"), "true"))

	if ws && !prewarm {
		if hm := prewarmHandshakeTurnMetadata(inboundHeaders); hm != nil {
			headerTurnMeta, _, _ = mergeTurnMetadataMap(hm, ids, ids.SaltedParentThread, ids.SaltedParentTurn, "",
				subagent, model, reasoningEffort, nil, responsesLite, nowMs, true, isGuardian)
		}
	}

	cm := buildOutboundClientMetaMap(ids, extra, bodyTurnMeta, subagent, effRootTurn, turnState, nowMs, ws, prewarm, isGuardian, responsesLite)
	return mergedMetadata{
		HeaderTurnMeta: headerTurnMeta,
		ClientMetaJSON: marshalClientMetadata(cm),
		Subagent:       subagent,
		ParentThreadID: ids.SaltedParentThread,
		TurnState:      turnState,
		RequestKind:    effReqKind,
		ResponsesLite:  responsesLite,
		MemgenRequest:  memgenRequest,
		IsGuardian:     isGuardian,
	}
}

func buildOutboundClientMetaMap(
	ids TurnIdentity,
	extra map[string]string,
	bodyTurnMeta, subagent, effRootTurn, turnState string,
	nowMs int64,
	ws, prewarm, isGuardian, responsesLite bool,
) map[string]string {
	turnID := ids.TurnID
	if prewarm {
		turnID = ""
	}
	cm := map[string]string{
		"x-codex-installation-id": ids.InstallationID,
		"originator":              ids.effectiveOriginator(),
		"session_id":              ids.SessionID,
		"thread_id":               ids.ThreadID,
		"turn_id":                 turnID,
		"x-codex-turn-metadata":   bodyTurnMeta,
	}
	if !strings.EqualFold(subagent, "memory_consolidation") {
		cm["x-codex-window-id"] = ids.WindowID
	}
	if subagent != "" {
		cm["x-openai-subagent"] = subagent
	}
	if isGuardian {
		if !ids.ForceSalted {
			if parentResp := strings.TrimSpace(extra["parent_response_id"]); parentResp != "" && isValidASCIIHeaderString(parentResp) {
				cm["parent_response_id"] = parentResp
			}
		}
	} else {
		cm["guardian_credits_requested"] = "true"
	}
	if ids.SaltedParentThread != "" {
		cm["x-codex-parent-thread-id"] = ids.SaltedParentThread
	}
	if ids.SaltedParentTurn != "" {
		cm["parent_turn_id"] = ids.SaltedParentTurn
	}
	if effRootTurn != "" {
		cm["root_turn_id"] = effRootTurn
	}
	if !ws {
		return cm
	}
	if responsesLite {
		cm[wsResponsesLiteKey] = "true"
	}
	if turnState != "" && isValidASCIIHeaderString(turnState) {
		cm["x-codex-turn-state"] = turnState
	}
	if obsCtx := strings.TrimSpace(ids.WSObsCtx); obsCtx != "" {
		cm[WSObsCtxMetadataKey] = obsCtx
	}
	if nowMs > 0 {
		cm[wsStreamRequestStartKey] = strconv.FormatInt(nowMs, 10)
	}
	return cm
}
