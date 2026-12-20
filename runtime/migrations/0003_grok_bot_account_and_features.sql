-- 1. 账号级常驻 Bot 软隐藏、主线引用与单 Primary 唯一护栏
ALTER TABLE bots ADD COLUMN IF NOT EXISTS hidden BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE bots ADD COLUMN IF NOT EXISTS main_thread_id TEXT REFERENCES threads(thread_id);
UPDATE bots SET main_thread_id = thread_id WHERE main_thread_id IS NULL;
-- Older sessions could each have a primary. Retain the oldest active one per account.
WITH ranked AS (
    SELECT bot_id, row_number() OVER (PARTITION BY user_id ORDER BY created_at, bot_id) AS pos
    FROM bots WHERE is_primary AND lifecycle_status = 'ACTIVE'
)
UPDATE bots SET is_primary = FALSE FROM ranked WHERE bots.bot_id = ranked.bot_id AND ranked.pos > 1;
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
    routine_id   TEXT NOT NULL REFERENCES routines(routine_id) ON DELETE CASCADE,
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

ALTER TABLE turns ADD COLUMN IF NOT EXISTS target_workspace_id TEXT;
CREATE INDEX IF NOT EXISTS idx_bots_user ON bots(user_id, created_at) WHERE lifecycle_status <> 'REMOVED';
CREATE INDEX IF NOT EXISTS idx_dispatches_target ON bot_dispatches(target_bot_id, target_turn_id);
CREATE INDEX IF NOT EXISTS idx_memories_user ON user_memories(user_id, scope, bot_id, updated_at DESC) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_routines_user ON routines(user_id, bot_id);
CREATE INDEX IF NOT EXISTS idx_routines_due ON routines(next_fire_at, routine_id) WHERE enabled;
CREATE INDEX IF NOT EXISTS idx_webhooks_user ON user_webhooks(user_id);
CREATE INDEX IF NOT EXISTS idx_notifications_pending ON notification_outbox(next_try_at, notif_id) WHERE delivered_at IS NULL;

-- brain_worker uses BYPASSRLS (0001). Scope app_user to the transaction's account.
DO $$
DECLARE tbl TEXT;
BEGIN
  FOREACH tbl IN ARRAY ARRAY[
    'user_feed_cursors','user_feed','user_computers','bot_dispatches','user_memories',
    'routines','routine_runs','user_webhooks','notification_outbox'
  ] LOOP
    EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %I TO app_user, brain_worker', tbl);
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', tbl);
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', tbl);
    EXECUTE format('DROP POLICY IF EXISTS p_%I_user_iso ON %I', tbl, tbl);
    IF tbl <> 'routine_runs' THEN
      EXECUTE format(
        'CREATE POLICY p_%I_user_iso ON %I FOR ALL TO app_user '
        'USING (user_id = current_setting(''app.current_user_id'', true)) '
        'WITH CHECK (user_id = current_setting(''app.current_user_id'', true))', tbl, tbl);
    END IF;
  END LOOP;
END $$;

-- Runs inherit their owning routine's RLS visibility, including on insert.
CREATE POLICY p_routine_runs_user_iso ON routine_runs FOR ALL TO app_user
  USING (EXISTS (SELECT 1 FROM routines r WHERE r.routine_id = routine_runs.routine_id))
  WITH CHECK (EXISTS (SELECT 1 FROM routines r WHERE r.routine_id = routine_runs.routine_id));
