package clientsim

import (
	"cmp"
	"slices"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/account"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/bgtelemetry"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/wiredisguise"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

func hasExplicitClientSessionAnchor(env wiredisguise.InboundEnvelope) bool {
	if env.ClientThr != "" || env.ClientSess != "" || env.ClientPCK != "" {
		return true
	}
	return strings.HasPrefix(env.ExternalSessKey, "cc_sess:") ||
		strings.HasPrefix(env.ExternalSessKey, "cc_sub:") ||
		strings.HasPrefix(env.ExternalSessKey, "ext_conv:")
}

func buildPrepareInput(
	req UpstreamInput,
	accountID int64,
	callerScope string,
	settings *persona.Settings,
	agent persona.Agent,
	env wiredisguise.InboundEnvelope,
	ids wiredisguise.TurnIdentity,
	logicalThr, wsPendingKey, targetURL string,
	telemetryOn, forceSalted bool,
	nowMs int64,
) bgtelemetry.PrepareInput {
	sSize, sTTL := settings.SessionPoolValues()
	tSize, tTTL := settings.TurnPoolValues()
	rawClientThr, hasRawClientThrV7 := wiredisguise.CanonicalUUIDv7At(ids.RawClientThreadID, nowMs)
	if !hasRawClientThrV7 {
		rawClientThr = ""
	}
	_, hasRawClientTurnV7 := wiredisguise.CanonicalTurnUUIDv7At(env.ClientTurn, nowMs)
	threadOnlyPrev := env.WebSocket && env.HasActiveUserTurn && !env.IsToolContinuation && env.PreviousResponseID != ""
	isSlotProbe := env.IsProbe || req.IsolateProbeSlot

	return bgtelemetry.PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID:             accountID,
			IsProbe:               isSlotProbe,
			SessionPoolSize:       sSize,
			TurnPoolSize:          tSize,
			TurnTTLMinutes:        tTTL,
			SynthesizedThreadUUID: !hasRawClientThrV7,
			SynthesizedTurnUUID:   !hasRawClientTurnV7,
			ExplicitSessionAnchor: hasExplicitClientSessionAnchor(env),
			PreferBorrow:          !isSlotProbe && env.PreferBorrow,
			LogicalThreadID:       logicalThr,
			ClientOwnerKey:        env.ClientOwnerKey,
			RawClientThreadUUID:   rawClientThr,
			RawClientParentUUID:   wiredisguise.ScopeOwnerKey(env.RawClientParentUUID, ids.UserID, ids.ApiKeyID),
			RawClientForkedUUID:   wiredisguise.ScopeOwnerKey(env.RawClientForkedUUID, ids.UserID, ids.ApiKeyID),
			RawClientTurnID:       env.ClientTurn,
			TurnID:                ids.TurnID,
			RootTurnID:            ids.SaltedRootTurn,
			ParentThreadID:        ids.SaltedParentThread,
			ParentTurnID:          ids.SaltedParentTurn,
			ActiveTurnAnchor:      env.ActiveTurnSeed,
			IsToolContinuation:    env.IsToolContinuation,
			IsSubagent:            ids.Subagent != "" || ids.SaltedParentThread != "" || ids.SaltedParentTurn != "",
			WindowNumber:          ids.WindowNumber,
			RequestKind:           env.RequestKind,
			ThreadSource:          env.ThreadSource,
			PrepareTurnContext: simstate.PrepareTurnContext{
				ProxyURL:                    FormatAccountProxyURL(req.Account),
				TelemetryEnabled:            telemetryOn,
				SessionTTLMinutes:           sTTL,
				ThreadOnlyPrev:              threadOnlyPrev,
				LogicalSessionID:            cmp.Or(ids.HeaderSessionID, ids.SessionID),
				IsPrewarm:                   env.IsPrewarm,
				WebSocket:                   env.WebSocket,
				WSPendingKey:                wsPendingKey,
				HistoryInit:                 env.HistoryInit,
				ToolOutputs:                 env.ToolOutputs,
				PreviousResponseID:          wsOnlyString(env.WebSocket, env.PreviousResponseID),
				Model:                       env.Model,
				ReasoningEffort:             env.ReasoningEffort,
				ReasoningSummary:            env.ReasoningSummary,
				ServiceTier:                 env.ServiceTier,
				Subagent:                    ids.Subagent,
				HasHistory:                  env.HasHistory,
				UserTurnDigests:             env.UserTurnDigests,
				PresentReasoningEncHashes:   env.PresentReasoningEncHashes,
				ClientPredecessorRespIDs:    env.ClientPredecessorRespIDs,
				HasClientPredecessorRespIDs: env.HasClientPredecessorRespIDs,
				RawGuardianParentRespID:     env.RawGuardianParentRespID,
				TargetURL:                   targetURL,
				ExistingCookie:              "",
				ForceSalted:                 forceSalted,
				OwnerPrechecked:             true,
				CallerScope:                 callerScope,
			},
		},
		TurnAuthInput:     buildTurnAuthInput(req.Account, req.Credentials, agent, ids.InstallationID),
		ReplaceActiveTurn: req.ReplaceActiveTurn,
	}
}

