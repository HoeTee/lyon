package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/king-ly01/lyon-core/internal/codemode"
	"github.com/king-ly01/lyon-core/internal/core"
	"github.com/king-ly01/lyon-core/internal/crypto/secretbox"
	"github.com/king-ly01/lyon-core/internal/gateway"
	"github.com/king-ly01/lyon-core/internal/model"
	"github.com/king-ly01/lyon-core/internal/plugins/artifact/s3"
	authdefault "github.com/king-ly01/lyon-core/internal/plugins/auth/default"
	rediscache "github.com/king-ly01/lyon-core/internal/plugins/cache/redis"
	"github.com/king-ly01/lyon-core/internal/plugins/exechost/tunnel"
	"github.com/king-ly01/lyon-core/internal/plugins/llm/openai"
	"github.com/king-ly01/lyon-core/internal/plugins/provisioner/k8s"
	"github.com/king-ly01/lyon-core/internal/plugins/store/memory"
	"github.com/king-ly01/lyon-core/internal/plugins/store/pg"
	"github.com/king-ly01/lyon-core/internal/plugins/websearch"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	fs := flag.NewFlagSet("lyon-core", flag.ContinueOnError)
	role := fs.String("role", envOr("LYON_ROLE", "all"), "process role: control | brain | codemode-worker | s3-dev | all")
	s3Addr := fs.String("s3-addr", envOr("S3_DEV_ADDR", ":9000"), "s3-dev listen address")
	s3DataDir := fs.String("s3-data-dir", envOr("S3_DEV_DATA_DIR", "/data"), "s3-dev data directory")
	publicAddr := fs.String("public-addr", envOr("PUBLIC_ADDR", ":8080"), "Control Plane public REST/SSE listen address")
	internalAddr := fs.String("internal-addr", envOr("INTERNAL_AI_ADDR", ":8081"), "Control Plane internal AI/WebSearch listen address")
	tunnelAddr := fs.String("tunnel-addr", envOr("TUNNEL_GRPC_ADDR", ":9090"), "Control Plane gRPC WorkspaceTunnel listen address")
	relayAddr := fs.String("relay-addr", envOr("RELAY_GRPC_ADDR", ":9091"), "Control Plane gRPC TunnelRelay listen address")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Role 1: --role=codemode-worker (short-lived isolated goja subprocess; NO DB/Redis/LLM access)
	if *role == "codemode-worker" {
		if err := codemode.RunWorker(ctx, os.Stdin, os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "codemode-worker error: %v\n", err)
			return 1
		}
		return 0
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	if *role == "s3-dev" {
		return runDevS3Server(ctx, *s3Addr, *s3DataDir, logger)
	}

	switch *role {
	case "control", "brain", "all":
	default:
		logger.Error("invalid --role", "role", *role)
		return 2
	}

	// Bootstrap PostgreSQL (with migrations & role passwords on control/all) or in-memory store.
	repo, closeRepo, err := initStore(ctx, *role, logger)
	if err != nil {
		logger.Error("store initialization failed", "err", err)
		return 1
	}
	defer closeRepo()

	// Bootstrap Redis or in-memory cache.
	cache, closeCache, err := initCache(ctx, logger)
	if err != nil {
		logger.Error("cache initialization failed", "err", err)
		return 1
	}
	defer closeCache()

	// Bootstrap MinIO/S3 or in-memory artifact store.
	artifacts, err := initArtifacts(ctx, logger)
	if err != nil {
		logger.Error("artifact store initialization failed", "err", err)
		return 1
	}

	internalTok := strings.TrimSpace(os.Getenv("INTERNAL_AI_TOKEN"))
	if internalTok == "" {
		if *role == "all" {
			if gen, gErr := secretbox.GenerateToken("int_"); gErr == nil {
				internalTok = gen
			}
		} else {
			logger.Warn("INTERNAL_AI_TOKEN is empty; :8081 internal gateway and :9091 tunnel relay will fail closed until INTERNAL_AI_TOKEN is set", "role", *role)
		}
	}

	// Role 2: --role=control (or combined "all")
	var cp *gateway.ControlPlane
	if *role == "control" || *role == "all" {
		bootstrapInitialAdmin(ctx, repo, logger)
		authProv := initAuth(repo)
		modelsProv := initUpstreamModels(logger)
		wsProv := initUpstreamWebSearch()
		policyEng := core.NewPolicyEngine(repo, authProv)

		var cloudProv seams.WorkspaceProvisioner
		if os.Getenv("KUBERNETES_SERVICE_HOST") != "" {
			dindEnabled := strings.EqualFold(os.Getenv("WORKSPACE_DIND_ENABLED"), "true")
			kp, kerr := k8s.New(k8s.Config{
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
			})
			if kerr != nil {
				logger.Warn("k8s provisioner unavailable", "err", kerr)
			} else {
				cloudProv = kp
			}
		}

		selfRelay := buildSelfRelayAddr(*relayAddr)
		publicTunnelEP := envOr("PUBLIC_TUNNEL_ENDPOINT", "http://127.0.0.1:8080")
		cp = gateway.NewControlPlane(gateway.Config{
			PublicAddr:       *publicAddr,
			InternalAIAddr:   *internalAddr,
			TunnelGRPCAddr:   *tunnelAddr,
			RelayGRPCAddr:    *relayAddr,
			SelfRelayAddr:    selfRelay,
			TunnelEndpoint:   publicTunnelEP,
			InternalToken:    internalTok,
			Repo:             repo,
			Auth:             authProv,
			Cache:            cache,
			Artifacts:        artifacts,
			Models:           modelsProv,
			WebSearch:        wsProv,
			CloudProvisioner: cloudProv,
			Policy:           policyEng,
			Audit:            repo,
		})
		if err := cp.Start(ctx); err != nil {
			logger.Error("control plane start failed", "err", err)
			return 1
		}
		logger.Info("control plane started",
			"public", cp.PublicAddr(),
			"internal_ai", cp.InternalAIAddr(),
			"tunnel_grpc", cp.TunnelGRPCAddr(),
			"relay_grpc", cp.RelayGRPCAddr(),
			"self_relay", selfRelay,
		)
	}

	// Role 3: --role=brain (or combined "all")
	// IRON RULE: Brain NEVER reads LLM_API_KEY or WEB_SEARCH_API_KEY!
	var brain *core.Brain
	if *role == "brain" || *role == "all" {
		internalURL := envOr("CONTROL_INTERNAL_URL", "http://127.0.0.1:8081")
		if cp != nil {
			internalURL = "http://" + cp.InternalAIAddr()
		}
		modelClient := openai.NewGatewayClient(internalURL, internalTok)
		webClient := websearch.NewGatewayClient(internalURL, internalTok)

		var execHost seams.ExecHost
		if cp != nil {
			execHost = cp.Hub
		} else {
			execHost = tunnel.NewHub(tunnel.Config{
				SelfRelayAddr: "brain-client",
				InternalToken: internalTok,
				Cache:         cache,
			})
		}

		maxCMWorkers := envInt("MAX_CODEMODE_WORKERS", 4)
		maxConcurrentRuns := envInt("BRAIN_MAX_CONCURRENT_RUNS", 12)
		cmSup := codemode.NewSupervisor(codemode.SupervisorConfig{
			MaxWorkers: maxCMWorkers,
			CPULimit:   5 * time.Second,
		})
		policyEng := core.NewPolicyEngine(repo, nil)
		nodeID := envOr("POD_NAME", fmt.Sprintf("brain-%d", os.Getpid()))

		brain = core.NewBrain(core.BrainConfig{
			NodeID:            nodeID,
			PollInterval:      250 * time.Millisecond,
			MaxConcurrentRuns: maxConcurrentRuns,
			InternalAIBaseURL: internalURL,
			InternalAIToken:   internalTok,
		}, core.BrainDeps{
			Repo:      repo,
			Cache:     cache,
			Model:     modelClient,
			WebSearch: webClient,
			ExecHost:  execHost,
			Policy:    policyEng,
			Artifacts: artifacts,
			Codemode:  cmSup,
			Audit:     repo,
			Logger:    logger,
		})
		if err := brain.Start(ctx); err != nil {
			logger.Error("brain start failed", "err", err)
			return 1
		}
		logger.Info("brain started", "node_id", nodeID, "internal_gateway", internalURL, "max_codemode_workers", maxCMWorkers)
	}

	<-ctx.Done()
	logger.Info("shutdown signal received", "role", *role)

	shutCtx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	if brain != nil {
		if err := brain.Shutdown(shutCtx); err != nil && !errors.Is(err, context.Canceled) {
			logger.Warn("brain shutdown error", "err", err)
		}
	}
	if cp != nil {
		if err := cp.Shutdown(shutCtx); err != nil && !errors.Is(err, context.Canceled) {
			logger.Warn("control plane shutdown error", "err", err)
		}
	}
	logger.Info("shutdown complete")
	return 0
}

