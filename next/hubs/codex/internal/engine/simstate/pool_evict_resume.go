package simstate

import (
	"cmp"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
)

func (p PoolResolveParams) isStatelessScatter() bool {
	return !p.HasHistory && !p.IsToolContinuation && p.SynthesizedThreadUUID && !p.ExplicitSessionAnchor
}

func (s *AccountPoolState) isOrphanSubagent(p PoolResolveParams) bool {
	if !p.IsSubagent || p.isAuxHelper() {
		return false
	}
	if p.ParentThreadID != "" && p.Cfg.SessionPoolSize > 0 {
		return s.resolveExistingParentThread(p.ParentThreadID, p.Cfg.SessionPoolSize, p.NowMs) == ""
	}
	return p.CrossAccountFailover
}

func (s *AccountPoolState) demoteOrphanSubagentParams(p *PoolResolveParams, decision *PoolDecision) {
	if !s.isOrphanSubagent(*p) {
		return
	}
	if p.ParentThreadID != "" {
		rawSess := strings.TrimSpace(p.LogicalSessionID)
		_, rhs := codexprim.SplitPrefixedSessionKey(rawSess)
		if strings.EqualFold(rawSess, p.ParentThreadID) || (rhs != "" && strings.EqualFold(rhs, p.ParentThreadID)) {
			p.LogicalSessionID = ""
		}
	}
	p.IsSubagent = false
	p.ParentThreadID = ""
	p.ParentTurnID = ""
	p.RootTurnID = ""
	if strings.EqualFold(p.ThreadSource, "subagent") || strings.EqualFold(p.ThreadSource, "guardian_review") {
		p.ThreadSource = "user"
	}
	decision.OrphanSubagentDropped = true
}

func shouldRetainEvictedSlot(sl *SessionSlot) bool {
	if sl == nil || (!sl.FirstTurnClaimed && sl.TurnCount == 0) {
		return false
	}
	if !sl.HasHistory && sl.TurnCount <= 1 &&
		(strings.HasPrefix(sl.BoundLogical, "conv_anchor:") || strings.HasPrefix(sl.BoundLogical, "sfp:")) {
		return false
	}
	return true
}

func evictOneOldestRetainedSessionRoute(m map[string]SessionRoute) bool {
	if evictOldestSessionRouteMatching(m, func(r SessionRoute) bool {
		return r.SlotIdx == evictedSessionRouteSlotIdx && !r.HasHistory && r.TurnCount <= 1
	}) {
		return true
	}
	return evictOldestSessionRouteMatching(m, func(r SessionRoute) bool {
		return r.SlotIdx == evictedSessionRouteSlotIdx
	})
}

func evictOldestSessionRouteMatching(m map[string]SessionRoute, match func(SessionRoute) bool) bool {
	var bestKey string
	var bestSeen int64
	found := false
	for k, r := range m {
		if !match(r) {
			continue
		}
		if !found || r.SeenAtMs < bestSeen || (r.SeenAtMs == bestSeen && k < bestKey) {
			bestKey, bestSeen, found = k, r.SeenAtMs, true
		}
	}
	if !found {
		return false
	}
	delete(m, bestKey)
	return true
}

func (s *AccountPoolState) capEvictedSessionRoutes(limit int) {
	if limit <= 0 || len(s.SessionRoutes) <= limit {
		return
	}
	count := 0
	for _, r := range s.SessionRoutes {
		if r.SlotIdx == evictedSessionRouteSlotIdx {
			count++
		}
	}
	for count > limit {
		if !evictOneOldestRetainedSessionRoute(s.SessionRoutes) {
			break
		}
		count--
	}
}

