package gateway

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// Pace of a queueing request asking for its account: the first in line about
// every 100ms, each place behind it 100ms later, up to 500ms, and 500ms while
// Redis fails; never in step with the others.
const (
	queuePaceStep = 100 * time.Millisecond
	queuePaceMax  = 500 * time.Millisecond
)

// queueable says whether this request may wait for an account. A WebSocket
// turn holds up its connection's loop and a free endpoint (count_tokens) is
// not worth waiting for; a draining node gives way.
func (c *call) queueable() bool {
	return !c.ep.WebSocket() && !strings.EqualFold(c.ep.Billing, "free") && !c.g.draining()
}

// queuePace is how long a request with ahead others in front waits before
// asking again, with ±20 % jitter.
func (c *call) queuePace(ahead int, err error) time.Duration {
	d := min(time.Duration(ahead+1)*queuePaceStep, queuePaceMax)
	if err != nil {
		d = queuePaceMax
	}
	return time.Duration(float64(d) * (0.8 + c.g.randFloat()*0.4))
}

// waitOutcome is how asking for an account, and queueing for it, ended.
type waitOutcome int

const (
	// waitSkipped: the request did not queue (queueing off, cannot wait, a
	// draining node, Redis failing at once); the caller goes on as without a
	// queue.
	waitSkipped waitOutcome = iota
	waitGranted
	waitFull     // the queue had no room
	waitTimedOut // the wait ran out
	waitDraining // the node began draining while waiting
	// waitUnavailable: the account cooled down, was disabled, stopped being
	// schedulable or was deleted while waiting; the request leaves it out.
	waitUnavailable
	waitCanceled // the client went
)

// gaveUp says the request queued and could not get in: it answers 429.
func (w waitOutcome) gaveUp() bool {
	return w == waitFull || w == waitTimedOut || w == waitDraining
}

func (w waitOutcome) String() string {
	return [...]string{"skipped", "granted", "queue_full", "timeout", "draining", "account_unavailable", "client_gone"}[w]
}

// waitForAccount takes ref's slots or, while the queue has room, queues for
// them until timeout; the queue hands them out in arrival order across nodes
// (docs/GATEWAY-CONCURRENCY-DESIGN.md §3.6). v is the first answer.
func (c *call) waitForAccount(ctx context.Context, ref *core.AccountRef, claim core.AccountClaim, timeout time.Duration) (func(), core.AdmissionVerdict, waitOutcome) {
	if claim.IgnoreQueue || timeout <= 0 || !c.queueable() {
		claim.MaxWaiting = 0
	}
	release, adm, err := c.admit(ctx, claim)
	switch {
	case err != nil:
		return nil, adm.Verdict, waitSkipped
	case adm.Verdict == core.AdmissionGranted:
		return release, adm.Verdict, waitGranted
	case claim.MaxWaiting <= 0:
		return nil, adm.Verdict, waitSkipped
	}
	started := c.g.now()
	w := waitFull
	if adm.Ticket > 0 {
		claim.Ticket = adm.Ticket
		release, w = c.queue(ctx, ref, claim, timeout)
	}
	slog.InfoContext(ctx, "gateway: account queue", "request_id", c.rid, "account", ref.ID, "outcome", w.String(),
		"waited_ms", c.g.now().Sub(started).Milliseconds(), "ahead", adm.Ahead)
	return release, adm.Verdict, w
}

// queue asks for claim's slots until they are granted or the wait ends. Each
// time it reads ref's caps again, so a changed limit applies while it waits.
func (c *call) queue(ctx context.Context, ref *core.AccountRef, claim core.AccountClaim, timeout time.Duration) (func(), waitOutcome) {
	// A no-op once granted; otherwise it takes the place, and any slots a
	// lost answer took, back.
	defer c.g.d.Queue.Leave(claim)
	expired := time.NewTimer(timeout)
	defer expired.Stop()
	retry := time.NewTimer(c.queuePace(0, nil))
	defer retry.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, waitCanceled
		case <-expired.C:
			return nil, waitTimedOut
		case <-retry.C:
		}
		if c.g.draining() {
			return nil, waitDraining
		}
		slots, ok := c.currentSlots(ctx, ref.ID, claim.Slots)
		if !ok {
			return nil, waitUnavailable
		}
		claim.Slots = slots
		adm, err := c.g.d.Queue.Acquire(ctx, claim)
		if adm.Verdict == core.AdmissionGranted {
			return c.unlessCooling(ctx, ref, adm)
		}
		retry.Reset(c.queuePace(adm.Ahead, err))
	}
}

// currentSlots are the slots of account id as capped now; false when it no
// longer serves. A failed read keeps last: only a deleted account is gone.
func (c *call) currentSlots(ctx context.Context, id int64, last []core.SlotSpec) ([]core.SlotSpec, bool) {
	acc, err := c.g.d.Accounts.Load(ctx, id)
	if err != nil {
		return last, core.AsError(err).Code != core.ErrNotFound.Code
	}
	if acc.Status != "active" || !acc.Schedulable {
		return nil, false
	}
	return c.accountSlots(&acc.AccountRef), true
}

// unlessCooling keeps granted slots unless ref began cooling down during the
// wait.
func (c *call) unlessCooling(ctx context.Context, ref *core.AccountRef, adm core.Admission) (func(), waitOutcome) {
	if cooling, err := c.g.d.Accounts.IsCoolingDown(ctx, ref.ID); err == nil && cooling {
		adm.Release()
		return nil, waitUnavailable
	}
	c.slotCtx = adm.Lease
	return adm.Release, waitGranted
}

// queueTarget chooses the account to queue for when every candidate in pool
// is full or queued for: of the highest priority, the least loaded whose queue
// has room, if any has. Load is in use plus waiting over the account's cap.
func (c *call) queueTarget(ctx context.Context, pool []core.AccountRef) *core.AccountRef {
	if len(pool) == 0 || c.gw.QueueFallbackMaxWaiting <= 0 || c.gw.QueueFallbackWaitSecond <= 0 || !c.queueable() {
		return nil
	}
	top := slices.MaxFunc(pool, func(a, b core.AccountRef) int { return cmp.Compare(a.Priority, b.Priority) }).Priority
	tier := slices.DeleteFunc(slices.Clone(pool), func(r core.AccountRef) bool { return r.Priority != top })
	ids := make([]int64, len(tier))
	for i := range tier {
		ids[i] = tier[i].ID
	}
	best := tier[0]
	if len(tier) == 1 {
		return &best
	}
	inUse, err := c.g.d.Slots.InUseMany(ctx, "account", ids)
	if err != nil {
		return &best
	}
	// By an older list it could pick a queue that filled up meanwhile and
	// answer 429 while another has room.
	waiting, err := c.g.d.Queue.WaitingNow(ctx)
	if err != nil {
		return &best
	}
	load := func(r *core.AccountRef) float64 {
		// An uncapped account here is full because of its model list.
		return float64(inUse[r.ID]+waiting[r.ID]) / float64(max(r.MaxConcurrency, 1))
	}
	room := func(r core.AccountRef) bool { return waiting[r.ID] < c.gw.QueueFallbackMaxWaiting }
	if slices.ContainsFunc(tier, room) {
		tier = slices.DeleteFunc(tier, func(r core.AccountRef) bool { return !room(r) })
	}
	best = slices.MinFunc(tier, func(a, b core.AccountRef) int { return cmp.Compare(load(&a), load(&b)) })
	return &best
}
