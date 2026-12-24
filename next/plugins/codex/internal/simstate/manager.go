package simstate

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/kvstore"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// Config configures a distributed simstate Manager.
type Config struct {
	Store       *kvstore.Store
	Host        pluginsdk.Host
	Clock       func() time.Time
	NodeID      string
	ChatGPTBase string
}

// PrepareTurnContext carries optional model, transport, cookie, and continuation context
// for Manager.PrepareTurnState without any OAuth token or client persona fields.
type PrepareTurnContext struct {
	ProxyURL                  string
	TelemetryEnabled          bool
	Ephemeral                 bool
	SessionTTLMinutes         int
	ThreadOnlyPrev            bool
	LogicalSessionID          string
	IsPrewarm                 bool
	WebSocket                 bool
	WSPendingKey              string
	HistoryInit               string
	ToolOutputs               []ObservedToolOutput
	PreviousResponseID        string
	Model                     string
	ReasoningEffort           string
	ReasoningSummary          string
	ServiceTier               string
	Subagent                  string
	UserTurnDigests           []string
	PresentReasoningEncHashes []string
	TargetURL                 string
	ExistingCookie            string
	ForceSalted               bool
	OwnerPrechecked           bool
}

// PrepareInput supplies pure distributed runtime-state inputs to Manager.PrepareTurnState.
type PrepareInput struct {
	AccountID             int64
	IsProbe               bool
	SessionPoolSize       int
	TurnPoolSize          int
	TurnTTLMinutes        int
	SynthesizedThreadUUID bool
	SynthesizedTurnUUID   bool
	PreferBorrow          bool
	LogicalThreadID       string
	ClientOwnerKey        string
	RawClientThreadUUID   string
	RawClientParentUUID   string
	RawClientForkedUUID   string
	RawClientTurnID       string
	TurnID                string
	RootTurnID            string
	ParentThreadID        string
	ParentTurnID          string
	ActiveTurnAnchor      string
	IsToolContinuation    bool
	IsSubagent            bool
	WindowNumber          int
	RequestKind           string
	ThreadSource          string
	PrepareTurnContext
}

// PreparedMeta summarizes resolved thread/turn metadata for telemetry consumers.
type PreparedMeta struct {
	FinalThreadID         string
	FinalSessionID        string
	FinalTurnID           string
	LogicalThreadID       string
	EffectiveSubagent     string
	EffectiveIsSubagent   bool
	SubagentDepth         int
	MultiAgentVersion     string
	EffectiveThreadSource string
	EffectiveRequestKind  string
	AuxHelper             bool
	SupersededPending     *PendingTurnAggregate
	MultiAgentTurnKind    string
	EmitMultiAgentStart   bool
	IsFirstTurn           bool
}

// PrepareOutput holds the wire-ready runtime state produced by Manager.PrepareTurnState.
type PrepareOutput struct {
	CrossAccountFailover    bool
	PoolDecision            PoolDecision
	CookieHeader            string
	ReplayTurnState         string
	LookupPrevTurn          *ResponseLineage
	TurnHistory             []string
	MinWindowNumber         int
	LockedHistoryInit       string
	ObsHeaderValue          string
	WSObsMetaValue          string
	Meta                    PreparedMeta
	PrefetchedClientState   []byte
	ReasoningCacheChecked   bool
	ReasoningBackendFetched bool
	ReasoningIDsByEncHash   map[string]string
}

// Manager coordinates distributed client runtime state across cluster nodes
// with zero dependency on OTLP or Analytics.
type Manager struct {
	store       *kvstore.Store
	nodeID      string
	chatgptBase string
	chatgptHost string

	bgCtx        context.Context
	bgCancel     context.CancelFunc
	stopCh       chan struct{}
	stopOnce     sync.Once
	shuttingDown atomic.Bool
	hbOnce       sync.Once
	wg           sync.WaitGroup

	wsMu           sync.Mutex
	localWSLeases  map[int64]map[string]localWSConnInfo
	localWSPending map[int64][]localWSPendingEntry
	wsRespToConn   map[int64]map[string]string
	probeClock     probeTurnClock
}

