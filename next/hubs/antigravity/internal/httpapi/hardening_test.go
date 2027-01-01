package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp/agytest"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// bannedAnswer is how agy reports a call of an account Google has closed.
const bannedAnswer = "PERMISSION_DENIED: closed TOS_VIOLATION"

const helloBody = `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`

func (env *testHubEnv) addAccount(t *testing.T, name string, change func(*store.UpsertAccountInput)) *store.AccountWithKey {
	t.Helper()
	in := store.UpsertAccountInput{
		Name:           name,
		Email:          name + "@example.com",
		AccountProfile: store.AccountProfile{PlanType: "g1-ultra-tier", ProjectID: "proj-" + name},
		Tokens:         store.TokenPayload{AccessToken: "at_" + name, RefreshToken: "rt_" + name, ExpiresAt: time.Now().Add(time.Hour).Unix()},
	}
	if change != nil {
		change(&in)
	}
	acc, err := env.st.CreateOrUpdateOAuthAccount(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	env.eng.InvalidatePeerCache() // written behind the engine's back
	return acc
}

func (env *testHubEnv) view(t *testing.T, id int64) *store.AccountView {
	t.Helper()
	v, err := env.st.GetAccountViewByID(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func (env *testHubEnv) putSettings(t *testing.T, doc map[string]any) {
	t.Helper()
	if st, _, raw := doJSON(t, http.MethodPut, env.srv.URL+"/api/v1/settings", env.adminKey, nil, doc); st != http.StatusOK {
		t.Fatalf("PUT /settings %v = %d %s", doc, st, raw)
	}
}

func (env *testHubEnv) generate(t *testing.T, key string) (int, http.Header, string) {
	t.Helper()
	st, hdr, raw := doJSON(t, http.MethodPost, env.srv.URL+"/v1beta/models/gemini-2.5-flash:generateContent", key, nil, helloBody)
	return st, hdr, string(raw)
}

func (env *testHubEnv) stream(t *testing.T, key string) (int, string) {
	t.Helper()
	st, _, raw := doJSON(t, http.MethodPost, env.srv.URL+"/v1beta/models/gemini-2.5-flash:streamGenerateContent?alt=sse", key, nil, helloBody)
	return st, string(raw)
}

func (env *testHubEnv) reauthorize(t *testing.T, id int64) {
	t.Helper()
	st, _, raw := doJSON(t, http.MethodPost, env.srv.URL+"/api/v1/accounts/import", env.adminKey, nil, map[string]any{
		"account_id": id, "access_token": "at_reauthorized", "refresh_token": "", "raw_input": "",
	})
	if st != http.StatusOK {
		t.Fatalf("authorize account %d again = %d %s", id, st, raw)
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting: %s", what)
}

// A refresh that is under way when the account is authorized again must not put its tokens over the new ones.
func TestRefreshInFlightDoesNotOverwriteReauthorization(t *testing.T) {
	t.Parallel()
	env := setupTestHub(t)
	acc := env.addAccount(t, "racer", func(in *store.UpsertAccountInput) { in.Tokens.ExpiresAt = time.Now().Add(-time.Hour).Unix() })
	await, release := env.agy.Hold("refresh")
	defer release()

	done := make(chan int, 1)
	go func() {
		st, _, _ := env.generate(t, acc.AccountAPIKey)
		done <- st
	}()
	await()
	if _, err := env.st.CreateOrUpdateOAuthAccount(context.Background(), store.UpsertAccountInput{
		AccountID: acc.Account.ID, Tokens: store.TokenPayload{AccessToken: "at_new", RefreshToken: "rt_new", ExpiresAt: time.Now().Add(time.Hour).Unix()},
	}); err != nil {
		t.Fatal(err)
	}
	env.eng.OnAccountCredentialsUpdated(acc.Account.ID)
	release()
	<-done
	rt, err := env.st.GetAccountRuntime(context.Background(), acc.Account.ID)
	if err != nil || rt.Tokens.RefreshToken != "rt_new" || rt.Tokens.AccessToken != "at_new" {
		t.Fatalf("tokens after the late refresh: %+v, %v", rt.Tokens, err)
	}
	if v := env.view(t, acc.Account.ID); v.Status != store.StatusActive {
		t.Fatalf("status %q, want active", v.Status)
	}
}

// What a call brings back about an account counts only while the account is still the one it was made for, and a
// success never lifts what a parallel call has just found.
func TestLateResultsOfOneCall(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		banned    bool
		meanwhile func(env *testHubEnv, id int64)
		wantBan   string
		wantURL   string
	}{
		"ban of the former credentials": {
			banned:    true,
			meanwhile: func(env *testHubEnv, id int64) { env.reauthorize(t, id) },
		},
		"success before a ban": {
			meanwhile: func(env *testHubEnv, id int64) {
				_ = env.st.RecordAccountBanned(context.Background(), id, "TOS_VIOLATION", "", "banned", "banned", false)
			},
			wantBan: "TOS_VIOLATION",
		},
		"success before a verification": {
			meanwhile: func(env *testHubEnv, id int64) {
				_ = env.st.RecordVerificationRequired(context.Background(), id, "https://accounts.google.com/v", "verification_required: x", "x", false)
			},
			wantURL: "https://accounts.google.com/v",
		},
		"former credentials' success before a verification": {
			meanwhile: func(env *testHubEnv, id int64) {
				env.reauthorize(t, id)
				_ = env.st.RecordVerificationRequired(context.Background(), id, "https://accounts.google.com/v", "verification_required: x", "x", false)
			},
			wantURL: "https://accounts.google.com/v",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := setupTestHub(t)
			acc := env.addAccount(t, "late", nil)
			await, release := env.agy.Hold("prompt")
			defer release()
			if tc.banned {
				env.agy.Set(func(b *agytest.Behavior) { b.PromptError = bannedAnswer })
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				_, _, _ = env.generate(t, acc.AccountAPIKey)
			}()
			await()
			tc.meanwhile(env, acc.Account.ID)
			release()
			<-done
			v := env.view(t, acc.Account.ID)
			if v.BanCode != tc.wantBan || v.VerifyURL != tc.wantURL {
				t.Fatalf("ban_code %q verify_url %q, want %q %q", v.BanCode, v.VerifyURL, tc.wantBan, tc.wantURL)
			}
			if wantActive := tc.wantBan == "" && tc.wantURL == ""; (v.Status == store.StatusActive) != wantActive {
				t.Fatalf("status %q (%s)", v.Status, v.StatusReason)
			}
		})
	}
}

func sseText(t *testing.T, body string) (text string, finishes int) {
	t.Helper()
	for _, line := range strings.Split(body, "\n") {
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}
		var frame struct {
			Candidates []struct {
				FinishReason string `json:"finishReason"`
				Content      struct {
					Parts []struct {
						Text string `json:"text"`
					} `json:"parts"`
				} `json:"content"`
			} `json:"candidates"`
		}
		if err := json.Unmarshal([]byte(data), &frame); err != nil {
			t.Fatalf("frame %q: %v", data, err)
		}
		for _, c := range frame.Candidates {
			if c.FinishReason != "" {
				finishes++
			}
			for _, p := range c.Content.Parts {
				text += p.Text
			}
		}
	}
	return text, finishes
}

func TestStreamOutcomes(t *testing.T) {
	t.Parallel()
	const (
		tos  = "PERMISSION_DENIED: closed TOS_VIOLATION"
		busy = "HTTP 429 RATE_LIMIT_EXCEEDED: slow down, quota will reset after 30s"
	)
	for name, tc := range map[string]struct {
		answer   []string
		err      string
		status   int
		text     string
		finishes int
		contains string
		ban      string
		failed   bool // last_error is recorded
	}{
		"plain":              {answer: []string{"Hello <iden", " bye"}, status: 200, text: "Hello <iden bye", finishes: 1},
		"large piece":        {answer: []string{strings.Repeat("x", 5<<20)}, status: 200, text: strings.Repeat("x", 5<<20), finishes: 1},
		"quota first":        {err: busy, status: 429, contains: "model_quota_exhausted", failed: true},
		"ban first":          {err: tos, status: 403, contains: "account_banned", ban: "TOS_VIOLATION", failed: true},
		"error after output": {answer: []string{"Hello "}, err: "backend broke", status: 200, text: "Hello ", contains: "backend broke", failed: true},
		"ban after output":   {answer: []string{"Hello "}, err: tos, status: 200, text: "Hello ", contains: "account_banned", ban: "TOS_VIOLATION", failed: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := setupTestHub(t)
			acc := env.addAccount(t, "streamer", nil)
			env.agy.Set(func(b *agytest.Behavior) { b.Answer, b.PromptError, b.PromptErrorLast = tc.answer, tc.err, true })
			st, body := env.stream(t, acc.AccountAPIKey)
			if st != tc.status || !strings.Contains(body, tc.contains) {
				t.Fatalf("stream = %d %.400s", st, body)
			}
			if st == http.StatusOK {
				text, finishes := sseText(t, body)
				if text != tc.text || finishes != tc.finishes {
					t.Fatalf("text %.80q with %d finishReason, want %.80q with %d", text, finishes, tc.text, tc.finishes)
				}
			}
			v := env.view(t, acc.Account.ID)
			if v.BanCode != tc.ban || (v.LastError != "") != tc.failed || v.TotalRequests != 1 {
				t.Fatalf("recorded ban_code %q last_error %q requests %d", v.BanCode, v.LastError, v.TotalRequests)
			}
		})
	}
}

