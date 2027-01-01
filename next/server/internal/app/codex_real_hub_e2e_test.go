package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/klauspost/compress/zstd"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/testutil"
)

type realHubUpstreamHTTP struct {
	Method  string
	Path    string
	Headers http.Header
	Body    []byte
}

type realHubUpstreamWS struct {
	HandshakeHeaders http.Header
	Frames           [][]byte
}

type realHubMockOpenAI struct {
	srv *httptest.Server

	mu       sync.Mutex
	nextMail string
	nextAcct string
	nextPlan string
	tokenSeq int
	cutTurns bool // HTTP turns break off after the first delta
	httpReqs []realHubUpstreamHTTP
	wsConns  []realHubUpstreamWS
}

func newRealHubMockOpenAI(t *testing.T) *realHubMockOpenAI {
	t.Helper()
	m := &realHubMockOpenAI{
		nextMail: "primary@realhub.test",
		nextAcct: "cgpt-real-primary",
		nextPlan: "pro",
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/token", m.handleOAuthToken)
	mux.HandleFunc("/backend-api/codex/responses", m.handleCodexResponses)
	mux.HandleFunc("/backend-api/wham/usage", m.handleWhamUsage)
	mux.HandleFunc("/backend-api/wham/rate-limit-reset-credits", m.handleResetCreditsList)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		body, _ := decodeMaybeZstdBody(r)
		m.recordHTTP(r, body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{}`)
	})
	m.srv = httptest.NewServer(mux)
	t.Cleanup(m.srv.Close)
	return m
}

func (m *realHubMockOpenAI) setNextIdentity(email, chatgptAcctID, plan string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextMail = email
	m.nextAcct = chatgptAcctID
	m.nextPlan = plan
}

func (m *realHubMockOpenAI) recordHTTP(r *http.Request, body []byte) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.httpReqs = append(m.httpReqs, realHubUpstreamHTTP{
		Method:  r.Method,
		Path:    r.URL.Path,
		Headers: r.Header.Clone(),
		Body:    bytes.Clone(body),
	})
	return len(m.httpReqs)
}

// responsesCalls counts the Responses calls received so far: HTTP requests plus WebSocket frames.
func (m *realHubMockOpenAI) responsesCalls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, r := range m.httpReqs {
		if r.Path == "/backend-api/codex/responses" {
			n++
		}
	}
	for _, c := range m.wsConns {
		n += len(c.Frames)
	}
	return n
}

func (m *realHubMockOpenAI) lastResponsesHTTP() (realHubUpstreamHTTP, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := len(m.httpReqs) - 1; i >= 0; i-- {
		if m.httpReqs[i].Path == "/backend-api/codex/responses" {
			return m.httpReqs[i], true
		}
	}
	return realHubUpstreamHTTP{}, false
}

func (m *realHubMockOpenAI) lastResponsesWS() (realHubUpstreamWS, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.wsConns) == 0 {
		return realHubUpstreamWS{}, false
	}
	last := m.wsConns[len(m.wsConns)-1]
	cp := realHubUpstreamWS{
		HandshakeHeaders: last.HandshakeHeaders.Clone(),
		Frames:           make([][]byte, len(last.Frames)),
	}
	for i, f := range last.Frames {
		cp.Frames[i] = bytes.Clone(f)
	}
	return cp, true
}

func (m *realHubMockOpenAI) setCutTurns(cut bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cutTurns = cut
}

func decodeMaybeZstdBody(r *http.Request) ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("Content-Encoding")), "zstd") {
		dec, dErr := zstd.NewReader(bytes.NewReader(raw))
		if dErr != nil {
			return nil, dErr
		}
		defer dec.Close()
		return io.ReadAll(dec)
	}
	return raw, nil
}

func mintRealHubTestJWT(email, acctID, plan, subUntil, jti string, now time.Time) string {
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims := map[string]any{
		"email": email,
		"iat":   now.Unix(),
		"exp":   now.Add(4 * time.Hour).Unix(),
		"jti":   jti,
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id":                acctID,
			"chatgpt_plan_type":                 plan,
			"chatgpt_subscription_active_until": subUntil,
		},
	}
	raw, _ := json.Marshal(claims)
	return hdr + "." + base64.RawURLEncoding.EncodeToString(raw) + ".sig"
}

func (m *realHubMockOpenAI) handleOAuthToken(w http.ResponseWriter, r *http.Request) {
	body, _ := decodeMaybeZstdBody(r)
	m.recordHTTP(r, body)

	m.mu.Lock()
	m.tokenSeq++
	seq := m.tokenSeq
	email := m.nextMail
	acct := m.nextAcct
	plan := m.nextPlan
	m.mu.Unlock()

	now := time.Now().UTC().Truncate(time.Second)
	subUntil := now.Add(30 * 24 * time.Hour).Format(time.RFC3339)
	idTok := mintRealHubTestJWT(email, acct, plan, subUntil, fmt.Sprintf("id_%d", seq), now)
	accessTok := mintRealHubTestJWT(email, acct, plan, subUntil, fmt.Sprintf("at_%d", seq), now)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token":  accessTok,
		"refresh_token": fmt.Sprintf("rt_real_e2e_%d", seq),
		"id_token":      idTok,
		"token_type":    "Bearer",
		"expires_in":    14400,
	})
}

func (m *realHubMockOpenAI) handleWhamUsage(w http.ResponseWriter, r *http.Request) {
	m.recordHTTP(r, nil)
	now := time.Now().Unix()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"plan_type": "pro",
		"rate_limit": map[string]any{
			"allowed":          true,
			"limit_reached":    false,
			"primary_window":   map[string]any{"used_percent": 14.0, "limit_window_seconds": 18000, "reset_at": now + 7200},
			"secondary_window": map[string]any{"used_percent": 25.0, "limit_window_seconds": 604800, "reset_at": now + 172800},
		},
		"credits":                  map[string]any{"has_credits": true, "unlimited": false, "balance": "25.00"},
		"rate_limit_reset_credits": map[string]any{"available_count": 2},
	})
}

func (m *realHubMockOpenAI) handleResetCreditsList(w http.ResponseWriter, r *http.Request) {
	m.recordHTTP(r, nil)
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"available_count":2,"credits":[]}`)
}

func (m *realHubMockOpenAI) handleCodexResponses(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		m.handleCodexResponsesWS(w, r)
		return
	}
	body, err := decodeMaybeZstdBody(r)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	seq := m.recordHTTP(r, body)
	acctID := r.Header.Get("Chatgpt-Account-Id")
	model := gjson.GetBytes(body, "model").String()
	if model == "" {
		model = "gpt-5.4"
	}
	reply := fmt.Sprintf("real-openai-http-%s-%d", acctID, seq)
	respID := fmt.Sprintf("resp_real_http_%04d", seq)

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Add("Set-Cookie", fmt.Sprintf("__cf_bm=real_e2e_%s; Path=/", acctID))
	w.Header().Set("X-Codex-Turn-State", fmt.Sprintf("ts-real-%s-%04d", acctID, seq))
	w.Header().Set("X-Codex-Primary-Used-Percent", "16.5")
	w.Header().Set("X-Codex-Primary-Window-Minutes", "300")
	w.Header().Set("X-Codex-Primary-Reset-At", strconv.FormatInt(time.Now().Add(2*time.Hour).Unix(), 10))
	w.WriteHeader(http.StatusOK)

	createdEv := fmt.Sprintf(`{"type":"response.created","response":{"id":%q,"object":"response","status":"in_progress","model":%q}}`, respID, model)
	deltaEv := fmt.Sprintf(`{"type":"response.output_text.delta","item_id":"msg_real_1","output_index":0,"content_index":0,"delta":%q}`, reply)
	completedEv := fmt.Sprintf(`{"type":"response.completed","response":{"id":%q,"object":"response","status":"completed","model":%q,"output":[{"type":"message","id":"msg_real_1","status":"completed","role":"assistant","content":[{"type":"output_text","text":%q,"annotations":[]}]}],"usage":{"input_tokens":18,"input_tokens_details":{"cached_tokens":0},"output_tokens":7,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":25}}}`, respID, model, reply)
	_, _ = fmt.Fprintf(w, "event: response.created\ndata: %s\n\nevent: response.output_text.delta\ndata: %s\n\n", createdEv, deltaEv)
	m.mu.Lock()
	cut := m.cutTurns
	m.mu.Unlock()
	if cut {
		_ = http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler)
	}
	_, _ = fmt.Fprintf(w, "event: response.completed\ndata: %s\n\n", completedEv)
}

