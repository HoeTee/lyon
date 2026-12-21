package pg

import (
	"cmp"
	"context"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/king-ly01/lyon-core/internal/seams"
)

var _ seams.PackageStore = (*Store)(nil)

const userPackageColumns = `user_id, package_id, kind, scope, display_name, source_ref, version,
 archive_key, checksum_sha, mcp_spec_json, skill_count, created_at, updated_at`

const workspacePackageSyncColumns = `workspace_id, user_id, package_id, checksum_sha, status, last_error, updated_at`

func (s *Store) ListUserPackages(ctx context.Context, userID string) ([]seams.UserPackage, error) {
	return list[seams.UserPackage](ctx, s.account(userID), `
SELECT `+userPackageColumns+`
  FROM user_packages
 WHERE scope = 'GLOBAL' OR user_id = $1
 ORDER BY CASE WHEN user_id = $1 THEN 0 ELSE 1 END, package_id ASC`, userID)
}

func (s *Store) GetUserPackage(ctx context.Context, userID, packageID string) (*seams.UserPackage, error) {
	return one[seams.UserPackage](ctx, s.account(userID), `
SELECT `+userPackageColumns+`
  FROM user_packages
 WHERE (scope = 'GLOBAL' OR user_id = $1) AND package_id = $2
 ORDER BY CASE WHEN user_id = $1 THEN 0 ELSE 1 END
 LIMIT 1`, userID, packageID)
}

func (s *Store) UpsertUserPackage(ctx context.Context, pkg seams.UserPackage) (*seams.UserPackage, error) {
	pkg.Kind = cmp.Or(strings.ToUpper(strings.TrimSpace(pkg.Kind)), "SKILL_PACK")
	pkg.Scope = cmp.Or(strings.ToUpper(strings.TrimSpace(pkg.Scope)), "USER")
	pkg.Version = cmp.Or(strings.TrimSpace(pkg.Version), "latest")
	txFn := s.account(pkg.UserID)
	if pkg.Scope == "GLOBAL" {
		txFn = s.withWorkerPGX
	}
	return one[seams.UserPackage](ctx, txFn, `
INSERT INTO user_packages (
  user_id, package_id, kind, scope, display_name, source_ref, version,
  archive_key, checksum_sha, mcp_spec_json, skill_count, updated_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,now())
ON CONFLICT (user_id, package_id) DO UPDATE SET
  kind = EXCLUDED.kind,
  scope = EXCLUDED.scope,
  display_name = EXCLUDED.display_name,
  source_ref = EXCLUDED.source_ref,
  version = EXCLUDED.version,
  archive_key = EXCLUDED.archive_key,
  checksum_sha = EXCLUDED.checksum_sha,
  mcp_spec_json = EXCLUDED.mcp_spec_json,
  skill_count = EXCLUDED.skill_count,
  updated_at = now()
RETURNING `+userPackageColumns,
		pkg.UserID, pkg.PackageID, pkg.Kind, pkg.Scope, pkg.DisplayName, pkg.SourceRef,
		pkg.Version, pkg.ArchiveKey, pkg.ChecksumSHA, pkg.MCPSpecJSON, pkg.SkillCount)
}

func (s *Store) DeleteUserPackage(ctx context.Context, userID, packageID string, isAdmin bool) error {
	if isAdmin {
		return execOne(ctx, s.withWorkerPGX, `
DELETE FROM user_packages
 WHERE package_id = $2 AND (user_id = $1 OR scope = 'GLOBAL')`, userID, packageID)
	}
	return execOne(ctx, s.account(userID), `
DELETE FROM user_packages
 WHERE user_id = $1 AND package_id = $2 AND scope = 'USER'`, userID, packageID)
}

