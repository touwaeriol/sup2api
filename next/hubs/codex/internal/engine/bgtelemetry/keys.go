package bgtelemetry

import (
	"strconv"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/kvstore"
)

const (
	// Distributed KV TTLs exclusive to background client auth, Statsig state, thread-init, and OTLP shards ([P1-1]).
	TTLClientAuth              = 30 * time.Minute
	TTLStatsigState            = 24 * time.Hour
	TTLThreadInit              = 73 * time.Hour
	TTLOtelNode                = 20 * time.Minute
	TTLOtelShard               = 15 * time.Minute
	TTLTelemetryDisabledCutoff = 7 * 24 * time.Hour

	// Distributed lock TTLs exclusive to background client lifecycle tasks.
	LockTTLThreadInit = 5 * time.Second
	LockTTLBoot       = 30 * time.Second
	LockTTLOwner      = 90 * time.Second

	// Broadcast event names exclusive to background client owner coordination.
	BroadcastEventModelsETag      = "models_etag"
	BroadcastEventOwnerAuthAbort  = "owner_auth_abort"
	BroadcastEventTelemetryCutoff = "telemetry_cutoff_sync"

	// KV keys and prefixes exclusive to background client auth, cutoff state, and owner abort coordination.
	KeyTelemetryDisabledCutoff = "tel:global:disabled_cutoff_nano"
	PrefixClientAuth           = "cli:auth:"
	PrefixOwnerAbort           = "cli:abort:"
)

// KeyClientAuth formats `cli:auth:<acct_id>`.
func KeyClientAuth(accountID int64) string {
	return PrefixClientAuth + strconv.FormatInt(accountID, 10)
}

// KeyStatsigState formats `tel:statsig:<acct_id>`.
func KeyStatsigState(accountID int64) string {
	return "tel:statsig:" + strconv.FormatInt(accountID, 10)
}

// KeyOwnerAbort formats the synthetic broadcast key `cli:abort:<acct_id>`.
func KeyOwnerAbort(accountID int64) string {
	return PrefixOwnerAbort + strconv.FormatInt(accountID, 10)
}

// KeyThreadInit formats `thr:init:<acct_id>:<final_thread_id>`.
func KeyThreadInit(accountID int64, finalThreadID string) string {
	return "thr:init:" + strconv.FormatInt(accountID, 10) + ":" + kvstore.SafeKeySegment(finalThreadID, 128)
}

// KeyThreadInitResumed formats `thr:init_resumed:<acct_id>:<final_thread_id>` for new->resumed deduplication.
func KeyThreadInitResumed(accountID int64, finalThreadID string) string {
	return "thr:init_resumed:" + strconv.FormatInt(accountID, 10) + ":" + kvstore.SafeKeySegment(finalThreadID, 128)
}

// KeyOtelNodePrefix returns `otel:node:<acct_id>:` for per-account OTel node heartbeats.
func KeyOtelNodePrefix(accountID int64) string {
	return "otel:node:" + strconv.FormatInt(accountID, 10) + ":"
}

// KeyOtelNode formats `otel:node:<acct_id>:<node_id>`.
func KeyOtelNode(accountID int64, nodeID string) string {
	return KeyOtelNodePrefix(accountID) + kvstore.SafeKeySegment(nodeID, 96)
}

// KeyOtelShard formats `otel:shard:<acct_id>:<epoch_min>:<node_id>`.
func KeyOtelShard(accountID, epochMinute int64, nodeID string) string {
	return "otel:shard:" + strconv.FormatInt(accountID, 10) + ":" +
		strconv.FormatInt(epochMinute, 10) + ":" + kvstore.SafeKeySegment(nodeID, 96)
}

// LockNameBoot formats `telemetry:boot:<acct_id>`.
func LockNameBoot(accountID int64) string {
	return "telemetry:boot:" + strconv.FormatInt(accountID, 10)
}

// LockNameOwner formats `telemetry:owner:<acct_id>`.
func LockNameOwner(accountID int64) string {
	return "telemetry:owner:" + strconv.FormatInt(accountID, 10)
}

// LockNameThreadInit formats `telemetry:init:<acct_id>:<final_thread_id>`.
func LockNameThreadInit(accountID int64, finalThreadID string) string {
	return "telemetry:init:" + strconv.FormatInt(accountID, 10) + ":" + kvstore.SafeLockSegment(finalThreadID, 64)
}
