package kvstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

func TestKVStoreStrictDependencyDAGAndZeroBusinessTypes(t *testing.T) {
	allowedNonStd := map[string]bool{
		"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim": true,
		"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk":                    true,
		"github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1":                 true,
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	fset := token.NewFileSet()
	checked := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		checked++
		f, err := parser.ParseFile(fset, filepath.Clean(name), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("ParseFile(%s): %v", name, err)
		}
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			if p == "os/exec" {
				t.Fatalf("%s imports forbidden os/exec", name)
			}
			if strings.Contains(p, ".") && !allowedNonStd[p] {
				t.Fatalf("%s imports forbidden dependency %q", name, p)
			}
		}
	}
	if checked == 0 {
		t.Fatal("expected production files in internal/kvstore")
	}
}

type fakeKVEntry struct {
	val     []byte
	expires time.Time
}

type fakeBackend struct {
	pluginsdk.Host
	mu          sync.Mutex
	clock       func() time.Time
	kv          map[string]fakeKVEntry
	published   []BroadcastMsg
	getCalls    atomic.Int64
	casCalls    atomic.Int64
	onGetMany   func(keys []string)
	casOverride func(key string, req pluginsdk.KVCASRequest) (pluginsdk.KVCASResult, error, bool)
	kvErr       error
}

func newFakeBackend(clock func() time.Time) *fakeBackend {
	return &fakeBackend{
		clock: clock,
		kv:    make(map[string]fakeKVEntry),
	}
}

func (b *fakeBackend) Info() pluginsdk.HostInfo { return pluginsdk.HostInfo{NodeID: "node-test"} }
func (b *fakeBackend) KV() pluginsdk.KV         { return b }
func (b *fakeBackend) Locks() pluginsdk.Locks   { return nil }

func (b *fakeBackend) Publish(_ context.Context, _ string, payload []byte) error {
	var msg BroadcastMsg
	if err := json.Unmarshal(payload, &msg); err != nil {
		return err
	}
	b.mu.Lock()
	b.published = append(b.published, msg)
	b.mu.Unlock()
	return nil
}

func (b *fakeBackend) liveLocked(ns, key string) (fakeKVEntry, bool) {
	full := ns + ":" + key
	e, ok := b.kv[full]
	if !ok {
		return fakeKVEntry{}, false
	}
	if !e.expires.IsZero() && !b.clock().Before(e.expires) {
		delete(b.kv, full)
		return fakeKVEntry{}, false
	}
	return e, true
}

func (b *fakeBackend) Get(_ context.Context, ns, key string) ([]byte, bool, error) {
	b.getCalls.Add(1)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.kvErr != nil {
		return nil, false, b.kvErr
	}
	e, ok := b.liveLocked(ns, key)
	if !ok {
		return nil, false, nil
	}
	return append([]byte(nil), e.val...), true, nil
}

func (b *fakeBackend) Set(_ context.Context, ns, key string, val []byte, ttl time.Duration) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.kvErr != nil {
		return b.kvErr
	}
	var exp time.Time
	if ttl > 0 {
		exp = b.clock().Add(ttl)
	}
	b.kv[ns+":"+key] = fakeKVEntry{val: append([]byte(nil), val...), expires: exp}
	return nil
}

func (b *fakeBackend) Delete(_ context.Context, ns, key string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.kvErr != nil {
		return b.kvErr
	}
	delete(b.kv, ns+":"+key)
	return nil
}

func (b *fakeBackend) List(_ context.Context, ns, prefix, cursor string, limit int) ([]string, string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.kvErr != nil {
		return nil, "", b.kvErr
	}
	// Simulate 3 keys per cursor page to exercise multi-page (>10 pages) pagination!
	const simulatedPageSize = 3
	if limit > 0 && limit < simulatedPageSize {
		limit = 1
	} else {
		limit = simulatedPageSize
	}
	var all []string
	fullPfx := ns + ":" + prefix
	for fullKey := range b.kv {
		if strings.HasPrefix(fullKey, fullPfx) {
			k := strings.TrimPrefix(fullKey, ns+":")
			if _, ok := b.liveLocked(ns, k); ok {
				all = append(all, k)
			}
		}
	}
	slices.Sort(all)
	start := 0
	if cursor != "" {
		start, _ = strconv.Atoi(cursor)
	}
	if start >= len(all) {
		return nil, "", nil
	}
	end := min(start+limit, len(all))
	next := ""
	if end < len(all) {
		next = strconv.Itoa(end)
	}
	return all[start:end], next, nil
}

