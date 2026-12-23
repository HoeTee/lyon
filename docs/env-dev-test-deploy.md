# 开发、测试与部署环境说明书

> **核实日期**：2026-12-23 · **分支与代码基线**：`feat/grok-bot-runtime` @ `dbc170e`（`Lyon v4.6.0` · OpenAPI `/v1` `v1.1.0`）

## 1. 环境分工总览

| 角色 | 所在机器 / 路径 | 用途说明 |
| :--- | :--- | :--- |
| **本机开发环境** | `/home/ap_14292/new_lyon` | 编码、3 模块独立单测（`GOWORK=off go vet` / `go test -race`）、`check_contract.sh` 7/7 契约门禁、`clients/lyon-bruv/web/` Vitest & TypeScript 检查 |
| **远程测试与部署机** | `linyang@100.99.32.117:/home/linyang/lyon_go` | `rsync` 增量同步、Node.js 22 构建 Web SPA、编译 `lyonbruv`/`ws-daemon`/多平台下载包、构建 `lyon-core:dev` & `lyon-workspace:dev` 并导入 `radar-k3d`、Helm / `kubectl` 部署与实机验收 |

---

## 2. 本机与 Monorepo 结构核实

- **OS / Arch**：Linux `amd64`
- **Go 工具链**：`/usr/local/go/bin/go`（Go `1.24`，非登录 shell 需设置 `PATH="$PATH:/usr/local/go/bin"` 与 `GOTOOLCHAIN=local`）
- **5 目录 Monorepo（3 个独立 Go 模块 + 独立 Web 前端）**：
  - `contracts/v1/openapi.yaml`：`/v1` REST + Dual-Plane SSE 唯一契约真源
  - `sdk/`：`module github.com/king-ly01/lyon-sdk`（零外部依赖）
  - `runtime/`：`module github.com/king-ly01/lyon-core`（入口 `cmd/lyon-core`、`cmd/ws-daemon`，PG 迁移 `migrations/0001_init.sql` ~ `0009_plugin_output_schema.sql`）
  - `harness/`：`module github.com/king-ly01/lyon-harness`（入口 `cmd/lyonbruv`、`cmd/lyonbruv-skydive`）
  - `clients/lyon-bruv/web/`：独立 React 19 + Vite + Tailwind v4 SPA（不进入 `go.work`，也不让 `Dockerfile.core` 引入 Node.js 运行时）

---

## 3. 远程测试/部署机实测拓扑（`linyang@100.99.32.117`）

### 3.1 主机与工具链
- **主机**：`king-ly-u`（Ubuntu `x86_64`，`20` 核 CPU / `30 GiB` 内存 + `8.0 GiB` Swap）
- **工作目录**：`/home/linyang/lyon_go`（非交互 SSH 需补充 `PATH="$PATH:/usr/local/go/bin:/home/linyang/.local/bin"`）
- **工具链**：`go 1.24`、`docker`、`k3d`、`kubectl`、`helm`、`psql`、**Node.js 22 / npm**（用于构建 `clients/lyon-bruv/web/`）；未安装 `incus`，集群统一走 `K8sPodProvisioner`（`PROVISIONER_BACKEND=k8s`）。

### 3.2 宿主机二进制与配置硬隔离（严禁触碰个人环境）
远程部署脚本 `scripts/deploy-remote.sh` 与安装脚本严格遵守以下隔离边界：
- **仅安装/更新**：`/home/linyang/.local/bin/lyonbruv` 与 `/home/linyang/.local/bin/ws-daemon`（同时交叉编译 5 平台客户端与 `windows-amd64/lyonbruv-skydive.exe` 至 `runtime/dist/`，由镜像打入 `/app/downloads`）。
- **绝不覆盖或读写**：`/home/linyang/.local/bin/lyon`、`/home/linyang/.local/bin/lyonex`、`~/.config/lyon/` 及 `~/.lyon/`。
- **新客户端本地路径**：
  - 配置文件：`~/.config/lyonbruv/config.json`
  - 本机 `ws-daemon` 状态目录：`${XDG_STATE_HOME:-$HOME/.local/state}/lyonbruv/daemon/dirs/<sha256(absDir)[:12]>/`

