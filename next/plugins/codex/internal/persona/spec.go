package persona

import (
	"cmp"
	"strconv"
	"strings"
)

const (
	// OTLP Resource service.name constants (codex-rs/otel & codex-rs/app-server/src/lib.rs:174).
	OtelServiceName          = "codex_cli_rs"
	OtelExecServiceName      = "codex_exec"
	OtelAppServerServiceName = "codex-app-server"
)

var knownOriginatorTagValues = map[string]bool{
	"codex_desktop": true, "codex-app-server": true, "codex_mcp_server": true,
	"codex_cli_rs": true, "codex-tui": true, "codex_vscode": true, "none": true,
	"codex_exec": true, "codex-cli": true, "codex_sdk_ts": true, "codex-app-server-sdk": true,
}

// BoundedOriginatorTagValue mirrors codex-rs/otel/src/metrics/tags.rs:bounded_originator_tag_value.
func BoundedOriginatorTagValue(originator string) string {
	s := SanitizeMetricTagValue(strings.TrimSpace(originator))
	if knownOriginatorTagValues[s] {
		return s
	}
	return "other"
}

// SubagentOriginatorTag formats the bounded originator metric tag used on
// multi-agent counters in codex-rs/otel/src/subagent.rs:64-158 ("Codex Desktop" -> "other").
func SubagentOriginatorTag(originator string) string {
	return BoundedOriginatorTagValue(originator)
}

// IsValidOTelMetricName mirrors codex-rs/otel/src/metrics/validation.rs:validate_metric_name.
func IsValidOTelMetricName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		if !isOTelMetricByte(name[i]) {
			return false
		}
	}
	return true
}

// IsValidOTelTagKey mirrors codex-rs/otel/src/metrics/validation.rs:25-54 ([A-Za-z0-9._-/+]).
func IsValidOTelTagKey(key string) bool {
	if key == "" {
		return false
	}
	for i := 0; i < len(key); i++ {
		if !isOTelTagKeyByte(key[i]) {
			return false
		}
	}
	return true
}

// IsValidOTelTagValue mirrors codex-rs/otel/src/metrics/validation.rs:29-54
// 100% strictly ([A-Za-z0-9._-/+:], NO comma ',' backdoor).
func IsValidOTelTagValue(value string) bool {
	if value == "" {
		return false
	}
	for i := 0; i < len(value); i++ {
		if value[i] != ':' && !isOTelTagKeyByte(value[i]) {
			return false
		}
	}
	return true
}

func isOTelMetricByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
		c == '.' || c == '_' || c == '-'
}

func isOTelTagKeyByte(c byte) bool {
	return isOTelMetricByte(c) || c == '/' || c == '+'
}

// PersonaTelemetrySpec centralizes OTLP Resource service.name, process.start
// originator, RPC transport, explicit AppServerClient attribution, analytics
// BaseSessionSource, and OTLPSessionSource.
type PersonaTelemetrySpec struct {
	OTLPServiceName        string
	ProcessStartOriginator string
	AppServerClient        string
	RPCTransport           string // "websocket" | "stdio" | "in_process"
	BaseSessionSource      string // "cli" | "exec" | "vscode" | "mcp"
	OTLPSessionSource      string // "vscode" | "exec" | "mcp" | "cli"
}

// ResolvePersonaTelemetrySpec maps an originator and client_name to official
// codex-rs 0.179.0 OTLP & Analytics attributes with explicit AppServerClient on
// every branch (including codex_cli_rs and codex_mcp_server).
func ResolvePersonaTelemetrySpec(originator, clientName string) PersonaTelemetrySpec {
	orig := strings.TrimSpace(originator)
	cli := strings.TrimSpace(clientName)

	for _, candidate := range []string{cli, orig} {
		lower := strings.ToLower(candidate)
		switch {
		case lower == "codex desktop" || lower == "codex_desktop" || strings.HasPrefix(candidate, "Codex ") || lower == "codex_vscode":
			return PersonaTelemetrySpec{
				OTLPServiceName: OtelAppServerServiceName, ProcessStartOriginator: OtelAppServerServiceName,
				AppServerClient: cmp.Or(cli, orig, candidate), RPCTransport: "stdio",
				BaseSessionSource: "vscode", OTLPSessionSource: "vscode",
			}
		case lower == "codex-tui" || lower == "codex_tui":
			return PersonaTelemetrySpec{
				OTLPServiceName: OtelAppServerServiceName, ProcessStartOriginator: OtelAppServerServiceName,
				AppServerClient: cmp.Or(cli, orig, TUIOriginator), RPCTransport: "websocket",
				BaseSessionSource: "cli", OTLPSessionSource: "vscode",
			}
		case lower == "codex-app-server" || lower == "codex-app-server-sdk":
			return PersonaTelemetrySpec{
				OTLPServiceName: OtelAppServerServiceName, ProcessStartOriginator: OtelAppServerServiceName,
				AppServerClient: cmp.Or(cli, orig, candidate), RPCTransport: "stdio",
				BaseSessionSource: "mcp", OTLPSessionSource: "vscode",
			}
		case lower == "codex_mcp_server":
			return PersonaTelemetrySpec{
				OTLPServiceName: OtelServiceName, ProcessStartOriginator: "codex_mcp_server",
				AppServerClient: "codex_mcp_server", RPCTransport: "in_process",
				BaseSessionSource: "mcp", OTLPSessionSource: "mcp",
			}
		case lower == "codex_exec":
			return PersonaTelemetrySpec{
				OTLPServiceName: OtelExecServiceName, ProcessStartOriginator: "codex_exec",
				AppServerClient: "codex_exec", RPCTransport: "in_process",
				BaseSessionSource: "exec", OTLPSessionSource: "exec",
			}
		}
	}

	for _, candidate := range []string{orig, cli} {
		if strings.EqualFold(candidate, "codex_cli_rs") {
			return PersonaTelemetrySpec{
				OTLPServiceName: OtelServiceName, ProcessStartOriginator: "codex_cli_rs",
				AppServerClient: "codex_cli_rs", RPCTransport: "in_process",
				BaseSessionSource: "exec", OTLPSessionSource: "exec",
			}
		}
	}

	return PersonaTelemetrySpec{
		OTLPServiceName: OtelAppServerServiceName, ProcessStartOriginator: OtelAppServerServiceName,
		AppServerClient: cmp.Or(cli, orig, TUIOriginator), RPCTransport: "websocket",
		BaseSessionSource: "cli", OTLPSessionSource: "vscode",
	}
}

