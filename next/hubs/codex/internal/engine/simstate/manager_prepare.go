package simstate

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/kvstore"
)

// PrepareTurnState resolves shared cookies, cross-account failover isolation,
// SessionSlotPool & RootTurnPool assignment, sticky TurnState, and WS continuation lineage.
func (m *Manager) PrepareTurnState(ctx context.Context, in PrepareInput) (PrepareOutput, error) {
	now := m.store.Now()
	nowMs := now.UnixMilli()
	proxyFP := codexprim.ProxyFingerprint(in.ProxyURL)
	rawReqKind := strings.TrimSpace(in.RequestKind)
	isProbe := in.IsProbe || strings.EqualFold(rawReqKind, "probe")
	targetURL := cmp.Or(strings.TrimSpace(in.TargetURL), m.defaultTargetURL())

	if isProbe {
		return m.prepareProbeFastPath(ctx, in, proxyFP, targetURL, now, nowMs), nil
	}
	if in.Ephemeral || strings.EqualFold(rawReqKind, "test") {
		return m.prepareTestPassthrough(ctx, in, proxyFP, targetURL, now), nil
	}
	if in.WebSocket {
		m.StartHeartbeat()
	}

	reqKind := rawReqKind
	if in.IsPrewarm && reqKind == "" {
		reqKind = "prewarm"
	}
	isAux := IsAuxHelper(reqKind, in.ThreadSource, in.PreferBorrow, false)
	obsReqKind := NormalizeAuxRequestKind(reqKind, in.ThreadSource, in.PreferBorrow, false)
	logicalInput := cmp.Or(strings.TrimSpace(in.LogicalThreadID), strings.TrimSpace(in.RawClientThreadUUID))

	var out PrepareOutput
	prefetched, kCookies, kPool, kMeta, kReasoning, kAcctEnc := m.prefetchAndClaimTurnState(ctx, in, proxyFP, logicalInput, isAux, &out)
	rawReasoning := prefetched[kReasoning]
	if kReasoning == "" && !isAux && in.AccountID > 0 && out.LookupPrevTurn != nil && out.LookupPrevTurn.LogicalThreadID != "" {
		kReasoning = KeyReasoningCache(in.AccountID, out.LookupPrevTurn.LogicalThreadID)
		rawReasoning, _ = m.store.PeekL1(kReasoning)
	}
	out.ReasoningIDsByEncHash, out.ReasoningCacheChecked = m.resolveTurnReasoningIDs(
		ctx, in.AccountID, kReasoning, rawReasoning, kAcctEnc, prefetched[kAcctEnc], in.PresentReasoningEncHashes,
	)
	poolPrevTurn, restoredParentThr, restoredSubagent := m.restoreContinuationFromPrefetchedMeta(&in, out.LookupPrevTurn, prefetched[kMeta], logicalInput, isAux)

	claimFirstTurn := !in.IsPrewarm && !isAux && !strings.EqualFold(reqKind, "prewarm")
	poolParams := buildPoolResolveParams(in, reqKind, out.CrossAccountFailover, claimFirstTurn, poolPrevTurn, nowMs)
	poolParams.RestoredParentThreadID = restoredParentThr
	poolParams.RestoredSubagent = restoredSubagent
	out.PoolDecision = m.resolveAccountPools(ctx, in.AccountID, kPool, prefetched[kPool], poolParams)
	var preMeta ThreadMeta
	out.Meta, preMeta = m.prepareThreadMeta(ctx, in, &out, logicalInput, kMeta, prefetched[kMeta], reqKind, obsReqKind, isAux, nowMs)
	m.resolveTurnPredecessorsAndGuardian(ctx, in, &out, preMeta, logicalInput, reqKind, isAux, prefetched)
	m.finalizePreparedTurnOutput(&out, in, prefetched[kCookies], proxyFP, targetURL, obsReqKind, isAux, now)
	return out, nil
}

