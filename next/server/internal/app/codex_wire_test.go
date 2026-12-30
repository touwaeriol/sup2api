package app

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/coder/websocket"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pkgsig"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/account"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/config"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/testutil"
)

type recordedHubCall struct {
	Method  string
	Path    string
	Headers http.Header
	Body    []byte
}

type recordedHubWS struct {
	HandshakeHeaders http.Header
	InitJSON         string
	Frames           [][]byte
}

type mockCodexHubAccount struct {
	RemoteID   int64
	Email      string
	PlanType   string
	ChatGPTID  string
	ActiveTill string
	Exhausted  bool
}

type mockCodexHubServer struct {
	t        *testing.T
	srv      *httptest.Server
	adminKey string

	mu            sync.Mutex
	settings      map[string]any
	accounts      map[string]*mockCodexHubAccount
	devicePolls   map[string]int
	usagePrimary  float64
	usageWeek     float64
	resetsAvail   int
	oauthCalls    []recordedHubCall
	infoCalls     []recordedHubCall
	usageCalls    []recordedHubCall
	resetCalls    []recordedHubCall
	responseCalls []recordedHubCall
	imageCalls    []recordedHubCall
	wsConns       []recordedHubWS
	// failResponse, when set, may answer a /v1/responses call of the account key instead of the hub.
	failResponse func(w http.ResponseWriter, key string, call recordedHubCall) bool
}

func newMockCodexHubServer(t *testing.T, adminKey string) *mockCodexHubServer {
	t.Helper()
	m := &mockCodexHubServer{
		t:        t,
		adminKey: adminKey,
		settings: map[string]any{
			"originator":                "Codex Desktop",
			"user_agent":                "Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.5313.41342)",
			"session_pool_size":         4,
			"session_ttl_minutes":       240,
			"turn_pool_size":            5,
			"turn_ttl_minutes":          10,
			"native_websocket_enabled":  true,
			"ws_max_connections":        8,
			"telemetry_enabled":         true,
			"encrypted_rectify_enabled": true,
			"auto_reset_enabled":        false,
			"auto_reset_threshold_dir":  "gte",
			"auto_reset_days":           3.0,
			"auto_credits_enabled":      false,
		},
		accounts:     map[string]*mockCodexHubAccount{},
		devicePolls:  map[string]int{},
		usagePrimary: 18,
		usageWeek:    42,
		resetsAvail:  1,
	}
	m.srv = httptest.NewServer(http.HandlerFunc(m.serveHTTP))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *mockCodexHubServer) seedAccount(apiKey string, acc mockCodexHubAccount) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := acc
	m.accounts[apiKey] = &cp
}

func (m *mockCodexHubServer) setExhausted(apiKey string, exhausted bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if acc, ok := m.accounts[apiKey]; ok {
		acc.Exhausted = exhausted
	}
}

func (m *mockCodexHubServer) setUsageWindows(primary, week float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.usagePrimary = primary
	m.usageWeek = week
}

func bearerToken(r *http.Request) string {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if tok, ok := strings.CutPrefix(auth, "Bearer "); ok {
		return strings.TrimSpace(tok)
	}
	return ""
}

func recordHubRequest(r *http.Request) recordedHubCall {
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
	}
	return recordedHubCall{
		Method:  r.Method,
		Path:    r.URL.Path,
		Headers: r.Header.Clone(),
		Body:    body,
	}
}

func (m *mockCodexHubServer) requireAdmin(w http.ResponseWriter, r *http.Request) bool {
	if bearerToken(r) != m.adminKey {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":{"code":"unauthorized","message":"invalid hub admin key"}}`)
		return false
	}
	return true
}

func (m *mockCodexHubServer) requireAccount(w http.ResponseWriter, r *http.Request) (string, *mockCodexHubAccount, bool) {
	tok := bearerToken(r)
	m.mu.Lock()
	acc, ok := m.accounts[tok]
	var snap mockCodexHubAccount
	if ok {
		snap = *acc
	}
	m.mu.Unlock()
	if !ok {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":{"code":"invalid_api_key","message":"unknown cxh_ak key"}}`)
		return "", nil, false
	}
	return tok, &snap, true
}

