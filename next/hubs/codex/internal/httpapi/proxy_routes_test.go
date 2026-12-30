package httpapi_test

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/store"
)

const proxyPassword = "p4ss-w0rd"

// forwardProxy is an HTTP proxy that answers for the upstream and remembers what it was asked.
type forwardProxy struct {
	url  string // with its login
	mu   sync.Mutex
	seen []*http.Request
}

func newForwardProxy(t *testing.T, status int, body string) *forwardProxy {
	t.Helper()
	p := &forwardProxy{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.seen = append(p.seen, r)
		p.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	p.url = strings.Replace(srv.URL, "http://", "http://user:"+proxyPassword+"@", 1)
	return p
}

func (p *forwardProxy) take() []*http.Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := p.seen
	p.seen = nil
	return out
}

func viewerSession(t *testing.T, env *hubTestEnv) string {
	t.Helper()
	ctx := context.Background()
	admin := loginTestAdmin(t, env)
	if err := env.st.DB().WithContext(ctx).Model(&store.User{}).Where("username = ?", "admin").
		Updates(map[string]any{"role": store.RoleViewer}).Error; err != nil {
		t.Fatal(err)
	}
	return admin
}

func TestProxyTestRoute(t *testing.T) {
	env := bootHubTestEnv(t)
	admin := loginTestAdmin(t, env)
	const cfTrace = "fl=1\nh=chatgpt.com\nip=203.0.113.7\nts=1767225600.1\ncolo=SJC\n"
	saved := newForwardProxy(t, http.StatusOK, cfTrace)
	candidate := newForwardProxy(t, http.StatusOK, cfTrace)
	accID, _ := importTestAccount(t, env, admin, map[string]any{"proxy_url": saved.url})
	directID, _ := importTestAccount(t, env, admin, nil)

	test := func(body map[string]any) (int, gjson.Result) {
		t.Helper()
		st, _, raw := env.doJSON(t, http.MethodPost, "/api/v1/proxies/test", admin, nil, body)
		if strings.Contains(string(raw), proxyPassword) {
			t.Fatalf("the answer has the proxy's password: %s", raw)
		}
		return st, gjson.ParseBytes(raw)
	}
	reached := func(name string, body map[string]any, used, unused *forwardProxy) {
		t.Helper()
		st, got := test(body)
		calls := used.take()
		if st != http.StatusOK || !got.Get("data.ok").Bool() || got.Get("data.verdict").Str != "reachable" ||
			got.Get("data.hub").Str != "codex-hub" || got.Get("data.helper").Str != "sub2api-codex-cli" ||
			got.Get("data.status_code").Int() != http.StatusOK || got.Get("data.latency_ms").Int() <= 0 ||
			!strings.HasSuffix(got.Get("data.target").Str, "/cdn-cgi/trace") || got.Get("data.proxy_display").Str == "" {
			t.Fatalf("%s: %d %s", name, st, got.Raw)
		}
		if len(calls) != 1 || calls[0].URL.Path != "/cdn-cgi/trace" || calls[0].Header.Get("Authorization") != "" ||
			calls[0].Header.Get("X-Openai-Codex-Luna-Reserve") != "" || len(unused.take()) != 0 {
			t.Fatalf("%s: the proxy saw %v", name, calls)
		}
	}
	reached("candidate", map[string]any{"proxy_url": candidate.url}, candidate, saved)
	reached("saved", map[string]any{"account_id": accID}, saved, candidate)
	reached("candidate for an account", map[string]any{"account_id": accID, "proxy_url": candidate.url}, candidate, saved)

	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	deadURL := strings.Replace(dead.URL, "http://", "http://user:"+proxyPassword+"@", 1)
	for name, tc := range map[string]struct {
		body    map[string]any
		verdict string
	}{
		"dead proxy":            {map[string]any{"proxy_url": deadURL}, "proxy_error"},
		"metadata address":      {map[string]any{"proxy_url": "http://user:" + proxyPassword + "@169.254.169.254:80"}, "invalid_proxy"},
		"account without proxy": {map[string]any{"account_id": directID}, "invalid_proxy"},
	} {
		if st, got := test(tc.body); st != http.StatusOK || got.Get("data.ok").Bool() || got.Get("data.verdict").Str != tc.verdict {
			t.Errorf("%s: %d %s", name, st, got.Raw)
		}
	}
	if st, got := test(map[string]any{"account_id": 999999}); st != http.StatusNotFound || got.Get("error.code").Str != "not_found" {
		t.Errorf("unknown account: %d %s", st, got.Raw)
	}
	if _, ok := env.upstream.lastRequestForPath("/backend-api/wham/usage"); ok {
		t.Error("a test reached the upstream without a proxy")
	}

	viewer := viewerSession(t, env)
	if st, _, raw := env.doJSON(t, http.MethodPost, "/api/v1/proxies/test", viewer, nil, map[string]any{"proxy_url": candidate.url}); st != http.StatusForbidden {
		t.Errorf("viewer: %d %s", st, raw)
	}
	if n := len(candidate.take()); n != 0 {
		t.Errorf("the viewer's test sent %d requests", n)
	}
}

