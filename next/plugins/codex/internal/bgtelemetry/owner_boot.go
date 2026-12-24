package bgtelemetry

import (
	"context"
	"encoding/json"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/simstate"
)

func (o *OwnerSupervisor) runAccountOwnerLoop(w *accountWorker) {
	defer o.wgDone()
	checkInterval := max(min(o.otlpInterval, max(o.ownerLockTTL/3, 5*time.Millisecond), 10*time.Second), 5*time.Millisecond)
	ticker := time.NewTicker(checkInterval)
	defer ticker.Stop()

	lastOTLPMs := o.store.NowMs()
	if w.hasPendingWake() && o.runOwnerStepWithSeq(w, &lastOTLPMs, true) {
		return
	}
	for {
		keepDone := w.ownerKeepDone(o.bgCtx)
		select {
		case <-o.bgCtx.Done():
			return
		case <-w.stopCh:
			return
		case <-keepDone:
			if o.runOwnerStepWithSeq(w, &lastOTLPMs, false) {
				return
			}
		case ack := <-w.wakeCh:
			stop := o.runOwnerStepWithSeq(w, &lastOTLPMs, true)
			if ack != nil {
				close(ack)
			}
			if stop {
				return
			}
		case <-ticker.C:
			if o.runOwnerStepWithSeq(w, &lastOTLPMs, false) {
				return
			}
		}
	}
}

func (o *OwnerSupervisor) runOwnerStepWithSeq(w *accountWorker, lastOTLPMs *int64, forceCheck bool) bool {
	seq := w.currentWakeSeq()
	stop := o.stepAccountOwner(o.bgCtx, w, lastOTLPMs, forceCheck)
	w.markWakeDone(seq)
	return stop
}

func (o *OwnerSupervisor) WaitPendingWakes(ctx context.Context) error {
	o.mu.Lock()
	workers := make([]*accountWorker, 0, len(o.owners))
	for _, w := range o.owners {
		if w.hasPendingWake() {
			workers = append(workers, w)
		}
	}
	o.mu.Unlock()
	for _, w := range workers {
		if !w.hasPendingWake() {
			continue
		}
		ack := make(chan struct{})
		select {
		case w.wakeCh <- ack:
			select {
			case <-ack:
			case <-w.stopCh:
			case <-ctx.Done():
				return ctx.Err()
			case <-o.bgCtx.Done():
				return o.bgCtx.Err()
			}
		case <-w.stopCh:
		case <-ctx.Done():
			return ctx.Err()
		case <-o.bgCtx.Done():
			return o.bgCtx.Err()
		}
	}
	return nil
}

func (o *OwnerSupervisor) TriggerAllTicks(ctx context.Context) {
	o.mu.Lock()
	workers := make([]*accountWorker, 0, len(o.owners))
	for _, w := range o.owners {
		workers = append(workers, w)
	}
	o.mu.Unlock()
	for _, w := range workers {
		if w.isStopped() {
			continue
		}
		ack := make(chan struct{})
		select {
		case w.wakeCh <- ack:
			select {
			case <-ack:
			case <-w.stopCh:
			case <-ctx.Done():
				return
			case <-o.bgCtx.Done():
				return
			}
		case <-w.stopCh:
		case <-ctx.Done():
			return
		case <-o.bgCtx.Done():
			return
		}
	}
}

func (o *OwnerSupervisor) checkAccountBeforeBootStep(ctx, bootKeepCtx context.Context, accountID int64) bool {
	if ctx.Err() != nil || (bootKeepCtx != nil && bootKeepCtx.Err() != nil) || o.shuttingDown.Load() {
		return false
	}
	if _, held := o.OwnerAuthSnapshot(accountID); !held {
		return false
	}
	enabled, checkOK := o.sender.CheckAccountEnabled(ctx, accountID)
	if !checkOK {
		return false
	}
	if !enabled {
		if o.sender.onAccountDisabled != nil {
			o.sender.onAccountDisabled(ctx, accountID)
		}
		return false
	}
	return true
}

func (o *OwnerSupervisor) resetBootDispatched(accountID int64) {
	if w := o.lookupWorker(accountID); w != nil {
		w.mu.Lock()
		w.bootDispatched = false
		w.mu.Unlock()
	}
}

func (o *OwnerSupervisor) flushPendingPersonaShards(ctx context.Context, accountID int64, st *ClientState) {
	if st == nil || st.PendingFlushPersona == nil {
		return
	}
	oldPersona := *st.PendingFlushPersona
	now := o.store.Now()
	_ = o.shards.FlushLocalShardsAndDirty(ctx)
	if oldPersona.UserAgent != "" {
		o.harvestAndExportShards(ctx, accountID, oldPersona, st, now, true)
	}
	updated, ok := o.auth.MutateClientState(ctx, accountID, simstate.BroadcastEventClientStateSync, func(cur *ClientState, _ bool) bool {
		if cur.PendingFlushPersona == nil {
			return false
		}
		cur.PendingFlushPersona = nil
		return true
	})
	if ok {
		*st = updated
	} else {
		st.PendingFlushPersona = nil
	}
}

