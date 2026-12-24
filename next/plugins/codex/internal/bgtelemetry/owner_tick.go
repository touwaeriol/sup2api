package bgtelemetry

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/kvstore"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/simstate"
)

func (o *OwnerSupervisor) RefreshHeldOwnerAuthByID(ctx context.Context, accountID int64) (accountAuthSnapshot, bool) {
	w := o.lookupWorker(accountID)
	if w == nil {
		return accountAuthSnapshot{}, false
	}
	auth, _ := o.refreshHeldOwnerAuth(ctx, w)
	return auth, auth.AccessToken != ""
}

func (o *OwnerSupervisor) refreshHeldOwnerAuth(ctx context.Context, w *accountWorker) (accountAuthSnapshot, persona.Persona) {
	if fresh, ok := o.auth.LoadFreshClientAuth(ctx, w.accountID); ok {
		w.mu.Lock()
		if !w.stopped && w.holdingOwner {
			w.auth, w.persona, w.proxyFP, w.installID = fresh, fresh.Persona, fresh.ProxyFP, fresh.InstallationID
		}
		auth, p := w.auth, w.persona
		w.mu.Unlock()
		return auth, p
	}
	w.mu.Lock()
	if o.store.Host() != nil && o.store.Host().KV() != nil {
		w.auth.zero()
	}
	auth, p := w.auth, w.persona
	w.mu.Unlock()
	return auth, p
}

func (o *OwnerSupervisor) YieldTokenlessOwner(accountID int64) {
	w := o.lookupWorker(accountID)
	if w == nil {
		return
	}
	w.mu.Lock()
	var rel func(context.Context)
	if w.holdingOwner && !w.stopped && w.auth.AccessToken == "" {
		rel = o.detachOwnerReleaseLocked(w)
	}
	w.mu.Unlock()
	if rel != nil {
		o.sender.EnqueueControl(func(cctx context.Context) {
			rctx, cancel := context.WithTimeout(cctx, 2*time.Second)
			rel(rctx)
			cancel()
		})
	}
}

func (o *OwnerSupervisor) stillHoldingOwner(ctx context.Context, w *accountWorker) bool {
	w.mu.Lock()
	if w.stopped || !w.holdingOwner {
		w.mu.Unlock()
		return false
	}
	var rel func(context.Context)
	if w.keepCtx != nil && w.keepCtx.Err() != nil {
		rel = o.detachOwnerReleaseLocked(w)
	}
	w.mu.Unlock()
	if rel != nil {
		rel(ctx)
		return false
	}
	return true
}

func (o *OwnerSupervisor) loadOwnerTickState(ctx context.Context, accountID int64) ClientState {
	kState := simstate.KeyClientState(accountID)
	var st ClientState
	if raw, ok := o.store.GetFresh(ctx, kState, simstate.TTLClientState); ok && len(raw) > 0 {
		_ = json.Unmarshal(raw, &st)
	} else if rawL1, okL1 := o.store.PeekL1(kState); okL1 && len(rawL1) > 0 {
		_ = json.Unmarshal(rawL1, &st)
	}
	return st
}

func (o *OwnerSupervisor) maybeDispatchOwnerColdBoot(w *accountWorker, st ClientState, auth accountAuthSnapshot, nowMs int64) {
	if !st.needsColdBoot(nowMs) || auth.AccessToken == "" {
		return
	}
	dispatchBoot := false
	var bootAuth accountAuthSnapshot
	w.mu.Lock()
	if w.holdingOwner && !w.stopped && !w.bootDispatched && w.auth.AccessToken != "" {
		w.bootDispatched, dispatchBoot, bootAuth = true, true, w.auth
	}
	w.mu.Unlock()
	if !dispatchBoot {
		return
	}
	stCopy, acctID := st, w.accountID
	o.sender.EnqueueHTTP(acctID, func() {
		bootAuth.zero()
		o.resetBootDispatched(acctID)
	}, func(sctx context.Context) {
		defer bootAuth.zero()
		defer o.resetBootDispatched(acctID)
		o.runColdBootHandshakes(sctx, acctID, bootAuth, stCopy)
	})
}

