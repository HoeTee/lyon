# 04 · 脑层运行时工程设计（`lyon-core --role=brain`）

> 归属模块：`runtime/internal/core/`、`runtime/internal/middleware/`、`runtime/internal/pluginbus/` · 依赖总纲：[00-overview.md](./00-overview.md) · 状态机契约：[01-domain-lifecycle.md](./01-domain-lifecycle.md)

---

## 1. Brain 进程定位与 7 类后台协程拓扑

**定位**：`lyon-core --role=brain` 是 **100% 无状态、零 LLM/搜索/远程 MCP 密钥、可随时 `kill -9`** 的纯推理编排服务（`radar-k3d` 默认 `replicas: 3`）。它只通过 **内网 `:8081` AI Gateway / MCP Session Pool** 调模型、搜索与远程 MCP，通过 **`:9091 TunnelRelay`** 驱动手层 `ws-daemon`，权威状态落 PG17，实时广播与唤醒走 Redis。

`Brain.Start(parentCtx)` 启动并协同以下常驻/按需协程：

```text
  [ lyon-core --role=brain (单 Pod 内部运行拓扑) ]
  +------------------------------------------------------------------------------------+
  | 1. RedisCtrlSubscriber         : 订阅 rt:brain:ctrl:{node_id} (毫秒门铃 / 精准取消) |
  | 2. ReadyPoller                 : 每 250ms 扫 PG idx_threads_ready (SKIP LOCKED 抢租)|
  | 3. SwarmBatchCoalescer         : 300ms (250–500ms) 窗口合并同批工兵完成唤醒        |
  | 4. UnknownReconciler           : 每 2s 扫 idx_tool_steps_unknown，QueryStep×8 核账 |
  | 5. RoutineLoop                 : 租约扫描到期定时 routines，按 (routine_id, ts) 去重|
  | 6. WebhookLoop                 : 消费 notification_outbox 异步推送离线 Webhook     |
  | 7. PluginRegistry.StartSyncLoop: 每 3s 逐出过期动态插件心跳并轮询 rt:plugin:ver 刷新|
  | ---------------------------------------------------------------------------------- |
  | • ActiveRunRegistry            : L1 内存取消表 map[threadID]*ActiveRun             |
  | • Per-Thread Run 协程          : RunnerSupervisor + 5s/20s Lease 看门狗 + AgentLoop|
  |      └─ 按需拉起短命子进程 --role=codemode-worker (goja · 单 Pod 信号量 <= 4)      |
  +------------------------------------------------------------------------------------+
```

---

## 2. 双源调度循环、Lease 看门狗与优雅停机

### 2.1 双源领任务（Redis 毫秒加速 + PG 扫库绝对兜底）
所有 Brain 副本对等竞争，无单点调度器：
1. **快速通道（~2ms）**：`RedisCtrlSubscriber` 收到 `WAKE_UP`/`APPROVAL_RESOLVED`/`RECONCILED`/`RESUME`/`PAUSE` 后向缓冲通道 `pollTriggerCh` 发送非阻塞脉冲；
2. **兜底通道（250ms）**：`ReadyPoller` 每 `250ms` 扫描 PG 并回收过期租约（`lease_expires_at < now()`）的孤儿 `Thread`；
3. **PG 原子抢占 SQL（`brain_worker` 角色）**：
```sql
WITH picked AS (
  SELECT thread_id
    FROM threads
   WHERE lifecycle_status = 'ACTIVE'
     AND blocked_unknown = FALSE
     AND (
       (lease_owner IS NULL AND next_ready_at <= now())
       OR (lease_expires_at IS NOT NULL AND lease_expires_at < now())
     )
   ORDER BY COALESCE(next_ready_at, lease_expires_at) ASC
   LIMIT $2
   FOR UPDATE SKIP LOCKED
)
UPDATE threads t
   SET lease_owner      = $1,
       lease_epoch      = t.lease_epoch + 1,
       lease_expires_at = now() + interval '20 seconds'
  FROM picked
 WHERE t.thread_id = picked.thread_id
RETURNING t.thread_id, t.user_id, t.session_id, t.lease_epoch;
```
4. **刷路由便签**：抢占成功后异步写 Redis `SET rt:thread:owner:{tid} {node_id} EX 30`（供控制面定向发 `CANCEL` / `WAKE_UP`）。

### 2.2 5s / 20s Lease 续租看门狗（防脑裂写脏）
每条活跃 `Run` 伴生 1 个轻量看门狗协程：
* **续租节奏**：租约 TTL `20s`，每 `5s` 执行 `VerifyAndExtendLease(threadID, nodeID, leaseEpoch)` 并续期 `rt:thread:owner:{tid}`；
* **丢租即杀**：一旦续租返回 `ErrFenced`（`RowsAffected == 0`），立即调用 `run.Cancel()` 掐断本机 LLM 流与工具等待，后续未提交写入一律丢弃。

