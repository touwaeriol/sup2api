package modelcheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"

	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/model"
	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/rules"
	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/verifier"
	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/verifier/ikale"
)

// syncTasks registers JobManual (Enqueue only runs registered tasks) and
// registers or removes JobPeriodic as the configuration's schedule says.
func (p *Plugin) syncTasks(ctx context.Context, cfg rules.Config) error {
	t := p.tasks()
	errs := []error{t.Upsert(ctx, pluginsdk.Task{ID: JobManual, Timeout: taskTimeout})}
	periodic := pluginsdk.Task{ID: JobPeriodic, Timeout: taskTimeout}
	switch {
	case !cfg.Enabled || cfg.ScheduleMode == rules.ScheduleOff:
		if err := t.Delete(ctx, JobPeriodic); err != nil && !isAbsent(err) {
			errs = append(errs, err)
		}
		return errors.Join(errs...)
	case cfg.ScheduleMode == rules.ScheduleEvery:
		every, err := cfg.EveryDuration()
		if err != nil {
			return errors.Join(append(errs, err)...)
		}
		periodic.Every = every
	default:
		periodic.Cron = cfg.Cron
	}
	errs = append(errs, t.Upsert(ctx, periodic))
	return errors.Join(errs...)
}

// isAbsent is the error of deleting a task that is not there, or of a host
// without runtime tasks.
func isAbsent(err error) bool {
	c := status.Code(err)
	return c == codes.NotFound || c == codes.Unimplemented
}

// batchKey is the UniqueKey of every JobManual run: a run verifies every
// pair in the running state, also those marked while it goes on (it looks
// for them every pollInterval), so one run covers whatever is marked.
const batchKey = "batch"

// pollInterval is how often a run looks for pairs newly marked running
// (a manual re-check, the periodic batch) while its verifications go on.
const pollInterval = 3 * time.Second

// runWindow is how long before its deadline a run stops starting new
// verifications so in-flight work finishes cleanly before taskTimeout and
// remaining running pairs hand off via ContinueAfter (any verification queued
// behind an active same-account probe also exits early via runEnding).
const runWindow = (1+ikale.MaxRetries)*probeTimeoutMax + time.Minute + probeStoreMargin

// enqueue marks the pairs running and queues the JobManual run that
// verifies them; if it cannot be queued they are put in the error state.
// It returns how many were queued.
func (p *Plugin) enqueue(ctx context.Context, s store, pairs []pair) (int, error) {
	if len(pairs) == 0 {
		return 0, nil
	}
	if err := s.markRunning(ctx, pairs); err != nil {
		return 0, err
	}
	err := p.tasks().Enqueue(ctx, JobManual, struct{}{}, pluginsdk.UniqueKey(batchKey))
	if err == nil {
		return len(pairs), nil
	}
	if serr := s.setErrors(ctx, pairs, "could not be queued: "+status.Convert(err).Message()); serr != nil {
		p.log.Warn("modelcheck: record a queueing failure failed", "error", serr.Error())
	}
	return 0, err
}

// runPeriodic queues a verification of every target.
func (p *Plugin) runPeriodic(ctx context.Context, _ pluginsdk.JobRun) (pluginsdk.JobResult, error) {
	s, err := p.store(ctx)
	if err != nil {
		return pluginsdk.JobResult{}, err
	}
	cfg, err := s.loadConfig(ctx)
	if err != nil {
		return pluginsdk.JobResult{}, err
	}
	if !cfg.Config.Enabled {
		return pluginsdk.JobResult{Message: "verification is disabled"}, nil
	}
	cat, err := p.catalog(ctx)
	if err != nil {
		return pluginsdk.JobResult{}, err
	}
	var pairs []pair
	for _, e := range plan(cfg.Config, cat) {
		pairs = append(pairs, e.probePairs()...)
	}
	n, err := p.enqueue(ctx, s, pairs)
	if err != nil {
		return pluginsdk.JobResult{}, err
	}
	return pluginsdk.JobResult{Count: n, Message: fmt.Sprintf("queued %d verification(s)", n)}, nil
}

