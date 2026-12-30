package clientsim

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/account"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/wiredisguise"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

func TestSimulateImagesReusesSameAccountMainConversationLineage(t *testing.T) {
	ctx := context.Background()
	curNow := time.Date(2026, 12, 29, 14, 0, 0, 0, time.UTC)
	host, _ := newUnitHost(t, "node-img")
	sim := New(Config{
		OfficialVersion: "0.180.0",
		Clock:           func() time.Time { return curNow },
	})
	if err := sim.Init(ctx, host); err != nil {
		t.Fatalf("sim.Init: %v", err)
	}
	defer func() { _ = sim.Shutdown(ctx) }()

	const acctID int64 = 77
	acc := &pluginv1.Account{Id: acctID, Type: account.TypeOAuth}
	creds := account.Credentials{
		AccessToken:      "at-img-77",
		ChatGPTAccountID: "org-img-77",
		InstallationID:   "77777777-7777-4777-8777-777777777777",
	}
	clientThr := codexprim.NewUUIDv7At(curNow.UnixMilli() - 2_000)
	clientTurn := codexprim.NewUUIDv7At(curNow.UnixMilli() - 500)

	// 1. Establish main conversation on account 77 under CallerScope (user=12, apiKey=34).
	respBody := []byte(fmt.Sprintf(`{
		"model": "gpt-6.3-astra",
		"input": "Generate an architecture diagram next.",
		"client_metadata": {
			"thread_id": %q,
			"session_id": %q,
			"turn_id": %q,
			"x-codex-turn-metadata": "{}"
		}
	}`, clientThr, clientThr, clientTurn))
	upMain, err := sim.SimulateUpstream(ctx, UpstreamInput{
		Account:     acc,
		AccountID:   acctID,
		Credentials: creds,
		Request: &pluginv1.ExecuteRequest{
			Meta: &pluginv1.RequestMeta{UserId: 12, ApiKeyId: 34, ClientProtocol: wiredisguise.ProtocolResponses},
			Body: respBody,
		},
		EmulateClient: true,
	})
	if err != nil {
		t.Fatalf("SimulateUpstream main: %v", err)
	}
	builtMain, err := upMain.Build()
	if err != nil {
		t.Fatalf("builtMain: %v", err)
	}
	mainOutThr := builtMain.GetHeaders()["thread-id"]
	mainOutTurn := gjson.GetBytes(builtMain.GetBody(), "client_metadata.turn_id").Str
	if mainOutThr == "" || mainOutTurn == "" || mainOutThr == clientThr || mainOutTurn == clientTurn {
		t.Fatalf("expected caller-scoped salted main thread/turn, got thr=%q turn=%q", mainOutThr, mainOutTurn)
	}

	// 2. Same caller sends /v1/images/generations with x-codex-image-turn-id and x-codex-turn-metadata:
	// MUST reuse mainOutThr and mainOutTurn!
	imgHeaders := map[string]string{
		"x-codex-image-turn-id": clientTurn,
		"x-codex-turn-metadata": fmt.Sprintf(`{"thread_id":%q,"session_id":%q}`, clientThr, clientThr),
	}
	imgBody := []byte(`{"model":"gpt-image-2","prompt":"clean vector diagram"}`)
	upImg, err := sim.SimulateImagesUpstream(ctx, UpstreamInput{
		Account:     acc,
		AccountID:   acctID,
		Credentials: creds,
		Request: &pluginv1.ExecuteRequest{
			Meta:           &pluginv1.RequestMeta{UserId: 12, ApiKeyId: 34, ClientProtocol: wiredisguise.ProtocolImages},
			InboundHeaders: imgHeaders,
			Body:           imgBody,
		},
	})
	if err != nil {
		t.Fatalf("SimulateImagesUpstream matched: %v", err)
	}
	builtImg, err := upImg.Build()
	if err != nil {
		t.Fatalf("builtImg: %v", err)
	}
	gotImgTurn := builtImg.GetHeaders()[wiredisguise.ImageTurnIDHeader]
	gotImgTM := gjson.Parse(builtImg.GetHeaders()["x-codex-turn-metadata"])
	if gotImgTurn != mainOutTurn ||
		gotImgTM.Get("thread_id").Str != mainOutThr ||
		gotImgTM.Get("session_id").Str != mainOutThr ||
		gotImgTM.Get("turn_id").Str != mainOutTurn ||
		gotImgTM.Get("model").Str != "gpt-6.3-astra" {
		t.Fatalf("image request failed to reuse main conversation lineage: turnHdr=%q tm=%s (want thr=%s turn=%s)",
			gotImgTurn, gotImgTM.Raw, mainOutThr, mainOutTurn)
	}

	// 3. Different CallerScope (user=99, apiKey=88) passing User 12's raw clientThr/clientTurn MUST NOT hijack mainOutThr/mainOutTurn!
	upOtherCaller, err := sim.SimulateImagesUpstream(ctx, UpstreamInput{
		Account:     acc,
		AccountID:   acctID,
		Credentials: creds,
		Request: &pluginv1.ExecuteRequest{
			Meta:           &pluginv1.RequestMeta{UserId: 99, ApiKeyId: 88, ClientProtocol: wiredisguise.ProtocolImages},
			InboundHeaders: imgHeaders,
			Body:           imgBody,
		},
	})
	if err != nil {
		t.Fatalf("SimulateImagesUpstream other caller: %v", err)
	}
	builtOther, err := upOtherCaller.Build()
	if err != nil {
		t.Fatalf("builtOther: %v", err)
	}
	otherTM := gjson.Parse(builtOther.GetHeaders()["x-codex-turn-metadata"])
	if builtOther.GetHeaders()[wiredisguise.ImageTurnIDHeader] == mainOutTurn || otherTM.Get("thread_id").Str == mainOutThr {
		t.Fatalf("cross-caller /v1/images leaked User 12's thread/turn: hdrs=%v", builtOther.GetHeaders())
	}

	// 4. Standalone /v1/images/generations with no conversation headers falls back cleanly.
	upStandalone, err := sim.SimulateImagesUpstream(ctx, UpstreamInput{
		Account:     acc,
		AccountID:   acctID,
		Credentials: creds,
		Request: &pluginv1.ExecuteRequest{
			Meta: &pluginv1.RequestMeta{UserId: 12, ApiKeyId: 34, ClientProtocol: wiredisguise.ProtocolImages},
			Body: imgBody,
		},
	})
	if err != nil {
		t.Fatalf("SimulateImagesUpstream standalone: %v", err)
	}
	builtStandalone, err := upStandalone.Build()
	if err != nil {
		t.Fatalf("builtStandalone: %v", err)
	}
	standaloneTM := gjson.Parse(builtStandalone.GetHeaders()["x-codex-turn-metadata"])
	if standaloneTM.Get("thread_id").Str == "" || standaloneTM.Get("thread_id").Str == mainOutThr {
		t.Fatalf("unexpected standalone image thread_id: %s", standaloneTM.Raw)
	}
}

