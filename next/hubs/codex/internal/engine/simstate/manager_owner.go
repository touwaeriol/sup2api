package simstate

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"
)

// PrecheckRequestFull checks cross-account ownership across the primary session key (`UUID` or `ck_<32hex>`),
// parent thread UUID, and forked-from thread UUID while fetching WebSocket `previous_response_id` lineage
// in a single batched `GetMany` read. Only `kMain` claims ownership; `kParent` and `kFork` are read-only.
func (m *Manager) PrecheckRequestFull(
	ctx context.Context,
	accountID int64,
	clientOwnerKey, rawParentUUID, rawForkedUUID, previousResponseID string,
) (bool, *ResponseLineage) {
	return m.PrecheckRequestFullScoped(ctx, accountID, "", clientOwnerKey, rawParentUUID, rawForkedUUID, previousResponseID)
}

// PrecheckRequestFullScoped executes PrecheckRequestFull while enforcing CallerScope isolation
// on the fetched previous_response_id ResponseLineage when both lineage and callerScope are non-empty.
func (m *Manager) PrecheckRequestFullScoped(
	ctx context.Context,
	accountID int64,
	callerScope, clientOwnerKey, rawParentUUID, rawForkedUUID, previousResponseID string,
) (bool, *ResponseLineage) {
	if accountID <= 0 {
		return false, nil
	}
	kMain, kParent, kFork := distinctOwnerKeys(clientOwnerKey, rawParentUUID, rawForkedUUID)
	var kPrev string
	if prev := strings.TrimSpace(previousResponseID); prev != "" {
		kPrev = KeyResponseLineage(accountID, prev)
	}
	if kMain == "" && kParent == "" && kFork == "" && kPrev == "" {
		return false, nil
	}
	keys := make([]string, 0, 4)
	ttls := make(map[string]time.Duration, 4)
	for _, k := range []string{kMain, kParent, kFork} {
		if k != "" {
			keys, ttls[k] = append(keys, k), TTLThreadOwner
		}
	}
	if kPrev != "" {
		keys, ttls[kPrev] = append(keys, kPrev), TTLResponseLineage
	}
	fetched := m.store.GetMany(ctx, keys, ttls)

	var failover bool
	if kMain != "" && m.claimThreadOwner(ctx, kMain, accountID, fetched[kMain]) {
		failover = true
	}
	if kParent != "" && isOwnedByOtherAccount(fetched[kParent], accountID) {
		failover = true
	}
	if kFork != "" && isOwnedByOtherAccount(fetched[kFork], accountID) {
		failover = true
	}
	var prevLin *ResponseLineage
	if kPrev != "" && len(fetched[kPrev]) > 0 {
		var lin ResponseLineage
		if json.Unmarshal(fetched[kPrev], &lin) == nil && lin.ThreadID != "" && callerScopeAllows(lin.CallerScope, callerScope) {
			prevLin = &lin
		}
	}
	return failover, prevLin
}

func distinctOwnerKeys(mainRaw, parentRaw, forkRaw string) (kMain, kParent, kFork string) {
	kMain, _ = KeyThreadOwner(mainRaw)
	if kp, ok := KeyThreadOwner(parentRaw); ok && kp != kMain {
		kParent = kp
	}
	if kf, ok := KeyThreadOwner(forkRaw); ok && kf != kMain && kf != kParent {
		kFork = kf
	}
	return kMain, kParent, kFork
}

func isOwnedByOtherAccount(raw []byte, accountID int64) bool {
	if len(raw) == 0 || accountID <= 0 {
		return false
	}
	ownerID, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	return err == nil && ownerID > 0 && ownerID != accountID
}

func (m *Manager) claimThreadOwner(ctx context.Context, kOwner string, accountID int64, prefetched []byte) bool {
	if kOwner == "" || accountID <= 0 {
		return false
	}
	if len(prefetched) > 0 {
		if ownerID, err := strconv.ParseInt(strings.TrimSpace(string(prefetched)), 10, 64); err == nil && ownerID > 0 {
			return ownerID != accountID
		}
	}
	acctBytes := []byte(strconv.FormatInt(accountID, 10))
	raw, swapped, err := m.store.ClaimOrUpdateRawCASWithInitial(ctx, kOwner, TTLThreadOwner, len(prefetched) == 0, nil, func(cur []byte) ([]byte, bool, bool) {
		if len(cur) > 0 {
			return nil, false, true
		}
		return acctBytes, false, false
	})
	if err != nil || swapped || len(raw) == 0 {
		return false
	}
	m.store.PutL1AndClearDirty(kOwner, raw, TTLThreadOwner)
	ownerID, perr := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	return perr == nil && ownerID > 0 && ownerID != accountID
}

