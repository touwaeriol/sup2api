// Package codex is the thin sub2api-next Codex Hub platform adapter plugin,
// forwarding HTTP/WebSocket /v1/responses, /v1/images/{generations,edits},
// quota queries, OAuth/device-code/key authorization, and rate-limit resets
// to an external codex-hub service using per-account cxh_ak_... keys.
package codex

import (
	acctpkg "github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/account"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
)

const (
	// Version is the Codex plugin package version (manifest.json "version").
	Version = "0.9.11"
	// OfficialVersion is the official codex-rs release version emulated by codex-hub.
	OfficialVersion = "0.180.0"

	// Account types (manifest accountTypes[].id) and built-in platform id.
	TypeDevice = acctpkg.TypeDevice
	TypeOAuth  = acctpkg.TypeOAuth
	PlatformID = "openai"

	// Upstream and converted client protocols.
	ProtocolResponses   = "openai.responses"
	ProtocolResponsesWS = "openai.responses_ws"
	ProtocolChat        = "openai.chat"
	ProtocolImages      = "openai.images"

	// Built-in test and native image generation model defaults.
	DefaultImageModel = "gpt-image-2"
	DefaultTestModel  = "gpt-6.3-astra"
	DefaultTestPrompt = "Reply with OK only."

	// Codex Hub internal relay metadata headers (stripped by codex-hub before OpenAI).
	HeaderHubRequestID          = "x-codex-hub-request-id"
	HeaderHubClientProtocol     = "x-codex-hub-client-protocol"
	HeaderHubSessionFingerprint = "x-codex-hub-session-fingerprint"
	HeaderHubUpstreamModel      = "x-codex-hub-upstream-model"
	HeaderHubEndpoint           = "x-codex-hub-endpoint"
	HeaderHubAPIKeyID           = "x-codex-hub-api-key-id"
	HeaderHubUserID             = "x-codex-hub-user-id"
	HeaderHubWSInit             = "x-codex-hub-ws-init"
	HeaderHubIsProbe            = "x-codex-hub-is-probe"
	HeaderHubGatewaySig         = "x-codex-hub-gateway-sig"
	HeaderHubGatewaySigV2       = "x-codex-hub-gateway-sig-v2"

	// Admin route path constants.
	HubTestPath            = acctpkg.HubTestPath
	HubSettingsRoutePath   = acctpkg.HubSettingsRoutePath
	DefaultAgentPath       = acctpkg.DefaultAgentPath
	AccountRemotePath      = acctpkg.AccountRemotePath
	KeyVerifyPath          = acctpkg.KeyVerifyPath
	AutomationDefaultsPath = acctpkg.AutomationDefaultsPath
	AutomationSummaryPath  = acctpkg.AutomationSummaryPath
	AutoLimitClearPrefix   = acctpkg.AutoLimitClearPrefix
)

// PassHeaders lists the inbound client headers declared in manifest.json passHeaders.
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

// HubIdentity is what the shared hub client knows codex-hub by.
var HubIdentity = persona.HubIdentity

// Public type aliases preserved for main.go and integration tests.
type (
	Settings                  = persona.Settings
	DefaultAgent              = acctpkg.DefaultAgent
	Credentials               = acctpkg.Credentials
	DeviceStartResponse       = acctpkg.DeviceStartResponse
	DevicePollResponse        = acctpkg.DevicePollResponse
	CodexStartResponse        = acctpkg.CodexStartResponse
	CodexExchangeResponse     = acctpkg.CodexExchangeResponse
	KeyVerifyResponse         = acctpkg.KeyVerifyResponse
	ResetCredit               = acctpkg.ResetCredit
	ResetCreditsResponse      = acctpkg.ResetCreditsResponse
	ResetConsumeResponse      = acctpkg.ResetConsumeResponse
	ResetCount                = acctpkg.ResetCount
	ResetSummaryResponse      = acctpkg.ResetSummaryResponse
	Subscription              = acctpkg.Subscription
	SubscriptionSummary       = acctpkg.SubscriptionSummaryResponse
	AutomationDefaults        = acctpkg.AutomationDefaults
	AccountAutomationPolicy   = acctpkg.AccountAutomationPolicy
	CreditsSnapshot           = acctpkg.CreditsSnapshot
	AutoHistoryEntry          = acctpkg.AutoHistoryEntry
	AccountAutomationSummary  = acctpkg.AccountAutomationSummary
	AutomationSummaryResponse = acctpkg.AutomationSummaryResponse
	HubRemoteSettingsView     = acctpkg.HubRemoteSettingsView
	HubSettingsRouteResponse  = acctpkg.HubSettingsRouteResponse
	RemoteAccountView         = acctpkg.RemoteAccountView
	AccountRemoteResponse     = acctpkg.AccountRemoteResponse
)
