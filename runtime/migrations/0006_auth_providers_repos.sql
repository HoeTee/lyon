-- migrations/0006_auth_providers_repos.sql
-- Multi-user Auth (Password + GitHub Device Flow + Google/OIDC), Dynamic OpenAI-Compatible Providers/Models, Multi-Repo Git Connections & Bindings

-- =============================================================================
-- 1. Multi-User Accounts, Linked Social/OIDC Identities & Revocable Device Tokens
-- =============================================================================
CREATE TABLE IF NOT EXISTS users (
  user_id       TEXT PRIMARY KEY,
  username      TEXT NOT NULL,
  email         TEXT NOT NULL DEFAULT '',
  display_name  TEXT NOT NULL DEFAULT '',
  password_hash TEXT NOT NULL DEFAULT '',
  role          TEXT NOT NULL DEFAULT 'user',   -- user | admin
  status        TEXT NOT NULL DEFAULT 'ACTIVE', -- ACTIVE | DISABLED
  created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_users_username_lower ON users (lower(username));
CREATE INDEX IF NOT EXISTS idx_users_email_lower ON users (lower(email)) WHERE email <> '';

CREATE TABLE IF NOT EXISTS auth_identities (
  identity_id      TEXT PRIMARY KEY,
  user_id          TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
  provider         TEXT NOT NULL, -- github | google | oidc
  provider_subject TEXT NOT NULL,
  username         TEXT NOT NULL DEFAULT '',
  email            TEXT NOT NULL DEFAULT '',
  access_token_enc TEXT NOT NULL DEFAULT '',
  created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (provider, provider_subject)
);
CREATE INDEX IF NOT EXISTS idx_auth_identities_user ON auth_identities (user_id);

CREATE TABLE IF NOT EXISTS user_tokens (
  token_id     TEXT PRIMARY KEY,
  user_id      TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
  device_name  TEXT NOT NULL DEFAULT 'cli',
  token_hash   TEXT NOT NULL UNIQUE,
  last_used_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  expires_at   TIMESTAMPTZ NOT NULL,
  revoked_at   TIMESTAMPTZ,
  created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_user_tokens_user ON user_tokens (user_id) WHERE revoked_at IS NULL;

-- =============================================================================
-- 2. Dynamic LLM Providers & Models (OpenCode-style Provider -> Models hierarchy)
-- =============================================================================
CREATE TABLE IF NOT EXISTS llm_providers (
  provider_id TEXT PRIMARY KEY,
  user_id     TEXT NOT NULL,
  scope       TEXT NOT NULL DEFAULT 'USER', -- USER | GLOBAL
  slug        TEXT NOT NULL,
  name        TEXT NOT NULL,
  preset      TEXT NOT NULL DEFAULT 'custom',
  base_url    TEXT NOT NULL,
  api_type    TEXT NOT NULL DEFAULT 'chat', -- chat | responses
  api_key_enc TEXT NOT NULL DEFAULT '',
  key_hint    TEXT NOT NULL DEFAULT '',
  enabled     BOOLEAN NOT NULL DEFAULT TRUE,
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (user_id, scope, slug)
);
CREATE INDEX IF NOT EXISTS idx_llm_providers_user_scope ON llm_providers (user_id, scope) WHERE enabled = TRUE;

CREATE TABLE IF NOT EXISTS llm_models (
  model_uid        TEXT PRIMARY KEY,
  model_id         TEXT NOT NULL, -- namespaced "<provider_slug>/<upstream_model>"
  provider_id      TEXT NOT NULL REFERENCES llm_providers(provider_id) ON DELETE CASCADE,
  user_id          TEXT NOT NULL,
  scope            TEXT NOT NULL DEFAULT 'USER', -- USER | GLOBAL
  upstream_model   TEXT NOT NULL,
  display_name     TEXT NOT NULL DEFAULT '',
  context_window   INT  NOT NULL DEFAULT 128000,
  is_default       BOOLEAN NOT NULL DEFAULT FALSE,
  enabled          BOOLEAN NOT NULL DEFAULT TRUE,
  last_verified_at TIMESTAMPTZ,
  created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (user_id, scope, model_id)
);
CREATE INDEX IF NOT EXISTS idx_llm_models_provider ON llm_models (provider_id);
CREATE INDEX IF NOT EXISTS idx_llm_models_user_scope ON llm_models (user_id, scope) WHERE enabled = TRUE;

-- =============================================================================
-- 3. Multi-Repo Git Connections & Workspace Repository Bindings
-- =============================================================================
CREATE TABLE IF NOT EXISTS git_connections (
  conn_id    TEXT PRIMARY KEY,
  user_id    TEXT NOT NULL,
  provider   TEXT NOT NULL, -- github | gitlab | gitee | generic
  host       TEXT NOT NULL DEFAULT 'github.com',
  username   TEXT NOT NULL DEFAULT '',
  email      TEXT NOT NULL DEFAULT '',
  token_enc  TEXT NOT NULL DEFAULT '',
  token_hint TEXT NOT NULL DEFAULT '',
  scopes     TEXT NOT NULL DEFAULT '',
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (user_id, provider, host, username)
);
CREATE INDEX IF NOT EXISTS idx_git_connections_user ON git_connections (user_id);

CREATE TABLE IF NOT EXISTS workspace_repos (
  repo_id        TEXT PRIMARY KEY,
  workspace_id   TEXT NOT NULL REFERENCES workspaces(workspace_id) ON DELETE CASCADE,
  user_id        TEXT NOT NULL,
  conn_id        TEXT REFERENCES git_connections(conn_id) ON DELETE SET NULL,
  mount_dir      TEXT NOT NULL, -- e.g. "repos/HoeTee--lyon" or "." for local root
  repo_url       TEXT NOT NULL, -- clean HTTPS URL, NEVER embeds credentials
  owner          TEXT NOT NULL DEFAULT '',
  name           TEXT NOT NULL DEFAULT '',
  default_branch TEXT NOT NULL DEFAULT 'main',
  active_branch  TEXT NOT NULL DEFAULT 'main',
  is_active      BOOLEAN NOT NULL DEFAULT FALSE,
  last_synced_at TIMESTAMPTZ,
  created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (workspace_id, mount_dir)
);
CREATE INDEX IF NOT EXISTS idx_workspace_repos_ws ON workspace_repos (workspace_id, user_id);

-- =============================================================================
-- 4. Dual-Role Grants & Row Level Security
-- =============================================================================
GRANT SELECT, INSERT, UPDATE, DELETE ON
  users, auth_identities, user_tokens,
  llm_providers, llm_models,
  git_connections, workspace_repos
TO app_user, brain_worker;

DO $$
DECLARE tbl TEXT;
BEGIN
  FOREACH tbl IN ARRAY ARRAY['git_connections', 'workspace_repos'] LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', tbl);
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', tbl);
    EXECUTE format('DROP POLICY IF EXISTS rls_user_isolation ON %I', tbl);
    EXECUTE format(
      'CREATE POLICY rls_user_isolation ON %I FOR ALL TO app_user USING (user_id = current_setting(''app.current_user_id'', true)) WITH CHECK (user_id = current_setting(''app.current_user_id'', true))',
      tbl
    );
  END LOOP;

  FOREACH tbl IN ARRAY ARRAY['llm_providers', 'llm_models'] LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', tbl);
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', tbl);
    EXECUTE format('DROP POLICY IF EXISTS rls_user_or_global_read ON %I', tbl);
    EXECUTE format(
      'CREATE POLICY rls_user_or_global_read ON %I FOR SELECT TO app_user USING (scope = ''GLOBAL'' OR user_id = current_setting(''app.current_user_id'', true))',
      tbl
    );
    EXECUTE format('DROP POLICY IF EXISTS rls_user_write ON %I', tbl);
    EXECUTE format(
      'CREATE POLICY rls_user_write ON %I FOR ALL TO app_user USING (user_id = current_setting(''app.current_user_id'', true)) WITH CHECK (user_id = current_setting(''app.current_user_id'', true))',
      tbl
    );
  END LOOP;
END $$;
