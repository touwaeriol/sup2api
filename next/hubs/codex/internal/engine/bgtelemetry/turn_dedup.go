package bgtelemetry

import (
	"cmp"
	"strconv"
	"strings"
	"sync/atomic"
)

type settledTurnEntry struct {
	settledAtMs  int64
	wsDisconnect bool
	canceled     *atomic.Bool
}

func settledTurnKey(accountID int64, threadID, turnID string) string {
	return strconv.FormatInt(accountID, 10) + "|" +
		strings.ToLower(strings.TrimSpace(threadID)) + "|" +
		strings.ToLower(strings.TrimSpace(turnID))
}

func (s *TurnRecordStore) sweepSettledLocked(cutoffMs int64) {
	for k, ent := range s.settled {
		if ent.settledAtMs < cutoffMs {
			delete(s.settled, k)
		}
	}
	if len(s.settled) > MaxActiveTurnRecords {
		clear(s.settled)
	}
}

// OnTurnAttemptDispatched checks whether a newly dispatched attempt is a retry of a queued
// WS-disconnect turn with the same (accountID, threadID, turnID); if the queued failed event
// has not fired yet, it cancels that failed emission and returns retryBump=1.
func (s *TurnRecordStore) OnTurnAttemptDispatched(accountID int64, finalThreadID, turnID string, nowMs int64) uint32 {
	if s == nil || accountID <= 0 || strings.TrimSpace(turnID) == "" {
		return 0
	}
	k := settledTurnKey(accountID, finalThreadID, turnID)
	s.mu.Lock()
	defer s.mu.Unlock()
	ent, ok := s.settled[k]
	if !ok || !ent.wsDisconnect || ent.canceled == nil {
		return 0
	}
	if ent.canceled.CompareAndSwap(false, true) {
		delete(s.settled, k)
		return 1
	}
	return 0
}

// HasOtherActiveAttempt reports whether another activeTurnRecord is already in flight for turnID.
func (s *TurnRecordStore) HasOtherActiveAttempt(accountID int64, metaThreadID, finalThreadID, turnID string) bool {
	cleanTurn := strings.TrimSpace(turnID)
	if s == nil || accountID <= 0 || cleanTurn == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, thr := range []string{strings.TrimSpace(metaThreadID), strings.TrimSpace(finalThreadID)} {
		if thr != "" && s.turns[turnRecordKey(accountID, thr, cleanTurn)] != nil {
			return true
		}
	}
	return false
}

func (s *TurnRecordStore) forEachTurnRecordLocked(accountID int64, cleanTurn string, fn func(*activeTurnRecord)) {
	seen := make(map[*activeTurnRecord]bool, 4)
	for _, r := range s.turns {
		if r != nil && !seen[r] && r.AccountID == accountID && strings.EqualFold(r.TurnID, cleanTurn) {
			seen[r] = true
			fn(r)
		}
	}
}

// AddSamplingRetry increments SamplingRetryCount on any live record and wire memo for finalTurnID.
func (s *TurnRecordStore) AddSamplingRetry(accountID int64, finalTurnID string, delta uint32, nowMs int64) {
	cleanTurn := strings.TrimSpace(finalTurnID)
	if s == nil || accountID <= 0 || cleanTurn == "" || delta == 0 {
		return
	}
	s.mu.Lock()
	s.forEachTurnRecordLocked(accountID, cleanTurn, func(r *activeTurnRecord) {
		r.SamplingRetryCount += delta
	})
	s.upsertMemoLocked(accountID, cleanTurn, nowMs, func(m *turnWireMemo) {
		m.SamplingRetryCount += delta
	})
	s.mu.Unlock()
}

