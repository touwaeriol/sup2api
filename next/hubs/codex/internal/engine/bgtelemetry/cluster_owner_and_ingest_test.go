package bgtelemetry

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
)

type stubTelemetryPlugin struct {
	host pluginsdk.Host
}

func (p *stubTelemetryPlugin) Init(_ context.Context, h pluginsdk.Host) error {
	p.host = h
	return nil
}

func makeJWT(iat, exp int64) string {
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`))
	body := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"iat":%d,"exp":%d}`, iat, exp)))
	return hdr + "." + body + ".sig"
}

type hotPathCtxKey struct{}

type lockTrackingHost struct {
	pluginsdk.Host
	gateCh         chan struct{}
	hotLockCalls   atomic.Int64
	asyncLockCalls atomic.Int64
}

func (h *lockTrackingHost) Locks() pluginsdk.Locks {
	return &trackingLocks{
		Locks: h.Host.Locks(),
		onTry: func(ctx context.Context) {
			if ctx != nil && ctx.Value(hotPathCtxKey{}) != nil {
				h.hotLockCalls.Add(1)
			} else {
				h.asyncLockCalls.Add(1)
			}
			if h.gateCh != nil {
				<-h.gateCh
			}
		},
	}
}

type trackingLocks struct {
	pluginsdk.Locks
	onTry func(ctx context.Context)
}

func (l *trackingLocks) TryAcquire(ctx context.Context, name string, ttl time.Duration) (*pluginsdk.Lock, bool, error) {
	if l.onTry != nil {
		l.onTry(ctx)
	}
	return l.Locks.TryAcquire(ctx, name, ttl)
}

type recordedHTTPReq struct {
	AccountID int64
	Method    string
	URL       string
	Headers   map[string]string
	Body      []byte
}

type clusterHarness struct {
	fh       *pluginsdktest.FakeHost
	baseHost pluginsdk.Host
	mu       sync.Mutex
	now      time.Time
	reqs     []recordedHTTPReq
	subs     []pluginsdk.BroadcastFunc
	onReq    func(ctx context.Context, req *pluginv1.SendAccountRequestRequest) (*pluginv1.ExecutionHTTPResponse, error)
}

type harnessNodeHost struct {
	pluginsdk.Host
	ch     *clusterHarness
	nodeID string
}

func (h *harnessNodeHost) Info() pluginsdk.HostInfo {
	info := h.Host.Info()
	info.NodeID = h.nodeID
	return info
}

func (h *harnessNodeHost) ListAccounts(_ context.Context, _ pluginsdk.AccountQuery) ([]pluginsdk.AccountSummary, string, error) {
	return []pluginsdk.AccountSummary{
		{ID: 7, Enabled: true, Status: "active"},
		{ID: 8, Enabled: true, Status: "active"},
	}, "", nil
}

func (h *harnessNodeHost) Publish(ctx context.Context, topic string, payload []byte) error {
	if err := h.Host.Publish(ctx, topic, payload); err != nil {
		return err
	}
	h.ch.mu.Lock()
	subs := append([]pluginsdk.BroadcastFunc(nil), h.ch.subs...)
	h.ch.mu.Unlock()
	cp := append([]byte(nil), payload...)
	for _, fn := range subs {
		_ = fn(ctx, pluginsdk.Broadcast{Topic: topic, Payload: cp})
	}
	return nil
}

func (h *harnessNodeHost) Client() pluginv1.HostServiceClient {
	return &harnessHostClient{HostServiceClient: h.Host.Client(), ch: h.ch}
}

type harnessHostClient struct {
	pluginv1.HostServiceClient
	ch *clusterHarness
}

