# 07 · 真实部署拓扑、M1/M2 垂直编码切片与 6 项硬验收剧本

> 归属模块：`cmd/`、`deploy/helm/` · 对齐实测环境：[env-dev-test-deploy.md](../docs/env-dev-test-deploy.md) · 依赖总纲：[00-overview.md](./00-overview.md)

---

## 1. Go Multi-Module Monorepo 目录结构（Go 1.24 · 专用分支 `feat/grok-bot-runtime`）

> 编译期通过两个独立 `go.mod` + `internal/` 可见性物理隔离 Runtime 与 Harness，并预置 `scripts/split-publish.sh`（`git subtree split`）支持后续按需分开推送发布。

```text
new_lyon/
├── go.work                           # 本地联合开发工作区（CI 强制 GOWORK=off 独立构建测试）
├── contracts/
│   └── v1/openapi.yaml               # 唯一权威 /v1 REST + 双平面 SSE 契约 (v1.1.0)
├── runtime/                          # 独立 Go Module: github.com/king-ly01/lyon-core
│   ├── go.mod / go.sum
│   ├── cmd/
│   │   ├── lyon-core/                # 单二进制多角色 (--role=control|brain|codemode-worker|s3-dev|all)
│   │   └── ws-daemon/                # 云端容器 & 本地工作区共用 (--mode=cloud|local --root <dir> | hold)
│   ├── api/proto/handsv1/            # 铁契约 3: Cloud & Local 统一双向流 Protobuf
│   ├── pkg/redact/                   # 共享脱敏库 (正则 + 熵值涂黑 [REDACTED])
│   ├── internal/
│   │   ├── core/                     # 五级内核 / Turn FSM / Supervisor / UnknownReconciler / 账号级Bot&Swarm / 预算&证据验收 / Routine
│   │   ├── seams/                    # 核心 Go interface
│   │   ├── middleware/               # 2 条洋葱中间件链 (工兵 Fail-Closed / __git_meta__ 锁 / SpillPolicy)
│   │   ├── gateway/                  # 控制面 :8080 REST+双平面SSE / :8081 内网AI+WebSearch / :9090 Tunnel / :9091 Relay
│   │   ├── hands/                    # os.Root / apply_patch(删除前像) / keptPty / Worktree / mcpwatch / 临时目录回收
│   │   ├── codemode/                 # --role=codemode-worker (goja + stdin/stdout JSON-RPC + PG Journal 重放)
│   │   ├── model/                    # 上游模型适配 + 视觉探针
│   │   └── plugins/                  # store/{pg,memory} · cache/redis · artifact/s3 · provisioner/{k8s,incus} · exechost/tunnel · auth/default · llm/openai · websearch
│   ├── migrations/                   # 0001_init.sql + 0002_bots_swarm_inbox.sql + 0003_grok_bot_account_and_features.sql
│   └── deploy/                       # Dockerfile.core / Dockerfile.workspace / helm/
├── harness/                          # 独立 Go Module: github.com/king-ly01/lyonex (零服务端重依赖)
│   ├── go.mod / go.sum
│   ├── cmd/lyonex/                   # 纯瘦分栏 TUI + Headless CLI 入口
│   └── internal/
│       ├── cli/                      # client (REST+双平面SSE) · daemonctl · headless (-p/exec/review/ask/doctor)
│       ├── store/                    # 单一单向 Reducer (Plane 1 + Plane 2 -> UIState)
│       ├── tui/                      # 左右分栏 TUI (左 Bot 侧边栏 + 右富 Markdown + Ctrl+I 抽屉 + 窄屏折叠)
│       ├── ui/                       # 移植自 v0.12.0 的纯展示层 (markdown/dock/activity/widgets/多平台TTY)
│       └── i18n/                     # 多语言本地化
├── scripts/
│   ├── deploy-remote.sh              # 双模块验证 + 同步部署到 100.99.32.117 (radar-k3d)
│   └── split-publish.sh              # 一键 git subtree split 拆出 runtime/ 或 harness/ 独立分支
├── docs/                             # 最新计划 grok-bot-adaptation-plan-v6.md 与调研归档
└── spec/                             # 00..07 模块化规范
```

---

## 2. 真实开发 / 测试 / 部署环境约束（对齐 `100.99.32.117`）

* **本机开发**：`/home/ap_14292/new_lyon`（Linux `amd64`，Go `1.24.13`），跑 `gofmt`、`go vet ./...`、`go test -race ./...`。
* **测试部署机**：`linyang@100.99.32.117:/home/linyang/lyon_go`（20 核 / 30 GiB RAM，剩余约 **10 GiB**；已装 `go 1.24.3`、`docker 29.5.3`、`k3d`、`kubectl`、`helm`、`psql`；**未装 `incus`**）。
* **集群隔离策略**：复用现有 3 节点 `radar-k3d`（HTTP Ingress `127.0.0.1:18240 -> 80`，StorageClass `local-path`），新建独立 **`lyon-core` namespace**。

