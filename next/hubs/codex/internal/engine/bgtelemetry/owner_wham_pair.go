package bgtelemetry

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

const (
	resetCreditsPairWindowMs   = 30_000
	resetCreditsPairThrottleMs = 60_000
)

type quotaPairState struct {
	lastResetCreditsMs int64
	inFlight           bool
}

// WorkspaceMessagesURL returns `/api/codex/workspace-messages` on CodexApi hosts
// and `/backend-api/wham/workspace-messages` on ChatGptApi hosts (`backend-client/src/client.rs:870-873`).
func (s *AsyncSender) WorkspaceMessagesURL() string {
	if s.codexAPIPathStyle {
		return s.ChatGPTURL("/api/codex/workspace-messages")
	}
	return s.ChatGPTURL("/backend-api/wham/workspace-messages")
}

// ResetCreditsListURL returns `/api/codex/rate-limit-reset-credits` on CodexApi hosts
// and `/backend-api/wham/rate-limit-reset-credits` on ChatGptApi hosts (`rate_limit_resets.rs:137-143`).
func (s *AsyncSender) ResetCreditsListURL() string {
	if s.codexAPIPathStyle {
		return s.ChatGPTURL("/api/codex/rate-limit-reset-credits")
	}
	return s.ChatGPTURL("/backend-api/wham/rate-limit-reset-credits")
}

// UsageQuotaURL returns `/api/codex/usage` on CodexApi hosts and `/backend-api/wham/usage` on ChatGptApi hosts.
func (s *AsyncSender) UsageQuotaURL() string {
	if s.codexAPIPathStyle {
		return s.ChatGPTURL("/api/codex/usage")
	}
	return s.ChatGPTURL("/backend-api/wham/usage")
}

// prefetchWorkspaceMessagesBackground mirrors codex-rs/tui/src/app/background_requests.rs:1232-1243
// on non-FedRAMP codex-tui startup: lightweight read-only GET with BackendClient headers, silent on failure.
func (o *OwnerSupervisor) prefetchWorkspaceMessagesBackground(ctx context.Context, accountID int64, auth accountAuthSnapshot) {
	if auth.FedRAMP || !isCodexTUIPersona(auth.Persona) || !o.sender.IsTelemetryEnabled() {
		return
	}
	freshAuth, okAuth := o.auth.RefreshOutboundClientAuth(ctx, accountID, auth)
	if !okAuth || freshAuth.FedRAMP || !isCodexTUIPersona(freshAuth.Persona) {
		return
	}
	targetURL := o.sender.WorkspaceMessagesURL()
	h := o.sender.BuildWhamHeaders(ctx, accountID, freshAuth, targetURL, "workspace_messages", false, true)
	_, _ = o.sender.SendAccountRequest(ctx, &pluginv1.SendAccountRequestRequest{
		AccountId: accountID, Method: http.MethodGet, Url: targetURL, Headers: h, Background: true,
	}, SecuritySetupTimeout)
}

// NoteResetCreditsObserved marks that rate-limit-reset-credits was just queried for accountID.
func (o *OwnerSupervisor) NoteResetCreditsObserved(accountID, nowMs int64) {
	if o == nil || accountID <= 0 {
		return
	}
	o.mu.Lock()
	if o.quotaPairs == nil {
		o.quotaPairs = make(map[int64]*quotaPairState)
	}
	st := o.quotaPairs[accountID]
	if st == nil {
		st = &quotaPairState{}
		o.quotaPairs[accountID] = st
	}
	st.lastResetCreditsMs = max(st.lastResetCreditsMs, nowMs)
	o.mu.Unlock()
}

// IsAccountActiveForBackgroundQuota reports whether accountID has recent foreground business traffic
// within IdleTimeout so background quota inspection does not chatter on long-dormant accounts.
func (o *OwnerSupervisor) IsAccountActiveForBackgroundQuota(ctx context.Context, accountID, nowMs int64) bool {
	if o == nil || accountID <= 0 || !o.sender.IsTelemetryEnabled() || o.shuttingDown.Load() {
		return false
	}
	st := o.loadClientStateFast(ctx, accountID)
	if st.LastActiveMs <= 0 {
		return false
	}
	return nowMs-st.LastActiveMs < o.idleTimeout.Milliseconds()
}

func (o *OwnerSupervisor) loadClientStateFast(ctx context.Context, accountID int64) ClientState {
	var st ClientState
	k := simstate.KeyClientState(accountID)
	if raw, ok := o.store.PeekL1(k); ok && len(raw) > 0 && json.Unmarshal(raw, &st) == nil {
		return st
	}
	if raw, ok := o.store.GetFresh(ctx, k, simstate.TTLClientState); ok && len(raw) > 0 {
		_ = json.Unmarshal(raw, &st)
	}
	return st
}

