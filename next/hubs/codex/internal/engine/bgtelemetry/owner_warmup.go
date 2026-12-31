package bgtelemetry

import (
	"cmp"
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
)

// ColdBootWarmupMaxWait bounds the synchronous cold-boot cookie warmup wait on the first
// request of an unbooted account without a cached __cf_bm cookie (fail-open on timeout).
const ColdBootWarmupMaxWait = 800 * time.Millisecond

type accountWarmupSlot struct {
	ch   chan struct{}
	done bool
}

func (o *OwnerSupervisor) prepareWarmupLatch(accountID int64) <-chan struct{} {
	if o == nil || accountID <= 0 || o.shuttingDown.Load() {
		return nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.warmups == nil {
		o.warmups = make(map[int64]*accountWarmupSlot)
	}
	slot := o.warmups[accountID]
	if slot == nil {
		slot = &accountWarmupSlot{ch: make(chan struct{})}
		o.warmups[accountID] = slot
	}
	if slot.done {
		return nil
	}
	return slot.ch
}

func (o *OwnerSupervisor) signalWarmupDone(accountID int64) {
	if o == nil || accountID <= 0 {
		return
	}
	o.mu.Lock()
	if o.warmups == nil {
		o.warmups = make(map[int64]*accountWarmupSlot)
	}
	slot := o.warmups[accountID]
	if slot == nil {
		ch := make(chan struct{})
		close(ch)
		o.warmups[accountID] = &accountWarmupSlot{ch: ch, done: true}
		o.mu.Unlock()
		return
	}
	if !slot.done {
		slot.done = true
		close(slot.ch)
	}
	o.mu.Unlock()
}

func (o *OwnerSupervisor) resetWarmupLatch(accountID int64) {
	if o == nil || accountID <= 0 {
		return
	}
	o.mu.Lock()
	if slot := o.warmups[accountID]; slot != nil {
		if !slot.done {
			close(slot.ch)
		}
		delete(o.warmups, accountID)
	}
	o.mu.Unlock()
}

func hasCFBMCookie(cookieHeader string) bool {
	if cookieHeader == "" {
		return false
	}
	for part := range strings.SplitSeq(cookieHeader, ";") {
		k, _, ok := strings.Cut(strings.TrimSpace(part), "=")
		if ok && k == "__cf_bm" {
			return true
		}
	}
	return false
}

func (s *Service) defaultResponsesCookieURL() string {
	if s.sender.codexAPIPathStyle {
		return s.sender.ChatGPTURL("/v1/responses")
	}
	return s.sender.ChatGPTURL("/backend-api/codex/responses")
}

// awaitColdBootCookieWarmup waits up to ColdBootWarmupMaxWait (800ms, fail-open) for the initial
// cold-boot wham/accounts/check call when an account has no cached __cf_bm cookie yet, refreshing
// out.CookieHeader immediately once accounts/check populates Set-Cookie.
func (s *Service) awaitColdBootCookieWarmup(ctx context.Context, in PrepareInput, out *PrepareOutput, latch <-chan struct{}) {
	if latch == nil || out == nil || s.store.Host() == nil || s.shuttingDown.Load() {
		return
	}
	select {
	case <-latch:
	default:
		timer := time.NewTimer(ColdBootWarmupMaxWait)
		select {
		case <-latch:
		case <-timer.C:
		case <-ctx.Done():
		case <-s.stopCh:
		}
		timer.Stop()
	}
	targetURL := cmp.Or(strings.TrimSpace(in.TargetURL), s.defaultResponsesCookieURL())
	if !simstate.IsChatGPTCookieTarget(targetURL, s.sender.chatgptHost) {
		return
	}
	proxyFP := codexprim.ProxyFingerprint(in.ProxyURL)
	out.CookieHeader = s.stateMgr.LoadCookieJar(ctx, in.AccountID, proxyFP).MergedHeaderValueForURL(
		targetURL, in.ExistingCookie, s.store.Now(),
	)
}

func (s *Service) maybePrepareColdBootWarmupLatch(in PrepareInput, out *PrepareOutput) <-chan struct{} {
	if out == nil || s.store.Host() == nil || !s.IsTelemetryEnabled() || !in.TelemetryEnabled || in.Ephemeral {
		return nil
	}
	if in.AccountID <= 0 || strings.TrimSpace(in.AccessToken) == "" || hasCFBMCookie(out.CookieHeader) {
		return nil
	}
	targetURL := cmp.Or(strings.TrimSpace(in.TargetURL), s.defaultResponsesCookieURL())
	if !simstate.IsChatGPTCookieTarget(targetURL, s.sender.chatgptHost) {
		return nil
	}
	var st ClientState
	raw := out.PrefetchedClientState
	if len(raw) == 0 {
		raw, _ = s.store.PeekL1(simstate.KeyClientState(in.AccountID))
	}
	if len(raw) > 0 && json.Unmarshal(raw, &st) == nil {
		if st.BootCompleted || st.AccountsCheckDueMs > 0 {
			return nil
		}
	}
	return s.owners.prepareWarmupLatch(in.AccountID)
}

func (a *AuthSync) EmitSupersededPendingTurn(accountID int64, threadID string, agg *simstate.PendingTurnAggregate, auth accountAuthSnapshot, nowMs int64) {
	if agg == nil || a.shuttingDown.Load() || !a.sender.IsTelemetryEnabled() {
		return
	}
	if cutoff := a.sender.TelemetryDisabledCutoffMs(); cutoff > 0 && agg.StartedAtMs <= cutoff {
		return
	}
	effThr := cmp.Or(agg.ThreadID, threadID)
	if _, claimed := a.turns.ClaimTerminalTurnEmission(accountID, effThr, agg.TurnID, false, nowMs); !claimed {
		return
	}
	payload, sessionSrc, e2eMs, err := buildSupersededTurnAnalytics(accountID, threadID, agg, auth.Persona, nowMs)
	sanitizedTools := sanitizeToolsObservation(&agg.Tools, nil, agg.PendingTools)
	totTools := 0
	if sanitizedTools != nil {
		totTools = sanitizedTools.Total
	}
	now := a.store.Now()
	a.shards.Record(accountID, now, func(sh *OtelMinuteShard) {
		sh.RecordInterruptedTurnCompletion(auth.Persona, cmp.Or(agg.Model, "gpt-5"), sessionSrc, e2eMs, totTools, now.UnixNano())
		if simstate.IsMultiAgentSpawnSource(agg.Subagent, agg.ThreadSource, agg.IsSubagent) {
			tKind := "follow_up"
			if agg.IsFirstTurn {
				tKind = "initial"
			}
			sh.RecordMultiAgentTurnLifecycle(auth.Persona, tKind, "interrupted", "", "interrupted", now.UnixNano())
		}
	})
	if err != nil || auth.AccessToken == "" {
		return
	}
	authCopy := auth
	a.sender.EnqueueHTTP(accountID, func() { authCopy.zero() }, func(sctx context.Context) {
		defer authCopy.zero()
		_, _ = a.PostAnalyticsEvents(sctx, accountID, authCopy, payload)
	})
}
