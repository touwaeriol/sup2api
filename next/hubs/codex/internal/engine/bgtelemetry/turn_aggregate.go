package bgtelemetry

import (
	"cmp"
	"slices"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
)

func mergeStepIntoAggregate(agg *simstate.PendingTurnAggregate, obs BridgeWireObservation, nowMs int64) {
	effNowMs := max(nowMs, agg.StartedAtMs)
	curStepReportable := reportableObsToolTotal(obs) > 0 ||
		len(obs.WebSearchCalls) > 0 || len(obs.ImageGenCalls) > 0 ||
		len(obs.WebSearchIDs) > 0 || len(obs.ImageGenerationIDs) > 0

	var stepDur uint64
	if obs.DurationMs != nil && *obs.DurationMs > 0 {
		stepDur = uint64(*obs.DurationMs)
	}
	stepStartMs := effNowMs - int64(stepDur)
	if agg.SamplingRequestCount == 0 {
		agg.SamplingRequestCount = 1
	} else if agg.LastStepHadReportableWork {
		// [MF-03] Only increment SamplingRequestCount and ToolBlockingMs across steps when the
		// preceding step had reportable first-party tool work, preserving reducer.rs invariant
		// sampling_request_count - 1 <= total_tool_call_count and total_tool_call_count == 0 ==> tool_blocking_ms == 0.
		agg.SamplingRequestCount++
		addInterStepBlockingToAggregate(agg, obs.PreSamplingMs, stepStartMs)
	} else if agg.LastStepCompletedMs > 0 && stepStartMs > agg.LastStepCompletedMs && agg.StartedAtMs > 0 {
		foldedGap := stepStartMs - agg.LastStepCompletedMs
		agg.StartedAtMs = min(agg.StartedAtMs+foldedGap, stepStartMs)
	}
	agg.SamplingRetryCount += obs.RetryCount
	agg.LastStepCompletedMs = max(effNowMs, agg.LastStepCompletedMs)
	agg.LastStepHadReportableWork = curStepReportable

	if agg.FirstTTFTMs == nil {
		if obs.WSTiming != nil && obs.WSTiming.EngineServiceTTFTMs != nil && *obs.WSTiming.EngineServiceTTFTMs >= 0 {
			v := int64(*obs.WSTiming.EngineServiceTTFTMs)
			agg.FirstTTFTMs = &v
		} else if obs.TTFTMs != nil && *obs.TTFTMs >= 0 {
			v := *obs.TTFTMs
			agg.FirstTTFTMs = &v
		}
	}

	if strings.EqualFold(obs.RequestKind, "compaction") || strings.EqualFold(obs.RequestKind, "compact") {
		agg.CompactionMs += stepDur
		agg.CompactionCompleted = true
	} else {
		agg.SamplingMs += stepDur
	}
	if obs.CompactionCompleted {
		agg.CompactionCompleted = true
	}

	respID := strings.TrimSpace(obs.ResponseID)
	stampSubsequentResponseID(agg, respID)
	mergeStepUsageAndToolTotals(agg, obs)
	mergeObservedToolsIntoAggregate(agg, obs, respID, effNowMs)
	mergeObservedMediaCallsIntoAggregate(agg, obs, respID)
}

func addInterStepBlockingToAggregate(agg *simstate.PendingTurnAggregate, preSamplingMs *int64, stepStartMs int64) {
	if agg.LastStepCompletedMs <= 0 || stepStartMs <= agg.LastStepCompletedMs {
		return
	}
	gap := uint64(stepStartMs - agg.LastStepCompletedMs)
	if preSamplingMs != nil && *preSamplingMs > 0 {
		stepPre := min(uint64(*preSamplingMs), gap)
		agg.OverheadMs += stepPre
		agg.ToolBlockingMs += gap - stepPre
		return
	}
	agg.ToolBlockingMs += gap
}

func stampSubsequentResponseID(agg *simstate.PendingTurnAggregate, respID string) {
	if respID == "" {
		return
	}
	agg.LastResponseID = respID
	for i := range agg.PendingTools {
		if agg.PendingTools[i].Resolved && agg.PendingTools[i].OriginatingResponseID != respID && agg.PendingTools[i].SubsequentResponseID == "" {
			agg.PendingTools[i].SubsequentResponseID = respID
		}
	}
	for i := range agg.WebSearchCalls {
		c := &agg.WebSearchCalls[i]
		if c.OriginatingResponseID != "" && c.OriginatingResponseID != respID && c.SubsequentResponseID == "" {
			c.SubsequentResponseID = respID
		}
	}
	for i := range agg.ImageGenCalls {
		c := &agg.ImageGenCalls[i]
		if c.OriginatingResponseID != "" && c.OriginatingResponseID != respID && c.SubsequentResponseID == "" {
			c.SubsequentResponseID = respID
		}
	}
}