func (o *OwnerSupervisor) stepAccountOwner(ctx context.Context, w *accountWorker, lastOTLPMs *int64, forceCheck bool) (stopWorker bool) {
	if ctx.Err() != nil || o.shuttingDown.Load() {
		return true
	}
	now := o.store.Now()
	nowMs := now.UnixMilli()
	st := o.loadOwnerTickState(ctx, w.accountID)

	w.mu.Lock()
	if w.stopped {
		w.mu.Unlock()
		return true
	}
	lastActiveMs := cmp.Or(st.LastActiveMs, w.lastWokenMs)
	idle := lastActiveMs > 0 && nowMs-lastActiveMs >= o.idleTimeout.Milliseconds()
	w.mu.Unlock()

	if idle && o.stateMgr.HasAnyLiveWSLease(ctx, w.accountID, nowMs) {
		idle = false
	}

	holding, stopped, p, auth := o.reconcileOwnerLease(ctx, w, idle)
	if stopped {
		return true
	}
	if !holding {
		return false
	}
	leaseCtx, cancelLease := o.deriveLeaseContext(ctx, w)
	defer cancelLease()

	if auth.AccessToken == "" {
		auth, p = o.refreshHeldOwnerAuth(leaseCtx, w)
	}
	if idle {
		idleCutoffMs := max(lastActiveMs, nowMs-o.idleTimeout.Milliseconds())
		return o.executeSafeIdleShutdown(leaseCtx, w, auth, p, &st, idleCutoffMs, now)
	}

	enabled, checkOK := o.sender.CheckAccountEnabled(leaseCtx, w.accountID)
	if !checkOK {
		return false
	}
	if !enabled {
		o.abortOwnerOnDisabled(ctx, w)
		return true
	}

	if st.PendingFlushPersona != nil {
		o.flushPendingPersonaShards(leaseCtx, w.accountID, &st)
	}
	o.expireStaleOwnerResidency(leaseCtx, w, p, &st, nowMs)
	o.maybeDispatchOwnerColdBoot(w, st, auth, nowMs)

	crossedMinute := forceCheck && (now.Unix()/60 > (*lastOTLPMs/1000)/60)
	if crossedMinute || nowMs-*lastOTLPMs >= o.otlpInterval.Milliseconds() {
		if !o.stillHoldingOwner(ctx, w) {
			return false
		}
		*lastOTLPMs = nowMs
		_ = o.shards.FlushLocalShardsAndDirty(leaseCtx)
		o.harvestAndExportShards(leaseCtx, w.accountID, p, &st, now, false)
	}

	etagBackoffReady := st.LastModelsAttemptMs == 0 || nowMs-st.LastModelsAttemptMs >= ModelsETagRetryBackoffMs
	etagMismatch := st.BootCompleted && st.ModelsETag != "" && st.ModelsETag != st.LastFetchedModelsETag && etagBackoffReady
	modelsDue := etagMismatch || (st.LastModelsMs > 0 && nowMs-st.LastModelsMs >= o.modelsInterval.Milliseconds())
	bundleDue := persona.IsManagedConfigPlan(st.PlanType) && st.LastBundleMs > 0 && nowMs-st.LastBundleMs >= o.bundleInterval.Milliseconds()
	if (!modelsDue && !bundleDue) || !o.stillHoldingOwner(ctx, w) {
		return false
	}
	auth, _ = o.refreshHeldOwnerAuth(leaseCtx, w)
	if auth.AccessToken == "" {
		return false
	}
	if modelsDue && o.stillHoldingOwner(ctx, w) {
		if _, stop := o.fetchModelsWithState(leaseCtx, w.accountID, auth, &st, "maintenance"); stop {
			return true
		}
	}
	if bundleDue && o.stillHoldingOwner(ctx, w) {
		if _, stop := o.fetchConfigBundleWithTrigger(leaseCtx, w.accountID, auth, &st, "refresh", false); stop {
			return true
		}
	}
	return false
}

