package simstate

import (
	"cmp"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
)

func (s *AccountPoolState) assignSessionTarget(
	p PoolResolveParams,
	thrLogical, candThreadUUID string,
	allowThreadUUID bool,
	decision *PoolDecision,
	dirty *bool,
) (pooledParent string) {
	ttlMs := p.Cfg.SessionTTL.Milliseconds()
	switch {
	case p.isAuxHelper():
		decision.SessionPooled = p.Cfg.SessionPoolSize > 0
		auxKey := "aux_thr:" + cmp.Or(thrLogical, "helper")
		var maxThreadTs int64
		if s.HelperTurn != nil && p.NowMs < s.HelperTurn.ExpiresAtMs {
			maxThreadTs = max(UUIDv7TimestampMs(s.HelperTurn.ID), minPoolUUIDv7Ms)
		}
		var tNew, tReused, tChanged bool
		decision.ThreadID, tNew, tReused, tChanged = s.resolveNonSlotThreadWithDepth(
			auxKey, candThreadUUID, allowThreadUUID, "", maxThreadTs, 0, ttlMs, p.NowMs,
		)
		decision.SessionID = formatNonSlotSessionID(p.LogicalSessionID, thrLogical, decision.ThreadID)
		decision.SessionSlotNew, decision.SessionReused = tNew, tReused
		*dirty = *dirty || tChanged

	case p.PrevLineage != nil && p.PrevLineage.ThreadID != "":
		decision.SessionPooled = p.Cfg.SessionPoolSize > 0
		decision.ThreadID = p.PrevLineage.ThreadID
		decision.SessionID = cmp.Or(p.PrevLineage.SessionID, p.PrevLineage.ThreadID)
		decision.SubagentDepth = s.threadSubagentDepth(decision.ThreadID)
		decision.SessionReused = true

	case p.IsSubagent:
		pooledParent = s.assignSubagentSession(p, thrLogical, candThreadUUID, allowThreadUUID, ttlMs, decision, dirty)

	case p.Cfg.SessionPoolSize > 0:
		decision.SessionPooled = true
		resolvedID, tNew, tReused, tChanged := s.resolveSessionSlotWithHistory(
			thrLogical, candThreadUUID, allowThreadUUID, "", p.HistoryInit, p.Cfg.SessionPoolSize, ttlMs, p.NowMs,
		)
		*dirty = *dirty || tChanged
		decision.ThreadID = resolvedID
		decision.SessionSlotNew, decision.SessionReused = tNew, tReused
		decision.SessionID = s.resolveSessionIDField(
			p.LogicalSessionID, thrLogical, decision.ThreadID, "", "", p.HistoryInit,
			allowThreadUUID, p.Cfg.SessionPoolSize, ttlMs, p.NowMs, dirty, &decision.SessionSlotNew,
		)

	default:
		decision.ThreadID = thrLogical
		decision.ParentThreadID = p.ParentThreadID
		decision.SessionID = cmp.Or(p.LogicalSessionID, thrLogical)
	}
	return pooledParent
}

func (s *AccountPoolState) assignSubagentSession(
	p PoolResolveParams,
	thrLogical, candThreadUUID string,
	allowThreadUUID bool,
	ttlMs int64,
	decision *PoolDecision,
	dirty *bool,
) string {
	decision.SessionPooled = p.Cfg.SessionPoolSize > 0
	var pooledParent string
	if p.ParentThreadID != "" {
		if p.Cfg.SessionPoolSize > 0 {
			if existing := s.resolveExistingParentThread(p.ParentThreadID, p.Cfg.SessionPoolSize, p.NowMs); existing != "" {
				pooledParent = existing
			} else {
				var pNew, pChanged bool
				pooledParent, pNew, _, pChanged = s.resolveSessionSlot(
					p.ParentThreadID, p.ParentThreadID, allowThreadUUID, "", p.Cfg.SessionPoolSize, ttlMs, p.NowMs,
				)
				decision.SessionSlotNew = decision.SessionSlotNew || pNew
				*dirty = *dirty || pChanged
			}
		} else {
			pooledParent = p.ParentThreadID
		}
	}
	decision.ParentThreadID = pooledParent
	childDepth := s.threadSubagentDepth(pooledParent) + 1
	decision.SubagentDepth = childDepth
	subKey := "sub_thr:" + cmp.Or(thrLogical, p.TurnID, "sub")
	tID, tNew, tReused, tChanged := s.resolveNonSlotThreadWithDepth(
		subKey, candThreadUUID, allowThreadUUID, pooledParent, 0, childDepth, ttlMs, p.NowMs,
	)
	decision.ThreadID = tID
	if p.ParentThreadID != "" && strings.EqualFold(strings.TrimSpace(p.LogicalSessionID), p.ParentThreadID) {
		decision.SessionID = pooledParent
	} else {
		decision.SessionID = formatNonSlotSessionID(p.LogicalSessionID, thrLogical, decision.ThreadID)
	}
	decision.SessionSlotNew = decision.SessionSlotNew || tNew
	decision.SessionReused = tReused
	*dirty = *dirty || tChanged
	return pooledParent
}

