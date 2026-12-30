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

func (p *IngestPool) processObservation(ctx context.Context, obs BridgeWireObservation) {
	if ctx.Err() != nil || obs.AccountID <= 0 {
		return
	}
	switch obs.Kind {
	case ObsKindWSClosed:
		p.stateMgr.RemoveWSLease(ctx, obs.AccountID, obs.WSConnID, p.store.NowMs())
	case ObsKindEncItems:
		if !isTestRequestKind(obs.RequestKind) && len(obs.EncItems) > 0 {
			p.stateMgr.RecordAccountEncBindings(ctx, obs.AccountID, obs.EncItems, p.store.NowMs())
		}
	case ObsKindHeaders:
		p.ingestHeaders(ctx, obs)
	case ObsKindTurnStarted:
		p.ingestTurnStarted(ctx, obs)
	case ObsKindTurnDone:
		p.ingestTurnDone(ctx, obs)
	}
}

func (p *IngestPool) applyObsModelsETag(ctx context.Context, obs BridgeWireObservation, isChatGPT bool, now time.Time) {
	etag := strings.TrimSpace(obs.ModelsETag)
	if etag == "" || !isChatGPT || !p.sender.IsTelemetryEnabled() {
		return
	}
	if strings.EqualFold(obs.RequestKind, "models") {
		p.owners.RecordModelsEndpointETag(ctx, obs.AccountID, etag)
	} else {
		p.owners.HandleModelsETagHint(ctx, obs.AccountID, etag, now)
	}
}

func (p *IngestPool) syncThreadMetaObsCAS(ctx context.Context, accountID int64, metaThreadID string, obs BridgeWireObservation, failed, rollbackFirst bool, nowMs int64) simstate.ThreadMeta {
	return p.syncThreadMetaObsCASWithInitial(ctx, accountID, metaThreadID, obs, failed, rollbackFirst, false, nil, nowMs)
}

func (p *IngestPool) syncThreadMetaObsCASWithInitial(
	ctx context.Context, accountID int64, metaThreadID string, obs BridgeWireObservation,
	failed, rollbackFirst, initialKnown bool, initialRaw []byte, nowMs int64,
) simstate.ThreadMeta {
	meta, _, _ := p.stateMgr.UpdateThreadMetaCASWithInitial(ctx, accountID, metaThreadID, nowMs, initialKnown, initialRaw, nil, func(cur *simstate.ThreadMeta, _ bool) bool {
		return simstate.ApplyObsFieldsToMeta(cur, obs.TurnState, obs.ResponseID, failed, rollbackFirst)
	})
	return meta
}

func (p *IngestPool) maybeTriggerThreadInitFromObs(ctx context.Context, accountID int64, obs BridgeWireObservation, rec *activeTurnRecord, meta simstate.ThreadMeta, isAux bool, now time.Time) {
	if isNonTurnObsRequestKind(obs.RequestKind) {
		return
	}
	auth, per, telemetryOn := p.resolveTurnTelemetryAuth(accountID, rec)
	if !telemetryOn {
		auth.zero()
		return
	}
	isPrewarm := (rec != nil && rec.IsPrewarm) || meta.LastIsPrewarm || strings.EqualFold(obs.RequestKind, "prewarm")
	threadSrc := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.ThreadSource }), meta.LastThreadSource)
	reqKind := cmp.Or(strings.TrimSpace(obs.RequestKind), recString(rec, func(r *activeTurnRecord) string { return r.RequestKind }), meta.LastRequestKind)
	subagent := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.Subagent }), meta.LastSubagent)
	if isMemoryConsolidationSubagent(reqKind, threadSrc, subagent) && subagent == "" {
		subagent = "memory_consolidation"
	}
	trackedAux := isTrackedAuxAnalyticsTurn(reqKind, threadSrc, subagent, rec)
	if isPrewarm || isUntrackedMemoryStage1Turn(reqKind, threadSrc, subagent) || (!trackedAux && (isAux || simstate.IsAuxHelper(reqKind, threadSrc, false, false))) {
		auth.zero()
		return
	}
	finalThreadID := cmp.Or(strings.TrimSpace(obs.ThreadID), recString(rec, func(r *activeTurnRecord) string { return r.FinalThreadID }))
	if finalThreadID == "" {
		auth.zero()
		return
	}
	sessionID := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.SessionID }), meta.LastSessionID, finalThreadID)
	model := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.Model }), meta.LastModel, "gpt-5")
	parentThreadID := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.ParentThreadID }), meta.LastParentThread)
	isSubagent := (rec != nil && rec.IsSubagent) || meta.LastIsSubagent || subagent != ""
	subDepth := meta.SubagentDepth
	if rec != nil && rec.SubagentDepth > 0 {
		subDepth = rec.SubagentDepth
	}
	auth.Persona = per
	effTurnID := cmp.Or(strings.TrimSpace(obs.TurnID), recString(rec, func(r *activeTurnRecord) string { return r.TurnID }), meta.LastTurnID)
	wireSt := p.turns.ResolveWireState(accountID, effTurnID, rec, false)
	initMode := cmp.Or(wireSt.HistoryInit, meta.HistoryInit)
	p.owners.EnsureThreadInitializedOnUpstreamStartWithMode(ctx, accountID, finalThreadID, sessionID, model, threadSrc, parentThreadID, subagent, initMode, wireSt.ForkedFromThreadID, isSubagent, max(subDepth, 1), auth, now)
}

