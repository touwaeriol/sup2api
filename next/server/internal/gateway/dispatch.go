package gateway

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/observation"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/execfetch"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
)

type attemptKind int

const (
	attemptDone      attemptKind = iota // response delivered (or stream ended)
	attemptFailover                     // try another account
	attemptReturn                       // send the error to the client
	attemptCanceled                     // client went away
	attemptRecovered                    // credentials renewed after a 401: try the same account again (recovery.go)
)

type attemptResult struct {
	kind attemptKind
	err  *gwError
}

// dispatch schedules accounts and forwards the request, failing over up to
// max_attempts times. Once bytes reached the client it never fails over.
func (c *call) dispatch(ctx context.Context) {
	all, err := c.g.d.Accounts.Candidates(ctx, c.principal.Group.ID, c.routeKeys)
	if err != nil {
		c.fail(fromCore(core.ErrUnavailable.WithCause(err), errTypeInternal))
		return
	}
	if len(all) == 0 && c.endpointUnserved(ctx) {
		c.fail(errEndpointNotServed)
		return
	}
	eligible, verdict := c.eligibleAccounts(all)
	// Every account offered is closed to the request by its configuration
	// (protocol binding: a 404 like the one above; model list: a plain 503),
	// before anything is checked, bound or converted for the request.
	if e := c.notServed(ctx, verdict); e != nil {
		c.fail(e)
		return
	}
	if e := c.preparePool(ctx, ctx, eligible, core.RequestSession); e != nil {
		c.fail(e)
		return
	}
	excluded := map[int64]bool{}
	var last *gwError
	var lastAccount int64
	attempts := 0
	defer func() {
		c.rec.Attempts = attempts
	}()
	for attempts < c.attemptLimit() {
		ref, release, busy, gwe := c.pickAttempt(ctx, excluded)
		if gwe != nil {
			c.fail(gwe)
			return
		}
		if ref == nil {
			if c.leaveRetry(ctx, attempts, excluded) {
				continue
			}
			c.endFailurePolicy("no_eligible_account")
			if ctx.Err() != nil {
				// The client left, say while queueing for an account.
				last = canceledErr()
			} else if last == nil {
				last = c.noAccountErr(busy)
			}
			break
		}
		defer release()
		if c.g.d.Limiter != nil {
			admitted, err := c.admitRate(ref)
			if err != nil {
				release()
				c.fail(c.admissionFailed(ctx, ref, err))
				c.finishSticky(ctx, 0, false)
				return
			}
			if !admitted {
				release()
				last = c.notAdmitted(ctx, ref, last, excluded)
				continue
			}
		}
		c.accountPicked(ref.ID)
		// The account is chosen: plugins that decide per account (e.g. one
		// exempt from a check another is not) see it before anything is sent
		// to it, on every attempt (CONTRACTS §85).
		if e := c.runAttemptHooks(ctx, ref); e != nil {
			release()
			c.fail(e)
			c.finishSticky(ctx, 0, false)
			return
		}
		attempts++
		c.rec.Attempts = attempts
		stickyAttempt := c.stickyAttempt(ref.ID)
		c.startObservationAttempt(ref)
		c.beginFailureAttempt(ref)
		begun := c.g.now()
		c.rec.ErrorMessage = "" // each attempt states its own failure (noteAttempt)
		res := func() attemptResult { defer release(); return c.attemptRecovering(c.slotCtx, ref, attempts-1) }()
		c.noteAttempt(ref.ID, res.err, begun)
		res = c.planFailure(ctx, ref, res, attempts, excluded)
		c.observeAttemptResult(ref, res)
		lastAccount = ref.ID
		if res.kind != attemptDone {
			c.releaseAccountHold(ctx)
		}
		switch res.kind {
		case attemptDone:
			c.countTokens(ctx, ref.ID)
			c.finishSticky(ctx, ref.ID, c.rec.Success)
			if c.rec.Success {
				c.g.d.Accounts.TouchLastUsed(context.WithoutCancel(ctx), ref.ID)
			}
			return
		case attemptCanceled:
			c.fail(res.err)
			c.finishSticky(ctx, ref.ID, false)
			return
		case attemptReturn:
			c.fail(res.err)
			c.finishSticky(ctx, ref.ID, false)
			return
		case attemptFailover:
			last = res.err
			if c.failOver(ctx, ref, res, excluded, stickyAttempt) {
				c.fail(last)
				c.finishSticky(ctx, ref.ID, false)
				return
			}
		}
	}
	if last == nil || (last.RecordType != errTypeUpstream && last.RecordType != errTypeInvalidRequest && last.RecordType != errTypeModelAvailability &&
		last.RecordType != errTypeClientCanceled && last.Status != http.StatusTooManyRequests && last.Code != codeConverterFailed) {
		// Only upstream answers (and requests no upstream protocol can
		// express, or a plugin's converter failed on) are worth relaying, and
		// a client that left is recorded as such; plugin or account problems
		// surface as "no available account".
		last = fromCore(core.ErrNoAvailableAccount, errTypeNoAccount)
	}
	if lastAccount != 0 && c.rec.AccountID == nil {
		id := lastAccount
		c.rec.AccountID = &id
	}
	c.fail(last)
	c.finishSticky(ctx, 0, false)
}

// endpointUnserved reports that no account of the group serves the endpoint,
// now or after any cooldown: a 404 rather than an overload the client retries.
func (c *call) endpointUnserved(ctx context.Context) bool {
	has, err := c.g.d.Accounts.GroupHasType(ctx, c.principal.Group.ID, c.routeKeys)
	return err == nil && !has
}

// noAccountErr is the answer when pick found no account and no attempt has
// failed yet.
func (c *call) noAccountErr(busy bool) *gwError {
	switch {
	case busy:
		return fromCore(core.ErrRateLimited.WithMessage("all accounts are busy or rate limited, please retry later"), errTypeNoAccount)
	case c.pickRefusal != nil && c.sched.eligible == 0:
		return c.pickRefusal
	case c.unsupportedConversion() != nil:
		// Every candidate was of a type the request does not convert to,
		// or refused by its loss policy (§88).
		return c.unsupportedConversion()
	default:
		return fromCore(core.ErrNoAvailableAccount, errTypeNoAccount)
	}
}

// admissionFailed ends a request whose admission to ref could not be decided
// (HTTP and a WebSocket handshake alike): that is no refusal, and another
// account would ask the same store.
func (c *call) admissionFailed(ctx context.Context, ref *core.AccountRef, err error) *gwError {
	c.unclaimBinding(ctx, ref.ID)
	c.endFailurePolicy("no_eligible_account")
	if c.sticky != nil && c.failureState.same == nil {
		c.sticky.hit = 0
	}
	return fromCore(core.ErrUnavailable.WithMessage("account limits unavailable").WithCause(err), errTypeInternal)
}

// notAdmitted moves the request off ref, picked but then refused by its
// limits (HTTP and a WebSocket handshake alike), and is what the request
// answers when no other account serves it: the failure of its latest attempt,
// last, as when the precheck leaves ref out (exhausted), or a 429 when it has
// attempted none. A retry on ref leaves as its failure policy says
// (leaveRetry). A refusal by the session's bound account is one more way for
// it to have no room: under a stick rule the next pick ends the request
// (stickySession.refused).
func (c *call) notAdmitted(ctx context.Context, ref *core.AccountRef, last *gwError, excluded map[int64]bool) *gwError {
	excluded[ref.ID] = true
	c.skipAccount(ref.ID, core.SchedRateLimited, "")
	if c.failureState.same != nil {
		return last
	}
	c.unclaimBinding(ctx, ref.ID)
	if s := c.sticky; s != nil {
		s.refused = s.hit == ref.ID && s.rule.OnFailure == onFailureStick
		s.hit = 0
	}
	if last != nil {
		return last
	}
	return fromCore(core.ErrRateLimited.WithMessage("all accounts are busy or rate limited, please retry later"), errTypeNoAccount)
}

