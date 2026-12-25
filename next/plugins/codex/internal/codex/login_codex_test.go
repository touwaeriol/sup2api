package codex

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

// The authorize URL carries the originator the account form sets.
func TestCodexStartOriginator(t *testing.T) {
	h := startPlugin(t, newTestPlugin(testEndpoints("https://auth.example")))
	r := h.Do("POST", "/auth/codex/start", nil, `{"proxy_ticket":"`+testTicket+`","originator":"my-app"}`)
	var s CodexStartResponse
	mustData(t, r.GetBody(), &s)
	if u, err := url.Parse(s.AuthorizeURL); err != nil || u.Query().Get("originator") != "my-app" {
		t.Fatalf("authorize url = %s", s.AuthorizeURL)
	}
}

func TestCodexStart(t *testing.T) {
	h := startPlugin(t, newTestPlugin(testEndpoints("https://auth.example")))
	r := h.Do("POST", "/auth/codex/start", nil, startBody)
	if r.GetStatus() != 200 {
		t.Fatalf("start = %d %s", r.GetStatus(), r.GetBody())
	}
	var s CodexStartResponse
	mustData(t, r.GetBody(), &s)
	u, err := url.Parse(s.AuthorizeURL)
	if err != nil || s.SessionID == "" || u.Scheme+"://"+u.Host+u.Path != "https://auth.example/oauth/authorize" {
		t.Fatalf("start = %+v", s)
	}
	// The Codex CLI's own browser login.
	q := u.Query()
	want := map[string]string{
		"client_id": CodexClientID, "response_type": "code", "redirect_uri": "http://127.0.0.1:1455/auth/callback",
		"scope": "openid profile email offline_access api.connectors.read api.connectors.invoke", "code_challenge_method": "S256",
		"id_token_add_organizations": "true", "codex_cli_simplified_flow": "true", "originator": Originator,
	}
	for k, v := range want {
		if q.Get(k) != v {
			t.Errorf("%s = %q, want %q", k, q.Get(k), v)
		}
	}
	if len(q) != len(want)+2 || len(q.Get("state")) != 43 || len(q.Get("code_challenge")) != 43 {
		t.Errorf("query = %v", q)
	}
	// The parameters keep the official insertion order
	// (codex-rs login/src/oauth/authorization.rs:21-41, server.rs:664-680).
	if got, wantOrder := queryKeys(u.RawQuery), []string{"response_type", "client_id", "redirect_uri", "code_challenge",
		"code_challenge_method", "state", "scope", "id_token_add_organizations", "codex_cli_simplified_flow", "originator"}; strings.Join(got, ",") != strings.Join(wantOrder, ",") {
		t.Errorf("query order = %v, want %v", got, wantOrder)
	}
	// The stored verifier matches the challenge; the session is bound to
	// its caller (Harness.Do is user 1).
	kv, _ := h.Host.KVGet(context.Background(), &pluginv1.KVGetRequest{Namespace: kvCodex, Key: s.SessionID})
	if !kv.GetFound() {
		t.Fatal("no session stored")
	}
	var sess codexSession
	stored := struct {
		UserID  int64         `json:"uid"`
		Session *codexSession `json:"v"`
	}{Session: &sess}
	mustJSON(t, kv.GetValue(), &stored)
	if stored.UserID != 1 || pkceChallenge(sess.Verifier) != q.Get("code_challenge") || sess.State != q.Get("state") || len(sess.Verifier) != 86 {
		t.Fatalf("session = %d %+v", stored.UserID, sess)
	}
}

