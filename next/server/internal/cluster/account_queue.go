package cluster

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// The account queue (docs/GATEWAY-CONCURRENCY-DESIGN.md §3.6) hands out an
// account's slots in arrival order across nodes. Per account it keeps:
//
//   - queue:account:{id}       ZSET waiter member -> place number, the tail's + 1
//   - queue:account:{id}:info  HASH waiter member -> "{last ask ms}\n{slot key}\n{limit}..."
//     listing the capped slots of the waiter's model besides the account's own
//
// next to the slots it already had: slot:account-wait:{id} counts the waiters
// (cap, refresh, dead-node reclaim) under the same member. The new keys are not
// under slot:, whose keys Reclaim, also on nodes of an older version, takes
// for slot ZSETs; they expire a TTL after the last waiter asked.

const (
	keyAccountQueuePrefix = "queue:account:"
	// accountQueueStale is how long a waiter that stopped asking (its node
	// died, it hangs) still counts ahead of the others. It keeps its place:
	// asking again puts it back where it was.
	accountQueueStale = 3 * time.Second
)

// accountQueueLua are the helpers of the queue scripts, after redisTimeLua.
const accountQueueLua = redisTimeLua + `
local function parse(v)
  local poll, caps = nil, {}
  if not v then return nil, caps end
  for f in string.gmatch(v, '[^\n]+') do
    if poll == nil then poll = tonumber(f) else caps[#caps+1] = f end
  end
  return poll, caps
end
local function tail(q)
  local t = redis.call('ZRANGE', q, -1, -1, 'WITHSCORES')
  if #t == 0 then return 0 end
  return tonumber(t[2])
end
`

// takeScript takes a request's slots, all or none: every capped one must have
// room, and the live waiters ahead of the request (all waiters for one not
// queueing) that could take them now must leave room for it too.
// KEYS[1] queue, KEYS[2] info, KEYS[3] wait slots, KEYS[4..] the request's
// slots, KEYS[4] the account's own. ARGV: clock, ttl ms, lease member, ticket
// ("" when not queueing), stale ms, barge ("1"), the request's caps as in
// info, then the limits of KEYS[4..]. Returns {0 taken|1 full|2 queued, the
// ticket's place in line}.
var takeScript = redis.NewScript(accountQueueLua + `
local q, info, wait = KEYS[1], KEYS[2], KEYS[3]
local ttl, lease, ticket, stale = tonumber(ARGV[2]), ARGV[3], ARGV[4], tonumber(ARGV[5])
local mine, place = '+inf', 0
if ticket ~= '' then
  -- Asking is how a waiter shows it is still there. A place lost (Redis
  -- restarted, or the waiter hung for a TTL) is taken again at the end.
  local score = redis.call('ZSCORE', q, ticket)
  if not score then
    score = tail(q) + 1
    redis.call('ZADD', q, score, ticket)
  end
  mine = '(' .. score
  place = redis.call('ZCOUNT', q, '-inf', mine)
  redis.call('HSET', info, ticket, now .. ARGV[7])
  redis.call('PEXPIRE', q, ttl)
  redis.call('PEXPIRE', info, ttl)
end
-- A full slot settles it, whoever waits.
local room = {}
for i = 4, #KEYS do
  redis.call('ZREMRANGEBYSCORE', KEYS[i], '-inf', now)
  local limit = tonumber(ARGV[i + 4])
  if limit > 0 then
    local free = limit - redis.call('ZCARD', KEYS[i])
    if free <= 0 then return {1, place} end
    room[KEYS[i]] = free
  end
end
if ARGV[6] ~= '1' then
  -- Count, per capped slot of this request, the waiters ahead that could take
  -- it now. One held back by its own model's cap, or that stopped asking,
  -- does not hold anyone up.
  local wants = {}
  for _, w in ipairs(redis.call('ZRANGEBYSCORE', q, '-inf', mine)) do
    local poll, caps = parse(redis.call('HGET', info, w))
    local ready = poll ~= nil and poll >= now - stale
    for j = 1, #caps, 2 do
      if ready and redis.call('ZCOUNT', caps[j], '(' .. now, '+inf') >= tonumber(caps[j + 1]) then ready = false end
    end
    if ready then
      wants[KEYS[4]] = (wants[KEYS[4]] or 0) + 1
      for j = 1, #caps, 2 do wants[caps[j]] = (wants[caps[j]] or 0) + 1 end
    end
  end
  -- As many may pass as there is room: two freed slots serve the first two.
  for k, free in pairs(room) do
    if (wants[k] or 0) >= free then return {2, place} end
  end
end
for i = 4, #KEYS do
  redis.call('ZADD', KEYS[i], now + ttl, lease)
  redis.call('PEXPIRE', KEYS[i], ttl)
end
-- Served: out of the queue at once.
if ticket ~= '' then
  redis.call('ZREM', q, ticket)
  redis.call('HDEL', info, ticket)
  redis.call('ZREM', wait, ticket)
end
return {0, 0}`)

