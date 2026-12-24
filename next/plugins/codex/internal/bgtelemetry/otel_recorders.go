package bgtelemetry

import (
	"cmp"
	"maps"
	"net/http"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/simstate"
)

// SubagentMetricTags returns the bounded subagent metric tags (product_sku + bounded originator)
// matching codex-rs/otel/src/subagent.rs:138-158.
func SubagentMetricTags(p persona.Persona, extra map[string]string) map[string]string {
	tags := make(map[string]string, len(extra)+2)
	maps.Copy(tags, extra)
	tags["product_sku"] = ProductSKU
	tags["originator"] = p.SubagentOriginatorTag()
	return tags
}

// SessionMetricTags builds the 5 canonical session tags from codex-rs/otel/src/metrics/tags.rs.
func SessionMetricTags(p persona.Persona, model string) map[string]string {
	return SessionMetricTagsWithSource(p, model, "")
}

// SessionMetricTagsWithSource builds canonical session metric tags with an explicit session_source.
func SessionMetricTagsWithSource(p persona.Persona, model, sessionSource string) map[string]string {
	src := strings.TrimSpace(sessionSource)
	if src == "" {
		spec := persona.ResolvePersonaTelemetrySpec(p.Originator, p.ClientName)
		src = cmp.Or(spec.OTLPSessionSource, spec.BaseSessionSource)
	}
	tags := map[string]string{
		"auth_mode":      "chatgpt",
		"session_source": persona.SanitizeMetricTagValue(src),
		"originator":     persona.SanitizeMetricTagValue(cmp.Or(p.Originator, codexprim.DefaultOriginator)),
		"app.version":    persona.SanitizeMetricTagValue(cmp.Or(p.AppVersion, codexprim.DefaultOfficialVersion)),
	}
	if m := strings.TrimSpace(model); m != "" {
		tags["model"] = persona.SanitizeMetricTagValue(m)
	}
	return tags
}

// ColdBootModelsPurpose returns the persona-accurate catalog lookup purpose on cold-boot ([P1-4]):
// "maintenance" for codex-app-server personas (models_refresh_worker.rs:50-51) and
// "foreground" for codex_exec / codex_cli_rs (catalog_lookups.rs:40,97).
func ColdBootModelsPurpose(p persona.Persona) string {
	spec := persona.ResolvePersonaTelemetrySpec(p.Originator, p.ClientName)
	if spec.OTLPServiceName == persona.OtelAppServerServiceName {
		return "maintenance"
	}
	return "foreground"
}

// RecordProcessStart records `codex.process.start` (`codex-rs/otel/src/metrics/process.rs:21-25`).
func (s *OtelMinuteShard) RecordProcessStart(p persona.Persona, nowNano int64) {
	spec := persona.ResolvePersonaTelemetrySpec(p.Originator, p.ClientName)
	s.AddCounter("codex.process.start", 1, map[string]string{
		"originator": persona.BoundedOriginatorTagValue(cmp.Or(spec.ProcessStartOriginator, p.Originator, codexprim.DefaultOriginator)),
	}, nowNano)
}

// RecordRemoteModelsHTTPAttempt records `codex.remote_models.http_get_attempt` (`model-provider/src/models_endpoint.rs:500`)
// with catalog_target="unclassified" ([P0-2]: scope_with_endpoint has 0 production calls in codex-rs 0.179.0).
func (s *OtelMinuteShard) RecordRemoteModelsHTTPAttempt(purpose string, nowNano int64) {
	s.AddCounter("codex.remote_models.http_get_attempt", 1, map[string]string{
		"purpose":        cmp.Or(strings.TrimSpace(purpose), "maintenance"),
		"catalog_target": "unclassified",
	}, nowNano)
}

// RecordRemoteModelsLookupOutcome records `codex.remote_models.lookup.outcome` ([P1-4],
// codex-rs/otel/src/metrics/catalog_lookups.rs:12,108-144 & models-manager/src/lookup.rs:48-89).
func (s *OtelMinuteShard) RecordRemoteModelsLookupOutcome(purpose, outcome, source string, nowNano int64) {
	s.AddCounter("codex.remote_models.lookup.outcome", 1, map[string]string{
		"purpose": cmp.Or(strings.TrimSpace(purpose), "maintenance"),
		"outcome": strings.TrimSpace(outcome),
		"source":  strings.TrimSpace(source),
	}, nowNano)
}

// RecordRemoteModelsETagHint records `codex.remote_models.etag_hint` (`models-manager/src/manager.rs:847-850`).
func (s *OtelMinuteShard) RecordRemoteModelsETagHint(result string, nowNano int64) {
	s.AddCounter("codex.remote_models.etag_hint", 1, map[string]string{
		"result": cmp.Or(strings.TrimSpace(result), "no_baseline"),
	}, nowNano)
}

