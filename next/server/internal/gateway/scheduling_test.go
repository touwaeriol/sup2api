package gateway

import (
	"context"
	"fmt"
	"maps"
	"math"
	"math/rand"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/account"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// fakeLimiter records hits and token counts and marks the given accounts as
// exhausted.
type fakeLimiter struct {
	mu         sync.Mutex
	exhausted  map[int64]bool
	refused    map[int64]bool // Reserve refuses them though Exhausted passed them
	hits       []string       // "<id>:<model>"
	tokens     map[int64]int64
	listTokens map[string]int64 // "<id>:<list key>"
	modelTkns  map[string]int64 // "<id>:<model>" of CountModelTokens
	models     []string         // model of each Exhausted call
	sessions   []string         // session of each Exhausted and TryHit call
	released   []string         // "<id>:<session>" of each ReleaseSession call
	reserved   []int64          // tokens of each Reserve call
	settled    []string         // "<id>:<actual>" of each Settle call
	usage      map[int64]core.RateUsage
	modelUsage map[string]map[int64]core.RateUsage // model -> account -> usage
	modelErr   error
	modelAsked []string // model of each ModelUsage call
	usageErr   error
	usageCalls int
}

func newFakeLimiter() *fakeLimiter {
	return &fakeLimiter{exhausted: map[int64]bool{}, tokens: map[int64]int64{}, listTokens: map[string]int64{}, modelTkns: map[string]int64{}}
}

func (l *fakeLimiter) Exhausted(_ context.Context, refs []core.AccountRef, model, session string) (map[int64]bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.models = append(l.models, model)
	l.sessions = append(l.sessions, session)
	out := map[int64]bool{}
	for _, r := range refs {
		if l.exhausted[r.ID] {
			out[r.ID] = true
		}
	}
	return out, nil
}

// ExhaustedNow is what Exhausted would say but for the calls it records.
func (l *fakeLimiter) ExhaustedNow(_ context.Context, refs []core.AccountRef, _, _ string) (map[int64]bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := map[int64]bool{}
	for _, r := range refs {
		out[r.ID] = l.exhausted[r.ID]
	}
	return out, nil
}

func (l *fakeLimiter) TryHit(_ context.Context, ref core.AccountRef, model, session string) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.hits = append(l.hits, itoa(ref.ID)+":"+model)
	l.sessions = append(l.sessions, session)
	return !l.refused[ref.ID], nil
}

func (l *fakeLimiter) ReleaseSession(_ context.Context, ref core.AccountRef, _ string, session string, _ time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.released = append(l.released, itoa(ref.ID)+":"+session)
}

func (l *fakeLimiter) Reserve(ctx context.Context, ref core.AccountRef, model, session string, tokens int64) (core.RateHold, bool, error) {
	ok, err := l.TryHit(ctx, ref, model, session)
	l.mu.Lock()
	l.reserved = append(l.reserved, tokens)
	l.mu.Unlock()
	hold := core.RateHold{Subject: ref.ID, Items: []core.RateHoldItem{{}}}
	if ml := ref.ModelLimitFor(model); ml != nil {
		hold.Items = append(hold.Items, core.RateHoldItem{Sub: ml.Key()})
	}
	return hold, ok, err
}

func (l *fakeLimiter) Settle(ctx context.Context, hold core.RateHold, actual int64) {
	l.mu.Lock()
	l.settled = append(l.settled, fmt.Sprintf("%d:%d", hold.Subject, actual))
	l.mu.Unlock()
	if actual <= 0 {
		return
	}
	list := ""
	if len(hold.Items) > 1 {
		list = hold.Items[1].Sub
	}
	l.AddTokens(ctx, hold.Subject, list, actual)
}

func (l *fakeLimiter) AddTokens(_ context.Context, id int64, list string, n int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.tokens[id] += n
	if list != "" {
		l.listTokens[itoa(id)+":"+list] += n
	}
}