func (p *IngestPool) maybeRecordConfirmedWSObs(obs BridgeWireObservation, rec *activeTurnRecord, meta simstate.ThreadMeta, turnID string, recordConnect bool, now time.Time) {
	if !strings.EqualFold(obs.Transport, "ws") || isNonTurnObsRequestKind(obs.RequestKind) || isUntrackedTestObs(obs, rec) {
		return
	}
	auth, per, telemetryOn := p.resolveTurnTelemetryAuth(obs.AccountID, rec)
	auth.zero()
	if !telemetryOn {
		return
	}
	sm := resolveObsSessionSource(per, rec, meta)
	nowMs, nowNano := now.UnixMilli(), now.UnixNano()
	if recordConnect {
		p.recordConfirmedWSConnect(obs, rec, per, sm, turnID, now, nowMs, nowNano)
	}
	if obs.Kind != ObsKindTurnStarted && obs.Status != http.StatusSwitchingProtocols {
		return
	}
	if p.isAuxObservation(obs, rec, meta.LastThreadSource) {
		return
	}
	hasPrev, afterPrewarm, shouldEmit := p.turns.TryClaimWSContinuation(obs.AccountID, turnID, rec, nowMs)
	if !shouldEmit {
		return
	}
	isPrewarm := (rec != nil && rec.IsPrewarm) || meta.LastIsPrewarm || strings.EqualFold(obs.RequestKind, "prewarm")
	p.shards.Record(obs.AccountID, now, func(sh *OtelMinuteShard) {
		sh.RecordWebSocketContinuation(per, sm.model, sm.sessSrc, hasPrev, isPrewarm, afterPrewarm, nowNano)
	})
}

func (p *IngestPool) recordConfirmedWSConnect(
	obs BridgeWireObservation, rec *activeTurnRecord, per persona.Persona, sm resolvedObsSessionMeta,
	turnID string, now time.Time, nowMs, nowNano int64,
) {
	connOK := obs.Status == http.StatusSwitchingProtocols
	hasDur := obs.ConnectMs != nil && *obs.ConnectMs >= 0
	if connOK && !hasDur {
		return
	}
	emitCnt, emitDur := p.turns.ClaimWSConnectEmissionForObs(obs.AccountID, obs, turnID, rec, hasDur, nowMs)
	if !emitCnt && !emitDur {
		return
	}
	var durPtr *int64
	if emitDur {
		durPtr = obs.ConnectMs
	}
	p.shards.Record(obs.AccountID, now, func(sh *OtelMinuteShard) {
		sh.recordWebSocketConnectParts(per, sm.model, sm.sessSrc, connOK, emitCnt, durPtr, nowNano)
	})
}

