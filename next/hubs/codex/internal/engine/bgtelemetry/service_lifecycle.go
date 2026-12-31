package bgtelemetry

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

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

func (s *Service) ReleasePendingWSBudget(ctx context.Context, accountID int64, pendingKey string) {
	if s != nil && s.stateMgr != nil {
		s.stateMgr.ReleasePendingWSBudget(ctx, accountID, pendingKey)
	}
}

func (s *Service) RemainingWSConnections(ctx context.Context, accountID int64, configuredMax int) int {
	return s.stateMgr.RemainingWSConnections(ctx, accountID, configuredMax)
}

func (s *Service) IsResponseOnLocalOpenWS(accountID int64, prevResponseID string) bool {
	return s.stateMgr.IsResponseOnLocalOpenWS(accountID, prevResponseID)
}

func (s *Service) PrecheckRequestFull(
	ctx context.Context,
	accountID int64,
	clientOwnerKey, rawParentUUID, rawForkedUUID, previousResponseID string,
) (bool, *simstate.ResponseLineage) {
	return s.stateMgr.PrecheckRequestFull(ctx, accountID, clientOwnerKey, rawParentUUID, rawForkedUUID, previousResponseID)
}

func (s *Service) PrecheckRequestFullScoped(
	ctx context.Context,
	accountID int64,
	callerScope, clientOwnerKey, rawParentUUID, rawForkedUUID, previousResponseID string,
) (bool, *simstate.ResponseLineage) {
	return s.stateMgr.PrecheckRequestFullScoped(ctx, accountID, callerScope, clientOwnerKey, rawParentUUID, rawForkedUUID, previousResponseID)
}

// IsTelemetryEnabled reports whether outbound telemetry emission and PendingTurn holding are enabled.
func (s *Service) IsTelemetryEnabled() bool {
	return s != nil && s.enabled.Load()
}

// TelemetryDisabledCutoffNano returns the Unix-ns timestamp of the latest SetTelemetryEnabled(false) toggle.
func (s *Service) TelemetryDisabledCutoffNano() int64 {
	if s == nil {
		return 0
	}
	return max(s.disabledCutoffNano.Load(), 0)
}

// TelemetryDisabledCutoffMs returns the Unix-ms timestamp of the latest SetTelemetryEnabled(false) toggle.
func (s *Service) TelemetryDisabledCutoffMs() int64 {
	if ns := s.TelemetryDisabledCutoffNano(); ns > 0 {
		return ns / 1_000_000
	}
	return 0
}

func (s *Service) advanceDisabledCutoffNano(v int64) (int64, bool) {
	if s == nil {
		return 0, false
	}
	for {
		cur := s.disabledCutoffNano.Load()
		if v <= cur {
			return cur, false
		}
		if s.disabledCutoffNano.CompareAndSwap(cur, v) {
			return v, true
		}
	}
}

func (s *Service) bumpDisabledCutoffNano(v int64) int64 {
	res, _ := s.advanceDisabledCutoffNano(v)
	return res
}

func (s *Service) loadPersistedDisabledCutoff(ctx context.Context) {
	if s == nil || s.store == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	raw, ok := s.store.GetFresh(ctx, KeyTelemetryDisabledCutoff, TTLTelemetryDisabledCutoff)
	if !ok || len(raw) == 0 {
		raw, ok = s.store.PeekL1(KeyTelemetryDisabledCutoff)
	}
	if !ok || len(raw) == 0 {
		return
	}
	if parsed, err := strconv.ParseInt(strings.Trim(strings.TrimSpace(string(raw)), `"`), 10, 64); err == nil && parsed > 0 {
		s.bumpDisabledCutoffNano(parsed)
	}
}

// SetTelemetryEnabled toggles service-wide telemetry collection and emission.
// Disabling telemetry records and persists the monotonic nanosecond cutoff timestamp, drains queued
// background HTTP tasks, discards buffered local OTLP shards, and disables pending turn auth snapshots.
func (s *Service) SetTelemetryEnabled(on bool) {
	if s == nil {
		return
	}
	s.enabled.Store(on)
	if !on {
		cutoffNano := s.bumpDisabledCutoffNano(max(s.store.Now().UnixNano(), 1))
		raw := []byte(strconv.FormatInt(cutoffNano, 10))
		_ = s.store.WriteNow(context.Background(), pluginsdk.KVItem{
			Key:   KeyTelemetryDisabledCutoff,
			Value: raw,
			TTL:   TTLTelemetryDisabledCutoff,
		})
		s.store.PublishState(context.Background(), BroadcastEventTelemetryCutoff, 0, KeyTelemetryDisabledCutoff, raw, TTLTelemetryDisabledCutoff, uint64(cutoffNano))
		s.shards.ClearAll()
		s.turns.DisableTelemetry()
		s.sender.DrainAllAndZero()
	}
}

// OnStdoutLine ingests one stdout NDJSON observation line onto the account's dedicated shard.
func (s *Service) OnStdoutLine(line []byte) {
	s.ingest.OnStdoutLine(line)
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
	s.turns.PurgeAccount(accountID)
	s.sender.DrainAccountAndZero(accountID)
	kStatsig := KeyStatsigState(accountID)
	_ = s.store.DeleteNow(ctx, kStatsig)
	s.store.PublishState(ctx, simstate.BroadcastEventClientStateSync, accountID, kStatsig, nil, 0, 0)
	s.ingest.ResetAccountFallback(accountID)
	s.owners.resetWarmupLatch(accountID)
	_, _ = s.auth.MutateClientState(ctx, accountID, simstate.BroadcastEventClientStateSync, func(cur *ClientState, exists bool) bool {
		if exists && cur.PendingFlushPersona == nil && oldPersona.UserAgent != "" && (cur.BootedAtMs > 0 || cur.ProcessStartRecorded) {
			cp := oldPersona.WithSanitizedProxyFP()
			cur.PendingFlushPersona = &cp
		}
		cur.RebindGeneration++
		cur.TokenGeneration++
		cur.LastTokenHash, cur.LastTokenIssuedAtSec, cur.LastTokenExpiresAtSec = "", 0, 0
		cur.RetiredTokenHashes = nil
		cur.ModelsETag, cur.LastFetchedModelsETag, cur.LastModelsAttemptMs = "", "", 0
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
	s.ingest.DrainOnShutdown(sctx)
	s.drainPendingTurnsOnStop(sctx)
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

// AccountLiveStatus reports whether background telemetry is active and how many session slots are live.
func (s *Service) AccountLiveStatus(ctx context.Context, accountID int64) (telemetryActive bool, activeSessions int) {
	if s == nil || accountID <= 0 || s.shuttingDown.Load() {
		return false, 0
	}
	telemetryActive = s.owners.IsHoldingOwner(accountID) || s.owners.HasLocalOwner(accountID)
	activeSessions = s.stateMgr.ActiveSessionCount(ctx, accountID, s.store.NowMs())
	return telemetryActive, activeSessions
}
