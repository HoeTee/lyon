package bootstrap

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/king-ly01/lyon-core/internal/codemode"
	"github.com/king-ly01/lyon-core/internal/core"
	"github.com/king-ly01/lyon-core/internal/crypto/secretbox"
	"github.com/king-ly01/lyon-core/internal/gateway"
	"github.com/king-ly01/lyon-core/internal/plugins/artifact/s3"
	rediscache "github.com/king-ly01/lyon-core/internal/plugins/cache/redis"
	"github.com/king-ly01/lyon-core/internal/plugins/store/memory"
	"github.com/king-ly01/lyon-core/internal/plugins/store/pg"
	"github.com/king-ly01/lyon-core/internal/seams"
)

// Options holds CLI flags for lyon-core bootstrap.
type Options struct {
	Role         string
	S3Addr       string
	S3DataDir    string
	PublicAddr   string
	InternalAddr string
	TunnelAddr   string
	RelayAddr    string
	WebDir       string
	CORSOrigins  string
}

// Run parses CLI arguments and executes the requested lyon-core process role.
func Run(args []string) int {
	fs := flag.NewFlagSet("lyon-core", flag.ContinueOnError)
	opts := Options{}
	fs.StringVar(&opts.Role, "role", envOr("LYON_ROLE", "all"), "process role: control | brain | codemode-worker | s3-dev | all")
	fs.StringVar(&opts.S3Addr, "s3-addr", envOr("S3_DEV_ADDR", ":9000"), "s3-dev listen address")
	fs.StringVar(&opts.S3DataDir, "s3-data-dir", envOr("S3_DEV_DATA_DIR", "/data"), "s3-dev data directory")
	fs.StringVar(&opts.PublicAddr, "public-addr", envOr("PUBLIC_ADDR", ":8080"), "Control Plane public REST/SSE listen address")
	fs.StringVar(&opts.InternalAddr, "internal-addr", envOr("INTERNAL_AI_ADDR", ":8081"), "Control Plane internal AI/WebSearch listen address")
	fs.StringVar(&opts.TunnelAddr, "tunnel-addr", envOr("TUNNEL_GRPC_ADDR", ":9090"), "Control Plane gRPC WorkspaceTunnel listen address")
	fs.StringVar(&opts.RelayAddr, "relay-addr", envOr("RELAY_GRPC_ADDR", ":9091"), "Control Plane gRPC TunnelRelay listen address")
	fs.StringVar(&opts.WebDir, "web-dir", envOr("LYON_WEB_DIR", ""), "optional directory of static SPA assets hosted on the public listener")
	fs.StringVar(&opts.CORSOrigins, "cors-origins", envOr("LYON_CORS_ORIGINS", ""), "optional comma-separated list of exact allowed CORS origins")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Role 1: --role=codemode-worker (short-lived isolated goja subprocess; NO DB/Redis/LLM access)
	if opts.Role == "codemode-worker" {
		if err := codemode.RunWorker(ctx, os.Stdin, os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "codemode-worker error: %v\n", err)
			return 1
		}
		return 0
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	if opts.Role == "s3-dev" {
		return runDevS3Server(ctx, opts.S3Addr, opts.S3DataDir, logger)
	}

	switch opts.Role {
	case "control", "brain", "all":
	default:
		logger.Error("invalid --role", "role", opts.Role)
		return 2
	}

	repo, closeRepo, err := initStore(ctx, opts.Role, logger)
	if err != nil {
		logger.Error("store initialization failed", "err", err)
		return 1
	}
	defer closeRepo()

	cache, closeCache, err := initCache(ctx, logger)
	if err != nil {
		logger.Error("cache initialization failed", "err", err)
		return 1
	}
	defer closeCache()

	artifacts, err := initArtifacts(ctx, logger)
	if err != nil {
		logger.Error("artifact store initialization failed", "err", err)
		return 1
	}

	internalTok := strings.TrimSpace(os.Getenv("INTERNAL_AI_TOKEN"))
	if internalTok == "" {
		if opts.Role == "all" {
			if gen, gErr := secretbox.GenerateToken("int_"); gErr == nil {
				internalTok = gen
			}
		} else {
			logger.Warn("INTERNAL_AI_TOKEN is empty; :8081 internal gateway and :9091 tunnel relay will fail closed until INTERNAL_AI_TOKEN is set", "role", opts.Role)
		}
	}

	var cp *gateway.ControlPlane
	var stopReaper func()
	if opts.Role == "control" || opts.Role == "all" {
		var cpErr error
		cp, stopReaper, cpErr = startControlPlane(ctx, opts, internalTok, repo, cache, artifacts, logger)
		if cpErr != nil {
			logger.Error("control plane start failed", "err", cpErr)
			return 1
		}
	}

	var brain *core.Brain
	if opts.Role == "brain" || opts.Role == "all" {
		var bErr error
		brain, bErr = startBrain(ctx, internalTok, cp, repo, cache, artifacts, logger)
		if bErr != nil {
			logger.Error("brain start failed", "err", bErr)
			if stopReaper != nil {
				stopReaper()
			}
			if cp != nil {
				_ = cp.Shutdown(context.Background())
			}
			return 1
		}
	}

	<-ctx.Done()
	logger.Info("shutdown signal received", "role", opts.Role)

	if stopReaper != nil {
		stopReaper()
	}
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

func envNonNegInt(key string, fallback int) int {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			return n
		}
	}
	return fallback
}