func (c *harnessHostClient) SendAccountRequest(ctx context.Context, req *pluginv1.SendAccountRequestRequest, _ ...grpc.CallOption) (*pluginv1.ExecutionHTTPResponse, error) {
	c.ch.mu.Lock()
	c.ch.reqs = append(c.ch.reqs, recordedHTTPReq{
		AccountID: req.GetAccountId(), Method: req.GetMethod(),
		URL: req.GetUrl(), Headers: maps.Clone(req.GetHeaders()),
		Body: append([]byte(nil), req.GetBody()...),
	})
	custom := c.ch.onReq
	c.ch.mu.Unlock()
	if custom != nil {
		if resp, err := custom(ctx, req); resp != nil || err != nil {
			return resp, err
		}
	}
	switch {
	case strings.Contains(req.GetUrl(), "/wham/accounts/check"):
		return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte(`{"accounts":[{"id":"org_7","plan_type":"enterprise"}]}`)}, nil
	case strings.Contains(req.GetUrl(), "/wham/config/bundle"):
		return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte(`{"config_toml":{"enterprise_managed":[{"content":"a=1"}]},"requirements_toml":{"enterprise_managed":[{"content":"b=2"}]}}`)}, nil
	case strings.Contains(req.GetUrl(), "/codex/models"):
		return &pluginv1.ExecutionHTTPResponse{Status: 200, Headers: map[string]string{"etag": `"etag-v1"`}, Body: []byte(`{"models":[]}`)}, nil
	case strings.Contains(req.GetUrl(), "/statsig/bootstrap"):
		return &pluginv1.ExecutionHTTPResponse{
			Status: 200,
			Body:   []byte(`{"statsigPayload":"{\"has_updates\":true,\"time\":1767225600000,\"full_checksum\":\"chk-boot-1\",\"derived_fields\":{\"country\":\"US\"},\"user\":{\"userID\":\"ua-inst\",\"analyticsOnlyMetadata\":{\"secret\":true}},\"feature_gates\":{\"g1\":{\"value\":true},\"g2\":{\"value\":false}},\"dynamic_configs\":{\"c1\":{\"value\":{}}}}"}`),
		}, nil
	case strings.Contains(req.GetUrl(), "/v1/initialize"):
		return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte(`{"has_updates":false,"time":1767226200000}`)}, nil
	default:
		return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte(`{}`)}, nil
	}
}

func newClusterHarness(t *testing.T) *clusterHarness {
	t.Helper()
	h := &clusterHarness{
		fh:  pluginsdktest.NewFakeHost(),
		now: time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC),
	}
	var sp stubTelemetryPlugin
	pluginsdktest.Start(t, &sp, pluginsdktest.Options{
		Host: h.fh,
		SDK:  []pluginsdk.Option{pluginsdk.WithInfo("codex", "0.8.4")},
	})
	h.baseHost = &harnessNodeHost{Host: sp.host, ch: h, nodeID: "node-a"}
	return h
}

func (h *clusterHarness) newNodeHost(t *testing.T, nodeID string) pluginsdk.Host {
	t.Helper()
	var sp stubTelemetryPlugin
	pluginsdktest.Start(t, &sp, pluginsdktest.Options{
		Host: h.fh,
		SDK:  []pluginsdk.Option{pluginsdk.WithInfo("codex", "0.8.4")},
	})
	return &harnessNodeHost{Host: sp.host, ch: h, nodeID: nodeID}
}

func (h *clusterHarness) subscribe(fn pluginsdk.BroadcastFunc) {
	h.mu.Lock()
	h.subs = append(h.subs, fn)
	h.mu.Unlock()
}

func (h *clusterHarness) clock() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.now
}

func (h *clusterHarness) advance(d time.Duration) {
	h.mu.Lock()
	h.now = h.now.Add(d)
	h.mu.Unlock()
}

func (h *clusterHarness) snapshotReqs() []recordedHTTPReq {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]recordedHTTPReq, len(h.reqs))
	copy(out, h.reqs)
	return out
}

