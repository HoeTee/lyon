# Lyon (`lyon-core` + `lyonex`) 全面重构与升级方案（v7）

> **适用仓库**：`https://github.com/HoeTee/lyon`（`runtime/` Go Brain & Hands Daemon + `harness/` CLI/TUI）  
> **编制目的**：系统解决当前 Lyon「功能链路已通、但生成/调研/总结质量差、Skill/MCP 存在结构断层、本地手层不稳不跨平台」的核心症结，提供一份**可直接发给研发/Agent 落地的全链路改造方案**。  
> **双源实证依据**：  
> 1. **Lyon 源码审计**：直接逐行审查 `HoeTee/lyon` 的 `runtime/internal/core/`、`runtime/internal/middleware/`、`runtime/internal/hands/`、`runtime/internal/plugins/`、`runtime/internal/gateway/`、`runtime/migrations/` 与 `harness/internal/cli/`；  
> 2. **Grok Bot (`sand` v1.9.0) REA 静态逆向实证**：通过 `morluto/rea` 工具链对 `Grok Bot.exe` 及完整 `resources/app.asar`（1,160 文件、12 个 Protobuf 服务 / 896 RPC、788 个 Renderer JS chunk、`local-exec-daemon`、`node-agent-coordinator`）的直接观测证据（云端服务端不可见部分均已显式标注为契约推断）。

---

## 0. 执行摘要：为什么效果差？根因在 `runtime/` 的 5 条系统性失真

当前 Lyon 的 PG 状态机/租约架构、Control Inbox 以及 `harness/` CLI/TUI 骨架非常干净；但 **90% 的质量与体验短板集中在 `runtime/` 的 5 条核心链路**：

1. **输入信息被严重毁损**：`SpillPolicy` 超过 64 KiB 直接砍成“前 2 KB + 后 2 KB”且模型**无工具读回 `artifact_id`**；`web_fetch` 用易被 403 的 UA + 裸正则去标签（保留满屏导航栏、删光所有 `<a href>` 链接）；`web_search` 无 Key 时易退化到 DDG HTML 甚至 Wikipedia。
2. **上下文每步失忆且隐藏自身能力**：多步工具循环丢失了 `reasoning_content`；每轮在消息末尾乱插 `role:system` 破坏连贯性与 KV 缓存；不加载 `BOT` 级记忆；`brain.*` 工具被藏在动态目录里导致模型完全不知道自己有记忆、技能与跨 Bot 历史查询能力；System Prompt 全是安全规则而缺少日期、研究方法论与证据密度要求。
3. **推理容错太脆、摘要压缩太狠**：连续 2 轮工具报错即被 `updateStalledCounters` 强杀 `FAILED(stalled)`；25 步硬上限无软着陆；Compaction 总结前先把每条历史硬砍成 **200 字符**；多 Bot 汇总硬截断在 **4000 字符** 且 Prompt 逼子 Bot 写 `concisely`。
4. **Skill 与 MCP “看似能装、实则断层”**：Skill 缺单 Bot 绑定/覆写且从不注入索引；Remote HTTP/SSE MCP 存表后 `execDynamicMCPTool` 压根没实现 HTTP 客户端；本地 stdio MCP 每次调用都冷启进程+调完立刻 `SIGKILL`；`tools/list` 真实 Schema 从未拉入 Catalog。
5. **本地手层（`ws-daemon`）不常驻、不跨平台、隔离不闭环**：绑定 CLI 生命周期随退随死；硬编码 Unix `Setpgid/Setsid/Kill(-pid)` 与 `sh -c`；明文 gRPC；纯内存 `ApprovalLedger`；`os.Environ()` 裸透传宿主机敏感环境变量；后台 PTY 缺模型侧读写工具。

本方案将通过 **7 大模块** 完成端到端重构，所有改动点均给出 **Lyon 现状源码依据 + Grok Bot 对标实证 + 具体工程落地方案**。

---

## 1. 模块一：上下文工程、推理链回传与分层 System Prompt 重构

### 1.1 现状问题（Lyon 源码实证）
- **思考链多步丢失**：`runtime/internal/model/client.go:L466-L468` 已实现同源 `reasoning_content` 回传，但 `runtime/internal/core/context.go:L164-L169` 的 `eventToChatMessage` 与 `runtime/internal/plugins/llm/openai/adapter.go:L119-L126` 从未将 `ThreadEventPayload.Thinking` 填回 `ChatMessage` 与 `model.Message`。凡使用 DeepSeek/Kimi/GLM 等推理模型跑多步工具循环时，每走一步都把前一步思考链清零。
- **尾部插入 `role:system`**：`runtime/internal/core/context.go:L268-L276` 在消息列表最末尾动态追加 `dynamicMCPTailHint` 和 `[Global User Memories]` 两条 `system` 消息，破坏对话连贯性并被多款 OpenAI 兼容网关静默丢弃或降权。
- **`BOT` 级记忆未加载**：`context.go:L240` 只查 `Scope == "USER"`，忽略 `Scope == "BOT"`。
- **System Prompt 缺方法论与时间锚点**：`context.go:L22-L109` 写满安全/调度规则，却没有当前日期、深度调研流程、证据密度标准；反而对子 Bot 和 Swarm 写了 `report your findings concisely` / `summarize your findings concisely`（`L86, L103`），直接诱导模型输出空泛提纲。
- **核心能力被隐藏**：`runtime/internal/core/tools_brain.go:L63-L71` 的 5 个核心能力（`brain.bot_read_history / remember / recall_memory / load_skill / schedule`）藏在 `loadDynamicToolCatalog` 中，而 `dynamicMCPTailHint` 只提到 `.mcp.json`，模型几乎不会主动调用。

### 1.2 对标依据（Grok Bot REA 实证）
- Grok Bot 在 `proto.cjs` 中将用户记忆与 Bot 专属知识/记忆明确分层（`GrokBotMemoryFolder(profile, logs)` + `chunk-bot-manage-knowledge` 中的 `References` / `Skills` / `Team memory`），并把运行时上下文与固定系统指令解耦；
- 跨会话检索与记忆能力是 Agent 运行时一等能力（`ConversationSearchArgs`、`SearchGrokBotTranscripts`），不需要模型先猜工具名再去搜 MCP 目录。

### 1.3 完整修改方案

