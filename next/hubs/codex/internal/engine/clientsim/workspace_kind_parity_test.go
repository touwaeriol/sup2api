package clientsim

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/account"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/bgtelemetry"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/wiredisguise"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

func TestWorkspaceKindEndToEndParityAcrossWireDisguiseAndTurnAnalytics(t *testing.T) {
	ctx := context.Background()
	host, fh := newUnitHost(t, "node-wk-parity")

	var mu sync.Mutex
	var turnEvents []gjson.Result
	fh.SendAccountRequestFunc = func(_ context.Context, in *pluginv1.SendAccountRequestRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		if strings.Contains(in.GetUrl(), "/analytics-events/events") {
			mu.Lock()
			for _, ev := range gjson.GetBytes(in.GetBody(), "events").Array() {
				if ev.Get("event_type").Str == bgtelemetry.EventTurn {
					turnEvents = append(turnEvents, ev.Get("event_params"))
				}
			}
			mu.Unlock()
		}
		return &pluginv1.ExecutionHTTPResponse{Status: http.StatusOK, Body: []byte(`{}`)}, nil
	}

	now := time.Unix(1_800_100_000, 0)
	settings := persona.DefaultSettings()
	sim := New(Config{
		Clock:    func() time.Time { return now },
		Settings: func() *persona.Settings { return settings },
	})
	if err := sim.Init(ctx, host); err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer func() { _ = sim.Shutdown(ctx) }()

	findTurnEvent := func(t *testing.T, turnID string) gjson.Result {
		t.Helper()
		if err := sim.Flush(ctx); err != nil {
			t.Fatalf("Flush: %v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		for i := len(turnEvents) - 1; i >= 0; i-- {
			if turnEvents[i].Get("turn_id").Str == turnID {
				return turnEvents[i]
			}
		}
		t.Fatalf("missing codex_turn_event for turn_id=%s (captured %d events)", turnID, len(turnEvents))
		return gjson.Result{}
	}

	cases := []struct {
		name           string
		accountID      int64
		originator     string
		userAgent      string
		isProbe        bool
		inboundHeaders map[string]string
		rawBody        string
		wantWire       string // "" means omitted on wire and null in codex_turn_event
	}{
		{
			name:      "default_linux_tui_with_cwd_cue_emits_project_on_wire_and_analytics",
			accountID: 101,
			rawBody: `{
				"model": "gpt-6.3-astra",
				"input": [
					{"role": "user", "content": "<environment_context>\n  <cwd>/workspace/sup2api</cwd>\n  <shell>bash</shell>\n</environment_context>"},
					{"role": "user", "content": "check tests"}
				]
			}`,
			wantWire: "project",
		},
		{
			name:      "default_linux_tui_probe_with_injected_cwd_emits_project_on_wire_and_analytics",
			accountID: 102,
			isProbe:   true,
			rawBody:   `{"model": "gpt-6.3-astra", "input": "Reply with OK only."}`,
			wantWire:  "project",
		},
		{
			name:      "default_linux_tui_without_workspace_cue_emits_projectless_on_wire_and_analytics",
			accountID: 103,
			rawBody:   `{"model": "gpt-6.3-astra", "input": "what is 2 + 2?"}`,
			wantWire:  "projectless",
		},
		{
			name:       "codex_desktop_with_cwd_cue_emits_project_on_wire_and_analytics",
			accountID:  104,
			originator: "Codex Desktop",
			userAgent:  "Codex Desktop/0.180.0 (Mac OS 15.3.1; arm64) Electron (Codex Desktop; 26.1215.22330)",
			rawBody: `{
				"model": "gpt-6.3-astra",
				"input": [
					{"role": "user", "content": "<environment_context>\n  <cwd>/Users/dev/app</cwd>\n</environment_context>"},
					{"role": "user", "content": "fix build"}
				]
			}`,
			wantWire: "project",
		},
		{
			name:       "codex_desktop_plain_agents_md_without_cwd_emits_projectless_on_wire_and_analytics",
			accountID:  108,
			originator: "Codex Desktop",
			userAgent:  "Codex Desktop/0.180.0 (Mac OS 15.3.1; arm64) Electron (Codex Desktop; 26.1215.22330)",
			rawBody: `{
				"model": "gpt-6.3-astra",
				"input": [
					{"role": "developer", "content": "# AGENTS.md instructions for /Users/dev/app"},
					{"role": "user", "content": "what should AGENTS.md contain?"}
				]
			}`,
			wantWire: "projectless",
		},
		{
			name:       "codex_desktop_without_workspace_cue_emits_projectless_on_wire_and_analytics",
			accountID:  105,
			originator: "Codex Desktop",
			userAgent:  "Codex Desktop/0.180.0 (Mac OS 15.3.1; arm64) Electron (Codex Desktop; 26.1215.22330)",
			rawBody:    `{"model": "gpt-6.3-astra", "input": "explain closures"}`,
			wantWire:   "projectless",
		},
		{
			name:       "codex_exec_omits_workspace_kind_on_wire_and_null_in_analytics",
			accountID:  106,
			originator: "codex_cli_rs",
			userAgent:  "codex_cli_rs/0.180.0 (Ubuntu 24.4.0; x86_64) xterm-256color",
			rawBody: `{
				"model": "gpt-6.3-astra",
				"input": [
					{"role": "user", "content": "<environment_context><cwd>/srv/job</cwd></environment_context>"},
					{"role": "user", "content": "run batch"}
				]
			}`,
			wantWire: "",
		},
	}

	durMs := int64(95)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			credsJSON, _ := json.Marshal(map[string]any{
				"access_token":       "at-wk-test",
				"chatgpt_account_id": "org-wk",
				"plan_type":          "plus",
				"originator":         tc.originator,
				"user_agent":         tc.userAgent,
			})
			acc := &pluginv1.Account{Id: tc.accountID, Type: account.TypeOAuth, CredentialsJson: string(credsJSON)}
			creds, err := account.ParseCredentials(acc.GetCredentialsJson())
			if err != nil {
				t.Fatalf("ParseCredentials: %v", err)
			}

			up, err := sim.SimulateUpstream(ctx, UpstreamInput{
				Account:          acc,
				Credentials:      creds,
				AccountID:        tc.accountID,
				ApiKeyID:         19,
				ClientProtocol:   wiredisguise.ProtocolResponses,
				EmulateClient:    true,
				IsolateProbeSlot: tc.isProbe,
				InboundHeaders:   tc.inboundHeaders,
				RawBody:          []byte(tc.rawBody),
			})
			if err != nil {
				t.Fatalf("SimulateUpstream: %v", err)
			}
			built, err := up.Build()
			if err != nil {
				t.Fatalf("Build: %v", err)
			}

			hdrTM := gjson.Parse(built.GetHeaders()["x-codex-turn-metadata"])
			bodyTM := gjson.Parse(gjson.GetBytes(built.GetBody(), "client_metadata.x-codex-turn-metadata").Str)
			if tc.wantWire == "" {
				if hdrTM.Get("workspace_kind").Exists() || bodyTM.Get("workspace_kind").Exists() {
					t.Fatalf("expected workspace_kind omitted on wire, got hdr=%s body=%s", hdrTM.Raw, bodyTM.Raw)
				}
			} else if hdrTM.Get("workspace_kind").Str != tc.wantWire || bodyTM.Get("workspace_kind").Str != tc.wantWire {
				t.Fatalf("wire workspace_kind mismatch: want %q, hdr=%s body=%s", tc.wantWire, hdrTM.Raw, bodyTM.Raw)
			}

			obsCtx, ok := simstate.ParseObsContext(built.GetHeaders()[wiredisguise.ObsCtxHeader])
			if !ok {
				t.Fatalf("missing valid %s header", wiredisguise.ObsCtxHeader)
			}
			doneLine, _ := json.Marshal(bgtelemetry.BridgeWireObservation{
				Kind:            bgtelemetry.ObsKindTurnDone,
				Transport:       "http",
				Status:          http.StatusOK,
				AccountID:       tc.accountID,
				ThreadID:        obsCtx.ThreadID,
				LogicalThreadID: obsCtx.LogicalThreadID,
				TurnID:          obsCtx.TurnID,
				RequestKind:     obsCtx.RequestKind,
				AuxHelper:       obsCtx.AuxHelper,
				ResponseID:      "resp_wk_1",
				CompletedStatus: "completed",
				ObsTimingWire:   bgtelemetry.ObsTimingWire{DurationMs: &durMs},
				ObsPayloadWire: bgtelemetry.ObsPayloadWire{
					Usage: &simstate.UsageObservation{InputTokens: 50, OutputTokens: 10, TotalTokens: 60},
				},
			})
			sim.Service().OnStdoutLine(doneLine)

			ep := findTurnEvent(t, obsCtx.TurnID)
			wkField := ep.Get("workspace_kind")
			if tc.wantWire == "" {
				if wkField.Type != gjson.Null {
					t.Fatalf("analytics codex_turn_event.workspace_kind = %s, want null", wkField.Raw)
				}
			} else if wkField.Str != tc.wantWire {
				t.Fatalf("analytics codex_turn_event.workspace_kind = %s, want %q (full=%s)", wkField.Raw, tc.wantWire, ep.Raw)
			}
		})
	}

	// Verify multi-step PendingTurnWireConfig preserves workspace_kind="project" when superseded by a new user turn.
	t.Run("superseded_multistep_turn_preserves_project_workspace_kind", func(t *testing.T) {
		const acctID int64 = 107
		acc := &pluginv1.Account{
			Id:              acctID,
			Type:            account.TypeOAuth,
			CredentialsJson: `{"access_token":"at-wk-sup","chatgpt_account_id":"org-wk","plan_type":"plus"}`,
		}
		creds, _ := account.ParseCredentials(acc.GetCredentialsJson())

		up1, err := sim.SimulateUpstream(ctx, UpstreamInput{
			Account:        acc,
			Credentials:    creds,
			AccountID:      acctID,
			ApiKeyID:       19,
			ClientProtocol: wiredisguise.ProtocolResponses,
			EmulateClient:  true,
			RawBody: []byte(`{
				"model": "gpt-6.3-astra",
				"prompt_cache_key": "sess-sup-wk",
				"tools": [{"type":"function","name":"exec_command","parameters":{"type":"object"}}],
				"input": [
					{"role":"user","content":"<environment_context><cwd>/repo/project</cwd></environment_context>"},
					{"role":"user","content":"step 1 run command"}
				]
			}`),
		})
		if err != nil {
			t.Fatalf("step1 SimulateUpstream: %v", err)
		}
		b1, _ := up1.Build()
		obs1, _ := simstate.ParseObsContext(b1.GetHeaders()[wiredisguise.ObsCtxHeader])
		step1Done, _ := json.Marshal(bgtelemetry.BridgeWireObservation{
			Kind:            bgtelemetry.ObsKindTurnDone,
			Transport:       "http",
			Status:          http.StatusOK,
			AccountID:       acctID,
			ThreadID:        obs1.ThreadID,
			LogicalThreadID: obs1.LogicalThreadID,
			TurnID:          obs1.TurnID,
			RequestKind:     obs1.RequestKind,
			ResponseID:      "resp_step1",
			CompletedStatus: "completed",
			ObsTimingWire:   bgtelemetry.ObsTimingWire{DurationMs: &durMs},
			ObsPayloadWire: bgtelemetry.ObsPayloadWire{
				HasPendingToolCalls: true,
				Tools:               &simstate.ToolsObservation{Total: 1, ShellCommand: 1},
				ObservedTools:       []bgtelemetry.ObservedToolCall{{Kind: "function", CallID: "call_1", Name: "exec_command"}},
			},
		})
		sim.Service().OnStdoutLine(step1Done)
		_ = sim.Flush(ctx)

		now = now.Add(2 * time.Second)
		// Dispatch a brand-new user turn on the same session without workspace cues, superseding turn 1.
		_, err = sim.SimulateUpstream(ctx, UpstreamInput{
			Account:        acc,
			Credentials:    creds,
			AccountID:      acctID,
			ApiKeyID:       19,
			ClientProtocol: wiredisguise.ProtocolResponses,
			EmulateClient:  true,
			RawBody: []byte(`{
				"model": "gpt-6.3-astra",
				"prompt_cache_key": "sess-sup-wk",
				"input": [
					{"role":"user","content":"<environment_context><cwd>/repo/project</cwd></environment_context>"},
					{"role":"user","content":"step 1 run command"},
					{"role":"user","content":"abort tool and start new question"}
				]
			}`),
		})
		if err != nil {
			t.Fatalf("step2 SimulateUpstream: %v", err)
		}

		supEP := findTurnEvent(t, obs1.TurnID)
		if supEP.Get("status").Str != "interrupted" || supEP.Get("workspace_kind").Str != "project" {
			t.Fatalf("superseded turn event lost workspace_kind=project: %s", supEP.Raw)
		}
	})
}
