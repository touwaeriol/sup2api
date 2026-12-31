package bgtelemetry

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

const settingsThrottleIntervalMs = 60_000

type settingsFetchClaim struct {
	tokenGen    uint64
	inFlight    bool
	nextRetryMs int64
}

func (o *OwnerSupervisor) tryClaimSettingsFetch(accountID int64, tokenGen uint64, nowMs int64) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.settingsClaims == nil {
		o.settingsClaims = make(map[int64]*settingsFetchClaim)
	}
	c := o.settingsClaims[accountID]
	if c == nil {
		o.settingsClaims[accountID] = &settingsFetchClaim{tokenGen: tokenGen, inFlight: true}
		return true
	}
	if c.inFlight && c.tokenGen >= tokenGen {
		return false
	}
	if c.tokenGen == tokenGen && c.nextRetryMs > 0 && nowMs < c.nextRetryMs {
		return false
	}
	c.tokenGen = max(c.tokenGen, tokenGen)
	c.inFlight = true
	return true
}

func (o *OwnerSupervisor) finishSettingsFetchClaim(accountID int64, tokenGen uint64, nextRetryMs int64) {
	o.mu.Lock()
	if c := o.settingsClaims[accountID]; c != nil && tokenGen >= c.tokenGen {
		c.inFlight = false
		c.nextRetryMs = nextRetryMs
	}
	o.mu.Unlock()
}

func isExplicitResumeEvolution(rawInitMode string) bool {
	switch strings.ToLower(strings.TrimSpace(rawInitMode)) {
	case "cold_resume", "resumed", "resume":
		return true
	default:
		return false
	}
}

