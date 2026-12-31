package account

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

func TestHubSettingsRoutesHostModePreservationAndDegradedMode(t *testing.T) {
	h := startAccountHarness(t)

	// 1. Unauthenticated rejected with 401; unconfigured returns 200 {configured:false, reachable:false} on GET
	//    and 400 hub_not_configured on PUT.
	if r := h.DoAs(0, http.MethodGet, HubSettingsRoutePath, nil, nil); r.GetStatus() != http.StatusUnauthorized {
		t.Fatalf("unauth GET /hub/settings = %d, want 401", r.GetStatus())
	}
	if r := h.DoAs(0, http.MethodPut, HubSettingsRoutePath, nil, map[string]any{}); r.GetStatus() != http.StatusUnauthorized {
		t.Fatalf("unauth PUT /hub/settings = %d, want 401", r.GetStatus())
	}

	h.settings.HubAPIKey = ""
	rUnconf := h.Do(http.MethodGet, HubSettingsRoutePath, nil, nil)
	if rUnconf.GetStatus() != http.StatusOK {
		t.Fatalf("unconfigured GET /hub/settings = %d %s", rUnconf.GetStatus(), rUnconf.GetBody())
	}
	var outUnconf HubSettingsRouteResponse
	mustData(t, rUnconf.GetBody(), &outUnconf)
	if outUnconf.Configured || outUnconf.Reachable || outUnconf.Settings != nil {
		t.Fatalf("expected configured=false, reachable=false, settings=nil, got %+v", outUnconf)
	}
	rPutUnconf := h.Do(http.MethodPut, HubSettingsRoutePath, nil, map[string]any{"session_pool_size": 8})
	if rPutUnconf.GetStatus() != http.StatusBadRequest || !strings.Contains(string(rPutUnconf.GetBody()), "hub_not_configured") {
		t.Fatalf("unconfigured PUT /hub/settings = %d %s, want 400 hub_not_configured", rPutUnconf.GetStatus(), rPutUnconf.GetBody())
	}

	// 2. Configured GET /hub/settings preserves configured_user_agent == "" (host-mode default)
	//    instead of freezing resolved user_agent!
	h.settings.HubAPIKey = "cxh_adm_super_secret_key"
	h.fetchFn = func(_ context.Context, in *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		if in.GetMethod() == http.MethodGet && strings.HasSuffix(in.GetUrl(), subhubclient.HubSettingsPath) {
			return &pluginv1.ExecutionHTTPResponse{
				Status: 200,
				Body: []byte(`{"data":{
					"originator": "codex_cli_rs",
					"default_originator": "codex_cli_rs",
					"configured_originator": "",
					"user_agent": "codex_cli_rs/0.180.0 (Ubuntu 24.04; x86_64) xterm-256color",
					"default_user_agent": "codex_cli_rs/0.180.0 (Ubuntu 24.04; x86_64) xterm-256color",
					"configured_user_agent": "",
					"session_pool_size": 12,
					"session_ttl_minutes": 90,
					"turn_pool_size": 16,
					"turn_ttl_minutes": 45,
					"native_websocket_enabled": false,
					"ws_max_connections": 32,
					"telemetry_enabled": false,
					"encrypted_rectify_enabled": true,
					"auto_reset_enabled": true,
					"auto_reset_threshold_dir": "lte",
					"auto_reset_days": 2.5,
					"auto_credits_enabled": true
				}}`),
			}, nil
		}
		return &pluginv1.ExecutionHTTPResponse{Status: 404}, nil
	}

	rGet := h.Do(http.MethodGet, HubSettingsRoutePath, nil, nil)
	if rGet.GetStatus() != http.StatusOK {
		t.Fatalf("GET /hub/settings = %d %s", rGet.GetStatus(), rGet.GetBody())
	}
	var outGet HubSettingsRouteResponse
	mustData(t, rGet.GetBody(), &outGet)
	if !outGet.Configured || !outGet.Reachable || outGet.Settings == nil ||
		outGet.Settings.UserAgent != "" ||
		outGet.Settings.Originator != "" ||
		outGet.Settings.SessionPoolSize != 12 ||
		outGet.Settings.TurnPoolSize != 16 ||
		outGet.Settings.NativeWebSocketEnabled ||
		outGet.Settings.WSMaxConnections != 32 ||
		outGet.Settings.TelemetryEnabled ||
		!outGet.Settings.AutoResetEnabled ||
		outGet.Settings.AutoResetThresholdDir != "lte" ||
		outGet.Settings.AutoResetDays != 2.5 ||
		!outGet.Settings.AutoCreditsEnabled {
		t.Fatalf("GET /hub/settings parsed view mismatch: %+v", outGet.Settings)
	}
	if h.svc.EffectiveRemoteSettings().EffectiveNativeWebSocket() {
		t.Fatal("expected EffectiveRemoteSettings() cache updated to native_websocket_enabled=false")
	}

	// 3. Unreachable Hub returns 200 {configured:true, reachable:false, warning:"..."} with secret redacted!
	h.fetchFn = func(_ context.Context, _ *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		return &pluginv1.ExecutionHTTPResponse{
			Status:         0,
			TransportError: "dial tcp: token cxh_adm_super_secret_key refused",
		}, nil
	}
	rDown := h.Do(http.MethodGet, HubSettingsRoutePath, nil, nil)
	if rDown.GetStatus() != http.StatusOK {
		t.Fatalf("degraded GET /hub/settings = %d %s, want 200", rDown.GetStatus(), rDown.GetBody())
	}
	var outDown HubSettingsRouteResponse
	mustData(t, rDown.GetBody(), &outDown)
	if !outDown.Configured || outDown.Reachable || outDown.Settings != nil ||
		outDown.Warning == "" || strings.Contains(outDown.Warning, "cxh_adm_super_secret_key") {
		t.Fatalf("unexpected degraded response or leaked secret: %+v", outDown)
	}

	// 4. PUT /hub/settings validates fields, pushes HubSettingsPayload(), updates cache, and returns 200.
	rBadPut := h.Do(http.MethodPut, HubSettingsRoutePath, nil, map[string]any{"turn_pool_size": 999})
	if rBadPut.GetStatus() != http.StatusBadRequest || !strings.Contains(string(rBadPut.GetBody()), "turn_pool_size") {
		t.Fatalf("expected 400 validation error on turn_pool_size=999, got %d %s", rBadPut.GetStatus(), rBadPut.GetBody())
	}

	var putBody gjson.Result
	h.fetchFn = func(_ context.Context, in *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		if in.GetMethod() == http.MethodPut && strings.HasSuffix(in.GetUrl(), subhubclient.HubSettingsPath) {
			putBody = gjson.ParseBytes(in.GetBody())
			return &pluginv1.ExecutionHTTPResponse{
				Status: 200,
				Body: []byte(`{"data":{
					"configured_user_agent": "Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64)",
					"configured_originator": "Codex Desktop",
					"session_pool_size": 8,
					"session_ttl_minutes": 60,
					"turn_pool_size": 10,
					"turn_ttl_minutes": 30,
					"native_websocket_enabled": true,
					"ws_max_connections": 16,
					"telemetry_enabled": true,
					"encrypted_rectify_enabled": true,
					"auto_reset_enabled": true,
					"auto_reset_threshold_dir": "gte",
					"auto_reset_days": 3.5,
					"auto_credits_enabled": false,
					"require_proxy": true
				}}`),
			}, nil
		}
		return &pluginv1.ExecutionHTTPResponse{Status: 500}, nil
	}
	rPutOK := h.Do(http.MethodPut, HubSettingsRoutePath, nil, map[string]any{
		"user_agent":                "Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64)",
		"originator":                "Codex Desktop",
		"session_pool_size":         8,
		"session_ttl_minutes":       60,
		"turn_pool_size":            10,
		"turn_ttl_minutes":          30,
		"native_websocket_enabled":  true,
		"ws_max_connections":        16,
		"telemetry_enabled":         true,
		"encrypted_rectify_enabled": true,
		"auto_reset_enabled":        true,
		"auto_reset_threshold_dir":  "gte",
		"auto_reset_days":           3.5,
		"auto_credits_enabled":      false,
		"require_proxy":             true,
	})
	if rPutOK.GetStatus() != http.StatusOK {
		t.Fatalf("PUT /hub/settings = %d %s", rPutOK.GetStatus(), rPutOK.GetBody())
	}
	var outPut HubSettingsRouteResponse
	mustData(t, rPutOK.GetBody(), &outPut)
	if !outPut.Reachable || outPut.Settings == nil ||
		outPut.Settings.Originator != "Codex Desktop" ||
		putBody.Get("originator").Str != "Codex Desktop" ||
		!putBody.Get("require_proxy").Bool() || outPut.Settings.RequireProxy == nil || !*outPut.Settings.RequireProxy ||
		!h.svc.EffectiveRemoteSettings().EffectiveNativeWebSocket() ||
		h.svc.AutomationDefaults().AutoResetDays != 3.5 {
		t.Fatalf("PUT /hub/settings state mismatch: resp=%+v putBody=%s", outPut.Settings, putBody.Raw)
	}
}

