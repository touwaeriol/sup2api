package gateway

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// refusingLimiter fails the admissions of a fakeLimiter with err, when set,
// and calls refusing before each one it refuses.
type refusingLimiter struct {
	*fakeLimiter
	err      error
	refusing func()
}

func (l *refusingLimiter) Reserve(ctx context.Context, ref core.AccountRef, model, session string, tokens int64) (core.RateHold, bool, error) {
	if l.err != nil {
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
	lim  *refusingLimiter
	ids  [3]int64
	send func() (account int64, ok bool) // the account that served
}

// binding is the session's binding key, or "", and the account in it.
func (e *sessionEnv) binding() (string, int64) {
	for _, k := range e.mr.Keys() {
		if strings.HasPrefix(k, "sticky:") && !strings.HasPrefix(k, "sticky:stats:") {
			v, _ := e.mr.Get(k)
			return k, bindingAccount(v)
		}
	}
	return "", 0
}

func (e *sessionEnv) assertBound(t *testing.T, want int64) {
	t.Helper()
	if _, got := e.binding(); got != want {
		t.Fatalf("bound to %d, want %d", got, want)
	}
}

func (e *sessionEnv) assertServed(t *testing.T, want int64) {
	t.Helper()
	if got, ok := e.send(); !ok || got != want {
		t.Fatalf("served by %d (%v), want %d", got, ok, want)
	}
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
	e := &sessionEnv{env: newEnv(t), ids: [3]int64{1, 2, 3}}
	e.enableSticky(rule)
	e.send = func() (int64, bool) {
		r := e.messages(withSession(body(testModel, false), "s1"))
		if rec := e.record(); r.status == http.StatusOK {
			return *rec.AccountID, true
		}
		return 0, false
	}
	return e
}

func wsSessionEnv(t *testing.T, rule string) *sessionEnv {
	ws := newWSEnv(t)
	e := &sessionEnv{env: ws.env, ids: [3]int64{11, 12, 13}}
	e.accounts.addTyped(testGroup, 13, 1, "oa-13", "openai", "apikey")
	r := builtinPlatform(t, manifest.PlatformOpenAI).StickyRules[0]
	e.gw.rules.mu.Lock()
	e.gw.rules.override = activeRules([]*stickyRule{{ID: 1, Name: r.Name, Source: sourceBuiltin, Enabled: true, Priority: 100,
		Match: r.Match, KeySources: r.KeySources, TTLSeconds: r.TTLSeconds, KeyIncludes: r.KeyIncludes, OnFailure: rule}})
	e.gw.rules.mu.Unlock()
	e.setSettings(noQueueSettings(), StickySettings{Enabled: true, DefaultTTLSeconds: 3600})
	e.send = func() (int64, bool) {
		c := ws.mustDial()
		defer c.conn.CloseNow()
		msg := create(wsModel, "hello")
		msg["prompt_cache_key"] = "pk-1"
		c.send(msg)
		for {
			ev, err := c.next()
			if err != nil || ev.Get("type").String() == "error" {
				e.record()
				return 0, false
			}
			if ev.Get("type").String() == "response.completed" {
				return *e.record().AccountID, true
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
		if id, ok := e.send(); ok {
			t.Fatalf("served by %d", id)
		}
		e.assertBound(t, 0)
		e.lim.err = errors.New("redis down")
		if id, ok := e.send(); ok {
			t.Fatalf("served by %d", id)
		}
		e.assertBound(t, 0)
	})
}

// A session bound before the request keeps its account when that refuses it.
func TestRefusedBoundSessionKeepsItsBinding(t *testing.T) {
	eachSession(t, func(t *testing.T, e *sessionEnv) {
		e.assertServed(t, e.ids[0])
		e.lim.refused[e.ids[0]] = true
		e.send()
		e.assertBound(t, e.ids[0])
		clear(e.lim.refused)
		e.assertServed(t, e.ids[0])
		e.assertNoRebind(t)
	})
}

// A concurrent request moved the session while this one was refused: this
// one follows it.
func TestRefusedSessionFollowsAConcurrentBinding(t *testing.T) {
	eachSession(t, func(t *testing.T, e *sessionEnv) {
		e.lim.refused[e.ids[0]] = true
		e.lim.refusing = func() {
			key, _ := e.binding()
			_ = e.mr.Set(key, itoa(e.ids[2]))
		}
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
