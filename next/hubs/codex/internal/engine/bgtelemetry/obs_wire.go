// Package bgtelemetry implements official codex-rs rust-v0.180.0 OTLP metrics,
// analytics-events payloads, Statsig bootstrap/refresh evaluations, 8-way
// account-sharded wire observation ingestion, and single-owner background
// client lifecycle tasks layered cleanly on top of internal/simstate.
package bgtelemetry

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
)

const (
	DefaultChatGPTBase    = "https://chatgpt.com"
	DefaultStatsigAPIBase = "https://ab.chatgpt.com"

	// ObsHeaderName and WSObsMetaKey re-export simstate's wire correlation identifiers.
	ObsHeaderName = simstate.ObsHeaderName
	WSObsMetaKey  = simstate.WSObsMetaKey

	ObsKindHeaders     = "headers"
	ObsKindTurnStarted = "turn_started"
	ObsKindTurnDone    = "turn_done"
	ObsKindWSClosed    = "ws_closed"
	ObsKindEncItems    = "enc_items"

	FedRAMPHeaderName = "x-openai-fedramp"

	HTTPFallbackWindowMs     = 5 * 60 * 1000
	ActiveWriteStepMs        = 20_000
	ModelsETagRetryBackoffMs = 30_000
	MaxPendingTurnIdleMs     = 15 * 60 * 1000
	MaxRetiredTokenHashes    = 8

	DefaultOTLPInterval           = 60 * time.Second
	DefaultModelsInterval         = 270 * time.Second
	DefaultConfigBundleInterval   = 15 * time.Minute
	DefaultIdleTimeout            = 15 * time.Minute
	DefaultProcessResidencyTTL    = 8 * time.Hour
	StatsigBootstrapRetryInterval = 60 * time.Second
	StatsigRefreshInterval        = 10 * time.Minute
	MicroBatchInterval            = 100 * time.Millisecond
	AccountsCheckTimeout          = 5 * time.Second
	SecuritySetupTimeout          = 3 * time.Second
	ColdBootStepTimeout           = 5 * time.Second
	StatsigTimeout                = 10 * time.Second
	ShutdownHardLimit             = 1500 * time.Millisecond
)

// ObservedToolCall describes one model tool call observed on the upstream stream.
type ObservedToolCall struct {
	Kind                string  `json:"kind"`
	CallID              string  `json:"call_id"`
	Namespace           string  `json:"namespace,omitempty"`
	Name                string  `json:"name"`
	ServerName          string  `json:"server_name,omitempty"`
	ServerOrigin        string  `json:"server_origin,omitempty"`
	ReceiverThreadCount *uint32 `json:"receiver_thread_count,omitempty"`
	TargetAgent         *string `json:"target_agent,omitempty"`
}

// StreamKindDuration carries exact per-event-kind latency histogram statistics.
type StreamKindDuration struct {
	Count   uint64   `json:"count"`
	SumMs   float64  `json:"sum_ms"`
	MinMs   float64  `json:"min_ms"`
	MaxMs   float64  `json:"max_ms"`
	Buckets []uint64 `json:"buckets,omitempty"`
}

// StreamEventsObservation carries pre-aggregated SSE / WebSocket event counts
// (Counts for success=true and FailedCounts for success=false) and per-kind duration buckets.
type StreamEventsObservation struct {
	Counts              map[string]uint64             `json:"counts,omitempty"`
	FailedCounts        map[string]uint64             `json:"failed_counts,omitempty"`
	DurationCount       uint64                        `json:"duration_count,omitempty"`
	DurationSumMs       float64                       `json:"duration_sum_ms,omitempty"`
	DurationMinMs       float64                       `json:"duration_min_ms,omitempty"`
	DurationMaxMs       float64                       `json:"duration_max_ms,omitempty"`
	DurationBuckets     []uint64                      `json:"duration_buckets,omitempty"`
	KindDurations       map[string]StreamKindDuration `json:"kind_durations,omitempty"`
	FailedKindDurations map[string]StreamKindDuration `json:"failed_kind_durations,omitempty"`
}

// WSTimingObservation captures server-reported responsesapi.websocket_timing durations.
type WSTimingObservation struct {
	OverheadMs          *float64 `json:"overhead_ms,omitempty"`
	InferenceMs         *float64 `json:"inference_ms,omitempty"`
	EngineIAPITTFTMs    *float64 `json:"engine_iapi_ttft_ms,omitempty"`
	EngineServiceTTFTMs *float64 `json:"engine_service_ttft_ms,omitempty"`
	EngineIAPITBTMs     *float64 `json:"engine_iapi_tbt_ms,omitempty"`
	EngineServiceTBTMs  *float64 `json:"engine_service_tbt_ms,omitempty"`
}

