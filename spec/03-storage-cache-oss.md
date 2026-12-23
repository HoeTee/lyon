# 03 · 铁契约 2：PostgreSQL 17 全量 Schema、并发 SQL、Redis 与 COS/S3 存储

> 归属模块：`runtime/migrations/0001..0009`、`runtime/internal/plugins/store/pg/`、`runtime/internal/plugins/cache/redis/`、`runtime/internal/plugins/artifact/s3/` · 依赖总纲：[00-overview.md](./00-overview.md)

---

## 1. PostgreSQL 17 演进式迁移总览（`0001` – `0009`）

数据库采用严格递增、幂等可重放的 9 份 SQL 迁移脚本，全部租户表强制开启 PG17 **`ENABLE ROW LEVEL SECURITY` + `FORCE ROW LEVEL SECURITY`**（业务角色 `app_user` 严格绑定 `current_setting('app.current_user_id', true)`；后台调度角色 `brain_worker` 拥有 `BYPASSRLS`）：

| 迁移文件 | 新增 / 变更核心对象 | 关键业务与安全契约 |
| :--- | :--- | :--- |
| **`0001_init.sql`** | 16 张单 Thread 强一致内核表 + 双角色 `FORCE RLS` | `sessions`、`workspaces`、`threads`、`control_inbox`、`turns`、`runs`、`checkpoints`、`tool_steps`、`interactions`、`events`、`projections`、`audit_transcripts`（时间范围分区）、`mcp_bindings`、`skills`、`artifacts`、`workspace_snapshots` |
| **`0002_bots_swarm_inbox.sql`** | 6 张平级 Bot/Swarm/收件箱表 + `FORCE RLS` | `bots`、`workspace_mounts`、`swarm_jobs`、`swarm_workers`、`user_inbox_items`、`session_feed`；扩展 `sessions.last_feed_seq`、`threads.kind/lifecycle_status/owner_bot_id`、`control_inbox.sender_kind/hop_count` |
| **`0003_grok_bot_account_and_features.sql`** | 账号级常驻 Bot + Project Thread + 记忆 + 定时任务 + Webhook | `bots.hidden/main_thread_id` + `idx_bots_user_primary`；`threads.workspace_binding_key` + `idx_threads_bot_binding`；`user_feed_cursors`、`user_feed`、`user_computers`、`bot_dispatches`、`user_memories`、`routines`、`routine_runs`、`user_webhooks`、`notification_outbox` + `FORCE RLS` |
| **`0004_turn_execution_hint.sql`** | `turns.execution_hint TEXT NOT NULL DEFAULT ''` | 持久化单 Turn 的 `AUTO` / `LOCAL` / `CLOUD` 执行面提示 |
| **`0005_skills_and_mcp_v2.sql`** | M4 双通道交付与超时 + M5 三层技能 + M6 三维 MCP + `FORCE RLS` | 扩展 `bot_dispatches`/`swarm_workers`（`report_artifact_id`、`shared_path`、`deadline_at`、`outcome_code`）与 `skills`（`slug`/`body_md`/`default_global`/`environments`/`source`/`status`）；新增 `skill_revisions`、`bot_skill_bindings`、`mcp_servers`、`bot_mcp_bindings`、`mcp_tool_cache` |
| **`0006_auth_providers_repos.sql`** | 多用户认证 + 动态模型提供商 + 多仓 Git + `FORCE RLS` | `users`、`auth_identities`、`user_tokens`、`llm_providers`、`llm_models`、`git_connections`、`workspace_repos`；`llm_providers`/`llm_models` 采用读写分离 RLS（`SELECT` 允许 `GLOBAL` 或本人 `USER`，写限本人 `USER`） |
| **`0007_user_packages.sql`** | 用户级能力包 + 工作区自动同步 + 加密 MCP 凭据 + `FORCE RLS` | 扩展 `skills`（`package_id`/`source_repo`/`local_rel_path`）与 `mcp_servers`（`tenant_scope`/`package_id`/`auth_enc`/`auth_hint`/`oauth_enc`）；新增 `user_packages`、`workspace_package_sync`；重设 `mcp_servers`/`mcp_tool_cache` 为读写分离 `FORCE RLS` |
| **`0008_turn_options.sql`** | `turns.options_json JSONB NOT NULL DEFAULT '{}'::jsonb` | 持久化单 Turn 级模型与推理力度覆写（`{"model":"...","reasoning_effort":"..."}`） |
| **`0009_plugin_output_schema.sql`** | `mcp_tool_cache.output_schema_json JSONB NOT NULL DEFAULT '{}'::jsonb` | 持久化插件/MCP 工具可选输出 JSON Schema，供 `pluginbus` 主机侧预编译强校验 |

