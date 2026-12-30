package bgtelemetry

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

func (o *OwnerSupervisor) loadStatsigState(ctx context.Context, accountID, bootedAtMs int64, proxyFP, personaHash string) StatsigState {
	k := KeyStatsigState(accountID)
	var st StatsigState
	hadRaw := false
	if raw, ok := o.store.GetFresh(ctx, k, TTLStatsigState); ok && len(raw) > 0 {
		hadRaw = json.Unmarshal(raw, &st) == nil
	} else if o.store.Host() != nil && o.store.Host().KV() != nil {
		o.store.DeleteL1(k)
	}
	effProxyFP := cmp.Or(strings.TrimSpace(proxyFP), "direct")
	cleanPHash := strings.TrimSpace(personaHash)
	bootChanged := bootedAtMs > 0 && st.BootedAtMs > 0 && st.BootedAtMs != bootedAtMs
	proxyChanged := st.ProxyFP != "" && st.ProxyFP != effProxyFP
	personaChanged := st.PersonaHash != "" && cleanPHash != "" && st.PersonaHash != cleanPHash
	if st.ProcessSessionID == "" || bootChanged || proxyChanged || personaChanged {
		st = StatsigState{
			ProcessSessionID: codexprim.NewUUIDv4(),
			BootedAtMs:       bootedAtMs,
			ProxyFP:          effProxyFP,
			PersonaHash:      cleanPHash,
		}
		if hadRaw && (bootChanged || proxyChanged || personaChanged) {
			o.saveStatsigState(ctx, accountID, st)
		}
		return st
	}
	if st.BootedAtMs == 0 && bootedAtMs > 0 {
		st.BootedAtMs = bootedAtMs
	}
	st.ProxyFP = effProxyFP
	if cleanPHash != "" {
		st.PersonaHash = cleanPHash
	}
	return st
}

func (o *OwnerSupervisor) saveStatsigState(ctx context.Context, accountID int64, st StatsigState) {
	if accountID <= 0 {
		return
	}
	if raw, err := json.Marshal(st); err == nil {
		_ = o.store.WriteNow(ctx, pluginsdk.KVItem{Key: KeyStatsigState(accountID), Value: raw, TTL: TTLStatsigState})
	}
}

func (o *OwnerSupervisor) resetAccountStatsigState(ctx context.Context, accountID int64) {
	if accountID > 0 {
		_ = o.store.DeleteNow(ctx, KeyStatsigState(accountID))
	}
}

func (o *OwnerSupervisor) clearPendingStatsigBackoffAndNudge(ctx context.Context, accountID int64) {
	if accountID <= 0 {
		return
	}
	k := KeyStatsigState(accountID)
	var st StatsigState
	if raw, ok := o.store.GetFresh(ctx, k, TTLStatsigState); ok && len(raw) > 0 {
		_ = json.Unmarshal(raw, &st)
	} else {
		if o.store.Host() != nil && o.store.Host().KV() != nil {
			o.store.DeleteL1(k)
		}
		o.Nudge(accountID)
		return
	}
	if !st.Bootstrapped && st.NextDueMs != 0 {
		st.NextDueMs = 0
		o.saveStatsigState(ctx, accountID, st)
	}
	o.Nudge(accountID)
}

func (o *OwnerSupervisor) ensureStatsigBootstrappedBackground(ctx context.Context, accountID int64, auth accountAuthSnapshot, cliSt *ClientState) (stopOwner bool) {
	if !codexprim.Supports0180WireFeatures(auth.Persona.AppVersion) {
		return false
	}
	var bootedAtMs int64
	if cliSt != nil {
		bootedAtMs = cliSt.BootedAtMs
	}
	proxyFP := cmp.Or(auth.ProxyFP, codexprim.ProxyFingerprint(auth.ProxyURL))
	st := o.loadStatsigState(ctx, accountID, bootedAtMs, proxyFP, personaTelemetryHash(auth.Persona))
	nowMs := o.store.NowMs()
	if st.Bootstrapped || (st.NextDueMs > 0 && nowMs < st.NextDueMs) {
		return false
	}
	return o.bootstrapStatsigWithState(ctx, accountID, auth, &st)
}