// A setting the request leaves out keeps the value codex-hub has, whichever way it was submitted.
func TestPartialSettingsKeepTheRest(t *testing.T) {
	h := startAccountHarness(t)
	h.settings.HubAPIKey = "cxh_adm_partial"
	const stored = `{"data":{"configured_user_agent":"ua/1","configured_originator":"orig","session_pool_size":4,"session_ttl_minutes":61,
		"turn_pool_size":5,"turn_ttl_minutes":31,"native_websocket_enabled":false,"ws_max_connections":7,"telemetry_enabled":false,
		"encrypted_rectify_enabled":false,"auto_reset_enabled":true,"auto_reset_threshold_dir":"lte","auto_reset_days":2.5,"auto_credits_enabled":true}}`
	var sent gjson.Result
	down := false
	h.fetchFn = func(_ context.Context, in *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		switch {
		case down:
			return &pluginv1.ExecutionHTTPResponse{Status: 503}, nil
		case in.GetMethod() == http.MethodPut:
			sent = gjson.ParseBytes(in.GetBody())
			return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte(`{}`)}, nil
		}
		return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte(stored)}, nil
	}
	const want = `{"auto_credits_enabled":true,"auto_reset_days":2.5,"auto_reset_enabled":true,"auto_reset_threshold_dir":"lte","encrypted_rectify_enabled":false,` +
		`"native_websocket":true,"native_websocket_enabled":true,"originator":"orig","session_pool_size":9,"session_ttl_minutes":61,"telemetry_enabled":false,` +
		`"turn_pool_size":5,"turn_ttl_minutes":31,"user_agent":"ua/1","ws_max_connections":7}`
	partial := map[string]any{"session_pool_size": 9, "native_websocket": true}

	if r := h.Do(http.MethodPut, HubSettingsRoutePath, nil, partial); r.GetStatus() != http.StatusOK || sent.Raw != want {
		t.Fatalf("PUT /hub/settings = %d %s\nsent %s\nwant %s", r.GetStatus(), r.GetBody(), sent.Raw, want)
	}
	sent = gjson.Result{}
	raw := []byte(`{"hub_base_url":"` + h.settings.HubBaseURL + `","hub_api_key":"cxh_adm_partial","session_pool_size":9,"native_websocket":true}`)
	st, _, err := persona.ParseAndValidateSettings(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.svc.ValidateAndPushRemoteSettings(context.Background(), raw, st); err != nil || sent.Raw != want {
		t.Fatalf("the plugin settings: %v\nsent %s\nwant %s", err, sent.Raw, want)
	}
	if eff := h.svc.EffectiveRemoteSettings(); eff.EffectiveTelemetryEnabled() || eff.SessionPoolSize != 9 {
		t.Errorf("cached settings %+v", eff)
	}

	// What the hub has is not known: nothing is sent.
	down, sent = true, gjson.Result{}
	if r := h.Do(http.MethodPut, HubSettingsRoutePath, nil, partial); r.GetStatus() < 500 || sent.Raw != "" {
		t.Errorf("hub down: %d %s, sent %s", r.GetStatus(), r.GetBody(), sent.Raw)
	}
}

