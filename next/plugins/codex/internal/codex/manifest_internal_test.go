package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest/check"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
)

func TestManifest090CoreValidationAndPermissions(t *testing.T) {
	dec := json.NewDecoder(bytes.NewReader(testManifest))
	dec.DisallowUnknownFields()
	var m manifest.Manifest
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("decode manifest.json: %v", err)
	}

	fields, _ := check.Fields(check.Validate(&m, collectPluginPackageFiles(t), check.ValidateOptions{Tooling: true}))
	for _, f := range fields {
		t.Errorf("check.Validate %s: %s (%s)", f.Field, f.Message, f.Code)
	}

	if m.Version != "0.9.11" || Version != "0.9.11" {
		t.Fatalf("manifest version = %q, plugin Version = %q, want 0.9.11", m.Version, Version)
	}
	wantEvents := []string{"account.created", "account.updated", "account.deleted"}
	if m.Events == nil || !slices.Equal(m.Events.Subscribe, wantEvents) {
		t.Fatalf("events.subscribe = %+v, want %v", m.Events, wantEvents)
	}
	for _, wantRoute := range []struct {
		method, path, perm string
	}{
		{"GET", DefaultAgentPath, "codex:manage"},
		{"GET", HubSettingsRoutePath, "codex:view"},
		{"PUT", HubSettingsRoutePath, "codex:manage"},
		{"POST", AccountRemotePath, "codex:view"},
	} {
		found := slices.ContainsFunc(m.Routes, func(r manifest.Route) bool {
			return r.Method == wantRoute.method && r.Path == wantRoute.path && r.Scope == "admin" && r.Permission == wantRoute.perm
		})
		if !found {
			t.Fatalf("expected %s %s (%s) in manifest.Routes: %+v", wantRoute.method, wantRoute.path, wantRoute.perm, m.Routes)
		}
	}
	if len(m.AccountTypes) != 2 || m.AccountTypes[0].ID != TypeOAuth || m.AccountTypes[1].ID != TypeDevice ||
		m.AccountTypes[0].AuthMethodLabel["en"] != "OAuth" || m.AccountTypes[0].AuthMethodLabel["zh"] != "OAuth" {
		t.Fatalf("accountTypes order/authMethodLabel = %+v, want codex_oauth (OAuth) first", m.AccountTypes)
	}
	for _, at := range m.AccountTypes {
		if at.Refresh != nil {
			t.Errorf("accountType %s must not declare core refresh in 0.9.0: %+v", at.ID, at.Refresh)
		}
		if len(at.UpstreamFields) != 0 {
			t.Errorf("accountType %s upstreamFields = %v, want []", at.ID, at.UpstreamFields)
		}
		if !slices.Equal(at.SettingsFields, []string{"auto_reset_mode", "auto_reset_threshold_dir", "auto_reset_days", "auto_credits_mode"}) {
			t.Errorf("accountType %s settingsFields = %v", at.ID, at.SettingsFields)
		}
		wantSensitive := []string{"account_api_key", "access_token", "refresh_token", "id_token"}
		if !slices.Equal(at.SensitiveFields, wantSensitive) {
			t.Errorf("accountType %s sensitiveFields = %v, want %v", at.ID, at.SensitiveFields, wantSensitive)
		}
		for _, retired := range []string{"gpt-5.6-sol", "gpt-5.6-terra", "gpt-5.5"} {
			if slices.Contains(at.DefaultModels, retired) {
				t.Errorf("accountType %s defaultModels must not contain retired %s: %v", at.ID, retired, at.DefaultModels)
			}
		}
		if len(at.Platforms) != 1 || !slices.Equal(at.Platforms[0].PassHeaders, PassHeaders) {
			t.Errorf("accountType %s passHeaders mismatch: %+v", at.ID, at.Platforms)
		}
	}
	if !strings.Contains(strings.ToLower(m.Description["en"]), "codex-hub") ||
		!strings.Contains(strings.ToLower(m.Description["zh"]), "codex-hub") {
		t.Fatalf("manifest descriptions must reference codex-hub: %v", m.Description)
	}
	if m.UI == nil || m.UI.Settings == nil ||
		!slices.Equal(m.UI.Settings.UpstreamFields, []string{"hub_base_url"}) ||
		len(m.UI.Settings.Secrets) != 1 || m.UI.Settings.Secrets[0].Path != "hub_api_key" {
		t.Fatalf("ui.settings = %+v, want upstreamFields=[hub_base_url] and secrets=[hub_api_key]", m.UI)
	}

	wantCaps := []string{
		manifest.CapPlatformAdapter,
		manifest.CapPlatformWebSocket,
		manifest.CapHTTPRoutes,
		manifest.CapAppEvents,
	}
	var gotCaps []string
	for _, c := range m.Capabilities {
		gotCaps = append(gotCaps, c.ID)
	}
	if !slices.Equal(gotCaps, wantCaps) {
		t.Fatalf("capabilities = %v, want %v", gotCaps, wantCaps)
	}
	if len(m.ExternalServices) != 0 {
		t.Fatalf("externalServices = %v, want empty", m.ExternalServices)
	}

	perms := make(map[string]manifest.HostPermission, len(m.HostPermissions))
	for _, hp := range m.HostPermissions {
		if hp.Reason["en"] == "" || hp.Reason["zh"] == "" {
			t.Errorf("hostPermission %s missing localized reason: %+v", hp.ID, hp.Reason)
		}
		perms[hp.ID] = hp
	}
	wantPerms := []string{
		"platform.register", "accounts.auto_state", "kv", "lock",
		"events", "routes.admin", "ui.native",
	}
	for _, reqPerm := range wantPerms {
		if _, ok := perms[reqPerm]; !ok {
			t.Errorf("missing hostPermission %q", reqPerm)
		}
	}
	for _, forbidden := range []string{"exec", "net.direct", "broadcast"} {
		if _, ok := perms[forbidden]; ok {
			t.Errorf("forbidden hostPermission %q still declared", forbidden)
		}
	}
	if len(perms) != len(wantPerms) {
		t.Fatalf("hostPermissions count = %d, want %d: %v", len(perms), len(wantPerms), perms)
	}

	p, err := New(testManifest)
	if err != nil {
		t.Fatal(err)
	}
	h := pluginsdktest.Start(t, p, pluginsdktest.Options{Manifest: testManifest})
	for _, c := range wantCaps {
		if !slices.Contains(h.Info.GetCapabilities(), c) {
			t.Errorf("registered runtime capability %s missing from %v", c, h.Info.GetCapabilities())
		}
	}
	if err := p.Configure(context.Background(), pluginsdk.Config{JSON: json.RawMessage(`{"hub_base_url":"198.51.100.10:18900","native_websocket_enabled":false}`)}); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if p.UpstreamWebSocket() {
		t.Fatal("expected UpstreamWebSocket() == false when native_websocket_enabled is false")
	}

	// ValidateSettings pushes explicit remote settings when Hub is configured and always normalizes local DB down to connection-only JSON!
	var pushedSettings []byte
	var gotMethods []string
	h.Host.SendPluginRequestFunc = func(_ context.Context, in *pluginv1.SendPluginRequestRequest) (*pluginv1.ExecutionHTTPResponse, error) {
		gotMethods = append(gotMethods, in.GetMethod()+" "+in.GetUrl())
		switch in.GetMethod() {
		case "PUT":
			pushedSettings = in.GetBody()
			return &pluginv1.ExecutionHTTPResponse{
				Status: 200,
				Body:   []byte(`{"data":{"native_websocket_enabled":false,"session_pool_size":16,"configured_user_agent":"","configured_originator":""}}`),
			}, nil
		case "GET":
			return &pluginv1.ExecutionHTTPResponse{
				Status: 200,
				Body:   []byte(`{"data":{"native_websocket_enabled":false,"session_pool_size":16,"configured_user_agent":"","configured_originator":""}}`),
			}, nil
		default:
			return &pluginv1.ExecutionHTTPResponse{Status: 404}, nil
		}
	}
	normCfg, vErr := p.ValidateSettings(context.Background(), pluginsdk.Config{
		JSON: json.RawMessage(`{"hub_base_url":" 198.51.100.10:18900/ ","hub_api_key":"cxh_adm_1","session_pool_size":16,"native_websocket_enabled":false}`),
	})
	if vErr != nil {
		t.Fatalf("ValidateSettings: %v", vErr)
	}
	if string(normCfg) != `{"hub_api_key":"cxh_adm_1","hub_base_url":"http://198.51.100.10:18900"}` {
		t.Fatalf("expected connection-only normalized JSON, got norm=%s", normCfg)
	}
	if preSize, _ := p.acct.EffectiveRemoteSettings().SessionPoolValues(); preSize == 16 {
		t.Fatalf("ValidateSettings on unsaved hub_base_url must NOT populate remoteSettings cache before Configure runs, got session_pool_size=%d", preSize)
	}

	// First Configure via harness allowlists the newly saved hub_base_url and flushes the deferred one-shot explicit push.
	var cfgMap map[string]any
	_ = json.Unmarshal(normCfg, &cfgMap)
	if err := h.Configure(cfgMap, nil); err != nil {
		t.Fatalf("h.Configure initial allowlist + flush: %v", err)
	}
	if len(pushedSettings) == 0 {
		t.Fatalf("expected deferred explicit remote settings pushed once hub_base_url was allowlisted")
	}
	if postSize, _ := p.acct.EffectiveRemoteSettings().SessionPoolValues(); postSize != 16 {
		t.Fatalf("expected remoteSettings cache populated after Configure flush, got session_pool_size=%d", postSize)
	}

	// Subsequent ValidateSettings on the already-allowlisted host pushes synchronously inside ValidateSettings!
	pushedSettings = nil
	if _, err := p.ValidateSettings(context.Background(), pluginsdk.Config{
		JSON: json.RawMessage(`{"hub_base_url":"http://198.51.100.10:18900","hub_api_key":"cxh_adm_1","session_pool_size":24}`),
	}); err != nil || len(pushedSettings) == 0 {
		t.Fatalf("expected synchronous PUT inside ValidateSettings on allowlisted host, err=%v pushed=%s", err, pushedSettings)
	}

	// Restart / normal Configure with thin connection-only JSON pulls remote settings (GET only, 0 PUT!) and reflects remote native_websocket_enabled=false!
	gotMethods = nil
	if err := h.Configure(cfgMap, nil); err != nil {
		t.Fatalf("Configure thin connection JSON: %v", err)
	}
	if len(gotMethods) != 1 || gotMethods[0] != "GET http://198.51.100.10:18900/api/v1/settings" {
		t.Fatalf("expected Configure to issue strictly 1 GET /api/v1/settings (0 PUT), got %v", gotMethods)
	}
	if p.UpstreamWebSocket() {
		t.Fatal("expected UpstreamWebSocket() == false pulled from remote codex-hub settings")
	}
}

func collectPluginPackageFiles(t *testing.T) map[string][]byte {
	t.Helper()
	rootDir := filepath.Clean("../..")
	files := map[string][]byte{}
	err := filepath.WalkDir(rootDir, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case p == rootDir:
			return nil
		case strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules" || d.Name() == "codex-hub":
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		case d.IsDir() || !d.Type().IsRegular() || strings.HasSuffix(p, ".go"):
			return nil
		}
		rel, err := filepath.Rel(rootDir, p)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(rel)] = b
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}
