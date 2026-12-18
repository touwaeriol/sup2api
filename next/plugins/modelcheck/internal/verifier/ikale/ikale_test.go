package ikale

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"

	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/verifier"
	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/verifier/ikale/refdata"
)

func p(v float64) *float64 { return &v }

// builtIn is the real detector on the built-in data, decoded once.
var builtIn = sync.OnceValues(LoadBuiltIn)

func detector(t *testing.T) Analyzer {
	t.Helper()
	d, err := builtIn()
	if err != nil {
		t.Fatal(err)
	}
	return d.Analyzer
}

// analyzer answers the analyses of a round in turn and records the outputs
// it saw; the real detector reads single answers (diagnose).
type analyzer struct {
	real    Analyzer
	mu      sync.Mutex
	answers []*lmfpd.Analysis
	seen    [][]lmfpd.Output
}

func (a *analyzer) Analyze(outputs []lmfpd.Output, strict bool) (*lmfpd.Analysis, error) {
	if strict {
		return nil, errors.New("strict")
	}
	if len(outputs) == 1 {
		return a.real.Analyze(outputs, strict)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.seen = append(a.seen, outputs)
	out := a.answers[0]
	a.answers = a.answers[1:]
	return out, nil
}

// scored is a calibrated analysis on three valid answers.
func scored(results ...lmfpd.AnalysisResult) *lmfpd.Analysis {
	return &lmfpd.Analysis{Decision: "scored", UsedOutputs: 3, Results: results}
}

func fixed(a Analyzer) LoadFunc {
	return func() (*Data, error) { return &Data{Analyzer: a, BuiltAt: "built"}, nil }
}

// testVerifier verifies with an, the real detector reading single answers.
func testVerifier(t *testing.T, an *analyzer) *Verifier {
	an.real = detector(t)
	return newVerifier([]string{"gpt-6-astra", "claude-x"}, fixed(an))
}

// answer is a valid answer to any challenge: 332 numbers.
var answer = func() string {
	nums := make([]string, 332)
	for i := range nums {
		nums[i] = strconv.Itoa(i%355 + 1)
	}
	return strings.Join(nums, ", ")
}()

var (
	overloaded = &verifier.ProbeError{StatusCode: 529, Code: "overloaded_error", Message: "busy"}
	timedOut   = &verifier.ProbeError{StatusCode: 0, Code: verifier.CodeTimeout, Message: "probe ran past 180s"}
)

// fakeProber answers the i-th probe it gets (0-based, in the order they
// arrive) with replies[i] after delays[i] (a valid answer past their end),
// and counts the calls and the
// probes in flight at once.
type fakeProber struct {
	replies []func() (verifier.Answer, error)
	delays  []time.Duration

	mu             sync.Mutex
	calls          int
	inflight, peak int
}

func (f *fakeProber) probe(ctx context.Context, prompt string) (verifier.Answer, error) {
	f.mu.Lock()
	i := f.calls
	f.calls++
	f.inflight++
	f.peak = max(f.peak, f.inflight)
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.inflight--
		f.mu.Unlock()
	}()
	if prompt == "" {
		return verifier.Answer{}, errors.New("empty prompt")
	}
	if i < len(f.delays) {
		time.Sleep(f.delays[i])
	}
	if i < len(f.replies) {
		return f.replies[i]()
	}
	return verifier.Answer{Text: answer, FinishReason: "stop"}, nil
}

func ok() (verifier.Answer, error) { return verifier.Answer{Text: answer, FinishReason: "stop"}, nil }
func fails(err error) func() (verifier.Answer, error) {
	return func() (verifier.Answer, error) { return verifier.Answer{}, err }
}

// TestVerifyConcurrent: the three challenges go at once, so a verification
// takes about its slowest probe, not their sum; every probe's time is
// recorded.
func TestVerifyConcurrent(t *testing.T) {
	an := &analyzer{answers: []*lmfpd.Analysis{
		scored(lmfpd.AnalysisResult{Model: "gpt-6-astra", Score: 2, Probability: p(0.9)}, lmfpd.AnalysisResult{Model: "claude-x", Score: 1, Probability: p(0.1)}),
	}}
	v := testVerifier(t, an)
	slowest := 300 * time.Millisecond
	f := &fakeProber{delays: []time.Duration{100 * time.Millisecond, slowest, 200 * time.Millisecond}}
	start := time.Now()
	got, err := v.Verify(context.Background(), "gpt-6-astra", f.probe)
	took := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	if f.calls != 3 || f.peak != 3 || took < slowest || took >= slowest+150*time.Millisecond {
		t.Fatalf("calls %d, peak in flight %d, took %s (slowest %s)", f.calls, f.peak, took, slowest)
	}
	if got.Decision != verifier.DecisionMatched || got.ReferenceVersion != "built" || got.TopModel != "gpt-6-astra" || got.TopProbability != 0.9 ||
		got.ProbabilityStatus != verifier.ProbabilityCalibrated || got.ValidSamples != 3 || got.Message != "" || got.Trace.Analysis != "scored" {
		t.Fatalf("verdict = %+v", got)
	}
	var elapsed []int64
	for _, s := range got.Trace.Samples {
		if len(s.Attempts) != 1 || s.Attempts[0].Outcome != verifier.OutcomeOK || s.ExpectedCount < 292 || s.ExpectedCount > 332 {
			t.Fatalf("sample = %+v", s)
		}
		elapsed = append(elapsed, s.Attempts[0].ElapsedMS)
	}
	if slices.Max(elapsed) < slowest.Milliseconds() || slices.Min(elapsed) < 100 {
		t.Fatalf("elapsed = %v", elapsed)
	}
	if outs := an.seen[0]; len(outs) != 3 || slices.ContainsFunc(outs, func(o lmfpd.Output) bool { return o.Text != answer }) {
		t.Fatalf("outputs = %+v", outs)
	}
	if !slices.Equal(v.Models(), []string{"gpt-6-astra", "claude-x"}) {
		t.Fatalf("models = %v", v.Models())
	}
}

