package bgtelemetry

import (
	"cmp"
	"context"
	"encoding/json"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
)

// EventGuardianReview is the parent-side guardian review analytics event type in codex-rs/analytics/src/events.rs:692.
const EventGuardianReview = "codex_guardian_review"

// GuardianReviewedAction matches GuardianReviewedAction in codex-rs/analytics/src/events.rs:416-453.
type GuardianReviewedAction struct {
	Type string `json:"type"`
}

// GuardianReviewIdentityParams groups parent & review lineage fields of GuardianReviewEventParams.
type GuardianReviewIdentityParams struct {
	GuardianContextMode     *string                `json:"guardian_context_mode"`
	ThreadID                string                 `json:"thread_id"`
	TurnID                  string                 `json:"turn_id"`
	RootTurnID              *string                `json:"root_turn_id"`
	ReviewID                string                 `json:"review_id"`
	TargetItemID            *string                `json:"target_item_id"`
	ApprovalRequestSource   string                 `json:"approval_request_source"`
	ReviewedAction          GuardianReviewedAction `json:"reviewed_action"`
	ReviewedActionTruncated bool                   `json:"reviewed_action_truncated"`
}

// GuardianReviewOutcomeParams groups decision and risk fields of GuardianReviewEventParams.
type GuardianReviewOutcomeParams struct {
	Decision          string  `json:"decision"`
	TerminalStatus    string  `json:"terminal_status"`
	FailureReason     *string `json:"failure_reason"`
	AttemptCount      int64   `json:"attempt_count"`
	RiskLevel         *string `json:"risk_level"`
	UserAuthorization *string `json:"user_authorization"`
	Outcome           *string `json:"outcome"`
}

// GuardianReviewSessionParams groups child guardian session metadata of GuardianReviewEventParams.
type GuardianReviewSessionParams struct {
	GuardianThreadID                  *string `json:"guardian_thread_id"`
	GuardianSessionKind               *string `json:"guardian_session_kind"`
	GuardianModel                     *string `json:"guardian_model"`
	GuardianReasoningEffort           *string `json:"guardian_reasoning_effort"`
	GuardianDefaultReviewModelID      *string `json:"guardian_default_review_model_id"`
	GuardianCatalogContainsAutoReview *bool   `json:"guardian_catalog_contains_auto_review"`
	GuardianReviewModelOverridden     *bool   `json:"guardian_review_model_overridden"`
	GuardianReviewModelOverride       *string `json:"guardian_review_model_override"`
	GuardianModelProviderID           *string `json:"guardian_model_provider_id"`
	HadPriorReviewContext             *bool   `json:"had_prior_review_context"`
}

// GuardianReviewTimingUsageParams groups latency and token fields of GuardianReviewEventParams.
type GuardianReviewTimingUsageParams struct {
	ReviewTimeoutMs       uint64  `json:"review_timeout_ms"`
	ToolCallCount         *uint64 `json:"tool_call_count"`
	TimeToFirstTokenMs    *uint64 `json:"time_to_first_token_ms"`
	CompletionLatencyMs   *uint64 `json:"completion_latency_ms"`
	StartedAt             uint64  `json:"started_at"`
	CompletedAt           *uint64 `json:"completed_at"`
	InputTokens           *int64  `json:"input_tokens"`
	CachedInputTokens     *int64  `json:"cached_input_tokens"`
	CacheWriteInputTokens *int64  `json:"cache_write_input_tokens"`
	OutputTokens          *int64  `json:"output_tokens"`
	ReasoningOutputTokens *int64  `json:"reasoning_output_tokens"`
	TotalTokens           *int64  `json:"total_tokens"`
}

// GuardianReviewEventPayload matches GuardianReviewEventPayload in codex-rs/analytics/src/events.rs:689-695
// (43 flattened JSON keys matching rust-v0.180.0).
type GuardianReviewEventPayload struct {
	SessionID       string                  `json:"session_id"`
	AppServerClient AppServerClientMetadata `json:"app_server_client"`
	Runtime         RuntimeMetadata         `json:"runtime"`
	GuardianReviewIdentityParams
	GuardianReviewOutcomeParams
	GuardianReviewSessionParams
	GuardianReviewTimingUsageParams
}

