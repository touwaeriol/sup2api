package snapshot

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

// live is a source of live state: the value of key k is k times the version
// the test set when the read began, and a read takes delay.
type live struct {
	mu      sync.Mutex
	version int
	delay   time.Duration
	err     error
	reads   [][]string
}

func (l *live) set(version int, delay time.Duration, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.version, l.delay, l.err = version, delay, err
}

func (l *live) load(ctx context.Context, keys []string) ([]int, error) {
	l.mu.Lock()
	version, delay, err := l.version, l.delay, l.err
	keys = slices.Clone(keys)
	slices.Sort(keys)
	l.reads = append(l.reads, keys)
	l.mu.Unlock()
	select {
	case <-time.After(delay):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	out := make([]int, len(keys))
	for i := range out {
		out[i] = version
	}
	return out, nil
}

// taken returns the keys of each read since the last call.
func (l *live) taken() [][]string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.reads
	l.reads = nil
	return out
}

// answer is what a reader started by async got.
type answer struct {
	vals []int
	err  error
}

func async(read func(context.Context, []string) ([]int, error), ctx context.Context, keys ...string) <-chan answer {
	out := make(chan answer, 1)
	go func() {
		vals, err := read(ctx, keys)
		out <- answer{vals, err}
	}()
	synctest.Wait()
	return out
}

func sharedTest(t *testing.T, run func(t *testing.T, src *live, s *Shared[string, int])) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		src := &live{version: 1, delay: 10 * time.Millisecond}
		run(t, src, NewShared(200*time.Millisecond, src.load))
	})
}

func TestSharedConcurrentReadersShareOneRead(t *testing.T) {
	sharedTest(t, func(t *testing.T, src *live, s *Shared[string, int]) {
		var wg sync.WaitGroup
		for range 100 {
			wg.Go(func() {
				vals, err := s.Get(t.Context(), []string{"a", "b", "a"})
				if err != nil || !slices.Equal(vals, []int{1, 1, 1}) {
					t.Error(vals, err)
				}
			})
		}
		wg.Wait()
		require.Equal(t, [][]string{{"a", "b"}}, src.taken())
	})
}

func TestSharedOverlappingKeysAreReadOnce(t *testing.T) {
	sharedTest(t, func(t *testing.T, src *live, s *Shared[string, int]) {
		first := async(s.Get, t.Context(), "a", "b")
		second := async(s.Get, t.Context(), "b", "c")
		require.Equal(t, answer{vals: []int{1, 1}}, <-first)
		require.Equal(t, answer{vals: []int{1, 1}}, <-second)
		require.Equal(t, [][]string{{"a", "b"}, {"c"}}, src.taken())
	})
}

// Past maxAge readers wait for the new value, and the age counts from when
// the read began, not from when it ended.
func TestSharedReadersWaitPastMaxAge(t *testing.T) {
	sharedTest(t, func(t *testing.T, src *live, s *Shared[string, int]) {
		src.set(1, 150*time.Millisecond, nil)
		require.Equal(t, answer{vals: []int{1}}, <-async(s.Get, t.Context(), "a"))
		src.set(2, 10*time.Millisecond, nil)
		time.Sleep(50 * time.Millisecond) // 200ms after the read began
		require.Equal(t, answer{vals: []int{1}}, <-async(s.Get, t.Context(), "a"))
		require.Len(t, src.taken(), 1)
		time.Sleep(time.Millisecond)
		require.Equal(t, answer{vals: []int{2}}, <-async(s.Get, t.Context(), "a"))
	})
}

// A read slower than maxAge does not serve the readers that came more than
// maxAge after it began: they wait for the next one, which they share.
func TestSharedSlowReadServesOnlyRecentReaders(t *testing.T) {
	sharedTest(t, func(t *testing.T, src *live, s *Shared[string, int]) {
		src.set(1, time.Second, nil)
		first := async(s.Get, t.Context(), "a")
		src.set(2, time.Second, nil)
		time.Sleep(500 * time.Millisecond)
		late, later := async(s.Get, t.Context(), "a"), async(s.Get, t.Context(), "a")
		require.Equal(t, answer{vals: []int{1}}, <-first)
		require.Equal(t, answer{vals: []int{2}}, <-late)
		require.Equal(t, answer{vals: []int{2}}, <-later)
		require.Len(t, src.taken(), 2)
	})
}

