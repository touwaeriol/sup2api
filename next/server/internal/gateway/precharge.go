package gateway

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"time"

	"github.com/shopspring/decimal"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/tokenizer"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/usagerules"
)

// pluginPromptBytes caps the prompt text a plugin estimator is given (CONTRACTS
// §63): an estimate needs no more, and it keeps the EstimateUsage call small. It
// cuts a derived copy only; the request itself is not refused.
const (
	pluginPromptBytes    = 1 << 20
	prechargeGateTimeout = 15 * time.Second
)

// localTokenizerEstimate is the fallback estimate when the plugin does not
// implement EstimateUsage (or the endpoint has none): the local tokenizer
// counts the prompt and the caller's pre-consume floor is kept.
func localTokenizerEstimate(ctx context.Context, prompt string, floor int64) (*pluginv1.UsageReport, error) {
	n, _, err := tokenizer.Count(ctx, prompt, "")
	if err != nil {
		return nil, err
	}
	return &pluginv1.UsageReport{Tokens: &pluginv1.UsageTokens{InputTokens: max(n, floor)}}, nil
}

// outputReserve is the output an estimate counts at least. A reserve that
// cannot be read counts as none and does not refuse the request.
func (c *call) outputReserve(ctx context.Context, gate core.BalanceGate) int64 {
	reserve, err := gate.OutputReserveTokens(ctx)
	if err != nil {
		slog.WarnContext(ctx, "gateway: read output reserve, reserving none", "request_id", c.rid, "err", err)
		return 0
	}
	return max(reserve, 0)
}

func (c *call) effectiveUsageRules() manifest.UsageRules {
	if c.ep.Usage != nil {
		return *c.ep.Usage
	}
	return c.pf.Usage
}

// precharge runs only after billing type admission and before scheduling.
// The plugin reports units; the core owns the price snapshot and ledger.
// balance is what the request was admitted on so far.
func (c *call) precharge(ctx context.Context, balance decimal.Decimal) error {
	gate := c.g.d.Balance
	if gate == nil {
		return errors.New("billing precharger unavailable")
	}
	floor, err := gate.PreConsumeTokens(ctx)
	if err != nil {
		return err
	}
	var report *pluginv1.UsageReport
	if pb, exists := c.gen.Platform(c.platform); exists && pb.Client != nil {
		fields := usageRequestFields(c.ep.UsageRequestFields, c.body)
		// The local tokenizer counts the prompt up to tokenizer.MaxTextBytes.
		prompt := c.promptText(tokenizer.MaxTextBytes)
		in := &pluginv1.EstimateUsageRequest{Meta: c.meta(), Fields: fields, PreConsumeTokens: floor, Prompt: truncateUTF8(prompt, pluginPromptBytes)}
		estimator, ok := pb.Client.(interface {
			EstimateUsage(context.Context, *pluginv1.EstimateUsageRequest) (*pluginv1.UsageReport, error)
		})
		if !ok {
			return errors.New("plugin does not implement EstimateUsage")
		}
		estctx, cancel := context.WithTimeout(ctx, c.gw.hotpathTimeout())
		defer cancel()
		report, err = estimator.EstimateUsage(estctx, in)
		if err != nil {
			// Handle Unimplemented: non-task.submit endpoints fall back to local tokenizer
			if st, ok := status.FromError(err); ok && st.Code() == codes.Unimplemented {
				if c.ep.TaskSubmit() {
					return fmt.Errorf("task estimator unavailable: %w", err)
				}
				// Fall back to local tokenizer for non-task endpoints
				report, err = localTokenizerEstimate(ctx, prompt, floor)
				if err != nil {
					return err
				}
			} else {
				return err
			}
		}
	} else {
		if c.ep.TaskSubmit() {
			return errors.New("task estimator unavailable")
		}
		return c.prechargeLocal(ctx, gate, balance, floor)
	}
	if report == nil || report.Reserve != nil {
		return errors.New("invalid pre-upstream estimate")
	}
	t := report.GetTokens()
	for _, n := range []int64{t.GetInputTokens(), t.GetOutputTokens(), t.GetCacheReadTokens(), t.GetCacheCreationTokens(), t.GetCacheCreation_1HTokens()} {
		if !core.ValidTokenCount(n) {
			return errors.New("invalid estimated token count")
		}
	}

	// Reserve output tokens to prevent concurrent overdraft (CONTRACTS §25.8)
	outputReserve := c.outputReserve(ctx, gate)

	rec := *c.rec
	rec.Tokens = usagerules.Tokens(
		t.GetInputTokens(),
		max(t.GetOutputTokens(), outputReserve),
		t.GetCacheReadTokens(),
		t.GetCacheCreationTokens(),
		t.GetCacheCreation_1HTokens(),
	)
	rules := c.effectiveUsageRules()
	rec.UsageSemantics = rules.Semantics
	rec.Additional = c.estimatedAdditional(rec.Tokens, rules.Semantics)
	rec.Metrics = map[string]any{}
	for key, raw := range report.GetFacts() {
		fact, ok := rules.Facts[key]
		if !ok {
			return fmt.Errorf("undeclared estimated fact %q", key)
		}
		value, ok := usagerules.Fact(fact, raw)
		if !ok {
			return fmt.Errorf("invalid estimated fact %q", key)
		}
		if number, ok := value.(float64); ok && (math.IsNaN(number) || math.IsInf(number, 0)) {
			return fmt.Errorf("non-finite estimated fact %q", key)
		}
		rec.Metrics[key] = value
	}
	return c.commitGatePrecharge(ctx, gate, &rec, balance, floor, false)
}

