package gateway

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
)

// shippedType is the one account type of a first-party plugin, read from
// the manifest it ships.
func shippedType(t *testing.T, plugin string) manifest.AccountType {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("../../../plugins", plugin, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m manifest.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if len(m.AccountTypes) != 1 {
		t.Fatalf("%s declares %d account types", plugin, len(m.AccountTypes))
	}
	return m.AccountTypes[0]
}

// The count_tokens setting of each first-party plugin that relays Anthropic
// counts, as its shipped manifest declares it (protocolSwitches, CONTRACTS
// §176): turned off, the account is skipped for the native count, a group of
// only such accounts answers 404, messages are untouched, and a Gemini count
// stays off the Anthropic count upstream: estimated locally where it would
// convert, native where the type declares Gemini's.
func TestCountTokensSwitchOfShippedPlugins(t *testing.T) {
	const off, on = int64(31), int64(32)
	for _, tc := range []struct {
		plugin string
		// geminiCount is the upstream protocol of a Gemini count on an
		// account with the switch on, and off.
		geminiOn, geminiOff string
		// extra opens gemini.generate on a type that does not declare it.
		extra []string
	}{
		{"anthropic", countProtocol, upstreamLocal, []string{"gemini.generate"}},
		{"relay", countProtocol, upstreamLocal, []string{"gemini.generate"}},
		{"newapi", countProtocol, upstreamLocal, nil},
		{"sub2api", "gemini.count_tokens", "gemini.count_tokens", nil},
	} {
		t.Run(tc.plugin, func(t *testing.T) {
			at, api := shippedType(t, tc.plugin), newAPIUpstream(t)
			plat := apiPlatform(api)
			byProtocol := plat.route
			bt := core.AccountTypeBinding{Plugin: core.PluginInfo{Key: "shipped"}, Type: at}
			e := newEnv(t, func(e *env) {
				e.conv = convert.Default()
				plat.route = func(in *pluginv1.ExecuteRequest) string {
					switch in.GetMeta().GetProtocol() {
					case messagesProtocol:
						return e.up.srv.URL + "/v1/messages"
					case countProtocol:
						return e.up.srv.URL + "/v1/messages/count_tokens"
					}
					return byProtocol(in)
				}
				// A key no plugin has: only the declaration decides.
				e.addAccountType("shipped", at.ID, plat, at.Platforms...)
				e.accounts.groups[testGroup] = nil
				for id, settings := range map[int64]string{off: `{"count_tokens":false}`, on: `{"count_tokens":true}`} {
					e.accounts.addTyped(testGroup, id, 100-int(id), "k", "shipped", at.ID)
					e.accounts.setRules(id, core.NewProtocolRules(nil, tc.extra, nil).Close(bt.SwitchedOff([]byte(settings))...))
				}
			})
			served := func(r result, id int64, upstream string) {
				t.Helper()
				rec := e.record()
				if r.status != 200 || rec.AccountID == nil || *rec.AccountID != id || rec.UpstreamProtocol != upstream {
					t.Fatalf("%d %s: served by %v on %s, want %d on %s", r.status, r.body, rec.AccountID, rec.UpstreamProtocol, id, upstream)
				}
			}
			count := func() result { return e.do("/v1/messages/count_tokens", body(testModel, false), nil) }
			group := func(ids ...int64) { e.accounts.groups[testGroup] = ids }

			// The first in line has the switch off.
			group(off, on)
			served(e.messages(body(testModel, false)), off, messagesProtocol)
			served(count(), on, countProtocol)

			group(off)
			sent := len(e.up.keys())
			if r := count(); r.status != 404 || r.json().Get("error.message").String() != notServedMessage || len(e.up.keys()) != sent {
				t.Fatalf("every account off: %d %s, %d sent", r.status, r.body, len(e.up.keys())-sent)
			}
			if s := skipOf(e.record().Scheduling, off, core.SchedProtocolClosed); s == nil || s.Detail != countProtocol {
				t.Fatalf("skip = %+v", s)
			}
			served(e.messages(body(testModel, false)), off, messagesProtocol)

			sent = len(e.up.keys())
			served(geminiCount(e, geminiCountBody), off, tc.geminiOff)
			if len(e.up.keys()) != sent {
				t.Fatal("a Gemini count reached the Anthropic count upstream of an account with the switch off")
			}
			group(on)
			served(geminiCount(e, geminiCountBody), on, tc.geminiOn)
		})
	}
}

const countProtocol = "anthropic.count_tokens"

// Every shipped manifest with a protocol switch is covered above.
func TestShippedProtocolSwitches(t *testing.T) {
	files, err := filepath.Glob("../../../plugins/*/manifest.json")
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	var with []string
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), `"protocolSwitches"`) {
			with = append(with, filepath.Base(filepath.Dir(f)))
		}
	}
	if got := strings.Join(with, " "); got != "anthropic newapi relay sub2api" {
		t.Fatalf("plugins with protocolSwitches: %s", got)
	}
}
