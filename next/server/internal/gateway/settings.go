package gateway

import (
	"context"
	"database/sql"
	"encoding/json"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/snapshot"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store/model"
)

const (
	settingsKeyGateway = protocol.SettingsGateway
	settingsKeySticky  = protocol.SettingsSticky

	settingsTTL = 10 * time.Second

	// maxHookTimeout caps any hook call, including a manifest timeoutMs
	// (CONTRACTS §20.1). The admin default for hooks without timeoutMs has
	// its own, lower ceiling (maxDefaultHookTimeoutMs).
	maxHookTimeout = 30 * time.Second
)

// GatewaySettings is the "gateway" row of the settings table (CONTRACTS §8).
type GatewaySettings struct {
	MaxAttempts           int `json:"max_attempts"`
	PlatformCallTimeoutMs int `json:"platform_call_timeout_ms"`
	DefaultHookTimeoutMs  int `json:"default_hook_timeout_ms"`
	// PlatformHotpathTimeoutMs bounds the PlatformService calls that are part
	// of serving one gateway request rather than of a hook:
	// ResolveModel and EstimateUsage (before scheduling).
	//
	// It used to be default_hook_timeout_ms, which was wrong in both
	// directions: an administrator widening the hook default for one slow
	// hook also widened a hot-path RPC that has nothing to do with it, and
	// tightening the hook default tightened that RPC too. The two have no
	// reason to move together.
	PlatformHotpathTimeoutMs int `json:"platform_hotpath_timeout_ms"`
	// A request finding its account full queues for it
	// (docs/GATEWAY-CONCURRENCY-DESIGN.md §3). Sticky: its session's bound
	// account. Fallback: the least loaded candidate when all are full. 0 for
	// either number turns that queue off. The fallback queue is off by
	// default (user decision 2026-12-22): a request without a bound account
	// gets 429 at once when every candidate is full; only a bound sticky
	// request waits. Waiters are served first come first served across nodes;
	// a sticky request that finds the queue full or waits out
	// QueueStickyWaitSeconds gets 429, keeping its binding, whatever the
	// rule's on_failure.
	QueueStickyMaxWaiting   int `json:"queue_sticky_max_waiting"`
	QueueStickyWaitSeconds  int `json:"queue_sticky_wait_seconds"`
	QueueFallbackMaxWaiting int `json:"queue_fallback_max_waiting"`
	QueueFallbackWaitSecond int `json:"queue_fallback_wait_seconds"`
	// ClaudeMaxTokens is the built-in max_tokens override of the attempts
	// sent to Anthropic, off by default (claude_max_tokens.go). It replaces
	// claude_default_max_tokens, which a row may still hold and is ignored.
	ClaudeMaxTokens ClaudeMaxTokensRule `json:"claude_max_tokens"`
	// MediaDownloadMaxMB caps one media file the core downloads to inline it
	// into a request converted to Gemini (CONVERT-MATRIX §9.2).
	MediaDownloadMaxMB int `json:"media_download_max_mb"`
	// MaxRequestBodyMB is the one limit on a client request: the body of an
	// HTTP request and one WebSocket message. No endpoint, group or process
	// environment variable sets another, and it bounds nothing between the
	// core and a plugin (MaxRequestBodyBytes).
	MaxRequestBodyMB int `json:"max_request_body_mb"`
	// PluginAnswerIdleTimeoutMs is how long a plugin that writes the answer
	// (ExecuteStream) may send no frame while the core waits for its next
	// one; ConverterCallTimeoutMs bounds one call of a plugin's converter:
	// ParseRequest and BuildRequest as a whole, a reply's stream each time
	// the core waits for the plugin (convert/limit.go). 0, the default, is
	// no limit:
	// nothing times a plugin's own work unless the administrator says so
	// (CONTRACTS §112.16).
	PluginAnswerIdleTimeoutMs int `json:"plugin_answer_idle_timeout_ms"`
	ConverterCallTimeoutMs    int `json:"converter_call_timeout_ms"`
}

// StickySettings is the "sticky" row of the settings table.
type StickySettings struct {
	Enabled               bool `json:"enabled"`
	DefaultTTLSeconds     int  `json:"default_ttl_seconds"`
	KeepOnAccountDisabled bool `json:"keep_on_account_disabled"`
}

func defaultGatewaySettings() GatewaySettings {
	return GatewaySettings{MaxAttempts: 3, PlatformCallTimeoutMs: 2000, DefaultHookTimeoutMs: 300,
		PlatformHotpathTimeoutMs: 300, QueueStickyMaxWaiting: 8, QueueStickyWaitSeconds: 120,
		QueueFallbackMaxWaiting: 0, QueueFallbackWaitSecond: 0, MediaDownloadMaxMB: 64,
		MaxRequestBodyMB: 128}
}