func TestCodexExchange(t *testing.T) {
	iss := newFakeIssuer(t)
	h := startPlugin(t, newTestPlugin(testEndpoints(iss.srv.URL)))
	start := func() (string, url.Values) {
		t.Helper()
		var s CodexStartResponse
		mustData(t, h.Do("POST", "/auth/codex/start", nil, startBody).GetBody(), &s)
		u, _ := url.Parse(s.AuthorizeURL)
		return s.SessionID, u.Query()
	}
	exchange := func(id, cb string) *pluginv1.HTTPResponse {
		return h.Do("POST", "/auth/codex/exchange", nil, map[string]string{"proxy_ticket": testTicket, "session_id": id, "callback_url": cb})
	}
	tok := idToken("me@example.com", "acct-1", "plus")
	iss.on(pathOAuthToken, func(w http.ResponseWriter, body []byte) {
		form, _ := url.ParseQuery(string(body))
		if form.Get("grant_type") != "authorization_code" || form.Get("client_id") != CodexClientID || form.Get("code") != "code-1" ||
			form.Get("redirect_uri") != CodexRedirectURI || form.Get("code_verifier") == "" || len(form) != 5 {
			t.Errorf("token form = %v", form)
		}
		reply(200, `{"access_token":"at-1","refresh_token":"rt-1","id_token":"`+tok+`","expires_in":3600,"scope":"openid profile email offline_access"}`)(w, body)
	})

	// The whole address pasted: the same credentials as a device code login.
	id, q := start()
	cb := CodexRedirectURI + "?code=code-1&scope=openid+profile+email+offline_access&state=" + q.Get("state")
	r := exchange(id, cb)
	if r.GetStatus() != 200 {
		t.Fatalf("exchange = %d %s", r.GetStatus(), r.GetBody())
	}
	var out CodexExchangeResponse
	mustData(t, r.GetBody(), &out)
	if len(out.Credentials.InstallationID) != 36 || out.Credentials.InstallationID[14] != '4' {
		t.Fatalf("expected UUIDv4 installation_id on authorization, got %+v", out.Credentials)
	}
	want := Credentials{AccessToken: "at-1", RefreshToken: "rt-1", IDToken: tok, ExpiresAt: testNow.Unix() + 3600,
		Email: "me@example.com", PlanType: "plus", ChatGPTAccountID: "acct-1", InstallationID: out.Credentials.InstallationID,
		UserAgent: persona.DeterministicLinuxUserAgent(out.Credentials.InstallationID), Originator: Originator}
	if out.Credentials != want || !isLinuxUserAgent(out.Credentials.UserAgent) {
		t.Fatalf("credentials = %+v, want %+v", out.Credentials, want)
	}
	// The verifier sent is the one behind the challenge.
	form, _ := url.ParseQuery(iss.lastBody(pathOAuthToken))
	if pkceChallenge(form.Get("code_verifier")) != q.Get("code_challenge") {
		t.Fatal("code_verifier does not match the challenge")
	}
	// The session is used up.
	if r := exchange(id, cb); r.GetStatus() != 404 || decodeError(t, r).Error.Code != "session_expired" {
		t.Fatalf("reused session = %d %s", r.GetStatus(), r.GetBody())
	}

	// Only the query pasted works as well, and an operator/form-supplied UUIDv4 installation_id is preserved!
	id, q = start()
	const customInst = "550e8400-e29b-41d4-a716-446655440000"
	rInst := h.Do("POST", "/auth/codex/exchange", nil, map[string]string{
		"proxy_ticket":    testTicket,
		"session_id":      id,
		"callback_url":    "code=code-1&state=" + q.Get("state"),
		"installation_id": customInst,
	})
	if rInst.GetStatus() != 200 {
		t.Fatalf("query only = %d %s", rInst.GetStatus(), rInst.GetBody())
	}
	var outInst CodexExchangeResponse
	mustData(t, rInst.GetBody(), &outInst)
	if outInst.Credentials.InstallationID != customInst ||
		outInst.Credentials.UserAgent != persona.DeterministicLinuxUserAgent(customInst) ||
		!isLinuxUserAgent(outInst.Credentials.UserAgent) {
		t.Fatalf("expected custom installation_id %q and deterministic Linux UA preserved, got %+v", customInst, outInst.Credentials)
	}
	if rBadInst := h.Do("POST", "/auth/codex/exchange", nil, map[string]string{
		"proxy_ticket":    testTicket,
		"session_id":      id,
		"callback_url":    "code=code-1&state=" + q.Get("state"),
		"installation_id": "not-a-uuid",
	}); rBadInst.GetStatus() != 400 || decodeError(t, rBadInst).Error.Code != "invalid_argument" {
		t.Fatalf("invalid installation_id = %d %s", rBadInst.GetStatus(), rBadInst.GetBody())
	}

	for _, tc := range []struct {
		name, cb, code string
		status         int32
	}{
		{"state mismatch", "?code=code-1&state=other", "state_mismatch", 400},
		{"access denied", "?error=access_denied&error_description=user+said+no&state=%s", "access_denied", 400},
		{"other error", "?error=server_error&state=%s", "authorization_failed", 400},
		{"error of another authorization", "?error=access_denied&state=other", "state_mismatch", 400},
		{"no code", "http://127.0.0.1:1455/auth/callback", "invalid_callback", 400},
		{"empty", "  ", "invalid_callback", 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id, q := start()
			r := exchange(id, strings.Replace(tc.cb, "%s", q.Get("state"), 1))
			if r.GetStatus() != tc.status || decodeError(t, r).Error.Code != tc.code {
				t.Fatalf("%d %s, want %d %s", r.GetStatus(), r.GetBody(), tc.status, tc.code)
			}
		})
	}

	// A wrong state (even on a denial) or another OAuth error keeps the
	// session: the right address still works. A denied consent ends it.
	id, q = start()
	for _, cb := range []string{"?code=code-1&state=wrong", "?error=access_denied&state=wrong", "?error=server_error&state=" + q.Get("state")} {
		if r := exchange(id, cb); r.GetStatus() != 400 {
			t.Fatalf("%s accepted", cb)
		}
	}
	if r := exchange(id, "?code=code-1&state="+q.Get("state")); r.GetStatus() != 200 {
		t.Fatalf("retry = %d %s", r.GetStatus(), r.GetBody())
	}
	id, q = start()
	exchange(id, "?error=access_denied&state="+q.Get("state"))
	if r := exchange(id, "?code=code-1&state="+q.Get("state")); r.GetStatus() != 404 {
		t.Fatalf("after denial = %d %s", r.GetStatus(), r.GetBody())
	}

	// Callback state with .onboarding_entrypoint=life_sciences suffix is accepted cleanly.
	iss.on(pathOAuthToken, reply(200, `{"access_token":"at-ls","refresh_token":"rt-ls","expires_in":3600}`))
	id, q = start()
	r = exchange(id, "http://127.0.0.1:1455/auth/callback?code=c&state="+url.QueryEscape(q.Get("state")+".onboarding_entrypoint=life_sciences"))
	if r.GetStatus() != 200 {
		t.Fatalf("life_sciences state suffix rejected = %d %s", r.GetStatus(), r.GetBody())
	}

	// The token endpoint refuses the code: the answer says why.
	iss.on(pathOAuthToken, reply(400, `{"error":"invalid_grant","error_description":"code already used"}`))
	id, q = start()
	r = exchange(id, "?code=c&state="+q.Get("state"))
	if r.GetStatus() != 502 || decodeError(t, r).Error.Code != "token_exchange_failed" || !strings.Contains(string(r.GetBody()), "code already used") {
		t.Fatalf("token refused = %d %s", r.GetStatus(), r.GetBody())
	}
	// An answer without an access token.
	iss.on(pathOAuthToken, reply(200, `{"refresh_token":"r"}`))
	id, q = start()
	if r := exchange(id, "?code=c&state="+q.Get("state")); r.GetStatus() != 502 || decodeError(t, r).Error.Code != "token_exchange_failed" {
		t.Fatalf("no access token = %d %s", r.GetStatus(), r.GetBody())
	}
	// The issuer cannot be reached.
	id, q = start()
	iss.srv.Close()
	if r := exchange(id, "?code=c&state="+q.Get("state")); r.GetStatus() != 502 || decodeError(t, r).Error.Code != "upstream_unavailable" {
		t.Fatalf("down = %d %s", r.GetStatus(), r.GetBody())
	}
}

