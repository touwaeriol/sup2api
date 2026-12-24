package check

import (
	"slices"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
)

func TestProtocolSwitches(t *testing.T) {
	const at = "accountTypes[0].platforms[0].protocolSwitches"
	acme := []PlatformOwner{{PluginID: "acme", ID: "acme", Endpoints: []manifest.Endpoint{
		{ID: "chat", Protocol: "acme.chat", Kind: manifest.EndpointKindProxy},
		{ID: "count", Protocol: "acme.count_tokens", Kind: manifest.EndpointKindProxy}}}}
	for _, tc := range []struct {
		name, platform string
		endpoints      []string
		switches       map[string]string
		tooling        bool
		errs           []string
	}{
		{name: "absent", platform: "anthropic"},
		{name: "a count of every endpoint", platform: "anthropic", switches: map[string]string{"anthropic.count_tokens": "counts"}},
		{name: "a count two endpoints speak", platform: "gemini", switches: map[string]string{"gemini.count_tokens": "counts"}},
		{name: "a count of the subset", platform: "anthropic", endpoints: []string{"messages", "count_tokens"}, switches: map[string]string{"anthropic.count_tokens": "counts"}},
		{name: "outside the subset", platform: "anthropic", endpoints: []string{"messages"}, switches: map[string]string{"anthropic.count_tokens": "counts"},
			errs: []string{at + ".anthropic.count_tokens unknown_protocol"}},
		{name: "another platform's", platform: "anthropic", switches: map[string]string{"gemini.count_tokens": "counts"},
			errs: []string{at + ".gemini.count_tokens unknown_protocol"}},
		{name: "a generation protocol", platform: "anthropic", switches: map[string]string{"anthropic.messages": "counts"},
			errs: []string{at + ".anthropic.messages not_switchable"}},
		{name: "a field that is no setting", platform: "anthropic", switches: map[string]string{"anthropic.count_tokens": "api_key"},
			errs: []string{at + ".anthropic.count_tokens unknown_field"}},
		{name: "an installed plugin's platform", platform: "acme", switches: map[string]string{"acme.count_tokens": "counts"}},
		{name: "an unknown platform", platform: "missing", switches: map[string]string{"missing.count_tokens": "counts"}, errs: []string{at + " unknown_platform"}},
		{name: "an unknown platform offline", platform: "missing", switches: map[string]string{"missing.count_tokens": "counts"}, tooling: true},
		{name: "a foreign protocol offline", platform: "missing", switches: map[string]string{"acme.count_tokens": "counts"}, tooling: true,
			errs: []string{at + ".acme.count_tokens unknown_protocol"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := codexLike(func(_ *manifest.Manifest, at *manifest.AccountType, ap *manifest.AccountPlatform) {
				at.SettingsFields = []string{"counts"}
				ap.Platform, ap.Endpoints, ap.ProtocolSwitches = tc.platform, tc.endpoints, tc.switches
			})
			errs, _ := problems(m, ValidateOptions{Tooling: tc.tooling, HostVersion: "0.1.0", OtherPlatforms: acme})
			errs = slices.DeleteFunc(errs, func(e string) bool { return !strings.HasPrefix(e, at) })
			if !slices.Equal(errs, tc.errs) {
				t.Fatalf("errors = %v, want %v", errs, tc.errs)
			}
		})
	}
}
