package persona

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/fieldcheck"
)

// Agent holds the resolved outbound User-Agent and Originator client headers.
type Agent struct {
	UserAgent  string
	Originator string
}

// SetHeaders writes a's User-Agent and Originator headers into h and returns h.
func (a Agent) SetHeaders(h map[string]string) map[string]string {
	if h == nil {
		h = make(map[string]string, 2)
	}
	h["User-Agent"] = a.UserAgent
	h["Originator"] = a.Originator
	return h
}

// ResolveAgent resolves an account's outbound (User-Agent, Originator) pair
// from account credentials, version-pin flag, plugin settings, and built-in defaults.
func ResolveAgent(acctUA, acctOrig string, pinVersion bool, settingsUA, settingsOrig string) Agent {
	resolvedAcctUA := ExplicitUserAgentWithPin(acctUA, pinVersion)
	ua := cmp.Or(resolvedAcctUA, ExplicitUserAgentWithPin(settingsUA, false), DefaultUserAgent)
	orig := cmp.Or(
		ExplicitOriginator(acctOrig, ua),
		FirstPartyOriginatorFromUserAgent(resolvedAcctUA),
		ExplicitOriginator(settingsOrig, ua),
		FirstPartyOriginatorFromUserAgent(ua),
		DefaultOriginator,
	)
	return Agent{
		UserAgent:  ua,
		Originator: orig,
	}
}

// ExplicitUserAgent resolves a stored User-Agent without version pinning.
func ExplicitUserAgent(v string) string {
	return ExplicitUserAgentWithPin(v, false)
}

// ExplicitUserAgentWithPin resolves a stored User-Agent, treating former host
// defaults as unset and auto-upgrading unpinned first-party versions to OfficialVersion.
func ExplicitUserAgentWithPin(v string, pinned bool) string {
	trimmed := strings.TrimSpace(v)
	if trimmed == "" || IsLegacyDefaultUserAgent(trimmed) {
		return ""
	}
	return UpgradeFirstPartyUserAgent(trimmed, pinned)
}

// ExplicitOriginator resolves a stored originator, treating former default
// "codex_cli_rs" as unset unless userAgent still explicitly names "codex_cli_rs/...".
func ExplicitOriginator(v, userAgent string) string {
	trimmed := strings.TrimSpace(v)
	if trimmed == LegacyOriginator && !strings.HasPrefix(userAgent, LegacyOriginator+"/") {
		return ""
	}
	return trimmed
}

// IsFirstPartyOriginator reports whether orig is an official OpenAI first-party
// Codex originator, matching codex-rs/login/src/auth/default_client.rs:143-152
// and codex-rs/exec/src/lib.rs:308 ("codex_exec").
func IsFirstPartyOriginator(orig string) bool {
	switch orig {
	case "codex-tui",
		"Codex Desktop",
		"Codex CLI",
		"codex_cli_rs",
		"codex_vscode",
		"codex_exec",
		"codex_atlas",
		"codex_chatgpt_desktop":
		return true
	default:
		return strings.HasPrefix(orig, "Codex ") && strings.TrimSpace(orig[len("Codex "):]) != ""
	}
}

// FirstPartyOriginatorFromUserAgent extracts the leading originator from ua
// when ua matches the official User-Agent grammar and names a first-party client.
func FirstPartyOriginatorFromUserAgent(ua string) string {
	orig, _, _, _, _, ok := codexprim.ParseOfficialUserAgent(ua)
	if !ok || !IsFirstPartyOriginator(orig) {
		return ""
	}
	return orig
}

// UpgradeFirstPartyUserAgent advances older or prerelease first-party Codex
// User-Agents to OfficialVersion unless pinned is true, preserving CalVer suffixes.
func UpgradeFirstPartyUserAgent(ua string, pinned bool) string {
	if pinned {
		return ua
	}
	orig, ver, sys, term, suffix, ok := codexprim.ParseOfficialUserAgent(ua)
	if !ok || !IsFirstPartyOriginator(orig) || !isOlderOrPrereleaseCodexVersion(ver, OfficialVersion) {
		return ua
	}
	out := orig + "/" + OfficialVersion + " (" + sys + ") " + term
	if suffix != "" {
		if client, cver, hasSemi := strings.Cut(suffix, ";"); hasSemi && strings.TrimSpace(cver) == ver {
			out += " (" + strings.TrimSpace(client) + "; " + OfficialVersion + ")"
		} else {
			out += " (" + suffix + ")"
		}
	}
	return out
}