func (m *mockCodexHubServer) serveHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/api/v1/settings" && (r.Method == http.MethodGet || r.Method == http.MethodPut):
		if !m.requireAdmin(w, r) {
			return
		}
		if r.Method == http.MethodPut {
			var patch map[string]any
			if b, err := io.ReadAll(r.Body); err == nil && len(b) > 0 {
				_ = json.Unmarshal(b, &patch)
			}
			m.mu.Lock()
			for k, v := range patch {
				m.settings[k] = v
			}
			m.mu.Unlock()
		}
		m.mu.Lock()
		cp := make(map[string]any, len(m.settings))
		for k, v := range m.settings {
			cp[k] = v
		}
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": cp})

	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/accounts/summaries":
		if !m.requireAdmin(w, r) {
			return
		}
		m.mu.Lock()
		cp := make(map[string]any, len(m.settings))
		for k, v := range m.settings {
			cp[k] = v
		}
		accts := make([]map[string]any, 0, len(m.accounts))
		for _, a := range m.accounts {
			accts = append(accts, map[string]any{
				"id":                        a.RemoteID,
				"email":                     a.Email,
				"plan_type":                 a.PlanType,
				"chatgpt_account_id":        a.ChatGPTID,
				"subscription_active_until": a.ActiveTill,
				"status":                    "active",
				"reset_credits_available":   m.resetsAvail,
				"auto_reset_mode":           "inherit",
				"auto_credits_mode":         "inherit",
			})
		}
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"settings": cp, "accounts": accts}})

	case strings.HasPrefix(r.URL.Path, "/api/v1/accounts/"):
		if !m.requireAdmin(w, r) {
			return
		}
		remIDStr := strings.TrimPrefix(r.URL.Path, "/api/v1/accounts/")
		var remID int64
		_, _ = fmt.Sscanf(remIDStr, "%d", &remID)
		m.mu.Lock()
		var foundKey string
		var found *mockCodexHubAccount
		for k, a := range m.accounts {
			if a.RemoteID == remID {
				foundKey, found = k, a
				break
			}
		}
		if found == nil {
			m.mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":{"code":"not_found","message":"account not found"}}`)
			return
		}
		if r.Method == http.MethodDelete {
			delete(m.accounts, foundKey)
			m.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"data":{"deleted":true}}`)
			return
		}
		snap := *found
		avail := m.resetsAvail
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"id":                        snap.RemoteID,
				"email":                     snap.Email,
				"plan_type":                 snap.PlanType,
				"chatgpt_account_id":        snap.ChatGPTID,
				"subscription_active_until": snap.ActiveTill,
				"status":                    "active",
				"reset_credits_available":   avail,
				"auto_reset_mode":           "inherit",
				"auto_credits_mode":         "inherit",
			},
		})

	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/oauth/device/start":
		if !m.requireAdmin(w, r) {
			return
		}
		call := recordHubRequest(r)
		m.mu.Lock()
		m.oauthCalls = append(m.oauthCalls, call)
		m.devicePolls["dev-sess-1"] = 0
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":{"session_id":"dev-sess-1","verification_url":"https://auth.openai.com/codex/device","user_code":"HUB1-2345","interval":2,"expires_in":900}}`)

	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/oauth/device/poll":
		if !m.requireAdmin(w, r) {
			return
		}
		call := recordHubRequest(r)
		sessID := gjson.GetBytes(call.Body, "session_id").String()
		m.mu.Lock()
		m.oauthCalls = append(m.oauthCalls, call)
		m.devicePolls[sessID]++
		n := m.devicePolls[sessID]
		if n >= 2 && m.accounts["cxh_ak_acct_1"] == nil {
			m.accounts["cxh_ak_acct_1"] = &mockCodexHubAccount{
				RemoteID:   101,
				Email:      "hub1@example.com",
				PlanType:   "pro",
				ChatGPTID:  "cgpt-hub-1",
				ActiveTill: "2027-03-01T00:00:00Z",
			}
		}
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if n < 2 {
			_, _ = io.WriteString(w, `{"data":{"status":"pending","interval":2}}`)
			return
		}
		_, _ = io.WriteString(w, `{"data":{"status":"done","account_api_key":"cxh_ak_acct_1","account":{"id":101,"email":"hub1@example.com","plan_type":"pro","chatgpt_account_id":"cgpt-hub-1","subscription_active_until":"2027-03-01T00:00:00Z"}}}`)

	case r.Method == http.MethodGet && (r.URL.Path == "/api/v1/account/info" || r.URL.Path == "/api/v1/account/self"):
		_, acc, ok := m.requireAccount(w, r)
		if !ok {
			return
		}
		call := recordHubRequest(r)
		m.mu.Lock()
		m.infoCalls = append(m.infoCalls, call)
		avail := m.resetsAvail
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"id":                        acc.RemoteID,
				"account_id":                acc.RemoteID,
				"email":                     acc.Email,
				"plan_type":                 acc.PlanType,
				"chatgpt_account_id":        acc.ChatGPTID,
				"subscription_active_until": acc.ActiveTill,
				"subscription_verified_at":  time.Now().UTC().Format(time.RFC3339),
				"status":                    "active",
				"reset_credits_available":   avail,
				"credits": map[string]any{
					"has_credits": false,
					"unlimited":   false,
					"balance":     "",
				},
			},
		})

	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/account/usage":
		_, acc, ok := m.requireAccount(w, r)
		if !ok {
			return
		}
		call := recordHubRequest(r)
		m.mu.Lock()
		m.usageCalls = append(m.usageCalls, call)
		pPct, wPct, avail := m.usagePrimary, m.usageWeek, m.resetsAvail
		m.mu.Unlock()
		now := time.Now().Unix()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"plan_type": acc.PlanType,
			"rate_limit": map[string]any{
				"allowed":       pPct < 100 && wPct < 100,
				"limit_reached": pPct >= 100 || wPct >= 100,
				"primary_window": map[string]any{
					"used_percent":         pPct,
					"limit_window_seconds": 18000,
					"reset_after_seconds":  3600,
					"reset_at":             now + 3600,
				},
				"secondary_window": map[string]any{
					"used_percent":         wPct,
					"limit_window_seconds": 604800,
					"reset_after_seconds":  86400,
					"reset_at":             now + 86400,
				},
			},
			"rate_limit_reset_credits": map[string]any{
				"available_count": avail,
			},
		})

	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/account/reset-credits":
		_, _, ok := m.requireAccount(w, r)
		if !ok {
			return
		}
		call := recordHubRequest(r)
		m.mu.Lock()
		m.resetCalls = append(m.resetCalls, call)
		avail := m.resetsAvail
		m.mu.Unlock()
		status := "redeemed"
		if avail > 0 {
			status = "available"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"available_count": avail,
				"credits": []map[string]any{
					{
						"id":          "rlrc_hub_1",
						"title":       "Full reset",
						"description": "Reset usage windows",
						"status":      status,
						"granted_at":  time.Now().Add(-24 * time.Hour).Unix(),
						"expires_at":  nil,
					},
				},
			},
		})

	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/account/reset-credits/consume":
		_, _, ok := m.requireAccount(w, r)
		if !ok {
			return
		}
		call := recordHubRequest(r)
		m.mu.Lock()
		m.resetCalls = append(m.resetCalls, call)
		if m.resetsAvail > 0 {
			m.resetsAvail--
		}
		remAvail := m.resetsAvail
		m.usagePrimary = 0
		m.usageWeek = 4
		for _, a := range m.accounts {
			a.Exhausted = false
		}
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"outcome":                 "reset",
				"windows_reset":           2,
				"reset_credits_available": remAvail,
			},
		})

	case r.Method == http.MethodGet && r.URL.Path == "/v1/responses":
		m.serveResponsesWS(w, r)

	case r.Method == http.MethodPost && r.URL.Path == "/v1/responses":
		m.serveResponsesHTTP(w, r)

	case r.Method == http.MethodPost && (r.URL.Path == "/v1/images/generations" || r.URL.Path == "/v1/images/edits"):
		m.serveImagesHTTP(w, r)

	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (m *mockCodexHubServer) serveResponsesHTTP(w http.ResponseWriter, r *http.Request) {
	key, acc, ok := m.requireAccount(w, r)
	if !ok {
		return
	}
	call := recordHubRequest(r)
	m.mu.Lock()
	m.responseCalls = append(m.responseCalls, call)
	idx := len(m.responseCalls)
	fail := m.failResponse
	m.mu.Unlock()

	if fail != nil && fail(w, key, call) {
		return
	}
	if acc.Exhausted {
		resetUnix := time.Now().Add(30 * time.Minute).Unix()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Codex-Primary-Used-Percent", "100")
		w.Header().Set("X-Codex-Primary-Window-Minutes", "300")
		w.Header().Set("X-Codex-Primary-Reset-At", fmt.Sprintf("%d", resetUnix))
		w.WriteHeader(http.StatusTooManyRequests)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]any{
				"type":      "usage_limit_reached",
				"code":      "usage_limit_reached",
				"message":   "You've hit your usage limit for " + key,
				"plan_type": acc.PlanType,
				"resets_at": resetUnix,
			},
		})
		return
	}

	model := gjson.GetBytes(call.Body, "model").String()
	if model == "" {
		model = "gpt-6-sol"
	}
	replyText := fmt.Sprintf("hub-ok-%s-%d", key, idx)
	respID := fmt.Sprintf("resp_hub_%d", idx)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Codex-Turn-State", fmt.Sprintf("ts-%s-%04d", key, idx))
	w.Header().Set("X-Codex-Primary-Used-Percent", "37.5")
	w.Header().Set("X-Codex-Primary-Window-Minutes", "300")
	w.Header().Set("X-Codex-Primary-Reset-At", fmt.Sprintf("%d", time.Now().Add(2*time.Hour).Unix()))
	w.WriteHeader(http.StatusOK)

	createdEv := fmt.Sprintf(`{"type":"response.created","response":{"id":%q,"object":"response","status":"in_progress","model":%q}}`, respID, model)
	deltaEv := fmt.Sprintf(`{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":%q}`, replyText)
	completedEv := fmt.Sprintf(`{"type":"response.completed","response":{"id":%q,"object":"response","status":"completed","model":%q,"output":[{"type":"message","id":"msg_1","status":"completed","role":"assistant","content":[{"type":"output_text","text":%q,"annotations":[]}]}],"usage":{"input_tokens":12,"input_tokens_details":{"cached_tokens":0},"output_tokens":6,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":18}}}`, respID, model, replyText)
	_, _ = fmt.Fprintf(w, "event: response.created\ndata: %s\n\nevent: response.output_text.delta\ndata: %s\n\nevent: response.completed\ndata: %s\n\n", createdEv, deltaEv, completedEv)
}