// A codex-hub older than require_proxy refuses fields it does not know: it is not sent one that is
// off, and one that is on is not left out silently.
func TestRequireProxyIsSentToAHubThatHasIt(t *testing.T) {
	const old = `"session_pool_size":4,"telemetry_enabled":true`
	all := persona.DefaultSettings().HubSettingsPayload()
	for name, tc := range map[string]struct {
		hub       string
		submitted any // nil: left out
		want      string
	}{
		"off, unknown to the hub": {old, false, ""},
		"on, unknown to the hub":  {old, true, "true"},
		"left out, unknown":       {old, nil, ""},
		"off":                     {old + `,"require_proxy":true`, false, "false"},
		"on":                      {old + `,"require_proxy":false`, true, "true"},
		"left out":                {old + `,"require_proxy":true`, nil, "true"},
	} {
		t.Run(name, func(t *testing.T) {
			h := startAccountHarness(t)
			h.settings.HubAPIKey = "cxh_adm_old"
			var sent gjson.Result
			h.fetchFn = func(_ context.Context, in *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
				if in.GetMethod() == http.MethodPut {
					sent = gjson.ParseBytes(in.GetBody())
				}
				return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte(`{"data":{` + tc.hub + `}}`)}, nil
			}
			shown := h.Do(http.MethodGet, HubSettingsRoutePath, nil, nil)
			if got := gjson.GetBytes(shown.GetBody(), "data.settings.require_proxy").Exists(); got != strings.Contains(tc.hub, "require_proxy") {
				t.Errorf("shown %s", shown.GetBody())
			}
			body := maps.Clone(all)
			if tc.submitted != nil {
				body["require_proxy"] = tc.submitted
			}
			for range 2 {
				if r := h.Do(http.MethodPut, HubSettingsRoutePath, nil, body); r.GetStatus() != http.StatusOK || sent.Get("require_proxy").Raw != tc.want {
					t.Errorf("%d %s, sent %s", r.GetStatus(), r.GetBody(), sent.Raw)
				}
			}
			raw, _ := json.Marshal(body)
			st, _, err := persona.ParseAndValidateSettings(raw)
			if err != nil {
				t.Fatal(err)
			}
			st.HubBaseURL, st.HubAPIKey = h.settings.HubBaseURL, h.settings.HubAPIKey
			for range 2 {
				if err := h.svc.ValidateAndPushRemoteSettings(t.Context(), raw, st); err != nil || sent.Get("require_proxy").Raw != tc.want {
					t.Errorf("plugin settings: %v, sent %s", err, sent.Raw)
				}
			}
		})
	}
	if _, _, err := persona.ParseAndValidateSettings([]byte(`{"require_proxy":"yes"}`)); err == nil {
		t.Error("require_proxy takes a string")
	}
}

