# 开发、测试与部署环境说明书

> **核实日期**：2026-12-17 · **代码基线**：`github.com/king-ly01/lyonex` @ `2589614`（`v0.4.2`）

## 1. 环境分工总览

| 角色 | 所在机器 / 路径 | 用途说明 |
| :--- | :--- | :--- |
| **仓库拉取与开发环境** | 本机 `/home/ap_14292/new_lyon` | 代码编写、单元测试、`go vet` / `go test -race` 本地验证 |
| **测试与部署环境** | `linyang@100.99.32.117:/home/linyang/lyon_go` | 同步代码、构建容器镜像并导入 `k3d`、Helm 部署 `lyon-core` 全栈、运行 `lyonex` CLI 最终验收 |

> **路径核实备注**：远程机上不存在 `/home/lyon_go`，实际已创建的测试目录为 `/home/linyang/lyon_go`（当前为空目录）。

---

## 2. 本机开发环境实测信息

- **OS / Arch**：Linux `amd64`，根分区剩余磁盘 **`70 GiB`**
- **Go 工具链**：`/usr/local/go/bin/go` — `go version go1.24.13 linux/amd64`（`GOPROXY=https://mirrors.tencent.com/go,direct`；非登录 shell 需显式加入 `PATH="$PATH:/usr/local/go/bin"`）
- **同步与构建工具**：`/usr/bin/rsync`、`/usr/bin/git` 已就绪；`protoc` / `sqlc` 未预装（按需安装，或采用手写强类型 `pgx/v5` 仓储与按需生成 Protobuf）
- **仓库现状**：
  - `go.mod`：`module github.com/king-ly01/lyonex`，`go 1.24`，当前零外部依赖；
  - 入口：`cmd/lyonex/main.go`。

---

## 3. 远程测试/部署机实测信息（`linyang@100.99.32.117`）

### 3.1 主机硬件与操作系统
- **主机名 / 内核**：`king-ly-u` · `Linux 7.0.0-43-generic x86_64`（Ubuntu）
- **CPU / 内存 / 磁盘**：`20` 核 CPU，`30 GiB` 内存（实测已用约 `20 GiB`，可用约 `10 GiB`）+ `8.0 GiB` Swap；根/Docker 分区剩余 **`481 GiB`**
- **连通性**：本机 `ssh` 免密直连已验证通畅，双端 `/usr/bin/rsync` 就绪，`GOPROXY=https://goproxy.cn,direct`
- **工作目录**：`/home/linyang/lyon_go`

### 3.2 已安装工具链（实测可用）
> 注意：通过非交互 `ssh` 执行时，需补充 `PATH="$PATH:/usr/local/go/bin:$HOME/go/bin:$HOME/.local/bin"`。

| 工具 | 安装路径 | 实测版本 / 状态 |
| :--- | :--- | :--- |
| `go` | `/usr/local/go/bin/go` | `go1.24.3 linux/amd64` |
| `docker` | `/usr/bin/docker` | Server `29.5.3` |
| `k3d` | `/home/linyang/.local/bin/k3d` | 已安装，运行中集群 `radar-k3d` |
| `kubectl` | `/home/linyang/.local/bin/kubectl` | 已安装，默认指向 `radar-k3d` |
| `helm` | `/home/linyang/.local/bin/helm` | 已安装 |
| `psql` | `/usr/bin/psql` | 已安装 |
| `incus` | **未安装** | 仅代码与单测覆盖 `IncusProvisioner`；本机实测统一走 `K8sPodProvisioner`（`runc + dind-rootless`） |

### 3.3 现有 `k3d` 集群实测拓扑（`radar-k3d`）

鉴于主机剩余可用内存约 `10 GiB`，已拍板**复用现有 `radar-k3d` 集群并新建独立 `lyon-core` namespace**（避免另起第二套 `k3s` 集群挤占内存）：

