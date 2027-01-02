# Lyon 系统架构设计与项目修改计划（DESIGN.md）

> **状态**：定稿权威真源（取代原 `docs/` 下全部 v1–v6 历史规划文档）  
> **架构决策记录**：见 [adr/README.md](./adr/README.md)（ADR-0001 ~ ADR-0014）
> **对外唯一协议契约**：[contracts/v1/openapi.yaml](./contracts/v1/openapi.yaml)  
> **基准代码**：`feat/grok-bot-runtime` · CLI/基础工具基线 `king-ly01/lyon-business@53ce674`（v0.23.0）

---

## 1. 系统定位与三端解耦红线（手脑分离）

Lyon 是**完整产品（非 MVP）**，严格划分为互不越界的三端：

```text
┌────────────────────────────────────────────────────────────────────────┐
│ Harness（壳）：lyonbruv CLI/TUI（Go）· Web · Desktop · Skydive          │
│   职责：UI 渲染、用户输入、本机外设采集（剪贴板/麦克风/Freefall 桥接）    │
│   红线：零明文 LLM Key · 零第二套本地权威状态 · 禁止直连 runtime/internal │
└──────────────────────────────────┬─────────────────────────────────────┘
                                   │ 唯一协议：contracts/v1/openapi.yaml + 双平面 SSE
┌──────────────────────────────────▼─────────────────────────────────────┐
│ Brain（脑）：platform/（TypeScript, Node 24+ + @deepseek-ai/cordis）     │
│   职责：唯一会话/任务/租约/工具快照/审批/插件编排/审计权威（无状态可扩）   │
│   TS 核心插件：agent 循环 · 7 状态任务机 + Lease + EffectSandwich        │
│               每步工具快照与溯源 · 策略与审批闸门 · Go 插件加载器         │
└───────────────┬──────────────────────────────────────────┬─────────────┘
                │ 本机 NDJSON JSON-RPC (sdk/pluginv1)      │ handsv1 gRPC 隧道
┌───────────────▼────────────────────────┐  ┌──────────────▼─────────────┐
│ Go 业务插件（plugins/*，独立进程）       │  │ Hands（手）：ws-daemon（Go）│
│   模型路由与适配 · Freefall · 云电脑调度 │  │   跑在云电脑或用户本机      │
│   MCP & OAuth · 浏览器 · 消息渠道       │  │   唯一接触文件/Git/Shell/  │
│   密钥与出网代理 · 存储与观测 · 用户插件  │  │   沙箱的执行面（空载 ~15MB）│
└────────────────────────────────────────┘  └────────────────────────────┘
```

---

## 2. 仓库文件夹责任区（Folder-Bounded Ownership）

借鉴 Grok Android 工程秩序（见 [ADR-0006](./adr/0006-folder-bounded-agent-workflow.md)），仓库按文件夹划清 5 个边界，并行开发时使用临时 `git worktree` 隔离，跨区变更必须走公共契约，禁止跨目录顺手修改：

| 责任区 | 目录范围 | 职责与边界 |
| :--- | :--- | :--- |
| **区 1：契约与 SDK** | `contracts/v1/`、`sdk/` | OpenAPI `/v1` 铁契约与零外依 Go `sdk/pluginv1`（只增不破，冻结后下游全并行） |
| **区 2：TS 平台核心** | `platform/` | `@deepseek-ai/cordis` 内核、Go 插件加载器、工具快照与溯源、状态机与租约、`/v1` 网关 |
| **区 3：Go 插件工厂** | `plugins/*` | 每个插件独立子目录与 `go.mod`，基于 `sdk/pluginv1` 编译静态二进制（严禁打入 `GOCACHE`） |
| **区 4：端侧 CLI 与 Hands** | `harness/`、`ws-daemon` | `lyonbruv` 1:1 对齐 `lyon-business` `/` 指令 + `/freefall` 桥接；`ws-daemon` 沙箱执行面 |
| **区 5：运维、容量与部署** | `deploy/`、`scripts/`、`100.99.32.117` | 空闲回收修复、压测工具、v2rayN 出网代理、K8s / Helm 部署与可观测性 |

