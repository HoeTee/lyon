# `lyon-core` v5.0 一体化工程实施计划

> **权威架构基线**：[enterprise-agent-architecture-go-spec.md](./enterprise-agent-architecture-go-spec.md)（v5.0）  
> **环境与部署基线**：[env-dev-test-deploy.md](./env-dev-test-deploy.md)  
> **实施原则**：一体化架构不割裂；按 6 个垂直阶段（Phase 0 → Phase 5）推进，每阶段均有可运行的 Go 单测 / 集成测试门禁，最终在 `linyang@100.99.32.117` 的 `radar-k3d`（`lyon-core` namespace）用 `lyonex` CLI 跑通全部 6 项硬验收。

---

## Phase 0：仓库整理、契约脚手架与基础设施（目标：编译树就位、数据库与 Protobuf 契约冻结）

### 交付物
1. **清理与 `.gitignore` 加固**：
   - 将 `deploy/helm/values-k3d-local.yaml`、`*.local.yaml` 加入 `.gitignore`；
   - 建立 `cmd/lyon-core/`、`cmd/ws-daemon/`、`pkg/redact/`、`api/openapi/`、`api/proto/handsv1/`、`internal/{seams,core,hands,middleware,gateway,codemode,plugins}/`、`migrations/`、`deploy/helm/`、`scripts/` 目录骨架。
2. **共享基础包与旧代码抽离**：
   - 落地 `pkg/redact/`（正则 + 熵值密钥涂黑 + 单测，Brain 与 `ws-daemon` 共用）；
   - 抽离 `internal/tools/patch.go` → `internal/hands/patch/`；`internal/model` → `internal/plugins/llm/openai/`；`internal/mcp` → `internal/plugins/mcp/`；`internal/skills` 发现逻辑 → `internal/hands/discover/`；`internal/agent/compact.go` & `circuit_breaker.go` → `internal/core/`。
3. **铁契约与数据库迁移落地**：
   - 编写完整 `migrations/0001_init.sql`（17 表 + 月分区与 `DEFAULT` 分区 + 全部 P0 索引 + `app_user`/`brain_worker` 双角色 RLS）与 `migrations/0002_threads_mounts_inbox.sql`（两轴 `Thread` 增量列 + 4 张表 + RLS）；
   - 编写 `api/proto/handsv1/hands.proto`（含 `ExecServerMessage`、外层 8 帧、`lease_epoch`、`worktree_id`、`read_only`、`approval_id`、`span_context`、`RequestUploadGrant`）并生成 Go 代码；
   - 编写 `api/openapi/v1.yaml` 与 `internal/seams/` 全部 11 个 Go interface。

### 阶段门禁
- `go vet ./... && go test -race ./pkg/... ./internal/seams/... ./internal/hands/patch/...` 全绿；
- 在 PG 实例上实测顺序执行 `0001_init.sql` + `0002_threads_mounts_inbox.sql`，并跑 RLS 隔离单测（验证 `app_user` 绝不能跨 `user_id` 读写，`brain_worker` 可正常抢锁）。

---

## Phase 1：云地统一手层 `ws-daemon`（对齐 Grok Bot 结构）