### 3.3 `radar-k3d` 集群与 `lyon-core` Namespace 拓扑
复用现有 3 节点 `radar-k3d` 集群（`k3d-radar-k3d-server-{0,1,2}`，`172.18.0.2`~`4`，默认 StorageClass `local-path`），所有组件部署在独立 `lyon-core` namespace：

| 组件 | 副本 / 类型 | 端口与暴露方式 | 关键职责 |
| :--- | :--- | :--- | :--- |
| `lyon-control-plane` | Deployment（`replicas: 2`，`--role=control`） | `:8080`（NodePort **`30808`**，REST/SSE + Web SPA）、`:8081`（内网 AI Gateway & 插件注册中心）、`:9090`（NodePort **`30909`**，gRPC Tunnel）、`:9091`（Headless `lyon-control-relay`） | 唯一挂载 `lyon-control-ai-secrets`；挂载 `LYON_WEB_DIR=/app/web` 托管 `Lyon Bruv` Web 客户端；优雅停机 `terminationGracePeriodSeconds: 45` 配合 `shutdownCh` 秒级排空 SSE |
| `lyon-brain` | Deployment（`replicas: 3`，`--role=brain`） | 无对外端口，经 `:8081` 调用 AI Gateway、经 `:9091` 转发隧道 | **零 LLM / WebSearch 密钥注入**；运行 Agent 状态机、`pluginbus` 调用与 `goja` CodeMode Worker（`MAX_CODEMODE_WORKERS=4`） |
| `lyon-postgres` | Deployment（`replicas: 1`，`postgres:17-bookworm`） | `:5432` | 存储全部业务表与 RLS 策略（启动自动执行 `/app/migrations/0001`–`0009`）；`values-k3d.yaml` 默认 `useEmptyDir: true`（见第 6 节保护注意事项） |
| `lyon-redis` | Deployment（`redis:7.4.2-alpine`） | `:6379` | SSE Pub/Sub 事件唤醒、插件注册心跳 TTL（`rt:plugin:hb:{id}`）与状态缓存 |
| `lyon-minio` | Deployment（可选，开发内置） | `:9000`（NodePort **`30900`**） | S3 兼容对象存储（`MINIO_BUCKET=lyon-artifacts`）；生产可直接切换腾讯云 COS（见第 5 节） |
| 云端工作区 Pod | `K8sPodProvisioner` 按需创建（`lyon-workspace:dev`） | 反向连接 `lyon-control-tunnel:9090` | Debian Bookworm + Chromium/Playwright + `ws-daemon`（独立 UID `10001`/`10002`），默认 5Gi PVC、512Mi `/dev/shm`、闲置 30 分钟休眠 |

---

## 4. `Lyon Bruv` Web SPA 构建与同源托管

1. **宿主机 Node.js 22 构建**：`scripts/deploy-remote.sh` 在 `clients/lyon-bruv/web/` 执行 `npm install --no-audit --no-fund && npm run build`，将编译产物（~100.7KB gzip）复制到 `runtime/web/`。
2. **零 Node.js 运行时镜像**：`runtime/deploy/Dockerfile.core` 直接 `COPY runtime/web /app/web`，最终运行镜像仍为极简 `alpine:3.20`（非 root UID `10001`）。
3. **控制面同源托管**：`runtime/deploy/helm/templates/control-plane.yaml` 设置 `LYON_WEB_DIR=/app/web`，控制面在 `http://<host>:30808/` 直接提供 SPA 静态资源与 History fallback，并严格放行 `/v1/`、`/admin/`、`/healthz`、`/readyz`、`/downloads/`、`/install.*` 路由不劫持。

---

