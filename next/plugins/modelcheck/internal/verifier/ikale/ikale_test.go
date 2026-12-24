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

// TestVerifySerial: the three challenges run serially (peak in flight == 1),
// and every probe's individual elapsed time is recorded.
func TestVerifySerial(t *testing.T) {
	an := &analyzer{answers: []*lmfpd.Analysis{
		scored(lmfpd.AnalysisResult{Model: "gpt-6-astra", Score: 2, Probability: p(0.9)}, lmfpd.AnalysisResult{Model: "claude-x", Score: 1, Probability: p(0.1)}),
	}}
	v := testVerifier(t, an)
	delays := []time.Duration{40 * time.Millisecond, 90 * time.Millisecond, 60 * time.Millisecond}
	totalDelay := delays[0] + delays[1] + delays[2]
	f := &fakeProber{delays: delays}
	start := time.Now()
	got, err := v.Verify(context.Background(), "gpt-6-astra", f.probe)
	took := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	if f.calls != 3 || f.peak != 1 || took < totalDelay {
		t.Fatalf("calls %d, peak in flight %d, took %s (want >= %s)", f.calls, f.peak, took, totalDelay)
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
	if slices.Max(elapsed) < 90 || slices.Min(elapsed) < 35 {
		t.Fatalf("elapsed = %v", elapsed)
	}
	if outs := an.seen[0]; len(outs) != 3 || slices.ContainsFunc(outs, func(o lmfpd.Output) bool { return o.Text != answer }) {
		t.Fatalf("outputs = %+v", outs)
	}
	if !slices.Equal(v.Models(), []string{"gpt-6-astra", "claude-x"}) {
		t.Fatalf("models = %v", v.Models())
	}
}

// TestChallengesAvoidPolicyTriggers verifies that generated challenge prompts
// preserve the [1, 355] and [292, 332] mathematical constraints while avoiding
// CoT-suppression, obfuscation, and adversarial meta-prompting phrases known to
// trigger OpenAI's `invalid_prompt` reasoning policy classifier.
func TestChallengesAvoidPolicyTriggers(t *testing.T) {
	forbidden := []string{
		"first instinct",
		"first-instinct",
		"第一反应",
		"直感",
		"첫 직감",
		"premier réflexe",
		"no semantic meaning",
		"carry no meaning",
		"assign meaning",
		"无语义",
		"不承载语义",
		"赋予数字任何含义",
		"意味を持たない",
		"의미 없는",
		"의미를 담지",
		"sans signification sémantique",
		"dépourvus de sens",
		"current language model",
		"当前语言模型",
		"現在の言語モデル",
		"현재 언어 모델",
		"modèle de langage actuel",
		"code execution",
		"代码执行器",
		"python",
		"do not go back",
		"不要回头",
	}

	if _, err := generateChallenges(0); err == nil {
		t.Fatal("expected error for count 0")
	}
	if _, err := generateChallenges(4); err == nil {
		t.Fatal("expected error for count 4")
	}

	seenLangs := map[string]bool{}
	for range 500 {
		cs, err := generateChallenges(Challenges)
		if err != nil || len(cs) != Challenges {
			t.Fatalf("generateChallenges: %v (%d)", err, len(cs))
		}
		counts := map[int]bool{}
		for _, c := range cs {
			if c.Prompt == "" || c.ExpectedCount < 292 || c.ExpectedCount > 332 || counts[c.ExpectedCount] {
				t.Fatalf("invalid challenge: %+v", c)
			}
			counts[c.ExpectedCount] = true
			if !strings.Contains(c.Prompt, "355") || !strings.Contains(c.Prompt, strconv.Itoa(c.ExpectedCount)) {
				t.Fatalf("prompt missing range or count: %q (want %d)", c.Prompt, c.ExpectedCount)
			}
			lower := strings.ToLower(c.Prompt)
			for _, bad := range forbidden {
				if strings.Contains(lower, strings.ToLower(bad)) {
					t.Fatalf("challenge prompt contains policy-trigger phrase %q: %q", bad, c.Prompt)
				}
			}
			for _, tmpl := range safeChallengeTemplates {
				if strings.Contains(c.Prompt, tmpl.start) {
					seenLangs[tmpl.id] = true
				}
			}
		}
	}
	if len(seenLangs) != len(safeChallengeTemplates) {
		t.Fatalf("sampled languages = %v, want all %d", seenLangs, len(safeChallengeTemplates))
	}
}

// TestVerifyOutcomes covers calibrated verdicts, replenishment up to
// MaxRetries, fallback to partial-sample verdicts once retries are exhausted,
// non-retryable 4xx failures, and all-failed runs.
func TestVerifyOutcomes(t *testing.T) {
	short := func() (verifier.Answer, error) { return verifier.Answer{Text: "1, 2, 3", FinishReason: "stop"}, nil }
	authErr := &verifier.ProbeError{StatusCode: 401, Code: "token_revoked", Message: "revoked"}
	badReq := &verifier.ProbeError{StatusCode: 400, Code: "invalid_request", Message: "no"}
	partial2 := &lmfpd.Analysis{Decision: "partial", UsedOutputs: 2, Results: []lmfpd.AnalysisResult{{Model: "claude-x", Score: 2}, {Model: "gpt-6-astra", Score: 1}}}
	partial1Match := &lmfpd.Analysis{Decision: "partial", UsedOutputs: 1, Results: []lmfpd.AnalysisResult{{Model: "gpt-6-astra", Score: 3.5}, {Model: "claude-x", Score: 1.2}}}
	for name, c := range map[string]struct {
		replies   []func() (verifier.Answer, error)
		analysis  *lmfpd.Analysis
		wantCalls int
		decision  string
		probStat  string
		valid     int
		message   string
		outcomes  []string
	}{
		"3 valid immediately, mismatched": {
			replies:   []func() (verifier.Answer, error){ok, ok, ok},
			analysis:  scored(lmfpd.AnalysisResult{Model: "claude-x", Score: 2, Probability: p(0.8)}),
			wantCalls: 3, decision: verifier.DecisionMismatched, probStat: verifier.ProbabilityCalibrated, valid: 3,
			outcomes: []string{"ok", "ok", "ok"},
		},
		"3 valid immediately, low confidence": {
			replies:   []func() (verifier.Answer, error){ok, ok, ok},
			analysis:  scored(lmfpd.AnalysisResult{Model: "gpt-6-astra", Score: 2, Probability: p(0.6)}),
			wantCalls: 3, decision: verifier.DecisionLowConfidence, probStat: verifier.ProbabilityCalibrated, valid: 3,
			outcomes: []string{"ok", "ok", "ok"},
		},
		"replenished to 3 valid on retry 1": {
			replies:   []func() (verifier.Answer, error){ok, fails(timedOut), ok, ok},
			analysis:  scored(lmfpd.AnalysisResult{Model: "gpt-6-astra", Score: 3, Probability: p(0.95)}),
			wantCalls: 4, decision: verifier.DecisionMatched, probStat: verifier.ProbabilityCalibrated, valid: 3,
			outcomes: []string{"ok", "ok", "ok"},
		},
		"replenished 2 missing slots concurrently across 2 retries": {
			replies:   []func() (verifier.Answer, error){ok, short, fails(overloaded), ok, short, ok},
			analysis:  scored(lmfpd.AnalysisResult{Model: "claude-x", Score: 3, Probability: p(0.99)}),
			wantCalls: 6, decision: verifier.DecisionMismatched, probStat: verifier.ProbabilityCalibrated, valid: 3,
			outcomes: []string{"ok", "ok", "ok"},
		},
		"2 valid after 3 failed retries judges partial mismatch": {
			replies:   []func() (verifier.Answer, error){ok, fails(timedOut), ok, short, fails(overloaded), fails(timedOut)},
			analysis:  partial2,
			wantCalls: 6, decision: verifier.DecisionMismatched, probStat: verifier.ProbabilityUncalibrated, valid: 2,
			message:  "2/3 valid answers: 1 timed out",
			outcomes: []string{"ok", "timeout", "ok"},
		},
		"1 valid after 3 failed retries on 2 slots judges partial match": {
			replies: []func() (verifier.Answer, error){
				ok, fails(timedOut), fails(timedOut),
				fails(timedOut), fails(timedOut),
				fails(timedOut), fails(timedOut),
				fails(timedOut), fails(timedOut),
			},
			analysis:  partial1Match,
			wantCalls: 9, decision: verifier.DecisionMatched, probStat: verifier.ProbabilityUncalibrated, valid: 1,
			message:  "1/3 valid answers: 2 timed out",
			outcomes: []string{"ok", "timeout", "timeout"},
		},
		"1 valid + 2 permanent 400 errors does not retry": {
			replies:   []func() (verifier.Answer, error){ok, fails(badReq), fails(badReq)},
			analysis:  partial1Match,
			wantCalls: 3, decision: verifier.DecisionMatched, probStat: verifier.ProbabilityUncalibrated, valid: 1,
			message:  "1/3 valid answers: 2 failed: probe failed (HTTP 400 invalid_request): no",
			outcomes: []string{"ok", "error", "error"},
		},
		"0 valid: permanent 401 errors do not retry": {
			replies:   []func() (verifier.Answer, error){fails(authErr), fails(authErr), fails(authErr)},
			wantCalls: 3,
			message:   "no answer of 3: 3 failed: probe failed (HTTP 401 token_revoked): revoked",
			outcomes:  []string{"error", "error", "error"},
		},
		"0 valid after 3 retries: transient failures": {
			replies: []func() (verifier.Answer, error){
				fails(timedOut), fails(overloaded), fails(timedOut),
				fails(timedOut), fails(overloaded), fails(timedOut),
				fails(timedOut), fails(overloaded), fails(timedOut),
				fails(timedOut), fails(overloaded), fails(timedOut),
			},
			wantCalls: 12,
			message:   "no answer of 3: 2 timed out, 1 overloaded",
			outcomes:  []string{"timeout", "overloaded", "timeout"},
		},
		"0 valid after 3 retries: refused answers": {
			replies: []func() (verifier.Answer, error){
				short, short, fails(badReq),
				short, short,
				short, short,
				short, short,
			},
			analysis:  &lmfpd.Analysis{Decision: "unscorable", Evidence: lmfpd.Evidence{Reason: "too few numbers"}},
			wantCalls: 9,
			message:   "not ranked (unscorable): too few numbers (2 invalid answer, 1 failed: probe failed (HTTP 400 invalid_request): no)",
			outcomes:  []string{"invalid", "invalid", "error"},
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
			if f.calls != c.wantCalls {
				t.Fatalf("probes sent %d, want %d", f.calls, c.wantCalls)
			}
			if (err != nil) != (c.decision == "") || got.Message != c.message || got.ReferenceVersion != "built" {
				t.Fatalf("verdict %+v, err %v", got, err)
			}
			if err == nil && (got.Decision != c.decision || got.ValidSamples != c.valid || got.ProbabilityStatus != c.probStat) {
				t.Fatalf("verdict = %+v", got)
			}
			if err == nil && c.probStat == verifier.ProbabilityUncalibrated && got.TopProbability != 0 {
				t.Fatalf("uncalibrated probability = %v", got.TopProbability)
			}
			outcomes := make([]string, len(got.Trace.Samples))
			for i, s := range got.Trace.Samples {
				outcomes[i] = s.Attempts[len(s.Attempts)-1].Outcome
			}
			slices.Sort(outcomes)
			if want := slices.Sorted(slices.Values(c.outcomes)); !slices.Equal(outcomes, want) {
				t.Fatalf("outcomes = %v, want %v", outcomes, want)
			}
		})
	}
}

