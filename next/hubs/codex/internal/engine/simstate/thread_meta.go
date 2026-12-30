package simstate

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/kvstore"
)

const (
	MaxPendingToolsStored  = 32
	maxTurnEpochsPerThread = 64
)

// UsageObservation captures token usage reported at turn completion.
type UsageObservation struct {
	InputTokens           int64 `json:"input_tokens"`
	CachedInputTokens     int64 `json:"cached_input_tokens"`
	CacheWriteInputTokens int64 `json:"cache_write_input_tokens"`
	OutputTokens          int64 `json:"output_tokens"`
	ReasoningOutputTokens int64 `json:"reasoning_output_tokens"`
	TotalTokens           int64 `json:"total_tokens"`
}

// ToolsObservation captures tool invocation counts and safe boolean flags from a turn.
type ToolsObservation struct {
	Total                     int  `json:"total"`
	ShellCommand              int  `json:"shell_command"`
	FileChange                int  `json:"file_change"`
	MCPTool                   int  `json:"mcp_tool"`
	DynamicTool               int  `json:"dynamic_tool"`
	SubagentTool              int  `json:"subagent_tool"`
	WebSearch                 int  `json:"web_search"`
	ImageGeneration           int  `json:"image_generation"`
	WebSearchQueryPresent     bool `json:"web_search_query_present"`
	ImageRevisedPromptPresent bool `json:"image_revised_prompt_present"`
}

// ObservedToolOutput aliases the shared single-pass client tool output record.
type ObservedToolOutput = codexprim.ObservedToolOutput

// ObservedWebSearchCall describes one web_search_call output item observed on the upstream stream.
type ObservedWebSearchCall struct {
	ID                    string  `json:"id"`
	Action                *string `json:"action,omitempty"`
	QueryCount            *uint64 `json:"query_count,omitempty"`
	OriginatingResponseID string  `json:"orig_resp_id,omitempty"`
	SubsequentResponseID  string  `json:"sub_resp_id,omitempty"`
}

// ObservedImageGenCall describes one image_generation_call observed on the upstream stream ([P1-3]).
type ObservedImageGenCall struct {
	CallID                string `json:"call_id"`
	Status                string `json:"status,omitempty"`
	RevisedPromptPresent  bool   `json:"revised_prompt_present,omitempty"`
	OriginatingResponseID string `json:"orig_resp_id,omitempty"`
	SubsequentResponseID  string `json:"sub_resp_id,omitempty"`
}

// PendingToolRecord tracks an observed model tool invocation across steps of a user turn.
type PendingToolRecord struct {
	CallID                string  `json:"call_id"`
	ToolName              string  `json:"name"`
	Namespace             string  `json:"namespace,omitempty"`
	Kind                  string  `json:"kind,omitempty"`
	ServerName            string  `json:"server,omitempty"`
	ServerOrigin          string  `json:"server_origin,omitempty"`
	ReceiverThreadCount   *uint32 `json:"receiver_thread_count,omitempty"`
	TargetAgent           *string `json:"target_agent,omitempty"`
	OriginatingResponseID string  `json:"orig_resp_id,omitempty"`
	SubsequentResponseID  string  `json:"sub_resp_id,omitempty"`
	StartedAtMs           int64   `json:"started_ms"`
	CompletedAtMs         int64   `json:"completed_ms,omitempty"`
	Resolved              bool    `json:"resolved,omitempty"`
	Success               bool    `json:"ok,omitempty"`
	TotalItems            int     `json:"total_items,omitempty"`
	TextItems             int     `json:"text_items,omitempty"`
	ImageItems            int     `json:"image_items,omitempty"`
	AudioItems            int     `json:"audio_items,omitempty"`
}

