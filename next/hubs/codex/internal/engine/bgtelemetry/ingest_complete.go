package bgtelemetry

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
)

type resolvedObsSessionMeta struct {
	model     string
	threadSrc string
	subagent  string
	parentThr string
	isSub     bool
	subDepth  int
	sessSrc   string
}

func resolveObsSessionSource(per persona.Persona, rec *activeTurnRecord, meta simstate.ThreadMeta) resolvedObsSessionMeta {
	tSrc := normalizeAnalyticsThreadSource(cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.ThreadSource }), meta.LastThreadSource))
	sub := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.Subagent }), meta.LastSubagent)
	pThr := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.ParentThreadID }), meta.LastParentThread)
	isSub := (rec != nil && rec.IsSubagent) || meta.LastIsSubagent || sub != ""
	subDepth := meta.SubagentDepth
	if rec != nil && rec.SubagentDepth > 0 {
		subDepth = rec.SubagentDepth
	}
	return resolvedObsSessionMeta{
		model:     cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.Model }), meta.LastModel, "gpt-5"),
		threadSrc: tSrc,
		subagent:  sub,
		parentThr: pThr,
		isSub:     isSub,
		subDepth:  subDepth,
		sessSrc:   persona.ResolveOTLPSessionSourceWithDepth(per, tSrc, sub, pThr, isSub, max(subDepth, 1)),
	}
}

func (p *IngestPool) maybeRecordWSFallbackToHTTP(obs BridgeWireObservation, rec *activeTurnRecord, metaThreadID string, now time.Time) {
	reason, httpStatus, ok := wsFallbackMetricTags(obs)
	if !ok {
		return
	}
	auth, per, telemetryOn := p.resolveTurnTelemetryAuth(obs.AccountID, rec)
	defer auth.zero()
	if !telemetryOn || !p.shouldRecordHTTPFallback(obs.AccountID, now.UnixMilli()) {
		return
	}
	var meta simstate.ThreadMeta
	if metaThreadID != "" {
		if rawL1, okL1 := p.store.PeekL1(simstate.KeyThreadMeta(obs.AccountID, metaThreadID)); okL1 && len(rawL1) > 0 {
			_ = json.Unmarshal(rawL1, &meta)
		}
	}
	sm := resolveObsSessionSource(per, rec, meta)
	nowNano := now.UnixNano()
	p.shards.Record(obs.AccountID, now, func(sh *OtelMinuteShard) {
		sh.RecordTransportFallbackToHTTP(per, sm.model, sm.sessSrc, reason, httpStatus, nowNano)
	})
}

