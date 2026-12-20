-- migrations/0005_skills_and_mcp_v2.sql
-- Lyon v7 Comprehensive Overhaul: M4 Dual-Channel Delivery & Timeout, M5 Three-Layer Skills, M6 Three-Dimensional MCP

-- =============================================================================
-- 1. M4: Multi-Bot & Swarm Dual-Channel Delivery + Timeout Settlement Columns
-- =============================================================================
ALTER TABLE bot_dispatches
  ADD COLUMN IF NOT EXISTS report_artifact_id TEXT REFERENCES artifacts(artifact_id),
  ADD COLUMN IF NOT EXISTS shared_path        TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS deadline_at        TIMESTAMPTZ,
  ADD COLUMN IF NOT EXISTS outcome_code       TEXT NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS idx_bot_dispatches_deadline
  ON bot_dispatches (deadline_at)
  WHERE status IN ('QUEUED', 'RUNNING') AND deadline_at IS NOT NULL;

ALTER TABLE swarm_workers
  ADD COLUMN IF NOT EXISTS report_artifact_id TEXT REFERENCES artifacts(artifact_id),
  ADD COLUMN IF NOT EXISTS shared_path        TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS deadline_at        TIMESTAMPTZ,
  ADD COLUMN IF NOT EXISTS outcome_code       TEXT NOT NULL DEFAULT '';

-- =============================================================================
-- 2. M5: Three-Layer Skills (Global Default + Per-Bot Binding + Revisions)
-- =============================================================================
ALTER TABLE skills
  ADD COLUMN IF NOT EXISTS slug                     TEXT,
  ADD COLUMN IF NOT EXISTS description              TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS body_md                  TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS default_global           BOOLEAN NOT NULL DEFAULT FALSE,
  ADD COLUMN IF NOT EXISTS environments             TEXT[] NOT NULL DEFAULT ARRAY['CLOUD','LOCAL'],
  ADD COLUMN IF NOT EXISTS disable_model_invocation BOOLEAN NOT NULL DEFAULT FALSE,
  ADD COLUMN IF NOT EXISTS source                   TEXT NOT NULL DEFAULT 'USER', -- SYSTEM | USER | BOT_DRAFT | GIT
  ADD COLUMN IF NOT EXISTS status                   TEXT NOT NULL DEFAULT 'ACTIVE', -- ACTIVE | DRAFT | ARCHIVED
  ADD COLUMN IF NOT EXISTS updated_at               TIMESTAMPTZ NOT NULL DEFAULT now();

UPDATE skills SET slug = lower(regexp_replace(name, '[^a-zA-Z0-9_-]+', '-', 'g'))
  WHERE slug IS NULL OR slug = '';
UPDATE skills SET description = summary WHERE description = '' AND summary <> '';

CREATE UNIQUE INDEX IF NOT EXISTS idx_skills_owner_slug
  ON skills (COALESCE(owner_user_id, ''), slug)
  WHERE status <> 'ARCHIVED';

CREATE TABLE IF NOT EXISTS skill_revisions (
  skill_id    TEXT NOT NULL REFERENCES skills(skill_id) ON DELETE CASCADE,
  revision    INT  NOT NULL,
  author_kind TEXT NOT NULL, -- PERSON | BOT
  author_id   TEXT NOT NULL DEFAULT '',
  description TEXT NOT NULL DEFAULT '',
  body_md     TEXT NOT NULL,
  content_sha TEXT NOT NULL,
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (skill_id, revision)
);

CREATE TABLE IF NOT EXISTS bot_skill_bindings (
  user_id    TEXT NOT NULL,
  bot_id     TEXT NOT NULL REFERENCES bots(bot_id) ON DELETE CASCADE,
  skill_id   TEXT NOT NULL REFERENCES skills(skill_id) ON DELETE CASCADE,
  mode       TEXT NOT NULL DEFAULT 'ATTACHED', -- ATTACHED | PINNED_ALWAYS | DISABLED
  pinned_rev INT,
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (bot_id, skill_id)
);
CREATE INDEX IF NOT EXISTS idx_bot_skill_bindings_user_bot ON bot_skill_bindings (user_id, bot_id);

