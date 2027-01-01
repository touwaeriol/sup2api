package httpapi_test

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/store"
)

const (
	zoneClientBlock = "<environment_context>\n  <cwd>/srv</cwd>\n  <current_date>2020-02-03</current_date>\n  <timezone>Europe/Berlin</timezone>\n</environment_context>"
	zoneInput       = `,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context>\n  <cwd>/srv</cwd>\n  <current_date>2020-02-03</current_date>\n  <timezone>Europe/Berlin</timezone>\n</environment_context>"}]}]`
	zoneOfficial    = `,"client_metadata":{"x-codex-turn-metadata":"{\"request_kind\":\"turn\"}"}`
)

// zoneBlock is what the upstream gets for zoneClientBlock.
func zoneBlock(date, zone string) string {
	return strings.NewReplacer("2020-02-03", date, "Europe/Berlin", zone).Replace(zoneClientBlock)
}

func setHubTimezone(t *testing.T, env *hubTestEnv, admin, tz string) {
	t.Helper()
	requestSettings(t, env, admin, http.MethodPut, map[string]any{"timezone": tz})
}

func setAccountTimezone(t *testing.T, env *hubTestEnv, id int64, tz string) {
	t.Helper()
	if _, err := env.st.UpdateAccountFields(context.Background(), id, store.AccountPatch{Timezone: &tz}); err != nil {
		t.Fatal(err)
	}
}

func TestAccountTimezoneOnTheWireHTTP(t *testing.T) {
	env := bootHubTestEnv(t)
	admin := loginTestAdmin(t, env)
	setHubTimezone(t, env, admin, "America/New_York")
	direct, directKey := importTestAccount(t, env, admin, map[string]any{"name": "direct"})
	// The upstream is its own proxy: it serves the absolute URLs that a proxy gets.
	proxied, proxiedKey := importTestAccount(t, env, admin, map[string]any{"name": "proxied", "proxy_url": env.upstream.srv.URL})

	sent := func(key, body string) string {
		t.Helper()
		if st, _, raw := env.doJSON(t, http.MethodPost, "/v1/responses", key, nil, body); st != http.StatusOK {
			t.Fatalf("turn: %d %s", st, raw)
		}
		req, _ := env.upstream.lastRequestForPath("/backend-api/codex/responses")
		return string(req.Body)
	}
	const head = `{"model":"gpt-6-sol"`
	check := func(name, key, date, zone string) {
		t.Helper()
		if raw := sent(key, head+zoneInput+zoneOfficial+`}`); !strings.Contains(raw, strconv.Quote(zoneBlock(date, zone))) {
			t.Errorf("%s: want %s, %s: upstream got %s", name, date, zone, raw)
		}
		if raw := sent(key, head+zoneInput+`}`); !strings.Contains(raw, strconv.Quote(zoneClientBlock)) || strings.Contains(raw, zone) {
			t.Errorf("%s: third-party text changed: %s", name, raw)
		}
	}

	// 2026-02-07 21:33 UTC.
	check("no proxy", directKey, "2026-02-07", "Etc/UTC")
	check("zone of the proxy unknown", proxiedKey, "2026-02-07", "Etc/UTC")
	if err := env.st.SaveProxyTimezone(context.Background(), proxied, "Asia/Tokyo", "0123456789abcdef"); err != nil {
		t.Fatal(err)
	}
	check("zone of the proxy", proxiedKey, "2026-02-08", "Asia/Tokyo")
	setAccountTimezone(t, env, direct, "Asia/Shanghai")
	check("zone of the account", directKey, "2026-02-08", "Asia/Shanghai")

	// 2026-02-08 02:33 UTC.
	env.upstream.clockSkew.Add(int64(5 * time.Hour))
	setAccountTimezone(t, env, direct, "global")
	check("zone of the hub", directKey, "2026-02-07", "America/New_York")
	setAccountTimezone(t, env, direct, "Etc/UTC")
	check("account from before the migration", directKey, "2026-02-08", "Etc/UTC")

	// The retry after a 401 is shaped anew.
	setAccountTimezone(t, env, direct, "America/New_York")
	last, _ := env.upstream.lastRequestForPath("/backend-api/codex/responses")
	used := last.Headers.Get("Authorization")
	env.upstream.rejectTokenOnce.Store(strings.TrimPrefix(used, "Bearer "))
	check("retry after a 401", directKey, "2026-02-07", "America/New_York")
	if last, _ = env.upstream.lastRequestForPath("/backend-api/codex/responses"); last.Headers.Get("Authorization") == used {
		t.Error("nothing was refused")
	}

	// A model test is an official request: the block the Hub puts in has neither tag and gets none.
	if st, _, raw := env.doJSON(t, http.MethodPost, fmt.Sprintf("/api/v1/accounts/%d/test", direct), admin, nil, map[string]any{"model": "gpt-6-sol", "transport": "http"}); st != http.StatusOK {
		t.Fatalf("model test: %d %s", st, raw)
	}
	req, _ := env.upstream.lastRequestForPath("/backend-api/codex/responses")
	if raw := string(req.Body); !strings.Contains(raw, "environment_context") || strings.Contains(raw, "timezone") || strings.Contains(raw, "current_date") {
		t.Errorf("model test: %s", raw)
	}
}

// Every frame of a connection shows the zone the account had when it was opened, even if the settings change meanwhile.
func TestAccountTimezoneOnTheWireWebSocket(t *testing.T) {
	const head = `{"type":"response.create","model":"gpt-6-sol"`
	official, continued := head+zoneInput+zoneOfficial, `,"previous_response_id":"resp_00000000000000000000000000000001"}`
	env := bootHubTestEnv(t)
	id, key := enableTierWS(t, env)
	allowWSConnections(t, env, 16)
	admin := loginTestAdmin(t, env)
	setHubTimezone(t, env, admin, "Asia/Shanghai")
	setAccountTimezone(t, env, id, "global")

	check := func(name string, c *tierWSClient, want string, frames ...string) {
		t.Helper()
		for i, frame := range frames {
			c.send(frame)
			c.until("response.completed")
			all, _ := env.upstream.recordedWSFrames()
			if raw := string(all[len(all)-1]); !strings.Contains(raw, strconv.Quote(want)) {
				t.Errorf("%s, frame %d: want %s: upstream got %s", name, i, want, raw)
			}
		}
	}
	shanghai, newYork := zoneBlock("2026-02-08", "Asia/Shanghai"), zoneBlock("2026-02-07", "America/New_York")
	for name, seed := range map[string]string{"direct": "", "seeded": official + `}`} {
		setHubTimezone(t, env, admin, "Asia/Shanghai")
		c := dialTierWS(t, env, key, seed)
		check(name, c, shanghai, head+`,"generate":false`+zoneInput+zoneOfficial+`}`, official+`}`)
		setHubTimezone(t, env, admin, "America/New_York")
		check(name+" after a change", c, shanghai, official+continued)
		check(name+" opened after it", dialTierWS(t, env, key, seed), newYork, official+`}`, official+continued)
	}
	check("third party", dialTierWS(t, env, key, ""), zoneClientBlock, head+zoneInput+`}`, head+zoneInput+continued)
	setAccountTimezone(t, env, id, "Etc/UTC")
	check("account from before the migration", dialTierWS(t, env, key, ""), zoneBlock("2026-02-07", "Etc/UTC"), official+`}`, official+continued)
}
