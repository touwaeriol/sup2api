package kvstore

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// CASOptions configures optional behaviors for CASUpdateJSON.
type CASOptions[T any] struct {
	BackendOnly      bool
	InitialKnown     bool
	InitialRaw       []byte
	MaxRetries       int
	BroadcastEvent   string
	BroadcastAcctID  int64
	BroadcastRev     func(*T) uint64
	BroadcastPayload func(*T) []byte
	Marshal          func(*T) ([]byte, error)
}

type casJSONRunner[T any] struct {
	store     *Store
	key       string
	ttl       time.Duration
	opts      CASOptions[T]
	marshalFn func(*T) ([]byte, error)
	mutate    func(cur *T, exists bool) (changed bool, err error)
}

func (r *casJSONRunner[T]) revOf(v *T) uint64 {
	if r.opts.BroadcastRev != nil {
		return r.opts.BroadcastRev(v)
	}
	return 0
}

func (r *casJSONRunner[T]) publish(ctx context.Context, v *T, encoded []byte, rev uint64) {
	if r.opts.BroadcastEvent == "" {
		return
	}
	bval := encoded
	if r.opts.BroadcastPayload != nil {
		bval = r.opts.BroadcastPayload(v)
	}
	r.store.PublishState(ctx, r.opts.BroadcastEvent, r.opts.BroadcastAcctID, r.key, bval, r.ttl, rev)
}

func (r *casJSONRunner[T]) decodeAuth(primary, fallback []byte) T {
	var out T
	if (len(primary) > 0 && json.Unmarshal(primary, &out) == nil) ||
		(len(fallback) > 0 && json.Unmarshal(fallback, &out) == nil) {
		return out
	}
	if !r.opts.BackendOnly {
		if l1Raw, ok := r.store.PeekL1(r.key); ok && len(l1Raw) > 0 {
			_ = json.Unmarshal(l1Raw, &out)
		}
	}
	return out
}

func (r *casJSONRunner[T]) encodeChecked(v *T) ([]byte, error) {
	enc, merr := r.marshalFn(v)
	if merr == nil && len(enc) > MaxSafeKVValueBytes {
		merr = ErrValueTooLarge
	}
	return enc, merr
}

func (r *casJSONRunner[T]) applyLocalL1(localTTL time.Duration) (T, bool, error) {
	var baseRaw []byte
	var cur T
	exists := false
	if !r.opts.BackendOnly {
		if raw, ok := r.store.PeekL1(r.key); ok && len(raw) > 0 {
			baseRaw, exists = raw, json.Unmarshal(raw, &cur) == nil
		}
	}
	changed, merr := r.mutate(&cur, exists)
	if merr != nil {
		return r.decodeAuth(baseRaw, nil), false, merr
	}
	if !changed {
		return cur, false, nil
	}
	encoded, merr := r.encodeChecked(&cur)
	if merr != nil {
		return r.decodeAuth(baseRaw, nil), false, merr
	}
	r.store.commitLocalCASState(r.key, encoded, localTTL, r.revOf(&cur), false, r.opts.BackendOnly)
	return cur, true, nil
}

func (r *casJSONRunner[T]) onOutage(ctx context.Context, fallbackTTL time.Duration, backendErr error) (T, bool, error) {
	if !r.opts.BackendOnly && ctx.Err() == nil {
		localVal, _, ferr := r.applyLocalL1(fallbackTTL)
		if ferr != nil {
			return localVal, false, ferr
		}
		return localVal, false, backendErr
	}
	return r.decodeAuth(nil, nil), false, backendErr
}

func (r *casJSONRunner[T]) cacheVerified(raw []byte, found bool, expectedSeq uint64) {
	if r.opts.BackendOnly || !found || len(raw) == 0 || len(raw) > MaxSafeKVValueBytes {
		return
	}
	nowMs := r.store.NowMs()
	r.store.mu.Lock()
	if r.store.keySeq[r.key] == expectedSeq {
		r.store.putL1Locked(r.key, raw, r.ttl, 0, nowMs)
	}
	r.store.mu.Unlock()
}

