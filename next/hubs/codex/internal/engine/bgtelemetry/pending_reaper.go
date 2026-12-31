package bgtelemetry

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/kvstore"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

const pendingTurnSweepStepMs = 30_000

func (o *OwnerSupervisor) pendingTurnTimeoutMs() int64 {
	if d := o.idleTimeout.Milliseconds(); d > 0 {
		return d
	}
	return MaxPendingTurnIdleMs
}

// maybeReapExpiredPendingTurns reaps orphaned PendingTurns idle >= pendingTurnTimeoutMs (15m)
// on active hotspot accounts that never enter whole-account global idle.
func (o *OwnerSupervisor) maybeReapExpiredPendingTurns(
	ctx context.Context, w *accountWorker, auth accountAuthSnapshot, p persona.Persona, nowMs int64,
) {
	if w == nil || ctx.Err() != nil || o.shuttingDown.Load() {
		return
	}
	lastSweep := w.pendingSweepMs.Load()
	if lastSweep > 0 && nowMs-lastSweep < pendingTurnSweepStepMs {
		return
	}
	w.pendingSweepMs.Store(nowMs)
	cutoffMs := nowMs - o.pendingTurnTimeoutMs()
	if cutoffMs <= 0 {
		return
	}
	o.reapStalePendingTurnsByCutoff(ctx, w.accountID, auth, p, cutoffMs, nowMs, false)
}

func (o *OwnerSupervisor) reapStalePendingTurnsByCutoff(
	ctx context.Context,
	accountID int64,
	auth accountAuthSnapshot,
	p persona.Persona,
	cutoffMs, nowMs int64,
	checkMetaUpdated bool,
) {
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
		o.reapOnePendingTurnKey(ctx, accountID, kMeta, emitAuth, cutoffMs, nowMs, checkMetaUpdated)
	}
}

func (o *OwnerSupervisor) hasActiveInFlightPendingTurn(accountID int64, kMeta string, pt *simstate.PendingTurnAggregate) bool {
	if o == nil || pt == nil || strings.TrimSpace(pt.TurnID) == "" {
		return false
	}
	turns := o.turns
	if turns == nil && o.auth != nil {
		turns = o.auth.turns
	}
	if turns == nil {
		return false
	}
	logicalThr := strings.TrimPrefix(kMeta, simstate.KeyThreadMetaAccountPrefix(accountID))
	return turns.HasOtherActiveAttempt(accountID, logicalThr, pt.ThreadID, pt.TurnID)
}

func (o *OwnerSupervisor) reapOnePendingTurnKey(
	ctx context.Context,
	accountID int64,
	kMeta string,
	emitAuth accountAuthSnapshot,
	cutoffMs, nowMs int64,
	checkMetaUpdated bool,
) {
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
		if !checkMetaUpdated && o.hasActiveInFlightPendingTurn(accountID, kMeta, cur.PendingTurn) {
			return false, nil
		}
		lastTurnMs := max(cur.PendingTurn.LastStepCompletedMs, cur.PendingTurn.StartedAtMs)
		if checkMetaUpdated {
			lastTurnMs = max(lastTurnMs, cur.UpdatedAtMs)
		}
		if lastTurnMs > cutoffMs {
			return false, nil
		}
		cp := cur.PendingTurn.Clone()
		drained, cur.PendingTurn = &cp, nil
		cur.LastTurnFirstClaimed = false
		cur.Revision++
		cur.UpdatedAtMs = nowMs
		return true, nil
	})
	if drained == nil {
		return
	}
	if drained.ThreadID != "" {
		o.stateMgr.ClearPoolSlotInFlightTurn(ctx, accountID, drained.ThreadID, drained.TurnID)
	}
	if !o.sender.IsTelemetryEnabled() {
		return
	}
	if cutoff := o.sender.TelemetryDisabledCutoffMs(); cutoff > 0 && drained.StartedAtMs <= cutoff {
		return
	}
	o.auth.EmitSupersededPendingTurn(accountID, drained.ThreadID, drained, emitAuth, nowMs)
}

