# Grok Bot 双侧改造方案（`lyonex v0.12.0+` Harness × `lyon-core` Runtime）

> **编制基线**：本地工作树（over `2589614`）× 上游 `king-ly01/lyonex` `v0.12.0+`（`1c14f10`）  
> **证据来源**：4 路只读 Swarm 审计（模型 `ai-union/business-gpt-6.3-astra`，零改动校验通过）  
> **测试/验收环境**：`linyang@100.99.32.117:/home/linyang/lyon_go`（`radar-k3d` 集群 `lyon-core` 命名空间）

---

## 一、核心原则、常驻 Primary Bot 机制与 Monorepo 边界

1. **产品定位**：面向个人的 **Grok Bot**（常驻 Primary Bot 总管 + 专职持久 Bot + 后台并发 Swarm + 一人一台共享云电脑 + 按需配对本机目录 + 共享记忆与技能库 + 定时 Routine + 统一 Needs You 人类收件箱）。
2. **常驻 Primary Bot 机制（已核对真实 Grok Bot 行为）**：
   - 每个用户的个人 Home **默认常驻 1 个 Primary Bot（Chief of Staff 总管，默认 `assistant`）**，开箱即聊、统一接需求并协调其他专职 Bot 与后台工兵。
   - **Primary Bot 保护铁律**：处于 Primary 状态的 Bot **不可直接删除**；必须先通过显式切换（`PUT /v1/me/primary-bot` / *Replace Primary Bot*）把总管身份转移给另一只 Bot 后，才允许永久删除原 Primary（也可选择 **Hide** 软隐藏，Routine 照跑）。
   - **新增专职 Bot 授权铁律**：服务端**严禁**模型暗中落库新建持久 Bot；用户用自然语言说“帮我建 3 个资讯 Bot”时，主 Bot 生成 `BOT_CREATE_PROPOSAL` 确认卡进 Needs You，用户按回车确认（产生 `HUMAN_ORIGIN`）后正式创建。
3. **自然交互优先**：
   - **90% 靠自然语言对话**：上网搜资讯、开并发 Swarm、给同事 Bot 派活、记偏好、定闹钟、改代码跑测试，全由 Agent 自动调用底层工具，**用户无需背诵命令**。
   - **关键动作靠交互确认卡（回车即过）**：涉及敏感操作、安全审批、新建/删除持久 Bot 时，弹出交互卡片按回车确认。
   - **`/` 斜杠命令仅作快捷菜单**：用于切 Bot 窗口（`/bot`）、集中看待办（`/inbox`）、一键审代码（`/review`）、调整外观（`/theme`、`/density`）等。
4. **Go Multi-Module Monorepo（单仓开发 + 编译期硬解耦 + 随时一键分推）**：
   - 单个仓库拆为两个独立 Go Module + 一份独立契约目录，Go 编译器通过 `internal/` 可见性规则**从编译期物理禁止** `harness` 引用 `runtime` 内部包：
     - `runtime/`（独立 `go.mod`: `github.com/king-ly01/lyon-core`）：`cmd/lyon-core`、`cmd/ws-daemon`、`internal/{core,gateway,hands,plugins,middleware,codemode,seams}`、`api/proto/handsv1`、`pkg/redact`、`migrations/`、`deploy/`
     - `harness/`（独立 `go.mod`: `github.com/king-ly01/lyonex`）：`cmd/lyonex`、`internal/{cli,ui,i18n,wire/v1}`（零服务端/DB/模型依赖）
     - `contracts/v1/`：权威 OpenAPI 3.1 + SSE JSON Schema + Golden 契约样例
     - 根目录 `go.work`（本地联合开发）+ `scripts/split-publish.sh`（未来可随时用 `git subtree split --prefix=harness` / `--prefix=runtime` 分推到两个独立远端仓库）。

