package persona

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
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
	// DefaultUserAgent is the deterministic built-in Linux · CLI User-Agent (preset index 0).
	DefaultUserAgent = TUIOriginator + "/" + OfficialVersion +
		" (Ubuntu 24.4.0; x86_64) xterm-256color (" + TUIOriginator + "; " + OfficialVersion + ")"
	// DefaultDesktopUserAgent is the official macOS Codex Desktop User-Agent paired with DesktopOriginator.
	DefaultDesktopUserAgent = DesktopOriginator + "/" + OfficialVersion +
		" (Mac OS 15.7.1; arm64) unknown (" + DesktopOriginator + "; " + codexprim.DefaultDesktopCalVer + ")"
)

var (
	legacyHostGeneratedVersions = []string{
		"0.172.0", "0.173.0", "0.174.0",
		"0.175.0", "0.176.0", "0.177.0", "0.178.0", "0.179.0",
	}
	linuxPresetOSLabels = []string{
		"Ubuntu 24.4.0",
		"Ubuntu 22.4.0",
		"Debian 12.0.0",
		"Debian 13.0.0",
		"Fedora 41.0.0",
		"Arch Linux Unknown",
	}
	linuxPresetTerminals = []string{
		"xterm-256color",
		"tmux-256color",
		"vscode/1.105.1",
		"Alacritty",
		"WezTerm/20240203-110809-5046fc22",
	}
)

// Agent holds the resolved outbound User-Agent and Originator client headers.
type Agent struct {
	UserAgent  string
	Originator string
}

// DefaultLinuxClientIdentity deterministically selects one of the 30 official Linux · CLI
// (codex-tui) presets from installationID, falling back to preset 0 when installationID is empty.
func DefaultLinuxClientIdentity(installationID string) (originator, userAgent string) {
	total := len(linuxPresetOSLabels) * len(linuxPresetTerminals)
	idx := 0
	if id := strings.TrimSpace(installationID); id != "" {
		sum := sha256.Sum256([]byte(id))
		idx = int(binary.BigEndian.Uint64(sum[:8]) % uint64(total))
	}
	osLabel := linuxPresetOSLabels[idx/len(linuxPresetTerminals)]
	term := linuxPresetTerminals[idx%len(linuxPresetTerminals)]
	ua := TUIOriginator + "/" + OfficialVersion + " (" + osLabel + "; x86_64) " + term +
		" (" + TUIOriginator + "; " + OfficialVersion + ")"
	return TUIOriginator, ua
}

// ResolveAgent resolves an account's outbound (User-Agent, Originator) pair
// from account credentials, version-pin flag, plugin settings, and built-in defaults.
func ResolveAgent(acctUA, acctOrig string, pinVersion bool, settingsUA, settingsOrig string) Agent {
	return ResolveAgentForInstallation(acctUA, acctOrig, pinVersion, settingsUA, settingsOrig, "")
}

// ResolveAgentForInstallation resolves an account's outbound (User-Agent, Originator)
// pair, keeping Originator and User-Agent coherent when only originator is explicitly set,
// and deterministically deriving from 30 Linux · CLI presets by installationID when unset.
func ResolveAgentForInstallation(acctUA, acctOrig string, pinVersion bool, settingsUA, settingsOrig, installationID string) Agent {
	resolvedAcctUA := ExplicitUserAgentWithPin(acctUA, pinVersion)
	resolvedSettingsUA := ExplicitUserAgentWithPin(settingsUA, false)
	explicitAcctOrig := ExplicitOriginator(stripLegacyOriginatorPair(acctUA, acctOrig), resolvedAcctUA)
	explicitSettingsOrig := ExplicitOriginator(stripLegacyOriginatorPair(settingsUA, settingsOrig), resolvedSettingsUA)

	if resolvedAcctUA != "" {
		orig := cmp.Or(explicitAcctOrig, FirstPartyOriginatorFromUserAgent(resolvedAcctUA), DefaultOriginator)
		return Agent{UserAgent: resolvedAcctUA, Originator: orig}
	}
	if explicitAcctOrig != "" {
		ua := defaultUserAgentForOriginator(explicitAcctOrig, installationID)
		if strings.HasPrefix(resolvedSettingsUA, explicitAcctOrig+"/") {
			ua = resolvedSettingsUA
		}
		return Agent{UserAgent: ua, Originator: explicitAcctOrig}
	}
	if resolvedSettingsUA != "" {
		orig := cmp.Or(explicitSettingsOrig, FirstPartyOriginatorFromUserAgent(resolvedSettingsUA), DefaultOriginator)
		return Agent{UserAgent: resolvedSettingsUA, Originator: orig}
	}
	if explicitSettingsOrig != "" {
		return Agent{
			UserAgent:  defaultUserAgentForOriginator(explicitSettingsOrig, installationID),
			Originator: explicitSettingsOrig,
		}
	}
	defOrig, defUA := DefaultLinuxClientIdentity(installationID)
	return Agent{UserAgent: defUA, Originator: defOrig}
}

func defaultUserAgentForOriginator(orig, installationID string) string {
	switch orig {
	case "", TUIOriginator:
		_, ua := DefaultLinuxClientIdentity(installationID)
		return ua
	case DesktopOriginator:
		return DefaultDesktopUserAgent
	case "codex_exec":
		return "codex_exec/" + OfficialVersion + " (Ubuntu 24.4.0; x86_64) dumb"
	case "codex_chatgpt_desktop", "codex_atlas":
		return orig + "/" + OfficialVersion + " (Mac OS 15.7.1; arm64) unknown (" + orig + "; " + OfficialVersion + ")"
	default:
		return orig + "/" + OfficialVersion + " (Ubuntu 24.4.0; x86_64) xterm-256color (" + orig + "; " + OfficialVersion + ")"
	}
}

func stripLegacyOriginatorPair(rawUA, rawOrig string) string {
	orig := strings.TrimSpace(rawOrig)
	if orig == "" {
		return ""
	}
	if IsLegacyDefaultUserAgent(rawUA) && (orig == TUIOriginator || orig == LegacyOriginator) {
		return ""
	}
	return orig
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

// ExplicitOriginator resolves a stored originator, treating the former
// "codex_cli_rs" host default as unset unless userAgent still explicitly names it.
func ExplicitOriginator(v, userAgent string) string {
	trimmed := strings.TrimSpace(v)
	if trimmed == LegacyOriginator && !strings.HasPrefix(userAgent, trimmed+"/") {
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
