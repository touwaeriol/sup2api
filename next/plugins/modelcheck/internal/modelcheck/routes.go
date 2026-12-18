package modelcheck

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"

	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/model"
	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/rules"
	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/verifier"
)

// maxAccountIDs bounds the account ids of GET /summary and GET /mismatched.
const maxAccountIDs = 500

func (p *Plugin) routes() {
	p.Handle("GET", "/verifiers", p.getVerifiers)
	p.Handle("GET", "/catalog", p.getCatalog)
	p.Handle("GET", "/config", p.getConfig)
	p.Handle("PUT", "/config", p.putConfig)
	p.Handle("PUT", "/accounts/override", p.putOverride)
	p.Handle("GET", "/results", p.getResults)
	p.Handle("GET", "/summary", p.getSummary)
	p.Handle("GET", "/mismatched", p.getMismatched)
	p.Handle("GET", "/history", p.getHistory)
	p.Handle("POST", "/run", p.postRun)
}

func unavailable(err error) *pluginv1.HTTPResponse { return pluginsdk.Unavailable(err.Error()) }

// ---------------------------------------------------------------- GET /verifiers

type verifierItem struct {
	ID     string                 `json:"id"`
	Name   manifest.LocalizedText `json:"name"`
	Models []string               `json:"models"`
}

func (p *Plugin) getVerifiers(context.Context, *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	items := []verifierItem{}
	for _, v := range p.verifiers.List() {
		models := v.Models()
		if models == nil {
			models = []string{}
		}
		items = append(items, verifierItem{ID: v.ID(), Name: v.Name(), Models: models})
	}
	return pluginsdk.DataResponse(map[string]any{"items": items}), nil
}

// ---------------------------------------------------------------- GET /catalog

type catalogGroup struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type catalogAccount struct {
	ID                int64    `json:"id"`
	Name              string   `json:"name"`
	PluginKey         string   `json:"plugin_key"`
	Type              string   `json:"type"`
	Status            string   `json:"status"`
	GroupIDs          []int64  `json:"group_ids"`
	NativeProtocols   []string `json:"native_protocols"`
	InspectableModels []string `json:"inspectable_models"`
}

