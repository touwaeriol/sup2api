package gateway

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/cluster"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

type pickNode string

func (n pickNode) NodeID() string { return "node-" + string(n) }
func (n pickNode) BootID() string { return "boot-" + string(n) }

// pickSlots are a gateway's slots, whose first look at the counts a test can
// fail or replace by an outdated one.
type pickSlots struct {
	*cluster.SharedSlots
	stale map[int64]int // what InUseMany says of any kind, when set
	err   error         // what both reads fail with
	looks atomic.Int64
}

func (s *pickSlots) InUseMany(ctx context.Context, kind string, ids []int64) (map[int64]int, error) {
	s.looks.Add(1)
	if s.stale != nil || s.err != nil {
		return s.stale, s.err
	}
	return s.SharedSlots.InUseMany(ctx, kind, ids)
}

func (s *pickSlots) InUseNow(ctx context.Context, kind string, ids []int64) (map[int64]int, error) {
	s.looks.Add(1)
	if s.err != nil {
		return nil, s.err
	}
	return s.SharedSlots.InUseNow(ctx, kind, ids)
}

// holders counts what the gateways hold of each account, so that going over
// a cap shows whenever it happens.
type holders struct {
	mu        sync.Mutex
	held, max map[int64]int
}

func (h *holders) add(id int64, n int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.held == nil {
		h.held, h.max = map[int64]int{}, map[int64]int{}
	}
	h.held[id] += n
	h.max[id] = max(h.max[id], h.held[id])
}

// pickQueue counts the tries of a gateway and what they were granted.
type pickQueue struct {
	core.AccountQueue
	tries   atomic.Int64
	holders *holders
	// together, when set, holds the first try of each request until all came.
	together *barrier
}

type barrier struct {
	left atomic.Int64
	open chan struct{}
}

func newBarrier(n int64) *barrier {
	b := &barrier{open: make(chan struct{})}
	b.left.Store(n)
	return b
}

func (b *barrier) wait() {
	if b.left.Add(-1) == 0 {
		close(b.open)
	}
	<-b.open
}

func (q *pickQueue) Acquire(ctx context.Context, claim core.AccountClaim) (core.Admission, error) {
	q.tries.Add(1)
	if q.together != nil {
		q.together.wait()
	}
	adm, err := q.AccountQueue.Acquire(ctx, claim)
	if adm.Verdict != core.AdmissionGranted {
		return adm, err
	}
	q.holders.add(claim.AccountID, 1)
	release, once := adm.Release, sync.Once{}
	adm.Release = func() {
		once.Do(func() { q.holders.add(claim.AccountID, -1) })
		release()
	}
	return adm, err
}

// countReads counts the reads of the slots in use a Redis client sends and
// its scripts.
type countReads struct{ rounds, scripts atomic.Int64 }

func (r *countReads) DialHook(next redis.DialHook) redis.DialHook { return next }
func (r *countReads) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if strings.HasPrefix(cmd.Name(), "eval") {
			r.scripts.Add(1)
		}
		return next(ctx, cmd)
	}
}
func (r *countReads) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		if cmds[0].Name() == "zcount" {
			r.rounds.Add(1)
		}
		return next(ctx, cmds)
	}
}

type pickEnv struct {
	*env
	slots   *pickSlots
	queue   *pickQueue
	holders *holders
}

// newPickEnv is a gateway on node with accounts 1..n of one priority and
// cap limit, whose slots are in rdb.
func newPickEnv(t *testing.T, rdb *redis.Client, node pickNode, n int64, limit int) *pickEnv {
	shared, queue := clusterQueue(rdb, node)
	p := &pickEnv{slots: &pickSlots{SharedSlots: shared}, holders: &holders{}}
	p.queue = &pickQueue{AccountQueue: queue, holders: p.holders}
	p.env = newEnv(t, func(e *env) {
		e.cslots, e.cqueue = p.slots, p.queue
		for id := int64(4); id <= n; id++ {
			e.accounts.add(testGroup, id, 50, fmt.Sprint("acc-", id))
		}
		for id := range e.accounts.accounts {
			e.accounts.set(id, func(acc *core.Account) {
				acc.Priority, acc.MaxConcurrency = 50, limit
			})
		}
		e.accounts.groups[testGroup] = upTo(n)
	})
	p.setSettings(queueSettings(nil), StickySettings{})
	p.gw.randFloat = rand.Float64
	return p
}

// elsewhere is the slots of another node on rdb.
func elsewhere(rdb *redis.Client) *cluster.Slots {
	return cluster.NewSlots(rdb, pickNode("other"), cluster.SlotOptions{})
}