---

## 2. 核心 Schema 定义摘要（`0001` – `0009`）

### 2.1 内核与编排表（`0001` – `0004`）
* **`sessions`**：`session_id PK, user_id, default_workspace_id, cloud_workspace_id, channel_json, status ('OPEN'|'CLOSED'|'DELETED'), last_feed_seq, created_at`。软删除执行 `UPDATE sessions SET status = 'DELETED' WHERE session_id=$1 AND user_id=$2 AND status <> 'DELETED'`，`ListSessions`/`GetSession` 统一过滤 `status <> 'DELETED'`。
* **`threads`**：持有分布式租约 `lease_owner, lease_epoch, lease_expires_at, next_ready_at, blocked_unknown, kind ('BOT_MAIN'|'SWARM_WORKER'|'FORK'), lifecycle_status ('ACTIVE'|'REMOVING'|'QUARANTINED_UNKNOWN'|'ARCHIVING'|'REMOVED'), owner_bot_id, workspace_binding_key`。就绪索引 `idx_threads_ready` 严格过滤 `next_ready_at IS NOT NULL AND blocked_unknown = FALSE AND lifecycle_status = 'ACTIVE'`。
* **`turns`**：`turn_id PK, user_id, thread_id, status, revision, serial, failures, max_retries, no_progress_streak, last_error_digest, same_error_streak, retry_at, target_workspace_id, execution_hint (0004), options_json (0008)`。
* **`tool_steps`**：`step_id PK, ..., parent_step_id, call_seq, is_codemode, script_source, tool_name, idempotent, status, args_digest, remote_handle, output_offset, unknown_probes, next_probe_at, reconciled_by, reconcile_evidence, artifact_id, result_summary`。含 `idx_tool_steps_unknown`（`status = 'UNKNOWN' AND unknown_probes < 8`）与 `idx_tool_steps_journal`（`UNIQUE(parent_step_id, call_seq)`）。
* **`user_inbox_items`**：`item_id PK, user_id, session_id, thread_id, bot_id, kind, priority, dedup_key, title, payload_json, lineage_json, status ('OPEN'|'RESOLVED'|'CANCELLED'), resolved_by, created_at, resolved_at`，唯一约束 `UNIQUE(user_id, dedup_key)` 与排序索引 `idx_inbox_user_open (user_id, priority DESC, created_at ASC) WHERE status = 'OPEN'`。
* **`bots` / `user_feed` / `session_feed` / `user_computers` / `bot_dispatches` / `user_memories` / `routines` / `routine_runs` / `user_webhooks` / `notification_outbox`**：支撑账号级常驻 Bot（`idx_bots_user_primary`）、双平面严格保序事件流、共享云电脑、跨 Bot 委派、全局/Bot 记忆、幂等定时 Routine 与离线 Webhook 投递。

### 2.2 技能、三维 MCP、认证、模型商、多仓 Git 与能力包（`0005` – `0009`）

