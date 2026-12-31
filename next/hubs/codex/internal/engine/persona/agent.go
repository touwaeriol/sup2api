package persona

import (
	"cmp"
	"strconv"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
)

// Agent holds the resolved outbound User-Agent and Originator client headers.
type Agent struct {
	UserAgent  string
	Originator string
}

// SetHeaders writes a's User-Agent and Originator headers into h and returns h.
func (a Agent) SetHeaders(h map[string]string) map[string]string {
	if h == nil {
		h = make(map[string]string, 2)
	}
	h["User-Agent"] = a.UserAgent
	h["Originator"] = a.Originator
	return h
}

// ResolveAgent resolves an account's outbound (User-Agent, Originator) pair
// from account credentials, version-pin flag, plugin settings, and built-in defaults.
func ResolveAgent(acctUA, acctOrig string, pinVersion bool, settingsUA, settingsOrig string) Agent {
	return ResolveAgentForInstallation(acctUA, acctOrig, pinVersion, settingsUA, settingsOrig, "")
}

// ResolveAgentForInstallation resolves an account's outbound (User-Agent, Originator)
// pair as a self-consistent unit at the winning configuration tier (account -> settings -> default),
// ensuring UserAgent and Originator never mismatch across tiers or partial configurations.
func ResolveAgentForInstallation(acctUA, acctOrig string, pinVersion bool, settingsUA, settingsOrig, installationID string) Agent {
	resolvedAcctUA := ExplicitUserAgentWithPin(acctUA, pinVersion)
	expAcctOrig := ExplicitOriginator(stripLegacyOriginatorPair(acctUA, acctOrig), resolvedAcctUA)
	if resolvedAcctUA != "" || expAcctOrig != "" {
		return resolveTierAgent(resolvedAcctUA, expAcctOrig, installationID)
	}

	resolvedSettingsUA := ExplicitUserAgentWithPin(settingsUA, false)
	expSettingsOrig := ExplicitOriginator(stripLegacyOriginatorPair(settingsUA, settingsOrig), resolvedSettingsUA)
	if resolvedSettingsUA != "" || expSettingsOrig != "" {
		return resolveTierAgent(resolvedSettingsUA, expSettingsOrig, installationID)
	}

	if strings.TrimSpace(installationID) != "" {
		orig, ua := DefaultLinuxClientIdentity(installationID)
		return Agent{UserAgent: ua, Originator: orig}
	}
	return Agent{UserAgent: DefaultUserAgent, Originator: DefaultOriginator}
}

func resolveTierAgent(resolvedUA, expOrig, installationID string) Agent {
	if resolvedUA != "" {
		if fpOrig := FirstPartyOriginatorFromUserAgent(resolvedUA); fpOrig != "" {
			return Agent{UserAgent: resolvedUA, Originator: fpOrig}
		}
		if parsedOrig, _, _, _, _, ok := codexprim.ParseOfficialUserAgent(resolvedUA); ok && expOrig == "" {
			return Agent{UserAgent: resolvedUA, Originator: parsedOrig}
		}
		return Agent{UserAgent: resolvedUA, Originator: cmp.Or(expOrig, DefaultOriginator)}
	}
	return Agent{
		UserAgent:  defaultUserAgentForOriginator(expOrig, installationID),
		Originator: expOrig,
	}
}

func defaultUserAgentForOriginator(orig, installationID string) string {
	switch orig {
	case DesktopOriginator:
		return FormatDesktopUserAgent("Mac OS 15.7.1", "arm64", "unknown")
	case TUIOriginator:
		if strings.TrimSpace(installationID) != "" {
			_, ua := DefaultLinuxClientIdentity(installationID)
			return ua
		}
		return DefaultUserAgent
	case "codex_chatgpt_desktop", "codex_atlas":
		return FormatCodexUserAgent(orig, "Mac OS 15.7.1", "arm64", "unknown")
	case "codex_exec":
		return SanitizeUserAgentASCII(orig + "/" + OfficialVersion + " (Ubuntu 24.4.0; x86_64) dumb")
	default:
		return FormatCodexUserAgent(orig, "Ubuntu 24.4.0", "x86_64", "xterm-256color")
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

// ExplicitUserAgent resolves a stored User-Agent without version pinning.
func ExplicitUserAgent(v string) string {
	return ExplicitUserAgentWithPin(v, false)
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

// ExplicitOriginator resolves a stored originator, treating the former
// "codex_cli_rs" host default as unset unless userAgent explicitly names it.
func ExplicitOriginator(v, userAgent string) string {
	trimmed := strings.TrimSpace(v)
	if trimmed == LegacyOriginator && !strings.HasPrefix(userAgent, trimmed+"/") {
		return ""
	}
	return trimmed
}

// IsFirstPartyOriginator reports whether orig is an official OpenAI first-party
// Codex originator, matching codex-rs/login/src/auth/default_client.rs:143-152
// and codex-rs/exec/src/lib.rs:308 ("codex_exec").
func IsFirstPartyOriginator(orig string) bool {
	switch orig {
	case "codex-tui", "Codex Desktop", "Codex CLI", "codex_cli_rs",
		"codex_vscode", "codex_exec", "codex_atlas", "codex_chatgpt_desktop":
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
	if suffix != "" {
		if client, cver, hasSemi := strings.Cut(suffix, ";"); hasSemi && strings.TrimSpace(cver) == ver {
			out += " (" + strings.TrimSpace(client) + "; " + target + ")"
		} else {
			out += " (" + suffix + ")"
		}
	}
	return out
}

func isOlderOrPrereleaseCodexVersion(ver, target string) bool {
	maj, minVer, pat, hasPre, ok1 := parseCodexSemver(ver)
	tMaj, tMin, tPat, tHasPre, ok2 := parseCodexSemver(target)
	if !ok1 || !ok2 {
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
