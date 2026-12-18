package modelcheck

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pgdb"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"

	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/model"
	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/rules"
	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/verifier"
)

// TestLowConfidenceJudgesNothing: a verdict whose top candidate stays under
// 75% is stored as low_confidence, counted apart, and neither disables nor
// clears the account.
func TestLowConfidenceJudgesNothing(t *testing.T) {
	e := newEnv(t)
	e.putConfig(func(c *rules.Config) {
		c.AutoDisableOnMismatch = true
		c.Accounts = map[string]rules.AccountOverride{"10": {Mode: rules.ModeCustom, Models: []string{"gpt-5"}}}
	})
	e.ver.mu.Lock()
	e.ver.low["gpt-5"] = true
	e.ver.top["gpt-5"] = "gpt-5.6-luna"
	e.ver.mu.Unlock()
	if q := e.postRun(map[string]any{"account_ids": []int64{10}}); q != 1 {
		t.Fatalf("queued %d", q)
	}
	if n := e.runQueued(); n != 1 {
		t.Fatalf("ran %d", n)
	}
	r := e.results(map[string]string{"state": model.StateLowConfidence})
	if r.Stats != (counts{Total: 1, LowConfidence: 1}) || len(r.Items) != 1 {
		t.Fatalf("results = %+v", r)
	}
	it := r.Items[0]
	if it.ReferenceBuiltAt != "2026-12-14T11:57:33.071Z" || it.TopModel != "gpt-5.6-luna" || it.TopProbability != 0.6 ||
		it.ProbabilityStatus != verifier.ProbabilityCalibrated || it.RoundsCompleted != 1 {
		t.Fatalf("item = %+v", it)
	}
	if states := e.takeStates(); len(states) != 0 {
		t.Fatalf("states = %v", states)
	}
	var sum struct {
		Accounts map[string]accountSummary `json:"accounts"`
	}
	e.do("GET", "/summary", map[string]string{"account_ids": "10"}, nil, http.StatusOK, &sum)
	if s := sum.Accounts["10"]; s.LowConfidence != 1 || len(s.Models) != 1 || s.Models[0].State != model.StateLowConfidence {
		t.Fatalf("summary = %+v", sum.Accounts)
	}
}

type historyPage struct {
	Items []struct {
		ID               int64            `json:"id"`
		Model            string           `json:"model"`
		State            string           `json:"state"`
		ReferenceBuiltAt string           `json:"reference_built_at"`
		CheckedAt        time.Time        `json:"checked_at"`
		Summary          runSummary       `json:"summary"`
		Rounds           []verifier.Trace `json:"rounds"`
	} `json:"items"`
}

// TestHistoryKeepsFive: every verification adds a run to the history of
// its pair; the newest runRetention are kept and served newest first.
func TestHistoryKeepsFive(t *testing.T) {
	e := newEnv(t)
	e.putConfig(func(c *rules.Config) {
		c.Accounts = map[string]rules.AccountOverride{"10": {Mode: rules.ModeCustom, Models: []string{"gpt-5", "gpt-6.1-sol"}}}
	})
	for range runRetention + 2 {
		e.postRun(map[string]any{"account_ids": []int64{10}})
		if n := e.runQueued(); n != 2 {
			t.Fatalf("ran %d", n)
		}
	}
	var all, one historyPage
	e.do("GET", "/history", map[string]string{"account_id": "10"}, nil, http.StatusOK, &all)
	e.do("GET", "/history", map[string]string{"account_id": "10", "model": "gpt-5"}, nil, http.StatusOK, &one)
	if len(all.Items) != 2*runRetention || len(one.Items) != runRetention {
		t.Fatalf("history: %d runs, %d of gpt-5", len(all.Items), len(one.Items))
	}
	for i, it := range one.Items {
		if it.Model != "gpt-5" || it.State != model.StateMatched || it.ReferenceBuiltAt == "" || len(it.Rounds) != 1 ||
			it.Summary.ValidSamples != 3 || it.Summary.Protocol != "openai.responses" {
			t.Fatalf("run %d = %+v", i, it)
		}
		if i > 0 && it.ID >= one.Items[i-1].ID {
			t.Fatalf("not newest first: %d after %d", it.ID, one.Items[i-1].ID)
		}
		if a := it.Rounds[0].Samples[0].Attempts; len(a) != 1 || a[0].Outcome != verifier.OutcomeOK || a[0].Text != "1 2 3" {
			t.Fatalf("trace = %+v", it.Rounds[0])
		}
	}
	e.do("GET", "/history", nil, nil, http.StatusBadRequest, nil)
}