// RecordCloudConfigBundleMetrics records `codex.cloud_config_bundle.*` metrics ([P0-1] & [P1-4]):
//   - Suppresses OTLP metrics when trigger == "startup" on codex-app-server personas
//     (app-server/src/lib.rs:581-623 runs startup bundle fetch before OtelProvider init at :669);
//   - Records tagless `codex.cloud_config_bundle.fetch.duration_ms` (cloud-config/src/service.rs:163);
//   - Passes raw `bundle_shape` without comma sanitization so `"enterprise_config,enterprise_requirements"`
//     drops `fetch_final` and `load` via strict IsValidOTelTagValue rejection while keeping `fetch_attempt` and `fetch.duration_ms`!
func (s *OtelMinuteShard) RecordCloudConfigBundleMetrics(p persona.Persona, trigger string, status int, durMs float64, body []byte, fetchErr error, nowNano int64) {
	trig := cmp.Or(strings.TrimSpace(trigger), "startup")
	spec := persona.ResolvePersonaTelemetrySpec(p.Originator, p.ClientName)
	if trig == "startup" && spec.OTLPServiceName == persona.OtelAppServerServiceName {
		return
	}
	s.AddDurationMs("codex.cloud_config_bundle.fetch.duration_ms", max(durMs, 0), nil, nowNano)

	if fetchErr == nil && status >= 200 && status < 300 {
		shape := parseCloudConfigBundleShape(body)
		s.AddCounter("codex.cloud_config_bundle.fetch_attempt", 1, map[string]string{
			"trigger": trig, "attempt": "1", "outcome": "success", "status_code": "none",
		}, nowNano)
		s.AddCounter("codex.cloud_config_bundle.fetch_final", 1, map[string]string{
			"trigger": trig, "outcome": "success", "reason": "none",
			"attempt_count": "1", "status_code": "none", "bundle_shape": shape,
		}, nowNano)
		s.AddCounter("codex.cloud_config_bundle.load", 1, map[string]string{
			"trigger": trig, "outcome": "success", "bundle_shape": shape,
		}, nowNano)
		return
	}

	scTag := "none"
	if status > 0 {
		scTag = strconv.Itoa(status)
	}
	attemptOutcome, finalReason := "error", "request_retry_exhausted"
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		attemptOutcome, finalReason = "unauthorized", "auth"
	}
	s.AddCounter("codex.cloud_config_bundle.fetch_attempt", 1, map[string]string{
		"trigger": trig, "attempt": "1", "outcome": attemptOutcome, "status_code": scTag,
	}, nowNano)
	s.AddCounter("codex.cloud_config_bundle.fetch_final", 1, map[string]string{
		"trigger": trig, "outcome": "error", "reason": finalReason,
		"attempt_count": "1", "status_code": scTag, "bundle_shape": "none",
	}, nowNano)
	s.AddCounter("codex.cloud_config_bundle.load", 1, map[string]string{
		"trigger": trig, "outcome": "error", "bundle_shape": "none",
	}, nowNano)
}

func isNonEmptyEnterpriseManagedField(v gjson.Result) bool {
	switch {
	case !v.Exists() || v.Type == gjson.Null:
		return false
	case v.IsArray():
		return len(v.Array()) > 0
	case v.IsObject():
		return len(v.Map()) > 0
	default:
		return strings.TrimSpace(v.Str) != ""
	}
}

func parseCloudConfigBundleShape(body []byte) string {
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return "empty"
	}
	root := gjson.ParseBytes(body)
	var parts []string
	if isNonEmptyEnterpriseManagedField(root.Get("config_toml.enterprise_managed")) ||
		isNonEmptyEnterpriseManagedField(root.Get("enterprise_config")) {
		parts = append(parts, "enterprise_config")
	}
	if isNonEmptyEnterpriseManagedField(root.Get("requirements_toml.enterprise_managed")) ||
		isNonEmptyEnterpriseManagedField(root.Get("enterprise_requirements")) {
		parts = append(parts, "enterprise_requirements")
	}
	if len(parts) == 0 {
		return "empty"
	}
	return strings.Join(parts, ",")
}

