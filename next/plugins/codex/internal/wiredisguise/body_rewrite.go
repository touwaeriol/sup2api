package wiredisguise

import (
	"cmp"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/jsonedit"
)

// ShapeOptions configures outbound header decoration and clock overrides for ShapeRequest.
type ShapeOptions struct {
	InboundHeaders     map[string]string
	Auth               HeaderAuthInput
	CookieHeader       string
	ObsCtxHeader       string
	WSMaxConns         int
	WSMaxConnsOverride string
	RectifyEncrypted   bool // HTTP only; set only while the transport bridge is active
	NowMs              int64
}

// BodyInfo reports the finalized wire fields produced by ShapeRequest.
type BodyInfo struct {
	Model              string
	ServiceTier        string
	ReasoningEffort    string
	ReasoningSummary   string
	TurnMeta           string
	RequestKind        string
	Subagent           string
	ParentThreadID     string
	TurnState          string
	ResponsesLite      bool
	MemgenRequest      bool
	IsGuardian         bool
	CookieHeader       string
	ObsCtxHeader       string
	WSMaxConnsOverride string
	RectifyEncrypted   bool
}

// ShapedRequest holds the final upstream JSON body, HTTP/WS headers, and BodyInfo.
type ShapedRequest struct {
	Body     []byte
	Headers  map[string]string
	BodyInfo BodyInfo
}

// ShapeRequest shapes body and constructs official codex-rs 0.179.0 HTTP or
// WebSocket headers in a single stateless jsonedit pass.
func ShapeRequest(
	body []byte,
	env InboundEnvelope,
	ids TurnIdentity,
	agent persona.Agent,
	opts ShapeOptions,
) (ShapedRequest, error) {
	if ids.Originator == "" {
		ids.Originator = cmp.Or(agent.Originator, persona.DefaultOriginator)
	}
	if agent.UserAgent != "" && (ids.Sandbox == "" || ids.ExplicitSandbox == "") {
		sb, expSB := SandboxForUserAgent(agent.UserAgent)
		if ids.Sandbox == "" {
			ids.Sandbox = sb
		}
		if ids.ExplicitSandbox == "" {
			ids.ExplicitSandbox = expSB
		}
	}
	nowMs := cmp.Or(opts.NowMs, ids.NowMs)
	shapedBody, info, err := shapeBodyMode(body, env, opts.InboundHeaders, ids, nowMs)
	if err != nil {
		return ShapedRequest{}, err
	}
	info.CookieHeader = strings.TrimSpace(opts.CookieHeader)
	info.ObsCtxHeader = strings.TrimSpace(opts.ObsCtxHeader)
	info.WSMaxConnsOverride = strings.TrimSpace(opts.WSMaxConnsOverride)
	info.RectifyEncrypted = opts.RectifyEncrypted

	var headers map[string]string
	if env.WebSocket {
		headers = BuildWSHandshakeHeaders(opts.Auth, agent, ids, info, opts.WSMaxConns)
	} else {
		headers = BuildResponsesHeaders(opts.Auth, agent, ids, info)
	}
	return ShapedRequest{
		Body:     shapedBody,
		Headers:  headers,
		BodyInfo: info,
	}, nil
}