### 2.1 `lyon-core` Namespace 组件清单与防崩护栏
1. **有状态底座**：PostgreSQL（初始化 `app_user` 受 RLS 约束 + `brain_worker` 调度角色）、Redis（不持久化）、MinIO。
2. **`control-plane` Deployment**（`--role=control`，`replicas: 2`）：
   * `:8080` REST / 双平面 SSE / 文件网关（挂 Ingress）；
   * `:8081` ClusterIP 内网 AI Gateway & WebSearch/Fetch（**全集群唯一注入 LLM/搜索 Secret 的组件**）；
   * `:9090` `WorkspaceTunnel` gRPC 入口（供云端与本地 `ws-daemon` 反向连入）；
   * `:9091` Headless Service `TunnelRelay`（跨 Control Plane 副本透明转发隧道帧）。
3. **`brain` Deployment**（`--role=brain`，`replicas: 3`，**零 LLM/搜索密钥注入**，`terminationGracePeriodSeconds: 45`）：按需拉起 `--role=codemode-worker`（单 Pod 并发 `<= 4`）。
4. **云工作区 Pod 模板（`K8sPodProvisioner`）**：
   * 主容器双 UID 隔离（`ws-daemon` 跑独立系统 UID `lyon-daemon`，用户命令降权跑 `workspace` UID）；
   * `docker:27-dind-rootless` Sidecar（`seccompProfile: Unconfined` + `/dev/fuse`，共享 `/var/run/dind` socket）；
   * `BaseImage` 只读层预装懒启动 Chromium + Playwright（闲置 2–3 分钟自动退出释放 300–500 MiB）；
   * 强制挂载 **`/dev/shm`（`emptyDir`, `medium: Memory`, `sizeLimit: 256Mi`）** 防 Chromium 崩溃；
   * 保留只读 **`/sys/devices/system/cpu/online`** 防 TCMalloc/Chromium 闪退；若重定向 `npm`/`pip` 缓存，**严禁覆写 `GOMODCACHE`、`PLAYWRIGHT_BROWSERS_PATH`、`XDG_CACHE_HOME`**。

### 2.2 标准发布流（零明文密钥入库）
```sh
# 1. 本机自检并增量同步到测试机
gofmt -l . && go vet ./... && go test -race ./...
rsync -az --exclude='.git' --exclude='values-k3d-local.yaml' ./ linyang@100.99.32.117:/home/linyang/lyon_go/

# 2. 远程构建镜像并导入 radar-k3d
docker build -f deploy/Dockerfile.core -t lyon-core:dev .
docker build -f deploy/Dockerfile.workspace -t lyon-workspace:dev .
k3d image import -c radar-k3d lyon-core:dev lyon-workspace:dev

# 3. Helm 部署（测试 API Key / JWT / 上游 LLM 与搜索密钥全放 .gitignore 的 values-k3d-local.yaml）
helm upgrade --install lyon-core ./deploy/helm -n lyon-core --create-namespace \
  -f deploy/helm/values-k3d.yaml -f deploy/helm/values-k3d-local.yaml
```

---

## 3. V1 两里程碑垂直编码切片（借鉴 `pi` Slice 模式）

### Milestone 1：内核底座 + 双执行面单 Bot 闭环（覆盖硬验收 1–5）
| 切片 | 目标模块 | 交付与验证门禁 |
| :---: | :--- | :--- |
| **S1** | 铁契约落仓（`migrations/0001_init.sql` + `handsv1` proto + `internal/seams/`） | `sqlc` 生成通过、PG 双角色 RLS 单测证明越权查不到行、`protoc` 编译通过 |
| **S2** | `ws-daemon` 双模式（`--mode=cloud\|local`、`os.Root`、`fs.*`+`patch.go`、`keptPty`、`QueryStep`） | 本机集成测试通过断连 `output_offset` 续看、`../` 逃逸拦截、精准 PGID 强杀 |
| **S3** | Control Plane（`:8080` REST/SSE、`:8081` AI Gateway + `web_search/fetch` SSRF 拦截、`:9090/:9091 TunnelRelay`） | 2 副本跨节点 `TunnelRelay` 单测全绿、`web_fetch` 拦截私网/Metadata CIDR 单测全绿 |
| **S4** | Brain 内核（Lease/Fencing、`Turn` 状态机、`RunnerSupervisor` + `stalled` 守卫、2 条洋葱链、`UNKNOWN` 8 次核账、MinIO `SpillPolicy`） | 强杀 Brain 模拟测试证明非幂等写零重跑、进入 `UNKNOWN` 且可 `reconcile` 解锁 |
| **S5** | 无状态 Codemode（`--role=codemode-worker` `goja` + `stdin/stdout` JSON-RPC + PG Journal 重放） | 单测验证 `call_seq=1..2` 命中 PG 重放零重跑、死循环 5s 被 OS `SIGKILL` 不伤 Brain |
| **S6** | `K8sPodProvisioner` + `lyonex` 瘦 CLI（默认 `--local .` + `/cloud wake`）+ `radar-k3d` 部署 | **在 `100.99.32.117` 实测通过硬验收 1–5** |

