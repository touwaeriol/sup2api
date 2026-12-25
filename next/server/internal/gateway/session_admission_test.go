package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/account"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// refusingLimiter fails the admissions of a fakeLimiter with err, when set, to
// account errOn or, when that is 0, to any; and calls refusing before each one
// it refuses.
type refusingLimiter struct {
	*fakeLimiter
	err      error
	errOn    int64
	refusing func()
}

func (l *refusingLimiter) Reserve(ctx context.Context, ref core.AccountRef, model, session string, tokens int64) (core.RateHold, bool, error) {
	if l.err != nil && (l.errOn == 0 || l.errOn == ref.ID) {
		return core.RateHold{}, false, l.err
	}
	if l.refused[ref.ID] && l.refusing != nil {
		l.refusing()
	}
	return l.fakeLimiter.Reserve(ctx, ref, model, session, tokens)
}

// sessionEnv sends requests of one session over HTTP or a WebSocket, whose
// first three accounts are ids.
type sessionEnv struct {
	*env
	rule string
	lim  *refusingLimiter
	ids  [3]int64
	key  string                                     // of the session's binding
	send func() (status int, rec *core.UsageRecord) // what the client was told
	fail func(id int64, status int)                 // the upstream refuses account id
}

// binding is the account the session is bound to, 0 when none.
func (e *sessionEnv) binding() int64 {
	for _, k := range e.mr.Keys() {
		if strings.HasPrefix(k, "sticky:") && !strings.HasPrefix(k, "sticky:stats:") {
			v, _ := e.mr.Get(k)
			return bindingAccount(v)
		}
	}
	return 0
}

func (e *sessionEnv) assertBound(t *testing.T, want int64) {
	t.Helper()
	if got := e.binding(); got != want {
		t.Fatalf("bound to %d, want %d", got, want)
	}
}

func (e *sessionEnv) assertServed(t *testing.T, want int64) *core.UsageRecord {
	t.Helper()
	status, rec := e.send()
	if status != http.StatusOK || *rec.AccountID != want {
		t.Fatalf("%d by %v, want %d", status, rec.AccountID, want)
	}
	return rec
}

func (e *sessionEnv) assertNotServed(t *testing.T, want int) {
	t.Helper()
	if status, rec := e.send(); status != want || rec.AccountID != nil {
		t.Fatalf("%d by %v, want %d", status, rec.AccountID, want)
	}
}

// assertBoundRefused sends a request the session's account does not admit:
// 429 under the stick rule, else another account serves it. The binding
// stays either way.
func (e *sessionEnv) assertBoundRefused(t *testing.T) {
	t.Helper()
	if e.rule == onFailureStick {
		e.assertNotServed(t, http.StatusTooManyRequests)
	} else if rec := e.assertServed(t, e.ids[1]); rec.StickyHit {
		t.Fatal("a request served elsewhere counts as a hit")
	}
	e.assertBound(t, e.ids[0])
}

func (e *sessionEnv) assertNoRebind(t *testing.T) {
	t.Helper()
	for _, k := range e.mr.Keys() {
		if n := e.mr.HGet(k, "rebinds"); strings.HasPrefix(k, "sticky:stats:") && n != "" && n != "0" {
			t.Fatalf("%s rebinds", n)
		}
	}
}

func httpSession(t *testing.T, rule string) *sessionEnv {
	e := &sessionEnv{env: newEnv(t), rule: rule, ids: [3]int64{1, 2, 3}}
	e.enableSticky(rule)
	e.key = stickyKey(e.gw.rules.override[0], testGroup, testModel, "s1")
	e.fail = func(id int64, status int) { e.up.set("acc-"+itoa(id), &upstreamRule{status: status}) }
	e.send = func() (int, *core.UsageRecord) {
		r := e.messages(withSession(body(testModel, false), "s1"))
		return r.status, e.record()
	}
	return e
}

