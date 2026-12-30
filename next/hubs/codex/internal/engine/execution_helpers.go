package engine

import (
	"cmp"
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/clientsim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/wiredisguise"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/platforms"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/subhub/bridge"
)

var defaultCodexQuotaHeaders = []manifest.QuotaHeader{
	{WindowMinutes: "x-codex-primary-window-minutes", Utilization: "x-codex-primary-used-percent", UtilizationUnit: "percent", Reset: "x-codex-primary-reset-at"},
	{WindowMinutes: "x-codex-secondary-window-minutes", Utilization: "x-codex-secondary-used-percent", UtilizationUnit: "percent", Reset: "x-codex-secondary-reset-at"},
}

type wsShapeOpts struct {
	ws           bool
	wsFrameOnly  bool
	replaceTurn  bool
	restored     *wiredisguise.LineageOverride
	outHandshake *WSHandshakeLineage
}

func (e *Engine) shapeResponsesRequest(
	ctx context.Context,
	acc AccountRuntimeInfo,
	meta RelayMeta,
	inboundHeaders map[string]string,
	rawBody []byte,
	opts wsShapeOpts,
) (*pluginv1.UpstreamRequest, AccountCredentials, error) {
	protoAcc := acc.ToProtoAccount()
	creds := acc.ResolvedCredentials()
	proto := ProtocolResponses
	targetURL := e.responsesURL()
	if opts.ws {
		proto = ProtocolResponsesWS
		targetURL = pluginsdk.WebSocketURL(targetURL)
	}
	execReq := buildExecuteRequest(protoAcc, meta, proto, inboundHeaders, rawBody)
	u, err := e.sim.SimulateUpstream(ctx, clientsim.UpstreamInput{
		Request:             execReq,
		Account:             protoAcc,
		Credentials:         creds,
		AccountID:           acc.ID,
		ApiKeyID:            meta.APIKeyID,
		ClientProtocol:      cmp.Or(meta.ClientProtocol, ProtocolResponses),
		InboundHeaders:      inboundHeaders,
		RawBody:             rawBody,
		TargetURL:           targetURL,
		UpstreamModel:       meta.UpstreamModel,
		EmulateClient:       true,
		WebSocket:           opts.ws,
		WSFrameOnly:         opts.wsFrameOnly,
		IsolateProbeSlot:    meta.IsolateProbeSlot || isProbeExecution(meta),
		RestoredLineage:     opts.restored,
		ReplaceActiveTurn:   opts.replaceTurn,
		OutHandshakeLineage: opts.outHandshake,
	})
	if err != nil {
		return nil, creds, err
	}
	built, err := u.Build()
	return built, creds, err
}

func (e *Engine) shapeImagesRequest(
	ctx context.Context,
	acc AccountRuntimeInfo,
	meta RelayMeta,
	inboundHeaders map[string]string,
	rawBody []byte,
) (*pluginv1.UpstreamRequest, AccountCredentials, error) {
	protoAcc := acc.ToProtoAccount()
	creds := acc.ResolvedCredentials()
	execReq := buildExecuteRequest(protoAcc, meta, ProtocolImages, inboundHeaders, rawBody)
	u, err := e.sim.SimulateImagesUpstream(ctx, clientsim.UpstreamInput{
		Request:        execReq,
		Account:        protoAcc,
		Credentials:    creds,
		AccountID:      acc.ID,
		ApiKeyID:       meta.APIKeyID,
		ClientProtocol: ProtocolImages,
		InboundHeaders: inboundHeaders,
		RawBody:        rawBody,
		UpstreamModel:  meta.UpstreamModel,
		EmulateClient:  true,
	})
	if err != nil {
		return nil, creds, err
	}
	built, err := u.Build()
	return built, creds, err
}

func (e *Engine) sendShapedHTTP(ctx context.Context, acc AccountRuntimeInfo, upReq *pluginv1.UpstreamRequest) (*http.Response, error) {
	return e.bridge.DoHTTP(ctx, bridge.CallSpec{
		AccountID: acc.ID,
		ProxyURL:  acc.ProxyURL,
		Method:    upReq.GetMethod(),
		URL:       upReq.GetUrl(),
		Headers:   materializeUpstreamHeaders(upReq),
		Body:      upReq.GetBody(),
	})
}

