package ratelimit

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/snapshot"
)

// sharedTest runs run with the node's shared copy of a scope and another
// node's Minute of it, on a fake local clock: shared counts age only while a
// test sleeps.
func sharedTest(t *testing.T, run func(t *testing.T, mr *miniredis.Miniredis, node, other *Minute)) {
	t.Helper()
	mr := miniredis.RunT(t)
	mr.SetTime(base)
	synctest.Test(t, func(t *testing.T) {
		rdb := redis.NewClient(&redis.Options{Addr: mr.Addr(), MaxRetries: -1})
		defer rdb.Close()
		run(t, mr, NewMinute(rdb, "account").Shared(), NewMinute(rdb, "account"))
	})
}

func requests(t *testing.T, m *Minute, id int64) int64 {
	t.Helper()
	u, err := m.Usage(t.Context(), []int64{id})
	require.NoError(t, err)
	return u[id].RPM
}

func reached(t *testing.T, m *Minute, l Limits, s Session) bool {
	t.Helper()
	out, err := m.Reached(t.Context(), []Limits{l}, s)
	require.NoError(t, err)
	return out[l.ID]
}

func admit1(t *testing.T, m *Minute, l Limits, s Session, tokens int64) (core.RateHold, bool) {
	t.Helper()
	hold, ok, _, err := m.ReserveAll(t.Context(), []Limits{l}, s, tokens)
	require.NoError(t, err)
	return hold, ok
}

func TestSharedCountsAreAtMostAMomentOld(t *testing.T) {
	sharedTest(t, func(t *testing.T, _ *miniredis.Miniredis, node, other *Minute) {
		require.EqualValues(t, 0, requests(t, node, 1))
		_, ok := admit1(t, other, Limits{ID: 1}, Session{}, 0)
		require.True(t, ok)
		require.EqualValues(t, 0, requests(t, node, 1))
		require.EqualValues(t, 1, requests(t, other, 1), "only the copy shares its reads")
		// A cap is not part of what is shared: it applies at once.
		require.False(t, reached(t, node, Limits{ID: 1, RPM: 1}, Session{}))
		time.Sleep(snapshot.LiveAge + time.Millisecond)
		require.EqualValues(t, 1, requests(t, node, 1))
		require.True(t, reached(t, node, Limits{ID: 1, RPM: 1}, Session{}))
		require.False(t, reached(t, node, Limits{ID: 1, RPM: 2}, Session{}))
	})
}

// A refusal tells that the shared counts are behind: the next reader sees
// what refused it.
func TestSharedCountsDropOnRefusal(t *testing.T) {
	sharedTest(t, func(t *testing.T, _ *miniredis.Miniredis, node, other *Minute) {
		own := Limits{ID: 1, RPM: 1}
		require.False(t, reached(t, node, own, Session{}))
		_, ok := admit1(t, other, own, Session{}, 0)
		require.True(t, ok)
		require.False(t, reached(t, node, own, Session{}))
		_, ok = admit1(t, node, own, Session{}, 0)
		require.False(t, ok, "Redis has the last word")
		require.True(t, reached(t, node, own, Session{}))
	})
}

// At its SPM a set passes the sessions it holds and refuses new ones,
// whichever of them the shared counts were read for.
func TestSharedSessionsAtTheCap(t *testing.T) {
	sharedTest(t, func(t *testing.T, _ *miniredis.Miniredis, node, _ *Minute) {
		own := Limits{ID: 1, SPM: 1}
		_, ok := admit1(t, node, own, Session{Key: "held"}, 0)
		require.True(t, ok)
		for range 2 {
			require.True(t, reached(t, node, own, Session{Key: "new"}))
			require.False(t, reached(t, node, own, Session{Key: "held"}))
			require.True(t, reached(t, node, own, Session{Key: "held", Once: true}))
			require.False(t, reached(t, node, own, Session{}))
		}
	})
}

// What a failed attempt gives back shows at once: its retry on the same
// subject is not refused for the session or the tokens it held itself.
func TestSharedCountsDropWhatIsGivenBack(t *testing.T) {
	sharedTest(t, func(t *testing.T, _ *miniredis.Miniredis, node, _ *Minute) {
		for _, window := range []int{0, 300} {
			own, once := Limits{ID: 1, SPM: 1, SPMWindow: window}, Session{Key: "req", Once: true}
			hold, ok := admit1(t, node, own, once, 0)
			require.True(t, ok)
			require.True(t, reached(t, node, own, once))
			node.ReleaseSession(t.Context(), []Limits{own}, once, hold.At)
			require.False(t, reached(t, node, own, once))

			own = Limits{ID: 2, TPM: 10, SPMWindow: window}
			hold, ok = admit1(t, node, own, Session{}, 50)
			require.True(t, ok)
			require.True(t, reached(t, node, own, Session{}))
			node.Settle(t.Context(), hold, 0)
			require.False(t, reached(t, node, own, Session{}))
		}
	})
}

func TestSharedReadFailureIsReportedAndNotKept(t *testing.T) {
	sharedTest(t, func(t *testing.T, mr *miniredis.Miniredis, node, _ *Minute) {
		own := Limits{ID: 1, RPM: 1, SPM: 1}
		_, ok := admit1(t, node, own, Session{Key: "a"}, 0)
		require.True(t, ok)
		mr.SetError("ERR down")
		out, err := node.Reached(t.Context(), []Limits{own}, Session{})
		require.Error(t, err)
		require.Empty(t, out)
		_, err = node.UsageOf(t.Context(), []Limits{own})
		require.Error(t, err)
		mr.SetError("")
		require.True(t, reached(t, node, own, Session{}))
		// The counts are shared, the session's own question cannot be answered.
		mr.SetError("ERR down")
		out, err = node.Reached(t.Context(), []Limits{{ID: 1, SPM: 1}}, Session{Key: "a"})
		require.Error(t, err)
		require.Empty(t, out)
	})
}

// ReachedNow sees what the shared counts miss, and leaves it to the readers
// after it.
func TestReachedNow(t *testing.T) {
	sharedTest(t, func(t *testing.T, _ *miniredis.Miniredis, node, other *Minute) {
		own := Limits{ID: 1, TPM: 100}
		hold, ok := admit1(t, node, own, Session{}, 100)
		require.True(t, ok)
		require.True(t, reached(t, node, own, Session{}))
		node.Settle(t.Context(), hold, 5)
		require.True(t, reached(t, node, own, Session{}), "a settlement drops nothing")
		time.Sleep(time.Nanosecond) // the fake clock stands still: a read just made is not before now
		for _, m := range []*Minute{node, other} {
			out, err := m.ReachedNow(t.Context(), []Limits{own}, Session{})
			require.NoError(t, err)
			require.False(t, out[1])
		}
		require.False(t, reached(t, node, own, Session{}))

		spm := Limits{ID: 2, SPM: 1}
		_, ok = admit1(t, other, spm, Session{Key: "held"}, 0)
		require.True(t, ok)
		for key, want := range map[string]bool{"held": false, "new": true} {
			out, err := node.ReachedNow(t.Context(), []Limits{spm}, Session{Key: key})
			require.NoError(t, err)
			require.Equal(t, want, out[2], key)
		}
	})
}
