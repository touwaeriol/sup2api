package codex

import (
	"context"
	"encoding/base64"
	"strconv"
	"strings"
	"testing"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

// xErrorJSON is the x-error-json header of an error with code.
func xErrorJSON(code string) string {
	return base64.StdEncoding.EncodeToString([]byte(`{"error":{"code":"` + code + `"}}`))
}

// overloadedBody is the error object of the overload error event the ChatGPT
// backends sent on 2026-11-25, as the core hands it to ClassifyError.
const overloadedBody = `{"error":{"message":"Our servers are currently overloaded. Please try again later.",` +
	`"type":"service_unavailable_error","param":null,"code":"server_is_overloaded",` +
	`"headers":{"retry-after":"309","retry-after-ms":"309000"}}}`

func TestClassifyError(t *testing.T) {
	p := newTestPlugin(DefaultEndpoints)
	now := testNow.Unix()
	const (
		ret  = pluginv1.ClassifyErrorResponse_ACTION_RETURN_TO_CLIENT
		fail = pluginv1.ClassifyErrorResponse_ACTION_FAILOVER
		none = pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_UNSPECIFIED
		cool = pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_COOLDOWN
	)
	full5h := slotHeaders(map[string]string{}, "primary", "300", "100", "1800003600")
	weekAhead := strconv.FormatInt(now+8*24*3600, 10)
	for _, tc := range []struct {
		name         string
		status       int32
		headers      map[string]string
		body         string
		transport    string
		action       pluginv1.ClassifyErrorResponse_Action
		effect       pluginv1.ClassifyErrorResponse_AccountEffect
		until        int64 // automatic disable (and cooldown, clamped to a week); 0 = none
		code         string
		clientStatus int32  // client_status, 0 = the upstream status
		reason       string // substring
		local        bool   // local_failure
	}{
		{name: "429 with a full 5h window", status: 429,
			headers: slotHeaders(slotHeaders(map[string]string{}, "primary", "300", "100", "1800003600"), "secondary", "10080", "30", "1800500000"),
			body:    `{"error":{"type":"usage_limit_reached","message":"The usage limit has been reached"}}`,
			action:  fail, effect: cool, until: 1800003600, code: "usage_limit_reached", reason: "Codex usage limit reached until "},
		{name: "429 with a full weekly window in the primary slot", status: 429,
			headers: slotHeaders(slotHeaders(map[string]string{}, "primary", "10080", "100.0", "1800090000"), "secondary", "300", "12", "1800001000"),
			body:    `{"error":{"message":"slow down"}}`, action: fail, effect: cool, until: 1800090000},
		{name: "429 with both windows full: the latest reset", status: 429,
			headers: slotHeaders(slotHeaders(map[string]string{}, "primary", "300", "100", "1800003600"), "secondary", "10080", "100", "1800500000"),
			action:  fail, effect: cool, until: 1800500000},
		{name: "429 with a full window of another length", status: 429,
			headers: slotHeaders(map[string]string{}, "secondary", "1440", "100", "1800050000"),
			action:  fail, effect: cool, until: 1800050000},
		{name: "429 reset over a week: disabled to it, cooldown clamped to a week", status: 429,
			headers: slotHeaders(map[string]string{}, "primary", "10080", "100", weekAhead),
			action:  fail, effect: cool, until: now + 8*24*3600},
		{name: "429 full without reset-at: the body's resets_in_seconds", status: 429,
			headers: slotHeaders(map[string]string{"retry-after": "120"}, "primary", "300", "100", ""),
			body:    `{"error":{"type":"usage_limit_reached","resets_in_seconds":600}}`,
			action:  fail, effect: cool, until: now + 600, code: "usage_limit_reached", reason: "(resets_in_seconds)"},
		{name: "429 full window without usage_limit_reached ignores retry-after", status: 429,
			headers: slotHeaders(map[string]string{"retry-after": "120"}, "primary", "300", "100", ""),
			body:    `{"error":{"message":"slow down"}}`, action: ret, effect: none, reason: "without a used-up usage window"},
		{name: "429 with windows below 100 goes back", status: 429,
			headers: slotHeaders(slotHeaders(map[string]string{}, "primary", "300", "99.5", "1800003600"), "secondary", "10080", "40", "1800500000"),
			body:    `{"error":{"message":"slow down"}}`, action: ret, effect: none},
		{name: "plain 429 goes back", status: 429, body: `{"error":{"message":"slow down","code":"rate_limit_exceeded"}}`,
			action: ret, effect: none, code: "rate_limit_exceeded", reason: "without a used-up usage window"},
		// usage_limit_reached (codex-rs: error type; also taken as the code):
		// another account, this one out until the reset the body or the
		// headers name, whichever is later, else for usageLimitDefault.
		{name: "usage_limit_reached: the body's resets_at", status: 429,
			body:   `{"error":{"type":"usage_limit_reached","message":"The usage limit has been reached","plan_type":"pro","resets_at":1800007200,"resets_in_seconds":7200}}`,
			action: fail, effect: cool, until: 1800007200, code: "usage_limit_reached", reason: "Codex usage limit reached until 2027-01-15T10:00:00Z (resets_at): The usage limit has been reached"},
		{name: "usage_limit_reached as the code", status: 429,
			body:   `{"error":{"code":"usage_limit_reached","resets_at":1800007200}}`,
			action: fail, effect: cool, until: 1800007200, code: "usage_limit_reached", reason: "(resets_at)"},
		{name: "nested error envelope usage_limit_reached", status: 429,
			body:   `{"type":"error","status":429,"error":{"type":"usage_limit_reached","resets_in_seconds":60}}`,
			action: fail, effect: cool, until: now + 60, code: "usage_limit_reached", reason: "(resets_in_seconds)"},
		{name: "usage_limit_reached: the body's reset after the header's", status: 429,
			headers: full5h, body: `{"error":{"type":"usage_limit_reached","resets_at":1800500000}}`,
			action: fail, effect: cool, until: 1800500000, reason: "(resets_at)"},
		{name: "usage_limit_reached: the header's reset after the body's", status: 429,
			headers: full5h, body: `{"error":{"type":"usage_limit_reached","resets_at":1800001000}}`,
			action: fail, effect: cool, until: 1800003600, reason: "(x-codex window reset)"},
		{name: "usage_limit_reached: a past resets_at falls back to resets_in_seconds", status: 429,
			body:   `{"error":{"type":"usage_limit_reached","resets_at":1799990000,"resets_in_seconds":900}}`,
			action: fail, effect: cool, until: now + 900, reason: "(resets_in_seconds)"},
		{name: "usage_limit_reached: a past resets_at alone is the default", status: 429,
			body:   `{"error":{"type":"usage_limit_reached","resets_at":1799990000}}`,
			action: fail, effect: cool, until: now + 3600, reason: "(default)"},
		{name: "usage_limit_reached: a past resets_at and a full window", status: 429,
			headers: full5h, body: `{"error":{"type":"usage_limit_reached","resets_at":1799990000}}`,
			action: fail, effect: cool, until: 1800003600, reason: "(x-codex window reset)"},
		{name: "usage_limit_reached: a resets_at over 366 days ahead is ignored", status: 429,
			body:   `{"error":{"type":"usage_limit_reached","resets_at":1800000000000}}`,
			action: fail, effect: cool, until: now + 3600, reason: "(default)"},
		{name: "usage_limit_reached: a resets_in_seconds over 366 days is ignored", status: 429,
			body:   `{"error":{"type":"usage_limit_reached","resets_in_seconds":40000000}}`,
			action: fail, effect: cool, until: now + 3600, reason: "(default)"},
		{name: "usage_limit_reached: resets_at a month ahead", status: 429,
			body:   `{"error":{"type":"usage_limit_reached","resets_at":` + strconv.FormatInt(now+30*24*3600, 10) + `}}`,
			action: fail, effect: cool, until: now + 30*24*3600, reason: "(resets_at)"},
		{name: "usage_limit_reached: the disable stops at 365 days", status: 429,
			body:   `{"error":{"type":"usage_limit_reached","resets_at":` + strconv.FormatInt(now+366*24*3600-10, 10) + `}}`,
			action: fail, effect: cool, until: now + 365*24*3600, reason: "(resets_at)"},
		{name: "usage_limit_reached without any reset: the default", status: 429,
			body:   `{"error":{"type":"usage_limit_reached","message":"The usage limit has been reached"}}`,
			action: fail, effect: cool, until: now + 3600, code: "usage_limit_reached", reason: "(default)"},
		{name: "usage_limit_reached with a null resets_at: the default", status: 429,
			body:   `{"error":{"type":"usage_limit_reached","resets_at":null}}`,
			action: fail, effect: cool, until: now + 3600, reason: "(default)"},
		// spend_limit_reached (codex-rs GatewaySpendLimitExceeded): another
		// account, this one out until the reset named, else for a day.
		{name: "spend_limit_reached without a reset", status: 429,
			body:   `{"error":{"type":"usage_limit_reached","code":"spend_limit_reached","message":"You've reached your spend limit."}}`,
			action: fail, effect: cool, until: now + 24*3600, code: "spend_limit_reached",
			reason: "Codex spend limit reached until 2027-01-16T08:00:00Z (default) [spend_limit_reached]: You've reached your spend limit."},
		{name: "spend_limit_reached with resets_at", status: 429,
			body:   `{"error":{"type":"usage_limit_reached","code":"spend_limit_reached","resets_at":1800090000}}`,
			action: fail, effect: cool, until: 1800090000, code: "spend_limit_reached", reason: "Codex spend limit reached until"},
		{name: "spend_limit_reached code alone", status: 429,
			body:   `{"error":{"code":"spend_limit_reached"}}`,
			action: fail, effect: cool, until: now + 24*3600, code: "spend_limit_reached", reason: "(default)"},
		{name: "spend_limit_reached with a full window: the later", status: 429,
			headers: full5h, body: `{"error":{"type":"usage_limit_reached","code":"spend_limit_reached"}}`,
			action: fail, effect: cool, until: 1800003600, code: "spend_limit_reached", reason: "Codex spend limit reached until"},
		{name: "spend_limit_reached on another status goes back", status: 400,
			body:   `{"error":{"code":"spend_limit_reached"}}`,
			action: ret, effect: none, code: "spend_limit_reached"},
		// WebSocket session errors go back to the client without a cooldown,
		// whatever their status.
		{name: "websocket previous_response_not_found goes back", status: 400,
			body:   `{"type":"error","status":400,"error":{"type":"invalid_request_error","code":"previous_response_not_found","param":"previous_response_id","message":"Previous response not found."}}`,
			action: ret, effect: none, code: "previous_response_not_found", local: true},
		{name: "websocket connection limit goes back", status: 400,
			body:   `{"type":"error","status":400,"error":{"type":"invalid_request_error","code":"websocket_connection_limit_reached","message":"Responses websocket connection limit reached (60 minutes)."}}`,
			action: ret, effect: none, code: "websocket_connection_limit_reached", local: true},
		{name: "websocket connection limit on a 5xx goes back", status: 503,
			body:   `{"type":"error","status":503,"error":{"code":"websocket_connection_limit_reached"}}`,
			action: ret, effect: none, code: "websocket_connection_limit_reached", local: true},
		{name: "websocket message too large goes back", status: 413,
			body:   `{"type":"error","status":413,"error":{"type":"invalid_request_error","code":"websocket_message_too_large"}}`,
			action: ret, effect: none, code: "websocket_message_too_large", local: true},
		{name: "websocket connection limit on a 429 goes back", status: 429,
			body:   `{"type":"error","status":429,"error":{"code":"websocket_connection_limit_reached"}}`,
			action: ret, effect: none, code: "websocket_connection_limit_reached", local: true},
		{name: "usage_limit_reached on another status goes back", status: 400,
			body:   `{"error":{"type":"usage_limit_reached"}}`,
			action: ret, effect: none, code: "usage_limit_reached"},
		{name: "200 with a full window", status: 200, headers: full5h, action: ret, effect: none},
		{name: "503 with a full window", status: 503, headers: full5h, body: `bad gateway`, action: fail, effect: cool},
		{name: "401 token", status: 401, headers: full5h, body: `{"detail":"Unauthorized"}`,
			action: fail, effect: cool, reason: "authorize the account again"},
		{name: "403 edge page", status: 403, headers: map[string]string{"content-type": "text/html"}, body: `<!DOCTYPE html><title>Just a moment...</title>`,
			action: fail, effect: none},
		// 403s are only classified (docs/PLUGIN-CODEX.md §46): no cooldown,
		// no disable; the core's rules decide what they do to the account.
		// The harness checks both for every 403.
		{name: "403 of an unknown code fails over", status: 403, body: `{"error":{"message":"forbidden"}}`,
			action: fail, effect: none, reason: "upstream refused the account (403), unknown reason / 上游拒绝了账号，原因未知: forbidden"},
		{name: "403 of an unknown code passes it on", status: 403, body: `{"error":{"message":"nope","code":"some_new_code"}}`,
			action: fail, effect: none, code: "some_new_code", reason: "unknown reason"},
		{name: "403 workspace denied", status: 403, body: `{"detail":{"code":"codex_workspace_access_denied","message":"no access"}}`,
			action: fail, effect: none, code: "codex_workspace_access_denied",
			reason: "workspace has no Codex access / 账号所在工作区无 Codex 权限: upstream 403 [codex_workspace_access_denied]: no access"},
		{name: "403 invalid workspace", status: 403, body: `{"error":{"code":"invalid_workspace_selected"}}`,
			action: fail, effect: none, code: "invalid_workspace_selected", reason: "invalid workspace selected"},
		{name: "403 region", status: 403, body: `{"error":{"code":"unsupported_country_region_territory","message":"Country, region, or territory not supported"}}`,
			action: fail, effect: none, code: "unsupported_country_region_territory", reason: "请检查账号代理"},
		{name: "403 access program in x-error-json", status: 403, headers: map[string]string{"x-error-json": xErrorJSON("access_program_not_enabled")},
			body: `{"error":{"message":"denied"}}`, action: fail, effect: none, code: "access_program_not_enabled", reason: "access program not enabled"},
		{name: "403 model not found", status: 403, body: `{"error":{"code":"model_not_found"}}`,
			action: fail, effect: none, code: "model_not_found", reason: "model not available to this account"},
		{name: "403 request authorization denied goes back", status: 403, body: `{"detail":{"code":"request_authorization_denied","message":"denied"}}`,
			action: ret, effect: none, code: "request_authorization_denied", reason: "upstream refused the request (403), not the account"},
		{name: "403 misalignment goes back", status: 403, body: `{"error":{"code":"misalignment_policy_violation"}}`,
			action: ret, effect: none, code: "misalignment_policy_violation"},
		{name: "403 inference hook goes back", status: 403, body: `{"error":{"code":"inference_hook_denied"}}`,
			action: ret, effect: none, code: "inference_hook_denied"},
		{name: "403 cf-mitigated challenge stays an edge block", status: 403, headers: map[string]string{"cf-mitigated": "challenge"},
			body: `{"error":{"message":"blocked"}}`, action: fail, effect: none, reason: "edge blocked"},
		{name: "strong session code on a 503 cools down", status: 503,
			body:   `{"error":{"code":"daybreak_red_strong_session_required"}}`,
			action: fail, effect: cool, code: "daybreak_red_strong_session_required"},
		{name: "server error", status: 502, body: `bad gateway`, action: fail, effect: cool},
		{name: "bad request", status: 400, body: `{"error":{"message":"Unsupported parameter: foo","type":"invalid_request_error","code":"unsupported_parameter"}}`,
			action: ret, effect: none, code: "unsupported_parameter"},
		{name: "transport", status: 0, transport: "connection reset", action: fail, effect: cool, clientStatus: 502},
		// The helper's refusals before anything went upstream (its connection
		// limits, its shared state on a handshake) are the core's to classify
		// (core.ErrUpstreamTransportLocal, CONTRACTS §157.9): it never asks,
		// so a transport error naming one is an ordinary one here.
		{name: "transport naming the helper connection limit", status: 0, action: fail, effect: cool, clientStatus: 502,
			transport: `failed to WebSocket dial: local capacity: 4 websocket connections of the account open`},
		{name: "transport naming the helper shared state", status: 0, action: fail, effect: cool, clientStatus: 502,
			transport: `failed to WebSocket dial: codex_shared_state_unavailable: shared state store unavailable`},
		// sub2api-codex-cli could not use the shared state store: nothing
		// went upstream, the account is not to blame.
		{name: "helper shared state unavailable", status: 503, action: fail, effect: none, clientStatus: 503, local: true,
			body: `{"error":{"type":"codex_shared_state_unavailable","message":"shared state store unavailable"}}`,
			code: "codex_shared_state_unavailable", reason: "shared state store unavailable"},
		{name: "upstream 503 of another type cools down", status: 503, action: fail, effect: cool,
			body: `{"error":{"type":"service_unavailable_error","message":"codex_shared_state_unavailable"}}`},
		// The error the ChatGPT backends sent on 2026-11-25: as the core hands
		// over an early stream error (500) and a stream-only one (502).
		{name: "overloaded stream error", status: 500, body: overloadedBody,
			action: fail, effect: cool, code: "server_is_overloaded", clientStatus: 529, reason: "500"},
		{name: "overloaded on a stream-only answer", status: 502, body: overloadedBody,
			action: fail, effect: cool, code: "server_is_overloaded", clientStatus: 529},
		{name: "server_error keeps the upstream status", status: 500,
			body:   `{"error":{"message":"An error occurred while processing your request.","type":"server_error","param":null,"code":"server_error"}}`,
			action: fail, effect: cool, code: "server_error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := p.ClassifyError(context.Background(), &pluginv1.ClassifyErrorRequest{
				Meta: &pluginv1.RequestMeta{Protocol: ProtocolResponses}, Account: account(TypeDevice, `{}`),
				Status: tc.status, Headers: tc.headers, BodyPrefix: []byte(tc.body), TransportError: tc.transport,
			})
			if err != nil {
				t.Fatal(err)
			}
			if r.GetAction() != tc.action || r.GetAccountEffect() != tc.effect {
				t.Fatalf("action/effect = %v %v, want %v %v (%s)", r.GetAction(), r.GetAccountEffect(), tc.action, tc.effect, r.GetReason())
			}
			if tc.code != "" && r.GetClientErrorCode() != tc.code {
				t.Fatalf("client code = %q, want %q", r.GetClientErrorCode(), tc.code)
			}
			if r.GetLocalFailure() != tc.local {
				t.Fatalf("local_failure = %v, want %v", r.GetLocalFailure(), tc.local)
			}
			if r.GetClientStatus() != tc.clientStatus {
				t.Fatalf("client status = %d, want %d", r.GetClientStatus(), tc.clientStatus)
			}
			if !strings.Contains(r.GetReason(), tc.reason) {
				t.Fatalf("reason = %q, want %q", r.GetReason(), tc.reason)
			}
			if r.GetQuota() != nil {
				t.Fatalf("quota = %+v, want none (the core samples the headers)", r.GetQuota())
			}
			// A 403 never cools down nor disables (the core's rules do).
			if tc.status == 403 && r.GetCooldownUntilUnix() != 0 {
				t.Fatalf("403 cooldown until %d, want none", r.GetCooldownUntilUnix())
			}
			st := r.GetAutomaticState()
			if tc.until == 0 {
				if st != nil {
					t.Fatalf("automatic state = %+v, want none", st)
				}
				return
			}
			cooldown := min(tc.until, now+7*24*3600)
			if st.GetAction() != pluginv1.AccountAutomaticState_ACTION_DISABLE || st.GetUntilUnix() != tc.until || st.GetReason() != r.GetReason() ||
				r.GetCooldownUntilUnix() != cooldown {
				t.Fatalf("automatic state %+v, cooldown until %s, want disable until %s, cooldown until %s", st,
					time.Unix(r.GetCooldownUntilUnix(), 0).UTC(), time.Unix(tc.until, 0).UTC(), time.Unix(cooldown, 0).UTC())
			}
			if want := " until " + time.Unix(tc.until, 0).UTC().Format(time.RFC3339) + " ("; !strings.Contains(r.GetReason(), want) {
				t.Fatalf("reason = %q, want %q", r.GetReason(), want)
			}
		})
	}
}