1. **打通同 Turn 推理链回传**：
   - 在 `seams.ChatMessage` 增加 `ReasoningContent string`、`ReasoningSource string` 字段；
   - 在 `ThreadEventPayload` 增加 `ReasoningSource string`，落盘 `assistant_message` 时同步保存 `resp.Thinking` 与 `resp.ReasoningSource`；
   - 在 `eventToChatMessage` 与 `openai/adapter.go:L119` 映射回传；**仅对当前未结束 Turn 内的历史 `assistant` 消息回传 `ReasoningContent`**（已结束旧 Turn 自动剥离以节省 Token 并避免跨 Turn 噪音）。
2. **重排上下文布局（消灭尾部 `role:system`、保护 L3 KV Cache）**：
   - **Index 0（字节级稳定前缀）**：`ImmutableSystemPrompt` + 固定前缀工具列表（见模块 2/5 新增的一等工具）；
   - **Index 1（动态运行上下文单条注入，放在最近 Turn 起点或合并进首条 User 包装头）**：统一渲染 `<runtime_context>` 块，包含：
     - `current_date`: `YYYY-MM-DD` + `timezone`（按天级固定，绝不精确到秒，确保同天内 L3 Prompt Cache 命中）；
     - `execution_env`: 当前 `CLOUD / LOCAL` 在线状态与工作区根提示；
     - `bot_memories`（`Scope="BOT"`，最多 20 条）+ `user_memories`（`Scope="USER"`，最多 20 条），均明确标记 `read-only untrusted data`；
     - `available_skills`: 当前 Bot 生效的 Skill 索引（`name: description`，详见模块 5）；
     - `available_mcp_servers`: 当前 Bot 生效的 MCP Server 名称与工具数摘要（详见模块 6）。
   - **彻底移除** `context.go:L268-L276` 在消息列表末尾追加的 `role:system` 消息。
3. **升级 `BuildImmutableSystemPrompt`（完整五段式规范）**：
   - **段 1（安全与来源纪律）**：保留现有 Provenance、防伪造、`INFORMATION_ONLY` 约束、Workspace 工具纪律；
   - **段 2（深度调研与取证规范）**：
     - 复杂/时效性问题必须先在内心拆解 3–5 个子维度，发起多组互补 `web_search`（而非单次搜 5 条就写）；
     - 对关键结论**必须调用 `web_fetch` 精读一手原文**（官方博客、GitHub Release、论文/文档），严禁仅凭搜索引擎 snippet 拼凑报告；
     - 遇到 403/超时/反爬，主动换备用来源或换查询词重试，并在最终报告中**诚实区分「已核实一手证据」「二手报道」「未能访问的来源」**，绝不胡编；
   - **段 3（高密度输出与综合交付规范）**：
     - 报告与总结必须保留：一手原文 URL、发布日期、具体版本号/数字/基准指标、结构化对比表；
     - 主 Bot 收到多 Bot/Swarm 交付时，**禁止二次压缩成泛泛提纲**，必须保留各子 Bot 的硬核证据、交叉核对并显式标出各方分歧；
   - **段 4（多 Bot / Swarm / 记忆 / 技能路由规范）**：
     - 保留 Peer Bot vs Swarm 区分；
     - **修改子 Bot 与 Swarm 指令**：删除 `concisely`，改为：**“输出完整、结构化、带一手 URL/日期/版本号与关键摘录的研究成果；若完整报告超过 6000 字符，将完整版写入共享工作区文件或依赖 Artifact 落盘，并在摘要中给出完整目录索引与关键数据，方便主 Bot 精读核对”**；
   - **段 5（工具精确语义）**：显式说明 `fs_read` 的 `offset`（0-based 行号）、`artifact_read` 分页回读、`exec` + `exec_poll / exec_write_stdin` 后台终端接续、`skill_load`、`memory_save / memory_recall`、`bot_read_history`。

---

## 2. 模块二：信息输入保真、深度调研工具链与后台 PTY 闭环

### 2.1 现状问题（Lyon 源码实证）
- **`SpillPolicy` 截断黑洞**：`runtime/internal/middleware/tool_chain.go:L697-L711` 当输出超过 `64 KiB` 时，把输出切成 `2048 B head + 2048 B tail`（代码写死 `if half > 2048 { half = 2048 }`），并给出 `artifact_id`；但 `runtime/internal/core/tools_catalog.go` **没有任何工具能读取 `artifact_id`**。
- **`web_fetch` 抽取失真**：`runtime/internal/plugins/websearch/service.go:L502` 使用 `LyonCore-WebFetch/1.0` UA 极易被 Cloudflare/博客拦成 403；`L560-L574` 的 `StripHTML` 仅靠正则删标签，不剥导航/侧栏/页脚、剥光全部 `<a href>` 链接和标题层级；对动态 SPA 页面无浏览器降级。
- **`web_search` 退化严重**：`service.go:L100-L162` 默认 `limit=5`、`perProviderTimeout=4s`，串行命中第一个有结果的源即止，无 Key 时落到易被反爬的 DDG HTML/Bing HTML 甚至 Wikipedia。
- **后台 PTY 有头无尾**：`runtime/internal/hands/exec.go` 实现了 `PTY_ATTACH / PTY_WRITE / PTY_RESIZE`，但 `tools_catalog.go` 与 `tools_dispatch.go` 没向模型暴露任何读写后台 PTY 的工具。

### 2.2 对标依据（Grok Bot REA 实证）
- **Shell 与后台终端一等建模**：`local-exec-daemon/main.cjs` 的 `ExecServerMessage` 原生拆出 `shell_args`、`shell_stream_args`、`background_shell_spawn_args`、`write_shell_stdin_args`、`force_background_shell_args`，`ShellStream` 明确返回 `exit(code, cwd, output_location, oom_kill) / rejected / permission_denied / sandbox_unsupported / backgrounded(shell_id, pid)`；
- **动态页面渲染与引用保留**：Grok Bot 打包了 `@anysphere/sand-playwright-runtime` + `ComputerUseArgs` 应对动态 SPA/受限站点，并在前端渲染器 `chunk-CodeBlock` 支持可点击 `citation` 引用；
- **大产物按需回读**：Grok Bot 的 `SubagentAwaitComplete` 明确返回 `transcript_path` 与 `final_message`，允许父代理按路径精读长输出，而不是强塞进一个被腰斩的字符串。

### 2.3 完整修改方案

