package simstate

import (
	"cmp"
	"context"
	"encoding/json"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

func initBasePreparedMeta(in PrepareInput, out *PrepareOutput, logicalInput, obsReqKind string, isAux bool) PreparedMeta {
	pm := PreparedMeta{
		FinalThreadID:         cmp.Or(out.PoolDecision.ThreadID, logicalInput),
		FinalTurnID:           out.PoolDecision.TurnID,
		EffectiveThreadSource: strings.TrimSpace(in.ThreadSource),
		EffectiveRequestKind:  obsReqKind,
		AuxHelper:             isAux,
		SubagentDepth:         out.PoolDecision.SubagentDepth,
	}
	pm.FinalSessionID = cmp.Or(out.PoolDecision.SessionID, pm.FinalThreadID)
	if !in.IsPrewarm && pm.FinalTurnID == "" {
		pm.FinalTurnID = strings.TrimSpace(in.TurnID)
	}
	pm.LogicalThreadID = cmp.Or(logicalInput, pm.FinalThreadID)
	if out.PoolDecision.CollisionForked && pm.FinalThreadID != "" {
		pm.LogicalThreadID = pm.FinalThreadID
	}
	if out.LookupPrevTurn != nil && out.LookupPrevTurn.LogicalThreadID != "" && logicalInput == "" {
		pm.LogicalThreadID = out.LookupPrevTurn.LogicalThreadID
	}
	if out.PoolDecision.OrphanSubagentDropped {
		pm.EffectiveSubagent = ""
		pm.EffectiveIsSubagent = false
		pm.SubagentDepth = 0
		if strings.EqualFold(pm.EffectiveThreadSource, "subagent") || strings.EqualFold(pm.EffectiveThreadSource, "guardian_review") {
			pm.EffectiveThreadSource = "user"
		}
	} else {
		pm.EffectiveSubagent = cmp.Or(out.PoolDecision.BorrowedSubagent, strings.TrimSpace(in.Subagent))
		pm.EffectiveIsSubagent = in.IsSubagent || pm.EffectiveSubagent != ""
		if pm.EffectiveIsSubagent && pm.SubagentDepth <= 0 {
			pm.SubagentDepth = 1
		}
	}
	if strings.TrimSpace(in.Model) != "" {
		pm.MultiAgentVersion = MultiAgentVersionForModel(in.Model)
	}
	out.MinWindowNumber = out.PoolDecision.MinWindowNumber
	out.LockedHistoryInit = out.PoolDecision.LockedHistoryInit
	return pm
}

func (m *Manager) prepareThreadMeta(
	ctx context.Context,
	in PrepareInput,
	out *PrepareOutput,
	logicalInput, kPrefetchedMeta string,
	prefetchedMeta []byte,
	reqKind, obsReqKind string,
	isAux bool,
	nowMs int64,
) (PreparedMeta, ThreadMeta) {
	pm := initBasePreparedMeta(in, out, logicalInput, obsReqKind, isAux)
	// [P0] F-02 & [P2] F-12: Aux helpers never read, create, overwrite, or clear thr:meta!
	if isAux || in.AccountID <= 0 || pm.LogicalThreadID == "" {
		return pm, ThreadMeta{}
	}

	var initKnown bool
	var initRaw []byte
	kTarget := KeyThreadMeta(in.AccountID, pm.LogicalThreadID)
	if kPrefetchedMeta != "" && kTarget == kPrefetchedMeta {
		initKnown, initRaw = true, prefetchedMeta
	} else if l1Raw, ok := m.store.PeekL1(kTarget); ok && len(l1Raw) > 0 {
		initKnown, initRaw = true, l1Raw
	}

	baseMeta := pm
	baseDec := out.PoolDecision
	var broadcastSnap bool
	var capturedPreMeta ThreadMeta

	_, _, _ = m.UpdateThreadMetaCASWithInitial(ctx, in.AccountID, pm.LogicalThreadID, nowMs, initKnown, initRaw,
		func(cur *ThreadMeta) []byte {
			if !broadcastSnap {
				return nil
			}
			b, err := json.Marshal(cur)
			if err != nil {
				return nil
			}
			return b
		},
		func(meta *ThreadMeta, _ bool) bool {
			pm = baseMeta
			out.PoolDecision = baseDec
			out.TurnHistory = nil
			broadcastSnap = mutatePreparedThreadMeta(in, out, meta, &pm, &capturedPreMeta, reqKind, nowMs)
			return true
		},
	)
	return pm, capturedPreMeta
}

func mutatePreparedThreadMeta(
	in PrepareInput,
	out *PrepareOutput,
	meta *ThreadMeta,
	pm *PreparedMeta,
	preMetaOut *ThreadMeta,
	reqKind string,
	nowMs int64,
) bool {
	broadcastSnap := false
	applyMetaContinuationRestore(in, meta, pm, out)
	if preMetaOut != nil {
		*preMetaOut = *meta
	}

	var effPrev *ResponseLineage
	if out.LookupPrevTurn != nil && !out.LookupPrevTurn.IsPrewarm && out.LookupPrevTurn.TurnID != "" &&
		!in.ThreadOnlyPrev && strings.EqualFold(pm.FinalTurnID, out.LookupPrevTurn.TurnID) {
		effPrev = out.LookupPrevTurn
	}
	newTurnAnchor := meta.ActiveTurnAnchor != "" && in.ActiveTurnAnchor != "" && meta.ActiveTurnAnchor != in.ActiveTurnAnchor
	if newTurnAnchor && !in.IsPrewarm && effPrev == nil && meta.TurnState != "" {
		// Another user turn, even when it arrives as a tool continuation: never replay the previous turn's state.
		meta.TurnState, broadcastSnap = "", true
	}
	out.ReplayTurnState = computeReplayTurnState(in, *meta, effPrev)

	isCont := in.IsToolContinuation || effPrev != nil
	isRetry := !in.IsPrewarm && !isCont && pm.FinalTurnID != "" && strings.EqualFold(meta.LastTurnID, pm.FinalTurnID)
	pm.SameTurn = isCont || isRetry

	newTurnID := meta.LastTurnID != "" && pm.FinalTurnID != "" && !strings.EqualFold(meta.LastTurnID, pm.FinalTurnID)
	if newTurnID && !in.IsPrewarm && !isCont && !isRetry {
		meta.LastResponseID, meta.LastStepFailed = "", false
		if meta.TurnState != "" {
			meta.TurnState, broadcastSnap = "", true
		}
	}
	if syncPreparedPendingTurn(in, meta, pm, nowMs) {
		broadcastSnap = true
	}
	if applyTurnCountAndMultiAgentKind(in, out, meta, pm, isCont, isRetry) {
		broadcastSnap = true
	}
	if syncMetaWindowAndFields(in, out, meta, pm, reqKind, isCont || isRetry) {
		broadcastSnap = true
	}
	return broadcastSnap
}

func syncPreparedPendingTurn(in PrepareInput, meta *ThreadMeta, pm *PreparedMeta, nowMs int64) bool {
	if !in.TelemetryEnabled {
		if meta.PendingTurn == nil {
			return false
		}
		meta.PendingTurn = nil
		return true
	}
	changed := false
	if !in.IsPrewarm && meta.PendingTurn != nil && meta.PendingTurn.TurnID != "" &&
		pm.FinalTurnID != "" && !strings.EqualFold(meta.PendingTurn.TurnID, pm.FinalTurnID) {
		cp := meta.PendingTurn.Clone()
		pm.SupersededPending, meta.PendingTurn, changed = &cp, nil, true
	}
	if len(in.ToolOutputs) > 0 && meta.PendingTurn != nil && ApplyObservedToolOutputs(meta.PendingTurn, in.ToolOutputs, nowMs) {
		changed = true
	}
	return changed
}

func applyMetaContinuationRestore(in PrepareInput, meta *ThreadMeta, pm *PreparedMeta, out *PrepareOutput) {
	if !in.IsPrewarm && in.IsToolContinuation && in.SynthesizedTurnUUID && meta.LastTurnID != "" {
		pm.FinalTurnID = meta.LastTurnID
		out.PoolDecision.TurnID = meta.LastTurnID
		out.PoolDecision.RootTurnID = cmp.Or(meta.LastRootTurnID, meta.LastTurnID)
		// [P0] F-01: Unconditionally restore ParentTurnID (even when "") so self-parent loops are impossible!
		out.PoolDecision.ParentTurnID = meta.LastParentTurnID
		if meta.LastFinalThreadID != "" {
			pm.FinalThreadID = meta.LastFinalThreadID
			pm.FinalSessionID = cmp.Or(meta.LastSessionID, meta.LastFinalThreadID)
			out.PoolDecision.ThreadID = pm.FinalThreadID
			out.PoolDecision.SessionID = pm.FinalSessionID
			out.PoolDecision.ParentThreadID = meta.LastParentThread
			if !in.IsSubagent {
				out.PoolDecision.BorrowedSubagent = meta.LastSubagent
				pm.EffectiveSubagent = cmp.Or(out.PoolDecision.BorrowedSubagent, strings.TrimSpace(in.Subagent))
				pm.EffectiveIsSubagent = in.IsSubagent || pm.EffectiveSubagent != ""
			}
		}
	}
	if out.PoolDecision.TurnID != "" && strings.EqualFold(out.PoolDecision.ParentTurnID, out.PoolDecision.TurnID) {
		out.PoolDecision.ParentTurnID = ""
	}
}

func applyTurnCountAndMultiAgentKind(in PrepareInput, out *PrepareOutput, meta *ThreadMeta, pm *PreparedMeta, isCont, isRetry bool) bool {
	isSpawn := IsMultiAgentSpawnSource(pm.EffectiveSubagent, pm.EffectiveThreadSource, pm.EffectiveIsSubagent)
	if isRetry {
		pm.IsFirstTurn = meta.LastTurnFirstClaimed
		if isSpawn {
			if meta.TurnCount <= 1 {
				pm.MultiAgentTurnKind = "initial"
			} else {
				pm.MultiAgentTurnKind = "follow_up"
			}
		}
		return false
	}
	isFirstLogical := meta.TurnCount == 0 && !isCont
	if out.PoolDecision.SessionPooled || out.PoolDecision.ParentThreadID != "" {
		pm.IsFirstTurn = out.PoolDecision.ClaimedFirstTurn && !isCont
	} else {
		pm.IsFirstTurn = isFirstLogical
	}
	if in.IsPrewarm || isCont {
		return false
	}
	meta.TurnCount++
	meta.LastTurnFirstClaimed = pm.IsFirstTurn
	if isSpawn {
		pm.EmitMultiAgentStart = true
		if isFirstLogical {
			pm.MultiAgentTurnKind = "initial"
		} else {
			pm.MultiAgentTurnKind = "follow_up"
		}
	}
	return true
}

func syncMetaWindowAndFields(in PrepareInput, out *PrepareOutput, meta *ThreadMeta, pm *PreparedMeta, reqKind string, isContOrRetry bool) bool {
	prevHist, prevMAV := meta.HistoryInit, meta.MultiAgentVersion
	normInHist := normalizeHistoryInit(in.HistoryInit)
	if in.IsPrewarm {
		normInHist = ""
	}
	effHistoryInit := cmp.Or(out.PoolDecision.LockedHistoryInit, normInHist)
	switchedSlot := meta.LastFinalThreadID != "" && pm.FinalThreadID != "" && !strings.EqualFold(meta.LastFinalThreadID, pm.FinalThreadID)
	if in.HasHistory && !in.IsPrewarm && (effHistoryInit == "" || effHistoryInit == "new") &&
		(out.PoolDecision.SessionSlotNew || switchedSlot || out.CrossAccountFailover) {
		effHistoryInit = "cold_resume"
		if out.CrossAccountFailover {
			effHistoryInit = "supplied_history"
		}
		out.PoolDecision.LockedHistoryInit = effHistoryInit
	}
	if out.PoolDecision.SessionPooled && out.PoolDecision.SessionSlotNew && effHistoryInit == "new" {
		meta.MaxWindowNumber, meta.HistoryInit = 0, "new"
		out.PoolDecision.MinWindowNumber, out.ResetWindowZero = 0, true
	} else if switchedSlot {
		meta.MaxWindowNumber, meta.HistoryInit = max(in.WindowNumber, out.PoolDecision.MinWindowNumber), effHistoryInit
	} else if out.PoolDecision.MinWindowNumber > meta.MaxWindowNumber {
		meta.MaxWindowNumber = max(meta.MaxWindowNumber, in.WindowNumber, out.PoolDecision.MinWindowNumber)
		meta.HistoryInit = cmp.Or(meta.HistoryInit, effHistoryInit)
	} else {
		meta.MaxWindowNumber = max(meta.MaxWindowNumber, in.WindowNumber)
		meta.HistoryInit = cmp.Or(meta.HistoryInit, effHistoryInit)
	}
	out.MinWindowNumber = max(out.PoolDecision.MinWindowNumber, meta.MaxWindowNumber)
	out.LockedHistoryInit = cmp.Or(out.PoolDecision.LockedHistoryInit, meta.HistoryInit)

	if curModel := strings.TrimSpace(in.Model); curModel != "" {
		meta.MultiAgentVersion = MultiAgentVersionForModel(curModel)
	}
	pm.MultiAgentVersion = cmp.Or(meta.MultiAgentVersion, pm.MultiAgentVersion)
	if pm.SubagentDepth > 0 {
		meta.SubagentDepth = pm.SubagentDepth
	} else if meta.SubagentDepth > 0 && pm.EffectiveIsSubagent {
		pm.SubagentDepth = meta.SubagentDepth
	}
	if !in.IsPrewarm && pm.FinalTurnID != "" {
		meta.TurnEpochs, out.TurnHistory = syncTurnEpochs(
			meta.TurnEpochs, in.UserTurnDigests, pm.FinalTurnID,
			strings.TrimSpace(in.PreviousResponseID) != "", isContOrRetry,
		)
	}
	if in.ActiveTurnAnchor != "" {
		meta.ActiveTurnAnchor = in.ActiveTurnAnchor
	}
	meta.LastFinalThreadID, meta.LastSessionID = pm.FinalThreadID, pm.FinalSessionID
	meta.LastTurnID, meta.LastRootTurnID, meta.LastParentTurnID = pm.FinalTurnID, out.PoolDecision.RootTurnID, out.PoolDecision.ParentTurnID
	meta.LastIsPrewarm, meta.LastModel = in.IsPrewarm, strings.TrimSpace(in.Model)
	meta.LastServiceTier = strings.TrimSpace(in.ServiceTier)
	meta.LastEffort, meta.LastSummary = strings.TrimSpace(in.ReasoningEffort), strings.TrimSpace(in.ReasoningSummary)
	meta.LastThreadSource, meta.LastRequestKind = pm.EffectiveThreadSource, reqKind
	meta.LastSubagent, meta.LastIsSubagent = pm.EffectiveSubagent, pm.EffectiveIsSubagent
	meta.LastParentThread = out.PoolDecision.ParentThreadID
	return meta.HistoryInit != prevHist || meta.MultiAgentVersion != prevMAV
}

// PersistResponseLineage writes resp:<acct>:<resp_id> and broadcasts it across nodes.
func (m *Manager) PersistResponseLineage(ctx context.Context, accountID int64, responseID string, lin ResponseLineage) {
	rid := strings.TrimSpace(responseID)
	if accountID <= 0 || rid == "" || strings.TrimSpace(lin.ThreadID) == "" {
		return
	}
	if b, err := json.Marshal(lin); err == nil {
		kLin := KeyResponseLineage(accountID, rid)
		_ = m.store.WriteNow(ctx, pluginsdk.KVItem{Key: kLin, Value: b, TTL: TTLResponseLineage})
		m.store.PublishState(ctx, BroadcastEventThreadStateSync, accountID, kLin, b, TTLResponseLineage, 0)
	}
}

// PersistResponseLineageL1Fast primes L1 synchronously with ResponseLineage for 0ms local continuations.
func (m *Manager) PersistResponseLineageL1Fast(accountID int64, responseID string, lin ResponseLineage) {
	rid := strings.TrimSpace(responseID)
	if accountID <= 0 || rid == "" || strings.TrimSpace(lin.ThreadID) == "" {
		return
	}
	if b, err := json.Marshal(lin); err == nil {
		m.store.PutL1(KeyResponseLineage(accountID, rid), b, TTLResponseLineage)
	}
}

// SyncThreadMetaTurnStateL1Fast updates an already-cached L1 ThreadMeta with turnState/responseID
// without inventing a partial L1 entry on cache miss and without advancing Revision.
func (m *Manager) SyncThreadMetaTurnStateL1Fast(accountID int64, logicalThreadID, turnState, responseID string, failed bool, nowMs int64) {
	if accountID <= 0 || strings.TrimSpace(logicalThreadID) == "" {
		return
	}
	kMeta := KeyThreadMeta(accountID, logicalThreadID)
	raw, ok := m.store.PeekL1(kMeta)
	if !ok || len(raw) == 0 {
		return
	}
	var meta ThreadMeta
	if json.Unmarshal(raw, &meta) != nil {
		return
	}
	if !ApplyObsFieldsToMeta(&meta, turnState, responseID, failed, false) {
		return
	}
	meta.UpdatedAtMs = nowMs
	if b, err := json.Marshal(meta); err == nil {
		m.store.PutL1(kMeta, b, TTLThreadMeta)
	}
}

// ApplyObsFieldsToMeta updates TurnState, LastResponseID, LastStepFailed, and rollback flags on meta.
func ApplyObsFieldsToMeta(meta *ThreadMeta, turnState, responseID string, failed, rollbackFirst bool) bool {
	changed := false
	if rollbackFirst && meta.LastTurnFirstClaimed {
		meta.LastTurnFirstClaimed = false
		if meta.TurnCount > 0 {
			meta.TurnCount--
		}
		changed = true
	}
	if failed {
		if meta.TurnState != "" || !meta.LastStepFailed {
			meta.TurnState, meta.LastStepFailed, changed = "", true, true
		}
		return changed
	}
	if ts := strings.TrimSpace(turnState); ts != "" && (meta.TurnState != ts || meta.LastStepFailed) {
		meta.TurnState, meta.LastStepFailed, changed = ts, false, true
	}
	if rid := strings.TrimSpace(responseID); rid != "" && (meta.LastResponseID != rid || meta.LastStepFailed) {
		meta.LastResponseID, meta.LastStepFailed, changed = rid, false, true
	}
	return changed
}
