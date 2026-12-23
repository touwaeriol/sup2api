package account

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// scriptLog counts the commands sent by name; with loseAfter > 0 the server
// loses its scripts after that many commands of the next pipeline.
type scriptLog struct {
	server    *redis.Client
	sent      map[string]int
	loseAfter int
}

func (l *scriptLog) DialHook(next redis.DialHook) redis.DialHook { return next }
func (l *scriptLog) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		l.sent[cmd.Name()]++
		return next(ctx, cmd)
	}
}
func (l *scriptLog) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		for _, cmd := range cmds {
			l.sent[cmd.Name()]++
		}
		n := l.loseAfter
		if n == 0 || cmds[0].Name() != "evalsha" {
			return next(ctx, cmds)
		}
		l.loseAfter = 0
		first := next(ctx, slices.Clone(cmds[:n]))
		if err := l.server.ScriptFlush(ctx).Err(); err != nil {
			return err
		}
		if err := next(ctx, slices.Clone(cmds[n:])); first == nil {
			return err
		}
		return first
	}
}

// The statistics are sent by digest. A server that lost the script, before a
// batch or in the middle of one, still counts every sample exactly once.
func TestStatsScriptIsLoadedAgain(t *testing.T) {
	mr := miniredis.RunT(t)
	server := redis.NewClient(&redis.Options{Addr: mr.Addr(), MaxRetries: -1})
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr(), MaxRetries: -1})
	t.Cleanup(func() { _, _ = server.Close(), rdb.Close() })
	now := time.Date(2026, 10, 1, 12, 0, 30, 0, time.UTC)
	mr.SetTime(now)
	log := &scriptLog{server: server}
	rdb.AddHook(log)
	s := NewStats(rdb, nil, nil, nil)
	s.now = func() time.Time { return now }
	ctx := t.Context()

	total := 0
	flush := func(name string, evalsha, load int) {
		t.Helper()
		log.sent = map[string]int{}
		var batch []accountStatsSample
		for i := range 4 {
			batch = append(batch, accountStatsSample{RequestID: fmt.Sprint(name, i), AccountID: 7, CompletedAt: now, Revision: 1, Success: true, Tokens: 10})
		}
		require.NoError(t, s.flushSamples(ctx, batch), name)
		total += len(batch)
		require.Equal(t, evalsha, log.sent["evalsha"], name)
		require.Equal(t, load, log.sent["script"], name)
		require.Zero(t, log.sent["eval"], name)
		out, err := s.AccountStats(ctx, []int64{7}, 60)
		require.NoError(t, err)
		require.EqualValues(t, total, *out.Accounts[0].SuccessRequests, name)
		require.EqualValues(t, 10*total, *out.Accounts[0].SuccessTokens, name)
	}
	flush("a new server", 8, 1)
	flush("loaded", 4, 0)
	require.NoError(t, server.ScriptFlush(ctx).Err())
	flush("flushed before", 8, 1)
	log.loseAfter = 2
	flush("flushed midway", 6, 1)
}
