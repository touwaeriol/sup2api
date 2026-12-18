// Package clibridge supervises a plugin-bundled helper CLI process (`<bin> serve`)
// inside a plugin granted "exec" and "net" permissions, exposing its local
// Unix domain socket (or loopback TCP fallback) to the host via
// pluginv1.UpstreamTransport.
package clibridge

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/protobuf/proto"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/protocol"
)

const (
	startupTimeout    = 10 * time.Second
	respawnBaseDelay  = 250 * time.Millisecond
	respawnMaxDelay   = 5 * time.Second
	healthyUptime     = 5 * time.Second
	unhealthyFailures = 3
)

// baseInheritedEnv lists the minimal OS and TLS variables safe for a helper CLI
// subprocess to inherit.
var baseInheritedEnv = []string{
	"PATH", "PATHEXT", "HOME", "USER", "USERPROFILE",
	"APPDATA", "LOCALAPPDATA", "SYSTEMROOT", "WINDIR", "COMSPEC",
	"TEMP", "TMP", "TMPDIR", "LANG", "LC_ALL", "TZ",
	"SSL_CERT_FILE", "SSL_CERT_DIR",
	"CODEX_CA_CERTIFICATE", "GROK_EXTRA_CA_BUNDLE",
}

// Config configures a supervised CLI transport helper process.
type Config struct {
	// Label is a short human-readable identifier for logs (e.g. "codex", "grok").
	Label string
	// BinaryName is the executable base name without OS suffix (e.g. "sub2api-codex-cli").
	BinaryName string
	// ArgsPrefix overrides the default subcommand ("serve") in unit tests.
	ArgsPrefix []string
	// EnvOverride is an optional environment variable overriding the binary path.
	EnvOverride string
	// BridgeTokenEnv is the environment variable carrying the per-instance bridge token.
	BridgeTokenEnv string
	// ExtraInheritedEnv lists extra environment variables passed to the helper.
	ExtraInheritedEnv []string
	// Zstd optionally declares request-body Zstandard compression rules for the host.
	Zstd *pluginv1.ZstdCompressionRule
	// WebSocket reports that the helper serves the WebSocket upgrade GET /ws
	// (CONTRACTS §157): the host then sends the plugin's outbound WebSocket
	// handshakes through it and counts the plugin's WebSocket endpoints as
	// served natively. Leave it off for a helper without /ws.
	WebSocket bool
	// Logger receives helper lifecycle and stderr logs (optional).
	Logger *slog.Logger
}

// WithWebSocket returns a copy of c reporting that the helper serves the
// WebSocket upgrade GET /ws (Config.WebSocket).
func (c Config) WithWebSocket() Config {
	c.WebSocket = true
	return c
}

type readyBanner struct {
	Network string `json:"network"`
	Addr    string `json:"addr"`
	Version string `json:"version"`
}

// logStderr forwards one stderr line of the helper: a warning
// ("warning: ..." or "<BinaryName>: warning: ...") at Warn, so that it shows
// at the core's usual level, anything else at Debug.
func (b *Bridge) logStderr(line string) {
	level := slog.LevelDebug
	if strings.HasPrefix(strings.TrimPrefix(line, b.cfg.BinaryName+": "), "warning:") {
		level = slog.LevelWarn
	}
	b.log.Log(context.Background(), level, b.cfg.BinaryName, "stderr", line)
}

// Bridge manages one persistent helper CLI subprocess for the lifetime of a
// plugin instance. All methods on *Bridge are nil-safe.
type Bridge struct {
	cfg       Config
	log       *slog.Logger
	binPath   string
	token     string
	sockPath  string
	transport atomic.Pointer[pluginv1.UpstreamTransport]

	stopCtx    context.Context
	stopCancel context.CancelFunc
	respawnWG  sync.WaitGroup

	mu               sync.Mutex
	closed           bool
	cmd              *exec.Cmd
	stdin            io.WriteCloser
	procDone         chan struct{}
	startedAt        time.Time
	minHealthyUptime time.Duration
	failures         int
	lastErrMsg       string
}

// MaybeStart starts the helper CLI bridge when the host granted "exec"
// (indicated by SUB2API_PLUGIN_BIN_DIR) or when an explicit binary override is
// set. In unit-test environments without "exec" (such as pluginsdktest.FakeHost),
// it returns (nil, nil) without spawning any subprocess.
func MaybeStart(ctx context.Context, cfg Config) (*Bridge, error) {
	binDir := strings.TrimSpace(os.Getenv(protocol.EnvExecBinDir))
	explicit := ""
	if cfg.EnvOverride != "" {
		explicit = strings.TrimSpace(os.Getenv(cfg.EnvOverride))
	}
	if binDir == "" && explicit == "" {
		return nil, nil
	}
	return Start(ctx, cfg)
}

