package bgtelemetry

import (
	"net/http"
	"strings"
)

// resolveAnalyticsTurnOutcome computes the exact official codex-rs 0.179.0
// (status, codex_error_kind, turn_error, codex_error_http_status_code) tuple
// from BridgeWireObservation, implementing BOTH [P1-1] (`response.incomplete`)
// and [P1-2] (`api_bridge.rs` + `protocol/src/error.rs` triples — ZERO fake `"unauthorized"`!).
func resolveAnalyticsTurnOutcome(obs BridgeWireObservation) (status string, errKindPtr *string, turnErr any, httpStatusPtr *int) {
	completed := strings.ToLower(strings.TrimSpace(obs.CompletedStatus))
	switch completed {
	case "interrupted", "cancelled", "canceled":
		return "interrupted", nil, nil, nil
	}
	switch strings.ToLower(strings.TrimSpace(obs.ErrorCode)) {
	case "interrupted", "cancelled", "canceled", "client_disconnected", "client_cancelled", "client_canceled", "context_canceled":
		return "interrupted", nil, nil, nil
	}

	// [P1-1] HTTP 200 / WS 101 stream ending with response.incomplete:
	//   - IncompleteReason == "interrupted" -> status="interrupted", turn_error=nil, codex_error_kind=nil
	//   - IncompleteReason == "content_filter" -> status="failed", turn_error="other", codex_error_kind="content_filter", http_status=nil
	//   - Otherwise (e.g. "max_output_tokens" or empty) -> status="failed", turn_error="other", codex_error_kind="response_incomplete", http_status=nil
	if !obs.IsUpstreamFailure() && completed == "incomplete" {
		switch strings.ToLower(strings.TrimSpace(obs.IncompleteReason)) {
		case "interrupted", "cancelled", "canceled":
			return "interrupted", nil, nil, nil
		case "content_filter":
			k := "content_filter"
			return "failed", &k, "other", nil
		default:
			k := "response_incomplete"
			return "failed", &k, "other", nil
		}
	}

	if !obs.IsUpstreamFailure() && completed != "failed" {
		return "completed", nil, nil, nil
	}

	var rawStatus int
	if obs.HTTPErrorStatus != nil && *obs.HTTPErrorStatus > 0 {
		rawStatus = *obs.HTTPErrorStatus
	} else if obs.Status >= 400 {
		rawStatus = obs.Status
	}
	errKind, errVal, statusOut := classifyOfficialUpstreamError(rawStatus, obs.ErrorCode)
	return "failed", &errKind, errVal, statusOut
}

func isQuotaUsageLimitCode(codeLower string) bool {
	if codeLower == "" {
		return false
	}
	switch codeLower {
	case "usage_limit_reached", "spend_limit_reached", "usage_not_included",
		"insufficient_quota", "billing_hard_limit_reached", "plan_limit_reached":
		return true
	}
	return strings.Contains(codeLower, "usage_limit") ||
		strings.Contains(codeLower, "spend_limit") ||
		strings.Contains(codeLower, "quota")
}

// classifyOfficialUpstreamError maps (httpStatus, errorCode) to the exact
// (codex_error_kind, turn_error, codex_error_http_status_code) triple produced by
// codex-rs/core/src/api_bridge.rs + codex-rs/protocol/src/error.rs ([P1-2]).
func classifyOfficialUpstreamError(httpStatus int, rawErrorCode string) (string, any, *int) {
	code := strings.ToLower(strings.TrimSpace(rawErrorCode))

	if code == "server_is_overloaded" || code == "slow_down" || httpStatus == 529 {
		return "server_overloaded", "serverOverloaded", nil
	}
	if isQuotaUsageLimitCode(code) {
		return "usage_limit_reached", "usageLimitExceeded", nil
	}
	if code == "context_length_exceeded" || code == "context_window_exceeded" {
		return "context_window_exceeded", "contextWindowExceeded", nil
	}

	switch {
	case httpStatus == 0:
		return "retry_limit", "httpConnectionFailed", nil

	case httpStatus == http.StatusBadRequest:
		// protocol/src/error.rs:657,691: InvalidRequest maps to ("invalid_request", "other", None).
		return "invalid_request", "other", nil

	case httpStatus == http.StatusUnauthorized || httpStatus == http.StatusForbidden:
		st := httpStatus
		return "unexpected_status", map[string]any{
			"httpConnectionFailed": map[string]any{"httpStatusCode": st},
		}, &st

	case httpStatus == http.StatusTooManyRequests:
		st := http.StatusTooManyRequests
		return "retry_limit", map[string]any{
			"responseTooManyFailedAttempts": map[string]any{"httpStatusCode": st},
		}, &st

	case httpStatus == http.StatusInternalServerError:
		return "internal_server_error", "internalServerError", nil

	case httpStatus == http.StatusBadGateway || httpStatus == http.StatusServiceUnavailable || httpStatus == http.StatusGatewayTimeout:
		st := httpStatus
		return "unexpected_status", map[string]any{
			"httpConnectionFailed": map[string]any{"httpStatusCode": st},
		}, &st

	case httpStatus > 0:
		st := httpStatus
		return "unexpected_status", map[string]any{
			"httpConnectionFailed": map[string]any{"httpStatusCode": st},
		}, &st

	default:
		return "other", "other", nil
	}
}

func resolveMultiAgentTerminalTags(obs BridgeWireObservation, failed bool) (statusTag, errKind, abortReason string) {
	st, kindPtr, _, _ := resolveAnalyticsTurnOutcome(obs)
	switch st {
	case "interrupted":
		return "interrupted", "", "interrupted"
	case "failed":
		if kindPtr != nil {
			errKind = *kindPtr
		} else if failed {
			errKind = "other"
		}
		return "failed", errKind, ""
	default:
		return "completed", "", ""
	}
}
