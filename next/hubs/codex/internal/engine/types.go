// Package engine implements the single-instance Codex 0.180.0 wire simulation,
// OAuth PKCE & Device Code flows, singleflight token refresh, quota/reset-credit
// management, and 0ms in-memory + Valkey-persisted LocalHost runtime.
package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/account"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/clientsim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/wiredisguise"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

const (
	OfficialVersion              = persona.OfficialVersion
	DefaultOriginator            = persona.DefaultOriginator
	DesktopOriginator            = persona.DesktopOriginator
	TUIOriginator                = persona.TUIOriginator
	DefaultAuthBase              = account.DefaultAuthBase
	DefaultChatGPTBase           = account.DefaultChatGPTBase
	TypeOAuth                    = account.TypeOAuth
	TypeDevice                   = account.TypeDevice
	DefaultImageModel            = clientsim.DefaultImageModel
	DefaultNativeTestModel       = clientsim.DefaultNativeTestModel
	DefaultNativeTestPrompt      = clientsim.DefaultNativeTestPrompt
	DefaultNativeImageTestPrompt = clientsim.DefaultNativeImageTestPrompt
	CodexClientID                = account.CodexClientID
	CodexRedirectURI             = account.CodexRedirectURI
	CodexScope                   = account.CodexScope
	RefreshReasonProactive       = account.RefreshReasonProactive
	ProtocolResponses            = wiredisguise.ProtocolResponses
	ProtocolResponsesWS          = wiredisguise.ProtocolResponsesWS
	ProtocolChat                 = wiredisguise.ProtocolChat
	ProtocolImages               = wiredisguise.ProtocolImages

	HeaderRateLimitShield    = "X-Codex-Hub-Rate-Limit-Shield"
	RateLimitShieldAutoReset = "auto_reset_inflight"
)

type (
	Endpoints               = account.Endpoints
	Settings                = persona.Settings
	DefaultAgent            = account.DefaultAgent
	ResetCredit             = account.ResetCredit
	CreditsSnapshot         = account.CreditsSnapshot
	AutoHistoryEntry        = account.AutoHistoryEntry
	AutomationDefaults      = account.AutomationDefaults
	AccountAutomationPolicy = account.AccountAutomationPolicy
	WSHandshakeLineage      = clientsim.WSHandshakeLineage
	RequestParamError       = wiredisguise.RequestParamError
)

// IsFedRAMP reports whether idToken marks a FedRAMP ChatGPT account.
func IsFedRAMP(idToken string) bool { return account.IsFedRAMP(idToken) }

// NewUUIDv4 generates a random RFC 9562 UUIDv4 string.
func NewUUIDv4() string { return codexprim.NewUUIDv4() }

// IsValidUUIDv4 reports whether s is a valid canonical RFC 9562 UUIDv4.
func IsValidUUIDv4(s string) bool { return codexprim.IsValidUUIDv4(s) }

// NormalizePlanType canonicalizes ChatGPT plan identifiers.
func NormalizePlanType(s string) string { return codexprim.NormalizePlanType(s) }

// AccountInstallationID derives a per-process salted UUIDv4 fallback installation ID for id.
func AccountInstallationID(id int64) string { return codexprim.AccountInstallationID(id) }

// FormatDesktopUserAgent formats an official Codex Desktop User-Agent string.
func FormatDesktopUserAgent(osLabel, arch, term string) string {
	return persona.FormatDesktopUserAgent(osLabel, arch, term)
}

// DefaultLinuxClientIdentity returns the deterministic official Linux · CLI identity for installationID.
func DefaultLinuxClientIdentity(installationID string) (originator, userAgent string) {
	return persona.DefaultLinuxClientIdentity(installationID)
}

func resolveWSFrameLineageOverride(handshake *WSHandshakeLineage, matchTurn1 bool) *wiredisguise.LineageOverride {
	ov := handshake.ToLineageOverride(matchTurn1)
	if ov != nil && !matchTurn1 && ov.WindowID == "" && handshake != nil && handshake.WindowID != "" {
		ov.WindowNumber = handshake.WindowNumber
		ov.WindowID = handshake.WindowID
	}
	return ov
}

// DistributedLocker provides optional Valkey-backed distributed mutual exclusion across instances.
type DistributedLocker interface {
	TryLock(ctx context.Context, name string, ttl time.Duration) (unlock func(context.Context), ok bool, err error)
	AcquireLock(ctx context.Context, name, owner string, ttl time.Duration) (ok bool, err error)
	RenewLock(ctx context.Context, name, owner string, ttl time.Duration) (ok bool, err error)
	ReleaseLock(ctx context.Context, name, owner string) error
}

// DurableKVEntry represents one persisted KV record preloaded from Valkey DB 1.
type DurableKVEntry struct {
	Namespace string
	Key       string
	Value     []byte
	ExpiresAt time.Time
}

// PersistenceKV hooks LocalHost's in-memory KV store to durable Valkey DB 1 storage
// for runtime namespaces/prefixes (`cli:*`, `thr:*`, `tel:*`, `otel:*`, `resp:*`, `auto_reset`, `auto_history`).
type PersistenceKV interface {
	LoadAll(ctx context.Context) ([]DurableKVEntry, error)
	Set(ctx context.Context, namespace, key string, value []byte, ttl time.Duration) error
	Delete(ctx context.Context, namespace, key string) error
}