```text
  [Lyon CLI Harness (v0.12.0 UI)]    [未来 Web / App / IM Harness]
                 │                                 │
                 └────────────────┬────────────────┘
                                  │
    ══════════ 唯一契约：Grok Bot /v1 协议 (contract-v1.x.y) ══════════
    ① 鉴权与握手   Bearer Token (零本地LLM Key) + GET /v1/capabilities
    ② 幂等写入     REST + UUIDv7 request_id (断网重发不重复执行)
    ③ 双平面推送   Plane 1 全局状态(刷Dock/小红点) + Plane 2 对话流(delta/durable/resync)
    ④ 附件直传     Presign URL 上传/下载 (只传 artifact_id，不塞大二进制)
    ⑤ 本机“手”     仅本机模式拉起独立 ws-daemon，CLI 自身绝不碰代码/Shell
                                  │
                     [lyon-core Runtime (多副本)]
        Control Plane (:8080/:8081/:9090) · Brain · PG17 · Redis · S3
```

---

## 二、Phase 0（P0）：底座止血、协议就绪与 `v0.12.0` 终端 UI 接入

> **目标**：把 4 路 Swarm 审计出的高危安全/恢复暗坑全部清零，同时把上游 `v0.12.0` 最亮眼的 **底部 Dock + 实时 Activity + 富 Markdown** 干净接入薄 CLI，并在 `100.99.32.117` 上立即可见。

### P0-1 · `/v1` 协议与双平面恢复修复（Runtime + CLI 协议层）
| 改造项 | 具体改动文件 | 要解决的问题 |
|---|---|---|
| 新增能力握手 `GET /v1/capabilities` | `internal/gateway/public.go`、`api/openapi/v1.yaml`、`internal/cli/client.go` | 返回 `contract_version`、`features`、`routing`、`budgets`、`dock`、`streams`；CLI 先握手再开放特性，老服务端 404 时平滑回落基线 |
| 修复 `snapshot` 字段错位与游标越界 | `internal/gateway/handlers_turns.go`、`internal/cli/client.go`、`internal/cli/repl.go` | 统一返回 `applied_seq` + 结构化 `turn` + `snapshot`（不再用 `MAX(head, projection)` 导致漏事件），CLI 同时兼容新旧字段 |
| 修复 Redis `delta` 重复与 `resync` 死循环 | `internal/gateway/sse.go`、`internal/cli/sse.go`、`internal/cli/oneshot.go` | `delta` 附带 `delta_id` 与字节偏移，支持独立 `delta_cursor` 续传去重；收到 `resync` 时强制重置本地游标（允许回退）并拉快照；修复 `sawTextDelta` 吞掉最终定稿内容的问题 |
| 5 项 Token 计数贯通 | `internal/seams/seams.go`、`internal/plugins/llm/openai/adapter.go`、`internal/core/brain.go` | 贯通 `prompt / cached / completion / reasoning / total` 5 计数器，写入终态 `durable` 事件与 JSON 输出，按 `usage_revision` 覆盖而非累加重复帧 |
| 同步 `ws-daemon` 协议定义 | `api/proto/handsv1/tunnel.proto`、`api/proto/handsv1/handsv1.go` | 补齐 `action_sha`、`DELETE`、`refuse_unread`、`stdin_data` 字段并加握手能力位校验 |

