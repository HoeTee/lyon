package pg

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestSQLGuardClausesMatchSpec(t *testing.T) {
	if !strings.Contains(sqlFencingExtendLease, "lease_owner = $2") ||
		!strings.Contains(sqlFencingExtendLease, "lease_epoch = $3") ||
		!strings.Contains(sqlFencingExtendLease, "lifecycle_status = 'ACTIVE'") {
		t.Fatalf("Guard #1 SQL missing fencing predicates: %s", sqlFencingExtendLease)
	}
	if !strings.Contains(sqlLockThreadsAsc, "ORDER BY thread_id ASC FOR NO KEY UPDATE") {
		t.Fatalf("Guard #2 SQL missing AB-BA lock order: %s", sqlLockThreadsAsc)
	}
	if !strings.Contains(sqlNotifySwarmDoneInsert, "'swarm_done:' || $3") ||
		!strings.Contains(sqlNotifySwarmDoneInsert, "ON CONFLICT (thread_id, request_id) DO NOTHING") {
		t.Fatalf("Guard #3 SQL missing deterministic dedup: %s", sqlNotifySwarmDoneInsert)
	}
	if !strings.Contains(sqlNextSessionFeedSeq, "SET last_feed_seq = last_feed_seq + 1") ||
		!strings.Contains(sqlNextSessionFeedSeq, "RETURNING last_feed_seq") {
		t.Fatalf("Guard #4 SQL missing monotonic feed_seq update: %s", sqlNextSessionFeedSeq)
	}
	if !strings.Contains(sqlAcquireLease, "FOR UPDATE SKIP LOCKED") ||
		!strings.Contains(sqlAcquireLease, "lease_epoch      = t.lease_epoch + 1") {
		t.Fatalf("AcquireLease SQL missing SKIP LOCKED / epoch bump: %s", sqlAcquireLease)
	}
}

func TestListIdleCloudWorkspacesSQLFiltersNonActiveAndBlockedUnknown(t *testing.T) {
	if strings.Count(sqlListIdleCloudWorkspaces, "th.lifecycle_status = 'ACTIVE'") < 2 {
		t.Fatalf("ListIdleCloudWorkspaces SQL must filter th.lifecycle_status = 'ACTIVE' in both lease and turn subqueries:\n%s", sqlListIdleCloudWorkspaces)
	}
	if strings.Count(sqlListIdleCloudWorkspaces, "NOT th.blocked_unknown") < 2 {
		t.Fatalf("ListIdleCloudWorkspaces SQL must exclude blocked_unknown threads from blocking leases and stale turns:\n%s", sqlListIdleCloudWorkspaces)
	}
}

func TestMapPGErr(t *testing.T) {
	if !errors.Is(mapPGErr(pgx.ErrNoRows), seams.ErrNotFound) {
		t.Fatalf("expected ErrNoRows -> ErrNotFound")
	}
	if !errors.Is(mapPGErr(&pgconn.PgError{Code: "23505"}), seams.ErrConflict) {
		t.Fatalf("expected 23505 -> ErrConflict")
	}
	if !errors.Is(mapPGErr(&pgconn.PgError{Code: "42501"}), seams.ErrForbidden) {
		t.Fatalf("expected 42501 -> ErrForbidden")
	}
}

func TestListMigrationFiles(t *testing.T) {
	dir := filepath.Join("..", "..", "..", "..", "migrations")
	files, err := listMigrationFiles(dir)
	if err != nil {
		t.Fatalf("listMigrationFiles failed: %v", err)
	}
	if len(files) < 2 || files[0] != "0001_init.sql" || files[1] != "0002_bots_swarm_inbox.sql" {
		t.Fatalf("unexpected migration ordering: %v", files)
	}
}

func TestPoolConfigAndClose(t *testing.T) {
	if _, err := NewPool("://not-a-valid-dsn", 4); err == nil {
		t.Fatalf("expected error for invalid DSN")
	}
	pool, err := NewPool("postgres://app_user:secret@127.0.0.1:5432/lyon?sslmode=disable", 8)
	if err != nil {
		t.Fatalf("NewPool failed: %v", err)
	}
	defer pool.Close()

	st := New(pool, pool)
	if st == nil {
		t.Fatalf("expected non-nil store")
	}
}
