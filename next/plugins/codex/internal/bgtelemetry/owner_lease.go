package bgtelemetry

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/kvstore"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/simstate"
)

// WakeOrUpdate updates local worker metadata and signals w.wakeCh asynchronously
// WITHOUT calling TryAcquireLock on the caller goroutine ([P1] F-06 & [P1] F-09).
func (o *OwnerSupervisor) WakeOrUpdate(accountID int64, auth accountAuthSnapshot, cliState ClientState, preservePersona bool) {
	if accountID <= 0 || o.shuttingDown.Load() {
		return
	}
	o.ensureStarted()
	auth.ensureClaims()

	o.mu.Lock()
	w := o.owners[accountID]
	startedNew := false
	if w == nil || w.isStopped() {
		w = &accountWorker{
			accountID: accountID, persona: auth.Persona,
			proxyFP: auth.ProxyFP, installID: auth.InstallationID,
			wakeCh: make(chan chan struct{}, 8), stopCh: make(chan struct{}),
		}
		o.owners[accountID] = w
		startedNew = true
	}
	o.mu.Unlock()

	nowMs := o.store.NowMs()
	w.mu.Lock()
	if !preservePersona && (!w.holdingOwner || auth.AccessToken != "") {
		if auth.Persona.UserAgent != "" || auth.Persona.Originator != "" {
			w.persona = auth.Persona
		}
		w.proxyFP = cmp.Or(auth.ProxyFP, w.proxyFP)
		w.installID = cmp.Or(auth.InstallationID, w.installID)
	}
	w.lastWokenMs = max(w.lastWokenMs, cmp.Or(cliState.LastActiveMs, nowMs))
	if auth.AccessToken != "" {
		if w.holdingOwner {
			if !isTokenSnapshotOlder(auth, w.auth) {
				w.auth = auth
			}
		} else if w.pendingAuth.AccessToken == "" || !isTokenSnapshotOlder(auth, w.pendingAuth) {
			w.pendingAuth = auth
		}
	}
	residencyExpired := cliState.ProcessResidentUntilMs > 0 && nowMs >= cliState.ProcessResidentUntilMs
	crossedMin := w.lastSignalMs <= 0 || (nowMs/60_000) != (w.lastSignalMs/60_000)
	var needWake bool
	if startedNew || crossedMin || cliState.PendingFlushPersona != nil || residencyExpired {
		needWake = true
	} else if w.holdingOwner && (w.keepCtx == nil || w.keepCtx.Err() == nil) {
		needWake = (!w.bootDispatched && cliState.needsColdBoot(nowMs)) || w.auth.AccessToken == ""
	} else {
		needWake = nowMs-w.lastSignalMs >= 2_000
	}
	if needWake {
		w.lastSignalMs = nowMs
		w.wakeSeq++
	}
	w.mu.Unlock()

	if startedNew {
		if !o.tryWGAdd(1) {
			o.removeWorker(accountID, w)
			return
		}
		go o.runAccountOwnerLoop(w)
		return
	}
	if needWake {
		select {
		case w.wakeCh <- nil:
		default:
		}
	}
}

// reconcileOwnerLease detaches expired leases and acquires telemetry:owner:<acct_id>
// OUTSIDE w.mu so hot-path WakeOrUpdate / OwnerAuthSnapshot NEVER wait on lock RPCs ([P1] F-06).
func (o *OwnerSupervisor) reconcileOwnerLease(ctx context.Context, w *accountWorker, idle bool) (bool, bool, persona.Persona, accountAuthSnapshot) {
	w.mu.Lock()
	if w.stopped {
		w.mu.Unlock()
		return false, true, persona.Persona{}, accountAuthSnapshot{}
	}
	var staleRel func(context.Context)
	if w.holdingOwner && w.keepCtx != nil && w.keepCtx.Err() != nil {
		staleRel = o.detachOwnerReleaseLocked(w)
	}
	needAcquire := !w.holdingOwner && !idle && !o.shuttingDown.Load()
	preWakeSeq := w.wakeSeq
	w.mu.Unlock()

	if staleRel != nil {
		staleRel(ctx)
	}
	var lh *kvstore.LockHandle
	var gotLock bool
	if needAcquire {
		lh, gotLock = o.store.TryAcquireLock(ctx, LockNameOwner(w.accountID), o.ownerLockTTL)
	}

	w.mu.Lock()
	if w.stopped || o.shuttingDown.Load() {
		w.mu.Unlock()
		if gotLock && lh != nil {
			_ = lh.Release(ctx)
		}
		return false, true, persona.Persona{}, accountAuthSnapshot{}
	}
	if needAcquire {
		if gotLock && !w.holdingOwner {
			w.holdingOwner, w.lockHandle = true, lh
			w.keepCtx, w.stopKeep = lh.Keep(o.bgCtx)
			lh = nil
			if w.pendingAuth.AccessToken != "" {
				w.auth = w.pendingAuth
				w.pendingAuth.zero()
			}
		} else if !gotLock && !w.holdingOwner && w.wakeSeq == preWakeSeq {
			w.auth.zero()
			w.pendingAuth.zero()
		}
	}
	holding, p, auth := w.holdingOwner, w.persona, w.auth
	if idle && !holding {
		w.stopped = true
		close(w.stopCh)
		w.auth.zero()
		w.pendingAuth.zero()
		w.mu.Unlock()
		if gotLock && lh != nil {
			_ = lh.Release(ctx)
		}
		o.removeWorker(w.accountID, w)
		return false, true, persona.Persona{}, accountAuthSnapshot{}
	}
	w.mu.Unlock()
	if gotLock && lh != nil {
		_ = lh.Release(ctx)
	}
	return holding, false, p, auth
}