func wsSessionEnv(t *testing.T, rule string) *sessionEnv { return sessionOver(newWSEnv(t), rule) }

func sessionOver(ws *wsEnv, rule string) *sessionEnv {
	t := ws.t
	e := &sessionEnv{env: ws.env, rule: rule, ids: [3]int64{11, 12, 13}}
	e.accounts.addTyped(testGroup, 13, 1, "oa-13", "openai", "apikey")
	r := builtinPlatform(t, manifest.PlatformOpenAI).StickyRules[0]
	e.gw.rules.mu.Lock()
	e.gw.rules.override = activeRules([]*stickyRule{{ID: 1, Name: r.Name, Source: sourceBuiltin, Enabled: true, Priority: 100,
		Match: r.Match, KeySources: r.KeySources, TTLSeconds: r.TTLSeconds, KeyIncludes: r.KeyIncludes, OnFailure: rule}})
	e.gw.rules.mu.Unlock()
	e.setSettings(noQueueSettings(), StickySettings{Enabled: true, DefaultTTLSeconds: 3600})
	e.key = stickyKey(e.gw.rules.override[0], testGroup, wsModel, "pk-1")
	e.fail = func(id int64, status int) {
		ws.wsUp.mu.Lock()
		defer ws.wsUp.mu.Unlock()
		ws.wsUp.reject["oa-"+itoa(id)] = status
	}
	e.send = func() (int, *core.UsageRecord) {
		c := ws.mustDial()
		defer c.conn.CloseNow()
		msg := create(wsModel, "hello")
		msg["prompt_cache_key"] = "pk-1"
		c.send(msg)
		for {
			ev, err := c.next()
			if err != nil {
				t.Fatal(err)
			}
			switch ev.Get("type").String() {
			case "error":
				return int(ev.Get("status").Int()), e.record()
			case "response.completed":
				return http.StatusOK, e.record()
			}
		}
	}
	return e
}

// eachSession runs run over HTTP and a WebSocket, under both rules.
func eachSession(t *testing.T, run func(t *testing.T, e *sessionEnv)) {
	for _, rule := range []string{onFailureFailover, onFailureStick} {
		for name, build := range map[string]func(*testing.T, string) *sessionEnv{"http": httpSession, "websocket": wsSessionEnv} {
			t.Run(name+"/"+rule, func(t *testing.T) {
				e := build(t, rule)
				e.lim = &refusingLimiter{fakeLimiter: newFakeLimiter()}
				e.lim.refused = map[int64]bool{}
				e.gw.d.Limiter = e.lim
				run(t, e)
			})
		}
	}
}

// An account that looked free refuses a new session: the session is bound to
// the account that serves it, and stays there.
func TestRefusedSessionIsBoundWhereItIsServed(t *testing.T) {
	eachSession(t, func(t *testing.T, e *sessionEnv) {
		e.lim.refused[e.ids[0]] = true
		e.assertServed(t, e.ids[1])
		e.assertBound(t, e.ids[1])
		clear(e.lim.refused)
		e.assertServed(t, e.ids[1])
		e.assertNoRebind(t)
	})
}

// With no account that admits it, or when admission fails, a new session is
// left without a binding.
func TestRefusedSessionLeavesNoBinding(t *testing.T) {
	eachSession(t, func(t *testing.T, e *sessionEnv) {
		for _, id := range e.ids {
			e.lim.refused[id] = true
		}
		e.assertNotServed(t, http.StatusTooManyRequests)
		e.assertBound(t, 0)
		e.lim.err = errors.New("redis down")
		e.assertNotServed(t, http.StatusServiceUnavailable)
		e.assertBound(t, 0)
	})
}

// A session bound before the request keeps its account when that refuses it,
// and only leaves it for the request when its rule allows.
func TestRefusedBoundSessionKeepsItsBinding(t *testing.T) {
	eachSession(t, func(t *testing.T, e *sessionEnv) {
		e.assertServed(t, e.ids[0])
		e.lim.refused[e.ids[0]] = true
		e.assertBoundRefused(t)
		clear(e.lim.refused)
		e.assertServed(t, e.ids[0])
		e.assertNoRebind(t)
	})
}