func (m *mockCodexHubServer) serveResponsesWS(w http.ResponseWriter, r *http.Request) {
	key, _, ok := m.requireAccount(w, r)
	if !ok {
		return
	}
	var initDecoded string
	if rawInit := strings.TrimSpace(r.Header.Get("X-Codex-Hub-Ws-Init")); rawInit != "" {
		if dec, err := base64.RawURLEncoding.DecodeString(rawInit); err == nil {
			initDecoded = string(dec)
		}
	}
	hdrSnap := r.Header.Clone()
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()

	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()

	m.mu.Lock()
	m.wsConns = append(m.wsConns, recordedHubWS{
		HandshakeHeaders: hdrSnap,
		InitJSON:         initDecoded,
	})
	connSlot := len(m.wsConns) - 1
	wsIdx := len(m.wsConns)
	m.mu.Unlock()

	for turnIdx := 1; ; turnIdx++ {
		_, frame, err := conn.Read(ctx)
		if err != nil {
			return
		}
		m.mu.Lock()
		m.wsConns[connSlot].Frames = append(m.wsConns[connSlot].Frames, append([]byte(nil), frame...))
		m.mu.Unlock()

		model := gjson.GetBytes(frame, "model").String()
		if model == "" {
			model = "gpt-6-sol"
		}
		replyText := fmt.Sprintf("ws-ok-%s-%d-%d", key, wsIdx, turnIdx)
		respID := fmt.Sprintf("resp_ws_%d_%d", wsIdx, turnIdx)
		resetAt := time.Now().Add(2 * time.Hour).Unix()
		events := []string{
			fmt.Sprintf(`{"type":"codex.rate_limits","rate_limits":{"primary":{"used_percent":44.0,"window_minutes":300,"reset_at":%d},"secondary":{"used_percent":21.0,"window_minutes":10080,"reset_at":%d}}}`, resetAt, resetAt+86400),
			fmt.Sprintf(`{"type":"response.created","response":{"id":%q,"object":"response","status":"in_progress","model":%q}}`, respID, model),
			fmt.Sprintf(`{"type":"response.output_text.delta","item_id":"msg_ws_1","output_index":0,"content_index":0,"delta":%q}`, replyText),
			fmt.Sprintf(`{"type":"response.completed","response":{"id":%q,"object":"response","status":"completed","model":%q,"output":[{"type":"message","id":"msg_ws_1","status":"completed","role":"assistant","content":[{"type":"output_text","text":%q,"annotations":[]}]}],"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}}`, respID, model, replyText),
		}
		for _, ev := range events {
			if wErr := conn.Write(ctx, websocket.MessageText, []byte(ev)); wErr != nil {
				return
			}
		}
	}
}

func (m *mockCodexHubServer) serveImagesHTTP(w http.ResponseWriter, r *http.Request) {
	_, _, ok := m.requireAccount(w, r)
	if !ok {
		return
	}
	call := recordHubRequest(r)
	m.mu.Lock()
	m.imageCalls = append(m.imageCalls, call)
	m.mu.Unlock()

	if gjson.GetBytes(call.Body, "stream").Bool() {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `event: image_edit.completed`+"\n"+
			`data: {"type":"image_edit.completed","b64_json":"d2lyZS1pbWFnZQ==","created_at":1740000000,"size":"1024x1024","quality":"high","background":"opaque","output_format":"png","usage":{"input_tokens":20,"input_tokens_details":{"image_tokens":10,"text_tokens":10},"output_tokens":100,"total_tokens":120}}`+"\n\n")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, `{"created":1740000000,"data":[{"b64_json":"d2lyZS1pbWFnZQ=="}],"size":"1024x1024","quality":"high","output_format":"png","usage":{"input_tokens":15,"input_tokens_details":{"image_tokens":0,"text_tokens":15},"output_tokens":100,"total_tokens":115}}`)
}

// codexWireExtraProtocols are the converted protocols opened on test Codex accounts.
var codexWireExtraProtocols = []string{"openai.chat", "anthropic.messages"}

