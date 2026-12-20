-- migrations/0001_init.sql
-- lyon-core v4.2+ Core Kernel Schema (17 Tables + Partitions + P0 Guards + Dual-Role PG RLS)

-- 0. Ensure dual database roles exist (idempotent for fresh PG instances)
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'app_user') THEN
        CREATE ROLE app_user NOINHERIT;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'brain_worker') THEN
        CREATE ROLE brain_worker NOINHERIT BYPASSRLS;
    END IF;
END $$;

-- 1. 会话容器（纯个人 user_id 强隔离）
CREATE TABLE IF NOT EXISTS sessions (
    session_id           TEXT PRIMARY KEY,
    user_id              TEXT NOT NULL,
    default_workspace_id TEXT,
    cloud_workspace_id   TEXT,
    channel_json         JSONB NOT NULL DEFAULT '{}'::jsonb,
    status               TEXT NOT NULL DEFAULT 'OPEN', -- OPEN / CLOSED
    created_at           TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_sessions_user ON sessions (user_id, created_at DESC);

-- 2. 工作区执行面注册表（D12：统一 LOCAL 与 CLOUD 双执行面）
CREATE TABLE IF NOT EXISTS workspaces (
    workspace_id       TEXT PRIMARY KEY,
    user_id            TEXT NOT NULL,
    session_id         TEXT REFERENCES sessions(session_id),
    execution_kind     TEXT NOT NULL,                    -- LOCAL / CLOUD
    provisioner        TEXT NOT NULL,                    -- local-daemon / k8s-pod / incus
    status             TEXT NOT NULL,                    -- CREATING / RUNNING / DRAINING / SLEEPING / WAKING / OFFLINE / DELETED
    instance_ref       TEXT,
    daemon_token_hash  TEXT,
    trusted_mcp_sha    TEXT,
    latest_snapshot_id TEXT,
    local_root_hint    TEXT,
    os_arch            TEXT,
    policy_profile     TEXT NOT NULL DEFAULT 'default',  -- CLOUD: default; LOCAL: local_whitelist
    last_seen_at       TIMESTAMPTZ,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_workspaces_user_status ON workspaces (user_id, status);

-- 3. Thread 对话线（分布式 Lease + Fencing Epoch + last_event_seq 归属单位）
CREATE TABLE IF NOT EXISTS threads (
    thread_id        TEXT PRIMARY KEY,
    user_id          TEXT NOT NULL,
    session_id       TEXT NOT NULL REFERENCES sessions(session_id),
    parent_thread_id TEXT REFERENCES threads(thread_id),
    fork_from_seq    BIGINT,
    agent_name       TEXT NOT NULL DEFAULT 'default',
    loaded_mcp_tools JSONB NOT NULL DEFAULT '[]'::jsonb,
    active_serial    BIGINT NOT NULL DEFAULT 0,
    last_event_seq   BIGINT NOT NULL DEFAULT 0,
    lease_owner      TEXT,
    lease_epoch      BIGINT NOT NULL DEFAULT 0,
    lease_expires_at TIMESTAMPTZ,
    next_ready_at    TIMESTAMPTZ,
    blocked_unknown  BOOLEAN NOT NULL DEFAULT FALSE,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_threads_ready ON threads (next_ready_at)
    WHERE next_ready_at IS NOT NULL AND blocked_unknown = FALSE;
CREATE INDEX IF NOT EXISTS idx_threads_orphan_lease ON threads (lease_expires_at)
    WHERE lease_owner IS NOT NULL AND blocked_unknown = FALSE;

-- 4. 通用 API 写幂等表（覆盖非 Thread 写接口）
CREATE TABLE IF NOT EXISTS idempotency_keys (
    user_id       TEXT NOT NULL,
    scope_key     TEXT NOT NULL,
    request_id    TEXT NOT NULL,
    payload_sha   TEXT NOT NULL,
    status_code   INT NOT NULL,
    response_json JSONB NOT NULL,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at    TIMESTAMPTZ NOT NULL DEFAULT now() + interval '24 hours',
    PRIMARY KEY (user_id, scope_key, request_id)
);

-- 5. 统一持久化收件箱（幂等去重 + 原回执）
CREATE TABLE IF NOT EXISTS control_inbox (
    id            BIGSERIAL PRIMARY KEY,
    user_id       TEXT NOT NULL,
    thread_id     TEXT NOT NULL REFERENCES threads(thread_id),
    request_id    TEXT NOT NULL,
    payload_sha   TEXT NOT NULL,
    turn_id       TEXT,
    kind          TEXT NOT NULL, -- SUBMIT/STEER/CANCEL/PAUSE/RESUME/RESPOND/SYSTEM_EVENT/BOT_MESSAGE
    payload       JSONB NOT NULL,
    response_json JSONB,
    status        TEXT NOT NULL DEFAULT 'PENDING', -- PENDING/CONSUMED/REJECTED
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (thread_id, request_id)
);
CREATE INDEX IF NOT EXISTS idx_inbox_thread_pending ON control_inbox (thread_id, id) WHERE status = 'PENDING';

-- 6. Turn 逻辑任务（单活跃硬约束 + 跨机连崩熔断 + 无进展追踪）
CREATE TABLE IF NOT EXISTS turns (
    turn_id            TEXT PRIMARY KEY,
    user_id            TEXT NOT NULL,
    thread_id          TEXT NOT NULL REFERENCES threads(thread_id),
    status             TEXT NOT NULL, -- QUEUED/RUNNING/WAITING/PAUSED/SUCCEEDED/FAILED/CANCELLED
    revision           BIGINT NOT NULL DEFAULT 1,
    serial             BIGINT NOT NULL DEFAULT 0,
    failures           INT NOT NULL DEFAULT 0,
    max_retries        INT NOT NULL DEFAULT 3,
    no_progress_streak INT NOT NULL DEFAULT 0,
    last_error_digest  TEXT,
    same_error_streak  INT NOT NULL DEFAULT 0,
    retry_at           TIMESTAMPTZ,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_turns_thread_created ON turns (thread_id, created_at);
CREATE UNIQUE INDEX IF NOT EXISTS idx_turns_one_active ON turns (thread_id)
    WHERE status IN ('RUNNING', 'WAITING', 'PAUSED');

-- 7. Run 单次进程执行段
CREATE TABLE IF NOT EXISTS runs (
    run_id          TEXT PRIMARY KEY,
    user_id         TEXT NOT NULL,
    turn_id         TEXT NOT NULL REFERENCES turns(turn_id),
    previous_run_id TEXT,
    owner_node      TEXT NOT NULL,
    lease_epoch     BIGINT NOT NULL,
    status          TEXT NOT NULL, -- RUNNING/STOPPED/COMPLETED/LOST/FAILED
    started_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    ended_at        TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_runs_turn_started ON runs (turn_id, started_at);

-- 8. Checkpoint 断点基线
CREATE TABLE IF NOT EXISTS checkpoints (
    thread_id   TEXT NOT NULL REFERENCES threads(thread_id),
    seq         BIGINT NOT NULL,
    user_id     TEXT NOT NULL,
    state_json  JSONB NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (thread_id, seq)
);

-- 9. Effect Sandwich 防重、Codemode Journal 重放与 D5 UNKNOWN 核账表
CREATE TABLE IF NOT EXISTS tool_steps (
    step_id              TEXT PRIMARY KEY,
    user_id              TEXT NOT NULL,
    thread_id            TEXT NOT NULL REFERENCES threads(thread_id),
    turn_id              TEXT NOT NULL REFERENCES turns(turn_id),
    run_id               TEXT NOT NULL REFERENCES runs(run_id),
    workspace_id         TEXT REFERENCES workspaces(workspace_id),
    call_id              TEXT NOT NULL DEFAULT '',
    batch_index          INT NOT NULL DEFAULT 0,
    parent_step_id       TEXT REFERENCES tool_steps(step_id),
    call_seq             INT NOT NULL DEFAULT 0,
    is_codemode          BOOLEAN NOT NULL DEFAULT FALSE,
    script_source        TEXT,
    tool_name            TEXT NOT NULL,
    idempotent           BOOLEAN NOT NULL DEFAULT FALSE,
    concurrency_mode     TEXT NOT NULL DEFAULT 'exclusive',
    status               TEXT NOT NULL, -- WAITING_APPROVAL/PENDING/COMPLETED/FAILED/CANCELLED/UNKNOWN
    is_error             BOOLEAN NOT NULL DEFAULT FALSE,
    args_json            JSONB,
    args_digest          TEXT NOT NULL,
    remote_handle        TEXT,
    output_offset        BIGINT NOT NULL DEFAULT 0,
    unknown_probes       INT NOT NULL DEFAULT 0,
    next_probe_at        TIMESTAMPTZ,
    reconciled_by        TEXT,
    reconcile_evidence   TEXT,
    artifact_id          TEXT,
    result_summary       TEXT,
    model_content        TEXT,
    codemode_result_json JSONB,
    ui_meta              JSONB NOT NULL DEFAULT '{}'::jsonb,
    error_code           TEXT,
    internal_reason      TEXT,
    result_event_seq     BIGINT,
    created_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at           TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_tool_steps_turn_batch ON tool_steps (turn_id, batch_index);
CREATE INDEX IF NOT EXISTS idx_tool_steps_unknown ON tool_steps (next_probe_at)
    WHERE status = 'UNKNOWN' AND unknown_probes < 8;
CREATE UNIQUE INDEX IF NOT EXISTS idx_tool_steps_journal ON tool_steps (parent_step_id, call_seq)
    WHERE parent_step_id IS NOT NULL;

-- 10. HITL 交互挂起表（审批 / 提问 / MCP 首次信任）
CREATE TABLE IF NOT EXISTS interactions (
    interaction_id TEXT PRIMARY KEY,
    user_id        TEXT NOT NULL,
    thread_id      TEXT NOT NULL REFERENCES threads(thread_id),
    turn_id        TEXT NOT NULL REFERENCES turns(turn_id),
    step_id        TEXT REFERENCES tool_steps(step_id),
    kind           TEXT NOT NULL, -- APPROVAL / QUESTION / MCP_TRUST
    prompt_json    JSONB NOT NULL,
    status         TEXT NOT NULL DEFAULT 'PENDING', -- PENDING / RESOLVED / CANCELLED
    decision_json  JSONB,
    resolved_by    TEXT,          -- 强制 HUMAN_ORIGIN
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    resolved_at    TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_interactions_thread_pending ON interactions (thread_id) WHERE status = 'PENDING';

-- 11. 持久事件流（单 Thread 游标回放）
CREATE TABLE IF NOT EXISTS events (
    thread_id   TEXT NOT NULL REFERENCES threads(thread_id),
    seq         BIGINT NOT NULL,
    user_id     TEXT NOT NULL,
    turn_id     TEXT,
    run_id      TEXT,
    step_id     TEXT,
    kind        TEXT NOT NULL,
    status      TEXT NOT NULL DEFAULT 'COMMITTED',
    payload     JSONB NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (thread_id, seq)
);

-- 12. 前端/CLI 展示投影快照
CREATE TABLE IF NOT EXISTS projections (
    thread_id     TEXT PRIMARY KEY REFERENCES threads(thread_id),
    user_id       TEXT NOT NULL,
    last_seq      BIGINT NOT NULL DEFAULT 0,
    snapshot_json JSONB NOT NULL,
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 13. V1 默认脱敏审计分区表（含初始月分区 + 兜底 DEFAULT 分区）
CREATE TABLE IF NOT EXISTS audit_transcripts (
    id            BIGSERIAL,
    user_id       TEXT NOT NULL,
    session_id    TEXT NOT NULL,
    thread_id     TEXT NOT NULL,
    turn_id       TEXT,
    trace_id      TEXT,
    model         TEXT,
    kind          TEXT NOT NULL,
    redacted      JSONB NOT NULL,
    tokens_in     INT DEFAULT 0,
    tokens_out    INT DEFAULT 0,
    cached_tokens INT DEFAULT 0,
    cost_micros   BIGINT DEFAULT 0,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (id, created_at)
) PARTITION BY RANGE (created_at);
CREATE INDEX IF NOT EXISTS idx_audit_user_created ON audit_transcripts (user_id, created_at DESC);
CREATE TABLE IF NOT EXISTS audit_transcripts_2026_12 PARTITION OF audit_transcripts
    FOR VALUES FROM ('2026-12-01') TO ('2027-01-01');
CREATE TABLE IF NOT EXISTS audit_transcripts_default PARTITION OF audit_transcripts DEFAULT;

-- 14. 公共/个人远程 MCP 登记表
CREATE TABLE IF NOT EXISTS mcp_bindings (
    binding_id   TEXT PRIMARY KEY,
    scope_kind   TEXT NOT NULL, -- GLOBAL / USER / SESSION
    scope_id     TEXT NOT NULL,
    user_id      TEXT,
    name         TEXT NOT NULL,
    transport    TEXT NOT NULL, -- HTTP_SSE / STREAMABLE_HTTP
    endpoint_url TEXT NOT NULL,
    secret_ref   TEXT,
    enabled      BOOLEAN NOT NULL DEFAULT TRUE,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (scope_kind, scope_id, name)
);
CREATE INDEX IF NOT EXISTS idx_mcp_bindings_scope ON mcp_bindings (scope_kind, scope_id) WHERE enabled = TRUE;

-- 15. 平台公共 / 个人已发布 Skill 内容寻址目录表
CREATE TABLE IF NOT EXISTS skills (
    skill_id      TEXT PRIMARY KEY,
    owner_user_id TEXT,
    name          TEXT NOT NULL,
    version       TEXT NOT NULL,
    content_sha   TEXT NOT NULL,
    artifact_uri  TEXT NOT NULL,
    summary       TEXT NOT NULL,
    enabled       BOOLEAN NOT NULL DEFAULT TRUE,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE NULLS NOT DISTINCT (owner_user_id, name, version)
);

-- 16. 上传文件与大产物索引表（实体直传 OSS users/{user_id}/...）
CREATE TABLE IF NOT EXISTS artifacts (
    artifact_id  TEXT PRIMARY KEY,
    user_id      TEXT NOT NULL,
    workspace_id TEXT,
    session_id   TEXT,
    kind         TEXT NOT NULL, -- UPLOAD / SPILL_LOG / GENERATED_FILE / SWARM_DIFF / SYNC_BUNDLE
    filename     TEXT NOT NULL,
    mime_type    TEXT,
    size_bytes   BIGINT NOT NULL,
    content_sha  TEXT NOT NULL,
    oss_key      TEXT NOT NULL,
    expires_at   TIMESTAMPTZ,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_artifacts_user_ws ON artifacts (user_id, workspace_id, created_at DESC);

-- 17. 云工作区增量备份快照表
CREATE TABLE IF NOT EXISTS workspace_snapshots (
    snapshot_id   TEXT PRIMARY KEY,
    user_id       TEXT NOT NULL,
    workspace_id  TEXT NOT NULL REFERENCES workspaces(workspace_id),
    trigger_kind  TEXT NOT NULL, -- SLEEP / PERIODIC / MANUAL / PRE_RISKY_OP
    parent_id     TEXT REFERENCES workspace_snapshots(snapshot_id),
    manifest_key  TEXT NOT NULL,
    manifest_etag TEXT NOT NULL DEFAULT '',
    archive_key   TEXT NOT NULL,
    file_count    INT NOT NULL DEFAULT 0,
    size_bytes    BIGINT NOT NULL DEFAULT 0,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_ws_snapshots_user_ws ON workspace_snapshots (user_id, workspace_id, created_at DESC);

-- ★ 双角色权限与 RLS 行级安全（app_user 强制 RLS；brain_worker BYPASSRLS 专司后台调度）
GRANT USAGE ON SCHEMA public TO app_user, brain_worker;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO app_user, brain_worker;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO app_user, brain_worker;

DO $$
DECLARE tbl TEXT;
BEGIN
  FOREACH tbl IN ARRAY ARRAY[
    'sessions','workspaces','threads','idempotency_keys','control_inbox','turns','runs',
    'checkpoints','tool_steps','interactions','events','projections',
    'audit_transcripts','artifacts','workspace_snapshots'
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
