package bgtelemetry

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
)

func otlpAttrsToMap(attrs []otlpKeyValue) map[string]string {
	m := make(map[string]string, len(attrs))
	for _, kv := range attrs {
		m[kv.Key] = kv.Value.StringValue
	}
	return m
}

func otlpTagsMatch(got, want map[string]string) bool {
	for k, v := range want {
		if got[k] != v {
			return false
		}
	}
	return true
}

func sumExportedOTLPCounter(t *testing.T, reqs []recordedHTTPReq, metricName string, wantTags map[string]string) int64 {
	t.Helper()
	var total int64
	for _, r := range reqs {
		if !strings.Contains(r.URL, "/otlp/v1/metrics") {
			continue
		}
		var exp otlpExportMetricsRequest
		if err := json.Unmarshal(r.Body, &exp); err != nil {
			t.Fatalf("unmarshal OTLP request: %v", err)
		}
		for _, rm := range exp.ResourceMetrics {
			for _, sm := range rm.ScopeMetrics {
				for _, m := range sm.Metrics {
					if m.Name != metricName || m.Sum == nil {
						continue
					}
					for _, dp := range m.Sum.DataPoints {
						if otlpTagsMatch(otlpAttrsToMap(dp.Attributes), wantTags) {
							n, err := strconv.ParseInt(dp.AsInt, 10, 64)
							if err != nil {
								t.Fatalf("parse counter %s asInt=%q: %v", metricName, dp.AsInt, err)
							}
							total += n
						}
					}
				}
			}
		}
	}
	return total
}

func sumExportedOTLPHistogram(t *testing.T, reqs []recordedHTTPReq, metricName string, wantTags map[string]string) (count uint64, sum float64) {
	t.Helper()
	for _, r := range reqs {
		if !strings.Contains(r.URL, "/otlp/v1/metrics") {
			continue
		}
		var exp otlpExportMetricsRequest
		if err := json.Unmarshal(r.Body, &exp); err != nil {
			t.Fatalf("unmarshal OTLP request: %v", err)
		}
		for _, rm := range exp.ResourceMetrics {
			for _, sm := range rm.ScopeMetrics {
				for _, m := range sm.Metrics {
					if m.Name != metricName {
						continue
					}
					if m.Histogram != nil {
						for _, dp := range m.Histogram.DataPoints {
							if otlpTagsMatch(otlpAttrsToMap(dp.Attributes), wantTags) {
								c, _ := strconv.ParseUint(dp.Count, 10, 64)
								count += c
								sum += dp.Sum
							}
						}
					}
					if m.ExponentialHistogram != nil {
						for _, dp := range m.ExponentialHistogram.DataPoints {
							if otlpTagsMatch(otlpAttrsToMap(dp.Attributes), wantTags) {
								c, _ := strconv.ParseUint(dp.Count, 10, 64)
								count += c
								sum += dp.Sum
							}
						}
					}
				}
			}
		}
	}
	return count, sum
}

func collectAnalyticsEventsByType(reqs []recordedHTTPReq, eventType string) []gjson.Result {
	var out []gjson.Result
	for _, r := range reqs {
		if !strings.Contains(r.URL, "/analytics-events/events") {
			continue
		}
		for _, ev := range gjson.GetBytes(r.Body, "events").Array() {
			if ev.Get("event_type").Str == eventType {
				out = append(out, ev.Get("event_params"))
			}
		}
	}
	return out
}

