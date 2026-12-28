package gateway

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/core"
	"github.com/king-ly01/lyon-core/internal/crypto/secretbox"
	"github.com/king-ly01/lyon-core/internal/pluginbus"
	"github.com/king-ly01/lyon-core/internal/plugins/exechost/tunnel"
	"github.com/king-ly01/lyon-core/internal/plugins/llm/openai"
	"github.com/king-ly01/lyon-core/internal/seams"
)

// Config configures the full ControlPlane process (:8080 Public REST/SSE, :8081 Internal AI/WebSearch,
// :9090 gRPC WorkspaceTunnelServer, :9091 gRPC TunnelRelayServer).
type Config struct {
	PublicAddr           string // default ":8080"; set "disabled" to skip binding
	InternalAIAddr       string // default ":8081"; set "disabled" to skip binding
	TunnelGRPCAddr       string // default ":9090"; set "disabled" to skip binding
	RelayGRPCAddr        string // default ":9091"; set "disabled" to skip binding
	SelfRelayAddr        string // advertised in Redis rt:ws:tunnel:{wid}
	TunnelEndpoint       string // external tunnel endpoint returned by /v1/workspaces/local/pair
	PluginsDir           string // plugins/ directory containing index.yaml
	WebDir               string // optional static SPA directory served on :8080
	CORSAllowedOrigins   []string
	InternalToken        string
	MaxBotsPerSession    int
	SSEPollInterval      time.Duration
	SSEKeepaliveInterval time.Duration
	AllowUnpairedForTest bool

	Repo             seams.Repository
	Auth             seams.AuthAndRBAC
	Cache            seams.CacheAndSignal
	Artifacts        seams.ArtifactStore
	Models           seams.ModelProvider
	WebSearch        seams.WebSearchProvider
	CloudProvisioner seams.WorkspaceProvisioner
	Policy           seams.PolicyAndApproval
	Audit            seams.AuditSink
	SecretBox        *secretbox.Box
	Hub              *tunnel.Hub // optional; created automatically with callbacks if nil
}

// ControlPlane owns and wires the 4 listeners of the lyon-core Control Plane.
type ControlPlane struct {
	cfg            Config
	Public         *PublicServer
	InternalAI     *InternalAIServer
	Hub            *tunnel.Hub
	PluginRegistry *pluginbus.Registry

	mu          sync.Mutex
	started     bool
	syncCancel  context.CancelFunc
	publicSrv   *http.Server
	internalSrv *http.Server
	tunnelGRPC  *grpc.Server
	relayGRPC   *grpc.Server

	publicAddr     string
	internalAIAddr string
	tunnelGRPCAddr string
	relayGRPCAddr  string

	wg sync.WaitGroup
}

// WakeCloudForTool uses the same account lock as the HTTP wake endpoint.
func (cp *ControlPlane) WakeCloudForTool(ctx context.Context, userID, sessionID string) (*seams.Workspace, error) {
	s := cp.Public
	if s.cloudProvisioner == nil {
		return nil, seams.ErrWorkspaceOffline
	}
	ws, err := func() (*seams.Workspace, error) {
		defer s.lockAccount(userID)()
		return s.ensureCloudWorkspaceRunning(ctx, userID, sessionID, "", "")
	}()
	if err != nil {
		return nil, err
	}
	// Provisioning can return CREATING before Hands has paired with a hub.
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for !s.workspaceOnline(ws.WorkspaceID) {
		if cp.cfg.Cache != nil {
			if route, err := cp.cfg.Cache.GetRoute(ctx, tunnel.RouteKey(ws.WorkspaceID)); err == nil && route != "" && route != cp.cfg.SelfRelayAddr {
				break
			}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-tick.C:
		}
	}
	ws.Status = "RUNNING"
	return ws, nil
}