func shapeBodyMode(
	body []byte,
	env InboundEnvelope,
	inboundHeaders map[string]string,
	ids TurnIdentity,
	nowMs int64,
) ([]byte, BodyInfo, error) {
	d, err := jsonedit.Parse(body)
	if err != nil || !d.Root().IsObject() {
		return nil, BodyInfo{}, status.Error(codes.InvalidArgument, "the request body is not a JSON object")
	}
	root := d.Root()

	rawModel := root.Get("model")
	model := cmp.Or(strings.TrimSpace(rawModel.Str), strings.TrimSpace(env.Model))
	if model != "" && (!rawModel.Exists() || rawModel.Type != gjson.String || strings.TrimSpace(rawModel.Str) == "") {
		d.Set("model", []byte(strconv.Quote(model)))
	}
	profile := ModelProfileFor(model)
	serviceTier := normalizeServiceTier(d, root.Get("service_tier"), profile)
	normalizeRequestCountry(d, root.Get("request_country"))
	sanitizePromptCacheOptions(d, root.Get("prompt_cache_options"))
	sanitizeAccessPrograms(d, root.Get("access_programs"))

	canonicalTC := normalizeToolChoice(d, root.Get("tool_choice"))
	cm := root.Get("client_metadata")
	tm, _, hasCodexTurnMeta := parseInboundTurnMetadata(cm, inboundHeaders)
	subHint := NormalizeSubagentHeader(firstNonEmpty(cm.Get("x-openai-subagent").Str, inboundHeader(inboundHeaders, "x-openai-subagent")))
	earlyGuardian := detectGuardian(cm, tm, inboundHeaders, subHint)

	atItem, useRLite, inferredLite := shapeToolsAndRLite(
		d, body, root, env, inboundHeaders, ids.ThreadID, canonicalTC, profile, earlyGuardian,
	)
	reasoningEffort, reasoningSummary := sanitizeAndApplyReasoningAndText(
		d, root, profile, env.PopulateDefaults, useRLite, inferredLite, hasCodexTurnMeta,
	)

	ws := env.WebSocket
	prewarm := ws && root.Get("generate").Type == gjson.False
	synthesizedTNI := synthesizeToolNamespacesInfo(atItem, root.Get("input"))
	mergedMeta := mergeClientMetadata(cm, inboundHeaders, ids, model, reasoningEffort, synthesizedTNI, inferredLite || useRLite, nowMs, ws, prewarm)
	if mergedMeta.IsGuardian {
		d.Delete("service_tier")
		serviceTier = ""
	}
	stripAndApplyTransportFields(d, root, ws, env.EmulateClient, env.PopulateDefaults, reasoningSummary)

	devPrefix := extractBaseInstructionsItem(d, root, ids.ThreadID, mergedMeta.ResponsesLite)
	finalInput := rewriteAndBuildFinalInput(body, root.Get("input"), atItem, devPrefix, ids, prewarm, mergedMeta.ResponsesLite, env.EmulateClient, profile)
	if inField := root.Get("input"); inField.Exists() {
		d.Replace(inField, []byte("null"))
	} else {
		d.Set("input", []byte("null"))
	}

	isRLite := useRLite || mergedMeta.ResponsesLite
	d.Set("store", []byte("false"))
	d.Set("stream", []byte("true"))
	normalizeParallelToolCalls(d, root.Get("parallel_tool_calls"), isRLite)
	rewriteInclude(d, root.Get("include"), isRLite)
	d.Set("prompt_cache_key", []byte(strconv.Quote(ids.PromptCacheKey)))
	d.Set("client_metadata", mergedMeta.ClientMetaJSON)

	out, err := finalizeOrderedWireBody(d, body, root, finalInput, ws)
	if err != nil {
		return nil, BodyInfo{}, err
	}
	return out, BodyInfo{
		Model:            model,
		ServiceTier:      serviceTier,
		ReasoningEffort:  reasoningEffort,
		ReasoningSummary: reasoningSummary,
		TurnMeta:         mergedMeta.HeaderTurnMeta,
		RequestKind:      mergedMeta.RequestKind,
		Subagent:         mergedMeta.Subagent,
		ParentThreadID:   mergedMeta.ParentThreadID,
		TurnState:        mergedMeta.TurnState,
		ResponsesLite:    mergedMeta.ResponsesLite,
		MemgenRequest:    mergedMeta.MemgenRequest,
		IsGuardian:       mergedMeta.IsGuardian,
	}, nil
}