> 现有 `runtime/`（Go 单体核心，约 8.1 万行）在迁移期继续在线提供服务，不一次性硬切，按 M0–M4 逐模块迁移至 `platform/` + `plugins/*` 后再下线旧 Go Brain 与网关。

---

## 3. 核心子系统设计

### 3.1 TS Cordis 核心 + Go 插件宿主（[ADR-0001](./adr/0001-ts-cordis-core-with-go-plugins.md)）
- **内核**：直接依赖 `@deepseek-ai/cordis`（MIT），负责 Fiber 生命周期、服务依赖图、LIFO 自动清理栈与多租户作用域（`global` / `user:<id>`）。
- **Go 插件协议（`sdk/pluginv1`）**：纯标准库 NDJSON JSON-RPC 2.0 over stdio/UDS，提供 `plugin.handshake`、`plugin.health`、`tool.invoke`、`command.invoke`、`plugin.drain`、`plugin.shutdown`。
- **零停机热升级**：启动并握手新版本二进制 → 原子切换 Cordis Fiber 与活跃槽位 → 对旧进程执行 `plugin.drain` 等全部在途调用完成后再退出旧进程；新版本握手失败时旧版本不受任何影响。
- **进程放置**：官方 Go 插件 `shared`（多用户共用进程，调用带用户身份）；用户上传插件 `tenant`（每用户独立沙箱容器，冷启动空闲休眠）；密钥均不落插件，由出网代理插件在出口注入。

### 3.2 模型基础工具 vs 人类 `/` 指令（[ADR-0002](./adr/0002-brain-hands-harness-slash-routing.md)、[ADR-0003](./adr/0003-native-tool-snapshots-and-minimal-memory.md)）
- **模型基础工具（Tools，占上下文）**：
  - 沿用 `king-ly01/lyon-business@53ce674` 的 **27 个精简实用基础工具**（文件/补丁/Office/看图 10、Shell/后台任务 3、桌面感知 3、联网/浏览器 3、待办/技能/提问/轻量 `remember`+`recall_memory` 6、子 Agent `delegate`+`orchestrate` 2）。
  - **不额外建设重型三路融合向量记忆库引擎**，不新增额外 Embedding 模型依赖。
  - **淘汰 `tools_search`、`tools_describe`、`plugin_invoke`**：每步推理前按当前 Cordis 状态生成不可变 `ToolSnapshot`（内置工具固定在前，在线 Go 插件工具按 `插件__工具` 排序在后以稳住 Prompt Cache）；每次调用写入完整溯源记录（`snapshot_id`、`fiber_uid`、`plugin_id/version/sha256`、`realm`、`policy_applied`、`caller_chain`、`args_digest`、`result_digest`）。
- **人类 `/` 指令（Slash Commands，不进模型 Tool Schema）**：
  - CLI 只对齐 **`king-ly01/lyon-business@53ce674` 的全部 `/` 指令 + 新增 `/freefall`（`/ff`）**。
  - 按手脑分离归属分为四类路由：
    1. **`LOCAL_UI`（Harness 本地直办）**：`/help`(`/?`)、`/exit`(`quit`,`/q`)、`/clear`（**只清屏、保留会话**）、`/theme`、`/density`、`/language`(`lang`)、`/verbose`、`/copy`、`/copy-mode`、`/export`、`/update`；
    2. **`LOCAL_BRIDGE`（本机外设采集 → `/v1`）**：`/freefall`(`ff`)、`/voice`（`Alt+V`）、`/desktop`；
    3. **`BRAIN`（Harness 薄壳 → `/v1` → Brain）**：`/new`、`/sessions`(`list`)、`/resume`、`/fork`、`/rename`、`/compact`、`/handoff`、`/pin`、`/unpin`、`/btw`、`/timeline`、`/context`、`/usage`、`/status`、`/models`(`model`)、`/effort`、`/thinking`(`think`)、`/mode`、`/boost`、`/connect`（凭据托管服务端，本地零密钥）、`/permissions`(`perm`)、`/trust`、`/memory`、`/remember`、`/forget`、`/skills`(`skill`)、`/mcps`(`mcp`)、`/plugins`(`market`)、`/hooks`、`/agents`(`bot`)、`/swarm`、`/workflow`、`/review`、`/<技能名>`；
    4. **`HANDS`（Harness → `/v1` → Brain 鉴权/只读不唤醒 → `ws-daemon`）**：`/diff`、`/cd`、`/add-dir`、`/worktrees`(`worktree`)、`/undo`、`/redo`、`/tasks`、`/sandbox`；
    5. **`AGGREGATE`（三端聚合诊断）**：`/doctor`。
  - 菜单恢复模糊匹配 + 每页 6 项分页（`[1-6/N]`），支持通过 `GET /v1/capabilities` 动态加载插件声明的 `/` 指令；两次 `Ctrl+C` 退出；补齐 `WT_SESSION` 真彩色、13 色色板与 12 语种提示。

