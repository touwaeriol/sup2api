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

// A concurrent request of a new session is admitted to an account while that
// refuses this one: the session stays bound there, where it is served.
func TestRefusalLeavesAPeersBinding(t *testing.T) {
	eachSession(t, func(t *testing.T, e *sessionEnv) {
		var status int
		var peer *core.UsageRecord
		lim := &admissionLimiter{PickLimiter: newFakeLimiter()}
		lim.before = func(n int) bool {
			if n == 1 {
				status, peer = e.send()
			}
			return n == 1
		}
		e.gw.d.Limiter = lim
		e.assertServed(t, e.ids[1])
		require.Equal(t, http.StatusOK, status)
		require.Equal(t, e.ids[0], *peer.AccountID)
		e.assertBound(t, e.ids[0])
		// Refused by the peer's account, the request keeps its admission to
		// the next one instead of going back.
		require.Equal(t, []int64{e.ids[0], e.ids[0], e.ids[1]}, lim.asked)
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
		e.gw.d.Limiter = &admissionLimiter{PickLimiter: fake, before: func(n int) bool {
			if n != 1 {
				return false
			}
			fake.mu.Lock()
			fake.exhausted[e.ids[0]] = true
			fake.mu.Unlock()
			status, peer = e.send()
			return true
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
		lim := &admissionLimiter{PickLimiter: account.NewLimiter(e.rdb).Shared()}
		lim.before = func(n int) bool {
			if n == 1 {
				_ = e.mr.Set(e.key, itoa(e.ids[2]))
			}
			return false
		}
		e.gw.d.Limiter = lim
		rec := e.assertServed(t, e.ids[2])
		require.True(t, rec.StickyHit)
		require.Equal(t, 1, rec.Attempts)
		require.Equal(t, []int64{e.ids[0], e.ids[2]}, lim.asked)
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

// admissionLimiter runs before with the number of each admission asked for,
// from 1.
type admissionLimiter struct {
	core.PickLimiter
	before func(n int) (refuse bool)
	mu     sync.Mutex
	asked  []int64
}

func (l *admissionLimiter) Reserve(ctx context.Context, ref core.AccountRef, model, session string, tokens int64) (core.RateHold, bool, error) {
	l.mu.Lock()
	l.asked = append(l.asked, ref.ID)
	n := len(l.asked)
	l.mu.Unlock()
	if l.before(n) {
		return core.RateHold{}, false, nil
	}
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
			lim.before = func(n int) bool {
				switch n {
				case 3: // account 1 failed twice; 2 is asked now
					_ = e.mr.Set(e.key, itoa(e.ids[0]))
				case 4: // the retry on 2
					_ = e.mr.Set(e.key, itoa(e.ids[2]))
				}
				return false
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