func shapeToolsAndRLite(
	d *jsonedit.Doc,
	body []byte,
	root gjson.Result,
	env InboundEnvelope,
	inboundHeaders map[string]string,
	threadID, canonicalTC string,
	profile ModelProfile,
	earlyGuardian bool,
) (atItem []byte, useRLite, inferredLite bool) {
	toolsField := root.Get("tools")
	effectiveTools := toolsField
	if toolsField.Exists() && !toolsField.IsArray() {
		d.Delete("tools")
		effectiveTools = gjson.Result{}
	}

	hasAT, hasInputFile := env.HasAdditionalTools, env.HasInputFile
	if env.BodyDigest == "" {
		in := root.Get("input")
		hasAT = inputHasAdditionalTools(in)
		hasInputFile = inputHasInputFile(in)
	}
	explicitLiteOff := explicitResponsesLiteDisabled(root, inboundHeaders)
	inferredLite = !explicitLiteOff && ((root.Get("reasoning").IsObject() && strings.EqualFold(strings.TrimSpace(root.Get("reasoning.context").Str), "all_turns")) || hasAT)

	if env.PopulateDefaults && !explicitLiteOff {
		if hasAT {
			useRLite = true
			if !earlyGuardian {
				d.Delete("tools")
			}
		} else if canAutoEnableRLitePreScanned(toolsField, canonicalTC, hasInputFile, profile) {
			if builtAT, ok := buildRLiteAdditionalTools(toolsField, threadID); ok {
				atItem, useRLite = builtAT, true
				if !earlyGuardian {
					d.Delete("tools")
				}
			}
		}
	}
	if (!useRLite || earlyGuardian) && effectiveTools.IsArray() {
		if normTools, ok := normalizeResponsesAPITools(body, effectiveTools); ok {
			d.Replace(effectiveTools, normTools)
		}
	}
	return atItem, useRLite, inferredLite
}

func stripAndApplyTransportFields(d *jsonedit.Doc, root gjson.Result, ws, emulateClient, populateDefaults bool, reasoningSummary string) {
	for _, f := range unsupportedFields {
		if !ws || !wsKeptFields[f] {
			d.Delete(f)
		}
	}
	if ws {
		d.Set("type", []byte(`"response.create"`))
		if v := root.Get("previous_response_id"); v.Exists() && (v.Type != gjson.String || strings.TrimSpace(v.Str) == "") {
			d.Delete("previous_response_id")
		}
		if v := root.Get("generate"); v.Exists() && v.Type != gjson.True && v.Type != gjson.False {
			d.Delete("generate")
		}
	}
	applyStreamOptions(d, root, emulateClient, populateDefaults, reasoningSummary)
}

func extractBaseInstructionsItem(d *jsonedit.Doc, root gjson.Result, threadID string, responsesLite bool) []byte {
	instr := root.Get("instructions")
	if !instr.Exists() {
		return nil
	}
	var devPrefix []byte
	if instr.Type == gjson.String && instr.Str != "" {
		cleaned := scrubDeveloperText(instr.Str)
		if cleaned != "" && (cleaned == instr.Str || strings.TrimSpace(cleaned) != "") {
			msgID := "msg_" + ThreadContentUUIDv5(threadID, []byte(cleaned))
			ptRaw := buildPromotedInstructionsPassthroughJSON(cleaned, responsesLite)
			devPrefix = roleMessageItemWithPassthrough("developer", cleaned, msgID, ptRaw)
		}
	}
	d.Delete("instructions")
	return devPrefix
}

func finalizeOrderedWireBody(d *jsonedit.Doc, body []byte, root gjson.Result, finalInput []byte, ws bool) ([]byte, error) {
	order := &httpFieldOrder
	if ws {
		order = &wsFieldOrder
	}
	var unknownTopKeys []string
	root.ForEach(func(k, _ gjson.Result) bool {
		if _, ok := order.rank[k.Str]; !ok && !touchedTopLevelKeys[k.Str] {
			unknownTopKeys = append(unknownTopKeys, k.Str)
		}
		return true
	})
	for _, uk := range unknownTopKeys {
		d.Delete(uk)
	}
	stashed := stashLargeUntouchedFields(d, body, root, order)
	metaOut, err := d.Bytes()
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	return order.applyWithStashed(metaOut, finalInput, stashed), nil
}
