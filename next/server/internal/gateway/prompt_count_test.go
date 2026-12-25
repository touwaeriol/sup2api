package gateway

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/sdk/platforms"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/tokenizer"
)

// tokenBudgetGate charges $0.001 per estimated input+output token against balance.
type tokenBudgetGate struct {
	*fakeBalance
	balance decimal.Decimal
	floor   int64
	calls   []core.UsageTokens
}

func (g *tokenBudgetGate) PreConsumeTokens(context.Context) (int64, error) { return g.floor, nil }

func (g *tokenBudgetGate) CheckBalance(context.Context, int64, *decimal.Decimal) (decimal.Decimal, error) {
	return g.balance, nil
}

func (g *tokenBudgetGate) Precharge(_ context.Context, r *core.UsageRecord, balance decimal.Decimal) error {
	g.calls = append(g.calls, r.Tokens)
	if r.Price != nil && r.Price.PerRequest {
		cost := decimal.NewFromInt(1)
		if balance.LessThan(cost) {
			return core.ErrInsufficientBalance
		}
		return nil
	}
	total := r.Tokens.Input + r.Tokens.Output
	cost := decimal.New(total, -3)
	if balance.LessThan(cost) {
		return core.ErrInsufficientBalance
	}
	return nil
}

// A 64KB prompt with generous balance is admitted via the byte upper bound
// without running BPE tokenization or extracting prompt text on the hot path,
// and settles the upstream's reported usage normally.
func TestFastPathPrechargeSkipsBPEWhenBalanceCoversUpperBound(t *testing.T) {
	e := newEnv(t)
	// $1,000 easily covers 64KB upper bound (~$65).
	gate := &tokenBudgetGate{fakeBalance: e.balance, balance: decimal.NewFromInt(1000), floor: 100}
	e.gw.d.Balance = gate

	largePrompt := strings.Repeat("The quick brown fox jumps over the lazy dog. ", 1500) // ~67.5 KB
	reqBody := body(testModel, false)
	reqBody["messages"] = []any{map[string]any{"role": "user", "content": largePrompt}}

	// Verify on a direct call that precharge leaves promptCache untouched (0 prompt extraction / 0 BPE).
	raw, err := json.Marshal(reqBody)
	require.NoError(t, err)
	pf := builtinPlatform(t, "anthropic")
	ep := endpointOf(t, pf, "anthropic.messages")
	cl := &call{
		g:         e.gw,
		gen:       e.gen,
		platform:  "anthropic",
		pf:        pf,
		ep:        ep,
		body:      raw,
		model:     testModel,
		price:     e.pricer.rules[testModel],
		principal: e.auth.keys[testKey],
		rec:       &core.UsageRecord{Price: e.pricer.rules[testModel]},
	}
	require.NoError(t, cl.precharge(context.Background(), gate.balance))
	require.Nil(t, cl.promptCache, "fast-path admission must not extract or tokenize prompt text")
	require.NotNil(t, cl.precharged)
	require.True(t, cl.precharged.lazyPrompt)
	require.Equal(t, int64(len(raw)), cl.precharged.tokens.Input)
	require.Len(t, gate.calls, 1)

	// Full E2E request settles upstream's actual reported tokens (input=11, output=7 in fakeUpstream).
	gate.calls = nil
	r := e.messages(reqBody)
	require.Equal(t, 200, r.status, string(r.body))
	rec := e.record()
	require.True(t, rec.Success)
	require.True(t, rec.Billable)
	require.Len(t, gate.calls, 1)
	require.Less(t, rec.Tokens.Input, int64(1000), "settled record must carry upstream usage, not byte upper bound")
}

// When the user's balance is smaller than the 64KB byte upper bound's cost
// (~$68) but comfortably covers the exact BPE token count's cost (~$15),
// precharge falls back to exact BPE counting and ADMITS the request instead of
// falsely rejecting with 402/insufficient balance.
func TestFastPathPrechargeTightBalanceFallsBackToExactBPE(t *testing.T) {
	e := newEnv(t)
	largePrompt := strings.Repeat("The quick brown fox jumps over the lazy dog. ", 1500) // ~67.5 KB (~15,000 BPE tokens)
	exactTokens, _, err := tokenizer.Count(context.Background(), largePrompt, "")
	require.NoError(t, err)
	require.Less(t, exactTokens, int64(20_000))

	// $25 covers ~25,000 tokens (> exactTokens ~15,000, < ~67,500 byte upper bound).
	gate := &tokenBudgetGate{fakeBalance: e.balance, balance: decimal.NewFromInt(25), floor: 100}
	e.gw.d.Balance = gate

	reqBody := body(testModel, false)
	reqBody["messages"] = []any{map[string]any{"role": "user", "content": largePrompt}}
	r := e.messages(reqBody)
	require.Equal(t, 200, r.status, "tight-balance request must be admitted via exact BPE fallback: %s", string(r.body))
	rec := e.record()
	require.True(t, rec.Success)
	require.Len(t, gate.calls, 2, "1st call upper bound, 2nd call exact BPE fallback")
	require.Greater(t, gate.calls[0].Input, int64(60_000))
	require.Equal(t, exactTokens, gate.calls[1].Input)

	// Truly insufficient balance ($5 < ~$15 exact BPE cost) is still rejected before upstream.
	gate.calls = nil
	gate.balance = decimal.NewFromInt(5)
	r = e.messages(reqBody)
	require.GreaterOrEqual(t, r.status, 400)
	e.record()
	require.Len(t, gate.calls, 2)
}

