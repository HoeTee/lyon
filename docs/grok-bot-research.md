# Grok Bot 交互机制与用户操作全动作调研报告

> **调研基线**：SHA `2589614` · **调研日期**：2026-12-17  
> **证据来源**：官方 SpaceXSI / Grok 文档（`docs.grok.com`、`grok.com/docs`）、开源仓库 `github.com/xai-org/grok-build` 源码（`bot_tools.rs`、`bot_relay.rs`、`BotRelayCommands.kt`、`task/coordinator/spawn.rs`）、1Password 官方集成文档，以及 OpenClaw / Claude Code Agent Teams / OpenAI Codex V1&V2 / Orca 对比分析。  
> **严谨性约定**：全文严格区分 **官方已证实（源码/文档）**、**官方文档未公开缺口** 与 **闭环工程设计综合**，不编造未公开接口。

---

## 1. 核心架构真相与常见误解纠偏

### 1.1 Grok Bot vs Grok Build vs Grok Chat 的边界
- **Grok Bot（`grok.com/product/bot`）**：持久化、带身份的“常驻 AI 队友”平台（2026-08 Beta → 2026-11 1.0），主打“One Bot, One Job”，支持桌面（macOS/Windows/Linux）、移动端（iOS/Android）、Slack/Teams 及视频会议接入；**无手动逐 Bot 选模型**（平台自动路由）。
- **Grok Build（`github.com/xai-org/grok-build`）**：xAI 开源的 Rust TUI/CLI 与 IDE 编码 Agent，内置 Plan Mode、显式 `spawn_subagent`、Worktree 隔离与 Cloud Agents 后端。Grok Bot 可把编程/构建应用类任务转交给 Grok Build Cloud Agents，并将 PR/托管 Web 应用回贴进对话。

### 1.2 三条关键纠偏（直接对照源码与官方文档证实）
1. **后台 Swarm/Subagent 与 派生持久化 Bot 是完全不同的两层，删除权限高度不对称**：
   - **后台 Swarm / Subagent（短命、任务级）**：父 Agent 可随时派生、查结构化遥测进度、并通过 `kill_task` / `kill_command_or_subagent` **程序化强杀**。
   - **持久化其他 Bot（长期、身份级）**：Bot 可通过 `bot_create_agent` 派生新 Bot、发现/发消息/等回复/读记录，但 **Bot 绝对不能删除或直接硬杀其他 Bot**（`bot_tools.rs` 明确注明 *"Cannot be deleted; check `bot_list_agents` first"*；`deleteAgents` 和 `interruptAgentRun` 仅存在于人类/Owner 侧的 `bot.command` 白名单中）。
2. **个人云电脑模型：一人一台共享云 Linux VM + 一 Bot 一块独立虚拟屏**：
   - 同一用户账号下的所有个人 Bot **共享同一台持久化云 Linux VM**（`/workspace` 文件、浏览器 Cookie、CLI 登录态共享）；并行时每个活跃 Bot 分配独立虚拟屏幕（工作面，**不是安全隔离边界**）。
   - 对话记录（Transcript）与 VM 磁盘分离存储，重建 VM 不会丢聊天记录。
   - **官方已知残余缺口**：删除单个个人 Bot 会清除资料、历史、记忆与 Routines，但**不会自动清理共享 VM 中的 `/workspace` 文件和登录态**。
3. **多 Bot 群聊已退场 → Primary Bot（Chief of Staff 总管）单入口模式**：
   - 早期 2–6 个 Bot 的多 Bot 群聊（`@mention` / `@everyone`）因所有 Bot 读取每条消息导致 Token 消耗成倍放大，Grok Bot 1.0 已将原生多 Bot 群聊转为只读（提供 *"Continue with a Bot"* 迁移按钮），主推 **Primary Bot** 统一接用户需求并调度专职 Bot / 后台 Subagent。

---

## 2. 两层机制源码级拆解：后台 Swarm/Subagent vs 派生持久化 Bot

