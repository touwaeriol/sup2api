// Package ikale is the Ikale digital fingerprint verifier (Dubias, the
// lmfpd Go SDK): a verification asks the account for three lists of
// numbers, all at once, and the reference detector tells which of the models
// in its bank picks numbers that way. The reference data is built into the plugin (package
// refdata), one fixed version per plugin version.
package ikale

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"

	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/verifier"
	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/verifier/ikale/refdata"
)

// ID is the verifier id.
const ID = "ikale"

// Challenges is how many challenges one verification sends at once; three
// valid answers give a calibrated ranking.
const Challenges = 3

// MaxRetries is how many replenishment waves a verification sends at most
// for challenge slots that did not yet get a valid answer.
const MaxRetries = 3

// defaultRetryDelay spaces a replenishment wave after an overloaded or 5xx
// attempt; zero in unit tests.
const defaultRetryDelay = 2 * time.Second

// minRetryMargin is the time left before ctx's deadline below which no new
// replenishment wave is started (matches the host run's store margin).
const minRetryMargin = 35 * time.Second

// Analyzer scores the answers of a verification (*lmfpd.Detector).
type Analyzer interface {
	Analyze(outputs []lmfpd.Output, strict bool) (*lmfpd.Analysis, error)
}

// Data is the loaded reference data.
type Data struct {
	Analyzer Analyzer
	BuiltAt  string
}

// LoadFunc loads the reference data.
type LoadFunc func() (*Data, error)

// Verifier is the Ikale fingerprint verifier.
type Verifier struct {
	models     []string
	data       func() (*Data, error)
	retryDelay time.Duration
}

// New returns the verifier on the built-in reference data. The detector is
// decoded on first use, once.
func New() *Verifier {
	models, err := ParseBundleModels(bytes.NewReader(refdata.Bundle))
	if err != nil {
		panic("ikale: the built-in reference data: " + err.Error())
	}
	v := newVerifier(models, LoadBuiltIn)
	v.retryDelay = defaultRetryDelay
	return v
}

func newVerifier(models []string, load LoadFunc) *Verifier {
	return &Verifier{models: models, data: sync.OnceValues(load)}
}

// LoadBuiltIn decodes the reference data built into the plugin.
func LoadBuiltIn() (*Data, error) {
	det, err := lmfpd.LoadBundle(refdata.Bundle, refdata.Detector)
	if err != nil {
		return nil, fmt.Errorf("ikale: the built-in reference data: %w", err)
	}
	return &Data{Analyzer: det, BuiltAt: det.BuiltAt()}, nil
}

func (v *Verifier) ID() string { return ID }

func (v *Verifier) Name() manifest.LocalizedText {
	return manifest.LocalizedText{"en": "Ikale Fingerprint (Dubias)", "zh": "Ikale 数字指纹（Dubias）"}
}

// Models are the models of the built-in reference bank.
func (v *Verifier) Models() []string { return slices.Clone(v.models) }

// Verify sends Challenges challenges serially, replenishes missing slots with
// fresh challenges up to MaxRetries times, and judges the answers
// (verifier.Judge). Three valid answers judge with calibrated confidence; fewer
// than three after retries judge by the top-ranked model as a partial match and
// say why the others failed; none valid is an error.
func (v *Verifier) Verify(ctx context.Context, claimedModel string, probe verifier.ProbeFunc) (verifier.Verdict, error) {
	data, err := v.data()
	if err != nil {
		return verifier.Verdict{}, err
	}
	generated, err := generateChallenges(Challenges)
	if err != nil {
		return verifier.Verdict{ReferenceVersion: data.BuiltAt}, err
	}
	trace, outputs := v.send(ctx, data.Analyzer, generated, probe)
	verdict, err := judge(claimedModel, data.Analyzer, trace, outputs)
	verdict.ReferenceVersion = data.BuiltAt
	return verdict, err
}

// slot tracks one of the Challenges positions across the initial send and
// up to MaxRetries replenishments.
type slot struct {
	output    lmfpd.Output
	sample    verifier.Sample
	ok        bool
	retryable bool
	backoff   bool
}

func (s *slot) probeOne(ctx context.Context, analyzer Analyzer, ch lmfpd.Challenge, probe verifier.ProbeFunc) {
	start := time.Now()
	ans, err := probe(ctx, ch.Prompt)
	att := verifier.NewAttempt(ans, err, time.Since(start))
	out := lmfpd.Output{ExpectedCount: ch.ExpectedCount}
	s.ok, s.retryable, s.backoff = false, false, false
	if err == nil {
		out.Text = ans.Text
		att.Diagnostic = diagnose(analyzer, out)
		if att.Diagnostic != nil && att.Diagnostic.Accepted {
			s.ok = true
		} else {
			att.Outcome = verifier.OutcomeInvalid
			s.retryable = true
		}
	} else {
		s.retryable = verifier.Retryable(err)
		s.backoff = att.Outcome == verifier.OutcomeOverloaded || att.Status >= 500
	}
	s.output = out
	s.sample.ExpectedCount = ch.ExpectedCount
	s.sample.Attempts = append(s.sample.Attempts, att)
}

