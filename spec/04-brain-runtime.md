# 04 · 脑层运行时工程设计（`lyon-core --role=brain`）

> 归属模块：`internal/core/`（调度器、Agent Loop、上下文工程、`RunnerSupervisor`、核账器） · 依赖总纲：[00-overview.md](./00-overview.md) · 状态机契约：[01-domain-lifecycle.md](./01-domain-lifecycle.md)

---

## 1. Brain 进程定位与内部协程拓扑

**定位**：`lyon-core --role=brain` 是 **100% 无状态、零 LLM/搜索密钥、可随时 `kill -9`** 的纯推理编排服务（`radar-k3d` 默认 `replicas: 3`）。它只通过 **内网 `:8081` AI Gateway** 调模型和搜索，通过 **`:9091 TunnelRelay`** 驱动手层 `ws-daemon`，全部权威状态落 PG，全部实时广播走 Redis。

```text
  [ lyon-core --role=brain (单 Pod 内部 6 类常驻/按需协程) ]
  +-----------------------------------------------------------------------------------+
  | 1. RedisCtrlSubscriber   : 长连 SUBSCRIBE rt:brain:ctrl:{node_id} (毫秒门铃/取消) |
  | 2. ReadyPoller           : 每 250ms 扫 PG idx_threads_ready (SKIP LOCKED 领租约)  |
  | 3. SwarmBatchCoalescer   : 250–500ms 窗口合并同批工兵完成唤醒，消化 ACK/NACK 帧   |
  | 4. UnknownReconciler     : 后台定时扫 idx_tool_steps_unknown，调 QueryStep×8 核账 |
  | 5. ActiveRuns Registry   : L1 内存表 map[threadID]*ActiveRun {cancel, serial, ...}|
  | 6. Per-Thread Run 协程   : RunnerSupervisor 托管 + 5s Lease 看门狗 + Agent Loop   |
  |      └─ 按需拉起短命子进程 --role=codemode-worker (goja · 单 Pod 信号量 <= 4)     |
  +-----------------------------------------------------------------------------------+
```

---

## 2. 双源调度循环、Lease 看门狗与优雅停机

### 2.1 双源领任务（Redis 毫秒加速 + PG 扫库绝对兜底）
Brain 绝不依赖单点调度器，所有 Brain 副本对等竞争：
1. **快速通道（~2ms）**：`RedisCtrlSubscriber` 收到 `WAKE_UP` 门铃后，立即向内部带缓冲通道 `pollTriggerCh` 发送非阻塞信号，立刻触发一次领租约；
2. **兜底通道（250ms）**：即使 Redis 门铃丢失或重启，`ReadyPoller` 每 `250ms` 执行一次 PG 扫库，同时顺带回收过期 Lease（`lease_expires_at < now()`）的孤儿 `Thread`；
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
   SET lease_owner      = $1, -- 当前 Brain Pod node_id
       lease_epoch      = t.lease_epoch + 1,
       lease_expires_at = now() + interval '20 seconds'
  FROM picked
 WHERE t.thread_id = picked.thread_id
RETURNING t.thread_id, t.user_id, t.session_id, t.lease_epoch;
```
4. **刷路由便签**：抢占成功后，立即异步写 Redis `SET rt:thread:owner:{tid} {node_id} EX 30`（供控制面精准按门铃）。

### 2.2 5s / 20s Lease 续租看门狗（防脑裂写脏）
每条活跃 `Run` 启动时伴生 1 个轻量看门狗协程：
* **续租节奏**：租约 TTL 为 **`20s`**，看门狗每 **`5s`** 执行一次 `VerifyAndExtendLease(threadID, nodeID, leaseEpoch)` 并刷新 Redis `rt:thread:owner:{tid}`（EX 30s）；
* **丢租即杀（铁律）**：若连续续租返回 **`ErrFenced`**（`RowsAffected == 0`，说明因 GC 卡顿/网络分区已被他机抢走 `epoch+1` 或 Bot 已进入 `REMOVING`），看门狗**立刻调用该 Run 的 `cancelRun(ErrFenced)` 掐断本机 LLM 流与工具等待**，后续任何未提交写入全部丢弃，彻底杜绝双活写脏！

### 2.3 `SIGTERM` 优雅停机（`terminationGracePeriodSeconds: 45`）
1. 收到 `SIGTERM` → 置 `draining = true`，`ReadyPoller` 停止领新 `Thread`；
2. 给本机 `activeRuns` 留最多 `15s` 冲刺到最近安全边界（完成当前 2ms 短事务写 `Checkpoint`，不等待长工具）；
3. 批量调用每个活跃 Run 的 `cancelRun(ErrNodeDraining)` 并在 PG 主动释放 Lease（`lease_owner = NULL, lease_expires_at = NULL, next_ready_at = now()`），**让同集群其他 Brain Pod 在 1 秒内无痛接管，不用干等 20s 租约超时**。

---

## 3. `activeRuns` 秒级取消表与 `serial` 防旧回调串台

### 3.1 L1 本地内存结构（丢了零影响）
```go
type ActiveRun struct {
    ThreadID   string
    TurnID     string
    RunID      string
    LeaseEpoch int64
    Serial     int64              // 与 PG turns.serial 对齐，每次取消/重试单调 +1
    Cancel     context.CancelFunc // 毫秒级掐断 LLM 流与工具调用
    InFlight   sync.Map           // step_id -> workspace_id，用于同步下发高优 Cancel 帧
}

