package bgtelemetry

import (
	"cmp"
	"net/http"
	"strconv"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
)

// TurnWireConfig carries 0.180.0 sandbox, approval, history initialization, image count,
// retry count, rate-limit window, and pre/post sampling breakdown inputs for BuildTurnEventsPayload.
type TurnWireConfig struct {
	InitializationMode      string
	ForkedFromThreadID      string
	WorkspaceKind           string
	ApprovalPolicy          string
	ApprovalsReviewer       string
	GranularApprovalConfig  *GranularApprovalConfig
	SandboxMode             string
	SandboxNetworkAccess    bool
	WindowsMXCOptOut        bool
	AutoReviewEnabled       *bool
	FeatureFlags            map[string]bool
	NumInputImages          int
	BeforeFirstSamplingMs   uint64
	AfterLastSamplingMs     uint64
	LastStepCompletedMs     int64
	SamplingRetryCount      uint32
	UsageLimitWindowMinutes *int
}

func featureFlagBool(cfg TurnWireConfig, key string, defaultVal bool) bool {
	if len(cfg.FeatureFlags) == 0 {
		return defaultVal
	}
	if v, ok := cfg.FeatureFlags[key]; ok {
		return v
	}
	for k, v := range cfg.FeatureFlags {
		if strings.EqualFold(strings.TrimSpace(k), key) {
			return v
		}
	}
	return defaultVal
}

func normalizeThreadInitializationMode(rawMode, forkedFromThreadID string) string {
	switch strings.ToLower(strings.TrimSpace(rawMode)) {
	case "forked", "fork", "warm_fork", "cold_fork":
		return "forked"
	case "resumed", "resume", "cold_resume", "supplied_history":
		return "resumed"
	case "new", "cleared":
		return "new"
	}
	if strings.TrimSpace(forkedFromThreadID) != "" {
		return "forked"
	}
	return "new"
}

func normalizeAnalyticsSandboxPolicy(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "read-only", "read_only":
		return "read_only"
	case "danger-full-access", "danger_full_access", "full-access", "full_access":
		return "full_access"
	case "external-sandbox", "external_sandbox":
		return "external_sandbox"
	default:
		return "workspace_write"
	}
}

func normalizeAnalyticsApprovalPolicy(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "never":
		return "never"
	case "untrusted", "unless-trusted", "unless_trusted":
		return "untrusted"
	case "granular":
		return "granular"
	case "on-failure", "on_failure":
		return "on-failure"
	default:
		return "on-request"
	}
}

// resolveTurnApprovalAndSandbox implements codex-rs 0.180.0 approval/sandbox wire parity:
//   - Subagent turns: approval_policy = "never", approvals_reviewer = "user".
//   - Root turns with workspace_write sandbox (and non-"never" approval policy, unless auto_review disabled):
//     approvals_reviewer = "auto_review" (#68884); full_access / read_only / external_sandbox -> "user".
func resolveTurnApprovalAndSandbox(in TurnAnalyticsInput, effSub bool) (
	sandboxPolicy string, sandboxNet bool, approvalPolicy, approvalsReviewer string, granularCfg *GranularApprovalConfig,
) {
	sandboxPolicy = normalizeAnalyticsSandboxPolicy(in.SandboxMode)
	sandboxNet = in.SandboxNetworkAccess || sandboxPolicy == "full_access"
	if effSub {
		return sandboxPolicy, sandboxNet, "never", "user", nil
	}
	approvalPolicy = normalizeAnalyticsApprovalPolicy(in.ApprovalPolicy)
	if approvalPolicy == "granular" && in.GranularApprovalConfig != nil {
		cp := *in.GranularApprovalConfig
		granularCfg = &cp
	}
	if rev := strings.TrimSpace(in.ApprovalsReviewer); rev != "" {
		return sandboxPolicy, sandboxNet, approvalPolicy, rev, granularCfg
	}
	autoReviewOn := in.AutoReviewEnabled == nil || *in.AutoReviewEnabled
	if sandboxPolicy == "workspace_write" && approvalPolicy != "never" && autoReviewOn {
		approvalsReviewer = "auto_review"
	} else {
		approvalsReviewer = "user"
	}
	return sandboxPolicy, sandboxNet, approvalPolicy, approvalsReviewer, granularCfg
}

func resolveTurnWorkspaceKind(in TurnAnalyticsInput, effSub bool) *string {
	if effSub || strings.EqualFold(strings.TrimSpace(in.RequestKind), "thread_title") ||
		strings.EqualFold(strings.TrimSpace(in.ThreadSource), "thread_title") ||
		strings.EqualFold(strings.TrimSpace(in.ThreadSource), "guardian_review") {
		return nil
	}
	if wk := strings.ToLower(strings.TrimSpace(in.WorkspaceKind)); wk == "project" || wk == "projectless" {
		return &wk
	}
	return persona.ResolveAnalyticsWorkspaceKind(in.Persona, effSub, in.RequestKind, in.ThreadSource)
}

