package clientsim

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/account"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/bgtelemetry"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/wiredisguise"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

func TestBackfillReasoningPreservesSubagentAccountEncHashesAndRSIDs(t *testing.T) {
	ctx := context.Background()
	host, _ := newUnitHost(t, "node-backfill-enc")
	var curNow atomic.Int64 // background workers read the clock too
	curNow.Store(time.Date(2026, 12, 28, 17, 0, 0, 0, time.UTC).UnixNano())
	settings := persona.DefaultSettings()

	sim := New(Config{
		Clock:    func() time.Time { return time.Unix(0, curNow.Load()).UTC() },
		Settings: func() *persona.Settings { return settings },
	})
	if err := sim.Init(ctx, host); err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer func() { _ = sim.Shutdown(ctx) }()

	const acctID int64 = 95
	acc := &pluginv1.Account{
		Id:              acctID,
		Type:            account.TypeOAuth,
		CredentialsJson: `{"access_token":"at-95","chatgpt_account_id":"org-95","installation_id":"550e8400-e29b-41d4-a716-446655440095"}`,
	}
	creds, err := account.ParseCredentials(acc.GetCredentialsJson())
	if err != nil {
		t.Fatal(err)
	}
	mkReq := func(body []byte) *pluginv1.ExecuteRequest {
		return &pluginv1.ExecuteRequest{
			Meta: &pluginv1.RequestMeta{
				ApiKeyId:           21,
				UserId:             601,
				ClientProtocol:     wiredisguise.ProtocolResponses,
				SessionFingerprint: "parent-sess-fp",
			},
			Body: body,
		}
	}

	// 1. Parent Step 1 runs and completes with a cached reasoning item for call_Parent01,
	//    while mid-stream enc_items & subagent turn_done register account-wide encrypted tokens in cli:enc:95!
	step1Body := []byte(`{"model":"gpt-6.3-astra","input":"Coordinate subagent audit"}`)
	up1, err := sim.SimulateUpstream(ctx, UpstreamInput{
		Request: mkReq(step1Body), Account: acc, Credentials: creds, AccountID: acctID, EmulateClient: true,
	})
	if err != nil {
		t.Fatalf("up1: %v", err)
	}
	b1, _ := up1.Build()
	obs1, _ := simstate.ParseObsContext(b1.GetHeaders()[wiredisguise.ObsCtxHeader])

	parentRSFernet := "gAAAAABnPARENT_RS95_1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	parentRSID := "rs_0e88285508d70202016b0fb874000000000000000000000951"
	subSpawnArgFernet := "gAAAAABnSUB_ARG_95__1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	subAgentMsgFernet := "gAAAAABnSUB_MSG_95__1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"

	// Mid-stream enc_items on parent stream:
	midStreamLine, _ := json.Marshal(bgtelemetry.BridgeWireObservation{
		Kind:      bgtelemetry.ObsKindEncItems,
		AccountID: acctID,
		ObsPayloadWire: bgtelemetry.ObsPayloadWire{
			EncItems: []simstate.ReasoningIDBinding{
				{EncHash: codexprim.ShortSHA256Hex(subSpawnArgFernet, 16)},
			},
		},
	})
	sim.ObserveBridgeLine(midStreamLine)

	// Subagent turn_done on a SEPARATE thread (never touches parent's thr:rs!):
	subDoneLine, _ := json.Marshal(bgtelemetry.BridgeWireObservation{
		Kind:            bgtelemetry.ObsKindTurnDone,
		Transport:       "http",
		Status:          200,
		AccountID:       acctID,
		ThreadID:        "subagent-thread-95",
		LogicalThreadID: "subagent-thread-95",
		TurnID:          "subagent-turn-95",
		CompletedStatus: "completed",
		ObsPayloadWire: bgtelemetry.ObsPayloadWire{
			ReasoningItems: []simstate.ReasoningObservedItem{
				{
					AnchorKind: simstate.ReasoningAnchorIDBinding,
					ItemID:     "amsg_sub_95",
					RawJSON:    fmt.Sprintf(`{"id":"amsg_sub_95","type":"agent_message","content":[{"type":"output_text","text":"subagent ok"},{"type":"encrypted_content","encrypted_content":%q}]}`, subAgentMsgFernet),
				},
			},
		},
	})
	sim.ObserveBridgeLine(subDoneLine)

	// Parent Step 1 turn_done caches reasoning item for call_Parent01 in parent's thr:rs!
	dur := int64(80)
	parentDoneLine, _ := json.Marshal(bgtelemetry.BridgeWireObservation{
		Kind:            bgtelemetry.ObsKindTurnDone,
		Transport:       "http",
		Status:          200,
		AccountID:       acctID,
		ThreadID:        obs1.ThreadID,
		LogicalThreadID: obs1.LogicalThreadID,
		TurnID:          obs1.TurnID,
		TurnState:       "ts-parent-step1",
		ResponseID:      "resp_95959595959595959595959595959595",
		CompletedStatus: "completed",
		ObsTimingWire:   bgtelemetry.ObsTimingWire{DurationMs: &dur},
		ObsPayloadWire: bgtelemetry.ObsPayloadWire{
			HasPendingToolCalls: true,
			ReasoningItems: []simstate.ReasoningObservedItem{
				{
					AnchorKind: simstate.ReasoningAnchorCallDirect,
					Anchor:     "call_Parent01",
					ItemID:     parentRSID,
					RawJSON:    fmt.Sprintf(`{"id":%q,"type":"reasoning","summary":[],"encrypted_content":%q}`, parentRSID, parentRSFernet),
				},
			},
		},
	})
	sim.ObserveBridgeLine(parentDoneLine)
	if err := sim.Flush(ctx); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	// 2. Parent Step 2 omits the reasoning item before call_Parent01 (triggering BackfillReasoningContext!)
	//    while carrying subSpawnArgFernet in send_message encrypted_function_args AND subAgentMsgFernet!
	curNow.Add(int64(40 * time.Millisecond))
	step2Body := []byte(fmt.Sprintf(`{
		"model": "gpt-6.3-astra",
		"input": [
			{"role": "user", "content": "Coordinate subagent audit"},
			{"type": "function_call", "call_id": "call_Parent01", "name": "send_message", "arguments": %q, "encrypted_function_args": ["message"]},
			{"type": "function_call_output", "call_id": "call_Parent01", "output": "sent"},
			{"type": "agent_message", "id": "amsg_sub_95", "content": [{"type": "output_text", "text": "subagent ok"}, {"type": "encrypted_content", "encrypted_content": %q}]}
		]
	}`, fmt.Sprintf(`{"message":%q}`, subSpawnArgFernet), subAgentMsgFernet))

	up2, err := sim.SimulateUpstream(ctx, UpstreamInput{
		Request: mkReq(step2Body), Account: acc, Credentials: creds, AccountID: acctID, EmulateClient: true,
	})
	if err != nil {
		t.Fatalf("up2: %v", err)
	}
	b2, _ := up2.Build()
	shaped := string(b2.GetBody())

	for _, want := range []string{parentRSFernet, parentRSID, subSpawnArgFernet, subAgentMsgFernet, `"encrypted_function_args":["message"]`} {
		if !strings.Contains(shaped, want) {
			t.Fatalf("[P1-1] BackfillReasoningContext lost trusted token/ID %q:\n%s", want, shaped)
		}
	}
	g := gjson.ParseBytes(b2.GetBody())
	foundBackfilledRS := false
	for _, it := range g.Get("input").Array() {
		if it.Get("type").Str == "reasoning" && it.Get("encrypted_content").Str == parentRSFernet {
			foundBackfilledRS = true
			if it.Get("id").Str != parentRSID {
				t.Fatalf("backfilled reasoning id = %q, want %q", it.Get("id").Str, parentRSID)
			}
		}
	}
	if !foundBackfilledRS {
		t.Fatalf("expected backfilled reasoning item in shaped body:\n%s", shaped)
	}
}

