package verifier

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
)

type stub struct{ id string }

func (s stub) ID() string                   { return s.id }
func (s stub) Name() manifest.LocalizedText { return manifest.LocalizedText{"en": s.id} }
func (s stub) Models() []string             { return nil }
func (s stub) Verify(context.Context, string, ProbeFunc) (Verdict, error) {
	return Verdict{}, nil
}

func TestRegistry(t *testing.T) {
	r := NewRegistry(stub{"b"}, stub{"a"})
	r.Register(stub{"b"})
	var ids []string
	for _, v := range r.List() {
		ids = append(ids, v.ID())
	}
	if len(ids) != 2 || ids[0] != "b" || ids[1] != "a" {
		t.Fatalf("list = %v", ids)
	}
	if !r.Has("a") || r.Has("c") {
		t.Fatal("has")
	}
	if _, err := r.Get("c"); !errors.Is(err, ErrUnknown) {
		t.Fatalf("get c = %v", err)
	}
}

func p(v float64) *float64 { return &v }

// TestJudgeCalibrated: a calibrated ranking judges at 75% exactly, not
// below, and keeps the first three candidates with their probabilities.
func TestJudgeCalibrated(t *testing.T) {
	for _, c := range []struct {
		claim string
		prob  float64
		want  string
	}{
		{"a", 0.75, DecisionMatched},
		{" A ", 0.9, DecisionMatched},
		{"b", 0.75, DecisionMismatched},
		{"a", 0.7499, DecisionLowConfidence},
		{"b", 0.7499, DecisionLowConfidence},
	} {
		ranking := []Ranked{{Model: "a", Score: 4, Probability: p(c.prob)}, {Model: "b", Score: 3, Probability: p(0.1)}, {Model: "c", Score: 2, Probability: p(0.05)}, {Model: "d", Score: 1, Probability: p(0.01)}}
		v := Judge(c.claim, ranking, 3)
		if v.Decision != c.want || v.ProbabilityStatus != ProbabilityCalibrated || v.TopModel != "a" || v.TopProbability != c.prob ||
			v.ValidSamples != 3 || !v.Ranked() {
			t.Errorf("%s at %v: %+v, want %s", c.claim, c.prob, v, c.want)
		}
		if len(v.TopCandidates) != TopCandidates || v.TopCandidates[1] != (Candidate{Model: "b", Score: 3, Probability: 0.1}) {
			t.Errorf("candidates = %+v", v.TopCandidates)
		}
	}
	// gpt-6-astra and gpt-6.1-sol are one model to the fingerprint.
	if v := Judge(" GPT-6.1-SOL ", []Ranked{{Model: "gpt-6-astra", Probability: p(0.9)}}, 3); v.Decision != DecisionMatched {
		t.Errorf("equivalent model: %s", v.Decision)
	}
}

// TestJudgeInsufficient: an uncalibrated ranking judges nothing and its
// candidates carry no probability; no ranking is no verdict.
func TestJudgeInsufficient(t *testing.T) {
	v := Judge("a", []Ranked{{Model: "b", Score: 2}, {Model: "a", Score: 1}}, 2)
	if v.Decision != DecisionInsufficient || v.ProbabilityStatus != ProbabilityUncalibrated || v.TopModel != "b" || v.TopProbability != 0 ||
		v.ValidSamples != 2 || len(v.TopCandidates) != 2 || v.TopCandidates[1].Probability != 0 {
		t.Fatalf("verdict = %+v", v)
	}
	if v := Judge("a", nil, 0); v.Ranked() || v.Decision != DecisionInsufficient {
		t.Fatalf("no ranking = %+v", v)
	}
}

func TestEquivalent(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"gpt-6-astra", "gpt-6.1-sol", true},
		{"GPT-6.1-SOL", " gpt-6-astra", true},
		{"gpt-6-astra", "gpt-6-astra", true},
		{"gpt-6-astra", "gpt-6.1-terra", false},
		{"gpt-6.1-sol", "gpt-6-sol", false},
	} {
		if got := Equivalent(c.a, c.b); got != c.want {
			t.Errorf("Equivalent(%q, %q) = %v", c.a, c.b, got)
		}
	}
	// The rules compare names only: equivalence is for verdicts.
	if SameModel("gpt-6-astra", "gpt-6.1-sol") {
		t.Error("SameModel follows the equivalence")
	}
}

