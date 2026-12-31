package bgtelemetry

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/kvstore"
)

func (a *AuthSync) SaveClientAuth(ctx context.Context, accountID int64, auth accountAuthSnapshot, cliState *ClientState, nowMs int64) accountAuthSnapshot {
	return a.saveClientAuthWithMode(ctx, accountID, auth, cliState, nowMs, false)
}

func (a *AuthSync) saveClientAuthWithMode(
	ctx context.Context, accountID int64, auth accountAuthSnapshot, cliState *ClientState, nowMs int64, skipSessionPurge bool,
) accountAuthSnapshot {
	if accountID <= 0 || auth.AccessToken == "" {
		return auth
	}
	auth.ensureClaims()
	auth.Persona.ProxyURL = auth.ProxyURL
	auth.Persona.ProxyFP = cmp.Or(strings.TrimSpace(auth.ProxyFP), auth.Persona.EffectiveProxyFP())
	auth.SavedAtMs = nowMs
	if cliState != nil && auth.RebindGeneration < cliState.RebindGeneration {
		auth.RebindGeneration = cliState.RebindGeneration
	}
	curHash := tokenShortHash(auth.AccessToken)
	knownRetired := a.collectKnownRetiredHashes(accountID, &auth, cliState, curHash)

	adopted := auth
	var retiredOldHash string
	var prevPersona persona.Persona
	var personaChanged, identityChanged bool

	res, committed, err := kvstore.CASUpdateJSON(ctx, a.store, KeyClientAuth(accountID), TTLClientAuth, kvstore.CASOptions[accountAuthSnapshot]{
		BackendOnly:      true,
		BroadcastEvent:   simstate.BroadcastEventClientStateSync,
		BroadcastAcctID:  accountID,
		BroadcastPayload: func(*accountAuthSnapshot) []byte { return nil },
	}, func(cur *accountAuthSnapshot, exists bool) (bool, error) {
		retiredOldHash, personaChanged, identityChanged = "", false, false
		if !exists || cur.AccessToken == "" {
			if auth.TokenGeneration == 0 {
				auth.TokenGeneration = 1
			}
			*cur, adopted = auth, auth
			return true, nil
		}
		identityChanged = hasOutboundIdentityMismatch(*cur, auth)
		return a.mergeExistingClientAuthCAS(ctx, accountID, cur, &auth, curHash, knownRetired, nowMs, &adopted, &retiredOldHash, &prevPersona, &personaChanged), nil
	})
	if err == nil && committed && res.AccessToken != "" {
		adopted = res
	}
	if adopted.AccessToken == auth.AccessToken {
		if dig, okDig := authDigestOf(adopted); okDig {
			a.memoMu.Lock()
			a.memo[accountID] = savedAuthDigest{digest: dig, savedAtMs: nowMs}
			a.memoMu.Unlock()
		}
		if identityChanged {
			a.turns.PurgeMismatchedIdentity(accountID, adopted.ChatGPTAccountID)
		}
		if personaChanged {
			a.handlePersonaRotationWithMode(ctx, accountID, prevPersona, adopted.Persona, cliState, skipSessionPurge)
		}
		if retiredOldHash != "" && retiredOldHash != curHash {
			a.recordRetiredTokenOnState(ctx, accountID, adopted, curHash, retiredOldHash, cliState)
		}
	}
	return adopted
}