## 5. 密钥治理（Fail-Closed）、对象存储与隧道端点

> **安全红线**：严禁将任何真实 API Key、数据库密码、签名密钥或云厂商凭据写入 Git 仓库或文档；远程集群的真实覆盖配置仅存放于 `.gitignore` 忽略的 `runtime/deploy/helm/values-k3d-local.yaml`（权限 `0600`）。

### 5.1 Fail-Closed 密钥校验（`runtime/internal/bootstrap/secrets.go`）
生产模式下 `lyon-core` 默认 **Fail-Closed**（未配置必需密钥直接拒绝启动）：

| 适用角色 | 必需环境变量（占位名） | 说明 |
| :--- | :--- | :--- |
| `control` / `all` | `JWT_SECRET`、`LYON_CREDENTIAL_KEY` | JWT 签发密钥与服务端凭据加密主密钥（对应 Helm `secrets.jwtSecret`、`secrets.credentialKey`） |
| `control` / `brain` | `INTERNAL_AI_TOKEN` | 控制面 `:8081` 内网鉴权令牌（对应 Helm `secrets.internalAiToken`） |
| 启用对象存储时 | `MINIO_ROOT_USER` / `MINIO_ROOT_PASSWORD`（或 `OSS_ACCESS_KEY_ID` / `OSS_ACCESS_KEY_SECRET`） | 配置了 `MINIO_ENDPOINT` / `OSS_ENDPOINT` 时强制非空 |
| 仅本地开发 | `LYON_DEV_MODE=true` | **仅显式设为 `true` 时**允许使用开发回退密钥并输出 `WARN` 日志；集群与生产环境严禁开启 |

Helm Secret 严格拆分为两张（`runtime/deploy/helm/templates/secrets.yaml`）：
- **`lyon-infra-secrets`**：基础设施与控制面认证凭据（`POSTGRES_PASSWORD`、`PG_*_DSN`、`MINIO_ROOT_*`、`JWT_SECRET`、`LYON_CREDENTIAL_KEY`、`INTERNAL_AI_TOKEN`、`USER_API_KEY`、`ADMIN_API_KEY`）。
- **`lyon-control-ai-secrets`**：上游模型与搜索凭据（`LLM_PROVIDER`、`LLM_BASE_URL`、`LLM_API_KEY`、`LLM_DEFAULT_MODEL`、`WEB_SEARCH_PROVIDER`、`WEB_SEARCH_API_KEY`），**仅挂载到 `lyon-control-plane`，`lyon-brain` 严禁引用**。

### 5.2 腾讯云 COS / S3 对象存储与 `PUBLIC_TUNNEL_ENDPOINT`
- **对象存储切换（MinIO ↔ 腾讯云 COS）**：
  - `runtime/internal/plugins/artifact/s3/s3.go` 为纯 Go SigV4 客户端，读取 `MINIO_ENDPOINT`（回退 `OSS_ENDPOINT`）、`MINIO_PUBLIC_ENDPOINT`（回退 `OSS_PUBLIC_ENDPOINT`）、`MINIO_BUCKET`（回退 `OSS_BUCKET`）、`MINIO_REGION`（回退 `OSS_REGION`）及对应密钥环境变量。
  - 当端点指向腾讯云 COS（如 `https://cos.<region>.myqcloud.com`）时，自动启用 VirtualHost-Style 并从域名推断 Region；使用内置 MinIO 时，若 `ws-daemon` 需拉取集群内网预签名地址，通过 `LYON_ARTIFACT_TRUSTED_HOSTS` 显式放行受信主机（`netguard` 仍硬封 `169.254.169.254` 等云元数据地址）。
  - 浏览器直传大附件（Web 客户端预签名 `PUT`）需确保目标 Bucket（MinIO 或 COS）已放行对应源站的 `PUT` / `GET` CORS 规则。
