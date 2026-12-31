package simstate

import (
	"cmp"
	"context"
	"encoding/json"
	"strings"
)

// ImageLineageMatch holds a main-conversation outbound thread, session, turn,
// root-turn, and chat model matched for a standalone /v1/images/* extension request.
type ImageLineageMatch struct {
	ThreadID   string
	SessionID  string
	TurnID     string
	RootTurnID string
	ChatModel  string
}

// LookupImageLineage performs a read-only lookup against AccountPoolState and ThreadMeta
// to reuse an active same-account main conversation's outbound thread_id and turn_id
// for /v1/images/* requests scoped to callerScope.
func (m *Manager) LookupImageLineage(
	ctx context.Context,
	accountID int64,
	callerScope string,
	candidateThreads []string,
	candidateTurns []string,
	nowMs int64,
) (ImageLineageMatch, bool) {
	if m == nil || accountID <= 0 || (len(candidateThreads) == 0 && len(candidateTurns) == 0) {
		return ImageLineageMatch{}, false
	}
	ps, ok := m.readAccountPoolSnapshot(ctx, accountID)
	if !ok {
		return ImageLineageMatch{}, false
	}
	matchedLogical, threadID, slotTurnID := ps.matchImageCandidateThread(callerScope, candidateThreads, len(ps.SessionSlots), nowMs)
	turnID, rootTurnID, ownerThreadID := ps.matchImageCandidateTurn(callerScope, candidateTurns, nowMs)
	if threadID == "" && ownerThreadID != "" {
		threadID = ownerThreadID
		matchedLogical = ps.findLogicalByFinalThread(ownerThreadID)
	}
	if threadID == "" {
		return ImageLineageMatch{}, false
	}

	var meta ThreadMeta
	if matchedLogical != "" {
		meta, _ = m.readThreadMetaSnapshot(ctx, accountID, matchedLogical)
	}
	sessionID := threadID
	var chatModel string
	if meta.LastFinalThreadID != "" && strings.EqualFold(meta.LastFinalThreadID, threadID) {
		sessionID = cmp.Or(strings.TrimSpace(meta.LastSessionID), threadID)
		chatModel = strings.TrimSpace(meta.LastModel)
		if turnID == "" && meta.LastTurnID != "" && !meta.LastIsPrewarm {
			turnID = meta.LastTurnID
			rootTurnID = cmp.Or(meta.LastRootTurnID, turnID)
		}
	}
	if turnID == "" {
		turnID, rootTurnID = ps.fallbackTurnForOwnerThread(threadID, slotTurnID, nowMs)
	}
	if turnID == "" || UUIDv7TimestampMs(turnID) < UUIDv7TimestampMs(threadID) {
		return ImageLineageMatch{}, false
	}
	return ImageLineageMatch{
		ThreadID:   threadID,
		SessionID:  sessionID,
		TurnID:     turnID,
		RootTurnID: cmp.Or(rootTurnID, turnID),
		ChatModel:  chatModel,
	}, true
}

func (m *Manager) readAccountPoolSnapshot(ctx context.Context, accountID int64) (AccountPoolState, bool) {
	kPool := KeyPool(accountID)
	raw, ok := m.store.PeekL1(kPool)
	if !ok && ctx != nil {
		raw, _ = m.store.GetFresh(ctx, kPool, TTLPool)
	}
	if len(raw) == 0 {
		return AccountPoolState{}, false
	}
	var ps AccountPoolState
	if json.Unmarshal(raw, &ps) != nil {
		return AccountPoolState{}, false
	}
	return ps, true
}

func (m *Manager) readThreadMetaSnapshot(ctx context.Context, accountID int64, logicalThreadID string) (ThreadMeta, bool) {
	kMeta := KeyThreadMeta(accountID, logicalThreadID)
	raw, ok := m.store.PeekL1(kMeta)
	if !ok && ctx != nil {
		raw, _ = m.store.GetFresh(ctx, kMeta, TTLThreadMeta)
	}
	if len(raw) == 0 {
		return ThreadMeta{}, false
	}
	var meta ThreadMeta
	if json.Unmarshal(raw, &meta) != nil {
		return ThreadMeta{}, false
	}
	return meta, true
}