// runManual verifies every pair in the running state: different accounts run
// concurrently while probes targeting the same account_id are serialized so
// at most one upstream probe is in flight per account at any moment; the run's
// arguments are ignored (a 0.1.0 run names one pair, which is running too).
// While verifications go on it looks for newly marked pairs every
// pollInterval; it ends once none is in flight and none is left. runWindow
// before its deadline it stops starting verifications and, once those in
// flight are done, continues in a new run. A verdict that cannot be stored
// leaves its pair running and fails the run once the rest is done, so the
// retry verifies only what is left.
func (p *Plugin) runManual(ctx context.Context, _ pluginsdk.JobRun) (pluginsdk.JobResult, error) {
	s, err := p.store(ctx)
	if err != nil {
		return pluginsdk.JobResult{}, err
	}
	t := &tally{failed: map[pairKey]error{}}
	f := newFlight()
	defer f.wait()
	stopAt := stopTime(ctx)
	tick := time.NewTicker(p.pollEvery)
	defer tick.Stop()
	// skip refuses the pairs in flight and those that ended after since:
	// a read begun before one ended may still see it running.
	skip := func(since uint64) func(pairKey) bool {
		return func(k pairKey) bool { return t.failedOn(k) || f.busy(k, since) }
	}
	for {
		switch stopping := ctx.Err() != nil || due(stopAt); {
		case !stopping:
			b, err := p.nextBatch(ctx, s, skip(f.mark()))
			if b != nil {
				for _, k := range b.keys {
					f.start(k, func() { p.verifyOne(ctx, stopAt, b, k, t) })
				}
				continue // look again at once: nothing new is the usual answer
			}
			if f.idle() {
				return t.result(), errors.Join(err, t.err())
			}
			if err != nil {
				p.log.Warn("modelcheck: read the running pairs failed; trying again", "error", err.Error())
			}
		case !f.idle():
		case ctx.Err() != nil:
			return t.result(), ctx.Err()
		default:
			// Stopped near the deadline: what is left goes to a new run.
			b, err := p.nextBatch(ctx, s, skip(f.mark()))
			res := t.result()
			if b != nil {
				res.ContinueAfter = time.Second
				return res, nil
			}
			return res, errors.Join(err, t.err())
		}
		select {
		case <-ctx.Done():
			f.wait()
		case <-tick.C:
		case <-f.done:
		}
	}
}

// stopTime is when a run stops starting verifications (zero: never).
func stopTime(ctx context.Context) time.Time {
	d, ok := ctx.Deadline()
	if !ok {
		return time.Time{}
	}
	return d.Add(-runWindow)
}

// runEnding reports a run whose end cuts what it is doing: its context is
// done, or its probes are already bounded by its deadline (probeTimeout).
func runEnding(ctx context.Context) bool {
	d, ok := ctx.Deadline()
	return ctx.Err() != nil || ok && time.Until(d) <= probeStoreMargin+5*time.Second
}

func due(stopAt time.Time) bool { return !stopAt.IsZero() && !time.Now().Before(stopAt) }

// flight is the verifications a run has in flight, by pair, and when each
// ended: ends are numbered in order (seq), so that a read of the running
// pairs can tell the pairs that ended after it began (mark, busy).
type flight struct {
	mu    sync.Mutex
	wg    sync.WaitGroup
	keys  map[pairKey]bool
	ended map[pairKey]uint64
	seq   uint64
	// done gets a value (without blocking) whenever a verification ends.
	done chan struct{}
}

func newFlight() *flight {
	return &flight{keys: map[pairKey]bool{}, ended: map[pairKey]uint64{}, done: make(chan struct{}, 1)}
}

// start runs fn for k on its own goroutine.
func (f *flight) start(k pairKey, fn func()) {
	f.mu.Lock()
	f.keys[k] = true
	f.mu.Unlock()
	f.wg.Go(func() {
		defer f.end(k)
		fn()
	})
}

func (f *flight) end(k pairKey) {
	f.mu.Lock()
	delete(f.keys, k)
	f.seq++
	f.ended[k] = f.seq
	f.mu.Unlock()
	select {
	case f.done <- struct{}{}:
	default:
	}
}

