// Package snapshot caches what the request path reads from the database:
// configuration loaded whole in one query (Value) and rows kept by key
// (Map).
//
//   - The first read of a key waits for one load; concurrent readers join it
//     (single flight).
//   - Past the TTL a read gets the cached value at once while one background
//     load refreshes it (stale-while-revalidate), so requests do not wait for
//     the database once a value was loaded.
//   - A failed load keeps the cached value, and the next load waits ErrorTTL;
//     before any load succeeded, readers get the failure (and what the failed
//     load returned) as before there was a cache.
//   - Invalidate drops the value: the next read waits for a new load, so a
//     change announced by an event takes effect at once and is never answered
//     with the value it replaced. A load begun before the invalidation is
//     handed to the readers that waited for it but not kept, and a reader
//     after the invalidation never joins it.
//
// Loads run detached from the reader's context (a client that went away
// fails them for no one), bounded by LoadTimeout (a hung connection does
// not keep them forever); a reader that waits can still leave with its
// context.
//
// Shared is for live state in Redis, which readers take no older than a
// moment: it reads a batch of keys at once, and past their age readers wait
// for the new values instead of getting the old ones.
package snapshot

import (
	"context"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

const (
	// ErrorTTL is how long a failed load holds back the next one; reads
	// meanwhile get the cached value, or the failure when there is none.
	ErrorTTL = 2 * time.Second
	// LoadTimeout bounds a load detached from its readers (Detach).
	LoadTimeout = 10 * time.Second
	// logEvery throttles the warnings of failed loads, per cache.
	logEvery = time.Minute
)

// Map caches the value of each key, loaded by load.
type Map[K comparable, V any] struct {
	name string
	load func(context.Context, K) (V, error)

	mu       sync.Mutex
	ttl      time.Duration
	entries  map[K]*entry[V]
	seq      uint64
	flight   singleflight.Group
	loggedAt time.Time
	dropped  int // failures not logged since loggedAt
}

type entry[V any] struct {
	// id keys the entry's loads: an entry made after an invalidation never
	// joins a load of the one it replaced.
	id uint64
	// val is the last value loaded; while has is false, what the last
	// failed load returned with its error err.
	val     V
	has     bool
	err     error
	at      time.Time // when val was loaded
	retryAt time.Time // no load before this, after a failure
}

// result is what one load hands to its readers.
type result[V any] struct {
	val V
	err error
}

// NewMap builds a cache whose values are fresh for ttl; name labels its
// log lines.
func NewMap[K comparable, V any](name string, ttl time.Duration, load func(context.Context, K) (V, error)) *Map[K, V] {
	return &Map[K, V]{name: name, ttl: ttl, load: load, entries: map[K]*entry[V]{}}
}

// Get returns the value of k (see the package comment).
func (m *Map[K, V]) Get(ctx context.Context, k K) (V, error) {
	now := time.Now()
	m.mu.Lock()
	e := m.entries[k]
	if e == nil {
		m.seq++
		e = &entry[V]{id: m.seq}
		m.entries[k] = e
	}
	val, has, err, at, retryAt, ttl := e.val, e.has, e.err, e.at, e.retryAt, m.ttl
	m.mu.Unlock()
	switch {
	case has && now.Sub(at) < ttl:
		return val, nil
	case now.Before(retryAt):
		return val, err // err is nil when has
	case has:
		m.start(ctx, k, e)
		return val, nil
	}
	select {
	case r := <-m.start(ctx, k, e):
		res := r.Val.(result[V])
		return res.val, res.err
	case <-ctx.Done():
		var zero V
		return zero, ctx.Err()
	}
}

// start begins (or joins) the load of e. A reader that saw e empty or stale
// may get here after the load it should have joined has finished: when e is
// still the entry of k and its value is fresh now, that value is the answer
// and nothing is loaded again (an invalidation replaces the entry, so it
// always loads).
func (m *Map[K, V]) start(ctx context.Context, k K, e *entry[V]) <-chan singleflight.Result {
	return m.flight.DoChan(strconv.FormatUint(e.id, 10), func() (any, error) {
		if v, ok := m.fresh(k, e); ok {
			return result[V]{val: v}, nil
		}
		ctx, cancel := Detach(ctx)
		defer cancel()
		return m.read(ctx, k, e), nil
	})
}

// Detach is ctx without its cancellation, bounded by LoadTimeout: the
// context of a load shared by readers that may leave.
func Detach(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), LoadTimeout)
}

