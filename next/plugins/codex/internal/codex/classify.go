package codex

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/classify"
)

// Cooldowns (docs/PLUGIN-CODEX.md §4).
const (
	// authCooldown keeps an account whose access token was refused out of
	// scheduling while the core renews the token (refresh, CONTRACTS §48).
	authCooldown = 5 * time.Minute
	// serverErrorCooldown is the cooldown of a 408 / 5xx / transport failure.
	serverErrorCooldown = 10 * time.Second
)

const (
	// codeCodexUsageLimit is the error type the Codex backend reports for a
	// usage limit; it is passed on to the client as the error code.
	codeCodexUsageLimit = "usage_limit_reached"
	// usageLimitReason is the reason of a used-up usage window.
	usageLimitReason = "Codex usage limit reached"
	// reauthorizeHint ends the reason of a refused token. Reasons are plain
	// English, like the SDK's own (classify).
	reauthorizeHint = "; refresh the token or authorize the account again"
)

// policy classifies the failures of the plugin's accounts. The first
// matching rule wins; an unmatched 4xx is the client's request and is
// returned as is. For a known 403 code, a usage limit or spend cap 429 or a
// 429 showing a used-up usage window ClassifyError puts its own rule first.
var policy = classify.Policy{
	Parse:     parseError,
	ErrorType: errorType,
	Detail:    classify.DetailCodeMessage,
	Rules: []classify.Rule{
		// WebSocket session errors (wsSessionCodes) are the connection's,
		// not the account's: back to the client, which starts a new
		// connection (or falls back to HTTP) and sends the whole request.
		{When: classify.CodeIn(wsSessionCodes...), Return: true, Reason: "upstream WebSocket session error (%d)"},
		// A CDN / WAF page is not the account's fault.
		classify.EdgeBlock(),
		// A refused access token: usually expired; the core renews it.
		{When: classify.Status(http.StatusUnauthorized), Effect: classify.Cooldown, Cooldown: authCooldown, Reason: "upstream rejected the access token (%d)" + reauthorizeHint},
		// A 403 of another code (known codes: forbiddenRules): another
		// account, no account effect; the core's own rules decide what it
		// does to the account (docs/PLUGIN-CODEX.md §46).
		{When: classify.Status(http.StatusForbidden), Reason: "upstream refused the account (%d), unknown reason / 上游拒绝了账号，原因未知"},
		// Any other 429 goes back to the client as is: no cooldown, no
		// disable (only a used-up usage window, a usage limit or a spend cap
		// takes an account out).
		{When: classify.Status(http.StatusTooManyRequests), Return: true, Reason: "upstream 429 without a used-up usage window"},
		classify.ServerErrors(serverErrorCooldown),
	},
}

// wsSessionCodes are the WebSocket errors the Codex CLI recovers from on a
// new connection (codex-rs codex-api/src/endpoint/responses_websocket.rs):
// previous_response_not_found (the continuation is not on this connection;
// sub2api-codex-cli also answers it locally for a response id of another
// connection) and websocket_connection_limit_reached (the 60-minute
// connection limit) are retried with a full request, and
// websocket_message_too_large (sub2api-codex-cli refusing a message above
// the handshake's x-codex-websocket-max-message-bytes) makes the client fall
// back to HTTP. None of them cools the account down.
var wsSessionCodes = []string{"previous_response_not_found", "websocket_connection_limit_reached", "websocket_message_too_large"}

// markWSSession flags the WebSocket session errors (wsSessionCodes) as
// local failures: the connection's, not the account's, so neither the
// administrator's status rules (a 400 or 413 auto-disable rule) nor the
// account's health statistics count them.
func markWSSession(resp *pluginv1.ClassifyErrorResponse, in *pluginv1.ClassifyErrorRequest) *pluginv1.ClassifyErrorResponse {
	if in.GetStatus() > 0 && slices.Contains(wsSessionCodes, parseError(in.GetBodyPrefix()).Code) {
		resp.LocalFailure = true
	}
	return resp
}

// sharedStateUnavailable is the error type sub2api-codex-cli answers (HTTP
// 503) when it cannot read or update the shared account state before a
// request (statesvc.go): nothing was sent upstream.
const sharedStateUnavailable = "codex_shared_state_unavailable"

// isSharedStateUnavailable reports the helper's refusal for its shared
// state inside an open WebSocket: the 503 error event. A refusal before
// anything went upstream (HTTP, a WebSocket handshake) never gets here: the
// core recognises it (core.ErrUpstreamTransportLocal, CONTRACTS §157.9), as
// it does the helper's connection limits.
func isSharedStateUnavailable(in *pluginv1.ClassifyErrorRequest) bool {
	return in.GetStatus() == http.StatusServiceUnavailable && parseError(in.GetBodyPrefix()).Type == sharedStateUnavailable
}

