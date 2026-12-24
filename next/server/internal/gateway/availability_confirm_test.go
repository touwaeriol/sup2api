package gateway

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
)

// hookLimiter runs a function once at a point of a request's scheduling and
// keeps the accounts asked to admit it.
type hookLimiter struct {
	*fakeLimiter
	hmu            sync.Mutex
	onReserve      func()
	onExhausted    func()
	reservedFor    []int64
	exhaustedCalls int
}

func (l *hookLimiter) runOnce(hook *func()) {
	l.hmu.Lock()
	f := *hook
	*hook = nil
	l.hmu.Unlock()
	if f != nil {
		f()
	}
}

func (l *hookLimiter) Reserve(ctx context.Context, ref core.AccountRef, model, session string, tokens int64) (core.RateHold, bool, error) {
	l.hmu.Lock()
	l.reservedFor = append(l.reservedFor, ref.ID)
	l.hmu.Unlock()
	l.runOnce(&l.onReserve)
	return l.fakeLimiter.Reserve(ctx, ref, model, session, tokens)
}

func (l *hookLimiter) Exhausted(ctx context.Context, refs []core.AccountRef, model, session string) (map[int64]bool, error) {
	l.hmu.Lock()
	l.exhaustedCalls++
	l.hmu.Unlock()
	out, err := l.fakeLimiter.Exhausted(ctx, refs, model, session)
	l.runOnce(&l.onExhausted)
	return out, err
}

// denyLive makes the plugin answer UNAVAILABLE for ids whatever the quota
// snapshots say, as one that saw a window run out before the core did.
func (p *availabilityPlugin) denyLive(ids ...int64) {
	denied := map[int64]bool{}
	for _, id := range ids {
		denied[id] = true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.fn = func(ctx context.Context, in *pluginv1.CheckModelAvailabilityRequest) (*pluginv1.CheckModelAvailabilityResponse, error) {
		out, err := (&availabilityPlugin{}).CheckModelAvailability(ctx, in)
		for _, r := range out.GetResults() {
			if denied[r.AccountId] {
				r.State = pluginv1.ModelAvailability_UNAVAILABLE
			}
		}
		return out, err
	}
}

// asked is the accounts of each call since the last one, which it forgets.
func (p *availabilityPlugin) asked() [][]int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out [][]int64
	for _, call := range p.calls {
		var ids []int64
		for _, candidate := range call.Candidates {
			ids = append(ids, candidate.AccountId)
		}
		out = append(out, ids)
	}
	p.calls = nil
	return out
}

// confirmEnv is an env of accounts 1 to 3 under rate limits and availability
// checks, on a clock that stands still, whose session "s" has key as binding.
type confirmEnv struct {
	*env
	p      *availabilityPlugin
	source *availabilitySource
	lim    *hookLimiter
	key    string
}

func newConfirmEnv(t *testing.T, onFailure string, opts ...envOpt) *confirmEnv {
	t.Helper()
	e := &confirmEnv{env: newEnv(t, opts...)}
	e.enableSticky(onFailure)
	e.setSettings(noQueueSettings(), StickySettings{Enabled: true, DefaultTTLSeconds: 3600})
	now := time.Unix(900_000, 0)
	e.gw.now = func() time.Time { return now }
	e.p, e.source = enableAvailability(e.env, 0)
	e.lim = &hookLimiter{fakeLimiter: newFakeLimiter()}
	e.gw.d.Limiter = e.lim
	for id := int64(1); id <= 3; id++ {
		e.accounts.set(id, func(a *core.Account) { a.RPMLimit = 100 })
		e.source.snapshots[id] = &pluginv1.AccountQuotaSnapshot{Generation: 1, Revision: 1}
	}
	e.key = stickyKey(e.gw.rules.override[0], testGroup, testModel, "s")
	return e
}

func (e *confirmEnv) sessionBody() map[string]any {
	return withSession(body(testModel, false), "s")
}

func (e *confirmEnv) binding() string {
	v, _ := e.mr.Get(e.key)
	return v
}

// fillCache leaves accounts 1 to 3 cached as available, and no trace of the
// request that did it.
func (e *confirmEnv) fillCache() {
	e.t.Helper()
	require.Equal(e.t, http.StatusOK, e.messages(body(testModel, false)).status)
	e.record()
	require.Equal(e.t, [][]int64{{1, 2, 3}}, e.p.asked())
	e.up.mu.Lock()
	e.up.calls = nil
	e.up.mu.Unlock()
	e.lim.reservedFor = nil
	e.lim.exhaustedCalls = 0
}