func TestAccountRemoteRouteFallbackAndValidateAndPushCredentials(t *testing.T) {
	h := startAccountHarness(t)
	ctx := context.Background()
	h.settings.HubAPIKey = "cxh_adm_acct_remote"

	h.sdk.Host.Accounts = map[int64]*pluginv1.Account{
		168: {
			Id:              168,
			Name:            "Disabled Remote Acct",
			Platform:        "openai",
			Type:            TypeOAuth,
			CredentialsJson: `{"account_api_key":"cxh_ak_secret_168","remote_account_id":9168}`,
			SettingsJson:    `{}`,
			Properties:      &pluginv1.AccountProperties{Status: "disabled"},
		},
		169: {
			Id:              169,
			Name:            "Self-Key Fallback Acct",
			Platform:        "openai",
			Type:            TypeDevice,
			CredentialsJson: `{"account_api_key":"cxh_ak_secret_169"}`,
			SettingsJson:    `{}`,
			Properties:      &pluginv1.AccountProperties{Status: "active"},
		},
	}

	// 1. POST /account/remote prefers GET /api/v1/accounts/<remoteID> with hub_api_key (works for disabled accounts!)
	//    and updates StoreHubBinding, StoreSubscription, credits, and policies[168]!
	h.fetchFn = func(_ context.Context, in *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		switch {
		case in.GetMethod() == http.MethodGet && in.GetUrl() == "https://hub.codex.test/api/v1/accounts/9168":
			if in.GetHeaders()["Authorization"] != "Bearer cxh_adm_acct_remote" ||
				in.GetHeaders()[persona.HubIdentity.HeaderVerifyKeyHash()] != subhubclient.NormalizeKeyHash("cxh_ak_secret_168") {
				return &pluginv1.ExecutionHTTPResponse{Status: 401}, nil
			}
			return &pluginv1.ExecutionHTTPResponse{
				Status: 200,
				Body: []byte(`{"data":{
					"id": 9168,
					"email": "disabled168@example.com",
					"plan_type": "pro",
					"chatgpt_account_id": "org-168",
					"token_expires_at": "2027-06-01T00:00:00Z",
					"subscription_active_until": "2027-07-01T00:00:00Z",
					"subscription_verified_at": "2026-12-28T00:00:00Z",
					"installation_id": "550E8400-E29B-41D4-A716-446655440000",
					"user_agent": "codex-tui/0.180.0 (Linux; x86_64) xterm",
					"originator": "codex-tui",
					"pin_user_agent_version": true,
					"auto_reset_mode": "on",
					"auto_reset_threshold_dir": "lte",
					"auto_reset_days": 1.5,
					"auto_credits_mode": "on",
					"credits_has_credits": true,
					"credits_balance": "42.50"
				}}`),
			}, nil
		case in.GetMethod() == http.MethodGet && in.GetUrl() == "https://hub.codex.test/api/v1/account/info":
			if in.GetHeaders()["Authorization"] != "Bearer cxh_ak_secret_169" {
				return &pluginv1.ExecutionHTTPResponse{Status: 401}, nil
			}
			return &pluginv1.ExecutionHTTPResponse{
				Status: 200,
				Body: []byte(`{"data":{
					"account_id": 9169,
					"email": "self169@example.com",
					"plan_type": "team",
					"user_agent": "",
					"originator": "",
					"pin_user_agent_version": false,
					"auto_reset_mode": "off",
					"auto_credits_mode": "inherit",
					"credits": {"has_credits": false, "unlimited": false, "balance": "0.00"}
				}}`),
			}, nil
		default:
			return &pluginv1.ExecutionHTTPResponse{Status: 404, Body: []byte(`{"error":{"code":"not_found"}}`)}, nil
		}
	}

	r168 := h.Do(http.MethodPost, AccountRemotePath, nil, map[string]any{"account_id": 168})
	if r168.GetStatus() != http.StatusOK {
		t.Fatalf("POST /account/remote (168) = %d %s", r168.GetStatus(), r168.GetBody())
	}
	var out168 AccountRemoteResponse
	mustData(t, r168.GetBody(), &out168)
	if !out168.Reachable || out168.Account == nil ||
		out168.Account.RemoteAccountID != 9168 ||
		out168.Account.Email != "disabled168@example.com" ||
		out168.Account.PlanType != "pro" ||
		out168.Account.InstallationID != "550e8400-e29b-41d4-a716-446655440000" ||
		out168.Account.Originator != "codex-tui" ||
		!out168.Account.PinUserAgentVersion ||
		out168.Account.AutoResetMode != "on" ||
		out168.Account.AutoResetThresholdDir != "lte" ||
		out168.Account.AutoResetDays == nil || *out168.Account.AutoResetDays != 1.5 ||
		out168.Account.AutoCreditsMode != "on" ||
		out168.Account.Credits == nil || out168.Account.Credits.Balance != "42.50" {
		t.Fatalf("unexpected RemoteAccountView 168: %+v", out168.Account)
	}
	pol168 := h.svc.ResolvePolicy(168)
	if !pol168.EffectiveAutoReset || pol168.EffectiveThresholdDir != "lte" || pol168.EffectiveDays != 1.5 || !pol168.EffectiveAutoCredits {
		t.Fatalf("expected ResolvePolicy(168) updated from /account/remote, got %+v", pol168)
	}
	subs168, _ := h.svc.LoadSubscriptions(ctx, []int64{168})
	if subs168["168"].Plan != "pro" || subs168["168"].ActiveUntil != "2027-07-01T00:00:00Z" {
		t.Fatalf("expected subscription cached from /account/remote, got %+v", subs168["168"])
	}

	// 2. Fallback to GET /api/v1/account/info when hub_api_key is empty (and verifies auto_reset_days:null JSON presence).
	h.settings.HubAPIKey = ""
	r169 := h.Do(http.MethodPost, AccountRemotePath, nil, map[string]any{"account_id": 169})
	if r169.GetStatus() != http.StatusOK {
		t.Fatalf("POST /account/remote fallback (169) = %d %s", r169.GetStatus(), r169.GetBody())
	}
	if !gjson.GetBytes(r169.GetBody(), "data.account.auto_reset_days").Exists() ||
		gjson.GetBytes(r169.GetBody(), "data.account.auto_reset_days").Type != gjson.Null {
		t.Fatalf("expected explicit auto_reset_days:null in JSON response, got %s", r169.GetBody())
	}
	bind169, ok169 := h.svc.LoadHubBinding(ctx, 169)
	if !ok169 || bind169.RemoteAccountID != 9169 {
		t.Fatalf("expected hub_binding backfilled to 9169 from /account/info, got %+v", bind169)
	}

	// 3. Degraded unreachable mode on /account/remote returns 200 {reachable:false} with secrets redacted.
	h.fetchFn = func(_ context.Context, _ *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		return &pluginv1.ExecutionHTTPResponse{Status: 502, Body: []byte(`{"error":"upstream failed for cxh_ak_secret_169"}`)}, nil
	}
	r169Down := h.Do(http.MethodPost, AccountRemotePath, nil, map[string]any{"account_id": 169})
	var out169Down AccountRemoteResponse
	mustData(t, r169Down.GetBody(), &out169Down)
	if r169Down.GetStatus() != http.StatusOK || out169Down.Reachable || strings.Contains(out169Down.Warning, "cxh_ak_secret_169") {
		t.Fatalf("expected degraded 200 with redacted secret, got status=%d %+v", r169Down.GetStatus(), out169Down)
	}

	// 4. ValidateAndPushCredentials pushes explicit remote edits, strips local JSON down to thin binding,
	//    supports Global identity reset (clear_client_identity=true), sends 0 PATCH on thin-only input,
	//    and surfaces hub_sync_failed on Hub errors!
	h.settings.HubAPIKey = "cxh_adm_acct_remote"
	var patches []gjson.Result
	var patchURLs []string
	var patchVerifyHashes []string
	failPatch := false
	h.fetchFn = func(_ context.Context, in *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		if in.GetMethod() == http.MethodGet && strings.HasSuffix(in.GetUrl(), subhubclient.HubAccountSelfPath) {
			if in.GetHeaders()["Authorization"] == "Bearer cxh_ak_push_1" {
				return &pluginv1.ExecutionHTTPResponse{
					Status: 200,
					Body:   []byte(`{"data":{"account_id":777}}`),
				}, nil
			}
			return &pluginv1.ExecutionHTTPResponse{Status: 401, Body: []byte(`{"error":{"code":"invalid_api_key"}}`)}, nil
		}
		if in.GetMethod() == http.MethodPatch {
			patchURLs = append(patchURLs, in.GetUrl())
			patchVerifyHashes = append(patchVerifyHashes, in.GetHeaders()[persona.HubIdentity.HeaderVerifyKeyHash()])
			patches = append(patches, gjson.ParseBytes(in.GetBody()))
			if failPatch {
				return &pluginv1.ExecutionHTTPResponse{
					Status: 500,
					Body:   []byte(`{"error":{"message":"db down for cxh_ak_push_1 and cxh_adm_acct_remote"}}`),
				}, nil
			}
			return &pluginv1.ExecutionHTTPResponse{
				Status: 200,
				Body:   []byte(`{"data":{"account_id":777}}`),
			}, nil
		}
		return &pluginv1.ExecutionHTTPResponse{Status: 404}, nil
	}

	// 4a. Explicit custom identity + installation_id + automation settings resolves authoritative self.ID=777
	//     and attaches X-Codex-Hub-Verify-Key-Hash on PATCH /api/v1/accounts/777!
	respPush := h.svc.ValidateAndPushCredentials(ctx, &pluginv1.ValidateCredentialsRequest{
		AccountType: TypeOAuth,
		CredentialsJson: `{
			"account_api_key": "cxh_ak_push_1",
			"email": "push@example.com",
			"plan_type": "pro",
			"installation_id": "550E8400-E29B-41D4-A716-446655440000",
			"user_agent": "Codex CLI/0.180.0 (Linux; x86_64) xterm",
			"originator": "Codex CLI",
			"pin_user_agent_version": true
		}`,
		SettingsJson: `{"auto_reset_mode":"on","auto_reset_threshold_dir":"gte","auto_reset_days":2.0,"auto_credits_mode":"off"}`,
	})
	if len(respPush.GetErrors()) != 0 {
		t.Fatalf("ValidateAndPushCredentials unexpected errors: %v", respPush.GetErrors())
	}
	if respPush.GetNormalizedCredentialsJson() != `{"account_api_key":"cxh_ak_push_1","remote_account_id":777}` ||
		respPush.GetNormalizedSettingsJson() != "{}" {
		t.Fatalf("expected thin normalized credentials + {}, got creds=%s settings=%s",
			respPush.GetNormalizedCredentialsJson(), respPush.GetNormalizedSettingsJson())
	}
	if len(patches) != 1 || patchURLs[0] != "https://hub.codex.test/api/v1/accounts/777" ||
		patchVerifyHashes[0] != subhubclient.NormalizeKeyHash("cxh_ak_push_1") ||
		patches[0].Get("installation_id").Str != "550e8400-e29b-41d4-a716-446655440000" ||
		patches[0].Get("originator").Str != "Codex CLI" ||
		!patches[0].Get("pin_user_agent_version").Bool() ||
		patches[0].Get("auto_reset_mode").Str != "on" ||
		patches[0].Get("auto_reset_days").Float() != 2.0 ||
		patches[0].Get("auto_credits_mode").Str != "off" {
		t.Fatalf("unexpected pushed patch payload: urls=%v hashes=%v patches=%v", patchURLs, patchVerifyHashes, patches)
	}

	// 4a-cross. Cross-account remote_account_id mismatch (cxh_ak_push_1 owns 777, caller submits 999)
	//           MUST fail with 400 validation error BEFORE sending any PATCH!
	patches = nil
	patchURLs = nil
	for _, crossReq := range []*pluginv1.ValidateCredentialsRequest{
		{
			AccountType:     TypeOAuth,
			CredentialsJson: `{"account_api_key":"cxh_ak_push_1","remote_account_id":999,"originator":"hijack"}`,
			SettingsJson:    `{"auto_reset_mode":"off"}`,
		},
		{
			AccountType:     TypeOAuth,
			CredentialsJson: `{"account_api_key":"cxh_ak_push_1","remote_account_id":999}`,
			SettingsJson:    `{}`,
		},
	} {
		respCross := h.svc.ValidateAndPushCredentials(ctx, crossReq)
		if len(respCross.GetErrors()) != 1 ||
			respCross.GetErrors()[0].GetField() != "remote_account_id" ||
			!strings.Contains(respCross.GetErrors()[0].GetMessage(), "remote_account_id does not match account_api_key") ||
			len(patches) != 0 {
			t.Fatalf("expected cross-account remote_account_id rejection with 0 PATCH calls, got errs=%+v patches=%d", respCross.GetErrors(), len(patches))
		}
	}

	// 4b. Explicit empty user_agent/originator switches back to Global mode (clear_client_identity=true) via admin /api/v1/accounts/777!
	patches = nil
	patchURLs = nil
	respClearID := h.svc.ValidateAndPushCredentials(ctx, &pluginv1.ValidateCredentialsRequest{
		AccountType: TypeOAuth,
		CredentialsJson: `{
			"account_api_key": "cxh_ak_push_1",
			"remote_account_id": 777,
			"user_agent": "",
			"originator": "",
			"pin_user_agent_version": false
		}`,
		SettingsJson: `{}`,
	})
	if len(respClearID.GetErrors()) != 0 || len(patches) != 1 ||
		patchURLs[0] != "https://hub.codex.test/api/v1/accounts/777" ||
		!patches[0].Get("clear_client_identity").Bool() {
		t.Fatalf("expected clear_client_identity PATCH to /api/v1/accounts/777, got err=%v urls=%v patches=%v",
			respClearID.GetErrors(), patchURLs, patches)
	}

	// 4c. Thin-only submission sends 0 PATCH requests!
	patches = nil
	respThin := h.svc.ValidateAndPushCredentials(ctx, &pluginv1.ValidateCredentialsRequest{
		AccountType:     TypeOAuth,
		CredentialsJson: `{"account_api_key":"cxh_ak_push_1","remote_account_id":777}`,
		SettingsJson:    `{}`,
	})
	if len(respThin.GetErrors()) != 0 || len(patches) != 0 ||
		respThin.GetNormalizedCredentialsJson() != "" || respThin.GetNormalizedSettingsJson() != "" {
		t.Fatalf("thin submission must send 0 PATCH and need 0 normalization: patches=%d resp=%+v", len(patches), respThin)
	}

	// 4c-new. First-time save of a freshly authorized OAuth/Device account whose identity stayed untouched ("Follow Global")
	//         MUST NOT emit a redundant PATCH or clear_client_identity that wipes the Linux · CLI persona codex-hub just assigned!
	origFetch := h.fetchFn
	h.fetchFn = func(reqCtx context.Context, in *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		if in.GetMethod() == http.MethodGet && strings.HasSuffix(in.GetUrl(), subhubclient.HubAccountSelfPath) {
			return &pluginv1.ExecutionHTTPResponse{
				Status: 200,
				Body: []byte(`{"data":{"account":{
					"account_id": 777,
					"installation_id": "550e8400-e29b-41d4-a716-446655440000",
					"user_agent": "codex-tui/0.180.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.180.0)",
					"originator": "codex-tui",
					"pin_user_agent_version": false
				}}}`),
			}, nil
		}
		return origFetch(reqCtx, in)
	}
	patches = nil
	for _, untouchedCreds := range []string{
		`{"account_api_key":"cxh_ak_push_1","remote_account_id":777,"email":"new@example.com","installation_id":"550E8400-E29B-41D4-A716-446655440000"}`,
		`{"account_api_key":"cxh_ak_push_1","remote_account_id":777,"installation_id":"550e8400-e29b-41d4-a716-446655440000","pin_user_agent_version":false}`,
		`{"account_api_key":"cxh_ak_push_1","remote_account_id":777,"installation_id":"550e8400-e29b-41d4-a716-446655440000","user_agent":"codex-tui/0.180.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.180.0)","originator":"codex-tui","pin_user_agent_version":false}`,
	} {
		respNew := h.svc.ValidateAndPushCredentials(ctx, &pluginv1.ValidateCredentialsRequest{
			AccountType:     TypeOAuth,
			CredentialsJson: untouchedCreds,
			SettingsJson:    `{}`,
		})
		if len(respNew.GetErrors()) != 0 || len(patches) != 0 ||
			respNew.GetNormalizedCredentialsJson() != `{"account_api_key":"cxh_ak_push_1","remote_account_id":777}` {
			t.Fatalf("first-time untouched save (%s) must send 0 PATCH and preserve remote Linux CLI identity: patches=%v resp=%+v",
				untouchedCreds, patches, respNew)
		}
	}
	// Editing that same account and explicitly clearing user_agent/originator to "" still sends clear_client_identity=true!
	respExplicitClear := h.svc.ValidateAndPushCredentials(ctx, &pluginv1.ValidateCredentialsRequest{
		AccountType:     TypeOAuth,
		CredentialsJson: `{"account_api_key":"cxh_ak_push_1","remote_account_id":777,"user_agent":"","originator":"","pin_user_agent_version":false}`,
		SettingsJson:    `{}`,
	})
	if len(respExplicitClear.GetErrors()) != 0 || len(patches) != 1 || !patches[0].Get("clear_client_identity").Bool() {
		t.Fatalf("explicit empty user_agent/originator on existing Linux CLI account must send clear_client_identity=true: patches=%v resp=%+v",
			patches, respExplicitClear)
	}
	h.fetchFn = origFetch
	patches = nil

	// 4d. Hub failure on explicit remote edit returns field error hub_sync_failed with secrets redacted!
	failPatch = true
	respFail := h.svc.ValidateAndPushCredentials(ctx, &pluginv1.ValidateCredentialsRequest{
		AccountType:     TypeOAuth,
		CredentialsJson: `{"account_api_key":"cxh_ak_push_1","remote_account_id":777}`,
		SettingsJson:    `{"auto_reset_mode":"on"}`,
	})
	if len(respFail.GetErrors()) != 1 ||
		respFail.GetErrors()[0].GetField() != "account_api_key" ||
		respFail.GetErrors()[0].GetCode() != "hub_sync_failed" ||
		strings.Contains(respFail.GetErrors()[0].GetMessage(), "cxh_ak_push_1") ||
		strings.Contains(respFail.GetErrors()[0].GetMessage(), "cxh_adm_acct_remote") {
		t.Fatalf("expected redacted hub_sync_failed error, got %+v", respFail.GetErrors())
	}
}

