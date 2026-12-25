package codex

import (
	"context"
	"reflect"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

// nonLinuxUserAgents are User-Agents naming macOS, Windows, or non-Linux systems.
var nonLinuxUserAgents = []string{
	"codex-tui/0.179.0 (Mac OS 15.5.0; arm64) Apple_Terminal/455 (codex-tui; 0.179.0)",
	"codex_cli_rs/0.179.0 (Windows 10.0.26100; x86_64) WindowsTerminal",
	"codex_cli_rs/0.179.0 (FreeBSD 14.2; x86_64) xterm",
	"Mozilla/5.0 (X11; Linux x86_64)",
	"my-custom-agent/2.0",
	"codex-tui/0.179.0",
}

// linuxUserAgents are User-Agents naming Linux or a known distribution.
var linuxUserAgents = []string{
	"codex-tui/0.179.0 (Debian 13.0.0; x86_64) xterm-256color (codex-tui; 0.179.0)",
	"codex-tui/0.179.0 (Ubuntu 24.4.0; aarch64) tmux-256color (codex-tui; 0.179.0)",
	"codex_cli_rs/0.173.0 (Arch Linux rolling; x86_64) kitty",
	"codex-tui/0.179.0 (Fedora 41.0.0; x86_64) gnome-terminal (codex-tui; 0.179.0)",
	"my-agent/1 (Linux 6.12.0; x86_64) xterm",
	"my-agent/1 (Rocky Linux 9.5.0; x86_64)",
	"my-agent/1 (NixOS 24.11; aarch64) alacritty",
}

func TestIsLinuxUserAgent(t *testing.T) {
	for _, ua := range linuxUserAgents {
		if !isLinuxUserAgent(ua) {
			t.Errorf("isLinuxUserAgent(%q) = false", ua)
		}
	}
	for _, ua := range nonLinuxUserAgents {
		if isLinuxUserAgent(ua) {
			t.Errorf("isLinuxUserAgent(%q) = true", ua)
		}
	}
}

func TestSavedUserAgentAcceptsOfficialDesktopAndCLIPresets(t *testing.T) {
	iss := newFakeIssuer(t)
	h := startPlugin(t, newTestPlugin(testEndpoints(iss.srv.URL)))
	const inst = `,"installation_id":"550e8400-e29b-41d4-a716-446655440000"`
	accepted := append([]string{
		"",
		"Codex Desktop/0.179.0 (Ubuntu 24.4.0; x86_64) unknown (Codex Desktop; 26.1215.22330)",
		"codex-tui/0.179.0 (Debian 13.0.0; x86_64) xterm-256color (codex-tui; 0.179.0)",
		"codex_cli_rs/0.179.0 (Fedora 41.0.0; x86_64) kitty",
	}, persona.NewAccountLinuxUserAgents()...)
	for _, ua := range accepted {
		r, err := h.Platform.ValidateCredentials(context.Background(), &pluginv1.ValidateCredentialsRequest{
			AccountType: TypeDevice, CredentialsJson: `{"access_token":"x","user_agent":"` + ua + `"` + inst + `}`,
		})
		if err != nil || len(r.GetErrors()) != 0 {
			t.Errorf("accepted %q: err=%v errors=%v", ua, err, r.GetErrors())
		}
	}
	for _, nonLinux := range []string{
		"Codex Desktop/0.179.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)",
		"codex-tui/0.179.0 (Mac OS 15.7.1; arm64) Apple_Terminal/455 (codex-tui; 0.179.0)",
		"Codex Desktop/0.179.0 (Windows 10.0.26100; x86_64) unknown (Codex Desktop; 26.1215.22330)",
		"codex-tui/0.179.0 (Windows 10.0.26100; x86_64) WindowsTerminal (codex-tui; 0.179.0)",
	} {
		r, err := h.Platform.ValidateCredentials(context.Background(), &pluginv1.ValidateCredentialsRequest{
			AccountType: TypeDevice, CredentialsJson: `{"access_token":"x","user_agent":"` + nonLinux + `"` + inst + `}`,
		})
		if err != nil || len(r.GetErrors()) != 1 || r.GetErrors()[0].GetField() != "user_agent" || r.GetErrors()[0].GetCode() != "linux_only" {
			t.Errorf("non-Linux %q must be rejected with linux_only, got err=%v errors=%v", nonLinux, err, r.GetErrors())
		}
	}
}

func TestUpgradeFirstPartyUserAgent(t *testing.T) {
	v := OfficialVersion
	for in, want := range map[string]string{
		"codex-tui/0.174.0 (Debian 13.0.0; x86_64) xterm-256color (codex-tui; 0.174.0)":                 "codex-tui/" + v + " (Debian 13.0.0; x86_64) xterm-256color (codex-tui; " + v + ")",
		"codex_cli_rs/0.172.0 (Ubuntu 24.4.0; aarch64) kitty":                                           "codex_cli_rs/" + v + " (Ubuntu 24.4.0; aarch64) kitty",
		"codex_cli_rs/0.177.3 (Ubuntu 24.4.0; x86_64) bash (codex_exec; 0.177.3)":                       "codex_cli_rs/" + v + " (Ubuntu 24.4.0; x86_64) bash (codex_exec; " + v + ")",
		"Codex Desktop/0.179.0-alpha.5.1 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)": "Codex Desktop/" + v + " (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)",
		"codex_exec/0.174.0 (Debian 13.0.0; x86_64) xterm (codex_exec; 0.174.0)":                        "codex_exec/" + v + " (Debian 13.0.0; x86_64) xterm (codex_exec; " + v + ")",
		UserAgent: UserAgent,
		// Not the official shape or originator: as it is.
		"custom_agent/0.174.0 (Debian 13.0.0; x86_64) xterm (custom_agent; 0.174.0)": "custom_agent/0.174.0 (Debian 13.0.0; x86_64) xterm (custom_agent; 0.174.0)",
		"my-agent/1 (Linux 6.12.0; x86_64) xterm":                                    "my-agent/1 (Linux 6.12.0; x86_64) xterm",
		"codex-tui/0.174.0":                         "codex-tui/0.174.0",
		"codex-tui/0.174.0 (Debian 13.0.0; x86_64)": "codex-tui/0.174.0 (Debian 13.0.0; x86_64)",
		"": "",
	} {
		if got := upgradeFirstPartyUserAgent(in, false); got != want {
			t.Errorf("upgradeFirstPartyUserAgent(%q) = %q, want %q", in, got, want)
		}
	}
}

// The freeze writes the current User-Agent and the derived installation_id
// on an account without them, once; an account with its own keeps it; the
// rollback removes only the User-Agent it wrote.
func TestFreezeAgent(t *testing.T) {
	const ua = "codex-tui/0.178.0 (Debian 13.0.0; x86_64) xterm-256color (codex-tui; 0.178.0)"
	const id = 42
	bare := map[string]any{"access_token": "******", "expires_at": float64(1800000000)}

	got, changed := FreezeAgent(id, bare, ua)
	want := map[string]any{"access_token": "******", "expires_at": float64(1800000000),
		"user_agent": ua, FrozenUserAgentField: ua, "installation_id": installationID(id)}
	if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(changed, []string{"user_agent", "installation_id"}) {
		t.Fatalf("freeze = %v %v", got, changed)
	}
	if _, ok := bare["user_agent"]; ok {
		t.Fatal("the input was changed")
	}
	// The written installation_id is the one the upstream already received.
	if got["installation_id"] != legacyInstallationID(&pluginv1.Account{Id: id, CredentialsJson: `{"access_token":"x"}`}) {
		t.Fatal("installation_id differs from legacyInstallationID")
	}
	// Idempotent.
	again, changed := FreezeAgent(id, got, "codex-tui/0.179.0 (Debian 14.0.0; x86_64) xterm (codex-tui; 0.179.0)")
	if len(changed) != 0 || !reflect.DeepEqual(again, got) {
		t.Fatalf("second freeze = %v %v", again, changed)
	}
	// Own values are kept; only the missing one is written.
	own := map[string]any{"user_agent": "my-agent/1 (Linux 6.12.0; x86_64) xterm", "installation_id": ""}
	if out, changed := FreezeAgent(id, own, ua); !reflect.DeepEqual(changed, []string{"installation_id"}) ||
		out["user_agent"] != own["user_agent"] || out[FrozenUserAgentField] != nil {
		t.Fatalf("freeze with own user_agent = %v %v", out, changed)
	}
	if out, changed := FreezeAgent(id, map[string]any{"user_agent": " ", "installation_id": "550e8400-e29b-41d4-a716-446655440000"}, ua); !reflect.DeepEqual(changed, []string{"user_agent"}) ||
		out["installation_id"] != "550e8400-e29b-41d4-a716-446655440000" {
		t.Fatalf("freeze with own installation_id = %v %v", out, changed)
	}
	if out, changed := FreezeAgent(id, nil, ua); len(changed) != 2 || out["user_agent"] != ua {
		t.Fatalf("freeze of nil = %v %v", out, changed)
	}

	// Rollback: the written User-Agent and the record go, installation_id stays.
	back, changed := UnfreezeAgent(got)
	if !reflect.DeepEqual(back, map[string]any{"access_token": "******", "expires_at": float64(1800000000), "installation_id": installationID(id)}) ||
		!reflect.DeepEqual(changed, []string{"user_agent", FrozenUserAgentField}) {
		t.Fatalf("rollback = %v %v", back, changed)
	}
	if again, changed := UnfreezeAgent(back); len(changed) != 0 || !reflect.DeepEqual(again, back) {
		t.Fatalf("second rollback = %v %v", again, changed)
	}
	// An operator changed the frozen value since: it stays, the record goes.
	edited := map[string]any{"user_agent": "my-agent/1 (Linux 6.12.0; x86_64) xterm", FrozenUserAgentField: ua}
	if out, changed := UnfreezeAgent(edited); out["user_agent"] != edited["user_agent"] || out[FrozenUserAgentField] != nil ||
		!reflect.DeepEqual(changed, []string{FrozenUserAgentField}) {
		t.Fatalf("rollback of an edited account = %v %v", out, changed)
	}
}

// An account storing a former default User-Agent has none of its own: the
// runtime already sends the current default for it, so the freeze writes that
// one, and its rollback lets the account follow the default again.
func TestFreezeAgentReplacesAFormerDefault(t *testing.T) {
	const ua = "codex-tui/0.178.0 (Debian 13.0.0; x86_64) xterm-256color (codex-tui; 0.178.0)"
	if len(legacyDefaultUserAgents) == 0 {
		t.Fatal("no former default User-Agents")
	}
	for legacy := range legacyDefaultUserAgents {
		creds := map[string]any{"user_agent": legacy, "installation_id": installationID(7)}
		got, changed := FreezeAgent(7, creds, ua)
		if !reflect.DeepEqual(changed, []string{"user_agent"}) || got["user_agent"] != ua || got[FrozenUserAgentField] != ua {
			t.Fatalf("freeze of former default %q = %v %v", legacy, got, changed)
		}
		if back, _ := UnfreezeAgent(got); back["user_agent"] != nil {
			t.Fatalf("rollback of former default %q = %v", legacy, back)
		}
	}
}

// GET /agent/default answers the User-Agent of an account without its own:
// the settings', else the built-in one, as sent.
func TestDefaultAgentRoute(t *testing.T) {
	h := startPlugin(t, mustPlugin(DefaultEndpoints))
	read := func() string {
		t.Helper()
		var got DefaultAgent
		mustData(t, h.Do("GET", DefaultAgentPath, nil, nil).GetBody(), &got)
		return got.UserAgent
	}
	if got := read(); got != UserAgent {
		t.Fatalf("default = %q, want %q", got, UserAgent)
	}
	if errs := h.Configure(map[string]string{"user_agent": "codex_cli_rs/0.174.0 (Fedora 41.0.0; x86_64) gnome-terminal"}, nil); len(errs) > 0 {
		t.Fatal(errs)
	}
	if got := read(); got != "codex_cli_rs/"+OfficialVersion+" (Fedora 41.0.0; x86_64) gnome-terminal" {
		t.Fatalf("settings default = %q", got)
	}
}