func (m *realHubMockOpenAI) handleCodexResponsesWS(w http.ResponseWriter, r *http.Request) {
	hdrSnap := r.Header.Clone()
	acctID := r.Header.Get("Chatgpt-Account-Id")
	w.Header().Set("X-Codex-Turn-State", "ts-real-ws-"+acctID)
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		CompressionMode:    websocket.CompressionDisabled,
		InsecureSkipVerify: true,
	})
	if err != nil {
		return
	}
	conn.SetReadLimit(32 << 20)
	defer conn.Close(websocket.StatusNormalClosure, "")

	m.mu.Lock()
	m.wsConns = append(m.wsConns, realHubUpstreamWS{HandshakeHeaders: hdrSnap})
	slot := len(m.wsConns) - 1
	m.mu.Unlock()

	ctx := r.Context()
	for turnIdx := 1; ; turnIdx++ {
		typ, frame, rErr := conn.Read(ctx)
		if rErr != nil {
			return
		}
		if typ != websocket.MessageText {
			continue
		}
		m.mu.Lock()
		m.wsConns[slot].Frames = append(m.wsConns[slot].Frames, bytes.Clone(frame))
		m.mu.Unlock()

		model := gjson.GetBytes(frame, "model").String()
		if model == "" {
			model = "gpt-5.4"
		}
		reply := fmt.Sprintf("real-openai-ws-%s-%d", acctID, turnIdx)
		respID := fmt.Sprintf("resp_real_ws_%d", turnIdx)
		events := []string{
			fmt.Sprintf(`{"type":"response.created","response":{"id":%q,"object":"response","status":"in_progress","model":%q}}`, respID, model),
			fmt.Sprintf(`{"type":"response.output_text.delta","item_id":"msg_rws_1","output_index":0,"content_index":0,"delta":%q}`, reply),
			fmt.Sprintf(`{"type":"response.completed","response":{"id":%q,"object":"response","status":"completed","model":%q,"output":[{"type":"message","id":"msg_rws_1","status":"completed","role":"assistant","content":[{"type":"output_text","text":%q,"annotations":[]}]}],"usage":{"input_tokens":14,"output_tokens":6,"total_tokens":20}}}`, respID, model, reply),
		}
		for _, ev := range events {
			if wErr := conn.Write(ctx, websocket.MessageText, []byte(ev)); wErr != nil {
				return
			}
		}
	}
}

type realCodexHubHandle struct {
	baseURL  string
	adminKey string
	log      *lockedBuffer
}

// buildCodexHubPackage compiles one main package of the codex-hub module into a temporary directory.
func buildCodexHubPackage(t *testing.T, hubDir, pkg string) string {
	t.Helper()
	binPath := filepath.Join(t.TempDir(), filepath.Base(pkg))
	if goruntime.GOOS == "windows" {
		binPath += ".exe"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "build", "-o", binPath, pkg)
	cmd.Dir = hubDir
	cmd.Env = append(os.Environ(), "GOWORK=off", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build %s failed: %v\n%s", pkg, err, out)
	}
	return binPath
}

// embeddedCodexHubBin names a codex-hub built with -tags embedcli, which runs the real Rust sub2api-codex-cli.
func embeddedCodexHubBin() string { return os.Getenv("CODEX_E2E_EMBEDDED_HUB_BIN") }

func startRealCodexHubSubprocess(t *testing.T, pgDSN, redisAddr, mockOpenAIURL string) *realCodexHubHandle {
	t.Helper()
	_, thisFile, _, _ := goruntime.Caller(0)
	hubDir := filepath.Clean(filepath.Join(filepath.Dir(thisFile), "..", "..", "..", "hubs", "codex"))

	// The hub always supervises a helper process. Without a helper named the hub runs the one embedded in it.
	// By default fakecli stands in for the Rust sub2api-codex-cli, so the real exec, ready banner, Unix socket and
	// bridge protocol run without a Rust toolchain.
	binPath, helperBin := embeddedCodexHubBin(), ""
	if binPath == "" {
		binPath = buildCodexHubPackage(t, hubDir, "./cmd/codex-hub")
		helperBin = buildCodexHubPackage(t, hubDir, "./internal/bridge/bridgetest/fakecli")
	}
	stateDir, err := os.MkdirTemp("", "ch-") // short: it holds a Unix socket
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(stateDir) })

	var schemaRand [4]byte
	_, _ = rand.Read(schemaRand[:])
	hubSchema := "codex_hub_e2e_" + hex.EncodeToString(schemaRand[:])
	const adminKey = "cxh_adm_real_e2e_bootstrap_0123456789abcdef0123456789abcdef"

	for attempt := range 4 {
		hubAddr := pickCodexWireAddr(t)
		baseURL := "http://" + hubAddr
		hubLog := &lockedBuffer{}

		procCtx, cancelProc := context.WithCancel(context.Background())
		cmd := exec.CommandContext(procCtx, binPath)
		cmd.Dir = hubDir
		cmd.Stdout = hubLog
		cmd.Stderr = hubLog
		cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
		cmd.WaitDelay = 15 * time.Second // then it is killed
		cmd.Env = append(os.Environ(),
			"CODEX_HUB_LISTEN="+hubAddr,
			"DATABASE_URL="+pgDSN,
			"CODEX_HUB_SCHEMA="+hubSchema,
			"REDIS_URL=redis://"+redisAddr,
			"CODEX_HUB_REDIS_DB=1",
			"CODEX_HUB_MASTER_KEY=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			"CODEX_HUB_ADMIN_USERNAME=admin",
			"CODEX_HUB_ADMIN_PASSWORD=CodexHub-Real-E2E-Admin-123!",
			"CODEX_HUB_BOOTSTRAP_ADMIN_API_KEY="+adminKey,
			"CODEX_HUB_ALLOW_PRIVATE=true",
			"CODEX_HUB_ALLOW_PRIVATE_PROXY=true",
			"CODEX_HUB_CLI_BIN="+helperBin,
			"CODEX_HUB_STATE_DIR="+stateDir,
			"CODEX_HUB_AUTH_BASE_URL="+mockOpenAIURL,
			"CODEX_HUB_CHATGPT_BASE_URL="+mockOpenAIURL,
		)
		if err := cmd.Start(); err != nil {
			cancelProc()
			t.Fatalf("start codex-hub subprocess: %v", err)
		}
		exited := make(chan error, 1)
		go func() { exited <- cmd.Wait() }()

		cli := &http.Client{Timeout: 5 * time.Second}
		deadline := time.Now().Add(45 * time.Second)
		bindBusy := false
		ready := false
		for time.Now().Before(deadline) {
			select {
			case waitErr := <-exited:
				cancelProc()
				if strings.Contains(strings.ToLower(hubLog.String()), "address already in use") && attempt < 3 {
					bindBusy = true
					break
				}
				t.Fatalf("codex-hub exited before /healthz ready: %v\nlog:\n%s", waitErr, hubLog)
			default:
			}
			if bindBusy {
				break
			}
			resp, err := cli.Get(baseURL + "/healthz")
			if err == nil {
				health, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					if !gjson.GetBytes(health, "bridge_healthy").Bool() {
						t.Errorf("codex-hub is ready without its helper: %s", health)
					}
					ready = true
					break
				}
			}
			time.Sleep(40 * time.Millisecond)
		}
		if bindBusy {
			continue
		}
		if !ready {
			cancelProc()
			<-exited
			t.Fatalf("timed out waiting for real codex-hub /healthz; log:\n%s", hubLog)
		}

		t.Cleanup(func() {
			cancelProc()
			select {
			case <-exited:
			case <-time.After(20 * time.Second):
				t.Errorf("codex-hub subprocess did not exit within 20s")
			}
			if t.Failed() {
				t.Logf("codex-hub log:\n%s", hubLog)
			}
		})
		return &realCodexHubHandle{
			baseURL:  baseURL,
			adminKey: adminKey,
			log:      hubLog,
		}
	}
	t.Fatal("exhausted retries starting real codex-hub subprocess")
	return nil
}