func (m *Manager) prefetchAndClaimTurnState(
	ctx context.Context,
	in PrepareInput,
	proxyFP, logicalInput string,
	isAux bool,
	out *PrepareOutput,
) (prefetched map[string][]byte, kCookies, kPool, kMeta, kReasoning, kAcctEnc string) {
	kCookies = KeyCookies(in.AccountID, proxyFP)
	kPool = KeyPool(in.AccountID)
	kState := KeyClientState(in.AccountID)
	var kMain, kParent, kFork string
	if !in.OwnerPrechecked {
		kMain, kParent, kFork = distinctOwnerKeys(
			cmp.Or(in.ClientOwnerKey, in.RawClientThreadUUID),
			in.RawClientParentUUID,
			in.RawClientForkedUUID,
		)
	}
	var kPrevResp, kWS string
	if prev := strings.TrimSpace(in.PreviousResponseID); prev != "" && in.AccountID > 0 {
		kPrevResp = KeyResponseLineage(in.AccountID, prev)
	}
	// [P0] F-02 & [P2] F-12: Aux helpers never prefetch, create, or mutate main thread thr:meta!
	if logicalInput != "" && in.AccountID > 0 && !isAux {
		kReasoning = KeyReasoningCache(in.AccountID, logicalInput)
		kMeta = KeyThreadMeta(in.AccountID, logicalInput)
	}
	if in.WebSocket && in.AccountID > 0 {
		kWS = KeyWSLeases(in.AccountID)
	}
	if in.AccountID > 0 && len(in.PresentReasoningEncHashes) > 0 {
		kAcctEnc = KeyAccountEncRing(in.AccountID)
	}

	var hadL1Reasoning bool
	if kReasoning != "" {
		_, hadL1Reasoning = m.store.PeekL1(kReasoning)
	}
	extraRespKeys := collectExtraResponseLineageKeys(in, kPrevResp)
	prefetched = m.batchPrefetchTurnKeys(ctx, in, kCookies, kPool, kState, kPrevResp, kReasoning, kAcctEnc, kMeta, kWS, extraRespKeys, kMain, kParent, kFork)
	out.ReasoningBackendFetched = kReasoning != "" && !hadL1Reasoning && m.store.Host() != nil && m.store.Host().KV() != nil
	out.PrefetchedClientState = prefetched[kState]
	out.CrossAccountFailover = in.ForceSalted
	if !in.OwnerPrechecked && in.AccountID > 0 {
		if kMain != "" && m.claimThreadOwner(ctx, kMain, in.AccountID, prefetched[kMain]) {
			out.CrossAccountFailover = true
		}
		if kParent != "" && isOwnedByOtherAccount(prefetched[kParent], in.AccountID) {
			out.CrossAccountFailover = true
		}
		if kFork != "" && isOwnedByOtherAccount(prefetched[kFork], in.AccountID) {
			out.CrossAccountFailover = true
		}
	}
	if kPrevResp != "" && len(prefetched[kPrevResp]) > 0 {
		var lin ResponseLineage
		if json.Unmarshal(prefetched[kPrevResp], &lin) == nil && lin.ThreadID != "" && callerScopeAllows(lin.CallerScope, in.CallerScope) {
			out.LookupPrevTurn = &lin
		}
	}
	return prefetched, kCookies, kPool, kMeta, kReasoning, kAcctEnc
}

func buildPoolResolveParams(
	in PrepareInput,
	reqKind string,
	crossAccountFailover, claimFirstTurn bool,
	prevTurn *ResponseLineage,
	nowMs int64,
) PoolResolveParams {
	return PoolResolveParams{
		Cfg:                   NormalizePoolConfig(in.SessionPoolSize, in.SessionTTLMinutes, in.TurnPoolSize, in.TurnTTLMinutes),
		NowMs:                 nowMs,
		CrossAccountFailover:  crossAccountFailover,
		SynthesizedThreadUUID: in.SynthesizedThreadUUID,
		SynthesizedTurnUUID:   in.SynthesizedTurnUUID,
		ExplicitSessionAnchor: in.ExplicitSessionAnchor,
		PreferBorrow:          in.PreferBorrow,
		ThreadOnlyPrev:        in.ThreadOnlyPrev,
		LogicalThreadID:       strings.TrimSpace(in.LogicalThreadID),
		LogicalSessionID:      strings.TrimSpace(in.LogicalSessionID),
		RawClientThreadUUID:   strings.TrimSpace(in.RawClientThreadUUID),
		RawClientTurnID:       strings.TrimSpace(in.RawClientTurnID),
		ParentThreadID:        strings.TrimSpace(in.ParentThreadID),
		TurnID:                strings.TrimSpace(in.TurnID),
		RootTurnID:            strings.TrimSpace(in.RootTurnID),
		ParentTurnID:          strings.TrimSpace(in.ParentTurnID),
		ActiveTurnAnchor:      strings.TrimSpace(in.ActiveTurnAnchor),
		IsToolContinuation:    in.IsToolContinuation,
		HasHistory:            in.HasHistory,
		UserTurnDigests:       in.UserTurnDigests,
		IsSubagent:            in.IsSubagent,
		IsPrewarm:             in.IsPrewarm,
		ClaimFirstTurn:        claimFirstTurn,
		WindowNumber:          in.WindowNumber,
		HistoryInit:           in.HistoryInit,
		RequestKind:           reqKind,
		ThreadSource:          strings.TrimSpace(in.ThreadSource),
		CallerScope:           strings.TrimSpace(in.CallerScope),
		PrevLineage:           prevTurn,
	}
}

