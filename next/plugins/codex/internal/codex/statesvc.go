package codex

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// The shared state service (docs/PLUGIN-CODEX.md §44):
// sub2api-codex-cli keeps its per-account state (session and turn pools,
// Cloudflare cookies, turn_state, accounts/check deadlines, WebSocket
// leases) in the core's plugin KV so that every node sees the same state.
// The helper cannot call the core, so the plugin serves the KV to it on a
// local unix socket, codex-state.sock, next to the helper's own socket
// ($PLUGIN_UNIX_SOCKET_DIR/codex.sock, clibridge). The helper derives the
// path from the directory of its --unix argument.
//
// HTTP/1.1, JSON in and out, byte values in standard base64, namespace
// stateNamespace, keys only with a prefix of stateKeyPrefixes:
//
//	POST /v1/get_many {"keys":[..]}                       -> {"values":[{"found","value"}..]}
//	POST /v1/set      {"key","value","ttl_ms"}            -> {}
//	POST /v1/set_many {"items":[{"key","value","ttl_ms"}..]} -> {}
//	POST /v1/delete   {"keys":[..]}                       -> {}
//	POST /v1/cas      {"key","expect_found","expect","value","delete","ttl_ms"}
//	                                                      -> {"swapped","found","current"}
//
// A malformed request is 400; a failing store is 503 {"error":".."}. Errors
// and logs never carry values or keys.

const (
	// stateSocketName is the socket file in the helper's socket directory.
	stateSocketName = "codex-state.sock"
	// stateNamespace is the KV namespace of the helper's state.
	stateNamespace = "hs"
	// stateProbeKey is the key Init's compare-and-swap probe names; the
	// probe only deletes it when it does not exist, so it changes nothing.
	stateProbeKey = "pool:__probe__"
	// stateMaxBody bounds a request body: a batch of 512 keys or one 64 KiB
	// value in base64 is far below it.
	stateMaxBody = 8 << 20
	// stateUnavailable is the 503 message.
	stateUnavailable = "shared state store unavailable"
)

// stateKeyPrefixes are the key families the helper may use (docs/PLUGIN-CODEX.md §44).
var stateKeyPrefixes = []string{"pool:", "ck:", "ts:", "ac:", "ws:"}

// casRequest is one compare-and-swap: with expectFound the current value
// must equal expect, without it the key must not exist; then value is
// written with ttl (0: no expiry) or, with del, the key is deleted.
type casRequest struct {
	ExpectFound bool
	Expect      []byte
	Value       []byte
	Delete      bool
	TTL         time.Duration
}

// casResult is the key after the call: the conflicting value when not
// swapped.
type casResult struct {
	Swapped bool
	Found   bool
	Current []byte
}

// stateStore is the storage behind the service, in stateNamespace. It must
// be safe for concurrent use. hostStateStore is the core's KV.
type stateStore interface {
	GetMany(ctx context.Context, keys []string) ([]pluginsdk.KVValue, error)
	Set(ctx context.Context, key string, value []byte, ttl time.Duration) error
	// SetMany writes every item with its own TTL, all or nothing.
	SetMany(ctx context.Context, items []pluginsdk.KVItem) error
	Delete(ctx context.Context, keys []string) error
	CompareAndSwap(ctx context.Context, key string, req casRequest) (casResult, error)
}

// probeStateCAS asks the core once for a compare-and-swap that changes
// nothing: a core without KVCompareAndSwap (ErrKVCASUnsupported) or a plugin
// without the kv grant (PermissionDenied) cannot hold the helper's state, and
// Init fails rather than answer every request with 503. Any other error is
// the store's of the moment, which every request answers with 503 by itself.
func probeStateCAS(ctx context.Context, kv pluginsdk.KV, log *slog.Logger) error {
	_, err := hostStateStore{kv: kv}.CompareAndSwap(ctx, stateProbeKey, casRequest{Delete: true})
	switch {
	case errors.Is(err, pluginsdk.ErrKVCASUnsupported):
		return fmt.Errorf("codex: the shared helper state needs the core's KV compare-and-swap: %w", err)
	case status.Code(err) == codes.PermissionDenied:
		return fmt.Errorf("codex: the shared helper state needs the kv host permission; grant it to the plugin: %w", err)
	case err != nil:
		log.Warn("codex: shared state probe failed", "error", err.Error())
	}
	return nil
}

// stateService serves a stateStore on a unix socket.
type stateService struct {
	store stateStore
	log   *slog.Logger
	srv   *http.Server
	path  string
}