### P0-2 · Grok Bot 身份边界、授权与删除一致性（Runtime 侧）
| 改造项 | 具体改动文件 | 要解决的问题 |
|---|---|---|
| 严格 Bot 创建权（常驻 Primary Bot + 自然语言提案确认卡） | `runtime/internal/gateway/handlers_sessions_bots.go`、`runtime/internal/core/tools_catalog.go`、`runtime/internal/core/policy.go`、`runtime/internal/core/tools_dispatch.go` | 个人 Home 保留 1 个常驻 Primary Bot（不可直接删除，需先 `PUT /v1/me/primary-bot` 换主；支持 `Hide` 软隐藏）；关闭模型直接落库建新 Bot，用户说人话要求新建持久 Bot 时改为生成 `BOT_CREATE_PROPOSAL` 确认卡进 Needs You，用户回车确认后由 `HUMAN_ORIGIN` 正式落库 |
| 修复 Bot `instructions` 写入失效 | `internal/gateway/handlers_sessions_bots.go`、`internal/core/context.go` | 统一 `profile_json` 字段，使创建/修改 Bot 时传入的 `instructions` 正确进入 Brain System Prompt |
| Needs You 原子事务与 `UNKNOWN_RECONCILE` 防误关 | `internal/gateway/handlers_inbox_admin.go`、`internal/core/policy.go` | 禁止普通 `/inbox resolve` 关闭 `UNKNOWN_RECONCILE`（强制走管理员核账端点）；审批/MCP 信任改为校验 kind + 摘要 + 单事务落盘；细化 `ALWAYS_ALLOW_IN_SESSION` 作用域为 `owner + bot + workspace/config_sha`，彻底拒绝单机 `--yolo` 进程绕过 |
| 统一可重启 Bot 删除编排 | `internal/gateway/handlers_sessions_bots.go`、`internal/core/reconciler.go` | HTTP `DELETE /v1/bots/{bid}` 复用 Brain 级联逻辑：立栅栏 `REMOVING` → 停 Routine → 取消所有归属工兵 → NACK 未读委托 → 存在任意 `UNKNOWN` 时进入隔离保留证据，核账后自动归档 |

### P0-3 · Hands（`ws-daemon`）与动态工具安全加固（Hands + Brain 侧）
| 改造项 | 具体改动文件 | 要解决的问题 |
|---|---|---|
| `apply_patch` 防误删与旧视图覆盖 | `internal/hands/patch.go`、`internal/hands/jail.go`、`internal/core/tools_dispatch.go` | 移植上游删除前像（preimage）完整比对 + 对已有文件写/补丁默认启用 `RefuseUnread`/ETag；Swarm 挂载查错改为严格 Fail-Closed，绝不退回主目录可写 |
| 打通动态 MCP 权威目录与标准 `tools/call` | `internal/core/tools_dispatch.go`、`internal/hands/mcpwatch.go`、`internal/gateway/public.go` | 信任后执行 `tools/list` + 上游 Schema 清洗入库（不暴露 env/密钥）；调用统一走标准 `tools/call {name, arguments}`；传递 worktree/只读边界到 Hands 并校验；修复 HTTP MCP 分片 SSE 线性扫描 |
| 生产禁 Mock 搜索 & 子进程沙箱收紧 | `cmd/lyon-core/main.go`、`internal/plugins/websearch/service.go`、`internal/hands/exec.go` | 未配置真实搜索引擎时明确返回 `UNAVAILABLE` 而非假结果；统一 `exec`/PTY/stdio-MCP 子进程环境隔离与沙箱能力探测（Landlock/bwrap/Seatbelt） |

### P0-4 · Harness 移植 `v0.12.0` 纯 UI 核心并点亮底部 Dock（CLI 侧）
| 改造项 | 具体改动文件 | 要解决的问题 |
|---|---|---|
| 同步并彻底断耦 `internal/ui/` | `internal/ui/{dock,activity,markdown,banner,prompt,renderer,widgets,term,terminal_linux,terminal_other,poll_darwin,poll_windows}.go`、`internal/ui/runtime_status.go`、`internal/i18n/i18n.go` | 移植 `v0.12.0` 富 Markdown、底部 3 行 Dock、右侧 Activity 条、多平台 TTY；**切断 `ui` 对 `model`/`permissions`/`tools` 的 3 处 import**，做到仅依赖 `i18n` + 标准库 |
| 真正激活底部 Dock 与单写者循环 | `internal/cli/repl.go`、`internal/cli/cli.go`、`internal/cli/oneshot.go` | TTY 交互下调 `EnterScreen` + `SetStatus` + `ReadPromptDraft(ctx, "› ", ...)`；将 Plane-1 Feed、Plane-2 流式输出、Markdown 缓冲、Ctrl+C 取消统一收口为**单写者渲染循环**，杜绝并发花屏与残缺转义码；修复 `swarm.updated` payload 解析错位；移除误导性的 `--dangerously-skip-permissions` 别名 |
| 梳理命令与参数注册表 | `internal/cli/repl.go`、`internal/cli/cli.go` | 保留纯 UI 命令（`/help`/`/quit`/`/clear`/`/lang`/`/thinking`/`/theme`/`/density`）+ Grok Bot 命令（`/bot`/`/swarm`/`/cloud`/`/inbox`/`/review`/`/compact`/`/models`/`/effort`/`/steer`/`/pause`/`/resume`/`/sessions`/`/new`/`/skill`/`/mcp`/`/status`/`/usage`/`/timeline`）；彻底剔除 `/connect`、`/permissions`、`/trust`、`/workflow`、`/plugins`、`/sharing`、`/undo`、`/redo` 等 21 个单机冲突命令 |

