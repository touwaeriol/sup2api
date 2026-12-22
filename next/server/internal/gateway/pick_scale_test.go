package gateway

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/cluster"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// roundTrips counts the commands and pipelines a Redis client sends.
type roundTrips struct{ n atomic.Int64 }

func (r *roundTrips) DialHook(next redis.DialHook) redis.DialHook { return next }
func (r *roundTrips) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error { r.n.Add(1); return next(ctx, cmd) }
}
func (r *roundTrips) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error { r.n.Add(1); return next(ctx, cmds) }
}

// countedQueue counts the admissions and list reads of a queue.
type countedQueue struct {
	core.AccountQueue
	acquires, lists atomic.Int64
}

func (q *countedQueue) Acquire(ctx context.Context, c core.AccountClaim) (core.Admission, error) {
	q.acquires.Add(1)
	return q.AccountQueue.Acquire(ctx, c)
}

func (q *countedQueue) Waiting(ctx context.Context) (map[int64]int, error) {
	q.lists.Add(1)
	return q.AccountQueue.Waiting(ctx)
}

// TestPickScale measures one request picking among 1000 accounts (or
// SUB2API_PICK_SCALE_ACCOUNTS) of one priority, each taking one request at a time: its latency through the
// gateway (local HTTP and upstream included) and the account queue's work, in
// four states of the accounts. It only reports. Off by default:
//
//	SUB2API_PICK_SCALE=1 TEST_REDIS_URL=redis://127.0.0.1:6379/15 \
//	  go test -run TestPickScale -v ./internal/gateway/
//
// Without TEST_REDIS_URL it runs on miniredis. It deletes the slot: and
// queue: keys of the database it uses: give it one of its own.
func TestPickScale(t *testing.T) {
	if os.Getenv("SUB2API_PICK_SCALE") == "" {
		t.Skip("set SUB2API_PICK_SCALE=1 to measure")
	}
	const requests = 200
	accounts := int64(1000)
	if n, err := strconv.ParseInt(os.Getenv("SUB2API_PICK_SCALE_ACCOUNTS"), 10, 64); err == nil && n > 3 {
		accounts = n
	}
	rdb := scaleRedis(t)
	trips := &roundTrips{}
	rdb.AddHook(trips)
	var queue *countedQueue
	var slots *cluster.Slots
	e := newEnv(t, func(e *env) {
		slots = cluster.NewSlots(rdb, fakeNode{}, cluster.SlotOptions{})
		queue = &countedQueue{AccountQueue: cluster.NewAccountQueue(slots)}
		e.cslots, e.cqueue = slots, queue
		for id := int64(4); id <= accounts; id++ {
			e.accounts.add(testGroup, id, 50, fmt.Sprintf("acc-%d", id))
		}
		for id := int64(1); id <= accounts; id++ {
			e.accounts.set(id, func(acc *core.Account) { acc.Priority, acc.MaxConcurrency = 50, 1 })
		}
	})
	// The shipped defaults: the sticky queue on, so unbound requests read the
	// list of queued accounts.
	e.setSettings(queueSettings(nil), StickySettings{})
	ids := make([]int64, int(accounts))
	for i := range ids {
		ids[i] = int64(i + 1)
	}
	shuffled := slices.Clone(ids)
	rand.New(rand.NewPCG(1, 2)).Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
	ctx := context.Background()
	var held []func()
	occupy := func(n int) {
		for _, id := range shuffled[:n] {
			release, ok, err := slots.Acquire(ctx, "account", id, 1, "outside")
			if err != nil || !ok {
				t.Fatal(ok, err)
			}
			held = append(held, release)
		}
	}
	var waiters []core.AccountClaim
	// The first accounts in the pick's order, so that leaving them out shows.
	// Each is free again once its waiter is in line.
	queueFor := func(n int) {
		for _, id := range ids[:n] {
			release, _, _ := slots.Acquire(ctx, "account", id, 1, "outside")
			c := core.AccountClaim{ID: fmt.Sprint("waiter-", id), AccountID: id, Slots: []core.SlotSpec{{Kind: "account", Limit: 1}}, MaxWaiting: 8}
			if adm, err := queue.Acquire(ctx, c); err != nil || adm.Ticket == 0 {
				t.Fatal(adm, err)
			}
			release()
			waiters = append(waiters, c)
		}
	}
	reset := func() {
		for _, r := range held {
			r()
		}
		for _, c := range waiters {
			queue.Leave(c)
		}
		held, waiters = nil, nil
	}
	cases := []struct {
		name  string
		setup func()
	}{
		{"all idle", func() {}},
		{"10 queued for", func() { queueFor(10) }},
		{"95% full", func() { occupy(int(accounts) * 95 / 100) }},
		{"all full", func() { occupy(int(accounts)) }},
	}
	t.Logf("%d accounts, %d requests per case, Redis %s", accounts, requests, rdb.Options().Addr)
	t.Logf("%-14s %8s %8s %8s %10s %10s %10s %12s", "case", "p50", "p95", "mean", "acquires", "lists", "redis rt", "script us/req")
	for _, tc := range cases {
		tc.setup()
		// The waiters do not ask again: the case ends before they go stale.
		var took []time.Duration
		trips.n.Store(0)
		queue.acquires.Store(0)
		queue.lists.Store(0)
		usec := redisUsec(t, rdb)
		for range requests {
			started := time.Now()
			r := e.messages(body(testModel, false))
			took = append(took, time.Since(started))
			if want := map[bool]int{true: 429, false: 200}[tc.name == "all full"]; r.status != want {
				t.Fatalf("%s: %d %s", tc.name, r.status, r.body)
			}
			e.record()
		}
		slices.Sort(took)
		var sum time.Duration
		for _, d := range took {
			sum += d
		}
		per := func(n int64) string { return fmt.Sprintf("%.1f", float64(n)/requests) }
		t.Logf("%-14s %8s %8s %8s %10s %10s %10s %12.0f", tc.name, took[len(took)/2].Round(time.Microsecond), took[len(took)*95/100].Round(time.Microsecond),
			(sum / requests).Round(time.Microsecond), per(queue.acquires.Load()), per(queue.lists.Load()), per(trips.n.Load()),
			(redisUsec(t, rdb)-usec)/requests)
		reset()
	}
}

