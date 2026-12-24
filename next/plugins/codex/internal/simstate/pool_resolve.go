package simstate

import (
	"cmp"
	"strings"
)

// PoolResolveParams carries per-request inputs to AccountPoolState.Resolve.
type PoolResolveParams struct {
	Cfg                   PoolConfig
	NowMs                 int64
	CrossAccountFailover  bool
	SynthesizedThreadUUID bool
	SynthesizedTurnUUID   bool
	PreferBorrow          bool
	ThreadOnlyPrev        bool
	LogicalThreadID       string
	LogicalSessionID      string
	RawClientThreadUUID   string
	RawClientTurnID       string
	ParentThreadID        string
	TurnID                string
	RootTurnID            string
	ParentTurnID          string
	ActiveTurnAnchor      string
	IsToolContinuation    bool
	IsSubagent            bool
	IsPrewarm             bool
	ClaimFirstTurn        bool
	WindowNumber          int
	HistoryInit           string
	RequestKind           string
	ThreadSource          string
	PrevLineage           *ResponseLineage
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
			return "sub:" + strings.ToLower(logicalRoot) + ":" + strings.ToLower(p.TurnID)
		}
		if p.ActiveTurnAnchor != "" {
			return "sub:" + strings.ToLower(logicalRoot) + ":anchor:" + thr + ":" + p.ActiveTurnAnchor
		}
		return ""
	}
	if p.TurnID != "" {
		return "turn:" + strings.ToLower(p.TurnID)
	}
	if p.ActiveTurnAnchor != "" {
		return "anchor:" + thr + ":" + p.ActiveTurnAnchor
	}
	if thr != "" {
		return "thr:" + thr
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
		if raw != "" && !strings.EqualFold(s.lookupMappedClientTurn(raw, p.NowMs), p.PrevLineage.TurnID) {
			return false
		}
	}
	return true
}

func (s *AccountPoolState) lookupMappedClientTurn(rawLower string, nowMs int64) string {
	if m, ok := s.TurnIDMap[rawLower]; ok && nowMs < m.ExpiresAtMs && strings.TrimSpace(m.TurnID) != "" {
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
	if !s.canSatisfyWindowAndHistoryL1(p.PrevLineage.ThreadID, p.WindowNumber, p.HistoryInit) {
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
	if p.IsSubagent {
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
			s.canSatisfyWindowAndHistoryL1(resolvedID, p.WindowNumber, p.HistoryInit)
	}
	if p.Cfg.SessionPoolSize <= 0 {
		return true
	}
	resolvedID := s.lookupLiveRouteThreadID(thrKey, "", p.Cfg.SessionPoolSize, p.NowMs)
	if resolvedID == "" {
		return false
	}
	return (!p.ClaimFirstTurn || s.isThreadFirstTurnClaimed(resolvedID)) &&
		s.canSatisfyWindowAndHistoryL1(resolvedID, p.WindowNumber, p.HistoryInit)
}

// Resolve mutates AccountPoolState deterministically to assign session and turn slots.
func (s *AccountPoolState) Resolve(p PoolResolveParams) (decision PoolDecision, dirty bool) {
	if s.continuesPrevLineage(p) {
		return s.resolveContinuedPrevLineage(p)
	}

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

	winNum, histInit, wch := s.syncWindowAndHistory(decision.ThreadID, p.WindowNumber, p.HistoryInit)
	decision.MinWindowNumber, decision.LockedHistoryInit = winNum, histInit
	dirty = dirty || wch

	if p.IsPrewarm || strings.EqualFold(p.RequestKind, "prewarm") {
		decision.TurnIDMap = s.snapshotTurnIDMap(p.NowMs)
		return decision, dirty
	}
	if p.Cfg.TurnPoolSize == 0 || p.isTurnPoolExempt() {
		claimed, ch := s.touchDispatchedThread(decision.ThreadID, p.NowMs, !p.isAuxHelper(), p.ClaimFirstTurn)
		decision.ClaimedFirstTurn = claimed
		decision.TurnID, decision.RootTurnID, decision.ParentTurnID = p.TurnID, p.RootTurnID, p.ParentTurnID
		decision.TurnIDMap = s.snapshotTurnIDMap(p.NowMs)
		return decision, dirty || ch
	}

	s.assignTurnTarget(p, pooledParent, allowPassthrough, &decision, &dirty)
	claimed, ch := s.touchDispatchedThread(decision.ThreadID, p.NowMs, !p.isAuxHelper(), p.ClaimFirstTurn)
	decision.ClaimedFirstTurn = claimed
	decision.TurnIDMap = s.snapshotTurnIDMap(p.NowMs)
	return decision, dirty || ch
}

func (s *AccountPoolState) resolveContinuedPrevLineage(p PoolResolveParams) (PoolDecision, bool) {
	d := PoolDecision{
		SessionPooled: p.Cfg.SessionPoolSize > 0,
		TurnPooled:    p.Cfg.TurnPoolSize > 0 && !p.isTurnPoolExempt(),
		SessionReused: true,
		SubagentDepth: s.threadSubagentDepth(p.PrevLineage.ThreadID),
		ThreadID:      p.PrevLineage.ThreadID,
		SessionID:     cmp.Or(p.PrevLineage.SessionID, p.PrevLineage.ThreadID),
		TurnID:        p.PrevLineage.TurnID,
		RootTurnID:    p.PrevLineage.RootTurnID,
		ParentTurnID:  p.PrevLineage.ParentTurnID,
		TurnIDMap:     s.snapshotTurnIDMap(p.NowMs),
	}
	isPre := p.IsPrewarm || strings.EqualFold(p.RequestKind, "prewarm")
	claimed, ch := s.touchDispatchedThread(d.ThreadID, p.NowMs, !isPre, p.ClaimFirstTurn)
	winNum, histInit, wch := s.syncWindowAndHistory(d.ThreadID, p.WindowNumber, p.HistoryInit)
	d.ClaimedFirstTurn, d.MinWindowNumber, d.LockedHistoryInit = claimed, winNum, histInit
	if p.IsPrewarm {
		d.TurnID, d.RootTurnID = "", ""
	}
	return d, ch || wch
}

// BorrowReadOnlyOnContention computes a wire-valid PoolDecision strictly from already-committed
// TurnSlots in authoritative s WITHOUT minting an uncommitted 6th root_turn_id ([P2] F-11).
func (s AccountPoolState) BorrowReadOnlyOnContention(p PoolResolveParams) PoolDecision {
	cp := s.Clone()
	if p.Cfg.TurnPoolSize == 0 || p.isTurnPoolExempt() {
		d, _ := cp.Resolve(p)
		return d
	}
	if turnKey := p.effectiveTurnRouteKey(); turnKey != "" {
		if r, ok := cp.TurnRoutes[turnKey]; ok && p.NowMs < r.ExpiresAtMs && r.RootTurnID != "" && r.TurnID != "" {
			d, _ := cp.Resolve(p)
			return d
		}
	}
	var fill *RootTurnSlot
	for _, sl := range cp.TurnSlots {
		if sl != nil && p.NowMs < sl.ExpiresAtMs && sl.ID != "" {
			fill = sl
			break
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
