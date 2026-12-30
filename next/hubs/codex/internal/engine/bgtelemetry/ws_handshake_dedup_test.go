package bgtelemetry

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
)

func TestWSHandshakePrewarm426DeduplicatesConnectAndConsumesPrewarmRecord(t *testing.T) {
	for _, withPendingKey := range []bool{true, false} {
		name := "with_ws_pending_key"
		if !withPendingKey {
			name = "thread_id_fallback_without_ws_pending_key"
		}
		t.Run(name, func(t *testing.T) {
			ch := newClusterHarness(t)
			svc := New(Config{Host: ch.baseHost, Clock: ch.clock, NodeID: "node-a"})
			defer func() { _ = svc.Shutdown(context.Background()) }()
			ctx := context.Background()
			tok := makeJWT(1700000100, 1900000100)
			ua := "codex-tui/0.180.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.180.0)"

			wsPendingKey := ""
			if withPendingKey {
				wsPendingKey = "wsp_prewarm_426_1"
			}
			out, err := svc.PrepareRequest(ctx, PrepareInput{
				PrepareInput: simstate.PrepareInput{
					AccountID:       7,
					SessionPoolSize: 4,
					TurnPoolSize:    5,
					LogicalThreadID: "thr-prewarm-426",
					RequestKind:     "prewarm",
					PrepareTurnContext: simstate.PrepareTurnContext{
						TelemetryEnabled: true,
						IsPrewarm:        true,
						WebSocket:        true,
						WSPendingKey:     wsPendingKey,
						Model:            "gpt-6.3-astra",
					},
				},
				TurnAuthInput: TurnAuthInput{AccessToken: tok, PlanType: "plus", UserAgent: ua, Originator: "codex-tui"},
			})
			if err != nil {
				t.Fatalf("PrepareRequest(prewarm): %v", err)
			}
			if out.Meta.FinalTurnID != "" {
				t.Fatalf("expected empty FinalTurnID for prewarm, got %q", out.Meta.FinalTurnID)
			}
			if svc.turns.DistinctCount() != 1 {
				t.Fatalf("expected 1 stored prewarm activeTurnRecord before WS 426, got %d", svc.turns.DistinctCount())
			}

			st426 := http.StatusUpgradeRequired
			connMs, durMs := int64(27), int64(29)
			hdr426, _ := json.Marshal(BridgeWireObservation{
				Kind:            ObsKindHeaders,
				Transport:       "ws",
				Status:          http.StatusUpgradeRequired,
				AccountID:       7,
				WSPendingKey:    wsPendingKey,
				ThreadID:        out.Meta.FinalThreadID,
				LogicalThreadID: "thr-prewarm-426",
				TurnID:          "",
				RequestKind:     "prewarm",
			})
			done426, _ := json.Marshal(BridgeWireObservation{
				Kind:            ObsKindTurnDone,
				Transport:       "ws",
				Status:          http.StatusUpgradeRequired,
				AccountID:       7,
				WSPendingKey:    wsPendingKey,
				ThreadID:        out.Meta.FinalThreadID,
				LogicalThreadID: "thr-prewarm-426",
				TurnID:          "",
				RequestKind:     "prewarm",
				CompletedStatus: "failed",
				ErrorCode:       "upgrade_required",
				ObsTimingWire: ObsTimingWire{
					HTTPErrorStatus: &st426,
					ConnectMs:       &connMs,
					DurationMs:      &durMs,
				},
			})
			svc.OnStdoutLine(hdr426)
			svc.OnStdoutLine(done426)
			_ = svc.Flush(ctx)

			if gotRecords := svc.turns.DistinctCount(); gotRecords != 0 {
				t.Fatalf("expected prewarm activeTurnRecord consumed after WS 426 turn_done, remaining=%d", gotRecords)
			}

			ch.advance(2 * time.Minute)
			svc.TriggerOwnerTick(ctx)
			reqs := ch.snapshotReqs()

			if gotConn := sumExportedOTLPCounter(t, reqs, "codex.websocket.connect", map[string]string{"success": "false", "reauth": "false"}); gotConn != 1 {
				t.Fatalf("codex.websocket.connect{success=false} = %d, want 1", gotConn)
			}
			if durCnt, durSum := sumExportedOTLPHistogram(t, reqs, "codex.websocket.connect.duration_ms", map[string]string{"success": "false", "reauth": "false"}); durCnt != 1 || durSum != 27 {
				t.Fatalf("codex.websocket.connect.duration_ms{success=false} = (cnt=%d, sum=%v), want (1, 27)", durCnt, durSum)
			}
			if gotReq := sumExportedOTLPCounter(t, reqs, "codex.websocket.request", nil); gotReq != 0 {
				t.Fatalf("prewarm WS 426 must emit 0 codex.websocket.request, got %d", gotReq)
			}
			if gotEv := sumExportedOTLPCounter(t, reqs, "codex.websocket.event", nil); gotEv != 0 {
				t.Fatalf("prewarm WS 426 must emit 0 codex.websocket.event, got %d", gotEv)
			}
			if turns := collectAnalyticsEventsByType(reqs, EventTurn); len(turns) != 0 {
				t.Fatalf("prewarm WS 426 must emit 0 codex_turn_event, got %v", turns)
			}
		})
	}
}

