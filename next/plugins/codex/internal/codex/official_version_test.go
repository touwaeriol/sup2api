package codex

import (
	"os"
	"regexp"
	"slices"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
)

// officialVersionSources are the files outside this package naming the
// official Codex CLI version the plugin aligns with, each with the pattern
// whose first group is that version. All of them change together with
// OfficialVersion.
var officialVersionSources = []struct {
	path string
	re   *regexp.Regexp
}{
	// The helper reports it as its own version (CODEX_VERSION).
	{"../../../../codex-cli/Cargo.toml", regexp.MustCompile(`(?m)^version = "([^"]+)"`)},
	// The console's presets (messages.ts interpolates {version} from CODEX_CLI_VERSION).
	{"../../ui/native/src/presets/catalog.ts", regexp.MustCompile(`CODEX_CLI_VERSION = '([^']+)'`)},
	// The manifest's description names the default User-Agent.
	{"../../manifest.json", regexp.MustCompile(`(?:Codex Desktop|codex-tui)/([0-9][0-9.]*[0-9])|\(codex-tui; ([0-9][0-9.]*[0-9])\)`)},
}

// Every file naming the official version names OfficialVersion, and messages.ts
// uses {version} interpolation instead of hardcoding a stale CLI version.
func TestOfficialVersionEverywhere(t *testing.T) {
	for _, src := range officialVersionSources {
		b, err := os.ReadFile(src.path)
		if err != nil {
			t.Fatal(err)
		}
		matches := src.re.FindAllSubmatch(b, -1)
		if len(matches) == 0 {
			t.Errorf("%s names no official version", src.path)
		}
		for _, m := range matches {
			if v := firstGroup(m); v != OfficialVersion {
				t.Errorf("%s names %s in %q, want OfficialVersion %s", src.path, v, m[0], OfficialVersion)
			}
		}
	}
	msgBytes, err := os.ReadFile("../../ui/native/src/messages.ts")
	if err != nil {
		t.Fatal(err)
	}
	if stale := regexp.MustCompile(`(?:codex-tui|Codex Desktop)/[0-9]`).Find(msgBytes); stale != nil {
		t.Errorf("messages.ts hardcodes version %q; use {version} interpolated from CODEX_CLI_VERSION", stale)
	}
}

// The console's preset recognizer accepts OfficialVersion without treating it
// as a legacy version.
func TestPresetVersionAlignsWithOfficial(t *testing.T) {
	b, err := os.ReadFile("../../ui/native/src/presets/catalog.ts")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`CODEX_CLI_VERSION = '([^']+)'`).FindSubmatch(b)
	if m == nil || string(m[1]) != OfficialVersion {
		t.Fatalf("presets/catalog.ts CODEX_CLI_VERSION = %q, want %q", m, OfficialVersion)
	}
}

func TestLinuxDistroPrefixesMatchTheConsole(t *testing.T) {
	b, err := os.ReadFile("../../ui/native/src/presets/catalog.ts")
	if err != nil {
		t.Fatal(err)
	}
	block := regexp.MustCompile(`(?s)export const LINUX_DISTRO_PREFIXES = \[(.*?)\] as const`).FindSubmatch(b)
	if block == nil {
		t.Fatal("LINUX_DISTRO_PREFIXES not found in presets/catalog.ts")
	}
	matches := regexp.MustCompile(`'([^']+)'`).FindAllSubmatch(block[1], -1)
	got := make([]string, 0, len(matches))
	for _, m := range matches {
		got = append(got, string(m[1]))
	}
	if !slices.Equal(got, codexprim.LinuxDistroPrefixes) {
		t.Fatalf("uaPresets.ts LINUX_DISTRO_PREFIXES mismatch:\n got: %q\nwant: %q", got, codexprim.LinuxDistroPrefixes)
	}
}

// firstGroup is the first non-empty group of a match.
func firstGroup(m [][]byte) string {
	for _, g := range m[1:] {
		if len(g) > 0 {
			return string(g)
		}
	}
	return ""
}