// Start resolves the helper binary, spawns `<binary> serve`, waits for its
// ready banner, and keeps it supervised until Close is called.
func Start(ctx context.Context, cfg Config) (*Bridge, error) {
	if cfg.Label == "" {
		cfg.Label = cfg.BinaryName
	}
	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	binPath, err := ResolveBinary(cfg)
	if err != nil {
		return nil, err
	}
	var rawTok [32]byte
	_, _ = rand.Read(rawTok[:])

	stopCtx, stopCancel := context.WithCancel(context.Background())
	b := &Bridge{
		cfg:        cfg,
		log:        log,
		binPath:    binPath,
		token:      hex.EncodeToString(rawTok[:]),
		sockPath:   preferredUnixSocket(cfg.Label),
		stopCtx:    stopCtx,
		stopCancel: stopCancel,
	}

	banner, err := b.spawnOnce(ctx, b.sockPath)
	if err != nil {
		stopCancel()
		return nil, err
	}
	netKind := banner.Network
	if netKind == "" {
		if b.sockPath != "" {
			netKind = "unix"
		} else {
			netKind = "tcp"
		}
	}
	b.transport.Store(&pluginv1.UpstreamTransport{
		Network:   netKind,
		Address:   banner.Addr,
		Token:     b.token,
		Zstd:      cfg.Zstd,
		Websocket: cfg.WebSocket,
	})
	if b.sockPath != "" {
		b.respawnWG.Add(1)
		go func() {
			defer b.respawnWG.Done()
			b.watchUnixRespawn()
		}()
	}
	return b, nil
}

// UpstreamTransport returns the transport descriptor reported in InitHostResponse.
func (b *Bridge) UpstreamTransport() *pluginv1.UpstreamTransport {
	if b == nil {
		return nil
	}
	return b.transport.Load()
}

// SetWebSocket switches whether the host sends the plugin's WebSocket
// handshakes to the helper's GET /ws (CONTRACTS §157.1), for a setting the
// administrator can change at run time: call it from Configurer.Configure,
// and the SDK reports the value in that Configure's response
// (ConfigureResponse.upstream_websocket). It starts as Config.WebSocket.
func (b *Bridge) SetWebSocket(on bool) {
	if b == nil {
		return
	}
	cur := b.transport.Load()
	if cur == nil || cur.GetWebsocket() == on {
		return
	}
	next := proto.Clone(cur).(*pluginv1.UpstreamTransport)
	next.Websocket = on
	b.transport.Store(next)
}

// Health reports whether the supervised helper process is alive. On TCP
// fallback (where the random port cannot be rebound at the same address after
// exit) or when Unix socket respawn fails repeatedly, returning Healthy=false
// lets the host's health supervisor restart the plugin instance cleanly.
func (b *Bridge) Health(_ context.Context) (*pluginv1.HealthResponse, error) {
	if b == nil {
		return &pluginv1.HealthResponse{Healthy: true}, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return &pluginv1.HealthResponse{Healthy: false, Message: b.cfg.Label + " helper bridge is closed"}, nil
	}
	alive := b.procDone != nil && !isClosedChan(b.procDone)
	if b.sockPath == "" {
		if !alive {
			return &pluginv1.HealthResponse{Healthy: false, Message: b.cfg.Label + " helper CLI exited"}, nil
		}
		return &pluginv1.HealthResponse{Healthy: true}, nil
	}
	if !alive && b.failures >= unhealthyFailures {
		msg := b.cfg.Label + " helper CLI failed to respawn"
		if b.lastErrMsg != "" {
			msg += ": " + b.lastErrMsg
		}
		return &pluginv1.HealthResponse{Healthy: false, Message: msg}, nil
	}
	return &pluginv1.HealthResponse{Healthy: true}, nil
}

// Close terminates the helper subprocess, waits for supervision to exit, and
// removes its Unix socket.
func (b *Bridge) Close() error {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil
	}
	b.closed = true
	b.stopCancel()
	cmd, stdin, done := b.cmd, b.stdin, b.procDone
	b.cmd, b.stdin, b.procDone = nil, nil, nil
	b.mu.Unlock()

	terminateProc(cmd, stdin, done)
	b.respawnWG.Wait()

	b.mu.Lock()
	cmd2, stdin2, done2 := b.cmd, b.stdin, b.procDone
	b.cmd, b.stdin, b.procDone = nil, nil, nil
	b.mu.Unlock()
	terminateProc(cmd2, stdin2, done2)

	if ut := b.transport.Load(); ut != nil && ut.GetNetwork() == "unix" {
		_ = os.Remove(ut.GetAddress())
	}
	return nil
}

