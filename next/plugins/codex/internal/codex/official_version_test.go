package codex

import (
	"os"
	"regexp"
	"testing"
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
	// The console's presets.
	{"../../ui/native/src/uaPresets.ts", regexp.MustCompile(`CODEX_CLI_VERSION = '([^']+)'`)},
	// The console's hints and the manifest's description name the default
	// User-Agent.
	{"../../ui/native/src/messages.ts", regexp.MustCompile(`codex-tui/([0-9][0-9.]*[0-9])|\(codex-tui; ([0-9][0-9.]*[0-9])\)`)},
	{"../../manifest.json", regexp.MustCompile(`codex-tui/([0-9][0-9.]*[0-9])|\(codex-tui; ([0-9][0-9.]*[0-9])\)`)},
}

// Every file naming the official version names OfficialVersion.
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
}

// The console's former preset versions never include the current one, or a
// current preset would show as a former one.
func TestLegacyPresetVersionsExcludeOfficial(t *testing.T) {
	b, err := os.ReadFile("../../ui/native/src/uaPresets.ts")
	if err != nil {
		t.Fatal(err)
	}
	set := regexp.MustCompile(`LEGACY_PRESET_VERSIONS = new Set\(\[([^\]]*)\]\)`).FindSubmatch(b)
	if set == nil {
		t.Fatal("no LEGACY_PRESET_VERSIONS in uaPresets.ts")
	}
	for _, v := range regexp.MustCompile(`'([^']+)'`).FindAllSubmatch(set[1], -1) {
		if string(v[1]) == OfficialVersion {
			t.Errorf("LEGACY_PRESET_VERSIONS includes OfficialVersion %s", OfficialVersion)
		}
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
