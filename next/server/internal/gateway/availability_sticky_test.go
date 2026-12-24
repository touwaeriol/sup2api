package gateway

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

type spyLimiter struct {
	*fakeLimiter
	mu             sync.Mutex
	exhaustedCalls [][]int64
}

func (l *spyLimiter) Exhausted(ctx context.Context, accounts []core.AccountRef, model, session string) (map[int64]bool, error) {
	l.mu.Lock()
	ids := make([]int64, len(accounts))
	for i := range accounts {
		ids[i] = accounts[i].ID
	}
	l.exhaustedCalls = append(l.exhaustedCalls, ids)
	l.mu.Unlock()
	return l.fakeLimiter.Exhausted(ctx, accounts, model, session)
}

func (l *spyLimiter) resetCalls() {
	l.mu.Lock()
	l.exhaustedCalls = nil
	l.mu.Unlock()
}

func (l *spyLimiter) callsSnapshot() [][]int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([][]int64, len(l.exhaustedCalls))
	copy(out, l.exhaustedCalls)
	return out
}

func setupLargeStickyPool(t *testing.T, total int, onFailure string) (*env, *availabilityPlugin, *availabilitySource, *spyLimiter) {
	t.Helper()
	e := newEnv(t)
	e.enableSticky(onFailure)
	e.setSettings(noQueueSettings(), StickySettings{Enabled: true, DefaultTTLSeconds: 3600})
	now := time.Unix(100_000, 0)
	e.gw.now = func() time.Time { return now }
	p, source := enableAvailability(e, 0)
	for id := int64(4); id <= int64(total); id++ {
		e.accounts.add(testGroup, id, 5, fmt.Sprintf("acc-%d", id))
	}
	for id := int64(1); id <= int64(total); id++ {
		e.accounts.set(id, func(a *core.Account) { a.RPMLimit = 100 })
		source.snapshots[id] = &pluginv1.AccountQuotaSnapshot{Generation: 1, Revision: 1}
	}
	lim := &spyLimiter{fakeLimiter: newFakeLimiter()}
	e.gw.d.Limiter = lim
	return e, p, source, lim
}

// On a sticky hit in a 300-account group, availability precheck, quota read,
// and rate-limit Exhausted check only the 1 sticky-bound account instead of
// scanning all 300 accounts across multiple gRPC batches.
func TestStickySingleAccountFastPathHit(t *testing.T) {
	e, p, source, lim := setupLargeStickyPool(t, 300, onFailureFailover)
	sess := withSession(body(testModel, false), "sticky-fast-hit")

	// First request is unbound: checks all 300 accounts (3 batches of 128/128/44) and binds to acc-1.
	r := e.messages(sess)
	require.Equal(t, 200, r.status, string(r.body))
	rec := e.record()
	require.False(t, rec.StickyHit)
	require.NotNil(t, rec.AccountID)
	boundID := *rec.AccountID
	require.Len(t, p.calls, 3)

	// Clear counters before the sticky-bound request.
	p.mu.Lock()
	p.calls = nil
	p.mu.Unlock()
	source.mu.Lock()
	source.reads = nil
	source.mu.Unlock()
	lim.resetCalls()

	// Second request hits the sticky binding: only boundID is checked everywhere.
	r = e.messages(sess)
	require.Equal(t, 200, r.status, string(r.body))
	rec = e.record()
	require.True(t, rec.StickyHit)
	require.Equal(t, boundID, *rec.AccountID)

	p.mu.Lock()
	availCalls := append([]*pluginv1.CheckModelAvailabilityRequest(nil), p.calls...)
	p.mu.Unlock()
	require.Len(t, availCalls, 1, "single-account precheck + same-second guard reuse = 1 RPC")
	require.Len(t, availCalls[0].Candidates, 1)
	require.Equal(t, boundID, availCalls[0].Candidates[0].AccountId)

	source.mu.Lock()
	// 1 read in judgeAvailability([bound]), 1 read in guardAvailability([bound]).
	reads := append([][]int64(nil), source.reads...)
	source.mu.Unlock()
	for _, ids := range reads {
		require.Equal(t, []int64{boundID}, ids)
	}

	exhaustedCalls := lim.callsSnapshot()
	require.Len(t, exhaustedCalls, 1)
	require.Equal(t, []int64{boundID}, exhaustedCalls[0])
}

