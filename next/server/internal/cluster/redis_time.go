package cluster

import (
	"context"
	"time"

	"github.com/redis/go-redis/v9"
)

// Shared scores use Redis's clock, never the observing node's wall clock.
// ARGV[1] is an explicit test clock override (zero in production).
const redisTimeLua = `
local now = tonumber(ARGV[1])
if now == 0 then
  local t = redis.call('TIME')
  now = tonumber(t[1]) * 1000 + math.floor(tonumber(t[2]) / 1000)
end
`

func sharedClockOverride(now func() time.Time) int64 {
	if now != nil {
		return now().UnixMilli()
	}
	return 0
}

// sharedNow is the clock of redisTimeLua for commands outside a script.
func sharedNow(ctx context.Context, rdb redis.UniversalClient, now func() time.Time) (int64, error) {
	if now != nil {
		return now().UnixMilli(), nil
	}
	t, err := rdb.Time(ctx).Result()
	return t.UnixMilli(), err
}
