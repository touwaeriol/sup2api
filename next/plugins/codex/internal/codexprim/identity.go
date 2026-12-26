package codexprim

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

const (
	// DefaultOfficialVersion is CARGO_PKG_VERSION of official codex-rs rust-v0.179.0.
	DefaultOfficialVersion = "0.179.0"
	// DefaultDesktopCalVer is the default Codex Desktop client CalVer suffix.
	DefaultDesktopCalVer = "26.1215.22330"
	// DesktopOriginator is the official Codex Desktop app-server client name.
	DesktopOriginator = "Codex Desktop"
	// TUIOriginator is the interactive TUI app-server client name.
	TUIOriginator = "codex-tui"
	// DefaultOriginator is the built-in default client originator (MacOS · Desktop).
	DefaultOriginator = DesktopOriginator
	// LegacyOriginator is DEFAULT_ORIGINATOR in codex-rs ("codex_cli_rs").
	LegacyOriginator = "codex_cli_rs"
	// WhamFallbackOriginator is DEFAULT_ORIGINATOR in codex-rs before TUI client initialization.
	WhamFallbackOriginator = LegacyOriginator

	// Shared session, turn, and WebSocket pool bounds.
	DefaultSessionPoolSize   = 4
	MaxSessionPoolSize       = 64
	DefaultSessionTTLMinutes = 240
	MinSessionTTLMinutes     = 5
	MaxSessionTTLMinutes     = 1440

	DefaultTurnPoolSize   = 5
	DefaultTurnTTLMinutes = 10
	MinTurnTTLMinutes     = 1

	DefaultWSMaxConnections = 8
	MaxWSMaxConnections     = 1024
)

// officialUserAgentRE parses "{originator}/{version} ({os}; {arch}) {terminal}"
// with an optional " ({client}; {version})" suffix, allowing spaces inside
// "{originator}" (such as "Codex Desktop").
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

// SplitPrefixedSessionKey splits an official derived internal session key of
// the form "{internal_source}:{parent_thread_id}" (such as "compact:<uuid>" or
// "memory_consolidation:<uuid>"). Window keys "<thread_id>:<window_number>"
// are NOT session prefixes and return ("", strings.TrimSpace(s)).
func SplitPrefixedSessionKey(s string) (prefix, bare string) {
	trimmed := strings.TrimSpace(s)
	idx := strings.IndexByte(trimmed, ':')
	if idx <= 0 || idx >= len(trimmed)-1 {
		return "", trimmed
	}
	p, rhs := trimmed[:idx], strings.TrimSpace(trimmed[idx+1:])
	if rhs == "" {
		return "", trimmed
	}
	if _, err := strconv.Atoi(rhs); err == nil {
		return "", trimmed
	}
	for i := 0; i < len(p); i++ {
		c := p[i]
		isLower := c >= 'a' && c <= 'z'
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isLower {
			return "", trimmed
		}
		if !isLower && !isDigit && c != '_' && c != '-' {
			return "", trimmed
		}
	}
	return p, rhs
}

// WhamUserAgent returns the background app-server / wham User-Agent string
// corresponding to ua: strips the trailing " ({client}; {version})" suffix,
// maps "codex-tui" / "codex_tui" prefix to WhamFallbackOriginator ("codex_cli_rs"),
// and preserves non-TUI prefixes such as "Codex Desktop" and "codex_exec".
func WhamUserAgent(ua, version string) string {
	ver := cmp.Or(strings.TrimSpace(version), DefaultOfficialVersion)
	trimmed := strings.TrimSpace(ua)
	if trimmed == "" {
		return DesktopOriginator + "/" + ver + " (Mac OS 15.7.1; arm64) unknown"
	}
	rawOrig, rawVer, sysInside, term, _, ok := ParseOfficialUserAgent(trimmed)
	if !ok {
		return trimmed
	}
	uaOrig := strings.TrimSpace(rawOrig)
	uaVer := cmp.Or(strings.TrimSpace(rawVer), ver)
	prefix := uaOrig
	if prefix == "" || strings.EqualFold(prefix, TUIOriginator) || strings.EqualFold(prefix, "codex_tui") {
		prefix = WhamFallbackOriginator
	}
	return prefix + "/" + uaVer + " (" + sysInside + ") " + term
}