### 2.1 层 A：后台 Swarm / Subagent（短命工兵，`xai-org/grok-build` & `@grok/agent-sdk`）
- **派生原语**：
  - `spawn_subagent({ prompt, description, run_in_background=true, subagent_type, isolation: "none"|"worktree", resume_from, cwd, model })`（CLI 默认嵌套深度 `max_depth = 1`；Agents Window 支持 2 层；JS Workflow `host.agent().wait()` 支持 `--agent-budget 1..1024`；`/loop` 与 `scheduler_create` 每次触发起独立后台 subagent，最多 50 个且 7 天自动过期）；
  - `@grok/agent-sdk` 声明式目录 `bot/subagents/<id>/agent.ts` 经内置 `task` 工具调用（继承父执行面，显式忽略嵌套 `tools/`/`subagents/`）。
  - Grok Bot 自身协议（`BotRelayCommands.kt`）亦证实内部存在 `getSubagents` / `SandSubagentInfo` 与 `SandAutoReviewApprovalSubagent`。
- **父子消息投递（`send_subagent_message`）**：
  - 3 种模式：`steer`（安全点插入当前 Turn）、`queue`（排到下一轮）、`interject`（紧急插队并打断等待态）；发给已完成子 Agent 会通过 `wake_completed_child` 唤醒复用原身份。
  - 硬限流：每对发送者-目标在途 `<= 4` 条、单次尝试外发 `<= 32` 条（超限返 `QuotaExceeded`）。
- **进度读取（非阻塞结构化遥测，不吐碎文省 Token）**：
  - `get_command_or_subagent_output(task_ids[1..20], timeout_ms)`：
    - `timeout_ms` 省略或为 `0` → 非阻塞返回 `SubagentSnapshotStatus::Running`，包含 `turn_count`、`tool_call_count`、`tokens_used`、`context_window_tokens`、`context_usage_pct`、`tools_used`、`error_count`（**不含中间碎文**）；
    - `timeout_ms > 0` → 阻塞 `wait_all`（上限 1 小时 `3,600,000ms`）；结束推送 `_x.ai/session/update` `subagent_finished(will_wake)`（Agent SDK 为 `subagent.called` / `subagent.completed`）。
- **终止、清理与防孤儿机制**：
  - 模型调用 `kill_task` / `kill_command_or_subagent(task_id)`（Shell 先 `SIGTERM` 后 `SIGKILL`，Subagent 发 `Cancel + Shutdown`）；
  - 4 级取消作用域（`SubagentCancelTarget`）：`SubagentId`、`ParentPromptId`、`ParentSession`（受 `cancel_subagents_on_turn_cancel = "always_stop"|"ask"` 控制）、`WorkflowRunId`；
  - 防孤儿：`TeardownSession` 删除排空、`spawn_blocked_sessions` 拒绝父停止后的迟到派生、`reparent_nested_spawn` 取消祖先校验、`setsid` 进程组退出收割（`kill_on_drop`）、`MAX_PENDING_COMPLETIONS = 256` + 清理器。

### 2.2 层 B：持久化其他 Bot（`xai-computer-hub-core/src/bot_tools.rs` & `bot_relay.rs`）
Hub 为模型合成了 **10 个默认 Bot 编排工具**（`GROK_BOT_DEFAULT_TOOL_IDS`，上下文预算 `<= 6,000` 字节）：

