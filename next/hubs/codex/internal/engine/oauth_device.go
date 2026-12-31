package engine

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/account"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/sdk/paramoverride"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/textutil"
)

const (
	deviceOAuthSessionTTL = 15 * time.Minute
	devicePollLockTTL     = 50 * time.Second
	defaultDeviceInterval = 5
	maxDeviceInterval     = 60
	deviceSlowDownStep    = 5

	DevicePollPending = "pending"
	DevicePollDone    = "done"
	DevicePollExpired = "expired"
	DevicePollError   = "error"
)

type storedDeviceOAuthSession struct {
	DeviceAuthID string `json:"device_auth_id"`
	UserCode     string `json:"user_code"`
	Interval     int    `json:"interval"`
	ExpiresAt    int64  `json:"expires_at"`
	LastPollMs   int64  `json:"last_poll_ms,omitempty"`
	OAuthStartInput
	// AssignedIdentity marks UserAgent and Originator as chosen by the hub for a new account.
	AssignedIdentity bool `json:"assigned_identity,omitempty"`
}

// StartDeviceOAuth requests a new OpenAI device code through bridge + ProxyURL and persists the session.
func (e *Engine) StartDeviceOAuth(ctx context.Context, in OAuthStartInput) (*DeviceOAuthStartResult, error) {
	if err := validateOAuthStartInput(&in); err != nil {
		return nil, err
	}
	assigned := e.assignNewAccountIdentity(&in)
	agent := (AccountCredentials{InstallationID: in.InstallationID, UserAgent: in.UserAgent, Originator: in.Originator, PinUserAgentVersion: in.PinUserAgentVersion}).ResolveAgent(e.Settings())
	reqBody, _ := json.Marshal(map[string]string{"client_id": CodexClientID})
	status, body, err := e.postRawAuthEndpoint(ctx, in.ProxyURL, agent, e.ep.Auth+"/api/accounts/deviceauth/usercode", "application/json", reqBody)
	if err != nil {
		return nil, err
	}
	if status == http.StatusNotFound {
		return nil, &OAuthFlowError{
			StatusCode: http.StatusBadRequest,
			Code:       "device_auth_disabled",
			Message:    "device code login is not enabled for this ChatGPT account or workspace / 该 ChatGPT 账号或工作区未启用设备码登录",
		}
	}
	if status < 200 || status > 299 {
		return nil, &OAuthFlowError{
			StatusCode: http.StatusBadGateway,
			Code:       "upstream_error",
			Message:    "device code request failed / 向 OpenAI 申请设备码失败: " + RedactRuntimeSecrets(describeOAuthErrorBody(status, body), in.ProxyURL, AccountCredentials{}),
		}
	}
	deviceAuthID := strings.TrimSpace(gjson.GetBytes(body, "device_auth_id").String())
	userCode := cmp.Or(
		strings.TrimSpace(gjson.GetBytes(body, "user_code").String()),
		strings.TrimSpace(gjson.GetBytes(body, "usercode").String()),
	)
	if deviceAuthID == "" || userCode == "" || strings.IndexFunc(userCode, unicode.IsControl) >= 0 {
		return nil, &OAuthFlowError{StatusCode: http.StatusBadGateway, Code: "upstream_error", Message: "the device code response has no valid device_auth_id or user_code / 设备码响应缺少有效的 device_auth_id 或 user_code"}
	}

	interval := parseDevicePollInterval(gjson.GetBytes(body, "interval"))
	sess := storedDeviceOAuthSession{
		DeviceAuthID:     deviceAuthID,
		UserCode:         userCode,
		Interval:         interval,
		ExpiresAt:        e.now().Add(deviceOAuthSessionTTL).Unix(),
		OAuthStartInput:  in,
		AssignedIdentity: assigned,
	}
	sessionID := randomOAuthToken(24)
	if err := e.saveOAuthSessionJSON(ctx, account.KVDeviceNamespace, sessionID, sess, deviceOAuthSessionTTL); err != nil {
		return nil, err
	}
	return &DeviceOAuthStartResult{
		SessionID:       sessionID,
		VerificationURL: e.ep.Auth + "/codex/device",
		UserCode:        userCode,
		Interval:        interval,
		ExpiresIn:       int(deviceOAuthSessionTTL / time.Second),
	}, nil
}