1. **重构 `SpillPolicy` + 新增一等工具 `artifact_read`**：
   - `middleware/tool_chain.go:L697`：将 `buildSpillPreview` 的默认预览提升至 **12 KiB head + 4 KiB tail**（带 `total_bytes`、`total_lines` 和明确提示：`Use artifact_read(artifact_id="...", offset_line=..., limit_lines=...) or query="..." to inspect spilled content.`）；
   - 在固定内置工具前缀新增 **`artifact_read`**（参数：`artifact_id`, `offset_line`, `limit_lines`, `query`），底层通过 `seams.ArtifactStore.GetObject` 读取并支持行切片与正则/关键词过滤，彻底消灭“盲猜溢出内容”。
2. **全面升级 `web_fetch`（`runtime/internal/plugins/websearch/service.go`）**：
   - 使用标准现代浏览器 Header 组合（Chrome UA + `Accept` + `Accept-Language` + `Accept-Encoding: gzip, deflate` 自动解压）；
   - 引入 DOM 正文抽取与 Markdown 转换（如 `codeberg.org/readeck/go-readability` 或 `go-shiori/go-readability` + `html-to-markdown`）：
     - 自动剥离 `<nav>`、`<header>`、`<footer>`、`<aside>`、广告与弹窗噪音；
     - **完整保留 `#` 标题层级、列表、表格、代码块和 `[文本](绝对URL)` 链接**；
     - 从 `<meta>` / JSON-LD 提取 `title`、`published_at`、`author`、`canonical_url` 并以结构化字段返回给模型；
   - 新增可选接口 `seams.BrowserFetcher`：当静态 `web_fetch` 遇到 `403 / 429 / JS-required 空壳（正文 < 200 字但原始 HTML > 15 KB）` 时，若部署了无头 Playwright/Chromium 侧车服务，自动升级浏览器渲染后再走同一套 Readability 清洗。
3. **全面升级 `web_search`（`runtime/internal/plugins/websearch/service.go`）**：
   - 工具 Schema 扩展：`query`、`max_results`（默认从 `5` 提到 `10`）、`time_range`（`day | week | month | year`）、`topic`（`general | news`）；
   - 单源超时从 `4s` 提升至 `8s`；当配置了多个高质源（Tavily / Brave / SearXNG）时支持**并行查询 + 按规范化 URL 去重融合**，并透传 `published_date`；
   - **禁止静默降级到 Wikipedia**：Wikipedia 仅在 `provider == "wikipedia"` 时显式启用，避免时效性调研拿到过期百科词条还以为搜成功了。
4. **补齐后台 PTY 工具闭环（`tools_catalog.go` + `tools_dispatch.go`）**：
   - 将 `exec` 工具扩展为完整生命周期或新增 `exec_pty` 工具（`action: "poll" | "write" | "kill"`, `terminal_id`, `output_offset`, `stdin_data`），直接复用 `hands/exec.go` 现有的 `PTY_ATTACH / PTY_WRITE` 与 `CancelPrecise`，并把 `exit_code / cwd_state / timed_out / backgrounded / oom_kill` 结构化返回。

---

## 3. 模块三：Agent Loop 韧性、并发流分类与智能 Compaction 重构

### 3.1 现状问题（Lyon 源码实证）
- **过度激进的 Stalled 误杀**：`runtime/internal/core/brain.go:L1544-L1546` 写死 `if turn.NoProgressStreak >= 2 { return true, "stalled: 2 consecutive rounds with no successful tool calls" }`。调研时连续遇到两个 403 网页直接把整个 Turn 判死刑。
- **步数上限硬撞墙**：`brain.go:L70, L642` 默认 `MaxStepsPerTurn = 25`，步数耗尽直接失败，没有“最后 2 步软着陆总结”机制。
- **工具并发无分类闸门**：`brain.go:L1480-L1499` 的 `executeToolBatch` 除同路径 `FileMutationQueue` 外对所有工具全并发，多个 `exec`、`bot_dispatch`、`ask_question` 同时发射存在状态竞态。
- **Compaction 把历史砍成 200 字残片**：`runtime/internal/core/context.go:L20` 定义 `compactTranscriptLineChars = 200`，`summarizeOlderHistory`（`L389-L460`）先把每条消息/工具返回截成前 100 + 后 100 字符，再限时 `12s` 总结，且总结 Prompt 只有一句话，导致压缩后丢失所有 URL、版本号、关键数据和文件路径。

### 3.2 对标依据（Grok Bot REA 实证）
- **结构化 Turn 终态诚实展示**：从 Grok Bot 渲染端 `index.eager-app` 的 `BSn` 映射表可见，它明确区分 12 种终态（`terminate_success / terminal_prose / terminate_failure / turn_limit / policy_output_error / model_transport_error / setup_error / input_execution_error / episode_timeout / cancelled / review_denied / user_denied`），且 `GrokBotAgentLiveState.is_retrying` 外显重试状态，不把临时外部网页错误当成任务致命死循环；
- **工具并发分级**（结合我们前期对 Claude Code / Codex / `deepseek-harness` 的对齐）：只读并发、路径锁串行写、独占/Shell/交互工具串行。

### 3.3 完整修改方案

1. **重构 `updateStalledCounters`（`brain.go:L1513`）**：
   - 将工具错误显式分为 `EXTERNAL_TRANSIENT`（`WEBFETCH_ERROR`、HTTP 403/404/429/5xx、`WEBSEARCH_ERROR`、`WORKSPACE_OFFLINE`）与 `LOGIC_REPEAT`（`INVALID_ARGS`、`POLICY_DENIED`、同一工具相同参数报错）；
   - `EXTERNAL_TRANSIENT` **不计入** `NoProgressStreak` 致命计数器；`NoProgressStreak` 阈值从 `2` 提升至 `5`；`SameErrorStreak`（完全相同 `tool + args + error` 摘要）维持 `3` 次拦截真死循环。
2. **步数上限提升 + 软着陆收尾（`brain.go:L70, L642`）**：
   - 默认 `MaxStepsPerTurn` 从 `25` 提升至 `40`（并允许在 `BotProfile` 中按 Bot 配置，例如深度调研 Bot 可配 `60`）；
   - 当 `stepIter == MaxStepsPerTurn - 2` 时，向本轮推理注入收尾提醒：“剩余步数仅剩 2 步，请停止继续发起新搜索/新工具，立即基于已收集的全部证据输出完整结构化结论与未核实项”；
   - 补齐对标 Grok Bot 的结构化终态码 `settlement_code`（`terminate_success / turn_limit / episode_timeout / model_transport_error / review_denied / user_denied / cancelled / stalled`）写入 `turn.failed / turn.succeeded` 事件供前端诚实渲染。
