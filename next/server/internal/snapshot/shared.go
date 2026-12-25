package snapshot

import (
	"context"
	"sync"
	"time"
)

const (
	// LiveAge is how old the live state (cooldowns, usage, slots in use,
	// queued accounts) that a node's requests share may be. It chooses which
	// account to try first; what turns a request away or moves a session is
	// read again first (Fresh).
	LiveAge = 200 * time.Millisecond
	// idleAge is how long a Shared keeps a value nothing reads.
	idleAge = time.Minute
)

// Shared lets the node's concurrent readers of live state share one read. No
// reader gets a value read longer than maxAge ago: past it, readers wait. An
// age counts from when the read began, as the value may be that old. Unlike
// Map, a failure is never kept nor covered by an older value: the readers
// that waited for the read get it, and the next reader reads again. Fresh does
// not take the failure of a read that began before it either.
type Shared[K comparable, V any] struct {
	maxAge time.Duration
	load   func(context.Context, []K) ([]V, error)

	mu      sync.RWMutex
	entries map[K]*shared[V]
	sweptAt time.Time
	last    time.Time // the latest stamp
}

// shared is the state of one key. Readers waiting for a read hold on to it,
// so one dropped by Invalidate still hands them the value.
type shared[V any] struct {
	val  V
	at   time.Time   // when the read of val began; zero = none yet
	read *sharedRead // the read in progress, nil = none
}

// sharedRead is one read of a batch of keys.
type sharedRead struct {
	began time.Time
	done  chan struct{} // closed when the read ended
	err   error         // set before done closes
}

// NewShared builds a Shared; load returns the values of keys, in order.
func NewShared[K comparable, V any](maxAge time.Duration, load func(context.Context, []K) ([]V, error)) *Shared[K, V] {
	return &Shared[K, V]{maxAge: maxAge, load: load, entries: map[K]*shared[V]{}}
}

// Get returns the values of keys, in order, each read at most maxAge ago.
func (s *Shared[K, V]) Get(ctx context.Context, keys []K) ([]V, error) {
	return s.readSince(ctx, keys, time.Now().Add(-s.maxAge), false)
}

// Fresh is Get of values whose read began after the call.
func (s *Shared[K, V]) Fresh(ctx context.Context, keys []K) ([]V, error) {
	s.mu.Lock()
	since := s.stamp()
	s.mu.Unlock()
	return s.readSince(ctx, keys, since, true)
}

// Peek returns the value kept for k, of any age, without reading it.
func (s *Shared[K, V]) Peek(k K) (v V, ok bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	e := s.entries[k]
	if e == nil || e.at.IsZero() {
		return v, false
	}
	return e.val, true
}

// Invalidate drops the values of keys; a read already begun does not keep its
// own.
func (s *Shared[K, V]) Invalidate(keys ...K) {
	s.mu.Lock()
	for _, k := range keys {
		delete(s.entries, k)
	}
	s.mu.Unlock()
}

// readSince returns the values of keys, each of a read begun at since or
// later. The failure of an earlier read it waited for is its answer too,
// unless retry: then it looks again, and by then nothing older is in progress.
func (s *Shared[K, V]) readSince(ctx context.Context, keys []K, since time.Time, retry bool) ([]V, error) {
	out, missing := s.cached(keys, since)
	if len(missing) == 0 {
		return out, nil
	}
	old := make([]K, len(missing))
	for i, at := range missing {
		old[i] = keys[at]
	}
	held := make([]*shared[V], len(old))
	for {
		reads := s.join(ctx, old, held, since)
		if len(reads) == 0 {
			s.fill(out, missing, held)
			return out, nil
		}
		for _, r := range reads {
			select {
			case <-r.done:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			if r.err != nil && !(retry && r.began.Before(since)) {
				return nil, r.err
			}
		}
	}
}

// cached returns the values of keys that are not older than since, and the
// indexes of the others. With thousands of keys nearly every reader has few
// others or none, so the walk over all of them only takes the read lock.
func (s *Shared[K, V]) cached(keys []K, since time.Time) (out []V, missing []int) {
	out = make([]V, len(keys))
	s.mu.RLock()
	defer s.mu.RUnlock()
	for i, k := range keys {
		e := s.entries[k]
		if e == nil || e.at.Before(since) {
			missing = append(missing, i)
			continue
		}
		out[i] = e.val
	}
	return out, missing
}

// fill sets the values of held in out, at the indexes missing.
func (s *Shared[K, V]) fill(out []V, missing []int, held []*shared[V]) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for i, e := range held {
		out[missing[i]] = e.val
	}
}

// join points held at the entry of each key and returns the reads to wait for
// before looking again: those in progress of the keys older than since, and
// one it starts for the keys nobody is reading. None: every held value is
// recent enough.
func (s *Shared[K, V]) join(ctx context.Context, keys []K, held []*shared[V], since time.Time) []*sharedRead {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.stamp()
	own := &sharedRead{began: now, done: make(chan struct{})}
	var missing []K
	var entries []*shared[V]
	var reads []*sharedRead
	joined := map[*sharedRead]bool{}
	for i, k := range keys {
		// The value this reader waited for serves it even when it was
		// invalidated since: the read began recently enough.
		if held[i] != nil && !held[i].at.Before(since) {
			continue
		}
		e := s.entries[k]
		if e == nil {
			e = &shared[V]{}
			s.entries[k] = e
		}
		held[i] = e
		if !e.at.Before(since) {
			continue
		}
		if e.read == nil {
			e.read = own
			missing, entries = append(missing, k), append(entries, e)
		}
		if !joined[e.read] {
			joined[e.read] = true
			reads = append(reads, e.read)
		}
	}
	if len(missing) > 0 {
		s.sweep(now)
		go s.run(ctx, own, missing, entries)
	}
	return reads
}

// stamp is the time, later than every stamp before it however coarse the clock:
// a read begun before a call to Fresh never looks begun after it. s.mu is held.
func (s *Shared[K, V]) stamp() time.Time {
	now := time.Now()
	if !now.After(s.last) {
		now = s.last.Add(1)
	}
	s.last = now
	return now
}

// run reads keys, detached from the reader that started it, and hands the
// outcome to entries.
func (s *Shared[K, V]) run(ctx context.Context, r *sharedRead, keys []K, entries []*shared[V]) {
	ctx, cancel := Detach(ctx)
	defer cancel()
	vals, err := s.load(ctx, keys)
	s.mu.Lock()
	for i, e := range entries {
		e.read = nil
		if err == nil {
			e.val, e.at = vals[i], r.began
		}
	}
	s.mu.Unlock()
	r.err = err
	close(r.done)
}

// sweep drops the values nothing read for idleAge, so that deleted accounts
// and unused models do not stay. A key in use is read again every maxAge, so
// the age of its value tells. It scans at most once per idleAge.
func (s *Shared[K, V]) sweep(now time.Time) {
	if now.Sub(s.sweptAt) < idleAge {
		return
	}
	s.sweptAt = now
	for k, e := range s.entries {
		if e.read == nil && now.Sub(e.at) >= idleAge {
			delete(s.entries, k)
		}
	}
}
