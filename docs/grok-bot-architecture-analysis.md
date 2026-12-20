# Grok Bot (`sand` v1.9.0) 架构逆向分析报告：手脑分离与云地工作区设计

> **分析对象**：`C:\Users\lenovo\AppData\Local\Programs\Grok Bot`（`productName: "Grok Bot"`，`name: "sand"`，`version: "1.9.0"`，`sandBuiltAt: "2026-12-05T21:39:54.799Z"`）  
> **分析方法**：使用 `morluto/rea` (`rea-agents`) 工具链对打包产物 `Grok Bot.exe` 与 `resources/app.asar` 进行纯静态结构分析（未运行目标程序、未反编译原生二进制、未提取任何凭据或个人数据）。  
> **证据纪律**：下文所有协议名、RPC、字段与文件路径均直接观测自解压后的 JS/Protobuf 产物与 REA Evidence 记录；云端 `aiserver` 内部拓扑属于依据客户端契约的工程推断，均已显式标注。

---

## 1. 总体架构画像与技术谱系

### 1.1 基本信息与 Monorepo 谱系

依据 `package.json` 与 `app.asar` 清单（67.5 MB，1,254 个条目）：

- **产品定位**：由 `SpaceXAI` 构建（`homepage: "https://cursor.com"`），出自 Anysphere（Cursor）与 Sand 统一的 Monorepo。核心工作区包同时包含 `@anysphere/*`（`agent-core`、`agent-exec`、`agent-kv`、`agent-store-sync`、`agent-transcript`、`agent-summarization`、`local-exec`、`shell-exec`、`mcp-agent-exec`、`device-local-tools`、`voice-call-harness`、`grok-bot-*`）与 `@sand/*`（`host`、`client`、`renderer`、`electron-preload`、`local-exec-daemon`、`local-exec-protocol`、`primitives`）。
- **核心技术栈**：
  - **桌面宿主**：Electron x64 + React + `@base-ui/react` + `@stylexjs/stylex` + `@tanstack/react-query` + `@tiptap/*` + `@novnc/novnc`（1.6.0）。
  - **通信协议**：`@bufbuild/protobuf` + `@connectrpc/connect` / `@connectrpc/connect-node`，统一使用 `aiserver.v1.*` 命名空间（12 个服务，896 个 RPC 方法）。
  - **可观测与灰度**：OpenTelemetry（OTLP Proto）、Sentry、Statsig、自研 Dune Telemetry。

### 1.2 四层进程拓扑总览

Grok Bot 不是传统“把 LLM 主循环塞在桌面本地”的客户端，而是 **“云端控制面 + 桌面三进程协同 + 云/地双执行面”** 架构：

```text
┌─────────────────────────────────────────────────────────────────────────────┐
│ TIER 1 · 云端控制面与托管计算面 (aiserver.v1.* · 12 Services / 896 RPCs)     │
│  ┌──────────────────────┐  ┌──────────────────────┐  ┌───────────────────┐  │
│  │ GrokBotService (599) │◄►│ SandBoxService (55)  │◄►│ AgentStore (28)   │  │
│  │ Transcript/Agent/MCP │  │ BackgroundComposer   │  │ 文件锁/分片/墓碑  │  │
│  │ UserComputer/审批流  │  │ 云 Linux VM + VNC    │  │ Dashboard/Ai/App  │  │
│  └──────────▲───────────┘  └──────────▲───────────┘  └───────────────────┘  │
└─────────────┼─────────────────────────┼─────────────────────────────────────┘
              │ Connect-RPC (HTTP/2)    │ WS (egress-tunnel / VNC)
              │ + Watch/OpenUserCompReq │
┌─────────────┼─────────────────────────┼─────────────────────────────────────┐
│ TIER 2 · 桌面双后台进程（控制协调面与本机执行面严格解耦）                     │
│  ┌──────────┴───────────────────┐  ┌──┴───────────────────────────────────┐ │
│  │ node-agent-coordinator       │  │ local-exec-daemon (3.85 MB)          │ │
│  │ (utilityProcess.fork, 1.67M) │  │ 反向拉取云端帧 · 47 类 *Args 工具    │ │
│  │ 3x MessageChannel 注入       │  │ tree-sitter-bash AST 预检 + 审批防重放│ │
│  │ Transcript/KV/审批/WebAuthn  │  │ desktopMcpOp · discoverAiTool        │ │
│  └──────▲──────────────▲────────┘  └─────────────────▲────────────────────┘ │
│         │              │                             │ worker_threads       │
│  2x MessagePort   直连 MessagePort        ┌──────────┴──────────┐           │
│         │              │                  │ messages-worker     │           │
│         │              │                  │ (122 KB + sqlite)   │           │
└─────────┼──────────────┼──────────────────┴─────────────────────┴───────────┘
          │              │
┌─────────┴──────────────┼────────────────────────────────────────────────────┐
│ TIER 3 · Electron Main 宿主 (Grok Bot.exe Fuses 全加固) + Unpacked 原生层   │
│  main.cjs (21.8 KB, V8 Code Cache) → main-core (1.49M) → main-app (4.04M)  │
│  egress-tunnel · box-screen-viewer · 1Password Bridge · meeting-recorder    │
│  10 个后签名原生模块: tree-sitter-bash / cursor-proclist / webauthn-signer  │
└─────────▲──────────────┼────────────────────────────────────────────────────┘
          │ IPC          │ sand:coordinator-port (零主进程中转)
┌─────────┴──────────────▼────────────────────────────────────────────────────┐
│ TIER 4 · 沙盒化渲染层 (sandbox=true, contextIsolation=true, nodeInt=false)  │
│  主窗口 (preload.cjs, 7 命名空间) · 云桌面 noVNC (preload-vnc.cjs)          │
│  语音宿主 (preload-voice-host.cjs) · 5 个系统浮层/挂载条 Preload            │
└─────────────────────────────────────────────────────────────────────────────┘
```

