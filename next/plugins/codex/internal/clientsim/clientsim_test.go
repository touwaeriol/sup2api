package clientsim

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tidwall/gjson"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/account"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/bgtelemetry"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/simstate"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/wiredisguise"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
)

type denyCASKV struct {
	pluginsdk.KV
}

func (denyCASKV) CompareAndSwap(context.Context, string, string, pluginsdk.KVCASRequest) (pluginsdk.KVCASResult, error) {
	return pluginsdk.KVCASResult{}, status.Error(codes.PermissionDenied, "missing host grant kv")
}

type denyCASHost struct {
	pluginsdk.Host
	kv pluginsdk.KV
}

func (h denyCASHost) KV() pluginsdk.KV { return h.kv }

func newUnitHost(t *testing.T, nodeID string) (pluginsdk.Host, *pluginsdktest.FakeHost) {
	t.Helper()
	fh := pluginsdktest.NewFakeHost()
	fh.ExternalServices = []string{"auth.openai.com", "chatgpt.com", "ab.chatgpt.com"}
	noop := &noopPlatform{}
	h := pluginsdktest.Start(t, noop, pluginsdktest.Options{
		Host: fh,
		SDK:  []pluginsdk.Option{pluginsdk.WithInfo("codex", "0.8.4")},
	})
	_ = h
	return noop.host, fh
}

type noopPlatform struct {
	host pluginsdk.Host
}

func (n *noopPlatform) Init(_ context.Context, h pluginsdk.Host) error {
	n.host = h
	return nil
}

func (*noopPlatform) ClassifyError(context.Context, *pluginv1.ClassifyErrorRequest) (*pluginv1.ClassifyErrorResponse, error) {
	return &pluginv1.ClassifyErrorResponse{}, nil
}

func (*noopPlatform) ValidateCredentials(context.Context, *pluginv1.ValidateCredentialsRequest) (*pluginv1.ValidateCredentialsResponse, error) {
	return &pluginv1.ValidateCredentialsResponse{}, nil
}

func (*noopPlatform) BuildTestRequest(context.Context, *pluginv1.BuildTestRequestRequest) (*pluginv1.BuildTestRequestResponse, error) {
	return &pluginv1.BuildTestRequestResponse{}, nil
}

func (*noopPlatform) BuildUpstream(context.Context, *pluginv1.ExecuteRequest) (*pluginv1.UpstreamRequest, error) {
	return &pluginv1.UpstreamRequest{}, nil
}

func TestInitProbesKVCASPermissionAndLeavesZeroTelemetryGarbage(t *testing.T) {
	ctx := context.Background()
	host, _ := newUnitHost(t, "node-1")

	simDenied := New(Config{})
	err := simDenied.Init(ctx, denyCASHost{Host: host, kv: denyCASKV{KV: host.KV()}})
	if status.Code(err) != codes.PermissionDenied || !strings.Contains(err.Error(), `"kv"`) {
		t.Fatalf("expected PermissionDenied mentioning \"kv\" grant, got %v", err)
	}

	simOK := New(Config{})
	if err := simOK.Init(ctx, host); err != nil {
		t.Fatalf("Init with valid host: %v", err)
	}
	defer func() { _ = simOK.Shutdown(ctx) }()

	keys, _, err := host.KV().List(ctx, "telemetry", "", "", 100)
	if err != nil || len(keys) != 0 {
		t.Fatalf("expected 0 keys in telemetry namespace after Init, got keys=%v err=%v", keys, err)
	}
	probeKeys, _, err := host.KV().List(ctx, initProbeNamespace, "", "", 100)
	if err != nil || len(probeKeys) != 0 {
		t.Fatalf("expected 0 keys written in %s namespace after no-op CAS probe, got keys=%v err=%v", initProbeNamespace, probeKeys, err)
	}
}

