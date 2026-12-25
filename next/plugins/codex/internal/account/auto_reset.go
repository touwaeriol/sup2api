package account

import (
	"context"
	"encoding/json"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/textutil"
)

// TriggerAutoResetAsync evaluates and claims an automatic reset asynchronously off hot reader paths.
func (s *Service) TriggerAutoResetAsync(id, reset7dUnix int64) {
	if s == nil || id <= 0 || reset7dUnix <= 0 {
		return
	}
	policy := s.ResolvePolicy(id)
	if _, ok := qualifiesForAutoReset(policy, 100, reset7dUnix, s.now().Unix()); !ok {
		return
	}
	s.goBackground(func(bctx context.Context) {
		s.MaybeTriggerAutoReset(bctx, id, reset7dUnix)
	})
}

// MaybeTriggerAutoReset claims cross-node inflight lease via KVCompareAndSwap when
// account id's 7d window qualifies for automatic reset and launches the background worker.
func (s *Service) MaybeTriggerAutoReset(ctx context.Context, id, reset7dUnix int64) string {
	if s == nil {
		return ""
	}
	rec, _ := s.triggerOrInspectAutoReset(ctx, id, reset7dUnix, s.now().Unix())
	return rec.State
}

// triggerOrInspectAutoReset claims and starts a reset, or returns the record that blocked the claim as
// just read from KV. The record is zero when nothing was claimed or read (unqualified, KV failure, shutdown).
// The bool reports whether a concurrent usage-limit 429 must not disable the account.
func (s *Service) triggerOrInspectAutoReset(ctx context.Context, id, reset7dUnix, nowUnix int64) (autoResetRecord, bool) {
	if s == nil || id <= 0 || s.host() == nil || s.shuttingDown.Load() {
		return autoResetRecord{}, false
	}
	policy := s.ResolvePolicy(id)
	remDays, ok := qualifiesForAutoReset(policy, 100, reset7dUnix, nowUnix)
	if !ok {
		return autoResetRecord{}, false
	}

	if s.localResetFlight(id) != nil {
		return autoResetRecord{State: autoResetStateInflight}, true
	}

	rec, claimed := s.tryClaimAutoReset(ctx, id, reset7dUnix, nowUnix)
	if !claimed {
		suppress := rec.activeInflight(nowUnix) ||
			(sameResetCycle(rec.CycleResetAt, reset7dUnix) && rec.inPostDoneGrace(nowUnix))
		return rec, suppress
	}
	doneCh := s.registerLocalResetFlight(id)
	if !s.goBackground(func(bctx context.Context) {
		defer s.finishLocalResetFlight(id, doneCh)
		s.runAutoResetWorker(bctx, id, rec, remDays)
	}) {
		s.finishLocalResetFlight(id, doneCh)
		return autoResetRecord{}, false
	}
	return rec, true
}

func (s *Service) tryClaimAutoReset(ctx context.Context, id, reset7dUnix, nowUnix int64) (autoResetRecord, bool) {
	kv, err := s.kv()
	if err != nil {
		return autoResetRecord{}, false
	}
	key := accountKey(id)
	for range 3 {
		raw, found, err := kv.Get(ctx, KVAutoResetNamespace, key)
		if err != nil {
			s.log().Warn("codex: read auto_reset state", "account_id", id, "error", err.Error())
			return autoResetRecord{}, false
		}
		var cur autoResetRecord
		validCur := found && len(raw) > 0 && json.Unmarshal(raw, &cur) == nil
		if !validCur {
			s.clearLocalResetState(id)
		}
		redeemReqID := ""
		failCount := 0
		if validCur {
			s.setLocalResetState(id, cur)
			if cur.blocksCycleClaim(reset7dUnix, nowUnix) {
				return cur, false
			}
			if sameResetCycle(cur.CycleResetAt, reset7dUnix) {
				switch cur.State {
				case autoResetStateInflight:
					redeemReqID = cur.RedeemRequestID
					failCount = cur.FailCount
				case autoResetStateFailed:
					failCount = cur.effectiveFailCount()
				}
			}
		}
		if redeemReqID == "" {
			redeemReqID = codexprim.NewUUIDv4()
		}
		attemptID := codexprim.NewUUIDv4()
		next := autoResetRecord{
			CycleResetAt:    reset7dUnix,
			State:           autoResetStateInflight,
			AttemptID:       attemptID,
			RedeemRequestID: redeemReqID,
			LeaseUntil:      nowUnix + autoResetLeaseSec,
			UpdatedAt:       nowUnix,
			FailCount:       failCount,
		}
		nextBytes, _ := json.Marshal(next)
		r, casErr := pluginsdk.KVCompareAndSwap(ctx, kv, KVAutoResetNamespace, key, pluginsdk.KVCASRequest{
			ExpectFound: found,
			Expect:      raw,
			Value:       nextBytes,
		})
		if casErr != nil {
			if chk, ok := s.readAutoResetFromKV(ctx, kv, id); ok && chk.AttemptID == attemptID {
				s.setLocalResetState(id, chk)
				s.publishAutoResetBroadcast(ctx, id)
				return chk, true
			}
			s.log().Warn("codex: claim auto_reset lease", "account_id", id, "error", casErr.Error())
			return autoResetRecord{}, false
		}
		if r.Swapped {
			s.setLocalResetState(id, next)
			s.publishAutoResetBroadcast(ctx, id)
			return next, true
		}
	}
	return autoResetRecord{}, false
}