func TestNewAttempt(t *testing.T) {
	a := NewAttempt(Answer{Text: "1, 2", FinishReason: "stop", OutputTokens: 9}, nil, 1500*time.Millisecond)
	if a.Text != "1, 2" || a.TextBytes != 4 || a.FinishReason != "stop" || a.OutputTokens != 9 || a.Error != "" || a.Outcome != OutcomeOK || a.ElapsedMS != 1500 {
		t.Fatalf("attempt = %+v", a)
	}
	a = NewAttempt(Answer{FinishReason: "length"}, &ProbeError{StatusCode: 200, Code: "incomplete_answer", Message: "cut"}, time.Second)
	if a.Status != 200 || a.ErrorCode != "incomplete_answer" || a.Error != "cut" || a.FinishReason != "length" || a.Outcome != OutcomeError {
		t.Fatalf("failed attempt = %+v", a)
	}
	if a = NewAttempt(Answer{}, errors.New("probe: gone"), 0); a.Error != "probe: gone" || a.ErrorCode != "" {
		t.Fatalf("plain error = %+v", a)
	}
	long := strings.Repeat("é", MaxStoredText) // 2 bytes each
	if a = NewAttempt(Answer{Text: long}, nil, 0); len(a.Text) != MaxStoredText || a.TextBytes != 2*MaxStoredText || !utf8.ValidString(a.Text) {
		t.Fatalf("clipped to %d of %d", len(a.Text), a.TextBytes)
	}
	if got := Clip("aé", 2); got != "a" {
		t.Fatalf("Clip = %q", got)
	}
}

// TestClassify: how a probe failed, as the history shows it.
func TestClassify(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{nil, OutcomeOK},
		{&ProbeError{Code: CodeTimeout}, OutcomeTimeout},
		{&ProbeError{StatusCode: 408}, OutcomeTimeout},
		{fmt.Errorf("probe: %w", context.DeadlineExceeded), OutcomeTimeout},
		{&ProbeError{StatusCode: 529, Code: "overloaded_error"}, OutcomeOverloaded},
		{&ProbeError{StatusCode: 200, Code: "server_is_overloaded"}, OutcomeOverloaded},
		{&ProbeError{StatusCode: 429, Code: "x"}, OutcomeOverloaded},
		{&ProbeError{StatusCode: 503}, OutcomeOverloaded},
		{&ProbeError{StatusCode: 200, Code: "invalid_answer"}, OutcomeError},
		{&ProbeError{StatusCode: 400, Code: "invalid_request"}, OutcomeError},
		{errors.New("probe: gone"), OutcomeError},
	} {
		if got := Classify(c.err); got != c.want {
			t.Errorf("Classify(%v) = %s, want %s", c.err, got, c.want)
		}
	}
}

func TestFailures(t *testing.T) {
	sample := func(a Attempt) Sample { return Sample{Attempts: []Attempt{a}} }
	got := Failures([]Sample{
		sample(Attempt{Outcome: OutcomeOverloaded}), sample(Attempt{Outcome: OutcomeOK}), sample(Attempt{Outcome: OutcomeTimeout}),
		sample(Attempt{Outcome: OutcomeTimeout}), sample(Attempt{Outcome: OutcomeError, Error: "probe: gone"}),
		sample(Attempt{Outcome: OutcomeError, Status: 400, ErrorCode: "bad", Error: "second"}), {},
	})
	if want := "2 timed out, 1 overloaded, 2 failed: probe: gone"; got != want {
		t.Fatalf("Failures = %q, want %q", got, want)
	}
	if got := Failures([]Sample{sample(Attempt{Outcome: OutcomeOK})}); got != "" {
		t.Fatalf("no failure = %q", got)
	}
}
