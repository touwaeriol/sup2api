// Package modelcheck is the model verification plugin: it probes the
// accounts of every plugin on their native dialogue protocol through a
// pluggable verifier (the first is Ikale's digital fingerprint), keeps the
// latest verdict of every (account, model) the rules pick, re-checks them on
// the platform's timer and can disable an account whose fingerprint does
// not match (CONTRACTS §163).
package modelcheck

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"

	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/verifier"
	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/verifier/ikale"
)

// Runtime task ids (host.Tasks, CONTRACTS §77.8) and the broadcast topic.
const (
	// JobPeriodic queues a verification of every target on the schedule
	// of the configuration.
	JobPeriodic = "periodic_verify"
	// JobManual verifies the (account, model) pairs in the running state;
	// it has no schedule and only runs what Enqueue submits.
	JobManual = "manual_verify"
	// TopicUpdated tells the other nodes the configuration or results changed.
	TopicUpdated = "updated"
	// TopicProbeCancel tells the node running an interactive probe to cancel it.
	TopicProbeCancel = "probe_cancel"
)

// taskTimeout bounds one run of either task: the longest a cluster job may
// run (manifest.MaxClusterJobTimeoutSec), so that a run starts as many
// verifications as it can before its window closes (runWindow).
const taskTimeout = time.Hour

// Plugin implements pluginsdk.HTTP, pluginsdk.JobRunner,
// pluginsdk.BroadcastHandler and pluginsdk.Initializer.
type Plugin struct {
	*pluginsdk.Router
	*pluginsdk.JobMux
	*pluginsdk.BroadcastMux

	host      pluginsdk.Host
	log       *slog.Logger
	now       func() time.Time
	pollEvery time.Duration
	// afterRunningRead runs in nextBatch between reading the running pairs
	// and skipping those in flight (tests: order a race; nil otherwise).
	afterRunningRead func()
	verifiers        *verifier.Registry
	tasksOf          func(pluginsdk.Host) pluginsdk.Tasks

	probeMu sync.Mutex
	probes  map[int64]context.CancelFunc
	probeWg sync.WaitGroup

	gateMu sync.Mutex
	gates  map[int64]*accountGate
}

// Option tunes New.
type Option func(*Plugin)

// WithVerifiers replaces the registered verifiers (tests).
func WithVerifiers(vs ...verifier.Verifier) Option {
	return func(p *Plugin) { p.verifiers = verifier.NewRegistry(vs...) }
}

// WithTasks replaces the host's runtime tasks (tests: the fake host has none).
func WithTasks(tasks func(pluginsdk.Host) pluginsdk.Tasks) Option {
	return func(p *Plugin) { p.tasksOf = tasks }
}

// WithClock replaces time.Now (tests).
func WithClock(now func() time.Time) Option {
	return func(p *Plugin) { p.now = now }
}

// WithPollInterval replaces pollInterval (tests).
func WithPollInterval(d time.Duration) Option {
	return func(p *Plugin) { p.pollEvery = d }
}

// New returns the plugin.
func New(opts ...Option) *Plugin {
	p := &Plugin{
		Router:       pluginsdk.NewRouter(),
		JobMux:       pluginsdk.NewJobMux(),
		BroadcastMux: pluginsdk.NewBroadcastMux(),
		log:          slog.Default(),
		now:          time.Now,
		pollEvery:    pollInterval,
		verifiers:    verifier.NewRegistry(ikale.New()),
		tasksOf:      func(h pluginsdk.Host) pluginsdk.Tasks { return h.Tasks() },
		probes:       map[int64]context.CancelFunc{},
		gates:        map[int64]*accountGate{},
	}
	for _, o := range opts {
		o(p)
	}
	p.routes()
	p.HandleJob(JobPeriodic, p.runPeriodic)
	p.HandleJob(JobManual, p.runManual)
	// Nothing is cached between requests: every route and job reads the
	// stored configuration and results, so there is nothing to reload.
	p.OnTopic(TopicUpdated, func(context.Context, pluginsdk.Broadcast) error { return nil })
	p.OnTopic(TopicProbeCancel, p.onProbeCancel)
	return p
}

// Init implements pluginsdk.Initializer: registers the runtime tasks the
// stored configuration asks for.
func (p *Plugin) Init(ctx context.Context, h pluginsdk.Host) error {
	p.host = h
	p.log = h.Logger()
	sctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	s, err := p.store(sctx)
	if err == nil {
		var cfg storedConfig
		if cfg, err = s.loadConfig(sctx); err == nil {
			err = p.syncTasks(sctx, cfg.Config)
		}
	}
	if err != nil {
		p.log.Warn("modelcheck: register the runtime tasks failed; they are registered on the next save", "error", err.Error())
	}
	return nil
}

func (p *Plugin) store(ctx context.Context) (store, error) {
	if p.host == nil {
		return store{}, pluginsdk.ErrHostNotReady
	}
	db, err := p.host.DB(ctx)
	if err != nil {
		return store{}, err
	}
	return store{db: db}, nil
}

func (p *Plugin) tasks() pluginsdk.Tasks { return p.tasksOf(p.host) }

// publish tells the other nodes something changed; best effort.
func (p *Plugin) publish(ctx context.Context) {
	if err := p.host.Publish(ctx, TopicUpdated, nil); err != nil {
		p.log.Warn("modelcheck: broadcast failed", "error", err.Error())
	}
}

// Shutdown implements pluginsdk.Shutdowner: cancels any interactive probes
// still in flight on this node and waits for them while ctx permits.
func (p *Plugin) Shutdown(ctx context.Context) error {
	p.cancelAllProbes()
	done := make(chan struct{})
	go func() {
		p.probeWg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
	return nil
}
