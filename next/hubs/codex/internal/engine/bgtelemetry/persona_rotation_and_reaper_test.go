package bgtelemetry

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
)

func TestLegacyEmptyUAMacDesktopUpgradePrePurgesCookiesAndSlotsWhilePreservingEnc(t *testing.T) {
	ch := newClusterHarness(t)
	hostA := ch.newNodeHost(t, "node-a")
	hostB := ch.newNodeHost(t, "node-b")

	svcOld := New(Config{Host: hostA, Clock: ch.clock, NodeID: "node-a"})
	svcPeer := New(Config{Host: hostB, Clock: ch.clock, NodeID: "node-b"})
	ch.subscribe(svcOld.BroadcastHandler())
	ch.subscribe(svcPeer.BroadcastHandler())

	ctx := context.Background()
	const (
		acctID = int64(7)
		instID = "39393939-3939-4393-8393-393939393939"
	)
	tok := makeJWT(1700000500, 1900000500)

	// 1. Legacy state before upgrade: empty-UA account was running MacOS Desktop, with cached Mac __cf_bm cookie,
	//    pooled Mac thread_id slot, thr:meta, thr:rs, resp: lineage, and cli:enc encrypted reasoning ring.
	macUA := persona.FormatDesktopUserAgent("Mac OS 15.7.1", "arm64", "unknown")
	macAuth := TurnAuthInput{
		AccountType: "oauth", AccessToken: tok, ChatGPTAccountID: "org_39",
		InstallationID: instID, PlanType: "plus",
		UserAgent: macUA, Originator: persona.DesktopOriginator,
	}
	const targetURL = "https://chatgpt.com/backend-api/codex/responses"
	prepMac, err := svcOld.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: acctID, LogicalThreadID: "conv-legacy-mac",
			SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
			TurnID:          simstate.MintUUIDv7WithMinTs(ch.now.UnixMilli()),
			SessionPoolSize: 4, TurnPoolSize: 5,
			PrepareTurnContext: simstate.PrepareTurnContext{
				TelemetryEnabled: true,
				Model:            "gpt-5.4-codex",
				TargetURL:        targetURL,
			},
		},
		TurnAuthInput: macAuth,
	})
	if err != nil {
		t.Fatalf("legacy Mac PrepareRequest: %v", err)
	}
	oldMacThreadID := prepMac.PoolDecision.ThreadID

	svcOld.State().ApplyCookieUpdatesForURL(ctx, acctID, "direct", targetURL, []string{
		"__cf_bm=mac_desktop_cookie_v1; Path=/; Domain=.chatgpt.com; HttpOnly; Secure",
	}, ch.clock())

	const (
		knownFernet = "gAAAAABm1111111111111111111111111111111111111111111111111111111111111111"
		knownRSID   = "rs_0a11223344556677016b29c38d9b30dc9376f5406d1f4caff4"
	)
	knownEncHash := codexprim.ShortSHA256Hex(knownFernet, 16)
	rsItem := simstate.ReasoningObservedItem{
		AnchorKind: simstate.ReasoningAnchorCallDirect,
		Anchor:     "call_mac_01",
		ItemID:     knownRSID,
		RawJSON:    fmt.Sprintf(`{"type":"reasoning","id":%q,"encrypted_content":%q,"summary":[]}`, knownRSID, knownFernet),
	}
	svcOld.State().RecordAccountEncHashes(ctx, acctID, []simstate.ReasoningObservedItem{rsItem}, ch.now.UnixMilli())
	svcOld.State().MergeReasoningItems(ctx, acctID, "conv-legacy-mac", []simstate.ReasoningObservedItem{rsItem}, ch.now.UnixMilli())
	svcOld.State().PersistResponseLineage(ctx, acctID, "resp_mac_old", simstate.ResponseLineage{
		ThreadID: oldMacThreadID, SessionID: oldMacThreadID, LogicalThreadID: "conv-legacy-mac", TurnID: prepMac.PoolDecision.TurnID,
	})
	_ = svcOld.WaitAsync(ctx)
	_ = svcOld.Shutdown(ctx)

	// 2. Restart hub after upgrade: empty-UA account now resolves via ResolveAgentForInstallation to Linux CLI.
	linuxAgent := persona.ResolveAgentForInstallation("", "", false, "", "", instID)
	if linuxAgent.Originator != persona.TUIOriginator || !strings.HasPrefix(linuxAgent.UserAgent, "codex-tui/") {
		t.Fatalf("expected upgraded empty-UA account to resolve to Linux CLI, got %+v", linuxAgent)
	}

	svcNew := New(Config{Host: hostA, Clock: ch.clock, NodeID: "node-a-upgraded"})
	ch.subscribe(svcNew.BroadcastHandler())
	defer func() {
		_ = svcNew.Shutdown(ctx)
		_ = svcPeer.Shutdown(ctx)
	}()

	ch.advance(2 * time.Second)
	linuxAuth := TurnAuthInput{
		AccountType: "oauth", AccessToken: tok, ChatGPTAccountID: "org_39",
		InstallationID: instID, PlanType: "plus",
		UserAgent: linuxAgent.UserAgent, Originator: linuxAgent.Originator,
	}
	prepLinux, err := svcNew.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: acctID, LogicalThreadID: "conv-legacy-mac",
			SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
			TurnID:          simstate.MintUUIDv7WithMinTs(ch.now.UnixMilli()),
			SessionPoolSize: 4, TurnPoolSize: 5,
			PrepareTurnContext: simstate.PrepareTurnContext{
				TelemetryEnabled:          true,
				Model:                     "gpt-5.4-codex",
				TargetURL:                 targetURL,
				PresentReasoningEncHashes: []string{knownEncHash},
			},
		},
		TurnAuthInput: linuxAuth,
	})
	if err != nil {
		t.Fatalf("upgraded Linux PrepareRequest: %v", err)
	}

	// Old Mac __cf_bm cookie MUST be purged BEFORE the first Linux CLI outbound turn is built!
	if strings.Contains(prepLinux.CookieHeader, "mac_desktop_cookie_v1") {
		t.Fatalf("first upgraded Linux CLI request leaked stale Mac __cf_bm cookie: %q", prepLinux.CookieHeader)
	}
	// Old Mac thread_id slot MUST NOT be reused across OS upgrade!
	if prepLinux.PoolDecision.ThreadID == "" || prepLinux.PoolDecision.ThreadID == oldMacThreadID {
		t.Fatalf("expected fresh Linux CLI thread_id distinct from old Mac thread_id %s, got %s",
			oldMacThreadID, prepLinux.PoolDecision.ThreadID)
	}
	// Old resp: and thr:rs keys must be purged from KV, while newly allocated Linux thr:meta and TurnRecord stay intact!
	if _, foundResp, _ := hostA.KV().Get(ctx, simstate.Namespace, simstate.KeyResponseLineage(acctID, "resp_mac_old")); foundResp {
		t.Fatal("expected old Mac ResponseLineage purged on persona upgrade")
	}
	if _, foundRS, _ := hostA.KV().Get(ctx, simstate.Namespace, simstate.KeyReasoningCache(acctID, "conv-legacy-mac")); foundRS {
		t.Fatal("expected old Mac per-thread ReasoningCache purged on persona upgrade")
	}
	if _, foundNewMeta, _ := hostA.KV().Get(ctx, simstate.Namespace, simstate.KeyThreadMeta(acctID, "conv-legacy-mac")); !foundNewMeta {
		t.Fatal("newly allocated Linux CLI thr:meta was mistakenly wiped after PrepareTurnState")
	}
	if svcNew.ActiveTurnRecordCount() != 1 {
		t.Fatalf("newly dispatched Linux CLI TurnRecord was wiped, count = %d, want 1", svcNew.ActiveTurnRecordCount())
	}
	// Account-level cli:enc:<acct> encrypted reasoning ring MUST be preserved and resolve knownEncHash -> knownRSID!
	if _, foundEnc, _ := hostA.KV().Get(ctx, simstate.Namespace, simstate.KeyAccountEncRing(acctID)); !foundEnc {
		t.Fatal("expected cli:enc:<acct> preserved in KV across persona upgrade")
	}
	if prepLinux.ReasoningIDsByEncHash[knownEncHash] != knownRSID {
		t.Fatalf("expected cli:enc:<acct> to resolve knownEncHash=%s -> %s after persona upgrade, got %+v",
			knownEncHash, knownRSID, prepLinux.ReasoningIDsByEncHash)
	}

	// Verify ClientState rotated PersonaHash to Linux CLI and background owner re-ran cold-boot accounts/check with Linux CLI UA.
	_ = svcNew.WaitAsync(ctx)
	rawSt, foundSt, _ := hostA.KV().Get(ctx, simstate.Namespace, simstate.KeyClientState(acctID))
	if !foundSt {
		t.Fatal("missing ClientState after upgrade")
	}
	var stAfter ClientState
	if err := json.Unmarshal(rawSt, &stAfter); err != nil {
		t.Fatal(err)
	}
	wantLinuxPer := resolveTelemetryPersona(linuxAgent.UserAgent, linuxAgent.Originator, svcNew.officialVersion, false)
	if stAfter.PersonaHash != personaTelemetryHash(wantLinuxPer) {
		t.Fatalf("PersonaHash = %q, want %q", stAfter.PersonaHash, personaTelemetryHash(wantLinuxPer))
	}
	ch.mu.Lock()
	sawLinuxBootCheck := false
	sawLinuxModels := false
	for _, r := range ch.reqs {
		if r.AccountID != acctID {
			continue
		}
		if strings.Contains(r.URL, "/wham/accounts/check") && r.Headers["user-agent"] == wantLinuxPer.WhamUserAgent {
			sawLinuxBootCheck = true
		}
		if strings.Contains(r.URL, "/codex/models") && r.Headers["user-agent"] == wantLinuxPer.UserAgent {
			sawLinuxModels = true
		}
	}
	ch.mu.Unlock()
	if !sawLinuxBootCheck || !sawLinuxModels {
		t.Fatalf("expected cold-boot /wham/accounts/check (%q -> %v) and /codex/models (%q -> %v) with rotated Linux CLI persona",
			wantLinuxPer.WhamUserAgent, sawLinuxBootCheck, wantLinuxPer.UserAgent, sawLinuxModels)
	}

	// 3. Direct HandlePersonaRotation also purges cookies/sessions while preserving cli:enc:<acct>.
	svcNew.State().ApplyCookieUpdatesForURL(ctx, acctID, "direct", targetURL, []string{
		"__cf_bm=linux_cookie_v2; Path=/; Domain=.chatgpt.com; HttpOnly; Secure",
	}, ch.clock())
	macPer := resolveTelemetryPersona(macUA, persona.DesktopOriginator, svcNew.officialVersion, false)
	svcNew.auth.HandlePersonaRotation(ctx, acctID, wantLinuxPer, macPer, nil)
	if gotCookie := svcNew.State().LoadCookieJar(ctx, acctID, "direct").HeaderValueForURL(targetURL, ch.clock()); strings.Contains(gotCookie, "linux_cookie_v2") {
		t.Fatalf("HandlePersonaRotation failed to purge old cookies: %q", gotCookie)
	}
	if _, foundEnc, _ := hostA.KV().Get(ctx, simstate.Namespace, simstate.KeyAccountEncRing(acctID)); !foundEnc {
		t.Fatal("HandlePersonaRotation lost cli:enc:<acct> in KV")
	}
	if svcNew.State().ReasoningIDMapL1(acctID, "after-rotate")[knownEncHash] != knownRSID {
		t.Fatalf("HandlePersonaRotation lost hotEnc/cli:enc resolution")
	}
}