// Accepted ranges of the gateway settings (CONTRACTS §14.4).
const (
	minMaxAttempts           = 1
	maxMaxAttempts           = 10
	minPlatformCallTimeoutMs = 100
	maxPlatformCallTimeoutMs = 30000
	minDefaultHookTimeoutMs  = 50
	maxDefaultHookTimeoutMs  = 2000
	// The hot-path RPCs share the hook default's range: one of them delays
	// every request to its endpoint, the other holds a usage record open, and
	// neither is a place to wait seconds.
	minPlatformHotpathTimeoutMs = 50
	maxPlatformHotpathTimeoutMs = 2000
	maxQueueWaiting             = 10000
	maxQueueWaitSeconds         = 600
	minMediaDownloadMaxMB       = 1
	maxMediaDownloadMaxMB       = 1024
	minMaxRequestBodyMB         = 1
	maxMaxRequestBodyMB         = 1024
	// The two plugin time limits: 0 (none), else within this range.
	minPluginTimeLimitMs = 1000
	maxPluginTimeLimitMs = 3600000
	// claude_max_tokens: the fallback key, its suggested value, and the caps
	// on the models (one override operation each), a name and a value.
	claudeDefaultKey         = "default"
	defaultClaudeMaxTokens   = 8192
	maxClaudeMaxTokensModels = core.MaxParamOverrideOperations
	maxClaudeMaxTokensName   = 200
	maxClaudeMaxTokens       = 1 << 20
)

func defaultStickySettings() StickySettings {
	return StickySettings{Enabled: true, DefaultTTLSeconds: 3600}
}

// normalized fills unset (<= 0) fields with the defaults and clamps the
// others into the accepted ranges, so a stored row written before the
// validation existed still yields usable values.
func (s GatewaySettings) normalized() GatewaySettings {
	d := defaultGatewaySettings()
	clamp := func(v, def, lo, hi int) int {
		switch {
		case v <= 0:
			return def
		case v < lo:
			return lo
		case v > hi:
			return hi
		}
		return v
	}
	s.MaxAttempts = clamp(s.MaxAttempts, d.MaxAttempts, minMaxAttempts, maxMaxAttempts)
	s.PlatformCallTimeoutMs = clamp(s.PlatformCallTimeoutMs, d.PlatformCallTimeoutMs, minPlatformCallTimeoutMs, maxPlatformCallTimeoutMs)
	s.DefaultHookTimeoutMs = clamp(s.DefaultHookTimeoutMs, d.DefaultHookTimeoutMs, minDefaultHookTimeoutMs, maxDefaultHookTimeoutMs)
	s.PlatformHotpathTimeoutMs = clamp(s.PlatformHotpathTimeoutMs, d.PlatformHotpathTimeoutMs,
		minPlatformHotpathTimeoutMs, maxPlatformHotpathTimeoutMs)
	// Unlike the fields above, 0 means something here (off): a row written
	// before these fields existed reads them as their defaults because the
	// row is decoded over defaultGatewaySettings.
	bound := func(v, hi int) int { return min(max(v, 0), hi) }
	s.QueueStickyMaxWaiting = bound(s.QueueStickyMaxWaiting, maxQueueWaiting)
	s.QueueStickyWaitSeconds = bound(s.QueueStickyWaitSeconds, maxQueueWaitSeconds)
	s.QueueFallbackMaxWaiting = bound(s.QueueFallbackMaxWaiting, maxQueueWaiting)
	s.QueueFallbackWaitSecond = bound(s.QueueFallbackWaitSecond, maxQueueWaitSeconds)
	s.MediaDownloadMaxMB = clamp(s.MediaDownloadMaxMB, d.MediaDownloadMaxMB, minMediaDownloadMaxMB, maxMediaDownloadMaxMB)
	s.MaxRequestBodyMB = clamp(s.MaxRequestBodyMB, d.MaxRequestBodyMB, minMaxRequestBodyMB, maxMaxRequestBodyMB)
	s.ClaudeMaxTokens = s.ClaudeMaxTokens.normalized()
	limit := func(v int) int {
		if v <= 0 {
			return 0
		}
		return min(max(v, minPluginTimeLimitMs), maxPluginTimeLimitMs)
	}
	s.PluginAnswerIdleTimeoutMs = limit(s.PluginAnswerIdleTimeoutMs)
	s.ConverterCallTimeoutMs = limit(s.ConverterCallTimeoutMs)
	return s
}

