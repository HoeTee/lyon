# 07 · 真实部署拓扑、契约门禁、v3.0 交付里程碑与 6 项硬验收剧本

> 归属模块：`sdk/`、`runtime/deploy/`、`harness/`、`clients/lyon-bruv/web/`、`plugins/`、`scripts/`、`.agents/skills/lyon-v1-protocol/scripts/check_contract.sh` · 对齐实测环境：[env-dev-test-deploy.md](../docs/env-dev-test-deploy.md) · 依赖总纲：[00-overview.md](./00-overview.md) · 基线版本：v4.7 / v3.0（commit `dbc170e`）

---

## 1. Go 3-Module Monorepo + 独立 Web SPA 目录结构（Go 1.24 · 分支 `feat/grok-bot-runtime`）

> 编译期通过 3 个独立 `go.mod`（`sdk/`、`runtime/`、`harness/`）+ `internal/` 可见性物理隔离协议 SDK、云端内核与端侧 Harness，并预置 `scripts/split-publish.sh`（`git subtree split`）支持按需独立分仓发布。前端轻量图形客户端 `Lyon Bruv` 独立位于 `clients/lyon-bruv/web/`，与 `lyon-core` 零耦合，仅通过 `/v1` 协议通信。

```text
new_lyon/
├── go.work                               # 本地三模块联合开发工作区（CI 强制 GOWORK=off 独立构建测试）
├── contracts/
│   └── v1/openapi.yaml                   # 唯一权威 /v1 REST + 双平面 SSE 契约
├── sdk/                                  # 独立 Go Module: github.com/king-ly01/lyon-sdk（零外部依赖！）
│   ├── go.mod                            # 严禁任何 require 指令（由 check_contract.sh 强门禁）
│   ├── pluginv1/                         # Handle[Req,Resp] / ToolContract / RegisterReq / HookSpec / MarketIndex
│   ├── wirev1/                           # 共享线协议结构（含 WorkspacePkgState）
│   └── redact/                           # 共享纯标准库脱敏原语
├── runtime/                              # 独立 Go Module: github.com/king-ly01/lyon-core
│   ├── go.mod / go.sum
│   ├── cmd/
│   │   ├── lyon-core/                    # 单二进制多角色 (--role=control|brain|codemode-worker|s3-dev|all)
│   │   └── ws-daemon/                    # 云端容器 & 本地工作区共用 (--mode=cloud|local --root <dir> | hold)
│   ├── api/proto/handsv1/                # 铁契约 3: Cloud & Local 统一双向流 Protobuf (含 WorkspacePkgReq=22)
│   ├── pkg/redact/                       # 服务端脱敏库（正则 + 熵值涂黑 [REDACTED]）
│   ├── internal/
│   │   ├── bootstrap/                    # secrets.go: LYON_DEV_MODE Fail-Closed 密钥启动门禁
│   │   ├── core/                         # 五级内核 / Turn FSM / Supervisor / 24 固定工具 / 账号级 Bot&Swarm / Routine
│   │   ├── crypto/secretbox/             # LYON_CREDENTIAL_KEY 派生凭据加解密盒 (v1: 密文)
│   │   ├── netguard/                     # DNS + Dial Control + Redirect 三重 SSRF 防护客户端
│   │   ├── pluginbus/                    # 单一真相源 Registry(atomic.Pointer) + jsonschema/v6 + 单一 Invoker
│   │   ├── market/                       # yaml.v3 市场索引 / GitHub 打包 / 10s 远程 MCP 预提交 ListTools() 探针
│   │   ├── seams/                        # 核心 Go interface（含 PackageStore / WakePubSub）
│   │   ├── middleware/                   # 2 条洋葱中间件链（分键熔断 / 工兵 Fail-Closed / __git_meta__ 锁 / SpillPolicy）
│   │   ├── gateway/                      # :8080 REST+双平面SSE(shutdownCh)+Cookie+SPA / :8081 AI+MCP Pool+Registry / :9090/:9091
│   │   ├── hands/                        # os.Root / apply_patch / keptPty / Worktree / mcpwatch(bwrap+16KiB环+4并发) / workspace_pkg(.prev回滚)
│   │   ├── codemode/                     # --role=codemode-worker (goja + stdio JSON-RPC + PG Journal 重放)
│   │   ├── model/                        # 上游模型适配 + 视觉探针
│   │   └── plugins/                      # store/{pg,memory} · cache/redis · artifact/s3 · provisioner/{k8s,incus} · exechost/tunnel · auth/default · llm/openai · mcpclient · websearch
│   ├── migrations/                       # PG17 迁移 0001_init.sql .. 0009_plugin_output_schema.sql (FORCE RLS)
│   ├── web/                              # 预构建 Lyon Bruv Web SPA 静态产物目录（供 Dockerfile.core 无 Node COPY）
│   ├── dist/                             # 5 平台客户端交叉编译分发产物 (linux/darwin/windows)
│   └── deploy/                           # Dockerfile.core (无 Node) / Dockerfile.workspace / Dockerfile.workspace-base / helm/
├── harness/                              # 独立 Go Module: github.com/king-ly01/lyon-harness（零服务端重依赖）
│   ├── go.mod / go.sum
│   ├── cmd/
│   │   ├── lyonbruv/                     # 唯一规范分栏 TUI (16 斜杠命令) + Headless CLI 入口
│   │   └── lyonbruv-skydive/             # Windows 桌面快捷启动器
│   └── internal/
│       ├── cli/                          # client(REST+双平面SSE) · per-dir local_daemon · oneshot/repl/auth/plugin/repo/models
│       ├── store/                        # 单一单向 Reducer (Plane 1 + Plane 2 -> UIState)
│       ├── tui/                          # 分栏 TUI（16 规范斜杠命令 + 左 Bot 侧边栏 + Ctrl+I 抽屉 + 窄屏折叠）
│       ├── ui/                           # 纯展示层（markdown/dock/activity/widgets/多平台 TTY）
│       └── i18n/                         # 中英双语本地化
├── clients/
│   └── lyon-bruv/web/                    # 独立 Lyon Bruv 轻量图形 SPA (Vite + React + TypeScript, 纯 /v1 + Cookie/Bearer + 双平面 SSE)
├── plugins/                              # 内置能力市场目录 (index.yaml · browser · grill-me · shipwright · skydive-win)
├── scripts/
│   ├── deploy-remote.sh                  # 3 模块验证 + 5 平台编译 + SPA 预构建 + radar-k3d 部署
│   └── split-publish.sh                  # 一键 git subtree split 拆出独立模块分支
├── .agents/skills/lyon-v1-protocol/scripts/
│   └── check_contract.sh                 # 7 步强契约门禁脚本
├── docs/                                 # 架构演进与验收记录
└── spec/                                 # 00..07 模块化规范 + architecture.html / flows.html
```