func TestD2_WS426HandshakeTurnDonePreservesRecordAndCompletesViaHTTPFallback(t *testing.T) {
	ch := newClusterHarness(t)
	svc := New(Config{Host: ch.baseHost, Clock: ch.clock, NodeID: "node-a"})
	defer func() { _ = svc.Shutdown(context.Background()) }()
	ctx := context.Background()
	tok := makeJWT(1700000100, 1900000100)
	ua := "codex-tui/0.180.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.180.0)"

	// 1. Prepare a WebSocket turn and sync wire configuration onto its activeTurnRecord.
	out, err := svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: 7, SessionPoolSize: 4, TurnPoolSize: 5,
			LogicalThreadID: "thr-ws-426-fallback", TurnID: "01970000-0000-7000-8000-000000004261",
			PrepareTurnContext: simstate.PrepareTurnContext{
				TelemetryEnabled: true, WebSocket: true, Model: "gpt-5.3-codex",
			},
		},
		TurnAuthInput: TurnAuthInput{AccessToken: tok, PlanType: "plus", UserAgent: ua, Originator: "codex-tui"},
	})
	if err != nil {
		t.Fatalf("PrepareRequest: %v", err)
	}
	svc.SyncActiveTurnWire(SyncActiveTurnWireInput{
		AccountID: 7, LogicalThreadID: "thr-ws-426-fallback",
		FinalThreadID: out.Meta.FinalThreadID, FinalTurnID: out.Meta.FinalTurnID,
		Model: "gpt-5.3-codex", ServiceTier: "default", NumInputImages: 3,
		ApprovalPolicy: "on-request", SandboxMode: "workspace-write",
		HistoryInit: "supplied_history",
	})

	// 2. Upstream refuses WS upgrade with HTTP 426: Rust wire_tap emits headers(ws, 426) + turn_done(ws, 426).
	st426 := http.StatusUpgradeRequired
	connMs, wsDurMs := int64(35), int64(38)
	wsHdr426, _ := json.Marshal(BridgeWireObservation{
		Kind: ObsKindHeaders, Transport: "ws", Status: http.StatusUpgradeRequired, AccountID: 7,
		ThreadID: out.Meta.FinalThreadID, LogicalThreadID: "thr-ws-426-fallback",
		TurnID: out.Meta.FinalTurnID, RequestKind: "turn",
	})
	wsDone426, _ := json.Marshal(BridgeWireObservation{
		Kind: ObsKindTurnDone, Transport: "ws", Status: http.StatusUpgradeRequired, AccountID: 7,
		ThreadID: out.Meta.FinalThreadID, LogicalThreadID: "thr-ws-426-fallback",
		TurnID: out.Meta.FinalTurnID, RequestKind: "turn",
		CompletedStatus: "failed", ErrorCode: "upgrade_required",
		ObsTimingWire: ObsTimingWire{
			HTTPErrorStatus: &st426, ConnectMs: &connMs, DurationMs: &wsDurMs,
		},
	})
	svc.OnStdoutLine(wsHdr426)
	svc.OnStdoutLine(wsDone426)
	if err := svc.Flush(ctx); err != nil {
		t.Fatalf("Flush after WS 426: %v", err)
	}

	// Must NOT consume activeTurnRecord and must NOT emit any premature failed codex_turn_event!
	if gotRecs := svc.turns.DistinctCount(); gotRecs != 1 {
		t.Fatalf("expected activeTurnRecord to remain preserved (count=1) after turn_done(ws, 426), got %d", gotRecs)
	}
	if prematureTurns := collectAnalyticsEventsByType(ch.snapshotReqs(), EventTurn); len(prematureTurns) != 0 {
		t.Fatalf("turn_done(ws, 426) must NOT emit premature codex_turn_event, got %d: %v", len(prematureTurns), prematureTurns)
	}

	// 3. Go falls back to HTTP SSE for the SAME (thread_id, turn_id) WITHOUT re-calling PrepareRequest!
	httpHdr200, _ := json.Marshal(BridgeWireObservation{
		Kind: ObsKindHeaders, Transport: "http", Status: http.StatusOK, AccountID: 7,
		ThreadID: out.Meta.FinalThreadID, LogicalThreadID: "thr-ws-426-fallback",
		TurnID: out.Meta.FinalTurnID, RequestKind: "turn", TurnState: "ts-http-after-426",
	})
	ttftMs, httpDurMs := int64(52), int64(210)
	httpDone200, _ := json.Marshal(BridgeWireObservation{
		Kind: ObsKindTurnDone, Transport: "http", Status: http.StatusOK, AccountID: 7,
		ThreadID: out.Meta.FinalThreadID, LogicalThreadID: "thr-ws-426-fallback",
		TurnID: out.Meta.FinalTurnID, RequestKind: "turn",
		TurnState: "ts-http-after-426", ResponseID: "resp_http_after_426", CompletedStatus: "completed",
		ObsTimingWire: ObsTimingWire{TTFTMs: &ttftMs, DurationMs: &httpDurMs},
		ObsPayloadWire: ObsPayloadWire{
			Usage: &simstate.UsageObservation{InputTokens: 300, OutputTokens: 60, TotalTokens: 360},
		},
	})
	svc.OnStdoutLine(httpHdr200)
	svc.OnStdoutLine(httpDone200)
	if err := svc.Flush(ctx); err != nil {
		t.Fatalf("Flush after HTTP 200 fallback: %v", err)
	}
	if gotRecs := svc.turns.DistinctCount(); gotRecs != 0 {
		t.Fatalf("expected activeTurnRecord to be consumed on final HTTP 200 turn_done, got %d", gotRecs)
	}

	// Advance clock past jittered OTLP export interval to harvest metrics.
	ch.advance(2 * time.Minute)
	svc.TriggerOwnerTick(ctx)
	reqs := ch.snapshotReqs()

	// Assert OTLP metrics: 1x websocket.connect{success="false"}, 1x websocket.connect.duration_ms, 1x fallback_to_http!
	if gotConnFalse := sumExportedOTLPCounter(t, reqs, "codex.websocket.connect", map[string]string{"success": "false", "reauth": "false"}); gotConnFalse != 1 {
		t.Fatalf("codex.websocket.connect{success=false} = %d, want 1", gotConnFalse)
	}
	if gotConnTrue := sumExportedOTLPCounter(t, reqs, "codex.websocket.connect", map[string]string{"success": "true"}); gotConnTrue != 0 {
		t.Fatalf("codex.websocket.connect{success=true} = %d, want 0", gotConnTrue)
	}
	if durCnt, durSum := sumExportedOTLPHistogram(t, reqs, "codex.websocket.connect.duration_ms", map[string]string{"success": "false", "reauth": "false"}); durCnt != 1 || durSum != 35 {
		t.Fatalf("codex.websocket.connect.duration_ms{success=false} = (cnt=%d, sum=%v), want (1, 35)", durCnt, durSum)
	}
	if gotFallback := sumExportedOTLPCounter(t, reqs, "codex.transport.fallback_to_http", map[string]string{"reason": "unexpected_status", "http_status_code": "426"}); gotFallback != 1 {
		t.Fatalf("codex.transport.fallback_to_http{reason=unexpected_status,http_status_code=426} = %d, want 1", gotFallback)
	}
	if gotWSReq := sumExportedOTLPCounter(t, reqs, "codex.websocket.request", nil); gotWSReq != 0 {
		t.Fatalf("WS 426 handshake refusal must emit 0 codex.websocket.request, got %d", gotWSReq)
	}

	// Assert analytics events: 1x codex_thread_initialized + 1x codex_turn_event{status:"completed"} preserving record fields!
	inits := collectAnalyticsEventsByType(reqs, EventThreadInitialized)
	if len(inits) != 1 || inits[0].Get("initialization_mode").Str != "resumed" {
		t.Fatalf("expected 1 codex_thread_initialized with initialization_mode=resumed, got %v", inits)
	}
	turns := collectAnalyticsEventsByType(reqs, EventTurn)
	if len(turns) != 1 {
		t.Fatalf("expected exactly 1 final codex_turn_event, got %d: %v", len(turns), turns)
	}
	turnEP := turns[0]
	if turnEP.Get("turn_id").Str != out.Meta.FinalTurnID ||
		turnEP.Get("status").Str != "completed" ||
		turnEP.Get("turn_error").Value() != nil ||
		turnEP.Get("codex_error_kind").Value() != nil ||
		turnEP.Get("num_input_images").Int() != 3 ||
		turnEP.Get("initialization_mode").Str != "resumed" ||
		turnEP.Get("total_tokens").Int() != 360 {
		t.Fatalf("unexpected completed turn_event after WS 426 -> HTTP 200 fallback: %s", turnEP.Raw)
	}

	// 4. Even when BOTH headers(ws, 426) and turn_done(ws, 426) carry connect_ms (after 5m fallback window expires),
	// connect{success=false}, connect.duration_ms, and fallback_to_http are still recorded only ONCE for that turn.
	ch.advance(6 * time.Minute)
	out2, err := svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: 7, SessionPoolSize: 4, TurnPoolSize: 5,
			LogicalThreadID: "thr-ws-426-fallback", TurnID: "01970000-0000-7000-8000-000000004262",
			PrepareTurnContext: simstate.PrepareTurnContext{
				TelemetryEnabled: true, WebSocket: true, Model: "gpt-5.3-codex",
			},
		},
		TurnAuthInput: TurnAuthInput{AccessToken: tok, PlanType: "plus", UserAgent: ua, Originator: "codex-tui"},
	})
	if err != nil {
		t.Fatalf("PrepareRequest #2: %v", err)
	}
	connMs2 := int64(28)
	wsHdr426Both, _ := json.Marshal(BridgeWireObservation{
		Kind: ObsKindHeaders, Transport: "ws", Status: http.StatusUpgradeRequired, AccountID: 7,
		ThreadID: out2.Meta.FinalThreadID, LogicalThreadID: "thr-ws-426-fallback",
		TurnID: out2.Meta.FinalTurnID, RequestKind: "turn",
		ObsTimingWire: ObsTimingWire{ConnectMs: &connMs2},
	})
	wsDone426Both, _ := json.Marshal(BridgeWireObservation{
		Kind: ObsKindTurnDone, Transport: "ws", Status: http.StatusUpgradeRequired, AccountID: 7,
		ThreadID: out2.Meta.FinalThreadID, LogicalThreadID: "thr-ws-426-fallback",
		TurnID: out2.Meta.FinalTurnID, RequestKind: "turn",
		CompletedStatus: "failed", ErrorCode: "upgrade_required",
		ObsTimingWire: ObsTimingWire{HTTPErrorStatus: &st426, ConnectMs: &connMs2, DurationMs: &wsDurMs},
	})
	httpDone2, _ := json.Marshal(BridgeWireObservation{
		Kind: ObsKindTurnDone, Transport: "http", Status: http.StatusOK, AccountID: 7,
		ThreadID: out2.Meta.FinalThreadID, LogicalThreadID: "thr-ws-426-fallback",
		TurnID: out2.Meta.FinalTurnID, RequestKind: "turn",
		ResponseID: "resp_http_after_426_2", CompletedStatus: "completed",
		ObsTimingWire: ObsTimingWire{DurationMs: &httpDurMs},
	})
	svc.OnStdoutLine(wsHdr426Both)
	svc.OnStdoutLine(wsDone426Both)
	svc.OnStdoutLine(httpDone2)
	_ = svc.Flush(ctx)
	ch.advance(2 * time.Minute)
	svc.TriggerOwnerTick(ctx)

	reqs2 := ch.snapshotReqs()
	if gotConnFalse := sumExportedOTLPCounter(t, reqs2, "codex.websocket.connect", map[string]string{"success": "false"}); gotConnFalse != 2 {
		t.Fatalf("cumulative codex.websocket.connect{success=false} across 2 WS-426 turns = %d, want 2", gotConnFalse)
	}
	if durCnt, durSum := sumExportedOTLPHistogram(t, reqs2, "codex.websocket.connect.duration_ms", map[string]string{"success": "false"}); durCnt != 2 || durSum != 63 {
		t.Fatalf("cumulative codex.websocket.connect.duration_ms = (cnt=%d, sum=%v), want (2, 63)", durCnt, durSum)
	}
	if gotFallback := sumExportedOTLPCounter(t, reqs2, "codex.transport.fallback_to_http", map[string]string{"http_status_code": "426"}); gotFallback != 2 {
		t.Fatalf("cumulative codex.transport.fallback_to_http across 2 windows = %d, want 2", gotFallback)
	}
	if allTurns := collectAnalyticsEventsByType(reqs2, EventTurn); len(allTurns) != 2 || allTurns[1].Get("status").Str != "completed" {
		t.Fatalf("expected 2 completed codex_turn_events total, got %v", allTurns)
	}
}