func (p *IngestPool) observeWhamQuotaPairing(ctx context.Context, obs BridgeWireObservation, now time.Time) {
	if obs.Status < 200 || obs.Status >= 300 {
		return
	}
	if isObservedResetCreditsListObs(obs) {
		p.owners.NoteResetCreditsObserved(obs.AccountID, now.UnixMilli())
		return
	}
	if isObservedWhamUsageObs(obs) {
		p.owners.MaybePairResetCreditsWithUsage(ctx, obs.AccountID, now)
	}
}

func (p *IngestPool) ingestTurnStarted(ctx context.Context, obs BridgeWireObservation) {
	now := p.store.Now()
	nowMs := now.UnixMilli()
	proxyFP := cmp.Or(strings.TrimSpace(obs.ProxyFP), "direct")
	isChatGPT := obs.URL == "" || simstate.IsChatGPTCookieTarget(obs.URL, p.stateMgr.ChatGPTHost())
	if isChatGPT && len(obs.SetCookies) > 0 {
		p.stateMgr.ApplyCookieUpdatesForURL(ctx, obs.AccountID, proxyFP, obs.URL, obs.SetCookies, now)
	}
	threadID, turnID := strings.TrimSpace(obs.ThreadID), strings.TrimSpace(obs.TurnID)
	obsLogicalID := cmp.Or(strings.TrimSpace(obs.LogicalThreadID), threadID)
	rec := p.turns.Lookup(obs.AccountID, obsLogicalID, threadID, turnID, false, false)
	if isUntrackedTestObs(obs, rec) {
		return
	}
	p.applyObsModelsETag(ctx, obs, isChatGPT, now)

	isAux := p.isAuxObservation(obs, rec, "")
	metaThreadID := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.LogicalThreadID }), obsLogicalID)
	effThreadID := cmp.Or(threadID, recString(rec, func(r *activeTurnRecord) string { return r.FinalThreadID }))

	if strings.EqualFold(obs.Transport, "ws") {
		p.stateMgr.ReleasePendingWSLeaseForObs(ctx, obs.AccountID, obs.WSPendingKey, nowMs, metaThreadID, effThreadID)
		if obs.WSConnID != "" && obs.ResponseID != "" {
			p.stateMgr.RecordWSResponseConn(obs.AccountID, obs.ResponseID, obs.WSConnID)
		}
	}
	var meta simstate.ThreadMeta
	if !isAux {
		if metaThreadID != "" {
			meta = p.syncThreadMetaObsCAS(ctx, obs.AccountID, metaThreadID, obs, false, false, nowMs)
		}
		p.stateMgr.PersistResponseLineage(ctx, obs.AccountID, obs.ResponseID, p.buildResponseLineage(obs, rec, meta, metaThreadID, effThreadID, turnID))
	}
	p.maybeRecordConfirmedWSObs(obs, rec, meta, turnID, false, now)
	p.maybeTriggerThreadInitFromObs(ctx, obs.AccountID, obs, rec, meta, isAux, now)
}