func (a *AuthSync) mergeExistingClientAuthCAS(
	ctx context.Context, accountID int64, cur, auth *accountAuthSnapshot, curHash string, knownRetired []string, nowMs int64,
	adopted *accountAuthSnapshot, retiredOldHash *string, prevPersona *persona.Persona, personaChanged *bool,
) bool {
	cur.ensureClaims()
	cur.Persona.ProxyURL = cmp.Or(cur.Persona.ProxyURL, cur.ProxyURL)
	cur.Persona.ProxyFP = cmp.Or(cur.Persona.ProxyFP, cur.ProxyFP, cur.Persona.EffectiveProxyFP())
	exHash := tokenShortHash(cur.AccessToken)
	if !auth.PinUserAgentVersion && cur.PinUserAgentVersion && cur.Persona.UserAgent == auth.Persona.UserAgent {
		auth.PinUserAgentVersion = true
	}
	if cur.Persona.UserAgent != "" && !personasTelemetryEqual(cur.Persona, auth.Persona) {
		*prevPersona, *personaChanged = cur.Persona, true
	}
	if auth.RebindGeneration < cur.RebindGeneration {
		*adopted = *cur
		return false
	}
	if auth.RebindGeneration > cur.RebindGeneration {
		if auth.TokenGeneration <= cur.TokenGeneration {
			auth.TokenGeneration = cur.TokenGeneration + 1
		}
		*cur, *adopted = *auth, *auth
		return true
	}
	if exHash != curHash {
		if isTokenSnapshotOlder(*auth, *cur) || a.isHashRetired(ctx, accountID, curHash, knownRetired) {
			*adopted = *cur
			return false
		}
		*retiredOldHash = exHash
		if auth.TokenGeneration <= cur.TokenGeneration {
			auth.TokenGeneration = cur.TokenGeneration + 1
		}
		*cur, *adopted = *auth, *auth
		return true
	}
	auth.TokenGeneration = max(auth.TokenGeneration, cur.TokenGeneration)
	curCmp := *cur
	curCmp.SavedAtMs = auth.SavedAtMs
	if curCmp == *auth {
		cur.SavedAtMs = max(cur.SavedAtMs, nowMs)
		*adopted = *cur
		return true
	}
	*cur, *adopted = *auth, *auth
	return true
}

func (a *AuthSync) collectKnownRetiredHashes(accountID int64, auth *accountAuthSnapshot, cliState *ClientState, curHash string) []string {
	var out []string
	if cliState != nil {
		out = slices.Clone(cliState.RetiredTokenHashes)
		if auth.TokenGeneration == 0 && cliState.LastTokenHash == curHash {
			auth.TokenGeneration = cliState.TokenGeneration
		}
	}
	if rawSt, okSt := a.store.PeekL1(simstate.KeyClientState(accountID)); okSt && len(rawSt) > 0 {
		var l1St ClientState
		if json.Unmarshal(rawSt, &l1St) == nil {
			for _, h := range l1St.RetiredTokenHashes {
				out = appendRetiredTokenHash(out, h)
			}
			if auth.TokenGeneration == 0 && l1St.LastTokenHash == curHash {
				auth.TokenGeneration = l1St.TokenGeneration
			}
		}
	}
	return out
}

func (a *AuthSync) isHashRetired(ctx context.Context, accountID int64, hash string, known []string) bool {
	if slices.Contains(known, hash) {
		return true
	}
	raw, ok := a.store.ReadBackendOnly(ctx, simstate.KeyClientState(accountID))
	if !ok || len(raw) == 0 {
		return false
	}
	var st ClientState
	return json.Unmarshal(raw, &st) == nil && slices.Contains(st.RetiredTokenHashes, hash)
}

func (a *AuthSync) recordRetiredTokenOnState(ctx context.Context, accountID int64, adopted accountAuthSnapshot, curHash, retiredOldHash string, cliState *ClientState) {
	mergedSt, okSt := a.MutateClientState(ctx, accountID, simstate.BroadcastEventClientStateSync, func(st *ClientState, _ bool) bool {
		if st.RebindGeneration != adopted.RebindGeneration ||
			(adopted.TokenGeneration > 0 && st.TokenGeneration > adopted.TokenGeneration) ||
			isJWTStrictlyOlder(adopted.IssuedAtSec, adopted.ExpiresAtSec, st.LastTokenIssuedAtSec, st.LastTokenExpiresAtSec) ||
			slices.Contains(st.RetiredTokenHashes, curHash) {
			return false
		}
		st.RetiredTokenHashes = appendRetiredTokenHash(st.RetiredTokenHashes, retiredOldHash)
		st.LastTokenHash = curHash
		st.LastTokenIssuedAtSec, st.LastTokenExpiresAtSec = adopted.IssuedAtSec, adopted.ExpiresAtSec
		st.TokenGeneration = max(st.TokenGeneration+1, adopted.TokenGeneration)
		return true
	})
	if okSt && cliState != nil {
		*cliState = mergedSt
	}
}