// ResolveOTLPSessionSource formats the OTLP session_source metric tag at default depth 1.
func ResolveOTLPSessionSource(p Persona, rawThreadSource, subagent, parentThreadID string, isSubagent bool) string {
	return ResolveOTLPSessionSourceWithDepth(p, rawThreadSource, subagent, parentThreadID, isSubagent, 1)
}

// ResolveOTLPSessionSourceWithDepth formats the OTLP session_source metric tag matching
// codex-rs/protocol/src/protocol.rs:3419-3571.
func ResolveOTLPSessionSourceWithDepth(p Persona, rawThreadSource, subagent, parentThreadID string, isSubagent bool, depth int) string {
	sub := strings.ToLower(strings.TrimSpace(subagent))
	ts := strings.ToLower(strings.TrimSpace(rawThreadSource))

	if sub == "guardian" || ts == "guardian_review" {
		return "internal_guardian"
	}
	if sub == "memory_consolidation" || ts == "memory_consolidation" {
		if isSubagent {
			return "subagent_memory_consolidation"
		}
		return "internal_memory_consolidation"
	}
	if isSubagent || sub != "" || ts == "subagent" {
		switch sub {
		case "review":
			return "subagent_review"
		case "compact":
			return "subagent_compact"
		case "", "collab_spawn", "thread_spawn":
			if pt := strings.TrimSpace(parentThreadID); pt != "" {
				return "subagent_thread_spawn_" + SanitizeMetricTagValue(pt) + "_d" + strconv.Itoa(max(depth, 1))
			}
			return "subagent_thread_spawn"
		default:
			return "subagent_" + SanitizeMetricTagValue(sub)
		}
	}

	spec := ResolvePersonaTelemetrySpec(p.Originator, p.ClientName)
	return cmp.Or(spec.OTLPSessionSource, spec.BaseSessionSource)
}

// ResolveAnalyticsThreadSource normalizes rawThreadSource and subagent into the
// non-nil analytics thread_source pointer.
func ResolveAnalyticsThreadSource(rawThreadSource, subagent string, isSubagent bool) *string {
	ts := resolveThreadSourceString(rawThreadSource, subagent, isSubagent)
	return &ts
}

// ResolveAnalyticsSubagentSource returns the nullable analytics subagent_source pointer.
func ResolveAnalyticsSubagentSource(rawThreadSource, subagent string, isSubagent bool) *string {
	ts := resolveThreadSourceString(rawThreadSource, subagent, isSubagent)
	sub := strings.ToLower(strings.TrimSpace(subagent))
	if !isSubagent && sub == "" && ts != "subagent" && ts != "guardian_review" {
		return nil
	}
	if ts == "memory_consolidation" && !isSubagent {
		return nil
	}
	mapped := sub
	if sub == "" || sub == "collab_spawn" || sub == "thread_spawn" {
		mapped = "thread_spawn"
	}
	return &mapped
}

func resolveThreadSourceString(rawThreadSource, subagent string, isSubagent bool) string {
	ts := strings.ToLower(strings.TrimSpace(rawThreadSource))
	sub := strings.ToLower(strings.TrimSpace(subagent))
	if sub == "guardian" && (ts == "" || ts == "user" || ts == "subagent") {
		return "guardian_review"
	}
	if sub == "memory_consolidation" && (ts == "" || ts == "user") {
		return "memory_consolidation"
	}
	if ts == "" {
		if isSubagent || sub != "" {
			return "subagent"
		}
		return "user"
	}
	return ts
}

// ResolveAnalyticsTurnTrigger returns "user" for TUI, "exec" for headless CLI, else nil.
func ResolveAnalyticsTurnTrigger(p Persona, isSubagent bool, requestKind, threadSource string) *string {
	if isSubagent || strings.EqualFold(strings.TrimSpace(requestKind), "thread_title") ||
		strings.EqualFold(strings.TrimSpace(threadSource), "thread_title") {
		return nil
	}
	switch ResolvePersonaTelemetrySpec(p.Originator, p.ClientName).BaseSessionSource {
	case "cli":
		v := "user"
		return &v
	case "exec":
		v := "exec"
		return &v
	default:
		return nil
	}
}

// ResolveAnalyticsWorkspaceKind returns "projectless" for non-subagent TUI, else nil.
func ResolveAnalyticsWorkspaceKind(p Persona, isSubagent bool, requestKind, threadSource string) *string {
	if isSubagent || strings.EqualFold(strings.TrimSpace(requestKind), "thread_title") ||
		strings.EqualFold(strings.TrimSpace(threadSource), "thread_title") {
		return nil
	}
	if ResolvePersonaTelemetrySpec(p.Originator, p.ClientName).BaseSessionSource == "cli" {
		wk := "projectless"
		return &wk
	}
	return nil
}
