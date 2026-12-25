package account

import (
	"context"
	"net"
	"strings"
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

// readCounter counts what is read of the accounts: cooldown keys and sets of
// rate counters (3 keys each).
type readCounter struct{ cooldowns, sets atomic.Int64 }

func (c *readCounter) DialHook(next redis.DialHook) redis.DialHook {
	return func(ctx context.Context, network, addr string) (net.Conn, error) { return next(ctx, network, addr) }
}

func (c *readCounter) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		err := next(ctx, cmd)
		if strings.HasPrefix(cmd.Name(), "eval") && err == nil {
			c.sets.Add(int64(cmd.Args()[2].(int)) / 3)
		}
		return err
	}
}

func (c *readCounter) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		for _, cmd := range cmds {
			if cmd.Name() == "pttl" {
				c.cooldowns.Add(1)
			}
		}
		return next(ctx, cmds)
	}
}

// sharedNode is a node's account service and limiter as the gateway gets
// them, with refs in group 1, on a fake local clock (testing/synctest): what
// it shares ages only while a test sleeps.
func sharedNode(rdb redis.UniversalClient, refs ...core.AccountRef) (*Service, *Limiter) {
	s := New(Deps{Redis: rdb})
	s.groups.Put(1, groupSnap{refs: refs})
	return s, NewLimiter(rdb).Shared()
}

func candidates(t *testing.T, s *Service) []int64 {
	t.Helper()
	refs, err := s.Candidates(t.Context(), 1, nil)
	require.NoError(t, err)
	out := []int64{}
	for _, r := range refs {
		out = append(out, r.ID)
	}
	return out
}

// However many requests pick at once, a node reads the cooldown and each set
// of counters of an account once.
func TestConcurrentRequestsReadEachAccountOnce(t *testing.T) {
	const accounts, requests = 1000, 100
	mr := miniredis.RunT(t)
	synctest.Test(t, func(t *testing.T) {
		rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
		defer rdb.Close()
		reads := &readCounter{}
		rdb.AddHook(reads)
		refs := make([]core.AccountRef, accounts)
		for i := range refs {
			refs[i] = core.AccountRef{ID: int64(i + 1), RPMLimit: 10, SPMLimit: 10}
		}
		s, l := sharedNode(rdb, refs...)
		pick := func() {
			got, err := s.Candidates(t.Context(), 1, nil)
			if err != nil || len(got) != accounts {
				t.Error(len(got), err)
			}
			if out, err := l.Exhausted(t.Context(), got, "m", "session"); err != nil || len(out) != 0 {
				t.Error(out, err)
			}
			if out, err := l.Usage(t.Context(), got); err != nil || len(out) != accounts {
				t.Error(len(out), err)
			}
			if out, err := l.ModelUsage(t.Context(), got, "m"); err != nil || len(out) != accounts {
				t.Error(len(out), err)
			}
		}
		for round := int64(1); round <= 2; round++ {
			var wg sync.WaitGroup
			for range requests {
				wg.Go(pick)
			}
			wg.Wait()
			require.EqualValues(t, round*accounts, reads.cooldowns.Load())
			require.EqualValues(t, round*2*accounts, reads.sets.Load(), "its own set and its model's")
			time.Sleep(snapshot.LiveAge + time.Millisecond)
		}
	})
}

// A cooldown this node sets or clears applies to its next request; another
// node's shows after snapshot.LiveAge at most.
func TestCooldownAppliesAtOnceOnItsNode(t *testing.T) {
	mr := miniredis.RunT(t)
	synctest.Test(t, func(t *testing.T) {
		rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
		defer rdb.Close()
		refs := []core.AccountRef{{ID: 1}, {ID: 2}}
		s, _ := sharedNode(rdb, refs...)
		other, _ := sharedNode(rdb, refs...)
		ctx := t.Context()
		// Redis has the real clock, the bubble another: a cooldown ends an
		// hour after the real now.
		now, err := rdb.Time(ctx).Result()
		require.NoError(t, err)
		cool := func() { require.NoError(t, s.SetCooldown(ctx, 1, now.Add(time.Hour), "limit: 429")) }

		require.Equal(t, []int64{1, 2}, candidates(t, s))
		require.Equal(t, []int64{1, 2}, candidates(t, other))
		cool()
		require.Equal(t, []int64{2}, candidates(t, s))
		resting, err := s.Resting(ctx, 1, nil)
		require.NoError(t, err)
		require.Len(t, resting, 1)
		require.Equal(t, []int64{1, 2}, candidates(t, other))
		time.Sleep(snapshot.LiveAge + time.Millisecond)
		require.Equal(t, []int64{2}, candidates(t, other))

		_, err = s.clearCooldown(ctx, 1)
		require.NoError(t, err)
		require.Equal(t, []int64{1, 2}, candidates(t, s))
		cool()
		require.Equal(t, []int64{2}, candidates(t, s))
		_, err = s.clearCooldownWithPrefix(ctx, 1, "limit", nil)
		require.NoError(t, err)
		require.Equal(t, []int64{1, 2}, candidates(t, s))
	})
}