func isGuardianSubagentTurn(subagent, threadSource, reqKind string) bool {
	for _, v := range []string{subagent, threadSource, reqKind} {
		s := strings.ToLower(strings.TrimSpace(v))
		if s == "guardian" || s == "guardian_review" {
			return true
		}
	}
	return false
}

// BuildGuardianReviewPayload builds the parent-side codex_guardian_review TrackEventsRequest.
func BuildGuardianReviewPayload(
	p persona.Persona,
	parentThreadID, parentSessionID, parentTurnID, parentRootTurnID string,
	agg *simstate.PendingTurnAggregate,
	obs BridgeWireObservation,
	completedMs int64,
) ([]byte, error) {
	pThr := strings.TrimSpace(parentThreadID)
	pSess := cmp.Or(strings.TrimSpace(parentSessionID), pThr)
	pTurn := cmp.Or(strings.TrimSpace(parentTurnID), strings.TrimSpace(agg.RootTurnID), strings.TrimSpace(agg.TurnID))
	pRoot := cmp.Or(strings.TrimSpace(parentRootTurnID), pTurn)
	rootPtr := optionalTrimmedPtr(pRoot, false)

	startedMs := max(agg.StartedAtMs, 0)
	endMs := max(completedMs, startedMs)
	startedSec := uint64(startedMs / 1000)
	completedSec := max(uint64(endMs/1000), startedSec)
	latencyMs := uint64(endMs - startedMs)

	var ttftPtr *uint64
	if agg.FirstTTFTMs != nil && *agg.FirstTTFTMs >= 0 {
		v := uint64(*agg.FirstTTFTMs)
		ttftPtr = &v
	} else if obs.TTFTMs != nil && *obs.TTFTMs >= 0 {
		v := uint64(*obs.TTFTMs)
		ttftPtr = &v
	}
	toolCnt := uint64(max(agg.Tools.Total, 0))

	decision, termStatus := "approved", "approved"
	var failReasonPtr, riskPtr, outcomePtr *string
	statusStr, _, _, _ := resolveAnalyticsTurnOutcome(obs)
	switch statusStr {
	case "interrupted":
		decision, termStatus = "aborted", "aborted"
		fr := "cancelled"
		failReasonPtr = &fr
	case "failed":
		decision, termStatus = "denied", "failed_closed"
		fr := "session_error"
		failReasonPtr = &fr
	default:
		low, allow := "low", "allow"
		riskPtr, outcomePtr = &low, &allow
	}

	gThrPtr := optionalTrimmedPtr(agg.ThreadID, false)
	sessKind := "trunk_new"
	if !agg.IsFirstTurn {
		sessKind = "trunk_reused"
	}
	defaultModel := "codex-auto-review"
	modelSlug := cmp.Or(strings.TrimSpace(agg.Model), defaultModel)
	overridden := !strings.EqualFold(codexprim.CanonicalModelSlug(modelSlug), defaultModel)
	var overridePtr *string
	if overridden {
		overridePtr = &modelSlug
	}
	catalogAuto := true
	providerID := "openai"
	priorCtx := !agg.IsFirstTurn
	effortPtr := optionalTrimmedPtr(agg.Effort, true)

	var inTok, cachedTok, writeTok, outTok, rsTok, totTok *int64
	if agg.HasUsage {
		u := agg.Usage
		inTok, cachedTok, writeTok = &u.InputTokens, &u.CachedInputTokens, &u.CacheWriteInputTokens
		outTok, rsTok, totTok = &u.OutputTokens, &u.ReasoningOutputTokens, &u.TotalTokens
	} else if obs.Usage != nil {
		u := *obs.Usage
		inTok, cachedTok, writeTok = &u.InputTokens, &u.CachedInputTokens, &u.CacheWriteInputTokens
		outTok, rsTok, totTok = &u.OutputTokens, &u.ReasoningOutputTokens, &u.TotalTokens
	}

	ev := TrackEventEnvelope{
		EventType: EventGuardianReview,
		EventParams: GuardianReviewEventPayload{
			SessionID:       pSess,
			AppServerClient: buildAppServerClientMeta(p, false),
			Runtime:         buildRuntimeMeta(p),
			GuardianReviewIdentityParams: GuardianReviewIdentityParams{
				ThreadID:              pThr,
				TurnID:                pTurn,
				RootTurnID:            rootPtr,
				ReviewID:              cmp.Or(strings.TrimSpace(agg.TurnID), codexprim.NewUUIDv4()),
				ApprovalRequestSource: "main_turn",
				ReviewedAction:        GuardianReviewedAction{Type: "native_tool_call"},
			},
			GuardianReviewOutcomeParams: GuardianReviewOutcomeParams{
				Decision:       decision,
				TerminalStatus: termStatus,
				FailureReason:  failReasonPtr,
				AttemptCount:   1,
				RiskLevel:      riskPtr,
				Outcome:        outcomePtr,
			},
			GuardianReviewSessionParams: GuardianReviewSessionParams{
				GuardianThreadID:                  gThrPtr,
				GuardianSessionKind:               &sessKind,
				GuardianModel:                     &modelSlug,
				GuardianReasoningEffort:           effortPtr,
				GuardianDefaultReviewModelID:      &defaultModel,
				GuardianCatalogContainsAutoReview: &catalogAuto,
				GuardianReviewModelOverridden:     &overridden,
				GuardianReviewModelOverride:       overridePtr,
				GuardianModelProviderID:           &providerID,
				HadPriorReviewContext:             &priorCtx,
			},
			GuardianReviewTimingUsageParams: GuardianReviewTimingUsageParams{
				ReviewTimeoutMs:       0,
				ToolCallCount:         &toolCnt,
				TimeToFirstTokenMs:    ttftPtr,
				CompletionLatencyMs:   &latencyMs,
				StartedAt:             startedSec,
				CompletedAt:           &completedSec,
				InputTokens:           inTok,
				CachedInputTokens:     cachedTok,
				CacheWriteInputTokens: writeTok,
				OutputTokens:          outTok,
				ReasoningOutputTokens: rsTok,
				TotalTokens:           totTok,
			},
		},
	}
	return json.Marshal(TrackEventsRequest{Events: []TrackEventEnvelope{ev}})
}

