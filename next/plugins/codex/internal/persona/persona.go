package persona

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
)

const (
	// WhamOriginator is DEFAULT_ORIGINATOR in codex-rs before TUI client suffix attachment.
	WhamOriginator = codexprim.WhamFallbackOriginator

	DefaultColsBucket = "80-119"
	DefaultRowsBucket = "24-39"
)

// Persona describes the deterministic client device and OS profile derived from
// an account's effective User-Agent and originator, aligned with codex-rs rust-v0.179.0.
type Persona struct {
	AppVersion    string
	Originator    string
	ClientName    string
	ClientVersion string
	RPCTransport  string // "websocket" | "stdio" | "in_process"
	UserAgent     string
	WhamUserAgent string
	RuntimeOS     string // "linux" | "macos" | "windows"
	OtelOS        string // sanitized os_info Type preserving case, e.g. "Ubuntu", "Mac_OS", "Windows"
	OSVersion     string // e.g. "24.4.0", "15.3.0", "10.0.22631"
	Arch          string // "x86_64" | "aarch64" | "arm64" | "x86"
	Terminal      string // e.g. "xterm-256color", "Apple_Terminal/455", "WindowsTerminal"
	Sandbox       string // "seccomp" | "seatbelt" | "windows_sandbox"
	ProxyURL      string // canonical account proxy URL for persona rotation detection
	ColsBucket    string // "80-119"
	RowsBucket    string // "24-39"
}

// RuntimeArch returns Rust std::env::consts::ARCH for analytics-events runtime metadata
// ("aarch64" on Apple Silicon / Windows ARM where os_info reports "arm64", "x86_64" on amd64).
func (p Persona) RuntimeArch() string {
	switch p.Arch {
	case "arm64", "aarch64":
		return "aarch64"
	case "amd64", "x86_64", "":
		return "x86_64"
	default:
		return p.Arch
	}
}

// SubagentOriginatorTag returns the bounded low-cardinality originator metric
// tag for p, matching codex-rs/otel/src/subagent.rs:64-158.
func (p Persona) SubagentOriginatorTag() string {
	return SubagentOriginatorTag(cmp.Or(p.Originator, DefaultOriginator))
}

// ResolvePersona extracts the complete client telemetry persona from an account's
// effective User-Agent, originator, and configured official version.
func ResolvePersona(userAgent, originator, officialVersion string) Persona {
	ver := cmp.Or(strings.TrimSpace(officialVersion), OfficialVersion)
	orig := strings.TrimSpace(originator)
	ua := strings.TrimSpace(userAgent)

	rawUAOrig, uaVer, sysInside, term, clientInside, ok := codexprim.ParseOfficialUserAgent(ua)
	if !ok {
		return fallbackPersona(ua, orig, ver)
	}

	uaOrig := strings.TrimSpace(rawUAOrig)
	if uaVer != "" {
		ver = uaVer
	}
	suffixClientName, suffixClientVer := splitClientSuffix(clientInside)
	if orig == "" {
		switch {
		case suffixClientName != "" && suffixClientName != WhamOriginator:
			orig = suffixClientName
		case uaOrig != "":
			orig = uaOrig
		default:
			orig = DefaultOriginator
		}
	}
	clientName := cmp.Or(suffixClientName, orig)
	clientVer := cmp.Or(suffixClientVer, ver)
	rpcTransport := ResolvePersonaTelemetrySpec(orig, clientName).RPCTransport

	osLabel, archRaw := splitSysInside(sysInside)
	osType, osVer := splitOSTypeAndVersion(osLabel)
	runtimeOS, sandbox := classifyOSFamily(osType)
	otelOS := SanitizeMetricTagValue(osType)
	if otelOS == "unspecified" {
		otelOS = defaultOtelOSForRuntime(runtimeOS)
	}
	arch := normalizePersonaArch(archRaw)
	whamPrefix := resolveWhamUAPrefix(orig, uaOrig)
	whamUA := whamPrefix + "/" + ver + " (" + sysInside + ") " + term

	return Persona{
		AppVersion:    ver,
		Originator:    orig,
		ClientName:    clientName,
		ClientVersion: clientVer,
		RPCTransport:  rpcTransport,
		UserAgent:     ua,
		WhamUserAgent: whamUA,
		RuntimeOS:     runtimeOS,
		OtelOS:        otelOS,
		OSVersion:     cmp.Or(osVer, "Unknown"),
		Arch:          arch,
		Terminal:      cmp.Or(term, "xterm-256color"),
		Sandbox:       sandbox,
		ColsBucket:    DefaultColsBucket,
		RowsBucket:    DefaultRowsBucket,
	}
}

func resolveWhamUAPrefix(orig, uaOrig string) string {
	trimmedOrig := strings.TrimSpace(orig)
	if strings.EqualFold(trimmedOrig, TUIOriginator) || strings.EqualFold(trimmedOrig, "codex_tui") {
		return WhamOriginator
	}
	trimmedUA := strings.TrimSpace(uaOrig)
	if trimmedOrig == "" {
		if trimmedUA != "" && !strings.EqualFold(trimmedUA, TUIOriginator) && !strings.EqualFold(trimmedUA, "codex_tui") {
			return trimmedUA
		}
		return DefaultOriginator
	}
	if trimmedUA != "" && !strings.EqualFold(trimmedUA, TUIOriginator) && !strings.EqualFold(trimmedUA, "codex_tui") {
		if !strings.EqualFold(trimmedUA, WhamOriginator) || strings.EqualFold(trimmedOrig, WhamOriginator) || strings.EqualFold(trimmedOrig, "codex_exec") {
			return trimmedUA
		}
	}
	return trimmedOrig
}

