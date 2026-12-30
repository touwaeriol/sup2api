package bgtelemetry

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

func Test0180StatsigLifecycleMetricsTLSProfileAndThreadSettings(t *testing.T) {
	ch := newClusterHarness(t)
	var bootCalls, initCalls atomic.Int32
	ch.onReq = func(_ context.Context, req *pluginv1.SendAccountRequestRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		switch {
		case strings.Contains(req.GetUrl(), "/statsig/bootstrap"):
			n := bootCalls.Add(1)
			if n == 1 {
				return &pluginv1.ExecutionHTTPResponse{Status: 503, Body: []byte(`{"detail":"busy"}`)}, nil
			}
			return &pluginv1.ExecutionHTTPResponse{
				Status: 200,
				Body:   []byte(`{"statsigPayload":"{\"has_updates\":true,\"time\":1767225600000,\"full_checksum\":\"chk-2\",\"derived_fields\":{\"country\":\"US\"},\"user\":{\"userID\":\"ua-inst-7\",\"analyticsOnlyMetadata\":{\"ip\":\"1.2.3.4\"}},\"feature_gates\":{\"g1\":{\"value\":true},\"g2\":{\"value\":false},\"g3\":{\"value\":true}},\"dynamic_configs\":{\"c1\":{\"value\":{}},\"c2\":{\"value\":{}}}}"}`),
			}, nil
		case strings.Contains(req.GetUrl(), "/v1/initialize"):
			n := initCalls.Add(1)
			if n == 1 {
				return &pluginv1.ExecutionHTTPResponse{Status: 204}, nil
			}
			return &pluginv1.ExecutionHTTPResponse{
				Status: 200,
				Body:   []byte(`{"has_updates":true,"time":1767226800000,"full_checksum":"chk-3","feature_gates":{"g1":{"value":true}},"dynamic_configs":{"c1":{"value":{}},"c2":{"value":{}},"c3":{"value":{}}}}`),
			}, nil
		}
		return nil, nil
	}

	svc := New(Config{
		Host:   ch.baseHost,
		Clock:  ch.clock,
		NodeID: "node-a",
		Endpoints: Endpoints{
			ChatGPT:     "http://127.0.0.1:18080/backend-api",
			StatsigOTLP: "http://127.0.0.1:18080/otlp/v1/metrics",
		},
	})
	defer func() { _ = svc.Shutdown(context.Background()) }()
	ctx := context.Background()
	tok := makeJWT(1700000100, 1900000100)
	desktopUA := "Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)"

	// Dispatch turn 1 on macOS Desktop: cold boot runs, first bootstrap gets 503 (60s backoff without blocking BootCompleted),
	// and first thread start dispatches /wham/settings/user even before BootCompleted finishes!
	out, err := svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: 7, LogicalThreadID: "thr-statsig", TurnID: "01970000-0000-7000-8000-000000000501",
			PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.3-codex"},
		},
		TurnAuthInput: TurnAuthInput{
			AccessToken: tok, ChatGPTAccountID: "org_7", InstallationID: "inst-fixed-7",
			PlanType: "plus", UserAgent: desktopUA, Originator: "Codex Desktop",
		},
	})
	if err != nil {
		t.Fatalf("PrepareRequest: %v", err)
	}
	dur := int64(180)
	obsStart, _ := json.Marshal(BridgeWireObservation{
		Kind: ObsKindTurnStarted, Status: 200, AccountID: 7,
		ThreadID: out.Meta.FinalThreadID, LogicalThreadID: "thr-statsig", TurnID: out.Meta.FinalTurnID,
		ResponseID: "resp_s1", ObsTimingWire: ObsTimingWire{DurationMs: &dur},
	})
	svc.OnStdoutLine(obsStart)
	_ = svc.WaitAsync(ctx)
	svc.TriggerOwnerTick(ctx)

	if st := loadClientState(t, svc); !st.BootCompleted {
		t.Fatalf("503 on statsig/bootstrap must NOT block BootCompleted: %+v", st)
	}
	if nSettings := countRequests(ch, "/wham/settings/user"); nSettings != 1 {
		t.Fatalf("expected /wham/settings/user once on first thread start (not cold boot), got %d", nSettings)
	}

	// Advance +61s -> bootstrap retry succeeds!
	ch.advance(61 * time.Second)
	svc.TriggerOwnerTick(ctx)
	if bootCalls.Load() != 2 {
		t.Fatalf("expected 2 statsig/bootstrap calls after 60s retry backoff, got %d", bootCalls.Load())
	}

	// Advance +10m35s -> 1st /v1/initialize (204 No Content preserves GatesCount=3, ConfigsCount=2).
	ch.advance(10*time.Minute + 35*time.Second)
	svc.TriggerOwnerTick(ctx)
	var stAfter204 StatsigState
	raw204, _ := svc.Store().GetFresh(ctx, KeyStatsigState(7), TTLStatsigState)
	_ = json.Unmarshal(raw204, &stAfter204)
	if stAfter204.GatesCount != 3 || stAfter204.ConfigsCount != 2 {
		t.Fatalf("204 No Content must preserve GatesCount=3 ConfigsCount=2, got %+v", stAfter204)
	}

	// Advance +10m35s -> 2nd /v1/initialize (has_updates=true updates GatesCount=1, ConfigsCount=3) + export OTLP metrics.
	ch.advance(10*time.Minute + 35*time.Second)
	svc.TriggerOwnerTick(ctx)
	ch.advance(65 * time.Second)
	svc.TriggerOwnerTick(ctx)

	var seenBootReq, seenInitReq bool
	otlpMetrics := map[string]bool{}
	for _, r := range ch.snapshotReqs() {
		if strings.Contains(r.URL, "/v1/rgstr") {
			t.Fatalf("unexpected /v1/rgstr call: %s", r.URL)
		}
		if r.Headers[codexprim.InternalTLSProfileHeader] != "rustls" {
			t.Fatalf("macOS account request %s missing x-sub2api-codex-tls-profile=rustls: %+v", r.URL, r.Headers)
		}
		if strings.Contains(r.URL, "/backend-api/wham/statsig/bootstrap") {
			seenBootReq = true
			if r.Headers["originator"] != "" || r.Headers["user-agent"] != "Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) unknown" || r.Headers["authorization"] != "Bearer "+tok {
				t.Fatalf("bad statsig/bootstrap headers: %+v", r.Headers)
			}
			b := gjson.ParseBytes(r.Body)
			if len(b.Map()) != 8 || b.Get("target_app").Str != StatsigTargetAppName || b.Get("stable_id").Str != "inst-fixed-7" ||
				b.Get("window_type").Str != "app-server" || b.Get("brand_name").Str != "codex" || b.Get("locale").Str != "en-US" {
				t.Fatalf("bad StatsigBootstrapContext body: %s", string(r.Body))
			}
		}
		if strings.HasPrefix(r.URL, "http://127.0.0.1:18080/v1/initialize?") {
			seenInitReq = true
			for _, forbidden := range []string{
				"authorization", "cookie", "originator", "user-agent",
				"statsig-api-key", "statsig-client-time", "statsig-sdk-type", "statsig-sdk-version",
			} {
				if r.Headers[forbidden] != "" {
					t.Fatalf("/v1/initialize leaked forbidden header %s=%q", forbidden, r.Headers[forbidden])
				}
			}
			if r.Headers["accept-encoding"] != "identity" || r.Headers["content-type"] != "application/json" {
				t.Fatalf("bad /v1/initialize headers: %+v", r.Headers)
			}
			if strings.Contains(string(r.Body), "analyticsOnlyMetadata") || gjson.GetBytes(r.Body, "hash").Str != "djb2" ||
				gjson.GetBytes(r.Body, "statsigMetadata.sdkType").Str != "rust-client" ||
				gjson.GetBytes(r.Body, "statsigMetadata.sdkVersion").Str != "0.1.1" ||
				gjson.GetBytes(r.Body, "statsigMetadata.stableID").Str != "inst-fixed-7" {
				t.Fatalf("bad /v1/initialize body: %s", string(r.Body))
			}
		}
		if strings.Contains(r.URL, "/otlp/v1/metrics") {
			gjson.GetBytes(r.Body, "resourceMetrics.0.scopeMetrics.0.metrics.#.name").ForEach(func(_, v gjson.Result) bool {
				otlpMetrics[v.Str] = true
				return true
			})
		}
	}
	if !seenBootReq || !seenInitReq {
		t.Fatalf("expected mocked statsig/bootstrap (%v) and /v1/initialize (%v)", seenBootReq, seenInitReq)
	}
	for _, wantMetric := range []string{
		"codex.statsig.update.count",
		"codex.statsig.update.duration",
		"codex.statsig.update.v2.duration",
		"codex.statsig.snapshot.gates",
		"codex.statsig.snapshot.v2.gates",
		"codex.statsig.snapshot.configs",
		"codex.statsig.snapshot.v2.configs",
	} {
		if !otlpMetrics[wantMetric] {
			t.Fatalf("missing exported Statsig OTLP metric %q (got=%v)", wantMetric, otlpMetrics)
		}
	}
}