- **节点列表**（3 节点全部 `Ready`）：
  - `k3d-radar-k3d-server-0`（`172.18.0.2`，`v1.35.5+k3s1`，`containerd://2.2.3-k3s1`）
  - `k3d-radar-k3d-server-1`（`172.18.0.3`，`v1.35.5+k3s1`）
  - `k3d-radar-k3d-server-2`（`172.18.0.4`，`v1.35.5+k3s1`）
- **默认存储类**：`local-path`（`rancher.io/local-path`，`WaitForFirstConsumer`）
- **Ingress Controller**：已安装 `traefik`（IngressClass `traefik`，`kube-system/traefik` Service `80:30567/TCP, 443:32258/TCP`）及 `numeria-nginx`，我们统一走默认 `traefik`
- **LoadBalancer 宿主机映射**：
  - HTTP Ingress：`127.0.0.1:18240 -> 80/tcp`
  - Kubernetes API：`0.0.0.0:41971 -> 6443/tcp`
- **现有 Namespaces**：`ai-news-radar`、`default`、`kube-node-lease`、`kube-public`、`kube-system`、`numeria`、`numeria-monitoring`、`numeria-system`（新增部署将完全隔离在 `lyon-core` namespace 内）。

---

## 4. 规划中的部署拓扑与开发验收工作流

### 4.1 `lyon-core` Namespace 部署组件（对齐 Spec v3.4 §8 & §9.2）
- **有状态底座**：PostgreSQL（执行 `migrations/0001_init.sql` + Bot/Swarm 增量迁移）、Redis、MinIO（S3 兼容，用于大产物直传与只读 Skill 包）。
- **控制面与脑层（单二进制多角色）**：
  - `control-plane` Deployment（`--role=control`，`replicas: 2`）：暴露 REST/SSE（`:8080`）、内网 AI Gateway（`:8081`，唯一 LLM 密钥层）、Tunnel Gateway（`:9090`）及 Headless Service `TunnelRelay`（`:9091`）；
  - `brain` Deployment（`--role=brain`，`replicas: 3`，**零 LLM 密钥注入**，支持拉起 `--role=codemode-worker` `goja` 短命子进程）。
- **工作区沙箱（`K8sPodProvisioner`）**：`runc` 工作区容器（`ws-daemon` 独立系统 UID `lyon-daemon` + 降权 `workspace` UID）+ `docker:27-dind-rootless` Sidecar（显式配置 `seccompProfile: Unconfined` 与 `/dev/fuse`）。

### 4.2 本机开发 → 远程测试验收标准流程
1. **本机开发与自检**：在 `/home/ap_14292/new_lyon` 完成代码修改并跑通 `gofmt`、`go vet ./...`、`go test -race ./...`。
2. **增量同步到测试机**：通过 `rsync` 将源码同步至 `linyang@100.99.32.117:/home/linyang/lyon_go`（排除 `.git`、本地二进制与本地密钥文件）。
3. **远程构建与导入镜像**：在测试机编译 `lyon-core`、`ws-daemon`、`lyonex` 二进制与容器镜像，通过 `k3d image import -c radar-k3d ...` 导入集群。
4. **Helm 部署与密钥隔离**：
   - 使用 `deploy/helm/values-k3d.yaml` + **不入库**的本地覆盖文件 `values-k3d-local.yaml`（需加入 `.gitignore`，承载测试用户/管理员 API Key、JWT 签名密钥与 AI Gateway 上游 OpenAI 兼容端点凭据）；
   - 执行 `helm upgrade --install lyon-core ./deploy/helm -n lyon-core --create-namespace -f values-k3d.yaml -f values-k3d-local.yaml`。
5. **CLI 最终验收**：在 `linyang@100.99.32.117` 上运行 `lyonex`（连接 `http://127.0.0.1:18240` Ingress 或 `kubectl port-forward`），实测 Spec §9.2 全部 5 项硬验收 + Grok Bot 多 Bot 协同与 "Needs You" 收件箱闭环验收。
