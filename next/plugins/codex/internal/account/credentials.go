// Package account implements Codex account credentials, JWT identity claims,
// Device Code and PKCE Sign in with Codex login flows, token refresh, quota
// parsing, rate-limit reset credits, automation policies/shields, error
// classification, and agent freezing.
package account

import (
	"bytes"
	"encoding/json"
	"math"
	"strconv"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/paramoverride"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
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

	// MaskedSecret is the placeholder core sends back for unchanged stored secrets.
	MaskedSecret = "******"
)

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

// KnownAccountType reports whether typ is one of the Codex plugin's account types.
func KnownAccountType(typ string) bool {
	return typ == TypeDevice || typ == TypeOAuth
}

// Credentials is the unified Codex account credential payload persisted in sub2api
// and returned by both Device Code and Sign in with Codex login flows.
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
	return persona.ResolveAgent(c.UserAgent, c.Originator, c.PinUserAgentVersion, sUA, sOrig)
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

// AccountCredentials validates acc's type and parses its usable access_token credentials.
func AccountCredentials(acc *pluginv1.Account) (Credentials, error) {
	if typ := acc.GetType(); !KnownAccountType(typ) {
		return Credentials{}, status.Errorf(codes.FailedPrecondition, "account %d: unsupported account type %q", acc.GetId(), typ)
	}
	c, err := ParseCredentials(acc.GetCredentialsJson())
	if err != nil {
		return c, status.Errorf(codes.InvalidArgument, "account %d: parse credentials: %v", acc.GetId(), err)
	}
	if c.AccessToken == "" {
		return c, status.Errorf(codes.FailedPrecondition, "account %d has no access_token; authorize it again / 账号没有 access_token，请重新授权", acc.GetId())
	}
	return c, nil
}

// ValidateCredentials checks and normalizes submitted account credentials and settings.
func ValidateCredentials(in *pluginv1.ValidateCredentialsRequest) *pluginv1.ValidateCredentialsResponse {
	typ := in.GetAccountType()
	if !KnownAccountType(typ) {
		return invalidCredField("account_type", "unsupported", "unsupported account type "+strconv.Quote(typ)+" / 不支持的账号类型")
	}
	var m credMap
	if err := json.Unmarshal([]byte(orEmptyObject(in.GetCredentialsJson())), &m); err != nil || m == nil {
		return invalidCredField("access_token", "invalid", "credentials must be a JSON object / 凭证必须是 JSON 对象")
	}
	normSettings, badSettings := ValidateAccountSettings(in.GetSettingsJson())
	if badSettings != nil {
		return badSettings
	}
	changed := m.trimStrings()
	if bad := m.checkStrings(); bad != nil {
		return bad
	}
	expChanged, bad := m.normalizeExpiresAt()
	if bad != nil {
		return bad
	}
	filled := m.fillIdentity()
	planChanged := m.normalizePlanField()
	subChanged := m.normalizeSubscriptionField()
	instFilled := m.fillInstallationID()
	out := &pluginv1.ValidateCredentialsResponse{NormalizedSettingsJson: normSettings}
	if changed || expChanged || filled || planChanged || subChanged || instFilled {
		b, _ := json.Marshal(m)
		out.NormalizedCredentialsJson = string(b)
	}
	return out
}

type credMap map[string]any

const subscriptionUntilField = "subscription_active_until"

var (
	optionalStringCredFields = []string{"refresh_token", "id_token", "email", "chatgpt_account_id", "plan_type", "installation_id", subscriptionUntilField}
	agentHeaderCredFields    = []string{"user_agent", "originator"}
)

func (m credMap) str(k string) (string, bool) {
	v, present := m[k]
	if !present || v == nil {
		return "", true
	}
	s, ok := v.(string)
	return s, ok
}

func (m credMap) trimStrings() bool {
	changed := false
	for k, v := range m {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != s {
			m[k] = strings.TrimSpace(s)
			changed = true
		}
	}
	return changed
}