---

## 2. 真实部署拓扑、无 Node 容器构建与安全运行时护栏（对齐 `100.99.32.117`）

* **本机开发**：`/home/ap_14292/new_lyon`（Linux `amd64`，Go `1.24`），在 `sdk/`、`runtime/`、`harness/` 三模块分别以 `GOWORK=off` 跑 `gofmt`、`go vet ./...`、`go test -race ./...`。
* **测试部署机**：`linyang@100.99.32.117:/home/linyang/lyon_go`（20 核 / 30 GiB RAM，剩余约 **10 GiB**；已装 Go 1.24、Docker、k3d、kubectl、Helm、psql、Node/npm；复用 3 节点 `radar-k3d`，部署于独立 **`lyon-core` namespace**）。

### 2.1 无 Node `runtime/deploy/Dockerfile.core` 与 SPA 分发流水线
* **`Dockerfile.core` 严格无 Node.js**：第一阶段基于 `golang:1.24-bookworm` 仅拷贝 `sdk/` 与 `runtime/` 以 `GOWORK=off` 编译静态二进制 `lyon-core` 与 `ws-daemon`；第二阶段基于 `alpine:3.20`（非 root UID `10001`）仅拷贝：
  * `/usr/local/bin/lyon-core`、`/usr/local/bin/ws-daemon`
  * `COPY runtime/migrations /app/migrations`
  * `COPY runtime/dist /app/downloads`
  * **`COPY runtime/web /app/web`**（由构建宿主机或 `scripts/deploy-remote.sh` 预先在 `clients/lyon-bruv/web/` 执行 `npm run build` 并拷贝至 `runtime/web/`）
  * `COPY plugins /app/plugins`
