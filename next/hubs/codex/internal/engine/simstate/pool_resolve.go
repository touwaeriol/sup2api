package simstate

import (
	"cmp"
	"strings"
)

// PoolResolveParams carries per-request inputs to AccountPoolState.Resolve.
type PoolResolveParams struct {
	Cfg                    PoolConfig
	NowMs                  int64
	CrossAccountFailover   bool
	SynthesizedThreadUUID  bool
	SynthesizedTurnUUID    bool
	ExplicitSessionAnchor  bool
	PreferBorrow           bool
	ThreadOnlyPrev         bool
	LogicalThreadID        string
	LogicalSessionID       string
	RawClientThreadUUID    string
	RawClientTurnID        string
	ParentThreadID         string
	TurnID                 string
	RootTurnID             string
	ParentTurnID           string
	ActiveTurnAnchor       string
	IsToolContinuation     bool
	HasHistory             bool
	UserTurnDigests        []string
	IsSubagent             bool
	IsPrewarm              bool
	ClaimFirstTurn         bool
	WindowNumber           int
	HistoryInit            string
	RequestKind            string
	ThreadSource           string
	CallerScope            string
	PrevLineage            *ResponseLineage
	RestoredParentThreadID string
	RestoredSubagent       string
}

func (p PoolResolveParams) isNewFirstTurn() bool {
	if p.HasHistory || p.IsToolContinuation || p.PrevLineage != nil || p.IsPrewarm || p.isAuxHelper() || p.IsSubagent {
		return false
	}
	return len(p.UserTurnDigests) == 1 || strings.HasPrefix(p.ActiveTurnAnchor, "uturn:0:")
}

func (p PoolResolveParams) slotGuard() slotTurnGuard {
	return slotTurnGuard{
		forbidInFlightNewTurn: p.SynthesizedThreadUUID && p.isNewFirstTurn(),
		synthesizedTurnUUID:   p.SynthesizedTurnUUID,
		callerTurnID:          p.TurnID,
	}
}

func (p PoolResolveParams) isAuxHelper() bool {
	return IsAuxHelper(p.RequestKind, p.ThreadSource, p.PreferBorrow, false)
}

func (p PoolResolveParams) isTurnPoolExempt() bool {
	if p.IsPrewarm || strings.EqualFold(p.RequestKind, "prewarm") {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(p.RequestKind), "compact")
}

func (p PoolResolveParams) effectiveTurnRouteKey() string {
	thr := cmp.Or(p.LogicalThreadID, p.RawClientThreadUUID)
	if p.isAuxHelper() {
		if p.TurnID != "" {
			return "aux:turn:" + strings.ToLower(p.TurnID)
		}
		if p.ActiveTurnAnchor != "" {
			return "aux:anchor:" + thr + ":" + p.ActiveTurnAnchor
		}
		return "aux:thr:" + cmp.Or(thr, "helper")
	}
	if p.IsSubagent {
		logicalRoot := cmp.Or(p.RootTurnID, p.ParentTurnID, p.ParentThreadID, p.TurnID, thr)
		if p.TurnID != "" {
			return scopePoolTurnKey(p.CallerScope, "sub:"+strings.ToLower(logicalRoot)+":"+strings.ToLower(p.TurnID))
		}
		if p.ActiveTurnAnchor != "" {
			return scopePoolTurnKey(p.CallerScope, "sub:"+strings.ToLower(logicalRoot)+":anchor:"+thr+":"+p.ActiveTurnAnchor)
		}
		return ""
	}
	if p.TurnID != "" {
		return scopePoolTurnKey(p.CallerScope, "turn:"+strings.ToLower(p.TurnID))
	}
	if p.ActiveTurnAnchor != "" {
		return scopePoolTurnKey(p.CallerScope, "anchor:"+thr+":"+p.ActiveTurnAnchor)
	}
	if thr != "" {
		return scopePoolTurnKey(p.CallerScope, "thr:"+thr)
	}
	return ""
}

func (s *AccountPoolState) continuesPrevLineage(p PoolResolveParams) bool {
	if p.isAuxHelper() || p.PrevLineage == nil || p.PrevLineage.ThreadID == "" {
		return false
	}
	if p.IsPrewarm {
		return true
	}
	if p.PrevLineage.IsPrewarm || strings.TrimSpace(p.PrevLineage.TurnID) == "" || p.ThreadOnlyPrev {
		return false
	}
	if !p.IsToolContinuation {
		raw := strings.ToLower(strings.TrimSpace(p.RawClientTurnID))
		if raw != "" && !strings.EqualFold(s.lookupMappedClientTurn(p.CallerScope, raw, p.NowMs), p.PrevLineage.TurnID) {
			return false
		}
	}
	return true
}