func (e *Engine) dialShapedWS(
	ctx context.Context,
	acc AccountRuntimeInfo,
	upReq *pluginv1.UpstreamRequest,
) (*websocket.Conn, http.Header, int, []byte, error) {
	return e.bridge.DialWSConn(ctx, bridge.WSSpec{
		AccountID: acc.ID,
		ProxyURL:  acc.ProxyURL,
		URL:       upReq.GetUrl(),
		Headers:   materializeUpstreamHeaders(upReq),
	})
}

// cleanupFailedWSAttempt releases the pending WebSocket slot of a failed dial. discardTurn is set only when
// no upstream answer exists: the bridge reports the end of an upstream-refused turn through wire_tap itself.
func (e *Engine) cleanupFailedWSAttempt(
	ctx context.Context,
	accountID int64,
	upReq *pluginv1.UpstreamRequest,
	hsLin WSHandshakeLineage,
	discardTurn bool,
) {
	if e == nil || e.sim == nil || accountID <= 0 {
		return
	}
	if upReq != nil {
		rawObs := materializeUpstreamHeaders(upReq)[wiredisguise.ObsCtxHeader]
		if obsCtx, ok := simstate.ParseObsContext(rawObs); ok && obsCtx.WSPendingKey != "" {
			e.sim.ReleasePendingWSBudget(ctx, accountID, obsCtx.WSPendingKey)
		}
	}
	if discardTurn {
		e.sim.DiscardAbortedTurn(accountID, hsLin.LogicalThreadID, hsLin.ThreadID, hsLin.TurnID)
	}
}

func (e *Engine) retryOpenWSOn401(
	ctx context.Context,
	effAcc *AccountRuntimeInfo,
	effMeta RelayMeta,
	cleanHeaders map[string]string,
	seedBody []byte,
	hsLin *WSHandshakeLineage,
	usedToken string,
	firstHdrs http.Header,
	firstStatus int,
	firstBody []byte,
	firstReq *pluginv1.UpstreamRequest,
) (*websocket.Conn, http.Header, int, []byte, *pluginv1.UpstreamRequest, error) {
	refreshed, rErr := e.shouldRetryAfter401Refresh(ctx, effAcc, usedToken)
	if rErr != nil {
		return nil, nil, 0, nil, nil, rErr
	}
	if !refreshed {
		return nil, firstHdrs, firstStatus, firstBody, firstReq, nil
	}
	upReq, _, err := e.shapeResponsesRequest(ctx, *effAcc, effMeta, cleanHeaders, seedBody, wsShapeOpts{
		ws:           true,
		outHandshake: hsLin,
	})
	if err != nil {
		return nil, nil, 0, nil, nil, err
	}
	conn, hdrs, st, refusalBody, err := e.dialShapedWS(ctx, *effAcc, upReq)
	if err != nil {
		e.cleanupFailedWSAttempt(ctx, effAcc.ID, upReq, *hsLin, true)
		return nil, nil, 0, nil, nil, err
	}
	if st != http.StatusSwitchingProtocols {
		e.cleanupFailedWSAttempt(ctx, effAcc.ID, upReq, *hsLin, false)
	}
	return conn, hdrs, st, refusalBody, upReq, nil
}

func (e *Engine) responsesURL() string {
	return e.ep.ChatGPT + "/backend-api/codex/responses"
}

func buildExecuteRequest(
	protoAcc *pluginv1.Account,
	meta RelayMeta,
	protocol string,
	inboundHeaders map[string]string,
	rawBody []byte,
) *pluginv1.ExecuteRequest {
	ep := strings.TrimSpace(meta.Endpoint)
	sessFP := meta.SessionFingerprint
	if isProbeExecution(meta) && !strings.HasPrefix(strings.ToLower(strings.TrimSpace(sessFP)), "probe-") {
		sessFP = "probe-" + cmp.Or(strings.TrimSpace(sessFP), "hub")
	}
	return &pluginv1.ExecuteRequest{
		Account:        protoAcc,
		InboundHeaders: inboundHeaders,
		Body:           rawBody,
		Meta: &pluginv1.RequestMeta{
			RequestId:          meta.RequestID,
			UserId:             meta.UserID,
			ApiKeyId:           meta.APIKeyID,
			Model:              strings.TrimSpace(meta.UpstreamModel),
			Protocol:           protocol,
			ClientProtocol:     cmp.Or(strings.TrimSpace(meta.ClientProtocol), protocol),
			Endpoint:           ep,
			UpstreamEndpoint:   ep,
			SessionFingerprint: sessFP,
			Stream:             meta.Stream,
		},
	}
}