func isOlderOrPrereleaseCodexVersion(ver, target string) bool {
	maj, minVer, pat, hasPre, ok := parseCodexSemver(ver)
	if !ok {
		return false
	}
	tMaj, tMin, tPat, tHasPre, ok := parseCodexSemver(target)
	if !ok {
		return false
	}
	if maj != tMaj {
		return maj < tMaj
	}
	if minVer != tMin {
		return minVer < tMin
	}
	if pat != tPat {
		return pat < tPat
	}
	return hasPre && !tHasPre
}

func parseCodexSemver(v string) (major, minor, patch int, hasPrerelease, ok bool) {
	coreVer, pre, hasPre := strings.Cut(strings.TrimSpace(v), "-")
	if hasPre && pre == "" {
		return 0, 0, 0, false, false
	}
	parts := strings.Split(coreVer, ".")
	if len(parts) != 3 {
		return 0, 0, 0, false, false
	}
	maj, err1 := strconv.Atoi(parts[0])
	minVer, err2 := strconv.Atoi(parts[1])
	pat, err3 := strconv.Atoi(parts[2])
	if err1 != nil || err2 != nil || err3 != nil || maj < 0 || minVer < 0 || pat < 0 {
		return 0, 0, 0, false, false
	}
	return maj, minVer, pat, hasPre, true
}

// Settings holds validated Codex plugin settings.
type Settings struct {
	UserAgent               string  `json:"user_agent"`
	Originator              string  `json:"originator"`
	SessionPoolSize         int     `json:"session_pool_size"`
	SessionTTLMinutes       int     `json:"session_ttl_minutes"`
	TurnPoolSize            int     `json:"turn_pool_size"`
	TurnTTLMinutes          int     `json:"turn_ttl_minutes"`
	NativeWebSocket         bool    `json:"native_websocket"`
	WSMaxConnections        int     `json:"ws_max_connections"`
	TelemetryEnabled        bool    `json:"telemetry_enabled"`
	EncryptedRectifyEnabled bool    `json:"encrypted_rectify_enabled"`
	AutoResetEnabled        bool    `json:"auto_reset_enabled"`
	AutoResetThresholdDir   string  `json:"auto_reset_threshold_dir"`
	AutoResetDays           float64 `json:"auto_reset_days"`
	AutoCreditsEnabled      bool    `json:"auto_credits_enabled"`
}

// DefaultSettings returns a new Settings populated with official defaults.
func DefaultSettings() *Settings {
	return &Settings{
		SessionPoolSize:         codexprim.DefaultSessionPoolSize,
		SessionTTLMinutes:       codexprim.DefaultSessionTTLMinutes,
		TurnPoolSize:            codexprim.DefaultTurnPoolSize,
		TurnTTLMinutes:          codexprim.DefaultTurnTTLMinutes,
		NativeWebSocket:         true,
		WSMaxConnections:        codexprim.DefaultWSMaxConnections,
		TelemetryEnabled:        true,
		EncryptedRectifyEnabled: true,
		AutoResetThresholdDir:   ThresholdDirGTE,
		AutoResetDays:           DefaultAutoResetDays,
	}
}

// EffectiveNativeWebSocket reports whether native Responses WebSocket is enabled.
func (s *Settings) EffectiveNativeWebSocket() bool { return s == nil || s.NativeWebSocket }

// EffectiveTelemetryEnabled reports whether telemetry and multi-node state sync are enabled.
func (s *Settings) EffectiveTelemetryEnabled() bool { return s == nil || s.TelemetryEnabled }

// EffectiveEncryptedRectifyEnabled reports whether the transport bridge may strip
// encrypted content the account cannot decrypt and resend the request.
func (s *Settings) EffectiveEncryptedRectifyEnabled() bool {
	return s == nil || s.EncryptedRectifyEnabled
}

// EffectiveWSMaxConnections returns the effective per-account WebSocket connection cap.
func (s *Settings) EffectiveWSMaxConnections() int {
	if s == nil || s.WSMaxConnections < 1 {
		return codexprim.DefaultWSMaxConnections
	}
	return s.WSMaxConnections
}

// SessionPoolValues returns the effective session pool size and TTL in minutes.
func (s *Settings) SessionPoolValues() (poolSize, ttlMinutes int) {
	if s == nil {
		return codexprim.DefaultSessionPoolSize, codexprim.DefaultSessionTTLMinutes
	}
	ttl := s.SessionTTLMinutes
	if ttl < codexprim.MinSessionTTLMinutes {
		ttl = codexprim.DefaultSessionTTLMinutes
	}
	return s.SessionPoolSize, ttl
}

