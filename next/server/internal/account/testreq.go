package account

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"

	"gorm.io/gorm"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/execfetch"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/netguard"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/perm"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store/model"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/usagerules"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/x"
)

// TestResult is returned by POST /accounts/:id/test.
type TestResult struct {
	OK              bool              `json:"ok"`
	Status          int               `json:"status"`
	LatencyMs       int64             `json:"latency_ms"`
	Message         string            `json:"message"`
	ErrorCode       string            `json:"error_code,omitempty"`
	ErrorSource     string            `json:"error_source,omitempty"`
	ResponseHeaders map[string]string `json:"response_headers,omitempty"`
	// Model actually requested: the model the plugin reported, else the
	// requested model after the account's mapping.
	Model string `json:"model,omitempty"`
	// RequestedModel is the model the caller chose, before the account's
	// mapping; empty when none was given (the plugin's default).
	RequestedModel string `json:"requested_model"`
	// Protocol is the protocol the plugin tested (its usage_protocol); empty
	// when it named none or failed to build the request.
	Protocol string `json:"protocol,omitempty"`
	// Upstream is the address the test reached, without query or fragment:
	// they may carry the credential (Gemini style "?key=...").
	Upstream string `json:"upstream,omitempty"`
	// Body is a prefix of the upstream response, on success and on failure.
	Body string `json:"body,omitempty"`
	// Usage holds the token counts the platform's usage rules found in the
	// response; nil when the plugin named no usage protocol, the rules do not
	// cover JSON responses or nothing was found.
	Usage *TestUsage `json:"usage,omitempty"`
	// Reason is the plugin's explanation of a local/transport failure.
	Reason string `json:"reason,omitempty"`
	// Effect is the account effect the plugin would apply in the gateway:
	// "cooldown", "disable" or empty. Shown to the operator only: a test
	// never changes the account (see classifyTest).
	Effect string `json:"effect,omitempty"`
	// Warnings do not fail the test but tell that client calls would still
	// fail, such as a model without a price (CONTRACTS §122.5).
	Warnings []TestWarning `json:"warnings,omitempty"`
	// upstreamStatus is the status the upstream itself answered (0 = none):
	// Status may be one the plugin gave its answer.
	upstreamStatus int
}

// TestUsage is the token usage read from a test response. Fields follow the
// usage rule names (manifest.Usage*); cache_creation_tokens is the total
// cache write (5 minute + 1 hour entries).
type TestUsage struct {
	InputTokens         int64 `json:"input_tokens,omitempty"`
	OutputTokens        int64 `json:"output_tokens,omitempty"`
	CacheReadTokens     int64 `json:"cache_read_tokens,omitempty"`
	CacheCreationTokens int64 `json:"cache_creation_tokens,omitempty"`
}

const (
	// maxTestBody is read from the upstream test response so short streaming
	// SSE test replies (up to 64 KiB) drain cleanly through `data: [DONE]`
	// without abruptly closing the socket mid-stream, while maxTestBodyOut is
	// reported back (the whole read prefix is used for usage extraction).
	maxTestBody    = 64 << 10
	maxTestBodyOut = 4 << 10
	// classifyTimeout bounds the ClassifyError call of a failed test; it
	// ends with the test when the caller leaves.
	classifyTimeout = 5 * time.Second
)

func (s *Service) test(c *gin.Context) {
	ctx := c.Request.Context()
	id, ok := httpapi.PathID(c, "id")
	if !ok {
		return
	}
	requested, err := requestedTestModel(c)
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	a, err := s.loadIn(ctx, id, perm.AccountTest)
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	bt, ok := s.accountType(a.PluginKey, a.Type)
	if !ok || bt.Client == nil {
		httpapi.Fail(c, core.ErrPluginUnavailable.WithMessage(t(ctx,
			"the plugin providing this account type is not enabled", "提供该账号类型的插件未启用")))
		return
	}
	plain, err := s.decrypt(a.PluginKey, a.CredEnc)
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	accountTest{s: s, c: c, a: a, bt: bt, plain: plain}.run(requested)
}

// requestedTestModel is the model the body of a test request names, ""
// for none.
func requestedTestModel(c *gin.Context) (string, error) {
	var in struct {
		Model string `json:"model"`
	}
	if raw, err := c.GetRawData(); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return "", core.ErrInvalidArgument.WithMessage(err.Error())
		}
	}
	return strings.TrimSpace(in.Model), nil
}

