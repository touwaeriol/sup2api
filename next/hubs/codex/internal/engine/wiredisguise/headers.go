package wiredisguise

import (
	"cmp"
	"strconv"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
)

const (
	// ProtocolResponses, ProtocolResponsesWS, ProtocolChat, and ProtocolImages
	// identify the upstream and converted client protocols served by the Codex plugin.
	ProtocolResponses   = "openai.responses"
	ProtocolResponsesWS = "openai.responses_ws"
	ProtocolChat        = "openai.chat"
	ProtocolImages      = "openai.images"

	// OfficialBetaFeatures, OfficialExclude, OfficialExcludeStreamFields, and WebSocketBeta
	// match codex-rs/core/src/client.rs (0.180.0).
	OfficialBetaFeatures        = "remote_compaction_v2"
	OfficialExclude             = "tools,usage.attribution"
	OfficialExcludeStreamFields = "delta.sequence_number,reasoning.added.encrypted_content"
	WebSocketBeta               = "responses_websockets=2026-02-06"

	// Internal loopback bridge and outbound header keys.
	WSMaxConnsHeader    = "x-sub2api-codex-ws-max-conns"
	ObsCtxHeader        = "x-sub2api-codex-obs-ctx"
	WSObsCtxMetadataKey = "__sub2api_obs_ctx"
	// RectifyEncryptedHeader set to "1" lets the bridge strip undecryptable
	// encrypted content and resend; the bridge removes it before the upstream.
	RectifyEncryptedHeader = "x-sub2api-codex-rectify-encrypted"
	// ImageStreamHeader asks sub2api-codex-cli to frame a 2xx Codex
	// /backend-api/codex/images/{generations,edits} JSON reply as OpenAI
	// image_generation.completed / image_edit.completed SSE; stripped before upstream.
	ImageStreamHeader = "x-sub2api-codex-image-stream"
	CookieHeader      = "cookie"
	FedRAMPHeader     = "x-openai-fedramp"
)

// PassHeaders lists manifest passHeaders cleared when omitted so raw client headers never leak.
var PassHeaders = []string{
	"session-id",
	"thread-id",
	"x-codex-window-id",
	"x-codex-turn-metadata",
	"x-codex-turn-state",
	"x-codex-parent-thread-id",
	"x-openai-subagent",
	"x-openai-memgen-request",
	"x-openai-internal-codex-responses-lite",
	"x-codex-guardian",
	"x-claude-code-session-id",
	"x-claude-code-parent-session-id",
	"x-claude-code-parent-agent-id",
	"x-claude-code-request-class",
	"x-client-request-id",
	"x-codex-routing-hint",
	"x-codex-image-turn-id",
}

// HeaderAuthInput carries the account credentials fields required to construct
// outbound /backend-api/codex/responses HTTP or WebSocket headers.
type HeaderAuthInput struct {
	AccessToken            string
	ChatGPTAccountID       string
	IsFedRAMP              bool
	AccountRoutingOverride string
}

func setValidHeader(h map[string]string, key, val string) {
	if val != "" && codexprim.IsValidHeaderValue(val) {
		h[key] = val
	}
}

// RoutingHint formats x-codex-routing-hint matching ModelClient::build_routing_hint_header.
func RoutingHint(model, serviceTier string) string {
	model = strings.TrimSpace(model)
	if model == "" {
		return ""
	}
	if tier := strings.TrimSpace(serviceTier); tier != "" {
		return "model=" + model + ";tier=" + tier
	}
	return "model=" + model
}

func buildBaseCodexHeaders(auth HeaderAuthInput, agent persona.Agent, accept string) map[string]string {
	effOriginator := cmp.Or(agent.Originator, persona.DefaultOriginator)
	effUserAgent := cmp.Or(agent.UserAgent, persona.DefaultUserAgent)
	resolvedVer := codexprim.WholeClientVersion(persona.ResolvePersona(effUserAgent, effOriginator, persona.OfficialVersion).AppVersion)
	h := map[string]string{
		"authorization": "Bearer " + auth.AccessToken,
		"originator":    effOriginator,
		"user-agent":    effUserAgent,
		"version":       resolvedVer,
		"accept":        accept,
		"content-type":  "application/json",
	}
	if auth.ChatGPTAccountID != "" {
		h["chatgpt-account-id"] = auth.ChatGPTAccountID
	}
	if auth.IsFedRAMP {
		h[FedRAMPHeader] = "true"
	}
	if ro := strings.TrimSpace(auth.AccountRoutingOverride); ro != "" && !strings.EqualFold(ro, "NO_CONSTRAINT") {
		setValidHeader(h, "x-openai-account-routing-override", ro)
	}
	return h
}

