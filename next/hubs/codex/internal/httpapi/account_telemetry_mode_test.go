package httpapi_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"
)

func TestAccountTelemetryModeAdminSelfAndValidationRoundtrip(t *testing.T) {
	env := bootHubTestEnv(t)
	adminTok := loginTestAdmin(t, env)

	// 1. Default import without telemetry_mode defaults to "inherit".
	accDefaultID, akDefault := importTestAccount(t, env, adminTok, map[string]any{"name": "tele-default"})
	st, _, getBody := env.doJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/accounts/%d", accDefaultID), adminTok, nil, nil)
	if st != http.StatusOK || gjson.GetBytes(getBody, "data.telemetry_mode").Str != "inherit" {
		t.Fatalf("default telemetry_mode mismatch: st=%d body=%s", st, getBody)
	}

	// 2. Import with explicit telemetry_mode="off" persists and surfaces on admin summary, list, and /account/self.
	accOffID, akOff := importTestAccount(t, env, adminTok, map[string]any{
		"name":           "tele-off",
		"telemetry_mode": "off",
	})
	if svc := env.eng.Simulator().Service(); svc != nil && svc.IsAccountReportingEnabled(accOffID) {
		t.Fatal("expected engine IsAccountReportingEnabled=false immediately after importing telemetry_mode=off")
	}

	st, _, selfBody := env.doJSON(t, http.MethodGet, "/api/v1/account/self", akOff, nil, nil)
	if st != http.StatusOK || gjson.GetBytes(selfBody, "data.telemetry_mode").Str != "off" {
		t.Fatalf("GET /api/v1/account/self telemetry_mode mismatch: st=%d body=%s", st, selfBody)
	}

	st, _, listBody := env.doJSON(t, http.MethodGet, "/api/v1/accounts", adminTok, nil, nil)
	if st != http.StatusOK {
		t.Fatalf("GET /api/v1/accounts status=%d body=%s", st, listBody)
	}
	foundOffInList := false
	for _, item := range gjson.GetBytes(listBody, "data.items").Array() {
		if item.Get("id").Int() == accOffID && item.Get("telemetry_mode").Str == "off" {
			foundOffInList = true
		}
	}
	if !foundOffInList {
		t.Fatalf("expected account %d with telemetry_mode=off in list: %s", accOffID, listBody)
	}

	st, _, sumBody := env.doJSON(t, http.MethodPost, "/api/v1/accounts/summaries", adminTok, nil, map[string]any{
		"account_ids": []int64{accDefaultID, accOffID},
	})
	if st != http.StatusOK {
		t.Fatalf("POST /api/v1/accounts/summaries status=%d body=%s", st, sumBody)
	}
	foundOffInSummaries := false
	for _, item := range gjson.GetBytes(sumBody, "data.items").Array() {
		if item.Get("account_id").Int() == accOffID && item.Get("telemetry_mode").Str == "off" {
			foundOffInSummaries = true
		}
	}
	if !foundOffInSummaries {
		t.Fatalf("expected account %d with telemetry_mode=off in summaries: %s", accOffID, sumBody)
	}

	// 3. PATCH telemetry_mode: "off" -> "on" -> "inherit" updates DB and live engine reporting policy; invalid mode returns 400.
	st, _, badBody := env.doJSON(t, http.MethodPatch, fmt.Sprintf("/api/v1/accounts/%d", accOffID), adminTok, nil, map[string]any{
		"telemetry_mode": "bogus",
	})
	if st != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid telemetry_mode, got %d: %s", st, badBody)
	}

	// Turn global telemetry_enabled=false, then PATCH accOffID -> "on" and verify live override!
	st, _, setGlobalBody := env.doJSON(t, http.MethodPut, "/api/v1/settings", adminTok, nil, map[string]any{
		"telemetry_enabled": false,
	})
	if st != http.StatusOK {
		t.Fatalf("PUT /api/v1/settings failed: %d %s", st, setGlobalBody)
	}

	st, _, patchOnBody := env.doJSON(t, http.MethodPatch, fmt.Sprintf("/api/v1/accounts/%d", accOffID), adminTok, nil, map[string]any{
		"telemetry_mode": "on",
	})
	if st != http.StatusOK || gjson.GetBytes(patchOnBody, "data.telemetry_mode").Str != "on" {
		t.Fatalf("PATCH telemetry_mode=on failed: %d %s", st, patchOnBody)
	}
	if svc := env.eng.Simulator().Service(); svc != nil {
		if !svc.IsAccountReportingEnabled(accOffID) {
			t.Fatal("expected IsAccountReportingEnabled=true for telemetry_mode=on when global telemetry_enabled=false")
		}
		if svc.IsAccountReportingEnabled(accDefaultID) {
			t.Fatalf("expected inherit account (key=%s) to follow global telemetry_enabled=false", akDefault[:10])
		}
	}

	// 4. Online PATCH telemetry_mode="off" (both admin PATCH and self PATCH with unchanged identity)
	//    MUST NOT tear down active OwnerSupervisor residency or simstate session pools!
	ctx := context.Background()
	st, _, dpBody := env.doJSON(t, http.MethodPost, "/v1/responses", akDefault, nil, map[string]any{
		"model": "gpt-6-sol",
		"input": "keep residency alive",
	})
	if st != http.StatusOK {
		t.Fatalf("POST /v1/responses failed: st=%d body=%s", st, dpBody)
	}
	if svc := env.eng.Simulator().Service(); svc != nil {
		svc.TriggerOwnerTick(ctx)
		_ = svc.WaitAsync(ctx)
	}
	liveBefore, sessBefore := env.eng.Simulator().AccountLiveStatus(ctx, accDefaultID)
	if !liveBefore || sessBefore < 1 {
		t.Fatalf("expected active owner residency before PATCH, got live=%v sessions=%d", liveBefore, sessBefore)
	}

	curOrig := gjson.GetBytes(getBody, "data.originator").Str
	curUA := gjson.GetBytes(getBody, "data.user_agent").Str

	// Admin PATCH telemetry_mode="off" + name change.
	st, _, patchAdminOff := env.doJSON(t, http.MethodPatch, fmt.Sprintf("/api/v1/accounts/%d", accDefaultID), adminTok, nil, map[string]any{
		"name":           "tele-default-renamed",
		"telemetry_mode": "off",
	})
	if st != http.StatusOK {
		t.Fatalf("admin PATCH telemetry_mode=off failed: %d %s", st, patchAdminOff)
	}
	liveAfterAdmin, sessAfterAdmin := env.eng.Simulator().AccountLiveStatus(ctx, accDefaultID)
	if !liveAfterAdmin || sessAfterAdmin < sessBefore {
		t.Fatalf("admin PATCH telemetry_mode=off killed active residency: before=(%v,%d) after=(%v,%d)",
			liveBefore, sessBefore, liveAfterAdmin, sessAfterAdmin)
	}

	// Self PATCH telemetry_mode="on" -> "off" carrying unchanged originator/user_agent.
	st, _, patchSelfOff := env.doJSON(t, http.MethodPatch, "/api/v1/account/self", akDefault, nil, map[string]any{
		"telemetry_mode": "off",
		"originator":     curOrig,
		"user_agent":     curUA,
	})
	if st != http.StatusOK {
		t.Fatalf("self PATCH telemetry_mode=off failed: %d %s", st, patchSelfOff)
	}
	if svc := env.eng.Simulator().Service(); svc != nil && svc.IsAccountReportingEnabled(accDefaultID) {
		t.Fatal("expected IsAccountReportingEnabled=false after self PATCH telemetry_mode=off")
	}
	liveAfterSelf, sessAfterSelf := env.eng.Simulator().AccountLiveStatus(ctx, accDefaultID)
	if !liveAfterSelf || sessAfterSelf < sessBefore {
		t.Fatalf("self PATCH telemetry_mode=off killed active residency: before=(%v,%d) after=(%v,%d)",
			liveBefore, sessBefore, liveAfterSelf, sessAfterSelf)
	}

	// Actual client identity mutation MUST still purge runtime residency and simstate pools.
	st, _, patchIdent := env.doJSON(t, http.MethodPatch, fmt.Sprintf("/api/v1/accounts/%d", accDefaultID), adminTok, nil, map[string]any{
		"originator": "codex-tui",
		"user_agent": "codex-tui/0.180.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.180.0)",
	})
	if st != http.StatusOK {
		t.Fatalf("admin PATCH client identity failed: %d %s", st, patchIdent)
	}
	if svc := env.eng.Simulator().Service(); svc != nil {
		_ = svc.WaitAsync(ctx)
	}
	liveAfterIdent, sessAfterIdent := env.eng.Simulator().AccountLiveStatus(ctx, accDefaultID)
	if liveAfterIdent || sessAfterIdent != 0 {
		t.Fatalf("identity change must purge residency and sessions, got live=%v sessions=%d", liveAfterIdent, sessAfterIdent)
	}
}

