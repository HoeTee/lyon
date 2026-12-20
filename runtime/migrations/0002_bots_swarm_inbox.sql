-- migrations/0002_bots_swarm_inbox.sql
-- lyon-core v4.2+ Grok Bot Orchestration Layer (6 Additive Tables + RLS)

ALTER TABLE sessions ADD COLUMN IF NOT EXISTS last_feed_seq BIGINT NOT NULL DEFAULT 0;

ALTER TABLE threads
    ADD COLUMN IF NOT EXISTS kind             TEXT NOT NULL DEFAULT 'BOT_MAIN', -- BOT_MAIN / SWARM_WORKER / FORK
    ADD COLUMN IF NOT EXISTS lifecycle_status TEXT NOT NULL DEFAULT 'ACTIVE',   -- ACTIVE/REMOVING/QUARANTINED_UNKNOWN/ARCHIVING/REMOVED
    ADD COLUMN IF NOT EXISTS owner_bot_id     TEXT,
    ADD COLUMN IF NOT EXISTS parent_step_id   TEXT;

DROP INDEX IF EXISTS idx_threads_ready;
CREATE INDEX idx_threads_ready ON threads (next_ready_at)
    WHERE next_ready_at IS NOT NULL AND blocked_unknown = FALSE AND lifecycle_status = 'ACTIVE';

DROP INDEX IF EXISTS idx_threads_orphan_lease;
CREATE INDEX idx_threads_orphan_lease ON threads (lease_expires_at)
    WHERE lease_owner IS NOT NULL AND blocked_unknown = FALSE AND lifecycle_status = 'ACTIVE';

ALTER TABLE control_inbox
    ADD COLUMN IF NOT EXISTS sender_kind TEXT NOT NULL DEFAULT 'HUMAN', -- HUMAN / BOT / SWARM / SYSTEM
    ADD COLUMN IF NOT EXISTS sender_id   TEXT,
    ADD COLUMN IF NOT EXISTS hop_count   INT NOT NULL DEFAULT 0;

ALTER TABLE audit_transcripts ADD COLUMN IF NOT EXISTS bot_id TEXT;

