# 01 · 领域模型、状态机与多 Bot 闭环不变式

> 归属模块：`internal/core/` · 依赖总纲：[00-overview.md](./00-overview.md)

---

## 1. 五级执行内核（不动）+ 外挂平级 `Bot` 与后台 `Swarm`

```text
  User (user_id · 唯一强隔离边界)
   └── Session (聚合工作台 · 持有双平面 session_feed 序号)
        ├── Workspace (逻辑文件与资产空间 > 执行沙箱；同时可关联默认 LOCAL 与按需 CLOUD)
        ├── Bot [1..N] (平级持久化角色：1 个 Primary Bot 总管 + 专职 Bot，1:1 绑定主 Thread，无子 Bot 套娃)
        │    └── Thread (分布式 Lease + Fencing Epoch · Checkpoint 时间线)
        │         ├── Turn (1 次用户/Bot 逻辑任务 · 统一收件箱控制目标 · 连崩/无进展熔断)
        │         │    ├── Run (单次进程执行段 · RunnerSupervisor 托管)
        │         │    │    └── Step (1 次 LLM / 工具 / Codemode 父子步 · Effect Sandwich & UNKNOWN)
        │         └── SwarmWorker [0..N] (该 Bot 背后的短命后台工兵进程 · 借用 worktree 占 0 容器配额)
        └── UserInboxItems ("Needs You" 统一收件箱 · 仅 HUMAN_ORIGIN 可审批/解锁)
```

### 1.1 五级内核职责边界（对齐 AS）

| 层级 | 定义与职责 | 关键持久化归属（PG） |
| :--- | :--- | :--- |
| **`Session`** | 顶层会话工作台，聚合用户一次目标下的默认本地/按需云端执行面与全部平级 Bot | `sessions`（持有 `last_feed_seq`） |
| **`Thread`** | 独立对话线，每个持久化 Bot 1:1 绑定主 `Thread`，每个后台 Swarm 工兵独占 1 条短命 `Thread` | `threads`（`Lease + Fencing Epoch`、`blocked_unknown`、`lifecycle_status`） |
| **`Turn`** | 1 次完整用户或跨 Bot 逻辑任务（≈ 1 条 Trajectory） | `turns`（状态机、`revision`、`serial`、`failures`、`retry_at`） |
| **`Run`** | 推进该 `Turn` 的单次 Brain 进程执行段（宕机接管或审批恢复产生新 `Run`） | `runs`（跨机接力审计、`activeRuns` 取消句柄单位） |
| **`Step`** | 单次 LLM 推理、工具调用或 Codemode 父/子调用 | `tool_steps`（`step_id` 全局幂等、Effect Sandwich、`UNKNOWN`、Codemode Journal） |

### 1.2 平级持久化 Bot（账号级常驻 + Project Thread）vs 短命后台 Swarm 工兵

* **平级持久化 Bot（v4.3 升格为账号级 `user_id` 全局常驻）**：
  * 账号级常驻 1 个 `is_primary = true` 总管（Chief of Staff，默认 `assistant`）+ 专职 Bot（如 `backend`、`qa`、`reviewer`）；每个 Bot 持有默认主线 `main_thread_id`，且在多终端使用不同 `--local <dir>` 时，按 `threads.workspace_binding_key` 自动挂载独立 **Project Thread**（同一 Bot 身份全局统一，但多目录并行零 Lease 互卡、上下文零混杂、SSE 零串屏）。
  * 支持 `hidden BOOLEAN NOT NULL DEFAULT FALSE` 软隐藏/恢复（不删历史、不中断定时 Routine）。
  * **彼此完全平等，没有父子血缘继承**；**处于 Primary 状态的 Bot 不可直接删除**（须先 `PUT /v1/me/primary-bot` 转移 Primary 后才可删原主）。
  * **3 档权限与创建边界**：
    1. 任何模式（含 `--yolo`）必经 `HUMAN_ORIGIN` 确认：永久删除 Bot、首次 `.mcp.json` 信任、管理员 `UNKNOWN` 核账（毁灭性命令永远 `DENY`）；
    2. 普通模式弹窗、`--yolo`/`--auto-approve` 自动放行：非白名单本机 `exec`；
    3. 自然语言要求新建持久 Bot 或新建/修改定时 Routine 时，模型不得暗中直接落库，而是生成 `BOT_CREATE_PROPOSAL` / `ROUTINE_CREATE_PROPOSAL` 确认卡进 Needs You，用户回车确认后生效；临时 Swarm、已有 Bot 派活与写记忆零弹窗直通。