// failOver moves the request off ref after a failed attempt (HTTP and a
// WebSocket handshake alike). With a failure policy, planFailure has done
// so already (or kept ref for a retry). Without one ref is excluded, and the
// session's sticky binding to ref and its session slot there are released,
// unless the sticky rule that put the session on ref keeps it there on
// failure ("stick": protect the upstream cache): stick is true and the
// caller ends the request. stickyAttempt says the attempt was the binding's.
// A refusal of the transport bridge's own (gwError.LocalTransport: its
// connection limits full) keeps the binding: this request moves on, the
// session's next one goes back to its account (CONTRACTS §157.9).
func (c *call) failOver(ctx context.Context, ref *core.AccountRef, res attemptResult, excluded map[int64]bool, stickyAttempt bool) (stick bool) {
	c.skipAccount(ref.ID, core.SchedAttemptFailed, attemptFailureDetail(res.err))
	if c.failurePolicy != nil {
		return false
	}
	excluded[ref.ID] = true
	if stickyAttempt && c.sticky.rule.OnFailure == onFailureStick {
		return true
	}
	if res.err != nil && res.err.LocalTransport {
		c.releaseSession(ctx, ref)
		return false
	}
	if err := c.releaseBinding(ctx, ref.ID); err != nil {
		slog.WarnContext(ctx, "gateway: release sticky binding", "err", err)
	}
	c.releaseSession(ctx, ref)
	return false
}

// sessionIdentity is the request's session for the limiter's session caps
// (CONTRACTS §71): the sticky session key when a rule matched, else a new
// session of the request alone (as new-api does), which own names from the
// request ID: RequestSession, or ConnectionSession for a WebSocket.
func (c *call) sessionIdentity(own func(requestID string) string) string {
	if c.sticky != nil {
		return c.sticky.key
	}
	return own(c.rid)
}

// pick chooses the next account: the sticky binding first (when usable),
// then by priority, higher first, and within a priority by route grade,
// native first (CONVERT-MATRIX §5.2), with weighted random order inside a
// (priority, grade) tier (CONTRACTS §18), over the priority/weight the
// scheduler.rank plugins left for this request (CONTRACTS §24). Accounts
// whose rate-limit window is exhausted are skipped, and a converting route
// converts the request only when one of its accounts comes up (usable). It
// returns busy when candidates exist but none could be used right now.
func (c *call) pick(ctx context.Context, cands []core.AccountRef, excluded map[int64]bool) (*core.AccountRef, func(), bool, *gwError) {
	var boundCleared int64
	if s := c.sticky; s != nil && !s.tried {
		var boundExhausted map[int64]bool
		if s.bound != 0 && !excluded[s.bound] {
			if i := slices.IndexFunc(cands, func(r core.AccountRef) bool { return r.ID == s.bound }); i >= 0 {
				boundExhausted = c.exhausted(ctx, cands[i:i+1], excluded)
			}
		}
		wasExhausted := boundExhausted[s.bound]
		if ref, release := c.tryStickyBinding(ctx, cands, excluded, boundExhausted); ref != nil {
			if c.confirmPick(ctx, ref, release, excluded) {
				s.hit = ref.ID
				return ref, release, false, nil
			}
			if ctx.Err() == nil {
				c.dropBinding(ctx, s)
			}
		}
		if wasExhausted && !boundExhausted[s.bound] {
			boundCleared = s.bound
		}
	}
	// The client left, say while queueing for its bound account.
	if ctx.Err() != nil {
		return nil, nil, false, nil
	}
	// CONTRACTS §18.1: a stick rule does not leave a bound account that has no
	// room, it answers 429; nor does a request that queued for its bound
	// account and could not get in, whatever the rule.
	if c.sticky != nil && c.sticky.refused {
		return nil, nil, true, nil
	}
	if c.needFullPool(excluded) {
		var gwe *gwError
		cands, gwe = c.expandPool(ctx)
		if gwe != nil {
			return nil, nil, false, gwe
		}
	}
	exhausted := c.exhausted(ctx, cands, excluded)
	if boundCleared != 0 {
		delete(exhausted, boundCleared)
	}
	if ref, release := c.preferredAccount(ctx, cands, excluded, exhausted); ref != nil {
		if c.confirmPick(ctx, ref, release, excluded) {
			return c.finishPick(ctx, ref, release, cands, excluded)
		}
		if ctx.Err() != nil {
			return nil, nil, false, nil
		}
	}
	// Plugins may rewrite the priority/weight of the candidates for this
	// request (CONTRACTS §24); everything below still gates them. A plugin's
	// weight 0 takes the account out of this request for good: the ranking is
	// computed once and reused by failover, so a zeroed account is not tried
	// when its tier's weighted accounts failed, are rate-limited or busy, the
	// request moves on to the next tier (§24.3). A plugin that
	// wants a tier it zeroed entirely split evenly gives each account 1.
	over := c.rankOverrides(ctx, cands)
	c.readBalance(ctx, cands)
	pool := make([]core.AccountRef, 0, len(cands))
	var limited []core.AccountRef
	for i := range cands {
		if excluded[cands[i].ID] {
			continue
		}
		if !c.routed(&cands[i]) {
			c.skipAccount(cands[i].ID, core.SchedConversionRefused, "")
			continue
		}
		ref := cands[i]
		if o, ok := over[ref.ID]; ok {
			if o.weight == 0 {
				c.skipAccount(ref.ID, core.SchedRankExcluded, "")
				continue
			}
			ref.Priority, ref.Weight = o.priority, o.weight
		}
		if exhausted[ref.ID] {
			c.skipAccount(ref.ID, core.SchedRateLimited, "")
			limited = append(limited, ref)
			continue
		}
		pool = append(pool, ref)
	}
	queued := c.queuedAccounts(ctx)
	pool = c.orderPick(pool, queued)
	ref, release := c.take(ctx, pool, excluded)
	if ref == nil && len(limited) > 0 && ctx.Err() == nil {
		// One of them may be under its limits again: only what is at them now
		// is busy.
		again := c.orderPick(c.underLimits(ctx, limited), queued)
		ref, release = c.take(ctx, again, excluded)
		pool = append(pool, again...)
	}
	if ref != nil {
		return c.finishPick(ctx, ref, release, cands, excluded)
	}
	if ctx.Err() != nil {
		return nil, nil, false, nil
	}
	// Busy only when an account that could serve the request is full, queued
	// for or rate limited, not when every one was refused for its conversion
	// or live availability.
	usable := func(r core.AccountRef) bool { return !excluded[r.ID] && c.usable(ctx, &r) }
	pool = slices.DeleteFunc(pool, func(r core.AccountRef) bool { return !usable(r) })
	if len(pool) == 0 {
		return nil, nil, slices.ContainsFunc(limited, usable), nil
	}
	if ref := c.queueTarget(ctx, pool); ref != nil {
		claim := c.accountClaim(ref)
		claim.MaxWaiting = c.gw.QueueFallbackMaxWaiting
		if release, _, w := c.waitForAccount(ctx, ref, claim, c.gw.queueFallbackWait()); w == waitGranted {
			return c.finishPick(ctx, ref, release, cands, excluded)
		}
	}
	return nil, nil, true, nil
}

// orderPick orders pool as orderPool does, the accounts others queue for
// last: admission lets the request in only where those queueing cannot use
// the room, say held back by their model's cap.
func (c *call) orderPick(pool []core.AccountRef, queued map[int64]int) []core.AccountRef {
	var last []core.AccountRef
	if len(queued) > 0 {
		waitedFor := func(r core.AccountRef) bool { return queued[r.ID] > 0 }
		last = slices.DeleteFunc(slices.Clone(pool), func(r core.AccountRef) bool { return !waitedFor(r) })
		pool = slices.DeleteFunc(pool, waitedFor)
	}
	c.orderPool(pool)
	c.orderPool(last)
	pool = append(pool, last...)
	if c.balance != nil && len(pool) > 0 {
		c.balance.recorded = true // later orderings of the request do not record
	}
	return pool
}