// A cooldown that runs out while its account's state is shared ends then, not
// when the state is read again.
func TestSharedCooldownEndsOnTime(t *testing.T) {
	mr := miniredis.RunT(t)
	synctest.Test(t, func(t *testing.T) {
		rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
		defer rdb.Close()
		s, _ := sharedNode(rdb, core.AccountRef{ID: 1}, core.AccountRef{ID: 2})
		require.NoError(t, rdb.Set(t.Context(), cooldownKey(1), "x", snapshot.LiveAge/2).Err())
		require.NoError(t, rdb.Set(t.Context(), cooldownKey(2), "x", 0).Err())
		require.Empty(t, candidates(t, s))
		time.Sleep(snapshot.LiveAge / 2)
		require.Equal(t, []int64{1}, candidates(t, s), "a key without an expiry cools for good")
		resting, err := s.Resting(t.Context(), 1, nil)
		require.NoError(t, err)
		require.Len(t, resting, 1)
	})
}

// IsCoolingDown sees at once what another node did, and Candidates after it.
func TestIsCoolingDownIsNow(t *testing.T) {
	mr := miniredis.RunT(t)
	synctest.Test(t, func(t *testing.T) {
		rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
		defer rdb.Close()
		s, _ := sharedNode(rdb, core.AccountRef{ID: 1}, core.AccountRef{ID: 2})
		asks := func(want bool) {
			t.Helper()
			time.Sleep(time.Nanosecond) // the bubble's clock stands still: a read just made is not before now
			cooling, err := s.IsCoolingDown(t.Context(), 1)
			require.NoError(t, err)
			require.Equal(t, want, cooling)
		}
		require.Equal(t, []int64{1, 2}, candidates(t, s))
		require.NoError(t, rdb.Set(t.Context(), cooldownKey(1), "x", time.Minute).Err())
		require.Equal(t, []int64{1, 2}, candidates(t, s), "another node's cooldown shows later")
		asks(true)
		require.Equal(t, []int64{2}, candidates(t, s))
		require.NoError(t, rdb.Del(t.Context(), cooldownKey(1)).Err())
		require.Equal(t, []int64{2}, candidates(t, s))
		asks(false)
		require.Equal(t, []int64{1, 2}, candidates(t, s))
	})
}

// Another node ended the cooldown of the only account: the request gets it.
func TestCandidatesConfirmsThatAllCoolDown(t *testing.T) {
	mr := miniredis.RunT(t)
	synctest.Test(t, func(t *testing.T) {
		rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
		defer rdb.Close()
		s, _ := sharedNode(rdb, core.AccountRef{ID: 1})
		require.NoError(t, rdb.Set(t.Context(), cooldownKey(1), "x", time.Minute).Err())
		require.Empty(t, candidates(t, s))
		require.NoError(t, rdb.Del(t.Context(), cooldownKey(1)).Err())
		time.Sleep(time.Nanosecond) // the bubble's clock stands still: a read just made is not before now
		require.Equal(t, []int64{1}, candidates(t, s))
	})
}

// keepCooldowns makes the service of a database test share cooldowns for an
// hour, so that only an invalidation shows a change, and reads those of ids:
// all cooling.
func keepCooldowns(t *testing.T, s *Service, ids ...int64) {
	t.Helper()
	s.cooldowns = snapshot.NewShared(time.Hour, s.readCooldowns)
	require.NotContains(t, sharedCooldowns(t, s, ids...), false)
}

func sharedCooldowns(t *testing.T, s *Service, ids ...int64) []bool {
	t.Helper()
	refs := make([]core.AccountRef, len(ids))
	for i, id := range ids {
		refs[i].ID = id
	}
	out, err := s.coolingDown(t.Context(), refs, s.cooldowns.Get)
	require.NoError(t, err)
	return out
}

// Unread cooldowns leave every account a candidate, and Resting fails; the
// next request reads again.
func TestUnreadCooldowns(t *testing.T) {
	mr := miniredis.RunT(t)
	synctest.Test(t, func(t *testing.T) {
		rdb := redis.NewClient(&redis.Options{Addr: mr.Addr(), MaxRetries: -1})
		defer rdb.Close()
		s, _ := sharedNode(rdb, core.AccountRef{ID: 1}, core.AccountRef{ID: 2})
		require.NoError(t, mr.Set(cooldownKey(1), "x"))
		mr.SetError("ERR down")
		require.Equal(t, []int64{1, 2}, candidates(t, s))
		_, err := s.Resting(t.Context(), 1, nil)
		require.Error(t, err)
		mr.SetError("")
		require.Equal(t, []int64{2}, candidates(t, s))
	})
}
