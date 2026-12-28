package tunnel

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/desktopconfig"
	"github.com/king-ly01/lyon-core/internal/seams"
)

const (
	defaultRouteTTL            = 30 * time.Second
	defaultPairTokenTTL        = 120 * time.Second
	defaultWorkspaceAuthTTL    = 30 * 24 * time.Hour
	defaultPingInterval        = 10 * time.Second
	defaultHTTPPollWait        = 20 * time.Second
	defaultPeerIdleTTL         = 10 * time.Minute
	defaultPeerCleanupInterval = 60 * time.Second

	// InternalTokenMetadataKey is the gRPC metadata key carrying INTERNAL_AI_TOKEN on :9091 TunnelRelay.
	InternalTokenMetadataKey = "x-lyon-internal-token"
)

// RouteKey returns the Redis routing key for a workspace tunnel.
func RouteKey(workspaceID string) string {
	return "rt:ws:tunnel:" + workspaceID
}

func wsAuthKey(workspaceID string) string {
	return "rt:ws:auth:" + workspaceID
}

func wsAuthTokenKey(tokenHash string) string {
	return "rt:ws:authtok:" + tokenHash
}

func hashTunnelToken(tok string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(tok)))
	return hex.EncodeToString(sum[:])
}

// workspaceAuthInfo persists post-pair workspace tunnel identity across rolling upgrades.
type workspaceAuthInfo struct {
	TokenHash   string `json:"token_hash"`
	WorkspaceID string `json:"workspace_id"`
	UserID      string `json:"user_id"`
	SessionID   string `json:"session_id"`
}

// PairTokenInfo holds server-authoritative identity bound to a short-lived pair token.
type PairTokenInfo struct {
	Token       string
	WorkspaceID string
	UserID      string
	SessionID   string
	ExpiresAt   time.Time
}

// KeepaliveServerOptions returns gRPC server keepalive options matching ws-daemon's
// client keepalive parameters (15s ping / 5s timeout, PermitWithoutStream: true).
func KeepaliveServerOptions() []grpc.ServerOption {
	return []grpc.ServerOption{
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{
			MinTime:             10 * time.Second,
			PermitWithoutStream: true,
		}),
		grpc.KeepaliveParams(keepalive.ServerParameters{
			Time:    30 * time.Second,
			Timeout: 10 * time.Second,
		}),
	}
}

// ConnectedWorkspace summarizes a currently connected ws-daemon.
type ConnectedWorkspace struct {
	WorkspaceID      string
	UserID           string
	SessionID        string
	Mode             string
	OSArch           string
	RootHint         string
	Caps             []string
	PresenceToken    string
	LastAckedStepIDs []string
	ConnectedAt      time.Time
}

// Callbacks lets Control Plane subscribe to asynchronous daemon lifecycle & telemetry events.
type Callbacks struct {
	OnHello            func(ws ConnectedWorkspace)
	OnDisconnect       func(workspaceID string)
	OnWithdrawPresence func(workspaceID string, evt *handsv1.WithdrawPresenceEvt)
	OnOutput           func(workspaceID string, evt *handsv1.OutputEvent)
	OnMcpCatalog       func(workspaceID string, evt *handsv1.McpCatalogEvt)
	OnFsChanged        func(workspaceID string, evt *handsv1.FsChangedEvt)
	OnUploadReq        func(workspaceID string, req *handsv1.RequestUploadGrant)
}

type pendingCall struct {
	reply   chan *handsv1.DaemonFrame
	ctx     context.Context
	claimed bool
}

type connectedDaemon struct {
	desktop   desktopState
	info      ConnectedWorkspace
	ctrlCh    chan *handsv1.HostFrame // Priority 0: Cancel / Ping
	normalCh  chan *handsv1.HostFrame // Priority 1: normal work
	done      chan struct{}
	closeOnce sync.Once
	mu        sync.Mutex
	pending   map[uint64]*pendingCall
	lastSeen  atomic.Int64
	isHTTP    bool
}

func newConnectedDaemon(info ConnectedWorkspace, isHTTP bool) *connectedDaemon {
	d := &connectedDaemon{
		info:     info,
		ctrlCh:   make(chan *handsv1.HostFrame, 64),
		normalCh: make(chan *handsv1.HostFrame, 256),
		done:     make(chan struct{}),
		pending:  make(map[uint64]*pendingCall),
		isHTTP:   isHTTP,
	}
	d.lastSeen.Store(time.Now().UnixNano())
	return d
}

func (d *connectedDaemon) close() {
	d.closeOnce.Do(func() {
		close(d.done)
		d.mu.Lock()
		for id, ch := range d.pending {
			close(ch.reply)
			delete(d.pending, id)
		}
		d.mu.Unlock()
	})
}

func (d *connectedDaemon) enqueue(ctx context.Context, frame *handsv1.HostFrame) error {
	ch := d.normalCh
	if frame.Priority == handsv1.PriorityControl || frame.Cancel != nil || frame.Ping != nil || frame.RetireApproval != nil {
		ch = d.ctrlCh
	}
	select {
	case <-d.done:
		return seams.ErrWorkspaceOfflinePreDispatch
	case <-ctx.Done():
		return ctx.Err()
	case ch <- frame:
		return nil
	}
}

func (d *connectedDaemon) nextFrame(ctx context.Context) (*handsv1.HostFrame, error) {
	for {
		f, err := d.dequeue(ctx)
		if err != nil || !modelDesktop(f.Desktop) {
			return f, err
		}
		// Claim this request generation atomically with respect to cancellation.
		// Missing pending entries are tombstones, never work for the next lease.
		d.mu.Lock()
		call := d.pending[f.ReqID]
		claim := call != nil && call.ctx.Err() == nil
		if claim {
			call.claimed = true
		}
		d.mu.Unlock()
		if claim {
			return f, nil
		}
	}
}

func modelDesktop(r *handsv1.DesktopReq) bool {
	return r != nil && (r.Op == "action" || r.Op == "screenshot")
}