// sharedStateFailure classifies the helper's shared state refusal as a
// platform failure: the account is not cooled down, not disabled and its
// health is untouched (local_failure keeps the administrator's status rules
// and the statistics off it).
func sharedStateFailure() *pluginv1.ClassifyErrorResponse {
	return &pluginv1.ClassifyErrorResponse{
		Action:          pluginv1.ClassifyErrorResponse_ACTION_FAILOVER,
		LocalFailure:    true,
		Reason:          "sub2api-codex-cli shared state store unavailable",
		ClientStatus:    http.StatusServiceUnavailable,
		ClientErrorCode: sharedStateUnavailable,
		ClientMessage:   "shared state store unavailable, please retry later",
	}
}

// ClassifyError implements pluginsdk.Platform. The upstream error code is
// passed on to the client (client_error_code) when it is a plain code.
//
// A usage limit or spend cap 429 and a 429 whose headers show a used-up
// usage window move the request to another account and disable this one
// until the reset they name (terminalLimit, classifyLimit): automatic_state
// DISABLE, which the core applies with or without a published failure
// policy (CONTRACTS §69) and undoes by itself at that time, and a cooldown
// where the account may not be disabled. A 403 of a known code is only
// classified (forbiddenRules, classify_terminal.go): no cooldown, no
// disable. The windows themselves reach the console through the core's
// sampling of the declared headers (CONTRACTS §44.3), not through this
// answer.
func (p *Plugin) ClassifyError(_ context.Context, in *pluginv1.ClassifyErrorRequest) (*pluginv1.ClassifyErrorResponse, error) {
	if isSharedStateUnavailable(in) {
		return sharedStateFailure(), nil
	}
	now := p.now()
	e := parseError(in.GetBodyPrefix())
	if rule, code, ok := forbiddenRule(in, e); ok {
		resp := withClientCode(policy.With(rule).Classify(now, in), in)
		if clientCode.MatchString(code) {
			resp.ClientErrorCode = code // also when only x-error-json names it
		}
		return resp, nil
	}
	l, ok := p.terminalLimit(in, e, now)
	if !ok {
		until, full := p.usedUpUntil(in, now)
		if !full {
			return withClientCode(markWSSession(policy.Classify(now, in), in), in), nil
		}
		l = limit{reason: usageLimitReason, until: until, src: "x-codex window reset"}
	}
	return withClientCode(classifyLimit(in, l, now), in), nil
}

// withClientCode passes the upstream error code on to the client as
// client_error_code when it is a plain code (a usage limit reports it as the
// error type), with the status it stands for (clientStatuses).
func withClientCode(resp *pluginv1.ClassifyErrorResponse, in *pluginv1.ClassifyErrorRequest) *pluginv1.ClassifyErrorResponse {
	e := parseError(in.GetBodyPrefix())
	code := e.Code
	if code == "" && e.Type == codeCodexUsageLimit {
		code = e.Type
	}
	if clientCode.MatchString(code) {
		resp.ClientErrorCode = code
	}
	if status, ok := clientStatuses[code]; ok {
		resp.ClientStatus = status
	}
	return resp
}

// clientStatuses are the client's statuses of Codex backend error codes whose
// own status says less: an overloaded backend fails a stream it opened (the
// core answers it as a 500) or answers 5xx, and is 529, the "overloaded"
// status clients retry on (docs/PLUGIN-CODEX.md §24). The classification
// (cooldown, failover) stays the one of the upstream status.
var clientStatuses = map[string]int32{"server_is_overloaded": statusOverloaded}

// statusOverloaded is the non-standard "overloaded" HTTP status.
const statusOverloaded = 529

// clientCode is the shape the host accepts for client_error_code.
var clientCode = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,63}$`)

// parseError reads an OpenAI-style error body ({"error":{"message","type",
// "code"}}), a plain {"error":"..."}, a {"detail":"..."} or a
// {"detail":{"message","code"}} answer.
func parseError(body []byte) classify.Error {
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return classify.Error{}
	}
	e := gjson.GetBytes(body, "error")
	switch {
	case e.IsObject():
		return classify.Error{Message: e.Get("message").String(), Type: e.Get("type").String(), Code: e.Get("code").String()}
	case e.Type == gjson.String:
		return classify.Error{Message: e.String()}
	}
	switch d := gjson.GetBytes(body, "detail"); {
	case d.Type == gjson.String:
		return classify.Error{Message: d.String()}
	case d.IsObject():
		return classify.Error{Message: d.Get("message").String(), Code: d.Get("code").String()}
	}
	return classify.Error{Message: gjson.GetBytes(body, "message").String(), Code: gjson.GetBytes(body, "code").String()}
}

func errorType(in *classify.Input) string {
	switch {
	case in.Status == http.StatusUnauthorized:
		return "authentication_error"
	case in.Status == http.StatusForbidden:
		return "permission_error"
	case in.Status == http.StatusTooManyRequests:
		return "rate_limit_error"
	case in.Status == 0 || in.Status >= 500:
		return "server_error"
	case in.Error.Type != "" && strings.HasSuffix(in.Error.Type, "_error"):
		return in.Error.Type
	default:
		return "invalid_request_error"
	}
}
