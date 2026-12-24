package gateway

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/account"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// lateAccounts is an account directory that still leaves an account out for a
// cooldown that is over, until IsCoolingDown asks about it.
type lateAccounts struct {
	*fakeAccounts
	late int64
}

func (a *lateAccounts) Candidates(ctx context.Context, group int64, types []core.AccountTypeKey) ([]core.AccountRef, error) {
	refs, err := a.fakeAccounts.Candidates(ctx, group, types)
	out := refs[:0]
	for _, r := range refs {
		if r.ID != a.late {
			out = append(out, r)
		}
	}
	return out, err
}

func (a *lateAccounts) IsCoolingDown(ctx context.Context, id int64) (bool, error) {
	if id == a.late {
		a.late = 0
	}
	return a.fakeAccounts.IsCoolingDown(ctx, id)
}

// The session's account was not offered for a cooldown that has just ended:
// it serves the request and keeps the session, under either rule. Still
// cooling it keeps the binding only, and disabled it loses it.
func TestBoundAccountBackFromCooldownServes(t *testing.T) {
	for _, rule := range []string{onFailureFailover, onFailureStick} {
		t.Run(rule, func(t *testing.T) {
			e := newEnv(t)
			e.enableSticky(rule)
			id, key := bindSession(t, e, "s1")
			accounts := &lateAccounts{fakeAccounts: e.accounts}
			e.gw.d.Accounts = accounts
			send := func() string {
				t.Helper()
				if r := e.messages(withSession(body(testModel, false), "s1")); r.status != 200 {
					t.Fatalf("%d %s", r.status, r.body)
				}
				e.record()
				return e.up.last().key
			}
			accounts.late = int64FromString(t, id)
			for range 2 {
				if got := send(); got != key {
					t.Fatalf("served by %s, bound to %s", got, key)
				}
			}
			ends := time.Now().Add(time.Hour)
			_ = e.accounts.SetCooldown(t.Context(), int64FromString(t, id), ends, "test")
			if got := send(); got == key {
				t.Fatalf("served by the cooling %s", got)
			}
			_ = e.accounts.SetCooldown(t.Context(), int64FromString(t, id), time.Time{}, "over")
			if got := send(); got != key {
				t.Fatalf("binding lost to %s", got)
			}
			if _, err := e.accounts.AutoDisable(t.Context(), int64FromString(t, id), "test"); err != nil {
				t.Fatal(err)
			}
			other := send()
			e.accounts.mu.Lock()
			clear(e.accounts.disabled)
			e.accounts.mu.Unlock()
			if got := send(); other == key || got != other {
				t.Fatalf("disabled: served by %s, then %s", other, got)
			}
		})
	}
}

// Tokens reserved and then settled for much less leave room the shared usage
// does not show yet: the next request gets it, and a session stays with its
// account.
func TestSettledTokensMakeRoomAtOnce(t *testing.T) {
	for _, rule := range []string{"", onFailureStick, onFailureFailover} {
		t.Run("rule="+rule, func(t *testing.T) {
			e := newEnv(t)
			req := body(testModel, false)
			id, key := "1", "acc-1"
			if rule != "" {
				e.enableSticky(rule)
				id, key = bindSession(t, e, "s1")
				req = withSession(req, "s1")
			}
			lim := account.NewLimiter(e.rdb).Shared()
			e.gw.d.Limiter = lim
			for n := int64(1); n <= 3; n++ {
				e.accounts.set(n, func(acc *core.Account) { acc.TPMLimit = 1_000_000 })
			}
			if rule == "" { // no other account to go to
				e.accounts.groups[testGroup] = []int64{1}
			}
			ref := core.AccountRef{ID: int64FromString(t, id), TPMLimit: 1_000_000}
			ctx := t.Context()
			hold, ok, err := lim.Reserve(ctx, ref, testModel, "", 1_000_000)
			if err != nil || !ok {
				t.Fatal(ok, err)
			}
			full, err := lim.Exhausted(ctx, []core.AccountRef{ref}, testModel, "")
			if err != nil || !full[ref.ID] {
				t.Fatal(full, err)
			}
			lim.Settle(ctx, hold, 1)
			if r := e.messages(req); r.status != 200 {
				t.Fatalf("%d %s", r.status, r.body)
			}
			if got := e.up.last().key; got != key {
				t.Fatalf("served by %s, want %s", got, key)
			}
		})
	}
}

