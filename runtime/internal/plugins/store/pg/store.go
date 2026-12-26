package pg

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/king-ly01/lyon-core/internal/seams"
)

// SQL Guard constants verbatim from spec/03-storage-cache-oss.md §2 and spec/04-brain-runtime.md §2.1.
const (
	// Guard #1: Fencing write check & 20s lease extension.
	sqlFencingExtendLease = `UPDATE threads
   SET lease_expires_at = now() + interval '20 seconds'
 WHERE thread_id = $1 AND lease_owner = $2 AND lease_epoch = $3
   AND lease_expires_at > now() AND lifecycle_status = 'ACTIVE'`

	// Guard #2: Lock both threads in ascending thread_id order to prevent PG 40P01 AB-BA deadlocks.
	sqlLockThreadsAsc = `SELECT thread_id, lifecycle_status, user_id FROM threads
 WHERE thread_id IN ($1, $2) ORDER BY thread_id ASC FOR NO KEY UPDATE`

	// Guard #3: Deterministic swarm_done:<workerID> idempotent insert + atomic parent wake.
	sqlNotifySwarmDoneInsert = `INSERT INTO control_inbox (user_id, thread_id, request_id, payload_sha, kind, sender_kind, sender_id, payload)
VALUES ($1, $2, 'swarm_done:' || $3, $4, 'SYSTEM_EVENT', 'SWARM', $3, $5)
ON CONFLICT (thread_id, request_id) DO NOTHING`

	sqlNotifySwarmDoneWake = `UPDATE threads SET next_ready_at = LEAST(COALESCE(next_ready_at, now()), now())
 WHERE thread_id = $1 AND lifecycle_status = 'ACTIVE'`

	// Guard #4: Strict row-locked monotonic session_feed sequence allocation (zero gaps).
	sqlNextSessionFeedSeq = `UPDATE sessions SET last_feed_seq = last_feed_seq + 1
 WHERE session_id = $1 RETURNING last_feed_seq`

	// AcquireLease: Atomic SKIP LOCKED lease acquisition with epoch bump.
	sqlAcquireLease = `WITH picked AS (
  SELECT thread_id
    FROM threads
   WHERE lifecycle_status = 'ACTIVE'
     AND blocked_unknown = FALSE
     AND (
       (lease_owner IS NULL AND next_ready_at <= now())
       OR (lease_expires_at IS NOT NULL AND lease_expires_at < now())
     )
   ORDER BY COALESCE(next_ready_at, lease_expires_at) ASC
   LIMIT $2
   FOR UPDATE SKIP LOCKED
)
UPDATE threads t
   SET lease_owner      = $1,
       lease_epoch      = t.lease_epoch + 1,
       lease_expires_at = now() + interval '20 seconds',
       next_ready_at    = NULL
  FROM picked
 WHERE t.thread_id = picked.thread_id
RETURNING t.thread_id, t.user_id, t.session_id, t.lease_epoch`
)

// Store implements seams.Repository backed by PostgreSQL with dual pools:
//   - appPool connects as app_user (RLS enforced via set_config('app.current_user_id', $1, true))
//   - workerPool connects as brain_worker (BYPASSRLS for background scheduling & cross-user workers)
type Store struct {
	appPool    *Pool
	workerPool *Pool
}

var _ seams.Repository = (*Store)(nil)

// New creates a PostgreSQL Repository from app_user and brain_worker pools.
func New(appPool, workerPool *Pool) *Store {
	if appPool == nil {
		appPool = workerPool
	}
	if workerPool == nil {
		workerPool = appPool
	}
	return &Store{
		appPool:    appPool,
		workerPool: workerPool,
	}
}

// NewFromDSNs creates both pools from DSN strings. If workerDSN is empty, appDSN is reused.
func NewFromDSNs(ctx context.Context, appDSN, workerDSN string) (*Store, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	maxConns := configuredPoolMaxConns()
	appPool, err := NewPool(appDSN, maxConns)
	if err != nil {
		return nil, fmt.Errorf("connect app pool: %w", err)
	}
	if workerDSN == "" || workerDSN == appDSN {
		return New(appPool, appPool), nil
	}
	workerPool, err := NewPool(workerDSN, maxConns)
	if err != nil {
		appPool.Close()
		return nil, fmt.Errorf("connect worker pool: %w", err)
	}
	return New(appPool, workerPool), nil
}