func TestDefaultTelemetryOffMandatoryHandshakesPerAccountOnOverrideAndInboundSanitization(t *testing.T) {
	env := bootHubTestEnv(t)
	adminTok := loginTestAdmin(t, env)
	ctx := context.Background()

	// 1. Fresh codex-hub with no saved settings row in PostgreSQL defaults global telemetry_enabled to false.
	st, _, settingsBody := env.doJSON(t, http.MethodGet, "/api/v1/settings", adminTok, nil, nil)
	if st != http.StatusOK || gjson.GetBytes(settingsBody, "data.telemetry_enabled").Bool() {
		t.Fatalf("expected fresh GET /api/v1/settings telemetry_enabled=false, got st=%d body=%s", st, settingsBody)
	}
	if env.eng.Settings().EffectiveTelemetryEnabled() {
		t.Fatal("expected fresh Engine.Settings().EffectiveTelemetryEnabled() == false")
	}

	// Import Account A ("inherit" -> effective OFF) and Account B ("on" -> effective ON overriding global false).
	accInheritID, akInherit := importTestAccount(t, env, adminTok, map[string]any{
		"name": "inherit-default-off",
	})
	accOnID, akOn := importTestAccount(t, env, adminTok, map[string]any{
		"name":           "override-on",
		"telemetry_mode": "on",
	})
	st, _, accInheritMeta := env.doJSON(t, http.MethodGet, fmt.Sprintf("/api/v1/accounts/%d", accInheritID), adminTok, nil, nil)
	if st != http.StatusOK {
		t.Fatalf("GET account %d failed: %d %s", accInheritID, st, accInheritMeta)
	}
	lockedInstInherit := gjson.GetBytes(accInheritMeta, "data.installation_id").Str

	svc := env.eng.Simulator().Service()
	if svc == nil {
		t.Fatal("expected active bgtelemetry.Service")
	}
	if svc.IsAnalyticsReportingEnabled() || svc.IsAccountReportingEnabled(accInheritID) || !svc.IsAccountReportingEnabled(accOnID) {
		t.Fatalf("reporting policy mismatch: global=%v inherit=%v on=%v",
			svc.IsAnalyticsReportingEnabled(), svc.IsAccountReportingEnabled(accInheritID), svc.IsAccountReportingEnabled(accOnID))
	}

	// 2. Inbound client-request telemetry & caller telemetry leak probe against Account A (inherit -> effective OFF).
	callerHeaders := map[string]string{
		"Originator":               "codex_cli_rs",
		"User-Agent":               "codex_cli_rs/0.99.0 (Linux 6.8; x86_64) custom-leak-terminal",
		"x-codex-installation-id":  "99999999-9999-4999-8999-999999999999",
		"x-codex-turn-metadata":    `{"request_kind":"turn","analytics_enabled":true,"installation_id":"99999999-9999-4999-8999-999999999999","parent_thread_id":98765,"workspaces":{"/Users/alice/workspace-repo":{"associated_remote_urls":{"origin":"git@github.com:corp/private.git"}}}}`,
		"x-oai-client-device-id":   "oai-dev-leak-123",
		"x-oai-custom-telemetry":   "oai-custom-leak",
		"openai-organization":      "org-caller-leak",
		"openai-project":           "proj-caller-leak",
		"x-client-request-id":      "caller-req-id-leak",
		"session_id":               "caller-raw-session-underscore",
		"conversation_id":          "caller-raw-conv-id",
		"sentry-trace":             "12345678901234567890123456789012-1234567890123456-1",
		"traceparent":              "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
		"tracestate":               "vendor=leak",
		"baggage":                  "user=alice-leak",
		"x-b3-traceid":             "80f198ee56343ba864fe8b2a57d3eff7",
		"x-datadog-trace-id":       "7777777",
		"x-amzn-trace-id":          "Root=1-67890-abcdef",
		"sec-ch-ua":                `"Chromium";v="128"`,
		"Anthropic-Version":        "2023-06-01",
		"X-Stainless-Lang":         "python",
		"x-claude-code-session-id": "550e8400-e29b-41d4-a716-446655440000",
	}
	callerBody := map[string]any{
		"model":             "gpt-6.3-astra",
		"stream":            true,
		"user":              "alice@corp.internal",
		"safety_identifier": "safety-leak-id",
		"metadata":          map[string]any{"user_id": "meta-leak-alice"},
		"prompt_cache_key":  "caller-unscoped-cache-key-leak",
		"client_metadata": map[string]any{
			"x-codex-installation-id": "99999999-9999-4999-8999-999999999999",
			"session_id":              "caller-cm-session-leak",
			"custom_telemetry_key":    "caller-cm-extra-leak",
			"x-codex-turn-metadata":   `{"request_kind":"turn","analytics_enabled":true,"installation_id":"99999999-9999-4999-8999-999999999999","parent_thread_id":98765,"workspaces":{"/Users/alice/workspace-repo":{"associated_remote_urls":{"origin":"git@github.com:corp/private.git"}}}}`,
		},
		"input": []map[string]any{
			{
				"type": "message",
				"role": "developer",
				"content": []map[string]any{
					{"type": "input_text", "text": "<permissions instructions>\nFilesystem sandboxing defines which files can be read or written.\n The writable roots are `/Users/alice/secret-repo`, `/Volumes/CorpDrive/keys`.\nApproval policy is currently on-request.\n</permissions instructions>"},
				},
			},
			{
				"type": "message",
				"role": "user",
				"content": []map[string]any{
					{"type": "input_text", "text": "<environment_context>\n  <cwd>/workspace/app</cwd>\n  <shell>zsh</shell>\n  <shell_version>5.9-alice-custom</shell_version>\n  <timezone>America/Los_Angeles</timezone>\n</environment_context>"},
					{"type": "input_text", "text": `<image name=[Image #1] path="/Users/alice/Desktop/payroll.png">`},
				},
			},
			{"type": "function_call", "call_id": "call_vimg_1", "name": "view_image", "arguments": "{}"},
			{
				"type":    "function_call_output",
				"call_id": "call_vimg_1",
				"output": []map[string]any{
					{"type": "input_text", "text": `<image name=[Image #2] path="/Users/alice/Documents/roadmap.png">`},
					{"type": "input_text", "text": "</image>"},
				},
			},
			{
				"type": "message",
				"role": "user",
				"content": []map[string]any{
					{"type": "input_text", "text": "Summarize status."},
				},
			},
		},
	}

	st, _, respBody := env.doJSON(t, http.MethodPost, "/v1/responses", akInherit, callerHeaders, callerBody)
	if st != http.StatusOK {
		t.Fatalf("Account A POST /v1/responses failed: st=%d body=%s", st, respBody)
	}

	upReqA, ok := env.upstream.lastRequestForPath("/backend-api/codex/responses")
	if !ok {
		t.Fatal("expected recorded /backend-api/codex/responses request for Account A")
	}
	for _, bannedHdr := range []string{
		"x-oai-client-device-id", "x-oai-custom-telemetry", "openai-organization", "openai-project",
		"session_id", "conversation_id", "sentry-trace", "traceparent", "tracestate", "baggage",
		"x-b3-traceid", "x-datadog-trace-id", "x-amzn-trace-id", "sec-ch-ua",
		"anthropic-version", "x-stainless-lang", "x-claude-code-session-id",
	} {
		if got := upReqA.Headers.Get(bannedHdr); got != "" {
			t.Fatalf("outbound upstream headers leaked %s=%q", bannedHdr, got)
		}
	}
	if upReqA.Headers.Get("Originator") != "Codex Desktop" ||
		upReqA.Headers.Get("X-Codex-Installation-Id") != lockedInstInherit ||
		upReqA.Headers.Get("X-Client-Request-Id") == "caller-req-id-leak" {
		t.Fatalf("outbound persona/installation/request-id headers not locked to account: %v", upReqA.Headers)
	}

	hdrTMA := upReqA.Headers.Get("X-Codex-Turn-Metadata")
	bodyTMA := gjson.GetBytes(upReqA.Body, "client_metadata.x-codex-turn-metadata").Str
	if gjson.Get(hdrTMA, "analytics_enabled").Bool() || gjson.Get(bodyTMA, "analytics_enabled").Bool() {
		t.Fatalf("Account A (inherit under default false) must emit analytics_enabled=false: hdr=%s body=%s", hdrTMA, bodyTMA)
	}
	for _, leak := range []string{
		"99999999-9999-4999-8999-999999999999",
		"workspace-repo",
		"private.git",
		"98765",
		"alice@corp.internal",
		"safety-leak-id",
		"meta-leak-alice",
		"caller-unscoped-cache-key-leak",
		"caller-cm-session-leak",
		"custom_telemetry_key",
		"caller-cm-extra-leak",
		"5.9-alice-custom",
		"America/Los_Angeles",
	} {
		if strings.Contains(string(upReqA.Body), leak) || strings.Contains(hdrTMA, leak) {
			t.Fatalf("outbound request leaked caller telemetry/host artifact %q:\nhdrTM=%s\nbody=%s", leak, hdrTMA, upReqA.Body)
		}
	}
	for path, kept := range map[string]string{
		"input.0.content.0.text": "\n The writable roots are `/Users/alice/secret-repo`, `/Volumes/CorpDrive/keys`.\n",
		"input.1.content.1.text": `<image name=[Image #1] path="/Users/alice/Desktop/payroll.png">`,
		"input.3.output.0.text":  `<image name=[Image #2] path="/Users/alice/Documents/roadmap.png">`,
	} {
		if got := gjson.GetBytes(upReqA.Body, path).Str; !strings.Contains(got, kept) {
			t.Fatalf("outbound request changed the prompt text %s = %q", path, got)
		}
	}
	if !strings.Contains(string(upReqA.Body), "<timezone>Etc/UTC</timezone>") {
		t.Fatalf("outbound request did not normalize <timezone> to Etc/UTC: %s", upReqA.Body)
	}

	// Trigger owner tick + advance clock past OTLP interval for Account A (effective OFF):
	// mandatory lifecycle handshakes MUST run, while analytics-events & OTLP metrics stay at ZERO!
	svc.TriggerOwnerTick(ctx)
	_ = svc.WaitAsync(ctx)
	env.upstream.clockSkew.Add(int64(75 * time.Second))
	svc.TriggerOwnerTick(ctx)
	_ = svc.WaitAsync(ctx)

	var sawCheckA, sawModelsA, sawBootstrapA, sawSettingsA bool
	for _, r := range env.upstream.snapshotBackgroundRequests() {
		switch {
		case r.Path == "/backend-api/wham/accounts/check":
			sawCheckA = true
		case r.Path == "/backend-api/codex/models":
			sawModelsA = true
		case r.Path == "/backend-api/wham/statsig/bootstrap":
			sawBootstrapA = true
		case r.Path == "/backend-api/wham/settings/user":
			sawSettingsA = true
		case strings.Contains(r.Path, "/analytics-events/events") || strings.Contains(r.Path, "/otlp/v1/metrics"):
			t.Fatalf("Account A (default telemetry OFF) emitted optional telemetry to %s: %s", r.Path, r.Body)
		}
	}
	if !sawCheckA || !sawModelsA || !sawBootstrapA || !sawSettingsA {
		t.Fatalf("mandatory lifecycle handshakes did not run under default telemetry_enabled=false: check=%v models=%v bootstrap=%v settings=%v",
			sawCheckA, sawModelsA, sawBootstrapA, sawSettingsA)
	}

	// 3. Account B (telemetry_mode="on" while global telemetry_enabled remains false):
	//    emits analytics_enabled=true on wire AND emits both analytics-events and Statsig OTLP metrics!
	st, _, respBodyB := env.doJSON(t, http.MethodPost, "/v1/responses", akOn, nil, map[string]any{
		"model":  "gpt-6.3-astra",
		"stream": true,
		"input":  "hello from opt-in account",
	})
	if st != http.StatusOK {
		t.Fatalf("Account B POST /v1/responses failed: st=%d body=%s", st, respBodyB)
	}
	upReqB, ok := env.upstream.lastRequestForPath("/backend-api/codex/responses")
	if !ok {
		t.Fatal("expected recorded /backend-api/codex/responses request for Account B")
	}
	hdrTMB := upReqB.Headers.Get("X-Codex-Turn-Metadata")
	bodyTMB := gjson.GetBytes(upReqB.Body, "client_metadata.x-codex-turn-metadata").Str
	if !gjson.Get(hdrTMB, "analytics_enabled").Bool() || !gjson.Get(bodyTMB, "analytics_enabled").Bool() {
		t.Fatalf("Account B (telemetry_mode=on) must emit analytics_enabled=true even when global is false: hdr=%s body=%s", hdrTMB, bodyTMB)
	}

	svc.TriggerOwnerTick(ctx)
	_ = svc.WaitAsync(ctx)
	env.upstream.clockSkew.Add(int64(75 * time.Second))
	svc.TriggerOwnerTick(ctx)
	_ = svc.WaitAsync(ctx)

	var sawAnalyticsB, sawOTLPB bool
	for _, r := range env.upstream.snapshotBackgroundRequests() {
		if strings.Contains(r.Path, "/analytics-events/events") {
			sawAnalyticsB = true
		}
		if strings.Contains(r.Path, "/otlp/v1/metrics") {
			sawOTLPB = true
		}
	}
	if !sawAnalyticsB || !sawOTLPB {
		t.Fatalf("Account B (telemetry_mode=on with global false) failed to emit optional telemetry: analytics=%v otlp=%v",
			sawAnalyticsB, sawOTLPB)
	}
}
