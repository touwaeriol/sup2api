package clientsim

import (
	"bytes"
	"cmp"
	"context"
	"maps"
	"net/http"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/account"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/bgtelemetry"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/wiredisguise"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// UpstreamInput describes an outbound HTTP or WebSocket /responses request to simulate.
type UpstreamInput struct {
	Request             *pluginv1.ExecuteRequest
	Account             *pluginv1.Account
	Credentials         account.Credentials
	AccountID           int64
	ApiKeyID            int64
	ClientProtocol      string
	InboundHeaders      map[string]string
	RawBody             []byte
	TargetURL           string
	UpstreamModel       string
	EmulateClient       bool
	WebSocket           bool
	WSFrameOnly         bool
	IsolateProbeSlot    bool
	ForceSalted         bool
	RestoredLineage     *wiredisguise.LineageOverride
	ReplaceActiveTurn   bool
	OutHandshakeLineage *WSHandshakeLineage
}

// SimulateUpstream shapes one HTTP or WebSocket /responses request in a single
// gjson inspection pass + single jsonedit shaping pass, coordinating session/turn
// pools, cookies, reasoning backfill, and zero-leak PassHeaders tombstones.
func (s *Simulator) SimulateUpstream(ctx context.Context, req UpstreamInput) (*pluginsdk.Upstream, error) {
	nowMs := s.now().UnixMilli()
	settings := s.settings()
	accountID := req.AccountID
	if accountID == 0 && req.Account != nil {
		accountID = req.Account.GetId()
	}
	apiKeyID, clientProto, sessFP, reqID, userID, reqModel := extractRequestMeta(req)
	inboundHeaders, rawBody := resolveInboundHeadersAndBody(req)

	// 1. Parse rawBody ONCE with wiredisguise.InspectInbound.
	env, err := wiredisguise.InspectInbound(rawBody, inboundHeaders, wiredisguise.InspectOptions{
		ClientProtocol:     clientProto,
		SessionFingerprint: sessFP,
		RequestID:          reqID,
		UserID:             userID,
		ApiKeyID:           apiKeyID,
		ModelOverride:      reqModel,
		WebSocket:          req.WebSocket,
		EmulateClient:      req.EmulateClient,
		NowMs:              nowMs,
	})
	if err != nil {
		return nil, err
	}
	agent := req.Credentials.ResolveAgent(settings)
	isSlotProbe := env.IsProbe || req.IsolateProbeSlot
	if isSlotProbe {
		rawBody = injectDefaultEnvContextIfBareProbe(rawBody, agent.UserAgent)
	}
	if (req.ReplaceActiveTurn || (req.WSFrameOnly && env.ClientOwnerKey == "")) && req.RestoredLineage != nil && req.RestoredLineage.Subagent == "" && req.RestoredLineage.ParentThreadID == "" {
		env.PreferBorrow = false
	}

	// 2. Single merged PrecheckRequest for cross-account failover + WS previous_response_id continuation ([P1-4]).
	svc := s.svc.Load()
	active := svc != nil && s.Host() != nil && accountID > 0
	callerScope := simstate.FormatCallerScope(userID, apiKeyID)
	forceSalted, restored, onLocalWS, inboundHeaders := precheckAndSanitizeWS(
		ctx, svc, active, req, accountID, userID, apiKeyID, callerScope, rawBody, inboundHeaders, &env,
	)

	// 3. Derive deterministic base TurnIdentity.
	sb, expSB := wiredisguise.SandboxForUserAgent(agent.UserAgent)
	telemetryOn := settings.EffectiveTelemetryEnabled()
	ids := wiredisguise.DeriveIdentityWithOptions(
		accountID, apiKeyID, req.Credentials.InstallationID, sb,
		telemetryOn, env, nowMs, forceSalted, restored,
	)
	ids.TelemetryDisabled = !telemetryOn
	ids.Originator, ids.ExplicitSandbox = agent.Originator, expSB
	if (req.ReplaceActiveTurn || (req.WSFrameOnly && env.ClientOwnerKey == "")) && req.RestoredLineage != nil {
		ids = applyPinnedHandshakeLineage(ids, *req.RestoredLineage, env.IsPrewarm)
	}

	// 4-5. Resolve distributed pools/cookies/ObsContext and conditionally backfill missing reasoning ([P1-3]).
	targetURL := cmp.Or(strings.TrimSpace(req.TargetURL), s.defaultUpstreamURL(req.WebSocket))
	var cookieHeader, obsHeader, wsMaxConnsOverride, wsPendingKey string
	var prepMeta simstate.PreparedMeta
	if active {
		rawBody, ids, cookieHeader, obsHeader, wsMaxConnsOverride, wsPendingKey, prepMeta = s.prepareAndBackfillUpstream(
			ctx, svc, req, accountID, callerScope, settings, agent, env, ids, rawBody, targetURL, telemetryOn, onLocalWS, forceSalted, nowMs,
		)
	}
	if req.OutHandshakeLineage != nil {
		*req.OutHandshakeLineage = captureWSHandshakeLineage(ids, env.IsPrewarm)
	}

	// 6. Shape body and outbound HTTP/WS headers in a single jsonedit pass.
	var routingOverride string
	if active {
		routingOverride = svc.AccountRoutingOverride(accountID)
	}
	rectifyEnabled := settings.EffectiveEncryptedRectifyEnabled()
	shaped, err := wiredisguise.ShapeRequest(rawBody, env, ids, agent, wiredisguise.ShapeOptions{
		InboundHeaders:           inboundHeaders,
		Auth:                     buildHeaderAuth(req.Credentials, routingOverride),
		CookieHeader:             cookieHeader,
		ObsCtxHeader:             obsHeader,
		WSMaxConns:               settings.EffectiveWSMaxConnections(),
		WSMaxConnsOverride:       wsMaxConnsOverride,
		RectifyEncrypted:         !req.WebSocket && rectifyEnabled,
		EncryptedRectifyDisabled: !rectifyEnabled,
		NowMs:                    nowMs,
	})
	if err != nil {
		if active {
			if wsPendingKey != "" {
				svc.ReleasePendingWSBudget(ctx, accountID, wsPendingKey)
			}
			svc.DiscardAbortedTurn(accountID, prepMeta.LogicalThreadID, prepMeta.FinalThreadID, prepMeta.FinalTurnID)
		}
		return nil, err
	}

	// 7. Sync finalized post-rewrite fields with full AuxHelper isolation ([P1-3]) and build Upstream.
	if active {
		syncDispatchedTurnFields(svc, accountID, isSlotProbe, env, ids, shaped.BodyInfo, prepMeta)
	}
	return buildFinalUpstream(req, shaped, targetURL, clientProto, reqModel), nil
}

func resolveInboundHeadersAndBody(req UpstreamInput) (map[string]string, []byte) {
	inboundHeaders := req.InboundHeaders
	if inboundHeaders == nil && req.Request != nil {
		inboundHeaders = req.Request.GetInboundHeaders()
	}
	rawBody := req.RawBody
	if rawBody == nil && req.Request != nil {
		rawBody = req.Request.GetBody()
	}
	return inboundHeaders, rawBody
}

func precheckAndSanitizeWS(
	ctx context.Context,
	svc *bgtelemetry.Service,
	active bool,
	req UpstreamInput,
	accountID, userID, apiKeyID int64,
	callerScope string,
	rawBody []byte,
	inboundHeaders map[string]string,
	env *wiredisguise.InboundEnvelope,
) (forceSalted bool, restored *wiredisguise.LineageOverride, onLocalWS bool, cleanHeaders map[string]string) {
	forceSalted = req.ForceSalted
	cleanHeaders = inboundHeaders
	if !active {
		return forceSalted, req.RestoredLineage, false, cleanHeaders
	}
	wsPrev := wsOnlyString(req.WebSocket, env.PreviousResponseID)
	if wsPrev != "" {
		onLocalWS = svc.IsResponseOnLocalOpenWS(accountID, wsPrev)
	}
	var prevLin *simstate.ResponseLineage
	var ownerKey, parentKey, forkKey string
	if !env.IsProbe && !req.IsolateProbeSlot {
		ownerKey = wiredisguise.ScopeOwnerKey(cmp.Or(env.ClientOwnerKey, env.RawClientThreadUUID), userID, apiKeyID)
		parentKey = wiredisguise.ScopeOwnerKey(env.RawClientParentUUID, userID, apiKeyID)
		forkKey = wiredisguise.ScopeOwnerKey(env.RawClientForkedUUID, userID, apiKeyID)
	}
	if ownerKey != "" || parentKey != "" || forkKey != "" || wsPrev != "" {
		var failover bool
		failover, prevLin = svc.PrecheckRequestFullScoped(ctx, accountID, callerScope, ownerKey, parentKey, forkKey, wsPrev)
		if failover {
			forceSalted = true
		}
	}
	if wsPrev != "" && (onLocalWS || (prevLin != nil && prevLin.ThreadID != "")) {
		cleanHeaders = wiredisguise.SanitizeStaleWSInboundHeaders(cleanHeaders, true, rawBody, true)
		if env.ClientTurnFromHeaderTM {
			env.ClientTurn, env.ActiveTurnIdx, env.ActiveTurnSeed = "", 0, ""
		}
	}
	if prevLin != nil && prevLin.ThreadID != "" {
		restored = buildRestoredLineage(prevLin, *env)
	} else if req.RestoredLineage != nil {
		restored = req.RestoredLineage
	}
	return forceSalted, restored, onLocalWS, cleanHeaders
}

func (s *Simulator) prepareAndBackfillUpstream(
	ctx context.Context,
	svc *bgtelemetry.Service,
	req UpstreamInput,
	accountID int64,
	callerScope string,
	settings *persona.Settings,
	agent persona.Agent,
	env wiredisguise.InboundEnvelope,
	ids wiredisguise.TurnIdentity,
	rawBody []byte,
	targetURL string,
	telemetryOn, onLocalWS, forceSalted bool,
	nowMs int64,
) ([]byte, wiredisguise.TurnIdentity, string, string, string, string, simstate.PreparedMeta) {
	logicalThr := cmp.Or(ids.LogicalThreadID, ids.ThreadID)
	var wsMaxConnsOverride, wsPendingKey string
	if req.WebSocket && !req.WSFrameOnly {
		wsMaxConnsOverride, wsPendingKey = reserveWSBudget(ctx, svc, accountID, logicalThr, settings.EffectiveWSMaxConnections(), onLocalWS)
		if wsMaxConnsOverride == "-1" {
			return rawBody, ids, "", "", wsMaxConnsOverride, "", simstate.PreparedMeta{}
		}
	}
	prepIn := buildPrepareInput(req, accountID, callerScope, settings, agent, env, ids, logicalThr, wsPendingKey, targetURL, telemetryOn, forceSalted, nowMs)
	prep, prepErr := svc.PrepareRequest(ctx, prepIn)
	if prepErr != nil {
		if wsPendingKey != "" {
			svc.ReleasePendingWSBudget(ctx, accountID, wsPendingKey)
		}
		return rawBody, ids, "", "", wsMaxConnsOverride, "", simstate.PreparedMeta{}
	}
	var wsObsMeta string
	if req.WebSocket {
		wsObsMeta = prep.WSObsMetaValue
	}
	effLogical := cmp.Or(prep.Meta.LogicalThreadID, logicalThr)
	bareSess, hdrSess := splitPooledSessionID(prep.PoolDecision.SessionID)
	ids = wiredisguise.ApplyResolvedLineage(ids, wiredisguise.LineageOverride{
		LogicalThreadID:           effLogical,
		ThreadID:                  prep.PoolDecision.ThreadID,
		SessionID:                 bareSess,
		HeaderSessionID:           hdrSess,
		MinWindowNumber:           prep.MinWindowNumber,
		ResetWindowZero:           prep.ResetWindowZero,
		LockedHistoryInit:         prep.LockedHistoryInit,
		TurnID:                    prep.PoolDecision.TurnID,
		RootTurnID:                prep.PoolDecision.RootTurnID,
		ParentThreadID:            prep.PoolDecision.ParentThreadID,
		ParentTurnID:              prep.PoolDecision.ParentTurnID,
		Subagent:                  cmp.Or(prep.PoolDecision.BorrowedSubagent, ids.Subagent),
		TurnIDMap:                 prep.PoolDecision.TurnIDMap,
		TurnHistory:               prep.TurnHistory,
		ReplayTurnState:           prep.ReplayTurnState,
		WSObsCtx:                  wsObsMeta,
		ReasoningCacheChecked:     prep.ReasoningCacheChecked,
		ReasoningIDsByEncHash:     prep.ReasoningIDsByEncHash,
		PredecessorResponseIDs:    prep.PredecessorResponseIDs,
		HasPredecessorResponseIDs: prep.HasPredecessorResponseIDs,
		GuardianParentResponseOK:  prep.GuardianParentResponseOK,
		DropOrphanSubagent:        prep.PoolDecision.OrphanSubagentDropped,
	})
	if (req.ReplaceActiveTurn || (req.WSFrameOnly && env.ClientOwnerKey == "")) && req.RestoredLineage != nil {
		ids = applyPinnedHandshakeLineage(ids, *req.RestoredLineage, env.IsPrewarm)
	}
	ids.SuppressInboundTurnState = !env.IsPrewarm && !(prep.Meta.SameTurn || req.ReplaceActiveTurn)
	if !env.IsPrewarm && !env.IsProbe && !req.IsolateProbeSlot && !prep.Meta.AuxHelper && env.HasMissingReasoningTargets {
		if patched := svc.BackfillReasoningContext(
			ctx, rawBody, accountID, effLogical, prep.ReasoningBackendFetched,
			env.MissingReasoningCallIDs, env.MissingReasoningMsgHashes,
		); !bytes.Equal(patched, rawBody) {
			rawBody = patched
			if m := svc.State().ReasoningIDMapL1(accountID, effLogical); len(m) > 0 {
				ids.ReasoningIDsByEncHash = mergeReasoningIDs(ids.ReasoningIDsByEncHash, m)
			}
		}
	}
	return rawBody, ids, prep.CookieHeader, prep.ObsHeaderValue, wsMaxConnsOverride, wsPendingKey, prep.Meta
}

func mergeReasoningIDs(base, extra map[string]string) map[string]string {
	if len(extra) == 0 {
		return base
	}
	out := maps.Clone(base)
	if out == nil {
		out = make(map[string]string, len(extra))
	}
	for h, id := range extra {
		if id != "" && out[h] == "" {
			out[h] = id
		} else if _, exists := out[h]; !exists {
			out[h] = ""
		}
	}
	return out
}

func buildFinalUpstream(req UpstreamInput, shaped wiredisguise.ShapedRequest, targetURL, clientProto, reqModel string) *pluginsdk.Upstream {
	method := http.MethodPost
	if req.WebSocket {
		method = http.MethodGet
	}
	var upModel string
	if clientProto != wiredisguise.ProtocolImages {
		upModel = cmp.Or(req.UpstreamModel, reqModel)
	}
	return newDisguisedUpstream(method, targetURL, shaped.Headers, shaped.Body, upModel)
}

func (s *Simulator) defaultUpstreamURL(ws bool) string {
	u := s.responsesURL()
	if ws {
		return pluginsdk.WebSocketURL(u)
	}
	return u
}

func extractRequestMeta(req UpstreamInput) (apiKeyID int64, clientProto, sessFP, reqID string, userID int64, reqModel string) {
	apiKeyID = req.ApiKeyID
	clientProto = req.ClientProtocol
	if req.Request == nil {
		return apiKeyID, clientProto, "", "", 0, ""
	}
	meta := req.Request.GetMeta()
	if apiKeyID == 0 {
		apiKeyID = meta.GetApiKeyId()
	}
	if clientProto == "" {
		clientProto = meta.GetClientProtocol()
	}
	sessFP = meta.GetSessionFingerprint()
	reqID = meta.GetRequestId()
	userID = meta.GetUserId()
	if clientProto != wiredisguise.ProtocolImages {
		reqModel = cmp.Or(strings.TrimSpace(req.UpstreamModel), pluginsdk.RequestModel(req.Request))
	}
	return apiKeyID, clientProto, sessFP, reqID, userID, reqModel
}