func (p *IngestPool) completeTurnTelemetry(
	ctx context.Context, obs BridgeWireObservation, rec *activeTurnRecord, meta simstate.ThreadMeta,
	hasMeta, metaKnown bool, rawMeta []byte, isAux bool, metaThreadID, effectiveThreadID, turnID string,
	failed, rollbackFirst bool, now time.Time, nowMs int64,
) {
	auth, per, telemetryOn := p.resolveTurnTelemetryAuth(obs.AccountID, rec)
	sm := resolveObsSessionSource(per, rec, meta)
	multiAgentVer := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.MultiAgentVersion }), meta.MultiAgentVersion, simstate.MultiAgentVersionForModel(sm.model))
	isPrewarm := (rec != nil && rec.IsPrewarm) || meta.LastIsPrewarm || strings.EqualFold(obs.RequestKind, "prewarm")

	effTurnID := cmp.Or(turnID, recString(rec, func(r *activeTurnRecord) string { return r.TurnID }), meta.LastTurnID)
	effReqKind := cmp.Or(strings.TrimSpace(obs.RequestKind), recString(rec, func(r *activeTurnRecord) string { return r.RequestKind }), meta.LastRequestKind)
	if isMemoryConsolidationSubagent(effReqKind, sm.threadSrc, sm.subagent) && sm.subagent == "" {
		sm.subagent, sm.isSub = "memory_consolidation", true
	}
	isMemStage1 := isUntrackedMemoryStage1Turn(effReqKind, sm.threadSrc, sm.subagent)
	trackedAux := isTrackedAuxAnalyticsTurn(effReqKind, sm.threadSrc, sm.subagent, rec)
	isUntrackedAux := isAux && !trackedAux

	if telemetryOn && !isPrewarm && !isMemStage1 && !isUntrackedAux && !failed {
		p.auth.TouchClientLastActive(ctx, obs.AccountID, nowMs)
	}
	wsConnRecorded := p.turns.HasWSConnectRecorded(obs.AccountID, obs, effTurnID, rec)
	// [MF-06 & MF-01] Suppress orphaned codex_turn_event for ALL untracked auxiliary helpers (whether HTTP 200 or failed),
	// while closing the analytics loop for memory_consolidation subagent threads and telemetry-enabled probes/tests.
	if isPrewarm || effTurnID == "" || isMemStage1 || isUntrackedAux {
		if telemetryOn {
			p.recordUntrackedTurn(obs, per, sm, isPrewarm, wsConnRecorded, now)
		}
		if hasMeta {
			_ = p.syncThreadMetaObsCASWithInitial(ctx, obs.AccountID, metaThreadID, obs, failed, rollbackFirst, metaKnown, rawMeta, nowMs)
		}
		auth.zero()
		return
	}

	wsDisconnect := isRetryableWSDisconnectObs(obs, failed)
	if wsDisconnect && p.turns.HasOtherActiveAttempt(obs.AccountID, metaThreadID, effectiveThreadID, effTurnID) {
		p.turns.AddSamplingRetry(obs.AccountID, effTurnID, 1, nowMs)
		if telemetryOn {
			p.recordUntrackedTurn(obs, per, sm, isPrewarm, wsConnRecorded, now)
		}
		auth.zero()
		return
	}

	holdPending := telemetryOn && !isAux && !failed && strings.EqualFold(strings.TrimSpace(obs.CompletedStatus), "completed") && obs.HasPendingToolCalls
	wireSt := p.turns.ResolveWireState(obs.AccountID, effTurnID, rec, false)
	if obs.RateLimits == nil && wireSt.LastRateLimits != nil {
		obs.RateLimits = wireSt.LastRateLimits
	}
	finalAgg, isFirstStep, emitTTFT, emitTTFM := p.commitTurnAggregateCAS(ctx, obs, turnAggregateCommitInput{
		rec:               rec,
		meta:              meta,
		wireSt:            wireSt,
		hasMeta:           hasMeta,
		metaKnown:         metaKnown,
		rawMeta:           rawMeta,
		metaThreadID:      metaThreadID,
		effectiveThreadID: effectiveThreadID,
		effTurnID:         effTurnID,
		model:             sm.model,
		multiAgentVer:     multiAgentVer,
		effThreadSrc:      sm.threadSrc,
		effReqKind:        effReqKind,
		effSub:            sm.subagent,
		effParentThr:      sm.parentThr,
		effIsSub:          sm.isSub,
		effSubDepth:       sm.subDepth,
		failed:            failed,
		rollbackFirst:     rollbackFirst,
		holdPending:       holdPending,
		nowMs:             nowMs,
	})
	if !holdPending {
		wireSt = p.turns.ResolveWireState(obs.AccountID, effTurnID, rec, true)
	} else {
		wireSt = p.turns.ResolveWireState(obs.AccountID, effTurnID, rec, false)
	}

	completedMs := max(nowMs, finalAgg.StartedAtMs)
	if telemetryOn {
		p.recordCompletedTurnOTLPMetrics(obs, rec, per, &finalAgg, isPrewarm, isFirstStep, emitTTFT, emitTTFM, !holdPending, failed, wireSt.wsConnectRecorded || wsConnRecorded, completedMs, now)
	}
	if holdPending || !telemetryOn || auth.AccessToken == "" {
		auth.zero()
		return
	}
	cancelFlag, claimed := p.turns.ClaimTerminalTurnEmission(obs.AccountID, cmp.Or(effectiveThreadID, finalAgg.ThreadID), effTurnID, wsDisconnect, nowMs)
	if !claimed {
		auth.zero()
		return
	}

	payload, err := buildCompletedTurnPayload(obs, per, &finalAgg, wireSt, meta, effectiveThreadID, completedMs)
	if err != nil {
		auth.zero()
		return
	}
	var guardianPayload []byte
	if isGuardianSubagentTurn(finalAgg.Subagent, finalAgg.ThreadSource, effReqKind) && finalAgg.ParentThreadID != "" {
		if pSess, pTurn, pRoot, knownParent := p.lookupKnownParentThreadLineage(ctx, obs.AccountID, finalAgg.ParentThreadID, rec); knownParent {
			guardianPayload, _ = BuildGuardianReviewPayload(per, finalAgg.ParentThreadID, pSess, pTurn, pRoot, &finalAgg, obs, completedMs)
		}
	}
	acctID := obs.AccountID
	p.sender.EnqueueHTTP(acctID, func() { auth.zero() }, func(sctx context.Context) {
		defer auth.zero()
		if cancelFlag != nil && cancelFlag.Load() {
			return
		}
		_, _ = p.auth.PostAnalyticsEvents(sctx, acctID, auth, payload)
		if len(guardianPayload) > 0 {
			_, _ = p.auth.PostAnalyticsEvents(sctx, acctID, auth, guardianPayload)
		}
	})
}