// TestClassifyErrorRelogin: a 403 asking for a stronger sign-in moves the
// request to another account with a reason asking for a new sign-in; it
// neither cools the account down nor disables it.
func TestClassifyErrorRelogin(t *testing.T) {
	p := newTestPlugin(DefaultEndpoints)
	for _, tc := range []struct {
		name    string
		headers map[string]string
		body    string
		message string
	}{
		{name: "error.code", headers: map[string]string{"retry-after": "300"},
			body:    `{"error":{"message":"Sign in again with SSO.","type":"invalid_request_error","code":"daybreak_red_strong_session_required"}}`,
			message: "Sign in again with SSO."},
		{name: "detail.code", body: `{"detail":{"code":"daybreak_red_strong_session_required","message":"Use your workspace SSO."}}`,
			message: "Use your workspace SSO."},
		{name: "x-error-json header", headers: map[string]string{"x-error-json": xErrorJSON(codeStrongSession)},
			body: `{"error":{"message":"forbidden"}}`, message: "forbidden"},
		{name: "WebSocket envelope", body: `{"type":"error","status":403,"error":{"code":"daybreak_red_strong_session_required"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := p.ClassifyError(context.Background(), &pluginv1.ClassifyErrorRequest{
				Meta: &pluginv1.RequestMeta{Protocol: ProtocolResponses}, Account: account(TypeDevice, `{}`),
				Status: 403, Headers: tc.headers, BodyPrefix: []byte(tc.body),
			})
			if err != nil {
				t.Fatal(err)
			}
			if r.GetAction() != pluginv1.ClassifyErrorResponse_ACTION_FAILOVER ||
				r.GetAccountEffect() != pluginv1.ClassifyErrorResponse_ACCOUNT_EFFECT_UNSPECIFIED ||
				r.GetCooldownUntilUnix() != 0 {
				t.Fatalf("action/effect/cooldown = %v %v %d", r.GetAction(), r.GetAccountEffect(), r.GetCooldownUntilUnix())
			}
			if !strings.HasPrefix(r.GetReason(), "re-login required (passkey/SSO strong session) / 需要重新登录（passkey/SSO 强会话）: upstream 403") ||
				strings.HasPrefix(r.GetReason(), usageLimitReason) {
				t.Fatalf("reason = %q", r.GetReason())
			}
			if st := r.GetAutomaticState(); st != nil {
				t.Fatalf("automatic state = %+v, want none (never disabled)", st)
			}
			if r.GetClientErrorCode() != codeStrongSession || r.GetClientStatus() != 0 || r.GetClientMessage() != tc.message ||
				r.GetClientErrorType() != "permission_error" || r.GetLocalFailure() {
				t.Fatalf("client = %d %q %q %q", r.GetClientStatus(), r.GetClientErrorCode(), r.GetClientErrorType(), r.GetClientMessage())
			}
		})
	}
}

// TestSpendLimitNotLiftedByUsage: the clear a recovered usage query or an
// official reset sends (liftUsageLimit) lifts a usage limit's disable and
// cooldown, not a spend cap's.
func TestSpendLimitNotLiftedByUsage(t *testing.T) {
	p := newTestPlugin(DefaultEndpoints)
	prefix := liftUsageLimit().GetClearReasonPrefix()
	for body, lifted := range map[string]bool{
		`{"error":{"type":"usage_limit_reached"}}`:                              true,
		`{"error":{"type":"usage_limit_reached","code":"spend_limit_reached"}}`: false,
	} {
		r, err := p.ClassifyError(context.Background(), &pluginv1.ClassifyErrorRequest{
			Account: account(TypeDevice, `{}`), Status: 429, BodyPrefix: []byte(body),
		})
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.HasPrefix(r.GetAutomaticState().GetReason(), prefix) && strings.HasPrefix(r.GetReason(), prefix); got != lifted {
			t.Fatalf("%s: lifted by the usage clear = %v, want %v", body, got, lifted)
		}
	}
}