func (d *connectedDaemon) dequeue(ctx context.Context) (*handsv1.HostFrame, error) {
	// Strict Priority 0 preemption: always drain ctrlCh before normalCh.
	select {
	case f := <-d.ctrlCh:
		return f, nil
	default:
	}
	select {
	case <-d.done:
		return nil, seams.ErrWorkspaceOffline
	case <-ctx.Done():
		return nil, ctx.Err()
	case f := <-d.ctrlCh:
		return f, nil
	case f := <-d.normalCh:
		return f, nil
	}
}

func (d *connectedDaemon) dispatch(ctx context.Context, reqID uint64, frame *handsv1.HostFrame) (*handsv1.DaemonFrame, error) {
	var finishAction func()
	if r := frame.Desktop; r != nil {
		if !desktopconfig.Enabled() || d.info.Mode != "CLOUD" || r.Op == "attach" {
			return nil, seams.ErrForbidden
		}
		if modelDesktop(r) {
			end, err := d.beginAction(ctx, r.BotID)
			if err != nil {
				return nil, err
			}
			finishAction = end
		}
	}
	// Check the actual connection even if a daemon reconnected after enumeration.
	if frame.WorkspacePkg != nil && d.info.Mode != "CLOUD" {
		return nil, seams.ErrForbidden
	}
	if frame.McpProxy != nil && frame.McpProxy.RequiredPlacement == "CLOUD_WORKSPACE" && d.info.Mode != "CLOUD" {
		return nil, fmt.Errorf("%w: CLOUD_WORKSPACE MCP requires a CLOUD daemon, connected mode is %q", seams.ErrForbidden, d.info.Mode)
	}
	cp := *frame
	cp.ReqID = reqID
	respCh := make(chan *handsv1.DaemonFrame, 1)
	call := &pendingCall{reply: respCh, ctx: ctx}
	defer func() {
		if finishAction != nil {
			finishAction()
		}
	}()

	d.mu.Lock()
	select {
	case <-d.done:
		d.mu.Unlock()
		return nil, seams.ErrWorkspaceOfflinePreDispatch
	default:
	}
	d.pending[reqID] = call
	d.mu.Unlock()

	cleanup := func() {
		d.mu.Lock()
		delete(d.pending, reqID)
		d.mu.Unlock()
	}
	defer func() {
		if cleanup != nil {
			cleanup()
		}
	}()

	if err := d.enqueue(ctx, &cp); err != nil {
		return nil, err
	}

	select {
	case <-ctx.Done():
		if finishAction != nil {
			d.mu.Lock()
			claimed := call.claimed
			if !claimed {
				delete(d.pending, reqID)
			}
			d.mu.Unlock()
			// Once claimed, only completion or stream teardown can release
			// the fence. close() closes every pending reply on disconnect.
			if claimed {
				go func(remove, end func()) { <-respCh; remove(); end() }(cleanup, finishAction)
				cleanup, finishAction = nil, nil
			}
		}
		return nil, ctx.Err()
	case <-d.done:
		return nil, seams.ErrWorkspaceOffline
	case resp, ok := <-respCh:
		if !ok || resp == nil {
			return nil, seams.ErrWorkspaceOffline
		}
		return resp, nil
	}
}

func (d *connectedDaemon) deliverResponse(frame *handsv1.DaemonFrame) bool {
	if frame == nil || frame.ReqID == 0 {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	ch, ok := d.pending[frame.ReqID]
	if !ok {
		return false
	}
	select {
	case ch.reply <- frame:
	default:
	}
	return true
}

// Config configures a Control Plane Tunnel Hub.
type Config struct {
	SelfRelayAddr        string // e.g. "10.42.0.5:9091" or pod DNS:9091
	InternalToken        string // shared INTERNAL_AI_TOKEN for :9091 TunnelRelay gRPC auth
	Cache                seams.CacheAndSignal
	RouteTTL             time.Duration
	PingInterval         time.Duration
	Callbacks            Callbacks
	PeerIdleTTL          time.Duration
	PeerCleanupInterval  time.Duration
	AllowUnpairedForTest bool
}

type peerConnEntry struct {
	cc       *grpc.ClientConn
	lastUsed time.Time
	viewers  int
}

// Hub implements handsv1.WorkspaceTunnelServer (:9090), handsv1.TunnelRelayServer (:9091),
// seams.ExecHost, and HTTP tunnel fallback endpoints for HTTP-only Ingress environments.
type Hub struct {
	selfRelayAddr       string
	internalToken       string
	cache               seams.CacheAndSignal
	routeTTL            time.Duration
	pingInterval        time.Duration
	peerIdleTTL         time.Duration
	peerCleanupInterval time.Duration
	callbacks           Callbacks
	allowUnpaired       bool
	now                 func() time.Time

	reqSeq atomic.Uint64

	mu      sync.RWMutex
	daemons map[string]*connectedDaemon

	tokenMu sync.RWMutex
	tokens  map[string]PairTokenInfo
	wsAuth  map[string]workspaceAuthInfo

	peerMu      sync.Mutex
	peers       map[string]*peerConnEntry
	cleanupOnce sync.Once
	closeOnce   sync.Once
	closeCh     chan struct{}
	cleanupWG   sync.WaitGroup
}

var (
	_ handsv1.WorkspaceTunnelServer = (*Hub)(nil)
	_ handsv1.TunnelRelayServer     = (*Hub)(nil)
	_ seams.ExecHost                = (*Hub)(nil)
)

// NewHub creates a new Tunnel Hub.
func NewHub(cfg Config) *Hub {
	if cfg.RouteTTL <= 0 {
		cfg.RouteTTL = defaultRouteTTL
	}
	if cfg.PingInterval <= 0 {
		cfg.PingInterval = defaultPingInterval
	}
	if cfg.PeerIdleTTL <= 0 {
		cfg.PeerIdleTTL = defaultPeerIdleTTL
	}
	if cfg.PeerCleanupInterval <= 0 {
		cfg.PeerCleanupInterval = defaultPeerCleanupInterval
	}
	return &Hub{
		selfRelayAddr:       strings.TrimSpace(cfg.SelfRelayAddr),
		internalToken:       strings.TrimSpace(cfg.InternalToken),
		cache:               cfg.Cache,
		routeTTL:            cfg.RouteTTL,
		pingInterval:        cfg.PingInterval,
		peerIdleTTL:         cfg.PeerIdleTTL,
		peerCleanupInterval: cfg.PeerCleanupInterval,
		callbacks:           cfg.Callbacks,
		allowUnpaired:       cfg.AllowUnpairedForTest,
		now:                 time.Now,
		daemons:             make(map[string]*connectedDaemon),
		tokens:              make(map[string]PairTokenInfo),
		wsAuth:              make(map[string]workspaceAuthInfo),
		peers:               make(map[string]*peerConnEntry),
		closeCh:             make(chan struct{}),
	}
}

// RelayServerOptions returns gRPC server options enforcing shared-token authentication
// on :9091 TunnelRelayServer unary and streaming RPCs.
func (h *Hub) RelayServerOptions() []grpc.ServerOption {
	return RelayAuthServerOptions(h.internalToken)
}

// RelayAuthServerOptions builds fail-closed gRPC interceptors checking x-lyon-internal-token metadata
// whenever internalToken is non-empty (and rejecting unauthenticated calls if configured empty).
func RelayAuthServerOptions(internalToken string) []grpc.ServerOption {
	tok := strings.TrimSpace(internalToken)
	validate := func(ctx context.Context) error {
		if tok == "" {
			return status.Error(codes.Unauthenticated, "internal relay token not configured")
		}
		md, ok := metadata.FromIncomingContext(ctx)
		if !ok {
			return status.Error(codes.Unauthenticated, "missing internal relay metadata")
		}
		vals := md.Get(InternalTokenMetadataKey)
		if len(vals) == 0 {
			return status.Error(codes.Unauthenticated, "missing internal relay token")
		}
		got := strings.TrimSpace(vals[0])
		if len(got) != len(tok) || subtle.ConstantTimeCompare([]byte(got), []byte(tok)) != 1 {
			return status.Error(codes.Unauthenticated, "invalid internal relay token")
		}
		return nil
	}
	return []grpc.ServerOption{
		grpc.UnaryInterceptor(func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
			if err := validate(ctx); err != nil {
				return nil, err
			}
			return handler(ctx, req)
		}),
		grpc.StreamInterceptor(func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
			if err := validate(ss.Context()); err != nil {
				return err
			}
			return handler(srv, ss)
		}),
	}
}

