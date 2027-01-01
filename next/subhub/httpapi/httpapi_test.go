package httpapi_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	"github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

const (
	adminKey   = "cxh_adm_00112233445566778899aabbccddeeff0011223344556677"
	accountKey = "cxh_ak_00112233445566778899aabbccddeeff0011223344556677"
)

type adminHashes struct {
	hashes []string
	err    error
	calls  int
}

func (a *adminHashes) ListActiveAdminKeyHashes(context.Context) ([]string, error) {
	a.calls++
	return a.hashes, a.err
}

func sha(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// rawSig signs independently of the package, from the documented strings.
func rawSig(message string) string {
	mac := hmac.New(sha256.New, []byte(sha(adminKey)))
	mac.Write([]byte(message))
	return hex.EncodeToString(mac.Sum(nil))
}

func TestGatewaySigFormats(t *testing.T) {
	t.Parallel()
	acct := sha(accountKey)
	for want, got := range map[string]string{
		rawSig("codex-hub-gw-v1|" + acct + "|1"):      httpapi.ComputeGatewaySigV1("codex-hub-gw-v1", adminKey, accountKey, true),
		rawSig("codex-hub-gw-v1|" + acct + "|0"):      httpapi.ComputeGatewaySigV1("codex-hub-gw-v1", sha(adminKey), acct, false),
		rawSig("codex-hub-gw-v2|" + acct + "|1|7|42"): httpapi.ComputeGatewaySigV2("codex-hub-gw-v2", adminKey, accountKey, true, 7, 42),
		rawSig("codex-hub-gw-v2|" + acct + "|0|0|0"):  httpapi.ComputeGatewaySigV2("codex-hub-gw-v2", adminKey, accountKey, false, 0, 0),
	} {
		if got != want {
			t.Errorf("signature = %s, want %s", got, want)
		}
	}
	if httpapi.ComputeGatewaySigV1("t", "", accountKey, true) != "" {
		t.Error("signed without an admin key")
	}
}

func TestGatewaySigEnforcement(t *testing.T) {
	t.Parallel()
	id := codexIdentity()
	v2Only := id
	v2Only.GatewaySigV1Tag = ""
	acct := sha(accountKey)
	v1 := rawSig("codex-hub-gw-v1|" + acct + "|1")
	v2 := rawSig("codex-hub-gw-v2|" + acct + "|1|7|42")
	const plain, forced = "X-Codex-Hub-Gateway-Sig", "X-Codex-Hub-Gateway-Sig-V2"
	account := &authz.Principal{Kind: authz.PrincipalAccountKey, AccountID: 3, APIKeyID: 99, RawToken: accountKey}
	admin := &authz.Principal{Kind: authz.PrincipalAdminKey, APIKeyID: 1, RawToken: adminKey}

	for _, tc := range []struct {
		name    string
		id      hubcore.HubIdentity
		p       *authz.Principal
		sigs    map[string]string
		edit    func(http.Header)
		trusted bool
	}{
		{"v2 in its own header", id, account, map[string]string{forced: v2}, nil, true},
		{"v2 in the plain header", id, account, map[string]string{plain: v2}, nil, true},
		{"v1 in the plain header", id, account, map[string]string{plain: v1}, nil, true},
		{"upper case hex", id, account, map[string]string{plain: strings.ToUpper(v2)}, nil, true},
		{"both, v2 decides", id, account, map[string]string{plain: v1, forced: v2}, nil, true},
		{"wrong v2 is not rescued by v1", id, account, map[string]string{plain: v1, forced: v1}, nil, false},
		{"empty v2 is not rescued by v1", id, account, map[string]string{plain: v1, forced: ""}, nil, false},
		{"v1 at a Hub that never had it", v2Only, account, map[string]string{plain: v1}, nil, false},
		{"v2 at a Hub that never had v1", v2Only, account, map[string]string{plain: v2}, nil, true},
		{"v2 with another user", id, account, map[string]string{plain: v2}, func(h http.Header) { h.Set("X-Codex-Hub-User-Id", "8") }, false},
		{"v2 with another key", id, account, map[string]string{forced: v2}, func(h http.Header) { h.Set("X-Codex-Hub-Api-Key-Id", "43") }, false},
		{"probe bit flipped", id, account, map[string]string{plain: rawSig("codex-hub-gw-v1|" + acct + "|0")}, nil, false},
		{"no signature", id, account, nil, nil, false},
		{"garbage", id, account, map[string]string{plain: "zz"}, nil, false},
		{"admin keys need none", id, admin, nil, nil, true},
	} {
		h := http.Header{}
		h.Set("X-Codex-Hub-Is-Probe", "true")
		h.Set("X-Codex-Hub-User-Id", "7")
		h.Set("X-Codex-Hub-Api-Key-Id", "42")
		h.Set("X-Codex-Hub-Session-FP", "PROBE-abc")
		h.Set("X-Codex-Hub-Session-Fingerprint", "ignored")
		for name, sig := range tc.sigs {
			h.Set(name, sig)
		}
		if tc.edit != nil {
			tc.edit(h)
		}
		v := httpapi.NewGatewaySigVerifier(tc.id, &adminHashes{hashes: []string{sha("another admin"), sha(adminKey)}})
		claims := httpapi.ParseCallerClaims(tc.id, h)
		got := v.Enforce(context.Background(), h, tc.p, claims)
		want := claims
		if !tc.trusted {
			want = httpapi.CallerClaims{APIKeyID: 99, SessionFingerprint: "sfp-abc"}
		}
		if got != want {
			t.Errorf("%s: claims = %+v, want %+v", tc.name, got, want)
		}
	}
}

func TestGatewaySigAdminHashCache(t *testing.T) {
	t.Parallel()
	id := codexIdentity()
	keys := &adminHashes{hashes: []string{sha(adminKey)}}
	v := httpapi.NewGatewaySigVerifier(id, keys)
	claims := httpapi.CallerClaims{}
	h := http.Header{}
	h.Set(id.HeaderGatewaySig(), httpapi.ComputeGatewaySigV2(id.GatewaySigV2Tag, adminKey, accountKey, false, 0, 0))
	verify := func() bool { return v.Verify(context.Background(), h, accountKey, claims) }
	if !verify() || !verify() || keys.calls != 1 {
		t.Fatalf("list calls = %d, want 1", keys.calls)
	}
	keys.hashes = nil // the admin key is deleted
	v.Invalidate()
	if verify() {
		t.Fatal("a signature of a deleted admin key still verifies")
	}
	v.Invalidate()
	keys.err = errors.New("database down")
	if verify() {
		t.Fatal("verified without the admin keys")
	}
}

func ginCall(headers map[string]string, handle gin.HandlerFunc) *httptest.ResponseRecorder {
	r, err := httpapi.NewRouter(nil)
	if err != nil {
		panic(err)
	}
	r.GET("/api/x", handle)
	req := httptest.NewRequest(http.MethodGet, "/api/x", nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestCheckVerifyKeyHash(t *testing.T) {
	t.Parallel()
	const header = "X-Codex-Hub-Verify-Key-Hash"
	for _, tc := range []struct {
		sent, active string
		pass         bool
	}{
		{"", accountKey, true},
		{"", "", true},
		{crypto.HashToken(accountKey), accountKey, true},
		{strings.ToUpper(crypto.HashToken(accountKey)), accountKey, true},
		{crypto.HashToken("other"), accountKey, false},
		{crypto.HashToken(""), "", false},
	} {
		rec := ginCall(map[string]string{header: tc.sent}, func(c *gin.Context) {
			if httpapi.CheckVerifyKeyHash(c, codexIdentity(), tc.active) {
				c.Status(http.StatusNoContent)
			}
		})
		if tc.pass && rec.Code != http.StatusNoContent {
			t.Errorf("hash %q: status %d", tc.sent, rec.Code)
		}
		const want = `{"error":{"code":"account_key_mismatch","message":"account_api_key does not belong to target remote_account_id"}}`
		if !tc.pass && (rec.Code != http.StatusConflict || rec.Body.String() != want) {
			t.Errorf("hash %q: %d %s", tc.sent, rec.Code, rec.Body)
		}
	}
}

// The map-built envelopes of the deployed Hub, byte for byte.
func TestEnvelopesMatchTheDeployedOnes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ got, want gin.HandlerFunc }{
		{
			func(c *gin.Context) {
				httpapi.WriteHubError(c, &hubcore.HubError{HTTPStatus: 429, RetryAfterSec: 12, Type: "rate_limit_error", Code: "rate_limited", Message: "<slow> & / 慢"})
			},
			func(c *gin.Context) {
				c.Header("Retry-After", "12")
				c.JSON(429, gin.H{"error": gin.H{"type": "rate_limit_error", "code": "rate_limited", "message": "<slow> & / 慢"}})
			},
		},
		{
			func(c *gin.Context) {
				httpapi.WriteHubError(c, &hubcore.HubError{HTTPStatus: 400, Type: "invalid_request_error", Param: "size", Code: "bad", Message: "m"})
			},
			func(c *gin.Context) {
				c.JSON(400, gin.H{"error": gin.H{"message": "m", "type": "invalid_request_error", "param": "size", "code": "bad"}})
			},
		},
		{
			func(c *gin.Context) { httpapi.RespondError(c, 404, "not_found", "m") },
			func(c *gin.Context) { c.JSON(404, gin.H{"error": gin.H{"code": "not_found", "message": "m"}}) },
		},
		{
			func(c *gin.Context) { httpapi.RespondData(c, 201, []int{1}) },
			func(c *gin.Context) { c.JSON(201, gin.H{"data": []int{1}}) },
		},
	} {
		got, want := ginCall(nil, tc.got), ginCall(nil, tc.want)
		if got.Code != want.Code || got.Body.String() != want.Body.String() ||
			got.Header().Get("Content-Type") != want.Header().Get("Content-Type") || got.Header().Get("Retry-After") != want.Header().Get("Retry-After") {
			t.Errorf("answer = %d %v %s\nwant %d %v %s", got.Code, got.Header(), got.Body, want.Code, want.Header(), want.Body)
		}
	}
}

func TestEnsureBilingual(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"": "中", "bad": "bad / 中", "bad / 坏": "bad / 坏", "a / b": "a / b / 中", " x ": "x / 中",
	} {
		if got := httpapi.EnsureBilingual(in, "中"); got != want {
			t.Errorf("EnsureBilingual(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRouterSecurityHeaders(t *testing.T) {
	t.Parallel()
	r, err := httpapi.NewRouter(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/api", "/api/v1/x", "/v1/x", "/", "/apix"} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		h := rec.Header()
		if h.Get("X-Content-Type-Options") != "nosniff" || h.Get("X-Frame-Options") != "DENY" || h.Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("%s: headers = %v", p, h)
		}
		if wantNoStore := p != "/" && p != "/apix"; (h.Get("Cache-Control") == "no-store") != wantNoStore {
			t.Errorf("%s: Cache-Control = %q", p, h.Get("Cache-Control"))
		}
	}
	r, err = httpapi.NewRouter(nil, "/v1beta")
	if err != nil {
		t.Fatal(err)
	}
	r.GET("/v1beta/known", func(c *gin.Context) { httpapi.RespondData(c, http.StatusOK, true) })
	r.NoRoute(func(c *gin.Context) { c.String(http.StatusOK, "the console") })
	for p, status := range map[string]int{"/v1beta": 404, "/v1beta/x": 404, "/v1beta/known": 200, "/v1betax": 200, "/": 200} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if api := p != "/v1betax" && p != "/"; rec.Code != status || strings.Contains(rec.Body.String(), "console") == api || (rec.Header().Get("Cache-Control") == "no-store") != api {
			t.Errorf("%s = %d %q %v", p, rec.Code, rec.Body, rec.Header())
		}
	}
	if _, err := httpapi.NewRouter([]string{"not-an-ip"}); err == nil {
		t.Error("an invalid trusted proxy was accepted")
	}
}

type pinger struct{ err error }

func (p pinger) Ping(context.Context) error { return p.err }

func TestHealthz(t *testing.T) {
	built := hubcore.Revision // the handler reads it: not parallel
	t.Cleanup(func() { hubcore.Revision = built })
	hubcore.Revision = "3f2a91c"
	down := pinger{errors.New("down")}
	for _, tc := range []struct {
		db, vk pinger
		bridge func() bool
		status int
		body   string
	}{
		{pinger{}, pinger{}, nil, 200, `{"bridge_healthy":true,"db_healthy":true,"revision":"3f2a91c","status":"ok","valkey_healthy":true}`},
		{down, pinger{}, nil, 503, `{"bridge_healthy":true,"db_healthy":false,"revision":"3f2a91c","status":"unhealthy","valkey_healthy":true}`},
		{pinger{}, down, nil, 503, `{"bridge_healthy":true,"db_healthy":true,"revision":"3f2a91c","status":"unhealthy","valkey_healthy":false}`},
		{pinger{}, pinger{}, func() bool { return false }, 503, `{"bridge_healthy":false,"db_healthy":true,"revision":"3f2a91c","status":"unhealthy","valkey_healthy":true}`},
	} {
		rec := ginCall(nil, httpapi.Healthz(tc.db, tc.vk, tc.bridge))
		if rec.Code != tc.status || rec.Body.String() != tc.body {
			t.Errorf("healthz = %d %s, want %d %s", rec.Code, rec.Body, tc.status, tc.body)
		}
	}
}