func initStore(ctx context.Context, role string, logger *slog.Logger) (seams.Repository, func(), error) {
	appDSN := strings.TrimSpace(os.Getenv("PG_APP_DSN"))
	workerDSN := strings.TrimSpace(os.Getenv("PG_WORKER_DSN"))
	adminDSN := strings.TrimSpace(os.Getenv("PG_ADMIN_DSN"))

	if appDSN == "" && workerDSN == "" {
		logger.Info("PG_APP_DSN/PG_WORKER_DSN not set; using in-memory store")
		return memory.New(), func() {}, nil
	}

	// Control plane runs idempotent migrations & configures app_user/brain_worker credentials.
	if (role == "control" || role == "all") && adminDSN != "" {
		if err := bootstrapPostgres(ctx, adminDSN, envOr("MIGRATIONS_DIR", "migrations"), logger); err != nil {
			return nil, nil, err
		}
	}

	var store *pg.Store
	var err error
	for attempt := 1; attempt <= 20; attempt++ {
		store, err = pg.NewFromDSNs(ctx, appDSN, workerDSN)
		if err == nil {
			return store, store.Close, nil
		}
		logger.Warn("waiting for postgres connection", "attempt", attempt, "err", err)
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-time.After(1500 * time.Millisecond):
		}
	}
	return nil, nil, err
}

