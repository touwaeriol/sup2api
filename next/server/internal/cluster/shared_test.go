package cluster

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/snapshot"
)

// countReads counts the pipelines of ZCOUNT, the keys in them and the reads
// of the waiting list a client sends.
type countReads struct{ rounds, keys, lists atomic.Int64 }

func (r *countReads) DialHook(next redis.DialHook) redis.DialHook { return next }
func (r *countReads) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if cmd.Name() == "evalsha" && cmd.Args()[1] == waitingScript.Hash() {
			r.lists.Add(1)
		}
		return next(ctx, cmd)
	}
}
func (r *countReads) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		if cmds[0].Name() == "zcount" {
			r.rounds.Add(1)
			r.keys.Add(int64(len(cmds)))
		}
		return next(ctx, cmds)
	}
}

// sharedForAnHour is q as the gateway gets it, but sharing for an hour, so
// that only an invalidation shows a change.
func sharedForAnHour(q *AccountQueue) (*SharedSlots, *SharedQueue) {
	slots := q.s.Shared()
	slots.counts = snapshot.NewShared(time.Hour, q.s.count)
	queue := q.Shared(slots)
	queue.waiting = snapshot.NewShared(time.Hour, func(ctx context.Context, _ []struct{}) ([]map[int64]int, error) {
		w, err := q.Waiting(ctx)
		return []map[int64]int{w}, err
	})
	return slots, queue
}

func inUse(t *testing.T, read func(context.Context, string, []int64) (map[int64]int, error), kind string) int {
	t.Helper()
	got, err := read(t.Context(), kind, []int64{7})
	require.NoError(t, err)
	return got[7]
}

// InUseMany counts what InUse, a script, counts: the members that expire
// after now, on Redis's clock or a test's.
func TestInUseManyCountsTheUnexpired(t *testing.T) {
	ctx := t.Context()
	for name, own := range map[string]bool{"test clock": true, "redis clock": false} {
		t.Run(name, func(t *testing.T) {
			rdb := queueRedis(t)
			clock := newClock()
			opts := SlotOptions{}
			now, err := rdb.Time(ctx).Result()
			require.NoError(t, err)
			if own {
				clock.Add(-time.Hour)
				opts.Now, now = clock.Now, clock.Now()
			}
			s := NewSlots(rdb, newReg(rdb, clock, "node-a", "boot-a"), opts)
			at := float64(now.UnixMilli())
			require.NoError(t, rdb.ZAdd(ctx, SlotKey("account", 7), redis.Z{Score: at - 1, Member: "gone"}, redis.Z{Score: at, Member: "now"},
				redis.Z{Score: at + 60_000, Member: "one"}, redis.Z{Score: at + 90_000, Member: "two"}).Err())
			one, err := s.InUse(ctx, "account", 7)
			require.NoError(t, err)
			many, err := s.InUseMany(ctx, "account", []int64{70, 7, 7})
			require.NoError(t, err)
			require.Equal(t, map[int64]int{70: 0, 7: one}, many)
			require.Equal(t, 2, one)
		})
	}
	none, err := NewSlots(nil, nil, SlotOptions{}).InUseMany(ctx, "account", nil)
	require.NoError(t, err)
	require.Empty(t, none)
}

// However many requests look at once, a node counts the slots of each
// account once, and again once the counts are too old.
func TestConcurrentRequestsCountEachAccountOnce(t *testing.T) {
	const accounts, requests = 1000, 100
	mr := miniredis.RunT(t)
	synctest.Test(t, func(t *testing.T) {
		rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
		defer rdb.Close()
		reads := &countReads{}
		rdb.AddHook(reads)
		slots := NewSlots(rdb, nil, SlotOptions{}).Shared()
		ids := make([]int64, accounts)
		for i := range ids {
			ids[i] = int64(i + 1)
		}
		for round := int64(1); round <= 2; round++ {
			var wg sync.WaitGroup
			for range requests {
				wg.Go(func() {
					if got, err := slots.InUseMany(t.Context(), "account", ids); err != nil || len(got) != accounts {
						t.Error(len(got), err)
					}
				})
			}
			wg.Wait()
			require.EqualValues(t, round, reads.rounds.Load())
			require.EqualValues(t, round*accounts, reads.keys.Load())
			time.Sleep(snapshot.LiveAge + time.Millisecond)
		}
	})
}

