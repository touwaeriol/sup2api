package simstate

import (
	"cmp"
	"strings"
	"time"
)

type turnResolution struct {
	slotIdx          int
	contExp          int64
	rootTurnID       string
	parentTurnID     string
	parentThreadID   string
	borrowedSubagent string
	turnID           string
	slotNew          bool
	borrowed         bool
}

func (s *AccountPoolState) assignTurnTarget(
	p PoolResolveParams,
	pooledParent string,
	allowPassthrough bool,
	decision *PoolDecision,
	dirty *bool,
) {
	decision.TurnPooled = true
	ownerSession := cmp.Or(pooledParent, decision.ThreadID)
	floorTs := max(plausibleUUIDv7TsAt(ownerSession, p.NowMs), plausibleUUIDv7TsAt(decision.ThreadID, p.NowMs))
	parentThreadTs := plausibleUUIDv7TsAt(pooledParent, p.NowMs)

	tRes, tChanged := s.resolveRootTurn(p, allowPassthrough && !p.SynthesizedTurnUUID, ownerSession, floorTs, parentThreadTs)
	*dirty = *dirty || tChanged
	decision.TurnID, decision.RootTurnID = tRes.turnID, tRes.rootTurnID
	decision.ParentTurnID, decision.BorrowedSubagent = tRes.parentTurnID, cmp.Or(tRes.borrowedSubagent, decision.BorrowedSubagent)
	decision.TurnSlotNew, decision.TurnBorrowed = tRes.slotNew, tRes.borrowed
}

func (s *AccountPoolState) ensureTurnSlotsSize(poolSize int) {
	if len(s.TurnSlots) < poolSize {
		grown := make([]*RootTurnSlot, poolSize)
		copy(grown, s.TurnSlots)
		s.TurnSlots = grown
	} else if len(s.TurnSlots) > poolSize {
		s.TurnSlots = s.TurnSlots[:poolSize]
	}
}

func turnRouteContinuationExpiry(turnTTLMs, sessionTTLMs, nowMs int64) int64 {
	return nowMs + max(turnTTLMs*2, sessionTTLMs, (4*time.Hour).Milliseconds())
}

func (s *AccountPoolState) resolveRootTurn(
	p PoolResolveParams, allowPassthrough bool, ownerSession string, minTsMs, parentThreadTsMs int64,
) (turnResolution, bool) {
	ttlMs, nowMs := p.Cfg.TurnTTL.Milliseconds(), p.NowMs
	s.ensureTurnSlotsSize(p.Cfg.TurnPoolSize)
	if s.TurnRoutes == nil {
		s.TurnRoutes = make(map[string]RootTurnRoute)
	}
	if s.RootLineage == nil {
		s.RootLineage = make(map[string]RootLineageEntry)
	}
	if s.TurnIDMap == nil {
		s.TurnIDMap = make(map[string]MappedTurnEntry)
	}
	s.TurnSeq++
	curSeq := s.TurnSeq
	contExp := turnRouteContinuationExpiry(ttlMs, p.Cfg.SessionTTL.Milliseconds(), nowMs)
	changed := false
	for i, sl := range s.TurnSlots {
		if sl != nil && nowMs >= sl.ExpiresAtMs {
			s.TurnSlots[i], changed = nil, true
		}
	}
	if s.HelperTurn != nil && nowMs >= s.HelperTurn.ExpiresAtMs {
		s.HelperTurn, changed = nil, true
	}
	s.pruneTurnMaps(nowMs)

	if p.isAuxHelper() {
		return s.resolveAuxHelperTurn(p, allowPassthrough, ownerSession, minTsMs, curSeq, ttlMs, contExp, changed)
	}
	if !p.IsSubagent {
		return s.resolveUserRootTurn(p, allowPassthrough, ownerSession, minTsMs, curSeq, ttlMs, contExp, changed)
	}
	return s.resolveSubagentTurn(p, allowPassthrough, ownerSession, minTsMs, parentThreadTsMs, curSeq, ttlMs, contExp, changed)
}

