package bootstrap

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/king-ly01/lyon-core/internal/core"
	"github.com/king-ly01/lyon-core/internal/crypto/secretbox"
	"github.com/king-ly01/lyon-core/internal/gateway"
	"github.com/king-ly01/lyon-core/internal/model"
	"github.com/king-ly01/lyon-core/internal/netguard"
	authdefault "github.com/king-ly01/lyon-core/internal/plugins/auth/default"
	rediscache "github.com/king-ly01/lyon-core/internal/plugins/cache/redis"
	"github.com/king-ly01/lyon-core/internal/plugins/llm/openai"
	"github.com/king-ly01/lyon-core/internal/plugins/provisioner/incus"
	"github.com/king-ly01/lyon-core/internal/plugins/provisioner/k8s"
	"github.com/king-ly01/lyon-core/internal/plugins/websearch"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func startControlPlane(
	ctx context.Context,
	opts Options,
	internalTok string,
	repo seams.Repository,
	cache rediscache.CacheExt,
	artifacts seams.ArtifactStore,
	logger *slog.Logger,
) (*gateway.ControlPlane, func(), error) {
	bootstrapInitialAdmin(ctx, repo, logger)
	authProv, err := initAuth(repo, logger)
	if err != nil {
		return nil, nil, err
	}
	credKey, err := ResolveCredentialKey(logger)
	if err != nil {
		return nil, nil, err
	}
	sbox, err := secretbox.New(credKey)
	if err != nil {
		return nil, nil, fmt.Errorf("init credential secret box: %w", err)
	}
	modelsProv := initUpstreamModels(logger)
	wsProv := initUpstreamWebSearch()
	policyEng := core.NewPolicyEngine(repo, authProv)

	cloudProv, pErr := InitProvisioner(logger)
	if pErr != nil {
		logger.Warn("cloud workspace provisioner unavailable", "err", pErr)
	}

	selfRelay := buildSelfRelayAddr(opts.RelayAddr)
	publicTunnelEP := envOr("PUBLIC_TUNNEL_ENDPOINT", "http://127.0.0.1:8080")
	cp := gateway.NewControlPlane(gateway.Config{
		PublicAddr:         opts.PublicAddr,
		InternalAIAddr:     opts.InternalAddr,
		TunnelGRPCAddr:     opts.TunnelAddr,
		RelayGRPCAddr:      opts.RelayAddr,
		SelfRelayAddr:      selfRelay,
		TunnelEndpoint:     publicTunnelEP,
		PluginsDir:         os.Getenv("LYON_PLUGINS_DIR"),
		WebDir:             strings.TrimSpace(opts.WebDir),
		CORSAllowedOrigins: splitCSVOrigins(opts.CORSOrigins),
		InternalToken:      internalTok,
		SecretBox:          sbox,
		Repo:               repo,
		Auth:               authProv,
		Cache:              cache,
		Artifacts:          artifacts,
		Models:             modelsProv,
		WebSearch:          wsProv,
		CloudProvisioner:   cloudProv,
		Policy:             policyEng,
		Audit:              repo,
	})
	var listener net.Listener
	if addr := strings.TrimSpace(os.Getenv("WORKSPACE_EGRESS_PROXY_LISTEN")); addr != "" {
		listener, err = net.Listen("tcp", addr)
		if err != nil {
			return nil, nil, fmt.Errorf("workspace egress listen: %w", err)
		}
	}
	if err := cp.Start(ctx); err != nil {
		if listener != nil {
			listener.Close()
		}
		return nil, nil, err
	}
	stopEgress := func() {}
	if listener != nil {
		base, cancel := context.WithCancel(context.WithoutCancel(ctx))
		srv := &http.Server{
			Handler:           netguard.NewWorkspaceEgressProxy(nil, 30*time.Second),
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       30 * time.Second,
			BaseContext:       func(net.Listener) context.Context { return base },
		}
		go func() {
			if err := srv.Serve(listener); err != nil && err != http.ErrServerClosed {
				logger.Error("workspace egress stopped", "err", err)
			}
		}()
		stopEgress = func() {
			defer cancel() // Shutdown does not close hijacked CONNECT tunnels.
			shutdown, done := context.WithTimeout(context.Background(), 5*time.Second)
			defer done()
			if err := srv.Shutdown(shutdown); err != nil {
				srv.Close()
			}
		}
	}

	stopReaper := func() {}
	idleMinutes := envNonNegInt("WORKSPACE_IDLE_HIBERNATE_MINUTES", 30)
	if idleMinutes > 0 && cloudProv != nil {
		if idleStore, ok := repo.(seams.IdleCloudWorkspaceStore); ok && idleStore != nil {
			idleTTL := time.Duration(idleMinutes) * time.Minute
			reaper := NewIdleWorkspaceReaper(idleStore, cloudProv, idleTTL, time.Minute, logger)
			reaperCtx, reaperCancel := context.WithCancel(ctx)
			done := make(chan struct{})
			go func() {
				defer close(done)
				reaper.Run(reaperCtx)
			}()
			stopReaper = func() {
				reaperCancel()
				<-done
			}
			logger.Info("idle cloud workspace hibernation reaper started", "idle_minutes", idleMinutes, "provisioner", cloudProv.Kind())
		}
	}

	logger.Info("control plane started",
		"public", cp.PublicAddr(),
		"internal_ai", cp.InternalAIAddr(),
		"tunnel_grpc", cp.TunnelGRPCAddr(),
		"relay_grpc", cp.RelayGRPCAddr(),
		"self_relay", selfRelay,
	)
	return cp, func() {
		stopEgress()
		stopReaper()
	}, nil
}