// PurgeAccountRuntimeState deletes cli:pool:<acct>, cli:enc:<acct>, cli:ws:<acct>,
// all cli:cookies:<acct>:*, and all thr:meta:<acct>:*, thr:rs:<acct>:*, thr:init:<acct>:*,
// resp:<acct>:* keys from backend KV, local L1, and in-memory overlays, broadcasting
// cluster-wide eviction ([P1] F-07 & A1).
func (m *Manager) PurgeAccountRuntimeState(ctx context.Context, accountID int64) {
	m.purgeAccountKeys(ctx, accountID, true)
}

// PurgeAccountPersonaSessionState deletes cli:pool:<acct>, cli:ws:<acct>, all cli:cookies:<acct>:*,
// and all thr:meta:<acct>:*, thr:rs:<acct>:*, thr:init:<acct>:*, resp:<acct>:* keys across local L1,
// backend KV, and cluster broadcasts, while preserving cli:enc:<acct> and hotEnc so existing
// encrypted reasoning blocks remain valid across OS/client persona rotations.
func (m *Manager) PurgeAccountPersonaSessionState(ctx context.Context, accountID int64) {
	m.purgeAccountKeys(ctx, accountID, false)
}

func (m *Manager) purgeAccountKeys(ctx context.Context, accountID int64, includeEnc bool) {
	if accountID <= 0 {
		return
	}
	if includeEnc {
		m.ClearAccountHotEnc(accountID)
	}
	m.ClearAccountLocalWSState(accountID)
	kPool := KeyPool(accountID)
	kEnc := KeyAccountEncRing(accountID)
	kWS := KeyWSLeases(accountID)
	cookiePrefix := KeyCookiesAccountPrefix(accountID)
	metaPrefix := KeyThreadMetaAccountPrefix(accountID)
	rsPrefix := KeyReasoningCacheAccountPrefix(accountID)
	initPrefix := KeyThreadInitAccountPrefix(accountID)
	respPrefix := KeyResponseLineageAccountPrefix(accountID)

	keysToDelete := map[string]bool{kPool: true, kWS: true}
	if includeEnc {
		keysToDelete[kEnc] = true
	}
	for _, pfx := range []string{cookiePrefix, metaPrefix, rsPrefix, initPrefix, respPrefix} {
		m.collectPrefixKeysForPurge(ctx, pfx, keysToDelete)
	}
	delSlice := make([]string, 0, len(keysToDelete))
	for k := range keysToDelete {
		delSlice = append(delSlice, k)
	}
	slices.Sort(delSlice)
	_ = m.store.DeleteNow(ctx, delSlice...)
	for _, k := range delSlice {
		m.publishPurgedAccountKey(ctx, accountID, k, kPool, kEnc, kWS, cookiePrefix)
	}
}

func (m *Manager) collectPrefixKeysForPurge(ctx context.Context, prefix string, dst map[string]bool) {
	for _, k := range m.store.ListL1KeysWithPrefix(prefix) {
		dst[k] = true
	}
	if backendKeys, err := m.store.ListKeysAll(ctx, prefix, 0); err == nil {
		for _, k := range backendKeys {
			dst[k] = true
		}
	}
}

func (m *Manager) publishPurgedAccountKey(ctx context.Context, accountID int64, k, kPool, kEnc, kWS, cookiePrefix string) {
	switch {
	case k == kPool:
		m.store.PublishState(ctx, BroadcastEventPoolSlotAssigned, accountID, k, nil, 0, 0)
	case k == kEnc:
		m.store.PublishState(ctx, BroadcastEventAccountEncSync, accountID, k, nil, 0, 0)
	case k == kWS:
		m.store.PublishState(ctx, BroadcastEventWSLeaseSync, accountID, k, nil, 0, 0)
	case strings.HasPrefix(k, cookiePrefix):
		m.store.PublishState(ctx, BroadcastEventCookiesUpdated, accountID, k, nil, 0, 0)
	default:
		m.store.PublishState(ctx, BroadcastEventThreadStateSync, accountID, k, nil, 0, 0)
	}
}

// DiscoverAccountThreadMetaKeys lists all thr:meta:<acct>:* keys across backend KV and local L1
// without any artificial page cap ([P2] F-12).
func (m *Manager) DiscoverAccountThreadMetaKeys(ctx context.Context, accountID int64) []string {
	if accountID <= 0 {
		return nil
	}
	prefix := KeyThreadMetaAccountPrefix(accountID)
	seen := make(map[string]bool)
	for _, k := range m.store.ListL1KeysWithPrefix(prefix) {
		seen[k] = true
	}
	if keys, err := m.store.ListKeysAll(ctx, prefix, 0); err == nil {
		for _, k := range keys {
			seen[k] = true
		}
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