### 2.3 `SIGTERM` 优雅停机（`Brain.Shutdown`）
1. 置 `draining = true` 并关闭 `stopAcquireCh`，停止领新租约；
2. 最多等待 `ShutdownGrace`（默认 `15s`）让活跃 Run 冲刺到安全边界完成短事务；
3. 取消剩余活跃 Run 并立即释放 PG 租约（`ReleaseLease(..., next_ready_at = now())`），集群内其他 Brain Pod 1 秒内无痛接管。

---

## 3. `activeRuns` 秒级取消表与 `serial` 防旧回调串台

```go
type ActiveRun struct {
    ThreadID   string
    TurnID     string
    RunID      string
    LeaseEpoch int64
    Serial     int64              // 与 PG turns.serial 对齐，每次取消/重试单调 +1
    Cancel     context.CancelFunc // 毫秒级掐断 LLM 流与工具调用
    InFlight   sync.Map           // step_id -> workspace_id，同步下发 Priority-0 Cancel 帧
}
```

1. 控制面先将 `CANCEL` 写入 PG `control_inbox` 并 `COMMIT`，再按 `rt:thread:owner:{tid}` 定向推送 `CANCEL` 到 `rt:brain:ctrl:{ownerNode}`；
2. `handleCtrlEnvelope` 调用 `ActiveRuns.CancelThread` 掐断 LLM SSE 流并向 `InFlight` 工作区下发 Priority-0 `CancelRequest`，在 PG 事务中推进 `turns.serial + 1`、置终态 `CANCELLED` 并原子取消挂起 `interactions(PENDING)` 与 `user_inbox_items(OPEN)`；若为 `SWARM_WORKER` 则同步结算 `finalizeSwarmWorker`；
3. **防旧回调串台**：所有异步回调、流式分片与状态回写前均校验 `Serial` 与 `LeaseEpoch`，不匹配直接静默丢弃。

---

## 4. 单 Turn Agent Loop 与两条洋葱中间件链

```go
// 跑在 RunnerSupervisor 的 defer recover() 保护壳内（默认 MaxStepsPerTurn = 40）
func (b *Brain) runTurn(ctx context.Context, leased LeasedThread) error {
    // 阶段 0：消费收件箱协议帧（ACK/NACK/STATE_EVENT 零 LLM 消化）& 认领队首 Turn
    // 阶段 1：安全边界检查 CANCEL / PAUSE / STEER
    // 阶段 2：从 PG 重建上下文（5段不可变提示 + 24核心工具 + <runtime_context> + Checkpoint/Events + 85% 自动压缩）
    // 阶段 3：过【模型洋葱链】流式调用 :8081 AI Gateway：
    //         - delta 实时 XADD 进 Redis rt:delta:{tid} 并 publishWake(rt:wake:thread:{tid})
    //         - 同步拼装完整回复与 tool_calls
    // 阶段 4：若无 tool_calls 且无待消费 STEER => 写终态 PG events + projections + progress_json + 脱敏审计 + WakePubSub
    // 阶段 5：执行 tool_calls，穿透完整【工具洋葱链】；命中审批/提问/swarm_wait 返回 ErrParked，Turn 转 WAITING 释放 Lease
    // 阶段 6：无进展死循环守卫（连续 2 轮无成功工具或 3 轮同错摘要 => FAILED(stalled)）
}
```

### 4.1 模型洋葱链（`b.modelChain`）
```text
ModelOtelMiddleware -> RateLimitAndSpendCap -> KeyedCircuitBreaker(5次/30s) -> PrefixCacheGuard(24核心工具) -> ModelProvider(:8081)
```

### 4.2 工具洋葱链（`b.toolChain`，`tools_dispatch.go:buildToolChain`）
```text
ToolOtelMiddleware
  -> PolicyAndHitl (approvalAwarePolicy + PolicyEngine 单 SQL)
  -> JsonSchemaValidate (coreToolSchemas)
  -> EffectSandwich (2ms PENDING -> 事务外执行 -> 2ms COMPLETED / UNKNOWN)
  -> FileMutationQueue (单文件与 Git 写串行化)
  -> ToolKeyedCircuitBreaker (按插件/MCP 键隔离 3 态熔断: 阈值 5 / 冷却 30s)
  -> ToolBulkhead (按插件/MCP 键并发信号量隔离: DefaultToolBulkheadLimit = 8)
  -> SpillPolicy (>64 KiB 产物直传 COS/S3/MinIO)
  -> SecretRedaction (严格位于 SpillPolicy 内层：先全量脱敏再溢流落对象存储)
  -> executeToolFinal
```
* **工具韧性隔离（`ToolKeyedCircuitBreaker` + `ToolBulkhead`）**：
  * `ToolKeyedCircuitBreaker` 为每个外部插件 / MCP 服务键独立维护 3 态断路器（闭合 → 连续失败 5 次开路 30s → 半开探测），防止单个异常外部工具拖垮整个 Brain；
  * `ToolBulkhead` 为每个插件/服务键维护独立并发信号量（默认上限 `8`，可配置 fail-fast），防止慢速外部调用耗尽全局协程池。

