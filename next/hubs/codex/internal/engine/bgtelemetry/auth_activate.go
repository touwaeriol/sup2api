package bgtelemetry

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
)

func (a *AuthSync) hasLiveWSLease(ctx context.Context, accountID, nowMs int64) bool {
	return a.owners != nil && a.owners.stateMgr != nil && a.owners.stateMgr.HasAnyLiveWSLease(ctx, accountID, nowMs)
}

func (a *AuthSync) isResidencyExpired(ctx context.Context, accountID int64, st ClientState, nowMs int64) bool {
	return st.ProcessResidentUntilMs > 0 && nowMs >= st.ProcessResidentUntilMs && !a.hasLiveWSLease(ctx, accountID, nowMs)
}

func (a *AuthSync) canSkipTouchL1(ctx context.Context, accountID int64, rawL1 []byte, nowMs int64) bool {
	var st ClientState
	if json.Unmarshal(rawL1, &st) != nil || st.ProcessResidentUntilMs <= 0 {
		return false
	}
	if a.isResidencyExpired(ctx, accountID, st, nowMs) {
		return false
	}
	return st.BootedAtMs == 0 || (st.LastActiveMs > 0 && nowMs-st.LastActiveMs < ActiveWriteStepMs)
}

func (a *AuthSync) TouchClientLastActive(ctx context.Context, accountID, nowMs int64) {
	if accountID <= 0 || a.shuttingDown.Load() {
		return
	}
	kState := simstate.KeyClientState(accountID)
	rawL1, hasL1 := a.store.PeekL1(kState)
	if hasL1 && len(rawL1) > 0 && a.canSkipTouchL1(ctx, accountID, rawL1, nowMs) {
		return
	}
	residencyReset := false
	var oldFlushPer persona.Persona
	if p, ok := a.owners.OwnerPersonaSnapshot(accountID); ok && p.UserAgent != "" {
		oldFlushPer = p
	}
	_, updated := a.mutateClientStateWithInitial(ctx, accountID, simstate.BroadcastEventClientStateSync, hasL1 && len(rawL1) > 0, rawL1, func(st *ClientState, exists bool) bool {
		if !exists {
			return false
		}
		prevBoot := st.BootedAtMs
		hadStarted := st.ProcessStartRecorded || prevBoot > 0
		expired := a.isResidencyExpired(ctx, accountID, *st, nowMs) && st.expireProcessResidencyIfDue(nowMs)
		if !expired && st.ProcessResidentUntilMs > 0 && (st.BootedAtMs == 0 || (st.LastActiveMs > 0 && nowMs-st.LastActiveMs < ActiveWriteStepMs)) {
			return false
		}
		if expired {
			residencyReset = true
			if hadStarted && st.PendingFlushPersona == nil && oldFlushPer.UserAgent != "" {
				cp := oldFlushPer.WithSanitizedProxyFP()
				st.PendingFlushPersona = &cp
			}
			st.BootedAtMs = max(nowMs, prevBoot+1)
		} else if st.BootedAtMs == 0 {
			st.BootedAtMs = nowMs
		}
		st.LastActiveMs = nowMs
		if st.ProcessResidentUntilMs <= 0 {
			st.ProcessResidentUntilMs = nowMs + residencyDurationWithJitter(accountID, nowMs)
		}
		return true
	})
	if updated {
		if residencyReset {
			_ = a.store.DeleteNow(ctx, KeyStatsigState(accountID))
			a.owners.resetWarmupLatch(accountID)
		}
		a.TouchClientAuthTTL(ctx, accountID)
	}
}