### 交付物
1. **核心执行引擎（`internal/hands/`）**：
   - Go 1.24 `os.Root` 目录牢笼（支持根盘与 `.worktrees/<id>/` 子牢笼、`read_only` 硬拒写）；
   - `FileMutationQueue`（单文件串行 + `"__git_meta__"` 串行锁）+ `record_agent_view` / `refuse_unread_changes` 防脏写 + `.lyon-trash/` 软删 + 非 Git `.conflict.<ts>` 副本；
   - 文件原语：`read`、`redacted_read`、`write`、`apply_patch`、`delete`、`ls/tree`、`grep/search`、`git_diff`；
   - Shell 异步状态机：`shell`、`shell_stream`、`background_shell_spawn`、`write_shell_stdin`、`force_background_shell` + 5 种结构化终态 + `cwd_state` + 独立 `ws-daemon hold` 4 MiB `keptPty` 断线保活 + 按 `(thread_id, step_id)` 精准杀 PGID；
   - 手侧刹车：`mvdan.cc/sh/v3/syntax` 纯 Go AST 命令预检（拆重定向/管道/子命令）、`approval_id` + `action_sha256` 本地防重放消费/撤销账本、`lease_epoch` 高水位护栏 + 24h `step_id` 索引与 `QueryStep` 墓碑；
   - 扩展能力：`WorktreeReq`（`CREATE`/`DIFF`/`APPLY_PATCH`/`REMOVE` + `snapshot_ref`）、根目录 `.mcp.json` 监听与降权拉起（忽略 `.worktrees/`）、`discover_ai_tool`（只读发现本机 `~/.claude`/`~/.codex`/`~/.config/lyonex`）、端侧 `pkg/redact` 大日志预签名直传与云快照 `CommitManifest(base_etag)` CAS。
2. **双模式传输与主程序（`cmd/ws-daemon/`）**：
   - `--mode=local`：实现 Grok Bot 6 步 HTTP 通道（`Hello → Watch(SSE) → Poll(ack_ids) → SubmitResponses → WithdrawPresence`）；
   - `--mode=cloud`：支持反向 gRPC 流接入 Control Plane `:9090`（控制帧插队 + 4 MiB 背压）与双 UID 降权执行。

### 阶段门禁
- 全套 `go test -race ./internal/hands/...`：覆盖软链逃逸拦截、AST 重定向拦截、`approval_id` 重放拒绝、`refuse_unread_changes` 防脏写、软删恢复、`keptPty` 断连按 `offset` 续看、`lease_epoch` 拒旧帧、多工兵并发 `git worktree` 无 `index.lock` 冲突。

---

## Phase 2：控制面 Control Plane + 存储/缓存/产物插件

### 交付物
1. **底层插件（`internal/plugins/`）**：
   - `store/pg/`：`pgx/v5 + sqlc` 封装，强约束 `WithUserTx(ctx, userID, fn)`（`app_user` 首句 `set_config`）与 `WithBrainTx`（`brain_worker`），内置 `AuditSink` 写入 `audit_transcripts`；
   - `cache/redis/`：`go-redis/v9` 路由、定向唤醒/取消、15m `rt:delta:{tid}`、工具目录、个人与单 Thread 限流预算；
   - `artifact/s3/`：S3/MinIO 15m 限定前缀预签名 URL、Skill 不可变包与 `CommitManifest(base_etag)`；
   - `auth/default/`：APIKey + HS256 JWT + `HUMAN_ORIGIN` 强校验；
   - `websearch/`：控制面 `:8081` `WebSearchProvider`（Tavily/Brave/SearXNG）+ DNS 后私网拦截 `web_fetch`；
   - `provisioner/k8s/`（`client-go` 双 UID + `dind-rootless` + `dev`/`browser` 镜像档案）+ `provisioner/incus/`（清晰接口与最小骨架）。
2. **控制面网关（`internal/gateway/`）**：
   - `:8080` REST + 幂等中间件 + 双平面 SSE（平面 1 `session_feed` 行锁保序 + 平面 2 `events` + Redis `delta` + `Last-Event-ID` 500 条 `resync`）+ 本地 `ws-daemon` 6 步通道端点 + `user_inbox_items` 统一审批/解锁；
   - `:8081` 内网 AI Gateway（多端点 OpenAI 兼容、三态熔断、预算上限、WebSearch/Fetch，**唯一注入上游密钥**）；
   - `:9090` 隧道网关 + `:9091` Headless `TunnelRelay` 跨副本转发。

### 阶段门禁
- `go test -race ./internal/plugins/... ./internal/gateway/...`：覆盖 `HUMAN_ORIGIN` 防伪造拦截、SSRF 私网/169.254 拦截、幂等重试返原回执/改内容返 409、双平面 SSE 游标补帧零跳号、跨副本 `TunnelRelay` 转发与本地 `Watch/Poll/ACK` 断网重传。