- **`PUBLIC_TUNNEL_ENDPOINT`**：
  - 定义本机 `ws-daemon` 连接控制面 gRPC 隧道的外部可达地址（`control-plane.yaml` 注入，对应 `values-k3d.yaml` 的 `controlPlane.publicTunnelEndpoint`）。
  - 集群内默认 `172.18.0.2:30909`；如需让本机/跨网段开发者客户端通过 Tailscale 或宿主机直连隧道，需在 `values-k3d-local.yaml` 中覆盖为外部可达地址（例如 `<remote_host>:30909`）。

---

## 6. 标准部署与安全滚动重启指南（保护 EmptyDir Postgres）

### 6.1 本机提交前门禁
```bash
# 1. Go 3 模块契约、依赖隔离、go vet 与 -race 竞态测试（7/7）
bash .agents/skills/lyon-v1-protocol/scripts/check_contract.sh

# 2. Lyon Bruv Web 客户端类型检查、单测与生产构建
(cd clients/lyon-bruv/web && npm run typecheck && npm run test && npm run build)
```

### 6.2 全量同步与部署（`scripts/deploy-remote.sh`）
```bash
# 常规发布（复用已缓存的 lyon-workspace-base:bookworm-pw 基底镜像）
bash scripts/deploy-remote.sh

# 仅在修改 runtime/deploy/Dockerfile.workspace-base 时加 --rebuild-base
bash scripts/deploy-remote.sh --rebuild-base
```
脚本自动完成：本地 3 模块 `-race` 自检 → `rsync` 同步（自动排除 `values-k3d-local.yaml`）→ 远程构建 `lyonbruv` / `ws-daemon` / 5 平台下载包 / Web SPA → 构建并导入 `lyon-core:dev` 与 `lyon-workspace:dev` 到 3 个 k3d 节点 → `helm upgrade --install` + 滚动重启 `control-plane` 与 `brain`。

### 6.3 安全更新决策：`kubectl rollout restart` vs `helm upgrade`

> **重要警示（`useEmptyDir: true` 数据保护）**：`runtime/deploy/helm/values-k3d.yaml` 默认启用 `useEmptyDir: true`，此时 `lyon-postgres` 使用 `emptyDir: {}` 卷。**只要 `lyon-postgres` Pod 被重建，库内数据（账号、会话、Bot、插件安装记录）即会清空！**

| 变更场景 | 推荐操作 | 对 EmptyDir Postgres 的影响 |
| :--- | :--- | :--- |
| **仅更新 Go 后端 / Web SPA 代码**（无 Helm 模板、Secret 或 Values 改动） | 构建并导入 `lyon-core:dev` / `lyon-workspace:dev` 后，仅执行：<br>`kubectl -n lyon-core rollout restart deploy/lyon-control-plane deploy/lyon-brain` | **完全保留现有 Postgres 数据**；受益于 `shutdownCh`，SSE 连接秒级排空，无需等待 35s 强杀。 |
| **修改了 Helm 模板 / `secrets.yaml` / `values-k3d*.yaml`** | 执行 `helm upgrade --install lyon-core ./runtime/deploy/helm -n lyon-core -f runtime/deploy/helm/values-k3d.yaml -f runtime/deploy/helm/values-k3d-local.yaml` | 若未改动 `lyon-postgres` Pod 模板，Postgres 不会重建；**若改动了 Postgres 模板或 Secret 导致重建，请务必先 `pg_dump` 备份，或在 `values-k3d-local.yaml` 将 `useEmptyDir: false` 切至 `local-path` PVC 持久化**。 |

### 6.4 远程验收冒烟检查
```bash
# 1. Pod 与健康探针
kubectl -n lyon-core get pods -o wide
curl -fsS http://100.99.32.117:30808/healthz
curl -fsS http://100.99.32.117:30808/v1/capabilities

# 2. Lyon Bruv Web SPA 首页可访问
curl -fsSI http://100.99.32.117:30808/

# 3. lyonbruv 开发者 CLI 连通与诊断
lyonbruv status
lyonbruv doctor --probe
```
