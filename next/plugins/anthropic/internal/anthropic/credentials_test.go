package anthropic

import (
	"context"
	"testing"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/apikey/apikeytest"
)

// TestCredentialsRefused: the account form's rules (api_key a non-empty
// string; an optional base_url, an http(s) URL without whitespace, query or
// fragment, saved as written; an optional boolean count_tokens; no other key)
// hold in ValidateCredentials, which is final: the core checks nothing else.
func TestCredentialsRefused(t *testing.T) {
	p := New()
	form := apikeytest.Form{AccountType: "apikey", Key: "sk-ant-api03-abcdef", BaseURL: "https://x.example.com"}
	apikeytest.Run(t, p.ValidateCredentials, form.Cases())

	ctx := context.Background()
	for _, setting := range []string{`{"count_tokens":true}`, `{"count_tokens":false}`} {
		resp, err := p.ValidateCredentials(ctx, &pluginv1.ValidateCredentialsRequest{
			AccountType:     "apikey",
			CredentialsJson: `{"api_key":"sk-ant-api03-abcdef"}`,
			SettingsJson:    setting,
		})
		if err != nil || len(resp.GetErrors()) != 0 || resp.GetNormalizedSettingsJson() != setting {
			t.Fatalf("ValidateCredentials(%s) = %+v, %v", setting, resp, err)
		}
	}
	for _, bad := range []string{`{"count_tokens":"false"}`, `{"count_tokens":0}`} {
		resp, err := p.ValidateCredentials(ctx, &pluginv1.ValidateCredentialsRequest{
			AccountType:     "apikey",
			CredentialsJson: `{"api_key":"sk-ant-api03-abcdef"}`,
			SettingsJson:    bad,
		})
		if err != nil || len(resp.GetErrors()) != 1 || resp.GetErrors()[0].GetField() != "count_tokens" {
			t.Fatalf("ValidateCredentials(%s) = %+v, %v, want count_tokens error", bad, resp, err)
		}
	}
}
