package wiredisguise

import (
	"cmp"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/jsonedit"
)

type reasoningWire struct {
	Effort  any    `json:"effort,omitempty"`
	Summary string `json:"summary,omitempty"`
	Context string `json:"context,omitempty"`
}

// isEffortNone reports whether effort is literally "none".
// Note ([P1] F-1): "disabled" is gpt-6.3*'s Persistent mode (ReasoningEffort::Persistent -> "disabled"),
// which in official codex-rs DOES populate reasoning.summary = "auto" and
// stream_options = {"reasoning_summary_delivery": "sequential_cutoff"}.
func isEffortNone(effort string) bool {
	return strings.EqualFold(strings.TrimSpace(effort), "none")
}

func normalizeReasoningSummaryValue(raw string) (summary string, explicitlyOmitted, valid bool) {
	switch norm := strings.ToLower(strings.TrimSpace(raw)); norm {
	case "":
		return "", false, false
	case "none":
		return "", true, true
	case "auto", "concise", "detailed":
		return norm, false, true
	default:
		return "", false, false
	}
}

// sanitizeAndApplyReasoningAndText validates and normalizes top-level reasoning
// (effort, summary, context) and text (verbosity, format), matching
// codex-rs/core/src/client.rs:1326-1346, 1493-1497 (0.180.0):
//   - When isRLite is true, reasoning.context = "all_turns"; when false, context is omitted.
//   - NEVER wipes an explicitly supplied valid reasoning.summary ("auto", "concise", "detailed").
//   - When populateDefaults fills a missing summary, "disabled" (Persistent mode)
//     receives "summary": "auto", omitting default summary ONLY when effectiveEffort == "none".
func sanitizeAndApplyReasoningAndText(
	d *jsonedit.Doc,
	root gjson.Result,
	profile ModelProfile,
	populateDefaults, isRLite, hasCodexTurnMetadata bool,
) (effectiveEffort, effectiveSummary string) {
	r := root.Get("reasoning")
	var contextVal string
	if isRLite {
		contextVal = "all_turns"
	}

	switch {
	case !r.Exists() || r.Type == gjson.Null:
		effectiveEffort, effectiveSummary = applyMissingReasoningControls(d, root.Get("reasoning_effort"), profile, populateDefaults, contextVal)

	case !r.IsObject():
		fallbackEffort := cmp.Or(profile.DefaultReasoningEffort, "medium")
		if r.Type == gjson.String {
			if s := NormalizeReasoningEffort(r.Str, profile); s != "" {
				fallbackEffort = s
			}
		}
		effectiveEffort = fallbackEffort
		var summaryVal string
		if !isEffortNone(effectiveEffort) {
			summaryVal = "auto"
		}
		d.Set("reasoning", marshalJSONNoEscape(reasoningWire{
			Effort:  fallbackEffort,
			Summary: summaryVal,
			Context: contextVal,
		}))
		effectiveSummary = summaryVal

	default:
		var effortVal any
		effortVal, effectiveEffort = resolveReasoningObjectEffort(r.Get("effort"), root.Get("reasoning_effort"), profile, populateDefaults)
		summaryVal, explicitOmitted := resolveReasoningObjectSummary(r.Get("summary"), effectiveEffort, hasCodexTurnMetadata)
		if summaryVal == "" && !explicitOmitted && populateDefaults && effortVal != nil && !isEffortNone(effectiveEffort) {
			summaryVal = "auto"
		}

		if effortVal != nil || summaryVal != "" || contextVal != "" {
			d.Set("reasoning", marshalJSONNoEscape(reasoningWire{
				Effort:  effortVal,
				Summary: summaryVal,
				Context: contextVal,
			}))
		} else {
			d.Set("reasoning", []byte("null"))
		}
		effectiveSummary = summaryVal
	}

	sanitizeTextControls(d, root.Get("text"), root.Get("response_format"), profile, populateDefaults)
	return effectiveEffort, effectiveSummary
}