// BuildResponsesHeaders constructs the full header map of an official codex-rs
// HTTP POST /backend-api/codex/responses request with version aligned to agent's persona.
func BuildResponsesHeaders(auth HeaderAuthInput, agent persona.Agent, ids TurnIdentity, info BodyInfo) map[string]string {
	headerSessionID := cmp.Or(ids.HeaderSessionID, ids.SessionID)
	h := buildBaseCodexHeaders(auth, agent, "text/event-stream")
	h["session-id"] = headerSessionID
	h["thread-id"] = ids.ThreadID
	h["x-client-request-id"] = ids.ThreadID
	if !strings.EqualFold(info.Subagent, "memory_consolidation") {
		h["x-codex-window-id"] = ids.WindowID
	}
	if info.RequestKind != "memory" {
		h["x-codex-beta-features"] = OfficialBetaFeatures
	}
	h["x-codex-turn-metadata"] = info.TurnMeta
	h["x-codex-exclude"] = OfficialExclude
	h["x-codex-exclude-stream-fields"] = OfficialExcludeStreamFields
	setValidHeader(h, "x-codex-installation-id", ids.InstallationID)
	if info.IsGuardian {
		h["x-codex-guardian"] = "reviewer"
	} else {
		setValidHeader(h, "x-codex-routing-hint", RoutingHint(info.Model, info.ServiceTier))
	}
	setValidHeader(h, "x-openai-subagent", info.Subagent)
	setValidHeader(h, "x-codex-parent-thread-id", info.ParentThreadID)
	turnState := info.TurnState
	if ids.SuppressInboundTurnState {
		turnState = strings.TrimSpace(ids.ReplayTurnState)
	}
	setValidHeader(h, "x-codex-turn-state", turnState)
	if info.MemgenRequest {
		h["x-openai-memgen-request"] = "true"
	}
	if info.ResponsesLite {
		h["x-openai-internal-codex-responses-lite"] = "true"
	}
	setValidHeader(h, CookieHeader, info.CookieHeader)
	setValidHeader(h, ObsCtxHeader, info.ObsCtxHeader)
	if info.RectifyEncrypted {
		h[RectifyEncryptedHeader] = "1"
	}
	return h
}

// BuildWSHandshakeHeaders constructs the official WebSocket HTTP Upgrade headers,
// deleting HTTP-only headers (including x-codex-turn-state, which rides inside
// client_metadata on WS response.create frames per [P2] F-3).
func BuildWSHandshakeHeaders(
	auth HeaderAuthInput,
	agent persona.Agent,
	ids TurnIdentity,
	info BodyInfo,
	wsMaxConns int,
) map[string]string {
	h := BuildResponsesHeaders(auth, agent, ids, info)
	for _, k := range []string{"accept", "content-type", "x-codex-turn-state", "x-openai-internal-codex-responses-lite", RectifyEncryptedHeader} {
		delete(h, k)
	}
	h["openai-beta"] = WebSocketBeta
	effMax := wsMaxConns
	if effMax < 1 {
		effMax = codexprim.DefaultWSMaxConnections
	}
	h[WSMaxConnsHeader] = cmp.Or(info.WSMaxConnsOverride, strconv.Itoa(effMax))
	return h
}

// SanitizeStaleWSInboundHeaders drops stale HTTP-Upgrade x-codex-turn-metadata and
// x-codex-turn-state headers on subsequent WebSocket frames continuing a known response.
func SanitizeStaleWSInboundHeaders(inboundHeaders map[string]string, ws bool, rawBody []byte, hasKnownPrevResp bool) map[string]string {
	if !ws || !hasKnownPrevResp || len(rawBody) == 0 || len(inboundHeaders) == 0 {
		return inboundHeaders
	}
	out := make(map[string]string, len(inboundHeaders))
	for k, v := range inboundHeaders {
		if strings.EqualFold(k, "x-codex-turn-metadata") || strings.EqualFold(k, "x-codex-turn-state") {
			continue
		}
		out[k] = v
	}
	return out
}
