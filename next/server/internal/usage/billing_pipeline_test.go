package usage

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/event"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/testutil"
)

// The billing pipeline of CONTRACTS §63.7: rows inserted pending and priced,
// a bounded pool billing each with one autocommitted statement, and
// RetryPending behind it.

// unpriceable is a record whose price fails, at insert and on every retry:
// no expression and nothing in the price history to find one by.
func (f *fixture) unpriceable(id string) *core.UsageRecord {
	rec := f.record(id, true)
	rec.Price = &core.PriceRule{Mode: "expression", ExprHash: "missing"}
	return rec
}

// assertBilledOnce checks the ledger against the rows: every billed row
// with a cost has exactly one usage:{request_id} ledger row, no other row
// has one, the user's balance moved by the billed costs and is the sum of
// the user's ledger.
func (f *fixture) assertBilledOnce(start decimal.Decimal) {
	f.t.Helper()
	require.Equal(f.t, "0", f.scalar(`SELECT count(*) FROM usage_logs u WHERE u.billing_status = 'billed' AND u.total_cost > 0
		AND (SELECT count(*) FROM balance_ledger l WHERE l.idempotency_key = 'usage:' || u.request_id) <> 1`), "billed rows without one charge")
	require.Equal(f.t, "0", f.scalar(`SELECT count(*) FROM usage_logs u WHERE u.billing_status <> 'billed'
		AND EXISTS (SELECT 1 FROM balance_ledger l WHERE l.idempotency_key = 'usage:' || u.request_id)`), "charged rows not billed")
	var billed decimal.Decimal
	require.NoError(f.t, f.db.SQL.QueryRowContext(context.Background(),
		`SELECT COALESCE(sum(total_cost), 0) FROM usage_logs WHERE user_id = $1 AND billing_status = 'billed'`, f.user).Scan(&billed))
	require.True(f.t, start.Sub(f.balance()).Equal(billed), "balance moved %s, billed %s", start.Sub(f.balance()), billed)
	require.Equal(f.t, "true", f.scalar(`SELECT (SELECT sum(delta) FROM balance_ledger WHERE user_id = $1) = (SELECT balance FROM user_balances WHERE user_id = $1)`, f.user))
}

// (1) Two nodes (services with their own pools) share one PostgreSQL and
// take 20000 records of one user at once: 30% free, 5% repeating a request
// id (on either node), 1% unpriceable. Every billed row is charged exactly
// once, free rows never, the balance moves by what was billed, and once
// quiet nothing is pending: the unpriceable rows stay failed and RetryPending
// counts their attempts.
func TestPipelineTwoNodesOneUser(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	if _, err := f.bill.Apply(ctx, core.LedgerChange{UserID: f.user, Amount: decimal.NewFromInt(100000), Credit: true,
		Kind: core.LedgerKindAdminAdjust, IdempotencyKey: "pipeline-seed"}); err != nil {
		t.Fatal(err)
	}
	start := f.balance()
	db2, err := store.OpenSized(ctx, testutil.DSN(f.db), 20)
	require.NoError(t, err)
	t.Cleanup(db2.Close)
	opts := Options{FlushInterval: 10 * time.Millisecond, RetryInterval: time.Hour, RetryAfter: time.Millisecond, BillWorkers: 8}
	nodes := []*Service{
		New(f.db, f.ledger, f.bill, event.NewPublisher(f.db), opts),
		New(db2, f.ledger, f.bill, event.NewPublisher(db2), opts),
	}
	for _, n := range nodes {
		n.Start(ctx)
	}

	const total = 20000
	records := make([]*core.UsageRecord, total)
	unique := map[string]bool{}
	failing := 0
	for i := range total {
		id := fmt.Sprintf("p-%05d", i)
		if i%20 == 19 { // 5%: the request id of the record before
			id = fmt.Sprintf("p-%05d", i-1)
		}
		switch {
		case i%100 == 7:
			records[i] = f.unpriceable(id)
			failing++
		default:
			records[i] = f.record(id, i%10 >= 3)
		}
		unique[id] = true
	}
	var wg sync.WaitGroup
	for w := range 8 {
		wg.Go(func() {
			for i := w; i < total; i += 8 {
				nodes[i%2].Submit(records[i])
			}
		})
	}
	wg.Wait()
	for _, n := range nodes {
		n.Stop(ctx)
	}

	require.Equal(t, fmt.Sprint(len(unique)), f.scalar(`SELECT count(*) FROM usage_logs`))
	require.Equal(t, "0", f.scalar(`SELECT count(*) FROM usage_logs WHERE billing_status = 'pending'`))
	require.Equal(t, fmt.Sprint(failing), f.scalar(`SELECT count(*) FROM usage_logs WHERE billing_status = 'failed'`))
	require.Equal(t, "0", f.scalar(`SELECT count(*) FROM usage_logs WHERE billing_status = 'free'
		AND EXISTS (SELECT 1 FROM balance_ledger l WHERE l.idempotency_key = 'usage:' || request_id)`))
	f.assertBilledOnce(start)

	// Quiet: RetryPending finds only the unpriceable rows, and counts.
	for range 2 {
		n, err := nodes[0].RetryPending(ctx)
		require.NoError(t, err)
		require.Equal(t, failing, n)
	}
	// Its insert and the two runs (a run at start may have counted too).
	minAttempts, err := strconv.Atoi(f.scalar(`SELECT min((billing_detail->>'attempts')::int) FROM usage_logs WHERE billing_status = 'failed'`))
	require.NoError(t, err)
	require.GreaterOrEqual(t, minAttempts, 3)
	f.assertBilledOnce(start)
}