func (s *AccountPoolState) lookupMappedClientTurn(callerScope, rawLower string, nowMs int64) string {
	if m, ok := s.TurnIDMap[scopePoolTurnKey(callerScope, rawLower)]; ok && nowMs < m.ExpiresAtMs && strings.TrimSpace(m.TurnID) != "" {
		return strings.TrimSpace(m.TurnID)
	}
	return rawLower
}

// CanSatisfyFromL1 reports whether the current pool state already holds live routes
// for this request's session and turn without allocating or rotating any slot.
func (s *AccountPoolState) CanSatisfyFromL1(p PoolResolveParams) bool {
	thrKey := cmp.Or(p.LogicalThreadID, p.RawClientThreadUUID)
	// Always check isAuxHelper BEFORE PrevLineage ([P0] F-02).
	if p.isAuxHelper() {
		return s.canSatisfyAuxL1(p, thrKey)
	}
	if p.PrevLineage != nil && p.PrevLineage.ThreadID != "" {
		return s.canSatisfyPrevLineageL1(p)
	}
	if !s.canSatisfySessionRouteL1(p, thrKey) {
		return false
	}
	if p.Cfg.TurnPoolSize > 0 && !p.isTurnPoolExempt() {
		turnKey := p.effectiveTurnRouteKey()
		r, ok := s.TurnRoutes[turnKey]
		if turnKey == "" || !ok || p.NowMs >= r.ExpiresAtMs {
			return false
		}
		if r.ParentThreadID != "" && !s.hasLiveSessionRoute("sub_thr:"+cmp.Or(thrKey, p.TurnID, "sub"), r.ParentThreadID, 0, p.NowMs) {
			return false
		}
	}
	return true
}

func (s *AccountPoolState) canSatisfyAuxL1(p PoolResolveParams, thrKey string) bool {
	auxKey := "aux_thr:" + cmp.Or(thrKey, "helper")
	if !s.hasLiveSessionRoute(auxKey, "", p.Cfg.SessionPoolSize, p.NowMs) {
		return false
	}
	resolvedID := s.SessionRoutes[auxKey].ID
	if p.ClaimFirstTurn && !s.isThreadFirstTurnClaimed(resolvedID) {
		return false
	}
	if p.Cfg.TurnPoolSize > 0 && !p.isTurnPoolExempt() {
		if s.HelperTurn == nil || p.NowMs >= s.HelperTurn.ExpiresAtMs {
			return false
		}
		if UUIDv7TimestampMs(s.HelperTurn.ID) < plausibleUUIDv7TsAt(resolvedID, p.NowMs) {
			return false
		}
	}
	return true
}

func (s *AccountPoolState) canSatisfyPrevLineageL1(p PoolResolveParams) bool {
	if p.ClaimFirstTurn && !s.isThreadFirstTurnClaimed(p.PrevLineage.ThreadID) {
		return false
	}
	isPre := p.IsPrewarm || strings.EqualFold(p.RequestKind, "prewarm")
	if !s.canSatisfyWindowAndHistoryL1(p.PrevLineage.ThreadID, p.WindowNumber, p.HistoryInit, isPre) {
		return false
	}
	if s.continuesPrevLineage(p) {
		return true
	}
	if p.Cfg.TurnPoolSize > 0 && !p.isTurnPoolExempt() {
		turnKey := p.effectiveTurnRouteKey()
		r, ok := s.TurnRoutes[turnKey]
		return turnKey != "" && ok && p.NowMs < r.ExpiresAtMs
	}
	return true
}

func (s *AccountPoolState) canSatisfySessionRouteL1(p PoolResolveParams, thrKey string) bool {
	isPre := p.IsPrewarm || strings.EqualFold(p.RequestKind, "prewarm")
	if p.IsSubagent {
		if p.CrossAccountFailover {
			return false
		}
		avoid := p.ParentThreadID
		if p.ParentThreadID != "" && p.Cfg.SessionPoolSize > 0 {
			existing := s.resolveExistingParentThread(p.ParentThreadID, p.Cfg.SessionPoolSize, p.NowMs)
			if existing == "" {
				return false
			}
			avoid = existing
		}
		subKey := "sub_thr:" + cmp.Or(thrKey, p.TurnID, "sub")
		if !s.hasLiveSessionRoute(subKey, avoid, 0, p.NowMs) {
			return false
		}
		resolvedID := s.SessionRoutes[subKey].ID
		return (!p.ClaimFirstTurn || s.isThreadFirstTurnClaimed(resolvedID)) &&
			s.canSatisfyWindowAndHistoryL1(resolvedID, p.WindowNumber, p.HistoryInit, isPre)
	}
	if p.Cfg.SessionPoolSize <= 0 {
		return true
	}
	if r, ok := s.SessionRoutes[thrKey]; !ok || r.SlotIdx == evictedSessionRouteSlotIdx {
		return false
	}
	resolvedID := s.lookupLiveRouteThreadID(thrKey, "", p.Cfg.SessionPoolSize, p.NowMs)
	if resolvedID == "" {
		return false
	}
	if r, ok := s.SessionRoutes[thrKey]; ok && r.SlotIdx >= 0 && r.SlotIdx < len(s.SessionSlots) {
		if p.slotGuard().blocksInFlightSlot(s.SessionSlots[r.SlotIdx], p.NowMs) {
			return false
		}
	}
	return (!p.ClaimFirstTurn || s.isThreadFirstTurnClaimed(resolvedID)) &&
		s.canSatisfyWindowAndHistoryL1(resolvedID, p.WindowNumber, p.HistoryInit, isPre)
}

