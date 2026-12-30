package bgtelemetry

import (
	"cmp"
	"encoding/json"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
)

const DefaultCriticalPathTimingEnabled = false

// TurnAnalyticsInput supplies turn metadata and aggregated multi-step records to BuildTurnEventsPayload.
type TurnAnalyticsInput struct {
	Persona              persona.Persona
	ThreadID             string
	SessionID            string
	TurnID               string
	RootTurnID           string
	ParentThreadID       string
	Model                string
	MultiAgentVersion    string
	ServiceTier          string
	Effort               string
	Summary              string
	ThreadSource         string
	RequestKind          string
	Subagent             string
	IsSubagent           bool
	IsFirstTurn          bool
	StartedAtMs          int64
	CompletedAtMs        int64
	SamplingRequestCount uint32
	SamplingMs           uint64
	CompactionMs         uint64
	OverheadMs           uint64
	ToolBlockingMs       uint64
	ToolRecords          []simstate.PendingToolRecord
	WebSearchCalls       []simstate.ObservedWebSearchCall
	ImageGenCalls        []simstate.ObservedImageGenCall
	TurnWireConfig
}

func buildAppServerClientMeta(p persona.Persona, omitExperimental bool) AppServerClientMetadata {
	orig := cmp.Or(p.Originator, codexprim.DefaultOriginator)
	spec := persona.ResolvePersonaTelemetrySpec(orig, p.ClientName)
	clientName := cmp.Or(spec.AppServerClient, p.ClientName, orig)
	clientVer := cmp.Or(p.ClientVersion, p.AppVersion, codexprim.DefaultOfficialVersion)
	rpcTransport := cmp.Or(p.RPCTransport, spec.RPCTransport)
	var expPtr *bool
	if omitExperimental {
		rpcTransport = "in_process"
	} else {
		exp := true
		expPtr = &exp
	}
	return AppServerClientMetadata{
		ProductClientID:        orig,
		ClientName:             &clientName,
		ClientVersion:          &clientVer,
		RPCTransport:           rpcTransport,
		ExperimentalAPIEnabled: expPtr,
	}
}

func buildRuntimeMeta(p persona.Persona) RuntimeMetadata {
	return RuntimeMetadata{
		CodexRsVersion:   cmp.Or(p.AppVersion, codexprim.DefaultOfficialVersion),
		RuntimeOS:        cmp.Or(p.RuntimeOS, "linux"),
		RuntimeOSVersion: cmp.Or(p.OSVersion, "24.4.0"),
		RuntimeArch:      p.RuntimeArch(),
	}
}

// BuildThreadInitializedPayloadWithMode serializes a codex_thread_initialized event with initialization_mode and forked_from_thread_id.
func BuildThreadInitializedPayloadWithMode(
	p persona.Persona,
	threadID, sessionID, model, rawThreadSource, parentThreadID, subagent, rawInitMode, forkedFromThreadID string,
	isSubagent bool,
	createdAtSec uint64,
) ([]byte, error) {
	effSub := isSubagent || strings.TrimSpace(subagent) != ""
	threadSrc := persona.ResolveAnalyticsThreadSource(rawThreadSource, subagent, effSub)
	subSrc := persona.ResolveAnalyticsSubagentSource(rawThreadSource, subagent, effSub)
	parentPtr := optionalTrimmedPtr(parentThreadID, false)
	forkedPtr := optionalTrimmedPtr(forkedFromThreadID, false)
	initMode := normalizeThreadInitializationMode(rawInitMode, forkedFromThreadID)
	ev := TrackEventEnvelope{
		EventType: EventThreadInitialized,
		EventParams: ThreadInitializedEventParams{
			ThreadID:           threadID,
			SessionID:          cmp.Or(sessionID, threadID),
			AppServerClient:    buildAppServerClientMeta(p, effSub),
			Runtime:            buildRuntimeMeta(p),
			Model:              cmp.Or(strings.TrimSpace(model), "gpt-5"),
			Ephemeral:          false,
			IsWorktree:         nil,
			ThreadSource:       threadSrc,
			InitializationMode: initMode,
			SubagentSource:     subSrc,
			ParentThreadID:     parentPtr,
			ForkedFromThreadID: forkedPtr,
			CreatedAt:          createdAtSec,
		},
	}
	return json.Marshal(TrackEventsRequest{Events: []TrackEventEnvelope{ev}})
}

func optionalTrimmedPtr(s string, ignoreNone bool) *string {
	v := strings.TrimSpace(s)
	if v == "" || (ignoreNone && v == "none") {
		return nil
	}
	return &v
}