// (2) The insert transaction touches no balance: no statement of it names
// user_balances (or the ledger); the billing statement comes after COMMIT.
func TestPipelineInsertTouchesNoBalance(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	db, trace := testutil.Traced(f.db)
	svc := New(db, f.ledger, f.bill, event.NewPublisher(db), Options{})
	svc.billing.running.Store(true) // queue the rows, bill nothing
	trace.Take()
	_, err := svc.insert(ctx, []*core.UsageRecord{f.record("tx-1", true), f.record("tx-2", false), f.reserved("tx-3", "ref-3", core.UsageTokens{Input: 10})})
	require.NoError(t, err)
	statements := trace.Take()
	require.Contains(t, statements, "begin")
	require.Equal(t, "commit", statements[len(statements)-1])
	for _, s := range statements {
		require.NotContains(t, s, "user_balances")
		require.NotContains(t, s, "balance_ledger")
	}
	require.Len(t, svc.billing.queue, 2, "the billable rows wait for the pool")
	require.True(t, f.balance().Equal(decimal.NewFromInt(10)))
}

// (3) A billing error on every try of the pool leaves the row failed with
// its attempt written; RetryPending bills it, once however often it runs.
func TestPipelineBillingErrorThenRetry(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.ledger.fail.Store(billTries)
	// The scan at start may find the row still pending between the pool's tries
	// and take one of the injected failures: no retry until the first failure is checked.
	var retry atomic.Bool
	opts := f.svc.opts
	opts.CanRetry = retry.Load
	svc := New(f.db, f.ledger, f.bill, event.NewPublisher(f.db), opts)
	svc.Start(ctx)
	t.Cleanup(func() { svc.Stop(ctx) })
	svc.Submit(f.record("flaky", true))
	waitFor(t, func() bool { return f.scalar(`SELECT count(*) FROM usage_logs WHERE billing_status = 'failed'`) == "1" })
	require.Equal(t, "failed 1 ledger unavailable 0.70800000", f.scalar(`SELECT billing_status || ' ' || (billing_detail->>'attempts') || ' ' ||
		(billing_detail->>'error') || ' ' || total_cost::text FROM usage_logs WHERE request_id = 'flaky'`))
	require.True(t, f.balance().Equal(decimal.NewFromInt(10)))
	retry.Store(true) // a scan still to come may now meet the retries below: the row is billed once
	for range 3 {
		_, err := svc.RetryPending(ctx)
		require.NoError(t, err)
	}
	require.Equal(t, "billed 0.70800000", f.scalar(`SELECT billing_status || ' ' || total_cost::text FROM usage_logs WHERE request_id = 'flaky'`))
	svc.Stop(ctx)
	f.assertBilledOnce(decimal.NewFromInt(10))
}