func TestScopedParentForkOwnerLookupWSPendingLeaseAndUserScopedImages(t *testing.T) {
	ctx := context.Background()
	host, _ := newUnitHost(t, "node-r1-remediations")
	var curNow atomic.Int64 // background workers read the clock too
	curNow.Store(time.Date(2026, 12, 28, 19, 0, 0, 0, time.UTC).UnixNano())
	settings := persona.DefaultSettings()

	sim := New(Config{
		Clock:    func() time.Time { return time.Unix(0, curNow.Load()).UTC() },
		Settings: func() *persona.Settings { return settings },
	})
	if err := sim.Init(ctx, host); err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer func() { _ = sim.Shutdown(ctx) }()

	mkAcc := func(id int64) (*pluginv1.Account, account.Credentials) {
		raw := fmt.Sprintf(`{"access_token":"at-%d","chatgpt_account_id":"org-%d","installation_id":"550e8400-e29b-41d4-a716-44665544%04d"}`, id, id, id)
		acc := &pluginv1.Account{Id: id, Type: account.TypeOAuth, CredentialsJson: raw}
		creds, err := account.ParseCredentials(raw)
		if err != nil {
			t.Fatal(err)
		}
		return acc, creds
	}
	acc1, creds1 := mkAcc(11)
	acc2, creds2 := mkAcc(22)

	// 1. [Item 3] Scoped RawClientParentUUID & RawClientForkedUUID thr:owner lookup:
	//    User 601 (ApiKey 21) claims parent thread UUIDv7 P on Account 11 (`thr:owner:ck_<32hex>`).
	parentUUID := simstate.MintUUIDv7WithMinTs((curNow.Load() / int64(time.Millisecond)) - 10_000)
	parentReq := &pluginv1.ExecuteRequest{
		Meta:           &pluginv1.RequestMeta{UserId: 601, ApiKeyId: 21, ClientProtocol: wiredisguise.ProtocolResponses},
		InboundHeaders: map[string]string{"thread-id": parentUUID, "session-id": parentUUID},
		Body:           []byte(`{"model":"gpt-6.3-astra","input":"parent turn"}`),
	}
	if _, err := sim.SimulateUpstream(ctx, UpstreamInput{
		Request: parentReq, Account: acc1, Credentials: creds1, AccountID: 11, EmulateClient: true,
	}); err != nil {
		t.Fatalf("parent SimulateUpstream: %v", err)
	}

	// Same user (User 601, ApiKey 21) subagent on Account 22 with x-codex-parent-thread-id: P MUST hit thr:owner:ck_<32hex>
	// (forceSalted=true) AND demote the orphan cross-account subagent cleanly without minting a ghost parent thread ([MF-02])!
	subBody := []byte(`{"model":"gpt-6.3-astra","input":"subagent turn"}`)
	subHdr := map[string]string{"x-openai-subagent": "review", "x-codex-parent-thread-id": parentUUID}
	subEnvU1, err := wiredisguise.InspectInbound(subBody, subHdr, wiredisguise.InspectOptions{
		UserID: 601, ApiKeyID: 21, EmulateClient: true, NowMs: (curNow.Load() / int64(time.Millisecond)),
	})
	if err != nil {
		t.Fatalf("InspectInbound sub U1: %v", err)
	}
	subForceU1, _, _, _ := precheckAndSanitizeWS(
		ctx, sim.Service(), true, UpstreamInput{}, 22, 601, 21, simstate.FormatCallerScope(601, 21), subBody, subHdr, &subEnvU1,
	)
	if !subForceU1 {
		t.Fatal("subagent cross-account failover missed scoped parent thr:owner for User 601 on Account 22")
	}
	subReqU1 := &pluginv1.ExecuteRequest{
		Meta:           &pluginv1.RequestMeta{UserId: 601, ApiKeyId: 21, ClientProtocol: wiredisguise.ProtocolResponses},
		InboundHeaders: subHdr,
		Body:           subBody,
	}
	upSubFailover, err := sim.SimulateUpstream(ctx, UpstreamInput{
		Request: subReqU1, Account: acc2, Credentials: creds2, AccountID: 22, EmulateClient: true,
	})
	if err != nil {
		t.Fatalf("subagent failover SimulateUpstream: %v", err)
	}
	bSubFailover, _ := upSubFailover.Build()
	if gotParent := bSubFailover.GetHeaders()["x-codex-parent-thread-id"]; gotParent != "" {
		t.Fatalf("orphan cross-account subagent must strip x-codex-parent-thread-id without ghost parent slot, got=%q", gotParent)
	}
	if gotSub := bSubFailover.GetHeaders()["x-openai-subagent"]; gotSub != "" {
		t.Fatalf("orphan cross-account subagent must strip x-openai-subagent, got=%q", gotSub)
	}

	// Same user warm_fork on Account 22 with forked_from_thread_id: P MUST ALSO hit thr:owner:ck_<32hex> and set forceSalted=true!
	forkTM := fmt.Sprintf(`{"request_kind":"turn","history_initialization":"warm_fork","forked_from_thread_id":%q,"predecessor_response_ids":["resp_from_acct11"]}`, parentUUID)
	forkBody := []byte(fmt.Sprintf(`{"model":"gpt-6.3-astra","client_metadata":{"x-codex-turn-metadata":%q},"input":"forked turn"}`, forkTM))
	forkEnvU1, err := wiredisguise.InspectInbound(forkBody, nil, wiredisguise.InspectOptions{
		UserID: 601, ApiKeyID: 21, EmulateClient: true, NowMs: (curNow.Load() / int64(time.Millisecond)),
	})
	if err != nil {
		t.Fatalf("InspectInbound fork U1: %v", err)
	}
	forkForceU1, _, _, _ := precheckAndSanitizeWS(
		ctx, sim.Service(), true, UpstreamInput{}, 22, 601, 21, simstate.FormatCallerScope(601, 21), forkBody, nil, &forkEnvU1,
	)
	if !forkForceU1 {
		t.Fatal("fork cross-account failover missed scoped fork thr:owner for User 601 on Account 22")
	}
	// Different user (User 602, ApiKey 22) using the same fork UUID P on Account 22 MUST NOT collide with User 601's thr:owner!
	forkEnvU2, err := wiredisguise.InspectInbound(forkBody, nil, wiredisguise.InspectOptions{
		UserID: 602, ApiKeyID: 22, EmulateClient: true, NowMs: (curNow.Load() / int64(time.Millisecond)),
	})
	if err != nil {
		t.Fatalf("InspectInbound fork U2: %v", err)
	}
	forkForceU2, _, _, _ := precheckAndSanitizeWS(
		ctx, sim.Service(), true, UpstreamInput{}, 22, 602, 22, simstate.FormatCallerScope(602, 22), forkBody, nil, &forkEnvU2,
	)
	if forkForceU2 {
		t.Fatal("different user (User 602) falsely collided with User 601's scoped fork thr:owner")
	}

	// 2. [Item 6] A WebSocket handshake reserves a pending:* key in cli:ws:<acct>, and ReleasePendingWSBudget
	//    removes it immediately.
	wsReq := &pluginv1.ExecuteRequest{
		Meta: &pluginv1.RequestMeta{UserId: 601, ApiKeyId: 21, ClientProtocol: wiredisguise.ProtocolResponsesWS},
		Body: []byte(`{"type":"response.create","model":"gpt-6.3-astra","input":"ws hello"}`),
	}
	upBridgeWS, err := sim.SimulateUpstream(ctx, UpstreamInput{
		Request: wsReq, Account: acc1, Credentials: creds1, AccountID: 11, WebSocket: true, EmulateClient: true,
	})
	if err != nil {
		t.Fatalf("bridge WS SimulateUpstream: %v", err)
	}
	bBridgeWS, _ := upBridgeWS.Build()
	obsWS, okObs := simstate.ParseObsContext(bBridgeWS.GetHeaders()[wiredisguise.ObsCtxHeader])
	if !okObs || obsWS.WSPendingKey == "" {
		t.Fatalf("expected WSPendingKey in ObsCtxHeader, got %+v", obsWS)
	}
	if !sim.Service().State().HasAnyLiveWSLease(ctx, 11, (curNow.Load() / int64(time.Millisecond))) {
		t.Fatal("expected active pending lease in cli:ws:11")
	}
	sim.ReleasePendingWSBudget(ctx, 11, obsWS.WSPendingKey)
	if sim.Service().State().HasAnyLiveWSLease(ctx, 11, (curNow.Load() / int64(time.Millisecond))) {
		t.Fatal("ReleasePendingWSBudget failed to remove pending lease from cli:ws:11")
	}

	// 3. [Item 7] SimulateImagesUpstream salts deterministic image identity by BOTH UserId and ApiKeyId.
	imgBody := []byte(`{"model":"gpt-image-2","prompt":"astronaut cat","n":1,"size":"1024x1024"}`)
	mkImgReq := func(uid, kid int64) *pluginv1.ExecuteRequest {
		return &pluginv1.ExecuteRequest{
			Meta: &pluginv1.RequestMeta{UserId: uid, ApiKeyId: kid, ClientProtocol: wiredisguise.ProtocolImages, Endpoint: "images_generations"},
			Body: imgBody,
		}
	}
	upImg1, err := sim.SimulateImagesUpstream(ctx, UpstreamInput{Request: mkImgReq(601, 0), Account: acc1, Credentials: creds1, AccountID: 11})
	if err != nil {
		t.Fatalf("SimulateImagesUpstream user 601: %v", err)
	}
	upImg2, err := sim.SimulateImagesUpstream(ctx, UpstreamInput{Request: mkImgReq(602, 0), Account: acc1, Credentials: creds1, AccountID: 11})
	if err != nil {
		t.Fatalf("SimulateImagesUpstream user 602: %v", err)
	}
	bImg1, _ := upImg1.Build()
	bImg2, _ := upImg2.Build()
	tmImg1 := gjson.Parse(bImg1.GetHeaders()["x-codex-turn-metadata"])
	tmImg2 := gjson.Parse(bImg2.GetHeaders()["x-codex-turn-metadata"])
	if tmImg1.Get("turn_id").Str == "" || tmImg1.Get("turn_id").Str == tmImg2.Get("turn_id").Str ||
		tmImg1.Get("thread_id").Str == "" || tmImg1.Get("thread_id").Str == tmImg2.Get("thread_id").Str {
		t.Fatalf("image identity collided across distinct UserIds: u1=%s u2=%s", tmImg1.Raw, tmImg2.Raw)
	}
}

func creds22Inst(c account.Credentials) string {
	return c.InstallationID
}
