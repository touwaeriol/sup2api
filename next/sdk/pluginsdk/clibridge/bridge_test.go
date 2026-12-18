package clibridge

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
)

func TestHelperProcess(t *testing.T) {
	mode := os.Getenv("CLIBRIDGE_TEST_HELPER_MODE")
	if mode == "" {
		return
	}
	switch mode {
	case "crash":
		_, _ = fmt.Fprintln(os.Stderr, "simulated helper crash detail")
		os.Exit(2)
	case "serve":
		var network, addr string
		for i := 0; i < len(os.Args); i++ {
			switch os.Args[i] {
			case "--unix":
				if i+1 < len(os.Args) {
					network = "unix"
					addr = os.Args[i+1]
				}
			case "--bind":
				if i+1 < len(os.Args) {
					ln, err := net.Listen("tcp", os.Args[i+1])
					if err != nil {
						os.Exit(1)
					}
					defer ln.Close()
					network = "tcp"
					addr = ln.Addr().String()
				}
			}
		}
		_ = json.NewEncoder(os.Stdout).Encode(readyBanner{Network: network, Addr: addr, Version: "1.0.0-test"})
		if os.Getenv("CLIBRIDGE_TEST_EXIT_SOON") == "1" {
			time.Sleep(80 * time.Millisecond)
			os.Exit(0)
		}
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}
}

func TestMaybeStartReturnsNilWithoutExecEnv(t *testing.T) {
	t.Setenv(protocol.EnvExecBinDir, "")
	t.Setenv("TEST_CLI_OVERRIDE", "")

	b, err := MaybeStart(context.Background(), Config{
		Label:       "demo",
		BinaryName:  "nonexistent-helper-cli",
		EnvOverride: "TEST_CLI_OVERRIDE",
	})
	if err != nil {
		t.Fatalf("MaybeStart error: %v", err)
	}
	if b != nil || b.UpstreamTransport() != nil {
		t.Fatalf("expected nil bridge when %s is unset", protocol.EnvExecBinDir)
	}
	h, err := b.Health(context.Background())
	if err != nil || !h.GetHealthy() {
		t.Fatalf("expected nil bridge Health=true, got %+v %v", h, err)
	}
	if err := b.Close(); err != nil {
		t.Fatalf("nil bridge Close: %v", err)
	}
}

func TestChildEnvironmentStripsSecretsAndInjectsToken(t *testing.T) {
	hostEnv := []string{
		"PATH=/usr/bin",
		"SSL_CERT_FILE=/etc/ssl/cert.pem",
		"SUB2API_MASTER_KEY=super-secret",
		"DATABASE_URL=postgres://secret",
		"CUSTOM_CA=/tmp/ca.pem",
		"DEMO_BRIDGE_TOKEN=spoofed",
	}
	got := childEnvironment(hostEnv, []string{"CUSTOM_CA"}, "DEMO_BRIDGE_TOKEN", "real-token")
	joined := strings.Join(got, "\n")
	if strings.Contains(joined, "SUB2API_MASTER_KEY") || strings.Contains(joined, "DATABASE_URL") || strings.Contains(joined, "spoofed") {
		t.Fatalf("secret leaked into child env: %q", joined)
	}
	if !strings.Contains(joined, "DEMO_BRIDGE_TOKEN=real-token") || !strings.Contains(joined, "CUSTOM_CA=/tmp/ca.pem") {
		t.Fatalf("missing expected env vars in: %q", joined)
	}
}

func TestPreferredUnixSocketSanitizesLabel(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PLUGIN_UNIX_SOCKET_DIR", dir)
	got := preferredUnixSocket("Codex/CLI")
	if runtime.GOOS == "windows" {
		if got != "" {
			t.Fatalf("expected empty unix socket on windows, got %q", got)
		}
		return
	}
	want := filepath.Join(dir, "codex-cli.sock")
	if got != want {
		t.Fatalf("preferredUnixSocket = %q, want %q", got, want)
	}
}

