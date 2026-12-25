package bgtelemetry

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/kvstore"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// ShardBuffer buffers per-account OTLP minute shards locally and flushes/harvests them via KV CAS.
type ShardBuffer struct {
	store  *kvstore.Store
	nodeID string

	flushMu sync.Mutex
	mu      sync.Mutex
	shards  map[int64]map[int64]*OtelMinuteShard
	dirty   map[int64]map[int64]bool

	harvestLocksMu sync.Mutex
	harvestLocks   map[int64]*sync.Mutex
}

// NewShardBuffer creates a ShardBuffer bound to store and nodeID.
func NewShardBuffer(store *kvstore.Store, nodeID string) *ShardBuffer {
	return &ShardBuffer{
		store:        store,
		nodeID:       nodeID,
		shards:       make(map[int64]map[int64]*OtelMinuteShard),
		dirty:        make(map[int64]map[int64]bool),
		harvestLocks: make(map[int64]*sync.Mutex),
	}
}

// Record applies fn to the in-memory OtelMinuteShard for (accountID, now.Unix()/60).
func (b *ShardBuffer) Record(accountID int64, now time.Time, fn func(*OtelMinuteShard)) {
	if accountID <= 0 || fn == nil {
		return
	}
	minEpoch := now.Unix() / 60
	nowNano := now.UnixNano()

	b.mu.Lock()
	defer b.mu.Unlock()
	byMin := b.shards[accountID]
	if byMin == nil {
		byMin = make(map[int64]*OtelMinuteShard)
		b.shards[accountID] = byMin
	}
	for m := range byMin {
		if m < minEpoch-20 {
			delete(byMin, m)
		}
	}
	sh := byMin[minEpoch]
	if sh == nil {
		sh = NewOtelMinuteShard(minEpoch, b.nodeID, nowNano)
		byMin[minEpoch] = sh
	}
	fn(sh)
	if !sh.IsEmpty() {
		if b.dirty[accountID] == nil {
			b.dirty[accountID] = make(map[int64]bool)
		}
		b.dirty[accountID][minEpoch] = true
	}
}

// DrainOfflineShards removes and merges local shards up to maxMin when running without Host.KV.
func (b *ShardBuffer) DrainOfflineShards(accountID, maxMin int64) *OtelMinuteShard {
	nowNano := b.store.Now().UnixNano()
	merged := NewOtelMinuteShard(maxMin, b.nodeID, nowNano)
	b.mu.Lock()
	defer b.mu.Unlock()
	if byMin := b.shards[accountID]; byMin != nil {
		for m, sh := range byMin {
			if m <= maxMin {
				merged.Merge(sh)
				delete(byMin, m)
				delete(b.dirty[accountID], m)
			}
		}
		if len(byMin) == 0 {
			delete(b.shards, accountID)
			delete(b.dirty, accountID)
		}
	}
	return merged
}

func (b *ShardBuffer) drainDirty() (map[int64]map[int64]*OtelMinuteShard, []pluginsdk.KVItem) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.dirty) == 0 {
		return nil, nil
	}
	if b.store.Host() == nil || b.store.Host().KV() == nil {
		clear(b.dirty)
		return nil, nil
	}
	drained := make(map[int64]map[int64]*OtelMinuteShard, len(b.dirty))
	var nodeItems []pluginsdk.KVItem
	for acctID, mins := range b.dirty {
		byMin := b.shards[acctID]
		for m := range mins {
			sh := byMin[m]
			delete(byMin, m)
			if sh == nil || sh.IsEmpty() {
				continue
			}
			if drained[acctID] == nil {
				drained[acctID] = make(map[int64]*OtelMinuteShard, len(mins))
			}
			drained[acctID][m] = sh
		}
		if len(byMin) == 0 {
			delete(b.shards, acctID)
		}
		if len(drained[acctID]) > 0 {
			nodeItems = append(nodeItems, pluginsdk.KVItem{
				Key:   KeyOtelNode(acctID, b.nodeID),
				Value: []byte("1"),
				TTL:   TTLOtelNode,
			})
		}
	}
	clear(b.dirty)
	return drained, nodeItems
}

func (b *ShardBuffer) restoreUnflushed(acctID, minEpoch int64, delta *OtelMinuteShard) {
	if delta == nil || delta.IsEmpty() || minEpoch < b.store.Now().Unix()/60-20 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.shards[acctID] == nil {
		b.shards[acctID] = make(map[int64]*OtelMinuteShard)
	}
	if cur := b.shards[acctID][minEpoch]; cur != nil {
		cur.Merge(delta)
	} else {
		b.shards[acctID][minEpoch] = delta
	}
	if b.dirty[acctID] == nil {
		b.dirty[acctID] = make(map[int64]bool)
	}
	b.dirty[acctID][minEpoch] = true
}

