package bgtelemetry

import (
	"cmp"
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/simstate"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// SyncActiveTurn updates post-rewrite model, service_tier, effort, summary, and request_kind,
// strictly isolating AuxHelper requests from main conversation L1 thr:meta and fallback TurnRecords ([P1-3]).
func (s *Service) SyncActiveTurn(
	accountID int64,
	logicalThreadID, finalThreadID, finalTurnID, model, serviceTier, effort, summary, reqKind string,
	auxHelper bool,
) {
	cleanFinalThr := strings.TrimSpace(finalThreadID)
	cleanFinalTurn := strings.TrimSpace(finalTurnID)
	isAux := auxHelper || simstate.IsAuxHelper(reqKind, "", false, false)
	metaThreadID := cmp.Or(strings.TrimSpace(logicalThreadID), cleanFinalThr)
	if isAux && cleanFinalThr != "" {
		metaThreadID = cleanFinalThr
	}
	if accountID <= 0 || metaThreadID == "" || isTestRequestKind(reqKind) {
		return
	}
	s.turns.SyncFields(accountID, metaThreadID, cleanFinalThr, cleanFinalTurn, model, serviceTier, effort, summary, reqKind, isAux)
	if isAux {
		return
	}
	kMeta := simstate.KeyThreadMeta(accountID, metaThreadID)
	raw, ok := s.store.PeekL1(kMeta)
	if !ok || len(raw) == 0 {
		return
	}
	var meta simstate.ThreadMeta
	if json.Unmarshal(raw, &meta) != nil {
		return
	}
	changed := false
	if m := strings.TrimSpace(model); m != "" {
		if meta.LastModel != m {
			meta.LastModel, changed = m, true
		}
		if meta.MultiAgentVersion == "" {
			meta.MultiAgentVersion, changed = simstate.MultiAgentVersionForModel(m), true
		}
	}
	if st := strings.TrimSpace(serviceTier); st != "" && meta.LastServiceTier != st {
		meta.LastServiceTier, changed = st, true
	}
	if ef := strings.TrimSpace(effort); meta.LastEffort != ef {
		meta.LastEffort, changed = ef, true
	}
	if sm := strings.TrimSpace(summary); meta.LastSummary != sm {
		meta.LastSummary, changed = sm, true
	}
	if rk := strings.TrimSpace(reqKind); rk != "" && meta.LastRequestKind != rk {
		meta.LastRequestKind, changed = rk, true
	}
	if changed {
		if b, err := json.Marshal(meta); err == nil {
			s.store.PutL1(kMeta, b, simstate.TTLThreadMeta)
		}
	}
}

// CookieHeaderForAccount returns the URL-scoped ChatGPT Cookie header and ObsHeaderName value.
func (s *Service) CookieHeaderForAccount(ctx context.Context, accountID int64, proxyURL, targetURL string) (cookieHdr, obsHdr string) {
	if accountID <= 0 {
		return "", ""
	}
	proxyFP := codexprim.ProxyFingerprint(proxyURL)
	obsHdr = (simstate.ObsContext{AccountID: accountID, ProxyFP: proxyFP}).Encode()
	cookieHdr, _ = s.stateMgr.CookieHeaderForAccount(ctx, accountID, proxyURL, targetURL)
	return cookieHdr, obsHdr
}

func (s *Service) ReserveWSConnectionBudgetForThread(ctx context.Context, accountID int64, logicalThreadID string, configuredMax int) (int, string) {
	return s.stateMgr.ReserveWSConnectionBudgetForThread(ctx, accountID, logicalThreadID, configuredMax)
}

func (s *Service) RemainingWSConnections(ctx context.Context, accountID int64, configuredMax int) int {
	return s.stateMgr.RemainingWSConnections(ctx, accountID, configuredMax)
}

func (s *Service) IsResponseOnLocalOpenWS(accountID int64, prevResponseID string) bool {
	return s.stateMgr.IsResponseOnLocalOpenWS(accountID, prevResponseID)
}

// OnStdoutLine ingests one stdout NDJSON observation line onto the account's dedicated shard.
func (s *Service) OnStdoutLine(line []byte) {
	s.ingest.OnStdoutLine(line)
}

// BroadcastHandler returns a pluginsdk.BroadcastFunc for BroadcastMux.OnTopic(simstate.BroadcastTopic, ...).
func (s *Service) BroadcastHandler() pluginsdk.BroadcastFunc {
	return func(ctx context.Context, b pluginsdk.Broadcast) error {
		return s.HandleBroadcast(ctx, b.Topic, b.Payload)
	}
}

// HandleBroadcast updates local L1 state in memory and schedules asynchronous peer actions ([P1] F-07 & [P2] F-13).
func (s *Service) HandleBroadcast(_ context.Context, topic string, payload []byte) error {
	msg, _, err := s.store.HandleBroadcast(topic, payload)
	if err != nil || msg.Event == "" || s.shuttingDown.Load() {
		return err
	}
	switch msg.Event {
	case BroadcastEventModelsETag:
		s.handleModelsETagBroadcast(msg.Key, msg.Value)
	case simstate.BroadcastEventClientStateSync:
		s.handleClientStateBroadcast(msg.Key, msg.Value)
	case BroadcastEventOwnerAuthAbort:
		if acctID, ok := simstate.ParseAccountKeyWithPrefix(msg.Key, "cli:abort:"); ok {
			s.sender.InvalidateAccountEnabledCache(acctID)
			s.shards.DeleteHarvestLock(acctID)
			s.owners.AbortFromBroadcast(acctID, msg.Value)
		}
	}
	return nil
}

func (s *Service) handleModelsETagBroadcast(key string, rawVal []byte) {
	acctID, ok := simstate.ParseAccountKeyWithPrefix(key, "cli:state:")
	if !ok || !s.owners.IsHoldingOwner(acctID) {
		return
	}
	var st ClientState
	if len(rawVal) > 0 && json.Unmarshal(rawVal, &st) == nil {
		if (st.ModelsETag != "" && st.ModelsETag == st.LastFetchedModelsETag) ||
			(st.LastFetchedModelsETag != "" && st.LastModelsAttemptMs > 0 && s.store.NowMs()-st.LastModelsAttemptMs < ModelsETagRetryBackoffMs) {
			return
		}
	}
	s.sender.EnqueueControl(func(cctx context.Context) {
		auth, okAuth := s.owners.RefreshHeldOwnerAuthByID(cctx, acctID)
		if !okAuth || auth.AccessToken == "" {
			return
		}
		s.sender.EnqueueHTTP(acctID, func() { auth.zero() }, func(sctx context.Context) {
			defer auth.zero()
			s.owners.FetchModelsBackgroundWithPurpose(sctx, acctID, auth, "maintenance")
		})
	})
}

func (s *Service) handleClientStateBroadcast(key string, rawVal []byte) {
	if acctID, ok := simstate.ParseAccountKeyWithPrefix(key, "cli:auth:"); ok {
		s.auth.ClearMemo(acctID)
		if s.owners.IsHoldingOwner(acctID) {
			s.sender.EnqueueControl(func(cctx context.Context) {
				_, _ = s.owners.RefreshHeldOwnerAuthByID(cctx, acctID)
			})
		}
		return
	}
	acctID, ok := simstate.ParseAccountKeyWithPrefix(key, "cli:state:")
	if !ok {
		return
	}
	var st ClientState
	if len(rawVal) > 0 && json.Unmarshal(rawVal, &st) == nil && st.PendingFlushPersona != nil {
		s.sender.EnqueueControl(func(cctx context.Context) {
			_ = s.shards.FlushLocalShardsAndDirty(cctx)
		})
	}
	if s.owners.IsHoldingOwner(acctID) {
		s.sender.EnqueueControl(func(cctx context.Context) {
			auth, _ := s.owners.RefreshHeldOwnerAuthByID(cctx, acctID)
			if auth.AccessToken == "" {
				s.owners.YieldTokenlessOwner(acctID)
			}
		})
	} else {
		s.owners.YieldTokenlessOwner(acctID)
	}
}

// NotifyAccountChanged purges stale runtime state, clears PlanType and cli:auth via CASDeleteIf,
// resets cold-boot flags, and broadcasts owner abort cluster-wide ([P1] F-07 & [P2] F-13).
func (s *Service) NotifyAccountChanged(ctx context.Context, accountID int64, credentialOrProxyChanged bool) {
	if accountID <= 0 {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s.sender.InvalidateAccountEnabledCache(accountID)
	s.auth.ClearMemo(accountID)
	if !credentialOrProxyChanged {
		s.store.PublishState(ctx, simstate.BroadcastEventClientStateSync, accountID, KeyClientAuth(accountID), nil, TTLClientAuth, 0)
		s.owners.Nudge(accountID)
		return
	}

	var oldPersona persona.Persona
	if p, ok := s.owners.OwnerPersonaSnapshot(accountID); ok && p.UserAgent != "" {
		oldPersona = p
	} else if snap, ok := s.auth.LoadFreshClientAuth(ctx, accountID); ok {
		oldPersona = snap.Persona
	}
	s.stateMgr.PurgeAccountRuntimeState(ctx, accountID)
	s.ingest.ResetAccountFallback(accountID)
	_, _ = s.auth.MutateClientState(ctx, accountID, simstate.BroadcastEventClientStateSync, func(cur *ClientState, exists bool) bool {
		if !exists {
			return false
		}
		if cur.PendingFlushPersona == nil && oldPersona.UserAgent != "" && (cur.BootedAtMs > 0 || cur.ProcessStartRecorded) {
			cp := oldPersona
			cur.PendingFlushPersona = &cp
		}
		cur.PlanType, cur.AccountRoutingOverride, cur.PersonaHash, cur.BootedAtMs = "", "", "", 0
		cur.resetProcessResidency()
		return true
	})
	s.auth.DeleteClientAuth(ctx, accountID)
	s.shards.DeleteHarvestLock(accountID)
	s.owners.AbortMatchingToken(ctx, accountID, "", true)
	payload, _ := json.Marshal(OwnerAbortPayload{ForceStop: true})
	s.store.PublishState(ctx, BroadcastEventOwnerAuthAbort, accountID, KeyOwnerAbort(accountID), payload, 5*time.Second, 0)
}

func (s *Service) SyncRefreshedAccountAuthWithPlan(
	ctx context.Context, accountID int64,
	oldAccessToken, newAccessToken, chatGPTAccountID, installationID, proxyURL, userAgent, originator string,
	fedRAMP bool, planType string,
) {
	s.auth.SyncRefreshedAccountAuthWithPlan(ctx, accountID, oldAccessToken, newAccessToken, chatGPTAccountID, installationID, proxyURL, userAgent, originator, fedRAMP, planType)
}

func (s *Service) OnPluginIdentityConfigured(userAgent, originator string) {
	s.auth.OnPluginIdentityConfigured(userAgent, originator)
}

func (s *Service) StopAllOwners(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	s.owners.StopAll(ctx)
}

func (s *Service) StopBackground() {
	s.wgMu.Lock()
	s.shuttingDown.Store(true)
	s.wgMu.Unlock()
	s.stopOnce.Do(func() { close(s.stopCh) })
	s.bgCancel()
	s.sender.DrainAndZero()
	if s.ownsStateMgr {
		s.stateMgr.StopBackground()
	}
}

func (s *Service) WaitAsync(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.shuttingDown.Load() {
		return nil
	}
	if err := s.ingest.DrainBarrier(ctx); err != nil {
		return err
	}
	if err := s.owners.WaitPendingWakes(ctx); err != nil {
		return err
	}
	return s.sender.WaitIdle(ctx)
}

func (s *Service) Flush(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := s.WaitAsync(ctx); err != nil {
		return err
	}
	return s.shards.FlushLocalShardsAndDirty(ctx)
}

func (s *Service) TriggerOwnerTick(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.shuttingDown.Load() {
		return
	}
	_ = s.Flush(ctx)
	s.owners.TriggerAllTicks(ctx)
	_ = s.WaitAsync(ctx)
}

func (s *Service) Shutdown(ctx context.Context) error {
	s.shutdownMu.Lock()
	defer s.shutdownMu.Unlock()
	if s.shutdownDone {
		return s.shutdownErr
	}
	s.shutdownDone = true

	if ctx == nil {
		ctx = context.Background()
	}
	budget := ShutdownHardLimit
	if dl, ok := ctx.Deadline(); ok {
		budget = min(budget, max(time.Until(dl)-250*time.Millisecond, 350*time.Millisecond))
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), budget)
	defer cancel()

	s.StopBackground()
	s.auth.ClearAllMemo()
	owners := s.owners.ShutdownDetachAll()

	bgDone := make(chan struct{})
	go func() {
		s.sender.WaitSendersDone()
		s.wg.Wait()
		close(bgDone)
	}()
	waitTimer := time.NewTimer(min(600*time.Millisecond, budget/2))
	select {
	case <-bgDone:
	case <-waitTimer.C:
	case <-sctx.Done():
	}
	waitTimer.Stop()

	s.sender.DrainAndZero()
	s.ingest.DrainOnShutdown(sctx)
	s.turns.ClearAndZeroAll()
	flushErr := s.shards.FlushLocalShardsAndDirty(sctx)

	var cleanupWG sync.WaitGroup
	if s.ownsStateMgr {
		cleanupWG.Add(1)
		go func() {
			defer cleanupWG.Done()
			_ = s.stateMgr.Shutdown(sctx)
		}()
	}
	for _, w := range owners {
		w.mu.Lock()
		rel := s.owners.detachOwnerReleaseLocked(w)
		w.mu.Unlock()
		if rel != nil {
			cleanupWG.Add(1)
			go func(fn func(context.Context)) {
				defer cleanupWG.Done()
				fn(sctx)
			}(rel)
		}
	}
	cleanupWG.Wait()
	s.shutdownErr = flushErr
	return flushErr
}