// PollDeviceOAuth polls OpenAI's device-code endpoint under a per-session lock and redeems tokens on approval.
func (e *Engine) PollDeviceOAuth(ctx context.Context, in DeviceOAuthPollInput) (*DeviceOAuthPollResult, error) {
	sessionID := strings.TrimSpace(in.SessionID)
	if sessionID == "" {
		return nil, &OAuthFlowError{StatusCode: http.StatusBadRequest, Code: "missing_session_id", Message: "session_id is required / 缺少 session_id"}
	}
	if err := validateOAuthFormStrings(in.InstallationID, in.UserAgent, in.Originator); err != nil {
		return nil, err
	}
	unlock, ok, lErr := e.tryLock(ctx, account.PollLockName(sessionID), devicePollLockTTL)
	if lErr != nil {
		return nil, lErr
	}
	if !ok {
		return &DeviceOAuthPollResult{Status: DevicePollPending}, nil
	}
	defer unlock(context.WithoutCancel(ctx))
	return e.pollDeviceUnderLock(ctx, sessionID, in)
}

func (e *Engine) pollDeviceUnderLock(ctx context.Context, sessionID string, in DeviceOAuthPollInput) (*DeviceOAuthPollResult, error) {
	var sess storedDeviceOAuthSession
	found, err := e.loadOAuthSessionJSON(ctx, account.KVDeviceNamespace, sessionID, &sess)
	if err != nil {
		return nil, err
	}
	now := e.now()
	if !found || now.Unix() >= sess.ExpiresAt {
		if found {
			_ = e.deleteOAuthSession(ctx, account.KVDeviceNamespace, sessionID)
		}
		return &DeviceOAuthPollResult{Status: DevicePollExpired, Message: "the device code expired; start again / 设备码已过期，请重新开始"}, nil
	}
	if sess.LastPollMs > 0 && now.UnixMilli()-sess.LastPollMs < int64(max(sess.Interval-1, 0))*1000 {
		return &DeviceOAuthPollResult{Status: DevicePollPending, Interval: sess.Interval}, nil
	}
	sess.LastPollMs = now.UnixMilli()
	remTTL := max(time.Unix(sess.ExpiresAt, 0).Sub(now), time.Second)
	if err := e.saveOAuthSessionJSON(ctx, account.KVDeviceNamespace, sessionID, sess, remTTL); err != nil {
		return nil, err
	}

	meta := e.resumeOAuthInput(OAuthStartInput{
		ProxyURL:            in.ProxyURL,
		ClearProxy:          in.ClearProxy,
		AccountID:           in.AccountID,
		AccountAPIKey:       in.AccountAPIKey,
		InstallationID:      in.InstallationID,
		UserAgent:           in.UserAgent,
		Originator:          in.Originator,
		PinUserAgentVersion: in.PinUserAgentVersion,
	}, sess.OAuthStartInput, sess.AssignedIdentity)
	if err := e.checkProxyRequired(meta.ProxyURL); err != nil {
		return nil, err
	}
	agent := (AccountCredentials{InstallationID: meta.InstallationID, UserAgent: meta.UserAgent, Originator: meta.Originator, PinUserAgentVersion: meta.PinUserAgentVersion}).ResolveAgent(e.Settings())
	pollBody, _ := json.Marshal(map[string]string{
		"device_auth_id": sess.DeviceAuthID,
		"user_code":      sess.UserCode,
	})
	status, body, postErr := e.postRawAuthEndpoint(ctx, meta.ProxyURL, agent, e.ep.Auth+"/api/accounts/deviceauth/token", "application/json", pollBody)
	if postErr != nil {
		return &DeviceOAuthPollResult{
			Status:   DevicePollPending,
			Interval: sess.Interval,
			Message:  "cannot reach the OpenAI authorization server, retrying / 无法连接 OpenAI 授权服务器，正在重试",
		}, nil
	}
	return e.handleDevicePollStatus(ctx, sessionID, &sess, remTTL, meta, status, body)
}