---

## 5. 模型覆写优先级、24 固定工具前缀与上下文工程（`context.go`）

### 5.1 单 Turn 模型与推理力度解析优先级
每次构建 `ModelReq` 时，模型与 `reasoning_effort` 严格按以下优先级解析（`context.go`）：
1. **`turn.OptionsJSON["model"]` / `turn.OptionsJSON["reasoning_effort"]`**（`0008_turn_options.sql`）：显式单 Turn 级覆写（`turnModelOverride = true`），**优先级最高**；
2. **`bot.ProfileJSON.Model` / `bot.ProfileJSON.ReasoningEffort`**：持久化 Bot 级默认配置；
3. **账号默认模型（`"default"`）**：由控制面 `:8081` 解析到用户或全局默认模型。
* 校验与容错：非 `"default"` 模型会经 `matchAvailableModel(ctx, userID, modelName)` 与可用模型列表比对；若为**非主 Bot** 且**未设 `turnModelOverride`** 时出现过期或模型幻觉生成的无效 ID，安全回退为 `"default"` 避免连崩 3 次。

### 5.2 不可变前缀与 24 核心工具（吃满 L3 Prompt KV Cache）
1. **5 段字节稳定系统提示（`BuildImmutableSystemPrompt`）**：① 安全与来源纪律 + 工作区工具纪律 → ② 深度研究与一手源验证纪律 → ③ 高密度综合报告标准 → ④ 多 Bot / Swarm / 记忆 / 技能路由纪律 → ⑤ 精确工具语义，再追加 `bots.profile_json` 角色指令。
2. **24 个固定核心内置工具（`FixedBuiltinToolNames`，`tools_catalog.go`）**：
   * 文件与执行：`fs_read`、`fs_tree`、`fs_search`、`fs_write`、`apply_patch`、`exec`、`exec_pty`、`artifact_read`
   * 联网与发现：`web_search`、`web_fetch`、`tools_search`、`tools_describe`、`codemode_exec`
   * 协作与交互：`ask_question`、`swarm_spawn`、`swarm_wait`、`swarm_cancel`、`bot_dispatch`、`bot_read_history`
   * 记忆、技能与插件总线：`memory_save`、`memory_recall`、`skill_load`、`skill_propose`、`plugin_invoke`
3. **动态上下文重建**：加载最新 `checkpoints` 摘要 + `events(seq > cpSeq, status = 'COMMITTED')`（仅保留当前活跃 Turn 的 `ReasoningContent`，历史已完结 Turn 剥离思考链节省 Token）+ 单块 `<runtime_context>`（天粒度日期保缓存稳定、执行面、`BOT`+`USER` 记忆、可用技能与 MCP 服务摘要）。
4. **85% 窗口自动压缩（6 段无损摘要）**：按 CJK/ASCII 精确估算 Token 达窗口 `85%`（或手动 `/compact`）时，在完整 `tool_calls`/`tool_result` 边界保留最近 4 条原文，对其余历史生成严格 6 段结构化摘要（① 目标与约束、② 已验证事实与一手 URL/日期/版本/数字、③ 文件路径与 `artifact_id`、④ 已排除方案与失败源、⑤ 多 Bot/Swarm 委派状态、⑥ 下一步行动）写入 `checkpoints`，原始 `events` 永不删除。

---

## 6. `PolicyEngine` 单 SQL 审批判定与策略矩阵（`policy.go`）

* **命令与权限分类**：
  * 毁灭性命令（如 `rm -rf /`、`mkfs.`、`dd ... of=/dev/`、fork bomb、`shutdown`/`reboot`）及通过 `bot_dispatch` 删除 Bot：**永久 `DENY`**；
  * `LOCAL` 非白名单命令与高危命令（`git push`、`git reset --hard`、`curl`/`wget`、`sudo`、`docker push`、`kubectl delete/apply`、`rm -rf` 等）：主/专职 Bot 返回 **`ASK`**，后台 `SWARM_WORKER` 严格 **`FAIL_CLOSED`**（`POLICY_REQUIRES_USER_APPROVAL`）；
  * `isSafeLocalCompoundCommand`：放行由安全前缀（`go test/vet/build`、`git status/diff/log`、`ls`/`rg`/`pytest` 等）通过 `&&`/`||`/`;`/`|` 组合且**无重定向（`><`）、无子壳（`$(`/`\``）、无换行注入与后台符 `&`** 的复合只读/测试管道；
  * M6 MCP 工具策略：优先查 `bot_mcp_bindings.disabled_tools` 与 `tool_permissions_json`（`ALLOW`/`ASK`/`DENY`），其次回退 `mcp_tool_cache.annotations_json`（`destructiveHint` → `ASK`，`readOnlyHint` → `ALLOW`）。
