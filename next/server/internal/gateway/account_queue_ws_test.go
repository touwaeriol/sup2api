package gateway

import (
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/cluster"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// WebSocket requests do not give way to requests queueing for their account:
// a later turn of an open connection, and the first turn of a new
// connection of a session bound to the account, take its free slot although
// someone queues for it.
func TestWebSocketTurnsIgnoreTheQueue(t *testing.T) {
	e := newWSEnv(t)
	slots := cluster.NewSlots(e.rdb, fakeNode{}, cluster.SlotOptions{})
	e.cslots, e.cqueue = slots, cluster.NewAccountQueue(slots)
	e.gw.d.Slots, e.gw.d.Queue = e.cslots, e.cqueue
	for _, id := range []int64{11, 12} {
		e.accounts.set(id, func(a *core.Account) { a.MaxConcurrency = 1 })
	}
	r := builtinPlatform(t, manifest.PlatformOpenAI).StickyRules[0]
	e.gw.rules.mu.Lock()
	e.gw.rules.override = activeRules([]*stickyRule{{ID: 1, Name: r.Name, Source: sourceBuiltin, Enabled: true, Priority: 100,
		Match: r.Match, KeySources: r.KeySources, TTLSeconds: r.TTLSeconds, KeyIncludes: r.KeyIncludes, OnFailure: onFailureFailover}})
	e.gw.rules.mu.Unlock()
	e.setSettings(queueSettings(nil), StickySettings{Enabled: true, DefaultTTLSeconds: 3600})
	turn := func(c *wsClient) *core.UsageRecord {
		t.Helper()
		msg := create(wsModel, "hello")
		msg["prompt_cache_key"] = "pk-1"
		c.send(msg)
		c.until("response.completed")
		return e.record()
	}
	open := e.mustDial()
	if rec := turn(open); *rec.AccountID != 11 {
		t.Fatalf("first turn on %d", *rec.AccountID)
	}
	// The waiter stops counting 3s after it last asked: both turns come
	// well before.
	e.queueFor(11)
	started := time.Now()
	if rec := turn(open); *rec.AccountID != 11 || time.Since(started) > time.Second {
		t.Fatalf("later turn on %d after %v", *rec.AccountID, time.Since(started))
	}
	if rec := turn(e.mustDial()); *rec.AccountID != 11 || !rec.StickyHit || time.Since(started) > 2*time.Second {
		t.Fatalf("new connection of the session on %d, sticky hit %v, after %v", *rec.AccountID, rec.StickyHit, time.Since(started))
	}
}