* **零 Node 攻击面收益**：生产与测试容器镜像不携带任何 Node / npm 运行时依赖，构建速度快且镜像体积极小。

### 2.2 `lyon-core` Namespace 组件清单、Helm 注入与优雅排水
1. **有状态底座**：PostgreSQL 17（`0001..0009` 迁移 + `app_user` `FORCE RLS` + `brain_worker` 调度角色）、Redis 7（纯加速对讲机，不持久化）、MinIO / S3 / OSS / COS。
2. **`control-plane` Deployment**（`--role=control`，`replicas: 2`，`terminationGracePeriodSeconds: 45`）：
   * **环境变量**：固定注入 **`LYON_WEB_DIR=/app/web`**、**`MIGRATIONS_DIR=/app/migrations`**、`WORKSPACE_SHM_SIZE`（默认 **`512Mi`**）、`WORKSPACE_IDLE_HIBERNATE_MINUTES`（默认 `30`）；
   * **Secret 注入**：挂载 `lyon-infra-secrets`（含 **`LYON_CREDENTIAL_KEY`** 映射自 `.Values.secrets.credentialKey`、`JWT_SECRET`、`INTERNAL_AI_TOKEN`、PG/MinIO 凭据）与 **`lyon-control-ai-secrets`**（**全集群唯一注入 LLM / WebSearch Secret 的组件**）；
   * **4 监听端口**：`:8080`（REST + Bearer/HttpOnly Cookie `lyon_session` + SPA `/app/web` + 双平面 SSE 含 Redis `WakePubSub`）、`:8081`（ClusterIP 内网 AI GW / WebSearch / 租户隔离 `mcpclient.Pool` / `/internal/v1/registry/{register,heartbeat}`）、`:9090`（`WorkspaceTunnel` gRPC）、`:9091`（Headless `TunnelRelay` 跨副本转发 + 死连接淘汰）；
   * **SSE `shutdownCh` 优雅排水**：滚动升级收到 `SIGTERM` 时，`ControlPlane.Shutdown()` 先停止 `PluginRegistry.StartSyncLoop`，随即调用 **`Public.BeginShutdown()`** 关闭 `shutdownCh`，触发所有活跃 Plane 1 / Plane 2 / 账号看板 SSE 流立即退出排空，再执行 `http.Server.Shutdown()`、关闭 `:8081` `MCPPool` 与 `Hub`，实现零悬挂滚更。
3. **`brain` Deployment**（`--role=brain`，`replicas: 3`，**零 LLM / 搜索密钥注入**，`terminationGracePeriodSeconds: 45`）：仅挂载 `lyon-infra-secrets` 中的 PG/Redis/内部令牌，按需拉起 `--role=codemode-worker`（单 Pod 并发 `<= 4`）。
4. **`LYON_DEV_MODE` Fail-Closed 启动门禁（`runtime/internal/bootstrap/secrets.go`）**：
   * 生产环境默认未设置 `LYON_DEV_MODE`（或非 `true`）时，`ValidateSecrets(role)` 在监听任何端口前强校验：`control`/`all` 必填 `JWT_SECRET` 与 `LYON_CREDENTIAL_KEY`；拆分角色 `control`/`brain` 必填 `INTERNAL_AI_TOKEN`；配置了 `MINIO_ENDPOINT`/`OSS_ENDPOINT` 时必填对应 AK/SK。任一缺失立即 Fail-Closed 退出启动；
   * 仅显式设置 **`LYON_DEV_MODE=true`** 时允许回退至开发占位值并打印明确 `WARN` 日志（生产禁止开启）。