func buildTurnAuthInput(acc *pluginv1.Account, creds account.Credentials, agent persona.Agent, installID string) bgtelemetry.TurnAuthInput {
	acctClaim, plan := resolveClaimsWithJWTFallback(creds)
	var acctType string
	if acc != nil {
		acctType = acc.GetType()
	}
	return bgtelemetry.TurnAuthInput{
		AccountType:         acctType,
		AccessToken:         creds.AccessToken,
		ChatGPTAccountID:    acctClaim,
		InstallationID:      installID,
		PlanType:            plan,
		FedRAMP:             account.IsFedRAMP(creds.IDToken),
		UserAgent:           agent.UserAgent,
		Originator:          agent.Originator,
		PinUserAgentVersion: creds.PinUserAgentVersion,
	}
}

func buildHeaderAuth(creds account.Credentials, routingOverride string) wiredisguise.HeaderAuthInput {
	acctClaim, _ := resolveClaimsWithJWTFallback(creds)
	return wiredisguise.HeaderAuthInput{
		AccessToken:            creds.AccessToken,
		ChatGPTAccountID:       acctClaim,
		IsFedRAMP:              account.IsFedRAMP(creds.IDToken),
		AccountRoutingOverride: routingOverride,
	}
}

func newDisguisedUpstream(method, targetURL string, headers map[string]string, body []byte, model string) *pluginsdk.Upstream {
	u := pluginsdk.NewUpstream(method, targetURL)
	u.HeaderMap(headers)
	for _, name := range wiredisguise.PassHeaders {
		if headers[name] == "" {
			u.RemoveHeader(name)
		}
	}
	return u.Body(body).Model(model)
}

func resolveClaimsWithJWTFallback(c account.Credentials) (chatGPTAccountID, planType string) {
	acctClaim := strings.TrimSpace(c.ChatGPTAccountID)
	plan := codexprim.NormalizePlanType(c.PlanType)
	if acctClaim == "" || plan == "" {
		parsed := account.ParseJWTIdentity(c.IDToken, c.AccessToken)
		acctClaim = cmp.Or(acctClaim, parsed.AccountID)
		plan = cmp.Or(plan, parsed.PlanType)
	}
	return acctClaim, plan
}

func accountUpdateInvalidatesAuth(changed []string) bool {
	return slices.ContainsFunc(changed, func(f string) bool {
		switch f {
		case "credentials", "proxy_id", "proxy_url", "schedulable", "settings", "status":
			return true
		}
		return strings.HasPrefix(f, "proxy.")
	})
}

func syncDispatchedTurnFields(
	svc *bgtelemetry.Service,
	accountID int64,
	isSlotProbe bool,
	env wiredisguise.InboundEnvelope,
	ids wiredisguise.TurnIdentity,
	info wiredisguise.BodyInfo,
	prepMeta simstate.PreparedMeta,
) {
	syncReqKind := cmp.Or(info.RequestKind, prepMeta.EffectiveRequestKind)
	if prepMeta.AuxHelper && prepMeta.EffectiveRequestKind != "" {
		syncReqKind = prepMeta.EffectiveRequestKind
	}
	if isSlotProbe {
		syncReqKind = "probe"
	}
	autoReview := info.AutoReviewEnabled
	svc.SyncActiveTurnWire(bgtelemetry.SyncActiveTurnWireInput{
		AccountID:            accountID,
		LogicalThreadID:      cmp.Or(ids.LogicalThreadID, ids.ThreadID),
		FinalThreadID:        ids.ThreadID,
		FinalTurnID:          ids.TurnID,
		Model:                info.Model,
		ServiceTier:          info.ServiceTier,
		Effort:               info.ReasoningEffort,
		Summary:              info.ReasoningSummary,
		RequestKind:          syncReqKind,
		AuxHelper:            prepMeta.AuxHelper,
		IncrementalTools:     info.ResponsesLite,
		NumInputImages:       max(info.NumInputImages, env.NumInputImages),
		WorkspaceKind:        info.WorkspaceKind,
		ApprovalPolicy:       info.ApprovalPolicy,
		SandboxMode:          info.SandboxMode,
		SandboxNetworkAccess: info.SandboxNetworkAccess,
		AutoReviewEnabled:    &autoReview,
		HistoryInit:          info.HistoryInit,
		ForkedFromThreadID:   info.ForkedFromThreadID,
		ToolExposures:        info.ToolExposures,
	})
}