```sql
-- 0005: 三层技能修订与绑定 + 三维 MCP (Scope x Placement x Per-Tool Permissions)
-- skill_revisions (skill_id, revision PK, author_kind 'PERSON'|'BOT', body_md, content_sha)
-- bot_skill_bindings (bot_id, skill_id PK, user_id, mode 'ATTACHED'|'PINNED_ALWAYS'|'DISABLED', pinned_rev)
-- mcp_servers (server_id PK, user_id, name, scope_default 'GLOBAL'|'OPT_IN', transport 'STDIO'|'STREAMABLE_HTTP'|'HTTP_SSE',
--              placement 'AUTO'|'CLOUD_GATEWAY'|'CLOUD_WORKSPACE'|'LOCAL_DAEMON', endpoint_url, command_json, headers_json,
--              tenant_scope 'USER'|'GLOBAL' [0007], package_id [0007], auth_enc/auth_hint/oauth_enc [0007])
-- bot_mcp_bindings (bot_id, server_id PK, user_id, enabled, placement_override, disabled_tools TEXT[], tool_permissions_json JSONB)
-- mcp_tool_cache (server_id, tool_name PK, description, input_schema_json, annotations_json, output_schema_json [0009])

-- 0006: 多用户账号、动态模型商与多仓 Git
-- users (user_id PK, username UNIQUE lower, email, display_name, password_hash, role 'user'|'admin', status 'ACTIVE'|'DISABLED')
-- auth_identities (identity_id PK, user_id, provider 'github'|'google'|'oidc', provider_subject, access_token_enc)
-- user_tokens (token_id PK, user_id, device_name, token_hash UNIQUE, last_used_at, expires_at, revoked_at)
-- llm_providers (provider_id PK, user_id, scope 'USER'|'GLOBAL', slug, name, preset, base_url, api_type 'chat'|'responses', api_key_enc, key_hint)
-- llm_models (model_uid PK, model_id '<provider_slug>/<upstream_model>', provider_id, user_id, scope, upstream_model, context_window, is_default)
-- git_connections (conn_id PK, user_id, provider 'github'|'gitlab'|'gitee'|'generic', host, username, token_enc, token_hint, scopes)
-- workspace_repos (repo_id PK, workspace_id, user_id, conn_id, mount_dir, repo_url, default_branch, active_branch, is_active)

-- 0007: 用户级能力包与每工作区同步状态
-- user_packages (user_id, package_id PK, kind 'SKILL_PACK'|'TOOL_PACK', scope 'USER'|'GLOBAL', display_name, source_ref,
--                version, archive_key, checksum_sha, mcp_spec_json, skill_count)
-- workspace_package_sync (workspace_id, package_id PK, user_id, checksum_sha, status 'PENDING'|'SYNCING'|'SYNCED'|'FAILED', last_error)

-- 0008 / 0009:
ALTER TABLE turns ADD COLUMN IF NOT EXISTS options_json JSONB NOT NULL DEFAULT '{}'::jsonb;
ALTER TABLE mcp_tool_cache ADD COLUMN IF NOT EXISTS output_schema_json JSONB NOT NULL DEFAULT '{}'::jsonb;
```

### 2.3 PG17 `FORCE RLS` 双角色隔离矩阵

| 表分组 | `app_user`（控制面业务事务） | `brain_worker`（脑层调度/核账） |
| :--- | :--- | :--- |
| 私有用户表（`sessions`, `workspaces`, `threads`, `turns`, `tool_steps`, `interactions`, `events`, `projections`, `artifacts`, `bots`, `user_inbox_items`, `git_connections`, `workspace_repos`, `workspace_package_sync`, `bot_skill_bindings`, `bot_mcp_bindings` 等） | `FORCE RLS`：`USING/WITH CHECK (user_id = current_setting('app.current_user_id', true))` | `BYPASSRLS` |
| 共享读写分离表（`llm_providers`, `llm_models`, `user_packages`, `mcp_servers`, `mcp_tool_cache`） | `SELECT` 允许 `GLOBAL` 或本人 `USER`；`INSERT/UPDATE/DELETE` 严格仅限本人 `USER` | `BYPASSRLS` |
| 技能修订表（`skill_revisions`） | `EXISTS` 关联 `skills`（`owner_user_id IS NULL OR owner_user_id = current_user_id`） | `BYPASSRLS` |

---

## 3. 核心并发护栏与高性能查询 SQL（已落地于 `repo_methods.go`）

### 3.1 四段并发护栏 SQL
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

-- 护栏 4：user_feed / session_feed 严格无跳号序列分配（消灭 BIGSERIAL MVCC 乱序漏推）
UPDATE sessions SET last_feed_seq = last_feed_seq + 1
 WHERE session_id = $1 RETURNING last_feed_seq;