// NewManager constructs a self-contained distributed state Manager.
func NewManager(cfg Config) *Manager {
	base, host := codexprim.NormalizeChatGPTBase(cfg.ChatGPTBase)
	store := cfg.Store
	if store == nil {
		store = kvstore.New(kvstore.Config{
			Host:            cfg.Host,
			Clock:           cfg.Clock,
			Namespace:       Namespace,
			BroadcastTopic:  BroadcastTopic,
			NodeID:          cfg.NodeID,
			AcceptBroadcast: AcceptBroadcast,
		})
	} else {
		store.SetAcceptBroadcast(AcceptBroadcast)
	}
	nodeID := cmp.Or(strings.TrimSpace(cfg.NodeID), store.NodeID(), "node-"+codexprim.NewUUIDv4()[:8])
	bgCtx, bgCancel := context.WithCancel(context.Background())
	return &Manager{
		store:          store,
		nodeID:         nodeID,
		chatgptBase:    base,
		chatgptHost:    host,
		bgCtx:          bgCtx,
		bgCancel:       bgCancel,
		stopCh:         make(chan struct{}),
		localWSLeases:  make(map[int64]map[string]localWSConnInfo),
		localWSPending: make(map[int64][]localWSPendingEntry),
		wsRespToConn:   make(map[int64]map[string]string),
	}
}

func (m *Manager) defaultTargetURL() string { return m.chatgptBase + "/backend-api/codex/responses" }

// Store returns the underlying distributed kvstore.Store.
func (m *Manager) Store() *kvstore.Store { return m.store }

// NodeID returns this Manager's cluster node identifier.
func (m *Manager) NodeID() string { return m.nodeID }

// ChatGPTHost returns the configured primary ChatGPT hostname.
func (m *Manager) ChatGPTHost() string { return m.chatgptHost }

// StartHeartbeat ensures the 15s WebSocket lease renewal loop is running.
func (m *Manager) StartHeartbeat() {
	if m.shuttingDown.Load() {
		return
	}
	m.hbOnce.Do(func() {
		m.wg.Add(1)
		go m.wsLeaseHeartbeatLoop()
	})
}

// PrecheckRequest checks cross-account failover ownership (`thr:owner:<key>`)
// and looks up WebSocket `previous_response_id` lineage (`resp:<acct>:<resp_id>`) in one batch read.
func (m *Manager) PrecheckRequest(ctx context.Context, accountID int64, rawClientThreadUUID, previousResponseID string) (bool, *ResponseLineage) {
	return m.PrecheckRequestFull(ctx, accountID, rawClientThreadUUID, "", "", previousResponseID)
}

// PrecheckRequestFull checks cross-account ownership across the primary session key (`UUID` or `ck_<32hex>`),
// parent thread UUID, and forked-from thread UUID while fetching WebSocket `previous_response_id` lineage
// in a single batched `GetMany` read. Only `kMain` claims ownership; `kParent` and `kFork` are read-only.
func (m *Manager) PrecheckRequestFull(
	ctx context.Context,
	accountID int64,
	clientOwnerKey, rawParentUUID, rawForkedUUID, previousResponseID string,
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
		if json.Unmarshal(fetched[kPrev], &lin) == nil && lin.ThreadID != "" {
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

// PurgeAccountRuntimeState deletes cli:pool:<acct> and all cli:cookies:<acct>:* keys
// from backend KV and local L1, broadcasting cluster-wide eviction ([P1] F-07).
func (m *Manager) PurgeAccountRuntimeState(ctx context.Context, accountID int64) {
	if accountID <= 0 {
		return
	}
	kPool := KeyPool(accountID)
	cookiePrefix := KeyCookiesAccountPrefix(accountID)
	keysToDelete := map[string]bool{kPool: true}
	for _, k := range m.store.ListL1KeysWithPrefix(cookiePrefix) {
		keysToDelete[k] = true
	}
	if backendCookies, err := m.store.ListKeysAll(ctx, cookiePrefix, 0); err == nil {
		for _, k := range backendCookies {
			keysToDelete[k] = true
		}
	}
	delSlice := make([]string, 0, len(keysToDelete))
	for k := range keysToDelete {
		delSlice = append(delSlice, k)
	}
	slices.Sort(delSlice)
	_ = m.store.DeleteNow(ctx, delSlice...)
	m.store.PublishState(ctx, BroadcastEventPoolSlotAssigned, accountID, kPool, nil, 0, 0)
	for _, k := range delSlice {
		if k != kPool {
			m.store.PublishState(ctx, BroadcastEventCookiesUpdated, accountID, k, nil, 0, 0)
		}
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

// StopBackground stops the WebSocket lease renewal loop without waiting for KV cleanup.
func (m *Manager) StopBackground() {
	m.shuttingDown.Store(true)
	m.stopOnce.Do(func() { close(m.stopCh) })
	m.bgCancel()
}

// Shutdown stops background loops and releases all local WS leases within 1.5s.
func (m *Manager) Shutdown(ctx context.Context) error {
	m.StopBackground()
	m.wg.Wait()
	if ctx == nil {
		ctx = context.Background()
	}
	cctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	m.CleanupNodeWSLeases(cctx)
	return errors.Join(nil)
}