// fill takes a slot of kind on each account of ids on another node.
func fill(t *testing.T, rdb *redis.Client, kind string, ids ...int64) map[int64]func() {
	t.Helper()
	free := map[int64]func(){}
	for _, id := range ids {
		release, ok, err := elsewhere(rdb).Acquire(t.Context(), kind, id, 1, "outside")
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		free[id] = release
	}
	return free
}

func upTo(n int64) []int64 {
	ids := make([]int64, n)
	for i := range ids {
		ids[i] = int64(i + 1)
	}
	return ids
}

// burst sends n requests at once and counts their answers by status.
func (p *pickEnv) burst(n int) map[int]int {
	p.t.Helper()
	var mu sync.Mutex
	var wg sync.WaitGroup
	got := map[int]int{}
	for range n {
		wg.Go(func() {
			r := p.messages(body(testModel, false))
			mu.Lock()
			defer mu.Unlock()
			got[r.status]++
		})
	}
	for range n {
		p.record() // the settler keeps only so many
	}
	wg.Wait()
	return got
}

// assertReleased waits until nothing is in use on accounts 1..n.
func assertReleased(t *testing.T, rdb *redis.Client, n int64) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		used, err := elsewhere(rdb).InUseMany(t.Context(), "account", upTo(n))
		if err != nil {
			t.Fatal(err)
		}
		total := 0
		for _, u := range used {
			total += u
		}
		if total == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d slots left", total)
		}
		time.Sleep(time.Millisecond)
	}
}

// A request whose first account has room costs what it did: one try, and no
// look at the slots in use.
func TestPickWithRoomReadsNoCounts(t *testing.T) {
	rdb := scaleRedis(t)
	p := newPickEnv(t, rdb, "a", 20, 1)
	if r := p.messages(body(testModel, false)); r.status != 200 { // loads the scripts
		t.Fatalf("%d %s", r.status, r.body)
	}
	p.record()
	assertReleased(t, rdb, 20)
	reads := &countReads{}
	rdb.AddHook(reads)
	p.queue.tries.Store(0)
	if r := p.messages(body(testModel, false)); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	p.record()
	if tries, looks := p.queue.tries.Load(), p.slots.looks.Load(); tries != 1 || looks != 0 || reads.rounds.Load() != 0 {
		t.Fatalf("%d tries, %d looks, %d reads", tries, looks, reads.rounds.Load())
	}
	// The key's slot, the account's, and the list of queued accounts, which
	// the request before may have read for this one.
	if n := reads.scripts.Load(); n > 3 {
		t.Fatalf("%d scripts", n)
	}
}

// The shared counts still say full although another node just freed a slot:
// the request takes it instead of answering 429.
func TestPickTakesASlotFreedElsewhere(t *testing.T) {
	rdb := scaleRedis(t)
	p := newPickEnv(t, rdb, "a", 20, 1)
	free := fill(t, rdb, "account", upTo(20)...)
	p.slots.stale = map[int64]int{}
	for _, id := range upTo(20) {
		p.slots.stale[id] = 1
	}
	if r := p.messages(body(testModel, false)); r.status != 429 {
		t.Fatalf("all full: %d %s", r.status, r.body)
	}
	p.record()
	free[7]()
	if r := p.messages(body(testModel, false)); r.status != 200 || p.up.last().key != "acc-7" {
		t.Fatalf("%d %s", r.status, r.body)
	}
}

// With every account full, requests are told so after a few tries each, and
// one look at the counts serves many of them.
func TestPickAllFullIsCheap(t *testing.T) {
	const accounts, requests = 1000, 100
	rdb := scaleRedis(t)
	p := newPickEnv(t, rdb, "a", accounts, 1)
	fill(t, rdb, "account", upTo(accounts)...)
	reads := &countReads{}
	rdb.AddHook(reads)
	p.queue.together = newBarrier(requests)
	if got := p.burst(requests); got[429] != requests {
		t.Fatalf("answers %v", got)
	}
	tries, rounds := p.queue.tries.Load(), reads.rounds.Load()
	t.Logf("%d tries, %d reads of the slots in use", tries, rounds)
	if tries > 3*requests || rounds > requests/4 {
		t.Fatalf("%d tries, %d reads of the slots in use for %d requests", tries, rounds, requests)
	}
}

// As many requests as there are slots left among a thousand full accounts
// all get one, and no account takes more than its cap.
func TestPickFindsTheLastSlots(t *testing.T) {
	const accounts, room = 1000, 10
	rdb := scaleRedis(t)
	p := newPickEnv(t, rdb, "a", accounts, 1)
	free := fill(t, rdb, "account", upTo(accounts)...)
	for i := range int64(room) {
		id := i*97 + 5
		free[id]()
		p.up.set(fmt.Sprint("acc-", id), &upstreamRule{delay: 50 * time.Millisecond})
	}
	if got := p.burst(room); got[200] != room {
		t.Fatalf("answers %v", got)
	}
	for id, n := range p.holders.max {
		if n > 1 {
			t.Fatalf("account %d had %d requests", id, n)
		}
	}
}