5. **云工作区 Pod 模板（`K8sPodProvisioner`）**：双 UID 隔离 + 可选 `docker:27-dind-rootless` Sidecar + 懒启动 Chromium/Playwright（`Dockerfile.workspace-base`）+ **`/dev/shm`（默认 `512Mi`）** + `NetworkPolicy` 出口限制。

### 2.3 标准发布流（`scripts/deploy-remote.sh`，零明文密钥入库）
```sh
# 一键执行 4 步发布流（可选 --rebuild-base 重建含 Chromium 的重基础镜像）
./scripts/deploy-remote.sh

# 等价核心动作：
# 1. 本地 3 模块独立质量门禁 (GOWORK=off): sdk/ + runtime/ + harness/ 的 gofmt + go vet + go test -race
# 2. rsync 同步单仓至测试机（强制排除 runtime/deploy/helm/values-k3d-local.yaml 等本地密钥文件）
# 3. 远程交叉编译 5 平台 lyonbruv + ws-daemon + Windows lyonbruv-skydive.exe 至 runtime/dist/，
#    在 clients/lyon-bruv/web/ 执行 npm run build 产出至 runtime/web/，
#    构建无 Node 的 lyon-core:dev 与 lyon-workspace:dev 并导入 radar-k3d 三节点
# 4. helm upgrade --install lyon-core ./runtime/deploy/helm -n lyon-core \
#      -f runtime/deploy/helm/values-k3d.yaml -f runtime/deploy/helm/values-k3d-local.yaml
```

---

## 3. `check_contract.sh` 7 步强契约门禁

每次提交或合并前必须运行 `.agents/skills/lyon-v1-protocol/scripts/check_contract.sh`（全部 7 步通过输出 `CONTRACT_CHECK_ALL_PASS`）：

| 步骤 | 门禁内容 | 强制规则 |
| :---: | :--- | :--- |
| **1/7** | OpenAPI 契约核心路由校验 | 确认 `contracts/v1/openapi.yaml` 存在并覆盖 `/healthz`、`/v1/capabilities`、`/v1/events`、`/v1/sessions/{sid}`、`/v1/bots`、`/v1/me/primary-bot`、`/v1/threads/{tid}/{turns,snapshot,history,events}`、`/v1/inbox`、`/v1/me/memories`、`/v1/bots/{bid}/schedules`、`/v1/me/webhooks` 等核心路由 |
| **2/7** | **`sdk/` 零外部依赖校验** | 禁止 `sdk/go.mod` 出现任何 `require` 指令；`go list` 校验全部源码与测试仅导入 Go 标准库或 `github.com/king-ly01/lyon-sdk/*` |
| **3/7** | **Harness 零服务端依赖 & 入口收敛校验** | **硬禁任何历史旧入口目录**：`harness/cmd/{lyon,lyonex,lyon-skydive,lysen,lysen-skydive}` 不得存在（仅允许 `cmd/lyonbruv` 与 `cmd/lyonbruv-skydive`）；禁止引入 `lyon-core\|pgx\|redis\|goja\|grpc\|k8s.io\|aws-sdk\|mvdan\|yaml.v3\|jsonschema`；禁止 `internal/ui/` 引用引擎内部包 |
| **4/7** | **`handsv1` Proto ↔ Go Codec 字段同步校验** | 校核 `tunnel.proto` 与 `handsv1.go` 同步包含 `action_sha`、`DELETE`、`refuse_unread`、`stdin_data`、`workspace_pkg`、`WorkspacePkgReq` |
| **5/7** | `sdk/` 独立构建与竞态测试 | `cd sdk && GOWORK=off go vet ./... && GOWORK=off go test -race -count=1 ./...` |
| **6/7** | `runtime/` 独立构建与竞态测试 | `cd runtime && GOWORK=off go vet ./... && GOWORK=off go test -race -count=1 ./...` |
| **7/7** | `harness/` 独立构建与竞态测试 | `cd harness && GOWORK=off go vet ./... && GOWORK=off go test -race -count=1 ./...` |

