package guard

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/plugins/guard/internal/model"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
)

func sdkOpts() []pluginsdk.Option { return []pluginsdk.Option{pluginsdk.WithInfo("guard", "0.3.0")} }

func hookReq(prompt string) *pluginv1.GatewayRequestHookRequest {
	return &pluginv1.GatewayRequestHookRequest{
		Meta:   &pluginv1.RequestMeta{RequestId: "req-1", Protocol: "anthropic.messages", Model: "claude-opus-5", UserId: 3, GroupId: 9},
		Fields: map[string]string{"model": `"claude-opus-5"`, "prompt_text": prompt},
	}
}

func setRules(t *testing.T, p *Plugin, rules ...Rule) {
	t.Helper()
	rs, err := compile(rules)
	if err != nil {
		t.Fatal(err)
	}
	p.rules.Store(rs)
}

func TestHookMatching(t *testing.T) {
	p := New()
	h := pluginsdktest.Start(t, p, pluginsdktest.Options{SDK: sdkOpts()})
	if got := strings.Join(h.Info.GetCapabilities(), ","); got != "gateway.hook.v1,app.jobs.v1,app.events.v1,app.broadcast.v1,http.routes.v1" {
		t.Fatalf("capabilities = %s", got)
	}
	setRules(t, p,
		Rule{ID: 1, Name: "secret", Kind: KindKeyword, Pattern: "Top Secret", Enabled: true},
		Rule{ID: 2, Name: "card", Kind: KindRegex, Pattern: `\b\d{4}-\d{4}-\d{4}-\d{4}\b`, Enabled: true},
		Rule{ID: 3, Name: "off", Kind: KindKeyword, Pattern: "hello", Enabled: false},
	)
	ctx := context.Background()
	for _, tc := range []struct {
		prompt string
		deny   bool
		rule   string
	}{
		{"hello world", false, ""},
		{"this is TOP SECRET stuff", true, "secret"},
		{`"json encoded top secret"`, true, "secret"},
		{"pay with 1234-5678-9012-3456 please", true, "card"},
		{"", false, ""},
	} {
		r, err := h.Hook.OnGatewayRequest(ctx, hookReq(tc.prompt))
		if err != nil {
			t.Fatal(err)
		}
		denied := r.GetDecision() == pluginv1.GatewayRequestHookResponse_DECISION_DENY
		if denied != tc.deny {
			t.Fatalf("%q: decision %v", tc.prompt, r.GetDecision())
		}
		if denied && (r.GetDenyStatus() != 403 || r.GetDenyCode() != DenyCode || !strings.Contains(r.GetDenyMessage(), tc.rule)) {
			t.Fatalf("%q: deny = %v", tc.prompt, r)
		}
	}
	health, err := h.Plugin.Health(ctx, &pluginv1.HealthRequest{})
	if err != nil || health.GetMetrics()["blocked"] != 3 || health.GetMetrics()["rules"] != 2 {
		t.Fatalf("health = %v %v", health, err)
	}
}

func TestSnippetAround(t *testing.T) {
	text := strings.Repeat("a", 100) + "中文MATCH中文" + strings.Repeat("b", 100)
	off := strings.Index(text, "MATCH")
	s := snippetAround(text, off, 5)
	if !strings.Contains(s, "中文MATCH中文") || len(s) > 2*snippetRadius+5+6 {
		t.Fatalf("snippet = %q", s)
	}
	if !strings.HasPrefix(snippetAround("短", 0, 3), "短") {
		t.Fatal("short snippet")
	}
}

func TestWebhookAlert(t *testing.T) {
	var mu sync.Mutex
	var got map[string]any
	done := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		_ = json.Unmarshal(b, &got)
		mu.Unlock()
		done <- struct{}{}
	}))
	defer srv.Close()

	p := New()
	h := pluginsdktest.Start(t, p, pluginsdktest.Options{SDK: sdkOpts(), Config: Settings{WebhookURL: srv.URL, RecordSnippets: true}})
	setRules(t, p, Rule{ID: 7, Name: "bad", Kind: KindKeyword, Pattern: "forbidden", Enabled: true})
	if _, err := h.Hook.OnGatewayRequest(context.Background(), hookReq("a forbidden word")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("webhook not called")
	}
	mu.Lock()
	defer mu.Unlock()
	if got["rule_name"] != "bad" || got["request_id"] != "req-1" || got["snippet"] != "a forbidden word" || got["model"] != "claude-opus-5" {
		t.Fatalf("payload = %v", got)
	}
}

