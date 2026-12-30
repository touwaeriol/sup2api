package persona

import (
	"cmp"
	"slices"
	"strconv"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
)

const (
	// OfficialVersion is CARGO_PKG_VERSION of official codex-rs rust-v0.180.0.
	OfficialVersion = codexprim.DefaultOfficialVersion
	// DesktopOriginator is the official Codex Desktop app-server client name.
	DesktopOriginator = codexprim.DesktopOriginator
	// TUIOriginator is the interactive TUI app-server client name.
	TUIOriginator = codexprim.TUIOriginator
	// DefaultOriginator is the built-in default client originator (Linux · CLI).
	DefaultOriginator = codexprim.DefaultOriginator
	// LegacyOriginator is DEFAULT_ORIGINATOR in codex-rs ("codex_cli_rs").
	LegacyOriginator = codexprim.LegacyOriginator
	// DefaultUserAgent is the deterministic built-in Linux · CLI User-Agent.
	DefaultUserAgent = TUIOriginator + "/" + OfficialVersion +
		" (Ubuntu 24.4.0; x86_64) xterm-256color (" + TUIOriginator + "; " + OfficialVersion + ")"
)

var legacyHostGeneratedVersions = []string{
	"0.172.0", "0.173.0", "0.174.0",
	"0.175.0", "0.176.0", "0.177.0", "0.178.0", "0.179.0",
}

// Agent holds the resolved outbound User-Agent and Originator client headers.
type Agent struct {
	UserAgent  string
	Originator string
}

// ResolveAgent resolves an account's outbound (User-Agent, Originator) pair
// from account credentials, version-pin flag, plugin settings, and built-in defaults.
func ResolveAgent(acctUA, acctOrig string, pinVersion bool, settingsUA, settingsOrig string) Agent {
	resolvedAcctUA := ExplicitUserAgentWithPin(acctUA, pinVersion)
	ua := cmp.Or(resolvedAcctUA, ExplicitUserAgentWithPin(settingsUA, false), DefaultUserAgent)
	orig := cmp.Or(
		ExplicitOriginator(acctOrig, ua),
		FirstPartyOriginatorFromUserAgent(resolvedAcctUA),
		ExplicitOriginator(settingsOrig, ua),
		FirstPartyOriginatorFromUserAgent(ua),
		DefaultOriginator,
	)
	return Agent{
		UserAgent:  ua,
		Originator: orig,
	}
}

// ExplicitUserAgentWithPin resolves a stored User-Agent, treating former host
// defaults as unset and auto-upgrading unpinned first-party versions to OfficialVersion.
func ExplicitUserAgentWithPin(v string, pinned bool) string {
	trimmed := strings.TrimSpace(v)
	if trimmed == "" || IsLegacyDefaultUserAgent(trimmed) {
		return ""
	}
	return UpgradeFirstPartyUserAgent(trimmed, pinned)
}

// IsLegacyDefaultUserAgent reports whether ua matches a former host-generated
// codex_cli_rs/0.172..0.174 default User-Agent without an explicit client suffix.
func IsLegacyDefaultUserAgent(ua string) bool {
	orig, ver, _, _, suffix, ok := codexprim.ParseOfficialUserAgent(strings.TrimSpace(ua))
	if !ok {
		return false
	}
	if orig == LegacyOriginator && suffix == "" {
		return slices.Contains(legacyHostGeneratedVersions[:3], ver)
	}
	return false
}

// ExplicitOriginator resolves a stored originator, treating former defaults
// ("codex_cli_rs" and "codex-tui") as unset unless userAgent still explicitly names them.
func ExplicitOriginator(v, userAgent string) string {
	trimmed := strings.TrimSpace(v)
	if (trimmed == LegacyOriginator || trimmed == TUIOriginator) && !strings.HasPrefix(userAgent, trimmed+"/") {
		return ""
	}
	return trimmed
}

// IsFirstPartyOriginator reports whether orig is an official OpenAI first-party Codex originator.
func IsFirstPartyOriginator(orig string) bool {
	switch orig {
	case "codex-tui",
		"Codex Desktop",
		"Codex CLI",
		"codex_cli_rs",
		"codex_vscode",
		"codex_exec",
		"codex_atlas",
		"codex_chatgpt_desktop":
		return true
	default:
		return strings.HasPrefix(orig, "Codex ") && strings.TrimSpace(orig[len("Codex "):]) != ""
	}
}

// FirstPartyOriginatorFromUserAgent extracts the leading originator from ua
// when ua matches the official User-Agent grammar and names a first-party client.
func FirstPartyOriginatorFromUserAgent(ua string) string {
	orig, _, _, _, _, ok := codexprim.ParseOfficialUserAgent(ua)
	if !ok || !IsFirstPartyOriginator(orig) {
		return ""
	}
	return orig
}

// UpgradeFirstPartyUserAgent advances older or prerelease first-party Codex
// User-Agents to OfficialVersion unless pinned is true, preserving CalVer suffixes.
func UpgradeFirstPartyUserAgent(ua string, pinned bool) string {
	return UpgradeFirstPartyUserAgentTo(ua, OfficialVersion, pinned)
}

// UpgradeFirstPartyUserAgentTo advances older or prerelease first-party Codex
// User-Agents to targetVersion unless pinned is true, preserving CalVer suffixes.
func UpgradeFirstPartyUserAgentTo(ua, targetVersion string, pinned bool) string {
	target := cmp.Or(strings.TrimSpace(targetVersion), OfficialVersion)
	if pinned {
		return ua
	}
	orig, ver, sys, term, suffix, ok := codexprim.ParseOfficialUserAgent(ua)
	if !ok || !IsFirstPartyOriginator(orig) || !isOlderOrPrereleaseCodexVersion(ver, target) {
		return ua
	}
	out := orig + "/" + target + " (" + sys + ") " + term
	if suffix == "" {
		return out
	}
	if client, cver, hasSemi := strings.Cut(suffix, ";"); hasSemi && strings.TrimSpace(cver) == ver {
		return out + " (" + strings.TrimSpace(client) + "; " + target + ")"
	}
	return out + " (" + suffix + ")"
}

func isOlderOrPrereleaseCodexVersion(ver, target string) bool {
	maj, minVer, pat, hasPre, ok := parseCodexSemver(ver)
	if !ok {
		return false
	}
	tMaj, tMin, tPat, tHasPre, ok := parseCodexSemver(target)
	if !ok {
		return false
	}
	if maj != tMaj {
		return maj < tMaj
	}
	if minVer != tMin {
		return minVer < tMin
	}
	if pat != tPat {
		return pat < tPat
	}
	return hasPre && !tHasPre
}

func parseCodexSemver(v string) (major, minor, patch int, hasPrerelease, ok bool) {
	coreVer, pre, hasPre := strings.Cut(strings.TrimSpace(v), "-")
	if hasPre && pre == "" {
		return 0, 0, 0, false, false
	}
	parts := strings.Split(coreVer, ".")
	if len(parts) != 3 {
		return 0, 0, 0, false, false
	}
	maj, err1 := strconv.Atoi(parts[0])
	minVer, err2 := strconv.Atoi(parts[1])
	pat, err3 := strconv.Atoi(parts[2])
	if err1 != nil || err2 != nil || err3 != nil || maj < 0 || minVer < 0 || pat < 0 {
		return 0, 0, 0, false, false
	}
	return maj, minVer, pat, hasPre, true
}