### 3.3 `lyon/freefall` Go 插件（[ADR-0004](./adr/0004-freefall-voice-and-desktop-plugin.md)）
- 对接开源 `walidboulanouar/freefall`（MIT），作为首个官方 Go 插件样板（`plugins/freefall/`）。
- **`/freefall`（`/ff`）指令**：支持 `status`、`live`（全双工免提语音听写，口令打断触发 `STEER`/`stop`）、`mode [dry-run|background|drive|guide]`（`drive` 强制二次确认审批）、`observe`、`run <task>`、`connect [ws://...]`、`stop`（等价双击 `Esc` 急停）、`doctor`。
- **工具隔离**：用户仅用语音听写时（`exposeTools: false`），**模型工具列表零新增**；仅当显式开启桌面控屏且本机 Freefall 在线时，才在当步快照暴露 `lyon__freefall__observe`/`run_task`/`act`/`stop`。

### 3.4 可靠性、云电脑冷启动与容量目标（[ADR-0005](./adr/0005-lease-fencing-and-cold-start-workspaces.md)）
- **防脑裂底线**：保留 `LeaseGuard` + 单调递增 `LeaseEpoch` 围栏令牌（涵盖 DB 写入与 `ws-daemon`）、7 状态任务机、`EffectSandwich`（含 `UNKNOWN` 对账）、只追加事件流；领取任务改 **Redis 唤醒为主 + PG 租约落锁**。
- **云电脑冷启动与 DSec 加固**：
  - 6 状态（未创建 / 启动中 / 运行中 / 休眠 / 归档 / 失败）；休眠文件写回 COS/S3（忽略 `node_modules`/`.venv`/`target/`）后删容器并吊销凭证（0 CPU/内存/本地盘）；
  - 只读操作（查状态、列/读文件、`/diff`）直读对象存储不唤醒；打开会话/发消息并行首轮 LLM/定时任务前 1 分钟提前触发冷启动；公共空白池默认 `0`；
  - DSec 越权防护：限制命令总输出字节数；禁止 agent 访问 `ws-daemon` 接口/配置/日志；单云电脑独立出网白名单；子任务权限/预算严格 ≤ 父任务；高危命令放一次性沙箱即焚。
- **容量与网络**：
  - `100.99.32.117`（20 核 / 31 GB / 可用 ~19.8 GB）：目标 **100 个 Agent 同时执行文件类工作**；Pod 预留 `250m/512Mi → 100m/128Mi`（实测空闲 ~15 MB）；准入上限：执行 Agent `100`（超出排队）、云电脑 `100`、重负载名额 `16`；通过用户提供的 **v2rayN** 代理打通 GitHub / Docker Hub 与国外模型出网；
  - 扩展到 **1 万在线**（约 10% 同时执行）：TS 核心无状态扩缩、PgBouncer、`events` 表分区 + 只读副本、Redis 集群、多模型账号池。

---

## 4. 完整项目修改计划（分阶段不停服执行）

> **执行模式**：按文件夹划区 + 临时 `git worktree` 并行 + 硬门禁脚本自动拦截 + 真实环境闭环验证（非 Mock）；特例授权在全部硬门禁与 AI Review 通过后自动合并 PR。