func (o *OwnerSupervisor) bootstrapStatsigWithState(ctx context.Context, accountID int64, auth accountAuthSnapshot, st *StatsigState) (stopOwner bool) {
	freshAuth, okAuth := o.auth.RefreshOutboundClientAuth(ctx, accountID, auth)
	if !okAuth || !codexprim.Supports0180WireFeatures(freshAuth.Persona.AppVersion) {
		return false
	}
	st.ProxyFP = cmp.Or(freshAuth.ProxyFP, codexprim.ProxyFingerprint(freshAuth.ProxyURL))
	st.PersonaHash = personaTelemetryHash(freshAuth.Persona)
	bctx := buildStatsigBootstrapContext(accountID, freshAuth, o.officialVer)
	bodyBytes, err := json.Marshal(bctx)
	if err != nil {
		return false
	}
	targetURL := o.sender.StatsigBootstrapURL()
	h := o.sender.BuildWhamHeaders(ctx, accountID, freshAuth, targetURL, "statsig_bootstrap", false, true)
	h["content-type"] = "application/json"

	start := o.store.Now()
	resp, reqErr := o.sender.SendAccountRequest(ctx, &pluginv1.SendAccountRequestRequest{
		AccountId: accountID, Method: http.MethodPost, Url: targetURL,
		Headers: h, Body: bodyBytes, Background: true,
	}, StatsigTimeout)
	end := o.store.Now()
	endMs := end.UnixMilli()
	durMs := float64(max(end.Sub(start).Milliseconds(), 0))

	failCat, status, canceled := classifyStatsigHTTPError(resp, reqErr)
	if canceled {
		return true
	}
	if reqErr == nil && (status == http.StatusUnauthorized || status == http.StatusForbidden) {
		o.shards.Record(accountID, end, func(sh *OtelMinuteShard) {
			sh.RecordStatsigUpdate("bootstrap", durMs, failCat, status, 0, 0, end.UnixNano())
		})
		_ = o.shards.FlushLocalShardsAndDirty(ctx)
		if o.auth.CheckAuthRejected(ctx, accountID, freshAuth.AccessToken, resp) {
			return true
		}
		st.Bootstrapped = false
		st.NextDueMs = endMs + StatsigBootstrapRetryInterval.Milliseconds()
		o.saveStatsigState(ctx, accountID, *st)
		return false
	}
	if failCat == "" {
		var wrap struct {
			StatsigPayload *string `json:"statsigPayload"`
		}
		if json.Unmarshal(resp.GetBody(), &wrap) != nil || wrap.StatsigPayload == nil ||
			!applyParsedStatsigEvaluations(st, []byte(*wrap.StatsigPayload), fallbackStatsigUserJSON(bctx), false) {
			failCat = "invalid_response"
		} else {
			st.Bootstrapped, st.LastBootstrapMs = true, endMs
			st.NextDueMs = endMs + jitterPeriodicIntervalMs(StatsigRefreshInterval)
			o.recordStatsigBootstrapSuccess(accountID, freshAuth.Persona, durMs, st.GatesCount, st.ConfigsCount, end)
		}
	}
	if failCat != "" {
		st.Bootstrapped = false
		st.NextDueMs = endMs + StatsigBootstrapRetryInterval.Milliseconds()
		o.shards.Record(accountID, end, func(sh *OtelMinuteShard) {
			sh.RecordStatsigUpdate("bootstrap", durMs, failCat, status, 0, 0, end.UnixNano())
		})
	}
	o.saveStatsigState(ctx, accountID, *st)
	return false
}

func (o *OwnerSupervisor) recordStatsigBootstrapSuccess(accountID int64, p persona.Persona, durMs float64, gates, configs int, end time.Time) {
	isLinux := strings.EqualFold(strings.TrimSpace(p.RuntimeOS), "linux")
	endNano := end.UnixNano()
	o.shards.Record(accountID, end, func(sh *OtelMinuteShard) {
		sh.RecordStatsigUpdate("bootstrap", durMs, "", 0, gates, configs, endNano)
		if isLinux {
			sh.RecordStatsigEvaluation("codex_linux_pin_sandbox_helpers", "gate", "evaluated", endNano)
		}
	})
}