func TestD2_UntrackedAuxHTTP200EmitsZeroOrphanTurnEvents(t *testing.T) {
	ch := newClusterHarness(t)
	svc := New(Config{Host: ch.baseHost, Clock: ch.clock, NodeID: "node-a"})
	defer func() { _ = svc.Shutdown(context.Background()) }()
	ctx := context.Background()
	tok := makeJWT(1700000100, 1900000100)
	ua := "codex-tui/0.180.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.180.0)"
	dur := int64(120)

	// Activate account owner auth first so even record-less raw observations have active telemetry auth.
	svc.TouchAccountOnRequest(ctx, 7, tok, "org_7", "", "plus", "", ua, "codex-tui", false, false, false)
	_ = svc.WaitAsync(ctx)

	cases := []struct {
		name         string
		reqKind      string
		threadSrc    string
		preferBorrow bool
	}{
		{name: "prefer_borrow_helper", reqKind: "turn", threadSrc: "user", preferBorrow: true},
		{name: "stage1_memory_helper", reqKind: "memory", threadSrc: "memory"},
		{name: "aux_helper_source", reqKind: "turn", threadSrc: "aux_helper", preferBorrow: true},
	}
	for i, tc := range cases {
		out, err := svc.PrepareRequest(ctx, PrepareInput{
			PrepareInput: simstate.PrepareInput{
				AccountID: 7, SessionPoolSize: 4, TurnPoolSize: 5,
				LogicalThreadID: "aux-thr-" + tc.name,
				TurnID:          "01970000-0000-7000-8000-00000000510" + strconv.Itoa(i),
				RequestKind:     tc.reqKind, ThreadSource: tc.threadSrc, PreferBorrow: tc.preferBorrow,
				PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.3-codex"},
			},
			TurnAuthInput: TurnAuthInput{AccessToken: tok, UserAgent: ua, Originator: "codex-tui"},
		})
		if err != nil {
			t.Fatalf("%s PrepareRequest: %v", tc.name, err)
		}
		for _, kind := range []string{ObsKindHeaders, ObsKindTurnStarted, ObsKindTurnDone} {
			b, _ := json.Marshal(BridgeWireObservation{
				Kind: kind, Transport: "http", Status: http.StatusOK, AccountID: 7,
				ThreadID: out.Meta.FinalThreadID, LogicalThreadID: out.Meta.LogicalThreadID,
				TurnID: out.Meta.FinalTurnID, RequestKind: out.Meta.EffectiveRequestKind,
				AuxHelper: true, ResponseID: "resp_" + tc.name, CompletedStatus: "completed",
				ObsTimingWire: ObsTimingWire{DurationMs: &dur},
			})
			svc.OnStdoutLine(b)
		}
	}
	// Also emit an unrecorded raw AuxHelper=true HTTP 200 observation directly on stdout.
	rawAux, _ := json.Marshal(BridgeWireObservation{
		Kind: ObsKindTurnDone, Transport: "http", Status: http.StatusOK, AccountID: 7,
		ThreadID:  "01970000-0000-7000-8000-000000005199",
		TurnID:    "01970000-0000-7000-8000-000000005198",
		AuxHelper: true, ResponseID: "resp_raw_aux", CompletedStatus: "completed",
		ObsTimingWire: ObsTimingWire{DurationMs: &dur},
	})
	svc.OnStdoutLine(rawAux)
	_ = svc.Flush(ctx)

	reqs := ch.snapshotReqs()
	if inits := collectAnalyticsEventsByType(reqs, EventThreadInitialized); len(inits) != 0 {
		t.Fatalf("untracked isAux HTTP 200 must emit 0 codex_thread_initialized, got %v", inits)
	}
	if turns := collectAnalyticsEventsByType(reqs, EventTurn); len(turns) != 0 {
		t.Fatalf("untracked isAux HTTP 200 must emit 0 orphaned codex_turn_event, got %v", turns)
	}
}