**Phase 0 验收门槛**：
- 本地全量 `go test -race ./...` 全绿 + 依赖检查确认 `cmd/lyonex` 零服务端/引擎/DB 依赖、`internal/ui` 零引擎依赖；
- `100.99.32.117` 真机实测：打开 `lyonex --local .` 看到 `v0.12.0` 底部 Dock + 实时 Activity + 富 Markdown 表格/代码高亮；自然语言说“帮我建 2 个 Bot”弹出确认卡回车创建；强杀/断线重连后无重复吐字、无死循环、5 项 Token 准确。

---

## 三、Phase 1（P1）：Grok Bot 完整产品闭环 + `v0.11–v0.12` 核心能力移植

> **目标**：把“一个人养多只 Bot、共享云电脑与记忆、关机定时跑、贴图/浏览器视觉验收、真实证据不瞎编”的完整 Grok Bot 体验跑通。  
> **KV Cache 护栏**：保持 Brain 的 **16 个固定内置工具**字节级不变，以下新增能力全部挂到服务端鉴权、可按需发现的 `brain.*` 命名空间。

1. **个人长期工作台 & 一人一台共享云电脑**
   - 新增迁移 `0003_personal_home_memory_schedules.sql`：`personal_homes`、`user_computers`、`workspace_grants`。
   - 同一用户换终端、开新会话自动复用同一套 Bot 名单与同一台云电脑磁盘；默认云执行，本机 `--local` 显式授权，本机离线时挂起通知而绝不偷偷切云。
2. **跨 Bot 协作闭环 & 实时进度投影**
   - 新增 `bot_dispatches` 表与 `brain.bot_await_turn`（挂起等同事结果，不占 Lease，超时可复用句柄续等）；
   - 新增 `brain.bot_read_history` & `GET /v1/bots/{bid}/history`（按需分页冷读脱敏历史，默认隔离，标 `INFORMATION_ONLY`）；
   - Brain 在各状态跃迁时实时刷新 `bots.progress_json`（按 `progress_seq` 防旧 Run 覆盖），并打通 `BOT_ESCALATION` 上报卡；
   - `swarm_spawn` 拆分 `context_mode=task_only|parent_snapshot` 与 `isolation=borrowed_ro|worktree`，兼顾继承上下文并行与隔离改码。
3. **全局共享记忆 + 共享 Skill 加载 + `LYON.md`**
   - 新增 `user_preferences`、`user_memories` 表 + `/v1/me/memories` 接口 + `brain.remember` / `brain.recall_memory`（区分私有与显式共享，可查可忘）；
   - 把已有的 `skills` 表接通 `brain.load_skill`（验 owner/版本/摘要按需加载）；
   - 通过 Hands 受限读取 `LYON.md` / `AGENTS.md` 作为低信任项目说明注入上下文尾部。
4. **定时 Routine & 离线推送**
   - 新增 `routines`、`routine_runs`、`notification_outbox` 表 + `/v1/bots/{bid}/schedules` + `brain.schedule`；
   - Brain 新增到期租约扫描循环（按 IANA 时区与唯一 `(routine_id, scheduled_at)` 防重），客户端离线时照常按点唤醒云电脑执行并落盘通知。