// Close disconnects local daemons and closes peer TunnelRelay gRPC connections.
func (h *Hub) Close() error {
	h.closeOnce.Do(func() {
		if h.closeCh != nil {
			close(h.closeCh)
		}
	})
	h.cleanupWG.Wait()

	h.mu.Lock()
	for id, d := range h.daemons {
		d.close()
		delete(h.daemons, id)
	}
	h.mu.Unlock()

	h.peerMu.Lock()
	toClose := make([]*grpc.ClientConn, 0, len(h.peers))
	for addr, entry := range h.peers {
		if entry != nil && entry.cc != nil {
			toClose = append(toClose, entry.cc)
		}
		delete(h.peers, addr)
	}
	h.peerMu.Unlock()
	for _, cc := range toClose {
		_ = cc.Close()
	}
	return nil
}

// IssuePairToken registers a short-lived pair token (default 120s) binding workspace_id, user_id, and session_id.
func (h *Hub) IssuePairToken(workspaceID, userID, sessionID string, ttl time.Duration) string {
	if ttl <= 0 {
		ttl = defaultPairTokenTTL
	}
	var rnd [24]byte
	_, _ = rand.Read(rnd[:])
	tok := "pair_" + hex.EncodeToString(rnd[:])
	info := PairTokenInfo{
		Token:       tok,
		WorkspaceID: workspaceID,
		UserID:      userID,
		SessionID:   sessionID,
		ExpiresAt:   time.Now().Add(ttl),
	}
	h.tokenMu.Lock()
	h.tokens[tok] = info
	h.tokenMu.Unlock()
	if h.cache != nil {
		if raw, err := json.Marshal(info); err == nil {
			_ = h.cache.SetRoute(context.Background(), "rt:ws:pair:"+tok, string(raw), ttl)
		}
	}
	return tok
}

// VerifyPairToken validates the pair token and returns server-authoritative PairTokenInfo.
func (h *Hub) VerifyPairToken(token, workspaceID string) (PairTokenInfo, error) {
	if token == "" {
		return PairTokenInfo{}, seams.ErrForbidden
	}
	h.tokenMu.RLock()
	info, ok := h.tokens[token]
	h.tokenMu.RUnlock()
	if !ok && h.cache != nil {
		if raw, err := h.cache.GetRoute(context.Background(), "rt:ws:pair:"+token); err == nil && raw != "" {
			var remote PairTokenInfo
			if json.Unmarshal([]byte(raw), &remote) == nil && remote.Token == token {
				info = remote
				ok = true
			}
		}
	}
	if !ok {
		return PairTokenInfo{}, seams.ErrForbidden
	}
	if time.Now().After(info.ExpiresAt) {
		h.tokenMu.Lock()
		delete(h.tokens, token)
		h.tokenMu.Unlock()
		return PairTokenInfo{}, seams.ErrForbidden
	}
	if workspaceID != "" && info.WorkspaceID != "" && info.WorkspaceID != workspaceID {
		return PairTokenInfo{}, seams.ErrForbidden
	}
	return info, nil
}

// GetConnectedWorkspace returns info for a locally connected workspace daemon if present.
func (h *Hub) GetConnectedWorkspace(workspaceID string) (ConnectedWorkspace, bool) {
	h.mu.RLock()
	d, ok := h.daemons[workspaceID]
	h.mu.RUnlock()
	if !ok {
		return ConnectedWorkspace{}, false
	}
	return d.info, true
}

func (h *Hub) getLocalDaemon(workspaceID string) *connectedDaemon {
	h.mu.RLock()
	d := h.daemons[workspaceID]
	h.mu.RUnlock()
	return d
}