// countUsage counts the sets of rate counters a Redis client reads, and the
// pipelines that ask which accounts hold a session.
type countUsage struct{ sets, holds atomic.Int64 }

func (r *countUsage) DialHook(next redis.DialHook) redis.DialHook { return next }
func (r *countUsage) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		err := next(ctx, cmd)
		if args := cmd.Args(); err == nil && strings.HasPrefix(cmd.Name(), "eval") && strings.HasPrefix(fmt.Sprint(args[3]), "rl:account:") {
			r.sets.Add(int64(args[2].(int)) / 3)
		}
		return err
	}
}
func (r *countUsage) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		if cmds[len(cmds)-1].Name() == "zscore" {
			r.holds.Add(1)
		}
		return next(ctx, cmds)
	}
}

// gatedLimiter holds each request's look at the limits until all came.
type gatedLimiter struct {
	core.PickLimiter
	together *barrier
}

func (l *gatedLimiter) Exhausted(ctx context.Context, refs []core.AccountRef, model, session string) (map[int64]bool, error) {
	l.together.wait()
	return l.PickLimiter.Exhausted(ctx, refs, model, session)
}

// With every account at its rate limit, all requests are told so, and one
// read of the usage serves many of them.
func TestAllRateLimitedIsCheap(t *testing.T) {
	const accounts, requests = 1000, 100
	rdb := scaleRedis(t)
	p := newPickEnv(t, rdb, "a", accounts, 5)
	lim := account.NewLimiter(p.rdb).Shared()
	p.gw.d.Limiter = &gatedLimiter{PickLimiter: lim, together: newBarrier(requests)}
	for _, id := range upTo(accounts) {
		p.accounts.set(id, func(acc *core.Account) { acc.RPMLimit = 1 })
		if ok, err := lim.TryHit(t.Context(), core.AccountRef{ID: id, RPMLimit: 1}, "", ""); err != nil || !ok {
			t.Fatal(ok, err)
		}
	}
	reads := &countUsage{}
	p.rdb.AddHook(reads)
	if got := p.burst(requests); got[429] != requests {
		t.Fatalf("answers %v", got)
	}
	// The traffic balance reads each account's own set and its model's.
	rounds := float64(reads.sets.Load()) / accounts
	t.Logf("%.1f reads of the usage of every account", rounds)
	if rounds > requests/4 {
		t.Fatalf("%.1f reads of the usage of every account for %d requests", rounds, requests)
	}
	if n := p.queue.tries.Load(); n != 0 {
		t.Fatalf("%d tries", n)
	}
}

// With every account at its sessions, new sessions are told so by a read of
// the counters many of them share and one question of their own each.
func TestAllAtTheirSessionsIsCheap(t *testing.T) {
	const accounts, requests = 1000, 50
	rdb := scaleRedis(t)
	p := newPickEnv(t, rdb, "a", accounts, 5)
	p.enableSticky(onFailureFailover)
	lim := account.NewLimiter(p.rdb).Shared()
	p.gw.d.Limiter = &gatedLimiter{PickLimiter: lim, together: newBarrier(requests)}
	for _, id := range upTo(accounts) {
		p.accounts.set(id, func(acc *core.Account) { acc.SPMLimit = 1 })
		if ok, err := lim.TryHit(t.Context(), core.AccountRef{ID: id, SPMLimit: 1}, "", "someone"); err != nil || !ok {
			t.Fatal(ok, err)
		}
	}
	reads := &countUsage{}
	p.rdb.AddHook(reads)
	var wg sync.WaitGroup
	for i := range requests {
		wg.Go(func() {
			if r := p.messages(withSession(body(testModel, false), fmt.Sprint("new-", i))); r.status != 429 {
				t.Errorf("%d %s", r.status, r.body)
			}
		})
	}
	for range requests {
		p.record()
	}
	wg.Wait()
	rounds, holds := float64(reads.sets.Load())/accounts, reads.holds.Load()
	t.Logf("%.1f reads of the usage of every account, %d questions", rounds, holds)
	if rounds > requests/4 || holds != requests {
		t.Fatalf("%.1f reads of the usage of every account and %d questions for %d requests", rounds, holds, requests)
	}
}