// WebSocket first-turn connect uses the same single-account sticky fast path.
func TestStickySingleAccountFastPathWebSocketConnect(t *testing.T) {
	ws := newWSEnv(t)
	now := time.Unix(200_000, 0)
	ws.gw.now = func() time.Time { return now }
	r := builtinPlatform(t, manifest.PlatformOpenAI).StickyRules[0]
	ws.gw.rules.override = activeRules([]*stickyRule{{
		ID: 1, Name: r.Name, Source: sourceBuiltin, Enabled: true, Priority: 100,
		Match: r.Match, KeySources: r.KeySources, TTLSeconds: r.TTLSeconds, KeyIncludes: r.KeyIncludes, OnFailure: onFailureFailover,
	}})
	ws.setSettings(noQueueSettings(), StickySettings{Enabled: true, DefaultTTLSeconds: 3600})
	p, source := enableAvailability(ws.env, 1)
	for id := int64(13); id <= 160; id++ {
		ws.accounts.addTyped(testGroup, id, 50, fmt.Sprintf("oa-%d", id), "openai", "apikey")
	}
	for id := int64(11); id <= 160; id++ {
		ws.accounts.set(id, func(a *core.Account) { a.RPMLimit = 100 })
		source.snapshots[id] = &pluginv1.AccountQuotaSnapshot{Generation: 5, Revision: 1}
	}
	lim := &spyLimiter{fakeLimiter: newFakeLimiter()}
	ws.gw.d.Limiter = lim

	key := stickyKey(ws.gw.rules.override[0], testGroup, wsModel, "ws-sticky-fast")
	require.NoError(t, ws.mr.Set(key, "12"))

	c := ws.mustDial()
	msg := create(wsModel, "hello")
	msg["prompt_cache_key"] = "ws-sticky-fast"
	c.send(msg)
	c.until("response.completed")
	rec := ws.record()
	require.True(t, rec.StickyHit)
	require.NotNil(t, rec.AccountID)
	require.Equal(t, int64(12), *rec.AccountID)

	p.mu.Lock()
	require.Len(t, p.calls, 1)
	require.Len(t, p.calls[0].Candidates, 1)
	require.Equal(t, int64(12), p.calls[0].Candidates[0].AccountId)
	p.mu.Unlock()

	exhaustedCalls := lim.callsSnapshot()
	require.Len(t, exhaustedCalls, 1)
	require.Equal(t, []int64{12}, exhaustedCalls[0])
}

// When the sticky-bound account passes availability but then overflows (busy,
// rate-limited, or upstream failure) under failover, full-pool availability
// runs lazily once on the remaining accounts (without re-checking boundRef)
// and filters blocked non-bound accounts identically to upfront precheck.
func TestStickyFastPathLazyPoolExpansionOnFallback(t *testing.T) {
	for _, trigger := range []string{"busy", "rate_limited", "upstream_502"} {
		t.Run(trigger, func(t *testing.T) {
			e, p, source, lim := setupLargeStickyPool(t, 10, onFailureFailover)
			// Advance clock past initial setup cache window on fallback checks.
			now := time.Unix(300_000, 0)
			e.gw.now = func() time.Time { return now }
			sess := withSession(body(testModel, false), "sess-"+trigger)
			_, boundKey := bindSession(t, e, "sess-"+trigger)
			require.Equal(t, "acc-1", boundKey)

			// Advance past 200ms so fallback pool check cannot ride the bind request's cache.
			now = now.Add(time.Second)
			// Deny account 2 (highest remaining priority 98), so lazy pool expansion must drop acc-2 and pick acc-3!
			source.deny(2)

			p.mu.Lock()
			p.calls = nil
			p.mu.Unlock()

			switch trigger {
			case "busy":
				e.accounts.set(1, func(a *core.Account) { a.MaxConcurrency = 1 })
				e.setSlots("account:1", 1, 1)
			case "rate_limited":
				lim.exhausted[1] = true
			case "upstream_502":
				e.up.set("acc-1", &upstreamRule{status: 502})
			}

			r := e.messages(sess)
			require.Equal(t, 200, r.status, string(r.body))
			rec := e.record()
			require.False(t, rec.StickyHit)
			require.NotNil(t, rec.AccountID)
			require.Equal(t, int64(3), *rec.AccountID, "denied acc-2 must be filtered out by lazy pool availability")

			// Availability trace must reflect all 10 candidates with 9 admitted (acc-2 blocked).
			require.NotNil(t, rec.Availability)
			require.Equal(t, core.AvailabilityPartial, rec.Availability.Outcome)
			require.Equal(t, 10, rec.Availability.Candidates)
			require.Equal(t, 9, rec.Availability.Admitted)
			require.Equal(t, 1, rec.Availability.Counts[availReasonUnavailable])

			// Scheduling trace must record acc-2 as availability_blocked.
			require.NotNil(t, rec.Scheduling)
			require.Equal(t, 9, rec.Scheduling.Eligible)
			require.NotNil(t, skipOf(rec.Scheduling, 2, core.SchedAvailabilityBlocked))

			// Verify bound account 1 was checked once upfront and NOT re-asked in the lazy 9-account batch.
			p.mu.Lock()
			require.Len(t, p.calls, 2)
			require.Len(t, p.calls[0].Candidates, 1)
			require.Equal(t, int64(1), p.calls[0].Candidates[0].AccountId)
			require.Len(t, p.calls[1].Candidates, 9)
			for _, cand := range p.calls[1].Candidates {
				require.NotEqual(t, int64(1), cand.AccountId, "bound account should not be asked twice")
			}
			p.mu.Unlock()
		})
	}
}