// (4) A failed attempt is counted even when the caller's context is gone.
// The row's own failure (not the database's) counts: 4 before, 5 after.
func TestMarkFailedOutlivesItsContext(t *testing.T) {
	f := newFixture(t)
	f.holdBilling()
	_, err := f.svc.insert(context.Background(), []*core.UsageRecord{f.record("gone", true)})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f.svc.markFailed(ctx, "gone", 4, errors.New("deadline"))
	require.Equal(t, "failed 5 deadline", f.scalar(`SELECT billing_status || ' ' || (billing_detail->>'attempts') || ' ' ||
		(billing_detail->>'error') FROM usage_logs WHERE request_id = 'gone'`))
}

// gatedLedger holds every BillUsage until gate is closed.
type gatedLedger struct {
	*flakyLedger
	gate chan struct{}
}

func (g *gatedLedger) BillUsage(ctx context.Context, in core.BillInput) (core.BillResult, error) {
	<-g.gate
	return g.flakyLedger.BillUsage(ctx, in)
}

// (5) A full billing queue bills on the inserting goroutine: however many
// rows wait, the pool's goroutines do not grow with them.
func TestPipelineFullQueueAddsNoGoroutines(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	ledger := &gatedLedger{flakyLedger: f.ledger, gate: make(chan struct{})}
	svc := New(f.db, ledger, f.bill, event.NewPublisher(f.db), Options{Workers: 1, BillWorkers: 2, BillQueue: 3, FlushInterval: time.Millisecond})
	svc.Start(ctx)
	base := runtime.NumGoroutine()
	for i := range 200 {
		svc.Submit(f.record(fmt.Sprintf("gated-%03d", i), true))
	}
	// Two workers hold a row each, three wait in the queue, the insert
	// worker bills the next itself; the other records wait in the record
	// queue, not in goroutines.
	waitFor(t, func() bool { return len(svc.billing.queue) == 3 })
	time.Sleep(100 * time.Millisecond)
	require.LessOrEqual(t, runtime.NumGoroutine(), base+5, "goroutines grew with the rows")
	close(ledger.gate)
	svc.Stop(ctx)
	require.Equal(t, "200", f.scalar(`SELECT count(*) FROM usage_logs WHERE billing_status = 'billed'`))
	f.assertBilledOnce(decimal.NewFromInt(10))
}

// (6) Stop leaves what the pool did not bill pending, and the next start's
// RetryPending bills it.
func TestPipelineRowsLeftAtStopBilledAtStart(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.holdBilling() // a pool that stops before it bills them
	batch := make([]*core.UsageRecord, 5)
	for i := range batch {
		batch[i] = f.record(fmt.Sprintf("left-%d", i), true)
	}
	f.svc.process(ctx, batch)
	f.svc.Stop(ctx)
	require.Equal(t, "5", f.scalar(`SELECT count(*) FROM usage_logs WHERE billing_status = 'pending'`))

	next := New(f.db, f.ledger, f.bill, event.NewPublisher(f.db), Options{RetryAfter: time.Millisecond})
	next.Start(ctx)
	waitFor(t, func() bool { return f.scalar(`SELECT count(*) FROM usage_logs WHERE billing_status = 'billed'`) == "5" })
	next.Stop(ctx)
	f.assertBilledOnce(decimal.NewFromInt(10))
}

// (7) core.usage.settlement_retry is a cluster task every minute, bounded
// by five minutes (a cluster task always needs admission: no RequireWork).
func TestRetryTaskIsClusterEveryMinute(t *testing.T) {
	spec := New(nil, nil, nil, nil, Options{}).RetryTaskSpec()
	require.Equal(t, []any{core.TaskCluster, time.Minute, 5 * time.Minute, false},
		[]any{spec.Scope, spec.Every, spec.Timeout, spec.RequireWork})
}

