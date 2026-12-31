package engine

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/clientsim"
	"github.com/Sub2API-Devs/sup2api/next/subhub/bridge"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// TestAccount executes a native Codex 0.180.0 client turn probe with default transport ("auto").
func (e *Engine) TestAccount(ctx context.Context, acc AccountRuntimeInfo, model string) (*TestAccountResult, error) {
	return e.TestAccountWithOptions(ctx, acc, TestAccountOptions{Model: model})
}

// TestAccountWithOptions executes a 100% native Codex 0.180.0 client request
// (OpenResponsesWS, ExecuteResponsesHTTP, or ExecuteImagesHTTP with IsProbe=false)
// to verify account availability, model support, and end-to-end transport health.
func (e *Engine) TestAccountWithOptions(ctx context.Context, acc AccountRuntimeInfo, opts TestAccountOptions) (*TestAccountResult, error) {
	if e == nil || e.bridge == nil {
		return nil, errors.New("engine: bridge client is not started")
	}
	effModel := cmp.Or(strings.TrimSpace(opts.Model), clientsim.DefaultNativeTestModel)
	started := time.Now()

	var (
		res *TestAccountResult
		err error
	)
	if isNativeImageProbeModel(effModel) {
		res, err = e.probeNativeImageModel(ctx, acc, effModel, opts.Prompt)
	} else {
		res, err = e.probeNativeTextModel(ctx, acc, effModel, opts.Prompt, opts.Transport)
	}
	if err != nil {
		return nil, err
	}
	res.LatencyMs = max(time.Since(started).Milliseconds(), 1)
	return res, nil
}

func isNativeImageProbeModel(model string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(model)), "gpt-image")
}

func resolveNativeImageProbePrompt(rawPrompt string) string {
	trimmed := strings.TrimSpace(rawPrompt)
	if trimmed == "" || strings.EqualFold(trimmed, clientsim.DefaultNativeTestPrompt) {
		return clientsim.DefaultNativeImageTestPrompt
	}
	return trimmed
}

func (e *Engine) probeNativeImageModel(ctx context.Context, acc AccountRuntimeInfo, effModel, rawPrompt string) (*TestAccountResult, error) {
	const transport = "images_http"
	effPrompt := resolveNativeImageProbePrompt(rawPrompt)
	imgBody, err := clientsim.BuildNativeClientImageBody(effModel, effPrompt)
	if err != nil {
		return nil, err
	}
	res, err := e.ExecuteImagesHTTP(ctx, acc, RelayMeta{
		Endpoint:       "/v1/images/generations",
		ClientProtocol: ProtocolImages,
		UpstreamModel:  effModel,
	}, "/v1/images/generations", nil, imgBody)
	if err != nil {
		return e.classifyProbeExecError(acc, transport, effModel, err)
	}
	defer res.Close()
	return parseNativeImageProbeResponse(res, effModel, acc.ProxyURL, acc.ResolvedCredentials()), nil
}

func (e *Engine) probeNativeTextModel(ctx context.Context, acc AccountRuntimeInfo, effModel, rawPrompt, rawTransport string) (*TestAccountResult, error) {
	effPrompt := cmp.Or(strings.TrimSpace(rawPrompt), clientsim.DefaultNativeTestPrompt)
	switch strings.ToLower(strings.TrimSpace(rawTransport)) {
	case "ws":
		res, _, err := e.probeNativeResponsesWS(ctx, acc, effModel, effPrompt, false)
		return res, err
	case "http":
		return e.probeNativeResponsesHTTP(ctx, acc, effModel, effPrompt)
	case "", "auto":
		if !e.Settings().EffectiveNativeWebSocket() {
			return e.probeNativeResponsesHTTP(ctx, acc, effModel, effPrompt)
		}
		res, fallbackHTTP, err := e.probeNativeResponsesWS(ctx, acc, effModel, effPrompt, true)
		if fallbackHTTP {
			return e.probeNativeResponsesHTTP(ctx, acc, effModel, effPrompt)
		}
		return res, err
	default:
		return nil, fmt.Errorf("unsupported test transport %q", rawTransport)
	}
}