func mergeStepUsageAndToolTotals(agg *simstate.PendingTurnAggregate, obs BridgeWireObservation) {
	if obs.Usage != nil {
		agg.HasUsage = true
		agg.Usage.InputTokens += obs.Usage.InputTokens
		agg.Usage.CachedInputTokens += obs.Usage.CachedInputTokens
		agg.Usage.CacheWriteInputTokens += obs.Usage.CacheWriteInputTokens
		agg.Usage.OutputTokens += obs.Usage.OutputTokens
		agg.Usage.ReasoningOutputTokens += obs.Usage.ReasoningOutputTokens
		agg.Usage.TotalTokens += obs.Usage.TotalTokens
	}
	if obs.Tools != nil {
		st := sanitizeToolsObservation(obs.Tools, obs.ObservedTools, nil)
		agg.Tools.Total += st.Total
		agg.Tools.ShellCommand += st.ShellCommand
		agg.Tools.FileChange += st.FileChange
		agg.Tools.MCPTool += st.MCPTool
		agg.Tools.DynamicTool += st.DynamicTool
		agg.Tools.SubagentTool += st.SubagentTool
		agg.Tools.WebSearch += st.WebSearch
		agg.Tools.ImageGeneration += st.ImageGeneration
		if st.WebSearchQueryPresent {
			agg.Tools.WebSearchQueryPresent = true
		}
		if st.ImageRevisedPromptPresent {
			agg.Tools.ImageRevisedPromptPresent = true
		}
	}
}

func countObservedMCPBreakdown(observed []ObservedToolCall, records []simstate.PendingToolRecord) (fpMCP, privMCP, itemLen int) {
	if len(records) > 0 {
		for _, r := range records {
			cat, canon := ClassifyObservedTool(r.Kind, r.Namespace, r.ToolName)
			if cat != ToolCategoryMCP {
				continue
			}
			if IsFirstPartyCodexMCPServer(r.ServerName, canon) {
				fpMCP++
			} else {
				privMCP++
			}
		}
		return fpMCP, privMCP, len(records)
	}
	for _, ot := range observed {
		cat, canon := ClassifyObservedTool(ot.Kind, ot.Namespace, ot.Name)
		if cat != ToolCategoryMCP {
			continue
		}
		if IsFirstPartyCodexMCPServer(ot.ServerName, canon) {
			fpMCP++
		} else {
			privMCP++
		}
	}
	return fpMCP, privMCP, len(observed)
}

func sanitizeToolsObservation(
	t *simstate.ToolsObservation, observed []ObservedToolCall, records []simstate.PendingToolRecord,
) *simstate.ToolsObservation {
	if t == nil {
		return nil
	}
	out := *t
	removedDyn := max(out.DynamicTool, 0)
	out.DynamicTool = 0
	removedMCP := 0
	if out.MCPTool > 0 {
		fpMCP, privMCP, itemLen := countObservedMCPBreakdown(observed, records)
		if itemLen >= simstate.MaxPendingToolsStored && fpMCP > 0 {
			removedMCP = min(out.MCPTool, privMCP)
		} else {
			removedMCP = max(out.MCPTool-min(out.MCPTool, fpMCP), 0)
		}
		out.MCPTool = max(out.MCPTool-removedMCP, 0)
	} else {
		out.MCPTool = 0
	}
	out.Total = max(out.Total-removedDyn-removedMCP, 0)
	return &out
}

func reportableObsToolTotal(obs BridgeWireObservation) int {
	if obs.Tools != nil {
		return sanitizeToolsObservation(obs.Tools, obs.ObservedTools, nil).Total
	}
	tot := 0
	for _, ot := range obs.ObservedTools {
		cat, canon := ClassifyObservedTool(ot.Kind, ot.Namespace, ot.Name)
		if cat != ToolCategoryDynamic && (cat != ToolCategoryMCP || IsFirstPartyCodexMCPServer(ot.ServerName, canon)) {
			tot++
		}
	}
	return tot
}

