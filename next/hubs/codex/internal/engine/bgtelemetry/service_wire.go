package bgtelemetry

import (
	"cmp"
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
)

// SyncActiveTurnWireInput carries post-rewrite request and tool configuration for an active turn.
type SyncActiveTurnWireInput struct {
	AccountID            int64
	LogicalThreadID      string
	FinalThreadID        string
	FinalTurnID          string
	Model                string
	ServiceTier          string
	Effort               string
	Summary              string
	RequestKind          string
	AuxHelper            bool
	IncrementalTools     bool
	NumInputImages       int
	WorkspaceKind        string
	ApprovalPolicy       string
	SandboxMode          string
	SandboxNetworkAccess bool
	AutoReviewEnabled    *bool
	FeatureFlags         map[string]bool
	HistoryInit          string
	ForkedFromThreadID   string
	ToolExposures        map[string]int
	RegisteredTools      []ObservedToolCall
}

// SyncActiveTurnWire updates post-rewrite turn metadata, sandbox/approval/history wire facts,
// and optionally emits codex.tools.registered histograms once per sampling step (official tools only).
func (s *Service) SyncActiveTurnWire(in SyncActiveTurnWireInput) {
	if s == nil || s.shuttingDown.Load() {
		return
	}
	cleanFinalThr := strings.TrimSpace(in.FinalThreadID)
	cleanFinalTurn := strings.TrimSpace(in.FinalTurnID)
	isAux := in.AuxHelper || simstate.IsAuxHelper(in.RequestKind, "", false, false) || isTestRequestKind(in.RequestKind)
	metaThreadID := cmp.Or(strings.TrimSpace(in.LogicalThreadID), cleanFinalThr)
	if isAux && cleanFinalThr != "" {
		metaThreadID = cleanFinalThr
	}
	if in.AccountID <= 0 || metaThreadID == "" {
		return
	}
	in.AuxHelper = isAux
	p, model, sessSrc, synthForeign, recordTools := s.turns.SyncWireFields(in, metaThreadID, cleanFinalThr, cleanFinalTurn)
	if recordTools && (len(in.ToolExposures) > 0 || len(in.RegisteredTools) > 0) && codexprim.Supports0180WireFeatures(p.AppVersion) {
		sanitizedExposures := SanitizeOfficialToolExposures(in.ToolExposures, in.RegisteredTools, synthForeign)
		now := s.store.Now()
		s.shards.Record(in.AccountID, now, func(sh *OtelMinuteShard) {
			sh.RecordToolsRegistered(p, map[string]string{
				"model":             cmp.Or(model, "gpt-5"),
				"session_source":    cmp.Or(sessSrc, "cli"),
				"incremental_tools": strconv.FormatBool(in.IncrementalTools),
			}, sanitizedExposures, now.UnixNano())
		})
	}
	if isAux {
		return
	}
	kMeta := simstate.KeyThreadMeta(in.AccountID, metaThreadID)
	raw, ok := s.store.PeekL1(kMeta)
	if !ok || len(raw) == 0 {
		return
	}
	var meta simstate.ThreadMeta
	if json.Unmarshal(raw, &meta) != nil {
		return
	}
	changed := false
	if m := strings.TrimSpace(in.Model); m != "" {
		if meta.LastModel != m {
			meta.LastModel, changed = m, true
		}
		if nextVer := simstate.MultiAgentVersionForModel(m); meta.MultiAgentVersion != nextVer {
			meta.MultiAgentVersion, changed = nextVer, true
		}
	}
	if st := strings.TrimSpace(in.ServiceTier); st != "" && meta.LastServiceTier != st {
		meta.LastServiceTier, changed = st, true
	}
	if ef := strings.TrimSpace(in.Effort); meta.LastEffort != ef {
		meta.LastEffort, changed = ef, true
	}
	if sm := strings.TrimSpace(in.Summary); meta.LastSummary != sm {
		meta.LastSummary, changed = sm, true
	}
	if rk := strings.TrimSpace(in.RequestKind); rk != "" && meta.LastRequestKind != rk {
		meta.LastRequestKind, changed = rk, true
	}
	if hi := strings.TrimSpace(in.HistoryInit); hi != "" && meta.HistoryInit != hi {
		meta.HistoryInit, changed = hi, true
	}
	if meta.PendingTurn != nil && in.NumInputImages > meta.PendingTurn.NumInputImages {
		meta.PendingTurn.NumInputImages, changed = in.NumInputImages, true
	}
	if changed {
		if b, err := json.Marshal(meta); err == nil {
			s.store.PutL1(kMeta, b, simstate.TTLThreadMeta)
		}
	}
}