// Resolve mutates AccountPoolState deterministically to assign session and turn slots.
func (s *AccountPoolState) Resolve(p PoolResolveParams) (decision PoolDecision, dirty bool) {
	if s.continuesPrevLineage(p) {
		return s.resolveContinuedPrevLineage(p)
	}

	s.demoteOrphanSubagentParams(&p, &decision)
	allowPassthrough := !p.CrossAccountFailover
	allowThreadUUID := allowPassthrough && !p.SynthesizedThreadUUID
	thrLogical := cmp.Or(p.LogicalThreadID, p.RawClientThreadUUID)
	candThreadUUID := cmp.Or(p.RawClientThreadUUID, p.LogicalThreadID)

	pooledParent := s.assignSessionTarget(p, thrLogical, candThreadUUID, allowThreadUUID, &decision, &dirty)
	if decision.ParentThreadID != "" && (decision.ThreadID == "" || strings.EqualFold(decision.ThreadID, decision.ParentThreadID)) {
		childDepth := max(decision.SubagentDepth, s.threadSubagentDepth(decision.ParentThreadID)+1)
		decision.SubagentDepth = childDepth
		var cChanged bool
		decision.ThreadID, _, _, cChanged = s.resolveNonSlotThreadWithDepth(
			"sub_thr:"+cmp.Or(thrLogical, p.TurnID, "sub"), "", false,
			decision.ParentThreadID, 0, childDepth, p.Cfg.SessionTTL.Milliseconds(), p.NowMs,
		)
		dirty = dirty || cChanged
	}

	isPre := p.IsPrewarm || strings.EqualFold(p.RequestKind, "prewarm")
	effWin := p.WindowNumber
	if decision.SessionPooled && decision.SessionSlotNew && normalizeHistoryInit(p.HistoryInit) == "new" {
		effWin = 0
	}
	winNum, histInit, wch := s.syncWindowAndHistory(decision.ThreadID, effWin, p.HistoryInit, isPre)
	decision.MinWindowNumber, decision.LockedHistoryInit = winNum, histInit
	dirty = dirty || wch

	if isPre {
		decision.TurnIDMap = s.snapshotTurnIDMap(p.CallerScope, p.NowMs)
		return decision, dirty
	}
	isNewUserTurn := !p.isAuxHelper() && !p.IsToolContinuation
	if p.Cfg.TurnPoolSize == 0 || p.isTurnPoolExempt() {
		prevAct := s.activeTurnForThread(decision.ThreadID)
		claimed, ch := s.touchDispatchedThread(decision.ThreadID, p.TurnID, p.NowMs, !p.isAuxHelper(), p.ClaimFirstTurn)
		ach := s.recordDispatchedTurnActivity(decision.ThreadID, p.HasHistory, isNewUserTurn, prevAct, p.TurnID)
		decision.ClaimedFirstTurn = claimed
		decision.TurnID, decision.RootTurnID, decision.ParentTurnID = p.TurnID, p.RootTurnID, p.ParentTurnID
		decision.TurnIDMap = s.snapshotTurnIDMap(p.CallerScope, p.NowMs)
		return decision, dirty || ch || ach
	}

	s.assignTurnTarget(p, pooledParent, allowPassthrough, &decision, &dirty)
	prevAct := s.activeTurnForThread(decision.ThreadID)
	claimed, ch := s.touchDispatchedThread(decision.ThreadID, decision.TurnID, p.NowMs, !p.isAuxHelper(), p.ClaimFirstTurn)
	ach := s.recordDispatchedTurnActivity(decision.ThreadID, p.HasHistory, isNewUserTurn, prevAct, decision.TurnID)
	decision.ClaimedFirstTurn = claimed
	decision.TurnIDMap = s.snapshotTurnIDMap(p.CallerScope, p.NowMs)
	return decision, dirty || ch || ach
}