---

## 2. 深度拆解一：手脑分离（Brain–Hand Separation）是如何处理的？

Grok Bot 最具工程参考价值的架构决定，是**彻底贯彻两级“手脑分离”**，并用同一套 `ExecServerMessage` / `ExecClientMessage` 协议统一了“云端手”与“本机手”。

### 2.1 两级手脑分离架构

| 分离层级 | “脑”（推理与编排） | “手”（真实副作用执行） | 通信通道与关键特征 |
|---|---|---|---|
| **第一级：云端脑 ↔ 云端手** | 云端 Agent 推理循环、Transcript 真源、策略决策 | 云端持久化 Linux Pod（`SandBox` / `SessionBox`）内的 `exec-daemon` | `EnsureSandBoxResponse` 返回 `exec_daemon_url` + `exec_daemon_auth_token` + `gateway_url` + `vnc_url` + `egress_tunnel_port_token`；Pod 可休眠（`Hibernate`）、热迁移（`WatchSandBoxMigration`）与分叉（`fork_vnc`） |
| **第二级：云端脑 ↔ 本机手** | 同上（同一个云端 Agent Loop） | 用户电脑上的独立守护进程 `local-exec-daemon`（3.85 MB）及子线程 `messages-worker` | **反向长连通知 + 显式 ACK 队列拉取 + 批量帧回传**，云端脑绝不直连用户本机端口，内嵌入同一套 `ExecServerMessage` JSON |

> **关键设计洞察**：因为云端沙盒里的 `exec-daemon` 与用户本机的 `local-exec-daemon` 消费的都是同一套 `ExecServerMessage` / `ExecClientMessage` 契约，所以云端“脑”对工具的调度模型是统一的，只需通过 `machine_id`（`ExecServerMessage.machine_id`）决定将工具帧路由到云端 SandBox 还是某台在线的用户电脑。

### 2.2 云端脑 ↔ 本机手协议全链路（直接观测自 `proto.cjs` & `local-exec-daemon/main.cjs`）

```text
  [Cloud Brain / GrokBotService]                      [User PC: local-exec-daemon]
                │                                                   │
                │◄── 1. WatchGrokBotUserComputerRequests ───────────│
                │       (machine_id, credential, hello,             │
                │        presence_token)                            │
                │──── 2. Event: connected / notify / heartbeat ────►│ (轻量信号通道)
                │        (含 pending_request_count)                 │
                │                                                   │
                │◄── 3. PollGrokBotUserComputerRequests ────────────│ (数据拉取通道)
                │       (machine_id, credential, ack_ids[], limit)  │
                │──── 4. QueuedRequest[] (id, frame, enqueued_ms) ─►│
                │                                                   │
                │                      ┌────────────────────────────┤
                │                      │ 5. 本机“手侧刹车”预检:      │
                │                      │  • approvalId 防重放/核验  │
                │                      │  • tree-sitter-bash AST    │
                │                      │  • SandboxPolicy / Denylist│
                │                      └────────────────────────────┤
                │                                                   │
                │◄── 6. SubmitGrokBotUserComputerResponses ─────────│ (流式/批量回传)
                │       (frames[]: client / control+cwd_state /     │
                │        file(seq,last) / url_transfer / mcpResult) │
                │                                                   │
                │◄── 7. WithdrawGrokBotUserComputerPresence ────────│ (优雅下线)
```