func mergeObservedToolsIntoAggregate(agg *simstate.PendingTurnAggregate, obs BridgeWireObservation, respID string, effNowMs int64) {
	for _, ot := range obs.ObservedTools {
		cat, canon := ClassifyObservedTool(ot.Kind, ot.Namespace, ot.Name)
		if cat == ToolCategoryDynamic || (cat == ToolCategoryMCP && !IsFirstPartyCodexMCPServer(ot.ServerName, canon)) {
			continue
		}
		cid := strings.TrimSpace(ot.CallID)
		if cid == "" || len(agg.PendingTools) >= simstate.MaxPendingToolsStored {
			continue
		}
		if slices.ContainsFunc(agg.PendingTools, func(cur simstate.PendingToolRecord) bool {
			return strings.EqualFold(cur.CallID, cid)
		}) {
			continue
		}
		agg.PendingTools = append(agg.PendingTools, simstate.PendingToolRecord{
			CallID:                cid,
			ToolName:              cmp.Or(strings.TrimSpace(ot.Name), "tool"),
			Namespace:             strings.TrimSpace(ot.Namespace),
			Kind:                  strings.TrimSpace(ot.Kind),
			ServerName:            strings.TrimSpace(ot.ServerName),
			ServerOrigin:          strings.TrimSpace(ot.ServerOrigin),
			ReceiverThreadCount:   ot.ReceiverThreadCount,
			TargetAgent:           ot.TargetAgent,
			OriginatingResponseID: respID,
			StartedAtMs:           effNowMs,
		})
		if obs.Tools == nil {
			incrementToolCountByCategory(&agg.Tools, cat)
		}
	}
}

// incrementToolCountByCategory uses pre-classified category ([P2-2]) so control and builtin_harness
// tools increment Total ONLY and are NEVER miscounted as DynamicTool!
func incrementToolCountByCategory(t *simstate.ToolsObservation, cat string) {
	if cat == ToolCategoryDynamic {
		return
	}
	t.Total++
	switch cat {
	case ToolCategoryCommand:
		t.ShellCommand++
	case ToolCategoryFileChange:
		t.FileChange++
	case ToolCategoryMCP:
		t.MCPTool++
	case ToolCategoryCollab:
		t.SubagentTool++
	case ToolCategoryWebSearch:
		t.WebSearch++
	case ToolCategoryImageGen:
		t.ImageGeneration++
	case ToolCategoryControl, ToolCategoryBuiltinHarness:
		// Control and built-in harness tools increment Total only.
	}
}

func mergeObservedMediaCallsIntoAggregate(agg *simstate.PendingTurnAggregate, obs BridgeWireObservation, respID string) {
	for _, wsc := range obs.WebSearchCalls {
		if wsc.ID == "" || len(agg.WebSearchCalls) >= simstate.MaxPendingToolsStored {
			continue
		}
		if wsc.OriginatingResponseID == "" {
			wsc.OriginatingResponseID = respID
		}
		if !slices.ContainsFunc(agg.WebSearchCalls, func(cur simstate.ObservedWebSearchCall) bool { return cur.ID == wsc.ID }) {
			agg.WebSearchCalls = append(agg.WebSearchCalls, wsc)
		}
	}
	for _, igc := range obs.ImageGenCalls {
		if igc.CallID == "" || len(agg.ImageGenCalls) >= simstate.MaxPendingToolsStored {
			continue
		}
		if igc.OriginatingResponseID == "" {
			igc.OriginatingResponseID = respID
		}
		if !slices.ContainsFunc(agg.ImageGenCalls, func(cur simstate.ObservedImageGenCall) bool { return cur.CallID == igc.CallID }) {
			agg.ImageGenCalls = append(agg.ImageGenCalls, igc)
		}
	}
	for _, id := range obs.WebSearchIDs {
		if len(agg.WebSearchIDs) < simstate.MaxPendingToolsStored && !slices.Contains(agg.WebSearchIDs, id) {
			agg.WebSearchIDs = append(agg.WebSearchIDs, id)
		}
	}
	for _, id := range obs.ImageGenerationIDs {
		if len(agg.ImageGenerationIDs) < simstate.MaxPendingToolsStored && !slices.Contains(agg.ImageGenerationIDs, id) {
			agg.ImageGenerationIDs = append(agg.ImageGenerationIDs, id)
		}
	}
}