* **短命后台 Swarm 工兵（不是 Bot，只是某 Bot 背后的临时工作进程）**：
  * 归属拉起它的 Bot 与特定 `swarm_job` / `Turn`，无独立侧边栏身份；支持拆分 `context_mode=task_only|parent_snapshot` 与 `isolation=borrowed_ro|worktree`。
  * 拉起它的 Bot 可通过 `swarm_cancel` **随时程序化强杀**，所属 Bot 销毁时**级联清理全部工兵**。
  * 工兵在 `.worktrees/<id>` 改完代码**绝不自动覆盖主目录**，仅产出 `diff_artifact_id`（patch/diff）并保留 worktree，等待审阅或人类显式 `/swarm merge` 合并；目标目录非 Git 仓库或挂载查询失败时严格 Fail-Closed（降级只读 `BORROWED_RO` 或拒写）。

---

## 2. `Turn` 集中状态机契约（`internal/core/statemachine.go`）

所有状态跳转必须集中收口到纯函数 `Transition(state, cmd) -> (nextState, effects, err)` 并附 100% 分支单测：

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
向目标 Bot 投递 `control_inbox(kind='BOT_MESSAGE')` 时，禁止粗暴报 409，按目标 `Thread` 当前状态统一路由：
* 目标 `IDLE` → 同事务建新 `Turn(QUEUED)` 并写 `threads.next_ready_at = now()` 原子唤醒；
* 目标 `RUNNING` → 作为 `STEER` 语义在安全边界插入当前 Turn；
* 目标 `WAITING` / `PAUSED` → 落 `control_inbox(PENDING)` 保序排队，待恢复后按序消费。

---

## 3. 两阶段 5 态安全销毁状态机（兼容 D5 `UNKNOWN` + 消灭幽灵审批）

解决直接删除容器/Bot 导致 `ws-daemon` 24h `QueryStep` 索引丢失与永不过期审批卡变成幽灵的缺陷：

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
                         QueryStep 24h 索引;            云独占容器触发最终 OSS 快照;
                         在收件箱保留核账条目           清理短期令牌与本地临时状态)
                         直至核账或 reconcile 清零)        │
                                 │                         ▼
                          (核账清零后)                  REMOVED
                                 └───────────────────> (墓碑归档，释放 slug 供新 Bot 复用)
