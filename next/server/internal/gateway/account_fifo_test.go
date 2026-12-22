package gateway

import (
	"context"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/cluster"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// withClusterSlots runs the gateway on the cluster's Slots over the env's
// Redis, so the account queue is the real one; every account takes one
// request at a time.
func withClusterSlots(e *env) {
	e.cslots = cluster.NewSlots(e.rdb, fakeNode{}, cluster.SlotOptions{})
	for _, id := range []int64{1, 2, 3} {
		e.accounts.set(id, func(acc *core.Account) { acc.MaxConcurrency = 1 })
	}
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

func (e *env) awaitWaiting(id int64, n int) {
	e.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		got, err := e.cslots.InUse(context.Background(), core.AccountWaitSlots, id)
		if err == nil && got == n {
			return
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("account %d has %d waiting, want %d (%v)", id, got, n, err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (e *env) assertIdle() {
	e.t.Helper()
	ctx := context.Background()
	for _, kind := range []string{"account", core.AccountWaitSlots} {
		n, err := e.cslots.InUseMany(ctx, kind, []int64{1, 2, 3})
		if err != nil {
			e.t.Fatal(err)
		}
		for id, c := range n {
			if c != 0 {
				e.t.Fatalf("%s %d still holds %d", kind, id, c)
			}
		}
	}
	if keys := e.mr.Keys(); len(keys) > 0 {
		for _, k := range keys {
			if len(k) > 6 && k[:6] == "queue:" {
				e.t.Fatalf("queue record left: %s", k)
			}
		}
	}
}

func stickyFIFOEnv(t *testing.T) *env {
	e := newEnv(t, withClusterSlots)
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
			e.awaitWaiting(1, 1)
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
	order := make(chan string, len(sessions))
	for i, s := range sessions {
		go func() {
			if r := e.messages(withSession(body(testModel, false), s)); r.status != 200 {
				t.Errorf("%s: %d %s", s, r.status, r.body)
			}
			order <- s
		}()
		e.awaitWaiting(1, i+1)
		if i == 0 {
			time.Sleep(2200 * time.Millisecond) // the first in line checks less often under the old backoff
		}
	}
	free()
	for _, want := range sessions {
		if got := <-order; got != want {
			t.Fatalf("served %s before %s", got, want)
		}
	}
	e.assertIdle()
}

// With the fallback queue on, requests without a session queue for the least
// loaded account in arrival order too.
func TestFallbackQueueIsFirstComeFirstServed(t *testing.T) {
	e := newEnv(t, withClusterSlots)
	e.setSettings(queueSettings(fallbackQueue), StickySettings{})
	frees := []func(){e.occupy(1), e.occupy(2), e.occupy(3)}
	order := make(chan int, 3)
	for i := range 3 {
		go func() {
			if r := e.messages(body(testModel, false)); r.status != 200 {
				t.Errorf("request %d: %d %s", i, r.status, r.body)
			}
			order <- i
		}()
		e.awaitWaiting(1, i+1)
	}
	frees[0]()
	for want := range 3 {
		if got := <-order; got != want {
			t.Fatalf("served request %d before %d", got, want)
		}
	}
	frees[1]()
	frees[2]()
	e.assertIdle()
}