func (a *AuthSync) ActivateRequestTelemetry(
	ctx context.Context,
	in PrepareInput,
	out *PrepareOutput,
	authSnap accountAuthSnapshot,
	rec *activeTurnRecord,
	now time.Time,
) {
	a.ensureStarted()
	nowMs := now.UnixMilli()

	var cliState ClientState
	rawState := out.PrefetchedClientState
	if len(rawState) == 0 {
		rawState, _ = a.store.PeekL1(simstate.KeyClientState(in.AccountID))
	}
	if len(rawState) > 0 {
		_ = json.Unmarshal(rawState, &cliState)
	}
	authSnap.RebindGeneration = max(authSnap.RebindGeneration, cliState.RebindGeneration)
	inPlan := strings.ToLower(strings.TrimSpace(in.PlanType))
	if cliState.PlanType == "" && inPlan != "" {
		cliState.PlanType = inPlan
	}
	out.PlanType = cliState.PlanType

	isWSFrozenCont := in.WebSocket && (strings.TrimSpace(in.PreviousResponseID) != "" || out.LookupPrevTurn != nil) && cliState.BootedAtMs > 0
	if out.Meta.SupersededPending != nil && a.IsOutboundIdentityStale(ctx, in.AccountID, authSnap) {
		out.Meta.SupersededPending = nil
	}
	var effAuth accountAuthSnapshot
	if isWSFrozenCont {
		effAuth = a.activateFrozenWSContinuation(ctx, in.AccountID, authSnap, &cliState, out, rec, nowMs)
	} else {
		effAuth = a.activateFreshRequestAuth(ctx, in, out, rawState, inPlan, authSnap, &cliState, rec, nowMs)
	}

	if !out.Meta.AuxHelper && out.Meta.SupersededPending != nil && effAuth.AccessToken != "" {
		a.EmitSupersededPendingTurn(in.AccountID, out.Meta.FinalThreadID, out.Meta.SupersededPending, effAuth, nowMs)
	}
	a.recordActivationStartMetrics(in, out, authSnap.Persona, now)
}

// activateFrozenWSContinuation enforces [P1] F-09:
// On subsequent frames of an already-open WebSocket carrying handshake-frozen pacct
// (UserAgent/Originator/ProxyURL), NEVER overwrite cli:auth and NEVER trigger HandlePersonaRotation!
// Only adopt a newer live token for turn analytics, touch LastActiveMs / cli:auth TTL, and wake owner.
func (a *AuthSync) activateFrozenWSContinuation(
	ctx context.Context,
	accountID int64,
	authSnap accountAuthSnapshot,
	cliState *ClientState,
	out *PrepareOutput,
	rec *activeTurnRecord,
	nowMs int64,
) accountAuthSnapshot {
	effAuth := authSnap
	curHash := tokenShortHash(authSnap.AccessToken)
	isStale := (curHash != "" && slices.Contains(cliState.RetiredTokenHashes, curHash)) ||
		isJWTStrictlyOlder(authSnap.IssuedAtSec, authSnap.ExpiresAtSec, cliState.LastTokenIssuedAtSec, cliState.LastTokenExpiresAtSec)

	var cand accountAuthSnapshot
	var hasCand bool
	if ownerAuth, ok := a.owners.OwnerAuthSnapshot(accountID); ok && ownerAuth.AccessToken != "" {
		cand, hasCand = ownerAuth, true
	} else if freshAuth, ok := a.LoadFreshClientAuth(ctx, accountID); ok && freshAuth.AccessToken != "" {
		cand, hasCand = freshAuth, true
	}
	if hasCand && cand.RebindGeneration == cliState.RebindGeneration && !hasOutboundIdentityMismatch(authSnap, cand) && (isStale || !isTokenSnapshotOlder(cand, authSnap)) {
		effAuth = cand
	}

	if cliState.LastActiveMs == 0 || nowMs-cliState.LastActiveMs >= ActiveWriteStepMs {
		rawSt := out.PrefetchedClientState
		updatedSt, applied := a.mutateClientStateWithInitial(ctx, accountID, simstate.BroadcastEventClientStateSync, len(rawSt) > 0, rawSt, func(st *ClientState, exists bool) bool {
			if !exists || (st.LastActiveMs > 0 && nowMs-st.LastActiveMs < ActiveWriteStepMs) {
				return false
			}
			st.LastActiveMs = nowMs
			if st.ProcessResidentUntilMs <= 0 {
				st.ProcessResidentUntilMs = nowMs + residencyDurationWithJitter(accountID, nowMs)
			}
			return true
		})
		if applied {
			*cliState = updatedSt
			out.PlanType = cmp.Or(cliState.PlanType, out.PlanType)
			a.TouchClientAuthTTL(ctx, accountID)
		}
	}
	effAuth.RebindGeneration = cliState.RebindGeneration
	a.turns.UpdateAuth(rec, effAuth)
	a.owners.WakeOrUpdate(accountID, accountAuthSnapshot{}, *cliState, true)
	return effAuth
}