// Another node used up the bound account's limit a moment ago: the shared
// usage still shows room, and only admission refuses.
func TestBoundAccountAtItsLimitElsewhere(t *testing.T) {
	const limit = 1_000_000
	for name, ref := range map[string]core.AccountRef{"rpm": {RPMLimit: 2}, "tpm": {TPMLimit: limit}} {
		t.Run(name, func(t *testing.T) {
			eachSession(t, func(t *testing.T, e *sessionEnv) {
				lim := account.NewLimiter(e.rdb).Shared()
				e.gw.d.Limiter = lim
				ref := ref
				ref.ID = e.ids[0]
				e.accounts.set(ref.ID, func(a *core.Account) { a.RPMLimit, a.TPMLimit = ref.RPMLimit, ref.TPMLimit })
				e.assertServed(t, ref.ID)
				if full, err := lim.Exhausted(t.Context(), []core.AccountRef{ref}, "", ""); err != nil || full[ref.ID] {
					t.Fatal(full, err)
				}
				tokens := int64(0)
				if ref.TPMLimit > 0 {
					used, err := account.NewLimiter(e.rdb).Usage(t.Context(), []core.AccountRef{ref})
					if err != nil {
						t.Fatal(err)
					}
					tokens = limit - used[ref.ID].TPM
				}
				if _, ok, err := account.NewLimiter(e.rdb).Reserve(t.Context(), ref, "", "", tokens); err != nil || !ok {
					t.Fatal(ok, err)
				}
				e.assertBoundRefused(t)
				e.assertNoRebind(t)
			})
		})
	}
}

// An admission that fails is no refusal: the request ends as unavailable
// after the first one, whatever the rule, and keeps the rule in its record.
func TestFailedAdmissionOfABoundSession(t *testing.T) {
	eachSession(t, func(t *testing.T, e *sessionEnv) {
		e.assertServed(t, e.ids[0])
		e.lim.err, e.lim.errOn = errors.New("redis down"), e.ids[0]
		status, rec := e.send()
		if status != http.StatusServiceUnavailable || rec.AccountID != nil || rec.ErrorType != errTypeInternal {
			t.Fatalf("%d %s by %v", status, rec.ErrorType, rec.AccountID)
		}
		if rec.StickyHit || rec.StickyRule == "" {
			t.Fatalf("hit %v of rule %q", rec.StickyHit, rec.StickyRule)
		}
		e.assertBound(t, e.ids[0])
	})
}

// A concurrent request moved the session while this one was refused: this
// one follows it.
func TestRefusedSessionFollowsAConcurrentBinding(t *testing.T) {
	eachSession(t, func(t *testing.T, e *sessionEnv) {
		e.lim.refused[e.ids[0]] = true
		e.lim.refusing = func() { _ = e.mr.Set(e.key, itoa(e.ids[2])) }
		e.assertServed(t, e.ids[2])
		e.assertBound(t, e.ids[2])
		e.assertNoRebind(t)
	})
}

// A session whose account is gone makes a new binding, also when the first
// account picked for it refuses: no rebind.
func TestRefusedAfterADroppedBindingIsNoRebind(t *testing.T) {
	eachSession(t, func(t *testing.T, e *sessionEnv) {
		e.assertServed(t, e.ids[0])
		if _, err := e.accounts.AutoDisable(t.Context(), e.ids[0], "test"); err != nil {
			t.Fatal(err)
		}
		e.lim.refused[e.ids[1]] = true
		e.assertServed(t, e.ids[2])
		e.assertBound(t, e.ids[2])
		e.assertNoRebind(t)
	})
}

