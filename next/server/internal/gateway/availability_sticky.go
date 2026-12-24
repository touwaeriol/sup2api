package gateway

import (
	"context"
	"maps"
	"slices"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// poolAvailability is the request's candidates after the model availability
// precheck.
type poolAvailability struct {
	eligible []core.AccountRef // before the precheck
	cands    []core.AccountRef // past it; while deferred only the bound account
	// deferred: only the session's bound account was checked, the rest of
	// eligible is once the request needs another one (widenPool).
	deferred bool
	bound    map[int64]availabilityVerdict // the bound account's verdict, while deferred
	// unrefused counts the accounts of eligible model availability has not
	// refused, in the precheck or once picked (confirmPick). At 0 that is why
	// the request finds no account (noAccountErr).
	unrefused int
}

// loadPool reads the accounts the group offers the request and prepares the
// pool of those able to serve it (preparePool). When none is, by configuration
// alone, it says so before anything is checked, bound or converted for the
// request: a 404 for an endpoint no account serves or a protocol binding, a
// plain 503 for a model list (notServed). stickyCtx is what the binding is read
// under, sessionOwn names a session no sticky rule does (sessionIdentity).
func (c *call) loadPool(ctx, stickyCtx context.Context, sessionOwn func(string) string) *gwError {
	all, err := c.g.d.Accounts.Candidates(ctx, c.principal.Group.ID, c.routeKeys)
	if err != nil {
		return fromCore(core.ErrUnavailable.WithCause(err), errTypeInternal)
	}
	if len(all) == 0 && c.endpointUnserved(ctx) {
		return errEndpointNotServed
	}
	eligible, verdict := c.eligibleAccounts(all)
	if e := c.notServed(ctx, verdict); e != nil {
		return e
	}
	return c.preparePool(ctx, stickyCtx, eligible, sessionOwn)
}

// preparePool resolves the request's sticky binding first and runs either a
// single-account availability check on the bound account (deferring the rest
// of eligible until needed) or the full-pool availability precheck.
func (c *call) preparePool(ctx, stickyCtx context.Context, eligible []core.AccountRef, sessionOwn func(string) string) *gwError {
	c.sticky = c.resolveSticky(stickyCtx)
	if c.failureState.stickyErr != nil {
		return stickyUnavailable(stickyCtx)
	}
	c.session = c.sessionIdentity(sessionOwn)

	i := -1
	if s := c.sticky; s != nil && s.bound > 0 && len(eligible) > 1 {
		i = slices.IndexFunc(eligible, func(r core.AccountRef) bool { return r.ID == s.bound })
	}
	if i < 0 || !c.routed(&eligible[i]) {
		return c.checkPool(ctx, eligible, nil)
	}
	bound := eligible[i : i+1]
	verdicts := c.judgeAvailability(ctx, bound)
	if verdicts[bound[0].ID].blocked {
		gwe := c.checkPool(ctx, eligible, verdicts)
		if gwe == nil && ctx.Err() == nil {
			c.sticky.tried = true
			c.dropBinding(ctx, c.sticky)
		}
		return gwe
	}
	cands, gwe := c.admitJudged(ctx, bound, verdicts)
	if gwe != nil {
		return gwe
	}
	c.poolAvail = poolAvailability{eligible: eligible, cands: cands, deferred: true, bound: verdicts, unrefused: len(eligible)}
	return nil
}

// checkPool runs the availability precheck over eligible, except for the
// accounts of known, whose verdicts it already has.
func (c *call) checkPool(ctx context.Context, eligible []core.AccountRef, known map[int64]availabilityVerdict) *gwError {
	rest := eligible
	if len(known) > 0 {
		rest = slices.DeleteFunc(slices.Clone(eligible), func(r core.AccountRef) bool { _, ok := known[r.ID]; return ok })
	}
	verdicts := c.judgeAvailability(ctx, rest)
	if verdicts == nil {
		verdicts = known
	} else {
		maps.Copy(verdicts, known)
	}
	cands, gwe := c.admitJudged(ctx, eligible, verdicts)
	c.noteDropped(eligible, cands, core.SchedAvailabilityBlocked)
	c.poolAvail = poolAvailability{eligible: eligible, cands: cands, unrefused: len(cands)}
	return gwe
}

// widenPool is cands (allowedCandidates) or, once the request needs more than
// the bound account the precheck was deferred for, the candidates of the whole
// pool, which it then checks. The bound account is enough while its binding is
// still to be tried and while the failure policy retries it, unless it is
// excluded or, for the binding, no longer offered; and when it refused a request
// that does not leave it.
func (c *call) widenPool(ctx context.Context, cands []core.AccountRef, excluded map[int64]bool) ([]core.AccountRef, *gwError) {
	if !c.poolAvail.deferred || c.sticky.refused {
		return cands, nil
	}
	bound := c.poolAvail.cands[0].ID
	toTry := !c.sticky.tried && c.sticky.bound == bound && len(cands) > 0
	retry := c.failureState.same != nil && c.failureState.same.ID == bound
	if !excluded[bound] && (toTry || retry) {
		return cands, nil
	}
	if gwe := c.checkPool(ctx, c.poolAvail.eligible, c.poolAvail.bound); gwe != nil {
		return nil, gwe
	}
	// The retries on the bound account so far passed over the others.
	if len(c.failureState.sameRetries) > 0 {
		for _, ref := range c.poolAvail.cands {
			if ref.ID != bound {
				c.skipAccount(ref.ID, core.SchedFailurePolicy, "same_account")
			}
		}
	}
	return c.allowedCandidates(ctx)
}

// allowedCandidates is the checked pool as the failure policy allows it now.
func (c *call) allowedCandidates(ctx context.Context) ([]core.AccountRef, *gwError) {
	cands, err := c.policyCandidates(ctx, c.poolAvail.cands)
	if err != nil {
		return nil, fromCore(core.ErrUnavailable.WithMessage("account selection unavailable"), errTypeInternal)
	}
	return cands, nil
}

// confirmPick asks the plugin live about a picked account the node's cache let
// through the precheck, before the pick binds the session, counts against the
// account's limits or spends an attempt. When it says false the pick is over:
// its slots are released, and the account is out of the request unless the
// client left meanwhile. The live admission it leaves behind is what
// guardAvailability compares with before sending.
func (c *call) confirmPick(ctx context.Context, ref *core.AccountRef, release func(), excluded map[int64]bool) bool {
	if !c.availability[ref.ID].cached {
		return true
	}
	refusal := c.guardAvailability(ctx, ref)
	if refusal == nil && ctx.Err() == nil {
		return true
	}
	release()
	if refusal != nil {
		excluded[ref.ID] = true
		c.pickRefusal = refusal
		c.poolAvail.unrefused--
		c.skipAccount(ref.ID, core.SchedAvailabilityBlocked, "")
	}
	return false
}

// pickAttempt chooses the attempt's account and admits the request to it: a
// slot, a live answer about its availability (confirmPick), its limits, and
// only then the session's binding, so that no other request follows it to an
// account that did not admit the session. An account that refuses is left for the next one. It
// returns busy when it found none though some could serve the request but for
// their slots or limits. An error concludes the failure-policy and sticky state.
func (c *call) pickAttempt(ctx context.Context, excluded map[int64]bool) (*core.AccountRef, func(), bool, *gwError) {
	refused := false
	for {
		admitted := false
		ref, release, busy, gwe := c.pick(ctx, excluded)
		if ref != nil {
			admitted, gwe = c.admitPicked(ref, release)
		}
		switch {
		case gwe != nil:
			c.endFailurePolicy("no_eligible_account")
			c.finishSticky(ctx, 0, false)
			return nil, nil, false, gwe
		case ref == nil:
			return nil, nil, busy || refused, nil
		case !admitted:
			refused = true
			c.notAdmitted(ref, excluded)
		case c.followPeer(ctx, ref, excluded):
			release()
		default:
			return ref, release, false, nil
		}
	}
}

// admitPicked is admitRate for an account just picked, whose slots go back
// unless it admits the request.
func (c *call) admitPicked(ref *core.AccountRef, release func()) (admitted bool, gwe *gwError) {
	defer func() {
		if !admitted {
			release()
		}
	}()
	admitted, err := c.admitRate(ref)
	if err != nil {
		return false, c.admissionFailed(err)
	}
	return admitted, nil
}

// followPeer binds a session without an account to ref, which has admitted the
// request, and reports whether a concurrent request bound it elsewhere first.
// This one then follows: ref gets back the tokens and the session it counted
// (not the RPM), and the next pick goes to the session's account. A request
// that already left that account stays on ref instead, and so does a retry on
// ref, which may go nowhere else.
func (c *call) followPeer(ctx context.Context, ref *core.AccountRef, excluded map[int64]bool) bool {
	winner := c.claimBinding(ctx, ref.ID)
	if winner == 0 || winner == ref.ID || excluded[winner] || c.failureState.same != nil {
		return false
	}
	c.releaseAccountHold(ctx)
	c.releaseSession(ctx, ref)
	c.sticky.bound, c.sticky.tried = winner, false
	return true
}