func (o *OwnerSupervisor) maybeStepStatsigLifecycle(
	ctx context.Context, w *accountWorker, auth accountAuthSnapshot, p persona.Persona, cliSt ClientState, nowMs int64,
) (stopOwner bool) {
	if !codexprim.Supports0180WireFeatures(p.AppVersion) || !cliSt.BootCompleted || !o.stillHoldingOwner(ctx, w) {
		return false
	}
	w.mu.Lock()
	workerProxyFP, workerInstallID := w.proxyFP, w.installID // a request may update them meanwhile
	w.mu.Unlock()
	proxyFP := cmp.Or(auth.ProxyFP, workerProxyFP, codexprim.ProxyFingerprint(p.ProxyURL))
	st := o.loadStatsigState(ctx, w.accountID, cliSt.BootedAtMs, proxyFP, personaTelemetryHash(p))
	if st.Bootstrapped {
		if st.NextDueMs > 0 && nowMs >= st.NextDueMs {
			installID := cmp.Or(strings.TrimSpace(auth.InstallationID), strings.TrimSpace(workerInstallID), codexprim.AccountInstallationID(w.accountID))
			o.refreshStatsigInitialize(ctx, w.accountID, p, proxyFP, installID, &st)
		}
		return false
	}
	w.mu.Lock()
	bootRunning := w.bootDispatched
	w.mu.Unlock()
	if bootRunning || (st.NextDueMs > 0 && nowMs < st.NextDueMs) {
		return false
	}
	if auth.AccessToken == "" {
		auth, _ = o.refreshHeldOwnerAuth(ctx, w)
	}
	if auth.AccessToken == "" {
		return false
	}
	return o.bootstrapStatsigWithState(ctx, w.accountID, auth, &st)
}

func (o *OwnerSupervisor) refreshStatsigInitialize(
	ctx context.Context, accountID int64, p persona.Persona, proxyFP, installID string, st *StatsigState,
) {
	start := o.store.Now()
	startMs := start.UnixMilli()
	sid := cmp.Or(strings.TrimSpace(st.ProcessSessionID), codexprim.NewUUIDv4())
	st.ProcessSessionID = sid
	stableID := cmp.Or(strings.TrimSpace(installID), codexprim.AccountInstallationID(accountID))

	userRaw := st.SanitizedUser
	if len(userRaw) == 0 || !json.Valid(userRaw) {
		userRaw = fallbackStatsigUserJSON(buildStatsigBootstrapContext(accountID, accountAuthSnapshot{InstallationID: stableID, Persona: p}, o.officialVer))
	}
	derived := st.DerivedFields
	if len(derived) == 0 || !json.Valid(derived) {
		derived = json.RawMessage("{}")
	}
	var partialSince *int64
	if st.ServerTime > 0 && len(bytes.TrimSpace(derived)) > 2 {
		ts := st.ServerTime
		partialSince = &ts
	}
	reqBody, err := json.Marshal(statsigInitializeRequest{
		User:                      userRaw,
		Hash:                      "djb2",
		SinceTime:                 st.ServerTime,
		PartialUserMatchSinceTime: partialSince,
		PreviousDerivedFields:     derived,
		FullChecksum:              st.FullChecksum,
		StatsigMetadata: statsigSDKMetadata{
			SDKType: StatsigSDKType, SDKVersion: StatsigSDKVersion, SessionID: sid, StableID: stableID,
		},
	})
	if err != nil {
		return
	}
	targetURL := o.sender.StatsigInitializeURL(startMs, sid)
	headers := map[string]string{
		"content-type":                     "application/json",
		"accept-encoding":                  "identity",
		ObsHeaderName:                      (simstate.ObsContext{AccountID: accountID, ProxyFP: cmp.Or(proxyFP, "direct"), RequestKind: "statsig_initialize"}).Encode(),
		codexprim.InternalTLSProfileHeader: p.TLSProfile(),
	}
	resp, reqErr := o.sender.SendAccountRequest(ctx, &pluginv1.SendAccountRequestRequest{
		AccountId: accountID, Method: http.MethodPost, Url: targetURL,
		Headers: headers, Body: reqBody, Background: true,
	}, StatsigTimeout)
	end := o.store.Now()
	endMs := end.UnixMilli()
	durMs := float64(max(end.Sub(start).Milliseconds(), 0))

	failCat, status, canceled := classifyStatsigHTTPError(resp, reqErr)
	if canceled {
		return
	}
	if failCat == "" && status != http.StatusNoContent {
		if !applyParsedStatsigEvaluations(st, resp.GetBody(), userRaw, true) {
			failCat = "invalid_response"
		}
	}
	st.NextDueMs = endMs + jitterPeriodicIntervalMs(StatsigRefreshInterval)
	if failCat == "" {
		st.LastRefreshMs = endMs
		gates, configs := st.GatesCount, st.ConfigsCount
		o.shards.Record(accountID, end, func(sh *OtelMinuteShard) {
			sh.RecordStatsigUpdate("refresh", durMs, "", 0, gates, configs, end.UnixNano())
		})
	} else {
		o.shards.Record(accountID, end, func(sh *OtelMinuteShard) {
			sh.RecordStatsigUpdate("refresh", durMs, failCat, status, 0, 0, end.UnixNano())
		})
	}
	o.saveStatsigState(ctx, accountID, *st)
}
