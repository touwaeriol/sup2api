package gateway

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/account"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// peerLimiter runs peer, what a concurrent request of the session does, within
// the first admission to account on, which it then refuses if refuse is set.
type peerLimiter struct {
	core.PickLimiter
	on       int64
	peer     func()
	refuse   bool
	once     sync.Once
	mu       sync.Mutex
	admitted []int64 // the account of each admission asked for, refused or not
}

func (l *peerLimiter) Reserve(ctx context.Context, ref core.AccountRef, model, session string, tokens int64) (core.RateHold, bool, error) {
	l.mu.Lock()
	l.admitted = append(l.admitted, ref.ID)
	l.mu.Unlock()
	first := false
	if ref.ID == l.on {
		l.once.Do(func() { first = true })
	}
	if first {
		l.peer()
		if l.refuse {
			return core.RateHold{}, false, nil
		}
	}
	return l.PickLimiter.Reserve(ctx, ref, model, session, tokens)
}

// A concurrent request of a new session is admitted to an account while that
// refuses this one: the session stays bound there, where it is served.
func TestRefusalLeavesAPeersBinding(t *testing.T) {
	eachSession(t, func(t *testing.T, e *sessionEnv) {
		var status int
		var peer *core.UsageRecord
		lim := &peerLimiter{PickLimiter: newFakeLimiter(), on: e.ids[0], refuse: true}
		lim.peer = func() { status, peer = e.send() }
		e.gw.d.Limiter = lim
		e.assertServed(t, e.ids[1])
		require.Equal(t, http.StatusOK, status)
		require.Equal(t, e.ids[0], *peer.AccountID)
		e.assertBound(t, e.ids[0])
		// Refused by the peer's account, the request keeps its admission to
		// the next one instead of going back.
		require.Equal(t, []int64{e.ids[0], e.ids[0], e.ids[1]}, lim.admitted)
		e.assertServed(t, e.ids[0])
		e.assertNoRebind(t)
	})
}

// An account runs out while it is asked to admit a new session: a concurrent
// request of the session goes elsewhere under either rule, as nothing bound
// the session to an account that never served it.
func TestUnadmittedSessionDoesNotBindItsPeers(t *testing.T) {
	eachSession(t, func(t *testing.T, e *sessionEnv) {
		e.accounts.set(e.ids[0], func(a *core.Account) { a.RPMLimit = 1 })
		fake := newFakeLimiter()
		var status int
		var peer *core.UsageRecord
		e.gw.d.Limiter = &peerLimiter{PickLimiter: fake, on: e.ids[0], refuse: true, peer: func() {
			fake.mu.Lock()
			fake.exhausted[e.ids[0]] = true
			fake.mu.Unlock()
			status, peer = e.send()
		}}
		e.assertServed(t, e.ids[1])
		require.Equal(t, http.StatusOK, status)
		require.Equal(t, e.ids[1], *peer.AccountID)
		e.assertBound(t, e.ids[1])
	})
}

// A request whose session a concurrent one bound elsewhere during its admission
// goes there, and gives back the slot, the tokens and the session it held. Its
// RPM stays counted (CONTRACTS §18.1).
func TestLostBindingGivesTheAdmissionBack(t *testing.T) {
	eachSession(t, func(t *testing.T, e *sessionEnv) {
		for _, id := range e.ids {
			e.accounts.set(id, func(a *core.Account) { a.TPMLimit, a.SPMLimit = 1_000_000, 10 })
		}
		lim := &peerLimiter{PickLimiter: account.NewLimiter(e.rdb).Shared(), on: e.ids[0]}
		lim.peer = func() { _ = e.mr.Set(e.key, itoa(e.ids[2])) }
		e.gw.d.Limiter = lim
		rec := e.assertServed(t, e.ids[2])
		require.True(t, rec.StickyHit)
		require.Equal(t, 1, rec.Attempts)
		require.Equal(t, []int64{e.ids[0], e.ids[2]}, lim.admitted)
		e.assertBound(t, e.ids[2])
		e.assertNoRebind(t)

		left := core.AccountRef{ID: e.ids[0], TPMLimit: 1_000_000, SPMLimit: 10}
		used, err := account.NewLimiter(e.rdb).Usage(t.Context(), []core.AccountRef{left})
		require.NoError(t, err)
		require.Equal(t, int64(1), int64(used[left.ID].RPM))
		require.Zero(t, used[left.ID].TPM)
		require.Zero(t, used[left.ID].Sessions)
		require.Eventually(t, func() bool {
			n, _ := e.slots.InUse(context.Background(), "account", left.ID)
			return n == 0
		}, 5*time.Second, 5*time.Millisecond, "the slot is still held")
	})
}

