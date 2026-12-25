package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/registry/registrytest"
)

// stickyQueueEnv has every account free but the session's, which is full.
func stickyQueueEnv(t *testing.T, rule string) (e *env, id, key string) {
	e = newEnv(t)
	e.enableSticky(rule)
	e.setSettings(queueSettings(nil), StickySettings{Enabled: true, DefaultTTLSeconds: 3600})
	id, key = bindSession(t, e, "s1")
	e.setSlots("account:"+id, 1, 1)
	clear(e.queue.asked)
	return e, id, key
}

func (e *env) asked(id string) int {
	e.queue.mu.Lock()
	defer e.queue.mu.Unlock()
	return e.queue.asked[int64FromString(e.t, id)]
}

// A node that begins draining while a bound request queues answers 429 and
// keeps the binding; one already draining when the request comes does not
// queue: the rule applies as without a queue.
func TestStickyQueueOnADrainingNode(t *testing.T) {
	t.Run("draining while waiting", func(t *testing.T) {
		e, id, key := stickyQueueEnv(t, onFailureFailover)
		var draining atomic.Bool
		e.gw.d.Draining = draining.Load
		done := make(chan result, 1)
		go func() { done <- e.messages(withSession(body(testModel, false), "s1")) }()
		e.awaitWaiting(t, id, 1)
		draining.Store(true)
		if r := <-done; r.status != 429 {
			t.Fatalf("%d %s", r.status, r.body)
		}
		e.awaitWaiting(t, id, 0)
		if k := e.up.keys(); len(k) != 1 {
			t.Fatalf("upstream calls %v", k)
		}
		draining.Store(false)
		e.setSlots("account:"+id, 0, 0)
		if r := e.messages(withSession(body(testModel, false), "s1")); r.status != 200 || e.up.last().key != key {
			t.Fatalf("binding lost: %d by %s", r.status, e.up.last().key)
		}
	})
	t.Run("draining on arrival", func(t *testing.T) {
		e, _, key := stickyQueueEnv(t, onFailureFailover)
		e.gw.d.Draining = func() bool { return true }
		if r := e.messages(withSession(body(testModel, false), "s1")); r.status != 200 || e.up.last().key == key {
			t.Fatalf("%d by %s: %s", r.status, e.up.last().key, r.body)
		}
		e.assertNeverQueued(t)
	})
}

// Redis failing on the first ask leaves the account in: the request goes on
// as without a queue (failover asks it again with the others), and the rule
// decides.
func TestStickyQueueFirstAskFails(t *testing.T) {
	for rule, want := range map[string]int{onFailureFailover: 200, onFailureStick: 429} {
		t.Run(rule, func(t *testing.T) {
			asks := map[string]int{onFailureFailover: 2, onFailureStick: 1}[rule]
			e, id, key := stickyQueueEnv(t, rule)
			e.queue.failing[int64FromString(t, id)] = true
			r := e.messages(withSession(body(testModel, false), "s1"))
			if r.status != want || (want == 200 && e.up.last().key == key) {
				t.Fatalf("%d by %s: %s", r.status, e.up.last().key, r.body)
			}
			e.assertNeverQueued(t)
			if n := e.asked(id); n != asks {
				t.Fatalf("asked %d times", n)
			}
		})
	}
}

// The account going away while a bound request queues for it leaves it out of
// this request, which goes to another account even under the stick rule.
func TestStickyQueueAccountGoneMovesOn(t *testing.T) {
	cases := map[string]func(e *env, id int64){
		"cooling down": func(e *env, id int64) {
			_ = e.accounts.SetCooldown(context.Background(), id, time.Now().Add(time.Minute), "test")
			e.setSlots("account:"+itoa(id), 0, 0) // the cooldown shows when granted
		},
		"deleted": func(e *env, id int64) {
			e.accounts.mu.Lock()
			defer e.accounts.mu.Unlock()
			delete(e.accounts.accounts, id)
		},
	}
	for name, gone := range cases {
		t.Run(name, func(t *testing.T) {
			e, id, key := stickyQueueEnv(t, onFailureStick)
			done := make(chan result, 1)
			go func() { done <- e.messages(withSession(body(testModel, false), "s1")) }()
			e.awaitWaiting(t, id, 1)
			gone(e, int64FromString(t, id))
			if r := <-done; r.status != 200 || e.up.last().key == key {
				t.Fatalf("%d by %s: %s", r.status, e.up.last().key, r.body)
			}
			e.awaitWaiting(t, id, 0)
		})
	}
}

