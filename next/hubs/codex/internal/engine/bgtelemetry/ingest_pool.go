package bgtelemetry

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/kvstore"
)

const (
	// ObsShardCount is the number of account-sharded ingestion workers ([P1] F-08).
	ObsShardCount = 8
	// ObsShardQueueCap is the per-shard observation queue capacity.
	ObsShardQueueCap = 512
)

type obsQueueItem struct {
	obs     BridgeWireObservation
	barrier chan struct{}
}

// IngestPool ingests stdout NDJSON wire observations across 8 account-sharded workers
// (`obsShards[uint64(accountID)%8]`), preserving 100% per-account FIFO ordering while
// eliminating cross-account head-of-line blocking ([P1] F-08).
type IngestPool struct {
	store         *kvstore.Store
	stateMgr      *simstate.Manager
	shards        *ShardBuffer
	turns         *TurnRecordStore
	auth          *AuthSync
	owners        *OwnerSupervisor
	sender        *AsyncSender
	bgCtx         context.Context
	shuttingDown  *atomic.Bool
	tryWGAdd      func(int) bool
	wgDone        func()
	ensureStarted func()

	obsShards [ObsShardCount]chan obsQueueItem

	fallbackMu        sync.Mutex
	httpFallbackUntil map[int64]int64
}

type ingestPoolConfig struct {
	store         *kvstore.Store
	stateMgr      *simstate.Manager
	shards        *ShardBuffer
	turns         *TurnRecordStore
	auth          *AuthSync
	owners        *OwnerSupervisor
	sender        *AsyncSender
	bgCtx         context.Context
	shuttingDown  *atomic.Bool
	tryWGAdd      func(int) bool
	wgDone        func()
	ensureStarted func()
}

func newIngestPool(cfg ingestPoolConfig) *IngestPool {
	p := &IngestPool{
		store: cfg.store, stateMgr: cfg.stateMgr, shards: cfg.shards,
		turns: cfg.turns, auth: cfg.auth, owners: cfg.owners, sender: cfg.sender,
		bgCtx: cfg.bgCtx, shuttingDown: cfg.shuttingDown,
		tryWGAdd: cfg.tryWGAdd, wgDone: cfg.wgDone, ensureStarted: cfg.ensureStarted,
	}
	for i := range ObsShardCount {
		p.obsShards[i] = make(chan obsQueueItem, ObsShardQueueCap)
	}
	return p
}

func obsShardIndex(accountID int64) int {
	return int(uint64(accountID) % ObsShardCount)
}

// StartWorkers spawns all 8 account-sharded observation workers.
func (p *IngestPool) StartWorkers() {
	if !p.tryWGAdd(ObsShardCount) {
		return
	}
	for i := range ObsShardCount {
		go p.runShardWorker(i)
	}
}

func (p *IngestPool) runShardWorker(idx int) {
	defer p.wgDone()
	ch := p.obsShards[idx]
	for {
		select {
		case <-p.bgCtx.Done():
			return
		case item := <-ch:
			if item.barrier != nil {
				close(item.barrier)
				continue
			}
			p.safeProcessObservation(item.obs)
		}
	}
}

func (p *IngestPool) safeProcessObservation(obs BridgeWireObservation) {
	defer func() { _ = recover() }()
	p.processObservation(p.bgCtx, obs)
}

func (p *IngestPool) enqueueToAccountShard(obs BridgeWireObservation) {
	if obs.AccountID <= 0 {
		return
	}
	p.ensureStarted()
	select {
	case p.obsShards[obsShardIndex(obs.AccountID)] <- obsQueueItem{obs: obs}:
	default:
	}
}

// DrainBarrier sends a synchronization barrier to all 8 account shards and waits for all preceding items.
func (p *IngestPool) DrainBarrier(ctx context.Context) error {
	p.ensureStarted()
	acks := make([]chan struct{}, ObsShardCount)
	for i := range ObsShardCount {
		ack := make(chan struct{})
		acks[i] = ack
		select {
		case p.obsShards[i] <- obsQueueItem{barrier: ack}:
		case <-ctx.Done():
			return ctx.Err()
		case <-p.bgCtx.Done():
			return p.bgCtx.Err()
		}
	}
	for i := range ObsShardCount {
		select {
		case <-acks[i]:
		case <-ctx.Done():
			return ctx.Err()
		case <-p.bgCtx.Done():
			return p.bgCtx.Err()
		}
	}
	return nil
}

// DrainOnShutdown drains all 8 account shard channels via bounded short-timeout CAS.
func (p *IngestPool) DrainOnShutdown(ctx context.Context) {
	for i := range ObsShardCount {
		p.drainShardOnShutdown(ctx, p.obsShards[i])
	}
}

func (p *IngestPool) drainShardOnShutdown(ctx context.Context, ch <-chan obsQueueItem) {
	for {
		select {
		case item := <-ch:
			if item.barrier != nil {
				close(item.barrier)
			} else {
				p.stageDrainedObservationOnShutdown(ctx, item.obs)
			}
		default:
			return
		}
	}
}