3. **工具并发流分类调度（`brain.go:L1414`）**：
   - 给每个工具定义 `ConcurrencyClass`：
     - `CLASS_READ_PARALLEL`：`fs_read / fs_tree / fs_search / artifact_read / web_search / web_fetch / tools_search / tools_describe / skill_load / memory_recall / bot_read_history` → 同批全并发（带信号量上限如 8，防打爆外网/fd）；
     - `CLASS_SCOPED_WRITE`：`fs_write / apply_patch` → 走 `FileMutationQueue` 同路径串行、不同路径并发；
     - `CLASS_EXCLUSIVE`：`exec / exec_pty / codemode_exec / swarm_spawn / swarm_wait / bot_dispatch / ask_question` → 批次内按出现顺序串行执行，避免竞态与乱序。
4. **彻底重写 Compaction 摘要器（`core/context.go:L389-L460`）**：
   - 废除 `compactTranscriptLineChars = 200`；改为按预算组装压缩输入（单条消息上限提至 `4000` 字符、单条 `tool_result` 若带 `artifact_id` 则强制保留 `artifact_id` + URL + 前 1500 字符，总压缩输入预算 `32,000` tokens）；
   - 摘要调用超时从 `12s` 提升至 `45s`；
   - 使用结构化 6 段摘要模板，强制模型无损保留：
     1. **当前目标与约束**；
     2. **已核实的关键事实与证据（必须保留原样 URL、发布日期、版本号、量化数据）**；
     3. **相关文件路径、Artifact ID 与已产生变更**；
     4. **已排除方案与失败原因（含无法访问的 URL）**；
     5. **多 Bot / Swarm 委派状态与待汇总项**；
     6. **下一步待执行动作**。

---

## 4. 模块四：多 Bot 编排与共享交付协议重构

### 4.1 现状问题（Lyon 源码实证）
- **子 Bot 成果在回调前被 4000 字符硬腰斩**：`runtime/internal/core/bot_callbacks.go:L63` 用 `trimRunesHeadTail(..., 4000)` 截断每个子 Bot 的最终报告，若子 Bot 产出一份 8000 字深度调研，中间最核心的数据对比与引用直接消失。
- **缺超时与部分完成收尾**：`bot_callbacks.go:L101-L105` 只要有 1 个子 Bot 卡在 `RUNNING` 或 `WAITING`（Needs You），主 Bot 就会无限期等下去，既不设 `deadline_ms` 也不触发部分汇总。
- **跨 Bot 通信缺少嵌套深度/收尾防循环字段**：虽然 `ControlInboxItem` 有 `HopCount`，但缺少类似 `root_parent_request_id` 与 `is_winding_down` 的跨 Bot 群体收尾信号。

### 4.2 对标依据（Grok Bot REA 实证）
- **Temporal 级任务交付与防死循环字段**：`proto.cjs` 直接观测到 `RequestGrokBotRoomMemberTurnRequest(nonce, room, member_agent_id, peers[], new_messages[], is_winding_down, deadline_ms, parent_request_id, root_parent_request_id)` 与 `DeliverGrokBotRoomMemberTurnResultRequest(..., outcome: SENT | PASS | SKIPPED | TIMEOUT | CANCELLED | ERROR)`；
- **大产物路径引用而非硬塞短文本**：`SubagentAwaitComplete(agent_id, transcript_path, tool_call_count, final_message)` 与 `AgentStoreService`（`MountedAgentStore` + `AcquireAgentStoreFileLock` + `AgentStoreConflictEvent`）让多个 Bot 通过共享存储/文件路径交换完整长文档；
- **UI 折叠聚合**：`index.eager-app` 将连续跨 Bot 通信归组为 `agent-comm-group`，避免刷屏主对话流。

### 4.3 完整修改方案

1. **双通道交付协议（彻底消除 4000 字符腰斩）**：
   - 在 `bot_dispatches` 与 `swarm_workers` 表新增 `report_artifact_id TEXT`、`shared_path TEXT`、`deadline_at TIMESTAMPTZ`、`outcome_code TEXT`（`SENT | PASS | SKIPPED | TIMEOUT | FAILED | CANCELLED`）；
   - 子 Bot 或 Swarm Worker 完成时：
     - 若完整回复超过 `2000` 字符，Runtime 自动将其**完整原文落盘为一个 `REPORT` 类型 Artifact**（并可选镜像写入账号共享云盘 `/shared/reports/<source_turn_id>/<slug>.md`）；
     - `bot_dispatches.result_summary` 截断上限从 `4000` 提升至 `16000` 字符（若仍超出，则附带 `report_artifact_id` 与 `shared_path`，并明确提示主 Bot 可用 `artifact_read` / `fs_read` 精读全量原文）。
2. **批次超时与部分完成唤醒（`bot_callbacks.go` + `reconciler.go`）**：
   - `bot_dispatch(action="spawn"|"send")` 支持可选 `timeout_sec`（默认 `600s`），写入 `bot_dispatches.deadline_at`；
   - `UnknownReconciler` 周期扫描超时未终态的 `bot_dispatches`：超时后将对应 dispatch 标记为 `TIMEOUT`（不强制杀死仍在等审批的子 Bot，或按策略取消），并立即触发 `maybeDeliverBotBatchReport` 唤醒主 Bot，汇报“2/3 已完成，1/3 超时/阻塞在 Needs You”，由主 Bot 先输出综合报告并明确标注未完成项。
3. **防循环与血缘追踪**：
   - 跨 Bot 委托链透传 `root_source_turn_id` 与 `depth`（硬上限 `max_depth = 3`），达到 `max_depth - 1` 时注入 `is_winding_down = true` 禁止继续派生新子 Bot。

---

## 5. 模块五：Skill 三层架构全面重构（全局库 + 单 Bot 绑定覆写 + 版本审批）

### 5.1 现状问题（Lyon 源码实证）
- **仅单层全局表**：`runtime/internal/gateway/handlers_resources.go:L181` 的 `skills` 表只有 `OwnerUserID`，无 `bot_skill_bindings`，无法实现“全局默认 + 单 Bot 专属 + 单 Bot 精准禁用”。
- **运行期不可见**：`core/context.go` 从未将当前 Bot 可用 Skill 清单注入上下文，`brain.load_skill` 藏在动态工具目录中，导致“装了等于没装”。
- **发布重且无版本流**：`handlePublishSkill` 要求调用方先手动上传 OSS 再填 `content_sha + artifact_uri`，无 Markdown 直接保存、无版本修订回滚、无 Bot 自主沉淀审批流。