func TestD2_ForeignDynamicToolLoopFoldingAndToolsRegisteredSanitization(t *testing.T) {
	ch := newClusterHarness(t)
	svc := New(Config{Host: ch.baseHost, Clock: ch.clock, NodeID: "node-a"})
	defer func() { _ = svc.Shutdown(context.Background()) }()
	ctx := context.Background()
	tok := makeJWT(1700000100, 1900000100)
	ua := "codex-tui/0.180.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.180.0)"

	// 1. Direct unit checks on SanitizeOfficialToolExposures.
	if got := SanitizeOfficialToolExposures(map[string]int{"direct": 14, "deferred": 3}, nil, true); got["direct"] != 0 || got["deferred"] != 0 {
		t.Fatalf("synthesizedForeignClient without RegisteredTools must zero foreign bucket counts, got %+v", got)
	}
	if got := SanitizeOfficialToolExposures(map[string]int{
		"Bash": 1, "Read": 1, "TodoWrite": 1, "exec_command": 1, "apply_patch": 1,
	}, nil, false); got["direct"] != 2 {
		t.Fatalf("named exposure map must count only official tools (want direct=2), got %+v", got)
	}

	// 2. End-to-end 4-step mixed loop:
	//    Step 1: foreign tool "Bash" (registered tools mix foreign + 3 official) -> folded
	//    Step 2: official tool "exec_command" -> counted
	//    Step 3: foreign tool "TodoWrite" + private MCP "mcp__corp_jira__get" -> folded
	//    Step 4: final answer (no pending tool calls)
	//    Invariant: total_tool_call_count == 1, sampling_request_count == 2 (2 - 1 <= 1!), codex.tools.registered direct == 3!
	prepStep := func(step string, cont bool) PrepareOutput {
		out, err := svc.PrepareRequest(ctx, PrepareInput{
			PrepareInput: simstate.PrepareInput{
				AccountID: 7, SessionPoolSize: 4, TurnPoolSize: 5,
				SynthesizedThreadUUID: true, SynthesizedTurnUUID: true, IsToolContinuation: cont,
				LogicalThreadID: "mixed-foreign-official-loop", TurnID: step,
				PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.3-codex"},
			},
			TurnAuthInput: TurnAuthInput{AccessToken: tok, PlanType: "plus", UserAgent: ua, Originator: "codex-tui"},
		})
		if err != nil {
			t.Fatalf("PrepareRequest(%s): %v", step, err)
		}
		return out
	}

	dur := int64(150)
	s1 := prepStep("m-step-1", false)
	svc.SyncActiveTurnWire(SyncActiveTurnWireInput{
		AccountID: 7, LogicalThreadID: "mixed-foreign-official-loop",
		FinalThreadID: s1.Meta.FinalThreadID, FinalTurnID: s1.Meta.FinalTurnID,
		Model:         "gpt-5.3-codex",
		ToolExposures: map[string]int{"direct": 7},
		RegisteredTools: []ObservedToolCall{
			{Kind: "function", Name: "Bash"},
			{Kind: "function", Name: "Read"},
			{Kind: "function", Name: "TodoWrite"},
			{Kind: "mcp", ServerName: "corp_jira", Name: "get_issue"},
			{Kind: "shell", Name: "exec_command"},
			{Kind: "patch", Name: "apply_patch"},
			{Kind: "mcp", ServerName: "codex_apps", Name: "search"},
		},
	})
	obs1, _ := json.Marshal(BridgeWireObservation{
		Kind: ObsKindTurnDone, Transport: "http", Status: 200, AccountID: 7,
		ThreadID: s1.Meta.FinalThreadID, LogicalThreadID: "mixed-foreign-official-loop",
		TurnID: s1.Meta.FinalTurnID, ResponseID: "rm1", CompletedStatus: "completed",
		ObsTimingWire: ObsTimingWire{DurationMs: &dur},
		ObsPayloadWire: ObsPayloadWire{
			HasPendingToolCalls: true,
			Tools:               &simstate.ToolsObservation{Total: 1, DynamicTool: 1},
			ObservedTools:       []ObservedToolCall{{Kind: "dynamic", CallID: "c_f1", Name: "Bash"}},
		},
	})
	svc.OnStdoutLine(obs1)
	_ = svc.Flush(ctx)

	ch.advance(600 * time.Millisecond)
	s2 := prepStep("m-step-2", true)
	obs2, _ := json.Marshal(BridgeWireObservation{
		Kind: ObsKindTurnDone, Transport: "http", Status: 200, AccountID: 7,
		ThreadID: s2.Meta.FinalThreadID, LogicalThreadID: "mixed-foreign-official-loop",
		TurnID: s2.Meta.FinalTurnID, ResponseID: "rm2", CompletedStatus: "completed",
		ObsTimingWire: ObsTimingWire{DurationMs: &dur},
		ObsPayloadWire: ObsPayloadWire{
			HasPendingToolCalls: true,
			Tools:               &simstate.ToolsObservation{Total: 1, ShellCommand: 1},
			ObservedTools:       []ObservedToolCall{{Kind: "shell", CallID: "c_off_exec", Name: "exec_command"}},
		},
	})
	svc.OnStdoutLine(obs2)
	_ = svc.Flush(ctx)

	ch.advance(800 * time.Millisecond)
	s3 := prepStep("m-step-3", true)
	obs3, _ := json.Marshal(BridgeWireObservation{
		Kind: ObsKindTurnDone, Transport: "http", Status: 200, AccountID: 7,
		ThreadID: s3.Meta.FinalThreadID, LogicalThreadID: "mixed-foreign-official-loop",
		TurnID: s3.Meta.FinalTurnID, ResponseID: "rm3", CompletedStatus: "completed",
		ObsTimingWire: ObsTimingWire{DurationMs: &dur},
		ObsPayloadWire: ObsPayloadWire{
			HasPendingToolCalls: true,
			Tools:               &simstate.ToolsObservation{Total: 2, DynamicTool: 1, MCPTool: 1},
			ObservedTools: []ObservedToolCall{
				{Kind: "dynamic", CallID: "c_f2", Name: "TodoWrite"},
				{Kind: "mcp", CallID: "c_p1", ServerName: "corp_jira", Name: "get_issue"},
			},
		},
	})
	svc.OnStdoutLine(obs3)
	_ = svc.Flush(ctx)

	ch.advance(500 * time.Millisecond)
	s4 := prepStep("m-step-4", true)
	obs4, _ := json.Marshal(BridgeWireObservation{
		Kind: ObsKindTurnDone, Transport: "http", Status: 200, AccountID: 7,
		ThreadID: s4.Meta.FinalThreadID, LogicalThreadID: "mixed-foreign-official-loop",
		TurnID: s4.Meta.FinalTurnID, ResponseID: "rm4", CompletedStatus: "completed",
		ObsTimingWire:  ObsTimingWire{DurationMs: &dur},
		ObsPayloadWire: ObsPayloadWire{HasPendingToolCalls: false, Tools: &simstate.ToolsObservation{}},
	})
	svc.OnStdoutLine(obs4)
	_ = svc.Flush(ctx)

	ch.advance(2 * time.Minute)
	svc.TriggerOwnerTick(ctx)
	reqs := ch.snapshotReqs()

	turns := collectAnalyticsEventsByType(reqs, EventTurn)
	if len(turns) != 1 {
		t.Fatalf("expected 1 aggregated codex_turn_event, got %d", len(turns))
	}
	ep := turns[0]
	samplingReqCnt := ep.Get("sampling_request_count").Int()
	totalTools := ep.Get("total_tool_call_count").Int()
	if totalTools != 1 || ep.Get("shell_command_count").Int() != 1 || ep.Get("dynamic_tool_call_count").Int() != 0 ||
		ep.Get("mcp_tool_call_count").Int() != 0 || samplingReqCnt != 2 || samplingReqCnt-1 > totalTools {
		t.Fatalf("invariant sampling_request_count - 1 <= total_tool_call_count violated: sampling=%d total_tools=%d raw=%s",
			samplingReqCnt, totalTools, ep.Raw)
	}

	// Verify codex.tools.registered (and codex.tools.v2.registered) counted ONLY the 3 official tools (excluding Bash/Read/TodoWrite/corp_jira).
	for _, metricName := range []string{"codex.tools.registered", "codex.tools.v2.registered"} {
		cnt, sum := sumExportedOTLPHistogram(t, reqs, metricName, map[string]string{"exposure": "direct"})
		if cnt != 1 || sum != 3 {
			t.Fatalf("%s{exposure=direct} = (cnt=%d, sum=%v), want (1, 3)", metricName, cnt, sum)
		}
	}
}