func (e *Engine) handleDevicePollStatus(
	ctx context.Context,
	sessionID string,
	sess *storedDeviceOAuthSession,
	remTTL time.Duration,
	meta OAuthStartInput,
	status int,
	body []byte,
) (*DeviceOAuthPollResult, error) {
	switch {
	case status == http.StatusForbidden || status == http.StatusNotFound:
		return &DeviceOAuthPollResult{Status: DevicePollPending, Interval: sess.Interval}, nil
	case status == http.StatusTooManyRequests:
		sess.Interval = min(sess.Interval+deviceSlowDownStep, maxDeviceInterval)
		_ = e.saveOAuthSessionJSON(ctx, account.KVDeviceNamespace, sessionID, *sess, remTTL)
		return &DeviceOAuthPollResult{Status: DevicePollPending, Interval: sess.Interval}, nil
	case status < 200 || status > 299:
		_ = e.deleteOAuthSession(ctx, account.KVDeviceNamespace, sessionID)
		return &DeviceOAuthPollResult{
			Status:  DevicePollError,
			Message: RedactRuntimeSecrets("device code login failed / 设备码登录失败: "+describeOAuthErrorBody(status, body, sess.DeviceAuthID, sess.UserCode), meta.ProxyURL, AccountCredentials{}),
		}, nil
	}

	_ = e.deleteOAuthSession(ctx, account.KVDeviceNamespace, sessionID)
	code := strings.TrimSpace(gjson.GetBytes(body, "authorization_code").String())
	verifier := strings.TrimSpace(gjson.GetBytes(body, "code_verifier").String())
	if code == "" || verifier == "" {
		return &DeviceOAuthPollResult{
			Status:  DevicePollError,
			Message: "the approval response has no authorization_code or code_verifier / 授权响应缺少 authorization_code 或 code_verifier",
		}, nil
	}
	payload, err := e.redeemOAuthAuthorizationCode(ctx, TypeDevice, meta, code, verifier, e.ep.Auth+"/deviceauth/callback")
	if err != nil {
		msg := err.Error()
		var flowErr *OAuthFlowError
		if errors.As(err, &flowErr) {
			msg = flowErr.Message
		}
		return &DeviceOAuthPollResult{Status: DevicePollError, Message: RedactRuntimeSecrets(msg, meta.ProxyURL, AccountCredentials{}, code, verifier)}, nil
	}
	return &DeviceOAuthPollResult{Status: DevicePollDone, Account: payload}, nil
}

func validateOAuthStartInput(in *OAuthStartInput) error {
	in.ProxyURL = strings.TrimSpace(in.ProxyURL)
	in.AccountAPIKey = strings.TrimSpace(in.AccountAPIKey)
	in.InstallationID = strings.TrimSpace(in.InstallationID)
	in.UserAgent = strings.TrimSpace(in.UserAgent)
	in.Originator = strings.TrimSpace(in.Originator)
	return validateOAuthFormStrings(in.InstallationID, in.UserAgent, in.Originator)
}

func validateOAuthFormStrings(instID, userAgent, originator string) error {
	if instID != "" && !codexprim.IsUUIDv4(instID) {
		return &OAuthFlowError{StatusCode: http.StatusBadRequest, Code: "invalid_installation_id", Message: "installation_id must be a valid UUID v4 / installation_id 必须是有效的 UUID v4"}
	}
	if !paramoverride.ValidHeaderValue(userAgent) {
		return &OAuthFlowError{StatusCode: http.StatusBadRequest, Code: "invalid_user_agent", Message: "user_agent must not contain control characters / user_agent 不能包含控制字符"}
	}
	if !paramoverride.ValidHeaderValue(originator) {
		return &OAuthFlowError{StatusCode: http.StatusBadRequest, Code: "invalid_originator", Message: "originator must not contain control characters / originator 不能包含控制字符"}
	}
	return nil
}

func mergeOAuthInputMeta(in OAuthStartInput) OAuthStartInput {
	in.ProxyURL = strings.TrimSpace(in.ProxyURL)
	if in.ClearProxy {
		in.ProxyURL = ""
	}
	in.AccountAPIKey = strings.TrimSpace(in.AccountAPIKey)
	in.InstallationID = strings.TrimSpace(in.InstallationID)
	in.UserAgent = strings.TrimSpace(in.UserAgent)
	in.Originator = strings.TrimSpace(in.Originator)
	return in
}

func describeOAuthErrorBody(status int, body []byte, secrets ...string) string {
	detail := account.OAuthErrorCode(body)
	desc := cmp.Or(gjson.GetBytes(body, "error_description").String(), gjson.GetBytes(body, "error.message").String())
	switch {
	case detail == "":
		detail = desc
	case desc != "":
		detail += ": " + desc
	}
	detail = hubcore.RedactSecrets(detail, secrets...)
	if strings.TrimSpace(detail) == "" {
		detail = textutil.Clip(hubcore.RedactSecrets(strings.TrimSpace(string(body)), secrets...), 200)
	}
	return fmt.Sprintf("status %d: %s", status, textutil.Clip(detail, 300))
}

func parseDevicePollInterval(r gjson.Result) int {
	n := 0
	switch r.Type {
	case gjson.Number:
		n = int(r.Int())
	case gjson.String:
		n, _ = strconv.Atoi(strings.TrimSpace(r.String()))
	}
	if n <= 0 {
		return defaultDeviceInterval
	}
	return min(n, maxDeviceInterval)
}

func randomOAuthToken(numBytes int) string {
	b := make([]byte, numBytes)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