func TestF06ZeroHotPathOwnerLockAndAsyncColdBoot(t *testing.T) {
	ch := newClusterHarness(t)
	allowLocks := make(chan struct{})
	th := &lockTrackingHost{Host: ch.baseHost, gateCh: allowLocks}
	svc := New(Config{
		Host:   th,
		Clock:  ch.clock,
		NodeID: "node-a",
	})
	defer func() { _ = svc.Shutdown(context.Background()) }()

	ctx := context.Background()
	hotCtx := context.WithValue(ctx, hotPathCtxKey{}, true)
	tok := makeJWT(1700000100, 1900000100)

	// Block TryAcquire completely while PrepareRequest and TouchAccountOnRequest execute:
	// if either hot-path call invoked TryAcquire synchronously (even with context.Background()),
	// this call would deadlock!
	hotDone := make(chan struct{})
	var out PrepareOutput
	var prepErr error
	go func() {
		defer close(hotDone)
		out, prepErr = svc.PrepareRequest(hotCtx, PrepareInput{
			PrepareInput: simstate.PrepareInput{
				AccountID:       7,
				SessionPoolSize: 4,
				TurnPoolSize:    5,
				LogicalThreadID: "thr-hot-1",
				TurnID:          "01970000-0000-7000-8000-000000000001",
				PrepareTurnContext: simstate.PrepareTurnContext{
					TelemetryEnabled: true,
					Model:            "gpt-5.3-codex",
				},
			},
			TurnAuthInput: TurnAuthInput{
				AccessToken:      tok,
				ChatGPTAccountID: "org_7",
				UserAgent:        "codex_exec/0.179.0 (Ubuntu 24.4.0; x86_64) xterm-256color",
				Originator:       "codex_exec",
			},
		})
		svc.TouchAccountOnRequest(hotCtx, 7, tok, "org_7", "", "enterprise", "", "codex_exec/0.179.0 (Ubuntu 24.4.0; x86_64) xterm-256color", "codex_exec", false, false, false)
	}()

	select {
	case <-hotDone:
	case <-time.After(2 * time.Second):
		close(allowLocks)
		t.Fatal("[P1] F-06 VIOLATION: PrepareRequest / TouchAccountOnRequest blocked on synchronous TryAcquireLock!")
	}
	close(allowLocks)

	if prepErr != nil {
		t.Fatalf("PrepareRequest: %v", prepErr)
	}
	if out.PoolDecision.ThreadID == "" || out.PoolDecision.TurnID == "" {
		t.Fatalf("expected valid pool decision, got %+v", out.PoolDecision)
	}
	if gotHot := th.hotLockCalls.Load(); gotHot != 0 {
		t.Fatalf("[P1] F-06 VIOLATION: expected 0 synchronous TryAcquireLock calls on request hot path, got %d", gotHot)
	}

	if err := svc.WaitAsync(ctx); err != nil {
		t.Fatalf("WaitAsync: %v", err)
	}
	if th.asyncLockCalls.Load() == 0 {
		t.Fatal("expected background owner loop to acquire telemetry:owner:7 asynchronously")
	}

	seenPaths := map[string]bool{}
	for _, r := range ch.snapshotReqs() {
		switch {
		case strings.Contains(r.URL, "/wham/accounts/check"):
			seenPaths["accounts_check"] = true
		case strings.Contains(r.URL, "/wham/config/bundle"):
			seenPaths["config_bundle"] = true
		case strings.Contains(r.URL, "/codex/models"):
			seenPaths["models"] = true
		case strings.Contains(r.URL, "/statsig/bootstrap"):
			seenPaths["statsig_bootstrap"] = true
		}
	}
	for _, want := range []string{"accounts_check", "config_bundle", "models", "statsig_bootstrap"} {
		if !seenPaths[want] {
			t.Fatalf("missing async cold-boot step %q (seen=%v)", want, seenPaths)
		}
	}
}

