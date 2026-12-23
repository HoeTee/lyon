# 01 · 领域模型、生命周期与多 Bot 闭环不变式

> 归属模块：`runtime/internal/core/`、`runtime/internal/pluginbus/` · 依赖总纲：[00-overview.md](./00-overview.md)

---

## 1. 五级执行内核 + 多租户隔离 + 平级 Bot 与后台 Swarm

```text
  User (user_id · PG17 FORCE RLS 唯一强隔离边界 · users / auth_identities / user_tokens)
   ├── Account Resources (账号级资产：★ Lyon Bruv 主总管 + 平级持久 Bot · 共享云电脑 · 全局记忆 · 能力包 · 定时 Routine)
   └── Session (工作台会话 · agy 风格干净新建 / 软删归档 · 持有 session_feed 序号)
        ├── Workspace (逻辑工作区 > 执行沙箱；同时可关联 LOCAL 与账号级共享 CLOUD)
        ├── Bot [1..N] (平级持久化角色：1 个 is_primary=true 总管 ★ Lyon Bruv + 专职 Bot，无子 Bot 套娃)
        │    └── Thread (分布式 Lease + Fencing Epoch · Checkpoint 时间线 · 支持按目录挂载 Project Thread)
        │         ├── Turn (1 次用户/Bot 逻辑任务 · options_json 单次模型覆写 · 连崩/无进展熔断)
        │         │    ├── Run (单次 Brain 进程执行段 · RunnerSupervisor 托管)
        │         │    │    └── Step (1 次 LLM / 工具 / Codemode / plugin_invoke 步 · Effect Sandwich & UNKNOWN)
        │         └── SwarmWorker [0..N] (该 Bot 背后的短命后台工兵进程 · 借用 worktree 占 0 容器配额)
        └── UserInboxItems ("Needs You" 统一收件箱 · Keyset 分页 · 仅 HUMAN_ORIGIN 可审批/解锁)
```

### 1.1 多租户 `user_id` 强隔离模型（PG17 `FORCE RLS`）
* **账号身份（`0006`）**：所有登录方式（账号密码、GitHub Device Flow、Google OAuth2、企业 OIDC）统一映射为 `users(user_id, username, role, status)` 与 `auth_identities`，并签发可吊销设备令牌 `user_tokens`（前缀 `lyon_u_*`，数据库仅存哈希；同时兼容 Bearer 与 `HttpOnly` Cookie）。
* **数据库强制兜底**：业务请求在 `app_user` 角色事务内注入 `SET LOCAL app.current_user_id = $uid`，所有用户表统一开启 **`ENABLE ROW LEVEL SECURITY` + `FORCE ROW LEVEL SECURITY`**；跨租户共享表（`llm_providers`、`llm_models`、`user_packages`、`mcp_servers`、`mcp_tool_cache`）采用**读写分离 RLS 策略**（`SELECT` 允许读取 `GLOBAL` 或本人 `USER` 记录，写操作严格锁定本人 `USER` 记录）；后台脑层调度与核账使用独立的 `brain_worker`（`BYPASSRLS`）角色。

### 1.2 五级执行内核职责边界

| 层级 | 定义与职责 | 关键持久化归属（PG17） |
| :--- | :--- | :--- |
| **`Session`** | 工作台会话容器，聚合一次目标下的默认 `LOCAL` / 共享 `CLOUD` 执行面视图，支持软删归档 | `sessions`（`status`: `OPEN` / `CLOSED` / `DELETED`，持有 `last_feed_seq`） |
| **`Thread`** | 独立对话线，每个持久化 Bot 持有默认主线 `main_thread_id` 并可按目录挂载独立 `Project Thread`，每个后台 Swarm 工兵独占短命 `Thread` | `threads`（`Lease + Fencing Epoch`、`blocked_unknown`、`lifecycle_status`、`workspace_binding_key`） |
| **`Turn`** | 1 次完整用户或跨 Bot 逻辑任务，支持显式 `target_workspace_id`、`execution_hint` 与单次 `options_json` 覆写 | `turns`（状态机、`revision`、`serial`、`failures`、`retry_at`、`options_json`） |
| **`Run`** | 推进该 `Turn` 的单次 Brain 进程执行段（宕机接管或审批恢复产生新 `Run`） | `runs`（跨机接力审计、`activeRuns` 取消句柄单位） |
| **`Step`** | 单次 LLM 推理、工作区工具、Codemode 父/子步或 `plugin_invoke` 步 | `tool_steps`（`step_id` 全局幂等、Effect Sandwich、`UNKNOWN`、Codemode Journal） |