func formatNonSlotSessionID(rawSession, origThread, resolvedThread string) string {
	rawSession = strings.TrimSpace(rawSession)
	if rawSession == "" || strings.EqualFold(rawSession, origThread) {
		return resolvedThread
	}
	if pfx, _ := codexprim.SplitPrefixedSessionKey(rawSession); pfx != "" {
		return pfx + ":" + resolvedThread
	}
	return resolvedThread
}

func (s *AccountPoolState) resolveSessionIDField(
	rawSession, origThread, pooledThread, origParent, pooledParent, histInit string,
	allowPassthrough bool, poolSize int, ttlMs, nowMs int64, dirty, slotNew *bool,
) string {
	rawSession = strings.TrimSpace(rawSession)
	if rawSession == "" || strings.EqualFold(rawSession, origThread) {
		return pooledThread
	}
	if origParent != "" && strings.EqualFold(rawSession, origParent) {
		return pooledParent
	}
	if pfx, rhs := codexprim.SplitPrefixedSessionKey(rawSession); pfx != "" {
		if strings.EqualFold(rhs, origThread) {
			return pfx + ":" + pooledThread
		}
		if origParent != "" && strings.EqualFold(rhs, origParent) {
			return pfx + ":" + pooledParent
		}
		id, isNew, _, ch := s.resolveSessionSlotWithHistory(rhs, rhs, allowPassthrough, "", histInit, poolSize, ttlMs, nowMs)
		*dirty, *slotNew = *dirty || ch, *slotNew || isNew
		return pfx + ":" + id
	}
	id, isNew, _, ch := s.resolveSessionSlotWithHistory(rawSession, rawSession, allowPassthrough, "", histInit, poolSize, ttlMs, nowMs)
	*dirty, *slotNew = *dirty || ch, *slotNew || isNew
	return id
}

func (s *AccountPoolState) ensureSessionSlotsSize(poolSize int) {
	if len(s.SessionSlots) < poolSize {
		grown := make([]*SessionSlot, poolSize)
		copy(grown, s.SessionSlots)
		s.SessionSlots = grown
	} else if len(s.SessionSlots) > poolSize {
		s.SessionSlots = s.SessionSlots[:poolSize]
	}
}

func (s *AccountPoolState) resolveSessionSlot(
	logicalID, rawCandidate string, allowPassthrough bool, avoidID string, poolSize int, ttlMs, nowMs int64,
) (string, bool, bool, bool) {
	return s.resolveSessionSlotWithHistory(logicalID, rawCandidate, allowPassthrough, avoidID, "", poolSize, ttlMs, nowMs)
}

func (s *AccountPoolState) resolveSessionSlotWithHistory(
	logicalID, rawCandidate string, allowPassthrough bool, avoidID, histInit string, poolSize int, ttlMs, nowMs int64,
) (resolved string, slotNew, reused, changed bool) {
	if poolSize <= 0 {
		return logicalID, false, false, false
	}
	s.ensureSessionSlotsSize(poolSize)
	if s.SessionRoutes == nil {
		s.SessionRoutes = make(map[string]SessionRoute)
	}
	s.SessionSeq++
	curSeq := s.SessionSeq
	for i, sl := range s.SessionSlots {
		if sl != nil && (nowMs >= sl.IdleDeadlineMs || nowMs >= sl.HardDeadlineMs) {
			s.SessionSlots[i], changed = nil, true
		}
	}
	if hitID, hit, ch := s.tryHitSessionRoute(logicalID, avoidID, curSeq, ttlMs, nowMs); hit {
		return hitID, false, true, changed || ch
	} else if ch {
		changed = true
	}
	s.pruneSessionRoutesAt(nowMs)

	for idx := range poolSize {
		if s.SessionSlots[idx] == nil {
			return s.allocateFreeSessionSlot(idx, logicalID, rawCandidate, allowPassthrough, avoidID, curSeq, ttlMs, nowMs), true, false, true
		}
	}
	targetIdx := s.pickEvictableSessionSlot(avoidID, poolSize, nowMs)
	sl := s.SessionSlots[targetIdx]
	sl.LastUsedSeq, sl.LastSeenAtMs = curSeq, max(sl.LastSeenAtMs, nowMs)
	if logicalID != "" && sl.BoundLogical != logicalID {
		for k, r := range s.SessionRoutes {
			if k != logicalID && (r.SlotIdx == targetIdx || (r.SlotIdx >= 0 && strings.EqualFold(r.ID, sl.ID))) {
				delete(s.SessionRoutes, k)
			}
		}
		sl.BoundLogical = logicalID
		sl.IdleDeadlineMs = min(nowMs+ttlMs, sl.HardDeadlineMs)
		if sl.FirstTurnClaimed {
			sl.MaxWindowNumber++
			sl.HistoryInit = cmp.Or(strings.TrimSpace(histInit), "new")
		} else {
			sl.HistoryInit = ""
		}
	}
	if logicalID != "" {
		s.SessionRoutes[logicalID] = SessionRoute{SlotIdx: targetIdx, ID: sl.ID, SeenAtMs: nowMs}
	}
	return sl.ID, false, false, true
}