// PerRequest prices do not depend on token counts: insufficient balance on a
// PerRequest rule never wastes CPU running BPE tokenization.
func TestFastPathPrechargePerRequestSkipsBPEEvenOnInsufficientBalance(t *testing.T) {
	e := newEnv(t)
	perReqRule := &core.PriceRule{ID: 77, Model: testModel, Mode: "visual", PerRequest: true, Expression: "1", ExprHash: "pr"}
	e.pricer.rules[testModel] = perReqRule
	gate := &tokenBudgetGate{fakeBalance: e.balance, balance: decimal.NewFromFloat(0.10), floor: 100}
	e.gw.d.Balance = gate

	largePrompt := strings.Repeat("hello world ", 6000)
	raw, err := json.Marshal(map[string]any{
		"model":    testModel,
		"messages": []any{map[string]any{"role": "user", "content": largePrompt}},
	})
	require.NoError(t, err)
	pf := builtinPlatform(t, "anthropic")
	ep := endpointOf(t, pf, "anthropic.messages")
	cl := &call{
		g:         e.gw,
		gen:       e.gen,
		platform:  "anthropic",
		pf:        pf,
		ep:        ep,
		body:      raw,
		model:     testModel,
		price:     perReqRule,
		principal: e.auth.keys[testKey],
		rec:       &core.UsageRecord{Price: perReqRule},
	}
	err = cl.precharge(context.Background(), gate.balance)
	require.Error(t, err)
	require.Nil(t, cl.promptCache, "PerRequest rejection must not run BPE tokenization")
	require.Len(t, gate.calls, 1)
}

// Mathematical invariant: across all built-in endpoints (and overlapping path
// edge cases), exact BPE tokens <= extracted UTF-8 bytes <= promptByteUpperBound.
func TestPromptByteUpperBoundCoversAllBuiltinEndpoints(t *testing.T) {
	bodies := []string{
		`{"model":"m","system":"sys\nline","messages":[{"role":"user","content":"hello 世界 🚀"},{"role":"assistant","content":[{"type":"text","text":"part 1"},{"type":"text","text":"part 2"}]}]}`,
		`{"model":"m","instructions":"be brief","input":"summarize \u4e2d\u6587 and ASCII"}`,
		`{"systemInstruction":{"parts":[{"text":"rule 1"}]},"contents":[{"parts":[{"text":"a"},{"text":"b"}]}]}`,
		`{"requests":[{"content":{"parts":[{"text":"embed 1"}]}},{"content":{"parts":[{"text":"embed 2"}]}}]}`,
		`{"model":"m","prompt":"draw a cat"}`,
	}
	for _, pf := range platforms.Builtin() {
		for _, ep := range pf.Endpoints {
			for _, raw := range bodies {
				c := &call{ep: ep, body: []byte(raw)}
				ub := c.promptByteUpperBound(tokenizer.MaxTextBytes)
				extracted := extractPromptText(c.body, ep.Request.PromptTextPaths, tokenizer.MaxTextBytes)
				exact, _, err := tokenizer.Count(context.Background(), extracted, "")
				require.NoError(t, err)
				require.LessOrEqual(t, int64(len(extracted)), ub, "platform=%s ep=%s", pf.ID, ep.ID)
				require.LessOrEqual(t, exact, ub, "platform=%s ep=%s", pf.ID, ep.ID)
			}
		}
	}

	// Synthetic duplicate paths also uphold the upper bound.
	c := &call{body: []byte(`{"a":"hello world"}`)}
	c.ep.Request.PromptTextPaths = []string{"a", "a", "a"}
	ub := c.promptByteUpperBound(tokenizer.MaxTextBytes)
	extracted := extractPromptText(c.body, c.ep.Request.PromptTextPaths, tokenizer.MaxTextBytes)
	require.LessOrEqual(t, int64(len(extracted)), ub)
}
