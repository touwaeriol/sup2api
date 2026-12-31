package bgtelemetry

import (
	"cmp"
	"context"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
)

type turnAggregateCommitInput struct {
	rec               *activeTurnRecord
	meta              simstate.ThreadMeta
	wireSt            activeTurnWireState
	hasMeta           bool
	metaKnown         bool
	rawMeta           []byte
	metaThreadID      string
	effectiveThreadID string
	effTurnID         string
	model             string
	multiAgentVer     string
	effThreadSrc      string
	effReqKind        string
	effSub            string
	effParentThr      string
	effIsSub          bool
	effSubDepth       int
	failed            bool
	rollbackFirst     bool
	holdPending       bool
	nowMs             int64
}

func applyStepToTurnAggregate(
	base *simstate.PendingTurnAggregate,
	in turnAggregateCommitInput,
	obs BridgeWireObservation,
) (agg simstate.PendingTurnAggregate, firstStepPreMs int64, isFirstStep, emitTTFT, emitTTFM bool) {
	effSessionID := cmp.Or(recString(in.rec, func(r *activeTurnRecord) string { return r.SessionID }), in.meta.LastSessionID, in.effectiveThreadID)
	effRootTurnID := cmp.Or(recString(in.rec, func(r *activeTurnRecord) string { return r.RootTurnID }), in.meta.LastRootTurnID)
	effTier := cmp.Or(recString(in.rec, func(r *activeTurnRecord) string { return r.ServiceTier }), in.meta.LastServiceTier, "default")
	effEffort := cmp.Or(recString(in.rec, func(r *activeTurnRecord) string { return r.Effort }), in.meta.LastEffort)
	effSummary := cmp.Or(recString(in.rec, func(r *activeTurnRecord) string { return r.Summary }), in.meta.LastSummary)
	effFirst := in.rec != nil && in.rec.IsFirstTurn

	if base != nil && strings.EqualFold(base.TurnID, in.effTurnID) {
		agg = base.Clone()
		agg.ThreadID = cmp.Or(agg.ThreadID, in.effectiveThreadID)
		agg.Model = cmp.Or(in.model, agg.Model)
		agg.MultiAgentVersion = cmp.Or(in.multiAgentVer, agg.MultiAgentVersion)
		agg.ServiceTier = cmp.Or(effTier, agg.ServiceTier)
		if in.rec != nil {
			agg.Effort = in.rec.Effort
		} else {
			agg.Effort = cmp.Or(effEffort, agg.Effort)
		}
		agg.Summary = cmp.Or(effSummary, agg.Summary)
		agg.Subagent = cmp.Or(in.effSub, agg.Subagent)
		if agg.SubagentDepth <= 0 {
			agg.SubagentDepth = in.effSubDepth
		}
		agg.NumInputImages = max(agg.NumInputImages, in.wireSt.NumInputImages)
		agg.SamplingRetryCount = max(agg.SamplingRetryCount, in.wireSt.SamplingRetryCount)
		agg.WireConfig.HistoryInit = cmp.Or(agg.WireConfig.HistoryInit, in.wireSt.HistoryInit, in.meta.HistoryInit)
		agg.WireConfig.ForkedFromThreadID = cmp.Or(agg.WireConfig.ForkedFromThreadID, in.wireSt.ForkedFromThreadID)
		agg.WireConfig.WorkspaceKind = cmp.Or(agg.WireConfig.WorkspaceKind, in.wireSt.WorkspaceKind)
		agg.WireConfig.ApprovalPolicy = cmp.Or(agg.WireConfig.ApprovalPolicy, in.wireSt.ApprovalPolicy)
		agg.WireConfig.SandboxMode = cmp.Or(agg.WireConfig.SandboxMode, in.wireSt.SandboxMode)
		if in.wireSt.SandboxNetworkAccess {
			agg.WireConfig.SandboxNetworkAccess = true
		}
		if agg.WireConfig.AutoReviewEnabled == nil && in.wireSt.AutoReviewEnabled != nil {
			v := *in.wireSt.AutoReviewEnabled
			agg.WireConfig.AutoReviewEnabled = &v
		}
		if agg.WireConfig.BeforeFirstSamplingMs == 0 && in.wireSt.BeforeFirstSamplingMs > 0 {
			agg.WireConfig.BeforeFirstSamplingMs = in.wireSt.BeforeFirstSamplingMs
		}
	} else {
		var stepDur int64
		if obs.DurationMs != nil && *obs.DurationMs > 0 {
			stepDur = *obs.DurationMs
		}
		if obs.PreSamplingMs != nil && *obs.PreSamplingMs > 0 {
			firstStepPreMs = *obs.PreSamplingMs
		}
		var autoRevPtr *bool
		if in.wireSt.AutoReviewEnabled != nil {
			v := *in.wireSt.AutoReviewEnabled
			autoRevPtr = &v
		}
		beforeMs := in.wireSt.BeforeFirstSamplingMs
		if beforeMs == 0 && firstStepPreMs > 0 {
			beforeMs = uint64(firstStepPreMs)
		}
		agg = simstate.PendingTurnAggregate{
			PendingTurnMeta: simstate.PendingTurnMeta{
				TurnID: in.effTurnID, ThreadID: in.effectiveThreadID, RootTurnID: effRootTurnID,
				ParentThreadID: in.effParentThr, SessionID: effSessionID, Model: in.model,
				MultiAgentVersion: in.multiAgentVer, ServiceTier: effTier, Effort: effEffort,
				Summary: effSummary, ThreadSource: in.effThreadSrc, RequestKind: in.effReqKind,
				Subagent: in.effSub, IsSubagent: in.effIsSub, SubagentDepth: in.effSubDepth,
				IsFirstTurn: effFirst,
			},
			PendingTurnStats: simstate.PendingTurnStats{
				StartedAtMs:        max(in.nowMs-stepDur-firstStepPreMs, 0),
				NumInputImages:     in.wireSt.NumInputImages,
				SamplingRetryCount: in.wireSt.SamplingRetryCount,
			},
			WireConfig: simstate.PendingTurnWireConfig{
				HistoryInit:           cmp.Or(in.wireSt.HistoryInit, in.meta.HistoryInit),
				ForkedFromThreadID:    in.wireSt.ForkedFromThreadID,
				WorkspaceKind:         in.wireSt.WorkspaceKind,
				ApprovalPolicy:        in.wireSt.ApprovalPolicy,
				SandboxMode:           in.wireSt.SandboxMode,
				SandboxNetworkAccess:  in.wireSt.SandboxNetworkAccess,
				AutoReviewEnabled:     autoRevPtr,
				BeforeFirstSamplingMs: beforeMs,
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
	mergeStepIntoAggregate(&agg, obs, in.nowMs)
	return agg, firstStepPreMs, isFirstStep, emitTTFT, emitTTFM
}

func (p *IngestPool) commitTurnAggregateCAS(
	ctx context.Context, obs BridgeWireObservation, in turnAggregateCommitInput,
) (finalAgg simstate.PendingTurnAggregate, isFirstStep, emitTTFT, emitTTFM bool) {
	runApply := func(base *simstate.PendingTurnAggregate) *simstate.PendingTurnAggregate {
		if cutoff := p.sender.TelemetryDisabledCutoffMs(); cutoff > 0 && base != nil && base.StartedAtMs <= cutoff {
			base = nil
		}
		agg, preMs, first, ttft, ttfm := applyStepToTurnAggregate(base, in, obs)
		if preMs > 0 {
			p.turns.SetBeforeFirstSamplingMs(obs.AccountID, in.effTurnID, uint64(preMs), in.nowMs)
		}
		finalAgg, isFirstStep, emitTTFT, emitTTFM = agg, first, ttft, ttfm
		return &agg
	}
	if in.hasMeta {
		_, _, _ = p.stateMgr.UpdateThreadMetaCASWithInitial(ctx, obs.AccountID, in.metaThreadID, in.nowMs, in.metaKnown, in.rawMeta, nil, func(cur *simstate.ThreadMeta, _ bool) bool {
			simstate.ApplyObsFieldsToMeta(cur, obs.TurnState, obs.ResponseID, in.failed, in.rollbackFirst)
			cur.MultiAgentVersion = cmp.Or(in.multiAgentVer, cur.MultiAgentVersion)
			cur.LastTurnFirstClaimed = false
			built := runApply(cur.PendingTurn)
			if in.holdPending {
				cur.PendingTurn = built
			} else {
				cur.PendingTurn = nil
			}
			return true
		})
	} else {
		_ = runApply(in.meta.PendingTurn)
	}
	return
}