func (m *Manager) finalizePreparedTurnOutput(
	out *PrepareOutput,
	in PrepareInput,
	rawCookies []byte,
	proxyFP, targetURL, obsReqKind string,
	isAux bool,
	now time.Time,
) {
	if in.AccountID > 0 && IsChatGPTCookieTarget(targetURL, m.chatgptHost) {
		jar := m.decodeCookieJar(in.AccountID, proxyFP, rawCookies)
		out.CookieHeader = jar.MergedHeaderValueForURL(targetURL, in.ExistingCookie, now)
	}
	obsLogical := out.Meta.LogicalThreadID
	if isAux {
		obsLogical = out.Meta.FinalThreadID
	}
	baseObs := ObsContext{
		AccountID:       in.AccountID,
		ProxyFP:         proxyFP,
		ThreadID:        out.Meta.FinalThreadID,
		LogicalThreadID: obsLogical,
		TurnID:          out.Meta.FinalTurnID,
		RequestKind:     obsReqKind,
		AuxHelper:       isAux,
	}
	out.WSObsMetaValue = baseObs.Encode()
	if wsKey := strings.TrimSpace(in.WSPendingKey); wsKey != "" {
		baseObs.WSPendingKey = wsKey
		out.ObsHeaderValue = baseObs.Encode()
	} else {
		out.ObsHeaderValue = out.WSObsMetaValue
	}
}

// batchPrefetchTurnKeys fetches L1 misses, 20s soft-revalidation keys (including kMeta and kReasoning
// per [P1] F-04) and the cookie jar (always: the account's affinity cookies follow it across
// nodes even before the writer's broadcast lands) in a SINGLE KVGetMany RPC.
func (m *Manager) batchPrefetchTurnKeys(
	ctx context.Context, in PrepareInput,
	kCookies, kPool, kState,
	kPrevResp, kReasoning, kAcctEnc, kMeta, kWS string,
	extraRespKeys []string,
	ownerKeys ...string,
) map[string][]byte {
	keys := make([]string, 0, 12+len(extraRespKeys))
	ttls := make(map[string]time.Duration, 12+len(extraRespKeys))
	softAges := map[string]time.Duration{
		kCookies: kvstore.AlwaysRevalidate,
		kPool:    SoftRefreshAge,
	}
	if in.TelemetryEnabled && !in.Ephemeral {
		softAges[kState] = SoftRefreshAge
	}
	for _, sk := range []string{kWS, kMeta, kReasoning, kAcctEnc} {
		if sk != "" {
			softAges[sk] = SoftRefreshAge
		}
	}
	add := func(k string, ttl time.Duration) {
		if k != "" && in.AccountID > 0 {
			keys, ttls[k] = append(keys, k), ttl
		}
	}
	add(kCookies, TTLCookies)
	add(kPool, TTLPool)
	add(kWS, TTLWSLeases)
	if in.TelemetryEnabled && !in.Ephemeral {
		add(kState, TTLClientState)
	}
	for _, kOwner := range ownerKeys {
		add(kOwner, TTLThreadOwner)
	}
	add(kPrevResp, TTLResponseLineage)
	for _, kExtraResp := range extraRespKeys {
		add(kExtraResp, TTLResponseLineage)
	}
	add(kReasoning, TTLReasoningCache)
	add(kAcctEnc, TTLAccountEncRing)
	add(kMeta, TTLThreadMeta)
	return m.store.GetManyWithSoftMaxAge(ctx, keys, ttls, softAges)
}