func computeTurnTimings(in TurnAnalyticsInput, obs BridgeWireObservation) (startedAtMs, completedAtMs int64, durMs uint64, durPtr *uint64, startedSec, completedSec uint64) {
	completedAtMs = in.CompletedAtMs
	if in.StartedAtMs > 0 {
		completedAtMs = max(completedAtMs, in.StartedAtMs)
		durMs = uint64(completedAtMs - in.StartedAtMs)
		durPtr = &durMs
	} else if obs.DurationMs != nil && *obs.DurationMs >= 0 {
		durMs = uint64(*obs.DurationMs)
		durPtr = &durMs
	}
	startedAtMs = in.StartedAtMs
	if startedAtMs <= 0 {
		startedAtMs = completedAtMs - int64(durMs)
	}
	startedAtMs = max(startedAtMs, 0)
	completedAtMs = max(completedAtMs, startedAtMs)
	startedSec = uint64(startedAtMs / 1000)
	completedSec = max(uint64(completedAtMs/1000), startedSec)
	return
}

// BuildTurnEventsPayload builds the TrackEventsRequest for a completed non-prewarm turn.
func BuildTurnEventsPayload(in TurnAnalyticsInput, obs BridgeWireObservation) ([]byte, error) {
	effSub := in.IsSubagent || strings.TrimSpace(in.Subagent) != ""
	appClient := buildAppServerClientMeta(in.Persona, false)
	rtMeta := buildRuntimeMeta(in.Persona)
	threadSrc := persona.ResolveAnalyticsThreadSource(in.ThreadSource, in.Subagent, effSub)
	subSrc := persona.ResolveAnalyticsSubagentSource(in.ThreadSource, in.Subagent, effSub)

	parentPtr := optionalTrimmedPtr(in.ParentThreadID, false)
	// [P2-1] RootTurnID fallback: use cmp.Or(in.RootTurnID, in.TurnID) so root_turn_id is never null when turn_id exists.
	rootTurn := cmp.Or(strings.TrimSpace(in.RootTurnID), strings.TrimSpace(in.TurnID))
	rootPtr := optionalTrimmedPtr(rootTurn, false)
	modelPtr := optionalTrimmedPtr(in.Model, false)
	effortPtr := optionalTrimmedPtr(in.Effort, true)
	summaryPtr := optionalTrimmedPtr(in.Summary, true)

	startedAtMs, completedAtMs, durMs, durPtr, startedSec, completedSec := computeTurnTimings(in, obs)
	statusStr, errKindPtr, turnErrVal, httpStatusPtr := resolveAnalyticsTurnOutcome(obs)
	usageLimitWinPtr := resolveUsageLimitWindowMinutes(in, obs, errKindPtr)

	isStandaloneCompact := isStandaloneCompactionKind(obs.RequestKind) || isStandaloneCompactionKind(in.RequestKind)
	isCompaction := obs.CompactionCompleted || isStandaloneCompact

	rawToolRecords := coalesceToolRecords(in, obs, startedAtMs, completedAtMs)
	sanitizedTools := sanitizeToolsObservation(obs.Tools, obs.ObservedTools, rawToolRecords)
	toolRecords := filterReportableToolRecords(rawToolRecords)
	toolCounts := buildTurnToolCounts(sanitizedTools)
	totalReportableTools := 0
	if sanitizedTools != nil {
		totalReportableTools = sanitizedTools.Total
	}
	timingParams := buildConservedTurnTiming(in, obs, completedAtMs, durMs, durPtr, startedSec, completedSec, isStandaloneCompact, totalReportableTools)
	tokCounts, compCachedTok, compWriteTok := buildTurnTokenUsage(obs.Usage)

	triggerPtr := persona.ResolveAnalyticsTurnTrigger(in.Persona, effSub, in.RequestKind, in.ThreadSource)
	workspaceKindPtr := persona.ResolveAnalyticsWorkspaceKind(in.Persona, effSub, in.RequestKind, in.ThreadSource)
	sandboxPolicy, sandboxNet, approvalPolicy, approvalsReviewer, granularCfg := resolveTurnApprovalAndSandbox(in, effSub)
	collabMode := "default"
	initMode := normalizeThreadInitializationMode(in.InitializationMode, in.ForkedFromThreadID)
	multiAgentVer := cmp.Or(strings.TrimSpace(in.MultiAgentVersion), simstate.MultiAgentVersionForModel(in.Model))
	steerZero := 0
	emptyPlugins := []string{}
	sessID := cmp.Or(in.SessionID, in.ThreadID)

	turnParams := CodexTurnEventParams{
		TurnCriticalPathParams: TurnCriticalPathParams{CriticalPathStatus: "disabled"},
		TurnIdentityParams: TurnIdentityParams{
			ThreadID: in.ThreadID, SessionID: sessID, TurnID: in.TurnID,
			ActivePluginIDsAtTurnStart: &emptyPlugins, RootTurnID: rootPtr, TurnTrigger: triggerPtr,
			AppServerClient: appClient, Runtime: rtMeta, ThreadSource: threadSrc,
			InitializationMode: initMode, SubagentSource: subSrc, ParentThreadID: parentPtr,
		},
		TurnConfigParams: TurnConfigParams{
			Model: modelPtr, ModelProvider: "openai", SandboxPolicy: &sandboxPolicy,
			ReasoningEffort: effortPtr, ReasoningSummary: summaryPtr,
			ServiceTier:            cmp.Or(strings.TrimSpace(in.ServiceTier), "default"),
			ApprovalPolicy:         approvalPolicy,
			GranularApprovalConfig: granularCfg,
			ApprovalsReviewer:      approvalsReviewer,
			GuardianV2Enabled:      featureFlagBool(in.TurnWireConfig, "guardianv2", false),
			MultiAgentVersion:      multiAgentVer,
			SandboxNetworkAccess:   sandboxNet,
			WindowsMXCOptOut:       in.WindowsMXCOptOut,
			CollaborationMode:      &collabMode,
			WorkspaceKind:          workspaceKindPtr,
			NumInputImages:         max(in.NumInputImages, 0),
			ImagePreparations:      []ImagePreparationMetadata{},
			IsFirstTurn:            in.IsFirstTurn,
		},
		TurnOutcomeParams: TurnOutcomeParams{
			Status: &statusStr, TurnError: turnErrVal, CodexErrorKind: errKindPtr,
			CodexErrorHTTPStatusCode: httpStatusPtr, UsageLimitWindowMinutes: usageLimitWinPtr,
			SteerCount: &steerZero,
		},
		TurnToolCountsParams: toolCounts,
		TurnTokenUsageParams: tokCounts,
		TurnTimingParams:     timingParams,
	}

	ctx := toolBuildContext{
		in: in, obs: obs, sessID: sessID, rootPtr: rootPtr, parentPtr: parentPtr,
		threadSrc: threadSrc, subSrc: subSrc, triggerPtr: triggerPtr,
		modelPtr: modelPtr, effortPtr: effortPtr, appClient: appClient, rtMeta: rtMeta,
		startedAtMs: startedAtMs, completedAtMs: completedAtMs, durPtr: durPtr, statusStr: statusStr,
	}
	events := make([]TrackEventEnvelope, 0, 3+len(toolRecords))
	if isCompaction {
		events = append(events, buildCompactionEvent(ctx, isStandaloneCompact, errKindPtr, httpStatusPtr, usageLimitWinPtr, compCachedTok, compWriteTok, startedSec, completedSec))
	}
	events = appendToolDetailEvents(events, toolRecords, ctx)
	events = appendWebSearchEvents(events, ctx)
	events = appendImageGenerationEvents(events, ctx)
	events = append(events, TrackEventEnvelope{EventType: EventTurn, EventParams: turnParams})
	return json.Marshal(TrackEventsRequest{Events: events})
}

