package bgtelemetry

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/kvstore"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/simstate"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

type accountAuthSnapshot struct {
	AccessToken      string          `json:"access_token"`
	TokenGeneration  uint64          `json:"token_gen,omitempty"`
	IssuedAtSec      int64           `json:"iat_sec,omitempty"`
	ExpiresAtSec     int64           `json:"exp_sec,omitempty"`
	SavedAtMs        int64           `json:"saved_at_ms,omitempty"`
	ChatGPTAccountID string          `json:"chatgpt_account_id,omitempty"`
	InstallationID   string          `json:"installation_id,omitempty"`
	FedRAMP          bool            `json:"fedramp,omitempty"`
	ProxyURL         string          `json:"proxy_url,omitempty"`
	ProxyFP          string          `json:"proxy_fp,omitempty"`
	Persona          persona.Persona `json:"persona"`
}

func newAccountAuthSnapshot(
	accessToken, chatgptAccountID, installID, proxyURL, proxyFP string,
	fedRAMP bool,
	p persona.Persona,
) accountAuthSnapshot {
	tok := strings.TrimSpace(accessToken)
	cleanProxy := strings.TrimSpace(proxyURL)
	p.ProxyURL = cleanProxy
	iat, exp := parseJWTClaims(tok)
	return accountAuthSnapshot{
		AccessToken: tok, IssuedAtSec: iat, ExpiresAtSec: exp,
		ChatGPTAccountID: strings.TrimSpace(chatgptAccountID),
		InstallationID:   installID, FedRAMP: fedRAMP,
		ProxyURL: cleanProxy, ProxyFP: proxyFP, Persona: p,
	}
}

func (a *accountAuthSnapshot) ensureClaims() {
	if a == nil || a.AccessToken == "" || (a.IssuedAtSec > 0 && a.ExpiresAtSec > 0) {
		return
	}
	iat, exp := parseJWTClaims(a.AccessToken)
	a.IssuedAtSec = cmp.Or(a.IssuedAtSec, iat)
	a.ExpiresAtSec = cmp.Or(a.ExpiresAtSec, exp)
}

func (a *accountAuthSnapshot) zero() {
	if a != nil {
		a.AccessToken, a.ChatGPTAccountID, a.ProxyURL, a.Persona.ProxyURL = "", "", "", ""
	}
}

func personasTelemetryEqual(a, b persona.Persona) bool {
	return a.Originator == b.Originator && a.ClientName == b.ClientName &&
		a.AppVersion == b.AppVersion && a.ClientVersion == b.ClientVersion &&
		a.UserAgent == b.UserAgent && a.RPCTransport == b.RPCTransport &&
		a.RuntimeOS == b.RuntimeOS && a.OtelOS == b.OtelOS &&
		a.OSVersion == b.OSVersion && a.Arch == b.Arch &&
		a.Terminal == b.Terminal && a.Sandbox == b.Sandbox && a.ProxyURL == b.ProxyURL
}

func parseJWTClaims(rawToken string) (iatSec, expSec int64) {
	tok := strings.TrimSpace(rawToken)
	firstDot := strings.IndexByte(tok, '.')
	if firstDot <= 0 || firstDot >= len(tok)-1 {
		return 0, 0
	}
	rest := tok[firstDot+1:]
	secondDot := strings.IndexByte(rest, '.')
	if secondDot <= 0 || strings.IndexByte(rest[secondDot+1:], '.') >= 0 {
		return 0, 0
	}
	decoded, err := base64.RawURLEncoding.DecodeString(rest[:secondDot])
	if err != nil {
		if decoded, err = base64.URLEncoding.DecodeString(rest[:secondDot]); err != nil {
			return 0, 0
		}
	}
	if len(decoded) == 0 || !gjson.ValidBytes(decoded) {
		return 0, 0
	}
	doc := gjson.ParseBytes(decoded)
	return doc.Get("iat").Int(), doc.Get("exp").Int()
}

func isJWTStrictlyOlder(inIat, inExp, refIat, refExp int64) bool {
	if inIat > 0 && refIat > 0 {
		return refIat > inIat || (refIat == inIat && inExp > 0 && refExp > 0 && refExp > inExp)
	}
	return inIat == 0 && refIat == 0 && inExp > 0 && refExp > 0 && refExp > inExp
}

func isTokenSnapshotOlder(incoming, existing accountAuthSnapshot) bool {
	if incoming.TokenGeneration > 0 && existing.TokenGeneration > 0 && incoming.TokenGeneration != existing.TokenGeneration {
		return incoming.TokenGeneration < existing.TokenGeneration
	}
	incoming.ensureClaims()
	existing.ensureClaims()
	return isJWTStrictlyOlder(incoming.IssuedAtSec, incoming.ExpiresAtSec, existing.IssuedAtSec, existing.ExpiresAtSec)
}

func tokenShortHash(tok string) string {
	if t := strings.TrimSpace(tok); t != "" {
		return codexprim.ShortSHA256Hex(t, 16)
	}
	return ""
}

