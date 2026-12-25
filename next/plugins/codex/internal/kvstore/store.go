// Package kvstore implements a generic distributed two-tier KV cache (bounded
// in-memory L1 + Host.KV batch I/O), monotonic sequence-fenced writes,
// 64-shard per-key serialized Compare-And-Swap primitives, revision-guarded cluster
// broadcasts, and distributed locks with offline unit-test fallbacks.
package kvstore

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"math/bits"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

const (
	// MaxL1Entries bounds the l1, keySeq, dirty, and localLocks maps.
	MaxL1Entries = 8192
	// MaxSingleKVBytes is the host 64 KiB single-value hard limit.
	MaxSingleKVBytes = 64 * 1024
	// MaxSafeKVValueBytes is the 60 KiB safety ceiling enforced before writes.
	MaxSafeKVValueBytes = 60 * 1024
	// DefaultCASRetries bounds CAS retry loops under high cluster contention.
	DefaultCASRetries = 24
	// MaxFallbackTTL caps local L1 fallback lifetime during transient KV outages.
	MaxFallbackTTL = 20 * time.Second
	// AlwaysRevalidate as a GetManyWithSoftMaxAge soft age re-reads the key
	// from Host.KV on every call, in the same batch as the misses; the L1
	// copy only answers when that read fails. For state another node may
	// have just written: a peer's L1 follows its broadcast, which can arrive
	// after the next request.
	AlwaysRevalidate time.Duration = -1

	maxBatchKeys  = 512
	maxBatchBytes = 3 << 20
	listPageLimit = 500
)

var (
	// ErrValueTooLarge is returned when a serialized value exceeds MaxSafeKVValueBytes.
	ErrValueTooLarge = errors.New("kvstore: value exceeds 60 KiB safety ceiling")
	// ErrCASExhausted is returned when all CAS retry attempts fail due to contention.
	ErrCASExhausted = errors.New("kvstore: compare-and-swap retries exhausted")
)

// AcceptBroadcastFunc decides whether an incoming broadcast payload for key
// supersedes existingL1. Returning false rejects stale or out-of-order messages.
type AcceptBroadcastFunc func(key string, existingL1, incoming []byte) bool

// Config configures a distributed Store instance.
type Config struct {
	Host            pluginsdk.Host
	Clock           func() time.Time
	Namespace       string
	BroadcastTopic  string
	NodeID          string
	FallbackTTL     time.Duration
	AcceptBroadcast AcceptBroadcastFunc
}

type l1Entry struct {
	value      []byte
	expiresMs  int64
	touchedMs  int64
	cachedAtMs int64
	revision   uint64
}

type dirtyEntry struct {
	item pluginsdk.KVItem
	seq  uint64
}

type localLockEntry struct {
	token     uint64
	expiresMs int64
}

// Store coordinates bounded L1 caching, batched backend KV operations,
// monotonic CAS updates, cluster broadcasts, and distributed locks.
// Lock hierarchy is strictly: keyLocks[0..63] (outer, ascending shard order) -> mu (inner).
// Never acquire keyLocks while holding mu.
type Store struct {
	host           pluginsdk.Host
	clock          func() time.Time
	namespace      string
	broadcastTopic string
	nodeID         string
	fallbackTTL    time.Duration

	keyLocks [64]sync.Mutex

	mu              sync.RWMutex
	seq             uint64
	keySeq          map[string]uint64
	l1              map[string]l1Entry
	dirty           map[string]dirtyEntry
	acceptBroadcast AcceptBroadcastFunc

	localLocksMu sync.Mutex
	localLockSeq uint64
	localLocks   map[string]localLockEntry
}

// New constructs a bounded Store from cfg.
func New(cfg Config) *Store {
	clock := cfg.Clock
	if clock == nil {
		clock = time.Now
	}
	fbTTL := cfg.FallbackTTL
	if fbTTL <= 0 || fbTTL > MaxFallbackTTL {
		fbTTL = MaxFallbackTTL
	}
	nodeID := strings.TrimSpace(cfg.NodeID)
	if nodeID == "" && cfg.Host != nil {
		nodeID = strings.TrimSpace(cfg.Host.Info().NodeID)
	}
	return &Store{
		host:            cfg.Host,
		clock:           clock,
		namespace:       cmp.Or(strings.TrimSpace(cfg.Namespace), "default"),
		broadcastTopic:  strings.TrimSpace(cfg.BroadcastTopic),
		nodeID:          nodeID,
		fallbackTTL:     fbTTL,
		keySeq:          make(map[string]uint64, 256),
		l1:              make(map[string]l1Entry, 256),
		dirty:           make(map[string]dirtyEntry, 64),
		acceptBroadcast: cfg.AcceptBroadcast,
		localLocks:      make(map[string]localLockEntry),
	}
}

