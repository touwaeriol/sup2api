package simstate

import (
	"cmp"
	"strings"
)

type slotTurnGuard struct {
	forbidInFlightNewTurn bool
	synthesizedTurnUUID   bool
	callerTurnID          string
}

func (g slotTurnGuard) blocksInFlightSlot(sl *SessionSlot, nowMs int64) bool {
	if !g.forbidInFlightNewTurn || sl == nil || sl.ActiveTurnID == "" || nowMs >= sl.InFlightUntilMs {
		return false
	}
	return g.synthesizedTurnUUID || !strings.EqualFold(strings.TrimSpace(g.callerTurnID), sl.ActiveTurnID)
}

func (s *AccountPoolState) hasLiveSessionRoute(logicalID, avoidID string, poolSize int, nowMs int64) bool {
	if logicalID == "" || len(s.SessionRoutes) == 0 {
		return false
	}
	r, ok := s.SessionRoutes[logicalID]
	if !ok {
		return false
	}
	if r.SlotIdx == -1 || r.SlotIdx == evictedSessionRouteSlotIdx {
		return r.ID != "" && (avoidID == "" || !strings.EqualFold(r.ID, avoidID)) && nowMs < r.ExpiresAtMs
	}
	if r.SlotIdx < 0 || r.SlotIdx >= min(poolSize, len(s.SessionSlots)) {
		return false
	}
	sl := s.SessionSlots[r.SlotIdx]
	if sl == nil || sl.ID != r.ID || (avoidID != "" && strings.EqualFold(sl.ID, avoidID)) {
		return false
	}
	return nowMs < sl.IdleDeadlineMs && nowMs < sl.HardDeadlineMs
}

func (s *AccountPoolState) lookupLiveRouteThreadID(logicalID, avoidID string, poolSize int, nowMs int64) string {
	if !s.hasLiveSessionRoute(logicalID, avoidID, poolSize, nowMs) {
		return ""
	}
	return s.SessionRoutes[logicalID].ID
}

func (s *AccountPoolState) resolveExistingParentThread(parentLogical string, poolSize int, nowMs int64) string {
	if parentLogical == "" {
		return ""
	}
	if s.hasLiveSessionRoute(parentLogical, "", poolSize, nowMs) {
		return s.SessionRoutes[parentLogical].ID
	}
	for _, sl := range s.SessionSlots {
		if sl != nil && strings.EqualFold(sl.ID, parentLogical) && nowMs < sl.IdleDeadlineMs && nowMs < sl.HardDeadlineMs {
			return sl.ID
		}
	}
	if s.hasLiveSessionRoute("sub_thr:"+parentLogical, "", 0, nowMs) {
		return s.SessionRoutes["sub_thr:"+parentLogical].ID
	}
	for _, r := range s.SessionRoutes {
		if (r.SlotIdx == -1 || r.SlotIdx == evictedSessionRouteSlotIdx) && strings.EqualFold(r.ID, parentLogical) && nowMs < r.ExpiresAtMs {
			return r.ID
		}
	}
	return ""
}

func (s *AccountPoolState) threadSubagentDepth(threadID string) int {
	if threadID == "" {
		return 0
	}
	for k, r := range s.SessionRoutes {
		if r.SlotIdx == -1 && strings.EqualFold(r.ID, threadID) {
			if r.Depth > 0 {
				return r.Depth
			}
			if strings.HasPrefix(k, "sub_thr:") {
				return 1
			}
			return 0
		}
	}
	return 0
}

func (s *AccountPoolState) sessionSlotOrRouteUsesID(candidate string) bool {
	if candidate == "" {
		return false
	}
	for _, sl := range s.SessionSlots {
		if sl != nil && strings.EqualFold(sl.ID, candidate) {
			return true
		}
	}
	for _, r := range s.SessionRoutes {
		if r.ID != "" && strings.EqualFold(r.ID, candidate) {
			return true
		}
	}
	return false
}

func (s *AccountPoolState) sessionThreadUsesID(candidate string) bool {
	if candidate == "" {
		return false
	}
	if s.ProbeThreadID != "" && strings.EqualFold(s.ProbeThreadID, candidate) {
		return true
	}
	return s.sessionSlotOrRouteUsesID(candidate)
}

func (s *AccountPoolState) mintUniqueThreadUUID(avoidID string, minTsMs int64) string {
	ts := max(minTsMs, minPoolUUIDv7Ms)
	for {
		id := MintDistinctUUIDv7(avoidID, ts)
		if !s.sessionThreadUsesID(id) {
			return id
		}
		ts++
	}
}

func (s *AccountPoolState) routeBlockedByInFlightNewTurn(
	logicalID, avoidID string, route SessionRoute, guard slotTurnGuard, nowMs int64,
) bool {
	if route.SlotIdx < 0 || route.SlotIdx >= len(s.SessionSlots) {
		return false
	}
	sl := s.SessionSlots[route.SlotIdx]
	if sl == nil || sl.ID != route.ID || (sl.BoundLogical != "" && sl.BoundLogical != logicalID) {
		return false
	}
	if avoidID != "" && strings.EqualFold(sl.ID, avoidID) {
		return false
	}
	return guard.blocksInFlightSlot(sl, nowMs)
}

