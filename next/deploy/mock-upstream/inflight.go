package main

import (
	"net/http"
	"sort"
	"strconv"
	"sync"
	"time"
)

// inflight counts the API requests being served per upstream API key, so a
// load test can check from the outside that no account ever ran more requests
// at once than its cap (deploy/loadtest/chain):
//
//	GET /__inflight?cap=4   {"now", "peak", "requests", "keys", "max_per_key",
//	                         "at_cap", "over_cap": [{"api_key","peak"}],
//	                         "peaks": {"1": keys whose peak was 1, ...}}
//	DELETE /__inflight      forgets peaks and totals, not what runs now
type inflight struct {
	mu       sync.Mutex
	now      map[string]int
	peak     map[string]int
	total    int
	peakAll  int
	requests int64
}

func newInflight() *inflight {
	return &inflight{now: map[string]int{}, peak: map[string]int{}}
}

func (f *inflight) enter(key string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests++
	f.now[key]++
	f.total++
	f.peak[key] = max(f.peak[key], f.now[key])
	f.peakAll = max(f.peakAll, f.total)
}

func (f *inflight) leave(key string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.total--
	if f.now[key]--; f.now[key] <= 0 {
		delete(f.now, key)
	}
}

// track counts the POST requests of next, the API calls (/__control is one
// too few to matter: it carries no key).
func (f *inflight) track(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := ""
		if r.Method == http.MethodPost {
			key = requestKey(r)
		}
		if key == "" {
			next.ServeHTTP(w, r)
			return
		}
		f.enter(key)
		defer f.leave(key)
		next.ServeHTTP(w, r)
	})
}

type keyPeak struct {
	APIKey string `json:"api_key"`
	Peak   int    `json:"peak"`
}

func (f *inflight) get(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("cap"))
	f.mu.Lock()
	peaks, over, highest, atCap := map[string]int{}, []keyPeak{}, 0, 0
	for k, p := range f.peak {
		peaks[strconv.Itoa(p)]++
		highest = max(highest, p)
		if limit > 0 && p > limit {
			over = append(over, keyPeak{k, p})
		}
	}
	for _, n := range f.now {
		if limit > 0 && n >= limit {
			atCap++
		}
	}
	out := map[string]any{"time": time.Now().UTC(), "now": f.total, "peak": f.peakAll, "requests": f.requests,
		"keys": len(f.peak), "max_per_key": highest, "at_cap": atCap, "peaks": peaks}
	f.mu.Unlock()
	sort.Slice(over, func(i, j int) bool { return over[i].Peak > over[j].Peak })
	out["over_cap"] = over
	writeJSON(w, 200, out)
}

func (f *inflight) reset(w http.ResponseWriter, _ *http.Request) {
	f.mu.Lock()
	f.peak, f.peakAll, f.requests = map[string]int{}, f.total, 0
	for k, n := range f.now {
		f.peak[k] = n
	}
	f.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}