func applyMissingReasoningControls(
	d *jsonedit.Doc, topRE gjson.Result, profile ModelProfile, populateDefaults bool, contextVal string,
) (effectiveEffort, summaryVal string) {
	var effortVal any
	if populateDefaults {
		if topRE.Type == gjson.String {
			if s := NormalizeReasoningEffort(topRE.Str, profile); s != "" {
				effortVal, effectiveEffort = s, s
			}
		}
		if effortVal == nil && profile.DefaultReasoningEffort != "" {
			effortVal, effectiveEffort = profile.DefaultReasoningEffort, profile.DefaultReasoningEffort
		}
		if effortVal != nil && !isEffortNone(effectiveEffort) {
			summaryVal = "auto"
		}
	}
	if effortVal != nil || summaryVal != "" || contextVal != "" {
		d.Set("reasoning", marshalJSONNoEscape(reasoningWire{
			Effort:  effortVal,
			Summary: summaryVal,
			Context: contextVal,
		}))
	}
	return effectiveEffort, summaryVal
}

func resolveReasoningObjectEffort(ef, topRE gjson.Result, profile ModelProfile, populateDefaults bool) (any, string) {
	var effortVal any
	var effective string
	switch {
	case ef.Type == gjson.String:
		if s := NormalizeReasoningEffort(ef.Str, profile); s != "" {
			effortVal, effective = s, s
		}
	case ef.Type == gjson.Number:
		if n := ef.Int(); n > 0 && float64(n) == ef.Float() {
			effortVal, effective = n, strconv.FormatInt(n, 10)
		} else {
			fb := cmp.Or(profile.DefaultReasoningEffort, "medium")
			effortVal, effective = fb, fb
		}
	case ef.Exists() && ef.Type != gjson.Null:
		fb := cmp.Or(profile.DefaultReasoningEffort, "medium")
		effortVal, effective = fb, fb
	}
	if effortVal == nil && populateDefaults {
		if topRE.Type == gjson.String {
			if s := NormalizeReasoningEffort(topRE.Str, profile); s != "" {
				effortVal, effective = s, s
			}
		}
		if effortVal == nil && profile.DefaultReasoningEffort != "" {
			effortVal, effective = profile.DefaultReasoningEffort, profile.DefaultReasoningEffort
		}
	}
	return effortVal, effective
}

func resolveReasoningObjectSummary(sm gjson.Result, effectiveEffort string, hasCodexTurnMetadata bool) (summaryVal string, explicitOmitted bool) {
	if sm.Exists() && sm.Type != gjson.Null {
		if sm.Type == gjson.String {
			normSm, omitted, valid := normalizeReasoningSummaryValue(sm.Str)
			switch {
			case omitted:
				return "", true
			case valid:
				return normSm, false
			case !isEffortNone(effectiveEffort):
				return "auto", false
			default:
				return "", true
			}
		}
		if !isEffortNone(effectiveEffort) {
			return "auto", false
		}
		return "", true
	}
	if hasCodexTurnMetadata && !sm.Exists() {
		return "", true
	}
	return "", false
}

// asksForReasoningSummary reports whether the inbound request itself carries a valid reasoning.summary; the one the Hub
// fills in does not count. Such a request gets no sequential_cutoff unless an official client sent it: in our tests the
// upstream returned no summary with it. This is the wire shape of official codex-rs with
// features.concurrent_reasoning_summaries=false.
func asksForReasoningSummary(root gjson.Result) bool {
	_, _, valid := normalizeReasoningSummaryValue(root.Get("reasoning.summary").Str)
	return valid
}