// TestCodexRealHubZeroMiddleMockE2E runs a true 4-process end-to-end pipeline
// (sup2api Core -> thin codex 0.9.0 gRPC plugin -> real compiled codex-hub binary
// -> Mock OpenAI) backed by real PostgreSQL 16 and Valkey/miniredis with zero
// mocks in the middle.
func TestCodexRealHubZeroMiddleMockE2E(t *testing.T) {
	db := testutil.DB(t)
	mr := miniredis.RunT(t)
	mockOpenAI := newRealHubMockOpenAI(t)
	realHub := startRealCodexHubSubprocess(t, testutil.DSN(db), mr.Addr(), mockOpenAI.srv.URL)

	builtinDir, trustKey := codexWireBuiltin(t)
	const (
		adminEmail = "admin@codex-real-hub-e2e.test"
		adminPass  = "Codex-Real-Hub-E2E-Pass-123!"
	)
	node := startCodexWireCore(t, db, mr, builtinDir, trustKey, "codex-real-e2e-1", adminEmail, adminPass)
	api := node.admin()
	adminID := api.login()

	// Configure thin codex 0.9.0 plugin to talk to the live codex-hub subprocess and verify /p/codex/hub/test.
	// Use autoResetDays=3.5 (!= default 3.0) so configureCodexPluginSettings waits for async Configure convergence.
	configureCodexPluginSettings(t, []*codexWireAPI{api}, realHub.baseURL, realHub.adminKey, 3.5)
	hubProbe := api.mustOK(http.MethodPost, "/p/codex/hub/test", map[string]any{})
	if !hubProbe.Get("health_ok").Bool() || !hubProbe.Get("auth_ok").Bool() {
		t.Fatalf("POST /p/codex/hub/test against real codex-hub failed: %s", hubProbe.Raw)
	}

	// 1. Bind primary & backup GPT accounts through sup2api -> codex 0.9.0 -> real codex-hub OAuth -> Mock OpenAI.
	bindViaOAuth := func(email, chatgptAcctID, plan, code string) (accountKey string, remoteID int64) {
		t.Helper()
		mockOpenAI.setNextIdentity(email, chatgptAcctID, plan)
		started := api.mustOK(http.MethodPost, "/p/codex/auth/codex/start", map[string]any{
			"name": email,
		})
		sessID := started.Get("session_id").String()
		authURL, err := url.Parse(started.Get("authorize_url").String())
		if err != nil {
			t.Fatalf("parse authorize_url: %v", err)
		}
		state := authURL.Query().Get("state")
		if sessID == "" || state == "" {
			t.Fatalf("missing session_id or state in start response: %s", started.Raw)
		}
		cbURL := fmt.Sprintf("http://localhost:1455/auth/callback?code=%s&state=%s", url.QueryEscape(code), url.QueryEscape(state))
		exchanged := api.mustOK(http.MethodPost, "/p/codex/auth/codex/exchange", map[string]any{
			"session_id":   sessID,
			"callback_url": cbURL,
		})
		ak := exchanged.Get("credentials.account_api_key").String()
		rid := exchanged.Get("credentials.remote_account_id").Int()
		if !strings.HasPrefix(ak, "cxh_ak_") || rid <= 0 {
			t.Fatalf("expected real cxh_ak_ key and remote_account_id > 0, got %s", exchanged.Raw)
		}
		return ak, rid
	}

	akPrimary, remotePrimaryID := bindViaOAuth("primary@realhub.test", "cgpt-real-primary", "pro", "oauth_code_primary")
	akBackup, remoteBackupID := bindViaOAuth("backup@realhub.test", "cgpt-real-backup", "plus", "oauth_code_backup")
	_ = remoteBackupID

	verified := api.mustOK(http.MethodPost, "/p/codex/auth/key/verify", map[string]any{
		"account_api_key": akPrimary,
	})
	if verified.Get("credentials.email").String() != "primary@realhub.test" ||
		verified.Get("credentials.plan_type").String() != "pro" ||
		verified.Get("credentials.remote_account_id").Int() != remotePrimaryID {
		t.Fatalf("/p/codex/auth/key/verify against real codex-hub mismatch: %s", verified.Raw)
	}

	groupID := api.mustOK(http.MethodPost, "/groups", map[string]any{
		"name": "codex-real-e2e-grp", "description": "real 4-process e2e", "visibility": "public", "rate_multiplier": "1", "model_allowlist": []string{},
	}).Get("id").Int()

	// Store ONLY cxh_ak_... on sup2api shadow accounts so /subscription/summary exercises batch SHA-256 by_key lookup!
	acctPrimaryID := api.mustOK(http.MethodPost, "/accounts", map[string]any{
		"name": "real-primary-shadow", "plugin_key": "codex", "type": "codex_oauth",
		"group_ids": []int64{groupID}, "priority": 10, "max_concurrency": 10, "schedulable": true,
		"extra_protocols": codexWireExtraProtocols,
		"credentials":     map[string]any{"account_api_key": akPrimary},
	}).Get("id").Int()

	acctBackupID := api.mustOK(http.MethodPost, "/accounts", map[string]any{
		"name": "real-backup-shadow", "plugin_key": "codex", "type": "codex_oauth",
		"group_ids": []int64{groupID}, "priority": 1, "max_concurrency": 10, "schedulable": true,
		"extra_protocols": codexWireExtraProtocols,
		"credentials":     map[string]any{"account_api_key": akBackup},
	}).Get("id").Int()

	subSum := api.mustOK(http.MethodPost, "/p/codex/subscription/summary", map[string]any{
		"account_ids": []int64{acctPrimaryID, acctBackupID},
	})
	gotPlanPrimary := subSum.Get(fmt.Sprintf("accounts.%d.plan", acctPrimaryID)).String()
	gotPlanBackup := subSum.Get(fmt.Sprintf("accounts.%d.plan", acctBackupID)).String()
	if gotPlanPrimary != "pro" || gotPlanBackup != "plus" {
		sumHash := sha256.Sum256([]byte(akPrimary))
		t.Fatalf("batch /subscription/summary by_key SHA-256 lookup mismatch (hash=%s): primary=%q backup=%q raw=%s",
			hex.EncodeToString(sumHash[:]), gotPlanPrimary, gotPlanBackup, subSum.Raw)
	}

	api.mustOK(http.MethodPost, "/prices", map[string]any{
		"model": "gpt-6-sol", "mode": "expression", "expression": "p*2 + c*10", "note": "real hub e2e",
	})
	api.mustOK(http.MethodPost, fmt.Sprintf("/users/%d/balance/adjust", adminID), map[string]any{
		"amount": "100", "credit": true, "note": "seed",
	}, "Idempotency-Key", "codex-real-hub-e2e-seed")
	gwKey := api.mustOK(http.MethodPost, "/me/api-keys", map[string]any{
		"name": "codex-real-e2e-key", "group_id": groupID,
	}).Get("key").String()

	gwPost := func(path string, payload map[string]any) (int, http.Header, []byte) {
		t.Helper()
		raw, _ := json.Marshal(payload)
		req, _ := http.NewRequest(http.MethodPost, node.baseURL+path, bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+gwKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := node.cli.Do(req)
		if err != nil {
			t.Fatalf("gateway POST %s: %v", path, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header.Clone(), b
	}

	// 2. Bare /v1/chat/completions (stream: false) -> sup2api converter -> codex 0.9.0 -> real codex-hub -> Mock OpenAI.
	ccCode, _, ccBody := gwPost("/v1/chat/completions", map[string]any{
		"model":  "gpt-6-sol",
		"stream": false,
		"messages": []map[string]any{
			{"role": "user", "content": "hello real 4-process pipeline"},
		},
	})
	if ccCode != http.StatusOK || gjson.GetBytes(ccBody, "object").String() != "chat.completion" ||
		!strings.Contains(gjson.GetBytes(ccBody, "choices.0.message.content").String(), "real-openai-http-cgpt-real-primary-") {
		t.Fatalf("/v1/chat/completions 4-process pipeline failed: HTTP %d %s\nhub log:\n%s", ccCode, ccBody, realHub.log)
	}
	upHTTP, ok := mockOpenAI.lastResponsesHTTP()
	if !ok {
		t.Fatal("Mock OpenAI did not record POST /backend-api/codex/responses")
	}
	upDoc := gjson.ParseBytes(upHTTP.Body)
	if !upDoc.Get("stream").Bool() || upDoc.Get("store").Bool() {
		t.Fatalf("expected 0.180.0 stream=true & store=false on upstream body, got %s", upHTTP.Body)
	}
	if upDoc.Get("prompt_cache_key").String() == "" ||
		upDoc.Get("client_metadata.x-codex-window-id").String() == "" ||
		upDoc.Get("client_metadata.x-codex-turn-metadata").String() == "" ||
		upHTTP.Headers.Get("X-Codex-Turn-Metadata") == "" ||
		upHTTP.Headers.Get("X-Codex-Window-Id") == "" {
		t.Fatalf("missing 0.180.0 disguise fields on upstream HTTP call: headers=%v body=%s", upHTTP.Headers, upHTTP.Body)
	}

	// 3. Native WebSocket /v1/responses (service_tier: "fast", reasoning: {"effort": "high"}) ->
	//    X-Codex-Hub-WS-Init pre-101 handshake -> real codex-hub -> Mock OpenAI WS.
	wsCompleted := runResponsesWSTurn(t, node.baseURL, gwKey, map[string]any{
		"type":         "response.create",
		"model":        "gpt-6-sol",
		"service_tier": "fast",
		"reasoning":    map[string]any{"effort": "high"},
		"input": []map[string]any{
			{"type": "message", "role": "user", "content": []map[string]any{{"type": "input_text", "text": "verify ws pre-101 lineage"}}},
		},
	})
	if !strings.Contains(wsCompleted, "real-openai-ws-cgpt-real-primary-1") {
		t.Fatalf("unexpected WS response.completed payload: %s", wsCompleted)
	}
	upWS, ok := mockOpenAI.lastResponsesWS()
	if !ok || len(upWS.Frames) == 0 {
		t.Fatalf("Mock OpenAI did not record WS connection/frame: ok=%v conns=%+v", ok, upWS)
	}
	hsHdr := upWS.HandshakeHeaders
	hsThreadID := hsHdr.Get("Thread-Id")
	hsWindowID := hsHdr.Get("X-Codex-Window-Id")
	hsTurnMeta := gjson.Parse(hsHdr.Get("X-Codex-Turn-Metadata"))
	hsTurnID := hsTurnMeta.Get("turn_id").String()
	hsRoutingHint := hsHdr.Get("X-Codex-Routing-Hint")

	f1Doc := gjson.ParseBytes(upWS.Frames[0])
	f1TurnMeta := gjson.Parse(f1Doc.Get("client_metadata.x-codex-turn-metadata").String())
	if hsThreadID == "" || hsTurnID == "" || hsWindowID == "" {
		t.Fatalf("101 handshake missing thread/turn/window headers: %v", hsHdr)
	}
	if f1Doc.Get("client_metadata.thread_id").String() != hsThreadID ||
		f1Doc.Get("client_metadata.turn_id").String() != hsTurnID ||
		f1TurnMeta.Get("turn_id").String() != hsTurnID ||
		f1Doc.Get("client_metadata.x-codex-window-id").String() != hsWindowID {
		t.Fatalf("101 handshake and Frame #1 lineage drifted: hs(thread=%s turn=%s win=%s) vs frame1=%s",
			hsThreadID, hsTurnID, hsWindowID, f1Doc.Get("client_metadata").Raw)
	}
	if hsTurnMeta.Get("reasoning_effort").String() != "high" || f1TurnMeta.Get("reasoning_effort").String() != "high" {
		t.Errorf("expected reasoning_effort=high on both 101 handshake (%s) and Frame #1 (%s)",
			hsTurnMeta.Raw, f1TurnMeta.Raw)
	}
	// codex-rs 0.180.0 canonicalizes client service_tier="fast" to "priority" (model=gpt-6-sol;tier=priority).
	if !strings.Contains(hsRoutingHint, ";tier=priority") && !strings.Contains(hsRoutingHint, ";tier=fast") {
		t.Errorf("expected x-codex-routing-hint to carry fast/priority tier suffix, got %q", hsRoutingHint)
	}

	// 4. Delete primary account in codex-hub -> send /v1/responses -> codex-hub returns 404 account_not_found ->
	//    sup2api seamlessly fails over to backup account (200 OK to user) and auto-disables dead shadow account!
	delReq, err := http.NewRequest(http.MethodDelete, fmt.Sprintf("%s/api/v1/accounts/%d", realHub.baseURL, remotePrimaryID), nil)
	if err != nil {
		t.Fatal(err)
	}
	delReq.Header.Set("Authorization", "Bearer "+realHub.adminKey)
	delResp, err := node.cli.Do(delReq)
	if err != nil {
		t.Fatalf("DELETE account on real codex-hub: %v", err)
	}
	delRaw, _ := io.ReadAll(delResp.Body)
	_ = delResp.Body.Close()
	if delResp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE /api/v1/accounts/%d -> HTTP %d: %s", remotePrimaryID, delResp.StatusCode, delRaw)
	}

	// Confirm codex-hub directly rejects deleted account's cxh_ak_ key with 401 invalid_api_key
	// (cascade-deleted api_keys + evicted key cache) or 404 account_not_found, and admin key + X-Codex-Hub-Account-Id returns 404 account_not_found.
	probeDelReq, _ := http.NewRequest(http.MethodPost, realHub.baseURL+"/v1/responses", strings.NewReader(`{"model":"gpt-6-sol","input":"ping"}`))
	probeDelReq.Header.Set("Authorization", "Bearer "+akPrimary)
	probeDelReq.Header.Set("Content-Type", "application/json")
	probeDelResp, err := node.cli.Do(probeDelReq)
	if err != nil {
		t.Fatalf("probe deleted key on codex-hub: %v", err)
	}
	probeDelBody, _ := io.ReadAll(probeDelResp.Body)
	_ = probeDelResp.Body.Close()
	delErrCode := gjson.GetBytes(probeDelBody, "error.code").String()
	validDeletedKeyRejection := (probeDelResp.StatusCode == http.StatusUnauthorized && delErrCode == "invalid_api_key") ||
		(probeDelResp.StatusCode == http.StatusNotFound && delErrCode == "account_not_found")
	if !validDeletedKeyRejection {
		t.Fatalf("expected codex-hub 401 invalid_api_key or 404 account_not_found for deleted key, got HTTP %d: %s", probeDelResp.StatusCode, probeDelBody)
	}

	probeAdmDelReq, _ := http.NewRequest(http.MethodPost, realHub.baseURL+"/v1/responses", strings.NewReader(`{"model":"gpt-6-sol","input":"ping"}`))
	probeAdmDelReq.Header.Set("Authorization", "Bearer "+realHub.adminKey)
	probeAdmDelReq.Header.Set("X-Codex-Hub-Account-Id", strconv.FormatInt(remotePrimaryID, 10))
	probeAdmDelReq.Header.Set("Content-Type", "application/json")
	probeAdmDelResp, err := node.cli.Do(probeAdmDelReq)
	if err != nil {
		t.Fatalf("probe deleted account id via admin key on codex-hub: %v", err)
	}
	probeAdmDelBody, _ := io.ReadAll(probeAdmDelResp.Body)
	_ = probeAdmDelResp.Body.Close()
	if probeAdmDelResp.StatusCode != http.StatusNotFound || gjson.GetBytes(probeAdmDelBody, "error.code").String() != "account_not_found" {
		t.Fatalf("expected codex-hub 404 account_not_found for deleted X-Codex-Hub-Account-Id, got HTTP %d: %s", probeAdmDelResp.StatusCode, probeAdmDelBody)
	}

	foCode, _, foBody := gwPost("/v1/responses", map[string]any{
		"model":  "gpt-6-sol",
		"input":  "seamless failover after hub deletion",
		"stream": false,
	})
	if foCode != http.StatusOK || !strings.Contains(gjson.GetBytes(foBody, "output.0.content.0.text").String(), "real-openai-http-cgpt-real-backup-") {
		t.Fatalf("expected seamless 200 failover to backup account on 404 account_not_found, got HTTP %d: %s", foCode, foBody)
	}

	deadShadow := api.mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d", acctPrimaryID), nil)
	if deadShadow.Get("status").String() != "auto_disabled" {
		t.Fatalf("expected deleted primary shadow account to be auto_disabled, got %s", deadShadow.Raw)
	}
	healthyBackup := api.mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d", acctBackupID), nil)
	if healthyBackup.Get("status").String() != "active" {
		t.Fatalf("expected backup shadow account to stay active, got %s", healthyBackup.Raw)
	}
}

type realHubTrackingProxy struct {
	srv  *httptest.Server
	port int

	mu      sync.Mutex
	targets []string
}

func newRealHubTrackingProxy(t *testing.T) *realHubTrackingProxy {
	t.Helper()
	tr := &http.Transport{
		DisableCompression: true,
		MaxIdleConns:       64,
		IdleConnTimeout:    30 * time.Second,
	}
	p := &realHubTrackingProxy{}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHost := r.URL.Host
		if targetHost == "" {
			targetHost = r.Host
		}
		p.mu.Lock()
		p.targets = append(p.targets, targetHost)
		p.mu.Unlock()

		if r.Method == http.MethodConnect {
			upConn, err := net.DialTimeout("tcp", targetHost, 5*time.Second)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			hj, ok := w.(http.Hijacker)
			if !ok {
				_ = upConn.Close()
				http.Error(w, "hijack unsupported", http.StatusInternalServerError)
				return
			}
			cliConn, buf, err := hj.Hijack()
			if err != nil {
				_ = upConn.Close()
				return
			}
			_, _ = cliConn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
			if n := buf.Reader.Buffered(); n > 0 {
				peeked, _ := buf.Peek(n)
				_, _ = upConn.Write(peeked)
			}
			pipeProxyConns(cliConn, upConn)
			return
		}

		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			upConn, err := net.DialTimeout("tcp", targetHost, 5*time.Second)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			hj, ok := w.(http.Hijacker)
			if !ok {
				_ = upConn.Close()
				http.Error(w, "hijack unsupported", http.StatusInternalServerError)
				return
			}
			cliConn, buf, err := hj.Hijack()
			if err != nil {
				_ = upConn.Close()
				return
			}
			outReq := r.Clone(r.Context())
			outReq.URL.Scheme = ""
			outReq.URL.Host = ""
			outReq.RequestURI = ""
			outReq.Host = targetHost
			if err := outReq.Write(upConn); err != nil {
				_ = cliConn.Close()
				_ = upConn.Close()
				return
			}
			if n := buf.Reader.Buffered(); n > 0 {
				peeked, _ := buf.Peek(n)
				_, _ = upConn.Write(peeked)
			}
			pipeProxyConns(cliConn, upConn)
			return
		}

		outReq := r.Clone(r.Context())
		outReq.RequestURI = ""
		if outReq.URL.Scheme == "" {
			outReq.URL.Scheme = "http"
		}
		if outReq.URL.Host == "" {
			outReq.URL.Host = targetHost
		}
		outReq.Host = targetHost
		resp, err := tr.RoundTrip(outReq)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		for k, vv := range resp.Header {
			for _, v := range vv {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		flusher, _ := w.(http.Flusher)
		chunk := make([]byte, 8192)
		for {
			n, rErr := resp.Body.Read(chunk)
			if n > 0 {
				_, _ = w.Write(chunk[:n])
				if flusher != nil {
					flusher.Flush()
				}
			}
			if rErr != nil {
				break
			}
		}
	}))
	u, err := url.Parse(p.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	_, portStr, err := net.SplitHostPort(u.Host)
	if err != nil {
		t.Fatal(err)
	}
	p.port, _ = strconv.Atoi(portStr)
	t.Cleanup(func() {
		p.srv.Close()
		tr.CloseIdleConnections()
	})
	return p
}

func pipeProxyConns(a, b net.Conn) {
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(b, a)
		_ = b.Close()
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(a, b)
		_ = a.Close()
	}()
	wg.Wait()
}

