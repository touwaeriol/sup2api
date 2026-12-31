package gateway

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/testutil"
)

func (e *env) stickyStats(rule string) map[string]string {
	e.t.Helper()
	m, err := e.rdb.HGetAll(context.Background(), stickyStatsKey(rule)).Result()
	if err != nil {
		e.t.Fatal(err)
	}
	return m
}

func TestStickyHitAndRebind(t *testing.T) {
	e := newEnv(t)
	e.enableSticky(onFailureFailover)
	// Make account 2 the normal choice after the first binding, to prove
	// the binding (not priority) decides.
	sess := withSession(body(testModel, false), "user_abc_account__session_1")
	if r := e.messages(sess); r.status != 200 {
		t.Fatalf("first: %d", r.status)
	}
	rec := e.record()
	if rec.StickyRule != "claude-code-session" || rec.StickyHit {
		t.Fatalf("first request sticky: %+v", rec)
	}
	first := e.up.last().key
	e.accounts.mu.Lock()
	e.accounts.accounts[2].Priority = 100 // would win without the binding
	e.accounts.mu.Unlock()
	for i := 0; i < 3; i++ {
		e.messages(sess)
		if rec := e.record(); !rec.StickyHit {
			t.Fatalf("request %d not a sticky hit", i)
		}
		if k := e.up.last().key; k != first {
			t.Fatalf("session moved to %s (bound %s)", k, first)
		}
	}
	st := e.stickyStats("claude-code-session")
	if st["hits"] != "3" || st["misses"] != "1" {
		t.Fatalf("stats %v", st)
	}
	// Bound account fails -> failover and rebind.
	e.up.set(first, &upstreamRule{status: 529})
	if r := e.messages(sess); r.status != 200 {
		t.Fatalf("failover: %d", r.status)
	}
	moved := e.up.last().key
	e.record()
	if moved == first {
		t.Fatal("did not fail over")
	}
	if st := e.stickyStats("claude-code-session"); st["rebinds"] != "1" {
		t.Fatalf("rebinds %v", st)
	}
	e.up.set(first, nil)
	e.messages(sess)
	e.record()
	if k := e.up.last().key; k != moved {
		t.Fatalf("after rebind went to %s, want %s", k, moved)
	}
	// A different session is independent; a request without session is not sticky.
	e.messages(body(testModel, false))
	if rec := e.record(); rec.StickyRule != "" {
		t.Fatalf("no-session request got sticky rule %q", rec.StickyRule)
	}
}

func TestStickyKeyFormatAndTTL(t *testing.T) {
	e := newEnv(t)
	e.enableSticky(onFailureFailover)
	e.messages(withSession(body(testModel, false), "s-1"))
	e.record()
	keys := e.mr.Keys()
	var binding string
	for _, k := range keys {
		if strings.HasPrefix(k, "sticky:claude-code-session:") {
			binding = k
		}
	}
	want := stickyKey(&stickyRule{Name: "claude-code-session", KeyIncludes: []string{"group", "rule"}}, testGroup, testModel, "s-1")
	if binding != want || !strings.HasPrefix(binding, "sticky:claude-code-session:3:_:") {
		t.Fatalf("binding key %q, want %q (keys %v)", binding, want, keys)
	}
	if ttl := e.mr.TTL(binding); ttl <= 3600e9 || ttl > 14400e9 {
		t.Fatalf("ttl %v", ttl)
	}
	if v, _ := e.mr.Get(binding); v != "1" {
		t.Fatalf("bound to %q", v)
	}
	// keyIncludes with model keeps the model segment; without model/group collapses those dimensions.
	km := stickyKey(&stickyRule{Name: "r", KeyIncludes: []string{"group", "model", "rule"}}, testGroup, testModel, "v")
	if !strings.HasPrefix(km, "sticky:r:3:"+testModel+":") {
		t.Fatalf("model key %s", km)
	}
	k := stickyKey(&stickyRule{Name: "r", KeyIncludes: []string{"rule"}}, 9, "m", "v")
	if !strings.HasPrefix(k, "sticky:r:_:_:") {
		t.Fatalf("key %s", k)
	}
}

