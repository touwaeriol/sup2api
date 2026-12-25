package kvstore

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// GetMany fetches keys from L1 and batches misses via Host.KV without soft-age revalidation.
func (s *Store) GetMany(ctx context.Context, keys []string, ttls map[string]time.Duration) map[string][]byte {
	return s.GetManyWithSoftMaxAge(ctx, keys, ttls, nil)
}

// GetManyWithSoftMaxAge serves unexpired L1 hits immediately and batches L1 misses
// plus L1 entries older than softAges[key] (every entry for AlwaysRevalidate)
// into single-RPC KVGetMany chunks.
func (s *Store) GetManyWithSoftMaxAge(ctx context.Context, keys []string, ttls, softAges map[string]time.Duration) map[string][]byte {
	out := make(map[string][]byte, len(keys))
	if len(keys) == 0 {
		return out
	}
	hasBackend := s.host != nil && s.host.KV() != nil
	missing, beforeSeq, softFallback := s.collectL1HitsAndMisses(keys, softAges, hasBackend, out)
	if len(missing) == 0 || !hasBackend {
		return out
	}

	for chunk := range slices.Chunk(missing, maxBatchKeys) {
		vals, err := pluginsdk.KVGetMany(ctx, s.host.KV(), s.namespace, chunk)
		if err != nil || len(vals) != len(chunk) {
			continue
		}
		s.applyFetchedChunk(chunk, vals, ttls, beforeSeq, softFallback, out)
	}
	return out
}

func (s *Store) collectL1HitsAndMisses(
	keys []string,
	softAges map[string]time.Duration,
	hasBackend bool,
	out map[string][]byte,
) (missing []string, beforeSeq map[string]uint64, softFallback map[string]bool) {
	nowMs := s.NowMs()
	s.mu.RLock()
	defer s.mu.RUnlock()

	for _, k := range keys {
		if k == "" {
			continue
		}
		if e, ok := s.l1[k]; ok && (e.expiresMs == 0 || nowMs < e.expiresMs) {
			out[k] = append([]byte(nil), e.value...)
			softAge := softAges[k]
			_, isDirty := s.dirty[k]
			fresh := softAge != AlwaysRevalidate &&
				(softAge <= 0 || e.cachedAtMs <= 0 || (nowMs-e.cachedAtMs) < softAge.Milliseconds())
			if !hasBackend || isDirty || fresh {
				continue
			}
			if softFallback == nil {
				softFallback = make(map[string]bool, len(keys))
			}
			softFallback[k] = true
		}
		if beforeSeq == nil {
			beforeSeq = make(map[string]uint64, len(keys))
		}
		if _, seen := beforeSeq[k]; !seen {
			beforeSeq[k] = s.keySeq[k]
			missing = append(missing, k)
		}
	}
	return missing, beforeSeq, softFallback
}

func (s *Store) applyFetchedChunk(
	chunk []string,
	vals []pluginsdk.KVValue,
	ttls map[string]time.Duration,
	beforeSeq map[string]uint64,
	softFallback map[string]bool,
	out map[string][]byte,
) {
	fillNowMs := s.NowMs()
	s.mu.Lock()
	defer s.mu.Unlock()

	for i, kvVal := range vals {
		s.applyFetchedItemLocked(chunk[i], kvVal, ttls[chunk[i]], beforeSeq[chunk[i]], softFallback[chunk[i]], fillNowMs, out)
	}
}

func (s *Store) applyFetchedItemLocked(
	k string,
	kvVal pluginsdk.KVValue,
	ttl time.Duration,
	expectedSeq uint64,
	isSoftFallback bool,
	fillNowMs int64,
	out map[string][]byte,
) {
	if s.keySeq[k] != expectedSeq {
		if e, ok := s.l1[k]; ok && (e.expiresMs == 0 || fillNowMs < e.expiresMs) {
			out[k] = append([]byte(nil), e.value...)
		}
		return
	}
	if !kvVal.Found {
		if _, isDirty := s.dirty[k]; isSoftFallback && !isDirty {
			delete(s.l1, k)
			delete(out, k)
		}
		return
	}
	if len(kvVal.Value) > MaxSafeKVValueBytes {
		return
	}
	if ttl <= 0 {
		ttl = time.Hour
	}
	s.putL1Locked(k, kvVal.Value, ttl, 0, fillNowMs)
	out[k] = append([]byte(nil), kvVal.Value...)
}