func (p *realHubTrackingProxy) countHost(hostPort string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, tgt := range p.targets {
		if strings.EqualFold(tgt, hostPort) {
			n++
		}
	}
	return n
}

func runResponsesWSTurnWithHeaders(t *testing.T, coreBaseURL, gatewayAPIKey string, extra http.Header, payload map[string]any) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(coreBaseURL, "http") + "/v1/responses"
	hdr := http.Header{"Authorization": {"Bearer " + gatewayAPIKey}}
	for k, vv := range extra {
		for _, v := range vv {
			hdr.Add(k, v)
		}
	}
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: hdr})
	if err != nil {
		t.Fatalf("dial WS %s: %v", wsURL, err)
	}
	defer conn.CloseNow()

	raw, _ := json.Marshal(payload)
	if err := conn.Write(ctx, websocket.MessageText, raw); err != nil {
		t.Fatalf("write WS response.create: %v", err)
	}
	var out string
	for {
		_, msg, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("read WS until response.completed: %v", err)
		}
		if gjson.GetBytes(msg, "type").String() == "response.completed" {
			out = string(msg)
			break
		}
	}
	_ = conn.Close(websocket.StatusNormalClosure, "ok")
	return out
}

// TestCodexRealHubTwoNodeConvergenceAndLifecycleSyncE2E boots two real sup2api
// nodes sharing PostgreSQL, Valkey, and one real compiled codex-hub subprocess.
// It verifies:
//  1. Configure pushes full 0.8.15 global settings to codex-hub (/api/v1/settings)
//     and GET /p/codex/agent/default resolves current settings across nodes;
//  2. A sup2api account with proxy_id != NULL connects directly from sup2api -> codex-hub
//     (0 codex-hub requests routed through the account proxy) while OnEvents syncs
//     proxy_url, name, client identity, auto_reset_mode, and deletion to codex-hub. The
//     account status stays in sup2api: a disabled account gets no client traffic, but an
//     operator can still test its models through codex-hub;
//  3. Multi-turn HTTP requests alternating across Node 1 and Node 2 converge onto the exact same
//     session-id, x-codex-window-id, Cookie, and x-codex-turn-state; a native WebSocket turn on
//     Node 2 keeps the Cookie and names one session of its own in its handshake and first frame.
func TestCodexRealHubTwoNodeConvergenceAndLifecycleSyncE2E(t *testing.T) {
	db := testutil.DB(t)
	mr := miniredis.RunT(t)
	mockOpenAI := newRealHubMockOpenAI(t)
	trackingProxy := newRealHubTrackingProxy(t)
	realHub := startRealCodexHubSubprocess(t, testutil.DSN(db), mr.Addr(), mockOpenAI.srv.URL)

	builtinDir, trustKey := codexWireBuiltin(t)
	const (
		adminEmail = "admin@codex-real-2node-e2e.test"
		adminPass  = "Codex-Real-2Node-E2E-Pass-123!"
	)
	node1 := startCodexWireCore(t, db, mr, builtinDir, trustKey, "codex-real-2node-1", adminEmail, adminPass)
	node2 := startCodexWireCore(t, db, mr, builtinDir, trustKey, "codex-real-2node-2", adminEmail, adminPass)
	api1 := node1.admin()
	adminID := api1.login()
	api2 := node2.admin()
	_ = api2.login()

	hubGet := func(path string) (int, gjson.Result) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, realHub.baseURL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+realHub.adminKey)
		resp, err := node1.cli.Do(req)
		if err != nil {
			t.Fatalf("GET realHub %s: %v", path, err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, gjson.ParseBytes(raw)
	}

	// 1. Configure full 0.8.15 global settings on Node 1 -> verify Node 2 convergence,
	//    GET /p/codex/agent/default parity, and automatic push to real codex-hub /api/v1/settings!
	customUA := "codex-tui/0.180.0 (Ubuntu 24.04; x86_64) xterm-256color (codex-tui; 0.180.0)"
	api1.mustOK(http.MethodPut, "/plugins/codex/settings", map[string]any{
		"values": map[string]any{
			"hub_base_url":              realHub.baseURL,
			"hub_api_key":               realHub.adminKey,
			"user_agent":                customUA,
			"originator":                "codex-tui",
			"session_pool_size":         12,
			"session_ttl_minutes":       90,
			"turn_pool_size":            16,
			"turn_ttl_minutes":          45,
			"native_websocket_enabled":  true,
			"ws_max_connections":        32,
			"telemetry_enabled":         true,
			"encrypted_rectify_enabled": true,
			"auto_reset_enabled":        true,
			"auto_reset_threshold_dir":  "lte",
			"auto_reset_days":           2.5,
			"auto_credits_enabled":      true,
		},
	})
	deadline := time.Now().Add(15 * time.Second)
	for _, adm := range []*codexWireAPI{api1, api2} {
		for {
			stDef, resDef := adm.call(http.MethodGet, "/p/codex/automation/defaults", nil)
			stAg, resAg := adm.call(http.MethodGet, "/p/codex/agent/default", nil)
			if stDef == http.StatusOK && resDef.Get("data.auto_reset_days").Float() == 2.5 &&
				stAg == http.StatusOK && resAg.Get("data.originator").String() == "codex-tui" &&
				resAg.Get("data.user_agent").String() == customUA {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for 2-node settings & /agent/default convergence (def=%s ag=%s)", resDef.Raw, resAg.Raw)
			}
			time.Sleep(30 * time.Millisecond)
		}
	}
	for {
		stHubSet, hubSet := hubGet("/api/v1/settings")
		if stHubSet == http.StatusOK &&
			hubSet.Get("data.session_pool_size").Int() == 12 &&
			hubSet.Get("data.session_ttl_minutes").Int() == 90 &&
			hubSet.Get("data.turn_pool_size").Int() == 16 &&
			hubSet.Get("data.turn_ttl_minutes").Int() == 45 &&
			hubSet.Get("data.ws_max_connections").Int() == 32 &&
			hubSet.Get("data.default_originator").String() == "codex-tui" &&
			hubSet.Get("data.auto_reset_enabled").Bool() &&
			hubSet.Get("data.auto_reset_threshold_dir").String() == "lte" &&
			hubSet.Get("data.auto_reset_days").Float() == 2.5 &&
			hubSet.Get("data.auto_credits_enabled").Bool() {
			break
		}
		if time.Now().After(deadline) {
			_, lastHubSet := hubGet("/api/v1/settings")
			t.Fatalf("real codex-hub /api/v1/settings did not receive pushed settings: %s", lastHubSet.Raw)
		}
		time.Sleep(30 * time.Millisecond)
	}

	// 2. Create proxy row in sup2api, bind GPT account via OAuth, and create codex_oauth account
	//    with proxy_id != NULL + automation overrides -> verify OnEvents syncs to codex-hub!
	proxyID := api1.mustOK(http.MethodPost, "/proxies", map[string]any{
		"name":     "real-hub-upstream-proxy",
		"protocol": "http",
		"host":     "127.0.0.1",
		"port":     trackingProxy.port,
	}).Get("id").Int()

	mockOpenAI.setNextIdentity("twonode@realhub.test", "cgpt-real-2node", "pro")
	started := api1.mustOK(http.MethodPost, "/p/codex/auth/codex/start", map[string]any{
		"name": "twonode@realhub.test",
	})
	authURL, err := url.Parse(started.Get("authorize_url").String())
	if err != nil {
		t.Fatal(err)
	}
	cbURL := fmt.Sprintf("http://localhost:1455/auth/callback?code=oauth_2node&state=%s", url.QueryEscape(authURL.Query().Get("state")))
	exchanged := api1.mustOK(http.MethodPost, "/p/codex/auth/codex/exchange", map[string]any{
		"session_id":   started.Get("session_id").String(),
		"callback_url": cbURL,
	})
	ak := exchanged.Get("credentials.account_api_key").String()
	remoteID := exchanged.Get("credentials.remote_account_id").Int()
	if !strings.HasPrefix(ak, "cxh_ak_") || remoteID <= 0 || exchanged.Get("credentials.expires_at").Int() <= 0 {
		t.Fatalf("expected cxh_ak_, remote_account_id > 0, and expires_at > 0, got %s", exchanged.Raw)
	}

	groupID := api1.mustOK(http.MethodPost, "/groups", map[string]any{
		"name": "codex-real-2node-grp", "description": "2-node real hub", "visibility": "public", "rate_multiplier": "1", "model_allowlist": []string{},
	}).Get("id").Int()

	const instID = "550e8400-e29b-41d4-a716-446655440077"
	acctID := api1.mustOK(http.MethodPost, "/accounts", map[string]any{
		"name": "real-2node-proxied", "plugin_key": "codex", "type": "codex_oauth",
		"group_ids": []int64{groupID}, "priority": 10, "max_concurrency": 10, "schedulable": true,
		"proxy_id":        proxyID,
		"extra_protocols": codexWireExtraProtocols,
		"credentials": map[string]any{
			"account_api_key":   ak,
			"remote_account_id": remoteID,
			"installation_id":   instID,
			"auto_reset_mode":   "on",
			"auto_reset_days":   1.5,
			"auto_credits_mode": "off",
		},
	}).Get("id").Int()

	syncDeadline := time.Now().Add(15 * time.Second)
	for {
		stAcc, hubAcc := hubGet(fmt.Sprintf("/api/v1/accounts/%d", remoteID))
		if stAcc == http.StatusOK &&
			hubAcc.Get("data.name").String() == "real-2node-proxied" &&
			hubAcc.Get("data.status").String() == "active" &&
			hubAcc.Get("data.has_proxy").Bool() &&
			hubAcc.Get("data.installation_id").String() == instID &&
			hubAcc.Get("data.auto_reset_mode").String() == "on" &&
			hubAcc.Get("data.auto_reset_days").Float() == 1.5 &&
			hubAcc.Get("data.auto_credits_mode").String() == "off" {
			break
		}
		if time.Now().After(syncDeadline) {
			_, lastAcc := hubGet(fmt.Sprintf("/api/v1/accounts/%d", remoteID))
			t.Fatalf("OnEvents(account.created) did not sync proxy/settings/identity to codex-hub: %s", lastAcc.Raw)
		}
		time.Sleep(30 * time.Millisecond)
	}

	// 3. Multi-turn HTTP (Node 1 -> Node 2) + Native WebSocket (Node 2) convergence onto the
	//    exact same session-id, x-codex-window-id, Cookie, and x-codex-turn-state!
	api1.mustOK(http.MethodPost, "/prices", map[string]any{
		"model": "gpt-5.4", "mode": "expression", "expression": "p*2 + c*10", "note": "real 2node",
	})
	api1.mustOK(http.MethodPost, fmt.Sprintf("/users/%d/balance/adjust", adminID), map[string]any{
		"amount": "100", "credit": true, "note": "seed",
	}, "Idempotency-Key", "codex-real-2node-seed")
	gwKey := api1.mustOK(http.MethodPost, "/me/api-keys", map[string]any{
		"name": "codex-real-2node-key", "group_id": groupID,
	}).Get("key").String()

	postNode := func(n *codexWireCore, path string, payload map[string]any, extraHdrs ...string) (int, http.Header, []byte) {
		t.Helper()
		raw, _ := json.Marshal(payload)
		req, _ := http.NewRequest(http.MethodPost, n.baseURL+path, bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+gwKey)
		req.Header.Set("Content-Type", "application/json")
		for i := 0; i+1 < len(extraHdrs); i += 2 {
			req.Header.Set(extraHdrs[i], extraHdrs[i+1])
		}
		resp, err := n.cli.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", n.baseURL+path, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header.Clone(), b
	}

	devAnchor := map[string]any{
		"type": "message", "role": "developer",
		"content": []map[string]any{{"type": "input_text", "text": "Follow repository architecture contracts strictly."}},
	}
	envBlock := map[string]any{
		"type": "message", "role": "user",
		"content": []map[string]any{{"type": "input_text", "text": "<environment_context>\n<cwd>/workspace/sup2api</cwd>\n</environment_context>"}},
	}
	userTurn1 := map[string]any{
		"type": "message", "role": "user",
		"content": []map[string]any{{"type": "input_text", "text": "<system-reminder>hook check</system-reminder>Verify two-node multi-turn lineage convergence."}},
	}
	toolsDef := []map[string]any{
		{"type": "function", "name": "read_file", "description": "Read file", "parameters": map[string]any{"type": "object"}},
	}

	// Step 1: HTTP /v1/responses on Node 1 -> establishes session-id, x-codex-window-id, Set-Cookie, and x-codex-turn-state.
	c1, hdr1, body1 := postNode(node1, "/v1/responses", map[string]any{
		"model":  "gpt-5.4",
		"stream": false,
		"tools":  toolsDef,
		"input":  []map[string]any{devAnchor, envBlock, userTurn1},
	})
	if c1 != http.StatusOK {
		t.Fatalf("Node 1 Step 1 HTTP /v1/responses failed: %d %s\nhub log:\n%s", c1, body1, realHub.log)
	}
	up1, ok := mockOpenAI.lastResponsesHTTP()
	if !ok {
		t.Fatal("Mock OpenAI did not record Step 1 HTTP request")
	}
	sessID := up1.Headers.Get("Session-Id")
	winID := up1.Headers.Get("X-Codex-Window-Id")
	ts1 := hdr1.Get("X-Codex-Turn-State")
	if sessID == "" || winID == "" || ts1 == "" {
		t.Fatalf("Step 1 missing session/window/turn-state: sess=%q win=%q ts1=%q", sessID, winID, ts1)
	}

	// Step 2: HTTP /v1/responses same-turn tool-output continuation on Node 2 (NO client Session-Id or Cookie; carries same-turn X-Codex-Turn-State).
	fnCall := map[string]any{
		"type": "function_call", "call_id": "call_conv_1", "name": "read_file", "arguments": `{"path":"AGENTS.md"}`,
	}
	fnOut := map[string]any{
		"type": "function_call_output", "call_id": "call_conv_1", "output": "ok",
	}
	c2, hdr2, body2 := postNode(node2, "/v1/responses", map[string]any{
		"model":  "gpt-5.4",
		"stream": false,
		"tools":  toolsDef,
		"input":  []map[string]any{devAnchor, envBlock, userTurn1, fnCall, fnOut},
	}, "X-Codex-Turn-State", ts1)
	if c2 != http.StatusOK {
		t.Fatalf("Node 2 Step 2 HTTP /v1/responses failed: %d %s\nhub log:\n%s", c2, body2, realHub.log)
	}
	up2, _ := mockOpenAI.lastResponsesHTTP()
	ts2 := hdr2.Get("X-Codex-Turn-State")
	if up2.Headers.Get("Session-Id") != sessID ||
		up2.Headers.Get("X-Codex-Window-Id") != winID ||
		!strings.Contains(up2.Headers.Get("Cookie"), "__cf_bm=real_e2e_cgpt-real-2node") ||
		up2.Headers.Get("X-Codex-Turn-State") != ts1 {
		t.Fatalf("Node 2 HTTP Step 2 lineage diverged: want(sess=%s win=%s cookie=__cf_bm=real_e2e_cgpt-real-2node ts=%s), got headers=%v",
			sessID, winID, ts1, up2.Headers)
	}

	// Step 3: Native WebSocket /v1/responses on Node 2 continuing the same multi-turn history.
	assistantTurn1 := map[string]any{
		"type": "message", "role": "assistant",
		"content": []map[string]any{{"type": "output_text", "text": "Confirmed step 2."}},
	}
	userTurn2 := map[string]any{
		"type": "message", "role": "user",
		"content": []map[string]any{{"type": "input_text", "text": "Now verify native WebSocket turn on Node 2."}},
	}
	wsDone := runResponsesWSTurnWithHeaders(t, node2.baseURL, gwKey, http.Header{"X-Codex-Turn-State": {ts2}}, map[string]any{
		"type":             "response.create",
		"model":            "gpt-5.4",
		"reasoning_effort": "high",
		"tools":            toolsDef,
		"input":            []map[string]any{devAnchor, envBlock, userTurn1, assistantTurn1, userTurn2},
	})
	if !strings.Contains(wsDone, "real-openai-ws-cgpt-real-2node-1") {
		t.Fatalf("unexpected Node 2 WS response.completed: %s", wsDone)
	}
	upWS, ok := mockOpenAI.lastResponsesWS()
	if !ok || len(upWS.Frames) == 0 {
		t.Fatalf("Mock OpenAI did not record WS turn: %+v", upWS)
	}
	wsHS := upWS.HandshakeHeaders
	wsFrame1 := gjson.ParseBytes(upWS.Frames[0])
	const wantWSFreshTurnState = "ts-real-ws-cgpt-real-2node"
	// Known limitation: without a prompt_cache_key or Session-Id from the client, HTTP and WebSocket may
	// derive different sessions. So the WebSocket session is checked on its own, not against sessID and winID.
	wsSessID := wsHS.Get("Session-Id")
	wsWinID := wsSessID + ":0"
	if uuid.Validate(wsSessID) != nil ||
		wsHS.Get("Thread-Id") != wsSessID ||
		wsHS.Get("X-Codex-Window-Id") != wsWinID ||
		!strings.Contains(wsHS.Get("Cookie"), "__cf_bm=real_e2e_cgpt-real-2node") ||
		wsHS.Get("X-Codex-Turn-State") != "" ||
		wsFrame1.Get("client_metadata.session_id").String() != wsSessID ||
		wsFrame1.Get("client_metadata.x-codex-window-id").String() != wsWinID ||
		wsFrame1.Get("client_metadata.x-codex-turn-state").String() != wantWSFreshTurnState {
		t.Fatalf("Node 2 WS 101 handshake / Frame #1 disagree on the session, lost the Cookie, or leaked cross-turn turn-state: want(sess=thread=%s win=%s cookie=__cf_bm=real_e2e_cgpt-real-2node hs_ts=\"\" frame_ts=%s), got hs=%v frame1_cm=%s",
			wsSessID, wsWinID, wantWSFreshTurnState, wsHS, wsFrame1.Get("client_metadata").Raw)
	}

	// Verify sup2api -> codex-hub connected DIRECTLY (0 proxy hits to realHub) while codex-hub -> mockOpenAI used trackingProxy!
	hubHost := strings.TrimPrefix(realHub.baseURL, "http://")
	openAIHost := strings.TrimPrefix(mockOpenAI.srv.URL, "http://")
	if gotHubProxied := trackingProxy.countHost(hubHost); gotHubProxied != 0 {
		t.Fatalf("expected 0 sup2api -> codex-hub requests routed through account proxy, got %d", gotHubProxied)
	}
	if gotOpenAIProxied := trackingProxy.countHost(openAIHost); gotOpenAIProxied < 3 {
		t.Fatalf("expected >= 3 codex-hub -> MockOpenAI requests routed through synced proxy_url, got %d", gotOpenAIProxied)
	}

	// 4. Lifecycle mutations across nodes: disable (never sent to codex-hub), re-enable + clear_proxy + settings update, and account delete!
	api2.mustOK(http.MethodPatch, fmt.Sprintf("/accounts/%d", acctID), map[string]any{
		"status": "disabled",
	})
	// Clients get no answer from the disabled account; the other node learns of the change asynchronously.
	disabledTurn := map[string]any{
		"model": "gpt-6.3-astra", "stream": false, "input": []map[string]any{userTurn1},
	}
	mutDeadline := time.Now().Add(15 * time.Second)
	for _, n := range []*codexWireCore{node1, node2} {
		for {
			st, _, body := postNode(n, "/v1/responses", disabledTurn)
			if st != http.StatusOK {
				break
			}
			if time.Now().After(mutDeadline) {
				t.Fatalf("gateway still serves the disabled account: %d %s", st, body)
			}
			time.Sleep(30 * time.Millisecond)
		}
	}
	blockedBase := mockOpenAI.responsesCalls()
	for i, n := range []*codexWireCore{node1, node2} {
		if st, _, body := postNode(n, "/v1/responses", disabledTurn); st == http.StatusOK {
			t.Fatalf("node %d served the disabled account: %s", i+1, body)
		}
	}
	if got := mockOpenAI.responsesCalls(); got != blockedBase {
		t.Fatalf("client calls to a disabled account reached the upstream: %d -> %d", blockedBase, got)
	}
	// The operator's model test still reaches the upstream through the real codex-hub.
	upstreamCalls := mockOpenAI.responsesCalls()
	testRes := api1.mustOK(http.MethodPost, fmt.Sprintf("/accounts/%d/test", acctID), map[string]any{"model": "gpt-6.3-astra"})
	if !testRes.Get("ok").Bool() || mockOpenAI.responsesCalls() <= upstreamCalls {
		t.Fatalf("model test of a disabled account must reach the upstream (calls %d -> %d): %s\nhub log:\n%s",
			upstreamCalls, mockOpenAI.responsesCalls(), testRes.Raw, realHub.log)
	}
	if got := api1.mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d", acctID), nil).Get("status").String(); got != "disabled" {
		t.Fatalf("sup2api account status = %q after the model test, want disabled", got)
	}
	// Events are delivered in order, so once a later rename arrives the status change has been handled too.
	api2.mustOK(http.MethodPatch, fmt.Sprintf("/accounts/%d", acctID), map[string]any{"name": "real-2node-renamed"})
	mutDeadline = time.Now().Add(15 * time.Second)
	for {
		stAcc, hubAcc := hubGet(fmt.Sprintf("/api/v1/accounts/%d", remoteID))
		if stAcc == http.StatusOK && hubAcc.Get("data.name").String() == "real-2node-renamed" {
			if got := hubAcc.Get("data.status").String(); got != "active" {
				t.Fatalf("codex-hub status = %q after disabling the account in sup2api, want active", got)
			}
			break
		}
		if time.Now().After(mutDeadline) {
			t.Fatalf("OnEvents(account.updated name) did not sync to codex-hub: HTTP %d %s", stAcc, hubAcc.Raw)
		}
		time.Sleep(30 * time.Millisecond)
	}

	api1.mustOK(http.MethodPatch, fmt.Sprintf("/accounts/%d", acctID), map[string]any{
		"status":   "active",
		"proxy_id": nil,
		"credentials": map[string]any{
			"account_api_key":   "******",
			"remote_account_id": remoteID,
			"installation_id":   instID,
			"auto_reset_mode":   "off",
			"auto_credits_mode": "on",
		},
	})
	mutDeadline = time.Now().Add(15 * time.Second)
	for {
		stAcc, hubAcc := hubGet(fmt.Sprintf("/api/v1/accounts/%d", remoteID))
		if stAcc == http.StatusOK &&
			hubAcc.Get("data.status").String() == "active" &&
			!hubAcc.Get("data.has_proxy").Bool() &&
			hubAcc.Get("data.auto_reset_mode").String() == "off" &&
			hubAcc.Get("data.auto_credits_mode").String() == "on" {
			break
		}
		if time.Now().After(mutDeadline) {
			_, lastAcc := hubGet(fmt.Sprintf("/api/v1/accounts/%d", remoteID))
			t.Fatalf("OnEvents(account.updated -> active, clear_proxy, settings) did not sync to codex-hub: %s", lastAcc.Raw)
		}
		time.Sleep(30 * time.Millisecond)
	}

	api2.mustOK(http.MethodDelete, fmt.Sprintf("/accounts/%d", acctID), nil)
	mutDeadline = time.Now().Add(15 * time.Second)
	for {
		stAcc, _ := hubGet(fmt.Sprintf("/api/v1/accounts/%d", remoteID))
		if stAcc == http.StatusNotFound {
			break
		}
		if time.Now().After(mutDeadline) {
			stLast, lastAcc := hubGet(fmt.Sprintf("/api/v1/accounts/%d", remoteID))
			t.Fatalf("OnEvents(account.deleted) did not delete account %d on codex-hub: HTTP %d %s", remoteID, stLast, lastAcc.Raw)
		}
		time.Sleep(30 * time.Millisecond)
	}
}

