package simstate

import (
	"strings"
)

func evictOldestBySeenAt[V any](m map[string]V, seenAt func(V) int64) bool {
	if len(m) == 0 {
		return false
	}
	var oldestKey string
	var oldestTs int64
	first := true
	for k, v := range m {
		if ts := seenAt(v); first || ts < oldestTs {
			oldestKey, oldestTs, first = k, ts, false
		}
	}
	if first {
		return false
	}
	delete(m, oldestKey)
	return true
}

func (s *AccountPoolState) resolveNonSlotThreadWithDepth(
	routeKey, rawCandidate string, allowPassthrough bool, avoidParentID string, maxThreadTsMs int64, depth int, ttlMs, nowMs int64,
) (resolved string, slotNew, reused, changed bool) {
	if s.SessionRoutes == nil {
		s.SessionRoutes = make(map[string]SessionRoute)
	}
	parentTs := plausibleUUIDv7TsAt(avoidParentID, nowMs)
	if hitID, hit, ch := s.tryHitNonSlotRoute(routeKey, avoidParentID, parentTs, maxThreadTsMs, depth, nowMs); hit {
		return hitID, false, true, ch
	}
	s.pruneSessionRoutesAt(nowMs)

	var newID string
	if allowPassthrough && isNonFutureUUIDv7At(rawCandidate, nowMs) &&
		(avoidParentID == "" || !strings.EqualFold(rawCandidate, avoidParentID)) &&
		!s.sessionThreadUsesID(rawCandidate) && UUIDv7TimestampMs(rawCandidate) >= parentTs &&
		(maxThreadTsMs <= 0 || UUIDv7TimestampMs(rawCandidate) <= maxThreadTsMs) {
		newID = strings.ToLower(strings.TrimSpace(rawCandidate))
	} else if maxThreadTsMs >= minPoolUUIDv7Ms {
		newID = s.mintUniqueThreadUUID(avoidParentID, maxThreadTsMs)
	} else {
		newID = s.mintUniqueThreadUUID(avoidParentID, max(nowMs, s.SessionLastTs+1, parentTs+1))
	}
	s.SessionLastTs = clampTurnLastTs(s.SessionLastTs, UUIDv7TimestampMs(newID), max(nowMs, s.SessionLastTs+1, parentTs+1))
	if routeKey != "" {
		s.SessionRoutes[routeKey] = SessionRoute{
			SlotIdx: -1, ID: newID, SeenAtMs: nowMs, ExpiresAtMs: nowMs + max(ttlMs, int64(30*60_000)), Depth: depth,
		}
	}
	return newID, true, false, true
}

func (s *AccountPoolState) tryHitNonSlotRoute(
	routeKey, avoidParentID string, parentTs, maxThreadTsMs int64, depth int, nowMs int64,
) (string, bool, bool) {
	if routeKey == "" {
		return "", false, false
	}
	r, ok := s.SessionRoutes[routeKey]
	if !ok || r.SlotIdx != -1 || r.ID == "" || (avoidParentID != "" && strings.EqualFold(r.ID, avoidParentID)) || nowMs >= r.ExpiresAtMs {
		return "", false, false
	}
	idTs := UUIDv7TimestampMs(r.ID)
	if (parentTs > 0 && idTs < parentTs) || (maxThreadTsMs > 0 && idTs > maxThreadTsMs) {
		return "", false, false
	}
	if depth > 0 && r.Depth != depth {
		r.Depth = depth
		s.SessionRoutes[routeKey] = r
		return r.ID, true, true
	}
	return r.ID, true, false
}

func (s *AccountPoolState) canSatisfyWindowAndHistoryL1(threadID string, winNum int, histInit string, isPrewarm bool) bool {
	hi := normalizeHistoryInit(histInit)
	if isPrewarm {
		hi = ""
	}
	if threadID == "" || (winNum <= 0 && hi == "") {
		return true
	}
	isExplicitColdResume := hi == "cold_resume"
	for _, sl := range s.SessionSlots {
		if sl != nil && strings.EqualFold(sl.ID, threadID) {
			if isExplicitColdResume && sl.HistoryInit == "new" {
				return false
			}
			return winNum <= sl.MaxWindowNumber && (hi == "" || sl.HistoryInit != "")
		}
	}
	for _, r := range s.SessionRoutes {
		if r.SlotIdx < 0 && strings.EqualFold(r.ID, threadID) {
			if isExplicitColdResume && r.HistoryInit == "new" {
				return false
			}
			return winNum <= r.MaxWindowNumber && (hi == "" || r.HistoryInit != "")
		}
	}
	return true
}