func TestBuildProxyPolicy(t *testing.T) {
	norm, display, err := httpapi.BuildProxyPolicy(false)(" socks5://u:" + proxyPassword + "@203.0.113.7:1080 ")
	if err != nil || !strings.Contains(norm, proxyPassword) || strings.Contains(display, proxyPassword) || strings.TrimSpace(norm) != norm {
		t.Errorf("public proxy = %q, %q, %v", norm, display, err)
	}
	const private = "http://10.0.0.1:8080"
	if _, _, err := httpapi.BuildProxyPolicy(false)(private); err == nil {
		t.Error("a private proxy is taken")
	}
	if _, _, err := httpapi.BuildProxyPolicy(true)(private); err != nil {
		t.Errorf("a private proxy that is allowed: %v", err)
	}
}

func TestRequireProxySetting(t *testing.T) {
	env := bootHubTestEnv(t)
	admin := loginTestAdmin(t, env)
	proxy := newForwardProxy(t, http.StatusUnauthorized, `{}`)
	directID, directKey := importTestAccount(t, env, admin, nil)
	proxiedID, proxiedKey := importTestAccount(t, env, admin, map[string]any{"proxy_url": proxy.url})

	if got := requestSettings(t, env, admin, http.MethodGet, nil); got["require_proxy"] != false {
		t.Fatalf("by default require_proxy = %v", got["require_proxy"])
	}
	requestSettings(t, env, admin, http.MethodPut, map[string]any{"require_proxy": true})
	requestSettings(t, env, admin, http.MethodPut, map[string]any{"session_pool_size": 7})
	if err := httpapi.SyncSettingsFromStore(context.Background(), env.st, env.eng); err != nil {
		t.Fatal(err)
	}
	if got := requestSettings(t, env, admin, http.MethodGet, nil); got["require_proxy"] != true {
		t.Fatalf("saved require_proxy = %v", got["require_proxy"])
	}

	refused := func(name string, st int, raw []byte) {
		t.Helper()
		if st != http.StatusBadRequest || gjson.GetBytes(raw, "error.code").Str != "proxy_required" ||
			!strings.Contains(gjson.GetBytes(raw, "error.message").Str, "require_proxy") {
			t.Errorf("%s: %d %s, want proxy_required", name, st, raw)
		}
	}
	proxiedPath := fmt.Sprintf("/api/v1/accounts/%d", proxiedID)
	for name, body := range map[string]map[string]any{"clear_proxy": {"clear_proxy": true}, "empty": {"proxy_url": " "}, "both": {"clear_proxy": true, "proxy_url": proxy.url}} {
		st, _, raw := env.doJSON(t, http.MethodPatch, proxiedPath, admin, nil, body)
		refused("PATCH "+name, st, raw)
		st, _, raw = env.doJSON(t, http.MethodPatch, "/api/v1/account/self", proxiedKey, nil, body)
		refused("PATCH self "+name, st, raw)
	}
	importBody := func(extra map[string]any) map[string]any {
		out := map[string]any{"access_token": "at_import"}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	for name, extra := range map[string]map[string]any{
		"new": {}, "existing without one": {"account_id": directID}, "existing cleared": {"account_id": proxiedID, "clear_proxy": true},
	} {
		st, _, raw := env.doJSON(t, http.MethodPost, "/api/v1/accounts/import", admin, nil, importBody(extra))
		refused("import "+name, st, raw)
	}
	for name, extra := range map[string]map[string]any{"new": {"proxy_url": proxy.url}, "existing": {"account_id": proxiedID}} {
		st, _, raw := env.doJSON(t, http.MethodPost, "/api/v1/accounts/import", admin, nil, importBody(extra))
		if st != http.StatusOK || !gjson.GetBytes(raw, "data.account.has_proxy").Bool() {
			t.Errorf("import %s with a proxy: %d %s", name, st, raw)
		}
	}
	if st, _, raw := env.doJSON(t, http.MethodPatch, proxiedPath, admin, nil, map[string]any{"name": "renamed"}); st != http.StatusOK {
		t.Errorf("rename: %d %s", st, raw)
	}

	turn := map[string]any{"model": "gpt-6-sol", "input": "hi", "stream": true}
	st, _, raw := env.doJSON(t, http.MethodPost, "/v1/responses", directKey, nil, turn)
	refused("responses", st, raw)
	st, _, raw = env.doJSON(t, http.MethodPost, "/v1/images/generations", directKey, nil, map[string]any{"model": "gpt-image-2", "prompt": "dot"})
	refused("images", st, raw)
	st, _, raw = env.doJSON(t, http.MethodGet, "/api/v1/account/usage", directKey, nil, nil)
	refused("usage", st, raw)
	st, _, raw = env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/accounts/%d/test", directID), admin, nil, map[string]any{})
	refused("account test", st, raw)
	st, _, raw = env.doJSON(t, http.MethodPost, "/api/v1/oauth/device/start", admin, nil, map[string]any{})
	refused("device login", st, raw)

	// WebSocket: the handshake of the core is refused, a client's own turn gets an error event.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(env.httpSrv.URL, "http")+"/v1/responses", &websocket.DialOptions{HTTPHeader: http.Header{
		"Authorization": {"Bearer " + directKey}, "X-Codex-Hub-WS-Init": {base64.RawURLEncoding.EncodeToString([]byte(preInitTurn))},
	}})
	if err == nil || resp == nil {
		t.Fatalf("handshake: %v, %v", resp, err)
	}
	raw, _ = io.ReadAll(resp.Body)
	refused("handshake", resp.StatusCode, raw)
	c := dialTierWS(t, env, directKey, "")
	c.send(convTurn("conv-a", "one", ""))
	if raw := c.until("error"); !strings.Contains(string(raw), `"proxy_required"`) || gjson.GetBytes(raw, "status").Int() != http.StatusBadRequest {
		t.Errorf("turn: %s", raw)
	}

	if err := env.apiSrv.Shutdown(ctx); err != nil { // waits for what the calls recorded
		t.Fatal(err)
	}
	view, err := env.st.GetAccountViewByID(ctx, directID)
	if err != nil || view.LastError != "" || view.LastErrorAt != nil || view.Status != store.StatusActive || view.TotalRequests != 0 {
		t.Errorf("the refused calls count against the account: %+v, %v", view, err)
	}
	env.upstream.mu.Lock()
	defer env.upstream.mu.Unlock()
	if n := len(env.upstream.requests); n != 0 {
		t.Errorf("%d requests left directly", n)
	}
}

