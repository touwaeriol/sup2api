package bgtelemetry

import (
	"cmp"
	"strings"
)

// MarkWSConnectRecorded marks codex.websocket.connect as recorded for (accountID, finalTurnID)
// and reports whether it was already recorded on an earlier observation of the same turn step.
func (s *TurnRecordStore) MarkWSConnectRecorded(accountID int64, finalTurnID string, rec *activeTurnRecord, nowMs int64) bool {
	emitCnt, _ := s.ClaimWSConnectEmission(accountID, finalTurnID, rec, false, nowMs)
	return !emitCnt
}

func wsConnectMemoKeys(obs BridgeWireObservation, finalTurnID string, rec *activeTurnRecord) []string {
	cleanTurn := cmp.Or(strings.TrimSpace(finalTurnID), strings.TrimSpace(obs.TurnID), recString(rec, func(r *activeTurnRecord) string { return r.TurnID }))
	wsPending := cmp.Or(strings.TrimSpace(obs.WSPendingKey), recString(rec, func(r *activeTurnRecord) string { return r.WSPendingKey }))
	var keys []string
	if wsPending != "" {
		keys = append(keys, "wsp:"+wsPending)
	}
	if cleanTurn != "" {
		keys = append(keys, cleanTurn)
	}
	if len(keys) == 0 {
		fallbackThr := cmp.Or(
			strings.TrimSpace(obs.ThreadID),
			recString(rec, func(r *activeTurnRecord) string { return r.FinalThreadID }),
			strings.TrimSpace(obs.LogicalThreadID),
			recString(rec, func(r *activeTurnRecord) string { return r.LogicalThreadID }),
		)
		if fallbackThr != "" {
			keys = append(keys, "prewarm:"+fallbackThr)
		}
	}
	return keys
}

func (s *TurnRecordStore) forEachWSConnectRecordLocked(accountID int64, cleanTurn, wsPending, fallbackThr string, fn func(*activeTurnRecord)) {
	if cleanTurn != "" {
		s.forEachTurnRecordLocked(accountID, cleanTurn, fn)
		return
	}
	seen := make(map[*activeTurnRecord]bool, 2)
	for _, r := range s.turns {
		if r == nil || seen[r] || r.AccountID != accountID || r.TurnID != "" {
			continue
		}
		matchPending := wsPending != "" && r.WSPendingKey == wsPending
		matchThr := wsPending == "" && fallbackThr != "" && (r.FinalThreadID == fallbackThr || r.LogicalThreadID == fallbackThr)
		if matchPending || matchThr {
			seen[r] = true
			fn(r)
		}
	}
}

// ClaimWSConnectEmission claims one-time emission of codex.websocket.connect and its
// duration histogram across paired headers(ws, 426) + turn_done(ws, 426, connect_ms) observations.
func (s *TurnRecordStore) ClaimWSConnectEmission(
	accountID int64, finalTurnID string, rec *activeTurnRecord, hasDuration bool, nowMs int64,
) (emitCounter, emitDuration bool) {
	return s.ClaimWSConnectEmissionForObs(accountID, BridgeWireObservation{TurnID: finalTurnID}, finalTurnID, rec, hasDuration, nowMs)
}

// ClaimWSConnectEmissionForObs claims one-time emission of codex.websocket.connect and its
// duration histogram across paired headers(ws) + turn_done(ws, connect_ms) observations,
// correlating turnless prewarm handshakes via ws_pending_key / thread_id.
func (s *TurnRecordStore) ClaimWSConnectEmissionForObs(
	accountID int64, obs BridgeWireObservation, finalTurnID string, rec *activeTurnRecord, hasDuration bool, nowMs int64,
) (emitCounter, emitDuration bool) {
	keys := wsConnectMemoKeys(obs, finalTurnID, rec)
	if s == nil || accountID <= 0 || len(keys) == 0 {
		return true, hasDuration
	}
	cleanTurn := cmp.Or(strings.TrimSpace(finalTurnID), strings.TrimSpace(obs.TurnID), recString(rec, func(r *activeTurnRecord) string { return r.TurnID }))
	wsPending := cmp.Or(strings.TrimSpace(obs.WSPendingKey), recString(rec, func(r *activeTurnRecord) string { return r.WSPendingKey }))
	fallbackThr := cmp.Or(strings.TrimSpace(obs.ThreadID), recString(rec, func(r *activeTurnRecord) string { return r.FinalThreadID }), strings.TrimSpace(obs.LogicalThreadID))

	s.mu.Lock()
	defer s.mu.Unlock()
	alreadyCnt, alreadyDur := false, false
	for _, k := range keys {
		if m := s.memos[turnMemoKey(accountID, k)]; m != nil {
			alreadyCnt = alreadyCnt || m.wsConnectRecorded
			alreadyDur = alreadyDur || m.wsConnectDurRecorded
		}
	}
	s.forEachWSConnectRecordLocked(accountID, cleanTurn, wsPending, fallbackThr, func(r *activeTurnRecord) {
		alreadyCnt = alreadyCnt || r.wsConnectRecorded
		alreadyDur = alreadyDur || r.wsConnectDurRecorded
		r.wsConnectRecorded = true
		r.wsConnectDurRecorded = r.wsConnectDurRecorded || hasDuration
	})
	for _, k := range keys {
		s.upsertMemoLocked(accountID, k, nowMs, func(m *turnWireMemo) {
			m.wsConnectRecorded = true
			m.wsConnectDurRecorded = m.wsConnectDurRecorded || hasDuration
		})
	}
	return !alreadyCnt, hasDuration && !alreadyDur
}

// HasWSConnectRecorded reports whether codex.websocket.connect was already emitted for obs.
func (s *TurnRecordStore) HasWSConnectRecorded(accountID int64, obs BridgeWireObservation, finalTurnID string, rec *activeTurnRecord) bool {
	if rec != nil && rec.wsConnectRecorded {
		return true
	}
	keys := wsConnectMemoKeys(obs, finalTurnID, rec)
	if s == nil || accountID <= 0 || len(keys) == 0 {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, k := range keys {
		if m := s.memos[turnMemoKey(accountID, k)]; m != nil && m.wsConnectRecorded {
			return true
		}
	}
	return false
}

// ConsumePrewarmRecord removes an unconsumed prewarm or turnless activeTurnRecord after a WS 426 handshake rejection.
func (s *TurnRecordStore) ConsumePrewarmRecord(accountID int64, metaThreadID, finalThreadID string, snap *activeTurnRecord) {
	if s == nil || accountID <= 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, thr := range []string{strings.TrimSpace(metaThreadID), strings.TrimSpace(finalThreadID)} {
		if thr == "" {
			continue
		}
		cur := s.turns[turnRecordKey(accountID, thr, "")]
		if cur == nil {
			continue
		}
		if cur.IsPrewarm || cur.TurnID == "" || (snap != nil && snap.IsPrewarm && cur.TurnID == snap.TurnID && cur.CreatedAtMs == snap.CreatedAtMs) {
			prev := cur.prev
			cur.prev = nil
			replaceOrDeleteTurnTargetLocked(s.turns, cur, prev)
			cur.zeroAll()
		}
	}
}
