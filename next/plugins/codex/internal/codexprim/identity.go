package codexprim

import (
	"regexp"
	"strings"
)

const (
	// DefaultOfficialVersion is CARGO_PKG_VERSION of official codex-rs rust-v0.180.0.
	DefaultOfficialVersion = "0.180.0"
	// DefaultDesktopCalVer is the default Codex Desktop client CalVer suffix.
	DefaultDesktopCalVer = "26.1215.22330"
	// DesktopOriginator is the official Codex Desktop app-server client name.
	DesktopOriginator = "Codex Desktop"
	// TUIOriginator is the interactive TUI app-server client name.
	TUIOriginator = "codex-tui"
	// DefaultOriginator is the built-in default client originator (Linux · CLI).
	DefaultOriginator = TUIOriginator
	// LegacyOriginator is DEFAULT_ORIGINATOR in codex-rs ("codex_cli_rs").
	LegacyOriginator = "codex_cli_rs"

	// Shared session, turn, and WebSocket pool bounds matching 0.8.15 and codex-hub.
	DefaultSessionPoolSize   = 4
	MaxSessionPoolSize       = 64
	DefaultSessionTTLMinutes = 240
	MinSessionTTLMinutes     = 5
	MaxSessionTTLMinutes     = 1440

	DefaultTurnPoolSize   = 5
	MaxTurnPoolSize       = 128
	DefaultTurnTTLMinutes = 10
	MinTurnTTLMinutes     = 1
	MaxTurnTTLMinutes     = 1440

	DefaultWSMaxConnections = 8
	MaxWSMaxConnections     = 1024
)

var officialUserAgentRE = regexp.MustCompile(`^([^/\r\n]+)/([^\s(/]+) \(([^()]*)\) ([^\s()]+)(?: \(([^()]*)\))?$`)

// ParseOfficialUserAgent parses an official Codex User-Agent string of the shape
// "{originator}/{version} ({sysInside}) {terminal}" with optional " ({suffix})".
func ParseOfficialUserAgent(ua string) (originator, version, sysInside, terminal, suffix string, ok bool) {
	m := officialUserAgentRE.FindStringSubmatch(strings.TrimSpace(ua))
	if m == nil {
		return "", "", "", "", "", false
	}
	return m[1], m[2], m[3], m[4], m[5], true
}

// NormalizePlanType canonicalizes ChatGPT plan identifiers matching
// codex-rs/protocol/src/auth.rs ("hc" -> "enterprise", "education" -> "edu").
func NormalizePlanType(plan string) string {
	switch p := strings.ToLower(strings.TrimSpace(plan)); p {
	case "hc":
		return "enterprise"
	case "education":
		return "edu"
	default:
		return p
	}
}

// IsValidHeaderValue reports whether s may be sent as an HTTP header field
// value under RFC 9110 §5.5 (no control characters except horizontal tab).
func IsValidHeaderValue(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; (c < ' ' && c != '\t') || c == 0x7f {
			return false
		}
	}
	return true
}

// LookupHeaderCI returns the trimmed value of name in headers using an exact-key
// fast path followed by ASCII case-insensitive fallback.
func LookupHeaderCI(headers map[string]string, name string) string {
	if len(headers) == 0 {
		return ""
	}
	if v, ok := headers[name]; ok {
		return strings.TrimSpace(v)
	}
	for k, v := range headers {
		if strings.EqualFold(k, name) {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
