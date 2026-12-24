package bgtelemetry

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/simstate"
)

func (a *AuthSync) TouchClientLastActive(ctx context.Context, accountID, nowMs int64) {
	if accountID <= 0 || a.shuttingDown.Load() {
		return
	}
	kState := simstate.KeyClientState(accountID)
	rawL1, hasL1 := a.store.PeekL1(kState)
	if hasL1 && len(rawL1) > 0 {
		var st ClientState
		if json.Unmarshal(rawL1, &st) == nil {
			expired := st.ProcessResidentUntilMs > 0 && nowMs >= st.ProcessResidentUntilMs
			if !expired && (st.BootedAtMs == 0 || (st.LastActiveMs > 0 && nowMs-st.LastActiveMs < ActiveWriteStepMs)) {
				return
			}
		}
	}
	_, updated := a.mutateClientStateWithInitial(ctx, accountID, simstate.BroadcastEventClientStateSync, hasL1 && len(rawL1) > 0, rawL1, func(st *ClientState, exists bool) bool {
		if !exists {
			return false
		}
		expired := st.expireProcessResidencyIfDue(nowMs)
		if !expired && (st.BootedAtMs == 0 || (st.LastActiveMs > 0 && nowMs-st.LastActiveMs < ActiveWriteStepMs)) {
			return false
		}
		if st.BootedAtMs == 0 {
			st.BootedAtMs = nowMs
		}
		st.LastActiveMs = nowMs
		st.ProcessResidentUntilMs = nowMs + DefaultProcessResidencyTTL.Milliseconds()
		return true
	})
	if updated {
		a.TouchClientAuthTTL(ctx, accountID)
	}
}