// Under on_failure: "stick", a busy or failing bound account does not expand
// full-pool availability; a bound account that is UNAVAILABLE in quota DOES
// expand the pool and rebind (or returns 429 model_quota_exhausted when all
// accounts are unavailable).
func TestStickyFastPathStickRuleContracts(t *testing.T) {
	t.Run("stick rule busy never checks rest of pool", func(t *testing.T) {
		e, p, _, _ := setupLargeStickyPool(t, 50, onFailureStick)
		now := time.Unix(400_000, 0)
		e.gw.now = func() time.Time { return now }
		sess := withSession(body(testModel, false), "stick-busy")
		bindSession(t, e, "stick-busy")

		now = now.Add(time.Second)
		e.accounts.set(1, func(a *core.Account) { a.MaxConcurrency = 1 })
		e.setSlots("account:1", 1, 1)
		p.mu.Lock()
		p.calls = nil
		p.mu.Unlock()

		r := e.messages(sess)
		require.Equal(t, 429, r.status)
		e.record()
		p.mu.Lock()
		require.Len(t, p.calls, 1)
		require.Len(t, p.calls[0].Candidates, 1)
		p.mu.Unlock()
	})

	t.Run("stick rule quota exhausted drops binding or returns 429 Retry-After when all blocked", func(t *testing.T) {
		e, p, source, _ := setupLargeStickyPool(t, 3, onFailureStick)
		now := time.Unix(500_000, 0)
		e.gw.now = func() time.Time { return now }
		sess := withSession(body(testModel, false), "stick-quota")
		bindSession(t, e, "stick-quota")

		now = now.Add(time.Second)
		source.deny(1)
		r := e.messages(sess)
		require.Equal(t, 200, r.status)
		rec := e.record()
		require.NotNil(t, rec.AccountID)
		require.Equal(t, int64(2), *rec.AccountID)

		// Now all 3 accounts become unavailable with RetryAtUnix.
		now = now.Add(time.Second)
		p.mu.Lock()
		p.fn = func(_ context.Context, in *pluginv1.CheckModelAvailabilityRequest) (*pluginv1.CheckModelAvailabilityResponse, error) {
			out := &pluginv1.CheckModelAvailabilityResponse{}
			for _, c := range in.Candidates {
				out.Results = append(out.Results, &pluginv1.ModelAvailability{
					AccountId:   c.AccountId,
					Model:       c.Model,
					State:       pluginv1.ModelAvailability_UNAVAILABLE,
					RetryAtUnix: now.Unix() + 120,
				})
			}
			return out, nil
		}
		p.mu.Unlock()

		r = e.messages(sess)
		require.Equal(t, 429, r.status)
		require.Equal(t, "120", r.header.Get("Retry-After"))
		rec = e.record()
		require.NotNil(t, rec.Availability)
		require.Equal(t, core.AvailabilityBlockedAll, rec.Availability.Outcome)
	})
}