func (s *AccountPoolState) tryHitSessionRoute(
	logicalID, avoidID string, guard slotTurnGuard, curSeq uint64, ttlMs, nowMs int64,
) (string, bool, bool, bool) {
	if logicalID == "" {
		return "", false, false, false
	}
	forked := false
	if route, ok := s.SessionRoutes[logicalID]; ok {
		if s.routeBlockedByInFlightNewTurn(logicalID, avoidID, route, guard, nowMs) {
			return "", false, true, false
		}
		if hitID, hit, ch := s.tryHitExistingRouteEntry(logicalID, avoidID, route, curSeq, ttlMs, nowMs); hit {
			return hitID, true, false, ch
		}
		delete(s.SessionRoutes, logicalID)
	}
	for idx, sl := range s.SessionSlots {
		if sl == nil || sl.BoundLogical != logicalID || (avoidID != "" && strings.EqualFold(sl.ID, avoidID)) {
			continue
		}
		if guard.blocksInFlightSlot(sl, nowMs) {
			forked = true
			continue
		}
		sl.LastUsedSeq, sl.LastSeenAtMs = curSeq, max(sl.LastSeenAtMs, nowMs)
		sl.IdleDeadlineMs = min(nowMs+ttlMs, sl.HardDeadlineMs)
		s.SessionRoutes[logicalID] = SessionRoute{SlotIdx: idx, ID: sl.ID, SeenAtMs: nowMs}
		return sl.ID, true, false, true
	}
	return "", false, forked, false
}

func (s *AccountPoolState) tryHitExistingRouteEntry(
	logicalID, avoidID string, route SessionRoute, curSeq uint64, ttlMs, nowMs int64,
) (string, bool, bool) {
	if route.SlotIdx == -1 && route.ID != "" && (avoidID == "" || !strings.EqualFold(route.ID, avoidID)) && nowMs < route.ExpiresAtMs {
		nextExp := nowMs + max(ttlMs, int64(30*60_000))
		if nextExp-route.ExpiresAtMs >= 30_000 {
			route.SeenAtMs, route.ExpiresAtMs = nowMs, nextExp
			s.SessionRoutes[logicalID] = route
			return route.ID, true, true
		}
		return route.ID, true, false
	}
	if route.SlotIdx < 0 || route.SlotIdx >= len(s.SessionSlots) {
		return "", false, false
	}
	sl := s.SessionSlots[route.SlotIdx]
	if sl == nil || sl.ID != route.ID || (sl.BoundLogical != "" && sl.BoundLogical != logicalID) ||
		(avoidID != "" && strings.EqualFold(sl.ID, avoidID)) {
		return "", false, false
	}
	sl.LastUsedSeq, sl.LastSeenAtMs = curSeq, max(sl.LastSeenAtMs, nowMs)
	prevIdle := sl.IdleDeadlineMs
	if sl.BoundLogical == logicalID {
		sl.IdleDeadlineMs = min(nowMs+ttlMs, sl.HardDeadlineMs)
	}
	route.SeenAtMs = nowMs
	s.SessionRoutes[logicalID] = route
	return sl.ID, true, sl.IdleDeadlineMs-prevIdle >= 30_000
}

func (s *AccountPoolState) rebindEvictedContinuationThread(p PoolResolveParams, threadID string) bool {
	if threadID == "" || p.Cfg.SessionPoolSize <= 0 || p.isAuxHelper() || s.sessionThreadUsesID(threadID) {
		return false
	}
	if s.SessionRoutes == nil {
		s.SessionRoutes = make(map[string]SessionRoute)
	}
	ttlMs := p.Cfg.SessionTTL.Milliseconds()
	baseKey := cmp.Or(p.LogicalThreadID, p.RawClientThreadUUID)
	if p.IsSubagent {
		subKey := "sub_thr:" + cmp.Or(baseKey, p.TurnID, "sub")
		s.SessionRoutes[subKey] = SessionRoute{
			SlotIdx: -1, ID: threadID, SeenAtMs: p.NowMs,
			ExpiresAtMs: p.NowMs + max(ttlMs, int64(30*60_000)), FirstTurnClaimed: true, Depth: 1,
		}
		return true
	}
	changed := s.expireDeadSessionSlots(p.NowMs)
	s.ensureSessionSlotsSize(p.Cfg.SessionPoolSize)
	s.SessionSeq++
	initHist := normalizeHistoryInit(p.HistoryInit)
	for idx := range p.Cfg.SessionPoolSize {
		if s.SessionSlots[idx] == nil {
			s.writeFreshSessionSlot(idx, threadID, baseKey, initHist, "", 0, s.SessionSeq, ttlMs, p.NowMs)
			s.SessionSlots[idx].FirstTurnClaimed = true
			return true
		}
	}
	if baseKey != "" {
		s.SessionRoutes[baseKey] = SessionRoute{
			SlotIdx: -1, ID: threadID, SeenAtMs: p.NowMs,
			ExpiresAtMs:      p.NowMs + max(ttlMs, int64(30*60_000)),
			FirstTurnClaimed: true, HistoryInit: initHist,
		}
		return true
	}
	return changed
}