func TestSharedInvalidateDropsTheReadInProgress(t *testing.T) {
	sharedTest(t, func(t *testing.T, src *live, s *Shared[string, int]) {
		before := async(s.Get, t.Context(), "a", "b")
		src.set(2, 20*time.Millisecond, nil)
		s.Invalidate("a")
		after := async(s.Get, t.Context(), "a", "b")
		require.Equal(t, answer{vals: []int{1, 1}}, <-before, "who came before the change keeps its read")
		require.Equal(t, answer{vals: []int{2, 1}}, <-after, "who came after never joins it")
		require.Equal(t, answer{vals: []int{2, 1}}, <-async(s.Get, t.Context(), "a", "b"), "the old read was not kept")
		require.Equal(t, [][]string{{"a", "b"}, {"a"}}, src.taken())
		s.Invalidate("b")
		require.Equal(t, answer{vals: []int{2, 2}}, <-async(s.Get, t.Context(), "a", "b"))
		require.Equal(t, [][]string{{"b"}}, src.taken())
	})
}

func TestSharedFreshTakesOnlyLaterReads(t *testing.T) {
	sharedTest(t, func(t *testing.T, src *live, s *Shared[string, int]) {
		get := async(s.Get, t.Context(), "a")
		src.set(2, 10*time.Millisecond, nil)
		time.Sleep(time.Millisecond)
		one, two := async(s.Fresh, t.Context(), "a"), async(s.Fresh, t.Context(), "a")
		require.Equal(t, answer{vals: []int{1}}, <-get)
		require.Equal(t, answer{vals: []int{2}}, <-one)
		require.Equal(t, answer{vals: []int{2}}, <-two)
		require.Len(t, src.taken(), 2, "concurrent Fresh readers share theirs")
		require.Equal(t, answer{vals: []int{2}}, <-async(s.Get, t.Context(), "a"))
		require.Empty(t, src.taken(), "Get takes what Fresh read")
	})
}

// The clock may not have moved since an earlier read began (here it stands
// still): neither its value nor its failure is Fresh's.
func TestSharedFreshInTheSameTick(t *testing.T) {
	sharedTest(t, func(t *testing.T, src *live, s *Shared[string, int]) {
		src.set(1, 0, nil)
		require.Equal(t, answer{vals: []int{1}}, <-async(s.Get, t.Context(), "a"))
		src.set(2, 0, nil)
		require.Equal(t, answer{vals: []int{2}}, <-async(s.Fresh, t.Context(), "a"))

		src.set(3, time.Second, errors.New("down"))
		s.Invalidate("a")
		get := async(s.Get, t.Context(), "a")
		src.set(4, 0, nil)
		fresh := async(s.Fresh, t.Context(), "a")
		require.Error(t, (<-get).err)
		require.Equal(t, answer{vals: []int{4}}, <-fresh)
	})
}

// A read that began before Fresh was called and failed says nothing of the
// one Fresh waits for; a failure of that one is told, and Get is told of any.
func TestSharedFreshOutlivesAnEarlierFailure(t *testing.T) {
	sharedTest(t, func(t *testing.T, src *live, s *Shared[string, int]) {
		down := errors.New("down")
		src.set(1, time.Second, down)
		get := async(s.Get, t.Context(), "a")
		src.set(2, 10*time.Millisecond, nil)
		time.Sleep(500 * time.Millisecond)
		fresh, late := async(s.Fresh, t.Context(), "a", "b"), async(s.Get, t.Context(), "a")
		require.Equal(t, answer{err: down}, <-get)
		require.Equal(t, answer{err: down}, <-late)
		require.Equal(t, answer{vals: []int{2, 2}}, <-fresh)
		require.Equal(t, [][]string{{"a"}, {"b"}, {"a"}}, src.taken())

		src.set(3, time.Second, down)
		fresh = async(s.Fresh, t.Context(), "a")
		time.Sleep(time.Millisecond)
		again := async(s.Fresh, t.Context(), "a")
		require.Equal(t, answer{err: down}, <-fresh)
		require.Equal(t, answer{err: down}, <-again, "its own read failed too")
		require.Len(t, src.taken(), 2)
	})
}

func TestSharedFailureIsNotKept(t *testing.T) {
	sharedTest(t, func(t *testing.T, src *live, s *Shared[string, int]) {
		down := errors.New("down")
		require.Equal(t, answer{vals: []int{1}}, <-async(s.Get, t.Context(), "a"))
		time.Sleep(time.Second)
		src.set(1, 10*time.Millisecond, down)
		one, two := async(s.Get, t.Context(), "a"), async(s.Get, t.Context(), "a")
		require.Equal(t, answer{err: down}, <-one, "not covered by the older value")
		require.Equal(t, answer{err: down}, <-two)
		require.Len(t, src.taken(), 2)
		src.set(2, 10*time.Millisecond, nil)
		require.Equal(t, answer{vals: []int{2}}, <-async(s.Get, t.Context(), "a"))
	})
}

