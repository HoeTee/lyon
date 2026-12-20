# 02 · 铁契约 1：对外 REST API、双平面 SSE 与 `lyonex` 瘦 CLI

> 归属模块：`api/openapi/v1.yaml`、`internal/gateway/`、`cmd/lyonex/` · 依赖总纲：[00-overview.md](./00-overview.md)

---

## 1. 通用协议与鉴权规范

* **路径前缀与编解码**：所有业务端点以 `/v1/...` 开头，运维核账端点以 `/admin/...` 开头；严格 JSON 解析（`json.Decoder.DisallowUnknownFields()`）。
* **鉴权头与来源分离**：
  * `Authorization: Bearer <api_key_or_jwt>` 由 `AuthAndRBAC` 解析出 `Principal{UserID, Role("user"|"admin"), Origin("HUMAN_ORIGIN"|"BOT_ORIGIN")}`。
  * 所有用户数据查询在 PG `app_user` 角色下通过 RLS 强限 `user_id`；`POST /v1/inbox/{id}/resolve`、`DELETE /v1/bots/{bid}`、`POST /admin/.../reconcile` 强制要求 `Origin == "HUMAN_ORIGIN"`（或 `Role == "admin"`），Bot/Swarm 调取一律返回 `403 FORBIDDEN`。
* **写操作幂等契约**：所有写请求必带 `request_id`（客户端 UUID v7）；同 `(thread_id, request_id)` 同 `payload_sha` 重试返回原回执（`200/202`），摘要变更返回 `409 CONFLICT`。
* **统一错误体**：
```json
{
  "code": "CONFLICT | NOT_FOUND | INVALID | FORBIDDEN | QUOTA_EXCEEDED | CURSOR_EXPIRED | WORKSPACE_OFFLINE",
  "message": "人类可读错误描述",
  "trace_id": "4bf92f3577b34da6a3ce929d0e0e4736"
}
```

---

## 2. REST API 完整端点目录