func (a *AuthSync) activateFreshRequestAuth(
	ctx context.Context,
	in PrepareInput,
	out *PrepareOutput,
	rawState []byte,
	inPlan string,
	authSnap accountAuthSnapshot,
	cliState *ClientState,
	rec *activeTurnRecord,
	nowMs int64,
) accountAuthSnapshot {
	curTokHash := tokenShortHash(authSnap.AccessToken)
	isStaleTok := (curTokHash != "" && slices.Contains(cliState.RetiredTokenHashes, curTokHash)) ||
		isJWTStrictlyOlder(authSnap.IssuedAtSec, authSnap.ExpiresAtSec, cliState.LastTokenIssuedAtSec, cliState.LastTokenExpiresAtSec)
	hadPlan := len(rawState) > 0 && cliState.PlanType == inPlan
	if !isStaleTok && inPlan != "" && cliState.PlanType != inPlan {
		cliState.PlanType, out.PlanType = inPlan, inPlan
	}

	effAuth := authSnap
	effAuth.RebindGeneration = cliState.RebindGeneration
	if !isStaleTok && effAuth.TokenGeneration == 0 && curTokHash != "" && cliState.LastTokenHash == curTokHash {
		effAuth.TokenGeneration = cliState.TokenGeneration
	}
	if isStaleTok {
		if ownerAuth, ok := a.owners.OwnerAuthSnapshot(in.AccountID); ok && ownerAuth.AccessToken != "" && ownerAuth.RebindGeneration == cliState.RebindGeneration && !hasOutboundIdentityMismatch(authSnap, ownerAuth) {
			effAuth = ownerAuth
		} else if freshAuth, ok := a.LoadFreshClientAuth(ctx, in.AccountID); ok && freshAuth.AccessToken != "" && freshAuth.RebindGeneration == cliState.RebindGeneration && !hasOutboundIdentityMismatch(authSnap, freshAuth) && !isTokenSnapshotOlder(freshAuth, authSnap) {
			effAuth = freshAuth
		}
		if effAuth.AccessToken != authSnap.AccessToken {
			a.turns.UpdateAuth(rec, effAuth)
		}
	}

	pHash := personaTelemetryHash(authSnap.Persona)
	residencyDue := cliState.ProcessResidentUntilMs > 0 && nowMs >= cliState.ProcessResidentUntilMs
	hasLiveWS := residencyDue && a.hasLiveWSLease(ctx, in.AccountID, nowMs)
	residencyExpired := residencyDue && !hasLiveWS
	needStateCAS := cliState.BootedAtMs == 0 || cliState.ProcessResidentUntilMs <= 0 || cliState.LastActiveMs == 0 || nowMs-cliState.LastActiveMs >= ActiveWriteStepMs ||
		residencyExpired || (!isStaleTok && pHash != "" && cliState.PersonaHash != pHash) ||
		(!isStaleTok && curTokHash != "" && cliState.LastTokenHash != curTokHash) ||
		(!isStaleTok && inPlan != "" && !hadPlan)
	stateDirty := false
	residencyReset := false
	if needStateCAS {
		var rejectedByState bool
		updatedSt, applied := a.mutateClientStateWithInitial(ctx, in.AccountID, simstate.BroadcastEventClientStateSync, len(rawState) > 0, rawState, func(st *ClientState, _ bool) bool {
			liveWS := hasLiveWS || (!residencyDue && st.ProcessResidentUntilMs > 0 && nowMs >= st.ProcessResidentUntilMs && a.hasLiveWSLease(ctx, in.AccountID, nowMs))
			return applyRequestClientStateMutation(in.AccountID, st, *cliState, authSnap, &effAuth, curTokHash, pHash, inPlan, isStaleTok, liveWS, nowMs, &rejectedByState, &residencyReset)
		})
		if applied || updatedSt.BootedAtMs != 0 {
			*cliState = updatedSt
			out.PlanType = cmp.Or(cliState.PlanType, out.PlanType)
		}
		stateDirty = applied
		if applied && residencyReset {
			_ = a.store.DeleteNow(ctx, KeyStatsigState(in.AccountID))
			a.owners.resetWarmupLatch(in.AccountID)
		}
		if rejectedByState {
			isStaleTok = true
		}
	}

	if isStaleTok {
		if stateDirty {
			a.TouchClientAuthTTL(ctx, in.AccountID)
		}
		if effAuth.AccessToken == authSnap.AccessToken {
			if freshAuth, ok := a.LoadFreshClientAuth(ctx, in.AccountID); ok && freshAuth.AccessToken != "" && freshAuth.RebindGeneration == cliState.RebindGeneration && !hasOutboundIdentityMismatch(authSnap, freshAuth) && !isTokenSnapshotOlder(freshAuth, authSnap) {
				effAuth = freshAuth
				a.turns.UpdateAuth(rec, effAuth)
			}
		}
		metaOnly := accountAuthSnapshot{InstallationID: authSnap.InstallationID, ProxyURL: authSnap.ProxyURL, ProxyFP: authSnap.ProxyFP, Persona: authSnap.Persona}
		a.owners.WakeOrUpdate(in.AccountID, metaOnly, *cliState, false)
		return effAuth
	}
	effAuth.RebindGeneration = cliState.RebindGeneration
	if a.shouldSaveClientAuth(in.AccountID, effAuth, stateDirty || (out != nil && out.personaPreRotated), nowMs) {
		effAuth = a.saveClientAuthWithMode(ctx, in.AccountID, effAuth, cliState, nowMs, out != nil && out.personaPreRotated)
	}
	a.turns.UpdateAuth(rec, effAuth)
	a.owners.WakeOrUpdate(in.AccountID, effAuth, *cliState, false)
	return effAuth
}

