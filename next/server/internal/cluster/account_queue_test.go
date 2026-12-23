package cluster

import (
	"context"
	"errors"
	"math/rand/v2"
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
		rdb.Del(ctx, append(keys, queueKey, keyQueuedAccounts)...)
		rdb.ZRem(ctx, keyNodeLive, "boot-a", "boot-b", "boot-c")
	}
	clean()
	t.Cleanup(func() { clean(); _ = rdb.Close() })
	return rdb
}

const queueKey = keyAccountQueuePrefix + "7"

type queueEnv struct {
	t     *testing.T
	rdb   *redis.Client
	clock *clock
	a, b  *AccountQueue // two nodes
}

func newQueueEnv(t *testing.T) *queueEnv {
	rdb := queueRedis(t)
	e := &queueEnv{t: t, rdb: rdb, clock: newClock()}
	e.a, e.b = e.node("a", SlotOptions{}), e.node("b", SlotOptions{})
	return e
}

func (e *queueEnv) node(name string, opts SlotOptions) *AccountQueue {
	opts.Now = e.clock.Now
	return NewAccountQueue(NewSlots(e.rdb, newReg(e.rdb, e.clock, "node-"+name, "boot-"+name), opts))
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

// join asks for c's slots and expects to wait: queued, with a number.
func (e *queueEnv) join(q *AccountQueue, c core.AccountClaim) core.AccountClaim {
	e.t.Helper()
	c.MaxWaiting = 8
	adm, err := q.Acquire(context.Background(), c)
	if err != nil || adm.Verdict == core.AdmissionGranted || adm.Ticket == 0 {
		e.t.Fatalf("join %s: %+v %v", c.ID, adm, err)
	}
	c.Ticket = adm.Ticket
	return c
}

func (e *queueEnv) waiting(q *AccountQueue) int {
	e.t.Helper()
	w, err := q.Waiting(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	return w[7]
}

func (e *queueEnv) acquire(q *AccountQueue, c core.AccountClaim, want core.AdmissionVerdict) core.Admission {
	e.t.Helper()
	adm, err := q.Acquire(context.Background(), c)
	if err != nil {
		e.t.Fatal(err)
	}
	if adm.Verdict != want {
		h, _ := e.rdb.HGetAll(context.Background(), queueKey).Result()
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
	if n, _ := e.rdb.HLen(ctx, queueKey).Result(); n != 0 {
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
	busy := e.acquire(e.a, claim("busy", 1, ""), core.AdmissionGranted)
	silent := e.join(e.a, claim("silent", 1, ""))
	behind := e.join(e.b, claim("behind", 1, ""))
	busy.Release()
	e.acquire(e.b, behind, core.AdmissionQueued)
	e.clock.Add(accountQueueStale - time.Second)
	e.acquire(e.b, behind, core.AdmissionQueued)
	if n := e.waiting(e.a); n != 2 {
		t.Fatalf("waiting %d, want both", n)
	}
	e.clock.Add(2 * time.Second)
	if n := e.waiting(e.a); n != 1 {
		t.Fatalf("waiting %d, the silent one counts", n)
	}
	running := e.acquire(e.b, behind, core.AdmissionGranted)
	late := e.join(e.b, claim("late", 1, ""))
	running.Release()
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
	if err := e.rdb.Del(context.Background(), queueKey, keyQueuedAccounts).Err(); err != nil {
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

// A claim ignoring the queue passes it; the queue takes no more than its cap;
// asking again without the number keeps the place.
func TestAccountQueueIgnoreQueueAndCap(t *testing.T) {
	e := newQueueEnv(t)
	busy := e.acquire(e.a, claim("busy", 1, ""), core.AdmissionGranted)
	w := e.join(e.a, claim("w", 1, ""))
	busy.Release()
	c := claim("turn", 1, "")
	c.IgnoreQueue, c.MaxWaiting = true, 8
	adm := e.acquire(e.b, c, core.AdmissionGranted)
	if adm.Ticket != 0 || e.waiting(e.a) != 1 {
		t.Fatalf("a claim ignoring the queue joined it: %+v", adm)
	}
	adm.Release()
	c.ID = "turn2"
	busy = e.acquire(e.a, c, core.AdmissionGranted)
	if again := e.join(e.a, claim("w", 1, "")); again.Ticket != w.Ticket {
		t.Fatalf("joined again as %d, was %d", again.Ticket, w.Ticket)
	}
	x := claim("x", 1, "")
	x.MaxWaiting = 1
	if adm := e.acquire(e.a, x, core.AdmissionFull); adm.Ticket != 0 {
		t.Fatal("joined a full queue", adm)
	}
	e.a.Leave(w)
	e.a.Leave(w)
	x = e.join(e.a, claim("x", 1, ""))
	e.a.Leave(x)
	busy.Release()
	e.assertEmpty()
}

// Leave never takes back the slots of a claim that holds them: only its
// release does.
func TestAccountQueueLeaveKeepsHeldSlots(t *testing.T) {
	e := newQueueEnv(t)
	c := claim("held", 1, "")
	adm := e.acquire(e.a, c, core.AdmissionGranted)
	e.a.Leave(c)
	if n := e.inUse("account"); n != 1 {
		t.Fatalf("left a held claim: %d in use", n)
	}
	adm.Release()
	e.assertEmpty()
}

// lossy loses the answers of the commands it runs while armed, and of every
// every-th command when every is set.
type lossy struct {
	armed atomic.Bool
	every int64
	n     atomic.Int64
}

func (l *lossy) DialHook(next redis.DialHook) redis.DialHook { return next }
func (l *lossy) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		err := next(ctx, cmd)
		if l.armed.Load() || (l.every > 0 && l.n.Add(1)%l.every == 0) {
			return errors.New("answer lost")
		}
		return err
	}
}
func (l *lossy) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

// A claim whose answer was lost takes nothing twice: a try of it finds its
// slots or its place, and Leave returns what it may have taken.
func TestAccountQueueLostAnswer(t *testing.T) {
	e := newQueueEnv(t)
	ctx := context.Background()
	e.acquire(e.a, claim("warm", 2, ""), core.AdmissionGranted).Release() // the script is loaded
	e.a.Leave(claim("warm", 2, ""))
	l := &lossy{}
	e.rdb.AddHook(l)
	lose := func(f func()) {
		l.armed.Store(true)
		f()
		l.armed.Store(false)
	}
	lose(func() {
		if _, err := e.a.Acquire(ctx, claim("lost", 2, "")); err == nil {
			t.Fatal("no error")
		}
	})
	if n := e.inUse("account"); n != 1 {
		t.Fatalf("taken %d", n)
	}
	held := e.acquire(e.a, claim("lost", 2, ""), core.AdmissionGranted)
	if n := e.inUse("account"); n != 1 {
		t.Fatalf("taken twice: %d", n)
	}
	if err := e.a.s.refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if n := e.inUse("account"); n != 1 {
		t.Fatalf("held slot released: %d", n)
	}
	held.Release()

	// Given up: Leave takes the slot back.
	lose(func() { _, _ = e.a.Acquire(ctx, claim("gone", 2, "")) })
	e.a.Leave(claim("gone", 2, ""))
	e.assertEmpty()

	// Leave failing too: the release retries take it back.
	lose(func() {
		_, _ = e.a.Acquire(ctx, claim("gone2", 2, ""))
		e.a.Leave(claim("gone2", 2, ""))
	})
	if n := len(e.a.s.unreleased); n != 1 {
		t.Fatalf("%d releases to retry", n)
	}
	if err := e.a.s.refresh(ctx); err != nil {
		t.Fatal(err)
	}
	e.assertEmpty()

	// A lost grant that filled the account: asking again finds it held, not
	// full; a waiter's, once held, leaves the queue.
	lose(func() { _, _ = e.a.Acquire(ctx, claim("only", 1, "")) })
	e.acquire(e.a, claim("only", 1, ""), core.AdmissionGranted).Release()
	e.assertEmpty()
	busy0 := e.acquire(e.a, claim("busy0", 1, ""), core.AdmissionGranted)
	w := e.join(e.a, claim("w", 1, ""))
	busy0.Release()
	lose(func() { _, _ = e.a.Acquire(ctx, w) })
	e.acquire(e.a, w, core.AdmissionGranted).Release()
	if n := e.waiting(e.a); n != 0 {
		t.Fatalf("a held waiter still queues: %d", n)
	}
	e.assertEmpty()

	// A lost join: asking again keeps the one place.
	busy := e.acquire(e.a, claim("busy", 1, ""), core.AdmissionGranted)
	j := claim("j", 1, "")
	j.MaxWaiting = 8
	lose(func() { _, _ = e.a.Acquire(ctx, j) })
	adm := e.acquire(e.a, j, core.AdmissionFull)
	if n := e.waiting(e.a); n != 1 || adm.Ticket == 0 {
		t.Fatalf("waiting %d, ticket %d", n, adm.Ticket)
	}
	e.a.Leave(j)
	busy.Release()
	e.assertEmpty()
}

// Redis failing never admits.
func TestAccountQueueRedisDown(t *testing.T) {
	mr, rdb := newRedis(t)
	c := newClock()
	q := NewAccountQueue(NewSlots(rdb, newReg(rdb, c, "node-a", "boot-a"), SlotOptions{Now: c.Now}))
	mr.SetError("ERR down")
	ctx := context.Background()
	j := claim("n", 1, "")
	j.MaxWaiting = 8
	if adm, err := q.Acquire(ctx, j); err == nil || adm.Verdict == core.AdmissionGranted || adm.Release != nil {
		t.Fatal("admitted while Redis fails", adm, err)
	}
	q.Leave(j)
	if _, err := q.Waiting(ctx); err == nil {
		t.Fatal("listed while Redis fails")
	}
}

// A dead node's waiter stops counting, its slots go with the reclaim, and the
// account leaves the list.
func TestAccountQueueAfterNodeDeath(t *testing.T) {
	e := newQueueEnv(t)
	ctx := context.Background()
	e.acquire(e.a, claim("orphan-running", 1, ""), core.AdmissionGranted)
	e.join(e.a, claim("orphan-waiting", 1, ""))
	e.clock.Add(accountQueueStale + time.Second)
	if err := e.b.s.node.(*Registry).Heartbeat(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := e.b.s.Reclaim(ctx); err != nil {
		t.Fatal(err)
	}
	if n := e.waiting(e.b); n != 0 {
		t.Fatalf("dead waiter keeps the account listed: %d", n)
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
		wg.Go(func() {
			q := []*AccountQueue{e.a, e.b}[i%2]
			ctx := context.Background()
			c := claim("r"+strconv.Itoa(i), limit, "")
			c.MaxWaiting = 100
			var adm core.Admission
			for adm.Verdict != core.AdmissionGranted {
				var err error
				if adm, err = q.Acquire(ctx, c); err != nil {
					t.Error(err)
					return
				}
				if adm.Ticket > 0 {
					c.Ticket = adm.Ticket
				}
				time.Sleep(time.Millisecond)
			}
			n := running.Add(1)
			for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
			}
			time.Sleep(2 * time.Millisecond)
			running.Add(-1)
			adm.Release()
		})
	}
	wg.Wait()
	if p := peak.Load(); p > limit || p == 0 {
		t.Fatalf("peak %d, cap %d", p, limit)
	}
	e.assertEmpty()
}

// Requests on three nodes queue for one account while answers get lost, the
// cap changes, some give up, one node dies and Redis loses the queue: the
// account never runs more than its highest cap, and once the dead node's
// slots are reclaimed nothing is held or queued.
func TestAccountQueueChaos(t *testing.T) {
	e := newQueueEnv(t)
	e.a, e.b = e.node("a", SlotOptions{TTL: 20 * time.Second}), e.node("b", SlotOptions{TTL: 20 * time.Second})
	c := e.node("c", SlotOptions{TTL: 20 * time.Second})
	e.acquire(e.a, claim("warm", 1, ""), core.AdmissionGranted).Release()
	l := &lossy{every: 7}
	e.rdb.AddHook(l)
	ctx := context.Background()
	var limit, running, peak, granted, crashed atomic.Int32
	limit.Store(2)
	var dead atomic.Bool
	stop := make(chan struct{})
	// The clock runs 100x: waiters that stop asking go stale within the test.
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
				e.clock.Add(100 * time.Millisecond)
			}
		}
	}()
	var wg sync.WaitGroup
	for i := range 90 {
		wg.Go(func() {
			rnd := rand.New(rand.NewPCG(uint64(i), 1))
			q := []*AccountQueue{e.a, e.b, c}[i%3]
			cl := claim("r"+strconv.Itoa(i), 0, "")
			cl.MaxWaiting = 100
			patience := 1000
			if rnd.IntN(5) == 0 {
				patience = rnd.IntN(30)
			}
			for try := 0; ; try++ {
				if q == c && dead.Load() {
					crashed.Add(1)
					return // no Leave, no Release: the node is gone
				}
				if try == patience {
					q.Leave(cl)
					return
				}
				cl.Slots[0].Limit = int(limit.Load())
				adm, err := q.Acquire(ctx, cl)
				if err != nil {
					time.Sleep(time.Millisecond)
					continue
				}
				if adm.Ticket > 0 {
					cl.Ticket = adm.Ticket
				}
				if adm.Verdict != core.AdmissionGranted {
					time.Sleep(time.Duration(1+rnd.IntN(2)) * time.Millisecond)
					continue
				}
				n := running.Add(1)
				for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
				}
				time.Sleep(time.Millisecond)
				running.Add(-1)
				granted.Add(1)
				if q == c && dead.Load() {
					crashed.Add(1)
					return
				}
				adm.Release()
				return
			}
		})
	}
	for range 3 {
		time.Sleep(15 * time.Millisecond)
		limit.Store(5 - limit.Load()) // 2 <-> 3
	}
	dead.Store(true)
	time.Sleep(15 * time.Millisecond)
	_ = e.rdb.Del(ctx, queueKey, keyQueuedAccounts).Err()
	wg.Wait()
	close(stop)
	l.every = 0
	if p := peak.Load(); p > 3 || p == 0 {
		t.Fatalf("peak %d, cap at most 3", p)
	}
	t.Logf("granted %d, peak %d, node c died with %d", granted.Load(), peak.Load(), crashed.Load())
	// Node c is dead; the others live on and reclaim, and retry releases
	// whose answers got lost.
	e.clock.Add(DefaultNodeTTL + accountQueueStale)
	for _, q := range []*AccountQueue{e.a, e.b} {
		if err := q.s.node.(*Registry).Heartbeat(ctx); err != nil {
			t.Fatal(err)
		}
		if err := q.s.refresh(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.a.s.Reclaim(ctx); err != nil {
		t.Fatal(err)
	}
	if n := e.waiting(e.a); n != 0 {
		t.Fatalf("waiting %d", n)
	}
	if n := e.inUse("account"); n != 0 {
		t.Fatalf("account slots held: %d", n)
	}
	// Rows expire with the key on Redis; miniredis needs its clock moved.
	e.rdb.Del(ctx, queueKey)
	e.assertEmpty()
}