// InitProvisioner constructs the configured cloud workspace provisioner backend
// based on PROVISIONER_BACKEND (k8s | incus; defaults to k8s).
func InitProvisioner(logger *slog.Logger) (seams.WorkspaceProvisioner, error) {
	backend := strings.ToLower(strings.TrimSpace(envOr("PROVISIONER_BACKEND", "k8s")))
	switch backend {
	case "", "k8s", "kubernetes":
		apiServer := strings.TrimSpace(os.Getenv("K8S_API_SERVER"))
		if apiServer == "" && strings.TrimSpace(os.Getenv("KUBERNETES_SERVICE_HOST")) == "" {
			return nil, nil
		}
		dindEnabled := strings.EqualFold(os.Getenv("WORKSPACE_DIND_ENABLED"), "true")
		kp, err := k8s.New(k8s.Config{
			APIServer:         apiServer,
			Namespace:         envOr("POD_NAMESPACE", "lyon-core"),
			WorkspaceImage:    envOr("WORKSPACE_IMAGE", "lyon-workspace:dev"),
			DinDImage:         envOr("WORKSPACE_DIND_IMAGE", "docker:27-dind-rootless"),
			EnableDinD:        &dindEnabled,
			DefaultTunnelAddr: envOr("WORKSPACE_TUNNEL_ADDR", "lyon-control-tunnel:9090"),
			DaemonUID:         10001,
			WorkspaceUID:      10002,
			EnablePVC:         strings.EqualFold(os.Getenv("WORKSPACE_PVC_ENABLED"), "true"),
			PVCStorageClass:   strings.TrimSpace(os.Getenv("WORKSPACE_PVC_STORAGE_CLASS")),
			PVCSize:           envOr("WORKSPACE_PVC_SIZE", "5Gi"),
			ShmSizeLimit:      envOr("WORKSPACE_SHM_SIZE", "512Mi"),
			CPURequest:        envOr("WORKSPACE_CPU_REQUEST", "100m"),
			MemoryRequest:     envOr("WORKSPACE_MEMORY_REQUEST", "128Mi"),
			CPULimit:          envOr("WORKSPACE_CPU_LIMIT", "2"),
			MemoryLimit:       envOr("WORKSPACE_MEMORY_LIMIT", "2Gi"),
		})
		if err != nil {
			return nil, fmt.Errorf("init k8s provisioner: %w", err)
		}
		if logger != nil {
			logger.Info("initialized cloud provisioner", "backend", kp.Kind())
		}
		return kp, nil

	case "incus":
		endpoint := strings.TrimSpace(os.Getenv("INCUS_ENDPOINT"))
		if endpoint == "" {
			return nil, fmt.Errorf("init incus provisioner: INCUS_ENDPOINT is required when PROVISIONER_BACKEND=incus")
		}
		var certPEM, keyPEM, caPEM []byte
		if p := strings.TrimSpace(os.Getenv("INCUS_CLIENT_CERT_FILE")); p != "" {
			b, err := os.ReadFile(p)
			if err != nil {
				return nil, fmt.Errorf("read INCUS_CLIENT_CERT_FILE: %w", err)
			}
			certPEM = b
		}
		if p := strings.TrimSpace(os.Getenv("INCUS_CLIENT_KEY_FILE")); p != "" {
			b, err := os.ReadFile(p)
			if err != nil {
				return nil, fmt.Errorf("read INCUS_CLIENT_KEY_FILE: %w", err)
			}
			keyPEM = b
		}
		if p := strings.TrimSpace(os.Getenv("INCUS_CA_CERT_FILE")); p != "" {
			b, err := os.ReadFile(p)
			if err != nil {
				return nil, fmt.Errorf("read INCUS_CA_CERT_FILE: %w", err)
			}
			caPEM = b
		}
		ip, err := incus.New(incus.Config{
			Endpoint:          endpoint,
			Project:           envOr("INCUS_PROJECT", "default"),
			ImageAlias:        envOr("INCUS_IMAGE_ALIAS", "lyon-workspace"),
			Profile:           envOr("INCUS_PROFILE", "default"),
			DefaultTunnelAddr: envOr("WORKSPACE_TUNNEL_ADDR", "lyon-control-tunnel:9090"),
			ClientCertPEM:     certPEM,
			ClientKeyPEM:      keyPEM,
			CACertPEM:         caPEM,
		})
		if err != nil {
			return nil, fmt.Errorf("init incus provisioner: %w", err)
		}
		if logger != nil {
			logger.Info("initialized cloud provisioner", "backend", ip.Kind(), "endpoint", endpoint)
		}
		return ip, nil

	default:
		return nil, fmt.Errorf("unsupported PROVISIONER_BACKEND %q (supported: k8s, incus)", backend)
	}
}

