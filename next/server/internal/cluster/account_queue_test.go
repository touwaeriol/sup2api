package cluster

import (
	"context"
	"errors"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// queueRedis is miniredis, or the server of TEST_REDIS_URL (Valkey or Redis),
// whose keys of account 7 and the queue list are removed around the test.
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
		keys, _ := rdb.Keys(ctx, keySlotPrefix+"*:7").Result()
		rdb.Del(ctx, append(keys, accountQueueKey(7), keyQueuedAccounts)...)
		rdb.ZRem(ctx, keyNodeLive, "boot-a", "boot-b")
	}
	clean()
	t.Cleanup(func() { clean(); _ = rdb.Close() })
	return rdb
}

type queueEnv struct {
	t     *testing.T
	rdb   *redis.Client
	clock *clock
	a, b  *AccountQueue // two nodes
}

func newQueueEnv(t *testing.T) *queueEnv {
	rdb := queueRedis(t)
	c := newClock()
	node := func(name string) *AccountQueue {
		return NewAccountQueue(NewSlots(rdb, newReg(rdb, c, "node-"+name, "boot-"+name), SlotOptions{Now: c.Now}))
	}
	return &queueEnv{t: t, rdb: rdb, clock: c, a: node("a"), b: node("b")}
}

// claim is a claim on account 7, capped at limit, with the model list cap
// model (when set) at 1.
func claim(id string, limit int, model string) core.AccountClaim {
	c := core.AccountClaim{ID: id, AccountID: 7, Slots: []core.SlotSpec{{Kind: "account", Limit: limit}}}
	if model != "" {
		c.Slots = append(c.Slots, core.SlotSpec{Kind: core.ModelLimitSlots(model), Limit: 1})
	}
	return c
}

func (e *queueEnv) join(q *AccountQueue, c core.AccountClaim) core.AccountClaim {
	e.t.Helper()
	ticket, ok, err := q.Join(context.Background(), c, 8)
	if err != nil || !ok {
		e.t.Fatalf("join %s: %v %v", c.ID, ok, err)
	}
	c.Ticket = ticket
	return c
}

func (e *queueEnv) acquire(q *AccountQueue, c core.AccountClaim, want core.AdmissionVerdict) core.Admission {
	e.t.Helper()
	adm, err := q.Acquire(context.Background(), c)
	if err != nil {
		e.t.Fatal(err)
	}
	if adm.Verdict != want {
		h, _ := e.rdb.HGetAll(context.Background(), accountQueueKey(7)).Result()
		e.t.Logf("rows %v", h)
		e.t.Fatalf("%s: verdict %d, want %d (ahead %d)", c.ID, adm.Verdict, want, adm.Ahead)
	}
	return adm
}

func (e *queueEnv) inUse(kind string) int {
	e.t.Helper()
	n, err := e.a.s.InUse(context.Background(), kind, 7)
	if err != nil {
		e.t.Fatal(err)
	}
	return n
}

// assertEmpty checks nothing is held and no one queues.
func (e *queueEnv) assertEmpty() {
	e.t.Helper()
	ctx := context.Background()
	if n := e.inUse("account"); n != 0 {
		e.t.Fatalf("account slots held: %d", n)
	}
	if n, _ := e.rdb.HLen(ctx, accountQueueKey(7)).Result(); n != 0 {
		e.t.Fatalf("queue rows left: %d", n)
	}
	if n, _ := e.rdb.ZCard(ctx, keyQueuedAccounts).Result(); n != 0 {
		e.t.Fatalf("queued accounts left: %d", n)
	}
}