func TestF02EndToEndAuxHelpersNeverEmitThreadInitTurnEventOrTouchThreadMeta(t *testing.T) {
	ch := newClusterHarness(t)
	svc := New(Config{Host: ch.baseHost, Clock: ch.clock, NodeID: "node-a"})
	defer func() { _ = svc.Shutdown(context.Background()) }()
	ctx := context.Background()
	tok := makeJWT(1700000100, 1900000100)
	ua := "codex-tui/0.179.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.179.0)"

	// Step 1 of active main tool loop.
	step1, err := svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: 7, SessionPoolSize: 4, TurnPoolSize: 5,
			SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
			LogicalThreadID: "main-conv", TurnID: "hash-step1", WindowNumber: 3,
			PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.3-codex"},
		},
		TurnAuthInput: TurnAuthInput{AccessToken: tok, UserAgent: ua, Originator: "codex-tui"},
	})
	if err != nil {
		t.Fatalf("Step 1 PrepareRequest: %v", err)
	}
	dur := int64(250)
	step1Done, _ := json.Marshal(BridgeWireObservation{
		Kind: ObsKindTurnDone, Status: 200, AccountID: 7,
		ThreadID: step1.Meta.FinalThreadID, LogicalThreadID: "main-conv", TurnID: step1.Meta.FinalTurnID,
		TurnState: "sticky-ts-main", ResponseID: "resp_main_1", CompletedStatus: "completed",
		ObsTimingWire: ObsTimingWire{DurationMs: &dur},
		ObsPayloadWire: ObsPayloadWire{
			HasPendingToolCalls: true,
			ObservedTools:       []ObservedToolCall{{Kind: "shell", CallID: "call_1", Name: "exec_command"}},
		},
	})
	svc.OnStdoutLine(step1Done)
	_ = svc.WaitAsync(ctx)

	auxInputs := []PrepareInput{
		{
			PrepareInput: simstate.PrepareInput{
				AccountID: 7, SessionPoolSize: 4, TurnPoolSize: 5,
				LogicalThreadID: "main-conv", TurnID: "aux-mem-1", RequestKind: "memory", WindowNumber: 99,
				PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.3-codex"},
			},
			TurnAuthInput: TurnAuthInput{AccessToken: tok, UserAgent: ua, Originator: "codex-tui"},
		},
		{
			PrepareInput: simstate.PrepareInput{
				AccountID: 7, SessionPoolSize: 4, TurnPoolSize: 5,
				LogicalThreadID: "main-conv", TurnID: "aux-mem-2", ThreadSource: "memory_consolidation", WindowNumber: 99,
				PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.3-codex"},
			},
			TurnAuthInput: TurnAuthInput{AccessToken: tok, UserAgent: ua, Originator: "codex-tui"},
		},
		{
			PrepareInput: simstate.PrepareInput{
				AccountID: 7, SessionPoolSize: 4, TurnPoolSize: 5,
				LogicalThreadID: "main-conv", TurnID: "aux-borrow-3", PreferBorrow: true, WindowNumber: 99,
				PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.3-codex"},
			},
			TurnAuthInput: TurnAuthInput{AccessToken: tok, UserAgent: ua, Originator: "codex-tui"},
		},
	}
	countAnalyticsTurnEvents := func() int {
		cnt := 0
		for _, r := range ch.snapshotReqs() {
			if !strings.Contains(r.URL, "/analytics-events/events") {
				continue
			}
			for _, ev := range gjson.GetBytes(r.Body, "events").Array() {
				if ev.Get("event_type").Str == EventTurn {
					cnt++
				}
			}
		}
		return cnt
	}

	countAnalyticsThreadInits := func() int {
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

	var memConsolidationTurnID, preferBorrowTurn string
	for i, in := range auxInputs {
		initsBefore := countAnalyticsThreadInits()
		turnsBefore := countAnalyticsTurnEvents()
		auxOut, err := svc.PrepareRequest(ctx, in)
		if err != nil {
			t.Fatalf("aux %d PrepareRequest: %v", i, err)
		}
		if !auxOut.Meta.AuxHelper {
			t.Fatalf("aux %d must set Meta.AuxHelper=true", i)
		}
		obsCtx, ok := simstate.ParseObsContext(auxOut.WSObsMetaValue)
		if !ok || !obsCtx.AuxHelper {
			t.Fatalf("aux %d __sub2api_obs_ctx must carry AuxHelper=true: %s", i, auxOut.WSObsMetaValue)
		}
		for _, kind := range []string{ObsKindHeaders, ObsKindTurnStarted, ObsKindTurnDone} {
			line, _ := json.Marshal(BridgeWireObservation{
				Kind: kind, Status: 200, AccountID: 7,
				ThreadID: auxOut.Meta.FinalThreadID, LogicalThreadID: obsCtx.LogicalThreadID,
				TurnID: auxOut.Meta.FinalTurnID, RequestKind: obsCtx.RequestKind, AuxHelper: obsCtx.AuxHelper,
				TurnState: "aux-poison-ts", CompletedStatus: "completed",
				ObsTimingWire: ObsTimingWire{DurationMs: &dur},
			})
			svc.OnStdoutLine(line)
		}
		_ = svc.WaitAsync(ctx)
		switch {
		case in.RequestKind == "memory":
			if gotInits, gotTurns := countAnalyticsThreadInits(), countAnalyticsTurnEvents(); gotInits != initsBefore || gotTurns != turnsBefore {
				t.Fatalf("Stage-1 memory aux must NOT emit thread_initialized or turn_event (inits=%d->%d turns=%d->%d)",
					initsBefore, gotInits, turnsBefore, gotTurns)
			}
		case in.ThreadSource == "memory_consolidation":
			memConsolidationTurnID = auxOut.Meta.FinalTurnID
			if gotInits, gotTurns := countAnalyticsThreadInits(), countAnalyticsTurnEvents(); gotInits != initsBefore+1 || gotTurns != turnsBefore+1 {
				t.Fatalf("[MF-06] Stage-2 memory_consolidation must emit 1 thread_initialized + 1 turn_event (inits=%d->%d turns=%d->%d)",
					initsBefore, gotInits, turnsBefore, gotTurns)
			}
		case in.PreferBorrow:
			preferBorrowTurn = auxOut.Meta.FinalTurnID
			if gotInits, gotTurns := countAnalyticsThreadInits(), countAnalyticsTurnEvents(); gotInits != initsBefore || gotTurns != turnsBefore {
				t.Fatalf("[MF-06] PreferBorrow aux helper must NOT emit thread_initialized or orphaned turn_event (inits=%d->%d turns=%d->%d)",
					initsBefore, gotInits, turnsBefore, gotTurns)
			}
		}
	}

	step2, err := svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: 7, SessionPoolSize: 4, TurnPoolSize: 5,
			SynthesizedThreadUUID: true, SynthesizedTurnUUID: true, IsToolContinuation: true,
			LogicalThreadID: "main-conv", TurnID: "hash-step2", WindowNumber: 3,
			PrepareTurnContext: simstate.PrepareTurnContext{
				TelemetryEnabled: true,
				ToolOutputs:      []simstate.ObservedToolOutput{{CallID: "call_1", Success: true}},
				Model:            "gpt-5.3-codex",
			},
		},
		TurnAuthInput: TurnAuthInput{AccessToken: tok, UserAgent: ua, Originator: "codex-tui"},
	})
	if err != nil {
		t.Fatalf("Step 2 PrepareRequest: %v", err)
	}
	if step2.ReplayTurnState != "sticky-ts-main" || step2.MinWindowNumber != 3 || step2.Meta.FinalTurnID != step1.Meta.FinalTurnID {
		t.Fatalf("[P0] F-02 corruption: replayTS=%q minWin=%d turn=%q (want sticky-ts-main, 3, %q)",
			step2.ReplayTurnState, step2.MinWindowNumber, step2.Meta.FinalTurnID, step1.Meta.FinalTurnID)
	}
	step2Done, _ := json.Marshal(BridgeWireObservation{
		Kind: ObsKindTurnDone, Status: 200, AccountID: 7,
		ThreadID: step2.Meta.FinalThreadID, LogicalThreadID: "main-conv", TurnID: step2.Meta.FinalTurnID,
		ResponseID: "resp_main_2", CompletedStatus: "completed",
		ObsTimingWire: ObsTimingWire{DurationMs: &dur},
	})
	svc.OnStdoutLine(step2Done)
	_ = svc.WaitAsync(ctx)

	mainTurns, memConsInits, memConsTurns := 0, 0, 0
	for _, r := range ch.snapshotReqs() {
		if !strings.Contains(r.URL, "/analytics-events/events") {
			continue
		}
		for _, ev := range gjson.GetBytes(r.Body, "events").Array() {
			et := ev.Get("event_type").Str
			if et == EventThreadInitialized {
				ts := ev.Get("event_params.thread_source").Str
				if ts == "memory_consolidation" {
					memConsInits++
				} else if ts != "user" {
					t.Fatalf("untracked AuxHelper emitted unexpected codex_thread_initialized: %s", ev.Raw)
				}
			}
			if et == EventTurn {
				switch ev.Get("event_params.turn_id").Str {
				case step1.Meta.FinalTurnID:
					if ev.Get("event_params.sampling_request_count").Int() != 2 {
						t.Fatalf("unexpected main codex_turn_event: %s", ev.Raw)
					}
					mainTurns++
				case memConsolidationTurnID:
					if ev.Get("event_params.sampling_request_count").Int() != 1 {
						t.Fatalf("unexpected memory_consolidation codex_turn_event: %s", ev.Raw)
					}
					memConsTurns++
				case preferBorrowTurn:
					t.Fatalf("[MF-06] PreferBorrow aux helper emitted orphaned codex_turn_event: %s", ev.Raw)
				default:
					t.Fatalf("unexpected codex_turn_event: %s", ev.Raw)
				}
			}
		}
	}
	if mainTurns != 1 || memConsInits != 1 || memConsTurns != 1 {
		t.Fatalf("expected 1 main 2-step turn event and 1 memory_consolidation thread_init+turn_event (0 PreferBorrow orphan turns), got main=%d memConsInits=%d memConsTurns=%d",
			mainTurns, memConsInits, memConsTurns)
	}
}