// mark is the number of the last end, taken before reading the running
// pairs: a pair that ended by then has its verdict stored (a verification
// stores it before it ends), so the read sees it.
func (f *flight) mark() uint64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.seq
}

// busy reports whether k is in flight or ended after mark since; a pair that
// ended before is free to start again (marked running anew: a recheck).
func (f *flight) busy(k pairKey, since uint64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.keys[k] || f.ended[k] > since
}

func (f *flight) idle() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.keys) == 0
}

func (f *flight) wait() { f.wg.Wait() }

// batch is the pairs a run found running at once, with the configuration
// and the account directory read for them; its pairs start at once, so the
// directory is fresh (an account disabled since it was queued is skipped).
type batch struct {
	s    store
	cfg  rules.Config
	cat  *catalog
	keys []pairKey
}

// nextBatch reads the running pairs but those skip refuses; nil when none.
func (p *Plugin) nextBatch(ctx context.Context, s store, skip func(pairKey) bool) (*batch, error) {
	keys, err := s.running(ctx)
	if err != nil {
		return nil, err
	}
	if p.afterRunningRead != nil {
		p.afterRunningRead()
	}
	if keys = slices.DeleteFunc(keys, skip); len(keys) == 0 {
		return nil, nil
	}
	cfg, err := s.loadConfig(ctx)
	if err != nil {
		return nil, err
	}
	cat, err := p.catalog(ctx)
	if err != nil {
		return nil, err
	}
	return &batch{s: s, cfg: cfg.Config, cat: cat, keys: keys}, nil
}

// verifyOne verifies pair k of the batch and counts it.
func (p *Plugin) verifyOne(ctx context.Context, stopAt time.Time, b *batch, k pairKey, t *tally) {
	state, err := p.verifyPairAt(ctx, stopAt, b, k)
	if err != nil {
		p.log.Warn("modelcheck: store a verification failed", "account_id", k.AccountID, "model", k.Model, "error", err.Error())
	}
	t.add(k, state, err)
}

// tally is what a run did.
type tally struct {
	mu      sync.Mutex
	done    counts
	skipped int
	cut     int
	failed  map[pairKey]error
}

func (t *tally) add(k pairKey, state string, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case err != nil:
		t.failed[k] = err
	case state == stateSkipped:
		t.skipped++
	case state == stateCut:
		t.cut++
	default:
		t.done.add(state)
	}
}

func (t *tally) failedOn(k pairKey) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, ok := t.failed[k]
	return ok
}

func (t *tally) result() pluginsdk.JobResult {
	t.mu.Lock()
	defer t.mu.Unlock()
	c := t.done
	msg := fmt.Sprintf("verified %d: %d matched, %d mismatched, %d low confidence, %d insufficient, %d error",
		c.Total, c.Matched, c.Mismatched, c.LowConfidence, c.Insufficient, c.Error)
	if t.skipped > 0 {
		msg += fmt.Sprintf("; skipped %d of accounts whose status is not verified", t.skipped)
	}
	if t.cut > 0 {
		msg += fmt.Sprintf("; %d cut by the run's end, verified again next", t.cut)
	}
	return pluginsdk.JobResult{Count: c.Total, Message: msg}
}

// err is the failure of the run: verdicts it could not store.
func (t *tally) err() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	errs := make([]error, 0, len(t.failed))
	for k, err := range t.failed {
		errs = append(errs, fmt.Errorf("account %d %s: %w", k.AccountID, k.Model, err))
	}
	return errors.Join(errs...)
}

// stateSkipped is what verifyPair returns for a pair of an account whose
// status is not verified (it stores it as an error); stateCut for a
// verification the run's end cut, left running for the next run.
const (
	stateSkipped = "skipped"
	stateCut     = "cut"
)

// verifyPair verifies one (account, model) of the batch now, stores the
// verdict and then reconciles the account's automatic state. An account
// whose status the configuration no longer verifies (it changed since the
// pair was queued) is not probed: the pair is put in the error state and
// stateSkipped returned. It returns the state stored; an error means
// nothing was stored.
func (p *Plugin) verifyPair(ctx context.Context, b *batch, k pairKey) (string, error) {
	return p.verifyPairAt(ctx, time.Time{}, b, k)
}