func materializeUpstreamHeaders(upReq *pluginv1.UpstreamRequest) map[string]string {
	out := make(map[string]string, len(upReq.GetDefaultHeaders())+len(upReq.GetHeaders()))
	for k, v := range upReq.GetDefaultHeaders() {
		lower := strings.ToLower(strings.TrimSpace(k))
		if lower != "" && v != "" {
			out[lower] = v
		}
	}
	for k, v := range upReq.GetHeaders() {
		lower := strings.ToLower(strings.TrimSpace(k))
		if lower == "" {
			continue
		}
		if v == "" {
			delete(out, lower)
		} else {
			out[lower] = v
		}
	}
	return out
}

func extractAndStripHubHeaders(inbound map[string]string, meta RelayMeta) (map[string]string, RelayMeta) {
	if len(inbound) == 0 {
		return nil, meta
	}
	clean := make(map[string]string, len(inbound))
	for k, v := range inbound {
		lower := strings.ToLower(strings.TrimSpace(k))
		if !strings.HasPrefix(lower, "x-codex-hub-") {
			clean[k] = v
			continue
		}
		applyHubContextHeader(&meta, lower, strings.TrimSpace(v))
	}
	return clean, meta
}

func applyHubContextHeader(meta *RelayMeta, lowerKey, val string) {
	if val == "" {
		return
	}
	switch lowerKey {
	case "x-codex-hub-request-id":
		meta.RequestID = cmp.Or(meta.RequestID, val)
	case "x-codex-hub-client-protocol":
		meta.ClientProtocol = cmp.Or(meta.ClientProtocol, val)
	case "x-codex-hub-session-fingerprint", "x-codex-hub-session-fp":
		meta.SessionFingerprint = cmp.Or(meta.SessionFingerprint, val)
	case "x-codex-hub-upstream-model":
		meta.UpstreamModel = cmp.Or(meta.UpstreamModel, val)
	case "x-codex-hub-endpoint":
		meta.Endpoint = cmp.Or(meta.Endpoint, val)
	case "x-codex-hub-is-probe":
		if val == "1" || strings.EqualFold(val, "true") {
			meta.IsProbe = true
		}
	case "x-codex-hub-api-key-id":
		if meta.APIKeyID == 0 {
			meta.APIKeyID, _ = strconv.ParseInt(val, 10, 64)
		}
	case "x-codex-hub-user-id":
		if meta.UserID == 0 {
			meta.UserID, _ = strconv.ParseInt(val, 10, 64)
		}
	}
}

func isProbeExecution(meta RelayMeta) bool {
	if meta.IsProbe {
		return true
	}
	fp := strings.ToLower(strings.TrimSpace(meta.SessionFingerprint))
	if strings.HasPrefix(fp, "probe-") {
		return true
	}
	return meta.UserID == 0 && meta.APIKeyID == 0 && strings.HasPrefix(strings.ToLower(strings.TrimSpace(meta.RequestID)), "probe-")
}

func isImagesEditPath(endpointPath, metaEndpoint string) bool {
	if ep := strings.ToLower(strings.TrimSpace(endpointPath)); ep != "" {
		return strings.HasSuffix(ep, "/edits") || ep == platforms.EndpointImagesEdits
	}
	m := strings.ToLower(strings.TrimSpace(metaEndpoint))
	return m == platforms.EndpointImagesEdits || strings.HasSuffix(m, "/edits")
}

func finalizeShapedInitialWSFrame(hasInitial bool, body []byte, hsTurnState string) []byte {
	if !hasInitial {
		return nil
	}
	return injectHandshakeTurnStateIfAbsent(body, hsTurnState)
}

func injectHandshakeTurnStateIfAbsent(frame []byte, hsTurnState string) []byte {
	if len(frame) == 0 || hsTurnState == "" || gjson.GetBytes(frame, "client_metadata.x-codex-turn-state").String() != "" {
		return frame
	}
	patched, err := sjson.SetBytes(frame, "client_metadata.x-codex-turn-state", hsTurnState)
	if err != nil {
		return frame
	}
	return patched
}