func (s *AccountPoolState) resolveAuxHelperTurn(
	p PoolResolveParams, allowPassthrough bool, ownerSession string, minTsMs int64, curSeq uint64, ttlMs, contExp int64, changed bool,
) (turnResolution, bool) {
	nowMs := p.NowMs
	if s.HelperTurn != nil && nowMs < s.HelperTurn.ExpiresAtMs {
		return s.reuseOrBorrowHelperTurn(minTsMs, nowMs, curSeq, contExp, changed)
	}
	freeIdx := -1
	for idx := range p.Cfg.TurnPoolSize {
		if s.TurnSlots[idx] == nil {
			freeIdx = idx
			break
		}
	}
	if freeIdx >= 0 || p.Cfg.TurnPoolSize == 0 {
		floor := max(nowMs, minTsMs, s.TurnLastTs+1)
		var helperTurnID string
		if allowPassthrough && isTurnPassthroughUUIDv7At(p.TurnID, nowMs) && UUIDv7TimestampMs(p.TurnID) >= minTsMs && !s.turnSlotUsesID(p.TurnID) {
			helperTurnID = strings.ToLower(strings.TrimSpace(p.TurnID))
		} else {
			helperTurnID = MintUUIDv7WithMinTs(floor)
		}
		s.TurnLastTs = clampTurnLastTs(s.TurnLastTs, UUIDv7TimestampMs(helperTurnID), floor)
		if freeIdx >= 0 {
			slot := &RootTurnSlot{
				ID: helperTurnID, OwnerSession: ownerSession, LastTurnID: helperTurnID,
				CreatedAtMs: nowMs, ExpiresAtMs: nowMs + ttlMs, LastUsedSeq: curSeq, IsHelper: true,
			}
			cp := *slot
			s.TurnSlots[freeIdx], s.HelperTurn = slot, &cp
		}
		return turnResolution{slotIdx: freeIdx, contExp: contExp, rootTurnID: helperTurnID, turnID: helperTurnID, slotNew: true}, true
	}

	bIdx := pickRotateTurnSlot(s.TurnSlots, ownerSession)
	sl := s.TurnSlots[bIdx]
	sl.LastUsedSeq = curSeq
	bRoot, pTurn := sl.ID, cmp.Or(sl.LastTurnID, sl.ID)
	bFloor := max(nowMs, minTsMs, UUIDv7TimestampMs(bRoot)+1, UUIDv7TimestampMs(pTurn)+1, s.TurnLastTs+1)
	bTurn := mintDistinctFromBoth(bRoot, pTurn, bFloor)
	s.TurnLastTs = max(s.TurnLastTs, UUIDv7TimestampMs(bTurn))
	sl.LastTurnID = bTurn
	return turnResolution{
		slotIdx: bIdx, contExp: contExp, rootTurnID: bRoot, parentTurnID: pTurn,
		turnID: bTurn, borrowed: true,
	}, true
}

