package wiredisguise

import (
	"cmp"
	"encoding/json"
	"strconv"
	"strings"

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
}

// BodyAnalyticsSpec carries post-rewrite turn configuration and tool registration facts
// synchronized with outbound wire metadata for OTLP and analytics-events telemetry.
type BodyAnalyticsSpec struct {
	NumInputImages       int
	WorkspaceKind        string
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
	if ids.DropOrphanSubagent {
		subHint, earlyGuardian = "", false
	}
	serviceTier, err := ResolveServiceTier(root.Get("service_tier"), model, profile, earlyGuardian || env.IsGuardian)
	if err != nil {
		return nil, BodyInfo{}, err
	}
	applyServiceTier(d, serviceTier)

	atItem, normTopTools, isRLite, keptTopTools := shapeToolsAndRLite(
		d, body, root, env, inboundHeaders, ids.ThreadID, canonicalTC, profile, earlyGuardian,
	)
	reasoningEffort, reasoningSummary := sanitizeAndApplyReasoningAndText(
		d, root, profile, env.PopulateDefaults, isRLite, hasCodexTurnMeta,
	)

	ws := env.WebSocket
	prewarm := ws && root.Get("generate").Type == gjson.False
	cues := scanInboundBodyCues(root)
	ids.hasWorkspaceCue, ids.bodySandboxMode = cues.hasWorkspaceCue, cues.bodySandboxMode
	ids.allowHistoricalItemTs = env.HasHistory
	if ids.LockedHistoryInit == "" && isResumedOrForkedHistoryInit(env.HistoryInit) {
		ids.LockedHistoryInit = env.HistoryInit
	}
	mergedMeta := mergeClientMetadata(cm, inboundHeaders, ids, model, reasoningEffort, isRLite, nowMs, ws, prewarm)
	if isResumedOrForkedHistoryInit(mergedMeta.HistoryInit) {
		ids.allowHistoricalItemTs = true
	}
	if mergedMeta.IsGuardian {
		d.Delete("service_tier")
		serviceTier = ""
	}
	stripAndApplyTransportFields(d, root, ws, env.EmulateClient, env.PopulateDefaults, reasoningSummary)

	inField := root.Get("input")
	devPrefix := extractBaseInstructionsItem(d, body, root, inField, ids, prewarm, isRLite, profile.SupportsReasoningEffortUpdates)
	finalInput := rewriteAndBuildFinalInput(body, inField, atItem, devPrefix, ids, prewarm, isRLite, env.EmulateClient, profile)
	if inField.Exists() {
		d.Replace(inField, []byte("null"))
	} else {
		d.Set("input", []byte("null"))
	}

	d.Set("store", []byte("false"))
	d.Set("stream", []byte("true"))
	normalizeParallelToolCalls(d, root.Get("parallel_tool_calls"), isRLite)
	rewriteInclude(d, root.Get("include"))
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
			WorkspaceKind:        mergedMeta.WorkspaceKind,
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
	earlyGuardian bool,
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
	forcedLiteOff := !hasAT && toolsHasHostedWebSearch(effectiveTools)
	explicitLiteOff := explicitResponsesLiteDisabled(root, inboundHeaders) || forcedLiteOff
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

func extractBaseInstructionsItem(
	d *jsonedit.Doc,
	src []byte,
	root, inField gjson.Result,
	ids TurnIdentity,
	prewarm, responsesLite, supportsEffortUpdates bool,
) []byte {
	instr := root.Get("instructions")
	if !instr.Exists() {
		return nil
	}
	d.Delete("instructions")
	if instr.Type != gjson.String || instr.Str == "" {
		return nil
	}
	cleaned := scrubDeveloperText(instr.Str)
	if cleaned == "" || (cleaned != instr.Str && strings.TrimSpace(cleaned) == "") {
		return nil
	}
	if isOfficialCodexBaseInstructions(cleaned) {
		msgID := "msg_" + ThreadContentUUIDv5(ids.ThreadID, []byte(cleaned))
		ptRaw := marshalMessagePassthroughJSON("", 0, false, []string{"model.base_instructions"}, []json.RawMessage{provenanceHarnessJSON}, responsesLite)
		return roleMessageItemWithPassthrough("developer", cleaned, msgID, ptRaw)
	}
	firstTurnID := resolveFirstInputTurnID(src, inField, ids, prewarm, supportsEffortUpdates)
	effIDs := ids
	if ts := uuidV7TimestampMs(firstTurnID); ts >= minPlausibleUUIDv7Ms {
		effIDs.TurnTimestampMs, effIDs.NowMs = ts, ts
	}
	itemTsMs := threadItemTimestampMs(effIDs, 0)
	if inField.IsArray() {
		if planned, ok := planInputItemTimestamps(src, inField.Array(), ids); ok && len(planned) > 0 && planned[0] >= minPlausibleUUIDv7Ms {
			itemTsMs = min(itemTsMs, max(minPlausibleUUIDv7Ms, planned[0]-1))
		}
	}
	msgID := "msg_" + SaltedEntityUUIDv7ForCaller(ids.Salt, ids.UserID, ids.ApiKeyID, "msg_instr:"+bodyDigestSeed([]byte(cleaned)), itemTsMs, ids.NowMs)
	ptRaw := buildDeveloperTextPassthroughJSON(cleaned, firstTurnID, itemTsMs, responsesLite)
	return roleMessageItemWithPassthrough("developer", cleaned, msgID, ptRaw)
}
