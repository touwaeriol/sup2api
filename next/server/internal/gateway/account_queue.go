package gateway

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// Pace of a queueing request asking for its account: the first in line about
// every 100ms, each place behind it 100ms later, up to 500ms, never in step
// with the others.
const (
	queuePollStep = 100 * time.Millisecond
	queuePollMax  = 500 * time.Millisecond
)

// queueable says whether this request may wait for an account. A WebSocket
// turn holds up its connection's loop and a free endpoint (count_tokens) is
// not worth waiting for; a draining node gives way.
func (c *call) queueable() bool {
	return !c.ep.WebSocket() && !strings.EqualFold(c.ep.Billing, "free") && !c.g.draining()
}

// queuePoll is how long a request with ahead others before it waits before
// asking again, with ±20 % jitter.
func (c *call) queuePoll(ahead int) time.Duration {
	d := min(time.Duration(ahead+1)*queuePollStep, queuePollMax)
	return time.Duration(float64(d) * (0.8 + c.g.randFloat()*0.4))
}

// waitOutcome is how waiting for an account ended.
type waitOutcome int

const (
	// waitSkipped: the request did not queue (queueing off, a WebSocket
	// turn, a draining node, Redis failing), or left without an answer
	// (the client went, the node began draining, the account began cooling
	// down); the caller goes on as without a queue.
	waitSkipped waitOutcome = iota
	// waitGranted: the request holds the account's slots.
	waitGranted
	// waitGaveUp: the queue was full, or the wait ran out.
	waitGaveUp
)

// waitForAccount queues for ref's slots while the queue has room and until
// timeout (docs/GATEWAY-CONCURRENCY-DESIGN.md §3). The queue hands the slots
// out in arrival order across nodes (core.AccountQueue); the request holds a
// slot of kind AccountWaitSlots while it waits, so the count survives neither
// its release nor its node's death.
func (c *call) waitForAccount(ctx context.Context, ref *core.AccountRef, maxWaiting int, timeout time.Duration) (func(), waitOutcome) {
	if maxWaiting <= 0 || timeout <= 0 || c.queueWaited || !c.queueable() {
		return nil, waitSkipped
	}
	ticket, ok, err := core.JoinAccountQueue(ctx, c.g.d.Slots, c.accountSlots(ref), maxWaiting)
	if err != nil {
		slog.WarnContext(ctx, "gateway: join account queue", "account", ref.ID, "err", err)
		return nil, waitSkipped
	}
	if !ok {
		return nil, waitGaveUp
	}
	defer ticket.Leave()
	started := c.g.now()
	expired := time.NewTimer(timeout)
	defer expired.Stop()
	retry := time.NewTimer(c.queuePoll(0))
	defer retry.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, waitSkipped
		case <-expired.C:
			c.queueWaited = true
			return nil, waitGaveUp
		case <-retry.C:
		}
		if c.g.draining() {
			return nil, waitSkipped
		}
		leaseCtx, release, res, ahead, err := ticket.Take(ctx)
		if err != nil {
			slog.WarnContext(ctx, "gateway: take queued account", "account", ref.ID, "err", err)
		}
		if res == core.Taken {
			// It may have started cooling down during the wait.
			if cooling, err := c.g.d.Accounts.IsCoolingDown(ctx, ref.ID); err == nil && cooling {
				release()
				return nil, waitSkipped
			}
			c.slotCtx = leaseCtx
			slog.InfoContext(ctx, "gateway: queued for account", "request_id", c.rid, "account", ref.ID, "waited_ms", c.g.now().Sub(started).Milliseconds())
			return release, waitGranted
		}
		retry.Reset(c.queuePoll(ahead))
	}
}

// queueTarget chooses the account to queue for when every candidate in pool
// (ordered, all full) is: the least loaded of the first (highest) priority tier. Load is
// in use plus waiting over the account's cap.
func (c *call) queueTarget(ctx context.Context, pool []core.AccountRef) *core.AccountRef {
	if len(pool) == 0 || c.gw.QueueFallbackMaxWaiting <= 0 || c.gw.QueueFallbackWaitSecond <= 0 || c.queueWaited || !c.queueable() {
		return nil
	}
	n := 1
	for n < len(pool) && pool[n].Priority == pool[0].Priority {
		n++
	}
	tier := pool[:n]
	ids := make([]int64, len(tier))
	for i := range tier {
		ids[i] = tier[i].ID
	}
	best := tier[0]
	inUse, err := c.g.d.Slots.InUseMany(ctx, "account", ids)
	if err != nil {
		return &best
	}
	waiting, err := c.g.d.Slots.InUseMany(ctx, core.AccountWaitSlots, ids)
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
