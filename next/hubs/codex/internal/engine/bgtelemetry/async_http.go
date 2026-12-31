package bgtelemetry

import (
	"cmp"
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

func (s *AsyncSender) isControlIdle() bool {
	s.ctrlMu.Lock()
	defer s.ctrlMu.Unlock()
	return s.ctrlActive <= 0
}

func (s *AsyncSender) waitControlIdle(ctx context.Context) error {
	s.ctrlMu.Lock()
	if s.ctrlActive <= 0 {
		s.ctrlMu.Unlock()
		return nil
	}
	ch := make(chan struct{})
	s.ctrlWaiters = append(s.ctrlWaiters, ch)
	s.ctrlMu.Unlock()
	remove := func() {
		s.ctrlMu.Lock()
		if idx := slices.Index(s.ctrlWaiters, ch); idx >= 0 {
			s.ctrlWaiters = slices.Delete(s.ctrlWaiters, idx, idx+1)
		}
		s.ctrlMu.Unlock()
	}
	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		remove()
		return ctx.Err()
	case <-s.bgCtx.Done():
		remove()
		return s.bgCtx.Err()
	}
}

// WaitIdle waits until both the control pool and background HTTP pool are completely idle.
func (s *AsyncSender) WaitIdle(ctx context.Context) error {
	for range 8 {
		if err := s.waitControlIdle(ctx); err != nil {
			return err
		}
		if err := s.httpPool.waitIdle(ctx, s.bgCtx); err != nil {
			return err
		}
		if s.isControlIdle() && s.httpPool.isIdle() {
			return nil
		}
	}
	return nil
}

// ChatGPTURL joins path onto the configured ChatGPT base URL.
func (s *AsyncSender) ChatGPTURL(path string) string {
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return s.chatgptBase + path
}

// StatsigBootstrapURL returns `/api/codex/statsig/bootstrap` on CodexApi hosts and `/backend-api/wham/statsig/bootstrap` on ChatGptApi hosts.
func (s *AsyncSender) StatsigBootstrapURL() string {
	if s.codexAPIPathStyle {
		return s.ChatGPTURL("/api/codex/statsig/bootstrap")
	}
	return s.ChatGPTURL("/backend-api/wham/statsig/bootstrap")
}

// StatsigInitializeURL formats `{StatsigAPI}/v1/initialize?k=...&st=rust-client&sv=0.1.1&t=...&sid=...`.
func (s *AsyncSender) StatsigInitializeURL(nowMs int64, sessionID string) string {
	return s.statsigAPI + "/v1/initialize?k=" + url.QueryEscape(codexprim.BundledStatsigClientKey) +
		"&st=" + StatsigSDKType + "&sv=" + StatsigSDKVersion +
		"&t=" + strconv.FormatInt(nowMs, 10) + "&sid=" + url.QueryEscape(sessionID)
}