func (h *Hub) registerDaemon(d *connectedDaemon) {
	h.mu.Lock()
	if prev, ok := h.daemons[d.info.WorkspaceID]; ok && prev != d {
		prev.close()
	}
	h.daemons[d.info.WorkspaceID] = d
	h.mu.Unlock()
}

func (h *Hub) unregisterDaemon(d *connectedDaemon) {
	h.mu.Lock()
	removed := false
	if cur, ok := h.daemons[d.info.WorkspaceID]; ok && cur == d {
		delete(h.daemons, d.info.WorkspaceID)
		removed = true
	}
	h.mu.Unlock()
	d.close()

	if removed {
		if h.cache != nil && h.selfRelayAddr != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			if cur, err := h.cache.GetRoute(ctx, RouteKey(d.info.WorkspaceID)); err == nil && cur == h.selfRelayAddr {
				if deleter, ok := h.cache.(interface {
					DeleteRoute(context.Context, string) error
				}); ok {
					_ = deleter.DeleteRoute(ctx, RouteKey(d.info.WorkspaceID))
				}
			}
			cancel()
		}
		if h.callbacks.OnDisconnect != nil {
			h.callbacks.OnDisconnect(d.info.WorkspaceID)
		}
	}
}

func (h *Hub) refreshRoute(ctx context.Context, workspaceID string) {
	if h.cache == nil || h.selfRelayAddr == "" || workspaceID == "" {
		return
	}
	_ = h.cache.SetRoute(ctx, RouteKey(workspaceID), h.selfRelayAddr, h.routeTTL)
}

func (h *Hub) handleDaemonFrame(ctx context.Context, d *connectedDaemon, frame *handsv1.DaemonFrame) bool {
	d.lastSeen.Store(time.Now().UnixNano())
	if frame.WithdrawPresence != nil {
		evt := frame.WithdrawPresence
		// Ignore stale withdrawals from an older presence token if both sides supplied tokens.
		if d.info.PresenceToken != "" && evt.PresenceToken != "" && d.info.PresenceToken != evt.PresenceToken {
			return false
		}
		if h.callbacks.OnWithdrawPresence != nil {
			h.callbacks.OnWithdrawPresence(d.info.WorkspaceID, evt)
		}
		h.unregisterDaemon(d)
		return true
	}
	if frame.Pong != nil {
		h.refreshRoute(ctx, d.info.WorkspaceID)
	}
	if frame.Result != nil || frame.Error != nil {
		d.deliverResponse(frame)
	}
	if frame.Output != nil && h.callbacks.OnOutput != nil {
		h.callbacks.OnOutput(d.info.WorkspaceID, frame.Output)
	}
	if frame.McpCatalog != nil && h.callbacks.OnMcpCatalog != nil {
		h.callbacks.OnMcpCatalog(d.info.WorkspaceID, frame.McpCatalog)
	}
	if frame.FsChanged != nil && h.callbacks.OnFsChanged != nil {
		h.callbacks.OnFsChanged(d.info.WorkspaceID, frame.FsChanged)
	}
	if frame.UploadReq != nil && h.callbacks.OnUploadReq != nil {
		h.callbacks.OnUploadReq(d.info.WorkspaceID, frame.UploadReq)
	}
	return false
}

func (h *Hub) deleteRoute(key string) {
	if h.cache == nil || key == "" {
		return
	}
	if deleter, ok := h.cache.(interface {
		DeleteRoute(context.Context, string) error
	}); ok {
		_ = deleter.DeleteRoute(context.Background(), key)
	}
}

func (h *Hub) consumePairToken(token string) {
	tok := strings.TrimSpace(token)
	if tok == "" {
		return
	}
	h.tokenMu.Lock()
	delete(h.tokens, tok)
	h.tokenMu.Unlock()
	h.deleteRoute("rt:ws:pair:" + tok)
}

func (h *Hub) persistWorkspaceAuth(info PairTokenInfo, token string) {
	wsID := strings.TrimSpace(info.WorkspaceID)
	tokHash := hashTunnelToken(token)
	if wsID == "" || tokHash == "" {
		return
	}
	rec := workspaceAuthInfo{
		TokenHash:   tokHash,
		WorkspaceID: wsID,
		UserID:      info.UserID,
		SessionID:   info.SessionID,
	}

	var prevHash string
	h.tokenMu.Lock()
	if prev, ok := h.wsAuth[wsID]; ok && prev.TokenHash != tokHash {
		prevHash = prev.TokenHash
	}
	h.wsAuth[wsID] = rec
	h.tokenMu.Unlock()

	if h.cache != nil {
		if prevHash == "" {
			if raw, err := h.cache.GetRoute(context.Background(), wsAuthKey(wsID)); err == nil && raw != "" {
				var remote workspaceAuthInfo
				if json.Unmarshal([]byte(raw), &remote) == nil && remote.TokenHash != "" && remote.TokenHash != tokHash {
					prevHash = remote.TokenHash
				}
			}
		}
		if raw, err := json.Marshal(rec); err == nil {
			_ = h.cache.SetRoute(context.Background(), wsAuthKey(wsID), string(raw), defaultWorkspaceAuthTTL)
			_ = h.cache.SetRoute(context.Background(), wsAuthTokenKey(tokHash), string(raw), defaultWorkspaceAuthTTL)
		}
		if prevHash != "" {
			h.deleteRoute(wsAuthTokenKey(prevHash))
		}
	}
}

