package clientsim

import (
	"bytes"
	"cmp"
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/account"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/bgtelemetry"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/simstate"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/wiredisguise"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// UpstreamInput describes an outbound HTTP or WebSocket /responses request to simulate.
type UpstreamInput struct {
	Request        *pluginv1.ExecuteRequest
	Account        *pluginv1.Account
	Credentials    account.Credentials
	AccountID      int64
	ApiKeyID       int64
	ClientProtocol string
	InboundHeaders map[string]string
	RawBody        []byte
	TargetURL      string
	UpstreamModel  string
	EmulateClient  bool
	WebSocket      bool
	ForceSalted    bool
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
	if env.IsProbe {
		rawBody = injectDefaultEnvContextIfBareProbe(rawBody, agent.UserAgent)
	}

	// 2. Single merged PrecheckRequest for cross-account failover + WS previous_response_id continuation ([P1-4]).
	svc := s.svc.Load()
	active := svc != nil && s.Host() != nil && accountID > 0
	forceSalted, restored, onLocalWS, inboundHeaders := precheckAndSanitizeWS(
		ctx, svc, active, req, accountID, rawBody, inboundHeaders, &env,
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

	// 4-5. Resolve distributed pools/cookies/ObsContext and conditionally backfill missing reasoning ([P1-3]).
	targetURL := cmp.Or(strings.TrimSpace(req.TargetURL), s.defaultUpstreamURL(req.WebSocket))
	var cookieHeader, obsHeader, wsMaxConnsOverride string
	var prepMeta simstate.PreparedMeta
	if active {
		rawBody, ids, cookieHeader, obsHeader, wsMaxConnsOverride, prepMeta = s.prepareAndBackfillUpstream(
			ctx, svc, req, accountID, settings, agent, env, ids, rawBody, inboundHeaders, targetURL, telemetryOn, onLocalWS, forceSalted, nowMs,
		)
	}

	// 6. Shape body and outbound HTTP/WS headers in a single jsonedit pass.
	var routingOverride string
	if active {
		routingOverride = svc.AccountRoutingOverride(accountID)
	}
	shaped, err := wiredisguise.ShapeRequest(rawBody, env, ids, agent, wiredisguise.ShapeOptions{
		InboundHeaders: inboundHeaders,
		Auth: wiredisguise.HeaderAuthInput{
			AccessToken:            req.Credentials.AccessToken,
			ChatGPTAccountID:       req.Credentials.ChatGPTAccountID,
			IsFedRAMP:              account.IsFedRAMP(req.Credentials.IDToken),
			AccountRoutingOverride: routingOverride,
		},
		CookieHeader:       cookieHeader,
		ObsCtxHeader:       obsHeader,
		WSMaxConns:         settings.EffectiveWSMaxConnections(),
		WSMaxConnsOverride: wsMaxConnsOverride,
		RectifyEncrypted:   s.bridgeActive() && settings.EffectiveEncryptedRectifyEnabled(),
		NowMs:              nowMs,
	})
	if err != nil {
		return nil, err
	}

	// 7. Sync finalized post-rewrite fields with full AuxHelper isolation ([P1-3]) and build Upstream.
	if active {
		syncDispatchedTurnFields(svc, accountID, env, ids, shaped.BodyInfo, prepMeta)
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
	accountID int64,
	rawBody []byte,
	inboundHeaders map[string]string,
	env *wiredisguise.InboundEnvelope,
) (forceSalted bool, restored *wiredisguise.LineageOverride, onLocalWS bool, cleanHeaders map[string]string) {
	forceSalted = req.ForceSalted
	cleanHeaders = inboundHeaders
	if !active {
		return forceSalted, nil, false, cleanHeaders
	}
	wsPrev := wsOnlyString(req.WebSocket, env.PreviousResponseID)
	if wsPrev != "" {
		onLocalWS = svc.IsResponseOnLocalOpenWS(accountID, wsPrev)
	}
	var prevLin *simstate.ResponseLineage
	var ownerKey, parentKey, forkKey string
	if !env.IsProbe {
		ownerKey = cmp.Or(env.ClientOwnerKey, env.RawClientThreadUUID)
		parentKey = env.RawClientParentUUID
		forkKey = env.RawClientForkedUUID
	}
	if ownerKey != "" || parentKey != "" || forkKey != "" || wsPrev != "" {
		var failover bool
		failover, prevLin = svc.PrecheckRequestFull(ctx, accountID, ownerKey, parentKey, forkKey, wsPrev)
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
	}
	return forceSalted, restored, onLocalWS, cleanHeaders
}

func (s *Simulator) prepareAndBackfillUpstream(
	ctx context.Context,
	svc *bgtelemetry.Service,
	req UpstreamInput,
	accountID int64,
	settings *persona.Settings,
	agent persona.Agent,
	env wiredisguise.InboundEnvelope,
	ids wiredisguise.TurnIdentity,
	rawBody []byte,
	inboundHeaders map[string]string,
	targetURL string,
	telemetryOn, onLocalWS, forceSalted bool,
	nowMs int64,
) ([]byte, wiredisguise.TurnIdentity, string, string, string, simstate.PreparedMeta) {
	logicalThr := cmp.Or(ids.LogicalThreadID, ids.ThreadID)
	var wsMaxConnsOverride, wsPendingKey string
	if req.WebSocket {
		wsMaxConnsOverride, wsPendingKey = reserveWSBudget(ctx, svc, accountID, logicalThr, settings.EffectiveWSMaxConnections(), onLocalWS)
	}
	prepIn := buildPrepareInput(req, accountID, settings, agent, env, ids, logicalThr, wsPendingKey, targetURL, inboundHeaders, telemetryOn, forceSalted, nowMs)
	prep, prepErr := svc.PrepareRequest(ctx, prepIn)
	if prepErr != nil {
		return rawBody, ids, "", "", wsMaxConnsOverride, simstate.PreparedMeta{}
	}
	var obsHeader, wsObsMeta string
	if s.bridgeActive() {
		obsHeader = prep.ObsHeaderValue
		if req.WebSocket {
			wsObsMeta = prep.WSObsMetaValue
		}
	}
	bareSess, hdrSess := splitPooledSessionID(prep.PoolDecision.SessionID)
	ids = wiredisguise.ApplyResolvedLineage(ids, wiredisguise.LineageOverride{
		LogicalThreadID:       logicalThr,
		ThreadID:              prep.PoolDecision.ThreadID,
		SessionID:             bareSess,
		HeaderSessionID:       hdrSess,
		MinWindowNumber:       prep.MinWindowNumber,
		LockedHistoryInit:     prep.LockedHistoryInit,
		TurnID:                prep.PoolDecision.TurnID,
		RootTurnID:            prep.PoolDecision.RootTurnID,
		ParentThreadID:        prep.PoolDecision.ParentThreadID,
		ParentTurnID:          prep.PoolDecision.ParentTurnID,
		Subagent:              cmp.Or(prep.PoolDecision.BorrowedSubagent, ids.Subagent),
		TurnIDMap:             prep.PoolDecision.TurnIDMap,
		TurnHistory:           prep.TurnHistory,
		ReplayTurnState:       prep.ReplayTurnState,
		WSObsCtx:              wsObsMeta,
		ReasoningCacheChecked: prep.ReasoningCacheChecked,
		ReasoningIDsByEncHash: prep.ReasoningIDsByEncHash,
	})
	if !env.IsPrewarm && !env.IsProbe && !prep.Meta.AuxHelper && env.HasMissingReasoningTargets {
		if patched := svc.BackfillReasoningContext(
			ctx, rawBody, accountID, logicalThr, prep.ReasoningBackendFetched,
			env.MissingReasoningCallIDs, env.MissingReasoningMsgHashes,
		); !bytes.Equal(patched, rawBody) {
			rawBody = patched
			if m := svc.State().ReasoningIDMapL1(accountID, logicalThr); len(m) > 0 {
				ids.ReasoningIDsByEncHash = m
			}
		}
	}
	return rawBody, ids, prep.CookieHeader, obsHeader, wsMaxConnsOverride, prep.Meta
}

func syncDispatchedTurnFields(
	svc *bgtelemetry.Service,
	accountID int64,
	env wiredisguise.InboundEnvelope,
	ids wiredisguise.TurnIdentity,
	info wiredisguise.BodyInfo,
	prepMeta simstate.PreparedMeta,
) {
	syncReqKind := cmp.Or(info.RequestKind, prepMeta.EffectiveRequestKind)
	if prepMeta.AuxHelper && prepMeta.EffectiveRequestKind != "" {
		syncReqKind = prepMeta.EffectiveRequestKind
	}
	if env.IsProbe {
		syncReqKind = "probe"
	}
	svc.SyncActiveTurn(
		accountID,
		cmp.Or(ids.LogicalThreadID, ids.ThreadID),
		ids.ThreadID,
		ids.TurnID,
		info.Model,
		info.ServiceTier,
		info.ReasoningEffort,
		info.ReasoningSummary,
		syncReqKind,
		prepMeta.AuxHelper,
	)
}

func buildFinalUpstream(req UpstreamInput, shaped wiredisguise.ShapedRequest, targetURL, clientProto, reqModel string) *pluginsdk.Upstream {
	method := http.MethodPost
	if req.WebSocket {
		method = http.MethodGet
	}
	u := pluginsdk.NewUpstream(method, targetURL)
	u.HeaderMap(shaped.Headers)
	for _, name := range wiredisguise.PassHeaders {
		if shaped.Headers[name] == "" {
			u.RemoveHeader(name)
		}
	}
	var upModel string
	if clientProto != wiredisguise.ProtocolImages {
		upModel = cmp.Or(req.UpstreamModel, reqModel)
	}
	return u.Body(shaped.Body).Model(upModel)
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
		reqModel = pluginsdk.RequestModel(req.Request)
	}
	return apiKeyID, clientProto, sessFP, reqID, userID, reqModel
}

func buildRestoredLineage(prevLin *simstate.ResponseLineage, env wiredisguise.InboundEnvelope) *wiredisguise.LineageOverride {
	bareSess, hdrSess := splitPooledSessionID(cmp.Or(prevLin.SessionID, prevLin.ThreadID))
	restored := &wiredisguise.LineageOverride{
		LogicalThreadID: prevLin.LogicalThreadID,
		ThreadID:        prevLin.ThreadID,
		SessionID:       bareSess,
		HeaderSessionID: hdrSess,
	}
	if !env.HasActiveUserTurn && !prevLin.IsPrewarm && prevLin.TurnID != "" && env.ClientTurn == "" {
		restored.TurnID = prevLin.TurnID
		restored.RootTurnID = prevLin.RootTurnID
		restored.ParentTurnID = prevLin.ParentTurnID
	}
	return restored
}

func reserveWSBudget(ctx context.Context, svc *bgtelemetry.Service, accountID int64, logicalThr string, cfgMax int, onLocalWS bool) (override, pendingKey string) {
	var rem int
	if onLocalWS {
		rem = svc.RemainingWSConnections(ctx, accountID, cfgMax)
	} else {
		rem, pendingKey = svc.ReserveWSConnectionBudgetForThread(ctx, accountID, logicalThr, cfgMax)
	}
	if rem <= 0 {
		return "-1", pendingKey
	}
	if rem < cfgMax {
		return strconv.Itoa(rem), pendingKey
	}
	return "", pendingKey
}