func TestEgressPoliciesStopCallsBeforeTheUpstream(t *testing.T) {
	t.Parallel()
	const socks = "proxy.test:1080"
	setEgress := func(env *testHubEnv, id int64, ip, org string) {
		if err := env.st.UpdateAccountEgressJSON(context.Background(), id, fmt.Sprintf(`{"ip":%q,"org":%q,"checked_at":"2026-12-29T00:00:00Z"}`, ip, org)); err != nil {
			t.Fatal(err)
		}
		env.eng.InvalidatePeerCache()
	}
	for name, tc := range map[string]struct {
		setting string
		proxy   bool
		arrange func(env *testHubEnv, self, peer int64)
		retry   string
	}{
		"require_proxy": {setting: "require_proxy", retry: "120", arrange: func(*testHubEnv, int64, int64) {}},
		"shared IP": {setting: "block_shared_egress", retry: "300", arrange: func(env *testHubEnv, self, peer int64) {
			setEgress(env, self, "198.51.100.7", "")
			setEgress(env, peer, "198.51.100.7", "")
		}},
		"shared proxy": {setting: "block_shared_egress", proxy: true, retry: "300", arrange: func(*testHubEnv, int64, int64) {}},
		"exit of a banned account": {setting: "block_tainted_ip", retry: "600", arrange: func(env *testHubEnv, self, peer int64) {
			setEgress(env, self, "198.51.100.7", "")
			setEgress(env, peer, "198.51.100.7", "")
			banThroughCall(t, env, peer)
			// Its exit stays known after the account is gone.
			if st, _, raw := doJSON(t, http.MethodDelete, fmt.Sprintf("%s/api/v1/accounts/%d", env.srv.URL, peer), env.adminKey, nil, nil); st != http.StatusOK {
				t.Fatalf("DELETE = %d %s", st, raw)
			}
		}},
		"datacenter": {setting: "block_datacenter_asn", retry: "600", arrange: func(env *testHubEnv, self, _ int64) {
			setEgress(env, self, "203.0.113.5", "AS16276 OVH SAS")
		}},
		"same /24": {setting: "block_same_subnet24", retry: "300", arrange: func(env *testHubEnv, self, peer int64) {
			setEgress(env, self, "198.51.100.7", "")
			setEgress(env, peer, "198.51.100.8", "")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := setupTestHub(t)
			withProxy := func(in *store.UpsertAccountInput) {
				if tc.proxy {
					in.ProxyURL = "socks5h://user:pass@" + socks
				}
			}
			self, peer := env.addAccount(t, "self", withProxy), env.addAccount(t, "peer", withProxy)
			tc.arrange(env, self.Account.ID, peer.Account.ID)
			if st, _, body := env.generate(t, self.AccountAPIKey); st != http.StatusOK {
				t.Fatalf("with the policy off = %d %s", st, body)
			}
			env.putSettings(t, map[string]any{tc.setting: true})
			before := len(env.agy.Calls("prompt"))
			st, hdr, body := env.generate(t, self.AccountAPIKey)
			if st != http.StatusBadGateway || !strings.Contains(body, `"proxy_error"`) || hdr.Get("Retry-After") != tc.retry {
				t.Fatalf("generate = %d retry %q %s", st, hdr.Get("Retry-After"), body)
			}
			if st, body := env.stream(t, self.AccountAPIKey); st != http.StatusBadGateway || !strings.Contains(body, `"proxy_error"`) {
				t.Fatalf("stream = %d %s", st, body)
			}
			if got := len(env.agy.Calls("prompt")); got != before {
				t.Fatalf("%d calls reached the upstream", got-before)
			}
			if v := env.view(t, self.Account.ID); v.Status != store.StatusActive {
				t.Fatalf("the policy changed the account to %q", v.Status)
			}
			usageStatus, _, raw := doJSON(t, http.MethodGet, env.srv.URL+"/api/v1/account/usage", self.AccountAPIKey, nil, nil)
			if tc.setting == "require_proxy" && usageStatus != http.StatusBadGateway {
				t.Fatalf("usage without a proxy = %d %s", usageStatus, raw)
			}
			if tc.setting != "require_proxy" && !strings.Contains(string(raw), `"preflight_blocked":true`) {
				t.Fatalf("usage = %d %s", usageStatus, raw)
			}
		})
	}
}

