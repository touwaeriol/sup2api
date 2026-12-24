package wiredisguise

import (
	"bytes"
	"cmp"
	"encoding/json"
	"math"
	"slices"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
)

var knownTurnMetadataKeys = map[string]bool{
	"installation_id":                true,
	"session_id":                     true,
	"thread_id":                      true,
	"parent_thread_id":               true,
	"forked_from_thread_id":          true,
	"turn_id":                        true,
	"parent_turn_id":                 true,
	"root_turn_id":                   true,
	"subagent_kind":                  true,
	"window_id":                      true,
	"window_number":                  true,
	"context_window_id":              true,
	"request_kind":                   true,
	"history_initialization":         true,
	"thread_source":                  true,
	"turn_trigger":                   true,
	"sandbox":                        true,
	"auto_review_enabled":            true,
	"node_repl_auto_review_required": true,
	"node_repl_disabled":             true,
	"turn_started_at_unix_ms":        true,
	"analytics_enabled":              true,
	"model":                          true,
	"reasoning_effort":               true,
	"agent_name":                     true,
	"sandbox_mode":                   true,
	"tool_namespaces_info":           true,
	"workspace_kind":                 true,
	"compaction":                     true,
	"forked_from_ordinal_exclusive":  true,
	"guardian_recorded_items":        true,
	"history_ingest_requested":       true,
}

var turnMetadataFieldOrder = []string{
	"guardian_recorded_items",
	"installation_id",
	"session_id",
	"thread_id",
	"agent_name",
	"turn_id",
	"window_id",
	"window_number",
	"context_window_id",
	"request_kind",
	"history_initialization",
	"forked_from_thread_id",
	"forked_from_ordinal_exclusive",
	"parent_thread_id",
	"parent_turn_id",
	"root_turn_id",
	"subagent_kind",
	"thread_source",
	"turn_trigger",
	"sandbox",
	"sandbox_mode",
	"auto_review_enabled",
	"node_repl_auto_review_required",
	"node_repl_disabled",
	"workspaces",
	"tool_namespaces_info",
	"turn_started_at_unix_ms",
	"history_ingest_requested",
	"analytics_enabled",
	"compaction",
}

var turnMetadataFieldRank = func() map[string]bool {
	m := make(map[string]bool, len(turnMetadataFieldOrder))
	for _, k := range turnMetadataFieldOrder {
		m[k] = true
	}
	return m
}()

func prewarmHandshakeTurnMetadata(inboundHeaders map[string]string) map[string]any {
	raw := inboundHeader(inboundHeaders, "x-codex-turn-metadata")
	if raw == "" || !gjson.Valid(raw) || !strings.EqualFold(strings.TrimSpace(gjson.Get(raw, "request_kind").Str), "prewarm") {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return nil
	}
	return m
}

func buildStage1MemoryTurnMetadata(m map[string]any, ids TurnIdentity, saltedRootTurn string) (headerJSON, bodyJSON, effReqKind string) {
	sm := "read-only"
	if normSM, ok := normalizeTurnSandboxMode(m["sandbox_mode"]); ok {
		sm = normSM
	}
	memMeta := map[string]any{
		"turn_id":       ids.TurnID,
		"root_turn_id":  cmp.Or(saltedRootTurn, ids.TurnID),
		"request_kind":  "memory",
		"thread_source": "memory_consolidation",
		"turn_trigger":  "memory_consolidation",
		"sandbox_mode":  sm,
	}
	effSandbox := ids.effectiveSandbox()
	bodyJSON = fitTurnMetadataASCII(memMeta, true, effSandbox)
	headerJSON = fitTurnMetadataASCII(memMeta, false, effSandbox)
	return headerJSON, bodyJSON, "memory"
}

func parseNonNegativeInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case int64:
		return n, n >= 0
	case int:
		return int64(n), n >= 0
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) || n < 0 || n != math.Trunc(n) || n >= float64(math.MaxInt64) {
			return 0, false
		}
		return int64(n), true
	case json.Number:
		i, err := n.Int64()
		return i, err == nil && i >= 0
	default:
		return 0, false
	}
}

func parseValidTurnStartMs(v any, nowMs int64) (int64, bool) {
	var ts int64
	switch n := v.(type) {
	case int64:
		ts = n
	case int:
		ts = int64(n)
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) || n < float64(minPlausibleUUIDv7Ms) || n >= 1e16 {
			return 0, false
		}
		ts = int64(n)
	case json.Number:
		if i, err := n.Int64(); err == nil {
			ts = i
		} else if f, err := n.Float64(); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && f >= float64(minPlausibleUUIDv7Ms) && f < 1e16 {
			ts = int64(f)
		} else {
			return 0, false
		}
	default:
		return 0, false
	}
	return ts, isPlausibleTimestampMs(ts, nowMs)
}

func fitTurnMetadataASCII(src map[string]any, includeToolNamespaces bool, fallbackSandbox string) string {
	cp := make(map[string]any, len(src))
	for k, v := range src {
		if !includeToolNamespaces && k == "tool_namespaces_info" {
			continue
		}
		cp[k] = v
	}
	encode := func() string { return toASCIIJSON(marshalTurnMetadata(cp)) }
	ascii := encode()
	if len(ascii) <= maxTurnMetadataBytes {
		return ascii
	}
	for _, dropKey := range []string{"tool_namespaces_info", "model", "reasoning_effort"} {
		if len(ascii) <= maxTurnMetadataBytes {
			break
		}
		delete(cp, dropKey)
		ascii = encode()
	}
	if len(ascii) <= maxTurnMetadataBytes {
		return ascii
	}
	sb, _ := cp["sandbox"].(string)
	sb = cmp.Or(strings.TrimSpace(sb), fallbackSandbox, persona.HostSandbox())
	reqKind, _ := cp["request_kind"].(string)
	reqKind = cmp.Or(strings.TrimSpace(reqKind), "turn")
	minimal := map[string]any{"turn_id": cp["turn_id"], "request_kind": reqKind, "sandbox": sb}
	for _, key := range []string{"installation_id", "session_id", "thread_id", "window_id", "window_number", "context_window_id"} {
		if v, ok := cp[key]; ok && v != nil {
			minimal[key] = v
		}
	}
	return toASCIIJSON(marshalTurnMetadata(minimal))
}

func marshalTurnMetadata(m map[string]any) []byte {
	var buf bytes.Buffer
	buf.WriteByte('{')
	first := true
	write := func(k string) {
		v, ok := m[k]
		if !ok || v == nil {
			return
		}
		if !first {
			buf.WriteByte(',')
		}
		first = false
		buf.Write(marshalJSONNoEscape(k))
		buf.WriteByte(':')
		buf.Write(marshalJSONNoEscape(v))
	}
	for _, k := range turnMetadataFieldOrder {
		write(k)
	}
	extra := make([]string, 0, len(m))
	for k := range m {
		if !turnMetadataFieldRank[k] {
			extra = append(extra, k)
		}
	}
	slices.Sort(extra)
	for _, k := range extra {
		write(k)
	}
	buf.WriteByte('}')
	return buf.Bytes()
}