1. **能力画像与在线状态声明（Presence & Hello）**：
   - `local-exec-daemon` 启动连接时发送 `GrokBotUserComputerHello`，声明 `local_root`、`terminals_folder`、`standing`（常驻授权等级）、`supervised`、`server_authoritative` 与 `capabilities`（细粒度开关：`shell`、`messages_op`、`local_standing_grants`、`ai_tool_setup`、`mobile_local_tools`）。
   - 关闭时调用 `WithdrawGrokBotUserComputerPresence(machine_id, credential, presence_token)` 主动注销在线态，防止云端把工具帧派给已离线主机。
2. **控制面通知与数据面拉取分离（抗 NAT / 断网 / 重传）**：
   - ServerStreaming `WatchGrokBotUserComputerRequests` **不承载重载荷**，仅推 `connected`、`notify`、`heartbeat`（附带 `pending_request_count`）。
   - 真正的任务帧通过 `PollGrokBotUserComputerRequests(..., ack_ids[], limit)` 批量拉取并显式 ACK；同时存在 `OpenGrokBotUserComputerRequest(..., idempotency_key)` 与 `CancelGrokBotUserComputerRequest` 支持幂等发起与显式取消。
3. **11 类帧分发器（`GrokBotUserComputerRequestFrame`）**：
   - `exec`：封装标准 `ExecServerMessage` JSON（覆盖文件、Shell、MCP、ComputerUse、Subagent 等 35+ 工具原语）。
   - `upload` / `download`：小文件分片内联读写（`GrokBotUserComputerFile(data, seq, last)`）。
   - `put_file_to_url` / `get_file_from_url`：通过预签名 URL + `sha256` + `size_bytes` 直传大文件，不堵塞控制通道。
   - `desktop_mcp_op`：代理调用用户本机的 MCP Server。
   - `local_tool`：调用本机系统应用工具（Notes / Reminders / Contacts / Calendar）。
   - `messages_op`：派发给 `worker_threads` 线程 `messages-worker.cjs`（内置 `node:sqlite`）。
   - `discover_ai_tool`：按授权扫描本机 `claude_code` / `codex` 的 `session`、`mcp_server`、`skill`、`plugin`。
   - `cancel` / `retire_approval`：取消在途任务或作废指定审批票据。
4. **统一的 `ExecServerMessage` 原语与 Shell 状态机**：
   - 文件/代码原语：`read_args`、`redacted_read_args`、`write_args`、`delete_args`、`ls_args`、`grep_args`、`git_diff_request`、`diagnostics_args`、`canvas_diagnostics_args`。
   - **长耗时 Shell 原生异步化**：拆分为 `shell_args`、`shell_stream_args`、`background_shell_spawn_args`、`write_shell_stdin_args`、`force_background_shell_args`、`mini_swe_agent_bash_args`。
   - `ShellStream` 将增量流（`start / stdout / stderr / hook_context`）与 **5 种明确终态**分离：`exit(code, cwd, output_location, aborted, abort_reason, oom_kill)`、`rejected`、`permission_denied`、`sandbox_unsupported`、`backgrounded(shell_id, pid, reason)`。
   - 每次控制帧还附带 `cwd_state`（`exists` / `missing`）探测，保证云端脑持有的工作目录认知与本机真实磁盘一致。
   - 顶层附带 `span_context`（OpenTelemetry 分布式 Trace 透传），使一次工具调用在云端脑与本机手之间串联成完整调用链。
