package core

import (
	"encoding/json"
	"maps"
	"slices"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
)

// SwitchedOff lists the protocols an account of type b does not serve
// because its settings turn them off (manifest.AccountPlatform.
// ProtocolSwitches): those whose field is the JSON boolean false. An absent
// field, or any other value, leaves the protocol on.
func (b AccountTypeBinding) SwitchedOff(settings []byte) []string {
	if len(settings) == 0 || !slices.ContainsFunc(b.Type.Platforms, func(ap manifest.AccountPlatform) bool { return len(ap.ProtocolSwitches) > 0 }) {
		return nil
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(settings, &fields) != nil {
		return nil
	}
	var off []string
	for _, ap := range b.Type.Platforms {
		for _, protocol := range slices.Sorted(maps.Keys(ap.ProtocolSwitches)) {
			if string(fields[ap.ProtocolSwitches[protocol]]) == "false" && !slices.Contains(off, protocol) {
				off = append(off, protocol)
			}
		}
	}
	return off
}

// ProtocolSwitchFields lists the settings fields SwitchedOff reads, over
// the account types of g: a reader of many accounts selects only those.
func ProtocolSwitchFields(g Generation) []string {
	if g == nil {
		return nil
	}
	var out []string
	for _, b := range g.AccountTypes() {
		for _, ap := range b.Type.Platforms {
			for _, protocol := range slices.Sorted(maps.Keys(ap.ProtocolSwitches)) {
				if field := ap.ProtocolSwitches[protocol]; !slices.Contains(out, field) {
					out = append(out, field)
				}
			}
		}
	}
	return out
}