func (p *Plugin) verifyPairAt(ctx context.Context, stopAt time.Time, b *batch, k pairKey) (string, error) {
	acct := b.cat.byID[k.AccountID]
	if acct != nil && !b.cfg.Verifies(acct.GetStatus()) {
		return stateSkipped, b.s.setError(ctx, k, "skipped: the account is "+acct.GetStatus())
	}
	var target rules.Target
	if acct != nil {
		target = b.cfg.Target(ruleAccount(acct))
	}
	mt, ok := target.Find(k.Model)
	if !ok {
		// The configuration or the account changed since it was queued.
		return model.StateError, b.s.setError(ctx, k, "no longer verified by the configuration")
	}
	done := p.verifyAt(ctx, stopAt, mt, k.AccountID)
	// The verdict is stored even when the run's context ends meanwhile.
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if done.cut || (done.result.State == model.StateError && runEnding(ctx)) {
		// Cut by the run's end, not failed: its probes go into the history
		// and the pair stays running, verified again by the next run.
		if done.run != nil {
			if err := b.s.saveRun(wctx, *done.run); err != nil {
				p.log.Warn("modelcheck: store the verification's history failed", "account_id", k.AccountID, "model", k.Model, "error", err.Error())
			}
		}
		return stateCut, nil
	}
	if err := b.s.saveResult(wctx, done.result); err != nil {
		return "", err
	}
	if done.run != nil {
		if err := b.s.saveRun(wctx, *done.run); err != nil {
			p.log.Warn("modelcheck: store the verification's history failed", "account_id", k.AccountID, "model", k.Model, "error", err.Error())
		}
	}
	p.reconcile(wctx, b.s, b.cfg, acct, target)
	p.publish(wctx)
	return done.result.State, nil
}

// verification is what verify found: the result row, the run of the history
// (none when the verifier did not run) and the trace of the probes sent.
type verification struct {
	result model.Result
	run    *model.Run
	trace  *verifier.Trace
	cut    bool
}

// runSummary is the verdict of a run of the history (model.Run.Summary).
type runSummary struct {
	Verifier          string               `json:"verifier"`
	Protocol          string               `json:"protocol"`
	TopModel          string               `json:"top_model"`
	TopProbability    float64              `json:"top_probability"`
	ProbabilityStatus string               `json:"probability_status"`
	TopCandidates     []verifier.Candidate `json:"top_candidates"`
	ValidSamples      int                  `json:"valid_samples"`
	Message           string               `json:"message"`
}

// accountGate serializes verifications and probes targeting one account_id so
// at most one ProbeAccountModel call is in flight per account while different
// accounts run concurrently.
type accountGate struct {
	sem  chan struct{}
	refs int
}

func (p *Plugin) acquireAccount(ctx context.Context, accountID int64) (func(), error) {
	p.gateMu.Lock()
	g := p.gates[accountID]
	if g == nil {
		g = &accountGate{sem: make(chan struct{}, 1)}
		p.gates[accountID] = g
	}
	g.refs++
	p.gateMu.Unlock()

	releaseRef := func() {
		p.gateMu.Lock()
		g.refs--
		if g.refs == 0 {
			delete(p.gates, accountID)
		}
		p.gateMu.Unlock()
	}

	select {
	case g.sem <- struct{}{}:
		return func() {
			<-g.sem
			releaseRef()
		}, nil
	case <-ctx.Done():
		releaseRef()
		return nil, ctx.Err()
	}
}

// verify runs the verifier of mt on the account. Verifications targeting the
// same accountID are serialized per account (and probes within one Verify call
// are also gated) so at most one upstream ProbeAccountModel request is ever in
// flight per account. The result keeps the columns of the rounds of 0.3.0–0.3.3
// as one round: rounds_planned 1, rounds_completed 1 when the answers were
// ranked; the votes columns stay 0 (nothing reads them).
func (p *Plugin) verify(ctx context.Context, mt rules.ModelTarget, accountID int64) verification {
	return p.verifyAt(ctx, time.Time{}, mt, accountID)
}