func (s *AccountPoolState) syncWindowAndHistory(threadID string, winNum int, histInit string, isPrewarm bool) (int, string, bool) {
	hi := normalizeHistoryInit(histInit)
	if isPrewarm {
		hi = ""
	}
	if threadID == "" {
		return max(winNum, 0), hi, false
	}
	changed := false
	for _, sl := range s.SessionSlots {
		if sl != nil && strings.EqualFold(sl.ID, threadID) {
			if winNum > sl.MaxWindowNumber {
				sl.MaxWindowNumber, changed = winNum, true
			}
			if (sl.HistoryInit == "" && hi != "") || (sl.HistoryInit == "new" && hi == "cold_resume") {
				sl.HistoryInit, changed = hi, true
			}
			return sl.MaxWindowNumber, sl.HistoryInit, changed
		}
	}
	for k, r := range s.SessionRoutes {
		if r.SlotIdx < 0 && strings.EqualFold(r.ID, threadID) {
			if winNum > r.MaxWindowNumber {
				r.MaxWindowNumber, changed = winNum, true
			}
			if (r.HistoryInit == "" && hi != "") || (r.HistoryInit == "new" && hi == "cold_resume") {
				r.HistoryInit, changed = hi, true
			}
			if changed {
				s.SessionRoutes[k] = r
			}
			return r.MaxWindowNumber, r.HistoryInit, changed
		}
	}
	return max(winNum, 0), hi, false
}

func (s *AccountPoolState) isThreadFirstTurnClaimed(threadID string) bool {
	if threadID == "" {
		return true
	}
	for _, sl := range s.SessionSlots {
		if sl != nil && strings.EqualFold(sl.ID, threadID) {
			return sl.FirstTurnClaimed
		}
	}
	for _, r := range s.SessionRoutes {
		if r.SlotIdx < 0 && strings.EqualFold(r.ID, threadID) {
			return r.FirstTurnClaimed
		}
	}
	return true
}

func (s *AccountPoolState) touchDispatchedThread(threadID, activeTurnID string, nowMs int64, markInFlight, claimFirstTurn bool) (bool, bool) {
	if threadID == "" {
		return false, false
	}
	actTurn := strings.TrimSpace(activeTurnID)
	for _, sl := range s.SessionSlots {
		if sl != nil && strings.EqualFold(sl.ID, threadID) {
			return touchSessionSlotDispatched(sl, actTurn, nowMs, markInFlight, claimFirstTurn)
		}
	}
	for k, r := range s.SessionRoutes {
		if r.SlotIdx < 0 && strings.EqualFold(r.ID, threadID) {
			if claimFirstTurn && !r.FirstTurnClaimed {
				r.FirstTurnClaimed = true
				s.SessionRoutes[k] = r
				return true, true
			}
			return false, false
		}
	}
	return false, false
}

func touchSessionSlotDispatched(sl *SessionSlot, actTurn string, nowMs int64, markInFlight, claimFirstTurn bool) (bool, bool) {
	var claimedFirst, changed bool
	sl.LastSeenAtMs = max(sl.LastSeenAtMs, nowMs)
	if markInFlight {
		if actTurn != "" && sl.ActiveTurnID != actTurn {
			sl.ActiveTurnID, changed = actTurn, true
		}
		nextInf := nowMs + SessionSlotInFlightMs
		if sl.InFlightUntilMs == 0 || nextInf-sl.InFlightUntilMs >= 5_000 {
			sl.InFlightUntilMs, changed = nextInf, true
		} else if sl.InFlightUntilMs < nextInf {
			sl.InFlightUntilMs = nextInf
		}
	}
	if claimFirstTurn && !sl.FirstTurnClaimed {
		sl.FirstTurnClaimed, claimedFirst, changed = true, true, true
	}
	return claimedFirst, changed
}