func (b *fakeBackend) GetMany(_ context.Context, ns string, keys []string) ([]pluginsdk.KVValue, error) {
	b.mu.Lock()
	hook := b.onGetMany
	err := b.kvErr
	out := make([]pluginsdk.KVValue, len(keys))
	if err == nil {
		for i, k := range keys {
			if e, ok := b.liveLocked(ns, k); ok {
				out[i] = pluginsdk.KVValue{Found: true, Value: append([]byte(nil), e.val...)}
			}
		}
	}
	b.mu.Unlock()
	if hook != nil {
		hook(keys)
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (b *fakeBackend) SetMany(ctx context.Context, ns string, items []pluginsdk.KVItem) error {
	for _, it := range items {
		if err := b.Set(ctx, ns, it.Key, it.Value, it.TTL); err != nil {
			return err
		}
	}
	return nil
}

func (b *fakeBackend) DeleteMany(ctx context.Context, ns string, keys []string) error {
	for _, k := range keys {
		if err := b.Delete(ctx, ns, k); err != nil {
			return err
		}
	}
	return nil
}

func (b *fakeBackend) CompareAndSwap(_ context.Context, ns, key string, req pluginsdk.KVCASRequest) (pluginsdk.KVCASResult, error) {
	b.casCalls.Add(1)
	if b.casOverride != nil {
		if res, err, handled := b.casOverride(key, req); handled {
			return res, err
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.kvErr != nil {
		return pluginsdk.KVCASResult{}, b.kvErr
	}
	cur, found := b.liveLocked(ns, key)
	if found != req.ExpectFound || (found && !bytes.Equal(cur.val, req.Expect)) {
		var curCopy []byte
		if found {
			curCopy = append([]byte(nil), cur.val...)
		}
		return pluginsdk.KVCASResult{Swapped: false, Found: found, Current: curCopy}, nil
	}
	full := ns + ":" + key
	if req.Delete {
		delete(b.kv, full)
		return pluginsdk.KVCASResult{Swapped: true}, nil
	}
	var exp time.Time
	if req.TTL > 0 {
		exp = b.clock().Add(req.TTL)
	}
	cp := append([]byte(nil), req.Value...)
	b.kv[full] = fakeKVEntry{val: cp, expires: exp}
	return pluginsdk.KVCASResult{Swapped: true, Found: true, Current: cp}, nil
}

var _ = (*pluginv1.FieldError)(nil)

func TestP1F05PutL1KeySeqFencingBlocksStaleInFlightGetMany(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 21, 5, 0, 0, 0, time.UTC)
	backend := newFakeBackend(func() time.Time { return now })
	_ = backend.Set(ctx, "telemetry", "k1", []byte(`{"v":"stale_from_backend"}`), time.Hour)

	inFlight := make(chan struct{})
	proceed := make(chan struct{})
	var once sync.Once
	backend.onGetMany = func(_ []string) {
		once.Do(func() {
			close(inFlight)
			<-proceed
		})
	}

	store := New(Config{
		Host:           backend,
		Clock:          func() time.Time { return now },
		Namespace:      "telemetry",
		BroadcastTopic: "state.v1",
	})

	type result struct {
		m map[string][]byte
	}
	done := make(chan result, 1)
	go func() {
		m := store.GetMany(ctx, []string{"k1"}, map[string]time.Duration{"k1": time.Hour})
		done <- result{m: m}
	}()

	<-inFlight
	// While GetMany RPC is in flight with beforeSeq == 0, local caller invokes PutL1!
	store.PutL1("k1", []byte(`{"v":"fresh_local_l1"}`), time.Hour)
	close(proceed)

	res := <-done
	if got := string(res.m["k1"]); got != `{"v":"fresh_local_l1"}` {
		t.Fatalf("GetMany returned stale read %s instead of fresh PutL1 ([P1] F-05)", got)
	}
	if l1, ok := store.PeekL1("k1"); !ok || string(l1) != `{"v":"fresh_local_l1"}` {
		t.Fatalf("PeekL1 clobbered by stale GetMany: ok=%v raw=%s ([P1] F-05)", ok, l1)
	}
}

func TestP1F03OutOfOrderBroadcastRejectionAndDirtyFencing(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 21, 5, 10, 0, 0, time.UTC)
	backend := newFakeBackend(func() time.Time { return now })

	store := New(Config{
		Host:           backend,
		Clock:          func() time.Time { return now },
		Namespace:      "telemetry",
		BroadcastTopic: "state.v1",
		AcceptBroadcast: func(_ string, existingL1, incoming []byte) bool {
			oldGen := gjson.GetBytes(existingL1, "token_gen").Uint()
			newGen := gjson.GetBytes(incoming, "token_gen").Uint()
			if oldGen > 0 && newGen > 0 && newGen < oldGen {
				return false
			}
			oldSeq := gjson.GetBytes(existingL1, "seq").Uint()
			newSeq := gjson.GetBytes(incoming, "seq").Uint()
			return newSeq >= oldSeq
		},
	})

	// 1. Monotonic Revision rejection.
	msgRev5, _ := json.Marshal(BroadcastMsg{
		Event: "thread_sync", AccountID: 7, Key: "thr:meta:7:a",
		TTLSeconds: 600, Revision: 5, Value: json.RawMessage(`{"rev":5,"seq":5}`),
	})
	if _, accepted, err := store.HandleBroadcast("state.v1", msgRev5); err != nil || !accepted {
		t.Fatalf("expected rev 5 broadcast accepted: accepted=%v err=%v", accepted, err)
	}

	msgRev4Stale, _ := json.Marshal(BroadcastMsg{
		Event: "thread_sync", AccountID: 7, Key: "thr:meta:7:a",
		TTLSeconds: 600, Revision: 4, Value: json.RawMessage(`{"rev":4,"seq":99}`),
	})
	if _, accepted, err := store.HandleBroadcast("state.v1", msgRev4Stale); err != nil || accepted {
		t.Fatalf("expected stale rev 4 broadcast rejected ([P1] F-03): accepted=%v err=%v", accepted, err)
	}
	if l1, _ := store.PeekL1("thr:meta:7:a"); string(l1) != `{"rev":5,"seq":5}` {
		t.Fatalf("L1 overwritten by stale rev 4 broadcast: %s", l1)
	}

	// 2. Validator callback rejection even when Revision == 0 (e.g. TokenGeneration / Pool seq).
	msgGen3, _ := json.Marshal(BroadcastMsg{
		Event: "client_sync", AccountID: 7, Key: "cli:state:7",
		TTLSeconds: 600, Value: json.RawMessage(`{"token_gen":3,"seq":10}`),
	})
	if _, accepted, _ := store.HandleBroadcast("state.v1", msgGen3); !accepted {
		t.Fatal("expected token_gen 3 accepted")
	}
	msgGen2Stale, _ := json.Marshal(BroadcastMsg{
		Event: "client_sync", AccountID: 7, Key: "cli:state:7",
		TTLSeconds: 600, Value: json.RawMessage(`{"token_gen":2,"seq":20}`),
	})
	if _, accepted, _ := store.HandleBroadcast("state.v1", msgGen2Stale); accepted {
		t.Fatal("expected lower token_gen 2 broadcast rejected by AcceptBroadcastFunc ([P1] F-03)")
	}
	if l1, _ := store.PeekL1("cli:state:7"); string(l1) != `{"token_gen":3,"seq":10}` {
		t.Fatalf("L1 overwritten by lower token_gen broadcast: %s", l1)
	}

	// 3. Accepted broadcast clears dirty[key] and bumps keySeq so FlushDirty never writes stale dirty!
	_ = backend.Set(ctx, "telemetry", "cli:state:7", []byte(`{"token_gen":4,"seq":30}`), time.Hour)
	store.StageDirty("cli:state:7", []byte(`{"token_gen":3,"seq":11}`), time.Hour)
	msgGen4, _ := json.Marshal(BroadcastMsg{
		Event: "client_sync", AccountID: 7, Key: "cli:state:7",
		TTLSeconds: 600, Value: json.RawMessage(`{"token_gen":4,"seq":30}`),
	})
	if _, accepted, _ := store.HandleBroadcast("state.v1", msgGen4); !accepted {
		t.Fatal("expected newer token_gen 4 accepted")
	}
	if err := store.FlushDirty(ctx); err != nil {
		t.Fatalf("FlushDirty: %v", err)
	}
	if backRaw, ok := store.ReadBackendOnly(ctx, "cli:state:7"); !ok || string(backRaw) != `{"token_gen":4,"seq":30}` {
		t.Fatalf("FlushDirty overwrote newer broadcast state: %s", backRaw)
	}
}

func TestP2F11CASUpdateJSONExhaustionReturnsAuthoritativeCurrent(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 21, 5, 20, 0, 0, time.UTC)
	backend := newFakeBackend(func() time.Time { return now })
	_ = backend.Set(ctx, "telemetry", "pool:1", []byte(`{"v":"initial_v1","rev":1}`), time.Hour)

	var attempts atomic.Int32
	backend.casOverride = func(key string, _ pluginsdk.KVCASRequest) (pluginsdk.KVCASResult, error, bool) {
		if key == "pool:1" {
			n := attempts.Add(1)
			cur := fmt.Sprintf(`{"v":"remote_authoritative_v%d","rev":%d}`, n+1, n+1)
			return pluginsdk.KVCASResult{Swapped: false, Found: true, Current: []byte(cur)}, nil, true
		}
		return pluginsdk.KVCASResult{}, nil, false
	}

	store := New(Config{
		Host:      backend,
		Clock:     func() time.Time { return now },
		Namespace: "telemetry",
	})

	type doc struct {
		V   string `json:"v"`
		Rev uint64 `json:"rev"`
	}
	got, committed, err := CASUpdateJSON(ctx, store, "pool:1", time.Hour, CASOptions[doc]{MaxRetries: 5}, func(cur *doc, _ bool) (bool, error) {
		cur.V = "uncommitted_local_candidate"
		cur.Rev = 999
		return true, nil
	})
	if committed || !errors.Is(err, ErrCASExhausted) {
		t.Fatalf("expected (!committed, ErrCASExhausted), got committed=%v err=%v", committed, err)
	}
	if got.V != "remote_authoritative_v6" || got.Rev != 6 {
		t.Fatalf("CASUpdateJSON returned uncommitted candidate instead of res.Current ([P2] F-11): %+v", got)
	}
	if l1, ok := store.PeekL1("pool:1"); !ok || string(l1) != `{"v":"remote_authoritative_v6","rev":6}` {
		t.Fatalf("L1 failed to cache latest verified res.Current: ok=%v raw=%s", ok, l1)
	}

	// Normal commit succeeds, caches Revision in L1, and publishes BroadcastMsg.
	backend.casOverride = nil
	storePub := New(Config{
		Host:           backend,
		Clock:          func() time.Time { return now },
		Namespace:      "telemetry",
		BroadcastTopic: "state.v1",
	})
	committedDoc, committed, err := CASUpdateJSON(ctx, storePub, "pool:1", time.Hour, CASOptions[doc]{
		BroadcastEvent:  "pool_sync",
		BroadcastAcctID: 1,
		BroadcastRev:    func(d *doc) uint64 { return d.Rev },
	}, func(cur *doc, exists bool) (bool, error) {
		if !exists {
			t.Fatal("expected pool:1 to exist")
		}
		cur.V = "committed_v10"
		cur.Rev = 10
		return true, nil
	})
	if !committed || err != nil || committedDoc.V != "committed_v10" {
		t.Fatalf("expected CAS commit: committed=%v err=%v val=%+v", committed, err, committedDoc)
	}
	if len(backend.published) != 1 || backend.published[0].Revision != 10 {
		t.Fatalf("expected published Revision 10, got %+v", backend.published)
	}
}

func TestP2F13CASDeleteIfAndClaimOrUpdateRawCASUnderKeyShardLock(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 21, 5, 30, 0, 0, time.UTC)
	backend := newFakeBackend(func() time.Time { return now })
	store := New(Config{
		Host:      backend,
		Clock:     func() time.Time { return now },
		Namespace: "telemetry",
	})

	_ = store.WriteBackendOnly(ctx, pluginsdk.KVItem{
		Key:   "cli:auth:42",
		Value: []byte(`{"saved_at_ms":2000,"hash":"new_hash"}`),
		TTL:   30 * time.Minute,
	})
	if _, inL1 := store.PeekL1("cli:auth:42"); inL1 {
		t.Fatal("WriteBackendOnly must not populate L1")
	}

	// Predicate false -> must NOT delete.
	deleted, err := store.CASDeleteIf(ctx, "cli:auth:42", func(cur []byte) bool {
		return gjson.GetBytes(cur, "saved_at_ms").Int() <= 1500
	})
	if err != nil || deleted {
		t.Fatalf("CASDeleteIf should abort when pred is false: deleted=%v err=%v", deleted, err)
	}
	if _, found := store.ReadBackendOnly(ctx, "cli:auth:42"); !found {
		t.Fatal("cli:auth:42 was deleted despite pred=false")
	}

	// Predicate true -> deletes atomically under per-key shard lock.
	deleted, err = store.CASDeleteIf(ctx, "cli:auth:42", func(cur []byte) bool {
		return gjson.GetBytes(cur, "hash").Str == "new_hash"
	})
	if err != nil || !deleted {
		t.Fatalf("CASDeleteIf should delete when pred is true: deleted=%v err=%v", deleted, err)
	}
	if _, found := store.ReadBackendOnly(ctx, "cli:auth:42"); found {
		t.Fatal("cli:auth:42 still present after CASDeleteIf")
	}

	// ClaimOrUpdateRawCAS: subtract exported counter delta while serialized with concurrent writes.
	_ = store.WriteNow(ctx, pluginsdk.KVItem{Key: "shard:1", Value: []byte(`{"count":15}`), TTL: 15 * time.Minute})
	rem, swapped, err := store.ClaimOrUpdateRawCAS(ctx, "shard:1", 15*time.Minute, func(cur []byte) ([]byte, bool, bool) {
		c := gjson.GetBytes(cur, "count").Int()
		left := c - 10
		if left <= 0 {
			return nil, true, false
		}
		return []byte(fmt.Sprintf(`{"count":%d}`, left)), false, false
	})
	if err != nil || !swapped || string(rem) != `{"count":5}` {
		t.Fatalf("ClaimOrUpdateRawCAS partial subtract = (%s, %v, %v)", rem, swapped, err)
	}
	rem2, swapped2, err := store.ClaimOrUpdateRawCAS(ctx, "shard:1", 15*time.Minute, func(cur []byte) ([]byte, bool, bool) {
		if gjson.GetBytes(cur, "count").Int() <= 5 {
			return nil, true, false
		}
		return nil, false, true
	})
	if err != nil || !swapped2 || rem2 != nil {
		t.Fatalf("ClaimOrUpdateRawCAS delete = (%s, %v, %v)", rem2, swapped2, err)
	}
	if _, inL1 := store.PeekL1("shard:1"); inL1 {
		t.Fatal("ClaimOrUpdateRawCAS delete must evict L1")
	}
}

