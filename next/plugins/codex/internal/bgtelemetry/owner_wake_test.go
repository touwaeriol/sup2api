package bgtelemetry

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/simstate"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// stateReadCountingKV counts single-key cli:state reads, the round trip every owner wake costs.
type stateReadCountingKV struct {
	pluginsdk.KV
	stateGets atomic.Int64
}

func (k *stateReadCountingKV) Get(ctx context.Context, ns, key string) ([]byte, bool, error) {
	if strings.HasPrefix(key, "cli:state") {
		k.stateGets.Add(1)
	}
	return k.KV.Get(ctx, ns, key)
}

func (k *stateReadCountingKV) GetMany(ctx context.Context, ns string, keys []string) ([]pluginsdk.KVValue, error) {
	return pluginsdk.KVGetMany(ctx, k.KV, ns, keys)
}

func (k *stateReadCountingKV) SetMany(ctx context.Context, ns string, items []pluginsdk.KVItem) error {
	return pluginsdk.KVSetMany(ctx, k.KV, ns, items)
}

func (k *stateReadCountingKV) DeleteMany(ctx context.Context, ns string, keys []string) error {
	return pluginsdk.KVDeleteMany(ctx, k.KV, ns, keys)
}

func (k *stateReadCountingKV) CompareAndSwap(ctx context.Context, ns, key string, req pluginsdk.KVCASRequest) (pluginsdk.KVCASResult, error) {
	return pluginsdk.KVCompareAndSwap(ctx, k.KV, ns, key, req)
}

type stateReadCountingHost struct {
	pluginsdk.Host
	kv *stateReadCountingKV
}

func (h *stateReadCountingHost) KV() pluginsdk.KV { return h.kv }

func sendOwnerWakeTurn(t *testing.T, svc *Service, tok string) {
	t.Helper()
	ctx := context.Background()
	_, err := svc.PrepareRequest(ctx, PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: 7, LogicalThreadID: "thr-wake", TurnID: "01970000-0000-7000-8000-000000000401",
			PrepareTurnContext: simstate.PrepareTurnContext{TelemetryEnabled: true, Model: "gpt-5.3-codex"},
		},
		TurnAuthInput: TurnAuthInput{
			AccessToken: tok, ChatGPTAccountID: "org_7", PlanType: "enterprise", Originator: "codex-tui",
			UserAgent: "codex-tui/0.179.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.179.0)",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.WaitAsync(ctx); err != nil {
		t.Fatal(err)
	}
}

// startTakeoverNode cold-boots account 7 on node-a, optionally edits the shared cli:state, then
// lets node-b take the owner lease over.
func startTakeoverNode(t *testing.T, ch *clusterHarness, tok string, edit func(*ClientState)) (*Service, *stateReadCountingKV) {
	t.Helper()
	ctx := context.Background()
	a := New(Config{Host: ch.baseHost, Clock: ch.clock, NodeID: "node-a"})
	sendOwnerWakeTurn(t, a, tok)
	a.TriggerOwnerTick(ctx)
	if edit != nil {
		editClientState(t, a, edit)
	}
	if err := a.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}

	host := ch.newNodeHost(t, "node-b")
	kv := &stateReadCountingKV{KV: host.KV()}
	b := New(Config{Host: &stateReadCountingHost{Host: host, kv: kv}, Clock: ch.clock, NodeID: "node-b"})
	t.Cleanup(func() { _ = b.Shutdown(ctx) })
	sendOwnerWakeTurn(t, b, tok)
	b.TriggerOwnerTick(ctx)
	if !b.owners.IsHoldingOwner(7) {
		t.Fatal("node-b did not take the owner lease over")
	}
	return b, kv
}

func editClientState(t *testing.T, svc *Service, edit func(*ClientState)) {
	t.Helper()
	if _, ok := svc.auth.MutateClientState(context.Background(), 7, simstate.BroadcastEventClientStateSync, func(st *ClientState, _ bool) bool {
		edit(st)
		return true
	}); !ok {
		t.Fatal("cli:state edit was not applied")
	}
}

func loadClientState(t *testing.T, svc *Service) ClientState {
	t.Helper()
	raw, ok := svc.Store().ReadBackendOnly(context.Background(), simstate.KeyClientState(7))
	var st ClientState
	if !ok || json.Unmarshal(raw, &st) != nil {
		t.Fatalf("cannot load cli:state: ok=%v raw=%s", ok, raw)
	}
	return st
}

func countRequests(ch *clusterHarness, path string) int {
	n := 0
	for _, r := range ch.snapshotReqs() {
		if strings.Contains(r.URL, path) {
			n++
		}
	}
	return n
}

func TestOwnerWakeThrottledAfterTakeoverOfBootedAccount(t *testing.T) {
	ch := newClusterHarness(t)
	tok := makeJWT(1700000100, 1900000100)
	b, kv := startTakeoverNode(t, ch, tok, nil)

	kv.stateGets.Store(0)
	for range 20 {
		sendOwnerWakeTurn(t, b, tok)
	}
	if got := kv.stateGets.Load(); got != 0 {
		t.Errorf("20 warm requests after a takeover read cli:state %d times, want 0", got)
	}

	// A rotated token still reaches the owner without a cold boot.
	rotated := makeJWT(1700000200, 1900000200)
	sendOwnerWakeTurn(t, b, rotated)
	if auth, ok := b.owners.OwnerAuthSnapshot(7); !ok || auth.AccessToken != rotated {
		t.Errorf("owner does not hold the rotated token (held=%v)", ok)
	}
	if n := countRequests(ch, "/wham/accounts/check"); n != 1 {
		t.Errorf("accounts/check sent %d times, want only node-a's cold boot", n)
	}
}