func (p *IngestPool) ingestHeaders(ctx context.Context, obs BridgeWireObservation) {
	now := p.store.Now()
	nowMs := now.UnixMilli()
	proxyFP := cmp.Or(strings.TrimSpace(obs.ProxyFP), "direct")
	isChatGPT := obs.URL == "" || simstate.IsChatGPTCookieTarget(obs.URL, p.stateMgr.ChatGPTHost())
	failed := obs.IsUpstreamFailure()
	is401 := obs.IsUnauthorized()

	threadID, turnID := strings.TrimSpace(obs.ThreadID), strings.TrimSpace(obs.TurnID)
	obsLogicalID := cmp.Or(strings.TrimSpace(obs.LogicalThreadID), threadID)
	rec := p.turns.Lookup(obs.AccountID, obsLogicalID, threadID, turnID, false, failed)
	metaThreadID := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.LogicalThreadID }), obsLogicalID)
	effThreadID := cmp.Or(threadID, recString(rec, func(r *activeTurnRecord) string { return r.FinalThreadID }))

	if strings.EqualFold(obs.Transport, "ws") {
		if obs.Status == http.StatusSwitchingProtocols && strings.TrimSpace(obs.WSConnID) != "" {
			p.stateMgr.RegisterWSLease(ctx, obs.AccountID, obs.WSConnID, obs.WSPendingKey, nowMs, metaThreadID, effThreadID)
		} else if obs.Status != http.StatusSwitchingProtocols {
			p.stateMgr.ReleasePendingWSLeaseForObs(ctx, obs.AccountID, obs.WSPendingKey, nowMs, metaThreadID, effThreadID)
		}
	}
	if isChatGPT && len(obs.SetCookies) > 0 {
		p.stateMgr.ApplyCookieUpdatesForURL(ctx, obs.AccountID, proxyFP, obs.URL, obs.SetCookies, now)
	}
	p.observeWhamQuotaPairing(ctx, obs, now)
	if isUntrackedTestObs(obs, rec) {
		return
	}
	p.applyObsModelsETag(ctx, obs, isChatGPT, now)
	if !is401 {
		p.maybeRecordConfirmedWSObs(obs, rec, simstate.ThreadMeta{}, turnID, true, now)
	}
	p.maybeRecordWSFallbackToHTTP(obs, rec, metaThreadID, now)
	if obs.IsWSUpgradeRequired() {
		return
	}
	if isChatGPT && !isNonTurnObsRequestKind(obs.RequestKind) && (rec != nil || threadID != "") && is401 {
		p.auth.CheckTokenRejected(ctx, obs.AccountID, recString(rec, func(r *activeTurnRecord) string { return r.WireAccessToken }))
		return
	}
	isAux := p.isAuxObservation(obs, rec, "")
	if !isAux && obs.RateLimits != nil {
		p.turns.StashRateLimits(obs.AccountID, turnID, rec, obs.RateLimits, nowMs)
	}
	var meta simstate.ThreadMeta
	if !isAux && metaThreadID != "" {
		if !failed && strings.TrimSpace(obs.TurnState) == "" && strings.TrimSpace(obs.ResponseID) == "" {
			kMeta := simstate.KeyThreadMeta(obs.AccountID, metaThreadID)
			rawMeta, okMeta := p.store.PeekL1(kMeta)
			if !okMeta && rec == nil {
				rawMeta, okMeta = p.store.ReadBackendOnly(ctx, kMeta)
			}
			if okMeta && len(rawMeta) > 0 {
				_ = json.Unmarshal(rawMeta, &meta)
			}
		} else {
			meta = p.syncThreadMetaObsCAS(ctx, obs.AccountID, metaThreadID, obs, failed, false, nowMs)
		}
	}
	if !failed && (obs.Status == http.StatusSwitchingProtocols || (obs.Status >= 200 && obs.Status < 300)) {
		p.maybeTriggerThreadInitFromObs(ctx, obs.AccountID, obs, rec, meta, isAux, now)
	}
}