func isTestRequestKind(kind string) bool {
	return strings.EqualFold(strings.TrimSpace(kind), "test")
}

func isNonTurnObsRequestKind(kind string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "quota", "reset_list", "reset_consume",
		"accounts_check", "analytics_events", "models", "settings_user", "security_setup",
		"workspace_messages", "config_bundle",
		"statsig_bootstrap", "statsig_initialize", "otlp_metrics":
		return true
	default:
		return false
	}
}

func isUntrackedTestObs(obs BridgeWireObservation, rec *activeTurnRecord) bool {
	return isTestRequestKind(obs.RequestKind) && (rec == nil || !rec.TelemetryEnabled)
}

func (p *IngestPool) shouldRecordHTTPFallback(accountID, nowMs int64) bool {
	if accountID <= 0 {
		return false
	}
	p.fallbackMu.Lock()
	defer p.fallbackMu.Unlock()
	if until, ok := p.httpFallbackUntil[accountID]; ok && nowMs < until {
		return false
	}
	if p.httpFallbackUntil == nil {
		p.httpFallbackUntil = make(map[int64]int64)
	} else if len(p.httpFallbackUntil) >= 4096 {
		for k, exp := range p.httpFallbackUntil {
			if nowMs >= exp {
				delete(p.httpFallbackUntil, k)
			}
		}
		if len(p.httpFallbackUntil) >= 4096 {
			clear(p.httpFallbackUntil)
		}
	}
	p.httpFallbackUntil[accountID] = nowMs + HTTPFallbackWindowMs
	return true
}

// ResetAccountFallback clears the in-process 5-minute HTTP fallback window for accountID.
func (p *IngestPool) ResetAccountFallback(accountID int64) {
	if accountID <= 0 {
		return
	}
	p.fallbackMu.Lock()
	delete(p.httpFallbackUntil, accountID)
	p.fallbackMu.Unlock()
}

func (p *IngestPool) isAuxObservation(obs BridgeWireObservation, rec *activeTurnRecord, fallbackThreadSrc string) bool {
	tSrc := cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.ThreadSource }), fallbackThreadSrc)
	reqKind := cmp.Or(strings.TrimSpace(obs.RequestKind), recString(rec, func(r *activeTurnRecord) string { return r.RequestKind }))
	if isTestRequestKind(reqKind) {
		return true
	}
	preferOrFlag := obs.AuxHelper || (rec != nil && rec.AuxHelper)
	return simstate.IsAuxHelper(reqKind, tSrc, preferOrFlag, false)
}

func isTrackedAuxAnalyticsTurn(reqKind, threadSrc, subagent string, rec *activeTurnRecord) bool {
	if strings.EqualFold(strings.TrimSpace(reqKind), "probe") {
		return true
	}
	if isTestRequestKind(reqKind) {
		return rec != nil && rec.TelemetryEnabled
	}
	return isMemoryConsolidationSubagent(reqKind, threadSrc, subagent)
}