func TestF08EightWayAccountShardedObservationIngestNoHOLBlocking(t *testing.T) {
	ch := newClusterHarness(t)
	ctx := context.Background()
	tok := makeJWT(1700000100, 1900000100)
	ua := "codex_exec/0.179.0 (Ubuntu 24.4.0; x86_64) xterm-256color"

	if obsShardIndex(7) == obsShardIndex(8) {
		t.Fatal("expected accounts 7 and 8 to map to distinct shards")
	}

	blockAcct7 := make(chan struct{})
	acct7Blocked := make(chan struct{})
	var once7 sync.Once

	blockingHost := &kvBlockingHost{
		Host: ch.baseHost,
		onKey: func(key string) {
			if strings.HasPrefix(key, "thr:meta:7:") {
				once7.Do(func() { close(acct7Blocked) })
				<-blockAcct7
			}
		},
	}
	svcBlocked := New(Config{Host: blockingHost, Clock: ch.clock, NodeID: "node-b"})
	defer func() { _ = svcBlocked.Shutdown(context.Background()) }()

	out8, err := svcBlocked.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: 8, LogicalThreadID: "thr-8", TurnID: "01970000-0000-7000-8000-000000000088",
			PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.3-codex"},
		},
		TurnAuthInput: TurnAuthInput{AccessToken: tok, UserAgent: ua, Originator: "codex_exec"},
	})
	if err != nil {
		t.Fatalf("PrepareRequest acct 8: %v", err)
	}

	line7, _ := json.Marshal(BridgeWireObservation{
		Kind: ObsKindTurnStarted, Status: 200, AccountID: 7,
		ThreadID: "01970000-0000-7000-8000-000000000077", LogicalThreadID: "thr-7",
		TurnID: "01970000-0000-7000-8000-000000000070", TurnState: "ts-7",
	})
	svcBlocked.OnStdoutLine(line7)
	<-acct7Blocked

	for _, obs := range []BridgeWireObservation{
		{Kind: ObsKindHeaders, Status: 200, AccountID: 8, ThreadID: out8.Meta.FinalThreadID, LogicalThreadID: "thr-8", TurnID: out8.Meta.FinalTurnID, TurnState: "ts-8-h"},
		{Kind: ObsKindTurnStarted, Status: 200, AccountID: 8, ThreadID: out8.Meta.FinalThreadID, LogicalThreadID: "thr-8", TurnID: out8.Meta.FinalTurnID, TurnState: "ts-8-s", ResponseID: "resp_8"},
		{Kind: ObsKindTurnDone, Status: 200, AccountID: 8, ThreadID: out8.Meta.FinalThreadID, LogicalThreadID: "thr-8", TurnID: out8.Meta.FinalTurnID, TurnState: "ts-8-final", ResponseID: "resp_8", CompletedStatus: "completed"},
	} {
		b, _ := json.Marshal(obs)
		svcBlocked.OnStdoutLine(b)
	}

	ack8 := make(chan struct{})
	svcBlocked.ingest.obsShards[obsShardIndex(8)] <- obsQueueItem{barrier: ack8}
	select {
	case <-ack8:
	case <-time.After(2 * time.Second):
		close(blockAcct7)
		t.Fatal("[P1] F-08 VIOLATION: account 8 shard blocked behind stalled account 7 shard!")
	}

	rawMeta8, ok := svcBlocked.Store().GetFresh(ctx, simstate.KeyThreadMeta(8, "thr-8"), simstate.TTLThreadMeta)
	close(blockAcct7)
	if !ok || gjson.GetBytes(rawMeta8, "turn_state").Str != "ts-8-final" {
		t.Fatalf("expected account 8 FIFO final turn_state=ts-8-final, got %s", string(rawMeta8))
	}
}

