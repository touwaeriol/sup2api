package app

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/coder/websocket"
	"github.com/klauspost/compress/zstd"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pkgsig"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/account"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/config"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/testutil"
)

type recordedCodexWireCall struct {
	Method          string
	Host            string
	Path            string
	Proto           string
	ALPN            string
	SNI             string
	TLSVersion      uint16
	Headers         http.Header
	RawWireBytes    []byte
	Body            []byte
	ContentEncoding string
}

type recordedCodexWSFrame struct {
	ConnIdx       int
	HandshakeAuth string
	Body          []byte
}

type mockCodexWireUpstream struct {
	t      *testing.T
	tlsSrv *httptest.Server
	prxSrv *httptest.Server
	caPEM  string

	mu           sync.Mutex
	connectHosts []string
	devicePolled map[string]bool
	refreshSeq   int
	authCalls    []recordedCodexWireCall
	httpCalls    []recordedCodexWireCall
	wsHandshakes []recordedCodexWireCall
	wsFrames     []recordedCodexWSFrame
	wsTurnSeq    int
	wsForce426   bool
	// usageCalls are the GET wham/usage queries; usageAnswer is the body
	// they get. consumeCalls are the reset consumes.
	usageCalls          []recordedCodexWireCall
	usageAnswer         string
	consumeCalls        []recordedCodexWireCall
	listCalls           []recordedCodexWireCall
	telemetryCalls      []recordedCodexWireCall
	accountsCheckPlans  map[string]string
	rejectedTokens      map[string]bool
	staleAuthViolations []string
	responsesHook       func(idx int, call recordedCodexWireCall, w http.ResponseWriter) bool
	// usedUp makes /responses answer 429 with a used-up 5h window.
	usedUp bool
}

// allCalls are every request the upstream got, by kind.
func (m *mockCodexWireUpstream) allCalls() map[string][]recordedCodexWireCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	return map[string][]recordedCodexWireCall{
		"auth": append([]recordedCodexWireCall(nil), m.authCalls...), "responses": append([]recordedCodexWireCall(nil), m.httpCalls...),
		"usage": append([]recordedCodexWireCall(nil), m.usageCalls...), "consume": append([]recordedCodexWireCall(nil), m.consumeCalls...),
		"reset-list": append([]recordedCodexWireCall(nil), m.listCalls...),
	}
}

func newMockCodexWireUpstream(t *testing.T) *mockCodexWireUpstream {
	t.Helper()
	m := &mockCodexWireUpstream{
		t:            t,
		devicePolled: map[string]bool{},
	}

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(-time.Hour)
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "sub2api-codex-wire-test-ca"},
		NotBefore:             now,
		NotAfter:              now.Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	caFile := filepath.Join(t.TempDir(), "codex-test-ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	m.caPEM = caFile

	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "chatgpt.com"},
		DNSNames:     []string{"chatgpt.com", "ab.chatgpt.com", "auth.openai.com"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		NotBefore:    now,
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	leafKeyDER, err := x509.MarshalECPrivateKey(leafKey)
	if err != nil {
		t.Fatal(err)
	}
	tlsCert, err := tls.X509KeyPair(
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: leafKeyDER}),
	)
	if err != nil {
		t.Fatal(err)
	}

	tlsSrv := httptest.NewUnstartedServer(http.HandlerFunc(m.serveHTTPS))
	tlsSrv.EnableHTTP2 = true
	tlsSrv.TLS = &tls.Config{
		Certificates: []tls.Certificate{tlsCert},
		MinVersion:   tls.VersionTLS12,
	}
	tlsSrv.StartTLS()
	t.Cleanup(tlsSrv.Close)
	m.tlsSrv = tlsSrv

	targetAddr := tlsSrv.Listener.Addr().String()
	prxSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT required", http.StatusMethodNotAllowed)
			return
		}
		m.mu.Lock()
		m.connectHosts = append(m.connectHosts, r.Host)
		m.mu.Unlock()

		upConn, err := net.DialTimeout("tcp", targetAddr, 5*time.Second)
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
		clientConn, brw, err := hj.Hijack()
		if err != nil {
			_ = upConn.Close()
			return
		}
		_, _ = brw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n")
		_ = brw.Flush()

		go func() {
			defer upConn.Close()
			defer clientConn.Close()
			if n := brw.Reader.Buffered(); n > 0 {
				buf := make([]byte, n)
				_, _ = io.ReadFull(brw.Reader, buf)
				_, _ = upConn.Write(buf)
			}
			_, _ = io.Copy(upConn, clientConn)
		}()
		go func() {
			defer upConn.Close()
			defer clientConn.Close()
			_, _ = io.Copy(clientConn, upConn)
		}()
	}))
	t.Cleanup(prxSrv.Close)
	m.prxSrv = prxSrv
	return m
}

func (m *mockCodexWireUpstream) recordCall(r *http.Request) recordedCodexWireCall {
	raw, _ := io.ReadAll(r.Body)
	enc := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Encoding")))
	plain := raw
	if enc == "zstd" {
		zr, err := zstd.NewReader(bytes.NewReader(raw))
		if err == nil {
			plain, _ = io.ReadAll(zr)
			zr.Close()
		}
	}
	var alpn, sni string
	var tlsVer uint16
	if r.TLS != nil {
		alpn = r.TLS.NegotiatedProtocol
		sni = r.TLS.ServerName
		tlsVer = r.TLS.Version
	}
	return recordedCodexWireCall{
		Method:          r.Method,
		Host:            r.Host,
		Path:            r.URL.Path,
		Proto:           r.Proto,
		ALPN:            alpn,
		SNI:             sni,
		TLSVersion:      tlsVer,
		Headers:         r.Header.Clone(),
		RawWireBytes:    raw,
		Body:            plain,
		ContentEncoding: enc,
	}
}

func wireIDToken(accountID, email, plan string) string {
	seg := func(v any) string {
		b, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(b)
	}
	return seg(map[string]any{"alg": "none"}) + "." + seg(map[string]any{
		"email":                       email,
		"https://api.openai.com/auth": map[string]any{"chatgpt_account_id": accountID, "chatgpt_plan_type": plan},
	}) + ".sig"
}