func applyStreamOptions(d *jsonedit.Doc, root gjson.Result, emulateClient, addDelivery bool, reasoningSummary string) {
	so := root.Get("stream_options")
	if !so.Exists() {
		if addDelivery && reasoningSummary != "" {
			d.Set("stream_options", []byte(`{"reasoning_summary_delivery":"sequential_cutoff"}`))
		}
		return
	}
	if so.Type == gjson.Null {
		if addDelivery && reasoningSummary != "" {
			d.Set("stream_options", []byte(`{"reasoning_summary_delivery":"sequential_cutoff"}`))
		} else {
			d.Delete("stream_options")
		}
		return
	}
	rsd := so.Get("reasoning_summary_delivery")
	omitForEmptySummary := (emulateClient || root.Get("reasoning").Exists()) && reasoningSummary == ""
	if !omitForEmptySummary && so.IsObject() && rsd.Type == gjson.String && strings.EqualFold(strings.TrimSpace(rsd.Str), "sequential_cutoff") {
		d.Replace(so, []byte(`{"reasoning_summary_delivery":"sequential_cutoff"}`))
	} else {
		d.Delete("stream_options")
	}
}

func resolveJSONSchemaStrictLiteral(src, f gjson.Result) string {
	for _, cand := range [2]gjson.Result{src.Get("strict"), f.Get("strict")} {
		if cand.Type == gjson.False {
			return "false"
		}
		if cand.Type == gjson.True {
			return "true"
		}
	}
	return "false"
}

func buildTextFormatJSON(f gjson.Result) []byte {
	if !f.IsObject() {
		return nil
	}
	switch strings.TrimSpace(f.Get("type").Str) {
	case "text":
		return nil
	case "json_object":
		return []byte(`{"type":"json_schema","strict":false,"schema":{"type":"object","properties":{},"additionalProperties":true},"name":"codex_output_schema"}`)
	case "json_schema":
		src := f
		if !src.Get("schema").IsObject() && f.Get("json_schema").IsObject() {
			src = f.Get("json_schema")
		}
		schemaObj := src.Get("schema")
		if !schemaObj.IsObject() {
			return nil
		}
		strictLit := resolveJSONSchemaStrictLiteral(src, f)
		schemaRaw := sanitizeOutputSchemaBytes([]byte(schemaObj.Raw))
		return []byte(`{"type":"json_schema","strict":` + strictLit + `,"schema":` + string(schemaRaw) + `,"name":"codex_output_schema"}`)
	default:
		return nil
	}
}

func sanitizeTextControls(d *jsonedit.Doc, txt, responseFormat gjson.Result, profile ModelProfile, populateDefaults bool) {
	supportsVerbosity := profile.SupportsVerbosity && profile.DefaultVerbosity != ""

	var fmtSource gjson.Result
	if txt.IsObject() && txt.Get("format").Exists() {
		fmtSource = txt.Get("format")
	} else if responseFormat.IsObject() {
		fmtSource = responseFormat
	}
	fmtRaw := buildTextFormatJSON(fmtSource)

	var verb string
	if supportsVerbosity {
		verb = extractExplicitTextVerbosity(txt)
		if verb == "" && populateDefaults {
			verb = profile.DefaultVerbosity
		}
	}

	var encoded []byte
	switch {
	case verb == "" && len(fmtRaw) == 0:
		if txt.Exists() {
			d.Delete("text")
		}
		return
	case verb != "" && len(fmtRaw) == 0:
		encoded = []byte(`{"verbosity":` + strconv.Quote(verb) + `}`)
	case verb == "" && len(fmtRaw) > 0:
		encoded = []byte(`{"format":` + string(fmtRaw) + `}`)
	default:
		encoded = []byte(`{"verbosity":` + strconv.Quote(verb) + `,"format":` + string(fmtRaw) + `}`)
	}

	if txt.Exists() && txt.Type != gjson.Null {
		d.Replace(txt, encoded)
	} else {
		d.Set("text", encoded)
	}
}

func extractExplicitTextVerbosity(txt gjson.Result) string {
	if !txt.IsObject() {
		return ""
	}
	v := txt.Get("verbosity")
	if v.Type != gjson.String {
		return ""
	}
	switch nv := strings.ToLower(strings.TrimSpace(v.Str)); nv {
	case "low", "medium", "high":
		return nv
	default:
		return ""
	}
}
