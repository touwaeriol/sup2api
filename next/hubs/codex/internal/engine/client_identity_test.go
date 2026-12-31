package engine

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	subhubtest "github.com/Sub2API-Devs/sup2api/next/subhub/bridge/bridgetest"
)

func startLoginEngine(t *testing.T, settings string) (*Engine, *scriptedBridge, *MemoryAccountBackend) {
	t.Helper()
	mem := NewMemoryAccountBackend()
	eng, script := startGuardEngine(t, settings, mem)
	token := makeTestJWT("new@example.com", "org-new", "plus", "", time.Now().Unix(), time.Now().Add(time.Hour).Unix())
	script.answer = func(w http.ResponseWriter, call subhubtest.Call) {
		answer := map[string]any{"access_token": token, "refresh_token": "rt", "id_token": token, "expires_in": 3600}
		switch {
		case strings.HasSuffix(call.URL, "/deviceauth/usercode"):
			answer = map[string]any{"device_auth_id": "dev", "user_code": "ABCD", "interval": 1}
		case strings.HasSuffix(call.URL, "/deviceauth/token"):
			answer = map[string]any{"authorization_code": "code", "code_verifier": "verifier"}
		}
		raw, _ := json.Marshal(answer)
		respond(200, nil, string(raw))(w, call)
	}
	return eng, script, mem
}

// pkceLogin runs a whole login and returns the authorize originator, the token call and the account.
func pkceLogin(t *testing.T, eng *Engine, script *scriptedBridge, start OAuthStartInput, finish CodexOAuthExchangeInput) (string, subhubtest.Call, *AuthorizedAccountPayload) {
	t.Helper()
	started, err := eng.StartCodexOAuth(context.Background(), start)
	if err != nil {
		t.Fatal(err)
	}
	authorize, err := url.Parse(started.AuthorizeURL)
	if err != nil {
		t.Fatal(err)
	}
	finish.SessionID = started.SessionID
	finish.CallbackURL = "http://localhost:1455/auth/callback?code=c&state=" + authorize.Query().Get("state")
	payload, err := eng.ExchangeCodexOAuth(context.Background(), finish)
	if err != nil {
		t.Fatal(err)
	}
	calls := script.take()
	if len(calls) != 1 {
		t.Fatalf("%d calls, want 1", len(calls))
	}
	return authorize.Query().Get("originator"), calls[0], payload
}

func checkLinuxAccount(t *testing.T, payload *AuthorizedAccountPayload) {
	t.Helper()
	orig, ua := persona.DefaultLinuxClientIdentity(payload.InstallationID)
	if !codexprim.IsUUIDv4(payload.InstallationID) || payload.Originator != orig || payload.UserAgent != ua || payload.PinUserAgentVersion {
		t.Fatalf("payload identity = %q %q pinned=%v installation=%q", payload.Originator, payload.UserAgent, payload.PinUserAgentVersion, payload.InstallationID)
	}
	if payload.Credentials.UserAgent != ua || payload.Credentials.Originator != orig || personaTLSProfile(ua, orig) != "native" {
		t.Fatalf("credentials = %+v", payload.Credentials)
	}
}

func TestNewPKCEAccountIsLinuxFromTheFirstRequest(t *testing.T) {
	eng, script, _ := startLoginEngine(t, `{"telemetry_enabled":false}`)
	originator, call, payload := pkceLogin(t, eng, script, OAuthStartInput{PinUserAgentVersion: true}, CodexOAuthExchangeInput{})
	checkLinuxAccount(t, payload)
	if originator != payload.Originator || call.Header(codexprim.InternalTLSProfileHeader) != "native" {
		t.Fatalf("authorize originator %q, token call headers %v", originator, call.Headers)
	}
	// The official client sends no User-Agent with the code exchange.
	if ua := call.Header("user-agent"); ua != "" {
		t.Fatalf("token call user agent = %q", ua)
	}

	const installation = "7d9f3f0e-52a5-4c0c-9a53-0f3f1f0a4b11"
	_, _, payload = pkceLogin(t, eng, script, OAuthStartInput{InstallationID: installation}, CodexOAuthExchangeInput{})
	checkLinuxAccount(t, payload)
	if payload.InstallationID != installation {
		t.Fatalf("installation id = %q", payload.InstallationID)
	}
}

func TestNewDeviceAccountIsLinuxFromTheFirstRequest(t *testing.T) {
	eng, script, _ := startLoginEngine(t, `{"telemetry_enabled":false}`)
	started, err := eng.StartDeviceOAuth(context.Background(), OAuthStartInput{})
	if err != nil {
		t.Fatal(err)
	}
	res, err := eng.PollDeviceOAuth(context.Background(), DeviceOAuthPollInput{SessionID: started.SessionID})
	if err != nil || res.Status != DevicePollDone {
		t.Fatalf("poll = %+v, %v", res, err)
	}
	checkLinuxAccount(t, res.Account)
	calls := script.take()
	if len(calls) != 3 {
		t.Fatalf("%d calls, want 3", len(calls))
	}
	for _, call := range calls {
		if call.Header(codexprim.InternalTLSProfileHeader) != "native" {
			t.Fatalf("%s: headers = %v", call.URL, call.Headers)
		}
	}
}