func (m *Manager) restoreContinuationFromPrefetchedMeta(
	in *PrepareInput,
	prevTurn *ResponseLineage,
	rawPreMeta []byte,
	logicalInput string,
	isAux bool,
) (*ResponseLineage, string, string) {
	if isAux || in.IsPrewarm || !in.IsToolContinuation || in.AccountID <= 0 {
		return prevTurn, "", ""
	}
	if len(rawPreMeta) == 0 && logicalInput == "" && prevTurn != nil && prevTurn.LogicalThreadID != "" {
		rawPreMeta, _ = m.store.PeekL1(KeyThreadMeta(in.AccountID, prevTurn.LogicalThreadID))
	}
	if len(rawPreMeta) == 0 {
		return prevTurn, "", ""
	}
	var preMeta ThreadMeta
	if json.Unmarshal(rawPreMeta, &preMeta) != nil || preMeta.LastIsPrewarm || preMeta.LastTurnID == "" {
		return prevTurn, "", ""
	}
	turnMatches := in.SynthesizedTurnUUID ||
		strings.EqualFold(strings.TrimSpace(in.TurnID), preMeta.LastTurnID) ||
		strings.EqualFold(strings.TrimSpace(in.RawClientTurnID), preMeta.LastTurnID)
	if !turnMatches {
		return prevTurn, "", ""
	}
	if in.SynthesizedTurnUUID {
		in.TurnID = preMeta.LastTurnID
		if !in.IsSubagent {
			in.RootTurnID = cmp.Or(preMeta.LastRootTurnID, preMeta.LastTurnID)
		} else if in.RootTurnID == "" {
			in.RootTurnID = preMeta.LastRootTurnID
		}
		// [P0] F-01: Unconditionally restore LastParentTurnID so Step 2+ keeps exact Step 1 lineage.
		in.ParentTurnID = preMeta.LastParentTurnID
	}
	effPrev := prevTurn
	if effPrev == nil && preMeta.LastFinalThreadID != "" {
		lin := NewResponseLineage(
			cmp.Or(logicalInput, preMeta.LastFinalThreadID),
			preMeta.LastFinalThreadID,
			cmp.Or(preMeta.LastSessionID, preMeta.LastFinalThreadID),
			preMeta.LastTurnID,
			cmp.Or(preMeta.LastRootTurnID, preMeta.LastTurnID),
			preMeta.LastParentTurnID,
			preMeta.TurnState,
			false,
		)
		effPrev = &lin
	}
	return effPrev, preMeta.LastParentThread, preMeta.LastSubagent
}

func (m *Manager) resolveAccountPools(ctx context.Context, accountID int64, kPool string, prefetchedRaw []byte, params PoolResolveParams) PoolDecision {
	if accountID <= 0 || (params.Cfg.SessionPoolSize == 0 && params.Cfg.TurnPoolSize == 0) {
		var tmp AccountPoolState
		d, _ := tmp.Resolve(params)
		return d
	}
	baseRaw := prefetchedRaw
	if len(baseRaw) == 0 {
		baseRaw, _ = m.store.PeekL1(kPool)
	}
	var l1State AccountPoolState
	if len(baseRaw) > 0 {
		_ = json.Unmarshal(baseRaw, &l1State)
	}
	satisfiedFromL1 := l1State.CanSatisfyFromL1(params)
	if satisfiedFromL1 {
		decision, dirty := l1State.Resolve(params)
		if !dirty || m.store.Host() == nil || m.store.Host().KV() == nil {
			m.store.PutL1AndClearDirty(kPool, l1State.MarshalBounded(), TTLPool)
			return decision
		}
	}
	if m.store.Host() == nil || m.store.Host().KV() == nil {
		decision, _ := l1State.Resolve(params)
		m.store.PutL1AndClearDirty(kPool, l1State.MarshalBounded(), TTLPool)
		return decision
	}

	var lastDecision PoolDecision
	committedState, committed, casErr := kvstore.CASUpdateJSON(ctx, m.store, kPool, TTLPool, kvstore.CASOptions[AccountPoolState]{
		InitialKnown:    true,
		InitialRaw:      baseRaw,
		BroadcastEvent:  BroadcastEventPoolSlotAssigned,
		BroadcastAcctID: accountID,
		Marshal:         func(ps *AccountPoolState) ([]byte, error) { return ps.MarshalBounded(), nil },
		BroadcastPayload: func(ps *AccountPoolState) []byte {
			if lastDecision.SessionSlotNew || lastDecision.TurnSlotNew || lastDecision.ClaimedFirstTurn || !satisfiedFromL1 {
				return ps.MarshalBounded()
			}
			return nil
		},
	}, func(ps *AccountPoolState, _ bool) (bool, error) {
		d, dirty := ps.Resolve(params)
		lastDecision = d
		return dirty, nil
	})
	// [P2] F-11: On CAS retry exhaustion, borrow read-only directly from authoritative committedState!
	if !committed && errors.Is(casErr, kvstore.ErrCASExhausted) {
		return committedState.BorrowReadOnlyOnContention(params)
	}
	return lastDecision
}
