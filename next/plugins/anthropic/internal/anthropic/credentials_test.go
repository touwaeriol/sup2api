package anthropic

import (
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/apikey/apikeytest"
)

// TestCredentialsRefused: the account form's rules (api_key a non-empty
// string; an optional base_url, an http(s) URL without whitespace, query or
// fragment, saved as written; an optional boolean count_tokens; no other key)
// hold in ValidateCredentials, which is final: the core checks nothing else.
func TestCredentialsRefused(t *testing.T) {
	p := New()
	form := apikeytest.Form{AccountType: "apikey", Key: "sk-ant-api03-abcdef", BaseURL: "https://x.example.com", Switches: []string{"count_tokens"}}
	apikeytest.Run(t, p.ValidateCredentials, form.Cases())
}