// take takes the first account of pool, in order, that has room and passes any
// live availability confirmation; nil when none has.
func (c *call) take(ctx context.Context, pool []core.AccountRef, excluded map[int64]bool) (*core.AccountRef, func()) {
	ref, release, skipped := c.tryAccounts(ctx, pool, pool, excluded, c.g.d.Slots.InUseMany)
	if ref == nil && len(skipped) > 0 && ctx.Err() == nil {
		// One of them may have just got room: only what is full now is busy.
		ref, release, _ = c.tryAccounts(ctx, skipped, pool, excluded, c.g.d.Slots.InUseNow)
	}
	return ref, release
}

// slotCounts reads the slots of kind in use of each of ids.
type slotCounts func(ctx context.Context, kind string, ids []int64) (map[int64]int, error)

// tryAccounts takes the first account of tries, in order, that has room and
// passes confirmPick. Once one was refused for concurrency it passes over those
// inUse finds full and returns them; when that cannot be read it tries every
// account. It asks for all of pool, not only what is left to try, so that
// requests picking from the same accounts ask the same question.
func (c *call) tryAccounts(ctx context.Context, tries, pool []core.AccountRef, excluded map[int64]bool, inUse slotCounts) (*core.AccountRef, func(), []core.AccountRef) {
	var skipped []core.AccountRef
	var full map[int64]bool
	asked := false
	for i := range tries {
		ref := &tries[i]
		if !c.usable(ctx, ref) {
			c.skipAccount(ref.ID, core.SchedConversionRefused, "")
			continue
		}
		if full[ref.ID] {
			c.skipAccount(ref.ID, core.SchedConcurrencyFull, "")
			skipped = append(skipped, *ref)
			continue
		}
		release, v := c.acquireAccount(ctx, ref)
		if v == core.AdmissionGranted {
			picked := *ref // not to keep the pool while the request runs
			if !c.confirmPick(ctx, &picked, release, excluded) {
				if ctx.Err() != nil {
					return nil, nil, nil
				}
				continue
			}
			return &picked, release, skipped
		}
		c.skipAccount(ref.ID, skipReason(v), "")
		if !asked && i+1 < len(tries) {
			asked = true
			full = c.fullAccounts(ctx, pool, inUse)
			skipped = make([]core.AccountRef, 0, len(full))
		}
	}
	return nil, nil, skipped
}

// fullAccounts are the accounts of pool with a slot the call's model needs at
// its cap, by inUse; none when that cannot be read.
func (c *call) fullAccounts(ctx context.Context, pool []core.AccountRef, inUse slotCounts) map[int64]bool {
	capped := map[string][]int64{}
	limits := map[string][]int{}
	for i := range pool {
		for _, s := range c.accountSlots(&pool[i]) {
			if s.Limit <= 0 {
				continue
			}
			capped[s.Kind] = append(capped[s.Kind], pool[i].ID)
			limits[s.Kind] = append(limits[s.Kind], s.Limit)
		}
	}
	full := map[int64]bool{}
	for kind, ids := range capped {
		used, err := inUse(ctx, kind, ids)
		if err != nil {
			slog.WarnContext(ctx, "gateway: read slots in use", "kind", kind, "err", err)
			return nil
		}
		for i, id := range ids {
			if used[id] < limits[kind][i] {
				continue
			}
			full[id] = true
		}
	}
	return full
}

// orderPool sorts the pool by priority, higher first, then by route grade,
// better first, each (priority, grade) tier in weighted random order over the
// weights the loads and the core balancing give it (balance.go).
func (c *call) orderPool(pool []core.AccountRef) {
	grade := func(r *core.AccountRef) convert.Grade { return c.route(r).grade }
	slices.SortStableFunc(pool, func(a, b core.AccountRef) int {
		return cmp.Or(cmp.Compare(b.Priority, a.Priority), cmp.Compare(grade(&a), grade(&b)))
	})
	for i := 0; i < len(pool); {
		j := i + 1
		for j < len(pool) && pool[j].Priority == pool[i].Priority && grade(&pool[j]) == grade(&pool[i]) {
			j++
		}
		weightedOrder(pool[i:j], c.tierWeights(pool[i:j]), c.g.randFloat)
		i = j
	}
}

// finishPick settles an account picked outside the binding: one the plugin no
// longer serves the model on is left for the next one, a session without
// one is bound to it now, and when a concurrent request of the session got
// there first this one follows that request instead.
func (c *call) finishPick(ctx context.Context, ref *core.AccountRef, release func(), cands []core.AccountRef, excluded map[int64]bool) (*core.AccountRef, func(), bool, *gwError) {
	if !c.confirmPick(ctx, ref, release, excluded) {
		return c.pick(ctx, cands, excluded)
	}
	if s := c.sticky; s != nil {
		if winner := c.claimBinding(ctx, ref.ID); winner != 0 && winner != ref.ID {
			release()
			s.bound, s.tried = winner, false
			return c.pick(ctx, cands, excluded)
		}
	}
	return ref, release, false, nil
}

// queuedAccounts are the accounts requests queue for, which a request without
// a binding tries last rather than add to their queue while other accounts
// have room. With both queues off nobody queues; a bound request, a retry on
// its account and a token count do not read them; a failed read leaves none
// out: admission has the last word.
func (c *call) queuedAccounts(ctx context.Context) map[int64]int {
	if c.tokenCounting() || c.failureState.same != nil || (c.sticky != nil && c.sticky.bound != 0) || !c.gw.queueing() {
		return nil
	}
	waiting, err := c.g.d.Queue.Waiting(ctx)
	if err != nil {
		slog.WarnContext(ctx, "gateway: read account queues", "err", err)
		return nil
	}
	return waiting
}

// tryStickyBinding honours this request's sticky binding once; the account is
// nil when there is none to honour or it does not serve now. A bound account that
// is absent from the schedulable set for this request loses the binding unless
// it is merely cooling down.
func (c *call) tryStickyBinding(ctx context.Context, cands []core.AccountRef, excluded map[int64]bool, exhausted map[int64]bool) (*core.AccountRef, func()) {
	s := c.sticky
	if s == nil || s.tried {
		return nil, nil
	}
	s.tried = true
	if s.bound == 0 || excluded[s.bound] {
		return nil, nil
	}
	var bound *core.AccountRef
	if i := slices.IndexFunc(cands, func(r core.AccountRef) bool { return r.ID == s.bound }); i >= 0 {
		bound = &cands[i]
	} else if bound = c.boundNow(ctx, s); bound == nil {
		return nil, nil
	} else {
		exhausted = c.exhausted(ctx, []core.AccountRef{*bound}, nil)
	}
	// An unusable type (request not convertible, or refused by the
	// account's loss policy) keeps the binding; an exhausted rate window
	// counts as "no free slot".
	if !c.usable(ctx, bound) {
		return nil, nil
	}
	if exhausted[bound.ID] && c.stillExhausted(ctx, bound) {
		c.skipAccount(bound.ID, core.SchedRateLimited, "")
		s.refused = s.rule.OnFailure == onFailureStick
		return nil, nil
	}
	delete(exhausted, bound.ID)
	claim := c.accountClaim(bound)
	claim.MaxWaiting = c.gw.QueueStickyMaxWaiting
	// A WebSocket turn cannot wait, nor go to another account mid-session.
	claim.IgnoreQueue = claim.IgnoreQueue || c.ep.WebSocket()
	release, v, w := c.waitForAccount(ctx, bound, claim, c.gw.queueStickyWait())
	if w == waitGranted {
		return bound, release
	}
	if w == waitUnavailable {
		c.skipAccount(bound.ID, core.SchedNotSchedulable, "")
		excluded[bound.ID] = true
		return nil, nil
	}
	c.skipAccount(bound.ID, skipReason(v), "")
	// A request that queued for its account and could not get in (the
	// queue was full, the wait ran out, the node began draining)
	// answers 429 whatever the rule: the session stays where its
	// prompt cache is (2026-12-22).
	s.refused = w.gaveUp() || s.rule.OnFailure == onFailureStick
	return nil, nil
}