5. **吸收 `v0.11–v0.12` 三大高价值引擎能力**
   - **逻辑 Turn 预算账本**（参考 `v0.12.0` `ledger.go`）：跨审批暂停/故障转移持久化步数、工具调用数、读取上限与费用上限，超限明确返回 `BUDGET_EXCEEDED` 与未完成清单。
   - **证据驱动验收**（参考 `v0.11.0` `acceptance.go` + `evidence.go`）：修改文件后自动令旧测试证据失效，基于真实工具回执区分 `PASS / PARTIAL / UNVERIFIED / BLOCKED`，彻底杜绝“嘴上说跑过了实际没执行”的假完成。
   - **多模态视觉链路 + 临时目录安全回收**：
     - 贯通 `attachment_artifact_ids` → AI Gateway 鉴权拉图 → 模型适配器图像 Part；
     - 新增 `brain.view_image`（Hands 校验/裁剪/缩放 ≤4MiB PNG 上传为 Artifact）+ AI Gateway 8 色块 `vision_probe` 缓存路由；
     - 云端/受控 `extras/visual-mcp` 改为长驻会话 Actor（保留浏览器页面与截图摘要校验，不再单次调用即杀进程）；
     - 移植 `v0.12.0` `session_reap_linux.go` 到 `ws-daemon`，仅回收崩溃遗留的受控临时目录。
6. **Harness 同步补齐**
   - 新增 `GET /v1/threads/{tid}/history` 启动冷回放（重开 `-c` / `--session` 自动还原带富 Markdown 的历史记录）；
   - 底部 Dock 完整接入 6 项实时投影（`@bot`、云/地在线、`Needs You N`、`Swarm M`、5 项 Token/Cache、右侧 `activity`）；
   - 补齐 `/attach`、`/remember`、`/memory`、`/routine`、`/history`（均按 `/v1/capabilities` 动态开启）。

---

## 四、里程碑执行顺序（Monorepo → P0 → 全量 P1 → 分推发布脚本）

- **M0 · Go Multi-Module Monorepo 骨架落地**：拆分 `runtime/`（`github.com/king-ly01/lyon-core`）、`harness/`（`github.com/king-ly01/lyonex`）、`contracts/v1/`，配置 `go.work`、`deploy/Dockerfile.*`、`scripts/deploy-remote.sh`、`scripts/split-publish.sh`；双模块 `-race` 全绿 + 编译期依赖隔离检查通过。
- **M1 · P0 协议与恢复修复 + Grok Bot 安全边界**：`GET /v1/capabilities`、`snapshot`/`delta_cursor`/`resync` 修复、5 项 Token、常驻 Primary Bot 保护 + `BOT_CREATE_PROPOSAL` 确认卡、`instructions` 修复、`UNKNOWN_RECONCILE` 保护、Bot 删除级联、`apply_patch` 删除前像 + `RefuseUnread`、动态 MCP `tools/list` + `tools/call`、生产禁 Mock 搜索、`handsv1` 协议同步。
- **M2 · P0 Harness 接入 `v0.12.0` 纯 UI 核心**：同步 `dock.go` / `activity.go` / `markdown.go` / 跨平台 TTY，彻底切断 `ui` 旧引擎引用，启用 `EnterScreen` + `ReadPromptDraft` + 单写者循环，清理 21 个单机冲突命令；部署 `100.99.32.117` 真机验收新终端界面。
- **M3 · P1 个人 Home + 共享云电脑 + 跨 Bot 协作闭环 + 全局记忆/技能**：`0003` 迁移、`personal_homes` + `user_computers`、`bot_dispatches` + `brain.bot_await_turn` + `brain.bot_read_history` + 实时 `progress_json` + `BOT_ESCALATION`、`user_memories` + `brain.remember`/`recall_memory` + `brain.load_skill` + `LYON.md`、`swarm_spawn` `context_mode` 拆分。
- **M4 · P1 定时 Routine + 预算账本 + 证据驱动验收 + 多模态视觉链路**：`routines`/`routine_runs`/`notification_outbox` + Brain 租约调度、Turn 预算账本（`ledger`）、证据驱动验收（`acceptance`+`evidence`）、`attachment_artifact_ids` 贯通 + `brain.view_image` + AI Gateway `vision_probe` + 长驻 `visual-mcp` Actor + `session_reap_linux` 临时目录安全回收 + Harness 历史冷回放与完整 6 项 Dock 投影。
- **M5 · 契约测试矩阵 & `100.99.32.117` 全场景闭环验收**：完整 OpenAPI + SSE Schema + 跨版本契约 CI + 真机全场景实测（含 `git subtree split` 分推演练）。

