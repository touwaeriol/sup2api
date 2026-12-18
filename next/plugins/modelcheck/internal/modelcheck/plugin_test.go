package modelcheck

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	grpcStatus "google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"

	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/model"
	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/rules"
	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/verifier"
)

// fakeTasks records the runtime task calls (the fake host has none).
type fakeTasks struct {
	mu       sync.Mutex
	tasks    map[string]pluginsdk.Task
	deleted  []string
	enqueued []enqueued
}

type enqueued struct {
	id  string
	key string
}

func (f *fakeTasks) Sync(context.Context, []pluginsdk.Task) error { panic("Sync is not used") }

func (f *fakeTasks) Upsert(_ context.Context, t pluginsdk.Task) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tasks[t.ID] = t
	return nil
}

func (f *fakeTasks) Delete(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, id)
	delete(f.tasks, id)
	return nil
}

func (f *fakeTasks) List(context.Context) ([]pluginsdk.Task, error) { return nil, nil }

func (f *fakeTasks) Enqueue(_ context.Context, id string, args any, opts ...pluginsdk.EnqueueOption) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.tasks[id]; !ok {
		return status404(id)
	}
	req := &pluginv1.EnqueueTaskRequest{}
	for _, o := range opts {
		o(req)
	}
	f.enqueued = append(f.enqueued, enqueued{id: id, key: req.GetUniqueKey()})
	return nil
}

// take returns and forgets the enqueued runs.
func (f *fakeTasks) take() []enqueued {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.enqueued
	f.enqueued = nil
	return out
}

func (f *fakeTasks) task(id string) (pluginsdk.Task, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.tasks[id]
	return t, ok
}

// stubVerifier answers the top model set for a claimed model, after one
// probe; for a claim set insufficient its ranking has 2 valid answers and
// no probability, for one set low its top candidate has 60%.
type stubVerifier struct {
	mu           sync.Mutex
	top          map[string]string
	insufficient map[string]bool
	low          map[string]bool
	// cut ends a verification with the run's context error after its
	// probe, as a run's context ending does.
	cut bool
}

func (s *stubVerifier) ID() string                   { return "ikale" }
func (s *stubVerifier) Name() manifest.LocalizedText { return manifest.LocalizedText{"en": "Stub"} }
func (s *stubVerifier) Models() []string             { return []string{"gpt-5", "gpt-6-astra"} }

func (s *stubVerifier) set(claimed, top string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.top[claimed] = top
}

func (s *stubVerifier) Verify(ctx context.Context, claimed string, probe verifier.ProbeFunc) (verifier.Verdict, error) {
	start := time.Now()
	ans, err := probe(ctx, "list numbers")
	trace := verifier.Trace{Samples: []verifier.Sample{{ExpectedCount: 300, Attempts: []verifier.Attempt{verifier.NewAttempt(ans, err, time.Since(start))}}}}
	if err != nil {
		return verifier.Verdict{Trace: trace, Message: err.Error()}, err
	}
	s.mu.Lock()
	top, insufficient, low, cut := s.top[claimed], s.insufficient[claimed], s.low[claimed], s.cut
	s.mu.Unlock()
	if top == "" {
		top = claimed
	}
	p := 0.92
	if low {
		p = 0.6
	}
	v := verifier.Judge(claimed, []verifier.Ranked{{Model: top, Score: 2, Probability: ptr(p)}, {Model: "other", Score: 1, Probability: ptr(1 - p)}}, 3)
	if insufficient {
		v = verifier.Judge(claimed, []verifier.Ranked{{Model: top, Score: 2}, {Model: "other", Score: 1}}, 2)
	}
	v.ReferenceVersion, v.Trace = "2026-12-14T11:57:33.071Z", trace
	if cut {
		return v, context.DeadlineExceeded
	}
	return v, nil
}

func ptr(v float64) *float64 { return &v }

type env struct {
	t     *testing.T
	h     *pluginsdktest.Harness
	fh    *pluginsdktest.FakeHost
	p     *Plugin
	tasks *fakeTasks
	ver   *stubVerifier

	mu     sync.Mutex
	probes []*pluginv1.ProbeAccountModelRequest
	states []*pluginv1.SetInspectedAccountAutoStateRequest
}

