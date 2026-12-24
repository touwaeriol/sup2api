package bgtelemetry

import (
	"cmp"
	"context"
	"encoding/json"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/kvstore"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/simstate"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// Endpoints configures the upstream ChatGPT and Statsig OTLP roots.
type Endpoints struct {
	ChatGPT     string
	StatsigOTLP string
}

// Config configures a modular bgtelemetry Service.
type Config struct {
	Host            pluginsdk.Host
	State           *simstate.Manager
	Endpoints       Endpoints
	OfficialVersion string
	Clock           func() time.Time
	NodeID          string

	OTLPInterval         time.Duration
	ModelsInterval       time.Duration
	ConfigBundleInterval time.Duration
	IdleTimeout          time.Duration
	OwnerLockTTL         time.Duration
	BootLockTTL          time.Duration

	OnAccountPlanVerified func(ctx context.Context, accountID int64, planType string)
}

// TurnAuthInput carries bgtelemetry-only OAuth credentials and client persona fields ([P1-1]).
type TurnAuthInput struct {
	AccountType      string
	AccessToken      string
	ChatGPTAccountID string
	InstallationID   string
	PlanType         string
	FedRAMP          bool
	UserAgent        string
	Originator       string
}

// PrepareInput composes pure simstate.PrepareInput with bgtelemetry-only TurnAuthInput ([P1-1]).
type PrepareInput struct {
	simstate.PrepareInput
	TurnAuthInput
}

// PrepareOutput composes pure simstate.PrepareOutput with resolved telemetry PlanType ([P1-1]).
type PrepareOutput struct {
	simstate.PrepareOutput
	PlanType string
}

// Service composes distributed runtime state (simstate.Manager) with focused
// OTLP shard buffering, 8-way observation ingestion, BackendOnly auth sync,
// and single-owner background client lifecycle management.
type Service struct {
	store           *kvstore.Store
	stateMgr        *simstate.Manager
	ownsStateMgr    bool
	shards          *ShardBuffer
	turns           *TurnRecordStore
	sender          *AsyncSender
	auth            *AuthSync
	owners          *OwnerSupervisor
	ingest          *IngestPool
	officialVersion string

	bgCtx        context.Context
	bgCancel     context.CancelFunc
	stopCh       chan struct{}
	stopOnce     sync.Once
	shuttingDown atomic.Bool
	wgMu         sync.RWMutex
	wg           sync.WaitGroup
	workersOnce  sync.Once

	shutdownMu   sync.Mutex
	shutdownDone bool
	shutdownErr  error
}

// New constructs a bgtelemetry Service without spawning background goroutines until traffic arrives.
func New(cfg Config) *Service {
	chatgptBase, chatgptHost := codexprim.NormalizeChatGPTBase(cmp.Or(strings.TrimSpace(cfg.Endpoints.ChatGPT), DefaultChatGPTBase))
	stateMgr := cfg.State
	ownsStateMgr := false
	if stateMgr == nil {
		stateMgr = simstate.NewManager(simstate.Config{
			Host: cfg.Host, Clock: cfg.Clock, NodeID: cfg.NodeID, ChatGPTBase: chatgptBase,
		})
		ownsStateMgr = true
	}
	store := stateMgr.Store()
	nodeID := stateMgr.NodeID()
	officialVer := cmp.Or(strings.TrimSpace(cfg.OfficialVersion), codexprim.DefaultOfficialVersion)
	bgCtx, bgCancel := context.WithCancel(context.Background())

	svc := &Service{
		store:           store,
		stateMgr:        stateMgr,
		ownsStateMgr:    ownsStateMgr,
		officialVersion: officialVer,
		bgCtx:           bgCtx,
		bgCancel:        bgCancel,
		stopCh:          make(chan struct{}),
	}
	tryWGAdd := svc.tryWGAdd
	wgDone := svc.wg.Done
	ensureStarted := svc.ensureWorkersStarted

	svc.shards = NewShardBuffer(store, nodeID)
	svc.turns = NewTurnRecordStore()
	svc.sender = newAsyncSender(asyncSenderConfig{
		host: store.Host(), store: store, stateMgr: stateMgr,
		chatgptBase: chatgptBase, chatgptHost: chatgptHost,
		statsigOTLP: FormatStatsigOTLPURL(cfg.Endpoints.StatsigOTLP),
		bgCtx:       bgCtx, shuttingDown: &svc.shuttingDown,
		tryWGAdd: tryWGAdd, wgDone: wgDone, ensureStarted: ensureStarted,
	})
	svc.auth = newAuthSync(store, svc.shards, svc.turns, svc.sender, officialVer, &svc.shuttingDown, ensureStarted)
	svc.owners = newOwnerSupervisor(ownerSupervisorConfig{
		store: store, stateMgr: stateMgr, shards: svc.shards, sender: svc.sender, auth: svc.auth,
		officialVer:    officialVer,
		otlpInterval:   cmp.Or(cfg.OTLPInterval, DefaultOTLPInterval),
		modelsInterval: cmp.Or(cfg.ModelsInterval, DefaultModelsInterval),
		bundleInterval: cmp.Or(cfg.ConfigBundleInterval, DefaultConfigBundleInterval),
		idleTimeout:    cmp.Or(cfg.IdleTimeout, DefaultIdleTimeout),
		ownerLockTTL:   cmp.Or(cfg.OwnerLockTTL, LockTTLOwner),
		bootLockTTL:    cmp.Or(cfg.BootLockTTL, LockTTLBoot),
		bgCtx:          bgCtx, shuttingDown: &svc.shuttingDown,
		tryWGAdd: tryWGAdd, wgDone: wgDone, ensureStarted: ensureStarted,
		onPlanVerified: cfg.OnAccountPlanVerified,
	})
	svc.auth.SetOwners(svc.owners)
	svc.sender.SetOnAccountDisabled(func(ctx context.Context, accountID int64) {
		svc.NotifyAccountChanged(ctx, accountID, true)
	})
	svc.ingest = newIngestPool(ingestPoolConfig{
		store: store, stateMgr: stateMgr, shards: svc.shards, turns: svc.turns,
		auth: svc.auth, owners: svc.owners, sender: svc.sender,
		bgCtx: bgCtx, shuttingDown: &svc.shuttingDown,
		tryWGAdd: tryWGAdd, wgDone: wgDone, ensureStarted: ensureStarted,
	})
	return svc
}

func (s *Service) tryWGAdd(delta int) bool {
	s.wgMu.RLock()
	defer s.wgMu.RUnlock()
	if s.shuttingDown.Load() {
		return false
	}
	s.wg.Add(delta)
	return true
}

func (s *Service) ensureWorkersStarted() {
	if s.shuttingDown.Load() {
		return
	}
	s.workersOnce.Do(func() {
		s.stateMgr.StartHeartbeat()
		s.ingest.StartWorkers()
		s.sender.StartWorkers()
		if s.tryWGAdd(1) {
			go s.runMicroBatchFlusher()
		}
	})
}

func (s *Service) runMicroBatchFlusher() {
	defer s.wg.Done()
	ticker := time.NewTicker(MicroBatchInterval)
	defer ticker.Stop()
	ticks := 0
	for {
		select {
		case <-s.bgCtx.Done():
			return
		case <-ticker.C:
			if !s.shuttingDown.Load() {
				_ = s.shards.FlushLocalShardsAndDirty(s.bgCtx)
				if ticks++; ticks >= 300 {
					ticks = 0
					s.turns.SweepExpired(s.store.NowMs())
				}
			}
		}
	}
}

func (s *Service) State() *simstate.Manager { return s.stateMgr }
func (s *Service) Store() *kvstore.Store    { return s.store }
func (s *Service) NodeID() string           { return s.stateMgr.NodeID() }

// BackfillReasoningContext splices missing cached reasoning.encrypted_content blocks into rawBody ([P1-3]).
func (s *Service) BackfillReasoningContext(
	ctx context.Context, rawBody []byte, accountID int64, logicalThreadID string, backendQueried bool, missingCalls, missingMsgs []string,
) []byte {
	return s.stateMgr.BackfillReasoningContext(ctx, rawBody, accountID, logicalThreadID, backendQueried, missingCalls, missingMsgs)
}

// RotateSessionSlots clears all pooled SessionSlots and slot-backed SessionRoutes
// for accountID without disturbing cookies or background telemetry heartbeats.
func (s *Service) RotateSessionSlots(ctx context.Context, accountID int64) {
	if s == nil || accountID <= 0 {
		return
	}
	s.stateMgr.ClearIdleSessionSlots(ctx, accountID, math.MaxInt64, math.MaxInt64)
}

func (s *Service) PrecheckRequest(ctx context.Context, accountID int64, rawClientThreadUUID, previousResponseID string) (bool, *simstate.ResponseLineage) {
	return s.stateMgr.PrecheckRequest(ctx, accountID, rawClientThreadUUID, previousResponseID)
}

func (s *Service) PrecheckRequestFull(
	ctx context.Context,
	accountID int64,
	clientOwnerKey, rawParentUUID, rawForkedUUID, previousResponseID string,
) (bool, *simstate.ResponseLineage) {
	return s.stateMgr.PrecheckRequestFull(ctx, accountID, clientOwnerKey, rawParentUUID, rawForkedUUID, previousResponseID)
}

// AccountRoutingOverride returns the cached workspace routing override ("us" or "us_cr")
// from local L1 cli:state:<acct_id> with zero network or Redis blocking on the hot path.
func (s *Service) AccountRoutingOverride(accountID int64) string {
	if s == nil || accountID <= 0 {
		return ""
	}
	raw, ok := s.store.PeekL1(simstate.KeyClientState(accountID))
	if !ok || len(raw) == 0 {
		return ""
	}
	var st ClientState
	if json.Unmarshal(raw, &st) != nil {
		return ""
	}
	return normalizeAccountRoutingOverride(st.AccountRoutingOverride)
}

// PrepareRequest resolves runtime state via simstate.Manager and activates background telemetry
// asynchronously off the request TTFT path ([P1] F-06).
func (s *Service) PrepareRequest(ctx context.Context, in PrepareInput) (PrepareOutput, error) {
	stateOut, err := s.stateMgr.PrepareTurnState(ctx, in.PrepareInput)
	out := PrepareOutput{PrepareOutput: stateOut}
	if err != nil {
		return out, err
	}
	s.RecordDispatchedTurn(ctx, in, &out)
	return out, nil
}

// RecordDispatchedTurn records per-turn telemetry context and wakes the background owner
// worker asynchronously with ZERO synchronous lock RPCs ([P1] F-06).
func (s *Service) RecordDispatchedTurn(ctx context.Context, in PrepareInput, out *PrepareOutput) {
	if out == nil || in.IsProbe || in.Ephemeral || strings.EqualFold(strings.TrimSpace(in.RequestKind), "probe") || strings.EqualFold(strings.TrimSpace(in.RequestKind), "test") {
		return
	}
	now := s.store.Now()
	p := persona.ResolvePersona(in.UserAgent, in.Originator, s.officialVersion)
	p.ProxyURL = strings.TrimSpace(in.ProxyURL)
	proxyFP := codexprim.ProxyFingerprint(in.ProxyURL)
	installID := cmp.Or(strings.TrimSpace(in.InstallationID), codexprim.AccountInstallationID(in.AccountID))
	authSnap := newAccountAuthSnapshot(in.AccessToken, in.ChatGPTAccountID, installID, in.ProxyURL, proxyFP, in.FedRAMP, p)

	pm := out.Meta
	var rec *activeTurnRecord
	if in.AccountID > 0 && pm.FinalThreadID != "" {
		recLogical := pm.LogicalThreadID
		if pm.AuxHelper {
			recLogical = pm.FinalThreadID
		}
		rec = &activeTurnRecord{
			AccountID: in.AccountID, LogicalThreadID: recLogical,
			FinalThreadID: pm.FinalThreadID, SessionID: pm.FinalSessionID,
			TurnID: pm.FinalTurnID, RootTurnID: out.PoolDecision.RootTurnID,
			ParentTurnID: out.PoolDecision.ParentTurnID, ParentThreadID: out.PoolDecision.ParentThreadID,
			Model: strings.TrimSpace(in.Model), MultiAgentVersion: pm.MultiAgentVersion,
			ServiceTier: strings.TrimSpace(in.ServiceTier), Effort: strings.TrimSpace(in.ReasoningEffort),
			Summary: strings.TrimSpace(in.ReasoningSummary), ThreadSource: pm.EffectiveThreadSource,
			RequestKind: pm.EffectiveRequestKind, AuxHelper: pm.AuxHelper,
			Subagent: pm.EffectiveSubagent, MultiAgentTurnKind: pm.MultiAgentTurnKind,
			IsSubagent: pm.EffectiveIsSubagent, SubagentDepth: pm.SubagentDepth,
			IsPrewarm: in.IsPrewarm, IsFirstTurn: pm.IsFirstTurn,
			TelemetryEnabled: in.TelemetryEnabled && !in.Ephemeral,
			WireAccessToken:  authSnap.AccessToken, CreatedAtMs: now.UnixMilli(),
		}
		if rec.TelemetryEnabled {
			rec.Auth = authSnap
		}
		s.turns.Store(rec)
	}
	if in.TelemetryEnabled && !in.Ephemeral && in.AccountID > 0 && authSnap.AccessToken != "" && !s.shuttingDown.Load() {
		s.auth.ActivateRequestTelemetry(ctx, in, out, authSnap, rec, now)
	}
}

// TouchAccountOnRequest activates or refreshes an account's background client telemetry
// asynchronously without calling TryAcquireLock on the request thread ([P1] F-06 & [P1] F-09).
func (s *Service) TouchAccountOnRequest(
	ctx context.Context, accountID int64,
	accessToken, chatGPTAccountID, installationID, planType, proxyURL, userAgent, originator string,
	fedRAMP, isWSFrozenCont bool,
) string {
	if accountID <= 0 || strings.TrimSpace(accessToken) == "" || s.shuttingDown.Load() {
		return strings.ToLower(strings.TrimSpace(planType))
	}
	in := PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID: accountID,
			PrepareTurnContext: simstate.PrepareTurnContext{
				ProxyURL:         proxyURL,
				TelemetryEnabled: true,
				WebSocket:        isWSFrozenCont,
			},
		},
		TurnAuthInput: TurnAuthInput{
			AccessToken:      accessToken,
			ChatGPTAccountID: chatGPTAccountID,
			InstallationID:   installationID,
			PlanType:         planType,
			FedRAMP:          fedRAMP,
			UserAgent:        userAgent,
			Originator:       originator,
		},
	}
	if isWSFrozenCont {
		in.PreviousResponseID = "ws_frozen_cont"
	}
	out := PrepareOutput{PrepareOutput: simstate.PrepareOutput{Meta: simstate.PreparedMeta{AuxHelper: true}}}
	p := persona.ResolvePersona(userAgent, originator, s.officialVersion)
	p.ProxyURL = strings.TrimSpace(proxyURL)
	proxyFP := codexprim.ProxyFingerprint(proxyURL)
	instID := cmp.Or(strings.TrimSpace(installationID), codexprim.AccountInstallationID(accountID))
	authSnap := newAccountAuthSnapshot(accessToken, chatGPTAccountID, instID, proxyURL, proxyFP, fedRAMP, p)
	s.auth.ActivateRequestTelemetry(ctx, in, &out, authSnap, nil, s.store.Now())
	return out.PlanType
}