// A client leaving while its request queues ends the request: it leaves the
// queue at once and asks no other account.
func TestClientGoneWhileQueueingEndsTheRequest(t *testing.T) {
	e, id, _ := stickyQueueEnv(t, onFailureFailover)
	ctx, cancel := context.WithCancel(context.Background())
	raw, _ := json.Marshal(withSession(body(testModel, false), "s1"))
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, e.srv.URL+"/v1/messages", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", testKey)
	req.Header.Set("anthropic-version", "2023-06-01")
	done := make(chan error, 1)
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			resp.Body.Close()
		}
		done <- err
	}()
	e.awaitWaiting(t, id, 1)
	cancel()
	<-done
	e.awaitWaiting(t, id, 0)
	if rec := e.record(); rec.Success || rec.ErrorType != errTypeClientCanceled || rec.StatusCode != statusClientClosed {
		t.Fatalf("recorded %v %q %d, want a canceled request", rec.Success, rec.ErrorType, rec.StatusCode)
	}
	for _, other := range []string{"1", "2", "3"} {
		if n := e.asked(other); other != id && n > 0 {
			t.Fatalf("account %s asked %d times after the client left", other, n)
		}
	}
	if k := e.up.keys(); len(k) != 1 {
		t.Fatalf("upstream calls %v", k)
	}
}

// Queue settings saved on one node reach the new requests of every node:
// the other node drops its cached copy on config:changed. Set to 0, nobody
// queues.
func TestQueueSettingsReachEveryNode(t *testing.T) {
	ctx := context.Background()
	a := newDBEnv(t, func(d *Deps) { d.Bus = registrytest.Bus{RDB: d.Redis} })
	b := New(Deps{DB: a.db, Redis: a.rdb, Bus: registrytest.Bus{RDB: a.rdb}})
	t.Cleanup(b.Close)
	for _, g := range []*Gateway{a.gw, b} {
		require.Equal(t, 8, g.settings.get(ctx).gateway.QueueStickyMaxWaiting)
	}
	save := func(sticky, stickyWait, fallback, fallbackWait int) {
		t.Helper()
		code, res := a.api("PUT", "/settings/gateway", map[string]any{
			"queue_sticky_max_waiting": sticky, "queue_sticky_wait_seconds": stickyWait,
			"queue_fallback_max_waiting": fallback, "queue_fallback_wait_seconds": fallbackWait,
		})
		require.Equal(t, 200, code, res.Raw)
	}
	read := func(g *Gateway) [4]int {
		s := g.settings.get(ctx).gateway
		return [4]int{s.QueueStickyMaxWaiting, s.QueueStickyWaitSeconds, s.QueueFallbackMaxWaiting, s.QueueFallbackWaitSecond}
	}
	save(3, 15, 5, 7)
	for _, g := range []*Gateway{a.gw, b} {
		require.Eventually(t, func() bool { return read(g) == [4]int{3, 15, 5, 7} }, 5*time.Second, 10*time.Millisecond)
		require.True(t, g.settings.get(ctx).gateway.queueing())
	}
	save(0, 0, 0, 0)
	for _, g := range []*Gateway{a.gw, b} {
		require.Eventually(t, func() bool { return read(g) == [4]int{} }, 5*time.Second, 10*time.Millisecond)
		require.False(t, g.settings.get(ctx).gateway.queueing())
	}
}