// CASUpdateJSON atomically mutates a JSON document at key via per-key shard-locked
// KVCompareAndSwap retries (default 24 jittered 1..4ms attempts), NEVER staging
// CAS keys into dirty. On retry exhaustion or error (!committed), it returns
// the unmarshaled latest authoritative res.Current from backend (falling back
// to initial read / L1 if empty) and NEVER returns an uncommitted candidate ([P2] F-11).
func CASUpdateJSON[T any](
	ctx context.Context,
	s *Store,
	key string,
	ttl time.Duration,
	opts CASOptions[T],
	mutate func(cur *T, exists bool) (changed bool, err error),
) (committedVal T, committed bool, err error) {
	marshalFn := opts.Marshal
	if marshalFn == nil {
		marshalFn = func(v *T) ([]byte, error) { return json.Marshal(v) }
	}
	retries := opts.MaxRetries
	if retries <= 0 {
		retries = DefaultCASRetries
	}
	runner := casJSONRunner[T]{
		store: s, key: key, ttl: ttl, opts: opts, marshalFn: marshalFn, mutate: mutate,
	}
	if s.host == nil || s.host.KV() == nil {
		return runner.applyLocalL1(ttl)
	}

	s.mu.RLock()
	beforeSeq := s.keySeq[key]
	s.mu.RUnlock()
	fallbackTTL := s.fallbackTTL
	if ttl > 0 && ttl < fallbackTTL {
		fallbackTTL = ttl
	}

	initialRaw, curFound, readErr := s.resolveCASInitial(ctx, key, opts.InitialKnown, opts.InitialRaw)
	if readErr != nil {
		return runner.onOutage(ctx, fallbackTTL, readErr)
	}
	return runner.runRetryLoop(ctx, retries, fallbackTTL, initialRaw, curFound, !opts.InitialKnown, beforeSeq)
}

func (s *Store) resolveCASInitial(ctx context.Context, key string, initialKnown bool, initialRaw []byte) ([]byte, bool, error) {
	if initialKnown {
		if len(initialRaw) > 0 {
			return initialRaw, true, nil
		}
		return nil, false, nil
	}
	return s.ReadBackendOnlyWithErr(ctx, key)
}

func (r *casJSONRunner[T]) runRetryLoop(
	ctx context.Context,
	retries int,
	fallbackTTL time.Duration,
	initialRaw []byte,
	curFound, fromBackend bool,
	beforeSeq uint64,
) (T, bool, error) {
	curRaw := initialRaw
	for attempt := range retries {
		var candidate T
		exists := curFound && len(curRaw) > 0 && json.Unmarshal(curRaw, &candidate) == nil
		changed, merr := r.mutate(&candidate, exists)
		if merr != nil {
			return r.decodeAuth(curRaw, initialRaw), false, merr
		}
		if !changed {
			if fromBackend {
				r.cacheVerified(curRaw, curFound, beforeSeq)
			}
			return candidate, false, nil
		}
		encoded, merr := r.encodeChecked(&candidate)
		if merr != nil {
			return r.decodeAuth(curRaw, initialRaw), false, merr
		}
		rev := r.revOf(&candidate)
		if curFound && len(curRaw) > MaxSingleKVBytes {
			_ = r.store.writeItems(ctx, !r.opts.BackendOnly, pluginsdk.KVItem{Key: r.key, Value: encoded, TTL: r.ttl})
			r.publish(ctx, &candidate, encoded, rev)
			return candidate, true, nil
		}
		res, preSeq, casErr := r.store.execFencedCAS(ctx, r.key, pluginsdk.KVCASRequest{
			ExpectFound: curFound, Expect: curRaw, Value: encoded, TTL: r.ttl,
		}, rev, r.opts.BackendOnly)
		if casErr == nil && res.Swapped {
			r.publish(ctx, &candidate, encoded, rev)
			return candidate, true, nil
		}
		if errors.Is(casErr, pluginsdk.ErrKVCASUnsupported) {
			_ = r.store.writeItems(ctx, !r.opts.BackendOnly, pluginsdk.KVItem{Key: r.key, Value: encoded, TTL: r.ttl})
			r.publish(ctx, &candidate, encoded, rev)
			return candidate, true, nil
		}
		if casErr != nil {
			if !r.opts.BackendOnly && ctx.Err() == nil {
				return r.onOutage(ctx, fallbackTTL, casErr)
			}
			return r.decodeAuth(curRaw, initialRaw), false, casErr
		}
		beforeSeq, curFound, curRaw, fromBackend = preSeq, res.Found && len(res.Current) > 0, res.Current, true
		if attempt+1 < retries && !sleepWithContext(ctx, jitterBackoff()) {
			r.cacheVerified(curRaw, curFound, beforeSeq)
			return r.decodeAuth(curRaw, initialRaw), false, ctx.Err()
		}
	}
	if fromBackend {
		r.cacheVerified(curRaw, curFound, beforeSeq)
	}
	return r.decodeAuth(curRaw, initialRaw), false, ErrCASExhausted
}

// ClaimOrUpdateRawCAS executes a per-key shard-locked raw byte Compare-And-Swap loop ([P2] F-13).
func (s *Store) ClaimOrUpdateRawCAS(ctx context.Context, key string, ttl time.Duration, step func(cur []byte) (next []byte, deleteKey, abort bool)) ([]byte, bool, error) {
	return s.ClaimOrUpdateRawCASWithInitial(ctx, key, ttl, false, nil, step)
}

