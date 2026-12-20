# 03 · 铁契约 2：PostgreSQL 分层 Schema、并发 SQL、Redis 与 OSS 备份

> 归属模块：`migrations/`、`internal/plugins/store/pg/`、`cache/redis/`、`artifact/s3/` · 依赖总纲：[00-overview.md](./00-overview.md)

---

## 1. PostgreSQL 分层迁移设计

严格分为 **`0001_init.sql`（16 张单 Thread 强一致内核表 + 双角色 RLS）** 与 **`0002_bots_swarm_inbox.sql`（6 张 Grok Bot 编排增量表）**，保证 M1 内核可独立构建验收、M2 零破坏平滑叠加。

### 1.1 `migrations/0001_init.sql`（16 张核心表 + PG RLS）

```sql
-- 1. 会话容器（纯个人 user_id 强隔离）
CREATE TABLE sessions (
    session_id           TEXT PRIMARY KEY,
    user_id              TEXT NOT NULL,
    default_workspace_id TEXT,
    cloud_workspace_id   TEXT,
    channel_json         JSONB NOT NULL DEFAULT '{}'::jsonb,
    status               TEXT NOT NULL DEFAULT 'OPEN', -- OPEN / CLOSED
    created_at           TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_sessions_user ON sessions (user_id, created_at DESC);

-- 2. 工作区执行面注册表（D12：统一 LOCAL 与 CLOUD 双执行面）
CREATE TABLE workspaces (
    workspace_id    TEXT PRIMARY KEY,
    user_id         TEXT NOT NULL,
    session_id      TEXT REFERENCES sessions(session_id),
    execution_kind  TEXT NOT NULL,                    -- LOCAL / CLOUD
    provisioner     TEXT NOT NULL,                    -- local-daemon / k8s-pod / incus
    status          TEXT NOT NULL,                    -- CREATING / RUNNING / DRAINING / SLEEPING / OFFLINE / DELETED
    local_root_hint TEXT,                             -- LOCAL 模式本机目录名（仅展示）
    os_arch         TEXT,                             -- linux/amd64, darwin/arm64, windows/amd64
    policy_profile  TEXT NOT NULL DEFAULT 'default',  -- CLOUD: default; LOCAL: local_whitelist
    last_seen_at    TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_workspaces_user_status ON workspaces (user_id, status);

-- 3. Thread 对话线（分布式 Lease + Fencing Epoch 归属单位）
CREATE TABLE threads (
    thread_id        TEXT PRIMARY KEY,
    user_id          TEXT NOT NULL,
    session_id       TEXT NOT NULL REFERENCES sessions(session_id),
    parent_thread_id TEXT,
    agent_name       TEXT NOT NULL,
    lease_owner      TEXT,
    lease_epoch      BIGINT NOT NULL DEFAULT 0,
    lease_expires_at TIMESTAMPTZ,
    next_ready_at    TIMESTAMPTZ,
    blocked_unknown  BOOLEAN NOT NULL DEFAULT FALSE,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_threads_ready ON threads (next_ready_at)
    WHERE next_ready_at IS NOT NULL AND blocked_unknown = FALSE;

-- 4. 统一持久化收件箱（幂等去重）
CREATE TABLE control_inbox (
    id          BIGSERIAL PRIMARY KEY,
    user_id     TEXT NOT NULL,
    thread_id   TEXT NOT NULL REFERENCES threads(thread_id),
    request_id  TEXT NOT NULL,
    payload_sha TEXT NOT NULL,
    turn_id     TEXT,
    kind        TEXT NOT NULL, -- SUBMIT/STEER/CANCEL/PAUSE/RESUME/RESPOND/SYSTEM_EVENT/BOT_MESSAGE
    payload     JSONB NOT NULL,
    status      TEXT NOT NULL DEFAULT 'PENDING', -- PENDING/CONSUMED/REJECTED
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (thread_id, request_id)
);
CREATE INDEX idx_inbox_thread_pending ON control_inbox (thread_id, id) WHERE status = 'PENDING';

-- 5. Turn 逻辑任务（跨机连崩熔断 + 无进展追踪）
CREATE TABLE turns (
    turn_id                TEXT PRIMARY KEY,
    user_id                TEXT NOT NULL,
    thread_id              TEXT NOT NULL REFERENCES threads(thread_id),
    status                 TEXT NOT NULL, -- QUEUED/RUNNING/WAITING/PAUSED/SUCCEEDED/FAILED/CANCELLED
    revision               BIGINT NOT NULL DEFAULT 1,
    serial                 BIGINT NOT NULL DEFAULT 0,
    failures               INT NOT NULL DEFAULT 0,
    max_retries            INT NOT NULL DEFAULT 3,
    no_progress_streak     INT NOT NULL DEFAULT 0,    -- 连续无成功工具调用计数 (>=2 触发 stalled)
    last_error_digest      TEXT,
    same_error_streak      INT NOT NULL DEFAULT 0,    -- 连续同错误计数 (>=3 触发 stalled)
    retry_at               TIMESTAMPTZ,
    created_at             TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at             TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_turns_thread_created ON turns (thread_id, created_at);

-- 6. Run 单次进程执行段
CREATE TABLE runs (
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

-- 7. Checkpoint 断点基线
CREATE TABLE checkpoints (
    thread_id   TEXT NOT NULL REFERENCES threads(thread_id),
    seq         BIGINT NOT NULL,
    user_id     TEXT NOT NULL,
    state_json  JSONB NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (thread_id, seq)
);

-- 8. Effect Sandwich 防重、Codemode Journal 重放与 D5 UNKNOWN 核账表
CREATE TABLE tool_steps (
    step_id            TEXT PRIMARY KEY,
    user_id            TEXT NOT NULL,
    thread_id          TEXT NOT NULL REFERENCES threads(thread_id),
    turn_id            TEXT NOT NULL REFERENCES turns(turn_id),
    run_id             TEXT NOT NULL REFERENCES runs(run_id),
    parent_step_id     TEXT REFERENCES tool_steps(step_id), -- Codemode 子步指向外层脚本
    call_seq           INT NOT NULL DEFAULT 0,
    is_codemode        BOOLEAN NOT NULL DEFAULT FALSE,
    script_source      TEXT,
    tool_name          TEXT NOT NULL,
    idempotent         BOOLEAN NOT NULL DEFAULT FALSE,
    status             TEXT NOT NULL, -- PENDING/COMPLETED/FAILED/CANCELLED/UNKNOWN
    args_digest        TEXT NOT NULL,
    remote_handle      TEXT,
    output_offset      BIGINT NOT NULL DEFAULT 0,
    unknown_probes     INT NOT NULL DEFAULT 0,
    next_probe_at      TIMESTAMPTZ,
    reconciled_by      TEXT,
    reconcile_evidence TEXT,
    artifact_id        TEXT,
    result_summary     TEXT,
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_tool_steps_unknown ON tool_steps (next_probe_at)
    WHERE status = 'UNKNOWN' AND unknown_probes < 8;
CREATE UNIQUE INDEX idx_tool_steps_journal ON tool_steps (parent_step_id, call_seq)
    WHERE parent_step_id IS NOT NULL;

-- 9. HITL 交互挂起表（审批 / 提问 / MCP 首次信任）
CREATE TABLE interactions (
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
CREATE INDEX idx_interactions_thread_pending ON interactions (thread_id) WHERE status = 'PENDING';

-- 10. 持久事件流（单 Thread 游标回放）
CREATE TABLE events (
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

-- 11. 前端/CLI 展示投影快照
CREATE TABLE projections (
    thread_id     TEXT PRIMARY KEY REFERENCES threads(thread_id),
    user_id       TEXT NOT NULL,
    last_seq      BIGINT NOT NULL DEFAULT 0,
    snapshot_json JSONB NOT NULL,
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 12. V1 默认脱敏审计分区表（D7 AuditSink 默认后端）
CREATE TABLE audit_transcripts (
    id          BIGSERIAL,
    user_id     TEXT NOT NULL,
    session_id  TEXT NOT NULL,
    thread_id   TEXT NOT NULL,
    turn_id     TEXT,
    trace_id    TEXT,
    kind        TEXT NOT NULL,
    redacted    JSONB NOT NULL,
    tokens_in   INT DEFAULT 0,
    tokens_out  INT DEFAULT 0,
    cost_micros BIGINT DEFAULT 0,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (id, created_at)
) PARTITION BY RANGE (created_at);

-- 13. 公共/个人远程 MCP 登记表（D8 / D10）
CREATE TABLE mcp_bindings (
    binding_id   TEXT PRIMARY KEY,
    scope_kind   TEXT NOT NULL, -- GLOBAL / USER / SESSION
    scope_id     TEXT NOT NULL,
    user_id      TEXT,
    name         TEXT NOT NULL,
    transport    TEXT NOT NULL, -- HTTP_SSE / STREAMABLE_HTTP
    endpoint_url TEXT NOT NULL,
    secret_ref   TEXT,          -- 仅存 Secret/Vault 引用，禁入工作区
    enabled      BOOLEAN NOT NULL DEFAULT TRUE,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 14. 平台公共 / 个人已发布 Skill 内容寻址目录表
CREATE TABLE skills (
    skill_id      TEXT PRIMARY KEY,
    owner_user_id TEXT, -- NULL=平台公共只读 Skill；非空=个人私有 Skill
    name          TEXT NOT NULL,
    version       TEXT NOT NULL,
    content_sha   TEXT NOT NULL,
    artifact_uri  TEXT NOT NULL,
    summary       TEXT NOT NULL,
    enabled       BOOLEAN NOT NULL DEFAULT TRUE,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (owner_user_id, name, version)
);

-- 15. 上传文件与大产物索引表（实体直传 OSS users/{user_id}/...）
CREATE TABLE artifacts (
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
CREATE INDEX idx_artifacts_user_ws ON artifacts (user_id, workspace_id, created_at DESC);

-- 16. 云工作区增量备份快照表
CREATE TABLE workspace_snapshots (
    snapshot_id  TEXT PRIMARY KEY,
    user_id      TEXT NOT NULL,
    workspace_id TEXT NOT NULL REFERENCES workspaces(workspace_id),
    trigger_kind TEXT NOT NULL, -- SLEEP / PERIODIC / MANUAL / PRE_RISKY_OP
    parent_id    TEXT REFERENCES workspace_snapshots(snapshot_id),
    manifest_key TEXT NOT NULL,
    archive_key  TEXT NOT NULL,
    file_count   INT NOT NULL DEFAULT 0,
    size_bytes   BIGINT NOT NULL DEFAULT 0,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_ws_snapshots_user_ws ON workspace_snapshots (user_id, workspace_id, created_at DESC);

-- ★ 双角色 RLS 防水平越权（app_user 强制 RLS；brain_worker BYPASSRLS 专司后台调度）
DO $$
DECLARE tbl TEXT;
BEGIN
  FOREACH tbl IN ARRAY ARRAY[
    'sessions','workspaces','threads','control_inbox','turns','runs',
    'checkpoints','tool_steps','interactions','events','projections',
    'audit_transcripts','artifacts','workspace_snapshots'
  ] LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', tbl);
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', tbl);
    EXECUTE format(
      'CREATE POLICY p_%I_user_iso ON %I FOR ALL TO app_user '
      'USING (user_id = current_setting(''app.current_user_id'', true)) '
      'WITH CHECK (user_id = current_setting(''app.current_user_id'', true))',
      tbl, tbl
    );
  END LOOP;
END $$;
```