---

## 4. 已完成交付里程碑（M1/M2 + v3.0 PR-1..PR-6 与 `dbc170e` 集成闭环）

### 4.1 底座里程碑（M1 & M2，已全部合入）
* **M1（S1–S6）**：`0001_init.sql`（17 表 + 双角色 RLS）、`handsv1` 协议、`ws-daemon` 双模式、Control Plane 4 端口、Brain 零密钥（Lease/Fencing、`UNKNOWN` 核账、`goja` `codemode-worker`）、`K8sPodProvisioner` 与双执行面闭环。
* **M2（S7–S10）**：`0002`–`0006` 迁移（平级 Bot、账号级 Primary Bot、Swarm 1:N Worktree、Needs You 收件箱、多用户认证与动态模型/仓库绑定、三层技能与 MCP v2）、`I1–I10` 假模型不变量测试套。

### 4.2 v3.0 平台化与双产品里程碑（PR-1..PR-6 + `dbc170e`，已全部验收通过）
| 阶段 | 提交 / 主题 | 核心交付与验收证据 |
| :---: | :--- | :--- |
| **PR-1** | 品牌统一、Session 生命周期与 CLI 重构 | 统一平台名 **Lyon**、双形态产品 **Lyon Bruv** 与唯一 CLI **`lyonbruv`**（清除旧入口）；完善 agy Session 生命周期与 per-dir daemon 管理 |
| **PR-2** | TUI 精简与 P0 缺陷清零 | 收敛 `lyonbruv` TUI 至 **16 个规范斜杠命令**，修复 6 项 P0 交互与渲染缺陷 |
| **PR-3** | Go 插件总线与包回滚闭环 | 落地零依赖 `sdk/pluginv1`、`runtime/internal/pluginbus/`（`atomic.Pointer` Snapshot + `jsonschema/v6` 双向校验）、迁移 `0007`–`0009`、24 工具尾增 `plugin_invoke`、`:8081` 租户隔离 `mcpclient.Pool`、`market` `yaml.v3` + 10s 远程 MCP `ListTools()` 探针、`ws-daemon` `<pkg>.prev` + `managed_mcp.json` 原子回滚 |
| **PR-4** | 安全与性能深度加固 | 落地 `LYON_DEV_MODE` Fail-Closed 密钥、`bwrap` MCP 沙箱（`LYON_MCP_SANDBOX_REQUIRED`）、`netguard` 下载 SSRF + `LYON_ARTIFACT_TRUSTED_HOSTS`、`:8081` 全量审计（`web.search`/`web.fetch`/`mcp.call`）与禁明文 `resolveMCPSecret`、SSE `shutdownCh` 排水 + Redis Pub/Sub 唤醒、Inbox Keyset 分页、Policy 单 SQL 判定、`:9091` Relay 死连接淘汰、16 KiB `stderrRingBuffer` + 4 并发 `DiscoverTools` |
| **PR-5** | `/v1` Web 客户端增量前置 | 在 `/v1` 无破坏性新增 HttpOnly Cookie（`lyon_session`）与 `cookie_auth` 探测、CORS 白名单、OAuth `device_name` 与 `:8080` 静态 SPA 服务 |
| **PR-6** | 独立 `Lyon Bruv` Web SPA 客户端 | 新增 `clients/lyon-bruv/web/`（Vite + React + TypeScript），覆盖登录/OAuth、多 Bot 侧边栏、双平面 SSE 流式对话、Needs You 审批、能力市场、记忆/技能/定时任务管理 |
| **集成收口** | `dbc170e` 8 维联调闭环 | 补齐 Helm `LYON_CREDENTIAL_KEY`、无 Node `Dockerfile.core` + `deploy-remote.sh` SPA 流水线、`ControlPlane` 启动 `PluginRegistry.StartSyncLoop`、预登录 `cookie_auth` 探测与 OAuth `device_name` 透传；`check_contract.sh` 7/7 全绿 |