func TestD2_StandaloneCompactionManualUserRequestedStandaloneTurn(t *testing.T) {
	ch := newClusterHarness(t)
	svc := New(Config{Host: ch.baseHost, Clock: ch.clock, NodeID: "node-a"})
	defer func() { _ = svc.Shutdown(context.Background()) }()
	ctx := context.Background()
	tok := makeJWT(1700000100, 1900000100)
	ua := "codex-tui/0.180.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.180.0)"

	// 1. Standalone /compact turn -> trigger="manual", reason="user_requested", phase="standalone_turn".
	compactOut, err := svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: 7, SessionPoolSize: 4, TurnPoolSize: 5,
			LogicalThreadID: "thr-compact", TurnID: "01970000-0000-7000-8000-000000006001",
			RequestKind:        "compact",
			PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.3-codex"},
		},
		TurnAuthInput: TurnAuthInput{AccessToken: tok, PlanType: "plus", UserAgent: ua, Originator: "codex-tui"},
	})
	if err != nil {
		t.Fatalf("PrepareRequest(compact): %v", err)
	}
	dur := int64(340)
	compactDone, _ := json.Marshal(BridgeWireObservation{
		Kind: ObsKindTurnDone, Transport: "http", Status: 200, AccountID: 7,
		ThreadID: compactOut.Meta.FinalThreadID, LogicalThreadID: "thr-compact",
		TurnID: compactOut.Meta.FinalTurnID, RequestKind: "compact",
		ResponseID: "resp_compact_1", CompletedStatus: "completed",
		ObsTimingWire: ObsTimingWire{DurationMs: &dur},
		ObsPayloadWire: ObsPayloadWire{
			Usage: &simstate.UsageObservation{InputTokens: 80000, CachedInputTokens: 20000, OutputTokens: 1500, TotalTokens: 81500},
		},
	})
	svc.OnStdoutLine(compactDone)

	// 2. Mid-turn auto compaction during regular turn -> trigger="auto", reason="context_limit", phase="mid_turn".
	autoOut, err := svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: 7, SessionPoolSize: 4, TurnPoolSize: 5,
			LogicalThreadID: "thr-compact", TurnID: "01970000-0000-7000-8000-000000006002",
			RequestKind:        "turn",
			PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.3-codex"},
		},
		TurnAuthInput: TurnAuthInput{AccessToken: tok, PlanType: "plus", UserAgent: ua, Originator: "codex-tui"},
	})
	if err != nil {
		t.Fatalf("PrepareRequest(auto): %v", err)
	}
	autoDone, _ := json.Marshal(BridgeWireObservation{
		Kind: ObsKindTurnDone, Transport: "http", Status: 200, AccountID: 7,
		ThreadID: autoOut.Meta.FinalThreadID, LogicalThreadID: "thr-compact",
		TurnID: autoOut.Meta.FinalTurnID, RequestKind: "turn",
		ResponseID: "resp_auto_1", CompletedStatus: "completed",
		ObsTimingWire:  ObsTimingWire{DurationMs: &dur},
		ObsPayloadWire: ObsPayloadWire{CompactionCompleted: true},
	})
	svc.OnStdoutLine(autoDone)
	_ = svc.Flush(ctx)

	reqs := ch.snapshotReqs()
	compEvents := collectAnalyticsEventsByType(reqs, EventCompaction)
	if len(compEvents) != 2 {
		t.Fatalf("expected 2 codex_compaction_event payloads, got %d: %v", len(compEvents), compEvents)
	}
	var standaloneEP, midTurnEP gjson.Result
	for _, ce := range compEvents {
		switch ce.Get("turn_id").Str {
		case compactOut.Meta.FinalTurnID:
			standaloneEP = ce
		case autoOut.Meta.FinalTurnID:
			midTurnEP = ce
		}
	}
	if standaloneEP.Get("trigger").Str != "manual" ||
		standaloneEP.Get("reason").Str != "user_requested" ||
		standaloneEP.Get("phase").Str != "standalone_turn" ||
		standaloneEP.Get("status").Str != "completed" ||
		standaloneEP.Get("active_context_tokens_before").Int() != 80000 ||
		standaloneEP.Get("compaction_summary_tokens").Int() != 1500 {
		t.Fatalf("unexpected standalone /compact event: %s", standaloneEP.Raw)
	}
	if midTurnEP.Get("trigger").Str != "auto" ||
		midTurnEP.Get("reason").Str != "context_limit" ||
		midTurnEP.Get("phase").Str != "mid_turn" {
		t.Fatalf("unexpected mid-turn compaction event: %s", midTurnEP.Raw)
	}
	for _, te := range collectAnalyticsEventsByType(reqs, EventTurn) {
		if te.Get("turn_id").Str == compactOut.Meta.FinalTurnID {
			if te.Get("compaction_ms").Int() != 340 || te.Get("sampling_ms").Int() != 0 {
				t.Fatalf("standalone /compact turn_event expected compaction_ms=340 sampling_ms=0, got %s", te.Raw)
			}
		}
	}
}