// RecordToolsRegistered records codex.tools.registered (+ .v2) histograms across all 6 ToolExposure buckets.
func (s *Service) RecordToolsRegistered(accountID int64, auth TurnAuthInput, model, sessionSource string, incrementalTools bool, exposures map[string]int) {
	if s == nil || accountID <= 0 || len(exposures) == 0 || s.shuttingDown.Load() {
		return
	}
	p := resolveTelemetryPersona(auth.UserAgent, auth.Originator, s.officialVersion, auth.PinUserAgentVersion)
	if !codexprim.Supports0180WireFeatures(p.AppVersion) {
		return
	}
	effModel, effSrc := strings.TrimSpace(model), strings.TrimSpace(sessionSource)
	if effModel == "" || effSrc == "" {
		recModel, recSrc := s.turns.LatestSessionContext(accountID, p)
		effModel = cmp.Or(effModel, recModel, "gpt-5")
		effSrc = cmp.Or(effSrc, recSrc, persona.ResolveOTLPSessionSource(p, "user", "", "", false))
	}
	sanitizedExposures := SanitizeOfficialToolExposures(exposures, nil, false)
	now := s.store.Now()
	s.shards.Record(accountID, now, func(sh *OtelMinuteShard) {
		sh.RecordToolsRegistered(p, map[string]string{
			"model":             effModel,
			"session_source":    effSrc,
			"incremental_tools": strconv.FormatBool(incrementalTools),
		}, sanitizedExposures, now.UnixNano())
	})
}

// LatestSessionChatModel returns the latest active chat session model observed for accountID, or "".
func (s *Service) LatestSessionChatModel(accountID int64, userAgent, originator string, pinVersion bool) string {
	if s == nil || accountID <= 0 {
		return ""
	}
	p := resolveTelemetryPersona(userAgent, originator, s.officialVersion, pinVersion)
	recModel, _ := s.turns.LatestSessionContext(accountID, p)
	return strings.TrimSpace(recModel)
}

// RecordImageGenEditCall records `codex.image_gen.edit.call` tagged with `reference_source`.
func (s *Service) RecordImageGenEditCall(accountID int64, auth TurnAuthInput, referenceSource string) {
	ref := strings.TrimSpace(referenceSource)
	if s == nil || accountID <= 0 || ref == "" || s.shuttingDown.Load() {
		return
	}
	p := resolveTelemetryPersona(auth.UserAgent, auth.Originator, s.officialVersion, auth.PinUserAgentVersion)
	effModel, effSrc := s.turns.LatestSessionContext(accountID, p)
	effModel = cmp.Or(effModel, "gpt-5")
	effSrc = cmp.Or(effSrc, persona.ResolveOTLPSessionSource(p, "user", "", "", false))
	now := s.store.Now()
	s.shards.Record(accountID, now, func(sh *OtelMinuteShard) {
		sh.RecordImageGenEditCall(p, effModel, effSrc, ref, now.UnixNano())
	})
}

// DiscardAbortedTurn removes an aborted in-flight activeTurnRecord (restoring any prior linked record) and zeroes its secrets.
func (s *Service) DiscardAbortedTurn(accountID int64, logicalThreadID, finalThreadID, turnID string) {
	if s == nil || s.turns == nil || accountID <= 0 {
		return
	}
	s.turns.DiscardAborted(accountID, logicalThreadID, finalThreadID, turnID)
}

// DiscardRefusedTurn discards an aborted turn whose handshake already succeeded, with the turn state it returned.
func (s *Service) DiscardRefusedTurn(ctx context.Context, accountID int64, logicalThreadID, finalThreadID, turnID string) {
	if s == nil || accountID <= 0 {
		return
	}
	s.DiscardAbortedTurn(accountID, logicalThreadID, finalThreadID, turnID)
	s.stateMgr.ForgetTurnState(ctx, accountID, cmp.Or(logicalThreadID, finalThreadID), turnID)
}

// DiscardAborted removes an aborted turn record (restoring any prior linked record on the same key) and zeroes its secrets.
func (s *TurnRecordStore) DiscardAborted(accountID int64, logicalThreadID, finalThreadID, turnID string) {
	if s == nil || accountID <= 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	primaryThr := cmp.Or(strings.TrimSpace(logicalThreadID), strings.TrimSpace(finalThreadID))
	cleanFinal := strings.TrimSpace(finalThreadID)
	cleanTurn := strings.TrimSpace(turnID)
	var target *activeTurnRecord
	if cleanTurn != "" {
		for _, thr := range []string{primaryThr, cleanFinal} {
			if thr != "" && s.turns[turnRecordKey(accountID, thr, cleanTurn)] != nil {
				target = s.turns[turnRecordKey(accountID, thr, cleanTurn)]
				break
			}
		}
	} else if primaryThr != "" {
		if r := s.turns[turnRecordKey(accountID, primaryThr, "")]; r != nil && r.TurnID == "" {
			target = r
		}
	}
	if target != nil {
		prev := target.prev
		target.prev = nil
		replaceOrDeleteTurnTargetLocked(s.turns, target, prev)
		target.zeroAll()
	}
}

func replaceOrDeleteTurnTargetLocked(turns map[string]*activeTurnRecord, target, prev *activeTurnRecord) {
	for k, cur := range turns {
		if cur != target {
			continue
		}
		if prev != nil {
			turns[k] = prev
		} else {
			delete(turns, k)
		}
	}
}