// PendingTurnMeta holds the immutable and model-configuration identifiers of an active turn.
type PendingTurnMeta struct {
	TurnID            string `json:"turn_id"`
	ThreadID          string `json:"thread_id,omitempty"`
	RootTurnID        string `json:"root_turn_id,omitempty"`
	ParentThreadID    string `json:"parent_thread_id,omitempty"`
	SessionID         string `json:"session_id,omitempty"`
	Model             string `json:"model,omitempty"`
	MultiAgentVersion string `json:"multi_agent_ver,omitempty"`
	ServiceTier       string `json:"service_tier,omitempty"`
	Effort            string `json:"effort,omitempty"`
	Summary           string `json:"summary,omitempty"`
	ThreadSource      string `json:"thread_source,omitempty"`
	RequestKind       string `json:"request_kind,omitempty"`
	Subagent          string `json:"subagent,omitempty"`
	IsSubagent        bool   `json:"is_subagent,omitempty"`
	SubagentDepth     int    `json:"subagent_depth,omitempty"`
	IsFirstTurn       bool   `json:"is_first_turn,omitempty"`
}

// PendingTurnStats accumulates per-step timing, token usage, and tool observations of an active turn.
type PendingTurnStats struct {
	TTFTRecorded              bool                    `json:"ttft_recorded,omitempty"`
	TTFMRecorded              bool                    `json:"ttfm_recorded,omitempty"`
	StartedAtMs               int64                   `json:"started_at_ms"`
	LastStepCompletedMs       int64                   `json:"last_step_completed_ms"`
	FirstTTFTMs               *int64                  `json:"first_ttft_ms,omitempty"`
	SamplingRequestCount      uint32                  `json:"sampling_request_count"`
	SamplingRetryCount        uint32                  `json:"sampling_retry_count,omitempty"`
	NumInputImages            int                     `json:"num_input_images,omitempty"`
	SamplingMs                uint64                  `json:"sampling_ms"`
	CompactionMs              uint64                  `json:"compaction_ms"`
	OverheadMs                uint64                  `json:"overhead_ms"`
	ToolBlockingMs            uint64                  `json:"tool_blocking_ms"`
	HasUsage                  bool                    `json:"has_usage,omitempty"`
	Usage                     UsageObservation        `json:"usage"`
	Tools                     ToolsObservation        `json:"tools"`
	PendingTools              []PendingToolRecord     `json:"pending_tools,omitempty"`
	WebSearchCalls            []ObservedWebSearchCall `json:"web_search_calls,omitempty"`
	ImageGenCalls             []ObservedImageGenCall  `json:"image_gen_calls,omitempty"`
	WebSearchIDs              []string                `json:"web_search_ids,omitempty"`
	ImageGenerationIDs        []string                `json:"image_generation_ids,omitempty"`
	CompactionCompleted       bool                    `json:"compaction_completed,omitempty"`
	LastStepHadReportableWork bool                    `json:"last_step_reportable,omitempty"`
	LastResponseID            string                  `json:"last_response_id,omitempty"`
}

// PendingTurnWireConfig persists first-step wire configuration across multi-step turns
// so superseded or idle-drained turns emit consistent sandbox, approval, and initialization modes.
type PendingTurnWireConfig struct {
	HistoryInit           string `json:"history_init,omitempty"`
	ForkedFromThreadID    string `json:"forked_from_thread_id,omitempty"`
	WorkspaceKind         string `json:"workspace_kind,omitempty"`
	ApprovalPolicy        string `json:"approval_policy,omitempty"`
	SandboxMode           string `json:"sandbox_mode,omitempty"`
	SandboxNetworkAccess  bool   `json:"sandbox_network_access,omitempty"`
	AutoReviewEnabled     *bool  `json:"auto_review_enabled,omitempty"`
	BeforeFirstSamplingMs uint64 `json:"before_first_sampling_ms,omitempty"`
}

// PendingTurnAggregate accumulates multi-step tool-call sampling loops across nodes.
type PendingTurnAggregate struct {
	PendingTurnMeta
	PendingTurnStats
	WireConfig PendingTurnWireConfig `json:"wire_config,omitempty"`
}