### Phase 0：秩序底座与硬门禁（先立护栏）
- **范围**：`DESIGN.md`、`adr/`、`AGENTS.md`（精简 1 页）、`scripts/verify-guardrails.sh`。
- **交付**：
  1. 文档清理完成（根目录 `DESIGN.md` + `adr/0001–0006`，移除 `docs/` 下 13 份过时冗余文档与 `docs.tar.gz`）；
  2. 固化自动化硬门禁 `scripts/verify-guardrails.sh`：目录边界检查、手脑分离检查（`harness/` 零 `runtime/internal`、零明文 LLM Key、零 raw `git`）、工具纯净 Parity 测试（27 基础工具 + 零 `plugin_invoke`）、`lyon-business` `/` 指令 Parity 测试、Go 插件零 `GOCACHE` 校验。
- **验收**：`scripts/verify-guardrails.sh` 在真实违规样本上必红、在合规基线上全绿。

### Phase 1（M0）：`100.99.32.117` 容量止血、代理打通与压测基线
- **范围**：`runtime/internal/hands/`（回收 bug）、`runtime/deploy/`、`scripts/` 压测工具、`100.99.32.117`。
- **交付**：
  1. 接入用户提供的 `v2rayN` 代理，实测打通 `github.com` / Docker Hub / 国外模型接口；
  2. 根治 `100.99.32.117` 云电脑空闲回收失效（解决 `ws_cld_01a293154dfb7a93` 空转 4 天问题），增加回收前认领与凭证吊销；
  3. 过渡期 Brain 并发 `12 → 40`，云电脑 Pod 预留 `512Mi → 128Mi`，加 100 并发准入队列与 16 重负载限流；
  4. 编写 Mock LLM 压测工具，在 `100.99.32.117` 上跑 10 → 200 并发阶梯压测。
- **验收**：空闲云电脑按时休眠并释放资源；产出 `100.99.32.117` 实测并发容量曲线。

### Phase 2（M1）：公共契约冻结 + TS Cordis 平台核心 + `lyon/freefall` 黄金样板
- **范围**：`contracts/v1/openapi.yaml`、`sdk/pluginv1/`、`platform/`、`plugins/freefall/`。
- **交付**：
  1. 冻结 `/v1` 增量契约（`/v1/capabilities` 动态返回对齐 `/` 指令与插件 `cli_commands`；`/v1/threads/{id}/commands`）与 `sdk/pluginv1` NDJSON JSON-RPC `Server`；
  2. 完成 `platform/`（`@deepseek-ai/cordis` + Go 插件加载器 + 每步工具快照与溯源 + `Lease/LeaseEpoch` + 7 状态任务机 + `EffectSandwich` + `/v1` 网关）；
  3. 完成首个官方 Go 插件黄金样板 `plugins/freefall/`（编译独立二进制，支持 `/freefall` 与 4 个受控桌面工具）。
- **验收**：真实编译 Go 二进制并拉起子进程跑通端到端验证：**热加载 → 工具快照与调用溯源 → 在途请求不中断热升级（v1→v2）→ 热卸载自动清理 → 纯听写模式零模型工具新增**；全套 `-race` 与 TS 测试全绿。

### Phase 3（M2，可与 Phase 1/2 并行）：CLI 1:1 对齐 `lyon-business` + `/freefall`（严守手脑分离）
- **范围**：`harness/`（绝不触碰 `runtime/internal`）。
- **交付**：
  1. 按四类手脑分离路由补齐 `lyon-business@53ce674` 全部 `/` 指令与别名；修复 `/clear` 仅清屏不丢会话；
  2. 恢复模糊匹配 + 6 项分页菜单、两次 `Ctrl+C` 退出、`WT_SESSION` 真彩色、13 色色板、12 语种提示、非密钥 CLI 启动参数；
  3. 接入 `/freefall`（`/ff`）本机桥接与 `lyon-business` 纯 Go `/voice` 2.0 本地采集（仅回填文本到 `/v1`，零本机密钥）。
- **验收**：自动化 Parity 测试覆盖全部 54 条 `/` 指令与别名；真实 PTY TUI 交互测试与手脑分离门禁全绿。

### Phase 4（M3）：旧 Go `runtime/` 业务能力拆插件与不停服切流
- **范围**：`plugins/*`、`platform/`、`runtime/`。
- **交付**：
  1. 将现有 `runtime/` 核心业务逐个拆为独立 Go 插件（每插件一个独立目录 + `go.mod` + worktree）：模型供应商适配与分档路由、MCP 与一键 OAuth、密钥与出网代理、云电脑调度、市场与插件安装、存储与观测；
  2. 流量按租户/路由灰度从旧 Go 核心切至 `platform/` TS Cordis 核心；
  3. 全量验证无回归后下线旧 Go Brain 与网关。
