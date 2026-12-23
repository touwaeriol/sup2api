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

func reachedNow(t *testing.T, m *Minute, l Limits, s Session) bool {
	t.Helper()
	time.Sleep(time.Nanosecond) // the fake clock stands still: a read just made is not before now
	out, err := m.ReachedNow(t.Context(), []Limits{l}, s)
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

// At its SPM a set is reached for every session by the shared counts; asked
// now, it passes those it holds.
func TestSharedSessionsAtTheCap(t *testing.T) {
	sharedTest(t, func(t *testing.T, _ *miniredis.Miniredis, node, _ *Minute) {
		own := Limits{ID: 1, SPM: 1}
		_, ok := admit1(t, node, own, Session{Key: "held"}, 0)
		require.True(t, ok)
		for range 2 {
			require.True(t, reached(t, node, own, Session{Key: "new"}))
			require.True(t, reached(t, node, own, Session{Key: "held"}))
			require.False(t, reached(t, node, own, Session{}))
			require.True(t, reachedNow(t, node, own, Session{Key: "new"}))
			require.False(t, reachedNow(t, node, own, Session{Key: "held"}))
			require.True(t, reachedNow(t, node, own, Session{Key: "held", Once: true}))
			require.False(t, reachedNow(t, node, own, Session{}))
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
		mr.SetError("ERR down")
		require.True(t, reached(t, node, Limits{ID: 1, SPM: 1}, Session{Key: "a"}), "the shared counts still serve")
		time.Sleep(time.Nanosecond)
		out, err = node.ReachedNow(t.Context(), []Limits{{ID: 1, SPM: 1}}, Session{Key: "a"})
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
		require.False(t, reachedNow(t, node, own, Session{}))
		require.False(t, reachedNow(t, other, own, Session{}))
		require.False(t, reached(t, node, own, Session{}))

		spm := Limits{ID: 2, SPM: 1}
		_, ok = admit1(t, other, spm, Session{Key: "held"}, 0)
		require.True(t, ok)
		for key, want := range map[string]bool{"held": false, "new": true} {
			require.Equal(t, want, reachedNow(t, node, spm, Session{Key: key}), key)
		}
	})
}

// Whether a set holds a session is judged as admission judges it, by the
// segment the session was last seen in, on Redis's clock or a test's.
func TestHoldingFollowsAdmission(t *testing.T) {
	for _, window := range []int{0, 300} {
		m, _, at := newMinute(t, "account")
		own := Limits{ID: 1, SPM: 1, SPMWindow: window}
		length := time.Duration(own.sessionWindow()) * time.Second
		_, ok := admit1(t, m, own, Session{Key: "held"}, 0)
		require.True(t, ok)
		for _, after := range []time.Duration{0, length - time.Millisecond, length, length + length/Segments - time.Millisecond, length + length/Segments} {
			at(after)
			held, err := m.holding(t.Context(), []Limits{own, {ID: 2, SPM: 1}}, "held")
			require.NoError(t, err)
			require.Equal(t, []bool{after < length+length/Segments, false}, held, after)
		}
	}
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()
	mr.SetTime(base)
	m, own := NewMinute(rdb, "account"), Limits{ID: 1, SPM: 1}
	_, ok := admit1(t, m, own, Session{Key: "held"}, 0)
	require.True(t, ok)
	require.False(t, reachedNow(t, m, own, Session{Key: "held"}))
	mr.SetTime(base.Add(2 * time.Minute))
	held, err := m.holding(t.Context(), []Limits{own}, "held")
	require.NoError(t, err)
	require.Equal(t, []bool{false}, held)
}
