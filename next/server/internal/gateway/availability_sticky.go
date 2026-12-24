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
	// eligible is once the request needs another one (expandPool).
	deferred bool
	bound    map[int64]availabilityVerdict // the bound account's verdict, while deferred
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
	c.sched.eligible = len(eligible)
	c.poolAvail = poolAvailability{eligible: eligible, cands: cands, deferred: true, bound: verdicts}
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
	c.sched.eligible = len(cands)
	c.poolAvail = poolAvailability{eligible: eligible, cands: cands}
	return gwe
}

// needFullPool reports whether scheduling has moved past the deferred
// sticky-bound account and needs the full availability-filtered candidate pool.
func (c *call) needFullPool(excluded map[int64]bool) bool {
	if !c.poolAvail.deferred || c.sticky.refused {
		return false
	}
	id := c.poolAvail.cands[0].ID
	toTry := !c.sticky.tried && c.sticky.bound == id
	retry := c.failureState.same != nil && c.failureState.same.ID == id
	return excluded[id] || !toTry && !retry
}

// expandPool runs the deferred precheck and answers the attempt's candidates
// of the whole pool.
func (c *call) expandPool(ctx context.Context) ([]core.AccountRef, *gwError) {
	bound := c.poolAvail.cands[0].ID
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

func (c *call) attemptCandidates(ctx context.Context, excluded map[int64]bool) ([]core.AccountRef, *gwError) {
	if c.needFullPool(excluded) {
		return c.expandPool(ctx)
	}
	cands, gwe := c.allowedCandidates(ctx)
	if gwe == nil && len(cands) == 0 && c.poolAvail.deferred && c.failureState.same == nil {
		return c.expandPool(ctx)
	}
	return cands, gwe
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
		c.sched.eligible--
		c.skipAccount(ref.ID, core.SchedAvailabilityBlocked, "")
	}
	return false
}

// pickAttempt resolves the attempt's candidates and chooses the next account,
// concluding failure-policy and sticky state on any selection/cancellation error.
func (c *call) pickAttempt(ctx context.Context, excluded map[int64]bool) (*core.AccountRef, func(), bool, *gwError) {
	available, gwe := c.attemptCandidates(ctx, excluded)
	if gwe == nil {
		var ref *core.AccountRef
		var release func()
		var busy bool
		ref, release, busy, gwe = c.pick(ctx, available, excluded)
		if gwe == nil {
			return ref, release, busy, nil
		}
	}
	c.endFailurePolicy("no_eligible_account")
	c.finishSticky(ctx, 0, false)
	return nil, nil, false, gwe
}