func TestConfigureValidation(t *testing.T) {
	h := pluginsdktest.Start(t, New(), pluginsdktest.Options{SDK: sdkOpts()})
	if errs := h.Configure(`{"webhook_url":"ftp://x"}`, nil); len(errs) != 1 || errs[0].GetField() != "webhook_url" {
		t.Fatalf("errs = %v", errs)
	}
	if errs := h.Configure(`{"webhook_url":"","record_snippets":true}`, nil); len(errs) != 0 {
		t.Fatalf("errs = %v", errs)
	}
}

func TestValidateRules(t *testing.T) {
	f := false
	rules, errs := validateRules([]ruleInput{
		{Type: "regex", Pattern: "a+b"},
		{Name: "  kw ", Pattern: "  word ", Enabled: &f},
	})
	if len(errs) != 0 || rules[0].Kind != KindRegex || rules[0].Name != "a+b" || !rules[0].Enabled ||
		rules[1].Kind != KindKeyword || rules[1].Pattern != "word" || rules[1].Name != "kw" || rules[1].Enabled {
		t.Fatalf("rules = %+v errs = %v", rules, errs)
	}
	_, errs = validateRules([]ruleInput{
		{Kind: "regex", Pattern: "("},
		{Kind: "glob", Pattern: "x"},
		{Kind: "keyword", Pattern: "  "},
		{ID: 5, Pattern: "x"}, {ID: 5, Pattern: "y"},
	})
	fields := []string{}
	for _, e := range errs {
		fields = append(fields, e.GetField())
	}
	if strings.Join(fields, ",") != "rules[0].pattern,rules[1].kind,rules[2].pattern,rules[4].id" {
		t.Fatalf("fields = %v", fields)
	}
}

func TestUnknownJobAndNoDB(t *testing.T) {
	h := pluginsdktest.Start(t, New(), pluginsdktest.Options{SDK: sdkOpts()})
	if _, err := h.App.RunJob(context.Background(), &pluginv1.RunJobRequest{JobId: "rollup"}); err == nil {
		t.Fatal("expected error without database")
	}
	if resp := h.Do("GET", "/stats", nil, nil); resp.GetStatus() != 503 {
		t.Fatalf("stats = %d", resp.GetStatus())
	}
}

// ---------------------------------------------------------------- database

type statsResp struct {
	Data Stats `json:"data"`
}

func startDB(t *testing.T) (*Plugin, *pluginsdktest.Harness) {
	t.Helper()
	dsn, schema := pluginsdktest.NewSchema(t, "plg_guard_t")
	pluginsdktest.ApplyMigrations(t, dsn, schema, filepath.Join("..", "..", "migrations"))
	fh := pluginsdktest.NewFakeHost()
	fh.SetDSN(dsn, schema)
	p := New()
	h := pluginsdktest.Start(t, p, pluginsdktest.Options{Host: fh, SDK: sdkOpts(), Config: Settings{RecordSnippets: true}})
	return p, h
}

func getStats(t *testing.T, h *pluginsdktest.Harness, q map[string]string) Stats {
	t.Helper()
	resp := h.Do("GET", "/stats", q, nil)
	if resp.GetStatus() != 200 {
		t.Fatalf("stats = %d %s", resp.GetStatus(), resp.GetBody())
	}
	var s statsResp
	if err := json.Unmarshal(resp.GetBody(), &s); err != nil {
		t.Fatal(err)
	}
	return s.Data
}

