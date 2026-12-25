package bgtelemetry

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/simstate"
)

func TestP0_1ForeignToolsAndPrivateMCPSuppressedConsistentWithOTLP(t *testing.T) {
	for _, okCase := range [][2]string{
		{"codex_tui", "open"}, {"CODEX_APPS", "search"},
		{"", "mcp__codex_tui__open"}, {"", "MCP__CODEX_APPS__fetch"},
	} {
		if !IsFirstPartyCodexMCPServer(okCase[0], okCase[1]) {
			t.Fatalf("IsFirstPartyCodexMCPServer(%q, %q) = false, want true", okCase[0], okCase[1])
		}
	}
	for _, badCase := range [][2]string{
		{"company_jira", "get_issue"}, {"alice_obsidian", "read"}, {"linear", "list_issues"},
		{"mcp", "search"}, {"", "search"}, {"", "mcp__alice_obsidian__read"},
		{"", "mcp__codex_tui__"}, {"company_jira", "mcp__codex_tui__spoof"}, {"codex_appſ", "x"},
	} {
		if IsFirstPartyCodexMCPServer(badCase[0], badCase[1]) {
			t.Fatalf("IsFirstPartyCodexMCPServer(%q, %q) = true, want false", badCase[0], badCase[1])
		}
	}
	if IsReportableAnalyticsTool(ToolCategoryDynamic, "", "Bash") ||
		IsReportableAnalyticsTool(ToolCategoryBuiltinHarness, "", "tool_search") ||
		IsReportableAnalyticsTool(ToolCategoryMCP, "company_jira", "get_issue") ||
		!IsReportableAnalyticsTool(ToolCategoryMCP, "", "mcp__codex_apps__search") ||
		!IsReportableAnalyticsTool(ToolCategoryCommand, "", "exec_command") {
		t.Fatal("IsReportableAnalyticsTool mismatch")
	}

	// Verify BOTH wire_tap mode (obs.Tools + obs.ObservedTools) and nil-Tools mode produce identical sanitized counts.
	for _, withWireTools := range []bool{true, false} {
		var agg simstate.PendingTurnAggregate
		agg.TurnID, agg.StartedAtMs = "01970000-0000-7000-8000-000000000101", 1000
		var wireTools *simstate.ToolsObservation
		if withWireTools {
			wireTools = &simstate.ToolsObservation{
				Total: 11, ShellCommand: 1, FileChange: 1, MCPTool: 4, DynamicTool: 5,
			}
		}
		obs := BridgeWireObservation{
			Kind: ObsKindTurnDone, Status: 200, ResponseID: "resp_mix_1", CompletedStatus: "completed",
			ObsPayloadWire: ObsPayloadWire{
				Tools: wireTools,
				ObservedTools: []ObservedToolCall{
					{Kind: "dynamic", CallID: "c1", Name: "Bash"},
					{Kind: "function", CallID: "c2", Name: "Read"},
					{Kind: "function", CallID: "c3", Name: "Edit"},
					{Kind: "dynamic", CallID: "c4", Name: "TodoWrite"},
					{Kind: "function", CallID: "c5", Name: "lookup_ticket"},
					{Kind: "mcp", CallID: "c6", Name: "mcp__alice_obsidian__read"},
					{Kind: "mcp", CallID: "c7", ServerName: "company_jira", Name: "get_ticket"},
					{Kind: "mcp", CallID: "c8", Name: "mcp__codex_tui__open"},
					{Kind: "mcp", CallID: "c9", ServerName: "codex_apps", Name: "fetch_doc"},
					{Kind: "shell", CallID: "c10", Name: "exec_command"},
					{Kind: "patch", CallID: "c11", Name: "apply_patch"},
				},
			},
		}
		mergeStepIntoAggregate(&agg, obs, 1500)
		if agg.Tools.Total != 4 || agg.Tools.ShellCommand != 1 || agg.Tools.FileChange != 1 ||
			agg.Tools.MCPTool != 2 || agg.Tools.DynamicTool != 0 || len(agg.PendingTools) != 4 {
			t.Fatalf("withWireTools=%v unexpected agg.Tools=%+v pending=%d", withWireTools, agg.Tools, len(agg.PendingTools))
		}

		p := testTUIPersona()
		finalObs := applyAggregateToObs(obs, &agg, 1500)
		raw, err := BuildTurnEventsPayload(TurnAnalyticsInput{
			Persona: p, ThreadID: "01970000-0000-7000-8000-000000000100", TurnID: agg.TurnID,
			Model: "gpt-5.3-codex", StartedAtMs: 1000, CompletedAtMs: 1500, ToolRecords: agg.PendingTools,
		}, finalObs)
		if err != nil {
			t.Fatalf("BuildTurnEventsPayload: %v", err)
		}
		for _, leaked := range []string{"Bash", "TodoWrite", "lookup_ticket", "alice_obsidian", "company_jira", EventDynamicToolCall} {
			if strings.Contains(string(raw), leaked) {
				t.Fatalf("leaked foreign/private identifier %q in analytics payload: %s", leaked, string(raw))
			}
		}
		evs := gjson.GetBytes(raw, "events").Array()
		turnEP := evs[len(evs)-1].Get("event_params")
		if turnEP.Get("total_tool_call_count").Int() != 4 || turnEP.Get("dynamic_tool_call_count").Int() != 0 ||
			turnEP.Get("mcp_tool_call_count").Int() != 2 {
			t.Fatalf("turn tool counts mismatch: %s", turnEP.Raw)
		}
		sh := NewOtelMinuteShard(100, "node-1", 1_000_000)
		sh.RecordTurnStepMetrics(p, "gpt-5.3-codex", "vscode", false, finalObs, true, false, false, true, nil, agg.Tools.Total, 1_000_000)
		var sawToolHist bool
		for _, h := range sh.Histograms {
			if h.Name == "codex.turn.tool.call" {
				sawToolHist = true
				if h.Count != 1 || h.Sum != 4 {
					t.Fatalf("OTLP codex.turn.tool.call = (cnt=%d, sum=%v), want (1, 4)", h.Count, h.Sum)
				}
			}
		}
		if !sawToolHist {
			t.Fatal("missing OTLP codex.turn.tool.call histogram")
		}
	}
}