// SendAccountRequest executes a background HTTP request via pluginsdk.SendAccountRequest
// under the global 32-request semaphore and merges ChatGPT Set-Cookie responses into simstate.
func (s *AsyncSender) SendAccountRequest(ctx context.Context, req *pluginv1.SendAccountRequestRequest, timeout time.Duration) (*pluginv1.ExecutionHTTPResponse, error) {
	if s.host == nil {
		return nil, pluginsdk.ErrHostNotReady
	}
	s.sendMu.RLock()
	defer s.sendMu.RUnlock()
	if s.shuttingDown.Load() || !s.IsTelemetryEnabled() || s.bgCtx.Err() != nil {
		return nil, context.Canceled
	}
	select {
	case s.globalHTTPSem <- struct{}{}:
		defer func() { <-s.globalHTTPSem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.bgCtx.Done():
		return nil, context.Canceled
	}
	if s.shuttingDown.Load() || !s.IsTelemetryEnabled() || s.bgCtx.Err() != nil {
		return nil, context.Canceled
	}

	req.Background = true
	if req.Headers == nil {
		req.Headers = make(map[string]string, 1)
	}
	if req.Headers[codexprim.InternalTLSProfileHeader] == "" {
		req.Headers[codexprim.InternalTLSProfileHeader] = (persona.Persona{}).TLSProfile()
	}
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	rctx, cancel := context.WithTimeout(ctx, timeout)
	stopCancel := context.AfterFunc(s.bgCtx, cancel)
	defer func() {
		stopCancel()
		cancel()
	}()
	resp, err := pluginsdk.SendAccountRequest(rctx, s.host, req)
	logBackgroundHTTPFailure(req, resp, err)
	if err == nil && resp != nil && req.GetAccountId() > 0 && simstate.IsChatGPTCookieTarget(req.GetUrl(), s.chatgptHost) {
		if setCookies := codexprim.ExtractSetCookieHeaders(resp.GetHeaders()); len(setCookies) > 0 {
			proxyFP := "direct"
			// The host names another context when the proxy changed after the request was built.
			rawObs := cmp.Or(resp.GetHeaders()[ObsHeaderName], req.GetHeaders()[ObsHeaderName])
			if obsCtx, ok := simstate.ParseObsContext(rawObs); ok && obsCtx.ProxyFP != "" {
				proxyFP = obsCtx.ProxyFP
			}
			s.stateMgr.ApplyCookieUpdatesForURL(rctx, req.GetAccountId(), proxyFP, req.GetUrl(), setCookies, s.store.Now())
		}
	}
	return resp, err
}

// BuildWhamHeaders constructs background ChatGPT / wham headers with URL-scoped cookies.
func (s *AsyncSender) BuildWhamHeaders(
	ctx context.Context,
	accountID int64,
	auth accountAuthSnapshot,
	targetURL, reqKind string,
	withOriginator, useWhamUA bool,
) map[string]string {
	ua := auth.Persona.UserAgent
	if useWhamUA && auth.Persona.WhamUserAgent != "" {
		ua = auth.Persona.WhamUserAgent
	}
	h := map[string]string{
		"user-agent":                       ua,
		"authorization":                    "Bearer " + auth.AccessToken,
		"accept":                           "*/*",
		ObsHeaderName:                      (simstate.ObsContext{AccountID: accountID, ProxyFP: auth.ProxyFP, RequestKind: reqKind}).Encode(),
		codexprim.InternalTLSProfileHeader: auth.Persona.TLSProfile(),
	}
	if withOriginator {
		h["originator"] = cmp.Or(auth.Persona.Originator, codexprim.DefaultOriginator)
	}
	if auth.ChatGPTAccountID != "" {
		h["chatgpt-account-id"] = auth.ChatGPTAccountID
	}
	if auth.FedRAMP {
		h[FedRAMPHeaderName] = "true"
	}
	if simstate.IsChatGPTCookieTarget(targetURL, s.chatgptHost) {
		if c := s.stateMgr.LoadCookieJar(ctx, accountID, auth.ProxyFP).HeaderValueForURL(targetURL, s.store.Now()); c != "" {
			h["cookie"] = c
		}
	}
	return h
}

// PostOTLPMetrics sends an OTLP/HTTP JSON payload to Statsig without any OAuth token or ChatGPT cookies.
func (s *AsyncSender) PostOTLPMetrics(ctx context.Context, accountID int64, p persona.Persona, body []byte) (*pluginv1.ExecutionHTTPResponse, error) {
	if !s.IsTelemetryEnabled() {
		return nil, context.Canceled
	}
	headers := map[string]string{
		StatsigOTLPAPIKeyHeader:            StatsigOTLPAPIKey,
		"content-type":                     "application/json",
		"user-agent":                       OtelExporterUA,
		"accept":                           "*/*",
		ObsHeaderName:                      (simstate.ObsContext{AccountID: accountID, ProxyFP: p.EffectiveProxyFP(), RequestKind: "otlp_metrics"}).Encode(),
		codexprim.InternalTLSProfileHeader: p.TLSProfile(),
	}
	return s.SendAccountRequest(ctx, &pluginv1.SendAccountRequestRequest{
		AccountId: accountID, Method: http.MethodPost, Url: s.statsigOTLP,
		Headers: headers, Body: body, Background: true,
	}, 15*time.Second)
}

// InvalidateAccountEnabledCache clears the 3s account-enabled singleflight cache ([P1] F-07).
func (s *AsyncSender) InvalidateAccountEnabledCache(accountID int64) {
	s.acctCacheMu.Lock()
	s.acctCacheExpMs = 0
	if s.acctEnabledMap != nil && accountID > 0 {
		delete(s.acctEnabledMap, accountID)
	}
	s.acctCacheMu.Unlock()
}

// CheckAccountEnabled queries Host.ListAccounts with a 3s singleflight cache.
func (s *AsyncSender) CheckAccountEnabled(ctx context.Context, accountID int64) (enabled, checkOK bool) {
	if s.host == nil {
		return true, true
	}
	for attempt := range 2 {
		s.acctCacheMu.Lock()
		if s.acctCacheUnimpl {
			s.acctCacheMu.Unlock()
			return true, true
		}
		if s.acctEnabledMap != nil && s.store.NowMs() < s.acctCacheExpMs {
			if en, exists := s.acctEnabledMap[accountID]; exists {
				s.acctCacheMu.Unlock()
				return en, true
			}
		}
		if s.acctCacheInFlight != nil {
			waitCh := s.acctCacheInFlight
			s.acctCacheMu.Unlock()
			select {
			case <-waitCh:
			case <-ctx.Done():
				return false, false
			}
			if attempt == 0 {
				continue
			}
			return s.peekCachedAccountEnabled(accountID)
		}
		waitCh := make(chan struct{})
		s.acctCacheInFlight = waitCh
		s.acctCacheMu.Unlock()
		return s.refreshAccountEnabledCache(ctx, accountID, waitCh)
	}
	return false, false
}

func (s *AsyncSender) peekCachedAccountEnabled(accountID int64) (bool, bool) {
	s.acctCacheMu.Lock()
	defer s.acctCacheMu.Unlock()
	if s.acctCacheUnimpl {
		return true, true
	}
	if s.acctEnabledMap != nil && s.store.NowMs() < s.acctCacheExpMs {
		if en, exists := s.acctEnabledMap[accountID]; exists {
			return en, true
		}
	}
	return false, false
}

func (s *AsyncSender) refreshAccountEnabledCache(ctx context.Context, accountID int64, waitCh chan struct{}) (bool, bool) {
	freshMap := make(map[int64]bool)
	unimpl, rpcOK, cursor := false, true, ""
	for {
		list, next, err := s.host.ListAccounts(ctx, pluginsdk.AccountQuery{Cursor: cursor, Limit: 200, IncludeInactive: true})
		if err != nil {
			if status.Code(err) == codes.Unimplemented {
				unimpl = true
			} else {
				rpcOK = false
			}
			break
		}
		for _, a := range list {
			st := strings.TrimSpace(a.Status)
			freshMap[a.ID] = a.Enabled && (st == "" || st == "active" || st == "rate_limited" || st == "cooldown")
		}
		if next == "" || next == cursor {
			break
		}
		cursor = next
	}
	s.acctCacheMu.Lock()
	s.acctCacheInFlight = nil
	if unimpl {
		s.acctCacheUnimpl = true
		s.acctCacheMu.Unlock()
		close(waitCh)
		return true, true
	}
	if rpcOK {
		en, exists := freshMap[accountID]
		if !exists && accountID > 0 {
			freshMap[accountID] = false
		}
		s.acctEnabledMap = freshMap
		s.acctCacheExpMs = s.store.NowMs() + accountEnabledCacheTTLMs
		s.acctCacheMu.Unlock()
		close(waitCh)
		return en, true
	}
	s.acctCacheMu.Unlock()
	close(waitCh)
	return false, false
}