### 1.2 `migrations/0002_bots_swarm_inbox.sql`（6 张 Grok Bot 编排表 · 平级 Bot）

```sql
ALTER TABLE sessions ADD COLUMN last_feed_seq BIGINT NOT NULL DEFAULT 0;
ALTER TABLE threads
    ADD COLUMN kind             TEXT NOT NULL DEFAULT 'BOT_MAIN', -- BOT_MAIN / SWARM_WORKER / FORK
    ADD COLUMN lifecycle_status TEXT NOT NULL DEFAULT 'ACTIVE',   -- ACTIVE/REMOVING/QUARANTINED_UNKNOWN/ARCHIVING/REMOVED
    ADD COLUMN owner_bot_id     TEXT,
    ADD COLUMN parent_step_id   TEXT;
DROP INDEX idx_threads_ready;
CREATE INDEX idx_threads_ready ON threads (next_ready_at)
    WHERE next_ready_at IS NOT NULL AND blocked_unknown = FALSE AND lifecycle_status = 'ACTIVE';

ALTER TABLE control_inbox
    ADD COLUMN sender_kind TEXT NOT NULL DEFAULT 'HUMAN', -- HUMAN / BOT / SWARM / SYSTEM
    ADD COLUMN sender_id   TEXT,
    ADD COLUMN hop_count   INT NOT NULL DEFAULT 0;

ALTER TABLE audit_transcripts ADD COLUMN bot_id TEXT;

-- 17. 平级持久化 Bot 身份表（1:1 绑定主 Thread，无子 Bot 血缘嵌套列）
CREATE TABLE bots (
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
CREATE UNIQUE INDEX idx_bots_active_slug ON bots (session_id, slug) WHERE lifecycle_status <> 'REMOVED';

-- 18. 工作区与 Worktree 挂载表（1:N worktree，借用占 0 容器配额）
CREATE TABLE workspace_mounts (
    mount_id          TEXT PRIMARY KEY,
    user_id           TEXT NOT NULL,
    workspace_id      TEXT NOT NULL REFERENCES workspaces(workspace_id),
    thread_id         TEXT NOT NULL REFERENCES threads(thread_id),
    alias             TEXT NOT NULL DEFAULT 'default',
    mount_mode        TEXT NOT NULL, -- OWNED / BORROWED_WORKTREE / BORROWED_RO
    worktree_rel_path TEXT,
    base_commit       TEXT,
    status            TEXT NOT NULL DEFAULT 'ACTIVE', -- ACTIVE / MERGED / DISCARDED
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_ws_mounts_active ON workspace_mounts (workspace_id) WHERE status = 'ACTIVE';

-- 19. 后台 Swarm 并行作业主表
CREATE TABLE swarm_jobs (
    job_id           TEXT PRIMARY KEY,
    user_id          TEXT NOT NULL,
    session_id       TEXT NOT NULL REFERENCES sessions(session_id),
    parent_thread_id TEXT NOT NULL REFERENCES threads(thread_id),
    parent_turn_id   TEXT NOT NULL REFERENCES turns(turn_id),
    status           TEXT NOT NULL, -- RUNNING / COMPLETED / PARTIAL / CANCELLED
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    ended_at         TIMESTAMPTZ
);

-- 20. 后台 Swarm 工兵明细表（短命，所属 Bot 可随时强杀）
CREATE TABLE swarm_workers (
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

-- 21. 统一 "Needs You" 收件箱（收口 5 类人工介入项）
CREATE TABLE user_inbox_items (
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
    resolved_at  TIMESTAMPTZ,
    UNIQUE (user_id, dedup_key)
);
CREATE INDEX idx_inbox_user_open ON user_inbox_items (user_id, priority DESC, created_at ASC) WHERE status = 'OPEN';

-- 22. 双平面 SSE 平面 1：严格行锁保序低频事件流（零 MVCC 跳号）
CREATE TABLE session_feed (
    session_id  TEXT NOT NULL REFERENCES sessions(session_id),
    feed_seq    BIGINT NOT NULL,
    user_id     TEXT NOT NULL,
    kind        TEXT NOT NULL,
    payload     JSONB NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (session_id, feed_seq)
);
-- (对 bots / workspace_mounts / swarm_jobs / swarm_workers / user_inbox_items / session_feed 同样施加 RLS 策略)
```

