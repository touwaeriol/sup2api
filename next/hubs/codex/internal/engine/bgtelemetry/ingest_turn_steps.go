package bgtelemetry

import (
	"cmp"
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
)

// applyTurnTransportState settles the WebSocket lease of a finished turn and keeps the cookies it brought.
func (p *IngestPool) applyTurnTransportState(
	ctx context.Context, obs BridgeWireObservation, isChatGPT, failed bool, metaThreadID, effectiveThreadID string, now time.Time,
) {
	nowMs := now.UnixMilli()
	if strings.EqualFold(obs.Transport, "ws") {
		p.stateMgr.ReleasePendingWSLeaseForObs(ctx, obs.AccountID, obs.WSPendingKey, nowMs, metaThreadID, effectiveThreadID)
		if strings.TrimSpace(obs.WSConnID) != "" && !failed && !obs.IsWSUpgradeRequired() && obs.ResponseID != "" {
			p.stateMgr.RecordWSResponseConn(obs.AccountID, obs.ResponseID, obs.WSConnID)
		}
	}
	if isChatGPT && len(obs.SetCookies) > 0 {
		p.stateMgr.ApplyCookieUpdatesForURL(ctx, obs.AccountID, cmp.Or(strings.TrimSpace(obs.ProxyFP), "direct"), obs.URL, obs.SetCookies, now)
	}
}

// settlePoolSlot frees the pool slot of a finished turn, or takes back a first turn that never reached the upstream.
func (p *IngestPool) settlePoolSlot(
	ctx context.Context, obs BridgeWireObservation, isAux, failed, rollbackFirst bool, effectiveThreadID, turnID string,
) {
	if rollbackFirst && effectiveThreadID != "" {
		kInit := KeyThreadInit(obs.AccountID, effectiveThreadID)
		rawInit, okInit := p.store.GetFresh(ctx, kInit, TTLThreadInit)
		if !okInit || !decodeThreadInitState(rawInit).Initialized {
			p.stateMgr.RollbackPoolFirstTurn(ctx, obs.AccountID, effectiveThreadID)
		}
	} else if !isAux && effectiveThreadID != "" && (!obs.HasPendingToolCalls || failed) {
		p.stateMgr.ClearPoolSlotInFlightTurn(ctx, obs.AccountID, effectiveThreadID, turnID)
	}
}

// loadTurnThreadMeta reads the metadata of a thread. known is false when the backend could not be asked; meta then is
// what this process remembers.
func (p *IngestPool) loadTurnThreadMeta(ctx context.Context, accountID int64, metaThreadID string) (meta simstate.ThreadMeta, rawMeta []byte, metaKnown bool) {
	kMeta := simstate.KeyThreadMeta(accountID, metaThreadID)
	raw, found, err := p.store.ReadBackendOnlyWithErr(ctx, kMeta)
	if err == nil {
		metaKnown = true
		if found && len(raw) > 0 {
			rawMeta = raw
			_ = json.Unmarshal(raw, &meta)
		}
	} else if l1Raw, okL1 := p.store.PeekL1(kMeta); okL1 && len(l1Raw) > 0 {
		_ = json.Unmarshal(l1Raw, &meta)
	}
	return meta, rawMeta, metaKnown
}

// recordTurnReasoning keeps the encrypted reasoning items of a turn with its thread.
func (p *IngestPool) recordTurnReasoning(ctx context.Context, obs BridgeWireObservation, isAux bool, metaThreadID string, nowMs int64) {
	if !isAux && metaThreadID != "" && obs.AccountID > 0 {
		if len(obs.ReasoningItems) > 0 {
			p.stateMgr.MergeReasoningItems(ctx, obs.AccountID, metaThreadID, obs.ReasoningItems, nowMs)
		}
		if len(obs.RectifiedEncHashes) > 0 {
			p.stateMgr.EvictReasoningEncHashes(ctx, obs.AccountID, metaThreadID, obs.RectifiedEncHashes)
		}
	}
}

func (p *IngestPool) stageShutdownLineageAndEnc(
	ctx context.Context, obs BridgeWireObservation, rec *activeTurnRecord, meta simstate.ThreadMeta,
	isAux, failed bool, metaThreadID, effThreadID, turnID string, nowMs int64,
) {
	if !isAux && (obs.Kind == ObsKindTurnStarted || obs.Kind == ObsKindTurnDone) && !failed && effThreadID != "" && strings.TrimSpace(obs.ResponseID) != "" {
		lin := p.buildResponseLineage(obs, rec, meta, metaThreadID, effThreadID, turnID)
		if b, err := json.Marshal(lin); err == nil {
			p.store.StageDirty(simstate.KeyResponseLineage(obs.AccountID, strings.TrimSpace(obs.ResponseID)), b, simstate.TTLResponseLineage)
		}
	}
	if obs.Kind != ObsKindTurnDone || obs.Status == 0 || obs.AccountID <= 0 {
		return
	}
	casCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	if len(obs.ReasoningItems) > 0 && casCtx.Err() == nil {
		p.stateMgr.RecordAccountEncHashes(casCtx, obs.AccountID, obs.ReasoningItems, nowMs)
		if !isAux && metaThreadID != "" {
			p.stateMgr.MergeReasoningItems(casCtx, obs.AccountID, metaThreadID, obs.ReasoningItems, nowMs)
		}
	}
	if len(obs.RectifiedEncHashes) > 0 && casCtx.Err() == nil {
		p.stateMgr.EvictAccountEncHashes(casCtx, obs.AccountID, obs.RectifiedEncHashes)
		if !isAux && metaThreadID != "" {
			p.stateMgr.EvictReasoningEncHashes(casCtx, obs.AccountID, metaThreadID, obs.RectifiedEncHashes)
		}
	}
}

