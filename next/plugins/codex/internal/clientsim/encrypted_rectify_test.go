package clientsim

import (
	"context"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/account"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/wiredisguise"
)

// The internal rectify header is sent only on HTTP Responses requests, with the
// setting on and the bridge active, and never takes a client-supplied value.
func TestEncryptedRectifyHeader(t *testing.T) {
	forged := map[string]string{"X-Sub2api-Codex-Rectify-Encrypted": "client", wiredisguise.RectifyEncryptedHeader: "client"}
	for _, tc := range []struct {
		name                string
		enabled, bridge, ws bool
		inbound             map[string]string
		want                string
	}{
		{name: "http on", enabled: true, bridge: true, want: "1"},
		{name: "http on, forged", enabled: true, bridge: true, inbound: forged, want: "1"},
		{name: "setting off", bridge: true},
		{name: "setting off, forged", bridge: true, inbound: forged},
		{name: "no bridge", enabled: true},
		{name: "no bridge, forged", enabled: true, inbound: forged},
		{name: "websocket", enabled: true, bridge: true, ws: true},
		{name: "websocket, forged", enabled: true, bridge: true, ws: true, inbound: forged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			settings := persona.DefaultSettings()
			settings.EncryptedRectifyEnabled = tc.enabled
			sim := New(Config{
				Settings:     func() *persona.Settings { return settings },
				BridgeActive: func() bool { return tc.bridge },
			})
			u, err := sim.SimulateUpstream(context.Background(), UpstreamInput{
				Credentials:    account.Credentials{AccessToken: "at"},
				AccountID:      42,
				EmulateClient:  true,
				WebSocket:      tc.ws,
				InboundHeaders: tc.inbound,
				RawBody:        []byte(`{"model":"gpt-6-sol","input":"hello"}`),
			})
			if err != nil {
				t.Fatal(err)
			}
			built, err := u.Build()
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for k, v := range built.GetHeaders() {
				if strings.EqualFold(k, wiredisguise.RectifyEncryptedHeader) {
					got = append(got, v)
				}
			}
			if tc.want == "" && len(got) != 0 || tc.want != "" && (len(got) != 1 || got[0] != tc.want) {
				t.Errorf("%s = %q, want %q", wiredisguise.RectifyEncryptedHeader, got, tc.want)
			}
		})
	}
}
