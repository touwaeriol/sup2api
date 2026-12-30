// Package persona unifies official Codex client identity, pure-file host OS
// and terminal detection, plugin settings validation, telemetry persona
// attributes, OTel tag validation, and ChatGPT plan catalog helpers.
package persona

import (
	"os"
	"runtime"
	"strconv"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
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
	DefaultUserAgent = "codex-tui/" + OfficialVersion + " (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; " + OfficialVersion + ")"
)

// FormatDesktopUserAgent formats an official Codex Desktop User-Agent:
// "Codex Desktop/{version} ({os}; {arch}) {terminal} (Codex Desktop; {calver})".
func FormatDesktopUserAgent(osLabel, arch, term string) string {
	candidate := DesktopOriginator + "/" + OfficialVersion + " (" + osLabel + "; " + arch + ") " + term +
		" (" + DesktopOriginator + "; " + codexprim.DefaultDesktopCalVer + ")"
	return SanitizeUserAgentASCII(candidate)
}

// FormatCodexUserAgent formats get_codex_user_agent() for an app-server
// process initialized by client originator:
// "{originator}/{version} ({os}; {arch}) {terminal} ({originator}; {version})".
func FormatCodexUserAgent(originator, osLabel, arch, term string) string {
	candidate := originator + "/" + OfficialVersion + " (" + osLabel + "; " + arch + ") " + term +
		" (" + originator + "; " + OfficialVersion + ")"
	return SanitizeUserAgentASCII(candidate)
}

// SanitizeUserAgentASCII replaces non-printable ASCII runes with '_' and falls
// back to "{DefaultOriginator}/{OfficialVersion}" if blank.
func SanitizeUserAgentASCII(candidate string) string {
	var sb strings.Builder
	sb.Grow(len(candidate))
	for _, r := range candidate {
		if r >= ' ' && r <= '~' {
			sb.WriteByte(byte(r))
		} else {
			sb.WriteByte('_')
		}
	}
	res := strings.TrimSpace(sb.String())
	if res == "" {
		return DefaultOriginator + "/" + OfficialVersion
	}
	return res
}

// SanitizeTerminalToken mirrors sanitize_header_value in
// codex-rs/terminal-detection/src/lib.rs:426-433.
func SanitizeTerminalToken(raw string) string {
	var sb strings.Builder
	sb.Grow(len(raw))
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '-' || r == '_' || r == '.' || r == '/' {
			sb.WriteRune(r)
		} else {
			sb.WriteByte('_')
		}
	}
	if sb.Len() == 0 {
		return "unknown"
	}
	return sb.String()
}

// DetectTerminal detects the active process terminal token from os.LookupEnv.
func DetectTerminal() string {
	return DetectTerminalFrom(os.LookupEnv)
}

// DetectTerminalFrom ports codex-rs/terminal-detection/src/lib.rs:312-433.
func DetectTerminalFrom(lookup func(string) (string, bool)) string {
	nonEmpty := func(k string) (string, bool) {
		v, ok := lookup(k)
		if !ok {
			return "", false
		}
		v = strings.TrimSpace(v)
		return v, v != ""
	}
	if tp, ok := nonEmpty("TERM_PROGRAM"); ok && !strings.EqualFold(tp, "tmux") {
		if ver, vok := nonEmpty("TERM_PROGRAM_VERSION"); vok {
			return SanitizeTerminalToken(tp + "/" + ver)
		}
		return SanitizeTerminalToken(tp)
	}
	if _, ok := nonEmpty("GHOSTTY_RESOURCES_DIR"); ok {
		return "Ghostty"
	}
	if ver, ok := lookup("WEZTERM_VERSION"); ok {
		if ver = strings.TrimSpace(ver); ver != "" {
			return SanitizeTerminalToken("WezTerm/" + ver)
		}
		return "WezTerm"
	}
	for _, k := range []string{"ITERM_SESSION_ID", "ITERM_PROFILE", "ITERM_PROFILE_NAME"} {
		if _, ok := lookup(k); ok {
			return "iTerm.app"
		}
	}
	if _, ok := lookup("KITTY_WINDOW_ID"); ok {
		return "kitty"
	}
	if term, ok := lookup("TERM"); ok && strings.Contains(strings.ToLower(term), "kitty") {
		return "kitty"
	}
	if _, ok := lookup("ALACRITTY_SOCKET"); ok {
		return "Alacritty"
	}
	if term, ok := lookup("TERM"); ok && strings.EqualFold(strings.TrimSpace(term), "alacritty") {
		return "Alacritty"
	}
	if ver, ok := lookup("KONSOLE_VERSION"); ok {
		if ver = strings.TrimSpace(ver); ver != "" {
			return SanitizeTerminalToken("Konsole/" + ver)
		}
		return "Konsole"
	}
	if _, ok := lookup("GNOME_TERMINAL_SCREEN"); ok {
		return "gnome-terminal"
	}
	if ver, ok := lookup("VTE_VERSION"); ok {
		if ver = strings.TrimSpace(ver); ver != "" {
			return SanitizeTerminalToken("VTE/" + ver)
		}
		return "VTE"
	}
	if _, ok := lookup("WT_SESSION"); ok {
		return "WindowsTerminal"
	}
	if term, ok := nonEmpty("TERM"); ok {
		return SanitizeTerminalToken(term)
	}
	return "unknown"
}