// TurnPoolValues returns the effective root-turn pool size and TTL in minutes.
func (s *Settings) TurnPoolValues() (poolSize, ttlMinutes int) {
	if s == nil {
		return codexprim.DefaultTurnPoolSize, codexprim.DefaultTurnTTLMinutes
	}
	ttl := s.TurnTTLMinutes
	if ttl < codexprim.MinTurnTTLMinutes {
		ttl = codexprim.DefaultTurnTTLMinutes
	}
	return s.TurnPoolSize, ttl
}

// SettingsRules defines the server-side fieldcheck schema for Codex plugin settings.
var SettingsRules = fieldcheck.Fields{
	"user_agent":                fieldcheck.String(),
	"originator":                fieldcheck.String(),
	"session_pool_size":         fieldcheck.Integer().Range(0, codexprim.MaxSessionPoolSize),
	"session_ttl_minutes":       fieldcheck.Integer().Range(codexprim.MinSessionTTLMinutes, codexprim.MaxSessionTTLMinutes),
	"turn_pool_size":            fieldcheck.Integer().Range(0, codexprim.MaxSessionPoolSize),
	"turn_ttl_minutes":          fieldcheck.Integer().Range(codexprim.MinTurnTTLMinutes, codexprim.MaxSessionTTLMinutes),
	"native_websocket":          fieldcheck.Bool(),
	"ws_max_connections":        fieldcheck.Integer().Range(1, codexprim.MaxWSMaxConnections),
	"telemetry_enabled":         fieldcheck.Bool(),
	"encrypted_rectify_enabled": fieldcheck.Bool(),
	"auto_reset_enabled":        fieldcheck.Bool(),
	"auto_reset_threshold_dir":  fieldcheck.String().OneOf("", ThresholdDirGTE, ThresholdDirLTE),
	"auto_reset_days":           fieldcheck.Number().Range(0, MaxAutoResetDays),
	"auto_credits_enabled":      fieldcheck.Bool(),
}

// ParseAndValidateSettings validates rawJSON against SettingsRules, trims outer
// whitespace on string fields, verifies RFC 9110 header safety, and returns the
// resolved Settings plus normalized JSON (non-nil only when trimming modified input).
func ParseAndValidateSettings(rawJSON []byte) (*Settings, json.RawMessage, error) {
	invalidJSON := func() error {
		return fieldcheck.Check(nil).Add("", "invalid_json", "settings must be a JSON object / 设置必须是 JSON 对象").Err()
	}
	raw := bytes.TrimSpace(rawJSON)
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return nil, nil, invalidJSON()
	}
	trimmed := false
	for k, v := range m {
		if str, ok := v.(string); ok {
			if clean := strings.TrimSpace(str); clean != str {
				m[k] = clean
				trimmed = true
			}
		}
	}
	if err := fieldcheck.Check(SettingsRules, m).Err(); err != nil {
		return nil, nil, err
	}
	for _, k := range []string{"user_agent", "originator"} {
		if str, ok := m[k].(string); ok && !codexprim.IsValidHeaderValue(str) {
			msg := k + " must not contain control characters / " + k + " 不能包含控制字符"
			return nil, nil, fieldcheck.Check(nil).Add(k, "pattern", msg).Err()
		}
	}
	if ua, ok := m["user_agent"].(string); ok && ExplicitUserAgent(ua) != "" && !codexprim.IsLinuxUserAgent(ua) {
		return nil, nil, fieldcheck.Check(nil).Add("user_agent", "linux_only", LinuxOnlyUserAgentMessage).Err()
	}
	s := DefaultSettings()
	if err := json.Unmarshal(raw, s); err != nil {
		var te *json.UnmarshalTypeError
		if errors.As(err, &te) && te.Field != "" {
			p := strings.ReplaceAll(te.Field, ".", "/")
			msg := fmt.Sprintf("%s cannot be stored as %s (%s) / %s 的值无法存为 %s", p, te.Type, te.Value, p, te.Type)
			return nil, nil, fieldcheck.Check(nil).Add(p, "type", msg).Err()
		}
		return nil, nil, invalidJSON()
	}
	if ua, ok := m["user_agent"].(string); ok {
		s.UserAgent = ua
	}
	if orig, ok := m["originator"].(string); ok {
		s.Originator = orig
	}
	autoChanged, err := applyAutomationSettings(s, m)
	if err != nil {
		return nil, nil, err
	}
	if !trimmed && !autoChanged {
		return s, nil, nil
	}
	norm, err := json.Marshal(m)
	if err != nil {
		return nil, nil, err
	}
	return s, norm, nil
}