func TestSimulateUpstreamOrphanSubagentStripsHeadersAndMetadata(t *testing.T) {
	ctx := context.Background()
	curNow := time.Date(2026, 12, 29, 15, 0, 0, 0, time.UTC)
	host, _ := newUnitHost(t, "node-orphan-up")
	sim := New(Config{
		OfficialVersion: "0.180.0",
		Clock:           func() time.Time { return curNow },
	})
	if err := sim.Init(ctx, host); err != nil {
		t.Fatalf("sim.Init: %v", err)
	}
	defer func() { _ = sim.Shutdown(ctx) }()

	parentThr := codexprim.NewUUIDv7At(curNow.UnixMilli() - 10_000)
	childThr := codexprim.NewUUIDv7At(curNow.UnixMilli() - 1_000)
	childTurn := codexprim.NewUUIDv7At(curNow.UnixMilli() - 200)

	// Parent session runs on Account 10.
	_, err := sim.SimulateUpstream(ctx, UpstreamInput{
		Account:     &pluginv1.Account{Id: 10, Type: account.TypeOAuth},
		AccountID:   10,
		Credentials: account.Credentials{AccessToken: "at-10", ChatGPTAccountID: "org-10"},
		Request: &pluginv1.ExecuteRequest{
			Meta:           &pluginv1.RequestMeta{UserId: 5, ApiKeyId: 6, ClientProtocol: wiredisguise.ProtocolResponses},
			InboundHeaders: map[string]string{"thread-id": parentThr, "session-id": parentThr},
			Body:           []byte(`{"model":"gpt-6.3-astra","input":"parent task"}`),
		},
		EmulateClient: true,
	})
	if err != nil {
		t.Fatalf("seed parent on acct 10: %v", err)
	}

	// Subagent child fails over to Account 20 (where parentThr does NOT exist):
	// MUST strip x-codex-parent-thread-id / x-openai-subagent and NOT allocate a ghost parent slot!
	subBody := []byte(fmt.Sprintf(`{
		"model": "gpt-6.3-astra",
		"input": "subagent work",
		"client_metadata": {
			"thread_id": %q,
			"session_id": %q,
			"turn_id": %q,
			"x-openai-subagent": "collab_spawn",
			"x-codex-parent-thread-id": %q,
			"x-codex-turn-metadata": %q
		}
	}`, childThr, parentThr, childTurn, parentThr,
		fmt.Sprintf(`{"thread_source":"subagent","subagent_kind":"thread_spawn","parent_thread_id":%q}`, parentThr)))

	upChild, err := sim.SimulateUpstream(ctx, UpstreamInput{
		Account:     &pluginv1.Account{Id: 20, Type: account.TypeOAuth},
		AccountID:   20,
		Credentials: account.Credentials{AccessToken: "at-20", ChatGPTAccountID: "org-20"},
		Request: &pluginv1.ExecuteRequest{
			Meta: &pluginv1.RequestMeta{UserId: 5, ApiKeyId: 6, ClientProtocol: wiredisguise.ProtocolResponses},
			InboundHeaders: map[string]string{
				"x-openai-subagent":        "collab_spawn",
				"x-codex-parent-thread-id": parentThr,
			},
			Body: subBody,
		},
		EmulateClient: true,
	})
	if err != nil {
		t.Fatalf("orphan subagent on acct 20: %v", err)
	}
	builtChild, err := upChild.Build()
	if err != nil {
		t.Fatalf("builtChild: %v", err)
	}
	hdrs := builtChild.GetHeaders()
	if v, ok := hdrs["x-openai-subagent"]; !ok || v != "" {
		t.Fatalf("expected empty RemoveHeader tombstone for x-openai-subagent, got ok=%v v=%q", ok, v)
	}
	if v, ok := hdrs["x-codex-parent-thread-id"]; !ok || v != "" {
		t.Fatalf("expected empty RemoveHeader tombstone for x-codex-parent-thread-id, got ok=%v v=%q", ok, v)
	}
	cm := gjson.GetBytes(builtChild.GetBody(), "client_metadata")
	tm := gjson.Parse(hdrs["x-codex-turn-metadata"])
	if cm.Get("x-openai-subagent").Exists() || cm.Get("x-codex-parent-thread-id").Exists() || cm.Get("parent_turn_id").Exists() {
		t.Fatalf("orphan subagent leaked client_metadata parent/subagent fields: %s", cm.Raw)
	}
	if tm.Get("parent_thread_id").Exists() || tm.Get("subagent_kind").Exists() || tm.Get("thread_source").Str != "user" {
		t.Fatalf("orphan subagent turn_metadata not demoted to user root: %s", tm.Raw)
	}
	if _, activeSessions := sim.AccountLiveStatus(ctx, 20); activeSessions != 1 {
		t.Fatalf("expected exactly 1 active session slot on acct 20 (no ghost parent), got %d", activeSessions)
	}
}
