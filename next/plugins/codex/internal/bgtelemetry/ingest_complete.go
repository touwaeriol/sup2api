package bgtelemetry

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/simstate"
)

func isMemoryConsolidationTurn(reqKind, threadSrc, subagent string) bool {
	for _, v := range []string{reqKind, threadSrc, subagent} {
		s := strings.ToLower(strings.TrimSpace(v))
		if s == "memory" || s == "memory_consolidation" {
			return true
		}
	}
	return false
}

func normalizeAnalyticsThreadSource(threadSrc string) string {
	ts := strings.TrimSpace(threadSrc)
	if strings.EqualFold(ts, "aux_helper") || strings.EqualFold(ts, "helper") {
		return "user"
	}
	return ts
}

func wsFallbackMetricTags(obs BridgeWireObservation) (reason, httpStatus string, ok bool) {
	if !strings.EqualFold(obs.Transport, "ws") || isTestRequestKind(obs.RequestKind) || isNonTurnObsRequestKind(obs.RequestKind) {
		return "", "", false
	}
	if obs.Status == http.StatusUnauthorized || (obs.HTTPErrorStatus != nil && *obs.HTTPErrorStatus == http.StatusUnauthorized) {
		return "", "", false
	}
	code := 0
	if obs.Status >= 400 {
		code = obs.Status
	} else if obs.HTTPErrorStatus != nil && *obs.HTTPErrorStatus >= 400 {
		code = *obs.HTTPErrorStatus
	}
	if code >= 400 {
		if code == 529 {
			return "server_overloaded", "529", true
		}
		return "unexpected_status", strconv.Itoa(code), true
	}
	if obs.Status == 0 && obs.IsUpstreamFailure() {
		if obs.Kind == ObsKindHeaders {
			return "connection_failed", "none", true
		}
		if obs.Kind == ObsKindTurnDone {
			return "stream", "none", true
		}
	}
	return "", "", false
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
	model := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.Model }), meta.LastModel, "gpt-5")
	tSrc := normalizeAnalyticsThreadSource(cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.ThreadSource }), meta.LastThreadSource))
	sub := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.Subagent }), meta.LastSubagent)
	pThr := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.ParentThreadID }), meta.LastParentThread)
	isSub := (rec != nil && rec.IsSubagent) || meta.LastIsSubagent || sub != ""
	subDepth := meta.SubagentDepth
	if rec != nil && rec.SubagentDepth > 0 {
		subDepth = rec.SubagentDepth
	}
	sessSrc := persona.ResolveOTLPSessionSourceWithDepth(per, tSrc, sub, pThr, isSub, max(subDepth, 1))
	nowNano := now.UnixNano()
	p.shards.Record(obs.AccountID, now, func(sh *OtelMinuteShard) {
		sh.RecordTransportFallbackToHTTP(per, model, sessSrc, reason, httpStatus, nowNano)
	})
}