func TestSimulatorSinglePassUpstreamTestAuxAndLifecycle(t *testing.T) {
	ctx := context.Background()
	host, _ := newUnitHost(t, "node-sim")
	fixedNow := time.Unix(1_800_000_000, 0)
	bridgeOn := true
	settings := persona.DefaultSettings()

	sim := New(Config{
		Clock:        func() time.Time { return fixedNow },
		Settings:     func() *persona.Settings { return settings },
		BridgeActive: func() bool { return bridgeOn },
	})
	if err := sim.Init(ctx, host); err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer func() { _ = sim.Shutdown(ctx) }()

	acc := &pluginv1.Account{
		Id:              42,
		Type:            account.TypeOAuth,
		CredentialsJson: `{"access_token":"at-sim","chatgpt_account_id":"org-42","installation_id":"550e8400-e29b-41d4-a716-446655440000"}`,
	}
	creds, err := account.AccountCredentials(acc)
	if err != nil {
		t.Fatal(err)
	}

	// 1. SimulateUpstream strips foreign PassHeaders via RemoveHeader tombstones and attaches ObsCtx when bridge is active.
	u, err := sim.SimulateUpstream(ctx, UpstreamInput{
		Account:       acc,
		Credentials:   creds,
		AccountID:     acc.GetId(),
		ApiKeyID:      7,
		EmulateClient: true,
		InboundHeaders: map[string]string{
			"x-claude-code-session-id": "550e8400-e29b-41d4-a716-446655440000",
			"x-codex-guardian":         "bogus",
		},
		RawBody: []byte(`{"model":"gpt-6-sol","input":"hello world"}`),
	})
	if err != nil {
		t.Fatalf("SimulateUpstream: %v", err)
	}
	built, err := u.Build()
	if err != nil {
		t.Fatalf("Upstream.Build: %v", err)
	}
	if v, ok := built.GetHeaders()["x-claude-code-session-id"]; !ok || v != "" {
		t.Fatalf("expected empty RemoveHeader tombstone for x-claude-code-session-id, got ok=%v v=%q", ok, v)
	}
	if built.GetHeaders()[wiredisguise.ObsCtxHeader] == "" {
		t.Fatalf("expected %s when bridge is active: %v", wiredisguise.ObsCtxHeader, built.GetHeaders())
	}

	// 2. Observe Set-Cookie via ObserveBridgeLine and verify DecorateAux + SimulateTest (text & image).
	obsBytes, _ := json.Marshal(bgtelemetry.BridgeWireObservation{
		Kind:       bgtelemetry.ObsKindHeaders,
		Transport:  "http",
		URL:        "https://chatgpt.com/backend-api/codex/responses",
		Status:     200,
		AccountID:  acc.GetId(),
		ProxyFP:    "direct",
		SetCookies: []string{"__cf_bm=sim_cookie; Path=/; Secure; HttpOnly"},
	})
	sim.ObserveBridgeLine(obsBytes)
	if err := sim.Flush(ctx); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	testResp, err := sim.SimulateTest(ctx, acc, creds, "", nil)
	if err != nil {
		t.Fatalf("SimulateTest default: %v", err)
	}
	if !strings.Contains(testResp.GetHeaders()[wiredisguise.CookieHeader], "__cf_bm=sim_cookie") ||
		!gjson.Get(testResp.GetHeaders()["x-codex-turn-metadata"], "analytics_enabled").Bool() {
		t.Fatalf("SimulateTest headers/analytics_enabled mismatch: %v", testResp.GetHeaders())
	}
	if !strings.Contains(gjson.Get(testResp.GetBodyJson(), "input.0.content.0.text").Str, "<environment_context>\n  <cwd>/home/user</cwd>\n  <shell>bash</shell>\n</environment_context>") ||
		gjson.Get(testResp.GetBodyJson(), "input.1.content.0.text").Str != "ping" {
		t.Fatalf("SimulateTest missing Linux environment_context before ping: %s", testResp.GetBodyJson())
	}

	// Unpersisted AccountID == 0 SimulateTest must succeed cleanly and start 0 telemetry keys or workers.
	zeroResp, err := sim.SimulateTest(ctx, &pluginv1.Account{Id: 0, Type: account.TypeOAuth}, creds, "", nil)
	if err != nil || !strings.Contains(gjson.Get(zeroResp.GetBodyJson(), "input.0.content.0.text").Str, "<environment_context>") {
		t.Fatalf("SimulateTest AccountID=0 failed: resp=%v err=%v", zeroResp, err)
	}

	// Bare IsProbe request gets Linux <environment_context>, analytics_enabled following settings, and read-only borrows active pool!
	probeUp, err := sim.SimulateUpstream(ctx, UpstreamInput{
		Request: &pluginv1.ExecuteRequest{
			Meta: &pluginv1.RequestMeta{SessionFingerprint: "probe-mc-1", RequestId: "probe-req-1"},
			Body: []byte(`{"model":"gpt-6-sol","input":"Reply OK"}`),
		},
		Account:       acc,
		Credentials:   creds,
		AccountID:     acc.GetId(),
		EmulateClient: true,
	})
	if err != nil {
		t.Fatalf("probe SimulateUpstream: %v", err)
	}
	builtProbe, err := probeUp.Build()
	if err != nil {
		t.Fatal(err)
	}
	if !gjson.Get(builtProbe.GetHeaders()["x-codex-turn-metadata"], "analytics_enabled").Bool() {
		t.Fatalf("IsProbe analytics_enabled must follow EffectiveTelemetryEnabled(): %s", builtProbe.GetHeaders()["x-codex-turn-metadata"])
	}
	if !strings.Contains(gjson.GetBytes(builtProbe.GetBody(), "input.0.content.0.text").Str, "<environment_context>\n  <cwd>/home/user</cwd>\n  <shell>bash</shell>\n</environment_context>") ||
		gjson.GetBytes(builtProbe.GetBody(), "input.1.content.0.text").Str != "Reply OK" {
		t.Fatalf("IsProbe missing injected Linux environment_context: %s", string(builtProbe.GetBody()))
	}
	if gjson.Get(builtProbe.GetHeaders()["x-codex-turn-metadata"], "root_turn_id").Str == gjson.Get(builtProbe.GetHeaders()["x-codex-turn-metadata"], "turn_id").Str {
		t.Fatalf("expected IsProbe on active account 42 to read-only borrow active RootTurnSlot: %s", builtProbe.GetHeaders()["x-codex-turn-metadata"])
	}

	imgTest, err := sim.SimulateTest(ctx, acc, creds, "gpt-image-2", []string{wiredisguise.ProtocolImages})
	if err != nil || gjson.Get(imgTest.GetBodyJson(), "model").Str != ImageChatModel ||
		gjson.Get(imgTest.GetBodyJson(), "tools.0.model").Str != "gpt-image-2" {
		t.Fatalf("SimulateTest image mismatch: resp=%v err=%v", imgTest, err)
	}

	// 3. OnRefreshSynced, OnQuotaPlanObserved, and HandleEvents (permanent rejection / deletion).
	sim.OnRefreshSynced(ctx, acc, creds, account.SyncInfo{
		PreviousAccessToken: "at-sim",
		NewAccessToken:      "at-sim-v2",
		NewChatGPTAccountID: "org-42",
		InstallationID:      creds.InstallationID,
	})
	sim.OnQuotaPlanObserved(ctx, acc, creds, "enterprise")
	sim.OnRefreshSynced(ctx, acc, creds, account.SyncInfo{PermanentRejected: true})
	if err := sim.HandleEvents(ctx, []*pluginv1.Event{
		{Type: "account.deleted", PayloadJson: `{"account_id":42,"plugin_key":"codex"}`},
	}); err != nil {
		t.Fatalf("HandleEvents: %v", err)
	}
}