func (s *AccountPoolState) demoteSlotToRetainedRoute(slotIdx int, sl *SessionSlot, skipKey string, baseExpFromMs, nowMs int64) {
	if sl == nil || sl.ID == "" {
		return
	}
	if s.SessionRoutes == nil {
		s.SessionRoutes = make(map[string]SessionRoute)
	}
	seenMs := cmp.Or(sl.LastSeenAtMs, sl.CreatedAtMs, nowMs)
	expMs := max(baseExpFromMs, seenMs) + evictedRouteRetentionMs
	resumeHist := sl.HistoryInit
	if sl.FirstTurnClaimed || sl.TurnCount > 0 {
		resumeHist = "cold_resume"
	}
	retained := SessionRoute{
		SlotIdx:          evictedSessionRouteSlotIdx,
		ID:               sl.ID,
		SeenAtMs:         seenMs,
		ExpiresAtMs:      expMs,
		FirstTurnClaimed: sl.FirstTurnClaimed,
		MaxWindowNumber:  sl.MaxWindowNumber,
		HistoryInit:      resumeHist,
		TurnCount:        sl.TurnCount,
		HasHistory:       sl.HasHistory,
	}
	keep := (nowMs <= 0 || nowMs < expMs) && shouldRetainEvictedSlot(sl)
	for k, r := range s.SessionRoutes {
		if k == skipKey {
			continue
		}
		if r.SlotIdx == slotIdx || (r.SlotIdx >= 0 && strings.EqualFold(r.ID, sl.ID)) {
			if keep {
				entry := retained
				entry.SeenAtMs = cmp.Or(r.SeenAtMs, seenMs)
				s.SessionRoutes[k] = entry
			} else {
				delete(s.SessionRoutes, k)
			}
		}
	}
	if keep && sl.BoundLogical != "" && sl.BoundLogical != skipKey {
		if _, exists := s.SessionRoutes[sl.BoundLogical]; !exists {
			s.SessionRoutes[sl.BoundLogical] = retained
		}
	}
	if keep {
		s.capEvictedSessionRoutes(maxEvictedSessionRoutes)
	}
}

func resolveReloadHistoryInit(route SessionRoute, histInit string, markInFlight bool) string {
	inHI := ""
	if markInFlight {
		inHI = normalizeHistoryInit(histInit)
	}
	if route.FirstTurnClaimed || route.TurnCount > 0 {
		if inHI == "" || inHI == "new" {
			return "cold_resume"
		}
		return inHI
	}
	return cmp.Or(inHI, route.HistoryInit)
}

func (s *AccountPoolState) reloadEvictedSessionRoute(
	logicalID, avoidID, histInit, activeTurnID string,
	route SessionRoute,
	preferShallow, markInFlight bool,
	curSeq uint64,
	poolSize int,
	ttlMs, nowMs int64,
) (string, bool) {
	if route.SlotIdx != evictedSessionRouteSlotIdx || route.ID == "" || nowMs >= route.ExpiresAtMs {
		return "", false
	}
	if avoidID != "" && strings.EqualFold(route.ID, avoidID) {
		return "", false
	}
	resumeHist := resolveReloadHistoryInit(route, histInit, markInFlight)
	var initTurn string
	var initInf int64
	if markInFlight {
		initTurn = strings.TrimSpace(activeTurnID)
		initInf = nowMs + SessionSlotInFlightMs
	}

	targetIdx := -1
	for idx := range poolSize {
		if s.SessionSlots[idx] == nil {
			targetIdx = idx
			break
		}
	}
	if targetIdx < 0 {
		targetIdx = s.pickIdleSessionSlotMode(route.ID, preferShallow, poolSize, nowMs)
		if targetIdx >= 0 {
			s.demoteSlotToRetainedRoute(targetIdx, s.SessionSlots[targetIdx], logicalID, nowMs, nowMs)
		}
	}
	if targetIdx >= 0 {
		s.SessionSlots[targetIdx] = &SessionSlot{
			ID:               route.ID,
			BoundLogical:     logicalID,
			CreatedAtMs:      nowMs,
			LastSeenAtMs:     nowMs,
			IdleDeadlineMs:   nowMs + ttlMs,
			HardDeadlineMs:   nowMs + ttlMs*3,
			LastUsedSeq:      curSeq,
			FirstTurnClaimed: route.FirstTurnClaimed,
			InFlightUntilMs:  initInf,
			ActiveTurnID:     initTurn,
			MaxWindowNumber:  route.MaxWindowNumber,
			HistoryInit:      resumeHist,
			TurnCount:        route.TurnCount,
			HasHistory:       route.HasHistory || route.TurnCount > 0,
		}
		s.SessionRoutes[logicalID] = SessionRoute{SlotIdx: targetIdx, ID: route.ID, SeenAtMs: nowMs}
		return route.ID, true
	}

	route.SeenAtMs = nowMs
	route.ExpiresAtMs = nowMs + evictedRouteRetentionMs
	route.HistoryInit = resumeHist
	s.SessionRoutes[logicalID] = route
	return route.ID, true
}

