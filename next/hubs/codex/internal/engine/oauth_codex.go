package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
	"net/http"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/account"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/subhub/bridge"
)

const (
	codexOAuthSessionTTL = 30 * time.Minute
	codexExchangeLockTTL = 30 * time.Second
)

type storedCodexOAuthSession struct {
	State    string `json:"state"`
	Verifier string `json:"code_verifier"`
	OAuthStartInput
	// AssignedIdentity marks UserAgent and Originator as chosen by the hub for a new account.
	AssignedIdentity bool `json:"assigned_identity,omitempty"`
}

// StartCodexOAuth creates a PKCE Sign in with Codex session and returns its session_id and authorize_url.
func (e *Engine) StartCodexOAuth(ctx context.Context, in OAuthStartInput) (*CodexOAuthStartResult, error) {
	if err := validateOAuthStartInput(&in); err != nil {
		return nil, err
	}
	assigned := e.assignNewAccountIdentity(&in)
	agent := (AccountCredentials{InstallationID: in.InstallationID, UserAgent: in.UserAgent, Originator: in.Originator, PinUserAgentVersion: in.PinUserAgentVersion}).ResolveAgent(e.Settings())
	sess := storedCodexOAuthSession{
		State:            randomOAuthToken(32),
		Verifier:         randomOAuthToken(64),
		OAuthStartInput:  in,
		AssignedIdentity: assigned,
	}
	sessionID := randomOAuthToken(24)
	if err := e.saveOAuthSessionJSON(ctx, account.KVCodexNamespace, sessionID, sess, codexOAuthSessionTTL); err != nil {
		return nil, err
	}
	return &CodexOAuthStartResult{
		SessionID:    sessionID,
		AuthorizeURL: account.AuthorizeURL(e.ep.Auth, sess.State, sess.Verifier, agent.Originator),
	}, nil
}

// ExchangeCodexOAuth verifies the callback state and redeems the authorization code via bridge + ProxyURL.
func (e *Engine) ExchangeCodexOAuth(ctx context.Context, in CodexOAuthExchangeInput) (*AuthorizedAccountPayload, error) {
	sessionID := strings.TrimSpace(in.SessionID)
	if sessionID == "" {
		return nil, &OAuthFlowError{StatusCode: http.StatusBadRequest, Code: "missing_session_id", Message: "session_id is required / 缺少 session_id"}
	}
	if err := validateOAuthFormStrings(in.InstallationID, in.UserAgent, in.Originator); err != nil {
		return nil, err
	}
	cb, err := account.ParseCallback(in.CallbackURL)
	if err != nil {
		return nil, &OAuthFlowError{StatusCode: http.StatusBadRequest, Code: "invalid_callback", Message: err.Error()}
	}
	unlock, ok, lErr := e.tryLock(ctx, codexExchangeLockName(sessionID), codexExchangeLockTTL)
	if lErr != nil {
		return nil, lErr
	}
	if !ok {
		return nil, &OAuthFlowError{
			StatusCode: http.StatusConflict,
			Code:       "session_busy",
			Message:    "this authorization is already being completed; wait for it / 该授权正在处理中，请等待结果",
		}
	}
	defer unlock(context.WithoutCancel(ctx))
	return e.exchangeCodexUnderLock(ctx, sessionID, cb, in)
}

func (e *Engine) exchangeCodexUnderLock(
	ctx context.Context,
	sessionID string,
	cb account.CallbackParams,
	in CodexOAuthExchangeInput,
) (*AuthorizedAccountPayload, error) {
	var sess storedCodexOAuthSession
	found, err := e.loadOAuthSessionJSON(ctx, account.KVCodexNamespace, sessionID, &sess)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, &OAuthFlowError{StatusCode: http.StatusNotFound, Code: "session_expired", Message: "the authorization session expired; generate a new link / 授权会话已过期或已使用，请重新生成授权链接"}
	}

	cbState := cb.State
	if cbState != sess.State && strings.TrimSuffix(cbState, account.LifeSciencesOAuthStateSuffix) == sess.State {
		cbState = sess.State
	}
	if cbState != sess.State {
		_ = e.deleteOAuthSession(ctx, account.KVCodexNamespace, sessionID)
		return nil, &OAuthFlowError{StatusCode: http.StatusBadRequest, Code: "state_mismatch", Message: "the callback does not belong to this authorization (state mismatch) / 回调网址不属于本次授权（state 不匹配），请重新生成授权链接"}
	}
	if cb.Error != "" {
		_ = e.deleteOAuthSession(ctx, account.KVCodexNamespace, sessionID)
		detail := cb.Error
		if cb.ErrorDescription != "" {
			detail += ": " + cb.ErrorDescription
		}
		return nil, &OAuthFlowError{StatusCode: http.StatusBadRequest, Code: "authorization_failed", Message: "the authorization was denied or failed / 授权被拒绝或失败: " + hubcore.RedactSecrets(detail, cb.Code)}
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
	if err := e.deleteOAuthSession(ctx, account.KVCodexNamespace, sessionID); err != nil {
		return nil, err
	}
	return e.redeemOAuthAuthorizationCode(ctx, TypeOAuth, meta, cb.Code, sess.Verifier, CodexRedirectURI)
}