// noSlotHeld waits for the request to give back its slots, which it may do
// after its record is out.
func (e *confirmEnv) noSlotHeld() {
	e.t.Helper()
	require.Eventually(e.t, func() bool {
		e.slots.mu.Lock()
		defer e.slots.mu.Unlock()
		for _, n := range e.slots.inUse {
			if n != 0 {
				return false
			}
		}
		return true
	}, 5*time.Second, 5*time.Millisecond, "a slot is still held")
}

// An account the precheck refused may come back while the request is busy
// elsewhere, and a concurrent request of the session may move there: the
// request asks about it again and follows, instead of taking the other
// request's binding away on its own old verdict (CONTRACTS §18.2).
func TestBoundAccountBackSincePrecheckServes(t *testing.T) {
	comeBack := func(e *confirmEnv) func() {
		return func() {
			e.source.mu.Lock()
			e.source.snapshots[2] = &pluginv1.AccountQuotaSnapshot{Generation: 1, Revision: 9}
			e.source.mu.Unlock()
			_ = e.mr.Set(e.key, "2")
		}
	}
	for _, others := range []string{"available", "unavailable"} {
		t.Run("after a failed attempt, others "+others, func(t *testing.T) {
			e := newConfirmEnv(t, onFailureFailover)
			e.up.set("acc-1", &upstreamRule{status: http.StatusBadGateway})
			e.source.deny(2)
			if others == "unavailable" {
				e.source.deny(3)
			}
			back := comeBack(e)
			e.plat.classifyHook = func(*pluginv1.ClassifyErrorRequest, *pluginv1.ClassifyErrorResponse) { back() }
			r := e.messages(e.sessionBody())
			require.Equal(t, http.StatusOK, r.status, string(r.body))
			require.True(t, e.record().StickyHit)
			require.Equal(t, []string{"acc-1", "acc-2"}, e.up.keys())
			require.Equal(t, "2", e.binding())
		})
	}
	t.Run("when claiming the session", func(t *testing.T) {
		e := newConfirmEnv(t, onFailureFailover)
		e.source.deny(2)
		e.lim.onExhausted = comeBack(e)
		r := e.messages(e.sessionBody())
		require.Equal(t, http.StatusOK, r.status, string(r.body))
		e.record()
		require.Equal(t, []string{"acc-2"}, e.up.keys())
		require.Equal(t, "2", e.binding())
	})
}

// An account only the node's cache let through is asked about again before it
// costs the request anything: refused, it takes no attempt, no rate-limit
// admission, no slot and no binding, and the next account serves.
func TestCachedAdmissionConfirmedBeforeTheAttempt(t *testing.T) {
	noRetry := testFailurePolicy()
	noRetry.RetryEnabled = false
	retry := testFailurePolicy()
	retry.MaxRetries = 3
	for name, setup := range map[string]func(*confirmEnv, map[string]any){
		"one attempt": func(e *confirmEnv, _ map[string]any) {
			gw := noQueueSettings()
			gw.MaxAttempts = 1
			e.setSettings(gw, StickySettings{Enabled: true, DefaultTTLSeconds: 3600})
		},
		"policy without retries": func(e *confirmEnv, _ map[string]any) { e.setFailurePolicy(noRetry) },
		"policy with retries":    func(e *confirmEnv, _ map[string]any) { e.setFailurePolicy(retry) },
		"policy, bound resource": func(e *confirmEnv, b map[string]any) {
			e.setFailurePolicy(retry)
			b["previous_response_id"] = "resp_1"
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newConfirmEnv(t, onFailureFailover)
			b := e.sessionBody()
			setup(e, b)
			e.fillCache()
			e.p.denyLive(1)

			r := e.messages(b)
			require.Equal(t, http.StatusOK, r.status, string(r.body))
			rec := e.record()
			require.Equal(t, 1, rec.Attempts)
			require.Equal(t, []string{"acc-2"}, e.up.keys())
			require.Equal(t, "2", e.binding())
			require.Equal(t, []int64{2}, e.lim.reservedFor)
			require.Equal(t, [][]int64{{1}, {2}}, e.p.asked(), "the guard must not ask about account 2 again")
			require.Empty(t, rec.FailurePolicy)
			require.Nil(t, rec.Scheduling)
			require.NotNil(t, rec.Availability)
			require.Len(t, rec.Availability.Guard, 1)
			require.Equal(t, int64(1), rec.Availability.Guard[0].AccountID)
			require.Equal(t, core.AvailabilityBlock, rec.Availability.Guard[0].Decision)
			e.noSlotHeld()
		})
	}
}

