package bgtelemetry

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/simstate"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

func isRetryableColdBootStatus(status int) bool {
	return status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= 500
}

func randomJitterMs(minDur, maxDur time.Duration) int64 {
	lo, hi := minDur.Milliseconds(), maxDur.Milliseconds()
	if hi <= lo {
		return lo
	}
	var b [8]byte
	_, _ = rand.Read(b[:])
	return lo + (int64(binary.LittleEndian.Uint64(b[:])&0x7fffffffffffffff) % (hi - lo + 1))
}

func (o *OwnerSupervisor) fetchAccountsCheckBackground(ctx context.Context, accountID int64, auth accountAuthSnapshot, st *ClientState) (abortBoot, stopOwner bool) {
	freshAuth, okAuth := o.auth.RefreshOutboundClientAuth(ctx, accountID, auth)
	if !okAuth {
		return true, false
	}
	targetURL := o.sender.ChatGPTURL("/backend-api/wham/accounts/check")
	h := o.sender.BuildWhamHeaders(ctx, accountID, freshAuth, targetURL, "accounts_check", false, true)
	resp, err := o.sender.SendAccountRequest(ctx, &pluginv1.SendAccountRequestRequest{
		AccountId: accountID, Method: http.MethodGet, Url: targetURL, Headers: h, Background: true,
	}, AccountsCheckTimeout)
	if err != nil || resp == nil || resp.GetStatus() == 0 {
		return true, errors.Is(err, context.Canceled)
	}
	if o.auth.CheckAuthRejected(ctx, accountID, freshAuth.AccessToken, resp) {
		return true, true
	}
	if isAuthRejectedStatus(resp) {
		return true, false
	}
	status := int(resp.GetStatus())
	if status >= 200 && status < 300 {
		discovered := ParseAccountsCheckPlanType(resp.GetBody(), freshAuth.ChatGPTAccountID)
		routingOv := ParseAccountsCheckRoutingOverride(resp.GetBody(), freshAuth.ChatGPTAccountID)
		nextDueMs := o.store.NowMs() + randomJitterMs(30*time.Minute, 60*time.Minute)
		updated, ok := o.auth.MutateClientState(ctx, accountID, simstate.BroadcastEventClientStateSync, func(cur *ClientState, _ bool) bool {
			changed := cur.AccountsCheckDueMs != nextDueMs
			cur.AccountsCheckDueMs = nextDueMs
			if discovered != "" && cur.PlanType != discovered {
				cur.PlanType, changed = discovered, true
			}
			if cur.AccountRoutingOverride != routingOv {
				cur.AccountRoutingOverride, changed = routingOv, true
			}
			return changed
		})
		if st != nil {
			if ok {
				*st = updated
			} else {
				st.AccountsCheckDueMs = nextDueMs
				st.PlanType = cmp.Or(discovered, st.PlanType)
				st.AccountRoutingOverride = routingOv
			}
		}
		if discovered != "" && o.onPlanVerified != nil {
			o.onPlanVerified(ctx, accountID, discovered)
		}
		return false, false
	}
	if !isRetryableColdBootStatus(status) {
		nextDueMs := o.store.NowMs() + randomJitterMs(30*time.Minute, 60*time.Minute)
		if updated, ok := o.auth.MutateClientState(ctx, accountID, simstate.BroadcastEventClientStateSync, func(cur *ClientState, _ bool) bool {
			if cur.AccountsCheckDueMs >= nextDueMs {
				return false
			}
			cur.AccountsCheckDueMs = nextDueMs
			return true
		}); ok && st != nil {
			*st = updated
		}
		return false, false
	}
	return true, false
}

func (o *OwnerSupervisor) FetchModelsBackgroundWithPurpose(ctx context.Context, accountID int64, auth accountAuthSnapshot, purpose string) {
	leaseCtx, cancel := o.deriveLeaseContext(ctx, o.lookupWorker(accountID))
	defer cancel()
	if fresh, ok := o.auth.LoadFreshClientAuth(leaseCtx, accountID); ok {
		o.UpdateHeldOwnerAuth(accountID, fresh)
		auth = fresh
	}
	var st ClientState
	if raw, ok := o.store.GetFresh(leaseCtx, simstate.KeyClientState(accountID), simstate.TTLClientState); ok && len(raw) > 0 {
		_ = json.Unmarshal(raw, &st)
	}
	_, _ = o.fetchModelsWithState(leaseCtx, accountID, auth, &st, purpose)
}

