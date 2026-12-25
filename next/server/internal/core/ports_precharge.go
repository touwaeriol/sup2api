package core

import (
	"context"

	"github.com/shopspring/decimal"
)

// RequestPrecharger admits a request on its estimate before any upstream
// traffic: the estimate is priced and checked against balance, the one
// BalanceGate.CheckBalance read for the same request, and nothing is
// reserved or written (CONTRACTS §165). The request is billed once, after it
// finished (UsageBiller).
type RequestPrecharger interface {
	// PreConsumeTokens is the least input an estimate counts, in tokens.
	PreConsumeTokens(context.Context) (int64, error)
	// OutputReserveTokens is the least output an estimate counts, in tokens;
	// 0 reserves none (CONTRACTS §25.8).
	OutputReserveTokens(context.Context) (int64, error)
	Precharge(ctx context.Context, r *UsageRecord, balance decimal.Decimal) error
}