func TestP0_1ForeignToolLoopHoldsPendingAndAggregatesSingleTurnEvent(t *testing.T) {
	ch := newClusterHarness(t)
	svc := New(Config{Host: ch.baseHost, Clock: ch.clock, NodeID: "node-a"})
	defer func() { _ = svc.Shutdown(context.Background()) }()
	ctx := context.Background()
	tok := makeJWT(1700000100, 1900000100)
	ua := "codex-tui/0.179.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.179.0)"

	prep := func(step string, cont bool) PrepareOutput {
		out, err := svc.PrepareRequest(ctx, PrepareInput{
			PrepareInput: simstate.PrepareInput{
				AccountID: 7, SessionPoolSize: 4, TurnPoolSize: 5,
				SynthesizedThreadUUID: true, SynthesizedTurnUUID: true, IsToolContinuation: cont,
				LogicalThreadID: "cc-foreign-loop", TurnID: step,
				PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.3-codex"},
			},
			TurnAuthInput: TurnAuthInput{AccessToken: tok, UserAgent: ua, Originator: "codex-tui"},
		})
		if err != nil {
			t.Fatalf("PrepareRequest(%s): %v", step, err)
		}
		return out
	}

	dur := int64(200)
	ttft := int64(45)
	s1 := prep("step-1", false)
	b1, _ := json.Marshal(BridgeWireObservation{
		Kind: ObsKindTurnDone, Status: 200, AccountID: 7, ThreadID: s1.Meta.FinalThreadID,
		LogicalThreadID: "cc-foreign-loop", TurnID: s1.Meta.FinalTurnID, ResponseID: "r1", CompletedStatus: "completed",
		ObsTimingWire: ObsTimingWire{TTFTMs: &ttft, DurationMs: &dur},
		ObsPayloadWire: ObsPayloadWire{
			HasPendingToolCalls: true,
			Usage:               &simstate.UsageObservation{InputTokens: 100, OutputTokens: 20, TotalTokens: 120},
			Tools:               &simstate.ToolsObservation{Total: 1, DynamicTool: 1},
			ObservedTools:       []ObservedToolCall{{Kind: "dynamic", CallID: "c_bash", Name: "Bash"}},
		},
	})
	svc.OnStdoutLine(b1)
	_ = svc.WaitAsync(ctx)

	ch.advance(1200 * time.Millisecond)
	s2 := prep("step-2", true)
	b2, _ := json.Marshal(BridgeWireObservation{
		Kind: ObsKindTurnDone, Status: 200, AccountID: 7, ThreadID: s2.Meta.FinalThreadID,
		LogicalThreadID: "cc-foreign-loop", TurnID: s2.Meta.FinalTurnID, ResponseID: "r2", CompletedStatus: "completed",
		ObsTimingWire: ObsTimingWire{DurationMs: &dur},
		ObsPayloadWire: ObsPayloadWire{
			HasPendingToolCalls: true,
			Usage:               &simstate.UsageObservation{InputTokens: 150, OutputTokens: 30, TotalTokens: 180},
			Tools:               &simstate.ToolsObservation{Total: 2, MCPTool: 1, DynamicTool: 1},
			ObservedTools: []ObservedToolCall{
				{Kind: "dynamic", CallID: "c_edit", Name: "Edit"},
				{Kind: "mcp", CallID: "c_priv", Name: "mcp__linear__list_issues"},
			},
		},
	})
	svc.OnStdoutLine(b2)
	_ = svc.WaitAsync(ctx)

	ch.advance(1500 * time.Millisecond)
	s3 := prep("step-3", true)
	b3, _ := json.Marshal(BridgeWireObservation{
		Kind: ObsKindTurnDone, Status: 200, AccountID: 7, ThreadID: s3.Meta.FinalThreadID,
		LogicalThreadID: "cc-foreign-loop", TurnID: s3.Meta.FinalTurnID, ResponseID: "r3", CompletedStatus: "completed",
		ObsTimingWire: ObsTimingWire{DurationMs: &dur},
		ObsPayloadWire: ObsPayloadWire{
			HasPendingToolCalls: false,
			Usage:               &simstate.UsageObservation{InputTokens: 200, OutputTokens: 50, TotalTokens: 250},
			Tools:               &simstate.ToolsObservation{},
		},
	})
	svc.OnStdoutLine(b3)
	_ = svc.WaitAsync(ctx)

	// Companion check: official exec_command + apply_patch multi-step loop still preserves real multi-step count & tool_blocking_ms.
	prepOfficial := func(step string, cont bool) PrepareOutput {
		out, err := svc.PrepareRequest(ctx, PrepareInput{
			PrepareInput: simstate.PrepareInput{
				AccountID: 7, SessionPoolSize: 4, TurnPoolSize: 5,
				SynthesizedThreadUUID: true, SynthesizedTurnUUID: true, IsToolContinuation: cont,
				LogicalThreadID: "official-tool-loop", TurnID: step,
				PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.3-codex"},
			},
			TurnAuthInput: TurnAuthInput{AccessToken: tok, UserAgent: ua, Originator: "codex-tui"},
		})
		if err != nil {
			t.Fatalf("PrepareRequest(%s): %v", step, err)
		}
		return out
	}
	ch.advance(500 * time.Millisecond)
	o1 := prepOfficial("off-1", false)
	ob1, _ := json.Marshal(BridgeWireObservation{
		Kind: ObsKindTurnDone, Status: 200, AccountID: 7, ThreadID: o1.Meta.FinalThreadID,
		LogicalThreadID: "official-tool-loop", TurnID: o1.Meta.FinalTurnID, ResponseID: "ro1", CompletedStatus: "completed",
		ObsTimingWire: ObsTimingWire{DurationMs: &dur},
		ObsPayloadWire: ObsPayloadWire{
			HasPendingToolCalls: true,
			Tools:               &simstate.ToolsObservation{Total: 1, ShellCommand: 1},
			ObservedTools:       []ObservedToolCall{{Kind: "shell", CallID: "c_exec", Name: "exec_command"}},
		},
	})
	svc.OnStdoutLine(ob1)
	_ = svc.WaitAsync(ctx)

	ch.advance(700 * time.Millisecond)
	o2 := prepOfficial("off-2", true)
	ob2, _ := json.Marshal(BridgeWireObservation{
		Kind: ObsKindTurnDone, Status: 200, AccountID: 7, ThreadID: o2.Meta.FinalThreadID,
		LogicalThreadID: "official-tool-loop", TurnID: o2.Meta.FinalTurnID, ResponseID: "ro2", CompletedStatus: "completed",
		ObsTimingWire:  ObsTimingWire{DurationMs: &dur},
		ObsPayloadWire: ObsPayloadWire{HasPendingToolCalls: false, Tools: &simstate.ToolsObservation{}},
	})
	svc.OnStdoutLine(ob2)
	_ = svc.WaitAsync(ctx)

	turnByID := map[string]gjson.Result{}
	for _, r := range ch.snapshotReqs() {
		if !strings.Contains(r.URL, "/analytics-events/events") {
			continue
		}
		for _, ev := range gjson.GetBytes(r.Body, "events").Array() {
			et := ev.Get("event_type").Str
			if et == EventDynamicToolCall || et == EventMCPToolCall {
				t.Fatalf("foreign/private tool leaked detail event: %s", ev.Raw)
			}
			if et == EventTurn {
				ep := ev.Get("event_params")
				turnByID[ep.Get("turn_id").Str] = ep
			}
		}
	}
	foreignEP, ok := turnByID[s1.Meta.FinalTurnID]
	if !ok {
		t.Fatalf("missing folded foreign-tool codex_turn_event for %s (got=%v)", s1.Meta.FinalTurnID, turnByID)
	}
	if foreignEP.Get("sampling_request_count").Int() != 1 || foreignEP.Get("tool_blocking_ms").Int() != 0 ||
		foreignEP.Get("total_tool_call_count").Int() != 0 || foreignEP.Get("dynamic_tool_call_count").Int() != 0 ||
		foreignEP.Get("sampling_ms").Int() != 600 || foreignEP.Get("input_tokens").Int() != 450 ||
		foreignEP.Get("output_tokens").Int() != 100 || foreignEP.Get("total_tokens").Int() != 550 {
		t.Fatalf("expected folded 1-step self-consistent codex_turn_event with summed sampling_ms/tokens, got %s", foreignEP.Raw)
	}
	officialEP, ok := turnByID[o1.Meta.FinalTurnID]
	if !ok || officialEP.Get("sampling_request_count").Int() != 2 || officialEP.Get("tool_blocking_ms").Int() != 500 ||
		officialEP.Get("total_tool_call_count").Int() != 1 || officialEP.Get("shell_command_count").Int() != 1 {
		t.Fatalf("expected official exec_command 2-step turn event with tool_blocking_ms=500, got %s", officialEP.Raw)
	}
}