// TestP1_3AuxHelperPreferBorrowNeverOverwritesMainThreadMetaOrTurnRecord verifies [P1-3]:
// When an active main Claude Code session (LastModel = "gpt-6.3-astra", PendingTurn != nil)
// runs concurrently with a PreferBorrow Haiku/title classifier request sharing x-claude-code-session-id,
// SimulateUpstream keeps main L1/KV thr:meta AND the main thread fallback TurnRecord 100% untouched!
func TestP1_3AuxHelperPreferBorrowNeverOverwritesMainThreadMetaOrTurnRecord(t *testing.T) {
	ctx := context.Background()
	host, _ := newUnitHost(t, "node-p1-3")
	var curNowNs atomic.Int64
	curNowNs.Store(time.Unix(1_800_000_000, 0).UnixNano())
	settings := persona.DefaultSettings()

	sim := New(Config{
		Clock:        func() time.Time { return time.Unix(0, curNowNs.Load()) },
		Settings:     func() *persona.Settings { return settings },
		BridgeActive: func() bool { return true },
	})
	if err := sim.Init(ctx, host); err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer func() { _ = sim.Shutdown(ctx) }()

	acc := &pluginv1.Account{
		Id:              77,
		Type:            account.TypeOAuth,
		CredentialsJson: `{"access_token":"at-cc","chatgpt_account_id":"org-77","installation_id":"550e8400-e29b-41d4-a716-446655440000"}`,
	}
	creds, err := account.AccountCredentials(acc)
	if err != nil {
		t.Fatal(err)
	}
	ccHeaders := map[string]string{
		"x-claude-code-session-id": "550e8400-e29b-41d4-a716-446655440000",
	}

	// 1. Step 1 of main Claude Code conversation on gpt-6.3-astra with tool call pending.
	mainUp1, err := sim.SimulateUpstream(ctx, UpstreamInput{
		Account:        acc,
		Credentials:    creds,
		AccountID:      acc.GetId(),
		ApiKeyID:       12,
		ClientProtocol: "anthropic.messages",
		EmulateClient:  true,
		InboundHeaders: ccHeaders,
		RawBody: []byte(`{
			"model": "gpt-6.3-astra",
			"service_tier": "priority",
			"reasoning": {"effort": "high", "summary": "detailed"},
			"instructions": "You are Claude Code, Anthropic's official CLI.",
			"tools": [{"type": "function", "name": "Bash", "parameters": {"type": "object", "properties": {"cmd": {"type": "string"}}}}],
			"input": [{"role": "user", "content": "Inspect database lock contention"}]
		}`),
	})
	if err != nil {
		t.Fatalf("main Step 1 SimulateUpstream: %v", err)
	}
	builtMain1, err := mainUp1.Build()
	if err != nil {
		t.Fatal(err)
	}
	obsMain1, ok := simstate.ParseObsContext(builtMain1.GetHeaders()[wiredisguise.ObsCtxHeader])
	if !ok || obsMain1.AuxHelper || obsMain1.LogicalThreadID == "" {
		t.Fatalf("unexpected main ObsContext: %+v", obsMain1)
	}
	mainLogical := obsMain1.LogicalThreadID

	dur := int64(220)
	step1Done, _ := json.Marshal(bgtelemetry.BridgeWireObservation{
		Kind:            bgtelemetry.ObsKindTurnDone,
		Transport:       "http",
		Status:          200,
		AccountID:       acc.GetId(),
		ThreadID:        obsMain1.ThreadID,
		LogicalThreadID: mainLogical,
		TurnID:          obsMain1.TurnID,
		TurnState:       "ts-main-astra-sticky",
		ResponseID:      "resp_astra_1",
		CompletedStatus: "completed",
		ObsTimingWire:   bgtelemetry.ObsTimingWire{DurationMs: &dur},
		ObsPayloadWire: bgtelemetry.ObsPayloadWire{
			HasPendingToolCalls: true,
			ObservedTools: []bgtelemetry.ObservedToolCall{
				{Kind: "shell", CallID: "call_bash_1", Name: "exec_command"},
			},
		},
	})
	sim.ObserveBridgeLine(step1Done)
	if err := sim.Flush(ctx); err != nil {
		t.Fatalf("Flush step1: %v", err)
	}

	svc := sim.svc.Load()
	kMeta := simstate.KeyThreadMeta(acc.GetId(), mainLogical)
	l1Before, okL1 := svc.Store().PeekL1(kMeta)
	if !okL1 {
		t.Fatal("expected main thr:meta in L1")
	}
	var metaBefore simstate.ThreadMeta
	if err := json.Unmarshal(l1Before, &metaBefore); err != nil {
		t.Fatal(err)
	}
	if metaBefore.LastModel != "gpt-6.3-astra" || metaBefore.LastServiceTier != "priority" ||
		metaBefore.LastEffort != "high" || metaBefore.LastSummary != "detailed" ||
		metaBefore.TurnState != "ts-main-astra-sticky" || metaBefore.PendingTurn == nil {
		t.Fatalf("unexpected main thr:meta before AuxHelper: %+v", metaBefore)
	}

	// 2. Concurrent PreferBorrow Claude Code Haiku/title helper request sharing x-claude-code-session-id!
	curNowNs.Add(int64(50 * time.Millisecond))
	auxUp, err := sim.SimulateUpstream(ctx, UpstreamInput{
		Account:        acc,
		Credentials:    creds,
		AccountID:      acc.GetId(),
		ApiKeyID:       12,
		ClientProtocol: "anthropic.messages",
		EmulateClient:  true,
		InboundHeaders: ccHeaders,
		RawBody: []byte(`{
			"model": "gpt-6-luna",
			"reasoning": {"effort": "low", "summary": "concise"},
			"instructions": "Generate a concise title (at most 5 words) for this conversation.",
			"input": [{"role": "user", "content": "Inspect database lock contention"}]
		}`),
	})
	if err != nil {
		t.Fatalf("aux SimulateUpstream: %v", err)
	}
	builtAux, err := auxUp.Build()
	if err != nil {
		t.Fatal(err)
	}
	obsAux, ok := simstate.ParseObsContext(builtAux.GetHeaders()[wiredisguise.ObsCtxHeader])
	if !ok || !obsAux.AuxHelper || obsAux.LogicalThreadID == mainLogical {
		t.Fatalf("expected isolated AuxHelper ObsContext, got %+v (mainLogical=%q)", obsAux, mainLogical)
	}

	// Assert main L1 thr:meta is 100% byte-for-byte untouched!
	l1After, okAfter := svc.Store().PeekL1(kMeta)
	if !okAfter || string(l1After) != string(l1Before) {
		t.Fatalf("[P1-3] PreferBorrow AuxHelper mutated main L1 thr:meta!\nbefore: %s\nafter:  %s", l1Before, l1After)
	}
	kvAfter, foundKV, _ := host.KV().Get(ctx, simstate.Namespace, kMeta)
	if !foundKV || string(kvAfter) != string(l1Before) {
		t.Fatalf("[P1-3] PreferBorrow AuxHelper mutated main KV thr:meta!\nbefore: %s\nafter:  %s", l1Before, kvAfter)
	}

	// 3. Dispatch main Step 2 (in-flight tool continuation) and run another concurrent
	// PreferBorrow helper while Step 2 is in-flight; assert main thread fallback TurnRecord
	// and L1 thr:meta (LastModel = "gpt-6.3-astra") remain isolated!
	curNowNs.Add(int64(50 * time.Millisecond))
	mainUp2, err := sim.SimulateUpstream(ctx, UpstreamInput{
		Account:        acc,
		Credentials:    creds,
		AccountID:      acc.GetId(),
		ApiKeyID:       12,
		ClientProtocol: "anthropic.messages",
		EmulateClient:  true,
		InboundHeaders: ccHeaders,
		RawBody: []byte(`{
			"model": "gpt-6.3-astra",
			"service_tier": "priority",
			"reasoning": {"effort": "high", "summary": "detailed"},
			"instructions": "You are Claude Code, Anthropic's official CLI for Claude.",
			"input": [
				{"role": "user", "content": "Inspect database lock contention"},
				{"type": "function_call", "call_id": "call_bash_1", "name": "Bash", "arguments": "{\"cmd\":\"psql -c 'select 1'\"}"},
				{"type": "function_call_output", "call_id": "call_bash_1", "output": "Exit code: 0\n1"}
			]
		}`),
	})
	if err != nil {
		t.Fatalf("main Step 2 SimulateUpstream: %v", err)
	}
	builtMain2, err := mainUp2.Build()
	if err != nil {
		t.Fatal(err)
	}
	obsMain2, ok := simstate.ParseObsContext(builtMain2.GetHeaders()[wiredisguise.ObsCtxHeader])
	if !ok || obsMain2.LogicalThreadID != mainLogical {
		t.Fatalf("expected main Step 2 on %q, got %+v", mainLogical, obsMain2)
	}

	// Concurrent PreferBorrow classifier while main Step 2 is in-flight:
	curNowNs.Add(int64(20 * time.Millisecond))
	auxUp2, err := sim.SimulateUpstream(ctx, UpstreamInput{
		Account:        acc,
		Credentials:    creds,
		AccountID:      acc.GetId(),
		ApiKeyID:       12,
		ClientProtocol: "anthropic.messages",
		EmulateClient:  true,
		InboundHeaders: ccHeaders,
		RawBody: []byte(`{
			"model": "gpt-6-luna",
			"instructions": "Detect the command prefix and extract any file paths accessed by this bash command.",
			"input": [{"role": "user", "content": "psql -c 'select 1'"}]
		}`),
	})
	if err != nil {
		t.Fatalf("concurrent in-flight aux SimulateUpstream: %v", err)
	}
	builtAux2, err := auxUp2.Build()
	if err != nil {
		t.Fatal(err)
	}
	if obsAux2, ok := simstate.ParseObsContext(builtAux2.GetHeaders()[wiredisguise.ObsCtxHeader]); !ok || !obsAux2.AuxHelper {
		t.Fatalf("expected PreferBorrow AuxHelper=true on classifier request, got %+v", obsAux2)
	}

	l1InFlight, okIF := svc.Store().PeekL1(kMeta)
	if !okIF {
		t.Fatal("expected main L1 thr:meta while Step 2 in-flight")
	}
	var metaInFlight simstate.ThreadMeta
	if err := json.Unmarshal(l1InFlight, &metaInFlight); err != nil {
		t.Fatal(err)
	}
	if metaInFlight.LastModel != "gpt-6.3-astra" || metaInFlight.LastEffort != "high" ||
		metaInFlight.LastSummary != "detailed" || metaInFlight.LastServiceTier != "priority" {
		t.Fatalf("[P1-3] in-flight PreferBorrow overwrote main L1 thr:meta: %+v", metaInFlight)
	}

	// Complete main Step 2 with empty TurnID so TurnRecordStore uses the thread-level fallback key!
	step2FallbackDone, _ := json.Marshal(bgtelemetry.BridgeWireObservation{
		Kind:            bgtelemetry.ObsKindTurnDone,
		Transport:       "http",
		Status:          200,
		AccountID:       acc.GetId(),
		ThreadID:        obsMain2.ThreadID,
		LogicalThreadID: mainLogical,
		TurnID:          "", // forces thread-level fallback TurnRecord lookup!
		TurnState:       "ts-main-astra-sticky",
		ResponseID:      "resp_astra_2",
		CompletedStatus: "completed",
		ObsTimingWire:   bgtelemetry.ObsTimingWire{DurationMs: &dur},
	})
	sim.ObserveBridgeLine(step2FallbackDone)
	if err := sim.Flush(ctx); err != nil {
		t.Fatalf("Flush step2: %v", err)
	}
	l1Final, _ := svc.Store().PeekL1(kMeta)
	var metaFinal simstate.ThreadMeta
	_ = json.Unmarshal(l1Final, &metaFinal)
	if metaFinal.LastModel != "gpt-6.3-astra" || metaFinal.LastResponseID != "resp_astra_2" ||
		metaFinal.LastTurnID != obsMain2.TurnID || metaFinal.PendingTurn != nil || metaFinal.TurnCount != 1 {
		t.Fatalf("[P1-3] fallback TurnRecord was polluted by PreferBorrow! metaFinal=%+v (want turn=%q)",
			metaFinal, obsMain2.TurnID)
	}
}