func TestStickyOnFailureStick(t *testing.T) {
	e := newEnv(t)
	e.enableSticky(onFailureStick)
	sess := withSession(body(testModel, false), "stick-session")
	e.messages(sess)
	e.record()
	bound := e.up.last().key
	e.up.set(bound, &upstreamRule{status: 529})
	n := len(e.up.keys())
	r := e.messages(sess)
	if r.status != 529 {
		t.Fatalf("stick should return the upstream error: %d %s", r.status, r.body)
	}
	if got := len(e.up.keys()) - n; got != 1 {
		t.Fatalf("stick rule failed over (%d upstream calls)", got)
	}
	if rec := e.record(); !rec.StickyHit || rec.Success {
		t.Fatalf("record %+v", rec)
	}
}

func TestStickyBindingDroppedWhenAccountDisabled(t *testing.T) {
	e := newEnv(t)
	e.enableSticky(onFailureFailover)
	sess := withSession(body(testModel, false), "disable-session")
	e.messages(sess)
	e.record()
	key := stickyKey(e.gw.rules.override[0], testGroup, testModel, "disable-session")
	if !e.mr.Exists(key) {
		t.Fatal("no binding")
	}
	// 401 disables the bound account; the binding is dropped, then rebound.
	e.up.set("acc-1", &upstreamRule{status: 401})
	e.messages(sess)
	e.record()
	if v, _ := e.mr.Get(key); v != "2" {
		t.Fatalf("binding after disable = %q", v)
	}
	// Admin disables account 2 out of band: binding deleted at pick time.
	e.accounts.AutoDisable(context.Background(), 2, "admin")
	e.messages(sess)
	e.record()
	if v, _ := e.mr.Get(key); v != "3" {
		t.Fatalf("binding after admin disable = %q", v)
	}
	if st := e.stickyStats("claude-code-session"); st["rebinds"] != "0" && st["rebinds"] != "" {
		// Dropped bindings are new bindings, not rebinds.
		t.Fatalf("rebinds %v", st)
	}
}

func TestStickyKeepOnAccountDisabled(t *testing.T) {
	e := newEnv(t)
	e.enableSticky(onFailureFailover)
	e.setSettings(noQueueSettings(), StickySettings{Enabled: true, DefaultTTLSeconds: 60, KeepOnAccountDisabled: true})
	sess := withSession(body(testModel, false), "keep-session")
	e.messages(sess)
	e.record()
	e.accounts.AutoDisable(context.Background(), 1, "admin")
	e.messages(sess)
	e.record()
	// Served by another account; the session keeps its binding and goes back
	// when the account does.
	if k := e.up.last().key; k == "acc-1" {
		t.Fatalf("served by the disabled account")
	}
	key := stickyKey(e.gw.rules.override[0], testGroup, testModel, "keep-session")
	if v, _ := e.mr.Get(key); v != "1" {
		t.Fatalf("binding %q", v)
	}
}

func TestStickyDisabledGlobally(t *testing.T) {
	e := newEnv(t)
	e.enableSticky(onFailureFailover)
	e.setSettings(noQueueSettings(), StickySettings{Enabled: false, DefaultTTLSeconds: 60})
	e.messages(withSession(body(testModel, false), "x"))
	if rec := e.record(); rec.StickyRule != "" {
		t.Fatalf("sticky while disabled: %+v", rec)
	}
}

type fakeScheduler struct {
	gotRank *pluginv1.RankAccountsRequest
	ranked  []*pluginv1.RankedAccount
}

func (s *fakeScheduler) RankAccounts(_ context.Context, in *pluginv1.RankAccountsRequest) (*pluginv1.RankAccountsResponse, error) {
	s.gotRank = in
	return &pluginv1.RankAccountsResponse{Accounts: s.ranked}, nil
}