// Every way to add an account stores an official Linux CLI, and the login already comes from it. Accounts stored
// without an identity go on as the MacOS Desktop client.
func TestNewAccountsAreLinuxClients(t *testing.T) {
	env := bootHubTestEnv(t)
	admin := loginTestAdmin(t, env)
	call := func(path string, body map[string]any) gjson.Result {
		t.Helper()
		st, _, raw := env.doJSON(t, http.MethodPost, path, admin, nil, body)
		if st != http.StatusOK {
			t.Fatalf("%s: %d %s", path, st, raw)
		}
		return gjson.GetBytes(raw, "data")
	}
	login := func(extra map[string]any) gjson.Result {
		t.Helper()
		start := call("/api/v1/oauth/codex/start", extra)
		u, err := url.Parse(start.Get("authorize_url").Str)
		if err != nil {
			t.Fatal(err)
		}
		return call("/api/v1/oauth/codex/exchange", map[string]any{"session_id": start.Get("session_id").Str,
			"callback_url": "http://localhost:1455/auth/callback?code=c&state=" + url.QueryEscape(u.Query().Get("state"))})
	}
	usageUA := func(acc gjson.Result) string {
		t.Helper()
		call(fmt.Sprintf("/api/v1/accounts/%d/refresh-usage", acc.Get("account.id").Int()), nil)
		r, _ := env.upstream.lastRequestForPath("/backend-api/wham/usage")
		return r.Headers.Get("User-Agent")
	}
	device := call("/api/v1/oauth/device/start", map[string]any{})
	env.upstream.devicePolls.Store(1) // approved already
	for name, acc := range map[string]gjson.Result{
		"oauth":  login(map[string]any{"name": "o"}),
		"device": call("/api/v1/oauth/device/poll", map[string]any{"session_id": device.Get("session_id").Str}),
		"import": call("/api/v1/accounts/import", map[string]any{"access_token": "at_import"}),
	} {
		ua := acc.Get("account.user_agent").Str
		if acc.Get("account.originator").Str != "codex-tui" || !strings.HasPrefix(ua, "codex-tui/0.180.0 (") || strings.Contains(ua, "Mac OS") {
			t.Errorf("%s: stored %q %q", name, acc.Get("account.originator").Str, ua)
		}
		if got := usageUA(acc); got != ua {
			t.Errorf("%s: sends %q, stored %q", name, got, ua)
		}
	}

	env.st.SetNewAccountIdentity(nil) // an account from before without stored UA
	old := call("/api/v1/accounts/import", map[string]any{"access_token": "at_old"})
	env.st.SetNewAccountIdentity(env.eng.NewAccountIdentity)
	again := login(map[string]any{"account_id": old.Get("account.id").Int()})
	if again.Get("account.id").Int() != old.Get("account.id").Int() || again.Get("account.user_agent").Str != "" {
		t.Fatalf("the old account changed: %s", again.Raw)
	}
	_, wantOldUA := engine.DefaultLinuxClientIdentity(again.Get("account.installation_id").Str)
	if ua := usageUA(again); ua != wantOldUA || strings.Contains(ua, "Mac OS") {
		t.Errorf("the old account sends %q, want deterministic Linux CLI %q", ua, wantOldUA)
	}

	// Explicit MacOS · Desktop, MacOS · CLI, and Windows · CLI presets are 100% respected when chosen.
	for name, preset := range map[string][2]string{
		"macos-desktop": {engine.DesktopOriginator, engine.FormatDesktopUserAgent("Mac OS 15.7.1", "arm64", "unknown")},
		"macos-cli":     {engine.TUIOriginator, "codex-tui/0.180.0 (Mac OS 15.7.1; arm64) Apple_Terminal/455 (codex-tui; 0.180.0)"},
		"windows-cli":   {engine.TUIOriginator, "codex-tui/0.180.0 (Windows 10.0.26100; x86_64) WindowsTerminal (codex-tui; 0.180.0)"},
	} {
		chosen := call("/api/v1/accounts/import", map[string]any{
			"access_token": "at_" + name,
			"originator":   preset[0],
			"user_agent":   preset[1],
		})
		if got := usageUA(chosen); got != preset[1] {
			t.Errorf("%s: sends %q, want explicit %q", name, got, preset[1])
		}
	}
}