// The 200ms node-level availability cache shares positive AVAILABLE verdicts
// across multi-account bursts, invalidates immediately on Revision/Generation
// changes, skips stale/missing/non-AVAILABLE results, and expires at 200ms.
func TestNodeLevelAvailabilityCache(t *testing.T) {
	e := newEnv(t)
	now := time.Unix(600_000, 0)
	e.gw.now = func() time.Time { return now }
	p, source := enableAvailability(e, 0)
	for id := int64(4); id <= 200; id++ {
		e.accounts.add(testGroup, id, 50, fmt.Sprintf("acc-%d", id))
	}
	for id := int64(1); id <= 200; id++ {
		source.snapshots[id] = &pluginv1.AccountQuotaSnapshot{Generation: 3, Revision: 10}
	}

	// 1. Cold burst request: 200 candidates -> 2 gRPC batches (128 + 72).
	r := e.messages(body(testModel, false))
	require.Equal(t, 200, r.status)
	e.record()
	require.Len(t, p.calls, 2)

	// 2. Within 200ms (t + 150ms), unchanged snapshots -> 0 pool precheck RPCs
	// (only 1 single-account live guardAvailability RPC on the chosen account).
	now = now.Add(150 * time.Millisecond)
	p.mu.Lock()
	p.calls = nil
	p.mu.Unlock()
	allRefs := make([]core.AccountRef, 0, 200)
	for id := int64(1); id <= 200; id++ {
		allRefs = append(allRefs, core.AccountRef{ID: id, PluginKey: "anthropic", Type: "apikey"})
	}
	_, failure := availabilityCall(t, e).filterAvailability(context.Background(), allRefs)
	require.Nil(t, failure)
	p.mu.Lock()
	require.Empty(t, p.calls, "100%% pool cache hit within 200ms must make 0 precheck RPCs")
	p.mu.Unlock()

	r = e.messages(body(testModel, false))
	require.Equal(t, 200, r.status)
	e.record()
	p.mu.Lock()
	require.Len(t, p.calls, 1, "cached pool admission makes 0 precheck RPCs + 1 single-account live guard RPC")
	require.Len(t, p.calls[0].Candidates, 1)
	require.Equal(t, int64(1), p.calls[0].Candidates[0].AccountId)
	p.calls = nil
	p.mu.Unlock()

	// 3. Revision bump on account 1 (source.deny(1)) at t + 180ms:
	// Accounts 2..200 still hit cache; precheck asks ONLY about account 1, and
	// guardAvailability verifies chosen account 2 live (2 single-account RPCs, 0 batch RPCs).
	now = now.Add(30 * time.Millisecond)
	source.deny(1)
	r = e.messages(body(testModel, false))
	require.Equal(t, 200, r.status)
	rec := e.record()
	require.Equal(t, int64(2), *rec.AccountID)
	p.mu.Lock()
	require.Len(t, p.calls, 2)
	require.Len(t, p.calls[0].Candidates, 1)
	require.Equal(t, int64(1), p.calls[0].Candidates[0].AccountId)
	require.Len(t, p.calls[1].Candidates, 1)
	require.Equal(t, int64(2), p.calls[1].Candidates[0].AccountId)
	p.mu.Unlock()

	// 4. UNAVAILABLE (account 1) was NOT cached: asking again at t + 190ms still asks about account 1 in precheck.
	now = now.Add(10 * time.Millisecond)
	p.mu.Lock()
	p.calls = nil
	p.mu.Unlock()
	r = e.messages(body(testModel, false))
	require.Equal(t, 200, r.status)
	e.record()
	p.mu.Lock()
	require.Len(t, p.calls, 2)
	require.Len(t, p.calls[0].Candidates, 1)
	require.Equal(t, int64(1), p.calls[0].Candidates[0].AccountId)
	require.Len(t, p.calls[1].Candidates, 1)
	require.Equal(t, int64(2), p.calls[1].Candidates[0].AccountId)
	p.mu.Unlock()

	// 5. At >= 200ms from initial cache write (t0 + 200ms), all 200 entries expire and are re-queried.
	now = time.Unix(600_000, 0).Add(availabilityCacheTTL)
	p.mu.Lock()
	p.calls = nil
	p.mu.Unlock()
	r = e.messages(body(testModel, false))
	require.Equal(t, 200, r.status)
	e.record()
	p.mu.Lock()
	require.Len(t, p.calls, 2, "expired 200ms cache must re-query all 200 candidates in 2 batches")
	p.mu.Unlock()

	// 6. Stale snapshots and single-account checks are never cached.
	now = now.Add(time.Second)
	source.mu.Lock()
	source.stale[2] = true
	source.mu.Unlock()
	_, failure = availabilityCall(t, e).filterAvailability(context.Background(), []core.AccountRef{
		{ID: 2, PluginKey: "anthropic", Type: "apikey"},
		{ID: 3, PluginKey: "anthropic", Type: "apikey"},
	})
	require.Nil(t, failure)
	p.mu.Lock()
	p.calls = nil
	p.mu.Unlock()
	_, failure = availabilityCall(t, e).filterAvailability(context.Background(), []core.AccountRef{
		{ID: 2, PluginKey: "anthropic", Type: "apikey"},
		{ID: 3, PluginKey: "anthropic", Type: "apikey"},
	})
	require.Nil(t, failure)
	p.mu.Lock()
	require.Len(t, p.calls, 1)
	require.Len(t, p.calls[0].Candidates, 1, "stale account 2 must bypass cache while fresh account 3 hits cache")
	require.Equal(t, int64(2), p.calls[0].Candidates[0].AccountId)
	p.mu.Unlock()

	// Single-account filterAvailability always asks the plugin directly even when account 3 is in cache.
	p.mu.Lock()
	p.calls = nil
	p.mu.Unlock()
	_, failure = availabilityCall(t, e).filterAvailability(context.Background(), []core.AccountRef{
		{ID: 3, PluginKey: "anthropic", Type: "apikey"},
	})
	require.Nil(t, failure)
	p.mu.Lock()
	require.Len(t, p.calls, 1, "single-account check must bypass cache")
	p.mu.Unlock()
}