### 1.3 `migrations/0003_grok_bot_account_and_features.sql`（v4.3 账号级常驻 Bot + Project Thread + 记忆 + 定时任务 + Webhook）

```sql
-- 1. 账号级常驻 Bot 软隐藏、主线引用与单 Primary 唯一护栏
ALTER TABLE bots ADD COLUMN IF NOT EXISTS hidden BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE bots ADD COLUMN IF NOT EXISTS main_thread_id TEXT REFERENCES threads(thread_id);
CREATE UNIQUE INDEX IF NOT EXISTS idx_bots_user_primary ON bots (user_id)
  WHERE is_primary = TRUE AND lifecycle_status = 'ACTIVE';

-- 2. 按本地工作目录自动挂载独立 Project Thread（防止多终端 Lease 互卡与上下文串屏）
ALTER TABLE threads ADD COLUMN IF NOT EXISTS workspace_binding_key TEXT;
CREATE UNIQUE INDEX IF NOT EXISTS idx_threads_bot_binding ON threads (owner_bot_id, workspace_binding_key)
  WHERE workspace_binding_key IS NOT NULL AND lifecycle_status = 'ACTIVE';

-- 3. 账号级看板事件流 user_feed（支撑 GET /v1/events 跨终端实时同步）
CREATE TABLE IF NOT EXISTS user_feed_cursors (
    user_id       TEXT PRIMARY KEY,
    last_feed_seq BIGINT NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS user_feed (
    user_id    TEXT NOT NULL,
    feed_seq   BIGINT NOT NULL,
    kind       TEXT NOT NULL,
    payload    JSONB NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, feed_seq)
);

-- 4. 账号级共享云电脑（一人一台共享云盘）
CREATE TABLE IF NOT EXISTS user_computers (
    user_id            TEXT PRIMARY KEY,
    cloud_workspace_id TEXT UNIQUE REFERENCES workspaces(workspace_id),
    state              TEXT NOT NULL DEFAULT 'STOPPED',
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 5. 跨 Bot 委托句柄（支撑 brain.bot_await_turn 挂起与终态唤醒）
CREATE TABLE IF NOT EXISTS bot_dispatches (
    dispatch_id    TEXT PRIMARY KEY,
    user_id        TEXT NOT NULL,
    sender_bot_id  TEXT NOT NULL REFERENCES bots(bot_id),
    source_turn_id TEXT NOT NULL,
    target_bot_id  TEXT NOT NULL REFERENCES bots(bot_id),
    target_turn_id TEXT,
    request_id     TEXT NOT NULL,
    status         TEXT NOT NULL DEFAULT 'QUEUED',
    result_summary TEXT,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (sender_bot_id, request_id)
);

-- 6. 账号级全局共享记忆（与私聊历史隔离，可查/可改/可忘）
CREATE TABLE IF NOT EXISTS user_memories (
    memory_id  TEXT PRIMARY KEY,
    user_id    TEXT NOT NULL,
    scope      TEXT NOT NULL DEFAULT 'USER', -- USER | BOT
    bot_id     TEXT REFERENCES bots(bot_id),
    key        TEXT NOT NULL,
    content    TEXT NOT NULL,
    revision   BIGINT NOT NULL DEFAULT 1,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    deleted_at TIMESTAMPTZ
);

-- 7. 定时 Routine、触发幂等记录与离线 Webhook 推送
CREATE TABLE IF NOT EXISTS routines (
    routine_id     TEXT PRIMARY KEY,
    user_id        TEXT NOT NULL,
    bot_id         TEXT NOT NULL REFERENCES bots(bot_id),
    cron_expr      TEXT NOT NULL,
    timezone       TEXT NOT NULL DEFAULT 'Asia/Shanghai',
    execution_hint TEXT NOT NULL DEFAULT 'CLOUD',
    prompt         TEXT NOT NULL,
    enabled        BOOLEAN NOT NULL DEFAULT TRUE,
    next_fire_at   TIMESTAMPTZ NOT NULL,
    last_fire_at   TIMESTAMPTZ,
    revision       BIGINT NOT NULL DEFAULT 1,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS routine_runs (
    routine_id   TEXT NOT NULL REFERENCES routines(routine_id),
    scheduled_at TIMESTAMPTZ NOT NULL,
    turn_id      TEXT,
    status       TEXT NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (routine_id, scheduled_at)
);
CREATE TABLE IF NOT EXISTS user_webhooks (
    webhook_id TEXT PRIMARY KEY,
    user_id    TEXT NOT NULL,
    channel    TEXT NOT NULL, -- feishu | dingtalk | telegram | bark | http
    url        TEXT NOT NULL,
    secret_ref TEXT,
    enabled    BOOLEAN NOT NULL DEFAULT TRUE,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS notification_outbox (
    notif_id    TEXT PRIMARY KEY,
    user_id     TEXT NOT NULL,
    event_kind  TEXT NOT NULL,
    payload     JSONB NOT NULL,
    attempts    INT NOT NULL DEFAULT 0,
    next_try_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    delivered_at TIMESTAMPTZ,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- (所有新增表同步施加基于 current_setting('app.user_id') 的双角色 RLS 策略)
```

