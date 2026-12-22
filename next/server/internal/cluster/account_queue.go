package cluster

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// The account queue (docs/GATEWAY-CONCURRENCY-DESIGN.md §3.6) keeps per
// account a hash queue:account:{id}, one row per waiter: its number, when it
// last asked, and the capped slots of its model with their limits; and one
// list queue:accounts of the accounts with waiters and when one last asked,
// so that a pick reads one key, not one per candidate. Neither is under
// slot:, whose keys Reclaim, also on nodes of an older version, takes for
// slot ZSETs.
const (
	keyAccountQueuePrefix = "queue:account:"
	keyQueuedAccounts     = "queue:accounts"
	// accountQueueStale is how long a waiter that stopped asking still holds
	// its place: its node died, it hangs, or Redis lost its row. Asking again
	// puts it back with its number.
	accountQueueStale = 3 * time.Second
)

// accountQueueLua is shared by the acquire and leave scripts. KEYS[1] is the
// account's queue, KEYS[2] the list, KEYS[3..] the claim's slots, the
// account's own first; ARGV[1] the clock, ARGV[2] the stale ms, ARGV[3] the
// account id, ARGV[4] the claim's member.
const accountQueueLua = redisTimeLua + `
local stale, me = tonumber(ARGV[2]), ARGV[4]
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
local function put(r)
  redis.call('HSET', KEYS[1], me, cjson.encode(r))
  redis.call('PEXPIRE', KEYS[1], stale)
  redis.call('ZREMRANGEBYSCORE', KEYS[2], '-inf', now - stale)
  redis.call('ZADD', KEYS[2], now, ARGV[3])
  redis.call('PEXPIRE', KEYS[2], stale)
end
local function leave()
  redis.call('HDEL', KEYS[1], me)
  if redis.call('HLEN', KEYS[1]) == 0 then redis.call('ZREM', KEYS[2], ARGV[3]) end
end
`

// acquireQueueScript answers a claim. ARGV[5] slot ttl ms, ARGV[6] ticket,
// ARGV[7] ignore the queue ("1"), ARGV[8] max waiting, ARGV[9..] the limits of
// KEYS[3..]. Returns {verdict as core.AdmissionVerdict, ticket, requests
// ahead}: taking the slots, or joining the queue, happens in the same step as
// finding the account full or queued for.
var acquireQueueScript = redis.NewScript(accountQueueLua + `
local ttl, num, ignore, maxWaiting = tonumber(ARGV[5]), tonumber(ARGV[6]), ARGV[7] == '1', tonumber(ARGV[8])
local caps, limit = {}, {}
for i = 4, #KEYS do
  local l = tonumber(ARGV[i + 6])
  if l > 0 then
    caps[#caps + 1] = {KEYS[i], l}
    limit[KEYS[i]] = l
  end
end
local used = {}
local function free(k, l)
  if l <= 0 then return math.huge end
  if used[k] == nil then
    redis.call('ZREMRANGEBYSCORE', k, '-inf', now)
    used[k] = redis.call('ZCARD', k)
  end
  return l - used[k]
end
-- Any answer but a grant first checks whether a try whose answer was lost
-- holds the slots already; a grant takes them again, which changes nothing.
local function refuse(verdict, ticket, ahead)
  local held = redis.call('ZSCORE', KEYS[3], me)
  if held and tonumber(held) > now then
    if ticket > 0 then leave() end
    return {2, 0, ahead}
  end
  return {verdict, ticket, ahead}
end
local account = free(KEYS[3], tonumber(ARGV[9]))
local room = account > 0
for k, l in pairs(limit) do
  if free(k, l) <= 0 then room = false end
end
-- Full for a claim that does not queue: the queue changes nothing.
if not room and num == 0 and (ignore or maxWaiting <= 0) then return refuse(0, 0, 0) end
local rows = places()
-- A join whose answer was lost: the row keeps the number.
if num == 0 and rows[me] then num = rows[me].num end
if num > 0 then
  rows[me] = {num = num, seen = now, caps = caps}
  put(rows[me])
end
-- Ahead: rows before mine (all, when not queueing) that could take a slot now,
-- by this claim's limit where they share a slot. One held back by its own
-- model's cap holds no one up.
local ahead, same, n, tail = 0, {}, 0, 0
for id, r in pairs(rows) do
  n = n + 1
  tail = math.max(tail, r.num)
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
-- As many as there is room for pass: two freed slots serve the first two.
local clear = ignore or ahead < account
for k, c in pairs(same) do
  if c >= free(k, limit[k]) then clear = ignore end
end
if room and clear then
  for i = 3, #KEYS do
    redis.call('ZADD', KEYS[i], now + ttl, me)
    redis.call('PEXPIRE', KEYS[i], ttl)
  end
  if num > 0 then leave() end
  return {2, 0, ahead}
end
if num == 0 and not ignore and n < maxWaiting then
  num = math.max(now, tail + 1)
  put({num = num, seen = now, caps = caps})
end
if room then return refuse(1, num, ahead) end
return refuse(0, num, ahead)`)