```

### 3.2 `HasSessionAlwaysAllow` 单 SQL 查询（零 N+1，跨重启/多副本一致）
替代拉回全量 `user_inbox_items` + 逐条查 `interactions` 的 N+1 模式，用单条 `SELECT EXISTS` 精确校验 `(user_id, session_id, bot_id, workspace_id, tool_name)` 维度的持久 `ALWAYS_ALLOW_IN_SESSION` 批复：
```sql
SELECT EXISTS (
    SELECT 1
      FROM user_inbox_items it
      JOIN interactions inter
        ON inter.interaction_id = it.payload_json->>'interaction_id'
       AND inter.user_id = $1
     WHERE it.user_id = $1
       AND it.session_id = $2
       AND it.kind = 'APPROVAL'
       AND it.status = 'RESOLVED'
       AND LOWER(COALESCE(it.payload_json->>'tool_name', '')) = LOWER($5)
       AND (COALESCE(it.bot_id, '') = '' OR it.bot_id = $3)
       AND (COALESCE(inter.prompt_json->>'bot_id', '') = '' OR inter.prompt_json->>'bot_id' = $3)
       AND (COALESCE(inter.prompt_json->>'workspace_id', '') = '' OR inter.prompt_json->>'workspace_id' = $4)
       AND COALESCE(NULLIF(it.payload_json->>'bot_id', ''), NULLIF(it.bot_id, ''), NULLIF(inter.prompt_json->>'bot_id', ''), '') = $3
       AND COALESCE(NULLIF(it.payload_json->>'workspace_id', ''), NULLIF(inter.prompt_json->>'workspace_id', ''), '') = $4
       AND UPPER(BTRIM(COALESCE(inter.decision_json->>'decision', ''))) = 'ALWAYS_ALLOW_IN_SESSION'
);
```

### 3.3 收件箱 Keyset 游标分页（`ListUserInboxItemsPage`）
按 `(priority DESC, created_at ASC, item_id ASC)` 稳定排序并多取 1 条（`LIMIT $limit + 1`）判定是否有下一页，杜绝 `OFFSET` 深度翻页性能退化与插入漂移：
```sql
SELECT item_id, user_id, session_id, thread_id, COALESCE(bot_id,''), kind, priority, dedup_key,
       title, payload_json, lineage_json, status, COALESCE(resolved_by,''), created_at, resolved_at
  FROM user_inbox_items
 WHERE user_id = $1
   AND ($status = '' OR status = $2)
   AND (
     priority < $cursor_priority
     OR (priority = $cursor_priority AND created_at > $cursor_created_at)
     OR (priority = $cursor_priority AND created_at = $cursor_created_at AND item_id > $cursor_item_id)
   )
 ORDER BY priority DESC, created_at ASC, item_id ASC
 LIMIT $limit + 1;