func TestBatchIOListKeysAllTouchBackendTTLAndLocalLocks(t *testing.T) {
	ctx := context.Background()
	muClock := sync.Mutex{}
	now := time.Date(2026, 12, 21, 5, 40, 0, 0, time.UTC)
	getNow := func() time.Time {
		muClock.Lock()
		defer muClock.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		muClock.Lock()
		now = now.Add(d)
		muClock.Unlock()
	}

	backend := newFakeBackend(getNow)
	store := New(Config{
		Host:      backend,
		Clock:     getNow,
		Namespace: "telemetry",
	})

	// 1. ListKeysAll across 15 simulated cursor pages (45 keys / 3 per page = 15 pages > 10)!
	var items []pluginsdk.KVItem
	for i := range 45 {
		items = append(items, pluginsdk.KVItem{
			Key:   fmt.Sprintf("otel:node:1:n-%02d", i),
			Value: []byte("1"),
			TTL:   10 * time.Minute,
		})
	}
	if err := store.WriteNow(ctx, items...); err != nil {
		t.Fatalf("WriteNow 45 keys: %v", err)
	}
	allKeys, err := store.ListKeysAll(ctx, "otel:node:1:", 0)
	if err != nil || len(allKeys) != 45 {
		t.Fatalf("ListKeysAll(maxPages=0) got %d keys (err=%v), want all 45 without 10-page truncation", len(allKeys), err)
	}
	cappedKeys, err := store.ListKeysAll(ctx, "otel:node:1:", 2)
	if err != nil || len(cappedKeys) != 6 {
		t.Fatalf("ListKeysAll(maxPages=2) got %d keys (err=%v), want 6", len(cappedKeys), err)
	}

	// 2. TouchBackendTTL extends TTL atomically without overwriting value.
	_ = store.WriteBackendOnly(ctx, pluginsdk.KVItem{Key: "touch:1", Value: []byte(`{"ok":true}`), TTL: 10 * time.Second})
	advance(8 * time.Second)
	touched, err := store.TouchBackendTTL(ctx, "touch:1", 30*time.Second)
	if err != nil || !touched {
		t.Fatalf("TouchBackendTTL = (%v, %v), want (true, nil)", touched, err)
	}
	advance(10 * time.Second) // t+18s: past original 10s TTL, within touched 38s TTL
	if raw, found := store.ReadBackendOnly(ctx, "touch:1"); !found || string(raw) != `{"ok":true}` {
		t.Fatalf("TouchBackendTTL failed to extend expiry: found=%v raw=%s", found, raw)
	}

	// 3. Soft-age revalidation & DeleteBackendOnly.
	store.PutL1("soft:1", []byte(`{"v":"old_l1"}`), time.Hour)
	_ = backend.Set(ctx, "telemetry", "soft:1", []byte(`{"v":"new_backend"}`), time.Hour)
	advance(21 * time.Second)
	gotSoft := store.GetManyWithSoftMaxAge(ctx, []string{"soft:1"},
		map[string]time.Duration{"soft:1": time.Hour},
		map[string]time.Duration{"soft:1": 20 * time.Second},
	)
	if string(gotSoft["soft:1"]) != `{"v":"new_backend"}` {
		t.Fatalf("soft-age refresh = %s, want new_backend", gotSoft["soft:1"])
	}
	if err := store.DeleteBackendOnly(ctx, "soft:1"); err != nil {
		t.Fatalf("DeleteBackendOnly: %v", err)
	}
	if _, inBackend := store.ReadBackendOnly(ctx, "soft:1"); inBackend {
		t.Fatal("expected soft:1 deleted in backend")
	}
	if _, inL1 := store.PeekL1("soft:1"); !inL1 {
		t.Fatal("DeleteBackendOnly must leave L1 untouched")
	}

	// 4. Local fallback lock table with frozen clock idempotent double-release safety.
	offlineStore := New(Config{Clock: getNow, Namespace: "telemetry"})
	lk1, ok1 := offlineStore.TryAcquireLock(ctx, "lock:acct:1", 30*time.Second)
	if !ok1 || lk1 == nil {
		t.Fatal("expected initial local lock acquisition")
	}
	if _, okDup := offlineStore.TryAcquireLock(ctx, "lock:acct:1", 30*time.Second); okDup {
		t.Fatal("expected second contender rejected while lock held")
	}
	_ = offlineStore.ReleaseLock(ctx, lk1)
	lk2, ok2 := offlineStore.TryAcquireLock(ctx, "lock:acct:1", 30*time.Second)
	if !ok2 || lk2 == nil {
		t.Fatal("expected lock re-acquired after release")
	}
	// Idempotent double-release of lk1 at the exact same frozen timestamp MUST NOT release lk2!
	_ = lk1.Release(ctx)
	if _, okContend := offlineStore.TryAcquireLock(ctx, "lock:acct:1", 30*time.Second); okContend {
		t.Fatal("double release of lk1 accidentally evicted lk2!")
	}
	_ = lk2.Release(ctx)
}

