package ratelimit

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// cmdLog keeps the names of the commands a client sends, one per round trip.
type cmdLog struct{ sent []string }

func (l *cmdLog) DialHook(next redis.DialHook) redis.DialHook { return next }
func (l *cmdLog) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		l.sent = append(l.sent, cmd.Name())
		return next(ctx, cmd)
	}
}
func (l *cmdLog) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		l.sent = append(l.sent, "pipeline")
		return next(ctx, cmds)
	}
}

// The scripts take their own time: every operation is one round trip, a read
// one per batch.
func TestRoundTrips(t *testing.T) {
	m, rdb, _ := newMinute(t, "account")
	ctx := t.Context()
	for _, s := range []*redis.Script{admit, settle, readWindows, release} {
		require.NoError(t, s.Load(ctx, rdb).Err())
	}
	log := &cmdLog{}
	rdb.AddHook(log)
	trips := func(n int, what string, run func()) {
		t.Helper()
		log.sent = nil
		run()
		want := make([]string, n)
		for i := range want {
			want[i] = "evalsha"
		}
		require.Equal(t, want, log.sent, what)
	}
	sets, session := []Limits{{ID: 1, RPM: 1, TPM: 100, SPM: 5}, {ID: 1, Sub: "m:a"}}, Session{Key: "s"}
	var hold core.RateHold
	trips(1, "admission", func() {
		var ok bool
		var err error
		hold, ok, _, err = m.ReserveAll(ctx, sets, session, 40)
		require.NoError(t, err)
		require.True(t, ok)
	})
	trips(1, "refusal", func() {
		_, ok, retry, err := m.ReserveAll(ctx, sets, session, 40)
		require.NoError(t, err)
		require.False(t, ok)
		require.Equal(t, 63*time.Second, retry)
	})
	trips(1, "settlement", func() { m.Settle(ctx, hold, 10) })
	trips(1, "release", func() { m.ReleaseSession(ctx, sets, session, hold.At) })
	trips(3, "read", func() {
		_, err := m.UsageOf(ctx, make([]Limits, 2*readBatch+1))
		require.NoError(t, err)
	})
}

// segmentsOf are the segments of the hash key.
func segmentsOf(t *testing.T, rdb redis.UniversalClient, key string) []string {
	t.Helper()
	out, err := rdb.HKeys(t.Context(), key).Result()
	require.NoError(t, err)
	return out
}

func segment(at time.Time, length time.Duration) string {
	return strconv.FormatInt(at.UnixMilli()/length.Milliseconds(), 10)
}

// A hold carries the very time its admission was counted by, to the
// millisecond: the server's, or the test clock's.
func TestHoldIsAtTheTimeOfTheScript(t *testing.T) {
	rdb, _ := testRedis(t)
	ctx := t.Context()
	m := NewMinute(rdb, "account")
	server := func() int64 {
		now, err := rdb.Time(ctx).Result()
		require.NoError(t, err)
		return now.UnixMilli()
	}
	before := server()
	hold, ok, _, err := m.Reserve(ctx, 1, 0, 100, 40)
	require.NoError(t, err)
	require.True(t, ok)
	require.GreaterOrEqual(t, hold.At.UnixMilli(), before)
	require.LessOrEqual(t, hold.At.UnixMilli(), server())
	require.Equal(t, []string{segment(hold.At, 3*time.Second)}, segmentsOf(t, rdb, Key("account", 1, Tokens)))

	clock := base.Add(2999 * time.Millisecond)
	m.Now = func() time.Time { return clock }
	hold, ok, _, err = m.Reserve(ctx, 2, 0, 100, 40)
	require.NoError(t, err)
	require.True(t, ok)
	require.True(t, hold.At.Equal(clock), hold.At)
	require.Equal(t, []string{segment(base, 3*time.Second)}, segmentsOf(t, rdb, Key("account", 2, Tokens)))
}

// On the server's own clock: what an admission counted is replaced and taken
// off where it was counted, in a later segment as well.
func TestRealTimeAcrossSegments(t *testing.T) {
	rdb, _ := testRedis(t)
	ctx := t.Context()
	m := NewMinute(rdb, "account")
	// Segments of the 1-second session window are 50 ms.
	own, once := []Limits{{ID: 1, TPM: 1000, SPM: 1, SPMWindow: 1}}, Session{Key: "req", Once: true}
	sessions, _ := SessionKeys("account", 1, "", 1)
	reserve := func() core.RateHold {
		t.Helper()
		hold, ok, _, err := m.ReserveAll(ctx, own, once, 100)
		require.NoError(t, err)
		require.True(t, ok)
		return hold
	}
	usage := func() core.RateUsage {
		t.Helper()
		u, err := m.UsageOf(ctx, own)
		require.NoError(t, err)
		return u[0]
	}

	first := reserve()
	require.Equal(t, []string{segment(first.At, 50*time.Millisecond)}, segmentsOf(t, rdb, sessions))
	time.Sleep(120 * time.Millisecond)
	_, ok, _, err := m.ReserveAll(ctx, own, once, 100)
	require.NoError(t, err)
	require.False(t, ok, "the session still counts two segments later")
	m.ReleaseSession(ctx, own, once, first.At)
	require.Zero(t, usage().Sessions)

	second := reserve()
	time.Sleep(1100 * time.Millisecond) // the session window and one segment
	require.Zero(t, usage().Sessions, "left by itself")
	third := reserve()
	m.ReleaseSession(ctx, own, once, second.At)
	require.EqualValues(t, 1, usage().Sessions, "a segment that left takes nothing off")

	// Settle once the 3-second segment of the last admission has ended.
	end := third.At.Truncate(3 * time.Second).Add(3 * time.Second)
	require.Eventually(t, func() bool { return rdb.Time(ctx).Val().After(end) }, 5*time.Second, 20*time.Millisecond)
	before := segmentsOf(t, rdb, Key("account", 1, Tokens))
	m.Settle(ctx, first, 10)
	m.Settle(ctx, second, 250)
	m.Settle(ctx, third, 40)
	require.EqualValues(t, 300, usage().TPM)
	require.EqualValues(t, 3, usage().RPM)
	require.ElementsMatch(t, before, segmentsOf(t, rdb, Key("account", 1, Tokens)), "settled where they were reserved")
}
