# 02 · 铁契约 1：`/v1` REST API、双平面 SSE、`lyonbruv` CLI 与 `Lyon Bruv` Web SPA

> 归属模块：`contracts/v1/openapi.yaml`（Contract `1.1.0`）、`runtime/internal/gateway/`、`harness/`、`clients/lyon-bruv/web/` · 依赖总纲：[00-overview.md](./00-overview.md)

---

## 1. 通用协议、双鉴权与 CSRF 防护规范

* **路径前缀与编解码**：所有业务端点以 `/v1/...` 开头，运维核账端点以 `/admin/...` 开头；严格 JSON 解析（`json.Decoder.DisallowUnknownFields()`），单请求体硬限 `4 MiB`；未知 `/v1/*` 与 `/admin/*` 路由始终返回结构化 JSON `404`（即使开启 `--web-dir` SPA 托管也绝不回退 HTML）。
* **双鉴权体系（`authMiddleware`）**：
  1. **Bearer 令牌（CLI / `lyonbruv-skydive` / 脚本）**：`Authorization: Bearer <token>`（支持 revocable `lyon_u_*` 设备令牌与管理员密钥），解析出 `Principal{UserID, Role("user"|"admin"), Origin("HUMAN_ORIGIN"|"BOT_ORIGIN")}`。
  2. **浏览器 `HttpOnly` Cookie（`Lyon Bruv` Web SPA）**：
     * 令牌名 `lyon_session`，属性固定为 `Path=/; HttpOnly; SameSite=Lax; Max-Age=2592000`（30 天），HTTPS/TLS 或 `X-Forwarded-Proto: https` 自动附加 `Secure`；
     * `GET /v1/auth/methods` 公开声明 `"cookie_auth": true` 及服务端启用的登录方式（`password` / `register` / `github` / `google` / `oidc`），`GET /v1/capabilities` 同步通告 `features.cookie_auth: true`、`session_delete: true`、`turn_options: true`；
     * `POST /v1/auth/login` 与 `POST /v1/auth/register` 均设置 `lyon_session` Cookie，并支持可选参数 `"cookie_only": true`（省略 JSON 响应体中的裸 `token`，完全由 `Set-Cookie` 持有，消除 XSS 窃取 `localStorage` 风险）；
     * OAuth2/OIDC 浏览器登录：当 `POST /v1/auth/oauth/{provider}/start` 传入 `"device_name": "web"` 时，`GET /v1/auth/oauth/{provider}/callback` 在换取令牌后直接写入 `lyon_session` Cookie、销毁一次性 state 并返回 **`302 Found`** 重定向到 `/`（非 `web` 设备则保持终端轮询 `/v1/auth/oauth-poll/{state}`）；
     * `POST /v1/auth/logout` 吊销当前 Bearer 或 `lyon_session` 对应令牌并清空 Cookie（`Max-Age=-1`）。
  3. **Cookie CSRF 强制防线（`validateCookieCSRF`）**：凡经 Cookie 鉴权的非安全方法（`POST`/`PUT`/`PATCH`/`DELETE`），服务端强制校验 `Sec-Fetch-Site`（仅放行 `same-origin` / `none`）以及 `Origin` / `Referer` 与当前请求源或 `--cors-origins`（`LYON_CORS_ORIGINS`，仅接受精确 Origin，拒绝 `*`）匹配，不通过一律 `403 FORBIDDEN`。
* **RLS 与 `HUMAN_ORIGIN` 强守卫**：所有用户查询在 PG `app_user` 角色下通过 `FORCE RLS` 强限 `user_id`；`DELETE /v1/sessions/{sid}`、`DELETE /v1/bots/{bid}`、`PUT /v1/me/primary-bot`、`POST /v1/inbox/{id}/resolve`、`POST /v1/bots/{bid}/schedules`、`/v1/market/install|upload|DELETE`、`POST /admin/.../reconcile` 均强制校验 `HUMAN_ORIGIN`（Bot/Swarm 令牌调用一律 `403`）。
* **写操作幂等契约**：写请求必带客户端 UUID v7 `request_id`；同 `(thread_id, request_id)` 同 `payload_sha` 重试返回原回执（`200/202`），摘要变更返回 `409 CONFLICT`。
* **统一错误体**：
```json
{
  "code": "CONFLICT | NOT_FOUND | INVALID | FORBIDDEN | UNAUTHORIZED | QUOTA_EXCEEDED | RATE_LIMITED | PAYLOAD_TOO_LARGE | CURSOR_EXPIRED | WORKSPACE_OFFLINE",
  "message": "人类可读错误描述",
  "trace_id": "4bf92f3577b34da6a3ce929d0e0e4736"
}
```