func (m *mockCodexWireUpstream) serveHTTPS(w http.ResponseWriter, r *http.Request) {
	host, _, _ := strings.Cut(r.Host, ":")
	if host == "" && r.TLS != nil {
		host = r.TLS.ServerName
	}
	if host == "auth.openai.com" {
		call := m.recordCall(r)
		m.mu.Lock()
		m.authCalls = append(m.authCalls, call)
		idx := len(m.authCalls)
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/accounts/deviceauth/usercode":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"device_auth_id": fmt.Sprintf("dev-%d", idx),
				"user_code":      "WIRE-1234",
				"interval":       "1",
			})
		case "/api/accounts/deviceauth/token":
			devID := gjson.GetBytes(call.Body, "device_auth_id").String()
			m.mu.Lock()
			ok := m.devicePolled[devID]
			m.devicePolled[devID] = true
			m.mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "authorization_pending"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"authorization_code": "authcode-" + devID,
				"code_verifier":      "verifier-" + devID,
			})
		case "/oauth/token":
			if gjson.ValidBytes(call.Body) && gjson.GetBytes(call.Body, "grant_type").String() == "refresh_token" {
				m.mu.Lock()
				m.refreshSeq++
				seq := m.refreshSeq
				m.mu.Unlock()
				rt := gjson.GetBytes(call.Body, "refresh_token").String()
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token":  fmt.Sprintf("at-refreshed-%d-%s", seq, rt),
					"refresh_token": fmt.Sprintf("rt-refreshed-%d", seq),
					"id_token":      wireIDToken("acct-wire-1", "wire@example.com", "pro"),
					"expires_in":    86400,
				})
				return
			}
			vals, _ := url.ParseQuery(string(call.Body))
			code := vals.Get("code")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "at-wire-" + code,
				"refresh_token": "rt-wire-" + code,
				"id_token":      wireIDToken("acct-wire-1", "wire@example.com", "pro"),
				"expires_in":    86400,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
		return
	}

	if host == "ab.chatgpt.com" {
		call := m.recordCall(r)
		m.mu.Lock()
		m.telemetryCalls = append(m.telemetryCalls, call)
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/otlp/v1/metrics":
			_, _ = io.WriteString(w, `{"partialSuccess":{}}`)
		case "/v1/rgstr":
			_, _ = io.WriteString(w, `{"success":true}`)
		case "/v1/initialize":
			_, _ = io.WriteString(w, `{"feature_gates":{},"dynamic_configs":{},"layer_configs":{},"has_updates":false}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
		return
	}

	checkTelemetryToken := func(call recordedCodexWireCall) bool {
		tok := strings.TrimSpace(strings.TrimPrefix(call.Headers.Get("Authorization"), "Bearer "))
		m.mu.Lock()
		rejected := tok != "" && m.rejectedTokens[tok]
		if rejected {
			m.staleAuthViolations = append(m.staleAuthViolations, fmt.Sprintf("%s %s token=%s", call.Method, call.Path, tok))
		}
		m.mu.Unlock()
		if rejected {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":{"code":"token_expired","message":"Access token retired"}}`)
			return false
		}
		return true
	}

	switch r.URL.Path {
	case "/backend-api/wham/accounts/check":
		call := m.recordCall(r)
		m.mu.Lock()
		m.telemetryCalls = append(m.telemetryCalls, call)
		tok := strings.TrimSpace(strings.TrimPrefix(call.Headers.Get("Authorization"), "Bearer "))
		plan := "pro"
		if m.accountsCheckPlans != nil && m.accountsCheckPlans[tok] != "" {
			plan = m.accountsCheckPlans[tok]
		}
		m.mu.Unlock()
		if !checkTelemetryToken(call) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"accounts":[{"id":"acct-wire-1","plan_type":%q,"account_routing_override":"NO_CONSTRAINT"}],"default_account_id":"acct-wire-1"}`, plan)
		return
	case "/backend-api/wham/statsig/bootstrap":
		call := m.recordCall(r)
		m.mu.Lock()
		m.telemetryCalls = append(m.telemetryCalls, call)
		m.mu.Unlock()
		if !checkTelemetryToken(call) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"statsigPayload":"{\"feature_gates\":{},\"dynamic_configs\":{},\"layer_configs\":{},\"has_updates\":true}"}`)
		return
	case "/backend-api/wham/settings/user":
		call := m.recordCall(r)
		m.mu.Lock()
		m.telemetryCalls = append(m.telemetryCalls, call)
		m.mu.Unlock()
		if !checkTelemetryToken(call) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"commit_attribution_enabled":true}`)
		return
	case "/backend-api/wham/security-setup":
		call := m.recordCall(r)
		m.mu.Lock()
		m.telemetryCalls = append(m.telemetryCalls, call)
		m.mu.Unlock()
		if !checkTelemetryToken(call) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
		return
	case "/backend-api/wham/config/bundle":
		call := m.recordCall(r)
		m.mu.Lock()
		m.telemetryCalls = append(m.telemetryCalls, call)
		m.mu.Unlock()
		if !checkTelemetryToken(call) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{}`)
		return
	case "/backend-api/codex/models":
		call := m.recordCall(r)
		m.mu.Lock()
		m.telemetryCalls = append(m.telemetryCalls, call)
		m.mu.Unlock()
		if !checkTelemetryToken(call) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", `"wire-models-v1"`)
		_, _ = io.WriteString(w, `{"models":[]}`)
		return
	case "/backend-api/codex/analytics-events/events":
		call := m.recordCall(r)
		m.mu.Lock()
		m.telemetryCalls = append(m.telemetryCalls, call)
		m.mu.Unlock()
		if !checkTelemetryToken(call) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
		return
	}

	if r.URL.Path == "/backend-api/wham/usage" && r.Method == http.MethodGet {
		call := m.recordCall(r)
		m.mu.Lock()
		m.usageCalls = append(m.usageCalls, call)
		answer := m.usageAnswer
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, answer)
		return
	}
	if r.URL.Path == "/backend-api/wham/rate-limit-reset-credits" && r.Method == http.MethodGet {
		call := m.recordCall(r)
		m.mu.Lock()
		m.listCalls = append(m.listCalls, call)
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"available_count":1,"credits":[{"id":"c1","status":"available","granted_at":"2026-12-01T00:00:00Z","expires_at":null}]}`)
		return
	}
	if r.URL.Path == "/backend-api/wham/rate-limit-reset-credits/consume" && r.Method == http.MethodPost {
		call := m.recordCall(r)
		m.mu.Lock()
		m.consumeCalls = append(m.consumeCalls, call)
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"code":"reset","windows_reset":2}`)
		return
	}

	if r.URL.Path == "/backend-api/codex/responses" && r.Method == http.MethodGet && strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		call := m.recordCall(r)
		m.mu.Lock()
		m.wsHandshakes = append(m.wsHandshakes, call)
		wsIdx := len(m.wsHandshakes)
		force426 := m.wsForce426
		m.mu.Unlock()

		cookieTag := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		w.Header().Set("Set-Cookie", fmt.Sprintf("__cf_bm=cf_bm_%s; Path=/; Domain=.chatgpt.com; Secure; HttpOnly", cookieTag))
		w.Header().Add("Set-Cookie", fmt.Sprintf("__oailb=oailb-ws-%04d; Path=/; Domain=.chatgpt.com; Secure", wsIdx))
		if force426 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUpgradeRequired)
			_, _ = io.WriteString(w, `{"error":{"type":"upgrade_required","message":"WebSocket endpoint unavailable; retry over HTTP"}}`)
			return
		}
		resetUnix := strconv.FormatInt(time.Now().Add(2*time.Hour).Unix(), 10)
		w.Header().Set("X-Codex-Primary-Used-Percent", "12.5")
		w.Header().Set("X-Codex-Primary-Window-Minutes", "300")
		w.Header().Set("X-Codex-Primary-Reset-At", resetUnix)

		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
			CompressionMode:    websocket.CompressionContextTakeover,
			InsecureSkipVerify: true,
		})
		if err != nil {
			return
		}
		defer conn.CloseNow()
		conn.SetReadLimit(16 << 20)

		for {
			_, frame, rerr := conn.Read(r.Context())
			if rerr != nil {
				return
			}
			m.mu.Lock()
			m.wsFrames = append(m.wsFrames, recordedCodexWSFrame{
				ConnIdx:       wsIdx,
				HandshakeAuth: r.Header.Get("Authorization"),
				Body:          append([]byte(nil), frame...),
			})
			m.wsTurnSeq++
			turnSeq := m.wsTurnSeq
			m.mu.Unlock()

			if gjson.GetBytes(frame, "type").String() != "response.create" {
				continue
			}
			model := gjson.GetBytes(frame, "model").String()
			respID := fmt.Sprintf("resp_ws_%d", turnSeq)
			msgID := fmt.Sprintf("msg_ws_%d", turnSeq)
			text := fmt.Sprintf("ws-ok-%d", turnSeq)
			writeEvt := func(ev map[string]any) bool {
				b, _ := json.Marshal(ev)
				return conn.Write(r.Context(), websocket.MessageText, b) == nil
			}
			if !writeEvt(map[string]any{
				"type":    "response.metadata",
				"headers": map[string]any{"x-codex-turn-state": fmt.Sprintf("ts-ws-%04d", turnSeq)},
			}) {
				return
			}
			if !writeEvt(map[string]any{
				"type": "response.created",
				"response": map[string]any{
					"id": respID, "object": "response", "created_at": time.Now().Unix(),
					"status": "in_progress", "model": model, "output": []any{},
				},
			}) {
				return
			}
			if !writeEvt(map[string]any{
				"type": "response.output_text.delta", "item_id": msgID,
				"output_index": 0, "content_index": 0, "delta": text,
			}) {
				return
			}
			if !writeEvt(map[string]any{
				"type": "response.output_item.done", "output_index": 0,
				"item": map[string]any{
					"type": "message", "id": msgID, "status": "completed", "role": "assistant",
					"content": []any{map[string]any{"type": "output_text", "text": text, "annotations": []any{}}},
				},
			}) {
				return
			}
			if !writeEvt(map[string]any{
				"type": "response.completed",
				"response": map[string]any{
					"id": respID, "object": "response", "created_at": time.Now().Unix(),
					"status": "completed", "model": model, "output": []any{},
					"usage": map[string]any{
						"input_tokens": 18, "output_tokens": 6,
						"input_tokens_details":  map[string]any{"cached_tokens": 4},
						"output_tokens_details": map[string]any{"reasoning_tokens": 0},
						"total_tokens":          24,
					},
				},
			}) {
				return
			}
		}
	}

	if r.URL.Path == "/backend-api/codex/responses" && r.Method == http.MethodPost {
		call := m.recordCall(r)
		m.mu.Lock()
		m.httpCalls = append(m.httpCalls, call)
		idx := len(m.httpCalls)
		hook := m.responsesHook
		m.mu.Unlock()
		if hook != nil && hook(idx, call, w) {
			return
		}

		m.mu.Lock()
		usedUp := m.usedUp
		m.mu.Unlock()
		if usedUp {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Codex-Primary-Used-Percent", "100")
			w.Header().Set("X-Codex-Primary-Window-Minutes", "300")
			w.Header().Set("X-Codex-Primary-Reset-At", strconv.FormatInt(time.Now().Add(2*time.Hour).Unix(), 10))
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":{"type":"usage_limit_reached","message":"The usage limit has been reached"}}`)
			return
		}
		if !gjson.GetBytes(call.Body, "stream").Bool() || gjson.GetBytes(call.Body, "store").Bool() {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"detail":"Codex backend requires stream=true and store=false"}`)
			return
		}

		cookieTag := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		resetUnix := strconv.FormatInt(time.Now().Add(2*time.Hour).Unix(), 10)
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Set-Cookie", fmt.Sprintf("__cf_bm=cf_bm_%s; Path=/; Domain=.chatgpt.com; Secure; HttpOnly", cookieTag))
		// The load balancer's affinity cookie and the turn's routing token
		// change with every response (codexWireTurnState).
		w.Header().Add("Set-Cookie", fmt.Sprintf("__oailb=%s; Path=/; Domain=.chatgpt.com; Secure", codexWireAffinity(idx)))
		w.Header().Set("X-Codex-Turn-State", codexWireTurnState(idx))
		w.Header().Set("X-Codex-Primary-Used-Percent", "37.5")
		w.Header().Set("X-Codex-Primary-Window-Minutes", "300")
		w.Header().Set("X-Codex-Primary-Reset-At", resetUnix)
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)

		model := gjson.GetBytes(call.Body, "model").String()
		respID := fmt.Sprintf("resp_http_%d", idx)
		msgID := fmt.Sprintf("msg_http_%d", idx)
		emit := func(typ string, payload map[string]any) {
			payload["type"] = typ
			b, _ := json.Marshal(payload)
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", typ, b)
			if fl != nil {
				fl.Flush()
			}
		}

		hasImageTool := gjson.GetBytes(call.Body, "tools.0.type").String() == "image_generation"
		baseResp := func(status string) map[string]any {
			out := map[string]any{"id": respID, "object": "response", "created_at": time.Now().Unix(), "status": status, "model": model, "output": []any{}}
			if hasImageTool {
				out["tools"] = []any{map[string]any{"type": "image_generation", "model": "gpt-image-2-codex", "size": "auto"}}
			}
			return out
		}
		emit("response.created", map[string]any{"response": baseResp("in_progress")})
		outIdx := 0
		if hasImageTool {
			emit("response.output_item.done", map[string]any{
				"output_index": 0,
				"item": map[string]any{
					"id": "ig_" + msgID, "type": "image_generation_call", "status": "completed",
					"background": "opaque", "output_format": "png", "quality": "low", "size": "1024x1024", "result": "d2lyZS1pbWFnZQ==",
				},
			})
			outIdx = 1
		}
		text := fmt.Sprintf("http-ok-%d", idx)
		emit("response.output_text.delta", map[string]any{"item_id": msgID, "output_index": outIdx, "content_index": 0, "delta": text})
		emit("response.output_item.done", map[string]any{
			"output_index": outIdx,
			"item": map[string]any{
				"type": "message", "id": msgID, "status": "completed", "role": "assistant",
				"content": []any{map[string]any{"type": "output_text", "text": text, "annotations": []any{}}},
			},
		})
		completed := baseResp("completed")
		completed["usage"] = map[string]any{
			"input_tokens": 25, "output_tokens": 9,
			"input_tokens_details":  map[string]any{"cached_tokens": 5},
			"output_tokens_details": map[string]any{"reasoning_tokens": 0},
			"total_tokens":          34,
		}
		if hasImageTool {
			completed["tool_usage"] = map[string]any{
				"image_gen": map[string]any{
					"input_tokens": 10, "output_tokens": 200,
					"input_tokens_details":  map[string]any{"text_tokens": 10, "image_tokens": 0},
					"output_tokens_details": map[string]any{"text_tokens": 0, "image_tokens": 200},
					"total_tokens":          210,
				},
			}
		}
		emit("response.completed", map[string]any{"response": completed})
		return
	}

	w.WriteHeader(http.StatusNotFound)
}

// codexWireTurnState and codexWireAffinity are the x-codex-turn-state and
// the __oailb cookie the mock answers the idx-th (1-based) /responses
// request with; fixed width, so that no one is a prefix of another.
func codexWireTurnState(idx int) string { return fmt.Sprintf("ts-http-%04d", idx) }

func codexWireAffinity(idx int) string { return fmt.Sprintf("oailb-%04d", idx) }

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

	cliPath, err := resolveOrBuildCodexCLI(filepath.Clean(filepath.Join(serverDir, "..", "codex-cli")))
	if err != nil {
		return "", nil, "", err
	}
	cliBytes, err := os.ReadFile(cliPath)
	if err != nil {
		return "", nil, "", fmt.Errorf("read sub2api-codex-cli %s: %w", cliPath, err)
	}
	helperEntry := fmt.Sprintf("runtimes/%s-%s/sub2api-codex-cli", goruntime.GOOS, goruntime.GOARCH)
	if goruntime.GOOS == "windows" {
		helperEntry += ".exe"
	}
	files[helperEntry] = cliBytes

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

func locateOrBuildCodexCLI(t *testing.T, cargoDir string) string {
	t.Helper()
	p, err := resolveOrBuildCodexCLI(cargoDir)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func resolveOrBuildCodexCLI(cargoDir string) (string, error) {
	if env := strings.TrimSpace(os.Getenv("SUB2API_CODEX_CLI")); env != "" {
		return env, nil
	}
	binName := "sub2api-codex-cli"
	if goruntime.GOOS == "windows" {
		binName += ".exe"
	}
	for _, profile := range []string{"release", "debug"} {
		cand := filepath.Join(cargoDir, "target", profile, binName)
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			return cand, nil
		}
	}
	cmd := exec.Command("cargo", "build", "--release", "--locked")
	cmd.Dir = cargoDir
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("build sub2api-codex-cli: %w\n%s", err, out)
	}
	return filepath.Join(cargoDir, "target", "release", binName), nil
}

func assertCodex0172Headers(t *testing.T, what string, h http.Header, wantToken, wantModelHint string) {
	t.Helper()
	if got := h.Get("Authorization"); got != "Bearer "+wantToken {
		t.Fatalf("%s: authorization=%q, want Bearer %s", what, got, wantToken)
	}
	if got := h.Get("Chatgpt-Account-Id"); got != "acct-wire-1" {
		t.Fatalf("%s: chatgpt-account-id=%q", what, got)
	}
	// The plugin's default identity is official MacOS · Desktop.
	if got := h.Get("Originator"); got != "Codex Desktop" {
		t.Fatalf("%s: originator=%q", what, got)
	}
	if got := h.Get("Version"); got != "0.179.0" {
		t.Fatalf("%s: version=%q", what, got)
	}
	if ua := h.Get("User-Agent"); !strings.HasPrefix(ua, "Codex Desktop/0.179.0 (Mac OS ") || !strings.HasSuffix(ua, " (Codex Desktop; 26.1215.22330)") {
		t.Fatalf("%s: user-agent=%q", what, ua)
	}
	sid := h.Get("Session-Id")
	tid := h.Get("Thread-Id")
	cid := h.Get("X-Client-Request-Id")
	iid := h.Get("X-Codex-Installation-Id")
	if len(sid) != 36 || len(tid) != 36 || tid != cid || len(iid) != 36 {
		t.Fatalf("%s: session-id=%q thread-id=%q x-client-request-id=%q x-codex-installation-id=%q", what, sid, tid, cid, iid)
	}
	tm := h.Get("X-Codex-Turn-Metadata")
	if gjson.Get(tm, "turn_id").String() == "" {
		t.Fatalf("%s: x-codex-turn-metadata=%q", what, tm)
	}
	winNum := gjson.Get(tm, "window_number").Int()
	wantWinID := fmt.Sprintf("%s:%d", tid, winNum)
	if winNum < 0 || h.Get("X-Codex-Window-Id") != wantWinID || gjson.Get(tm, "window_id").String() != wantWinID {
		t.Fatalf("%s: x-codex-window-id=%q tm.window_id=%q winNum=%d, want %s", what, h.Get("X-Codex-Window-Id"), gjson.Get(tm, "window_id").String(), winNum, wantWinID)
	}
	if got := h.Get("X-Codex-Beta-Features"); got != "remote_compaction_v2" {
		t.Fatalf("%s: x-codex-beta-features=%q", what, got)
	}
	if got := h.Get("X-Codex-Routing-Hint"); got != wantModelHint {
		t.Fatalf("%s: x-codex-routing-hint=%q, want %q", what, got, wantModelHint)
	}
	if got := h.Get("X-Codex-Exclude"); got != "tools,usage.attribution" {
		t.Fatalf("%s: x-codex-exclude=%q", what, got)
	}
	if got := h.Get("X-Codex-Exclude-Stream-Fields"); got != "delta.sequence_number,reasoning.added.encrypted_content" {
		t.Fatalf("%s: x-codex-exclude-stream-fields=%q", what, got)
	}
	for _, forbidden := range []string{"Session_id", "Conversation_id"} {
		if got := h.Get(forbidden); got != "" {
			t.Fatalf("%s: unexpected forbidden header %s=%q", what, forbidden, got)
		}
	}
	if h.Get("Accept") != "text/event-stream" || h.Get("Content-Type") != "application/json" {
		t.Fatalf("%s: accept=%q content-type=%q", what, h.Get("Accept"), h.Get("Content-Type"))
	}
	if got := h.Get("Accept-Encoding"); got != "zstd,gzip" {
		t.Fatalf("%s: accept-encoding=%q, want 'zstd,gzip'", what, got)
	}
}

func assertCodex0172Body(t *testing.T, what string, raw []byte) gjson.Result {
	t.Helper()
	if !gjson.ValidBytes(raw) {
		t.Fatalf("%s: invalid JSON body: %q", what, raw)
	}
	j := gjson.ParseBytes(raw)
	if j.Get("store").Raw != "false" || j.Get("stream").Raw != "true" {
		t.Fatalf("%s: store=%s stream=%s in %s", what, j.Get("store").Raw, j.Get("stream").Raw, raw)
	}
	for _, forbidden := range []string{"instructions", "temperature", "max_output_tokens", "max_completion_tokens", "user", "metadata", "truncation", "previous_response_id"} {
		if j.Get(forbidden).Exists() {
			t.Fatalf("%s: forbidden field %q still present in %s", what, forbidden, raw)
		}
	}
	if !j.Get("input").IsArray() {
		t.Fatalf("%s: input must be an array: %s", what, raw)
	}
	if !j.Get("tool_choice").Exists() || !j.Get("parallel_tool_calls").Exists() {
		t.Fatalf("%s: missing tool_choice or parallel_tool_calls: %s", what, raw)
	}
	hasEncrypted := false
	for _, inc := range j.Get("include").Array() {
		if inc.String() == "reasoning.encrypted_content" {
			hasEncrypted = true
		}
	}
	if !hasEncrypted {
		t.Fatalf("%s: include missing reasoning.encrypted_content: %s", what, raw)
	}
	if j.Get("prompt_cache_key").String() == "" {
		t.Fatalf("%s: missing prompt_cache_key: %s", what, raw)
	}
	cm := j.Get("client_metadata")
	for _, key := range []string{"x-codex-installation-id", "originator", "session_id", "thread_id", "turn_id", "x-codex-window-id", "x-codex-turn-metadata"} {
		if cm.Get(key).String() == "" {
			t.Fatalf("%s: client_metadata missing %s: %s", what, key, raw)
		}
	}
	if j.Get("prompt_cache_key").String() != cm.Get("session_id").String() {
		t.Fatalf("%s: prompt_cache_key=%q, want session_id %q", what, j.Get("prompt_cache_key").String(), cm.Get("session_id").String())
	}
	tm := gjson.Parse(cm.Get("x-codex-turn-metadata").String())
	if tm.Get("sandbox").String() == "" || len(tm.Get("context_window_id").String()) != 36 || tm.Get("turn_started_at_unix_ms").Int() <= 0 {
		t.Fatalf("%s: turn_metadata missing sandbox, context_window_id, or turn_started_at_unix_ms: %s", what, cm.Get("x-codex-turn-metadata").String())
	}
	return j
}

// codexWireExtraProtocols are the protocols the test's codex accounts open
// beyond Responses: it sends chat and image requests, and a create through
// the API opens none by itself.
var codexWireExtraProtocols = []string{"openai.chat", "openai.images", "anthropic.messages"}

// TestCodexEndToEndWireAlignment boots a complete standalone Core node with
// PostgreSQL, Redis, the real compiled codex plugin and its bundled Rust
// sub2api-codex-cli helper process (supervised by the plugin under exec + net.direct
// grants), driving OAuth login, console account test, and client HTTP
// (/v1/responses streaming & non-streaming, /v1/chat/completions,
// /v1/images/generations) through an HTTP CONNECT proxy to a TLS HTTP/2 upstream.
func TestCodexEndToEndWireAlignment(t *testing.T) {
	db := testutil.DB(t)
	mr := miniredis.RunT(t)
	up := newMockCodexWireUpstream(t)
	t.Setenv("SSL_CERT_FILE", up.caPEM)

	builtinDir, trustKey := codexWireBuiltin(t)
	const (
		adminEmail = "admin@codex-wire.test"
		adminPass  = "Codex-Wire-Admin-Pass-123!"
	)
	node := startCodexWireCore(t, db, mr, builtinDir, trustKey, "codex-wire-node", adminEmail, adminPass)
	baseURL, coreLog, httpCli := node.baseURL, node.log, node.cli
	api := node.admin()
	mustOK := api.mustOK

	// Login as bootstrap super_admin.
	adminID := api.login()

	// Create HTTP CONNECT proxy pointing to our TLS upstream tunnel.
	prxURL, err := url.Parse(up.prxSrv.URL)
	if err != nil {
		t.Fatal(err)
	}
	prxPort, _ := strconv.Atoi(prxURL.Port())
	proxyID := mustOK(http.MethodPost, "/proxies", map[string]any{
		"name":     "codex-wire-proxy",
		"protocol": "http",
		"host":     prxURL.Hostname(),
		"port":     prxPort,
	}).Get("id").Int()

	// 1. OAuth Device Login through proxy-ticket -> sub2api-codex-cli -> TLS HTTP/2 auth.openai.com.
	ticket := func() string {
		return mustOK(http.MethodPost, "/account-types/codex/codex_device/proxy-ticket", map[string]any{"proxy_id": proxyID}).Get("ticket").String()
	}
	devStart := mustOK(http.MethodPost, "/p/codex/auth/device/start", map[string]any{"proxy_ticket": ticket()})
	devSession := devStart.Get("session_id").String()
	poll1 := mustOK(http.MethodPost, "/p/codex/auth/device/poll", map[string]any{"session_id": devSession, "proxy_ticket": ticket()})
	if poll1.Get("status").String() != "pending" {
		t.Fatalf("expected first poll pending, got %s", poll1.Raw)
	}
	poll2 := mustOK(http.MethodPost, "/p/codex/auth/device/poll", map[string]any{"session_id": devSession, "proxy_ticket": ticket()})
	if poll2.Get("status").String() != "done" {
		t.Fatalf("expected second poll done, got %s", poll2.Raw)
	}
	creds := poll2.Get("credentials")
	accessToken := creds.Get("access_token").String()
	savedInstID := creds.Get("installation_id").String()
	if !strings.HasPrefix(accessToken, "at-wire-authcode-") || creds.Get("chatgpt_account_id").String() != "acct-wire-1" ||
		len(savedInstID) != 36 || savedInstID[14] != '4' {
		t.Fatalf("unexpected credentials (expected saved installation_id UUIDv4): %s", creds.Raw)
	}

	up.mu.Lock()
	authCalls := append([]recordedCodexWireCall(nil), up.authCalls...)
	up.mu.Unlock()
	if len(authCalls) != 4 {
		t.Fatalf("expected 4 auth.openai.com calls, got %d", len(authCalls))
	}
	for i, ac := range authCalls {
		if ac.Proto != "HTTP/2.0" || ac.ALPN != "h2" || ac.SNI != "auth.openai.com" {
			t.Fatalf("auth call %d TLS/HTTP2 mismatch: proto=%s alpn=%s sni=%s", i, ac.Proto, ac.ALPN, ac.SNI)
		}
		isRefresh := ac.Path == "/oauth/token" && strings.HasPrefix(ac.Headers.Get("Content-Type"), "application/json")
		if (!isRefresh && (ac.Headers.Get("Originator") != "" || ac.Headers.Get("User-Agent") != "")) ||
			(isRefresh && (ac.Headers.Get("Originator") != "Codex Desktop" || !strings.HasPrefix(ac.Headers.Get("User-Agent"), "Codex Desktop/0.179.0 ("))) {
			t.Fatalf("auth call %d headers: %v", i, ac.Headers)
		}
	}

	// Create group, Codex account, prices, balance, and gateway API key.
	groupID := mustOK(http.MethodPost, "/groups", map[string]any{
		"name": "codex-wire-grp", "description": "wire test", "visibility": "public", "rate_multiplier": "1", "model_allowlist": []string{},
	}).Get("id").Int()

	var credMap map[string]any
	_ = json.Unmarshal([]byte(creds.Raw), &credMap)
	accountID := mustOK(http.MethodPost, "/accounts", map[string]any{
		"name": "codex-wire-acct", "plugin_key": "codex", "type": "codex_device",
		"group_ids": []int64{groupID}, "proxy_id": proxyID, "priority": 10, "max_concurrency": 10,
		"schedulable": true, "credentials": credMap, "extra_protocols": codexWireExtraProtocols,
	}).Get("id").Int()

	for _, mName := range []string{"gpt-6-sol", "gpt-6-luna"} {
		mustOK(http.MethodPost, "/prices", map[string]any{
			"model": mName, "mode": "expression", "expression": "p*2 + c*10 + cr*0.2", "note": "wire test",
		})
	}
	mustOK(http.MethodPost, "/prices", map[string]any{
		"model": "gpt-image-2", "mode": "expression", "expression": "p*5 + img_o*30 + c*10", "note": "wire image test",
	})
	mustOK(http.MethodPost, fmt.Sprintf("/users/%d/balance/adjust", adminID), map[string]any{
		"amount": "100", "credit": true, "note": "seed",
	}, "Idempotency-Key", "codex-wire-seed")
	apiKey := mustOK(http.MethodPost, "/me/api-keys", map[string]any{
		"name": "codex-wire-key", "group_id": groupID,
	}).Get("key").String()

	// 2. Console Account Test (POST /api/v1/accounts/:id/test) -> identical to official Codex 0.172.0!
	testRes := mustOK(http.MethodPost, fmt.Sprintf("/accounts/%d/test", accountID), map[string]any{"model": "gpt-6-luna"})
	if !testRes.Get("ok").Bool() || testRes.Get("status").Int() != 200 || testRes.Get("model").String() != "gpt-6-luna" ||
		testRes.Get("protocol").String() != "openai.responses" || !strings.Contains(testRes.Get("body").String(), "response.completed") {
		t.Fatalf("console account test failed: %s", testRes.Raw)
	}
	up.mu.Lock()
	if len(up.httpCalls) != 1 {
		up.mu.Unlock()
		t.Fatalf("expected 1 upstream HTTP call after account test, got %d", len(up.httpCalls))
	}
	testWire := up.httpCalls[0]
	up.mu.Unlock()
	if testWire.Proto != "HTTP/2.0" || testWire.ALPN != "h2" || testWire.SNI != "chatgpt.com" || testWire.ContentEncoding != "zstd" ||
		len(testWire.RawWireBytes) < 4 || !bytes.Equal(testWire.RawWireBytes[:4], []byte{0x28, 0xb5, 0x2f, 0xfd}) {
		t.Fatalf("account test wire transport mismatch: proto=%s alpn=%s sni=%s enc=%s magic=%x",
			testWire.Proto, testWire.ALPN, testWire.SNI, testWire.ContentEncoding, testWire.RawWireBytes[:min(4, len(testWire.RawWireBytes))])
	}
	assertCodex0172Headers(t, "account test", testWire.Headers, accessToken, "model=gpt-6-luna")
	testBody := assertCodex0172Body(t, "account test", testWire.Body)
	if testBody.Get("model").String() != "gpt-6-luna" ||
		testBody.Get("input.#").Int() != 2 ||
		!strings.Contains(testBody.Get("input.0.content.0.text").String(), "<environment_context>") ||
		testBody.Get("input.1.content.0.text").String() != "ping" ||
		testBody.Get("client_metadata.x-codex-installation-id").String() != savedInstID {
		t.Fatalf("account test body: %s", testWire.Body)
	}
	// Codex 0.175.0 sends the installation id both in client_metadata and as
	// the x-codex-installation-id header (`add_responses_installation_id`).
	if got := testWire.Headers.Get("X-Codex-Installation-Id"); got != savedInstID {
		t.Fatalf("account test: x-codex-installation-id header=%q, want %q", got, savedInstID)
	}

	gwPost := func(path string, payload map[string]any) (int, http.Header, []byte) {
		t.Helper()
		raw, _ := json.Marshal(payload)
		req, _ := http.NewRequest(http.MethodPost, baseURL+path, bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+apiKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := httpCli.Do(req)
		if err != nil {
			t.Fatalf("gateway POST %s: %v", path, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header.Clone(), b
	}

	// 3. Client HTTP POST /v1/responses (streaming & non-streaming).
	stCode, stHdr, stBody := gwPost("/v1/responses", map[string]any{
		"model":                "gpt-6-sol",
		"instructions":         "Follow strict format.",
		"input":                "hello stream",
		"stream":               true,
		"service_tier":         "fast",
		"temperature":          0.6,
		"max_output_tokens":    256,
		"stream_options":       map[string]any{"include_usage": true},
		"previous_response_id": "resp_must_strip_on_http",
		"prompt_cache_key":     "pck-wire-session",
	})
	if stCode != 200 || !strings.Contains(stHdr.Get("Content-Type"), "text/event-stream") || !strings.Contains(string(stBody), "http-ok-2") {
		t.Fatalf("streaming /v1/responses: %d %v %s", stCode, stHdr, stBody)
	}

	nsCode, _, nsBody := gwPost("/v1/responses", map[string]any{
		"model":            "gpt-6-sol",
		"input":            "hello non-stream",
		"stream":           false,
		"prompt_cache_key": "pck-wire-session",
	})
	if nsCode != 200 || gjson.GetBytes(nsBody, "object").String() != "response" ||
		gjson.GetBytes(nsBody, "output.0.content.0.text").String() != "http-ok-3" {
		t.Fatalf("non-streaming /v1/responses: %d %s", nsCode, nsBody)
	}

	up.mu.Lock()
	respCall1, respCall2 := up.httpCalls[1], up.httpCalls[2]
	up.mu.Unlock()
	for i, c := range []recordedCodexWireCall{respCall1, respCall2} {
		if c.Proto != "HTTP/2.0" || c.ALPN != "h2" || c.ContentEncoding != "zstd" || !bytes.Equal(c.RawWireBytes[:4], []byte{0x28, 0xb5, 0x2f, 0xfd}) {
			t.Fatalf("responses HTTP call %d wire mismatch: proto=%s alpn=%s enc=%s", i, c.Proto, c.ALPN, c.ContentEncoding)
		}
	}
	assertCodex0172Headers(t, "responses stream", respCall1.Headers, accessToken, "model=gpt-6-sol;tier=priority")
	assertCodex0172Headers(t, "responses non-stream", respCall2.Headers, accessToken, "model=gpt-6-sol")
	// Per-account Cloudflare cookie store in sub2api-codex-cli must forward Account 1's __cf_bm!
	wantCookie1 := "__cf_bm=cf_bm_" + accessToken
	if !strings.Contains(respCall2.Headers.Get("Cookie"), wantCookie1) {
		t.Fatalf("expected Account 1 Cloudflare cookie %q on subsequent HTTP request, got Cookie=%q", wantCookie1, respCall2.Headers.Get("Cookie"))
	}
	// Same (account, api_key, prompt_cache_key) must produce identical session-id/thread-id!
	if respCall1.Headers.Get("Session-Id") != respCall2.Headers.Get("Session-Id") {
		t.Fatalf("session-id drifted across turns: %q vs %q", respCall1.Headers.Get("Session-Id"), respCall2.Headers.Get("Session-Id"))
	}
	// codex 0.3.6+ preserves caller developer/user messages as-is without
	// injecting synthetic identity or <environment_context> blocks.
	jb1 := assertCodex0172Body(t, "responses stream", respCall1.Body)
	if jb1.Get("service_tier").String() != "priority" || jb1.Get("stream_options").Exists() ||
		jb1.Get("input.#").Int() != 2 ||
		jb1.Get("input.0.role").String() != "developer" || jb1.Get("input.0.content.0.text").String() != "Follow strict format." ||
		!strings.HasPrefix(jb1.Get("input.0.id").String(), "msg_") ||
		jb1.Get("input.1.role").String() != "user" || jb1.Get("input.1.content.0.text").String() != "hello stream" ||
		!strings.HasPrefix(jb1.Get("input.1.id").String(), "msg_") || strings.HasPrefix(jb1.Get("input.1.id").String(), "msg_input_") ||
		strings.Contains(string(respCall1.Body), "<environment_context>") || strings.Contains(string(respCall1.Body), "You are Codex") {
		t.Fatalf("responses stream body rewrite mismatch: %s", respCall1.Body)
	}
	jb2 := assertCodex0172Body(t, "responses non-stream", respCall2.Body)
	if jb2.Get("input.#").Int() != 1 || jb2.Get("input.0.role").String() != "user" ||
		jb2.Get("input.0.content.0.text").String() != "hello non-stream" ||
		strings.Contains(string(respCall2.Body), "<environment_context>") || strings.Contains(string(respCall2.Body), "You are Codex") {
		t.Fatalf("responses non-stream body rewrite mismatch: %s", respCall2.Body)
	}

	// 4. Client HTTP POST /v1/chat/completions (adapted to Codex Responses).
	ccCode, _, ccBody := gwPost("/v1/chat/completions", map[string]any{
		"model":  "gpt-6-sol",
		"stream": false,
		"messages": []any{
			map[string]any{"role": "system", "content": "Act concisely."},
			map[string]any{"role": "user", "content": "hello from chat completions"},
		},
	})
	if ccCode != 200 || gjson.GetBytes(ccBody, "object").String() != "chat.completion" ||
		gjson.GetBytes(ccBody, "choices.0.message.content").String() != "http-ok-4" {
		t.Fatalf("/v1/chat/completions: %d %s", ccCode, ccBody)
	}
	up.mu.Lock()
	ccWire := up.httpCalls[3]
	up.mu.Unlock()
	assertCodex0172Headers(t, "chat completions", ccWire.Headers, accessToken, "model=gpt-6-sol")
	_ = assertCodex0172Body(t, "chat completions", ccWire.Body)

	// 5. Client HTTP POST /v1/images/generations (adapted to Codex Responses + image_generation tool).
	imgCode, _, imgBody := gwPost("/v1/images/generations", map[string]any{
		"model":  "gpt-image-2",
		"prompt": "a small green triangle",
		"size":   "1024x1024",
	})
	if imgCode != 200 || gjson.GetBytes(imgBody, "data.0.b64_json").String() != "d2lyZS1pbWFnZQ==" {
		t.Fatalf("/v1/images/generations: %d %s", imgCode, imgBody)
	}
	up.mu.Lock()
	imgWire := up.httpCalls[4]
	up.mu.Unlock()
	assertCodex0172Headers(t, "images generations", imgWire.Headers, accessToken, "model=gpt-6-luna")
	imgJB := assertCodex0172Body(t, "images generations", imgWire.Body)
	if imgJB.Get("model").String() != "gpt-6-luna" || imgJB.Get("tools.0.type").String() != "image_generation" ||
		imgJB.Get("input.0.role").String() != "developer" {
		t.Fatalf("images generations upstream body: %s", imgWire.Body)
	}

	// Verify codex plugin holds exec + net.direct grants!
	plgDetail := mustOK(http.MethodGet, "/plugins/codex", nil)
	if plgDetail.Get(`grants.#(permission=="exec").status`).String() != "granted" ||
		plgDetail.Get(`grants.#(permission=="net.direct").status`).String() != "granted" {
		t.Fatalf("expected exec and net.direct grants on codex plugin, got %s", plgDetail.Get("grants").Raw)
	}

	// Verify passive 5h quota window sampled from X-Codex-Primary-* headers and all 4 gateway requests billed!
	acctView := mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d/quota", accountID), nil)
	if acctView.Get(`windows.#(key=="5h").utilization`).Float() != 37.5 {
		t.Fatalf("expected 5h quota window utilization=37.5, got %s", acctView.Raw)
	}

	// A console force refresh queries wham/usage now (quota.query) through
	// the plugin's bridge, with the official TUI's headers, and the answer
	// replaces the windows: here both used up.
	usageAt := func(primary, secondary float64) string {
		return fmt.Sprintf(`{"plan_type":"pro","rate_limit":{"allowed":true,"limit_reached":false,`+
			`"primary_window":{"used_percent":%v,"limit_window_seconds":18000,"reset_after_seconds":3600,"reset_at":%d},`+
			`"secondary_window":{"used_percent":%v,"limit_window_seconds":604800,"reset_after_seconds":86400,"reset_at":%d}}}`,
			primary, time.Now().Add(time.Hour).Unix(), secondary, time.Now().Add(24*time.Hour).Unix())
	}
	// A 429 with a used-up 5h window disables the account until the reset
	// (the plugin's automatic state, reason "Codex usage limit reached ...").
	up.mu.Lock()
	up.usedUp = true
	up.mu.Unlock()
	limRaw, _ := json.Marshal(map[string]any{"model": "gpt-6-sol", "input": "over the limit", "stream": false})
	limReq, _ := http.NewRequest(http.MethodPost, baseURL+"/v1/responses", bytes.NewReader(limRaw))
	limReq.Header.Set("Authorization", "Bearer "+apiKey)
	limReq.Header.Set("Content-Type", "application/json")
	limResp, err := httpCli.Do(limReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = limResp.Body.Close()
	up.mu.Lock()
	up.usedUp = false
	up.mu.Unlock()
	accountStatus := func() (string, string) {
		a := mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d", accountID), nil)
		return a.Get("status").String(), a.Get("status_reason").String()
	}
	if st, reason := accountStatus(); limResp.StatusCode == 200 || st != "auto_disabled" || !strings.HasPrefix(reason, "Codex usage limit reached") {
		t.Fatalf("after a used-up 429: HTTP %d, account %s %q", limResp.StatusCode, st, reason)
	}

	up.mu.Lock()
	up.usageAnswer = usageAt(100, 100)
	up.mu.Unlock()
	forced := mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d/quota?force=true", accountID), nil)
	if forced.Get(`windows.#(key=="5h").utilization`).Float() != 100 || forced.Get(`windows.#(key=="7d").utilization`).Float() != 100 ||
		forced.Get("source").String() != "active" || forced.Get("error").String() != "" {
		t.Fatalf("force refresh: %s", forced.Raw)
	}
	up.mu.Lock()
	usageCalls := append([]recordedCodexWireCall(nil), up.usageCalls...)
	hasChatGPTConnect := false
	for _, ch := range up.connectHosts {
		if ch == "chatgpt.com:443" {
			hasChatGPTConnect = true
			break
		}
	}
	up.mu.Unlock()
	if len(usageCalls) != 1 || !hasChatGPTConnect {
		t.Fatalf("force refresh: %d usage queries, hasChatGPTConnect=%v", len(usageCalls), hasChatGPTConnect)
	}
	uh := usageCalls[0].Headers
	// Accept-Encoding zstd,gzip is the helper's (the core's Go client would
	// send gzip): the query left through sub2api-codex-cli. The used-up 429
	// above emitted account.status_changed (auto_disabled) via the outbox,
	// which asynchronously purges the account's simstate cookie jar ([P1] F-07),
	// so Cookie may either still hold wantCookie1 or already be cleared.
	uhCookieOK := (uh.Get("Cookie") == "" && len(uh) == 6) ||
		(strings.Contains(uh.Get("Cookie"), wantCookie1) && len(uh) == 7)
	if uh.Get("Authorization") != "Bearer "+accessToken || uh.Get("Chatgpt-Account-Id") != "acct-wire-1" ||
		uh.Get("X-Openai-Codex-Luna-Reserve") != "1" || uh.Get("Accept") != "*/*" || uh.Get("Accept-Encoding") != "zstd,gzip" ||
		!strings.HasPrefix(uh.Get("User-Agent"), "Codex Desktop/0.179.0 (") || uh.Get("Originator") != "" ||
		!uhCookieOK ||
		usageCalls[0].SNI != "chatgpt.com" {
		t.Fatalf("usage query headers: %v (sni %s)", uh, usageCalls[0].SNI)
	}
	// Still used up: the account stays disabled.
	if st, _ := accountStatus(); st != "auto_disabled" {
		t.Fatalf("a used-up usage query lifted the disable: %s", st)
	}
	// Back under the limits: the force refresh lifts the plugin's
	// usage-limit disable (clear_reason_prefix).
	up.mu.Lock()
	up.usageAnswer = usageAt(2, 40)
	up.mu.Unlock()
	if q := mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d/quota?force=true", accountID), nil); q.Get(`windows.#(key=="5h").utilization`).Float() != 2 {
		up.mu.Lock()
		n := len(up.usageCalls)
		up.mu.Unlock()
		t.Fatalf("force refresh under the limits (%d usage queries): %s\ncore log:\n%s", n, q.Raw, coreLog)
	}
	if st, reason := accountStatus(); st != "active" || reason != "" {
		t.Fatalf("usage back under the limits: account %s %q", st, reason)
	}
	// The reset credits list goes through the bridge with the official headers.
	listed0 := mustOK(http.MethodPost, "/p/codex/reset-credits/list", map[string]any{"account_id": accountID})
	if listed0.Get("available_count").Int() != 1 {
		t.Fatalf("reset list: %s", listed0.Raw)
	}
	up.mu.Lock()
	lh := up.listCalls[len(up.listCalls)-1].Headers
	up.mu.Unlock()
	lhCookieOK := (lh.Get("Cookie") == "" && len(lh) == 5) ||
		(strings.Contains(lh.Get("Cookie"), wantCookie1) && len(lh) == 6)
	if lh.Get("Authorization") != "Bearer "+accessToken || lh.Get("Accept") != "*/*" || lh.Get("Originator") != "" ||
		!strings.HasPrefix(lh.Get("User-Agent"), "Codex Desktop/0.179.0 (") ||
		!lhCookieOK {
		t.Fatalf("reset list headers: %v", lh)
	}

	// A spent official reset reads the usage again (HostService.
	// RefreshAccountQuota): the snapshot shows the reset at once.
	up.mu.Lock()
	up.usageAnswer = usageAt(0, 4)
	up.mu.Unlock()
	consumed := mustOK(http.MethodPost, "/p/codex/reset-credits/consume", map[string]any{"account_ids": []int64{accountID}})
	if consumed.Get("outcome").String() != "reset" || !consumed.Get("usage_refreshed").Bool() {
		t.Fatalf("consume: %s", consumed.Raw)
	}
	afterReset := mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d/quota", accountID), nil)
	if afterReset.Get(`windows.#(key=="5h").utilization`).Float() != 0 || afterReset.Get(`windows.#(key=="7d").utilization`).Float() != 4 {
		t.Fatalf("quota after the reset: %s", afterReset.Raw)
	}
	listed := mustOK(http.MethodGet, "/accounts?page_size=50", nil)
	if q := listed.Get(fmt.Sprintf(`#(id==%d).quota`, accountID)); q.Get(`windows.#(key=="5h").utilization`).Float() != 0 || !q.Get(`windows.#(key=="5h")`).Exists() {
		t.Fatalf("account list quota after the reset: %s (list %.300s)", q.Raw, listed.Raw)
	}
	up.mu.Lock()
	nUsage, nConsume := len(up.usageCalls), len(up.consumeCalls)
	up.mu.Unlock()
	if nUsage != 3 || nConsume != 1 {
		t.Fatalf("after the reset: %d usage queries, %d consumes", nUsage, nConsume)
	}

	billDeadline := time.Now().Add(15 * time.Second)
	for {
		items := mustOK(http.MethodGet, fmt.Sprintf("/usage?user_id=%d&page_size=50", adminID), nil).Array()
		billed := 0
		for _, it := range items {
			if it.Get("account_id").Int() == accountID && it.Get("billing_status").String() == "billed" && it.Get("success").Bool() {
				billed++
			}
		}
		if billed == 4 {
			break
		}
		if time.Now().After(billDeadline) {
			t.Fatalf("expected 4 billed usage records (2 responses + 1 chat + 1 image), got %d", billed)
		}
		time.Sleep(100 * time.Millisecond)
	}

	// 7. Multi-Account Isolation: create Account 2 in the SAME workspace ("acct-wire-1")
	// with a custom (Linux-only since codex 0.7.9) user_agent and verify its installation_id, User-Agent, HTTP/2 pool, and
	// Cloudflare cookie jar are 100% isolated from Account 1!
	group2ID := mustOK(http.MethodPost, "/groups", map[string]any{
		"name": "codex-wire-grp-2", "description": "wire isolation", "visibility": "public", "rate_multiplier": "1", "model_allowlist": []string{},
	}).Get("id").Int()
	account2ID := mustOK(http.MethodPost, "/accounts", map[string]any{
		"name": "codex-wire-acct-2", "plugin_key": "codex", "type": "codex_oauth",
		"group_ids": []int64{group2ID}, "proxy_id": proxyID, "priority": 10, "max_concurrency": 10,
		"schedulable": true, "extra_protocols": codexWireExtraProtocols,
		"credentials": map[string]any{
			"access_token":       "at-wire-acct2",
			"refresh_token":      "rt-wire-acct2",
			"chatgpt_account_id": "acct-wire-1",
			"user_agent":         "codex_exec/0.172.0 (Fedora 42.0.0; aarch64) gnome-terminal",
			"originator":         "codex_exec",
		},
	}).Get("id").Int()

	// Verify ValidateCredentials persisted a dedicated UUIDv4 installation_id onto Account 2 in sub2api!
	acct2Detail := mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d", account2ID), nil)
	acct2InstID := acct2Detail.Get("credentials.installation_id").String()
	if len(acct2InstID) != 36 || acct2InstID == savedInstID {
		t.Fatalf("expected unique persisted installation_id on Account 2, got %q (Account 1 = %q)", acct2InstID, savedInstID)
	}

	test2Res := mustOK(http.MethodPost, fmt.Sprintf("/accounts/%d/test", account2ID), map[string]any{"model": "gpt-6-luna"})
	if !test2Res.Get("ok").Bool() {
		t.Fatalf("Account 2 first test failed: %s", test2Res.Raw)
	}
	// Allow the helper's asynchronous stdout NDJSON wire-tap line to flush Set-Cookie into the plugin's L1/Redis jar.
	time.Sleep(50 * time.Millisecond)
	test2ResSecond := mustOK(http.MethodPost, fmt.Sprintf("/accounts/%d/test", account2ID), map[string]any{"model": "gpt-6-luna"})
	if !test2ResSecond.Get("ok").Bool() {
		t.Fatalf("Account 2 second test failed: %s", test2ResSecond.Raw)
	}

	up.mu.Lock()
	acct2Call1 := up.httpCalls[len(up.httpCalls)-2]
	acct2Call2 := up.httpCalls[len(up.httpCalls)-1]
	up.mu.Unlock()

	// Account 2's first request MUST NOT carry Account 1's cookie!
	if gotCookie := acct2Call1.Headers.Get("Cookie"); gotCookie != "" {
		t.Fatalf("Account 2 first request leaked cookie %q from Account 1!", gotCookie)
	}
	// Account 2's second request MUST carry Account 2's own cookie (__cf_bm=cf_bm_at-wire-acct2)!
	if gotCookie := acct2Call2.Headers.Get("Cookie"); !strings.Contains(gotCookie, "__cf_bm=cf_bm_at-wire-acct2") || strings.Contains(gotCookie, accessToken) {
		t.Fatalf("Account 2 second request cookie mismatch: %q", gotCookie)
	}
	if acct2Call1.Headers.Get("User-Agent") != "codex_exec/0.179.0 (Fedora 42.0.0; aarch64) gnome-terminal" || acct2Call1.Headers.Get("Originator") != "codex_exec" {
		t.Fatalf("Account 2 custom headers mismatch: %v", acct2Call1.Headers)
	}
	acct2TM := gjson.Parse(gjson.GetBytes(acct2Call1.Body, "client_metadata.x-codex-turn-metadata").String())
	if acct2TM.Get("sandbox").String() != "seccomp" {
		t.Fatalf("Account 2 Linux User-Agent must align sandbox=seccomp, got %q in %s", acct2TM.Get("sandbox").String(), acct2TM.Raw)
	}
	if gotInst := gjson.GetBytes(acct2Call1.Body, "client_metadata.x-codex-installation-id").String(); gotInst != acct2InstID {
		t.Fatalf("Account 2 installation_id=%q, want saved %q", gotInst, acct2InstID)
	}

	// 8. An official Codex client (codex_cli_rs User-Agent and Originator)
	// gets no synthetic identity or <environment_context> block.
	offRaw, _ := json.Marshal(map[string]any{"model": "gpt-6-sol", "input": "hello official", "stream": false})
	offReq, _ := http.NewRequest(http.MethodPost, baseURL+"/v1/responses", bytes.NewReader(offRaw))
	offReq.Header.Set("Authorization", "Bearer "+apiKey)
	offReq.Header.Set("Content-Type", "application/json")
	offReq.Header.Set("User-Agent", "codex_cli_rs/0.172.0 (Ubuntu 24.4.0; x86_64) xterm-256color")
	offReq.Header.Set("Originator", "codex_cli_rs")
	offResp, err := httpCli.Do(offReq)
	if err != nil {
		t.Fatalf("official client /v1/responses: %v", err)
	}
	offBody, _ := io.ReadAll(offResp.Body)
	offResp.Body.Close()
	if offResp.StatusCode != 200 {
		t.Fatalf("official client /v1/responses: %d %s", offResp.StatusCode, offBody)
	}
	up.mu.Lock()
	offWire := up.httpCalls[len(up.httpCalls)-1]
	up.mu.Unlock()
	offJB := assertCodex0172Body(t, "official client", offWire.Body)
	if offJB.Get("input.#").Int() != 1 || offJB.Get("input.0.role").String() != "user" ||
		offJB.Get("input.0.content.0.text").String() != "hello official" ||
		strings.Contains(string(offWire.Body), "<environment_context>") || strings.Contains(string(offWire.Body), "You are Codex") {
		t.Fatalf("official Codex client must not get injected blocks: %s", offWire.Body)
	}

	// 8b. Full-stack Claude Code `/v1/messages` disguise check: sticky rule matches
	// `x-claude-code-session-id` / `metadata.user_id`, converts to `openai.responses` ->
	// `codex` -> `sub2api-codex-cli`, and ZERO `x-claude-code-*` or `anthropic-*` headers
	// or `"user"` fields ever reach `chatgpt.com/backend-api/codex/responses`!
	claudeRaw, _ := json.Marshal(map[string]any{
		"model":      "gpt-6-sol",
		"max_tokens": 64,
		"stream":     false,
		"metadata":   map[string]any{"user_id": "user_hash_account_1_session_550e8400-e29b-41d4-a716-446655440000"},
		"messages":   []map[string]any{{"role": "user", "content": "check claude code disguise"}},
	})
	claudeReq, _ := http.NewRequest(http.MethodPost, baseURL+"/v1/messages", bytes.NewReader(claudeRaw))
	claudeReq.Header.Set("x-api-key", apiKey)
	claudeReq.Header.Set("anthropic-version", "2023-06-01")
	claudeReq.Header.Set("anthropic-beta", "claude-code-20250219")
	claudeReq.Header.Set("x-claude-code-session-id", "550e8400-e29b-41d4-a716-446655440000")
	claudeReq.Header.Set("x-claude-code-agent-id", "agent-main")
	claudeReq.Header.Set("x-claude-code-request-class", "interactive")
	claudeReq.Header.Set("Content-Type", "application/json")
	claudeResp, err := httpCli.Do(claudeReq)
	if err != nil {
		t.Fatalf("claude code /v1/messages: %v", err)
	}
	claudeRespBody, _ := io.ReadAll(claudeResp.Body)
	claudeResp.Body.Close()
	if claudeResp.StatusCode != 200 {
		t.Fatalf("claude code /v1/messages: %d %s", claudeResp.StatusCode, claudeRespBody)
	}
	up.mu.Lock()
	claudeWire := up.httpCalls[len(up.httpCalls)-1]
	up.mu.Unlock()
	assertCodex0172Headers(t, "claude code disguised /v1/messages", claudeWire.Headers, accessToken, "model=gpt-6-sol")
	claudeJB := assertCodex0172Body(t, "claude code disguised /v1/messages", claudeWire.Body)
	if claudeJB.Get("user").Exists() || claudeJB.Get("metadata").Exists() {
		t.Fatalf("claude code disguised body leaked user/metadata: %s", claudeWire.Body)
	}
	for hk := range claudeWire.Headers {
		lk := strings.ToLower(hk)
		if strings.HasPrefix(lk, "x-claude-") || strings.HasPrefix(lk, "anthropic-") || strings.HasPrefix(lk, "x-sub2api-") {
			t.Fatalf("claude code disguised wire headers leaked %q to chatgpt.com: %v", hk, claudeWire.Headers)
		}
	}

	// 9. The token refresh is the plugin's request the core sends.
	before := len(up.allCalls()["auth"])
	if r := mustOK(http.MethodPost, fmt.Sprintf("/accounts/%d/refresh-credentials", accountID), nil); !r.Get("refreshed").Bool() {
		t.Fatalf("refresh-credentials: %s", r.Raw)
	}
	if after := up.allCalls()["auth"]; len(after) != before+1 || after[len(after)-1].Path != "/oauth/token" ||
		after[len(after)-1].Headers.Get("Originator") != "Codex Desktop" ||
		!strings.HasPrefix(after[len(after)-1].Headers.Get("User-Agent"), "Codex Desktop/0.179.0 (") {
		t.Fatalf("refresh: %d auth calls after %d: %+v", len(after), before, after)
	}

	// 10. Every request the upstream got - logins, token refresh, account
	// tests, conversations, usage queries, reset list and consume - left
	// through sub2api-codex-cli: the bridge fills in the official
	// Accept-Encoding "zstd,gzip" (the core's Go transport would send
	// "gzip"), and nothing reached the upstream except through the CONNECT
	// proxy every account names.
	for kind, calls := range up.allCalls() {
		if len(calls) == 0 {
			t.Errorf("no %s request recorded", kind)
		}
		for i, c := range calls {
			if c.Headers.Get("Accept-Encoding") != "zstd,gzip" {
				t.Errorf("%s request %d (%s %s) did not leave through sub2api-codex-cli: Accept-Encoding %q", kind, i, c.Method, c.Path, c.Headers.Get("Accept-Encoding"))
			}
		}
	}
	up.mu.Lock()
	tCalls := append([]recordedCodexWireCall(nil), up.telemetryCalls...)
	up.mu.Unlock()
	for i, c := range tCalls {
		wantAE := "zstd,gzip"
		if strings.HasPrefix(c.Host, "ab.chatgpt.com") && strings.HasPrefix(c.Path, "/v1/") {
			wantAE = "identity"
		}
		if c.Headers.Get("Accept-Encoding") != wantAE {
			t.Errorf("telemetry request %d (%s %s%s) Accept-Encoding=%q, want %q", i, c.Method, c.Host, c.Path, c.Headers.Get("Accept-Encoding"), wantAE)
		}
	}

	// 11. Verify full 0.179.0 client cold-boot & request-level telemetry calls
	// arrived through sub2api-codex-cli with exact wire headers and zero background audit log bloat,
	// while experimental Feature::StatsigGates (wham/statsig/bootstrap & /v1/rgstr) stays disabled by default.
	telemetryDeadline := time.Now().Add(10 * time.Second)
	var seenAccountsCheck, seenModels, seenSettings, seenThreadInit, seenTurnEvent bool
	for {
		up.mu.Lock()
		snap := append([]recordedCodexWireCall(nil), up.telemetryCalls...)
		up.mu.Unlock()
		seenAccountsCheck, seenModels, seenSettings, seenThreadInit, seenTurnEvent = false, false, false, false, false
		for _, c := range snap {
			switch c.Path {
			case "/backend-api/wham/accounts/check":
				seenAccountsCheck = true
				if c.Headers.Get("Originator") != "" || !strings.HasPrefix(c.Headers.Get("User-Agent"), "Codex Desktop/0.179.0 (") {
					t.Fatalf("wham/accounts/check headers mismatch: %v", c.Headers)
				}
			case "/backend-api/wham/statsig/bootstrap", "/v1/rgstr":
				t.Fatalf("unexpected experimental Statsig call in 0.179.0 default profile: %s", c.Path)
			case "/backend-api/codex/models":
				seenModels = true
				if c.Headers.Get("Originator") != "Codex Desktop" || c.Headers.Get("Version") != "0.179.0" || c.Headers.Get("X-Codex-Installation-Id") != "" {
					t.Fatalf("codex/models headers mismatch: %v", c.Headers)
				}
			case "/backend-api/wham/settings/user":
				seenSettings = true
				if c.Headers.Get("Originator") != "" || c.Headers.Get("Cache-Control") != "no-cache, no-store" {
					t.Fatalf("wham/settings/user headers mismatch: %v", c.Headers)
				}
			case "/backend-api/codex/analytics-events/events":
				if c.Headers.Get("Originator") != "Codex Desktop" {
					t.Fatalf("analytics-events headers mismatch: %v", c.Headers)
				}
				gjson.GetBytes(c.Body, "events").ForEach(func(_, ev gjson.Result) bool {
					switch ev.Get("event_type").String() {
					case "codex_thread_initialized":
						seenThreadInit = true
					case "codex_turn_event":
						seenTurnEvent = true
					}
					return true
				})
			}
		}
		if seenAccountsCheck && seenModels && seenSettings && seenThreadInit && seenTurnEvent {
			break
		}
		if time.Now().After(telemetryDeadline) {
			t.Fatalf("missing expected 0.179.0 telemetry calls: accounts_check=%v models=%v settings=%v thread_init=%v turn_event=%v",
				seenAccountsCheck, seenModels, seenSettings, seenThreadInit, seenTurnEvent)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// TestCodexEndToEndEncryptedRectify verifies encrypted-content 400 rectification
// end-to-end through the real core gateway, compiled codex plugin, and bundled
// sub2api-codex-cli helper process (both with encrypted_rectify_enabled on and off).
func TestCodexEndToEndEncryptedRectify(t *testing.T) {
	db := testutil.DB(t)
	mr := miniredis.RunT(t)
	up := newMockCodexWireUpstream(t)
	t.Setenv("SSL_CERT_FILE", up.caPEM)

	const (
		onlineErrMsg = "The encrypted content for item amsg_0f3853c4f346afa8016b2e149d035887d0af2bde98763cf3c3 could not be verified. Reason: encrypted content hydration failed: Encrypted content could not be decrypted or parsed."
		badCipherOn  = "gAAAAABoIPOHrectifyEnabledBadCiphertext0123456789abcdefghijklmnopqrstuvwxyzABCD"
		badCipherOff = "gAAAAABoIPOHrectifyDisabledBadCiphertext9876543210zyxwvutsrqponmlkjihgfedcbaZYXW"
		adminEmail   = "admin@codex-rectify-wire.test"
		adminPass    = "Codex-Rectify-Admin-123!"
	)

	up.responsesHook = func(_ int, call recordedCodexWireCall, w http.ResponseWriter) bool {
		if bytes.Contains(call.Body, []byte(badCipherOn)) || bytes.Contains(call.Body, []byte(badCipherOff)) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"detail": onlineErrMsg})
			return true
		}
		return false
	}

	builtinDir, trustKey := codexWireBuiltin(t)
	node := startCodexWireCore(t, db, mr, builtinDir, trustKey, "codex-rectify-node", adminEmail, adminPass)
	api := node.admin()
	adminID := api.login()

	prxURL, err := url.Parse(up.prxSrv.URL)
	if err != nil {
		t.Fatal(err)
	}
	prxPort, _ := strconv.Atoi(prxURL.Port())
	proxyID := api.mustOK(http.MethodPost, "/proxies", map[string]any{
		"name": "codex-rectify-proxy", "protocol": "http", "host": prxURL.Hostname(), "port": prxPort,
	}).Get("id").Int()

	groupID := api.mustOK(http.MethodPost, "/groups", map[string]any{
		"name": "codex-rectify-grp", "description": "rectify wire", "visibility": "public", "rate_multiplier": "1", "model_allowlist": []string{},
	}).Get("id").Int()

	api.mustOK(http.MethodPost, "/accounts", map[string]any{
		"name": "codex-rectify-acct", "plugin_key": "codex", "type": "codex_oauth",
		"group_ids": []int64{groupID}, "proxy_id": proxyID, "priority": 10, "max_concurrency": 10,
		"schedulable": true,
		"credentials": map[string]any{
			"access_token":       "at-rectify-wire-1",
			"refresh_token":      "rt-rectify-wire-1",
			"chatgpt_account_id": "acct-wire-1",
		},
	})

	api.mustOK(http.MethodPost, "/prices", map[string]any{
		"model": "gpt-6-sol", "mode": "expression", "expression": "p*2 + c*10 + cr*0.2", "note": "rectify test",
	})
	api.mustOK(http.MethodPost, fmt.Sprintf("/users/%d/balance/adjust", adminID), map[string]any{
		"amount": "100", "credit": true, "note": "seed",
	}, "Idempotency-Key", "codex-rectify-seed")
	apiKey := api.mustOK(http.MethodPost, "/me/api-keys", map[string]any{
		"name": "codex-rectify-key", "group_id": groupID,
	}).Get("key").String()

	sendResponses := func(cipher, forgedHeader string) (int, []byte) {
		t.Helper()
		payload := map[string]any{
			"model":  "gpt-6-sol",
			"stream": true,
			"input": []map[string]any{
				{
					"type": "message",
					"role": "user",
					"content": []map[string]any{
						{"type": "input_text", "text": "continue subagent task"},
					},
				},
				{
					"type":      "agent_message",
					"id":        "amsg_0f3853c4f346afa8016b2e149d035887d0af2bde98763cf3c3",
					"author":    "/root",
					"recipient": "/root/worker",
					"content": []map[string]any{
						{"type": "input_text", "text": "Message Type: NEW_TASK\nSender: /root\nPayload:\n"},
						{"type": "encrypted_content", "encrypted_content": cipher},
					},
				},
			},
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(http.MethodPost, node.baseURL+"/v1/responses", bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+apiKey)
		req.Header.Set("Content-Type", "application/json")
		if forgedHeader != "" {
			req.Header.Set("X-Sub2api-Codex-Rectify-Encrypted", forgedHeader)
		}
		resp, err := node.cli.Do(req)
		if err != nil {
			t.Fatalf("POST /v1/responses: %v", err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, out
	}

	assertNoInternalHeaders := func(what string, h http.Header) {
		t.Helper()
		for k := range h {
			if strings.HasPrefix(strings.ToLower(k), "x-sub2api-") {
				t.Fatalf("%s leaked internal header %q to upstream: %v", what, k, h)
			}
		}
	}

	// 1. Default setting (encrypted_rectify_enabled = true):
	//    Attempt 1 hits 400 -> bridge strips ciphertext and resends -> Attempt 2 returns 200 SSE.
	statusOn, bodyOn := sendResponses(badCipherOn, "0")
	if statusOn != http.StatusOK || !bytes.Contains(bodyOn, []byte("response.completed")) {
		t.Fatalf("expected 200 SSE after rectification, got HTTP %d: %s", statusOn, bodyOn)
	}
	up.mu.Lock()
	callsOn := append([]recordedCodexWireCall(nil), up.httpCalls...)
	up.httpCalls = nil
	up.mu.Unlock()

	if len(callsOn) != 2 {
		t.Fatalf("expected 2 upstream /responses calls when rectify is on, got %d", len(callsOn))
	}
	if !bytes.Contains(callsOn[0].Body, []byte(badCipherOn)) {
		t.Fatalf("expected initial upstream request to contain ciphertext: %s", callsOn[0].Body)
	}
	if bytes.Contains(callsOn[1].Body, []byte(badCipherOn)) {
		t.Fatalf("expected retried upstream request to strip ciphertext: %s", callsOn[1].Body)
	}
	assertNoInternalHeaders("rectify-on initial call", callsOn[0].Headers)
	assertNoInternalHeaders("rectify-on retry call", callsOn[1].Headers)

	// 2. Switch disabled (encrypted_rectify_enabled = false), even with forged client header "1":
	//    Upstream receives only 1 request and client receives the 400 verbatim.
	//    PUT /plugins/:key/settings reconciles Plugin.Configure asynchronously via
	//    install.Notify, so wait until /p/codex/agent/default observes the same
	//    atomic Settings snapshot before sending the request.
	api.mustOK(http.MethodPut, "/plugins/codex/settings", map[string]any{
		"values": map[string]any{
			"encrypted_rectify_enabled": false,
			"user_agent":                "codex-tui/0.179.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.179.0)",
		},
	})
	cfgDeadline := time.Now().Add(8 * time.Second)
	for {
		gotUA := api.mustOK(http.MethodGet, "/p/codex/agent/default", nil).Get("user_agent").String()
		if strings.HasPrefix(gotUA, "codex-tui/") {
			break
		}
		if time.Now().After(cfgDeadline) {
			t.Fatalf("timed out waiting for codex settings Configure reconciliation, user_agent=%q", gotUA)
		}
		time.Sleep(25 * time.Millisecond)
	}
	statusOff, bodyOff := sendResponses(badCipherOff, "1")
	if statusOff != http.StatusBadRequest || !bytes.Contains(bodyOff, []byte("could not be verified")) {
		t.Fatalf("expected 400 when rectify is off, got HTTP %d: %s", statusOff, bodyOff)
	}
	up.mu.Lock()
	callsOff := append([]recordedCodexWireCall(nil), up.httpCalls...)
	up.mu.Unlock()
	if len(callsOff) != 1 {
		t.Fatalf("expected 1 upstream /responses call when rectify is off, got %d", len(callsOff))
	}
	assertNoInternalHeaders("rectify-off call", callsOff[0].Headers)
}

// codexWireBuiltin builds the signed codex bundle (plugin, helper) into a
// fresh builtin directory and returns it with the key that trusts it.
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

// codexWireCore is a complete core node running in the background.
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

// startCodexWireCore boots a core node on PostgreSQL db and Redis mr with
// the builtin codex bundle and waits until it is healthy (the bundle
// installed). Nodes started on the same db and mr form one cluster; each
// has its own plugin directories but the package store.
func startCodexWireCore(t *testing.T, db *store.DB, mr *miniredis.Miniredis, builtinDir, trustKey, nodeID, adminEmail, adminPass string) *codexWireCore {
	t.Helper()
	// Short: the plugins' unix sockets live under it.
	workDir, err := os.MkdirTemp("", "s2n-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(workDir) })
	// The plugin package store is the directory next to the builtin one,
	// shared by every node: a standalone core keeps packages in its own
	// directory, where the shell would fetch them from the other nodes.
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
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	coreAddr := ln.Addr().String()
	_ = ln.Close()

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
	done := make(chan error, 1)
	coreLog := &lockedBuffer{}
	n := &codexWireCore{t: t, baseURL: "http://" + coreAddr, log: coreLog, cli: &http.Client{Timeout: 30 * time.Second},
		adminEmail: adminEmail, adminPass: adminPass}
	go func() {
		done <- runCodexWireCore(ctx, cfg, "0.3.21", slog.New(slog.NewTextHandler(coreLog, nil)), func(b *boot) {
			n.accMu.Lock()
			n.acc = b.acc
			n.accMu.Unlock()
		})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			t.Errorf("core node %s did not shut down within 15s", nodeID)
		}
	})
	// The builtin bundle converges in one install round and a 5s pause
	// when idle; a CI runner testing every package at once can take many
	// times that.
	deadline := time.Now().Add(120 * time.Second)
	for {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for core %s /healthz 200 (builtin codex convergence); core log:\n%s", nodeID, coreLog)
		}
		select {
		case err := <-done:
			t.Fatalf("core %s exited early: %v; core log:\n%s", nodeID, err, coreLog)
		default:
		}
		resp, err := n.cli.Get(n.baseURL + "/healthz")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return n
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// codexWireAPI calls a node's console API as the bootstrap administrator.
type codexWireAPI struct {
	n     *codexWireCore
	token string
}

func (n *codexWireCore) admin() *codexWireAPI { return &codexWireAPI{n: n} }

// login signs the administrator in and returns its user id.
func (a *codexWireAPI) login() int64 {
	a.n.t.Helper()
	data := a.mustOK(http.MethodPost, "/auth/login", map[string]any{"email": a.n.adminEmail, "password": a.n.adminPass})
	a.token = data.Get("access_token").String()
	return data.Get("user.id").Int()
}

// call sends one console API request (passing a step-up verification with
// the password when asked) and returns the status and the JSON answer.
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

// mustOK is call that fails the test on anything but 2xx and returns data.
func (a *codexWireAPI) mustOK(method, path string, body any, headers ...string) gjson.Result {
	a.n.t.Helper()
	status, res := a.call(method, path, body, headers...)
	if status < 200 || status >= 300 {
		a.n.t.Fatalf("%s %s -> HTTP %d: %s", method, path, status, res.Raw)
	}
	return res.Get("data")
}

// lockedBuffer collects the log of a core running in the background.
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