func resolveUsageLimitWindowMinutes(in TurnAnalyticsInput, obs BridgeWireObservation, errKindPtr *string) *int {
	if in.UsageLimitWindowMinutes != nil && *in.UsageLimitWindowMinutes > 0 {
		v := *in.UsageLimitWindowMinutes
		return &v
	}
	if errKindPtr == nil || *errKindPtr != "usage_limit_reached" || obs.RateLimits == nil {
		return nil
	}
	rl := obs.RateLimits
	winInt := func(p *int64) *int {
		if p != nil && *p > 0 {
			v := int(*p)
			return &v
		}
		return nil
	}
	if rl.ReachedType != nil {
		rt := strings.ToLower(strings.TrimSpace(*rl.ReachedType))
		if strings.Contains(rt, "secondary") {
			if w := winInt(rl.SecondaryWindowMinutes); w != nil {
				return w
			}
		}
		if strings.Contains(rt, "primary") {
			if w := winInt(rl.PrimaryWindowMinutes); w != nil {
				return w
			}
		}
	}
	if rl.PrimaryUsedPercent != nil && *rl.PrimaryUsedPercent >= 100 {
		if w := winInt(rl.PrimaryWindowMinutes); w != nil {
			return w
		}
	}
	if rl.SecondaryUsedPercent != nil && *rl.SecondaryUsedPercent >= 100 {
		if w := winInt(rl.SecondaryWindowMinutes); w != nil {
			return w
		}
	}
	if w := winInt(rl.PrimaryWindowMinutes); w != nil {
		return w
	}
	return winInt(rl.SecondaryWindowMinutes)
}

// buildConservedTurnTiming enforces the 6-component duration_ms conservation identity:
// duration_ms == before_first_sampling_ms + sampling_ms + compaction_ms + between_sampling_overhead_ms + tool_blocking_ms + after_last_sampling_ms,
// without counting server-internal ws_timing.overhead_ms in client between_sampling_overhead_ms,
// while strictly guaranteeing sampling_request_count - 1 <= total_tool_call_count and total_tool_call_count == 0 ==> tool_blocking_ms == 0.
func buildConservedTurnTiming(
	in TurnAnalyticsInput, obs BridgeWireObservation,
	completedAtMs int64, durMs uint64, durPtr *uint64, startedSec, completedSec uint64,
	isStandaloneCompact bool, totalToolCalls int,
) TurnTimingParams {
	reqCount := cmp.Or(in.SamplingRequestCount, uint32(1))
	maxAllowedReq := uint32(max(totalToolCalls, 0) + 1)
	if reqCount > maxAllowedReq {
		reqCount = maxAllowedReq
	}
	retryCount := cmp.Or(in.SamplingRetryCount, obs.RetryCount)
	beforeMs := in.BeforeFirstSamplingMs
	if beforeMs == 0 && reqCount <= 1 && obs.PreSamplingMs != nil && *obs.PreSamplingMs > 0 {
		beforeMs = uint64(*obs.PreSamplingMs)
	}
	samplingMs, compactionMs, overheadMs := computeSamplingBreakdown(in, obs, durMs, isStandaloneCompact)
	toolBlockingMs := in.ToolBlockingMs
	if totalToolCalls <= 0 {
		toolBlockingMs = 0
		overheadMs = 0
	}
	afterMs := in.AfterLastSamplingMs
	if afterMs == 0 && in.LastStepCompletedMs > 0 && completedAtMs > in.LastStepCompletedMs {
		afterMs = uint64(completedAtMs - in.LastStepCompletedMs)
	}

	if durPtr != nil {
		reconcileConservedDuration(durMs, reqCount, &beforeMs, &samplingMs, &compactionMs, &overheadMs, &toolBlockingMs, &afterMs)
	}
	return TurnTimingParams{
		BeforeFirstSamplingMs:     beforeMs,
		SamplingMs:                samplingMs,
		CompactionMs:              compactionMs,
		BetweenSamplingOverheadMs: overheadMs,
		ToolBlockingMs:            toolBlockingMs,
		AfterLastSamplingMs:       afterMs,
		SamplingRequestCount:      reqCount,
		SamplingRetryCount:        retryCount,
		DurationMs:                durPtr,
		StartedAt:                 &startedSec,
		CompletedAt:               &completedSec,
	}
}

