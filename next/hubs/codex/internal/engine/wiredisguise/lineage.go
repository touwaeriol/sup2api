package wiredisguise

import (
	"cmp"
	"slices"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
)

// TurnSaltingSpec holds account salting, clock, persona, and sandbox derivation parameters.
type TurnSaltingSpec struct {
	Salt                     string
	UserID                   int64
	ApiKeyID                 int64
	NowMs                    int64
	TurnTimestampMs          int64
	StatelessTurnTs          int64
	HasExplicitClientTurn    bool
	HasClientTurnStartMs     bool
	ForceSalted              bool
	TelemetryDisabled        bool
	EncryptedRectifyDisabled bool
	Originator               string
	AppVersion               string
	RawClientThreadID        string
	LogicalThreadID          string
	SessionPrefix            string
	ExplicitPrefixedSession  bool
	Sandbox                  string
	ExplicitSandbox          string
	ClientSamplingReqID      string
	InputItemCount           int
	InputTailDigest          string
	allowHistoricalItemTs    bool
	plannedItemTsMs          int64
	hasWorkspaceCue          bool
	bodySandboxMode          string
}

// TurnLineageSpec holds resolved wire session, thread, turn, window, and continuation IDs.
type TurnLineageSpec struct {
	InstallationID            string
	SessionID                 string
	HeaderSessionID           string
	ThreadID                  string
	TurnID                    string
	SaltedParentThread        string
	SaltedParentTurn          string
	SaltedRootTurn            string
	Subagent                  string
	WindowNumber              int
	MinWindowNumber           int
	WindowID                  string
	ContextWindowID           string
	PromptCacheKey            string
	LockedHistoryInit         string
	TurnIDMap                 map[string]string
	TurnHistory               []string
	ReplayTurnState           string
	WSObsCtx                  string
	ReasoningCacheChecked     bool
	ReasoningIDsByEncHash     map[string]string
	SamplingRequestID         string
	PredecessorResponseIDs    []string
	HasPredecessorResponseIDs bool
	GuardianParentResponseOK  bool
	DropOrphanSubagent        bool
}

// TurnIdentity holds the resolved Codex CLI installation, session, thread, window,
// turn, lineage, sandbox, prompt-cache, and WebSocket replay options for one turn.
type TurnIdentity struct {
	TurnSaltingSpec
	TurnLineageSpec
	SuppressInboundTurnState bool
}

func (ids TurnIdentity) effectiveOriginator() string {
	return cmp.Or(strings.TrimSpace(ids.Originator), persona.DefaultOriginator)
}

func (ids TurnIdentity) effectiveSandbox() string {
	if officialSandboxTags[ids.Sandbox] {
		return ids.Sandbox
	}
	return "seccomp"
}

func (ids TurnIdentity) withAgentDefaults(agent persona.Agent) TurnIdentity {
	if ids.Originator == "" {
		ids.Originator = cmp.Or(agent.Originator, persona.DefaultOriginator)
	}
	if ids.AppVersion == "" {
		effUA := cmp.Or(agent.UserAgent, persona.DefaultUserAgent)
		ids.AppVersion = persona.ResolvePersona(effUA, ids.Originator, persona.OfficialVersion).AppVersion
	}
	if agent.UserAgent != "" && (ids.Sandbox == "" || ids.ExplicitSandbox == "") {
		sb, expSB := SandboxForUserAgent(agent.UserAgent)
		if ids.Sandbox == "" {
			ids.Sandbox = sb
		}
		if ids.ExplicitSandbox == "" {
			ids.ExplicitSandbox = expSB
		}
	}
	return ids
}

