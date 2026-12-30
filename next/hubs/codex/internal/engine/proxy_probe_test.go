package engine

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/bridge/bridgetest"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/subhub/bridge"
	subhubtest "github.com/Sub2API-Devs/sup2api/next/subhub/bridge/bridgetest"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
)

// scriptedBridge records the calls that reach the transport helper and answers them itself.
type scriptedBridge struct {
	mu     sync.Mutex
	calls  []subhubtest.Call
	answer func(w http.ResponseWriter, call subhubtest.Call)
}

func newScriptedBridge(t *testing.T, answer func(w http.ResponseWriter, call subhubtest.Call)) (*bridge.Client, *scriptedBridge) {
	t.Helper()
	s := &scriptedBridge{answer: answer}
	opts := bridgetest.Options()
	opts.HTTP = func(w http.ResponseWriter, _ *http.Request, call subhubtest.Call) bool {
		s.mu.Lock()
		s.calls = append(s.calls, call)
		s.mu.Unlock()
		s.answer(w, call)
		return true
	}
	return subhubtest.NewClient(t, opts), s
}

func (s *scriptedBridge) take() []subhubtest.Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	calls := s.calls
	s.calls = nil
	return calls
}

func respond(status int, header http.Header, body string) func(http.ResponseWriter, subhubtest.Call) {
	return func(w http.ResponseWriter, _ subhubtest.Call) {
		if header == nil {
			header = http.Header{}
		}
		subhubtest.SetResponseMeta(w, status, "HTTP/1.1", header)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(body))
	}
}

func proxyPolicy(allowPrivate bool) func(string) (string, string, error) {
	return func(raw string) (string, string, error) {
		if err := crypto.ValidateProxyURLPolicy(raw, allowPrivate); err != nil {
			return "", "", err
		}
		return crypto.ValidateAndMaskProxyURL(raw)
	}
}