func (m credMap) checkStrings() *pluginv1.ValidateCredentialsResponse {
	at, ok := m.str("access_token")
	if !ok {
		return invalidCredField("access_token", "pattern", "access_token must be a string / access_token 必须是字符串")
	}
	if at == "" {
		return invalidCredField("access_token", "required", "access_token is required: authorize the account first / 请先完成授权以获取 access_token")
	}
	for _, k := range optionalStringCredFields {
		v, ok := m.str(k)
		if !ok {
			return invalidCredField(k, "pattern", k+" must be a string / "+k+" 必须是字符串")
		}
		if k == "installation_id" && v != "" && !codexprim.IsUUIDv4(v) {
			return invalidCredField("installation_id", "pattern", "installation_id must be a valid UUID v4 / installation_id 必须是合法的 UUID v4")
		}
		if k == subscriptionUntilField && v != "" && NormalizeSubscriptionTime(v) == "" {
			return invalidCredField(k, "pattern", k+" must be an RFC 3339 time / "+k+" 必须是 RFC 3339 时间")
		}
	}
	if k, code, msg := m.agentError(); k != "" {
		return invalidCredField(k, code, msg)
	}
	if v, present := m["pin_user_agent_version"]; present && v != nil {
		if _, ok := v.(bool); !ok {
			return invalidCredField("pin_user_agent_version", "pattern", "pin_user_agent_version must be a boolean / pin_user_agent_version 必须是布尔值")
		}
	}
	return nil
}

func (m credMap) agentError() (k, code, msg string) {
	for _, k := range agentHeaderCredFields {
		v, ok := m.str(k)
		if !ok {
			return k, "pattern", k + " must be a string / " + k + " 必须是字符串"
		}
		if !paramoverride.ValidHeaderValue(v) {
			return k, "pattern", k + " must not contain control characters / " + k + " 不能包含控制字符"
		}
		if k == "user_agent" && persona.ExplicitUserAgent(v) != "" && !codexprim.IsLinuxUserAgent(v) {
			return k, "linux_only", persona.LinuxOnlyUserAgentMessage
		}
	}
	return "", "", ""
}

func (m credMap) normalizeExpiresAt() (changed bool, bad *pluginv1.ValidateCredentialsResponse) {
	const msg = "expires_at must be Unix seconds / expires_at 必须是 Unix 秒"
	switch v := m["expires_at"].(type) {
	case nil:
		return false, nil
	case float64:
		if v < 0 || v != math.Trunc(v) || v >= math.MaxInt64 {
			return false, invalidCredField("expires_at", "pattern", msg)
		}
		return false, nil
	case string:
		if v == "" {
			delete(m, "expires_at")
			return true, nil
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			return false, invalidCredField("expires_at", "pattern", msg)
		}
		m["expires_at"] = n
		return true, nil
	default:
		return false, invalidCredField("expires_at", "pattern", msg)
	}
}

func (m credMap) fillIdentity() bool {
	idt, _ := m.str("id_token")
	at, _ := m.str("access_token")
	if idt == MaskedSecret {
		idt = ""
	}
	if at == MaskedSecret {
		at = ""
	}
	if idt == "" && at == "" {
		return false
	}
	id := ParseJWTIdentity(idt, at)
	changed := false
	fill := func(k, v string) {
		if cur, _ := m.str(k); cur == "" && v != "" {
			m[k] = v
			changed = true
		}
	}
	fill("email", id.Email)
	fill("plan_type", id.PlanType)
	fill("chatgpt_account_id", id.AccountID)
	cur, _ := m.str(subscriptionUntilField)
	if idt != "" {
		if id.SubscriptionActiveUntil != "" && cur != id.SubscriptionActiveUntil {
			m[subscriptionUntilField] = id.SubscriptionActiveUntil
			changed = true
		}
	} else if id.SubscriptionActiveUntil != "" && newerSubscriptionTime(cur, id.SubscriptionActiveUntil) != cur {
		m[subscriptionUntilField] = id.SubscriptionActiveUntil
		changed = true
	}
	return changed
}
