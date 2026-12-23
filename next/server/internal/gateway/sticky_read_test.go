package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
)

// stickyReadHook runs before each read of a binding; its error is the read's.
type stickyReadHook func(ctx context.Context) error

func (h stickyReadHook) DialHook(next redis.DialHook) redis.DialHook { return next }

func (h stickyReadHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if cmd.Name() == "get" && strings.HasPrefix(cmd.Args()[1].(string), "sticky:") {
			if err := h(ctx); err != nil {
				cmd.SetErr(err)
				return err
			}
		}
		return next(ctx, cmd)
	}
}

func (h stickyReadHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

// stickyReadEnv is a gateway with a session bound to an account that a new
// session would not get, reached over one of the transports.
type stickyReadEnv struct {
	*env
	key   string // the binding
	bound int64
	// send starts a request of the session. status waits for its answer;
	// leave drops the client.
	send func() (status func() int, leave func())
	// calls counts what reached any account's upstream.
	calls func() int
}

// onStickyRead gives the gateway a client of one connection with the hook.
func (e *stickyReadEnv) onStickyRead(hook func(rdb *redis.Client) stickyReadHook) {
	rdb := redis.NewClient(&redis.Options{Addr: e.mr.Addr(), PoolSize: 1})
	e.t.Cleanup(func() { _ = rdb.Close() })
	rdb.AddHook(hook(rdb))
	e.gw.d.Redis = rdb
}

func (e *stickyReadEnv) assertBindingKept() {
	e.t.Helper()
	if v, _ := e.mr.Get(e.key); v != itoa(e.bound) {
		e.t.Fatalf("binding %q, want %d", v, e.bound)
	}
}

func httpStickyReadEnv(t *testing.T) *stickyReadEnv {
	e := &stickyReadEnv{env: newEnv(t), bound: 3}
	e.enableSticky(onFailureFailover)
	e.key = stickyKey(e.gw.rules.override[0], testGroup, testModel, "s1")
	e.calls = func() int { return len(e.up.keys()) }
	e.send = func() (func() int, func()) {
		ctx, cancel := context.WithCancel(t.Context())
		raw, _ := json.Marshal(withSession(body(testModel, false), "s1"))
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, e.srv.URL+"/v1/messages", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-api-key", testKey)
		req.Header.Set("anthropic-version", "2023-06-01")
		done := make(chan int, 1)
		go func() {
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				done <- 0
				return
			}
			_ = resp.Body.Close()
			done <- resp.StatusCode
		}()
		return func() int { return <-done }, cancel
	}
	return e
}

func wsStickyReadEnv(t *testing.T) *stickyReadEnv {
	ws := newWSEnv(t)
	e := &stickyReadEnv{env: ws.env, bound: 12}
	r := builtinPlatform(t, manifest.PlatformOpenAI).StickyRules[0]
	e.gw.rules.override = activeRules([]*stickyRule{{ID: 1, Name: r.Name, Source: sourceBuiltin, Enabled: true, Priority: 100,
		Match: r.Match, KeySources: r.KeySources, TTLSeconds: r.TTLSeconds, KeyIncludes: r.KeyIncludes, OnFailure: onFailureFailover}})
	e.setSettings(noQueueSettings(), StickySettings{Enabled: true, DefaultTTLSeconds: 3600})
	e.key = stickyKey(e.gw.rules.override[0], testGroup, wsModel, "pk-1")
	e.calls = func() int { return len(ws.wsUp.handshakes()) }
	e.send = func() (func() int, func()) {
		c := ws.mustDial()
		msg := create(wsModel, "hello")
		msg["prompt_cache_key"] = "pk-1"
		c.send(msg)
		status := func() int {
			for {
				ev, err := c.next()
				if err != nil {
					t.Fatal(err)
				}
				switch ev.Get("type").String() {
				case "response.completed":
					return http.StatusOK
				case "error":
					return int(ev.Get("status").Int())
				}
			}
		}
		return status, func() { _ = c.conn.CloseNow() }
	}
	return e
}

// A session whose binding could not be read is not a new session: that would
// move it to another account, and its whole context with it.
func TestStickyReadIsWaitedForOrFails(t *testing.T) {
	for transport, newReadEnv := range map[string]func(*testing.T) *stickyReadEnv{"http": httpStickyReadEnv, "websocket": wsStickyReadEnv} {
		open := func(t *testing.T) *stickyReadEnv {
			e := newReadEnv(t)
			_ = e.mr.Set(e.key, itoa(e.bound))
			return e
		}
		for name, policy := range map[string]bool{"no failure policy": false, "failure policy": true} {
			t.Run(transport+"/slow/"+name, func(t *testing.T) {
				e := open(t)
				if policy {
					e.setFailurePolicy(testFailurePolicy())
				}
				// The read waits for the client's only connection: go-redis
				// applies the context there, not to a reply on the wire.
				e.onStickyRead(func(rdb *redis.Client) stickyReadHook {
					return func(context.Context) error {
						held := rdb.Conn()
						if err := held.Ping(context.Background()).Err(); err != nil {
							return err
						}
						time.AfterFunc(500*time.Millisecond, func() { _ = held.Close() })
						return nil
					}
				})
				status, _ := e.send()
				if got := status(); got != http.StatusOK {
					t.Fatalf("status %d", got)
				}
				if rec := e.record(); rec.AccountID == nil || *rec.AccountID != e.bound || !rec.StickyHit {
					t.Fatalf("served by %v, sticky hit %v, want the bound account %d", rec.AccountID, rec.StickyHit, e.bound)
				}
				e.assertBindingKept()
			})

			t.Run(transport+"/failing/"+name, func(t *testing.T) {
				e := open(t)
				if policy {
					e.setFailurePolicy(testFailurePolicy())
				}
				e.onStickyRead(func(*redis.Client) stickyReadHook {
					return func(context.Context) error { return errors.New("connection refused") }
				})
				status, _ := e.send()
				if got := status(); got != http.StatusServiceUnavailable {
					t.Fatalf("status %d, want 503", got)
				}
				if rec := e.record(); rec.Success || rec.StatusCode != http.StatusServiceUnavailable ||
					rec.ErrorMessage != "sticky store unavailable" || rec.Attempts != 0 {
					t.Fatalf("record %+v", rec)
				}
				if n := e.calls(); n != 0 {
					t.Fatalf("%d upstream calls", n)
				}
				e.assertBindingKept()
			})

			t.Run(transport+"/client gone/"+name, func(t *testing.T) {
				e := open(t)
				if policy {
					e.setFailurePolicy(testFailurePolicy())
				}
				reading := make(chan struct{})
				e.onStickyRead(func(*redis.Client) stickyReadHook {
					return func(ctx context.Context) error {
						close(reading)
						<-ctx.Done()
						// A reply on the wire outlasts the context, so the read
						// may end with an error of its own.
						return errors.New("i/o timeout")
					}
				})
				_, leave := e.send()
				<-reading
				leave()
				rec := e.record()
				if rec.Success || rec.ErrorType != errTypeClientCanceled || rec.StatusCode != statusClientClosed || rec.Attempts != 0 {
					t.Fatalf("record %+v, want a canceled request", rec)
				}
				if n := e.calls(); n != 0 {
					t.Fatalf("%d upstream calls", n)
				}
				e.assertBindingKept()
			})
		}
	}
}