// ClaimTerminalTurnEmission deduplicates terminal codex_turn_event emissions per (accountID, threadID, turnID)
// so a mid-stream WS disconnect + reconnect retry never emits dual failed + completed terminal events.
func (s *TurnRecordStore) ClaimTerminalTurnEmission(
	accountID int64, finalThreadID, turnID string, wsDisconnect bool, nowMs int64,
) (*atomic.Bool, bool) {
	cleanTurn := strings.TrimSpace(turnID)
	if s == nil || accountID <= 0 || cleanTurn == "" {
		return nil, true
	}
	k := settledTurnKey(accountID, finalThreadID, cleanTurn)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.settled == nil {
		s.settled = make(map[string]settledTurnEntry)
	}
	if len(s.settled) >= MaxActiveTurnRecords/2 {
		s.sweepSettledLocked(nowMs - MaxPendingTurnIdleMs)
	}
	if _, exists := s.settled[k]; exists {
		return nil, false
	}
	var cancelFlag *atomic.Bool
	if wsDisconnect {
		cancelFlag = &atomic.Bool{}
	}
	s.settled[k] = settledTurnEntry{
		settledAtMs:  nowMs,
		wsDisconnect: wsDisconnect,
		canceled:     cancelFlag,
	}
	return cancelFlag, true
}

// MarkWSConnectRecorded marks codex.websocket.connect as recorded for (accountID, finalTurnID)
// and reports whether it was already recorded on an earlier observation of the same turn step.
func (s *TurnRecordStore) MarkWSConnectRecorded(accountID int64, finalTurnID string, rec *activeTurnRecord, nowMs int64) bool {
	emitCnt, _ := s.ClaimWSConnectEmission(accountID, finalTurnID, rec, false, nowMs)
	return !emitCnt
}