func TestAccountQueueServesInArrivalOrder(t *testing.T) {
	e := newQueueEnv(t)
	busy := e.acquire(e.a, claim("busy", 1, ""), core.AdmissionGranted)
	nodes := []*AccountQueue{e.a, e.b, e.a}
	var w []core.AccountClaim
	for i, q := range nodes {
		w = append(w, e.join(q, claim("w"+strconv.Itoa(i), 1, "")))
	}
	e.acquire(e.a, w[2], core.AdmissionFull)
	release := busy.Release
	for i := range w {
		release()
		// Those behind, and a request not queueing on either node, find the
		// room belongs to the one in front.
		for j := i + 1; j < len(w); j++ {
			e.acquire(nodes[j], w[j], core.AdmissionQueued)
		}
		e.acquire(e.a, claim("new", 1, ""), core.AdmissionQueued)
		e.acquire(e.b, claim("new", 1, ""), core.AdmissionQueued)
		release = e.acquire(nodes[i], w[i], core.AdmissionGranted).Release
	}
	release()
	e.assertEmpty()
	e.acquire(e.b, claim("new", 1, ""), core.AdmissionGranted).Release()
}

// Freed room serves as many waiters at once as it holds.
func TestAccountQueueFreesAsManyAsThereIsRoom(t *testing.T) {
	e := newQueueEnv(t)
	r1 := e.acquire(e.a, claim("b1", 2, ""), core.AdmissionGranted)
	r2 := e.acquire(e.a, claim("b2", 2, ""), core.AdmissionGranted)
	w1, w2, w3 := e.join(e.a, claim("w1", 2, "")), e.join(e.a, claim("w2", 2, "")), e.join(e.a, claim("w3", 2, ""))
	r1.Release()
	r2.Release()
	e.acquire(e.a, w3, core.AdmissionQueued)
	g2 := e.acquire(e.a, w2, core.AdmissionGranted)
	g1 := e.acquire(e.a, w1, core.AdmissionGranted)
	e.acquire(e.a, w3, core.AdmissionFull)
	e.a.Leave(w3)
	g1.Release()
	g2.Release()
	e.assertEmpty()
}

// A waiter that stops asking holds no one up after a few seconds, and comes
// back with its number when it asks again.
func TestAccountQueueStaleWaiterKeepsItsNumber(t *testing.T) {
	e := newQueueEnv(t)
	silent := e.join(e.a, claim("silent", 1, ""))
	behind := e.join(e.b, claim("behind", 1, ""))
	e.acquire(e.b, behind, core.AdmissionQueued)
	e.clock.Add(accountQueueStale - time.Second)
	e.acquire(e.b, behind, core.AdmissionQueued)
	if q, _ := e.a.Queued(context.Background()); !q[7] {
		t.Fatal("account not listed while queued for")
	}
	e.clock.Add(2 * time.Second)
	if n, _ := e.a.Waiting(context.Background(), []int64{7}); n[7] != 1 {
		t.Fatalf("waiting %v, the silent one counts", n)
	}
	e.acquire(e.b, behind, core.AdmissionGranted).Release()
	late := e.join(e.b, claim("late", 1, ""))
	held := e.acquire(e.a, silent, core.AdmissionGranted)
	e.acquire(e.b, late, core.AdmissionFull)
	held.Release()
	e.b.Leave(late)
	e.assertEmpty()
}

// After Redis lost the queue, waiters asking again keep their order ahead of
// those who joined since.
func TestAccountQueueSurvivesARedisFlush(t *testing.T) {
	e := newQueueEnv(t)
	busy := e.acquire(e.a, claim("busy", 1, ""), core.AdmissionGranted)
	first := e.join(e.a, claim("first", 1, ""))
	e.clock.Add(time.Millisecond)
	if err := e.rdb.Del(context.Background(), accountQueueKey(7), keyQueuedAccounts).Err(); err != nil {
		t.Fatal(err)
	}
	e.clock.Add(time.Millisecond)
	newer := e.join(e.b, claim("newer", 1, ""))
	busy.Release()
	e.acquire(e.b, newer, core.AdmissionGranted).Release() // first has not asked again yet
	busy = e.acquire(e.a, claim("busy", 1, ""), core.AdmissionGranted)
	newer = e.join(e.b, claim("newer2", 1, ""))
	e.acquire(e.a, first, core.AdmissionFull) // back in line, with its number
	busy.Release()
	e.acquire(e.b, newer, core.AdmissionQueued)
	e.acquire(e.a, first, core.AdmissionGranted).Release()
	e.acquire(e.b, newer, core.AdmissionGranted).Release()
	e.assertEmpty()
}