func (s *Store) UpsertWorkspacePackageSync(ctx context.Context, sync seams.WorkspacePackageSync) (*seams.WorkspacePackageSync, error) {
	sync.Status = cmp.Or(strings.ToUpper(strings.TrimSpace(sync.Status)), "PENDING")
	return one[seams.WorkspacePackageSync](ctx, s.account(sync.UserID), `
INSERT INTO workspace_package_sync (
  workspace_id, user_id, package_id, checksum_sha, status, last_error, updated_at
) VALUES ($1,$2,$3,$4,$5,$6,now())
ON CONFLICT (workspace_id, package_id) DO UPDATE SET
  checksum_sha = EXCLUDED.checksum_sha,
  status = EXCLUDED.status,
  last_error = EXCLUDED.last_error,
  updated_at = now()
RETURNING `+workspacePackageSyncColumns,
		sync.WorkspaceID, sync.UserID, sync.PackageID, sync.ChecksumSHA, sync.Status, sync.LastError)
}

func (s *Store) ListWorkspacePackageSyncs(ctx context.Context, userID, workspaceID string) ([]seams.WorkspacePackageSync, error) {
	return list[seams.WorkspacePackageSync](ctx, s.account(userID), `
SELECT `+workspacePackageSyncColumns+`
  FROM workspace_package_sync
 WHERE user_id = $1 AND ($2 = '' OR workspace_id = $2)
 ORDER BY workspace_id ASC, package_id ASC`, userID, workspaceID)
}

func (s *Store) DeleteWorkspacePackageSyncByPackage(ctx context.Context, userID, packageID string) error {
	return s.withUserPGX(ctx, userID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
DELETE FROM workspace_package_sync
 WHERE user_id = $1 AND package_id = $2`, userID, packageID)
		return mapPGErr(err)
	})
}

func (s *Store) DeleteSkillsByPackage(ctx context.Context, userID, packageID string, isAdmin bool) (int64, error) {
	var deleted int64
	err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
		var (
			query string
			args  []any
		)
		if isAdmin {
			query = `DELETE FROM skills WHERE package_id = $2 AND (owner_user_id = $1 OR owner_user_id IS NULL)`
			args = []any{userID, packageID}
		} else {
			query = `DELETE FROM skills WHERE package_id = $2 AND owner_user_id = $1`
			args = []any{userID, packageID}
		}
		tag, err := tx.Exec(ctx, query, args...)
		if err != nil {
			return mapPGErr(err)
		}
		deleted = tag.RowsAffected()
		return nil
	})
	return deleted, err
}

func (s *Store) DeleteMCPServersByPackage(ctx context.Context, userID, packageID string, isAdmin bool) (int64, error) {
	var deleted int64
	if isAdmin {
		err := s.withWorkerPGX(ctx, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `
DELETE FROM mcp_servers
 WHERE package_id = $2 AND (user_id = $1 OR tenant_scope = 'GLOBAL')`, userID, packageID)
			if err != nil {
				return mapPGErr(err)
			}
			deleted = tag.RowsAffected()
			return nil
		})
		return deleted, err
	}
	err := s.withUserPGX(ctx, userID, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
DELETE FROM mcp_servers
 WHERE user_id = $1 AND package_id = $2 AND tenant_scope = 'USER'`, userID, packageID)
		if err != nil {
			return mapPGErr(err)
		}
		deleted = tag.RowsAffected()
		return nil
	})
	return deleted, err
}

func (s *Store) ListWorkspacesByUser(ctx context.Context, userID string) ([]seams.Workspace, error) {
	var out []seams.Workspace
	err := s.withUserPGX(ctx, userID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT workspace_id, user_id, COALESCE(session_id,''), execution_kind, provisioner, status,
       COALESCE(local_root_hint,''), COALESCE(os_arch,''), policy_profile, last_seen_at, created_at
  FROM workspaces
 WHERE user_id = $1
 ORDER BY created_at DESC`, userID)
		if err != nil {
			return mapPGErr(err)
		}
		defer rows.Close()
		for rows.Next() {
			var ws seams.Workspace
			if err := rows.Scan(&ws.WorkspaceID, &ws.UserID, &ws.SessionID, &ws.ExecutionKind, &ws.Provisioner,
				&ws.Status, &ws.LocalRootHint, &ws.OSArch, &ws.PolicyProfile, &ws.LastSeenAt, &ws.CreatedAt); err != nil {
				return mapPGErr(err)
			}
			out = append(out, ws)
		}
		return mapPGErr(rows.Err())
	})
	return out, err
}