func (s *AccountPoolState) resolveContinuedPrevLineage(p PoolResolveParams) (PoolDecision, bool) {
	orphanDropped := p.IsSubagent && p.RestoredParentThreadID == "" && p.RestoredSubagent == "" && s.isOrphanSubagent(p)
	d := PoolDecision{
		SessionPooled:         p.Cfg.SessionPoolSize > 0,
		TurnPooled:            p.Cfg.TurnPoolSize > 0 && !p.isTurnPoolExempt(),
		SessionReused:         true,
		OrphanSubagentDropped: orphanDropped,
		SubagentDepth:         s.threadSubagentDepth(p.PrevLineage.ThreadID),
		ThreadID:              p.PrevLineage.ThreadID,
		SessionID:             cmp.Or(p.PrevLineage.SessionID, p.PrevLineage.ThreadID),
		ParentThreadID:        p.RestoredParentThreadID,
		BorrowedSubagent:      p.RestoredSubagent,
		TurnID:                p.PrevLineage.TurnID,
		RootTurnID:            p.PrevLineage.RootTurnID,
		ParentTurnID:          p.PrevLineage.ParentTurnID,
		TurnBorrowed:          !orphanDropped && p.IsSubagent && (p.PrevLineage.ParentTurnID != "" || !strings.EqualFold(p.PrevLineage.RootTurnID, p.PrevLineage.TurnID)),
		TurnIDMap:             s.snapshotTurnIDMap(p.CallerScope, p.NowMs),
	}
	isPre := p.IsPrewarm || strings.EqualFold(p.RequestKind, "prewarm")
	reboundCh := s.rebindEvictedContinuationThread(p, d.ThreadID)
	prevAct := s.activeTurnForThread(d.ThreadID)
	claimed, ch := s.touchDispatchedThread(d.ThreadID, d.TurnID, p.NowMs, !isPre, p.ClaimFirstTurn)
	ach := s.recordDispatchedTurnActivity(d.ThreadID, p.HasHistory, false, prevAct, d.TurnID)
	winNum, histInit, wch := s.syncWindowAndHistory(d.ThreadID, p.WindowNumber, p.HistoryInit, isPre)
	d.ClaimedFirstTurn, d.MinWindowNumber, d.LockedHistoryInit = claimed, winNum, histInit
	if p.IsPrewarm {
		d.TurnID, d.RootTurnID = "", ""
	}
	return d, reboundCh || ch || ach || wch
}

// BorrowReadOnlyOnContention computes a wire-valid PoolDecision strictly from already-committed
// TurnSlots in authoritative s for subagent/aux borrowers, while regular root user turns never
// borrow cross-thread RootTurnID / ParentTurnID ([P2] F-11).
func (s AccountPoolState) BorrowReadOnlyOnContention(p PoolResolveParams) PoolDecision {
	cp := s.Clone()
	if p.Cfg.TurnPoolSize == 0 || p.isTurnPoolExempt() || (!p.isAuxHelper() && !p.IsSubagent && strings.TrimSpace(p.ParentThreadID) == "") {
		d, _ := cp.Resolve(p)
		return d
	}
	if turnKey := p.effectiveTurnRouteKey(); turnKey != "" {
		if r, ok := cp.TurnRoutes[turnKey]; ok && p.NowMs < r.ExpiresAtMs && r.RootTurnID != "" && r.TurnID != "" {
			d, _ := cp.Resolve(p)
			return d
		}
	}
	prefSess := strings.TrimSpace(p.ParentThreadID)
	if prefSess != "" {
		if resolved := cp.resolveExistingParentThread(prefSess, p.Cfg.SessionPoolSize, p.NowMs); resolved != "" {
			prefSess = resolved
		}
	}
	var fill *RootTurnSlot
	for _, sl := range cp.TurnSlots {
		if sl == nil || p.NowMs >= sl.ExpiresAtMs || sl.ID == "" {
			continue
		}
		if fill == nil || (prefSess != "" && strings.EqualFold(sl.OwnerSession, prefSess)) {
			fill = sl
			if prefSess != "" && strings.EqualFold(sl.OwnerSession, prefSess) {
				break
			}
		}
	}
	if fill == nil {
		d, _ := cp.Resolve(p)
		return d
	}
	cp.ensureTurnSlotsSize(p.Cfg.TurnPoolSize)
	for i := range cp.TurnSlots {
		if cp.TurnSlots[i] == nil || p.NowMs >= cp.TurnSlots[i].ExpiresAtMs {
			dup := *fill
			cp.TurnSlots[i] = &dup
		}
	}
	d, _ := cp.Resolve(p)
	return d
}