// A key read with AlwaysRevalidate follows Host.KV even while its L1 copy is
// fresh (a peer's write whose broadcast has not landed yet), drops the L1 copy
// when the key is gone, and falls back to L1 only when the read fails.
func TestAlwaysRevalidateReadsThroughFreshL1(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 21, 18, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	backend := newFakeBackend(clock)
	store := New(Config{Host: backend, Clock: clock, Namespace: "telemetry"})
	ttls := map[string]time.Duration{"ck:1": time.Hour}
	read := func(soft time.Duration) string {
		return string(store.GetManyWithSoftMaxAge(ctx, []string{"ck:1"}, ttls, map[string]time.Duration{"ck:1": soft})["ck:1"])
	}

	store.PutL1("ck:1", []byte(`{"v":"mine"}`), time.Hour)
	_ = backend.Set(ctx, "telemetry", "ck:1", []byte(`{"v":"peer"}`), time.Hour)
	if got := read(20 * time.Second); got != `{"v":"mine"}` {
		t.Fatalf("20s soft age with a fresh L1 = %s, want the L1 copy", got)
	}
	if got := read(AlwaysRevalidate); got != `{"v":"peer"}` {
		t.Fatalf("AlwaysRevalidate = %s, want the peer's value from Host.KV", got)
	}

	store.PutL1("ck:1", []byte(`{"v":"mine"}`), time.Hour)
	backend.mu.Lock()
	backend.kvErr = errors.New("kv down")
	backend.mu.Unlock()
	if got := read(AlwaysRevalidate); got != `{"v":"mine"}` {
		t.Fatalf("AlwaysRevalidate with Host.KV failing = %s, want the L1 copy", got)
	}
	backend.mu.Lock()
	backend.kvErr = nil
	backend.mu.Unlock()

	if err := store.DeleteBackendOnly(ctx, "ck:1"); err != nil {
		t.Fatal(err)
	}
	if got := read(AlwaysRevalidate); got != "" {
		t.Fatalf("AlwaysRevalidate after the key was deleted = %s, want nothing", got)
	}
	if _, ok := store.PeekL1("ck:1"); ok {
		t.Fatal("the L1 copy of a deleted key survived AlwaysRevalidate")
	}
}