---

## 2. REST API 与静态托管完整端点目录（对齐 `contracts/v1/openapi.yaml` `1.1.0`）

| 分组 | Method & Path | 职责与核心约束 |
| :--- | :--- | :--- |
| **探针与能力协商** | `GET /healthz` · `GET /readyz`<br>`GET /v1/capabilities` | 存活/就绪检查（验证 PG + Redis）；协商 `api_major`、`contract_version`、`features`（含 `cookie_auth`/`session_delete`/`turn_options`）、`routing`、`budgets`、`streams` |
| **认证与用户管理** | `GET /v1/auth/methods` *(公开)*<br>`POST /v1/auth/register` · `POST /v1/auth/login` *(公开)*<br>`POST /v1/auth/logout` · `GET /v1/auth/me`<br>`POST /v1/auth/github/start` · `POST /v1/auth/github/poll`<br>`POST /v1/auth/oauth/{provider}/start`<br>`GET /v1/auth/oauth/{provider}/callback`<br>`GET /v1/auth/oauth-poll/{state}`<br>`POST /v1/admin/bootstrap` · `GET/POST /v1/admin/users` | 密码注册/登录（支持 `cookie_only: true` + `lyon_session` Cookie + 限流）、GitHub Device Flow（同步桥接 `git_connections`）、Google/OIDC 回调（`device_name=web` 302 回 `/`）、管理员初始化与多用户管理 |
| **会话管理** | `GET /v1/sessions` · `POST /v1/sessions`<br>`DELETE /v1/sessions/{sid}` *(仅 `HUMAN_ORIGIN`)* | 列出未删除会话；新建干净 Session 并绑定常驻主 Bot；**软删除会话**（`204`，`status='DELETED'`，向 `user_feed` 推 `session.deleted`） |
| **双平面 SSE (1)** | `GET /v1/events?cursor=&from=tail`<br>`GET /v1/sessions/{sid}/events?cursor=&from=tail` | **低频看板与控制流**：`user_feed`（账号级）与 `session_feed`（会话级）独立序号，支持 `Last-Event-ID`；当未传 `cursor`（或为 0）且带 **`from=tail`** 时直接从最新序号尾随，不重放历史；由 Redis `WakePubSub` 毫秒触发推送 |
| **平级 Bot 管理** | `GET /v1/bots?include_hidden=` · `POST /v1/bots`<br>`GET/POST /v1/sessions/{sid}/bots` *(兼容别名)*<br>`PUT /v1/me/primary-bot` *(仅 `HUMAN_ORIGIN`)*<br>`GET /v1/bots/{bid}` · `PATCH /v1/bots/{bid}`<br>`DELETE /v1/bots/{bid}` *(仅 `HUMAN_ORIGIN`)*<br>`GET /v1/bots/{bid}/progress` · `GET /v1/bots/{bid}/history`<br>`POST /v1/bots/{bid}/threads/project` | 账号级 Bot 列表（支持 `hidden` 过滤）、换主（活跃 Primary Bot 禁删返回 `409`）、更新配置/指令、5 态安全销毁、冷读 `progress_json` 与分页历史、按 `workspace_binding_key` 挂载隔离 Project Thread |
| **Turn 与控制** | `POST /v1/threads/{tid}/turns`<br>`POST /v1/threads/{tid}/turns/{turn_id}/control`<br>`POST /v1/threads/{tid}/compact`<br>`GET /v1/threads/{tid}/history?before_seq=&limit=` | 提交任务（支持 `target_workspace_id`、`execution_hint`、`attachment_artifact_ids`、`options: {model, reasoning_effort}`）；强类型控制（`STEER`/`CANCEL`/`PAUSE`/`RESUME(expected_revision)`）；显式压缩；分页冷读历史（`limit <= 200`） |
| **双平面 SSE (2)** | `GET /v1/threads/{tid}/snapshot`<br>`GET /v1/threads/{tid}/events?cursor=&delta_cursor=` | 一致性快照（返回 `applied_seq`、`turn`、`delta_cursor`）；**高频单 Thread 详情流**（`durable` + `delta` 携带 `delta_id` + 游标越界发 `resync`） |
| **Needs You 收件箱** | `GET /v1/inbox?status=OPEN&limit=50&cursor=`<br>`GET /v1/inbox/events`<br>`POST /v1/inbox/{item_id}/resolve` *(仅 `HUMAN_ORIGIN`)* | 聚合 8 类人类待办（`APPROVAL` / `QUESTION` / `MCP_TRUST` / `UNKNOWN_RECONCILE` / `BOT_ESCALATION` / `BOT_CREATE_PROPOSAL` / `ROUTINE_CREATE_PROPOSAL` / `SKILL_CREATE_PROPOSAL`）；**Keyset 游标分页**（`limit` 默认 50、上限 200，响应返回 `next_cursor`）；通用 `/resolve` 明确拒绝 `UNKNOWN_RECONCILE`（`400`） |
| **工作区、双执行面与多仓 Git** | `GET /v1/workspaces` · `GET /v1/workspaces/{wid}`<br>`POST /v1/workspaces/local/pair`<br>`POST /v1/me/computer/wake` · `POST /v1/sessions/{sid}/workspaces/cloud/wake`<br>`GET /v1/workspaces/{wid}/fs/tree\|read` · `PUT /v1/workspaces/{wid}/fs/write`<br>`GET /v1/workspaces/{wid}/worktrees` · `POST .../merge\|discard`<br>`POST /v1/workspaces/{wid}/snapshots`<br>`POST /v1/git/connections/probe` · `GET/POST /v1/git/connections` · `DELETE /v1/git/connections/{cid}`<br>`GET /v1/git/connections/{cid}/repos` · `GET /v1/workspaces/{wid}/repos`<br>`POST .../repo/clone\|push\|pr` · `PATCH .../repo/{rid}/active` · `DELETE .../repo/{rid}` | 列出/查询工作区并实时投影隧道在线态（在线覆盖为 `RUNNING`）；签发 120s 本地 `ws-daemon` 配对码；唤醒共享云电脑；文件树/读写（`expected_etag` CAS）；Swarm Worktree 合并/丢弃（仅 `HUMAN_ORIGIN`）；云快照；多 Git 凭据加密托管、零残留克隆、单活跃写仓锁定、默认分支防盲推与控制面建 PR |
| **产物与安全预览** | `POST /v1/uploads/presign`<br>`GET /v1/artifacts/{artifact_id}/download[?raw=1\|inline=1]` | 15m 限定前缀 `users/{uid}/` 预签名直传/下载；`?raw=1` 直接流式附件下载；**`?inline=1` 安全内联预览**（**20 MiB 硬限**超限返回 `413`；仅允许白名单安全 MIME：`image/png\|jpeg\|webp\|gif`、`application/pdf`、`text/plain\|markdown\|csv`、`application/json`；HTML/SVG/JS 等不安全类型自动降级为 `application/octet-stream` + `attachment`；强制附带 `Content-Security-Policy: sandbox; default-src 'none'; img-src 'self' data:; style-src 'unsafe-inline'`、`X-Content-Type-Options: nosniff`、`Cross-Origin-Resource-Policy: same-origin`） |
| **能力市场** | `GET /v1/market/presets` · `GET /v1/market/packages`<br>`POST /v1/market/install` · `POST /v1/market/upload`<br>`DELETE /v1/market/packages/{pkg_id}` *(均需 `HUMAN_ORIGIN`)* | 列出 `plugins/index.yaml` 精选预设与已安装包/工作区同步状态；一键安装预设、GitHub 仓库或远程 MCP；上传 `.zip`/`.tar.gz`/`SKILL.md` 自定义包（`GLOBAL` 限管理员）；完整卸载并级联清理 Skills/MCP/归档/工作区文件 |
| **模型、技能、MCP、记忆与定时任务** | `GET/POST /v1/providers` · `GET /v1/providers/presets` · `POST /v1/providers/probe` · `DELETE /v1/providers/{pid}`<br>`GET /v1/models` · `PATCH /v1/models/{id}/default` · `DELETE /v1/models/{id}`<br>`GET/POST /v1/skills` · `POST /v1/skills/publish` · `GET /v1/skills/{sid}/revisions` · `POST .../revert` · `PUT /v1/bots/{bid}/skills/{sid}`<br>`GET/POST /v1/mcp/servers` · `PATCH/DELETE /v1/mcp/servers/{sid}` · `PUT /v1/bots/{bid}/mcp/{sid}` · `GET /v1/workspaces/{wid}/mcp/status`<br>`GET/POST /v1/me/memories` · `PATCH/DELETE /v1/me/memories/{mid}`<br>`GET/POST /v1/bots/{bid}/schedules` · `PATCH/DELETE /v1/schedules/{id}`<br>`GET/PUT /v1/me/webhooks` | 动态 OpenAI 兼容模型商探活/加密托管/热加载；三层技能版本与回滚；三维 MCP 绑定与单工具权限；账号/Bot 记忆 CRUD；5 段 Cron+时区定时 Routine；离线 Webhook 推送配置 |
| **特权核账与 SPA 托管** | `POST /admin/threads/{tid}/steps/{step_id}/reconcile`<br>`lyon-core --web-dir <dir>`（环境变量 `LYON_WEB_DIR`） | 仅 `admin HUMAN_ORIGIN` 提交证据解锁 D5 `UNKNOWN`；可选在 `:8080` 同源直出 `Lyon Bruv` Web SPA（`index.html` 强加 `spaIndexCSP`、`X-Frame-Options: DENY`、`no-cache`，`/assets/*` 强缓存 `immutable`，路径穿越与符号链接逃逸硬拦截） |

