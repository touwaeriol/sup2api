package billing

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/event"
)

// failBilling runs BillUsage n times past its deadline: a failure for the
// database's sake, as a statement timeout or a lost connection would be.
func failBilling(t *testing.T, s *Service, n int) {
	t.Helper()
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	for range n {
		_, err := s.BillUsage(ctx, core.BillInput{UsageID: 1, RequestID: "r", UserID: 1, Recorded: []byte(`{}`)})
		require.ErrorIs(t, err, context.DeadlineExceeded)
	}
}

// billingRefused reports whether admission refuses with the breaker's 503.
func billingRefused(err error) bool {
	if err == nil {
		return false
	}
	e := core.AsError(err)
	return e.Code == core.ErrBillingUnavailable.Code && e.Status == http.StatusServiceUnavailable
}

// The breaker (CONTRACTS §170): BillUsage failing for the database's sake
// Failures times in a row opens it on the node that saw it and, through
// Valkey, on the others; admission then refuses with 503. While the probe
// fails it stays open; once the database answers it closes everywhere and
// requests are admitted again.
func TestBreakerOpensAndClosesOnEveryNode(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	uid := e.user("breaker@test.invalid")
	e.seed(uid, "5")
	a, b := e.svc, New(e.db, e.rdb, e.bus, event.NewPublisher(e.db), nil)
	t.Cleanup(b.Close)
	var down atomic.Bool
	down.Store(true)
	for _, s := range []*Service{a, b} {
		s.StartBreaker(BreakerOptions{Failures: 3, Probe: 50 * time.Millisecond})
		s.breaker.ping = func(context.Context) error {
			if down.Load() {
				return errors.New("connection refused")
			}
			return nil
		}
	}
	require.NoError(t, checkBalance(ctx, a, uid, nil))
	require.NoError(t, checkBalance(ctx, b, uid, nil))

	failBilling(t, a, 2)
	require.NoError(t, checkBalance(ctx, a, uid, nil), "two failures are not enough")
	failBilling(t, a, 1)
	require.True(t, billingRefused(checkBalance(ctx, a, uid, nil)), "the node that failed")
	require.True(t, e.mr.Exists(breakerKey))
	require.Eventually(t, func() bool { return billingRefused(checkBalance(ctx, b, uid, nil)) }, 5*time.Second, 20*time.Millisecond,
		"the other node adopts the opening")
	// The probes keep failing: still open, after several of them.
	time.Sleep(300 * time.Millisecond)
	require.True(t, billingRefused(precharge(ctx, a, &core.UsageRecord{UserID: uid, Price: &core.PriceRule{Expression: "flat(1)"}, RateMultiplier: decimal.NewFromInt(1)})))
	require.True(t, billingRefused(checkBalance(ctx, b, uid, nil)))

	down.Store(false)
	require.Eventually(t, func() bool { return checkBalance(ctx, a, uid, nil) == nil }, 5*time.Second, 20*time.Millisecond)
	require.False(t, e.mr.Exists(breakerKey))
	require.Eventually(t, func() bool { return checkBalance(ctx, b, uid, nil) == nil }, 5*time.Second, 20*time.Millisecond,
		"the other node sees it closed")
}

// A billed row closes the breaker at once, whoever bills it; failures of
// the statement's own (not the database's) and cancellations never open
// it, and a success in between starts the count again.
func TestBreakerCountsOnlyTheDatabasesFailures(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	uid := e.user("breaker-count@test.invalid")
	e.seed(uid, "5")
	s := e.svc
	s.StartBreaker(BreakerOptions{Failures: 3, Probe: time.Hour})
	for range 10 {
		s.breaker.observe(ctx, errors.New("price expression not found"))
		s.breaker.observe(ctx, context.Canceled)
	}
	failBilling(t, s, 2)
	s.breaker.observe(ctx, nil)
	failBilling(t, s, 2)
	require.NoError(t, checkBalance(ctx, s, uid, nil))

	failBilling(t, s, 1)
	require.True(t, billingRefused(checkBalance(ctx, s, uid, nil)))
	s.breaker.observe(ctx, nil) // a row billed
	require.NoError(t, checkBalance(ctx, s, uid, nil))
	require.False(t, e.mr.Exists(breakerKey))
}