---

## Phase 3：脑层 Brain + 并发调度 + Codemode + 两轴 `Thread` 编排

### 交付物
1. **核心执行引擎（`internal/core/` + `internal/middleware/`）**：
   - 集中 7 态 `Turn` 状态机与 5 态 `Thread` 安全销毁状态机（`ACTIVE → REMOVING → QUARANTINED_UNKNOWN → ARCHIVING → REMOVED`）；
   - `Scheduler`（`SKIP LOCKED` 仅扫 `ACTIVE` + 15s Lease + 5s 续租 + Fencing SQL）+ `RunnerSupervisor`（`defer recover()`、连崩 3 次退避、`stalled` 无进展熔断、`SIGTERM` 优雅交租）；
   - `ToolBatchScheduler`（`parallel`/`exclusive` 滚动并发池 + 独占/Ask 屏障 + 先脱敏/溢出落 `tool_steps` 再按 `batch_index` 保序写 `events(tool.result)`）；
   - `UnknownReconciler`（`SKIP LOCKED` 最多 8 次 `QueryStep` 探活，无果推 `user_inbox_items` 等管理员核账）；
   - 2 条洋葱中间件链 + `tools_search` 动态挂载 MCP 直调 + 85% 自动上下文压缩。
2. **无状态 Codemode（`internal/codemode/`）**：
   - `lyon-core --role=codemode-worker`（`goja`、`GOMEMLIMIT=16MiB` + OS `RLIMIT` + 5s CPU `SIGKILL`、单 Brain `<=4` 并发）；
   - `stdin/stdout` JSON-RPC 回调 Brain 完整工具链 + PG `tool_steps` `codemode_result_json` 确定性重放 + `ErrParked` 挂起续跑。
3. **两轴 `Thread` 路径 A & 路径 B 编排**：
   - 路径 A 工具（全能持久化 Bot）：`bot_create`（硬限 `HUMAN` Turn + Policy 默认 `Ask` + 单 Session `<=8`）、`bot_list`、`bot_send`（按 `tid ASC` 序锁防 AB-BA 死锁、`hop<=8`、`fire_and_forget|blocking|async`、`supersede|reject|queue`、`paths`）、`bot_await_turn`、`bot_read(progress|history_tail)`；
   - 路径 B 工具（当前 Bot 内后台并行）：`spawn_subagent`（`fork_context` 镜像分叉 `<=80%` 复用 Prompt Cache + 半截工具补 `TOOL_FORKED_BEFORE_RESULT` + `isolation: none|worktree|ro|cloud` + `resume_from`）、`get_subagent_output`（非阻塞遥测 / `wait_all` / `wait_any`）、`send_subagent_message`（`steer/queue/interject` + 配额防环）、`kill_subagent`；
   - 协议帧零 LLM 消化 + 250–500ms 工兵合并唤醒 + 防伪造来源信封 + 后台工兵命中 `Ask` Fail-Closed。

### 阶段门禁
- **假模型全场景硬不变量测试套（`go test -race ./internal/core/... ./internal/codemode/...`）**：
  - 覆盖 7 态 Turn & 5 态销毁全路径、AB-BA 并发互发零死锁、无主悬挂检测、绝不重复唤醒、过期/跨 Bot 绝不伪装批准、Codemode 强杀重放与 16MiB/5s OOM 强杀、工兵 Fail-Closed、`stalled` 熔断。

---

## Phase 4：`lyonex` 纯瘦 Go CLI 重构与旧引擎清理