### 1.3 `agy` 风格 Session 生命周期与单 Turn 覆写
为消除多目录隐式串会话与历史污染，`Lyon` / `lyonbruv` 统一采用 **`agy` 风格显式会话生命周期**：
1. **干净新建（Clean New Session）**：裸执行 `lyonbruv` 或调用 `/new` 始终调用 `POST /v1/sessions` 创建全新 `Session`，**不再隐式劫持或混入旧 Project Thread 历史**；交互会话与显式 `-c`/`--session` 会更新本地锚点，孤立 `-p`/`review` 执行不污染锚点。
2. **显式续接与选择**：仅当用户显式传 `-c`/`--continue`（续接当前目录上次会话，若云端已失效则自动回退新建）或 `-r`/`--resume [sid]`（交互选择历史会话或直连指定 `sid`）时恢复旧会话。
3. **安全软删除（`DELETE /v1/sessions/{sid}`）**：仅允许 `HUMAN_ORIGIN` 调用（`204 No Content`），在 PG 将 `sessions.status` 置为 `'DELETED'`（`ListSessions` 与 `GetSession` 统一过滤 `status <> 'DELETED'`），同时向账号级 `user_feed` 追加 `session.deleted` 事件并触发 `WakePubSub` 通知所有在线终端与 Web 标签页同步移除。
4. **单 Turn 模型覆写（`turns.options_json`，`0008`）**：提交 `POST /v1/threads/{tid}/turns` 时可传入协商字段 `options: {"model": "...", "reasoning_effort": "low|medium|high"}` 并落盘至 `turns.options_json`。Brain 构建请求时严格遵循优先级：**`turn.OptionsJSON["model"]` > `bot.ProfileJSON.Model` > 账号默认模型**，且显式单 Turn 覆写不受非主 Bot 幻觉模型回退逻辑覆盖。

### 1.4 平级持久化 Bot（`★ Lyon Bruv` 总管 + 专职 Bot）vs 后台 Swarm 工兵

* **平级持久化 Bot（账号级 `user_id` 全局常驻）**：
  * 每个账号常驻 1 个 `is_primary = true` 总管（在 CLI/Web 中统一展示为 **`★ Lyon Bruv`**）+ 最多共 `8` 个活跃专职 Bot（如 `backend`、`qa`、`reviewer`）；通过唯一部分索引 `idx_bots_user_primary` 保证单用户活跃主总管唯一。
  * 每个 Bot 持有 `main_thread_id`，且在不同本机目录接入时可按 `threads.workspace_binding_key` 挂载独立 **Project Thread**（多目录并行零 Lease 互卡、上下文零混杂、SSE 零串屏）；支持 `bots.hidden` 软隐藏/恢复（保留历史且不中断定时 Routine）。
  * **彼此平级，无父子血缘继承**；处于 Primary 状态的 Bot 禁止直接删除（返回 `409`），须先 `PUT /v1/me/primary-bot` 转移主总管身份后才可删除原主。
  * **3 档人类确认边界**：
    1. 任何模式（含 `--yolo` / `/permissions on`）必经 `HUMAN_ORIGIN` 确认：永久删除 Bot、首次 `.mcp.json` 信任（`MCP_TRUST`）、提案确认（`BOT_CREATE_PROPOSAL` / `ROUTINE_CREATE_PROPOSAL` / `SKILL_CREATE_PROPOSAL`）、用户提问（`QUESTION`）与管理员 `UNKNOWN` 核账（毁灭性命令永远 `DENY`）；
    2. 普通模式弹窗、线程级 `/permissions on`（或 `--yolo`/`--auto-approve`）自动放行：仅限非毁灭性 `APPROVAL`（如非白名单本机 `exec`）；
    3. 已批准 `ALWAYS_ALLOW_IN_SESSION` 按 `(user_id, session_id, bot_id, workspace_id, tool_name)` 维度持久化生效（单 SQL 查询），临时 Swarm 派发与记忆读写零弹窗直通。