func isRetryableWSDisconnectObs(obs BridgeWireObservation, failed bool) bool {
	if !failed || !strings.EqualFold(obs.Transport, "ws") {
		return false
	}
	if obs.HTTPErrorStatus != nil && *obs.HTTPErrorStatus >= 400 && *obs.HTTPErrorStatus < 500 {
		return false
	}
	if obs.Status >= 400 && obs.Status < 500 && obs.Status != http.StatusUpgradeRequired {
		return false
	}
	ec := strings.ToLower(strings.TrimSpace(obs.ErrorCode))
	return ec == "" || ec == "stream_error" || ec == "transport_error" || ec == "connection_closed"
}

// recordUntrackedTurn counts a turn that belongs to no thread the client would report: prewarms, probes, memory work.
func (p *IngestPool) recordUntrackedTurn(obs BridgeWireObservation, per persona.Persona, sm resolvedObsSessionMeta, isPrewarm, skipWSConnect bool, now time.Time) {
	totTools := reportableObsToolTotal(obs)
	failed := obs.IsUpstreamFailure()
	st := strings.ToLower(strings.TrimSpace(obs.CompletedStatus))
	isFinal := failed || st == "incomplete" || st == "interrupted" || !obs.HasPendingToolCalls
	emitTTFM := obs.TTFMMs != nil && *obs.TTFMMs > 0
	p.shards.Record(obs.AccountID, now, func(sh *OtelMinuteShard) {
		sh.RecordTurnStepMetricsWithExtras(per, sm.model, sm.sessSrc, isPrewarm, obs, true, true, emitTTFM, isFinal, nil, totTools, 0, skipWSConnect, now.UnixNano())
	})
}

