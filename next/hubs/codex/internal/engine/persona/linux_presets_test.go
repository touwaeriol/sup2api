package persona

import (
	"strconv"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
)

func TestDefaultLinuxClientIdentity(t *testing.T) {
	const consolePreset = "codex-tui/" + OfficialVersion + " (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; " + OfficialVersion + ")"
	if orig, ua := DefaultLinuxClientIdentity("  "); orig != TUIOriginator || ua != consolePreset {
		t.Fatalf("without an installation id = %q %q, want the console preset", orig, ua)
	}

	seen := map[string]bool{}
	for i := range 500 {
		id := "installation-" + strconv.Itoa(i)
		orig, ua := DefaultLinuxClientIdentity(id)
		if _, again := DefaultLinuxClientIdentity(" " + id + "\n"); again != ua {
			t.Fatalf("%s changed from %q to %q", id, ua, again)
		}
		seen[ua] = true

		name, version, _, _, suffix, ok := codexprim.ParseOfficialUserAgent(ua)
		if !ok || name != orig || version != OfficialVersion || suffix != orig+"; "+OfficialVersion {
			t.Fatalf("%q is no official user agent", ua)
		}
		agent := ResolveAgent(ua, orig, false, "", "")
		if agent.UserAgent != ua || agent.Originator != orig {
			t.Fatalf("resolved to %+v, want %q %q unchanged", agent, orig, ua)
		}
		p := ResolvePersona(agent.UserAgent, agent.Originator, OfficialVersion)
		if p.RuntimeOS != "linux" || p.TLSProfile() != "native" || p.Sandbox != "seccomp" || p.Arch != "x86_64" {
			t.Fatalf("%q resolves to %+v", ua, p)
		}
		for _, tagVal := range []string{p.OtelOS, p.OSVersion, p.Terminal, p.Sandbox} {
			if !IsValidOTelTagValue(tagVal) {
				t.Fatalf("%q produced invalid OTel tag %q", ua, tagVal)
			}
		}
	}
	wantTotal := len(linuxPresetOSLabels) * len(linuxPresetTerminals)
	if wantTotal != 30 || len(seen) != wantTotal {
		t.Fatalf("500 installations use %d identities, want all %d (30)", len(seen), wantTotal)
	}
}

func TestStoredLinuxIdentityFollowsTheOfficialVersion(t *testing.T) {
	_, ua := DefaultLinuxClientIdentity("x")
	next := UpgradeFirstPartyUserAgentTo(ua, "9.9.9", false)
	name, version, _, _, suffix, ok := codexprim.ParseOfficialUserAgent(next)
	if !ok || name != TUIOriginator || version != "9.9.9" || suffix != TUIOriginator+"; 9.9.9" {
		t.Fatalf("upgraded to %q", next)
	}
}

func TestAccountsWithoutIdentityDeriveDeterministicLinuxCLIAndRespectExplicitOverrides(t *testing.T) {
	agent := ResolveAgent("", "", false, "", "")
	if agent.UserAgent != DefaultUserAgent || agent.Originator != DefaultOriginator {
		t.Fatalf("resolved to %+v", agent)
	}
	if got := ResolvePersona(agent.UserAgent, agent.Originator, OfficialVersion).TLSProfile(); got != "native" {
		t.Fatalf("TLS profile %q, want native", got)
	}

	const instID = "7d9f3f0e-52a5-4c0c-9a53-0f3f1f0a4b11"
	wantOrig, wantUA := DefaultLinuxClientIdentity(instID)
	instAgent := ResolveAgentForInstallation("", "", false, "", "", instID)
	if instAgent.Originator != wantOrig || instAgent.UserAgent != wantUA {
		t.Fatalf("ResolveAgentForInstallation = %+v, want %q %q", instAgent, wantOrig, wantUA)
	}

	macDeskUA := FormatDesktopUserAgent("Mac OS 15.7.1", "arm64", "unknown")
	winCLIUA := "codex-tui/0.180.0 (Windows 10.0.26100; x86_64) WindowsTerminal (codex-tui; 0.180.0)"
	if got := ResolveAgentForInstallation(macDeskUA, DesktopOriginator, false, "", "", instID); got.UserAgent != macDeskUA || got.Originator != DesktopOriginator {
		t.Fatalf("explicit account MacOS Desktop overridden: %+v", got)
	}
	if got := ResolveAgentForInstallation("", "", false, winCLIUA, TUIOriginator, instID); got.UserAgent != winCLIUA || got.Originator != TUIOriginator {
		t.Fatalf("explicit settings Windows CLI overridden: %+v", got)
	}
	if got := ResolveAgentForInstallation("CustomClient/1.0", TUIOriginator, false, macDeskUA, DesktopOriginator, instID); got.Originator != TUIOriginator || got.UserAgent != "CustomClient/1.0" {
		t.Fatalf("explicit codex-tui originator swallowed: %+v", got)
	}
	// Originator-only configurations with non-empty installationID never produce cross-client mismatch.
	if got := ResolveAgentForInstallation("", TUIOriginator, false, macDeskUA, DesktopOriginator, instID); got.Originator != TUIOriginator || got.UserAgent != wantUA {
		t.Fatalf("codex-tui originator-only with installationID = %+v, want %q %q", got, TUIOriginator, wantUA)
	}
	if got := ResolveAgentForInstallation("", DesktopOriginator, false, winCLIUA, TUIOriginator, instID); got.Originator != DesktopOriginator || got.UserAgent != macDeskUA {
		t.Fatalf("Codex Desktop originator-only with installationID = %+v, want %q %q", got, DesktopOriginator, macDeskUA)
	}
}

func TestRequireProxySetting(t *testing.T) {
	if (*Settings)(nil).EffectiveRequireProxy() || DefaultSettings().EffectiveRequireProxy() {
		t.Fatal("require_proxy must be off by default")
	}
	s, _, err := ParseAndValidateSettings([]byte(`{"require_proxy":true}`))
	if err != nil || !s.EffectiveRequireProxy() {
		t.Fatalf("settings = %+v, %v", s, err)
	}
	if _, _, err := ParseAndValidateSettings([]byte(`{"require_proxy":"yes"}`)); err == nil {
		t.Fatal("a string was accepted")
	}
}