// joinScript puts a waiter at the end of the queue when the wait slots have
// room. KEYS: queue, info, wait slots. ARGV: clock, ttl ms, member, max
// waiting, the waiter's caps as in info. Returns 1 joined, 0 queue full.
var joinScript = redis.NewScript(accountQueueLua + `
local q, info, wait = KEYS[1], KEYS[2], KEYS[3]
local ttl = tonumber(ARGV[2])
-- Places of waiters that stopped asking a TTL ago: their request is gone.
for _, w in ipairs(redis.call('ZRANGE', q, 0, -1)) do
  local poll = parse(redis.call('HGET', info, w))
  if poll == nil or poll < now - ttl then
    redis.call('ZREM', q, w)
    redis.call('HDEL', info, w)
  end
end
redis.call('ZREMRANGEBYSCORE', wait, '-inf', now)
if redis.call('ZCARD', wait) >= tonumber(ARGV[4]) then return 0 end
redis.call('ZADD', wait, now + ttl, ARGV[3])
redis.call('PEXPIRE', wait, ttl)
redis.call('ZADD', q, tail(q) + 1, ARGV[3])
redis.call('HSET', info, ARGV[3], now .. ARGV[5])
redis.call('PEXPIRE', q, ttl)
redis.call('PEXPIRE', info, ttl)
return 1`)

// leaveScript gives up a place: the number, its record and the wait slot.
// KEYS: queue, info, wait slots. ARGV: member.
var leaveScript = redis.NewScript(`
redis.call('ZREM', KEYS[1], ARGV[1])
redis.call('HDEL', KEYS[2], ARGV[1])
redis.call('ZREM', KEYS[3], ARGV[1])
return 1`)

// queueKeys are the keys of takeScript and joinScript for req.
func queueKeys(req core.AccountSlots) []string {
	q := keyAccountQueuePrefix + strconv.FormatInt(req.AccountID, 10)
	keys := []string{q, q + ":info", SlotKey(core.AccountWaitSlots, req.AccountID)}
	for _, spec := range req.Slots {
		keys = append(keys, SlotKey(spec.Kind, req.AccountID))
	}
	return keys
}

// queueCaps lists req's capped slots besides the account's own, as in info.
func queueCaps(req core.AccountSlots) string {
	var b strings.Builder
	for i, spec := range req.Slots {
		if i > 0 && spec.Limit > 0 {
			b.WriteString("\n" + SlotKey(spec.Kind, req.AccountID) + "\n" + strconv.Itoa(spec.Limit))
		}
	}
	return b.String()
}

func (s *Slots) member(requestID string) string {
	if requestID == "" {
		requestID = uuid.NewString()
	}
	return s.node.BootID() + ":" + requestID + ":" + uuid.NewString()
}

// TakeAccount implements core.AccountQueue.
func (s *Slots) TakeAccount(ctx context.Context, req core.AccountSlots) (context.Context, func(), core.TakeResult, error) {
	leaseCtx, release, res, _, err := s.take(ctx, req, "")
	return leaseCtx, release, res, err
}

func (s *Slots) take(ctx context.Context, req core.AccountSlots, ticket string) (context.Context, func(), core.TakeResult, int, error) {
	keys := queueKeys(req)
	lease := s.member(req.RequestID)
	barge := "0"
	if req.Barge {
		barge = "1"
	}
	args := []any{sharedClockOverride(s.opts.Now), s.opts.TTL.Milliseconds(), lease, ticket,
		accountQueueStale.Milliseconds(), barge, queueCaps(req)}
	for _, spec := range req.Slots {
		args = append(args, spec.Limit)
	}
	out, err := takeScript.Run(ctx, s.rdb, keys, args...).Int64Slice()
	if err != nil || len(out) != 2 {
		return ctx, nil, core.TakeFull, 0, err
	}
	if res := core.TakeResult(out[0]); res != core.Taken {
		return ctx, nil, res, int(out[1]), nil
	}
	ids := make([]slotID, 0, len(req.Slots))
	for _, key := range keys[3:] {
		ids = append(ids, slotID{key, lease})
	}
	leaseCtx, release := s.hold(ctx, ids...)
	return leaseCtx, release, core.Taken, 0, nil
}

// JoinAccountQueue implements core.AccountQueue.
func (s *Slots) JoinAccountQueue(ctx context.Context, req core.AccountSlots, maxWaiting int) (core.QueueTicket, bool, error) {
	keys := queueKeys(req)
	member := s.member(req.RequestID)
	n, err := joinScript.Run(ctx, s.rdb, keys[:3], sharedClockOverride(s.opts.Now), s.opts.TTL.Milliseconds(),
		member, maxWaiting, queueCaps(req)).Int()
	if err != nil || n != 1 {
		return nil, false, err
	}
	t := &accountTicket{s: s, req: req, keys: keys, member: member}
	// The wait slot is refreshed and reclaimed like any other.
	s.mu.Lock()
	s.held[t.waitSlot()] = struct{}{}
	s.mu.Unlock()
	return t, true, nil
}

type accountTicket struct {
	s      *Slots
	req    core.AccountSlots
	keys   []string
	member string
	once   sync.Once
}

func (t *accountTicket) waitSlot() slotID { return slotID{t.keys[2], t.member} }

func (t *accountTicket) Take(ctx context.Context) (context.Context, func(), core.TakeResult, int, error) {
	leaseCtx, release, res, ahead, err := t.s.take(ctx, t.req, t.member)
	if res == core.Taken {
		// takeScript removed the place and the wait slot.
		t.once.Do(func() { t.s.unhold(t.waitSlot()) })
	}
	return leaseCtx, release, res, ahead, err
}

func (t *accountTicket) Leave() {
	t.once.Do(func() {
		t.s.unhold(t.waitSlot())
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := leaveScript.Run(ctx, t.s.rdb, t.keys[:3], t.member).Err(); err != nil {
			// The place stops counting once it is stale; the wait slot is
			// removed by the refresh loop.
			t.s.log.Warn("leaving account queue failed, will retry", "account", t.req.AccountID, "err", err)
			t.s.releaseLater(t.waitSlot())
		}
	})
}