// Every cached account refused live ends the request as an unavailable pool
// does, after one question per account and one pool pass, with Retry-After
// when every blocked account reports when it comes back.
func TestCachedAdmissionsAllRefusedLive(t *testing.T) {
	t.Run("without retry hint", func(t *testing.T) {
		e := newConfirmEnv(t, onFailureFailover)
		e.fillCache()
		e.p.denyLive(1, 2, 3)

		r := e.messages(e.sessionBody())
		require.Equal(t, http.StatusTooManyRequests, r.status)
		require.Empty(t, r.header.Get("Retry-After"))
		require.Contains(t, string(r.body), "the requested model is unavailable")
		rec := e.record()
		require.Equal(t, errTypeModelAvailability, rec.ErrorType)
		require.Zero(t, rec.Attempts)
		require.Nil(t, rec.AccountID)
		require.Empty(t, e.up.keys())
		require.Empty(t, e.binding())
		require.Equal(t, [][]int64{{1}, {2}, {3}}, e.p.asked())
		require.Equal(t, 1, e.lim.exhaustedCalls, "confirmPick walks the ordered pool in one pass without recursing pick")
		e.noSlotHeld()
	})
	t.Run("earliest Retry-After across refused accounts", func(t *testing.T) {
		e := newConfirmEnv(t, onFailureFailover)
		e.fillCache()
		now := e.gw.now().Unix()
		retries := map[int64]int64{1: now + 90, 2: now + 45, 3: now + 120}
		e.p.mu.Lock()
		e.p.fn = func(ctx context.Context, in *pluginv1.CheckModelAvailabilityRequest) (*pluginv1.CheckModelAvailabilityResponse, error) {
			out, err := (&availabilityPlugin{}).CheckModelAvailability(ctx, in)
			for _, r := range out.GetResults() {
				r.State = pluginv1.ModelAvailability_UNAVAILABLE
				r.RetryAtUnix = retries[r.AccountId]
			}
			return out, err
		}
		e.p.mu.Unlock()

		r := e.messages(e.sessionBody())
		require.Equal(t, http.StatusTooManyRequests, r.status)
		require.Equal(t, "45", r.header.Get("Retry-After"))
		e.record()
		e.noSlotHeld()
	})
}

// An initially bound account that preparePool just asked live and found
// unavailable loses the binding and is not asked a second time in pick.
func TestInitiallyBoundUnavailableAccountCheckedOnce(t *testing.T) {
	for _, rule := range []string{onFailureFailover, onFailureStick} {
		t.Run(rule, func(t *testing.T) {
			e := newConfirmEnv(t, rule)
			_ = e.mr.Set(e.key, "1")
			e.source.deny(1)

			r := e.messages(e.sessionBody())
			require.Equal(t, http.StatusOK, r.status, string(r.body))
			rec := e.record()
			require.False(t, rec.StickyHit)
			require.Equal(t, [][]int64{{1}, {2, 3}}, e.p.asked())
			require.NotEqual(t, int64(1), *rec.AccountID)
			require.Equal(t, fmt.Sprint(*rec.AccountID), e.binding())
			e.noSlotHeld()
		})
	}
}