- **验收**：现有 `lyonbruv` 与 `Lyon Bruv` 网页端在新核心上 100% 功能通过，过渡期零停服。

### Phase 5（M4）：云电脑冷启动与 DSec 越权安全加固
- **范围**：`plugins/workspace-scheduler/`、`ws-daemon`、策略插件。
- **交付**：
  1. 6 状态冷启动 + COS/S3 文件清单（带版本号防覆盖）同步 + 忽略可重建目录 + 每轮一键 `/undo` 快照回滚；
  2. 只读不唤醒 + 提前预热；
  3. 落地全部 DSec 加固（输出总字节上限、封锁 agent 访问 `ws-daemon` 接口/日志、单电脑出网白名单、子任务降权、一次性高危沙箱）。
- **验收**：休眠容器 0 CPU/内存/本地盘；只读 `/diff` 零唤醒；产出真实冷启动耗时与安全越权拦截实测报告。

### Phase 6（M5）：生态扩展、多端体验与 1 万在线治理
- **范围**：`plugins/browser/`、`plugins/channels/`、`clients/`、`deploy/helm/`。
- **交付**：
  1. 模型三档路由与预算控制（成本降 40%–65%）、浏览器实时推流与接管、飞书/企微/Slack/Telegram/Discord/邮件渠道、入站 Webhook 与固定脚本工作流；
  2. 网页端补齐模型/仓库/PR/文件预览/推送、轻量化桌面端（~10 MB 安装包 / ≤ 60 MB 内存）；
  3. OpenTelemetry、Prometheus、合规审计归档、PgBouncer + 分区 + Redis 集群单 Helm Chart 私有部署。
- **验收**：各项体验与运维量化指标附实机压测与截图证据全部达标。

---

## 7. Wave 3–6 图形端与多模态/跨 Bot 演进契约

在保持手脑分离与 `LeaseEpoch` 围栏不变的前提下，图形端（Web / Windows `.exe` / Android `.apk`，`clients/lyon-bruv/web/`）与 Go 控制面（`runtime/`）已按以下新增 ADR 演进并纳入长期真源：

1. **语音与多模态架构（[ADR-0007](./adr/0007-dedicated-speech-api-and-rtx-local-sidecar.md)）**：
   - `/v1/speech/models`、`/v1/speech/providers`、`/v1/speech/capabilities`、`/v1/audio/voices` 与自托管 RTX GPU Sidecar（`runtime/deploy/speech-sidecar/`，支持 `SenseVoice`、`Whisper` 与 `Kokoro-82M-v1.1-zh` 真实 103 音色发现）；
   - STT/TTS 按腿独立选路、火山豆包双 `resource_id`、用户级活跃选择隔离、16 kHz mono WAV 增量听写快路径与客户端手势预解锁零静默播放。
2. **能力隔离与安全边界（[ADR-0008](./adr/0008-dsh-bundle-per-bot-isolation-and-mcp-dto.md)）**：
   - 公共技能/插件库 + 单 Bot DSH Bundle 挂载（`/v1/bots/{bid}/bundles`，含对称 `tool_permissions` 与 `placement` 读写）；
   - `/v1/mcp/servers` 强制白名单公开 DTO（零原始 Header / 密文透出）、Webhook 按 ID 管理与 HMAC-SHA256 签名投递、中文资源唯一标识分配。
3. **跨 Bot 协作与通话持久化（[ADR-0009](./adr/0009-cross-bot-collaboration-and-voice-call-projection.md)）**：
   - 后端支持 `bot_id` / `slug` / `display_name` 解析与受信任 peer 元数据透传；公开时间线以居中 `message_to_bot`（`Messaged`）/`message_from_bot`（`Message from`）隔离私密委派正文；
   - 语音通话通过 `/v1/threads/{tid}/voice-calls` 持久化 `call_id` 与成员 `turn_ids`，支持折叠 `Voice chat · mm:ss ⌄` 回溯与打断续聊。
