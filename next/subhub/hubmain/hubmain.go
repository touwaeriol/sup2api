// Package hubmain is the main function every Hub shares: configuration, logging, Valkey, the singleton lease, the
// store, serving, and the shutdown of it all in order. A Hub adds what lies between its store and its HTTP API.
package hubmain

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/subhub/config"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	"github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
	"github.com/Sub2API-Devs/sup2api/next/subhub/store"
	"github.com/Sub2API-Devs/sup2api/next/subhub/valkey"
)

const (
	startupTimeout = 30 * time.Second
	cleanupTimeout = 20 * time.Second
)

// Config is a Hub's configuration, which embeds the shared one.
type Config interface{ Shared() *config.Config }

// Hub describes one Hub. All fields are required.
type Hub[C Config] struct {
	Identity   hubcore.HubIdentity
	LoadConfig func() (C, error)
	// Start brings up what is specific to the Hub on top of rt and returns what to serve. It registers every part it
	// started with rt.OnShutdown, also when it fails afterwards. ctx bounds the start only.
	Start func(ctx context.Context, rt *Runtime, cfg C) (Service, error)
}

// Service is a started Hub.
type Service struct {
	Handler  http.Handler
	LogAttrs []any // added to the "listening" log line
}

// Runtime is what a Hub is started on.
type Runtime struct {
	Log    *slog.Logger
	Cipher *crypto.Cipher
	Valkey *valkey.Client

	cfg     *config.Config
	closers []httpapi.Closer // latest start first
	lease   *valkey.SingletonLeaseGuard
}

// Main runs h until it is told to stop. It exits the process with status 1 after an error.
func Main[C Config](h Hub[C]) {
	log := newLogger(slog.LevelInfo)
	cfg, err := h.LoadConfig()
	if err == nil {
		log = newLogger(config.ParseLogLevel(cfg.Shared().LogLevel))
		proc := httpapi.NewProcess()
		err = run(proc, h, cfg, log)
		proc.Stop()
	}
	if err != nil {
		log.Error(h.Identity.ServiceName+" exited with error", "error", err.Error())
		os.Exit(1)
	}
}

func newLogger(level slog.Level) *slog.Logger {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(log)
	return log
}

func run[C Config](proc *httpapi.Process, h Hub[C], cfg C, log *slog.Logger) error {
	ctx, cancel := context.WithTimeout(context.Background(), startupTimeout)
	defer cancel()
	rt := &Runtime{Log: log, cfg: cfg.Shared()}
	service, err := start(ctx, proc, rt, h, cfg)
	if err != nil {
		rt.abort()
		return err
	}
	return httpapi.RunServer(proc, httpapi.RunOptions{
		ServiceName: h.Identity.ServiceName,
		Addr:        rt.cfg.ListenAddr,
		Handler:     httpapi.LimitInflightBodies(service.Handler, rt.cfg),
		Logger:      log,
		LogAttrs:    append([]any{"revision", hubcore.Revision, "schema", rt.cfg.DBSchema}, service.LogAttrs...),
		Closers:     rt.closers,
		Lease:       rt.lease,
		Valkey:      rt.Valkey,
	})
}

func start[C Config](ctx context.Context, proc *httpapi.Process, rt *Runtime, h Hub[C], cfg C) (Service, error) {
	var err error
	if rt.Cipher, err = crypto.NewCipher(rt.cfg.MasterKey); err != nil {
		return Service{}, err
	}
	if rt.Valkey, err = valkey.OpenFromConfig(rt.cfg); err != nil {
		return Service{}, err
	}
	if err := rt.Valkey.Ping(ctx); err != nil {
		return Service{}, hubcore.WrapConnError("valkey ping failed", err, rt.cfg.RedisURL)
	}
	if rt.lease, err = httpapi.AcquireSingletonLease(ctx, proc, rt.Valkey, rt.cfg, rt.Log); err != nil {
		return Service{}, err
	}
	return h.Start(ctx, rt, cfg)
}

// OnShutdown registers a shutdown step. The parts started last are closed first.
func (rt *Runtime) OnShutdown(name string, closeFn func(ctx context.Context) error) {
	rt.closers = slices.Insert(rt.closers, 0, httpapi.Closer{Name: name, Close: closeFn})
}

// UseStore brings a store the Hub has opened into service and closes it at the end.
func (rt *Runtime) UseStore(ctx context.Context, st *store.BaseStore) error {
	rt.OnShutdown("store", func(context.Context) error { return st.Close() })
	return httpapi.BootstrapStore(ctx, st, rt.cfg, rt.Log)
}

// abort closes what a failed start has left running, in the order of a regular shutdown.
func (rt *Runtime) abort() {
	ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
	defer cancel()
	for _, c := range rt.closers {
		if err := c.Close(ctx); err != nil {
			rt.Log.Warn("cleanup after a failed start", "step", c.Name, "error", err.Error())
		}
	}
	if rt.lease != nil {
		_ = rt.lease.Release(ctx)
	}
	if rt.Valkey != nil {
		_ = rt.Valkey.Close()
	}
}