func (o *OwnerSupervisor) fetchModelsWithState(ctx context.Context, accountID int64, auth accountAuthSnapshot, st *ClientState, purpose string) (abortBoot, stopOwner bool) {
	freshAuth, okAuth := o.auth.RefreshOutboundClientAuth(ctx, accountID, auth)
	if !okAuth {
		return true, false
	}
	wholeVer := codexprim.WholeClientVersion(cmp.Or(freshAuth.Persona.AppVersion, o.officialVer))
	targetURL := o.sender.ChatGPTURL("/backend-api/codex/models?client_version=" + url.QueryEscape(wholeVer))
	h := o.sender.BuildWhamHeaders(ctx, accountID, freshAuth, targetURL, "models", true, false)
	h["version"] = wholeVer

	hadCachedModels := st != nil && st.LastModelsMs > 0
	start := o.store.Now()
	o.shards.Record(accountID, start, func(sh *OtelMinuteShard) { sh.RecordRemoteModelsHTTPAttempt(purpose, start.UnixNano()) })
	resp, err := o.sender.SendAccountRequest(ctx, &pluginv1.SendAccountRequestRequest{
		AccountId: accountID, Method: http.MethodGet, Url: targetURL, Headers: h, Background: true,
	}, ColdBootStepTimeout)
	end := o.store.Now()
	endMs := end.UnixMilli()
	durMs := float64(max(end.Sub(start).Milliseconds(), 0))
	status := 0
	if resp != nil {
		status = int(resp.GetStatus())
	}
	outcome, source := classifyModelsLookupOutcome(status, err, hadCachedModels)
	o.shards.Record(accountID, end, func(sh *OtelMinuteShard) {
		sh.AddDurationMs("codex.remote_models.fetch_update.duration_ms", durMs, map[string]string{"auth_mode": "chatgpt"}, end.UnixNano())
		sh.RecordRemoteModelsLookupOutcome(purpose, outcome, source, end.UnixNano())
	})

	recordAttempt := func() {
		updated, ok := o.auth.MutateClientState(ctx, accountID, simstate.BroadcastEventClientStateSync, func(cur *ClientState, _ bool) bool {
			if endMs <= cur.LastModelsAttemptMs {
				return false
			}
			cur.LastModelsAttemptMs = endMs
			return true
		})
		if st != nil {
			if ok {
				*st = updated
			} else {
				st.LastModelsAttemptMs = max(st.LastModelsAttemptMs, endMs)
			}
		}
	}
	if err != nil || resp == nil || status == 0 {
		recordAttempt()
		return true, errors.Is(err, context.Canceled)
	}
	if o.auth.CheckAuthRejected(ctx, accountID, freshAuth.AccessToken, resp) {
		return true, true
	}
	if isAuthRejectedStatus(resp) {
		return true, false
	}
	if isRetryableColdBootStatus(status) {
		recordAttempt()
		return true, false
	}

	var respETag string
	if status >= 200 && status < 300 {
		for k, hv := range resp.GetHeaders() {
			if (strings.EqualFold(k, "etag") || strings.EqualFold(k, "x-models-etag")) && strings.TrimSpace(hv) != "" {
				respETag = strings.TrimSpace(hv)
				break
			}
		}
	}
	updated, ok := o.auth.MutateClientState(ctx, accountID, simstate.BroadcastEventClientStateSync, func(cur *ClientState, _ bool) bool {
		if status >= 200 && status < 300 {
			cur.LastModelsAttemptMs = 0
		} else {
			cur.LastModelsAttemptMs = max(cur.LastModelsAttemptMs, endMs)
		}
		cur.LastModelsMs = max(cur.LastModelsMs, endMs)
		if respETag != "" {
			cur.LastFetchedModelsETag, cur.ModelsETag = respETag, respETag
		} else if status >= 200 && status < 300 && cur.ModelsETag != "" {
			cur.LastFetchedModelsETag = cur.ModelsETag
		}
		return true
	})
	if ok && st != nil {
		*st = updated
	}
	return false, false
}

// classifyModelsLookupOutcome maps /codex/models HTTP status to official CatalogLookupResult / CatalogLookupSource labels
// from codex-rs/otel/src/metrics/catalog_lookups.rs:36-70 & models-manager/src/lookup.rs:48-89 ([P1-4]).
func classifyModelsLookupOutcome(status int, fetchErr error, hadCachedModels bool) (outcome, source string) {
	switch {
	case fetchErr == nil && status >= 200 && status < 300:
		return "miss", "endpoint"
	case fetchErr == nil && status == http.StatusNotModified:
		return "hit", "core_memory"
	case hadCachedModels:
		return "error", "core_memory"
	default:
		return "error", "fallback"
	}
}