* **短命后台 Swarm 工兵（某 Bot 背后的临时并行工作进程）**：
  * 归属拉起它的 Bot 与特定 `swarm_job` / `Turn`，无独立侧边栏身份；拉起它的 Bot 可通过 `swarm_cancel` 随时强杀，所属 Bot 销毁时级联清理全部工兵。
  * 在 `.worktrees/<id>` 改完代码绝不自动覆盖主目录，仅产出 `diff_artifact_id`（及长报告 `report_artifact_id` / `shared_path`），等待审阅或人类显式 `/swarm merge` 合并；非 Git 目录严格 Fail-Closed 降级只读 `BORROWED_RO`。

---

## 2. `Turn` 集中状态机契约（`runtime/internal/core/statemachine.go`）

所有状态跳转收口到纯函数 `Transition(state, cmd) -> (nextState, effects, err)` 并附 100% 分支单测：

```go
type TurnStatus string

const (
    TurnQueued    TurnStatus = "QUEUED"    // 已入队，等待同 Thread 前序 Turn 结清
    TurnRunning   TurnStatus = "RUNNING"   // Brain 持有有效 Lease 正在推进
    TurnWaiting   TurnStatus = "WAITING"   // 等待外部工具 / HITL / swarm_wait / 退避 retry_at / UNKNOWN / LOCAL 重连
    TurnPaused    TurnStatus = "PAUSED"    // 用户显式暂停（不参与自动调度）
    TurnSucceeded TurnStatus = "SUCCEEDED" // 终态：成功
    TurnFailed    TurnStatus = "FAILED"    // 终态：不可重试失败、连崩达 max_retries 或触发 stalled 熔断
    TurnCancelled TurnStatus = "CANCELLED" // 终态：已确认取消
)
```

| 当前状态 | 允许目标状态 | 触发条件与硬性前置校验 |
| :--- | :--- | :--- |
| `QUEUED` | `RUNNING` | 队首认领且同 `Thread` 无 `blocked_unknown = true` |
| `QUEUED` | `CANCELLED` | 同事务取消，直接消费并关闭 |
| `RUNNING` | `WAITING` | 挂起工具 / `interactions(PENDING)` / `swarm_wait` / 退避 `retry_at` / 出现 `UNKNOWN` |
| `RUNNING` | `PAUSED` | 在安全步骤边界响应 `PAUSE` |
| `RUNNING` | `SUCCEEDED` | **必须先消费或结清所有已受理 `STEER` 指令** |
| `RUNNING` | `FAILED` / `CANCELLED` | 不可重试错误、连崩 3 次、触发 `stalled` 守卫、或响应 `CANCEL` |
| `WAITING` | `RUNNING` | 全部等待条件满足且**不存在任何未结清 `UNKNOWN` 步骤** |
| `WAITING` | `PAUSED` / `CANCELLED` | 取消时若存在 `UNKNOWN` 仍须保留核账锁定直至解锁 |
| `PAUSED` | `RUNNING` / `WAITING` | **仅当 `RESUME` 的 `expected_revision` 等于当前 `turns.revision`** |
| `PAUSED` | `CANCELLED` | 原子取消并清理挂起 `interactions(PENDING)` |
| 任意终态 | — | 除幂等重试与 `CANCEL` 外，一切控制指令一律返回 `409 CONFLICT` |

### 2.1 `BOT_MESSAGE` 跨 Bot 投递按目标态统一路由
向目标 Bot 投递 `control_inbox(kind='BOT_MESSAGE')` 时按目标 `Thread` 当前状态统一路由：
* 目标 `IDLE` → 同事务建新 `Turn(QUEUED)` 并写 `threads.next_ready_at = now()` 原子唤醒；
* 目标 `RUNNING` → 作为 `STEER` 语义在安全边界插入当前 Turn；
* 目标 `WAITING` / `PAUSED` → 落 `control_inbox(PENDING)` 保序排队，待恢复后按序消费。

---

## 3. 两阶段 5 态安全销毁状态机（兼容 D5 `UNKNOWN` + 消灭幽灵审批）