func (e *Engine) redeemOAuthAuthorizationCode(
	ctx context.Context,
	authType string,
	meta OAuthStartInput,
	code, verifier, redirectURI string,
) (*AuthorizedAccountPayload, error) {
	agent := (AccountCredentials{InstallationID: meta.InstallationID, UserAgent: meta.UserAgent, Originator: meta.Originator, PinUserAgentVersion: meta.PinUserAgentVersion}).ResolveAgent(e.Settings())
	formBytes := account.EncodeOrderedForm([]account.FormPair{
		{Key: "grant_type", Val: "authorization_code"},
		{Key: "client_id", Val: CodexClientID},
		{Key: "code", Val: code},
		{Key: "redirect_uri", Val: redirectURI},
		{Key: "code_verifier", Val: verifier},
	})
	status, body, err := e.postRawAuthEndpoint(ctx, meta.ProxyURL, agent, e.ep.Auth+"/oauth/token", "application/x-www-form-urlencoded", formBytes)
	if err != nil {
		return nil, err
	}
	if status < 200 || status > 299 {
		return nil, &OAuthFlowError{
			StatusCode: http.StatusBadGateway,
			Code:       "token_exchange_failed",
			Message:    RedactRuntimeSecrets("token exchange failed / 换取令牌失败: "+describeOAuthErrorBody(status, body, code, verifier), meta.ProxyURL, AccountCredentials{}, code, verifier),
		}
	}
	var tr account.TokenResponse
	if err := json.Unmarshal(body, &tr); err != nil {
		return nil, &OAuthFlowError{
			StatusCode: http.StatusBadGateway,
			Code:       "token_exchange_failed",
			Message:    "unreadable token response / 无法解析令牌响应: " + RedactRuntimeSecrets(err.Error(), meta.ProxyURL, AccountCredentials{}, code, verifier),
		}
	}
	tr.AccessToken = strings.TrimSpace(tr.AccessToken)
	if tr.AccessToken == "" {
		return nil, &OAuthFlowError{
			StatusCode: http.StatusBadGateway,
			Code:       "token_exchange_failed",
			Message:    "the token response has no access_token / 令牌响应缺少 access_token",
		}
	}
	return e.buildAuthorizedPayload(ctx, authType, meta, tr), nil
}

func (e *Engine) buildAuthorizedPayload(
	ctx context.Context,
	authType string,
	meta OAuthStartInput,
	tr account.TokenResponse,
) *AuthorizedAccountPayload {
	now := e.now()
	jwtID := account.ParseJWTIdentity(tr.IDToken, tr.AccessToken)
	instID := e.resolveAuthorizedInstallationID(ctx, meta)
	expiresAt := jwtID.ExpiresAt
	if tr.ExpiresIn > 0 {
		expiresAt = now.Unix() + tr.ExpiresIn
	}
	var verifiedAt int64
	if jwtID.PlanType != "" || jwtID.SubscriptionActiveUntil != "" {
		verifiedAt = max(jwtID.IssuedAt, now.Unix())
	}

	creds := AccountCredentials{
		AccessToken:             tr.AccessToken,
		RefreshToken:            strings.TrimSpace(tr.RefreshToken),
		IDToken:                 strings.TrimSpace(tr.IDToken),
		ExpiresAt:               expiresAt,
		Email:                   jwtID.Email,
		PlanType:                jwtID.PlanType,
		ChatGPTAccountID:        jwtID.AccountID,
		InstallationID:          instID,
		UserAgent:               meta.UserAgent,
		Originator:              meta.Originator,
		PinUserAgentVersion:     meta.PinUserAgentVersion,
		SubscriptionActiveUntil: jwtID.SubscriptionActiveUntil,
	}
	return &AuthorizedAccountPayload{
		AuthType:                authType,
		AccountID:               meta.AccountID,
		AccountAPIKey:           meta.AccountAPIKey,
		ProxyURL:                meta.ProxyURL,
		ClearProxy:              meta.ClearProxy,
		Email:                   jwtID.Email,
		ChatGPTAccountID:        jwtID.AccountID,
		PlanType:                jwtID.PlanType,
		SubscriptionActiveUntil: jwtID.SubscriptionActiveUntil,
		SubscriptionVerifiedAt:  verifiedAt,
		InstallationID:          instID,
		Originator:              meta.Originator,
		UserAgent:               meta.UserAgent,
		PinUserAgentVersion:     meta.PinUserAgentVersion,
		TokenExpiresAt:          expiresAt,
		Credentials:             creds,
	}
}