// buildCompletedTurnPayload is the analytics payload of a finished turn.
func buildCompletedTurnPayload(
	obs BridgeWireObservation, per persona.Persona, finalAgg *simstate.PendingTurnAggregate, wireSt activeTurnWireState,
	meta simstate.ThreadMeta, effectiveThreadID string, completedMs int64,
) ([]byte, error) {
	autoRev := finalAgg.WireConfig.AutoReviewEnabled
	if autoRev == nil {
		autoRev = wireSt.AutoReviewEnabled
	}
	return BuildTurnEventsPayload(TurnAnalyticsInput{
		Persona: per, ThreadID: cmp.Or(effectiveThreadID, finalAgg.ThreadID),
		SessionID: finalAgg.SessionID, TurnID: finalAgg.TurnID, RootTurnID: finalAgg.RootTurnID,
		ParentThreadID: finalAgg.ParentThreadID, Model: finalAgg.Model,
		MultiAgentVersion: finalAgg.MultiAgentVersion, ServiceTier: finalAgg.ServiceTier,
		Effort: finalAgg.Effort, Summary: finalAgg.Summary, ThreadSource: finalAgg.ThreadSource,
		RequestKind: finalAgg.RequestKind, Subagent: finalAgg.Subagent, IsSubagent: finalAgg.IsSubagent,
		IsFirstTurn: finalAgg.IsFirstTurn, StartedAtMs: finalAgg.StartedAtMs, CompletedAtMs: completedMs,
		SamplingRequestCount: finalAgg.SamplingRequestCount, SamplingMs: finalAgg.SamplingMs,
		CompactionMs: finalAgg.CompactionMs, OverheadMs: finalAgg.OverheadMs, ToolBlockingMs: finalAgg.ToolBlockingMs,
		ToolRecords: finalAgg.PendingTools, WebSearchCalls: finalAgg.WebSearchCalls, ImageGenCalls: finalAgg.ImageGenCalls,
		TurnWireConfig: TurnWireConfig{
			InitializationMode:    cmp.Or(finalAgg.WireConfig.HistoryInit, wireSt.HistoryInit, meta.HistoryInit),
			ForkedFromThreadID:    cmp.Or(finalAgg.WireConfig.ForkedFromThreadID, wireSt.ForkedFromThreadID),
			WorkspaceKind:         cmp.Or(finalAgg.WireConfig.WorkspaceKind, wireSt.WorkspaceKind),
			ApprovalPolicy:        cmp.Or(finalAgg.WireConfig.ApprovalPolicy, wireSt.ApprovalPolicy),
			SandboxMode:           cmp.Or(finalAgg.WireConfig.SandboxMode, wireSt.SandboxMode),
			SandboxNetworkAccess:  finalAgg.WireConfig.SandboxNetworkAccess || wireSt.SandboxNetworkAccess,
			AutoReviewEnabled:     autoRev,
			FeatureFlags:          wireSt.FeatureFlags,
			NumInputImages:        max(wireSt.NumInputImages, finalAgg.NumInputImages),
			BeforeFirstSamplingMs: cmp.Or(finalAgg.WireConfig.BeforeFirstSamplingMs, wireSt.BeforeFirstSamplingMs),
			LastStepCompletedMs:   finalAgg.LastStepCompletedMs,
			SamplingRetryCount:    finalAgg.SamplingRetryCount,
		},
	}, applyAggregateToObs(obs, finalAgg, completedMs))
}

