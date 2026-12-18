package verifier

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// MaxStoredText bounds the text of one answer kept in the history (64 KiB):
// a normal answer is a few KiB, one that would not stop may run to the
// core's limit; the start shows what went wrong.
const MaxStoredText = 64 << 10

// Trace is what one verification sent and got, kept in the history (the
// runs' rounds column holds it as a one-element list; before 0.3.4 a run
// had one per round).
type Trace struct {
	Samples []Sample `json:"samples"`
	// Analysis is the verifier's word on the answers (Ikale: the SDK's
	// decision, scored, partial, unscorable or not_model), empty when they
	// were not analyzed.
	Analysis     string `json:"analysis,omitempty"`
	ValidSamples int    `json:"valid_samples"`
}

// Sample is one challenge and its probe (Attempts has one element; before
// 0.3.4 a challenge could be sent again).
type Sample struct {
	ExpectedCount int       `json:"expected_count"`
	Attempts      []Attempt `json:"attempts"`
	// Diagnostic is how the analysis of all the answers read this one.
	Diagnostic *Diagnostic `json:"diagnostic,omitempty"`
}

// Diagnostic is how the detector read one answer (lmfpd.Diagnostic).
type Diagnostic struct {
	ParsedNumbers      int  `json:"parsed_numbers"`
	MinimumNumbers     int  `json:"minimum_numbers"`
	Accepted           bool `json:"accepted"`
	RawOutOfRangeCount int  `json:"raw_out_of_range_count"`
}

// Outcomes of a probe (Attempt.Outcome).
const (
	// OutcomeOK: an answer the detector accepts.
	OutcomeOK = "ok"
	// OutcomeInvalid: an answer the detector does not accept (too few
	// numbers).
	OutcomeInvalid = "invalid"
	// OutcomeTimeout: the probe ran past its time limit.
	OutcomeTimeout = "timeout"
	// OutcomeOverloaded: the upstream was busy (529, 503, 429, overloaded
	// or rate limit codes).
	OutcomeOverloaded = "overloaded"
	// OutcomeError: any other failure.
	OutcomeError = "error"
)

// Attempt is one probe of a challenge.
type Attempt struct {
	// Outcome is one of the Outcome constants.
	Outcome string `json:"outcome"`
	// ElapsedMS is how long the probe took, in milliseconds.
	ElapsedMS int64 `json:"elapsed_ms"`
	// Status, ErrorCode and Error describe a failed probe.
	Status       int    `json:"status,omitempty"`
	ErrorCode    string `json:"error_code,omitempty"`
	Error        string `json:"error,omitempty"`
	FinishReason string `json:"finish_reason,omitempty"`
	InputTokens  int64  `json:"input_tokens,omitempty"`
	OutputTokens int64  `json:"output_tokens,omitempty"`
	// Text is the answer, cut to MaxStoredText; TextBytes is its length.
	Text      string `json:"text"`
	TextBytes int    `json:"text_bytes"`
	// Diagnostic is how the detector read this answer alone (none for a
	// failed probe).
	Diagnostic *Diagnostic `json:"diagnostic,omitempty"`
}

// NewAttempt records a probe's outcome: OutcomeOK for an answer (the
// verifier marks it OutcomeInvalid when the detector refuses it), else how
// it failed (Classify).
func NewAttempt(a Answer, err error, elapsed time.Duration) Attempt {
	out := Attempt{Outcome: Classify(err), ElapsedMS: elapsed.Milliseconds(), FinishReason: a.FinishReason,
		InputTokens: a.InputTokens, OutputTokens: a.OutputTokens, Text: Clip(a.Text, MaxStoredText), TextBytes: len(a.Text)}
	var pe *ProbeError
	switch {
	case errors.As(err, &pe):
		out.Status, out.ErrorCode, out.Error = pe.StatusCode, pe.Code, pe.Message
	case err != nil:
		out.Error = err.Error()
	}
	return out
}

// ProbeError is a probe the upstream answered with a failure (a
// ProbeAccountModel answer with ok false).
type ProbeError struct {
	// StatusCode is the upstream HTTP status, 0 when nothing came back.
	StatusCode int
	Code       string
	Message    string
}

func (e *ProbeError) Error() string {
	return fmt.Sprintf("probe failed (HTTP %d %s): %s", e.StatusCode, e.Code, e.Message)
}

// CodeTimeout is the error code of a probe past its time limit (the core's
// probe contract).
const CodeTimeout = "probe_timeout"

// overloadedCodes are the error codes of a busy upstream.
var overloadedCodes = []string{
	"server_is_overloaded", // OpenAI, in the answer stream after a 200
	"overloaded_error",     // Anthropic (HTTP 529)
	"overloaded",
	"rate_limit_exceeded",
	"rate_limit_error",
}

// Classify is the outcome of a probe that returned err: OutcomeOK without
// one, OutcomeTimeout past the time limit, OutcomeOverloaded for a busy
// upstream, else OutcomeError.
func Classify(err error) string {
	if err == nil {
		return OutcomeOK
	}
	var pe *ProbeError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return OutcomeTimeout
	case !errors.As(err, &pe):
		return OutcomeError
	case pe.Code == CodeTimeout || pe.StatusCode == http.StatusRequestTimeout:
		return OutcomeTimeout
	case slices.Contains(overloadedCodes, pe.Code), pe.StatusCode == http.StatusTooManyRequests,
		pe.StatusCode == http.StatusServiceUnavailable, pe.StatusCode == 529:
		return OutcomeOverloaded
	}
	return OutcomeError
}

// failureOrder is the order Failures lists the outcomes in, with their
// words.
var failureOrder = []struct{ outcome, word string }{
	{OutcomeTimeout, "timed out"},
	{OutcomeOverloaded, "overloaded"},
	{OutcomeInvalid, "invalid answer"},
	{OutcomeError, "failed"},
}

// Failures says why the samples that did not give a valid answer failed:
// "2 timed out, 1 overloaded"; an error names the first such failure
// ("1 failed: probe failed (HTTP 400 ...): ..."). Empty when none failed.
func Failures(samples []Sample) string {
	count := map[string]int{}
	var firstError string
	for _, s := range samples {
		if len(s.Attempts) == 0 {
			continue
		}
		a := s.Attempts[len(s.Attempts)-1]
		count[a.Outcome]++
		if a.Outcome == OutcomeError && firstError == "" {
			firstError = attemptError(a)
		}
	}
	var parts []string
	for _, f := range failureOrder {
		if n := count[f.outcome]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, f.word))
		}
	}
	out := strings.Join(parts, ", ")
	if firstError != "" {
		out += ": " + firstError
	}
	return out
}

// attemptError is the error of a failed attempt in one line.
func attemptError(a Attempt) string {
	if a.Status == 0 && a.ErrorCode == "" {
		return a.Error
	}
	return (&ProbeError{StatusCode: a.Status, Code: a.ErrorCode, Message: a.Error}).Error()
}

// Clip cuts s to at most n bytes, on a rune boundary.
func Clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