func banThroughCall(t *testing.T, env *testHubEnv, id int64) {
	t.Helper()
	env.agy.Set(func(b *agytest.Behavior) { b.PromptError = bannedAnswer })
	defer env.agy.Set(func(b *agytest.Behavior) { b.PromptError = "" })
	key, err := env.st.RevealAccountAPIKey(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if st, _, raw := env.generate(t, key); st != http.StatusForbidden || !strings.Contains(raw, "account_banned") {
		t.Fatalf("banned call = %d %s", st, raw)
	}
}

func TestProxyBindingChecksSharedExit(t *testing.T) {
	t.Parallel()
	env := setupTestHub(t)
	const proxy = "socks5h://user:pass@192.0.2.10:1080"
	env.addAccount(t, "owner", func(in *store.UpsertAccountInput) { in.ProxyURL = proxy })
	other := env.addAccount(t, "other", nil)
	env.putSettings(t, map[string]any{"block_shared_egress": true})
	for _, call := range []struct {
		method, path, key string
		body              map[string]any
	}{
		{http.MethodPatch, fmt.Sprintf("/api/v1/accounts/%d", other.Account.ID), env.adminKey, map[string]any{"proxy_url": proxy}},
		{http.MethodPatch, "/api/v1/account/self", other.AccountAPIKey, map[string]any{"proxy_url": proxy}},
		{http.MethodPost, "/api/v1/accounts/import", env.adminKey, map[string]any{"account_id": other.Account.ID, "proxy_url": proxy, "raw_input": "1//0gSomeSyntheticRefreshToken0001"}},
	} {
		st, _, raw := doJSON(t, call.method, env.srv.URL+call.path, call.key, nil, call.body)
		if st != http.StatusConflict || !strings.Contains(string(raw), "proxy_shared") {
			t.Errorf("%s %s = %d %s", call.method, call.path, st, raw)
		}
	}
	if v := env.view(t, other.Account.ID); v.HasProxy {
		t.Error("the refused proxy was stored")
	}
}

// authorize runs a whole Google authorization started with body, and returns the answer to the exchange.
func (env *testHubEnv) authorize(t *testing.T, body map[string]any) (int, string) {
	t.Helper()
	st, _, raw := doJSON(t, http.MethodPost, env.srv.URL+"/api/v1/oauth/google/start", env.adminKey, nil, body)
	var doc struct {
		Data struct {
			SessionID    string `json:"session_id"`
			AuthorizeURL string `json:"authorize_url"`
		} `json:"data"`
	}
	if st != http.StatusOK { // refused before agy has asked for anything
		return st, string(raw)
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	_, query, _ := strings.Cut(doc.Data.AuthorizeURL, "?")
	q, err := url.ParseQuery(query)
	if err != nil {
		t.Fatal(err)
	}
	st, _, raw = doJSON(t, http.MethodPost, env.srv.URL+"/api/v1/oauth/google/exchange", env.adminKey, nil, map[string]any{
		"session_id": doc.Data.SessionID, "callback_url": "https://antigravity.google/oauth-callback?code=c1&state=" + url.QueryEscape(q.Get("state")),
	})
	return st, string(raw)
}

// block_shared_egress keeps a proxy to one Google account, which may itself be authorized again through it: whose proxy
// it is shows only once Google has named the account.
func TestSharedExitPolicyKnowsTheSameGoogleAccount(t *testing.T) {
	t.Parallel()
	env := setupTestHub(t)
	const proxy = "socks5h://user:pass@proxy.test:1080"
	owner := env.addAccount(t, "owner", func(in *store.UpsertAccountInput) { in.SubjectID, in.ProxyURL = "sub-owner", proxy })
	other := env.addAccount(t, "other", nil)
	env.putSettings(t, map[string]any{"block_shared_egress": true})

	importWith := func(body map[string]any, hdr map[string]string) (int, string) {
		body["raw_input"] = "1//0gSomeSyntheticRefreshToken0001"
		st, _, raw := doJSON(t, http.MethodPost, env.srv.URL+"/api/v1/accounts/import", env.adminKey, hdr, body)
		return st, string(raw)
	}
	for name, onboard := range map[string]func(map[string]any) (int, string){
		"import": func(body map[string]any) (int, string) { return importWith(body, nil) },
		"oauth":  func(body map[string]any) (int, string) { return env.authorize(t, body) },
	} {
		for email, want := range map[string]int{"owner@example.com": http.StatusOK, "other@example.com": http.StatusConflict, "new@example.com": http.StatusConflict} {
			env.agy.Set(func(b *agytest.Behavior) { b.Email = email })
			st, raw := onboard(map[string]any{"proxy_url": proxy})
			if st != want || (want == http.StatusConflict) != strings.Contains(raw, "proxy_shared") {
				t.Errorf("%s of %s = %d %s, want %d", name, email, st, raw, want)
			}
		}
	}

	// Without a proxy in the request the account keeps its own.
	env.agy.Set(func(b *agytest.Behavior) { b.Email = "owner@example.com" })
	if st, raw := importWith(map[string]any{}, nil); st != http.StatusOK {
		t.Errorf("import without a proxy = %d %s", st, raw)
	}
	// A caller that means another account must not end up with this one.
	wrong := map[string]string{identity.Identity.HeaderVerifyKeyHash(): crypto.HashToken(other.AccountAPIKey)}
	if st, raw := importWith(map[string]any{}, wrong); st != http.StatusConflict || strings.Contains(raw, "proxy_shared") {
		t.Errorf("import with the key hash of another account = %d %s", st, raw)
	}

	ctx := context.Background()
	if _, total, err := env.st.ListAccounts(ctx, store.ListAccountsFilter{Page: 1, PageSize: 10}); err != nil || total != 2 {
		t.Fatalf("%d accounts, %v", total, err)
	}
	rt, err := env.st.GetAccountRuntime(ctx, owner.Account.ID)
	if err != nil || rt.Tokens.RefreshToken != "1//0gSomeSyntheticRefreshToken0001" || rt.ProxyURL != proxy || rt.Account.SubjectID != "sub-owner" {
		t.Fatalf("owner after its re-imports: %+v, %v", rt, err)
	}
	if v := env.view(t, other.Account.ID); v.HasProxy {
		t.Error("the refused proxy was stored")
	}
}

// The proxy of an unnamed account is checked before its credentials go to Google. Only what depends on whose account it
// is waits for Google's answer.
func TestLoginProxyIsCheckedBeforeGoogle(t *testing.T) {
	t.Parallel()
	const proxy = "socks5h://user:pass@198.51.100.25:1080"
	for name, tc := range map[string]struct {
		block   []string
		owners  []string
		banned  bool
		email   string
		status  int
		signIns int // how often agy gets to sign in, per way
	}{
		"proxy of a banned account":       {block: []string{"block_tainted_ip"}, owners: []string{"owner"}, banned: true, email: "new@example.com", status: 409},
		"proxy of two accounts":           {block: []string{"block_shared_egress"}, owners: []string{"owner", "second"}, email: "owner@example.com", status: 409},
		"own proxy":                       {block: []string{"block_shared_egress", "block_same_subnet24", "block_tainted_ip"}, owners: []string{"owner"}, email: "Owner@Example.com", status: 200, signIns: 1},
		"proxy of another account":        {block: []string{"block_shared_egress"}, owners: []string{"owner"}, email: "new@example.com", status: 409, signIns: 1},
		"/24 of the proxy's only account": {block: []string{"block_same_subnet24"}, owners: []string{"owner"}, email: "new@example.com", status: 409, signIns: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := setupTestHub(t)
			for _, owner := range tc.owners {
				id := env.addAccount(t, owner, func(in *store.UpsertAccountInput) { in.ProxyURL = proxy }).Account.ID
				if err := env.st.UpdateAccountEgressJSON(context.Background(), id, `{"ip":"198.51.100.25","checked_at":"2026-12-29T00:00:00Z"}`); err != nil {
					t.Fatal(err)
				}
				env.eng.InvalidatePeerCache()
				if tc.banned {
					banThroughCall(t, env, id)
				}
			}
			env.agy.Set(func(b *agytest.Behavior) { b.Email = tc.email })
			settings := map[string]any{}
			for _, key := range tc.block {
				settings[key] = true
			}
			env.putSettings(t, settings)
			st, _, raw := doJSON(t, http.MethodPost, env.srv.URL+"/api/v1/accounts/import", env.adminKey, nil, map[string]any{"proxy_url": proxy, "raw_input": "1//0gSomeSyntheticRefreshToken0001"})
			if calls := len(env.agy.Calls("refresh")); st != tc.status || calls != tc.signIns {
				t.Fatalf("import = %d with %d sign-ins, want %d with %d: %s", st, calls, tc.status, tc.signIns, raw)
			}
			if st, raw := env.authorize(t, map[string]any{"proxy_url": proxy}); st != tc.status || len(env.agy.Calls("exchanged")) != tc.signIns {
				t.Fatalf("authorization = %d with %d sign-ins: %s", st, len(env.agy.Calls("exchanged")), raw)
			}
			if _, total, err := env.st.ListAccounts(context.Background(), store.ListAccountsFilter{Page: 1, PageSize: 10}); err != nil || total != int64(len(tc.owners)) {
				t.Fatalf("%d accounts, %v", total, err)
			}
		})
	}
}

func TestCompletedCallRefreshesOldQuota(t *testing.T) {
	t.Parallel()
	env := setupTestHubWithOptions(t, hubOptions{lazyQuotaDelay: time.Millisecond})
	acc := env.addAccount(t, "lazy", nil)
	if st, _, body := env.generate(t, acc.AccountAPIKey); st != http.StatusOK {
		t.Fatalf("generate = %d %s", st, body)
	}
	want := time.Date(2031, 1, 5, 12, 34, 56, 0, time.UTC).Unix()
	eventually(t, "weekly_reset_unix is stored", func() bool { return env.view(t, acc.Account.ID).WeeklyResetUnix == want })
}

func TestOnboardingAccountWaitingForVerification(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		sessionError, log, wantURL string
	}{
		"session refused": {"Authentication required", "HTTP 403 VALIDATION_REQUIRED https://accounts.google.com/verify", "https://accounts.google.com/verify"},
		"only logged":     {"", "HTTP 403 VALIDATION_REQUIRED https://accounts.google.com/verify", "https://accounts.google.com/verify"},
		"no URL":          {"HTTP 403: Verify your account", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := setupTestHub(t)
			env.agy.Set(func(b *agytest.Behavior) { b.SessionError, b.SessionLog = tc.sessionError, tc.log })
			st, _, raw := doJSON(t, http.MethodPost, env.srv.URL+"/api/v1/accounts/import", env.adminKey, nil, map[string]any{"raw_input": "1//0gSomeSyntheticRefreshToken0001"})
			var doc struct {
				Data struct {
					Account struct {
						ID int64 `json:"id"`
					} `json:"account"`
				} `json:"data"`
			}
			if err := json.Unmarshal(raw, &doc); err != nil || st != http.StatusOK {
				t.Fatalf("import = %d %s", st, raw)
			}
			v := env.view(t, doc.Data.Account.ID)
			if v.Status != store.StatusError || !strings.HasPrefix(v.StatusReason, "verification_required") || v.VerifyURL != tc.wantURL {
				t.Fatalf("stored %q %q %q", v.Status, v.StatusReason, v.VerifyURL)
			}
			env.agy.Set(func(b *agytest.Behavior) { b.SessionError, b.SessionLog = "", "" })
			// A completed call is no proof of the verification; a probe is.
			if st, _, body := env.generate(t, mustKey(t, env, v.ID)); st != http.StatusOK {
				t.Fatalf("generate = %d %s", st, body)
			}
			if v := env.view(t, v.ID); v.Status != store.StatusError {
				t.Fatalf("an ordinary call made it %q", v.Status)
			}
		})
	}
}

