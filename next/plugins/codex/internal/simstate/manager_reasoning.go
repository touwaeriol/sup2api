package simstate

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/kvstore"
)

// BackfillReasoningContext splices missing cached reasoning.encrypted_content items into rawBody
// using pre-scanned missingCalls and missingMsgs targets without re-scanning rawBody ([P1-3]),
// skipping a duplicate GetFresh RPC when backendAlreadyQueried is true.
func (m *Manager) BackfillReasoningContext(
	ctx context.Context,
	rawBody []byte,
	accountID int64,
	logicalThreadID string,
	backendAlreadyQueried bool,
	missingCalls, missingMsgs []string,
) []byte {
	thr := strings.TrimSpace(logicalThreadID)
	if len(rawBody) == 0 || accountID <= 0 || thr == "" || (len(missingCalls) == 0 && len(missingMsgs) == 0) {
		return rawBody
	}
	if ctx == nil {
		ctx = context.Background()
	}
	key := KeyReasoningCache(accountID, thr)
	var cache ThreadReasoningCache
	raw, ok := m.store.PeekL1(key)
	if ok && len(raw) > 0 {
		_ = json.Unmarshal(raw, &cache)
	}
	if !backendAlreadyQueried && (!ok || !cache.HasTargets(missingCalls, missingMsgs)) &&
		m.store.Host() != nil && m.store.Host().KV() != nil && !m.shuttingDown.Load() && ctx.Err() == nil {
		if freshRaw, okFresh := m.store.GetFresh(ctx, key, TTLReasoningCache); okFresh && len(freshRaw) > 0 {
			cache = ThreadReasoningCache{}
			_ = json.Unmarshal(freshRaw, &cache)
		}
	}
	if len(cache.Entries) == 0 {
		return rawBody
	}
	if patched, changed := cache.ApplyBackfill(rawBody); changed {
		return patched
	}
	return rawBody
}

// MergeReasoningItems atomically merges observed reasoning items into thr:rs:<acct>:<logical>.
func (m *Manager) MergeReasoningItems(ctx context.Context, accountID int64, logicalThreadID string, items []ReasoningObservedItem, nowMs int64) {
	if accountID <= 0 || strings.TrimSpace(logicalThreadID) == "" || len(items) == 0 {
		return
	}
	_, _, _ = kvstore.CASUpdateJSON(ctx, m.store, KeyReasoningCache(accountID, logicalThreadID), TTLReasoningCache, kvstore.CASOptions[ThreadReasoningCache]{
		BroadcastEvent:  BroadcastEventThreadStateSync,
		BroadcastAcctID: accountID,
		Marshal:         func(c *ThreadReasoningCache) ([]byte, error) { return c.trimAndMarshal(), nil },
	}, func(c *ThreadReasoningCache, _ bool) (bool, error) {
		_, changed := c.MergeObserved(items, nowMs)
		return changed, nil
	})
}

// MergeReasoningItemsL1Fast merges reasoning items into an already-present L1 reasoning cache
// (or creates one in standalone/in-memory mode) synchronously.
func (m *Manager) MergeReasoningItemsL1Fast(accountID int64, logicalThreadID string, items []ReasoningObservedItem, nowMs int64) {
	if accountID <= 0 || strings.TrimSpace(logicalThreadID) == "" || len(items) == 0 {
		return
	}
	k := KeyReasoningCache(accountID, logicalThreadID)
	raw, ok := m.store.PeekL1(k)
	hasKV := m.store.Host() != nil && m.store.Host().KV() != nil
	if hasKV && (!ok || len(raw) == 0) {
		return
	}
	var cache ThreadReasoningCache
	if len(raw) > 0 && json.Unmarshal(raw, &cache) != nil {
		return
	}
	if b, changed := cache.MergeObserved(items, nowMs); changed {
		m.store.PutL1(k, b, TTLReasoningCache)
	}
}
