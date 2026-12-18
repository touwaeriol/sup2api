package codex

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
)

// memStateStore is an atomic in-memory stateStore.
type memStateStore struct {
	mu   sync.Mutex
	vals map[string][]byte
	ttls map[string]time.Duration
	err  error
}

func newMemStateStore() *memStateStore {
	return &memStateStore{vals: map[string][]byte{}, ttls: map[string]time.Duration{}}
}

func (m *memStateStore) GetMany(_ context.Context, keys []string) ([]pluginsdk.KVValue, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return nil, m.err
	}
	out := make([]pluginsdk.KVValue, len(keys))
	for i, k := range keys {
		v, ok := m.vals[k]
		out[i] = pluginsdk.KVValue{Value: bytes.Clone(v), Found: ok}
	}
	return out, nil
}

func (m *memStateStore) Set(_ context.Context, key string, value []byte, ttl time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return m.err
	}
	m.vals[key], m.ttls[key] = bytes.Clone(value), ttl
	return nil
}

func (m *memStateStore) SetMany(_ context.Context, items []pluginsdk.KVItem) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return m.err
	}
	for _, it := range items {
		m.vals[it.Key], m.ttls[it.Key] = bytes.Clone(it.Value), it.TTL
	}
	return nil
}

func (m *memStateStore) Delete(_ context.Context, keys []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return m.err
	}
	for _, k := range keys {
		delete(m.vals, k)
		delete(m.ttls, k)
	}
	return nil
}

func (m *memStateStore) CompareAndSwap(_ context.Context, key string, req casRequest) (casResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return casResult{}, m.err
	}
	cur, found := m.vals[key]
	if found != req.ExpectFound || (found && !bytes.Equal(cur, req.Expect)) {
		return casResult{Found: found, Current: bytes.Clone(cur)}, nil
	}
	if req.Delete {
		delete(m.vals, key)
		delete(m.ttls, key)
		return casResult{Swapped: true}, nil
	}
	m.vals[key], m.ttls[key] = bytes.Clone(req.Value), req.TTL
	return casResult{Swapped: true, Found: true, Current: bytes.Clone(req.Value)}, nil
}

func (m *memStateStore) entry(key string) ([]byte, time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.vals[key], m.ttls[key]
}

func (m *memStateStore) size() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.vals)
}

func (m *memStateStore) fail(err error) {
	m.mu.Lock()
	m.err = err
	m.mu.Unlock()
}

// stateEnv is a running state service and a client on its socket.
type stateEnv struct {
	store  *memStateStore
	svc    *stateService
	client *http.Client
	logs   *bytes.Buffer
	logMu  *sync.Mutex
}

// shortTempDir keeps the socket path under the unix limit (~104 bytes).
func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "cs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func startStateEnv(t *testing.T) *stateEnv {
	t.Helper()
	e := &stateEnv{store: newMemStateStore(), logs: &bytes.Buffer{}, logMu: &sync.Mutex{}}
	log := slog.New(slog.NewTextHandler(lockedWriter{e.logMu, e.logs}, nil))
	svc, err := startStateService(shortTempDir(t), e.store, log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	e.svc = svc
	e.client = &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", svc.path)
	}}}
	return e
}

func (e *stateEnv) call(t *testing.T, method, path, body string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(method, "http://codex-state"+path, strings.NewReader(body))
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	if len(raw) > 0 && resp.Header.Get("Content-Type") == "application/json" {
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("%s: %v: %s", path, err, raw)
		}
	}
	return resp.StatusCode, out
}

func (e *stateEnv) post(t *testing.T, path string, body any) (int, map[string]any) {
	t.Helper()
	b, _ := json.Marshal(body)
	return e.call(t, http.MethodPost, path, string(b))
}