func TestHTTPFallbackFiveMinuteWindowAndProbeAnalyticsClosure(t *testing.T) {
	ch := newClusterHarness(t)
	svc := New(Config{Host: ch.baseHost, Clock: ch.clock, NodeID: "node-a"})
	defer func() { _ = svc.Shutdown(context.Background()) }()
	ctx := context.Background()
	tok := makeJWT(1700000100, 1900000100)
	ua := "codex-tui/0.179.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.179.0)"
	dur := int64(150)

	runTurn := func(turnID, transport string, isProbe bool) PrepareOutput {
		out, err := svc.PrepareRequest(ctx, PrepareInput{
			PrepareInput: simstate.PrepareInput{
				AccountID: 7, IsProbe: isProbe, SessionPoolSize: 4, TurnPoolSize: 5,
				LogicalThreadID: "thr-" + turnID, TurnID: turnID,
				PrepareTurnContext: simstate.PrepareTurnContext{
					TelemetryEnabled: true, WebSocket: transport == "ws", Model: "gpt-5.3-codex",
				},
			},
			TurnAuthInput: TurnAuthInput{AccessToken: tok, UserAgent: ua, Originator: "codex-tui"},
		})
		if err != nil {
			t.Fatalf("PrepareRequest(%s): %v", turnID, err)
		}
		status := 200
		if transport == "ws" {
			status = 101
		}
		obs, _ := json.Marshal(BridgeWireObservation{
			Kind: ObsKindTurnDone, Transport: transport, Status: status, AccountID: 7,
			ThreadID: out.Meta.FinalThreadID, LogicalThreadID: out.Meta.LogicalThreadID,
			TurnID: out.Meta.FinalTurnID, RequestKind: out.Meta.EffectiveRequestKind,
			AuxHelper: out.Meta.AuxHelper, ResponseID: "resp-" + turnID, CompletedStatus: "completed",
			ObsTimingWire: ObsTimingWire{DurationMs: &dur},
		})
		svc.OnStdoutLine(obs)
		_ = svc.Flush(ctx)
		return out
	}

	countExportedFallback := func() int {
		cnt := 0
		for _, r := range ch.snapshotReqs() {
			if strings.Contains(r.URL, "/otlp/v1/metrics") && strings.Contains(string(r.Body), `"codex.transport.fallback_to_http"`) {
				bodyStr := string(r.Body)
				for _, requiredTag := range []string{`"responses_websocket"`, `"reason"`, `"http_status_code"`} {
					if !strings.Contains(bodyStr, requiredTag) {
						t.Fatalf("fallback_to_http missing official tag %s: %s", requiredTag, bodyStr)
					}
				}
				cnt++
			}
		}
		return cnt
	}

	// 1. Healthy WS turn and ordinary HTTP turns without a WS failure emit 0 fallback_to_http.
	_ = runTurn("01970000-0000-7000-8000-000000000901", "ws", false)
	_ = runTurn("01970000-0000-7000-8000-000000000902", "http", false)
	ch.advance(65 * time.Second)
	svc.TriggerOwnerTick(ctx)
	if got := countExportedFallback(); got != 0 {
		t.Fatalf("healthy WS and pure HTTP turns must emit 0 fallback_to_http, got %d", got)
	}

	// 2. Genuine WS 426 Upgrade Required handshake + repeated WS failure within 5m -> exactly 1 fallback_to_http with reason=unexpected_status & http_status_code=426!
	for _, tid := range []string{"01970000-0000-7000-8000-000000000911", "01970000-0000-7000-8000-000000000912"} {
		ws426, _ := json.Marshal(BridgeWireObservation{
			Kind: ObsKindHeaders, Transport: "ws", Status: 426, AccountID: 7,
			ThreadID: "01970000-0000-7000-8000-000000000900", TurnID: tid, RequestKind: "turn",
		})
		svc.OnStdoutLine(ws426)
	}
	_ = svc.Flush(ctx)
	ch.advance(2 * time.Minute)
	svc.TriggerOwnerTick(ctx)
	if got := countExportedFallback(); got != 1 {
		t.Fatalf("WS 426 fallback must emit 1 fallback_to_http in 5m window, got %d", got)
	}
	countThreadInits := func() int {
		cnt := 0
		for _, r := range ch.snapshotReqs() {
			if !strings.Contains(r.URL, "/analytics-events/events") {
				continue
			}
			for _, ev := range gjson.GetBytes(r.Body, "events").Array() {
				if ev.Get("event_type").Str == EventThreadInitialized {
					cnt++
				}
			}
		}
		return cnt
	}

	_ = runTurn("01970000-0000-7000-8000-000000000903", "http", false)
	initsBeforeProbe := countThreadInits()
	ch.advance(1 * time.Minute)
	probeOut := runTurn("probe-1", "http", true)
	if got := countThreadInits(); got != initsBeforeProbe {
		t.Fatalf("IsProbe must not emit codex_thread_initialized (before=%d after=%d)", initsBeforeProbe, got)
	}
	// Also test a cold-account probe (account 8) to ensure fresh probe threads never emit codex_thread_initialized either!
	coldProbeOut, err := svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: 8, IsProbe: true, SessionPoolSize: 4, TurnPoolSize: 5,
			PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.3-codex"},
		},
		TurnAuthInput: TurnAuthInput{AccessToken: tok, UserAgent: ua, Originator: "codex-tui"},
	})
	if err != nil {
		t.Fatalf("cold probe PrepareRequest: %v", err)
	}
	coldObs, _ := json.Marshal(BridgeWireObservation{
		Kind: ObsKindTurnDone, Transport: "http", Status: 200, AccountID: 8,
		ThreadID: coldProbeOut.Meta.FinalThreadID, LogicalThreadID: coldProbeOut.Meta.LogicalThreadID,
		TurnID: coldProbeOut.Meta.FinalTurnID, RequestKind: "probe", AuxHelper: true,
		ResponseID: "resp-cold-probe", CompletedStatus: "completed", ObsTimingWire: ObsTimingWire{DurationMs: &dur},
	})
	svc.OnStdoutLine(coldObs)
	_ = svc.Flush(ctx)
	if got := countThreadInits(); got != initsBeforeProbe {
		t.Fatalf("cold IsProbe must not emit codex_thread_initialized (before=%d after=%d)", initsBeforeProbe, got)
	}
	ch.advance(65 * time.Second)
	svc.TriggerOwnerTick(ctx)
	if got := countExportedFallback(); got != 1 { // pure-HTTP cold probe on account 8 must NOT emit a spurious fallback_to_http
		t.Fatalf("pure-HTTP cold probe must not emit fallback_to_http (want 1, got %d)", got)
	}

	// 3. After 5m window expires on account 7, pure HTTP still emits 0 new fallback_to_http, whereas a new WS 529 failure emits 1 new fallback_to_http.
	ch.advance(2 * time.Minute)
	_ = runTurn("01970000-0000-7000-8000-000000000904", "http", false)
	ch.advance(65 * time.Second)
	svc.TriggerOwnerTick(ctx)
	if got := countExportedFallback(); got != 1 {
		t.Fatalf("pure HTTP turn after 5m window must not emit fallback_to_http (want 1, got %d)", got)
	}
	ws529, _ := json.Marshal(BridgeWireObservation{
		Kind: ObsKindHeaders, Transport: "ws", Status: 529, AccountID: 7,
		ThreadID: "01970000-0000-7000-8000-000000000900", TurnID: "01970000-0000-7000-8000-000000000913", RequestKind: "turn",
	})
	svc.OnStdoutLine(ws529)
	_ = svc.Flush(ctx)
	ch.advance(65 * time.Second)
	svc.TriggerOwnerTick(ctx)
	if got := countExportedFallback(); got != 2 {
		t.Fatalf("WS 529 failure after 5m window must emit a 2nd fallback_to_http (want 2, got %d)", got)
	}

	// 4. Verify IsProbe with TelemetryEnabled=true emitted 1 clean codex_turn_event and created 0 thr:meta for probe thread!
	sawProbeTurnEvent, sawColdProbeTurnEvent := false, false
	for _, r := range ch.snapshotReqs() {
		if !strings.Contains(r.URL, "/analytics-events/events") {
			continue
		}
		for _, ev := range gjson.GetBytes(r.Body, "events").Array() {
			if ev.Get("event_type").Str == EventTurn {
				switch ev.Get("event_params.turn_id").Str {
				case probeOut.Meta.FinalTurnID:
					sawProbeTurnEvent = true
				case coldProbeOut.Meta.FinalTurnID:
					sawColdProbeTurnEvent = true
				}
			}
		}
	}
	if !sawProbeTurnEvent || !sawColdProbeTurnEvent {
		t.Fatalf("expected IsProbe with TelemetryEnabled=true to emit clean codex_turn_event (active=%v cold=%v)",
			sawProbeTurnEvent, sawColdProbeTurnEvent)
	}
	if _, found := svc.Store().GetFresh(ctx, simstate.KeyThreadMeta(8, coldProbeOut.Meta.FinalThreadID), simstate.TTLThreadMeta); found {
		t.Fatal("IsProbe must never persist thr:meta")
	}
}

