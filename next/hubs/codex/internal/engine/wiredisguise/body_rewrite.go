package wiredisguise

import (
	"cmp"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/jsonedit"
)

// ShapeOptions configures outbound header decoration and clock overrides for ShapeRequest.
type ShapeOptions struct {
	InboundHeaders           map[string]string
	Auth                     HeaderAuthInput
	CookieHeader             string
	ObsCtxHeader             string
	WSMaxConns               int
	WSMaxConnsOverride       string
	RectifyEncrypted         bool // HTTP only
	EncryptedRectifyDisabled bool
	NowMs                    int64
	Timezone                 *time.Location // what official requests show; nil is Etc/UTC
}

// BodyAnalyticsSpec carries post-rewrite turn configuration and tool registration facts
// synchronized with outbound wire metadata for OTLP and analytics-events telemetry.
type BodyAnalyticsSpec struct {
	NumInputImages       int
	ApprovalPolicy       string
	SandboxMode          string
	SandboxNetworkAccess bool
	AutoReviewEnabled    bool
	HistoryInit          string
	ForkedFromThreadID   string
	ToolExposures        map[string]int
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
	BodyAnalyticsSpec
}

// ShapedRequest holds the final upstream JSON body, HTTP/WS headers, and BodyInfo.
type ShapedRequest struct {
	Body     []byte
	Headers  map[string]string
	BodyInfo BodyInfo
}

// ShapeRequest shapes body and constructs official codex-rs 0.180.0 HTTP or
// WebSocket headers in a single stateless jsonedit pass.
func ShapeRequest(
	body []byte,
	env InboundEnvelope,
	ids TurnIdentity,
	agent persona.Agent,
	opts ShapeOptions,
) (ShapedRequest, error) {
	ids = ids.withAgentDefaults(agent)
	ids.EncryptedRectifyDisabled = ids.EncryptedRectifyDisabled || opts.EncryptedRectifyDisabled
	nowMs := cmp.Or(opts.NowMs, ids.NowMs)
	shapedBody, info, err := shapeBodyMode(body, env, opts.InboundHeaders, ids, nowMs, opts.Timezone)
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
	timezone *time.Location,
) ([]byte, BodyInfo, error) {
	d, err := jsonedit.Parse(body)
	if err != nil || !d.Root().IsObject() {
		return nil, BodyInfo{}, status.Error(codes.InvalidArgument, "the request body is not a JSON object")
	}
	root := d.Root()

	rawModel := root.Get("model")
	rawModelStr := strings.TrimSpace(rawModel.Str)
	model := cmp.Or(strings.TrimSpace(env.Model), rawModelStr)
	if model != "" && (!rawModel.Exists() || rawModel.Type != gjson.String || rawModelStr != model) {
		d.Set("model", []byte(strconv.Quote(model)))
	}
	profile := ModelProfileFor(model)
	sanitizePromptCacheOptions(d, root.Get("prompt_cache_options"))

	canonicalTC := normalizeToolChoice(d, root.Get("tool_choice"))
	cm := root.Get("client_metadata")
	tm, _, hasCodexTurnMeta := parseInboundTurnMetadata(cm, inboundHeaders)
	subHint := NormalizeSubagentHeader(firstNonEmpty(cm.Get("x-openai-subagent").Str, codexprim.LookupHeaderCI(inboundHeaders, "x-openai-subagent")))
	earlyGuardian := detectGuardian(cm, tm, inboundHeaders, subHint)
	serviceTier, err := ResolveServiceTier(root.Get("service_tier"), model, profile, earlyGuardian || env.IsGuardian)
	if err != nil {
		return nil, BodyInfo{}, err
	}
	applyServiceTier(d, serviceTier)

	atItem, normTopTools, isRLite, keptTopTools := shapeToolsAndRLite(
		d, body, root, env, inboundHeaders, ids.ThreadID, canonicalTC, profile, earlyGuardian, hasCodexTurnMeta,
	)
	reasoningEffort, reasoningSummary := sanitizeAndApplyReasoningAndText(
		d, root, profile, env.PopulateDefaults, isRLite, hasCodexTurnMeta,
	)

	ws := env.WebSocket
	prewarm := ws && root.Get("generate").Type == gjson.False
	inField := root.Get("input")
	official := isOfficialCodexSender(root, cm, inboundHeaders, env)
	slots := preparePromptSlots(d, body, root, inField, env, ids, official, prewarm, isRLite, profile.SupportsReasoningEffortUpdates)
	mergedMeta := mergeClientMetadata(cm, inboundHeaders, ids, model, reasoningEffort, isRLite, nowMs, ws, prewarm)
	if mergedMeta.IsGuardian {
		d.Delete("service_tier")
		serviceTier = ""
	}
	addDelivery := env.PopulateDefaults && (official || !asksForReasoningSummary(root))
	stripAndApplyTransportFields(d, root, ws, env.EmulateClient, addDelivery, reasoningSummary)

	finalInput := rewriteAndBuildFinalInput(body, inField, atItem, slots, ids, newEnvClock(ids.NowMs, timezone), prewarm, isRLite, env.EmulateClient, profile)
	if inField.Exists() {
		d.Replace(inField, []byte("null"))
	} else {
		d.Set("input", []byte("null"))
	}

	d.Set("store", []byte("false"))
	d.Set("stream", []byte("true"))
	normalizeParallelToolCalls(d, root.Get("parallel_tool_calls"), isRLite)
	rewriteInclude(d, root.Get("include"), parseBytesReadOnly(normTopTools))
	d.Set("prompt_cache_key", []byte(strconv.Quote(ids.PromptCacheKey)))
	d.Set("client_metadata", mergedMeta.ClientMetaJSON)

	numImages := env.NumInputImages
	if env.BodyDigest == "" {
		numImages = scanInboundInputSinglePass(body, root, ids.UserID, ids.ApiKeyID).numInputImages
	}
	exposures := countOutboundToolExposures(parseBytesReadOnly(finalInput), normTopTools, root.Get("tools"), keptTopTools)

	out, err := finalizeOrderedWireBody(d, body, root, finalInput, ws)
	if err != nil {
		return nil, BodyInfo{}, err
	}
	return out, buildShapedBodyInfo(model, serviceTier, reasoningEffort, reasoningSummary, mergedMeta, isRLite, numImages, exposures), nil
}

