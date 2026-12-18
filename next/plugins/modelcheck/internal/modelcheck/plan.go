package modelcheck

import (
	"cmp"
	"context"
	"slices"
	"strings"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"

	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/model"
	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/rules"
)

// StatePending is the state of a target never verified (no result row).
const StatePending = "pending"

// catalog is what ListInspectableAccounts returned.
type catalog struct {
	groups   []*pluginv1.InspectableGroup
	accounts []*pluginv1.InspectableAccount
	byID     map[int64]*pluginv1.InspectableAccount
}

func (p *Plugin) catalog(ctx context.Context) (*catalog, error) {
	if p.host == nil {
		return nil, pluginsdk.ErrHostNotReady
	}
	resp, err := pluginsdk.ListInspectableAccounts(ctx, p.host)
	if err != nil {
		return nil, err
	}
	c := &catalog{groups: resp.GetGroups(), accounts: resp.GetAccounts(), byID: map[int64]*pluginv1.InspectableAccount{}}
	for _, a := range c.accounts {
		c.byID[a.GetId()] = a
	}
	return c, nil
}

func ruleAccount(a *pluginv1.InspectableAccount) rules.Account {
	return rules.Account{
		ID: a.GetId(), GroupIDs: a.GetGroupIds(), Models: a.GetModels(), DefaultModels: a.GetDefaultModels(),
		NativeProtocols: a.GetNativeProtocols(), NonInspectableModels: a.GetNonInspectableModels(),
	}
}

// entry is one account the configuration verifies something on; verified
// tells whether its status is verified (rules.Config.Verifies).
type entry struct {
	account  *pluginv1.InspectableAccount
	target   rules.Target
	verified bool
}

// plan lists the accounts with a target, by id.
func plan(cfg rules.Config, cat *catalog) []entry {
	var out []entry
	for _, a := range cat.accounts {
		if t := cfg.Target(ruleAccount(a)); len(t.Models) > 0 {
			out = append(out, entry{account: a, target: t, verified: cfg.Verifies(a.GetStatus())})
		}
	}
	slices.SortFunc(out, func(x, y entry) int { return cmp.Compare(x.account.GetId(), y.account.GetId()) })
	return out
}

// pair is one (account, model) to verify and its verifier.
type pair struct {
	AccountID int64
	Model     string
	Verifier  string
}

func (pr pair) key() pairKey { return pairKey{pr.AccountID, pr.Model} }

func (e entry) pairs() []pair {
	out := make([]pair, len(e.target.Models))
	for i, m := range e.target.Models {
		out[i] = pair{AccountID: e.account.GetId(), Model: m.Model, Verifier: m.Verifier}
	}
	return out
}

// probePairs are the pairs of the entry to queue: none when the
// configuration does not verify its account's status.
func (e entry) probePairs() []pair {
	if !e.verified {
		return nil
	}
	return e.pairs()
}

// stateOf is a pair's state: its result's, pending without one.
func stateOf(results map[pairKey]model.Result, k pairKey) string {
	if r, ok := results[k]; ok {
		return r.State
	}
	return StatePending
}

// counts are the states of a set of pairs.
type counts struct {
	Total         int `json:"total"`
	Matched       int `json:"matched"`
	Mismatched    int `json:"mismatched"`
	LowConfidence int `json:"low_confidence"`
	Insufficient  int `json:"insufficient"`
	Pending       int `json:"pending"`
	Running       int `json:"running"`
	Error         int `json:"error"`
}

func (c *counts) add(state string) {
	c.Total++
	switch state {
	case model.StateMatched:
		c.Matched++
	case model.StateMismatched:
		c.Mismatched++
	case model.StateLowConfidence:
		c.LowConfidence++
	case model.StateInsufficient:
		c.Insufficient++
	case model.StateRunning:
		c.Running++
	case model.StateError:
		c.Error++
	default:
		c.Pending++
	}
}

// filter selects pairs of a plan.
type filter struct {
	accountIDs []int64
	groupID    int64
	q          string
	models     []string
	state      string
}

func (f filter) account(a *pluginv1.InspectableAccount) bool {
	if len(f.accountIDs) > 0 && !slices.Contains(f.accountIDs, a.GetId()) {
		return false
	}
	return f.groupID <= 0 || slices.Contains(a.GetGroupIds(), f.groupID)
}

// match tells whether the pair passes; withState false skips the state test
// (the statistics count every state).
func (f filter) match(a *pluginv1.InspectableAccount, modelName, state string, withState bool) bool {
	if !f.account(a) {
		return false
	}
	if len(f.models) > 0 && !slices.ContainsFunc(f.models, func(m string) bool { return strings.EqualFold(strings.TrimSpace(m), modelName) }) {
		return false
	}
	if f.q != "" {
		q := strings.ToLower(f.q)
		if !strings.Contains(strings.ToLower(a.GetName()), q) && !strings.Contains(strings.ToLower(modelName), q) {
			return false
		}
	}
	return !withState || f.state == "" || f.state == state
}

// selectPairs lists the pairs of the plan the filter selects, but those of
// accounts that may not be probed.
func selectPairs(entries []entry, results map[pairKey]model.Result, f filter) []pair {
	var out []pair
	for _, e := range entries {
		for _, pr := range e.probePairs() {
			if f.match(e.account, pr.Model, stateOf(results, pr.key()), true) {
				out = append(out, pr)
			}
		}
	}
	return out
}
