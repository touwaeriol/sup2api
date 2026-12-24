package gateway

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// heldLimiter has account 1 at a session cap the asking session already counts
// in: full by the shared usage, not for this session once asked again.
type heldLimiter struct {
	*fakeLimiter
	reads int
	again func() // before the second read of the shared usage
}

func (l *heldLimiter) Exhausted(_ context.Context, refs []core.AccountRef, _, _ string) (map[int64]bool, error) {
	if l.reads++; l.reads == 2 && l.again != nil {
		l.again()
	}
	out := map[int64]bool{}
	for _, r := range refs {
		out[r.ID] = r.ID == 1
	}
	return out, nil
}

// A bound account that holds the session is not at its limits, only out of
// slots: passed over for those, it keeps its turn among the other accounts.
func TestBoundAccountHoldingTheSessionIsNotLimited(t *testing.T) {
	setup := func(t *testing.T) (*env, *heldLimiter) {
		e := newEnv(t)
		e.enableSticky(onFailureFailover)
		_, key := bindSession(t, e, "held")
		require.Equal(t, "acc-1", key)
		e.accounts.set(1, func(a *core.Account) { a.SPMLimit = 1 })
		e.setSlots("account:1", 1, 1)
		lim := &heldLimiter{fakeLimiter: newFakeLimiter()}
		e.gw.d.Limiter = lim
		return e, lim
	}
	send := func(t *testing.T, e *env) *core.UsageRecord {
		r := e.messages(withSession(body(testModel, false), "held"))
		require.Equal(t, 200, r.status, string(r.body))
		return e.record()
	}
	t.Run("a slot is free again", func(t *testing.T) {
		e, lim := setup(t)
		lim.again = func() { e.setSlots("account:1", 0, 1) }
		require.Equal(t, int64(1), *send(t, e).AccountID)
	})
	t.Run("still out of slots", func(t *testing.T) {
		e, _ := setup(t)
		rec := send(t, e)
		require.Equal(t, int64(2), *rec.AccountID)
		require.NotNil(t, skipOf(rec.Scheduling, 1, core.SchedConcurrencyFull))
		require.Nil(t, skipOf(rec.Scheduling, 1, core.SchedRateLimited))
	})
}
