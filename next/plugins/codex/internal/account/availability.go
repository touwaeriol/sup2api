package account

import (
	"context"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

const (
	availReasonResetInflight   = "auto_reset_inflight"
	availReasonCreditsDisabled = "credits_disabled"

	inflightMultiRetrySec  = 5
	inflightSingleRetrySec = 3
	singleCandidateWaitMax = 500 * time.Millisecond
	remoteInflightPollStep = 50 * time.Millisecond
)

// CheckModelAvailability shields accounts from silent Credits deductions when
// auto_credits is disabled and diverts multi-candidate traffic seamlessly while
// an automatic reset-credit consumption is in flight.
func (s *Service) CheckModelAvailability(
	ctx context.Context,
	in *pluginv1.CheckModelAvailabilityRequest,
) (*pluginv1.CheckModelAvailabilityResponse, error) {
	candidates := in.GetCandidates()
	if len(candidates) == 0 {
		return &pluginv1.CheckModelAvailabilityResponse{}, nil
	}
	nowUnix := in.GetNowUnix()
	if nowUnix <= 0 {
		nowUnix = s.now().Unix()
	}
	resetMap := s.loadAutoResetStatesBatch(ctx, candidates)
	single := len(candidates) == 1
	results := make([]*pluginv1.ModelAvailability, len(candidates))
	for i, c := range candidates {
		results[i] = s.evaluateCandidateAvailability(ctx, c, resetMap, nowUnix, single)
	}
	return &pluginv1.CheckModelAvailabilityResponse{Results: results}, nil
}

func (s *Service) evaluateCandidateAvailability(
	ctx context.Context,
	c *pluginv1.ModelAvailabilityCandidate,
	resetMap map[int64]autoResetRecord,
	nowUnix int64,
	single bool,
) *pluginv1.ModelAvailability {
	id := c.GetAccountId()
	ar, hasAR := resetMap[id]
	if hasAR && ar.activeInflight(nowUnix) {
		if !single {
			return availabilityAnswer(c, pluginv1.ModelAvailability_UNAVAILABLE, availReasonResetInflight, nowUnix+inflightMultiRetrySec)
		}
		waitStart := time.Now()
		ar, hasAR = s.waitSingleCandidateInflight(ctx, id, singleCandidateWaitMax)
		checkNow := nowUnix + max(int64(time.Since(waitStart).Seconds()), 0)
		if hasAR && ar.activeInflight(checkNow) {
			return availabilityAnswer(c, pluginv1.ModelAvailability_UNAVAILABLE, availReasonResetInflight, nowUnix+inflightSingleRetrySec)
		}
	}

	w5h, w7d := s.effectiveCandidateWindows(id, c.GetQuota(), ar, hasAR, nowUnix)
	full5h := isWindowFull(w5h, nowUnix)
	full7d := isWindowFull(w7d, nowUnix)
	if !full5h && !full7d {
		return availabilityAnswer(c, pluginv1.ModelAvailability_AVAILABLE, "", 0)
	}

	policy := s.ResolvePolicy(id)
	if full7d {
		_, qualified := qualifiesForAutoReset(policy, w7d.Utilization, w7d.ResetsAtUnix, nowUnix)
		if qualified && (!hasAR || !ar.blocksCycleClaim(w7d.ResetsAtUnix, nowUnix)) {
			rec, _ := s.triggerOrInspectAutoReset(ctx, id, w7d.ResetsAtUnix, s.now().Unix())
			if rec.State == autoResetStateInflight {
				return availabilityAnswer(c, pluginv1.ModelAvailability_UNAVAILABLE, availReasonResetInflight, nowUnix+inflightMultiRetrySec)
			}
			// The claim read a record this node had not seen (lost broadcast, negative cache): judge the
			// windows by it. Without one (KV failure) the first verdict stands.
			if rec.State != "" {
				w5h, w7d = s.effectiveCandidateWindows(id, c.GetQuota(), rec, true, nowUnix)
				full5h, full7d = isWindowFull(w5h, nowUnix), isWindowFull(w7d, nowUnix)
			}
		}
	}
	if !full5h && !full7d {
		return availabilityAnswer(c, pluginv1.ModelAvailability_AVAILABLE, "", 0)
	}

	blockingResetUnix := int64(0)
	if full5h {
		blockingResetUnix = w5h.ResetsAtUnix
	}
	if full7d && w7d.ResetsAtUnix > blockingResetUnix {
		blockingResetUnix = w7d.ResetsAtUnix
	}
	if !policy.EffectiveAutoCredits {
		s.recordCreditsModeEventAsync(id, HistoryKindCreditsShielded, blockingResetUnix, nowUnix)
		return availabilityAnswer(c, pluginv1.ModelAvailability_UNAVAILABLE, availReasonCreditsDisabled, blockingResetUnix)
	}
	s.recordCreditsModeEventAsync(id, HistoryKindCreditsActive, blockingResetUnix, nowUnix)
	return availabilityAnswer(c, pluginv1.ModelAvailability_AVAILABLE, "", 0)
}

func isWindowFull(w *observedWindow, nowUnix int64) bool {
	return w != nil && !w.UtilizationUnknown && w.Utilization >= 100 && w.ResetsAtUnix > nowUnix
}

func (s *Service) effectiveCandidateWindows(
	id int64,
	snap *pluginv1.AccountQuotaSnapshot,
	ar autoResetRecord,
	hasAR bool,
	nowUnix int64,
) (w5h, w7d *observedWindow) {
	snapUpdatedAt := snap.GetUpdatedAtUnix()
	var cand5h, cand7d *observedWindow
	for _, w := range snap.GetWindows() {
		if w == nil {
			continue
		}
		ow := &observedWindow{
			Key:                w.GetKey(),
			Utilization:        w.GetUtilization(),
			UtilizationUnknown: w.GetUtilizationUnknown(),
			ResetsAtUnix:       w.GetResetsAtUnix(),
			ObservedAtUnix:     snapUpdatedAt,
		}
		switch w.GetKey() {
		case "5h":
			cand5h = ow
		case "7d":
			cand7d = ow
		}
	}
	// Bypass only stale >=100% core snapshots captured before/at reset completion
	// within the short 15s post-reset transition window; fresher snapshots and any
	// post-reset observedWindows remain strictly enforced for Credits shielding.
	if hasAR && ar.inPostDoneGrace(nowUnix) &&
		cand7d != nil && sameResetCycle(ar.CycleResetAt, cand7d.ResetsAtUnix) &&
		(snapUpdatedAt == 0 || snapUpdatedAt <= ar.UpdatedAt) {
		if cand5h != nil && !cand5h.UtilizationUnknown && cand5h.Utilization >= 100 {
			cand5h = nil
		}
		if !cand7d.UtilizationUnknown && cand7d.Utilization >= 100 {
			cand7d = nil
		}
	}

	var mem5h, mem7d *observedWindow
	if s != nil && id > 0 {
		s.obsMu.RLock()
		if wm := s.observedWindows[id]; wm != nil {
			if v, ok := wm["5h"]; ok {
				cp := v
				mem5h = &cp
			}
			if v, ok := wm["7d"]; ok {
				cp := v
				mem7d = &cp
			}
		}
		s.obsMu.RUnlock()
	}
	return mergeCandidateAndObservedWindow(cand5h, mem5h, nowUnix), mergeCandidateAndObservedWindow(cand7d, mem7d, nowUnix)
}

func mergeCandidateAndObservedWindow(cand, mem *observedWindow, nowUnix int64) *observedWindow {
	if mem == nil || (mem.ResetsAtUnix > 0 && mem.ResetsAtUnix <= nowUnix) {
		return cand
	}
	if cand == nil || cand.UtilizationUnknown {
		return mem
	}
	if mem.ObservedAtUnix > 0 && cand.ObservedAtUnix > 0 && mem.ObservedAtUnix >= cand.ObservedAtUnix {
		return mem
	}
	if (cand.ResetsAtUnix == 0 || sameResetCycle(cand.ResetsAtUnix, mem.ResetsAtUnix)) && mem.Utilization > cand.Utilization {
		return mem
	}
	return cand
}

func (s *Service) waitSingleCandidateInflight(ctx context.Context, id int64, maxWait time.Duration) (autoResetRecord, bool) {
	if ch := s.localResetFlight(id); ch != nil {
		t := time.NewTimer(maxWait)
		defer t.Stop()
		select {
		case <-ch:
		case <-t.C:
		case <-ctx.Done():
		}
		return s.refreshAutoResetState(ctx, id)
	}
	deadline := time.Now().Add(maxWait)
	for time.Now().Before(deadline) {
		if !sleepWithCtx(ctx, remoteInflightPollStep) {
			break
		}
		rec, ok := s.refreshAutoResetState(ctx, id)
		if !ok || rec.State != autoResetStateInflight {
			return rec, ok
		}
	}
	return s.refreshAutoResetState(ctx, id)
}

func (s *Service) loadAutoResetStatesBatch(ctx context.Context, candidates []*pluginv1.ModelAvailabilityCandidate) map[int64]autoResetRecord {
	if s == nil || len(candidates) == 0 {
		return nil
	}
	seen := make(map[int64]bool, len(candidates))
	ids := make([]int64, 0, len(candidates))
	for _, c := range candidates {
		if id := c.GetAccountId(); id > 0 && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return s.loadAutoResetStates(ctx, ids)
}

func availabilityAnswer(
	c *pluginv1.ModelAvailabilityCandidate,
	state pluginv1.ModelAvailability_State,
	reason string,
	retryAtUnix int64,
) *pluginv1.ModelAvailability {
	return &pluginv1.ModelAvailability{
		AccountId:   c.GetAccountId(),
		Model:       c.GetModel(),
		State:       state,
		Reason:      reason,
		RetryAtUnix: retryAtUnix,
	}
}
