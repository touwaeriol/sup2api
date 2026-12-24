package gateway

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/shopspring/decimal"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

type admissionSpy struct {
	*fakeBalance
	calls  int
	record *core.UsageRecord
	err    error
}

func (s *admissionSpy) PreConsumeTokens(context.Context) (int64, error) { return 1234, nil }
func (s *admissionSpy) Precharge(_ context.Context, r *core.UsageRecord, _ decimal.Decimal) error {
	s.calls++
	s.record = r
	return s.err
}

type unimplementedEstimator struct {
	*fakePlatform
}

func (u *unimplementedEstimator) EstimateUsage(context.Context, *pluginv1.EstimateUsageRequest) (*pluginv1.UsageReport, error) {
	return nil, status.Error(codes.Unimplemented, "EstimateUsage not implemented")
}

func TestPrechargeBeforeUpstream(t *testing.T) {
	e := newEnv(t)
	spy := &admissionSpy{fakeBalance: e.balance, err: core.ErrInsufficientBalance}
	e.gw.d.Balance = spy
	r := e.messages(body(testModel, false))
	if r.status < 400 || spy.calls != 1 {
		t.Fatalf("response %d calls %d", r.status, spy.calls)
	}
	if spy.record.Tokens.Input < 1234 {
		t.Fatalf("floor not applied: %+v", spy.record.Tokens)
	}
	if len(e.up.keys()) != 0 || e.plat.buildCount() != 0 || len(e.accounts.lastTypes) != 0 {
		t.Fatal("denied precharge reached upstream or scheduling")
	}
	e.record()
}

// breakerGate is the billing gate with its circuit breaker (CONTRACTS
// §170): while open, admission answers core.ErrBillingUnavailable.
type breakerGate struct {
	*fakeBalance
	open atomic.Bool
}

func (g *breakerGate) CheckBalance(ctx context.Context, uid int64, overdraft *decimal.Decimal) (decimal.Decimal, error) {
	if g.open.Load() {
		return decimal.Zero, core.ErrBillingUnavailable
	}
	return g.fakeBalance.CheckBalance(ctx, uid, overdraft)
}

// balanceSpy answers balance and keeps what the estimate was judged on.
type balanceSpy struct {
	*fakeBalance
	balance decimal.Decimal
	reads   int
	judged  []decimal.Decimal
}

func (s *balanceSpy) CheckBalance(context.Context, int64, *decimal.Decimal) (decimal.Decimal, error) {
	s.reads++
	return s.balance, nil
}

func (s *balanceSpy) Precharge(_ context.Context, _ *core.UsageRecord, balance decimal.Decimal) error {
	s.judged = append(s.judged, balance)
	return nil
}

func TestEstimateIsJudgedOnTheBalanceRead(t *testing.T) {
	e := newEnv(t)
	spy := &balanceSpy{fakeBalance: e.balance, balance: decimal.NewFromInt(7)}
	e.gw.d.Balance = spy
	if r := e.messages(body(testModel, false)); r.status != http.StatusOK {
		t.Fatalf("response %d %s", r.status, r.body)
	}
	if spy.reads != 1 || len(spy.judged) != 1 || !spy.judged[0].Equal(spy.balance) {
		t.Fatalf("reads %d, judged on %v", spy.reads, spy.judged)
	}
	e.record()
}

// brokenReserve cannot read output_reserve_tokens.
type brokenReserve struct{ admissionSpy }

func (*brokenReserve) OutputReserveTokens(context.Context) (int64, error) {
	return 9000, errors.New("settings unavailable")
}

// An output reserve that cannot be read reserves nothing: the request goes
// on, and a warning says so.
func TestUnreadableOutputReserveReservesNone(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	e := newEnv(t)
	gate := &brokenReserve{admissionSpy{fakeBalance: e.balance}}
	e.gw.d.Balance = gate
	if r := e.messages(body(testModel, false)); r.status != http.StatusOK {
		t.Fatalf("response %d %s", r.status, r.body)
	}
	if gate.calls != 1 || gate.record.Tokens.Output >= 9000 {
		t.Fatalf("calls %d, estimate %+v", gate.calls, gate.record.Tokens)
	}
	if !strings.Contains(logs.String(), "read output reserve") || !strings.Contains(logs.String(), "settings unavailable") {
		t.Fatalf("no warning logged: %s", logs.String())
	}
	e.record()
}