// GetFresh reads directly from Host.KV, updating L1 only when keySeq is unchanged.
func (s *Store) GetFresh(ctx context.Context, key string, ttl time.Duration) ([]byte, bool) {
	if s.host == nil || s.host.KV() == nil {
		return s.PeekL1(key)
	}
	s.mu.RLock()
	before := s.keySeq[key]
	s.mu.RUnlock()

	val, found, err := s.host.KV().Get(ctx, s.namespace, key)
	if err != nil {
		return s.PeekL1(key)
	}
	if !found {
		return nil, false
	}
	nowMs := s.NowMs()
	s.mu.Lock()
	if s.keySeq[key] == before && len(val) <= MaxSafeKVValueBytes {
		s.putL1Locked(key, val, ttl, 0, nowMs)
	}
	s.mu.Unlock()
	return append([]byte(nil), val...), true
}

// ReadBackendOnly reads directly from Host.KV without touching local L1.
func (s *Store) ReadBackendOnly(ctx context.Context, key string) ([]byte, bool) {
	val, found, _ := s.ReadBackendOnlyWithErr(ctx, key)
	return val, found
}

// ReadBackendOnlyWithErr reads directly from Host.KV without touching local L1.
func (s *Store) ReadBackendOnlyWithErr(ctx context.Context, key string) ([]byte, bool, error) {
	if s.host == nil || s.host.KV() == nil {
		return nil, false, nil
	}
	val, found, err := s.host.KV().Get(ctx, s.namespace, key)
	if err != nil || !found {
		return nil, false, err
	}
	return append([]byte(nil), val...), true, nil
}

// WriteNow updates L1 + keySeq immediately and writes unsuperseded items under per-key shard locks.
func (s *Store) WriteNow(ctx context.Context, items ...pluginsdk.KVItem) error {
	return s.writeItems(ctx, true, items...)
}

// WriteBackendOnly writes items directly to Host.KV under per-key shard locks while evicting L1/dirty.
func (s *Store) WriteBackendOnly(ctx context.Context, items ...pluginsdk.KVItem) error {
	return s.writeItems(ctx, false, items...)
}

func (s *Store) writeItems(ctx context.Context, cacheL1 bool, items ...pluginsdk.KVItem) error {
	if len(items) == 0 {
		return nil
	}
	type stagedWrite struct {
		item pluginsdk.KVItem
		seq  uint64
	}
	nowMs := s.NowMs()
	staged := make([]stagedWrite, 0, len(items))
	var mask uint64
	var oversizeErr error

	s.mu.Lock()
	for _, it := range items {
		if it.Key == "" {
			continue
		}
		if len(it.Value) > MaxSafeKVValueBytes {
			oversizeErr = ErrValueTooLarge
			continue
		}
		cp := append([]byte(nil), it.Value...)
		seq := s.bumpSeqLocked(it.Key)
		delete(s.dirty, it.Key)
		if cacheL1 {
			s.putL1Locked(it.Key, cp, it.TTL, 0, nowMs)
		} else {
			delete(s.l1, it.Key)
		}
		mask |= uint64(1) << keyShard(it.Key)
		staged = append(staged, stagedWrite{item: pluginsdk.KVItem{Key: it.Key, Value: cp, TTL: it.TTL}, seq: seq})
	}
	s.mu.Unlock()
	if s.host == nil || s.host.KV() == nil || len(staged) == 0 {
		return oversizeErr
	}

	unlock := s.lockShardMask(mask)
	defer unlock()

	toSend, sentSeq := make([]pluginsdk.KVItem, 0, len(staged)), make(map[string]uint64, len(staged))
	s.mu.RLock()
	for _, sw := range staged {
		if s.keySeq[sw.item.Key] == sw.seq {
			toSend, sentSeq[sw.item.Key] = append(toSend, sw.item), sw.seq
		}
	}
	s.mu.RUnlock()
	if len(toSend) == 0 {
		return oversizeErr
	}
	if err := s.sendKVSetMany(ctx, toSend); err != nil {
		if cacheL1 && ctx.Err() == nil {
			s.mu.Lock()
			for _, it := range toSend {
				if s.keySeq[it.Key] == sentSeq[it.Key] {
					s.putDirtyLocked(it.Key, it, sentSeq[it.Key])
				}
			}
			s.mu.Unlock()
		}
		return err
	}
	return oversizeErr
}

