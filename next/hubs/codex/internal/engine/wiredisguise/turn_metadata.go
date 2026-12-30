package wiredisguise

import (
	"cmp"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
)

func applyTurnMetadataLineageAndTiming(
	m map[string]any,
	ids TurnIdentity,
	effHistoryInit, saltedParentThread, saltedParentTurn, saltedRootTurn string,
	nowMs int64,
	prewarm bool,
) string {
	var forkedID string
	if saltedParentThread != "" {
		m["parent_thread_id"] = saltedParentThread
		delete(m, "forked_from_thread_id")
		delete(m, "forked_from_ordinal_exclusive")
	} else if f, ok := m["forked_from_thread_id"].(string); ok && isForkHistoryInit(effHistoryInit) && strings.TrimSpace(f) != "" {
		forkedID = ResolveEntityUUIDv7ForCaller(ids.Salt, ids.UserID, ids.ApiKeyID, f, 0, nowMs, ids.ForceSalted)
		m["forked_from_thread_id"] = forkedID
	} else {
		delete(m, "forked_from_thread_id")
		delete(m, "forked_from_ordinal_exclusive")
	}
	if forkedID == "" {
		delete(m, "forked_from_ordinal_exclusive")
	} else if ordVal, exists := m["forked_from_ordinal_exclusive"]; exists {
		if ord, ok := parseNonNegativeInt64(ordVal); ok {
			m["forked_from_ordinal_exclusive"] = ord
		} else {
			delete(m, "forked_from_ordinal_exclusive")
		}
	}
	if saltedParentTurn != "" {
		m["parent_turn_id"] = saltedParentTurn
	} else {
		delete(m, "parent_turn_id")
	}
	if saltedRootTurn != "" {
		m["root_turn_id"] = saltedRootTurn
	} else {
		delete(m, "root_turn_id")
	}

	if prewarm {
		return forkedID
	}
	_, hadTurnStart := m["turn_started_at_unix_ms"]
	turnIDTs := uuidV7TimestampMs(ids.TurnID)
	effTurnFloor := max(turnIDTs, uuidV7TimestampMs(ids.ThreadID), uuidV7TimestampMs(ids.ContextWindowID))
	if nowMs >= minPlausibleUUIDv7Ms && effTurnFloor > nowMs {
		effTurnFloor = nowMs
	}
	if ts, ok := parseValidTurnStartMs(m["turn_started_at_unix_ms"], nowMs); ok {
		if nowMs >= minPlausibleUUIDv7Ms && ts > nowMs {
			ts = nowMs
		}
		m["turn_started_at_unix_ms"] = max(ts, effTurnFloor)
		return forkedID
	}
	delete(m, "turn_started_at_unix_ms")
	if nowMs > 0 {
		m["turn_started_at_unix_ms"] = max(nowMs, effTurnFloor)
	} else if hadTurnStart && max(ids.TurnTimestampMs, turnIDTs) >= minPlausibleUUIDv7Ms {
		m["turn_started_at_unix_ms"] = max(ids.TurnTimestampMs, turnIDTs)
	}
	return forkedID
}

func applyTurnMetadataSubagentKind(m map[string]any, subagent, saltedParentThread string, isGuardian, isSubagentTurn bool) {
	if isGuardian || !isSubagentTurn {
		delete(m, "subagent_kind")
		return
	}
	rawSK, ok := m["subagent_kind"].(string)
	normSK := strings.ToLower(strings.TrimSpace(rawSK))
	switch {
	case ok && isValidSubagentKind(normSK):
		m["subagent_kind"] = normSK
	case subagentKindForHeader(subagent) != "":
		m["subagent_kind"] = subagentKindForHeader(subagent)
	case saltedParentThread != "":
		m["subagent_kind"] = "thread_spawn"
	default:
		delete(m, "subagent_kind")
	}
}