// LastTest is the last console test of an account (CONTRACTS §50), shown
// as last_test in the account views.
type LastTest struct {
	At        time.Time `json:"at"`
	OK        bool      `json:"ok"`
	LatencyMs int64     `json:"latency_ms"`
	// Model actually requested (TestResult.model).
	Model string `json:"model"`
	// Protocol tested (TestResult.protocol); "" when unknown.
	Protocol string `json:"protocol,omitempty"`
	// Message is, on success, the warnings (§122.5), usually none; on failure
	// the plugin's reason, else the upstream message; at most
	// maxLastTestMessage bytes (lastTestMessage).
	Message     string `json:"message"`
	Status      *int   `json:"status,omitempty"`
	ErrorCode   string `json:"error_code,omitempty"`
	ErrorSource string `json:"error_source,omitempty"`
}

const (
	maxLastTestMessage = 512
	recordTestTimeout  = 5 * time.Second
)

// recordTest stores the outcome as the account's last test. Like the test
// itself it changes nothing the gateway uses (no updated_at, no account
// broadcast); a failed write is only logged. A test has no time limit of its
// own: it runs until the upstream answers or the caller leaves (CONTRACTS
// §15.9); one the caller ended says nothing about the account and is not
// recorded.
func (s *Service) recordTest(ctx context.Context, id int64, res TestResult) {
	if ctx.Err() != nil {
		return
	}
	msg := lastTestMessage(res)
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTestTimeout)
	defer cancel()
	// updated_at stays.
	if err := store.G(wctx, s.d.DB.Gorm).Model(&model.Account{}).Where("id = ?", id).Updates(map[string]any{
		"last_test_at": gorm.Expr("now()"), "last_test_ok": res.OK, "last_test_latency_ms": min(res.LatencyMs, math.MaxInt32),
		"last_test_model": res.Model, "last_test_message": msg, "last_test_status": res.Status,
		"last_test_error_code": cutBytes(res.ErrorCode, 128), "last_test_error_source": res.ErrorSource,
		"last_test_protocol": res.Protocol,
	}).Error; err != nil {
		slog.WarnContext(ctx, "account: record last test", "account_id", id, "err", err)
	}
}

// cutBytes returns at most n bytes of s, cut at a rune boundary.
func cutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for !utf8.ValidString(s) && len(s) > 0 {
		s = s[:len(s)-1]
	}
	return s
}

// runTest sends the request the plugin built through eg, the egress of the
// account's row the caller just read, and reports what came back: the
// status and latency, the model and (credential-free) address it reached, a
// prefix of the response body, the token usage the platform's rules find in
// it and, for a failure, the plugin's classification, on the endpoint tp
// tests the protocol the plugin tested on.
func (s *Service) runTest(ctx context.Context, bt core.AccountTypeBinding, acct *pluginv1.Account,
	eg core.Egress, model string, tr *pluginv1.BuildTestRequestResponse, tp testProtocolSet) TestResult {
	res := TestResult{Model: cmp.Or(strings.TrimSpace(tr.GetModel()), model), Protocol: strings.TrimSpace(tr.GetUsageProtocol()),
		ErrorCode: "invalid_test_request", ErrorSource: "gateway"}
	req := s.testRequest(ctx, &res, bt.Plugin.Key, eg, tr)
	if req == nil {
		return res
	}
	target := s.testedEndpoint(bt, tp, res.Protocol)
	meta := &pluginv1.RequestMeta{Model: res.Model, Protocol: res.Protocol, UpstreamEndpoint: target.Endpoint.ID}
	start := time.Now()
	resp, err := s.guardedClient(bt.Plugin.Key, eg, false).Do(req)
	res.LatencyMs = time.Since(start).Milliseconds()
	if err != nil {
		res.transportFailed(err)
		res.Reason, res.Effect, _ = s.classifyTest(ctx, bt, acct, meta, 0, nil, nil, res.Message)
		return res
	}
	defer resp.Body.Close()
	res.upstreamStatus = resp.StatusCode
	snippet, _ := io.ReadAll(io.LimitReader(resp.Body, maxTestBody))
	if res.answered(resp.StatusCode, resp.Header, snippet) {
		res.Usage = testUsage(target, snippet)
		return res
	}
	if reason, effect, local := s.classifyTest(ctx, bt, acct, meta, resp.StatusCode, resp.Header, snippet, ""); local {
		res.ErrorSource = "gateway"
		res.Reason, res.Effect = reason, effect
	}
	return res
}

