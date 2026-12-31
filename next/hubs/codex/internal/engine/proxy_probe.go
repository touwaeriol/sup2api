package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/textutil"
	"github.com/Sub2API-Devs/sup2api/next/subhub/bridge"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// Verdicts of ProxyProbeResult.
const (
	ProxyReachable     = "reachable"      // OpenAI answered through the proxy
	ProxyEdgeBlocked   = "edge_blocked"   // the proxy works, but OpenAI's edge refuses its exit address
	ProxyFailed        = "proxy_error"    // the proxy, or something in its place, did not pass the request on
	ProxyUpstreamError = "upstream_error" // OpenAI answered with a server error
	ProxyInvalid       = "invalid_proxy"  // nothing was sent
)

const (
	proxyProbeHub     = "codex-hub"
	proxyProbeHelper  = "sub2api-codex-cli"
	proxyProbePath    = "/cdn-cgi/trace"
	proxyProbeTimeout = 15 * time.Second
	proxyProbeSeed    = "proxy-test"
)

// ProxyProbeInput names the proxy to test: ProxyURL, or the saved proxy of AccountID when it is empty. AccountID also
// selects the client identity of the request.
type ProxyProbeInput struct {
	ProxyURL  string
	AccountID int64
}

// ProxyProbeResult is what a proxy test found. It holds no credentials.
type ProxyProbeResult struct {
	OK           bool   `json:"ok"`
	Verdict      string `json:"verdict"`
	Hub          string `json:"hub"`
	Helper       string `json:"helper"`
	Target       string `json:"target,omitempty"`
	ProxyDisplay string `json:"proxy_display,omitempty"`
	StatusCode   int    `json:"status_code,omitempty"`
	LatencyMs    int64  `json:"latency_ms,omitempty"`
	ErrorCode    string `json:"error_code,omitempty"`
	Message      string `json:"message,omitempty"`
}

func (r *ProxyProbeResult) set(verdict, code, message string) *ProxyProbeResult {
	r.OK, r.Verdict, r.ErrorCode, r.Message = verdict == ProxyReachable, verdict, code, message
	return r
}

// TestProxy asks OpenAI's usage endpoint, without a login, through the proxy and the transport helper every other call
// uses. Any JSON answer proves the proxy works. Without a proxy it sends nothing: the request would leave directly.
func (e *Engine) TestProxy(ctx context.Context, in ProxyProbeInput) (*ProxyProbeResult, error) {
	if e == nil || e.bridge == nil || e.cfg.ProxyPolicy == nil {
		return nil, &OAuthFlowError{StatusCode: http.StatusServiceUnavailable, Code: "bridge_not_ready", Message: "the proxy test is not available / 代理测试尚不可用"}
	}
	var creds AccountCredentials
	raw := strings.TrimSpace(in.ProxyURL)
	if in.AccountID > 0 {
		acc, err := e.proxyProbeAccount(ctx, in.AccountID)
		if err != nil {
			return nil, err
		}
		creds = acc.ResolvedCredentials()
		raw = cmp.Or(raw, strings.TrimSpace(acc.ProxyURL))
	} else {
		creds.Originator, creds.UserAgent = persona.DefaultLinuxClientIdentity(proxyProbeSeed)
	}

	res := &ProxyProbeResult{Hub: proxyProbeHub, Helper: proxyProbeHelper}
	if raw == "" {
		return res.set(ProxyInvalid, "missing_proxy_url", "proxy_url is empty / 未配置待测代理地址"), nil
	}
	proxyURL, display, err := e.cfg.ProxyPolicy(raw)
	if err != nil || strings.TrimSpace(proxyURL) == "" {
		reason := "invalid proxy URL / 代理地址无效"
		if err != nil {
			reason = redactProxyText(err.Error(), raw)
		}
		return res.set(ProxyInvalid, "invalid_proxy_url", reason), nil
	}
	res.ProxyDisplay = display
	res.Target = e.ep.ChatGPT + proxyProbePath
	return e.runProxyProbe(ctx, res, proxyURL, creds)
}

func (e *Engine) proxyProbeAccount(ctx context.Context, accountID int64) (*AccountRuntimeInfo, error) {
	if e.accounts == nil {
		return nil, ErrAccountNotFound
	}
	acc, err := e.accounts.GetAccount(ctx, accountID)
	if err == nil && acc == nil {
		err = ErrAccountNotFound
	}
	return acc, err
}

func (e *Engine) runProxyProbe(ctx context.Context, res *ProxyProbeResult, proxyURL string, creds AccountCredentials) (*ProxyProbeResult, error) {
	pctx, cancel := context.WithTimeout(ctx, proxyProbeTimeout)
	defer cancel()
	started := time.Now()
	answer, err := e.sendProxyProbe(pctx, res.Target, proxyURL, creds)
	res.LatencyMs = max(time.Since(started).Milliseconds(), 1)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil, ctx.Err()
		}
		code, text := describeProxyProbeError(err)
		return res.set(ProxyFailed, code, text+": "+textutil.Clip(redactProxyText(err.Error(), proxyURL), 300)), nil
	}
	res.StatusCode = answer.status
	return classifyProxyAnswer(res, answer), nil
}