// While the billing breaker is open a request is refused with 503 in the
// endpoint's error format, before scheduling or the upstream; once it
// closes the same request goes through.
func TestBillingBreakerRefusesWith503(t *testing.T) {
	e := newEnv(t)
	gate := &breakerGate{fakeBalance: e.balance}
	gate.open.Store(true)
	e.gw.d.Balance = gate
	r := e.messages(body(testModel, false))
	if r.status != http.StatusServiceUnavailable || r.json().Get("type").String() != "error" ||
		!strings.Contains(r.json().Get("error.message").String(), "billing is temporarily unavailable") {
		t.Fatalf("response %d %s", r.status, r.body)
	}
	if len(e.up.keys()) != 0 || e.plat.buildCount() != 0 || len(e.accounts.lastTypes) != 0 {
		t.Fatal("a request refused by the breaker reached upstream or scheduling")
	}
	e.record()

	gate.open.Store(false)
	if r := e.messages(body(testModel, false)); r.status != http.StatusOK {
		t.Fatalf("after the breaker closed: %d %s", r.status, r.body)
	}
	e.record()
}

func TestBillingMismatchDoesNotInvokePrecharge(t *testing.T) {
	e := newEnv(t)
	spy := &admissionSpy{fakeBalance: e.balance}
	e.gw.d.Balance = spy
	e.pricer.rules[testModel].VideoOnly = true
	r := e.messages(body(testModel, false))
	if r.status != 400 || spy.calls != 0 {
		t.Fatalf("response %d calls %d", r.status, spy.calls)
	}
	e.record()
}

func TestMissingBillingGateRejectsBeforeUpstream(t *testing.T) {
	e := newEnv(t)
	e.gw.d.Balance = nil
	r := e.messages(body(testModel, false))
	if r.status != 500 {
		t.Fatalf("response %d", r.status)
	}
	if len(e.up.keys()) != 0 || e.plat.buildCount() != 0 || len(e.accounts.lastTypes) != 0 {
		t.Fatal("missing billing gate reached upstream or scheduling")
	}
	e.record()
}

func TestEstimateUsageUnimplementedFallbackToLocalTokenizer(t *testing.T) {
	e := newEnv(t)
	spy := &admissionSpy{fakeBalance: e.balance}
	e.gw.d.Balance = spy

	// Replace the plugin client with one that returns Unimplemented
	pb := e.gen.platforms[0]
	pb.Client = &unimplementedEstimator{fakePlatform: e.plat}
	e.gen.platforms[0] = pb

	r := e.messages(body(testModel, false))
	if r.status >= 400 {
		t.Fatalf("expected success, got status %d: %s", r.status, r.body)
	}
	if spy.calls != 1 {
		t.Fatalf("expected precharge call, got %d calls", spy.calls)
	}
	// Should use local tokenizer fallback, so input tokens should be >= floor
	if spy.record.Tokens.Input < 1234 {
		t.Fatalf("floor not applied with Unimplemented fallback: %+v", spy.record.Tokens)
	}
	e.record()
}

func TestEstimateUsageUnimplementedTaskSubmitReturnsError(t *testing.T) {
	e := newEnv(t)
	spy := &admissionSpy{fakeBalance: e.balance}
	e.gw.d.Balance = spy

	// Replace the plugin client with one that returns Unimplemented
	pb := e.gen.platforms[0]
	pb.Client = &unimplementedEstimator{fakePlatform: e.plat}
	e.gen.platforms[0] = pb

	// Use a task.submit endpoint
	r := e.do("/v1/task/submit", body(testModel, false), nil)
	if r.status < 400 {
		t.Fatalf("expected error for task.submit with Unimplemented, got status %d", r.status)
	}
	if spy.calls != 0 {
		t.Fatalf("expected no precharge call for task.submit error, got %d calls", spy.calls)
	}
	e.noRecord()
}

type promptEstimator struct {
	*fakePlatform
	prompt int
}

func (p *promptEstimator) EstimateUsage(_ context.Context, in *pluginv1.EstimateUsageRequest) (*pluginv1.UsageReport, error) {
	p.prompt = len(in.GetPrompt())
	return nil, status.Error(codes.Unimplemented, "EstimateUsage not implemented")
}

// A prompt above 1 MiB (a long 1M-context conversation) was refused before
// any upstream request; now the local tokenizer counts all of it and the
// plugin estimator is given the first pluginPromptBytes (CONTRACTS §63).
func TestPrechargeCountsAPromptAboveOneMiB(t *testing.T) {
	e := newEnv(t)
	spy := &admissionSpy{fakeBalance: e.balance}
	e.gw.d.Balance = spy
	est := &promptEstimator{fakePlatform: e.plat}
	pb := e.gen.platforms[0]
	pb.Client = est
	e.gen.platforms[0] = pb

	b := body(testModel, false)
	b["messages"] = []any{map[string]any{"role": "user", "content": strings.Repeat("token ", 450_000)}}
	r := e.messages(b)
	if r.status >= 400 {
		t.Fatalf("status %d: %s", r.status, r.body)
	}
	if est.prompt != pluginPromptBytes {
		t.Fatalf("plugin was given %d prompt bytes, want %d", est.prompt, pluginPromptBytes)
	}
	if spy.record.Tokens.Input < 450_000 {
		t.Fatalf("local count %d does not cover the whole prompt", spy.record.Tokens.Input)
	}
	e.record()
}