// WholeClientVersion ports codex-rs/models-manager/src/lib.rs:client_version_to_whole:
// strips any "-prerelease" or "+build" suffix and maps Desktop CalVer "26.*"
// (or unparseable versions) to DefaultOfficialVersion ("0.179.0").
func WholeClientVersion(v string) string {
	s := strings.TrimSpace(v)
	if s == "" {
		return DefaultOfficialVersion
	}
	if plus := strings.IndexByte(s, '+'); plus >= 0 {
		s = s[:plus]
	}
	if dash := strings.IndexByte(s, '-'); dash >= 0 {
		s = s[:dash]
	}
	parts := strings.Split(strings.TrimSpace(s), ".")
	if len(parts) != 3 {
		return DefaultOfficialVersion
	}
	maj, err1 := strconv.Atoi(parts[0])
	min, err2 := strconv.Atoi(parts[1])
	pat, err3 := strconv.Atoi(parts[2])
	if err1 != nil || err2 != nil || err3 != nil || maj < 0 || min < 0 || pat < 0 {
		return DefaultOfficialVersion
	}
	if maj >= 26 {
		return DefaultOfficialVersion
	}
	return strconv.Itoa(maj) + "." + strconv.Itoa(min) + "." + strconv.Itoa(pat)
}

// AccountInstallationID derives a deterministic UUIDv4 installation ID for
// accountID without exposing the raw numeric account ID.
func AccountInstallationID(accountID int64) string {
	sum := sha256.Sum256([]byte("codex-installation:" + strconv.FormatInt(accountID, 10)))
	var b [16]byte
	copy(b[:], sum[:16])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return FormatUUID(b)
}

// ShortSHA256Hex returns the lowercase hex encoding of the first byteLen bytes
// (clamped to [0, 32]) of SHA-256(s).
func ShortSHA256Hex(s string, byteLen int) string {
	if byteLen <= 0 {
		return ""
	}
	if byteLen > sha256.Size {
		byteLen = sha256.Size
	}
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:byteLen])
}

// IsValidOpenAIFernet reports whether s is a well-formed OpenAI Fernet token
// ("gAAAA..." base64/base64url, >= 64 chars), rejecting empty strings and
// foreign thinking signatures.
func IsValidOpenAIFernet(s string) bool {
	if len(s) < 64 || !strings.HasPrefix(s, "gAAAA") {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlphaNum := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if !isAlphaNum && c != '-' && c != '_' && c != '+' && c != '/' && c != '=' {
			return false
		}
	}
	return true
}

// IsValidOpenAIReasoningID reports whether s matches OpenAI's server-issued
// 25-byte Flake reasoning item ID format ("rs_" + 50 lowercase hex chars with
// format version byte 0x01 at offset 8 and a plausible 32-bit Unix second
// timestamp at offsets 9..13), rejecting synthetic random hex or corrupted IDs.
func IsValidOpenAIReasoningID(s string) bool {
	if len(s) != 53 || !strings.HasPrefix(s, "rs_") || s[19:21] != "01" {
		return false
	}
	for i := 3; i < 53; i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	tsSec, err := strconv.ParseUint(s[21:29], 16, 32)
	return err == nil && tsSec >= 0x60000000 && tsSec <= 0x90000000
}

// CanonicalModelSlug normalizes a model identifier to lowercase and strips any
// leading provider or "models/" path segments via LastIndexByte('/').
func CanonicalModelSlug(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	if slash := strings.LastIndexByte(m, '/'); slash >= 0 {
		m = strings.TrimSpace(m[slash+1:])
	}
	return m
}

// FormatProxyURL builds a canonical proxy URL from account proxy fields using
// lower-cased scheme and net.JoinHostPort (handling IPv6 hosts with or without
// brackets). Returns "" when host is empty or port <= 0.
func FormatProxyURL(typ, host string, port int32, user, pass string) string {
	cleanHost := strings.TrimSpace(host)
	if cleanHost == "" || port <= 0 {
		return ""
	}
	if strings.HasPrefix(cleanHost, "[") && strings.HasSuffix(cleanHost, "]") {
		cleanHost = cleanHost[1 : len(cleanHost)-1]
	}
	scheme := cmp.Or(strings.ToLower(strings.TrimSpace(typ)), "http")
	u := &url.URL{
		Scheme: scheme,
		Host:   net.JoinHostPort(cleanHost, strconv.Itoa(int(port))),
	}
	if user != "" || pass != "" {
		u.User = url.UserPassword(user, pass)
	}
	return u.String()
}

// ProxyFingerprint returns "direct" when proxyURL is empty or blank, or the
// 16-char lowercase hex prefix (first 8 bytes) of SHA-256 over the
// scheme-normalized trimmed proxy URL (matching sub2api-codex-cli cookies.rs).
func ProxyFingerprint(proxyURL string) string {
	raw := strings.TrimSpace(proxyURL)
	if raw == "" {
		return "direct"
	}
	normalized := raw
	if parsed, err := url.Parse(raw); err == nil && parsed.Scheme != "" && len(raw) >= len(parsed.Scheme) {
		normalized = strings.ToLower(parsed.Scheme) + raw[len(parsed.Scheme):]
	}
	return ShortSHA256Hex(normalized, 8)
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