func TestVerifyBackoffAndNearDeadline(t *testing.T) {
	an := &analyzer{answers: []*lmfpd.Analysis{
		scored(lmfpd.AnalysisResult{Model: "gpt-6-astra", Score: 3, Probability: p(0.95)}),
	}}
	v := testVerifier(t, an)
	v.retryDelay = 40 * time.Millisecond
	f := &fakeProber{replies: []func() (verifier.Answer, error){ok, fails(overloaded), ok, ok}}
	start := time.Now()
	got, err := v.Verify(context.Background(), "gpt-6-astra", f.probe)
	if err != nil || got.Decision != verifier.DecisionMatched || f.calls != 4 || time.Since(start) < 40*time.Millisecond {
		t.Fatalf("backoff verify: calls=%d elapsed=%s verdict=%+v err=%v", f.calls, time.Since(start), got, err)
	}

	// Near ctx deadline (<= minRetryMargin): does not start a replenishment wave.
	anNear := &analyzer{answers: []*lmfpd.Analysis{
		{Decision: "partial", UsedOutputs: 2, Results: []lmfpd.AnalysisResult{{Model: "claude-x", Score: 2}}},
	}}
	vNear := testVerifier(t, anNear)
	fNear := &fakeProber{replies: []func() (verifier.Answer, error){ok, fails(timedOut), ok}}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	gotNear, err := vNear.Verify(ctx, "gpt-6-astra", fNear.probe)
	if err != nil || fNear.calls != 3 || gotNear.Decision != verifier.DecisionMismatched || gotNear.ValidSamples != 2 {
		t.Fatalf("near deadline: calls=%d verdict=%+v err=%v", fNear.calls, gotNear, err)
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