func isStandaloneCompactionKind(kind string) bool {
	k := strings.ToLower(strings.TrimSpace(kind))
	return k == "compact" || k == "compaction"
}

func computeSamplingBreakdown(in TurnAnalyticsInput, obs BridgeWireObservation, durMs uint64, isStandaloneCompact bool) (samplingMs, compactionMs, overheadMs uint64) {
	samplingMs, compactionMs, overheadMs = in.SamplingMs, in.CompactionMs, in.OverheadMs
	if samplingMs != 0 || compactionMs != 0 {
		return
	}
	stepDur := durMs
	if obs.DurationMs != nil && *obs.DurationMs >= 0 {
		stepDur = uint64(*obs.DurationMs)
	}
	if isStandaloneCompact {
		compactionMs = stepDur
	} else {
		samplingMs = stepDur
	}
	return
}

func buildTurnToolCounts(t *simstate.ToolsObservation) TurnToolCountsParams {
	var total, shell, file, mcp, dyn, sub, web, img int
	if t != nil {
		total, shell, file, mcp = t.Total, t.ShellCommand, t.FileChange, t.MCPTool
		dyn, sub, web, img = t.DynamicTool, t.SubagentTool, t.WebSearch, t.ImageGeneration
	}
	return TurnToolCountsParams{
		TotalToolCallCount: &total, ShellCommandCount: &shell, FileChangeCount: &file, MCPToolCallCount: &mcp,
		DynamicToolCallCount: &dyn, SubagentToolCallCount: &sub, WebSearchCount: &web, ImageGenerationCount: &img,
	}
}