func TestWSHandshakeNon101FailuresEmitSingleConnectDurationAndZeroRequestOrStreamEvent(t *testing.T) {
	cases := []struct {
		name        string
		isPrewarm   bool
		emitHeaders bool
		status      int
		errCode     string
		connectMs   int64
	}{
		{
			name:        "prewarm_ws_502_headers_plus_turn_done",
			isPrewarm:   true,
			emitHeaders: true,
			status:      http.StatusBadGateway,
			errCode:     "http_502",
			connectMs:   41,
		},
		{
			name:        "normal_turn_ws_502_headers_plus_turn_done",
			isPrewarm:   false,
			emitHeaders: true,
			status:      http.StatusBadGateway,
			errCode:     "http_502",
			connectMs:   53,
		},
		{
			name:        "normal_turn_ws_403_headers_plus_turn_done",
			isPrewarm:   false,
			emitHeaders: true,
			status:      http.StatusForbidden,
			errCode:     "http_403",
			connectMs:   29,
		},
		{
			name:        "prewarm_ws_status_0_tcp_tls_dial_failure",
			isPrewarm:   true,
			emitHeaders: false,
			status:      0,
			errCode:     "transport_error",
			connectMs:   19,
		},
		{
			name:        "normal_turn_ws_status_0_tcp_tls_dial_failure",
			isPrewarm:   false,
			emitHeaders: false,
			status:      0,
			errCode:     "transport_error",
			connectMs:   23,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ch := newClusterHarness(t)
			svc := New(Config{Host: ch.baseHost, Clock: ch.clock, NodeID: "node-a"})
			defer func() { _ = svc.Shutdown(context.Background()) }()
			ctx := context.Background()
			tok := makeJWT(1700000100, 1900000100)
			ua := "codex-tui/0.180.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.180.0)"

			reqKind := "turn"
			turnID := "01970000-0000-7000-8000-000000009502"
			if tc.isPrewarm {
				reqKind = "prewarm"
				turnID = ""
			}
			wsPending := "wsp_" + tc.name
			out, err := svc.PrepareRequest(ctx, PrepareInput{
				PrepareInput: simstate.PrepareInput{
					AccountID:       7,
					SessionPoolSize: 4,
					TurnPoolSize:    5,
					LogicalThreadID: "thr-" + tc.name,
					TurnID:          turnID,
					RequestKind:     reqKind,
					PrepareTurnContext: simstate.PrepareTurnContext{
						TelemetryEnabled: true,
						IsPrewarm:        tc.isPrewarm,
						WebSocket:        true,
						WSPendingKey:     wsPending,
						Model:            "gpt-6.3-astra",
					},
				},
				TurnAuthInput: TurnAuthInput{AccessToken: tok, PlanType: "plus", UserAgent: ua, Originator: "codex-tui"},
			})
			if err != nil {
				t.Fatalf("PrepareRequest: %v", err)
			}

			if tc.emitHeaders {
				hdrObs, _ := json.Marshal(BridgeWireObservation{
					Kind:            ObsKindHeaders,
					Transport:       "ws",
					Status:          tc.status,
					AccountID:       7,
					WSPendingKey:    wsPending,
					ThreadID:        out.Meta.FinalThreadID,
					LogicalThreadID: "thr-" + tc.name,
					TurnID:          out.Meta.FinalTurnID,
					RequestKind:     reqKind,
				})
				svc.OnStdoutLine(hdrObs)
			}

			var httpErrPtr *int
			if tc.status >= 400 {
				st := tc.status
				httpErrPtr = &st
			}
			connMs := tc.connectMs
			durMs := tc.connectMs + 2
			doneObs, _ := json.Marshal(BridgeWireObservation{
				Kind:            ObsKindTurnDone,
				Transport:       "ws",
				Status:          tc.status,
				AccountID:       7,
				WSPendingKey:    wsPending,
				ThreadID:        out.Meta.FinalThreadID,
				LogicalThreadID: "thr-" + tc.name,
				TurnID:          out.Meta.FinalTurnID,
				RequestKind:     reqKind,
				CompletedStatus: "failed",
				ErrorCode:       tc.errCode,
				ObsTimingWire: ObsTimingWire{
					HTTPErrorStatus: httpErrPtr,
					ConnectMs:       &connMs,
					DurationMs:      &durMs,
				},
			})
			svc.OnStdoutLine(doneObs)
			_ = svc.Flush(ctx)
			ch.advance(2 * time.Minute)
			svc.TriggerOwnerTick(ctx)

			reqs := ch.snapshotReqs()
			if gotConnFalse := sumExportedOTLPCounter(t, reqs, "codex.websocket.connect", map[string]string{"success": "false", "reauth": "false"}); gotConnFalse != 1 {
				t.Fatalf("codex.websocket.connect{success=false} = %d, want 1", gotConnFalse)
			}
			if gotConnTrue := sumExportedOTLPCounter(t, reqs, "codex.websocket.connect", map[string]string{"success": "true"}); gotConnTrue != 0 {
				t.Fatalf("codex.websocket.connect{success=true} = %d, want 0", gotConnTrue)
			}
			if durCnt, durSum := sumExportedOTLPHistogram(t, reqs, "codex.websocket.connect.duration_ms", map[string]string{"success": "false", "reauth": "false"}); durCnt != 1 || durSum != float64(tc.connectMs) {
				t.Fatalf("codex.websocket.connect.duration_ms{success=false} = (cnt=%d, sum=%v), want (1, %d)", durCnt, durSum, tc.connectMs)
			}
			if gotWSReq := sumExportedOTLPCounter(t, reqs, "codex.websocket.request", nil); gotWSReq != 0 {
				t.Fatalf("unestablished WS handshake failure must emit 0 codex.websocket.request, got %d", gotWSReq)
			}
			if reqDurCnt, _ := sumExportedOTLPHistogram(t, reqs, "codex.websocket.request.duration_ms", nil); reqDurCnt != 0 {
				t.Fatalf("unestablished WS handshake failure must emit 0 codex.websocket.request.duration_ms, got %d", reqDurCnt)
			}
			if gotWSEv := sumExportedOTLPCounter(t, reqs, "codex.websocket.event", nil); gotWSEv != 0 {
				t.Fatalf("unestablished WS handshake failure must emit 0 codex.websocket.event, got %d", gotWSEv)
			}
		})
	}
}