4. **Go 核心 + Cordis 插件控制面 + 云端独占扩展与实时语音双模（[ADR-0010](./adr/0010-go-core-cordis-plugin-control-cloud-only-extensions.md)）**：
   - **分工定调**：Go `runtime/` 永久承担主控与核心业务模块（不再向 TS 全量重写）；TS Cordis（`platform/`）专职云端插件热插拔控制模块（依赖图、零停服热升级、Fiber 回收），以双层隔离托管官方 Go 插件与独立无特权沙箱容器中的用户任意语言 JSON-RPC 插件；
   - **云端/本机硬边界**：所有 MCP、Skills、Cordis 插件 100% 仅在云端安装与执行（严禁市场 `fanoutInstall` 推送到本机 `ws-daemon`）；本机仅作为默认关闭、显式授权的纯净工作区/外设机械臂；
    - **Wave 6**：云端扩展边界、SPA Gzip 与按语种懒加载、LLM 流式首句即播与开口打断、`/v1/audio/realtime`（阿里百炼/智谱/OpenAI Realtime）。Cordis 插件控制面、双层沙箱接入线上 Go `runtime/` 与云电脑 `Xvfb + noVNC` 属于后续规划。

## 8. Wave 7：实时进度、消息互动与多模型语音

协议见 [OpenAPI v1](./contracts/v1/openapi.yaml)，决策见 [ADR-0011](./adr/0011-public-progress-message-identity-and-speech-updates.md)。客户端按 `GET /v1/capabilities` 返回的 `features` 分别判断 `reply_to`（引用）、`message_reactions`（回应）与 `speech_provider_patch`（编辑语音服务商），缺失或为 `false` 时不发起对应写入。

### 8.1 Plane-1：每个 Bot 的公开进度

`GET /v1/bots/{bid}/progress` 在 `progress` 中返回 `progress_json` 快照，不唤醒工作区。Plane-1 用户流的 `bot.progress` 携带相同字段及 `bot_id`、`thread_id`。

- **归属与顺序**：只有已认领且处于 `RUNNING` 的当前活动轮次才能接管运行进度。后续更新须匹配 `turn_id`；迟到的 `QUEUED` 通知不能覆盖活动轮次。服务端比较旧快照后原子写入，内容相同不广播。每次变更的 `updated_at` 按毫秒严格递增，客户端按 Bot 丢弃旧帧。
- **阶段**：仅 `status=RUNNING` 时携带 `current_action`，取值限于 `thinking`、`searching`、`dispatching_peers`、`waiting_peers`、`writing_file`、`synthesizing`。等待其他 Bot 仍属运行中；`WAITING` 表示需要输入、审批或重试。暂停、取消、完成、失败或进入 `WAITING` 时清除动作。
- **摘要**：每次提交公开助手消息（含中间消息）时，`summary` 取脱敏后首个可读行，合并空白，最多 200 个字符。仅切换阶段或没有可读新行时保留原摘要。进度不含工具参数、思考原文或私密委派内容。
- **委派**：投递后唤醒用户流，空闲接收方可先显示 `QUEUED`。接收方认领任务并通过归属与时效校验后，在自己的时间线写入 `message_from_bot`，与发送方的 `message_to_bot` 对应。两端只投影 `PeerMarker` 元数据。子 Bot 同样报告运行阶段，完成时使用中性摘要 `Delegated task completed`，不公开任务信封或私密报告。

### 8.2 Plane-2：按消息身份引用与回应

公开用户和助手消息的 `message_id` 是该线程内已提交事件 `seq` 的规范十进制字符串。历史、快照的 `messages` 与 `GET /v1/threads/{tid}/events` 的已提交 SSE 消息使用同一身份。服务端校验目标属于该线程且公开可见。

