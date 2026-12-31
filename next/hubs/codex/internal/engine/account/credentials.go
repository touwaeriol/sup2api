// Package account implements Codex account credentials, JWT identity claims,
// PKCE and Device Code helpers, token refresh response parsing, quota parsing,
// rate-limit reset credits, automation policies/shields, and error classification.
package account

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
)

const (
	// TypeDevice and TypeOAuth are the Codex plugin account types.
	TypeDevice = "codex_device"
	TypeOAuth  = "codex_oauth"

	// DefaultAuthBase and DefaultChatGPTBase are the production service roots.
	DefaultAuthBase    = "https://auth.openai.com"
	DefaultChatGPTBase = "https://chatgpt.com"

	// CodexClientID, CodexRedirectURI, and CodexScope match codex-rs/login.
	CodexClientID    = "app_EMoamEEZ73f0CkXaXp7hrann"
	CodexRedirectURI = "http://127.0.0.1:1455/auth/callback"
	CodexScope       = "openid profile email offline_access api.connectors.read api.connectors.invoke"

	// RefreshReasonProactive matches RefreshReason::ProactiveExpiry in codex-rs.
	RefreshReasonProactive = "proactive_expiry"

	// FedRAMPHeader marks requests belonging to FedRAMP ChatGPT accounts.
	FedRAMPHeader = "x-openai-fedramp"

	// MaskedSecret is the placeholder used for unchanged stored secrets.
	MaskedSecret = "******"
)

// DefaultAgent describes the effective default outbound User-Agent.
type DefaultAgent struct {
	UserAgent string `json:"user_agent"`
}

// Endpoints holds the OpenAI issuer root and ChatGPT backend root (without trailing slash).
type Endpoints struct {
	Auth    string
	ChatGPT string
}

// DefaultEndpoints are the production OpenAI auth and ChatGPT roots.
var DefaultEndpoints = Endpoints{Auth: DefaultAuthBase, ChatGPT: DefaultChatGPTBase}

// Normalized returns Endpoints with trailing slashes stripped and defaults applied when empty.
func (ep Endpoints) Normalized() Endpoints {
	auth := strings.TrimRight(strings.TrimSpace(ep.Auth), "/")
	if auth == "" {
		auth = DefaultAuthBase
	}
	chatgpt := strings.TrimRight(strings.TrimSpace(ep.ChatGPT), "/")
	if chatgpt == "" {
		chatgpt = DefaultChatGPTBase
	}
	return Endpoints{Auth: auth, ChatGPT: chatgpt}
}

// KnownAccountType reports whether typ is one of the Codex account types.
func KnownAccountType(typ string) bool {
	return typ == TypeDevice || typ == TypeOAuth
}

// Credentials is the unified Codex account credential payload.
type Credentials struct {
	AccessToken             string `json:"access_token"`
	RefreshToken            string `json:"refresh_token,omitempty"`
	IDToken                 string `json:"id_token,omitempty"`
	ExpiresAt               int64  `json:"expires_at,omitempty"`
	Email                   string `json:"email,omitempty"`
	PlanType                string `json:"plan_type,omitempty"`
	ChatGPTAccountID        string `json:"chatgpt_account_id,omitempty"`
	InstallationID          string `json:"installation_id,omitempty"`
	UserAgent               string `json:"user_agent,omitempty"`
	Originator              string `json:"originator,omitempty"`
	PinUserAgentVersion     bool   `json:"pin_user_agent_version,omitempty"`
	SubscriptionActiveUntil string `json:"subscription_active_until,omitempty"`
}

// EffectiveInstallationID returns c.InstallationID when set, or the deterministic
// per-account UUIDv4 fallback derived from accountID.
func (c Credentials) EffectiveInstallationID(accountID int64) string {
	if id := strings.TrimSpace(c.InstallationID); id != "" {
		return id
	}
	return codexprim.AccountInstallationID(accountID)
}

// ResolveAgent resolves c's outbound User-Agent and Originator against settings.
func (c Credentials) ResolveAgent(settings *persona.Settings) persona.Agent {
	var sUA, sOrig string
	if settings != nil {
		sUA = settings.UserAgent
		sOrig = settings.Originator
	}
	return persona.ResolveAgentForInstallation(c.UserAgent, c.Originator, c.PinUserAgentVersion, sUA, sOrig, c.InstallationID)
}

type rawCredentialsWire struct {
	AccessToken         string          `json:"access_token"`
	RefreshToken        string          `json:"refresh_token"`
	IDToken             string          `json:"id_token"`
	ExpiresAt           json.RawMessage `json:"expires_at"`
	Email               string          `json:"email"`
	PlanType            string          `json:"plan_type"`
	ChatGPTAccountID    string          `json:"chatgpt_account_id"`
	InstallationID      string          `json:"installation_id"`
	UserAgent           string          `json:"user_agent"`
	Originator          string          `json:"originator"`
	PinUserAgentVersion bool            `json:"pin_user_agent_version"`
	SubscriptionActive  string          `json:"subscription_active_until"`
}

// ParseCredentials parses stored account credentials JSON, trimming string fields
// and canonicalizing PlanType.
func ParseCredentials(raw string) (Credentials, error) {
	if strings.TrimSpace(raw) == "" {
		return Credentials{}, nil
	}
	var wire rawCredentialsWire
	err := json.Unmarshal([]byte(raw), &wire)
	c := Credentials{
		AccessToken:             strings.TrimSpace(wire.AccessToken),
		RefreshToken:            strings.TrimSpace(wire.RefreshToken),
		IDToken:                 strings.TrimSpace(wire.IDToken),
		ExpiresAt:               parseFlexibleInt64(wire.ExpiresAt),
		Email:                   strings.TrimSpace(wire.Email),
		PlanType:                codexprim.NormalizePlanType(wire.PlanType),
		ChatGPTAccountID:        strings.TrimSpace(wire.ChatGPTAccountID),
		InstallationID:          strings.TrimSpace(wire.InstallationID),
		UserAgent:               strings.TrimSpace(wire.UserAgent),
		Originator:              strings.TrimSpace(wire.Originator),
		PinUserAgentVersion:     wire.PinUserAgentVersion,
		SubscriptionActiveUntil: NormalizeSubscriptionTime(wire.SubscriptionActive),
	}
	return c, err
}

func parseFlexibleInt64(raw json.RawMessage) int64 {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return 0
	}
	var n int64
	if err := json.Unmarshal(trimmed, &n); err == nil {
		return n
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err == nil {
		v, _ := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
		return v
	}
	return 0
}