// pluginAnswerIdle is how long a plugin writing an answer may stay silent
// while the core waits for its next frame; 0 is no limit.
func (s GatewaySettings) pluginAnswerIdle() time.Duration {
	return time.Duration(s.PluginAnswerIdleTimeoutMs) * time.Millisecond
}

// ConverterCallTimeout bounds one call of a plugin's converter; 0 is no
// limit.
func (s GatewaySettings) ConverterCallTimeout() time.Duration {
	return time.Duration(s.ConverterCallTimeoutMs) * time.Millisecond
}

// mediaDownloadMaxBytes caps one media download (CONVERT-MATRIX §9.2).
func (s GatewaySettings) mediaDownloadMaxBytes() int64 {
	mb := s.MediaDownloadMaxMB
	if mb <= 0 {
		mb = defaultGatewaySettings().MediaDownloadMaxMB
	}
	return int64(mb) << 20
}

// MaxRequestBodyBytes is the request body limit in bytes: the largest client
// request body and WebSocket message the gateway reads. An unnormalised
// setting reads as the default.
func (s GatewaySettings) MaxRequestBodyBytes() int64 {
	mb := s.MaxRequestBodyMB
	if mb <= 0 {
		mb = defaultGatewaySettings().MaxRequestBodyMB
	}
	return int64(mb) << 20
}

// platformTimeout bounds one PlatformService.ClassifyError call (an upstream
// failure of a relay that did not wait) and the lookup of the client
// disconnect policy. It does not time Execute: nothing does.
func (s GatewaySettings) platformTimeout() time.Duration {
	return time.Duration(s.PlatformCallTimeoutMs) * time.Millisecond
}

// hotpathTimeout bounds one PlatformService.ResolveModel or
// PlatformService.EstimateUsage call: the RPCs before scheduling that belong
// to serving one gateway request but are not hooks. A zero or unnormalised setting falls back
// to the default instead of "no deadline".
func (s GatewaySettings) hotpathTimeout() time.Duration {
	ms := s.PlatformHotpathTimeoutMs
	if ms <= 0 {
		ms = defaultGatewaySettings().PlatformHotpathTimeoutMs
	}
	return time.Duration(ms) * time.Millisecond
}

func (s GatewaySettings) queueStickyWait() time.Duration {
	return time.Duration(s.QueueStickyWaitSeconds) * time.Second
}

func (s GatewaySettings) queueFallbackWait() time.Duration {
	return time.Duration(s.QueueFallbackWaitSecond) * time.Second
}

// queueing says whether a request may queue for an account at all.
func (s GatewaySettings) queueing() bool {
	return (s.QueueStickyMaxWaiting > 0 && s.QueueStickyWaitSeconds > 0) ||
		(s.QueueFallbackMaxWaiting > 0 && s.QueueFallbackWaitSecond > 0)
}

type settingsSnapshot struct {
	gateway          GatewaySettings
	sticky           StickySettings
	autoDisable      AutoDisableSettings
	scheduling       SchedulingSettings
	failurePolicy    *FailurePolicy
	failurePolicyErr error
}

// settingsSnapshotKeys are the settings rows of a settingsSnapshot.
var settingsSnapshotKeys = []string{failurePolicyKey, settingsKeyGateway, settingsKeySticky, settingsKeyAutoDisable, settingsKeyScheduling}

func defaultSettingsSnapshot() settingsSnapshot {
	return settingsSnapshot{gateway: defaultGatewaySettings(), sticky: defaultStickySettings(),
		autoDisable: defaultAutoDisableSettings(), scheduling: defaultSchedulingSettings()}
}

// settingsCache holds the gateway, sticky, auto-disable, scheduling and
// failure policy rows, read in one statement (snapshot.Value: refreshed in
// the background past settingsTTL; the config:changed broadcast invalidates
// it, and the next request waits for a new read).
type settingsCache struct {
	snap *snapshot.Value[settingsSnapshot]
	mu   sync.Mutex
	// override replaces the DB in tests.
	override *settingsSnapshot
}

func newSettingsCache(db *store.DB) *settingsCache {
	return &settingsCache{snap: snapshot.New("gateway settings", settingsTTL, func(ctx context.Context) (settingsSnapshot, error) {
		if db == nil {
			return defaultSettingsSnapshot(), nil
		}
		return loadSettingsSnapshot(ctx, db.Gorm)
	})}
}

func (c *settingsCache) invalidate() { c.snap.Invalidate() }