// leaveQueueScript removes the claim's row and the slots a lost answer may
// have taken.
var leaveQueueScript = redis.NewScript(accountQueueLua + `
leave()
for i = 3, #KEYS do redis.call('ZREM', KEYS[i], me) end
return 1`)

// waitingScript counts the live rows of every listed account. ARGV[3] is the
// queue key prefix. Returns {id, count, ...}.
var waitingScript = redis.NewScript(redisTimeLua + `
local stale = tonumber(ARGV[2])
redis.call('ZREMRANGEBYSCORE', KEYS[1], '-inf', now - stale)
local out = {}
for _, id in ipairs(redis.call('ZRANGE', KEYS[1], 0, -1)) do
  local n = 0
  for _, v in ipairs(redis.call('HVALS', ARGV[3] .. id)) do
    if cjson.decode(v).seen > now - stale then n = n + 1 end
  end
  if n > 0 then
    out[#out + 1] = id
    out[#out + 1] = n
  end
end
return out`)

// AccountQueue implements core.AccountQueue on the cluster's Slots: the slots
// it grants are held, refreshed, released and reclaimed like any other.
type AccountQueue struct{ s *Slots }

var _ core.AccountQueue = (*AccountQueue)(nil)

// NewAccountQueue builds the queue over s.
func NewAccountQueue(s *Slots) *AccountQueue { return &AccountQueue{s: s} }

// keys are KEYS of the queue scripts for claim.
func (q *AccountQueue) keys(claim core.AccountClaim) []string {
	keys := []string{keyAccountQueuePrefix + strconv.FormatInt(claim.AccountID, 10), keyQueuedAccounts}
	for _, spec := range claim.Slots {
		keys = append(keys, SlotKey(spec.Kind, claim.AccountID))
	}
	return keys
}

// member is the claim's member of its slots and its queue row; the boot id in
// front lets Reclaim return the slots of a dead node.
func (q *AccountQueue) member(claim core.AccountClaim) string {
	return q.s.node.BootID() + ":" + claim.ID
}

// slots are the claim's slots as the Slots hold them.
func (q *AccountQueue) slots(keys []string, member string) []slotID {
	out := make([]slotID, 0, len(keys)-2)
	for _, key := range keys[2:] {
		out = append(out, slotID{key, member})
	}
	return out
}

// args are ARGV[1..4] of the acquire and leave scripts, then rest.
func (q *AccountQueue) args(claim core.AccountClaim, member string, rest ...any) []any {
	return append([]any{sharedClockOverride(q.s.opts.Now), accountQueueStale.Milliseconds(), claim.AccountID, member}, rest...)
}

// Acquire implements core.AccountQueue.
func (q *AccountQueue) Acquire(ctx context.Context, claim core.AccountClaim) (core.Admission, error) {
	keys, me := q.keys(claim), q.member(claim)
	ignore := "0"
	if claim.IgnoreQueue {
		ignore = "1"
	}
	args := q.args(claim, me, q.s.opts.TTL.Milliseconds(), claim.Ticket, ignore, claim.MaxWaiting)
	for _, spec := range claim.Slots {
		args = append(args, spec.Limit)
	}
	out, err := acquireQueueScript.Run(ctx, q.s.rdb, keys, args...).Int64Slice()
	if err != nil {
		return core.Admission{}, err
	}
	if len(out) != 3 {
		return core.Admission{}, fmt.Errorf("account queue: unexpected answer %v", out)
	}
	adm := core.Admission{Verdict: core.AdmissionVerdict(out[0]), Ticket: out[1], Ahead: int(out[2])}
	if adm.Verdict == core.AdmissionGranted {
		adm.Lease, adm.Release = q.s.hold(ctx, q.slots(keys, me)...)
	}
	return adm, nil
}

// Leave implements core.AccountQueue. When it fails, the slots go to the
// release retries and the row goes stale.
func (q *AccountQueue) Leave(claim core.AccountClaim) {
	keys, me := q.keys(claim), q.member(claim)
	slots := q.slots(keys, me)
	if q.s.holds(slots[0]) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := leaveQueueScript.Run(ctx, q.s.rdb, keys, q.args(claim, me)...).Err(); err != nil {
		q.s.log.Warn("leaving account queue failed, will retry", "account", claim.AccountID, "err", err)
		q.s.releaseLater(slots...)
	}
}

// Waiting implements core.AccountQueue.
func (q *AccountQueue) Waiting(ctx context.Context) (map[int64]int, error) {
	out, err := waitingScript.Run(ctx, q.s.rdb, []string{keyQueuedAccounts},
		sharedClockOverride(q.s.opts.Now), accountQueueStale.Milliseconds(), keyAccountQueuePrefix).Int64Slice()
	if err != nil {
		return nil, err
	}
	waiting := make(map[int64]int, len(out)/2)
	for i := 0; i+1 < len(out); i += 2 {
		waiting[out[i]] = int(out[i+1])
	}
	return waiting, nil
}
