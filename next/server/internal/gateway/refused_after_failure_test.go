package gateway

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"testing"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// An account refused by its limits after another one failed does not hide that
// failure: the client and the record get what they get when the precheck leaves
// the account out. Only a request with no failed attempt answers 429.
func TestRefusedAfterAFailedAttemptKeepsItsError(t *testing.T) {
	pluginDown := errors.New("plugin down")
	type transport struct {
		*sessionEnv
		reject      func(status int) // the upstream's answer to the first account
		breakPlugin func()
		unavailable int // no_available_account in the endpoint's format
	}
	transports := map[string]func(t *testing.T) transport{
		"http": func(t *testing.T) transport {
			e := httpSession(t, onFailureFailover)
			return transport{e, func(status int) { e.up.set("acc-1", &upstreamRule{status: status}) }, func() {
				e.plat.buildHook = func(context.Context, *pluginv1.ExecuteRequest) error { return pluginDown }
			}, statusOverloaded}
		},
		"websocket": func(t *testing.T) transport {
			ws := newWSEnv(t)
			e := sessionOver(ws, onFailureFailover)
			return transport{e, func(status int) { ws.wsUp.reject["oa-11"] = status }, func() {
				ws.wsPlat.amend = func(int, *pluginv1.ExecuteRequest, *pluginv1.UpstreamRequest) error { return pluginDown }
			}, http.StatusServiceUnavailable}
		},
	}
	cases := map[string]struct {
		fail     func(e transport)
		status   int // 0 = the transport's unavailable
		errType  string
		attempts int
	}{
		"upstream error": {func(e transport) { e.reject(http.StatusInternalServerError) }, http.StatusInternalServerError, errTypeUpstream, 1},
		"plugin error":   {func(e transport) { e.breakPlugin() }, 0, errTypeNoAccount, 1},
		"no attempt":     {func(e transport) { e.lim.refused[e.ids[0]] = true }, http.StatusTooManyRequests, errTypeNoAccount, 0},
	}
	for name, build := range transports {
		for scenario, tc := range cases {
			for _, left := range []string{"refused", "prefiltered"} {
				t.Run(name+"/"+scenario+"/"+left, func(t *testing.T) {
					e := build(t)
					e.lim = &refusingLimiter{fakeLimiter: newFakeLimiter()}
					e.lim.refused = map[int64]bool{}
					e.gw.d.Limiter = e.lim
					e.accounts.groups[testGroup] = e.ids[:2]
					// Only a limited account is prechecked.
					e.accounts.set(e.ids[1], func(a *core.Account) { a.RPMLimit = 1 })
					if left == "refused" {
						e.lim.refused[e.ids[1]] = true
					} else {
						e.lim.exhausted[e.ids[1]] = true
					}
					tc.fail(e)
					want := cmp.Or(tc.status, e.unavailable)
					status, rec := e.send()
					if status != want || rec.StatusCode != want || rec.ErrorType != tc.errType || rec.Attempts != tc.attempts {
						t.Fatalf("client %d, record %d %s %q after %d attempts; want %d %s after %d",
							status, rec.StatusCode, rec.ErrorType, rec.ErrorMessage, rec.Attempts, want, tc.errType, tc.attempts)
					}
					if failed := tc.attempts > 0; failed != (rec.AccountID != nil) || failed && *rec.AccountID != e.ids[0] {
						t.Fatalf("recorded account %v", rec.AccountID)
					}
				})
			}
		}
	}
}
