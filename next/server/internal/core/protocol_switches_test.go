package core

import (
	"slices"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
)

func TestSwitchedOff(t *testing.T) {
	// Two platforms sharing a field, as an aggregator would declare them.
	b := AccountTypeBinding{Type: manifest.AccountType{Platforms: []manifest.AccountPlatform{
		{Platform: "openai"},
		{Platform: "anthropic", ProtocolSwitches: map[string]string{"anthropic.count_tokens": "counts"}},
		{Platform: "gemini", ProtocolSwitches: map[string]string{"gemini.count_tokens": "counts"}},
	}}}
	both := []string{"anthropic.count_tokens", "gemini.count_tokens"}
	for settings, want := range map[string][]string{
		"":                    nil,
		"{}":                  nil,
		"not json":            nil,
		`{"counts":false}`:    both,
		`{ "counts" : false}`: both,
		`{"counts":true}`:     nil,
		`{"counts":null}`:     nil,
		`{"counts":0}`:        nil,
		`{"counts":"false"}`:  nil,
		`{"Counts":false}`:    nil,
		`{"other":false}`:     nil,
	} {
		if got := b.SwitchedOff([]byte(settings)); !slices.Equal(got, want) {
			t.Errorf("SwitchedOff(%s) = %v, want %v", settings, got, want)
		}
	}
	if got := (AccountTypeBinding{}).SwitchedOff([]byte(`{"counts":false}`)); got != nil {
		t.Errorf("a type without switches = %v", got)
	}
	// Multiple entries in one platform map stay in deterministic key order.
	multi := AccountTypeBinding{Type: manifest.AccountType{Platforms: []manifest.AccountPlatform{
		{Platform: "acme", ProtocolSwitches: map[string]string{
			"acme.z_count_tokens": "z_field",
			"acme.a_count_tokens": "a_field",
		}},
	}}}
	for range 20 {
		if got := multi.SwitchedOff([]byte(`{"a_field":false,"z_field":false}`)); !slices.Equal(got, []string{"acme.a_count_tokens", "acme.z_count_tokens"}) {
			t.Fatalf("SwitchedOff multi-key order = %v", got)
		}
	}
}