| 分组 | Method & Path | 职责与权限要求 |
| :--- | :--- | :--- |
| **会话管理** | `GET /v1/sessions`<br>`POST /v1/sessions` | 列出当前用户会话；创建 Session 并原子建 `main`（`is_primary=true`）Bot 与主 Thread，可同时绑定默认 `LOCAL` 与按需 `CLOUD` 执行面 |
| **双平面 SSE (1)** | `GET /v1/sessions/{sid}/events?cursor=` | **低频看板与控制流**：读 `session_feed(feed_seq)` 严格保序（支持 `Last-Event-ID`），推 `bot.*`、`swarm.*`、`inbox.*`、`workspace.status` |
| **平级 Bot 管理** | `GET /v1/sessions/{sid}/bots`<br>`POST /v1/sessions/{sid}/bots`<br>`GET /v1/bots/{bid}` · `PATCH /v1/bots/{bid}`<br>`DELETE /v1/bots/{bid}` *(仅 `HUMAN_ORIGIN`)*<br>`GET /v1/bots/{bid}/progress` | 列出/新建/改配/触发 5 态安全销毁平级持久化 Bot；`progress` 冷读 `bots.progress_json`（**绝不唤醒休眠容器**） |
| **Turn 与控制** | `POST /v1/threads/{tid}/turns`<br>`POST /v1/threads/{tid}/turns/{turn_id}/control`<br>`POST /v1/threads/{tid}/compact` | 提交任务入 `control_inbox(SUBMIT)`；统一控制（`STEER / CANCEL / PAUSE / RESUME(expected_revision)`）；显式触发上下文压缩 |
| **双平面 SSE (2)** | `GET /v1/threads/{tid}/snapshot`<br>`GET /v1/threads/{tid}/events?cursor=` | 一致性首屏快照 `Projection`；**高频单 Thread 详情流**（`durable` 游标补帧 + Redis `delta` 吐字/`thinking.delta`/`turn.usage`/终端流/文件变更） |
| **Needs You 收件箱** | `GET /v1/inbox?status=OPEN`<br>`GET /v1/inbox/events`<br>`POST /v1/inbox/{item_id}/resolve` *(仅 `HUMAN_ORIGIN`)* | 聚合 5 类待人工处理项（`APPROVAL / QUESTION / MCP_TRUST / UNKNOWN_RECONCILE / BOT_ESCALATION`）并统一批复/解锁 |
| **双执行面与 Worktree** | `POST /v1/workspaces/local/pair`<br>`POST /v1/sessions/{sid}/workspaces/cloud/wake`<br>`GET /v1/workspaces/{wid}/fs/tree?path=`<br>`GET /v1/workspaces/{wid}/fs/read?path=`<br>`PUT /v1/workspaces/{wid}/fs/write`<br>`GET /v1/workspaces/{wid}/worktrees`<br>`POST /v1/workspaces/{wid}/worktrees/{mid}/merge`<br>`POST /v1/workspaces/{wid}/worktrees/{mid}/discard` | 签发一次性本地 `ws-daemon --mode=local` 配对令牌；按需拉起/唤醒 Session 关联的云端沙箱；在线读热盘（写带 `etag` 锁过单文件队列）、云休眠读 OSS `manifest.json`；审阅/合并/丢弃 Swarm 工兵 worktree |
| **上传/Skill/快照/模型** | `POST /v1/uploads/presign`<br>`GET /v1/artifacts/{artifact_id}/download`<br>`GET /v1/skills` · `POST /v1/skills/publish`<br>`POST /v1/workspaces/{wid}/snapshots`<br>`GET /v1/models`<br>`GET /v1/workspaces/{wid}/mcp/status`<br>`POST /v1/sessions/{sid}/mcps` | 15m 限定前缀 `users/{uid}/` OSS 预签名上传/下载；Skill 列表与发布；手动快照/回滚；动态查询可用模型与 MCP 状态；绑定远程 MCP |
| **特权核账 (Admin)** | `POST /admin/threads/{tid}/steps/{step_id}/reconcile` | 仅 `admin`：提交 `{outcome, evidence, result_summary}` 原子解锁 D5 `UNKNOWN`（同步关闭对应收件箱项） |

---

## 3. 核心请求 / 响应 JSON 契约示例

### 3.1 提交任务（`POST /v1/threads/{tid}/turns`）
```json
// Request
{
  "request_id": "0194b8c1-7d2a-7000-8a11-000000000001",
  "input": "在本地改完 API 后，启动云端沙箱跑 docker build 和集成测试",
  "execution_hint": "AUTO", // AUTO | LOCAL | CLOUD
  "attachment_artifact_ids": ["art_01J..."]
}

// Response (202 Accepted)
{
  "turn_id": "tn_01J...",
  "thread_id": "th_01J...",
  "status": "QUEUED",
  "cursor": 1041
}
```

### 3.2 统一强类型控制（`POST /v1/threads/{tid}/turns/{turn_id}/control`）
```json
// 示例 A: 毫秒级取消
{ "request_id": "req_02", "kind": "CANCEL" }

// 示例 B: 安全点纠偏
{ "request_id": "req_03", "kind": "STEER", "text": "基础镜像换 alpine:3.21" }

// 示例 C: 乐观锁恢复暂停
{ "request_id": "req_04", "kind": "RESUME", "expected_revision": 4 }
```

### 3.3 统一 "Needs You" 收件箱批复（`POST /v1/inbox/{item_id}/resolve`）
```json
// 示例 A: 审批高危命令 (APPROVAL)
{
  "request_id": "req_05",
  "decision": "ALLOW_ONCE", // ALLOW_ONCE | ALWAYS_ALLOW_IN_SESSION | DENY
  "comment": "确认仅推送到 feature 分支"
}

// 示例 B: 回答主 Bot 提问 (QUESTION)
{
  "request_id": "req_06",
  "answer": "使用 PostgreSQL 16，不要加外键级联删除"
}

// 示例 C: 首次信任工作区 .mcp.json (MCP_TRUST)
{
  "request_id": "req_07",
  "decision": "TRUST", // TRUST | REJECT
  "config_sha256": "e3b0c44298fc1c149afbf4c8996fb924..."
}
```

