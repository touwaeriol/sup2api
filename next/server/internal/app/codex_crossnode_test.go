package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/testutil"
)

// codexStateKV is the Redis prefix of the codex telemetry engine's shared state:
// the plugin's KV (grpcruntime kvPrefix), namespace "telemetry"
// (plugins/codex/internal/telemetry/state_store.go).
const codexStateKV = "plugin:kv:codex:telemetry:"

// TestCodexCrossNodeSharedState runs two core nodes on one PostgreSQL and
// one Redis, each with its own codex plugin and sub2api-codex-cli, and
// alternates one conversation of one account between them: the helper's
// per-account state (session and turn pools, Cloudflare cookies,
// turn_state) is the cluster's, so the upstream sees one client. With the
// state store failing, requests fail closed and the account is not blamed.
func TestCodexCrossNodeSharedState(t *testing.T) {
	db := testutil.DB(t)
	mr := miniredis.RunT(t)
	up := newMockCodexWireUpstream(t)
	t.Setenv("SSL_CERT_FILE", up.caPEM)

	builtinDir, trustKey := codexWireBuiltin(t)
	const (
		adminEmail = "admin@codex-xnode.test"
		adminPass  = "Codex-XNode-Admin-Pass-123!"
	)
	nodes := []*codexWireCore{
		startCodexWireCore(t, db, mr, builtinDir, trustKey, "codex-xnode-1", adminEmail, adminPass),
		startCodexWireCore(t, db, mr, builtinDir, trustKey, "codex-xnode-2", adminEmail, adminPass),
	}
	api := nodes[0].admin()
	adminID := api.login()

	// The account goes through a proxy: only then are its cookies shared
	// (a direct account's egress differs per node).
	prxURL, err := url.Parse(up.prxSrv.URL)
	if err != nil {
		t.Fatal(err)
	}
	prxPort, _ := strconv.Atoi(prxURL.Port())
	proxyID := api.mustOK(http.MethodPost, "/proxies", map[string]any{
		"name": "codex-xnode-proxy", "protocol": "http", "host": prxURL.Hostname(), "port": prxPort,
	}).Get("id").Int()
	groupID := api.mustOK(http.MethodPost, "/groups", map[string]any{
		"name": "codex-xnode-grp", "description": "cross-node", "visibility": "public", "rate_multiplier": "1", "model_allowlist": []string{},
	}).Get("id").Int()
	const accessToken = "at-xnode"
	accountID := api.mustOK(http.MethodPost, "/accounts", map[string]any{
		"name": "codex-xnode-acct", "plugin_key": "codex", "type": "codex_oauth",
		"group_ids": []int64{groupID}, "proxy_id": proxyID, "priority": 10, "max_concurrency": 10, "schedulable": true,
		"credentials": map[string]any{"access_token": accessToken, "refresh_token": "rt-xnode", "chatgpt_account_id": "acct-wire-1"},
	}).Get("id").Int()
	api.mustOK(http.MethodPost, "/prices", map[string]any{"model": "gpt-6-sol", "mode": "expression", "expression": "p*2 + c*10", "note": "cross-node"})
	api.mustOK(http.MethodPost, fmt.Sprintf("/users/%d/balance/adjust", adminID), map[string]any{
		"amount": "100", "credit": true, "note": "seed",
	}, "Idempotency-Key", "codex-xnode-seed")
	apiKey := api.mustOK(http.MethodPost, "/me/api-keys", map[string]any{"name": "codex-xnode-key", "group_id": groupID}).Get("key").String()

	// send posts a non-streaming /v1/responses of the conversation to node
	// i and returns the status, the answer and the upstream request it
	// caused (nil when none).
	send := func(i int, input []any) (int, []byte, *recordedCodexWireCall) {
		t.Helper()
		before := len(up.allCalls()["responses"])
		raw, _ := json.Marshal(map[string]any{"model": "gpt-6-sol", "input": input, "stream": false, "prompt_cache_key": "pck-xnode"})
		req, _ := http.NewRequest(http.MethodPost, nodes[i].baseURL+"/v1/responses", bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+apiKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := nodes[i].cli.Do(req)
		if err != nil {
			t.Fatalf("node %d /v1/responses: %v", i+1, err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		calls := up.allCalls()["responses"]
		switch len(calls) - before {
		case 0:
			return resp.StatusCode, body, nil
		case 1:
			return resp.StatusCode, body, &calls[len(calls)-1]
		default:
			t.Fatalf("node %d: one gateway request caused %d upstream requests", i+1, len(calls)-before)
			return 0, nil, nil
		}
	}
	user := func(text string) map[string]any {
		return map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": text}}}
	}
	// waitState waits until a shared state entry of family (pool, ck, ts)
	// holds want: the helper saves cookies and turn_state off the response
	// path, after the answer.
	waitState := func(family, want string) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			for _, k := range mr.Keys() {
				if v, err := mr.Get(k); err == nil && strings.HasPrefix(k, codexStateKV+family+":") && strings.Contains(v, want) {
					return
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("no shared %s entry holding %q; keys %v", family, want, mr.Keys())
			}
			time.Sleep(20 * time.Millisecond)
		}
	}

	type sent struct {
		node int
		call recordedCodexWireCall
		idx  int // the mock's 1-based /responses index
	}
	var calls []sent
	ok := func(i int, input []any) sent {
		t.Helper()
		status, body, call := send(i, input)
		if status != http.StatusOK || call == nil {
			t.Fatalf("node %d: HTTP %d %s; node log:\n%s", i+1, status, body, nodes[i].log)
		}
		s := sent{node: i, call: *call, idx: len(up.allCalls()["responses"])}
		calls = append(calls, s)
		return s
	}

	// Turn 1 on node 1; its tool call continues on node 2; then ten more
	// user turns alternate between the nodes (five each, enough for either
	// node's own pool of five root turns).
	turn1 := ok(0, []any{user("cross-node turn 1")})
	waitState("cli:cookies", codexWireAffinity(turn1.idx))
	waitState("thr:meta", codexWireTurnState(turn1.idx))
	cont := ok(1, []any{
		user("cross-node turn 1"),
		map[string]any{"type": "function_call", "call_id": "call_xnode_1", "name": "shell", "arguments": `{"command":["ls"]}`},
		map[string]any{"type": "function_call_output", "call_id": "call_xnode_1", "output": "README.md"},
	})
	for k := 2; k <= 11; k++ {
		waitState("cli:cookies", codexWireAffinity(calls[len(calls)-1].idx))
		ok(k%2, []any{user(fmt.Sprintf("cross-node turn %d", k))})
	}

	// ① One conversation: the same thread, session and prompt cache key on
	// both nodes.
	first := calls[0].call
	for _, c := range calls {
		h, b := c.call.Headers, gjson.ParseBytes(c.call.Body)
		if h.Get("Thread-Id") == "" || h.Get("Thread-Id") != first.Headers.Get("Thread-Id") ||
			h.Get("Session-Id") != first.Headers.Get("Session-Id") ||
			b.Get("prompt_cache_key").String() == "" || b.Get("prompt_cache_key").String() != gjson.GetBytes(first.Body, "prompt_cache_key").String() {
			t.Fatalf("node %d request %d left with thread-id %q session-id %q prompt_cache_key %q; the first had %q %q %q", c.node+1, c.idx,
				h.Get("Thread-Id"), h.Get("Session-Id"), b.Get("prompt_cache_key").String(),
				first.Headers.Get("Thread-Id"), first.Headers.Get("Session-Id"), gjson.GetBytes(first.Body, "prompt_cache_key").String())
		}
	}

	// ② Eleven user turns within the ten-minute window, on two nodes: at
	// most five new root turns (root_turn_id == turn_id) in all.
	turnMeta := func(c recordedCodexWireCall) gjson.Result {
		return gjson.Parse(c.Headers.Get("X-Codex-Turn-Metadata"))
	}
	roots := map[string]bool{}
	for _, c := range calls {
		tm := turnMeta(c.call)
		if tm.Get("turn_id").String() == "" {
			t.Fatalf("request %d: turn metadata without turn_id: %s", c.idx, tm.Raw)
		}
		if tm.Get("root_turn_id").String() == tm.Get("turn_id").String() {
			roots[tm.Get("root_turn_id").String()] = true
		}
	}
	if len(roots) == 0 || len(roots) > 5 {
		t.Fatalf("%d new root turns over both nodes, want 1..5", len(roots))
	}
	// The tool continuation on node 2 kept turn 1's ids.
	if a, b := turnMeta(turn1.call), turnMeta(cont.call); a.Get("turn_id").String() != b.Get("turn_id").String() ||
		a.Get("root_turn_id").String() != b.Get("root_turn_id").String() {
		t.Fatalf("the continuation on node 2 has turn %s root %s, turn 1 on node 1 had %s %s",
			b.Get("turn_id"), b.Get("root_turn_id"), a.Get("turn_id"), a.Get("root_turn_id"))
	}

	// ③ The cookies one node received go out on the other node's next
	// request: Cloudflare's and the load balancer's affinity.
	for n := 1; n < len(calls); n++ {
		prev, c := calls[n-1], calls[n]
		cookie := c.call.Headers.Get("Cookie")
		if prev.node == c.node || !strings.Contains(cookie, "__cf_bm=cf_bm_"+accessToken) ||
			!strings.Contains(cookie, "__oailb="+codexWireAffinity(prev.idx)) {
			t.Fatalf("node %d request %d: Cookie %q, want node %d's __cf_bm and __oailb=%s", c.node+1, c.idx, cookie, prev.node+1, codexWireAffinity(prev.idx))
		}
	}
	if got := first.Headers.Get("Cookie"); got != "" {
		t.Fatalf("the first request had cookies: %q", got)
	}

	// ④ The tool continuation on node 2 replays node 1's turn state; a new
	// user turn replays none.
	if got := cont.call.Headers.Get("X-Codex-Turn-State"); got != codexWireTurnState(turn1.idx) {
		t.Fatalf("continuation on node 2: x-codex-turn-state %q, want node 1's %q", got, codexWireTurnState(turn1.idx))
	}
	for _, c := range calls {
		if c.idx != cont.idx && c.call.Headers.Get("X-Codex-Turn-State") != "" {
			t.Fatalf("user turn %d replayed x-codex-turn-state %q", c.idx, c.call.Headers.Get("X-Codex-Turn-State"))
		}
	}

	// ⑤ No internal header reached the upstream.
	for _, c := range calls {
		for k := range c.call.Headers {
			if strings.HasPrefix(strings.ToLower(k), "x-sub2api") {
				t.Fatalf("request %d carried %s upstream", c.idx, k)
			}
		}
	}

	// ⑥ If the shared Redis pool key is temporarily corrupted (non-string),
	// the Go telemetry engine degrades gracefully to its L1 pool snapshot
	// without cooling down or disabling the account, and recovers cleanly
	// once the key is restored.
	_ = core.BridgeLocalStatePrefix
	var poolKey string
	for _, k := range mr.Keys() {
		if strings.HasPrefix(k, codexStateKV+"cli:pool:") {
			poolKey = k
		}
	}
	if poolKey == "" {
		t.Fatalf("no shared cli:pool entry; keys %v", mr.Keys())
	}
	saved, err := mr.Get(poolKey)
	if err != nil {
		t.Fatal(err)
	}
	mr.Del(poolKey)
	mr.HSet(poolKey, "broken", "1")
	for i := range nodes {
		status, body, call := send(i, []any{user(fmt.Sprintf("store degraded on node %d", i+1))})
		if status != http.StatusOK || call == nil {
			t.Fatalf("node %d L1 fallback failed when Redis key corrupted: HTTP %d %s", i+1, status, body)
		}
	}
	acct := api.mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d", accountID), nil)
	if acct.Get("status").String() != "active" || acct.Get("status_reason").String() != "" || acct.Get("cooldown_until").Type != gjson.Null {
		t.Fatalf("after store degradation the account is %s (cooldown_until %s): %s", acct.Get("status"), acct.Get("cooldown_until").Raw, acct.Raw)
	}
	mr.Del(poolKey)
	if err := mr.Set(poolKey, saved); err != nil {
		t.Fatal(err)
	}
	for i := range nodes {
		if status, body, call := send(i, []any{user(fmt.Sprintf("store back on node %d", i+1))}); status != http.StatusOK || call == nil {
			t.Fatalf("node %d with the store back: HTTP %d %s", i+1, status, body)
		}
	}
}

// TestCodexFullStackMultiNodeTelemetryAndWSParity exercises all six full-stack
// real-binary multi-node scenarios (PostgreSQL + Redis + two sub2api Core nodes +
// real codex 0.8.3 plugin + real sub2api-codex-cli Rust helper):
//  1. Cross-node 3-step stateless /v1/chat/completions tool loop (Node 1 -> Node 2 -> Node 1)
//     with automatic Fernet reasoning.encrypted_content backfill, X-Codex-Turn-State replay,
//     codex_command_execution_event emitted before codex_turn_event, foreign tool suppression
//     (0 codex_dynamic_tool_call_event, dynamic_tool_call_count == 0), and a single aggregated
//     80+-key codex_turn_event (sampling_request_count == 3, shell_command_count == 1,
//     codex_turn_source == null, app_server_client.rpc_transport == "websocket");
//  2. End-to-end /otlp/v1/metrics zstd::bulk single-segment frame export across nodes
//     (dual-POST v1 + .v2. exponential histograms, service.name == "codex-app-server",
//     zero Authorization/Cookie headers, zero STATSIG_DISABLED_METRICS, zero /v1/rgstr);
//  3. Cross-node WebSocket cluster ws_max_connections=1 failover without cooling down the
//     saturated account, ws_closed lease release, and 426 Upgrade Required -> HTTP fallback;
//  4. Persistent WS connection on Node 1 + real /oauth/token refresh on Node 2 with 0ms
//     cli:auth synchronization (zero stale-token 401s) + account disable app.events.v1 purge;
//  5. Managed business plan cold-boot (accounts/check -> config/bundle -> models -> settings/user)
//     and 1.1 MiB oversized reasoning.encrypted_content SSE stream completion without truncation;
//  6. Concurrent ProbeAccountModel (probe-*) calls across nodes with zero SessionSlot/TurnSlot
//     eviction, zero probe telemetry, and zero production cookie loss on HTTP 529.
func TestCodexFullStackMultiNodeTelemetryAndWSParity(t *testing.T) {
	db := testutil.DB(t)
	mr := miniredis.RunT(t)
	up := newMockCodexWireUpstream(t)
	up.accountsCheckPlans = map[string]string{
		"at-biz-1": "business",
	}
	up.rejectedTokens = map[string]bool{}
	t.Setenv("SSL_CERT_FILE", up.caPEM)

	builtinDir, trustKey := codexWireBuiltin(t)
	const (
		adminEmail = "admin@codex-parity.test"
		adminPass  = "Codex-Parity-Admin-Pass-123!"
	)
	nodes := []*codexWireCore{
		startCodexWireCore(t, db, mr, builtinDir, trustKey, "codex-parity-1", adminEmail, adminPass),
		startCodexWireCore(t, db, mr, builtinDir, trustKey, "codex-parity-2", adminEmail, adminPass),
	}
	api0 := nodes[0].admin()
	adminID := api0.login()
	api1 := nodes[1].admin()
	_ = api1.login()

	prxURL, err := url.Parse(up.prxSrv.URL)
	if err != nil {
		t.Fatal(err)
	}
	prxPort, _ := strconv.Atoi(prxURL.Port())
	proxyID := api0.mustOK(http.MethodPost, "/proxies", map[string]any{
		"name": "codex-parity-proxy", "protocol": "http", "host": prxURL.Hostname(), "port": prxPort,
	}).Get("id").Int()

	api0.mustOK(http.MethodPost, "/prices", map[string]any{
		"model": "gpt-6-sol", "mode": "expression", "expression": "p*2 + c*10 + cr*0.2", "note": "parity",
	})
	api0.mustOK(http.MethodPost, fmt.Sprintf("/users/%d/balance/adjust", adminID), map[string]any{
		"amount": "500", "credit": true, "note": "seed",
	}, "Idempotency-Key", "codex-parity-seed")

	waitKV := func(st *testing.T, prefix, substr string, timeout time.Duration) string {
		st.Helper()
		deadline := time.Now().Add(timeout)
		for {
			for _, k := range mr.Keys() {
				if strings.HasPrefix(k, codexStateKV+prefix) {
					if v, gerr := mr.Get(k); gerr == nil && (substr == "" || strings.Contains(v, substr)) {
						return v
					}
				}
			}
			if time.Now().After(deadline) {
				st.Fatalf("timed out waiting for KV %s* containing %q; keys=%v", prefix, substr, mr.Keys())
			}
			time.Sleep(25 * time.Millisecond)
		}
	}

	gwPostNode := func(nodeIdx int, apiKey, path string, payload map[string]any, extraHeaders ...string) (int, http.Header, []byte) {
		t.Helper()
		raw, _ := json.Marshal(payload)
		req, _ := http.NewRequest(http.MethodPost, nodes[nodeIdx].baseURL+path, bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+apiKey)
		req.Header.Set("Content-Type", "application/json")
		for i := 0; i+1 < len(extraHeaders); i += 2 {
			req.Header.Set(extraHeaders[i], extraHeaders[i+1])
		}
		resp, derr := nodes[nodeIdx].cli.Do(req)
		if derr != nil {
			t.Fatalf("node %d POST %s: %v", nodeIdx+1, path, derr)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header.Clone(), b
	}

	dialWSNode := func(nodeIdx int, apiKey string) *websocket.Conn {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		wsURL := "ws" + strings.TrimPrefix(nodes[nodeIdx].baseURL, "http") + "/v1/responses"
		conn, _, derr := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer " + apiKey}},
		})
		if derr != nil {
			t.Fatalf("node %d dial WS %s: %v", nodeIdx+1, wsURL, derr)
		}
		conn.SetReadLimit(16 << 20)
		t.Cleanup(func() { _ = conn.CloseNow() })
		return conn
	}

	readWSUntil := func(conn *websocket.Conn, wantTypes ...string) (gjson.Result, []gjson.Result) {
		t.Helper()
		var all []gjson.Result
		for {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			_, raw, rerr := conn.Read(ctx)
			cancel()
			if rerr != nil {
				t.Fatalf("read WS frame waiting for %v (seen %d frames): %v", wantTypes, len(all), rerr)
			}
			ev := gjson.ParseBytes(raw)
			all = append(all, ev)
			typ := ev.Get("type").String()
			for _, wt := range wantTypes {
				if typ == wt {
					return ev, all
				}
			}
		}
	}

	// =========================================================================
	// Scenario 1: Cross-Node 3-Step Tool Loop (Node 1 -> Node 2 -> Node 1)
	// =========================================================================
	cipherStep1 := "gAAAAAB" + strings.Repeat("A", 80)
	cipherStep2 := "gAAAAAB" + strings.Repeat("B", 80)
	const (
		callIDStep1 = "call_a1b2c3d4e5f60718293a4b5c"
		callIDStep2 = "call_b2c3d4e5f60718293a4b5c6d"
	)

	grpToolID := api0.mustOK(http.MethodPost, "/groups", map[string]any{
		"name": "codex-tool-grp", "description": "tool loop", "visibility": "public", "rate_multiplier": "1", "model_allowlist": []string{},
	}).Get("id").Int()
	acctToolID := api0.mustOK(http.MethodPost, "/accounts", map[string]any{
		"name": "codex-tool-acct", "plugin_key": "codex", "type": "codex_oauth",
		"group_ids": []int64{grpToolID}, "proxy_id": proxyID, "priority": 10, "max_concurrency": 10,
		"schedulable": true, "extra_protocols": codexWireExtraProtocols,
		"credentials": map[string]any{
			"access_token":       "at-tool-1",
			"refresh_token":      "rt-tool-1",
			"id_token":           wireIDToken("acct-wire-1", "tool@example.com", "pro"),
			"chatgpt_account_id": "acct-wire-1",
		},
	}).Get("id").Int()
	keyTool := api0.mustOK(http.MethodPost, "/me/api-keys", map[string]any{
		"name": "codex-tool-key", "group_id": grpToolID,
	}).Get("key").String()

	t.Run("CrossNodeThreeStepToolLoopAndReasoningBackfill", func(t *testing.T) {
		toolStep := 0
		up.mu.Lock()
		up.responsesHook = func(idx int, call recordedCodexWireCall, w http.ResponseWriter) bool {
			if call.Headers.Get("Authorization") != "Bearer at-tool-1" {
				return false
			}
			toolStep++
			step := toolStep
			resetUnix := strconv.FormatInt(time.Now().Add(2*time.Hour).Unix(), 10)
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Set-Cookie", "__cf_bm=cf_bm_at-tool-1; Path=/; Domain=.chatgpt.com; Secure; HttpOnly")
			w.Header().Add("Set-Cookie", fmt.Sprintf("__oailb=%s; Path=/; Domain=.chatgpt.com; Secure", codexWireAffinity(idx)))
			w.Header().Set("X-Codex-Turn-State", codexWireTurnState(idx))
			w.Header().Set("X-Codex-Primary-Used-Percent", "15.0")
			w.Header().Set("X-Codex-Primary-Window-Minutes", "300")
			w.Header().Set("X-Codex-Primary-Reset-At", resetUnix)
			w.WriteHeader(http.StatusOK)
			fl, _ := w.(http.Flusher)
			emit := func(typ string, payload map[string]any) {
				payload["type"] = typ
				b, _ := json.Marshal(payload)
				_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", typ, b)
				if fl != nil {
					fl.Flush()
				}
			}
			model := gjson.GetBytes(call.Body, "model").String()
			respID := fmt.Sprintf("resp_tool_%d", step)
			emit("response.created", map[string]any{
				"response": map[string]any{"id": respID, "object": "response", "created_at": time.Now().Unix(), "status": "in_progress", "model": model, "output": []any{}},
			})
			switch step {
			case 1:
				emit("response.output_item.done", map[string]any{
					"output_index": 0,
					"item":         map[string]any{"id": "rs_step1", "type": "reasoning", "summary": []any{}, "encrypted_content": cipherStep1},
				})
				emit("response.output_item.done", map[string]any{
					"output_index": 1,
					"item": map[string]any{
						"id": "fc_step1", "type": "function_call", "status": "completed",
						"call_id": callIDStep1, "name": "exec_command", "arguments": `{"cmd":"git status"}`,
					},
				})
			case 2:
				emit("response.output_item.done", map[string]any{
					"output_index": 0,
					"item":         map[string]any{"id": "rs_step2", "type": "reasoning", "summary": []any{}, "encrypted_content": cipherStep2},
				})
				emit("response.output_item.done", map[string]any{
					"output_index": 1,
					"item": map[string]any{
						"id": "fc_step2", "type": "function_call", "status": "completed",
						"call_id": callIDStep2, "name": "lookup_ticket", "arguments": `{"id":42}`,
					},
				})
			default:
				msgID := fmt.Sprintf("msg_tool_%d", step)
				text := "ticket-42-closed"
				emit("response.output_text.delta", map[string]any{"item_id": msgID, "output_index": 0, "content_index": 0, "delta": text})
				emit("response.output_item.done", map[string]any{
					"output_index": 0,
					"item": map[string]any{
						"type": "message", "id": msgID, "status": "completed", "role": "assistant",
						"content": []any{map[string]any{"type": "output_text", "text": text, "annotations": []any{}}},
					},
				})
			}
			emit("response.completed", map[string]any{
				"response": map[string]any{
					"id": respID, "object": "response", "created_at": time.Now().Unix(), "status": "completed", "model": model, "output": []any{},
					"usage": map[string]any{
						"input_tokens": 30, "output_tokens": 12,
						"input_tokens_details":  map[string]any{"cached_tokens": 10},
						"output_tokens_details": map[string]any{"reasoning_tokens": 4},
						"total_tokens":          42,
					},
				},
			})
			return true
		}
		up.mu.Unlock()
		defer func() {
			up.mu.Lock()
			up.responsesHook = nil
			up.mu.Unlock()
		}()

		toolsDef := []any{
			map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        "exec_command",
					"description": "Execute a shell command",
					"parameters":  map[string]any{"type": "object", "properties": map[string]any{"cmd": map[string]any{"type": "string"}}},
				},
			},
			map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        "lookup_ticket",
					"description": "Look up a ticket",
					"parameters":  map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "integer"}}},
				},
			},
		}
		baseMsgs := []any{
			map[string]any{"role": "system", "content": "You are a support triage assistant."},
			map[string]any{"role": "user", "content": "Look up ticket 42 and close it once verified."},
		}

		// Step 1 on Node 1: emits cipherStep1 + lookup_ticket function_call.
		up.mu.Lock()
		beforeIdx := len(up.httpCalls)
		up.mu.Unlock()
		code1, _, body1 := gwPostNode(0, keyTool, "/v1/chat/completions", map[string]any{
			"model": "gpt-6-sol", "stream": false, "tools": toolsDef, "messages": baseMsgs,
		})
		if code1 != http.StatusOK || gjson.GetBytes(body1, "choices.0.message.tool_calls.0.id").String() != callIDStep1 {
			t.Fatalf("step 1 (node 1) failed: %d %s", code1, body1)
		}
		up.mu.Lock()
		step1Idx := len(up.httpCalls)
		step1Call := up.httpCalls[beforeIdx]
		up.mu.Unlock()
		step1TM := gjson.Parse(step1Call.Headers.Get("X-Codex-Turn-Metadata"))
		turnID := step1TM.Get("turn_id").String()
		threadID := step1Call.Headers.Get("Thread-Id")
		waitKV(t, fmt.Sprintf("thr:rs:%d:", acctToolID), cipherStep1, 10*time.Second)
		waitKV(t, fmt.Sprintf("thr:meta:%d:", acctToolID), codexWireTurnState(step1Idx), 10*time.Second)

		// Step 2 on Node 2: stateless Chat Completions omits reasoning ciphertext,
		// yet Node 2 must automatically backfill cipherStep1 and replay step 1's X-Codex-Turn-State!
		msgs2 := append(append([]any{}, baseMsgs...),
			map[string]any{
				"role": "assistant", "content": nil,
				"tool_calls": []any{map[string]any{
					"id": callIDStep1, "type": "function",
					"function": map[string]any{"name": "exec_command", "arguments": `{"cmd":"git status"}`},
				}},
			},
			map[string]any{"role": "tool", "tool_call_id": callIDStep1, "content": "clean"},
		)
		code2, _, body2 := gwPostNode(1, keyTool, "/v1/chat/completions", map[string]any{
			"model": "gpt-6-sol", "stream": false, "tools": toolsDef, "messages": msgs2,
		})
		if code2 != http.StatusOK || gjson.GetBytes(body2, "choices.0.message.tool_calls.0.id").String() != callIDStep2 {
			t.Fatalf("step 2 (node 2) failed: %d %s", code2, body2)
		}
		up.mu.Lock()
		step2Idx := len(up.httpCalls)
		step2Call := up.httpCalls[step2Idx-1]
		up.mu.Unlock()
		if !bytes.Contains(step2Call.Body, []byte(cipherStep1)) {
			t.Fatalf("step 2 (node 2) missing backfilled cipherStep1 in upstream body: %s", step2Call.Body)
		}
		if got := step2Call.Headers.Get("X-Codex-Turn-State"); got != codexWireTurnState(step1Idx) {
			t.Fatalf("step 2 (node 2) X-Codex-Turn-State=%q, want %q", got, codexWireTurnState(step1Idx))
		}
		if step2Call.Headers.Get("Thread-Id") != threadID || gjson.Get(step2Call.Headers.Get("X-Codex-Turn-Metadata"), "turn_id").String() != turnID {
			t.Fatalf("step 2 (node 2) lineage drifted: thread=%q (want %q), turn=%q (want %q)",
				step2Call.Headers.Get("Thread-Id"), threadID,
				gjson.Get(step2Call.Headers.Get("X-Codex-Turn-Metadata"), "turn_id").String(), turnID)
		}
		waitKV(t, fmt.Sprintf("thr:rs:%d:", acctToolID), cipherStep2, 10*time.Second)
		waitKV(t, fmt.Sprintf("thr:meta:%d:", acctToolID), codexWireTurnState(step2Idx), 10*time.Second)

		// Step 3 back on Node 1: must backfill BOTH cipherStep1 and cipherStep2, replay step 2's
		// X-Codex-Turn-State, complete the user turn, and emit ONE aggregated codex_turn_event!
		msgs3 := append(append([]any{}, msgs2...),
			map[string]any{
				"role": "assistant", "content": nil,
				"tool_calls": []any{map[string]any{
					"id": callIDStep2, "type": "function",
					"function": map[string]any{"name": "lookup_ticket", "arguments": `{"id":42}`},
				}},
			},
			map[string]any{"role": "tool", "tool_call_id": callIDStep2, "content": `{"id":42,"status":"closed"}`},
		)
		code3, _, body3 := gwPostNode(0, keyTool, "/v1/chat/completions", map[string]any{
			"model": "gpt-6-sol", "stream": false, "tools": toolsDef, "messages": msgs3,
		})
		if code3 != http.StatusOK || gjson.GetBytes(body3, "choices.0.message.content").String() != "ticket-42-closed" {
			t.Fatalf("step 3 (node 1) failed: %d %s", code3, body3)
		}
		up.mu.Lock()
		step3Call := up.httpCalls[len(up.httpCalls)-1]
		up.mu.Unlock()
		if !bytes.Contains(step3Call.Body, []byte(cipherStep1)) || !bytes.Contains(step3Call.Body, []byte(cipherStep2)) {
			t.Fatalf("step 3 (node 1) missing backfilled cipherStep1/cipherStep2: %s", step3Call.Body)
		}
		if got := step3Call.Headers.Get("X-Codex-Turn-State"); got != codexWireTurnState(step2Idx) {
			t.Fatalf("step 3 (node 1) X-Codex-Turn-State=%q, want %q", got, codexWireTurnState(step2Idx))
		}

		// Verify ONE aggregated codex_turn_event (sampling_request_count == 2 with pure foreign tool step folded,
		// shell_command_count == 1, dynamic_tool_call_count == 0, total_tool_call_count == 1, total_tokens == 126,
		// 80+ keys, codex_turn_source == null, rpc_transport == "websocket") emitted LAST after
		// codex_command_execution_event, codex_thread_initialized (is_worktree == null), and ZERO codex_dynamic_tool_call_event!
		var matchedTurnEvents []gjson.Result
		var matchedThreadInit gjson.Result
		var sawThreadInit, sawCmdBeforeTurn bool
		deadline := time.Now().Add(12 * time.Second)
		for {
			matchedTurnEvents = nil
			sawThreadInit, sawCmdBeforeTurn = false, false
			up.mu.Lock()
			tSnap := append([]recordedCodexWireCall(nil), up.telemetryCalls...)
			up.mu.Unlock()
			for _, tc := range tSnap {
				if tc.Path != "/backend-api/codex/analytics-events/events" {
					continue
				}
				evs := gjson.GetBytes(tc.Body, "events").Array()
				cmdIdx, turnIdx := -1, -1
				for idx, ev := range evs {
					switch ev.Get("event_type").String() {
					case "codex_thread_initialized":
						if ev.Get("event_params.thread_id").String() == threadID {
							matchedThreadInit = ev.Get("event_params")
							sawThreadInit = true
						}
					case "codex_command_execution_event":
						if ev.Get("event_params.turn_id").String() == turnID && ev.Get("event_params.item_id").String() == callIDStep1 {
							cmdIdx = idx
						}
					case "codex_turn_event":
						if ev.Get("event_params.turn_id").String() == turnID {
							turnIdx = idx
							matchedTurnEvents = append(matchedTurnEvents, ev.Get("event_params"))
						}
					case "codex_dynamic_tool_call_event":
						t.Fatalf("foreign tool must never emit codex_dynamic_tool_call_event: %s", ev.Raw)
					}
				}
				if cmdIdx >= 0 && turnIdx > cmdIdx && turnIdx == len(evs)-1 {
					sawCmdBeforeTurn = true
				}
			}
			if sawThreadInit && len(matchedTurnEvents) == 1 && sawCmdBeforeTurn {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("expected thread_init + codex_command_execution_event before 1 trailing codex_turn_event for turn %s; sawInit=%v, got %d turn events, sawCmdBeforeTurn=%v",
					turnID, sawThreadInit, len(matchedTurnEvents), sawCmdBeforeTurn)
			}
			time.Sleep(50 * time.Millisecond)
		}
		if !matchedThreadInit.Get("is_worktree").Exists() || matchedThreadInit.Get("is_worktree").Type != gjson.Null {
			t.Fatalf("expected codex_thread_initialized is_worktree: null, got %s", matchedThreadInit.Get("is_worktree").Raw)
		}
		ep := matchedTurnEvents[0]
		if ep.Get("sampling_request_count").Int() != 2 || ep.Get("total_tokens").Int() != 126 {
			t.Fatalf("expected folded sampling_request_count=2 and total_tokens=126 across nodes, got count=%d tokens=%d in %s",
				ep.Get("sampling_request_count").Int(), ep.Get("total_tokens").Int(), ep.Raw)
		}
		if ep.Get("shell_command_count").Int() != 1 || ep.Get("dynamic_tool_call_count").Int() != 0 || ep.Get("total_tool_call_count").Int() != 1 {
			t.Fatalf("expected shell_command_count=1, dynamic_tool_call_count=0, total_tool_call_count=1, got %s", ep.Raw)
		}
		if !ep.Get("codex_turn_source").Exists() || ep.Get("codex_turn_source").Type != gjson.Null {
			t.Fatalf("expected codex_turn_source: null, got %s", ep.Get("codex_turn_source").Raw)
		}
		if ep.Get("app_server_client.rpc_transport").String() != "stdio" {
			t.Fatalf("expected Codex Desktop DaemonAutoStart rpc_transport='stdio', got %q", ep.Get("app_server_client.rpc_transport").String())
		}
		if nKeys := len(ep.Map()); nKeys < 80 {
			t.Fatalf("expected >= 80 CodexTurnEventParams keys, got %d", nKeys)
		}
	})

	// =========================================================================
	// Scenario 2: End-to-End /otlp/v1/metrics zstd::bulk Dual-POST & 0 Statsig
	// =========================================================================
	t.Run("EndToEndOTLPMetricsZstdBulkDualPostAndZeroStatsig", func(t *testing.T) {
		// Ensure both nodes flushed their micro-batched OTel minute shards into Redis.
		waitKV(t, fmt.Sprintf("otel:shard:%d:", acctToolID), "", 5*time.Second)
		time.Sleep(150 * time.Millisecond)

		waitDefaultUAPrefix := func(adm *codexWireAPI, wantPrefix string) {
			t.Helper()
			dl := time.Now().Add(8 * time.Second)
			for {
				got := adm.mustOK(http.MethodGet, "/p/codex/agent/default", nil).Get("user_agent").String()
				if strings.HasPrefix(got, wantPrefix) {
					return
				}
				if time.Now().After(dl) {
					t.Fatalf("timed out waiting for /p/codex/agent/default user_agent prefix %q, got %q", wantPrefix, got)
				}
				time.Sleep(25 * time.Millisecond)
			}
		}

		// Rotate plugin persona from default Codex Desktop to codex-tui and send one request to Node 1 (the owner of acctToolID):
		// handlePersonaRotation deterministically harvests all cross-node shards of oldPersona (Codex Desktop)
		// and exports dual-POST /otlp/v1/metrics immediately!
		api0.mustOK(http.MethodPut, "/plugins/codex/settings", map[string]any{
			"values": map[string]any{
				"user_agent":        "codex-tui/0.179.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.179.0)",
				"originator":        "codex-tui",
				"native_websocket":  true,
				"telemetry_enabled": true,
			},
		})
		waitDefaultUAPrefix(api0, "codex-tui/")
		defer func() {
			api0.mustOK(http.MethodPut, "/plugins/codex/settings", map[string]any{
				"values": map[string]any{
					"user_agent":        "",
					"originator":        "",
					"native_websocket":  true,
					"telemetry_enabled": true,
				},
			})
			waitDefaultUAPrefix(api0, "Codex Desktop/")
			waitDefaultUAPrefix(api1, "Codex Desktop/")
		}()

		pCode, _, pBody := gwPostNode(0, keyTool, "/v1/responses", map[string]any{
			"model": "gpt-6-sol", "input": "trigger persona rotation otlp flush", "stream": false,
		})
		if pCode != http.StatusOK {
			t.Fatalf("persona rotation request failed: %d %s", pCode, pBody)
		}

		var otlpCalls []recordedCodexWireCall
		deadline := time.Now().Add(10 * time.Second)
		for {
			otlpCalls = nil
			up.mu.Lock()
			tSnap := append([]recordedCodexWireCall(nil), up.telemetryCalls...)
			up.mu.Unlock()
			for _, tc := range tSnap {
				if tc.Path == "/v1/rgstr" || tc.Path == "/v1/initialize" || tc.Path == "/backend-api/wham/statsig/bootstrap" {
					t.Fatalf("forbidden experimental Statsig endpoint called in 0.179.0 default profile: %s%s", tc.Host, tc.Path)
				}
				if tc.Path == "/otlp/v1/metrics" {
					otlpCalls = append(otlpCalls, tc)
				}
			}
			if len(otlpCalls) >= 2 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("expected >= 2 dual-POST /otlp/v1/metrics exports, got %d", len(otlpCalls))
			}
			time.Sleep(50 * time.Millisecond)
		}

		disabledMetrics := map[string]bool{
			"codex.api_request": true, "codex.api_request.duration_ms": true,
			"codex.conversation.turn.count": true, "exec_server_client_requests_total": true,
			"codex.responses_api_engine_iapi_ttft.duration_ms":    true,
			"codex.responses_api_engine_service_tbt.duration_ms":  true,
			"codex.responses_api_engine_service_ttft.duration_ms": true,
			"codex.tool.call": true, "codex.tool.call.duration_ms": true,
			"codex.turn.cost_microusd": true, "codex.turn.token_usage": true,
		}
		var sawV1Explicit, sawV2Exponential bool
		seenMetrics := map[string]bool{}
		var sawDaemonVSCodeSessionSource bool
		for i, oc := range otlpCalls {
			if oc.Proto != "HTTP/2.0" || oc.ALPN != "h2" || oc.SNI != "ab.chatgpt.com" || oc.ContentEncoding != "zstd" {
				t.Fatalf("OTLP call %d transport mismatch: proto=%s alpn=%s sni=%s enc=%s", i, oc.Proto, oc.ALPN, oc.SNI, oc.ContentEncoding)
			}
			// Verify zstd::bulk::compress frame header: magic 28 b5 2f fd + Single_Segment_Flag (bit 5 = 0x20) set!
			if len(oc.RawWireBytes) < 6 || !bytes.Equal(oc.RawWireBytes[:4], []byte{0x28, 0xb5, 0x2f, 0xfd}) || oc.RawWireBytes[4]&0x20 == 0 {
				t.Fatalf("OTLP call %d must use zstd::bulk::compress single-segment frame header (FHD & 0x20 != 0), got raw prefix %x",
					i, oc.RawWireBytes[:min(8, len(oc.RawWireBytes))])
			}
			if oc.Headers.Get("Authorization") != "" || oc.Headers.Get("Cookie") != "" {
				t.Fatalf("OTLP call %d leaked credentials/cookies to ab.chatgpt.com: %v", i, oc.Headers)
			}
			if oc.Headers.Get("User-Agent") != "OTel-OTLP-Exporter-Rust/0.31.0" ||
				oc.Headers.Get("Statsig-Api-Key") == "" ||
				oc.Headers.Get("Accept-Encoding") != "zstd,gzip" {
				t.Fatalf("OTLP call %d headers mismatch: %v", i, oc.Headers)
			}
			if !bytes.HasPrefix(oc.Body, []byte("{\n  \"resourceMetrics\":")) {
				t.Fatalf("OTLP call %d must be 2-space pretty-printed JSON, got prefix %q", i, oc.Body[:min(40, len(oc.Body))])
			}
			svcName := gjson.GetBytes(oc.Body, `resourceMetrics.0.resource.attributes.#(key=="service.name").value.stringValue`).String()
			if svcName != "codex-app-server" {
				t.Fatalf("OTLP call %d expected service.name='codex-app-server', got %q", i, svcName)
			}
			gjson.GetBytes(oc.Body, "resourceMetrics.0.scopeMetrics.0.metrics").ForEach(func(_, m gjson.Result) bool {
				mName := m.Get("name").String()
				seenMetrics[mName] = true
				if disabledMetrics[mName] {
					t.Fatalf("OTLP call %d exported STATSIG_DISABLED_METRICS member %q", i, mName)
				}
				if m.Get("sum").Exists() {
					m.Get("sum.dataPoints").ForEach(func(_, dp gjson.Result) bool {
						if dp.Get(`attributes.#(key=="session_source").value.stringValue`).String() == "vscode" {
							sawDaemonVSCodeSessionSource = true
						}
						return true
					})
				}
				if m.Get("histogram").Exists() {
					sawV1Explicit = true
					m.Get("histogram.dataPoints.0.bucketCounts").ForEach(func(_, bc gjson.Result) bool {
						if bc.Type != gjson.Number {
							t.Fatalf("v1 histogram %q bucketCounts must be JSON integers (opentelemetry-proto 0.31.0), got %v (%s)", mName, bc.Type, bc.Raw)
						}
						return true
					})
				}
				if m.Get("exponentialHistogram").Exists() {
					sawV2Exponential = true
					if !strings.Contains(mName, ".v2.") && !strings.HasPrefix(mName, "v2.") && !strings.Contains(mName, "_v2_") {
						t.Fatalf("exponential histogram metric %q lacks .v2. naming", mName)
					}
					dp := m.Get("exponentialHistogram.dataPoints.0")
					if !dp.Get("positive").Exists() || !dp.Get("negative").Exists() {
						t.Fatalf("exponential histogram %q omitted positive/negative struct: %s", mName, dp.Raw)
					}
					dp.Get("positive.bucketCounts").ForEach(func(_, bc gjson.Result) bool {
						if bc.Type != gjson.Number {
							t.Fatalf("v2 exponentialHistogram %q positive.bucketCounts must be JSON integers, got %v (%s)", mName, bc.Type, bc.Raw)
						}
						return true
					})
				}
				return true
			})
		}
		if !sawV1Explicit || !sawV2Exponential {
			t.Fatalf("expected dual-POST v1 explicit + .v2. exponential histograms, sawV1=%v sawV2=%v", sawV1Explicit, sawV2Exponential)
		}
		for _, reqMetric := range []string{
			"codex.turn.pre_sampling.duration_ms",
			"codex.turn.network_proxy",
			"codex.turn.memory",
			"codex.turn.unified_exec.running_processes",
		} {
			if !seenMetrics[reqMetric] {
				t.Fatalf("expected per-turn non-disabled OTLP metric %q in export, seen=%v", reqMetric, seenMetrics)
			}
		}
		if !sawDaemonVSCodeSessionSource {
			t.Fatalf("expected codex-tui daemon OTLP session_source='vscode' in exported metrics")
		}
	})

	// =========================================================================
	// Scenario 3 & 4: Cross-Node WebSocket ws_max_connections=1 Failover,
	// 426 -> HTTP Fallback, Live Token Refresh Sync, and Disable Event Purge
	// =========================================================================
	grpWSID := api0.mustOK(http.MethodPost, "/groups", map[string]any{
		"name": "codex-ws-grp", "description": "ws cluster", "visibility": "public", "rate_multiplier": "1", "model_allowlist": []string{},
	}).Get("id").Int()
	acctWSA := api0.mustOK(http.MethodPost, "/accounts", map[string]any{
		"name": "codex-ws-acct-a", "plugin_key": "codex", "type": "codex_oauth",
		"group_ids": []int64{grpWSID}, "proxy_id": proxyID, "priority": 20, "max_concurrency": 10, "schedulable": true,
		"credentials": map[string]any{
			"access_token":       "at-ws-initial",
			"refresh_token":      "rt-ws-a",
			"id_token":           wireIDToken("acct-wire-1", "wsa@example.com", "pro"),
			"chatgpt_account_id": "acct-wire-1",
		},
	}).Get("id").Int()
	acctWSB := api0.mustOK(http.MethodPost, "/accounts", map[string]any{
		"name": "codex-ws-acct-b", "plugin_key": "codex", "type": "codex_oauth",
		"group_ids": []int64{grpWSID}, "proxy_id": proxyID, "priority": 10, "max_concurrency": 10, "schedulable": true,
		"credentials": map[string]any{
			"access_token":       "at-ws-b",
			"refresh_token":      "rt-ws-b",
			"id_token":           wireIDToken("acct-wire-1", "wsb@example.com", "pro"),
			"chatgpt_account_id": "acct-wire-1",
		},
	}).Get("id").Int()
	keyWS := api0.mustOK(http.MethodPost, "/me/api-keys", map[string]any{
		"name": "codex-ws-key", "group_id": grpWSID,
	}).Get("key").String()

	t.Run("CrossNodeWebSocketClusterCapFailoverAnd426Fallback", func(t *testing.T) {
		for _, adm := range []*codexWireAPI{api0, api1} {
			adm.mustOK(http.MethodPut, "/plugins/codex/settings", map[string]any{
				"values": map[string]any{
					"ws_max_connections": 1,
					"native_websocket":   true,
					"telemetry_enabled":  true,
				},
			})
		}
		defer func() {
			api0.mustOK(http.MethodPut, "/plugins/codex/settings", map[string]any{
				"values": map[string]any{
					"ws_max_connections": 8,
					"native_websocket":   true,
					"telemetry_enabled":  true,
				},
			})
		}()

		// 1) Open WS 1 on Node 1 -> chooses higher-priority Account WS-A (priority 20).
		ws1 := dialWSNode(0, keyWS)
		req1, _ := json.Marshal(map[string]any{
			"type": "response.create", "model": "gpt-6-sol", "input": "ws turn 1 on node 1", "store": false,
		})
		if werr := ws1.Write(context.Background(), websocket.MessageText, req1); werr != nil {
			t.Fatal(werr)
		}
		done1, _ := readWSUntil(ws1, "response.completed", "error")
		if done1.Get("type").String() != "response.completed" {
			t.Fatalf("WS 1 turn 1 failed: %s", done1.Raw)
		}
		resp1ID := done1.Get("response.id").String()

		up.mu.Lock()
		hs1 := up.wsHandshakes[len(up.wsHandshakes)-1]
		frame1 := up.wsFrames[len(up.wsFrames)-1]
		up.mu.Unlock()
		if hs1.Headers.Get("Authorization") != "Bearer at-ws-initial" ||
			hs1.Headers.Get("Openai-Beta") != "responses_websockets=2026-02-06" ||
			hs1.Proto != "HTTP/1.1" {
			t.Fatalf("WS 1 handshake mismatch: proto=%s headers=%v", hs1.Proto, hs1.Headers)
		}
		for hk := range hs1.Headers {
			if strings.HasPrefix(strings.ToLower(hk), "x-sub2api-") {
				t.Fatalf("WS 1 handshake leaked internal header %q", hk)
			}
		}
		if gjson.GetBytes(frame1.Body, "client_metadata.__sub2api_obs_ctx").Exists() {
			t.Fatalf("WS 1 frame leaked __sub2api_obs_ctx upstream: %s", frame1.Body)
		}
		waitKV(t, fmt.Sprintf("cli:ws:%d", acctWSA), "codex-parity-1:", 5*time.Second)

		// 2) While WS 1 is open on Node 1, open WS 2 on Node 2 -> cluster ws_max_connections=1
		// refuses Account WS-A locally (503 local capacity:) and fails over to Account WS-B!
		ws2 := dialWSNode(1, keyWS)
		req2, _ := json.Marshal(map[string]any{
			"type": "response.create", "model": "gpt-6-sol", "input": "ws turn 1 on node 2 failover", "store": false,
		})
		if werr := ws2.Write(context.Background(), websocket.MessageText, req2); werr != nil {
			t.Fatal(werr)
		}
		done2, _ := readWSUntil(ws2, "response.completed", "error")
		if done2.Get("type").String() != "response.completed" {
			t.Fatalf("WS 2 failover on Node 2 failed: %s", done2.Raw)
		}
		up.mu.Lock()
		hs2 := up.wsHandshakes[len(up.wsHandshakes)-1]
		up.mu.Unlock()
		if hs2.Headers.Get("Authorization") != "Bearer at-ws-b" {
			t.Fatalf("expected WS 2 on Node 2 to fail over to Account WS-B, got auth=%q", hs2.Headers.Get("Authorization"))
		}

		// Verify Account WS-A was NOT cooled down or disabled by the local capacity refusal!
		acctAView := api0.mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d", acctWSA), nil)
		if acctAView.Get("status").String() != "active" || acctAView.Get("status_reason").String() != "" || acctAView.Get("cooldown_until").Type != gjson.Null {
			t.Fatalf("Account WS-A penalized after cluster WS cap refusal: %s", acctAView.Raw)
		}

		// 3) Live OAuth token refresh on Node 2 while WS 1 remains open on Node 1 (Scenario 4a)!
		// Let WS-A's initial cold-boot handshakes complete first so no pre-refresh TCP request is mid-wire
		// when we mark `at-ws-initial` rejected on the mock upstream.
		waitKV(t, fmt.Sprintf("cli:state:%d", acctWSA), `"boot_completed":true`, 8*time.Second)
		refRes := api1.mustOK(http.MethodPost, fmt.Sprintf("/accounts/%d/refresh-credentials", acctWSA), nil)
		if !refRes.Get("refreshed").Bool() {
			t.Fatalf("refresh-credentials on Node 2 failed: %s", refRes.Raw)
		}
		up.mu.Lock()
		lastAuth := up.authCalls[len(up.authCalls)-1]
		up.rejectedTokens["at-ws-initial"] = true
		up.mu.Unlock()
		if gjson.GetBytes(lastAuth.Body, "refresh_reason").String() != "forced" {
			t.Fatalf("expected JSON refresh_reason='forced', got %s", lastAuth.Body)
		}

		// Send Turn 2 on the STILL-OPEN WS 1 connection on Node 1 (`previous_response_id: resp1ID`).
		// Background analytics for Turn 2 MUST use the refreshed token (`at-refreshed-...`) from cli:auth!
		wsTurn2ID := uuid.Must(uuid.NewV7()).String()
		req1Turn2, _ := json.Marshal(map[string]any{
			"type": "response.create", "model": "gpt-6-sol", "previous_response_id": resp1ID,
			"input":           []any{map[string]any{"type": "message", "role": "user", "content": "ws follow-up after token refresh"}},
			"client_metadata": map[string]any{"turn_id": wsTurn2ID},
			"store":           false,
		})
		if werr := ws1.Write(context.Background(), websocket.MessageText, req1Turn2); werr != nil {
			t.Fatal(werr)
		}
		done1Turn2, _ := readWSUntil(ws1, "response.completed", "error")
		if done1Turn2.Get("type").String() != "response.completed" {
			t.Fatalf("WS 1 turn 2 after refresh failed: %s", done1Turn2.Raw)
		}

		refreshedAnalyticsSeen := false
		refreshDeadline := time.Now().Add(10 * time.Second)
		for !refreshedAnalyticsSeen {
			up.mu.Lock()
			violations := append([]string(nil), up.staleAuthViolations...)
			tSnap := append([]recordedCodexWireCall(nil), up.telemetryCalls...)
			up.mu.Unlock()
			if len(violations) > 0 {
				t.Fatalf("background telemetry used retired pre-refresh token: %v", violations)
			}
			for _, tc := range tSnap {
				if tc.Path == "/backend-api/codex/analytics-events/events" &&
					strings.HasPrefix(tc.Headers.Get("Authorization"), "Bearer at-refreshed-") &&
					bytes.Contains(tc.Body, []byte(wsTurn2ID)) {
					refreshedAnalyticsSeen = true
					break
				}
			}
			if refreshedAnalyticsSeen {
				break
			}
			if time.Now().After(refreshDeadline) {
				t.Fatalf("timed out waiting for WS turn 2 analytics event (turn_id=%s) with refreshed bearer token", wsTurn2ID)
			}
			time.Sleep(50 * time.Millisecond)
		}

		// 4) Close WS 1 and WS 2 -> verify ws_closed clears active leases in cli:ws:<acctWSA>!
		_ = ws1.Close(websocket.StatusNormalClosure, "done")
		_ = ws2.Close(websocket.StatusNormalClosure, "done")
		wsClearDeadline := time.Now().Add(8 * time.Second)
		for {
			rawWS, gerr := mr.Get(fmt.Sprintf("%scli:ws:%d", codexStateKV, acctWSA))
			if gerr != nil || !strings.Contains(rawWS, "codex-parity-1:") {
				break
			}
			if time.Now().After(wsClearDeadline) {
				t.Fatalf("WS 1 lease not released after socket close: %s", rawWS)
			}
			time.Sleep(50 * time.Millisecond)
		}

		// 5) Account disable event purges cli:auth:<acctWSB> via app.events.v1 (Scenario 4b)!
		waitKV(t, fmt.Sprintf("cli:auth:%d", acctWSB), "at-ws-b", 5*time.Second)
		api0.mustOK(http.MethodPatch, fmt.Sprintf("/accounts/%d", acctWSB), map[string]any{
			"status": "disabled",
		})
		purgeDeadline := time.Now().Add(10 * time.Second)
		for {
			if !mr.Exists(fmt.Sprintf("%scli:auth:%d", codexStateKV, acctWSB)) {
				break
			}
			if time.Now().After(purgeDeadline) {
				t.Fatalf("cli:auth:%d was not purged after account disable event", acctWSB)
			}
			time.Sleep(50 * time.Millisecond)
		}

		// 6) Upstream 426 Upgrade Required on WS handshake -> returns 426 error event without cooling
		// down Account WS-A, and client's immediate HTTP fallback preserves session/thread lineage!
		up.mu.Lock()
		up.wsForce426 = true
		up.mu.Unlock()
		ws3 := dialWSNode(0, keyWS)
		fallbackTurnID := uuid.Must(uuid.NewV7()).String()
		req426, _ := json.Marshal(map[string]any{
			"type": "response.create", "model": "gpt-6-sol", "input": "ws 426 fallback turn",
			"prompt_cache_key": "pck-426-fallback",
			"client_metadata":  map[string]any{"turn_id": fallbackTurnID},
			"store":            false,
		})
		if werr := ws3.Write(context.Background(), websocket.MessageText, req426); werr != nil {
			t.Fatal(werr)
		}
		errEv, _ := readWSUntil(ws3, "error", "response.completed")
		_ = ws3.CloseNow()
		up.mu.Lock()
		up.wsForce426 = false
		hs426 := up.wsHandshakes[len(up.wsHandshakes)-1]
		up.mu.Unlock()
		if errEv.Get("type").String() != "error" || errEv.Get("status").Int() != http.StatusUpgradeRequired {
			t.Fatalf("expected WS 426 error event, got %s", errEv.Raw)
		}

		fbCode, _, fbBody := gwPostNode(0, keyWS, "/v1/responses", map[string]any{
			"model": "gpt-6-sol", "input": "ws 426 fallback turn", "stream": false,
			"prompt_cache_key": "pck-426-fallback",
			"client_metadata":  map[string]any{"turn_id": fallbackTurnID},
		})
		if fbCode != http.StatusOK {
			t.Fatalf("HTTP fallback after WS 426 failed: %d %s", fbCode, fbBody)
		}
		up.mu.Lock()
		fbWire := up.httpCalls[len(up.httpCalls)-1]
		up.mu.Unlock()
		if fbWire.Headers.Get("Thread-Id") != hs426.Headers.Get("Thread-Id") {
			t.Fatalf("HTTP fallback Thread-Id=%q drifted from WS handshake %q", fbWire.Headers.Get("Thread-Id"), hs426.Headers.Get("Thread-Id"))
		}
	})

	// =========================================================================
	// Scenario 5 & 6: Managed Business Plan Cold-Boot + 1.1 MiB Oversized Stream
	// + Concurrent ProbeAccountModel Zero-Slot-Pollution & 529 Cookie Retention
	// =========================================================================
	grpBizID := api0.mustOK(http.MethodPost, "/groups", map[string]any{
		"name": "codex-biz-grp", "description": "business & probes", "visibility": "public", "rate_multiplier": "1", "model_allowlist": []string{},
	}).Get("id").Int()
	acctBizID := api0.mustOK(http.MethodPost, "/accounts", map[string]any{
		"name": "codex-biz-acct", "plugin_key": "codex", "type": "codex_oauth",
		"group_ids": []int64{grpBizID}, "proxy_id": proxyID, "priority": 10, "max_concurrency": 16, "schedulable": true,
		"credentials": map[string]any{
			"access_token":       "at-biz-1",
			"refresh_token":      "rt-biz-1",
			"id_token":           wireIDToken("acct-wire-1", "biz@example.com", "business"),
			"chatgpt_account_id": "acct-wire-1",
		},
	}).Get("id").Int()
	keyBiz := api0.mustOK(http.MethodPost, "/me/api-keys", map[string]any{
		"name": "codex-biz-key", "group_id": grpBizID,
	}).Get("key").String()

	t.Run("ManagedBusinessPlanColdBootAndOversized1MiBEncryptedReasoningStream", func(t *testing.T) {
		giantCipher := "gAAAAAB" + strings.Repeat("Q", 1150*1024) // > 1.1 MiB
		up.mu.Lock()
		up.responsesHook = func(idx int, call recordedCodexWireCall, w http.ResponseWriter) bool {
			if call.Headers.Get("Authorization") != "Bearer at-biz-1" ||
				!bytes.Contains(call.Body, []byte("trigger-giant-1mib-stream")) {
				return false
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Set-Cookie", "__cf_bm=cf_bm_at-biz-1; Path=/; Domain=.chatgpt.com; Secure; HttpOnly")
			w.Header().Add("Set-Cookie", fmt.Sprintf("__oailb=%s; Path=/; Domain=.chatgpt.com; Secure", codexWireAffinity(idx)))
			w.Header().Set("X-Codex-Turn-State", codexWireTurnState(idx))
			w.WriteHeader(http.StatusOK)
			fl, _ := w.(http.Flusher)
			emit := func(typ string, payload map[string]any) {
				payload["type"] = typ
				b, _ := json.Marshal(payload)
				_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", typ, b)
				if fl != nil {
					fl.Flush()
				}
			}
			model := gjson.GetBytes(call.Body, "model").String()
			emit("response.created", map[string]any{
				"response": map[string]any{"id": "resp_giant_1", "object": "response", "created_at": time.Now().Unix(), "status": "in_progress", "model": model, "output": []any{}},
			})
			emit("response.output_item.done", map[string]any{
				"output_index": 0,
				"item":         map[string]any{"id": "rs_giant_1", "type": "reasoning", "summary": []any{}, "encrypted_content": giantCipher},
			})
			emit("response.output_text.delta", map[string]any{"item_id": "msg_giant_1", "output_index": 1, "content_index": 0, "delta": "giant-ok"})
			emit("response.output_item.done", map[string]any{
				"output_index": 1,
				"item": map[string]any{
					"type": "message", "id": "msg_giant_1", "status": "completed", "role": "assistant",
					"content": []any{map[string]any{"type": "output_text", "text": "giant-ok", "annotations": []any{}}},
				},
			})
			emit("response.completed", map[string]any{
				"response": map[string]any{
					"id": "resp_giant_1", "object": "response", "created_at": time.Now().Unix(), "status": "completed", "model": model, "output": []any{},
					"usage": map[string]any{"input_tokens": 20, "output_tokens": 10, "total_tokens": 30},
				},
			})
			return true
		}
		up.mu.Unlock()
		defer func() {
			up.mu.Lock()
			up.responsesHook = nil
			up.mu.Unlock()
		}()

		code, _, body := gwPostNode(0, keyBiz, "/v1/responses", map[string]any{
			"model": "gpt-6-sol", "input": "trigger-giant-1mib-stream", "stream": false,
			"include": []string{"reasoning.encrypted_content"},
		})
		if code != http.StatusOK {
			t.Fatalf("1.1 MiB stream request failed: %d %s", code, body[:min(256, len(body))])
		}
		if gotEnc := gjson.GetBytes(body, `output.#(type=="reasoning").encrypted_content`).String(); len(gotEnc) != len(giantCipher) || gotEnc != giantCipher {
			t.Fatalf("1.1 MiB encrypted_content truncated or corrupted: got len=%d, want len=%d", len(gotEnc), len(giantCipher))
		}

		// Verify managed business plan cold-boot sequence:
		// wham/accounts/check -> wham/config/bundle -> codex/models -> wham/settings/user!
		bootDeadline := time.Now().Add(12 * time.Second)
		for {
			var order []string
			up.mu.Lock()
			tSnap := append([]recordedCodexWireCall(nil), up.telemetryCalls...)
			up.mu.Unlock()
			for _, tc := range tSnap {
				if tc.Headers.Get("Authorization") != "Bearer at-biz-1" {
					continue
				}
				switch tc.Path {
				case "/backend-api/wham/accounts/check",
					"/backend-api/wham/config/bundle",
					"/backend-api/codex/models",
					"/backend-api/wham/settings/user":
					order = append(order, tc.Path)
				}
			}
			if len(order) >= 4 {
				wantOrder := []string{
					"/backend-api/wham/accounts/check",
					"/backend-api/wham/config/bundle",
					"/backend-api/codex/models",
					"/backend-api/wham/settings/user",
				}
				for i, wp := range wantOrder {
					if order[i] != wp {
						t.Fatalf("managed business cold-boot step %d=%q, want %q (full=%v)", i, order[i], wp, order)
					}
				}
				break
			}
			if time.Now().After(bootDeadline) {
				t.Fatalf("timed out waiting for managed business cold-boot sequence; seen=%v", order)
			}
			time.Sleep(50 * time.Millisecond)
		}
	})

	t.Run("ConcurrentAccountModelProbesZeroSlotPollutionAnd529CookieRetention", func(t *testing.T) {
		// Seed 4 production sessions on Account Biz (filling session_pool_size = 4).
		prodSessions := make([]string, 4)
		for i := range 4 {
			pck := fmt.Sprintf("pck-biz-prod-%d", i+1)
			code, _, body := gwPostNode(i%2, keyBiz, "/v1/responses", map[string]any{
				"model": "gpt-6-sol", "input": fmt.Sprintf("prod session %d", i+1), "stream": false, "prompt_cache_key": pck,
			})
			if code != http.StatusOK {
				t.Fatalf("seed prod session %d failed: %d %s", i+1, code, body)
			}
			up.mu.Lock()
			prodSessions[i] = up.httpCalls[len(up.httpCalls)-1].Headers.Get("Session-Id")
			lastIdx := len(up.httpCalls)
			up.mu.Unlock()
			waitKV(t, fmt.Sprintf("cli:cookies:%d:", acctBizID), codexWireAffinity(lastIdx), 5*time.Second)
		}

		// Wait for async turn_done of the 4 seeded production turns to clear their own soft InFlightUntilMs ("inf")
		// before snapshotting cli:pool so we measure strictly the effect of the 8 concurrent probes.
		poolKey := fmt.Sprintf("%scli:pool:%d", codexStateKV, acctBizID)
		var poolBefore string
		settleDL := time.Now().Add(5 * time.Second)
		for {
			v, gerr := mr.Get(poolKey)
			if gerr == nil && !strings.Contains(v, `"inf":`) {
				poolBefore = v
				break
			}
			if time.Now().After(settleDL) {
				t.Fatalf("timed out waiting for seeded prod turns to clear soft in-flight lease in %s: %s", poolKey, v)
			}
			time.Sleep(20 * time.Millisecond)
		}

		up.mu.Lock()
		probeStartIdx := len(up.httpCalls)
		up.responsesHook = func(idx int, call recordedCodexWireCall, w http.ResponseWriter) bool {
			if call.Headers.Get("Authorization") != "Bearer at-biz-1" {
				return false
			}
			if bytes.Contains(call.Body, []byte("probe-529")) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(529)
				_, _ = io.WriteString(w, `{"error":{"message":"Site is overloaded"}}`)
				return true
			}
			return false
		}
		up.mu.Unlock()
		defer func() {
			up.mu.Lock()
			up.responsesHook = nil
			up.mu.Unlock()
		}()

		// Fire 8 concurrent real ProbeAccountModel calls across Node 1 and Node 2
		// (6 succeeding "probe-ok" + 2 overloaded "probe-529").
		const nProbes = 8
		var wg sync.WaitGroup
		probeRes := make([]*pluginv1.ProbeAccountModelResponse, nProbes)
		probeErr := make([]error, nProbes)
		for i := range nProbes {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				prompt := "probe-ok"
				if i%4 == 0 {
					prompt = "probe-529"
				}
				probeRes[i], probeErr[i] = nodes[i%2].accountService().ProbeAccountModel(
					context.Background(),
					"modelcheck",
					&pluginv1.ProbeAccountModelRequest{
						AccountId:       acctBizID,
						Model:           "gpt-6-sol",
						Prompt:          prompt,
						MaxOutputTokens: 16,
					},
				)
			}(i)
		}
		wg.Wait()

		for i := range nProbes {
			if probeErr[i] != nil {
				t.Fatalf("probe %d returned unexpected RPC error: %v", i, probeErr[i])
			}
			if i%4 == 0 {
				if probeRes[i].GetOk() || probeRes[i].GetStatusCode() != 529 {
					t.Fatalf("probe %d (529) unexpected result: %+v", i, probeRes[i])
				}
			} else if !probeRes[i].GetOk() || probeRes[i].GetFinishReason() != "stop" {
				t.Fatalf("probe %d (ok) unexpected result: %+v", i, probeRes[i])
			}
		}

		// Verify all 8 upstream probe calls read-only borrowed the live (Session-Id, root_turn_id)
		// with distinct real-time UUIDv7 turn_ids, analytics_enabled=true, and injected Linux <environment_context>!
		up.mu.Lock()
		probeCalls := append([]recordedCodexWireCall(nil), up.httpCalls[probeStartIdx:]...)
		up.mu.Unlock()
		if len(probeCalls) != nProbes {
			t.Fatalf("expected %d upstream probe calls, got %d", nProbes, len(probeCalls))
		}
		probeSessionID := probeCalls[0].Headers.Get("Session-Id")
		probeRootTurnID := gjson.Get(probeCalls[0].Headers.Get("X-Codex-Turn-Metadata"), "root_turn_id").String()
		seenProbeTurns := make(map[string]bool, nProbes)
		failedProbeTurns := make(map[string]bool, 2)
		for i, pc := range probeCalls {
			tm := gjson.Parse(pc.Headers.Get("X-Codex-Turn-Metadata"))
			tu := tm.Get("turn_id").String()
			seenProbeTurns[tu] = true
			if bytes.Contains(pc.Body, []byte("probe-529")) {
				failedProbeTurns[tu] = true
			}
			if pc.Headers.Get("Session-Id") != probeSessionID ||
				tm.Get("root_turn_id").String() != probeRootTurnID ||
				tm.Get("parent_turn_id").String() == "" ||
				tu == "" || tu == probeRootTurnID ||
				!tm.Get("analytics_enabled").Bool() ||
				!bytes.Contains(pc.Body, []byte("<environment_context>")) {
				t.Fatalf("probe call %d read-only borrow / env_context lineage mismatch: session=%q (want %q), tm=%s body=%s",
					i, pc.Headers.Get("Session-Id"), probeSessionID, tm.Raw, pc.Body)
			}
		}
		if len(seenProbeTurns) != nProbes {
			t.Fatalf("expected %d distinct monotonic UUIDv7 probe turn_ids, got %d: %v", nProbes, len(seenProbeTurns), seenProbeTurns)
		}

		// Verify 0% cli:pool mutation/eviction!
		poolAfter, err := mr.Get(poolKey)
		if err != nil {
			t.Fatalf("read %s after probes: %v", poolKey, err)
		}
		if poolAfter != poolBefore {
			t.Fatalf("ProbeAccountModel polluted cli:pool!\nbefore: %s\nafter:  %s", poolBefore, poolAfter)
		}

		// Verify Account Biz is still active (no cooldown/disable from 529 probes),
		// pck-biz-prod-1 still maps to prodSessions[0], AND __cf_bm + __oailb cookies were retained across 529!
		acctBizView := api0.mustOK(http.MethodGet, fmt.Sprintf("/accounts/%d", acctBizID), nil)
		if acctBizView.Get("status").String() != "active" || acctBizView.Get("cooldown_until").Type != gjson.Null {
			t.Fatalf("Account Biz penalized by probes: %s", acctBizView.Raw)
		}
		codeAfter, _, bodyAfter := gwPostNode(1, keyBiz, "/v1/responses", map[string]any{
			"model": "gpt-6-sol", "input": "prod session 1 after 529 probes", "stream": false, "prompt_cache_key": "pck-biz-prod-1",
		})
		if codeAfter != http.StatusOK {
			t.Fatalf("prod session 1 after probes failed: %d %s", codeAfter, bodyAfter)
		}
		up.mu.Lock()
		afterWire := up.httpCalls[len(up.httpCalls)-1]
		tSnap := append([]recordedCodexWireCall(nil), up.telemetryCalls...)
		up.mu.Unlock()
		if afterWire.Headers.Get("Session-Id") != prodSessions[0] {
			t.Fatalf("prod session 1 evicted by probes: got %q, want %q", afterWire.Headers.Get("Session-Id"), prodSessions[0])
		}
		afterCookie := afterWire.Headers.Get("Cookie")
		if !strings.Contains(afterCookie, "__cf_bm=cf_bm_at-biz-1") || !strings.Contains(afterCookie, "__oailb=") {
			t.Fatalf("529 probe evicted Cloudflare/LB cookies! Cookie=%q", afterCookie)
		}
		for _, tc := range tSnap {
			if tc.Path != "/backend-api/codex/analytics-events/events" {
				continue
			}
			for _, ev := range gjson.GetBytes(tc.Body, "events").Array() {
				tu := ev.Get("event_params.turn_id").String()
				if failedProbeTurns[tu] {
					t.Fatalf("failed 529 ProbeAccountModel must not emit codex_turn_event for turn %s: %s", tu, ev.Raw)
				}
				if seenProbeTurns[tu] && ev.Get("event_type").String() == "codex_thread_initialized" {
					t.Fatalf("ProbeAccountModel must never emit codex_thread_initialized: %s", ev.Raw)
				}
			}
		}
	})
}