// NewControlPlane constructs and wires PublicServer, InternalAIServer, and Tunnel Hub.
func NewControlPlane(cfg Config) *ControlPlane {
	if cfg.PublicAddr == "" {
		cfg.PublicAddr = ":8080"
	}
	if cfg.InternalAIAddr == "" {
		cfg.InternalAIAddr = ":8081"
	}
	if cfg.TunnelGRPCAddr == "" {
		cfg.TunnelGRPCAddr = ":9090"
	}
	if cfg.RelayGRPCAddr == "" {
		cfg.RelayGRPCAddr = ":9091"
	}

	auditSink := cfg.Audit
	if auditSink == nil {
		auditSink = cfg.Repo
	}

	sbox := cfg.SecretBox
	if sbox == nil {
		sbox = resolveGatewaySecretBox()
	}

	modelsProv := cfg.Models
	if _, alreadyReloadable := modelsProv.(seams.ReloadableModelProvider); !alreadyReloadable && cfg.Repo != nil {
		modelsProv = openai.NewDynamicRegistry(modelsProv, cfg.Repo, sbox, cfg.Cache)
	}

	pluginReg := pluginbus.NewRegistry(cfg.Repo, cfg.Cache)

	pub := NewPublicServer(PublicConfig{
		Repo:                 cfg.Repo,
		Auth:                 cfg.Auth,
		Cache:                cfg.Cache,
		Hub:                  cfg.Hub,
		Artifacts:            cfg.Artifacts,
		Models:               modelsProv,
		CloudProvisioner:     cfg.CloudProvisioner,
		Policy:               cfg.Policy,
		SecretBox:            sbox,
		PluginRegistry:       pluginReg,
		PluginsDir:           cfg.PluginsDir,
		WebDir:               cfg.WebDir,
		CORSAllowedOrigins:   cfg.CORSAllowedOrigins,
		TunnelEndpoint:       cfg.TunnelEndpoint,
		MaxBotsPerSession:    cfg.MaxBotsPerSession,
		SSEPollInterval:      cfg.SSEPollInterval,
		SSEKeepaliveInterval: cfg.SSEKeepaliveInterval,
	})

	hub := cfg.Hub
	if hub == nil {
		hub = tunnel.NewHub(tunnel.Config{
			SelfRelayAddr:        cfg.SelfRelayAddr,
			InternalToken:        cfg.InternalToken,
			Cache:                cfg.Cache,
			Callbacks:            pub.TunnelCallbacks(),
			AllowUnpairedForTest: cfg.AllowUnpairedForTest,
		})
	}
	pub.SetHub(hub)

	cp := &ControlPlane{
		cfg:            cfg,
		Public:         pub,
		Hub:            hub,
		PluginRegistry: pluginReg,
	}
	cp.InternalAI = NewInternalAIServer(InternalAIConfig{
		WakeCloud:      cp.WakeCloudForTool,
		Models:         modelsProv,
		WebSearch:      cfg.WebSearch,
		Repo:           cfg.Repo,
		Cache:          cfg.Cache,
		SecretBox:      sbox,
		InternalToken:  cfg.InternalToken,
		Audit:          auditSink,
		PluginRegistry: pluginReg,
	})

	return cp
}

// Start binds all enabled listeners and starts serving asynchronously until Shutdown is called.
func (cp *ControlPlane) Start(ctx context.Context) error {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	if cp.started {
		return errors.New("control plane already started")
	}
	if cp.Public != nil && cp.Public.secretBox == nil {
		return errors.New("LYON_CREDENTIAL_KEY (or Config.SecretBox) is required to start control plane outside LYON_DEV_MODE=true")
	}

	var listeners []net.Listener
	cleanupListeners := func() {
		for _, ln := range listeners {
			_ = ln.Close()
		}
	}

	// 1. :8080 Public REST + SSE HTTP server
	if isEnabledAddr(cp.cfg.PublicAddr) {
		ln, err := net.Listen("tcp", cp.cfg.PublicAddr)
		if err != nil {
			cleanupListeners()
			return fmt.Errorf("listen public %s: %w", cp.cfg.PublicAddr, err)
		}
		listeners = append(listeners, ln)
		cp.publicAddr = ln.Addr().String()
		cp.publicSrv = &http.Server{
			Handler:           cp.Public.Handler(),
			ReadHeaderTimeout: 15 * time.Second,
		}
		cp.wg.Add(1)
		go func(srv *http.Server, l net.Listener) {
			defer cp.wg.Done()
			_ = srv.Serve(l)
		}(cp.publicSrv, ln)
	}

	// 2. :8081 Internal AI Gateway & WebSearch HTTP server
	if isEnabledAddr(cp.cfg.InternalAIAddr) {
		ln, err := net.Listen("tcp", cp.cfg.InternalAIAddr)
		if err != nil {
			cleanupListeners()
			return fmt.Errorf("listen internal ai %s: %w", cp.cfg.InternalAIAddr, err)
		}
		listeners = append(listeners, ln)
		cp.internalAIAddr = ln.Addr().String()
		cp.internalSrv = &http.Server{
			Handler:           cp.InternalAI.Handler(),
			ReadHeaderTimeout: 15 * time.Second,
		}
		cp.wg.Add(1)
		go func(srv *http.Server, l net.Listener) {
			defer cp.wg.Done()
			_ = srv.Serve(l)
		}(cp.internalSrv, ln)
	}

	// 3. :9090 gRPC WorkspaceTunnelServer
	if isEnabledAddr(cp.cfg.TunnelGRPCAddr) {
		ln, err := net.Listen("tcp", cp.cfg.TunnelGRPCAddr)
		if err != nil {
			cleanupListeners()
			return fmt.Errorf("listen tunnel grpc %s: %w", cp.cfg.TunnelGRPCAddr, err)
		}
		listeners = append(listeners, ln)
		cp.tunnelGRPCAddr = ln.Addr().String()
		cp.tunnelGRPC = grpc.NewServer(handsv1.ServerOptionForceCodec())
		handsv1.RegisterWorkspaceTunnelServer(cp.tunnelGRPC, cp.Hub)
		cp.wg.Add(1)
		go func(srv *grpc.Server, l net.Listener) {
			defer cp.wg.Done()
			_ = srv.Serve(l)
		}(cp.tunnelGRPC, ln)
	}

	// 4. :9091 gRPC TunnelRelayServer
	if isEnabledAddr(cp.cfg.RelayGRPCAddr) {
		ln, err := net.Listen("tcp", cp.cfg.RelayGRPCAddr)
		if err != nil {
			cleanupListeners()
			return fmt.Errorf("listen relay grpc %s: %w", cp.cfg.RelayGRPCAddr, err)
		}
		listeners = append(listeners, ln)
		cp.relayGRPCAddr = ln.Addr().String()
		relayOpts := []grpc.ServerOption{handsv1.ServerOptionForceCodec()}
		relayOpts = append(relayOpts, cp.Hub.RelayServerOptions()...)
		cp.relayGRPC = grpc.NewServer(relayOpts...)
		handsv1.RegisterTunnelRelayServer(cp.relayGRPC, cp.Hub)
		cp.wg.Add(1)
		go func(srv *grpc.Server, l net.Listener) {
			defer cp.wg.Done()
			_ = srv.Serve(l)
		}(cp.relayGRPC, ln)
	}

	syncCtx, syncCancel := context.WithCancel(context.Background())
	cp.syncCancel = syncCancel
	if cp.Public != nil && cp.Public.repo != nil {
		delivery := core.WebhookDelivery{Repo: cp.Public.repo}
		if cp.Public.secretBox != nil {
			delivery.Decrypt = cp.Public.secretBox.Decrypt
		}
		cp.wg.Add(1)
		go func() { defer cp.wg.Done(); delivery.Run(syncCtx) }()
	}
	if cp.PluginRegistry != nil {
		cp.PluginRegistry.StartSyncLoop(syncCtx, 3*time.Second)
	}

	cp.started = true
	return nil
}

