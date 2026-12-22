package cluster

import (
	"context"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// queueRedis is miniredis, or the real server of TEST_REDIS_URL (Valkey or
// Redis), whose keys of account 7 and test nodes are removed around the test.
func queueRedis(t *testing.T) *redis.Client {
	t.Helper()
	url := os.Getenv("TEST_REDIS_URL")
	if url == "" {
		_, rdb := newRedis(t)
		return rdb
	}
	opts, err := redis.ParseURL(url)
	if err != nil {
		t.Fatal(err)
	}
	rdb := redis.NewClient(opts)
	clean := func() {
		ctx := context.Background()
		for _, pattern := range []string{keyAccountQueuePrefix + "7*", keySlotPrefix + "*:7"} {
			keys, _ := rdb.Keys(ctx, pattern).Result()
			for _, k := range keys {
				rdb.Del(ctx, k)
			}
		}
		rdb.ZRem(ctx, keyNodeLive, "boot-a", "boot-b")
	}
	clean()
	t.Cleanup(func() { clean(); _ = rdb.Close() })
	return rdb
}

func accountReq(rid string, specs ...core.SlotSpec) core.AccountSlots {
	return core.AccountSlots{AccountID: 7, RequestID: rid, Slots: append([]core.SlotSpec{{Kind: "account", Limit: 1}}, specs...)}
}

func mustJoin(t *testing.T, s *Slots, req core.AccountSlots) core.QueueTicket {
	t.Helper()
	tk, ok, err := s.JoinAccountQueue(context.Background(), req, 8)
	if err != nil || !ok {
		t.Fatalf("join %s: %v %v", req.RequestID, ok, err)
	}
	return tk
}

func take(t *testing.T, tk core.QueueTicket) (func(), core.TakeResult) {
	t.Helper()
	_, release, res, _, err := tk.Take(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return release, res
}

func takeNow(t *testing.T, s *Slots, req core.AccountSlots) (func(), core.TakeResult) {
	t.Helper()
	_, release, res, err := s.TakeAccount(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	return release, res
}

func assertQueueGone(t *testing.T, s *Slots) {
	t.Helper()
	ctx := context.Background()
	for _, kind := range []string{"account", core.AccountWaitSlots} {
		if n, _ := s.InUse(ctx, kind, 7); n != 0 {
			t.Fatalf("%s holds %d", kind, n)
		}
	}
	keys, _ := s.rdb.Keys(ctx, keyAccountQueuePrefix+"*").Result()
	for _, k := range keys {
		if n, _ := s.rdb.Exists(ctx, k).Result(); n > 0 {
			if c, _ := s.rdb.ZCard(ctx, k).Result(); c > 0 {
				t.Fatalf("%s keeps %d", k, c)
			}
			if c, _ := s.rdb.HLen(ctx, k).Result(); c > 0 && strings.HasSuffix(k, ":info") {
				t.Fatalf("%s keeps %d", k, c)
			}
		}
	}
}

func TestAccountQueueServesInArrivalOrder(t *testing.T) {
	rdb := queueRedis(t)
	c := newClock()
	// Two nodes on one Redis: the queue is shared.
	a := NewSlots(rdb, newReg(rdb, c, "node-a", "boot-a"), SlotOptions{Now: c.Now})
	b := NewSlots(rdb, newReg(rdb, c, "node-b", "boot-b"), SlotOptions{Now: c.Now})
	busy, res := takeNow(t, a, accountReq("busy"))
	if res != core.Taken {
		t.Fatal(res)
	}
	tickets := []core.QueueTicket{mustJoin(t, a, accountReq("w1")), mustJoin(t, b, accountReq("w2")), mustJoin(t, a, accountReq("w3"))}
	if _, res := take(t, tickets[2]); res != core.TakeFull {
		t.Fatal("took a full account", res)
	}
	free := busy
	for i := range tickets {
		free()
		// Everyone behind, and a request not queueing, find the room taken by
		// the one in front.
		for _, later := range tickets[i+1:] {
			if _, res := take(t, later); res != core.TakeQueued {
				t.Fatalf("waiter behind %d: %v", i, res)
			}
		}
		if _, res := takeNow(t, b, accountReq("newcomer")); res != core.TakeQueued {
			t.Fatalf("newcomer: %v", res)
		}
		var res core.TakeResult
		free, res = take(t, tickets[i])
		if res != core.Taken {
			t.Fatalf("waiter %d: %v", i, res)
		}
		tickets[i].Leave() // after taking: nothing to do
	}
	free()
	if _, res := takeNow(t, b, accountReq("newcomer")); res != core.Taken {
		t.Fatalf("newcomer with nobody waiting: %v", res)
	}
}

// Freed room serves as many waiters at once as it holds.
func TestAccountQueueFreesAsManyAsThereIsRoom(t *testing.T) {
	rdb := queueRedis(t)
	c := newClock()
	s := NewSlots(rdb, newReg(rdb, c, "node-a", "boot-a"), SlotOptions{Now: c.Now})
	two := func(rid string) core.AccountSlots {
		return core.AccountSlots{AccountID: 7, RequestID: rid, Slots: []core.SlotSpec{{Kind: "account", Limit: 2}}}
	}
	r1, _ := takeNow(t, s, two("busy1"))
	r2, _ := takeNow(t, s, two("busy2"))
	w1, w2, w3 := mustJoin(t, s, two("w1")), mustJoin(t, s, two("w2")), mustJoin(t, s, two("w3"))
	r1()
	r2()
	if _, res := take(t, w3); res != core.TakeQueued {
		t.Fatal("third waiter took room of the first two", res)
	}
	if _, res := take(t, w2); res != core.Taken {
		t.Fatal("second waiter waits for the first although there is room for both", res)
	}
	if _, res := take(t, w1); res != core.Taken {
		t.Fatal(res)
	}
	if _, res := take(t, w3); res != core.TakeFull {
		t.Fatal(res)
	}
	w3.Leave()
}

// A waiter that stops asking (its node died, it hangs) stops counting after a
// few seconds and gets its place back when it asks again.
func TestAccountQueueSkipsStaleWaiters(t *testing.T) {
	rdb := queueRedis(t)
	c := newClock()
	s := NewSlots(rdb, newReg(rdb, c, "node-a", "boot-a"), SlotOptions{Now: c.Now})
	stale := mustJoin(t, s, accountReq("stale"))
	behind := mustJoin(t, s, accountReq("behind"))
	if _, res := take(t, behind); res != core.TakeQueued {
		t.Fatal(res)
	}
	c.Add(accountQueueStale - time.Second)
	if _, res := take(t, behind); res != core.TakeQueued {
		t.Fatal("stale too early", res)
	}
	c.Add(2 * time.Second)
	release, res := take(t, behind)
	if res != core.Taken {
		t.Fatal("held up by a waiter that stopped asking", res)
	}
	release()
	// It asks again: still ahead of those who came after it.
	late := mustJoin(t, s, accountReq("late"))
	release, res = take(t, stale)
	if res != core.Taken {
		t.Fatal(res)
	}
	if _, res := take(t, late); res != core.TakeFull {
		t.Fatal(res)
	}
	release()
	late.Leave()
	assertQueueGone(t, s)
}

// A waiter whose own model list is at its cap does not hold up requests of
// other models, nor those behind it.
func TestAccountQueueModelCapHoldsOnlyItsModel(t *testing.T) {
	rdb := queueRedis(t)
	c := newClock()
	s := NewSlots(rdb, newReg(rdb, c, "node-a", "boot-a"), SlotOptions{Now: c.Now})
	wide := func(rid string, specs ...core.SlotSpec) core.AccountSlots {
		return core.AccountSlots{AccountID: 7, RequestID: rid, Slots: append([]core.SlotSpec{{Kind: "account", Limit: 3}}, specs...)}
	}
	opus := core.SlotSpec{Kind: core.ModelLimitSlots("opus"), Limit: 1}
	busy, res := takeNow(t, s, wide("opus-busy", opus))
	if res != core.Taken {
		t.Fatal(res)
	}
	head := mustJoin(t, s, wide("opus-waiting", opus))
	if _, res := take(t, head); res != core.TakeFull {
		t.Fatal(res)
	}
	if _, res := takeNow(t, s, wide("opus-new", opus)); res != core.TakeFull {
		t.Fatal(res)
	}
	other := mustJoin(t, s, wide("sonnet-waiting"))
	release, res := take(t, other)
	if res != core.Taken {
		t.Fatal("other model held up by a waiter of a capped model", res)
	}
	release()
	release, res = takeNow(t, s, wide("sonnet-new"))
	if res != core.Taken {
		t.Fatal(res)
	}
	release()
	// The model's slot frees: the opus waiter is first for it again.
	busy()
	if _, res := takeNow(t, s, wide("opus-new", opus)); res != core.TakeQueued {
		t.Fatal("newcomer took the model slot of a waiter", res)
	}
	if _, res := takeNow(t, s, wide("sonnet-new")); res != core.Taken {
		t.Fatal("waiter for the model's slot holds up other models", res)
	}
	release, res = take(t, head)
	if res != core.Taken {
		t.Fatal(res)
	}
	release()
}

func TestAccountQueueBargeAndCap(t *testing.T) {
	rdb := queueRedis(t)
	c := newClock()
	s := NewSlots(rdb, newReg(rdb, c, "node-a", "boot-a"), SlotOptions{Now: c.Now})
	w := mustJoin(t, s, accountReq("w"))
	// A later turn of an open WebSocket connection does not give way.
	req := accountReq("ws")
	req.Barge = true
	release, res := takeNow(t, s, req)
	if res != core.Taken {
		t.Fatal(res)
	}
	release()
	// The queue's cap is strict.
	if _, ok, err := s.JoinAccountQueue(context.Background(), accountReq("x"), 1); ok || err != nil {
		t.Fatal("joined a full queue", ok, err)
	}
	w.Leave()
	w.Leave()
	x, ok, err := s.JoinAccountQueue(context.Background(), accountReq("x"), 1)
	if !ok || err != nil {
		t.Fatal(ok, err)
	}
	x.Leave()
	assertQueueGone(t, s)
}

// Redis failing never admits a request, and a place that could not be given
// up stops holding the queue up within seconds.
func TestAccountQueueRedisErrors(t *testing.T) {
	mr, rdb := newRedis(t)
	c := newClock()
	s := NewSlots(rdb, newReg(rdb, c, "node-a", "boot-a"), SlotOptions{Now: c.Now})
	w := mustJoin(t, s, accountReq("w"))
	mr.SetError("ERR down")
	if _, release, res, err := s.TakeAccount(context.Background(), accountReq("n")); err == nil || res == core.Taken || release != nil {
		t.Fatal("taken while Redis fails", res, err)
	}
	if _, _, res, _, err := w.Take(context.Background()); err == nil || res == core.Taken {
		t.Fatal("waiter taken while Redis fails", res, err)
	}
	if _, ok, err := s.JoinAccountQueue(context.Background(), accountReq("j"), 8); ok || err == nil {
		t.Fatal("joined while Redis fails", ok, err)
	}
	w.Leave()
	mr.SetError("")
	c.Add(accountQueueStale + time.Second)
	release, res := takeNow(t, s, accountReq("n"))
	if res != core.Taken {
		t.Fatal("a place that could not be left still holds the queue up", res)
	}
	release()
	// The refresh loop removes the wait slot it could not.
	if err := s.refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.InUse(context.Background(), core.AccountWaitSlots, 7); n != 0 {
		t.Fatal("wait slot left behind", n)
	}
}

// Waiters of a dead node keep no one waiting: their places go stale at once
// for the others, the wait slots go with the reclaim, and their places with
// the next join after a TTL. Reclaim leaves the queue's keys alone.
func TestAccountQueueAfterNodeDeath(t *testing.T) {
	rdb := queueRedis(t)
	c := newClock()
	ctx := context.Background()
	dead := NewSlots(rdb, newReg(rdb, c, "node-a", "boot-a"), SlotOptions{Now: c.Now, TTL: time.Minute})
	liveReg := newReg(rdb, c, "node-b", "boot-b")
	live := NewSlots(rdb, liveReg, SlotOptions{Now: c.Now, TTL: time.Minute})
	mustJoin(t, dead, accountReq("orphan"))
	c.Add(accountQueueStale + time.Second)
	if err := liveReg.Heartbeat(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := live.Reclaim(ctx); err != nil {
		t.Fatal(err)
	}
	release, res := takeNow(t, live, accountReq("n"))
	if res != core.Taken {
		t.Fatal(res)
	}
	release()
	if n, _ := live.InUse(ctx, core.AccountWaitSlots, 7); n != 0 {
		t.Fatal("dead waiter still counted", n)
	}
	c.Add(time.Minute)
	if err := liveReg.Heartbeat(ctx); err != nil {
		t.Fatal(err)
	}
	mustJoin(t, live, accountReq("later")).Leave()
	assertQueueGone(t, live)
}

// Many requests on two nodes, queueing when the account is full: the account
// never runs more than its cap, and everything is given back at the end.
func TestAccountQueueUnderLoad(t *testing.T) {
	rdb := queueRedis(t)
	c := newClock()
	nodes := []*Slots{
		NewSlots(rdb, newReg(rdb, c, "node-a", "boot-a"), SlotOptions{Now: c.Now}),
		NewSlots(rdb, newReg(rdb, c, "node-b", "boot-b"), SlotOptions{Now: c.Now}),
	}
	const limit = 3
	req := func(rid string) core.AccountSlots {
		return core.AccountSlots{AccountID: 7, RequestID: rid, Slots: []core.SlotSpec{{Kind: "account", Limit: limit}}}
	}
	var running, peak atomic.Int32
	var wg sync.WaitGroup
	for i := range 24 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s := nodes[i%2]
			ctx := context.Background()
			_, release, res, err := s.TakeAccount(ctx, req("r"))
			if err != nil {
				t.Error(err)
				return
			}
			if res != core.Taken {
				tk, ok, err := s.JoinAccountQueue(ctx, req("r"), 100)
				if err != nil || !ok {
					t.Error("join", ok, err)
					return
				}
				defer tk.Leave()
				for res != core.Taken {
					time.Sleep(time.Millisecond)
					if _, release, res, _, err = tk.Take(ctx); err != nil {
						t.Error(err)
						return
					}
				}
			}
			n := running.Add(1)
			for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
			}
			time.Sleep(2 * time.Millisecond)
			running.Add(-1)
			release()
		}()
	}
	wg.Wait()
	if p := peak.Load(); p > limit || p == 0 {
		t.Fatalf("peak %d, cap %d", p, limit)
	}
	assertQueueGone(t, nodes[0])
}