// TestCodexEndToEndHubAdapter boots a full standalone Core node with PostgreSQL,
// Redis, and the compiled thin codex 0.9.0 builtin .s2plugin (no exec / net.direct /
// Rust CLI helper), verifying settings configuration (bare IP:Port + secret key),
// OAuth device & direct-key binding, HTTP /v1/responses, converted /v1/chat/completions,
// /v1/images/{generations,edits}, WebSocket /v1/responses (X-Codex-Hub-WS-Init),
// quota sampling, official reset redemption, and 429 window-full failover.
func TestCodexEndToEndHubAdapter(t *testing.T) {
	db := testutil.DB(t)
	mr := miniredis.RunT(t)
	const hubAdminKey = "cxh_adm_wire_secret"
	hub := newMockCodexHubServer(t, hubAdminKey)
	hub.seedAccount("cxh_ak_acct_2", mockCodexHubAccount{
		RemoteID:   102,
		Email:      "hub2@example.com",
		PlanType:   "plus",
		ChatGPTID:  "cgpt-hub-2",
		ActiveTill: "2027-04-01T00:00:00Z",
	})

	builtinDir, trustKey := codexWireBuiltin(t)
	const (
		adminEmail = "admin@codex-hub-wire.test"
		adminPass  = "Codex-Hub-Wire-Pass-123!"
	)
	node := startCodexWireCore(t, db, mr, builtinDir, trustKey, "codex-hub-node-1", adminEmail, adminPass)
	api := node.admin()
	adminID := api.login()

	// 1. Verify thin codex 0.9.11 plugin holds NO exec, net.direct, or broadcast grants.
	plgDetail := api.mustOK(http.MethodGet, "/plugins/codex", nil)
	if gotVer := plgDetail.Get("active_version").String(); gotVer != "0.9.11" {
		t.Fatalf("expected active_version=0.9.11, got %q (%s)", gotVer, plgDetail.Raw)
	}
	for _, forbidden := range []string{"exec", "net.direct", "broadcast"} {
		if g := plgDetail.Get(fmt.Sprintf(`grants.#(permission==%q)`, forbidden)); g.Exists() {
			t.Fatalf("thin codex 0.9.11 must not hold %s grant: %s", forbidden, plgDetail.Get("grants").Raw)
		}
	}

	// 2. Configure plugin settings with bare IP:Port and secret hub_api_key; wait for configure.
	bareHostPort := strings.TrimPrefix(hub.srv.URL, "http://")
	configureCodexPluginSettings(t, []*codexWireAPI{api}, bareHostPort, hubAdminKey, 3.5)

	gotSettings := api.mustOK(http.MethodGet, "/plugins/codex/settings", nil)
	if gotURL := gotSettings.Get("values.hub_base_url").String(); gotURL != hub.srv.URL {
		t.Fatalf("expected normalized hub_base_url %q, got %q", hub.srv.URL, gotURL)
	}
	if gotMask := gotSettings.Get("values.hub_api_key").String(); gotMask != "******" {
		t.Fatalf("expected masked hub_api_key=******, got %q", gotMask)
	}

	// 3. Proxy-ticket device-code auth (Account 1; raw proxy_url rejected per 0.9.3+) + direct key verify (Account 2).
	const instID = "550e8400-e29b-41d4-a716-446655440000"
	if st, rej := api.call(http.MethodPost, "/p/codex/auth/device/start", map[string]any{
		"proxy_url":       "http://198.51.100.9:8080",
		"installation_id": instID,
	}); st != http.StatusBadRequest || rej.Get("error.code").String() != "proxy_ticket_required" {
		t.Fatalf("expected 400 proxy_ticket_required on raw proxy_url, got %d %s", st, rej.Raw)
	}
	proxyTicket := api.mustOK(http.MethodPost, "/account-types/codex/codex_device/proxy-ticket", map[string]any{
		"proxy_url": "http://198.51.100.9:8080",
	}).Get("ticket").String()
	devStart := api.mustOK(http.MethodPost, "/p/codex/auth/device/start", map[string]any{
		"installation_id": instID,
	}, "X-Sub2API-Proxy-Ticket", proxyTicket)
	sessID := devStart.Get("session_id").String()
	poll1 := api.mustOK(http.MethodPost, "/p/codex/auth/device/poll", map[string]any{"session_id": sessID})
	if poll1.Get("status").String() != "pending" {
		t.Fatalf("expected first poll pending, got %s", poll1.Raw)
	}
	poll2 := api.mustOK(http.MethodPost, "/p/codex/auth/device/poll", map[string]any{"session_id": sessID})
	if poll2.Get("status").String() != "done" || poll2.Get("credentials.account_api_key").String() != "cxh_ak_acct_1" {
		t.Fatalf("expected second poll done with cxh_ak_acct_1, got %s", poll2.Raw)
	}

	verified2 := api.mustOK(http.MethodPost, "/p/codex/auth/key/verify", map[string]any{
		"account_api_key": "cxh_ak_acct_2",
	})
	if verified2.Get("credentials.email").String() != "hub2@example.com" ||
		verified2.Get("credentials.remote_account_id").Int() != 102 {
		t.Fatalf("unexpected /auth/key/verify response: %s", verified2.Raw)
	}

	// 4. Create group, two prioritized Codex accounts, prices, balance, and gateway API key.
	groupID := api.mustOK(http.MethodPost, "/groups", map[string]any{
		"name": "codex-hub-grp", "description": "hub test", "visibility": "public", "rate_multiplier": "1", "model_allowlist": []string{},
	}).Get("id").Int()

	var creds1, creds2 map[string]any
	_ = json.Unmarshal([]byte(poll2.Get("credentials").Raw), &creds1)
	_ = json.Unmarshal([]byte(verified2.Get("credentials").Raw), &creds2)

	acct1ID := api.mustOK(http.MethodPost, "/accounts", map[string]any{
		"name": "codex-hub-acct-1", "plugin_key": "codex", "type": "codex_device",
		"group_ids": []int64{groupID}, "priority": 10, "max_concurrency": 10,
		"schedulable": true, "credentials": creds1, "extra_protocols": codexWireExtraProtocols,
		"model_protocols": []map[string]any{{"models": []string{"gpt-image-2"}, "protocols": []string{"openai.images"}}},
	}).Get("id").Int()

	acct2ID := api.mustOK(http.MethodPost, "/accounts", map[string]any{
		"name": "codex-hub-acct-2", "plugin_key": "codex", "type": "codex_oauth",
		"group_ids": []int64{groupID}, "priority": 1, "max_concurrency": 10,
		"schedulable": true, "credentials": creds2, "extra_protocols": codexWireExtraProtocols,
		"model_mapping":   map[string]string{"gpt-6-luna": "gpt-6-astra"},
		"model_protocols": []map[string]any{{"models": []string{"gpt-image-2"}, "protocols": []string{"openai.images"}}},
	}).Get("id").Int()
	_ = acct2ID

	for _, mName := range []string{"gpt-6-sol", "gpt-6-luna"} {
		api.mustOK(http.MethodPost, "/prices", map[string]any{
			"model": mName, "mode": "expression", "expression": "p*2 + c*10", "note": "hub test",
		})
	}
	api.mustOK(http.MethodPost, "/prices", map[string]any{
		"model": "gpt-image-2", "mode": "expression", "expression": "p*5 + img_o*30 + c*10", "note": "hub image test",
	})
	api.mustOK(http.MethodPost, fmt.Sprintf("/users/%d/balance/adjust", adminID), map[string]any{
		"amount": "100", "credit": true, "note": "seed",
	}, "Idempotency-Key", "codex-hub-seed")
	apiKey := api.mustOK(http.MethodPost, "/me/api-keys", map[string]any{
		"name": "codex-hub-key", "group_id": groupID,
	}).Get("key").String()

	// 5. Console account test (chat & image models) carries X-Codex-Hub-Is-Probe: 1.
	chatProbe := api.mustOK(http.MethodPost, fmt.Sprintf("/accounts/%d/test", acct1ID), map[string]any{"model": "gpt-6-luna"})
	if !chatProbe.Get("ok").Bool() || chatProbe.Get("protocol").String() != "openai.responses" {
		t.Fatalf("chat probe failed: %s", chatProbe.Raw)
	}
	imgProbe := api.mustOK(http.MethodPost, fmt.Sprintf("/accounts/%d/test", acct1ID), map[string]any{"model": "gpt-image-2"})
	if !imgProbe.Get("ok").Bool() || imgProbe.Get("protocol").String() != "openai.images" {
		t.Fatalf("image probe failed: %s", imgProbe.Raw)
	}
	hub.mu.Lock()
	probeRespHdr := hub.responseCalls[0].Headers.Clone()
	probeImgHdr := hub.imageCalls[0].Headers.Clone()
	hub.mu.Unlock()
	if probeRespHdr.Get("X-Codex-Hub-Is-Probe") != "1" || probeImgHdr.Get("X-Codex-Hub-Is-Probe") != "1" {
		t.Fatalf("expected X-Codex-Hub-Is-Probe=1 on probes, got resp=%q img=%q",
			probeRespHdr.Get("X-Codex-Hub-Is-Probe"), probeImgHdr.Get("X-Codex-Hub-Is-Probe"))
	}

	gwPost := func(path string, payload map[string]any) (int, http.Header, []byte) {
		t.Helper()
		raw, _ := json.Marshal(payload)
		req, _ := http.NewRequest(http.MethodPost, node.baseURL+path, bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+apiKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := node.cli.Do(req)
		if err != nil {
			t.Fatalf("gateway POST %s: %v", path, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header.Clone(), b
	}

	// 6. HTTP /v1/responses (streaming & non-streaming) + core-converted /v1/chat/completions.
	stCode, stHdr, stBody := gwPost("/v1/responses", map[string]any{
		"model":  "gpt-6-sol",
		"input":  "hello stream",
		"stream": true,
	})
	if stCode != http.StatusOK || !strings.Contains(stHdr.Get("Content-Type"), "text/event-stream") ||
		!bytes.Contains(stBody, []byte("hub-ok-cxh_ak_acct_1-")) {
		t.Fatalf("streaming /v1/responses: %d %v %s", stCode, stHdr, stBody)
	}

	nsCode, _, nsBody := gwPost("/v1/responses", map[string]any{
		"model":  "gpt-6-sol",
		"input":  "hello non-stream",
		"stream": false,
	})
	if nsCode != http.StatusOK || !strings.Contains(gjson.GetBytes(nsBody, "output.0.content.0.text").String(), "hub-ok-cxh_ak_acct_1-") {
		t.Fatalf("non-streaming /v1/responses: %d %s", nsCode, nsBody)
	}

	ccCode, _, ccBody := gwPost("/v1/chat/completions", map[string]any{
		"model":  "gpt-6-sol",
		"stream": false,
		"messages": []map[string]any{
			{"role": "user", "content": "hello converted chat"},
		},
	})
	if ccCode != http.StatusOK || gjson.GetBytes(ccBody, "object").String() != "chat.completion" ||
		!strings.Contains(gjson.GetBytes(ccBody, "choices.0.message.content").String(), "hub-ok-cxh_ak_acct_1-") {
		t.Fatalf("/v1/chat/completions conversion failed: %d %s", ccCode, ccBody)
	}
	hub.mu.Lock()
	ccForwarded := hub.responseCalls[len(hub.responseCalls)-1]
	hub.mu.Unlock()
	if ccForwarded.Headers.Get("Authorization") != "Bearer cxh_ak_acct_1" ||
		ccForwarded.Headers.Get("X-Codex-Hub-Request-Id") == "" ||
		ccForwarded.Headers.Get("X-Codex-Hub-Client-Protocol") != "openai.chat" ||
		ccForwarded.Headers.Get("X-Codex-Hub-Upstream-Model") != "gpt-6-sol" {
		t.Fatalf("converted chat headers mismatch: %v", ccForwarded.Headers)
	}

	// 7. Images endpoints (/v1/images/generations JSON & /v1/images/edits SSE).
	genCode, _, genBody := gwPost("/v1/images/generations", map[string]any{
		"model":  "gpt-image-2",
		"prompt": "a small green triangle",
		"size":   "1024x1024",
	})
	if genCode != http.StatusOK || gjson.GetBytes(genBody, "data.0.b64_json").String() != "d2lyZS1pbWFnZQ==" {
		t.Fatalf("/v1/images/generations: %d %s", genCode, genBody)
	}
	editCode, editHdr, editBody := gwPost("/v1/images/edits", map[string]any{
		"model":  "gpt-image-2",
		"prompt": "turn it blue",
		"stream": true,
		"images": []map[string]any{{"image_url": "data:image/png;base64,d2lyZS1pbWFnZQ=="}},
	})
	if editCode != http.StatusOK || !strings.Contains(editHdr.Get("Content-Type"), "text/event-stream") ||
		!bytes.Contains(editBody, []byte("event: image_edit.completed")) {
		t.Fatalf("/v1/images/edits stream=true: %d %v %s", editCode, editHdr, editBody)
	}

	// Verify passive HTTP header quota (5h=37.5) was sampled onto Account 1.
	httpQuota := api.mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d/quota", acct1ID), nil)
	if gotPct := httpQuota.Get(`windows.#(key=="5h").utilization`).Float(); gotPct != 37.5 {
		t.Fatalf("expected passive HTTP header 5h=37.5 on Account 1, got %v (%s)", gotPct, httpQuota.Raw)
	}

	// 8. Native WebSocket /v1/responses forwarding with X-Codex-Hub-WS-Init, passive codex.rate_limits,
	// and Turn 2 model rewrite ("gpt-6-luna" -> "gpt-6-astra") on the same open WS connection without re-handshaking.
	api.mustOK(http.MethodPatch, fmt.Sprintf("/accounts/%d", acct1ID), map[string]any{"schedulable": false})
	wsReplies := runResponsesWSTurns(t, node.baseURL, apiKey,
		map[string]any{
			"type":                 "response.create",
			"model":                "gpt-6-sol",
			"prompt_cache_key":     "pck-ws-single",
			"previous_response_id": "resp_prev_99",
			"input": []map[string]any{
				{"type": "message", "role": "user", "content": []map[string]any{{"type": "input_text", "text": "hello ws turn 1"}}},
			},
		},
		map[string]any{
			"type":                 "response.create",
			"model":                "gpt-6-luna",
			"previous_response_id": "resp_ws_1_1",
			"input": []map[string]any{
				{"type": "message", "role": "user", "content": []map[string]any{{"type": "input_text", "text": "hello ws turn 2 mapped"}}},
			},
		},
	)
	api.mustOK(http.MethodPatch, fmt.Sprintf("/accounts/%d", acct1ID), map[string]any{"schedulable": true})
	if len(wsReplies) != 2 ||
		!strings.Contains(wsReplies[0], "ws-ok-cxh_ak_acct_2-1-1") ||
		!strings.Contains(wsReplies[1], "ws-ok-cxh_ak_acct_2-1-2") {
		t.Fatalf("unexpected WS completed events: %v", wsReplies)
	}
	hub.mu.Lock()
	if len(hub.wsConns) != 1 {
		hub.mu.Unlock()
		t.Fatalf("expected 1 WS connection on hub across 2 turns, got %d", len(hub.wsConns))
	}
	wsRec := hub.wsConns[0]
	hub.mu.Unlock()
	if wsRec.HandshakeHeaders.Get("Authorization") != "Bearer cxh_ak_acct_2" ||
		wsRec.HandshakeHeaders.Get("X-Codex-Hub-Request-Id") == "" ||
		gjson.Get(wsRec.InitJSON, "model").String() != "gpt-6-sol" ||
		gjson.Get(wsRec.InitJSON, "prompt_cache_key").String() != "pck-ws-single" ||
		gjson.Get(wsRec.InitJSON, "previous_response_id").String() != "resp_prev_99" {
		t.Fatalf("WS handshake X-Codex-Hub-WS-Init mismatch: hdr=%v init=%s", wsRec.HandshakeHeaders, wsRec.InitJSON)
	}
	if len(wsRec.Frames) != 2 ||
		gjson.GetBytes(wsRec.Frames[0], "model").String() != "gpt-6-sol" ||
		gjson.GetBytes(wsRec.Frames[1], "model").String() != "gpt-6-astra" {
		t.Fatalf("expected Turn 2 WS frame model rewritten to gpt-6-astra on same connection, got frames=%s", wsRec.Frames)
	}

	wsQuotaDeadline := time.Now().Add(5 * time.Second)
	for {
		quotaSnap := api.mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d/quota", acct2ID), nil)
		if quotaSnap.Get(`windows.#(key=="5h").utilization`).Float() == 44 &&
			quotaSnap.Get(`windows.#(key=="7d").utilization`).Float() == 21 {
			break
		}
		if time.Now().After(wsQuotaDeadline) {
			t.Fatalf("expected passive WS codex.rate_limits 5h=44, 7d=21 on Account 2, last=%s", quotaSnap.Raw)
		}
		time.Sleep(30 * time.Millisecond)
	}

	// 9. Active quota query + 429 window-full automatic disable & seamless failover to Account 2 + reset credit recovery.
	hub.setExhausted("cxh_ak_acct_1", true)
	foCode, _, foBody := gwPost("/v1/responses", map[string]any{
		"model":  "gpt-6-sol",
		"input":  "failover when acct 1 hits 429",
		"stream": false,
	})
	if foCode != http.StatusOK || !strings.Contains(gjson.GetBytes(foBody, "output.0.content.0.text").String(), "hub-ok-cxh_ak_acct_2-") {
		t.Fatalf("expected 429 failover to Account 2 (cxh_ak_acct_2), got HTTP %d: %s", foCode, foBody)
	}
	acct1State := api.mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d", acct1ID), nil)
	if acct1State.Get("status").String() != "auto_disabled" ||
		!strings.HasPrefix(acct1State.Get("status_reason").String(), "Codex usage limit reached") {
		t.Fatalf("expected Account 1 auto_disabled on 429 usage_limit_reached, got %s", acct1State.Raw)
	}

	hub.setUsageWindows(100, 100)
	forcedFull := api.mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d/quota?force=true", acct1ID), nil)
	if forcedFull.Get(`windows.#(key=="5h").utilization`).Float() != 100 || forcedFull.Get("source").String() != "active" {
		t.Fatalf("active quota refresh mismatch: %s", forcedFull.Raw)
	}

	listedResets := api.mustOK(http.MethodPost, "/p/codex/reset-credits/list", map[string]any{"account_id": acct1ID})
	if listedResets.Get("available_count").Int() != 1 {
		t.Fatalf("expected 1 reset credit before consume, got %s", listedResets.Raw)
	}
	consumed := api.mustOK(http.MethodPost, "/p/codex/reset-credits/consume", map[string]any{"account_ids": []int64{acct1ID}})
	if consumed.Get("outcome").String() != "reset" || !consumed.Get("account_restored").Bool() || !consumed.Get("usage_refreshed").Bool() {
		t.Fatalf("reset consume mismatch: %s", consumed.Raw)
	}
	if st := api.mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d", acct1ID), nil).Get("status").String(); st != "active" {
		t.Fatalf("expected Account 1 restored to active after reset credit consume, got %q", st)
	}
}

func configureCodexPluginSettings(t *testing.T, admins []*codexWireAPI, hubBaseURL, hubAPIKey string, autoResetDays float64) {
	t.Helper()
	admins[0].mustOK(http.MethodPut, "/plugins/codex/settings", map[string]any{
		"values": map[string]any{
			"hub_base_url":             hubBaseURL,
			"hub_api_key":              hubAPIKey,
			"native_websocket_enabled": true,
			"auto_reset_enabled":       false,
			"auto_reset_threshold_dir": "gte",
			"auto_reset_days":          autoResetDays,
			"auto_credits_enabled":     false,
		},
	})
	deadline := time.Now().Add(15 * time.Second)
	for _, adm := range admins {
		for {
			st, res := adm.call(http.MethodGet, "/p/codex/automation/defaults", nil)
			if st == http.StatusOK && res.Get("data.auto_reset_days").Float() == autoResetDays {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for codex plugin settings convergence (last=%d %s)", st, res.Raw)
			}
			time.Sleep(30 * time.Millisecond)
		}
	}
}

func runResponsesWSTurn(t *testing.T, coreBaseURL, gatewayAPIKey string, payload map[string]any) string {
	t.Helper()
	return runResponsesWSTurns(t, coreBaseURL, gatewayAPIKey, payload)[0]
}

func runResponsesWSTurns(t *testing.T, coreBaseURL, gatewayAPIKey string, payloads ...map[string]any) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(coreBaseURL, "http") + "/v1/responses"
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + gatewayAPIKey}},
	})
	if err != nil {
		t.Fatalf("dial WS %s: %v", wsURL, err)
	}
	defer conn.CloseNow()

	out := make([]string, 0, len(payloads))
	for i, createPayload := range payloads {
		raw, _ := json.Marshal(createPayload)
		if err := conn.Write(ctx, websocket.MessageText, raw); err != nil {
			t.Fatalf("write WS response.create turn %d: %v", i+1, err)
		}
		for {
			_, msg, err := conn.Read(ctx)
			if err != nil {
				t.Fatalf("read WS turn %d until response.completed: %v", i+1, err)
			}
			if gjson.GetBytes(msg, "type").String() == "response.completed" {
				out = append(out, string(msg))
				break
			}
		}
	}
	_ = conn.Close(websocket.StatusNormalClosure, "ok")
	return out
}