// RollbackFirstTurnClaimed clears FirstTurnClaimed, InFlightUntilMs, and ActiveTurnID on local transport failure (status == 0).
func (s *AccountPoolState) RollbackFirstTurnClaimed(threadID string) bool {
	if threadID == "" {
		return false
	}
	changed := false
	for _, sl := range s.SessionSlots {
		if sl != nil && strings.EqualFold(sl.ID, threadID) && (sl.FirstTurnClaimed || sl.InFlightUntilMs != 0 || sl.ActiveTurnID != "") {
			sl.FirstTurnClaimed, sl.InFlightUntilMs, sl.ActiveTurnID, changed = false, 0, "", true
		}
	}
	for k, r := range s.SessionRoutes {
		if r.SlotIdx == -1 && strings.EqualFold(r.ID, threadID) && r.FirstTurnClaimed {
			r.FirstTurnClaimed = false
			s.SessionRoutes[k], changed = r, true
		}
	}
	return changed
}

// ClearSlotInFlightTurn clears InFlightUntilMs on a SessionSlot only when turnID is empty,
// sl.ActiveTurnID is empty, or sl.ActiveTurnID matches turnID.
func (s *AccountPoolState) ClearSlotInFlightTurn(threadID, turnID string) bool {
	if threadID == "" {
		return false
	}
	tid := strings.TrimSpace(turnID)
	changed := false
	for _, sl := range s.SessionSlots {
		if sl != nil && strings.EqualFold(sl.ID, threadID) && sl.InFlightUntilMs != 0 {
			if tid == "" || sl.ActiveTurnID == "" || strings.EqualFold(sl.ActiveTurnID, tid) {
				sl.InFlightUntilMs, sl.ActiveTurnID, changed = 0, "", true
			}
		}
	}
	return changed
}

func (s *AccountPoolState) pruneSessionRoutesAt(nowMs int64) {
	if nowMs > 0 {
		for k, r := range s.SessionRoutes {
			if r.SlotIdx < 0 && (r.ID == "" || nowMs >= r.ExpiresAtMs) {
				delete(s.SessionRoutes, k)
			}
		}
	}
	if len(s.SessionRoutes) < maxPoolRoutesPerMap {
		return
	}
	for k, r := range s.SessionRoutes {
		if r.SlotIdx >= 0 && (r.SlotIdx >= len(s.SessionSlots) || s.SessionSlots[r.SlotIdx] == nil || s.SessionSlots[r.SlotIdx].ID != r.ID) {
			delete(s.SessionRoutes, k)
		}
	}
	for len(s.SessionRoutes) >= maxPoolRoutesPerMap {
		if !evictOneOldestRetainedSessionRoute(s.SessionRoutes) &&
			!evictOldestBySeenAt(s.SessionRoutes, func(r SessionRoute) int64 { return r.SeenAtMs }) {
			break
		}
	}
}

func mintDistinctFromBoth(avoidA, avoidB string, minTsMs int64) string {
	cand := MintDistinctUUIDv7(avoidA, minTsMs)
	for avoidB != "" && strings.EqualFold(cand, avoidB) {
		cand = MintDistinctUUIDv7(avoidA, minTsMs+1)
	}
	return cand
}

func mintChildTurnCandidate(
	p PoolResolveParams, allowPassthrough bool, rootID, parentTurn string, minTsMs, ownerThreadTs, floorTs, nowMs int64,
) string {
	if allowPassthrough && isTurnPassthroughUUIDv7At(p.TurnID, nowMs) {
		cand := strings.ToLower(strings.TrimSpace(p.TurnID))
		aligned := AlignUUIDv7MinTs(cand, max(minTsMs, ownerThreadTs+1, UUIDv7TimestampMs(rootID)+1, UUIDv7TimestampMs(parentTurn)+1))
		if !strings.EqualFold(aligned, rootID) && (parentTurn == "" || !strings.EqualFold(aligned, parentTurn)) {
			return aligned
		}
	}
	return mintDistinctFromBoth(rootID, parentTurn, floorTs)
}

