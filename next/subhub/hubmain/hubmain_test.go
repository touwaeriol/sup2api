package hubmain

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"

	"github.com/Sub2API-Devs/sup2api/next/subhub/config"
	"github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

type testConfig struct{ *config.Config }

func testHub(t *testing.T) (*miniredis.Miniredis, testConfig, hubcore.HubIdentity) {
	t.Helper()
	mr := miniredis.RunT(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	id := hubcore.HubIdentity{
		Key: "acme", ServiceName: "acme-hub", EnvPrefix: "ACME_HUB_", DefaultAddr: ":18900", DefaultSchema: "acme_hub",
		MigrateLock: "acme-hub:migrate", AADNamespace: "acme-hub", AccountTable: "accounts", RedisPrefix: "achub:", LeaseKey: "achub:lease",
		AdminKeyPrefix: "ach_adm_", AccountKeyPrefix: "ach_ak_", HeaderPrefix: "X-Acme-Hub-", GatewaySigV2Tag: "acme-hub-gw-v2",
	}
	env := map[string]string{
		"DATABASE_URL": "postgres://127.0.0.1:1/x", "REDIS_URL": "redis://" + mr.Addr(), "ACME_HUB_LISTEN_ADDR": addr,
		"ACME_HUB_MASTER_KEY": "synthetic-hubmain-master-key", "ACME_HUB_ADMIN_PASSWORD": "synthetic-pass",
	}
	cfg, err := config.FromLookup(id, func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	return mr, testConfig{cfg}, id
}

func TestRunServesAndClosesInReverseOrder(t *testing.T) {
	for _, failed := range []bool{false, true} {
		mr, cfg, id := testHub(t)
		broken := errors.New("the engine did not start")
		var order []string
		hub := Hub[testConfig]{Identity: id, Start: func(_ context.Context, rt *Runtime, _ testConfig) (Service, error) {
			if len(mr.DB(cfg.RedisDB).Keys()) == 0 {
				t.Error("started without the lease")
			}
			for _, name := range []string{"store", "engine", "api"} {
				rt.OnShutdown(name, func(context.Context) error {
					order = append(order, name)
					if err := rt.Valkey.Ping(t.Context()); err != nil {
						t.Errorf("%s: Valkey was closed first", name)
					}
					return nil
				})
			}
			if failed {
				return Service{}, broken
			}
			return Service{Handler: http.NotFoundHandler()}, nil
		}}
		proc := httpapi.NewProcess()
		done := make(chan error, 1)
		go func() { done <- run(proc, hub, cfg, slog.New(slog.DiscardHandler)) }()
		if !failed {
			waitForServer(t, cfg.ListenAddr)
			proc.Stop()
		}
		err := <-done
		proc.Stop()
		if failed != errors.Is(err, broken) || (!failed && err != nil) {
			t.Errorf("failed=%v: run = %v", failed, err)
		}
		if !slices.Equal(order, []string{"api", "engine", "store"}) {
			t.Errorf("failed=%v: closed in order %v", failed, order)
		}
		if keys := mr.DB(cfg.RedisDB).Keys(); len(keys) != 0 {
			t.Errorf("failed=%v: the lease was kept: %v", failed, keys)
		}
	}
}

func TestListeningLogNamesTheRevision(t *testing.T) {
	built := hubcore.Revision
	t.Cleanup(func() { hubcore.Revision = built })
	for _, revision := range []string{built, "0123abcd"} {
		hubcore.Revision = revision
		_, cfg, id := testHub(t)
		hub := Hub[testConfig]{Identity: id, Start: func(context.Context, *Runtime, testConfig) (Service, error) {
			return Service{Handler: http.NotFoundHandler()}, nil
		}}
		proc := httpapi.NewProcess()
		var log bytes.Buffer
		done := make(chan error, 1)
		go func() { done <- run(proc, hub, cfg, slog.New(slog.NewJSONHandler(&log, nil))) }()
		waitForServer(t, cfg.ListenAddr)
		proc.Stop()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		var line struct{ Msg, Revision, Schema string }
		for raw := range bytes.Lines(log.Bytes()) {
			if err := json.Unmarshal(raw, &line); err != nil {
				t.Fatal(err)
			}
			if line.Msg == "acme-hub listening" {
				break
			}
		}
		if line.Msg != "acme-hub listening" || line.Revision != revision || line.Schema != "acme_hub" {
			t.Errorf("revision %q: log = %s", revision, log.String())
		}
	}
}

func waitForServer(t *testing.T, addr string) {
	t.Helper()
	for range 200 {
		resp, err := http.Get("http://" + addr)
		if err == nil {
			_ = resp.Body.Close()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the server never answered")
}