func TestConcurrentKeyShardLockHierarchyAndCASContentionStress(t *testing.T) {
	ctx := context.Background()
	backend := newFakeBackend(time.Now)
	store := New(Config{
		Host:           backend,
		Namespace:      "telemetry",
		BroadcastTopic: "state.v1",
	})

	type counterDoc struct {
		Count uint64 `json:"count"`
	}
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 20 {
				_, _, _ = CASUpdateJSON(ctx, store, "shared:counter", time.Minute, CASOptions[counterDoc]{
					BroadcastEvent: "sync",
					BroadcastRev:   func(d *counterDoc) uint64 { return d.Count },
				}, func(cur *counterDoc, _ bool) (bool, error) {
					cur.Count++
					return true, nil
				})
				dirtyKey := fmt.Sprintf("dirty:%d:%d", id, i%4)
				store.StageDirty(dirtyKey, []byte(`{"x":1}`), time.Minute)
				store.PutL1(dirtyKey, []byte(`{"x":2}`), time.Minute)
				_ = store.GetMany(ctx, []string{"shared:counter", dirtyKey}, nil)
				if i%5 == 0 {
					_ = store.FlushDirty(ctx)
				}
			}
		}(g)
	}
	wg.Wait()
	raw, ok := store.ReadBackendOnly(ctx, "shared:counter")
	if !ok || gjson.GetBytes(raw, "count").Uint() == 0 {
		t.Fatalf("expected non-zero CAS counter after concurrent stress, got ok=%v raw=%s", ok, raw)
	}
}