func TestRulesStatsEventsJobs(t *testing.T) {
	p, h := startDB(t)
	ctx := context.Background()

	// Seeded demo rule is loaded at Init.
	resp := h.Do("GET", "/rules", nil, nil)
	var list struct {
		Data []Rule `json:"data"`
	}
	_ = json.Unmarshal(resp.GetBody(), &list)
	if len(list.Data) != 1 || list.Data[0].Pattern != "GUARD_TEST_BLOCK" {
		t.Fatalf("rules = %s", resp.GetBody())
	}
	demoID := list.Data[0].ID

	// Replace: keep the demo rule (disabled), add a regex rule and a
	// disabled one (the column defaults to true).
	resp = h.Do("PUT", "/rules", nil, map[string]any{"rules": []map[string]any{
		{"id": demoID, "name": "demo", "kind": "keyword", "pattern": "GUARD_TEST_BLOCK", "enabled": false},
		{"name": "no-ssn", "kind": "regex", "pattern": `\d{3}-\d{2}-\d{4}`, "enabled": true},
		{"name": "off", "kind": "keyword", "pattern": "GUARD_OFF", "enabled": false},
	}})
	if resp.GetStatus() != 200 {
		t.Fatalf("PUT = %d %s", resp.GetStatus(), resp.GetBody())
	}
	_ = json.Unmarshal(resp.GetBody(), &list)
	if len(list.Data) != 3 || list.Data[0].ID != demoID || list.Data[0].Enabled || list.Data[1].Kind != KindRegex || list.Data[2].Enabled {
		t.Fatalf("after PUT = %s", resp.GetBody())
	}
	ssnID := list.Data[1].ID
	if bad := h.Do("PUT", "/rules", nil, `{"rules":[{"kind":"regex","pattern":"("}]}`); bad.GetStatus() != 400 {
		t.Fatalf("bad PUT = %d", bad.GetStatus())
	}

	// Hook uses the new rules immediately.
	r, _ := h.Hook.OnGatewayRequest(ctx, hookReq("GUARD_TEST_BLOCK"))
	if r.GetDecision() != pluginv1.GatewayRequestHookResponse_DECISION_ALLOW {
		t.Fatal("disabled rule must not block")
	}
	for i := 0; i < 2; i++ {
		r, _ = h.Hook.OnGatewayRequest(ctx, hookReq("my ssn is 123-45-6789"))
		if r.GetDecision() != pluginv1.GatewayRequestHookResponse_DECISION_DENY {
			t.Fatal("ssn rule must block")
		}
	}

	// usage.recorded events, with a redelivered duplicate.
	now := time.Now().UTC()
	payload := func(group int64) string {
		b, _ := json.Marshal(map[string]any{"group_id": group, "model": "claude-opus-5", "created_at": now.Format(time.RFC3339Nano)})
		return string(b)
	}
	evs := []*pluginv1.Event{
		{Id: 101, Type: "usage.recorded", PayloadJson: payload(9)},
		{Id: 102, Type: "usage.recorded", PayloadJson: payload(9)},
		{Id: 103, Type: "user.created", PayloadJson: `{}`},
		{Id: 104, Type: "usage.recorded", PayloadJson: payload(10)},
	}
	ack, err := h.App.OnEvents(ctx, &pluginv1.OnEventsRequest{Events: evs})
	if err != nil || ack.GetAckedThroughId() != 104 {
		t.Fatalf("ack = %v %v", ack, err)
	}
	ack, err = h.App.OnEvents(ctx, &pluginv1.OnEventsRequest{Events: evs[1:3]})
	if err != nil || ack.GetAckedThroughId() != 103 {
		t.Fatalf("redelivery ack = %v %v", ack, err)
	}

	// Blocks are written asynchronously (1 s batches).
	var st Stats
	deadline := time.Now().Add(10 * time.Second)
	for {
		st = getStats(t, h, map[string]string{"range": "24h"})
		if st.BlockedTotal == 2 || time.Now().After(deadline) {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if st.BlockedTotal != 2 || st.RequestsTotal != 3 || st.Bucket != "hour" || len(st.Trend) < 24 {
		t.Fatalf("stats = %+v", st)
	}
	if len(st.TopRules) != 1 || st.TopRules[0].RuleID != ssnID || st.TopRules[0].Hits != 2 || st.TopRules[0].Name != "no-ssn" {
		t.Fatalf("top rules = %+v", st.TopRules)
	}
	if len(st.Recent) != 2 || st.Recent[0].Snippet == "" || st.Recent[0].GroupID != 9 {
		t.Fatalf("recent = %+v", st.Recent)
	}
	today := getStats(t, h, map[string]string{"range": "today", "tz": "Asia/Shanghai"})
	if today.BlockedTotal != 2 {
		t.Fatalf("today = %+v", today)
	}

	// Rollup feeds the 30-day (hourly, daily buckets) view.
	job, err := h.App.RunJob(ctx, &pluginv1.RunJobRequest{JobId: JobRollup})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.App.RunJob(ctx, &pluginv1.RunJobRequest{JobId: JobRollup}); err != nil {
		t.Fatal(err)
	}
	month := getStats(t, h, map[string]string{"range": "30d"})
	if month.Bucket != "day" || month.BlockedTotal != 2 || month.RequestsTotal != 3 || len(month.Trend) < 30 {
		t.Fatalf("30d = %+v (job: %s)", month, job.GetMessage())
	}
	if _, err := h.App.RunJob(ctx, &pluginv1.RunJobRequest{JobId: JobCleanup}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.App.RunJob(ctx, &pluginv1.RunJobRequest{JobId: "nope"}); err == nil {
		t.Fatal("unknown job must fail")
	}
	if bad := h.Do("GET", "/stats", map[string]string{"range": "1y"}, nil); bad.GetStatus() != 400 {
		t.Fatalf("bad range = %d", bad.GetStatus())
	}

	// Rule changes made on another node are picked up on reload.
	db, _ := p.db(ctx)
	if err := db.Exec(`UPDATE plg_guard__rules SET enabled = true WHERE id = ?`, demoID).Error; err != nil {
		t.Fatal(err)
	}
	if err := p.reloadRules(ctx); err != nil {
		t.Fatal(err)
	}
	r, _ = h.Hook.OnGatewayRequest(ctx, hookReq("GUARD_TEST_BLOCK"))
	if r.GetDecision() != pluginv1.GatewayRequestHookResponse_DECISION_DENY {
		t.Fatal("re-enabled rule must block")
	}
}

func TestEmptyRulesetHook(t *testing.T) {
	p := New()
	h := pluginsdktest.Start(t, p, pluginsdktest.Options{SDK: sdkOpts()})
	setRules(t, p, Rule{ID: 1, Name: "off", Kind: KindRegex, Pattern: "(?i)secret", Enabled: false})
	r, err := h.Hook.OnGatewayRequest(context.Background(), hookReq(strings.Repeat("SECRET ", 1024)))
	if err != nil || r.GetDecision() != pluginv1.GatewayRequestHookResponse_DECISION_ALLOW {
		t.Fatalf("empty ruleset = %v %v", r, err)
	}
	if got := p.stats.checked.Load(); got != 1 {
		t.Fatalf("checked = %d, want 1", got)
	}
}

func TestOnEventsBatchAndPartialRedelivery(t *testing.T) {
	p, h := startDB(t)
	ctx := context.Background()

	t0 := time.Date(2026, 5, 10, 12, 34, 15, 0, time.UTC)
	t1 := t0.Add(20 * time.Second) // same minute as t0
	t2 := t0.Add(time.Minute)      // next minute

	mkPayload := func(group int64, modelName string, at time.Time) string {
		m := map[string]any{"group_id": group, "model": modelName}
		if !at.IsZero() {
			m["created_at"] = at.Format(time.RFC3339Nano)
		}
		b, _ := json.Marshal(m)
		return string(b)
	}

	// Initial batch:
	// - multiple events in same & different (minute, group_id, model) buckets
	// - zero CreatedAt falling back to OccurredAtUnixMs
	// - non-usage.recorded event
	// - malformed JSON usage.recorded event
	// - duplicate event_id (205) repeated twice within the SAME OnEvents call
	batch1 := []*pluginv1.Event{
		{Id: 201, Type: "usage.recorded", PayloadJson: mkPayload(1, "claude-opus-5", t0)},
		{Id: 202, Type: "usage.recorded", PayloadJson: mkPayload(1, "claude-opus-5", t1)},
		{Id: 203, Type: "usage.recorded", PayloadJson: mkPayload(2, "gpt-5", t0)},
		{Id: 204, Type: "user.created", PayloadJson: `{"id":9}`},
		{Id: 205, Type: "usage.recorded", PayloadJson: mkPayload(1, "claude-opus-5", time.Time{}), OccurredAtUnixMs: t2.UnixMilli()},
		{Id: 205, Type: "usage.recorded", PayloadJson: mkPayload(1, "claude-opus-5", time.Time{}), OccurredAtUnixMs: t2.UnixMilli()},
		{Id: 206, Type: "usage.recorded", PayloadJson: `{bad-json`},
	}
	ack, err := h.App.OnEvents(ctx, &pluginv1.OnEventsRequest{Events: batch1})
	if err != nil || ack.GetAckedThroughId() != 206 {
		t.Fatalf("batch1 ack = %v %v", ack, err)
	}

	// Partial redelivery: already-processed event IDs appear at the beginning
	// (201), middle (203), AND end (205, 206) of the batch, specifically
	// guarding against GORM Returning slice-tail retention.
	batch2 := []*pluginv1.Event{
		{Id: 201, Type: "usage.recorded", PayloadJson: mkPayload(1, "claude-opus-5", t0)},
		{Id: 207, Type: "usage.recorded", PayloadJson: mkPayload(1, "claude-opus-5", t0)},
		{Id: 203, Type: "usage.recorded", PayloadJson: mkPayload(2, "gpt-5", t0)},
		{Id: 208, Type: "usage.recorded", PayloadJson: mkPayload(2, "gpt-5", t2)},
		{Id: 205, Type: "usage.recorded", PayloadJson: mkPayload(1, "claude-opus-5", t2)},
		{Id: 206, Type: "usage.recorded", PayloadJson: `{bad-json`},
	}
	ack, err = h.App.OnEvents(ctx, &pluginv1.OnEventsRequest{Events: batch2})
	if err != nil || ack.GetAckedThroughId() != 208 {
		t.Fatalf("batch2 ack = %v %v", ack, err)
	}

	// Full redelivery: 0 newly inserted rows, highest id still acknowledged.
	ack, err = h.App.OnEvents(ctx, &pluginv1.OnEventsRequest{Events: []*pluginv1.Event{
		{Id: 208, Type: "usage.recorded", PayloadJson: mkPayload(2, "gpt-5", t2)},
		{Id: 201, Type: "usage.recorded", PayloadJson: mkPayload(1, "claude-opus-5", t0)},
	}})
	if err != nil || ack.GetAckedThroughId() != 208 {
		t.Fatalf("batch3 ack = %v %v", ack, err)
	}

	db, err := p.db(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var rows []model.StatsMinutely
	if err := db.Order("minute, group_id, model").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	type bucket struct {
		min      int64
		group    int64
		model    string
		requests int64
	}
	got := make([]bucket, len(rows))
	for i, r := range rows {
		got[i] = bucket{r.Minute.UTC().Unix(), r.GroupID, r.Model, r.Requests}
	}
	want := []bucket{
		{minuteOf(t0).Unix(), 1, "claude-opus-5", 3}, // 201, 202, 207
		{minuteOf(t0).Unix(), 2, "gpt-5", 1},         // 203
		{minuteOf(t2).Unix(), 1, "claude-opus-5", 1}, // 205 (once)
		{minuteOf(t2).Unix(), 2, "gpt-5", 1},         // 208
	}
	if !slices.Equal(got, want) {
		t.Fatalf("stats_minutely = %+v, want %+v", got, want)
	}

	var processedCount int64
	if err := db.Model(&model.ProcessedEvent{}).Count(&processedCount).Error; err != nil {
		t.Fatal(err)
	}
	if processedCount != 8 { // 201..208
		t.Fatalf("processed_events count = %d, want 8", processedCount)
	}

	// Verify statement batching: a 50-event batch executes 2 INSERTs, not 100.
	var creates atomic.Int64
	if err := db.Callback().Create().After("gorm:create").Register("test:count_creates", func(*gorm.DB) {
		creates.Add(1)
	}); err != nil {
		t.Fatal(err)
	}
	batch50 := make([]*pluginv1.Event, 50)
	for i := range batch50 {
		batch50[i] = &pluginv1.Event{
			Id:          int64(300 + i),
			Type:        "usage.recorded",
			PayloadJson: mkPayload(int64(1+i%3), "claude-opus-5", t0.Add(time.Duration(i%2)*time.Minute)),
		}
	}
	creates.Store(0)
	if ack, err := h.App.OnEvents(ctx, &pluginv1.OnEventsRequest{Events: batch50}); err != nil || ack.GetAckedThroughId() != 349 {
		t.Fatalf("batch50 = %v %v", ack, err)
	}
	if n := creates.Load(); n != 2 {
		t.Fatalf("50-event batch executed %d GORM creates, want 2", n)
	}
	creates.Store(0)
	if _, err := h.App.OnEvents(ctx, &pluginv1.OnEventsRequest{Events: batch50}); err != nil {
		t.Fatal(err)
	}
	if n := creates.Load(); n != 1 {
		t.Fatalf("50-event redelivery executed %d GORM creates, want 1", n)
	}
}

func TestRegexOptimizationEquivalence(t *testing.T) {
	patterns := []struct {
		pattern     string
		wantLits    []string
		wantLowerRe bool
	}{
		{`(?i)secret_token`, []string{"secret_token"}, false},
		{`(?i)(alpha|beta|gamma)`, []string{"alpha", "beta", "gamma"}, false},
		{`(?i)(secret_alpha|secret_beta|secret_1|secret_2)`, []string{"secret_alpha", "secret_beta", "secret_1", "secret_2"}, false},
		{`(?i)key_[a-z0-9]+\b`, nil, true},
		{`(?i)foo\S+bar`, nil, true},
		{`(?i)[^a-z]+token`, nil, true},
		{`(?im)^secret_line$`, nil, true},
		{`(?is)begin.*finish`, nil, true},
		{`SecretToken`, nil, false},
		{`secret_[a-z0-9]+`, nil, false},
		{`(?i)foo(?-i:Bar)`, nil, false},
		{`\b\d{4}-\d{4}\b`, nil, false},
		{`(?i)a\x{D800}`, nil, true},
		{`(?i)[\x{D800}a]b`, nil, true},
	}

	inputs := []string{
		"",
		"plain ascii nothing matching here",
		"here is SECRET_TOKEN in uppercase",
		"zzz GAMMA first and ALPHA second",
		"check Secret_Beta and secret_2",
		"prefix KEY_AbC123 word boundary vs KEY_AbC123_not_boundary!",
		"fooABCbar matches uppercase A via \\S",
		"xx FOO___BAR yy",
		"foo   bar whitespace does not match \\S",
		"12345TOKEN matches negated [a-z]",
		"onlylettersTOKEN",
		"line1\nSECRET_LINE\nline3",
		"BEGIN\nmultiline\nFINISH",
		"SecretToken exact case vs secrettoken wrong case",
		"secret_abc123 vs SECRET_ABC123",
		"FOOBar vs FOOBAR for partial case-insensitivity",
		"call 1234-5678 today",
		// CJK & emoji (asciiFoldSafe == true)
		"你好世界！请帮我检查 SECRET_TOKEN 是否泄露 🚀",
		"中文前缀 key_Xz99 后面紧跟中文",
		"测试：FOO_ABC_BAR 在中文句子中间",
		// Unicode special case-folding runes (asciiFoldSafe == false -> exact RE2 fallback)
		"ſecret_token with U+017F Latin Small Letter Long S",
		"prefix ſECRET_ALPHA and fooſbar",
		"İ_secret_token with U+0130 Turkish dotted I changing UTF-8 byte length",
		"İİİ fooABCbar after 3 dotted Is",
		"Key_abc123 with U+212A Kelvin sign folding to K/k",
		"K_SECRET_TOKEN and Key_99",
		"É_secret_token accented Latin and Σ_fooABCbar Greek",
		"ı_secret_token dotless i and ß_gamma sharp s",
		// Invalid UTF-8 bytes (asciiFoldSafe == false)
		"\xffSECRET_TOKEN after invalid UTF-8 byte",
		"prefix\x80_KEY_AbC123 end",
		// Valid U+FFFD replacement characters (must NOT match surrogate escapes \x{D800})
		"a\uFFFD",
		"\uFFFDb",
		"Ab and a\uFFFD",
	}

	rules := make([]Rule, len(patterns))
	for i, tc := range patterns {
		rules[i] = Rule{ID: int64(i + 1), Name: tc.pattern, Kind: KindRegex, Pattern: tc.pattern, Enabled: true}
	}
	rs, err := compile(rules)
	if err != nil {
		t.Fatal(err)
	}
	if !rs.hasFastRegex {
		t.Fatal("expected hasFastRegex = true")
	}

	for i, tc := range patterns {
		cr := rs.rules[i]
		if !slices.Equal(cr.lowerLiterals, tc.wantLits) {
			t.Fatalf("%s: lowerLiterals = %q, want %q", tc.pattern, cr.lowerLiterals, tc.wantLits)
		}
		if (cr.lowerRe != nil) != tc.wantLowerRe {
			t.Fatalf("%s: lowerRe != nil is %v, want %v", tc.pattern, cr.lowerRe != nil, tc.wantLowerRe)
		}
		stdRe := regexp.MustCompile(tc.pattern)
		for _, text := range inputs {
			lower := strings.ToLower(text)
			foldSafe := asciiFoldSafe(text)
			got := cr.match(text, lower, foldSafe)
			want := -1
			if loc := stdRe.FindStringIndex(text); loc != nil {
				want = loc[0]
			}
			if got != want {
				t.Fatalf("pattern %q on %q (foldSafe=%v): got offset %d, want %d", tc.pattern, text, foldSafe, got, want)
			}
		}
	}

	if !asciiFoldSafe("中文测试 ASCII 123 🚀") {
		t.Fatal("CJK + ASCII + emoji must be asciiFoldSafe")
	}
	for _, unsafe := range []string{"ſ", "İ", "K", "\xff"} {
		if asciiFoldSafe("prefix_" + unsafe + "_suffix") {
			t.Fatalf("%q must not be asciiFoldSafe", unsafe)
		}
	}

	// End-to-end CJK hook snippet verification.
	p := New()
	var gotAlert map[string]any
	done := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &gotAlert)
		done <- struct{}{}
	}))
	defer srv.Close()
	h := pluginsdktest.Start(t, p, pluginsdktest.Options{
		SDK:    sdkOpts(),
		Config: Settings{WebhookURL: srv.URL, RecordSnippets: true, AlertCooldownSec: 0},
	})
	setRules(t, p, Rule{ID: 1, Name: "cjk-re", Kind: KindRegex, Pattern: `(?i)secret_token`, Enabled: true})
	cjkPrompt := strings.Repeat("前", 40) + "【敏感词：SeCrEt_ToKeN】" + strings.Repeat("后", 40)
	resp, err := h.Hook.OnGatewayRequest(context.Background(), hookReq(cjkPrompt))
	if err != nil || resp.GetDecision() != pluginv1.GatewayRequestHookResponse_DECISION_DENY {
		t.Fatalf("cjk hook = %v %v", resp, err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("webhook not called")
	}
	off := strings.Index(cjkPrompt, "SeCrEt_ToKeN")
	wantSnippet := snippetAround(cjkPrompt, off, len(`(?i)secret_token`))
	if gotAlert["snippet"] != wantSnippet {
		t.Fatalf("cjk snippet = %q, want %q", gotAlert["snippet"], wantSnippet)
	}
}

func BenchmarkOnGatewayRequestRegex(b *testing.B) {
	p := New()
	rules := []Rule{
		{ID: 1, Name: "r1", Kind: KindRegex, Pattern: `(?i)secret_alpha_token`, Enabled: true},
		{ID: 2, Name: "r2", Kind: KindRegex, Pattern: `(?i)(forbidden_one|forbidden_two|forbidden_three)`, Enabled: true},
		{ID: 3, Name: "r3", Kind: KindRegex, Pattern: `(?i)api_key_[a-z0-9]{16,}`, Enabled: true},
		{ID: 4, Name: "r4", Kind: KindRegex, Pattern: `(?i)foo\S+bar_never_hit`, Enabled: true},
	}
	rs, err := compile(rules)
	if err != nil {
		b.Fatal(err)
	}
	p.rules.Store(rs)
	req := hookReq(strings.Repeat("The quick brown fox jumps over the lazy dog. 中文测试正常请求内容。\n", 500))
	ctx := context.Background()
	b.ResetTimer()
	for b.Loop() {
		if _, err := p.OnGatewayRequest(ctx, req); err != nil {
			b.Fatal(err)
		}
	}
}