func (l *fakeLimiter) Usage(context.Context, []core.AccountRef) (map[int64]core.RateUsage, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.usageCalls++
	if l.usageErr != nil {
		return nil, l.usageErr
	}
	return maps.Clone(l.usage), nil
}

func (l *fakeLimiter) ModelUsage(_ context.Context, _ []core.AccountRef, model string) (map[int64]core.RateUsage, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.modelAsked = append(l.modelAsked, model)
	if l.modelErr != nil {
		return nil, l.modelErr
	}
	return maps.Clone(l.modelUsage[model]), nil
}

func (l *fakeLimiter) CountModelTokens(_ context.Context, id int64, model string, n int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.modelTkns[itoa(id)+":"+model] += n
}

func (l *fakeLimiter) ModelRates(context.Context, core.AccountRef, time.Time) ([]core.ModelRates, error) {
	return []core.ModelRates{{}}, nil
}

func (a *fakeAccounts) set(id int64, fn func(acc *core.Account)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	fn(a.accounts[id])
}

func TestModelListFiltersCandidates(t *testing.T) {
	e := newEnv(t)
	e.accounts.set(1, func(acc *core.Account) { acc.Models = []string{"another-model"} })
	e.accounts.set(2, func(acc *core.Account) { acc.Models = []string{"another-model", testModel} })
	r := e.messages(body(testModel, false))
	if r.status != 200 {
		t.Fatalf("status %d %s", r.status, r.body)
	}
	if k := e.up.keys(); strings.Join(k, ",") != "acc-2" {
		t.Fatalf("upstream order %v, want acc-2 only", k)
	}
	e.record()

	// No account serves the model: a plain 503 no_available_account, not
	// Anthropic's overload.
	e.accounts.set(2, func(acc *core.Account) { acc.Models = []string{"another-model"} })
	e.accounts.set(3, func(acc *core.Account) { acc.Models = []string{"another-model"} })
	r = e.messages(body(testModel, false))
	if r.status != 503 || r.json().Get("error.type").String() != "api_error" {
		t.Fatalf("status %d %s", r.status, r.body)
	}
	if rec := e.record(); rec.ErrorType != errTypeNoAccount {
		t.Fatalf("record %+v", rec)
	}
}

func TestModelMappingRewritesUpstreamModel(t *testing.T) {
	e := newEnv(t)
	e.accounts.set(1, func(acc *core.Account) { acc.ModelMapping = map[string]string{testModel: "mapped-model"} })
	r := e.messages(body(testModel, false))
	if r.status != 200 {
		t.Fatalf("status %d %s", r.status, r.body)
	}
	call := e.up.last()
	if m := gjson.GetBytes(call.body, "model").String(); m != "mapped-model" {
		t.Fatalf("upstream body model %q", m)
	}
	if b := e.plat.builds[0]; b.GetMeta().GetModel() != "mapped-model" || gjson.GetBytes(b.GetBody(), "model").String() != "mapped-model" {
		t.Fatalf("plugin saw meta.model=%q body=%s", b.GetMeta().GetModel(), b.GetBody())
	}
	rec := e.record()
	if rec.Model != testModel || rec.UpstreamModel != "mapped-model" || rec.Price == nil {
		t.Fatalf("record model=%q upstream=%q price=%v", rec.Model, rec.UpstreamModel, rec.Price)
	}
	// The client response is untouched apart from what the upstream sent.
	if r.json().Get("model").String() != upModel {
		t.Fatalf("response model %s", r.json().Get("model").String())
	}
}