func (h *Hub) verifyWorkspaceAuth(token, workspaceID string) (PairTokenInfo, error) {
	if strings.TrimSpace(token) == "" {
		return PairTokenInfo{}, seams.ErrForbidden
	}
	gotHash := hashTunnelToken(token)
	wsID := strings.TrimSpace(workspaceID)

	var (
		rec workspaceAuthInfo
		ok  bool
	)
	if h.cache != nil {
		// Multi-replica authority: when Redis/cache is configured, always verify against cache
		// first so revocations on any peer Control Plane replica take effect immediately.
		if wsID != "" {
			raw, err := h.cache.GetRoute(context.Background(), wsAuthKey(wsID))
			if err != nil || raw == "" {
				h.tokenMu.Lock()
				delete(h.wsAuth, wsID)
				h.tokenMu.Unlock()
				return PairTokenInfo{}, seams.ErrForbidden
			}
			var remote workspaceAuthInfo
			if json.Unmarshal([]byte(raw), &remote) == nil && remote.WorkspaceID == wsID {
				rec = remote
				ok = true
			}
		} else {
			raw, err := h.cache.GetRoute(context.Background(), wsAuthTokenKey(gotHash))
			if err != nil || raw == "" {
				h.tokenMu.Lock()
				for id, candidate := range h.wsAuth {
					if candidate.TokenHash == gotHash {
						delete(h.wsAuth, id)
					}
				}
				h.tokenMu.Unlock()
				return PairTokenInfo{}, seams.ErrForbidden
			}
			var remote workspaceAuthInfo
			if json.Unmarshal([]byte(raw), &remote) == nil && remote.WorkspaceID != "" {
				// Confirm workspace-level auth record also still exists and matches token hash.
				if wsRaw, wErr := h.cache.GetRoute(context.Background(), wsAuthKey(remote.WorkspaceID)); wErr == nil && wsRaw != "" {
					var wsRec workspaceAuthInfo
					if json.Unmarshal([]byte(wsRaw), &wsRec) == nil &&
						len(wsRec.TokenHash) == len(gotHash) &&
						subtle.ConstantTimeCompare([]byte(wsRec.TokenHash), []byte(gotHash)) == 1 {
						rec = wsRec
						ok = true
					}
				}
			}
		}
	} else {
		// Standalone mode (no shared cache): local wsAuth map is authoritative.
		if wsID != "" {
			h.tokenMu.RLock()
			rec, ok = h.wsAuth[wsID]
			h.tokenMu.RUnlock()
		} else {
			h.tokenMu.RLock()
			for _, candidate := range h.wsAuth {
				if len(candidate.TokenHash) == len(gotHash) && subtle.ConstantTimeCompare([]byte(candidate.TokenHash), []byte(gotHash)) == 1 {
					rec = candidate
					ok = true
					break
				}
			}
			h.tokenMu.RUnlock()
		}
	}

	if !ok || len(rec.TokenHash) != len(gotHash) || subtle.ConstantTimeCompare([]byte(rec.TokenHash), []byte(gotHash)) != 1 {
		return PairTokenInfo{}, seams.ErrForbidden
	}
	if wsID != "" && rec.WorkspaceID != wsID {
		return PairTokenInfo{}, seams.ErrForbidden
	}

	info := PairTokenInfo{
		Token:       token,
		WorkspaceID: rec.WorkspaceID,
		UserID:      rec.UserID,
		SessionID:   rec.SessionID,
	}
	// Refresh local cache and Redis TTL so active daemons never expire across rolling upgrades.
	h.persistWorkspaceAuth(info, token)
	return info, nil
}

// RevokeWorkspaceAuth removes persisted post-pair reconnect credentials for workspaceID.
func (h *Hub) RevokeWorkspaceAuth(workspaceID string) {
	wsID := strings.TrimSpace(workspaceID)
	if wsID == "" {
		return
	}
	h.tokenMu.Lock()
	prev, ok := h.wsAuth[wsID]
	delete(h.wsAuth, wsID)
	h.tokenMu.Unlock()

	prevHash := ""
	if ok {
		prevHash = prev.TokenHash
	}
	if h.cache != nil {
		if prevHash == "" {
			if raw, err := h.cache.GetRoute(context.Background(), wsAuthKey(wsID)); err == nil && raw != "" {
				var remote workspaceAuthInfo
				if json.Unmarshal([]byte(raw), &remote) == nil {
					prevHash = remote.TokenHash
				}
			}
		}
		h.deleteRoute(wsAuthKey(wsID))
		if prevHash != "" {
			h.deleteRoute(wsAuthTokenKey(prevHash))
		}
	}
}

func (h *Hub) authenticateHello(hello *handsv1.Hello) (ConnectedWorkspace, error) {
	if hello == nil {
		return ConnectedWorkspace{}, seams.ErrForbidden
	}
	var wsID, userID, sessID string
	if info, err := h.VerifyPairToken(hello.PairToken, hello.WorkspaceID); err == nil {
		// Server-side PairTokenInfo is strictly authoritative (ignores untrusted daemon claims).
		wsID = info.WorkspaceID
		if wsID == "" {
			wsID = hello.WorkspaceID
		}
		userID = info.UserID
		sessID = info.SessionID
		// Promote successful first handshake to persistent post-pair workspace tunnel auth
		// and consume the one-time initial pair token so all subsequent reconnects flow
		// through verifyWorkspaceAuth (honoring multi-replica RevokeWorkspaceAuth immediately).
		info.WorkspaceID = wsID
		h.persistWorkspaceAuth(info, hello.PairToken)
		h.consumePairToken(hello.PairToken)
	} else if info, err := h.verifyWorkspaceAuth(hello.PairToken, hello.WorkspaceID); err == nil {
		wsID = info.WorkspaceID
		userID = info.UserID
		sessID = info.SessionID
	} else if h.allowUnpaired && hello.WorkspaceID != "" {
		wsID = hello.WorkspaceID
	} else {
		return ConnectedWorkspace{}, seams.ErrForbidden
	}
	if wsID == "" {
		return ConnectedWorkspace{}, seams.ErrForbidden
	}
	return ConnectedWorkspace{
		WorkspaceID:      wsID,
		UserID:           userID,
		SessionID:        sessID,
		Mode:             hello.Mode,
		OSArch:           hello.OSArch,
		RootHint:         hello.RootHint,
		Caps:             append([]string(nil), hello.Caps...),
		PresenceToken:    hello.PresenceToken,
		LastAckedStepIDs: append([]string(nil), hello.LastAckedStepIDs...),
		ConnectedAt:      time.Now().UTC(),
	}, nil
}