func bootstrapInitialAdmin(ctx context.Context, repo seams.Repository, logger *slog.Logger) {
	ps, ok := repo.(seams.PlatformStore)
	if !ok || ps == nil {
		return
	}
	username := strings.TrimSpace(os.Getenv("BOOTSTRAP_ADMIN_USERNAME"))
	password := strings.TrimSpace(os.Getenv("BOOTSTRAP_ADMIN_PASSWORD"))
	if username == "" || password == "" {
		return
	}
	claimID := envOr("BOOTSTRAP_ADMIN_USER_ID", "user-1")
	if existing, err := ps.GetUserByID(ctx, claimID); err == nil && existing != nil {
		return
	}
	hash, err := secretbox.HashPassword(password)
	if err != nil {
		logger.Warn("bootstrap admin skipped: invalid password", "err", err)
		return
	}
	u, err := ps.CreateUser(ctx, seams.User{
		UserID:       claimID,
		Username:     username,
		Email:        strings.TrimSpace(os.Getenv("BOOTSTRAP_ADMIN_EMAIL")),
		DisplayName:  username,
		PasswordHash: hash,
		Role:         "admin",
		Status:       "ACTIVE",
	})
	if err != nil {
		logger.Warn("bootstrap admin creation skipped", "username", username, "err", err)
		return
	}
	logger.Info("bootstrapped initial admin claiming legacy user_id", "username", u.Username, "user_id", u.UserID)
}

func initAuth(repo seams.Repository, logger *slog.Logger) (seams.AuthAndRBAC, error) {
	jwtSecret, err := ResolveJWTSecret(logger)
	if err != nil {
		return nil, err
	}
	staticKeys := ResolveStaticAPIKeys(logger)
	return authdefault.New(authdefault.Config{
		JWTSecret:  jwtSecret,
		StaticKeys: staticKeys,
		Repo:       repo,
	}), nil
}

func initUpstreamModels(logger *slog.Logger) seams.ModelProvider {
	baseURL := strings.TrimSpace(os.Getenv("LLM_BASE_URL"))
	apiKey := strings.TrimSpace(os.Getenv("LLM_API_KEY"))
	defaultModel := envOr("LLM_DEFAULT_MODEL", "lyon-mock-1")
	if baseURL == "" || apiKey == "" {
		logger.Info("LLM_BASE_URL/LLM_API_KEY unset; using built-in deterministic mock model provider", "model", defaultModel)
		return NewBuiltInMockModel(defaultModel)
	}
	client := model.NewClient(baseURL, apiKey, envOr("LLM_API", "chat"), "en")
	adapter := openai.NewAdapter(client, openai.ModelEntry{
		Info: seams.ModelInfo{
			ID:       defaultModel,
			Provider: envOr("LLM_PROVIDER", "openai"),
			API:      envOr("LLM_API", "chat"),
		},
		Client:        client,
		UpstreamModel: defaultModel,
	})
	logger.Info("configured upstream OpenAI-compatible model provider", "base_url", baseURL, "model", defaultModel)
	return adapter
}

func initUpstreamWebSearch() seams.WebSearchProvider {
	return websearch.NewService(websearch.Config{
		Provider:     envOr("LYON_WEBSEARCH_PROVIDER", "auto"),
		TavilyAPIKey: os.Getenv("WEB_SEARCH_API_KEY"),
		BraveAPIKey:  os.Getenv("WEB_SEARCH_API_KEY"),
		SearxngURL:   os.Getenv("SEARXNG_URL"),
	})
}

func buildSelfRelayAddr(relayListen string) string {
	if explicit := strings.TrimSpace(os.Getenv("SELF_RELAY_ADDR")); explicit != "" {
		return explicit
	}
	port := "9091"
	if idx := strings.LastIndex(relayListen, ":"); idx >= 0 && idx+1 < len(relayListen) {
		port = relayListen[idx+1:]
	}
	if podIP := strings.TrimSpace(os.Getenv("POD_IP")); podIP != "" {
		return podIP + ":" + port
	}
	return "127.0.0.1:" + port
}

func splitCSVOrigins(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}
