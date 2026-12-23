package snapshot

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// source is a load function whose answers the test sets; gate, when set,
// holds every load until it is closed.
type source struct {
	mu    sync.Mutex
	val   int
	err   error
	gate  chan struct{}
	calls atomic.Int32
}

func (s *source) set(val int, err error) {
	s.mu.Lock()
	s.val, s.err = val, err
	s.mu.Unlock()
}

func (s *source) hold() chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gate = make(chan struct{})
	return s.gate
}

func (s *source) load(context.Context) (int, error) {
	s.calls.Add(1)
	s.mu.Lock()
	gate := s.gate
	s.mu.Unlock()
	if gate != nil {
		<-gate
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.val, s.err
}

func get(t *testing.T, v *Value[int]) int {
	t.Helper()
	got, err := v.Get(context.Background())
	require.NoError(t, err)
	return got
}

func TestColdLoadThenCached(t *testing.T) {
	src := &source{val: 1}
	v := New("test", time.Hour, src.load)
	require.Equal(t, 1, get(t, v))
	src.set(2, nil)
	require.Equal(t, 1, get(t, v), "fresh: no load")
	require.EqualValues(t, 1, src.calls.Load())
}

// Past the TTL every reader gets the old value at once and one background
// load refreshes it.
func TestStaleWhileRevalidate(t *testing.T) {
	src := &source{val: 1}
	v := New("test", time.Hour, src.load)
	require.Equal(t, 1, get(t, v))
	v.SetTTL(0)
	src.set(2, nil)
	gate := src.hold()
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := v.Get(context.Background())
			assert.NoError(t, err)
			assert.Equal(t, 1, got, "stale: the old value without waiting")
		}()
	}
	wg.Wait()
	close(gate)
	require.Eventually(t, func() bool { got, _ := v.Peek(); return got == 2 }, time.Second, time.Millisecond)
	require.EqualValues(t, 2, src.calls.Load(), "one background load for all stale readers")
}

func TestConcurrentColdReadersShareOneLoad(t *testing.T) {
	src := &source{val: 7}
	gate := src.hold()
	v := New("test", time.Hour, src.load)
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := v.Get(context.Background())
			assert.NoError(t, err)
			assert.Equal(t, 7, got)
		}()
	}
	require.Eventually(t, func() bool { return src.calls.Load() == 1 }, time.Second, time.Millisecond)
	close(gate)
	wg.Wait()
	require.EqualValues(t, 1, src.calls.Load())
}

// An invalidation is seen at once: the next read waits for a new load
// instead of answering with the value it replaced, even when the TTL ran
// out.
func TestInvalidateNextReadLoads(t *testing.T) {
	src := &source{val: 1}
	v := New("test", time.Hour, src.load)
	require.Equal(t, 1, get(t, v))
	src.set(2, nil)
	v.Invalidate()
	require.Equal(t, 2, get(t, v))

	v.SetTTL(0)
	src.set(3, nil)
	v.Invalidate()
	require.Equal(t, 3, get(t, v), "stale and invalidated: waits, no stale answer")
}

// A load begun before an invalidation is not kept, and a reader after the
// invalidation does not join it.
func TestInvalidateDuringLoad(t *testing.T) {
	src := &source{val: 1}
	gate := src.hold()
	v := New("test", time.Hour, src.load)
	first := make(chan int)
	go func() { got, _ := v.Get(context.Background()); first <- got }()
	require.Eventually(t, func() bool { return src.calls.Load() == 1 }, time.Second, time.Millisecond)
	v.Invalidate()
	second := make(chan int)
	go func() { got, _ := v.Get(context.Background()); second <- got }()
	require.Eventually(t, func() bool { return src.calls.Load() == 2 }, time.Second, time.Millisecond, "a new load")
	src.set(2, nil)
	close(gate)
	<-first
	require.Equal(t, 2, <-second)
	_, _ = v.Get(context.Background())
	require.EqualValues(t, 2, src.calls.Load())
}

// Before any load succeeded a reader gets the failure and what the load
// returned; the next load waits ErrorTTL, and an invalidation retries at
// once.
func TestColdFailure(t *testing.T) {
	boom := errors.New("boom")
	src := &source{val: -1, err: boom}
	v := New("test", time.Hour, src.load)
	got, err := v.Get(context.Background())
	require.ErrorIs(t, err, boom)
	require.Equal(t, -1, got, "what the failed load returned")
	src.set(5, nil)
	_, err = v.Get(context.Background())
	require.ErrorIs(t, err, boom, "held back for ErrorTTL")
	require.EqualValues(t, 1, src.calls.Load())
	_, ok := v.Peek()
	require.False(t, ok)
	v.Invalidate()
	require.Equal(t, 5, get(t, v))
}