// The upstream failed and every other account then refuses: the client gets
// what the upstream answered, not that accounts are busy.
func TestRefusalAfterAnUpstreamErrorKeepsTheError(t *testing.T) {
	for name, build := range map[string]func(*testing.T, string) *sessionEnv{"http": httpSession, "websocket": wsSessionEnv} {
		t.Run(name, func(t *testing.T) {
			e := build(t, onFailureFailover)
			lim := newFakeLimiter()
			lim.refused = map[int64]bool{e.ids[1]: true, e.ids[2]: true}
			e.gw.d.Limiter = lim
			e.fail(e.ids[0], http.StatusBadGateway)
			status, rec := e.send()
			require.Equal(t, http.StatusBadGateway, status)
			require.Equal(t, errTypeUpstream, rec.ErrorType)
			require.Equal(t, 1, rec.Attempts)
			require.NotNil(t, skipOf(rec.Scheduling, e.ids[1], core.SchedRateLimited))
		})
	}
}

// An account that could not be tried at all is no answer to relay: with every
// other one refusing, the accounts are busy, not missing.
func TestRefusalAfterAnInternalFailureIsBusy(t *testing.T) {
	for name, build := range map[string]func(*testing.T, string) *sessionEnv{"http": httpSession, "websocket": wsSessionEnv} {
		t.Run(name, func(t *testing.T) {
			e := build(t, onFailureFailover)
			fake := newFakeLimiter()
			fake.refused = map[int64]bool{e.ids[1]: true, e.ids[2]: true}
			e.gw.d.Limiter = &peerLimiter{PickLimiter: fake, on: e.ids[0], peer: func() {
				e.accounts.mu.Lock()
				defer e.accounts.mu.Unlock()
				delete(e.accounts.accounts, e.ids[0]) // it cannot be read any more
			}}
			status, rec := e.send()
			require.Equal(t, http.StatusTooManyRequests, status)
			require.Equal(t, errTypeNoAccount, rec.ErrorType)
			require.Equal(t, 1, rec.Attempts)
			e.assertBound(t, 0)
		})
	}
}

// admissionLimiter runs before with the number of each admission asked for,
// from 1.
type admissionLimiter struct {
	core.PickLimiter
	before func(n int)
	asked  []int64
}

func (l *admissionLimiter) Reserve(ctx context.Context, ref core.AccountRef, model, session string, tokens int64) (core.RateHold, bool, error) {
	l.asked = append(l.asked, ref.ID)
	l.before(len(l.asked))
	return l.PickLimiter.Reserve(ctx, ref, model, session, tokens)
}

// The failure policy retries the account that failed, while concurrent requests
// bind the session: first to an account this request left, then to a third. The
// retry stays on its account and leaves their binding alone.
func TestRetryLeavesAPeersBinding(t *testing.T) {
	for name, build := range map[string]func(*testing.T, string) *sessionEnv{"http": httpSession, "websocket": wsSessionEnv} {
		t.Run(name, func(t *testing.T) {
			e := build(t, onFailureFailover)
			p := testFailurePolicy()
			p.MaxRetries, p.MaxWaitMS, p.Egress = 4, 5000, "account_configured"
			rule := &p.RetryRules[0]
			rule.Action, rule.SameAccountRetries, rule.ExhaustedAction, rule.Egress = failureRetry, 1, failureReset, "account_configured"
			e.setFailurePolicy(p)
			lim := &admissionLimiter{PickLimiter: newFakeLimiter()}
			lim.before = func(n int) {
				switch n {
				case 3: // account 1 failed twice; 2 is asked now
					_ = e.mr.Set(e.key, itoa(e.ids[0]))
				case 4: // the retry on 2
					_ = e.mr.Set(e.key, itoa(e.ids[2]))
				}
			}
			e.gw.d.Limiter = lim
			e.fail(e.ids[0], http.StatusBadGateway)
			e.fail(e.ids[1], http.StatusBadGateway)
			rec := e.assertServed(t, e.ids[2])
			require.Equal(t, []int64{e.ids[0], e.ids[0], e.ids[1], e.ids[1], e.ids[2]}, lim.asked)
			require.True(t, rec.StickyHit)
			e.assertBound(t, e.ids[2])
		})
	}
}