---

## 2. 4 段核心并发护栏 SQL（必须逐行照落）

```sql
-- 护栏 1：Fencing 写推进（每次 Brain 改状态或写 Sandwich 事务首句必执行）
UPDATE threads
   SET lease_expires_at = now() + interval '20 seconds'
 WHERE thread_id = $1 AND lease_owner = $2 AND lease_epoch = $3
   AND lease_expires_at > now() AND lifecycle_status = 'ACTIVE';
-- RowsAffected == 0 => 立即 ROLLBACK 并返回 ErrFenced！

-- 护栏 2：跨 Bot 发消息按 thread_id ASC 加锁防 PG 40P01 AB-BA 死锁
SELECT thread_id, lifecycle_status FROM threads
 WHERE thread_id IN ($1, $2) ORDER BY thread_id ASC FOR NO KEY UPDATE;

-- 护栏 3：工兵终态同事务原子写父收件箱防 Lost Wakeup
INSERT INTO control_inbox (user_id, thread_id, request_id, payload_sha, kind, sender_kind, sender_id, payload)
VALUES ($1, $2, 'swarm_done:' || $3, $4, 'SYSTEM_EVENT', 'SWARM', $3, $5)
ON CONFLICT (thread_id, request_id) DO NOTHING;
UPDATE threads SET next_ready_at = LEAST(COALESCE(next_ready_at, now()), now())
 WHERE thread_id = $2 AND lifecycle_status = 'ACTIVE';

-- 护栏 4：session_feed 严格无跳号序列分配（消灭 BIGSERIAL MVCC 乱序漏推）
UPDATE sessions SET last_feed_seq = last_feed_seq + 1
 WHERE session_id = $1 RETURNING last_feed_seq;
-- 同事务 INSERT INTO session_feed (session_id, feed_seq, ...) VALUES ($1, $returning, ...);
```