var native = []string{"openai.responses"}

// accounts: 10 and 20 in group 1, 30 in group 2 (gemini), 40 with no
// native protocol, 50 in group 1 with an image model no native protocol
// serves.
func catalogFixture() *pluginv1.ListInspectableAccountsResponse {
	return &pluginv1.ListInspectableAccountsResponse{
		Groups: []*pluginv1.InspectableGroup{{Id: 1, Name: "codex"}, {Id: 2, Name: "gemini"}},
		Accounts: []*pluginv1.InspectableAccount{
			{Id: 10, Name: "alpha", PluginKey: "codex", Type: "codex_oauth", Status: "active", GroupIds: []int64{1}, Models: []string{"gpt-5", "gpt-6.1-sol"}, NativeProtocols: native},
			{Id: 20, Name: "beta", PluginKey: "openai", Type: "openai_apikey", Status: "active", GroupIds: []int64{1}, DefaultModels: []string{"gpt-5", "o3", "gpt-image-2"}, NativeProtocols: native, NonInspectableModels: []string{"gpt-image-2"}},
			{Id: 30, Name: "gamma", PluginKey: "gemini", Type: "gemini_apikey", Status: "active", GroupIds: []int64{2}, Models: []string{"gemini-3-pro"}, NativeProtocols: []string{"gemini.generate"}},
			{Id: 40, Name: "delta", PluginKey: "typesafe", Type: "systemone", Status: "active", GroupIds: []int64{1}, Models: []string{"gpt-5"}},
			{Id: 50, Name: "eps", PluginKey: "openai", Type: "openai_apikey", Status: "active", GroupIds: []int64{1}, Models: []string{"gpt-image-2"}, NativeProtocols: native, NonInspectableModels: []string{"gpt-image-2"}},
		},
	}
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dsn, schema := pluginsdktest.NewSchema(t, "plg_modelcheck_t")
	pluginsdktest.ApplyMigrations(t, dsn, schema, filepath.Join("..", "..", "migrations"))
	e := &env{t: t, tasks: &fakeTasks{tasks: map[string]pluginsdk.Task{}}, ver: &stubVerifier{top: map[string]string{}, insufficient: map[string]bool{}, low: map[string]bool{}}}
	fh := pluginsdktest.NewFakeHost()
	fh.SetDSN(dsn, schema)
	fh.ListInspectableAccountsFunc = func(context.Context, *pluginv1.ListInspectableAccountsRequest) (*pluginv1.ListInspectableAccountsResponse, error) {
		return catalogFixture(), nil
	}
	fh.ProbeAccountModelFunc = func(_ context.Context, in *pluginv1.ProbeAccountModelRequest) (*pluginv1.ProbeAccountModelResponse, error) {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.probes = append(e.probes, in)
		proto := "openai.responses"
		if in.GetAccountId() == 30 {
			proto = "gemini.generate"
		}
		return &pluginv1.ProbeAccountModelResponse{Ok: in.GetAccountId() != 20 || in.GetModel() != "o3", Protocol: proto, StatusCode: 200, Text: "1 2 3",
			ErrorCode: "upstream_error", ErrorMessage: "boom"}, nil
	}
	fh.SetInspectedAccountAutoStateFunc = func(_ context.Context, in *pluginv1.SetInspectedAccountAutoStateRequest) (*pluginv1.SetAccountAutomaticStateResponse, error) {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.states = append(e.states, in)
		return &pluginv1.SetAccountAutomaticStateResponse{}, nil
	}
	p := New(WithVerifiers(e.ver), WithTasks(func(pluginsdk.Host) pluginsdk.Tasks { return e.tasks }),
		WithClock(func() time.Time { return time.Unix(1_800_000_000, 0) }))
	e.p, e.fh = p, fh
	e.h = pluginsdktest.Start(t, p, pluginsdktest.Options{Host: fh, SDK: []pluginsdk.Option{pluginsdk.WithInfo("modelcheck", "0.1.0")}})
	return e
}

