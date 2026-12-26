package account

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

var testNow = time.Unix(1_800_000_000, 0).UTC()

var testManifest = func() []byte {
	b, err := os.ReadFile("../../manifest.json")
	if err != nil {
		panic(err)
	}
	return b
}()

func fakeJWT(claims map[string]any) string {
	b, _ := json.Marshal(claims)
	enc := base64.RawURLEncoding
	return enc.EncodeToString([]byte(`{"alg":"none"}`)) + "." + enc.EncodeToString(b) + ".sig"
}

func makeIDToken(email, accountID, plan string, fedramp bool) string {
	return fakeJWT(map[string]any{
		"email": email,
		openAIAuthClaim: map[string]any{
			"chatgpt_account_id":         accountID,
			"chatgpt_plan_type":          plan,
			"chatgpt_account_is_fedramp": fedramp,
		},
	})
}

func testAccount(typ, creds string) *pluginv1.Account {
	return &pluginv1.Account{Id: 7, Platform: "openai", Type: typ, CredentialsJson: creds}
}

func mustJSON(t *testing.T, raw []byte, v any) {
	t.Helper()
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatalf("unmarshal %s: %v", raw, err)
	}
}

func mustData(t *testing.T, raw []byte, v any) {
	t.Helper()
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	mustJSON(t, raw, &env)
	if len(env.Data) == 0 {
		t.Fatalf("no data in %s", raw)
	}
	mustJSON(t, env.Data, v)
}

func TestUnifiedCredentialsAndValidation(t *testing.T) {
	idt := makeIDToken("user@example.com", "acct-123", "hc", true)
	resp := ValidateCredentials(&pluginv1.ValidateCredentialsRequest{
		AccountType: TypeOAuth,
		CredentialsJson: `{
			"access_token": "  at-123  ",
			"refresh_token": " rt-456 ",
			"id_token": "` + idt + `",
			"expires_at": "1800003600",
			"pin_user_agent_version": true
		}`,
	})
	if len(resp.GetErrors()) != 0 {
		t.Fatalf("unexpected validation errors: %v", resp.GetErrors())
	}
	c, err := ParseCredentials(resp.GetNormalizedCredentialsJson())
	if err != nil {
		t.Fatalf("ParseCredentials: %v", err)
	}
	if c.AccessToken != "at-123" || c.RefreshToken != "rt-456" || c.ExpiresAt != 1800003600 {
		t.Fatalf("unexpected parsed tokens/expiry: %+v", c)
	}
	if c.Email != "user@example.com" || c.ChatGPTAccountID != "acct-123" || c.PlanType != "enterprise" {
		t.Fatalf("identity not filled/normalized from id_token: %+v", c)
	}
	if !codexprim.IsUUIDv4(c.InstallationID) || !c.PinUserAgentVersion {
		t.Fatalf("expected UUIDv4 installation_id and PinUserAgentVersion=true: %+v", c)
	}
	if got := c.EffectiveInstallationID(99); got != c.InstallationID {
		t.Fatalf("EffectiveInstallationID = %q, want %q", got, c.InstallationID)
	}
	if got := (Credentials{}).EffectiveInstallationID(99); got != codexprim.AccountInstallationID(99) {
		t.Fatalf("fallback EffectiveInstallationID = %q, want %q", got, codexprim.AccountInstallationID(99))
	}

	// Masked id_token does not overwrite or wipe identity.
	respMasked := ValidateCredentials(&pluginv1.ValidateCredentialsRequest{
		AccountType:     TypeDevice,
		CredentialsJson: `{"access_token":"at","id_token":"******","installation_id":"489dac31-1e60-4600-a1fa-60a6bfea118e"}`,
	})
	if len(respMasked.GetErrors()) != 0 || respMasked.GetNormalizedCredentialsJson() != "" {
		t.Fatalf("unexpected change on already-clean masked creds: %+v", respMasked)
	}

	// Valid explicit macOS, Windows, and Linux User-Agents are accepted cleanly.
	for _, validUA := range []string{
		`{"access_token":"at","installation_id":"489dac31-1e60-4600-a1fa-60a6bfea118e","user_agent":"Codex Desktop/0.179.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)","originator":"Codex Desktop"}`,
		`{"access_token":"at","installation_id":"489dac31-1e60-4600-a1fa-60a6bfea118e","user_agent":"codex-tui/0.179.0 (Windows 10.0.26100; x86_64) WindowsTerminal (codex-tui; 0.179.0)","originator":"codex-tui"}`,
		`{"access_token":"at","installation_id":"489dac31-1e60-4600-a1fa-60a6bfea118e","user_agent":"codex-tui/0.179.0 (Fedora 41.0.0; x86_64) kitty (codex-tui; 0.179.0)","originator":"codex-tui"}`,
	} {
		respValid := ValidateCredentials(&pluginv1.ValidateCredentialsRequest{
			AccountType:     TypeOAuth,
			CredentialsJson: validUA,
		})
		if len(respValid.GetErrors()) != 0 {
			t.Fatalf("expected valid User-Agent %s to pass, got %v", validUA, respValid.GetErrors())
		}
	}

	// Rejection cases.
	for _, tc := range []struct {
		typ   string
		raw   string
		field string
		code  string
	}{
		{"bad_type", `{"access_token":"x"}`, "account_type", "unsupported"},
		{TypeOAuth, `[]`, "access_token", "invalid"},
		{TypeOAuth, `{}`, "access_token", "required"},
		{TypeOAuth, `{"access_token":123}`, "access_token", "pattern"},
		{TypeOAuth, `{"access_token":"x","installation_id":"not-a-uuid"}`, "installation_id", "pattern"},
		{TypeOAuth, `{"access_token":"x","user_agent":"bad\nua"}`, "user_agent", "pattern"},
		{TypeOAuth, `{"access_token":"x","pin_user_agent_version":"yes"}`, "pin_user_agent_version", "pattern"},
		{TypeOAuth, `{"access_token":"x","expires_at":-5}`, "expires_at", "pattern"},
	} {
		r := ValidateCredentials(&pluginv1.ValidateCredentialsRequest{AccountType: tc.typ, CredentialsJson: tc.raw})
		if len(r.GetErrors()) == 0 || r.GetErrors()[0].GetField() != tc.field || r.GetErrors()[0].GetCode() != tc.code {
			t.Fatalf("case %s %s: got errors=%v, want field=%q code=%q", tc.typ, tc.raw, r.GetErrors(), tc.field, tc.code)
		}
	}

	// AccountCredentials checks type and non-empty access_token.
	if _, err := AccountCredentials(testAccount("unknown", `{"access_token":"x"}`)); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("expected FailedPrecondition for unknown type, got %v", err)
	}
	if _, err := AccountCredentials(testAccount(TypeOAuth, `{`)); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("expected InvalidArgument for malformed JSON, got %v", err)
	}
	if _, err := AccountCredentials(testAccount(TypeOAuth, `{}`)); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("expected FailedPrecondition for missing access_token, got %v", err)
	}
}