// Two nodes under more load than the accounts take never go over a cap, and
// leave nothing in use.
func TestPickOnTwoNodesKeepsTheCaps(t *testing.T) {
	const accounts, limit, requests = 10, 2, 150
	rdb := scaleRedis(t)
	a, b := newPickEnv(t, rdb, "a", accounts, limit), newPickEnv(t, rdb, "b", accounts, limit)
	b.queue.holders = a.holders
	for _, p := range []*pickEnv{a, b} {
		for _, id := range upTo(accounts) {
			p.up.set(fmt.Sprint("acc-", id), &upstreamRule{delay: 100 * time.Millisecond})
		}
	}
	var wg sync.WaitGroup
	var served atomic.Int64
	for _, p := range []*pickEnv{a, b} {
		wg.Go(func() {
			got := p.burst(requests)
			t.Logf("answers %v", got)
			served.Add(int64(got[200]))
			if got[200]+got[429] != requests {
				t.Errorf("answers %v", got)
			}
		})
	}
	wg.Wait()
	// Busy means that every account was full, so each took its cap at least.
	if n := served.Load(); n < accounts*limit {
		t.Fatalf("%d requests served", n)
	}
	for id, n := range a.holders.max {
		if n > limit {
			t.Fatalf("account %d had %d requests", id, n)
		}
	}
	assertReleased(t, rdb, accounts)
}

// A model list at its cap keeps only its own models off accounts with room.
func TestPickModelListFull(t *testing.T) {
	rdb := scaleRedis(t)
	p := newPickEnv(t, rdb, "a", 20, 5)
	list := core.ModelLimit{Models: []string{testModel}, MaxConcurrency: 1}
	for _, id := range upTo(20) {
		p.accounts.set(id, func(acc *core.Account) { acc.ModelLimits = []core.ModelLimit{list} })
	}
	free := fill(t, rdb, core.ModelLimitSlots(list.Key()), upTo(20)...)
	if r := p.messages(body(testModel, false)); r.status != 429 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	if n := p.queue.tries.Load(); n != 2 {
		t.Fatalf("%d tries", n)
	}
	for _, s := range p.record().Scheduling.Skipped {
		if s.Reason != core.SchedConcurrencyFull {
			t.Fatalf("skipped %+v", s)
		}
	}
	p.pricer.rules["other-model"] = p.pricer.rules[testModel]
	if r := p.messages(body("other-model", false)); r.status != 200 {
		t.Fatalf("other model: %d %s", r.status, r.body)
	}
	p.record()
	free[13]()
	if r := p.messages(body(testModel, false)); r.status != 200 || p.up.last().key != "acc-13" {
		t.Fatalf("list freed: %d %s", r.status, r.body)
	}
}

// In a small group the request goes to the first account with room, whatever
// the shared counts say: what trying each in turn gives.
func TestPickInASmallGroup(t *testing.T) {
	for n := int64(1); n <= 3; n++ {
		for taken := range 1 << n {
			t.Run(fmt.Sprintf("%d accounts, taken %03b", n, taken), func(t *testing.T) {
				rdb := scaleRedis(t)
				p := newPickEnv(t, rdb, "a", n, 1)
				p.gw.randFloat = func() float64 { return 0 }
				p.slots.stale = map[int64]int{1: 1, 2: 1, 3: 1}
				want := ""
				for id := n; id >= 1; id-- {
					if taken&(1<<(id-1)) == 0 {
						want = fmt.Sprint("acc-", id)
						continue
					}
					fill(t, rdb, "account", id)
				}
				r := p.messages(body(testModel, false))
				if want == "" {
					if r.status != 429 {
						t.Fatalf("%d %s", r.status, r.body)
					}
					return
				}
				if r.status != 200 || p.up.last().key != want {
					t.Fatalf("%d by %s, want %s", r.status, p.up.last().key, want)
				}
			})
		}
	}
}

// When the slots in use cannot be read, every account is tried: a failed
// read is no reason to answer busy.
func TestPickTriesEachWhenCountsFail(t *testing.T) {
	rdb := scaleRedis(t)
	p := newPickEnv(t, rdb, "a", 20, 1)
	p.gw.randFloat = func() float64 { return 0 }
	p.slots.err = errors.New("redis down")
	free := fill(t, rdb, "account", upTo(20)...)
	if r := p.messages(body(testModel, false)); r.status != 429 || p.queue.tries.Load() != 20 {
		t.Fatalf("%d after %d tries", r.status, p.queue.tries.Load())
	}
	p.record()
	free[20]()
	if r := p.messages(body(testModel, false)); r.status != 200 || p.up.last().key != "acc-20" {
		t.Fatalf("%d %s", r.status, r.body)
	}
}
