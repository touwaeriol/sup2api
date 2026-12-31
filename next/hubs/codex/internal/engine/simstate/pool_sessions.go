package simstate

import (
	"cmp"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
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
		isPre := p.IsPrewarm || strings.EqualFold(p.RequestKind, "prewarm")
		markInf := !isPre && !p.isAuxHelper()
		preferShallow := p.isStatelessScatter()
		var turnCapTs int64
		if !p.SynthesizedTurnUUID && !p.CrossAccountFailover && isTurnPassthroughUUIDv7At(p.TurnID, p.NowMs) {
			turnCapTs = UUIDv7TimestampMs(p.TurnID)
		}
		resolvedID, tNew, tReused, tForked, tChanged := s.resolveSessionSlotGuardedMode(
			thrLogical, candThreadUUID, allowThreadUUID, "", p.HistoryInit, p.TurnID,
			p.slotGuard(), preferShallow, markInf, turnCapTs, p.Cfg.SessionPoolSize, ttlMs, p.NowMs,
		)
		*dirty = *dirty || tChanged
		decision.ThreadID = resolvedID
		decision.SessionSlotNew, decision.SessionReused, decision.CollisionForked = tNew, tReused, tForked
		decision.SessionID = s.resolveSessionIDField(
			p.LogicalSessionID, thrLogical, decision.ThreadID, "", "", p.HistoryInit, p.TurnID,
			markInf, turnCapTs, allowThreadUUID, p.Cfg.SessionPoolSize, ttlMs, p.NowMs, dirty, &decision.SessionSlotNew,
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
			pooledParent = s.resolveExistingParentThread(p.ParentThreadID, p.Cfg.SessionPoolSize, p.NowMs)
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
	if pooledParent != "" && strings.EqualFold(strings.TrimSpace(p.LogicalSessionID), p.ParentThreadID) {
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
	rawSession, origThread, pooledThread, origParent, pooledParent, histInit, activeTurnID string,
	markInFlight bool, turnCapTs int64, allowPassthrough bool, poolSize int, ttlMs, nowMs int64, dirty, slotNew *bool,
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
		id, isNew, _, ch := s.resolveSessionSlotFull(rhs, rhs, allowPassthrough, "", histInit, activeTurnID, markInFlight, turnCapTs, poolSize, ttlMs, nowMs)
		*dirty, *slotNew = *dirty || ch, *slotNew || isNew
		return pfx + ":" + id
	}
	id, isNew, _, ch := s.resolveSessionSlotFull(rawSession, rawSession, allowPassthrough, "", histInit, activeTurnID, markInFlight, turnCapTs, poolSize, ttlMs, nowMs)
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
	return s.resolveSessionSlotFull(logicalID, rawCandidate, allowPassthrough, avoidID, "", "", false, 0, poolSize, ttlMs, nowMs)
}

func (s *AccountPoolState) resolveSessionSlotFull(
	logicalID, rawCandidate string, allowPassthrough bool, avoidID, histInit, activeTurnID string,
	markInFlight bool, turnCapTs int64, poolSize int, ttlMs, nowMs int64,
) (resolved string, slotNew, reused, changed bool) {
	resolved, slotNew, reused, _, changed = s.resolveSessionSlotGuarded(
		logicalID, rawCandidate, allowPassthrough, avoidID, histInit, activeTurnID,
		slotTurnGuard{}, markInFlight, turnCapTs, poolSize, ttlMs, nowMs,
	)
	return resolved, slotNew, reused, changed
}

func (s *AccountPoolState) resolveSessionSlotGuarded(
	logicalID, rawCandidate string, allowPassthrough bool, avoidID, histInit, activeTurnID string,
	guard slotTurnGuard, markInFlight bool, turnCapTs int64, poolSize int, ttlMs, nowMs int64,
) (resolved string, slotNew, reused, forked, changed bool) {
	return s.resolveSessionSlotGuardedMode(
		logicalID, rawCandidate, allowPassthrough, avoidID, histInit, activeTurnID,
		guard, false, markInFlight, turnCapTs, poolSize, ttlMs, nowMs,
	)
}

func (s *AccountPoolState) resolveSessionSlotGuardedMode(
	logicalID, rawCandidate string, allowPassthrough bool, avoidID, histInit, activeTurnID string,
	guard slotTurnGuard, preferShallow, markInFlight bool, turnCapTs int64, poolSize int, ttlMs, nowMs int64,
) (resolved string, slotNew, reused, forked, changed bool) {
	if poolSize <= 0 {
		return logicalID, false, false, false, false
	}
	s.ensureSessionSlotsSize(poolSize)
	if s.SessionRoutes == nil {
		s.SessionRoutes = make(map[string]SessionRoute)
	}
	s.SessionSeq++
	curSeq := s.SessionSeq
	changed = s.expireDeadSessionSlots(nowMs)
	if logicalID != "" {
		if route, ok := s.SessionRoutes[logicalID]; ok && route.SlotIdx == evictedSessionRouteSlotIdx {
			if reloadedID, ok := s.reloadEvictedSessionRoute(
				logicalID, avoidID, histInit, activeTurnID, route, preferShallow, markInFlight, curSeq, poolSize, ttlMs, nowMs,
			); ok {
				return reloadedID, false, true, false, true
			}
			delete(s.SessionRoutes, logicalID)
			changed = true
		}
	}
	hitID, hit, forked, ch := s.tryHitSessionRoute(logicalID, avoidID, guard, curSeq, ttlMs, nowMs)
	if hit {
		return hitID, false, true, false, changed || ch
	}
	if ch {
		changed = true
	}
	s.pruneSessionRoutesAt(nowMs)

	var initHist, initTurn string
	var initInf int64
	if markInFlight {
		initHist = normalizeHistoryInit(histInit)
		initTurn = strings.TrimSpace(activeTurnID)
		initInf = nowMs + SessionSlotInFlightMs
	}

	for idx := range poolSize {
		if s.SessionSlots[idx] == nil {
			newID := s.mintSlotOrOverflowThreadID(logicalID, rawCandidate, allowPassthrough && !forked, avoidID, turnCapTs, nowMs)
			bindKey := logicalID
			if forked {
				bindKey = newID
			}
			s.writeFreshSessionSlot(idx, newID, bindKey, initHist, initTurn, initInf, curSeq, ttlMs, nowMs)
			return newID, true, false, forked, true
		}
	}

	// Evict ONLY an idle slot (nowMs >= sl.InFlightUntilMs), preserving the displaced
	// conversation's logical -> finalThreadID mapping in SessionRoutes for 4h TTL!
	if targetIdx := s.pickIdleSessionSlotMode(avoidID, preferShallow, poolSize, nowMs); targetIdx >= 0 {
		oldSlot := s.SessionSlots[targetIdx]
		newID := s.mintSlotOrOverflowThreadID(logicalID, rawCandidate, allowPassthrough && !forked, avoidID, turnCapTs, nowMs)
		bindKey := logicalID
		if forked {
			bindKey = newID
		}
		s.demoteSlotToRetainedRoute(targetIdx, oldSlot, bindKey, nowMs, nowMs)
		s.writeFreshSessionSlot(targetIdx, newID, bindKey, initHist, initTurn, initInf, curSeq, ttlMs, nowMs)
		return newID, true, false, forked, true
	}

	// All SessionSlots are actively in-flight for other conversations: never hijack an in-flight slot!
	overflowID := s.mintSlotOrOverflowThreadID(logicalID, rawCandidate, allowPassthrough && !forked, avoidID, turnCapTs, nowMs)
	routeKey := logicalID
	if forked {
		routeKey = overflowID
	}
	if routeKey != "" {
		s.SessionRoutes[routeKey] = SessionRoute{
			SlotIdx:     -1,
			ID:          overflowID,
			SeenAtMs:    nowMs,
			ExpiresAtMs: nowMs + max(ttlMs, int64(30*60_000)),
			HistoryInit: initHist,
		}
	}
	return overflowID, true, false, forked, true
}

func (s *AccountPoolState) writeFreshSessionSlot(
	idx int, newID, logicalID, initHist, initTurn string, initInf int64, curSeq uint64, ttlMs, nowMs int64,
) {
	s.SessionSlots[idx] = &SessionSlot{
		ID:              newID,
		BoundLogical:    logicalID,
		CreatedAtMs:     nowMs,
		LastSeenAtMs:    nowMs,
		IdleDeadlineMs:  nowMs + ttlMs,
		HardDeadlineMs:  nowMs + ttlMs*3,
		LastUsedSeq:     curSeq,
		InFlightUntilMs: initInf,
		ActiveTurnID:    initTurn,
		HistoryInit:     initHist,
	}
	if logicalID != "" {
		s.SessionRoutes[logicalID] = SessionRoute{SlotIdx: idx, ID: newID, SeenAtMs: nowMs}
	}
}

func (s *AccountPoolState) mintSlotOrOverflowThreadID(
	logicalID, rawCandidate string, allowPassthrough bool, avoidID string, turnCapTs, nowMs int64,
) string {
	var newID string
	if allowPassthrough && isNonFutureUUIDv7At(rawCandidate, nowMs) &&
		(avoidID == "" || !strings.EqualFold(rawCandidate, avoidID)) &&
		!s.sessionThreadUsesID(rawCandidate) &&
		(turnCapTs <= 0 || UUIDv7TimestampMs(rawCandidate) <= turnCapTs) {
		newID = strings.ToLower(strings.TrimSpace(rawCandidate))
	} else {
		var logicalTs int64
		if isNonFutureUUIDv7At(logicalID, nowMs) {
			logicalTs = UUIDv7TimestampMs(logicalID)
		}
		mintFloor := max(logicalTs, nowMs, s.SessionLastTs+1)
		if turnCapTs >= minPoolUUIDv7Ms && turnCapTs < mintFloor {
			mintFloor = turnCapTs
		}
		newID = s.mintUniqueThreadUUID(avoidID, mintFloor)
	}
	s.SessionLastTs = clampTurnLastTs(s.SessionLastTs, UUIDv7TimestampMs(newID), max(nowMs, s.SessionLastTs+1))
	return newID
}

func (s *AccountPoolState) expireDeadSessionSlots(nowMs int64) bool {
	changed := false
	for i, sl := range s.SessionSlots {
		if sl == nil || (nowMs < sl.IdleDeadlineMs && nowMs < sl.HardDeadlineMs) {
			continue
		}
		s.SessionSlots[i], changed = nil, true
		s.demoteSlotToRetainedRoute(i, sl, "", cmp.Or(sl.LastSeenAtMs, sl.CreatedAtMs), nowMs)
	}
	return changed
}

func (s *AccountPoolState) pickIdleSessionSlot(avoidID string, poolSize int, nowMs int64) int {
	pick := func(ignoreAvoid bool) int {
		idleIdx := -1
		var idleSeq uint64
		for idx, sl := range s.SessionSlots {
			if sl == nil || nowMs < sl.InFlightUntilMs {
				continue
			}
			if !ignoreAvoid && avoidID != "" && strings.EqualFold(sl.ID, avoidID) && poolSize > 1 {
				continue
			}
			if idleIdx < 0 || sl.LastUsedSeq < idleSeq {
				idleIdx, idleSeq = idx, sl.LastUsedSeq
			}
		}
		return idleIdx
	}
	if idx := pick(false); idx >= 0 {
		return idx
	}
	return pick(true)
}