func TestNoPreSaveHubBindingPollutionAndReliableEventAckSafeDelete(t *testing.T) {
	h := startAccountHarness(t)
	ctx := context.Background()
	h.settings.HubAPIKey = "cxh_adm_events_guard"

	h.sdk.Host.Accounts = map[int64]*pluginv1.Account{
		42: {
			Id:              42,
			Name:            "Existing Account 42",
			Platform:        "openai",
			Type:            TypeOAuth,
			CredentialsJson: `{"account_api_key":"cxh_ak_original_42","remote_account_id":420}`,
			SettingsJson:    `{}`,
			Properties:      &pluginv1.AccountProperties{Status: "active"},
		},
		101: {
			Id:              101,
			Name:            "Renamed Account 101",
			Platform:        "openai",
			Type:            TypeOAuth,
			CredentialsJson: `{"account_api_key":"cxh_ak_101","remote_account_id":9101}`,
			SettingsJson:    `{}`,
			Properties:      &pluginv1.AccountProperties{Status: "active"},
		},
	}

	// 1. Pre-save browser modal routes (/auth/key/verify, /auth/codex/exchange, /auth/device/poll)
	//    MUST NOT write or overwrite hub_binding/<accountID> before the operator saves in sup2api!
	h.fetchFn = func(_ context.Context, in *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		switch {
		case strings.HasSuffix(in.GetUrl(), subhubclient.HubAccountInfoPath):
			return &pluginv1.ExecutionHTTPResponse{
				Status: 200,
				Body:   []byte(`{"data":{"account_id":999,"email":"modal@example.com","plan_type":"pro"}}`),
			}, nil
		case strings.HasSuffix(in.GetUrl(), HubOAuthCodexStartPath):
			return &pluginv1.ExecutionHTTPResponse{
				Status: 200,
				Body:   []byte(`{"data":{"session_id":"s-oauth-42","authorize_url":"https://auth.openai.com/oauth/authorize?state=st42"}}`),
			}, nil
		case strings.HasSuffix(in.GetUrl(), HubOAuthCodexExchangePath):
			return &pluginv1.ExecutionHTTPResponse{
				Status: 200,
				Body:   []byte(`{"data":{"account_api_key":"cxh_ak_modal_999","account":{"id":999,"email":"modal@example.com","plan_type":"pro"}}}`),
			}, nil
		case strings.HasSuffix(in.GetUrl(), HubOAuthDeviceStartPath):
			return &pluginv1.ExecutionHTTPResponse{
				Status: 200,
				Body:   []byte(`{"data":{"session_id":"s-dev-42","verification_url":"https://auth.openai.com/codex/device","user_code":"ABCD-1234","interval":5,"expires_in":900}}`),
			}, nil
		case strings.HasSuffix(in.GetUrl(), HubOAuthDevicePollPath):
			return &pluginv1.ExecutionHTTPResponse{
				Status: 200,
				Body:   []byte(`{"data":{"status":"done","account_api_key":"cxh_ak_modal_999","account":{"id":999,"email":"modal@example.com","plan_type":"pro"}}}`),
			}, nil
		default:
			return &pluginv1.ExecutionHTTPResponse{Status: 404}, nil
		}
	}

	if r := h.Do(http.MethodPost, KeyVerifyPath, nil, map[string]any{"account_id": 42, "account_api_key": "cxh_ak_modal_999"}); r.GetStatus() != http.StatusOK {
		t.Fatalf("key verify: %d %s", r.GetStatus(), r.GetBody())
	}
	if r := h.Do(http.MethodPost, "/auth/codex/start", nil, map[string]any{"account_id": 42}); r.GetStatus() != http.StatusOK {
		t.Fatalf("codex start: %d %s", r.GetStatus(), r.GetBody())
	}
	if r := h.Do(http.MethodPost, "/auth/codex/exchange", nil, map[string]any{
		"account_id":   42,
		"session_id":   "s-oauth-42",
		"callback_url": "http://127.0.0.1:1455/auth/callback?code=c42&state=st42",
	}); r.GetStatus() != http.StatusOK {
		t.Fatalf("codex exchange: %d %s", r.GetStatus(), r.GetBody())
	}
	if r := h.Do(http.MethodPost, "/auth/device/start", nil, map[string]any{"account_id": 42}); r.GetStatus() != http.StatusOK {
		t.Fatalf("device start: %d %s", r.GetStatus(), r.GetBody())
	}
	if r := h.Do(http.MethodPost, "/auth/device/poll", nil, map[string]any{"account_id": 42, "session_id": "s-dev-42"}); r.GetStatus() != http.StatusOK {
		t.Fatalf("device poll: %d %s", r.GetStatus(), r.GetBody())
	}
	if bind, polluted := h.svc.LoadHubBinding(ctx, 42); polluted {
		t.Fatalf("pre-save login routes polluted hub_binding/42 before Save: %+v", bind)
	}

	// 2. ProcessRawEvents partial ACK on retryable failure + safe deleteAccountFromHub (preserves hub_binding on 5xx/timeout,
	//    deletes on 2xx / 404 / 409 account_key_mismatch, and sends X-Codex-Hub-Verify-Key-Hash).
	h.svc.StoreHubBinding(ctx, 101, 9101, "cxh_ak_101")
	h.svc.StoreHubBinding(ctx, 102, 9102, "cxh_ak_102")
	h.svc.StoreHubBinding(ctx, 103, 9103, "cxh_ak_103")

	delete9102Status := int32(http.StatusServiceUnavailable)
	var seenCalls []string
	var seenVerifyHashes []string
	h.fetchFn = func(_ context.Context, in *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		seenCalls = append(seenCalls, in.GetMethod()+" "+in.GetUrl())
		seenVerifyHashes = append(seenVerifyHashes, in.GetHeaders()[persona.HubIdentity.HeaderVerifyKeyHash()])
		switch {
		case in.GetMethod() == http.MethodPatch && in.GetUrl() == "https://hub.codex.test/api/v1/accounts/9101":
			return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte(`{"data":{"id":9101}}`)}, nil
		case in.GetMethod() == http.MethodDelete && in.GetUrl() == "https://hub.codex.test/api/v1/accounts/9102":
			if delete9102Status == 0 {
				return &pluginv1.ExecutionHTTPResponse{TransportError: "dial timeout"}, nil
			}
			return &pluginv1.ExecutionHTTPResponse{Status: delete9102Status, Body: []byte(`{"error":{"code":"service_unavailable"}}`)}, nil
		case in.GetMethod() == http.MethodDelete && in.GetUrl() == "https://hub.codex.test/api/v1/accounts/9103":
			return &pluginv1.ExecutionHTTPResponse{Status: 409, Body: []byte(`{"error":{"code":"account_key_mismatch"}}`)}, nil
		default:
			return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte(`{"data":{}}`)}, nil
		}
	}

	batch := []*pluginv1.Event{
		{Id: 21, Type: EventAccountUpdated, PayloadJson: `{"account_id":101,"plugin_key":"codex","changed_fields":["name"]}`},
		{Id: 22, Type: EventAccountDeleted, PayloadJson: `{"account_id":102,"plugin_key":"codex"}`},
		{Id: 23, Type: EventAccountDeleted, PayloadJson: `{"account_id":103,"plugin_key":"codex"}`},
	}
	acked, err := h.svc.ProcessRawEvents(ctx, batch)
	if err == nil || acked != 21 {
		t.Fatalf("expected partial ack=21 with retryable error on event 22 (503), got acked=%d err=%v", acked, err)
	}
	if len(seenCalls) != 2 ||
		seenVerifyHashes[0] != subhubclient.NormalizeKeyHash("cxh_ak_101") ||
		seenVerifyHashes[1] != subhubclient.NormalizeKeyHash("cxh_ak_102") {
		t.Fatalf("expected event 23 skipped and verify-key-hash attached on 21 & 22: calls=%v hashes=%v", seenCalls, seenVerifyHashes)
	}
	if bind102, ok := h.svc.LoadHubBinding(ctx, 102); !ok || bind102.RemoteAccountID != 9102 {
		t.Fatalf("hub_binding/102 MUST NOT be deleted on transient 503 failure: ok=%v bind=%+v", ok, bind102)
	}

	// Transport timeout (status=0) on retry also preserves hub_binding/102!
	delete9102Status = 0
	ackedTimeout, errTimeout := h.svc.ProcessRawEvents(ctx, batch[1:])
	if errTimeout == nil || ackedTimeout != 0 {
		t.Fatalf("expected acked=0 with retryable error on transport timeout, got acked=%d err=%v", ackedTimeout, errTimeout)
	}
	if _, ok := h.svc.LoadHubBinding(ctx, 102); !ok {
		t.Fatal("hub_binding/102 MUST NOT be deleted on transport timeout")
	}

	// Recovery: 9102 returns 200 OK and 9103 returns 409 account_key_mismatch -> both complete and clear local hub_binding!
	delete9102Status = http.StatusOK
	ackedOK, errOK := h.svc.ProcessRawEvents(ctx, batch[1:])
	if errOK != nil || ackedOK != 23 {
		t.Fatalf("expected full recovery acked=23 err=nil, got acked=%d err=%v", ackedOK, errOK)
	}
	if _, ok := h.svc.LoadHubBinding(ctx, 102); ok {
		t.Fatal("expected hub_binding/102 deleted after 200 OK")
	}
	if _, ok := h.svc.LoadHubBinding(ctx, 103); ok {
		t.Fatal("expected hub_binding/103 deleted on terminal 409 account_key_mismatch")
	}
}