// TestMigrationAddsVotesAndHistory: 0003 adds the vote and reference
// columns to the results written before it, and the history table.
func TestMigrationAddsVotesAndHistory(t *testing.T) {
	dsn, schema := pluginsdktest.NewSchema(t, "plg_modelcheck_h")
	before := t.TempDir()
	for _, name := range []string{"0001_init.sql", "0002_insufficient.sql"} {
		sql, err := os.ReadFile(filepath.Join("..", "..", "migrations", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(before, name), sql, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	pluginsdktest.ApplyMigrations(t, dsn, schema, before)
	db, err := pgdb.Open(dsn, pgdb.Options{SearchPath: schema, MaxConns: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pgdb.Close(db) })
	old := model.Result{AccountID: 1, Model: "gpt-5", Verifier: "ikale", State: model.StateMatched, TopModel: "gpt-5", TopProbability: 0.9,
		ProbabilityStatus: verifier.ProbabilityCalibrated, TopCandidates: json.RawMessage(`[]`), ValidSamples: 3}
	cols := []string{"account_id", "model", "verifier", "state", "top_model", "top_probability", "probability_status", "top_candidates", "valid_samples"}
	if err := db.Select(cols).Create(&old).Error; err != nil {
		t.Fatal(err)
	}
	pluginsdktest.ApplyMigrations(t, dsn, schema, filepath.Join("..", "..", "migrations"))
	s := store{db: db}
	got, err := s.results(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if r := got[pairKey{1, "gpt-5"}]; r.State != model.StateMatched || r.RoundsPlanned != 0 || r.ReferenceBuiltAt != "" {
		t.Fatalf("after 0003: %+v", r)
	}
	run := model.Run{AccountID: 1, Model: "gpt-5", State: model.StateMatched, Summary: json.RawMessage(`{}`), Rounds: json.RawMessage(`[]`),
		CheckedAt: time.Now().UTC()}
	if err := s.saveRun(context.Background(), run); err != nil {
		t.Fatal(err)
	}
	if runs, err := s.runs(context.Background(), 1, ""); err != nil || len(runs) != 1 || runs[0].ID == 0 {
		t.Fatalf("runs = %+v %v", runs, err)
	}
}

// TestVerifyCutKeepsProbes: a verification cut by the run's context still
// keeps its probes in the history, its state error.
func TestVerifyCutKeepsProbes(t *testing.T) {
	e := newEnv(t)
	e.ver.cut = true
	done := e.p.verify(context.Background(), rules.ModelTarget{Model: "gpt-5", Verifier: "ikale"}, 10)
	if done.result.State != model.StateError || !strings.Contains(done.result.Message, "deadline") || done.run == nil ||
		done.run.State != model.StateError || !strings.Contains(string(done.run.Rounds), `"outcome":"ok"`) {
		t.Fatalf("verification = %+v run %+v", done.result, done.run)
	}
}

// TestDeletedAccountDropsResults: account.deleted drops the account's
// results and history, and nothing of another account; the batch is acked.
func TestDeletedAccountDropsResults(t *testing.T) {
	e := newEnv(t)
	s, err := e.p.store(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, id := range []int64{10, 20} {
		if err := s.saveResult(ctx, model.Result{AccountID: id, Model: "gpt-5", Verifier: "ikale", State: model.StateMatched}); err != nil {
			t.Fatal(err)
		}
		if err := s.saveRun(ctx, model.Run{AccountID: id, Model: "gpt-5", State: model.StateMatched, CheckedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	out, err := e.p.OnEvents(ctx, &pluginv1.OnEventsRequest{Events: []*pluginv1.Event{
		{Id: 7, Type: "account.updated", PayloadJson: `{"account_id":20}`},
		{Id: 8, Type: EventAccountDeleted, PayloadJson: `{"account_id":10,"plugin_key":"codex"}`},
	}})
	if err != nil || out.GetAckedThroughId() != 8 {
		t.Fatalf("OnEvents = %v, %v", out, err)
	}
	results, err := s.results(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	runs10, _ := s.runs(ctx, 10, "")
	runs20, _ := s.runs(ctx, 20, "")
	if _, ok := results[pairKey{10, "gpt-5"}]; ok || len(results) != 1 || len(runs10) != 0 || len(runs20) != 1 {
		t.Fatalf("results %v, runs of 10: %d, of 20: %d", results, len(runs10), len(runs20))
	}
}
