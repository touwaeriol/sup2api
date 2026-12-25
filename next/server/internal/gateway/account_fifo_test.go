package gateway

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/cluster"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// withClusterQueue runs the gateway on the cluster's Slots and account queue
// over the env's Redis as app gives them to it; every account takes one request at a time.
func withClusterQueue(e *env) {
	e.cslots, e.cqueue = clusterQueue(e.rdb, fakeNode{})
	for _, id := range []int64{1, 2, 3} {
		e.accounts.set(id, func(acc *core.Account) { acc.MaxConcurrency = 1 })
	}
}

// clusterQueue is the slots and the queue of a gateway on node.
func clusterQueue(rdb *redis.Client, node core.Node) (*cluster.SharedSlots, *cluster.SharedQueue) {
	slots := cluster.NewSlots(rdb, node, cluster.SlotOptions{})
	shared := slots.Shared()
	return shared, cluster.NewAccountQueue(slots).Shared(shared)
}

// occupy takes account id's only slot outside the gateway; the returned
// function frees it.
func (e *env) occupy(id int64) func() {
	e.t.Helper()
	release, ok, err := e.cslots.Acquire(context.Background(), "account", id, 1, "outside")
	if err != nil || !ok {
		e.t.Fatalf("occupy account %d: %v %v", id, ok, err)
	}
	return release
}

// queueFor puts a waiter in account id's queue and leaves the account free:
// the room is the waiter's. It leaves at the end of the test.
func (e *env) queueFor(id int64) {
	e.t.Helper()
	free := e.occupy(id)
	defer free()
	waiter := core.AccountClaim{ID: "waiter", AccountID: id, Slots: []core.SlotSpec{{Kind: "account", Limit: 1}}, MaxWaiting: 8}
	adm, err := e.cqueue.Acquire(e.t.Context(), waiter)
	if err != nil || adm.Ticket == 0 {
		e.t.Fatalf("queue for account %d: %+v %v", id, adm, err)
	}
	waiter.Ticket = adm.Ticket
	e.t.Cleanup(func() { e.cqueue.Leave(waiter) })
}

// tagged is b with its message text set to tag, which the upstream records.
func tagged(b map[string]any, tag string) map[string]any {
	b["messages"] = []any{map[string]any{"role": "user", "content": tag}}
	return b
}

// arrivals are the tags among tags in the order their requests reached the
// upstream. An account taking one request at a time is held by the request
// there, so this is the order the queue granted it in; the order the clients
// got their answers is not: the slot goes back before the answer is read.
func (u *upstream) arrivals(tags ...string) []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	var out []string
	for _, c := range u.calls {
		if tag := gjson.GetBytes(c.body, "messages.0.content").String(); slices.Contains(tags, tag) {
			out = append(out, tag)
		}
	}
	return out
}