-- 18. 平级持久化 Bot 身份表（1:1 绑定主 Thread，无子 Bot 血缘嵌套列）
CREATE TABLE IF NOT EXISTS bots (
    bot_id           TEXT PRIMARY KEY,
    user_id          TEXT NOT NULL,
    session_id       TEXT NOT NULL REFERENCES sessions(session_id),
    thread_id        TEXT NOT NULL UNIQUE REFERENCES threads(thread_id),
    slug             TEXT NOT NULL,
    is_primary       BOOLEAN NOT NULL DEFAULT FALSE,
    lifecycle_status TEXT NOT NULL DEFAULT 'ACTIVE',
    profile_json     JSONB NOT NULL DEFAULT '{}'::jsonb,
    progress_json    JSONB NOT NULL DEFAULT '{}'::jsonb,
    budget_micros    BIGINT,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_bots_active_slug ON bots (session_id, slug) WHERE lifecycle_status <> 'REMOVED';
CREATE INDEX IF NOT EXISTS idx_bots_session_active ON bots (session_id, created_at) WHERE lifecycle_status <> 'REMOVED';

-- 19. 工作区与 Worktree 挂载表（1:N worktree，借用占 0 容器配额）
CREATE TABLE IF NOT EXISTS workspace_mounts (
    mount_id          TEXT PRIMARY KEY,
    user_id           TEXT NOT NULL,
    workspace_id      TEXT NOT NULL REFERENCES workspaces(workspace_id),
    thread_id         TEXT NOT NULL REFERENCES threads(thread_id),
    alias             TEXT NOT NULL DEFAULT 'default',
    mount_mode        TEXT NOT NULL, -- OWNED / BORROWED_WORKTREE / BORROWED_RO
    worktree_rel_path TEXT,
    base_commit       TEXT,
    status            TEXT NOT NULL DEFAULT 'ACTIVE', -- ACTIVE / MERGED / DISCARDED
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (thread_id, alias)
);
CREATE INDEX IF NOT EXISTS idx_ws_mounts_active ON workspace_mounts (workspace_id) WHERE status = 'ACTIVE';

-- 20. 后台 Swarm 并行作业主表
CREATE TABLE IF NOT EXISTS swarm_jobs (
    job_id           TEXT PRIMARY KEY,
    user_id          TEXT NOT NULL,
    session_id       TEXT NOT NULL REFERENCES sessions(session_id),
    parent_thread_id TEXT NOT NULL REFERENCES threads(thread_id),
    parent_turn_id   TEXT NOT NULL REFERENCES turns(turn_id),
    status           TEXT NOT NULL, -- RUNNING / COMPLETED / PARTIAL / CANCELLED
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    ended_at         TIMESTAMPTZ
);

-- 21. 后台 Swarm 工兵明细表（短命，所属 Bot 可随时强杀）
CREATE TABLE IF NOT EXISTS swarm_workers (
    worker_id        TEXT PRIMARY KEY,
    job_id           TEXT NOT NULL REFERENCES swarm_jobs(job_id),
    user_id          TEXT NOT NULL,
    thread_id        TEXT NOT NULL UNIQUE REFERENCES threads(thread_id),
    mount_id         TEXT REFERENCES workspace_mounts(mount_id),
    role_desc        TEXT NOT NULL,
    status           TEXT NOT NULL, -- QUEUED / RUNNING / SUCCEEDED / FAILED / CANCELLED
    telemetry_json   JSONB NOT NULL DEFAULT '{}'::jsonb,
    summary_text     TEXT,
    diff_artifact_id TEXT REFERENCES artifacts(artifact_id),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_swarm_workers_job ON swarm_workers (job_id, status);

-- 22. 统一 "Needs You" 收件箱（收口 5 类人工介入项；部分唯一索引允许同类后续再次触发）
CREATE TABLE IF NOT EXISTS user_inbox_items (
    item_id      TEXT PRIMARY KEY,
    user_id      TEXT NOT NULL,
    session_id   TEXT NOT NULL REFERENCES sessions(session_id),
    thread_id    TEXT NOT NULL REFERENCES threads(thread_id),
    bot_id       TEXT REFERENCES bots(bot_id),
    kind         TEXT NOT NULL, -- APPROVAL / QUESTION / MCP_TRUST / UNKNOWN_RECONCILE / BOT_ESCALATION
    priority     INT NOT NULL DEFAULT 50,
    dedup_key    TEXT NOT NULL,
    title        TEXT NOT NULL,
    payload_json JSONB NOT NULL,
    lineage_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    status       TEXT NOT NULL DEFAULT 'OPEN', -- OPEN / RESOLVED / CANCELLED
    resolved_by  TEXT,                         -- 强制 HUMAN_ORIGIN
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    resolved_at  TIMESTAMPTZ
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_inbox_user_dedup_open ON user_inbox_items (user_id, dedup_key) WHERE status = 'OPEN';
CREATE INDEX IF NOT EXISTS idx_inbox_user_open ON user_inbox_items (user_id, priority DESC, created_at ASC) WHERE status = 'OPEN';

-- 23. 双平面 SSE 平面 1：严格行锁保序低频事件流（零 MVCC 跳号）
CREATE TABLE IF NOT EXISTS session_feed (
    session_id  TEXT NOT NULL REFERENCES sessions(session_id),
    feed_seq    BIGINT NOT NULL,
    user_id     TEXT NOT NULL,
    kind        TEXT NOT NULL,
    payload     JSONB NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (session_id, feed_seq)
);

-- 赋权与 RLS 行级安全
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO app_user, brain_worker;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO app_user, brain_worker;

DO $$
DECLARE tbl TEXT;
BEGIN
  FOREACH tbl IN ARRAY ARRAY[
    'bots','workspace_mounts','swarm_jobs','swarm_workers','user_inbox_items','session_feed'
  ] LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', tbl);
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', tbl);
    EXECUTE format('DROP POLICY IF EXISTS p_%I_user_iso ON %I', tbl, tbl);
    EXECUTE format(
      'CREATE POLICY p_%I_user_iso ON %I FOR ALL TO app_user '
      'USING (user_id = current_setting(''app.current_user_id'', true)) '
      'WITH CHECK (user_id = current_setting(''app.current_user_id'', true))',
      tbl, tbl
    );
  END LOOP;
END $$;