func terminateProc(cmd *exec.Cmd, stdin io.WriteCloser, done chan struct{}) {
	if stdin != nil {
		_ = stdin.Close()
	}
	if done == nil {
		return
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		if cmd != nil && cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		<-done
	}
}

func isClosedChan(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func preferredUnixSocket(label string) string {
	if runtime.GOOS == "windows" {
		return ""
	}
	dir := strings.TrimSpace(os.Getenv("PLUGIN_UNIX_SOCKET_DIR"))
	if dir == "" {
		return ""
	}
	safe := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, strings.ToLower(label))
	if safe == "" {
		safe = "cli"
	}
	return filepath.Join(dir, safe+".sock")
}

func (b *Bridge) buildArgs(sockPath string) []string {
	prefix := b.cfg.ArgsPrefix
	if len(prefix) == 0 {
		prefix = []string{"serve"}
	}
	args := make([]string, 0, len(prefix)+2)
	args = append(args, prefix...)
	if sockPath != "" {
		_ = os.Remove(sockPath)
		return append(args, "--unix", sockPath)
	}
	return append(args, "--bind", "127.0.0.1:0")
}

func (b *Bridge) spawnOnce(ctx context.Context, sockPath string) (readyBanner, error) {
	cmd := exec.Command(b.binPath, b.buildArgs(sockPath)...)
	cmd.Env = childEnvironment(os.Environ(), b.cfg.ExtraInheritedEnv, b.cfg.BridgeTokenEnv, b.token)

	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		return readyBanner{}, fmt.Errorf("open %s stdin: %w", b.cfg.Label, err)
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdinPipe.Close()
		return readyBanner{}, fmt.Errorf("open %s stdout: %w", b.cfg.Label, err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		_ = stdinPipe.Close()
		_ = stdoutPipe.Close()
		return readyBanner{}, fmt.Errorf("open %s stderr: %w", b.cfg.Label, err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdinPipe.Close()
		_ = stdoutPipe.Close()
		_ = stderrPipe.Close()
		return readyBanner{}, fmt.Errorf("start %s helper %q: %w", b.cfg.Label, b.binPath, err)
	}

	done := make(chan struct{})
	var pipeWG sync.WaitGroup
	pipeWG.Add(2)

	var stderrTail strings.Builder
	var stderrMu sync.Mutex
	go func() {
		defer pipeWG.Done()
		sc := bufio.NewScanner(stderrPipe)
		sc.Buffer(make([]byte, 0, 4096), 64*1024)
		for sc.Scan() {
			line := sc.Text()
			stderrMu.Lock()
			if stderrTail.Len() < 4096 {
				stderrTail.WriteString(line)
				stderrTail.WriteByte('\n')
			}
			stderrMu.Unlock()
			b.logStderr(line)
		}
	}()

	type bannerRes struct {
		banner readyBanner
		err    error
	}
	readyCh := make(chan bannerRes, 1)
	go func() {
		defer pipeWG.Done()
		rd := bufio.NewReader(stdoutPipe)
		line, rErr := rd.ReadBytes('\n')
		if rErr != nil {
			readyCh <- bannerRes{err: fmt.Errorf("read %s ready banner: %w", b.cfg.Label, rErr)}
			return
		}
		var bn readyBanner
		if jErr := json.Unmarshal(line, &bn); jErr != nil || strings.TrimSpace(bn.Addr) == "" {
			readyCh <- bannerRes{err: fmt.Errorf("invalid %s ready banner %q: %v", b.cfg.Label, strings.TrimSpace(string(line)), jErr)}
			_, _ = io.Copy(io.Discard, rd)
			return
		}
		readyCh <- bannerRes{banner: bn}
		_, _ = io.Copy(io.Discard, rd)
	}()

	// Wait on pipes before cmd.Wait() as required by os/exec.StdoutPipe/StderrPipe.
	go func() {
		pipeWG.Wait()
		_ = cmd.Wait()
		close(done)
	}()

	waitCtx, cancel := context.WithTimeout(ctx, startupTimeout)
	defer cancel()

	select {
	case res := <-readyCh:
		if res.err != nil {
			_ = stdinPipe.Close()
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			<-done
			stderrMu.Lock()
			tail := strings.TrimSpace(stderrTail.String())
			stderrMu.Unlock()
			if tail != "" {
				return readyBanner{}, fmt.Errorf("%w (stderr: %s)", res.err, tail)
			}
			return readyBanner{}, res.err
		}
		b.mu.Lock()
		if b.closed {
			b.mu.Unlock()
			terminateProc(cmd, stdinPipe, done)
			return readyBanner{}, errors.New("bridge closed during startup")
		}
		b.cmd, b.stdin, b.procDone = cmd, stdinPipe, done
		b.startedAt = time.Now()
		b.failures = 0
		b.lastErrMsg = ""
		b.mu.Unlock()
		return res.banner, nil
	case <-waitCtx.Done():
		_ = stdinPipe.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		<-done
		return readyBanner{}, fmt.Errorf("timed out waiting for %s helper startup: %w", b.cfg.Label, waitCtx.Err())
	}
}

func (b *Bridge) healthyUptimeThreshold() time.Duration {
	if b.minHealthyUptime > 0 {
		return b.minHealthyUptime
	}
	return healthyUptime
}

func (b *Bridge) watchUnixRespawn() {
	backoff := respawnBaseDelay
	for {
		b.mu.Lock()
		done := b.procDone
		startedAt := b.startedAt
		closed := b.closed
		threshold := b.healthyUptimeThreshold()
		b.mu.Unlock()
		if closed {
			return
		}
		var waitDelay time.Duration
		if done != nil {
			select {
			case <-b.stopCtx.Done():
				return
			case <-done:
			}
			uptime := time.Since(startedAt)
			b.mu.Lock()
			if b.procDone == done {
				b.procDone = nil
			}
			b.mu.Unlock()
			if !startedAt.IsZero() && uptime >= threshold {
				waitDelay = 0
				backoff = respawnBaseDelay
			} else {
				waitDelay = backoff
				backoff = min(backoff*2, respawnMaxDelay)
			}
		} else {
			waitDelay = backoff
			backoff = min(backoff*2, respawnMaxDelay)
		}

		if waitDelay > 0 {
			timer := time.NewTimer(waitDelay)
			select {
			case <-b.stopCtx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		} else if b.stopCtx.Err() != nil {
			return
		}

		if _, err := b.spawnOnce(b.stopCtx, b.sockPath); err != nil {
			if b.stopCtx.Err() != nil {
				return
			}
			b.mu.Lock()
			b.failures++
			b.lastErrMsg = err.Error()
			failures := b.failures
			b.mu.Unlock()
			b.log.Warn("respawn helper CLI failed", "helper", b.cfg.BinaryName, "failures", failures, "err", err)
			continue
		}
	}
}

// ResolveBinary locates the helper binary in order:
//  1. Explicit Config.EnvOverride environment variable (fails fast if missing)
//  2. Host-extracted binary directory SUB2API_PLUGIN_BIN_DIR (strict: never falls
//     back to host PATH when managed by the host)
//  3. Directory of the running plugin executable or system PATH (unmanaged local dev)
func ResolveBinary(cfg Config) (string, error) {
	binName := cfg.BinaryName
	if runtime.GOOS == "windows" && !strings.HasSuffix(strings.ToLower(binName), ".exe") {
		binName += ".exe"
	}
	if cfg.EnvOverride != "" {
		if explicit := strings.TrimSpace(os.Getenv(cfg.EnvOverride)); explicit != "" {
			if !isRegularFile(explicit) {
				return "", fmt.Errorf("%s helper binary %q (%s) not found", cfg.Label, explicit, cfg.EnvOverride)
			}
			return explicit, nil
		}
	}
	if binDir := strings.TrimSpace(os.Getenv(protocol.EnvExecBinDir)); binDir != "" {
		cand := filepath.Join(binDir, binName)
		if !isRegularFile(cand) {
			return "", fmt.Errorf("%s helper binary %q not found in %s", cfg.Label, binName, protocol.EnvExecBinDir)
		}
		return cand, nil
	}
	if exe, err := os.Executable(); err == nil && exe != "" {
		cand := filepath.Join(filepath.Dir(exe), binName)
		if isRegularFile(cand) {
			return cand, nil
		}
	}
	if found, err := exec.LookPath(binName); err == nil && found != "" {
		return found, nil
	}
	return "", fmt.Errorf("%s helper binary %q not found", cfg.Label, binName)
}

func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func childEnvironment(hostEnv, extraKeys []string, tokenKey, tokenVal string) []string {
	allowed := make(map[string]struct{}, len(baseInheritedEnv)+len(extraKeys))
	for _, k := range baseInheritedEnv {
		allowed[strings.ToUpper(k)] = struct{}{}
	}
	for _, k := range extraKeys {
		allowed[strings.ToUpper(k)] = struct{}{}
	}
	tokenUpper := strings.ToUpper(tokenKey)
	out := make([]string, 0, len(allowed)+1)
	for _, kv := range hostEnv {
		key, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		upper := strings.ToUpper(key)
		if upper == tokenUpper {
			continue
		}
		if _, keep := allowed[upper]; keep {
			out = append(out, kv)
		}
	}
	if tokenKey != "" {
		out = append(out, tokenKey+"="+tokenVal)
	}
	return out
}