// EnsureThreadInitializedOnUpstreamStartWithMode emits codex_thread_initialized (with initialization_mode and forked_from_thread_id),
// supports one-time "new" -> "resumed" evolution on cold_resume, and dispatches account-throttled wham/settings/user fetch once per token generation.
func (o *OwnerSupervisor) EnsureThreadInitializedOnUpstreamStartWithMode(
	ctx context.Context, accountID int64,
	threadID, sessionID, model, threadSource, parentThreadID, subagent, initMode, forkedFromThreadID string,
	isSubagent bool, subagentDepth int, auth accountAuthSnapshot, now time.Time,
) {
	threadID = strings.TrimSpace(threadID)
	if accountID <= 0 || threadID == "" || o.shuttingDown.Load() {
		return
	}
	var cliState ClientState
	if rawSt, okSt := o.store.PeekL1(simstate.KeyClientState(accountID)); okSt && len(rawSt) > 0 {
		_ = json.Unmarshal(rawSt, &cliState)
	}
	curGen := max(auth.TokenGeneration, cliState.TokenGeneration, uint64(1))
	accountSettingsDone := cliState.SettingsFetched && cliState.SettingsFetchedGen >= curGen
	wantResumedEvolution := isExplicitResumeEvolution(initMode)
	kInit := KeyThreadInit(accountID, threadID)
	kResumed := KeyThreadInitResumed(accountID, threadID)
	if rawL1, okL1 := o.store.PeekL1(kInit); okL1 && len(rawL1) > 0 {
		stInit := decodeThreadInitState(rawL1)
		resumedSatisfied := !wantResumedEvolution || stInit.ResumedInitialized || stInit.LastInitMode == "resumed"
		if stInit.Initialized && resumedSatisfied && (accountSettingsDone || (stInit.SettingsFetched && stInit.SettingsTokenGen == curGen)) {
			return
		}
	}
	lh, ok := o.store.TryAcquireLock(ctx, LockNameThreadInit(accountID, threadID), LockTTLThreadInit)
	if !ok {
		return
	}
	defer func() { _ = lh.Release(ctx) }()

	if rawFreshSt, okF := o.store.GetFresh(ctx, simstate.KeyClientState(accountID), simstate.TTLClientState); okF && len(rawFreshSt) > 0 {
		_ = json.Unmarshal(rawFreshSt, &cliState)
		curGen = max(auth.TokenGeneration, cliState.TokenGeneration, uint64(1))
	}
	accountSettingsDone = cliState.SettingsFetched && cliState.SettingsFetchedGen >= curGen
	var stInit ThreadInitState
	if rawInit, found := o.store.GetFresh(ctx, kInit, TTLThreadInit); found && len(rawInit) > 0 {
		stInit = decodeThreadInitState(rawInit)
	}
	if wantResumedEvolution && stInit.Initialized && !stInit.ResumedInitialized {
		if _, foundResumed := o.store.GetFresh(ctx, kResumed, TTLThreadInit); foundResumed {
			stInit.ResumedInitialized = true
		}
	}
	normMode := normalizeThreadInitializationMode(initMode, forkedFromThreadID)
	needInitial := !stInit.Initialized
	needResumed := !needInitial && wantResumedEvolution && !stInit.ResumedInitialized && stInit.LastInitMode != "resumed"
	needInit := needInitial || needResumed
	needSettings := !accountSettingsDone && (!stInit.SettingsFetched || stInit.SettingsTokenGen != curGen) && auth.AccessToken != ""
	if !needInit && !needSettings {
		return
	}
	dispatchSettings := needSettings && o.tryClaimSettingsFetch(accountID, curGen, now.UnixMilli())
	if !needInit && !dispatchSettings {
		return
	}
	if accountSettingsDone || dispatchSettings {
		stInit.SettingsFetched, stInit.SettingsTokenGen = true, curGen
	}
	emitMode := initMode
	if needInitial {
		stInit.Initialized, stInit.InitializedAtSec = true, resolveThreadInitCreatedAtSec(threadID, now)
		stInit.LastInitMode = normMode
		if normMode == "resumed" {
			stInit.ResumedInitialized = true
		}
	} else if needResumed {
		stInit.ResumedInitialized = true
		stInit.LastInitMode = "resumed"
		emitMode = "resumed"
		if stInit.InitializedAtSec == 0 {
			stInit.InitializedAtSec = resolveThreadInitCreatedAtSec(threadID, now)
		}
	}
	encodedInit, err := json.Marshal(stInit)
	if err != nil {
		if dispatchSettings {
			o.finishSettingsFetchClaim(accountID, curGen, 0)
		}
		return
	}
	_ = o.store.WriteNow(ctx, pluginsdk.KVItem{Key: kInit, Value: encodedInit, TTL: TTLThreadInit})
	o.store.PublishState(ctx, simstate.BroadcastEventThreadStateSync, accountID, kInit, encodedInit, TTLThreadInit, 0)
	if stInit.ResumedInitialized {
		_ = o.store.WriteNow(ctx, pluginsdk.KVItem{Key: kResumed, Value: []byte("1"), TTL: TTLThreadInit})
	}

	if needInit {
		delKey := kInit
		if needResumed {
			delKey = kResumed
		}
		o.emitThreadInitializedTelemetry(accountID, delKey, threadID, sessionID, model, threadSource, parentThreadID, subagent, emitMode, forkedFromThreadID, isSubagent, subagentDepth, stInit.InitializedAtSec, auth, now)
	}
	if dispatchSettings {
		o.enqueueThreadSettingsFetch(accountID, curGen, auth)
	}
}

func resolveThreadInitCreatedAtSec(threadID string, now time.Time) uint64 {
	if tsMs, ok := codexprim.ExtractUUIDv7UnixMs(threadID); ok && tsMs > 0 && tsMs <= now.UnixMilli() {
		return uint64(tsMs / 1000)
	}
	return uint64(max(now.Unix(), 0))
}

func (o *OwnerSupervisor) emitThreadInitializedTelemetry(
	accountID int64,
	kInit, threadID, sessionID, model, threadSource, parentThreadID, subagent, initMode, forkedFromThreadID string,
	isSubagent bool,
	subagentDepth int,
	initializedAtSec uint64,
	auth accountAuthSnapshot,
	now time.Time,
) {
	sessSrc := persona.ResolveOTLPSessionSourceWithDepth(auth.Persona, threadSource, subagent, parentThreadID, isSubagent, subagentDepth)
	o.shards.Record(accountID, now, func(sh *OtelMinuteShard) {
		sh.RecordThreadStarted(auth.Persona, model, sessSrc, now.UnixNano())
	})
	if auth.AccessToken == "" {
		return
	}
	payload, err := BuildThreadInitializedPayloadWithMode(auth.Persona, threadID, sessionID, model, threadSource, parentThreadID, subagent, initMode, forkedFromThreadID, isSubagent, initializedAtSec)
	if err != nil {
		return
	}
	authCopy := auth
	o.sender.EnqueueHTTP(accountID, func() { authCopy.zero() }, func(sctx context.Context) {
		defer authCopy.zero()
		resp, _ := o.auth.PostAnalyticsEvents(sctx, accountID, authCopy, payload)
		if resp != nil && resp.GetStatus() == http.StatusUnauthorized {
			_ = o.store.DeleteNow(sctx, kInit)
			o.store.PublishState(sctx, simstate.BroadcastEventThreadStateSync, accountID, kInit, nil, TTLThreadInit, 0)
		}
	})
}

