package persona

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

func TestPersonaPackageStrictDependencyDAG(t *testing.T) {
	allowedNonStd := map[string]bool{
		"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim": true,
		"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/fieldcheck":         true,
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
			name:     "codex_exec 0.178.0 auto-upgrades to 0.179.0 and keeps Originator codex_exec",
			acctUA:   "codex_exec/0.178.0 (Ubuntu 24.4.0; x86_64) dumb",
			wantUA:   "codex_exec/0.179.0 (Ubuntu 24.4.0; x86_64) dumb",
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
			wantUA:   "codex_atlas/0.179.0 (Mac OS 15.3.0; arm64) unknown (codex_atlas; 0.179.0)",
			wantOrig: "codex_atlas",
		},
		{
			name:     "codex_chatgpt_desktop 0.178.0 upgrades and derives originator",
			acctUA:   "codex_chatgpt_desktop/0.178.0 (Mac OS 15.3.0; arm64) unknown",
			wantUA:   "codex_chatgpt_desktop/0.179.0 (Mac OS 15.3.0; arm64) unknown",
			wantOrig: "codex_chatgpt_desktop",
		},
		{
			name:     "Codex CLI 0.178.0-alpha.2 prerelease upgrades and derives originator",
			acctUA:   "Codex CLI/0.178.0-alpha.2 (Ubuntu 24.4.0; x86_64) xterm-256color",
			wantUA:   "Codex CLI/0.179.0 (Ubuntu 24.4.0; x86_64) xterm-256color",
			wantOrig: "Codex CLI",
		},
		{
			name:     "Codex Desktop preserves CalVer suffix",
			acctUA:   "Codex Desktop/0.177.3 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)",
			wantUA:   "Codex Desktop/0.179.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)",
			wantOrig: "Codex Desktop",
		},
		{
			name:     "settings codex_exec upgrades and derives originator when account unset",
			setUA:    "codex_exec/0.176.0 (Debian 13.0.0; x86_64) xterm-256color",
			wantUA:   "codex_exec/0.179.0 (Debian 13.0.0; x86_64) xterm-256color",
			wantOrig: "codex_exec",
		},
		{
			name:     "legacy codex_cli_rs originator ignored when UA moved to default TUI",
			acctOrig: "codex_cli_rs",
			wantUA:   DefaultUserAgent,
			wantOrig: DefaultOriginator,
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

	tuiPersona := ResolvePersona(DefaultUserAgent, DefaultOriginator, OfficialVersion)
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
		{`{"user_agent":"Codex Desktop/0.179.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)"}`, "user_agent", "linux_only"},
		{`{"user_agent":"codex-tui/0.179.0 (Windows 10.0.26100; x86_64) WindowsTerminal (codex-tui; 0.179.0)"}`, "user_agent", "linux_only"},
		{`{"user_agent":"codex-tui/0.179.0 (FreeBSD 14.2; x86_64) xterm"}`, "user_agent", "linux_only"},
		{`{"user_agent":"my-custom-agent/2.0"}`, "user_agent", "linux_only"},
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
	if FormatCodexUserAgent(DefaultOriginator, "Ubuntu 24.4.0", "x86_64", "xterm-256color") != DefaultUserAgent {
		t.Fatalf("DefaultUserAgent mismatch: %q", DefaultUserAgent)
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

	desktopP := ResolvePersona("Codex Desktop/0.179.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)", "", "0.179.0")
	if desktopP.RuntimeArch() != "aarch64" || desktopP.SubagentOriginatorTag() != "other" || desktopP.OtelOS != "Mac_OS" {
		t.Fatalf("Desktop Persona = %+v (subagentTag=%q)", desktopP, desktopP.SubagentOriginatorTag())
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

func TestLinuxPresetsAndLongitudinalContinuity(t *testing.T) {
	// Existing accounts with empty user_agent MUST stay locked to DefaultUserAgent (Ubuntu 24.4.0).
	legacyResolved := ResolveAgent("", "", false, "", "")
	if legacyResolved.UserAgent != DefaultUserAgent || legacyResolved.Originator != DefaultOriginator {
		t.Fatalf("empty-UA ResolveAgent changed: %+v", legacyResolved)
	}
	if DeterministicLinuxUserAgent("   ") != DefaultUserAgent {
		t.Fatalf("empty installation_id must fall back to DefaultUserAgent")
	}

	all := NewAccountLinuxUserAgents()
	if len(all) != 30 {
		t.Fatalf("len(NewAccountLinuxUserAgents()) = %d, want 30", len(all))
	}
	seen := make(map[string]bool, len(all))
	for _, ua := range all {
		if seen[ua] {
			t.Fatalf("duplicate Linux preset User-Agent: %q", ua)
		}
		seen[ua] = true
		orig, ver, _, term, suffix, ok := codexprim.ParseOfficialUserAgent(ua)
		if !ok || orig != DefaultOriginator || ver != OfficialVersion || term == "" || suffix != DefaultOriginator+"; "+OfficialVersion {
			t.Fatalf("preset %q failed ParseOfficialUserAgent: ok=%v orig=%q ver=%q term=%q suffix=%q", ua, ok, orig, ver, term, suffix)
		}
		if !codexprim.IsLinuxUserAgent(ua) {
			t.Fatalf("preset %q failed IsLinuxUserAgent", ua)
		}
		p := ResolvePersona(ua, DefaultOriginator, OfficialVersion)
		if p.RuntimeOS != "linux" || p.Sandbox != "seccomp" || p.Arch != "x86_64" {
			t.Fatalf("preset %q resolved non-Linux Persona: %+v", ua, p)
		}
		for tagName, tagVal := range map[string]string{
			"app.version":    p.AppVersion,
			"originator":     p.Originator,
			"client_name":    p.ClientName,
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
				t.Fatalf("preset %q produced invalid OTel tag %s=%q", ua, tagName, tagVal)
			}
		}
	}

	// Deterministic across calls and case-normalized UUIDs, diverse across installation IDs.
	idA := "550e8400-e29b-41d4-a716-446655440000"
	uaA1 := DeterministicLinuxUserAgent(idA)
	uaA2 := DeterministicLinuxUserAgent("  " + strings.ToUpper(idA) + " ")
	if uaA1 != uaA2 || !seen[uaA1] {
		t.Fatalf("DeterministicLinuxUserAgent mismatch: %q vs %q", uaA1, uaA2)
	}
	distinct := make(map[string]bool)
	for i := 1; i <= 64; i++ {
		inst := codexprim.AccountInstallationID(int64(i))
		got := DeterministicLinuxUserAgent(inst)
		if !seen[got] {
			t.Fatalf("DeterministicLinuxUserAgent(%q) = %q not in official table", inst, got)
		}
		distinct[got] = true
	}
	if len(distinct) < 15 {
		t.Fatalf("expected wide diversification across 64 installation IDs, got only %d distinct presets", len(distinct))
	}
}