func TestResolveBinaryStrictInManagedBinDir(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(protocol.EnvExecBinDir, dir)
	// Even if "go" exists in PATH, managed SUB2API_PLUGIN_BIN_DIR must NOT fall back to PATH.
	if _, err := ResolveBinary(Config{Label: "demo", BinaryName: "go"}); err == nil {
		t.Fatal("expected error when helper is absent from SUB2API_PLUGIN_BIN_DIR")
	}
}

func TestStartCrashStderrAndTCPHealthLifecycle(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PLUGIN_UNIX_SOCKET_DIR", "")
	t.Setenv("TEST_HELPER_BIN", exe)

	// 1. Crash on startup captures stderr detail without race.
	t.Setenv("CLIBRIDGE_TEST_HELPER_MODE", "crash")
	_, err = Start(context.Background(), Config{
		Label:             "demo",
		BinaryName:        "test",
		ArgsPrefix:        []string{"-test.run=^TestHelperProcess$", "--", "serve"},
		EnvOverride:       "TEST_HELPER_BIN",
		BridgeTokenEnv:    "DEMO_TOK",
		ExtraInheritedEnv: []string{"CLIBRIDGE_TEST_HELPER_MODE"},
	})
	if err == nil || !strings.Contains(err.Error(), "simulated helper crash detail") {
		t.Fatalf("expected stderr detail on crash, got %v", err)
	}

	// 2. TCP serve starts healthy, then reports Healthy=false after process exit.
	t.Setenv("CLIBRIDGE_TEST_HELPER_MODE", "serve")
	t.Setenv("CLIBRIDGE_TEST_EXIT_SOON", "1")
	b, err := Start(context.Background(), Config{
		Label:             "demo",
		BinaryName:        "test",
		ArgsPrefix:        []string{"-test.run=^TestHelperProcess$", "--", "serve"},
		EnvOverride:       "TEST_HELPER_BIN",
		BridgeTokenEnv:    "DEMO_TOK",
		ExtraInheritedEnv: []string{"CLIBRIDGE_TEST_HELPER_MODE", "CLIBRIDGE_TEST_EXIT_SOON"},
	}.WithWebSocket())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer b.Close()

	if ut := b.UpstreamTransport(); ut == nil || ut.GetNetwork() != "tcp" || ut.GetAddress() == "" || !ut.GetWebsocket() {
		t.Fatalf("unexpected transport: %+v", ut)
	}

	deadline := time.Now().Add(3 * time.Second)
	for {
		h, _ := b.Health(context.Background())
		if !h.GetHealthy() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("expected TCP bridge Health=false after helper exit")
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func TestWatchUnixRespawnImmediateAfterHealthyUptimeAndBackoffOnRapidCrash(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	sockPath := filepath.Join(t.TempDir(), "demo.sock")
	t.Setenv("TEST_HELPER_BIN", exe)
	t.Setenv("CLIBRIDGE_TEST_HELPER_MODE", "serve")
	t.Setenv("CLIBRIDGE_TEST_EXIT_SOON", "")

	stopCtx, stopCancel := context.WithCancel(context.Background())
	b := &Bridge{
		cfg: Config{
			Label:             "demo",
			BinaryName:        "test",
			ArgsPrefix:        []string{"-test.run=^TestHelperProcess$", "--", "serve"},
			EnvOverride:       "TEST_HELPER_BIN",
			BridgeTokenEnv:    "DEMO_TOK",
			ExtraInheritedEnv: []string{"CLIBRIDGE_TEST_HELPER_MODE", "CLIBRIDGE_TEST_EXIT_SOON"},
		},
		binPath:          exe,
		token:            "tok",
		sockPath:         sockPath,
		stopCtx:          stopCtx,
		stopCancel:       stopCancel,
		minHealthyUptime: 100 * time.Millisecond,
		log:              slog.New(slog.DiscardHandler),
	}
	defer b.Close()

	if _, err := b.spawnOnce(context.Background(), sockPath); err != nil {
		t.Fatalf("initial spawnOnce: %v", err)
	}
	b.respawnWG.Add(1)
	go func() {
		defer b.respawnWG.Done()
		b.watchUnixRespawn()
	}()

	// Let helper run past minHealthyUptime (100ms), then kill it: respawn must be immediate (<< 250ms).
	time.Sleep(130 * time.Millisecond)
	b.mu.Lock()
	firstDone := b.procDone
	firstCmd := b.cmd
	b.mu.Unlock()
	killAt := time.Now()
	_ = firstCmd.Process.Kill()
	<-firstDone

	deadline := time.Now().Add(200 * time.Millisecond)
	for {
		b.mu.Lock()
		alive := b.procDone != nil && !isClosedChan(b.procDone)
		b.mu.Unlock()
		if alive {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected immediate 0ms respawn after healthy uptime, took > %v", time.Since(killAt))
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Now kill immediately (< 100ms uptime): respawn must wait respawnBaseDelay (~250ms).
	b.mu.Lock()
	secondDone := b.procDone
	secondCmd := b.cmd
	b.mu.Unlock()
	rapidKillAt := time.Now()
	_ = secondCmd.Process.Kill()
	<-secondDone

	time.Sleep(80 * time.Millisecond)
	b.mu.Lock()
	premature := b.procDone != nil && !isClosedChan(b.procDone)
	b.mu.Unlock()
	if premature {
		t.Fatal("expected rapid crash (< healthyUptime) to wait respawnBaseDelay before respawning")
	}

	deadline = time.Now().Add(2 * time.Second)
	for {
		b.mu.Lock()
		alive := b.procDone != nil && !isClosedChan(b.procDone)
		b.mu.Unlock()
		if alive {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected respawn after backoff, elapsed=%v", time.Since(rapidKillAt))
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func TestWithWebSocket(t *testing.T) {
	base := Config{Label: "demo"}
	ws := base.WithWebSocket()
	if base.WebSocket {
		t.Fatal("WithWebSocket changed the receiver")
	}
	if !ws.WebSocket || ws.Label != "demo" {
		t.Fatalf("WithWebSocket = %+v", ws)
	}
}

func TestSetWebSocket(t *testing.T) {
	var none *Bridge
	none.SetWebSocket(true) // nil-safe
	b := &Bridge{}
	b.SetWebSocket(true) // no transport yet: nothing to switch
	if b.UpstreamTransport() != nil {
		t.Fatal("SetWebSocket made up a transport")
	}
	b.transport.Store(&pluginv1.UpstreamTransport{Network: "unix", Address: "/x.sock", Token: "t"})
	before := b.UpstreamTransport()
	b.SetWebSocket(true)
	if got := b.UpstreamTransport(); !got.GetWebsocket() || got.GetAddress() != "/x.sock" || before.GetWebsocket() {
		t.Fatalf("on: %v (descriptor handed out before: %v)", got, before)
	}
	b.SetWebSocket(false)
	if b.UpstreamTransport().GetWebsocket() {
		t.Fatal("off")
	}
}

// levelRecorder records the level of every record.
type levelRecorder struct{ levels []slog.Level }

func (r *levelRecorder) Enabled(context.Context, slog.Level) bool { return true }
func (r *levelRecorder) Handle(_ context.Context, rec slog.Record) error {
	r.levels = append(r.levels, rec.Level)
	return nil
}
func (r *levelRecorder) WithAttrs([]slog.Attr) slog.Handler { return r }
func (r *levelRecorder) WithGroup(string) slog.Handler      { return r }

// The helper's warnings reach the core's log at Warn, with or without the
// binary name before them; the rest of its stderr stays at Debug.
func TestStderrWarningsAtWarn(t *testing.T) {
	rec := &levelRecorder{}
	b := &Bridge{cfg: Config{BinaryName: "sub2api-codex-cli"}, log: slog.New(rec)}
	for line, want := range map[string]slog.Level{
		"sub2api-codex-cli: warning: shared state call failed": slog.LevelWarn,
		"warning: shared state CAS conflicts 3 in 60s":         slog.LevelWarn,
		"sub2api-codex-cli: listening on /run/codex.sock":      slog.LevelDebug,
		"other-cli: warning: not this helper's prefix":         slog.LevelDebug,
		"a line mentioning warning: later":                     slog.LevelDebug,
	} {
		rec.levels = nil
		b.logStderr(line)
		if len(rec.levels) != 1 || rec.levels[0] != want {
			t.Errorf("%q logged at %v, want %v", line, rec.levels, want)
		}
	}
}