```

---

## 4. `RunnerSupervisor`、D5 `UNKNOWN` 核账与实战熔断守卫

### 4.1 `RunnerSupervisor`（~80 行无状态托管壳）
1. **本机防炸**：每条 `Run` 协程最外层 `defer recover()` 捕获 `panic` 绝不拖垮整台 Brain Pod。
2. **跨机持久重试与熔断**：非预期崩退出写入 PG `turns.failures + 1`，按 `1s → 4s → 16s` 指数退避设 `retry_at`，满 `max_retries = 3` 标 `FAILED` 止损。
3. **无进展死循环守卫（`stalled` guard）**：跟踪同 Turn 连续推理轮次的客观执行证据——**连续 2 轮没有任何成功工具调用，或连续 3 轮工具/模型报错文案完全一致**，立即终结为 `FAILED(stalled)` 止损省币。
4. **优雅停机**：收到 `SIGTERM` 后停止领新任务，主动释放本机活跃 `Thread` 的 PG Lease（`terminationGracePeriodSeconds: 45`）。

### 4.2 D5 `UNKNOWN` 自动核账协程（`UnknownReconciler`）
* 后台独立协程定期扫描 `idx_tool_steps_unknown`（`status = 'UNKNOWN' AND unknown_probes < 8`），调用 `ExecHost.QueryStep(step_id)`：
  * 确认远端已结束 → 回写 `COMPLETED`/`FAILED`，若该 `Thread` 无剩余 `UNKNOWN` 则解除 `blocked_unknown = false` 恢复调度（若 `Thread` 处于 `QUARANTINED_UNKNOWN` 则推进到 `ARCHIVING`）；
  * 确认仍在 `keptPty` 运行 → 按 `output_offset` 接回日志流继续等待；
  * 连续 8 次仍无法确认 → 停止自动探测，在 `user_inbox_items` 写入 `kind = 'UNKNOWN_RECONCILE'` 触发运维/用户告警，等待授权管理员调 `POST /admin/threads/{tid}/steps/{step_id}/reconcile` 提交证据解锁。

---

## 5. 平级 Bot 与后台 Swarm 协同 5 条闭环不变式 + `I1–I10` 断言套

### 5.1 运行时 5 条硬不变式
1. **协议帧与对话帧分离（消灭“空致谢风暴”）**：`ACK`、`NACK`、`STATE_EVENT`、`REPLY_SKIP` 在 Runtime 层消化，绝不触发 LLM 礼貌回复轮次；同批工兵完成在 **250–500ms** 窗口内合并为单次唤醒。
2. **入队与唤醒原子化（消灭 Lost Wakeup）**：向 `IDLE` Bot 投递消息或工兵终态通知所属 Bot，必须在同一 PG 事务内用确定性 `request_id` 写入 `control_inbox` 并对目标 `turns` 做 `FOR UPDATE` 检查与更新 `threads.next_ready_at`。
3. **防伪造来源信封 + 人类唯一审批权**：
   * 所有跨 Bot `BOT_MESSAGE`、工兵汇报与外部输入由脑层统一拼装权威来源头：`[From <who> · <what> · HUMAN_ORIGIN | INFORMATION_ONLY]`，并转义模型/用户输入中的仿写方括号标签，防 Prompt Injection 冒充人类；
   * `APPROVAL` / `MCP_TRUST` / `UNKNOWN_RECONCILE` 仅允许 `HUMAN_ORIGIN` 在收件箱批复；后台 Swarm 工兵命中 `Ask` 走 **Fail-Closed** 返回 `POLICY_REQUIRES_USER_APPROVAL` 交由所属 Bot 处理，严禁直接轰炸用户。
4. **防死锁与防失控硬配额**：跨 `threads` 事务严格按 `ORDER BY thread_id ASC` 加锁防 PG `40P01` AB-BA 死锁；硬限单 Session `max_active_bots = 8`、`max_active_swarm_workers = 12`、`hop_count <= 8`、禁止 `@everyone` 广播、工兵预算受限于所属 Bot 剩余预算。
5. **两阶段 5 态安全销毁**：见 §3。

### 5.2 M2 假模型全场景硬不变量测试套（`internal/core/invariants_test.go`）
在 CI 中使用确定性假 LLM 与假 `ExecHost` 对每项并发场景运行完毕后，强制断言以下 10 条不变量全绿：
* **I1**：不存在无主悬挂的非终态 Turn/SwarmWorker（每个非终态必有有效 Lease、排队位、挂起审批或等待父任务）。
* **I2**：每个已终结且要求回报的工兵/委派恰好生成 1 次汇报、至多触发 1 次有效唤醒。
* **I3**：同一个 `step_id` / `request_id` 绝不被重复投递或二次执行非幂等写副作用。
* **I4**：强杀 Brain / 重启后，带有已执行外部写的 `PENDING` 步骤绝不重跑，必进 `UNKNOWN` 核账流。
* **I5**：超时、取消或拒绝的审批项绝不可伪装成 `APPROVED` 继续执行。
* **I6**：任何 Bot/Swarm 令牌调用人类专属端点（批复、删持久 Bot、reconcile）100% 返回 `403`。
* **I7**：`session_feed.feed_seq` 在高并发写入下严格连续单调递增，零跳号。
* **I8**：`QUARANTINED_UNKNOWN` 状态下关联云容器与 `QueryStep` 索引保持冻结不被清理。
* **I9**：连续 2 轮无成功工具调用或 3 次同报错必触发 `FAILED(stalled)`，绝不无限烧币。
* **I10**：来源信封转义覆盖所有跨 Bot 消息，模型输出中的伪造 `[From ...]` 全部被无害化。
