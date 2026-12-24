package account

import (
	"context"
	"encoding/json"
	"math"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/textutil"
)

const (
	// KVAutoResetNamespace coordinates cross-node per-cycle automatic reset-credit claims.
	KVAutoResetNamespace = "auto_reset"

	autoResetStateInflight = "inflight"
	autoResetStateDone     = "done"
	autoResetStateNothing  = "nothing_to_reset"
	autoResetStateNoCredit = "no_credit"
	autoResetStateFailed   = "failed"

	// autoResetCycleJitterSec bounds |a - b| between two 7d reset_at observations
	// that each jitter within ±120s around the same weekly anchor (up to 240s apart).
	autoResetCycleJitterSec   = 240
	autoResetSecondCardMinSec = 120
	autoResetPostDoneGraceSec = 15
	autoResetLeaseSec         = 95
	autoResetFailedBackoffSec = 30
	autoResetMaxFailures      = 2
)

type autoResetRecord struct {
	CycleResetAt    int64  `json:"cycle_reset_at"`
	State           string `json:"state"`
	AttemptID       string `json:"attempt_id"`
	RedeemRequestID string `json:"redeem_request_id"`
	LeaseUntil      int64  `json:"lease_until"`
	UpdatedAt       int64  `json:"updated_at"`
	QuotaRecovered  bool   `json:"quota_recovered,omitempty"`
	FailCount       int    `json:"fail_count,omitempty"`
}

func (r autoResetRecord) activeInflight(nowUnix int64) bool {
	return r.State == autoResetStateInflight && nowUnix < r.LeaseUntil
}

func (r autoResetRecord) inPostDoneGrace(nowUnix int64) bool {
	return r.State == autoResetStateDone && r.UpdatedAt > 0 &&
		nowUnix-r.UpdatedAt <= autoResetPostDoneGraceSec
}

func (r autoResetRecord) effectiveFailCount() int {
	if r.FailCount > 0 {
		return r.FailCount
	}
	if r.State == autoResetStateFailed {
		return 1
	}
	return 0
}

func (r autoResetRecord) blocksCycleClaim(reset7dUnix, nowUnix int64) bool {
	if r.activeInflight(nowUnix) {
		return true
	}
	if !sameResetCycle(r.CycleResetAt, reset7dUnix) {
		return false
	}
	switch r.State {
	case autoResetStateNoCredit, autoResetStateNothing:
		return true
	case autoResetStateDone:
		return !r.QuotaRecovered || nowUnix-r.UpdatedAt <= autoResetSecondCardMinSec
	case autoResetStateFailed:
		return r.effectiveFailCount() >= autoResetMaxFailures || nowUnix-r.UpdatedAt < autoResetFailedBackoffSec
	default:
		return false
	}
}

func sameResetCycle(a, b int64) bool {
	if a <= 0 || b <= 0 {
		return false
	}
	d := a - b
	if d < 0 {
		d = -d
	}
	return d <= autoResetCycleJitterSec
}

func round1(v float64) float64 {
	return math.Round(v*10) / 10
}

func qualifiesForAutoReset(policy AccountAutomationPolicy, util7d float64, reset7dUnix, nowUnix int64) (remDays float64, ok bool) {
	if !policy.EffectiveAutoReset || util7d < 100 || reset7dUnix <= nowUnix {
		return 0, false
	}
	remDays = float64(reset7dUnix-nowUnix) / 86400.0
	if policy.EffectiveThresholdDir == persona.ThresholdDirLTE {
		return remDays, remDays <= policy.EffectiveDays
	}
	return remDays, remDays >= policy.EffectiveDays
}

func (s *Service) storeAutoResetState(ctx context.Context, id int64, rec autoResetRecord) {
	s.setLocalResetState(id, rec)
	kv, err := s.kv()
	if err != nil {
		return
	}
	b, _ := json.Marshal(rec)
	if err := kv.Set(ctx, KVAutoResetNamespace, accountKey(id), b, 0); err != nil {
		s.log().Warn("codex: update auto_reset state", "account_id", id, "state", rec.State, "error", err.Error())
		return
	}
	s.publishAutoResetBroadcast(ctx, id)
}

func (s *Service) releaseInflightAutoResetClaim(ctx context.Context, id int64, attemptID string) {
	kv, err := s.kv()
	if err != nil {
		return
	}
	key := accountKey(id)
	raw, found, err := kv.Get(ctx, KVAutoResetNamespace, key)
	if err != nil || !found {
		return
	}
	var cur autoResetRecord
	if json.Unmarshal(raw, &cur) != nil || cur.AttemptID != attemptID {
		return
	}
	if r, err := pluginsdk.KVCompareAndSwap(ctx, kv, KVAutoResetNamespace, key, pluginsdk.KVCASRequest{
		ExpectFound: true, Expect: raw, Delete: true,
	}); err == nil && r.Swapped {
		s.clearLocalResetStateIfAttempt(id, attemptID)
		s.publishAutoResetBroadcast(ctx, id)
	}
}