func (p *Plugin) verifyAt(ctx context.Context, stopAt time.Time, mt rules.ModelTarget, accountID int64) verification {
	now := p.now().UTC()
	r := model.Result{AccountID: accountID, Model: mt.Model, Verifier: mt.Verifier, State: model.StateError, CheckedAt: &now}
	v, err := p.verifiers.Get(mt.Verifier)
	if err != nil {
		r.Message = err.Error()
		return verification{result: r}
	}
	releaseAcct, err := p.acquireAccount(ctx, accountID)
	if err != nil {
		r.Message = err.Error()
		return verification{result: r}
	}
	defer releaseAcct()
	if due(stopAt) || runEnding(ctx) {
		r.Message = context.DeadlineExceeded.Error()
		return verification{result: r, cut: true}
	}
	checkedAt := p.now().UTC()
	r.CheckedAt = &checkedAt

	probeGate := make(chan struct{}, 1)
	var protocol string
	probe := func(ctx context.Context, prompt string) (verifier.Answer, error) {
		select {
		case probeGate <- struct{}{}:
		case <-ctx.Done():
			return verifier.Answer{}, ctx.Err()
		}
		defer func() { <-probeGate }()

		resp, err := pluginsdk.ProbeAccountModel(ctx, p.host, probeRequest(accountID, mt.Model, prompt, probeTimeout(ctx, time.Now())))
		if err != nil {
			return verifier.Answer{}, probeCallError(err)
		}
		if resp.GetProtocol() != "" {
			protocol = resp.GetProtocol()
		}
		ans := answerOf(resp)
		if !resp.GetOk() {
			return ans, &verifier.ProbeError{StatusCode: int(resp.GetStatusCode()), Code: resp.GetErrorCode(), Message: resp.GetErrorMessage()}
		}
		return ans, nil
	}
	verdict, err := v.Verify(ctx, mt.Model, probe)
	r.Protocol = protocol
	r.TopModel, r.TopProbability, r.ProbabilityStatus = verdict.TopModel, verdict.TopProbability, verdict.ProbabilityStatus
	r.ValidSamples, r.Message, r.RoundsPlanned = verdict.ValidSamples, verdict.Message, 1
	if verdict.Ranked() {
		r.RoundsCompleted = 1
	}
	r.ReferenceBuiltAt = verdict.ReferenceVersion
	if err != nil {
		r.Message = err.Error()
	} else {
		r.State = verdict.Decision
	}
	candidates := verdict.TopCandidates
	if candidates == nil {
		candidates = []verifier.Candidate{}
	}
	r.TopCandidates, _ = json.Marshal(candidates)
	if len(verdict.Trace.Samples) == 0 {
		return verification{result: r}
	}
	summary, _ := json.Marshal(runSummary{
		Verifier: r.Verifier, Protocol: r.Protocol, TopModel: r.TopModel, TopProbability: r.TopProbability,
		ProbabilityStatus: r.ProbabilityStatus, TopCandidates: candidates, ValidSamples: r.ValidSamples, Message: r.Message,
	})
	// The rounds column keeps its list form (one trace; a run of 0.3.0–0.3.3
	// has one per round).
	trace := verdict.Trace
	rounds, _ := json.Marshal([]verifier.Trace{trace})
	return verification{result: r, trace: &trace, run: &model.Run{AccountID: accountID, Model: mt.Model, State: r.State,
		ReferenceBuiltAt: r.ReferenceBuiltAt, Summary: summary, Rounds: rounds, CheckedAt: now}}
}

// probeCallError is a ProbeAccountModel call that failed: one past its
// deadline is a timeout (verifier.Classify).
func probeCallError(err error) error {
	msg := status.Convert(err).Message()
	if status.Code(err) == codes.DeadlineExceeded {
		return &verifier.ProbeError{Code: verifier.CodeTimeout, Message: msg}
	}
	return fmt.Errorf("probe: %s", msg)
}