// When a plugin transitions an account to UNAVAILABLE in memory/KV within the
// same Unix second before account_quotas.Revision updates, a 200ms pool-cache
// admission does NOT short-circuit guardAvailability: the chosen account is
// verified live, evicted from the cache immediately on denial, and failed over.
func TestAvailabilityCacheGuardVerifiesLiveAndEvictsOnDenial(t *testing.T) {
	e := newEnv(t)
	now := time.Unix(700_000, 0)
	e.gw.now = func() time.Time { return now }
	p, source := enableAvailability(e, 0)
	for id := int64(1); id <= 3; id++ {
		source.snapshots[id] = &pluginv1.AccountQuotaSnapshot{Generation: 1, Revision: 1}
	}

	// Request 1 primes the 200ms pool cache for accounts 1, 2, 3.
	r := e.messages(body(testModel, false))
	require.Equal(t, 200, r.status)
	rec := e.record()
	require.Equal(t, int64(1), *rec.AccountID)

	// 10ms later (same Unix second 700_000, same Revision 1), plugin flips account 1 to UNAVAILABLE.
	now = now.Add(10 * time.Millisecond)
	p.mu.Lock()
	p.calls = nil
	p.fn = func(_ context.Context, in *pluginv1.CheckModelAvailabilityRequest) (*pluginv1.CheckModelAvailabilityResponse, error) {
		out := &pluginv1.CheckModelAvailabilityResponse{}
		for _, c := range in.Candidates {
			state := pluginv1.ModelAvailability_AVAILABLE
			var retryAt int64
			if c.AccountId == 1 {
				state = pluginv1.ModelAvailability_UNAVAILABLE
				retryAt = now.Unix() + 60
			}
			out.Results = append(out.Results, &pluginv1.ModelAvailability{
				AccountId:   c.AccountId,
				Model:       c.Model,
				State:       state,
				RetryAtUnix: retryAt,
			})
		}
		return out, nil
	}
	p.mu.Unlock()

	// Request 2 hits pool cache (0 pool RPCs), picks account 1, guardAvailability
	// catches UNAVAILABLE via live RPC, evicts account 1, and fails over to account 2.
	r = e.messages(body(testModel, false))
	require.Equal(t, 200, r.status, string(r.body))
	rec = e.record()
	require.NotNil(t, rec.AccountID)
	require.Equal(t, int64(2), *rec.AccountID)
	require.Equal(t, 2, rec.Attempts)
	require.Equal(t, []string{"acc-1", "acc-2"}, e.up.keys(), "exhausted acc-1 must not receive Request 2 upstream")

	p.mu.Lock()
	require.Len(t, p.calls, 2, "guard RPC on acc-1 (denied + evicted) then guard RPC on acc-2 (admitted)")
	require.Len(t, p.calls[0].Candidates, 1)
	require.Equal(t, int64(1), p.calls[0].Candidates[0].AccountId)
	require.Len(t, p.calls[1].Candidates, 1)
	require.Equal(t, int64(2), p.calls[1].Candidates[0].AccountId)
	p.calls = nil
	p.mu.Unlock()

	// Request 3 (20ms after Request 1, still within 200ms and same second) sees
	// account 1 evicted from cache, filters it out in precheck, and goes straight to account 2.
	now = now.Add(10 * time.Millisecond)
	r = e.messages(body(testModel, false))
	require.Equal(t, 200, r.status, string(r.body))
	rec = e.record()
	require.NotNil(t, rec.AccountID)
	require.Equal(t, int64(2), *rec.AccountID)
	require.Equal(t, 1, rec.Attempts)
	require.Equal(t, []string{"acc-1", "acc-2", "acc-2"}, e.up.keys())

	p.mu.Lock()
	require.Len(t, p.calls, 2, "precheck miss RPC for evicted acc-1 + guard RPC for cached acc-2")
	require.Len(t, p.calls[0].Candidates, 1)
	require.Equal(t, int64(1), p.calls[0].Candidates[0].AccountId)
	require.Len(t, p.calls[1].Candidates, 1)
	require.Equal(t, int64(2), p.calls[1].Candidates[0].AccountId)
	p.mu.Unlock()
}

