package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode"

	"github.com/coder/websocket"
)

// RefreshFailureKind classifies OAuth token refresh errors.
type RefreshFailureKind string

const (
	RefreshFailureAuthRejected RefreshFailureKind = "AUTH_REJECTED"
	RefreshFailureTransient    RefreshFailureKind = "TRANSIENT"
)

// RefreshError represents a classified OAuth refresh failure.
//
// Message is shown to administrators: "English / 中文", then ": <detail>" for upstream
// detail. API clients get ClientMessage.
type RefreshError struct {
	Kind       RefreshFailureKind
	AccountID  int64
	StatusCode int
	OAuthCode  string
	Message    string
}

func (e *RefreshError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("codex refresh (%s): %s", e.Kind, e.Message)
}

// ClientMessage is Error without the Chinese half of Message and what follows it.
func (e *RefreshError) ClientMessage() string {
	if e == nil {
		return ""
	}
	english := *e
	if han := strings.IndexFunc(e.Message, func(r rune) bool { return unicode.Is(unicode.Han, r) }); han >= 0 {
		if sep := strings.LastIndex(e.Message[:han], " / "); sep > 0 {
			english.Message = e.Message[:sep]
		}
	}
	return english.Error()
}

// IsAuthRejected reports whether err is a permanent AUTH_REJECTED refresh failure.
func IsAuthRejected(err error) bool {
	var re *RefreshError
	return errors.As(err, &re) && re.Kind == RefreshFailureAuthRejected
}

// IsTransientRefreshError reports whether err is a transient refresh failure.
func IsTransientRefreshError(err error) bool {
	var re *RefreshError
	return errors.As(err, &re) && re.Kind == RefreshFailureTransient
}

// OAuthFlowError represents a structured OAuth or Device Code flow error with HTTP status and code.
// Message is shown to administrators: "English / 中文", then ": <detail>" for upstream detail.
type OAuthFlowError struct {
	StatusCode int
	Code       string
	Message    string
}

func (e *OAuthFlowError) Error() string {
	if e == nil {
		return ""
	}
	return e.Code + ": " + e.Message
}

// RelayMeta supplies per-request context passed from sup2api or downstream callers.
type RelayMeta struct {
	RequestID          string
	APIKeyID           int64
	UserID             int64
	ClientProtocol     string
	Endpoint           string
	SessionFingerprint string
	UpstreamModel      string
	Stream             bool
	IsProbe            bool
	IsolateProbeSlot   bool
}

// UpstreamHTTPResult holds a streaming (or refusal-buffered) upstream HTTP response.
type UpstreamHTTPResult struct {
	StatusCode    int
	Proto         string
	Headers       http.Header
	Body          io.ReadCloser
	BodyBytes     []byte
	UpstreamModel string
}

// Close closes the underlying response body if non-nil.
func (r *UpstreamHTTPResult) Close() error {
	if r == nil || r.Body == nil {
		return nil
	}
	return r.Body.Close()
}

// UpstreamWSSession wraps an upgraded upstream Responses WebSocket session.
type UpstreamWSSession struct {
	Conn               *websocket.Conn
	HandshakeHeaders   http.Header
	HandshakeTurnState string
	HandshakeLineage   *WSHandshakeLineage
	ShapedInitialFrame []byte
	UpstreamModel      string
	engine             *Engine
	accountID          int64
}

// ReadFrame reads the next message from upstream and passively observes codex.rate_limits frames.
func (s *UpstreamWSSession) ReadFrame(ctx context.Context) (websocket.MessageType, []byte, error) {
	if s == nil || s.Conn == nil {
		return 0, nil, errors.New("nil upstream websocket session")
	}
	typ, data, err := s.Conn.Read(ctx)
	if err == nil && typ == websocket.MessageText && s.engine != nil && s.accountID > 0 {
		s.engine.ObserveWSServerFrame(s.accountID, data)
	}
	return typ, data, err
}

// WriteTextFrame writes a shaped JSON text frame to the upstream WebSocket.
func (s *UpstreamWSSession) WriteTextFrame(ctx context.Context, payload []byte) error {
	if s == nil || s.Conn == nil {
		return errors.New("nil upstream websocket session")
	}
	return s.Conn.Write(ctx, websocket.MessageText, payload)
}

// ObserveServerFrame passively inspects an upstream WS JSON text frame for codex.rate_limits.
func (s *UpstreamWSSession) ObserveServerFrame(frameJSON []byte) {
	if s != nil && s.engine != nil && s.accountID > 0 {
		s.engine.ObserveWSServerFrame(s.accountID, frameJSON)
	}
}