// postAnalyticsDuringShutdown posts an analytics payload directly under bounded shutdown ctx
// when the regular AsyncSender background workers have stopped or are draining on shutdown.
func (s *AsyncSender) postAnalyticsDuringShutdown(
	ctx context.Context, accountID int64, auth accountAuthSnapshot, body []byte,
) {
	if s == nil || s.host == nil || !s.IsTelemetryEnabled() || auth.AccessToken == "" || len(body) == 0 {
		return
	}
	targetURL := s.ChatGPTURL("/backend-api/codex/analytics-events/events")
	if s.codexAPIPathStyle {
		targetURL = s.ChatGPTURL("/api/codex/analytics-events/events")
	}
	headers := map[string]string{
		"user-agent":                       auth.Persona.UserAgent,
		"authorization":                    "Bearer " + auth.AccessToken,
		"content-type":                     "application/json",
		"accept":                           "*/*",
		"originator":                       cmp.Or(auth.Persona.Originator, codexprim.DefaultOriginator),
		ObsHeaderName:                      (simstate.ObsContext{AccountID: accountID, ProxyFP: auth.ProxyFP, RequestKind: "analytics_events"}).Encode(),
		codexprim.InternalTLSProfileHeader: auth.Persona.TLSProfile(),
	}
	if auth.ChatGPTAccountID != "" {
		headers["chatgpt-account-id"] = auth.ChatGPTAccountID
	}
	if auth.FedRAMP {
		headers[FedRAMPHeaderName] = "true"
	}
	if simstate.IsChatGPTCookieTarget(targetURL, s.chatgptHost) {
		if c := s.stateMgr.LoadCookieJar(ctx, accountID, auth.ProxyFP).HeaderValueForURL(targetURL, s.store.Now()); c != "" {
			headers["cookie"] = c
		}
	}
	rctx, cancel := context.WithTimeout(ctx, 350*time.Millisecond)
	defer cancel()
	req := &pluginv1.SendAccountRequestRequest{
		AccountId: accountID, Method: http.MethodPost, Url: targetURL,
		Headers: headers, Body: body, Background: true,
	}
	resp, err := pluginsdk.SendAccountRequest(rctx, s.host, req)
	logBackgroundHTTPFailure(req, resp, err)
}