// A waiter held back by its own model list's cap holds up no other model; when
// that cap frees, it is first for it.
func TestAccountQueueModelCapHoldsOnlyItsModel(t *testing.T) {
	e := newQueueEnv(t)
	busy := e.acquire(e.a, claim("opus-busy", 3, "opus"), core.AdmissionGranted)
	head := e.join(e.a, claim("opus-waiting", 3, "opus"))
	e.acquire(e.a, head, core.AdmissionFull)
	e.acquire(e.a, claim("opus-new", 3, "opus"), core.AdmissionFull)
	other := e.join(e.b, claim("sonnet-waiting", 3, ""))
	e.acquire(e.b, other, core.AdmissionGranted).Release()
	e.acquire(e.b, claim("sonnet-new", 3, ""), core.AdmissionGranted).Release()
	busy.Release()
	e.acquire(e.a, claim("opus-new", 3, "opus"), core.AdmissionQueued)
	sonnet := e.acquire(e.b, claim("sonnet-new", 3, ""), core.AdmissionGranted)
	e.acquire(e.a, head, core.AdmissionGranted).Release()
	sonnet.Release()
	e.assertEmpty()
}

// The limits a claim carries are the ones applied, also while it waits.
func TestAccountQueueFollowsChangedLimits(t *testing.T) {
	e := newQueueEnv(t)
	busy := e.acquire(e.a, claim("busy", 1, ""), core.AdmissionGranted)
	w := e.join(e.a, claim("w", 1, ""))
	e.acquire(e.a, w, core.AdmissionFull)
	w.Slots[0].Limit = 2
	held := e.acquire(e.a, w, core.AdmissionGranted)
	// Lowered under what runs: nothing more is admitted.
	e.acquire(e.b, claim("new", 1, ""), core.AdmissionFull)
	held.Release()
	busy.Release()
	e.assertEmpty()
}

// A later turn of a request that had its turn ignores the queue; joining is
// capped strictly and gives a claim its place again.
func TestAccountQueueContinuesAndCap(t *testing.T) {
	e := newQueueEnv(t)
	w := e.join(e.a, claim("w", 1, ""))
	c := claim("turn", 1, "")
	c.Continues = true
	e.acquire(e.b, c, core.AdmissionGranted).Release()
	if again := e.join(e.a, claim("w", 1, "")); again.Ticket != w.Ticket {
		t.Fatalf("joined again as %d, was %d", again.Ticket, w.Ticket)
	}
	if _, ok, err := e.a.Join(context.Background(), claim("x", 1, ""), 1); ok || err != nil {
		t.Fatal("joined a full queue", ok, err)
	}
	e.a.Leave(w)
	e.a.Leave(w)
	x := e.join(e.a, claim("x", 1, ""))
	e.a.Leave(x)
	e.assertEmpty()
}

// lossy loses the answers of the commands it runs while armed.
type lossy struct{ armed atomic.Bool }

func (l *lossy) DialHook(next redis.DialHook) redis.DialHook { return next }
func (l *lossy) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		err := next(ctx, cmd)
		if l.armed.Load() {
			return errors.New("answer lost")
		}
		return err
	}
}
func (l *lossy) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

