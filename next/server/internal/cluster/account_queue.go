package cluster

import (
	"context"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// The account queue (docs/GATEWAY-CONCURRENCY-DESIGN.md §3.6) keeps per
// account a hash queue:account:{id}, one row per waiter: its number, when it
// last asked, and the capped slots of its model with their limits; and one
// list queue:accounts of the accounts with waiters and when one last asked.
// Neither is under slot:, whose keys Reclaim, also on nodes of an older
// version, takes for slot ZSETs.
const (
	keyAccountQueuePrefix = "queue:account:"
	keyQueuedAccounts     = "queue:accounts"
	// accountQueueStale is how long a waiter that stopped asking still holds
	// its place: its node died, it hangs, or Redis lost its row. Asking again
	// puts it back with its number.
	accountQueueStale = 3 * time.Second
)

// accountQueueLua is shared by the queue scripts. KEYS[1] is the account's
// queue, KEYS[2] the list; ARGV[1] the clock, ARGV[2] the stale ms, ARGV[3]
// the account id.
const accountQueueLua = redisTimeLua + `
local stale = tonumber(ARGV[2])
-- The live rows, dropping those whose waiter stopped asking.
local function places()
  local rows, h = {}, redis.call('HGETALL', KEYS[1])
  for i = 1, #h, 2 do
    local r = cjson.decode(h[i + 1])
    if r.seen <= now - stale then redis.call('HDEL', KEYS[1], h[i]) else rows[h[i]] = r end
  end
  return rows
end
-- Rows and the list live as long as someone keeps asking.
local function put(id, r)
  redis.call('HSET', KEYS[1], id, cjson.encode(r))
  redis.call('PEXPIRE', KEYS[1], stale)
  redis.call('ZADD', KEYS[2], now, ARGV[3])
  redis.call('PEXPIRE', KEYS[2], stale)
end
local function leave(id)
  redis.call('HDEL', KEYS[1], id)
  if redis.call('HLEN', KEYS[1]) == 0 then redis.call('ZREM', KEYS[2], ARGV[3]) end
end
-- The capped slots after the account's own (KEYS[3]), limits from ARGV[first].
local function caps(first)
  local out = {}
  for i = 4, #KEYS do
    local limit = tonumber(ARGV[first + i - 3])
    if limit > 0 then out[#out + 1] = {KEYS[i], limit} end
  end
  return out
end
`

// acquireScript answers a claim. KEYS[3..] are its slots, the account's first.
// ARGV[4] slot ttl ms, ARGV[5] member, ARGV[6] ticket (0 = not queueing),
// ARGV[7] continues ("1"), ARGV[8..] the limits of KEYS[3..]. Returns
// {verdict as core.AdmissionVerdict, requests ahead}.
var acquireQueueScript = redis.NewScript(accountQueueLua + `
local ttl, me, num = tonumber(ARGV[4]), ARGV[5], tonumber(ARGV[6])
-- A try whose answer was lost may hold the slots already.
local held = redis.call('ZSCORE', KEYS[3], me)
if held and tonumber(held) > now then return {2, 0} end
local rows = places()
local mine = caps(8)
if num > 0 then
  rows[me] = {num = num, seen = now, caps = mine}
  put(me, rows[me])
end
local used = {}
local function free(k, limit)
  if limit <= 0 then return math.huge end
  if used[k] == nil then
    redis.call('ZREMRANGEBYSCORE', k, '-inf', now)
    used[k] = redis.call('ZCARD', k)
  end
  return limit - used[k]
end
local limit = {}
for _, c in ipairs(mine) do limit[c[1]] = c[2] end
-- Ahead: rows before mine (all, when not queueing) that could take a slot now,
-- by this claim's limit where they share a slot. One held back by its own
-- model's cap holds no one up.
local ahead, same = 0, {}
for id, r in pairs(rows) do
  local ready = id ~= me and (num == 0 or r.num < num)
  for _, c in ipairs(r.caps) do
    if ready and free(c[1], limit[c[1]] or c[2]) <= 0 then ready = false end
  end
  if ready then
    ahead = ahead + 1
    for _, c in ipairs(r.caps) do
      if limit[c[1]] then same[c[1]] = (same[c[1]] or 0) + 1 end
    end
  end
end
local account = free(KEYS[3], tonumber(ARGV[8]))
if account <= 0 then return {0, ahead} end
for k, l in pairs(limit) do
  if free(k, l) <= 0 then return {0, ahead} end
end
-- As many as there is room for pass: two freed slots serve the first two.
if ARGV[7] ~= '1' then
  if ahead >= account then return {1, ahead} end
  for k, n in pairs(same) do
    if n >= free(k, limit[k]) then return {1, ahead} end
  end
end
for i = 3, #KEYS do
  redis.call('ZADD', KEYS[i], now + ttl, me)
  redis.call('PEXPIRE', KEYS[i], ttl)
end
if num > 0 then leave(me) end
return {2, ahead}`)

// joinScript gives a claim a place. KEYS[3..] and ARGV[6..] as for
// acquireScript; ARGV[4] member, ARGV[5] max waiting. Returns the number, 0
// when the queue is full. A number is never below the clock, so a waiter
// whose row Redis lost comes back ahead of those who joined since.
var joinScript = redis.NewScript(accountQueueLua + `
local me = ARGV[4]
local rows = places()
if rows[me] then return rows[me].num end
local n, tail = 0, 0
for _, r in pairs(rows) do
  n = n + 1
  tail = math.max(tail, r.num)
end
if n >= tonumber(ARGV[5]) then return 0 end
local num = math.max(now, tail + 1)
put(me, {num = num, seen = now, caps = caps(6)})
return num`)

// leaveScript gives up a place. ARGV[4] member.
var leaveScript = redis.NewScript(accountQueueLua + `
leave(ARGV[4])
return 1`)

// queuedScript lists the accounts someone asked for lately. KEYS[1] the list.
var queuedScript = redis.NewScript(redisTimeLua + `
redis.call('ZREMRANGEBYSCORE', KEYS[1], '-inf', now - tonumber(ARGV[2]))
return redis.call('ZRANGE', KEYS[1], 0, -1)`)

// waitingScript counts the live rows of each queue in KEYS.
var waitingScript = redis.NewScript(redisTimeLua + `
local out = {}
for i, k in ipairs(KEYS) do
  local n, h = 0, redis.call('HVALS', k)
  for _, v in ipairs(h) do
    if cjson.decode(v).seen > now - tonumber(ARGV[2]) then n = n + 1 end
  end
  out[i] = n
end
return out`)

// AccountQueue implements core.AccountQueue on the cluster's Slots: the slots
// it grants are held, refreshed, released and reclaimed like any other.
type AccountQueue struct{ s *Slots }

var _ core.AccountQueue = (*AccountQueue)(nil)

// NewAccountQueue builds the queue over s.
func NewAccountQueue(s *Slots) *AccountQueue { return &AccountQueue{s: s} }

func accountQueueKey(id int64) string { return keyAccountQueuePrefix + strconv.FormatInt(id, 10) }

// keys are the keys of acquireScript and joinScript for claim.
func (q *AccountQueue) keys(claim core.AccountClaim) []string {
	keys := []string{accountQueueKey(claim.AccountID), keyQueuedAccounts}
	for _, spec := range claim.Slots {
		keys = append(keys, SlotKey(spec.Kind, claim.AccountID))
	}
	return keys
}

// args are ARGV[1..3] of the queue scripts, then rest.
func (q *AccountQueue) args(claim core.AccountClaim, rest ...any) []any {
	return append([]any{sharedClockOverride(q.s.opts.Now), accountQueueStale.Milliseconds(), claim.AccountID}, rest...)
}

func limits(claim core.AccountClaim) []any {
	out := make([]any, len(claim.Slots))
	for i, spec := range claim.Slots {
		out[i] = spec.Limit
	}
	return out
}

// member is the claim's member of its slots and its queue row; the boot id in
// front lets Reclaim return the slots of a dead node.
func (q *AccountQueue) member(claim core.AccountClaim) string {
	return q.s.node.BootID() + ":" + claim.ID
}

// Acquire implements core.AccountQueue. A failed call may have taken the
// slots: they are released later unless a try of the same claim takes them.
func (q *AccountQueue) Acquire(ctx context.Context, claim core.AccountClaim) (core.Admission, error) {
	keys, me := q.keys(claim), q.member(claim)
	cont := "0"
	if claim.Continues {
		cont = "1"
	}
	args := q.args(claim, append([]any{q.s.opts.TTL.Milliseconds(), me, claim.Ticket, cont}, limits(claim)...)...)
	out, err := acquireQueueScript.Run(ctx, q.s.rdb, keys, args...).Int64Slice()
	slots := make([]slotID, 0, len(claim.Slots))
	for _, key := range keys[2:] {
		slots = append(slots, slotID{key, me})
	}
	if err != nil || len(out) != 2 {
		q.s.releaseLater(slots...)
		return core.Admission{}, err
	}
	adm := core.Admission{Verdict: core.AdmissionVerdict(out[0]), Ahead: int(out[1])}
	if adm.Verdict == core.AdmissionGranted {
		adm.Lease, adm.Release = q.s.hold(ctx, slots...)
	}
	return adm, nil
}

// Join implements core.AccountQueue.
func (q *AccountQueue) Join(ctx context.Context, claim core.AccountClaim, maxWaiting int) (int64, bool, error) {
	args := q.args(claim, append([]any{q.member(claim), maxWaiting}, limits(claim)...)...)
	ticket, err := joinScript.Run(ctx, q.s.rdb, q.keys(claim), args...).Int64()
	return ticket, err == nil && ticket > 0, err
}

// Leave implements core.AccountQueue. A row it fails to remove stops counting
// once stale.
func (q *AccountQueue) Leave(claim core.AccountClaim) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	keys := q.keys(claim)[:2]
	if err := leaveScript.Run(ctx, q.s.rdb, keys, q.args(claim, q.member(claim))...).Err(); err != nil {
		q.s.log.Warn("leaving account queue failed", "account", claim.AccountID, "err", err)
	}
}

// Queued implements core.AccountQueue.
func (q *AccountQueue) Queued(ctx context.Context) (map[int64]bool, error) {
	ids, err := queuedScript.Run(ctx, q.s.rdb, []string{keyQueuedAccounts},
		sharedClockOverride(q.s.opts.Now), accountQueueStale.Milliseconds()).StringSlice()
	if err != nil {
		return nil, err
	}
	out := make(map[int64]bool, len(ids))
	for _, raw := range ids {
		if id, err := strconv.ParseInt(raw, 10, 64); err == nil {
			out[id] = true
		}
	}
	return out, nil
}

// Waiting implements core.AccountQueue.
func (q *AccountQueue) Waiting(ctx context.Context, ids []int64) (map[int64]int, error) {
	out := make(map[int64]int, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	keys := make([]string, len(ids))
	for i, id := range ids {
		keys[i] = accountQueueKey(id)
	}
	counts, err := waitingScript.Run(ctx, q.s.rdb, keys, sharedClockOverride(q.s.opts.Now), accountQueueStale.Milliseconds()).Int64Slice()
	if err != nil {
		return nil, err
	}
	for i, id := range ids {
		out[id] = int(counts[i])
	}
	return out, nil
}
