package modelcheck

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"

	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/model"
	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/rules"
	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/verifier"
)

// probeDelay is how long a fake probe takes.
const probeDelay = 200 * time.Millisecond

// load is a fake host with n accounts in group 9 (ids 101..), probes that
// take probeDelay and fail on account 103, and counters.
type load struct {
	mu          sync.Mutex
	inflight    int
	maxInflight int
	perAccount  map[int64]int
	maxAccount  int
	catalogs    int
}

func newLoad(e *env, n int) *load {
	l := &load{perAccount: map[int64]int{}}
	cat := &pluginv1.ListInspectableAccountsResponse{Groups: []*pluginv1.InspectableGroup{{Id: 9, Name: "load"}}}
	for i := range n {
		cat.Accounts = append(cat.Accounts, &pluginv1.InspectableAccount{Id: int64(101 + i), Name: fmt.Sprintf("acct%d", 101+i), Status: "active",
			GroupIds: []int64{9}, Models: []string{"gpt-5", "o3", "gpt-4.1"}, NativeProtocols: native})
	}
	e.fh.ListInspectableAccountsFunc = func(context.Context, *pluginv1.ListInspectableAccountsRequest) (*pluginv1.ListInspectableAccountsResponse, error) {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.catalogs++
		return cat, nil
	}
	e.fh.ProbeAccountModelFunc = func(_ context.Context, in *pluginv1.ProbeAccountModelRequest) (*pluginv1.ProbeAccountModelResponse, error) {
		l.enter(in.GetAccountId(), 1)
		time.Sleep(probeDelay)
		l.enter(in.GetAccountId(), -1)
		if in.GetAccountId() == 103 {
			return &pluginv1.ProbeAccountModelResponse{Protocol: "openai.responses", StatusCode: 529, ErrorCode: "overloaded", ErrorMessage: "server_is_overloaded"}, nil
		}
		return &pluginv1.ProbeAccountModelResponse{Ok: true, Protocol: "openai.responses", StatusCode: 200, Text: "1 2 3"}, nil
	}
	return l
}

func (l *load) enter(account int64, d int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.inflight += d
	l.perAccount[account] += d
	l.maxInflight = max(l.maxInflight, l.inflight)
	l.maxAccount = max(l.maxAccount, l.perAccount[account])
}

// reset clears the counters and returns the catalog reads so far.
func (l *load) reset() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := l.catalogs
	l.inflight, l.maxInflight, l.maxAccount, l.catalogs = 0, 0, 0, 0
	return n
}

// postRun runs POST /run with body and returns how many were queued.
func (e *env) postRun(body any) int {
	e.t.Helper()
	var run struct {
		Queued int `json:"queued"`
	}
	e.do("POST", "/run", nil, body, http.StatusOK, &run)
	return run.Queued
}

// timed runs the queued batch and returns how many ran and how long it took.
func (e *env) timed() (int, time.Duration) {
	start := time.Now()
	n := e.runQueued()
	return n, time.Since(start)
}

// TestBatchRunsConcurrently: one run verifies every pair at once, each on
// its own goroutine (8 accounts take about one probe; so do the 3 models of
// one account), reads the account directory once, and a failing pair does
// not stop the others.
func TestBatchRunsConcurrently(t *testing.T) {
	e := newEnv(t)
	l := newLoad(e, 8)
	e.putConfig(func(c *rules.Config) {
		c.Groups = []rules.GroupRule{{GroupID: 9, Scope: rules.ScopeAll, Models: []string{"gpt-5"}}}
	})
	if q := e.postRun(nil); q != 8 {
		t.Fatalf("queued %d", q)
	}
	l.reset()
	n, took := e.timed()
	if n != 8 || took < probeDelay || took >= 2*probeDelay {
		t.Fatalf("ran %d in %s, want 8 in about %s", n, took, probeDelay)
	}
	if l.maxInflight != 8 || l.maxAccount != 1 {
		t.Fatalf("max in flight %d, per account %d", l.maxInflight, l.maxAccount)
	}
	if c := l.reset(); c != 1 {
		t.Fatalf("catalog read %d times", c)
	}
	r := e.results(nil)
	if r.Stats != (counts{Total: 8, Matched: 7, Error: 1}) {
		t.Fatalf("results = %+v", r.Stats)
	}
	for _, it := range r.Items {
		if it.AccountID == 103 && (it.State != model.StateError || !strings.Contains(it.Message, "server_is_overloaded")) {
			t.Fatalf("103 = %+v", it)
		}
	}

	// Three models of 101 and one of 102: 101's three models run serially
	// (maxAccount == 1) while 102 runs in parallel alongside 101 (maxInflight == 2).
	e.putConfig(func(c *rules.Config) {
		c.Accounts = map[string]rules.AccountOverride{"101": {Mode: rules.ModeCustom, Models: []string{"gpt-5", "o3", "gpt-4.1"}}}
	})
	if q := e.postRun(map[string]any{"account_ids": []int64{101, 102}}); q != 4 {
		t.Fatalf("queued %d", q)
	}
	l.reset()
	if n, took := e.timed(); n != 4 || took < 3*probeDelay || took >= 4*probeDelay || l.maxAccount != 1 || l.maxInflight != 2 {
		t.Fatalf("ran %d in %s, max per account %d, in flight %d", n, took, l.maxAccount, l.maxInflight)
	}
}