---

## 3. Redis 与 PG 边界（对讲机 + 便利贴 · 不备份）

**金标准**：假设立刻 `FLUSHALL` 清空 Redis，凡是丢了会造成数据错乱、任务重跑、历史缺失的必进 PG；丢了最多慢半秒或回源重拉的才放 Redis。**只有 Control Plane 和 Brain 主动连 Redis**（PG、OSS、工作区、`ws-daemon` 均不碰 Redis）。

| 层级 | Redis Key / 原语 | TTL | 失效兜底 |
| :--- | :--- | :--- | :--- |
| **L1 本机内存** | `activeRuns[tid]`、本机 gRPC 隧道句柄 | 随 Run/连接 | 他机凭 PG Lease 接管；Daemon 自动重连 |
| **L2 门铃与路由** | `rt:thread:owner:{tid}`、`rt:ws:tunnel:{wid}`（供 `:9091 TunnelRelay` 查目标 CP）、Pub/Sub `rt:brain:ctrl:{node}` | 30s / 瞬时 | Brain 200~500ms 扫 PG 自愈；Daemon 心跳重建 |
| **L2 实时流与目录** | Stream `rt:delta:{tid}`（MAXLEN ~500，高频吐字/补帧/文件变更）、`rt:tools:{sid}`（动态 MCP 目录） | 15m / 10m | 超期发 `event: resync` 读 PG `projections`；工具目录回源 PG + Daemon 重报 |
| **L2 个人/Bot 计数** | `rt:rl:{uid}:{min}`、`rt:spend:{uid\|bid}:{day}` | 60s / 24h | 回源 PG `audit_transcripts` 当日聚合 |
| **L3 + L4 端侧** | 模型固定前缀 KV Cache；`ws-daemon holder` 4 MiB 环 | 供应商 / 24h | 重连带 `output_offset` 续看 |