### 3.4 本地工作区配对（`POST /v1/workspaces/local/pair`）
```json
// Request
{ "session_id": "s_01J...", "root_hint": "~/projects/demo", "os_arch": "linux/amd64" }

// Response (200 OK)
{
  "workspace_id": "ws_loc_01J...",
  "tunnel_endpoint": "grpcs://tunnel.lyon.internal:9090",
  "pair_token": "pt_short_lived_120s_...",
  "expires_in_seconds": 120
}
```

---

## 4. 双平面 SSE 事件帧规范

### 4.1 平面 1：`GET /v1/sessions/{sid}/events`（低频控制与看板流，零 MVCC 跳号）
```text
id: 42
event: session_feed
data: {"feed_seq":42,"session_id":"s_01","kind":"inbox.opened","payload":{"item_id":"inb_9","item_kind":"APPROVAL","bot_slug":"main","title":"本地 exec: git push origin feat/auth"},"occurred_at":"2026-12-18T02:10:00Z"}

id: 43
event: session_feed
data: {"feed_seq":43,"session_id":"s_01","kind":"swarm.updated","payload":{"job_id":"job_3","running":1,"succeeded":1,"failed":0},"occurred_at":"2026-12-18T02:10:04Z"}
```

### 4.2 平面 2：`GET /v1/threads/{tid}/events`（高频单 Thread 详情流）
```text
id: 1042
event: durable
data: {"seq":1042,"thread_id":"th_1","turn_id":"tn_9","run_id":"rn_2","step_id":"st_3","kind":"tool.completed","payload":{"tool":"apply_patch","summary":"updated 2 files"},"occurred_at":"2026-12-18T02:10:05Z"}

event: delta
data: {"turn_id":"tn_9","kind":"assistant.text.delta","text":"正在切换到云端沙箱跑 Docker 构建..."}

event: delta
data: {"turn_id":"tn_9","kind":"assistant.thinking.delta","text":"需要确认 Dockerfile 路径..."}

event: delta
data: {"turn_id":"tn_9","kind":"turn.usage","tokens_in":3200,"tokens_out":480,"cache_read_tokens":2800}

event: delta
data: {"kind":"workspace.fs.changed","workspace_id":"ws_loc_01","paths":["api/server.go","go.mod"]}

event: resync
data: {"reason":"CURSOR_EXPIRED","snapshot_url":"/v1/threads/th_1/snapshot"}
```
* 规则：`event: durable`、`event: user_feed` 与 `event: session_feed` 带单调持久 `id`，断线经 `Last-Event-ID` 100% 补帧；`event: delta` 经 Redis Stream 实时转发（保留 15m）并携带独立 `delta_id` 与 `delta_cursor` 支持断点去重；`GET /v1/threads/{tid}/snapshot` 返回精确 `applied_seq`、`turn`、`delta_cursor`；收到 `event: resync` 时客户端必须重拉快照并重置本地游标（允许向下回退）；`turn.usage` 携带 5 项累计计数（`prompt/cached/completion/reasoning/total`）并写入终态 `durable` 事件。
* **v4.3 / Contract `1.1.0` 新增协议端点**（完整清单见 [contracts/v1/openapi.yaml](../contracts/v1/openapi.yaml)）：
  * `GET /v1/capabilities`：能力协商（协议版本、特性开关、视觉/搜索路由状态、预算上限、流能力）。
  * `GET /v1/events`：账号级平面 1 `user_feed` SSE（按 `user_id` 聚合全部常驻 Bot 状态、Swarm 计数、跨终端 Needs You 红点）。
  * `GET /v1/bots`、`PUT /v1/me/primary-bot`、`PATCH /v1/bots/{bid}`（含 `hidden` 软隐藏与 `instructions` 同步）、`GET /v1/bots/{bid}/history`、`POST /v1/bots/{bid}/threads/project`（按 `workspace_binding_key` 绑定独立 Project Thread）。
  * `POST /v1/threads/{tid}/turns` 新增显式 `target_workspace_id` 与协商 `options`；新增 `GET /v1/threads/{tid}/history` 冷读历史供终端重开回放。
  * `GET/POST/PATCH/DELETE /v1/me/memories*`（全局共享记忆）、`/v1/bots/{bid}/schedules` & `/v1/schedules/{id}`（定时 Routine）、`GET/PUT /v1/me/webhooks`（离线 Webhook 推送）、`POST /v1/me/computer/wake`（账号级共享云电脑）。

