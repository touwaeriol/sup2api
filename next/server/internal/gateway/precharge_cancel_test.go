package gateway

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/tokenizer"
)

// A client that hangs up before the usage event pays the pre-upstream
// estimate (CONTRACTS §25.8); every other outcome is billed as before.
func TestFinalizeBillabilityCanceledStreamBillsPrecharge(t *testing.T) {
	est := &prechargeEstimate{tokens: core.UsageTokens{Input: 120, Output: 4000}, semantics: "exclusive"}
	perToken := &core.PriceRule{Mode: "visual"}
	canceled := func() *core.UsageRecord {
		return &core.UsageRecord{ErrorType: errTypeClientCanceled, StatusCode: statusClientClosed, Price: perToken}
	}

	t.Run("cut before any usage", func(t *testing.T) {
		c := &call{precharged: est, upstreamResponded: true}
		rec := canceled()
		c.finalizeBillability(context.Background(), rec, "paid")
		if !rec.Billable || rec.Price == nil {
			t.Fatalf("not billable: %+v", rec)
		}
		if rec.Tokens != est.tokens || rec.UsageSemantics != "exclusive" || rec.UsageExtract != core.UsageExtractPrecharge {
			t.Fatalf("tokens = %+v semantics = %q extract = %q", rec.Tokens, rec.UsageSemantics, rec.UsageExtract)
		}
	})
	t.Run("cut after message_start keeps the reported prompt", func(t *testing.T) {
		c := &call{precharged: est, upstreamResponded: true}
		rec := canceled()
		rec.Tokens = core.UsageTokens{Input: 150, Output: 1, CacheRead: 50}
		rec.UsageSemantics = "inclusive"
		c.finalizeBillability(context.Background(), rec, "paid")
		want := core.UsageTokens{Input: 150, Output: 4000, CacheRead: 50}
		if !rec.Billable || rec.Tokens != want || rec.UsageSemantics != "inclusive" {
			t.Fatalf("billable = %v tokens = %+v semantics = %q", rec.Billable, rec.Tokens, rec.UsageSemantics)
		}
	})
	t.Run("cached prompt is not billed twice", func(t *testing.T) {
		// The estimate holds the whole prompt as input; message_start said
		// most of it was a 1h cache write. Input excludes cache here, so a
		// field-wise maximum would charge the prompt as input and as cache.
		c := &call{precharged: &prechargeEstimate{tokens: core.UsageTokens{Input: 100000, Output: 4000}, semantics: "exclusive"}, upstreamResponded: true}
		rec := canceled()
		rec.Tokens = core.UsageTokens{Input: 10, Output: 1, CacheRead: 20, CacheCreation: 30, CacheCreation1h: 99940}
		rec.UsageSemantics = "exclusive"
		c.finalizeBillability(context.Background(), rec, "paid")
		want := core.UsageTokens{Input: 10, Output: 4000, CacheRead: 20, CacheCreation: 30, CacheCreation1h: 99940}
		if !rec.Billable || rec.Tokens != want || rec.UsageExtract != core.UsageExtractPrecharge {
			t.Fatalf("billable = %v tokens = %+v extract = %q", rec.Billable, rec.Tokens, rec.UsageExtract)
		}
	})
	t.Run("read to its end: billed as reported", func(t *testing.T) {
		c := &call{precharged: est, upstreamResponded: true, drained: true}
		rec := canceled()
		rec.Tokens = core.UsageTokens{Input: 10, Output: 7, CacheRead: 50}
		c.finalizeBillability(context.Background(), rec, "paid")
		if !rec.Billable || rec.Tokens != (core.UsageTokens{Input: 10, Output: 7, CacheRead: 50}) || rec.UsageExtract != "" {
			t.Fatalf("billable = %v tokens = %+v extract = %q", rec.Billable, rec.Tokens, rec.UsageExtract)
		}
	})
	t.Run("read to its end: per-request price is owed", func(t *testing.T) {
		c := &call{upstreamResponded: true, drained: true}
		rec := canceled()
		rec.Price = &core.PriceRule{Mode: "visual", PerRequest: true}
		c.finalizeBillability(context.Background(), rec, "paid")
		if !rec.Billable {
			t.Fatalf("not billable: %+v", rec)
		}
	})
	t.Run("free policy bills nothing", func(t *testing.T) {
		c := &call{precharged: est, upstreamResponded: true, disconnect: core.DisconnectFree}
		rec := canceled()
		rec.Tokens = core.UsageTokens{Input: 150, CacheRead: 50}
		c.finalizeBillability(context.Background(), rec, "paid")
		if rec.Billable || rec.Price != nil || rec.UsageExtract != "" {
			t.Fatalf("billed under the free policy: %+v", rec)
		}
		if rec.Tokens != (core.UsageTokens{Input: 150, CacheRead: 50}) {
			t.Fatalf("reported usage was rewritten: %+v", rec.Tokens)
		}
		// A plugin's own accounting is not the policy's to waive, also on a
		// record of the same request finalized after a waived one.
		settled := canceled()
		settled.Replacement = []core.PricedUsage{{Price: perToken, Tokens: core.UsageTokens{Input: 10}}}
		c.finalizeBillability(context.Background(), settled, "paid")
		if !settled.Billable {
			t.Fatalf("the waiver of one record reached a plugin-settled one: %+v", settled)
		}
	})
	t.Run("free policy leaves a completed request alone", func(t *testing.T) {
		c := &call{precharged: est, upstreamResponded: true, disconnect: core.DisconnectFree}
		rec := &core.UsageRecord{Success: true, StatusCode: 200, Price: perToken, Tokens: core.UsageTokens{Input: 10, Output: 5}}
		c.finalizeBillability(context.Background(), rec, "paid")
		if !rec.Billable {
			t.Fatalf("a served request went free: %+v", rec)
		}
	})
	t.Run("per-request price is owed", func(t *testing.T) {
		c := &call{precharged: &prechargeEstimate{}, upstreamResponded: true}
		rec := canceled()
		rec.Price = &core.PriceRule{Mode: "visual", PerRequest: true}
		c.finalizeBillability(context.Background(), rec, "paid")
		if !rec.Billable {
			t.Fatalf("not billable: %+v", rec)
		}
	})
	t.Run("left while queueing: nothing consumed", func(t *testing.T) {
		c := &call{precharged: est}
		rec := canceled()
		c.finalizeBillability(context.Background(), rec, "paid")
		if rec.Billable || rec.Tokens != (core.UsageTokens{}) || rec.UsageExtract != "" {
			t.Fatalf("billed a request no upstream saw: %+v", rec)
		}
	})
	t.Run("free endpoint", func(t *testing.T) {
		c := &call{precharged: est, upstreamResponded: true}
		rec := canceled()
		c.finalizeBillability(context.Background(), rec, "free")
		if rec.Billable || rec.Price != nil {
			t.Fatalf("billed a free endpoint: %+v", rec)
		}
	})
	t.Run("upstream failure is not a hang-up", func(t *testing.T) {
		c := &call{precharged: est, upstreamResponded: true}
		rec := &core.UsageRecord{ErrorType: errTypeUpstream, StatusCode: 502, Price: perToken}
		c.finalizeBillability(context.Background(), rec, "paid")
		if rec.Billable || rec.Tokens != (core.UsageTokens{}) {
			t.Fatalf("billed an upstream failure: %+v", rec)
		}
	})
	t.Run("a plugin's own accounting stands", func(t *testing.T) {
		c := &call{precharged: est, upstreamResponded: true}
		rec := canceled()
		rec.Replacement = []core.PricedUsage{{Price: perToken, Tokens: core.UsageTokens{Input: 10}}}
		c.finalizeBillability(context.Background(), rec, "paid")
		if rec.Tokens != (core.UsageTokens{}) || rec.UsageExtract != "" {
			t.Fatalf("estimate overrode the plugin's attempts: %+v", rec)
		}
	})
}