func TestParseJWTIdentityAndRedactSecrets(t *testing.T) {
	idt := fakeJWT(map[string]any{
		openAIProfileClaim: map[string]any{"email": "profile@example.com"},
		openAIAuthClaim: map[string]any{
			"chatgpt_plan_type":          "education",
			"chatgpt_account_is_fedramp": true,
		},
	})
	at := fakeJWT(map[string]any{
		"email": "fallback@example.com",
		"exp":   1800099999,
		openAIAuthClaim: map[string]any{
			"chatgpt_account_id":         "acct-from-at",
			"chatgpt_plan_type":          "plus",
			"chatgpt_account_is_fedramp": false,
		},
	})
	parsed := ParseJWTIdentity(idt, at)
	if parsed.Email != "profile@example.com" || parsed.AccountID != "acct-from-at" ||
		parsed.PlanType != "edu" || !parsed.FedRAMP || parsed.ExpiresAt != 1800099999 {
		t.Fatalf("ParseJWTIdentity mismatch: %+v", parsed)
	}
	if !IsFedRAMP(idt) || IsFedRAMP(at) {
		t.Fatalf("IsFedRAMP mismatch")
	}
	// FedRAMP strictly comes from id_token, not access_token.
	fedAT := fakeJWT(map[string]any{openAIAuthClaim: map[string]any{"chatgpt_account_is_fedramp": true}})
	if ParseJWTIdentity("", fedAT).FedRAMP {
		t.Fatalf("FedRAMP must not be inferred from access_token alone")
	}

	secret := "rt_secret+value/123"
	rawMsg := "failed with token=" + secret + " and escaped=rt_secret%2Bvalue%2F123"
	redacted := RedactSecrets(rawMsg, secret, "abc")
	if strings.Contains(redacted, "rt_secret") || !strings.Contains(redacted, "[redacted]") {
		t.Fatalf("RedactSecrets leaked secret: %q", redacted)
	}
}

func TestFreezeUnfreezeAndDefaultAgent(t *testing.T) {
	frozen, changed := FreezeAgent(42, map[string]any{"access_token": "at"}, persona.DefaultUserAgent)
	if len(changed) != 2 || frozen["user_agent"] != persona.DefaultUserAgent ||
		frozen[FrozenUserAgentField] != persona.DefaultUserAgent ||
		frozen["installation_id"] != codexprim.AccountInstallationID(42) {
		t.Fatalf("FreezeAgent mismatch: frozen=%v changed=%v", frozen, changed)
	}
	// Second freeze is a no-op.
	if _, changed2 := FreezeAgent(42, frozen, "other-ua"); len(changed2) != 0 {
		t.Fatalf("expected idempotent second FreezeAgent, got changed=%v", changed2)
	}
	unfrozen, uChanged := UnfreezeAgent(frozen)
	if len(uChanged) != 2 || unfrozen["user_agent"] != nil || unfrozen[FrozenUserAgentField] != nil ||
		unfrozen["installation_id"] != codexprim.AccountInstallationID(42) {
		t.Fatalf("UnfreezeAgent mismatch: unfrozen=%v changed=%v", unfrozen, uChanged)
	}

	svc := NewService(ServiceConfig{
		Settings: func() *persona.Settings {
			st := persona.DefaultSettings()
			st.UserAgent = "Codex Desktop/0.179.0 (Mac OS 15.3.0; arm64) Electron"
			return st
		},
	})
	httpResp, err := svc.HandleDefaultAgent(context.Background(), &pluginv1.HTTPRequest{})
	if err != nil || httpResp.GetStatus() != 200 {
		t.Fatalf("HandleDefaultAgent: status=%d err=%v", httpResp.GetStatus(), err)
	}
	var da DefaultAgent
	mustData(t, httpResp.GetBody(), &da)
	if da.UserAgent != "Codex Desktop/0.179.0 (Mac OS 15.3.0; arm64) Electron" {
		t.Fatalf("DefaultAgent = %q", da.UserAgent)
	}
}