// What another node frees shows in InUseNow at once, and in InUseMany from
// then on; the node's plain Slots are always exact.
func TestInUseNowSeesWhatInUseManyMisses(t *testing.T) {
	e := newQueueEnv(t)
	slots, _ := sharedForAnHour(e.a)
	free := e.acquire(e.b, claim("b", 1, ""), core.AdmissionGranted).Release
	require.Equal(t, 1, inUse(t, slots.InUseMany, "account"))
	free()
	require.Equal(t, 1, inUse(t, slots.InUseMany, "account"))
	require.Equal(t, 0, inUse(t, slots.Slots.InUseMany, "account"))
	require.Equal(t, 0, inUse(t, slots.InUseNow, "account"))
	require.Equal(t, 0, inUse(t, slots.InUseMany, "account"))
}

// A refusal the counts do not explain drops them; one they do explain, and a
// grant, leave them.
func TestRefusalDropsTheSharedCounts(t *testing.T) {
	e := newQueueEnv(t)
	slots, queue := sharedForAnHour(e.a)
	list := core.ModelLimitSlots("opus")
	require.Equal(t, 0, inUse(t, slots.InUseMany, "account")+inUse(t, slots.InUseMany, list))
	defer e.acquire(e.b, claim("b", 5, "opus"), core.AdmissionGranted).Release()
	adm, err := queue.Acquire(t.Context(), claim("a1", 5, ""))
	require.NoError(t, err)
	require.Equal(t, core.AdmissionGranted, adm.Verdict)
	defer adm.Release()
	require.Equal(t, 0, inUse(t, slots.InUseMany, "account")+inUse(t, slots.InUseMany, list))
	adm, err = queue.Acquire(t.Context(), claim("a2", 5, "opus"))
	require.NoError(t, err)
	require.Equal(t, core.AdmissionFull, adm.Verdict)
	require.Equal(t, 2, inUse(t, slots.InUseMany, "account"))
	require.Equal(t, 1, inUse(t, slots.InUseMany, list))

	reads := &countReads{}
	e.rdb.AddHook(reads)
	adm, err = queue.Acquire(t.Context(), claim("a3", 5, "opus"))
	require.NoError(t, err)
	require.Equal(t, core.AdmissionFull, adm.Verdict)
	require.Equal(t, 2, inUse(t, slots.InUseMany, "account"))
	require.Equal(t, 1, inUse(t, slots.InUseMany, list))
	require.Zero(t, reads.rounds.Load())
}

// The node's requests share the list of queued accounts; one joining or
// leaving a queue here shows at once.
func TestSharedWaitingList(t *testing.T) {
	e := newQueueEnv(t)
	_, queue := sharedForAnHour(e.a)
	waiting := func() int {
		w, err := queue.Waiting(t.Context())
		require.NoError(t, err)
		return w[7]
	}
	free := e.acquire(e.a, claim("holder", 1, ""), core.AdmissionGranted).Release
	require.Equal(t, 0, waiting())
	elsewhere := e.join(e.b, claim("b", 1, ""))
	require.Equal(t, 0, waiting(), "another node's shows later")
	now, err := queue.WaitingNow(t.Context())
	require.NoError(t, err)
	require.Equal(t, map[int64]int{7: 1}, now)
	require.Equal(t, 1, waiting(), "Waiting takes what WaitingNow read")
	mine := claim("a", 1, "")
	mine.MaxWaiting = 8
	adm, err := queue.Acquire(t.Context(), mine)
	require.NoError(t, err)
	mine.Ticket = adm.Ticket
	require.Equal(t, 2, waiting())
	e.b.Leave(elsewhere)

	reads := &countReads{}
	e.rdb.AddHook(reads)
	_, err = queue.Acquire(t.Context(), mine) // still waiting: nothing changed
	require.NoError(t, err)
	require.Equal(t, 2, waiting())
	require.Zero(t, reads.lists.Load())
	free()
	adm, err = queue.Acquire(t.Context(), mine)
	require.NoError(t, err)
	require.Equal(t, core.AdmissionGranted, adm.Verdict, fmt.Sprint(adm))
	defer adm.Release()
	require.Equal(t, 0, waiting())
}

// A failed read is told, not hidden behind the counts read before.
func TestSharedCountsFail(t *testing.T) {
	mr, rdb := newRedis(t)
	slots := NewSlots(rdb, nil, SlotOptions{}).Shared()
	mr.SetError("ERR down")
	_, err := slots.InUseMany(t.Context(), "account", []int64{7})
	require.Error(t, err)
	_, err = slots.InUseNow(t.Context(), "account", []int64{7})
	require.Error(t, err)
	mr.SetError("")
	require.Equal(t, 0, inUse(t, slots.InUseMany, "account"))
}
