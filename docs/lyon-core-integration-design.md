# `lyon-core` v3.4 接入 `lyonex` CLI 共识架构与闭环缺口设计

> **基线代码**：[new_lyon](file:///home/ap_14292/new_lyon) @ `2589614`（`v0.4.2`）  
> **基准规范**：`lyon-core` 企业级 Workspace Agent Runtime 架构规范（Go 方案 · v3.4）  
> **场景定位**：**纯个人场景**（所有 Session / Bot / Workspace / Inbox 均严格归属单 `user_id`，不含多人共享 Team Bot），以 `lyonex` 作为纯远程 REST + SSE CLI Harness 打造 Grok Bot 形态系统。

---

## 1. 已拍板核心共识（Agreed Decisions）

| 维度 | 已拍板结论 |
| :--- | :--- |
| **仓库与 Go Module** | **单仓单 `go.mod`**：在 `new_lyon` 根目录直接按 Spec §9.1 新建 `cmd/lyon-core/`、`cmd/ws-daemon/`、`pkg/redact/`、`api/`、`internal/core/`、`internal/seams/`、`internal/middleware/`、`internal/gateway/`、`internal/plugins/`、`internal/codemode/`、`migrations/`、`deploy/helm/`；`cmd/lyonex` 不 import 服务端重包，保持瘦客户端构建 |
| **CLI 与旧代码去留** | **纯 `lyon-core` Harness**（不保留本地双引擎）：保留并改造 `internal/ui`、`internal/i18n`、`internal/cli`；抽离复用 `internal/model`（AI Gateway OpenAI SSE/重试）、`internal/mcp`（stdio/HTTP MCP）、`internal/tools/patch.go`（`ws-daemon` `fs.patch`）、`internal/agent/compact.go` 与 `circuit_breaker.go`；移除本地 `agent.Engine`、Landlock、JSONL/WAL store、本地 `sharing` |
| **本地目录边界** | `lyonex` 是纯远程 Thin Client，**彻底不操作本地工作目录**（移除 `-C/--workdir`、`/cd`、本地 `git diff`、本地 `.lyonex/`、`sandbox`、`hooks`、`worktrees`、`undo`/`redo`、`memory` 等本地命令），所有文件均活在远端 Workspace 容器内 |
| **领域模型演进** | 保留 `Session / Thread / Turn / Run / Step` 5 级内核不动；在 `Session` 下增加 `Bot` 概念（1:1 绑定主 `Thread`）；修订工作区模型为 **`主任务 1:1 独占 Workspace 容器` + `容器内 1:N git worktree`**（`fork` 新独立对话线仍从 OSS 快照克隆独立 Workspace） |
| **脑层工具面** | 在 Spec 原有 8 工具（`fs_read/fs_tree/fs_search/fs_write/fs_edit/exec` + `tools_search` + `codemode_exec`）基础上，纳入 `apply_patch`（复用 `patch.go`）、`ask_question`（仅主 Bot 可用，落 `interactions(QUESTION)`）及多 Bot / Swarm 编排工具；**移除 `todo` 独立工具**（进度收口到结构化状态）；Web / 长期 Memory 走远程 MCP |
| **安全策略与子 Bot** | 默认沙箱内高效策略（工作区读写/`apply_patch` 默认 `Allow`；`exec` 常规构建测试 `Allow`、写外部/高危命令 `Ask` 永不过期审批、极端破坏 `Deny`；支持 `--policy strict` 全写与 `exec` 均 `Ask`）。**子 Bot / Swarm 工兵不直接向用户弹审批或提问**：命中 `Ask` 走 Fail-Closed 拦截返 `POLICY_REQUIRES_USER_APPROVAL` 由子 Bot 换方案或上报主 Bot 统一请示用户；父销毁时所有子工兵/附属子 Bot 级联销毁 |
| **D6 密钥与鉴权** | LLM API Key 100% 锁死在 Control Plane AI Gateway；CLI 仅存 `runtime_url`、`user_api_key`（及可选 `admin_api_key`）；上游多组 OpenAI 兼容端点与测试用户/管理员 API Key、JWT 密钥通过 Helm + K8s Secret（本地不入库的 `values-k3d-local.yaml`）注入，CLI `/models` 从 `GET /v1/models` 动态拉取切换 |
| **交付与验收范围** | 全量实现 Spec v3.4 全部模块（含 `IncusProvisioner` 代码与单测），在 `linyang@100.99.32.117` 复用 `radar-k3d` 新建 `lyon-core` namespace 部署，在测试机用 `lyonex` CLI 跑通 Spec §9.2 全部 5 项硬验收 + 多 Bot 协同验收 |

---

## 2. 分层改动逐节拆解（已过关部分）

### 第 1 节（已对齐）：`Session` 下加 `Bot` 概念，各层改动清单
- **PG 存储**：新增 `bots` 表（1:1 绑定主 `thread_id`），`threads` 表补 `kind`、`lifecycle_status`、`owner_bot_id`。原 `Thread` 的 Lease / Fencing Epoch / Checkpoint / Turn 状态机完全复用。
- **Control Plane**：新增 `/v1/sessions/{sid}/bots` 与 `/v1/bots/{bid}` 路由；`AuthAndRBAC` 校验 `user_id` 个人归属 + 防 LLM 自越权（禁止 Bot 调人类专属审批/误删持久化独立 Bot）；管理 Bot 生命周期（`ACTIVE → REMOVING → REMOVED`）；AI Gateway 可选按 `bot_id` 独立预算限额。
- **Brain**：接管 `Thread` 时读 `bots.profile_json`（提示词、模型、effort、工具白名单）；`SKIP LOCKED` 调度索引追加 `AND lifecycle_status = 'ACTIVE'` 防止已删 Bot 复活。
- **`ws-daemon`**：**零感知 `Bot` 概念**（守住“手无智能”红线）。
- **`lyonex` CLI**：从面对抽象 `thread_id` 切换为面对带名称与状态的 Bot 列表（如 `main`、`backend`、`reviewer`）。

### 第 2 节（已对齐）：工作区与 Worktree，`ws-daemon` 4 项精准改造
- **PG 存储**：新增 `workspace_mounts` 表（`OWNED | BORROWED_WORKTREE | BORROWED_RO`，借用挂载占 **0** 个额外容器配额，不撞单用户 `RUNNING <= 3` 上限）。
- **`ws-daemon` 4 项改造**：
  1. `HostFrame` 增加可选 `worktree_id` 与 `read_only`；有 `worktree_id` 时将 Go `os.Root` 牢笼锁死在 `/workspace/.worktrees/<worktree_id>/`（物理隔绝主目录、兄弟 worktree 与父 `.mcp.json`）；`read_only=true` 硬拒一切写操作与 `exec`。
  2. `CancelRequest` 按 `(thread_id, step_id)` 精准强杀对应 PGID 进程组，不误伤同容器其他 Bot。
  3. 新增 `WorktreeReq`（建/diff/打补丁/清理 worktree），并在已有 `FileMutationQueue` 中通过虚拟锁键 `"__git_meta__"` 串行化 Git 元数据操作，消除 `.git/index.lock` 并发撞锁。
  4. 只要 `workspace_mounts` 存在 `ACTIVE` 借用挂载，控制面禁止父容器进入 `DRAINING → SLEEPING` 休眠；OSS 增量快照自动排除 `.worktrees/`。

---

## 3. `lyon-core` v3.4 源码/规范逐行审计发现的 12 项闭环缺口（待逐节确认后定稿）

> 以下为 Worker 4 审计 `lyon-core` v3.4 规范与 `new_lyon` 基线代码后汇总的完整闭环缺口清单，在不破坏原 17 表与三条架构红线的前提下，通过 **5 张增量表 + `ws-daemon` 扩展 + 双平面 SSE** 全部闭合。

### 3.1 8 项 P0 阻断级缺口

| 编号 | 缺口名称 | 根本问题 | 闭环收口方案 |
| :---: | :--- | :--- | :--- |
| **G1** | Bot 实体与 `threads` 生命周期缺失 | `threads` 无 `kind`/`lifecycle_status`/`slug`/`profile_json`；`SKIP LOCKED` 可能拉活正在删除的 Thread | 新增 `bots` 表 + `threads.(kind, lifecycle_status, owner_bot_id)`；`idx_threads_ready` 加 `lifecycle_status = 'ACTIVE'` |
| **G2** | 共享容器 Worktree 隔离、配额与 `.git` 锁 | `workspaces.thread_id` 独占 + `maxRunningPerUser=3` 阻塞并行工兵；`os.Root("/workspace")` 拒 `/tmp` worktree；存在 PGID 误杀、休眠误停、`index.lock` 竞争 | 新增 `workspace_mounts`（借用占 0 配额）+ `ws-daemon` 4 项补丁（见第 2 节） |
| **G3** | 异步后台 Swarm 与丢失唤醒竞态 | 同步委派阻塞父 Bot；异步工兵若在父 `RUNNING→SUCCEEDED/WAITING` 瞬间结束会丢失唤醒 | 提供非阻塞 `swarm_spawn` + 释放 Brain 内存的持久挂起 `swarm_wait`（`TurnWaiting`）；工兵终态事务用确定性 `request_id` 写父 `control_inbox(SYSTEM_EVENT)` 并配合 `FOR UPDATE` 检查 |
| **G4** | 级联移除 vs D5 `UNKNOWN` 核账 & 幽灵审批 | 删容器抹掉 `ws-daemon` 24h `QueryStep` 索引导致 `UnknownReconciler` 全败；v3.4 `CANCEL` 漏取消 `interactions(PENDING)`（永不过期变幽灵） | 2 阶段状态机 `ACTIVE → REMOVING → (QUARANTINED_UNKNOWN) → ARCHIVING → REMOVED`：先立派生栅栏 + 原子取消子树 `interactions(PENDING)`；存在 D5 `UNKNOWN` 时冻结容器归档直到核账清零再清理并释放 `slug` |
| **G5** | Bot 互发消息引发 PG AB-BA 死锁（`40P01`）与投递断档 | Bot A/B 各自锁自己 `threads` 再互相锁对方 `threads` 触发死锁；向 `WAITING`/`PAUSED` 发 `STEER` 报 409；原始 `user` 角色易伪造人类权威 | `control_inbox` 增 `kind='BOT_MESSAGE'` + `sender_kind`/`sender_id`/`hop_count(<=8)` + `request_id='step:'+caller_step_id`；利用 FK `FOR KEY SHARE`（不与 `FOR NO KEY UPDATE` 冲突）或按 `ORDER BY thread_id ASC` 加锁；按目标态统一路由（`IDLE→开 Turn` / `RUNNING→Steer` / `WAITING|PAUSED→保序排队`） |
| **G6** | 同 Session 内 Bot 防自越权与人类唯一 HITL 边界 | v3.4 仅检 `user_id`；LLM 可能试图自批 `RESPOND`、越权删独立 Bot、或在借用 worktree 篡改父 `.mcp.json` | `RESPOND` / `MCP_TRUST` / `ADMIN_RECONCILE` 严格仅限 `USER`/`ADMIN` 鉴权；持久化独立 Bot 默认仅用户可删；子派生权限严格衰减 `child ⊆ parent`；忽略 `.worktrees/` 内的 `.mcp.json` |
| **G8** | 统一用户 "Needs You" 收件箱缺失 3 类条目 | v3.4 `interactions` 仅按 `thread_id` 索引、缺 `MCP_TRUST` 落盘（当前为瞬态事件）、缺 `UNKNOWN_RECONCILE` 与 `BOT_ESCALATION`；本地 `sharing.Host` 拒绝 >1 个并发提问 | 新增 `user_inbox_items` 表按 `(user_id, priority, created_at)` 与 `(session_id, created_at)` 建索引，统一收敛 `APPROVAL / QUESTION / MCP_TRUST / UNKNOWN_RECONCILE / BOT_ESCALATION` 5 类条目并带完整 Bot/Swarm 溯源链 |
| **G9** | 多 Bot/Swarm 事件聚合与 PG `BIGSERIAL` MVCC 跳号陷阱 | 单 Thread `seq` 无法跨 Bot 排序；粗暴加 `BIGSERIAL` 会因并发提交乱序导致 SSE 永久漏事件；多路复用 token delta 会打爆客户端 | **双平面 SSE**：平面 1 `session_feed(session_id, feed_seq)` 经 `sessions.last_feed_seq` 行锁严格保序（零 MVCC 跳号），只落低频生命周期/看板/收件箱事件；平面 2 保留单 Thread `/v1/threads/{tid}/events` 高带宽 `delta` + `durable` 流 |

### 3.2 4 项 P1 闭环完善项

| 编号 | 缺口名称 | 闭环收口方案 |
| :---: | :--- | :--- |
| **G7** | 结构化进度读接口 | 在 `bots.progress_json` 持久化结构化阶段/活跃工具/Swarm 汇总，提供有界脱敏的 `bot_read_progress`（支持不唤醒容器的冷读），绝不把完整原始对话倒灌进调用方上下文 |
| **G10** | 编排工具恰好一次原子执行 & Codemode 兼容 | 纯改 PG 的编排工具（`bot_spawn` / `bot_message` / `swarm_spawn` / `swarm_cancel`）与 `tool_steps(COMPLETED)` 同事务提交，100% 免疫 D5 `UNKNOWN`；`swarm_wait` / `ask_question` 在 `goja` Codemode 内复用 `ErrParked` 挂起重放 |
| **G11** | CLI 与 `/v1/...` REST/SSE 契约补全 | 补齐列表与控制端点：`GET /v1/sessions`、`/v1/sessions/{sid}/events`、`/v1/sessions/{sid}/bots`、`/v1/bots/{bid}[/progress\|/messages\|/control\|/swarm]`、`DELETE/PATCH /v1/bots/{bid}`、`GET /v1/models`、`GET /v1/skills`、`GET /v1/workspaces/{wid}/mcp/status`、`/v1/workspaces/{wid}/worktrees[/{mid}/merge\|discard]`、`/v1/inbox[/events\|/{id}/resolve]`、`POST /v1/threads/{tid}/compact`；SSE 补 `assistant.thinking.delta`、`turn.usage`、`bot.*`、`swarm.*`、`inbox.*` |
| **G12** | 防失控配额与按 Bot 预算 | 单 Session 限制 `max_active_bots=8`、`max_active_swarm_workers=12`、`max_spawn_depth=2`、`hop_count<=8`；`audit_transcripts` 增 `bot_id` 支撑 AI Gateway 按 Bot 预算熔断 |

---

## 4. 增量 PostgreSQL Schema 草案（`migrations/0002_bots_swarm_inbox.sql`）

保持 `0001_init.sql` 原 17 张表不变，增量扩展如下（摘要结构，实施前按逐节确认细节微调）：
1. **原表增量列**：
   - `sessions`：`+ last_feed_seq BIGINT NOT NULL DEFAULT 0`
   - `threads`：`+ kind TEXT`, `+ lifecycle_status TEXT`, `+ owner_bot_id TEXT`, `+ parent_step_id TEXT`（重建 `idx_threads_ready` 追加 `lifecycle_status = 'ACTIVE'`）
   - `control_inbox`：`+ sender_kind TEXT`, `+ sender_id TEXT`, `+ hop_count INT`
   - `audit_transcripts`：`+ bot_id TEXT`
2. **新增 5 张表**：
   - `18. bots`：Bot 身份、主 `thread_id`、`slug`（活跃唯一索引）、`creator_bot_id` / `root_bot_id` / `spawn_depth`、`lifecycle_status`、`profile_json`、`progress_json`、`budget_micros`。
   - `19. workspace_mounts`：`(workspace_id, thread_id, alias, mount_mode, worktree_rel_path, base_commit, status)`。
   - `20. swarm_jobs` & `swarm_workers`：后台并行作业及各工兵线程、挂载、状态、摘要与 diff 产物引用。
   - `21. user_inbox_items`：统一 "Needs You" 收件箱（含 `dedup_key` 唯一防重索引与 `lineage_json` 溯源链）。
   - `22. session_feed`：`(session_id, feed_seq)` 严格提交保序的低频控制/看板/收件箱事件流。

---

## 5. `ws-daemon` Protobuf 增量草案（`api/proto/handsv1`）

- `HostFrame` 新增：`string worktree_id = 6;`、`bool read_only = 7;`；
- `HostFrame.body` 新增：`WorktreeReq worktree = 19;`（`CREATE` / `DIFF` / `APPLY_PATCH` / `REMOVE`），以及 `FsRequest` 支持原子 `PATCH`（复用 `internal/tools/patch.go`）；
- `CancelRequest` 细化为按 `(thread_id, step_id)` 精准强杀进程组。

---

## 6. 逐节对齐进度追踪

- [x] **第 1 节**：`Session + Bot` 概念与各层改动边界（已对齐，确认纯个人场景）
- [x] **第 2 节**：工作区与 Worktree 隔离及 `ws-daemon` 4 项补丁（已对齐）
- [ ] **第 3 节**：后台 Swarm 工兵 vs 派生持久化 Bot 的区分与异步唤醒机制
- [ ] **第 4 节**：Bot 间发消息、看进度、防死锁/防死循环、以及级联删除与 D5 `UNKNOWN` 兼容
- [ ] **第 5 节**：用户统一 "Needs You" 收件箱、双平面 SSE 与 `lyonex` CLI 最终操作流