- **引用**：`POST /v1/threads/{tid}/turns` 可附 `reply_to: { message_id, excerpt }`。`excerpt` 是经清理、脱敏的单行预览（1–500 个字符）。服务端将引用与正文分开持久化到 `user_message`，历史、快照与 SSE 均保留该结构。
- **回应**：`POST /v1/threads/{tid}/messages/{message_id}/reactions/toggle` 要求 `HUMAN_ORIGIN`，仅限本人线程。每次提交一个 `emoji`（最多 32 个 UTF-8 字节），不同表情可并存，再点同一表情取消。重试时复用线程内的可选 UUID `request_id`；同一标识改换载荷返回 `409`。
- **合并**：HTTP 成功响应与 Plane-2 已提交的 `message.reaction` 都携带 `{ message_id, emoji, user_id, active }`。客户端按消息、用户和表情将状态设为 `active` 指定的值，避免收到回声后再次翻转。历史与快照按消息聚合仍生效的 `reactions`。

### 8.3 多模型语音服务商

`GET /v1/speech/providers` 列出服务商，`POST` 创建；`PATCH /v1/speech/providers/{id}` 原位编辑，`DELETE` 删除。PATCH 要求 `HUMAN_ORIGIN` 且仅能修改本人配置，保留服务商 ID 与协议。可修改名称、`base_url`、`preset`、`realtime_model`、`stt_model`、`tts_model`、`voice`、应用与资源标识及 `is_default`。实时与非实时服务商分别选默认项。

PATCH 省略的字段保留原值；空对象、未知字段或 `null` 均返回 `400`。凭据省略或留空时沿用原值，仅在提供与协议匹配的非空新凭据时轮换。服务端加密保存，响应只返回掩码提示。

`realtime_ws` 可选 `qwen_realtime`、`glm_realtime`、`openai_realtime` 预设，也可用 `preset: custom` 或留空指定任意符合网络策略的 WSS 端点（如使用 `qwen3.8-omni-flash-realtime`）。URL 不含用户信息或片段，查询参数仅允许一个可选的 `model`；非空 `realtime_model` 优先于 URL 中的模型。

### 8.4 滚动部署时的 SPA 资源恢复

网关对 `index.html` 设置 `Cache-Control: no-cache`，对存在的 `/assets/*` 文件设置 `Cache-Control: public, max-age=31536000, immutable`。缺失的 `/assets/*` 必须返回 HTTP `404`，禁止回退到 `index.html`。这样，旧页面按需加载已移除的分块时能明确识别加载失败，重新加载页面即可重新验证入口并获取新版分块地址。

## 9. Wave 8：云端多屏桌面与多租户隔离

同一用户的 Bot 共享一个云电脑 Pod。`ws-daemon` 按 `bot_id` 分配独立的 X11 `DISPLAY`，首次打开桌面或调用云端工具 `desktop_screenshot`、`desktop_action` 时才启动 Xvfb 和 openbox。纯文本任务无需图形进程。有头 Chromium 按屏幕槽位持久化配置，在 `open_url` 导航前同步同一工作区内活跃浏览器的 Cookie。详见 [ADR-0012](./adr/0012-cloud-multi-display-desktop-and-microvm-isolation.md)。

### 9.1 桌面传输与控制权

`x11vnc` 只监听 Pod 内的回环地址，最后一名观看者离开即停止。`ws-daemon` 为每个观看会话向外建立独立的 `handsv1.DesktopStream` 双向 gRPC 流，桌面数据有独立背压，不占用 `Connect` 的工具和心跳队列。工作区保持 `NetworkPolicy` 入站全禁（Ingress=0）。

以下接口均以 `/v1/workspaces/{wid}/desktop` 为前缀，仅供云工作区的所有者以人类身份访问。客户端按 `cloud_desktop` 能力启用入口。

| 接口 | 服务端行为 |
| :--- | :--- |
| `GET /thumbnail?bot_id=…` | 只读已运行的屏幕，返回不可缓存的 PNG 或 JPEG。工作区休眠、离线或目标屏未启动时返回 `204 No Content`，不唤醒、不建屏（[ADR-0005](./adr/0005-lease-fencing-and-cold-start-workspaces.md)）。 |
| `GET /ws?bot_id=…&session_id=…` | 校验 Origin 后可显式唤醒，升级为二进制 RFB 3.8 WebSocket。默认 `Watching`，网关丢弃键盘、指针和剪贴板输入。接管须提供唯一的 `session_id`。 |
| `POST /control` | 提交 `bot_id`、`session_id` 和 `action`。`take` 独占该屏，`heartbeat` 续租 15 秒，`release` 主动交还。会话不可用或控制权冲突返回 `409`。 |