// (8) A plugin's estimate is billed reserved with its reconcile entry, and
// the reconcile loop settles it from the real usage.
func TestPipelineReservedRowReconciles(t *testing.T) {
	rf := reconcileFixture(t)
	ctx := context.Background()
	before := rf.balance()
	rf.svc.Start(ctx)
	rf.svc.Submit(rf.reserved("res-pipe", "task-pipe", core.UsageTokens{Input: 1000, Output: 100}))
	waitFor(t, func() bool { return rf.scalar(`SELECT count(*) FROM pending_settlements`) == "1" })
	require.Equal(t, StatusReserved, rf.scalar(`SELECT billing_status FROM usage_logs WHERE request_id = 'res-pipe'`))
	require.Equal(t, "vid task-pipe pending", rf.scalar(`SELECT p.plugin_key || ' ' || p.ref_id || ' ' || p.state
		FROM pending_settlements p JOIN usage_logs u ON u.id = p.usage_log_id WHERE u.request_id = 'res-pipe'`))
	require.True(t, before.Sub(rf.balance()).Equal(rf.cost("res-pipe")))

	rf.plugin.parse = func(*monitorCall) (*pluginv1.ReconcileResult, error) {
		return &pluginv1.ReconcileResult{State: pluginv1.ReconcileResult_SETTLED, Tokens: &pluginv1.UsageTokens{InputTokens: 4000, OutputTokens: 400}}, nil
	}
	rf.due()
	rf.svc.ReconcileDue(ctx)
	require.Equal(t, SettleStateSettled, rf.scalar(`SELECT state FROM pending_settlements`))
	require.Equal(t, StatusBilled, rf.scalar(`SELECT billing_status FROM usage_logs WHERE request_id = 'res-pipe'`))
	require.True(t, before.Sub(rf.balance()).Equal(rf.cost("res-pipe")), "the reconcile moved the balance to the settled cost")
	rf.svc.Stop(ctx)
}

// A row a retry marked failed while the pool still held it keeps its cost
// and is billed by the pool at its price.
func TestPoolBillsAtItsPriceAfterAFailedRetry(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.holdBilling()
	_, err := f.svc.insert(ctx, []*core.UsageRecord{f.record("held", true)})
	require.NoError(t, err)
	in := <-f.svc.billing.queue
	f.svc.markFailed(ctx, "held", 2, errors.New("retry failed"))
	require.Equal(t, "failed 0.70800000", f.scalar(`SELECT billing_status || ' ' || total_cost::text FROM usage_logs WHERE request_id = 'held'`))
	require.NoError(t, f.svc.bill(ctx, in))
	require.Equal(t, "billed 0.70800000", f.scalar(`SELECT billing_status || ' ' || total_cost::text FROM usage_logs WHERE request_id = 'held'`))
	f.assertBilledOnce(decimal.NewFromInt(10))
}

// A batch whose retries use up its time still has its good records
// inserted one by one, each with time of its own; only the bad one is lost.
func TestProcessRecordsOutliveTheBatchTimeout(t *testing.T) {
	f := newFixture(t)
	bad := f.record("bad-nul", true)
	bad.ErrorMessage = "nul \x00 byte" // text cannot hold it: the INSERT fails
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	f.svc.process(ctx, []*core.UsageRecord{f.record("good-1", true), bad, f.record("good-2", false)})
	require.Equal(t, "good-1 good-2", f.scalar(`SELECT string_agg(request_id, ' ' ORDER BY request_id) FROM usage_logs`))
	require.Equal(t, "billed", f.scalar(`SELECT billing_status FROM usage_logs WHERE request_id = 'good-1'`))
}