// 进程内唯一取消注册表（替代冗余的内存双队列）
type ActiveRunRegistry struct {
    mu   sync.RWMutex
    runs map[string]*ActiveRun // key = thread_id
}
```

### 3.2 秒级取消与防旧回调串台精确流程
1. 控制面先将 `CANCEL` 写入 PG `control_inbox` 并 `COMMIT`，再查 Redis `rt:thread:owner:{tid}` 推送 `CANCEL` 门铃到 `rt:brain:ctrl:{ownerNode}`；
2. `RedisCtrlSubscriber` 收到后，从 `ActiveRunRegistry` 查出 `run`：
   * 第一时间在 PG 事务（带 Fencing 校验）中推进 `turns.serial = turns.serial + 1` 并标记 `CANCELLED`（同时原子取消该 Turn 下所有 `interactions(PENDING)` 与 `user_inbox_items(OPEN)`）；
   * 立即调用 **`run.Cancel()`**（毫秒级中断 `:8081` LLM SSE 流与等待态）；
   * 遍历 `run.InFlight` 向对应 `workspace_id` 下发 `priority=0` 的 `CancelRequest(target_thread_id, target_step_id)` 经 `:9091 TunnelRelay` 精准强杀工作区进程组。
3. **防旧回调串台（`serial` 门禁）**：所有异步工具回包、流式 chunk 与状态回写前，必须校验 `callback.Serial == currentTurn.Serial && callback.LeaseEpoch == currentThread.LeaseEpoch`；不匹配直接静默丢弃并打一条 debug 日志，彻底消灭旧输出污染新对话。

---

## 4. 单 Turn 完整 Agent Loop 端到端执行流水线

```go
// 跑在 RunnerSupervisor 的 defer recover() 保护壳内
func (b *Brain) runTurn(ctx context.Context, leased LeasedThread) error {
    // 阶段 0：消费收件箱协议帧（零 LLM 消耗）& 选出队首 Turn
    //   - 遇到 ACK / NACK / STATE_EVENT => 直接更新状态并标记 CONSUMED，不触发 LLM！
    //   - 若有未结清 UNKNOWN => 保持 blocked_unknown=true 并立即退出
    turn, run, err := b.claimOrResumeTurn(ctx, leased)
    if err != nil || turn == nil { return err }

    // 注册进 activeRuns + 启动 5s/20s Lease 看门狗
    runCtx, cancel := context.WithCancel(ctx)
    defer b.unregisterAndStopWatchdog(leased.ThreadID, cancel)

    for stepIter := 0; stepIter < maxStepsPerTurn; stepIter++ {
        // 阶段 1：安全边界检查外部控制指令（CANCEL / PAUSE / STEER）
        ctrl, err := b.drainInboxAtSafePoint(runCtx, leased, turn)
        if ctrl.ShouldStop() { return b.transitionAndExit(runCtx, leased, turn, ctrl) }

        // 阶段 2：从 PG 重建干净上下文 + 85% 窗口自动压缩（见 §5）
        promptReq, err := b.buildContextAndCompactIfNeeded(runCtx, leased, turn)

        // 阶段 3：过【模型洋葱链】流式调用控制面 :8081 AI Gateway（Brain 零 LLM Key）
        //   ★ 兵分两路：
        //     - 路线 A（过程直播）：每收到 text/thinking delta 立刻 XADD 进 Redis rt:delta:{tid}
        //     - 路线 B（留底定稿）：同步在内存 strings.Builder 拼完整回复与 tool_calls
        resp, err := b.modelChain(runCtx, promptReq, func(chunk ModelChunk) error {
            return b.cache.AppendDeltaStream(runCtx, leased.ThreadID, chunk.Encode())
        })
        if err != nil { return b.handleModelErr(runCtx, leased, turn, err) }

        // 阶段 4：若无 tool_calls，须先确认无未消费 STEER 再落最终定稿
        if len(resp.ToolCalls) == 0 {
            if hasSteer := b.hasPendingSteer(runCtx, leased.ThreadID); hasSteer {
                b.commitAssistantEvent(runCtx, leased, turn, resp) // 落盘后继续循环消费 STEER
                continue
            }
            return b.finishTurnSucceeded(runCtx, leased, turn, resp) // 写 PG events + projections + 脱敏审计
        }

        // 阶段 5：执行工具调用（只读/独立工具可并行；同文件/Git 写由 FileMutationQueue 自动串行）
        //   - 每个 tool_call 穿透完整【工具洋葱链】：
        //     Policy/工兵Fail-Closed -> JSON校验 -> Effect Sandwich(2ms PENDING) -> 事务外执行 ->
        //     Secret Redaction -> SpillPolicy(>64KiB直传OSS) -> 2ms COMPLETED + PG events
        //   - 命中 HITL 审批 / ask_question / swarm_wait => 返 ErrParked，Turn 转 WAITING 释放 Brain 内存！
        outcomes, parked, err := b.executeToolCalls(runCtx, leased, turn, run, resp.ToolCalls)
        if parked { return b.parkTurnWaiting(runCtx, leased, turn) }

        // 阶段 6：无进展死循环守卫（stalled guard）
        //   - 连续 2 轮无任何成功工具调用，或连续 3 轮报错摘要完全一致 => 立刻 FAILED(stalled) 止损！
        if stalled := b.updateStalledGuard(runCtx, leased, turn, outcomes); stalled {
            return b.failTurnStalled(runCtx, leased, turn)
        }
    }
    return b.failTurnMaxSteps(runCtx, leased, turn)
}
```

### 4.1 关键执行原则（绝不可违背）
* **事务外全异步 I/O**：绝不在 PostgreSQL 事务打开期间调用 `:8081` LLM、等待 `ws-daemon` 或等待 `web_search`；所有 PG 写入都是 `< 5ms` 的短事务，每次写入首句必带 Fencing SQL 校验 `lease_epoch`。
* **无内存挂起**：一旦进入 `WAITING`（等人工审批、等 `ask_question`、等 `swarm_wait`、等本地 `OFFLINE` 重连），**立刻释放 PG Lease 并退出当前 Run 协程**，Brain Pod 内存占用归零；事件到达时任意一台 Brain Pod 重新领租无缝续跑。

---

## 5. 上下文工程、前缀缓存保护与 85% 自动压缩

### 5.1 固定前缀 + 历史重建顺序（吃满 L3 Prompt KV Cache）
每次拼装 `ModelReq` 严格遵守不可变前缀顺序：
1. **不可变前缀区（每轮字节级完全一致，命中 70%+ 缓存折扣）**：
   * `System Prompt`（含 Bot 角色设定 `bots.profile_json` 与安全护栏）
   * **16 个固定核心工具完整 JSON Schema**（平铺放入，绝不随 `.mcp.json` 变动）
2. **动态上下文重建区（从 PG 读取，绝不依赖 Pod 本地内存）**：
   * 读取最新 1 条 `checkpoints(thread_id, seq)` 作为压缩摘要基线；
   * 顺序加载 `events(thread_id, seq > checkpoint.seq)`，**强制过滤 `WHERE status = 'COMMITTED'`**，彻底剔除 `FAILED`/`ABORTED` 脏步骤与残缺输出；
   * 跨 Bot `BOT_MESSAGE` 与工兵回报均已套上不可伪造来源信封 `[From <who> · <what> · HUMAN_ORIGIN|INFORMATION_ONLY]`；
   * 动态 `.mcp.json` / 远程 MCP 仅在尾部附极简提示“可用 `tools_search` 发现扩展工具”，绝不污染不可变前缀。

### 5.2 85% 窗口自动压缩与 `Checkpoint` 落盘（复用 `lyonex` `compact.go`）
* **触发条件**：当前上下文估算 Token 达到所选模型窗口的 **85%**（或用户手动触发 `POST /v1/threads/{tid}/compact`）。
* **安全边界**：只在“上一轮全部 `tool_calls` 均已收到对应 `tool_result`”的完整边界触发，绝不在半截工具调用中间截断。
* **落盘步骤**：
  1. 保留最近 N 轮（如最近 4 轮完整交互）原文不压缩，把更早历史送 `:8081` 生成结构化摘要（保留目标、已改文件清单、关键约束、未决事项与重要 `artifact_id`）；
  2. 在 1 笔带 Fencing 校验的 PG 短事务内写入新 `checkpoints(thread_id, last_compacted_seq, state_json)`；
  3. 原始 `events` 永远不删（供审计、前端历史回看和任意位点 `fork`）。

---

## 6. 250–500ms 后台 Swarm 合并唤醒与协议帧零 LLM 消化

* **为什么必须做合并唤醒**：如果 Primary Bot 派生了 4 个后台 Swarm 工兵，它们在 100ms 内先后结束，若每结束 1 个就唤醒一次父 Bot，会白烧 4 轮大模型推理。
* **Brain 侧实现机制**：
  1. 每个工兵终态在 PG 同事务写父 `control_inbox(kind='SYSTEM_EVENT', sender_kind='SWARM')`；
  2. 若父 `swarm_job` 仍有其他工兵在跑且父处于 `swarm_wait(wait_all=true)`，Brain 在 `claimOrResumeTurn` 阶段消化该 `SYSTEM_EVENT` 并更新计数，**保持 `TurnWaiting` 零 LLM 消耗**；
  3. 当全部工兵到达终态，或在非全等模式下收到首批终态事件时，`SwarmBatchCoalescer` 在 **`250–500ms` 滑动合并窗口**内把同一 `job_id` 的所有已完成工兵摘要 + `diff_artifact_id` 聚合成一条结构化回报，**只唤醒所属 Bot 执行 1 次 LLM 汇总**！
  4. 对于 `ACK`、`NACK`、`REPLY_SKIP` 等纯协议控制帧，一律在阶段 0 由 Go 代码直接消费更新状态，**永远不送进大模型**。

---

## 7. v4.3 脑层增强机制（对齐 Grok Bot 与 `lyonex v0.12.0` 精华）

1. **实时进度与 5 项账单投影**：Brain 在 Turn 认领、等待、暂停、终态各阶段自动刷新 `bots.progress_json`（按 `progress_seq` 防旧 Run 倒写），并在终态 `durable` 事件落盘 5 项 Token 计数（`prompt/cached/completion/reasoning/total`）。
2. **逻辑 Turn 预算账本（`ledger`）**：跨审批暂停与 Pod 故障转移持久化步数、工具调用数、读取次数与费用上限，超限原子中止并返回 `BUDGET_EXCEEDED` 与未完成清单。
3. **证据驱动验收（`acceptance` + `evidence`）**：文件变更后自动令旧测试证据失效；对显式验证类任务要求本轮真实执行回执，绝不允许模型嘴上说跑过测试却未调工具的“假完成”（最多追加 1 次持久纠偏，仍无证据则如实标记 `UNVERIFIED`/`BLOCKED`）。
4. **定时 Routine 调度循环 & 离线 Webhook 投递器**：Brain 租约扫描到期 `routines`（按 `(routine_id, scheduled_at)` 去重），唤醒云电脑执行并在完成或产生 Needs You 时异步写入 `notification_outbox` 推送用户 Webhook。
5. **多模态与真实搜索路由**：贯通 `attachment_artifact_ids` → `:8081` AI Gateway 鉴权拉图 + `vision_probe` 缓存路由；`:8081` `web_search` 彻底废除生产假 Mock，按 Tavily → Brave → SearXNG → 免 Key 真实搜索（DuckDuckGo HTML + Wikipedia）自动降级。