// TestVerifyOutcomes: n valid answers of 3, nothing re-sent. 3 judge with
// the calibrated probability, 1 or 2 give the uncalibrated ranking
// (insufficient) and say why the others failed, 0 is an error that lists
// every failure.
func TestVerifyOutcomes(t *testing.T) {
	short := func() (verifier.Answer, error) { return verifier.Answer{Text: "1, 2, 3", FinishReason: "stop"}, nil }
	partial := &lmfpd.Analysis{Decision: "partial", UsedOutputs: 2, Results: []lmfpd.AnalysisResult{{Model: "claude-x", Score: 2}, {Model: "gpt-6-astra", Score: 1}}}
	for name, c := range map[string]struct {
		replies  []func() (verifier.Answer, error)
		analysis *lmfpd.Analysis
		decision string
		valid    int
		message  string
		outcomes []string
	}{
		"3 valid, mismatched": {
			replies:  []func() (verifier.Answer, error){ok, ok, ok},
			analysis: scored(lmfpd.AnalysisResult{Model: "claude-x", Score: 2, Probability: p(0.8)}),
			decision: verifier.DecisionMismatched, valid: 3,
			outcomes: []string{"ok", "ok", "ok"},
		},
		"3 valid, low confidence": {
			replies:  []func() (verifier.Answer, error){ok, ok, ok},
			analysis: scored(lmfpd.AnalysisResult{Model: "gpt-6-astra", Score: 2, Probability: p(0.6)}),
			decision: verifier.DecisionLowConfidence, valid: 3,
			outcomes: []string{"ok", "ok", "ok"},
		},
		"2 valid": {
			replies:  []func() (verifier.Answer, error){ok, fails(timedOut), ok},
			analysis: partial, decision: verifier.DecisionInsufficient, valid: 2,
			message:  "2/3 valid answers: 1 timed out",
			outcomes: []string{"ok", "timeout", "ok"},
		},
		"0 valid: failures": {
			replies:  []func() (verifier.Answer, error){fails(timedOut), fails(overloaded), fails(timedOut)},
			message:  "no answer of 3: 2 timed out, 1 overloaded",
			outcomes: []string{"timeout", "overloaded", "timeout"},
		},
		"0 valid: refused answers": {
			replies:  []func() (verifier.Answer, error){short, short, fails(&verifier.ProbeError{StatusCode: 400, Code: "invalid_request", Message: "no"})},
			analysis: &lmfpd.Analysis{Decision: "unscorable", Evidence: lmfpd.Evidence{Reason: "too few numbers"}},
			message:  "not ranked (unscorable): too few numbers (2 invalid answer, 1 failed: probe failed (HTTP 400 invalid_request): no)",
			outcomes: []string{"invalid", "invalid", "error"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			an := &analyzer{}
			if c.analysis != nil {
				an.answers = []*lmfpd.Analysis{c.analysis}
			}
			v := testVerifier(t, an)
			f := &fakeProber{replies: c.replies}
			got, err := v.Verify(context.Background(), "gpt-6-astra", f.probe)
			if f.calls != 3 {
				t.Fatalf("probes sent %d, want 3 (none re-sent)", f.calls)
			}
			if (err != nil) != (c.decision == "") || got.Message != c.message || got.ReferenceVersion != "built" {
				t.Fatalf("verdict %+v, err %v", got, err)
			}
			if err == nil && (got.Decision != c.decision || got.ValidSamples != c.valid) {
				t.Fatalf("verdict = %+v", got)
			}
			if c.decision == verifier.DecisionInsufficient && (got.TopModel != "claude-x" || got.TopProbability != 0 || got.ProbabilityStatus != verifier.ProbabilityUncalibrated) {
				t.Fatalf("insufficient verdict = %+v", got)
			}
			outcomes := make([]string, len(got.Trace.Samples))
			for i, s := range got.Trace.Samples {
				outcomes[i] = s.Attempts[0].Outcome
			}
			// The replies go to the probes in the order they arrive.
			slices.Sort(outcomes)
			if want := slices.Sorted(slices.Values(c.outcomes)); !slices.Equal(outcomes, want) {
				t.Fatalf("outcomes = %v, want %v", outcomes, want)
			}
		})
	}
}