func TestSharedReaderLeavesAlone(t *testing.T) {
	sharedTest(t, func(t *testing.T, src *live, s *Shared[string, int]) {
		ctx, cancel := context.WithCancel(t.Context())
		starter := async(s.Get, ctx, "a")
		other := async(s.Get, t.Context(), "a")
		cancel()
		require.Equal(t, answer{err: context.Canceled}, <-starter)
		require.Equal(t, answer{vals: []int{1}}, <-other)
		require.Len(t, src.taken(), 1)
	})
}

func TestSharedReadIsBounded(t *testing.T) {
	sharedTest(t, func(t *testing.T, src *live, s *Shared[string, int]) {
		src.set(1, time.Hour, nil)
		begun := time.Now()
		require.Equal(t, answer{err: context.DeadlineExceeded}, <-async(s.Get, t.Context(), "a"))
		require.Equal(t, LoadTimeout, time.Since(begun))
	})
}

func TestSharedForgetsIdleKeys(t *testing.T) {
	sharedTest(t, func(t *testing.T, _ *live, s *Shared[string, int]) {
		require.NoError(t, (<-async(s.Get, t.Context(), "a", "b")).err)
		time.Sleep(idleAge / 2)
		require.NoError(t, (<-async(s.Get, t.Context(), "b")).err)
		require.Len(t, s.entries, 2)
		time.Sleep(idleAge / 2)
		require.NoError(t, (<-async(s.Get, t.Context(), "c")).err)
		require.NotContains(t, s.entries, "a")
		require.Len(t, s.entries, 2)
	})
}

// Readers of overlapping keys, invalidations and expiry at once: under -race,
// and no reader hangs or gets a value older than what it asked for.
func TestSharedConcurrentUse(t *testing.T) {
	var clock sync.Mutex
	version := 0
	s := NewShared(time.Microsecond, func(_ context.Context, keys []int) ([]int, error) {
		clock.Lock()
		defer clock.Unlock()
		out := make([]int, len(keys))
		for i := range out {
			out[i] = version
		}
		return out, nil
	})
	var wg sync.WaitGroup
	for g := range 16 {
		wg.Go(func() {
			for i := range 300 {
				clock.Lock()
				version++
				floor := version
				clock.Unlock()
				k := (g + i) % 5
				s.Invalidate(k)
				read := s.Get
				if i%2 == 0 {
					read = s.Fresh
				}
				vals, err := read(context.Background(), []int{k, (k + 1) % 5, k})
				if err != nil || vals[0] < floor || vals[2] != vals[0] {
					t.Errorf("got %v %v, want at least %d", vals, err, floor)
					return
				}
			}
		})
	}
	wg.Wait()
}

// Peek tells the kept value, however old, and reads nothing.
func TestSharedPeek(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		loads := 0
		s := NewShared(LiveAge, func(_ context.Context, keys []int) ([]int, error) {
			loads++
			return keys, nil
		})
		if v, ok := s.Peek(1); ok || v != 0 {
			t.Fatal(v, ok)
		}
		if _, err := s.Get(t.Context(), []int{1}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * LiveAge)
		if v, ok := s.Peek(1); !ok || v != 1 || loads != 1 {
			t.Fatal(v, ok, loads)
		}
		s.Invalidate(1)
		if _, ok := s.Peek(1); ok {
			t.Fatal("kept after Invalidate")
		}
	})
}

// BenchmarkSharedOneExpired has 100 readers of 5000 keys find one of them
// expired at once, the read of it taking a millisecond.
func BenchmarkSharedOneExpired(b *testing.B) {
	s := NewShared(time.Hour, func(_ context.Context, keys []int) ([]int, error) {
		time.Sleep(time.Millisecond)
		return keys, nil
	})
	keys := make([]int, 5000)
	for i := range keys {
		keys[i] = i
	}
	for b.Loop() {
		s.Invalidate(42)
		var wg sync.WaitGroup
		for range 100 {
			wg.Go(func() {
				if _, err := s.Get(b.Context(), keys); err != nil {
					b.Error(err)
				}
			})
		}
		wg.Wait()
	}
}