// boundNow is the session's account when the request was not offered it but
// would be now, its cooldown over. Otherwise, unless it is merely cooling
// down, the account is out of the set for this request: disabled, deleted,
// unschedulable, moved, out of quota, or of a type that cannot serve this
// endpoint. The next account takes the session; only the binding keeps its
// requests from scattering, and a request that overflows does not move it.
func (c *call) boundNow(ctx context.Context, s *stickySession) *core.AccountRef {
	if cooling, err := c.g.d.Accounts.IsCoolingDown(ctx, s.bound); err != nil || cooling {
		return nil
	}
	ref, err := c.offeredNow(ctx, s.bound)
	if err != nil {
		slog.WarnContext(ctx, "gateway: read the bound account again", "account", s.bound, "err", err)
		return nil
	}
	if ref == nil {
		c.dropBinding(ctx, s)
	}
	return ref
}

// offeredNow is account id as the request would be offered it now, nil when
// it would not.
func (c *call) offeredNow(ctx context.Context, id int64) (*core.AccountRef, error) {
	refs, err := c.g.d.Accounts.Candidates(ctx, c.principal.Group.ID, c.routeKeys)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(refs, func(r core.AccountRef) bool { return r.ID == id })
	if i < 0 || !c.candidateEligible(&refs[i]) {
		return nil, nil
	}
	// The precheck of the request's accounts did not see this one; its trace
	// stays that of those. An earlier verdict of this request does not count:
	// the session may have moved here because the account came back.
	verdict := c.judgeAvailability(ctx, refs[i:i+1])[id]
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if verdict.blocked {
		return nil, nil
	}
	// The failure policy may keep a retry off it.
	allowed, err := c.policyCandidates(ctx, refs[i:i+1])
	if err != nil || len(allowed) == 0 {
		return nil, err
	}
	picked := allowed[0]
	return &picked, nil
}

// exhausted asks the limiter which candidates reached a rate limit. Limiter
// failures do not block scheduling.
func (c *call) exhausted(ctx context.Context, cands []core.AccountRef, excluded map[int64]bool) map[int64]bool {
	lim := c.g.d.Limiter
	if lim == nil || c.tokenCounting() {
		return nil
	}
	var limited []core.AccountRef
	for i := range cands {
		if cands[i].Limited() && !excluded[cands[i].ID] {
			limited = append(limited, cands[i])
		}
	}
	if len(limited) == 0 {
		return nil
	}
	out, err := lim.Exhausted(ctx, limited, c.model, c.session)
	if err != nil {
		slog.WarnContext(ctx, "gateway: read rate limits", "err", err)
		return nil
	}
	return out
}

// stillExhausted asks again, for what happened since exhausted did, whether
// ref reached a limit. When that cannot be read, admission has the last word.
func (c *call) stillExhausted(ctx context.Context, ref *core.AccountRef) bool {
	out, err := c.g.d.Limiter.ExhaustedNow(ctx, []core.AccountRef{*ref}, c.model, c.session)
	if err != nil {
		slog.WarnContext(ctx, "gateway: read rate limits", "account", ref.ID, "err", err)
	}
	return out[ref.ID]
}

// underLimits are the accounts of limited that are under their limits by now.
func (c *call) underLimits(ctx context.Context, limited []core.AccountRef) []core.AccountRef {
	out, err := c.g.d.Limiter.ExhaustedNow(ctx, limited, c.model, c.session)
	if err != nil {
		slog.WarnContext(ctx, "gateway: read rate limits", "err", err)
		return nil
	}
	return slices.DeleteFunc(slices.Clone(limited), func(r core.AccountRef) bool { return out[r.ID] })
}

// weightedDraw is an account's sort key in weightedOrder and the index the
// account comes from.
type weightedDraw struct {
	key  float64
	from int
}

// weightedOrder reorders grp by weighted random sampling without
// replacement: an account is drawn first with probability proportional to
// its weight w[i] (> 0). rnd yields [0,1).
//
// Each account gets an exponential variate of rate w[i], and the smallest of
// those is account i's with probability w[i] over the sum, at every rank, so
// one sort stands for all the draws (Efraimidis and Spirakis).
func weightedOrder(grp []core.AccountRef, w []float64, rnd func() float64) {
	if len(grp) < 2 {
		return
	}
	draws := make([]weightedDraw, len(grp))
	for i := range draws {
		// Log1p keeps the digits of a small u that 1-u would round away.
		draws[i] = weightedDraw{key: -math.Log1p(-rnd()) / w[i], from: i}
	}
	// Equal keys keep the input order.
	slices.SortFunc(draws, func(a, b weightedDraw) int {
		return cmp.Or(cmp.Compare(a.key, b.key), cmp.Compare(a.from, b.from))
	})
	// Moved in place, one cycle at a time: a second slice of these large
	// structs would be garbage on every pick.
	for i := range draws {
		first, at := grp[i], i
		for draws[at].from != i {
			next := draws[at].from
			grp[at], draws[at].from = grp[next], at
			at = next
		}
		grp[at], draws[at].from = first, at
	}
}

// tokenCounting reports a token counting request. It generates nothing, so it
// consumes nothing: no key or account concurrency, no RPM or TPM, no quota, and
// a failed count says nothing about the account, which keeps its state
// (2026-11-04). An account that is cooling or disabled still does not serve it.
// It has nothing to do with sticky sessions: the account is picked by weight,
// and no binding is read or written (resolveSticky).
func (c *call) tokenCounting() bool {
	return strings.HasSuffix(c.ep.Protocol, ".count_tokens")
}

// accountSlots are the slots a request for the call's model takes on ref:
// the account's, that of the model list holding the model (CONTRACTS §68),
// and the model's own, uncapped, which only counts it for the per-model
// breakdown of GET /accounts/:id/rate-models.
func (c *call) accountSlots(ref *core.AccountRef) []core.SlotSpec {
	out := []core.SlotSpec{{Kind: "account", Limit: ref.MaxConcurrency}}
	if l := ref.ModelLimitFor(c.model); l != nil {
		out = append(out, core.SlotSpec{Kind: core.ModelLimitSlots(l.Key()), Limit: l.MaxConcurrency})
	}
	if c.model != "" {
		out = append(out, core.SlotSpec{Kind: core.ModelSlots(c.model)})
	}
	return out
}

// accountClaim is a new claim to ref's slots. A retry on the account the
// request was just on had its turn: it does not queue behind others.
func (c *call) accountClaim(ref *core.AccountRef) core.AccountClaim {
	return core.AccountClaim{ID: c.rid + ":" + uuid.NewString(), AccountID: ref.ID, Slots: c.accountSlots(ref),
		IgnoreQueue: c.failureState.same != nil && c.failureState.same.ID == ref.ID}
}

// acquireAccount takes ref's slots unless one is full or the room belongs to
// requests queueing for it.
func (c *call) acquireAccount(ctx context.Context, ref *core.AccountRef) (func(), core.AdmissionVerdict) {
	release, adm, _ := c.admit(ctx, c.accountClaim(ref))
	return release, adm.Verdict
}