### Milestone 2：Grok Bot 编排闭环（覆盖硬验收 6 + `I1–I10`）
| 切片 | 目标模块 | 交付与验证门禁 |
| :---: | :--- | :--- |
| **S7** | `migrations/0002_bots_swarm_inbox.sql` + 平级 `bots` + `session_feed` 行锁保序双平面 SSE | 并发压力单测证明 `feed_seq` 零跳号、平级 Bot 仅人类可删 |
| **S8** | `workspace_mounts` + `WorktreeReq`（`__git_meta__` 锁）+ 异步 `swarm_spawn/wait/cancel` + 250ms 合并唤醒 | 2 工兵同容器 `.worktrees/` 并行零锁冲突、非 Git 目录自动降级 `BORROWED_RO` |
| **S9** | `bot_dispatch`（AB-BA 序锁 + 防伪来源信封）+ 统一 "Needs You" 收件箱 + 5 态销毁兼容 `UNKNOWN` | **假模型全场景硬不变量测试套 `I1–I10` 100% 通过** |
| **S10** | `lyonex` CLI 补齐 `/bot`、`/swarm`、`/inbox` 与双平面状态栏 + `radar-k3d` 联调 | **在 `100.99.32.117` 实测通过硬验收 6** |

---

## 4. `radar-k3d`（`100.99.32.117`）6 项硬验收剧本

在 `lyon-core` namespace 拉起 **PG + Redis + MinIO + 2 副本 Control Plane + 3 副本 Brain**，用 `lyonex` CLI 实测通过全部 6 项：

1. **硬验收 1 — 跨副本秒取消 + `TunnelRelay` 转发**：长命令跑在 Brain #1、隧道连在 CP #1，向 CP #2 发 `CANCEL` → `<200ms` 精准强杀该 `(thread_id, step_id)` 进程组且不误伤同容器其他工兵，新 Turn `serial+1` 无旧输出串台。
2. **硬验收 2 — 强杀 Brain Pod + D5 `UNKNOWN` 管理员核账**：非幂等写刚写 `PENDING` 瞬间 `kubectl delete pod --force` → Brain #2 接管标 `UNKNOWN` 并向 `user_inbox_items` 落核账条目；管理员执行 `reconcile` 提交证据后原子解锁。
3. **硬验收 3 — 断网 `keptPty` 续看 + `SpillPolicy` 直传 MinIO**：重启隧道 Pod 期间云工作区长编译不断，重连按 `output_offset` 补齐；>64 KiB 大日志直传 MinIO 绕过 Brain，`lyonex` 凭预签名完整下载。
4. **硬验收 4 — Codemode 跨 Pod 强杀无状态重放**：5 步 Codemode 脚本在 `call_seq=3` 时强杀 Brain #1 → Brain #2 起新 `codemode-worker` 重放，前 2 步命中 PG Journal 零重跑、JS 变量 100% 复原并跑完第 3~5 步；恶意死循环 5s 内被 OS `SIGKILL` 强杀不伤 Brain 主进程。
5. **硬验收 5 — 默认本地 + 按需云端双执行面与安全护栏**：`lyonex --local ./demo` 自动拉起本机 `ws-daemon --mode=local` 反向连入，验证本机零 LLM Key、`../` 逃逸被 `os.Root` 拦截、高危 `exec` 进 Needs You 审批、断连置 `OFFLINE`；再执行 `/cloud wake` 拉起云端沙箱完成 Docker 构建与产物回传。
6. **硬验收 6 — 平级 Bot / 异步 Swarm Worktree 并行 + 5 态销毁 + `I1–I10`**：Primary Bot 委托平级专职 Bot 并拉起 2 个后台 Swarm 工兵在同容器 `.worktrees/` 并行改码无 `.git/index.lock` 冲突，完成后 250ms 合并唤醒并经 `/swarm merge` 审阅合并；验证后台工兵命中 `Ask` 走 Fail-Closed、来源信封转义仿写注入、删除带 `UNKNOWN` 步骤的 Bot 进入 `QUARANTINED_UNKNOWN` 保留核账索引直至解锁后清理，且假模型不变量测试套 `I1–I10` 全绿。