// With both queues set to 0 a bound request whose account is full does not
// queue: the rule applies at once.
func TestQueueOffDoesNotQueue(t *testing.T) {
	for rule, want := range map[string]int{onFailureFailover: 200, onFailureStick: 429} {
		t.Run(rule, func(t *testing.T) {
			e, _, _ := stickyQueueEnv(t, rule)
			e.setSettings(noQueueSettings(), StickySettings{Enabled: true, DefaultTTLSeconds: 3600})
			started := time.Now()
			if r := e.messages(withSession(body(testModel, false), "s1")); r.status != want || time.Since(started) > 2*time.Second {
				t.Fatalf("%d after %v: %s", r.status, time.Since(started), r.body)
			}
			e.assertNeverQueued(t)
		})
	}
}

// A retry on the account the request was just on passes those queueing for
// it; a claim on any other account does not. WebSocket turns:
// TestWebSocketTurnsIgnoreTheQueue.
func TestClaimsThatIgnoreTheQueue(t *testing.T) {
	c := &call{rid: "r"}
	ref := &core.AccountRef{ID: 4}
	require.False(t, c.accountClaim(ref).IgnoreQueue)
	c.failureState.same = &core.AccountRef{ID: 4}
	require.True(t, c.accountClaim(ref).IgnoreQueue)
	c.failureState.same = &core.AccountRef{ID: 5}
	require.False(t, c.accountClaim(ref).IgnoreQueue)
}

func TestQueuePace(t *testing.T) {
	failed := errors.New("redis down")
	cases := []struct {
		ahead int
		err   error
		rnd   float64
		want  time.Duration
	}{
		{0, nil, 0.5, 100 * time.Millisecond},
		{1, nil, 0.5, 200 * time.Millisecond},
		{4, nil, 0.5, 500 * time.Millisecond},
		{40, nil, 0.5, 500 * time.Millisecond},
		{0, failed, 0.5, 500 * time.Millisecond},
		{0, nil, 0, 80 * time.Millisecond},
		{4, nil, 1, 600 * time.Millisecond},
	}
	for _, tc := range cases {
		c := &call{g: &Gateway{randFloat: func() float64 { return tc.rnd }}}
		if got := c.queuePace(tc.ahead, tc.err); got != tc.want {
			t.Errorf("ahead %d, err %v, rnd %v: %v, want %v", tc.ahead, tc.err, tc.rnd, got, tc.want)
		}
	}
}

// Redis losing the queue while requests wait does not reorder them: each asks
// again with its number.
func TestQueueLostInRedisKeepsTheOrder(t *testing.T) {
	e := stickyFIFOEnv(t)
	sessions := []string{"s1", "s2"}
	for _, s := range sessions {
		bindSession(t, e, s)
	}
	free := e.occupy(1)
	var wg sync.WaitGroup
	for i, s := range sessions {
		wg.Go(func() {
			if r := e.messages(tagged(withSession(body(testModel, false), s), s)); r.status != 200 {
				t.Errorf("%s: %d %s", s, r.status, r.body)
			}
		})
		e.awaitWaiting(t, "1", i+1)
	}
	rows := func() map[string]int64 {
		out := map[string]int64{}
		keys, _ := e.mr.HKeys("queue:account:1")
		for _, k := range keys {
			out[k] = gjson.Get(e.mr.HGet("queue:account:1", k), "num").Int()
		}
		return out
	}
	numbers := rows()
	for _, k := range e.mr.Keys() {
		if strings.HasPrefix(k, "queue:") {
			e.mr.Del(k)
		}
	}
	require.Eventually(t, func() bool { return len(rows()) == len(numbers) }, 5*time.Second, 10*time.Millisecond)
	require.Equal(t, numbers, rows(), "asked again with their numbers")
	free()
	wg.Wait()
	if got := e.up.arrivals(sessions...); !slices.Equal(got, sessions) {
		t.Fatalf("served in order %v, want %v", got, sessions)
	}
	e.assertIdle()
}