func isShallowSingleTurnSlot(sl *SessionSlot) bool {
	return sl != nil && !sl.HasHistory && sl.TurnCount <= 1
}

func (s *AccountPoolState) pickIdleSessionSlotMode(avoidID string, preferShallow bool, poolSize int, nowMs int64) int {
	if preferShallow {
		if idx := s.pickIdleSessionSlotFiltered(avoidID, poolSize, nowMs, true, false); idx >= 0 {
			return idx
		}
		if idx := s.pickIdleSessionSlotFiltered(avoidID, poolSize, nowMs, true, true); idx >= 0 {
			return idx
		}
	}
	return s.pickIdleSessionSlot(avoidID, poolSize, nowMs)
}

func (s *AccountPoolState) pickIdleSessionSlotFiltered(avoidID string, poolSize int, nowMs int64, shallowOnly, ignoreAvoid bool) int {
	bestIdx := -1
	var bestTurns int
	var bestSeq uint64
	for idx, sl := range s.SessionSlots {
		if sl == nil || nowMs < sl.InFlightUntilMs {
			continue
		}
		if shallowOnly && !isShallowSingleTurnSlot(sl) {
			continue
		}
		if !ignoreAvoid && avoidID != "" && strings.EqualFold(sl.ID, avoidID) && poolSize > 1 {
			continue
		}
		if bestIdx < 0 || sl.TurnCount < bestTurns || (sl.TurnCount == bestTurns && sl.LastUsedSeq < bestSeq) {
			bestIdx, bestTurns, bestSeq = idx, sl.TurnCount, sl.LastUsedSeq
		}
	}
	return bestIdx
}

func (s *AccountPoolState) recordDispatchedTurnActivity(threadID string, hasHistory, isNewUserTurn bool, prevActiveTurn, newActiveTurn string) bool {
	if threadID == "" || (!hasHistory && !isNewUserTurn) {
		return false
	}
	isRetrySameTurn := prevActiveTurn != "" && newActiveTurn != "" && strings.EqualFold(prevActiveTurn, newActiveTurn)
	for _, sl := range s.SessionSlots {
		if sl == nil || !strings.EqualFold(sl.ID, threadID) {
			continue
		}
		changed := false
		if hasHistory && !sl.HasHistory {
			sl.HasHistory, changed = true, true
		}
		if isNewUserTurn && !isRetrySameTurn {
			sl.TurnCount++
			changed = true
		}
		return changed
	}
	for k, r := range s.SessionRoutes {
		if r.SlotIdx >= 0 || !strings.EqualFold(r.ID, threadID) {
			continue
		}
		changed := false
		if hasHistory && !r.HasHistory {
			r.HasHistory, changed = true, true
		}
		if isNewUserTurn && !isRetrySameTurn {
			r.TurnCount++
			changed = true
		}
		if changed {
			s.SessionRoutes[k] = r
		}
		return changed
	}
	return false
}

func (s *AccountPoolState) activeTurnForThread(threadID string) string {
	if threadID == "" {
		return ""
	}
	for _, sl := range s.SessionSlots {
		if sl != nil && strings.EqualFold(sl.ID, threadID) {
			return sl.ActiveTurnID
		}
	}
	return ""
}

func pickEvictTurnSlotForOwner(slots []*RootTurnSlot, ownerSession string) int {
	if ownerSession != "" {
		bestSameIdx := -1
		var bestSameSeen int64
		var bestSameSeq uint64
		for idx, sl := range slots {
			if sl == nil || sl.IsHelper || !strings.EqualFold(sl.OwnerSession, ownerSession) {
				continue
			}
			seen := cmp.Or(sl.LastSeenMs, sl.CreatedAtMs)
			if bestSameIdx < 0 || seen < bestSameSeen || (seen == bestSameSeen && sl.LastUsedSeq < bestSameSeq) {
				bestSameIdx, bestSameSeen, bestSameSeq = idx, seen, sl.LastUsedSeq
			}
		}
		if bestSameIdx >= 0 {
			return bestSameIdx
		}
	}
	return pickEvictOldestTurnSlot(slots)
}