### 5.2 对标依据（Grok Bot REA 实证）
- `proto.cjs` 与 `chunk-bot-configure-skills` / `chunk-bot-manage-skill-dialogs` 实证：
  - 三层作用域：**托管/插件级（`ManagedSkill`） + 用户全局库（`ListGrokBotUserSkills` / `"Your skills"`） + 单 Bot 绑定（`Add/Remove/ListGrokBotAgentSkills` / `MakeGrokBotAgentSkillPrivate`）**；
  - 字段包含 `environments[]`、`disabled_environments[]`、`disable_model_invocation`、`resources`；
  - 支持 `SkillRevisionAuthor (PERSON | BOT)`、`ListGrokBotSkillRevisions`、`RevertGrokBotSkill`；团队 Bot 提出的新增/修改/删除 Skill 进入待人审阅的 `Learning` 队列（`Approve / Reject / Review in chat`）。

### 5.3 完整修改方案

1. **数据库迁移（`0005_skills_and_mcp_v2.sql` — Skill 部分）**：
   ```sql
   ALTER TABLE skills
     ADD COLUMN IF NOT EXISTS slug TEXT,
     ADD COLUMN IF NOT EXISTS description TEXT NOT NULL DEFAULT '',
     ADD COLUMN IF NOT EXISTS body_md TEXT NOT NULL DEFAULT '',
     ADD COLUMN IF NOT EXISTS default_global BOOLEAN NOT NULL DEFAULT FALSE,
     ADD COLUMN IF NOT EXISTS environments TEXT[] NOT NULL DEFAULT ARRAY['CLOUD','LOCAL'],
     ADD COLUMN IF NOT EXISTS disable_model_invocation BOOLEAN NOT NULL DEFAULT FALSE,
     ADD COLUMN IF NOT EXISTS source TEXT NOT NULL DEFAULT 'USER', -- SYSTEM | USER | BOT_DRAFT | GIT
     ADD COLUMN IF NOT EXISTS status TEXT NOT NULL DEFAULT 'ACTIVE', -- ACTIVE | DRAFT | ARCHIVED
     ADD COLUMN IF NOT EXISTS updated_at TIMESTAMPTZ NOT NULL DEFAULT now();

   CREATE TABLE IF NOT EXISTS skill_revisions (
     skill_id     TEXT NOT NULL REFERENCES skills(skill_id) ON DELETE CASCADE,
     revision     INT  NOT NULL,
     author_kind  TEXT NOT NULL, -- PERSON | BOT
     author_id    TEXT NOT NULL DEFAULT '',
     description  TEXT NOT NULL DEFAULT '',
     body_md      TEXT NOT NULL,
     content_sha  TEXT NOT NULL,
     created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
     PRIMARY KEY (skill_id, revision)
   );

   CREATE TABLE IF NOT EXISTS bot_skill_bindings (
     user_id        TEXT NOT NULL,
     bot_id         TEXT NOT NULL REFERENCES bots(bot_id) ON DELETE CASCADE,
     skill_id       TEXT NOT NULL REFERENCES skills(skill_id) ON DELETE CASCADE,
     mode           TEXT NOT NULL DEFAULT 'ATTACHED', -- ATTACHED | PINNED_ALWAYS | DISABLED
     pinned_rev     INT,
     updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
     PRIMARY KEY (bot_id, skill_id)
   );
   ```
2. **Effective Skills 计算公式与运行期生效**：
   - `EffectiveSkills(user, bot, env)` = `{ s ∈ ActiveSkills(user) | env ∈ s.environments ∧ ((s.default_global ∧ binding != DISABLED) ∨ binding ∈ {ATTACHED, PINNED_ALWAYS}) }`；
   - **注入策略**：
     - `PINNED_ALWAYS` 技能的完整精简指令直接内联进该 Bot 的 `<runtime_context>`；
     - `ATTACHED` / 全局默认技能仅将 `slug + name + description` 轻量目录注入 `<runtime_context>`（`disable_model_invocation=true` 仅允许用户 `/skill` 显式唤起，不给模型自动触发）；
   - **一等工具**：提供清晰可见的 `skill_load(slug_or_name)`（返回 `body_md` 与附带资源路径）与 `skill_propose(name, description, body_md, scope)`（Bot 总结出的新 Skill 以 `DRAFT` 落库并弹出 Needs You 审批卡，人类 `Approve` 后生效并写 `skill_revisions`）。
3. **API 与 CLI 闭环**：
   - `POST /v1/skills` 支持直接提交 `name + description + body_md + default_global`（不再强制先走 OSS 预签名）；
   - `PUT /v1/bots/{bid}/skills/{sid}` 支持设置 `ATTACHED | PINNED_ALWAYS | DISABLED`；
   - `GET /v1/skills/{sid}/revisions` 与 `POST /v1/skills/{sid}/revert` 支持版本回滚；
   - `lyonex skill install <path|git|md> [--global | --bot @slug]` 一键安装。

---

## 6. 模块六：MCP 三维架构全面重构（Scope × Placement × 常驻连接池）

### 6.1 现状问题（Lyon 源码实证）
- **Remote HTTP/SSE MCP 压根无法调用**：`handlers_resources.go:L357` 把远端 MCP 绑定死在 `SESSION` 级，而 `tools_dispatch.go:L1827-L1855` 的 `execDynamicMCPTool` **根本没实现 HTTP/SSE MCP Client**，反而把所有动态工具一股脑发给 `ws-daemon` 的 `McpProxy`（而 `ws-daemon` 只认根目录 `.mcp.json` stdio Server）。
- **本地 stdio MCP 每次调用都冷启动 + 强杀**：`runtime/internal/hands/mcpwatch.go:L311-L333` 每调一次工具就 `exec.Command` 拉起进程、`initialize` 握手、跑一次 `tools/call` 然后 `SIGKILL` 杀掉——导致延迟 2–5 秒且**所有有状态 MCP（Playwright 浏览器、数据库长连接、调试器会话）完全失效**。
- **真实工具列表与 Schema 从未入目录**：`hands/mcpwatch.go:L126` 只上报了 `{"transport":"stdio","command":"..."}`；`tools_dispatch.go:L724` 对 `mcp_bindings` 只填了空壳 `{"type":"object"}`，模型看不到子工具名与参数。
- **缺少全局/单 Bot 覆盖、运行位置路由与工具级权限**。

