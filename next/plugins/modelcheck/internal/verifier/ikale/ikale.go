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

// Challenges is how many challenges one verification sends, all at once;
// three valid answers give a calibrated ranking.
const Challenges = 3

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
	models []string
	data   func() (*Data, error)
}

// New returns the verifier on the built-in reference data. The detector is
// decoded on first use, once.
func New() *Verifier {
	models, err := ParseBundleModels(bytes.NewReader(refdata.Bundle))
	if err != nil {
		panic("ikale: the built-in reference data: " + err.Error())
	}
	return newVerifier(models, LoadBuiltIn)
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

// Verify sends Challenges challenges at once, each once, and judges the
// answers (verifier.Judge). With fewer than Challenges valid answers the
// verdict is the uncalibrated ranking and its Message says why the others
// failed; with none, or no ranking, it is an error.
func (v *Verifier) Verify(ctx context.Context, claimedModel string, probe verifier.ProbeFunc) (verifier.Verdict, error) {
	data, err := v.data()
	if err != nil {
		return verifier.Verdict{}, err
	}
	generated, err := lmfpd.GenerateChallenges(Challenges)
	if err != nil {
		return verifier.Verdict{ReferenceVersion: data.BuiltAt}, err
	}
	trace, outputs := send(ctx, data.Analyzer, generated, probe)
	verdict, err := judge(claimedModel, data.Analyzer, trace, outputs)
	verdict.ReferenceVersion = data.BuiltAt
	return verdict, err
}

// send probes every challenge at once and records each probe; an answer is
// checked by the detector alone (diagnose). outputs holds the answers, an
// empty text for a failed probe.
func send(ctx context.Context, analyzer Analyzer, generated []lmfpd.Challenge, probe verifier.ProbeFunc) (verifier.Trace, []lmfpd.Output) {
	trace := verifier.Trace{Samples: make([]verifier.Sample, len(generated))}
	outputs := make([]lmfpd.Output, len(generated))
	var wg sync.WaitGroup
	for i, g := range generated {
		outputs[i].ExpectedCount = g.ExpectedCount
		wg.Go(func() {
			start := time.Now()
			ans, err := probe(ctx, g.Prompt)
			att := verifier.NewAttempt(ans, err, time.Since(start))
			if err == nil {
				outputs[i].Text = ans.Text
				if att.Diagnostic = diagnose(analyzer, outputs[i]); att.Diagnostic == nil || !att.Diagnostic.Accepted {
					att.Outcome = verifier.OutcomeInvalid
				}
			}
			trace.Samples[i] = verifier.Sample{ExpectedCount: g.ExpectedCount, Attempts: []verifier.Attempt{att}}
		})
	}
	wg.Wait()
	return trace, outputs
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