func TestShardedKeyLocksParallelismAndMultiKeyDeadlockFreedom(t *testing.T) {
	ctx := context.Background()
	backend := newFakeBackend(time.Now)
	store := New(Config{Host: backend, Namespace: "telemetry"})

	// 1. Prove two keys on distinct shards execute CAS concurrently without blocking each other.
	k1 := "cli:pool:1"
	var k2 string
	for i := 2; i < 500; i++ {
		cand := fmt.Sprintf("cli:pool:%d", i)
		if keyShard(cand) != keyShard(k1) {
			k2 = cand
			break
		}
	}
	if k2 == "" {
		t.Fatal("failed to find distinct shard key")
	}

	k1Entered := make(chan struct{})
	k1Release := make(chan struct{})
	backend.casOverride = func(key string, _ pluginsdk.KVCASRequest) (pluginsdk.KVCASResult, error, bool) {
		if key == k1 {
			close(k1Entered)
			<-k1Release
		}
		return pluginsdk.KVCASResult{}, nil, false
	}

	type doc struct {
		V int `json:"v"`
	}
	k1Done := make(chan error, 1)
	go func() {
		_, _, err := CASUpdateJSON(ctx, store, k1, time.Minute, CASOptions[doc]{InitialKnown: true}, func(cur *doc, _ bool) (bool, error) {
			cur.V = 1
			return true, nil
		})
		k1Done <- err
	}()

	<-k1Entered
	k2Done := make(chan error, 1)
	go func() {
		_, _, err := CASUpdateJSON(ctx, store, k2, time.Minute, CASOptions[doc]{InitialKnown: true}, func(cur *doc, _ bool) (bool, error) {
			cur.V = 2
			return true, nil
		})
		k2Done <- err
	}()

	select {
	case err := <-k2Done:
		if err != nil {
			t.Fatalf("k2 CAS failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		close(k1Release)
		t.Fatal("k2 on distinct shard was blocked by k1's shard lock!")
	}
	close(k1Release)
	if err := <-k1Done; err != nil {
		t.Fatalf("k1 CAS failed: %v", err)
	}
	backend.casOverride = nil

	// 2. Concurrent multi-key WriteNow / DeleteNow / DeleteBackendOnly / FlushDirty / CASUpdateJSON
	//    with intersecting keys in opposite orders across all shards -> provably deadlock-free.
	keys := make([]string, 32)
	for i := range keys {
		keys[i] = fmt.Sprintf("multi:key:%02d", i)
	}
	var wg sync.WaitGroup
	for g := range 16 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for iter := range 40 {
				a := keys[(id+iter)%len(keys)]
				b := keys[(id*3+iter+5)%len(keys)]
				c := keys[(id*7+iter+11)%len(keys)]
				if iter%2 == 0 {
					_ = store.WriteNow(ctx,
						pluginsdk.KVItem{Key: a, Value: []byte(`{"v":1}`), TTL: time.Minute},
						pluginsdk.KVItem{Key: b, Value: []byte(`{"v":2}`), TTL: time.Minute},
						pluginsdk.KVItem{Key: c, Value: []byte(`{"v":3}`), TTL: time.Minute},
					)
				} else {
					_ = store.WriteNow(ctx,
						pluginsdk.KVItem{Key: c, Value: []byte(`{"v":3}`), TTL: time.Minute},
						pluginsdk.KVItem{Key: b, Value: []byte(`{"v":2}`), TTL: time.Minute},
						pluginsdk.KVItem{Key: a, Value: []byte(`{"v":1}`), TTL: time.Minute},
					)
				}
				_, _, _ = CASUpdateJSON(ctx, store, a, time.Minute, CASOptions[doc]{InitialKnown: true}, func(cur *doc, _ bool) (bool, error) {
					cur.V++
					return true, nil
				})
				store.StageDirty(b, []byte(`{"v":9}`), time.Minute)
				if iter%4 == 0 {
					_ = store.FlushDirty(ctx)
				}
				if iter%5 == 0 {
					_ = store.DeleteNow(ctx, c, a)
				}
				if iter%7 == 0 {
					_ = store.DeleteBackendOnly(ctx, b, c)
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestCASOptionsInitialKnownZeroGetConflictRecoveryAndSoftAgePreservation(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	backend := newFakeBackend(func() time.Time { return now })
	store := New(Config{
		Host:      backend,
		Clock:     func() time.Time { return now },
		Namespace: "telemetry",
	})

	type stateDoc struct {
		Seq int `json:"seq"`
	}

	// 1. Brand-new key with InitialKnown: true, InitialRaw: nil -> 0 KV.Get, 1 CompareAndSwap.
	v1, committed, err := CASUpdateJSON(ctx, store, "k:pref", time.Hour, CASOptions[stateDoc]{
		InitialKnown: true,
		InitialRaw:   nil,
	}, func(cur *stateDoc, exists bool) (bool, error) {
		if exists {
			t.Fatal("expected exists=false for nil InitialRaw")
		}
		cur.Seq = 1
		return true, nil
	})
	if err != nil || !committed || v1.Seq != 1 {
		t.Fatalf("create with InitialKnown: committed=%v err=%v val=%+v", committed, err, v1)
	}
	if backend.getCalls.Load() != 0 || backend.casCalls.Load() != 1 {
		t.Fatalf("expected 0 Get and 1 CAS on initial create, got get=%d cas=%d", backend.getCalls.Load(), backend.casCalls.Load())
	}

	// 2. No-op (changed == false) with InitialKnown: true -> 0 KV.Get, 0 CompareAndSwap,
	//    AND cachedAtMs is NOT reset so 20s softAges still expires on schedule!
	l1Raw, ok := store.PeekL1("k:pref")
	if !ok {
		t.Fatal("expected k:pref in L1")
	}
	now = now.Add(15 * time.Second) // t+15s (< 20s soft age)
	vNoop, committed, err := CASUpdateJSON(ctx, store, "k:pref", time.Hour, CASOptions[stateDoc]{
		InitialKnown: true,
		InitialRaw:   l1Raw,
	}, func(cur *stateDoc, exists bool) (bool, error) {
		if !exists || cur.Seq != 1 {
			t.Fatalf("expected exists=true seq=1, got exists=%v cur=%+v", exists, cur)
		}
		return false, nil
	})
	if err != nil || committed || vNoop.Seq != 1 {
		t.Fatalf("no-op InitialKnown: committed=%v err=%v val=%+v", committed, err, vNoop)
	}
	if backend.getCalls.Load() != 0 || backend.casCalls.Load() != 1 {
		t.Fatalf("expected 0 extra Get/CAS on no-op, got get=%d cas=%d", backend.getCalls.Load(), backend.casCalls.Load())
	}

	// Simulate a peer writing seq=2 directly to backend KV without broadcast, then advance +6s (t+21s > 20s soft age).
	_ = backend.Set(ctx, "telemetry", "k:pref", []byte(`{"seq":2}`), time.Hour)
	now = now.Add(6 * time.Second)
	revalidated := store.GetManyWithSoftMaxAge(ctx,
		[]string{"k:pref"},
		map[string]time.Duration{"k:pref": time.Hour},
		map[string]time.Duration{"k:pref": 20 * time.Second},
	)
	if string(revalidated["k:pref"]) != `{"seq":2}` {
		t.Fatalf("InitialKnown no-op reset cachedAtMs and defeated 20s soft-age revalidation: got %s, want {\"seq\":2}", revalidated["k:pref"])
	}

	// 3. Uncontended swap with InitialKnown: true -> 0 KV.Get, +1 CompareAndSwap.
	v3, committed, err := CASUpdateJSON(ctx, store, "k:pref", time.Hour, CASOptions[stateDoc]{
		InitialKnown: true,
		InitialRaw:   revalidated["k:pref"],
	}, func(cur *stateDoc, exists bool) (bool, error) {
		if !exists || cur.Seq != 2 {
			t.Fatalf("expected seq=2, got exists=%v cur=%+v", exists, cur)
		}
		cur.Seq = 3
		return true, nil
	})
	if err != nil || !committed || v3.Seq != 3 {
		t.Fatalf("uncontended swap: committed=%v err=%v val=%+v", committed, err, v3)
	}
	if backend.getCalls.Load() != 0 || backend.casCalls.Load() != 2 {
		t.Fatalf("expected 0 Get and 2 total CAS calls, got get=%d cas=%d", backend.getCalls.Load(), backend.casCalls.Load())
	}

	// 4. Stale InitialRaw conflict recovery when backend changed meanwhile -> 0 KV.Get, 2 CAS attempts (fail + retry swap).
	staleRaw, _ := store.PeekL1("k:pref") // {"seq":3}
	_ = backend.Set(ctx, "telemetry", "k:pref", []byte(`{"seq":10}`), time.Hour)
	v11, committed, err := CASUpdateJSON(ctx, store, "k:pref", time.Hour, CASOptions[stateDoc]{
		InitialKnown: true,
		InitialRaw:   staleRaw,
	}, func(cur *stateDoc, exists bool) (bool, error) {
		if !exists {
			t.Fatal("expected exists=true")
		}
		cur.Seq++
		return true, nil
	})
	if err != nil || !committed || v11.Seq != 11 {
		t.Fatalf("conflict recovery failed: committed=%v err=%v val=%+v", committed, err, v11)
	}
	if backend.getCalls.Load() != 0 || backend.casCalls.Load() != 4 {
		t.Fatalf("expected 0 Get and +2 CAS calls on conflict retry, got get=%d cas=%d", backend.getCalls.Load(), backend.casCalls.Load())
	}
}