// stateSocketDir is the directory of the helper's unix socket ("" when the
// helper listens on TCP), as clibridge chooses it.
func stateSocketDir() string {
	if runtime.GOOS == "windows" {
		return ""
	}
	return strings.TrimSpace(os.Getenv("PLUGIN_UNIX_SOCKET_DIR"))
}

// startStateService listens on dir/codex-state.sock (mode 0600, a stale
// file removed first) and serves store until Close.
func startStateService(dir string, store stateStore, log *slog.Logger) (*stateService, error) {
	path := filepath.Join(dir, stateSocketName)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("codex: remove stale %s: %w", stateSocketName, err)
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, fmt.Errorf("codex: listen on %s: %w", stateSocketName, err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = ln.Close()
		return nil, fmt.Errorf("codex: chmod %s: %w", stateSocketName, err)
	}
	s := &stateService{store: store, log: log, path: path}
	s.srv = &http.Server{Handler: s.handler(), ReadHeaderTimeout: 10 * time.Second, ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelWarn)}
	go func() {
		if err := s.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("codex: shared state service stopped", "error", err.Error())
		}
	}()
	return s, nil
}

// Close stops the service and removes its socket; nil-safe.
func (s *stateService) Close() error {
	if s == nil {
		return nil
	}
	err := s.srv.Close()
	_ = os.Remove(s.path)
	return err
}

func (s *stateService) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/get_many", stateEndpoint(s, s.getMany))
	mux.HandleFunc("POST /v1/set", stateEndpoint(s, s.set))
	mux.HandleFunc("POST /v1/set_many", stateEndpoint(s, s.setMany))
	mux.HandleFunc("POST /v1/delete", stateEndpoint(s, s.delete))
	mux.HandleFunc("POST /v1/cas", stateEndpoint(s, s.cas))
	return mux
}

// stateError is an answer other than 200.
type stateError struct {
	status int
	msg    string
}

func (e *stateError) Error() string { return e.msg }

func badState(format string, args ...any) error {
	return &stateError{status: http.StatusBadRequest, msg: fmt.Sprintf(format, args...)}
}

// stateEndpoint decodes the JSON request strictly, runs fn and writes its
// answer or error.
func stateEndpoint[Req, Resp any](s *stateService, fn func(context.Context, *Req) (Resp, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req Req
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, stateMaxBody))
		dec.DisallowUnknownFields()
		var resp Resp
		err := dec.Decode(&req)
		if err != nil {
			err = badState("invalid request body")
		} else {
			resp, err = fn(r.Context(), &req)
		}
		if err != nil {
			s.writeError(w, r.URL.Path, err)
			return
		}
		writeStateJSON(w, http.StatusOK, resp)
	}
}

// writeError answers err: a stateError as it is, an invalid argument from
// the host (a key or value over its limits) as 400, anything else as 503.
func (s *stateService) writeError(w http.ResponseWriter, op string, err error) {
	var se *stateError
	switch {
	case errors.As(err, &se):
	case status.Code(err) == codes.InvalidArgument || status.Code(err) == codes.ResourceExhausted:
		se = &stateError{status: http.StatusBadRequest, msg: "request refused by the store: " + status.Code(err).String()}
	default:
		se = &stateError{status: http.StatusServiceUnavailable, msg: stateUnavailable}
		s.log.Warn("codex: shared state store failed", "op", op, "error", err.Error())
	}
	writeStateJSON(w, se.status, map[string]string{"error": se.msg})
}

func writeStateJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// checkStateKeys refuses an empty key or one outside stateKeyPrefixes.
func checkStateKeys(keys ...string) error {
	for i, k := range keys {
		if !allowedStateKey(k) {
			return badState("keys[%d]: key not allowed", i)
		}
	}
	return nil
}

func allowedStateKey(k string) bool {
	for _, p := range stateKeyPrefixes {
		if len(k) > len(p) && strings.HasPrefix(k, p) {
			return true
		}
	}
	return false
}

// decodeStateValue decodes a standard base64 value.
func decodeStateValue(field, v string) ([]byte, error) {
	b, err := base64.StdEncoding.DecodeString(v)
	if err != nil {
		return nil, badState("%s: invalid base64", field)
	}
	return b, nil
}

// stateTTL turns ttl_ms into a whole number of seconds, rounded up (0: no
// expiry).
func stateTTL(ms int64) (time.Duration, error) {
	if ms < 0 {
		return 0, badState("ttl_ms: negative")
	}
	return time.Duration((ms+999)/1000) * time.Second, nil
}