// admit asks for claim's slots and keeps the context of their lease. A claim
// whose answer failed is given up: the slots it may have taken go back.
func (c *call) admit(ctx context.Context, claim core.AccountClaim) (func(), core.Admission, error) {
	if c.tokenCounting() {
		c.slotCtx = ctx
		return func() {}, core.Admission{Verdict: core.AdmissionGranted}, nil
	}
	adm, err := c.g.d.Queue.Acquire(ctx, claim)
	if err != nil {
		slog.WarnContext(ctx, "gateway: acquire account slots", "account", claim.AccountID, "err", err)
		c.g.d.Queue.Leave(claim)
		return nil, adm, err
	}
	if adm.Verdict != core.AdmissionGranted {
		return nil, adm, nil
	}
	c.slotCtx = adm.Lease
	return adm.Release, adm, nil
}

// skipReason is the scheduling trace's reason for an account not admitted.
func skipReason(v core.AdmissionVerdict) string {
	if v == core.AdmissionQueued {
		return core.SchedQueued
	}
	return core.SchedConcurrencyFull
}

// admitRate asks the limiter to admit one request of the call's model and
// session on ref, reserving its estimated tokens where a TPM cap applies, and
// keeps the hold its tokens settle against.
func (c *call) admitRate(ref *core.AccountRef) (bool, error) {
	if c.tokenCounting() {
		return true, nil
	}
	c.releaseAccountHold(c.slotCtx)
	tokens := int64(0)
	if l := ref.ModelLimitFor(c.model); ref.TPMLimit > 0 || (l != nil && l.TPMLimit > 0) {
		tokens = c.rateTokens(c.slotCtx)
	}
	hold, ok, err := c.g.d.Limiter.Reserve(c.slotCtx, *ref, c.model, c.session, tokens)
	if ok && err == nil {
		c.accountHold, c.sessionAt = &hold, hold.At
	}
	return ok, err
}

// attempt runs one upstream attempt on account ref.
func (c *call) attempt(ctx context.Context, ref *core.AccountRef, n int) attemptResult {
	unavailable := func(msg string, err error) attemptResult {
		slog.WarnContext(ctx, "gateway: account unavailable", "account", ref.ID, "reason", msg, "err", err)
		return attemptResult{kind: attemptFailover,
			err: fromCore(core.ErrNoAvailableAccount.WithCause(err), errTypeNoAccount)}
	}
	acc, err := c.g.d.Accounts.Load(ctx, ref.ID)
	if err != nil {
		return unavailable("load account", err)
	}
	if c.failurePolicy != nil && proxyIdentity(acc.ProxyID) != proxyIdentity(ref.ProxyID) {
		return attemptResult{kind: attemptReturn, err: fromCore(core.ErrUnavailable.WithMessage("account proxy changed during selection"), errTypeInternal)}
	}
	rt := c.route(ref)
	if rt == nil || rt.binding.Client == nil {
		return unavailable("account type not enabled", errors.New(ref.PluginKey+"/"+ref.Type))
	}
	c.env = c.environment(&acc.AccountRef)
	id := acc.ID
	c.rec.AccountID = &id
	c.rec.PluginKey, c.rec.PluginVersion = rt.binding.Plugin.Key, rt.binding.Plugin.Version
	c.rec.AccountType = rt.binding.Type.ID
	c.rec.UpstreamProtocol = rt.upstream
	c.rec.UsageSemantics = rt.usage.Semantics
	if c.rec.UsageSemantics == "" {
		c.rec.UsageSemantics = "exclusive"
	}
	c.serveRoute(rt, ref)
	if rt.local {
		return c.countLocally(ctx)
	}
	// The request was converted for the route when the account was picked;
	// the body is final by then, so this only reads that result.
	upBody := c.bodyFor(ctx, rt)
	if rt.conv != nil {
		switch {
		case rt.countFallback && ref.ProtocolRules.Closed(rt.upstream):
			return c.countFallback(ctx, rt, ref, "upstream count disabled")
		case rt.countFallback && !c.convertsFor(ctx, rt, ref):
			return c.countFallback(ctx, rt, ref, "request conversion refused")
		case !c.prepareRoute(ctx, rt, ref):
			return unavailable("request conversion failed", rt.prepared.err)
		}
		upBody = rt.body
	}
	upBody, upModel, failure := c.upstreamBody(ctx, acc, ref, rt, upBody, n)
	if failure != nil {
		return *failure
	}
	if failure := c.guardAvailability(ctx, ref); failure != nil {
		return attemptResult{kind: attemptFailover, err: failure}
	}
	res := c.execute(ctx, rt, acc, upBody, upModel, n)
	if rt.countFallback && (res.kind == attemptFailover || res.kind == attemptReturn) && !c.responseWritten() {
		return c.countFallback(ctx, rt, ref, "upstream count failed")
	}
	return res
}

// countFallback answers a count_tokens request on a converted route with
// the local estimate (typeRoute.countFallback): the request did not
// convert, its losses were refused, or the upstream count failed. The
// client gets the estimate, not an error; the record names the local route.
func (c *call) countFallback(ctx context.Context, rt *typeRoute, ref *core.AccountRef, why string) attemptResult {
	slog.InfoContext(ctx, "gateway: count_tokens answered by the local estimate", "from", c.ep.Protocol, "to", rt.upstream,
		"account", ref.ID, "reason", why, "detail", c.rec.ErrorMessage)
	local := c.localFallback(rt)
	c.serveRoute(local, ref)
	c.rec.UpstreamProtocol = upstreamLocal
	return c.countLocally(ctx)
}

// responseWritten reports whether anything of the response reached the
// client's writer.
func (c *call) responseWritten() bool {
	return c.c != nil && c.c.Writer.Written()
}

// upstreamBody is body as the plugin receives it for attempt n on ref
// (design §4.5): the account's model mapping (CONTRACTS §18; billing and
// hooks saw the client model), the referenced models' mapping, stream: true
// for an upstream that only streams (§83), then the built-in override
// (claude_max_tokens, §84.1) and the account's parameter override (§84),
// which also decide the headers (param_override.go). A body the overrides
// changed gets the forced stream again.
// It returns the body and the model it goes upstream with, or the
// attempt's end.
func (c *call) upstreamBody(ctx context.Context, acc *core.Account, ref *core.AccountRef, rt *typeRoute, body []byte, n int) ([]byte, string, *attemptResult) {
	var err error
	upModel := ref.MapModel(c.model)
	if upModel != c.model {
		if rt.modelPath != "" && gjson.GetBytes(body, rt.modelPath).Exists() {
			if body, err = sjson.SetBytes(body, rt.modelPath, upModel); err != nil {
				return nil, "", &attemptResult{kind: attemptFailover, err: fromCore(core.ErrInternal.WithCause(err), errTypeInternal)}
			}
		}
		c.rec.UpstreamModel = upModel
	}
	if body, err = c.mapReferencedModels(body, ref, rt); err != nil {
		return nil, "", &attemptResult{kind: attemptFailover, err: invalidModelReference(err.Error())}
	}
	if body, err = c.forceStream(rt, body); err != nil {
		return nil, "", &attemptResult{kind: attemptFailover, err: fromCore(core.ErrInternal.WithCause(err), errTypeInternal)}
	}
	rewritten, upModel, failure := c.rewriteBody(ctx, acc, rt, body, upModel, n)
	if failure != nil {
		return nil, "", failure
	}
	if bytes.Equal(rewritten, body) {
		return body, upModel, nil
	}
	// An override may not undo the forced stream; set it again on what the
	// overrides made of the body.
	if rewritten, err = c.forceStream(rt, rewritten); err != nil {
		return nil, "", &attemptResult{kind: attemptFailover, err: fromCore(core.ErrInternal.WithCause(err), errTypeInternal)}
	}
	return rewritten, upModel, nil
}

// forceStream sets stream: true on body for an upstream that only streams
// (forcesStream); any other body is returned as it is.
func (c *call) forceStream(rt *typeRoute, body []byte) ([]byte, error) {
	if !c.forcesStream(rt) {
		return body, nil
	}
	return forceStreamPath(body, rt.streamPath)
}