func (p *IngestPool) lookupKnownParentThreadLineage(
	ctx context.Context, accountID int64, parentThreadID string, rec *activeTurnRecord,
) (parentSessID, parentTurnID, parentRootTurnID string, known bool) {
	pThr := strings.TrimSpace(parentThreadID)
	if accountID <= 0 || pThr == "" {
		return "", "", "", false
	}
	if rec != nil && strings.TrimSpace(rec.ParentTurnID) != "" {
		parentTurnID = strings.TrimSpace(rec.ParentTurnID)
	}
	if rawMeta, ok := p.store.GetFresh(ctx, simstate.KeyThreadMeta(accountID, pThr), simstate.TTLThreadMeta); ok && len(rawMeta) > 0 {
		var pm simstate.ThreadMeta
		if json.Unmarshal(rawMeta, &pm) == nil {
			known = true
			parentSessID = cmp.Or(pm.LastSessionID, pThr)
			parentTurnID = cmp.Or(parentTurnID, pm.LastTurnID)
			parentRootTurnID = cmp.Or(pm.LastRootTurnID, parentTurnID)
			return parentSessID, parentTurnID, parentRootTurnID, true
		}
	}
	if rawInit, ok := p.store.GetFresh(ctx, KeyThreadInit(accountID, pThr), TTLThreadInit); ok && decodeThreadInitState(rawInit).Initialized {
		return pThr, parentTurnID, parentTurnID, true
	}
	if rawPool, ok := p.store.GetFresh(ctx, simstate.KeyPool(accountID), simstate.TTLPool); ok && len(rawPool) > 0 {
		if sess, actTurn, found := findParentSessionInPool(rawPool, pThr); found {
			tID := cmp.Or(parentTurnID, actTurn)
			return sess, tID, tID, true
		}
	}
	return "", "", "", false
}

func findParentSessionInPool(rawPool []byte, parentThr string) (string, string, bool) {
	var ps simstate.AccountPoolState
	if json.Unmarshal(rawPool, &ps) != nil {
		return "", "", false
	}
	for _, sl := range ps.SessionSlots {
		if sl != nil && sl.ID == parentThr {
			return sl.ID, sl.ActiveTurnID, true
		}
	}
	return "", "", false
}