func TestOwnerWakeAfterTakeoverStillSignalsDueWork(t *testing.T) {
	ch := newClusterHarness(t)
	tok := makeJWT(1700000100, 1900000100)
	b, _ := startTakeoverNode(t, ch, tok, nil)
	booted := loadClientState(t, b)
	auth, ok := b.owners.OwnerAuthSnapshot(7)
	if !ok {
		t.Fatal("owner holds no token")
	}
	w := b.owners.lookupWorker(7)
	nowMs := ch.clock().UnixMilli()

	for _, tc := range []struct {
		name string
		edit func(*ClientState)
		want bool
	}{
		{"nothing due", func(*ClientState) {}, false},
		{"boot not completed", func(st *ClientState) { st.BootCompleted = false }, true},
		{"accounts check due", func(st *ClientState) { st.AccountsCheckDueMs = nowMs }, true},
		{"accounts check due later", func(st *ClientState) { st.AccountsCheckDueMs = nowMs + 1 }, false},
		{"models never fetched", func(st *ClientState) { st.LastModelsMs = 0 }, true},
		{"settings never fetched", func(st *ClientState) { st.SettingsFetched = false }, true},
		{"managed plan without bundle", func(st *ClientState) { st.PlanType, st.LastBundleMs = "enterprise", 0 }, true},
		{"personal plan without bundle", func(st *ClientState) { st.PlanType, st.LastBundleMs = "plus", 0 }, false},
		{"persona flush pending", func(st *ClientState) { st.PendingFlushPersona = &persona.Persona{UserAgent: "old"} }, true},
		{"residency expired", func(st *ClientState) { st.ProcessResidentUntilMs = nowMs }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := booted
			tc.edit(&st)
			before := w.currentWakeSeq()
			b.owners.WakeOrUpdate(7, auth, st, false)
			if got := w.currentWakeSeq() != before; got != tc.want {
				t.Errorf("wake = %v, want %v", got, tc.want)
			}
			if err := b.WaitAsync(context.Background()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestOwnerTakeoverRunsOutstandingColdBoot(t *testing.T) {
	tok := makeJWT(1700000100, 1900000100)

	t.Run("step left by the previous owner", func(t *testing.T) {
		ch := newClusterHarness(t)
		b, _ := startTakeoverNode(t, ch, tok, func(st *ClientState) { st.SettingsFetched = false })
		if st := loadClientState(t, b); !st.SettingsFetched {
			t.Error("node-b did not finish the settings step")
		}
	})

	t.Run("residency expires on the same node and after a takeover", func(t *testing.T) {
		ch := newClusterHarness(t)
		ctx := context.Background()
		a := New(Config{Host: ch.baseHost, Clock: ch.clock, NodeID: "node-a"})
		t.Cleanup(func() { _ = a.Shutdown(ctx) })
		sendOwnerWakeTurn(t, a, tok)
		a.TriggerOwnerTick(ctx)
		if n := countRequests(ch, "/wham/accounts/check"); n != 1 {
			t.Fatalf("initial cold boot sent accounts/check %d times, want 1", n)
		}

		// Expiring residency on the same owner node that already ran cold boot
		// once must dispatch cold boot again even when a request advances
		// ProcessResidentUntilMs first.
		editClientState(t, a, func(st *ClientState) { st.ProcessResidentUntilMs = ch.clock().UnixMilli() })
		sendOwnerWakeTurn(t, a, tok)
		if st := loadClientState(t, a); !st.BootCompleted {
			t.Error("expired residency on the original owner node was not booted again")
		}
		if n := countRequests(ch, "/wham/accounts/check"); n != 2 {
			t.Errorf("accounts/check after same-node residency expiry sent %d times, want 2", n)
		}

		// AccountsCheckDueMs backoff becoming due on the same owner node must also run.
		editClientState(t, a, func(st *ClientState) { st.AccountsCheckDueMs = ch.clock().UnixMilli() })
		sendOwnerWakeTurn(t, a, tok)
		if n := countRequests(ch, "/wham/accounts/check"); n != 3 {
			t.Errorf("accounts/check after due timer on same node sent %d times, want 3", n)
		}
	})

	t.Run("residency expires twice after the takeover", func(t *testing.T) {
		ch := newClusterHarness(t)
		b, _ := startTakeoverNode(t, ch, tok, nil)
		for want := 2; want <= 3; want++ {
			editClientState(t, b, func(st *ClientState) { st.ProcessResidentUntilMs = ch.clock().UnixMilli() })
			sendOwnerWakeTurn(t, b, tok)
			if st := loadClientState(t, b); !st.BootCompleted {
				t.Errorf("round %d: expired residency was not booted again", want)
			}
			if n := countRequests(ch, "/wham/accounts/check"); n != want {
				t.Errorf("round %d: accounts/check sent %d times, want %d", want, n, want)
			}
		}
	})
}