-- =============================================================================
-- 3. M6: Three-Dimensional MCP (Scope x Placement x Per-Tool Permissions + Cache)
-- =============================================================================
CREATE TABLE IF NOT EXISTS mcp_servers (
  server_id           TEXT PRIMARY KEY,
  user_id             TEXT NOT NULL,
  name                TEXT NOT NULL,
  scope_default       TEXT NOT NULL DEFAULT 'GLOBAL', -- GLOBAL | OPT_IN
  transport           TEXT NOT NULL,                  -- STDIO | STREAMABLE_HTTP | HTTP_SSE
  placement           TEXT NOT NULL DEFAULT 'AUTO',   -- AUTO | CLOUD_GATEWAY | CLOUD_WORKSPACE | LOCAL_DAEMON
  endpoint_url        TEXT NOT NULL DEFAULT '',
  command_json        JSONB NOT NULL DEFAULT '{}'::jsonb,
  headers_json        JSONB NOT NULL DEFAULT '{}'::jsonb,
  secret_ref          TEXT NOT NULL DEFAULT '',
  custom_instructions TEXT NOT NULL DEFAULT '',
  config_sha256       TEXT NOT NULL DEFAULT '',
  enabled             BOOLEAN NOT NULL DEFAULT TRUE,
  created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (user_id, name)
);
CREATE INDEX IF NOT EXISTS idx_mcp_servers_user ON mcp_servers (user_id) WHERE enabled = TRUE;

CREATE TABLE IF NOT EXISTS bot_mcp_bindings (
  user_id               TEXT NOT NULL,
  bot_id                TEXT NOT NULL REFERENCES bots(bot_id) ON DELETE CASCADE,
  server_id             TEXT NOT NULL REFERENCES mcp_servers(server_id) ON DELETE CASCADE,
  enabled               BOOLEAN NOT NULL DEFAULT TRUE,
  placement_override    TEXT,
  disabled_tools        TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[],
  tool_permissions_json JSONB NOT NULL DEFAULT '{}'::jsonb, -- {"tool_name": "ALLOW"|"ASK"|"DENY"}
  updated_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (bot_id, server_id)
);
CREATE INDEX IF NOT EXISTS idx_bot_mcp_bindings_user_bot ON bot_mcp_bindings (user_id, bot_id);

CREATE TABLE IF NOT EXISTS mcp_tool_cache (
  server_id         TEXT NOT NULL REFERENCES mcp_servers(server_id) ON DELETE CASCADE,
  tool_name         TEXT NOT NULL,
  description       TEXT NOT NULL DEFAULT '',
  input_schema_json JSONB NOT NULL DEFAULT '{}'::jsonb,
  annotations_json  JSONB NOT NULL DEFAULT '{}'::jsonb, -- readOnlyHint / destructiveHint
  fetched_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (server_id, tool_name)
);

-- =============================================================================
-- 4. Dual-Role Grants & PG17 Row Level Security (app_user isolated, brain_worker BYPASSRLS)
-- =============================================================================
DO $$
DECLARE tbl TEXT;
BEGIN
  FOREACH tbl IN ARRAY ARRAY[
    'skill_revisions','bot_skill_bindings','mcp_servers','bot_mcp_bindings','mcp_tool_cache'
  ] LOOP
    EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %I TO app_user, brain_worker', tbl);
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', tbl);
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', tbl);
    EXECUTE format('DROP POLICY IF EXISTS p_%I_user_iso ON %I', tbl, tbl);
  END LOOP;
END $$;

CREATE POLICY p_bot_skill_bindings_user_iso ON bot_skill_bindings FOR ALL TO app_user
  USING (user_id = current_setting('app.current_user_id', true))
  WITH CHECK (user_id = current_setting('app.current_user_id', true));

CREATE POLICY p_mcp_servers_user_iso ON mcp_servers FOR ALL TO app_user
  USING (user_id = current_setting('app.current_user_id', true))
  WITH CHECK (user_id = current_setting('app.current_user_id', true));

CREATE POLICY p_bot_mcp_bindings_user_iso ON bot_mcp_bindings FOR ALL TO app_user
  USING (user_id = current_setting('app.current_user_id', true))
  WITH CHECK (user_id = current_setting('app.current_user_id', true));

CREATE POLICY p_skill_revisions_user_iso ON skill_revisions FOR ALL TO app_user
  USING (EXISTS (
    SELECT 1 FROM skills s
    WHERE s.skill_id = skill_revisions.skill_id
      AND (s.owner_user_id IS NULL OR s.owner_user_id = current_setting('app.current_user_id', true))
  ))
  WITH CHECK (EXISTS (
    SELECT 1 FROM skills s
    WHERE s.skill_id = skill_revisions.skill_id
      AND (s.owner_user_id IS NULL OR s.owner_user_id = current_setting('app.current_user_id', true))
  ));

CREATE POLICY p_mcp_tool_cache_user_iso ON mcp_tool_cache FOR ALL TO app_user
  USING (EXISTS (SELECT 1 FROM mcp_servers m WHERE m.server_id = mcp_tool_cache.server_id))
  WITH CHECK (EXISTS (SELECT 1 FROM mcp_servers m WHERE m.server_id = mcp_tool_cache.server_id));