func TestStickyKeySources(t *testing.T) {
	e := newEnv(t)
	sched := &fakeScheduler{}
	e.gen.scheds["anthropic"] = sched
	mk := func(src ...manifest.StickyKeySource) *stickyRule {
		return &stickyRule{Name: "r", KeySources: src}
	}
	c := &call{g: e.gw, gen: e.gen, ep: endpointOf(t, builtinPlatform(t, "anthropic"), "anthropic.messages"), model: testModel}
	c.principal = e.auth.keys[testKey]
	c.body = []byte(`{"model":"m","metadata":{"user_id":"user_x_session_abc","conv":"42"},"n":5}`)
	// A gin context is needed for headers.
	ginCtx, req := newTestContext(map[string]string{"X-Session-Id": "hdr-1"})
	c.c = ginCtx
	_ = req
	ctx := context.Background()
	cases := []struct {
		rule *stickyRule
		want string
	}{
		{mk(manifest.StickyKeySource{Type: "body", Path: "metadata.missing"}, manifest.StickyKeySource{Type: "header", Name: "x-session-id"}), "hdr-1"},
		{mk(manifest.StickyKeySource{Type: "body", Path: "n"}), "5"},
		{mk(manifest.StickyKeySource{Type: "api_key"}), "5"},
		{mk(manifest.StickyKeySource{Type: "user"}), strconv.FormatInt(testUser, 10)},
		// A "plugin" source (removed, CONTRACTS §5.6) yields nothing even with
		// a scheduling plugin present: no plugin is ever asked.
		{mk(manifest.StickyKeySource{Type: "plugin"}), ""},
	}
	for i, tc := range cases {
		if got := c.stickyValue(ctx, tc.rule); got != tc.want {
			t.Fatalf("case %d: got %q want %q", i, got, tc.want)
		}
	}
	if sched.gotRank != nil {
		t.Fatal("a plugin took part in the session value")
	}
	// valueRegex extracts the first group.
	r := mk(manifest.StickyKeySource{Type: "body", Path: "metadata.user_id"})
	r.ValueRegex = `session_([a-z]+)$`
	rules := activeRules([]*stickyRule{{Name: "r", Enabled: true, KeySources: r.KeySources, ValueRegex: r.ValueRegex}})
	if got := c.stickyValue(ctx, rules[0]); got != "abc" {
		t.Fatalf("regex value %q", got)
	}
	rules[0].re = mustRegexp(`^nomatch$`)
	if got := c.stickyValue(ctx, rules[0]); got != "" {
		t.Fatalf("non matching regex value %q", got)
	}
}

func TestStickyRuleMatching(t *testing.T) {
	r := &stickyRule{Match: manifest.StickyMatch{Protocols: []string{"anthropic.messages"}, Models: []string{"claude-*"},
		UserAgentContains: []string{"claude-cli"}}}
	if !r.matches("anthropic.messages", "claude-x", "Claude-CLI/1.0") {
		t.Fatal("should match")
	}
	if r.matches("anthropic.messages", "gpt-4", "claude-cli") || r.matches("openai.chat", "claude-x", "claude-cli") ||
		r.matches("anthropic.messages", "claude-x", "curl/8") {
		t.Fatal("should not match")
	}
	// Same-name shadowing: admin over built-in; disabled rules are dropped.
	list := activeRules([]*stickyRule{
		{Name: "a", Source: sourceBuiltin, Enabled: true},
		{Name: "a", Source: sourceAdmin, Enabled: true},
		{Name: "b", Source: sourceAdmin, Enabled: false},
		{Name: "c", Source: sourceAdmin, Enabled: true, ValueRegex: "("},
		{Name: "d", Source: sourceBuiltin, Enabled: true},
		{Name: "e", Source: sourceBuiltin, Enabled: false},
	})
	if len(list) != 2 || list[0].Source != sourceAdmin || list[1].Name != "d" || list[1].Source != sourceBuiltin {
		t.Fatalf("active rules %+v", list)
	}
}

