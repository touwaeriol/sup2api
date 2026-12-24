package check

import (
	"slices"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
)

// protocolSwitches validates accountTypes[].platforms[].protocolSwitches
// (CONTRACTS §176): each key is the protocol of an endpoint of the platform
// the account type serves, each value one of the type's settingsFields. Only
// a token counting protocol may have a switch: an account's protocol binding
// already opens and closes every other one, and a protocol closed in two
// places would leave the console showing one of them. Offline packaging that
// cannot resolve an external platform only checks that the protocol belongs
// to it; the install check resolves it.
func (v *validator) protocolSwitches(field string, ap manifest.AccountPlatform, own *manifest.Platform, settings []string) {
	if len(ap.ProtocolSwitches) == 0 {
		return
	}
	field += ".protocolSwitches"
	p := v.referencedPlatform(ap.Platform, own)
	if p == nil && !v.opt.Tooling {
		v.add(field, "unknown_platform", "platform %q must be installed to validate protocolSwitches", ap.Platform)
		return
	}
	for _, proto := range sortedKeys(ap.ProtocolSwitches) {
		f, name := field+"."+proto, ap.ProtocolSwitches[proto]
		switch {
		case p != nil && !slices.ContainsFunc(p.Endpoints, func(e manifest.Endpoint) bool { return e.Protocol == proto && ap.SupportsEndpoint(e.ID) }),
			p == nil && !strings.HasPrefix(proto, ap.Platform+"."):
			v.add(f, "unknown_protocol", "protocol %q is not served by an endpoint of platform %q this account type supports", proto, ap.Platform)
		case !countTokensProtocol(proto):
			v.add(f, "not_switchable", "protocol %q is opened and closed by the account's protocol binding; only a token counting protocol may have a switch", proto)
		case !slices.Contains(settings, name):
			v.add(f, "unknown_field", "field %q is not in settingsFields of the account type", name)
		}
	}
}