func (s *AccountPoolState) reuseOrBorrowHelperTurn(minTsMs, nowMs int64, curSeq uint64, contExp int64, changed bool) (turnResolution, bool) {
	s.HelperTurn.LastUsedSeq = curSeq
	hIdx := -1
	for idx, sl := range s.TurnSlots {
		if sl != nil && sl.ID == s.HelperTurn.ID {
			sl.LastUsedSeq, hIdx = curSeq, idx
		}
	}
	if UUIDv7TimestampMs(s.HelperTurn.ID) >= minTsMs {
		return turnResolution{slotIdx: hIdx, contExp: contExp, rootTurnID: s.HelperTurn.ID, turnID: s.HelperTurn.ID}, changed
	}
	bRoot, pTurn := s.HelperTurn.ID, cmp.Or(s.HelperTurn.LastTurnID, s.HelperTurn.ID)
	bFloor := max(nowMs, minTsMs, UUIDv7TimestampMs(bRoot)+1, UUIDv7TimestampMs(pTurn)+1, s.TurnLastTs+1)
	bTurn := mintDistinctFromBoth(bRoot, pTurn, bFloor)
	s.TurnLastTs = max(s.TurnLastTs, UUIDv7TimestampMs(bTurn))
	s.HelperTurn.LastTurnID = bTurn
	if hIdx >= 0 && s.TurnSlots[hIdx] != nil {
		s.TurnSlots[hIdx].LastTurnID = bTurn
	}
	return turnResolution{slotIdx: hIdx, contExp: contExp, rootTurnID: bRoot, parentTurnID: pTurn, turnID: bTurn, borrowed: true}, true
}

func (s *AccountPoolState) resolveUserRootTurn(
	p PoolResolveParams, allowPassthrough bool, ownerSession string, minTsMs int64, curSeq uint64, ttlMs, contExp int64, changed bool,
) (turnResolution, bool) {
	nowMs := p.NowMs
	thr := cmp.Or(p.LogicalThreadID, p.RawClientThreadUUID)
	logicalRoot := strings.ToLower(strings.TrimSpace(cmp.Or(p.RootTurnID, p.ParentTurnID, p.ParentThreadID, p.TurnID, thr)))
	turnKey := p.effectiveTurnRouteKey()

	if res, hit, ch := s.tryHitUserTurnRoute(p, turnKey, logicalRoot, curSeq, contExp, nowMs); hit {
		return res, changed || ch
	} else if ch {
		changed = true
	}

	for idx := range p.Cfg.TurnPoolSize {
		if s.TurnSlots[idx] != nil {
			continue
		}
		rootID := s.mintUserRootTurnID(p, allowPassthrough, minTsMs, nowMs)
		s.TurnSlots[idx] = &RootTurnSlot{
			ID: rootID, OwnerSession: ownerSession, LastTurnID: rootID,
			CreatedAtMs: nowMs, ExpiresAtMs: nowMs + ttlMs, LastUsedSeq: curSeq,
		}
		// Dual-index TurnRoutes under BOTH p.TurnID and finalTurnID ([P0] F-01).
		s.storeTurnRouteKeys(p, logicalRoot, rootID, RootTurnRoute{
			SlotIdx: idx, RootTurnID: rootID, TurnID: rootID, ExpiresAtMs: contExp, SeenAtMs: nowMs,
		})
		s.storeLineageKeys(idx, rootID, contExp, nowMs, logicalRoot, p.TurnID, p.RawClientTurnID, rootID, thr)
		s.recordTurnIDRewrite(p, p.TurnID, rootID, rootID, contExp, nowMs)
		return turnResolution{slotIdx: idx, contExp: contExp, rootTurnID: rootID, turnID: rootID, slotNew: true}, true
	}

	targetIdx := pickBorrowUserTurnSlot(s.TurnSlots, ownerSession)
	sl := s.TurnSlots[targetIdx]
	sl.LastUsedSeq = curSeq
	borrowedRoot, parentTurn := sl.ID, cmp.Or(sl.LastTurnID, sl.ID)
	ownerThreadTs := plausibleUUIDv7TsAt(sl.OwnerSession, nowMs)
	tFloor := max(nowMs, minTsMs, ownerThreadTs+1, UUIDv7TimestampMs(borrowedRoot)+1, UUIDv7TimestampMs(parentTurn)+1, s.TurnLastTs+1)
	childTurnID := mintChildTurnCandidate(p, allowPassthrough, borrowedRoot, parentTurn, minTsMs, ownerThreadTs, tFloor, nowMs)
	s.TurnLastTs = clampTurnLastTs(s.TurnLastTs, UUIDv7TimestampMs(childTurnID), tFloor)
	sl.LastTurnID = childTurnID

	s.storeTurnRouteKeys(p, logicalRoot, childTurnID, RootTurnRoute{
		SlotIdx: targetIdx, RootTurnID: borrowedRoot, TurnID: childTurnID,
		ParentTurnID: parentTurn, ExpiresAtMs: contExp, SeenAtMs: nowMs,
	})
	s.storeLineageKeys(targetIdx, borrowedRoot, contExp, nowMs, logicalRoot, p.TurnID, p.RawClientTurnID, childTurnID, thr)
	s.recordTurnIDRewrite(p, p.TurnID, childTurnID, borrowedRoot, contExp, nowMs)
	return turnResolution{
		slotIdx: targetIdx, contExp: contExp, rootTurnID: borrowedRoot, parentTurnID: parentTurn,
		turnID: childTurnID, borrowed: true,
	}, true
}

