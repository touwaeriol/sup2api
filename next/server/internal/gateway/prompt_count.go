package gateway

import (
	"context"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/tokenizer"
)

// promptByteUpperBound returns a strict upper bound on the UTF-8 byte length
// (and therefore the BPE token count, since every BPE token in cl100k_base /
// o200k_base encodes at least 1 UTF-8 byte) of
// extractPromptText(c.body, c.ep.Request.PromptTextPaths, limit).
func (c *call) promptByteUpperBound(limit int) int64 {
	paths := c.ep.Request.PromptTextPaths
	if len(c.body) == 0 || len(paths) == 0 || limit <= 0 {
		return 0
	}
	capBytes := int64(limit)
	bodyBytes := int64(len(c.body))
	if disjointSimplePromptPaths(paths) {
		return min(bodyBytes, capBytes)
	}
	if bodyBytes >= capBytes/int64(len(paths)) {
		return capBytes
	}
	return min(bodyBytes*int64(len(paths)), capBytes)
}

// disjointSimplePromptPaths reports whether paths extract disjoint JSON
// subtrees of a duplicate-key-free JSON object: each path uses only plain
// dotted keys and '#' array selectors, with distinct top-level keys.
func disjointSimplePromptPaths(paths []string) bool {
	seen := make(map[string]struct{}, len(paths))
	for _, p := range paths {
		if p == "" || strings.ContainsAny(p, "|@*?[]{}()=!<>%\"\\") {
			return false
		}
		top, _, _ := strings.Cut(p, ".")
		if top == "" || top == "#" {
			return false
		}
		if _, dup := seen[top]; dup {
			return false
		}
		seen[top] = struct{}{}
	}
	return true
}

// perRequestOnly reports whether the request's price (and any referenced
// model prices) are per-request rules with no token-variable dependency.
func (c *call) perRequestOnly() bool {
	if c.price == nil || !c.price.PerRequest {
		return false
	}
	for _, ref := range c.modelRefs {
		if ref.priced.Price == nil || !ref.priced.Price.PerRequest {
			return false
		}
	}
	return true
}

// resolveLazyPrompt replaces a byte-upper-bound precharge estimate with the
// exact BPE token count when a canceled stream settles against precharge.
// It detaches cancellation from ctx because the client has already left.
func (c *call) resolveLazyPrompt(ctx context.Context, est *prechargeEstimate) {
	if est == nil || !est.lazyPrompt {
		return
	}
	exact, err := localTokenizerEstimate(context.WithoutCancel(ctx), c.promptText(tokenizer.MaxTextBytes), est.floor)
	if err != nil {
		return
	}
	est.tokens.Input = exact.GetTokens().GetInputTokens()
	est.additional = c.estimatedAdditional(est.tokens, est.semantics)
	est.lazyPrompt = false
}