func Test0180TurnAnalyticsWireConfigDurationConservationAndOTLPRecorders(t *testing.T) {
	ch := newClusterHarness(t)
	svc := New(Config{Host: ch.baseHost, Clock: ch.clock, NodeID: "node-a"})
	defer func() { _ = svc.Shutdown(context.Background()) }()
	ctx := context.Background()
	tok := makeJWT(1700000100, 1900000100)
	linuxExecUA := "codex_exec/0.180.0 (Ubuntu 24.4.0; x86_64) xterm-256color"

	// 1. Verify Linux codex_exec uses x-sub2api-codex-tls-profile=native and skips periodic 4m30s models refresh.
	out, err := svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: 7, LogicalThreadID: "thr-forked", TurnID: "01970000-0000-7000-8000-000000000601",
			PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.3-codex"},
		},
		TurnAuthInput: TurnAuthInput{AccessToken: tok, PlanType: "plus", UserAgent: linuxExecUA, Originator: "codex_exec"},
	})
	if err != nil {
		t.Fatalf("PrepareRequest: %v", err)
	}
	svc.SyncActiveTurnWire(SyncActiveTurnWireInput{
		AccountID: 7, LogicalThreadID: "thr-forked", FinalThreadID: out.Meta.FinalThreadID, FinalTurnID: out.Meta.FinalTurnID,
		Model: "gpt-5.3-codex", ServiceTier: "default", NumInputImages: 2,
		ApprovalPolicy: "on-request", SandboxMode: "workspace-write", SandboxNetworkAccess: true,
		HistoryInit: "forked", ForkedFromThreadID: "01970000-0000-7000-8000-000000000099",
		ToolExposures: map[string]int{"direct": 6, "deferred": 2},
	})
	svc.RecordImageGenEditCall(7, TurnAuthInput{UserAgent: linuxExecUA, Originator: "codex_exec"}, "referenced_image_paths")

	preMs, durMs, wsOverhead := int64(25), int64(400), float64(55)
	winMin, usedPct := int64(300), float64(100)
	reached := "primary"
	hdrObs, _ := json.Marshal(BridgeWireObservation{
		Kind: ObsKindHeaders, Transport: "ws", Status: 101, AccountID: 7,
		ThreadID: out.Meta.FinalThreadID, LogicalThreadID: "thr-forked", TurnID: out.Meta.FinalTurnID,
		RateLimits: &ObservedRateLimitsWire{
			PrimaryWindowMinutes: &winMin, PrimaryUsedPercent: &usedPct, ReachedType: &reached,
		},
	})
	svc.OnStdoutLine(hdrObs)
	doneObs, _ := json.Marshal(BridgeWireObservation{
		Kind: ObsKindTurnDone, Transport: "ws", Status: 101, AccountID: 7,
		ThreadID: out.Meta.FinalThreadID, LogicalThreadID: "thr-forked", TurnID: out.Meta.FinalTurnID,
		ResponseID: "resp_f1", CompletedStatus: "failed", ErrorCode: "usage_limit_reached",
		ObsTimingWire: ObsTimingWire{
			PreSamplingMs: &preMs, DurationMs: &durMs, RetryCount: 2,
			WSTiming: &WSTimingObservation{OverheadMs: &wsOverhead},
		},
	})
	svc.OnStdoutLine(doneObs)
	_ = svc.WaitAsync(ctx)
	svc.TriggerOwnerTick(ctx)

	modelsAfterBoot := countRequests(ch, "/codex/models")
	ch.advance(6 * time.Minute)
	svc.TriggerOwnerTick(ctx)
	if got := countRequests(ch, "/codex/models"); got != modelsAfterBoot {
		t.Fatalf("codex_exec must skip periodic background models refresh: before=%d after=%d", modelsAfterBoot, got)
	}

	var initEP, turnEP gjson.Result
	for _, r := range ch.snapshotReqs() {
		if r.Headers[codexprim.InternalTLSProfileHeader] != "native" {
			t.Fatalf("Linux account request %s expected tls-profile=native, got %q", r.URL, r.Headers[codexprim.InternalTLSProfileHeader])
		}
		if strings.Contains(r.URL, "/analytics-events/events") {
			for _, ev := range gjson.GetBytes(r.Body, "events").Array() {
				switch ev.Get("event_type").Str {
				case EventThreadInitialized:
					initEP = ev.Get("event_params")
				case EventTurn:
					turnEP = ev.Get("event_params")
				}
			}
		}
	}
	if initEP.Get("initialization_mode").Str != "forked" || initEP.Get("forked_from_thread_id").Str != "01970000-0000-7000-8000-000000000099" {
		t.Fatalf("expected forked thread_initialized payload, got %s", initEP.Raw)
	}
	if turnEP.Get("approvals_reviewer").Str != "auto_review" || turnEP.Get("approval_policy").Str != "on-request" ||
		turnEP.Get(" granular_approval_config").Exists() || turnEP.Get("granular_approval_config").Exists() ||
		turnEP.Get("sandbox_policy").Str != "workspace_write" || !turnEP.Get("sandbox_network_access").Bool() ||
		turnEP.Get("windows_mxc_opt_out").Bool() || turnEP.Get("num_input_images").Int() != 2 ||
		turnEP.Get("initialization_mode").Str != "forked" || turnEP.Get("usage_limit_window_minutes").Int() != 300 ||
		turnEP.Get("sampling_retry_count").Int() != 2 || turnEP.Get("between_sampling_overhead_ms").Int() != 0 {
		t.Fatalf("unexpected 0.180.0 turn analytics fields: %s", turnEP.Raw)
	}
	sum6 := turnEP.Get("before_first_sampling_ms").Uint() + turnEP.Get("sampling_ms").Uint() +
		turnEP.Get("compaction_ms").Uint() + turnEP.Get("between_sampling_overhead_ms").Uint() +
		turnEP.Get("tool_blocking_ms").Uint() + turnEP.Get("after_last_sampling_ms").Uint()
	if sum6 != turnEP.Get("duration_ms").Uint() || sum6 != 425 {
		t.Fatalf("6-component duration conservation failed: sum=%d duration_ms=%d raw=%s", sum6, turnEP.Get("duration_ms").Uint(), turnEP.Raw)
	}

	// 2. Verify subagent & danger-full-access ApprovalsReviewer rules + per-kind RecordStreamEvents duration attribution.
	p := persona.ResolvePersona(linuxExecUA, "codex_exec", "0.180.0")
	subBytes, _ := BuildTurnEventsPayload(TurnAnalyticsInput{
		Persona: p, ThreadID: "t1", SessionID: "t1", TurnID: "u1", Model: "gpt-5.3-codex",
		IsSubagent: true, Subagent: "collab_spawn", StartedAtMs: 2000, CompletedAtMs: 2300,
	}, BridgeWireObservation{Kind: ObsKindTurnDone, Status: 200, CompletedStatus: "completed"})
	subEP := gjson.GetBytes(subBytes, "events.0.event_params")
	if subEP.Get("approval_policy").Str != "never" || subEP.Get("approvals_reviewer").Str != "user" {
		t.Fatalf("subagent must use approval_policy=never approvals_reviewer=user, got %s", subEP.Raw)
	}
	fullBytes, _ := BuildTurnEventsPayload(TurnAnalyticsInput{
		Persona: p, ThreadID: "t2", SessionID: "t2", TurnID: "u2", Model: "gpt-5.3-codex",
		TurnWireConfig: TurnWireConfig{SandboxMode: "danger-full-access"}, StartedAtMs: 2000, CompletedAtMs: 2300,
	}, BridgeWireObservation{Kind: ObsKindTurnDone, Status: 200, CompletedStatus: "completed"})
	fullEP := gjson.GetBytes(fullBytes, "events.0.event_params")
	if fullEP.Get("sandbox_policy").Str != "full_access" || fullEP.Get("approvals_reviewer").Str != "user" {
		t.Fatalf("danger-full-access must map to full_access + approvals_reviewer=user, got %s", fullEP.Raw)
	}

	sh := NewOtelMinuteShard(100, "node-a", 1_000_000)
	sh.RecordToolsRegistered(p, map[string]string{"model": "gpt-5.3-codex", "session_source": "exec"}, map[string]int{"direct": 4}, 1_000_000)
	sh.RecordImageGenEditCall(p, "gpt-5.3-codex", "exec", "num_last_images_to_include", 1_000_000)
	sh.RecordStreamEvents(map[string]string{"model": "gpt-5.3-codex"}, false, &StreamEventsObservation{
		Counts:        map[string]uint64{"response.output_text.delta": 8, "response.completed": 2},
		DurationCount: 10, DurationSumMs: 50, DurationMinMs: 1, DurationMaxMs: 15,
	}, "completed", "", 1_000_000)
	deltaHist, compHist := 0, 0
	regSeries := 0
	for _, h := range sh.Histograms {
		if h.Name == "codex.tools.registered" {
			regSeries++
		}
		if h.Name == "codex.sse_event.duration_ms" && h.Tags["kind"] == "response.output_text.delta" {
			deltaHist = int(h.Count)
		}
		if h.Name == "codex.sse_event.duration_ms" && h.Tags["kind"] == "response.completed" {
			compHist = int(h.Count)
		}
	}
	if regSeries != 6 || deltaHist != 8 || compHist != 2 {
		t.Fatalf("expected 6 tool exposure histograms and per-kind stream duration counts 8/2, got reg=%d delta=%d comp=%d", regSeries, deltaHist, compHist)
	}
}