// --- handsv1.WorkspaceTunnelServer (:9090) ---

// Connect handles reverse gRPC bidirectional streams from cloud & local ws-daemon instances.
func (h *Hub) Connect(stream handsv1.WorkspaceTunnelConnectServer) error {
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	wsInfo, err := h.authenticateHello(first.Hello)
	if err != nil {
		return err
	}

	d := newConnectedDaemon(wsInfo, false)
	h.registerDaemon(d)
	defer h.unregisterDaemon(d)

	ctx := stream.Context()
	h.refreshRoute(ctx, wsInfo.WorkspaceID)
	if h.callbacks.OnHello != nil {
		h.callbacks.OnHello(wsInfo)
	}

	// Dedicated heartbeat goroutine: keeps Redis rt:ws:tunnel:{wid} alive even when workspace is idle!
	go func() {
		ticker := time.NewTicker(h.pingInterval)
		defer ticker.Stop()
		for {
			select {
			case <-d.done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				h.refreshRoute(ctx, wsInfo.WorkspaceID)
				_ = d.enqueue(ctx, &handsv1.HostFrame{
					Priority: handsv1.PriorityControl,
					Ping:     &handsv1.Ping{UnixMs: time.Now().UnixMilli()},
				})
			}
		}
	}()

	// Dedicated writer goroutine draining Priority-0 control frames before normal frames.
	writeErrCh := make(chan error, 1)
	go func() {
		for {
			frame, err := d.nextFrame(ctx)
			if err != nil {
				writeErrCh <- err
				return
			}
			if err := stream.Send(frame); err != nil {
				writeErrCh <- err
				return
			}
		}
	}()

	for {
		frame, err := stream.Recv()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if withdrawn := h.handleDaemonFrame(ctx, d, frame); withdrawn {
			return nil
		}
	}
}

// --- handsv1.TunnelRelayServer (:9091 Cross-Pod Forward) ---

// Forward receives relayed HostFrames from peer Control Plane replicas and dispatches them
// to the locally connected ws-daemon.
func (h *Hub) Forward(stream handsv1.TunnelRelayForwardServer) error {
	ctx := stream.Context()
	for {
		frame, err := stream.Recv()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		origReqID := frame.ReqID
		d := h.getLocalDaemon(frame.WorkspaceID)
		if d == nil {
			if sendErr := stream.Send(&handsv1.DaemonFrame{
				ReqID: origReqID,
				Error: &handsv1.ErrorFrame{
					Code:    "WORKSPACE_OFFLINE_PRE_DISPATCH",
					Message: "workspace not connected to target control plane replica",
				},
			}); sendErr != nil {
				return sendErr
			}
			continue
		}

		localReqID := h.reqSeq.Add(1)
		resp, err := d.dispatch(ctx, localReqID, frame)
		if err != nil {
			errCode := "RELAY_ERROR"
			if errors.Is(err, seams.ErrWorkspaceOfflinePreDispatch) {
				errCode = "WORKSPACE_OFFLINE_PRE_DISPATCH"
			} else if errors.Is(err, seams.ErrWorkspaceOffline) {
				errCode = "WORKSPACE_OFFLINE"
			}
			if sendErr := stream.Send(&handsv1.DaemonFrame{
				ReqID: origReqID,
				Error: &handsv1.ErrorFrame{Code: errCode, Message: err.Error()},
			}); sendErr != nil {
				return sendErr
			}
			continue
		}
		out := *resp
		out.ReqID = origReqID
		if err := stream.Send(&out); err != nil {
			return err
		}
	}
}

// --- seams.ExecHost ---

// Call dispatches frame to workspaceID (either locally connected or relayed via :9091 TunnelRelay).
func (h *Hub) Call(ctx context.Context, workspaceID string, frame *handsv1.HostFrame) (*seams.DaemonResult, error) {
	if frame == nil {
		return nil, errors.New("host frame is nil")
	}
	cp := *frame
	cp.WorkspaceID = workspaceID

	var daemonResp *handsv1.DaemonFrame
	var err error
	if d := h.getLocalDaemon(workspaceID); d != nil {
		reqID := h.reqSeq.Add(1)
		daemonResp, err = d.dispatch(ctx, reqID, &cp)
	} else {
		daemonResp, err = h.relayToPeer(ctx, workspaceID, &cp)
	}
	if err != nil {
		return nil, err
	}
	return daemonFrameToResult(daemonResp)
}

// QueryStep probes ws-daemon's 24h local step ledger for UNKNOWN reconciliation (D5).
func (h *Hub) QueryStep(ctx context.Context, workspaceID, threadID string, leaseEpoch int64, stepID string) (*seams.StepProbeResult, error) {
	res, err := h.Call(ctx, workspaceID, &handsv1.HostFrame{
		StepID:      stepID,
		Priority:    handsv1.PriorityNormal,
		ThreadID:    threadID,
		LeaseEpoch:  leaseEpoch,
		WorkspaceID: workspaceID,
		QueryStep:   &handsv1.QueryStepReq{TargetStepID: stepID},
	})
	if err != nil {
		return nil, err
	}
	status := res.Status
	if status == "" && res.ErrorCode == "NOT_FOUND" {
		status = "NOT_FOUND"
	}
	return &seams.StepProbeResult{
		Status:       status,
		ExitCode:     res.ExitCode,
		RemoteHandle: res.RemoteHandle,
		OutputOffset: res.OutputOffset,
		ArtifactID:   res.ArtifactID,
		PayloadJSON:  res.PayloadJSON,
	}, nil
}

// Cancel sends a Priority-0 CancelRequest to terminate a specific (threadID, stepID) process tree.
func (h *Hub) Cancel(ctx context.Context, workspaceID, threadID, stepID string) error {
	_, err := h.Call(ctx, workspaceID, &handsv1.HostFrame{
		StepID:      stepID,
		Priority:    handsv1.PriorityControl,
		ThreadID:    threadID,
		WorkspaceID: workspaceID,
		Cancel: &handsv1.CancelRequest{
			TargetThreadID: threadID,
			TargetStepID:   stepID,
			Reason:         "cancelled",
		},
	})
	return err
}