func fallbackPersona(ua, orig, ver string) Persona {
	orig = cmp.Or(orig, DefaultOriginator)
	runtimeOS, otelOS, osVer, arch, term, sandbox := "macos", "Mac_OS", "15.7.1", "arm64", "unknown", "seatbelt"
	if open := strings.IndexByte(ua, '('); open >= 0 {
		if end := strings.IndexByte(ua[open+1:], ')'); end >= 0 {
			osLabel, archRaw := splitSysInside(ua[open+1 : open+1+end])
			if osLabel != "" {
				osType, parsedVer := splitOSTypeAndVersion(osLabel)
				runtimeOS, sandbox = classifyOSFamily(osType)
				if s := SanitizeMetricTagValue(osType); s != "unspecified" {
					otelOS = s
				}
				if parsedVer != "" {
					osVer = parsedVer
				}
			}
			if archRaw != "" {
				arch = normalizePersonaArch(archRaw)
			}
		}
	}
	osLabel := strings.ReplaceAll(otelOS, "_", " ") + " " + osVer
	whamPrefix := resolveWhamUAPrefix(orig, "")
	whamUA := cmp.Or(ua, fmt.Sprintf("%s/%s (%s; %s) %s", whamPrefix, ver, osLabel, arch, term))
	suffixVer := ver
	if orig == DesktopOriginator {
		suffixVer = codexprim.DefaultDesktopCalVer
	}
	effUA := cmp.Or(ua, fmt.Sprintf("%s/%s (%s; %s) %s (%s; %s)", whamPrefix, ver, osLabel, arch, term, orig, suffixVer))
	return Persona{
		AppVersion:    ver,
		Originator:    orig,
		ClientName:    orig,
		ClientVersion: ver,
		RPCTransport:  ResolvePersonaTelemetrySpec(orig, orig).RPCTransport,
		UserAgent:     effUA,
		WhamUserAgent: whamUA,
		RuntimeOS:     runtimeOS,
		OtelOS:        otelOS,
		OSVersion:     osVer,
		Arch:          arch,
		Terminal:      term,
		Sandbox:       sandbox,
		ColsBucket:    DefaultColsBucket,
		RowsBucket:    DefaultRowsBucket,
	}
}

func splitClientSuffix(inside string) (clientName, clientVer string) {
	s := strings.TrimSpace(inside)
	if s == "" {
		return "", ""
	}
	if semi := strings.IndexByte(s, ';'); semi >= 0 {
		return strings.TrimSpace(s[:semi]), strings.TrimSpace(s[semi+1:])
	}
	return s, ""
}

func splitSysInside(inside string) (osLabel, arch string) {
	if semi := strings.IndexByte(inside, ';'); semi >= 0 {
		return strings.TrimSpace(inside[:semi]), strings.TrimSpace(inside[semi+1:])
	}
	return strings.TrimSpace(inside), ""
}

func splitOSTypeAndVersion(osLabel string) (osType, osVer string) {
	s := strings.TrimSpace(osLabel)
	if s == "" {
		return "Ubuntu", "24.4.0"
	}
	if strings.HasSuffix(s, " Rolling Release") {
		return strings.TrimSpace(strings.TrimSuffix(s, " Rolling Release")), "Rolling Release"
	}
	if idx := strings.LastIndexByte(s, ' '); idx > 0 {
		return strings.TrimSpace(s[:idx]), strings.TrimSpace(s[idx+1:])
	}
	return s, "Unknown"
}

func classifyOSFamily(osType string) (runtimeOS, sandbox string) {
	if fam := codexprim.ClassifyOSFamily(osType); fam != "" {
		return fam, codexprim.DefaultSandboxForOSFamily(fam)
	}
	return "linux", "seccomp"
}

func defaultOtelOSForRuntime(runtimeOS string) string {
	switch runtimeOS {
	case "macos":
		return "Mac_OS"
	case "windows":
		return "Windows"
	default:
		return "Linux"
	}
}

func normalizePersonaArch(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "x86_64", "amd64":
		return "x86_64"
	case "aarch64":
		return "aarch64"
	case "arm64":
		return "arm64"
	case "x86", "386", "i686":
		return "x86"
	default:
		if trimmed := strings.TrimSpace(raw); trimmed != "" && trimmed != "unknown" {
			return trimmed
		}
		return "x86_64"
	}
}

// SanitizeMetricTagValue ports codex-rs/utils/string/src/lib.rs:sanitize_metric_tag_value.
func SanitizeMetricTagValue(value string) string {
	const maxLen = 256
	var sb strings.Builder
	sb.Grow(len(value))
	for _, ch := range value {
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') ||
			ch == '.' || ch == '_' || ch == '-' || ch == '/' {
			sb.WriteRune(ch)
		} else {
			sb.WriteByte('_')
		}
	}
	trimmed := strings.Trim(sb.String(), "_")
	hasAlnum := false
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			hasAlnum = true
			break
		}
	}
	if trimmed == "" || !hasAlnum {
		return "unspecified"
	}
	if len(trimmed) > maxLen {
		return trimmed[:maxLen]
	}
	return trimmed
}