func (o *OwnerSupervisor) expireStaleOwnerResidency(ctx context.Context, w *accountWorker, p persona.Persona, st *ClientState, nowMs int64) {
	pHash := personaTelemetryHash(p)
	expired := st.ProcessResidentUntilMs > 0 && nowMs >= st.ProcessResidentUntilMs
	mismatch := pHash != "" && st.PersonaHash != "" && st.PersonaHash != pHash
	if !expired && !mismatch {
		return
	}
	updated, ok := o.auth.MutateClientState(ctx, w.accountID, simstate.BroadcastEventClientStateSync, func(cur *ClientState, _ bool) bool {
		curExp := cur.expireProcessResidencyIfDue(nowMs)
		curMismatch := pHash != "" && cur.PersonaHash != "" && cur.PersonaHash != pHash
		if !curExp && !curMismatch {
			return false
		}
		if curMismatch {
			cur.resetProcessResidency()
		}
		if pHash != "" {
			cur.PersonaHash = pHash
		}
		cur.BootedAtMs = nowMs
		return true
	})
	if ok {
		*st = updated
		o.resetBootDispatched(w.accountID)
	}
}

func (o *OwnerSupervisor) drainStalePendingTurnsOnIdle(ctx context.Context, accountID int64, auth accountAuthSnapshot, p persona.Persona, idleCutoffMs, nowMs int64) {
	keys := o.stateMgr.DiscoverAccountThreadMetaKeys(ctx, accountID)
	if len(keys) == 0 {
		return
	}
	emitAuth := auth
	if emitAuth.Persona.UserAgent == "" {
		emitAuth.Persona = p
	}
	for _, kMeta := range keys {
		if ctx.Err() != nil || o.shuttingDown.Load() {
			return
		}
		var drained *simstate.PendingTurnAggregate
		_, _, _ = kvstore.CASUpdateJSON(ctx, o.store, kMeta, simstate.TTLThreadMeta, kvstore.CASOptions[simstate.ThreadMeta]{
			BroadcastEvent:  simstate.BroadcastEventThreadStateSync,
			BroadcastAcctID: accountID,
			BroadcastRev:    func(t *simstate.ThreadMeta) uint64 { return t.Revision },
		}, func(cur *simstate.ThreadMeta, exists bool) (bool, error) {
			drained = nil
			if !exists || cur.PendingTurn == nil {
				return false, nil
			}
			if max(cur.UpdatedAtMs, cur.PendingTurn.LastStepCompletedMs, cur.PendingTurn.StartedAtMs) > idleCutoffMs {
				return false, nil
			}
			cp := cur.PendingTurn.Clone()
			drained, cur.PendingTurn = &cp, nil
			cur.Revision++
			cur.UpdatedAtMs = nowMs
			return true, nil
		})
		if drained != nil {
			o.auth.EmitSupersededPendingTurn(accountID, drained.ThreadID, drained, emitAuth, nowMs)
		}
	}
}