// TestDiagnoseFollowsSDK: whether an answer is valid is the detector's
// call: at least max(80, ceil(0.55 x expected)) numbers in SDK v0.2.2.
func TestDiagnoseFollowsSDK(t *testing.T) {
	det := detector(t)
	short := strings.Join(strings.Split(answer, ", ")[:160], ", ")
	for _, c := range []struct {
		text     string
		expected int
		want     bool
	}{
		{answer, 332, true},
		{short, 290, true},  // ceil(290*0.55) = 160
		{short, 292, false}, // ceil(292*0.55) = 161
		{"", 300, false},
	} {
		d := diagnose(det, lmfpd.Output{Text: c.text, ExpectedCount: c.expected})
		if d == nil || d.Accepted != c.want {
			t.Errorf("diagnose(%d numbers of %d) = %+v", len(lmfpd.ParseNumbers(c.text)), c.expected, d)
		}
	}
	if d := diagnose(det, lmfpd.Output{Text: answer}); d != nil {
		t.Errorf("no expected count: %+v", d)
	}
}

// TestBuiltInData: the data built into the plugin is the one version.json
// names, loads, and scores three answers.
func TestBuiltInData(t *testing.T) {
	info := refdata.Info()
	sum := sha256.Sum256(refdata.Detector)
	if hex.EncodeToString(sum[:]) != info.CompressedSHA256 || len(refdata.Detector) != info.CompressedBytes || info.BuiltAt == "" ||
		!bytes.Contains(refdata.Bundle, []byte(info.DetectorSHA256)) {
		t.Fatalf("version.json %+v does not describe the data", info)
	}
	d, err := builtIn()
	if err != nil || d.BuiltAt != info.BuiltAt {
		t.Fatalf("load: %v, built_at %q", err, d.BuiltAt)
	}
	v := New()
	if models := v.Models(); len(models) < 10 || !slices.Contains(models, "gpt-6-astra") {
		t.Fatalf("models = %v", models)
	}
	a, err := d.Analyzer.Analyze([]lmfpd.Output{{Text: answer, ExpectedCount: 332}, {Text: answer, ExpectedCount: 320}, {Text: answer, ExpectedCount: 300}}, false)
	if err != nil || len(a.Diagnostics) != 3 || !a.Diagnostics[2].Accepted {
		t.Fatalf("analysis = %+v %v", a, err)
	}
	if _, err := lmfpd.LoadBundle(refdata.Bundle, refdata.Detector[:len(refdata.Detector)-1]); err == nil {
		t.Fatal("a cut detector loaded")
	}
}

// TestLmfpdOffline runs the real SDK pieces that need no reference data:
// the challenges and the number parsing the detector scores.
func TestLmfpdOffline(t *testing.T) {
	cs, err := lmfpd.GenerateChallenges(Challenges)
	if err != nil || len(cs) != 3 {
		t.Fatalf("challenges: %v %d", err, len(cs))
	}
	counts := map[int]bool{}
	for _, c := range cs {
		if c.Prompt == "" || c.ExpectedCount < 292 || c.ExpectedCount > 332 || counts[c.ExpectedCount] {
			t.Fatalf("challenge = %+v", c)
		}
		counts[c.ExpectedCount] = true
	}
	if _, err := lmfpd.GenerateChallenges(4); err == nil {
		t.Fatal("4 challenges")
	}
	if got := lmfpd.ParseNumbers("Sure! 12, 7, 300, 355\nthanks 9"); !slices.Equal(got, []int{12, 7, 300, 355}) {
		t.Fatalf("ParseNumbers = %v", got)
	}
}

func TestRanking(t *testing.T) {
	r, valid, err := Ranking(scored(lmfpd.AnalysisResult{Model: "a", Score: 1.5, Probability: p(0.7)}))
	if err != nil || len(r) != 1 || r[0].Model != "a" || *r[0].Probability != 0.7 || valid != 3 {
		t.Fatalf("ranking = %+v %d %v", r, valid, err)
	}
	if _, _, err := Ranking(&lmfpd.Analysis{Decision: "unscorable"}); err == nil || !strings.Contains(err.Error(), "unscorable") {
		t.Fatalf("unscorable: %v", err)
	}
}

func TestParseBundleModels(t *testing.T) {
	got, err := ParseBundleModels(strings.NewReader(`{"schema":"lmfpd-data-v1","models":[{"id":"gpt-6-astra"},{"id":""},{"id":"claude-x"}]}`))
	if err != nil || !slices.Equal(got, []string{"gpt-6-astra", "claude-x"}) {
		t.Fatalf("models = %v %v", got, err)
	}
	if _, err := ParseBundleModels(strings.NewReader(`{"models":[]}`)); err == nil {
		t.Fatal("no model")
	}
}
