package bgtelemetry

import (
	"cmp"
	"context"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
)

// PrepareRequest resolves runtime state via simstate.Manager, activates background telemetry
// asynchronously off the request TTFT path ([P1] F-06), and performs a bounded (<=800ms, fail-open)
// cold-boot cookie warmup wait when no cached __cf_bm cookie is present yet.
func (s *Service) PrepareRequest(ctx context.Context, in PrepareInput) (PrepareOutput, error) {
	if !s.IsTelemetryEnabled() {
		in.TelemetryEnabled = false
	}
	preRotated := s.maybePreRotatePersonaBeforePrepare(ctx, in)
	stateOut, err := s.stateMgr.PrepareTurnState(ctx, in.PrepareInput)
	out := PrepareOutput{PrepareOutput: stateOut, personaPreRotated: preRotated}
	if err != nil {
		return out, err
	}
	warmupLatch := s.maybePrepareColdBootWarmupLatch(in, &out)
	s.RecordDispatchedTurn(ctx, in, &out)
	if warmupLatch != nil {
		s.awaitColdBootCookieWarmup(ctx, in, &out, warmupLatch)
	}
	return out, nil
}

// RecordDispatchedTurn records per-turn telemetry context and wakes the background owner
// worker asynchronously with ZERO synchronous lock RPCs ([P1] F-06).
func (s *Service) RecordDispatchedTurn(ctx context.Context, in PrepareInput, out *PrepareOutput) {
	isTest := isTestRequestKind(in.RequestKind)
	if out == nil || in.AccountID <= 0 || in.Ephemeral || (isTest && (!s.IsTelemetryEnabled() || !in.TelemetryEnabled)) {
		return
	}
	now := s.store.Now()
	nowMs := now.UnixMilli()
	p := resolveTelemetryPersona(in.UserAgent, in.Originator, s.officialVersion, in.PinUserAgentVersion)
	p.ProxyURL = strings.TrimSpace(in.ProxyURL)
	proxyFP := codexprim.ProxyFingerprint(in.ProxyURL)
	installID := cmp.Or(strings.TrimSpace(in.InstallationID), codexprim.AccountInstallationID(in.AccountID))
	authSnap := newAccountAuthSnapshot(in.AccessToken, in.ChatGPTAccountID, installID, in.ProxyURL, proxyFP, in.FedRAMP, p)
	authSnap.PinUserAgentVersion = in.PinUserAgentVersion
	s.auth.stampPrefetchedRebindGen(&authSnap, in.AccountID, out.PrefetchedClientState)

	pm := out.Meta
	if isTest {
		pm.AuxHelper = true
	}
	var rec *activeTurnRecord
	if in.AccountID > 0 && pm.FinalThreadID != "" {
		recLogical := pm.LogicalThreadID
		if pm.AuxHelper {
			recLogical = pm.FinalThreadID
		} else if in.ReplaceActiveTurn && strings.TrimSpace(in.LogicalThreadID) != "" {
			recLogical = strings.TrimSpace(in.LogicalThreadID)
		}
		preStripped := 0
		if out.ReasoningCacheChecked && len(in.PresentReasoningEncHashes) > len(out.ReasoningIDsByEncHash) {
			preStripped = len(in.PresentReasoningEncHashes) - len(out.ReasoningIDsByEncHash)
		}
		retryBump := s.turns.OnTurnAttemptDispatched(in.AccountID, pm.FinalThreadID, pm.FinalTurnID, nowMs)
		parentTurnID := out.PoolDecision.ParentTurnID
		parentThrID := out.PoolDecision.ParentThreadID
		if pm.EffectiveIsSubagent {
			parentTurnID = cmp.Or(parentTurnID, strings.TrimSpace(in.ParentTurnID))
			parentThrID = cmp.Or(parentThrID, strings.TrimSpace(in.ParentThreadID))
		}
		rec = &activeTurnRecord{
			AccountID: in.AccountID, LogicalThreadID: recLogical,
			FinalThreadID: pm.FinalThreadID, SessionID: pm.FinalSessionID,
			TurnID: pm.FinalTurnID, WSPendingKey: strings.TrimSpace(in.WSPendingKey),
			RootTurnID:   out.PoolDecision.RootTurnID,
			ParentTurnID: parentTurnID, ParentThreadID: parentThrID,
			Model: strings.TrimSpace(in.Model), MultiAgentVersion: pm.MultiAgentVersion,
			ServiceTier: strings.TrimSpace(in.ServiceTier), Effort: strings.TrimSpace(in.ReasoningEffort),
			Summary: strings.TrimSpace(in.ReasoningSummary), ThreadSource: pm.EffectiveThreadSource,
			RequestKind: pm.EffectiveRequestKind, AuxHelper: pm.AuxHelper,
			Subagent: pm.EffectiveSubagent, MultiAgentTurnKind: pm.MultiAgentTurnKind,
			IsSubagent: pm.EffectiveIsSubagent, SubagentDepth: pm.SubagentDepth,
			IsPrewarm: in.IsPrewarm, IsFirstTurn: pm.IsFirstTurn,
			TelemetryEnabled: s.IsTelemetryEnabled() && in.TelemetryEnabled && !in.Ephemeral,
			CallerScope:      strings.TrimSpace(in.CallerScope),
			WireAccessToken:  authSnap.AccessToken, CreatedAtMs: nowMs,
			activeTurnWireState: activeTurnWireState{
				SamplingRetryCount:   retryBump,
				synthesizedClient:    in.SynthesizedThreadUUID && in.SynthesizedTurnUUID,
				wsHasPrevResp:        strings.TrimSpace(in.PreviousResponseID) != "",
				wsAfterPrewarm:       out.LookupPrevTurn != nil && out.LookupPrevTurn.IsPrewarm,
				preStrippedReasoning: preStripped,
			},
		}
		if rec.TelemetryEnabled {
			rec.Auth = authSnap
		}
		s.turns.StoreWithMode(rec, in.ReplaceActiveTurn)
	}
	if s.IsTelemetryEnabled() && in.TelemetryEnabled && !in.Ephemeral && in.AccountID > 0 && authSnap.AccessToken != "" && !s.shuttingDown.Load() {
		out.Meta = pm
		s.auth.ActivateRequestTelemetry(ctx, in, out, authSnap, rec, now)
	}
}