func (p *IngestPool) completeTurnTelemetry(
	ctx context.Context, obs BridgeWireObservation, rec *activeTurnRecord, meta simstate.ThreadMeta,
	hasMeta, metaKnown bool, rawMeta []byte, isAux bool, metaThreadID, effectiveThreadID, turnID string,
	failed, rollbackFirst bool, now time.Time, nowMs int64,
) {
	auth, per, telemetryOn := p.resolveTurnTelemetryAuth(obs.AccountID, rec)
	model := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.Model }), meta.LastModel, "gpt-5")
	multiAgentVer := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.MultiAgentVersion }), meta.MultiAgentVersion, simstate.MultiAgentVersionForModel(model))
	isPrewarm := (rec != nil && rec.IsPrewarm) || meta.LastIsPrewarm || strings.EqualFold(obs.RequestKind, "prewarm")

	effTurnID := cmp.Or(turnID, recString(rec, func(r *activeTurnRecord) string { return r.TurnID }), meta.LastTurnID)
	effThreadSrc := normalizeAnalyticsThreadSource(cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.ThreadSource }), meta.LastThreadSource))
	effReqKind := cmp.Or(strings.TrimSpace(obs.RequestKind), recString(rec, func(r *activeTurnRecord) string { return r.RequestKind }), meta.LastRequestKind)
	effSub := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.Subagent }), meta.LastSubagent)
	effIsSub := (rec != nil && rec.IsSubagent) || meta.LastIsSubagent || effSub != ""
	effParentThr := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.ParentThreadID }), meta.LastParentThread)
	effSubDepth := meta.SubagentDepth
	if rec != nil && rec.SubagentDepth > 0 {
		effSubDepth = rec.SubagentDepth
	}
	sessSrc := persona.ResolveOTLPSessionSourceWithDepth(per, effThreadSrc, effSub, effParentThr, effIsSub, max(effSubDepth, 1))
	isMemAux := isMemoryConsolidationTurn(effReqKind, effThreadSrc, effSub)

	if telemetryOn && !isPrewarm && !isMemAux && !failed {
		p.auth.TouchClientLastActive(ctx, obs.AccountID, nowMs)
	}
	if isPrewarm || effTurnID == "" || isMemAux || (isAux && failed) {
		if telemetryOn {
			totTools := reportableObsToolTotal(obs)
			p.shards.Record(obs.AccountID, now, func(sh *OtelMinuteShard) {
				sh.RecordTurnMetricsForSession(per, model, sessSrc, isPrewarm, obs, nil, totTools, now.UnixNano())
			})
		}
		if hasMeta {
			_ = p.syncThreadMetaObsCASWithInitial(ctx, obs.AccountID, metaThreadID, obs, failed, rollbackFirst, metaKnown, rawMeta, nowMs)
		}
		auth.zero()
		return
	}

	holdPending := !isAux && !failed && strings.EqualFold(strings.TrimSpace(obs.CompletedStatus), "completed") && obs.HasPendingToolCalls
	finalAgg, isFirstStep, emitTTFT, emitTTFM := p.commitTurnAggregateCAS(
		ctx, obs, rec, meta, hasMeta, metaKnown, rawMeta, metaThreadID, effectiveThreadID, effTurnID,
		model, multiAgentVer, effThreadSrc, effReqKind, effSub, effParentThr,
		effIsSub, effSubDepth, failed, rollbackFirst, holdPending, nowMs,
	)

	completedMs := max(nowMs, finalAgg.StartedAtMs)
	if telemetryOn {
		p.recordCompletedTurnOTLPMetrics(obs, rec, per, &finalAgg, isPrewarm, isFirstStep, emitTTFT, emitTTFM, !holdPending, failed, completedMs, now)
	}
	if holdPending || !telemetryOn || auth.AccessToken == "" {
		auth.zero()
		return
	}

	payload, err := BuildTurnEventsPayload(TurnAnalyticsInput{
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
	}, applyAggregateToObs(obs, &finalAgg, completedMs))
	if err != nil {
		auth.zero()
		return
	}
	acctID := obs.AccountID
	p.sender.EnqueueHTTP(acctID, func() { auth.zero() }, func(sctx context.Context) {
		defer auth.zero()
		_, _ = p.auth.PostAnalyticsEvents(sctx, acctID, auth, payload)
	})
}

func (p *IngestPool) recordCompletedTurnOTLPMetrics(
	obs BridgeWireObservation,
	rec *activeTurnRecord,
	per persona.Persona,
	finalAgg *simstate.PendingTurnAggregate,
	isPrewarm, isFirstStep, emitTTFT, emitTTFM, isFinal, failed bool,
	completedMs int64,
	now time.Time,
) {
	var e2eOverride *int64
	if isFinal && finalAgg.StartedAtMs > 0 && (finalAgg.SamplingRequestCount > 1 || obs.DurationMs == nil) {
		d := max(completedMs-finalAgg.StartedAtMs, 0)
		e2eOverride = &d
	}
	aggSrc := persona.ResolveOTLPSessionSourceWithDepth(per, finalAgg.ThreadSource, finalAgg.Subagent, finalAgg.ParentThreadID, finalAgg.IsSubagent, max(finalAgg.SubagentDepth, 1))
	nowNano := now.UnixNano()
	p.shards.Record(obs.AccountID, now, func(sh *OtelMinuteShard) {
		sh.RecordTurnStepMetrics(per, finalAgg.Model, aggSrc, isPrewarm, obs, isFirstStep, emitTTFT, emitTTFM, isFinal, e2eOverride, finalAgg.Tools.Total, nowNano)
		if isFinal {
			sh.RecordCollabToolMetrics(per, finalAgg.Model, aggSrc, finalAgg.MultiAgentVersion, finalAgg.IsSubagent, finalAgg.PendingTools, now.UnixNano())
		}
		if isFinal && simstate.IsMultiAgentSpawnSource(finalAgg.Subagent, finalAgg.ThreadSource, finalAgg.IsSubagent) {
			tKind := "follow_up"
			if rec != nil && rec.MultiAgentTurnKind != "" {
				tKind = rec.MultiAgentTurnKind
			} else if finalAgg.IsFirstTurn {
				tKind = "initial"
			}
			stTag, errKind, abortReason := resolveMultiAgentTerminalTags(obs, failed)
			sh.RecordMultiAgentTurnLifecycle(per, tKind, stTag, errKind, abortReason, now.UnixNano())
		}
	})
}