func TestP1_5BuildTurnEventsPayloadPlacesTurnEventLast(t *testing.T) {
	act := "search"
	qCnt := uint64(1)
	raw, err := BuildTurnEventsPayload(TurnAnalyticsInput{
		Persona: testTUIPersona(), ThreadID: "01970000-0000-7000-8000-000000000201",
		TurnID: "01970000-0000-7000-8000-000000000202", Model: "gpt-5.3-codex",
		StartedAtMs: 1000, CompletedAtMs: 1800,
		ToolRecords: []simstate.PendingToolRecord{
			{CallID: "c_cmd", ToolName: "exec_command", Kind: "shell", OriginatingResponseID: "r1", Resolved: true, Success: true},
			{CallID: "c_fc", ToolName: "apply_patch", Kind: "patch", OriginatingResponseID: "r1", Resolved: true, Success: true},
			{CallID: "c_mcp", ToolName: "mcp__codex_apps__search", Kind: "mcp", OriginatingResponseID: "r1", Resolved: true, Success: true},
		},
		WebSearchCalls: []simstate.ObservedWebSearchCall{{ID: "ws_1", Action: &act, QueryCount: &qCnt, OriginatingResponseID: "r1"}},
		ImageGenCalls:  []simstate.ObservedImageGenCall{{CallID: "ig_1", Status: "completed", OriginatingResponseID: "r1"}},
	}, BridgeWireObservation{
		Kind: ObsKindTurnDone, Status: 200, ResponseID: "r2", CompletedStatus: "completed",
		ObsPayloadWire: ObsPayloadWire{
			CompactionCompleted: true,
			Tools:               &simstate.ToolsObservation{Total: 5, ShellCommand: 1, FileChange: 1, MCPTool: 1, WebSearch: 1, ImageGeneration: 1},
		},
	})
	if err != nil {
		t.Fatalf("BuildTurnEventsPayload: %v", err)
	}
	var gotTypes []string
	for _, ev := range gjson.GetBytes(raw, "events").Array() {
		gotTypes = append(gotTypes, ev.Get("event_type").Str)
	}
	wantTypes := []string{
		EventCompaction, EventCommandExecution, EventFileChange, EventMCPToolCall,
		EventWebSearch, EventImageGeneration, EventTurn,
	}
	if !slices.Equal(gotTypes, wantTypes) {
		t.Fatalf("events[] order = %v, want %v", gotTypes, wantTypes)
	}
}