// A task whose usage row is not billed yet (failed here; pending alike) is
// asked about again later, without spending an attempt and without the
// plugin; once billed, it reconciles as before.
func TestTaskWithUnbilledUsageIsRescheduled(t *testing.T) {
	rf := reconcileFixtureWith(t, &core.Account{AccountRef: core.AccountRef{ID: 7, PluginKey: "vid", Type: "vid_key"}, Status: "active"})
	f, ctx := rf.fixture, context.Background()
	gen := f.svc.rec.Registry.Current().(*recGen)
	gen.pf.Endpoints = append(gen.pf.Endpoints, queryEndpoint())
	r := f.reserved("unbilled-task", "raw-unbilled", core.UsageTokens{Input: 1000, Output: 100})
	id, err := f.svc.BeginTask(ctx, core.TaskIntent{RequestID: r.RequestID, PluginKey: r.PluginKey, Kind: "video", UserID: r.UserID,
		APIKeyID: r.APIKeyID, GroupID: r.GroupID, AccountID: 7, Model: r.Model, Protocol: r.Protocol})
	require.NoError(t, err)
	body := []byte(`{"id":"raw-unbilled","status":"queued"}`)
	require.NoError(t, f.svc.ReceiveTask(ctx, r.RequestID, 200, body, ""))
	f.ledger.fail.Store(billTries)
	require.NoError(t, commitTask(f.svc, core.TaskRegistration{PublicID: id, UpstreamID: "raw-unbilled", Kind: "video", Snapshot: body,
		IDPaths: []string{"id"}, Deadline: time.Hour, Record: r}))
	require.Equal(t, StatusFailed, f.scalar(`SELECT billing_status FROM usage_logs WHERE request_id = 'unbilled-task'`))

	asked := 0
	rf.plugin.parse = func(*monitorCall) (*pluginv1.ReconcileResult, error) {
		asked++
		return &pluginv1.ReconcileResult{State: pluginv1.ReconcileResult_SETTLED, TaskSnapshotJson: `{"id":"raw-unbilled","status":"succeeded"}`,
			Tokens: &pluginv1.UsageTokens{InputTokens: 1000, OutputTokens: 100}}, nil
	}
	_, err = f.db.SQL.ExecContext(ctx, `UPDATE async_tasks SET next_check_at = now() WHERE public_id = $1`, id)
	require.NoError(t, err)
	es, err := f.svc.claimTasks(ctx, 1)
	require.NoError(t, err)
	require.Len(t, es, 1)
	f.svc.reconcileTask(ctx, es[0])
	require.Zero(t, asked, "the plugin was asked about an unbilled task")
	require.Equal(t, "pending 0 true usage row not billed yet", f.scalar(`SELECT observation_status || ' ' || attempts || ' ' ||
		(next_check_at > now() + interval '30 seconds') || ' ' || last_error FROM async_tasks WHERE public_id = $1`, id))
	es, err = f.svc.claimTasks(ctx, 1)
	require.NoError(t, err)
	require.Empty(t, es, "claimed again at once")

	_, err = f.svc.RetryPending(ctx)
	require.NoError(t, err)
	require.Equal(t, StatusReserved, f.scalar(`SELECT billing_status FROM usage_logs WHERE request_id = 'unbilled-task'`))
	_, err = f.db.SQL.ExecContext(ctx, `UPDATE async_tasks SET next_check_at = now() WHERE public_id = $1`, id)
	require.NoError(t, err)
	es, err = f.svc.claimTasks(ctx, 1)
	require.NoError(t, err)
	require.Len(t, es, 1)
	f.svc.reconcileTask(ctx, es[0])
	require.Equal(t, 1, asked)
	require.Equal(t, StatusBilled, f.scalar(`SELECT billing_status FROM usage_logs WHERE request_id = 'unbilled-task'`))
}

// cancellingLedger stops the run (cancel) in the middle of a BillUsage.
type cancellingLedger struct {
	*flakyLedger
	cancel context.CancelFunc
}

func (c *cancellingLedger) BillUsage(ctx context.Context, _ core.BillInput) (core.BillResult, error) {
	c.cancel()
	<-ctx.Done()
	return core.BillResult{}, ctx.Err()
}

// A retry cut short by Stop (its context cancelled) does not count as a
// failed attempt.
func TestRetryStoppedCountsNoAttempt(t *testing.T) {
	f := newFixture(t)
	f.holdBilling()
	_, err := f.svc.insert(context.Background(), []*core.UsageRecord{f.record("stopped", true)})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc := New(f.db, &cancellingLedger{flakyLedger: f.ledger, cancel: cancel}, f.bill, event.NewPublisher(f.db), Options{RetryAfter: time.Millisecond})
	_, err = svc.RetryPending(ctx)
	require.NoError(t, err)
	require.Equal(t, "pending 1", f.scalar(`SELECT billing_status || ' ' || (billing_detail->>'attempts') FROM usage_logs WHERE request_id = 'stopped'`))
}