func (a *AuthSync) isWireTokenStale(ctx context.Context, accountID int64, usedToken string) bool {
	tok := strings.TrimSpace(usedToken)
	if accountID <= 0 || tok == "" {
		return false
	}
	h := tokenShortHash(tok)
	uIat, uExp := parseJWTClaims(tok)
	check := func(raw []byte) bool {
		var st ClientState
		return len(raw) > 0 && json.Unmarshal(raw, &st) == nil &&
			(slices.Contains(st.RetiredTokenHashes, h) || isJWTStrictlyOlder(uIat, uExp, st.LastTokenIssuedAtSec, st.LastTokenExpiresAtSec))
	}
	kState := simstate.KeyClientState(accountID)
	if rawL1, ok := a.store.PeekL1(kState); ok && check(rawL1) {
		return true
	}
	if rawFresh, ok := a.store.ReadBackendOnly(ctx, kState); ok && check(rawFresh) {
		return true
	}
	if fresh, ok := a.LoadFreshClientAuth(ctx, accountID); ok && fresh.AccessToken != "" && fresh.AccessToken != tok {
		return !isJWTStrictlyOlder(fresh.IssuedAtSec, fresh.ExpiresAtSec, uIat, uExp)
	}
	return false
}

func (a *AuthSync) CheckTokenRejected(ctx context.Context, accountID int64, usedToken string) bool {
	usedToken = strings.TrimSpace(usedToken)
	if usedToken != "" && a.isWireTokenStale(ctx, accountID, usedToken) {
		if fresh, ok := a.LoadFreshClientAuth(ctx, accountID); ok && fresh.AccessToken != "" && fresh.AccessToken != usedToken {
			a.owners.UpdateHeldOwnerAuth(accountID, fresh)
		}
		return false
	}
	rejectedHash := tokenShortHash(usedToken)
	if !a.DeleteClientAuthMatchingHash(ctx, accountID, rejectedHash) {
		if fresh, ok := a.LoadFreshClientAuth(ctx, accountID); ok && fresh.AccessToken != "" {
			a.owners.UpdateHeldOwnerAuth(accountID, fresh)
		}
		return false
	}
	if rejectedHash != "" {
		_, _ = a.MutateClientState(ctx, accountID, simstate.BroadcastEventClientStateSync, func(st *ClientState, _ bool) bool {
			if slices.Contains(st.RetiredTokenHashes, rejectedHash) {
				return false
			}
			st.RetiredTokenHashes = appendRetiredTokenHash(st.RetiredTokenHashes, rejectedHash)
			return true
		})
	}
	a.owners.AbortMatchingToken(ctx, accountID, rejectedHash, false)
	payload, _ := json.Marshal(OwnerAbortPayload{RejectedTokenHash: rejectedHash})
	a.store.PublishState(context.WithoutCancel(ctx), BroadcastEventOwnerAuthAbort, accountID, KeyOwnerAbort(accountID), payload, 5*time.Second, 0)
	return true
}

func (a *AuthSync) OnPluginIdentityConfigured(userAgent, originator string) {
	ua, orig := strings.TrimSpace(userAgent), strings.TrimSpace(originator)
	a.pluginIdentMu.Lock()
	prevUA, prevOrig, hadInit := a.pluginDefaultUA, a.pluginDefaultOrig, a.pluginIdentSet
	a.pluginDefaultUA, a.pluginDefaultOrig, a.pluginIdentSet = ua, orig, true
	a.pluginIdentMu.Unlock()
	if hadInit && prevUA == ua && prevOrig == orig {
		return
	}
	a.ClearAllMemo()
	a.owners.NudgeAll()
}