### 交付物
1. **彻底移除旧本地引擎**：删除 `internal/agent/engine.go`、旧本地工具、Landlock、JSONL/WAL store、本地 `sharing`、`hooks`、`agents` 及失效本地命令。
2. **纯瘦客户端实现（`cmd/lyonex` + `internal/cli` + `internal/ui`）**：
   - 实现标准 REST + 双平面 SSE 客户端（零服务端重包、支持 `Last-Event-ID` 断线补帧与 `resync`）；
   - 默认启动自动配对并托管拉起本机 `ws-daemon --mode=local --root .`，退出发 `WithdrawPresence`；支持 `--cloud` 与会话内 `/cloud` 按需拉起云沙箱；
   - 升级 `internal/ui` `StreamPrinter`：按 `step_id` 与子 `thread_id` 并发展示多工具与后台工兵进度、折叠 `thinking.delta`、`turn.usage` 与抗误触审批/提问卡片；
   - 完整落地 REPL 命令（`/bot`、`/swarm`、`/fork`、`/inbox`、`/models`、`/effort`、`/thinking`、`/steer`、`/pause`、`/resume`、`/compact`、`/snapshot`、`/skill`、`Ctrl+C`）及验收子命令（`session`、`ask`、`steer`、`approve`、`mcp trust`、`attach --from-cursor`、`admin reconcile`）。

### 阶段门禁
- `go test -race ./cmd/lyonex/... ./internal/cli/... ./internal/ui/...` 全绿；
- 校验 `go list -deps ./cmd/lyonex` 确认不引入 `pgx`、`go-redis`、`client-go`、`goja`、`grpc` 等服务端重包。

---

## Phase 5：打包、Helm 部署至 `radar-k3d` 与 6 项硬验收

### 交付物
1. **容器镜像与 Helm Chart（`deploy/helm/` + `scripts/deploy-remote.sh`）**：
   - Dockerfile：`lyon-core` 镜像、`ws-dev` 云工作区轻量开发镜像（双 UID + `ws-daemon` + Go/Python/Node/git/docker-cli）、可选 `ws-browser` 镜像（额外预装 Chromium+Playwright）；
   - Helm Chart：`values-k3d.yaml` + `values-prod.yaml` + `values-k3d-local.example.yaml`（PG + Redis + MinIO + 2 Control Plane + 3 Brain + Ingress 路由到 `127.0.0.1:18240`）；
   - 一键同步部署脚本：`rsync` 本机 `/home/ap_14292/new_lyon` → `linyang@100.99.32.117:/home/linyang/lyon_go` → 远程构建二进制与镜像 → `k3d image import -c radar-k3d` → `helm upgrade --install lyon-core ./deploy/helm -n lyon-core --create-namespace -f values-k3d.yaml -f values-k3d-local.yaml`。
2. **远程机 `lyonex` CLI 6 项硬验收实测**（逐项留存验收日志证据）：
   - 硬验收 1：跨 Pod `<200ms` 秒取消 + `TunnelRelay` + `ToolBatchScheduler` 并发滚动池与独占屏障；
   - 硬验收 2：强杀 Brain Pod + `lease_epoch` 拒旧帧 + D5 `UNKNOWN` 落收件箱与管理员 `reconcile` 解锁；
   - 硬验收 3：重启隧道 Pod `keptPty` 断网按 `offset` 续看 + 端侧 `pkg/redact` 脱敏大日志直传 MinIO；
   - 硬验收 4：`codemode-worker` 跨 Pod 强杀 PG Journal 无状态重放 + 恶意脚本 16MiB/5s `SIGKILL`；
   - 硬验收 5：默认 `LOCAL` 6 步通道穿透 `radar-k3d` 80 端口 + AST/防重放/防脏写/软删/秒下线 + 同 Session 按需起 `CLOUD` 跑 Docker；
   - 硬验收 6：路径 A（独立全能 Bot 门禁/冷读/跨 Bot 无死锁）+ 路径 B（`fork_context` 与干净后台工兵独立 `.worktrees/` 并行无锁冲突 + 250ms 合并唤醒 + Fail-Closed）+ 5 态销毁 `QUARANTINED_UNKNOWN` 核账收尾。