func newProbeEngine(t *testing.T, br *bridge.Client, accounts AccountBackend) *Engine {
	t.Helper()
	eng, err := New(Config{
		Endpoints: Endpoints{Auth: "https://auth.openai.com", ChatGPT: "https://chatgpt.com"}, Bridge: br, Accounts: accounts,
		ProxyPolicy: proxyPolicy(false), DisableProactiveLoop: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return eng
}

const testProxy = "socks5://user1:secret-pw@203.0.113.7:1080"

func TestProxyProbeClassifiesAnswers(t *testing.T) {
	html := http.Header{"Content-Type": {"text/html; charset=UTF-8"}}
	plain := http.Header{"Content-Type": {"text/plain; charset=UTF-8"}}
	const page = "<!DOCTYPE html><html><title>Just a moment...</title></html>"
	const cfTrace = "fl=29f123\nh=chatgpt.com\nip=203.0.113.7\nts=1767225600.123\ncolo=SJC\ntls=TLSv1.3\n"
	for _, tc := range []struct {
		name    string
		status  int
		header  http.Header
		body    string
		verdict string
		code    string
	}{
		{"cloudflare trace 200", 200, plain, cfTrace, ProxyReachable, ""},
		{"unauthenticated json", 401, nil, `{"detail":"Unauthorized"}`, ProxyReachable, ""},
		{"json 200", 200, nil, `{"plan_type":"pro"}`, ProxyReachable, ""},
		{"json 403", 403, nil, `{"detail":"Forbidden"}`, ProxyReachable, ""},
		{"json 429", 429, nil, `{"detail":"Too many"}`, ProxyReachable, ""},
		{"unsupported region", 403, nil, `{"error":{"code":"unsupported_country_region_territory"}}`, ProxyEdgeBlocked, "unsupported_region"},
		{"cloudflare page", 403, html, page, ProxyEdgeBlocked, "proxy_challenge_403"},
		{"cloudflare header", 403, http.Header{"Cf-Mitigated": {"challenge"}}, "", ProxyEdgeBlocked, "proxy_challenge_403"},
		{"rate limit page", 429, html, page, ProxyEdgeBlocked, "proxy_challenge_429"},
		{"captive portal", 200, html, page, ProxyFailed, "unexpected_proxy_response"},
		{"plain captive banner", 200, plain, "Welcome to Hotel WiFi, login first", ProxyFailed, "unexpected_proxy_response"},
		{"json array", 200, nil, `[]`, ProxyFailed, "unexpected_proxy_response"},
		{"html 401", 401, html, page, ProxyFailed, "unexpected_proxy_response"},
		{"html 404", 404, html, page, ProxyFailed, "unexpected_proxy_response"},
		{"proxy login", 407, nil, `{}`, ProxyFailed, "proxy_auth_required"},
		{"redirect", 302, http.Header{"Location": {"http://portal.example/"}}, "", ProxyFailed, "unexpected_proxy_redirect"},
		{"server error", 503, nil, `{}`, ProxyUpstreamError, "upstream_5xx"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			br, script := newScriptedBridge(t, respond(tc.status, tc.header, tc.body))
			res, err := newProbeEngine(t, br, nil).TestProxy(context.Background(), ProxyProbeInput{ProxyURL: testProxy})
			if err != nil {
				t.Fatal(err)
			}
			if res.Verdict != tc.verdict || res.ErrorCode != tc.code || res.OK != (tc.verdict == ProxyReachable) || res.StatusCode != tc.status {
				t.Fatalf("result = %+v", res)
			}
			if res.Message == "" || res.LatencyMs < 1 || res.Hub != "codex-hub" || res.Helper != "sub2api-codex-cli" ||
				res.Target != "https://chatgpt.com/cdn-cgi/trace" || strings.Contains(res.ProxyDisplay, "secret-pw") || res.ProxyDisplay == "" {
				t.Fatalf("result = %+v", res)
			}
			if n := len(script.take()); n != 1 {
				t.Fatalf("%d calls, want 1", n)
			}
		})
	}
}

func TestProxyProbeRequestCarriesNoLogin(t *testing.T) {
	mem := NewMemoryAccountBackend()
	acc5 := AccountRuntimeInfo{
		ID: 5, ProxyURL: "http://198.51.100.9:8080", ChatGPTAccountID: "org-5",
		Credentials: AccountCredentials{AccessToken: "at-5", RefreshToken: "rt-5"},
	}
	macDeskUA := persona.FormatDesktopUserAgent("Mac OS 15.7.1", "arm64", "unknown")
	acc7 := AccountRuntimeInfo{
		ID: 7, ProxyURL: "http://198.51.100.11:8080", ChatGPTAccountID: "org-7",
		Originator: persona.DesktopOriginator, UserAgent: macDeskUA,
		Credentials: AccountCredentials{AccessToken: "at-7", RefreshToken: "rt-7"},
	}
	mem.Put(acc5)
	mem.Put(acc7)
	br, script := newScriptedBridge(t, respond(200, http.Header{"Content-Type": {"text/plain"}}, "fl=1\nh=chatgpt.com\nip=203.0.113.7\nts=1767225600.1\ncolo=SJC\n"))
	eng := newProbeEngine(t, br, mem)
	_, linuxUA := persona.DefaultLinuxClientIdentity("proxy-test")
	_, acc5UA := persona.DefaultLinuxClientIdentity(acc5.ResolvedCredentials().InstallationID)

	for _, tc := range []struct {
		name  string
		in    ProxyProbeInput
		proxy string
		ua    string
		tls   string
	}{
		{"pasted proxy", ProxyProbeInput{ProxyURL: testProxy}, testProxy, linuxUA, "native"},
		{"saved proxy unconfigured account", ProxyProbeInput{AccountID: 5}, "http://198.51.100.9:8080", acc5UA, "native"},
		{"pasted proxy for unconfigured account", ProxyProbeInput{ProxyURL: testProxy, AccountID: 5}, testProxy, acc5UA, "native"},
		{"saved proxy explicit MacOS Desktop account", ProxyProbeInput{AccountID: 7}, "http://198.51.100.11:8080", macDeskUA, "rustls"},
	} {
		if res, err := eng.TestProxy(context.Background(), tc.in); err != nil || !res.OK {
			t.Fatalf("%s: %+v, %v", tc.name, res, err)
		}
		calls := script.take()
		if len(calls) != 1 {
			t.Fatalf("%s: %d calls", tc.name, len(calls))
		}
		call := calls[0]
		if call.Proxy != tc.proxy || !call.Ephemeral || call.FollowRedirects || call.Method != http.MethodGet || call.URL != "https://chatgpt.com/cdn-cgi/trace" {
			t.Fatalf("%s: call = %+v", tc.name, call)
		}
		if call.Header("user-agent") != tc.ua || call.Header(codexprim.InternalTLSProfileHeader) != tc.tls {
			t.Fatalf("%s: headers = %v", tc.name, call.Headers)
		}
		for _, name := range []string{"authorization", "cookie", "chatgpt-account-id", "x-openai-codex-luna-reserve", "originator"} {
			if v := call.Header(name); v != "" {
				t.Fatalf("%s: %s = %q", tc.name, name, v)
			}
		}
	}
}

func TestProxyProbeSendsNothingWithoutAUsableProxy(t *testing.T) {
	mem := NewMemoryAccountBackend()
	mem.Put(AccountRuntimeInfo{ID: 6})
	br, script := newScriptedBridge(t, respond(200, nil, `{}`))
	eng := newProbeEngine(t, br, mem)
	for _, tc := range []struct {
		in   ProxyProbeInput
		code string
	}{
		{ProxyProbeInput{}, "missing_proxy_url"},
		{ProxyProbeInput{ProxyURL: "  ", AccountID: 6}, "missing_proxy_url"},
		{ProxyProbeInput{ProxyURL: "http://127.0.0.1:8080"}, "invalid_proxy_url"},
		{ProxyProbeInput{ProxyURL: "socks5://u:secret-pw@10.1.2.3:1080"}, "invalid_proxy_url"},
		{ProxyProbeInput{ProxyURL: "ftp://u:secret-pw@203.0.113.7:21"}, "invalid_proxy_url"},
	} {
		res, err := eng.TestProxy(context.Background(), tc.in)
		if err != nil || res.OK || res.Verdict != ProxyInvalid || res.ErrorCode != tc.code || strings.Contains(res.Message, "secret-pw") {
			t.Fatalf("%+v: %+v, %v", tc.in, res, err)
		}
	}
	if _, err := eng.TestProxy(context.Background(), ProxyProbeInput{AccountID: 404}); !errors.Is(err, ErrAccountNotFound) {
		t.Fatalf("unknown account: %v", err)
	}
	eng.cfg.ProxyPolicy = nil
	if _, err := eng.TestProxy(context.Background(), ProxyProbeInput{ProxyURL: testProxy}); err == nil {
		t.Fatal("ran without a proxy policy")
	}
	if n := len(script.take()); n != 0 {
		t.Fatalf("%d calls left", n)
	}
}

func TestProxyProbeTransportErrorsHideTheLogin(t *testing.T) {
	for text, code := range map[string]string{
		"connect failed: SOCKS error via " + testProxy + " user1:secret-pw@203.0.113.7": "proxy_connect_failed",
		"connect failed: tunnel error: proxy authorization required":                    "proxy_auth_required",
	} {
		br, _ := newScriptedBridge(t, func(w http.ResponseWriter, _ subhubtest.Call) {
			subhubtest.WriteError(w, http.StatusBadGateway, text)
		})
		res, err := newProbeEngine(t, br, nil).TestProxy(context.Background(), ProxyProbeInput{ProxyURL: testProxy})
		if err != nil || res.OK || res.Verdict != ProxyFailed || res.ErrorCode != code || res.StatusCode != 0 {
			t.Fatalf("%q: %+v, %v", text, res, err)
		}
		if strings.Contains(res.Message, "secret-pw") || strings.Contains(res.Message, "user1") {
			t.Fatalf("leaked: %s", res.Message)
		}
	}
}
