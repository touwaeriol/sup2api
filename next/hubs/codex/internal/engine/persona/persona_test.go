package persona

import (
	"encoding/json"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

func TestPersonaPackageStrictDependencyDAG(t *testing.T) {
	allowedNonStd := map[string]bool{
		"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim": true,
		"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/fieldcheck":             true,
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

func TestP01StrictOTelTagValidationRejectsCommas(t *testing.T) {
	if !IsValidOTelMetricName("codex.cloud_config_bundle.fetch_final") {
		t.Fatal("expected valid metric name")
	}
	for _, badMetric := range []string{"", "codex/metric", "codex:metric", "codex,metric"} {
		if IsValidOTelMetricName(badMetric) {
			t.Fatalf("IsValidOTelMetricName(%q) must be false", badMetric)
		}
	}

	validKeys := []string{"app.version", "bundle_shape", "path/segment+v1", "a_b-c.1"}
	for _, k := range validKeys {
		if !IsValidOTelTagKey(k) {
			t.Fatalf("IsValidOTelTagKey(%q) = false, want true", k)
		}
	}
	invalidKeys := []string{"", "tag:key", "tag,key", "tag key", "非ASCII"}
	for _, k := range invalidKeys {
		if IsValidOTelTagKey(k) {
			t.Fatalf("IsValidOTelTagKey(%q) = true, want false", k)
		}
	}

	validValues := []string{
		"0.179.0-alpha.1+internal",
		"subagent_thread_spawn_abc_d1",
		"https://chatgpt.com/backend-api",
		"enterprise_config",
		"80-119",
	}
	for _, v := range validValues {
		if !IsValidOTelTagValue(v) {
			t.Fatalf("IsValidOTelTagValue(%q) = false, want true", v)
		}
	}

	// [P0-1] Comma ',' backdoor MUST be strictly rejected!
	invalidValues := []string{
		"", ",", "enterprise_config,enterprise_requirements", "a,b",
		"Codex Desktop", "val\n", "val;other", "中文",
	}
	for _, v := range invalidValues {
		if IsValidOTelTagValue(v) {
			t.Fatalf("IsValidOTelTagValue(%q) = true, want strict false ([P0-1])", v)
		}
	}
}

func TestP1F2FirstPartyOriginatorsAndUserAgentAutoUpgrade(t *testing.T) {
	firstParty := []string{
		"codex-tui", "Codex Desktop", "codex_cli_rs", "codex_vscode",
		"codex_exec", "codex_atlas", "codex_chatgpt_desktop", "Codex CLI",
	}
	for _, orig := range firstParty {
		if !IsFirstPartyOriginator(orig) {
			t.Fatalf("IsFirstPartyOriginator(%q) = false, want true ([P1] F-2)", orig)
		}
	}
	for _, nonFP := range []string{"", "sup2api-codex", "curl", "codex_custom_fork", "Codex "} {
		if IsFirstPartyOriginator(nonFP) {
			t.Fatalf("IsFirstPartyOriginator(%q) = true, want false", nonFP)
		}
	}

	cases := []struct {
		name     string
		acctUA   string
		acctOrig string
		pinned   bool
		setUA    string
		setOrig  string
		wantUA   string
		wantOrig string
	}{
		{
			name:     "built-in deterministic default",
			wantUA:   DefaultUserAgent,
			wantOrig: DefaultOriginator,
		},
		{
			name:     "codex_exec 0.178.0 auto-upgrades to 0.180.0 and keeps Originator codex_exec",
			acctUA:   "codex_exec/0.178.0 (Ubuntu 24.4.0; x86_64) dumb",
			wantUA:   "codex_exec/0.180.0 (Ubuntu 24.4.0; x86_64) dumb",
			wantOrig: "codex_exec",
		},
		{
			name:     "codex_exec pinned keeps 0.178.0 and still resolves Originator codex_exec",
			acctUA:   "codex_exec/0.178.0 (Ubuntu 24.4.0; x86_64) dumb",
			pinned:   true,
			wantUA:   "codex_exec/0.178.0 (Ubuntu 24.4.0; x86_64) dumb",
			wantOrig: "codex_exec",
		},
		{
			name:     "codex_atlas 0.177.3 upgrades both prefix and matching suffix",
			acctUA:   "codex_atlas/0.177.3 (Mac OS 15.3.0; arm64) unknown (codex_atlas; 0.177.3)",
			wantUA:   "codex_atlas/0.180.0 (Mac OS 15.3.0; arm64) unknown (codex_atlas; 0.180.0)",
			wantOrig: "codex_atlas",
		},
		{
			name:     "codex_chatgpt_desktop 0.178.0 upgrades and derives originator",
			acctUA:   "codex_chatgpt_desktop/0.178.0 (Mac OS 15.3.0; arm64) unknown",
			wantUA:   "codex_chatgpt_desktop/0.180.0 (Mac OS 15.3.0; arm64) unknown",
			wantOrig: "codex_chatgpt_desktop",
		},
		{
			name:     "Codex CLI 0.178.0-alpha.2 prerelease upgrades and derives originator",
			acctUA:   "Codex CLI/0.178.0-alpha.2 (Ubuntu 24.4.0; x86_64) xterm-256color",
			wantUA:   "Codex CLI/0.180.0 (Ubuntu 24.4.0; x86_64) xterm-256color",
			wantOrig: "Codex CLI",
		},
		{
			name:     "Codex Desktop preserves CalVer suffix",
			acctUA:   "Codex Desktop/0.177.3 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)",
			wantUA:   "Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)",
			wantOrig: "Codex Desktop",
		},
		{
			name:     "settings codex_exec upgrades and derives originator when account unset",
			setUA:    "codex_exec/0.176.0 (Debian 13.0.0; x86_64) xterm-256color",
			wantUA:   "codex_exec/0.180.0 (Debian 13.0.0; x86_64) xterm-256color",
			wantOrig: "codex_exec",
		},
		{
			name:     "legacy codex_cli_rs originator ignored when UA moved to default Linux CLI",
			acctOrig: "codex_cli_rs",
			wantUA:   DefaultUserAgent,
			wantOrig: DefaultOriginator,
		},
		{
			name:     "explicit codex-tui originator pairs with Linux TUI UA even when settings uses Desktop",
			acctOrig: "codex-tui",
			setUA:    FormatDesktopUserAgent("Mac OS 15.7.1", "arm64", "unknown"),
			setOrig:  DesktopOriginator,
			wantUA:   DefaultUserAgent,
			wantOrig: "codex-tui",
		},
		{
			name:     "explicit Codex Desktop originator without UA pairs with official macOS Codex Desktop UA",
			acctOrig: DesktopOriginator,
			setUA:    DefaultUserAgent,
			setOrig:  TUIOriginator,
			wantUA:   FormatDesktopUserAgent("Mac OS 15.7.1", "arm64", "unknown"),
			wantOrig: DesktopOriginator,
		},
		{
			name:     "settings Codex Desktop originator without UA pairs with official macOS Codex Desktop UA",
			setOrig:  DesktopOriginator,
			wantUA:   FormatDesktopUserAgent("Mac OS 15.7.1", "arm64", "unknown"),
			wantOrig: DesktopOriginator,
		},
		{
			name:     "conflicting Desktop UA with codex-tui originator self-heals to Codex Desktop",
			acctUA:   FormatDesktopUserAgent("Mac OS 15.7.1", "arm64", "unknown"),
			acctOrig: TUIOriginator,
			wantUA:   FormatDesktopUserAgent("Mac OS 15.7.1", "arm64", "unknown"),
			wantOrig: DesktopOriginator,
		},
		{
			name:     "conflicting Linux TUI UA with Codex Desktop originator self-heals to codex-tui",
			acctUA:   DefaultUserAgent,
			acctOrig: DesktopOriginator,
			wantUA:   DefaultUserAgent,
			wantOrig: TUIOriginator,
		},
		{
			name:     "explicit codex-tui UA preserves codex-tui originator and upgrades to 0.180.0",
			acctUA:   "codex-tui/0.179.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.179.0)",
			acctOrig: "codex-tui",
			wantUA:   "codex-tui/0.180.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.180.0)",
			wantOrig: "codex-tui",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ResolveAgent(tc.acctUA, tc.acctOrig, tc.pinned, tc.setUA, tc.setOrig)
			if got.UserAgent != tc.wantUA || got.Originator != tc.wantOrig {
				t.Fatalf("ResolveAgent() = %+v, want UA=%q Orig=%q", got, tc.wantUA, tc.wantOrig)
			}
			hdrs := got.SetHeaders(nil)
			if hdrs["User-Agent"] != tc.wantUA || hdrs["Originator"] != tc.wantOrig {
				t.Fatalf("SetHeaders() = %v", hdrs)
			}
		})
	}
}

func TestP22TelemetrySpecExplicitAppServerClientAndSources(t *testing.T) {
	specs := []struct {
		orig       string
		client     string
		wantSvc    string
		wantProc   string
		wantClient string
		wantRPC    string
		wantBase   string
		wantOTLP   string
	}{
		{"codex-tui", "codex-tui", "codex-app-server", "codex-app-server", "codex-tui", "websocket", "cli", "vscode"},
		{"Codex Desktop", "Codex Desktop", "codex-app-server", "codex-app-server", "Codex Desktop", "stdio", "vscode", "vscode"},
		{"codex_vscode", "", "codex-app-server", "codex-app-server", "codex_vscode", "stdio", "vscode", "vscode"},
		{"codex_exec", "", "codex_exec", "codex_exec", "codex_exec", "in_process", "exec", "exec"},
		{"codex_cli_rs", "", "codex_cli_rs", "codex_cli_rs", "codex_cli_rs", "in_process", "exec", "exec"},
		{"codex_mcp_server", "", "codex_cli_rs", "codex_mcp_server", "codex_mcp_server", "in_process", "mcp", "mcp"},
		{"", "", "codex-app-server", "codex-app-server", "codex-tui", "websocket", "cli", "vscode"},
	}
	for _, tc := range specs {
		sp := ResolvePersonaTelemetrySpec(tc.orig, tc.client)
		if sp.AppServerClient == "" {
			t.Fatalf("ResolvePersonaTelemetrySpec(%q, %q) returned empty AppServerClient ([P2-2])", tc.orig, tc.client)
		}
		if sp.OTLPServiceName != tc.wantSvc || sp.ProcessStartOriginator != tc.wantProc ||
			sp.AppServerClient != tc.wantClient || sp.RPCTransport != tc.wantRPC ||
			sp.BaseSessionSource != tc.wantBase || sp.OTLPSessionSource != tc.wantOTLP {
			t.Fatalf("ResolvePersonaTelemetrySpec(%q, %q) = %+v", tc.orig, tc.client, sp)
		}
	}

	linuxDefaultPersona := ResolvePersona(DefaultUserAgent, DefaultOriginator, OfficialVersion)
	if linuxDefaultPersona.RuntimeOS != "linux" || linuxDefaultPersona.Sandbox != "seccomp" || linuxDefaultPersona.RPCTransport != "websocket" {
		t.Fatalf("default Linux CLI Persona = %+v", linuxDefaultPersona)
	}
	fallbackP := ResolvePersona("malformed-ua", "", OfficialVersion)
	if fallbackP.RuntimeOS != "linux" || fallbackP.OtelOS != "Ubuntu" || fallbackP.OSVersion != "24.4.0" || fallbackP.Arch != "x86_64" || fallbackP.Sandbox != "seccomp" {
		t.Fatalf("fallbackPersona = %+v, want linux/Ubuntu/24.4.0/x86_64/seccomp", fallbackP)
	}
	tuiPersona := ResolvePersona(FormatCodexUserAgent(TUIOriginator, "Ubuntu 24.4.0", "x86_64", "xterm-256color"), TUIOriginator, OfficialVersion)
	execPersona := ResolvePersona("codex_exec/0.179.0 (Ubuntu 24.4.0; x86_64) dumb", "codex_exec", OfficialVersion)
	mcpPersona := ResolvePersona("codex_mcp_server/0.179.0 (Ubuntu 24.4.0; x86_64) dumb", "codex_mcp_server", OfficialVersion)
	for _, inboundSrc := range []string{"", "user", "cli", "exec", "vscode", "mcp"} {
		if got := ResolveOTLPSessionSourceWithDepth(tuiPersona, inboundSrc, "", "", false, 1); got != "vscode" {
			t.Fatalf("TUI root OTLP session_source(%q) = %q, want locked vscode", inboundSrc, got)
		}
		if got := ResolveOTLPSessionSourceWithDepth(execPersona, inboundSrc, "", "", false, 1); got != "exec" {
			t.Fatalf("exec root OTLP session_source(%q) = %q, want locked exec", inboundSrc, got)
		}
		if got := ResolveOTLPSessionSourceWithDepth(mcpPersona, inboundSrc, "", "", false, 1); got != "mcp" {
			t.Fatalf("mcp root OTLP session_source(%q) = %q, want locked mcp", inboundSrc, got)
		}
	}
	if got := ResolveOTLPSessionSourceWithDepth(tuiPersona, "subagent", "thread_spawn", "019c0000-0000-7000-8000-000000000001", true, 2); got != "subagent_thread_spawn_019c0000-0000-7000-8000-000000000001_d2" {
		t.Fatalf("nested subagent session_source = %q", got)
	}
	if got := ResolveOTLPSessionSource(tuiPersona, "", "guardian", "", false); got != "internal_guardian" {
		t.Fatalf("guardian session_source = %q", got)
	}

	if ts := ResolveAnalyticsThreadSource("", "", false); ts == nil || *ts != "user" {
		t.Fatalf("root thread_source = %v, want user", ts)
	}
	if sub := ResolveAnalyticsSubagentSource("", "", false); sub != nil {
		t.Fatalf("root subagent_source = %v, want nil", *sub)
	}
	if ts := ResolveAnalyticsThreadSource("", "review", true); ts == nil || *ts != "subagent" {
		t.Fatalf("review thread_source = %v, want subagent", ts)
	}
	if sub := ResolveAnalyticsSubagentSource("", "review", true); sub == nil || *sub != "review" {
		t.Fatalf("review subagent_source = %v, want review", sub)
	}
	if sub := ResolveAnalyticsSubagentSource("", "memory_consolidation", false); sub != nil {
		t.Fatalf("internal memory_consolidation subagent_source = %v, want nil", *sub)
	}
	if trig := ResolveAnalyticsTurnTrigger(tuiPersona, false, "", "user"); trig == nil || *trig != "user" {
		t.Fatalf("TUI turn_trigger = %v, want user", trig)
	}
	if wk := ResolveAnalyticsWorkspaceKind(tuiPersona, false, "", "user"); wk == nil || *wk != "projectless" {
		t.Fatalf("TUI workspace_kind = %v, want projectless", wk)
	}
}

func TestParseAndValidateSettings(t *testing.T) {
	refused := []struct{ raw, field, code string }{
		{`{"user_agent":"a\nb"}`, "user_agent", "pattern"},
		{`{"user_agent":"a\u0000"}`, "user_agent", "pattern"},
		{`{"originator":"x\u007f"}`, "originator", "pattern"},
		{`{"originator":"x\u001f"}`, "originator", "pattern"},
		{`{"user_agent":1}`, "user_agent", "type"},
		{`{"originator":null}`, "originator", "type"},
		{`{"user-agent":"x"}`, "user-agent", "unknown"},
		{`[1]`, "", "invalid_json"},
		{`null`, "", "invalid_json"},
		{`{"session_pool_size":-1}`, "session_pool_size", "minimum"},
		{`{"session_pool_size":65}`, "session_pool_size", "maximum"},
		{`{"session_pool_size":1.5}`, "session_pool_size", "type"},
		{`{"session_ttl_minutes":4}`, "session_ttl_minutes", "minimum"},
		{`{"turn_pool_size":129}`, "turn_pool_size", "maximum"},
		{`{"turn_ttl_minutes":0}`, "turn_ttl_minutes", "minimum"},
		{`{"ws_max_connections":0}`, "ws_max_connections", "minimum"},
		{`{"ws_max_connections":1025}`, "ws_max_connections", "maximum"},
		{`{"telemetry_enabled":"true"}`, "telemetry_enabled", "type"},
		{`{"encrypted_rectify_enabled":"true"}`, "encrypted_rectify_enabled", "type"},
		{`{"encrypted_rectify_enabled":1}`, "encrypted_rectify_enabled", "type"},
		{`{"encrypted_rectify_enabled":null}`, "encrypted_rectify_enabled", "type"},
	}
	for _, tc := range refused {
		_, _, err := ParseAndValidateSettings([]byte(tc.raw))
		fe, ok := pluginsdk.AsFieldErrors(err)
		if !ok || len(fe) != 1 || fe[0].GetField() != tc.field || fe[0].GetCode() != tc.code {
			t.Fatalf("%s: got err=%v (fe=%v), want field=%q code=%q", tc.raw, err, fe, tc.field, tc.code)
		}
	}

	s, norm, err := ParseAndValidateSettings([]byte(`{}`))
	if err != nil || norm != nil {
		t.Fatalf("empty settings: err=%v norm=%s", err, norm)
	}
	if !s.EffectiveNativeWebSocket() || !s.EffectiveTelemetryEnabled() || s.EffectiveWSMaxConnections() != codexprim.DefaultWSMaxConnections {
		t.Fatalf("default settings mismatch: %+v", s)
	}

	sTrim, normTrim, err := ParseAndValidateSettings([]byte(`{"user_agent":"UA/1 (Debian 13.0.0; x86_64) xterm\n","originator":" o\r\n"}`))
	if err != nil {
		t.Fatalf("trimmed settings err: %v", err)
	}
	if string(normTrim) != `{"originator":"o","user_agent":"UA/1 (Debian 13.0.0; x86_64) xterm"}` {
		t.Fatalf("normalized JSON = %s", normTrim)
	}
	if sTrim.UserAgent != "UA/1 (Debian 13.0.0; x86_64) xterm" || sTrim.Originator != "o" {
		t.Fatalf("trimmed Settings = %+v", sTrim)
	}

	sParity, normParity, err := ParseAndValidateSettings([]byte(`{"default_user_agent":"Codex CLI/0.180.0 (Linux; x86_64) xterm","default_originator":"Codex CLI","turn_pool_size":128,"session_pool_size":64,"ws_max_connections":1024,"native_websocket_enabled":false}`))
	if err != nil {
		t.Fatalf("sup2api parity settings err: %v", err)
	}
	tSize, _ := sParity.TurnPoolValues()
	sSize, _ := sParity.SessionPoolValues()
	if sParity.UserAgent != "Codex CLI/0.180.0 (Linux; x86_64) xterm" ||
		sParity.Originator != "Codex CLI" ||
		tSize != 128 || sSize != 64 ||
		sParity.EffectiveWSMaxConnections() != 1024 ||
		sParity.EffectiveNativeWebSocket() ||
		len(normParity) == 0 {
		t.Fatalf("unexpected sup2api parity Settings = %+v norm=%s", sParity, normParity)
	}
}

func TestNormalizeAndParseSettingsConfiguredOriginatorAndUserAgent(t *testing.T) {
	t.Run("round-trip GET payload with modified originator and user_agent strips configured_*", func(t *testing.T) {
		raw := []byte(`{
			"originator":"Codex Desktop",
			"default_originator":"Codex CLI",
			"configured_originator":"Codex CLI",
			"user_agent":"Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) unknown",
			"default_user_agent":"Codex CLI/0.180.0 (Linux; x86_64) xterm",
			"configured_user_agent":"Codex CLI/0.180.0 (Linux; x86_64) xterm",
			"native_websocket":true,
			"native_websocket_enabled":false,
			"auto_reset_enabled":true,
			"auto_reset_days":4
		}`)
		s, norm, err := ParseAndValidateSettings(raw)
		if err != nil {
			t.Fatalf("ParseAndValidateSettings round-trip failed: %v", err)
		}
		if s.Originator != "Codex Desktop" ||
			s.UserAgent != "Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) unknown" ||
			!s.EffectiveNativeWebSocket() ||
			!s.AutoResetEnabled ||
			s.AutoResetDays != 4 {
			t.Fatalf("unexpected parsed Settings: %+v", s)
		}
		if want := `{"auto_reset_days":4,"auto_reset_enabled":true,"native_websocket":true,"originator":"Codex Desktop","user_agent":"Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) unknown"}`; string(norm) != want {
			t.Fatalf("normalized JSON = %s, want %s", norm, want)
		}
	})

	t.Run("explicit empty originator and user_agent preserved alongside echoed read-only fields", func(t *testing.T) {
		raw := []byte(`{
			"originator":"",
			"user_agent":"",
			"default_originator":"Codex CLI",
			"default_user_agent":"Codex CLI/0.180.0 (Linux; x86_64) xterm",
			"configured_originator":"Codex CLI",
			"configured_user_agent":"Codex CLI/0.180.0 (Linux; x86_64) xterm"
		}`)
		s, norm, err := ParseAndValidateSettings(raw)
		if err != nil {
			t.Fatalf("ParseAndValidateSettings with empty originator: %v", err)
		}
		if s.Originator != "" || s.UserAgent != "" {
			t.Fatalf("echoed read-only fields overwrote empty canonical fields: %+v", s)
		}
		if string(norm) != `{"originator":"","user_agent":""}` {
			t.Fatalf("ParseAndValidateSettings norm = %s", norm)
		}
	})

	t.Run("standalone configured_originator and configured_user_agent map when canonical absent", func(t *testing.T) {
		raw := []byte(`{
			"configured_originator":"Codex CLI",
			"configured_user_agent":"Codex CLI/0.180.0 (Linux; x86_64) xterm"
		}`)
		s, norm, err := ParseAndValidateSettings(raw)
		if err != nil {
			t.Fatalf("ParseAndValidateSettings standalone configured_*: %v", err)
		}
		if s.Originator != "Codex CLI" || s.UserAgent != "Codex CLI/0.180.0 (Linux; x86_64) xterm" ||
			string(norm) != `{"originator":"Codex CLI","user_agent":"Codex CLI/0.180.0 (Linux; x86_64) xterm"}` {
			t.Fatalf("unexpected standalone configured_* Settings = %+v norm=%s", s, norm)
		}
	})
}

func TestEncryptedRectifySetting(t *testing.T) {
	if !(*Settings)(nil).EffectiveEncryptedRectifyEnabled() || !DefaultSettings().EffectiveEncryptedRectifyEnabled() {
		t.Fatal("encrypted rectify must default to on")
	}
	for _, tc := range []struct {
		raw, norm string
		want      bool
	}{
		{`{}`, "", true},
		{`{"telemetry_enabled":false}`, "", true},
		{`{"encrypted_rectify_enabled":true}`, "", true},
		{`{"encrypted_rectify_enabled":false}`, "", false},
		// Normalizing other settings neither adds the key nor changes its value.
		{`{"originator":" o "}`, `{"originator":"o"}`, true},
		{`{"originator":" o ","encrypted_rectify_enabled":false}`, `{"encrypted_rectify_enabled":false,"originator":"o"}`, false},
	} {
		s, norm, err := ParseAndValidateSettings([]byte(tc.raw))
		if err != nil {
			t.Fatalf("%s: %v", tc.raw, err)
		}
		if got := s.EffectiveEncryptedRectifyEnabled(); got != tc.want || string(norm) != tc.norm {
			t.Errorf("%s: enabled=%v norm=%s, want %v %s", tc.raw, got, norm, tc.want, tc.norm)
		}
	}
}

func TestPersonaOSInfoAndPlanCatalog(t *testing.T) {
	if FormatCodexUserAgent(TUIOriginator, "Ubuntu 24.4.0", "x86_64", "xterm-256color") != DefaultUserAgent {
		t.Fatalf("DefaultUserAgent mismatch: %q", DefaultUserAgent)
	}
	if FormatDesktopUserAgent("Mac OS 15.7.1", "arm64", "unknown") != "Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)" {
		t.Fatalf("FormatDesktopUserAgent mismatch")
	}
	if IsLegacyDefaultUserAgent(DefaultUserAgent) {
		t.Fatal("DefaultUserAgent must not be treated as legacy")
	}
	legacies := LegacyDefaultUserAgents()
	if len(legacies) == 0 || !IsLegacyDefaultUserAgent(legacies[0]) {
		t.Fatalf("expected legacy default User-Agents to be detected")
	}

	if got := OSInfoVersion("24.04"); got != "24.4.0" {
		t.Fatalf("OSInfoVersion(24.04) = %q", got)
	}
	lbl, ok := OSInfoFromReleaseFiles(func(p string) (string, bool) {
		if p == "/etc/os-release" {
			return "ID=debian\nVERSION_ID=\"13\"\n", true
		}
		return "", false
	}, false)
	if !ok || lbl != "Debian 13.0.0" {
		t.Fatalf("OSInfoFromReleaseFiles = (%q, %v)", lbl, ok)
	}

	term := DetectTerminalFrom(func(k string) (string, bool) {
		m := map[string]string{"TERM_PROGRAM": "tmux", "WT_SESSION": "1"}
		v, exists := m[k]
		return v, exists
	})
	if term != "WindowsTerminal" {
		t.Fatalf("DetectTerminalFrom = %q, want WindowsTerminal", term)
	}

	desktopP := ResolvePersona("Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)", "", "0.180.0")
	if desktopP.RuntimeArch() != "aarch64" || desktopP.SubagentOriginatorTag() != "other" || desktopP.OtelOS != "Mac_OS" ||
		!desktopP.NeedsRustlsHTTP() || desktopP.TLSProfile() != "rustls" || desktopP.StatsigWindowType() != "app-server" || desktopP.StatsigLocale() != "en-US" {
		t.Fatalf("Desktop Persona = %+v (subagentTag=%q)", desktopP, desktopP.SubagentOriginatorTag())
	}
	linuxTuiP := ResolvePersona("codex-tui/0.180.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.180.0)", "codex-tui", "0.180.0")
	if linuxTuiP.NeedsRustlsHTTP() || linuxTuiP.TLSProfile() != "native" || linuxTuiP.StatsigWindowType() != "app-server" {
		t.Fatalf("Linux TUI Persona = %+v (window_type=%q)", linuxTuiP, linuxTuiP.StatsigWindowType())
	}
	cliP := ResolvePersona("codex_cli_rs/0.180.0 (Ubuntu 24.4.0; x86_64) xterm-256color", "codex_cli_rs", "0.180.0")
	if cliP.StatsigWindowType() != "cli" {
		t.Fatalf("CLI Persona window_type = %q, want cli", cliP.StatsigWindowType())
	}
	execP := ResolvePersona("codex_exec/0.180.0 (Windows 10.0.26100; x86_64) WindowsTerminal", "codex_exec", "0.180.0")
	if !execP.NeedsRustlsHTTP() || execP.TLSProfile() != "rustls" || execP.StatsigWindowType() != "exec" {
		t.Fatalf("Windows exec Persona = %+v", execP)
	}
	if SubagentOriginatorTag("codex_exec") != "codex_exec" {
		t.Fatalf("SubagentOriginatorTag(codex_exec) = %q", SubagentOriginatorTag("codex_exec"))
	}

	managed := []string{
		"business", "ent26", "hc_consumption", "law", "finserv",
		"enterprise_cbp_automation", "enterprise_cbp_usage_based",
		"enterprise", "HC", "edu", "Education", "edu_plus", "edu_pro", "sci", "sci_plus",
	}
	for _, pl := range managed {
		if !IsManagedConfigPlan(pl) {
			t.Fatalf("IsManagedConfigPlan(%q) = false, want true", pl)
		}
	}
	for _, pl := range []string{"", "free", "go", "plus", "pro", "prolite", "promax", "team", "self_serve_business_prolite", "self_serve_business_usage_based"} {
		if IsManagedConfigPlan(pl) {
			t.Fatalf("IsManagedConfigPlan(%q) = true, want false", pl)
		}
	}
}

func TestMacOSDesktopDefaultAndMultiOSPresets(t *testing.T) {
	resolved := ResolveAgent("", "", false, "", "")
	if resolved.UserAgent != DefaultUserAgent || resolved.Originator != DefaultOriginator {
		t.Fatalf("empty-UA ResolveAgent mismatch: %+v", resolved)
	}
	for _, tc := range []struct {
		ua, orig, wantOS, wantSB, wantRPC string
	}{
		{DefaultUserAgent, DefaultOriginator, "linux", "seccomp", "websocket"},
		{FormatDesktopUserAgent("Mac OS 15.7.1", "arm64", "unknown"), DesktopOriginator, "macos", "seatbelt", "stdio"},
		{"codex-tui/0.179.0 (Mac OS 15.7.1; arm64) Apple_Terminal/455 (codex-tui; 0.179.0)", TUIOriginator, "macos", "seatbelt", "websocket"},
		{"Codex Desktop/0.179.0 (Windows 10.0.26100; x86_64) unknown (Codex Desktop; 26.1215.22330)", DesktopOriginator, "windows", "windows_sandbox", "stdio"},
		{"codex-tui/0.179.0 (Windows 10.0.26100; x86_64) WindowsTerminal (codex-tui; 0.179.0)", TUIOriginator, "windows", "windows_sandbox", "websocket"},
		{"codex-tui/0.179.0 (Arch Linux Unknown; x86_64) WezTerm/20240203-110809-5046fc22 (codex-tui; 0.179.0)", TUIOriginator, "linux", "seccomp", "websocket"},
	} {
		p := ResolvePersona(tc.ua, tc.orig, OfficialVersion)
		if p.RuntimeOS != tc.wantOS || p.Sandbox != tc.wantSB || p.RPCTransport != tc.wantRPC {
			t.Fatalf("ResolvePersona(%q) = %+v, want os=%s sb=%s rpc=%s", tc.ua, p, tc.wantOS, tc.wantSB, tc.wantRPC)
		}
		for tagName, tagVal := range map[string]string{
			"app.version":    p.AppVersion,
			"originator":     SanitizeMetricTagValue(p.Originator),
			"client_name":    SanitizeMetricTagValue(p.ClientName),
			"client_version": p.ClientVersion,
			"rpc_transport":  p.RPCTransport,
			"runtime_os":     p.RuntimeOS,
			"otel_os":        p.OtelOS,
			"os_version":     p.OSVersion,
			"arch":           p.Arch,
			"terminal":       p.Terminal,
			"sandbox":        p.Sandbox,
			"cols_bucket":    p.ColsBucket,
			"rows_bucket":    p.RowsBucket,
		} {
			if !IsValidOTelTagValue(tagVal) {
				t.Fatalf("preset %q produced invalid OTel tag %s=%q", tc.ua, tagName, tagVal)
			}
		}
	}
}

func TestPersonaProxyURLNeverSerializesAndPreservesProxyFP(t *testing.T) {
	const rawProxy = "http://secret_user:secret_pass@proxy.internal.example:8443"
	wantFP := codexprim.ProxyFingerprint(rawProxy)

	p := ResolvePersona(DefaultUserAgent, DefaultOriginator, OfficialVersion)
	p.ProxyURL = rawProxy
	if got := p.EffectiveProxyFP(); got != wantFP {
		t.Fatalf("EffectiveProxyFP with live ProxyURL = %q, want %q", got, wantFP)
	}

	rawLive, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("json.Marshal live Persona: %v", err)
	}
	for _, forbidden := range []string{"secret_user", "secret_pass", "proxy.internal.example", "ProxyURL"} {
		if strings.Contains(string(rawLive), forbidden) {
			t.Fatalf("marshaled live Persona leaked %q: %s", forbidden, string(rawLive))
		}
	}

	sanitized := p.WithSanitizedProxyFP()
	if sanitized.ProxyURL != "" || sanitized.ProxyFP != wantFP {
		t.Fatalf("WithSanitizedProxyFP = %+v, want empty ProxyURL and ProxyFP=%q", sanitized, wantFP)
	}
	rawSan, err := json.Marshal(sanitized)
	if err != nil {
		t.Fatalf("json.Marshal sanitized Persona: %v", err)
	}
	for _, forbidden := range []string{"secret_user", "secret_pass", "proxy.internal.example"} {
		if strings.Contains(string(rawSan), forbidden) {
			t.Fatalf("marshaled sanitized Persona leaked %q: %s", forbidden, string(rawSan))
		}
	}
	var roundTrip Persona
	if err := json.Unmarshal(rawSan, &roundTrip); err != nil {
		t.Fatalf("json.Unmarshal sanitized Persona: %v", err)
	}
	if roundTrip.ProxyURL != "" || roundTrip.ProxyFP != wantFP || roundTrip.EffectiveProxyFP() != wantFP {
		t.Fatalf("roundTrip Persona lost ProxyFP: %+v (effective=%q, want=%q)", roundTrip, roundTrip.EffectiveProxyFP(), wantFP)
	}
}