---

## 3. 核心请求 / 响应契约示例

### 3.1 提交任务（含单 Turn 模型覆写）
```json
// POST /v1/threads/{tid}/turns
{
  "request_id": "0194b8c1-7d2a-7000-8a11-000000000001",
  "input": "在本地改完 API 后，启动云端沙箱跑 docker build 和集成测试",
  "execution_hint": "AUTO",
  "target_workspace_id": "ws_loc_01J...",
  "attachment_artifact_ids": ["art_01J..."],
  "options": {
    "model": "openai/gpt-5.2",
    "reasoning_effort": "high"
  }
}
```

### 3.2 收件箱 Keyset 分页与批复
```json
// GET /v1/inbox?status=OPEN&limit=50&cursor=<opaque_base64url>
{
  "items": [ { "item_id": "inb_01J...", "kind": "APPROVAL", "priority": 80, "title": "Approve exec execution" } ],
  "next_cursor": "eyJwIjo4MCwidCI6IjIwMjYtMTItMjNUMDE6MDA6MDBaIiwiaSI6ImluYl8wMUouLi4ifQ"
}

// POST /v1/inbox/{item_id}/resolve (HUMAN_ORIGIN only)
{ "request_id": "0194b8c1-...", "decision": "ALWAYS_ALLOW_IN_SESSION", "comment": "允许本会话测试命令" }
```