// IsDurableKVEntry reports whether (namespace, key) should write through to PersistenceKV.
// Plaintext `cli:auth:*` secrets and transient per-process `cli:ws:*` WS connection budgets
// inside `"telemetry"` stay RAM-only.
func IsDurableKVEntry(namespace, key string) bool {
	ns := strings.TrimSpace(namespace)
	k := strings.TrimSpace(key)
	switch ns {
	case account.KVAutoResetNamespace, account.KVAutoHistoryNamespace:
		return k != ""
	case simstate.Namespace:
		if strings.HasPrefix(k, "cli:auth:") || strings.HasPrefix(k, "cli:ws:") {
			return false
		}
		return strings.HasPrefix(k, "cli:") ||
			strings.HasPrefix(k, "thr:") ||
			strings.HasPrefix(k, "tel:") ||
			strings.HasPrefix(k, "otel:") ||
			strings.HasPrefix(k, "resp:")
	default:
		return false
	}
}

// OAuthSessionStore optionally persists transient OAuth PKCE and Device Code login sessions.
// When nil in Config, Engine stores sessions in LocalHost.KV().
type OAuthSessionStore interface {
	SaveOAuthSession(ctx context.Context, kind, sessionID string, payload []byte, ttl time.Duration) error
	LoadOAuthSession(ctx context.Context, kind, sessionID string) ([]byte, bool, error)
	DeleteOAuthSession(ctx context.Context, kind, sessionID string) error
}

// AccountCredentials holds decrypted OpenAI OAuth tokens and identity metadata for one GPT account.
type AccountCredentials = account.Credentials

// AccountRuntimeInfo carries the runtime state, decrypted credentials, proxy, and automation policy
// of one GPT account in codex-hub.
type AccountRuntimeInfo struct {
	ID                      int64              `json:"id"`
	Name                    string             `json:"name,omitempty"`
	AuthType                string             `json:"auth_type"`
	Status                  string             `json:"status,omitempty"`
	StatusReason            string             `json:"status_reason,omitempty"`
	Enabled                 *bool              `json:"enabled,omitempty"`
	Email                   string             `json:"email,omitempty"`
	ChatGPTAccountID        string             `json:"chatgpt_account_id,omitempty"`
	PlanType                string             `json:"plan_type,omitempty"`
	SubscriptionActiveUntil string             `json:"subscription_active_until,omitempty"`
	InstallationID          string             `json:"installation_id,omitempty"`
	Originator              string             `json:"originator,omitempty"`
	UserAgent               string             `json:"user_agent,omitempty"`
	PinUserAgentVersion     bool               `json:"pin_user_agent_version,omitempty"`
	ProxyURL                string             `json:"proxy_url,omitempty"`
	Credentials             AccountCredentials `json:"credentials"`
	AutoResetMode           string             `json:"auto_reset_mode,omitempty"`
	AutoResetThresholdDir   string             `json:"auto_reset_threshold_dir,omitempty"`
	AutoResetDays           *float64           `json:"auto_reset_days,omitempty"`
	AutoCreditsMode         string             `json:"auto_credits_mode,omitempty"`
}

// NormalizeAccountType canonicalizes auth_type values ("oauth", "device", "codex_oauth", "codex_device").
func NormalizeAccountType(authType string) string {
	switch strings.ToLower(strings.TrimSpace(authType)) {
	case "device", TypeDevice:
		return TypeDevice
	default:
		return TypeOAuth
	}
}

func isStatusEnabled(rawStatus string) bool {
	st := strings.ToLower(strings.TrimSpace(rawStatus))
	return st == "" || st == "active" || st == "cooldown" || st == "rate_limited"
}

func resolveHostAccountStatus(rawStatus string) string {
	if isStatusEnabled(rawStatus) {
		return "active"
	}
	return "error"
}

// IsEnabled reports whether background work (scheduled refresh, telemetry residency) runs for the account.
// It never gates client calls.
func (a AccountRuntimeInfo) IsEnabled() bool {
	if a.Enabled != nil {
		return *a.Enabled
	}
	return isStatusEnabled(a.Status)
}

// ResolvedCredentials merges top-level AccountRuntimeInfo metadata overrides onto a.Credentials.
func (a AccountRuntimeInfo) ResolvedCredentials() AccountCredentials {
	c := a.Credentials
	c.Email = cmp.Or(strings.TrimSpace(c.Email), strings.TrimSpace(a.Email))
	c.ChatGPTAccountID = cmp.Or(strings.TrimSpace(c.ChatGPTAccountID), strings.TrimSpace(a.ChatGPTAccountID))
	c.PlanType = codexprim.NormalizePlanType(cmp.Or(c.PlanType, a.PlanType))
	c.SubscriptionActiveUntil = cmp.Or(strings.TrimSpace(c.SubscriptionActiveUntil), strings.TrimSpace(a.SubscriptionActiveUntil))
	c.InstallationID = cmp.Or(strings.TrimSpace(c.InstallationID), strings.TrimSpace(a.InstallationID))
	c.Originator = cmp.Or(strings.TrimSpace(c.Originator), strings.TrimSpace(a.Originator))
	c.UserAgent = cmp.Or(strings.TrimSpace(c.UserAgent), strings.TrimSpace(a.UserAgent))
	if a.PinUserAgentVersion {
		c.PinUserAgentVersion = true
	}
	if c.InstallationID == "" && a.ID > 0 {
		c.InstallationID = codexprim.AccountInstallationID(a.ID)
	}
	return c
}

