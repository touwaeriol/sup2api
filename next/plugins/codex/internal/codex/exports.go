// Package codex is the minimal host adapter of the sub2api-next Codex plugin,
// delegating account management and OAuth/reset routes to internal/account and
// single-pass client wire simulation + distributed telemetry to internal/clientsim.
package codex

import (
	acctpkg "github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/account"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/clientsim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/wiredisguise"
)

const (
	// Version is the Codex plugin package version (manifest.json "version").
	Version = "0.8.10"
	// OfficialVersion is the official codex-rs release version emulated on the wire.
	OfficialVersion = persona.OfficialVersion
	// Originator and LegacyOriginator expose default originator values.
	Originator       = persona.DefaultOriginator
	LegacyOriginator = persona.LegacyOriginator

	// Account types (manifest accountTypes[].id) and built-in platform id.
	TypeDevice = acctpkg.TypeDevice
	TypeOAuth  = acctpkg.TypeOAuth
	PlatformID = "openai"

	// Upstream and converted client protocols.
	ProtocolResponses   = wiredisguise.ProtocolResponses
	ProtocolResponsesWS = wiredisguise.ProtocolResponsesWS
	ProtocolChat        = wiredisguise.ProtocolChat
	ProtocolImages      = wiredisguise.ProtocolImages

	// Official codex-rs 0.179.0 wire header constants.
	WebSocketBeta               = wiredisguise.WebSocketBeta
	OfficialBetaFeatures        = wiredisguise.OfficialBetaFeatures
	OfficialExclude             = wiredisguise.OfficialExclude
	OfficialExcludeStreamFields = wiredisguise.OfficialExcludeStreamFields

	// Loopback bridge and outbound auxiliary header keys.
	WSMaxConnsHeader    = wiredisguise.WSMaxConnsHeader
	ObsCtxHeader        = wiredisguise.ObsCtxHeader
	WSObsCtxMetadataKey = wiredisguise.WSObsCtxMetadataKey
	CookieHeader        = wiredisguise.CookieHeader

	// Built-in test and image-driving model defaults.
	ImageChatModel   = clientsim.ImageChatModel
	DefaultTestModel = clientsim.DefaultTestModel

	// Default service roots and public Codex OAuth client constants.
	DefaultAuthBase        = acctpkg.DefaultAuthBase
	DefaultChatGPTBase     = acctpkg.DefaultChatGPTBase
	CodexClientID          = acctpkg.CodexClientID
	CodexRedirectURI       = acctpkg.CodexRedirectURI
	CodexScope             = acctpkg.CodexScope
	RefreshReasonProactive = acctpkg.RefreshReasonProactive

	// Agent-freeze and automation route constants.
	DefaultAgentPath       = acctpkg.DefaultAgentPath
	AutomationDefaultsPath = acctpkg.AutomationDefaultsPath
	AutomationSummaryPath  = acctpkg.AutomationSummaryPath
	FrozenUserAgentField   = acctpkg.FrozenUserAgentField
	AutoLimitClearPrefix   = acctpkg.AutoLimitClearPrefix
)

var (
	// UserAgent is the built-in User-Agent matching codex-rs get_codex_user_agent().
	UserAgent = persona.DefaultUserAgent
	// PassHeaders lists manifest passHeaders cleared when omitted so raw client headers never leak.
	PassHeaders = wiredisguise.PassHeaders
	// DefaultEndpoints are the production OpenAI auth and ChatGPT roots.
	DefaultEndpoints = acctpkg.DefaultEndpoints
	// FreezeAgent and UnfreezeAgent pin or roll back default User-Agent and installation_id.
	FreezeAgent   = acctpkg.FreezeAgent
	UnfreezeAgent = acctpkg.UnfreezeAgent
)

// Public type aliases preserved for main.go, cmd/codex-freeze-agent, and integration tests.
type (
	Endpoints                 = acctpkg.Endpoints
	Settings                  = persona.Settings
	DefaultAgent              = acctpkg.DefaultAgent
	DeviceStartResponse       = acctpkg.DeviceStartResponse
	DevicePollResponse        = acctpkg.DevicePollResponse
	CodexStartResponse        = acctpkg.CodexStartResponse
	CodexExchangeResponse     = acctpkg.CodexExchangeResponse
	ResetCredit               = acctpkg.ResetCredit
	ResetCreditsResponse      = acctpkg.ResetCreditsResponse
	ResetConsumeResponse      = acctpkg.ResetConsumeResponse
	ResetCount                = acctpkg.ResetCount
	ResetSummaryResponse      = acctpkg.ResetSummaryResponse
	AutomationDefaults        = acctpkg.AutomationDefaults
	AccountAutomationPolicy   = acctpkg.AccountAutomationPolicy
	CreditsSnapshot           = acctpkg.CreditsSnapshot
	AutoHistoryEntry          = acctpkg.AutoHistoryEntry
	AccountAutomationSummary  = acctpkg.AccountAutomationSummary
	AutomationSummaryResponse = acctpkg.AutomationSummaryResponse
)