func (p *Plugin) getCatalog(ctx context.Context, _ *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	cat, err := p.catalog(ctx)
	if err != nil {
		return unavailable(err), nil
	}
	groups := make([]catalogGroup, 0, len(cat.groups))
	for _, g := range cat.groups {
		groups = append(groups, catalogGroup{ID: g.GetId(), Name: g.GetName()})
	}
	accounts := make([]catalogAccount, 0, len(cat.accounts))
	for _, a := range cat.accounts {
		accounts = append(accounts, catalogAccount{
			ID: a.GetId(), Name: a.GetName(), PluginKey: a.GetPluginKey(), Type: a.GetType(), Status: a.GetStatus(),
			GroupIDs: nonNil(a.GetGroupIds()), NativeProtocols: nonNil(a.GetNativeProtocols()),
			InspectableModels: ruleAccount(a).Inspectable(),
		})
	}
	return pluginsdk.DataResponse(map[string]any{"groups": groups, "accounts": accounts}), nil
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// ---------------------------------------------------------------- /config

func (p *Plugin) getConfig(ctx context.Context, _ *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	s, err := p.store(ctx)
	if err != nil {
		return unavailable(err), nil
	}
	cfg, err := s.loadConfig(ctx)
	if err != nil {
		return unavailable(err), nil
	}
	return pluginsdk.DataResponse(cfg), nil
}

type putConfigBody struct {
	Version int64        `json:"version"`
	Config  rules.Config `json:"config"`
}

// configResponse is what PUT /config answers: the saved configuration, and
// what went wrong after saving it.
type configResponse struct {
	storedConfig
	Warnings []string `json:"warnings,omitempty"`
}

// putConfig replaces the configuration; version must be the one read.
func (p *Plugin) putConfig(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	var body putConfigBody
	if err := pluginsdk.DecodeJSON(req, &body); err != nil {
		return pluginsdk.BadRequest("", "invalid_json", err.Error()), nil
	}
	if err := body.Config.Normalize(p.verifiers.Has); err != nil {
		return pluginsdk.BadRequest("config", "invalid", err.Error()), nil
	}
	s, err := p.store(ctx)
	if err != nil {
		return unavailable(err), nil
	}
	prev, err := s.loadConfig(ctx)
	if err != nil {
		return unavailable(err), nil
	}
	saved, err := s.saveConfig(ctx, body.Config, body.Version)
	if errors.Is(err, errVersionConflict) {
		return conflict(), nil
	}
	if err != nil {
		return unavailable(err), nil
	}
	return pluginsdk.DataResponse(configResponse{storedConfig: saved, Warnings: p.afterSave(ctx, s, prev.Config, saved.Config)}), nil
}

func conflict() *pluginv1.HTTPResponse {
	return pluginsdk.ErrorResponse(http.StatusConflict, "conflict", "the configuration was changed meanwhile, reload it / 配置已被修改，请刷新后重试")
}

// afterSave registers the runtime tasks of the new configuration, queues
// the targets it added (trigger_on_add) and tells the other nodes. What
// fails is returned as warnings: the configuration is saved.
func (p *Plugin) afterSave(ctx context.Context, s store, prev, cfg rules.Config) []string {
	var warnings []string
	if err := p.syncTasks(ctx, cfg); err != nil {
		p.log.Warn("modelcheck: register the runtime tasks failed", "error", err.Error())
		warnings = append(warnings, "register the scheduled tasks: "+err.Error())
	}
	if cfg.Enabled && cfg.TriggerOnAdd {
		if err := p.queueAdded(ctx, s, prev, cfg); err != nil {
			warnings = append(warnings, "queue the added verifications: "+err.Error())
		}
	}
	p.publish(ctx)
	return warnings
}

// queueAdded queues the pairs cfg verifies that prev did not and that were
// never verified.
func (p *Plugin) queueAdded(ctx context.Context, s store, prev, cfg rules.Config) error {
	cat, err := p.catalog(ctx)
	if err != nil {
		return err
	}
	before := map[pairKey]bool{}
	for _, e := range plan(prev, cat) {
		for _, pr := range e.pairs() {
			before[pr.key()] = true
		}
	}
	entries := plan(cfg, cat)
	results, err := s.results(ctx, accountIDsOf(entries))
	if err != nil {
		return err
	}
	var added []pair
	for _, e := range entries {
		for _, pr := range e.probePairs() {
			if _, done := results[pr.key()]; !before[pr.key()] && !done {
				added = append(added, pr)
			}
		}
	}
	_, err = p.enqueue(ctx, s, added)
	return err
}

func accountIDsOf(entries []entry) []int64 {
	ids := make([]int64, len(entries))
	for i, e := range entries {
		ids[i] = e.account.GetId()
	}
	return ids
}

// ---------------------------------------------------------------- PUT /accounts/override

type overrideBody struct {
	AccountID int64    `json:"account_id"`
	Mode      string   `json:"mode"`
	Models    []string `json:"models"`
	Verifier  string   `json:"verifier,omitempty"`
}

// putOverride sets (custom, exempt) or removes (follow) the override of one
// account; concurrent saves are retried on the newer version.
func (p *Plugin) putOverride(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	var body overrideBody
	if err := pluginsdk.DecodeJSON(req, &body); err != nil {
		return pluginsdk.BadRequest("", "invalid_json", err.Error()), nil
	}
	if body.AccountID <= 0 {
		return pluginsdk.BadRequest("account_id", "required", "account_id must be an account id"), nil
	}
	o := rules.AccountOverride{Mode: body.Mode, Models: body.Models, Verifier: body.Verifier}
	if err := rules.NormalizeOverride(&o, p.verifiers.Has); err != nil {
		return pluginsdk.BadRequest("override", "invalid", err.Error()), nil
	}
	s, err := p.store(ctx)
	if err != nil {
		return unavailable(err), nil
	}
	key := strconv.FormatInt(body.AccountID, 10)
	for range 5 {
		prev, err := s.loadConfig(ctx)
		if err != nil {
			return unavailable(err), nil
		}
		cfg := prev.Config
		cfg.Accounts = make(map[string]rules.AccountOverride, len(prev.Config.Accounts)+1)
		for k, v := range prev.Config.Accounts {
			cfg.Accounts[k] = v
		}
		if o.Mode == rules.ModeFollow {
			delete(cfg.Accounts, key)
		} else {
			cfg.Accounts[key] = o
		}
		saved, err := s.saveConfig(ctx, cfg, prev.Version)
		if errors.Is(err, errVersionConflict) {
			continue
		}
		if err != nil {
			return unavailable(err), nil
		}
		warnings := p.afterSave(ctx, s, prev.Config, cfg)
		var out *overrideBody // null once the account follows its groups again
		if o.Mode != rules.ModeFollow {
			out = &overrideBody{AccountID: body.AccountID, Mode: o.Mode, Models: o.Models, Verifier: o.Verifier}
		}
		return pluginsdk.DataResponse(map[string]any{
			"version": saved.Version, "updated_at": saved.UpdatedAt,
			"override": out, "warnings": warnings,
		}), nil
	}
	return conflict(), nil
}

// ---------------------------------------------------------------- reading results

// view is the configuration, the catalog, the plan and the results, read
// for one request.
type view struct {
	cfg     storedConfig
	cat     *catalog
	entries []entry
	results map[pairKey]model.Result
}

// view reads what the result routes show; accountIDs nil reads the
// results of every planned account.
func (p *Plugin) view(ctx context.Context, accountIDs []int64) (*view, *pluginv1.HTTPResponse) {
	s, err := p.store(ctx)
	if err != nil {
		return nil, unavailable(err)
	}
	cfg, err := s.loadConfig(ctx)
	if err != nil {
		return nil, unavailable(err)
	}
	cat, err := p.catalog(ctx)
	if err != nil {
		return nil, unavailable(err)
	}
	entries := plan(cfg.Config, cat)
	if accountIDs != nil {
		entries = slices.DeleteFunc(entries, func(e entry) bool { return !slices.Contains(accountIDs, e.account.GetId()) })
	}
	results, err := s.results(ctx, accountIDsOf(entries))
	if err != nil {
		return nil, unavailable(err)
	}
	return &view{cfg: cfg, cat: cat, entries: entries, results: results}, nil
}

type resultItem struct {
	AccountID         int64                `json:"account_id"`
	AccountName       string               `json:"account_name"`
	PluginKey         string               `json:"plugin_key"`
	AccountType       string               `json:"account_type"`
	AccountStatus     string               `json:"account_status"`
	NativeProtocol    string               `json:"native_protocol"`
	Source            string               `json:"source"`
	SourceGroupIDs    []int64              `json:"source_group_ids"`
	Model             string               `json:"model"`
	Verifier          string               `json:"verifier"`
	State             string               `json:"state"`
	TopModel          string               `json:"top_model"`
	TopProbability    float64              `json:"top_probability"`
	ProbabilityStatus string               `json:"probability_status"`
	TopCandidates     []verifier.Candidate `json:"top_candidates"`
	RoundsCompleted   int                  `json:"rounds_completed"`
	ValidSamples      int                  `json:"valid_samples"`
	ReferenceBuiltAt  string               `json:"reference_built_at"`
	Message           string               `json:"message"`
	CheckedAt         *time.Time           `json:"checked_at"`
}

func (v *view) item(e entry, mt rules.ModelTarget) resultItem {
	a := e.account
	it := resultItem{
		AccountID: a.GetId(), AccountName: a.GetName(), PluginKey: a.GetPluginKey(), AccountType: a.GetType(),
		AccountStatus: a.GetStatus(), Source: e.target.Source, SourceGroupIDs: nonNil(e.target.SourceGroupIDs),
		Model: mt.Model, Verifier: mt.Verifier, State: StatePending, TopCandidates: []verifier.Candidate{},
	}
	if ps := a.GetNativeProtocols(); len(ps) > 0 {
		it.NativeProtocol = ps[0]
	}
	r, ok := v.results[pairKey{a.GetId(), mt.Model}]
	if !ok {
		return it
	}
	it.State, it.TopModel, it.TopProbability, it.ProbabilityStatus = r.State, r.TopModel, r.TopProbability, r.ProbabilityStatus
	it.RoundsCompleted, it.ValidSamples, it.Message, it.CheckedAt = r.RoundsCompleted, r.ValidSamples, r.Message, r.CheckedAt
	it.ReferenceBuiltAt = r.ReferenceBuiltAt
	if r.Protocol != "" {
		it.NativeProtocol = r.Protocol
	}
	if r.Verifier != "" {
		it.Verifier = r.Verifier
	}
	if len(r.TopCandidates) > 0 {
		_ = json.Unmarshal(r.TopCandidates, &it.TopCandidates)
	}
	return it
}

var resultStates = []string{model.StateMatched, model.StateMismatched, model.StateLowConfidence, model.StateInsufficient, StatePending, model.StateRunning, model.StateError}

// badState answers a state outside resultStates.
func badState() *pluginv1.HTTPResponse {
	return pluginsdk.BadRequest("state", "invalid", "state must be one of "+strings.Join(resultStates, ", "))
}

// getResults lists the verified (account, model) pairs with their latest
// verdict; stats count every state of the filtered pairs.
func (p *Plugin) getResults(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	f := filter{q: strings.TrimSpace(pluginsdk.Query(req, "q")), state: pluginsdk.Query(req, "state")}
	if f.state != "" && !slices.Contains(resultStates, f.state) {
		return badState(), nil
	}
	var bad *pluginv1.HTTPResponse
	if f.groupID, bad = queryID(req, "group_id"); bad != nil {
		return bad, nil
	}
	accountID, bad := queryID(req, "account_id")
	if bad != nil {
		return bad, nil
	}
	if accountID > 0 {
		f.accountIDs = []int64{accountID}
	}
	if m := strings.TrimSpace(pluginsdk.Query(req, "model")); m != "" {
		f.models = []string{m}
	}
	page, size := pluginsdk.Pagination(req, 20)
	v, resp := p.view(ctx, f.accountIDs)
	if resp != nil {
		return resp, nil
	}
	var stats counts
	items := []resultItem{}
	for _, e := range v.entries {
		for _, mt := range e.target.Models {
			state := stateOf(v.results, pairKey{e.account.GetId(), mt.Model})
			if !f.match(e.account, mt.Model, state, false) {
				continue
			}
			stats.add(state)
			if f.state == "" || f.state == state {
				items = append(items, v.item(e, mt))
			}
		}
	}
	total := len(items)
	from := min((page-1)*size, total)
	return pluginsdk.DataResponse(map[string]any{
		"stats": stats,
		"items": items[from:min(from+size, total)],
		"page":  pluginsdk.Page{Page: page, PageSize: size, Total: int64(total)},
	}), nil
}

func queryID(req *pluginv1.HTTPRequest, name string) (int64, *pluginv1.HTTPResponse) {
	raw := strings.TrimSpace(pluginsdk.Query(req, name))
	if raw == "" {
		return 0, nil
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, pluginsdk.BadRequest(name, "invalid", name+" must be a positive id")
	}
	return id, nil
}

type summaryModel struct {
	Model             string  `json:"model"`
	State             string  `json:"state"`
	TopModel          string  `json:"top_model"`
	TopProbability    float64 `json:"top_probability"`
	ProbabilityStatus string  `json:"probability_status"`
	ValidSamples      int     `json:"valid_samples"`
}

type accountSummary struct {
	counts
	Source    string         `json:"source"`
	CheckedAt *time.Time     `json:"checked_at"`
	Models    []summaryModel `json:"models"`
}

// getSummary sums up the verification of the listed accounts (the account
// list's badges); accounts with nothing to verify are left out.
func (p *Plugin) getSummary(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	ids := []int64{}
	for _, part := range strings.Split(pluginsdk.Query(req, "account_ids"), ",") {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		id, err := strconv.ParseInt(part, 10, 64)
		if err != nil || id <= 0 {
			return pluginsdk.BadRequest("account_ids", "invalid", "account_ids must be positive ids separated by commas"), nil
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	if len(ids) > maxAccountIDs {
		return pluginsdk.BadRequest("account_ids", "too_many", "at most 500 account ids"), nil
	}
	out := map[string]accountSummary{}
	if len(ids) == 0 {
		return pluginsdk.DataResponse(map[string]any{"accounts": out}), nil
	}
	v, resp := p.view(ctx, ids)
	if resp != nil {
		return resp, nil
	}
	for _, e := range v.entries {
		sum := accountSummary{Source: e.target.Source, Models: []summaryModel{}}
		for _, mt := range e.target.Models {
			it := v.item(e, mt)
			sum.add(it.State)
			sum.Models = append(sum.Models, summaryModel{Model: it.Model, State: it.State, TopModel: it.TopModel, TopProbability: it.TopProbability,
				ProbabilityStatus: it.ProbabilityStatus, ValidSamples: it.ValidSamples})
			if it.CheckedAt != nil && (sum.CheckedAt == nil || it.CheckedAt.After(*sum.CheckedAt)) {
				sum.CheckedAt = it.CheckedAt
			}
		}
		if sum.Total > 0 {
			out[strconv.FormatInt(e.account.GetId(), 10)] = sum
		}
	}
	return pluginsdk.DataResponse(map[string]any{"accounts": out}), nil
}

// getMismatched lists the accounts with a verified model whose latest
// verdict is a mismatch (the first maxAccountIDs ids; count is all).
func (p *Plugin) getMismatched(ctx context.Context, _ *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	v, resp := p.view(ctx, nil)
	if resp != nil {
		return resp, nil
	}
	ids := []int64{}
	count := 0
	for _, e := range v.entries {
		if slices.ContainsFunc(e.target.Models, func(mt rules.ModelTarget) bool {
			return stateOf(v.results, pairKey{e.account.GetId(), mt.Model}) == model.StateMismatched
		}) {
			count++
			if len(ids) < maxAccountIDs {
				ids = append(ids, e.account.GetId())
			}
		}
	}
	return pluginsdk.DataResponse(map[string]any{"count": count, "account_ids": ids}), nil
}

// ---------------------------------------------------------------- GET /history

type historyItem struct {
	ID               int64           `json:"id"`
	Model            string          `json:"model"`
	State            string          `json:"state"`
	ReferenceBuiltAt string          `json:"reference_built_at"`
	CheckedAt        time.Time       `json:"checked_at"`
	Summary          json.RawMessage `json:"summary"`
	Rounds           json.RawMessage `json:"rounds"`
}

// getHistory lists the last verifications of an account (of one model with
// model=), newest first per model: their verdicts and what every probe
// sent and got (runRetention per model).
func (p *Plugin) getHistory(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	accountID, bad := queryID(req, "account_id")
	if bad != nil {
		return bad, nil
	}
	if accountID == 0 {
		return pluginsdk.BadRequest("account_id", "required", "account_id is required"), nil
	}
	s, err := p.store(ctx)
	if err != nil {
		return unavailable(err), nil
	}
	runs, err := s.runs(ctx, accountID, strings.TrimSpace(pluginsdk.Query(req, "model")))
	if err != nil {
		return unavailable(err), nil
	}
	items := make([]historyItem, len(runs))
	for i, r := range runs {
		items[i] = historyItem{ID: r.ID, Model: r.Model, State: r.State, ReferenceBuiltAt: r.ReferenceBuiltAt,
			CheckedAt: r.CheckedAt, Summary: r.Summary, Rounds: r.Rounds}
	}
	return pluginsdk.DataResponse(map[string]any{"items": items}), nil
}

// ---------------------------------------------------------------- POST /run

type runBody struct {
	AccountIDs []int64  `json:"account_ids"`
	GroupID    int64    `json:"group_id"`
	Models     []string `json:"models"`
	State      string   `json:"state"`
}

// postRun queues the verification of the selected pairs (all without a
// selection); the account list's bulk action posts {"account_ids": [...]}.
func (p *Plugin) postRun(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	var body runBody
	if len(req.GetBody()) > 0 {
		if err := pluginsdk.DecodeJSON(req, &body); err != nil {
			return pluginsdk.BadRequest("", "invalid_json", err.Error()), nil
		}
	}
	if body.State != "" && !slices.Contains(resultStates, body.State) {
		return badState(), nil
	}
	f := filter{groupID: body.GroupID, models: body.Models, state: body.State}
	var ids []int64
	if len(body.AccountIDs) > 0 {
		f.accountIDs, ids = body.AccountIDs, body.AccountIDs
	}
	v, resp := p.view(ctx, ids)
	if resp != nil {
		return resp, nil
	}
	if !v.cfg.Config.Enabled {
		return pluginsdk.DataResponse(map[string]any{"queued": 0}), nil
	}
	s, err := p.store(ctx)
	if err != nil {
		return unavailable(err), nil
	}
	queued, err := p.enqueue(ctx, s, selectPairs(v.entries, v.results, f))
	if err != nil {
		return unavailable(err), nil
	}
	return pluginsdk.DataResponse(map[string]any{"queued": queued}), nil
}