func (s *Service) runAutoResetWorker(parentCtx context.Context, id int64, claim autoResetRecord, remDays float64) {
	wctx, cancel := context.WithTimeout(parentCtx, resetLockTTL)
	defer cancel()

	if !sleepWithCtx(wctx, s.autoResetDelay) {
		return
	}
	h := s.host()
	if h == nil {
		return
	}
	lock, ok, err := s.acquireAutoResetLock(wctx, h, id)
	if err != nil {
		s.finishAutoResetAttempt(wctx, id, claim, autoResetStateFailed, HistoryKindResetFailed, "", 0, remDays, "lock error: "+err.Error())
		return
	}
	if !ok {
		s.releaseInflightAutoResetClaim(wctx, id, claim.AttemptID)
		return
	}
	defer s.releaseLock(wctx, lock)

	acc, creds, bad := s.resetAccount(wctx, id)
	if bad != nil {
		s.finishAutoResetAttempt(wctx, id, claim, autoResetStateFailed, HistoryKindResetFailed, "", 0, remDays, extractHTTPResponseMessage(bad))
		return
	}
	outcome, windows, bad := s.consumeResetWithID(wctx, acc, creds, "", claim.RedeemRequestID)
	if bad != nil {
		s.finishAutoResetAttempt(wctx, id, claim, autoResetStateFailed, HistoryKindResetFailed, "", 0, remDays, extractHTTPResponseMessage(bad))
		return
	}

	switch outcome {
	case outcomeReset, outcomeAlreadyRedeemed:
		s.onResetConsumed(wctx, id)
		usageErr := s.RefreshUsage(wctx, id)
		if usageErr == "" && acc.GetProperties().GetStatus() != "active" {
			_ = s.activeAfterReset(wctx, id)
		} else {
			_ = s.restoreAccount(wctx, id)
		}
		s.finishAutoResetAttempt(wctx, id, claim, autoResetStateDone, HistoryKindResetOK, outcome, windows, remDays, "")
	case outcomeNoCredit:
		s.StoreResetCount(wctx, id, 0)
		s.finishAutoResetAttempt(wctx, id, claim, autoResetStateNoCredit, HistoryKindResetNoCredit, outcomeNoCredit, 0, remDays, "")
	case outcomeNothingToReset:
		s.clearObservedWindows(id)
		_ = s.RefreshUsage(wctx, id)
		_ = s.restoreAccount(wctx, id)
		s.finishAutoResetAttempt(wctx, id, claim, autoResetStateNothing, HistoryKindResetNothing, outcomeNothingToReset, 0, remDays, "")
	default:
		clipped := textutil.Clip(outcome, 64)
		s.finishAutoResetAttempt(wctx, id, claim, autoResetStateFailed, HistoryKindResetFailed, clipped, 0, remDays, "unknown reset outcome: "+clipped)
	}
}

func (s *Service) acquireAutoResetLock(ctx context.Context, h pluginsdk.Host, id int64) (*pluginsdk.Lock, bool, error) {
	lock, ok, err := h.Locks().TryAcquire(ctx, ResetLockName(id), resetLockTTL)
	if err != nil || ok || s.autoResetDelay <= 0 {
		return lock, ok, err
	}
	for range 2 {
		if !sleepWithCtx(ctx, 150*time.Millisecond) {
			return nil, false, nil
		}
		lock, ok, err = h.Locks().TryAcquire(ctx, ResetLockName(id), resetLockTTL)
		if err != nil || ok {
			return lock, ok, err
		}
	}
	return nil, false, nil
}

func (s *Service) finishAutoResetAttempt(
	ctx context.Context,
	id int64,
	claim autoResetRecord,
	newState, histKind, outcome string,
	windows int,
	remDays float64,
	detail string,
) {
	nowUnix := s.now().Unix()
	failCount := 0
	if newState == autoResetStateFailed {
		failCount = claim.FailCount + 1
	}
	rec := autoResetRecord{
		CycleResetAt:    claim.CycleResetAt,
		State:           newState,
		AttemptID:       claim.AttemptID,
		RedeemRequestID: claim.RedeemRequestID,
		LeaseUntil:      0,
		UpdatedAt:       nowUnix,
		QuotaRecovered:  newState == autoResetStateDone && s.observed7dKnownUnder100(id, nowUnix),
		FailCount:       failCount,
	}
	s.storeAutoResetState(ctx, id, rec)
	s.AppendAutoHistory(ctx, id, AutoHistoryEntry{
		TS:            nowUnix,
		Kind:          histKind,
		Outcome:       outcome,
		WindowsReset:  windows,
		CycleResetAt:  claim.CycleResetAt,
		RemainingDays: round1(remDays),
		Detail:        detail,
	})
}
