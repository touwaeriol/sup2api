package bgtelemetry

import (
	"cmp"
	"maps"
	"strconv"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
)

// OfficialToolExposures lists the 6 ToolExposure metric labels in codex-rs/core/src/tools/router.rs:48-53.
var OfficialToolExposures = []string{
	"direct",
	"direct_model_only",
	"deferred",
	"deferred_model_only",
	"code_mode_only",
	"hidden",
}

// RecordStatsigUpdate records process-level Statsig update and snapshot metrics
// (`codex.statsig.update.count`, `codex.statsig.update.duration` + `.v2`, and on success
// `codex.statsig.snapshot.gates` + `.v2`, `codex.statsig.snapshot.configs` + `.v2`)
// matching codex-rs/statsig/src/telemetry.rs:85-125 with ZERO SessionMetricTags.
func (s *OtelMinuteShard) RecordStatsigUpdate(
	operation string, durMs float64, failureCategory string, httpStatus, gatesCount, configsCount int, nowNano int64,
) {
	if s == nil {
		return
	}
	op := cmp.Or(strings.TrimSpace(operation), "bootstrap")
	fail := strings.TrimSpace(failureCategory)
	if fail == "" || fail == "none" {
		tags := map[string]string{
			"operation":        op,
			"result":           "success",
			"failure_category": "none",
		}
		s.AddCounter("codex.statsig.update.count", 1, tags, nowNano)
		s.AddDurationMs("codex.statsig.update.duration", max(durMs, 0), tags, nowNano)
		s.AddHistogram("codex.statsig.snapshot.gates", float64(max(gatesCount, 0)), tags, nowNano)
		s.AddHistogram("codex.statsig.snapshot.configs", float64(max(configsCount, 0)), tags, nowNano)
		return
	}
	res := "error"
	if fail == "timeout" {
		res = "timeout"
	}
	sc := "none"
	if httpStatus > 0 {
		sc = strconv.Itoa(httpStatus)
	}
	tags := map[string]string{
		"operation":        op,
		"result":           res,
		"failure_category": fail,
		"http_status":      sc,
	}
	s.AddCounter("codex.statsig.update.count", 1, tags, nowNano)
	s.AddDurationMs("codex.statsig.update.duration", max(durMs, 0), tags, nowNano)
}

// RecordToolsRegistered records finalized tool registrations per sampling request
// (`codex.tools.registered` + `codex.tools.v2.registered` histograms across all 6 ToolExposure buckets),
// matching codex-rs/core/src/tools/router.rs:515-562.
func (s *OtelMinuteShard) RecordToolsRegistered(p persona.Persona, sessTags map[string]string, exposures map[string]int, nowNano int64) {
	if s == nil || len(exposures) == 0 {
		return
	}
	sanitized := SanitizeOfficialToolExposures(exposures, nil, false)
	base := SessionMetricTagsWithSource(p, sessTags["model"], sessTags["session_source"])
	for k, v := range sessTags {
		if k != "tool_mode" && k != "incremental_tools" && k != "exposure" && strings.TrimSpace(v) != "" {
			base[k] = v
		}
	}
	toolMode := cmp.Or(strings.TrimSpace(sessTags["tool_mode"]), "direct")
	incTools := cmp.Or(strings.TrimSpace(sessTags["incremental_tools"]), "false")
	for _, exp := range OfficialToolExposures {
		tags := maps.Clone(base)
		tags["exposure"] = exp
		tags["tool_mode"] = toolMode
		tags["incremental_tools"] = incTools
		s.AddHistogram("codex.tools.registered", float64(max(sanitized[exp], 0)), tags, nowNano)
	}
}

// RecordImageGenEditCall records `codex.image_gen.edit.call` tagged with `reference_source`
// matching codex-rs/ext/image-generation/src/tool.rs:256-264.
func (s *OtelMinuteShard) RecordImageGenEditCall(p persona.Persona, model, sessionSource, referenceSource string, nowNano int64) {
	ref := strings.TrimSpace(referenceSource)
	if s == nil || ref == "" {
		return
	}
	tags := SessionMetricTagsWithSource(p, model, sessionSource)
	tags["reference_source"] = ref
	s.AddCounter("codex.image_gen.edit.call", 1, tags, nowNano)
}