// get returns the snapshot. Before any read succeeded, a failed one serves
// the defaults of the rows it did not read, with failurePolicyErr when the
// failure policy is among them (the request then fails with 503).
func (c *settingsCache) get(ctx context.Context) settingsSnapshot {
	c.mu.Lock()
	o := c.override
	c.mu.Unlock()
	if o != nil {
		s := *o
		s.gateway, s.scheduling = s.gateway.normalized(), s.scheduling.normalized()
		return s
	}
	s, err := c.snap.Get(ctx)
	if err != nil && ctx.Err() != nil { // the caller left before the first read ended
		s = defaultSettingsSnapshot()
		s.failurePolicyErr = err
	}
	return s
}

// loadSettingsSnapshot reads the rows in one statement. When a row cannot
// be read or decoded it returns the error with the defaults of that row and
// the rows after it.
func loadSettingsSnapshot(ctx context.Context, q *gorm.DB) (settingsSnapshot, error) {
	s := defaultSettingsSnapshot()
	rows, err := settingValues(ctx, q, settingsSnapshotKeys)
	if err == nil {
		s.failurePolicy, err = decodeFailurePolicy(ctx, rows[failurePolicyKey])
	}
	if err != nil {
		s.failurePolicyErr = err
		return s, err
	}
	gw, err := decodeGatewaySettings(rows[settingsKeyGateway])
	if err != nil {
		return s, err
	}
	s.gateway = gw.normalized()
	if s.sticky, err = decodeStickySettings(rows[settingsKeySticky]); err != nil {
		return s, err
	}
	if s.autoDisable, err = decodeAutoDisableSettings(rows[settingsKeyAutoDisable]); err != nil {
		return s, err
	}
	s.scheduling, err = decodeSchedulingSettings(rows[settingsKeyScheduling])
	return s, err
}

// settingValues reads the documents of the settings rows keys in one
// statement; a key without a row is absent.
func settingValues(ctx context.Context, q *gorm.DB, keys []string) (map[string][]byte, error) {
	out := make(map[string][]byte, len(keys))
	err := store.EachRow(store.G(ctx, q).Model(&model.Setting{}).Select("key, value").Where("key = ANY(?)", store.Strings(keys)), func(rows *sql.Rows) error {
		var key string
		var raw []byte
		if err := rows.Scan(&key, &raw); err != nil {
			return err
		}
		out[key] = raw
		return nil
	})
	return out, err
}

// settingValue reads the document of settings row key, nil when there is no
// row (the column is NOT NULL): one row read through Row.
func settingValue(ctx context.Context, q *gorm.DB, key string) ([]byte, error) {
	var raw []byte
	err := store.G(ctx, q).Model(&model.Setting{}).Select("value").Where("key = ?", key).Row().Scan(&raw)
	if store.IsNoRows(err) {
		return nil, nil
	}
	return raw, err
}

// loadSetting reads settings row key and decodes it; a failed read returns
// the decoded defaults with the error.
func loadSetting[T any](ctx context.Context, q *gorm.DB, key string, decode func([]byte) (T, error)) (T, error) {
	raw, err := settingValue(ctx, q, key)
	if err != nil {
		v, _ := decode(nil)
		return v, err
	}
	return decode(raw)
}

// loadSettingsRow reads settings row key over the defaults in into.
func loadSettingsRow(ctx context.Context, q *gorm.DB, key string, into any) error {
	raw, err := settingValue(ctx, q, key)
	if err != nil {
		return err
	}
	return decodeSetting(raw, into)
}

// decodeSetting decodes the document raw (nil: no row) over the defaults in
// into: fields absent from it keep them.
func decodeSetting(raw []byte, into any) error {
	if raw == nil {
		return nil
	}
	return json.Unmarshal(raw, into)
}

func decodeGatewaySettings(raw []byte) (GatewaySettings, error) {
	v := defaultGatewaySettings()
	err := decodeSetting(raw, &v)
	return v, err
}

func decodeStickySettings(raw []byte) (StickySettings, error) {
	v := defaultStickySettings()
	err := decodeSetting(raw, &v)
	if v.DefaultTTLSeconds <= 0 {
		v.DefaultTTLSeconds = defaultStickySettings().DefaultTTLSeconds
	}
	return v, err
}

func loadGatewaySettings(ctx context.Context, q *gorm.DB) (GatewaySettings, error) {
	return loadSetting(ctx, q, settingsKeyGateway, decodeGatewaySettings)
}

func loadStickySettings(ctx context.Context, q *gorm.DB) (StickySettings, error) {
	return loadSetting(ctx, q, settingsKeySticky, decodeStickySettings)
}
