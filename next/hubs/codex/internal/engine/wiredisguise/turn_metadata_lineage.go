package wiredisguise

import (
	"strconv"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
)

type turnMetaResolved struct {
	HeaderJSON         string
	BodyJSON           string
	RequestKind        string
	WorkspaceKind      string
	SandboxMode        string
	ApprovalPolicy     string
	SandboxNetwork     bool
	AutoReviewEnabled  bool
	HistoryInit        string
	ForkedFromThreadID string
}

// compactionTurnMetadata matches codex-rs CompactionTurnMetadata 5-key struct order
// (codex-rs/core/src/responses_metadata.rs:137-143, analytics/src/facts.rs:460-495).
type compactionTurnMetadata struct {
	Trigger        string `json:"trigger"`
	Reason         string `json:"reason"`
	Implementation string `json:"implementation"`
	Phase          string `json:"phase"`
	Strategy       string `json:"strategy"`
}

func deriveSamplingRequestID(salt, clientSamplingReqID, threadID, turnID string, inputItemCount int, inputTailDigest string) string {
	if trimmed := strings.ToLower(strings.TrimSpace(clientSamplingReqID)); codexprim.IsValidUUID(trimmed) {
		return codexprim.DeterministicUUIDv4(salt, "sampling_req_client", trimmed)
	}
	return codexprim.DeterministicUUIDv4(salt, "sampling_req_step", threadID, turnID, strconv.Itoa(inputItemCount), inputTailDigest)
}

func resolveSamplingRequestID(ids TurnIdentity) string {
	trimmed := strings.TrimSpace(ids.SamplingRequestID)
	if codexprim.IsValidUUID(trimmed) {
		return strings.ToLower(trimmed)
	}
	return deriveSamplingRequestID(
		ids.Salt, ids.ClientSamplingReqID, ids.ThreadID, ids.TurnID, ids.InputItemCount, ids.InputTailDigest,
	)
}

func resolvePredecessorResponseIDs(ids TurnIdentity) ([]string, bool) {
	if !ids.HasPredecessorResponseIDs {
		return nil, false
	}
	out := make([]string, 0, len(ids.PredecessorResponseIDs))
	for _, raw := range ids.PredecessorResponseIDs {
		trimmed := strings.TrimSpace(raw)
		if !codexprim.IsSupportedResponseID(trimmed) {
			return nil, false
		}
		out = append(out, trimmed)
	}
	return out, true
}

func normalizeCompactionMetadata(raw any) compactionTurnMetadata {
	out := compactionTurnMetadata{
		Trigger:        "auto",
		Reason:         "context_limit",
		Implementation: "responses_compaction_v2",
		Phase:          "pre_turn",
		Strategy:       "memento",
	}
	src, ok := raw.(map[string]any)
	if !ok || src == nil {
		return out
	}
	if v, ok := src["trigger"].(string); ok {
		switch s := strings.ToLower(strings.TrimSpace(v)); s {
		case "manual", "auto":
			out.Trigger = s
		}
	}
	if v, ok := src["reason"].(string); ok {
		switch s := strings.ToLower(strings.TrimSpace(v)); s {
		case "user_requested", "context_limit", "model_downshift", "comp_hash_changed":
			out.Reason = s
		}
	}
	if v, ok := src["implementation"].(string); ok {
		switch s := strings.ToLower(strings.TrimSpace(v)); s {
		case "responses", "responses_compaction_v2":
			out.Implementation = s
		}
	}
	if v, ok := src["phase"].(string); ok {
		switch s := strings.ToLower(strings.TrimSpace(v)); s {
		case "standalone_turn", "pre_turn", "mid_turn", "post_turn":
			out.Phase = s
		}
	}
	if v, ok := src["strategy"].(string); ok {
		switch s := strings.ToLower(strings.TrimSpace(v)); s {
		case "memento", "prefix_compaction":
			out.Strategy = s
		}
	}
	return out
}

func isForkHistoryInit(hi string) bool {
	return hi == "warm_fork" || hi == "cold_fork"
}

func resolveConvergedTurnSandboxMode(finalSandbox, subagent string, isGuardian bool) string {
	if finalSandbox == "none" && !isGuardian {
		return "danger-full-access"
	}
	if isGuardian || subagent == "review" || strings.EqualFold(subagent, "memory_consolidation") {
		return "read-only"
	}
	return "workspace-write"
}

func resolveConvergedApprovalAndNetwork(sandboxMode string, isGuardian bool) (approval string, netAccess bool) {
	if sandboxMode == "danger-full-access" {
		return "never", true
	}
	if isGuardian {
		return "never", false
	}
	return "on-request", false
}