func bootstrapPostgres(ctx context.Context, adminDSN, migrationsDir string, logger *slog.Logger) error {
	var adminPool *pg.Pool
	var err error
	for attempt := 1; attempt <= 20; attempt++ {
		adminPool, err = pg.NewPool(adminDSN, 4)
		if err == nil {
			break
		}
		logger.Warn("waiting for postgres admin", "attempt", attempt, "err", err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(1500 * time.Millisecond):
		}
	}
	if err != nil {
		return fmt.Errorf("connect admin postgres: %w", err)
	}
	defer adminPool.Close()

	// Serialize concurrent migration bootstrap across multiple Control Plane replicas.
	if _, err := adminPool.Exec(ctx, `SELECT pg_advisory_lock(77112233)`); err != nil {
		return fmt.Errorf("acquire migration advisory lock: %w", err)
	}
	defer func() {
		_, _ = adminPool.Exec(context.Background(), `SELECT pg_advisory_unlock(77112233)`)
	}()

	// Ensure roles exist with configured passwords before migrations run.
	appPW := os.Getenv("PG_APP_PASSWORD")
	workerPW := os.Getenv("PG_WORKER_PASSWORD")
	if _, err := adminPool.Exec(ctx, `DO $$ BEGIN
		IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'app_user') THEN CREATE ROLE app_user LOGIN; END IF;
		IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'brain_worker') THEN CREATE ROLE brain_worker LOGIN BYPASSRLS; END IF;
	END $$;`); err != nil {
		return fmt.Errorf("ensure db roles: %w", err)
	}
	if appPW != "" {
		if _, err := adminPool.Exec(ctx, fmt.Sprintf("ALTER ROLE app_user WITH LOGIN PASSWORD '%s'", strings.ReplaceAll(appPW, "'", "''"))); err != nil {
			return fmt.Errorf("set app_user password: %w", err)
		}
	}
	if workerPW != "" {
		if _, err := adminPool.Exec(ctx, fmt.Sprintf("ALTER ROLE brain_worker WITH LOGIN BYPASSRLS PASSWORD '%s'", strings.ReplaceAll(workerPW, "'", "''"))); err != nil {
			return fmt.Errorf("set brain_worker password: %w", err)
		}
	}

	// Migrate discovers SQL files in order. Reject incomplete deployment bundles.
	for _, name := range []string{"0001_init.sql", "0002_bots_swarm_inbox.sql", "0003_grok_bot_account_and_features.sql", "0004_turn_execution_hint.sql", "0005_skills_and_mcp_v2.sql", "0006_auth_providers_repos.sql"} {
		if _, err := os.Stat(filepath.Join(migrationsDir, name)); err != nil {
			return fmt.Errorf("required migration: %w", err)
		}
	}
	if err := pg.Migrate(ctx, adminPool, migrationsDir); err != nil {
		return fmt.Errorf("run pg migrations: %w", err)
	}
	if _, err := adminPool.Exec(ctx, `
		GRANT USAGE ON SCHEMA public TO app_user, brain_worker;
		GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO app_user, brain_worker;
		GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO app_user, brain_worker;
	`); err != nil {
		return fmt.Errorf("grant table privileges: %w", err)
	}
	logger.Info("postgres migrations & dual-role privileges ready", "dir", migrationsDir)
	return nil
}

