package gateway

import (
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/cluster"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// Another node filled the queue of an account the shared list still shows
// nobody waits for: the request queues for the other account.
func TestFallbackQueueSeesQueuesElsewhere(t *testing.T) {
	rdb := scaleRedis(t)
	p := newPickEnv(t, rdb, "a", 2, 1)
	p.gw.randFloat = func() float64 { return 0 } // account 1 comes first
	p.setSettings(queueSettings(func(g *GatewaySettings) { g.QueueFallbackMaxWaiting, g.QueueFallbackWaitSecond = 1, 30 }), StickySettings{})
	free := fill(t, rdb, "account", 1, 2)
	if w, err := p.queue.Waiting(t.Context()); err != nil || len(w) != 0 {
		t.Fatal(w, err)
	}
	other := cluster.NewAccountQueue(elsewhere(rdb))
	claim := core.AccountClaim{ID: "other", AccountID: 1, Slots: []core.SlotSpec{{Kind: "account", Limit: 1}}, MaxWaiting: 1}
	if adm, err := other.Acquire(t.Context(), claim); err != nil || adm.Ticket == 0 {
		t.Fatal(adm, err)
	}
	done := make(chan result, 1)
	go func() { done <- p.messages(body(testModel, false)) }()
	for {
		select {
		case r := <-done:
			t.Fatalf("did not wait: %d %s", r.status, r.body)
		case <-time.After(5 * time.Millisecond):
		}
		if w, err := other.Waiting(t.Context()); err != nil {
			t.Fatal(err)
		} else if w[2] == 1 {
			break
		}
	}
	free[2]()
	if r := <-done; r.status != 200 || p.up.last().key != "acc-2" {
		t.Fatalf("%d %s", r.status, r.body)
	}
}
