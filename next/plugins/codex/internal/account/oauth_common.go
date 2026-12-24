package account

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/textutil"
)

const (
	// KVDeviceNamespace and KVCodexNamespace are caller-scoped login session KV namespaces.
	KVDeviceNamespace = "device_session"
	KVCodexNamespace  = "codex_session"

	deviceSessionTTL = 15 * time.Minute
	codexSessionTTL  = 30 * time.Minute

	codeUpstreamUnavailable = "upstream_unavailable"
	codeProxyRefused        = "proxy_refused"
)

// ErrAuthServerUnreachable marks transport failures when contacting auth.openai.com.
var ErrAuthServerUnreachable = errors.New("cannot reach the OpenAI authorization server / 无法连接 OpenAI 授权服务器")

// RouteCall holds the per-request proxy ticket and form client persona for one login route call.
type RouteCall struct {
	Ticket             string
	Agent              persona.Agent
	FormUserAgent      string
	FormOriginator     string
	FormInstallationID string
}

// ReadCall validates and extracts the proxy ticket, client headers, and optional installation_id from req.
func (s *Service) ReadCall(req *pluginv1.HTTPRequest) (RouteCall, *pluginv1.HTTPResponse) {
	ticket, refused := pluginsdk.RouteProxyTicket(req)
	if refused != nil {
		return RouteCall{}, refused
	}
	var m credMap
	if err := decodeOptionalJSON(req, &m); err != nil {
		return RouteCall{}, errInvalidJSON()
	}
	m.trimStrings()
	if k, code, msg := m.agentError(); k != "" {
		return RouteCall{}, pluginsdk.BadRequest(k, code, msg)
	}
	instID, ok := m.str("installation_id")
	if !ok {
		return RouteCall{}, pluginsdk.BadRequest("installation_id", "pattern", "installation_id must be a string / installation_id 必须是字符串")
	}
	if instID != "" && !codexprim.IsUUIDv4(instID) {
		return RouteCall{}, pluginsdk.BadRequest("installation_id", "pattern", "installation_id must be a valid UUID v4 / installation_id 必须是合法的 UUID v4")
	}
	ua, _ := m.str("user_agent")
	orig, _ := m.str("originator")
	return RouteCall{
		Ticket:             ticket,
		Agent:              (Credentials{UserAgent: ua, Originator: orig}).ResolveAgent(s.settings()),
		FormUserAgent:      ua,
		FormOriginator:     orig,
		FormInstallationID: instID,
	}, nil
}

// StartCall requires an authenticated console caller and extracts RouteCall.
func (s *Service) StartCall(req *pluginv1.HTTPRequest) (RouteCall, *pluginv1.HTTPResponse) {
	if req.GetCaller().GetUserId() <= 0 {
		return RouteCall{}, pluginsdk.Unauthenticated()
	}
	return s.ReadCall(req)
}

type authAnswer struct {
	status int
	body   []byte
}

func (a authAnswer) ok() bool { return a.status >= 200 && a.status <= 299 }

func (a authAnswer) describe(secrets ...string) string {
	detail := OAuthErrorCode(a.body)
	if d := gjson.GetBytes(a.body, "error_description").String(); d != "" {
		detail += ": " + d
	} else if m := gjson.GetBytes(a.body, "error.message").String(); m != "" {
		detail += ": " + m
	}
	detail = RedactSecrets(detail, secrets...)
	if strings.TrimSpace(detail) == "" {
		rawBody := RedactSecrets(strings.TrimSpace(string(a.body)), secrets...)
		detail = textutil.Clip(rawBody, 200)
	}
	return fmt.Sprintf("status %d: %s", a.status, textutil.Clip(detail, 300))
}

// postRawAuth sends an unauthenticated raw HttpClientBuilder POST to auth.openai.com
// matching codex-rs/login/src/device_code_auth.rs:168,188 and login/src/server.rs:810,892:
// NO Originator, NO User-Agent, and NO Accept: application/json (only Content-Type).
func (s *Service) postRawAuth(ctx context.Context, call RouteCall, rawURL, contentType string, body []byte) (authAnswer, error) {
	out, err := pluginsdk.Fetch(ctx, &pluginv1.ExecutionHTTPRequest{
		Method:      http.MethodPost,
		Url:         rawURL,
		Body:        body,
		ProxyTicket: call.Ticket,
		Headers:     map[string]string{"Content-Type": contentType},
	})
	if err != nil {
		return authAnswer{}, err
	}
	if out.GetTransportError() != "" {
		return authAnswer{}, fmt.Errorf("%w: %s", ErrAuthServerUnreachable, out.GetTransportError())
	}
	return authAnswer{status: int(out.GetStatus()), body: out.GetBody()}, nil
}

func (s *Service) postRawAuthJSON(ctx context.Context, call RouteCall, rawURL string, v any) (authAnswer, error) {
	b, _ := json.Marshal(v)
	return s.postRawAuth(ctx, call, rawURL, "application/json", b)
}

// FormPair is one key-value entry in an ordered application/x-www-form-urlencoded body.
type FormPair struct {
	Key string
	Val string
}

// EncodeOrderedForm encodes pairs in exact declaration order.
func EncodeOrderedForm(pairs []FormPair) []byte {
	var sb strings.Builder
	for i, kv := range pairs {
		if i > 0 {
			sb.WriteByte('&')
		}
		sb.WriteString(url.QueryEscape(kv.Key))
		sb.WriteByte('=')
		sb.WriteString(url.QueryEscape(kv.Val))
	}
	return []byte(sb.String())
}

