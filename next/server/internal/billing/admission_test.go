package billing

import (
	"context"
	"testing"

	"github.com/redis/go-redis/v9"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/event"
)

// checkBalance is CheckBalance without the balance it read.
func checkBalance(ctx context.Context, s *Service, userID int64, overdraft *decimal.Decimal) error {
	_, err := s.CheckBalance(ctx, userID, overdraft)
	return err
}

// precharge is Precharge on the balance of the moment.
func precharge(ctx context.Context, s *Service, r *core.UsageRecord) error {
	balance, err := s.Balance(ctx, r.UserID)
	if err != nil {
		return err
	}
	return s.Precharge(ctx, r, balance)
}

// cmdLog keeps the names of the commands a client sends, one per round trip.
type cmdLog struct{ sent []string }

func (l *cmdLog) DialHook(next redis.DialHook) redis.DialHook { return next }
func (l *cmdLog) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		l.sent = append(l.sent, cmd.Name())
		return next(ctx, cmd)
	}
}
func (l *cmdLog) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		l.sent = append(l.sent, "pipeline")
		return next(ctx, cmds)
	}
}

// One request reads its balance once: the estimate is judged on what
// CheckBalance read, by the same line and with the same refusal.
func TestAdmissionReadsTheBalanceOnce(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	uid := e.user("admission-once@test.invalid")
	e.seed(uid, "5")
	rdb := redis.NewClient(&redis.Options{Addr: e.mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	svc := New(e.db, rdb, e.bus, event.NewPublisher(e.db), nil)
	t.Cleanup(svc.Close)
	require.NoError(t, checkBalance(ctx, svc, uid, nil)) // fills the cache
	log := &cmdLog{}
	rdb.AddHook(log)

	for _, c := range []struct {
		estimate string
		own      *decimal.Decimal
		refused  bool
	}{
		{"4.99", nil, false},
		{"5", nil, true}, // equal to the line
		{"5", dec("0.01"), false},
		{"7", dec("2"), true},
		{"0", nil, false},
	} {
		log.sent = nil
		balance, err := svc.CheckBalance(ctx, uid, c.own)
		require.NoError(t, err)
		require.Equal(t, "5", balance.String())
		err = svc.Precharge(ctx, &core.UsageRecord{UserID: uid, OverdraftLimit: c.own,
			Price: &core.PriceRule{Expression: "flat(" + c.estimate + ")"}, RateMultiplier: decimal.NewFromInt(1)}, balance)
		require.Equal(t, []string{"get"}, log.sent, "estimate %s", c.estimate)
		if !c.refused {
			require.NoError(t, err, "estimate %s", c.estimate)
			continue
		}
		limit := "0"
		if c.own != nil {
			limit = c.own.String()
		}
		require.Equal(t, core.ErrInsufficientBalance.Code, core.AsError(err).Code)
		require.Equal(t, map[string]any{"balance": "5", "min_balance": "0", "overdraft_limit": limit, "estimate": c.estimate}, core.AsError(err).Details)
	}
}