func (o *OwnerSupervisor) tryClaimResetCreditsPair(accountID, nowMs int64) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.quotaPairs == nil {
		o.quotaPairs = make(map[int64]*quotaPairState)
	}
	st := o.quotaPairs[accountID]
	if st == nil {
		o.quotaPairs[accountID] = &quotaPairState{inFlight: true}
		return true
	}
	if st.inFlight {
		return false
	}
	if st.lastResetCreditsMs > 0 && nowMs-st.lastResetCreditsMs < resetCreditsPairThrottleMs {
		return false
	}
	st.inFlight = true
	return true
}

func (o *OwnerSupervisor) finishResetCreditsPair(accountID, completedMs int64) {
	o.mu.Lock()
	if st := o.quotaPairs[accountID]; st != nil {
		st.inFlight = false
		if completedMs > st.lastResetCreditsMs {
			st.lastResetCreditsMs = completedMs
		}
	}
	o.mu.Unlock()
}

// MaybePairResetCreditsWithUsage pairs an observed /wham/usage quota check with an asynchronous
// GET /backend-api/wham/rate-limit-reset-credits on active resident accounts, while keeping
// long-dormant accounts with no business traffic completely silent.
func (o *OwnerSupervisor) MaybePairResetCreditsWithUsage(ctx context.Context, accountID int64, now time.Time) {
	nowMs := now.UnixMilli()
	if !o.IsAccountActiveForBackgroundQuota(ctx, accountID, nowMs) {
		return
	}
	auth, ok := o.OwnerAuthSnapshot(accountID)
	if !ok || auth.AccessToken == "" {
		auth, ok = o.auth.LoadFreshClientAuth(ctx, accountID)
	}
	if !ok || auth.AccessToken == "" || auth.FedRAMP {
		auth.zero()
		return
	}
	if !o.tryClaimResetCreditsPair(accountID, nowMs) {
		auth.zero()
		return
	}
	authCopy := auth
	onDrop := func() {
		authCopy.zero()
		o.finishResetCreditsPair(accountID, 0)
	}
	o.sender.EnqueueHTTP(accountID, onDrop, func(sctx context.Context) {
		defer authCopy.zero()
		o.fetchPairedResetCreditsBackground(sctx, accountID, authCopy)
	})
}

func (o *OwnerSupervisor) fetchPairedResetCreditsBackground(ctx context.Context, accountID int64, auth accountAuthSnapshot) {
	freshAuth, okAuth := o.auth.RefreshOutboundClientAuth(ctx, accountID, auth)
	if !okAuth || freshAuth.FedRAMP {
		o.finishResetCreditsPair(accountID, 0)
		return
	}
	targetURL := o.sender.ResetCreditsListURL()
	h := o.sender.BuildWhamHeaders(ctx, accountID, freshAuth, targetURL, "reset_list", false, true)
	resp, err := o.sender.SendAccountRequest(ctx, &pluginv1.SendAccountRequestRequest{
		AccountId: accountID, Method: http.MethodGet, Url: targetURL, Headers: h, Background: true,
	}, ColdBootStepTimeout)
	doneMs := o.store.NowMs()
	if err != nil || resp == nil || resp.GetStatus() == 0 {
		o.finishResetCreditsPair(accountID, doneMs-resetCreditsPairThrottleMs+resetCreditsPairWindowMs)
		return
	}
	o.finishResetCreditsPair(accountID, doneMs)
}

// ShouldPollBackgroundQuota reports whether background quota polling should run for accountID
// (silencing long-dormant accounts that have had no foreground business traffic).
func (s *Service) ShouldPollBackgroundQuota(ctx context.Context, accountID int64) bool {
	if s == nil || accountID <= 0 {
		return false
	}
	return s.owners.IsAccountActiveForBackgroundQuota(ctx, accountID, s.store.NowMs())
}

func isObservedWhamUsageObs(obs BridgeWireObservation) bool {
	if strings.EqualFold(strings.TrimSpace(obs.RequestKind), "quota") {
		return true
	}
	u := strings.ToLower(strings.TrimSpace(obs.URL))
	return strings.Contains(u, "/wham/usage") || strings.Contains(u, "/api/codex/usage")
}

func isObservedResetCreditsListObs(obs BridgeWireObservation) bool {
	if strings.EqualFold(strings.TrimSpace(obs.RequestKind), "reset_list") {
		return true
	}
	u := strings.ToLower(strings.TrimSpace(obs.URL))
	return strings.HasSuffix(u, "/rate-limit-reset-credits")
}