---

## 4. 双平面 SSE 事件帧与游标恢复规则

### 4.1 平面 1：`GET /v1/events?from=tail` / `GET /v1/sessions/{sid}/events`
```text
id: 42
event: user_feed
data: {"feed_seq":42,"user_id":"usr_1","kind":"workspace.package.sync","payload":{"package_id":"shipwright","workspace_id":"ws_cld_1","status":"SYNCED"},"occurred_at":"2026-12-23T02:10:00Z"}
```
* `user_feed` 与 `session_feed` 各自维护独立单调 `int64` 序号（无 MVCC 跳号），支持 `Last-Event-ID` 断点补帧；带 `?from=tail` 且 `cursor=0` 时直接定位到当前最新序号避免首次全量历史重放。

### 4.2 平面 2：`GET /v1/threads/{tid}/events?cursor=&delta_cursor=`
```text
id: 1042
event: durable
data: {"seq":1042,"thread_id":"th_1","turn_id":"tn_9","run_id":"rn_2","step_id":"st_3","kind":"tool.completed","payload":{"tool":"apply_patch","summary":"updated 2 files"},"occurred_at":"2026-12-23T02:10:05Z"}

event: delta
data: {"turn_id":"tn_9","delta_id":"1766455805000-0","kind":"assistant.text.delta","text":"正在切换到云端沙箱..."}

event: resync
data: {"reason":"CURSOR_EXPIRED","snapshot_url":"/v1/threads/th_1/snapshot"}
```
* **强制游标规则**：
  1. 平面 1 与平面 2 各自维护独立游标；`event: delta` 通过 `delta_id` + `?delta_cursor=` 断点续传去重（终端已完结 Turn 的迟到 delta 由网关直接过滤）；
  2. 收到 `event: resync` 时，客户端**必须**拉取 `GET /v1/threads/{tid}/snapshot`，并将本地持久游标与 `Last-Event-ID` **无条件替换**为 `applied_seq`（即使向下回退），同时替换 `delta_cursor` 后立即重连；
  3. 客户端必须忽略未知 SSE 事件种类与额外 JSON 响应字段以保证向前兼容。