func (b *ShardBuffer) mergeShardDeltaToKV(ctx context.Context, acctID, minEpoch int64, delta *OtelMinuteShard) error {
	if delta == nil || delta.IsEmpty() || b.store.Host() == nil || b.store.Host().KV() == nil {
		return nil
	}
	key := KeyOtelShard(acctID, minEpoch, b.nodeID)
	nowNano := b.store.Now().UnixNano()
	_, _, err := b.store.ClaimOrUpdateRawCAS(ctx, key, TTLOtelShard, func(cur []byte) ([]byte, bool, bool) {
		var merged OtelMinuteShard
		if len(cur) == 0 || json.Unmarshal(cur, &merged) != nil {
			merged = *NewOtelMinuteShard(minEpoch, b.nodeID, nowNano)
		}
		merged.Merge(delta)
		encoded, merr := json.Marshal(&merged)
		if merr != nil || len(encoded) > kvstore.MaxSafeKVValueBytes {
			return nil, false, true
		}
		return encoded, false, false
	})
	return err
}

// FlushLocalShardsAndDirty flushes staged KV items and dirty local minute shards into Valkey.
func (b *ShardBuffer) FlushLocalShardsAndDirty(ctx context.Context) error {
	b.flushMu.Lock()
	defer b.flushMu.Unlock()

	drained, nodeItems := b.drainDirty()
	dirtyErr := b.store.FlushDirty(ctx, nodeItems...)
	if dirtyErr != nil {
		for _, it := range nodeItems {
			b.store.StageDirty(it.Key, it.Value, it.TTL)
		}
	}
	var firstShardErr error
	for acctID, byMin := range drained {
		for minEpoch, delta := range byMin {
			if err := b.mergeShardDeltaToKV(ctx, acctID, minEpoch, delta); err != nil {
				if firstShardErr == nil {
					firstShardErr = err
				}
				b.restoreUnflushed(acctID, minEpoch, delta)
			}
		}
	}
	if firstShardErr != nil {
		return firstShardErr
	}
	return dirtyErr
}

// ClaimOrUpdateExportedShard conditionally deletes key or writes back any late SubtractExported delta
// atomically under its per-key shard lock via kvstore.ClaimOrUpdateRawCAS ([P2] F-13).
func (b *ShardBuffer) ClaimOrUpdateExportedShard(ctx context.Context, key string, exported *OtelMinuteShard) {
	if key == "" || exported == nil {
		return
	}
	_, _, _ = b.store.ClaimOrUpdateRawCAS(ctx, key, TTLOtelShard, func(cur []byte) ([]byte, bool, bool) {
		if len(cur) == 0 {
			return nil, true, false
		}
		var current OtelMinuteShard
		if json.Unmarshal(cur, &current) != nil {
			return nil, true, false
		}
		rem := current.SubtractExported(exported)
		if rem == nil || rem.IsEmpty() {
			return nil, true, false
		}
		remBytes, err := json.Marshal(rem)
		if err != nil || len(remBytes) > kvstore.MaxSafeKVValueBytes {
			return nil, true, false
		}
		return remBytes, false, false
	})
}

// DiscoverActiveOtelNodes lists all active node IDs for accountID across cursor pages ([P2] F-12).
func (b *ShardBuffer) DiscoverActiveOtelNodes(ctx context.Context, accountID int64) []string {
	seen := map[string]bool{kvstore.SafeKeySegment(b.nodeID, 96): true}
	prefix := KeyOtelNodePrefix(accountID)
	if keys, err := b.store.ListKeysAll(ctx, prefix, 0); err == nil {
		for _, k := range keys {
			if nid := strings.TrimPrefix(k, prefix); nid != "" {
				seen[nid] = true
			}
		}
	}
	out := make([]string, 0, len(seen))
	for nid := range seen {
		out = append(out, nid)
	}
	slices.Sort(out)
	return out
}

// AccountHarvestLock returns the per-account harvest mutex.
func (b *ShardBuffer) AccountHarvestLock(accountID int64) *sync.Mutex {
	b.harvestLocksMu.Lock()
	defer b.harvestLocksMu.Unlock()
	mu := b.harvestLocks[accountID]
	if mu == nil {
		mu = &sync.Mutex{}
		b.harvestLocks[accountID] = mu
	}
	return mu
}

// DeleteHarvestLock removes a stale per-account harvest mutex entry ([P1] F-07).
func (b *ShardBuffer) DeleteHarvestLock(accountID int64) {
	if accountID <= 0 {
		return
	}
	b.harvestLocksMu.Lock()
	delete(b.harvestLocks, accountID)
	b.harvestLocksMu.Unlock()
}