func TestD2_WSInStream400And429NeverEmitFallbackToHTTP(t *testing.T) {
	ch := newClusterHarness(t)
	svc := New(Config{Host: ch.baseHost, Clock: ch.clock, NodeID: "node-a"})
	defer func() { _ = svc.Shutdown(context.Background()) }()
	ctx := context.Background()
	tok := makeJWT(1700000100, 1900000100)
	ua := "codex-tui/0.180.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.180.0)"

	st400, st429 := http.StatusBadRequest, http.StatusTooManyRequests
	for _, nope := range []BridgeWireObservation{
		{Kind: ObsKindTurnDone, Transport: "ws", Status: 101, HTTPErrorStatus: &st400, CompletedStatus: "failed", ErrorCode: "invalid_request_error"},
		{Kind: ObsKindTurnDone, Transport: "ws", Status: 101, HTTPErrorStatus: &st429, CompletedStatus: "failed", ErrorCode: "usage_limit_reached"},
		{Kind: ObsKindTurnDone, Transport: "ws", Status: 400, HTTPErrorStatus: &st400, CompletedStatus: "failed"},
		{Kind: ObsKindTurnDone, Transport: "ws", Status: 429, HTTPErrorStatus: &st429, CompletedStatus: "failed"},
		{Kind: ObsKindHeaders, Transport: "ws", Status: 400},
		{Kind: ObsKindHeaders, Transport: "ws", Status: 429},
	} {
		if r, hs, ok := wsFallbackMetricTags(nope); ok {
			t.Fatalf("business 4xx obs (%+v) must NOT trigger fallback_to_http, got reason=%q status=%q", nope, r, hs)
		}
	}

	// End-to-end WS in-stream 400 and 429 turns must emit 0 codex.transport.fallback_to_http.
	dur, connMs := int64(90), int64(20)
	for i, tc := range []struct {
		errStatus int
		errCode   string
		wantKind  string
	}{
		{errStatus: http.StatusBadRequest, errCode: "invalid_request_error", wantKind: "invalid_request"},
		{errStatus: http.StatusTooManyRequests, errCode: "usage_limit_reached", wantKind: "usage_limit_reached"},
	} {
		turnID := "01970000-0000-7000-8000-00000000700" + strconv.Itoa(i+1)
		out, err := svc.PrepareRequest(ctx, PrepareInput{
			PrepareInput: simstate.PrepareInput{
				AccountID: 7, SessionPoolSize: 4, TurnPoolSize: 5,
				LogicalThreadID: "thr-ws-biz-4xx", TurnID: turnID,
				PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, WebSocket: true, Model: "gpt-5.3-codex"},
			},
			TurnAuthInput: TurnAuthInput{AccessToken: tok, PlanType: "plus", UserAgent: ua, Originator: "codex-tui"},
		})
		if err != nil {
			t.Fatalf("PrepareRequest(%d): %v", tc.errStatus, err)
		}
		stCode := tc.errStatus
		doneObs, _ := json.Marshal(BridgeWireObservation{
			Kind: ObsKindTurnDone, Transport: "ws", Status: http.StatusSwitchingProtocols, AccountID: 7,
			ThreadID: out.Meta.FinalThreadID, LogicalThreadID: "thr-ws-biz-4xx",
			TurnID: out.Meta.FinalTurnID, RequestKind: "turn",
			ResponseID: "resp_err_" + strconv.Itoa(tc.errStatus), CompletedStatus: "failed", ErrorCode: tc.errCode,
			ObsTimingWire: ObsTimingWire{HTTPErrorStatus: &stCode, ConnectMs: &connMs, DurationMs: &dur},
		})
		svc.OnStdoutLine(doneObs)
		_ = svc.Flush(ctx)
	}

	ch.advance(2 * time.Minute)
	svc.TriggerOwnerTick(ctx)
	reqs := ch.snapshotReqs()

	if gotFallback := sumExportedOTLPCounter(t, reqs, "codex.transport.fallback_to_http", nil); gotFallback != 0 {
		t.Fatalf("WS in-stream 400 / 429 must emit 0 codex.transport.fallback_to_http, got %d", gotFallback)
	}
	if gotWSCont := sumExportedOTLPCounter(t, reqs, "codex.websocket.continuation", nil); gotWSCont != 2 {
		t.Fatalf("expected 1 codex.websocket.continuation per confirmed WS 101 turn (total 2), got %d", gotWSCont)
	}
	turns := collectAnalyticsEventsByType(reqs, EventTurn)
	if len(turns) != 2 || turns[0].Get("codex_error_kind").Str != "invalid_request" || turns[1].Get("codex_error_kind").Str != "usage_limit_reached" {
		t.Fatalf("expected 2 failed turn_events (invalid_request, usage_limit_reached), got %v", turns)
	}
}