func (s *Service) clearNoCreditAutoResetState(ctx context.Context, id int64) {
	if s == nil || id <= 0 {
		return
	}
	kv, err := s.kv()
	if err != nil {
		return
	}
	key := accountKey(id)
	raw, found, err := kv.Get(ctx, KVAutoResetNamespace, key)
	if err != nil || !found {
		return
	}
	var cur autoResetRecord
	if json.Unmarshal(raw, &cur) != nil || cur.State != autoResetStateNoCredit {
		return
	}
	if r, err := pluginsdk.KVCompareAndSwap(ctx, kv, KVAutoResetNamespace, key, pluginsdk.KVCASRequest{
		ExpectFound: true, Expect: raw, Delete: true,
	}); err == nil && r.Swapped {
		s.clearLocalResetStateIfState(id, autoResetStateNoCredit)
		s.publishAutoResetBroadcast(ctx, id)
	}
}

func (s *Service) readAutoResetFromKV(ctx context.Context, kv pluginsdk.KV, id int64) (autoResetRecord, bool) {
	raw, found, err := kv.Get(ctx, KVAutoResetNamespace, accountKey(id))
	if err != nil || !found || len(raw) == 0 {
		return autoResetRecord{}, false
	}
	var rec autoResetRecord
	if json.Unmarshal(raw, &rec) != nil {
		return autoResetRecord{}, false
	}
	return rec, true
}

// onResetConsumed executes the shared post-redemption cleanup for manual and
// automatic resets: evicting stale reset_count cache and observed windows, and
// rotating pooled session slots (openai/codex#68592).
func (s *Service) onResetConsumed(ctx context.Context, id int64) {
	if s == nil || id <= 0 {
		return
	}
	s.DeleteResetCount(ctx, id)
	s.clearObservedWindows(id)
	if s.onSessionReset != nil {
		s.onSessionReset(ctx, id)
	}
}

func (s *Service) deleteAutoResetRecord(ctx context.Context, id int64) {
	if s == nil || id <= 0 {
		return
	}
	s.clearLocalResetState(id)
	s.deleteEntry(ctx, KVAutoResetNamespace, accountKey(id))
	s.publishAutoResetBroadcast(ctx, id)
}

func (s *Service) maybeMarkQuotaRecoveredAsync(id, nowUnix int64) {
	if s == nil || id <= 0 {
		return
	}
	s.resetMu.RLock()
	entry, hasEntry := s.resetCache[id]
	s.resetMu.RUnlock()
	needSync := (hasEntry && entry.present && (entry.rec.State == autoResetStateInflight || (entry.rec.State == autoResetStateDone && !entry.rec.QuotaRecovered))) ||
		!hasEntry || entry.checkedAt.IsZero() || nowUnix-entry.checkedAt.Unix() >= creditsWriteThrottleSec
	if !needSync {
		return
	}
	s.goBackground(func(bctx context.Context) {
		s.markAutoResetQuotaRecovered(bctx, id)
	})
}

func (s *Service) markAutoResetQuotaRecovered(ctx context.Context, id int64) {
	if s == nil || id <= 0 {
		return
	}
	kv, err := s.kv()
	if err != nil {
		return
	}
	key := accountKey(id)
	for range 2 {
		raw, found, err := kv.Get(ctx, KVAutoResetNamespace, key)
		if err != nil {
			return
		}
		if !found || len(raw) == 0 {
			s.clearLocalResetState(id)
			return
		}
		var cur autoResetRecord
		if json.Unmarshal(raw, &cur) != nil {
			return
		}
		if cur.State != autoResetStateDone || cur.QuotaRecovered {
			s.setLocalResetState(id, cur)
			return
		}
		cur.QuotaRecovered = true
		nextBytes, _ := json.Marshal(cur)
		r, err := pluginsdk.KVCompareAndSwap(ctx, kv, KVAutoResetNamespace, key, pluginsdk.KVCASRequest{
			ExpectFound: true,
			Expect:      raw,
			Value:       nextBytes,
		})
		if err != nil {
			return
		}
		if r.Swapped {
			s.setLocalResetState(id, cur)
			s.publishAutoResetBroadcast(ctx, id)
			return
		}
	}
}

func (s *Service) registerLocalResetFlight(id int64) chan struct{} {
	ch := make(chan struct{})
	s.resetMu.Lock()
	s.resetFlights[id] = ch
	s.resetMu.Unlock()
	return ch
}

func (s *Service) finishLocalResetFlight(id int64, ch chan struct{}) {
	s.resetMu.Lock()
	if s.resetFlights[id] == ch {
		delete(s.resetFlights, id)
	}
	s.resetMu.Unlock()
	close(ch)
}

func (s *Service) localResetFlight(id int64) chan struct{} {
	s.resetMu.RLock()
	ch := s.resetFlights[id]
	s.resetMu.RUnlock()
	return ch
}

func extractHTTPResponseMessage(resp *pluginv1.HTTPResponse) string {
	if resp == nil || len(resp.GetBody()) == 0 {
		return "request failed"
	}
	if msg := gjson.GetBytes(resp.GetBody(), "error.message").String(); msg != "" {
		return textutil.Clip(msg, 200)
	}
	return textutil.Clip(string(resp.GetBody()), 200)
}
