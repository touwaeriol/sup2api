// Package verifier is the pluggable part of model verification: a Verifier
// sends its own prompts to an account through a ProbeFunc, all at once and
// each once, and tells which model most probably answered. The Registry
// holds the verifiers the plugin offers; the first is Ikale's digital
// fingerprint (package ikale).
package verifier

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
)

// TopCandidates is how many candidates a verdict keeps.
const TopCandidates = 3

// Threshold is the calibrated probability the top candidate needs for the
// verdict to judge the claim, matched or mismatched: the 75% of the Ikale
// site, below which it says the confidence is too low.
const Threshold = 0.75

// Decisions of a verdict.
const (
	DecisionMatched    = "matched"
	DecisionMismatched = "mismatched"
	// DecisionLowConfidence: a calibrated ranking whose top candidate has
	// less than Threshold. It judges nothing.
	DecisionLowConfidence = "low_confidence"
	// DecisionInsufficient: a ranking without a calibrated probability
	// (too few valid answers). It judges nothing either.
	DecisionInsufficient = "insufficient"
)

// Probability statuses of a verdict.
const (
	// ProbabilityCalibrated: TopProbability is the calibrated probability
	// of the top candidate (the Ikale site's confidence).
	ProbabilityCalibrated = "reference_calibrated"
	// ProbabilityUncalibrated: the answers were too few for a calibrated
	// probability; the candidates are in ranking order and carry none.
	ProbabilityUncalibrated = "uncalibrated"
)

// Answer is what a probe got back. FinishReason and the token counts are
// kept for the history; they may be empty.
type Answer struct {
	Text         string
	FinishReason string
	InputTokens  int64
	OutputTokens int64
}

// ProbeFunc sends one prompt to the account on the claimed model and
// returns its answer. A failed exchange is an error; one the upstream
// answered with a failure is a *ProbeError. The Answer may carry the finish
// reason and tokens of a failed probe too. A probe is sent once: a failure
// is the outcome of its sample, never retried.
type ProbeFunc func(ctx context.Context, prompt string) (Answer, error)

// Candidate is one model of a verdict's ranking.
type Candidate struct {
	Model       string  `json:"model"`
	Probability float64 `json:"probability"`
	Score       float64 `json:"score"`
}

// Verdict is the outcome of one verification.
type Verdict struct {
	// Decision is one of the Decision constants.
	Decision          string
	TopModel          string
	TopProbability    float64
	ProbabilityStatus string
	TopCandidates     []Candidate
	// ValidSamples is how many answers the ranking used.
	ValidSamples int
	// ReferenceVersion names the reference data the answers were scored
	// with (Ikale: its built_at).
	ReferenceVersion string
	// Trace is what the verification sent and got, for the history.
	Trace Trace
	// Message explains a partial outcome (the probes that failed), or is
	// empty.
	Message string
}

// Ranked reports whether the verdict has a ranking.
func (v Verdict) Ranked() bool { return len(v.TopCandidates) > 0 }

// Verifier is one way of verifying a model.
type Verifier interface {
	// ID is the stable id stored in the configuration and the results.
	ID() string
	Name() manifest.LocalizedText
	// Models are the models the verifier can recognize (may be empty
	// until its reference data is loaded).
	Models() []string
	// Verify sends the verifier's prompts through probe, all at once and
	// each once, and judges the answers against claimedModel (Judge). An
	// error means the answers gave no ranking (none valid); the verdict
	// then still carries ReferenceVersion, the Trace and the Message.
	Verify(ctx context.Context, claimedModel string, probe ProbeFunc) (Verdict, error)
}

// ErrUnknown is returned for a verifier id that is not registered.
var ErrUnknown = errors.New("unknown verifier")

// Registry holds the verifiers by id, in registration order.
type Registry struct {
	mu    sync.RWMutex
	order []string
	byID  map[string]Verifier
}

// NewRegistry returns a registry holding vs.
func NewRegistry(vs ...Verifier) *Registry {
	r := &Registry{byID: map[string]Verifier{}}
	for _, v := range vs {
		r.Register(v)
	}
	return r
}

// Register adds v, replacing a verifier with the same id.
func (r *Registry) Register(v Verifier) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.byID[v.ID()]; !ok {
		r.order = append(r.order, v.ID())
	}
	r.byID[v.ID()] = v
}

// Get returns the verifier id, or ErrUnknown.
func (r *Registry) Get(id string) (Verifier, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if v, ok := r.byID[id]; ok {
		return v, nil
	}
	return nil, fmt.Errorf("%w %q", ErrUnknown, id)
}

// Has reports whether id is registered.
func (r *Registry) Has(id string) bool {
	_, err := r.Get(id)
	return err == nil
}

// List returns the verifiers in registration order.
func (r *Registry) List() []Verifier {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Verifier, 0, len(r.order))
	for _, id := range r.order {
		out = append(out, r.byID[id])
	}
	return out
}

// NormalizeModel is the form model names are compared in.
func NormalizeModel(m string) string { return strings.ToLower(strings.TrimSpace(m)) }

// SameModel reports whether two model names are the same model.
func SameModel(a, b string) bool { return NormalizeModel(a) == NormalizeModel(b) }

// equivalentModels are groups of models the fingerprint cannot tell apart
// (Ikale says so of gpt-6-astra and gpt-6.1-sol): a verdict naming one of a
// group matches a claim of another. Names are in NormalizeModel form.
var equivalentModels = [][]string{
	{"gpt-6-astra", "gpt-6.1-sol"},
}

// Equivalent reports whether a verdict of model a matches a claim of model
// b: the same model, or two of one group of equivalentModels.
func Equivalent(a, b string) bool {
	a, b = NormalizeModel(a), NormalizeModel(b)
	return a == b || slices.ContainsFunc(equivalentModels, func(g []string) bool {
		return slices.Contains(g, a) && slices.Contains(g, b)
	})
}

// Ranked is one candidate of a ranking, best first.
type Ranked struct {
	Model string
	Score float64
	// Probability is the calibrated probability, nil when the ranking is
	// not calibrated.
	Probability *float64
}

// Judge is the verdict on claimedModel of a ranking (best first; empty:
// none) made of validSamples answers. A calibrated ranking judges when its
// top candidate has at least Threshold: matched when that candidate is
// Equivalent to the claim, else mismatched; below Threshold it is
// low_confidence. An uncalibrated one is insufficient. The verdict keeps
// the first TopCandidates candidates, with no probability when
// uncalibrated.
func Judge(claimedModel string, ranking []Ranked, validSamples int) Verdict {
	v := Verdict{Decision: DecisionInsufficient, ProbabilityStatus: ProbabilityUncalibrated, ValidSamples: validSamples}
	if len(ranking) == 0 {
		return v
	}
	for _, r := range ranking[:min(TopCandidates, len(ranking))] {
		c := Candidate{Model: r.Model, Score: r.Score}
		if r.Probability != nil {
			c.Probability = *r.Probability
		}
		v.TopCandidates = append(v.TopCandidates, c)
	}
	top := v.TopCandidates[0]
	v.TopModel = top.Model
	if ranking[0].Probability == nil {
		for i := range v.TopCandidates {
			v.TopCandidates[i].Probability = 0
		}
		return v
	}
	v.ProbabilityStatus, v.TopProbability = ProbabilityCalibrated, top.Probability
	switch {
	case top.Probability < Threshold:
		v.Decision = DecisionLowConfidence
	case Equivalent(top.Model, claimedModel):
		v.Decision = DecisionMatched
	default:
		v.Decision = DecisionMismatched
	}
	return v
}