// ClaimOrUpdateRawCASWithInitial executes ClaimOrUpdateRawCAS, skipping the initial KV.Get when initialKnown is true.
func (s *Store) ClaimOrUpdateRawCASWithInitial(
	ctx context.Context,
	key string,
	ttl time.Duration,
	initialKnown bool,
	initialRaw []byte,
	step func(cur []byte) (next []byte, deleteKey, abort bool),
) ([]byte, bool, error) {
	if step == nil || key == "" {
		return nil, false, nil
	}
	if s.host == nil || s.host.KV() == nil {
		cur, found := s.PeekL1(key)
		next, del, abort := step(cur)
		switch {
		case abort:
			return cur, false, nil
		case del:
			s.DeleteL1(key)
			return nil, found, nil
		case len(next) > MaxSafeKVValueBytes:
			return cur, false, ErrValueTooLarge
		default:
			s.PutL1AndClearDirty(key, next, ttl)
			return append([]byte(nil), next...), true, nil
		}
	}
	curRaw, curFound, err := s.resolveCASInitial(ctx, key, initialKnown, initialRaw)
	if err != nil {
		return nil, false, err
	}
	for attempt := range DefaultCASRetries {
		var arg []byte
		if curFound {
			arg = curRaw
		}
		next, del, abort := step(arg)
		if abort || (del && !curFound) {
			if del && !curFound {
				s.DeleteL1(key)
				return nil, false, nil
			}
			return append([]byte(nil), arg...), false, nil
		}
		if !del && len(next) > MaxSafeKVValueBytes {
			return append([]byte(nil), arg...), false, ErrValueTooLarge
		}
		res, _, casErr := s.execFencedCAS(ctx, key, pluginsdk.KVCASRequest{
			ExpectFound: curFound, Expect: curRaw, Value: next, Delete: del, TTL: ttl,
		}, 0, false)
		if casErr == nil && res.Swapped {
			if del {
				return nil, true, nil
			}
			return append([]byte(nil), next...), true, nil
		}
		if errors.Is(casErr, pluginsdk.ErrKVCASUnsupported) {
			if del {
				derr := s.DeleteNow(ctx, key)
				return nil, derr == nil, derr
			}
			werr := s.WriteNow(ctx, pluginsdk.KVItem{Key: key, Value: next, TTL: ttl})
			return append([]byte(nil), next...), werr == nil, werr
		}
		if casErr != nil {
			return append([]byte(nil), arg...), false, casErr
		}
		curFound, curRaw = res.Found, res.Current
		if attempt+1 < DefaultCASRetries && !sleepWithContext(ctx, jitterBackoff()) {
			return append([]byte(nil), curRaw...), false, ctx.Err()
		}
	}
	return append([]byte(nil), curRaw...), false, ErrCASExhausted
}

// CASDeleteIf conditionally deletes key under its per-key shard lock only when key exists and pred(cur) holds ([P2] F-13).
func (s *Store) CASDeleteIf(ctx context.Context, key string, pred func(cur []byte) bool) (deleted bool, err error) {
	if pred == nil {
		return false, nil
	}
	_, swapped, err := s.ClaimOrUpdateRawCAS(ctx, key, 0, func(cur []byte) ([]byte, bool, bool) {
		if len(cur) == 0 || !pred(cur) {
			return nil, false, true
		}
		return nil, true, false
	})
	return swapped, err
}

func (s *Store) execFencedCAS(ctx context.Context, key string, req pluginsdk.KVCASRequest, rev uint64, backendOnly bool) (pluginsdk.KVCASResult, uint64, error) {
	unlock := s.lockKey(key)
	defer unlock()
	s.mu.RLock()
	preSeq := s.keySeq[key]
	s.mu.RUnlock()
	res, err := pluginsdk.KVCompareAndSwap(ctx, s.host.KV(), s.namespace, key, req)
	if err == nil && res.Swapped {
		s.commitLocalCASState(key, req.Value, req.TTL, rev, req.Delete, backendOnly)
	}
	return res, preSeq, err
}

func (s *Store) commitLocalCASState(key string, val []byte, ttl time.Duration, rev uint64, del, backendOnly bool) {
	nowMs := s.NowMs()
	s.mu.Lock()
	s.bumpSeqLocked(key)
	delete(s.dirty, key)
	if del || backendOnly {
		delete(s.l1, key)
	} else {
		s.putL1Locked(key, val, ttl, rev, nowMs)
	}
	s.mu.Unlock()
}