// Admin rules may only name protocols some platform endpoint declares: a typo
// would silently never match. Needs a database.
func TestStickyRuleProtocolValidation(t *testing.T) {
	e := newDBEnv(t, withRegistry(newFakeGen()))
	create := func(name string, match any) (int, gjson.Result) {
		body := map[string]any{"name": name, "key_sources": []any{map[string]any{"type": "user"}}}
		if match != nil {
			body["match"] = match
		}
		return e.api("POST", "/sticky-rules", body)
	}
	code, res := create("ghost-protocol", map[string]any{"protocols": []string{"anthropic.mesages"}})
	fe := res.Get(`error.details.fields.#(field=="match.protocols")`)
	if code != 400 || !fe.Exists() || fe.Get("code").String() != "invalid" ||
		!strings.Contains(fe.Get("message").String(), "anthropic.mesages") {
		t.Fatalf("unknown protocol: %d %s", code, res.Raw)
	}
	// Known protocols, a pattern over known protocols, an empty list and no
	// match at all (any protocol) are all accepted.
	for i, match := range []any{
		map[string]any{"protocols": []string{"anthropic.messages", "openai.chat"}},
		map[string]any{"protocols": []string{"gemini.*"}},
		map[string]any{"protocols": []string{}},
		nil,
	} {
		if code, res := create("ok-"+itoa(int64(i)), match); code != 201 {
			t.Fatalf("case %d: %d %s", i, code, res.Raw)
		}
	}
	// A rule whose platform went away stays editable: a full-body PATCH may
	// resubmit the protocols it already had, only added ones are checked.
	var id int64
	if err := e.db.SQL.QueryRowContext(context.Background(), `
		INSERT INTO sticky_rules (name, source, enabled, priority, match, key_sources, value_regex, ttl_seconds,
			key_includes, on_failure, updated_at)
		VALUES ('stale-protocol', 'admin', true, 100, $1, $2, '', 0, $3, 'failover', now()) RETURNING id`,
		mustJSON(manifest.StickyMatch{Protocols: []string{"ghost.chat"}}),
		mustJSON([]manifest.StickyKeySource{{Type: "user"}}), mustJSON(defaultKeyIncludes)).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if code, res := e.api("PATCH", "/sticky-rules/"+itoa(id), map[string]any{"enabled": false}); code != 200 ||
		res.Get("data.enabled").Bool() {
		t.Fatalf("patch enabled only: %d %s", code, res.Raw)
	}
	if code, res := e.api("PATCH", "/sticky-rules/"+itoa(id), map[string]any{"ttl_seconds": 60,
		"match": map[string]any{"protocols": []string{"ghost.chat"}}}); code != 200 || res.Get("data.ttl_seconds").Int() != 60 {
		t.Fatalf("patch keeping a stale protocol: %d %s", code, res.Raw)
	}
	code, res = e.api("PATCH", "/sticky-rules/"+itoa(id), map[string]any{
		"match": map[string]any{"protocols": []string{"ghost.chat", "anthropic.mesages"}}})
	if code != 400 || res.Get(`error.details.fields.#(field=="match.protocols").code`).String() != "invalid" ||
		!strings.Contains(res.Raw, "anthropic.mesages") {
		t.Fatalf("patch adding an unknown protocol: %d %s", code, res.Raw)
	}
}

// RequestMeta names the endpoint and the sticky session: hooks (which run
// before the binding is read) and the upstream build see the same opaque
// fingerprint, the HMAC of the sticky key under the installation's key,
// never the client's session value.
func TestRequestMetaEndpointAndSessionFingerprint(t *testing.T) {
	e := newEnv(t)
	e.enableSticky(onFailureFailover)
	h := &fakeHook{}
	e.addHook(guardHook(300, "open"), []string{"model", "prompt_text"}, h)
	e.gw.fingerprintKey = []byte("installation key")
	fingerprint := func(session string) string {
		mac := hmac.New(sha256.New, []byte("installation key"))
		mac.Write([]byte(stickyKey(e.gw.rules.override[0], testGroup, testModel, session)))
		return hex.EncodeToString(mac.Sum(nil))
	}
	for _, session := range []string{"session-a", "session-a", "session-b"} {
		r := e.messages(withSession(body(testModel, false), session))
		require.Equal(t, 200, r.status, string(r.body))
		e.record()
		hook := h.calls[len(h.calls)-1].GetMeta()
		e.plat.mu.Lock()
		build := e.plat.builds[len(e.plat.builds)-1].GetMeta()
		e.plat.mu.Unlock()
		for _, m := range []*pluginv1.RequestMeta{hook, build} {
			assert.Equal(t, "/v1/messages", m.GetEndpoint())
			assert.Equal(t, fingerprint(session), m.GetSessionFingerprint())
		}
	}
	// No session value, no fingerprint.
	r := e.messages(body(testModel, false))
	require.Equal(t, 200, r.status, string(r.body))
	e.record()
	assert.Empty(t, h.calls[len(h.calls)-1].GetMeta().GetSessionFingerprint())
}