// ClaimWSConnectEmission claims one-time emission of codex.websocket.connect and its
// duration histogram across paired headers(ws, 426) + turn_done(ws, 426, connect_ms) observations.
func (s *TurnRecordStore) ClaimWSConnectEmission(
	accountID int64, finalTurnID string, rec *activeTurnRecord, hasDuration bool, nowMs int64,
) (emitCounter, emitDuration bool) {
	cleanTurn := cmp.Or(strings.TrimSpace(finalTurnID), recString(rec, func(r *activeTurnRecord) string { return r.TurnID }))
	if s == nil || accountID <= 0 || cleanTurn == "" {
		return true, hasDuration
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	alreadyCnt, alreadyDur := false, false
	if mk := turnMemoKey(accountID, cleanTurn); s.memos[mk] != nil {
		alreadyCnt = s.memos[mk].wsConnectRecorded
		alreadyDur = s.memos[mk].wsConnectDurRecorded
	}
	s.forEachTurnRecordLocked(accountID, cleanTurn, func(r *activeTurnRecord) {
		alreadyCnt = alreadyCnt || r.wsConnectRecorded
		alreadyDur = alreadyDur || r.wsConnectDurRecorded
		r.wsConnectRecorded = true
		r.wsConnectDurRecorded = r.wsConnectDurRecorded || hasDuration
	})
	s.upsertMemoLocked(accountID, cleanTurn, nowMs, func(m *turnWireMemo) {
		m.wsConnectRecorded = true
		m.wsConnectDurRecorded = m.wsConnectDurRecorded || hasDuration
	})
	return !alreadyCnt, hasDuration && !alreadyDur
}

// TryClaimWSContinuation claims one-time emission of codex.websocket.continuation once a WS
// turn observation confirms the WebSocket connection is active.
func (s *TurnRecordStore) TryClaimWSContinuation(
	accountID int64, finalTurnID string, rec *activeTurnRecord, nowMs int64,
) (hasPrev, afterPrewarm, shouldEmit bool) {
	cleanTurn := cmp.Or(strings.TrimSpace(finalTurnID), recString(rec, func(r *activeTurnRecord) string { return r.TurnID }))
	if rec != nil {
		hasPrev = rec.wsHasPrevResp
		afterPrewarm = rec.wsAfterPrewarm
	}
	if s == nil || accountID <= 0 || cleanTurn == "" {
		return hasPrev, afterPrewarm, rec != nil && !rec.AuxHelper
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	already := false
	if mk := turnMemoKey(accountID, cleanTurn); s.memos[mk] != nil {
		if s.memos[mk].wsContRecorded {
			already = true
		}
		hasPrev = hasPrev || s.memos[mk].wsHasPrevResp
		afterPrewarm = afterPrewarm || s.memos[mk].wsAfterPrewarm
	}
	s.forEachTurnRecordLocked(accountID, cleanTurn, func(r *activeTurnRecord) {
		already = already || r.wsContRecorded
		hasPrev = hasPrev || r.wsHasPrevResp
		afterPrewarm = afterPrewarm || r.wsAfterPrewarm
		r.wsContRecorded = true
	})
	s.upsertMemoLocked(accountID, cleanTurn, nowMs, func(m *turnWireMemo) {
		m.wsContRecorded = true
	})
	if already {
		return hasPrev, afterPrewarm, false
	}
	return hasPrev, afterPrewarm, true
}

// ConsumePreStrippedReasoning returns and zeroes any Go-side pre-stripped reasoning item count for turnID.
func (s *TurnRecordStore) ConsumePreStrippedReasoning(accountID int64, finalTurnID string, rec *activeTurnRecord) int {
	cleanTurn := cmp.Or(strings.TrimSpace(finalTurnID), recString(rec, func(r *activeTurnRecord) string { return r.TurnID }))
	if s == nil || accountID <= 0 {
		if rec != nil {
			return rec.preStrippedReasoning
		}
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	count := 0
	if rec != nil && rec.preStrippedReasoning > 0 {
		count = rec.preStrippedReasoning
		rec.preStrippedReasoning = 0
	}
	if cleanTurn != "" {
		if mk := turnMemoKey(accountID, cleanTurn); s.memos[mk] != nil {
			count = max(count, s.memos[mk].preStrippedReasoning)
			s.memos[mk].preStrippedReasoning = 0
		}
		for _, r := range s.turns {
			if r != nil && r.AccountID == accountID && strings.EqualFold(r.TurnID, cleanTurn) {
				count = max(count, r.preStrippedReasoning)
				r.preStrippedReasoning = 0
			}
		}
	}
	return count
}

// ActiveAccountIDs returns all distinct account IDs currently referenced in TurnRecordStore.
func (s *TurnRecordStore) ActiveAccountIDs() []int64 {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	seen := make(map[int64]bool, len(s.turns))
	out := make([]int64, 0, len(s.turns))
	for _, r := range s.turns {
		if r != nil && r.AccountID > 0 && !seen[r.AccountID] {
			seen[r.AccountID] = true
			out = append(out, r.AccountID)
		}
	}
	return out
}

// PurgeMismatchedIdentity deletes turn records for accountID bound to an older ChatGPTAccountID.
func (s *TurnRecordStore) PurgeMismatchedIdentity(accountID int64, activeChatGPTAccountID string) {
	activeID := strings.TrimSpace(activeChatGPTAccountID)
	if accountID <= 0 || activeID == "" {
		return
	}
	s.mu.Lock()
	for k, r := range s.turns {
		if r == nil || r.AccountID != accountID {
			continue
		}
		recID := strings.TrimSpace(r.Auth.ChatGPTAccountID)
		if recID != "" && recID != activeID {
			r.zeroAll()
			delete(s.turns, k)
		}
	}
	s.mu.Unlock()
}

// DisableTelemetry clears TelemetryEnabled and zeroes Auth on all active turn records.
func (s *TurnRecordStore) DisableTelemetry() {
	s.mu.Lock()
	for _, r := range s.turns {
		s.disableChainLocked(r)
	}
	s.mu.Unlock()
}

func (s *TurnRecordStore) disableChainLocked(r *activeTurnRecord) {
	for cur := r; cur != nil; cur = cur.prev {
		cur.TelemetryEnabled = false
		cur.Auth.zero()
	}
}

// ClearAndZeroAll zeroes all stored secrets and empties the turn record map on shutdown.
func (s *TurnRecordStore) ClearAndZeroAll() {
	s.mu.Lock()
	for _, r := range s.turns {
		r.zeroAll()
	}
	clear(s.turns)
	clear(s.memos)
	clear(s.settled)
	s.mu.Unlock()
}
