package bgtelemetry

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
)

func isPreRotateTokenStale(rawToken string, st ClientState) bool {
	tok := strings.TrimSpace(rawToken)
	if tok == "" {
		return false
	}
	h := tokenShortHash(tok)
	iat, exp := parseJWTClaims(tok)
	return (h != "" && slices.Contains(st.RetiredTokenHashes, h)) ||
		isJWTStrictlyOlder(iat, exp, st.LastTokenIssuedAtSec, st.LastTokenExpiresAtSec)
}

// maybePreRotatePersonaBeforePrepare detects an OS/client PersonaHash change BEFORE reading cookies
// or allocating session slots so legacy accounts upgrading from MacOS Desktop to Linux CLI never send
// old cross-OS __cf_bm cookies or reuse old Desktop thread_id slots while preserving cli:enc.
func (s *Service) maybePreRotatePersonaBeforePrepare(ctx context.Context, in PrepareInput) bool {
	if in.Ephemeral || in.AccountID <= 0 || s.shuttingDown.Load() {
		return false
	}
	if strings.TrimSpace(in.UserAgent) == "" && strings.TrimSpace(in.Originator) == "" {
		return false
	}
	p := resolveTelemetryPersona(in.UserAgent, in.Originator, s.officialVersion, in.PinUserAgentVersion)
	p.ProxyURL = strings.TrimSpace(in.ProxyURL)
	newHash := personaTelemetryHash(p)
	if newHash == "" {
		return false
	}

	kState := simstate.KeyClientState(in.AccountID)
	rawSt, ok := s.store.PeekL1(kState)
	if !ok || len(rawSt) == 0 {
		rawSt, ok = s.store.GetFresh(ctx, kState, simstate.TTLClientState)
	}
	if !ok || len(rawSt) == 0 {
		return false
	}
	var st ClientState
	if json.Unmarshal(rawSt, &st) != nil || st.PersonaHash == "" || st.PersonaHash == newHash {
		return false
	}
	if in.WebSocket && strings.TrimSpace(in.PreviousResponseID) != "" && st.BootedAtMs > 0 {
		return false
	}
	if isPreRotateTokenStale(in.AccessToken, st) {
		return false
	}

	var oldPersona persona.Persona
	if op, okOp := s.owners.OwnerPersonaSnapshot(in.AccountID); okOp && op.UserAgent != "" {
		oldPersona = op
	} else if prevAuth, okAuth := s.auth.LoadFreshClientAuth(ctx, in.AccountID); okAuth && prevAuth.Persona.UserAgent != "" {
		oldPersona = prevAuth.Persona
	}

	nowMs := max(s.store.NowMs(), 1)
	rotated := false
	_, applied := s.auth.MutateClientState(ctx, in.AccountID, simstate.BroadcastEventClientStateSync, func(cur *ClientState, exists bool) bool {
		rotated = false
		if !exists || cur.PersonaHash == "" || cur.PersonaHash == newHash || isPreRotateTokenStale(in.AccessToken, *cur) {
			return false
		}
		if cur.PendingFlushPersona == nil && oldPersona.UserAgent != "" {
			cp := oldPersona.WithSanitizedProxyFP()
			cur.PendingFlushPersona = &cp
		}
		prevBoot := cur.BootedAtMs
		cur.resetProcessResidency()
		cur.BootedAtMs = max(nowMs, prevBoot+1)
		cur.PersonaHash = newHash
		rotated = true
		return true
	})
	if !applied || !rotated {
		return false
	}

	kStatsig := KeyStatsigState(in.AccountID)
	_ = s.store.DeleteNow(ctx, kStatsig)
	s.store.PublishState(ctx, simstate.BroadcastEventClientStateSync, in.AccountID, kStatsig, nil, 0, 0)
	s.owners.resetWarmupLatch(in.AccountID)
	s.turns.PurgeAccount(in.AccountID)
	s.stateMgr.PurgeAccountPersonaSessionState(ctx, in.AccountID)
	return true
}

func (a *AuthSync) HandlePersonaRotation(ctx context.Context, accountID int64, oldPersona, newPersona persona.Persona, cliState *ClientState) {
	a.handlePersonaRotationWithMode(ctx, accountID, oldPersona, newPersona, cliState, false)
}

func (a *AuthSync) handlePersonaRotationWithMode(
	ctx context.Context, accountID int64, oldPersona, newPersona persona.Persona, cliState *ClientState, skipSessionPurge bool,
) {
	nowMs := max(a.store.NowMs(), 1)
	newHash := personaTelemetryHash(newPersona)
	merged, ok := a.MutateClientState(ctx, accountID, simstate.BroadcastEventClientStateSync, func(cur *ClientState, _ bool) bool {
		changed := false
		if cur.PendingFlushPersona == nil && oldPersona.UserAgent != "" {
			cp := oldPersona.WithSanitizedProxyFP()
			cur.PendingFlushPersona, changed = &cp, true
		}
		if !skipSessionPurge || cur.PersonaHash != newHash {
			cur.resetProcessResidency()
			cur.BootedAtMs, cur.PersonaHash, changed = nowMs, newHash, true
		}
		return changed
	})
	if ok && cliState != nil {
		*cliState = merged
	}
	_ = a.store.DeleteNow(ctx, KeyStatsigState(accountID))
	if !skipSessionPurge {
		a.owners.resetWarmupLatch(accountID)
		if a.turns != nil {
			a.turns.PurgeAccount(accountID)
		}
		if a.owners != nil && a.owners.stateMgr != nil {
			a.owners.stateMgr.PurgeAccountPersonaSessionState(ctx, accountID)
		}
	}
	a.owners.NudgeReboot(accountID)
	a.sender.EnqueueControl(func(cctx context.Context) {
		_ = a.shards.FlushLocalShardsAndDirty(cctx)
		a.owners.Nudge(accountID)
	})
}