func (o *OwnerSupervisor) detachOwnerReleaseLocked(w *accountWorker) func(context.Context) {
	if w.stopKeep != nil {
		w.stopKeep()
		w.stopKeep = nil
	}
	w.keepCtx = nil
	lh := w.lockHandle
	w.lockHandle = nil
	w.holdingOwner, w.bootDispatched = false, false
	w.auth.zero()
	w.pendingAuth.zero()
	if lh == nil {
		return nil
	}
	return func(ctx context.Context) { _ = lh.Release(ctx) }
}

// deriveLeaseContext binds parentCtx to w.keepCtx so losing the owner lease immediately cancels
// in-flight owner HTTP requests ([P2] F-13).
func (o *OwnerSupervisor) deriveLeaseContext(parentCtx context.Context, w *accountWorker) (context.Context, context.CancelFunc) {
	if w == nil {
		return context.WithCancel(parentCtx)
	}
	w.mu.Lock()
	var keepCtx context.Context
	lost := !w.holdingOwner || w.stopped
	if !lost {
		keepCtx = w.keepCtx
	}
	w.mu.Unlock()
	if lost || (keepCtx != nil && keepCtx.Err() != nil) {
		cctx, cancel := context.WithCancel(parentCtx)
		cancel()
		return cctx, cancel
	}
	if keepCtx == nil || keepCtx == parentCtx {
		return context.WithCancel(parentCtx)
	}
	opCtx, cancel := context.WithCancel(parentCtx)
	stopAfter := context.AfterFunc(keepCtx, cancel)
	return opCtx, func() {
		stopAfter()
		cancel()
	}
}

func (o *OwnerSupervisor) AbortMatchingToken(ctx context.Context, accountID int64, rejectedTokenHash string, forceStop bool) {
	w := o.lookupWorker(accountID)
	if w == nil {
		return
	}
	w.mu.Lock()
	if !forceStop && rejectedTokenHash != "" && w.holdingOwner && !w.stopped && w.auth.AccessToken != "" {
		curHash := tokenShortHash(w.auth.AccessToken)
		if curHash != "" && curHash != rejectedTokenHash {
			retired := false
			if rawSt, ok := o.store.PeekL1(simstate.KeyClientState(accountID)); ok && len(rawSt) > 0 {
				var st ClientState
				retired = json.Unmarshal(rawSt, &st) == nil && slices.Contains(st.RetiredTokenHashes, curHash)
			}
			if !retired {
				w.mu.Unlock()
				return
			}
		}
	}
	rel := o.detachOwnerReleaseLocked(w)
	if !w.stopped {
		w.stopped = true
		close(w.stopCh)
	}
	w.mu.Unlock()
	o.auth.ClearMemo(accountID)
	o.store.DeleteL1(KeyClientAuth(accountID))
	o.removeWorker(accountID, w)
	if rel != nil {
		if ctx != nil && ctx.Err() == nil {
			rel(ctx)
		} else {
			o.sender.EnqueueControl(func(cctx context.Context) { rel(cctx) })
		}
	}
}

func (o *OwnerSupervisor) AbortFromBroadcast(accountID int64, rawPayload []byte) {
	var msg OwnerAbortPayload
	if len(rawPayload) > 0 && rawPayload[0] == '{' {
		_ = json.Unmarshal(rawPayload, &msg)
	}
	o.AbortMatchingToken(nil, accountID, strings.TrimSpace(msg.RejectedTokenHash), msg.ForceStop)
}