// TestPerAccountSerialProbesAcrossModelsAndInteractiveModal proves that even
// when a multi-probe verifier (sending 3 probes per model) runs multiple models
// of the same account alongside interactive POST /probe requests and parallel
// accounts, maxInFlightPerAccount stays strictly 1 while distinct accounts
// probe concurrently.
func TestPerAccountSerialProbesAcrossModelsAndInteractiveModal(t *testing.T) {
	e := newEnv(t)
	l := newLoad(e, 3)

	// Override stubVerifier behavior via a 3-probe wrapper by issuing 3
	// challenges per Verify call (even concurrently inside Verify) to verify
	// both account-level and per-verify probe serialization.
	multiVer := &concurrentTripleVerifier{}
	e.p.verifiers.Register(multiVer)

	e.putConfig(func(c *rules.Config) {
		c.Groups = []rules.GroupRule{{GroupID: 9, Scope: rules.ScopeAll, Models: []string{"gpt-5", "o3", "gpt-4.1"}}}
	})
	if q := e.postRun(map[string]any{"account_ids": []int64{101, 102}}); q != 6 {
		t.Fatalf("queued %d", q)
	}
	l.reset()

	// Fire an interactive POST /probe on account 101 at the same time as the batch job.
	var modalProbe probeItem
	e.do("POST", "/probe", nil, probeBody{AccountID: 101, Model: "gpt-5"}, http.StatusOK, &modalProbe)

	if n := e.runQueued(); n != 6 {
		t.Fatalf("ran %d, want 6", n)
	}
	doneModal := waitProbe(t, e, 101, modalProbe.ID)
	if doneModal.State != model.StateMatched {
		t.Fatalf("modal probe = %+v", doneModal)
	}
	if l.maxAccount != 1 {
		t.Fatalf("maxInFlightPerAccount = %d, want strictly 1", l.maxAccount)
	}
	if l.maxInflight < 2 {
		t.Fatalf("maxInflight across distinct accounts = %d, want >= 2", l.maxInflight)
	}
}

type concurrentTripleVerifier struct{}

func (concurrentTripleVerifier) ID() string { return "ikale" }
func (concurrentTripleVerifier) Name() manifest.LocalizedText {
	return manifest.LocalizedText{"en": "Triple"}
}
func (concurrentTripleVerifier) Models() []string { return []string{"gpt-5", "o3", "gpt-4.1"} }
func (concurrentTripleVerifier) Verify(ctx context.Context, claimed string, probe verifier.ProbeFunc) (verifier.Verdict, error) {
	var wg sync.WaitGroup
	errs := make([]error, 3)
	samples := make([]verifier.Sample, 3)
	for i := range 3 {
		wg.Go(func() {
			start := time.Now()
			ans, err := probe(ctx, "1..355")
			errs[i] = err
			samples[i] = verifier.Sample{ExpectedCount: 300 + i, Attempts: []verifier.Attempt{verifier.NewAttempt(ans, err, time.Since(start))}}
		})
	}
	wg.Wait()
	trace := verifier.Trace{Samples: samples, ValidSamples: 3}
	for _, err := range errs {
		if err != nil {
			return verifier.Verdict{Trace: trace, Message: err.Error()}, err
		}
	}
	p := 0.95
	v := verifier.Judge(claimed, []verifier.Ranked{{Model: claimed, Score: 3, Probability: &p}}, 3)
	v.ReferenceVersion, v.Trace = "built", trace
	return v, nil
}