func (e *env) do(method, path string, query map[string]string, body any, want int, out any) {
	e.t.Helper()
	resp := e.h.Do(method, path, query, body)
	if int(resp.GetStatus()) != want {
		e.t.Fatalf("%s %s: status %d, want %d: %s", method, path, resp.GetStatus(), want, resp.GetBody())
	}
	if out != nil {
		var env struct {
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(resp.GetBody(), &env); err != nil {
			e.t.Fatal(err)
		}
		if err := json.Unmarshal(env.Data, out); err != nil {
			e.t.Fatalf("%s %s: %v: %s", method, path, err, env.Data)
		}
	}
}

func (e *env) config() storedConfig {
	var c storedConfig
	e.do("GET", "/config", nil, nil, http.StatusOK, &c)
	return c
}

func (e *env) putConfig(mutate func(*rules.Config)) storedConfig {
	e.t.Helper()
	c := e.config()
	mutate(&c.Config)
	var out storedConfig
	e.do("PUT", "/config", nil, putConfigBody{Version: c.Version, Config: c.Config}, http.StatusOK, &out)
	return out
}

// runQueued runs the enqueued batch through RunJob, as the host does, and
// returns how many verifications it ran.
func (e *env) runQueued() int {
	e.t.Helper()
	runs := e.tasks.take()
	if len(runs) == 0 {
		return 0
	}
	for _, r := range runs {
		if r.id != JobManual || r.key != batchKey {
			e.t.Fatalf("enqueued %+v", r)
		}
	}
	resp, err := e.h.App.RunJob(context.Background(), &pluginv1.RunJobRequest{JobId: JobManual, Args: []byte("{}"), Scope: "cluster", Attempt: 1})
	if err != nil || resp.GetContinueAfterMs() != 0 {
		e.t.Fatalf("RunJob: %+v %v", resp, err)
	}
	return int(resp.GetCount())
}

// running lists the pairs in the running state ("account:model").
func (e *env) running() string {
	e.t.Helper()
	s, err := e.p.store(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	keys, err := s.running(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = fmt.Sprintf("%d:%s", k.AccountID, k.Model)
	}
	return strings.Join(out, " ")
}

func (e *env) takeStates() []*pluginv1.SetInspectedAccountAutoStateRequest {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := e.states
	e.states = nil
	return out
}

type resultsPage struct {
	Stats counts       `json:"stats"`
	Items []resultItem `json:"items"`
	Page  pluginsdk.Page
}

func (e *env) results(query map[string]string) resultsPage {
	e.t.Helper()
	var out resultsPage
	e.do("GET", "/results", query, nil, http.StatusOK, &out)
	return out
}

func TestConfigDefaultsAndTasks(t *testing.T) {
	e := newEnv(t)
	c := e.config()
	if c.Version != 0 || c.UpdatedAt != nil || !c.Config.Enabled || c.Config.Verifier != "ikale" ||
		c.Config.ScheduleMode != "off" || c.Config.Every != "24h" || c.Config.Groups == nil || c.Config.Accounts == nil {
		t.Fatalf("default = %+v", c)
	}
	// Init registered the manual task; the periodic one is off.
	if task, ok := e.tasks.task(JobManual); !ok || task.Every != 0 || task.Cron != "" || task.Timeout != taskTimeout {
		t.Fatalf("manual task = %+v %v", task, ok)
	}

	saved := e.putConfig(func(c *rules.Config) { c.ScheduleMode, c.Every = rules.ScheduleEvery, "24h" })
	if saved.Version != 1 || saved.UpdatedAt == nil {
		t.Fatalf("saved = %+v", saved)
	}
	if task, ok := e.tasks.task(JobPeriodic); !ok || task.Every != 24*time.Hour || task.Cron != "" || task.Timeout != taskTimeout {
		t.Fatalf("periodic = %+v %v", task, ok)
	}
	e.putConfig(func(c *rules.Config) { c.ScheduleMode, c.Cron = rules.ScheduleCron, "0 3 * * *" })
	if task, _ := e.tasks.task(JobPeriodic); task.Cron != "0 3 * * *" || task.Every != 0 {
		t.Fatalf("periodic = %+v", task)
	}
	e.putConfig(func(c *rules.Config) { c.ScheduleMode = rules.ScheduleOff })
	if _, ok := e.tasks.task(JobPeriodic); ok || !slices.Contains(e.tasks.deleted, JobPeriodic) {
		t.Fatalf("periodic not deleted: %v", e.tasks.deleted)
	}
	e.putConfig(func(c *rules.Config) { c.ScheduleMode, c.Every = rules.ScheduleEvery, "12h" })
	e.putConfig(func(c *rules.Config) { c.Enabled = false })
	if _, ok := e.tasks.task(JobPeriodic); ok {
		t.Fatal("periodic kept while disabled")
	}
	if _, ok := e.tasks.task(JobManual); !ok {
		t.Fatal("manual task dropped")
	}

	// A stale version is a conflict, an invalid configuration a 400.
	stale := e.config()
	e.do("PUT", "/config", nil, putConfigBody{Version: stale.Version - 1, Config: stale.Config}, http.StatusConflict, nil)
	bad := stale.Config
	bad.ScheduleMode, bad.Every = rules.ScheduleEvery, "1m"
	e.do("PUT", "/config", nil, putConfigBody{Version: stale.Version, Config: bad}, http.StatusBadRequest, nil)
	bad = stale.Config
	bad.Verifier = "nope"
	e.do("PUT", "/config", nil, putConfigBody{Version: stale.Version, Config: bad}, http.StatusBadRequest, nil)
}

func TestVerifiersAndCatalog(t *testing.T) {
	e := newEnv(t)
	var vs struct {
		Items []verifierItem `json:"items"`
	}
	e.do("GET", "/verifiers", nil, nil, http.StatusOK, &vs)
	if len(vs.Items) != 1 || vs.Items[0].ID != "ikale" || len(vs.Items[0].Models) != 2 {
		t.Fatalf("verifiers = %+v", vs)
	}
	var cat struct {
		Groups   []catalogGroup   `json:"groups"`
		Accounts []catalogAccount `json:"accounts"`
	}
	e.do("GET", "/catalog", nil, nil, http.StatusOK, &cat)
	if len(cat.Groups) != 2 || len(cat.Accounts) != 5 {
		t.Fatalf("catalog = %+v", cat)
	}
	byID := map[int64]catalogAccount{}
	for _, a := range cat.Accounts {
		byID[a.ID] = a
	}
	if !slices.Equal(byID[20].InspectableModels, []string{"gpt-5", "o3"}) || len(byID[40].InspectableModels) != 0 ||
		len(byID[50].InspectableModels) != 0 || byID[30].NativeProtocols[0] != "gemini.generate" || byID[10].PluginKey != "codex" {
		t.Fatalf("accounts = %+v", byID)
	}
}

// TestRunVerifyAutoDisable is the whole chain: rules, POST /run, the
// queued runs, the verdicts, the automatic disable and its clearing, and
// the reading routes.
func TestRunVerifyAutoDisable(t *testing.T) {
	e := newEnv(t)
	e.putConfig(func(c *rules.Config) {
		c.AutoDisableOnMismatch = true
		c.Groups = []rules.GroupRule{
			{GroupID: 1, Scope: rules.ScopeAll, Models: []string{"gpt-5", "gpt-image-2"}},
			{GroupID: 1, Scope: rules.ScopeAccounts, AccountIDs: []int64{10}, Models: []string{"gpt-6.1-sol"}},
			{GroupID: 2, Scope: rules.ScopeAll, Models: []string{"gemini-3-pro"}},
		}
	})
	// Targets: 10 gpt-5 + gpt-6.1-sol, 20 gpt-5, 30 gemini-3-pro; 40 (no
	// native protocol) and 50 (image model only) have none.
	r := e.results(nil)
	if r.Stats != (counts{Total: 4, Pending: 4}) || len(r.Items) != 4 {
		t.Fatalf("results = %+v", r)
	}

	e.ver.set("gpt-6.1-sol", "gpt-5.6-luna")
	var run struct {
		Queued int `json:"queued"`
	}
	e.do("POST", "/run", nil, map[string]any{"account_ids": []int64{10, 20, 40}}, http.StatusOK, &run)
	if run.Queued != 3 {
		t.Fatalf("queued = %d", run.Queued)
	}
	if r := e.results(map[string]string{"state": "running"}); r.Stats.Running != 3 || len(r.Items) != 3 {
		t.Fatalf("running = %+v", r.Stats)
	}
	if n := e.runQueued(); n != 3 {
		t.Fatalf("ran %d", n)
	}
	r = e.results(map[string]string{"account_id": "10"})
	if r.Stats != (counts{Total: 2, Matched: 1, Mismatched: 1}) {
		t.Fatalf("account 10 = %+v", r.Stats)
	}
	sol := r.Items[slices.IndexFunc(r.Items, func(it resultItem) bool { return it.Model == "gpt-6.1-sol" })]
	if sol.State != model.StateMismatched || sol.TopModel != "gpt-5.6-luna" || sol.ValidSamples != 3 || sol.TopProbability != 0.92 || sol.ProbabilityStatus != verifier.ProbabilityCalibrated ||
		sol.RoundsCompleted != 1 || len(sol.TopCandidates) != 2 || sol.CheckedAt == nil || sol.NativeProtocol != "openai.responses" ||
		sol.Source != rules.SourceGroup || !slices.Equal(sol.SourceGroupIDs, []int64{1}) || sol.AccountName != "alpha" || sol.Verifier != "ikale" {
		t.Fatalf("gpt-6.1-sol = %+v", sol)
	}
	// 10's two models run at once: whichever ends second sees the mismatch
	// (the first may too, which disables 10 once more).
	states := e.takeStates()
	if len(states) < 2 || len(states) > 3 {
		t.Fatalf("states = %v", states)
	}
	var disabled, cleared []int64
	for _, s := range states {
		switch s.GetAction() {
		case pluginv1.AccountAutomaticState_ACTION_DISABLE:
			disabled = append(disabled, s.GetAccountId())
			if s.GetReason() != "fingerprint mismatch on gpt-6.1-sol (detected as gpt-5.6-luna, 92.0%)" {
				t.Errorf("reason = %q", s.GetReason())
			}
		case pluginv1.AccountAutomaticState_ACTION_CLEAR:
			cleared = append(cleared, s.GetAccountId())
		}
	}
	// 10 is disabled on its mismatch, 20 matches all.
	if disabled = slices.Compact(disabled); !slices.Equal(disabled, []int64{10}) || !slices.Equal(cleared, []int64{20}) {
		t.Fatalf("disabled %v cleared %v", disabled, cleared)
	}

	var mism struct {
		Count      int     `json:"count"`
		AccountIDs []int64 `json:"account_ids"`
	}
	e.do("GET", "/mismatched", nil, nil, http.StatusOK, &mism)
	if mism.Count != 1 || !slices.Equal(mism.AccountIDs, []int64{10}) {
		t.Fatalf("mismatched = %+v", mism)
	}
	var sum struct {
		Accounts map[string]accountSummary `json:"accounts"`
	}
	e.do("GET", "/summary", map[string]string{"account_ids": "10,20,30,40,999"}, nil, http.StatusOK, &sum)
	if len(sum.Accounts) != 3 || sum.Accounts["10"].Mismatched != 1 || sum.Accounts["10"].Total != 2 || sum.Accounts["20"].Matched != 1 ||
		sum.Accounts["30"].Pending != 1 || sum.Accounts["10"].CheckedAt == nil || len(sum.Accounts["10"].Models) != 2 || sum.Accounts["10"].Source != "group" {
		t.Fatalf("summary = %+v", sum.Accounts)
	}
	e.do("GET", "/summary", map[string]string{"account_ids": "1,x"}, nil, http.StatusBadRequest, nil)

	// Filters and pages.
	if r := e.results(map[string]string{"group_id": "2"}); r.Stats.Total != 1 || r.Items[0].NativeProtocol != "gemini.generate" {
		t.Fatalf("group 2 = %+v", r)
	}
	if r := e.results(map[string]string{"q": "BET"}); len(r.Items) != 1 || r.Items[0].AccountID != 20 {
		t.Fatalf("q = %+v", r.Items)
	}
	if r := e.results(map[string]string{"model": "gpt-5", "page": "2", "page_size": "1"}); r.Page.Total != 2 || len(r.Items) != 1 || r.Items[0].AccountID != 20 {
		t.Fatalf("page = %+v", r)
	}
	if r := e.results(map[string]string{"state": "mismatched"}); len(r.Items) != 1 || r.Stats.Total != 4 {
		t.Fatalf("state = %+v", r)
	}
	e.do("GET", "/results", map[string]string{"state": "bogus"}, nil, http.StatusBadRequest, nil)

	// The account answers as gpt-6-astra now, which the fingerprint cannot
	// tell from gpt-6.1-sol: the disable is lifted.
	e.ver.set("gpt-6.1-sol", "gpt-6-astra")
	e.do("POST", "/run", nil, map[string]any{"state": "mismatched"}, http.StatusOK, &run)
	if run.Queued != 1 || e.runQueued() != 1 {
		t.Fatalf("queued = %d", run.Queued)
	}
	if states := e.takeStates(); len(states) != 1 || states[0].GetAction() != pluginv1.AccountAutomaticState_ACTION_CLEAR || states[0].GetAccountId() != 10 {
		t.Fatalf("states = %v", states)
	}
	e.do("GET", "/mismatched", nil, nil, http.StatusOK, &mism)
	if mism.Count != 0 || len(mism.AccountIDs) != 0 {
		t.Fatalf("mismatched = %+v", mism)
	}

	// Every probe went to the account's own model.
	e.mu.Lock()
	for _, pr := range e.probes {
		if pr.GetPrompt() == "" || (pr.GetAccountId() == 20 && pr.GetModel() != "gpt-5") {
			t.Errorf("probe = %+v", pr)
		}
	}
	e.mu.Unlock()
}

// TestProbeFailureIsError: an upstream failure is stored as an error with
// its message, and changes no automatic state.
func TestProbeFailureIsError(t *testing.T) {
	e := newEnv(t)
	e.putConfig(func(c *rules.Config) {
		c.AutoDisableOnMismatch = true
		c.Accounts = map[string]rules.AccountOverride{"20": {Mode: rules.ModeCustom, Models: []string{"o3"}}}
	})
	var run struct {
		Queued int `json:"queued"`
	}
	e.do("POST", "/run", nil, map[string]any{"account_ids": []int64{20}}, http.StatusOK, &run)
	if run.Queued != 1 || e.runQueued() != 1 {
		t.Fatalf("queued = %d", run.Queued)
	}
	r := e.results(nil)
	if len(r.Items) != 1 || r.Items[0].State != model.StateError || !strings.Contains(r.Items[0].Message, "boom") || r.Items[0].Source != rules.SourceAccount {
		t.Fatalf("results = %+v", r.Items)
	}
	if states := e.takeStates(); len(states) != 0 {
		t.Fatalf("states = %v", states)
	}
}

// TestOverridesAndTriggerOnAdd: an exempt account leaves the results, a
// custom one verifies its own models, follow goes back to the groups, and
// with trigger_on_add what a save adds is queued at once.
func TestOverridesAndTriggerOnAdd(t *testing.T) {
	e := newEnv(t)
	e.putConfig(func(c *rules.Config) {
		c.TriggerOnAdd = true
		c.Groups = []rules.GroupRule{{GroupID: 1, Scope: rules.ScopeAll, Models: []string{"gpt-5"}}}
	})
	if q := e.tasks.take(); len(q) != 1 || q[0].key != batchKey || e.running() != "10:gpt-5 20:gpt-5" {
		t.Fatalf("queued on add = %+v, running %s", q, e.running())
	}

	var ov struct {
		Version  int64         `json:"version"`
		Override *overrideBody `json:"override"`
	}
	e.do("PUT", "/accounts/override", nil, overrideBody{AccountID: 10, Mode: rules.ModeExempt}, http.StatusOK, &ov)
	if ov.Version != 2 || ov.Override == nil || ov.Override.Mode != rules.ModeExempt {
		t.Fatalf("override = %+v", ov)
	}
	if r := e.results(nil); r.Stats.Total != 1 || r.Items[0].AccountID != 20 {
		t.Fatalf("exempt: %+v", r)
	}
	e.do("PUT", "/accounts/override", nil, overrideBody{AccountID: 20, Mode: rules.ModeCustom, Models: []string{"o3", "gpt-image-2"}}, http.StatusOK, &ov)
	if q := e.tasks.take(); len(q) != 1 || e.running() != "10:gpt-5 20:gpt-5 20:o3" {
		t.Fatalf("queued on override = %+v, running %s", q, e.running())
	}
	if r := e.results(nil); r.Stats.Total != 1 || r.Items[0].Model != "o3" || r.Items[0].Source != rules.SourceAccount {
		t.Fatalf("custom: %+v", r)
	}
	if c := e.config(); c.Config.Accounts["10"].Mode != rules.ModeExempt || c.Config.Accounts["20"].Mode != rules.ModeCustom || c.Version != 3 {
		t.Fatalf("config = %+v", c)
	}
	e.do("PUT", "/accounts/override", nil, overrideBody{AccountID: 10, Mode: rules.ModeFollow}, http.StatusOK, &ov)
	if ov.Override != nil {
		t.Fatalf("follow answered an override: %+v", ov.Override)
	}
	if c := e.config(); len(c.Config.Accounts) != 1 {
		t.Fatalf("follow kept the override: %+v", c.Config.Accounts)
	}
	// 10 gpt-5 was verified (running) before: not queued again on add.
	if q := e.tasks.take(); len(q) != 0 {
		t.Fatalf("queued again = %+v", q)
	}
	e.do("PUT", "/accounts/override", nil, overrideBody{AccountID: 10, Mode: rules.ModeCustom}, http.StatusBadRequest, nil)
	e.do("PUT", "/accounts/override", nil, overrideBody{Mode: rules.ModeExempt}, http.StatusBadRequest, nil)
	e.do("PUT", "/accounts/override", nil, overrideBody{AccountID: 10, Mode: "later"}, http.StatusBadRequest, nil)
}

// TestPeriodicQueuesEveryTarget: the periodic task queues every target;
// a run whose target is gone meanwhile is stored as an error.
func TestPeriodicQueuesEveryTarget(t *testing.T) {
	e := newEnv(t)
	e.putConfig(func(c *rules.Config) {
		c.Groups = []rules.GroupRule{{GroupID: 1, Scope: rules.ScopeAll, Models: []string{"gpt-5"}}}
	})
	resp, err := e.h.App.RunJob(context.Background(), &pluginv1.RunJobRequest{JobId: JobPeriodic, Scope: "cluster", Attempt: 1})
	if err != nil || resp.GetCount() != 2 {
		t.Fatalf("periodic = %+v %v", resp, err)
	}
	e.putConfig(func(c *rules.Config) {
		c.Groups = []rules.GroupRule{{GroupID: 1, Scope: rules.ScopeAccounts, AccountIDs: []int64{20}, Models: []string{"gpt-5"}}}
	})
	if n := e.runQueued(); n != 2 {
		t.Fatalf("ran %d", n)
	}
	if r := e.results(nil); r.Stats != (counts{Total: 1, Matched: 1}) {
		t.Fatalf("results = %+v", r.Stats)
	}
	// Disabled: nothing is queued.
	e.putConfig(func(c *rules.Config) { c.Enabled = false })
	var run struct {
		Queued int `json:"queued"`
	}
	e.do("POST", "/run", nil, nil, http.StatusOK, &run)
	if run.Queued != 0 || len(e.tasks.take()) != 0 {
		t.Fatalf("queued while disabled = %d", run.Queued)
	}
}

func status404(id string) error {
	return grpcStatus.Errorf(codes.NotFound, "no enabled cluster task %q", id)
}