5. **不可绕过的“手侧刹车”（Local Policy & Anti-Replay）**：
   - **双轨授权模型**：每个下发帧均携带 `approval_id`、`authorized_by_standing`、`authorized_by_approval`；守护进程本地持久化已消费集合（`spentSendsPath`）与撤销集合（`retirementsPath`）。
   - **防重放与防篡改**：开启 `server_authoritative` 时，本地校验 `approvalId` 是否存在/已消费/已撤销，且核对 `accountScope` 与动作描述（`describes`）是否匹配，匹配后才消费并落盘，避免审批票据被重放或偷换参数。
   - **AST 级 Shell 预检**：加载原生 `tree-sitter` + `tree-sitter-bash`，在执行前拆解命令语法树，显式识别 `file_redirect`、`heredoc_redirect`、`herestring_redirect` 等重定向符号，叠加 `adminCommandDenylist`、`ShellAllowlistPrecheckArgs`、`cursorIgnore` 与 `SandboxPolicy`（`type`、`network_access`、`additional_readwrite_paths`、`additional_readonly_paths`、`disable_tmp_write`、`network_policy`）。
6. **桌面 UI 与状态面的进程解耦（`node-agent-coordinator`）**：
   - `main-app.cjs` 通过 `electron.utilityProcess.fork(..., { serviceName: "sand-node-agent-coordinator" })` 拉起协调进程，一次性建立 **3 条 `MessageChannel`**：
     - 通道 1（控制面）↔ Electron Main；
     - 通道 2（数据面）↔ Electron Main；
     - 通道 3（渲染直连）通过 `sand:coordinator-port` 直接移交给主渲染进程（`preload.cjs`）和语音宿主（`preload-voice-host.cjs`）。
   - 这样高频 Token/Transcript 流（`WatchGrokBotTranscripts`）与审批交互完全绕过 Electron 主进程事件循环，同时又与真正动磁盘/Shell 的 `local-exec-daemon` 保持进程级隔离。

---

## 3. 深度拆解二：工作区远端与本地是如何设计的？

一个极容易踩坑的误区，是试图把用户的本地大目录实时双向同步到云端容器（既耗带宽又充满冲突和隐私风险）。从 `proto.cjs`、`main.cjs` 与 `local-exec-daemon/main.cjs` 可以清晰看到，Grok Bot **没有做全盘常驻双向镜像**，而是设计了**职责分明的三层存储与工作区拓扑**：

| 工作区层级 | 物理位置与归属 | 核心协议 / RPC | 持久化与并发控制机制 | 适用场景 |
|---|---|---|---|---|
| **Layer A：云端 SandBox 临时/会话工作区** | 云端 Linux Pod 内部（`/home/box/sand-data`、`/home/box/agent-data`、`/home/box/reference`） | `SandBoxService`（55 RPC） | **Content-Addressed Manifest + CAS 乐观锁 + 分片对象存储** | 单个会话/Agent 跑代码、装依赖、跑浏览器与图形桌面 |
| **Layer B：云端共享 AgentStore 逻辑工作区** | 云端多端/多 Agent 共享对象与文件树，可挂载进 SandBox（`MountedAgentStore`） | `AgentStoreService`（28 RPC） | **分布式文件租约锁 + Conflict Journal 保留副本 + Tombstone 软删恢复** | 跨会话持久化文档、团队共享知识库、多 Agent 协作目录 |
| **Layer C：用户本机按需工作区** | 用户电脑硬盘，锚定在 `local_root` 下 | `GrokBotUserComputer*` + `ExecServerMessage` | **零常驻镜像 + `record_agent_view / refuse_unread_changes` 乐观防脏写 + 预签名 URL 传大文件** | 直接读取/修改用户本机项目、调用本机 MCP 与本地 App |

### 3.1 Layer A：云端 SandBox 工作区的休眠与快照持久化

云端 Linux Pod 本身是可休眠（`AdminHibernateSandBox`）、可回收、可跨节点迁移（`WatchSandBoxMigration`）的计算实例，其工作区状态并非靠昂贵的长期挂载网络盘硬扛，而是通过 **Manifest + 分片预签名对象存储** 实现冷热分离：

1. **分片上传（带前置条件校验）**：调用 `PresignSandBoxStoreWrites` 获取分片上传指令（`SandBoxStoreMultipartUploadPartInstruction`），`SandBoxStoreMultipartUploadContext` 明确包含 `rel_path`、`size_bytes`、`sha256`、`part_sha256s` 以及乐观并发前提 `if_match_etag` / `expect_absent`。
2. **清单原子提交（CAS）**：上传完成后调用 `CommitSandBoxStoreManifest(manifest, base_etag)`，只有远端 `base_etag` 未变更时才原子切换新清单。
3. **落盘可观测与快照回滚**：通过 `ReportSandBoxStoreFlush` 上报 `manifest_entries`、`files_uploaded`、`deferred_for_space` 等指标；支持 `AdminSnapshotSandBoxStore`、`AdminListSandBoxStoreManifestVersions` 与 `AdminRestoreSandBoxStoreSnapshot`。