// TestConfigIgnoresRounds: a configuration stored before 0.3.4 with
// rounds (and the 0.2.0 development field concurrency) still loads, and
// saving it no longer writes them.
func TestConfigIgnoresRounds(t *testing.T) {
	e := newEnv(t)
	s, err := e.p.store(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	old := model.Config{ID: model.ConfigID, Version: 4, UpdatedAt: time.Now().UTC(),
		Config: json.RawMessage(`{"enabled":true,"verifier":"ikale","rounds":3,"concurrency":4,"schedule_mode":"every","every":"6h","groups":[],"accounts":{}}`)}
	if err := s.db.Create(&old).Error; err != nil {
		t.Fatal(err)
	}
	c := e.config()
	if c.Version != 4 || c.Config.ScheduleMode != rules.ScheduleEvery || c.Config.Every != "6h" {
		t.Fatalf("config = %+v", c)
	}
	body := map[string]any{"version": c.Version, "config": map[string]any{"enabled": true, "verifier": "ikale", "rounds": 3, "concurrency": 4,
		"schedule_mode": "off", "groups": []any{}, "accounts": map[string]any{}}}
	var out storedConfig
	e.do("PUT", "/config", nil, body, http.StatusOK, &out)
	var row model.Config
	if err := s.db.Take(&row, model.ConfigID).Error; err != nil || row.Version != out.Version || strings.Contains(string(row.Config), "rounds") ||
		strings.Contains(string(row.Config), "concurrency") {
		t.Fatalf("stored %s (version %d) %v", row.Config, row.Version, err)
	}
}

// markRunning marks account's model running, as a re-check does.
func (e *env) markRunning(account int64, m string) {
	e.t.Helper()
	s, err := e.p.store(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	if err := s.markRunning(context.Background(), []pair{{AccountID: account, Model: m, Verifier: "ikale"}}); err != nil {
		e.t.Fatal(err)
	}
}

// runJob runs JobManual with ctx on its own goroutine.
func (e *env) runJob(ctx context.Context) <-chan *pluginv1.RunJobResponse {
	out := make(chan *pluginv1.RunJobResponse, 1)
	go func() {
		resp, err := e.h.App.RunJob(ctx, &pluginv1.RunJobRequest{JobId: JobManual, Args: []byte("{}"), Scope: "cluster", Attempt: 1})
		if err != nil {
			e.t.Errorf("RunJob: %v", err)
		}
		out <- resp
	}()
	return out
}

// TestNoBarrier: a pair marked running while a run's verifications go on
// starts within a poll and finishes on its own, while account 101's probe
// still blocks; the run ends once both are done.
func TestNoBarrier(t *testing.T) {
	e := newEnv(t)
	newLoad(e, 2)
	release := make(chan struct{})
	probe := e.fh.ProbeAccountModelFunc
	e.fh.ProbeAccountModelFunc = func(ctx context.Context, in *pluginv1.ProbeAccountModelRequest) (*pluginv1.ProbeAccountModelResponse, error) {
		if in.GetAccountId() == 101 {
			<-release
		}
		return probe(ctx, in)
	}
	e.p.pollEvery = 20 * time.Millisecond
	e.putConfig(func(c *rules.Config) {
		c.Groups = []rules.GroupRule{{GroupID: 9, Scope: rules.ScopeAll, Models: []string{"gpt-5"}}}
	})
	if q := e.postRun(map[string]any{"account_ids": []int64{101}}); q != 1 {
		t.Fatalf("queued %d", q)
	}
	e.tasks.take()
	done := e.runJob(context.Background())
	time.Sleep(50 * time.Millisecond) // 101 is in flight
	e.markRunning(102, "gpt-5")
	deadline := time.Now().Add(5 * time.Second)
	for e.running() != "101:gpt-5" {
		if time.Now().After(deadline) {
			close(release)
			t.Fatalf("102 did not finish while 101 blocked; running %q", e.running())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if r := e.results(map[string]string{"account_id": "102"}); r.Stats != (counts{Total: 1, Matched: 1}) {
		t.Fatalf("102 = %+v", r.Stats)
	}
	select {
	case resp := <-done:
		t.Fatalf("the run ended with 101 in flight: %+v", resp)
	default:
	}
	close(release)
	if resp := <-done; resp.GetCount() != 2 || resp.GetContinueAfterMs() != 0 || e.running() != "" {
		t.Fatalf("run = %+v, running %q", resp, e.running())
	}
}

// TestBatchContinuesNearDeadline: a run stops starting verifications
// runWindow before its deadline, lets those in flight finish and continues;
// the next run verifies only what is left (101's o3, marked after the stop).
func TestBatchContinuesNearDeadline(t *testing.T) {
	e := newEnv(t)
	newLoad(e, 1)
	e.p.pollEvery = 20 * time.Millisecond
	e.putConfig(func(c *rules.Config) {
		c.Groups = []rules.GroupRule{{GroupID: 9, Scope: rules.ScopeAll, Models: []string{"gpt-5", "o3"}}}
	})
	e.markRunning(101, "gpt-5")
	ctx, cancel := context.WithTimeout(context.Background(), runWindow+probeDelay/2)
	defer cancel()
	done := e.runJob(ctx)
	time.Sleep(probeDelay * 3 / 4) // past the stop, gpt-5 in flight
	e.markRunning(101, "o3")
	if resp := <-done; resp.GetContinueAfterMs() <= 0 || resp.GetCount() != 1 {
		t.Fatalf("first run = %+v", resp)
	}
	if got := e.running(); got != "101:o3" {
		t.Fatalf("left running %q", got)
	}
	if resp := <-e.runJob(context.Background()); resp.GetContinueAfterMs() != 0 || resp.GetCount() != 1 || e.running() != "" {
		t.Fatalf("continued run = %+v, running %q", resp, e.running())
	}
}

// TestCutVerificationContinues: a verification the run's end cuts keeps its
// probes in the history but stays running, for the next run to verify;
// nothing is put in the error state. A pair that acquires accountGate after
// runEnding is already true exits early without firing a doomed probe and
// cleanly releases the gate.
func TestCutVerificationContinues(t *testing.T) {
	e := newEnv(t)
	newLoad(e, 1)
	var probeCalls int
	var probeMu sync.Mutex
	origProbe := e.fh.ProbeAccountModelFunc
	e.fh.ProbeAccountModelFunc = func(ctx context.Context, in *pluginv1.ProbeAccountModelRequest) (*pluginv1.ProbeAccountModelResponse, error) {
		probeMu.Lock()
		probeCalls++
		probeMu.Unlock()
		return origProbe(ctx, in)
	}
	e.putConfig(func(c *rules.Config) {
		c.Groups = []rules.GroupRule{{GroupID: 9, Scope: rules.ScopeAll, Models: []string{"gpt-5", "o3"}}}
	})
	e.postRun(nil)
	e.tasks.take()
	ctx := context.Background()
	s, err := e.p.store(ctx)
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.p.nextBatch(ctx, s, func(pairKey) bool { return false })
	if err != nil || b == nil {
		t.Fatalf("batch %v %v", b, err)
	}
	e.ver.cut = true
	// Start just outside runEnding (probeStoreMargin + 5s) so keys[0] begins probing,
	// crosses into runEnding during its 200ms probeDelay, and records its partial run;
	// keys[1] then acquires accountGate after runEnding is true and skips probing.
	ending, cancel := context.WithTimeout(ctx, probeStoreMargin+5*time.Second+probeDelay/2)
	defer cancel()
	k := b.keys[0]
	if state, err := e.p.verifyPair(ending, b, k); state != stateCut || err != nil {
		t.Fatalf("verifyPair = %q %v", state, err)
	}
	if state, err := e.p.verifyPair(ending, b, b.keys[1]); state != stateCut || err != nil {
		t.Fatalf("queued verifyPair after runEnding = %q %v", state, err)
	}
	if got := e.running(); got != "101:gpt-5 101:o3" {
		t.Fatalf("running %q", got)
	}
	runs, err := s.runs(ctx, k.AccountID, k.Model)
	if err != nil || len(runs) != 1 || runs[0].State != model.StateError {
		t.Fatalf("history %+v %v", runs, err)
	}
	runsSkipped, err := s.runs(ctx, b.keys[1].AccountID, b.keys[1].Model)
	if err != nil || len(runsSkipped) != 0 {
		t.Fatalf("queued history after runEnding = %+v %v, want empty", runsSkipped, err)
	}
	probeMu.Lock()
	gotProbes := probeCalls
	probeMu.Unlock()
	if gotProbes != 1 {
		t.Fatalf("probeCalls = %d, want 1 (second pair must exit early without probing)", gotProbes)
	}
	e.p.gateMu.Lock()
	leakedGates := len(e.p.gates)
	e.p.gateMu.Unlock()
	if leakedGates != 0 {
		t.Fatalf("leaked account gates = %d, want 0", leakedGates)
	}
}

// TestNoDoubleStart: a pair that ends after a poll read it as running (its
// verdict stored meanwhile) is not started again from that stale read; the
// poll after it sees the verdict. Marked running again after it ended (a
// recheck), the same run picks it up once more.
func TestNoDoubleStart(t *testing.T) {
	e := newEnv(t)
	newLoad(e, 1)
	release := make(chan struct{})
	var mu sync.Mutex
	probes := 0
	probe := e.fh.ProbeAccountModelFunc
	e.fh.ProbeAccountModelFunc = func(ctx context.Context, in *pluginv1.ProbeAccountModelRequest) (*pluginv1.ProbeAccountModelResponse, error) {
		mu.Lock()
		probes++
		mu.Unlock()
		<-release
		return probe(ctx, in)
	}
	e.p.pollEvery = 20 * time.Millisecond
	e.putConfig(func(c *rules.Config) {
		c.Groups = []rules.GroupRule{{GroupID: 9, Scope: rules.ScopeAll, Models: []string{"gpt-5"}}}
	})
	e.markRunning(101, "gpt-5")
	reads := 0
	e.p.afterRunningRead = func() {
		// The second read happens right after the pair started, while its
		// probe blocks: it reads the pair running. Let the pair end before
		// the read's keys are checked against the pairs in flight.
		if reads++; reads != 2 {
			return
		}
		close(release)
		for deadline := time.Now().Add(5 * time.Second); e.running() != "" && time.Now().Before(deadline); {
			time.Sleep(5 * time.Millisecond)
		}
		time.Sleep(100 * time.Millisecond) // past the pair's broadcast and the end of its goroutine
	}
	if resp := <-e.runJob(context.Background()); resp.GetCount() != 1 {
		t.Fatalf("run = %+v", resp)
	}
	mu.Lock()
	n := probes
	mu.Unlock()
	if n != 1 { // the stub verifier sends one probe per verification
		t.Fatalf("%d probes, want 1 (the pair started twice)", n)
	}

	// A recheck marked while the run goes on (another account's probe blocks) is picked up again.
	e.p.afterRunningRead = nil
	newLoad(e, 2)
	blocked := make(chan struct{})
	probe2 := e.fh.ProbeAccountModelFunc
	e.fh.ProbeAccountModelFunc = func(ctx context.Context, in *pluginv1.ProbeAccountModelRequest) (*pluginv1.ProbeAccountModelResponse, error) {
		mu.Lock()
		probes++
		mu.Unlock()
		if in.GetAccountId() == 102 && in.GetModel() == "o3" {
			<-blocked
		}
		return probe2(ctx, in)
	}
	waitRunning := func(want string) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); e.running() != want; {
			if time.Now().After(deadline) {
				t.Fatalf("running %q, want %q", e.running(), want)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	e.putConfig(func(c *rules.Config) {
		c.Groups = []rules.GroupRule{{GroupID: 9, Scope: rules.ScopeAll, Models: []string{"gpt-5", "o3"}}}
	})
	e.markRunning(102, "o3")
	e.markRunning(101, "gpt-5")
	done := e.runJob(context.Background())
	waitRunning("102:o3") // 101:gpt-5 done in this run, 102:o3 blocked
	time.Sleep(50 * time.Millisecond)
	e.markRunning(101, "gpt-5") // rechecked in the same run
	waitRunning("102:o3")
	close(blocked)
	if resp := <-done; resp.GetCount() != 3 || e.running() != "" {
		t.Fatalf("second run = %+v, running %q", resp, e.running())
	}
}
