package bgtelemetry

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

var officialToolExposureSet = map[string]bool{
	"direct":              true,
	"direct_model_only":   true,
	"deferred":            true,
	"deferred_model_only": true,
	"code_mode_only":      true,
	"hidden":              true,
}

func isOfficialRegisteredTool(kind, namespace, serverName, name string) bool {
	cat, canon := ClassifyObservedTool(kind, namespace, name)
	switch cat {
	case ToolCategoryCommand, ToolCategoryFileChange, ToolCategoryCollab,
		ToolCategoryControl, ToolCategoryBuiltinHarness:
		return true
	case ToolCategoryMCP:
		return IsFirstPartyCodexMCPServer(serverName, canon)
	default:
		// Excludes ToolCategoryDynamic (third-party custom function tools) and hosted web_search/image_generation.
		return false
	}
}

// SanitizeOfficialToolExposures ensures codex.tools.registered counts ONLY official built-in
// and first-party Codex MCP tools, never third-party client custom function tools.
func SanitizeOfficialToolExposures(
	exposures map[string]int,
	registeredTools []ObservedToolCall,
	synthesizedForeignClient bool,
) map[string]int {
	out := map[string]int{
		"direct":              0,
		"direct_model_only":   0,
		"deferred":            0,
		"deferred_model_only": 0,
		"code_mode_only":      0,
		"hidden":              0,
	}
	if len(registeredTools) > 0 {
		for _, rt := range registeredTools {
			if isOfficialRegisteredTool(rt.Kind, rt.Namespace, rt.ServerName, rt.Name) {
				out["direct"]++
			}
		}
		return out
	}
	if len(exposures) == 0 || synthesizedForeignClient {
		return out
	}
	hasBucketKey, hasNamedToolKey := false, false
	for k := range exposures {
		if officialToolExposureSet[strings.ToLower(strings.TrimSpace(k))] {
			hasBucketKey = true
		} else if strings.TrimSpace(k) != "" {
			hasNamedToolKey = true
		}
	}
	if hasNamedToolKey && !hasBucketKey {
		for k, cnt := range exposures {
			if cnt > 0 && isOfficialRegisteredTool("function", "", "", k) {
				out["direct"] += cnt
			}
		}
		return out
	}
	for k, cnt := range exposures {
		lk := strings.ToLower(strings.TrimSpace(k))
		if officialToolExposureSet[lk] && cnt > 0 {
			out[lk] += cnt
		}
	}
	return out
}

// RecordStatsigEvaluation records process-level `codex.statsig.evaluation.count`
// matching codex-rs/statsig/src/telemetry.rs:67-82 with ZERO SessionMetricTags.
func (s *OtelMinuteShard) RecordStatsigEvaluation(name, kind, reason string, nowNano int64) {
	if s == nil {
		return
	}
	cleanName := cmp.Or(strings.TrimSpace(name), "invalid_name")
	if !persona.IsValidOTelTagValue(cleanName) {
		cleanName = "invalid_name"
	}
	s.AddCounter("codex.statsig.evaluation.count", 1, map[string]string{
		"name":   cleanName,
		"kind":   cmp.Or(strings.TrimSpace(kind), "gate"),
		"reason": cmp.Or(strings.TrimSpace(reason), "evaluated"),
	}, nowNano)
}

// RecordWebSocketConnect records `codex.websocket.connect` and optional `codex.websocket.connect.duration_ms`.
func (s *OtelMinuteShard) RecordWebSocketConnect(
	p persona.Persona, model, sessionSource string, success bool, connectMs *int64, nowNano int64,
) {
	s.recordWebSocketConnectParts(p, model, sessionSource, success, true, connectMs, nowNano)
}

func (s *OtelMinuteShard) recordWebSocketConnectParts(
	p persona.Persona, model, sessionSource string, success, emitCounter bool, connectMs *int64, nowNano int64,
) {
	if s == nil {
		return
	}
	hasDur := connectMs != nil && *connectMs >= 0
	if !emitCounter && !hasDur {
		return
	}
	okStr := "false"
	if success {
		okStr = "true"
	}
	tags := SessionMetricTagsWithSource(p, model, sessionSource)
	tags["success"] = okStr
	tags["reauth"] = "false"
	if emitCounter {
		s.AddCounter("codex.websocket.connect", 1, tags, nowNano)
	}
	if hasDur {
		s.AddDurationMs("codex.websocket.connect.duration_ms", float64(*connectMs), maps.Clone(tags), nowNano)
	}
}

// RecordReasoningItemsRemoved records `codex.responses.reasoning_items_removed` OTLP counter
// when stripped or rectified encrypted reasoning items are observed on a turn.
func (s *OtelMinuteShard) RecordReasoningItemsRemoved(
	p persona.Persona, model, sessionSource string, count int, reason string, nowNano int64,
) {
	if s == nil || count <= 0 {
		return
	}
	tags := SessionMetricTagsWithSource(p, model, sessionSource)
	tags["reason"] = cmp.Or(strings.TrimSpace(reason), "organization_mismatch")
	s.AddCounter("codex.responses.reasoning_items_removed", int64(count), tags, nowNano)
}

func sanitizeEndpointForLog(rawURL string) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" {
		return "redacted_url"
	}
	return u.Scheme + "://" + u.Host + u.Path
}

func sanitizeErrForLog(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "deadline_exceeded"
	}
	msg := err.Error()
	var b strings.Builder
	for tok := range strings.FieldsSeq(msg) {
		clean := redactLogToken(tok)
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(clean)
		if b.Len() >= 180 {
			break
		}
	}
	return b.String()
}

func redactLogToken(tok string) string {
	lower := strings.ToLower(tok)
	if strings.Contains(tok, "@") && strings.Contains(tok, "://") {
		return "[REDACTED_URL]"
	}
	for _, kw := range []string{"bearer", "eyj", "cookie", "__cf_bm", "cf_clearance", "password", "passwd", "secret", "token=", "key="} {
		if strings.Contains(lower, kw) {
			return "[REDACTED]"
		}
	}
	if strings.Contains(tok, "://") {
		return sanitizeEndpointForLog(strings.Trim(tok, `"'(),;[]`))
	}
	return tok
}

func logBackgroundHTTPFailure(req *pluginv1.SendAccountRequestRequest, resp *pluginv1.ExecutionHTTPResponse, err error) {
	if req == nil || errors.Is(err, context.Canceled) {
		return
	}
	var reqKind string
	if obsCtx, ok := simstate.ParseObsContext(req.GetHeaders()[ObsHeaderName]); ok {
		reqKind = obsCtx.RequestKind
	}
	status := 0
	if resp != nil {
		status = int(resp.GetStatus())
	}
	if err == nil && ((status >= 200 && status < 300) || (status == http.StatusNotModified && reqKind == "models")) {
		return
	}
	// TUI startup optional prefetches (security_setup / workspace_messages) legitimately 404 on non-enterprise plans.
	if err == nil && status == http.StatusNotFound && (reqKind == "security_setup" || reqKind == "workspace_messages") {
		return
	}
	slog.Warn("codex bgtelemetry background http failed",
		"account_id", req.GetAccountId(),
		"request_kind", cmp.Or(reqKind, "background"),
		"method", req.GetMethod(),
		"endpoint", sanitizeEndpointForLog(req.GetUrl()),
		"status", status,
		"err", sanitizeErrForLog(err),
	)
}
