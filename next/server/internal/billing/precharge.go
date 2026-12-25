package billing

import (
	"context"
	"errors"

	"github.com/shopspring/decimal"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store/model"
)

func (s *Service) PreConsumeTokens(ctx context.Context) (int64, error) {
	st, err := s.Settings(ctx)
	return st.PreConsumeTokens, err
}

func (s *Service) OutputReserveTokens(ctx context.Context) (int64, error) {
	st, err := s.Settings(ctx)
	return st.OutputReserveTokens, err
}

// ClientDisconnectPolicy implements the gateway's optional lookup of what a
// request pays when its client hangs up mid-answer (CONTRACTS §25.8).
func (s *Service) ClientDisconnectPolicy(ctx context.Context) (string, error) {
	st, err := s.Settings(ctx)
	return st.ClientDisconnectPolicy, err
}

// Precharge implements core.RequestPrecharger: it prices the request's
// estimate and admits the request when balance, what CheckBalance read for
// this request, covers it (admit). Nothing is reserved or written (CONTRACTS
// §63.7): the request is billed once, after it finished (BillUsage).
func (s *Service) Precharge(ctx context.Context, r *core.UsageRecord, balance decimal.Decimal) error {
	amount, err := quoteRecord(ctx, s, r)
	if err != nil {
		return err
	}
	if amount.IsNegative() {
		return errors.New("invalid negative precharge")
	}
	if amount.IsZero() {
		return nil
	}
	if err := s.checkBreaker(); err != nil {
		return err
	}
	return s.admit(ctx, balance, r.OverdraftLimit, amount)
}

// CheckBalance implements core.BalanceGate: admit without an estimate, on the
// cached balance it returns.
func (s *Service) CheckBalance(ctx context.Context, userID int64, overdraft *decimal.Decimal) (decimal.Decimal, error) {
	if err := s.checkBreaker(); err != nil {
		return decimal.Zero, err
	}
	bal, err := s.Balance(ctx, userID)
	if err != nil {
		return decimal.Zero, err
	}
	return bal, s.admit(ctx, bal, overdraft, decimal.Zero)
}

// admit lets a request through when bal minus its estimate stays above
// min_balance minus the user's overdraft limit: overdraft, else the
// settings' max_overdraft_per_user. Concurrent requests read the same
// balance, so a user may end below that line by what is in flight.
func (s *Service) admit(ctx context.Context, bal decimal.Decimal, overdraft *decimal.Decimal, estimate decimal.Decimal) error {
	st, err := s.Settings(ctx)
	if err != nil {
		return err
	}
	limit := st.MaxOverdraftPerUser
	if overdraft != nil {
		limit = *overdraft
	}
	if meetsMin(bal.Sub(estimate), st.MinBalance.Sub(limit)) {
		return nil
	}
	return core.ErrInsufficientBalance.WithDetails(map[string]any{"balance": bal.String(),
		"min_balance": st.MinBalance.String(), "overdraft_limit": limit.String(), "estimate": estimate.String()})
}

// ensureBalanceRow inserts the user's balance row unless it exists.
func ensureBalanceRow(db *gorm.DB, userID int64) *gorm.DB {
	return db.Clauses(clause.OnConflict{DoNothing: true}).Create(&newBalance{UserID: userID})
}

// newBalance is a new user_balances row: the user alone, the balance and
// updated_at their defaults, and nothing read back.
type newBalance struct {
	UserID int64 `gorm:"column:user_id"`
}

func (newBalance) TableName() string { return model.UserBalance{}.TableName() }