const (
	// probeTimeoutMax is how long one probe may take at most (the user's
	// 3 minutes; the core allows 15). An answer that would not stop is cut
	// there and recorded as timed out.
	probeTimeoutMax = 3 * time.Minute
	// probeStoreMargin is the time a probe leaves before the run's
	// deadline, to store the verdict.
	probeStoreMargin = 30 * time.Second
)

// probeTimeout is the time limit of a probe sent with ctx at now:
// probeTimeoutMax, no later than probeStoreMargin before the run's
// deadline.
func probeTimeout(ctx context.Context, now time.Time) time.Duration {
	d := probeTimeoutMax
	if end, ok := ctx.Deadline(); ok {
		d = min(d, end.Add(-probeStoreMargin).Sub(now))
	}
	return d
}

// probeRequest is the probe of one challenge within timeout, in whole
// seconds, at least one (0 would take the core's default).
func probeRequest(accountID int64, model, prompt string, timeout time.Duration) *pluginv1.ProbeAccountModelRequest {
	secs := max(int64((timeout+time.Second-1)/time.Second), 1)
	return &pluginv1.ProbeAccountModelRequest{AccountId: accountID, Model: model, Prompt: prompt, TimeoutSeconds: secs}
}

// answerOf is the answer of a probe, kept in the history: its text, how it
// ended and its usage. The core fails an answer that did not end normally
// with incomplete_answer and a probe past its timeout with probe_timeout;
// their partial text is kept too.
func answerOf(resp *pluginv1.ProbeAccountModelResponse) verifier.Answer {
	return verifier.Answer{Text: resp.GetText(), FinishReason: resp.GetFinishReason(),
		InputTokens: resp.GetInputTokens(), OutputTokens: resp.GetOutputTokens()}
}

// mismatchReason is the reason of the automatic disable for mismatched
// result r: the model detected and its calibrated probability, or the
// partial valid-sample count when uncalibrated.
func mismatchReason(r model.Result) string {
	if r.ProbabilityStatus == verifier.ProbabilityUncalibrated {
		return fmt.Sprintf("fingerprint mismatch on %s (detected as %s on %d/%d partial samples)",
			r.Model, r.TopModel, r.ValidSamples, ikale.Challenges)
	}
	return fmt.Sprintf("fingerprint mismatch on %s (detected as %s, %.1f%%)", r.Model, r.TopModel, r.TopProbability*100)
}

// reconcile disables the account when one of its targets does not match
// (auto_disable_on_mismatch), and lifts the plugin's own disable once every
// target matches. An insufficient or low_confidence verdict does neither.
func (p *Plugin) reconcile(ctx context.Context, s store, cfg rules.Config, acct *pluginv1.InspectableAccount, target rules.Target) {
	results, err := s.results(ctx, []int64{acct.GetId()})
	if err != nil {
		p.log.Warn("modelcheck: read the account's results failed", "account_id", acct.GetId(), "error", err.Error())
		return
	}
	var mismatched []model.Result
	matched := 0
	for _, mt := range target.Models {
		r, ok := results[pairKey{acct.GetId(), mt.Model}]
		switch {
		case !ok:
		case r.State == model.StateMismatched:
			mismatched = append(mismatched, r)
		case r.State == model.StateMatched:
			matched++
		}
	}
	req := &pluginv1.SetInspectedAccountAutoStateRequest{AccountId: acct.GetId()}
	switch {
	case len(mismatched) > 0 && cfg.AutoDisableOnMismatch:
		slices.SortFunc(mismatched, func(a, b model.Result) int { return strings.Compare(a.Model, b.Model) })
		r := mismatched[0]
		req.Action = pluginv1.AccountAutomaticState_ACTION_DISABLE
		req.Reason = mismatchReason(r)
	case len(mismatched) == 0 && matched == len(target.Models):
		req.Action = pluginv1.AccountAutomaticState_ACTION_CLEAR
	default:
		return
	}
	if _, err := pluginsdk.SetInspectedAccountAutoState(ctx, p.host, req); err != nil {
		p.log.Warn("modelcheck: set the account's automatic state failed", "account_id", acct.GetId(), "action", req.Action.String(), "error", err.Error())
	}
}