// A failed refresh keeps the cached value.
func TestFailedRefreshKeepsValue(t *testing.T) {
	src := &source{val: 1}
	v := New("test", time.Hour, src.load)
	require.Equal(t, 1, get(t, v))
	v.SetTTL(0)
	src.set(0, errors.New("down"))
	require.Equal(t, 1, get(t, v))
	require.Eventually(t, func() bool { return src.calls.Load() == 2 }, time.Second, time.Millisecond)
	time.Sleep(10 * time.Millisecond)
	require.Equal(t, 1, get(t, v), "kept; the next load waits ErrorTTL")
	require.EqualValues(t, 2, src.calls.Load())
}

func TestReaderLeavesWithItsContext(t *testing.T) {
	src := &source{val: 1}
	gate := src.hold()
	defer close(gate)
	v := New("test", time.Hour, src.load)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := v.Get(ctx)
	require.ErrorIs(t, err, context.Canceled)
}

func TestMapInvalidateByKeyAndFunc(t *testing.T) {
	var calls atomic.Int32
	m := NewMap("test", time.Hour, func(_ context.Context, k int) ([]int, error) {
		calls.Add(1)
		return []int{k, k * 10}, nil
	})
	for _, k := range []int{1, 2, 3} {
		_, err := m.Get(context.Background(), k)
		require.NoError(t, err)
	}
	m.Invalidate(1)
	_, ok := m.Peek(1)
	require.False(t, ok)
	_, ok = m.Peek(2)
	require.True(t, ok, "other keys stay")
	m.InvalidateFunc(func(_ int, v []int) bool { return v[1] == 30 })
	_, ok = m.Peek(3)
	require.False(t, ok)
	_, ok = m.Peek(2)
	require.True(t, ok)
	m.Put(9, []int{9})
	got, err := m.Get(context.Background(), 9)
	require.NoError(t, err)
	require.Equal(t, []int{9}, got)
	m.InvalidateAll()
	_, ok = m.Peek(2)
	require.False(t, ok)
	require.EqualValues(t, 3, calls.Load())
}

// A reader that saw the entry empty but reaches the flight only after the
// load finished does not load again; one that holds an entry dropped by an
// invalidation still loads (and never hands out the replaced value).
func TestLateReaderDoesNotReload(t *testing.T) {
	src := &source{val: 7}
	m := NewMap("test", time.Hour, func(ctx context.Context, _ struct{}) (int, error) { return src.load(ctx) })
	m.mu.Lock()
	m.seq++
	late := &entry[int]{id: m.seq} // what the straggler saw: no value yet
	m.entries[struct{}{}] = late
	m.mu.Unlock()
	got, err := m.Get(t.Context(), struct{}{})
	require.NoError(t, err)
	require.Equal(t, 7, got)

	r := (<-m.start(t.Context(), struct{}{}, late)).Val.(result[int])
	require.Equal(t, 7, r.val)
	require.EqualValues(t, 1, src.calls.Load(), "a late reader joins the finished load")

	m.InvalidateAll()
	src.set(8, nil)
	r = (<-m.start(t.Context(), struct{}{}, late)).Val.(result[int])
	require.Equal(t, 8, r.val, "an invalidated entry loads again")
	require.EqualValues(t, 2, src.calls.Load())
}

// A load is detached from its reader but bounded by LoadTimeout: a reader
// that left does not end it, and a hung connection cannot keep it forever.
func TestLoadDetachedButBounded(t *testing.T) {
	type seen struct {
		err      error
		deadline time.Time
		ok       bool
	}
	got := make(chan seen, 1)
	v := New("test", time.Hour, func(ctx context.Context) (int, error) {
		d, ok := ctx.Deadline()
		got <- seen{ctx.Err(), d, ok}
		return 1, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the reader left before the load began
	_, _ = v.Get(ctx)
	l := <-got
	require.NoError(t, l.err, "the reader's cancellation reached the load")
	require.True(t, l.ok, "the load has no deadline")
	require.False(t, l.deadline.After(time.Now().Add(LoadTimeout)))
}