```
* 返回的最后一条 `(priority, created_at, item_id)` 经 base64url 编码为不透明 `next_cursor`（默认 `limit=50`，上限 `200`）。

---

## 4. Redis 与 PG 边界（对讲机 + 便利贴 · 不备份）

**金标准**：假设立刻 `FLUSHALL` 清空 Redis，凡丢了会造成数据错乱、任务重跑、历史缺失的必进 PG；丢了最多短暂回源或重拉的才放 Redis。**仅 Control Plane 和 Brain 连 Redis**（`ws-daemon` 与工作区不碰 Redis；单机/测试模式由 `MemoryCache` 实现完全一致的 `CacheExt` 接口）。

| 层级 | Redis Key / Channel | TTL / 容量 | 用途与失效兜底 |
| :--- | :--- | :--- | :--- |
| **L1 进程内存** | `ActiveRunRegistry`、本机隧道句柄、`atomic.Pointer[RegistrySnapshot]` | 随进程/Run | 他机凭 PG Lease 接管；Daemon 自动重连；快照从 PG 重建 |
| **L2 SSE 毫秒唤醒（`WakePubSub`）** | Pub/Sub `rt:wake:feed:{uid}`、`rt:wake:thread:{tid}`、`rt:wake:inbox:{uid}` | 瞬时脉冲（订阅侧 `buffered(1)` 合并） | 驱动控制面平面 1/平面 2/收件箱 SSE 毫秒级推帧；`ssePollInterval`（默认 5s）扫 PG 兜底 |
| **L2 Brain 门铃与路由** | `rt:thread:owner:{tid}`、`rt:ws:tunnel:{wid}`、Pub/Sub `rt:brain:ctrl:{node}` | 30s / 瞬时 | Brain 250ms 扫 PG 自愈；Daemon 心跳重建隧道路由 |
| **L2 插件心跳与跨副本版本** | `rt:plugin:hb:{plugin_id}`、`rt:plugin:ver` | 默认 30s / 24h | 动态插件活性心跳与跨副本快照版本号；`StartSyncLoop(3s)` 逐出过期心跳并拉取 PG `SyncUserFromRepo` |
| **L2 实时流与目录** | Stream `rt:delta:{tid}`（`MAXLEN ~500`）、`rt:tools:{sid}` | 15m / 10m | 高频吐字/补帧（超期发 `event: resync` 读 PG `projections`）；动态 MCP 工具目录 |
| **L2 限流与登录态** | 配额 Lua 脚本键（`CheckAndConsumeQuota`）、`lyon:oauth:state:{state}` | 24h / 10m | 原子配额扣减；OAuth 回调跨副本共享一次性 state |
| **L3 + L4 端侧** | 模型固定前缀 KV Cache；`ws-daemon holder` 4 MiB 环 | 供应商 / 24h | 断线重连带 `output_offset` 续看 |

---

## 5. COS / S3 / OSS / MinIO 资产存放与 `?inline=1` 安全约束

`runtime/internal/plugins/artifact/s3/s3.go` 实现纯 Go AWS SigV4 客户端，自动识别腾讯云 COS（`*.myqcloud.com`）与阿里云 OSS（`*.aliyuncs.com`）启用 Virtual-Host 寻址，支持独立 `PublicURL` 生成对外 15m 预签名直传/下载 URL。

| 资产类型 | 实体存放路径 | 权威元数据 | 密钥 / 安全边界 |
| :--- | :--- | :--- | :--- |
| 内置 4 原语 | `ws-daemon` 单二进制 | `lyon-core` 代码 | 无 |
| LLM / 搜索 / 远程 MCP / Git 凭据 | `secretbox` 加密列 / K8s Secret | PG `llm_providers` / `mcp_servers` / `git_connections` | 锁死控制面 `:8081`，禁入工作区与客户端 |
| 技能与能力包归档 | 对象存储 `users/{uid}/packages/...` + 内容寻址 | PG `skills` / `skill_revisions` / `user_packages` / `workspace_package_sync` | 按 `user_id` + `GLOBAL` 隔离 |
| 上传文件 / 溢流日志(>64KiB) / 工兵 Diff / 长报告 | 对象存储 `users/{uid}/uploads\|artifacts/...` | PG `artifacts` | 15m 限定前缀预签名 URL；入库前经 `SecretRedaction` 脱敏 |
| 云工作区增量备份 | 对象存储 `users/{uid}/snapshots/{wid}/{snap_id}/...` | PG `workspace_snapshots` | 限定前缀预签名（工作区零全局 AK/SK） |
| 本地工作区代码 / `.mcp.json` | 用户本机目录（默认不上传云端） | 本机盘 / Daemon 隧道上报 | 仅本机用户环境，无平台密钥 |

### 5.1 `?inline=1` 安全内联预览硬约束（`handlers_resources.go`）
为防止恶意 HTML/SVG/JS 产物在控制面同源下引发 Stored XSS 或 OOM，`GET /v1/artifacts/{id}/download?inline=1` 执行四重硬防线：
1. **体积硬上限**：超过 **`20 MiB`**（`maxInlineArtifactBytes`，元数据与实际字节双重校验）立即返回 `413 PAYLOAD_TOO_LARGE`；
2. **安全 MIME 白名单**：仅 `image/png`、`image/jpeg`、`image/webp`、`image/gif`、`application/pdf`、`text/plain`、`text/markdown`、`text/csv`、`application/json` 允许 `Content-Disposition: inline`；
3. **危险类型强制降级**：`text/html`、`image/svg+xml`、`application/javascript` 等非白名单类型自动覆写为 `Content-Type: application/octet-stream` 与 `Content-Disposition: attachment`（Web 端 HTML 预览改为拉取纯文本后放入无 `allow-same-origin` 的 `<iframe sandbox="allow-scripts" srcDoc>`）；
4. **固定安全响应头**：强制下发 `Content-Security-Policy: sandbox; default-src 'none'; img-src 'self' data:; style-src 'unsafe-inline'`、`X-Content-Type-Options: nosniff`、`Cross-Origin-Resource-Policy: same-origin`、`Cache-Control: private, max-age=300`。

### 5.2 云工作区备份与灾备治理
* **排除列表**：默认跳过 `node_modules/`、`.venv/`、`target/`、`__pycache__/`、`.worktrees/`、`/tmp/` 与 Docker 镜像缓存。
* **触发时机**：休眠/销毁前必刷、活跃期防抖增量、手动或高危操作前快照（`POST /v1/workspaces/{wid}/snapshots`）。
* **灾备基线**：PG17 开启 WAL PITR 连续归档，对象存储开启版本控制与服务端加密；Redis 纯热态无需备份。