func (s *AccountPoolState) resolveSubagentTurn(
	p PoolResolveParams, allowPassthrough bool, ownerSession string, minTsMs, parentThreadTsMs int64, curSeq uint64, ttlMs, contExp int64, changed bool,
) (turnResolution, bool) {
	nowMs := p.NowMs
	thr := cmp.Or(p.LogicalThreadID, p.RawClientThreadUUID)
	logicalRoot := strings.ToLower(strings.TrimSpace(cmp.Or(p.RootTurnID, p.ParentTurnID, p.ParentThreadID, p.TurnID, thr)))
	turnKey := p.effectiveTurnRouteKey()

	if res, hit, ch := s.tryHitUserTurnRoute(p, turnKey, logicalRoot, curSeq, contExp, nowMs); hit {
		res.borrowed = true
		return res, changed || ch
	} else if ch {
		changed = true
	}

	rootSlotIdx, effectiveRootTurn, slotNew, ch := s.resolveSubagentRootLineage(p, logicalRoot, allowPassthrough, ownerSession, minTsMs, curSeq, ttlMs, contExp)
	changed = changed || ch
	rootTs := UUIDv7TimestampMs(effectiveRootTurn)
	effectiveParentTurn, pch := s.resolveSubagentParentTurn(p, effectiveRootTurn, allowPassthrough, rootTs, parentThreadTsMs, contExp, nowMs)
	changed = changed || pch

	parentTurnTs := UUIDv7TimestampMs(effectiveParentTurn)
	tMin := max(nowMs, minTsMs, rootTs+1, parentTurnTs+1, s.TurnLastTs+1)
	subTurnID := mintChildTurnCandidate(p, allowPassthrough, effectiveRootTurn, effectiveParentTurn, minTsMs, 0, tMin, nowMs)
	s.TurnLastTs = clampTurnLastTs(s.TurnLastTs, UUIDv7TimestampMs(subTurnID), tMin)
	// Dual-index subagent TurnRoutes under logicalRoot AND effectiveRootTurn for both caller and final turn IDs ([P1] #1).
	s.storeTurnRouteKeys(p, logicalRoot, subTurnID, RootTurnRoute{
		SlotIdx: rootSlotIdx, RootTurnID: effectiveRootTurn, TurnID: subTurnID,
		ParentTurnID: effectiveParentTurn, ExpiresAtMs: contExp, SeenAtMs: nowMs,
	})
	s.storeLineageKeys(rootSlotIdx, effectiveRootTurn, contExp, nowMs, effectiveRootTurn, logicalRoot, p.TurnID, p.RawClientTurnID, subTurnID, thr)
	s.recordTurnIDRewrite(p, p.TurnID, subTurnID, effectiveRootTurn, contExp, nowMs)
	return turnResolution{
		slotIdx: rootSlotIdx, contExp: contExp, rootTurnID: effectiveRootTurn,
		parentTurnID: effectiveParentTurn, turnID: subTurnID, slotNew: slotNew, borrowed: true,
	}, true
}