// layerHeaders writes the headers of a plugin's relay onto h in the layers
// of CONTRACTS §112.4, each over the one before: the plugin's default
// headers, then operator (the operator's layers), then its authoritative
// headers, where an empty value removes the header so that it is not sent
// at all (§112.17). Names owned reports are left to the transport (nil:
// none). The transport's own headers, Host among them, never get here: the
// runtime refuses a relay naming them, so a request always goes to, and
// names, the host of its checked URL.
func layerHeaders(h http.Header, req *pluginv1.UpstreamRequest, operator func(http.Header), owned func(name string) bool) {
	for k, v := range req.GetDefaultHeaders() {
		if owned == nil || !owned(k) {
			h.Set(k, v)
		}
	}
	operator(h)
	for k, v := range req.GetHeaders() {
		switch {
		case owned != nil && owned(k):
		case v == "":
			h.Del(k)
		default:
			h.Set(k, v)
		}
	}
}

// passthroughHeaders fills in the client headers the account's passthrough
// (CONTRACTS §81), the passthrough keys of its header override (§108) and
// the matched sticky rule on a native route (§5.6; the built-in Claude Code
// rule forwards the session and sub-agent headers, suppressed when a protocol
// converter translates the request onto another protocol) forward, where h has
// none yet.
func (c *call) passthroughHeaders(ctx context.Context, h http.Header, acc *core.Account, rt *typeRoute) {
	if c.c == nil || c.c.Request == nil {
		return
	}
	var accID int64
	var rules [][]string
	if acc != nil {
		accID = acc.ID
		rules = append(rules, acc.HeaderPassthrough, acc.HeaderOverride.Passthrough())
	}
	if c.sticky != nil && (rt == nil || (!rt.cross && rt.conv == nil)) {
		rules = append(rules, c.sticky.rule.PassHeaders)
	}
	for _, r := range rules {
		for k, vs := range core.PassthroughHeaders(r, c.c.Request.Header) {
			if !c.allowPassthroughBoundHeader(ctx, rt, accID, k, vs) {
				continue
			}
			if _, set := h[k]; !set {
				h[k] = vs
			}
		}
	}
}

// upstreamRequest is the plugin's relay as it goes upstream, the body its
// bytes as they are. Headers in layers (CONTRACTS §86.5, layerHeaders):
// the plugin's default headers; the client headers passed through, which
// only fill what is unset; the account's header override (§108) and
// parameter override (§84), which may replace or remove; the plugin's
// authoritative headers, which always win (an empty one removes); then a
// Content-Type when none.
func (c *call) upstreamRequest(ctx context.Context, req *pluginv1.UpstreamRequest, target *url.URL, acc *core.Account, rt *typeRoute) (*http.Request, error) {
	method := cmp.Or(strings.ToUpper(req.GetMethod()), http.MethodPost)
	var body io.Reader
	if method != http.MethodGet && method != http.MethodHead {
		body = bytes.NewReader(req.GetBody())
	}
	r, err := http.NewRequestWithContext(ctx, method, target.String(), body)
	if err != nil {
		return nil, err
	}
	layerHeaders(r.Header, req, func(h http.Header) {
		c.passthroughHeaders(ctx, h, acc, rt)
		c.paramOverride.headers.Apply(h)
	}, nil)
	if r.Header.Get("Content-Type") == "" && body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	return r, nil
}

// send makes the request the plugin relayed for x: after Execute returned,
// or inside the plugin's call for a relay that waits (x.waited).
func (c *call) send(ctx context.Context, x *execution, req *pluginv1.UpstreamRequest) attemptResult {
	rt, acc := x.rt, x.acc
	if m := req.GetUpstreamModel(); m != "" {
		c.rec.UpstreamModel = m
	}
	target, refused := x.targetOf(ctx, req)
	if refused != nil {
		return attemptResult{kind: attemptFailover, err: refused}
	}
	client := x.egress.Client

	// The upstream request does not hang off ctx: when the client goes the
	// watcher cancels it - at once, or not at all when the answer is being
	// read to its end for billing, within the timeouts below
	// (disconnect.go). A relay that waits is kept alike; the plugin giving
	// up its call cuts the exchange as an upstream interruption, never as a
	// hang-up. Task submissions settle on their own and are never kept.
	// The cause names what cut the request (forward records it).
	uctx, ucancel := context.WithCancelCause(context.WithoutCancel(ctx))
	defer ucancel(nil)
	// The reply is converted until the attempt ends, or nobody is left to
	// read it: a timeout that cuts the exchange leaves the conversion its
	// stream, so the client's protocol still gets its error event.
	rctx, rcancel := context.WithCancelCause(context.WithoutCancel(ctx))
	defer rcancel(nil)
	c.drain = x.watchClient(ctx, func(cause error) {
		ucancel(cause)
		rcancel(cause)
	})
	defer c.drain.stop()
	defer func(outer context.Context) { c.replying = outer }(c.replying)
	c.replying = rctx
	if w := x.waited; w != nil {
		stop := context.AfterFunc(w.ctx, func() { ucancel(errExecutionAborted) })
		defer stop()
	}
	hreq, err := c.upstreamRequest(uctx, req, target, acc, rt)
	if err != nil {
		return attemptResult{kind: attemptFailover, err: fromCore(core.ErrInternal.WithCause(err), errTypeInternal)}
	}
	if c.ep.TaskSubmit() {
		if err := c.beginTask(ctx); err != nil {
			return attemptResult{kind: attemptReturn, err: fromCore(core.ErrUnavailable.WithMessage("task registration unavailable").WithCause(err), errTypeInternal)}
		}
	}

	forced := c.forcesStream(rt)
	headerWait, total := c.upstreamTimeouts(c.stream || forced)
	// The relay timeout covers the upstream exchange, not the local
	// preparation above, so it starts with the header timer.
	if total > 0 {
		relayTimer := time.AfterFunc(total, func() { ucancel(errRelayTimeout) })
		defer relayTimer.Stop()
	}
	timer := time.AfterFunc(headerWait, func() { ucancel(errHeaderTimeout) })
	var requestWritten atomic.Bool
	if c.failurePolicy != nil {
		hreq = hreq.WithContext(httptrace.WithClientTrace(hreq.Context(), &httptrace.ClientTrace{WroteRequest: func(httptrace.WroteRequestInfo) { requestWritten.Store(true) }}))
	}
	resp, err := execfetch.NoRedirects(client).Do(hreq)
	timer.Stop()
	if err != nil {
		if c.failurePolicy != nil {
			c.failureState.unsafeTransport = requestWritten.Load()
		}
		if c.ep.TaskSubmit() {
			return c.taskFailure(ctx, "task submission outcome is uncertain", err)
		}
		if ctx.Err() != nil {
			return attemptResult{kind: attemptCanceled, err: canceledErr()}
		}
		if errors.Is(err, core.ErrUpstreamTransportLocal) {
			// The transport bridge refused before sending (its limits, its
			// shared state): another account, the account not blamed, and
			// the plugin not asked (CONTRACTS §157.9).
			return localTransportFailure(ctx, c, acc.ID, err)
		}
		msg := exchangeError(uctx, err)
		if a := x.answering; a != nil {
			return a.exchange(ctx, uctx, ucancel, nil, msg)
		}
		return c.classifyUpstream(ctx, x, 0, nil, nil, msg)
	}
	if c.stream || forced {
		resp.Body = newIdleBody(resp.Body, c.streamIdle(), ucancel)
	}
	defer resp.Body.Close()
	if c.g.d.Observations != nil {
		rec := *c.rec
		rec.StatusCode = resp.StatusCode
		c.observeRequest(observation.ResponseStarted, &rec)
	}
	c.g.observeQuota(rt, acc.ID, resp.StatusCode, resp.Header)
	c.g.recordBoundHeaders(ctx, rt, acc.ID, resp.Header)

	if a := x.answering; a != nil {
		// The plugin writes the answer, of an upstream error too.
		return a.exchange(ctx, uctx, ucancel, resp, "")
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		body, readErr := c.readUpstreamError(resp.Body)
		if readErr != nil {
			if ctx.Err() != nil {
				return attemptResult{kind: attemptCanceled, err: canceledErr()}
			}
			return attemptResult{kind: attemptReturn, err: &gwError{Status: http.StatusBadGateway, Code: "upstream_response_incomplete",
				RecordType: errTypeUpstream, Message: "Could not read the complete upstream error response"}}
		}
		return c.upstreamFailure(ctx, x, resp.StatusCode, resp.Header, body)
	}
	return c.deliver(ctx, uctx, x, passthroughAnswer(resp))
}