// AccountID returns the resolved account ID bound to this upstream WebSocket session.
func (s *UpstreamWSSession) AccountID() int64 {
	if s == nil {
		return 0
	}
	return s.accountID
}

// Close closes the upstream WebSocket connection cleanly.
func (s *UpstreamWSSession) Close(code websocket.StatusCode, reason string) error {
	if s == nil || s.Conn == nil {
		return nil
	}
	return s.Conn.Close(code, reason)
}

// CloseNow drops the upstream WebSocket connection without a close handshake.
func (s *UpstreamWSSession) CloseNow() error {
	if s == nil || s.Conn == nil {
		return nil
	}
	return s.Conn.CloseNow()
}

// OAuthStartInput configures StartCodexOAuth or StartDeviceOAuth.
type OAuthStartInput struct {
	ProxyURL            string `json:"proxy_url,omitempty"`
	ClearProxy          bool   `json:"clear_proxy,omitempty"`
	AccountID           int64  `json:"account_id,omitempty"`
	AccountAPIKey       string `json:"account_api_key,omitempty"`
	InstallationID      string `json:"installation_id,omitempty"`
	UserAgent           string `json:"user_agent,omitempty"`
	Originator          string `json:"originator,omitempty"`
	PinUserAgentVersion bool   `json:"pin_user_agent_version,omitempty"`
}

// CodexOAuthStartResult answers StartCodexOAuth.
type CodexOAuthStartResult struct {
	SessionID    string `json:"session_id"`
	AuthorizeURL string `json:"authorize_url"`
}

// CodexOAuthExchangeInput configures ExchangeCodexOAuth.
type CodexOAuthExchangeInput struct {
	SessionID           string `json:"session_id"`
	CallbackURL         string `json:"callback_url"`
	ProxyURL            string `json:"proxy_url,omitempty"`
	ClearProxy          bool   `json:"clear_proxy,omitempty"`
	AccountID           int64  `json:"account_id,omitempty"`
	AccountAPIKey       string `json:"account_api_key,omitempty"`
	InstallationID      string `json:"installation_id,omitempty"`
	UserAgent           string `json:"user_agent,omitempty"`
	Originator          string `json:"originator,omitempty"`
	PinUserAgentVersion bool   `json:"pin_user_agent_version,omitempty"`
}

// AuthorizedAccountPayload contains the redeemed credentials and parsed JWT claims of an authorized GPT account.
type AuthorizedAccountPayload struct {
	AuthType                string             `json:"auth_type"`
	AccountID               int64              `json:"account_id,omitempty"`
	AccountAPIKey           string             `json:"account_api_key,omitempty"`
	ProxyURL                string             `json:"proxy_url,omitempty"`
	ClearProxy              bool               `json:"clear_proxy,omitempty"`
	Email                   string             `json:"email"`
	ChatGPTAccountID        string             `json:"chatgpt_account_id"`
	PlanType                string             `json:"plan_type"`
	SubscriptionActiveUntil string             `json:"subscription_active_until,omitempty"`
	SubscriptionVerifiedAt  int64              `json:"subscription_verified_at,omitempty"`
	InstallationID          string             `json:"installation_id"`
	Originator              string             `json:"originator,omitempty"`
	UserAgent               string             `json:"user_agent,omitempty"`
	PinUserAgentVersion     bool               `json:"pin_user_agent_version,omitempty"`
	TokenExpiresAt          int64              `json:"token_expires_at,omitempty"`
	Credentials             AccountCredentials `json:"credentials"`
}

// DeviceOAuthStartResult answers StartDeviceOAuth.
type DeviceOAuthStartResult struct {
	SessionID       string `json:"session_id"`
	VerificationURL string `json:"verification_url"`
	UserCode        string `json:"user_code"`
	Interval        int    `json:"interval"`
	ExpiresIn       int    `json:"expires_in"`
}

// DeviceOAuthPollInput configures PollDeviceOAuth.
type DeviceOAuthPollInput struct {
	SessionID           string `json:"session_id"`
	ProxyURL            string `json:"proxy_url,omitempty"`
	ClearProxy          bool   `json:"clear_proxy,omitempty"`
	AccountID           int64  `json:"account_id,omitempty"`
	AccountAPIKey       string `json:"account_api_key,omitempty"`
	InstallationID      string `json:"installation_id,omitempty"`
	UserAgent           string `json:"user_agent,omitempty"`
	Originator          string `json:"originator,omitempty"`
	PinUserAgentVersion bool   `json:"pin_user_agent_version,omitempty"`
}