`Take control` 期间暂停该 Bot 的桌面操作派发。交还、连接关闭或租约到期后，等待中的操作可继续。遇到登录或人工验证时，Bot 可通过 `desktop_action` 的 `request_takeover` 在 Needs-You 收件箱发起 `DESKTOP_TAKEOVER`；用户仍须显式接管。

### 9.2 外网多租户隔离路线

Helm 的 `workspace.runtimeClassName` 经 `WORKSPACE_RUNTIME_CLASS` 写入新工作区的 `PodSpec.runtimeClassName`。留空沿用集群默认运行时。外网多租户部署需先安装并验证 Kata Containers + Firecracker MicroVM（`kata-fc`）或 gVisor（`runsc`）。Pod 内另以 DSec 限制 Agent Shell 的环境与文件访问，每条命令合并采集的输出上限为 256 KiB。

### 9.3 消息的原始请求标识

`message_request_id` 表示服务端支持透传提交轮次时的 `request_id`。线程历史、快照 `messages` 和 Plane-2 SSE 的已提交 `user_message`、`assistant_message` 均可携带该字段。同一轮的两条消息可共享 `request_id`，但各有自己的 `message_id`（§8.2）。缺少原始值时禁用 `Copy request ID`，不得用消息序号代替。

## 10. Wave 14：实时语音、账户偏好、视觉附件与 QA 隔离

按 [ADR-0013](./adr/0013-wave14-voice-bridge-pg-preferences-vision-and-shipwright-qa.md) 约定：

1. **Realtime Voice ↔ Brain**。语音端只通过 `run_bot_task`、`steer_bot_task`、`check_task_status`、`save_voice_rule` 委派任务、调整方向、查询状态和保存规则。采集端 AudioWorklet 每 2048 个采样点交付一批，WebSocket 按 60 ms 分帧。PCM 播放用抖动缓冲，起播预存 80 ms，欠载后补留 50 ms 余量。加载 `/voice-pcm.js?v=2` 绕过旧缓存，接收端仍兼容旧版 `Float32Array` 消息。
2. **跨设备同步**。PostgreSQL 迁移 `0013_account_preferences.sql` 对账户偏好强制启用 `user_iso` 行级安全策略（RLS）。侧栏写入在同一事务内先查幂等回执，命中即重放，否则按 `expected_sidebar_revision` 比较并交换（CAS）。收到 `409 STALE_REVISION` 时，客户端拉取最新侧栏，合并本地改动后再提交。
3. **Point 与 Chat 视觉附件**。仅回填同时属于当前用户和当前会话的图片。流式读取最多 `maxBytes + 1` 字节，超限即拒绝，按文件魔数核验 MIME。比图预算仅覆盖当前轮与上一轮。
4. **Shipwright Factory QA**。端到端与形式化验证分别收纳在 `.shipwright/e2e/`、`.shipwright/formal/`。CI 与门禁按目录是否存在启用检查，迁移期兼容根目录旧路径。删除 `.shipwright/` 不影响 Lyon 构建、测试或 CI。

## 11. Wave 15：LyonBot 原生 Tauri v2 桌面端与 CI 验证闭环

按 [ADR-0014](./adr/0014-desktop-tauri-point-and-chat-and-ci-qa-loop.md) 约定：

1. **桌面壳与浮动头像**。`desktop` 独立责任区以 Rust + WebView2 加载同一远程 Web SPA，按来源限制 IPC。透明桌面挂件独立绑定 Bot，切换挂件不改变主窗会话。
2. **Point and Chat**。实时透明覆盖层按 UIA/MSAA 控件、本地像素视觉块或自由拖框确定选区。仅提交用户确认的局部图像与有界、脱敏的结构化 `PointContext`。
3. **主动语音视觉轮次（Proactive Voice Visual Turn）**。通话中确认选区即向当前通话发起一次视觉轮次，无需再说一句话。取消或挂断时丢弃未提交的选区，禁止后台连续采屏。
4. **CI 闭环**。按变更范围实际运行形式化检查与故障注入、Web 构建与 Chromium Playwright、Windows Cargo 检查与测试。可选 QA 套件缺席时跳过，存在时执行失败阻断合并。