func buildTurnTokenUsage(u *simstate.UsageObservation) (TurnTokenUsageParams, *int64, *int64) {
	var uVal simstate.UsageObservation
	var compCached, compWrite *int64
	if u != nil {
		uVal = *u
		c, cw := u.CachedInputTokens, u.CacheWriteInputTokens
		compCached, compWrite = &c, &cw
	}
	inTok, cachedTok, writeTok := uVal.InputTokens, uVal.CachedInputTokens, uVal.CacheWriteInputTokens
	outTok, rsTok, totTok := uVal.OutputTokens, uVal.ReasoningOutputTokens, uVal.TotalTokens
	return TurnTokenUsageParams{
		InputTokens: &inTok, CachedInputTokens: &cachedTok, CacheWriteInputTokens: &writeTok,
		OutputTokens: &outTok, ReasoningOutputTokens: &rsTok, TotalTokens: &totTok,
	}, compCached, compWrite
}

func buildCompactionEvent(
	ctx toolBuildContext, isStandalone bool, errKindPtr *string, httpStatusPtr, usageLimitWinPtr *int,
	compCachedTok, compWriteTok *int64, startedSec, completedSec uint64,
) TrackEventEnvelope {
	compStatus := "completed"
	switch ctx.statusStr {
	case "failed":
		compStatus = "failed"
	case "interrupted":
		compStatus = "interrupted"
	}
	beforeTok, afterTok, summaryPtr := resolveCompactionTokenCounts(ctx.obs, isStandalone, compStatus)
	compTrigger, compReason, compPhase := "auto", "context_limit", "mid_turn"
	if isStandalone {
		compTrigger, compReason, compPhase = "manual", "user_requested", "standalone_turn"
	}
	return TrackEventEnvelope{
		EventType: EventCompaction,
		EventParams: CodexCompactionEventParams{
			ThreadID: ctx.in.ThreadID, SessionID: ctx.sessID, TurnID: ctx.in.TurnID,
			AppServerClient: ctx.appClient, Runtime: ctx.rtMeta,
			ThreadSource: ctx.threadSrc, SubagentSource: ctx.subSrc, ParentThreadID: ctx.parentPtr,
			Trigger: compTrigger, Reason: compReason, Implementation: "responses_compaction_v2",
			Phase: compPhase, Strategy: "memento", Status: compStatus,
			CodexErrorKind: errKindPtr, CodexErrorHTTPStatusCode: httpStatusPtr,
			UsageLimitWindowMinutes:   usageLimitWinPtr,
			ActiveContextTokensBefore: beforeTok, ActiveContextTokensAfter: afterTok,
			CompactionSummaryTokens: summaryPtr,
			CachedInputTokens:       compCachedTok, CacheWriteInputTokens: compWriteTok,
			StartedAt: startedSec, CompletedAt: completedSec, DurationMs: ctx.durPtr,
		},
	}
}

func resolveCompactionTokenCounts(obs BridgeWireObservation, isStandalone bool, compStatus string) (beforeTok, afterTok int64, summaryPtr *int64) {
	if obs.CompactionSummaryTokens != nil {
		v := max(*obs.CompactionSummaryTokens, 0)
		summaryPtr = &v
	}
	if obs.Usage != nil {
		beforeTok = max(obs.Usage.InputTokens, 0)
		if isStandalone && compStatus == "completed" && summaryPtr == nil {
			s := max(obs.Usage.OutputTokens, 0)
			summaryPtr = &s
		}
	}
	if obs.CompactionTokensBefore != nil {
		beforeTok = max(*obs.CompactionTokensBefore, 0)
	}
	if obs.CompactionTokensAfter != nil {
		return beforeTok, max(*obs.CompactionTokensAfter, 0), summaryPtr
	}
	if compStatus != "completed" {
		return beforeTok, beforeTok, nil
	}
	if isStandalone && obs.Usage != nil && obs.Usage.CachedInputTokens > 0 && obs.Usage.CachedInputTokens < beforeTok {
		sum := int64(0)
		if summaryPtr != nil {
			sum = *summaryPtr
		}
		return beforeTok, min(obs.Usage.CachedInputTokens+sum, beforeTok), summaryPtr
	}
	return beforeTok, 0, summaryPtr
}