func initCache(ctx context.Context, logger *slog.Logger) (rediscache.CacheExt, func(), error) {
	addr := strings.TrimSpace(os.Getenv("REDIS_ADDR"))
	if addr == "" {
		logger.Info("REDIS_ADDR not set; using in-memory cache")
		return rediscache.NewMemoryCache(), func() {}, nil
	}
	rawURL := addr
	if !strings.HasPrefix(rawURL, "redis://") && !strings.HasPrefix(rawURL, "rediss://") {
		rawURL = "redis://" + rawURL + "/0"
	}
	rc, err := rediscache.NewRedisCacheFromURL(rawURL)
	if err != nil {
		return nil, nil, err
	}
	return rc, func() { _ = rc.Close() }, nil
}

func initArtifacts(ctx context.Context, logger *slog.Logger) (seams.ArtifactStore, error) {
	ep := strings.TrimSpace(envOr("MINIO_ENDPOINT", os.Getenv("OSS_ENDPOINT")))
	if ep == "" {
		logger.Info("MINIO_ENDPOINT not set; using in-memory artifact store")
		return s3.NewMemoryArtifactStore("http://127.0.0.1:8080/artifacts"), nil
	}
	bucket := envOr("MINIO_BUCKET", envOr("OSS_BUCKET", "lyon-artifacts"))
	pubURL := envOr("MINIO_PUBLIC_ENDPOINT", os.Getenv("OSS_PUBLIC_ENDPOINT"))
	region := strings.TrimSpace(envOr("MINIO_REGION", os.Getenv("OSS_REGION")))
	if region == "" {
		region = s3.InferRegionFromEndpoint(ep)
	}
	if region == "" {
		region = s3.InferRegionFromEndpoint(pubURL)
	}
	if region == "" {
		region = "us-east-1"
	}
	store, err := s3.New(s3.Config{
		Endpoint:  ep,
		PublicURL: pubURL,
		Region:    region,
		Bucket:    bucket,
		AccessKey: envOr("MINIO_ROOT_USER", envOr("OSS_ACCESS_KEY_ID", "lyonminio")),
		SecretKey: envOr("MINIO_ROOT_PASSWORD", envOr("OSS_ACCESS_KEY_SECRET", "lyonminiosecret123")),
	})
	if err != nil {
		return nil, err
	}
	// Best-effort ensure bucket exists on MinIO (retry briefly while MinIO starts).
	for attempt := 1; attempt <= 10; attempt++ {
		if berr := store.EnsureBucket(ctx); berr == nil {
			logger.Info("minio bucket ready", "bucket", bucket)
			break
		} else if attempt == 10 {
			logger.Warn("minio bucket ensure failed (continuing)", "bucket", bucket, "err", berr)
		} else {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(1 * time.Second):
			}
		}
	}
	return store, nil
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

func initAuth(repo seams.Repository) seams.AuthAndRBAC {
	staticKeys := map[string]authdefault.StaticKey{}
	if uk := strings.TrimSpace(os.Getenv("USER_API_KEY")); uk != "" {
		staticKeys[uk] = authdefault.StaticKey{UserID: envOr("DEFAULT_USER_ID", "user-1"), Role: "user"}
	} else {
		staticKeys["lyon_user_dev_key"] = authdefault.StaticKey{UserID: "user-1", Role: "user"}
	}
	if ak := strings.TrimSpace(os.Getenv("ADMIN_API_KEY")); ak != "" {
		staticKeys[ak] = authdefault.StaticKey{UserID: envOr("DEFAULT_ADMIN_ID", "admin-1"), Role: "admin"}
	} else {
		staticKeys["lyon_admin_dev_key"] = authdefault.StaticKey{UserID: "admin-1", Role: "admin"}
	}
	return authdefault.New(authdefault.Config{
		JWTSecret:  envOr("JWT_SECRET", "lyon-dev-jwt-secret"),
		StaticKeys: staticKeys,
		Repo:       repo,
	})
}

func initUpstreamModels(logger *slog.Logger) seams.ModelProvider {
	baseURL := strings.TrimSpace(os.Getenv("LLM_BASE_URL"))
	apiKey := strings.TrimSpace(os.Getenv("LLM_API_KEY"))
	defaultModel := envOr("LLM_DEFAULT_MODEL", "lyon-mock-1")
	if baseURL == "" || apiKey == "" {
		logger.Info("LLM_BASE_URL/LLM_API_KEY unset; using built-in deterministic mock model provider", "model", defaultModel)
		return newBuiltInMockModel(defaultModel)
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

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envInt(key string, fallback int) int {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return fallback
}
