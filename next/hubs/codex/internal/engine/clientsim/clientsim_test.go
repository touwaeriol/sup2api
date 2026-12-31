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

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/account"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/bgtelemetry"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/wiredisguise"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/platforms"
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
	settings := persona.DefaultSettings()

	sim := New(Config{
		Clock:    func() time.Time { return fixedNow },
		Settings: func() *persona.Settings { return settings },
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
	creds, err := account.ParseCredentials(acc.GetCredentialsJson())
	if err != nil {
		t.Fatal(err)
	}

	// 1. SimulateUpstream strips foreign PassHeaders via RemoveHeader tombstones and attaches ObsCtx.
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
		t.Fatalf("expected %s: %v", wiredisguise.ObsCtxHeader, built.GetHeaders())
	}

	// 2. Observe Set-Cookie via ObserveBridgeLine and verify DecorateAux + native client turn/image upstream simulation.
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

	nativeTurnBody, err := BuildNativeClientTurnBody("", "", creds.ResolveAgent(sim.settings()).UserAgent, false)
	if err != nil {
		t.Fatalf("BuildNativeClientTurnBody: %v", err)
	}
	nativeUp, err := sim.SimulateUpstream(ctx, UpstreamInput{
		Account:        acc,
		Credentials:    creds,
		AccountID:      acc.GetId(),
		ClientProtocol: wiredisguise.ProtocolResponses,
		RawBody:        nativeTurnBody,
	})
	if err != nil {
		t.Fatalf("SimulateUpstream native turn: %v", err)
	}
	builtNative, err := nativeUp.Build()
	if err != nil {
		t.Fatalf("builtNative: %v", err)
	}
	if !strings.Contains(builtNative.GetHeaders()[wiredisguise.CookieHeader], "__cf_bm=sim_cookie") ||
		!gjson.Get(builtNative.GetHeaders()["x-codex-turn-metadata"], "analytics_enabled").Bool() {
		t.Fatalf("native turn headers/analytics_enabled mismatch: %v", builtNative.GetHeaders())
	}
	if !strings.Contains(gjson.GetBytes(builtNative.GetBody(), "input.0.content.0.text").Str, "<environment_context>\n  <cwd>/home/user</cwd>\n  <shell>bash</shell>\n</environment_context>") ||
		gjson.GetBytes(builtNative.GetBody(), "input.1.content.0.text").Str != DefaultNativeTestPrompt {
		t.Fatalf("native turn missing Linux environment_context before prompt: %s", builtNative.GetBody())
	}
	macNativeBody, err := BuildNativeClientTurnBody("", "", persona.FormatDesktopUserAgent("Mac OS 15.7.1", "arm64", "unknown"), false)
	macEnvText := gjson.GetBytes(macNativeBody, "input.0.content.0.text").Str
	if err != nil || !strings.Contains(macEnvText, "<cwd>/Users/user</cwd>") || !strings.Contains(macEnvText, "<shell>zsh</shell>") {
		t.Fatalf("MacOS Desktop native turn missing macOS environment_context: %s err=%v", macNativeBody, err)
	}

	// Unpersisted AccountID == 0 native SimulateUpstream must succeed cleanly and start 0 telemetry keys or workers.
	zeroUp, err := sim.SimulateUpstream(ctx, UpstreamInput{
		Account:        &pluginv1.Account{Id: 0, Type: account.TypeOAuth},
		Credentials:    creds,
		AccountID:      0,
		ClientProtocol: wiredisguise.ProtocolResponses,
		RawBody:        nativeTurnBody,
	})
	if err != nil {
		t.Fatalf("SimulateUpstream AccountID=0 failed: %v", err)
	}
	builtZero, err := zeroUp.Build()
	if err != nil || !strings.Contains(gjson.GetBytes(builtZero.GetBody(), "input.0.content.0.text").Str, "<environment_context>") {
		t.Fatalf("SimulateUpstream AccountID=0 build failed: body=%s err=%v", builtZero.GetBody(), err)
	}

	// Bare IsProbe request gets macOS <environment_context>, analytics_enabled following settings, and uses the dedicated reusable ProbeThreadID isolated from user SessionSlot!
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
	devAndUserProbe := injectDefaultEnvContextIfBareProbe(
		[]byte(`{"model":"gpt-6-sol","input":[{"role":"developer","content":"Be brief"},{"role":"user","content":"Ping"}]}`),
		persona.FormatDesktopUserAgent("Mac OS 15.7.1", "arm64", "unknown"),
	)
	if gjson.GetBytes(devAndUserProbe, "input.#").Int() != 3 ||
		!strings.Contains(gjson.GetBytes(devAndUserProbe, "input.1.content.0.text").Str, "<cwd>/Users/user</cwd>") ||
		gjson.GetBytes(devAndUserProbe, "input.2.content").Str != "Ping" {
		t.Fatalf("multi-item probe failed to splice environment_context before user prompt: %s", devAndUserProbe)
	}
	probeThr1 := builtProbe.GetHeaders()["thread-id"]
	if probeThr1 == "" || gjson.Get(builtProbe.GetHeaders()["x-codex-turn-metadata"], "root_turn_id").Str != gjson.Get(builtProbe.GetHeaders()["x-codex-turn-metadata"], "turn_id").Str {
		t.Fatalf("expected IsProbe on active account 42 to use clean root ProbeThreadID isolated from user SessionSlot: %s", builtProbe.GetHeaders()["x-codex-turn-metadata"])
	}

	nativeImgBody, err := BuildNativeClientImageBody("gpt-image-2", "")
	if err != nil {
		t.Fatalf("BuildNativeClientImageBody: %v", err)
	}
	imgUp, err := sim.SimulateImagesUpstream(ctx, UpstreamInput{
		Request: &pluginv1.ExecuteRequest{
			Meta: &pluginv1.RequestMeta{Endpoint: "/v1/images/generations"},
			Body: nativeImgBody,
		},
		Account:     acc,
		Credentials: creds,
		AccountID:   acc.GetId(),
	})
	if err != nil {
		t.Fatalf("SimulateImagesUpstream native image: %v", err)
	}
	builtImg, err := imgUp.Build()
	if err != nil || !strings.HasSuffix(builtImg.GetUrl(), "/backend-api/codex/images/generations") ||
		gjson.GetBytes(builtImg.GetBody(), "model").Str != "gpt-image-2" ||
		gjson.GetBytes(builtImg.GetBody(), "prompt").Str != DefaultNativeImageTestPrompt {
		t.Fatalf("SimulateImagesUpstream native image mismatch: built=%v err=%v", builtImg, err)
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
		Clock:    func() time.Time { return time.Unix(0, curNowNs.Load()) },
		Settings: func() *persona.Settings { return settings },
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
	creds, err := account.ParseCredentials(acc.GetCredentialsJson())
	if err != nil {
		t.Fatal(err)
	}
	ccHeaders := map[string]string{
		"x-claude-code-session-id": "550e8400-e29b-41d4-a716-446655440000",
	}
	auxTitleHeaders := map[string]string{
		"x-claude-code-session-id":    "550e8400-e29b-41d4-a716-446655440000",
		"x-claude-code-request-class": "title",
	}
	auxHelperHeaders := map[string]string{
		"x-claude-code-session-id":    "550e8400-e29b-41d4-a716-446655440000",
		"x-claude-code-request-class": "helper",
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
			"instructions": "You are Claude Code, Anthropic's official CLI for Claude.",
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

	// 2. Concurrent PreferBorrow Claude Code Haiku/title helper request sharing x-claude-code-session-id,
	//    plus two concurrent sub-tasks sharing x-claude-code-session-id with distinct first-turn anchors!
	curNowNs.Add(int64(50 * time.Millisecond))
	subTask1, err := sim.SimulateUpstream(ctx, UpstreamInput{
		Account:        acc,
		Credentials:    creds,
		AccountID:      acc.GetId(),
		ApiKeyID:       12,
		ClientProtocol: "anthropic.messages",
		EmulateClient:  true,
		InboundHeaders: ccHeaders,
		RawBody: []byte(`{
			"model": "gpt-6.3-astra",
			"instructions": "任务子代理 A（纯中文提示词，无任何特殊头）",
			"input": [{"role": "user", "content": "检索 pg_locks 表定义"}]
		}`),
	})
	if err != nil {
		t.Fatalf("subTask1 SimulateUpstream: %v", err)
	}
	subTask2, err := sim.SimulateUpstream(ctx, UpstreamInput{
		Account:        acc,
		Credentials:    creds,
		AccountID:      acc.GetId(),
		ApiKeyID:       12,
		ClientProtocol: "anthropic.messages",
		EmulateClient:  true,
		InboundHeaders: ccHeaders,
		RawBody: []byte(`{
			"model": "gpt-6.3-astra",
			"instructions": "任务子代理 B（纯中文提示词，无任何特殊头）",
			"input": [{"role": "user", "content": "检索连接池配置"}]
		}`),
	})
	if err != nil {
		t.Fatalf("subTask2 SimulateUpstream: %v", err)
	}
	builtSub1, _ := subTask1.Build()
	builtSub2, _ := subTask2.Build()
	subThr1 := builtSub1.GetHeaders()["thread-id"]
	subThr2 := builtSub2.GetHeaders()["thread-id"]
	if subThr1 == "" || subThr2 == "" || subThr1 == subThr2 || subThr1 == obsMain1.ThreadID || subThr2 == obsMain1.ThreadID {
		t.Fatalf("concurrent sub-tasks collided on thread-id: main=%s sub1=%s sub2=%s", obsMain1.ThreadID, subThr1, subThr2)
	}
	for _, hdrs := range []map[string]string{builtSub1.GetHeaders(), builtSub2.GetHeaders()} {
		if hdrs["x-openai-subagent"] != "" || hdrs["x-codex-parent-thread-id"] != "" {
			t.Fatalf("sub-task leaked fake collab_spawn/parent headers: %v", hdrs)
		}
		if gotTS := gjson.Parse(hdrs["x-codex-turn-metadata"]).Get("thread_source").Str; gotTS != "user" {
			t.Fatalf("sub-task thread_source = %q, want user", gotTS)
		}
	}

	auxUp, err := sim.SimulateUpstream(ctx, UpstreamInput{
		Account:        acc,
		Credentials:    creds,
		AccountID:      acc.GetId(),
		ApiKeyID:       12,
		ClientProtocol: "anthropic.messages",
		EmulateClient:  true,
		InboundHeaders: auxTitleHeaders,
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
		InboundHeaders: auxHelperHeaders,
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

func Test0180ImagesExtensionHeadersBodyDefaultsStreamHeaderAndRealIPInvalidation(t *testing.T) {
	ctx := context.Background()
	host, _ := newUnitHost(t, "node-img")
	fixedNow := time.Unix(1_800_100_000, 0)
	settings := persona.DefaultSettings()

	sim := New(Config{
		Clock:    func() time.Time { return fixedNow },
		Settings: func() *persona.Settings { return settings },
	})
	if err := sim.Init(ctx, host); err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer func() { _ = sim.Shutdown(ctx) }()

	// 1. [P0-3] proxy.real_ip update must invalidate cached auth/proxy state.
	if !accountUpdateInvalidatesAuth([]string{"proxy.real_ip"}) {
		t.Fatal("proxy.real_ip update must invalidate cached account auth/proxy state")
	}

	// 2. [P1-6] ShapeCodexImageBody defaults background=opaque, quality=auto, size=auto and preserves explicit size=auto.
	shapedGen, modGen, _, err := ShapeCodexImageBody([]byte(`{"prompt":"draw a cat","size":"auto"}`), false, "")
	if err != nil {
		t.Fatalf("ShapeCodexImageBody: %v", err)
	}
	gGen := gjson.ParseBytes(shapedGen)
	if modGen != DefaultImageModel || gGen.Get("background").Str != "opaque" ||
		gGen.Get("quality").Str != "auto" || gGen.Get("size").Str != "auto" {
		t.Fatalf("ShapeCodexImageBody defaults mismatch: %s", shapedGen)
	}

	acc := &pluginv1.Account{
		Id:              55,
		Type:            account.TypeOAuth,
		CredentialsJson: `{"access_token":"at-img-55","chatgpt_account_id":"org-55","installation_id":"550e8400-e29b-41d4-a716-446655440055"}`,
	}
	creds, err := account.ParseCredentials(acc.GetCredentialsJson())
	if err != nil {
		t.Fatal(err)
	}
	nativeImg55, _ := BuildNativeClientImageBody("gpt-image-2", "")
	imgUp55, err := sim.SimulateImagesUpstream(ctx, UpstreamInput{
		Request: &pluginv1.ExecuteRequest{
			Meta: &pluginv1.RequestMeta{Endpoint: "/v1/images/generations"},
			Body: nativeImg55,
		},
		Account:     acc,
		Credentials: creds,
		AccountID:   acc.GetId(),
	})
	if err != nil {
		t.Fatalf("SimulateImagesUpstream background check: %v", err)
	}
	builtImg55, err := imgUp55.Build()
	if err != nil || gjson.GetBytes(builtImg55.GetBody(), "background").Str != "opaque" {
		t.Fatalf("SimulateImagesUpstream must include background=opaque: body=%s err=%v", builtImg55.GetBody(), err)
	}

	if v, ok := builtImg55.GetHeaders()[wiredisguise.ImageStreamHeader]; ok {
		t.Fatalf("non-stream image request must not carry %s, got %q", wiredisguise.ImageStreamHeader, v)
	}

	// 3. [P1-5, P2-6] SimulateImagesUpstream injects x-sub2api-codex-image-stream only for stream requests,
	//    and emits extension-form x-codex-turn-metadata with codex_version and turn_id == x-codex-image-turn-id.
	upGenStream, err := sim.SimulateImagesUpstream(ctx, UpstreamInput{
		Request: &pluginv1.ExecuteRequest{
			Meta: &pluginv1.RequestMeta{Endpoint: "/v1/images/generations", Stream: true},
			Body: []byte(`{"prompt":"mountain sunrise"}`),
		},
		Account:     acc,
		Credentials: creds,
		AccountID:   acc.GetId(),
	})
	if err != nil {
		t.Fatalf("SimulateImagesUpstream stream+bridge: %v", err)
	}
	builtGen, err := upGenStream.Build()
	if err != nil {
		t.Fatal(err)
	}
	if builtGen.GetHeaders()[wiredisguise.ImageStreamHeader] != "image_generation.completed" {
		t.Fatalf("expected %s=image_generation.completed for a stream request, got %v",
			wiredisguise.ImageStreamHeader, builtGen.GetHeaders())
	}
	imgTM := gjson.Parse(builtGen.GetHeaders()["x-codex-turn-metadata"])
	if imgTM.Get("codex_version").Str != "0.180.0" ||
		imgTM.Get("turn_id").Str != builtGen.GetHeaders()[wiredisguise.ImageTurnIDHeader] ||
		imgTM.Get("installation_id").Exists() || imgTM.Get("window_id").Exists() ||
		imgTM.Get("request_kind").Exists() || imgTM.Get("root_turn_id").Exists() {
		t.Fatalf("extension x-codex-turn-metadata mismatch: %s", imgTM.Raw)
	}

	upEditStream, err := sim.SimulateImagesUpstream(ctx, UpstreamInput{
		Request: &pluginv1.ExecuteRequest{
			Meta: &pluginv1.RequestMeta{UpstreamEndpoint: platforms.EndpointImagesEdits, Stream: true},
			Body: []byte(`{"prompt":"add snow","images":[{"image_url":"data:image/png;base64,iVBORw0KGgo="}]}`),
		},
		Account:     acc,
		Credentials: creds,
		AccountID:   acc.GetId(),
	})
	if err != nil {
		t.Fatalf("SimulateImagesUpstream edit stream+bridge: %v", err)
	}
	builtEdit, _ := upEditStream.Build()
	if builtEdit.GetHeaders()[wiredisguise.ImageStreamHeader] != "image_edit.completed" {
		t.Fatalf("expected image_edit.completed header on edit stream, got %v", builtEdit.GetHeaders())
	}

	// 4. [P0-2] Unpersisted AccountID == 0 with empty InstallationID mints random UUIDv4 instead of AccountInstallationID(0).
	noInstCreds := creds
	noInstCreds.InstallationID = ""
	zeroBody, _ := BuildNativeClientTurnBody("", "", "", false)
	upZero1, err := sim.SimulateUpstream(ctx, UpstreamInput{
		Account:        &pluginv1.Account{Id: 0, Type: account.TypeOAuth},
		Credentials:    noInstCreds,
		AccountID:      0,
		ClientProtocol: wiredisguise.ProtocolResponses,
		RawBody:        zeroBody,
	})
	if err != nil {
		t.Fatal(err)
	}
	upZero2, err := sim.SimulateUpstream(ctx, UpstreamInput{
		Account:        &pluginv1.Account{Id: 0, Type: account.TypeOAuth},
		Credentials:    noInstCreds,
		AccountID:      0,
		ClientProtocol: wiredisguise.ProtocolResponses,
		RawBody:        zeroBody,
	})
	if err != nil {
		t.Fatal(err)
	}
	rZero1, _ := upZero1.Build()
	rZero2, _ := upZero2.Build()
	inst1 := gjson.Get(rZero1.GetHeaders()["x-codex-turn-metadata"], "installation_id").Str
	inst2 := gjson.Get(rZero2.GetHeaders()["x-codex-turn-metadata"], "installation_id").Str
	if !codexprim.IsUUIDv4(inst1) || !codexprim.IsUUIDv4(inst2) || inst1 == inst2 ||
		inst1 == codexprim.AccountInstallationID(0) || inst1 == codexprim.LegacyDeterministicInstallationID(0) {
		t.Fatalf("AccountID=0 empty InstallationID must mint fresh random UUIDv4s: inst1=%q inst2=%q", inst1, inst2)
	}
}

func TestBuildNativeClientTurnAndImageBodies(t *testing.T) {
	wsBody, err := BuildNativeClientTurnBody("", "", "codex_cli_rs/0.180.0 (Windows 10.0.22631; x86_64) WindowsTerminal", true)
	if err != nil {
		t.Fatalf("BuildNativeClientTurnBody ws: %v", err)
	}
	wsDoc := gjson.ParseBytes(wsBody)
	if wsDoc.Get("type").Str != "response.create" ||
		wsDoc.Get("model").Str != DefaultNativeTestModel ||
		wsDoc.Get("stream").Exists() ||
		!strings.Contains(wsDoc.Get("input.0.content.0.text").Str, "<shell>powershell</shell>") ||
		wsDoc.Get("input.1.content.0.text").Str != DefaultNativeTestPrompt {
		t.Fatalf("unexpected WS native turn body: %s", wsBody)
	}

	httpBody, err := BuildNativeClientTurnBody("gpt-5.4-codex", "Say pong.", "codex_cli_rs/0.180.0 (Ubuntu 24.4.0; x86_64) xterm-256color", false)
	if err != nil {
		t.Fatalf("BuildNativeClientTurnBody http: %v", err)
	}
	httpDoc := gjson.ParseBytes(httpBody)
	if httpDoc.Get("type").Exists() ||
		httpDoc.Get("model").Str != "gpt-5.4-codex" ||
		!httpDoc.Get("stream").Bool() ||
		!strings.Contains(httpDoc.Get("input.0.content.0.text").Str, "<shell>bash</shell>") ||
		httpDoc.Get("input.1.content.0.text").Str != "Say pong." {
		t.Fatalf("unexpected HTTP native turn body: %s", httpBody)
	}

	imgBody, err := BuildNativeClientImageBody("", "")
	if err != nil {
		t.Fatalf("BuildNativeClientImageBody: %v", err)
	}
	imgDoc := gjson.ParseBytes(imgBody)
	if imgDoc.Get("model").Str != DefaultImageModel ||
		imgDoc.Get("prompt").Str != DefaultNativeImageTestPrompt ||
		imgDoc.Get("n").Int() != 1 ||
		imgDoc.Get("size").Str != "1024x1024" ||
		imgDoc.Get("quality").Str != "low" {
		t.Fatalf("unexpected native image body: %s", imgBody)
	}
}