func appendRetiredTokenHash(list []string, h string) []string {
	if h == "" || slices.Contains(list, h) {
		return list
	}
	list = append(list, h)
	if len(list) > MaxRetiredTokenHashes {
		list = append([]string(nil), list[len(list)-MaxRetiredTokenHashes:]...)
	}
	return list
}

type savedAuthDigest struct {
	digest    [32]byte
	savedAtMs int64
}

func authDigestOf(auth accountAuthSnapshot) ([32]byte, bool) {
	auth.SavedAtMs = 0
	b, err := json.Marshal(auth)
	if err != nil {
		return [32]byte{}, false
	}
	return sha256.Sum256(b), true
}

// AuthSync coordinates monotonic OAuth token generation tracking, BackendOnly
// cli:auth persistence, token rejection cluster aborts, and request activation.
type AuthSync struct {
	store           *kvstore.Store
	shards          *ShardBuffer
	turns           *TurnRecordStore
	sender          *AsyncSender
	owners          *OwnerSupervisor
	officialVersion string
	shuttingDown    *atomic.Bool
	ensureStarted   func()

	memoMu sync.Mutex
	memo   map[int64]savedAuthDigest

	pluginIdentMu     sync.Mutex
	pluginDefaultUA   string
	pluginDefaultOrig string
	pluginIdentSet    bool
}

func newAuthSync(
	store *kvstore.Store,
	shards *ShardBuffer,
	turns *TurnRecordStore,
	sender *AsyncSender,
	officialVersion string,
	shuttingDown *atomic.Bool,
	ensureStarted func(),
) *AuthSync {
	return &AuthSync{
		store:           store,
		shards:          shards,
		turns:           turns,
		sender:          sender,
		officialVersion: officialVersion,
		shuttingDown:    shuttingDown,
		ensureStarted:   ensureStarted,
		memo:            make(map[int64]savedAuthDigest),
	}
}

func (a *AuthSync) SetOwners(owners *OwnerSupervisor) { a.owners = owners }

func (a *AuthSync) ClearMemo(accountID int64) {
	if accountID > 0 {
		a.memoMu.Lock()
		delete(a.memo, accountID)
		a.memoMu.Unlock()
	}
}

func (a *AuthSync) ClearAllMemo() {
	a.memoMu.Lock()
	clear(a.memo)
	a.memoMu.Unlock()
}

// MutateClientState atomically mutates cli:state:<acct_id> with TokenGeneration broadcast fencing ([P1] F-03).
func (a *AuthSync) MutateClientState(ctx context.Context, accountID int64, broadcastEvent string, fn func(cur *ClientState, exists bool) bool) (ClientState, bool) {
	return a.mutateClientStateWithInitial(ctx, accountID, broadcastEvent, false, nil, fn)
}

func (a *AuthSync) mutateClientStateWithInitial(
	ctx context.Context, accountID int64, broadcastEvent string, initialKnown bool, initialRaw []byte, fn func(cur *ClientState, exists bool) bool,
) (ClientState, bool) {
	if accountID <= 0 {
		return ClientState{}, false
	}
	res, committed, err := kvstore.CASUpdateJSON(ctx, a.store, simstate.KeyClientState(accountID), simstate.TTLClientState, kvstore.CASOptions[ClientState]{
		InitialKnown: initialKnown, InitialRaw: initialRaw,
		BroadcastEvent: broadcastEvent, BroadcastAcctID: accountID,
		BroadcastRev: func(st *ClientState) uint64 { return st.TokenGeneration },
	}, func(cur *ClientState, exists bool) (bool, error) {
		return fn(cur, exists), nil
	})
	return res, err == nil && committed
}

func (a *AuthSync) shouldSaveClientAuth(accountID int64, auth accountAuthSnapshot, stateDirty bool, nowMs int64) bool {
	if accountID <= 0 || auth.AccessToken == "" {
		return false
	}
	if stateDirty {
		return true
	}
	dig, okDig := authDigestOf(auth)
	if !okDig {
		return false
	}
	a.memoMu.Lock()
	memo, ok := a.memo[accountID]
	a.memoMu.Unlock()
	return !ok || memo.digest != dig || nowMs-memo.savedAtMs >= ActiveWriteStepMs
}

func (a *AuthSync) TouchClientAuthTTL(ctx context.Context, accountID int64) {
	if accountID <= 0 {
		return
	}
	nowMs := a.store.NowMs()
	_, _, _ = kvstore.CASUpdateJSON(ctx, a.store, KeyClientAuth(accountID), TTLClientAuth, kvstore.CASOptions[accountAuthSnapshot]{
		BackendOnly: true,
	}, func(cur *accountAuthSnapshot, exists bool) (bool, error) {
		if !exists || cur.AccessToken == "" {
			return false, nil
		}
		cur.SavedAtMs = max(cur.SavedAtMs, nowMs)
		return true, nil
	})
}