// A session keeps using an account at its sessions that counts it: its bound
// account first, one it is not bound to when no other has room.
func TestHeldSessionPassesAFullAccount(t *testing.T) {
	for _, rule := range []string{onFailureFailover, onFailureStick} {
		t.Run(rule, func(t *testing.T) {
			e := newEnv(t)
			e.enableSticky(rule)
			for id := int64(1); id <= 3; id++ {
				e.accounts.set(id, func(acc *core.Account) { acc.SPMLimit = 1 })
			}
			send := func(session string) string {
				t.Helper()
				// Counts of its own, so that none is behind the request before.
				e.gw.d.Limiter = account.NewLimiter(e.rdb).Shared()
				if r := e.messages(withSession(body(testModel, false), session)); r.status != 200 {
					t.Fatalf("%s: %d %s", session, r.status, r.body)
				}
				e.record()
				return e.up.last().key
			}
			for i, want := range []string{"acc-1", "acc-2"} {
				if got := send(fmt.Sprint("s", i)); got != want {
					t.Fatalf("s%d by %s", i, got)
				}
			}
			if got := send("s1"); got != "acc-2" {
				t.Fatalf("bound session moved to %s", got)
			}
			for _, k := range e.mr.Keys() {
				if strings.HasPrefix(k, "sticky:") && !strings.HasPrefix(k, "sticky:stats:") {
					e.mr.Del(k)
				}
			}
			e.accounts.set(3, func(acc *core.Account) { acc.Priority, acc.MaxConcurrency = 1, 1 })
			e.setSlots("account:3", 1, 1)
			if got := send("s1"); got != "acc-2" {
				t.Fatalf("session without its binding by %s", got)
			}
			if r := e.messages(withSession(body(testModel, false), "new")); r.status != 429 {
				t.Fatalf("new session: %d %s", r.status, r.body)
			}
		})
	}
}

// The session's account is back from its cooldown but out of the model's
// quota: as when the request was never offered it, another account takes the
// session, under the stick rule too, and the record keeps the precheck of the
// accounts that were offered.
func TestBoundAccountBackWithoutQuotaLosesTheSession(t *testing.T) {
	for _, rule := range []string{onFailureFailover, onFailureStick} {
		t.Run(rule, func(t *testing.T) {
			e := newEnv(t)
			e.enableSticky(rule)
			_, source := enableAvailability(e, 0)
			req := withSession(body(testModel, false), "s1")
			_, key := bindSession(t, e, "s1")
			source.deny(1, 3)
			e.gw.d.Accounts = &lateAccounts{fakeAccounts: e.accounts, late: 1}
			for i := range 2 {
				r := e.messages(req)
				if r.status != 200 || key != "acc-1" || e.up.last().key != "acc-2" {
					t.Fatalf("%d %s", r.status, r.body)
				}
				rec := e.record()
				if rec.Attempts != 1 {
					t.Fatalf("iter %d: attempts %d", i, rec.Attempts)
				}
				if i == 0 {
					if rec.StickyHit || rec.Availability == nil || rec.Availability.Candidates < 2 || rec.Availability.Admitted != 1 {
						t.Fatalf("first request: hit=%v availability=%+v", rec.StickyHit, rec.Availability)
					}
				} else {
					if !rec.StickyHit || rec.Availability != nil {
						t.Fatalf("second request sticky fast path: hit=%v availability=%+v", rec.StickyHit, rec.Availability)
					}
				}
			}
		})
	}
}
