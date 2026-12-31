package persona

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/fieldcheck"
)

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
	RequireProxy            bool    `json:"require_proxy"`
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

// EffectiveRequireProxy reports whether accounts without a proxy may not connect at all.
func (s *Settings) EffectiveRequireProxy() bool { return s != nil && s.RequireProxy }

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
	"turn_pool_size":            fieldcheck.Integer().Range(0, codexprim.MaxTurnPoolSize),
	"turn_ttl_minutes":          fieldcheck.Integer().Range(codexprim.MinTurnTTLMinutes, codexprim.MaxSessionTTLMinutes),
	"native_websocket":          fieldcheck.Bool(),
	"ws_max_connections":        fieldcheck.Integer().Range(1, codexprim.MaxWSMaxConnections),
	"telemetry_enabled":         fieldcheck.Bool(),
	"encrypted_rectify_enabled": fieldcheck.Bool(),
	"auto_reset_enabled":        fieldcheck.Bool(),
	"auto_reset_threshold_dir":  fieldcheck.String().OneOf("", ThresholdDirGTE, ThresholdDirLTE),
	"auto_reset_days":           fieldcheck.Number().Range(0, MaxAutoResetDays),
	"auto_credits_enabled":      fieldcheck.Bool(),
	"require_proxy":             fieldcheck.Bool(),
}

// ParseAndValidateSettings canonicalizes alias keys, validates rawJSON against SettingsRules, trims
// outer whitespace on string fields, verifies RFC 9110 header safety, and returns the
// resolved Settings plus normalized JSON (non-nil only when the input had to be changed).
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
	aliasChanged := normalizeSettingsFieldAliases(m)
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
	unmarshalSrc := raw
	if aliasChanged || trimmed {
		if canonBytes, mErr := json.Marshal(m); mErr == nil {
			unmarshalSrc = canonBytes
		}
	}
	s := DefaultSettings()
	if err := json.Unmarshal(unmarshalSrc, s); err != nil {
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
	if !aliasChanged && !trimmed && !autoChanged {
		return s, nil, nil
	}
	norm, err := json.Marshal(m)
	if err != nil {
		return nil, nil, err
	}
	return s, norm, nil
}

// normalizeSettingsFieldAliases renames alias keys and drops the read-only fields that GET
// /api/v1/settings echoes. An alias only fills in an absent canonical key, so an explicit ""
// (reset to the built-in default) always wins over the echoed values.
func normalizeSettingsFieldAliases(m map[string]any) bool {
	changed := false
	for _, r := range [...][2]string{
		{"configured_user_agent", "user_agent"},
		{"configured_originator", "originator"},
		{"default_user_agent", "user_agent"},
		{"default_originator", "originator"},
		{"native_websocket_enabled", "native_websocket"},
	} {
		aliasVal, hasAlias := m[r[0]]
		if !hasAlias {
			continue
		}
		if _, hasCanonical := m[r[1]]; !hasCanonical {
			m[r[1]] = aliasVal
		}
		delete(m, r[0])
		changed = true
	}
	return changed
}