// ObsTimingWire groups stream latency, transport timing, and SSE/WS event bucket observations.
type ObsTimingWire struct {
	HTTPErrorStatus *int                     `json:"http_error_status,omitempty"`
	PreSamplingMs   *int64                   `json:"pre_sampling_ms,omitempty"`
	TTFTMs          *int64                   `json:"ttft_ms,omitempty"`
	TTFMMs          *int64                   `json:"ttfm_ms,omitempty"`
	DurationMs      *int64                   `json:"duration_ms,omitempty"`
	ConnectMs       *int64                   `json:"connect_ms,omitempty"`
	RetryCount      uint32                   `json:"retry_count,omitempty"`
	WSTiming        *WSTimingObservation     `json:"ws_timing,omitempty"`
	StreamEvents    *StreamEventsObservation `json:"stream_events,omitempty"`
}

// ObsPayloadWire groups token usage, tool calls, web/image media calls, and reasoning anchors.
type ObsPayloadWire struct {
	Usage                   *simstate.UsageObservation       `json:"usage,omitempty"`
	Tools                   *simstate.ToolsObservation       `json:"tools,omitempty"`
	HasPendingToolCalls     bool                             `json:"has_pending_tool_calls,omitempty"`
	CompactionCompleted     bool                             `json:"compaction_completed,omitempty"`
	CompactionTokensBefore  *int64                           `json:"compaction_tokens_before,omitempty"`
	CompactionTokensAfter   *int64                           `json:"compaction_tokens_after,omitempty"`
	CompactionSummaryTokens *int64                           `json:"compaction_summary_tokens,omitempty"`
	ReasoningItemsRemoved   int                              `json:"reasoning_items_removed,omitempty"`
	ObservedTools           []ObservedToolCall               `json:"observed_tools,omitempty"`
	WebSearchCalls          []simstate.ObservedWebSearchCall `json:"web_search_calls,omitempty"`
	ImageGenCalls           []simstate.ObservedImageGenCall  `json:"image_gen_calls,omitempty"`
	WebSearchIDs            []string                         `json:"web_search_ids,omitempty"`
	ImageGenerationIDs      []string                         `json:"image_generation_ids,omitempty"`
	ReasoningItems          []simstate.ReasoningObservedItem `json:"reasoning_items,omitempty"`
	EncItems                []simstate.ReasoningIDBinding    `json:"enc_items,omitempty"`
	RectifiedEncHashes      []string                         `json:"rectified_enc_hashes,omitempty"`
}

// ObservedRateLimitsWire carries passive x-codex-* header and WebSocket codex.rate_limits
// window and Credits observations emitted by sub2api-codex-cli.
type ObservedRateLimitsWire struct {
	PrimaryUsedPercent     *float64 `json:"primary_used_percent,omitempty"`
	PrimaryWindowMinutes   *int64   `json:"primary_window_minutes,omitempty"`
	PrimaryResetAt         *int64   `json:"primary_reset_at,omitempty"`
	SecondaryUsedPercent   *float64 `json:"secondary_used_percent,omitempty"`
	SecondaryWindowMinutes *int64   `json:"secondary_window_minutes,omitempty"`
	SecondaryResetAt       *int64   `json:"secondary_reset_at,omitempty"`
	CreditsHasCredits      *bool    `json:"credits_has_credits,omitempty"`
	CreditsUnlimited       *bool    `json:"credits_unlimited,omitempty"`
	CreditsBalance         *string  `json:"credits_balance,omitempty"`
	ReachedType            *string  `json:"reached_type,omitempty"`
}

// BridgeWireObservation matches one NDJSON line emitted on stdout by sub2api-codex-cli.
type BridgeWireObservation struct {
	Kind             string                  `json:"kind"`
	Transport        string                  `json:"transport,omitempty"`
	WSConnID         string                  `json:"ws_conn_id,omitempty"`
	WSPendingKey     string                  `json:"ws_pending_key,omitempty"`
	URL              string                  `json:"url,omitempty"`
	Status           int                     `json:"status,omitempty"`
	AccountID        int64                   `json:"account_id,omitempty"`
	ProxyFP          string                  `json:"proxy_fp,omitempty"`
	ThreadID         string                  `json:"thread_id,omitempty"`
	LogicalThreadID  string                  `json:"logical_thread_id,omitempty"`
	TurnID           string                  `json:"turn_id,omitempty"`
	RequestKind      string                  `json:"request_kind,omitempty"`
	AuxHelper        bool                    `json:"aux_helper,omitempty"`
	SetCookies       []string                `json:"set_cookies,omitempty"`
	TurnState        string                  `json:"turn_state,omitempty"`
	ModelsETag       string                  `json:"models_etag,omitempty"`
	ResponseID       string                  `json:"response_id,omitempty"`
	CompletedStatus  string                  `json:"completed_status,omitempty"`
	IncompleteReason string                  `json:"incomplete_reason,omitempty"`
	ErrorCode        string                  `json:"error_code,omitempty"`
	RateLimits       *ObservedRateLimitsWire `json:"rate_limits,omitempty"`
	ObsTimingWire
	ObsPayloadWire
}