---

## 5. 产品 A：`lyonbruv` 开发者 CLI / TUI 与 `lyonbruv-skydive`（`harness/`）

* **解耦铁律**：独立 Go Module `github.com/king-ly01/lyon-harness`，编译器物理禁止 `import runtime/internal/*`；仅依赖零三方依赖的 `lyon-sdk` 与终端 UI 库（Bubble Tea / Lip Gloss / Bubbles），**零本地 Agent 大脑、零 LLM/搜索 API Key**。
* **配置隔离（零冲突）**：
  * 默认配置路径：`~/.config/lyonbruv/config.json`（权限 `0600`，环境变量 `LYONBRUV_CONFIG_PATH` / `LYON_CONFIG_PATH`、`XDG_CONFIG_HOME` 可覆写）；
  * 仅在默认路径缺失时提供只读历史回退（`lysen` → `lyonex`），**绝不读写 `~/.config/lyon/` 或 `~/.lyon/`**；
  * 仅存 `runtime_url`、`user_api_key`（及可选 `admin_api_key`）、UI 偏好（`lang`/`theme`/`density`/`effort`/`show_thinking`）与 `ws_daemon_bin`；写操作使用 `LoadDiskConfig` 确保临时环境变量/Flag 绝不误写回磁盘。
* **核心子命令与启动行为**：
  * `lyonbruv`（裸启动）：遵循 `agy` 风格始终创建干净新 Session，全屏 Bubble Tea 分栏 TUI（支持 `--inline` 行内 REPL、`--local [dir]`、`--cloud`、`--model <id>`、`--repo <spec>`、`--yolo`/`--auto-approve`）；
  * `-c` / `--continue`：续接当前目录最近会话；`-r` / `--resume [sid]`：交互选择器或指定 ID 恢复历史会话；
  * `-p <prompt>` / `exec` / `review`：非交互单次/流水线执行，支持 `--json` 与 `--output-format stream-json`，`Ctrl+C` 优雅发送 `CANCEL`；
  * `status` / `doctor` / `sessions [list|rm <sid>]` / `login` / `register` / `whoami` / `logout` / `models` / `repo` / `plugin` / `bot` / `swarm` / `inbox` / `daemon` / `wait` / `admin`。
* **16 条标准 `/` 命令（`harness/internal/cli/repl.go` 精确定义，受 `TestPR2_Canonical16SlashCommands` 守护）**：

| # | 标准命令 | 别名 / 快捷键 | 职责 |
| :-: | :--- | :--- | :--- |
| 1 | `/new` | `/clear` | 创建全新干净 Session |
| 2 | `/resume` | — | 选择并恢复历史 Session |
| 3 | `/model` | `/models` | 切换、列出、设为默认或删除模型 |
| 4 | `/connect` | — | 接入 OpenAI 兼容模型提供商 |
| 5 | `/market` | `/plugin` | 打开能力市场或管理已安装插件包 |
| 6 | `/bot` | `/bots` | 管理平级 Bot：`list\|new\|use\|rm\|progress\|hide\|unhide\|primary` |
| 7 | `/workspace` | `/ws`, `/local`, `/cloud` | 切换执行面：`auto\|local\|cloud\|wake-cloud\|attach-local` |
| 8 | `/repo` | — | 管理 Git 连接与工作区仓库：`list\|connect\|clone\|use\|push\|pr` |
| 9 | `/inbox` | `/drawer` · `Ctrl+Y` | 打开 Needs You 审批/提问抽屉 |
| 10 | `/permissions` | `/yolo`, `/auto-approve`, `/skip-permissions` · `Shift+Tab` | 切换**线程级**自动审批（仅限非毁灭性 `APPROVAL`，绝不自动放行提案/信任/核账） |
| 11 | `/settings` | `/config` | 调整主题、密度、语言、思考展示与推理力度 |
| 12 | `/compact` | — | 触发当前 Thread 上下文压缩 |
| 13 | `/review` | — | 触发只读代码审查（`--base <ref>` / `--commit <sha>`） |
| 14 | `/copy` | — | 通过 OSC-52 复制最新回复到剪贴板 |
| 15 | `/logout` | — | 登出、吊销设备令牌并停止本地 `ws-daemon` |
| 16 | `/quit` | `/exit` | 退出 `lyonbruv` |