// testRequest is the HTTP request of the test the plugin built (tr), nil
// when it is not to be sent, which res then says why.
func (s *Service) testRequest(ctx context.Context, res *TestResult, pluginKey string, eg core.Egress, tr *pluginv1.BuildTestRequestResponse) *http.Request {
	u, err := url.Parse(tr.GetUrl())
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		res.Message = "plugin built an invalid test URL"
		return nil
	}
	res.Upstream = upstreamAddr(u)
	if err := s.guardUpstream(ctx, pluginKey, u, eg.Proxied); err != nil {
		res.Message, res.ErrorCode = err.Error(), "upstream_validation_failed"
		return nil
	}
	var body io.Reader
	if tr.GetBodyJson() != "" {
		body = strings.NewReader(tr.GetBodyJson())
	}
	req, err := http.NewRequestWithContext(ctx, cmp.Or(strings.ToUpper(tr.GetMethod()), http.MethodPost), u.String(), body)
	if err != nil {
		res.Message = transportError(res.Upstream, err)
		return nil
	}
	for k, v := range tr.GetHeaders() {
		req.Header.Set(k, v)
	}
	if body != nil && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	return req
}

// transportFailed fills res from a test that got no answer: the transport
// error, or the gateway's refusal of the connection.
func (res *TestResult) transportFailed(err error) {
	res.Message = transportError(res.Upstream, err)
	res.ErrorCode, res.ErrorSource = "transport_error", "transport"
	var known *core.Error
	if errors.As(err, &known) {
		res.Message, res.ErrorCode, res.ErrorSource = known.Message, known.Code, "gateway"
		if reason, ok := known.Details["reason"].(string); ok && reason != "" {
			res.ErrorCode = reason
		}
	}
}

// answered fills res from the answer a test got - the status, the provider
// headers of header, a prefix of the body - and reports whether the test
// passed. A failed one carries the body as its message and the error code
// the body names: the HTTP status is reported separately, and no code is
// invented for a body without one.
func (res *TestResult) answered(status int, header http.Header, snippet []byte) bool {
	res.OK = status >= 200 && status < 300
	res.Status = status
	res.ResponseHeaders = map[string]string{}
	for k, values := range core.ProviderHeaders(header) {
		if len(res.ResponseHeaders) >= 32 {
			break
		}
		if len(values) > 0 && len(values[0]) <= 1024 {
			res.ResponseHeaders[strings.ToLower(k)] = values[0]
		}
	}
	res.Body = truncate(strings.TrimSpace(string(snippet)), maxTestBodyOut)
	res.ErrorCode, res.ErrorSource = "", ""
	if res.OK {
		return true
	}
	res.ErrorSource = "response"
	res.Message = cmp.Or(truncate(string(snippet), 1024), http.StatusText(status), strconv.Itoa(status))
	for _, path := range []string{"error.code", "error.type", "code"} {
		code := gjson.GetBytes(snippet, path)
		if (code.Type == gjson.String || code.Type == gjson.Number) && code.String() != "" {
			res.ErrorCode = cutBytes(code.String(), 128)
			break
		}
	}
	return false
}

// upstreamAddr renders the address a test reached without the query and
// fragment: they may carry the credential (a Gemini style "?key=...") and
// this value is shown in the console.
func upstreamAddr(u *url.URL) string {
	return (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}).String()
}

// transportError renders a transport failure with the credential-free
// address instead of the request URL net/http puts in the message (it keeps
// the query, which may carry the key). The plugin classifying the failure
// sees the same text, since it may repeat it in its reason. A dial the
// private-address guard refused reads as netguard.ErrPrivate: its message
// names the address the proxy or upstream host resolved to, which the caller
// may not see (M3).
func transportError(addr string, err error) string {
	var ue *url.Error
	prefix := ""
	if errors.As(err, &ue) {
		prefix, err = strings.TrimSpace(ue.Op+" "+addr)+": ", ue.Err
	}
	if errors.Is(err, netguard.ErrPrivate) {
		err = netguard.ErrPrivate
	}
	return prefix + err.Error()
}