func TestRateLimitedAccountsAreSkipped(t *testing.T) {
	lim := newFakeLimiter()
	e := newEnv(t, func(e *env) {})
	e.gw.d.Limiter = lim
	e.accounts.set(1, func(acc *core.Account) { acc.RPMLimit = 10 })
	e.accounts.set(2, func(acc *core.Account) { acc.RPMLimit = 5 })
	lim.exhausted[1] = true
	r := e.messages(body(testModel, false))
	if r.status != 200 {
		t.Fatalf("status %d %s", r.status, r.body)
	}
	if k := e.up.keys(); strings.Join(k, ",") != "acc-2" {
		t.Fatalf("upstream order %v, want acc-2 (acc-1 exhausted)", k)
	}
	rec := e.record()
	if len(lim.hits) != 1 || lim.hits[0] != "2:"+testModel {
		t.Fatalf("hits %v", lim.hits)
	}
	if n := rec.Tokens.Throughput(rec.UsageSemantics); lim.tokens[2] != n || n == 0 {
		t.Fatalf("tokens counted %d, record %d", lim.tokens[2], n)
	}
	// Account 3 has no limits, so it was not asked about.
	if len(lim.models) != 1 || lim.models[0] != testModel {
		t.Fatalf("exhausted calls %v", lim.models)
	}
	// Without a sticky session each request is a session of its own (CONTRACTS §71).
	for _, s := range lim.sessions {
		if !core.IsRequestSession(s) {
			t.Fatalf("sessions %q", lim.sessions)
		}
	}

	// Every candidate exhausted: 429 rate_limited.
	lim.exhausted[2], lim.exhausted[3] = true, true
	e.accounts.set(3, func(acc *core.Account) { acc.TPMLimit = 1 })
	r = e.messages(body(testModel, false))
	if r.status != 429 || !strings.Contains(string(r.body), "rate limited") {
		t.Fatalf("status %d %s", r.status, r.body)
	}
	if rec := e.record(); rec.ErrorType != errTypeNoAccount {
		t.Fatalf("record %+v", rec)
	}
}

// A model list of an account (CONTRACTS §68) takes its own concurrency slot,
// and the response's tokens are counted in the list as well as the account.
func TestModelLimitsSlotsAndTokens(t *testing.T) {
	lim := newFakeLimiter()
	e := newEnv(t)
	e.gw.d.Limiter = lim
	list := core.ModelLimit{Models: []string{"other-model", testModel}, MaxConcurrency: 1}
	e.accounts.set(1, func(acc *core.Account) { acc.ModelLimits = []core.ModelLimit{list} })
	kind := core.ModelLimitSlots(list.Key())

	// The list is full: account 1 is busy for this model, account 2 serves it.
	e.slots.inUse[kind+":1"] = 1
	r := e.messages(body(testModel, false))
	if r.status != 200 || strings.Join(e.up.keys(), ",") != "acc-2" {
		t.Fatalf("status %d upstream %v", r.status, e.up.keys())
	}
	e.record()

	// A free list slot: account 1 serves, both slots are released after.
	e.slots.inUse[kind+":1"] = 0
	r = e.messages(body(testModel, false))
	if r.status != 200 {
		t.Fatalf("status %d %s", r.status, r.body)
	}
	rec := e.record()
	for _, k := range []string{kind, core.ModelSlots(testModel)} {
		if n, _ := e.slots.InUse(context.Background(), k, 1); n != 0 {
			t.Fatal("slot not released", k, n)
		}
	}
	if n := rec.Tokens.Throughput(rec.UsageSemantics); lim.listTokens["1:"+list.Key()] != n || lim.tokens[1] != n || lim.modelTkns["1:"+testModel] != n {
		t.Fatalf("tokens account %d list %v model %v, record %d", lim.tokens[1], lim.listTokens, lim.modelTkns, n)
	}
	if lim.hits[len(lim.hits)-1] != "1:"+testModel {
		t.Fatalf("hits %v", lim.hits)
	}
}

