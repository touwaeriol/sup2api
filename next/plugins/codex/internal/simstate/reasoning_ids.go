package simstate

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
)

const (
	// MaxReasoningIDBindings bounds the lightweight enc_hash -> genuine rs_* ID FIFO ring.
	MaxReasoningIDBindings = 128
	// ReasoningAnchorIDBinding records an enc_hash -> rs_* ID binding without an assistant/call anchor.
	ReasoningAnchorIDBinding = "id_binding"
)

// ReasoningIDBinding pairs a 32-char SHA-256 hex digest of reasoning.encrypted_content
// with the authentic OpenAI server-issued rs_* item ID encrypted inside that token.
type ReasoningIDBinding struct {
	EncHash string `json:"h"`
	ItemID  string `json:"id"`
}

func extractObservedReasoningID(obs ReasoningObservedItem) string {
	cand := strings.TrimSpace(obs.ItemID)
	if cand == "" && obs.RawJSON != "" && gjson.Valid(obs.RawJSON) {
		cand = strings.TrimSpace(gjson.Get(obs.RawJSON, "id").Str)
	}
	if !codexprim.IsValidOpenAIReasoningID(cand) {
		return ""
	}
	return cand
}

func extractObservedEncHash(obs ReasoningObservedItem) string {
	if raw := strings.TrimSpace(obs.RawJSON); raw != "" && gjson.Valid(raw) {
		enc := strings.TrimSpace(gjson.Get(raw, "encrypted_content").Str)
		if codexprim.IsValidOpenAIFernet(enc) {
			return codexprim.ShortSHA256Hex(enc, 16)
		}
	}
	h := strings.ToLower(strings.TrimSpace(obs.Anchor))
	if len(h) != 32 {
		return ""
	}
	for i := 0; i < len(h); i++ {
		c := h[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return ""
		}
	}
	return h
}

func (c *ThreadReasoningCache) upsertIDBinding(encHash, itemID string) bool {
	if encHash == "" || !codexprim.IsValidOpenAIReasoningID(itemID) {
		return false
	}
	for i := range c.IDBindings {
		if c.IDBindings[i].EncHash != encHash {
			continue
		}
		if c.IDBindings[i].ItemID == itemID && i == len(c.IDBindings)-1 {
			return false
		}
		c.IDBindings[i].ItemID = itemID
		entry := c.IDBindings[i]
		c.IDBindings = append(append(c.IDBindings[:i], c.IDBindings[i+1:]...), entry)
		return true
	}
	c.IDBindings = append(c.IDBindings, ReasoningIDBinding{EncHash: encHash, ItemID: itemID})
	if len(c.IDBindings) > MaxReasoningIDBindings {
		c.IDBindings = slices.Clone(c.IDBindings[len(c.IDBindings)-MaxReasoningIDBindings:])
	}
	return true
}

// IDMap returns the verified enc_hash -> genuine OpenAI rs_* item ID table
// for all reasoning items observed on this account's thread (value is "" when
// the item was cached in Entries without an outer 50-hex Flake rs_* ID).
func (c ThreadReasoningCache) IDMap() map[string]string {
	if len(c.Entries) == 0 && len(c.IDBindings) == 0 {
		return nil
	}
	out := make(map[string]string, len(c.IDBindings)+len(c.Entries))
	for _, e := range c.Entries {
		for _, it := range e.PreMsg {
			if it.EncHash != "" {
				out[it.EncHash] = ""
			}
		}
		for _, batch := range e.Occurrences {
			for _, it := range batch {
				if it.EncHash != "" {
					out[it.EncHash] = ""
				}
			}
		}
	}
	for _, b := range c.IDBindings {
		if b.EncHash != "" && codexprim.IsValidOpenAIReasoningID(b.ItemID) {
			out[b.EncHash] = b.ItemID
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ReasoningIDMapL1 returns the current L1 verified enc_hash -> rs_* ID map for (accountID, logicalThreadID).
func (m *Manager) ReasoningIDMapL1(accountID int64, logicalThreadID string) map[string]string {
	thr := strings.TrimSpace(logicalThreadID)
	if accountID <= 0 || thr == "" {
		return nil
	}
	raw, ok := m.store.PeekL1(KeyReasoningCache(accountID, thr))
	if !ok || len(raw) == 0 {
		return nil
	}
	var cache ThreadReasoningCache
	if json.Unmarshal(raw, &cache) != nil {
		return nil
	}
	return cache.IDMap()
}

func (m *Manager) resolveTurnReasoningIDs(
	ctx context.Context,
	accountID int64,
	kReasoning string,
	prefetchedRaw []byte,
	presentEncHashes []string,
	_ bool,
) (map[string]string, bool) {
	if kReasoning == "" || accountID <= 0 {
		return nil, false
	}
	var cache ThreadReasoningCache
	if len(prefetchedRaw) > 0 {
		_ = json.Unmarshal(prefetchedRaw, &cache)
	}
	idMap := cache.IDMap()
	if len(presentEncHashes) > 0 && len(prefetchedRaw) > 0 && missingAnyReasoningID(idMap, presentEncHashes) &&
		m.store.Host() != nil && m.store.Host().KV() != nil && !m.shuttingDown.Load() && ctx.Err() == nil {
		if freshRaw, okFresh := m.store.GetFresh(ctx, kReasoning, TTLReasoningCache); okFresh && len(freshRaw) > 0 {
			var fresh ThreadReasoningCache
			if json.Unmarshal(freshRaw, &fresh) == nil {
				return fresh.IDMap(), true
			}
		}
	}
	return idMap, true
}

func missingAnyReasoningID(idMap map[string]string, hashes []string) bool {
	for _, h := range hashes {
		if h == "" {
			continue
		}
		if _, ok := idMap[h]; !ok {
			return true
		}
	}
	return false
}