func reconcileConservedDuration(
	durMs uint64, reqCount uint32,
	beforeMs, samplingMs, compactionMs, overheadMs, toolBlockingMs, afterMs *uint64,
) {
	sum := *beforeMs + *samplingMs + *compactionMs + *overheadMs + *toolBlockingMs + *afterMs
	if sum < durMs {
		residual := durMs - sum
		if reqCount > 1 {
			*overheadMs += residual
		} else {
			*afterMs += residual
		}
		return
	}
	if sum <= durMs {
		return
	}
	excess := sum - durMs
	for _, comp := range []*uint64{afterMs, overheadMs, beforeMs, toolBlockingMs, samplingMs, compactionMs} {
		if excess == 0 {
			break
		}
		sub := min(*comp, excess)
		*comp -= sub
		excess -= sub
	}
}

// isMemoryConsolidationSubagent reports whether the turn belongs to a Stage-2 memory_consolidation
// subagent thread, which official analytics/src/reducer.rs should_track_events DOES track.
func isMemoryConsolidationSubagent(reqKind, threadSrc, subagent string) bool {
	for _, v := range []string{reqKind, threadSrc, subagent} {
		if strings.EqualFold(strings.TrimSpace(v), "memory_consolidation") {
			return true
		}
	}
	return false
}

// isUntrackedMemoryStage1Turn reports whether the turn is a stateless Stage-1 memory extraction
// helper ("memory") rather than a tracked memory_consolidation subagent thread.
func isUntrackedMemoryStage1Turn(reqKind, threadSrc, subagent string) bool {
	if isMemoryConsolidationSubagent(reqKind, threadSrc, subagent) {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(reqKind), "memory") ||
		strings.EqualFold(strings.TrimSpace(threadSrc), "memory")
}

func normalizeAnalyticsThreadSource(threadSrc string) string {
	ts := strings.TrimSpace(threadSrc)
	if strings.EqualFold(ts, "aux_helper") || strings.EqualFold(ts, "helper") {
		return "user"
	}
	return ts
}

// wsFallbackMetricTags returns OTLP codex.transport.fallback_to_http tags ONLY for genuine
// WebSocket transport fallback conditions (handshake 426 / 5xx / 529 / connection failure,
// websocket_message_too_large / HTTP 413, or mid-stream WS transport drop without business 4xx).
// In-stream 400 / 401 / 403 / 429 business errors NEVER emit fallback_to_http.
func wsFallbackMetricTags(obs BridgeWireObservation) (reason, httpStatus string, ok bool) {
	if !strings.EqualFold(obs.Transport, "ws") || isNonTurnObsRequestKind(obs.RequestKind) || obs.IsUnauthorized() {
		return "", "", false
	}
	errCode := strings.ToLower(strings.TrimSpace(obs.ErrorCode))
	if errCode == "websocket_message_too_large" || obs.Status == http.StatusRequestEntityTooLarge ||
		(obs.HTTPErrorStatus != nil && *obs.HTTPErrorStatus == http.StatusRequestEntityTooLarge) {
		return "websocket_message_too_large", "none", true
	}
	if obs.Kind == ObsKindHeaders {
		return wsHandshakeFallbackTags(obs)
	}
	if obs.Kind == ObsKindTurnDone {
		return wsTurnDoneFallbackTags(obs, errCode)
	}
	return "", "", false
}

func wsHandshakeFallbackTags(obs BridgeWireObservation) (string, string, bool) {
	if obs.Status == http.StatusUpgradeRequired {
		return "unexpected_status", "426", true
	}
	if obs.Status == 529 {
		return "server_overloaded", "529", true
	}
	if obs.Status >= 500 {
		return "unexpected_status", strconv.Itoa(obs.Status), true
	}
	if obs.Status == 0 && obs.IsUpstreamFailure() {
		return "connection_failed", "none", true
	}
	return "", "", false
}

func wsTurnDoneFallbackTags(obs BridgeWireObservation, errCode string) (string, string, bool) {
	if obs.Status == http.StatusUpgradeRequired {
		return "unexpected_status", "426", true
	}
	if errCode != "" {
		if errCode == "stream_error" || errCode == "transport_error" || errCode == "connection_closed" {
			return "stream", "none", true
		}
		return "", "", false
	}
	if obs.HTTPErrorStatus != nil && *obs.HTTPErrorStatus >= 400 {
		return "", "", false
	}
	if obs.Status >= 400 && obs.Status < 500 {
		return "", "", false
	}
	if obs.Status == 529 {
		return "server_overloaded", "529", true
	}
	if obs.Status >= 500 {
		return "unexpected_status", strconv.Itoa(obs.Status), true
	}
	if (obs.Status == 0 || (obs.Status == http.StatusSwitchingProtocols && strings.TrimSpace(obs.CompletedStatus) == "")) && obs.IsUpstreamFailure() {
		return "stream", "none", true
	}
	return "", "", false
}