| 工具名 | 参数契约 | 行为与护栏（源码证实） |
| :--- | :--- | :--- |
| `bot_create_agent` | `{ name, description? }` | 每次创建 1 个持久化 Bot；新 Bot 自行向用户打招呼；**不可被 Bot 删除**，调用前要求先查 `bot_list_agents` |
| `bot_list_agents` | `{}` | 列出该云电脑下所有 Bot（`id`, `name`, `description`, `status`）；**会唤醒 VM** |
| `bot_search_agents` | `{ query, status?: "running"\|"idle", limit?: 1..64 }` | 按名称/描述检索 Bot；**会唤醒 VM** |
| `bot_send_prompt` | `{ agent_id, prompt, mode?: "fire_and_forget"\|"blocking"\|"async", timeout_ms?, on_busy?: "supersede"\|"reject"\|"queue", paths? }` | 向目标 Bot 派发指令；`paths` 最多 8 个文件、单文件 `<= 25 MiB`；`on_busy` 默认 `supersede`（顶替当前等待） |
| `bot_await_turn` | `{ agent_id, handle?, timeout_ms? }` | 等待目标 Bot 当前 Turn 结束（超时返 `finished: false` + 可复用 `handle`）；官方文档严禁轮询 tail 等回复 |
| `bot_get_agent_transcript` | `{ agent_id }` | 读取完整对话历史；**会唤醒 VM** |
| `bot_get_agent_transcript_page` | `{ agent_id, limit, until_ms, before_seq?, since_ms? }` | 按时间窗口分页读历史；**会唤醒 VM** |
| `bot_get_agent_transcript_tail` | `{ agent_id, limit, before_seq? }` | 读最新 N 条；**会唤醒 VM**（禁止用于轮询等待） |
| `bot_get_agent_transcript_window` | `{ agent_id, limit, before_seq? }` | 同 tail，附带各线程计数；**会唤醒 VM** |
| `bot_transcript_offbox` | `{ agent_id, cursor? }` | **冷读历史（不唤醒休眠 VM）**，基于 `nextCursor` 分页 |

- **Relay 客户端/状态层补充**：
  - 冷状态探测 `bot.status` 返回 `absent | hibernated | running | unknown`（不唤醒 VM）；
  - 列表 `bot.roster`（VM 休眠时降级返回带 `rememberedAtMs` 的缓存列表，状态置 `unknown`）；
  - 推送事件：`hub:turn_started`、`hub:turn_finished`；
  - 仅客户端/人类可用的管理命令：`interruptAgentRun`（中断运行）、`setAgentHiddenFromSidebar`（软隐藏，Routine 照常执行）、`deleteAgents({ ids })`（永久删除）。

---

## 3. 用户操作 Bot 的完整动作矩阵（5 阶段）

| 阶段 | 用户动作 | 机制与确认状态 |
| :--- | :--- | :--- |
| **1. 创建与配置** | 新建 Bot（`+` / `Cmd/Ctrl+N` / 模板）、编辑名称/头像/标签、通过聊天写入长期规则与记忆、指定/替换 Primary Bot、配置 Settings（时区、Auto-Review、Custom Rules、Computer、Vault、Usage）、绑定 OAuth Connectors 与 **Custom Remote MCP**（Streamable HTTP/SSE + OAuth PKCE/Bearer）、管理 Vault 与 **1Password**、保存/管理 Skills（`/` 触发、`@` 实体）、创建/测试/暂停/恢复/删除 **Routines**（定时 / 事件 / Standard Webhooks `whsec_...` HMAC-SHA256） | **官方已证实**（注：Grok Bot 无逐 Bot 手动选模型界面） |
| **2. 对话与控制** | 发消息与多格式文件附件、`/` 调 Skill & `@` 实体、针对单条消息回复、邀请 Bot 加入 Zoom/Meet/Teams 实时会议、点击 **Stop** 或发送 `"Stop now"` 取消在途任务、发直连消息打断/Steer 纠偏、Plan Mode 评审（Grok Build）、`/btw` 旁路提问（Grok Build） | **官方已证实**（缺口：Grok Bot 桌面端未公开独立于 Routine 的任意 Turn 暂停/恢复按钮，及显式 Steer vs Queue 切换开关） |
| **3. 观测与审计** | 侧边栏 Roster 分组（Sections）与 Hidden Bots、实时状态与注意力徽章（Working / Unread / *"Needs a yes"* / *"Needs attention"*）、右侧实时云电脑画面预览（VNC）、持久 Transcript 与 Library 产物浏览（Pages / 文件 / PR / 托管应用）、企业 Audit Log / Action Recording / OTel / Inference Hooks | **官方已证实**（缺口：Grok Bot UI 未公开用户可展开/修剪内部 Subagent 树的专门面板） |
| **4. 人机协同（HITL）** | 配置 Auto-Review 二次安全模型与 Custom Rules（*Ask first* 冲突优先）、响应 **Approval Card**（`Allow once` / `Always allow` / `Deny`）、回答 Clarifying Questions、填写 **Secure Form**（凭据按引用注入、不进对话和模型上下文）、1Password 逐次授权、远程桌面 **"Take over" → "I'm done"** 人工过 CAPTCHA/2FA/SSO | **官方已证实**（缺口：是否提供跨全部 Bot 聚合的独立全局 "Needs You" 收件箱页未在官网明文证实） |
| **5. 生命周期与销毁** | 闲置自动休眠与消息/Routine 唤醒（社区测得 ~5 分钟）、**Hide / Unhide**（软隐藏且 Routine 照跑）、暂停/删 Routine、**永久 Delete Bot**（删资料/历史/记忆/Routine，不自动清共享 VM 文件）、彻底退出重启客户端、云电脑 **Restart / Recreate / Terminate（保数据盘）/ Reset（最后手段）**、闲置 VM 自动收割策略（30–365 天，Routine 不重置计时）、账号 Danger Zone 全清 | **官方已证实**（缺口：官网未公开通用 Bot 管理 REST API / SDK，也无原地压缩/重置单 Bot 上下文按钮） |