func buildShapedBodyInfo(
	model, serviceTier, reasoningEffort, reasoningSummary string,
	mergedMeta mergedMetadata,
	isRLite bool,
	numImages int,
	exposures map[string]int,
) BodyInfo {
	return BodyInfo{
		Model:            model,
		ServiceTier:      serviceTier,
		ReasoningEffort:  reasoningEffort,
		ReasoningSummary: reasoningSummary,
		TurnMeta:         mergedMeta.HeaderTurnMeta,
		RequestKind:      mergedMeta.RequestKind,
		Subagent:         mergedMeta.Subagent,
		ParentThreadID:   mergedMeta.ParentThreadID,
		TurnState:        mergedMeta.TurnState,
		ResponsesLite:    isRLite,
		MemgenRequest:    mergedMeta.MemgenRequest,
		IsGuardian:       mergedMeta.IsGuardian,
		BodyAnalyticsSpec: BodyAnalyticsSpec{
			NumInputImages:       numImages,
			ApprovalPolicy:       mergedMeta.ApprovalPolicy,
			SandboxMode:          mergedMeta.SandboxMode,
			SandboxNetworkAccess: mergedMeta.SandboxNetwork,
			AutoReviewEnabled:    mergedMeta.AutoReviewEnabled,
			HistoryInit:          mergedMeta.HistoryInit,
			ForkedFromThreadID:   mergedMeta.ForkedFromThreadID,
			ToolExposures:        exposures,
		},
	}
}

func shapeToolsAndRLite(
	d *jsonedit.Doc,
	body []byte,
	root gjson.Result,
	env InboundEnvelope,
	inboundHeaders map[string]string,
	threadID, canonicalTC string,
	profile ModelProfile,
	earlyGuardian, hasCodexTurnMeta bool,
) (atItem, normTopTools []byte, isRLite, keptTopTools bool) {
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
	rawLiteOff := explicitResponsesLiteDisabled(root, inboundHeaders) && !(env.PopulateDefaults && env.EmulateClient && !hasCodexTurnMeta)
	forcedLiteOff := !hasAT && toolsHasHostedWebSearch(effectiveTools)
	explicitLiteOff := rawLiteOff || forcedLiteOff
	explicitLiteOn := !explicitLiteOff && explicitResponsesLiteEnabled(root, inboundHeaders)
	inferredLite := !explicitLiteOff && (hasAT ||
		(profile.UseResponsesLite && root.Get("reasoning").IsObject() && strings.EqualFold(strings.TrimSpace(root.Get("reasoning.context").Str), "all_turns")))

	useRLite := false
	if env.PopulateDefaults && !explicitLiteOff {
		atItem, useRLite = maybeEnableAutoRLite(d, toolsField, threadID, canonicalTC, hasAT, hasInputFile, earlyGuardian, profile)
	}
	isRLite = !explicitLiteOff && (useRLite || inferredLite || explicitLiteOn)
	if (!useRLite || earlyGuardian) && effectiveTools.IsArray() {
		keptTopTools = true
		if normTools, ok := normalizeResponsesAPITools(body, effectiveTools, isRLite); ok {
			d.Replace(effectiveTools, normTools)
			normTopTools = normTools
		}
	}
	return atItem, normTopTools, isRLite, keptTopTools
}

func maybeEnableAutoRLite(
	d *jsonedit.Doc, toolsField gjson.Result, threadID, canonicalTC string,
	hasAT, hasInputFile, earlyGuardian bool, profile ModelProfile,
) ([]byte, bool) {
	if hasAT {
		if !earlyGuardian {
			d.Delete("tools")
		}
		return nil, true
	}
	if !canAutoEnableRLitePreScanned(toolsField, canonicalTC, hasInputFile, profile) {
		return nil, false
	}
	builtAT, ok := buildRLiteAdditionalTools(toolsField, threadID)
	if !ok {
		return nil, false
	}
	if !earlyGuardian {
		d.Delete("tools")
	}
	return builtAT, true
}

func stripAndApplyTransportFields(d *jsonedit.Doc, root gjson.Result, ws, emulateClient, addDelivery bool, reasoningSummary string) {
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
	applyStreamOptions(d, root, emulateClient, addDelivery, reasoningSummary)
}
