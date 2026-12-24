package kvstore

import (
	"context"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

func (s *Store) bumpSeqLocked(key string) uint64 {
	s.seq++
	seq := s.seq
	s.keySeq[key] = seq
	if len(s.keySeq) <= MaxL1Entries {
		return seq
	}
	for k := range s.keySeq {
		if k != key {
			if _, inL1 := s.l1[k]; !inL1 {
				if _, inDirty := s.dirty[k]; !inDirty {
					delete(s.keySeq, k)
				}
			}
		}
	}
	for len(s.keySeq) > MaxL1Entries {
		var oldestKey string
		var oldestSeq uint64
		first := true
		for k, v := range s.keySeq {
			if k != key && (first || v < oldestSeq) {
				oldestKey, oldestSeq, first = k, v, false
			}
		}
		if first {
			break
		}
		delete(s.keySeq, oldestKey)
	}
	return seq
}

func (s *Store) putDirtyLocked(key string, item pluginsdk.KVItem, seq uint64) {
	if _, exists := s.dirty[key]; !exists && len(s.dirty) >= MaxL1Entries {
		var oldestKey string
		var oldestSeq uint64
		first := true
		for k, de := range s.dirty {
			if first || de.seq < oldestSeq {
				oldestKey, oldestSeq, first = k, de.seq, false
			}
		}
		if !first {
			delete(s.dirty, oldestKey)
			if _, inL1 := s.l1[oldestKey]; !inL1 {
				delete(s.keySeq, oldestKey)
			}
		}
	}
	s.dirty[key] = dirtyEntry{item: item, seq: seq}
}

func (s *Store) putL1Locked(key string, value []byte, ttl time.Duration, rev uint64, nowMs int64) {
	if key == "" || len(value) > MaxSafeKVValueBytes {
		return
	}
	var expMs int64
	if ttl > 0 {
		expMs = nowMs + ttl.Milliseconds()
	}
	cp := append([]byte(nil), value...)
	if prev, exists := s.l1[key]; !exists && len(s.l1) >= MaxL1Entries {
		s.evictL1Locked(nowMs)
	} else if exists && rev == 0 && (prev.expiresMs == 0 || nowMs < prev.expiresMs) {
		rev = prev.revision
	}
	s.l1[key] = l1Entry{value: cp, expiresMs: expMs, touchedMs: nowMs, cachedAtMs: nowMs, revision: rev}
}

func (s *Store) evictL1Locked(nowMs int64) {
	for k, e := range s.l1 {
		if e.expiresMs > 0 && nowMs >= e.expiresMs {
			delete(s.l1, k)
			if _, isDirty := s.dirty[k]; !isDirty {
				delete(s.keySeq, k)
			}
		}
	}
	if len(s.l1) < MaxL1Entries {
		return
	}
	var oldestKey string
	var oldestTs int64
	first := true
	for k, e := range s.l1 {
		if first || e.touchedMs < oldestTs {
			oldestKey, oldestTs, first = k, e.touchedMs, false
		}
	}
	if !first {
		delete(s.l1, oldestKey)
		if _, isDirty := s.dirty[oldestKey]; !isDirty {
			delete(s.keySeq, oldestKey)
		}
	}
}

// PeekL1 returns a defensive copy of key's value from L1 if present and unexpired.
func (s *Store) PeekL1(key string) ([]byte, bool) {
	nowMs := s.NowMs()
	s.mu.RLock()
	e, ok := s.l1[key]
	s.mu.RUnlock()
	if !ok || (e.expiresMs > 0 && nowMs >= e.expiresMs) {
		return nil, false
	}
	return append([]byte(nil), e.value...), true
}

// PutL1 writes raw into L1 memory and atomically bumps keySeq under mu.Lock() ([P1] F-05)
// so in-flight GetMany/GetFresh/CAS reads with older beforeSeq never clobber it.
func (s *Store) PutL1(key string, raw []byte, ttl time.Duration) {
	if key == "" || len(raw) > MaxSafeKVValueBytes {
		return
	}
	nowMs := s.NowMs()
	s.mu.Lock()
	s.bumpSeqLocked(key)
	s.putL1Locked(key, raw, ttl, 0, nowMs)
	s.mu.Unlock()
}

// PutL1AndClearDirty bumps keySeq, updates L1, and clears any dirty staging for key.
func (s *Store) PutL1AndClearDirty(key string, raw []byte, ttl time.Duration) {
	if key == "" || len(raw) > MaxSafeKVValueBytes {
		return
	}
	nowMs := s.NowMs()
	s.mu.Lock()
	s.bumpSeqLocked(key)
	delete(s.dirty, key)
	s.putL1Locked(key, raw, ttl, 0, nowMs)
	s.mu.Unlock()
}

// DeleteL1 evicts keys from L1 and dirty staging while bumping keySeq.
func (s *Store) DeleteL1(keys ...string) {
	if len(keys) == 0 {
		return
	}
	s.mu.Lock()
	for _, k := range keys {
		if k != "" {
			s.bumpSeqLocked(k)
			delete(s.l1, k)
			delete(s.dirty, k)
		}
	}
	s.mu.Unlock()
}

// ListL1KeysWithPrefix returns all unexpired L1 keys matching prefix.
func (s *Store) ListL1KeysWithPrefix(prefix string) []string {
	nowMs := s.NowMs()
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []string
	for k, e := range s.l1 {
		if strings.HasPrefix(k, prefix) && (e.expiresMs == 0 || nowMs < e.expiresMs) {
			out = append(out, k)
		}
	}
	return out
}

// StageDirty updates L1 immediately, increments keySeq, and queues non-CAS items for FlushDirty.
func (s *Store) StageDirty(key string, value []byte, ttl time.Duration) {
	if key == "" || len(value) > MaxSafeKVValueBytes {
		return
	}
	nowMs := s.NowMs()
	cp := append([]byte(nil), value...)
	hasBackend := s.host != nil && s.host.KV() != nil
	s.mu.Lock()
	seq := s.bumpSeqLocked(key)
	s.putL1Locked(key, cp, ttl, 0, nowMs)
	if hasBackend {
		s.putDirtyLocked(key, pluginsdk.KVItem{Key: key, Value: cp, TTL: ttl}, seq)
	}
	s.mu.Unlock()
}

// FlushDirty flushes unsuperseded dirty items (plus optional extra items) under per-key shard locks.
func (s *Store) FlushDirty(ctx context.Context, extra ...pluginsdk.KVItem) error {
	nowMs := s.NowMs()
	hasBackend := s.host != nil && s.host.KV() != nil
	s.mu.Lock()
	for _, it := range extra {
		if it.Key != "" && len(it.Value) <= MaxSafeKVValueBytes {
			cp := append([]byte(nil), it.Value...)
			seq := s.bumpSeqLocked(it.Key)
			s.putL1Locked(it.Key, cp, it.TTL, 0, nowMs)
			if hasBackend {
				s.putDirtyLocked(it.Key, pluginsdk.KVItem{Key: it.Key, Value: cp, TTL: it.TTL}, seq)
			}
		}
	}
	if len(s.dirty) == 0 || !hasBackend {
		s.mu.Unlock()
		return nil
	}
	snap := make(map[string]dirtyEntry, len(s.dirty))
	var mask uint64
	for k, de := range s.dirty {
		snap[k] = de
		mask |= uint64(1) << keyShard(k)
	}
	s.mu.Unlock()

	unlock := s.lockShardMask(mask)
	defer unlock()

	batch := make([]pluginsdk.KVItem, 0, len(snap))
	sentSeq := make(map[string]uint64, len(snap))
	s.mu.RLock()
	for k, de := range snap {
		if s.keySeq[k] == de.seq {
			batch, sentSeq[k] = append(batch, de.item), de.seq
		}
	}
	s.mu.RUnlock()
	if len(batch) == 0 {
		return nil
	}
	if err := s.sendKVSetMany(ctx, batch); err != nil {
		return err
	}
	s.mu.Lock()
	for k, seq := range sentSeq {
		if s.keySeq[k] == seq {
			delete(s.dirty, k)
		}
	}
	s.mu.Unlock()
	return nil
}

func (s *Store) sendKVSetMany(ctx context.Context, items []pluginsdk.KVItem) error {
	var firstErr error
	var cur []pluginsdk.KVItem
	curBytes := 0
	flush := func() {
		if len(cur) > 0 {
			if err := pluginsdk.KVSetMany(ctx, s.host.KV(), s.namespace, cur); err != nil && firstErr == nil {
				firstErr = err
			}
			cur, curBytes = cur[:0], 0
		}
	}
	for _, it := range items {
		sz := len(it.Key) + len(it.Value)
		if len(cur) >= maxBatchKeys || (len(cur) > 0 && curBytes+sz > maxBatchBytes) {
			flush()
		}
		cur, curBytes = append(cur, it), curBytes+sz
	}
	flush()
	return firstErr
}