func (c *call) commitGatePrecharge(ctx context.Context, gate core.BalanceGate, rec *core.UsageRecord, balance decimal.Decimal, floor int64, lazyPrompt bool) error {
	pctx, cancel := context.WithTimeout(ctx, prechargeGateTimeout)
	defer cancel()
	if err := gate.Precharge(pctx, rec, balance); err != nil {
		return err
	}
	c.precharged = &prechargeEstimate{
		tokens:     rec.Tokens,
		semantics:  rec.UsageSemantics,
		additional: rec.Additional,
		metrics:    rec.Metrics,
		lazyPrompt: lazyPrompt,
		floor:      floor,
	}
	return nil
}

// prechargeLocal admits a built-in platform request against its byte-length
// token upper bound first (skipping hot-path BPE tokenization whenever the
// user's balance covers the upper bound), falling back to exact BPE counting
// only when the upper-bound quote hits ErrInsufficientBalance.
func (c *call) prechargeLocal(ctx context.Context, gate core.BalanceGate, balance decimal.Decimal, floor int64) error {
	outputReserve := c.outputReserve(ctx, gate)
	rules := c.effectiveUsageRules()
	upperBytes := c.promptByteUpperBound(tokenizer.MaxTextBytes)
	upperInput := max(upperBytes, floor)
	if !core.ValidTokenCount(upperInput) || !core.ValidTokenCount(outputReserve) {
		return errors.New("invalid estimated token count")
	}
	lazy := upperBytes > floor

	rec := *c.rec
	rec.Tokens = usagerules.Tokens(upperInput, outputReserve, 0, 0, 0)
	rec.UsageSemantics = rules.Semantics
	rec.Additional = c.estimatedAdditional(rec.Tokens, rules.Semantics)
	rec.Metrics = map[string]any{}

	err := c.commitGatePrecharge(ctx, gate, &rec, balance, floor, lazy)
	if err == nil || !lazy || core.AsError(err).Code != core.ErrInsufficientBalance.Code || c.perRequestOnly() {
		return err
	}
	report, exactErr := localTokenizerEstimate(ctx, c.promptText(tokenizer.MaxTextBytes), floor)
	if exactErr != nil {
		return exactErr
	}
	exactInput := report.GetTokens().GetInputTokens()
	if !core.ValidTokenCount(exactInput) {
		return errors.New("invalid estimated token count")
	}
	if exactInput >= upperInput {
		return err
	}
	rec.Tokens = usagerules.Tokens(exactInput, outputReserve, 0, 0, 0)
	rec.Additional = c.estimatedAdditional(rec.Tokens, rules.Semantics)
	return c.commitGatePrecharge(ctx, gate, &rec, balance, floor, false)
}

// prechargeEstimate is the estimate the request was admitted on: the usage a
// client that hangs up before the usage event is billed instead (CONTRACTS
// §25.8). Nothing was reserved for it.
type prechargeEstimate struct {
	tokens     core.UsageTokens
	semantics  string
	additional []core.PricedUsage
	metrics    map[string]any
	lazyPrompt bool
	floor      int64
}