// testUsage reads the token counts of a successful test response by the
// usage rules of the endpoint t it was tested on (CONTRACTS §156), resolved
// exactly like the gateway resolves a route's (usagerules.For). Only
// non-streaming JSON responses are covered: anything unknown or unparsable,
// or no endpoint (testedEndpoint found none), yields nil, which never fails
// the test.
func testUsage(t core.EndpointTarget, body []byte) *TestUsage {
	protocol := t.Endpoint.Protocol
	if protocol == "" || len(body) == 0 {
		return nil
	}
	acc := usagerules.New(usagerules.For(t.Platform, &t.Endpoint, t.Definition, protocol))
	if !acc.HasJSON() {
		return nil
	}
	acc.ApplyJSON(body)
	tk := acc.Tokens()
	if tk == (core.UsageTokens{}) {
		return nil
	}
	return &TestUsage{
		InputTokens:         tk.Input,
		OutputTokens:        tk.Output,
		CacheReadTokens:     tk.CacheRead,
		CacheCreationTokens: tk.CacheCreation + tk.CacheCreation1h,
	}
}

// classifyTest asks the plugin what a failed test means and returns the
// reason and the account effect it would have in the gateway ("cooldown",
// "disable" or empty), and whether the failure is local. meta names the
// protocol the plugin tested (its usage_protocol), whose failure rules
// apply, and the endpoint it was tested on.
//
// It deliberately applies NO side effect: a console test never puts the
// account into cooldown and never disables it (that is the gateway's
// scheduling decision, gateway.call.classify); the effect is reported for
// display only. Plugins that do not implement ClassifyError, or fail, leave
// both values empty.
func (s *Service) classifyTest(ctx context.Context, bt core.AccountTypeBinding, acct *pluginv1.Account,
	meta *pluginv1.RequestMeta, status int, header http.Header, body []byte, transportErr string) (reason, effect string, local bool) {
	cctx, cancel := context.WithTimeout(ctx, classifyTimeout)
	defer cancel()
	cls, err := bt.Client.ClassifyError(cctx, &pluginv1.ClassifyErrorRequest{
		Meta: meta, Account: acct, Status: int32(status), Headers: execfetch.FirstHeaderValues(header),
		BodyPrefix: core.ClassifyPrefix(body), TransportError: transportErr,
	})
	if err != nil || cls == nil {
		slog.DebugContext(ctx, "account: test classification unavailable", "plugin", bt.Plugin.Key, "err", err)
		return "", "", false
	}
	reason, effect = classifiedEffect(cls)
	return reason, effect, cls.GetLocalFailure()
}

// classifiedEffect is the reason of a classification and the account effect
// it would have in the gateway, for display.
func classifiedEffect(cls *pluginv1.ClassifyErrorResponse) (reason, effect string) {
	switch cls.GetAccountEffect() {
	case pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_COOLDOWN:
		effect = "cooldown"
	case pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_DISABLE:
		effect = "disable"
	}
	return truncate(cls.GetReason(), 512), effect
}

func truncate(s string, n int) string { return x.TruncateEllipsis(s, n) }

// guardUpstream refuses the target of a request plugin pluginKey described
// and the core sends (test account, fetch models, quota query, refresh,
// SendAccountRequest): one the administrator's plugin network access does
// not let the plugin reach (core.CheckPluginNetwork, CONTRACTS §113), then a
// non-public host by the gateway's rule (netguard.CheckHostVia): a direct
// connection checks the resolved addresses; through a proxy, which receives
// the name, only a literal private address is refused and nothing is
// resolved here. SUB2API_GATEWAY_ALLOW_PRIVATE_UPSTREAM lifts the latter as
// it does for the gateway.
func (s *Service) guardUpstream(ctx context.Context, pluginKey string, u *url.URL, proxied bool) error {
	if ce := core.CheckPluginNetwork(ctx, s.d.NetworkAccess, pluginKey, u); ce != nil {
		return ce
	}
	if s.d.AllowPrivateUpstream {
		return nil
	}
	return netguard.CheckHostVia(ctx, u.Hostname(), proxied, netguard.DefaultLookup)
}

// guardedClient returns a shallow copy of eg.Client that re-runs guardUpstream
// on every redirect hop, or returns the redirect response directly when
// noRedirects is set.
func (s *Service) guardedClient(pluginKey string, eg core.Egress, noRedirects bool) *http.Client {
	c := *eg.Client
	if noRedirects {
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		return &c
	}
	prev := c.CheckRedirect
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		if err := s.guardUpstream(req.Context(), pluginKey, req.URL, eg.Proxied); err != nil {
			return err
		}
		if prev != nil {
			return prev(req, via)
		}
		return nil
	}
	return &c
}