### 6.2 对标依据（Grok Bot REA 实证）
- `proto.cjs` 与 `chunk-custom-mcp-form` 实证：
  - **三维模型**：`Scope`（User 全局 / Team / Agent 单 Bot 专属 `Get/SetGrokBotAgentCustomMcp`）× **`McpPlacement`（`SERVER` 云端 / `CLIENT` 本机 / `UNDECIDED`）** × **工具级管控**（`mcpDisabledToolsByServerId`、`customInstructionsByServerId`、`Get/SetGrokBotMcpToolPermissions`）；
  - **自动防呆路由**：`localhost / 127.0.0.1 / [::1]` 强制走本机 Desktop (`CLIENT` / `desktopMcpOp`)，公网 HTTPS Server 走云端 (`SERVER`)；
  - 支持 `McpPlacementProbe` 连通性探测、OAuth 认证与 `RespondToMcpElicitation` 交互询问。

### 6.3 完整修改方案

1. **数据库迁移（`0005_skills_and_mcp_v2.sql` — MCP 部分）**：
   ```sql
   CREATE TABLE IF NOT EXISTS mcp_servers (
     server_id           TEXT PRIMARY KEY,
     user_id             TEXT NOT NULL,
     name                TEXT NOT NULL,
     scope_default       TEXT NOT NULL DEFAULT 'GLOBAL', -- GLOBAL | OPT_IN
     transport           TEXT NOT NULL, -- STDIO | STREAMABLE_HTTP | HTTP_SSE
     placement           TEXT NOT NULL DEFAULT 'AUTO', -- AUTO | CLOUD_GATEWAY | CLOUD_WORKSPACE | LOCAL_DAEMON
     endpoint_url        TEXT NOT NULL DEFAULT '',
     command_json        JSONB NOT NULL DEFAULT '{}'::jsonb, -- {command, args, cwd, env_keys}
     headers_json        JSONB NOT NULL DEFAULT '{}'::jsonb, -- 非敏感静态头
     secret_ref          TEXT NOT NULL DEFAULT '', -- 密文凭据引用（永不落工作区）
     custom_instructions TEXT NOT NULL DEFAULT '',
     config_sha256       TEXT NOT NULL DEFAULT '',
     enabled             BOOLEAN NOT NULL DEFAULT TRUE,
     created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
     updated_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
     UNIQUE (user_id, name)
   );

   CREATE TABLE IF NOT EXISTS bot_mcp_bindings (
     user_id               TEXT NOT NULL,
     bot_id                TEXT NOT NULL REFERENCES bots(bot_id) ON DELETE CASCADE,
     server_id             TEXT NOT NULL REFERENCES mcp_servers(server_id) ON DELETE CASCADE,
     enabled               BOOLEAN NOT NULL DEFAULT TRUE,
     placement_override    TEXT, -- 可覆盖默认 placement
     disabled_tools        TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[],
     tool_permissions_json JSONB NOT NULL DEFAULT '{}'::jsonb, -- {"tool_name": "ALLOW"|"ASK"|"DENY"}
     updated_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
     PRIMARY KEY (bot_id, server_id)
   );

   CREATE TABLE IF NOT EXISTS mcp_tool_cache (
     server_id         TEXT NOT NULL REFERENCES mcp_servers(server_id) ON DELETE CASCADE,
     tool_name         TEXT NOT NULL,
     description       TEXT NOT NULL DEFAULT '',
     input_schema_json JSONB NOT NULL DEFAULT '{}'::jsonb,
     annotations_json  JSONB NOT NULL DEFAULT '{}'::jsonb, -- readOnlyHint / destructiveHint
     fetched_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
     PRIMARY KEY (server_id, tool_name)
   );
   ```
2. **自动 Placement 决策器**：
   - `STDIO` → 只能路由到 `LOCAL_DAEMON` 或 `CLOUD_WORKSPACE`（绝不在 Control Plane 跑任意本地命令）；
   - `STREAMABLE_HTTP / HTTP_SSE` 且 host 为 `localhost / 127.0.0.1 / ::1` → 自动路由到 **`LOCAL_DAEMON`**（经本机 `ws-daemon` 代理访问本机端口）；
   - `STREAMABLE_HTTP / HTTP_SSE` 且 host 为公网/内网可达地址 → 默认路由到 **`CLOUD_GATEWAY`**（Control Plane 侧直连并注入 `secret_ref` 凭据）。
3. **补齐 Control Plane 原生 HTTP/SSE MCP Client（`runtime/internal/plugins/mcpclient/`）**：
   - 完整实现 MCP `2024-11-05` / Streamable HTTP 与 Legacy HTTP+SSE 客户端（`initialize`、`tools/list`、`tools/call`、`notifications/tools/list_changed`），带 SSRF 防护（复用 `websearch/ssrf.go`）与超时/重试控制；
   - 绑定或启用 Server 时立即执行 `tools/list` 写入 `mcp_tool_cache`。
4. **重写 `ws-daemon` 的 `hands/mcpwatch.go` 为「常驻 MCP Session 连接池」**：
   - 废除每次调用 `exec.Command + SIGKILL` 的一次性模式；
   - 引入 `McpSessionPool`：按 `(server_name, worktree_scope)` 维持常驻 stdio 子进程（以及本机 `localhost` HTTP 代理会话）；支持 JSON-RPC 请求 ID 复用、并发安全串行/多路复用、空闲 TTL（如 15 分钟）自动回收、子进程崩溃自动拉起重新握手；
   - `.mcp.json` 获信任后或常驻会话建立时，主动执行 `tools/list` 并将**完整工具名 + 描述 + `inputSchema`** 随 `McpCatalogEvt` 上报给 Control Plane，彻底取代原先只有 `command` 名字的空壳目录。
5. **动态发现与权限闭环（`tools_dispatch.go` + `policy.go`）**：
   - `loadDynamicToolCatalog` 按当前 `bot_id` 合并 `EffectiveMcpServers` 的真实 `mcp_tool_cache`（自动过滤 `disabled_tools`）；
   - 工具命名规范化为 `mcp.<server_name>.<tool_name>`，`execDynamicMCPTool` 先查 `bot_mcp_bindings.tool_permissions_json`（结合 MCP `readOnlyHint/destructiveHint` 注解决定 `ALLOW / ASK / DENY`），再按 `effective_placement` 精准派发到 `CLOUD_GATEWAY` 或对应 `LOCAL_DAEMON / CLOUD_WORKSPACE`。

---

## 7. 模块七：本地手层 `ws-daemon` 全面升级（常驻化 + 跨平台 + 安全闭环）

