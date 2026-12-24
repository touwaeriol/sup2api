package gateway

import (
	"context"
	"slices"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// poolAvailability holds the per-request candidate pool and tracks whether the
// full-pool model availability precheck was deferred behind a sticky-bound
// single-account precheck.
type poolAvailability struct {
	deferred       bool
	boundID        int64
	deferredSameID int64
	eligible       []core.AccountRef
	cands          []core.AccountRef
	verdicts       map[int64]availabilityVerdict
	deferredLogged bool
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

	if s := c.sticky; s != nil && s.bound > 0 && len(eligible) > 1 {
		if i := slices.IndexFunc(eligible, func(r core.AccountRef) bool { return r.ID == s.bound }); i >= 0 && c.routed(&eligible[i]) {
			bound := eligible[i]
			verdicts := c.judgeAvailability(ctx, []core.AccountRef{bound})
			if verdicts != nil && ctx.Err() != nil {
				return canceledErr()
			}
			v, checked := verdicts[bound.ID]
			if !v.blocked {
				c.sched.eligible = len(eligible)
				if checked {
					c.availabilityChecked, c.availabilityAdmitted = 1, 1
					if v.code != "" {
						entries := []availabilityEntry{{id: bound.ID, plugin: bound.PluginKey, v: v}}
						c.setAvailabilityTrace(buildAvailabilityTrace(entries, 1, 1, 0))
					}
				}
				c.poolAvail = poolAvailability{
					deferred: true,
					boundID:  bound.ID,
					eligible: eligible,
					cands:    []core.AccountRef{bound},
					verdicts: verdicts,
				}
				return nil
			}
			return c.runPoolAvailability(ctx, eligible, verdicts)
		}
	}
	return c.runPoolAvailability(ctx, eligible, nil)
}

// runPoolAvailability runs the full-pool availability precheck over eligible,
// reusing any verdicts already obtained (such as a blocked sticky-bound
// account's verdict).
func (c *call) runPoolAvailability(ctx context.Context, eligible []core.AccountRef, known map[int64]availabilityVerdict) *gwError {
	cands, verdicts, err := c.filterAvailabilityWithKnown(ctx, eligible, known)
	c.noteDropped(eligible, cands, core.SchedAvailabilityBlocked)
	c.sched.eligible = len(cands)
	c.poolAvail = poolAvailability{
		eligible: eligible,
		cands:    cands,
		verdicts: verdicts,
	}
	return err
}

// finishPoolAvailability flushes the deferred single-account fail-open log
// when the request completed on the sticky fast path without expanding the
// full pool.
func (c *call) finishPoolAvailability(ctx context.Context) {
	if !c.poolAvail.deferred || c.poolAvail.deferredLogged {
		return
	}
	c.poolAvail.deferredLogged = true
	id := c.poolAvail.boundID
	if v, ok := c.poolAvail.verdicts[id]; ok && v.code != "" && c.rec != nil && c.rec.Availability != nil {
		plugin := ""
		if len(c.poolAvail.cands) > 0 {
			plugin = c.poolAvail.cands[0].PluginKey
		}
		entries := []availabilityEntry{{id: id, plugin: plugin, v: v}}
		c.logAvailability(ctx, entries, c.rec.Availability, false)
	}
}

// needFullPool reports whether scheduling has moved past the deferred
// sticky-bound account and needs the full availability-filtered candidate pool.
func (c *call) needFullPool(excluded map[int64]bool) bool {
	if !c.poolAvail.deferred {
		return false
	}
	if c.sticky != nil && c.sticky.refused {
		return false
	}
	id := c.poolAvail.boundID
	if !excluded[id] {
		if c.sticky != nil && !c.sticky.tried && c.sticky.bound == id {
			return false
		}
		if c.failureState.same != nil && c.failureState.same.ID == id {
			return false
		}
	}
	return true
}

// ensurePoolAvailability runs the deferred full-pool precheck once. Since the
// sticky-bound account already passed (!v.blocked), at least one candidate in
// eligible is guaranteed admitted unless ctx was canceled.
func (c *call) ensurePoolAvailability(ctx context.Context) *gwError {
	if !c.poolAvail.deferred {
		return nil
	}
	sameID := c.poolAvail.deferredSameID
	gwe := c.runPoolAvailability(ctx, c.poolAvail.eligible, c.poolAvail.verdicts)
	if sameID != 0 {
		for _, ref := range c.poolAvail.cands {
			if ref.ID != sameID {
				c.skipAccount(ref.ID, core.SchedFailurePolicy, "same_account")
			}
		}
	}
	return gwe
}

func accountSelectionErr() *gwError {
	return fromCore(core.ErrUnavailable.WithMessage("account selection unavailable"), errTypeInternal)
}

func (c *call) resolveAttemptCandidates(ctx context.Context, excluded map[int64]bool) ([]core.AccountRef, *gwError) {
	if c.needFullPool(excluded) {
		if gwe := c.ensurePoolAvailability(ctx); gwe != nil {
			return nil, gwe
		}
	} else if c.poolAvail.deferred && c.failureState.same != nil {
		c.poolAvail.deferredSameID = c.failureState.same.ID
	}
	available, err := c.policyCandidates(ctx, c.poolAvail.cands)
	if err != nil {
		return nil, accountSelectionErr()
	}
	if len(available) == 0 && c.poolAvail.deferred && c.failureState.same == nil {
		if gwe := c.ensurePoolAvailability(ctx); gwe != nil {
			return nil, gwe
		}
		available, err = c.policyCandidates(ctx, c.poolAvail.cands)
		if err != nil {
			return nil, accountSelectionErr()
		}
	}
	return available, nil
}

// expandPoolInPick expands a deferred pool inside pick() when tryStickyBinding
// declines the bound account without refusing failover.
func (c *call) expandPoolInPick(ctx context.Context) ([]core.AccountRef, *gwError) {
	if gwe := c.ensurePoolAvailability(ctx); gwe != nil {
		return nil, gwe
	}
	cands, err := c.policyCandidates(ctx, c.poolAvail.cands)
	if err != nil {
		return nil, accountSelectionErr()
	}
	return cands, nil
}

// pickAttempt resolves the attempt's candidates and chooses the next account,
// concluding failure-policy and sticky state on any selection/cancellation error.
func (c *call) pickAttempt(ctx context.Context, excluded map[int64]bool) (*core.AccountRef, func(), bool, *gwError) {
	available, gwe := c.resolveAttemptCandidates(ctx, excluded)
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