// IsWSUpgradeRequired reports whether the observation is a WebSocket handshake HTTP 426 response.
func (o BridgeWireObservation) IsWSUpgradeRequired() bool {
	return (o.Kind == ObsKindHeaders || o.Kind == ObsKindTurnDone) &&
		strings.EqualFold(o.Transport, "ws") && o.Status == http.StatusUpgradeRequired
}

// IsWSHandshakeFailure reports whether the observation is a WebSocket dial or HTTP upgrade failure
// that never completed a 101 Switching Protocols handshake (0 response.create frames exchanged).
func (o BridgeWireObservation) IsWSHandshakeFailure() bool {
	return strings.EqualFold(o.Transport, "ws") &&
		o.Status != http.StatusSwitchingProtocols &&
		strings.TrimSpace(o.ResponseID) == "" &&
		strings.TrimSpace(o.CompletedStatus) != "completed" &&
		strings.TrimSpace(o.CompletedStatus) != "incomplete"
}

// IsUnauthorized reports whether the observation carries an HTTP 401 status or error status.
func (o BridgeWireObservation) IsUnauthorized() bool {
	return o.Status == http.StatusUnauthorized || (o.HTTPErrorStatus != nil && *o.HTTPErrorStatus == http.StatusUnauthorized)
}

// IsUpstreamFailure reports whether the observation indicates an HTTP error or failed stream completion.
// CompletedStatus == "incomplete" is NOT an upstream transport/HTTP failure unless HTTP status >= 400.
func (o BridgeWireObservation) IsUpstreamFailure() bool {
	if o.Kind == ObsKindWSClosed || o.Kind == ObsKindTurnStarted || o.Kind == ObsKindEncItems || o.IsWSUpgradeRequired() {
		return false
	}
	if o.Status == 0 {
		if o.Kind == ObsKindHeaders || (o.Kind == ObsKindTurnDone && strings.TrimSpace(o.CompletedStatus) == "") {
			return true
		}
	} else if o.Status != http.StatusSwitchingProtocols && !o.IsWSUpgradeRequired() && (o.Status < 200 || o.Status >= 300) {
		return true
	}
	if o.HTTPErrorStatus != nil && *o.HTTPErrorStatus >= 400 {
		return true
	}
	if o.Kind == ObsKindTurnDone {
		if strings.EqualFold(o.CompletedStatus, "incomplete") {
			return false
		}
		if strings.EqualFold(o.CompletedStatus, "failed") || strings.TrimSpace(o.ErrorCode) != "" {
			return true
		}
	}
	return false
}

// ParseBridgeWireObservation decodes a single NDJSON stdout line from sub2api-codex-cli.
func ParseBridgeWireObservation(line []byte) (BridgeWireObservation, bool) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) < 2 || trimmed[0] != '{' || trimmed[len(trimmed)-1] != '}' {
		return BridgeWireObservation{}, false
	}
	var obs BridgeWireObservation
	if err := json.Unmarshal(trimmed, &obs); err != nil {
		return BridgeWireObservation{}, false
	}
	switch obs.Kind {
	case ObsKindHeaders, ObsKindTurnStarted, ObsKindTurnDone, ObsKindWSClosed, ObsKindEncItems:
		return obs, true
	default:
		return BridgeWireObservation{}, false
	}
}