func (s *AccountPoolState) matchImageCandidateThread(callerScope string, candidates []string, poolSize int, nowMs int64) (logical, threadID, activeTurn string) {
	effPool := max(poolSize, 1)
	for _, rawCand := range candidates {
		cand := strings.TrimSpace(rawCand)
		if cand == "" {
			continue
		}
		if s.hasLiveSessionRoute(cand, "", effPool, nowMs) {
			r := s.SessionRoutes[cand]
			return cand, r.ID, s.activeTurnForThread(r.ID)
		}
		for _, sl := range s.SessionSlots {
			if !isLiveSessionSlot(sl, nowMs) {
				continue
			}
			if strings.EqualFold(sl.BoundLogical, cand) || (callerScope == "" && strings.EqualFold(sl.ID, cand)) {
				return cmp.Or(sl.BoundLogical, cand), sl.ID, sl.ActiveTurnID
			}
		}
	}
	return "", "", ""
}

func (s *AccountPoolState) matchImageCandidateTurn(callerScope string, candidates []string, nowMs int64) (turnID, rootTurnID, ownerThread string) {
	for _, rawCand := range candidates {
		cand := strings.ToLower(strings.TrimSpace(rawCand))
		if cand == "" {
			continue
		}
		if m, ok := s.TurnIDMap[scopePoolTurnKey(callerScope, cand)]; ok && nowMs < m.ExpiresAtMs && m.TurnID != "" {
			root := cmp.Or(m.RootTurnID, m.TurnID)
			return m.TurnID, root, s.ownerThreadForTurn(m.TurnID, root, nowMs)
		}
		if r, ok := s.TurnRoutes[scopePoolTurnKey(callerScope, "turn:"+cand)]; ok && nowMs < r.ExpiresAtMs && r.TurnID != "" {
			root := cmp.Or(r.RootTurnID, r.TurnID)
			return r.TurnID, root, s.ownerThreadForRoute(r, nowMs)
		}
	}
	return "", "", ""
}

func (s *AccountPoolState) ownerThreadForRoute(r RootTurnRoute, nowMs int64) string {
	if r.SlotIdx >= 0 && r.SlotIdx < len(s.TurnSlots) {
		if sl := s.TurnSlots[r.SlotIdx]; sl != nil && nowMs < sl.ExpiresAtMs && sl.OwnerSession != "" {
			return sl.OwnerSession
		}
	}
	return s.ownerThreadForTurn(r.TurnID, r.RootTurnID, nowMs)
}

func (s *AccountPoolState) ownerThreadForTurn(turnID, rootTurnID string, nowMs int64) string {
	for _, sl := range s.SessionSlots {
		if isLiveSessionSlot(sl, nowMs) && sl.ActiveTurnID != "" && strings.EqualFold(sl.ActiveTurnID, turnID) {
			return sl.ID
		}
	}
	for _, sl := range s.TurnSlots {
		if sl == nil || nowMs >= sl.ExpiresAtMs || sl.OwnerSession == "" {
			continue
		}
		if strings.EqualFold(sl.ID, rootTurnID) || strings.EqualFold(sl.LastTurnID, turnID) {
			return sl.OwnerSession
		}
	}
	return ""
}

func (s *AccountPoolState) findLogicalByFinalThread(threadID string) string {
	for _, sl := range s.SessionSlots {
		if sl != nil && strings.EqualFold(sl.ID, threadID) && sl.BoundLogical != "" {
			return sl.BoundLogical
		}
	}
	var bestKey string
	var bestSeen int64
	found := false
	for k, r := range s.SessionRoutes {
		if !strings.EqualFold(r.ID, threadID) || strings.HasPrefix(k, "sub_thr:") || strings.HasPrefix(k, "aux_thr:") {
			continue
		}
		if !found || r.SeenAtMs > bestSeen || (r.SeenAtMs == bestSeen && k < bestKey) {
			bestKey, bestSeen, found = k, r.SeenAtMs, true
		}
	}
	return bestKey
}

func (s *AccountPoolState) fallbackTurnForOwnerThread(threadID, slotTurnID string, nowMs int64) (turnID, rootTurnID string) {
	if slotTurnID != "" && UUIDv7TimestampMs(slotTurnID) >= UUIDv7TimestampMs(threadID) {
		return slotTurnID, slotTurnID
	}
	if idx := s.findLatestOwnerTurnSlot(threadID); idx >= 0 {
		sl := s.TurnSlots[idx]
		if nowMs < sl.ExpiresAtMs {
			t := cmp.Or(sl.LastTurnID, sl.ID)
			return t, sl.ID
		}
	}
	return "", ""
}