func (s *AccountPoolState) tryHitSessionRoute(logicalID, avoidID string, curSeq uint64, ttlMs, nowMs int64) (string, bool, bool) {
	if logicalID == "" {
		return "", false, false
	}
	route, ok := s.SessionRoutes[logicalID]
	if !ok {
		return "", false, false
	}
	if route.SlotIdx == -1 && route.ID != "" && (avoidID == "" || !strings.EqualFold(route.ID, avoidID)) && nowMs < route.ExpiresAtMs {
		return route.ID, true, false
	}
	if route.SlotIdx >= 0 && route.SlotIdx < len(s.SessionSlots) {
		sl := s.SessionSlots[route.SlotIdx]
		if sl != nil && sl.ID == route.ID && (avoidID == "" || !strings.EqualFold(sl.ID, avoidID)) {
			sl.LastUsedSeq, sl.LastSeenAtMs = curSeq, max(sl.LastSeenAtMs, nowMs)
			prevIdle := sl.IdleDeadlineMs
			if sl.BoundLogical != "" && sl.BoundLogical == logicalID {
				sl.IdleDeadlineMs = min(nowMs+ttlMs, sl.HardDeadlineMs)
			}
			route.SeenAtMs = nowMs
			s.SessionRoutes[logicalID] = route
			return sl.ID, true, sl.IdleDeadlineMs-prevIdle >= 30_000
		}
	}
	delete(s.SessionRoutes, logicalID)
	return "", false, true
}

func (s *AccountPoolState) allocateFreeSessionSlot(
	idx int, logicalID, rawCandidate string, allowPassthrough bool, avoidID string, curSeq uint64, ttlMs, nowMs int64,
) string {
	var newID string
	if allowPassthrough && isNonFutureUUIDv7At(rawCandidate, nowMs) &&
		(avoidID == "" || !strings.EqualFold(rawCandidate, avoidID)) && !s.sessionSlotUsesID(rawCandidate) {
		newID = strings.ToLower(strings.TrimSpace(rawCandidate))
	} else {
		newID = MintDistinctUUIDv7(avoidID, max(nowMs, s.SessionLastTs+1))
	}
	s.SessionLastTs = max(s.SessionLastTs, UUIDv7TimestampMs(newID))
	s.SessionSlots[idx] = &SessionSlot{
		ID: newID, BoundLogical: logicalID, CreatedAtMs: nowMs, LastSeenAtMs: nowMs,
		IdleDeadlineMs: nowMs + ttlMs, HardDeadlineMs: nowMs + ttlMs*3, LastUsedSeq: curSeq,
	}
	if logicalID != "" {
		s.SessionRoutes[logicalID] = SessionRoute{SlotIdx: idx, ID: newID, SeenAtMs: nowMs}
	}
	return newID
}

func (s *AccountPoolState) pickEvictableSessionSlot(avoidID string, poolSize int, nowMs int64) int {
	pick := func(ignoreAvoid bool) int {
		idleIdx, inFlightIdx := -1, -1
		var idleSeq, earliestSeq uint64
		var earliestInf int64
		for idx, sl := range s.SessionSlots {
			if sl == nil || (!ignoreAvoid && avoidID != "" && strings.EqualFold(sl.ID, avoidID) && poolSize > 1) {
				continue
			}
			if nowMs >= sl.InFlightUntilMs {
				if idleIdx < 0 || sl.LastUsedSeq < idleSeq {
					idleIdx, idleSeq = idx, sl.LastUsedSeq
				}
			} else if inFlightIdx < 0 || sl.InFlightUntilMs < earliestInf ||
				(sl.InFlightUntilMs == earliestInf && sl.LastUsedSeq < earliestSeq) {
				inFlightIdx, earliestInf, earliestSeq = idx, sl.InFlightUntilMs, sl.LastUsedSeq
			}
		}
		if idleIdx >= 0 {
			return idleIdx
		}
		return inFlightIdx
	}
	if idx := pick(false); idx >= 0 {
		return idx
	}
	return max(pick(true), 0)
}