// LineageOverride carries session-pool, turn-epoch, window-floor, and WS replay
// overrides computed by simstate/clientsim and applied via ApplyResolvedLineage.
type LineageOverride struct {
	LogicalThreadID           string
	ThreadID                  string
	SessionID                 string
	HeaderSessionID           string
	PromptCacheKey            string
	WindowNumber              int
	MinWindowNumber           int
	ResetWindowZero           bool
	WindowID                  string
	ContextWindowID           string
	TurnID                    string
	RootTurnID                string
	ParentThreadID            string
	ParentTurnID              string
	Subagent                  string
	LockedHistoryInit         string
	TurnIDMap                 map[string]string
	TurnHistory               []string
	ReplayTurnState           string
	WSObsCtx                  string
	ReasoningCacheChecked     bool
	ReasoningIDsByEncHash     map[string]string
	SamplingRequestID         string
	PredecessorResponseIDs    []string
	HasPredecessorResponseIDs bool
	GuardianParentResponseOK  bool
	DropOrphanSubagent        bool
}

// DeriveBaseIdentity derives the deterministic per-account TurnIdentity from
// a single-pass InboundEnvelope without touching KV or locks.
func DeriveBaseIdentity(
	accountID, apiKeyID int64,
	installationID, sandbox string,
	telemetryEnabled bool,
	env InboundEnvelope,
	nowMs int64,
) TurnIdentity {
	return deriveIdentityWithOptions(accountID, apiKeyID, installationID, sandbox, telemetryEnabled, env, nowMs, false, nil)
}

// DeriveIdentityWithOptions derives the per-account TurnIdentity with optional
// cross-account forceSalted isolation and WebSocket continuation restoration.
func DeriveIdentityWithOptions(
	accountID, apiKeyID int64,
	installationID, sandbox string,
	telemetryEnabled bool,
	env InboundEnvelope,
	nowMs int64,
	forceSalted bool,
	restored *LineageOverride,
) TurnIdentity {
	return deriveIdentityWithOptions(accountID, apiKeyID, installationID, sandbox, telemetryEnabled, env, nowMs, forceSalted, restored)
}