// An attempt hook that refuses a new session's first request leaves no
// binding to an account that never served it (CONTRACTS §85).
func TestSessionRefusedByAnAttemptHookIsNotBound(t *testing.T) {
	eachSession(t, func(t *testing.T, e *sessionEnv) {
		e.addPluginHook("mod", attemptHook("per-account"), []string{"model"}, &fakeHook{fn: denyAccount(e.ids[0])})
		if status, rec := e.send(); status != http.StatusUnavailableForLegalReasons || rec.ErrorType != errTypeBlockedByHook {
			t.Fatalf("%d %s", status, rec.ErrorType)
		}
		e.assertBound(t, 0)
	})
}

// A client that leaves while an account is asked to admit its request is
// recorded as such, whether the accounts refuse or cannot answer.
func TestClientLeavingDuringAdmission(t *testing.T) {
	// start sends a request and returns how its client leaves.
	transports := map[string]func(t *testing.T) (e *env, start func() (leave func())){
		"http": func(t *testing.T) (*env, func() func()) {
			e := newEnv(t)
			return e, func() func() {
				raw, _ := json.Marshal(body(testModel, false))
				ctx, cancel := context.WithCancel(t.Context())
				req, _ := http.NewRequestWithContext(ctx, http.MethodPost, e.srv.URL+"/v1/messages", bytes.NewReader(raw))
				req.Header.Set("x-api-key", testKey)
				go func() {
					if resp, err := http.DefaultClient.Do(req); err == nil {
						_ = resp.Body.Close()
					}
				}()
				return cancel
			}
		},
		"websocket": func(t *testing.T) (*env, func() func()) {
			ws := newWSEnv(t)
			return ws.env, func() func() {
				c := ws.mustDial()
				c.send(create(wsModel, "hello"))
				return func() { _ = c.conn.CloseNow() }
			}
		},
	}
	for name, build := range transports {
		for outcome, err := range map[string]error{"refused": nil, "failed": errors.New("redis down")} {
			t.Run(name+"/"+outcome, func(t *testing.T) {
				e, start := build(t)
				asked, left := make(chan struct{}), make(chan struct{})
				lim := &refusingLimiter{fakeLimiter: newFakeLimiter(), err: err}
				lim.refused = map[int64]bool{1: true, 2: true, 11: true, 12: true}
				e.gw.d.Limiter = &admissionLimiter{PickLimiter: lim, before: func(n int) bool {
					if n == 1 {
						close(asked)
						<-left
					}
					return false
				}}
				leave := start()
				<-asked
				leave()
				time.Sleep(200 * time.Millisecond) // the gateway sees the connection close
				close(left)
				if rec := e.record(); rec.StatusCode != statusClientClosed || rec.ErrorType != errTypeClientCanceled || rec.Attempts != 0 {
					t.Fatalf("recorded %d %s after %d attempts", rec.StatusCode, rec.ErrorType, rec.Attempts)
				}
			})
		}
	}
}

// A client that leaves during the attempt says nothing against the account:
// the session stays bound to it.
func TestClientLeavingDuringTheHandshakeKeepsTheBinding(t *testing.T) {
	ws := newWSEnv(t)
	e := sessionOver(ws, onFailureFailover)
	asked, release := make(chan struct{}), make(chan struct{})
	hung := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { close(asked); <-release }))
	defer hung.Close()
	defer close(release)
	ws.wsPlat.amend = func(_ int, _ *pluginv1.ExecuteRequest, out *pluginv1.UpstreamRequest) error {
		out.Url = "ws" + strings.TrimPrefix(hung.URL, "http") + "/v1/responses"
		return nil
	}
	c := ws.mustDial()
	msg := create(wsModel, "hello")
	msg["prompt_cache_key"] = "pk-1"
	c.send(msg)
	<-asked
	_ = c.conn.CloseNow()
	if rec := e.record(); rec.StatusCode != statusClientClosed {
		t.Fatalf("recorded %d", rec.StatusCode)
	}
	e.assertBound(t, e.ids[0])
}