func (e *Engine) resolveAuthorizedInstallationID(ctx context.Context, meta OAuthStartInput) string {
	if codexprim.IsUUIDv4(meta.InstallationID) {
		return meta.InstallationID
	}
	if meta.AccountID <= 0 || e.accounts == nil {
		return codexprim.NewUUIDv4()
	}
	existing, err := e.accounts.GetAccount(ctx, meta.AccountID)
	if err != nil || existing == nil {
		return codexprim.NewUUIDv4()
	}
	cand := cmp.Or(strings.TrimSpace(existing.InstallationID), strings.TrimSpace(existing.Credentials.InstallationID))
	if codexprim.IsUUIDv4(cand) && !strings.EqualFold(cand, codexprim.LegacyDeterministicInstallationID(meta.AccountID)) {
		return cand
	}
	return codexprim.NewUUIDv4()
}

func (e *Engine) postRawAuthEndpoint(
	ctx context.Context,
	proxyURL string,
	agent persona.Agent,
	targetURL, contentType string,
	body []byte,
) (int, []byte, error) {
	if e.bridge == nil {
		return 0, nil, &OAuthFlowError{StatusCode: http.StatusServiceUnavailable, Code: "bridge_not_ready", Message: "the transport bridge is not started / 传输桥尚未启动"}
	}
	if err := e.checkProxyRequired(proxyURL); err != nil {
		return 0, nil, err
	}
	headers := map[string]string{
		"Content-Type": contentType,
	}
	if persona.ResolvePersona(agent.UserAgent, agent.Originator, OfficialVersion).TLSProfile() == "native" {
		headers[codexprim.InternalTLSProfileHeader] = "native"
	}
	resp, err := e.bridge.DoHTTP(ctx, bridge.CallSpec{
		AccountID: 0,
		Ephemeral: true,
		ProxyURL:  proxyURL,
		Method:    http.MethodPost,
		URL:       targetURL,
		Headers:   headers,
		Body:      body,
	})
	if err != nil {
		return 0, nil, &OAuthFlowError{
			StatusCode: http.StatusBadGateway,
			Code:       "upstream_unavailable",
			Message:    "cannot reach the OpenAI authorization server / 无法连接 OpenAI 授权服务器: " + RedactRuntimeSecrets(err.Error(), proxyURL, AccountCredentials{}),
		}
	}
	defer resp.Body.Close()
	respBody, err := readBoundedBody(resp.Body, maxAuxResponseBodyBytes)
	if err != nil {
		return 0, nil, &OAuthFlowError{
			StatusCode: http.StatusBadGateway,
			Code:       "upstream_unavailable",
			Message:    "cannot read the authorization server response / 读取授权服务器响应失败: " + RedactRuntimeSecrets(err.Error(), proxyURL, AccountCredentials{}),
		}
	}
	return resp.StatusCode, respBody, nil
}

func (e *Engine) saveOAuthSessionJSON(ctx context.Context, kind, sessionID string, val any, ttl time.Duration) error {
	raw, err := json.Marshal(val)
	if err != nil {
		return err
	}
	sealed := raw
	if e.sealer != nil {
		if sealed, err = e.sealer.Seal(kind, sessionID, raw); err != nil {
			return err
		}
	}
	if e.oauthStore != nil {
		return e.oauthStore.SaveOAuthSession(ctx, kind, sessionID, sealed, ttl)
	}
	if e.host == nil {
		return &OAuthFlowError{StatusCode: http.StatusServiceUnavailable, Code: "engine_not_ready", Message: "the engine is not started / 引擎尚未启动"}
	}
	return e.host.KV().Set(ctx, kind, sessionID, sealed, ttl)
}

func (e *Engine) loadOAuthSessionJSON(ctx context.Context, kind, sessionID string, dst any) (bool, error) {
	var (
		raw   []byte
		found bool
		err   error
	)
	if e.oauthStore != nil {
		raw, found, err = e.oauthStore.LoadOAuthSession(ctx, kind, sessionID)
	} else if e.host != nil {
		raw, found, err = e.host.KV().Get(ctx, kind, sessionID)
	} else {
		return false, &OAuthFlowError{StatusCode: http.StatusServiceUnavailable, Code: "engine_not_ready", Message: "the engine is not started / 引擎尚未启动"}
	}
	if err != nil || !found || len(raw) == 0 {
		return false, err
	}
	if e.sealer != nil {
		if raw, err = e.sealer.Unseal(kind, sessionID, raw); err != nil {
			return false, err
		}
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return false, err
	}
	return true, nil
}

func (e *Engine) deleteOAuthSession(ctx context.Context, kind, sessionID string) error {
	if e.oauthStore != nil {
		return e.oauthStore.DeleteOAuthSession(ctx, kind, sessionID)
	}
	if e.host != nil {
		return e.host.KV().Delete(ctx, kind, sessionID)
	}
	return nil
}
