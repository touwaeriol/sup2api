package bgtelemetry

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/kvstore"
)

type accountWorker struct {
	mu             sync.Mutex
	accountID      int64
	persona        persona.Persona
	proxyFP        string
	installID      string
	lastWokenMs    int64
	lastSignalMs   int64
	holdingOwner   bool
	lockHandle     *kvstore.LockHandle
	stopKeep       context.CancelFunc
	keepCtx        context.Context
	auth           accountAuthSnapshot
	pendingAuth    accountAuthSnapshot
	bootDispatched bool
	wakeSeq        uint64
	doneSeq        uint64
	wakeCh         chan chan struct{}
	stopCh         chan struct{}
	stopped        bool
	otlpDueMs      atomic.Int64
	modelsDueMs    atomic.Int64
	bundleDueMs    atomic.Int64
	pendingSweepMs atomic.Int64
}

func ensureWorkerIntervalMs(slot *atomic.Int64, base time.Duration) int64 {
	if cur := slot.Load(); cur > 0 {
		return cur
	}
	next := max(jitterPeriodicIntervalMs(base), 1)
	slot.Store(next)
	return next
}

func rollWorkerIntervalMs(slot *atomic.Int64, base time.Duration) {
	slot.Store(max(jitterPeriodicIntervalMs(base), 1))
}

func (w *accountWorker) isStopped() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.stopped
}

func (w *accountWorker) hasPendingWake() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return !w.stopped && w.doneSeq < w.wakeSeq
}

func (w *accountWorker) currentWakeSeq() uint64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.wakeSeq
}

func (w *accountWorker) markWakeDone(seq uint64) {
	w.mu.Lock()
	if seq > w.doneSeq {
		w.doneSeq = seq
	}
	w.mu.Unlock()
}

func (w *accountWorker) ownerKeepDone(bgCtx context.Context) <-chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.holdingOwner && w.keepCtx != nil && w.keepCtx != bgCtx {
		return w.keepCtx.Done()
	}
	return nil
}

// OwnerSupervisor manages at-most-one background client-owner loop per active account
// across the cluster (`telemetry:owner:<acct_id>`) without synchronous request-path lock RPCs.
type OwnerSupervisor struct {
	store          *kvstore.Store
	stateMgr       *simstate.Manager
	shards         *ShardBuffer
	turns          *TurnRecordStore
	sender         *AsyncSender
	auth           *AuthSync
	officialVer    string
	otlpInterval   time.Duration
	modelsInterval time.Duration
	bundleInterval time.Duration
	idleTimeout    time.Duration
	ownerLockTTL   time.Duration
	bootLockTTL    time.Duration
	bgCtx          context.Context
	shuttingDown   *atomic.Bool
	tryWGAdd       func(int) bool
	wgDone         func()
	ensureStarted  func()
	onPlanVerified func(ctx context.Context, accountID int64, planType string)

	mu             sync.Mutex
	owners         map[int64]*accountWorker
	settingsClaims map[int64]*settingsFetchClaim
	warmups        map[int64]*accountWarmupSlot
	quotaPairs     map[int64]*quotaPairState
}

type ownerSupervisorConfig struct {
	store          *kvstore.Store
	stateMgr       *simstate.Manager
	shards         *ShardBuffer
	turns          *TurnRecordStore
	sender         *AsyncSender
	auth           *AuthSync
	officialVer    string
	otlpInterval   time.Duration
	modelsInterval time.Duration
	bundleInterval time.Duration
	idleTimeout    time.Duration
	ownerLockTTL   time.Duration
	bootLockTTL    time.Duration
	bgCtx          context.Context
	shuttingDown   *atomic.Bool
	tryWGAdd       func(int) bool
	wgDone         func()
	ensureStarted  func()
	onPlanVerified func(ctx context.Context, accountID int64, planType string)
}