func (o *OwnerSupervisor) fetchUserSettingsBackground(ctx context.Context, accountID int64, auth accountAuthSnapshot, st *ClientState) (abortBoot, stopOwner bool) {
	freshAuth, okAuth := o.auth.RefreshOutboundClientAuth(ctx, accountID, auth)
	if !okAuth {
		return true, false
	}
	targetURL := o.sender.ChatGPTURL("/backend-api/wham/settings/user")
	h := o.sender.BuildWhamHeaders(ctx, accountID, freshAuth, targetURL, "settings_user", false, false)
	h["cache-control"] = "no-cache, no-store"
	resp, err := o.sender.SendAccountRequest(ctx, &pluginv1.SendAccountRequestRequest{
		AccountId: accountID, Method: http.MethodGet, Url: targetURL, Headers: h, Background: true,
	}, ColdBootStepTimeout)
	if err != nil || resp == nil || resp.GetStatus() == 0 {
		return true, errors.Is(err, context.Canceled)
	}
	if o.auth.CheckAuthRejected(ctx, accountID, freshAuth.AccessToken, resp) {
		return true, true
	}
	if isAuthRejectedStatus(resp) || isRetryableColdBootStatus(int(resp.GetStatus())) {
		return true, false
	}
	updated, ok := o.auth.MutateClientState(ctx, accountID, simstate.BroadcastEventClientStateSync, func(cur *ClientState, _ bool) bool {
		gen := max(freshAuth.TokenGeneration, cur.TokenGeneration, uint64(1))
		if cur.SettingsFetched && cur.SettingsFetchedGen >= gen {
			return false
		}
		cur.SettingsFetched, cur.SettingsFetchedGen = true, max(cur.SettingsFetchedGen, gen)
		return true
	})
	if ok && st != nil {
		*st = updated
	} else if st != nil {
		st.SettingsFetched, st.SettingsFetchedGen = true, max(freshAuth.TokenGeneration, st.TokenGeneration, uint64(1))
	}
	return false, false
}

func (o *OwnerSupervisor) fetchConfigBundleWithTrigger(ctx context.Context, accountID int64, auth accountAuthSnapshot, st *ClientState, trigger string) (abortBoot, stopOwner bool) {
	if !persona.IsManagedConfigPlan(st.PlanType) {
		return false, false
	}
	freshAuth, okAuth := o.auth.RefreshOutboundClientAuth(ctx, accountID, auth)
	if !okAuth {
		return true, false
	}
	targetURL := o.sender.ChatGPTURL("/backend-api/wham/config/bundle")
	h := o.sender.BuildWhamHeaders(ctx, accountID, freshAuth, targetURL, "config_bundle", false, false)
	start := o.store.Now()
	resp, err := o.sender.SendAccountRequest(ctx, &pluginv1.SendAccountRequestRequest{
		AccountId: accountID, Method: http.MethodGet, Url: targetURL, Headers: h, Background: true,
	}, ColdBootStepTimeout)
	end := o.store.Now()
	durMs := float64(max(end.Sub(start).Milliseconds(), 0))
	var status int
	var body []byte
	if resp != nil {
		status, body = int(resp.GetStatus()), resp.GetBody()
	}
	o.shards.Record(accountID, end, func(sh *OtelMinuteShard) {
		sh.RecordCloudConfigBundleMetrics(freshAuth.Persona, trigger, status, durMs, body, err, end.UnixNano())
	})
	if err != nil || resp == nil || status == 0 {
		return true, errors.Is(err, context.Canceled)
	}
	if o.auth.CheckAuthRejected(ctx, accountID, freshAuth.AccessToken, resp) {
		return true, true
	}
	if isAuthRejectedStatus(resp) || isRetryableColdBootStatus(status) {
		return true, false
	}
	nowMs := end.UnixMilli()
	if updated, ok := o.auth.MutateClientState(ctx, accountID, simstate.BroadcastEventClientStateSync, func(cur *ClientState, _ bool) bool {
		if nowMs <= cur.LastBundleMs {
			return false
		}
		cur.LastBundleMs = nowMs
		return true
	}); ok && st != nil {
		*st = updated
	}
	return false, false
}

func (o *OwnerSupervisor) HandleModelsETagHint(ctx context.Context, accountID int64, observedETag string, now time.Time) {
	observedETag = strings.TrimSpace(observedETag)
	if accountID <= 0 || observedETag == "" {
		return
	}
	nowMs := now.UnixMilli()
	var hintResult string
	var needFetch bool
	_, _ = o.auth.MutateClientState(ctx, accountID, BroadcastEventModelsETag, func(st *ClientState, _ bool) bool {
		baseline := strings.TrimSpace(st.LastFetchedModelsETag)
		backoffReady := st.LastModelsAttemptMs == 0 || nowMs-st.LastModelsAttemptMs >= ModelsETagRetryBackoffMs
		switch {
		case baseline == "":
			hintResult, needFetch = "no_baseline", backoffReady
		case baseline == observedETag:
			hintResult, needFetch = "match", false
		default:
			hintResult, needFetch = "mismatch", backoffReady
		}
		if st.ModelsETag == observedETag {
			return false
		}
		st.ModelsETag = observedETag
		return true
	})
	if hintResult != "" {
		o.shards.Record(accountID, now, func(sh *OtelMinuteShard) { sh.RecordRemoteModelsETagHint(hintResult, now.UnixNano()) })
	}
	if needFetch {
		if auth, ok := o.OwnerAuthSnapshot(accountID); ok && auth.AccessToken != "" {
			o.sender.EnqueueHTTP(accountID, func() { auth.zero() }, func(sctx context.Context) {
				defer auth.zero()
				o.FetchModelsBackgroundWithPurpose(sctx, accountID, auth, "maintenance")
			})
		}
	}
}