// Clone returns a deep copy of PendingTurnAggregate.
func (p PendingTurnAggregate) Clone() PendingTurnAggregate {
	cp := p
	if p.FirstTTFTMs != nil {
		v := *p.FirstTTFTMs
		cp.FirstTTFTMs = &v
	}
	if p.WireConfig.AutoReviewEnabled != nil {
		v := *p.WireConfig.AutoReviewEnabled
		cp.WireConfig.AutoReviewEnabled = &v
	}
	cp.PendingTools = slices.Clone(p.PendingTools)
	cp.WebSearchCalls = slices.Clone(p.WebSearchCalls)
	cp.ImageGenCalls = slices.Clone(p.ImageGenCalls)
	cp.WebSearchIDs = slices.Clone(p.WebSearchIDs)
	cp.ImageGenerationIDs = slices.Clone(p.ImageGenerationIDs)
	return cp
}

// TurnEpoch records the outbound turn_id assigned to one user-turn round of a conversation.
type TurnEpoch struct {
	TurnID       string `json:"t"`
	AnchorDigest string `json:"d,omitempty"`
}

// ThreadMeta is stored at thr:meta:<acct_id>:<logical_thread_id> (TTL 4h).
type ThreadMeta struct {
	Revision             uint64                `json:"rev,omitempty"`
	InitializedSent      bool                  `json:"initialized_sent,omitempty"`
	MaxWindowNumber      int                   `json:"max_window_num,omitempty"`
	HistoryInit          string                `json:"history_init,omitempty"`
	MultiAgentVersion    string                `json:"multi_agent_ver,omitempty"`
	LastResponseID       string                `json:"last_response_id,omitempty"`
	LastStepFailed       bool                  `json:"last_step_failed,omitempty"`
	ActiveTurnAnchor     string                `json:"active_turn_anchor,omitempty"`
	TurnState            string                `json:"turn_state,omitempty"`
	LastFinalThreadID    string                `json:"last_final_thread_id,omitempty"`
	LastSessionID        string                `json:"last_session_id,omitempty"`
	LastTurnID           string                `json:"last_turn_id,omitempty"`
	LastTurnFirstClaimed bool                  `json:"last_turn_first_claimed,omitempty"`
	LastRootTurnID       string                `json:"last_root_turn_id,omitempty"`
	LastParentTurnID     string                `json:"last_parent_turn_id,omitempty"`
	LastIsPrewarm        bool                  `json:"last_is_prewarm,omitempty"`
	LastModel            string                `json:"last_model,omitempty"`
	LastServiceTier      string                `json:"last_service_tier,omitempty"`
	LastEffort           string                `json:"last_effort,omitempty"`
	LastSummary          string                `json:"last_summary,omitempty"`
	LastThreadSource     string                `json:"last_thread_source,omitempty"`
	LastRequestKind      string                `json:"last_request_kind,omitempty"`
	LastSubagent         string                `json:"last_subagent,omitempty"`
	LastIsSubagent       bool                  `json:"last_is_subagent,omitempty"`
	SubagentDepth        int                   `json:"subagent_depth,omitempty"`
	LastParentThread     string                `json:"last_parent_thread,omitempty"`
	TurnCount            int                   `json:"turn_count,omitempty"`
	TurnEpochs           []TurnEpoch           `json:"turn_epochs,omitempty"`
	PendingTurn          *PendingTurnAggregate `json:"pending_turn,omitempty"`
	UpdatedAtMs          int64                 `json:"updated_at_ms"`
}

// ResponseLineage is stored at resp:<acct_id>:<response_id> (TTL 2h).
type ResponseLineage struct {
	LogicalThreadID string `json:"logical_thread_id,omitempty"`
	ThreadID        string `json:"thread_id"`
	SessionID       string `json:"session_id"`
	TurnID          string `json:"turn_id"`
	RootTurnID      string `json:"root_turn_id,omitempty"`
	ParentTurnID    string `json:"parent_turn_id,omitempty"`
	IsPrewarm       bool   `json:"is_prewarm,omitempty"`
	TurnState       string `json:"turn_state,omitempty"`
	CallerScope     string `json:"caller_scope,omitempty"`
}

