package pg

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func FuzzToolResultNUL(f *testing.F) {
	for _, seed := range []string{"", "\x00", `\u0000`, "\\\x00", "北\x00京"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, value string) {
		raw, err := json.Marshal(value)
		if err != nil || validateJSONBBytes(raw) != !strings.ContainsRune(value, 0) {
			t.Fatal("JSON NUL detection disagrees with decoded string")
		}
	})
}

func TestToolResultJSONBGuard(t *testing.T) {
	s := new(Store)
	for _, raw := range []string{
		`{"private":`, ` `, `{"private":"\u0000","private":1}`, `{"private\u0000":1}`, `["private\\\u0000"]`, "\"\xff\"",
		`"\uD800"`, `"\udfff"`, `"\uDBFF\uD800"`, `{"\ud800":1}`, `"\ud800\\uDC00"`,
	} {
		step := seams.ToolStep{ToolName: "web_search", StepID: "step1", ResultJSON: []byte(raw)}
		for _, write := range []func(context.Context, *seams.LeaseGuard, seams.ToolStep) error{s.CreateToolStep, s.UpdateToolStep} {
			err := write(t.Context(), nil, step)
			if !errors.Is(err, errInvalidToolResult) || strings.Contains(err.Error(), "private") || !strings.Contains(err.Error(), `tool_name="web_search" step_id="step1" payload_byte_count=`) {
				t.Errorf("unexpected error: %v", err)
			}
		}
	}
	for _, raw := range []string{"", `null`, `{"value":"\\u0000"}`, `["\u0026"]`, `"\uD800\udc00"`, `"\udbff\uDFFF"`, `"\\uD800"`} {
		if err := validateToolResult(seams.ToolStep{ResultJSON: []byte(raw)}); err != nil {
			t.Fatal(err)
		}
	}
}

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