func Test0180ConvergenceValkeyAuthUpgradeWireConfigSupersedeRLiteAndHistograms(t *testing.T) {
	ch := newClusterHarness(t)
	var bootAttempts atomic.Int32
	ch.onReq = func(_ context.Context, req *pluginv1.SendAccountRequestRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		if strings.Contains(req.GetUrl(), "/statsig/bootstrap") {
			if bootAttempts.Add(1) == 1 {
				return &pluginv1.ExecutionHTTPResponse{Status: 503, Body: []byte(`{"detail":"unavailable"}`)}, nil
			}
			return &pluginv1.ExecutionHTTPResponse{
				Status: 200,
				Body:   []byte(`{"statsigPayload":"{\"has_updates\":true,\"time\":1767225600000,\"feature_gates\":{\"g1\":{\"value\":true}},\"dynamic_configs\":{}}"}`),
			}, nil
		}
		return nil, nil
	}
	svc := New(Config{
		Host: ch.baseHost, Clock: ch.clock, NodeID: "node-a",
		Endpoints: Endpoints{
			ChatGPT:     "http://127.0.0.1:18080/backend-api",
			StatsigOTLP: "http://127.0.0.1:18080/otlp/v1/metrics",
		},
	})
	defer func() { _ = svc.Shutdown(context.Background()) }()
	ctx := context.Background()

	// 1. [P1-3] LoadFreshClientAuth auto-upgrades unpinned 0.179.0 Valkey snapshot to 0.180.0 while preserving pinned 0.177.3.
	tokOld := makeJWT(1700000100, 1900000100)
	oldPer := persona.ResolvePersona(
		"Codex Desktop/0.179.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)",
		"Codex Desktop", "0.179.0",
	)
	unpinnedSnap := newAccountAuthSnapshot(tokOld, "org_91", "inst_91", "http://127.0.0.1:7890", "fp91", false, oldPer)
	rawUnpinned, _ := json.Marshal(unpinnedSnap)
	_ = svc.Store().Host().KV().Set(ctx, svc.Store().Namespace(), KeyClientAuth(91), rawUnpinned, TTLClientAuth)
	loaded91, ok := svc.auth.LoadFreshClientAuth(ctx, 91)
	if !ok || loaded91.Persona.AppVersion != "0.180.0" ||
		!strings.HasPrefix(loaded91.Persona.UserAgent, "Codex Desktop/0.180.0 ") ||
		!strings.HasPrefix(loaded91.Persona.WhamUserAgent, "Codex Desktop/0.180.0 ") ||
		loaded91.Persona.ProxyURL != "http://127.0.0.1:7890" {
		t.Fatalf("unpinned 0.179.0 snapshot failed to auto-upgrade on LoadFreshClientAuth: %+v", loaded91.Persona)
	}

	pinnedPer := persona.ResolvePersona("codex_cli_rs/0.177.3 (Ubuntu 24.4.0; x86_64) xterm-256color", "codex_cli_rs", "0.177.3")
	pinnedSnap := newAccountAuthSnapshot(tokOld, "org_92", "inst_92", "", "direct", false, pinnedPer)
	pinnedSnap.PinUserAgentVersion = true
	rawPinned, _ := json.Marshal(pinnedSnap)
	_ = svc.Store().Host().KV().Set(ctx, svc.Store().Namespace(), KeyClientAuth(92), rawPinned, TTLClientAuth)
	loaded92, ok := svc.auth.LoadFreshClientAuth(ctx, 92)
	if !ok || loaded92.Persona.AppVersion != "0.177.3" || !strings.HasPrefix(loaded92.Persona.UserAgent, "codex_cli_rs/0.177.3 ") {
		t.Fatalf("pinned 0.177.3 snapshot must not be upgraded on LoadFreshClientAuth: %+v", loaded92.Persona)
	}

	// 2. [P1-1] normalizeThreadInitializationMode 6-value wire enum coverage + [F6] GranularApprovalConfig 5-bool struct.
	initCases := []struct {
		raw, forked, want string
	}{
		{"cold_resume", "", "resumed"},
		{"resumed", "", "resumed"},
		{"warm_fork", "", "forked"},
		{"cold_fork", "", "forked"},
		{"cleared", "", "new"},
		{"supplied_history", "", "resumed"},
		{"new", "", "new"},
		{"", "01970000-0000-7000-8000-000000000099", "forked"},
	}
	for _, tc := range initCases {
		if got := normalizeThreadInitializationMode(tc.raw, tc.forked); got != tc.want {
			t.Fatalf("normalizeThreadInitializationMode(%q, %q) = %q, want %q", tc.raw, tc.forked, got, tc.want)
		}
	}
	granBytes, err := BuildTurnEventsPayload(TurnAnalyticsInput{
		Persona: loaded91.Persona, ThreadID: "t-gran", SessionID: "t-gran", TurnID: "u-gran", Model: "gpt-5.3-codex",
		StartedAtMs: 1000, CompletedAtMs: 1200,
		TurnWireConfig: TurnWireConfig{
			InitializationMode: "cold_resume",
			ApprovalPolicy:     "granular",
			GranularApprovalConfig: &GranularApprovalConfig{
				SandboxApproval: false, Rules: true, SkillApproval: false, RequestPermissions: true, MCPElicitations: true,
			},
			SandboxMode: "read-only",
		},
	}, BridgeWireObservation{Kind: ObsKindTurnDone, Status: 200, CompletedStatus: "completed"})
	if err != nil {
		t.Fatal(err)
	}
	granEP := gjson.GetBytes(granBytes, "events.0.event_params")
	if granEP.Get("initialization_mode").Str != "resumed" ||
		granEP.Get("sandbox_policy").Str != "read_only" ||
		granEP.Get("approvals_reviewer").Str != "user" ||
		!granEP.Get("granular_approval_config.rules").Bool() ||
		!granEP.Get("granular_approval_config.request_permissions").Bool() ||
		!granEP.Get("granular_approval_config.mcp_elicitations").Bool() ||
		granEP.Get("granular_approval_config.sandbox_approval").Bool() {
		t.Fatalf("GranularApprovalConfig / read_only / cold_resume serialization mismatch: %s", granEP.Raw)
	}

	// 3. [P1-2], [F2], [F6], [P2-1]: Multi-step read-only + cold_resume turn preserves TurnWireConfig across BOTH supersede and idle drain,
	//    RLite records incremental_tools="true", new token triggers immediate Statsig bootstrap retry, and PostOTLPMetrics sets ObsHeaderName.
	desktopUA := "Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)"
	startPendingReadOnlyTurn := func(logicalThr, turnUUID string, rlite bool) PrepareOutput {
		out, err := svc.PrepareRequest(ctx, PrepareInput{
			PrepareInput: simstate.PrepareInput{
				AccountID: 7, LogicalThreadID: logicalThr, TurnID: turnUUID,
				PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-6.3-astra"},
			},
			TurnAuthInput: TurnAuthInput{AccessToken: tokOld, ChatGPTAccountID: "org_7", PlanType: "plus", UserAgent: desktopUA, Originator: "Codex Desktop"},
		})
		if err != nil {
			t.Fatal(err)
		}
		autoRev := false
		svc.SyncActiveTurnWire(SyncActiveTurnWireInput{
			AccountID: 7, LogicalThreadID: logicalThr, FinalThreadID: out.Meta.FinalThreadID, FinalTurnID: out.Meta.FinalTurnID,
			Model: "gpt-6.3-astra", ServiceTier: "default", IncrementalTools: rlite,
			ApprovalPolicy: "on-request", SandboxMode: "read-only", AutoReviewEnabled: &autoRev,
			HistoryInit: "cold_resume", ToolExposures: map[string]int{"direct": 3, "deferred": 1},
		})
		dur := int64(150)
		step1Done, _ := json.Marshal(BridgeWireObservation{
			Kind: ObsKindTurnDone, Status: 200, AccountID: 7,
			ThreadID: out.Meta.FinalThreadID, LogicalThreadID: logicalThr, TurnID: out.Meta.FinalTurnID,
			ResponseID: "resp_" + turnUUID, CompletedStatus: "completed",
			ObsTimingWire:  ObsTimingWire{DurationMs: &dur},
			ObsPayloadWire: ObsPayloadWire{HasPendingToolCalls: true, ObservedTools: []ObservedToolCall{{Kind: "function", CallID: "call_1", Name: "exec_command"}}},
		})
		svc.OnStdoutLine(step1Done)
		_ = svc.WaitAsync(ctx)
		return out
	}

	outSup := startPendingReadOnlyTurn("thr-supersede-ro", "01970000-0000-7000-8000-000000000701", true)
	svc.TriggerOwnerTick(ctx)
	if bootAttempts.Load() != 1 {
		t.Fatalf("expected initial statsig bootstrap 503 attempt=1, got %d", bootAttempts.Load())
	}
	// Refreshing with a NEW token before 60s backoff expires must clear NextDueMs and retry bootstrap immediately!
	tokNew := makeJWT(1700000900, 1900000900)
	svc.SyncRefreshedAccountAuthWithPlan(ctx, 7, tokOld, tokNew, "org_7", "inst_7", "", desktopUA, "Codex Desktop", false, "plus")
	_ = svc.WaitAsync(ctx)
	svc.TriggerOwnerTick(ctx)
	if bootAttempts.Load() < 2 {
		t.Fatalf("expected immediate statsig bootstrap retry on new token without waiting 60s, got attempts=%d", bootAttempts.Load())
	}

	// Supersede outSup by starting a new user turn on the same logical thread.
	_, err = svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: 7, LogicalThreadID: "thr-supersede-ro", TurnID: "01970000-0000-7000-8000-000000000702",
			ActiveTurnAnchor:   "uturn:1:new_prompt",
			PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-6.3-astra"},
		},
		TurnAuthInput: TurnAuthInput{AccessToken: tokNew, ChatGPTAccountID: "org_7", PlanType: "plus", UserAgent: desktopUA, Originator: "Codex Desktop"},
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = svc.WaitAsync(ctx)

	// Start a second pending read-only/cold_resume turn (non-RLite -> incremental_tools="false") and let owner idle-drain it!
	outDrain := startPendingReadOnlyTurn("thr-drain-ro", "01970000-0000-7000-8000-000000000703", false)
	ch.advance(16 * time.Minute)
	svc.TriggerOwnerTick(ctx)
	_ = svc.WaitAsync(ctx)

	turnByID := map[string]gjson.Result{}
	var seenOTLPObsCtx, seenIncTrue, seenIncFalse bool
	for _, r := range ch.snapshotReqs() {
		if strings.Contains(r.URL, "/analytics-events/events") {
			for _, ev := range gjson.GetBytes(r.Body, "events").Array() {
				if ev.Get("event_type").Str == EventTurn {
					ep := ev.Get("event_params")
					turnByID[ep.Get("turn_id").Str] = ep
				}
			}
		}
		if strings.Contains(r.URL, "/otlp/v1/metrics") {
			if obsCtx, ok := simstate.ParseObsContext(r.Headers[ObsHeaderName]); ok && obsCtx.AccountID == 7 && obsCtx.RequestKind == "otlp_metrics" {
				seenOTLPObsCtx = true
			}
			for _, rm := range gjson.GetBytes(r.Body, "resourceMetrics").Array() {
				for _, sm := range rm.Get("scopeMetrics").Array() {
					for _, m := range sm.Get("metrics").Array() {
						if m.Get("name").Str != "codex.tools.registered" {
							continue
						}
						for _, dp := range m.Get("histogram.dataPoints").Array() {
							for _, attr := range dp.Get("attributes").Array() {
								if attr.Get("key").Str == "incremental_tools" {
									switch attr.Get("value.stringValue").Str {
									case "true":
										seenIncTrue = true
									case "false":
										seenIncFalse = true
									}
								}
							}
						}
					}
				}
			}
		}
	}
	for label, tid := range map[string]string{"superseded": outSup.Meta.FinalTurnID, "idle_drained": outDrain.Meta.FinalTurnID} {
		ep, ok := turnByID[tid]
		if !ok {
			t.Fatalf("missing %s turn event for %s (got=%v)", label, tid, turnByID)
		}
		if ep.Get("status").Str != "interrupted" ||
			ep.Get("sandbox_policy").Str != "read_only" ||
			ep.Get("approvals_reviewer").Str != "user" ||
			ep.Get("initialization_mode").Str != "resumed" {
			t.Fatalf("%s turn event lost first-step TurnWireConfig: %s", label, ep.Raw)
		}
	}
	if !seenOTLPObsCtx || !seenIncTrue || !seenIncFalse {
		t.Fatalf("OTLP export verification failed: obsCtx=%v incTrue=%v incFalse=%v", seenOTLPObsCtx, seenIncTrue, seenIncFalse)
	}

	// 4. [B3] Direct KindDurations (success=true) and FailedKindDurations (success=false) histograms.
	shKind := NewOtelMinuteShard(200, "node-a", 2_000_000)
	shKind.RecordStreamEvents(map[string]string{"model": "gpt-6.3-astra"}, true, &StreamEventsObservation{
		Counts:       map[string]uint64{"response.output_text.delta": 3},
		FailedCounts: map[string]uint64{"response.failed": 1},
		KindDurations: map[string]StreamKindDuration{
			"response.output_text.delta": {Count: 3, SumMs: 12.5, MinMs: 2.0, MaxMs: 6.5, Buckets: []uint64{0, 1, 2}},
		},
		FailedKindDurations: map[string]StreamKindDuration{
			"response.failed": {Count: 1, SumMs: 45.0, MinMs: 45.0, MaxMs: 45.0, Buckets: []uint64{0, 0, 0, 1}},
		},
	}, "", "", 2_000_000)
	var okSample, failSample *HistogramSample
	for _, h := range shKind.Histograms {
		if h.Name == "codex.websocket.event.duration_ms" && h.Tags["kind"] == "response.output_text.delta" && h.Tags["success"] == "true" {
			okSample = h
		}
		if h.Name == "codex.websocket.event.duration_ms" && h.Tags["kind"] == "response.failed" && h.Tags["success"] == "false" {
			failSample = h
		}
	}
	if okSample == nil || okSample.Count != 3 || okSample.Sum != 12.5 || okSample.Min != 2.0 || okSample.Max != 6.5 || okSample.BucketCounts[2] != 2 {
		t.Fatalf("KindDurations histogram mismatch: %+v", okSample)
	}
	if failSample == nil || failSample.Count != 1 || failSample.Sum != 45.0 || failSample.BucketCounts[3] != 1 {
		t.Fatalf("FailedKindDurations histogram mismatch: %+v", failSample)
	}
}