func (a *AuthSync) EmitSupersededPendingTurn(accountID int64, threadID string, agg *simstate.PendingTurnAggregate, auth accountAuthSnapshot, nowMs int64) {
	if agg == nil || a.shuttingDown.Load() {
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

// ActivateRequestTelemetry updates client activity, persists BackendOnly auth when appropriate,
// and wakes the per-account owner loop asynchronously with zero synchronous lock RPCs ([P1] F-06).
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
	inPlan := strings.ToLower(strings.TrimSpace(in.PlanType))
	if cliState.PlanType == "" && inPlan != "" {
		cliState.PlanType = inPlan
	}
	out.PlanType = cliState.PlanType

	isWSFrozenCont := in.WebSocket && (strings.TrimSpace(in.PreviousResponseID) != "" || out.LookupPrevTurn != nil) && cliState.BootedAtMs > 0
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
	if hasCand && (isStale || !isTokenSnapshotOlder(cand, authSnap)) {
		effAuth = cand
	}
	if effAuth.AccessToken != authSnap.AccessToken {
		a.turns.UpdateAuth(rec, effAuth)
	}

	if cliState.LastActiveMs == 0 || nowMs-cliState.LastActiveMs >= ActiveWriteStepMs {
		rawSt := out.PrefetchedClientState
		updatedSt, applied := a.mutateClientStateWithInitial(ctx, accountID, simstate.BroadcastEventClientStateSync, len(rawSt) > 0, rawSt, func(st *ClientState, exists bool) bool {
			if !exists || (st.LastActiveMs > 0 && nowMs-st.LastActiveMs < ActiveWriteStepMs) {
				return false
			}
			st.LastActiveMs = nowMs
			st.ProcessResidentUntilMs = nowMs + DefaultProcessResidencyTTL.Milliseconds()
			return true
		})
		if applied {
			*cliState = updatedSt
			out.PlanType = cmp.Or(cliState.PlanType, out.PlanType)
			a.TouchClientAuthTTL(ctx, accountID)
		}
	}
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
	if !isStaleTok && effAuth.TokenGeneration == 0 && curTokHash != "" && cliState.LastTokenHash == curTokHash {
		effAuth.TokenGeneration = cliState.TokenGeneration
	}
	if isStaleTok {
		if ownerAuth, ok := a.owners.OwnerAuthSnapshot(in.AccountID); ok && ownerAuth.AccessToken != "" {
			effAuth = ownerAuth
		} else if freshAuth, ok := a.LoadFreshClientAuth(ctx, in.AccountID); ok && freshAuth.AccessToken != "" && !isTokenSnapshotOlder(freshAuth, authSnap) {
			effAuth = freshAuth
		}
		if effAuth.AccessToken != authSnap.AccessToken {
			a.turns.UpdateAuth(rec, effAuth)
		}
	}

	pHash := personaTelemetryHash(authSnap.Persona)
	residencyExpired := cliState.ProcessResidentUntilMs > 0 && nowMs >= cliState.ProcessResidentUntilMs
	needStateCAS := cliState.BootedAtMs == 0 || cliState.LastActiveMs == 0 || nowMs-cliState.LastActiveMs >= ActiveWriteStepMs ||
		residencyExpired || (!isStaleTok && pHash != "" && cliState.PersonaHash != pHash) ||
		(!isStaleTok && curTokHash != "" && cliState.LastTokenHash != curTokHash) ||
		(!isStaleTok && inPlan != "" && !hadPlan)
	stateDirty := false
	if needStateCAS {
		var rejectedByState bool
		updatedSt, applied := a.mutateClientStateWithInitial(ctx, in.AccountID, simstate.BroadcastEventClientStateSync, len(rawState) > 0, rawState, func(st *ClientState, _ bool) bool {
			return applyRequestClientStateMutation(st, *cliState, authSnap, &effAuth, curTokHash, pHash, inPlan, isStaleTok, nowMs, &rejectedByState)
		})
		if applied || updatedSt.BootedAtMs != 0 {
			*cliState = updatedSt
			out.PlanType = cmp.Or(cliState.PlanType, out.PlanType)
		}
		stateDirty = applied
		if rejectedByState {
			isStaleTok = true
		}
	}

	if isStaleTok {
		if stateDirty {
			a.TouchClientAuthTTL(ctx, in.AccountID)
		}
		if effAuth.AccessToken == authSnap.AccessToken {
			if freshAuth, ok := a.LoadFreshClientAuth(ctx, in.AccountID); ok && freshAuth.AccessToken != "" && !isTokenSnapshotOlder(freshAuth, authSnap) {
				effAuth = freshAuth
				a.turns.UpdateAuth(rec, effAuth)
			}
		}
		metaOnly := accountAuthSnapshot{InstallationID: authSnap.InstallationID, ProxyURL: authSnap.ProxyURL, ProxyFP: authSnap.ProxyFP, Persona: authSnap.Persona}
		a.owners.WakeOrUpdate(in.AccountID, metaOnly, *cliState, false)
		return effAuth
	}
	if a.shouldSaveClientAuth(in.AccountID, effAuth, stateDirty, nowMs) {
		effAuth = a.SaveClientAuth(ctx, in.AccountID, effAuth, cliState, nowMs)
		a.turns.UpdateAuth(rec, effAuth)
	}
	a.owners.WakeOrUpdate(in.AccountID, effAuth, *cliState, false)
	return effAuth
}

func applyRequestClientStateMutation(
	st *ClientState, base ClientState, authSnap accountAuthSnapshot, effAuth *accountAuthSnapshot,
	curTokHash, pHash, inPlan string, isStaleTok bool, nowMs int64, rejectedByState *bool,
) bool {
	changed := st.expireProcessResidencyIfDue(nowMs)
	staleInCAS := isStaleTok || (curTokHash != "" && slices.Contains(st.RetiredTokenHashes, curTokHash)) ||
		isJWTStrictlyOlder(authSnap.IssuedAtSec, authSnap.ExpiresAtSec, st.LastTokenIssuedAtSec, st.LastTokenExpiresAtSec)
	if !staleInCAS && pHash != "" && st.PersonaHash != pHash {
		if st.PersonaHash != "" {
			st.resetProcessResidency()
			st.BootedAtMs = nowMs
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
	untilMs := nowMs + DefaultProcessResidencyTTL.Milliseconds()
	if st.ProcessResidentUntilMs != untilMs && (changed || untilMs-st.ProcessResidentUntilMs >= ActiveWriteStepMs) {
		st.ProcessResidentUntilMs, changed = untilMs, true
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
	return changed
}

func (a *AuthSync) recordActivationStartMetrics(in PrepareInput, out *PrepareOutput, p persona.Persona, now time.Time) {
	pm := out.Meta
	if pm.AuxHelper {
		return
	}
	if in.WebSocket {
		sessionSource := persona.ResolveOTLPSessionSourceWithDepth(p, pm.EffectiveThreadSource, pm.EffectiveSubagent, out.PoolDecision.ParentThreadID, pm.EffectiveIsSubagent, max(pm.SubagentDepth, 1))
		hasPrev := strings.TrimSpace(in.PreviousResponseID) != ""
		afterPrewarm := out.LookupPrevTurn != nil && out.LookupPrevTurn.IsPrewarm
		a.shards.Record(in.AccountID, now, func(sh *OtelMinuteShard) {
			sh.RecordWebSocketContinuation(p, in.Model, sessionSource, hasPrev, in.IsPrewarm, afterPrewarm, now.UnixNano())
		})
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