func countResidencyCalls(t *testing.T, reqs []recordedHTTPReq) (procStarts, acctChecks, bundleCalls, modelsCalls int) {
	t.Helper()
	for _, r := range reqs {
		switch {
		case strings.Contains(r.URL, "/wham/accounts/check"):
			acctChecks++
		case strings.Contains(r.URL, "/codex/models"):
			modelsCalls++
		case strings.Contains(r.URL, "/otlp/v1/metrics"):
			if strings.Contains(string(r.Body), `"codex.process.start"`) {
				procStarts++
			}
		case strings.Contains(r.URL, "/wham/config/bundle"):
			ua := r.Headers["user-agent"]
			if !strings.Contains(ua, "(codex-tui;") && !strings.Contains(ua, "(Codex Desktop;") {
				t.Fatalf("/wham/config/bundle sent non-BackendClient UA %q", ua)
			}
			bundleCalls++
		}
	}
	return
}

func TestP1_7IdleParkWarmResumeWithin8hAndColdRestartAfter8hOrPersonaChange(t *testing.T) {
	ch := newClusterHarness(t)
	svc := New(Config{Host: ch.baseHost, Clock: ch.clock, NodeID: "node-a"})
	defer func() { _ = svc.Shutdown(context.Background()) }()
	ctx := context.Background()
	tok := makeJWT(1700000100, 1900000100)
	tuiUA := "codex-tui/0.179.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.179.0)"
	desktopUA := "Codex Desktop/0.179.0 (Ubuntu 24.4.0; x86_64) unknown (Codex Desktop; 26.1215.22330)"
	countCalls := func() (int, int, int, int) { return countResidencyCalls(t, ch.snapshotReqs()) }
	sendTurn := func(turnID, ua, orig string) {
		_, err := svc.PrepareRequest(ctx, PrepareInput{
			PrepareInput: simstate.PrepareInput{
				AccountID: 7, LogicalThreadID: "thr-res", TurnID: turnID,
				PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.3-codex"},
			},
			TurnAuthInput: TurnAuthInput{AccessToken: tok, PlanType: "enterprise", UserAgent: ua, Originator: orig},
		})
		if err != nil {
			t.Fatalf("PrepareRequest(%s): %v", turnID, err)
		}
		_ = svc.WaitAsync(ctx)
		svc.TriggerOwnerTick(ctx)
	}

	// 1. Initial cold boot at t=0, then 16m idle parks worker & exports 1 codex.process.start.
	sendTurn("01970000-0000-7000-8000-000000000301", tuiUA, "codex-tui")
	ch.advance(16 * time.Minute)
	svc.TriggerOwnerTick(ctx)
	if svc.owners.HasLocalOwner(7) {
		t.Fatal("expected local owner worker to park after 16m idle")
	}
	if _, hasAuth := svc.auth.LoadFreshClientAuth(ctx, 7); hasAuth {
		t.Fatal("expected cli:auth:7 to be deleted on 16m idle park")
	}
	if lh, got := svc.Store().TryAcquireLock(ctx, LockNameOwner(7), time.Second); !got {
		t.Fatal("expected telemetry:owner:7 lease to be released on idle park")
	} else {
		_ = lh.Release(ctx)
	}
	rawParked, _ := svc.Store().GetFresh(ctx, simstate.KeyClientState(7), simstate.TTLClientState)
	var stParked ClientState
	_ = json.Unmarshal(rawParked, &stParked)
	if !stParked.BootCompleted || !stParked.ProcessStartRecorded || stParked.LastActiveMs != 0 || stParked.ProcessResidentUntilMs <= ch.clock().UnixMilli() {
		t.Fatalf("expected daemon residency preserved across 16m idle park, got %+v", stParked)
	}
	// Verify AccountsCheckDueMs is scheduled for 30..60m periodic re-check (not 1<<60 sentinel).
	if stParked.AccountsCheckDueMs <= stParked.BootedAtMs || stParked.AccountsCheckDueMs > stParked.BootedAtMs+(61*time.Minute).Milliseconds() {
		t.Fatalf("expected AccountsCheckDueMs within 30..60m jitter window, got %d (booted=%d)", stParked.AccountsCheckDueMs, stParked.BootedAtMs)
	}
	p1, ac1, b1, m1 := countCalls()
	if p1 != 1 || ac1 != 1 || b1 != 1 || m1 != 1 {
		t.Fatalf("after initial boot+park: proc=%d acct=%d bundle=%d models=%d", p1, ac1, b1, m1)
	}

	// 2a. Warm resume at +10m (total 26m < 30m AccountsCheckDueMs): 0 duplicate process.start, 0 accounts/check, periodic models+bundle run.
	ch.advance(10 * time.Minute)
	sendTurn("01970000-0000-7000-8000-000000000302", tuiUA, "codex-tui")
	p2a, ac2a, b2a, m2a := countCalls()
	if p2a != 1 || ac2a != 1 || b2a <= b1 || m2a <= m1 {
		t.Fatalf("warm resume <30m must NOT re-run process.start or accounts/check: proc=%d acct=%d bundle=%d->%d models=%d->%d",
			p2a, ac2a, b1, b2a, m1, m2a)
	}

	// 2b. Advance +2h (>60m periodic AccountsCheckDueMs, <8h residency): periodic accounts/check re-runs with 0 duplicate process.start!
	ch.advance(2 * time.Hour)
	sendTurn("01970000-0000-7000-8000-000000000303", tuiUA, "codex-tui")
	ch.advance(16 * time.Minute)
	svc.TriggerOwnerTick(ctx)
	p2b, ac2b, b2b, m2b := countCalls()
	if p2b != 1 || ac2b != 2 || b2b <= b2a || m2b <= m2a {
		t.Fatalf("periodic recheck at +2h (<8h) must refresh accounts/check without process.start: proc=%d acct=%d bundle=%d models=%d",
			p2b, ac2b, b2b, m2b)
	}

	// 3. Idle >= 8h expires residency -> fresh codex.process.start + cold boot!
	ch.advance(8*time.Hour + time.Minute)
	sendTurn("01970000-0000-7000-8000-000000000304", tuiUA, "codex-tui")
	ch.advance(16 * time.Minute)
	svc.TriggerOwnerTick(ctx)
	p3, ac3, _, _ := countCalls()
	if p3 != 2 || ac3 != 3 {
		t.Fatalf("idle >= 8h must trigger fresh process.start and accounts/check: proc=%d acct=%d", p3, ac3)
	}

	// 4. Persona change while parked (< 8h) also triggers fresh codex.process.start + cold boot!
	ch.advance(20 * time.Minute)
	sendTurn("01970000-0000-7000-8000-000000000305", desktopUA, "Codex Desktop")
	ch.advance(16 * time.Minute)
	svc.TriggerOwnerTick(ctx)
	p4, ac4, _, _ := countCalls()
	if p4 != 3 || ac4 != 4 {
		t.Fatalf("persona change after idle park must trigger fresh process.start and cold-boot: proc=%d acct=%d", p4, ac4)
	}
}