// RetireApproval sends a Priority-0 RetireApprovalReq to revoke an approval_id or standing rule on the daemon.
func (h *Hub) RetireApproval(ctx context.Context, workspaceID, approvalID, reason string) error {
	_, err := h.Call(ctx, workspaceID, &handsv1.HostFrame{
		Priority:    handsv1.PriorityControl,
		WorkspaceID: workspaceID,
		RetireApproval: &handsv1.RetireApprovalReq{
			ApprovalID: approvalID,
			Reason:     reason,
		},
	})
	return err
}

func isDeadPeerErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.EOF) {
		return true
	}
	switch status.Code(err) {
	case codes.Unavailable, codes.DeadlineExceeded:
		return true
	default:
		return false
	}
}

func (h *Hub) evictPeerConn(peerAddr string, cc *grpc.ClientConn) {
	if peerAddr == "" || cc == nil {
		return
	}
	var closeTarget *grpc.ClientConn
	h.peerMu.Lock()
	if entry, ok := h.peers[peerAddr]; ok && entry != nil && entry.cc == cc {
		delete(h.peers, peerAddr)
		closeTarget = entry.cc
	}
	h.peerMu.Unlock()
	if closeTarget != nil {
		_ = closeTarget.Close()
	}
}

func (h *Hub) evictDeadPeers() int {
	now := time.Now()
	if h.now != nil {
		now = h.now()
	}
	var toClose []*grpc.ClientConn
	h.peerMu.Lock()
	for addr, entry := range h.peers {
		if entry == nil || entry.cc == nil {
			delete(h.peers, addr)
			continue
		}
		state := entry.cc.GetState()
		stale := entry.viewers == 0 && h.peerIdleTTL > 0 && !entry.lastUsed.IsZero() && now.Sub(entry.lastUsed) >= h.peerIdleTTL
		if state == connectivity.TransientFailure || state == connectivity.Shutdown || stale {
			delete(h.peers, addr)
			toClose = append(toClose, entry.cc)
		}
	}
	h.peerMu.Unlock()
	for _, cc := range toClose {
		_ = cc.Close()
	}
	return len(toClose)
}

func (h *Hub) ensurePeerCleanupLoop() {
	h.cleanupOnce.Do(func() {
		interval := h.peerCleanupInterval
		if interval <= 0 {
			interval = defaultPeerCleanupInterval
		}
		h.cleanupWG.Add(1)
		go func() {
			defer h.cleanupWG.Done()
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			for {
				select {
				case <-h.closeCh:
					return
				case <-ticker.C:
					h.evictDeadPeers()
				}
			}
		}()
	})
}

func (h *Hub) relayPeer(ctx context.Context, workspaceID string) (string, *grpc.ClientConn, error) {
	if h.cache == nil {
		return "", nil, seams.ErrWorkspaceOfflinePreDispatch
	}
	peerAddr, err := h.cache.GetRoute(ctx, RouteKey(workspaceID))
	if err != nil && !errors.Is(err, seams.ErrNotFound) {
		return "", nil, err
	}
	if peerAddr == "" || peerAddr == h.selfRelayAddr {
		return "", nil, seams.ErrWorkspaceOfflinePreDispatch
	}
	cc, err := h.getPeerConn(peerAddr)
	if err != nil {
		return "", nil, fmt.Errorf("dial tunnel relay %s: %w", peerAddr, err)
	}
	return peerAddr, cc, nil
}

func (h *Hub) relayContext(ctx context.Context) context.Context {
	if h.internalToken != "" {
		return metadata.AppendToOutgoingContext(ctx, InternalTokenMetadataKey, h.internalToken)
	}
	return ctx
}

func (h *Hub) relayToPeer(ctx context.Context, workspaceID string, frame *handsv1.HostFrame) (*handsv1.DaemonFrame, error) {
	peerAddr, cc, err := h.relayPeer(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	client := handsv1.NewTunnelRelayClient(cc)
	stream, err := client.Forward(h.relayContext(ctx))
	if err != nil {
		if isDeadPeerErr(err) {
			h.evictPeerConn(peerAddr, cc)
		}
		return nil, fmt.Errorf("open relay stream to %s: %w", peerAddr, err)
	}
	defer func() { _ = stream.CloseSend() }()

	cp := *frame
	cp.ReqID = h.reqSeq.Add(1)
	if err := stream.Send(&cp); err != nil {
		if isDeadPeerErr(err) {
			h.evictPeerConn(peerAddr, cc)
		}
		return nil, fmt.Errorf("relay send to %s: %w", peerAddr, err)
	}
	resp, err := stream.Recv()
	if err != nil {
		if isDeadPeerErr(err) {
			h.evictPeerConn(peerAddr, cc)
		}
		return nil, fmt.Errorf("relay recv from %s: %w", peerAddr, err)
	}
	return resp, nil
}

func (h *Hub) getPeerConn(addr string) (*grpc.ClientConn, error) {
	now := time.Now()
	if h.now != nil {
		now = h.now()
	}
	h.peerMu.Lock()
	defer h.peerMu.Unlock()
	if entry, ok := h.peers[addr]; ok && entry != nil && entry.cc != nil {
		state := entry.cc.GetState()
		if state != connectivity.Shutdown && state != connectivity.TransientFailure {
			entry.lastUsed = now
			return entry.cc, nil
		}
		dead := entry.cc
		delete(h.peers, addr)
		go func() { _ = dead.Close() }()
	}
	cc, err := grpc.NewClient(addr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(handsv1.CallOptionForceCodec()),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{
			Time:                15 * time.Second,
			Timeout:             5 * time.Second,
			PermitWithoutStream: true,
		}),
	)
	if err != nil {
		return nil, err
	}
	h.peers[addr] = &peerConnEntry{cc: cc, lastUsed: now}
	h.ensurePeerCleanupLoop()
	return cc, nil
}