// scaleRedis is the client of TEST_REDIS_URL, else of a miniredis, with the
// slot: and queue: keys cleared around the test.
func scaleRedis(t *testing.T) *redis.Client {
	url := os.Getenv("TEST_REDIS_URL")
	if url == "" {
		e := newEnv(t)
		return redis.NewClient(&redis.Options{Addr: e.mr.Addr()})
	}
	opts, err := redis.ParseURL(url)
	if err != nil {
		t.Fatal(err)
	}
	rdb := redis.NewClient(opts)
	clear := func() {
		ctx := context.Background()
		for _, pattern := range []string{"slot:*", "queue:*"} {
			keys, _ := rdb.Keys(ctx, pattern).Result()
			if len(keys) > 0 {
				rdb.Del(ctx, keys...)
			}
		}
	}
	clear()
	t.Cleanup(func() { clear(); _ = rdb.Close() })
	return rdb
}

// redisUsec is the time the server spent in scripts so far (INFO
// commandstats; the commands a script calls count inside it); miniredis
// reports none.
func redisUsec(t *testing.T, rdb *redis.Client) float64 {
	info, err := rdb.Info(context.Background(), "commandstats").Result()
	if err != nil {
		return 0
	}
	total := 0.0
	for line := range strings.SplitSeq(info, "\r\n") {
		_, stats, ok := strings.Cut(line, ":")
		if !ok || (!strings.HasPrefix(line, "cmdstat_evalsha:") && !strings.HasPrefix(line, "cmdstat_eval:")) {
			continue
		}
		for field := range strings.SplitSeq(stats, ",") {
			if v, ok := strings.CutPrefix(field, "usec="); ok {
				n, _ := strconv.ParseFloat(v, 64)
				total += n
			}
		}
	}
	return total
}