func (o *OwnerSupervisor) executeSafeIdleShutdown(ctx context.Context, w *accountWorker, auth accountAuthSnapshot, p persona.Persona, st *ClientState, idleCutoffMs int64, now time.Time) bool {
	o.flushPendingPersonaShards(ctx, w.accountID, st)
	o.drainStalePendingTurnsOnIdle(ctx, w.accountID, auth, p, idleCutoffMs, now.UnixMilli())
	_ = o.shards.FlushLocalShardsAndDirty(ctx)
	o.harvestAndExportShards(ctx, w.accountID, p, st, now, true)
	if o.shuttingDown.Load() {
		return true
	}
	if !o.stillHoldingOwner(ctx, w) || o.stateMgr.HasAnyLiveWSLease(ctx, w.accountID, o.store.NowMs()) {
		return false
	}
	aborted := false
	_, casApplied := o.auth.MutateClientState(ctx, w.accountID, simstate.BroadcastEventClientStateSync, func(cur *ClientState, _ bool) bool {
		if cur.LastActiveMs > 0 && o.store.NowMs()-cur.LastActiveMs < o.idleTimeout.Milliseconds() {
			aborted = true
			return false
		}
		retired := slices.Clone(cur.RetiredTokenHashes)
		for _, h := range st.RetiredTokenHashes {
			retired = appendRetiredTokenHash(retired, h)
		}
		nowMs := now.UnixMilli()
		pHash := cmp.Or(cur.PersonaHash, st.PersonaHash, personaTelemetryHash(p))
		residentUntilMs := max(cur.ProcessResidentUntilMs, st.ProcessResidentUntilMs, nowMs+DefaultProcessResidencyTTL.Milliseconds())
		*cur = ClientState{
			BootedAtMs:             cmp.Or(cur.BootedAtMs, st.BootedAtMs),
			BootCompleted:          cur.BootCompleted || st.BootCompleted,
			ProcessStartRecorded:   cur.ProcessStartRecorded || st.ProcessStartRecorded,
			ProcessResidentUntilMs: residentUntilMs,
			PersonaHash:            pHash,
			LastActiveMs:           0,
			AccountsCheckDueMs:     max(cur.AccountsCheckDueMs, st.AccountsCheckDueMs),
			PlanType:               cmp.Or(cur.PlanType, st.PlanType),
			AccountRoutingOverride: cmp.Or(cur.AccountRoutingOverride, st.AccountRoutingOverride),
			ModelsETag:             cmp.Or(cur.ModelsETag, st.ModelsETag),
			LastFetchedModelsETag:  cmp.Or(cur.LastFetchedModelsETag, st.LastFetchedModelsETag),
			LastModelsMs:           max(cur.LastModelsMs, st.LastModelsMs),
			LastModelsAttemptMs:    max(cur.LastModelsAttemptMs, st.LastModelsAttemptMs),
			LastBundleMs:           max(cur.LastBundleMs, st.LastBundleMs),
			LastOTLPExportNano:     max(cur.LastOTLPExportNano, st.LastOTLPExportNano),
			SettingsFetched:        cur.SettingsFetched || st.SettingsFetched,
			SettingsFetchedGen:     max(cur.SettingsFetchedGen, st.SettingsFetchedGen),
			PendingFlushPersona:    nil,
			TokenGeneration:        max(cur.TokenGeneration, st.TokenGeneration),
			LastTokenHash:          cmp.Or(cur.LastTokenHash, st.LastTokenHash),
			LastTokenIssuedAtSec:   max(cur.LastTokenIssuedAtSec, st.LastTokenIssuedAtSec),
			LastTokenExpiresAtSec:  max(cur.LastTokenExpiresAtSec, st.LastTokenExpiresAtSec),
			RetiredTokenHashes:     retired,
		}
		return true
	})
	if aborted || (!casApplied && o.store.Host() != nil && o.store.Host().KV() != nil) {
		return false
	}
	o.stateMgr.ClearIdleSessionSlots(ctx, w.accountID, idleCutoffMs, o.store.NowMs())
	o.auth.DeleteClientAuthIfIdle(ctx, w.accountID, idleCutoffMs)
	w.mu.Lock()
	rel := o.detachOwnerReleaseLocked(w)
	w.mu.Unlock()
	if rel != nil {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		rel(rctx)
		cancel()
	}
	w.mu.Lock()
	if !w.stopped {
		w.stopped = true
		close(w.stopCh)
	}
	w.mu.Unlock()
	o.removeWorker(w.accountID, w)
	return true
}

func (o *OwnerSupervisor) abortOwnerOnDisabled(ctx context.Context, w *accountWorker) {
	o.auth.DeleteClientAuth(ctx, w.accountID)
	w.mu.Lock()
	rel := o.detachOwnerReleaseLocked(w)
	if !w.stopped {
		w.stopped = true
		close(w.stopCh)
	}
	w.mu.Unlock()
	o.removeWorker(w.accountID, w)
	if rel != nil {
		rel(ctx)
	}
	payload, _ := json.Marshal(OwnerAbortPayload{ForceStop: true})
	o.store.PublishState(ctx, BroadcastEventOwnerAuthAbort, w.accountID, KeyOwnerAbort(w.accountID), payload, 5*time.Second, 0)
}
