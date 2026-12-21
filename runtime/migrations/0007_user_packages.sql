-- migrations/0007_user_packages.sql
-- PR 2: User-scoped capability packages, workspace auto-sync tracking,
-- skill package lineage, encrypted MCP credentials, and PG17 FORCE RLS.

-- =============================================================================
-- 1. Extend 0005 skills with package provenance and workspace-local relative path
-- =============================================================================
ALTER TABLE skills
  ADD COLUMN IF NOT EXISTS package_id     TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS source_repo    TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS local_rel_path TEXT NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS idx_skills_package_id
  ON skills (COALESCE(owner_user_id, ''), package_id)
  WHERE package_id <> '';

-- =============================================================================
-- 2. Extend 0005 mcp_servers with tenant_scope (avoids colliding with scope_default),
--    package provenance, and encrypted credentials (D6 secretbox)
-- =============================================================================
ALTER TABLE mcp_servers
  ADD COLUMN IF NOT EXISTS tenant_scope TEXT NOT NULL DEFAULT 'USER', -- USER | GLOBAL
  ADD COLUMN IF NOT EXISTS package_id   TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS auth_enc     TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS auth_hint    TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS oauth_enc    TEXT NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS idx_mcp_servers_package_id
  ON mcp_servers (user_id, package_id)
  WHERE package_id <> '';

-- =============================================================================
-- 3. User-level installed capability packages (follows the user across workspaces)
-- =============================================================================
CREATE TABLE IF NOT EXISTS user_packages (
  user_id       TEXT NOT NULL,
  package_id    TEXT NOT NULL,
  kind          TEXT NOT NULL DEFAULT 'SKILL_PACK', -- SKILL_PACK | TOOL_PACK
  scope         TEXT NOT NULL DEFAULT 'USER',       -- USER | GLOBAL
  display_name  TEXT NOT NULL DEFAULT '',
  source_ref    TEXT NOT NULL DEFAULT '',
  version       TEXT NOT NULL DEFAULT 'latest',
  archive_key   TEXT NOT NULL DEFAULT '',
  checksum_sha  TEXT NOT NULL DEFAULT '',
  mcp_spec_json TEXT NOT NULL DEFAULT '',
  skill_count   INTEGER NOT NULL DEFAULT 0,
  created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, package_id)
);

CREATE INDEX IF NOT EXISTS idx_user_packages_scope
  ON user_packages (scope, package_id);

-- =============================================================================
-- 4. Per-workspace package synchronization state
-- =============================================================================
CREATE TABLE IF NOT EXISTS workspace_package_sync (
  workspace_id TEXT NOT NULL REFERENCES workspaces(workspace_id) ON DELETE CASCADE,
  user_id      TEXT NOT NULL,
  package_id   TEXT NOT NULL,
  checksum_sha TEXT NOT NULL DEFAULT '',
  status       TEXT NOT NULL DEFAULT 'PENDING', -- PENDING | SYNCING | SYNCED | FAILED
  last_error   TEXT NOT NULL DEFAULT '',
  updated_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (workspace_id, package_id)
);

CREATE INDEX IF NOT EXISTS idx_workspace_package_sync_user_pkg
  ON workspace_package_sync (user_id, package_id);

-- =============================================================================
-- 5. Dual-Role Grants & PG17 FORCE RLS (strict app.current_user_id isolation)
-- =============================================================================
GRANT SELECT, INSERT, UPDATE, DELETE ON user_packages, workspace_package_sync TO app_user, brain_worker;

-- user_packages RLS: SELECT allows GLOBAL or own USER; WRITE strictly own USER
ALTER TABLE user_packages ENABLE ROW LEVEL SECURITY;
ALTER TABLE user_packages FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS p_user_packages_select ON user_packages;
DROP POLICY IF EXISTS p_user_packages_write ON user_packages;
CREATE POLICY p_user_packages_select ON user_packages
  FOR SELECT TO app_user
  USING (scope = 'GLOBAL' OR user_id = current_setting('app.current_user_id', true));
CREATE POLICY p_user_packages_write ON user_packages
  FOR ALL TO app_user
  USING (scope = 'USER' AND user_id = current_setting('app.current_user_id', true))
  WITH CHECK (scope = 'USER' AND user_id = current_setting('app.current_user_id', true));

-- workspace_package_sync RLS: strictly owner user_id
ALTER TABLE workspace_package_sync ENABLE ROW LEVEL SECURITY;
ALTER TABLE workspace_package_sync FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS p_workspace_package_sync_iso ON workspace_package_sync;
CREATE POLICY p_workspace_package_sync_iso ON workspace_package_sync
  FOR ALL TO app_user
  USING (user_id = current_setting('app.current_user_id', true))
  WITH CHECK (user_id = current_setting('app.current_user_id', true));

-- mcp_servers RLS: SELECT allows GLOBAL or own USER; WRITE strictly own USER
DROP POLICY IF EXISTS p_mcp_servers_user_iso ON mcp_servers;
DROP POLICY IF EXISTS p_mcp_servers_select ON mcp_servers;
DROP POLICY IF EXISTS p_mcp_servers_write ON mcp_servers;
CREATE POLICY p_mcp_servers_select ON mcp_servers
  FOR SELECT TO app_user
  USING (tenant_scope = 'GLOBAL' OR user_id = current_setting('app.current_user_id', true));
CREATE POLICY p_mcp_servers_write ON mcp_servers
  FOR ALL TO app_user
  USING (tenant_scope = 'USER' AND user_id = current_setting('app.current_user_id', true))
  WITH CHECK (tenant_scope = 'USER' AND user_id = current_setting('app.current_user_id', true));

-- mcp_tool_cache RLS: split SELECT (GLOBAL or own USER) vs WRITE (strictly own USER)
DROP POLICY IF EXISTS p_mcp_tool_cache_user_iso ON mcp_tool_cache;
DROP POLICY IF EXISTS p_mcp_tool_cache_select ON mcp_tool_cache;
DROP POLICY IF EXISTS p_mcp_tool_cache_write ON mcp_tool_cache;
CREATE POLICY p_mcp_tool_cache_select ON mcp_tool_cache
  FOR SELECT TO app_user
  USING (EXISTS (
    SELECT 1 FROM mcp_servers m
    WHERE m.server_id = mcp_tool_cache.server_id
      AND (m.tenant_scope = 'GLOBAL' OR m.user_id = current_setting('app.current_user_id', true))
  ));
CREATE POLICY p_mcp_tool_cache_write ON mcp_tool_cache
  FOR ALL TO app_user
  USING (EXISTS (
    SELECT 1 FROM mcp_servers m
    WHERE m.server_id = mcp_tool_cache.server_id
      AND m.tenant_scope = 'USER'
      AND m.user_id = current_setting('app.current_user_id', true)
  ))
  WITH CHECK (EXISTS (
    SELECT 1 FROM mcp_servers m
    WHERE m.server_id = mcp_tool_cache.server_id
      AND m.tenant_scope = 'USER'
      AND m.user_id = current_setting('app.current_user_id', true)
  ));