func (p *IngestPool) commitTurnAggregateCAS(
	ctx context.Context, obs BridgeWireObservation, rec *activeTurnRecord, meta simstate.ThreadMeta,
	hasMeta, metaKnown bool, rawMeta []byte, metaThreadID, effectiveThreadID, effTurnID, model, multiAgentVer, effThreadSrc, effReqKind, effSub, effParentThr string,
	effIsSub bool, effSubDepth int, failed, rollbackFirst, holdPending bool, nowMs int64,
) (finalAgg simstate.PendingTurnAggregate, isFirstStep, emitTTFT, emitTTFM bool) {
	effSessionID := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.SessionID }), meta.LastSessionID, effectiveThreadID)
	effRootTurnID := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.RootTurnID }), meta.LastRootTurnID)
	effTier := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.ServiceTier }), meta.LastServiceTier, "default")
	effEffort := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.Effort }), meta.LastEffort)
	effSummary := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.Summary }), meta.LastSummary)
	effFirst := rec != nil && rec.IsFirstTurn

	applyAgg := func(base *simstate.PendingTurnAggregate) *simstate.PendingTurnAggregate {
		var agg simstate.PendingTurnAggregate
		if base != nil && strings.EqualFold(base.TurnID, effTurnID) {
			agg = base.Clone()
			agg.ThreadID = cmp.Or(agg.ThreadID, effectiveThreadID)
			agg.Model = cmp.Or(model, agg.Model)
			agg.MultiAgentVersion = cmp.Or(agg.MultiAgentVersion, multiAgentVer)
			agg.ServiceTier = cmp.Or(effTier, agg.ServiceTier)
			agg.Effort = cmp.Or(effEffort, agg.Effort)
			agg.Summary = cmp.Or(effSummary, agg.Summary)
			agg.Subagent = cmp.Or(effSub, agg.Subagent)
			if agg.SubagentDepth <= 0 {
				agg.SubagentDepth = effSubDepth
			}
		} else {
			var stepDur int64
			if obs.DurationMs != nil && *obs.DurationMs > 0 {
				stepDur = *obs.DurationMs
			}
			agg = simstate.PendingTurnAggregate{
				PendingTurnMeta: simstate.PendingTurnMeta{
					TurnID: effTurnID, ThreadID: effectiveThreadID, RootTurnID: effRootTurnID,
					ParentThreadID: effParentThr, SessionID: effSessionID, Model: model,
					MultiAgentVersion: multiAgentVer, ServiceTier: effTier, Effort: effEffort,
					Summary: effSummary, ThreadSource: effThreadSrc, RequestKind: effReqKind,
					Subagent: effSub, IsSubagent: effIsSub, SubagentDepth: effSubDepth,
					IsFirstTurn: effFirst,
				},
				PendingTurnStats: simstate.PendingTurnStats{
					StartedAtMs: max(nowMs-stepDur, 0),
				},
			}
		}
		isFirstStep = agg.SamplingRequestCount == 0
		emitTTFT = !agg.TTFTRecorded && obs.TTFTMs != nil && *obs.TTFTMs >= 0
		if emitTTFT {
			agg.TTFTRecorded = true
		}
		emitTTFM = !agg.TTFMRecorded && obs.TTFMMs != nil && *obs.TTFMMs > 0
		if emitTTFM {
			agg.TTFMRecorded = true
		}
		mergeStepIntoAggregate(&agg, obs, nowMs)
		finalAgg = agg
		return &agg
	}
	if hasMeta {
		_, _, _ = p.stateMgr.UpdateThreadMetaCASWithInitial(ctx, obs.AccountID, metaThreadID, nowMs, metaKnown, rawMeta, nil, func(cur *simstate.ThreadMeta, _ bool) bool {
			simstate.ApplyObsFieldsToMeta(cur, obs.TurnState, obs.ResponseID, failed, rollbackFirst)
			cur.MultiAgentVersion = cmp.Or(cur.MultiAgentVersion, multiAgentVer)
			cur.LastTurnFirstClaimed = false
			built := applyAgg(cur.PendingTurn)
			if holdPending {
				cur.PendingTurn = built
			} else {
				cur.PendingTurn = nil
			}
			return true
		})
	} else {
		_ = applyAgg(meta.PendingTurn)
	}
	return
}