// NewResponseLineage is the single deduplicated constructor for ResponseLineage ([P2] F-13).
func NewResponseLineage(
	logicalThreadID, threadID, sessionID, turnID, rootTurnID, parentTurnID, turnState string,
	isPrewarm bool,
) ResponseLineage {
	effThr := strings.TrimSpace(threadID)
	return ResponseLineage{
		LogicalThreadID: strings.TrimSpace(logicalThreadID),
		ThreadID:        effThr,
		SessionID:       cmp.Or(strings.TrimSpace(sessionID), effThr),
		TurnID:          strings.TrimSpace(turnID),
		RootTurnID:      strings.TrimSpace(rootTurnID),
		ParentTurnID:    strings.TrimSpace(parentTurnID),
		IsPrewarm:       isPrewarm,
		TurnState:       strings.TrimSpace(turnState),
	}
}

// MultiAgentVersionForModel maps a model slug to its default multi-agent protocol version ("v1" or "v2").
func MultiAgentVersionForModel(model string) string {
	m := codexprim.CanonicalModelSlug(model)
	switch {
	case m == "gpt-5-codex" || m == "gpt-5.1-codex" || m == "gpt-5.1-codex-mini" || m == "codex-1p":
		return "v1"
	case m == "codex-auto-review" || strings.HasPrefix(m, "codex-auto-review-"):
		return "v1"
	case m == "gpt-5.5" || strings.HasPrefix(m, "gpt-5.5-") || m == "gpt-5.6-luna" || strings.HasPrefix(m, "gpt-5.6-luna-"):
		return "v1"
	default:
		return "v2"
	}
}

// IsMultiAgentSpawnSource reports whether subagent/threadSource represents a spawned collab child thread.
func IsMultiAgentSpawnSource(subagent, threadSource string, isSubagent bool) bool {
	switch strings.ToLower(strings.TrimSpace(subagent)) {
	case "collab_spawn", "thread_spawn":
		return true
	case "review", "compact", "guardian", "memory_consolidation":
		return false
	default:
		return isSubagent && strings.EqualFold(strings.TrimSpace(threadSource), "subagent")
	}
}

// UpdateThreadMetaCAS executes a Revision-bumping CAS mutation on thr:meta:<acct>:<logical>.
func (m *Manager) UpdateThreadMetaCAS(
	ctx context.Context,
	accountID int64,
	logicalThreadID string,
	nowMs int64,
	broadcastPayload func(*ThreadMeta) []byte,
	mutate func(meta *ThreadMeta, exists bool) bool,
) (ThreadMeta, bool, error) {
	return m.UpdateThreadMetaCASWithInitial(ctx, accountID, logicalThreadID, nowMs, false, nil, broadcastPayload, mutate)
}

// UpdateThreadMetaCASWithInitial executes UpdateThreadMetaCAS using prefetched bytes when initialKnown is true.
func (m *Manager) UpdateThreadMetaCASWithInitial(
	ctx context.Context,
	accountID int64,
	logicalThreadID string,
	nowMs int64,
	initialKnown bool,
	initialRaw []byte,
	broadcastPayload func(*ThreadMeta) []byte,
	mutate func(meta *ThreadMeta, exists bool) bool,
) (ThreadMeta, bool, error) {
	kMeta := KeyThreadMeta(accountID, logicalThreadID)
	return kvstore.CASUpdateJSON(ctx, m.store, kMeta, TTLThreadMeta, kvstore.CASOptions[ThreadMeta]{
		InitialKnown:     initialKnown,
		InitialRaw:       initialRaw,
		BroadcastEvent:   BroadcastEventThreadStateSync,
		BroadcastAcctID:  accountID,
		BroadcastRev:     func(t *ThreadMeta) uint64 { return t.Revision },
		BroadcastPayload: broadcastPayload,
	}, func(cur *ThreadMeta, exists bool) (bool, error) {
		if !mutate(cur, exists) {
			return false, nil
		}
		cur.Revision++
		cur.UpdatedAtMs = nowMs
		return true, nil
	})
}