func TestRedactSecretsAndHubSyncProxyURLUserinfoScrubbing(t *testing.T) {
	raw := "dial http://u_http:pw_http@10.0.0.1:8080, https://u_tls:pw_tls@proxy.test:8443/v1, " +
		"socks5://u_s5:pw_s5@10.0.0.2:1080, socks5h://u_s5h:p@ss_s5h@10.0.0.3:1080, " +
		"and http://clean.example.com?email=alice@example.com with tok cxh_ak_top_secret"
	got := subhubclient.RedactSecrets(raw, "cxh_ak_top_secret")
	for _, want := range []string{
		"http://***@10.0.0.1:8080",
		"https://***@proxy.test:8443/v1",
		"socks5://***@10.0.0.2:1080",
		"socks5h://***@10.0.0.3:1080",
		"http://clean.example.com?email=alice@example.com",
		"[REDACTED]",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("RedactSecrets output %q missing expected fragment %q", got, want)
		}
	}
	for _, leak := range []string{"u_http", "pw_http", "u_tls", "pw_tls", "u_s5", "pw_s5", "u_s5h", "p@ss_s5h", "cxh_ak_top_secret"} {
		if strings.Contains(got, leak) {
			t.Fatalf("RedactSecrets leaked credential %q in %q", leak, got)
		}
	}

	// Verify hub_sync patchHubAccountChecked passes patch["proxy_url"] to formatHubWarning so neither
	// URL userinfo nor echoed user:pass credentials ever leak into plugin_event_cursors.last_error!
	h := startAccountHarness(t)
	ctx := context.Background()
	h.settings.HubAPIKey = "cxh_adm_proxy_redact"
	h.sdk.Host.Accounts = map[int64]*pluginv1.Account{
		505: {
			Id:              505,
			Name:            "Proxy Account 505",
			Platform:        "openai",
			Type:            TypeOAuth,
			CredentialsJson: `{"account_api_key":"cxh_ak_505_secret","remote_account_id":9505}`,
			SettingsJson:    `{}`,
			Properties:      &pluginv1.AccountProperties{Status: "active"},
			Proxy: &pluginv1.AccountProxy{
				Protocol: "socks5h",
				Host:     "198.51.100.55",
				Port:     1080,
				Username: "px_user_505",
				Password: "px_secret_pw_505",
			},
		},
	}
	h.fetchFn = func(_ context.Context, _ *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		return &pluginv1.ExecutionHTTPResponse{
			Status: 502,
			Body:   []byte(`{"error":{"message":"upstream proxy socks5h://px_user_505:px_secret_pw_505@198.51.100.55:1080 auth px_user_505:px_secret_pw_505 failed"}}`),
		}, nil
	}
	acked, syncErr := h.svc.ProcessRawEvents(ctx, []*pluginv1.Event{
		{Id: 77, Type: EventAccountUpdated, PayloadJson: `{"account_id":505,"plugin_key":"codex","changed_fields":["proxy"]}`},
	})
	if syncErr == nil || acked != 0 {
		t.Fatalf("expected retryable 502 error with acked=0, got acked=%d err=%v", acked, syncErr)
	}
	for _, leak := range []string{"px_user_505", "px_secret_pw_505", "cxh_adm_proxy_redact", "cxh_ak_505_secret"} {
		if strings.Contains(syncErr.Error(), leak) {
			t.Fatalf("hub_sync error leaked secret %q: %v", leak, syncErr)
		}
	}
}

