package httpapi

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	"github.com/Sub2API-Devs/sup2api/next/subhub/bridge"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

const wsObserveQueueBuffer = 64

func (s *Server) handleResponsesWS(c *gin.Context) {
	if !strings.EqualFold(strings.TrimSpace(c.GetHeader("Upgrade")), "websocket") {
		respondOpenAIError(c, http.StatusUpgradeRequired, "invalid_request_error", "upgrade_required", "Expected WebSocket Upgrade: websocket / 需要 WebSocket 升级请求")
		return
	}
	if !s.eng.Settings().EffectiveNativeWebSocket() {
		respondOpenAIError(c, http.StatusServiceUnavailable, "server_error", "websocket_disabled", "Native Responses WebSocket is disabled in settings / 全局设置已禁用原生 WebSocket")
		return
	}

	p, acc, ok := s.resolveDataplaneAccount(c, store.ResourceResponses)
	if !ok {
		return
	}
	acc.Timezone = s.eng.EffectiveTimezone(acc.TimezoneChoice()).String() // one zone for every frame of the connection
	cleanHeaders, meta, wsInitRaw, isProbe := s.extractDataplaneHeaders(c.Request.Context(), c.Request.Header, p)
	meta.Endpoint = "/v1/responses"
	meta.Stream = true

	if wsInitRaw != "" {
		s.handlePreInitializedResponsesWS(c, p, *acc, meta, cleanHeaders, wsInitRaw, isProbe)
		return
	}
	s.handleDirectClientResponsesWS(c, p, *acc, meta, cleanHeaders, isProbe)
}

func (s *Server) handlePreInitializedResponsesWS(
	c *gin.Context,
	p *authz.Principal,
	acc engine.AccountRuntimeInfo,
	meta engine.RelayMeta,
	cleanHeaders map[string]string,
	wsInitRaw string,
	isProbe bool,
) {
	synthInit, err := buildSyntheticWSInitPayload(wsInitRaw)
	if err != nil {
		s.touchPrincipalKey(p)
		respondOpenAIError(c, http.StatusBadRequest, "invalid_request_error", "invalid_ws_init", err.Error())
		return
	}

	maxConns := s.eng.Settings().EffectiveWSMaxConnections()
	wsHandle, reserved := s.tryReserveWSSession(acc.ID, p, maxConns)
	if !reserved {
		s.touchPrincipalKey(p)
		respondOpenAIError(c, http.StatusUpgradeRequired, "server_error", "local_ws_capacity", "Local WebSocket connection capacity reached / 本地 WebSocket 并发连接数已满")
		return
	}
	defer wsHandle.Release()

	reqCtx := c.Request.Context()
	sess, refusal, err := s.eng.OpenResponsesWS(reqCtx, acc, meta, cleanHeaders, synthInit)
	if _, badParam := asRequestParamError(err); badParam {
		// Refusing the upgrade would hide the reason: under a failure policy the
		// sup2api core reports a refused handshake only as "upstream returned
		// HTTP 400", while an error event reaches its client unchanged. Upgrade
		// without an upstream and let the turn itself be judged and answered.
		s.serveDirectClientWS(c, wsHandle, p, acc, meta, cleanHeaders, isProbe)
		return
	}
	if err != nil {
		if isClientCanceled(reqCtx, err) || isLocalPreSendError(err) {
			s.touchPrincipalKey(p)
		} else {
			s.recordDataplaneOutcome(p, acc, statusFromDataplaneError(err), nil, nil, err, dataplaneOutcomeFlags{isProbe: isProbe})
		}
		respondDataplaneError(c, err)
		return
	}
	if refusal != nil {
		defer refusal.Close()
		correctProxyHTML403(refusal, refusal.BodyBytes)
		shield429 := s.maybeApplyRateLimitShieldWithBody(c, acc, refusal.StatusCode, refusal.Headers, refusal.BodyBytes)
		s.recordDataplaneOutcome(p, acc, refusal.StatusCode, refusal.Headers, clipErrorSnippet(refusal.BodyBytes), nil, dataplaneOutcomeFlags{
			isProbe:   isProbe,
			shield429: shield429,
		})
		copyUpstreamResponseHeaders(c.Writer.Header(), refusal.Headers)
		c.Writer.WriteHeader(refusal.StatusCode)
		if len(refusal.BodyBytes) > 0 {
			_, _ = c.Writer.Write(refusal.BodyBytes)
		}
		return
	}

	copySafeWSHandshakeHeaders(c.Writer.Header(), sess.HandshakeHeaders)
	downConn, err := s.acceptDownstreamWS(c)
	if err != nil {
		_ = sess.Close(websocket.StatusNormalClosure, "")
		return
	}

	wsCtx, wsCancel := context.WithCancel(reqCtx)
	defer wsCancel()
	if !wsHandle.Bind(wsCancel, downConn, sess) {
		return
	}

	s.recordDataplaneOutcome(p, acc, http.StatusOK, sess.HandshakeHeaders, nil, nil, dataplaneOutcomeFlags{isProbe: isProbe, wsHandshakeOnly: true})
	s.pumpResponsesWS(wsCtx, downConn, sess, p, acc, meta, cleanHeaders, true, isProbe)
}