// runColdBootHandshakes executes codex-rs 0.179.0 background boot handshakes under w.keepCtx ([P2] F-13):
//   - Step 0: wham/accounts/check (WhamUserAgent, no originator)
//   - Step 1: [if IsManagedConfigPlan] wham/config/bundle (trigger="startup")
//   - Step 2: codex/models (purpose = ColdBootModelsPurpose(auth.Persona) [P1-4])
//   - Step 3: wham/settings/user
//   - Step 4: [if codex-tui && !FedRAMP] wham/security-setup (3s non-aborting startup prefetch)
func (o *OwnerSupervisor) runColdBootHandshakes(ctx context.Context, accountID int64, auth accountAuthSnapshot, st ClientState) {
	leaseCtx, cancelLease := o.deriveLeaseContext(ctx, o.lookupWorker(accountID))
	defer cancelLease()
	if !o.checkAccountBeforeBootStep(leaseCtx, nil, accountID) {
		return
	}
	bootLH, gotBoot := o.store.TryAcquireLock(leaseCtx, LockNameBoot(accountID), o.bootLockTTL)
	if !gotBoot {
		return
	}
	defer func() { _ = bootLH.Release(ctx) }()
	bootKeepCtx, stopBootKeep := bootLH.Keep(leaseCtx)
	defer stopBootKeep()

	if raw, ok := o.store.GetFresh(bootKeepCtx, simstate.KeyClientState(accountID), simstate.TTLClientState); ok && len(raw) > 0 {
		_ = json.Unmarshal(raw, &st)
	}
	if fresh, ok := o.auth.LoadFreshClientAuth(bootKeepCtx, accountID); ok && fresh.AccessToken != "" {
		o.UpdateHeldOwnerAuth(accountID, fresh)
		auth = fresh
	}
	o.flushPendingPersonaShards(bootKeepCtx, accountID, &st)

	wasBootCompleted := st.BootCompleted
	pHash := personaTelemetryHash(auth.Persona)
	o.recordColdBootProcessStart(bootKeepCtx, accountID, auth.Persona, pHash, &st)

	steps := []func() bool{
		func() bool {
			return o.store.NowMs() < st.AccountsCheckDueMs || o.runBootStep(bootKeepCtx, accountID, func() bool {
				abort, _ := o.fetchAccountsCheckBackground(bootKeepCtx, accountID, auth, &st)
				return !abort
			})
		},
		func() bool {
			nowMs := o.store.NowMs()
			if !persona.IsManagedConfigPlan(st.PlanType) || (st.LastBundleMs != 0 && nowMs-st.LastBundleMs < o.bundleInterval.Milliseconds()) {
				return true
			}
			useWhamUA := persona.ResolvePersonaTelemetrySpec(auth.Persona.Originator, auth.Persona.ClientName).BaseSessionSource == "cli"
			return o.runBootStep(bootKeepCtx, accountID, func() bool {
				abort, _ := o.fetchConfigBundleWithTrigger(bootKeepCtx, accountID, auth, &st, "startup", useWhamUA)
				return !abort
			})
		},
		func() bool {
			nowMs := o.store.NowMs()
			if st.LastModelsMs != 0 && nowMs-st.LastModelsMs < o.modelsInterval.Milliseconds() {
				return true
			}
			purpose := ColdBootModelsPurpose(auth.Persona)
			return o.runBootStep(bootKeepCtx, accountID, func() bool {
				abort, _ := o.fetchModelsWithState(bootKeepCtx, accountID, auth, &st, purpose)
				return !abort
			})
		},
		func() bool {
			return st.SettingsFetched || o.runBootStep(bootKeepCtx, accountID, func() bool {
				abort, _ := o.fetchUserSettingsBackground(bootKeepCtx, accountID, auth, &st)
				return !abort
			})
		},
		func() bool {
			if !wasBootCompleted && isCodexTUIPersona(auth.Persona) && !auth.FedRAMP &&
				o.checkAccountBeforeBootStep(bootKeepCtx, bootKeepCtx, accountID) {
				o.prefetchSecuritySetupBackground(bootKeepCtx, accountID, auth)
			}
			return true
		},
	}
	for _, step := range steps {
		if !step() {
			return
		}
	}
	doneMs := o.store.NowMs()
	_, _ = o.auth.MutateClientState(bootKeepCtx, accountID, simstate.BroadcastEventClientStateSync, func(cur *ClientState, _ bool) bool {
		untilMs := doneMs + DefaultProcessResidencyTTL.Milliseconds()
		if cur.BootCompleted && cur.ProcessResidentUntilMs >= untilMs && (pHash == "" || cur.PersonaHash == pHash) {
			return false
		}
		cur.BootCompleted = true
		cur.ProcessResidentUntilMs = max(cur.ProcessResidentUntilMs, untilMs)
		if pHash != "" {
			cur.PersonaHash = pHash
		}
		return true
	})
}

func (o *OwnerSupervisor) recordColdBootProcessStart(ctx context.Context, accountID int64, p persona.Persona, pHash string, st *ClientState) {
	if st.ProcessStartRecorded {
		return
	}
	now := o.store.Now()
	nowMs := now.UnixMilli()
	o.shards.Record(accountID, now, func(sh *OtelMinuteShard) { sh.RecordProcessStart(p, now.UnixNano()) })
	if updated, ok := o.auth.MutateClientState(ctx, accountID, simstate.BroadcastEventClientStateSync, func(cur *ClientState, _ bool) bool {
		if cur.ProcessStartRecorded {
			return false
		}
		cur.ProcessStartRecorded = true
		if cur.BootedAtMs == 0 {
			cur.BootedAtMs = nowMs
		}
		cur.ProcessResidentUntilMs = nowMs + DefaultProcessResidencyTTL.Milliseconds()
		if pHash != "" {
			cur.PersonaHash = pHash
		}
		return true
	}); ok {
		*st = updated
	}
}

func (o *OwnerSupervisor) runBootStep(bootKeepCtx context.Context, accountID int64, fn func() bool) bool {
	return o.checkAccountBeforeBootStep(bootKeepCtx, bootKeepCtx, accountID) && fn()
}