// send probes every challenge serially so a single account never experiences
// concurrent probe bursts, then replenishes slots that did not yet produce a
// valid answer (and did not fail permanently) with fresh challenges up to
// MaxRetries waves.
func (v *Verifier) send(ctx context.Context, analyzer Analyzer, generated []lmfpd.Challenge, probe verifier.ProbeFunc) (verifier.Trace, []lmfpd.Output) {
	slots := make([]slot, len(generated))
	for i, ch := range generated {
		slots[i].probeOne(ctx, analyzer, ch, probe)
		if ctx.Err() == context.Canceled {
			break
		}
	}

	for retry := 1; retry <= MaxRetries && canRetry(ctx); retry++ {
		var pending []int
		needBackoff := false
		for i := range slots {
			if !slots[i].ok && slots[i].retryable {
				pending = append(pending, i)
				needBackoff = needBackoff || slots[i].backoff
			}
		}
		if len(pending) == 0 {
			break
		}
		if needBackoff && v.retryDelay > 0 && !sleepCtx(ctx, v.retryDelay*time.Duration(retry)) {
			break
		}
		if !canRetry(ctx) {
			break
		}
		fresh, err := generateChallenges(len(pending))
		if err != nil {
			break
		}
		for j, idx := range pending {
			if !canRetry(ctx) {
				break
			}
			slots[idx].probeOne(ctx, analyzer, fresh[j], probe)
		}
	}

	trace := verifier.Trace{Samples: make([]verifier.Sample, len(slots))}
	outputs := make([]lmfpd.Output, len(slots))
	for i := range slots {
		trace.Samples[i] = slots[i].sample
		outputs[i] = slots[i].output
	}
	return trace, outputs
}

func canRetry(ctx context.Context) bool {
	if ctx.Err() != nil {
		return false
	}
	if d, ok := ctx.Deadline(); ok && time.Until(d) <= minRetryMargin {
		return false
	}
	return true
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// judge analyzes the answers of trace and judges claimedModel on them. The
// verdict carries the trace either way.
func judge(claimedModel string, analyzer Analyzer, trace verifier.Trace, outputs []lmfpd.Output) (verifier.Verdict, error) {
	failures := verifier.Failures(trace.Samples)
	fail := func(err error) (verifier.Verdict, error) {
		v := verifier.Verdict{Trace: trace, Message: err.Error()}
		return v, err
	}
	if !slices.ContainsFunc(outputs, func(o lmfpd.Output) bool { return o.Text != "" }) {
		return fail(fmt.Errorf("no answer of %d: %s", len(outputs), failures))
	}
	a, err := analyzer.Analyze(outputs, false)
	if err != nil {
		return fail(err)
	}
	trace.Analysis = a.Decision
	for _, d := range a.Diagnostics {
		if d.Index >= 0 && d.Index < len(trace.Samples) {
			trace.Samples[d.Index].Diagnostic = diagnostic(d)
		}
	}
	ranking, valid, err := Ranking(a)
	trace.ValidSamples = valid
	if err == nil && valid == 0 {
		err = errors.New("no valid answer")
	}
	if err != nil {
		if failures != "" {
			err = fmt.Errorf("%w (%s)", err, failures)
		}
		return fail(err)
	}
	v := verifier.Judge(claimedModel, ranking, valid)
	v.Trace = trace
	if valid < len(outputs) {
		v.Message = fmt.Sprintf("%d/%d valid answers: %s", valid, len(outputs), failures)
	}
	return v, nil
}

// diagnose is how the detector reads one answer alone: whether it accepts
// it as a sample (lmfpd's threshold, which the SDK does not export). nil
// when the detector cannot read it.
func diagnose(analyzer Analyzer, o lmfpd.Output) *verifier.Diagnostic {
	a, err := analyzer.Analyze([]lmfpd.Output{o}, false)
	if err != nil || len(a.Diagnostics) == 0 {
		return nil
	}
	return diagnostic(a.Diagnostics[0])
}

func diagnostic(d lmfpd.Diagnostic) *verifier.Diagnostic {
	return &verifier.Diagnostic{ParsedNumbers: d.ParsedNumbers, MinimumNumbers: d.MinimumNumbers, Accepted: d.Accepted,
		RawOutOfRangeCount: d.RawOutOfRangeCount}
}

// Ranking is the ranking of an analysis and how many answers it used, or
// why there is no ranking.
func Ranking(a *lmfpd.Analysis) ([]verifier.Ranked, int, error) {
	if len(a.Results) == 0 {
		reason := a.Evidence.Reason
		if reason == "" {
			reason = a.Decision
		}
		return nil, 0, fmt.Errorf("not ranked (%s): %s", a.Decision, reason)
	}
	out := make([]verifier.Ranked, len(a.Results))
	for i, r := range a.Results {
		out[i] = verifier.Ranked{Model: r.Model, Score: r.Score, Probability: r.Probability}
	}
	return out, a.UsedOutputs, nil
}

// ParseBundleModels returns the model ids listed in a bundle.json.
func ParseBundleModels(r io.Reader) ([]string, error) {
	var b struct {
		Models []struct {
			ID string `json:"id"`
		} `json:"models"`
	}
	if err := json.NewDecoder(r).Decode(&b); err != nil {
		return nil, fmt.Errorf("bundle.json: %w", err)
	}
	out := make([]string, 0, len(b.Models))
	for _, m := range b.Models {
		if m.ID != "" {
			out = append(out, m.ID)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("bundle.json lists no model")
	}
	return out, nil
}