func applyConvergedPersonaSourceFields(
	m map[string]any,
	orig, subagent string,
	prewarm, isGuardian, isSubagentTurn, wasThreadTitle, hasWorkspaceCue bool,
) {
	if isGuardian {
		m["thread_source"] = "guardian_review"
		if prewarm {
			delete(m, "turn_trigger")
		} else {
			m["turn_trigger"] = "guardian_review"
		}
		delete(m, "workspace_kind")
		return
	}
	if isSubagentTurn {
		m["thread_source"] = "subagent"
		if !prewarm && strings.EqualFold(subagent, "memory_consolidation") {
			m["turn_trigger"] = "memory_consolidation"
		} else {
			delete(m, "turn_trigger")
		}
		delete(m, "workspace_kind")
		return
	}
	if wasThreadTitle {
		m["thread_source"] = "thread_title"
		delete(m, "turn_trigger")
		delete(m, "workspace_kind")
		return
	}
	m["thread_source"] = "user"
	if prewarm {
		delete(m, "turn_trigger")
		delete(m, "workspace_kind")
		return
	}
	isTUI := strings.EqualFold(orig, persona.TUIOriginator) || strings.EqualFold(orig, "codex_tui")
	isExec := orig == persona.LegacyOriginator || orig == "codex_exec"
	switch {
	case isTUI:
		m["turn_trigger"] = "user"
	case isExec:
		m["turn_trigger"] = "exec"
	default:
		delete(m, "turn_trigger")
	}
	switch {
	case isExec:
		delete(m, "workspace_kind")
	case hasWorkspaceCue:
		m["workspace_kind"] = "project"
	default:
		m["workspace_kind"] = "projectless"
	}
}

func applyTurnMetadataAgentAndFlags(
	m map[string]any,
	ids TurnIdentity,
	subagent, saltedParentThread, model, reasoningEffort, reqKind, effSandboxMode string,
	prewarm, isGuardian, isSubagentTurn bool,
) bool {
	m["analytics_enabled"] = !ids.TelemetryDisabled

	skStr, _ := m["subagent_kind"].(string)
	needsChild := !isGuardian && (skStr == "thread_spawn" || subagent == "collab_spawn" ||
		(saltedParentThread != "" && subagent != "review" && subagent != "compact" && subagent != "memory_consolidation"))
	rawAgentName, _ := m["agent_name"].(string)
	trimmedName := strings.TrimSpace(rawAgentName)
	switch {
	case needsChild && isValidChildAgentPath(trimmedName):
		m["agent_name"] = trimmedName
	case needsChild:
		m["agent_name"] = "/root/agent_" + shortAlnumLower(ids.ThreadID)
	case isValidRootAgentPath(trimmedName):
		m["agent_name"] = trimmedName
	default:
		m["agent_name"] = "/root"
	}

	supports0180 := codexprim.Supports0180WireFeatures(ids.AppVersion)
	autoReview := supports0180 && !isGuardian && !isSubagentTurn && effSandboxMode == "workspace-write"
	profile := ModelProfileFor(model)
	m["auto_review_enabled"] = autoReview
	m["node_repl_auto_review_required"] = profile.NodeReplAutoReviewRequired
	m["node_repl_disabled"] = profile.NodeReplDisabled
	delete(m, "history_ingest_requested")

	if isGuardian {
		if b, ok := m["guardian_recorded_items"].(bool); ok && b {
			m["guardian_recorded_items"] = true
		} else {
			delete(m, "guardian_recorded_items")
		}
	} else {
		delete(m, "guardian_recorded_items")
	}

	delete(m, "tool_namespaces_info")
	if reqKind == "compaction" {
		m["compaction"] = normalizeCompactionMetadata(m["compaction"])
		delete(m, "model")
		delete(m, "reasoning_effort")
	} else {
		delete(m, "compaction")
		if model != "" {
			m["model"] = model
		} else {
			delete(m, "model")
		}
		if reasoningEffort != "" {
			m["reasoning_effort"] = reasoningEffort
		} else {
			delete(m, "reasoning_effort")
		}
	}
	if supports0180 && reqKind == "turn" && !prewarm {
		m["sampling_request_id"] = resolveSamplingRequestID(ids)
		if preds, ok := resolvePredecessorResponseIDs(ids); ok {
			m["predecessor_response_ids"] = preds
		}
	} else {
		delete(m, "sampling_request_id")
		delete(m, "predecessor_response_ids")
	}
	return autoReview
}