func TestP2ThreadInitializedCreatedAtMatchesUUIDv7Timestamp(t *testing.T) {
	ch := newClusterHarness(t)
	svc := New(Config{Host: ch.baseHost, Clock: ch.clock, NodeID: "node-a"})
	defer func() { _ = svc.Shutdown(context.Background()) }()
	ctx := context.Background()
	tok := makeJWT(1700000100, 1900000100)
	p := testTUIPersona()
	auth := newAccountAuthSnapshot(tok, "org_7", "inst_7", "", "direct", false, p)

	olderMs := ch.clock().Add(-3 * time.Hour).UnixMilli()
	olderThr := codexprim.NewUUIDv7At(olderMs)
	svc.owners.EnsureThreadInitializedOnUpstreamStart(ctx, 7, olderThr, olderThr, "gpt-5.3-codex", "user", "", "", false, 1, auth, ch.clock())

	futureThr := codexprim.NewUUIDv7At(ch.clock().Add(10 * time.Minute).UnixMilli())
	svc.owners.EnsureThreadInitializedOnUpstreamStart(ctx, 7, futureThr, futureThr, "gpt-5.3-codex", "user", "", "", false, 1, auth, ch.clock())
	_ = svc.WaitAsync(ctx)

	createdByThr := map[string]uint64{}
	for _, r := range ch.snapshotReqs() {
		if strings.Contains(r.URL, "/analytics-events/events") {
			for _, ev := range gjson.GetBytes(r.Body, "events").Array() {
				if ev.Get("event_type").Str == EventThreadInitialized {
					createdByThr[ev.Get("event_params.thread_id").Str] = ev.Get("event_params.created_at").Uint()
				}
			}
		}
	}
	if got, want := createdByThr[olderThr], uint64(olderMs/1000); got != want {
		t.Fatalf("older UUIDv7 created_at = %d, want %d", got, want)
	}
	if got, want := createdByThr[futureThr], uint64(ch.clock().Unix()); got != want {
		t.Fatalf("future UUIDv7 created_at = %d, want clamped %d", got, want)
	}
}