func (e *Engine) probeNativeResponsesWS(
	ctx context.Context,
	acc AccountRuntimeInfo,
	effModel, effPrompt string,
	allowFallback bool,
) (*TestAccountResult, bool, error) {
	const transport = "ws"
	creds := acc.ResolvedCredentials()
	agent := creds.ResolveAgent(e.Settings())
	wsBody, err := clientsim.BuildNativeClientTurnBody(effModel, effPrompt, agent.UserAgent, true)
	if err != nil {
		return nil, false, err
	}
	sess, refusal, err := e.OpenResponsesWS(ctx, acc, RelayMeta{
		Endpoint:         "/v1/responses",
		ClientProtocol:   ProtocolResponsesWS,
		UpstreamModel:    effModel,
		Stream:           true,
		IsolateProbeSlot: true,
	}, nil, wsBody)
	if err != nil {
		if allowFallback && errors.Is(err, bridge.ErrLocalWSCapacity) {
			return nil, true, nil
		}
		res, cErr := e.classifyProbeExecError(acc, transport, effModel, err)
		return res, false, cErr
	}
	if refusal != nil {
		defer refusal.Close()
		if allowFallback && refusal.StatusCode == http.StatusUpgradeRequired {
			return nil, true, nil
		}
		return buildHTTPFailureProbeResult(refusal, transport, effModel, acc.ProxyURL, creds), false, nil
	}
	defer sess.Close(websocket.StatusNormalClosure, "")
	return e.executeNativeWSTurn(ctx, sess, acc, creds, effModel, wsBody), false, nil
}

func (e *Engine) executeNativeWSTurn(
	ctx context.Context,
	sess *UpstreamWSSession,
	acc AccountRuntimeInfo,
	creds AccountCredentials,
	effModel string,
	fallbackFrame []byte,
) *TestAccountResult {
	const transport = "ws"
	firstPayload := sess.ShapedInitialFrame
	if len(bytes.TrimSpace(firstPayload)) == 0 {
		firstPayload = fallbackFrame
	}
	if err := sess.WriteTextFrame(ctx, firstPayload); err != nil {
		return newProbeTransportFailure(acc.ProxyURL, creds, transport, effModel, err)
	}
	var state turnProbeAccumulator
	for {
		typ, frame, err := sess.ReadFrame(ctx)
		if err != nil {
			return state.finalizeWSReadError(effModel, sess.UpstreamModel, acc.ProxyURL, creds, err)
		}
		if typ != websocket.MessageText || len(frame) == 0 {
			continue
		}
		if state.applyEvent(frame, false) {
			return state.toResult(transport, effModel, sess.UpstreamModel, http.StatusOK, nil, acc.ProxyURL, creds)
		}
	}
}

func (e *Engine) probeNativeResponsesHTTP(
	ctx context.Context,
	acc AccountRuntimeInfo,
	effModel, effPrompt string,
) (*TestAccountResult, error) {
	const transport = "http"
	creds := acc.ResolvedCredentials()
	agent := creds.ResolveAgent(e.Settings())
	httpBody, err := clientsim.BuildNativeClientTurnBody(effModel, effPrompt, agent.UserAgent, false)
	if err != nil {
		return nil, err
	}
	res, err := e.ExecuteResponsesHTTP(ctx, acc, RelayMeta{
		Endpoint:         "/v1/responses",
		ClientProtocol:   ProtocolResponses,
		UpstreamModel:    effModel,
		Stream:           true,
		IsolateProbeSlot: true,
	}, nil, httpBody)
	if err != nil {
		return e.classifyProbeExecError(acc, transport, effModel, err)
	}
	defer res.Close()
	return parseNativeHTTPResponsesProbe(res, effModel, acc.ProxyURL, creds), nil
}

func (e *Engine) classifyProbeExecError(acc AccountRuntimeInfo, transport, effModel string, err error) (*TestAccountResult, error) {
	creds := acc.ResolvedCredentials()
	var hubErr *hubcore.HubError
	if errors.As(err, &hubErr) {
		return nil, err
	}
	var rejected *RefreshError
	if IsAuthRejected(err) && errors.As(err, &rejected) {
		return &TestAccountResult{
			OK:           false,
			StatusCode:   http.StatusUnauthorized,
			Transport:    transport,
			Model:        effModel,
			ErrorCode:    "upstream_auth_rejected",
			ErrorMessage: clipRedactedProbeError(rejected.Message, acc.ProxyURL, creds),
		}, nil
	}
	if IsTransientRefreshError(err) {
		return nil, err
	}
	if st, ok := status.FromError(err); ok && st.Code() == codes.InvalidArgument {
		return nil, err
	}
	return newProbeTransportFailure(acc.ProxyURL, creds, transport, effModel, err), nil
}

func newProbeTransportFailure(proxyURL string, creds AccountCredentials, transport, effModel string, err error) *TestAccountResult {
	code := "transport_error"
	switch {
	case errors.Is(err, bridge.ErrLocalWSCapacity):
		code = "local_ws_capacity"
	case errors.Is(err, bridge.ErrLocalTransport):
		code = "local_bridge_unavailable"
	case errors.Is(err, context.DeadlineExceeded):
		code = "upstream_timeout"
	case errors.Is(err, context.Canceled):
		code = "request_canceled"
	}
	return &TestAccountResult{
		OK:           false,
		StatusCode:   0,
		Transport:    transport,
		Model:        effModel,
		ErrorCode:    code,
		ErrorMessage: clipRedactedProbeError(err.Error(), proxyURL, creds),
	}
}