func TestParseCallback(t *testing.T) {
	for _, tc := range []struct {
		in, code, state, errCode string
	}{
		{in: "http://127.0.0.1:1455/auth/callback?code=abc&scope=openid+profile&state=s1", code: "abc", state: "s1"},
		{in: "  \"http://127.0.0.1:1455/auth/callback?code=abc&amp;state=s1\"\n", code: "abc", state: "s1"},
		{in: "127.0.0.1:1455/auth/callback?state=s1&code=a%2Fb", code: "a/b", state: "s1"},
		{in: "?code=abc&state=s1", code: "abc", state: "s1"},
		{in: "code=abc&state=s1&code=second", code: "abc", state: "s1"},
		{in: "http://127.0.0.1:1455/auth/callback#code=abc&state=s1", code: "abc", state: "s1"},
		{in: "http://127.0.0.1:1455/auth/callback?code=abc&state=s1#frag", code: "abc", state: "s1"},
		{in: "<http://127.0.0.1:1455/auth/callback?error=access_denied&state=s1>", state: "s1", errCode: "access_denied"},
	} {
		cb, err := parseCallback(tc.in)
		if err != nil {
			t.Errorf("%q: %v", tc.in, err)
			continue
		}
		if cb.Code != tc.code || cb.State != tc.state || cb.Error != tc.errCode {
			t.Errorf("%q = %+v", tc.in, cb)
		}
	}
	for _, in := range []string{"", "   ", "http://127.0.0.1:1455/auth/callback", "http://127.0.0.1:1455/auth/callback?state=s1", "hello world", "%zz=1"} {
		if _, err := parseCallback(in); err == nil {
			t.Errorf("%q: want an error", in)
		}
	}
}

// queryKeys lists the parameter names of a raw query or form in sent order.
func queryKeys(raw string) []string {
	var keys []string
	for _, kv := range strings.Split(raw, "&") {
		k, _, _ := strings.Cut(kv, "=")
		keys = append(keys, k)
	}
	return keys
}