// Under a failure policy with same-account retry, retrying on the sticky-bound
// account keeps full-pool availability deferred without checking the remaining accounts.
func TestStickySameAccountRetryKeepsPoolDeferred(t *testing.T) {
	e, p, _, lim := setupLargeStickyPool(t, 50, onFailureFailover)
	now := time.Unix(800_000, 0)
	e.gw.now = func() time.Time { return now }

	fp := testFailurePolicy()
	fp.RetryEnabled, fp.MaxRetries = true, 2
	fp.RetryRules[0].Action, fp.RetryRules[0].SameAccountRetries, fp.RetryRules[0].ExhaustedAction = failureRetry, 1, failureReset
	e.setFailurePolicy(fp)

	sess := withSession(body(testModel, false), "sticky-same-retry")
	_, boundKey := bindSession(t, e, "sticky-same-retry")
	require.Equal(t, "acc-1", boundKey)

	now = now.Add(time.Second)
	e.up.set("acc-1", &upstreamRule{status: 503})
	e.plat.classifyHook = func(_ *pluginv1.ClassifyErrorRequest, _ *pluginv1.ClassifyErrorResponse) {
		e.up.set("acc-1", nil)
	}
	p.mu.Lock()
	p.calls = nil
	p.mu.Unlock()
	lim.resetCalls()

	r := e.messages(sess)
	require.Equal(t, 200, r.status, string(r.body))
	rec := e.record()
	require.True(t, rec.StickyHit)
	require.Equal(t, 2, rec.Attempts)
	require.NotNil(t, rec.AccountID)
	require.Equal(t, int64(1), *rec.AccountID)

	p.mu.Lock()
	for i, call := range p.calls {
		require.Len(t, call.Candidates, 1, "call %d expanded pool unexpectedly", i)
		require.Equal(t, int64(1), call.Candidates[0].AccountId)
	}
	p.mu.Unlock()

	for i, ids := range lim.callsSnapshot() {
		require.Equal(t, []int64{1}, ids, "exhausted call %d checked more than bound account", i)
	}
}

func TestAvailabilityCacheBoundedMemory(t *testing.T) {
	var cache availabilityCache
	t0 := time.Unix(1000, 0)
	batch := make([]availabilityCacheKey, availabilityCacheMaxEntries)
	for i := range batch {
		batch[i] = availabilityCacheKey{pluginKey: "p", accountID: int64(i + 1), model: "m"}
	}
	cache.putMany(batch, t0)
	require.True(t, cache.get(batch[0], t0.Add(50*time.Millisecond)))

	// Adding more entries after expiry sweeps expired entries without exceeding max cap.
	t1 := t0.Add(availabilityCacheTTL)
	extra := []availabilityCacheKey{{pluginKey: "p", accountID: 999999, model: "m"}}
	cache.putMany(extra, t1)
	cache.mu.RLock()
	n := len(cache.entries)
	cache.mu.RUnlock()
	require.Equal(t, 1, n)
	require.True(t, cache.get(extra[0], t1))

	// Overflowing live entries caps strictly at availabilityCacheMaxEntries.
	cache.putMany(batch, t1)
	cache.mu.RLock()
	n = len(cache.entries)
	cache.mu.RUnlock()
	require.LessOrEqual(t, n, availabilityCacheMaxEntries)
}