```text
  ACTIVE ──(用户删除 Bot / 级联清理工兵)──> REMOVING
                                              │  1. 立派生栅栏：lifecycle_status='REMOVING'，
                                              │     idx_threads_ready 立即排除，拒新入站与迟到工兵
                                              │  2. 原子取消该 Bot 及全部工兵的 interactions(PENDING)
                                              │     与 user_inbox_items(OPEN)（消灭幽灵审批）
                                              │  3. 发 Cancel 强杀在途 PGID 并向等待方写 NACK
                                              ▼
                                 ┌────────────┴────────────┐
                      (存在未核账 UNKNOWN)             (无 UNKNOWN)
                                 ▼                         ▼
                        QUARANTINED_UNKNOWN            ARCHIVING
                        (冻结关联容器/worktree与        (释放 workspace_mounts 挂载;
                         QueryStep 24h 索引;            云独占容器触发最终对象存储快照;
                         在收件箱保留核账条目           清理短期令牌与本地临时状态)
                         直至核账或 reconcile 清零)        │
                                 │                         ▼
                          (核账清零后)                  REMOVED
                                 └───────────────────> (墓碑归档，释放 slug 供新 Bot 复用)
```

---

## 4. `pluginbus` 能力生命周期（热插拔与多副本一致）

`runtime/internal/pluginbus/` 将能力包（`/v1/market/*`）、持久化 MCP（`0005`/`0007`/`0009`）与动态进程外插件收敛为统一生命周期：

```text
  [ 注册 / 安装 ]
   ├─ 持久化能力：POST /v1/market/install|upload 或 /v1/mcp/servers
   │     → 落 PG17 FORCE RLS (user_packages / skills / mcp_servers / mcp_tool_cache 含 output_schema_json)
   │     → 在线工作区异步同步 workspace_package_sync (PENDING → SYNCING → SYNCED|FAILED)，推 workspace.package.sync
   │     → SyncUserFromRepo() 重建并原子切换 RegistrySnapshot，递增并写 Redis rt:plugin:ver
   └─ 动态插件：POST :8081/internal/v1/registry/register (内网令牌鉴权)
         → 预编译 InputSchema / OutputSchema → 写 Redis 心跳 rt:plugin:hb:{plugin_id} (默认 TTL 30s)
         → 递增 rt:plugin:ver 并原子切换 RegistrySnapshot

  [ 续约与多副本同步 ]
   • 动态插件周期调 POST :8081/internal/v1/registry/heartbeat 刷新 rt:plugin:hb:{id}
   • Control Plane 与 Brain 均启动 PluginRegistry.StartSyncLoop(3s)：
       1. 定期执行 EvictExpired() 逐出心跳超时动态插件；
       2. 轮询 Redis rt:plugin:ver，若落后于远端版本则刷新已加载用户的持久化能力快照。

  [ 单热点调用 ]
   • Brain `plugin_invoke` → Invoker.Invoke(req)（无锁查表 + 租户隔离 + 入出参 Schema 校验 + pre/post/audit Hooks + 单线派发）

  [ 卸载 / 过期回收 ]
   • DELETE /v1/market/packages/{pkg_id}（HUMAN_ORIGIN）级联清理 skills、mcp_servers、对象存储归档及工作区文件，并刷新快照与 rt:plugin:ver；
   • 动态插件心跳到期或主动注销后立即从新快照移除，后续调用返回 TOOL_NOT_FOUND。
```

---

## 5. `RunnerSupervisor`、D5 `UNKNOWN` 核账与实战熔断守卫

### 5.1 `RunnerSupervisor`
1. **本机防炸**：每条 `Run` 协程最外层 `defer recover()` 捕获 `panic` 绝不拖垮整台 Brain Pod。
2. **跨机持久重试与熔断**：非预期崩退出写入 PG `turns.failures + 1`，按 `1s → 4s → 16s` 指数退避设 `retry_at`，满 `max_retries = 3` 标 `FAILED` 止损。
3. **无进展死循环守卫（`stalled` guard）**：连续 2 轮没有任何成功工具调用，或连续 3 轮工具/模型报错摘要完全一致，立即终结为 `FAILED(stalled)` 止损省币。
4. **优雅停机**：收到 `SIGTERM` 后停止领新任务，等待短宽限期到安全边界后主动释放活跃 `Thread` 的 PG Lease（`next_ready_at = now()`），Peer Brain 1 秒内无痛接管。