### 3.2 Layer B：云端共享 `AgentStore`（分布式文件锁 + 冲突日志）

当多个 Agent、后台 Worker 或团队成员共享同一份持久化工作区时，Grok Bot 引入了独立的 `AgentStoreService`（28 RPC），并通过 `MountedAgentStore`（`path`、`kind`、`alias`、`read_only`、`inherited_from_path`、`target_id`）挂载到运行环境中：

1. **显式分布式文件租约锁**：
   - `AcquireAgentStoreFileLock(store_id, rel_path, holder, acquisition_id, ttl_seconds)` → 返回 `acquired`、`lock_token`、`current_holder`、`expires_at_ms`。
   - 支持 `RenewAgentStoreFileLock` 续租、`GetAgentStoreFileLock` 查询与 `ReleaseAgentStoreFileLock` 释放。
   - 写入预签名请求 `PresignAgentStoreWritesRequest` **直接校验 `lock_token` 与 `lock_client_uuid`**，把锁从“君子协定”升级为存储网关强校验。
2. **永不静默覆盖的 Conflict Journal**：
   - 依据 `AgentStoreConflictArgs` / `AgentStoreConflictEvent`：一旦发生并发冲突，系统将冲突版本另存为 `conflict_rel_path`（同时记录 `original_rel_path`、`preserved_bytes`、`store_id`），并通过 `(journal_epoch, seq, last_event_id)` 游标事件通知 Agent，由 Agent 自主合并冲突而非静默丢失数据。
3. **Tombstone 软删除与恢复**：
   - 提供 `DeleteAgentStoreFiles`、`ListAgentStoreTombstones`、`UndeleteAgentStoreFiles`，避免 Agent 误删导致不可逆损失。
4. **跨网络工作区访问（`egress-tunnel` + Tailnet）**：
   - 云端沙盒若需访问用户内网 Git/API，可经主进程维护的 `egress-tunnel`（WebSocket 隧道 + 断线看门狗）或 `DashboardService` 配置的企业 Tailnet（`GetTeamTailnet`、`UpdatePersonalTailnetCompanyCa`）出网。

### 3.3 Layer C：本地工作区的边界、防脏写与云地文件桥接

1. **目录锚定与安全边界**：
   - `local-exec-daemon` 仅在用户授权的 `local_root` 范围内工作，额外路径必须显式出现在 `SandboxPolicy.additional_readwrite_paths` 或 `additional_readonly_paths` 中，并遵守 `cursorIgnore` 排除规则。
2. **乐观视图防脏写（`record_agent_view` & `refuse_unread_changes`）**：
   - `ExecServerMessage` 顶层字段直接包含 `record_agent_view`（记录 Agent 读过的文件版本/快照）和 `refuse_unread_changes`（写入前若文件已被用户在本地改过且 Agent 未重读，直接拒绝写入）。这完美解决了“云端脑以为文件没变，但用户刚在本地编辑器里改了代码”的经典竞态。
3. **大小文件分流传输**：
   - 轻量数据直接走 `GrokBotUserComputerUpload` / `Download` 分片帧（`seq` + `last`）；
   - 大文件或附件走 `PutFileToUrl` / `GetFileFromUrl`（预签名对象 URL + `sha256` + `size_bytes` 校验）或 `BeginGrokBotAttachmentUpload`（支持 `store_attachment_refs` 与分片直传），避免压垮长连控制面。
4. **本机工作区零迁移复用（`discoverAiTool`）**：
   - 允许按授权发现本机已安装的 `claude_code` 与 `codex` 的 `session`、`mcp_server`、`skill`、`plugin`，让云端 Agent 直接衔接本地开发者既有配置。

---

## 4. Electron 安全加固与原生模块清单

### 4.1 Electron Fuses（`Grok Bot.exe`）