func TestD2_SuppliedHistoryResumedIdle15mProcessStartAndWSReconnectDedup(t *testing.T) {
	ch := newClusterHarness(t)
	svc := New(Config{Host: ch.baseHost, Clock: ch.clock, NodeID: "node-a"})
	defer func() { _ = svc.Shutdown(context.Background()) }()
	ctx := context.Background()
	tok := makeJWT(1700000100, 1900000100)
	ua := "codex-tui/0.180.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.180.0)"

	// 1. supplied_history maps to "resumed" in BOTH codex_thread_initialized and codex_turn_event.
	parentOut, err := svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: 7, SessionPoolSize: 4, TurnPoolSize: 5,
			LogicalThreadID: "thr-supplied-parent", TurnID: "01970000-0000-7000-8000-000000008001",
			PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.3-codex"},
		},
		TurnAuthInput: TurnAuthInput{AccessToken: tok, PlanType: "plus", UserAgent: ua, Originator: "codex-tui"},
	})
	if err != nil {
		t.Fatalf("PrepareRequest(supplied_history): %v", err)
	}
	svc.SyncActiveTurnWire(SyncActiveTurnWireInput{
		AccountID: 7, LogicalThreadID: "thr-supplied-parent",
		FinalThreadID: parentOut.Meta.FinalThreadID, FinalTurnID: parentOut.Meta.FinalTurnID,
		Model: "gpt-5.3-codex", HistoryInit: "supplied_history",
	})
	dur := int64(160)
	pHdr, _ := json.Marshal(BridgeWireObservation{
		Kind: ObsKindHeaders, Transport: "http", Status: 200, AccountID: 7,
		ThreadID: parentOut.Meta.FinalThreadID, LogicalThreadID: "thr-supplied-parent", TurnID: parentOut.Meta.FinalTurnID,
	})
	pDone, _ := json.Marshal(BridgeWireObservation{
		Kind: ObsKindTurnDone, Transport: "http", Status: 200, AccountID: 7,
		ThreadID: parentOut.Meta.FinalThreadID, LogicalThreadID: "thr-supplied-parent", TurnID: parentOut.Meta.FinalTurnID,
		ResponseID: "resp_sup_1", CompletedStatus: "completed", ObsTimingWire: ObsTimingWire{DurationMs: &dur},
	})
	svc.OnStdoutLine(pHdr)
	svc.OnStdoutLine(pDone)
	_ = svc.Flush(ctx)

	// 2. Guardian subagent child turn referencing known parent emits parent-side codex_guardian_review!
	guardOut, err := svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: 7, SessionPoolSize: 4, TurnPoolSize: 5, IsSubagent: true,
			LogicalThreadID: "thr-guardian-child", TurnID: "01970000-0000-7000-8000-000000008002",
			ParentThreadID: parentOut.Meta.FinalThreadID, ParentTurnID: parentOut.Meta.FinalTurnID,
			PrepareTurnContext: simstate.PrepareTurnContext{
				TelemetryEnabled: true, Model: "codex-auto-review", Subagent: "guardian",
			},
		},
		TurnAuthInput: TurnAuthInput{AccessToken: tok, PlanType: "plus", UserAgent: ua, Originator: "codex-tui"},
	})
	if err != nil {
		t.Fatalf("PrepareRequest(guardian): %v", err)
	}
	gDone, _ := json.Marshal(BridgeWireObservation{
		Kind: ObsKindTurnDone, Transport: "http", Status: 200, AccountID: 7,
		ThreadID: guardOut.Meta.FinalThreadID, LogicalThreadID: "thr-guardian-child", TurnID: guardOut.Meta.FinalTurnID,
		ResponseID: "resp_guard_1", CompletedStatus: "completed", ObsTimingWire: ObsTimingWire{DurationMs: &dur},
	})
	svc.OnStdoutLine(gDone)
	_ = svc.Flush(ctx)

	// 3. WS mid-stream disconnect + concurrent retry with same TurnID emits single completed terminal turn_event with sampling_retry_count=1.
	retryTurnID := "01970000-0000-7000-8000-000000008003"
	wsAttempt1, err := svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: 7, SessionPoolSize: 4, TurnPoolSize: 5,
			LogicalThreadID: "thr-supplied-parent", TurnID: retryTurnID,
			PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, WebSocket: true, Model: "gpt-5.3-codex"},
		},
		TurnAuthInput: TurnAuthInput{AccessToken: tok, PlanType: "plus", UserAgent: ua, Originator: "codex-tui"},
	})
	if err != nil {
		t.Fatalf("PrepareRequest(ws attempt 1): %v", err)
	}
	// Retry attempt 2 is already dispatched (linking rec2.prev = rec1) while attempt 1's WS disconnect turn_done arrives.
	wsAttempt2, err := svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: 7, SessionPoolSize: 4, TurnPoolSize: 5,
			LogicalThreadID: "thr-supplied-parent", TurnID: retryTurnID,
			PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, WebSocket: false, Model: "gpt-5.3-codex"},
		},
		TurnAuthInput: TurnAuthInput{AccessToken: tok, PlanType: "plus", UserAgent: ua, Originator: "codex-tui"},
	})
	if err != nil {
		t.Fatalf("PrepareRequest(retry attempt 2): %v", err)
	}
	wsDropObs, _ := json.Marshal(BridgeWireObservation{
		Kind: ObsKindTurnDone, Transport: "ws", Status: 101, AccountID: 7,
		ThreadID: wsAttempt1.Meta.FinalThreadID, LogicalThreadID: "thr-supplied-parent", TurnID: wsAttempt1.Meta.FinalTurnID,
		CompletedStatus: "failed", ErrorCode: "connection_closed", ObsTimingWire: ObsTimingWire{DurationMs: &dur},
	})
	retryOkObs, _ := json.Marshal(BridgeWireObservation{
		Kind: ObsKindTurnDone, Transport: "http", Status: 200, AccountID: 7,
		ThreadID: wsAttempt2.Meta.FinalThreadID, LogicalThreadID: "thr-supplied-parent", TurnID: wsAttempt2.Meta.FinalTurnID,
		ResponseID: "resp_retry_ok", CompletedStatus: "completed", ObsTimingWire: ObsTimingWire{DurationMs: &dur},
	})
	svc.OnStdoutLine(wsDropObs)
	svc.OnStdoutLine(retryOkObs)
	_ = svc.Flush(ctx)

	// 4. Advance >= 15m (16m) to trigger idle park: ProcessStartRecorded MUST remain true and warm resume emits 0 duplicate process.start.
	ch.advance(16 * time.Minute)
	svc.TriggerOwnerTick(ctx)
	rawState, okState := svc.Store().GetFresh(ctx, simstate.KeyClientState(7), simstate.TTLClientState)
	var parked ClientState
	if !okState || json.Unmarshal(rawState, &parked) != nil || !parked.ProcessStartRecorded || parked.ProcessResidentUntilMs <= 0 || parked.LastActiveMs != 0 {
		t.Fatalf("15m idle park must preserve ProcessStartRecorded=true and ProcessResidentUntilMs>0, got ok=%v st=%+v", okState, parked)
	}
	ch.advance(1 * time.Hour)
	_, err = svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: 7, SessionPoolSize: 4, TurnPoolSize: 5,
			LogicalThreadID: "thr-supplied-parent", TurnID: "01970000-0000-7000-8000-000000008004",
			PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.3-codex"},
		},
		TurnAuthInput: TurnAuthInput{AccessToken: tok, PlanType: "plus", UserAgent: ua, Originator: "codex-tui"},
	})
	if err != nil {
		t.Fatalf("warm resume PrepareRequest: %v", err)
	}
	_ = svc.WaitAsync(ctx)
	ch.advance(2 * time.Minute)
	svc.TriggerOwnerTick(ctx)

	reqs := ch.snapshotReqs()
	if gotProcStarts := sumExportedOTLPCounter(t, reqs, "codex.process.start", nil); gotProcStarts != 1 {
		t.Fatalf("codex.process.start after 15m idle park + warm resume = %d, want 1", gotProcStarts)
	}

	var sawParentInitResumed, sawParentTurnResumed, sawRetryCompleted bool
	retryTurnEvents := 0
	for _, ie := range collectAnalyticsEventsByType(reqs, EventThreadInitialized) {
		if ie.Get("thread_id").Str == parentOut.Meta.FinalThreadID && ie.Get("initialization_mode").Str == "resumed" {
			sawParentInitResumed = true
		}
	}
	for _, te := range collectAnalyticsEventsByType(reqs, EventTurn) {
		switch te.Get("turn_id").Str {
		case parentOut.Meta.FinalTurnID:
			if te.Get("initialization_mode").Str == "resumed" {
				sawParentTurnResumed = true
			}
		case wsAttempt2.Meta.FinalTurnID:
			retryTurnEvents++
			if te.Get("status").Str == "completed" && te.Get("sampling_retry_count").Int() == 1 {
				sawRetryCompleted = true
			}
		}
	}
	if !sawParentInitResumed || !sawParentTurnResumed {
		t.Fatalf("expected supplied_history -> initialization_mode=resumed in both thread_init (%v) and turn_event (%v)",
			sawParentInitResumed, sawParentTurnResumed)
	}
	if retryTurnEvents != 1 || !sawRetryCompleted {
		t.Fatalf("expected single deduplicated completed turn_event with sampling_retry_count=1 on WS disconnect retry, got count=%d ok=%v",
			retryTurnEvents, sawRetryCompleted)
	}
	guardians := collectAnalyticsEventsByType(reqs, EventGuardianReview)
	if len(guardians) != 1 || guardians[0].Get("thread_id").Str != parentOut.Meta.FinalThreadID ||
		guardians[0].Get("decision").Str != "approved" {
		t.Fatalf("expected 1 parent-side codex_guardian_review event, got %v", guardians)
	}
}