// DeleteNow removes keys from dirty staging, local L1, and Host.KV under per-key shard locks.
func (s *Store) DeleteNow(ctx context.Context, keys ...string) error {
	if len(keys) == 0 {
		return nil
	}
	type stagedDel struct {
		key string
		seq uint64
	}
	staged := make([]stagedDel, 0, len(keys))
	s.mu.Lock()
	for _, k := range keys {
		if k != "" {
			staged = append(staged, stagedDel{key: k, seq: s.bumpSeqLocked(k)})
			delete(s.l1, k)
			delete(s.dirty, k)
		}
	}
	s.mu.Unlock()
	if s.host == nil || s.host.KV() == nil || len(staged) == 0 {
		return nil
	}
	unlock := s.lockKeys(keys)
	defer unlock()
	valid := make([]string, 0, len(staged))
	s.mu.RLock()
	for _, sd := range staged {
		if s.keySeq[sd.key] == sd.seq {
			valid = append(valid, sd.key)
		}
	}
	s.mu.RUnlock()
	return s.deleteBackendChunks(ctx, valid)
}

// DeleteBackendOnly deletes keys directly from Host.KV under per-key shard locks without touching L1.
func (s *Store) DeleteBackendOnly(ctx context.Context, keys ...string) error {
	if len(keys) == 0 || s.host == nil || s.host.KV() == nil {
		return nil
	}
	var valid []string
	for _, k := range keys {
		if k != "" {
			valid = append(valid, k)
		}
	}
	unlock := s.lockKeys(valid)
	defer unlock()
	return s.deleteBackendChunks(ctx, valid)
}

func (s *Store) deleteBackendChunks(ctx context.Context, keys []string) error {
	var firstErr error
	for chunk := range slices.Chunk(keys, maxBatchKeys) {
		if err := pluginsdk.KVDeleteMany(ctx, s.host.KV(), s.namespace, chunk); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// TouchBackendTTL atomically refreshes key's TTL in Host.KV via CAS without clobbering concurrent writes.
func (s *Store) TouchBackendTTL(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	if key == "" || s.host == nil || s.host.KV() == nil {
		return false, nil
	}
	curRaw, found, err := s.ReadBackendOnlyWithErr(ctx, key)
	if err != nil || !found {
		return false, err
	}
	kv := s.host.KV()
	for range 4 {
		unlock := s.lockKey(key)
		res, casErr := pluginsdk.KVCompareAndSwap(ctx, kv, s.namespace, key, pluginsdk.KVCASRequest{
			ExpectFound: true, Expect: curRaw, Value: curRaw, TTL: ttl,
		})
		unlock()
		if casErr == nil && res.Swapped {
			return true, nil
		}
		if errors.Is(casErr, pluginsdk.ErrKVCASUnsupported) {
			unlockSet := s.lockKey(key)
			setErr := kv.Set(ctx, s.namespace, key, curRaw, ttl)
			unlockSet()
			return setErr == nil, setErr
		}
		if casErr != nil || !res.Found {
			return false, casErr
		}
		curRaw = res.Current
	}
	return false, ErrCASExhausted
}
