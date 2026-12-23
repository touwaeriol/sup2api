package billing

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/event"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/testutil"
)

func TestPreConsumeSettings(t *testing.T) {
	e := newEnv(t)
	uid := e.user("settings@test.invalid")
	out := data(e.mustCall(uid, 200, "GET", "/settings/billing", nil))
	if out["pre_consume_tokens"] != float64(500) || out["max_overdraft_per_user"] != "0" {
		t.Fatalf("default: %v", out)
	}
	e.mustCall(uid, 200, "PUT", "/settings/billing", map[string]any{"pre_consume_tokens": 1200})
	e.mustCall(uid, 200, "PUT", "/settings/billing", map[string]any{"min_balance": "0.1"})
	n, err := e.svc.PreConsumeTokens(context.Background())
	if err != nil || n != 1200 {
		t.Fatalf("persisted %d %v", n, err)
	}
	for _, v := range []any{-1, 1.5, 100000001} {
		code, _ := e.call(uid, "PUT", "/settings/billing", map[string]any{"pre_consume_tokens": v})
		if code < 400 {
			t.Fatalf("accepted %v", v)
		}
	}
	// The default overdraft limit: 0 to 1000000, 8 decimal places.
	out = data(e.mustCall(uid, 200, "PUT", "/settings/billing", map[string]any{"max_overdraft_per_user": "12.5"}))
	require.Equal(t, "12.5", out["max_overdraft_per_user"])
	st, err := loadSettings(context.Background(), e.db.Gorm)
	require.NoError(t, err)
	require.Equal(t, "12.5", st.MaxOverdraftPerUser.String())
	require.Equal(t, int64(1200), st.PreConsumeTokens, "a patch keeps the other fields")
	for _, v := range []string{"-1", "1000000.1", "0.000000001"} {
		code, _ := e.call(uid, "PUT", "/settings/billing", map[string]any{"max_overdraft_per_user": v})
		require.Equal(t, 400, code, "accepted %s", v)
	}
}

// Admission: the cached balance minus the estimate must stay above
// min_balance minus the overdraft limit, the user's own or the settings'
// default; equal is refused. Nothing is written.
func TestAdmissionOverdraftBoundaries(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	uid := e.user("admission@test.invalid")
	e.seed(uid, "1")
	rec := func(estimate string, own *decimal.Decimal) *core.UsageRecord {
		return &core.UsageRecord{RequestID: "r-" + estimate, UserID: uid, OverdraftLimit: own,
			Price: &core.PriceRule{Expression: "flat(" + estimate + ")"}, RateMultiplier: decimal.NewFromInt(1)}
	}
	insufficient := func(err error) bool { return core.AsError(err).Code == core.ErrInsufficientBalance.Code }

	// Default 0: balance 1 admits an estimate below 1, not 1 itself.
	require.NoError(t, precharge(ctx, e.svc, rec("0.99", nil)))
	require.True(t, insufficient(precharge(ctx, e.svc, rec("1", nil))), "equal to the line")
	require.NoError(t, checkBalance(ctx, e.svc, uid, nil))

	// The settings' default lowers the line: 1 - 3 > 0 - 2.5 holds, 1 - 3.5 does not.
	e.exec(`INSERT INTO settings(key, value) VALUES('billing', '{"max_overdraft_per_user":"2.5"}')
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`)
	e.svc.invalidate()
	require.NoError(t, precharge(ctx, e.svc, rec("3", nil)))
	require.True(t, insufficient(precharge(ctx, e.svc, rec("3.5", nil))))

	// The user's own limit wins, lower or higher than the default.
	require.True(t, insufficient(precharge(ctx, e.svc, rec("3", dec("0")))))
	require.NoError(t, precharge(ctx, e.svc, rec("10", dec("9.5"))))
	require.True(t, insufficient(precharge(ctx, e.svc, rec("10.5", dec("9.5")))))

	// A negative balance within the limit is admitted, below it is not.
	e.mr.Del(balanceKey(uid))
	_, err := e.svc.Apply(ctx, core.LedgerChange{UserID: uid, Amount: decimal.NewFromInt(3), Kind: core.LedgerKindAdminAdjust, IdempotencyKey: "debit"})
	require.NoError(t, err)
	require.NoError(t, checkBalance(ctx, e.svc, uid, nil), "-2 > -2.5")
	require.True(t, insufficient(checkBalance(ctx, e.svc, uid, dec("2"))), "-2 is not above -2")
	err = checkBalance(ctx, e.svc, uid, dec("1"))
	require.Equal(t, map[string]any{"balance": "-2", "min_balance": "0", "overdraft_limit": "1", "estimate": "0"}, core.AsError(err).Details)

	require.Equal(t, 0, e.count(`SELECT count(*) FROM balance_ledger WHERE ref_type = 'precharge'`))
}

// Admission makes no PostgreSQL round trip while the balance is cached and
// the settings are loaded; a miss of many requests at once reads the
// balance once (singleflight).
func TestAdmissionRoundTrips(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	uid := e.user("admission-trips@test.invalid")
	e.seed(uid, "5")
	db, trace := testutil.Traced(e.db)
	svc := New(db, e.rdb, e.bus, event.NewPublisher(db), nil)
	t.Cleanup(svc.Close)
	rec := &core.UsageRecord{RequestID: "r", UserID: uid, Price: &core.PriceRule{Expression: "flat(1)"}, RateMultiplier: decimal.NewFromInt(1)}
	require.NoError(t, precharge(ctx, svc, rec)) // loads the settings
	trace.Take()
	for range 5 {
		require.NoError(t, checkBalance(ctx, svc, uid, nil))
		require.NoError(t, precharge(ctx, svc, rec))
	}
	require.Empty(t, trace.Take(), "admission on a cached balance")

	// Hold the balance read until every request has missed the cache.
	e.mr.Del(balanceKey(uid))
	lock := e.begin()
	require.NoError(t, lock.Exec(`LOCK TABLE user_balances IN ACCESS EXCLUSIVE MODE`).Error)
	var wg sync.WaitGroup
	errs := make(chan error, 50)
	for range 50 {
		wg.Go(func() { errs <- checkBalance(ctx, svc, uid, nil) })
	}
	e.waitForLockWaiters(1)
	time.Sleep(200 * time.Millisecond) // the other 49 join the flight
	require.NoError(t, lock.Commit().Error)
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	reads := 0
	for _, st := range trace.Take() {
		if strings.Contains(st, `FROM "balance_ledger"`) {
			reads++
		}
	}
	require.Equal(t, 1, reads, "balance reads for one miss")
}

// A balance read stuck in PostgreSQL holds admission no longer than the
// request's own context; the read itself goes on, bounded, for the others.
func TestAdmissionHonoursTheRequestContext(t *testing.T) {
	e := newEnv(t)
	uid := e.user("admission-stuck@test.invalid")
	e.seed(uid, "5")
	e.mr.Del(balanceKey(uid))
	lock := e.begin()
	require.NoError(t, lock.Exec(`LOCK TABLE user_balances IN ACCESS EXCLUSIVE MODE`).Error)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := checkBalance(ctx, e.svc, uid, nil)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Less(t, time.Since(start), 2*time.Second)
	require.NoError(t, lock.Commit().Error)
	// The flight finishes after the lock and fills the cache.
	require.Eventually(t, func() bool { return e.mr.Exists(balanceKey(uid)) }, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, checkBalance(context.Background(), e.svc, uid, nil))
}