// Ping verifies PostgreSQL connectivity for /readyz checks.
func (s *Store) Ping(ctx context.Context) error {
	if s.appPool != nil {
		if err := s.appPool.Ping(ctx); err != nil {
			return err
		}
	}
	if s.workerPool != nil && s.workerPool != s.appPool {
		if err := s.workerPool.Ping(ctx); err != nil {
			return err
		}
	}
	return nil
}

// Close closes the underlying connection pools.
func (s *Store) Close() {
	if s.appPool != nil {
		s.appPool.Close()
	}
	if s.workerPool != nil && s.workerPool != s.appPool {
		s.workerPool.Close()
	}
}

type pgTx struct {
	tx pgx.Tx
}

func (p *pgTx) Exec(ctx context.Context, sql string, args ...any) (int64, error) {
	tag, err := p.tx.Exec(ctx, sql, args...)
	if err != nil {
		return 0, mapPGErr(err)
	}
	return tag.RowsAffected(), nil
}

func (p *pgTx) QueryRow(ctx context.Context, sql string, args ...any) seams.RowScanner {
	return rowScanner{row: p.tx.QueryRow(ctx, sql, args...)}
}

type rowScanner struct {
	row pgx.Row
}

func (r rowScanner) Scan(dest ...any) error {
	return mapPGErr(r.row.Scan(dest...))
}

func mapPGErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return seams.ErrNotFound
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "23505": // unique_violation
			return seams.ErrConflict
		case "42501": // insufficient_privilege / RLS violation
			return seams.ErrForbidden
		}
	}
	return err
}

func (s *Store) withUserPGX(ctx context.Context, userID string, fn func(pgx.Tx) error) error {
	if userID == "" {
		return seams.ErrForbidden
	}
	return s.appPool.WithTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', $1, true)`, userID); err != nil {
			return mapPGErr(err)
		}
		return fn(tx)
	})
}

func (s *Store) withWorkerPGX(ctx context.Context, fn func(pgx.Tx) error) error {
	return s.workerPool.WithTx(ctx, fn)
}

// WithUserTx runs fn inside an app_user transaction scoped to userID via PostgreSQL RLS.
func (s *Store) WithUserTx(ctx context.Context, userID string, fn func(seams.Tx) error) error {
	return s.withUserPGX(ctx, userID, func(tx pgx.Tx) error {
		return fn(&pgTx{tx: tx})
	})
}

// WithWorkerTx runs fn inside a brain_worker transaction (BYPASSRLS).
func (s *Store) WithWorkerTx(ctx context.Context, fn func(seams.Tx) error) error {
	return s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		return fn(&pgTx{tx: tx})
	})
}

// AcquireLease atomically leases up to limit eligible threads using FOR UPDATE SKIP LOCKED.
func (s *Store) AcquireLease(ctx context.Context, nodeID string, limit int) ([]seams.LeasedThread, error) {
	if limit <= 0 {
		return nil, nil
	}
	var out []seams.LeasedThread
	err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, sqlAcquireLease, nodeID, limit)
		if err != nil {
			return mapPGErr(err)
		}
		defer rows.Close()
		for rows.Next() {
			var lt seams.LeasedThread
			if err := rows.Scan(&lt.ThreadID, &lt.UserID, &lt.SessionID, &lt.LeaseEpoch); err != nil {
				return mapPGErr(err)
			}
			out = append(out, lt)
		}
		return mapPGErr(rows.Err())
	})
	return out, err
}

// VerifyAndExtendLease enforces Guard #1 (Fencing) within an existing transaction.
func (s *Store) VerifyAndExtendLease(ctx context.Context, tx seams.Tx, threadID, owner string, epoch int64) error {
	affected, err := tx.Exec(ctx, sqlFencingExtendLease, threadID, owner, epoch)
	if err != nil {
		return err
	}
	if affected == 0 {
		return seams.ErrFenced
	}
	return nil
}

func verifyGuardPGX(ctx context.Context, tx pgx.Tx, guard *seams.LeaseGuard) error {
	if guard == nil {
		return nil
	}
	tag, err := tx.Exec(ctx, sqlFencingExtendLease, guard.ThreadID, guard.OwnerNode, guard.LeaseEpoch)
	if err != nil {
		return mapPGErr(err)
	}
	if tag.RowsAffected() == 0 {
		return seams.ErrFenced
	}
	return nil
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func jsonOrEmptyObj(b []byte) []byte {
	if len(b) == 0 {
		return []byte(`{}`)
	}
	return b
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