func (o *OwnerSupervisor) enqueueThreadSettingsFetch(accountID int64, curGen uint64, auth accountAuthSnapshot) {
	authCopy := auth
	onDrop := func() {
		authCopy.zero()
		o.finishSettingsFetchClaim(accountID, curGen, 0)
	}
	o.sender.EnqueueHTTP(accountID, onDrop, func(sctx context.Context) {
		defer authCopy.zero()
		o.runQueuedThreadSettingsFetch(sctx, accountID, curGen, authCopy)
	})
}

func (o *OwnerSupervisor) runQueuedThreadSettingsFetch(sctx context.Context, accountID int64, curGen uint64, auth accountAuthSnapshot) {
	enabled, checkOK := o.sender.CheckAccountEnabled(sctx, accountID)
	if !checkOK {
		o.finishSettingsFetchClaim(accountID, curGen, o.store.NowMs()+settingsThrottleIntervalMs)
		return
	}
	if !enabled {
		o.finishSettingsFetchClaim(accountID, curGen, 0)
		if o.sender.onAccountDisabled != nil {
			o.sender.onAccountDisabled(sctx, accountID)
		}
		return
	}
	var st ClientState
	if rawSt, okSt := o.store.PeekL1(simstate.KeyClientState(accountID)); okSt && len(rawSt) > 0 {
		_ = json.Unmarshal(rawSt, &st)
	}
	if st.SettingsFetched && st.SettingsFetchedGen >= curGen {
		o.finishSettingsFetchClaim(accountID, st.SettingsFetchedGen, o.store.NowMs()+settingsThrottleIntervalMs)
		return
	}
	_, _ = o.fetchUserSettingsBackground(sctx, accountID, auth, &st)
	effGen := max(curGen, st.SettingsFetchedGen)
	o.finishSettingsFetchClaim(accountID, effGen, o.store.NowMs()+settingsThrottleIntervalMs)
}

func (o *OwnerSupervisor) StopAll(ctx context.Context) {
	o.auth.ClearAllMemo()
	owners := o.ShutdownDetachAll()
	var wg sync.WaitGroup
	for _, w := range owners {
		wg.Add(1)
		go func(worker *accountWorker) {
			defer wg.Done()
			o.auth.DeleteClientAuth(ctx, worker.accountID)
			worker.mu.Lock()
			rel := o.detachOwnerReleaseLocked(worker)
			worker.mu.Unlock()
			if rel != nil {
				rel(ctx)
			}
		}(w)
	}
	wg.Wait()
}

func (o *OwnerSupervisor) ShutdownDetachAll() []*accountWorker {
	o.mu.Lock()
	owners := make([]*accountWorker, 0, len(o.owners))
	for _, w := range o.owners {
		owners = append(owners, w)
	}
	clear(o.owners)
	clear(o.settingsClaims)
	for acctID, slot := range o.warmups {
		if slot != nil && !slot.done {
			slot.done = true
			close(slot.ch)
		}
		delete(o.warmups, acctID)
	}
	clear(o.quotaPairs)
	o.mu.Unlock()
	for _, w := range owners {
		w.mu.Lock()
		if !w.stopped {
			w.stopped = true
			close(w.stopCh)
		}
		if w.stopKeep != nil {
			w.stopKeep()
			w.stopKeep = nil
		}
		w.auth.zero()
		w.pendingAuth.zero()
		w.mu.Unlock()
	}
	return owners
}