func TestPendingReaperSkipsLongInFlightStreamingTurnAndReapsOrphanedIdleTurn(t *testing.T) {
	ch := newClusterHarness(t)
	host := ch.newNodeHost(t, "node-reaper")
	svc := New(Config{Host: host, Clock: ch.clock, NodeID: "node-reaper"})
	ctx := context.Background()
	defer func() { _ = svc.Shutdown(ctx) }()

	const acctID int64 = 8
	tok := makeJWT(1700000500, 1900000500)
	authIn := TurnAuthInput{
		AccountType: "oauth", AccessToken: tok, ChatGPTAccountID: "org_99",
		InstallationID: "99999999-9999-4999-8999-999999999999", PlanType: "plus",
		UserAgent: persona.DefaultUserAgent, Originator: persona.DefaultOriginator,
	}

	// Start two multi-step turns at t0:
	// - conv-inflight: Step 1 returns a tool call, then Step 2 starts and streams in-flight for 18 minutes (>15m).
	// - conv-orphan:   Step 1 returns a tool call, and no Step 2 ever arrives.
	startStep1 := func(logical string) PrepareOutput {
		out, err := svc.PrepareRequest(ctx, PrepareInput{
			PrepareInput: simstate.PrepareInput{
				AccountID: acctID, LogicalThreadID: logical, ExplicitSessionAnchor: true,
				SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
				TurnID:          simstate.MintUUIDv7WithMinTs(ch.now.UnixMilli()),
				SessionPoolSize: 4, TurnPoolSize: 5,
				PrepareTurnContext: simstate.PrepareTurnContext{
					TelemetryEnabled: true,
					Model:            "gpt-5.4-codex",
				},
			},
			TurnAuthInput: authIn,
		})
		if err != nil {
			t.Fatalf("PrepareRequest(%s): %v", logical, err)
		}
		dur := int64(150)
		line, _ := json.Marshal(BridgeWireObservation{
			Kind:            ObsKindTurnDone,
			Transport:       "http",
			Status:          http.StatusOK,
			AccountID:       acctID,
			ThreadID:        out.PoolDecision.ThreadID,
			LogicalThreadID: logical,
			TurnID:          out.PoolDecision.TurnID,
			RequestKind:     "turn",
			ResponseID:      "resp_step1_" + logical,
			CompletedStatus: "completed",
			ObsTimingWire:   ObsTimingWire{DurationMs: &dur},
			ObsPayloadWire: ObsPayloadWire{
				HasPendingToolCalls: true,
				Tools:               &simstate.ToolsObservation{Total: 1, ShellCommand: 1},
				ObservedTools:       []ObservedToolCall{{Kind: "shell", CallID: "call_" + logical, Name: "exec_command"}},
				Usage:               &simstate.UsageObservation{InputTokens: 100, OutputTokens: 20, TotalTokens: 120},
			},
		})
		svc.OnStdoutLine(line)
		return out
	}

	prepInFlight1 := startStep1("conv-inflight")
	ch.advance(10 * time.Millisecond)
	prepOrphan1 := startStep1("conv-orphan")
	if err := svc.WaitAsync(ctx); err != nil {
		t.Fatalf("WaitAsync step 1: %v", err)
	}

	// Dispatch Step 2 on conv-inflight at t0 + 2s and keep it actively streaming (no ObsKindTurnDone yet).
	ch.advance(2 * time.Second)
	prepInFlight2, err := svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: acctID, LogicalThreadID: "conv-inflight", ExplicitSessionAnchor: true,
			SynthesizedThreadUUID: true, SynthesizedTurnUUID: true,
			IsToolContinuation: true,
			TurnID:             simstate.MintUUIDv7WithMinTs(ch.now.UnixMilli()),
			SessionPoolSize:    4, TurnPoolSize: 5,
			PrepareTurnContext: simstate.PrepareTurnContext{
				TelemetryEnabled: true,
				Model:            "gpt-5.4-codex",
				HasHistory:       true,
				ToolOutputs:      []codexprim.ObservedToolOutput{{CallID: "call_conv-inflight", ByteLen: 12}},
			},
		},
		TurnAuthInput: authIn,
	})
	if err != nil {
		t.Fatalf("conv-inflight Step 2 PrepareRequest: %v", err)
	}
	if prepInFlight2.PoolDecision.TurnID != prepInFlight1.PoolDecision.TurnID {
		t.Fatalf("Step 2 TurnID = %s, want restored %s", prepInFlight2.PoolDecision.TurnID, prepInFlight1.PoolDecision.TurnID)
	}

	// Advance 18 minutes (>15m pendingTurnTimeoutMs and >10m old ActiveTurnRecordTTLMs),
	// run micro-batch SweepExpired, and run active-account pending reaper (checkMetaUpdated=false).
	ch.advance(18 * time.Minute)
	nowMs := ch.now.UnixMilli()
	svc.turns.SweepExpired(nowMs)

	per := resolveTelemetryPersona(authIn.UserAgent, authIn.Originator, svc.officialVersion, false)
	authSnap := newAccountAuthSnapshot(tok, authIn.ChatGPTAccountID, authIn.InstallationID, "", "direct", false, per)
	w := &accountWorker{accountID: acctID}
	svc.owners.maybeReapExpiredPendingTurns(ctx, w, authSnap, per, nowMs)
	if err := svc.WaitAsync(ctx); err != nil {
		t.Fatalf("WaitAsync after reaper: %v", err)
	}

	// 1. Orphaned conv-orphan MUST be reaped and emitted as "interrupted".
	rawOrphanMeta, foundOrphan, _ := host.KV().Get(ctx, simstate.Namespace, simstate.KeyThreadMeta(acctID, "conv-orphan"))
	if !foundOrphan {
		t.Fatal("missing conv-orphan ThreadMeta")
	}
	var orphanMeta simstate.ThreadMeta
	_ = json.Unmarshal(rawOrphanMeta, &orphanMeta)
	if orphanMeta.PendingTurn != nil {
		t.Fatalf("expected orphaned PendingTurn to be reaped, still present: %+v", orphanMeta.PendingTurn)
	}

	// 2. Actively streaming conv-inflight MUST NOT be reaped!
	rawIFMeta, foundIF, _ := host.KV().Get(ctx, simstate.Namespace, simstate.KeyThreadMeta(acctID, "conv-inflight"))
	if !foundIF {
		t.Fatal("missing conv-inflight ThreadMeta")
	}
	var inFlightMeta simstate.ThreadMeta
	_ = json.Unmarshal(rawIFMeta, &inFlightMeta)
	if inFlightMeta.PendingTurn == nil || inFlightMeta.PendingTurn.TurnID != prepInFlight1.PoolDecision.TurnID {
		t.Fatalf("in-flight >15m streaming PendingTurn was mistakenly reaped: %+v", inFlightMeta.PendingTurn)
	}

	// Now finish Step 2 of conv-inflight at t0 + 19m and assert it emits a single "completed" terminal event!
	ch.advance(1 * time.Minute)
	longDur := int64(19 * 60 * 1000)
	doneInFlight, _ := json.Marshal(BridgeWireObservation{
		Kind:            ObsKindTurnDone,
		Transport:       "http",
		Status:          http.StatusOK,
		AccountID:       acctID,
		ThreadID:        prepInFlight2.PoolDecision.ThreadID,
		LogicalThreadID: "conv-inflight",
		TurnID:          prepInFlight2.PoolDecision.TurnID,
		RequestKind:     "turn",
		ResponseID:      "resp_step2_conv-inflight",
		CompletedStatus: "completed",
		ObsTimingWire:   ObsTimingWire{DurationMs: &longDur},
		ObsPayloadWire: ObsPayloadWire{
			Usage: &simstate.UsageObservation{InputTokens: 200, OutputTokens: 80, TotalTokens: 280},
		},
	})
	svc.OnStdoutLine(doneInFlight)
	if err := svc.WaitAsync(ctx); err != nil {
		t.Fatalf("WaitAsync final: %v", err)
	}

	ch.mu.Lock()
	reqs := append([]recordedHTTPReq(nil), ch.reqs...)
	ch.mu.Unlock()
	statuses := make(map[string]string)
	for _, r := range reqs {
		if !strings.Contains(r.URL, "/analytics-events/events") {
			continue
		}
		for _, ev := range gjson.GetBytes(r.Body, "events").Array() {
			if ev.Get("event_type").Str == EventTurn {
				ep := ev.Get("event_params")
				statuses[ep.Get("turn_id").Str] = ep.Get("status").Str
			}
		}
	}
	if statuses[prepOrphan1.PoolDecision.TurnID] != "interrupted" {
		t.Fatalf("expected orphaned turn %s status=interrupted, got %q (all=%v)",
			prepOrphan1.PoolDecision.TurnID, statuses[prepOrphan1.PoolDecision.TurnID], statuses)
	}
	if statuses[prepInFlight1.PoolDecision.TurnID] != "completed" {
		t.Fatalf("expected >15m streaming turn %s status=completed, got %q (all=%v)",
			prepInFlight1.PoolDecision.TurnID, statuses[prepInFlight1.PoolDecision.TurnID], statuses)
	}
}