// assertIdle checks no account is in use or queued for, and no queue record
// is left.
func (e *env) assertIdle() {
	e.t.Helper()
	ctx := context.Background()
	ids := []int64{1, 2, 3}
	inUse, err := e.cslots.InUseNow(ctx, "account", ids)
	if err != nil {
		e.t.Fatal(err)
	}
	waiting, err := e.cqueue.Waiting(ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, id := range ids {
		if inUse[id] != 0 || waiting[id] != 0 {
			e.t.Fatalf("account %d: %d in use, %d waiting", id, inUse[id], waiting[id])
		}
	}
	for _, k := range e.mr.Keys() {
		if strings.HasPrefix(k, "queue:") {
			e.t.Fatalf("queue record left: %s", k)
		}
	}
}

func stickyFIFOEnv(t *testing.T) *env {
	e := newEnv(t, withClusterQueue)
	e.enableSticky(onFailureFailover)
	e.setSettings(queueSettings(func(g *GatewaySettings) { g.QueueStickyWaitSeconds = 10 }), StickySettings{Enabled: true, DefaultTTLSeconds: 3600})
	return e
}

// A slot freed while a bound request waits for it goes to that request, not
// to a later request without a session or of a new session: those try the
// other accounts and, all being full, get 429.
func TestQueuedRequestKeepsTheFreedSlot(t *testing.T) {
	for _, later := range []string{"", "new-session"} {
		t.Run("later="+later, func(t *testing.T) {
			e := stickyFIFOEnv(t)
			_, key := bindSession(t, e, "s1")
			// Served, the queued request keeps the account a while: the later
			// request finds it waiting or served, never the account free.
			e.up.set(key, &upstreamRule{delay: 500 * time.Millisecond})
			frees := []func(){e.occupy(1), e.occupy(2), e.occupy(3)}
			defer func() {
				for _, f := range frees[1:] {
					f()
				}
			}()
			done := make(chan result, 1)
			go func() { done <- e.messages(withSession(body(testModel, false), "s1")) }()
			e.awaitWaiting(t, "1", 1)
			time.Sleep(2500 * time.Millisecond) // the old backoff had grown to seconds by now
			frees[0]()
			b := body(testModel, false)
			if later != "" {
				b = withSession(b, later)
			}
			if r := e.messages(b); r.status != 429 {
				t.Fatalf("later request: %d %s (upstream %v)", r.status, r.body, e.up.keys())
			}
			r := <-done
			if k := e.up.keys(); r.status != 200 || k[len(k)-1] != key || len(k) != 2 {
				t.Fatalf("queued request: %d, upstream %v", r.status, k)
			}
		})
	}
}

// Requests bound to one account are served in the order they queued.
func TestStickyQueueIsFirstComeFirstServed(t *testing.T) {
	e := stickyFIFOEnv(t)
	sessions := []string{"s1", "s2", "s3", "s4"}
	for _, s := range sessions {
		bindSession(t, e, s)
	}
	free := e.occupy(1)
	var wg sync.WaitGroup
	for i, s := range sessions {
		wg.Go(func() {
			if r := e.messages(tagged(withSession(body(testModel, false), s), s)); r.status != 200 {
				t.Errorf("%s: %d %s", s, r.status, r.body)
			}
		})
		e.awaitWaiting(t, "1", i+1)
		if i == 0 {
			time.Sleep(2200 * time.Millisecond) // the first in line checks less often under the old backoff
		}
	}
	free()
	wg.Wait()
	if got := e.up.arrivals(sessions...); !slices.Equal(got, sessions) {
		t.Fatalf("served in order %v, want %v", got, sessions)
	}
	e.assertIdle()
}

// With the fallback queue on, requests without a session queue for the least
// loaded account in arrival order too.
func TestFallbackQueueIsFirstComeFirstServed(t *testing.T) {
	e := newEnv(t, withClusterQueue)
	e.setSettings(queueSettings(fallbackQueue), StickySettings{})
	frees := []func(){e.occupy(1), e.occupy(2), e.occupy(3)}
	tags := []string{"r0", "r1", "r2"}
	var wg sync.WaitGroup
	for i, tag := range tags {
		wg.Go(func() {
			if r := e.messages(tagged(body(testModel, false), tag)); r.status != 200 {
				t.Errorf("%s: %d %s", tag, r.status, r.body)
			}
		})
		e.awaitWaiting(t, "1", i+1)
	}
	frees[0]()
	wg.Wait()
	if got := e.up.arrivals(tags...); !slices.Equal(got, tags) {
		t.Fatalf("served in order %v, want %v", got, tags)
	}
	frees[1]()
	frees[2]()
	e.assertIdle()
}

// Accounts others queue for are tried last by a request without a binding;
// when they are all there is and those queueing can use the room, the request
// is busy (429), not without an account, session or not.
func TestEveryCandidateQueuedForIsBusy(t *testing.T) {
	e := newEnv(t, withClusterQueue)
	e.enableSticky(onFailureFailover)
	e.setSettings(queueSettings(nil), StickySettings{Enabled: true, DefaultTTLSeconds: 3600})
	for _, id := range []int64{1, 2, 3} {
		e.queueFor(id)
	}
	if r := e.messages(withSession(body(testModel, false), "new")); r.status != 429 {
		t.Fatalf("new session: %d %s", r.status, r.body)
	}
	e.record()
	if r := e.messages(body(testModel, false)); r.status != 429 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	tr := e.record().Scheduling
	for _, id := range []int64{1, 2, 3} {
		if skipOf(tr, id, core.SchedQueued) == nil {
			t.Fatalf("trace %+v", tr)
		}
	}
	if n := len(e.up.keys()); n != 0 {
		t.Fatalf("upstream calls %d", n)
	}
}

// A queued request reads its account's cap each time it asks: raised, it gets
// in; the account taken out of service, it stops waiting and the request goes
// to another account, under either rule.
func TestQueuedRequestFollowsItsAccount(t *testing.T) {
	t.Run("cap raised", func(t *testing.T) {
		e := stickyFIFOEnv(t)
		id, key := bindSession(t, e, "s1")
		defer e.occupy(1)()
		done := make(chan result, 1)
		go func() { done <- e.messages(withSession(body(testModel, false), "s1")) }()
		e.awaitWaiting(t, id, 1)
		e.accounts.set(1, func(acc *core.Account) { acc.MaxConcurrency = 2 })
		if r := <-done; r.status != 200 || e.up.last().key != key {
			t.Fatalf("%d %s", r.status, r.body)
		}
	})
	for name, mutate := range map[string]func(*core.Account){
		"disabled":      func(acc *core.Account) { acc.Status = "disabled" },
		"unschedulable": func(acc *core.Account) { acc.Schedulable = false },
	} {
		t.Run("account "+name, func(t *testing.T) {
			e := stickyFIFOEnv(t)
			e.enableSticky(onFailureStick)
			e.setSettings(queueSettings(func(g *GatewaySettings) { g.QueueStickyWaitSeconds = 10 }), StickySettings{Enabled: true, DefaultTTLSeconds: 3600})
			id, key := bindSession(t, e, "s1")
			defer e.occupy(1)()
			done := make(chan result, 1)
			started := time.Now()
			go func() { done <- e.messages(withSession(body(testModel, false), "s1")) }()
			e.awaitWaiting(t, id, 1)
			e.accounts.set(1, mutate)
			if r := <-done; r.status != 200 || time.Since(started) > 5*time.Second || e.up.last().key == key {
				t.Fatalf("%d after %v by %s: %s", r.status, time.Since(started), e.up.last().key, r.body)
			}
			e.awaitWaiting(t, id, 0)
		})
	}
}

// A request queueing for an account held back only by its model's cap does
// not keep other models off the account's room: with every other account
// full, requests of another model, without a session or of a new one, use it.
func TestQueueHeldByAModelCapLeavesTheAccountToOthers(t *testing.T) {
	e := newEnv(t, withClusterQueue)
	e.enableSticky(onFailureFailover)
	e.setSettings(queueSettings(nil), StickySettings{Enabled: true, DefaultTTLSeconds: 3600})
	e.accounts.set(1, func(acc *core.Account) { acc.MaxConcurrency = 10 })
	defer e.occupy(2)()
	defer e.occupy(3)()
	ctx := t.Context()
	running, ok, err := e.cslots.Acquire(ctx, "account", 1, 10, "running")
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	defer running()
	capped, ok, err := e.cslots.Acquire(ctx, core.ModelLimitSlots("opus"), 1, 1, "running")
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	defer capped()
	waiter := core.AccountClaim{ID: "opus-waiter", AccountID: 1, MaxWaiting: 8,
		Slots: []core.SlotSpec{{Kind: "account", Limit: 10}, {Kind: core.ModelLimitSlots("opus"), Limit: 1}}}
	adm, err := e.cqueue.Acquire(ctx, waiter)
	if err != nil || adm.Ticket == 0 {
		t.Fatalf("%+v %v", adm, err)
	}
	waiter.Ticket = adm.Ticket
	defer e.cqueue.Leave(waiter)
	for _, req := range []map[string]any{body(testModel, false), withSession(body(testModel, false), "new")} {
		if r := e.messages(req); r.status != 200 || e.up.last().key != "acc-1" {
			t.Fatalf("%d by %s: %s", r.status, e.up.last().key, r.body)
		}
		e.record()
	}
}