// Saving the settings form of a hub that follows the built-in identity must not store the resolved
// originator / user_agent that GET /api/v1/settings reports as the effective values.
func TestHubSettingsRoundTripKeepsFollowingDefaultIdentity(t *testing.T) {
	h := startAccountHarness(t)
	h.settings.HubAPIKey = "cxh_adm_super_secret_key"
	const hubAnswer = `{"data":{
		"originator":"Codex Desktop","default_originator":"Codex Desktop","configured_originator":"",
		"user_agent":"Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) unknown","configured_user_agent":"",
		"default_user_agent":"Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) unknown","session_pool_size":4}}`
	var putBody gjson.Result
	h.fetchFn = func(_ context.Context, in *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		if in.GetMethod() == http.MethodPut {
			putBody = gjson.ParseBytes(in.GetBody())
		}
		return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte(hubAnswer)}, nil
	}

	form := map[string]any{}
	got := h.Do(http.MethodGet, HubSettingsRoutePath, nil, nil)
	if err := json.Unmarshal([]byte(gjson.GetBytes(got.GetBody(), "data.settings").Raw), &form); err != nil {
		t.Fatalf("GET /hub/settings = %d %s: %v", got.GetStatus(), got.GetBody(), err)
	}
	form["session_pool_size"] = 9
	if put := h.Do(http.MethodPut, HubSettingsRoutePath, nil, form); put.GetStatus() != http.StatusOK {
		t.Fatalf("PUT /hub/settings = %d %s", put.GetStatus(), put.GetBody())
	}
	for _, k := range []string{"originator", "user_agent"} {
		if v := putBody.Get(k); !v.Exists() || v.Str != "" {
			t.Errorf("%s sent to the hub = %s, want an explicit empty string", k, v.Raw)
		}
	}
	if putBody.Get("session_pool_size").Int() != 9 {
		t.Errorf("body sent to the hub = %s", putBody.Raw)
	}
}

// A 200 that is not the hub's settings (a wrong address behind a proxy page) is a failed load: answering
// reachable with defaults would let the console save them over the real settings.
func TestHubSettingsRejectsAnswerWithoutSettings(t *testing.T) {
	h := startAccountHarness(t)
	h.settings.HubAPIKey = "cxh_adm_super_secret_key"
	for _, body := range []string{`<html>welcome</html>`, `{"data":{}}`, `{"status":"ok"}`} {
		h.fetchFn = func(_ context.Context, _ *pluginv1.ExecutionHTTPRequest) (*pluginv1.ExecutionHTTPResponse, error) {
			return &pluginv1.ExecutionHTTPResponse{Status: 200, Body: []byte(body)}, nil
		}
		var out HubSettingsRouteResponse
		mustData(t, h.Do(http.MethodGet, HubSettingsRoutePath, nil, nil).GetBody(), &out)
		if !out.Configured || out.Reachable || out.Settings != nil || !strings.Contains(out.Warning, " / ") {
			t.Errorf("GET /hub/settings over %s = %+v, want unreachable with a bilingual warning", body, out)
		}
	}
}