func (p *IngestPool) stageDrainedObservationOnShutdown(ctx context.Context, obs BridgeWireObservation) {
	if obs.AccountID <= 0 || obs.Kind == ObsKindWSClosed || isTestRequestKind(obs.RequestKind) || obs.IsWSUpgradeRequired() {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	now := p.store.Now()
	nowMs := now.UnixMilli()
	failed := obs.IsUpstreamFailure()
	is401 := obs.Status == http.StatusUnauthorized || (obs.HTTPErrorStatus != nil && *obs.HTTPErrorStatus == http.StatusUnauthorized)
	threadID, turnID := strings.TrimSpace(obs.ThreadID), strings.TrimSpace(obs.TurnID)
	obsLogicalID := cmp.Or(strings.TrimSpace(obs.LogicalThreadID), threadID)

	consumeRec := obs.Kind == ObsKindTurnDone
	rec := p.turns.Lookup(obs.AccountID, obsLogicalID, threadID, turnID, consumeRec, failed)
	_, per, telemetryOn := p.resolveTurnTelemetryAuth(obs.AccountID, rec)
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
	if !isAux && (obs.Kind == ObsKindTurnStarted || obs.Kind == ObsKindTurnDone) && !failed && effThreadID != "" && strings.TrimSpace(obs.ResponseID) != "" {
		lin := p.buildResponseLineage(obs, rec, meta, metaThreadID, effThreadID, turnID)
		if b, err := json.Marshal(lin); err == nil {
			p.store.StageDirty(simstate.KeyResponseLineage(obs.AccountID, strings.TrimSpace(obs.ResponseID)), b, simstate.TTLResponseLineage)
		}
	}

	casCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	if obs.Kind == ObsKindTurnDone && obs.Status != 0 {
		if !isAux && len(obs.ReasoningItems) > 0 && metaThreadID != "" && casCtx.Err() == nil {
			p.stateMgr.MergeReasoningItems(casCtx, obs.AccountID, metaThreadID, obs.ReasoningItems, nowMs)
		}
		if telemetryOn && !is401 {
			model := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.Model }), meta.LastModel, "gpt-5")
			isPrewarm := (rec != nil && rec.IsPrewarm) || meta.LastIsPrewarm || strings.EqualFold(obs.RequestKind, "prewarm")
			tSrc := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.ThreadSource }), meta.LastThreadSource)
			sub := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.Subagent }), meta.LastSubagent)
			pThr := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.ParentThreadID }), meta.LastParentThread)
			isSub := (rec != nil && rec.IsSubagent) || meta.LastIsSubagent || sub != ""
			subDepth := meta.SubagentDepth
			if rec != nil && rec.SubagentDepth > 0 {
				subDepth = rec.SubagentDepth
			}
			sessSrc := persona.ResolveOTLPSessionSourceWithDepth(per, tSrc, sub, pThr, isSub, max(subDepth, 1))
			totTools := reportableObsToolTotal(obs)
			p.shards.Record(obs.AccountID, now, func(sh *OtelMinuteShard) {
				sh.RecordTurnMetricsForSession(per, model, sessSrc, isPrewarm, obs, nil, totTools, now.UnixNano())
			})
		}
	}
	if !isAux && metaThreadID != "" && !is401 && casCtx.Err() == nil {
		rollbackFirst := obs.Status == 0 && rec != nil && rec.IsFirstTurn
		clearPending := obs.Kind == ObsKindTurnDone && obs.Status != 0 && !(!failed && strings.EqualFold(strings.TrimSpace(obs.CompletedStatus), "completed") && obs.HasPendingToolCalls)
		_, _, _ = p.stateMgr.UpdateThreadMetaCAS(casCtx, obs.AccountID, metaThreadID, nowMs, nil, func(cur *simstate.ThreadMeta, _ bool) bool {
			changed := simstate.ApplyObsFieldsToMeta(cur, obs.TurnState, obs.ResponseID, failed, rollbackFirst)
			if clearPending && cur.PendingTurn != nil {
				cur.PendingTurn, cur.LastTurnFirstClaimed, changed = nil, false, true
			}
			return changed
		})
	}
}