---

## 4. 资产存放总表与 OSS 个人隔离/备份契约（D10 / D11）

| 资产类型 | 实体存放 | 权威元数据 | 密钥归属 |
| :--- | :--- | :--- | :--- |
| 内置 4 原语 | `ws-daemon` 单二进制 | `lyon-core` 代码/YAML | 无 |
| `web_search/fetch` / 公共远程 MCP | 控制面 `:8081` / 独立内网服务 | PG `mcp_bindings` | K8s Secret / Vault（禁入工作区） |
| 公共 / 个人已发布 Skill | OSS SHA-256 包（只读挂 `/skills/`） | PG `skills` | 无 |
| 上传文件 / 大日志溢出 / 工兵 Diff | OSS `users/{uid}/workspaces/{wid}/...` | PG `artifacts` | 15m 限定前缀预签名 URL |
| 云工作区增量备份 | OSS 增量快照 + Incus ZFS 快照 | PG `workspace_snapshots` | 限定前缀 STS（工作区零全局 AK/SK） |
| 本地工作区代码 / 草稿 Skill / `.mcp.json` | 用户本机目录（默认不全盘传 OSS） | 本机盘 / Daemon 上报 Redis | 仅本机用户环境，无平台密钥 |

### 4.1 云工作区 OSS 备份与成本治理
* **排除列表**：默认跳过 `node_modules/`、`.venv/`、`target/`、`__pycache__/`、`.worktrees/`、`/tmp/` 与 Docker 镜像缓存。
* **3 个触发时机**：① 休眠/销毁前必刷（保证容器回收零丢失）；② 活跃期防抖/定时增量（编辑停止 15–30s 或每 15–30m 有 dirty 改动才刷）；③ 手动或高危批改前快照。
* **GFS 保留与灾备**：近 24h 每小时、近 7 天每天、近 30 天每周，超 30 天沉降 OSS 低频归档；PG 开启 WAL PITR 连续归档，OSS 开启版本控制 + SSE-KMS 加密；Redis 纯热态无需备份。