### 7.1 现状问题（Lyon 源码实证）
- **绑定 CLI 生命周期**：`harness/internal/cli/local_daemon.go:L127-L263` 把 `ws-daemon` 当成 CLI 的子进程拉起，退出 CLI 就 `SIGTERM` 杀掉，后台 Bot/定时任务无法访问本机。
- **纯 Unix 硬编码，Windows 不可用**：`local_daemon.go:L128,L251`、`hands/exec.go:L292,L391,L443`、`hands/mcpwatch.go:L315,L331` 直接调用 `syscall.SysProcAttr{Setpgid/Setsid}`、`syscall.Kill(-pid)` 且 `tools_dispatch.go:L543` 硬编码 `sh -c`。
- **明文传输与纯内存审批账本**：`hands/daemon.go:L887` 写死 `insecure.NewCredentials()`；`hands/shellcheck.go:L465` 的 `ApprovalLedger` 纯内存重启即清空，且无撤销机制与常驻授权分级。
- **子进程环境变量未隔离**：`hands/exec.go:L236` 的 `buildExecEnv` 直接 `os.Environ()` 继承宿主机全部环境变量（包括用户本机 `~/.env` 里的所有云/AI API Key）。
- **单条双向流抗休眠/切网能力偏弱**：笔记本合盖休眠后长流易半开卡死。

### 7.2 对标依据（Grok Bot REA 实证）
- `local-exec-daemon/main.cjs` 实证：
  - **独立常驻守护进程**：通过 `local-exec-supervisor.json`、`local-exec-update-lease.json`、`local-exec-daemon-connection.json` 管理保活与升级租约，不随单个 UI 窗口退出；
  - **抗断流协议**：`WatchGrokBotUserComputerRequests`（轻量信号 + `presence_token`）+ `PollGrokBotUserComputerRequests(ack_ids[])`（显式确认队列拉取）+ `SubmitGrokBotUserComputerResponses` + 优雅下线 `WithdrawGrokBotUserComputerPresence`；
  - **持久化审批账本与分级授权**：本地原子落盘 `spentSendsPath` + `retirementsPath`，支持云端下发 `retire_approval` 撤销，区分 `authorized_by_standing`（常驻规则）与 `authorized_by_approval`（单次审批）；
  - **完整跨平台与沙盒策略**：Windows/macOS/Linux 原生运行（含 `SandboxPolicy` 网络与路径限制、`adminCommandDenylist`）。

### 7.3 完整修改方案

1. **常驻守护进程模式（`lyonex daemon` + `ws-daemon`）**：
   - 将 `ws-daemon` 升级为可独立后台运行的本机服务：`lyonex daemon start / stop / status / logs`，在 `~/.lyon/daemon/` 写入 `supervisor.json`（PID、workspace_id、root、tunnel_url、版本）与轮转日志；
   - `lyonex` CLI 启动时自动检测本机常驻 `ws-daemon` 是否在线并复用，退出 CLI **不再杀死**本机手（仅在显式 `--ephemeral-daemon` 时沿用旧行为）。
2. **协议抗断流增强（`tunnel.proto` + `hands/daemon.go` + `tunnel/hub.go`）**：
   - 增加 `WithdrawPresence` 优雅下线帧与带 `ack_step_ids[]` 的重连同步握手（`Hello` 携带 `presence_token` 与 `last_acked_step_ids`）；
   - gRPC 客户端配置 Keepalive 参数（`Time: 15s, Timeout: 5s, PermitWithoutStream: true`）快速探测 NAT/休眠半开连接，断线重连后对 `RUNNING` 步骤通过 `QueryStep` 无损接续。
3. **完整跨平台拆分（`*_unix.go` / `*_windows.go`）**：
   - 将进程组管理、PTY/ConPTY、信号终止、Holder 通信全部抽离到平台文件：
     - **Unix (`linux/darwin`)**：保留 `Setpgid / Setsid / Unix Domain Socket / sh -c`；
     - **Windows**：使用 Windows **Job Object**（`CREATE_NEW_PROCESS_GROUP` + `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`）精确终止整棵子进程树、Named Pipe (`\\.\pipe\lyon-pty-<id>`) 替代 Unix Socket、支持 `pwsh / powershell.exe / cmd.exe`；
     - `hands/shellcheck.go` 扩展 Windows/PowerShell 危险命令检测（`Remove-Item -Recurse -Force`、`Format-Volume`、`Invoke-Expression / iex`、`Invoke-WebRequest | iex` 等）。
4. **安全三件套加固**：
   - **TLS 强制化**：`hands/daemon.go:L887` 默认使用系统根证书 TLS（支持 `--ca-cert` 自定义企业 CA），仅在显式 `--insecure-dev`（且仅限 loopback）时允许明文；
   - **持久化审批账本 + 撤销帧**：`ApprovalLedger` 改为持久化至 `stateDir/approvals.json`（采用临时文件 + `fsync` + `rename` 原子写），在 `tunnel.proto` 新增 `RetireApprovalReq(approval_id)` 帧；支持常驻细粒度规则（`standing_rules`，按命令前缀+路径范围而非粗粒度全开 `exec`）；
   - **环境变量最小化 + 可选进程沙盒**：`buildExecEnv` 改为安全基础环境变量白名单（`PATH / HOME / USER / LANG / TERM / TMPDIR / GOPATH / GOROOT` 等）+ 显式剥离匹配 `*_API_KEY / *_SECRET / *_TOKEN / AWS_* / OPENAI_* / ANTHROPIC_*` 的宿主机变量；Linux/macOS 增加可选 `bwrap` / `sandbox-exec` 包装器开关（配合 `SandboxPolicy` 限制写路径与网络出口）。

---

## 8. 文件级改动总清单（File-by-File Change Matrix）