---

## 5. `lyonex` 纯瘦分栏 TUI + Headless CLI 契约（`harness/cmd/lyonex`）

* **瘦身铁律**：位于独立 Go Module `harness/`（`github.com/king-ly01/lyonex`），编译器物理禁止 `import runtime/internal/*`；彻底移除单机引擎/权限/本地存储/本地插件/本地工作流；本机仅存 `runtime_url`、`user_api_key`（及可选 `admin_api_key`）、UI 偏好，**零 LLM / 搜索 API Key**。
* **5 模块极简架构**：
  * `client/`：REST 客户端 + 双平面 SSE（账号级 `GET /v1/events` + 当前 Thread `GET /v1/threads/{tid}/events` + 自动补帧/`resync` 恢复）
  * `store/`：单一单向 Reducer，将平面 1 与平面 2 事件折叠为唯一 `UIState`
  * `daemonctl/`：仅 `--local <dir>` 时换配对码、后台拉起并托管本机 `ws-daemon`，退出即清理
  * `tui/`：宽屏左右分栏（左：常驻 Bot 侧边栏 + 状态灯 + Swarm 数 + Needs You 红点；右：复用上游 `v0.12.0` `markdown.go` 的富 Markdown 对话流 + 总管监督进度卡片；全局 `Ctrl+I` Needs You 抽屉单键 `a/d/Enter` 批复；`Tab` 秒切 Bot；窄屏 `<96` 列自动折叠为底部 Dock）
  * `headless/`：非交互脚本与 CI 模式（`-p`/`exec`/`review`/`ask`/`doctor`/`--json`/`--output-format stream-json`）

| 命令 / 交互动作 | 底层 API / 机制 | 说明 |
| :--- | :--- | :--- |
| `lyonex` / `lyonex --local .` | `GET /v1/capabilities` + `POST /v1/workspaces/local/pair` + `GET /v1/events` | 连接账号级常驻 Bot 看板；带 `--local .` 时挂入本机 Project Thread 并托管 `ws-daemon` |
| `lyonex --cloud` / `/cloud wake` | `POST /v1/me/computer/wake` | 唤醒账号级共享云电脑（所有 Bot 共盘） |
| `Tab` / `/bot list\|new\|use\|hide\|rm\|progress` | `/v1/bots*` & `/v1/me/primary-bot` | 切换/新建/软隐藏/换主后删除持久 Bot（自然语言建 Bot 走确认卡回车放行） |
| `/swarm` · `/swarm merge <mid>` · `/swarm discard <mid>` | `/v1/workspaces/{wid}/worktrees*` | 查看后台工兵遥测与 diff，人工确认后合并或丢弃 worktree |
| `Ctrl+I` / `/inbox` | `GET /v1/inbox` + `POST /v1/inbox/{id}/resolve` | 全局抽屉处理全部人类待办（审批、提问、`.mcp.json` 信任、建 Bot/Routine 提案、上报、`UNKNOWN` 核账） |
| `/review` · `/models` · `/steer` · `/pause` · `/resume` · `/compact` · `/memory` · `/routine` · `/attach` | 对应 `/v1/...` 端点 | 审代码、换模型、插话/暂停/恢复、压缩、全局记忆、定时任务与图片附件 |
| `Ctrl+C` | `POST .../control {kind:"CANCEL"}` | 精准取消当前 Bot 在途 Turn，不误伤其他并行 Bot |