func deriveIdentityWithOptions(
	accountID, apiKeyID int64, installationID, sandbox string, telemetryEnabled bool,
	env InboundEnvelope, nowMs int64, forceSalted bool, restored *LineageOverride,
) TurnIdentity {
	salt, baseInstID := AccountFixedSalt(accountID, installationID)
	turnSeed := cmp.Or(env.BodyDigest, "empty")

	saltedParentThread := resolveEntityOrEmpty(salt, env.UserID, apiKeyID, env.RawParentThread, nowMs, forceSalted)
	if saltedParentThread == "" && restored != nil {
		saltedParentThread = strings.TrimSpace(restored.ParentThreadID)
	}
	saltedParentTurn := resolveEntityOrEmpty(salt, env.UserID, apiKeyID, env.RawParentTurn, nowMs, forceSalted)
	if saltedParentTurn == "" && restored != nil {
		saltedParentTurn = strings.TrimSpace(restored.ParentTurnID)
	}
	saltedRootTurn := resolveEntityOrEmpty(salt, env.UserID, apiKeyID, env.RawRootTurn, nowMs, forceSalted)
	if saltedRootTurn == "" && restored != nil {
		saltedRootTurn = strings.TrimSpace(restored.RootTurnID)
	}
	statelessThrTs, statelessCtxTs, statelessTurnTs := statelessTurnTimestamps(salt, "stateless:"+turnSeed, env.TurnStartedMs, nowMs)
	threadID, sessionID, sessPrefix, rawClientThr, sessIsPrefixed := deriveThreadAndSessionIDs(
		salt, apiKeyID, env, turnSeed, saltedParentThread, statelessThrTs, nowMs, forceSalted, restored,
	)
	winNum := extractInitialWindowNumber(env)
	turnID := deriveTurnUUIDv7(salt, apiKeyID, env, turnSeed, threadID, winNum, statelessTurnTs, nowMs, forceSalted, restored)
	if saltedRootTurn == "" && (env.IsMemoryKind || (saltedParentThread == "" && saltedParentTurn == "" && env.Subagent == "")) {
		saltedRootTurn = turnID
	}
	turnTsMs, _ := codexprim.ExtractUUIDv7UnixMs(turnID)
	winNum, winID, ctxWinID := deriveWindowAndContextIDs(
		salt, apiKeyID, env, threadID, statelessCtxTs, turnTsMs, nowMs, forceSalted,
	)
	effSessionPrefix, promptCacheKey, headerSessionID := derivePromptCacheAndHeaderSession(
		salt, apiKeyID, env, sessionID, saltedParentThread, sessPrefix, sessIsPrefixed, nowMs, forceSalted,
	)
	logicalThreadID := threadID
	if restored != nil && strings.TrimSpace(restored.LogicalThreadID) != "" {
		logicalThreadID = strings.TrimSpace(restored.LogicalThreadID)
	}
	var expSandbox string
	if sandboxOSFamily(sandbox) != "" {
		expSandbox = sandbox
	}
	samplingReqID, predIDs, hasPredIDs, guardianOK := deriveInitialSamplingLineage(salt, threadID, turnID, env, forceSalted, restored)

	return TurnIdentity{
		TurnSaltingSpec: TurnSaltingSpec{
			Salt:                    salt,
			UserID:                  env.UserID,
			ApiKeyID:                apiKeyID,
			NowMs:                   nowMs,
			TurnTimestampMs:         turnTsMs,
			StatelessTurnTs:         statelessTurnTs,
			HasExplicitClientTurn:   env.ClientTurn != "" || (restored != nil && strings.TrimSpace(restored.TurnID) != ""),
			HasClientTurnStartMs:    env.TurnStartedMs >= minPlausibleUUIDv7Ms,
			ForceSalted:             forceSalted,
			TelemetryDisabled:       !telemetryEnabled || env.IsProbe,
			RawClientThreadID:       rawClientThr,
			LogicalThreadID:         logicalThreadID,
			SessionPrefix:           effSessionPrefix,
			ExplicitPrefixedSession: sessIsPrefixed,
			Sandbox:                 sandbox,
			ExplicitSandbox:         expSandbox,
			ClientSamplingReqID:     env.ClientSamplingRequestID,
			InputItemCount:          env.InputItemCount,
			InputTailDigest:         env.InputTailDigest,
		},
		TurnLineageSpec: TurnLineageSpec{
			InstallationID:            baseInstID,
			SessionID:                 sessionID,
			HeaderSessionID:           headerSessionID,
			ThreadID:                  threadID,
			TurnID:                    turnID,
			SaltedParentThread:        saltedParentThread,
			SaltedParentTurn:          saltedParentTurn,
			SaltedRootTurn:            saltedRootTurn,
			Subagent:                  env.Subagent,
			WindowNumber:              winNum,
			WindowID:                  winID,
			ContextWindowID:           ctxWinID,
			PromptCacheKey:            promptCacheKey,
			SamplingRequestID:         samplingReqID,
			PredecessorResponseIDs:    predIDs,
			HasPredecessorResponseIDs: hasPredIDs,
			GuardianParentResponseOK:  guardianOK,
		},
	}
}