// A failed rule load is held briefly instead of sending every request to a
// database that just failed; an invalidation reloads at once.
func TestRuleCacheHoldsLoadFailure(t *testing.T) {
	db := testutil.DB(t)
	ctx := context.Background()
	_, err := db.SQL.ExecContext(ctx, `INSERT INTO sticky_rules (name, source, key_sources) VALUES ('r', 'admin', '[]')`)
	require.NoError(t, err)
	c := newRuleCache(db)
	_, err = db.SQL.ExecContext(ctx, `ALTER TABLE sticky_rules RENAME TO sticky_rules_off`)
	require.NoError(t, err)
	require.Empty(t, c.get(ctx))
	_, err = db.SQL.ExecContext(ctx, `ALTER TABLE sticky_rules_off RENAME TO sticky_rules`)
	require.NoError(t, err)
	require.Empty(t, c.get(ctx), "the failure is served from the cache")
	c.invalidate()
	require.Len(t, c.get(ctx), 1)
}

func TestBuiltinOpenAIAndAnthropicStickyPriorityAndImages(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	oaiDef := builtinPlatform(t, manifest.PlatformOpenAI).StickyRules[0]
	oaiRule := activeRules([]*stickyRule{{
		ID: 1, Name: oaiDef.Name, Source: sourceBuiltin, Enabled: true, Priority: 100,
		Match: oaiDef.Match, KeySources: oaiDef.KeySources, TTLSeconds: oaiDef.TTLSeconds,
		KeyIncludes: oaiDef.KeyIncludes, OnFailure: oaiDef.OnFailure,
	}})[0]
	require.Equal(t, 14400, oaiRule.TTLSeconds)
	for _, proto := range []string{"openai.chat", "openai.responses", "openai.responses_ws", "openai.images"} {
		require.True(t, oaiRule.matches(proto, "gpt-6.3-astra", ""), "openai rule must match %s", proto)
	}
	require.False(t, oaiRule.matches("openai.embeddings", "text-embedding-3-small", ""))

	evalOpenAI := func(headers map[string]string, rawBody string) string {
		ginCtx, _ := newTestContext(headers)
		c := &call{
			g:         e.gw,
			gen:       e.gen,
			ep:        endpointOf(t, builtinPlatform(t, manifest.PlatformOpenAI), "openai.responses"),
			model:     "gpt-6.3-astra",
			principal: e.auth.keys[testKey],
			c:         ginCtx,
			body:      []byte(rawBody),
		}
		return c.stickyValue(ctx, oaiRule)
	}

	// Strict priority across the 9 session/parent-thread keySources (CONTRACTS §169):
	// parent-thread header > body client_metadata.x-codex-parent-thread-id > prompt_cache_key > hyphen/underscore headers > image turn.
	// Low-cardinality user-level fields (body:metadata.user_id, body:user) are excluded so distinct conversations never collide.
	fullHeaders := map[string]string{
		"X-Codex-Parent-Thread-Id": "019b-hdr-parent",
		"Session-Id":               "hdr-sess-hyphen",
		"Thread-Id":                "hdr-thread-hyphen",
		"Session_id":               "hdr-sess-under",
		"Conversation_id":          "hdr-conv-under",
		"X-Session-Id":             "hdr-x-sess",
		"X-Codex-Image-Turn-Id":    "hdr-img-turn",
	}
	fullBody := `{
		"model": "gpt-6.3-astra",
		"prompt_cache_key": "019b-child-pck",
		"client_metadata": {"x-codex-parent-thread-id": "019b-body-parent"},
		"metadata": {"user_id": "meta-user-1"},
		"user": "plain-user-1"
	}`
	require.Equal(t, "019b-hdr-parent", evalOpenAI(fullHeaders, fullBody))
	require.Equal(t, "019b-body-parent", evalOpenAI(map[string]string{"Session-Id": "hdr-sess-hyphen"}, fullBody))
	require.Equal(t, "019b-child-pck", evalOpenAI(fullHeadersWithout(fullHeaders, "X-Codex-Parent-Thread-Id"),
		`{"model":"gpt-6.3-astra","prompt_cache_key":"019b-child-pck","metadata":{"user_id":"meta-user-1"},"user":"plain-user-1"}`))
	require.Equal(t, "hdr-sess-hyphen", evalOpenAI(fullHeadersWithout(fullHeaders, "X-Codex-Parent-Thread-Id"),
		`{"model":"gpt-6.3-astra","metadata":{"user_id":"meta-user-1"},"user":"plain-user-1"}`))
	require.Equal(t, "hdr-thread-hyphen", evalOpenAI(fullHeadersWithout(fullHeaders, "X-Codex-Parent-Thread-Id", "Session-Id"),
		`{"model":"gpt-6.3-astra","metadata":{"user_id":"meta-user-1"}}`))
	require.Equal(t, "hdr-sess-under", evalOpenAI(fullHeadersWithout(fullHeaders, "X-Codex-Parent-Thread-Id", "Session-Id", "Thread-Id"),
		`{"model":"gpt-6.3-astra","metadata":{"user_id":"meta-user-1"}}`))
	require.Equal(t, "hdr-conv-under", evalOpenAI(fullHeadersWithout(fullHeaders, "X-Codex-Parent-Thread-Id", "Session-Id", "Thread-Id", "Session_id"),
		`{"model":"gpt-6.3-astra","metadata":{"user_id":"meta-user-1"}}`))
	require.Equal(t, "hdr-x-sess", evalOpenAI(fullHeadersWithout(fullHeaders, "X-Codex-Parent-Thread-Id", "Session-Id", "Thread-Id", "Session_id", "Conversation_id"),
		`{"model":"gpt-6.3-astra","metadata":{"user_id":"meta-user-1"}}`))
	require.Equal(t, "hdr-img-turn", evalOpenAI(map[string]string{"X-Codex-Image-Turn-Id": "hdr-img-turn"},
		`{"model":"gpt-image-2","prompt":"cat","metadata":{"user_id":"meta-user-1"},"user":"plain-user-1"}`))

	// Regression (M1 / CONTRACTS §169): openai.chat and openai.responses requests carrying only
	// user-level fields {"user":"new-api","metadata":{"user_id":"u-1"}} must extract "" for both
	// stickyValue and sessionValue on openai-prompt-cache-key.
	e.gw.rules.override = []*stickyRule{oaiRule}
	for _, proto := range []string{"openai.chat", "openai.responses"} {
		for _, userOnlyBody := range []string{
			`{"user":"new-api","metadata":{"user_id":"u-1"}}`,
			`{"model":"gpt-6.3-astra","user":"new-api","metadata":{"user_id":"u-1"}}`,
		} {
			ginCtx, _ := newTestContext(nil)
			c := &call{
				g:         e.gw,
				gen:       e.gen,
				ep:        endpointOf(t, builtinPlatform(t, manifest.PlatformOpenAI), proto),
				model:     "gpt-6.3-astra",
				principal: e.auth.keys[testKey],
				c:         ginCtx,
				body:      []byte(userOnlyBody),
				stickyCfg: StickySettings{Enabled: true, DefaultTTLSeconds: 14400},
			}
			require.Equal(t, "", c.stickyValue(ctx, oaiRule), "%s stickyValue must be empty for user-only body", proto)
			require.Equal(t, "", c.sessionValue(ctx), "%s sessionValue must be empty for user-only body", proto)
			matchedR, matchedK := c.stickyMatch(ctx)
			require.Nil(t, matchedR, "%s must not match sticky rule without a session key", proto)
			require.Equal(t, "", matchedK)
		}
	}

	// Parent and spawned child derive the exact same Redis sticky binding key even though the child carries its own prompt_cache_key.
	parentKey := stickyKey(oaiRule, testGroup, "gpt-6.3-astra", "019b-parent-thread")
	childKey := stickyKey(oaiRule, testGroup, "gpt-6-luna", evalOpenAI(
		map[string]string{"X-Codex-Parent-Thread-Id": "019b-parent-thread"},
		`{"model":"gpt-6-luna","prompt_cache_key":"019b-child-thread"}`,
	))
	require.Equal(t, parentKey, childKey)

	// Image generation endpoint matches openai.images and resolves x-codex-image-turn-id.
	imgGin, _ := newTestContext(map[string]string{"X-Codex-Image-Turn-Id": "turn-img-42"})
	e.gw.rules.override = []*stickyRule{oaiRule}
	imgCall := &call{
		g:         e.gw,
		gen:       e.gen,
		ep:        endpointOf(t, builtinPlatform(t, manifest.PlatformOpenAI), "openai.images"),
		model:     "gpt-image-2",
		principal: e.auth.keys[testKey],
		c:         imgGin,
		body:      []byte(`{"model":"gpt-image-2","prompt":"a red cube"}`),
		stickyCfg: StickySettings{Enabled: true, DefaultTTLSeconds: 3600},
	}
	matchedRule, matchedKey := imgCall.stickyMatch(ctx)
	require.NotNil(t, matchedRule)
	require.Equal(t, "openai-prompt-cache-key", matchedRule.Name)
	require.Equal(t, stickyKey(oaiRule, testGroup, "gpt-image-2", "turn-img-42"), matchedKey)

	// WebSocket response.create frame carrying body:client_metadata.x-codex-parent-thread-id routes to the parent thread's bound account.
	ws := newWSEnv(t)
	ws.gw.rules.override = []*stickyRule{oaiRule}
	ws.setSettings(noQueueSettings(), StickySettings{Enabled: true, DefaultTTLSeconds: 3600})
	wsParentBinding := stickyKey(oaiRule, testGroup, wsModel, "019b-ws-parent")
	require.NoError(t, ws.mr.Set(wsParentBinding, "12"))
	wsConn := ws.mustDial()
	wsMsg := create(wsModel, "subagent task")
	wsMsg["prompt_cache_key"] = "019b-ws-child-own-pck"
	wsMsg["client_metadata"] = map[string]any{"x-codex-parent-thread-id": "019b-ws-parent"}
	wsConn.send(wsMsg)
	for {
		ev, err := wsConn.next()
		require.NoError(t, err)
		if ev.Get("type").String() == "response.completed" {
			break
		}
	}
	_ = wsConn.conn.CloseNow()
	wsRec := ws.record()
	require.True(t, wsRec.StickyHit)
	require.Equal(t, "openai-prompt-cache-key", wsRec.StickyRule)
	require.NotNil(t, wsRec.AccountID)
	require.Equal(t, int64(12), *wsRec.AccountID)

	// Anthropic claude-code-session fallback chain.
	antDef := builtinPlatform(t, manifest.PlatformAnthropic).StickyRules[0]
	antRule := activeRules([]*stickyRule{{
		ID: 2, Name: antDef.Name, Source: sourceBuiltin, Enabled: true, Priority: 101,
		Match: antDef.Match, KeySources: antDef.KeySources, TTLSeconds: antDef.TTLSeconds,
		KeyIncludes: antDef.KeyIncludes, OnFailure: antDef.OnFailure,
	}})[0]
	require.Equal(t, 14400, antRule.TTLSeconds)
	evalAnthropic := func(headers map[string]string, rawBody string) string {
		ginCtx, _ := newTestContext(headers)
		c := &call{
			g:         e.gw,
			gen:       e.gen,
			ep:        endpointOf(t, builtinPlatform(t, manifest.PlatformAnthropic), "anthropic.messages"),
			model:     testModel,
			principal: e.auth.keys[testKey],
			c:         ginCtx,
			body:      []byte(rawBody),
		}
		return c.stickyValue(ctx, antRule)
	}
	antHeaders := map[string]string{
		"X-Claude-Code-Session-Id": "cc-sess-1",
		"X-Session-Id":             "x-sess-2",
		"Session_id":               "sess-3",
	}
	require.Equal(t, "body-meta-u1", evalAnthropic(antHeaders, `{"model":"m","metadata":{"user_id":"body-meta-u1"}}`))
	require.Equal(t, "cc-sess-1", evalAnthropic(antHeaders, `{"model":"m"}`))
	require.Equal(t, "x-sess-2", evalAnthropic(fullHeadersWithout(antHeaders, "X-Claude-Code-Session-Id"), `{"model":"m"}`))
	require.Equal(t, "sess-3", evalAnthropic(map[string]string{"Session_id": "sess-3"}, `{"model":"m"}`))
}

func fullHeadersWithout(src map[string]string, drop ...string) map[string]string {
	out := make(map[string]string, len(src))
	for k, v := range src {
		skip := false
		for _, d := range drop {
			if strings.EqualFold(k, d) {
				skip = true
				break
			}
		}
		if !skip {
			out[k] = v
		}
	}
	return out
}
