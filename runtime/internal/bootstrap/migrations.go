package bootstrap

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/king-ly01/lyon-core/internal/plugins/store/pg"
)

func isMigrationFilename(name string) bool {
	if len(name) < 10 || name[4] != '_' || !strings.HasSuffix(strings.ToLower(name), ".sql") {
		return false
	}
	for i := 0; i < 4; i++ {
		if name[i] < '0' || name[i] > '9' {
			return false
		}
	}
	return true
}

// DiscoverMigrations locates and validates sorted NNNN_*.sql migration files in migrationsDir.
func DiscoverMigrations(migrationsDir string) ([]string, error) {
	entries, err := os.ReadDir(migrationsDir)
	if err != nil {
		return nil, fmt.Errorf("read migrations dir %s: %w", migrationsDir, err)
	}
	var files []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if isMigrationFilename(name) {
			files = append(files, name)
		}
	}
	sort.Strings(files)
	if len(files) == 0 {
		return nil, fmt.Errorf("no NNNN_*.sql migration files found in %s", migrationsDir)
	}
	return files, nil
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

	discovered, err := DiscoverMigrations(migrationsDir)
	if err != nil {
		return err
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
	logger.Info("postgres migrations & dual-role privileges ready", "dir", migrationsDir, "count", len(discovered))
	return nil
}