// SettingsJSON encodes per-account automation overrides into canonical JSON for account.Service.
func (a AccountRuntimeInfo) SettingsJSON() string {
	m := make(map[string]any, 4)
	if v := strings.TrimSpace(a.AutoResetMode); v != "" {
		m["auto_reset_mode"] = v
	}
	if v := strings.TrimSpace(a.AutoResetThresholdDir); v != "" {
		m["auto_reset_threshold_dir"] = v
	}
	if a.AutoResetDays != nil {
		m["auto_reset_days"] = *a.AutoResetDays
	}
	if v := strings.TrimSpace(a.AutoCreditsMode); v != "" {
		m["auto_credits_mode"] = v
	}
	if len(m) == 0 {
		return "{}"
	}
	b, _ := json.Marshal(m)
	return string(b)
}

// ToProtoAccount converts AccountRuntimeInfo into a *pluginv1.Account for clientsim and account helpers.
func (a AccountRuntimeInfo) ToProtoAccount() *pluginv1.Account {
	creds := a.ResolvedCredentials()
	credsBytes, _ := json.Marshal(creds)
	en := a.IsEnabled()
	st := resolveHostAccountStatus(a.Status)
	out := &pluginv1.Account{
		Id:              a.ID,
		Name:            a.Name,
		Platform:        "openai",
		Type:            NormalizeAccountType(a.AuthType),
		CredentialsJson: string(credsBytes),
		SettingsJson:    a.SettingsJSON(),
		Properties: &pluginv1.AccountProperties{
			Status:      st,
			Schedulable: en,
		},
	}
	if prx := parseProxyURLToProto(a.ProxyURL); prx != nil {
		out.Proxy = prx
	}
	return out
}

func parseProxyURLToProto(raw string) *pluginv1.AccountProxy {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		return nil
	}
	u, err := url.Parse(clean)
	if err != nil || u.Hostname() == "" {
		return nil
	}
	port, _ := strconv.Atoi(u.Port())
	if port <= 0 {
		switch strings.ToLower(u.Scheme) {
		case "https":
			port = 443
		case "socks5", "socks5h":
			port = 1080
		default:
			port = 80
		}
	}
	var user, pass string
	if u.User != nil {
		user = u.User.Username()
		pass, _ = u.User.Password()
	}
	return &pluginv1.AccountProxy{
		Protocol: strings.ToLower(cmp.Or(u.Scheme, "http")),
		Host:     u.Hostname(),
		Port:     int32(port),
		Username: user,
		Password: pass,
	}
}

// TokenRefreshUpdate carries refreshed OAuth token and identity fields to persist in store.
type TokenRefreshUpdate struct {
	AccountID               int64
	UsedRefreshToken        string // what the refresh was made with
	Credentials             AccountCredentials
	TokenExpiresAt          *time.Time
	Email                   string
	ChatGPTAccountID        string
	PlanType                string
	SubscriptionActiveUntil string
	SubscriptionVerifiedAt  *time.Time
	InstallationID          string
}

// QuotaSnapshotUpdate carries passive or active quota, reset-credit, Credits, and plan observations.
type QuotaSnapshotUpdate struct {
	ObservedAt            time.Time
	PlanType              string
	PlanVerifiedAt        *time.Time
	Quota5hPercent        *float64
	Quota5hResetAt        *time.Time
	Quota7dPercent        *float64
	Quota7dResetAt        *time.Time
	ResetCreditsAvailable *int
	ResetCreditsUpdatedAt *time.Time
	CreditsHasCredits     *bool
	CreditsUnlimited      *bool
	CreditsBalance        *string
	ClearAutoLimitReason  bool
}

// AccountBackend abstracts account persistence so Engine remains completely decoupled from internal/store.
type AccountBackend interface {
	GetAccount(ctx context.Context, accountID int64) (*AccountRuntimeInfo, error)
	ListAccounts(ctx context.Context) ([]AccountRuntimeInfo, error)
	ListExpiringAccounts(ctx context.Context, before time.Time) ([]AccountRuntimeInfo, error)
	// SaveRefreshedCredentials and MarkRefreshRejected follow the conditions of hubcore.TokenBackend.
	SaveRefreshedCredentials(ctx context.Context, update TokenRefreshUpdate) error
	MarkRefreshRejected(ctx context.Context, accountID int64, usedRefreshToken, reason string) error
	UpdateQuotaSnapshot(ctx context.Context, accountID int64, snap QuotaSnapshotUpdate) error
}