// TouchAccountOnRequest activates or refreshes an account's background client telemetry
// asynchronously without calling TryAcquireLock on the request thread ([P1] F-06 & [P1] F-09).
func (s *Service) TouchAccountOnRequest(
	ctx context.Context, accountID int64,
	accessToken, chatGPTAccountID, installationID, planType, proxyURL, userAgent, originator string,
	fedRAMP, pinVersion, isWSFrozenCont bool,
) string {
	if accountID <= 0 || strings.TrimSpace(accessToken) == "" || s.shuttingDown.Load() || !s.IsTelemetryEnabled() {
		return strings.ToLower(strings.TrimSpace(planType))
	}
	in := PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: accountID,
			PrepareTurnContext: simstate.PrepareTurnContext{
				ProxyURL:         proxyURL,
				TelemetryEnabled: true,
				WebSocket:        isWSFrozenCont,
			},
		},
		TurnAuthInput: TurnAuthInput{
			AccessToken:         accessToken,
			ChatGPTAccountID:    chatGPTAccountID,
			InstallationID:      installationID,
			PlanType:            planType,
			FedRAMP:             fedRAMP,
			UserAgent:           userAgent,
			Originator:          originator,
			PinUserAgentVersion: pinVersion,
		},
	}
	if isWSFrozenCont {
		in.PreviousResponseID = "ws_frozen_cont"
	}
	out := PrepareOutput{PrepareOutput: simstate.PrepareOutput{Meta: simstate.PreparedMeta{AuxHelper: true}}}
	p := resolveTelemetryPersona(userAgent, originator, s.officialVersion, pinVersion)
	p.ProxyURL = strings.TrimSpace(proxyURL)
	proxyFP := codexprim.ProxyFingerprint(proxyURL)
	instID := cmp.Or(strings.TrimSpace(installationID), codexprim.AccountInstallationID(accountID))
	authSnap := newAccountAuthSnapshot(accessToken, chatGPTAccountID, instID, proxyURL, proxyFP, fedRAMP, p)
	authSnap.PinUserAgentVersion = pinVersion
	s.auth.ActivateRequestTelemetry(ctx, in, &out, authSnap, nil, s.store.Now())
	return out.PlanType
}
