package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/account"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// retryEnv has a session bound to account 1, whose next attempt there fails
// with a 503 its policy retries once on the account; meanwhile makes the
// account unable to take the retry.
func retryEnv(t *testing.T, switchAccount bool, meanwhile func(e *env, lim *fakeLimiter)) *env {
	t.Helper()
	e := newEnv(t)
	e.enableSticky(onFailureStick) // the policy decides, not the rule
	p := simpleTestPolicy()
	p.RetriesPerAccount, p.MaxRetries, p.SwitchAccount = 1, 3, switchAccount
	e.setFailurePolicy(p)
	lim := newFakeLimiter()
	lim.refused = map[int64]bool{}
	e.gw.d.Limiter = lim
	e.accounts.set(1, func(a *core.Account) { a.RPMLimit = 10 })
	_, key := bindSession(t, e, "s1")
	require.Equal(t, "acc-1", key)
	e.plat.classifyHook = func(*pluginv1.ClassifyErrorRequest, *pluginv1.ClassifyErrorResponse) {
		lim.mu.Lock()
		defer lim.mu.Unlock()
		meanwhile(e, lim)
	}
	e.up.set("acc-1", &upstreamRule{status: 503})
	return e
}

func lastFailureEvent(t *testing.T, rec *core.UsageRecord) failureEvent {
	t.Helper()
	var events []failureEvent
	require.NoError(t, json.Unmarshal([]byte(rec.FailurePolicy), &events))
	return events[len(events)-1]
}

var noRoomForTheRetry = map[string]func(e *env, lim *fakeLimiter){
	"refused by admission": func(_ *env, lim *fakeLimiter) { lim.refused[1] = true },
	"at its limits":        func(_ *env, lim *fakeLimiter) { lim.exhausted[1] = true },
	"full":                 func(e *env, _ *fakeLimiter) { e.setSlots("account:1", 5, 1) },
	"cooling down": func(e *env, _ *fakeLimiter) {
		_ = e.accounts.SetCooldown(context.Background(), 1, e.gw.now().Add(1<<40), "test")
	},
}

// The account a retry was to go to has no room any more: the request goes on
// where the policy goes after the last retry on an account, and its record
// says so.
func TestRetryWithoutRoomSwitches(t *testing.T) {
	for name, meanwhile := range noRoomForTheRetry {
		t.Run(name, func(t *testing.T) {
			e := retryEnv(t, true, meanwhile)
			r := e.messages(withSession(body(testModel, false), "s1"))
			require.Equal(t, 200, r.status, string(r.body))
			rec := e.record()
			require.Equal(t, int64(2), *rec.AccountID)
			require.Equal(t, 2, rec.Attempts)
			require.False(t, rec.StickyHit, "served elsewhere")
			ev := lastFailureEvent(t, rec)
			require.Equal(t, []string{failureReset, "retry_scheduled"}, []string{ev.Action, ev.Reason})
			require.Nil(t, skipOf(rec.Scheduling, 2, core.SchedFailurePolicy), "the account that served is no skipped one")
			require.NotNil(t, skipOf(rec.Scheduling, 3, core.SchedFailurePolicy))
			require.NotNil(t, skipOf(rec.Scheduling, 1, core.SchedAttemptFailed))
		})
	}
}

// Where the policy keeps the request on its account, or the request is bound
// to it, the client gets what the account answered, as the session's own.
func TestRetryWithoutRoomStays(t *testing.T) {
	for name, meanwhile := range noRoomForTheRetry {
		for _, bound := range []bool{false, true} {
			t.Run(name+map[bool]string{true: "/previous response", false: "/no switch"}[bound], func(t *testing.T) {
				e := retryEnv(t, bound, meanwhile)
				b := withSession(body(testModel, false), "s1")
				if bound {
					b["previous_response_id"] = "resp_1"
				}
				require.Equal(t, 503, e.messages(b).status)
				rec := e.record()
				require.Equal(t, errTypeUpstream, rec.ErrorType)
				require.Equal(t, int64(1), *rec.AccountID)
				require.True(t, rec.StickyHit)
				ev := lastFailureEvent(t, rec)
				require.Equal(t, []string{failureRetry, "no_eligible_account"}, []string{ev.Action, ev.Reason})
				require.Equal(t, []string{"acc-1", "acc-1"}, e.up.keys())
			})
		}
	}
}