// testRejectedProxy gives account a proxy no Hub takes (a cloud metadata address) and then one it takes. In between,
// every node must see the issue and send nothing for the account; blocked checks one request on a node.
func testRejectedProxy(t *testing.T, admins []*codexWireAPI, plugin string, account int64, goodPort int, blocked func(node int), serves func(node int) bool) {
	t.Helper()
	newProxy := func(name, host string, port int) int64 {
		return admins[0].mustOK(http.MethodPost, "/proxies", map[string]any{"name": plugin + " " + name, "protocol": "http", "host": host, "port": port}).Get("id").Int()
	}
	setProxy := func(id int64) {
		admins[0].mustOK(http.MethodPatch, fmt.Sprintf("/accounts/%d", account), map[string]any{"proxy_id": id})
	}
	issue := func(node int) gjson.Result {
		return admins[node].mustOK(http.MethodPost, "/p/"+plugin+"/issue/summary", map[string]any{"account_ids": []int64{account}}).
			Get(fmt.Sprintf("accounts.%d", account))
	}
	setProxy(newProxy("refused", "169.254.169.254", 8080))
	for node := range admins {
		waitFor(t, "every node knows of the refused proxy", func() bool { return issue(node).Get("code").String() == "proxy_sync_rejected" })
		if msg := issue(node).Get("message").String(); !strings.Contains(msg, "HTTP 400") {
			t.Errorf("issue message %q does not say what the hub answered", msg)
		}
	}
	// A node that read "no issue" just before goes by that for up to 5 seconds (issueMemoTTL).
	time.Sleep(5500 * time.Millisecond)
	for node := range admins {
		blocked(node)
	}
	setProxy(newProxy("accepted", "127.0.0.1", goodPort))
	for node := range admins {
		waitFor(t, "the issue ends with a proxy the hub takes", func() bool { return !issue(node).Exists() })
		waitFor(t, "the account serves again", func() bool { return serves(node) })
	}
	if got := admins[0].mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d", account), nil); got.Get("status").String() != "active" {
		t.Errorf("the account did not come back: %s", got.Raw)
	}
}