// A claim whose answer was lost takes nothing twice: a try of it finds its
// slots, and one given up releases them.
func TestAccountQueueLostAnswer(t *testing.T) {
	e := newQueueEnv(t)
	ctx := context.Background()
	e.acquire(e.a, claim("warm", 2, ""), core.AdmissionGranted).Release() // the script is loaded
	l := &lossy{}
	e.rdb.AddHook(l)
	l.armed.Store(true)
	if _, err := e.a.Acquire(ctx, claim("lost", 2, "")); err == nil {
		t.Fatal("no error")
	}
	l.armed.Store(false)
	if n := e.inUse("account"); n != 1 {
		t.Fatalf("taken %d", n)
	}
	held := e.acquire(e.a, claim("lost", 2, ""), core.AdmissionGranted)
	if n := e.inUse("account"); n != 1 {
		t.Fatalf("taken twice: %d", n)
	}
	// The pending release was called off: the refresh keeps the slot.
	if err := e.a.s.refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if n := e.inUse("account"); n != 1 {
		t.Fatalf("held slot released: %d", n)
	}
	held.Release()
	// Given up: the refresh loop returns it.
	l.armed.Store(true)
	_, _ = e.a.Acquire(ctx, claim("gone", 2, ""))
	l.armed.Store(false)
	if n := e.inUse("account"); n != 1 {
		t.Fatalf("taken %d", n)
	}
	if err := e.a.s.refresh(ctx); err != nil {
		t.Fatal(err)
	}
	e.assertEmpty()
}

// Redis failing never admits.
func TestAccountQueueRedisDown(t *testing.T) {
	mr, rdb := newRedis(t)
	c := newClock()
	q := NewAccountQueue(NewSlots(rdb, newReg(rdb, c, "node-a", "boot-a"), SlotOptions{Now: c.Now}))
	mr.SetError("ERR down")
	ctx := context.Background()
	if adm, err := q.Acquire(ctx, claim("n", 1, "")); err == nil || adm.Verdict == core.AdmissionGranted || adm.Release != nil {
		t.Fatal("admitted while Redis fails", adm, err)
	}
	if _, ok, err := q.Join(ctx, claim("j", 1, ""), 8); ok || err == nil {
		t.Fatal("joined while Redis fails", ok, err)
	}
	if _, err := q.Queued(ctx); err == nil {
		t.Fatal("listed while Redis fails")
	}
}

// A dead node's waiter stops counting, its slots go with the reclaim, and the
// account leaves the list.
func TestAccountQueueAfterNodeDeath(t *testing.T) {
	e := newQueueEnv(t)
	ctx := context.Background()
	e.acquire(e.a, claim("orphan-running", 2, ""), core.AdmissionGranted)
	e.join(e.a, claim("orphan-waiting", 2, ""))
	e.clock.Add(accountQueueStale + time.Second)
	if err := e.b.s.node.(*Registry).Heartbeat(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := e.b.s.Reclaim(ctx); err != nil {
		t.Fatal(err)
	}
	if q, _ := e.b.Queued(ctx); q[7] {
		t.Fatal("dead waiter keeps the account listed")
	}
	e.acquire(e.b, claim("n", 1, ""), core.AdmissionGranted).Release()
	e.assertEmpty()
}

// Many requests on two nodes queueing for one account: it never runs more
// than its cap, and everything is given back at the end.
func TestAccountQueueUnderLoad(t *testing.T) {
	e := newQueueEnv(t)
	const limit = 3
	var running, peak atomic.Int32
	var wg sync.WaitGroup
	for i := range 24 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			q := []*AccountQueue{e.a, e.b}[i%2]
			ctx := context.Background()
			c := claim("r"+strconv.Itoa(i), limit, "")
			adm, err := q.Acquire(ctx, c)
			if err != nil {
				t.Error(err)
				return
			}
			if adm.Verdict != core.AdmissionGranted {
				ticket, ok, err := q.Join(ctx, c, 100)
				if err != nil || !ok {
					t.Error("join", ok, err)
					return
				}
				c.Ticket = ticket
				for adm.Verdict != core.AdmissionGranted {
					time.Sleep(time.Millisecond)
					if adm, err = q.Acquire(ctx, c); err != nil {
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
			adm.Release()
		}()
	}
	wg.Wait()
	if p := peak.Load(); p > limit || p == 0 {
		t.Fatalf("peak %d, cap %d", p, limit)
	}
	e.assertEmpty()
}