func mustKey(t *testing.T, env *testHubEnv, id int64) string {
	t.Helper()
	key, err := env.st.RevealAccountAPIKey(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func TestOnboardingTargets(t *testing.T) {
	t.Parallel()
	env := setupTestHub(t)
	ctx := context.Background()
	importAs := func(body map[string]any) (int, string) {
		body["raw_input"] = "1//0gSomeSyntheticRefreshToken0001"
		st, _, raw := doJSON(t, http.MethodPost, env.srv.URL+"/api/v1/accounts/import", env.adminKey, nil, body)
		return st, string(raw)
	}
	// The same Google account twice is one account.
	if st, raw := importAs(map[string]any{}); st != http.StatusOK {
		t.Fatalf("import = %d %s", st, raw)
	}
	if st, raw := importAs(map[string]any{}); st != http.StatusOK {
		t.Fatalf("second import = %d %s", st, raw)
	}
	if _, total, err := env.st.ListAccounts(ctx, store.ListAccountsFilter{Page: 1, PageSize: 10}); err != nil || total != 1 {
		t.Fatalf("%d accounts, %v", total, err)
	}

	target := env.addAccount(t, "target", func(in *store.UpsertAccountInput) { in.ProxyURL = "socks5h://user:pass@127.0.0.1:1" })
	other := env.addAccount(t, "other", nil)
	if st, raw := importAs(map[string]any{"account_api_key": "agh_ak_unknown", "account_id": target.Account.ID}); st != http.StatusNotFound {
		t.Errorf("unknown key = %d %s", st, raw)
	}
	if st, raw := importAs(map[string]any{"account_api_key": target.AccountAPIKey, "account_id": other.Account.ID}); st != http.StatusBadRequest {
		t.Errorf("key and ID of two accounts = %d %s", st, raw)
	}
	if st, raw := importAs(map[string]any{"remote_account_id": target.Account.ID, "account_id": other.Account.ID}); st != http.StatusBadRequest {
		t.Errorf("two IDs = %d %s", st, raw)
	}
	// Named by its key alone, the account is still authorized through its own proxy, which refuses here.
	before := len(env.agy.Calls("acp"))
	if st, raw := importAs(map[string]any{"account_api_key": target.AccountAPIKey}); st != http.StatusBadGateway || !strings.Contains(raw, "proxy_error") {
		t.Errorf("import through a dead proxy = %d %s", st, raw)
	}
	for _, call := range env.agy.Calls("acp")[before:] {
		if call.Proxy != "socks5h://user:pass@127.0.0.1:1" {
			t.Errorf("agy got the refresh token with the proxy %q", call.Proxy)
		}
	}
}

// An access token that Google refuses before its time is replaced by agy, and the call then succeeds.
func TestACPUnauthorizedIsRefreshedAndReplayed(t *testing.T) {
	t.Parallel()
	env := setupTestHub(t)
	env.agy.Set(func(b *agytest.Behavior) { b.Answer = []string{"AT=$AT"} })
	stale := func(in *store.UpsertAccountInput) { in.Tokens.AccessToken = "stale_" + in.Name }

	acc := env.addAccount(t, "generate", stale)
	if st, _, body := env.generate(t, acc.AccountAPIKey); st != http.StatusOK || !strings.Contains(body, "AT=at_fresh_") {
		t.Fatalf("generate = %d %s", st, body)
	}
	if got := len(env.agy.Calls("refresh")); got != 1 {
		t.Fatalf("%d refreshes, want 1", got)
	}
	acc = env.addAccount(t, "stream", stale)
	if st, body := env.stream(t, acc.AccountAPIKey); st != http.StatusOK || !strings.Contains(body, "AT=at_fresh_") {
		t.Fatalf("stream = %d %s", st, body)
	}
	acc = env.addAccount(t, "usage", stale)
	if st, _, raw := doJSON(t, http.MethodGet, env.srv.URL+"/api/v1/account/usage", acc.AccountAPIKey, nil, nil); st != http.StatusOK {
		t.Fatalf("usage = %d %s", st, raw)
	}
	if v := env.view(t, acc.Account.ID); v.Status != store.StatusActive {
		t.Fatalf("status %q (%s)", v.Status, v.StatusReason)
	}
	acc = env.addAccount(t, "revoked", func(in *store.UpsertAccountInput) {
		in.Tokens.AccessToken, in.Tokens.RefreshToken = "stale_x", "rt_revoked"
	})
	if st, _, body := env.generate(t, acc.AccountAPIKey); st != http.StatusUnauthorized {
		t.Fatalf("revoked = %d %s", st, body)
	}
	if v := env.view(t, acc.Account.ID); v.Status != store.StatusAuthExpired {
		t.Fatalf("revoked account is %q", v.Status)
	}
}

func TestHealthzTellsWhetherAgyCanRun(t *testing.T) {
	built := hubcore.Revision // the handler reads it: not parallel
	t.Cleanup(func() { hubcore.Revision = built })
	hubcore.Revision = "3f2a91c"
	for bin, want := range map[string]struct {
		code int
		doc  map[string]any
	}{
		"":                 {200, map[string]any{"status": "ok", "db_healthy": true, "valkey_healthy": true, "bridge_healthy": true, "effective_engine": "acp", "agy_available": true, "revision": "3f2a91c"}},
		"/nonexistent/agy": {503, map[string]any{"status": "unhealthy", "db_healthy": true, "valkey_healthy": true, "bridge_healthy": false, "effective_engine": "acp", "agy_available": false, "revision": "3f2a91c"}},
	} {
		env := setupTestHubWithOptions(t, hubOptions{agyBin: bin})
		st, _, raw := doJSON(t, http.MethodGet, env.srv.URL+"/healthz", "", nil, nil)
		var doc map[string]any
		_ = json.Unmarshal(raw, &doc)
		if st != want.code || fmt.Sprint(doc) != fmt.Sprint(want.doc) {
			t.Fatalf("healthz = %d %s", st, raw)
		}
	}
}

// Two changes at once both last: neither writes back what the other has replaced.
func TestSettingsChangesAtOnce(t *testing.T) {
	t.Parallel()
	env := setupTestHub(t)
	docs := []map[string]any{
		{"block_shared_egress": true}, {"block_tainted_ip": true}, {"block_datacenter_asn": true}, {"block_same_subnet24": true},
		{"session_recycle_turns": 77}, {"normalize_requests": false},
	}
	done := make(chan int, len(docs))
	for _, doc := range docs {
		go func() {
			st, _, _ := doJSON(t, http.MethodPut, env.srv.URL+"/api/v1/settings", env.adminKey, nil, doc)
			done <- st
		}()
	}
	for range docs {
		if st := <-done; st != http.StatusOK {
			t.Errorf("PUT /settings = %d", st)
		}
	}
	stored, err := env.st.GetHubSettings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	live, _ := json.Marshal(env.eng.Settings())
	for _, doc := range docs {
		for key, want := range doc {
			for where, raw := range map[string][]byte{"stored": stored, "live": live} {
				var got map[string]any
				_ = json.Unmarshal(raw, &got)
				if fmt.Sprint(got[key]) != fmt.Sprint(want) {
					t.Errorf("%s %s = %v, want %v", where, key, got[key], want)
				}
			}
		}
	}
}