// sendProxyProbe requests a public unauthenticated edge trace endpoint via sub2api-codex-cli
// without Authorization, cookies, or internal private Codex headers.
func (e *Engine) sendProxyProbe(ctx context.Context, target, proxyURL string, creds AccountCredentials) (whamAnswer, error) {
	identity := AccountCredentials{
		InstallationID:      creds.InstallationID,
		UserAgent:           creds.UserAgent,
		Originator:          creds.Originator,
		PinUserAgentVersion: creds.PinUserAgentVersion,
	}
	agent := identity.ResolveAgent(e.Settings())
	headers := map[string]string{
		"user-agent":                       agent.UserAgent,
		"accept":                           "*/*",
		codexprim.InternalTLSProfileHeader: personaTLSProfile(agent.UserAgent, agent.Originator),
	}
	resp, err := e.bridge.DoHTTP(ctx, bridge.CallSpec{
		Ephemeral: true,
		ProxyURL:  proxyURL,
		Method:    http.MethodGet,
		URL:       target,
		Headers:   headers,
	})
	if err != nil {
		return whamAnswer{}, err
	}
	defer resp.Body.Close()
	body, err := readBoundedBody(resp.Body, maxAuxResponseBodyBytes)
	return whamAnswer{status: resp.StatusCode, headers: resp.Header, body: body}, err
}

func redactProxyText(text, proxyURL string) string {
	return RedactRuntimeSecrets(hubcore.ScrubURLCredentials(text, proxyURL), proxyURL, AccountCredentials{})
}

func describeProxyProbeError(err error) (code, text string) {
	lower := strings.ToLower(err.Error())
	switch {
	case errors.Is(err, bridge.ErrLocalTransport):
		return "local_bridge_unavailable", "the local transport bridge is unavailable, the proxy was not tested / 本地传输桥不可用，未能测试代理"
	case errors.Is(err, context.DeadlineExceeded):
		return "proxy_timeout", "the test through the proxy timed out / 经代理测试超时"
	case strings.Contains(lower, "proxy authorization required"), strings.Contains(lower, "proxy authentication required"):
		return "proxy_auth_required", "the proxy requires a login or refused it / 代理需要认证或账号密码错误"
	default:
		return "proxy_connect_failed", "cannot connect through the proxy / 无法经代理建立连接"
	}
}

func isEdgeChallenge(a whamAnswer) bool {
	if hubcore.IsProxyChallenge403(a.status, a.headers, a.body) {
		return true
	}
	// Rate limiting pages of the edge look like its 403 pages.
	return a.status == http.StatusTooManyRequests && hubcore.IsProxyChallenge403(http.StatusForbidden, a.headers, a.body)
}

func isValidProxyProbeBody(a whamAnswer) bool {
	ct := strings.ToLower(a.headers.Get("Content-Type"))
	if strings.Contains(ct, "text/html") {
		return false
	}
	trimmed := strings.TrimSpace(string(a.body))
	if trimmed == "" || strings.HasPrefix(trimmed, "<") {
		return false
	}
	if gjson.ValidBytes(a.body) && gjson.ParseBytes(a.body).IsObject() {
		return true
	}
	return a.status == http.StatusOK && isCloudflareTracePayload(trimmed)
}

func isCloudflareTracePayload(trimmed string) bool {
	hasIP, hasMeta := false, false
	for _, line := range strings.Split(trimmed, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "ip=") && len(line) > 3:
			hasIP = true
		case strings.HasPrefix(line, "h="), strings.HasPrefix(line, "ts="),
			strings.HasPrefix(line, "colo="), strings.HasPrefix(line, "fl="),
			strings.HasPrefix(line, "uag="), strings.HasPrefix(line, "tls="):
			hasMeta = true
		}
	}
	return hasIP && hasMeta
}

func classifyProxyAnswer(res *ProxyProbeResult, a whamAnswer) *ProxyProbeResult {
	switch {
	case a.status == http.StatusProxyAuthRequired:
		return res.set(ProxyFailed, "proxy_auth_required", "proxy authentication required (HTTP 407) / 代理需要认证或账号密码错误（HTTP 407）")
	case isEdgeChallenge(a):
		return res.set(ProxyEdgeBlocked, fmt.Sprintf("proxy_challenge_%d", a.status),
			fmt.Sprintf("proxy connected, but exit IP was blocked by Cloudflare/WAF challenge (HTTP %d) / 代理已连通，但出口 IP 被上游 Cloudflare/WAF 质询拦截（HTTP %d）", a.status, a.status))
	case a.status >= 300 && a.status < 400:
		return res.set(ProxyFailed, "unexpected_proxy_redirect",
			fmt.Sprintf("proxy intercepted request with redirect (HTTP %d) / 代理返回异常重定向（HTTP %d）", a.status, a.status))
	case a.status >= 500:
		return res.set(ProxyUpstreamError, "upstream_5xx",
			fmt.Sprintf("upstream answered with a server error (HTTP %d) / 上游返回服务端错误（HTTP %d）", a.status, a.status))
	case !isValidProxyProbeBody(a):
		return res.set(ProxyFailed, "unexpected_proxy_response", "proxy returned unexpected response (possible captive portal or middlebox) / 代理返回异常响应（疑似认证门户或中间人拦截）")
	case a.status == http.StatusForbidden && strings.Contains(string(a.body), "unsupported_country"):
		return res.set(ProxyEdgeBlocked, "unsupported_region", "proxy connected, but OpenAI does not serve the region of its exit IP (HTTP 403) / 代理已连通，但 OpenAI 不支持其出口 IP 所在地区（HTTP 403）")
	default:
		return res.set(ProxyReachable, "",
			fmt.Sprintf("official upstream reachable via sub2api-codex-cli (HTTP %d) / 经 sub2api-codex-cli 实测官方上游可达（HTTP %d）", a.status, a.status))
	}
}