func applyRequestClientStateMutation(
	accountID int64, st *ClientState, base ClientState, authSnap accountAuthSnapshot, effAuth *accountAuthSnapshot,
	curTokHash, pHash, inPlan string, isStaleTok, hasLiveWS bool, nowMs int64, rejectedByState, residencyReset *bool,
) bool {
	*residencyReset = false
	prevBoot := st.BootedAtMs
	hadStarted := st.ProcessStartRecorded || prevBoot > 0
	changed := !hasLiveWS && st.expireProcessResidencyIfDue(nowMs)
	if changed {
		*residencyReset = true
		if hadStarted && st.PendingFlushPersona == nil && authSnap.Persona.UserAgent != "" {
			cp := authSnap.Persona.WithSanitizedProxyFP()
			st.PendingFlushPersona = &cp
		}
		st.BootedAtMs = max(nowMs, prevBoot+1)
	}
	staleInCAS := isStaleTok || (curTokHash != "" && slices.Contains(st.RetiredTokenHashes, curTokHash)) ||
		isJWTStrictlyOlder(authSnap.IssuedAtSec, authSnap.ExpiresAtSec, st.LastTokenIssuedAtSec, st.LastTokenExpiresAtSec)
	if !staleInCAS && pHash != "" && st.PersonaHash != pHash {
		if st.PersonaHash != "" {
			st.resetProcessResidency()
			st.BootedAtMs = max(nowMs, prevBoot+1)
			*residencyReset = true
		}
		st.PersonaHash, changed = pHash, true
	}
	if st.BootedAtMs == 0 {
		st.BootedAtMs, changed = nowMs, true
	}
	if st.LastActiveMs == 0 || nowMs-st.LastActiveMs >= ActiveWriteStepMs {
		st.LastActiveMs, changed = nowMs, true
	}
	if staleInCAS {
		*rejectedByState = true
		if st.PlanType == "" && base.PlanType != "" {
			st.PlanType, changed = base.PlanType, true
		}
		return changed
	}
	if st.ProcessResidentUntilMs <= 0 {
		st.ProcessResidentUntilMs = nowMs + residencyDurationWithJitter(accountID, nowMs)
		changed = true
	}
	if inPlan != "" && st.PlanType != inPlan {
		st.PlanType, changed = inPlan, true
	} else if st.PlanType == "" && base.PlanType != "" {
		st.PlanType, changed = base.PlanType, true
	}
	if curTokHash != "" && st.LastTokenHash != curTokHash {
		if st.LastTokenHash != "" {
			st.RetiredTokenHashes = appendRetiredTokenHash(st.RetiredTokenHashes, st.LastTokenHash)
		}
		st.TokenGeneration++
		st.LastTokenHash = curTokHash
		st.LastTokenIssuedAtSec, st.LastTokenExpiresAtSec = authSnap.IssuedAtSec, authSnap.ExpiresAtSec
		effAuth.TokenGeneration = st.TokenGeneration
		changed = true
	} else if effAuth.TokenGeneration == 0 && st.LastTokenHash == curTokHash {
		effAuth.TokenGeneration = st.TokenGeneration
	}
	effAuth.RebindGeneration = st.RebindGeneration
	return changed
}

func (a *AuthSync) recordActivationStartMetrics(in PrepareInput, out *PrepareOutput, p persona.Persona, now time.Time) {
	pm := out.Meta
	if pm.AuxHelper {
		return
	}
	if pm.EmitMultiAgentStart && pm.MultiAgentTurnKind != "" {
		a.shards.Record(in.AccountID, now, func(sh *OtelMinuteShard) {
			if pm.MultiAgentTurnKind == "initial" {
				sh.RecordMultiAgentSpawned(p, now.UnixNano())
			}
			sh.RecordMultiAgentTurnLifecycle(p, pm.MultiAgentTurnKind, "started", "", "", now.UnixNano())
		})
	}
}