func applyAggregateToObs(obs BridgeWireObservation, agg *simstate.PendingTurnAggregate, nowMs int64) BridgeWireObservation {
	out := obs
	if agg.FirstTTFTMs != nil {
		v := *agg.FirstTTFTMs
		out.TTFTMs = &v
	}
	effNow := max(nowMs, agg.StartedAtMs)
	if agg.StartedAtMs > 0 {
		totalDur := effNow - agg.StartedAtMs
		out.DurationMs = &totalDur
	}
	if agg.HasUsage {
		u := agg.Usage
		out.Usage = &u
	} else {
		out.Usage = nil
	}
	out.Tools = sanitizeToolsObservation(&agg.Tools, nil, agg.PendingTools)
	out.ObservedTools = nil
	out.WebSearchCalls = agg.WebSearchCalls
	out.ImageGenCalls = agg.ImageGenCalls
	out.WebSearchIDs = agg.WebSearchIDs
	out.ImageGenerationIDs = agg.ImageGenerationIDs
	out.CompactionCompleted = agg.CompactionCompleted
	if out.ResponseID == "" {
		out.ResponseID = agg.LastResponseID
	}
	return out
}

func buildSupersededTurnAnalytics(accountID int64, threadID string, agg *simstate.PendingTurnAggregate, p persona.Persona, nowMs int64) ([]byte, string, int64, error) {
	effThreadID := cmp.Or(agg.ThreadID, threadID)
	cappedNow := nowMs
	if agg.LastStepCompletedMs > 0 {
		cappedNow = min(nowMs, agg.LastStepCompletedMs+MaxPendingTurnIdleMs)
	}
	completedMs := max(cappedNow, agg.LastStepCompletedMs, agg.StartedAtMs)
	e2eMs := max(completedMs-agg.StartedAtMs, 0)
	sessionSrc := persona.ResolveOTLPSessionSourceWithDepth(p, agg.ThreadSource, agg.Subagent, agg.ParentThreadID, agg.IsSubagent, max(agg.SubagentDepth, 1))
	obs := applyAggregateToObs(BridgeWireObservation{
		Kind: ObsKindTurnDone, Status: 200, AccountID: accountID, ThreadID: effThreadID,
		TurnID: agg.TurnID, RequestKind: agg.RequestKind, CompletedStatus: "interrupted",
	}, agg, completedMs)
	payload, err := BuildTurnEventsPayload(TurnAnalyticsInput{
		Persona: p, ThreadID: effThreadID, SessionID: cmp.Or(agg.SessionID, effThreadID),
		TurnID: agg.TurnID, RootTurnID: agg.RootTurnID, ParentThreadID: agg.ParentThreadID,
		Model: agg.Model, MultiAgentVersion: agg.MultiAgentVersion,
		ServiceTier: cmp.Or(agg.ServiceTier, "default"), Effort: agg.Effort, Summary: agg.Summary,
		ThreadSource: agg.ThreadSource, RequestKind: agg.RequestKind,
		Subagent: agg.Subagent, IsSubagent: agg.IsSubagent, IsFirstTurn: agg.IsFirstTurn,
		StartedAtMs: agg.StartedAtMs, CompletedAtMs: completedMs,
		SamplingRequestCount: agg.SamplingRequestCount, SamplingMs: agg.SamplingMs,
		CompactionMs: agg.CompactionMs, OverheadMs: agg.OverheadMs, ToolBlockingMs: agg.ToolBlockingMs,
		ToolRecords: agg.PendingTools, WebSearchCalls: agg.WebSearchCalls, ImageGenCalls: agg.ImageGenCalls,
		TurnWireConfig: TurnWireConfig{
			InitializationMode:    agg.WireConfig.HistoryInit,
			ForkedFromThreadID:    agg.WireConfig.ForkedFromThreadID,
			WorkspaceKind:         agg.WireConfig.WorkspaceKind,
			ApprovalPolicy:        agg.WireConfig.ApprovalPolicy,
			SandboxMode:           agg.WireConfig.SandboxMode,
			SandboxNetworkAccess:  agg.WireConfig.SandboxNetworkAccess,
			AutoReviewEnabled:     agg.WireConfig.AutoReviewEnabled,
			NumInputImages:        agg.NumInputImages,
			BeforeFirstSamplingMs: agg.WireConfig.BeforeFirstSamplingMs,
			LastStepCompletedMs:   agg.LastStepCompletedMs,
			SamplingRetryCount:    agg.SamplingRetryCount,
		},
	}, obs)
	return payload, sessionSrc, e2eMs, err
}