func (p *IngestPool) recordCompletedTurnOTLPMetrics(
	obs BridgeWireObservation,
	rec *activeTurnRecord,
	per persona.Persona,
	finalAgg *simstate.PendingTurnAggregate,
	isPrewarm, isFirstStep, emitTTFT, emitTTFM, isFinal, failed, wsConnectRecorded bool,
	completedMs int64,
	now time.Time,
) {
	var e2eOverride *int64
	if isFinal && finalAgg.StartedAtMs > 0 {
		d := max(completedMs-finalAgg.StartedAtMs, 0)
		if finalAgg.SamplingRequestCount > 1 || obs.DurationMs == nil || d > *obs.DurationMs {
			e2eOverride = &d
		}
	}
	extraStripped := p.turns.ConsumePreStrippedReasoning(obs.AccountID, finalAgg.TurnID, rec)
	aggSrc := persona.ResolveOTLPSessionSourceWithDepth(per, finalAgg.ThreadSource, finalAgg.Subagent, finalAgg.ParentThreadID, finalAgg.IsSubagent, max(finalAgg.SubagentDepth, 1))
	nowNano := now.UnixNano()
	p.shards.Record(obs.AccountID, now, func(sh *OtelMinuteShard) {
		sh.RecordTurnStepMetricsWithExtras(per, finalAgg.Model, aggSrc, isPrewarm, obs, isFirstStep, emitTTFT, emitTTFM, isFinal, e2eOverride, finalAgg.Tools.Total, extraStripped, wsConnectRecorded, nowNano)
		if isFinal {
			sh.RecordCollabToolMetrics(per, finalAgg.Model, aggSrc, finalAgg.MultiAgentVersion, finalAgg.IsSubagent, finalAgg.PendingTools, nowNano)
		}
		if isFinal && simstate.IsMultiAgentSpawnSource(finalAgg.Subagent, finalAgg.ThreadSource, finalAgg.IsSubagent) {
			tKind := "follow_up"
			if rec != nil && rec.MultiAgentTurnKind != "" {
				tKind = rec.MultiAgentTurnKind
			} else if finalAgg.IsFirstTurn {
				tKind = "initial"
			}
			stTag, errKind, abortReason := resolveMultiAgentTerminalTags(obs, failed)
			sh.RecordMultiAgentTurnLifecycle(per, tKind, stTag, errKind, abortReason, nowNano)
		}
	})
}

func (p *IngestPool) stageDrainedObservationOnShutdown(ctx context.Context, obs BridgeWireObservation) {
	if obs.AccountID <= 0 || obs.Kind == ObsKindWSClosed || obs.IsWSUpgradeRequired() {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	now := p.store.Now()
	nowMs := now.UnixMilli()
	if obs.Kind == ObsKindEncItems {
		if !isTestRequestKind(obs.RequestKind) && len(obs.EncItems) > 0 {
			casCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
			defer cancel()
			if casCtx.Err() == nil {
				p.stateMgr.RecordAccountEncBindings(casCtx, obs.AccountID, obs.EncItems, nowMs)
			}
		}
		return
	}
	failed := obs.IsUpstreamFailure()
	is401 := obs.IsUnauthorized()
	threadID, turnID := strings.TrimSpace(obs.ThreadID), strings.TrimSpace(obs.TurnID)
	obsLogicalID := cmp.Or(strings.TrimSpace(obs.LogicalThreadID), threadID)

	consumeRec := obs.Kind == ObsKindTurnDone
	rec := p.turns.Lookup(obs.AccountID, obsLogicalID, threadID, turnID, consumeRec, failed)
	if isUntrackedTestObs(obs, rec) {
		return
	}
	auth, per, telemetryOn := p.resolveTurnTelemetryAuth(obs.AccountID, rec)
	defer auth.zero()
	if consumeRec && rec != nil {
		defer rec.zeroAll()
	}
	isAux := p.isAuxObservation(obs, rec, "")
	metaThreadID := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.LogicalThreadID }), obsLogicalID)
	effThreadID := cmp.Or(threadID, recString(rec, func(r *activeTurnRecord) string { return r.FinalThreadID }))

	var meta simstate.ThreadMeta
	if !isAux && metaThreadID != "" {
		if rawL1, okL1 := p.store.PeekL1(simstate.KeyThreadMeta(obs.AccountID, metaThreadID)); okL1 && len(rawL1) > 0 {
			_ = json.Unmarshal(rawL1, &meta)
		}
	}
	p.stageShutdownLineageAndEnc(ctx, obs, rec, meta, isAux, failed, metaThreadID, effThreadID, turnID, nowMs)
	p.settleDrainedTurnOnShutdown(ctx, obs, rec, meta, auth, per, telemetryOn, isAux, failed, is401, metaThreadID, effThreadID, turnID, now, nowMs)
}
