package cluster

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// TestAccountQueueRedisLoad measures what 100 accounts with full queues (8
// waiters each, every account at its cap of 1 the whole time) cost Redis:
// the waiters ask at the gateway's pace (100ms per place ahead, up to 500ms).
// It only reports. Off by default; it flushes the database it is given:
//
//	SUB2API_QUEUE_LOAD=1 TEST_REDIS_URL=redis://127.0.0.1:6379/15 \
//	  go test -run TestAccountQueueRedisLoad -v ./internal/cluster/
func TestAccountQueueRedisLoad(t *testing.T) {
	url := os.Getenv("TEST_REDIS_URL")
	if os.Getenv("SUB2API_QUEUE_LOAD") == "" || url == "" {
		t.Skip("set SUB2API_QUEUE_LOAD=1 and TEST_REDIS_URL to measure")
	}
	const accounts, waiters, run = 100, 8, 10 * time.Second
	opts, err := redis.ParseURL(url)
	if err != nil {
		t.Fatal(err)
	}
	opts.PoolSize = 200
	rdb := redis.NewClient(opts)
	ctx := context.Background()
	rdb.FlushDB(ctx)
	t.Cleanup(func() { rdb.FlushDB(ctx); _ = rdb.Close() })
	c := newClock()
	q := NewAccountQueue(NewSlots(rdb, newReg(rdb, c, "node-a", "boot-a"), SlotOptions{}))
	for id := int64(1); id <= accounts; id++ {
		hold := core.AccountClaim{ID: fmt.Sprint("hold-", id), AccountID: id, Slots: []core.SlotSpec{{Kind: "account", Limit: 1}}}
		if adm, err := q.Acquire(ctx, hold); err != nil || adm.Verdict != core.AdmissionGranted {
			t.Fatal(adm, err)
		}
	}
	before := redisStats(t, rdb)
	var asks, failures atomic.Int64
	var wg sync.WaitGroup
	deadline := time.Now().Add(run)
	for id := int64(1); id <= accounts; id++ {
		for w := range waiters {
			wg.Go(func() {
				claim := core.AccountClaim{ID: fmt.Sprint("w-", id, "-", w), AccountID: id,
					Slots: []core.SlotSpec{{Kind: "account", Limit: 1}}, MaxWaiting: waiters}
				defer q.Leave(claim)
				for time.Now().Before(deadline) {
					adm, err := q.Acquire(ctx, claim)
					asks.Add(1)
					pace := 500 * time.Millisecond
					if err != nil {
						failures.Add(1)
					} else {
						claim.Ticket = max(claim.Ticket, adm.Ticket)
						pace = min(time.Duration(adm.Ahead+1)*100*time.Millisecond, pace)
					}
					time.Sleep(pace)
				}
			})
		}
	}
	wg.Wait()
	after := redisStats(t, rdb)
	secs := run.Seconds()
	t.Logf("%d accounts x %d waiters for %v: %.0f asks/s (%d failed), Redis %.0f commands/s, CPU %.1f%% of a core, %.0f us per script call",
		accounts, waiters, run, float64(asks.Load())/secs, failures.Load(),
		(after.commands-before.commands)/secs, (after.cpu-before.cpu)/secs*100,
		(after.scriptUsec-before.scriptUsec)/max(after.scriptCalls-before.scriptCalls, 1))
}

type redisStat struct{ commands, cpu, scriptUsec, scriptCalls float64 }

// redisStats reads the counters of INFO stats, cpu and commandstats.
func redisStats(t *testing.T, rdb *redis.Client) redisStat {
	t.Helper()
	info, err := rdb.Info(context.Background(), "stats", "cpu", "commandstats").Result()
	if err != nil {
		t.Fatal(err)
	}
	var s redisStat
	for line := range strings.SplitSeq(info, "\r\n") {
		k, v, _ := strings.Cut(line, ":")
		f, _ := strconv.ParseFloat(v, 64)
		switch k {
		case "total_commands_processed":
			s.commands = f
		case "used_cpu_sys", "used_cpu_user":
			s.cpu += f
		case "cmdstat_evalsha", "cmdstat_eval":
			for field := range strings.SplitSeq(v, ",") {
				name, val, _ := strings.Cut(field, "=")
				n, _ := strconv.ParseFloat(val, 64)
				switch name {
				case "calls":
					s.scriptCalls += n
				case "usec":
					s.scriptUsec += n
				}
			}
		}
	}
	return s
}