// postAs posts body and decodes a 200 answer into out; safe off the test
// goroutine.
func (e *stateEnv) postAs(path string, body, out any) error {
	b, _ := json.Marshal(body)
	resp, err := e.client.Post("http://codex-state"+path, "application/json", bytes.NewReader(b))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errors.New(path + ": " + resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func TestStateServiceSocket(t *testing.T) {
	dir := shortTempDir(t)
	path := filepath.Join(dir, stateSocketName)
	if err := os.WriteFile(path, []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	svc, err := startStateService(dir, newMemStateStore(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&os.ModeSocket == 0 || fi.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode = %v, want a socket with 0600", fi.Mode())
	}
	if err := svc.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket left after Close: %v", err)
	}
	var nilSvc *stateService
	if err := nilSvc.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestStateServiceSetMany(t *testing.T) {
	e := startStateEnv(t)
	items := []map[string]any{
		{"key": "pool:a:r2:s:x", "value": b64("1"), "ttl_ms": 1500},
		{"key": "pool:a:r2:r:y", "value": b64("2")},
	}
	if code, out := e.post(t, "/v1/set_many", map[string]any{"items": items}); code != 200 || len(out) != 0 {
		t.Fatalf("set_many = %d %v", code, out)
	}
	_, out := e.post(t, "/v1/get_many", map[string]any{"keys": []string{"pool:a:r2:s:x", "pool:a:r2:r:y"}})
	got, _ := json.Marshal(out["values"])
	if want := `[{"found":true,"value":"` + b64("1") + `"},{"found":true,"value":"` + b64("2") + `"}]`; string(got) != want {
		t.Fatalf("values = %s, want %s", got, want)
	}
	if ttl := e.store.ttls["pool:a:r2:s:x"]; ttl != 2*time.Second {
		t.Fatalf("ttl = %v, want 2s (rounded up)", ttl)
	}
	if code, _ := e.post(t, "/v1/set_many", map[string]any{"items": []map[string]any{}}); code != 200 {
		t.Fatalf("empty set_many = %d", code)
	}
	// One bad item refuses the batch.
	bad := []map[string]any{{"key": "pool:b", "value": b64("1")}, {"key": "sess:b", "value": b64("1")}}
	if code, _ := e.post(t, "/v1/set_many", map[string]any{"items": bad}); code != 400 {
		t.Fatalf("bad key set_many = %d, want 400", code)
	}
	if _, ok := e.store.vals["pool:b"]; ok {
		t.Fatal("a refused batch wrote an item")
	}
}

func TestStateServiceSetGetDelete(t *testing.T) {
	e := startStateEnv(t)
	for _, k := range []string{"pool:a", "ck:a:chatgpt.com", "ts:a:b", "ac:a", "ws:a"} {
		if code, out := e.post(t, "/v1/set", map[string]any{"key": k, "value": b64("v-" + k)}); code != 200 || len(out) != 0 {
			t.Fatalf("set %s = %d %v", k, code, out)
		}
	}
	code, out := e.post(t, "/v1/get_many", map[string]any{"keys": []string{"ws:a", "pool:missing", "pool:a"}})
	if code != 200 {
		t.Fatalf("get_many = %d %v", code, out)
	}
	got, _ := json.Marshal(out["values"])
	want := `[{"found":true,"value":"` + b64("v-ws:a") + `"},{"found":false,"value":""},{"found":true,"value":"` + b64("v-pool:a") + `"}]`
	if string(got) != want {
		t.Fatalf("values = %s, want %s", got, want)
	}
	// Binary values round-trip.
	bin := string([]byte{0, 0xff, '\n', 0x80})
	e.post(t, "/v1/set", map[string]any{"key": "pool:bin", "value": b64(bin)})
	if _, out := e.post(t, "/v1/get_many", map[string]any{"keys": []string{"pool:bin"}}); out["values"].([]any)[0].(map[string]any)["value"] != b64(bin) {
		t.Fatalf("binary value = %v", out)
	}
	if code, out := e.post(t, "/v1/delete", map[string]any{"keys": []string{"ws:a", "pool:a", "pool:missing"}}); code != 200 || len(out) != 0 {
		t.Fatalf("delete = %d %v", code, out)
	}
	_, out = e.post(t, "/v1/get_many", map[string]any{"keys": []string{"ws:a", "pool:a", "ck:a:chatgpt.com"}})
	got, _ = json.Marshal(out["values"])
	if want := `[{"found":false,"value":""},{"found":false,"value":""},{"found":true,"value":"` + b64("v-ck:a:chatgpt.com") + `"}]`; string(got) != want {
		t.Fatalf("after delete = %s, want %s", got, want)
	}
	// Empty batches are answered without the store.
	if code, out := e.post(t, "/v1/get_many", map[string]any{"keys": []string{}}); code != 200 || len(out["values"].([]any)) != 0 {
		t.Fatalf("empty get_many = %d %v", code, out)
	}
	if code, _ := e.post(t, "/v1/delete", map[string]any{"keys": []string{}}); code != 200 {
		t.Fatalf("empty delete = %d", code)
	}
}

func TestStateServiceTTL(t *testing.T) {
	e := startStateEnv(t)
	for ms, want := range map[int64]time.Duration{0: 0, 1: time.Second, 999: time.Second, 1000: time.Second, 1001: 2 * time.Second, 1_800_000: 30 * time.Minute} {
		key := "ts:" + strconv.FormatInt(ms, 10)
		if code, out := e.post(t, "/v1/set", map[string]any{"key": key, "value": b64("x"), "ttl_ms": ms}); code != 200 {
			t.Fatalf("set ttl_ms %d = %d %v", ms, code, out)
		}
		if _, got := e.store.entry(key); got != want {
			t.Fatalf("ttl_ms %d -> %v, want %v", ms, got, want)
		}
	}
	if code, _ := e.post(t, "/v1/cas", map[string]any{"key": "ac:x", "value": b64("1"), "ttl_ms": 1500}); code != 200 {
		t.Fatalf("cas = %d", code)
	}
	if _, ttl := e.store.entry("ac:x"); ttl != 2*time.Second {
		t.Fatalf("cas ttl_ms 1500 -> %v, want 2s", ttl)
	}
	for _, path := range []string{"/v1/set", "/v1/cas"} {
		if code, out := e.post(t, path, map[string]any{"key": "ts:neg", "value": b64("x"), "ttl_ms": -1}); code != 400 || out["error"] == nil {
			t.Fatalf("%s negative ttl = %d %v", path, code, out)
		}
	}
}

func TestStateServiceCAS(t *testing.T) {
	e := startStateEnv(t)
	cas := func(body map[string]any) map[string]any {
		t.Helper()
		code, out := e.post(t, "/v1/cas", body)
		if code != 200 {
			t.Fatalf("cas %v = %d %v", body, code, out)
		}
		return out
	}
	want := func(out map[string]any, swapped, found bool, current string) {
		t.Helper()
		if out["swapped"] != swapped || out["found"] != found || out["current"] != current {
			t.Fatalf("cas = %v, want swapped=%v found=%v current=%q", out, swapped, found, current)
		}
	}
	// Create only when absent.
	want(cas(map[string]any{"key": "pool:s", "expect_found": false, "value": b64("v1"), "ttl_ms": 43_200_000}), true, true, b64("v1"))
	// A second create conflicts and returns the current value.
	want(cas(map[string]any{"key": "pool:s", "expect_found": false, "value": b64("other")}), false, true, b64("v1"))
	// A stale expectation conflicts with the current value.
	want(cas(map[string]any{"key": "pool:s", "expect_found": true, "expect": b64("v0"), "value": b64("v2")}), false, true, b64("v1"))
	// The right expectation swaps.
	want(cas(map[string]any{"key": "pool:s", "expect_found": true, "expect": b64("v1"), "value": b64("v2")}), true, true, b64("v2"))
	// Delete on a mismatch does nothing; on a match removes the key.
	want(cas(map[string]any{"key": "pool:s", "expect_found": true, "expect": b64("v1"), "delete": true}), false, true, b64("v2"))
	want(cas(map[string]any{"key": "pool:s", "expect_found": true, "expect": b64("v2"), "delete": true}), true, false, "")
	// Expecting a value of a missing key conflicts with found=false.
	want(cas(map[string]any{"key": "pool:s", "expect_found": true, "expect": b64("v2"), "value": b64("v3")}), false, false, "")
}

func TestStateServiceConcurrentCAS(t *testing.T) {
	e := startStateEnv(t)
	const workers, rounds = 8, 10
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range rounds {
				for {
					var got stateValues
					if err := e.postAs("/v1/get_many", stateKeys{Keys: []string{"ws:n"}}, &got); err != nil {
						t.Error(err)
						return
					}
					v := got.Values[0]
					raw, _ := base64.StdEncoding.DecodeString(v.Value)
					n, _ := strconv.Atoi(string(raw))
					var res stateCASResult
					body := stateCAS{Key: "ws:n", ExpectFound: v.Found, Expect: v.Value, Value: b64(strconv.Itoa(n + 1))}
					if err := e.postAs("/v1/cas", body, &res); err != nil {
						t.Error(err)
						return
					}
					if res.Swapped {
						break
					}
				}
			}
		}()
	}
	wg.Wait()
	if v, _ := e.store.entry("ws:n"); string(v) != strconv.Itoa(workers*rounds) {
		t.Fatalf("counter = %s, want %d", v, workers*rounds)
	}
}

func TestStateServiceRejects(t *testing.T) {
	e := startStateEnv(t)
	for _, tc := range []struct {
		name, method, path, body string
		status                   int
	}{
		{"key outside the allowlist", "POST", "/v1/set", `{"key":"other:a","value":""}`, 400},
		{"bare prefix", "POST", "/v1/set", `{"key":"pool:","value":""}`, 400},
		{"empty key", "POST", "/v1/cas", `{"key":"","value":""}`, 400},
		{"prefix not at the start", "POST", "/v1/set", `{"key":"x:pool:a","value":""}`, 400},
		{"one bad key in a batch", "POST", "/v1/get_many", `{"keys":["pool:a","sess:b"]}`, 400},
		{"bad key in a delete", "POST", "/v1/delete", `{"keys":["ws:a","hs:b"]}`, 400},
		{"invalid base64 value", "POST", "/v1/set", `{"key":"pool:a","value":"***"}`, 400},
		{"url base64 value", "POST", "/v1/set", `{"key":"pool:a","value":"-_8"}`, 400},
		{"invalid base64 expect", "POST", "/v1/cas", `{"key":"pool:a","expect_found":true,"expect":"%%","value":""}`, 400},
		{"invalid base64 cas value", "POST", "/v1/cas", `{"key":"pool:a","value":"%%"}`, 400},
		{"unknown field", "POST", "/v1/set", `{"key":"pool:a","value":"","ttl":5}`, 400},
		{"not json", "POST", "/v1/get_many", `keys=pool:a`, 400},
		{"wrong type", "POST", "/v1/get_many", `{"keys":"pool:a"}`, 400},
		{"GET", "GET", "/v1/get_many", ``, 405},
		{"unknown endpoint", "POST", "/v1/list", `{}`, 404},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, out := e.call(t, tc.method, tc.path, tc.body)
			if code != tc.status {
				t.Fatalf("status = %d %v, want %d", code, out, tc.status)
			}
			if tc.status == 400 && out["error"] == nil {
				t.Fatalf("400 without an error: %v", out)
			}
		})
	}
	if n := e.store.size(); n != 0 {
		t.Fatalf("refused requests wrote %d keys", n)
	}
}