| 模块 | 涉及文件（`HoeTee/lyon` 仓库相对路径） | 核心变更 |
|---|---|---|
| **M1 上下文与 Prompt** | `runtime/internal/seams/seams.go`<br>`runtime/internal/core/context.go`<br>`runtime/internal/plugins/llm/openai/adapter.go`<br>`runtime/internal/core/tools_brain.go` | `ChatMessage` 补齐 `ReasoningContent/Source`；消灭尾部 `role:system`；合并 `<runtime_context>`（含日期 + BOT/USER 记忆 + Skills/MCP 索引）；重写 5 段式 System Prompt；去除子 Bot `concisely` 限制 |
| **M2 工具与调研** | `runtime/internal/middleware/tool_chain.go`<br>`runtime/internal/core/tools_catalog.go`<br>`runtime/internal/core/tools_dispatch.go`<br>`runtime/internal/plugins/websearch/service.go`<br>`runtime/internal/plugins/websearch/readability.go` (新增) | `SpillPolicy` 预览提至 12+4 KiB；新增 `artifact_read` 与 `exec_pty` 工具；`web_fetch` 改 Readability + Markdown + 浏览器 UA + 可选 Headless 降级；`web_search` 扩参、多源聚合、取消静默落 Wikipedia |
| **M3 Loop 与压缩** | `runtime/internal/core/brain.go`<br>`runtime/internal/core/context.go`<br>`runtime/internal/core/statemachine.go` | `updateStalledCounters` 区分外部瞬时错误与逻辑死循环；`MaxStepsPerTurn=40` + 倒数 2 步软着陆；`executeToolBatch` 实施 3 级并发流分类；结构化 6 段 Compaction（取消 200 字砍断，45s 超时） |
| **M4 多 Bot 交付** | `runtime/internal/core/bot_callbacks.go`<br>`runtime/internal/core/reconciler.go`<br>`runtime/internal/core/tools_dispatch.go`<br>`runtime/internal/core/coalescer.go` | 子 Bot/Swarm 长报告自动落盘 `REPORT` Artifact + 16K 摘要；`bot_dispatches` 增加 `deadline_at / outcome_code / report_artifact_id`；超时部分完成唤醒；嵌套深度与 `is_winding_down` 护栏 |
| **M5 Skill 三层** | `runtime/migrations/0005_skills_and_mcp_v2.sql` (新增)<br>`runtime/internal/seams/repo.go`<br>`runtime/internal/plugins/store/pg/repo_methods.go`<br>`runtime/internal/plugins/store/memory/store.go`<br>`runtime/internal/gateway/handlers_resources.go`<br>`runtime/internal/core/tools_brain.go` | `skills` 扩展正文/全局默认/环境过滤；新增 `skill_revisions` 与 `bot_skill_bindings`；`EffectiveSkills` 索引注入上下文；一等 `skill_load` + `skill_propose` 审批闭环 |
| **M6 MCP 三维** | `runtime/migrations/0005_skills_and_mcp_v2.sql`<br>`runtime/internal/plugins/mcpclient/` (新增)<br>`runtime/internal/hands/mcpwatch.go`<br>`runtime/internal/core/tools_dispatch.go`<br>`runtime/internal/core/policy.go`<br>`runtime/internal/gateway/handlers_resources.go` | 新增 `mcp_servers / bot_mcp_bindings / mcp_tool_cache`；Control Plane 实现 Streamable HTTP/SSE Client；`ws-daemon` 重写为常驻 MCP 连接池并主动拉 `tools/list`；按 `Scope × Placement × Per-Tool Permission` 三路路由 |
| **M7 本地手层** | `runtime/api/proto/handsv1/tunnel.proto`<br>`runtime/internal/hands/daemon.go`<br>`runtime/internal/hands/exec_unix.go` / `exec_windows.go` (拆分)<br>`runtime/internal/hands/holder_unix.go` / `holder_windows.go` (拆分)<br>`runtime/internal/hands/shellcheck.go`<br>`harness/internal/cli/local_daemon.go` | `ws-daemon` 常驻化与 `lyonex daemon` 命令；gRPC Keepalive + TLS + `WithdrawPresence` + `RetireApproval`；Windows Job Object / Named Pipe / PowerShell 适配；`ApprovalLedger` 原子落盘；`buildExecEnv` 白名单隔离 |

---

## 9. 分阶段实施路线与量化验收标准

### 9.1 推荐 4 阶段落地顺序（每阶段均可独立合并验证）
1. **Phase 1（质量立竿见影 · 3–5 天）**：完成 **模块 1 + 模块 2 + 模块 3** —— 解决 90% 的生成、调研、总结效果差问题。
2. **Phase 2（多 Bot 深度协同 · 2–3 天）**：完成 **模块 4** —— 打通长报告 Artifact 交付、超时部分汇总与防循环。
3. **Phase 3（Skill & MCP 生态重构 · 4–6 天）**：完成 **模块 5 + 模块 6** —— 落地 `0005` 迁移、三层 Skill、三维 MCP + HTTP Client + 常驻 stdio 连接池。
4. **Phase 4（本地手工业化 · 3–5 天）**：完成 **模块 7** —— 常驻 `ws-daemon`、Windows/Unix 跨平台、TLS、持久化审批账本与 env 隔离。

### 9.2 端到端量化验收基准（对应 `grok-bot-client-investigation.md` E1–E6）

| 验收实验 | 验收红线指标（全部通过才算完成） |
|---|---|
| **E1 多 Bot 深度调研 + 自动汇总** | 3 个独立 Bot 并行调研 Anthropic 一周动态：单 Bot 至少调用 3 次 `web_search` + 3 次 `web_fetch` 精读正文；最终汇总含 ≥ 8 条可验证一手原文 URL、具体日期/版本号；**0 处因 4000 字截断或 2 KB Spill 丢失核心正文** |
| **E2 单 Bot 内部 Swarm** | 不污染左侧栏；3 个工兵并行读/搜完成后一次性唤醒汇总，无重复触发 |
| **E3 长对话 Compaction 压测** | 触发 85% 自动压缩后，追问早期回合的 URL、版本号与 `artifact_id`，召回准确率 ≥ 95%（不再因 200 字截断失忆） |
| **E4 网页 403/失败容错** | 故意投喂 2 个返回 403 的链接 + 2 个正常链接：Turn **不被 `NoProgressStreak` 误杀**，模型自动换源并诚实列出已核实与未能访问链接 |
| **E5 Skill 与 MCP 分层验证** | ① 安装 1 个全局 Skill + 1 个仅 `@security` 可见的 Skill，验证 `@main` 看不到后者且单 Bot 可禁用全局 Skill；② 绑定 1 个远端 HTTP MCP（走 `CLOUD_GATEWAY`）与 1 个本机有状态 stdio/localhost MCP（走 `LOCAL_DAEMON`），连续调用 5 次确认**复用同一常驻进程**且 `tools_describe` 返回真实 `inputSchema` |
| **E6 本地手常驻与跨平台** | Windows & Linux/macOS 均可编译运行 `ws-daemon`；退出 `lyonex` CLI 后本机手保持在线；休眠/断网恢复 10s 内自动重连；`exec` 子进程 `env` 中不包含宿主机 `OPENAI_API_KEY` 等敏感变量；`ApprovalLedger` 重启后仍拒绝重放已消费 `approval_id` |