| Fuse 项 | 状态 | 安全含义 |
|---|---|---|
| `RunAsNode` | `disabled` | 禁止以普通 Node.js 运行时滥用主程序可执行文件 |
| `EnableNodeOptionsEnvironmentVariable` | `disabled` | 阻断通过 `NODE_OPTIONS` 注入启动脚本 |
| `EnableNodeCliInspectArguments` | `disabled` | 禁止外部附着 V8 调试端口 |
| `EnableCookieEncryption` | `enabled` | 启用操作系统级 Cookie 加密存储 |
| `EnableEmbeddedAsarIntegrityValidation` | `enabled` | 启动时校验 `app.asar` 嵌入式完整性哈希 |
| `OnlyLoadAppFromAsar` | `enabled` | 强制只从 `app.asar` 加载应用代码 |
| `WasmTrapHandlers` | `enabled` | 启用 WebAssembly 越界 Trap 处理器 |

### 4.2 渲染进程隔离与冷启动优化

- **渲染隔离**：全部渲染进程启用 `contextIsolation: true`、`nodeIntegration: false`、`sandbox: true`（同时允许受控 `webviewTag: true`）；共拆分 8 个细粒度 `preload-*.cjs`（主窗口仅暴露 7 个命名空间，VNC 窗口仅暴露 `boxScreen`，VoiceHost 仅暴露 `coordinatorPort` + `voiceHost`）。
- **两阶段冷启动与 V8 Code Cache**：`main.cjs`（21.8 KB）先校验单实例锁与企业策略（`DeploymentBackendUrl`），再使用 `node:vm.Script` + `v8-code-cache/<bundle>-<buildId>.v8` 加速加载 `main-core.cjs`（1.49 MB），等待 `remainderDue` 后延迟加载 `main-app.cjs`（4.04 MB）；缓存落盘使用 `O_NOFOLLOW` + 临时文件 + `fsync` + `rename` 原子写。
- **10 个 Unpacked 原生二进制（`signed-after-packing`）**：`tree-sitter`、`tree-sitter-bash`、`cursor-proclist`、`@anysphere/jpeg-napi`、`sand-window-capture`、`sand-card-text-recognition`、`sand-address-lookup`、`sand-devicecheck`、`sand-notification-settings`、`dist/native/sand-webauthn-signer.exe`。

---

## 5. 对 `lyon-core` 设计的 5 点直接启发

1. **统一云地“手”的协议抽象**：`lyon-core` 若未来需要支持“本地 CLI / 远程容器 / 跨机代理”混合执行，可直接借鉴 `ExecServerMessage` + `machine_id` 的统一工具帧模型，把工具路由与执行位置解耦。
2. **Notify + Poll + Explicit ACK 优于裸双向流**：面对笔记本休眠、Wi-Fi 切换和企业 NAT，把“轻量通知（Watch）”与“带 `ack_ids` 的队列拉取（Poll）”解耦，远比单一 WebSocket 推送更抗丢帧。
3. **AST 级 Shell 预检与本地防重放审批**：不要仅靠正则拦截高危命令；使用 `tree-sitter-bash` 拆出重定向/管道/子命令，配合 `approvalId` 本地已消费账本，才能真正把安全边界守在执行端。
4. **工作区防脏写三板斧**：本地直接写盘靠 `record_agent_view` + `refuse_unread_changes`；多人/多 Agent 共享目录靠 `TTL 文件租约锁`（写入门控校验 `lock_token`）+ `Conflict Journal`（保留冲突副本而不静默覆盖）；大文件靠预签名 URL 旁路传输。
5. **Shell 终态与后台化一等建模**：将 `backgrounded`、`permission_denied`、`sandbox_unsupported`、`oom_kill` 纳入协议终态，并支持 `write_shell_stdin` / `force_background_shell`，能大幅提升长耗时工程任务的可控性。

---

## 6. 证据索引与分析边界

- **REA Evidence 记录**（位于本次会话 scratch 目录）：
  - `grok-bot-fuses.json`（Electron Fuses 检验）
  - `ev_8b8209038e21bc971d715961cd9e03949aa2b9f041cd969862c57bdd0ccedf39`（`app.asar` 完整性与 1,254 项文件清单）
  - `ev_4b7d53e65b5d649f972e17affb905c77420db004b0acfe42f3a0af4e58639985`（JS 应用图与静态语义图证据）
  - `ev_0c7fd649c77bf33c0f78bbc21ab9348a113e475f28e11bdad49a82b831a4fe64`（15 个核心 CJS/JSON 产物提取）
- **分析局限**：10 个 unpacked 原生文件因打包后追加 Authenticode 签名触发完整性提示，均以 `--integrity-policy record-and-continue` 记录为观测态；云端 `aiserver` 内部调度与存储实现未直接可见，相关描述严格限定于客户端已观测的 Protobuf 契约与字段语义。