// ApplyResolvedLineage applies session-pool and lineage overrides onto ids,
// keeping prompt_cache_key, window_id, and context_window_id aligned.
func ApplyResolvedLineage(ids TurnIdentity, ov LineageOverride) TurnIdentity {
	ids.LogicalThreadID = cmp.Or(strings.TrimSpace(ov.LogicalThreadID), ids.LogicalThreadID, ids.ThreadID)
	prevSession, prevHdrSession := ids.SessionID, ids.HeaderSessionID

	threadChanged := false
	if s := strings.TrimSpace(ov.ThreadID); s != "" && s != ids.ThreadID {
		ids.ThreadID = s
		threadChanged = true
	}
	ovSess := strings.TrimSpace(ov.SessionID)
	if ovSess != "" {
		ids.SessionID = ovSess
	}
	if ov.DropOrphanSubagent {
		ids.DropOrphanSubagent = true
		ids.Subagent = ""
		ids.SaltedParentThread = ""
		ids.SaltedParentTurn = ""
		ids.SaltedRootTurn = cmp.Or(strings.TrimSpace(ov.RootTurnID), strings.TrimSpace(ov.TurnID), ids.TurnID)
	} else {
		if s := strings.TrimSpace(ov.Subagent); s != "" {
			ids.Subagent = NormalizeSubagentHeader(s)
		}
		ids.SaltedParentThread = cmp.Or(strings.TrimSpace(ov.ParentThreadID), ids.SaltedParentThread)
		ids.SaltedParentTurn = cmp.Or(strings.TrimSpace(ov.ParentTurnID), ids.SaltedParentTurn)
		ids.SaltedRootTurn = cmp.Or(strings.TrimSpace(ov.RootTurnID), ids.SaltedRootTurn)
	}
	ids.HeaderSessionID = resolveOverrideHeaderSession(ids, strings.TrimSpace(ov.HeaderSessionID), ovSess)

	if s := strings.TrimSpace(ov.PromptCacheKey); s != "" {
		ids.PromptCacheKey = s
	} else if ovSess != "" || ids.SessionID != prevSession || ids.HeaderSessionID != prevHdrSession {
		ids.PromptCacheKey = resolveOverridePromptCacheKey(ids)
	}

	winChanged := applyOverrideWindowNumbers(&ids, ov.WindowNumber, ov.MinWindowNumber, ov.ResetWindowZero)
	if s := strings.TrimSpace(ov.TurnID); s != "" {
		ids.TurnID = s
		if ts, ok := codexprim.ExtractUUIDv7UnixMs(s); ok {
			ids.TurnTimestampMs = ts
		}
	}
	ids.WindowID = resolveOverrideWindowID(ids, strings.TrimSpace(ov.WindowID), threadChanged, winChanged)
	if s := strings.TrimSpace(ov.ContextWindowID); s != "" && !winChanged {
		ids.ContextWindowID = s
	} else if threadChanged || winChanged || !isUUIDv7AtLeastThread(ids.ContextWindowID, ids.ThreadID) {
		ids.ContextWindowID = recomputeContextWindowID(ids)
	}
	ids.LockedHistoryInit = cmp.Or(strings.TrimSpace(ov.LockedHistoryInit), ids.LockedHistoryInit)
	if len(ov.TurnIDMap) > 0 {
		ids.TurnIDMap = ov.TurnIDMap
	}
	if len(ov.TurnHistory) > 0 {
		ids.TurnHistory = ov.TurnHistory
	}
	ids.ReplayTurnState = cmp.Or(strings.TrimSpace(ov.ReplayTurnState), ids.ReplayTurnState)
	ids.WSObsCtx = cmp.Or(strings.TrimSpace(ov.WSObsCtx), ids.WSObsCtx)
	if ov.ReasoningCacheChecked {
		ids.ReasoningCacheChecked = true
		ids.ReasoningIDsByEncHash = ov.ReasoningIDsByEncHash
	}
	if ovSample := strings.TrimSpace(ov.SamplingRequestID); ovSample != "" {
		ids.SamplingRequestID = ovSample
	} else if threadChanged || strings.TrimSpace(ov.TurnID) != "" {
		ids.SamplingRequestID = deriveSamplingRequestID(
			ids.Salt, ids.ClientSamplingReqID, ids.ThreadID, ids.TurnID, ids.InputItemCount, ids.InputTailDigest,
		)
	}
	ids.HasPredecessorResponseIDs = ov.HasPredecessorResponseIDs
	if ov.HasPredecessorResponseIDs {
		preds := slices.Clone(ov.PredecessorResponseIDs)
		if preds == nil {
			preds = []string{}
		}
		ids.PredecessorResponseIDs = preds
	} else {
		ids.PredecessorResponseIDs = nil
	}
	if ov.GuardianParentResponseOK {
		ids.GuardianParentResponseOK = true
	}
	return ids
}