* **单 SQL `HasSessionAlwaysAllow`（零 N+1）**：当工具命中 `PolicyAsk` 时，`PolicyEngine.hasSessionAlwaysAllow` 从 `toolExecCtx` 提取 `(userID, sessionID, botID, workspaceID, toolName)` 并调用单条 PG `SELECT EXISTS (...)` 查询 `Repo.HasSessionAlwaysAllow`（关联 `user_inbox_items` 与 `interactions`），无需拉取全量收件箱即可跨 Brain 重启与多副本准确识别已批复的 `ALWAYS_ALLOW_IN_SESSION`。

---

## 7. `plugin_invoke` 统一能力总线派发链路（`tools_mcp.go` + `pluginbus/invoker.go`）

模型调用核心工具 `plugin_invoke(target, arguments, workspace?)` 时，经 `executeToolFinal` → `execPluginInvoke` 进入 `b.PluginInvoker.Invoke(ctx, pluginv1.InvokeReq)` 唯一编译期热点路径：

```text
  plugin_invoke(target="<plugin>.<tool>", arguments={...})
    │
    ├─ 1. 无锁查表 & 租户隔离：RegistrySnapshot.Lookup(userID, pluginID, toolName)
    │     • USER 工具优先覆盖同名 GLOBAL 工具；若仅存在于其他租户返回 FORBIDDEN
    │     • 未命中时按需触发一次 SyncUserFromRepo(userID) 懒加载新装 PG 能力
    │     • 动态插件若 heartbeat 已到期则立即 EvictExpired 并返回 TOOL_NOT_FOUND
    │
    ├─ 2. 预编译 InputSchema 强校验（网络发包前拦截非法入参 -> INVALID_ARGS）
    │
    ├─ 3. 进程外 pre_tool HookSpec（SSRF 防护 HTTP 客户端 + 3s 默认/10s 上限超时）
    │     • 支持 deny 拦截（HOOK_DENIED）、modify 改写入参（改后二次校验 InputSchema）、fail-open/closed
    │
    ├─ 4. 单线派发（dispatchPluginBusTool，遵循工具级 TimeoutMS）：
    │     • CLOUD_GATEWAY 或远程 HTTP MCP → 经控制面 :8081 MCP Session Pool 调用（Brain 零密钥）
    │     • CLOUD_WORKSPACE / LOCAL_DAEMON / STDIO → 经 gRPC 隧道下发 Handsv1 McpProxyReq 到 ws-daemon
    │     • 若非幂等调用遇到网络传输歧义，升级为 ErrStepOutcomeUnknown 进入 D5 UNKNOWN 核账流
    │
    ├─ 5. 预编译 OutputSchema 强校验（读取 0009 mcp_tool_cache.output_schema_json -> PLUGIN_OUTPUT_INVALID）
    │
    └─ 6. 进程外 post_tool / audit HookSpec + 脱敏 + AuditSink 落账
```

---

## 8. 合并唤醒、进度投影与后台自治闭环

1. **250–500ms 后台 Swarm 合并唤醒**：工兵终态同事务写父 `control_inbox(kind='SYSTEM_EVENT', sender_kind='SWARM')`；`SwarmBatchCoalescer`（默认 `300ms`）合并同批工兵摘要与 `diff_artifact_id`/`report_artifact_id` 仅唤醒父 Bot 推理 1 次；纯协议帧（`ACK`/`NACK`/`REPLY_SKIP`）零 LLM 消化。
2. **实时进度与 5 项账单投影**：Brain 在各状态节点按 `progress_seq` 防倒写刷新 `bots.progress_json`，终态 `durable` 落盘 5 项 Token 计数（`prompt/cached/completion/reasoning/total`）并经 `WakePubSub` 毫秒推达所有在线 CLI 与 Web 客户端。
3. **逻辑 Turn 预算与证据验收**：跨审批挂起与 Pod 故障转移持久化步数/工具/费用账本；文件变更自动令旧测试证据失效，显式验证任务拒绝无真实工具回执的“假完成”。
4. **定时 Routine & 离线 Webhook**：`RoutineLoop` 按 `(routine_id, scheduled_at)` 幂等触发云电脑执行；任务完成或产生 Needs You 时由 `WebhookLoop` 异步消费 `notification_outbox` 推送外部渠道。