// The plugins rank the accounts the request goes on to, not the one the retry
// was to go to: one they leave out does not serve.
func TestAccountsAreRankedWhenTheRetryIsOver(t *testing.T) {
	for name, meanwhile := range map[string]func(*env, *fakeLimiter){
		"retried": func(*env, *fakeLimiter) {},
		"full":    noRoomForTheRetry["full"],
		"gone":    noRoomForTheRetry["cooling down"],
	} {
		t.Run(name, func(t *testing.T) {
			e := retryEnv(t, true, meanwhile)
			r := e.addRanker("guard", manifest.SchedulerRank{}, &fakeRanker{})
			r.fn = func(context.Context, *pluginv1.RankAccountsRequest) ([]*pluginv1.RankedAccount, error) {
				return []*pluginv1.RankedAccount{rank(2, 50, 0)}, nil
			}
			require.Equal(t, 200, e.messages(withSession(body(testModel, false), "s1")).status)
			require.Equal(t, int64(3), *e.record().AccountID)
			require.Equal(t, 1, r.count())
		})
	}
}

// The session leaves the account the retry gave up, as with any switch.
func TestRetryWithoutRoomTakesTheSessionAlong(t *testing.T) {
	e := retryEnv(t, true, func(e *env, _ *fakeLimiter) { e.setSlots("account:1", 5, 1) })
	lim := account.NewLimiter(e.rdb).Shared()
	e.gw.d.Limiter = lim
	e.accounts.set(1, func(a *core.Account) { a.SPMLimit = 5 })
	require.Equal(t, 200, e.messages(withSession(body(testModel, false), "s1")).status)
	u, err := account.NewLimiter(e.rdb).Usage(t.Context(), []core.AccountRef{{ID: 1, SPMLimit: 5}, {ID: 2}})
	require.NoError(t, err)
	require.Equal(t, []int64{0, 1}, []int64{u[1].Sessions, u[2].Sessions})
}

// An account a retry on another kept out for a while serves in the end: its
// record does not list it as skipped.
func TestServingAccountIsNotSkippedByTheRetry(t *testing.T) {
	e := newEnv(t)
	p := simpleTestPolicy()
	p.RetriesPerAccount = 1
	e.setFailurePolicy(p)
	e.up.set("acc-1", &upstreamRule{status: 503})
	require.Equal(t, 200, e.messages(body(testModel, false)).status)
	rec := e.record()
	require.Equal(t, []string{"acc-1", "acc-1", "acc-2"}, e.up.keys())
	require.Nil(t, skipOf(rec.Scheduling, 2, core.SchedFailurePolicy))
	require.Equal(t, "503 upstream_error", skipOf(rec.Scheduling, 1, core.SchedAttemptFailed).Detail)
}

// candidatesUntil is an account directory whose candidates cannot be read from
// the n-th time on.
type candidatesUntil struct {
	*fakeAccounts
	n int
}

func (a *candidatesUntil) Candidates(ctx context.Context, group int64, types []core.AccountTypeKey) ([]core.AccountRef, error) {
	if a.n--; a.n <= 0 {
		return nil, errors.New("down")
	}
	return a.fakeAccounts.Candidates(ctx, group, types)
}

// A request that ends because its accounts cannot be read gives back the
// binding it made to an account that failed, and keeps its rule in the record.
func TestUnreadableAccountsEndTheSessionToo(t *testing.T) {
	e := newEnv(t)
	e.enableSticky(onFailureFailover)
	p := testFailurePolicy()
	p.RetryRules[0].Action = failureSwitch // keeps the binding while it moves on
	e.setFailurePolicy(p)
	e.gw.d.Accounts = &candidatesUntil{fakeAccounts: e.accounts, n: 3}
	e.up.set("acc-1", &upstreamRule{status: 503})
	require.Equal(t, 503, e.messages(withSession(body(testModel, false), "s1")).status)
	require.Equal(t, "claude-code-session", e.record().StickyRule)
	_, bound := (&sessionEnv{env: e}).binding()
	require.Zero(t, bound)
}