// A cached account refused live does not mask why the remaining eligible
// accounts did not serve (a zeroed rank weight, a refused conversion).
func TestCachedAdmissionRefusedDoesNotMaskRemainingRefusal(t *testing.T) {
	t.Run("rank excluded answers 529 with scheduling trace", func(t *testing.T) {
		e := newConfirmEnv(t, onFailureFailover)
		e.fillCache()
		e.p.denyLive(1)
		e.addRanker("dynweight", manifest.SchedulerRank{}, &fakeRanker{
			fn: func(_ context.Context, _ *pluginv1.RankAccountsRequest) ([]*pluginv1.RankedAccount, error) {
				return []*pluginv1.RankedAccount{rank(2, 99, 0), rank(3, 98, 0)}, nil
			},
		})

		r := e.messages(e.sessionBody())
		require.Equal(t, 529, r.status, string(r.body))
		rec := e.record()
		require.Equal(t, errTypeNoAccount, rec.ErrorType)
		require.NotNil(t, rec.Scheduling)
		require.Equal(t, 2, rec.Scheduling.Eligible)
		require.NotNil(t, skipOf(rec.Scheduling, 1, core.SchedAvailabilityBlocked))
		require.NotNil(t, skipOf(rec.Scheduling, 2, core.SchedRankExcluded))
		e.noSlotHeld()
	})
	t.Run("conversion loss policy answers 400", func(t *testing.T) {
		e := newConfirmEnv(t, onFailureFailover, func(e *env) { e.conv = convert.Default() })
		e.addAccountType("openai", "apikey", apiPlatform(newAPIUpstream(t)), manifest.AccountPlatform{Platform: "openai", Answer: manifest.AnswerPassthrough})
		e.accounts.addTyped(testGroup, 11, 50, "oa-11", "openai", "apikey")
		e.accounts.set(11, func(a *core.Account) {
			a.Models = nil
			a.ConversionLossPolicy = core.LossPolicyStrict
			a.ProtocolRules = core.NewProtocolRules(nil, []string{messagesProtocol}, nil)
		})
		e.accounts.groups[testGroup] = []int64{1, 2, 11}
		require.Equal(t, http.StatusOK, e.messages(body(testModel, false)).status)
		e.record()
		_ = e.p.asked()
		e.p.denyLive(1, 2)

		req := body(testModel, false)
		req["top_k"] = 5
		r := e.messages(req)
		require.Equal(t, http.StatusBadRequest, r.status, string(r.body))
		rec := e.record()
		require.Equal(t, errTypeInvalidRequest, rec.ErrorType)
		e.noSlotHeld()
	})
}

// A busy account outweighs a refused one, and the record tells both.
func TestCachedAdmissionRefusedLiveWithOthersBusy(t *testing.T) {
	e := newConfirmEnv(t, onFailureFailover)
	e.fillCache()
	e.p.denyLive(1)
	for _, id := range []int64{2, 3} {
		e.accounts.set(id, func(a *core.Account) { a.MaxConcurrency = 1 })
		e.setSlots(fmt.Sprintf("account:%d", id), 1, 1)
	}
	r := e.messages(e.sessionBody())
	require.Equal(t, http.StatusTooManyRequests, r.status)
	rec := e.record()
	require.Equal(t, errTypeNoAccount, rec.ErrorType)
	require.Equal(t, core.SchedulingBusy, rec.Scheduling.Outcome)
	require.Equal(t, 2, rec.Scheduling.Eligible)
	require.NotNil(t, skipOf(rec.Scheduling, 1, core.SchedAvailabilityBlocked))
	require.NotNil(t, skipOf(rec.Scheduling, 2, core.SchedConcurrencyFull))
}

// The session's account is confirmed like any other. Refused, it loses the
// binding under either rule, as when the precheck refuses it (§18.2).
func TestCachedBoundAccountRefusedLiveLosesTheBinding(t *testing.T) {
	for _, rule := range []string{onFailureFailover, onFailureStick} {
		t.Run(rule, func(t *testing.T) {
			e := newConfirmEnv(t, rule)
			e.fillCache()
			e.p.denyLive(2)
			// A concurrent request binds the session to 2 before this one,
			// which picked 1, does.
			e.lim.onExhausted = func() { _ = e.mr.Set(e.key, "2") }

			r := e.messages(e.sessionBody())
			require.Equal(t, http.StatusOK, r.status, string(r.body))
			rec := e.record()
			require.False(t, rec.StickyHit)
			require.Equal(t, 1, rec.Attempts)
			require.Equal(t, []string{"acc-1"}, e.up.keys())
			require.Equal(t, "1", e.binding())
			require.Equal(t, [][]int64{{1}, {2}}, e.p.asked())
			e.noSlotHeld()
		})
	}
}

// Retries of the failure policy go on after an account was refused live.
func TestCachedAdmissionRefusedLiveOnRetry(t *testing.T) {
	e := newConfirmEnv(t, onFailureFailover)
	fp := testFailurePolicy()
	fp.MaxRetries = 1
	e.setFailurePolicy(fp)
	e.fillCache()
	e.p.denyLive(2)
	e.up.set("acc-1", &upstreamRule{status: http.StatusBadGateway})

	r := e.messages(e.sessionBody())
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	require.Equal(t, 2, e.record().Attempts)
	require.Equal(t, []string{"acc-1", "acc-3"}, e.up.keys())
	require.Equal(t, "3", e.binding())
}