func (s *Server) handleDirectClientResponsesWS(
	c *gin.Context,
	p *authz.Principal,
	acc engine.AccountRuntimeInfo,
	meta engine.RelayMeta,
	cleanHeaders map[string]string,
	isProbe bool,
) {
	maxConns := s.eng.Settings().EffectiveWSMaxConnections()
	wsHandle, reserved := s.tryReserveWSSession(acc.ID, p, maxConns)
	if !reserved {
		s.touchPrincipalKey(p)
		respondOpenAIError(c, http.StatusTooManyRequests, "rate_limit_error", "local_ws_capacity", "WebSocket connection capacity reached / WebSocket 并发连接数已达上限")
		return
	}
	defer wsHandle.Release()
	s.serveDirectClientWS(c, wsHandle, p, acc, meta, cleanHeaders, isProbe)
}

// serveDirectClientWS upgrades the client first and opens the upstream with the
// first turn that can run. The caller owns wsHandle.
func (s *Server) serveDirectClientWS(
	c *gin.Context,
	wsHandle *hubhttp.WSHandle,
	p *authz.Principal,
	acc engine.AccountRuntimeInfo,
	meta engine.RelayMeta,
	cleanHeaders map[string]string,
	isProbe bool,
) {
	downConn, err := s.acceptDownstreamWS(c)
	if err != nil {
		return
	}
	wsCtx, wsCancel := context.WithCancel(c.Request.Context())
	defer wsCancel()
	if !wsHandle.AttachDownstream(wsCancel, downConn) {
		return
	}

	hold := hubhttp.HoldBody(wsCtx)
	defer hold.Release()
	sess, refusal, firstFrame, opened := s.openDirectClientWS(wsCtx, downConn, hold, p, acc, meta, cleanHeaders, isProbe)
	if !opened {
		return
	}
	if refusal != nil {
		defer refusal.Close()
		code := ""
		if correctProxyHTML403(refusal, refusal.BodyBytes) {
			code = hubcore.CodeProxyError
		}
		shield429 := refusal.StatusCode == http.StatusTooManyRequests && s.eng != nil &&
			s.eng.ShouldShieldRateLimit429WithPayload(wsCtx, acc, refusal.Headers, refusal.BodyBytes)
		s.recordDataplaneOutcome(p, acc, refusal.StatusCode, refusal.Headers, clipErrorSnippet(refusal.BodyBytes), nil, dataplaneOutcomeFlags{
			isProbe:   isProbe,
			shield429: shield429,
		})
		msg := engine.RedactRuntimeSecrets(extractWSHttpRefusalMessage(refusal.StatusCode, refusal.BodyBytes), acc.ProxyURL, acc.ResolvedCredentials())
		_ = writeWSErrorShieldedAndClose(wsCtx, downConn, refusal.StatusCode, "upstream_error", cmp.Or(code, fmt.Sprintf("http_%d", refusal.StatusCode)), msg, shield429)
		return
	}

	if !wsHandle.BindUpstream(sess) {
		return
	}

	firstPayload := sess.ShapedInitialFrame
	if len(firstPayload) == 0 {
		firstPayload = firstFrame
	}
	if err := sess.WriteTextFrame(wsCtx, firstPayload); err != nil {
		_ = sess.Close(websocket.StatusInternalError, "")
		_ = writeWSErrorAndClose(wsCtx, downConn, http.StatusBadGateway, "upstream_write_failed", "Failed to send initial turn frame / 发送首轮请求帧失败")
		return
	}

	sess.ShapedInitialFrame = nil // sent: not kept for the life of the connection
	hold.Release()

	s.recordDataplaneOutcome(p, acc, http.StatusOK, sess.HandshakeHeaders, nil, nil, dataplaneOutcomeFlags{isProbe: isProbe, wsHandshakeOnly: true})
	s.pumpResponsesWS(wsCtx, downConn, sess, p, acc, meta, cleanHeaders, false, isProbe)
}

func (s *Server) tryReserveWSSession(accountID int64, p *authz.Principal, maxPerAccount int) (*hubhttp.WSHandle, bool) {
	var apiKeyID int64
	if p != nil {
		apiKeyID = p.APIKeyID
	}
	return s.wsSessions.Reserve(accountID, apiKeyID, maxPerAccount)
}