// lastFailure is the newest usage record of account, once it is one of a failure.
func lastFailure(t *testing.T, api *codexWireAPI, account int64) (rec gjson.Result) {
	t.Helper()
	waitFor(t, "the failed stream is recorded as a failure", func() bool {
		api.mustOK(http.MethodGet, "/usage?page=1&page_size=20", nil).ForEach(func(_, item gjson.Result) bool {
			rec = item
			return item.Get("account_id").Int() != account
		})
		return rec.Get("account_id").Int() == account && !rec.Get("success").Bool()
	})
	return rec
}

// TestCodexRealHubFaultsTwoNodeE2E follows two failures from the real codex-hub to the account in the core, on two
// nodes: a turn that breaks off inside a 200 stream, and a proxy codex-hub does not take.
func TestCodexRealHubFaultsTwoNodeE2E(t *testing.T) {
	db := testutil.DB(t)
	mr := miniredis.RunT(t)
	openAI := newRealHubMockOpenAI(t)
	exit := newRealHubTrackingProxy(t)
	hub := startRealCodexHubSubprocess(t, testutil.DSN(db), mr.Addr(), openAI.srv.URL)
	builtinDir, trustKey := codexWireBuiltin(t)
	var nodes []*codexWireCore
	var admins []*codexWireAPI
	var adminID int64
	for i := range 2 {
		n := startCodexWireCore(t, db, mr, builtinDir, trustKey, fmt.Sprintf("codex-faults-%d", i+1), "admin@codex-faults.test", "Codex-Faults-Pass-123!")
		api := n.admin()
		adminID = api.login()
		nodes, admins = append(nodes, n), append(admins, api)
	}
	api := admins[0]
	configureCodexPluginSettings(t, admins, hub.baseURL, hub.adminKey, 3.5)

	started := api.mustOK(http.MethodPost, "/p/codex/auth/codex/start", map[string]any{"name": "faults"})
	authURL, err := url.Parse(started.Get("authorize_url").String())
	if err != nil {
		t.Fatal(err)
	}
	exchanged := api.mustOK(http.MethodPost, "/p/codex/auth/codex/exchange", map[string]any{
		"session_id":   started.Get("session_id").String(),
		"callback_url": "http://localhost:1455/auth/callback?code=faults&state=" + url.QueryEscape(authURL.Query().Get("state")),
	})
	group := api.mustOK(http.MethodPost, "/groups", map[string]any{
		"name": "codex-faults", "description": "", "visibility": "public", "rate_multiplier": "1", "model_allowlist": []string{},
	}).Get("id").Int()
	account := api.mustOK(http.MethodPost, "/accounts", map[string]any{
		"name": "faults", "plugin_key": "codex", "type": "codex_oauth", "group_ids": []int64{group}, "max_concurrency": 10, "schedulable": true,
		"credentials": map[string]any{"account_api_key": exchanged.Get("credentials.account_api_key").String(), "remote_account_id": exchanged.Get("credentials.remote_account_id").Int()},
	}).Get("id").Int()
	api.mustOK(http.MethodPost, "/prices", map[string]any{"model": "gpt-6-sol", "mode": "expression", "expression": "p*2 + c*10", "note": "faults"})
	api.mustOK(http.MethodPost, fmt.Sprintf("/users/%d/balance/adjust", adminID), map[string]any{"amount": "100", "credit": true, "note": "seed"}, "Idempotency-Key", "codex-faults")
	key := api.mustOK(http.MethodPost, "/me/api-keys", map[string]any{"name": "faults", "group_id": group}).Get("key").String()
	ask := func(node int, stream bool) reply {
		t.Helper()
		return send(t, http.MethodPost, nodes[node].baseURL+"/v1/responses", key, map[string]any{"model": "gpt-6-sol", "input": "hello", "stream": stream})
	}
	serves := func(node int) bool { return ask(node, false).status == http.StatusOK }
	for node := range nodes {
		waitFor(t, "the account serves", func() bool { return serves(node) })
	}
	if embeddedCodexHubBin() != "" {
		wantOfficialCodexRequest(t, openAI)
	}

	t.Run("a refused proxy", func(t *testing.T) {
		testRejectedProxy(t, admins, "codex", account, exit.port, func(node int) {
			before := openAI.responsesCalls()
			if r := ask(node, false); r.status == http.StatusOK || openAI.responsesCalls() != before {
				t.Errorf("node %d: HTTP %d, %d calls went out without the proxy", node+1, r.status, openAI.responsesCalls()-before)
			}
		}, serves)
		if exit.countHost(strings.TrimPrefix(openAI.srv.URL, "http://")) == 0 {
			t.Error("the accepted proxy carried nothing")
		}
	})

	t.Run("a turn that breaks off", func(t *testing.T) {
		openAI.setCutTurns(true)
		defer openAI.setCutTurns(false)
		r := ask(1, true)
		if r.status != http.StatusOK || !bytes.Contains(r.body, []byte("real-openai-http-")) ||
			!bytes.Contains(r.body, []byte("event: error\n")) || !bytes.Contains(r.body, []byte(`"code":"upstream_bad_gateway"`)) {
			t.Fatalf("want the start of the answer and an error event: HTTP %d %s", r.status, r.body)
		}
		if rec := lastFailure(t, api, account); !strings.Contains(rec.Raw, "upstream_bad_gateway") && !strings.Contains(rec.Raw, "Upstream stream ended before completion") {
			t.Errorf("the record does not name the failure: %s", rec.Raw)
		}
		acct := api.mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d", account), nil)
		if acct.Get("status").String() != "active" || acct.Get("cooldown_until").String() == "" {
			t.Errorf("want a cooldown alone: %s", acct.Raw)
		}
	})
}