func Test0180RedTeamLegacyPinNoPingPongProxyIsolationNonSlidingResidencyAndExpClamp(t *testing.T) {
	ctx := context.Background()

	// 1. [P0-3] Pure unit checks on sanitizeStatsigUserRaw, 7-field initialize order, and non-identity Content-Encoding.
	rawBootUser := []byte(`{
		"userID":"ua-inst-9",
		"privateAttributes":{"email":"keep@example.com"},
		"analyticsOnlyMetadata":{"ip":"203.0.113.1"},
		"ip":"203.0.113.1",
		"country":"JP",
		"userAgent":"Codex Desktop/0.180.0",
		"custom":{"brand_name":"codex","ip":"203.0.113.1","country":"JP"}
	}`)
	sanitized := sanitizeStatsigUserRaw(rawBootUser, json.RawMessage(`{}`))
	gSan := gjson.ParseBytes(sanitized)
	if gSan.Get("privateAttributes.email").Str != "keep@example.com" ||
		gSan.Get("analyticsOnlyMetadata").Exists() || gSan.Get("ip").Exists() ||
		gSan.Get("country").Exists() || gSan.Get("userAgent").Exists() ||
		gSan.Get("custom.ip").Exists() || gSan.Get("custom.country").Exists() ||
		gSan.Get("custom.brand_name").Str != "codex" {
		t.Fatalf("sanitizeStatsigUserRaw failed privateAttributes/location policy: %s", sanitized)
	}

	srvTime := int64(1767225600000)
	chk := "chk-order"
	initWire, err := json.Marshal(statsigInitializeRequest{
		User:                      sanitized,
		Hash:                      "djb2",
		SinceTime:                 srvTime,
		PartialUserMatchSinceTime: &srvTime,
		PreviousDerivedFields:     json.RawMessage(`{"os_name":"Mac OS"}`),
		FullChecksum:              &chk,
		StatsigMetadata: statsigSDKMetadata{
			SDKType:    StatsigSDKType,
			SDKVersion: StatsigSDKVersion,
			SessionID:  "sid-1",
			StableID:   "stable-1",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var topKeys []string
	gjson.ParseBytes(initWire).ForEach(func(k, _ gjson.Result) bool {
		topKeys = append(topKeys, k.Str)
		return true
	})
	wantOrder := "user,hash,sinceTime,partialUserMatchSinceTime,previousDerivedFields,full_checksum,statsigMetadata"
	if strings.Join(topKeys, ",") != wantOrder {
		t.Fatalf("statsigInitializeRequest key order = %q, want %q", strings.Join(topKeys, ","), wantOrder)
	}
	if cat, stCode, canceled := classifyStatsigHTTPError(&pluginv1.ExecutionHTTPResponse{
		Status:  200,
		Headers: map[string]string{"Content-Encoding": "gzip"},
	}, nil); cat != "network" || stCode != 0 || canceled {
		t.Fatalf("non-identity Content-Encoding must classify as (network, 0, false), got (%q, %d, %v)", cat, stCode, canceled)
	}

	// 2. [P1-2] .v2 exponential histogram [Min, Max] containment invariant in addPrebucketedKindDurationMs.
	shClamp := NewOtelMinuteShard(300, "node-a", 3_000_000)
	shClamp.RecordStreamEvents(map[string]string{"model": "gpt-6.3-astra"}, true, &StreamEventsObservation{
		Counts: map[string]uint64{"ev.single": 1, "ev.pair": 2},
		KindDurations: map[string]StreamKindDuration{
			"ev.single": {Count: 1, SumMs: 7.3, MinMs: 7.3, MaxMs: 7.3, Buckets: []uint64{0, 0, 1}},
			"ev.pair":   {Count: 2, SumMs: 11.0, MinMs: 5.2, MaxMs: 5.8, Buckets: []uint64{1, 0, 0, 1}},
		},
	}, "", "", 3_000_000)
	for _, h := range shClamp.Histograms {
		if h.Name != "codex.websocket.event.duration_ms" {
			continue
		}
		if h.ExpZeroCount != 0 {
			t.Fatalf("unexpected ExpZeroCount=%d for positive Min=%v", h.ExpZeroCount, h.Min)
		}
		minIdx := expBucketIndex(h.Min, int(h.ExpScale))
		maxIdx := expBucketIndex(h.Max, int(h.ExpScale))
		for i, c := range h.ExpPosCounts {
			if c == 0 {
				continue
			}
			bIdx := int64(h.ExpPosOffset) + int64(i)
			if bIdx < minIdx || bIdx > maxIdx {
				t.Fatalf("kind=%s exp bucket idx=%d violated [minIdx=%d, maxIdx=%d] (min=%v max=%v)",
					h.Tags["kind"], bIdx, minIdx, maxIdx, h.Min, h.Max)
			}
		}
	}

	// 3. [P0-1, P0-3, P1-2, P1-3] Live cluster harness verification:
	//    - Pinned 0.177.3 account skips Statsig & codex.tools.registered and never ping-pongs PersonaHash on TouchAccountOnRequest;
	//    - 0.180.0 account: non-sliding ProcessResidentUntilMs, no :00 crossedMinute OTLP export at +5s,
	//      Statsig 401 records bootstrap failure metric, and proxy change resets StatsigState!
	ch := newClusterHarness(t)
	// Align clock to xx:00:55 so +6s crosses a :00 minute boundary while remaining < 60s OTLP interval!
	ch.now = time.Date(2026, 12, 20, 10, 0, 55, 0, time.UTC)
	var boot401 atomic.Bool
	ch.onReq = func(_ context.Context, req *pluginv1.SendAccountRequestRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		if strings.Contains(req.GetUrl(), "/statsig/bootstrap") {
			if boot401.Load() {
				return &pluginv1.ExecutionHTTPResponse{Status: 401, Body: []byte(`{"detail":"expired"}`)}, nil
			}
			return &pluginv1.ExecutionHTTPResponse{
				Status: 200,
				Body:   []byte(`{"statsigPayload":"{\"has_updates\":true,\"time\":1767225600000,\"full_checksum\":\"chk-px\",\"derived_fields\":{\"country\":\"US\"},\"user\":{\"userID\":\"ua-9\",\"privateAttributes\":{\"tier\":\"pro\"},\"ip\":\"1.1.1.1\"},\"feature_gates\":{\"g1\":{\"value\":true}}}"}`),
			}, nil
		}
		return nil, nil
	}
	svc := New(Config{
		Host:   ch.baseHost,
		Clock:  ch.clock,
		NodeID: "node-rt",
		Endpoints: Endpoints{
			ChatGPT:     "http://127.0.0.1:18080/backend-api",
			StatsigOTLP: "http://127.0.0.1:18080/otlp/v1/metrics",
		},
	})
	defer func() { _ = svc.Shutdown(context.Background()) }()
	tok := makeJWT(1700000100, 1900000100)

	// (a) Pinned 0.177.3 account (#17): zero Statsig, zero tools.registered, zero PersonaHash ping-pong.
	pinUA := "codex-tui/0.177.3 (Mac OS 15.7.1; arm64) xterm-256color"
	pinAuth := TurnAuthInput{
		AccessToken: tok, ChatGPTAccountID: "org_17", InstallationID: "550e8400-e29b-41d4-a716-446655440017",
		PlanType: "plus", UserAgent: pinUA, Originator: "codex-tui", PinUserAgentVersion: true,
	}
	if _, err := svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: 17, LogicalThreadID: "thr-pin-177", TurnID: "01970000-0000-7000-8000-000000001701",
			PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.3-codex"},
		},
		TurnAuthInput: pinAuth,
	}); err != nil {
		t.Fatal(err)
	}
	svc.RecordToolsRegistered(17, pinAuth, "gpt-5.3-codex", "high", true, map[string]int{"mcp__gh": 2})
	_ = svc.WaitAsync(ctx)
	svc.TriggerOwnerTick(ctx)

	var stPin1 ClientState
	rawPin1, _ := svc.Store().GetFresh(ctx, simstate.KeyClientState(17), simstate.TTLClientState)
	_ = json.Unmarshal(rawPin1, &stPin1)
	svc.TouchAccountOnRequest(ctx, 17, tok, "org_17", pinAuth.InstallationID, "plus", "", pinUA, "codex-tui", false, true, false)
	_ = svc.WaitAsync(ctx)
	var stPin2 ClientState
	rawPin2, _ := svc.Store().GetFresh(ctx, simstate.KeyClientState(17), simstate.TTLClientState)
	_ = json.Unmarshal(rawPin2, &stPin2)
	if stPin1.PersonaHash == "" || stPin1.PersonaHash != stPin2.PersonaHash || stPin1.BootedAtMs != stPin2.BootedAtMs {
		t.Fatalf("TouchAccountOnRequest flipped pinned PersonaHash or BootedAtMs: before=%+v after=%+v", stPin1, stPin2)
	}
	if countRequests(ch, "/statsig/bootstrap") != 0 {
		t.Fatalf("pinned 0.177.3 must NOT call /statsig/bootstrap, got %d", countRequests(ch, "/statsig/bootstrap"))
	}

	// (b) 0.180.0 account (#7): non-sliding residency, no :00 crossedMinute OTLP volley, proxy isolation, and 401 bootstrap metric.
	desktopUA := "Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)"
	if _, err := svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: 7, LogicalThreadID: "thr-px-7", TurnID: "01970000-0000-7000-8000-000000000791",
			PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, ProxyURL: "http://proxy-a:8080", Model: "gpt-6.3-astra"},
		},
		TurnAuthInput: TurnAuthInput{
			AccessToken: tok, ChatGPTAccountID: "org_7", InstallationID: "550e8400-e29b-41d4-a716-446655440007",
			PlanType: "plus", UserAgent: desktopUA, Originator: "Codex Desktop",
		},
	}); err != nil {
		t.Fatal(err)
	}
	svc.RecordToolsRegistered(7, TurnAuthInput{
		AccessToken: tok, ChatGPTAccountID: "org_7", InstallationID: "550e8400-e29b-41d4-a716-446655440007",
		PlanType: "plus", UserAgent: desktopUA, Originator: "Codex Desktop",
	}, "gpt-6.3-astra", "high", true, map[string]int{"mcp__gh": 1})
	_ = svc.WaitAsync(ctx)
	svc.TriggerOwnerTick(ctx)

	st0 := loadClientState(t, svc)
	minRes := ch.now.UnixMilli() + 6*3600_000
	maxRes := ch.now.UnixMilli() + 10*3600_000
	if st0.ProcessResidentUntilMs < minRes || st0.ProcessResidentUntilMs > maxRes {
		t.Fatalf("ProcessResidentUntilMs=%d outside [6h, 10h] window [%d, %d]", st0.ProcessResidentUntilMs, minRes, maxRes)
	}

	// Cross :00 minute boundary (+6s -> 10:01:01, still < 60s OTLP interval): must NOT export OTLP yet, and residency must NOT slide!
	ch.advance(6 * time.Second)
	svc.TouchAccountOnRequest(ctx, 7, tok, "org_7", "550e8400-e29b-41d4-a716-446655440007", "plus", "http://proxy-a:8080", desktopUA, "Codex Desktop", false, false, false)
	_ = svc.WaitAsync(ctx)
	svc.TriggerOwnerTick(ctx)
	if countRequests(ch, "/otlp/v1/metrics") != 0 {
		t.Fatalf("crossedMinute (:00 boundary after 6s) must NOT trigger early OTLP volley")
	}
	if st1 := loadClientState(t, svc); st1.ProcessResidentUntilMs != st0.ProcessResidentUntilMs {
		t.Fatalf("ProcessResidentUntilMs slid on active turn: before=%d after=%d", st0.ProcessResidentUntilMs, st1.ProcessResidentUntilMs)
	}

	var stStatsigA StatsigState
	rawSA, _ := svc.Store().GetFresh(ctx, KeyStatsigState(7), TTLStatsigState)
	_ = json.Unmarshal(rawSA, &stStatsigA)
	if !stStatsigA.Bootstrapped || stStatsigA.ProxyFP == "" || len(stStatsigA.DerivedFields) == 0 {
		t.Fatalf("expected bootstrapped StatsigState on proxy-a: %+v", stStatsigA)
	}

	// Switch proxy to proxy-b and make next bootstrap return 401: old DerivedFields/ProcessSessionID must reset and 401 bootstrap metric recorded!
	boot401.Store(true)
	svc.TouchAccountOnRequest(ctx, 7, tok, "org_7", "550e8400-e29b-41d4-a716-446655440007", "plus", "http://proxy-b:8080", desktopUA, "Codex Desktop", false, false, false)
	_ = svc.WaitAsync(ctx)
	svc.TriggerOwnerTick(ctx)
	var stStatsigB StatsigState
	rawSB, _ := svc.Store().GetFresh(ctx, KeyStatsigState(7), TTLStatsigState)
	_ = json.Unmarshal(rawSB, &stStatsigB)
	if stStatsigB.Bootstrapped || len(stStatsigB.DerivedFields) != 0 || stStatsigB.ProcessSessionID == stStatsigA.ProcessSessionID {
		t.Fatalf("proxy switch must reset StatsigState and rotate ProcessSessionID: old=%+v new=%+v", stStatsigA, stStatsigB)
	}
	// Restore a fresh token and foreground touch after CheckAuthRejected stopped the owner so the next OTLP harvest exports the recorded 401 bootstrap metric!
	boot401.Store(false)
	tokAfter401 := makeJWT(1700000300, 1900000300)
	svc.SyncRefreshedAccountAuthWithPlan(ctx, 7, tok, tokAfter401, "org_7", "550e8400-e29b-41d4-a716-446655440007", "http://proxy-b:8080", desktopUA, "Codex Desktop", false, "plus")
	svc.TouchAccountOnRequest(ctx, 7, tokAfter401, "org_7", "550e8400-e29b-41d4-a716-446655440007", "plus", "http://proxy-b:8080", desktopUA, "Codex Desktop", false, false, false)
	_ = svc.WaitAsync(ctx)
	svc.TriggerOwnerTick(ctx)
	ch.advance(70 * time.Second)
	svc.TriggerOwnerTick(ctx)
	var seenBoot401Metric bool
	for _, r := range ch.snapshotReqs() {
		if strings.Contains(r.URL, "/otlp/v1/metrics") &&
			strings.Contains(string(r.Body), `"codex.statsig.update.count"`) &&
			strings.Contains(string(r.Body), `"401"`) {
			seenBoot401Metric = true
		}
	}
	if !seenBoot401Metric {
		t.Fatal("expected 401 on /statsig/bootstrap to record codex.statsig.update.count with http_status=401 before CheckAuthRejected")
	}
}