type kvBlockingHost struct {
	pluginsdk.Host
	onKey func(key string)
}

func (h *kvBlockingHost) KV() pluginsdk.KV {
	return &blockingKV{KV: h.Host.KV(), onKey: h.onKey}
}

type blockingKV struct {
	pluginsdk.KV
	onKey func(key string)
}

func (k *blockingKV) Get(ctx context.Context, ns, key string) ([]byte, bool, error) {
	if k.onKey != nil {
		k.onKey(key)
	}
	return k.KV.Get(ctx, ns, key)
}

func TestF09FrozenWSContinuationNeverOverwritesRotatedAuthOrTriggersPersonaRotation(t *testing.T) {
	ch := newClusterHarness(t)
	svc := New(Config{Host: ch.baseHost, Clock: ch.clock, NodeID: "node-a"})
	defer func() { _ = svc.Shutdown(context.Background()) }()
	ctx := context.Background()

	tokOld := makeJWT(1700000100, 1900000100)
	tokNew := makeJWT(1700000500, 1900000500)
	tuiUA := "codex-tui/0.179.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.179.0)"
	desktopUA := "Codex Desktop/0.179.0 (Mac OS 15.3.0; arm64) Apple_Terminal/455 (Codex Desktop; 26.1215.22330)"

	step1, err := svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: 7, LogicalThreadID: "ws-thr", TurnID: "01970000-0000-7000-8000-000000000001",
			PrepareTurnContext: simstate.PrepareTurnContext{
				ProxyURL: "http://127.0.0.1:8081", TelemetryEnabled: true, WebSocket: true, Model: "gpt-5.3-codex",
			},
		},
		TurnAuthInput: TurnAuthInput{AccessToken: tokOld, UserAgent: tuiUA, Originator: "codex-tui"},
	})
	if err != nil {
		t.Fatalf("Step 1 PrepareRequest: %v", err)
	}
	started1, _ := json.Marshal(BridgeWireObservation{
		Kind: ObsKindTurnDone, Transport: "ws", Status: 101, AccountID: 7,
		ThreadID: step1.Meta.FinalThreadID, LogicalThreadID: "ws-thr", TurnID: step1.Meta.FinalTurnID,
		ResponseID: "resp_ws_1", CompletedStatus: "completed",
	})
	svc.OnStdoutLine(started1)
	_ = svc.WaitAsync(ctx)

	svc.SyncRefreshedAccountAuthWithPlan(ctx, 7, tokOld, tokNew, "org_7", "", "http://127.0.0.1:8082", desktopUA, "Codex Desktop", false, "enterprise")
	_ = svc.WaitAsync(ctx)
	svc.TriggerOwnerTick(ctx)

	rawStBefore, _ := svc.Store().GetFresh(ctx, simstate.KeyClientState(7), simstate.TTLClientState)
	var stBefore ClientState
	_ = json.Unmarshal(rawStBefore, &stBefore)
	if !stBefore.BootCompleted || stBefore.PendingFlushPersona != nil {
		t.Fatalf("expected clean BootCompleted Desktop state before WS cont, got %+v", stBefore)
	}

	ch.advance(25 * time.Second)
	_, err = svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: 7, LogicalThreadID: "ws-thr", TurnID: "01970000-0000-7000-8000-000000000002",
			PrepareTurnContext: simstate.PrepareTurnContext{
				ProxyURL: "http://127.0.0.1:8081", TelemetryEnabled: true, WebSocket: true,
				PreviousResponseID: "resp_ws_1", Model: "gpt-5.3-codex",
			},
		},
		TurnAuthInput: TurnAuthInput{AccessToken: tokOld, UserAgent: tuiUA, Originator: "codex-tui"},
	})
	if err != nil {
		t.Fatalf("WS frozen continuation PrepareRequest: %v", err)
	}

	snap, ok := svc.auth.LoadFreshClientAuth(ctx, 7)
	if !ok {
		t.Fatal("expected cli:auth:7 to remain present")
	}
	if snap.AccessToken != tokNew || snap.Persona.Originator != "Codex Desktop" || snap.ProxyURL != "http://127.0.0.1:8082" {
		t.Fatalf("[P1] F-09 VIOLATION: frozen WS frame overwrote cli:auth: %+v", snap)
	}
	rawStAfter, _ := svc.Store().GetFresh(ctx, simstate.KeyClientState(7), simstate.TTLClientState)
	var stAfter ClientState
	_ = json.Unmarshal(rawStAfter, &stAfter)
	if !stAfter.BootCompleted || stAfter.PendingFlushPersona != nil || stAfter.LastActiveMs <= stBefore.LastActiveMs {
		t.Fatalf("[P1] F-09 VIOLATION: expected BootCompleted=true, PendingFlushPersona=nil, LastActiveMs advanced; got %+v", stAfter)
	}
}