var (
	codexBundleOnce      sync.Once
	cachedCodexPkgName   string
	cachedCodexPkgZip    []byte
	cachedCodexTrustKey  string
	cachedCodexBundleErr error
)

func buildSignedCodexPluginBundle(t *testing.T, builtinDir string) string {
	t.Helper()
	codexBundleOnce.Do(func() {
		cachedCodexPkgName, cachedCodexPkgZip, cachedCodexTrustKey, cachedCodexBundleErr = compileSignedCodexPluginBundle()
	})
	if cachedCodexBundleErr != nil {
		t.Fatal(cachedCodexBundleErr)
	}
	if err := os.WriteFile(filepath.Join(builtinDir, cachedCodexPkgName), cachedCodexPkgZip, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(builtinDir, "install-only.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return cachedCodexTrustKey
}

func compileSignedCodexPluginBundle() (pkgName string, pkgZip []byte, trustKey string, err error) {
	_, thisFile, _, _ := goruntime.Caller(0)
	serverDir := filepath.Clean(filepath.Join(filepath.Dir(thisFile), "..", ".."))
	codexDir := filepath.Clean(filepath.Join(serverDir, "..", "plugins", "codex"))

	manifestBytes, err := os.ReadFile(filepath.Join(codexDir, "manifest.json"))
	if err != nil {
		return "", nil, "", err
	}
	var m manifest.Manifest
	if err := json.Unmarshal(manifestBytes, &m); err != nil {
		return "", nil, "", err
	}

	tmpDir, err := os.MkdirTemp("", "codex-plugin-build-*")
	if err != nil {
		return "", nil, "", err
	}
	defer os.RemoveAll(tmpDir)

	binTmp := filepath.Join(tmpDir, "codex-plugin")
	if goruntime.GOOS == "windows" {
		binTmp += ".exe"
	}
	cmd := exec.Command("go", "build", "-o", binTmp, ".")
	cmd.Dir = codexDir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", nil, "", fmt.Errorf("build codex plugin: %w\n%s", err, out)
	}
	binBytes, err := os.ReadFile(binTmp)
	if err != nil {
		return "", nil, "", err
	}

	files := map[string][]byte{
		"manifest.json": manifestBytes,
	}
	binEntry := strings.NewReplacer("{os}", goruntime.GOOS, "{arch}", goruntime.GOARCH).Replace(m.Entry.GRPC.Binaries)
	if goruntime.GOOS == "windows" && !strings.HasSuffix(binEntry, ".exe") {
		binEntry += ".exe"
	}
	files[binEntry] = binBytes

	if m.Icon != "" {
		if iconBytes, err := os.ReadFile(filepath.Join(codexDir, filepath.FromSlash(m.Icon))); err == nil {
			files[m.Icon] = iconBytes
		} else {
			files[m.Icon] = []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`)
		}
	}
	if m.UI != nil && m.UI.Native != nil && m.UI.Native.Entry != "" {
		entryRel := m.UI.Native.Entry
		if uiBytes, err := os.ReadFile(filepath.Join(codexDir, filepath.FromSlash(entryRel))); err == nil {
			files[entryRel] = uiBytes
		} else {
			files[entryRel] = []byte("export function register() {}\n")
		}
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", nil, "", err
	}
	const keyID = "codex-wire-dev"
	sig, err := pkgsig.Sign(files, m.Publisher, keyID, priv)
	if err != nil {
		return "", nil, "", err
	}
	sigBytes, err := json.Marshal(sig)
	if err != nil {
		return "", nil, "", err
	}
	files[pkgsig.SignatureFile] = sigBytes

	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	for _, p := range paths {
		fw, err := zw.Create(p)
		if err != nil {
			return "", nil, "", err
		}
		if _, err := fw.Write(files[p]); err != nil {
			return "", nil, "", err
		}
	}
	if err := zw.Close(); err != nil {
		return "", nil, "", err
	}

	pkgName = fmt.Sprintf("%s-%s.s2plugin", m.Key, m.Version)
	pubB64 := base64.StdEncoding.EncodeToString(pub)
	return pkgName, zipBuf.Bytes(), keyID + "=" + pubB64, nil
}

func codexWireBuiltin(t *testing.T) (builtinDir, trustKey string) {
	t.Helper()
	workDir, err := os.MkdirTemp("", "s2w-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(workDir) })
	builtinDir = filepath.Join(workDir, "builtin")
	if err := os.MkdirAll(builtinDir, 0o755); err != nil {
		t.Fatal(err)
	}
	return builtinDir, buildSignedCodexPluginBundle(t, builtinDir)
}

type codexWireCore struct {
	t                     *testing.T
	baseURL               string
	log                   *lockedBuffer
	cli                   *http.Client
	adminEmail, adminPass string
	accMu                 sync.RWMutex
	acc                   *account.Service
}

func (n *codexWireCore) accountService() *account.Service {
	n.accMu.RLock()
	defer n.accMu.RUnlock()
	return n.acc
}

func runCodexWireCore(ctx context.Context, cfg *config.Config, version string, log *slog.Logger, onReady func(*boot)) error {
	b := &boot{ctx: ctx, cfg: cfg, version: version, log: log, stopper: newTeardown()}
	defer func() {
		sctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		b.stopper.run(sctx)
	}()
	if err := b.openStorage(); err != nil {
		return err
	}
	if err := b.startCluster(); err != nil {
		return err
	}
	trust, err := b.buildCoreServices()
	if err != nil {
		return err
	}
	if err := b.startPluginRuntime(trust); err != nil {
		return err
	}
	b.buildBackground()
	if err := b.startBackground(); err != nil {
		return err
	}
	if onReady != nil {
		onReady(b)
	}
	return b.startHTTP()
}

var codexWireNextPort atomic.Uint32

func pickCodexWireAddr(t *testing.T) string {
	t.Helper()
	for range 64 {
		seq := codexWireNextPort.Add(17)
		p := 19100 + int((time.Now().UnixNano()+int64(seq))%10000)
		if p < 19100 {
			p += 10000
		}
		addr := fmt.Sprintf("127.0.0.1:%d", p)
		if ln, err := net.Listen("tcp", addr); err == nil {
			_ = ln.Close()
			return addr
		}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func startCodexWireCore(t *testing.T, db *store.DB, mr *miniredis.Miniredis, builtinDir, trustKey, nodeID, adminEmail, adminPass string) *codexWireCore {
	t.Helper()
	for attempt := range 4 {
		n, bindBusy := tryStartCodexWireCoreOnce(t, db, mr, builtinDir, trustKey, nodeID, adminEmail, adminPass)
		if !bindBusy {
			return n
		}
		t.Logf("retrying core %s startup after transient port collision (attempt %d)", nodeID, attempt+1)
	}
	n, _ := tryStartCodexWireCoreOnce(t, db, mr, builtinDir, trustKey, nodeID, adminEmail, adminPass)
	return n
}

func tryStartCodexWireCoreOnce(t *testing.T, db *store.DB, mr *miniredis.Miniredis, builtinDir, trustKey, nodeID, adminEmail, adminPass string) (*codexWireCore, bool) {
	t.Helper()
	workDir, err := os.MkdirTemp("", "s2n-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(workDir) })
	shared := filepath.Join(filepath.Dir(builtinDir), "blobs")
	for _, dir := range []string{filepath.Join(workDir, "p"), shared} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	blobsLink := filepath.Join(workDir, "p", "blobs")
	if err := os.Symlink(shared, blobsLink); err != nil {
		if goruntime.GOOS == "windows" {
			if out, jErr := exec.Command("cmd", "/c", "mklink", "/J", blobsLink, shared).CombinedOutput(); jErr != nil {
				t.Fatalf("symlink/junction %s -> %s: %v (%s)", blobsLink, shared, err, out)
			}
		} else {
			t.Fatal(err)
		}
	}
	coreAddr := pickCodexWireAddr(t)

	cfg := &config.Config{
		HTTPAddr:               coreAddr,
		PublicURL:              "http://" + coreAddr,
		NodeID:                 nodeID,
		DatabaseURL:            testutil.DSN(db),
		RedisURL:               "redis://" + mr.Addr(),
		MasterKey:              bytes.Repeat([]byte{7}, 32),
		BootstrapAdminEmail:    adminEmail,
		BootstrapAdminPassword: adminPass,
		AllowPrivateUpstream:   true,
		Plugins: config.PluginConfig{
			DataDir:            filepath.Join(workDir, "p"),
			RunDir:             filepath.Join(workDir, "r"),
			BuiltinDir:         builtinDir,
			DevMode:            true,
			VerifySignatures:   true,
			OfficialRootKeys:   []string{trustKey},
			EgressAllowPrivate: true,
			MaxPackageBytes:    64 << 20,
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	exited := make(chan struct{})
	var runErr error
	coreLog := &lockedBuffer{}
	n := &codexWireCore{
		t:          t,
		baseURL:    "http://" + coreAddr,
		log:        coreLog,
		cli:        &http.Client{Timeout: 30 * time.Second},
		adminEmail: adminEmail,
		adminPass:  adminPass,
	}
	go func() {
		defer close(exited)
		runErr = runCodexWireCore(ctx, cfg, "0.3.35", slog.New(slog.NewTextHandler(coreLog, nil)), func(b *boot) {
			n.accMu.Lock()
			n.acc = b.acc
			n.accMu.Unlock()
		})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-exited:
		case <-time.After(15 * time.Second):
			t.Errorf("core node %s did not shut down within 15s", nodeID)
		}
	})
	deadline := time.Now().Add(120 * time.Second)
	for {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for core %s /healthz 200 (builtin codex convergence); core log:\n%s", nodeID, coreLog)
		}
		select {
		case <-exited:
			if runErr != nil && strings.Contains(strings.ToLower(runErr.Error()), "address already in use") {
				cancel()
				return nil, true
			}
			t.Fatalf("core %s exited early: %v; core log:\n%s", nodeID, runErr, coreLog)
		default:
		}
		resp, err := n.cli.Get(n.baseURL + "/healthz")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return n, false
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
}

type codexWireAPI struct {
	n     *codexWireCore
	token string
}

func (n *codexWireCore) admin() *codexWireAPI { return &codexWireAPI{n: n} }

func (a *codexWireAPI) login() int64 {
	a.n.t.Helper()
	data := a.mustOK(http.MethodPost, "/auth/login", map[string]any{"email": a.n.adminEmail, "password": a.n.adminPass})
	a.token = data.Get("access_token").String()
	return data.Get("user.id").Int()
}

func (a *codexWireAPI) call(method, path string, body any, headers ...string) (int, gjson.Result) {
	t := a.n.t
	t.Helper()
	doOnce := func(proof string) (int, []byte) {
		var rdr io.Reader
		if body != nil {
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			rdr = bytes.NewReader(raw)
		}
		req, err := http.NewRequest(method, a.n.baseURL+"/api/v1"+path, rdr)
		if err != nil {
			t.Fatal(err)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if a.token != "" {
			req.Header.Set("Authorization", "Bearer "+a.token)
		}
		if proof != "" {
			req.Header.Set("X-Verify-Proof", proof)
		}
		for i := 0; i+1 < len(headers); i += 2 {
			req.Header.Set(headers[i], headers[i+1])
		}
		resp, err := a.n.cli.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, out
	}
	status, raw := doOnce("")
	if status == http.StatusForbidden && gjson.GetBytes(raw, "error.code").String() == "verification_required" {
		det := gjson.GetBytes(raw, "error.details")
		vBody, _ := json.Marshal(map[string]string{
			"scope":    det.Get("scope").String(),
			"context":  det.Get("context").String(),
			"method":   "password",
			"password": a.n.adminPass,
		})
		vReq, _ := http.NewRequest(http.MethodPost, a.n.baseURL+"/api/v1/me/verify", bytes.NewReader(vBody))
		vReq.Header.Set("Content-Type", "application/json")
		vReq.Header.Set("Authorization", "Bearer "+a.token)
		vResp, err := a.n.cli.Do(vReq)
		if err != nil {
			t.Fatal(err)
		}
		vRaw, _ := io.ReadAll(vResp.Body)
		_ = vResp.Body.Close()
		if vResp.StatusCode != http.StatusOK {
			t.Fatalf("step-up verify failed: %d %s", vResp.StatusCode, vRaw)
		}
		if fresh := gjson.GetBytes(vRaw, "data.access_token").String(); fresh != "" {
			a.token = fresh
		}
		status, raw = doOnce(gjson.GetBytes(vRaw, "data.proof").String())
	}
	return status, gjson.ParseBytes(raw)
}

func (a *codexWireAPI) mustOK(method, path string, body any, headers ...string) gjson.Result {
	a.n.t.Helper()
	status, res := a.call(method, path, body, headers...)
	if status < 200 || status >= 300 {
		a.n.t.Fatalf("%s %s -> HTTP %d: %s", method, path, status, res.Raw)
	}
	return res.Get("data")
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}