// Shutdown gracefully stops all HTTP and gRPC servers and closes the Tunnel Hub.
func (cp *ControlPlane) Shutdown(ctx context.Context) error {
	cp.mu.Lock()
	if !cp.started {
		cp.mu.Unlock()
		if cp.Hub != nil {
			return cp.Hub.Close()
		}
		return nil
	}
	pubSrv := cp.publicSrv
	intSrv := cp.internalSrv
	tunGRPC := cp.tunnelGRPC
	relGRPC := cp.relayGRPC
	syncCancel := cp.syncCancel
	cp.syncCancel = nil
	cp.started = false
	cp.mu.Unlock()

	if syncCancel != nil {
		syncCancel()
	}

	var errs []error
	if cp.Public != nil {
		cp.Public.BeginShutdown()
	}
	if pubSrv != nil {
		if err := pubSrv.Shutdown(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	if intSrv != nil {
		if err := intSrv.Shutdown(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	if cp.InternalAI != nil {
		if err := cp.InternalAI.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if cp.Hub != nil {
		if err := cp.Hub.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	stopGRPC(ctx, tunGRPC)
	stopGRPC(ctx, relGRPC)

	done := make(chan struct{})
	go func() {
		cp.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		errs = append(errs, ctx.Err())
	}
	return errors.Join(errs...)
}

// PublicAddr returns the bound address of the :8080 public HTTP server.
func (cp *ControlPlane) PublicAddr() string {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return cp.publicAddr
}

// InternalAIAddr returns the bound address of the :8081 internal AI HTTP server.
func (cp *ControlPlane) InternalAIAddr() string {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return cp.internalAIAddr
}

// TunnelGRPCAddr returns the bound address of the :9090 gRPC WorkspaceTunnelServer.
func (cp *ControlPlane) TunnelGRPCAddr() string {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return cp.tunnelGRPCAddr
}

// RelayGRPCAddr returns the bound address of the :9091 gRPC TunnelRelayServer.
func (cp *ControlPlane) RelayGRPCAddr() string {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return cp.relayGRPCAddr
}

func resolveGatewaySecretBox() *secretbox.Box {
	if master := strings.TrimSpace(os.Getenv("LYON_CREDENTIAL_KEY")); master != "" {
		box, _ := secretbox.New(master)
		return box
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv("LYON_DEV_MODE")), "true") {
		slog.Warn("LYON_DEV_MODE=true: using insecure development credential master key fallback; never use in production")
		box, _ := secretbox.New("lyon-dev-credential-master-key")
		return box
	}
	return nil
}

func isEnabledAddr(addr string) bool {
	trimmed := strings.TrimSpace(addr)
	return trimmed != "" && !strings.EqualFold(trimmed, "disabled")
}

func stopGRPC(ctx context.Context, srv *grpc.Server) {
	if srv == nil {
		return
	}
	stopped := make(chan struct{})
	go func() {
		srv.GracefulStop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-ctx.Done():
		srv.Stop()
	}
}