func (p *IngestPool) settleDrainedTurnOnShutdown(
	ctx context.Context, obs BridgeWireObservation, rec *activeTurnRecord, meta simstate.ThreadMeta,
	auth accountAuthSnapshot, per persona.Persona, telemetryOn, isAux, failed, is401 bool,
	metaThreadID, effThreadID, turnID string, now time.Time, nowMs int64,
) {
	casCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	var detachedPending *simstate.PendingTurnAggregate
	if !isAux && metaThreadID != "" && !is401 && casCtx.Err() == nil {
		rollbackFirst := obs.Status == 0 && rec != nil && rec.IsFirstTurn
		_, _, _ = p.stateMgr.UpdateThreadMetaCAS(casCtx, obs.AccountID, metaThreadID, nowMs, nil, func(cur *simstate.ThreadMeta, _ bool) bool {
			changed := simstate.ApplyObsFieldsToMeta(cur, obs.TurnState, obs.ResponseID, failed, rollbackFirst)
			if obs.Kind == ObsKindTurnDone && cur.PendingTurn != nil {
				cp := cur.PendingTurn.Clone()
				detachedPending, cur.PendingTurn, cur.LastTurnFirstClaimed, changed = &cp, nil, false, true
			}
			return changed
		})
	}
	cutoff := p.sender.TelemetryDisabledCutoffMs()
	if detachedPending != nil && cutoff > 0 && detachedPending.StartedAtMs <= cutoff {
		detachedPending = nil
	}
	if obs.Kind != ObsKindTurnDone || !telemetryOn || is401 || (cutoff > 0 && nowMs <= cutoff) {
		return
	}
	sm := resolveObsSessionSource(per, rec, meta)
	effReqKind := cmp.Or(strings.TrimSpace(obs.RequestKind), recString(rec, func(r *activeTurnRecord) string { return r.RequestKind }), meta.LastRequestKind)
	isPrewarm := (rec != nil && rec.IsPrewarm) || meta.LastIsPrewarm || strings.EqualFold(effReqKind, "prewarm")
	totTools := reportableObsToolTotal(obs)
	p.shards.Record(obs.AccountID, now, func(sh *OtelMinuteShard) {
		sh.RecordTurnMetricsForSession(per, sm.model, sm.sessSrc, isPrewarm, obs, nil, totTools, now.UnixNano())
	})
	isUntracked := isPrewarm || isUntrackedMemoryStage1Turn(effReqKind, sm.threadSrc, sm.subagent) ||
		(isAux && !isTrackedAuxAnalyticsTurn(effReqKind, sm.threadSrc, sm.subagent, rec))
	effTurnID := cmp.Or(turnID, recString(rec, func(r *activeTurnRecord) string { return r.TurnID }), meta.LastTurnID)
	if isUntracked || effTurnID == "" || auth.AccessToken == "" {
		return
	}
	if _, claimed := p.turns.ClaimTerminalTurnEmission(obs.AccountID, effThreadID, effTurnID, false, nowMs); !claimed {
		return
	}
	payload := p.buildShutdownDrainedTurnPayload(obs, rec, meta, detachedPending, per, sm, effThreadID, effTurnID, effReqKind, failed, nowMs)
	if len(payload) > 0 {
		p.sender.postAnalyticsDuringShutdown(ctx, obs.AccountID, auth, payload)
	}
}

func (p *IngestPool) buildShutdownDrainedTurnPayload(
	obs BridgeWireObservation, rec *activeTurnRecord, meta simstate.ThreadMeta,
	detachedPending *simstate.PendingTurnAggregate, per persona.Persona, sm resolvedObsSessionMeta,
	effThreadID, effTurnID, effReqKind string, failed bool, nowMs int64,
) []byte {
	emitObs := obs
	if !failed && emitObs.HasPendingToolCalls {
		emitObs.CompletedStatus = "interrupted"
	} else if emitObs.Status == 0 && strings.TrimSpace(emitObs.CompletedStatus) == "" {
		emitObs.CompletedStatus = "interrupted"
	}
	wireSt := p.turns.ResolveWireState(obs.AccountID, effTurnID, rec, true)
	multiAgentVer := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.MultiAgentVersion }), meta.MultiAgentVersion, simstate.MultiAgentVersionForModel(sm.model))
	agg, _, _, _, _ := applyStepToTurnAggregate(detachedPending, turnAggregateCommitInput{
		rec: rec, meta: meta, wireSt: wireSt, effectiveThreadID: effThreadID, effTurnID: effTurnID,
		model: sm.model, multiAgentVer: multiAgentVer, effThreadSrc: sm.threadSrc, effReqKind: effReqKind,
		effSub: sm.subagent, effParentThr: sm.parentThr, effIsSub: sm.isSub, effSubDepth: sm.subDepth,
		failed: failed, nowMs: nowMs,
	}, emitObs)
	completedMs := max(nowMs, agg.StartedAtMs)
	payload, err := buildCompletedTurnPayload(emitObs, per, &agg, wireSt, meta, effThreadID, completedMs)
	if err != nil {
		return nil
	}
	return payload
}