## 五、`/grill-me` 终审锁定决策（全部闭环，零未决项）

1. **账号级常驻 Bot + 按目录自动挂载独立 Project Thread（不动承重墙 4 项增量）**：
   - `bots` 与共享云电脑升格为账号级（`user_id`）全局常驻，保留 1 个常驻不可直接删除的 Primary Bot（需先换主才可删原主）；`bots` 持有 `main_thread_id`，且同一 Bot 在不同 `--local <dir>` 下自动挂载独立 `Project Thread`（`threads.workspace_binding_key`），彻底避免多终端 Lease 互卡、上下文混杂与 SSE 串屏。
   - 新增账号级看板事件流 **`GET /v1/events`（`user_feed`，按 `user_id` 聚合 `feed_seq`）**，任意终端实时同步全部常驻 Bot 状态、后台 Swarm 数量与跨终端 Needs You 红点。
   - `bots` 新增 `hidden BOOLEAN NOT NULL DEFAULT FALSE` + `PATCH /v1/bots/{bid}` 软隐藏/恢复（Routine 照跑，不删历史）。
   - `POST /v1/threads/{tid}/turns` 支持显式 `target_workspace_id`，本机 `--local <dir>` 精准路由到当前终端工作区，不覆盖云电脑或其他终端。
2. **纯薄 5 模块分栏 TUI 架构（`harness/cmd/lyonex` + `harness/internal/`）**：
   - 模块划分：`client/`（REST + 双平面 SSE 重连/resync）、`store/`（单一单向 Reducer 折叠 Plane 1 + Plane 2 为唯一 `UIState`）、`daemonctl/`（仅 `--local` 时拉起并托管本机 `ws-daemon`）、`tui/`（宽屏左右分栏：左侧 Bot 名单/状态/Swarm/Needs You + 右侧富 Markdown 流式对话与监督进度 + `Ctrl+I` 全局待办抽屉 + `Tab` 秒切 Bot；窄屏自动折叠侧边栏）、`headless/`（非交互 `-p`/`exec`/`review`/`--json` 脚本模式）。
3. **3 档权限与 `--yolo` 边界**：
   - **任何模式（含 `--yolo`）必经人类确认**：永久删除 Bot、首次 `.mcp.json` 信任、管理员 `UNKNOWN` 核账（毁灭性命令永远 `DENY`）；
   - **普通模式弹窗、`--yolo`/`--auto-approve` 自动放行**：非白名单本机 `exec`；
   - **自然语言建持久 Bot / 建定时 Routine**：弹极简确认卡回车放行（防网页注入偷偷建 Bot 烧钱）；临时 **Swarm** 与写 **全局记忆** 零弹窗直通。
4. **真实联网搜索 + 看图 + `agent-browser` + 离线 Webhook**：
   - `web_search` 废除生产 Mock：有 Tavily/Brave/SearXNG Key 优先用，无 Key 自动降级到免 Key 真实搜索（DuckDuckGo + Wikipedia）；
   - 原生打通 `view_image` + `attachment_artifact_ids` 贴图 + 模型视觉探针；浏览器默认支持 `agent-browser` CLI 并保留标准 MCP 挂口（不硬绑 Python `visual-mcp`）；
   - 终端 Inbox/Dock 必做，同时预留用户级轻量 Webhook 推送出口（飞书/钉钉/Telegram/Bark/通用 HTTP）。
5. **分支与 Monorepo 交付策略**：
   - 在本仓库新建专用分支（如 `feat/grok-bot-runtime`）承载 `runtime/` + `harness/` + `contracts/v1/` Multi-Module Monorepo，**不触碰 `origin/main` 单机版历史**；预留 `scripts/split-publish.sh` 供后续按需拆仓分推（提交与推送前均需用户确认）。