type stateKeys struct {
	Keys []string `json:"keys"`
}

type stateValue struct {
	Found bool   `json:"found"`
	Value string `json:"value"`
}

type stateValues struct {
	Values []stateValue `json:"values"`
}

type stateEmpty struct{}

func (s *stateService) getMany(ctx context.Context, req *stateKeys) (stateValues, error) {
	out := stateValues{Values: make([]stateValue, len(req.Keys))}
	if err := checkStateKeys(req.Keys...); err != nil || len(req.Keys) == 0 {
		return out, err
	}
	vals, err := s.store.GetMany(ctx, req.Keys)
	if err != nil {
		return out, err
	}
	if len(vals) != len(req.Keys) {
		return out, fmt.Errorf("store answered %d values for %d keys", len(vals), len(req.Keys))
	}
	for i, v := range vals {
		if v.Found {
			out.Values[i] = stateValue{Found: true, Value: base64.StdEncoding.EncodeToString(v.Value)}
		}
	}
	return out, nil
}

type stateSet struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	TTLMs int64  `json:"ttl_ms"`
}

func (s *stateService) set(ctx context.Context, req *stateSet) (stateEmpty, error) {
	if err := checkStateKeys(req.Key); err != nil {
		return stateEmpty{}, err
	}
	val, err := decodeStateValue("value", req.Value)
	if err != nil {
		return stateEmpty{}, err
	}
	ttl, err := stateTTL(req.TTLMs)
	if err != nil {
		return stateEmpty{}, err
	}
	return stateEmpty{}, s.store.Set(ctx, req.Key, val, ttl)
}

type stateSetMany struct {
	Items []stateSet `json:"items"`
}

// setMany writes the items in one store call (the helper's route entries
// of one request, codex-cli session_pool.rs). The core's batch limits
// (512 items, 3 MiB) come back as 400.
func (s *stateService) setMany(ctx context.Context, req *stateSetMany) (stateEmpty, error) {
	if len(req.Items) == 0 {
		return stateEmpty{}, nil
	}
	items := make([]pluginsdk.KVItem, len(req.Items))
	for i, it := range req.Items {
		if err := checkStateKeys(it.Key); err != nil {
			return stateEmpty{}, badState("items[%d]: key not allowed", i)
		}
		val, err := decodeStateValue(fmt.Sprintf("items[%d].value", i), it.Value)
		if err != nil {
			return stateEmpty{}, err
		}
		ttl, err := stateTTL(it.TTLMs)
		if err != nil {
			return stateEmpty{}, err
		}
		items[i] = pluginsdk.KVItem{Key: it.Key, Value: val, TTL: ttl}
	}
	return stateEmpty{}, s.store.SetMany(ctx, items)
}

func (s *stateService) delete(ctx context.Context, req *stateKeys) (stateEmpty, error) {
	if err := checkStateKeys(req.Keys...); err != nil || len(req.Keys) == 0 {
		return stateEmpty{}, err
	}
	return stateEmpty{}, s.store.Delete(ctx, req.Keys)
}

type stateCAS struct {
	Key         string `json:"key"`
	ExpectFound bool   `json:"expect_found"`
	Expect      string `json:"expect"`
	Value       string `json:"value"`
	Delete      bool   `json:"delete"`
	TTLMs       int64  `json:"ttl_ms"`
}

type stateCASResult struct {
	Swapped bool   `json:"swapped"`
	Found   bool   `json:"found"`
	Current string `json:"current"`
}

func (s *stateService) cas(ctx context.Context, req *stateCAS) (stateCASResult, error) {
	if err := checkStateKeys(req.Key); err != nil {
		return stateCASResult{}, err
	}
	in := casRequest{ExpectFound: req.ExpectFound, Delete: req.Delete}
	var err error
	if in.Expect, err = decodeStateValue("expect", req.Expect); err != nil {
		return stateCASResult{}, err
	}
	if in.Value, err = decodeStateValue("value", req.Value); err != nil {
		return stateCASResult{}, err
	}
	if in.TTL, err = stateTTL(req.TTLMs); err != nil {
		return stateCASResult{}, err
	}
	res, err := s.store.CompareAndSwap(ctx, req.Key, in)
	if err != nil {
		return stateCASResult{}, err
	}
	out := stateCASResult{Swapped: res.Swapped, Found: res.Found}
	if res.Found {
		out.Current = base64.StdEncoding.EncodeToString(res.Current)
	}
	return out, nil
}
