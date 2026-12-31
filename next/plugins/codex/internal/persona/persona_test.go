package persona

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

func TestPersonaPackageStrictDependencyDAG(t *testing.T) {
	allowedNonStd := map[string]bool{
		"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim": true,
		"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/fieldcheck":         true,
		"github.com/Sub2API-Devs/sup2api/next/subhub-client":                    true,
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	fset := token.NewFileSet()
	checked := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		checked++
		f, err := parser.ParseFile(fset, filepath.Clean(name), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("ParseFile(%s): %v", name, err)
		}
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			if p == "os/exec" {
				t.Fatalf("%s imports forbidden os/exec", name)
			}
			if strings.Contains(p, ".") && !allowedNonStd[p] {
				t.Fatalf("%s imports forbidden dependency %q", name, p)
			}
		}
	}
	if checked == 0 {
		t.Fatal("expected production files in internal/persona")
	}
}

func TestNormalizeBaseURLAndParseSettings(t *testing.T) {
	urlCases := []struct {
		in, want string
		wantErr  bool
	}{
		{"", "", false},
		{"   ", "", false},
		{"198.51.100.10:18900", "http://198.51.100.10:18900", false},
		{" 127.0.0.1:18900/ ", "http://127.0.0.1:18900", false},
		{"[::1]:18900", "http://[::1]:18900", false},
		{"127.0.0.1", "http://127.0.0.1", false},
		{"localhost", "http://localhost", false},
		{"hub.localhost", "http://hub.localhost", false},
		{"codex-hub.internal:18900", "http://codex-hub.internal:18900", false},
		{"chagpt-backend.prophey.ai", "https://chagpt-backend.prophey.ai", false},
		{" chagpt-backend.prophey.ai/sub/ ", "https://chagpt-backend.prophey.ai/sub", false},
		{"HTTPS://Codex-Hub.Example.COM:8443/sub/", "https://Codex-Hub.Example.COM:8443/sub", false},
		{"ftp://127.0.0.1:18900", "", true},
		{"http://user:pass@127.0.0.1:18900", "", true},
		{"http://127.0.0.1:99999", "", true},
		{"http://127.0.0.1:18900?x=1", "", true},
		{"http://127.0.0.1:18900#frag", "", true},
		{"127.0.0.1 :18900", "", true},
	}
	for _, tc := range urlCases {
		got, err := NormalizeBaseURL(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Fatalf("NormalizeBaseURL(%q) = %q, expected error", tc.in, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Fatalf("NormalizeBaseURL(%q) = (%q, %v), want (%q, nil)", tc.in, got, err, tc.want)
		}
	}

	s, norm, err := ParseAndValidateSettings([]byte(`{}`))
	if err != nil || norm != nil || !s.EffectiveNativeWebSocket() {
		t.Fatalf("empty settings: s=%+v norm=%s err=%v", s, norm, err)
	}

	// Bare host:port normalizes to http://host:port so SettingsAddressHosts and URL building both succeed.
	sNorm, normJSON, err := ParseAndValidateSettings([]byte(`{
		"hub_base_url": " 198.51.100.10:18900/ ",
		"hub_api_key": " cxh_adm_123456 ",
		"native_websocket_enabled": false
	}`))
	if err != nil {
		t.Fatalf("ParseAndValidateSettings: %v", err)
	}
	if sNorm.HubBaseURL != "http://198.51.100.10:18900" || sNorm.HubAPIKey != "cxh_adm_123456" || sNorm.EffectiveNativeWebSocket() {
		t.Fatalf("normalized settings mismatch: %+v", sNorm)
	}
	if !strings.Contains(string(normJSON), `"hub_base_url":"http://198.51.100.10:18900"`) {
		t.Fatalf("expected normalized JSON with http:// scheme, got %s", normJSON)
	}

	// Legacy 0.8.x settings stored in plugins.config_enc (e.g. {"native_websocket": false, "user_agent": "..."})
	// map native_websocket -> native_websocket_enabled while preserving all 0.8.15 wire/pool settings!
	sLegacy, legacyNorm, err := ParseAndValidateSettings([]byte(`{
		"native_websocket": false,
		"user_agent": "Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)",
		"originator": "Codex Desktop",
		"session_pool_size": 12,
		"session_ttl_minutes": 180,
		"turn_pool_size": 128,
		"turn_ttl_minutes": 30,
		"ws_max_connections": 64,
		"telemetry_enabled": false,
		"encrypted_rectify_enabled": false
	}`))
	if err != nil {
		t.Fatalf("legacy 0.8.x settings failed validation: %v", err)
	}
	if sLegacy.EffectiveNativeWebSocket() ||
		sLegacy.SessionPoolSize != 12 || sLegacy.SessionTTLMinutes != 180 ||
		sLegacy.TurnPoolSize != 128 || sLegacy.TurnTTLMinutes != 30 ||
		sLegacy.WSMaxConnections != 64 ||
		sLegacy.EffectiveTelemetryEnabled() || sLegacy.EffectiveEncryptedRectifyEnabled() ||
		!strings.Contains(string(legacyNorm), `"user_agent"`) ||
		strings.Contains(string(legacyNorm), `"native_websocket":`) {
		t.Fatalf("legacy settings migration mismatch: s=%+v norm=%s", sLegacy, legacyNorm)
	}
	defAg := DefaultSettings().ResolveDefaultAgent()
	wantLinuxUA := "codex-tui/0.180.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.180.0)"
	if DefaultOriginator != "codex-tui" || DefaultUserAgent != wantLinuxUA {
		t.Fatalf("built-in default identity = (%q, %q), want (%q, %q)", DefaultUserAgent, DefaultOriginator, wantLinuxUA, "codex-tui")
	}
	if IsLegacyDefaultUserAgent(DefaultUserAgent) {
		t.Fatalf("IsLegacyDefaultUserAgent(%q) = true, want false", DefaultUserAgent)
	}
	if defAg.UserAgent != DefaultUserAgent || defAg.Originator != DefaultOriginator {
		t.Fatalf("ResolveDefaultAgent() = %+v, want (%q, %q)", defAg, DefaultUserAgent, DefaultOriginator)
	}
	hubPayload := sLegacy.HubSettingsPayload()
	if hubPayload["turn_pool_size"] != 128 || hubPayload["native_websocket_enabled"] != false || hubPayload["telemetry_enabled"] != false {
		t.Fatalf("HubSettingsPayload() mismatch: %+v", hubPayload)
	}

	refused := []struct{ raw, field, code string }{
		{`[1]`, "", "invalid_json"},
		{`null`, "", "invalid_json"},
		{`{"unknown_key":"x"}`, "unknown_key", "unknown"},
		{`{"hub_base_url":"ftp://hub.local"}`, "hub_base_url", "invalid_url"},
		{`{"hub_api_key":"bad key"}`, "hub_api_key", "pattern"},
		{`{"hub_api_key":"bad\nkey"}`, "hub_api_key", "pattern"},
		{`{"native_websocket_enabled":"true"}`, "native_websocket_enabled", "type"},
		{`{"turn_pool_size":129}`, "turn_pool_size", "maximum"},
		{`{"user_agent":"bad\nua"}`, "user_agent", "pattern"},
	}
	for _, tc := range refused {
		_, _, err := ParseAndValidateSettings([]byte(tc.raw))
		fe, ok := pluginsdk.AsFieldErrors(err)
		if !ok || len(fe) != 1 || fe[0].GetField() != tc.field || fe[0].GetCode() != tc.code {
			t.Fatalf("%s: got err=%v (fe=%v), want field=%q code=%q", tc.raw, err, fe, tc.field, tc.code)
		}
	}
}

func TestResolveAgentOriginatorUserAgentCoherenceAndInstallationPresets(t *testing.T) {
	const winDesktopUA = "Codex Desktop/0.180.0 (Windows 10.0.26100; x86_64) unknown (Codex Desktop; 26.1215.22330)"
	const instID = "550e8400-e29b-41d4-a716-446655440099"
	wantInstOrig, wantInstUA := DefaultLinuxClientIdentity(instID)

	cases := []struct {
		name     string
		acctUA   string
		acctOrig string
		pinned   bool
		setUA    string
		setOrig  string
		instID   string
		wantUA   string
		wantOrig string
	}{
		{
			name:     "unset identity without installationID uses Linux CLI preset 0",
			wantUA:   DefaultUserAgent,
			wantOrig: TUIOriginator,
		},
		{
			name:     "unset identity with installationID derives deterministic Linux CLI preset",
			instID:   instID,
			wantUA:   wantInstUA,
			wantOrig: wantInstOrig,
		},
		{
			name:     "account explicit Codex Desktop originator without user_agent pairs macOS Desktop UA",
			acctOrig: DesktopOriginator,
			instID:   instID,
			wantUA:   DefaultDesktopUserAgent,
			wantOrig: DesktopOriginator,
		},
		{
			name:     "settings explicit Codex Desktop originator without user_agent pairs macOS Desktop UA",
			setOrig:  DesktopOriginator,
			instID:   instID,
			wantUA:   DefaultDesktopUserAgent,
			wantOrig: DesktopOriginator,
		},
		{
			name:     "account explicit codex-tui originator without user_agent overrides global Desktop coherently",
			acctOrig: TUIOriginator,
			setUA:    DefaultDesktopUserAgent,
			setOrig:  DesktopOriginator,
			instID:   instID,
			wantUA:   wantInstUA,
			wantOrig: TUIOriginator,
		},
		{
			name:     "account explicit Codex Desktop originator without user_agent overrides global Linux CLI coherently",
			acctOrig: DesktopOriginator,
			setUA:    DefaultUserAgent,
			setOrig:  TUIOriginator,
			wantUA:   DefaultDesktopUserAgent,
			wantOrig: DesktopOriginator,
		},
		{
			name:     "account explicit Codex Desktop originator reuses matching global Windows Desktop UA",
			acctOrig: DesktopOriginator,
			setUA:    winDesktopUA,
			setOrig:  DesktopOriginator,
			wantUA:   winDesktopUA,
			wantOrig: DesktopOriginator,
		},
		{
			name:     "explicit codex_exec originator without user_agent pairs official codex_exec UA",
			acctOrig: "codex_exec",
			wantUA:   "codex_exec/0.180.0 (Ubuntu 24.4.0; x86_64) dumb",
			wantOrig: "codex_exec",
		},
		{
			name:     "explicit Codex CLI originator without user_agent pairs coherent Codex CLI UA",
			acctOrig: "Codex CLI",
			wantUA:   "Codex CLI/0.180.0 (Ubuntu 24.4.0; x86_64) xterm-256color (Codex CLI; 0.180.0)",
			wantOrig: "Codex CLI",
		},
		{
			name:     "explicit codex_atlas originator without user_agent pairs macOS client UA",
			acctOrig: "codex_atlas",
			wantUA:   "codex_atlas/0.180.0 (Mac OS 15.7.1; arm64) unknown (codex_atlas; 0.180.0)",
			wantOrig: "codex_atlas",
		},
		{
			name:     "legacy codex_cli_rs originator without UA falls back to default Linux CLI",
			acctOrig: LegacyOriginator,
			instID:   instID,
			wantUA:   wantInstUA,
			wantOrig: TUIOriginator,
		},
		{
			name:     "legacy host-generated 0.173.0 codex_cli_rs UA migrates to default Linux CLI",
			acctUA:   "codex_cli_rs/0.173.0 (Ubuntu 24.4.0; x86_64) xterm-256color",
			acctOrig: LegacyOriginator,
			wantUA:   DefaultUserAgent,
			wantOrig: TUIOriginator,
		},
		{
			name:     "pinned first-party UA preserves older version verbatim",
			acctUA:   "codex-tui/0.177.3 (Debian 13.0.0; x86_64) tmux-256color (codex-tui; 0.177.3)",
			pinned:   true,
			wantUA:   "codex-tui/0.177.3 (Debian 13.0.0; x86_64) tmux-256color (codex-tui; 0.177.3)",
			wantOrig: TUIOriginator,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got Agent
			if tc.instID == "" {
				got = ResolveAgent(tc.acctUA, tc.acctOrig, tc.pinned, tc.setUA, tc.setOrig)
			} else {
				got = ResolveAgentForInstallation(tc.acctUA, tc.acctOrig, tc.pinned, tc.setUA, tc.setOrig, tc.instID)
			}
			if got.UserAgent != tc.wantUA || got.Originator != tc.wantOrig {
				t.Fatalf("got (%q, %q), want (%q, %q)", got.UserAgent, got.Originator, tc.wantUA, tc.wantOrig)
			}
			if !strings.HasPrefix(got.UserAgent, got.Originator+"/") {
				t.Fatalf("UserAgent %q does not match Originator %q", got.UserAgent, got.Originator)
			}
		})
	}

	desktopDefault := (&Settings{Originator: DesktopOriginator}).ResolveDefaultAgent()
	if desktopDefault.Originator != DesktopOriginator || desktopDefault.UserAgent != DefaultDesktopUserAgent {
		t.Fatalf("Settings{Originator: Codex Desktop}.ResolveDefaultAgent() = %+v", desktopDefault)
	}
}