---

## 5. `radar-k3d`（`100.99.32.117`）6 项硬验收剧本

在 `lyon-core` namespace 拉起 **PG17 + Redis + MinIO + 2 副本 Control Plane + 3 副本 Brain**，同时以 **`lyonbruv` CLI** 与 **`Lyon Bruv` Web SPA** 实测验证全部 6 项：

1. **硬验收 1 — 跨副本秒取消 + `TunnelRelay` 转发与死连接淘汰**：长命令跑在 Brain #1、隧道连在 CP #1，向 CP #2 发 `CANCEL` → `<200ms` 精准强杀 `(thread_id, step_id)` 进程组且不误伤同容器其他工兵，新 Turn `serial+1` 无旧输出串台；强杀对端 CP Pod 后 `:9091` 自动淘汰死连接并重路由。
2. **硬验收 2 — 强杀 Brain Pod + D5 `UNKNOWN` 管理员核账**：非幂等写刚写 `PENDING` 瞬间 `kubectl delete pod --force` → Brain #2 接管标 `UNKNOWN` 并向 `user_inbox_items` 落核账条目；管理员执行 `reconcile` 提交证据后原子解锁。
3. **硬验收 3 — 断网 `keptPty` 续看 + `SpillPolicy` 直传对象存储**：重启隧道 Pod 期间云工作区长编译不断，重连按 `output_offset` 补齐；>64 KiB 大日志直传 MinIO/OSS/COS 绕过 Brain，`lyonbruv` / Web SPA 凭预签名完整下载，且滚更时 SSE 经 `shutdownCh` 秒级排空。
4. **硬验收 4 — Codemode 跨 Pod 强杀无状态重放**：5 步 Codemode 脚本在 `call_seq=3` 时强杀 Brain #1 → Brain #2 起新 `codemode-worker` 重放，前 2 步命中 PG Journal 零重跑、JS 变量 100% 复原并跑完第 3~5 步；恶意死循环 5s 内被 OS `SIGKILL` 强杀不伤 Brain 主进程。
5. **硬验收 5 — 双执行面安全护栏 + 插件总线与包原子回滚**：`lyonbruv --local ./demo` 自动在 per-dir 状态目录拉起本机 `ws-daemon --mode=local` 反向连入，验证本机零 LLM 密钥、`../` 逃逸被 `os.Root` 拦截、`bwrap` 沙箱与 `netguard` SSRF 防护生效、损坏的 `WorkspacePkgReq` 原子回滚至 `<pkg>.prev` 与旧 `managed_mcp.json`；再调用 `plugin_invoke` 验证 `jsonschema/v6` 双向校验与 `:8081` 租户隔离 `mcpclient.Pool` 审计留痕。
6. **硬验收 6 — 平级 Bot / 异步 Swarm Worktree 并行 + 5 态销毁 + `I1–I10`**：Primary Bot 委托平级专职 Bot 并拉起 2 个后台 Swarm 工兵在同容器 `.worktrees/` 并行改码无 `.git/index.lock` 冲突，完成后 250ms 合并唤醒并审阅合并；验证后台工兵命中 `Ask` 走 Fail-Closed、来源信封转义仿写注入、删除带 `UNKNOWN` 步骤的 Bot 进入 `QUARANTINED_UNKNOWN` 保留核账索引直至解锁后清理，且假模型不变量测试套 `I1–I10` 与 `check_contract.sh` 7 步门禁 100% 全绿。