// ClientState is stored at cli:state:<acct_id> (TTL 24h, zero secrets).
type ClientState struct {
	BootedAtMs             int64            `json:"booted_at_ms"`
	BootCompleted          bool             `json:"boot_completed,omitempty"`
	ProcessStartRecorded   bool             `json:"process_start_recorded,omitempty"`
	ProcessResidentUntilMs int64            `json:"process_resident_until_ms,omitempty"`
	PersonaHash            string           `json:"persona_hash,omitempty"`
	LastActiveMs           int64            `json:"last_active_ms"`
	AccountsCheckDueMs     int64            `json:"accounts_check_due_ms"`
	PlanType               string           `json:"plan_type,omitempty"`
	AccountRoutingOverride string           `json:"account_routing_override,omitempty"`
	ModelsETag             string           `json:"models_etag,omitempty"`
	LastFetchedModelsETag  string           `json:"last_fetched_models_etag,omitempty"`
	LastModelsMs           int64            `json:"last_models_ms"`
	LastModelsAttemptMs    int64            `json:"last_models_attempt_ms,omitempty"`
	LastBundleMs           int64            `json:"last_bundle_ms"`
	LastOTLPExportNano     int64            `json:"last_otlp_export_nano,omitempty"`
	SettingsFetched        bool             `json:"settings_fetched"`
	SettingsFetchedGen     uint64           `json:"settings_fetched_gen,omitempty"`
	PendingFlushPersona    *persona.Persona `json:"pending_flush_persona,omitempty"`
	RebindGeneration       uint64           `json:"rebind_gen,omitempty"`
	TokenGeneration        uint64           `json:"token_gen,omitempty"`
	LastTokenHash          string           `json:"last_token_hash,omitempty"`
	LastTokenIssuedAtSec   int64            `json:"last_token_iat_sec,omitempty"`
	LastTokenExpiresAtSec  int64            `json:"last_token_exp_sec,omitempty"`
	RetiredTokenHashes     []string         `json:"retired_token_hashes,omitempty"`
}

func personaTelemetryHash(p persona.Persona) string {
	if p.UserAgent == "" && p.Originator == "" {
		return ""
	}
	raw := strings.Join([]string{
		p.Originator, p.ClientName, p.AppVersion, p.ClientVersion,
		p.UserAgent, p.RPCTransport, p.RuntimeOS, p.OtelOS,
		p.OSVersion, p.Arch, p.Terminal, p.Sandbox, p.EffectiveProxyFP(),
	}, "\x00")
	return codexprim.ShortSHA256Hex(raw, 16)
}

// needsColdBoot reports whether any cold-boot step is outstanding. The owner tick dispatches on it and
// WakeOrUpdate wakes on it, so an owner that took over a fully booted account is not woken per request.
func (st *ClientState) needsColdBoot(nowMs int64) bool {
	return st.PendingFlushPersona != nil || !st.BootCompleted || nowMs >= st.AccountsCheckDueMs ||
		st.LastModelsMs == 0 || (persona.IsManagedConfigPlan(st.PlanType) && st.LastBundleMs == 0)
}

func residencyDurationWithJitter(accountID, nowMs int64) int64 {
	const minMs = int64(6 * time.Hour / time.Millisecond)
	const spanMs = int64(4 * time.Hour / time.Millisecond)
	sum := sha256.Sum256([]byte("residency:" + strconv.FormatInt(accountID, 10) + ":" + strconv.FormatInt(nowMs, 10)))
	offset := int64(binary.BigEndian.Uint64(sum[:8])&0x7fffffffffffffff) % (spanMs + 1)
	return minMs + offset
}

func (st *ClientState) resetProcessResidency() {
	st.BootCompleted, st.ProcessStartRecorded, st.SettingsFetched = false, false, false
	st.SettingsFetchedGen, st.ProcessResidentUntilMs = 0, 0
	st.AccountsCheckDueMs, st.LastModelsMs, st.LastModelsAttemptMs, st.LastBundleMs = 0, 0, 0, 0
}

func (st *ClientState) expireProcessResidencyIfDue(nowMs int64) bool {
	if st.ProcessResidentUntilMs <= 0 || nowMs < st.ProcessResidentUntilMs {
		return false
	}
	st.resetProcessResidency()
	st.BootedAtMs = 0
	return true
}

// ThreadInitState is stored at thr:init:<acct_id>:<final_thread_id> (TTL 73h).
type ThreadInitState struct {
	Initialized        bool   `json:"init"`
	InitializedAtSec   uint64 `json:"init_sec,omitempty"`
	LastInitMode       string `json:"init_mode,omitempty"`
	ResumedInitialized bool   `json:"resumed_init,omitempty"`
	SettingsFetched    bool   `json:"settings_fetched,omitempty"`
	SettingsTokenGen   uint64 `json:"settings_gen,omitempty"`
}

func decodeThreadInitState(raw []byte) ThreadInitState {
	if len(raw) == 0 {
		return ThreadInitState{}
	}
	if string(raw) == "1" {
		return ThreadInitState{Initialized: true, InitializedAtSec: 1}
	}
	var st ThreadInitState
	if json.Unmarshal(raw, &st) == nil {
		return st
	}
	return ThreadInitState{}
}

// OwnerAbortPayload is broadcast on BroadcastEventOwnerAuthAbort.
type OwnerAbortPayload struct {
	RejectedTokenHash string `json:"rejected_token_hash,omitempty"`
	ForceStop         bool   `json:"force_stop,omitempty"`
}