// Host returns the underlying pluginsdk.Host (may be nil in unit tests).
func (s *Store) Host() pluginsdk.Host { return s.host }

// Namespace returns the Store's KV namespace.
func (s *Store) Namespace() string { return s.namespace }

// BroadcastTopic returns the Store's configured broadcast topic.
func (s *Store) BroadcastTopic() string { return s.broadcastTopic }

// NodeID returns the Store's node identifier.
func (s *Store) NodeID() string { return s.nodeID }

// Now returns the current time from the Store's injectable Clock.
func (s *Store) Now() time.Time { return s.clock() }

// NowMs returns the current Unix millisecond timestamp from Clock.
func (s *Store) NowMs() int64 { return s.clock().UnixMilli() }

// SetAcceptBroadcast registers or replaces the per-key broadcast validator callback.
func (s *Store) SetAcceptBroadcast(fn AcceptBroadcastFunc) {
	s.mu.Lock()
	s.acceptBroadcast = fn
	s.mu.Unlock()
}

func keyShard(key string) uint {
	const (
		offset64 = 14695981039346656037
		prime64  = 1099511628211
	)
	var h uint64 = offset64
	for i := 0; i < len(key); i++ {
		h ^= uint64(key[i])
		h *= prime64
	}
	return uint(h & 63)
}

func (s *Store) lockKey(key string) func() {
	idx := keyShard(key)
	s.keyLocks[idx].Lock()
	return s.keyLocks[idx].Unlock
}

func (s *Store) lockShardMask(mask uint64) func() {
	for m := mask; m != 0; m &= m - 1 {
		s.keyLocks[bits.TrailingZeros64(m)].Lock()
	}
	return func() {
		for m := mask; m != 0; m &= m - 1 {
			s.keyLocks[bits.TrailingZeros64(m)].Unlock()
		}
	}
}

func (s *Store) lockKeys(keys []string) func() {
	var mask uint64
	for _, k := range keys {
		if k != "" {
			mask |= uint64(1) << keyShard(k)
		}
	}
	return s.lockShardMask(mask)
}

// SafeKeySegment returns a printable non-whitespace key segment bounded to maxBytes,
// hashing overlong or control-bearing inputs with SHA-256.
func SafeKeySegment(raw string, maxBytes int) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "_"
	}
	if len(trimmed) <= maxBytes {
		clean := true
		for i := 0; i < len(trimmed); i++ {
			if trimmed[i] < 0x21 || trimmed[i] > 0x7e {
				clean = false
				break
			}
		}
		if clean {
			return trimmed
		}
	}
	return "h_" + codexprim.ShortSHA256Hex(trimmed, 16)
}

// SafeLockSegment returns a lock-name-safe segment matching [A-Za-z0-9._:/-] bounded to maxBytes.
func SafeLockSegment(raw string, maxBytes int) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "_"
	}
	if len(trimmed) <= maxBytes {
		valid := true
		for i := 0; i < len(trimmed); i++ {
			c := trimmed[i]
			ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
				c == '.' || c == '_' || c == ':' || c == '/' || c == '-'
			if !ok {
				valid = false
				break
			}
		}
		if valid {
			return trimmed
		}
	}
	return codexprim.ShortSHA256Hex(trimmed, 16)
}

// ListKeysAll lists all keys matching prefix across cursor pages (unlimited when maxPages <= 0).
func (s *Store) ListKeysAll(ctx context.Context, prefix string, maxPages int) ([]string, error) {
	if s.host == nil || s.host.KV() == nil {
		out := s.ListL1KeysWithPrefix(prefix)
		slices.Sort(out)
		return out, nil
	}
	seenKeys, seenCursors, cursor := make(map[string]bool), make(map[string]bool), ""
	for page := 0; maxPages <= 0 || page < maxPages; page++ {
		keys, next, err := s.host.KV().List(ctx, s.namespace, prefix, cursor, listPageLimit)
		for _, k := range keys {
			if k != "" {
				seenKeys[k] = true
			}
		}
		if err != nil || next == "" || seenCursors[next] {
			return sortedKeys(seenKeys), err
		}
		seenCursors[next], cursor = true, next
	}
	return sortedKeys(seenKeys), nil
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func jitterBackoff() time.Duration {
	var b [1]byte
	_, _ = rand.Read(b[:])
	return time.Duration(1+int(b[0]%4)) * time.Millisecond
}

func sleepWithContext(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