// When a 64KB prompt was admitted via the lazyPrompt byte upper bound and the
// client disconnects mid-stream before any prompt usage event under
// DisconnectPrecharge, settleCanceled lazily tokenizes the prompt using
// context.WithoutCancel(ctx) so the client is billed the exact BPE token count
// rather than len(c.body).
func TestFinalizeBillabilityLazyPromptResolvesExactBPEOnCanceledCtx(t *testing.T) {
	largePrompt := strings.Repeat("The quick brown fox jumps over the lazy dog. ", 1500) // ~67.5 KB
	exactTokens, _, err := tokenizer.Count(context.Background(), largePrompt, "")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{
		"model":    testModel,
		"messages": []any{map[string]any{"role": "user", "content": largePrompt}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(raw)) <= exactTokens*2 {
		t.Fatalf("expected raw byte length %d >> exact BPE tokens %d", len(raw), exactTokens)
	}

	pf := builtinPlatform(t, "anthropic")
	ep := endpointOf(t, pf, "anthropic.messages")
	perToken := &core.PriceRule{Mode: "visual"}
	refRule := &core.PriceRule{Mode: "visual"}

	c := &call{
		pf:   pf,
		ep:   ep,
		body: raw,
		modelRefs: []modelReference{{
			kind:   "advisor",
			model:  "claude-advisor",
			priced: core.PricedUsage{Kind: "advisor", Model: "claude-advisor", Price: refRule},
		}},
		upstreamResponded: true,
		disconnect:        core.DisconnectPrecharge,
	}
	upperTokens := core.UsageTokens{Input: int64(len(raw)), Output: 4000}
	c.precharged = &prechargeEstimate{
		tokens:     upperTokens,
		semantics:  "exclusive",
		additional: c.estimatedAdditional(upperTokens, "exclusive"),
		lazyPrompt: true,
		floor:      100,
	}

	// Pass an already-canceled context to prove settleCanceled detaches cancellation.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	rec := &core.UsageRecord{
		ErrorType:  errTypeClientCanceled,
		StatusCode: statusClientClosed,
		Price:      perToken,
	}
	c.finalizeBillability(canceledCtx, rec, "paid")
	if !rec.Billable || rec.UsageExtract != core.UsageExtractPrecharge {
		t.Fatalf("billable=%v extract=%q", rec.Billable, rec.UsageExtract)
	}
	if rec.Tokens.Input != exactTokens || rec.Tokens.Output != 4000 {
		t.Fatalf("billed tokens = %+v, want exact BPE input %d (not upper bound %d) and output 4000", rec.Tokens, exactTokens, len(raw))
	}
	if len(rec.Additional) != 1 || rec.Additional[0].Tokens.Input != exactTokens {
		t.Fatalf("additional tokens = %+v, want exact BPE input %d", rec.Additional, exactTokens)
	}
	if c.precharged.lazyPrompt {
		t.Fatal("lazyPrompt should be cleared once resolved")
	}
}