func TestWeightedOrder(t *testing.T) {
	for _, tc := range []struct {
		name string
		w    []float64
		rnd  []float64 // one per account, in input order
		want string
	}{
		// The test env runs on zeros and expects the input order.
		{"zeros keep the order", []float64{1, 3, 6}, []float64{0, 0, 0}, "1,2,3"},
		{"equal numbers rank by weight", []float64{1, 3, 6}, []float64{0.5, 0.5, 0.5}, "3,2,1"},
		{"equal keys keep the order", []float64{2, 6, 2, 2}, []float64{0.5, 0.5, 0.5, 0.5}, "2,1,3,4"},
		// Keys 0.105, 0.231 and 0.384.
		{"a small number beats a weight", []float64{1, 3, 6}, []float64{0.1, 0.5, 0.9}, "1,2,3"},
		// Keys 2.303, 0.035 and 0.116.
		{"a cycle", []float64{1, 3, 6}, []float64{0.9, 0.1, 0.5}, "2,3,1"},
		{"extreme weights", []float64{0.01, 1e12, 1e-12, 1}, []float64{0.5, math.Nextafter(1, 0), 0.5, 1e-300}, "4,2,1,3"},
		{"a single account", []float64{1}, []float64{0.5}, "1"},
		{"none", nil, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, i := weightedRefs(len(tc.w)), -1
			weightedOrder(g, tc.w, func() float64 { i++; return tc.rnd[i] })
			var ids []string
			for _, r := range g {
				ids = append(ids, itoa(r.ID))
			}
			if got := strings.Join(ids, ","); got != tc.want {
				t.Fatalf("order %s, want %s", got, tc.want)
			}
		})
	}
}

// weightedRefs are n accounts with ids from 1.
func weightedRefs(n int) []core.AccountRef {
	g := make([]core.AccountRef, n)
	for i := range g {
		g[i].ID = int64(i + 1)
	}
	return g
}

// drawnOrder draws the accounts one by one, summing what is left before each
// draw: the definition weightedOrder has to agree with.
func drawnOrder(grp []core.AccountRef, w []float64, rnd func() float64) {
	for i := 0; i < len(grp)-1; i++ {
		total := 0.0
		for j := i; j < len(grp); j++ {
			total += w[j]
		}
		r := rnd() * total
		for j := i; j < len(grp); j++ {
			r -= w[j]
			if r < 0 || j == len(grp)-1 {
				grp[i], grp[j] = grp[j], grp[i]
				w[i], w[j] = w[j], w[i]
				break
			}
		}
	}
}

// The first account and the first two in order are distributed as drawing
// one by one distributes them: both algorithms against the exact
// probabilities, and against each other.
func TestWeightedOrderDistribution(t *testing.T) {
	const n = 100000
	type order = func([]core.AccountRef, []float64, func() float64)
	for name, weights := range map[string][]float64{
		"equal":    {1, 1, 1, 1},
		"mixed":    {1, 3, 6},
		"lopsided": {0.01, 1, 1000},
	} {
		t.Run(name, func(t *testing.T) {
			k := len(weights)
			// count[a*k+b]: account a came first and b second.
			sample := func(f order, seed int64) []float64 {
				count := make([]float64, k*k)
				random := rand.New(rand.NewSource(seed))
				for range n {
					g := weightedRefs(k)
					f(g, slices.Clone(weights), random.Float64)
					count[int(g[0].ID-1)*k+int(g[1].ID-1)]++
				}
				return count
			}
			firstOf := func(pairs []float64) []float64 {
				first := make([]float64, k)
				for i, v := range pairs {
					first[i/k] += v
				}
				return first
			}
			exact := make([]float64, k*k)
			total := sumOf(weights)
			for a := range k {
				for b := range k {
					if a != b {
						exact[a*k+b] = n * weights[a] / total * weights[b] / (total - weights[a])
					}
				}
			}
			sorted, drawn := sample(weightedOrder, 1), sample(drawnOrder, 2)
			check := func(what string, got, want []float64, spread float64) {
				t.Helper()
				if x, limit := chiSquare(got, want, spread); x > limit {
					t.Errorf("%s: chi-square %.1f over %.1f\ngot  %.0f\nwant %.0f", what, x, limit, got, want)
				}
			}
			check("sorted, first", firstOf(sorted), firstOf(exact), 1)
			check("sorted, first two", sorted, exact, 1)
			check("drawn, first", firstOf(drawn), firstOf(exact), 1)
			check("drawn, first two", drawn, exact, 1)
			// Two samples of equal size: the difference has twice the variance.
			check("sorted and drawn, first", firstOf(sorted), firstOf(drawn), 2)
			check("sorted and drawn, first two", sorted, drawn, 2)
		})
	}
}