// RecordCollabToolMetrics records parent-side multi-agent OTLP metrics when collab tools execute ([P1-4]).
func (s *OtelMinuteShard) RecordCollabToolMetrics(
	p persona.Persona, model, sessionSource, multiAgentVer string, isSubagent bool,
	tools []simstate.PendingToolRecord, nowNano int64,
) {
	if len(tools) == 0 {
		return
	}
	baseTags := SessionMetricTagsWithSource(p, model, sessionSource)
	caller := "root"
	if isSubagent {
		caller = "subagent"
	}
	ver := cmp.Or(strings.TrimSpace(multiAgentVer), "v1")
	for _, rec := range tools {
		cat, canon := ClassifyObservedTool(rec.Kind, rec.Namespace, rec.ToolName)
		if cat != ToolCategoryCollab {
			continue
		}
		ok := !rec.Resolved || rec.Success
		switch canon {
		case "spawn_agent":
			if ok {
				tags := maps.Clone(baseTags)
				tags["role"], tags["version"] = "default", ver
				s.AddCounter("codex.multi_agent.spawn", 1, tags, nowNano)
			}
		case "resume_agent":
			if ok {
				s.AddCounter("codex.multi_agent.resume", 1, baseTags, nowNano)
			}
		case "close_agent", "interrupt_agent":
			action := "close"
			if canon == "interrupt_agent" {
				action = "interrupt"
			}
			s.AddCounter("codex.multi_agent.stop_accepted", 1, SubagentMetricTags(p, map[string]string{
				"caller": caller, "action": action, "previous_status": "unknown",
			}), nowNano)
		case "wait_agent":
			waitTags := maps.Clone(baseTags)
			outcome, deliv := "mailbox", "queued"
			if !ok {
				outcome, deliv = "timed_out", "failed"
			}
			waitTags["outcome"] = outcome
			s.AddDurationMs("codex.multi_agent.wait.duration_ms", float64(max(rec.CompletedAtMs-rec.StartedAtMs, 0)), waitTags, nowNano)
			s.AddCounter("codex.multi_agent.result_delivery", 1, map[string]string{"outcome": deliv}, nowNano)
		}
	}
}

// RecordWebSocketContinuation records `codex.websocket.continuation`.
func (s *OtelMinuteShard) RecordWebSocketContinuation(p persona.Persona, model, sessionSource string, hasPrevResp, isPrewarm, afterPrewarm bool, nowNano int64) {
	tags := SessionMetricTagsWithSource(p, model, sessionSource)
	tags["mode"], tags["reason"] = "full", "no_previous_request"
	if hasPrevResp {
		tags["mode"], tags["reason"] = "incremental", "incremental"
	}
	tags["previous_item_type"], tags["current_item_type"] = "none", "none"
	tags["phase"] = "generation"
	if isPrewarm {
		tags["phase"] = "warmup"
	}
	tags["after_prewarm"] = "false"
	if afterPrewarm {
		tags["after_prewarm"] = "true"
	}
	s.AddCounter("codex.websocket.continuation", 1, tags, nowNano)
}

// RecordMultiAgentSpawned records `codex.multi_agent.spawned`.
func (s *OtelMinuteShard) RecordMultiAgentSpawned(p persona.Persona, nowNano int64) {
	s.AddCounter("codex.multi_agent.spawned", 1, SubagentMetricTags(p, nil), nowNano)
}

// RecordMultiAgentTurnLifecycle records `codex.multi_agent.turn.lifecycle`.
func (s *OtelMinuteShard) RecordMultiAgentTurnLifecycle(p persona.Persona, turnKind, status, errorKind, abortReason string, nowNano int64) {
	extra := map[string]string{"turn_kind": cmp.Or(turnKind, "initial"), "status": status}
	if errorKind != "" {
		extra["error_kind"] = errorKind
	}
	if abortReason != "" {
		extra["abort_reason"] = abortReason
	}
	s.AddCounter("codex.multi_agent.turn.lifecycle", 1, SubagentMetricTags(p, extra), nowNano)
}

// RecordThreadStarted records `codex.thread.started`.
func (s *OtelMinuteShard) RecordThreadStarted(p persona.Persona, model, sessionSource string, nowNano int64) {
	tags := SessionMetricTagsWithSource(p, model, sessionSource)
	tags["is_git"], tags["is_worktree"] = "false", "unknown"
	s.AddCounter("codex.thread.started", 1, tags, nowNano)
}

// RecordTransportFallbackToHTTP records `codex.transport.fallback_to_http`
// (`codex-rs/core/src/client.rs:3145-3153` & `otel/src/metrics/names.rs:41`).
func (s *OtelMinuteShard) RecordTransportFallbackToHTTP(p persona.Persona, model, sessionSource, reason, httpStatusCode string, nowNano int64) {
	tags := SessionMetricTagsWithSource(p, model, sessionSource)
	tags["from_wire_api"] = "responses_websocket"
	tags["reason"] = cmp.Or(strings.TrimSpace(reason), "unexpected_status")
	tags["http_status_code"] = cmp.Or(strings.TrimSpace(httpStatusCode), "none")
	s.AddCounter("codex.transport.fallback_to_http", 1, tags, nowNano)
}