// deliver takes an answer of the account type's protocol to the client, the
// upstream's or the plugin's alike (the reply pipeline, answer.go): the
// stages that may still end the attempt for another account, then forward.
// xctx is the context of the exchange producing the answer.
func (c *call) deliver(ctx, xctx context.Context, x *execution, ans *answer) attemptResult {
	rt, uctx := x.rt, xctx
	forced := c.forcesStream(rt)
	if c.stream || forced {
		ans.sniffEventStream()
	}
	switch {
	case forced:
		if res, failed := c.collectStreamOnly(ctx, uctx, x, ans); failed {
			return res
		}
	case c.answersInForm():
		// The answer takes the form the client asked for, whatever form
		// the upstream answered in (formfit.go).
		if res, failed := c.fitAnswerForm(ctx, uctx, x, ans); failed {
			return res
		}
	}
	if res, failed := c.holdStreamHead(ctx, uctx, x, ans); failed {
		return res
	}
	if res, failed := c.holdConvertedHead(ctx, uctx, x, ans); failed {
		return res
	}
	if w := x.waited; w != nil {
		return w.answer(ctx, ans)
	}
	return c.forward(ctx, rt, x.acct, ans, x.body, nil)
}

// classifyUpstream decides what an upstream failure of x means: the
// plugin's ClassifyError now, or for a relay that waits the plugin's
// classification in Execute's return value (waitedRelay.fail).
func (c *call) classifyUpstream(ctx context.Context, x *execution, status int, header http.Header, body []byte, transportErr string) attemptResult {
	if err := x.answering.failure(); err != nil && status == 0 {
		// The answer that broke was the plugin's, not the upstream's.
		return x.pluginFailed(ctx, err)
	}
	if w := x.waited; w != nil {
		return w.fail(status, header, body, transportErr)
	}
	return c.classify(ctx, x.rt, x.acct, status, header, body, transportErr)
}

// upstreamFailure classifies an upstream error answer - an HTTP error status,
// or the error event of a stream-only upstream (CONTRACTS §83) - and keeps
// its body for the client.
func (c *call) upstreamFailure(ctx context.Context, x *execution, status int, header http.Header, body *upstreamErrorBody) attemptResult {
	raw := body.prefix
	ct := header.Get("Content-Type")
	if status >= 500 {
		// A server error names no cause in the usage log; who answered
		// (a proxy on the way or the upstream itself) is in these.
		slog.WarnContext(ctx, "gateway: upstream server error", "request_id", c.rid, "plugin", x.rt.binding.Plugin.Key,
			"account", x.acc.ID, "status", status, "content_type", ct, "server", header.Get("Server"),
			"upstream_request_id", header.Get("Request-Id"), "body", truncateUTF8(string(raw), 300))
	}
	if w := x.waited; w != nil {
		w.errorBody = body
	}
	res := c.classifyUpstream(ctx, x, status, header, raw, "")
	if c.ep.TaskSubmit() {
		c.recordTaskFailure(ctx, status, raw, "upstream rejected task submission")
		res.kind = attemptReturn
	}
	c.preserveHTTPError(res.err, status, header, body, x.rt)
	return res
}

// observeQuota hands the response headers to the quota observer when the
// account type declares quota headers (CONTRACTS §44). The observer reads a
// few headers and queues the write; types without the declaration (API keys)
// cost one nil check.
func (g *Gateway) observeQuota(rt *typeRoute, accountID int64, status int, h http.Header) {
	if g.d.Quota == nil || rt == nil {
		return
	}
	if q := rt.binding.Type.Quota; q != nil && len(q.Headers) > 0 {
		g.d.Quota.ObserveQuotaHeaders(accountID, q.Headers, status, h)
	}
}

func canceledErr() *gwError {
	return &gwError{Status: statusClientClosed, Message: "client canceled", RecordType: errTypeClientCanceled}
}

const (
	maxErrorBody    = 64 << 10
	defaultCooldown = 60 * time.Second
)

// classify asks the account type's plugin what an upstream failure means
// and applies the answer. Under a failure policy a transport error (no
// status) is the policy's alone: there is no answer for the plugin to read.
func (c *call) classify(ctx context.Context, rt *typeRoute, acct *pluginv1.Account,
	status int, header http.Header, body []byte, transportErr string) attemptResult {
	if c.recoverUnauthorized(ctx, rt, acct, status) || c.retryRejectedSignature(ctx, rt, acct, status, body) {
		return attemptResult{kind: attemptRecovered}
	}
	var cls *pluginv1.ClassifyErrorResponse
	if status > 0 || c.failurePolicy == nil {
		cls = c.classifyWithPlugin(ctx, rt, acct, status, header, body, transportErr)
	}
	return c.applyClassification(ctx, rt, acct, status, header, body, transportErr, cls)
}

// classifyWithPlugin asks the account type's plugin what an upstream failure
// means; defaults when the call fails.
func (c *call) classifyWithPlugin(ctx context.Context, rt *typeRoute, acct *pluginv1.Account,
	status int, header http.Header, body []byte, transportErr string) *pluginv1.ClassifyErrorResponse {
	headers := execfetch.FirstHeaderValues(header)
	prefix := core.ClassifyPrefix(body)
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.gw.platformTimeout())
	cls, err := rt.binding.Client.ClassifyError(cctx, &pluginv1.ClassifyErrorRequest{
		Meta: c.metaFor(rt), Account: acct, Status: int32(status), Headers: headers, BodyPrefix: prefix, TransportError: transportErr,
	})
	cancel()
	if err != nil || cls == nil {
		slog.WarnContext(ctx, "gateway: classify error failed, using defaults", "plugin", rt.binding.Plugin.Key, "err", err)
		cls = defaultClassification(status)
	}
	return cls
}