func TestStateServiceStoreErrors(t *testing.T) {
	e := startStateEnv(t)
	const secret = "c2VjcmV0LWNvb2tpZQ=="
	requests := map[string]any{
		"/v1/get_many": map[string]any{"keys": []string{"ck:scope:chatgpt.com"}},
		"/v1/set":      map[string]any{"key": "ck:scope:chatgpt.com", "value": secret},
		"/v1/delete":   map[string]any{"keys": []string{"ck:scope:chatgpt.com"}},
		"/v1/cas":      map[string]any{"key": "ck:scope:chatgpt.com", "expect_found": true, "expect": secret, "value": secret},
	}
	e.store.fail(errors.New("rpc error: code = Unavailable desc = redis down"))
	for path, body := range requests {
		code, out := e.post(t, path, body)
		if code != 503 || out["error"] != stateUnavailable {
			t.Fatalf("%s on a failing store = %d %v, want 503 %q", path, code, out, stateUnavailable)
		}
	}
	e.store.fail(pluginsdk.ErrHostNotReady)
	if code, _ := e.post(t, "/v1/set", requests["/v1/set"]); code != 503 {
		t.Fatalf("host not ready = %d, want 503", code)
	}
	e.store.fail(status.Error(codes.InvalidArgument, "value exceeds 65536 bytes"))
	if code, out := e.post(t, "/v1/set", requests["/v1/set"]); code != 400 || out["error"] == nil {
		t.Fatalf("invalid argument from the host = %d %v, want 400", code, out)
	}
	e.logMu.Lock()
	logs := e.logs.String()
	e.logMu.Unlock()
	if !strings.Contains(logs, "shared state store failed") {
		t.Fatalf("store failure not logged: %s", logs)
	}
	for _, leak := range []string{secret, "secret", "scope", "chatgpt.com"} {
		if strings.Contains(logs, leak) {
			t.Fatalf("log carries %q: %s", leak, logs)
		}
	}
}

