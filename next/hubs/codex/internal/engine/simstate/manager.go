package simstate

import (
	"cmp"
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/kvstore"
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
	ProxyURL                    string
	TelemetryEnabled            bool
	Ephemeral                   bool
	SessionTTLMinutes           int
	ThreadOnlyPrev              bool
	LogicalSessionID            string
	IsPrewarm                   bool
	WebSocket                   bool
	WSPendingKey                string
	HistoryInit                 string
	ToolOutputs                 []ObservedToolOutput
	PreviousResponseID          string
	Model                       string
	ReasoningEffort             string
	ReasoningSummary            string
	ServiceTier                 string
	Subagent                    string
	HasHistory                  bool
	UserTurnDigests             []string
	PresentReasoningEncHashes   []string
	TargetURL                   string
	ExistingCookie              string
	ForceSalted                 bool
	OwnerPrechecked             bool
	ClientPredecessorRespIDs    []string
	HasClientPredecessorRespIDs bool
	RawGuardianParentRespID     string
	CallerScope                 string `json:"caller_scope,omitempty"`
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
	ExplicitSessionAnchor bool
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
	SameTurn              bool
}

// PrepareOutput holds the wire-ready runtime state produced by Manager.PrepareTurnState.
type PrepareOutput struct {
	CrossAccountFailover      bool
	PoolDecision              PoolDecision
	CookieHeader              string
	ReplayTurnState           string
	LookupPrevTurn            *ResponseLineage
	TurnHistory               []string
	MinWindowNumber           int
	ResetWindowZero           bool
	LockedHistoryInit         string
	ObsHeaderValue            string
	WSObsMetaValue            string
	Meta                      PreparedMeta
	PrefetchedClientState     []byte
	ReasoningCacheChecked     bool
	ReasoningBackendFetched   bool
	ReasoningIDsByEncHash     map[string]string
	PredecessorResponseIDs    []string
	HasPredecessorResponseIDs bool
	GuardianParentResponseOK  bool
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
	wgMu         sync.Mutex // orders wg.Add against setting shuttingDown, so no Add races wg.Wait
	wg           sync.WaitGroup

	wsMu           sync.Mutex
	localWSLeases  map[int64]map[string]localWSConnInfo
	localWSPending map[int64][]localWSPendingEntry
	wsRespToConn   map[int64]map[string]string
	probeClock     probeTurnClock

	hotEncMu sync.RWMutex
	hotEnc   map[int64]*AccountEncRing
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
		hotEnc:         make(map[int64]*AccountEncRing),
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
		m.wgMu.Lock()
		defer m.wgMu.Unlock()
		if m.shuttingDown.Load() {
			return
		}
		m.wg.Add(1)
		go m.wsLeaseHeartbeatLoop()
	})
}

// StopBackground stops the WebSocket lease renewal loop without waiting for KV cleanup.
func (m *Manager) StopBackground() {
	m.wgMu.Lock()
	m.shuttingDown.Store(true)
	m.wgMu.Unlock()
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
	return nil
}
