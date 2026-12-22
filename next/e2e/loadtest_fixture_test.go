package e2e

import (
	"fmt"
	"net/http"
	"os"
	"strconv"
	"sync"
	"testing"
)

// TestLoadtestFixture is not a check: with LT_FIXTURE=1 it creates the tenant
// of a deploy/loadtest k6 run (one user with a large balance, a group, one
// anthropic account on the mock and an API key) on the core of E2E_BASE_URL,
// and prints what billing.js and local/run-e2e.sh need. See
// deploy/loadtest/README.md (local run without Docker).
func TestLoadtestFixture(t *testing.T) {
	if os.Getenv("LT_FIXTURE") == "" {
		t.Skip("set LT_FIXTURE=1 to create a load test tenant")
	}
	e := Setup(t)
	tn := e.NewTenant(e.Admin(), TenantOpts{Accounts: 1, Balance: "100000"})
	t.Logf("USER_ID=%d ACCOUNT_ID=%d MODEL=%s API_KEY=%s", tn.User.UserID, tn.Accounts[0].ID, tn.Model, tn.APIKey)
}

// chainModel is the model of the full-chain load test; its price is RunPrice.
const chainModel = "claude-loadtest"

// TestLoadtestChainAccounts is not a check either: with LT_CHAIN_ACCOUNTS=N it
// creates the accounts lt-acct-00000.. up to N that are missing, each with an
// upstream key of its own (sk-lt-acct-NNNNN, how the mock tells accounts
// apart), in the group LT_CHAIN_GROUP, and the price of chainModel. See
// deploy/loadtest/chain/fixture.sh.
func TestLoadtestChainAccounts(t *testing.T) {
	want, _ := strconv.Atoi(os.Getenv("LT_CHAIN_ACCOUNTS"))
	if want == 0 {
		t.Skip("set LT_CHAIN_ACCOUNTS to create the accounts of the full-chain load test")
	}
	group, err := strconv.ParseInt(os.Getenv("LT_CHAIN_GROUP"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	e := Setup(t)
	admin := e.Admin()
	have := map[string]bool{}
	for _, a := range admin.ListAll(t, "/accounts") {
		have[a.Get("name").String()] = true
	}
	if !have["lt-acct-00000"] {
		e.CreatePrice(admin, map[string]any{"model": chainModel, "mode": "visual", "config": RunPriceConfig(), "note": "load test"})
	}
	next := make(chan int)
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			for i := range next {
				r := admin.API(t, http.MethodPost, "/accounts", map[string]any{
					"name": fmt.Sprintf("lt-acct-%05d", i), "plugin_key": AnthropicPlugin, "type": AnthropicAPIKey,
					"group_ids": []int64{group}, "proxy_id": nil, "priority": 10, "max_concurrency": 4, "schedulable": true,
					"credentials": map[string]any{"api_key": fmt.Sprintf("sk-lt-acct-%05d", i), "base_url": e.MockInternalURL},
				})
				if r.Status/100 != 2 {
					t.Errorf("account %d: %s", i, r)
				}
			}
		})
	}
	for i := range want {
		if !have[fmt.Sprintf("lt-acct-%05d", i)] {
			next <- i
		}
	}
	close(next)
	wg.Wait()
}