// wantOfficialCodexRequest checks that the last turn left the hub as the real helper sends it, not as Go's client does.
func wantOfficialCodexRequest(t *testing.T, openAI *realHubMockOpenAI) {
	t.Helper()
	req, ok := openAI.lastResponsesHTTP()
	if !ok {
		t.Fatal("no turn reached the upstream")
	}
	for name, want := range map[string]string{ // codex-rs 0.180.0; the stand-in neither compresses nor accepts zstd
		"Accept": "text/event-stream", "Accept-Encoding": "zstd,gzip", "Content-Encoding": "zstd", "Content-Type": "application/json",
	} {
		if got := req.Headers.Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	wantMacDesktop(t, "the turn", req.Headers.Get("Originator"), req.Headers.Get("User-Agent"))
	if id := req.Headers.Get("Session-Id"); len(id) != 36 || id != req.Headers.Get("Thread-Id") {
		t.Errorf("Session-Id %q, Thread-Id %q", id, req.Headers.Get("Thread-Id"))
	}
	for name := range req.Headers {
		if lower := strings.ToLower(name); strings.HasPrefix(lower, "x-sub2api-") || strings.HasPrefix(lower, "x-codex-hub-") || strings.HasPrefix(lower, "x-forwarded-") {
			t.Errorf("%s went upstream", name)
		}
	}
}