> 个人场景裁剪说明：Grok Bot 1.0 另有面向多人协作的 Team Bot（Draft/Publish/Owner/Manager/私聊隔离/学习审批队列），**本项目定位为纯个人场景，不引入 Team Bot 多人角色体系**。

---

## 4. Bot 间协同的 5 条闭环不变式（结合业界故障教训）

对照 OpenClaw、Claude Code Agent Teams、OpenAI Codex V1/V2 与 Orca 的真实线上缺陷，任何闭环多 Bot 运行时必须在 **Runtime 层** 硬执行以下 5 条不变式：

1. **协议帧与对话帧分离（消灭“空致谢风暴”）**：`STATE_EVENT`、`ACK`、`NACK`、`REPLY_SKIP` 在 Runtime 层消化，绝不触发 LLM 礼貌回复轮次；`idle` 态零 Token、零轮询；同批子工兵完成在 250–500ms 窗口内合并唤醒（规避 Claude Teams 的 `idle_notification` 烧币循环）。
2. **入队与唤醒原子化（消灭搁浅竞态）**：向 `idle` 目标 Bot 投递 `queue` 消息必须在同一事务里完成落盘与排程唤醒（规避 Codex V2 采样边界遗漏唤醒的缺陷）。
3. **双轨 "Needs You" 与人类唯一审批权（防注入洗白）**：
   - 安全审批 / 凭据 / 不可逆外部动作：绝不允许任何 Bot 间消息代批或伪造批准，必须由 `HUMAN_ORIGIN` 鉴权直达用户收件箱，同时向父 Bot 发非阻塞状态事件；
   - 业务歧义 / 缺上下文：优先上报父 Bot（主协调 Bot），能解则直接消解，不能解再由主 Bot 汇总问用户。
4. **结构化防环与预算熔断**：Runtime 硬卡 `max_spawn_depth`、`max_children_per_bot`、`max_ping_pong_turns` / `hop_count`、每对在途消息上限、禁止 Bot 广播 `@everyone`，且子预算严格受限于父剩余预算。
5. **两阶段销毁收口（`removing → removed` 墓碑）**：先立栅栏拒绝新入站消息（`ERR_RECIPIENT_REMOVED`）+ 停 Routine + 发优雅停机；超时或确认后 `SIGKILL` 进程组、将未读入站消息全部 `NACK` 唤醒等待方、自动取消挂起的审批卡、级联清理短命子 Swarm 与 `owner_bot_id` 标记的隔离 worktree/临时凭据。

---

## 5. 官方文档明确未公开的缺口清单（不臆测）
1. Grok Bot 云电脑侧内部派生 subagent 的确切闭源工具名与参数 Schema；
2. `xai-org/grok-build` 中 `admission.rs` 交互式 subagent 默认并发上限数值；
3. Subagent 取消/失败后脏 `git worktree` 是否自动垃圾回收；
4. 单账号允许创建的持久化个人 Bot 硬数量上限；
5. Grok Bot 共享云 VM `/workspace` 下多 Bot 并发写文件的底层文件锁原语。