func mergeTurnMetadataMap(
	m map[string]any,
	ids TurnIdentity,
	saltedParentThread, saltedParentTurn, saltedRootTurn string,
	subagent, model, reasoningEffort string,
	nowMs int64,
	prewarm, isGuardian bool,
) turnMetaResolved {
	if m == nil {
		m = make(map[string]any, 16)
	} else {
		for k := range m {
			if !knownTurnMetadataKeys[k] || isInternalOnlyTurnMetadataKey(k) {
				delete(m, k)
			}
		}
	}
	rawReqKind, _ := m["request_kind"].(string)
	wasThreadTitle := strings.EqualFold(strings.TrimSpace(rawReqKind), "thread_title") ||
		normalizeThreadSource(m["thread_source"]) == "thread_title"
	reqKind := NormalizeTurnRequestKind(rawReqKind)
	if prewarm {
		reqKind = "prewarm"
		for _, k := range []string{"root_turn_id", "turn_trigger", "turn_started_at_unix_ms", "workspace_kind"} {
			delete(m, k)
		}
	}
	if reqKind == "memory" {
		return buildStage1MemoryTurnMetadata(ids, saltedRootTurn)
	}
	if wasThreadTitle && !prewarm {
		return buildThreadTitleTurnMetadata(ids)
	}

	effHistoryInit := "new"
	if lockedHI, ok := NormalizeHistoryInitialization(ids.LockedHistoryInit); ok {
		effHistoryInit = lockedHI
	} else if hi, ok := NormalizeHistoryInitialization(m["history_initialization"]); ok {
		effHistoryInit = hi
	}

	m["request_kind"] = reqKind
	m["history_initialization"] = effHistoryInit
	m["installation_id"] = ids.InstallationID
	m["session_id"] = ids.SessionID
	m["thread_id"] = ids.ThreadID
	m["window_id"] = ids.WindowID
	m["window_number"] = ids.WindowNumber
	m["context_window_id"] = ids.ContextWindowID
	m["turn_id"] = ids.TurnID
	if prewarm {
		m["turn_id"] = ""
	}
	forkedID := applyTurnMetadataLineageAndTiming(m, ids, effHistoryInit, saltedParentThread, saltedParentTurn, saltedRootTurn, nowMs, prewarm)

	isSubagentTurn := (!isGuardian && subagent != "") || saltedParentThread != ""
	effSandbox := ids.effectiveSandbox()
	finalSandbox := cmp.Or(ids.ExplicitSandbox, effSandbox)
	effSandboxMode := resolveConvergedTurnSandboxMode(finalSandbox, subagent, isGuardian)
	if !isGuardian && ids.bodySandboxMode != "" {
		effSandboxMode = ids.bodySandboxMode
		if effSandboxMode == "danger-full-access" {
			finalSandbox = "none"
		}
	}
	m["sandbox"] = finalSandbox
	m["sandbox_mode"] = effSandboxMode

	applyTurnMetadataSubagentKind(m, subagent, saltedParentThread, isGuardian, isSubagentTurn)
	applyConvergedPersonaSourceFields(m, ids.effectiveOriginator(), subagent, prewarm, isGuardian, isSubagentTurn, wasThreadTitle, ids.hasWorkspaceCue)
	autoReview := applyTurnMetadataAgentAndFlags(m, ids, subagent, saltedParentThread, model, reasoningEffort, reqKind, effSandboxMode, prewarm, isGuardian, isSubagentTurn)
	approvalPolicy, netAccess := resolveConvergedApprovalAndNetwork(effSandboxMode, isGuardian)

	headerJSON := fitTurnMetadataASCII(m, false, effSandbox)
	bodyJSON := fitTurnMetadataASCII(m, true, effSandbox)
	return turnMetaResolved{
		HeaderJSON:         headerJSON,
		BodyJSON:           bodyJSON,
		RequestKind:        reqKind,
		WorkspaceKind:      strings.TrimSpace(gjson.Get(bodyJSON, "workspace_kind").Str),
		SandboxMode:        effSandboxMode,
		ApprovalPolicy:     approvalPolicy,
		SandboxNetwork:     netAccess,
		AutoReviewEnabled:  autoReview,
		HistoryInit:        effHistoryInit,
		ForkedFromThreadID: forkedID,
	}
}