// chiSquare is the chi-square statistic of the counts got against want, whose
// difference has spread times the variance of a count, and the limit it stays
// under with probability 0.999. Cells expecting fewer than 5 are pooled: the
// statistic means nothing for them one by one.
func chiSquare(got, want []float64, spread float64) (x, limit float64) {
	var rareGot, rareWant float64
	cells := 0
	add := func(g, w float64) {
		x += (g - w) * (g - w) / (spread * w)
		cells++
	}
	for i := range want {
		if want[i] < 5 {
			rareGot, rareWant = rareGot+got[i], rareWant+want[i]
			continue
		}
		add(got[i], want[i])
	}
	if rareGot+rareWant > 0 {
		add(rareGot, max(rareWant, 1))
	}
	// Wilson-Hilferty approximation of the 0.999 quantile.
	df := float64(max(cells-1, 1))
	return x, df * math.Pow(1-2/(9*df)+3.09*math.Sqrt(2/(9*df)), 3)
}

func BenchmarkWeightedOrder(b *testing.B) {
	const n = 5000
	for _, bc := range []struct {
		name string
		f    func([]core.AccountRef, []float64, func() float64)
	}{{"sorted", weightedOrder}, {"drawn", drawnOrder}} {
		b.Run(bc.name, func(b *testing.B) {
			random := rand.New(rand.NewSource(1))
			g, w := weightedRefs(n), make([]float64, n)
			for i := range w {
				w[i] = float64(1 + random.Intn(1000))
			}
			b.ReportAllocs()
			for b.Loop() {
				bc.f(g, w, random.Float64)
			}
		})
	}
}

// Sessions per minute (CONTRACTS §71) count sticky sessions: an account at
// its cap keeps serving the sessions it holds, new sessions go to other
// accounts, and a request without a session is a new session.
func TestSessionsPerMinuteFollowStickySessions(t *testing.T) {
	e := newEnv(t)
	e.gw.d.Limiter = account.NewLimiter(e.rdb).Shared()
	e.enableSticky(onFailureFailover)
	for id := int64(1); id <= 3; id++ {
		e.accounts.set(id, func(acc *core.Account) { acc.SPMLimit = 1 })
	}
	send := func(session string) (int, string) {
		t.Helper()
		b := body(testModel, false)
		if session != "" {
			b = withSession(b, "user_abc_account__session_"+session)
		}
		r := e.messages(b)
		e.record()
		if r.status != 200 {
			return r.status, string(r.body)
		}
		return r.status, e.up.last().key
	}
	for _, step := range []struct{ session, want string }{
		{"1", "acc-1"}, {"1", "acc-1"}, {"2", "acc-2"}, {"3", "acc-3"}, {"1", "acc-1"},
	} {
		if code, got := send(step.session); code != 200 || got != step.want {
			t.Fatalf("session %q: %d %s, want %s", step.session, code, got, step.want)
		}
	}
	for _, session := range []string{"4", ""} {
		if code, got := send(session); code != 429 || !strings.Contains(got, "rate limited") {
			t.Fatalf("new session %q over every cap: %d %s", session, code, got)
		}
	}
	u, err := account.NewLimiter(e.rdb).Usage(context.Background(), []core.AccountRef{{ID: 1}, {ID: 2}, {ID: 4}})
	if err != nil || u[1].Sessions != 1 || u[2].Sessions != 1 || u[1].RPM != 3 {
		t.Fatal(u, err)
	}
}