func (s *Service) collectKnownShutdownAccountIDs() []int64 {
	seen := make(map[int64]bool)
	var out []int64
	add := func(id int64) {
		if id > 0 && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	s.owners.mu.Lock()
	for id := range s.owners.owners {
		add(id)
	}
	s.owners.mu.Unlock()
	for _, id := range s.turns.ActiveAccountIDs() {
		add(id)
	}
	return out
}

func (s *Service) resolveShutdownAccountAuth(ctx context.Context, accountID int64) (accountAuthSnapshot, bool) {
	if auth, ok := s.owners.OwnerAuthSnapshot(accountID); ok && auth.AccessToken != "" {
		return auth, true
	}
	if auth, ok := s.auth.LoadFreshClientAuth(ctx, accountID); ok && auth.AccessToken != "" {
		return auth, true
	}
	if p, ok := s.owners.OwnerPersonaSnapshot(accountID); ok && p.UserAgent != "" {
		return accountAuthSnapshot{Persona: p}, true
	}
	return accountAuthSnapshot{}, false
}

// drainPendingTurnsOnStop drains active post-cutoff PendingTurns owned by this instance during graceful
// process shutdown, recording BOTH OTLP e2e_duration_ms and terminal "interrupted" codex_turn_events.
func (s *Service) drainPendingTurnsOnStop(ctx context.Context) {
	if s == nil || !s.IsTelemetryEnabled() {
		return
	}
	now := s.store.Now()
	nowMs := now.UnixMilli()
	cutoff := s.TelemetryDisabledCutoffMs()
	for _, acctID := range s.collectKnownShutdownAccountIDs() {
		if ctx.Err() != nil {
			return
		}
		auth, ok := s.resolveShutdownAccountAuth(ctx, acctID)
		if !ok {
			continue
		}
		s.drainAccountPendingTurnsOnStop(ctx, acctID, auth, cutoff, now, nowMs)
		auth.zero()
	}
}

func (s *Service) drainAccountPendingTurnsOnStop(
	ctx context.Context, acctID int64, auth accountAuthSnapshot, cutoff int64, now time.Time, nowMs int64,
) {
	keys := s.stateMgr.DiscoverAccountThreadMetaKeys(ctx, acctID)
	for _, kMeta := range keys {
		if ctx.Err() != nil {
			return
		}
		drained := s.detachPendingTurnOnStop(ctx, acctID, kMeta, cutoff, nowMs)
		if drained == nil {
			continue
		}
		if _, claimed := s.turns.ClaimTerminalTurnEmission(acctID, drained.ThreadID, drained.TurnID, false, nowMs); !claimed {
			continue
		}
		payload, sessSrc, e2eMs, err := buildSupersededTurnAnalytics(acctID, drained.ThreadID, drained, auth.Persona, nowMs)
		sanitizedTools := sanitizeToolsObservation(&drained.Tools, nil, drained.PendingTools)
		totTools := 0
		if sanitizedTools != nil {
			totTools = sanitizedTools.Total
		}
		s.shards.Record(acctID, now, func(sh *OtelMinuteShard) {
			sh.RecordInterruptedTurnCompletion(auth.Persona, cmp.Or(drained.Model, "gpt-5"), sessSrc, e2eMs, totTools, now.UnixNano())
		})
		if err == nil && auth.AccessToken != "" {
			s.sender.postAnalyticsDuringShutdown(ctx, acctID, auth, payload)
		}
	}
}

func (s *Service) detachPendingTurnOnStop(ctx context.Context, acctID int64, kMeta string, cutoff, nowMs int64) *simstate.PendingTurnAggregate {
	casCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	var drained *simstate.PendingTurnAggregate
	_, _, _ = kvstore.CASUpdateJSON(casCtx, s.store, kMeta, simstate.TTLThreadMeta, kvstore.CASOptions[simstate.ThreadMeta]{
		BroadcastEvent:  simstate.BroadcastEventThreadStateSync,
		BroadcastAcctID: acctID,
		BroadcastRev:    func(t *simstate.ThreadMeta) uint64 { return t.Revision },
	}, func(cur *simstate.ThreadMeta, exists bool) (bool, error) {
		drained = nil
		if !exists || cur.PendingTurn == nil || (cutoff > 0 && cur.PendingTurn.StartedAtMs <= cutoff) {
			return false, nil
		}
		cp := cur.PendingTurn.Clone()
		drained, cur.PendingTurn = &cp, nil
		cur.LastTurnFirstClaimed = false
		cur.Revision++
		cur.UpdatedAtMs = nowMs
		return true, nil
	})
	if drained == nil && (s.store.Host() == nil || s.store.Host().KV() == nil) {
		drained = s.detachL1PendingTurnOnStop(kMeta, cutoff)
	}
	return drained
}

func (s *Service) detachL1PendingTurnOnStop(kMeta string, cutoff int64) *simstate.PendingTurnAggregate {
	raw, ok := s.store.PeekL1(kMeta)
	if !ok || len(raw) == 0 {
		return nil
	}
	var cur simstate.ThreadMeta
	if json.Unmarshal(raw, &cur) != nil || cur.PendingTurn == nil || (cutoff > 0 && cur.PendingTurn.StartedAtMs <= cutoff) {
		return nil
	}
	cp := cur.PendingTurn.Clone()
	cur.PendingTurn = nil
	if b, err := json.Marshal(cur); err == nil {
		s.store.PutL1(kMeta, b, simstate.TTLThreadMeta)
	}
	return &cp
}