// fresh returns the value of e when e is the entry of k and was loaded
// within the TTL.
func (m *Map[K, V]) fresh(k K, e *entry[V]) (V, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.entries[k] == e && e.has && time.Since(e.at) < m.ttl {
		return e.val, true
	}
	var zero V
	return zero, false
}

// read loads k and keeps the outcome in e unless e was invalidated since.
// Its readers get the new value, or after a failure the cached one (the
// failure when there is none).
func (m *Map[K, V]) read(ctx context.Context, k K, e *entry[V]) result[V] {
	v, err := m.load(ctx, k)
	now := time.Now()
	m.mu.Lock()
	live := m.entries[k] == e
	if err == nil {
		if live {
			e.val, e.has, e.err, e.at, e.retryAt = v, true, nil, now, time.Time{}
		}
		m.mu.Unlock()
		return result[V]{val: v}
	}
	if live {
		e.retryAt = now.Add(ErrorTTL)
		if !e.has {
			e.val, e.err = v, err
		}
	}
	out := result[V]{val: v, err: err}
	if e.has {
		out = result[V]{val: e.val}
	}
	dropped, log := m.dropped, now.Sub(m.loggedAt) >= logEvery
	if log {
		m.loggedAt, m.dropped = now, 0
	} else {
		m.dropped++
	}
	m.mu.Unlock()
	if log {
		slog.WarnContext(ctx, "snapshot: load failed", "cache", m.name, "key", k, "err", err,
			"keeping_cached", out.err == nil, "unlogged_failures", dropped)
	}
	return out
}

// Peek returns the cached value of k, of any age, without loading; false
// when there is none (never loaded, or invalidated since).
func (m *Map[K, V]) Peek(k K) (V, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e := m.entries[k]; e != nil && e.has {
		return e.val, true
	}
	var zero V
	return zero, false
}

// Put stores v as the value of k, loaded now.
func (m *Map[K, V]) Put(k K, v V) {
	m.mu.Lock()
	m.seq++
	m.entries[k] = &entry[V]{id: m.seq, val: v, has: true, at: time.Now()}
	m.mu.Unlock()
}

// Invalidate drops the values of keys.
func (m *Map[K, V]) Invalidate(keys ...K) {
	m.mu.Lock()
	for _, k := range keys {
		delete(m.entries, k)
	}
	m.mu.Unlock()
}

// InvalidateFunc drops the values for which drop reports true, and every
// key without a value yet (its load may have read what drop is about).
func (m *Map[K, V]) InvalidateFunc(drop func(K, V) bool) {
	m.mu.Lock()
	for k, e := range m.entries {
		if !e.has || drop(k, e.val) {
			delete(m.entries, k)
		}
	}
	m.mu.Unlock()
}

// InvalidateAll drops every value.
func (m *Map[K, V]) InvalidateAll() {
	m.mu.Lock()
	m.entries = map[K]*entry[V]{}
	m.mu.Unlock()
}

// SetTTL changes how long values stay fresh.
func (m *Map[K, V]) SetTTL(ttl time.Duration) {
	m.mu.Lock()
	m.ttl = ttl
	m.mu.Unlock()
}

// Value caches one value loaded whole, such as a set of settings rows.
type Value[V any] struct{ m *Map[struct{}, V] }

// New builds a Value fresh for ttl; name labels its log lines.
func New[V any](name string, ttl time.Duration, load func(context.Context) (V, error)) *Value[V] {
	return &Value[V]{m: NewMap(name, ttl, func(ctx context.Context, _ struct{}) (V, error) { return load(ctx) })}
}

// Get returns the value (see the package comment).
func (v *Value[V]) Get(ctx context.Context) (V, error) { return v.m.Get(ctx, struct{}{}) }

// Peek returns the cached value without loading; false when there is none.
func (v *Value[V]) Peek() (V, bool) { return v.m.Peek(struct{}{}) }

// Put stores v as the value, loaded now.
func (v *Value[V]) Put(val V) { v.m.Put(struct{}{}, val) }

// Invalidate drops the value: the next Get waits for a new load.
func (v *Value[V]) Invalidate() { v.m.InvalidateAll() }

// SetTTL changes how long the value stays fresh.
func (v *Value[V]) SetTTL(ttl time.Duration) { v.m.SetTTL(ttl) }