// DeviceOAuthPollResult answers PollDeviceOAuth.
type DeviceOAuthPollResult struct {
	Status   string                    `json:"status"`
	Account  *AuthorizedAccountPayload `json:"account,omitempty"`
	Message  string                    `json:"message,omitempty"`
	Interval int                       `json:"interval,omitempty"`
}

// UsageWindowSnapshot summarizes one parsed ChatGPT quota window ("5h" or "7d").
type UsageWindowSnapshot struct {
	Key                string  `json:"key"`
	Utilization        float64 `json:"utilization"`
	UtilizationUnknown bool    `json:"utilization_unknown,omitempty"`
	ResetsAtUnix       int64   `json:"resets_at_unix,omitempty"`
}

// UsageQueryResult contains both the raw wham/usage HTTP response and parsed quota/credits snapshots.
type UsageQueryResult struct {
	StatusCode            int                   `json:"status_code"`
	Headers               http.Header           `json:"-"`
	RawBody               json.RawMessage       `json:"raw_body,omitempty"`
	PlanType              string                `json:"plan_type,omitempty"`
	Windows               []UsageWindowSnapshot `json:"windows,omitempty"`
	Quota5hPercent        *float64              `json:"quota_5h_percent,omitempty"`
	Quota5hResetAt        *int64                `json:"quota_5h_reset_at,omitempty"`
	Quota7dPercent        *float64              `json:"quota_7d_percent,omitempty"`
	Quota7dResetAt        *int64                `json:"quota_7d_reset_at,omitempty"`
	ResetCreditsAvailable *int                  `json:"reset_credits_available,omitempty"`
	Credits               *CreditsSnapshot      `json:"credits,omitempty"`
	Recovered             bool                  `json:"recovered,omitempty"`
	ErrorType             string                `json:"error_type,omitempty"`
	ErrorMessage          string                `json:"error_message,omitempty"`
	ProxyHTML403          bool                  `json:"-"` // the answer was the HTML 403 page of a proxy, not of OpenAI
}

// ResetCreditsListResult answers ListResetCredits.
type ResetCreditsListResult struct {
	AvailableCount int             `json:"available_count"`
	Credits        []ResetCredit   `json:"credits"`
	RawBody        json.RawMessage `json:"raw_body,omitempty"`
}

// ResetCreditConsumeResult answers ConsumeResetCredit.
type ResetCreditConsumeResult struct {
	Outcome        string            `json:"outcome"`
	WindowsReset   int               `json:"windows_reset"`
	UsageRefreshed bool              `json:"usage_refreshed"`
	UsageError     string            `json:"usage_error,omitempty"`
	Usage          *UsageQueryResult `json:"usage,omitempty"`
}

// TestAccountOptions configures TestAccountWithOptions.
type TestAccountOptions struct {
	Model     string `json:"model"`
	Prompt    string `json:"prompt"`
	Transport string `json:"transport"` // "auto" (default) | "ws" | "http"
}

// TestAccountResult answers TestAccount and TestAccountWithOptions.
type TestAccountResult struct {
	OK              bool        `json:"ok"`
	StatusCode      int         `json:"status_code"`
	Transport       string      `json:"transport"` // "ws" | "http" | "images_http"
	Model           string      `json:"model"`
	ResponseModel   string      `json:"response_model,omitempty"`
	LatencyMs       int64       `json:"latency_ms"`
	OutputText      string      `json:"output_text,omitempty"`
	InputTokens     int64       `json:"input_tokens,omitempty"`
	OutputTokens    int64       `json:"output_tokens,omitempty"`
	ReasoningTokens int64       `json:"reasoning_tokens,omitempty"`
	ErrorCode       string      `json:"error_code,omitempty"`
	ErrorMessage    string      `json:"error_message,omitempty"`
	ResponseHeaders http.Header `json:"-"`
	ErrorBody       []byte      `json:"-"`
}

// AccountLiveTelemetryStatus reports live background telemetry and session slot occupancy for UI display.
type AccountLiveTelemetryStatus struct {
	TelemetryActive bool `json:"telemetry_active"`
	ActiveSessions  int  `json:"active_sessions"`
}

// ErrAccountNotFound is returned by AccountBackend.GetAccount when an account ID does not exist.
var ErrAccountNotFound = errors.New("engine: account not found")