// DefaultPresetTerminalForGOOS returns the fallback terminal preset for goos.
func DefaultPresetTerminalForGOOS(goos string) string {
	switch goos {
	case "darwin":
		return "Apple_Terminal/455"
	case "windows":
		return "WindowsTerminal"
	default:
		return "xterm-256color"
	}
}

// OfficialArch maps Go's runtime.GOARCH / runtime.GOOS to os_info architecture labels.
func OfficialArch() string {
	switch runtime.GOARCH {
	case "amd64":
		return "x86_64"
	case "arm64":
		if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
			return "arm64"
		}
		return "aarch64"
	case "386":
		return "x86"
	default:
		return runtime.GOARCH
	}
}

// OSInfoVersion reproduces os_info 3.14.0 Version::from_string + Display.
func OSInfoVersion(s string) string {
	if s == "" {
		return "Unknown"
	}
	if major, minor, patch, ok := osInfoParseVersion(s); ok {
		return strconv.FormatUint(major, 10) + "." + strconv.FormatUint(minor, 10) + "." + strconv.FormatUint(patch, 10)
	}
	return s
}

func osInfoParseVersion(s string) (major, minor, patch uint64, ok bool) {
	parts := strings.Split(strings.TrimSpace(s), ".")
	if len(parts) > 0 && parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	if len(parts) == 0 || len(parts) > 3 {
		return 0, 0, 0, false
	}
	var nums [3]uint64
	for i, p := range parts {
		digits := strings.TrimPrefix(p, "+")
		n, err := strconv.ParseUint(digits, 10, 64)
		if err != nil || digits == "" || digits[0] < '0' || digits[0] > '9' {
			return 0, 0, 0, false
		}
		nums[i] = n
	}
	return nums[0], nums[1], nums[2], true
}

func osInfoKeyValue(content, key string) (string, bool) {
	prefix := key + "="
	for _, rawLine := range strings.Split(content, "\n") {
		line := strings.TrimSuffix(rawLine, "\r")
		if strings.HasPrefix(line, prefix) {
			return strings.Trim(line[len(prefix):], "\" \t\r\n\v\f"), true
		}
	}
	return "", false
}

func osInfoPrefixedVersion(s, prefix string) (string, bool) {
	i := strings.Index(s, prefix)
	if i < 0 {
		return "", false
	}
	rest := strings.TrimLeft(s[i+len(prefix):], " \t\r\n\v\f")
	if end := strings.IndexAny(rest, " \t\r\n\v\f"); end >= 0 {
		rest = rest[:end]
	}
	if rest == "" || strings.HasPrefix(rest, ".") || strings.HasSuffix(rest, ".") {
		return "", false
	}
	return rest, true
}

// MacOSLabel formats os_info's macOS label from ProductVersion.
func MacOSLabel(productVersion string) string {
	return "Mac OS " + OSInfoVersion(productVersion)
}

// ParseMacOSProductVersion extracts ProductVersion from SystemVersion.plist XML.
func ParseMacOSProductVersion(plist string) string {
	_, rest, ok := strings.Cut(plist, "<key>ProductVersion</key>")
	if !ok {
		return ""
	}
	_, afterOpen, ok := strings.Cut(rest, "<string>")
	if !ok {
		return ""
	}
	ver, _, ok := strings.Cut(afterOpen, "</string>")
	if !ok {
		return ""
	}
	return strings.TrimSpace(ver)
}