func (s *Server) handleDirectWSDialFailure(
	ctx context.Context,
	downConn *websocket.Conn,
	p *authz.Principal,
	touchKey func(),
	acc engine.AccountRuntimeInfo,
	dialErr error,
	isProbe bool,
) {
	if isClientCanceled(ctx, dialErr) {
		touchKey()
		_ = downConn.Close(websocket.StatusGoingAway, "")
		return
	}
	if st, ok := status.FromError(dialErr); ok && st.Code() == codes.InvalidArgument {
		touchKey()
		_ = writeWSErrorWithTypeAndClose(ctx, downConn, http.StatusBadRequest, "invalid_request_error", "invalid_request", hubhttp.EnsureBilingual(st.Message(), "请求参数无效"))
		return
	}
	var hubErr *hubcore.HubError
	if errors.As(dialErr, &hubErr) && isLocalPreSendError(dialErr) {
		touchKey()
		_ = writeWSErrorWithTypeAndClose(ctx, downConn, hubErr.HTTPStatus, hubErr.Type, hubErr.Code, hubErr.Message)
		return
	}
	if engine.IsAuthRejected(dialErr) {
		s.recordDataplaneOutcome(p, acc, http.StatusUnauthorized, nil, nil, dialErr, dataplaneOutcomeFlags{isProbe: isProbe})
		msg := engine.RedactRuntimeSecrets(clientErrorText(dialErr), acc.ProxyURL, acc.ResolvedCredentials())
		_ = writeWSErrorWithTypeAndClose(ctx, downConn, http.StatusUnauthorized, "invalid_request_error", "upstream_auth_rejected", msg)
		return
	}
	if engine.IsTransientRefreshError(dialErr) {
		s.recordDataplaneOutcome(p, acc, 0, nil, nil, dialErr, dataplaneOutcomeFlags{isProbe: isProbe})
		_ = writeWSErrorAndClose(ctx, downConn, http.StatusServiceUnavailable, "upstream_refresh_transient", "Upstream OAuth token refresh temporarily unavailable / 上游令牌刷新暂时失败，请稍后重试")
		return
	}
	if errors.Is(dialErr, bridge.ErrLocalWSCapacity) {
		touchKey()
		_ = writeWSErrorAndClose(ctx, downConn, http.StatusUpgradeRequired, "local_ws_capacity", "Local WebSocket connection capacity reached / 本地 WebSocket 并发连接数已满")
		return
	}
	if errors.Is(dialErr, bridge.ErrLocalTransport) {
		touchKey()
		_ = writeWSErrorAndClose(ctx, downConn, http.StatusServiceUnavailable, "local_bridge_unavailable", "Local transport bridge is unavailable / 本地传输桥暂不可用")
		return
	}
	s.recordDataplaneOutcome(p, acc, 0, nil, nil, dialErr, dataplaneOutcomeFlags{isProbe: isProbe, proxyFailed: isProxyFailure(dialErr)})
	failure := transportFailure(dialErr)
	_ = writeWSErrorAndClose(ctx, downConn, failure.HTTPStatus, failure.Code, failure.Message)
}

func (s *Server) acceptDownstreamWS(c *gin.Context) (*websocket.Conn, error) {
	conn, err := websocket.Accept(c.Writer, c.Request, &websocket.AcceptOptions{
		CompressionMode:    websocket.CompressionDisabled,
		InsecureSkipVerify: true,
	})
	if err != nil {
		return nil, err
	}
	conn.SetReadLimit(s.maxBodyBytes())
	return conn, nil
}

func (s *Server) pumpResponsesWS(
	parentCtx context.Context,
	downConn *websocket.Conn,
	sess *engine.UpstreamWSSession,
	p *authz.Principal,
	acc engine.AccountRuntimeInfo,
	meta engine.RelayMeta,
	cleanHeaders map[string]string,
	preInitialized bool,
	isProbe bool,
) {
	pumpCtx, pumpCancel := context.WithCancel(parentCtx)
	defer pumpCancel()

	turnHeaders := cloneWithTurnStateHeader(cleanHeaders, sess.HandshakeTurnState)
	obsCh := make(chan []byte, wsObserveQueueBuffer)
	var obsWG sync.WaitGroup
	obsWG.Add(1)
	go s.drainWSObservationQueue(acc.ID, obsCh, &obsWG)

	var pumpWG sync.WaitGroup
	pumpWG.Add(2)
	go func() {
		defer pumpWG.Done()
		defer pumpCancel()
		s.pumpClientToUpstreamWS(pumpCtx, downConn, sess, acc, meta, turnHeaders, preInitialized)
	}()
	go func() {
		defer pumpWG.Done()
		defer pumpCancel()
		s.pumpUpstreamToClientWS(pumpCtx, downConn, sess, p, acc, isProbe, obsCh)
	}()

	pumpWG.Wait()
	close(obsCh)
	obsWG.Wait()
	_ = sess.Close(websocket.StatusNormalClosure, "")
	_ = downConn.Close(websocket.StatusNormalClosure, "")
}