// An account a request queued for is confirmed when its turn comes.
func TestQueuedCachedAccountRefusedLive(t *testing.T) {
	e := newConfirmEnv(t, onFailureFailover)
	e.fillCache()
	e.setSettings(queueSettings(fallbackQueue), StickySettings{Enabled: true, DefaultTTLSeconds: 3600})
	fillAll(e.env, 1, 1)
	done := make(chan result, 1)
	go func() { done <- e.messages(e.sessionBody()) }()

	var first int64
	require.Eventually(t, func() bool {
		waiting, _ := e.gw.d.Queue.Waiting(context.Background())
		for id, n := range waiting {
			if n > 0 {
				first = id
			}
		}
		return first != 0
	}, 5*time.Second, 5*time.Millisecond)
	e.p.denyLive(first)
	for id := int64(1); id <= 3; id++ {
		e.setSlots(fmt.Sprintf("account:%d", id), 0, 0)
	}
	r := <-done
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	rec := e.record()
	require.Equal(t, 1, rec.Attempts)
	require.NotEqual(t, first, *rec.AccountID)
	require.Equal(t, fmt.Sprint(*rec.AccountID), e.binding())
	e.noSlotHeld()
}

// A plugin that fails when asked to confirm lets the account through, is
// recorded once and is not asked again before sending.
func TestCachedAdmissionConfirmFailsOpen(t *testing.T) {
	e := newConfirmEnv(t, onFailureFailover)
	e.fillCache()
	e.p.fn = func(context.Context, *pluginv1.CheckModelAvailabilityRequest) (*pluginv1.CheckModelAvailabilityResponse, error) {
		return nil, core.ErrPluginUnavailable
	}
	r := e.messages(e.sessionBody())
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	rec := e.record()
	require.Equal(t, []string{"acc-1"}, e.up.keys())
	require.Equal(t, [][]int64{{1}}, e.p.asked())
	require.NotNil(t, rec.Availability)
	require.Len(t, rec.Availability.Guard, 1)
	require.Equal(t, core.AvailabilityFailOpen, rec.Availability.Guard[0].Decision)
}

// A client that leaves while its account is confirmed ends as canceled and
// leaves neither a binding nor a slot behind.
func TestClientLeavesDuringConfirm(t *testing.T) {
	e := newConfirmEnv(t, onFailureFailover)
	e.fillCache()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := availabilityCall(t, e.env)
	c.availability = map[int64]availabilityAdmission{1: {cached: true, models: []string{testModel}}}
	e.p.fn = func(context.Context, *pluginv1.CheckModelAvailabilityRequest) (*pluginv1.CheckModelAvailabilityResponse, error) {
		cancel()
		return nil, context.Canceled
	}
	released, excluded := 0, map[int64]bool{}
	require.False(t, c.confirmPick(ctx, &core.AccountRef{ID: 1, PluginKey: "anthropic", Type: "apikey"}, func() { released++ }, excluded))
	require.Equal(t, 1, released)
	require.Empty(t, excluded)
	require.Nil(t, c.pickRefusal)
}

// Accounts asked about live by the precheck are not asked about again.
func TestLiveAdmissionIsNotConfirmed(t *testing.T) {
	e := newConfirmEnv(t, onFailureFailover)
	require.Equal(t, http.StatusOK, e.messages(e.sessionBody()).status)
	e.record()
	require.Equal(t, [][]int64{{1, 2, 3}}, e.p.asked())
	require.Equal(t, http.StatusOK, e.messages(e.sessionBody()).status)
	require.True(t, e.record().StickyHit)
	require.Equal(t, [][]int64{{1}}, e.p.asked())
}