func (a *AuthSync) SyncRefreshedAccountAuthWithPlan(
	ctx context.Context, accountID int64,
	oldAccessToken, newAccessToken, chatGPTAccountID, installationID, proxyURL, userAgent, originator string,
	fedRAMP bool, planType string,
) {
	newTok := strings.TrimSpace(newAccessToken)
	if accountID <= 0 || newTok == "" {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	prevAuth, hasAuth := a.LoadFreshClientAuth(ctx, accountID)
	rawSt, hasSt := a.store.GetFresh(ctx, simstate.KeyClientState(accountID), simstate.TTLClientState)
	hasOwner := a.owners.HasLocalOwner(accountID)
	if !hasAuth && !hasSt && !hasOwner {
		return
	}
	pinVer := hasAuth && prevAuth.PinUserAgentVersion && strings.TrimSpace(userAgent) == prevAuth.Persona.UserAgent
	p := resolveTelemetryPersona(userAgent, originator, a.officialVersion, pinVer)
	p.ProxyURL = strings.TrimSpace(proxyURL)
	proxyFP := codexprim.ProxyFingerprint(proxyURL)
	instID := cmp.Or(strings.TrimSpace(installationID), codexprim.AccountInstallationID(accountID))
	snap := newAccountAuthSnapshot(newTok, chatGPTAccountID, instID, proxyURL, proxyFP, fedRAMP, p)
	snap.PinUserAgentVersion = pinVer
	newHash, oldHash := tokenShortHash(newTok), tokenShortHash(oldAccessToken)
	newPHash := personaTelemetryHash(p)
	cleanPlan := strings.ToLower(strings.TrimSpace(planType))

	var st ClientState
	if len(rawSt) > 0 {
		_ = json.Unmarshal(rawSt, &st)
	}
	snap.RebindGeneration = st.RebindGeneration
	tokenChanged := (hasAuth && prevAuth.AccessToken != "" && prevAuth.AccessToken != newTok) ||
		(oldHash != "" && oldHash != newHash)
	nowMs := max(a.store.NowMs(), 1)
	accepted, personaRotated := false, false
	mergedSt, okSt := a.MutateClientState(ctx, accountID, simstate.BroadcastEventClientStateSync, func(cur *ClientState, _ bool) bool {
		accepted, personaRotated = false, false
		if slices.Contains(cur.RetiredTokenHashes, newHash) ||
			isJWTStrictlyOlder(snap.IssuedAtSec, snap.ExpiresAtSec, cur.LastTokenIssuedAtSec, cur.LastTokenExpiresAtSec) {
			return false
		}
		changed := false
		if newPHash != "" && cur.PersonaHash != "" && cur.PersonaHash != newPHash {
			cur.resetProcessResidency()
			cur.BootedAtMs = nowMs
			cur.PersonaHash, personaRotated, changed = newPHash, true, true
		}
		if cleanPlan != "" && cur.PlanType != cleanPlan {
			cur.PlanType, changed = cleanPlan, true
		}
		for _, rh := range []string{oldHash, cur.LastTokenHash} {
			if rh != "" && rh != newHash && !slices.Contains(cur.RetiredTokenHashes, rh) {
				cur.RetiredTokenHashes = appendRetiredTokenHash(cur.RetiredTokenHashes, rh)
				changed = true
			}
		}
		if cur.LastTokenHash != newHash || cur.TokenGeneration == 0 {
			if cur.LastTokenHash != "" && cur.LastTokenHash != newHash {
				tokenChanged = true
			}
			cur.TokenGeneration++
			cur.LastTokenHash = newHash
			cur.LastTokenIssuedAtSec, cur.LastTokenExpiresAtSec = snap.IssuedAtSec, snap.ExpiresAtSec
			changed = true
		}
		snap.RebindGeneration, snap.TokenGeneration, accepted = cur.RebindGeneration, cur.TokenGeneration, true
		return changed
	})
	if okSt || mergedSt.TokenGeneration > 0 || mergedSt.RebindGeneration > 0 {
		st = mergedSt
		snap.RebindGeneration = max(snap.RebindGeneration, st.RebindGeneration)
		snap.TokenGeneration = cmp.Or(snap.TokenGeneration, st.TokenGeneration)
	}
	if okSt && personaRotated {
		kStatsig := KeyStatsigState(accountID)
		_ = a.store.DeleteNow(ctx, kStatsig)
		a.store.PublishState(ctx, simstate.BroadcastEventClientStateSync, accountID, kStatsig, nil, 0, 0)
	}
	if !accepted && slices.Contains(st.RetiredTokenHashes, newHash) {
		return
	}
	if hasAuth || st.LastActiveMs > 0 || hasOwner {
		adopted := a.SaveClientAuth(ctx, accountID, snap, &st, a.store.NowMs())
		a.owners.UpdateHeldOwnerAuth(accountID, adopted)
		if tokenChanged && adopted.AccessToken == newTok {
			a.owners.clearPendingStatsigBackoffAndNudge(ctx, accountID)
		}
	}
}