func daemonFrameToResult(frame *handsv1.DaemonFrame) (*seams.DaemonResult, error) {
	if frame == nil {
		return nil, seams.ErrWorkspaceOffline
	}
	if frame.Error != nil {
		if frame.Error.Code == "WORKSPACE_OFFLINE_PRE_DISPATCH" {
			return nil, seams.ErrWorkspaceOfflinePreDispatch
		}
		if frame.Error.Code == "WORKSPACE_OFFLINE" {
			return nil, seams.ErrWorkspaceOffline
		}
		return &seams.DaemonResult{
			Status:       "FAILED",
			ErrorCode:    frame.Error.Code,
			ErrorMessage: frame.Error.Message,
		}, nil
	}
	if frame.Result != nil {
		return &seams.DaemonResult{
			ExitCode:     frame.Result.ExitCode,
			Status:       frame.Result.Status,
			RemoteHandle: frame.Result.RemoteHandle,
			OutputOffset: frame.Result.OutputOffset,
			ETag:         frame.Result.ETag,
			ArtifactID:   frame.Result.ArtifactID,
			PayloadJSON:  frame.Result.PayloadJSON,
			CwdState:     frame.Result.CwdState,
		}, nil
	}
	return &seams.DaemonResult{Status: "COMPLETED"}, nil
}

// --- HTTP Tunnel Fallback (for HTTP-only Ingress environments such as radar-k3d :18240) ---

func (h *Hub) ensureHTTPDaemon(r *http.Request) (*connectedDaemon, error) {
	wsID := strings.TrimSpace(r.Header.Get("X-Workspace-ID"))
	if wsID == "" {
		wsID = strings.TrimSpace(r.URL.Query().Get("workspace_id"))
	}
	token := strings.TrimSpace(r.Header.Get("X-Pair-Token"))
	if token == "" {
		token = strings.TrimSpace(r.URL.Query().Get("pair_token"))
	}
	mode := strings.TrimSpace(r.Header.Get("X-Workspace-Mode"))
	if mode == "" {
		mode = "LOCAL"
	}

	wsInfo, err := h.authenticateHello(&handsv1.Hello{
		WorkspaceID: wsID,
		PairToken:   token,
		Mode:        mode,
		OSArch:      r.Header.Get("X-OS-Arch"),
		RootHint:    r.Header.Get("X-Root-Hint"),
	})
	if err != nil {
		return nil, err
	}

	h.mu.Lock()
	d, ok := h.daemons[wsInfo.WorkspaceID]
	if !ok || !d.isHTTP {
		if ok {
			d.close()
		}
		d = newConnectedDaemon(wsInfo, true)
		h.daemons[wsInfo.WorkspaceID] = d
		h.mu.Unlock()
		h.refreshRoute(r.Context(), wsInfo.WorkspaceID)
		if h.callbacks.OnHello != nil {
			h.callbacks.OnHello(wsInfo)
		}
		return d, nil
	}
	h.mu.Unlock()
	h.refreshRoute(r.Context(), wsInfo.WorkspaceID)
	return d, nil
}

// ServeHTTPTunnel serves an NDJSON HostFrame stream (GET) or accepts DaemonFrame replies (POST),
// enabling ws-daemon to connect cleanly through HTTP-only Ingress.
func (h *Hub) ServeHTTPTunnel(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		h.ServeHTTPReply(w, r)
	case http.MethodGet:
		if r.URL.Query().Get("mode") == "poll" || strings.HasSuffix(r.URL.Path, "/poll") {
			h.ServeHTTPPoll(w, r)
			return
		}
		d, err := h.ensureHTTPDaemon(r)
		if err != nil {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		defer h.unregisterDaemon(d)

		w.Header().Set("Content-Type", "application/x-ndjson")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)
		if fl != nil {
			fl.Flush()
		}

		ctx := r.Context()
		enc := json.NewEncoder(w)
		ticker := time.NewTicker(h.pingInterval)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-d.done:
				return
			case <-ticker.C:
				h.refreshRoute(ctx, d.info.WorkspaceID)
				if err := enc.Encode(&handsv1.HostFrame{
					Priority: handsv1.PriorityControl,
					Ping:     &handsv1.Ping{UnixMs: time.Now().UnixMilli()},
				}); err != nil {
					return
				}
				if fl != nil {
					fl.Flush()
				}
			default:
				waitCtx, cancel := context.WithTimeout(ctx, time.Second)
				frame, err := d.nextFrame(waitCtx)
				cancel()
				if err != nil {
					if errors.Is(err, context.DeadlineExceeded) {
						continue
					}
					return
				}
				if err := enc.Encode(frame); err != nil {
					return
				}
				if fl != nil {
					fl.Flush()
				}
			}
		}
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// ServeHTTPPoll handles GET /v1/tunnel/poll long-polling for a single HostFrame (204 on idle timeout).
func (h *Hub) ServeHTTPPoll(w http.ResponseWriter, r *http.Request) {
	d, err := h.ensureHTTPDaemon(r)
	if err != nil {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	wait := defaultHTTPPollWait
	if ms := r.URL.Query().Get("wait_ms"); ms != "" {
		if parsed, pErr := time.ParseDuration(ms + "ms"); pErr == nil && parsed > 0 && parsed <= 30*time.Second {
			wait = parsed
		}
	}
	pollCtx, cancel := context.WithTimeout(r.Context(), wait)
	defer cancel()

	frame, err := d.nextFrame(pollCtx)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.Error(w, err.Error(), http.StatusGone)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(frame)
}

// ServeHTTPReply handles POST /v1/tunnel/reply for ws-daemon to return DaemonFrames over HTTP.
func (h *Hub) ServeHTTPReply(w http.ResponseWriter, r *http.Request) {
	d, err := h.ensureHTTPDaemon(r)
	if err != nil {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	var frame handsv1.DaemonFrame
	if err := json.NewDecoder(io.LimitReader(r.Body, 4*1024*1024)).Decode(&frame); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	h.handleDaemonFrame(r.Context(), d, &frame)
	w.WriteHeader(http.StatusAccepted)
}