// wsConfirmEnv is confirmEnv for the first turn of a native WebSocket, over
// accounts 11 to 13.
func wsConfirmEnv(t *testing.T) (*wsEnv, *availabilityPlugin, *availabilitySource, *hookLimiter, string) {
	t.Helper()
	ws := newWSEnv(t)
	now := time.Unix(910_000, 0)
	ws.gw.now = func() time.Time { return now }
	r := builtinPlatform(t, manifest.PlatformOpenAI).StickyRules[0]
	ws.gw.rules.override = activeRules([]*stickyRule{{
		ID: 1, Name: r.Name, Source: sourceBuiltin, Enabled: true, Priority: 100,
		Match: r.Match, KeySources: r.KeySources, TTLSeconds: r.TTLSeconds, KeyIncludes: r.KeyIncludes, OnFailure: onFailureFailover,
	}})
	ws.setSettings(noQueueSettings(), StickySettings{Enabled: true, DefaultTTLSeconds: 3600})
	p, source := enableAvailability(ws.env, 1)
	ws.accounts.addTyped(testGroup, 13, 97, "oa-13", "openai", "apikey")
	lim := &hookLimiter{fakeLimiter: newFakeLimiter()}
	ws.gw.d.Limiter = lim
	for id := int64(11); id <= 13; id++ {
		ws.accounts.set(id, func(a *core.Account) { a.RPMLimit = 100 })
		source.snapshots[id] = &pluginv1.AccountQuotaSnapshot{Generation: 1, Revision: 1}
	}
	return ws, p, source, lim, stickyKey(ws.gw.rules.override[0], testGroup, wsModel, "ws-s")
}

func wsSessionTurn(ws *wsEnv, session, event string) *core.UsageRecord {
	c := ws.mustDial()
	msg := create(wsModel, "hello")
	if session != "" {
		msg["prompt_cache_key"] = session
	}
	c.send(msg)
	c.until(event)
	return ws.record()
}

func TestWebSocketBoundAccountBackSincePrecheckServes(t *testing.T) {
	for _, moment := range []string{"failed handshake", "claim"} {
		t.Run(moment, func(t *testing.T) {
			ws, _, source, lim, key := wsConfirmEnv(t)
			source.deny(12, 13)
			comeBack := func() {
				source.mu.Lock()
				source.snapshots[12] = &pluginv1.AccountQuotaSnapshot{Generation: 1, Revision: 9}
				source.mu.Unlock()
				_ = ws.mr.Set(key, "12")
			}
			if moment == "claim" {
				lim.onExhausted = comeBack
			} else {
				ws.wsUp.reject["oa-11"] = http.StatusBadGateway
				ws.wsPlat.classifyHook = func(*pluginv1.ClassifyErrorRequest, *pluginv1.ClassifyErrorResponse) { comeBack() }
			}
			rec := wsSessionTurn(ws, "ws-s", "response.completed")
			require.True(t, rec.StickyHit)
			require.Equal(t, int64(12), *rec.AccountID)
			after, _ := ws.mr.Get(key)
			require.Equal(t, "12", after)
		})
	}
}

func TestWebSocketCachedAdmissionConfirmedBeforeTheAttempt(t *testing.T) {
	fill := func(t *testing.T, ws *wsEnv, p *availabilityPlugin, lim *hookLimiter) {
		gw := noQueueSettings()
		gw.MaxAttempts = 1
		ws.setSettings(gw, StickySettings{Enabled: true, DefaultTTLSeconds: 3600})
		wsSessionTurn(ws, "", "response.completed")
		require.Equal(t, [][]int64{{11, 12, 13}}, p.asked())
		lim.reservedFor = nil
	}
	t.Run("another account serves", func(t *testing.T) {
		ws, p, _, lim, key := wsConfirmEnv(t)
		fill(t, ws, p, lim)
		p.denyLive(11)
		rec := wsSessionTurn(ws, "ws-s", "response.completed")
		require.Equal(t, int64(12), *rec.AccountID)
		require.Equal(t, 1, rec.Attempts)
		require.Equal(t, []int64{12}, lim.reservedFor)
		require.Equal(t, [][]int64{{11}, {12}}, p.asked())
		after, _ := ws.mr.Get(key)
		require.Equal(t, "12", after)
	})
	t.Run("none left", func(t *testing.T) {
		ws, p, _, lim, key := wsConfirmEnv(t)
		fill(t, ws, p, lim)
		p.denyLive(11, 12, 13)
		rec := wsSessionTurn(ws, "ws-s", "error")
		require.Equal(t, errTypeModelAvailability, rec.ErrorType)
		require.Equal(t, http.StatusTooManyRequests, rec.StatusCode)
		require.Zero(t, rec.Attempts)
		require.Equal(t, [][]int64{{11}, {12}, {13}}, p.asked())
		require.False(t, ws.mr.Exists(key))
	})
}