func (s *AccountPoolState) tryHitUserTurnRoute(
	p PoolResolveParams, turnKey, logicalRoot string, curSeq uint64, contExp, nowMs int64,
) (turnResolution, bool, bool) {
	if turnKey == "" {
		return turnResolution{}, false, false
	}
	route, ok := s.TurnRoutes[turnKey]
	if !ok {
		return turnResolution{}, false, false
	}
	if nowMs >= route.ExpiresAtMs || route.TurnID == "" || route.RootTurnID == "" {
		delete(s.TurnRoutes, turnKey)
		return turnResolution{}, false, true
	}
	if route.SlotIdx >= 0 && route.SlotIdx < len(s.TurnSlots) {
		if sl := s.TurnSlots[route.SlotIdx]; sl != nil && sl.ID == route.RootTurnID {
			sl.LastUsedSeq, sl.LastSeenMs = curSeq, max(sl.LastSeenMs, nowMs)
		}
	}
	route.SeenAtMs = nowMs
	s.TurnRoutes[turnKey] = route
	for _, rk := range []string{scopePoolTurnKey(p.CallerScope, logicalRoot), scopePoolTurnKey(p.CallerScope, route.RootTurnID)} {
		if lin, lok := s.RootLineage[rk]; rk != "" && lok {
			lin.SeenAtMs = nowMs
			s.RootLineage[rk] = lin
		}
	}
	for _, tk := range []string{scopePoolTurnKey(p.CallerScope, p.TurnID), scopePoolTurnKey(p.CallerScope, p.RawClientTurnID)} {
		if m, mok := s.TurnIDMap[tk]; tk != "" && mok {
			m.SeenAtMs = nowMs
			s.TurnIDMap[tk] = m
		}
	}
	return turnResolution{
		slotIdx: route.SlotIdx, contExp: contExp, rootTurnID: route.RootTurnID,
		parentTurnID: route.ParentTurnID, parentThreadID: route.ParentThreadID,
		borrowedSubagent: route.BorrowedSubagent, turnID: route.TurnID,
		borrowed: route.ParentTurnID != "" || !strings.EqualFold(route.RootTurnID, route.TurnID),
	}, true, false
}

// storeTurnRouteKeys indexes TurnRoutes under p.effectiveTurnRouteKey(), finalTurnID, and
// (for subagents whose effectiveRootTurn differs from logicalRoot) under effectiveRootTurn
// for both finalTurnID and caller p.TurnID ([P0] F-01, [P1] #1).
func (s *AccountPoolState) storeTurnRouteKeys(p PoolResolveParams, logicalRoot, finalTurnID string, route RootTurnRoute) {
	if turnKey := p.effectiveTurnRouteKey(); turnKey != "" {
		s.TurnRoutes[turnKey] = route
	}
	finalLower := strings.ToLower(strings.TrimSpace(finalTurnID))
	callerLower := strings.ToLower(strings.TrimSpace(p.TurnID))
	effRootLower := strings.ToLower(strings.TrimSpace(route.RootTurnID))
	if finalLower != "" {
		if finalLower != callerLower {
			s.TurnRoutes[scopePoolTurnKey(p.CallerScope, "turn:"+finalLower)] = route
			if p.IsSubagent && logicalRoot != "" {
				s.TurnRoutes[scopePoolTurnKey(p.CallerScope, "sub:"+logicalRoot+":"+finalLower)] = route
			}
		}
		if p.IsSubagent && effRootLower != "" && effRootLower != logicalRoot {
			s.TurnRoutes[scopePoolTurnKey(p.CallerScope, "sub:"+effRootLower+":"+finalLower)] = route
		}
	}
	if p.IsSubagent && callerLower != "" && effRootLower != "" && effRootLower != logicalRoot {
		s.TurnRoutes[scopePoolTurnKey(p.CallerScope, "sub:"+effRootLower+":"+callerLower)] = route
	}
}