func (a *AuthSync) LoadFreshClientAuth(ctx context.Context, accountID int64) (accountAuthSnapshot, bool) {
	if accountID <= 0 {
		return accountAuthSnapshot{}, false
	}
	raw, ok := a.store.ReadBackendOnly(ctx, KeyClientAuth(accountID))
	if !ok || len(raw) == 0 {
		return accountAuthSnapshot{}, false
	}
	var snap accountAuthSnapshot
	if json.Unmarshal(raw, &snap) != nil || snap.AccessToken == "" {
		return accountAuthSnapshot{}, false
	}
	snap.ensureClaims()
	snap.Persona.ProxyURL = cmp.Or(snap.Persona.ProxyURL, snap.ProxyURL)
	return snap, true
}

// DeleteClientAuth deletes cli:auth:<acct_id> under its per-key shard lock via CASDeleteIf ([P2] F-13) and broadcasts eviction.
func (a *AuthSync) DeleteClientAuth(ctx context.Context, accountID int64) {
	if accountID <= 0 {
		return
	}
	a.ClearMemo(accountID)
	k := KeyClientAuth(accountID)
	_, _ = a.store.CASDeleteIf(ctx, k, func([]byte) bool { return true })
	a.store.DeleteL1(k)
	a.store.PublishState(ctx, simstate.BroadcastEventClientStateSync, accountID, k, nil, TTLClientAuth, 0)
}

// DeleteClientAuthIfIdle conditionally deletes cli:auth:<acct_id> under its per-key shard lock via CASDeleteIf ([P2] F-13).
func (a *AuthSync) DeleteClientAuthIfIdle(ctx context.Context, accountID, idleCutoffMs int64) {
	if accountID <= 0 {
		return
	}
	k := KeyClientAuth(accountID)
	deleted, err := a.store.CASDeleteIf(ctx, k, func(raw []byte) bool {
		var cur accountAuthSnapshot
		return json.Unmarshal(raw, &cur) != nil || cur.SavedAtMs <= idleCutoffMs
	})
	if err == nil && deleted {
		a.ClearMemo(accountID)
		a.store.DeleteL1(k)
		a.store.PublishState(ctx, simstate.BroadcastEventClientStateSync, accountID, k, nil, TTLClientAuth, 0)
	}
}

// DeleteClientAuthMatchingHash conditionally deletes cli:auth:<acct_id> under its per-key shard lock via CASDeleteIf ([P2] F-13).
func (a *AuthSync) DeleteClientAuthMatchingHash(ctx context.Context, accountID int64, rejectedHash string) bool {
	if accountID <= 0 {
		return false
	}
	if rejectedHash == "" {
		a.DeleteClientAuth(ctx, accountID)
		return true
	}
	k := KeyClientAuth(accountID)
	mismatch := false
	deleted, err := a.store.CASDeleteIf(ctx, k, func(raw []byte) bool {
		var cur accountAuthSnapshot
		if json.Unmarshal(raw, &cur) == nil && cur.AccessToken != "" && tokenShortHash(cur.AccessToken) != rejectedHash {
			mismatch = true
			return false
		}
		return true
	})
	if mismatch || err != nil {
		return false
	}
	a.ClearMemo(accountID)
	a.store.DeleteL1(k)
	if deleted {
		a.store.PublishState(ctx, simstate.BroadcastEventClientStateSync, accountID, k, nil, TTLClientAuth, 0)
	}
	return true
}

func isAuthRejectedStatus(resp *pluginv1.ExecutionHTTPResponse) bool {
	return resp != nil && resp.GetStatus() == http.StatusUnauthorized
}

func (a *AuthSync) CheckAuthRejected(ctx context.Context, accountID int64, usedToken string, resp *pluginv1.ExecutionHTTPResponse) bool {
	return isAuthRejectedStatus(resp) && a.CheckTokenRejected(ctx, accountID, usedToken)
}

// PostAnalyticsEvents posts a TrackEventsRequest payload to /backend-api/codex/analytics-events/events.
func (a *AuthSync) PostAnalyticsEvents(ctx context.Context, accountID int64, auth accountAuthSnapshot, payload []byte) (*pluginv1.ExecutionHTTPResponse, error) {
	enabled, checkOK := a.sender.CheckAccountEnabled(ctx, accountID)
	if !checkOK {
		return nil, context.Canceled
	}
	if !enabled {
		if a.sender.onAccountDisabled != nil {
			a.sender.onAccountDisabled(ctx, accountID)
		}
		return nil, context.Canceled
	}
	freshAuth, ok := a.RefreshOutboundClientAuth(ctx, accountID, auth)
	if !ok {
		return nil, context.Canceled
	}
	targetURL := a.sender.ChatGPTURL("/backend-api/codex/analytics-events/events")
	h := a.sender.BuildWhamHeaders(ctx, accountID, freshAuth, targetURL, "analytics_events", true, false)
	h["content-type"] = "application/json"
	resp, err := a.sender.SendAccountRequest(ctx, &pluginv1.SendAccountRequestRequest{
		AccountId: accountID, Method: http.MethodPost, Url: targetURL,
		Headers: h, Body: payload, Background: true,
	}, 15*time.Second)
	if err == nil {
		a.CheckAuthRejected(ctx, accountID, freshAuth.AccessToken, resp)
	}
	return resp, err
}