### 5.2 D5 `UNKNOWN` 自动核账协程（`UnknownReconciler`）
* 后台独立协程每 `2s` 扫描 `idx_tool_steps_unknown`（`status = 'UNKNOWN' AND unknown_probes < 8`），调用 `ExecHost.QueryStep(step_id)`：
  * 确认远端已结束 → 回写 `COMPLETED`/`FAILED`，若该 `Thread` 无剩余 `UNKNOWN` 则解除 `blocked_unknown = false` 恢复调度（若 `Thread` 处于 `QUARANTINED_UNKNOWN` 则推进到 `ARCHIVING` → `REMOVED`）；
  * 确认仍在 `keptPty` 运行 → 按 `output_offset` 接回日志流继续等待；
  * 连续 8 次仍无法确认 → 停止自动探测，在 `user_inbox_items` 写入 `kind = 'UNKNOWN_RECONCILE'` 触发告警，等待管理员调 `POST /admin/threads/{tid}/steps/{step_id}/reconcile` 提交证据解锁（通用 `/v1/inbox/{id}/resolve` 明确拒收 `UNKNOWN_RECONCILE`）。

---

## 6. 平级 Bot 与后台 Swarm 协同 5 条闭环不变式 + `I1–I10` 断言套

### 6.1 运行时 5 条硬不变式
1. **协议帧与对话帧分离（消灭“空致谢风暴”）**：`ACK`、`NACK`、`STATE_EVENT`、`REPLY_SKIP` 在 Runtime 层消化，绝不触发 LLM 礼貌回复；同批工兵完成在 **250–500ms**（默认 300ms）窗口内合并为单次唤醒。
2. **入队与唤醒原子化（消灭 Lost Wakeup）**：向 `IDLE` Bot 投递消息或工兵终态通知所属 Bot，必须在同一 PG 事务内用确定性 `request_id` 写入 `control_inbox` 并更新 `threads.next_ready_at`。
3. **防伪造来源信封 + 人类唯一审批权**：
   * 所有跨 Bot `BOT_MESSAGE`、工兵汇报与外部输入由脑层统一拼装权威来源头：`[From <who> · <what> · HUMAN_ORIGIN | INFORMATION_ONLY]`，并转义输入中的仿写方括号标签，防 Prompt Injection 冒充人类；
   * `APPROVAL` / `MCP_TRUST` / `UNKNOWN_RECONCILE` / 建 Bot·Routine·Skill 提案仅允许 `HUMAN_ORIGIN` 批复；后台 Swarm 工兵命中 `Ask` 走 **Fail-Closed** 返回 `POLICY_REQUIRES_USER_APPROVAL` 交由所属 Bot 处理。
4. **防死锁与防失控硬配额**：跨 `threads` 事务严格按 `ORDER BY thread_id ASC` 加锁防 PG `40P01` AB-BA 死锁；硬限单 Session `max_active_bots = 8`、`max_active_swarm_workers = 12`、`hop_count <= 8`、禁止 `@everyone` 广播、工兵预算受限于所属 Bot 剩余预算。
5. **两阶段 5 态安全销毁**：见 §3。

### 6.2 全场景硬不变量测试套（`runtime/internal/core/invariants_test.go`）
CI 使用确定性假 LLM 与假 `ExecHost` 对每项并发场景强制断言以下 10 条不变量全绿：
* **I1**：不存在无主悬挂的非终态 Turn/SwarmWorker（每个非终态必有有效 Lease、排队位、挂起审批或等待父任务）。
* **I2**：每个已终结且要求回报的工兵/委派恰好生成 1 次汇报、至多触发 1 次有效唤醒。
* **I3**：同一个 `step_id` / `request_id` 绝不被重复投递或二次执行非幂等写副作用。
* **I4**：强杀 Brain / 重启后，带有已执行外部写的 `PENDING` 步骤绝不重跑，必进 `UNKNOWN` 核账流。
* **I5**：超时、取消或拒绝的审批项绝不可伪装成 `APPROVED` 继续执行。
* **I6**：任何 Bot/Swarm 令牌调用人类专属端点（批复、删持久 Bot、删 Session、reconcile）100% 返回 `403`。
* **I7**：`session_feed.feed_seq` 与 `user_feed.feed_seq` 在高并发写入下严格连续单调递增，零跳号。
* **I8**：`QUARANTINED_UNKNOWN` 状态下关联云容器与 `QueryStep` 索引保持冻结不被清理。
* **I9**：连续 2 轮无成功工具调用或 3 次同报错必触发 `FAILED(stalled)`，绝不无限烧币。
* **I10**：来源信封转义覆盖所有跨 Bot 消息，模型输出中的伪造 `[From ...]` 全部被无害化。