// plainKV hides the compare-and-swap of the KV it wraps, like an old core.
type plainKV struct{ pluginsdk.KV }

// casKV is a KV whose compare-and-swap fails with err.
type casKV struct {
	pluginsdk.KV
	err   error
	calls int
	req   pluginsdk.KVCASRequest
	key   string
}

func (c *casKV) CompareAndSwap(_ context.Context, ns, key string, req pluginsdk.KVCASRequest) (pluginsdk.KVCASResult, error) {
	c.calls++
	c.key, c.req = ns+"/"+key, req
	return pluginsdk.KVCASResult{}, c.err
}

func TestProbeStateCAS(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.DiscardHandler)
	if err := probeStateCAS(ctx, plainKV{}, log); !errors.Is(err, pluginsdk.ErrKVCASUnsupported) {
		t.Fatalf("probe without KVCompareAndSwap = %v, want ErrKVCASUnsupported", err)
	}
	ok := &casKV{}
	if err := probeStateCAS(ctx, ok, log); err != nil || ok.calls != 1 {
		t.Fatalf("probe = %v after %d calls", err, ok.calls)
	}
	// The probe changes nothing: delete only when the key is missing.
	if ok.key != "hs/pool:__probe__" || ok.req.ExpectFound || !ok.req.Delete || ok.req.Value != nil || ok.req.TTL != 0 {
		t.Fatalf("probe = %s %+v", ok.key, ok.req)
	}
	// A store failure of the moment does not stop Init: requests answer 503.
	if err := probeStateCAS(ctx, &casKV{err: status.Error(codes.Unavailable, "redis down")}, log); err != nil {
		t.Fatalf("probe on a failing store = %v, want nil", err)
	}
	// Without the kv grant every request would fail: Init fails and says so.
	if err := probeStateCAS(ctx, &casKV{err: status.Error(codes.PermissionDenied, `plugin codex has no "kv" grant`)}, log); err == nil ||
		!strings.Contains(err.Error(), "kv host permission") {
		t.Fatalf("probe without the kv grant = %v, want an error naming the kv permission", err)
	}
}

func TestInitWithoutHelperStopsStateService(t *testing.T) {
	dir := shortTempDir(t)
	t.Setenv("PLUGIN_UNIX_SOCKET_DIR", dir)
	t.Setenv("SUB2API_PLUGIN_BIN_DIR", "")
	t.Setenv("SUB2API_CODEX_CLI", "")
	p := newTestPlugin(DefaultEndpoints)
	h := pluginsdktest.Start(t, p, pluginsdktest.Options{Manifest: testManifest, SDK: []pluginsdk.Option{pluginsdk.WithInfo("codex", Version)}, SkipHandshake: true})
	resp, err := h.Plugin.InitHost(context.Background(), &pluginv1.InitHostRequest{
		HostBrokerId: pluginsdktest.HostBrokerID, HostApiVersion: protocol.HostAPIVersion, NodeId: "node-1", BootId: "boot-1", HostVersion: "0.3.14",
	})
	if err != nil || !resp.GetReady() {
		t.Fatalf("InitHost = %v %v", resp, err)
	}
	if p.state != nil {
		t.Fatal("state service kept without a helper")
	}
	if _, err := os.Stat(filepath.Join(dir, stateSocketName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket left without a helper: %v", err)
	}
}