func TestLoginKeepsAnIdentityThatWasChosen(t *testing.T) {
	const windowsUA = "codex-tui/0.180.0 (Windows 10.0.26100; x86_64) WindowsTerminal (codex-tui; 0.180.0)"
	custom := OAuthStartInput{UserAgent: windowsUA, Originator: "codex-tui"}

	eng, script, mem := startLoginEngine(t, `{"telemetry_enabled":false}`)
	mem.Put(AccountRuntimeInfo{ID: 9, InstallationID: "0c4a4f2e-6c3e-4e0d-8d5b-2f9f6a1f7c22"})
	for name, tc := range map[string]struct {
		start      OAuthStartInput
		finish     CodexOAuthExchangeInput
		originator string // of the authorize URL
		ua         string // of the account
	}{
		"named at the start":    {custom, CodexOAuthExchangeInput{}, "codex-tui", windowsUA},
		"named at the end":      {OAuthStartInput{}, CodexOAuthExchangeInput{UserAgent: windowsUA}, "codex-tui", windowsUA},
		"existing account":      {OAuthStartInput{AccountID: 9}, CodexOAuthExchangeInput{}, DefaultOriginator, ""},
		"existing account key":  {OAuthStartInput{AccountAPIKey: "cxh_ak_x"}, CodexOAuthExchangeInput{}, DefaultOriginator, ""},
		"existing named at end": {OAuthStartInput{}, CodexOAuthExchangeInput{AccountID: 9}, "codex-tui", ""},
	} {
		originator, _, payload := pkceLogin(t, eng, script, tc.start, tc.finish)
		if originator != tc.originator || payload.UserAgent != tc.ua || (tc.ua == "" && payload.Originator != "") {
			t.Errorf("%s: authorize %q, account %q %q", name, originator, payload.Originator, payload.UserAgent)
		}
		if payload.AccountID == 9 && payload.InstallationID != "0c4a4f2e-6c3e-4e0d-8d5b-2f9f6a1f7c22" {
			t.Errorf("%s: installation id changed to %q", name, payload.InstallationID)
		}
	}

	settings, _ := json.Marshal(map[string]any{"user_agent": windowsUA, "telemetry_enabled": false})
	eng, script, _ = startLoginEngine(t, string(settings))
	if _, _, payload := pkceLogin(t, eng, script, OAuthStartInput{}, CodexOAuthExchangeInput{}); payload.UserAgent != "" || payload.Originator != "" {
		t.Errorf("with a hub-wide identity the account got %q %q", payload.Originator, payload.UserAgent)
	}
}

func TestExistingAccountWithoutIdentityDoesNotJump(t *testing.T) {
	acc := expiringAccount(4, "")
	acc.Credentials.ExpiresAt = time.Now().Add(24 * time.Hour).Unix()
	mem := NewMemoryAccountBackend()
	mem.Put(acc)
	eng, script := startGuardEngine(t, `{"telemetry_enabled":false}`, mem)
	if _, err := eng.QueryUsage(context.Background(), acc); err != nil {
		t.Fatal(err)
	}
	_, wantUA := persona.DefaultLinuxClientIdentity(acc.ResolvedCredentials().InstallationID)
	calls := script.take()
	if len(calls) != 1 || calls[0].Header("user-agent") != wantUA || calls[0].Header(codexprim.InternalTLSProfileHeader) == "rustls" {
		t.Fatalf("calls = %+v, want UA=%q native TLS", calls, wantUA)
	}
	if _, err := eng.QueryUsage(context.Background(), acc); err != nil {
		t.Fatal(err)
	}
	calls2 := script.take()
	if len(calls2) != 1 || calls2[0].Header("user-agent") != wantUA {
		t.Fatalf("second call jumped UA: %+v, want %q", calls2, wantUA)
	}

	macAcc := expiringAccount(5, "")
	macAcc.Credentials.ExpiresAt = time.Now().Add(24 * time.Hour).Unix()
	macAcc.Originator = persona.DesktopOriginator
	macAcc.UserAgent = persona.FormatDesktopUserAgent("Mac OS 15.7.1", "arm64", "unknown")
	mem.Put(macAcc)
	if _, err := eng.QueryUsage(context.Background(), macAcc); err != nil {
		t.Fatal(err)
	}
	macCalls := script.take()
	if len(macCalls) != 1 || macCalls[0].Header("user-agent") != macAcc.UserAgent || macCalls[0].Header(codexprim.InternalTLSProfileHeader) == "native" {
		t.Fatalf("explicit MacOS Desktop account calls = %+v", macCalls)
	}
}