* **Windows 浮窗适配器（`harness/cmd/lyonbruv-skydive`）**：复用同一 `/v1` 客户端，将开源 Windows 桌面浮窗 `HarnessPanel.exe` 桥接至 `lyon-core`，支持原生步骤边界 `STEER`、多端审批自动同步与远程连接。

---

## 6. 产品 B：`Lyon Bruv` 独立 Web SPA（`clients/lyon-bruv/web/`）

* **定位与纯投影原则**：独立轻量图形前端（React 19 + TypeScript + Vite + Tailwind + Zustand + `marked` + `dompurify` + `@tanstack/react-virtual` + `cronstrue`），**完全作为服务端 `/v1` 状态的纯投影层**，不保存第二份记忆/权限/工作流真相，也不存放任何明文凭据（统一 `cookie_only: true` + `credentials: 'include'`）。
* **双平面 SSE 工程实现**：
  * **平面 1 多标签单连接（`src/sse/plane1Leader.ts`）**：使用 **Web Locks**（`navigator.locks.request('lyon-bruv-plane1-leader', {mode: 'exclusive'})`）选举唯一 Leader 标签页建立 `GET /v1/events?from=tail`，再通过 **`BroadcastChannel('lyon-bruv-feed')`** 广播事件与终态错误给所有同源标签页（浏览器不支持 Web Locks 时自动退化为直连）；
  * **平面 2 `fetch` 流与强制 `resync`（`src/sse/stream.ts`）**：基于 `fetch` ReadableStream 消费 `GET /v1/threads/{tid}/events`（支持自定义 Header 与 `credentials: 'include'`），维护独立 `cursor` / `deltaCursor` 与退避重连，收到 `event: resync` 立即拉取快照并无条件覆写游标后瞬时重连；配合 `rafBatcher.ts` 批量合帧避免高频吐字卡顿。
* **5 类通用交互卡（`src/components/chat/InteractiveCards.tsx`）**：
  1. `ApprovalCard`：人工显式点击放行/拒绝（附可选备注，永不自动批准）；
  2. `QuestionCard`：支持快捷选项按钮与自定义回复；
  3. `ProposalCard`：统一承接 Bot/Routine/Skill 创建提案、外部来源信任（`MCP_TRUST` 校验 `config_sha256`）与上报提醒；对 `UNKNOWN_RECONCILE` 仅提示管理员核账，绝不发往通用 `/resolve`；
  4. `ArtifactCard`：支持图片/PDF/文本通过 `?inline=1` 安全内联预览与直链下载；HTML 产物通过纯文本拉取后放入严格沙箱 `<iframe>`；
  5. `SwarmProgressCard`：展示多助手后台并行子任务状态、汇总进度与产出摘要。
* **非开发者友好设计与硬安全护栏**：
  * **简易模式（Easy Mode / `simpleMode`）**：一键隐藏模型参数与高级工程选项，默认主助手展示为 **`Lyon Bruv`**（委派协作时顶部身份胶囊切换为 `Lyon Bruv ↔ @助手`）；右侧 `DetailsDrawer` 仅保留 4 个清晰标签（概览与记忆 / 文件 / 定时任务（`cronstrue` 人类可读化）/ 电脑状态）；
  * **零 TUI 术语泄漏自动化守卫（`src/i18n/__tests__/noTuiLeak.test.ts`）**：Vitest 单测强制扫描 `zh-CN` 与 `en-US` 全部文案，禁止出现 `ws-daemon`、`/compact`、`/steer`、`/drawer`、`/yolo`、`TOOL_PACK`、`SKILL_PACK`、`ETag`、`delta_cursor`、`UNKNOWN_RECONCILE`、`Primary Bot`、`Peer Bot`、`SLUG`、`Turn`、`Thread`；
  * **严格产物 HTML 沙箱**：HTML 产物与文件预览一律渲染于 `<iframe sandbox="allow-scripts" referrerPolicy="no-referrer" srcDoc={...}>`（**绝不授予 `allow-same-origin`**），其他允许内联的文件采用 `sandbox=""` 零脚本隔离。