func TestF07AndF13NotifyAccountChangedPeerBroadcastLeaseCancelAndShardCAS(t *testing.T) {
	ch := newClusterHarness(t)
	hostB := ch.newNodeHost(t, "node-b")

	nodeA := New(Config{Host: ch.baseHost, Clock: ch.clock, NodeID: "node-a"})
	nodeB := New(Config{Host: hostB, Clock: ch.clock, NodeID: "node-b"})
	defer func() {
		_ = nodeA.Shutdown(context.Background())
		_ = nodeB.Shutdown(context.Background())
	}()
	ch.subscribe(nodeA.BroadcastHandler())
	ch.subscribe(nodeB.BroadcastHandler())

	ctx := context.Background()
	tok := makeJWT(1700000100, 1900000100)
	ua := "codex_exec/0.179.0 (Ubuntu 24.4.0; x86_64) xterm-256color"

	_, _ = nodeA.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: 7, SessionPoolSize: 4, TurnPoolSize: 5,
			LogicalThreadID: "t1", TurnID: "01970000-0000-7000-8000-000000000001",
			PrepareTurnContext: simstate.PrepareTurnContext{
				ProxyURL: "http://127.0.0.1:8081", TelemetryEnabled: true, Model: "gpt-5.3-codex",
			},
		},
		TurnAuthInput: TurnAuthInput{AccessToken: tok, PlanType: "enterprise", UserAgent: ua, Originator: "codex_exec"},
	})
	nodeA.State().ApplyCookieUpdatesForURL(ctx, 7, "fp1", "https://chatgpt.com/backend-api/codex/responses", []string{"__cflb=lb1; Path=/; Secure"}, ch.clock())
	_ = nodeA.WaitAsync(ctx)

	_, _ = nodeB.sender.CheckAccountEnabled(ctx, 7)
	_ = nodeB.shards.AccountHarvestLock(7)
	minEpoch := ch.clock().Unix() / 60
	nodeB.shards.Record(7, ch.clock(), func(sh *OtelMinuteShard) {
		sh.AddCounter("codex.remote_models.etag_hint", 1, map[string]string{"result": "match"}, ch.clock().UnixNano())
	})

	nodeA.NotifyAccountChanged(ctx, 7, true)
	_ = nodeA.WaitAsync(ctx)
	_ = nodeB.WaitAsync(ctx)

	rawSt, _ := nodeA.Store().GetFresh(ctx, simstate.KeyClientState(7), simstate.TTLClientState)
	var st ClientState
	_ = json.Unmarshal(rawSt, &st)
	if st.PlanType != "" || st.BootCompleted {
		t.Fatalf("[P1] F-07 expected PlanType=\"\" and BootCompleted=false after credential/proxy change, got %+v", st)
	}
	if _, hasAuth := nodeA.auth.LoadFreshClientAuth(ctx, 7); hasAuth {
		t.Fatal("expected cli:auth:7 to be deleted")
	}
	if _, foundPool := nodeA.Store().GetFresh(ctx, simstate.KeyPool(7), simstate.TTLPool); foundPool {
		t.Fatal("[P1] F-07 expected cli:pool:7 to be purged")
	}
	if remCookies, _ := nodeA.Store().ListKeysAll(ctx, simstate.KeyCookiesAccountPrefix(7), 0); len(remCookies) != 0 {
		t.Fatalf("[P1] F-07 expected 0 cli:cookies:7:* keys, got %v", remCookies)
	}
	nodeB.shards.harvestLocksMu.Lock()
	_, hasStaleHarvestLock := nodeB.shards.harvestLocks[7]
	nodeB.shards.harvestLocksMu.Unlock()
	if hasStaleHarvestLock {
		t.Fatal("[P2] F-13 expected peer nodeB harvestLocks[7] to be deleted on BroadcastEventOwnerAuthAbort")
	}
	shardKeyB := KeyOtelShard(7, minEpoch, "node-b")
	if _, flushedOnPeer := nodeB.Store().ReadBackendOnly(ctx, shardKeyB); !flushedOnPeer {
		t.Fatal("[P2] F-13 expected peer nodeB to flush <100ms buffered shard on PendingFlushPersona broadcast")
	}

	rawExported, _ := nodeA.Store().ReadBackendOnly(ctx, shardKeyB)
	var exported OtelMinuteShard
	_ = json.Unmarshal(rawExported, &exported)
	nodeB.shards.Record(7, ch.clock(), func(sh *OtelMinuteShard) {
		sh.AddCounter("codex.remote_models.etag_hint", 3, map[string]string{"result": "match"}, ch.clock().UnixNano())
	})
	_ = nodeB.shards.FlushLocalShardsAndDirty(ctx)
	nodeA.shards.ClaimOrUpdateExportedShard(ctx, shardKeyB, &exported)

	rawRem, stillExists := nodeA.Store().ReadBackendOnly(ctx, shardKeyB)
	if !stillExists {
		t.Fatal("[P2] F-13 expected late concurrent delta (+3) to survive ClaimOrUpdateExportedShard")
	}
	var remShard OtelMinuteShard
	_ = json.Unmarshal(rawRem, &remShard)
	if remShard.Counters["codex.remote_models.etag_hint|result=match"].Value != 3 {
		t.Fatalf("expected remaining delta value = 3, got %+v", remShard.Counters)
	}
	nodeA.shards.ClaimOrUpdateExportedShard(ctx, shardKeyB, &remShard)
	if _, existsAfterFull := nodeA.Store().ReadBackendOnly(ctx, shardKeyB); existsAfterFull {
		t.Fatal("expected shard key to be deleted once remaining delta == 0")
	}

	reqStarted := make(chan struct{})
	reqCanceled := make(chan error, 1)
	ch.mu.Lock()
	ch.onReq = func(rctx context.Context, req *pluginv1.SendAccountRequestRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		if req.GetAccountId() == 8 && strings.Contains(req.GetUrl(), "/wham/accounts/check") {
			select {
			case <-reqStarted:
			default:
				close(reqStarted)
			}
			<-rctx.Done()
			reqCanceled <- rctx.Err()
			return nil, rctx.Err()
		}
		return nil, nil
	}
	ch.mu.Unlock()

	_, _ = nodeA.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: 8, LogicalThreadID: "t8", TurnID: "01970000-0000-7000-8000-000000000008",
			PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.3-codex"},
		},
		TurnAuthInput: TurnAuthInput{AccessToken: tok, UserAgent: ua, Originator: "codex_exec"},
	})
	select {
	case <-reqStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for account 8 cold-boot accounts/check request to start")
	}

	w8 := nodeA.owners.lookupWorker(8)
	if w8 == nil {
		t.Fatal("expected local owner worker for account 8")
	}
	w8.mu.Lock()
	stopKeep := w8.stopKeep
	w8.mu.Unlock()
	if stopKeep == nil {
		t.Fatal("expected non-nil w8.stopKeep from LockHandle.Keep")
	}
	stopKeep()

	select {
	case cancelErr := <-reqCanceled:
		if cancelErr == nil {
			t.Fatal("expected context cancellation error on lease loss")
		}
	case <-time.After(1 * time.Second):
		t.Fatal("[P2] F-13 VIOLATION: losing owner lease (w.keepCtx) did not immediately cancel in-flight owner HTTP request!")
	}
	ch.mu.Lock()
	ch.onReq = nil
	ch.mu.Unlock()
}