func (s *Service) postRawAuthOrderedForm(ctx context.Context, call RouteCall, rawURL string, pairs []FormPair) (authAnswer, error) {
	return s.postRawAuth(ctx, call, rawURL, "application/x-www-form-urlencoded", EncodeOrderedForm(pairs))
}

// TokenResponse is the JSON payload returned by auth.openai.com/oauth/token.
type TokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	IDToken      string `json:"id_token"`
	ExpiresIn    int64  `json:"expires_in"`
}

func tokenExpiresAt(tr TokenResponse, now time.Time) int64 {
	if tr.ExpiresIn > 0 {
		return now.Unix() + tr.ExpiresIn
	}
	return TokenExpiry(tr.AccessToken)
}

type redeemFailure struct{ code, msg string }

func (s *Service) redeemCode(ctx context.Context, login string, call RouteCall, code, verifier, redirectURI string) (Credentials, *redeemFailure) {
	pairs := []FormPair{
		{Key: "grant_type", Val: "authorization_code"},
		{Key: "client_id", Val: CodexClientID},
		{Key: "code", Val: code},
		{Key: "redirect_uri", Val: redirectURI},
		{Key: "code_verifier", Val: verifier},
	}
	a, err := s.postRawAuthOrderedForm(ctx, call, s.ep.Auth+"/oauth/token", pairs)
	if err != nil {
		errCode, detail := classifySendFailure(err)
		detail = RedactSecrets(detail, code, verifier)
		if errCode == codeProxyRefused {
			s.log().Warn("codex: "+login+" token exchange refused by the core", "error", detail)
			return Credentials{}, &redeemFailure{code: errCode, msg: detail}
		}
		s.log().Warn("codex: "+login+" token exchange failed", "error", detail)
		return Credentials{}, &redeemFailure{code: errCode, msg: "start again / 请重新开始: " + detail}
	}
	if !a.ok() {
		s.log().Warn("codex: "+login+" token exchange refused", "status", a.status, "oauth_error", OAuthErrorCode(a.body))
		return Credentials{}, &redeemFailure{code: "token_exchange_failed", msg: "token exchange failed, start again / 换取令牌失败，请重新开始 (" + a.describe(code, verifier) + ")"}
	}
	var tr TokenResponse
	if err := json.Unmarshal(a.body, &tr); err != nil {
		msg := fmt.Sprintf("unreadable token response / 无法解析令牌响应: %s", RedactSecrets(err.Error(), code, verifier))
		s.log().Warn("codex: "+login+" token answer unusable", "error", msg)
		return Credentials{}, &redeemFailure{code: "token_exchange_failed", msg: msg}
	}
	if strings.TrimSpace(tr.AccessToken) == "" {
		msg := "token response has no access_token / 令牌响应中没有 access_token"
		s.log().Warn("codex: "+login+" token answer unusable", "error", msg)
		return Credentials{}, &redeemFailure{code: "token_exchange_failed", msg: msg}
	}
	return s.credentialsFromToken(tr, call), nil
}

func (s *Service) credentialsFromToken(tr TokenResponse, call RouteCall) Credentials {
	id := ParseJWTIdentity(tr.IDToken, tr.AccessToken)
	instID := call.FormInstallationID
	if instID == "" {
		instID = codexprim.NewUUIDv4()
	}
	ua := strings.TrimSpace(call.FormUserAgent)
	orig := strings.TrimSpace(call.FormOriginator)
	if ua == "" {
		ua = persona.DeterministicLinuxUserAgent(instID)
		if orig == "" {
			orig = persona.DefaultOriginator
		}
	} else if orig == "" {
		orig = cmp.Or(persona.FirstPartyOriginatorFromUserAgent(ua), persona.DefaultOriginator)
	}
	return Credentials{
		AccessToken:      strings.TrimSpace(tr.AccessToken),
		RefreshToken:     strings.TrimSpace(tr.RefreshToken),
		IDToken:          strings.TrimSpace(tr.IDToken),
		ExpiresAt:        tokenExpiresAt(tr, s.now()),
		Email:            id.Email,
		PlanType:         id.PlanType,
		ChatGPTAccountID: id.AccountID,
		InstallationID:   instID,
		UserAgent:        ua,
		Originator:       orig,

		SubscriptionActiveUntil: id.SubscriptionActiveUntil,
	}
}

func classifySendFailure(err error) (code, detail string) {
	if errors.Is(err, ErrAuthServerUnreachable) {
		return codeUpstreamUnavailable, err.Error()
	}
	return codeProxyRefused, status.Convert(err).Message()
}

func sendFailedResponse(err error) *pluginv1.HTTPResponse {
	code, detail := classifySendFailure(err)
	if code == codeProxyRefused {
		return flowError(code, refusedMessage(detail))
	}
	return upstreamError(code, detail)
}

func refusedMessage(reason string) string {
	return "the request was not sent; check the proxy in the account form and try again / 这次请求没有发出，请检查账号表单里的代理后重试: " + reason
}

func refusedRestartMessage(reason string) string {
	return "the request was not sent; check the proxy in the account form and start again / 这次请求没有发出，请检查账号表单里的代理后重新开始: " + reason
}

func randomToken(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