func (p *IngestPool) ingestTurnDone(ctx context.Context, obs BridgeWireObservation) {
	now := p.store.Now()
	nowMs := now.UnixMilli()
	isChatGPT := obs.URL == "" || simstate.IsChatGPTCookieTarget(obs.URL, p.stateMgr.ChatGPTHost())
	isWS426 := obs.IsWSUpgradeRequired()
	failed := obs.IsUpstreamFailure()
	is401 := obs.IsUnauthorized()

	threadID, turnID := strings.TrimSpace(obs.ThreadID), strings.TrimSpace(obs.TurnID)
	obsLogicalID := cmp.Or(strings.TrimSpace(obs.LogicalThreadID), threadID)
	rec := p.turns.Lookup(obs.AccountID, obsLogicalID, threadID, turnID, !isWS426, failed)
	if rec != nil {
		defer rec.zeroAll()
	}
	metaThreadID := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.LogicalThreadID }), obsLogicalID)
	effectiveThreadID := cmp.Or(threadID, recString(rec, func(r *activeTurnRecord) string { return r.FinalThreadID }))

	p.applyTurnTransportState(ctx, obs, isChatGPT, failed, metaThreadID, effectiveThreadID, now)
	p.observeWhamQuotaPairing(ctx, obs, now)
	if isUntrackedTestObs(obs, rec) || isNonTurnObsRequestKind(obs.RequestKind) {
		if isWS426 && (turnID == "" || (rec != nil && rec.IsPrewarm)) {
			p.turns.ConsumePrewarmRecord(obs.AccountID, metaThreadID, effectiveThreadID, rec)
		}
		return
	}
	if isWS426 {
		p.applyObsModelsETag(ctx, obs, isChatGPT, now)
		p.maybeRecordConfirmedWSObs(obs, rec, simstate.ThreadMeta{}, turnID, true, now)
		p.maybeRecordWSFallbackToHTTP(obs, rec, metaThreadID, now)
		if turnID == "" || (rec != nil && rec.IsPrewarm) {
			p.turns.ConsumePrewarmRecord(obs.AccountID, metaThreadID, effectiveThreadID, rec)
		}
		return
	}
	p.maybeRecordWSFallbackToHTTP(obs, rec, metaThreadID, now)
	isTurn401 := is401 && !isNonTurnObsRequestKind(obs.RequestKind)
	if !isTurn401 && obs.AccountID > 0 {
		if len(obs.ReasoningItems) > 0 {
			p.stateMgr.RecordAccountEncHashes(ctx, obs.AccountID, obs.ReasoningItems, nowMs)
		}
		if len(obs.RectifiedEncHashes) > 0 {
			p.stateMgr.EvictAccountEncHashes(ctx, obs.AccountID, obs.RectifiedEncHashes)
		}
	}
	p.applyObsModelsETag(ctx, obs, isChatGPT, now)
	if isChatGPT && (rec != nil || threadID != "") && isTurn401 {
		p.auth.CheckTokenRejected(ctx, obs.AccountID, recString(rec, func(r *activeTurnRecord) string { return r.WireAccessToken }))
	}

	isAux := p.isAuxObservation(obs, rec, "")
	rollbackFirst := !isAux && obs.Status == 0 && rec != nil && rec.IsFirstTurn
	p.settlePoolSlot(ctx, obs, isAux, failed, rollbackFirst, effectiveThreadID, turnID)
	if isTurn401 {
		return
	}

	var meta simstate.ThreadMeta
	var rawMeta []byte
	var metaKnown bool
	hasMeta := !isAux && metaThreadID != ""
	if hasMeta {
		meta, rawMeta, metaKnown = p.loadTurnThreadMeta(ctx, obs.AccountID, metaThreadID)
	}
	isAux = p.isAuxObservation(obs, rec, meta.LastThreadSource)
	if isAux {
		hasMeta = false
	}
	p.maybeRecordConfirmedWSObs(obs, rec, meta, turnID, obs.IsWSHandshakeFailure(), now)

	// Pre-first-frame abort (Status == 0) with zero registered turn state or PendingTurn is ignored;
	// registered in-flight turns settle cleanly through completeTurnTelemetry (after ensuring thread_initialized).
	if obs.Status == 0 && strings.TrimSpace(obs.ResponseID) == "" && obs.Usage == nil &&
		rec == nil && meta.PendingTurn == nil && turnID == "" {
		if hasMeta {
			_ = p.syncThreadMetaObsCASWithInitial(ctx, obs.AccountID, metaThreadID, obs, true, rollbackFirst, metaKnown, rawMeta, nowMs)
		}
		return
	}
	if !failed && (obs.Status == http.StatusSwitchingProtocols || (obs.Status >= 200 && obs.Status < 300)) {
		p.maybeTriggerThreadInitFromObs(ctx, obs.AccountID, obs, rec, meta, isAux, now)
	} else if obs.Status == 0 || failed {
		p.maybeTriggerThreadInitFromObs(ctx, obs.AccountID, obs, rec, meta, isAux, now)
	}
	if !isAux && !failed {
		p.stateMgr.PersistResponseLineage(ctx, obs.AccountID, obs.ResponseID, p.buildResponseLineage(obs, rec, meta, metaThreadID, effectiveThreadID, turnID))
	}
	p.recordTurnReasoning(ctx, obs, isAux, metaThreadID, nowMs)
	p.completeTurnTelemetry(ctx, obs, rec, meta, hasMeta, metaKnown, rawMeta, isAux, metaThreadID, effectiveThreadID, turnID, failed, rollbackFirst, now, nowMs)
}
