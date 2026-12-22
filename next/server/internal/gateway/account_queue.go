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

// waitOutcome is how waiting for an account ended.
type waitOutcome int

const (
	// waitSkipped: the request did not queue (queueing off, a WebSocket
	// turn, a draining node, Redis failing), or left without an answer (the
	// client went, the node began draining, the account stopped serving or
	// began cooling down); the caller goes on as without a queue.
	waitSkipped waitOutcome = iota
	// waitGranted: the request holds the account's slots.
	waitGranted
	// waitGaveUp: the queue was full, or the wait ran out.
	waitGaveUp
)

// waitForAccount queues for ref's slots while the queue has room and until
// timeout; the queue hands them out in arrival order across nodes
// (docs/GATEWAY-CONCURRENCY-DESIGN.md §3.6).
func (c *call) waitForAccount(ctx context.Context, ref *core.AccountRef, maxWaiting int, timeout time.Duration) (func(), waitOutcome) {
	if maxWaiting <= 0 || timeout <= 0 || !c.queueable() {
		return nil, waitSkipped
	}
	claim := c.accountClaim(ref)
	ticket, ok, err := c.g.d.Queue.Join(ctx, claim, maxWaiting)
	if err != nil {
		slog.WarnContext(ctx, "gateway: join account queue", "account", ref.ID, "err", err)
		return nil, waitSkipped
	}
	if !ok {
		return nil, waitGaveUp
	}
	claim.Ticket = ticket
	started := c.g.now()
	release, w := c.queue(ctx, ref, claim, timeout)
	if w != waitGranted {
		c.g.d.Queue.Leave(claim)
		return nil, w
	}
	slog.InfoContext(ctx, "gateway: queued for account", "request_id", c.rid, "account", ref.ID, "waited_ms", c.g.now().Sub(started).Milliseconds())
	return release, waitGranted
}

// queue asks for claim's slots until they are granted or the wait ends. Each
// time it reads ref's caps again, so a changed limit applies while it waits.
func (c *call) queue(ctx context.Context, ref *core.AccountRef, claim core.AccountClaim, timeout time.Duration) (func(), waitOutcome) {
	expired := time.NewTimer(timeout)
	defer expired.Stop()
	retry := time.NewTimer(c.queuePace(0, nil))
	defer retry.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, waitSkipped
		case <-expired.C:
			return nil, waitGaveUp
		case <-retry.C:
		}
		if c.g.draining() {
			return nil, waitSkipped
		}
		slots, ok := c.currentSlots(ctx, ref.ID)
		if !ok {
			return nil, waitSkipped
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
// longer serves.
func (c *call) currentSlots(ctx context.Context, id int64) ([]core.SlotSpec, bool) {
	acc, err := c.g.d.Accounts.Load(ctx, id)
	if err != nil || acc.Status != "active" || !acc.Schedulable {
		return nil, false
	}
	return c.accountSlots(&acc.AccountRef), true
}

// unlessCooling keeps granted slots unless ref began cooling down during the
// wait.
func (c *call) unlessCooling(ctx context.Context, ref *core.AccountRef, adm core.Admission) (func(), waitOutcome) {
	if cooling, err := c.g.d.Accounts.IsCoolingDown(ctx, ref.ID); err == nil && cooling {
		adm.Release()
		return nil, waitSkipped
	}
	c.slotCtx = adm.Lease
	return adm.Release, waitGranted
}

// queueTarget chooses the account to queue for when every candidate in pool
// is full or queued for: the least loaded of the highest priority. Load is in
// use plus waiting over the account's cap.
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
	inUse, err := c.g.d.Slots.InUseMany(ctx, "account", ids)
	if err != nil {
		return &best
	}
	waiting, err := c.g.d.Queue.Waiting(ctx, ids)
	if err != nil {
		return &best
	}
	load := func(r *core.AccountRef) float64 {
		// An uncapped account here is full because of its model list.
		return float64(inUse[r.ID]+waiting[r.ID]) / float64(max(r.MaxConcurrency, 1))
	}
	lowest := load(&tier[0])
	for i := 1; i < len(tier); i++ {
		if l := load(&tier[i]); l < lowest {
			best, lowest = tier[i], l
		}
	}
	return &best
}