// OnStdoutLine performs microsecond L1 priming and enqueues obs onto obsShards[uint64(accountID)%8].
func (p *IngestPool) OnStdoutLine(line []byte) {
	if p.shuttingDown.Load() {
		return
	}
	obs, ok := ParseBridgeWireObservation(line)
	if !ok || obs.AccountID <= 0 {
		return
	}
	if obs.Kind == ObsKindWSClosed {
		p.stateMgr.NoteLocalWSClosedFast(obs.AccountID, obs.WSConnID)
		p.enqueueToAccountShard(obs)
		return
	}

	now := p.store.Now()
	nowMs := now.UnixMilli()
	if obs.Kind == ObsKindEncItems {
		if !isTestRequestKind(obs.RequestKind) && len(obs.EncItems) > 0 {
			p.stateMgr.RecordAccountEncBindingsHot(obs.AccountID, obs.EncItems, nowMs)
			p.enqueueToAccountShard(obs)
		}
		return
	}
	proxyFP := cmp.Or(strings.TrimSpace(obs.ProxyFP), "direct")
	isChatGPT := obs.URL == "" || simstate.IsChatGPTCookieTarget(obs.URL, p.stateMgr.ChatGPTHost())
	obsThr, obsLogical, obsTurn := strings.TrimSpace(obs.ThreadID), strings.TrimSpace(obs.LogicalThreadID), strings.TrimSpace(obs.TurnID)
	failed := obs.IsUpstreamFailure()
	rec := p.turns.Lookup(obs.AccountID, cmp.Or(obsLogical, obsThr), obsThr, obsTurn, false, failed)
	if isUntrackedTestObs(obs, rec) {
		if isChatGPT && len(obs.SetCookies) > 0 {
			p.stateMgr.ApplyCookieUpdatesL1Fast(obs.AccountID, proxyFP, obs.URL, obs.SetCookies, now)
			p.enqueueToAccountShard(obs)
		}
		return
	}

	is401 := obs.IsUnauthorized()

	if strings.EqualFold(obs.Transport, "ws") && obs.Kind == ObsKindHeaders && obs.Status == http.StatusSwitchingProtocols && strings.TrimSpace(obs.WSConnID) != "" {
		p.stateMgr.NoteLocalWSOpenFast(obs.AccountID, obs.WSConnID, nowMs)
	}
	if (obs.Kind == ObsKindTurnStarted || obs.Kind == ObsKindTurnDone) && !failed && strings.TrimSpace(obs.WSConnID) != "" && strings.TrimSpace(obs.ResponseID) != "" {
		p.stateMgr.RecordWSResponseConn(obs.AccountID, obs.ResponseID, obs.WSConnID)
	}
	if isChatGPT && len(obs.SetCookies) > 0 {
		p.stateMgr.ApplyCookieUpdatesL1Fast(obs.AccountID, proxyFP, obs.URL, obs.SetCookies, now)
	}

	isAux := p.isAuxObservation(obs, rec, "")
	metaThreadID := cmp.Or(obsLogical, recString(rec, func(r *activeTurnRecord) string { return r.LogicalThreadID }), obsThr)

	if obs.Kind == ObsKindTurnDone && !obs.IsWSUpgradeRequired() && obs.AccountID > 0 && len(obs.ReasoningItems) > 0 {
		p.stateMgr.RecordAccountEncHashesHot(obs.AccountID, obs.ReasoningItems, nowMs)
	}

	// [P0] F-02: Aux helpers NEVER touch L1 thr:meta, thr:rs, or resp lineage!
	if !isAux && metaThreadID != "" && !obs.IsWSUpgradeRequired() {
		if !(failed && is401) {
			p.stateMgr.SyncThreadMetaTurnStateL1Fast(obs.AccountID, metaThreadID, obs.TurnState, "", failed, nowMs)
		}
		if obs.Kind == ObsKindTurnDone && len(obs.ReasoningItems) > 0 {
			p.stateMgr.MergeReasoningItemsL1Fast(obs.AccountID, metaThreadID, obs.ReasoningItems, nowMs)
		}
		effThr := cmp.Or(obsThr, recString(rec, func(r *activeTurnRecord) string { return r.FinalThreadID }))
		if (obs.Kind == ObsKindTurnStarted || obs.Kind == ObsKindTurnDone) && !failed && effThr != "" && strings.TrimSpace(obs.ResponseID) != "" {
			var meta simstate.ThreadMeta
			if raw, found := p.store.PeekL1(simstate.KeyThreadMeta(obs.AccountID, metaThreadID)); found && len(raw) > 0 {
				_ = json.Unmarshal(raw, &meta)
			}
			lin := p.buildResponseLineage(obs, rec, meta, metaThreadID, effThr, obsTurn)
			p.stateMgr.PersistResponseLineageL1Fast(obs.AccountID, obs.ResponseID, lin)
		}
	}
	p.enqueueToAccountShard(obs)
}

func (p *IngestPool) buildResponseLineage(
	obs BridgeWireObservation, rec *activeTurnRecord, meta simstate.ThreadMeta,
	metaThreadID, effThreadID, turnID string,
) simstate.ResponseLineage {
	isPrewarm := (rec != nil && rec.IsPrewarm) || meta.LastIsPrewarm || strings.EqualFold(obs.RequestKind, "prewarm")
	lin := simstate.NewResponseLineage(
		cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.LogicalThreadID }), metaThreadID),
		effThreadID,
		cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.SessionID }), meta.LastSessionID, effThreadID),
		cmp.Or(turnID, recString(rec, func(r *activeTurnRecord) string { return r.TurnID }), meta.LastTurnID),
		cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.RootTurnID }), meta.LastRootTurnID),
		cmp.Or(recString(rec, func(r *activeTurnRecord) string { return r.ParentTurnID }), meta.LastParentTurnID),
		cmp.Or(strings.TrimSpace(obs.TurnState), meta.TurnState),
		isPrewarm,
	)
	lin.CallerScope = strings.TrimSpace(recString(rec, func(r *activeTurnRecord) string { return r.CallerScope }))
	return lin
}

func (p *IngestPool) resolveTurnTelemetryAuth(accountID int64, rec *activeTurnRecord) (accountAuthSnapshot, persona.Persona, bool) {
	if !p.sender.IsTelemetryEnabled() {
		return accountAuthSnapshot{}, persona.Persona{}, false
	}
	if rec != nil {
		if !rec.TelemetryEnabled {
			return accountAuthSnapshot{}, persona.Persona{}, false
		}
		return rec.Auth, rec.Auth.Persona, true
	}
	if auth, ok := p.owners.OwnerAuthSnapshot(accountID); ok {
		return auth, auth.Persona, true
	}
	if per, ok := p.owners.OwnerPersonaSnapshot(accountID); ok {
		return accountAuthSnapshot{Persona: per}, per, true
	}
	return accountAuthSnapshot{}, persona.Persona{}, false
}