// applyClassification turns the plugin's classification of an upstream
// failure into the attempt's result: under a failure policy the policy
// decides retries and the reply, and the plugin still tells what the answer
// means for the account (CONTRACTS §69); otherwise the plugin decides.
func (c *call) applyClassification(ctx context.Context, rt *typeRoute, acct *pluginv1.Account, status int, header http.Header,
	body []byte, transportErr string, cls *pluginv1.ClassifyErrorResponse) attemptResult {
	if c.failurePolicy != nil && !c.tokenCounting() {
		res := c.classifyFailure(ctx, acct.GetId(), status, header, body, transportErr, rt.conv != nil)
		if res.err != nil {
			res.err.LocalFailure = cls.GetLocalFailure()
			res.err.PluginStatus = int(cls.GetClientStatus())
		}
		if status > 0 {
			c.applyPluginAccountState(ctx, acct.GetId(), cls)
		}
		return res
	}
	reason, failover := cls.GetReason(), false
	if !c.tokenCounting() {
		c.applyQuotaObservation(ctx, acct.GetId(), cls.GetQuota())
		reason, failover = c.applyAccountEffect(ctx, acct, status, body, transportErr, cls)
	}

	clientStatus := int(cls.GetClientStatus())
	if clientStatus == 0 {
		clientStatus = status
	}
	if clientStatus < 400 || clientStatus > 599 {
		clientStatus = http.StatusBadGateway
	}
	e := &gwError{Status: clientStatus, PluginStatus: int(cls.GetClientStatus()), Type: cls.GetClientErrorType(), Message: cls.GetClientMessage(),
		LocalFailure: cls.GetLocalFailure(), RecordType: errTypeUpstream, Code: clientErrorCode(ctx, cls.GetClientErrorCode(), rt.binding.Plugin.Key)}
	if rt.conv != nil {
		// The upstream speaks another protocol: its error body and error
		// types do not fit the endpoint's errorFormat, which always wins.
		e.Type = ""
	} else if e.Type == "" && e.Message == "" && e.Code == codeUpstreamError && len(body) > 0 {
		// Nothing the plugin said would survive rendering, so the upstream
		// body is returned verbatim. A plugin that did name a code is asking
		// for the rendered envelope instead - passing the body through would
		// throw that code away, which is the very thing client_error_code
		// exists to stop. (A rejected code leaves e.Code generic and the old
		// passthrough applies, as before this field existed.)
		e.Raw = body
	}
	if e.Message == "" {
		if transportErr != "" {
			e.Message = "upstream request failed"
		} else {
			e.Message = "upstream returned HTTP " + itoa(int64(status))
		}
	}
	c.rec.ErrorMessage = truncateUTF8(firstNonEmpty(reason, redactURLUserinfo(transportErr), e.Message), 1000)
	if !failover && cls.GetAction() == pluginv1.ClassifyErrorResponse_ACTION_RETURN_TO_CLIENT {
		return attemptResult{kind: attemptReturn, err: e}
	}
	return attemptResult{kind: attemptFailover, err: e}
}

// applyAccountEffect cools down or disables the account as the plugin and the
// administrator's auto-disable rules ask (CONTRACTS §42.1). It returns the
// reason recorded for the attempt and whether the attempt must fail over
// regardless of the plugin's action (an administrator rule disabled the
// account).
func (c *call) applyAccountEffect(ctx context.Context, acct *pluginv1.Account, status int, body []byte,
	transportErr string, cls *pluginv1.ClassifyErrorResponse) (reason string, failover bool) {
	ctx = context.WithoutCancel(ctx)
	effect, reason := cls.GetAccountEffect(), cls.GetReason()
	automatic := cls.GetAutomaticState()
	if automatic != nil && automatic.GetAction() != pluginv1.AccountAutomaticState_ACTION_DISABLE {
		automatic = nil
	}
	if automatic != nil {
		effect, reason = pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_COOLDOWN, automatic.GetReason()
		// A disable with a release time is applied as such; without one, or
		// when the account may not be disabled, it stays a cooldown.
		if c.pluginAutoDisable(ctx, acct.GetId(), automatic) {
			effect = pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_UNSPECIFIED
		}
	}
	if effect == pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_DISABLE {
		effect = pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_COOLDOWN
	}
	if status > 0 && !cls.GetLocalFailure() {
		if rule := c.autoDisable.rule(status, body, transportErr); rule != "" {
			effect, reason, failover = pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_DISABLE, rule, true
		}
	}
	switch effect {
	case pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_COOLDOWN:
		c.cooldown(ctx, acct.Id, time.Unix(cls.GetCooldownUntilUnix(), 0), reason)
	case pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_DISABLE:
		if !c.autoDisableAccount(ctx, acct.Id, reason) {
			c.cooldown(ctx, acct.Id, time.Time{}, "auto-disable off, cooling down: "+reason)
		}
	}
	return reason, failover
}

// pluginAutoDisable applies a plugin's temporary disable (automatic_state
// DISABLE with a release time, e.g. a 429 until the quota resets):
// the account is auto_disabled until then, so neither another attempt of this
// request nor a sticky session picks it, and the core's sweep makes it active
// again at the release time (CONTRACTS §69). A disable without a release time
// or with one already past is not applied here. It reports whether the
// account is disabled now.
func (c *call) pluginAutoDisable(ctx context.Context, id int64, st *pluginv1.AccountAutomaticState) bool {
	if st == nil || st.GetAction() != pluginv1.AccountAutomaticState_ACTION_DISABLE {
		return false
	}
	now := c.g.now()
	var release time.Time
	switch r := st.GetRelease().(type) {
	case *pluginv1.AccountAutomaticState_UntilUnix:
		release = time.Unix(r.UntilUnix, 0)
	case *pluginv1.AccountAutomaticState_DurationSeconds:
		release = now.Add(time.Duration(r.DurationSeconds) * time.Second)
	}
	if !release.After(now) {
		return false
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	reason := st.GetReason()
	if reason == "" {
		reason = "disabled by the account plugin until " + release.UTC().Format(time.RFC3339)
	}
	disabled, err := c.g.d.Accounts.AutoDisableUntil(ctx, id, reason, release)
	if err != nil {
		slog.WarnContext(ctx, "gateway: disable account until release", "account", id, "err", err)
		return false
	}
	if s := c.sticky; disabled && s != nil && s.bound == id {
		if c.failurePolicy != nil {
			if !s.keep {
				c.failureState.stickyErr = c.releaseBinding(ctx, id)
			}
		} else {
			c.dropBinding(ctx, s)
		}
	}
	return disabled
}

// applyPluginAccountState is the part of a plugin's classification a
// published failure policy still takes (CONTRACTS §69): the quota the answer
// names and a temporary disable. Retries, cooldowns and the client reply stay
// the policy's.
func (c *call) applyPluginAccountState(ctx context.Context, id int64, cls *pluginv1.ClassifyErrorResponse) {
	c.applyQuotaObservation(ctx, id, cls.GetQuota())
	s := &c.failureState
	if s.blocked {
		return
	}
	if c.pluginAutoDisable(ctx, id, cls.GetAutomaticState()) {
		s.blocked, s.accountResult = true, "disabled_by_plugin"
		if n := len(s.events); n > 0 && s.events[n-1].AccountID == id {
			s.events[n-1].AccountResult = s.accountResult
		}
	}
}

// autoDisableAccount disables the account when both the global switch and
// the account allow it, dropping a sticky binding to it. It reports whether
// the account is disabled.
func (c *call) autoDisableAccount(ctx context.Context, id int64, reason string) bool {
	if !c.autoDisable.Enabled {
		return false
	}
	disabled, err := c.g.d.Accounts.AutoDisable(ctx, id, reason)
	if err != nil {
		slog.WarnContext(ctx, "gateway: disable account", "account", id, "err", err)
		return false
	}
	if s := c.sticky; disabled && s != nil && s.bound == id {
		c.dropBinding(ctx, s)
	}
	return disabled
}

// cooldown excludes the account until the given time, or for defaultCooldown
// when it is not in the future.
func (c *call) cooldown(ctx context.Context, id int64, until time.Time, reason string) {
	if !until.After(c.g.now()) {
		until = c.g.now().Add(defaultCooldown)
	}
	if err := c.g.d.Accounts.SetCooldown(ctx, id, until, reason); err != nil {
		slog.WarnContext(ctx, "gateway: set cooldown", "account", id, "err", err)
	}
}

// defaultClassification is used when ClassifyError itself fails.
func defaultClassification(status int) *pluginv1.ClassifyErrorResponse {
	r := &pluginv1.ClassifyErrorResponse{}
	if status == 0 || status == http.StatusTooManyRequests || status == http.StatusRequestTimeout || status >= 500 {
		r.Action = pluginv1.ClassifyErrorResponse_ACTION_FAILOVER
	} else {
		r.Action = pluginv1.ClassifyErrorResponse_ACTION_RETURN_TO_CLIENT
	}
	return r
}