func newOwnerSupervisor(cfg ownerSupervisorConfig) *OwnerSupervisor {
	return &OwnerSupervisor{
		store: cfg.store, stateMgr: cfg.stateMgr, shards: cfg.shards, turns: cfg.turns,
		sender: cfg.sender, auth: cfg.auth, officialVer: cfg.officialVer,
		otlpInterval: cfg.otlpInterval, modelsInterval: cfg.modelsInterval,
		bundleInterval: cfg.bundleInterval, idleTimeout: cfg.idleTimeout,
		ownerLockTTL: cfg.ownerLockTTL, bootLockTTL: cfg.bootLockTTL,
		bgCtx: cfg.bgCtx, shuttingDown: cfg.shuttingDown,
		tryWGAdd: cfg.tryWGAdd, wgDone: cfg.wgDone, ensureStarted: cfg.ensureStarted,
		onPlanVerified: cfg.onPlanVerified,
		owners:         make(map[int64]*accountWorker),
		settingsClaims: make(map[int64]*settingsFetchClaim),
		warmups:        make(map[int64]*accountWarmupSlot),
		quotaPairs:     make(map[int64]*quotaPairState),
	}
}

func (o *OwnerSupervisor) lookupWorker(accountID int64) *accountWorker {
	o.mu.Lock()
	w := o.owners[accountID]
	o.mu.Unlock()
	return w
}

func (o *OwnerSupervisor) removeWorker(accountID int64, w *accountWorker) {
	o.mu.Lock()
	if o.owners[accountID] == w {
		delete(o.owners, accountID)
	}
	o.mu.Unlock()
}

func (o *OwnerSupervisor) HasLocalOwner(accountID int64) bool {
	w := o.lookupWorker(accountID)
	return w != nil && !w.isStopped()
}

func (o *OwnerSupervisor) IsHoldingOwner(accountID int64) bool {
	w := o.lookupWorker(accountID)
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.holdingOwner && !w.stopped && (w.keepCtx == nil || w.keepCtx.Err() == nil)
}

func (o *OwnerSupervisor) OwnerAuthSnapshot(accountID int64) (accountAuthSnapshot, bool) {
	w := o.lookupWorker(accountID)
	if w == nil {
		return accountAuthSnapshot{}, false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.holdingOwner || w.stopped || w.auth.AccessToken == "" || (w.keepCtx != nil && w.keepCtx.Err() != nil) {
		return accountAuthSnapshot{}, false
	}
	return w.auth, true
}

func (o *OwnerSupervisor) OwnerPersonaSnapshot(accountID int64) (persona.Persona, bool) {
	w := o.lookupWorker(accountID)
	if w == nil {
		return persona.Persona{}, false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped {
		return persona.Persona{}, false
	}
	return w.persona, true
}

func (o *OwnerSupervisor) Nudge(accountID int64) {
	if w := o.lookupWorker(accountID); w != nil && !w.isStopped() {
		select {
		case w.wakeCh <- nil:
		default:
		}
	}
}

func (o *OwnerSupervisor) NudgeAll() {
	o.mu.Lock()
	ids := make([]int64, 0, len(o.owners))
	for id := range o.owners {
		ids = append(ids, id)
	}
	o.mu.Unlock()
	for _, id := range ids {
		o.Nudge(id)
	}
}

func (o *OwnerSupervisor) NudgeReboot(accountID int64) {
	w := o.lookupWorker(accountID)
	if w == nil {
		return
	}
	w.mu.Lock()
	if !w.stopped {
		w.bootDispatched = false
		w.wakeSeq++
	}
	w.mu.Unlock()
	select {
	case w.wakeCh <- nil:
	default:
	}
}

func (o *OwnerSupervisor) UpdateHeldOwnerAuth(accountID int64, snap accountAuthSnapshot) {
	if snap.AccessToken == "" {
		return
	}
	snap.ensureClaims()
	w := o.lookupWorker(accountID)
	if w == nil {
		return
	}
	tokenChanged := false
	w.mu.Lock()
	if !w.stopped && (!w.holdingOwner || !isTokenSnapshotOlder(snap, w.auth)) {
		prevTok := w.auth.AccessToken
		if !w.holdingOwner {
			prevTok = w.pendingAuth.AccessToken
		}
		tokenChanged = prevTok != "" && prevTok != snap.AccessToken
		w.persona, w.proxyFP, w.installID = snap.Persona, snap.ProxyFP, snap.InstallationID
		if w.holdingOwner {
			w.auth = snap
		} else {
			w.pendingAuth = snap
		}
	}
	w.mu.Unlock()
	if tokenChanged {
		o.clearPendingStatsigBackoffAndNudge(o.bgCtx, accountID)
	}
}
