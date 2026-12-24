# Lyon / Lyon Bruv

**Lyon v4.6.0**（基线 `dbc170e` · 协议 `/v1` `v1.1.0`）是基于 Go 1.24 构建的多 Bot 持久化 AI Agent 平台。前后端通过版本化 `/v1` REST + Dual-Plane SSE 契约严格手脑分离，同一套 **`lyon-core`** 运行时同时驱动**两款完全独立的用户产品**。

```text
    ╱╱       ╲╲    ╱╱   ╱─────╲   ╷╲     ╷
   ╱╱         ╲╲  ╱╱   ╱╱     ╱╱  │ ╲╲   │
  ╱╱           ╲╲╱╱   ╱╱     ╱╱   │  ╲╲  │
 ╱╱             ╱╱   ╱╱     ╱╱    │   ╲╲ │
 ╰───────╱     ╱╱    ╲─────╱      ╵     ╲╵
```

## 双独立产品（共享 `lyon-core` `/v1` 运行时）

| 产品 | 定位与入口 | 核心特性 |
| :--- | :--- | :--- |
| **`Lyon Bruv` Web 客户端** | `clients/lyon-bruv/web/`<br>同源托管于 `http://<host>:30808/`（`LYON_WEB_DIR=/app/web`） | 纯图形三栏多 Bot 工作台（React 19 + Vite + Tailwind v4，产物体积 **~100.7KB gzip**）；左栏助手通讯录 +「待你处理」+ 插件商店/简易模式，中栏纯净对话流 + 5 类交互卡片，右栏概览/文件/定时任务/云地电脑；`HttpOnly` + `SameSite=Lax` Cookie 认证与同源 CSRF 防护；**零 TUI 术语泄漏**（CI 术语黑名单门禁）。 |
| **`lyonbruv` 开发者 CLI / TUI** | `harness/cmd/lyonbruv`<br>独立模块 `github.com/king-ly01/lyon-harness` | `agy` 风格会话生命周期（裸启动永远开干净新会话，`-c`/`-r`/`sessions`/`status`/`doctor`）；收口 **16 个规范 `/` 指令**；客户端零 LLM / WebSearch 密钥；配置与本地 daemon 状态严格隔离于 `~/.config/lyonbruv/` 与 `~/.local/state/lyonbruv/`，绝不触碰个人 `~/.config/lyon/` 或 `~/.local/bin/{lyon,lyonex}`。 |
| **`lyonbruv-skydive` Windows 浮窗桥** | `harness/cmd/lyonbruv-skydive` | 纯 Go NDJSON 桥接 `HarnessPanel.exe`（`dsh-skydive-win`），支持 SHA-256 完整性校验、步骤边界 `STEER`、Tailscale 远程连接与跨端审批同步。 |

## 核心架构亮点

- **多 Bot 持久化运行时**：支持主助手 **`★ Lyon Bruv`** 与并行 Peer Bot、后台 Swarm 子 Worker 协同运行；基于 PostgreSQL 17（`migrations/0001`–`0009` + FORCE RLS）持久化状态、服务端「待你处理」审批收件箱（`HUMAN_ORIGIN`）、步骤边界 `STEER`/`CANCEL`/`PAUSE`/`RESUME`，以及 Dual-Plane SSE 双游标断线恢复（`Last-Event-ID`、`delta_cursor`、`resync`、`from=tail`）。
- **Go `pluginbus` 单一 `Invoke()` 热插拔模块化**（`runtime/internal/pluginbus/`）：
  - **`sdk/` 零第三方依赖**（`github.com/king-ly01/lyon-sdk` 仅依赖 Go 标准库，提供 `pluginv1.Handle[Req, Resp]` 强类型泛型封装与 `ToolContract`、`redact`、`wirev1`）。
  - **单真源注册中心 + 无锁热快照**：复用 PG17 RLS 表 + Redis TTL 心跳 + `atomic.Pointer` O(1) 原子切换；Brain 工具表尾部挂载唯一泛化入口 `plugin_invoke`，保持前段 L3 KV Cache 稳定。
  - **宿主进程内强 Schema 校验**：启动/刷新快照时使用 `github.com/santhosh-tekuri/jsonschema/v6` 预编译双向 `InputSchema`/`OutputSchema`，热路径零编译开销拦截非法入参/出参，配套按插件隔离熔断、舱壁并发限流、按租户隔离 MCP Session 连接池，以及 `ws-daemon` `<pkg>.prev` 原子回滚。
- **云端电脑 + 本机 `ws-daemon` 双向工作区**：每个用户拥有持久化 Debian Bookworm 云端工作区（预装 Chromium + Playwright、CJK 字体、Node.js、Python3、Git），也可通过按目录哈希隔离的本地 `ws-daemon` 反向 gRPC 隧道将本机工作目录接入云端 Brain。
- **生产级安全与性能加固**：Fail-Closed 密钥校验（`JWT_SECRET`、`LYON_CREDENTIAL_KEY`、`INTERNAL_AI_TOKEN` 等默认强制校验，仅 `LYON_DEV_MODE=true` 允许本地回退）、`:8081` 外呼全量脱敏审计、边缘 MCP 沙箱与 `netguard` SSRF 防护、SSE `shutdownCh` 优雅排空与 Redis Pub/Sub 唤醒。

## 5 目录 Monorepo 布局

```text
.
├── DESIGN.md                   # 系统架构设计与完整修改计划（唯一权威真源）
├── adr/                        # 架构决策记录（ADR-0001 ~ ADR-0006）
├── contracts/                  # /v1 对外唯一铁契约（contracts/v1/openapi.yaml）
├── sdk/                        # Go 模块 github.com/king-ly01/lyon-sdk（零外部依赖：pluginv1/redact/wirev1）
├── platform/                   # TypeScript + @deepseek-ai/cordis 平台核心与 Go 插件加载器
├── plugins/                    # 官方 Go 插件与能力预设（freefall、browser、shipwright、grill-me、skydive-win）
├── harness/                    # Go 模块 github.com/king-ly01/lyon-harness（cmd/lyonbruv 与 cmd/lyonbruv-skydive）
├── runtime/                    # 现有 Go lyon-core 与 ws-daemon（过渡期在线服务，逐步拆为 Go 插件）
├── clients/                    # 独立图形前端（clients/lyon-bruv/web/）
├── spec/                       # 过渡期 Go runtime 编码级规范（spec/00-overview.md ~ 07-deploy-slices.md）
└── docs/                       # 使用与运维手册（见 docs/README.md）
```

## 快速开始

### 1. 使用 `Lyon Bruv` 图形 Web 客户端

- **集群直接访问**：打开 `http://<host>:30808/`（由 `lyon-core` 同源静态托管 `/app/web`），使用账号登录即可通过 `HttpOnly` Cookie 会话进入三栏工作台。
- **本地开发与构建（Node.js 22+）**：

```bash
cd clients/lyon-bruv/web
npm install
npm run dev        # 本地开发服务器
npm run typecheck  # TypeScript 类型检查
npm run test       # Vitest 单元测试（含零 TUI 术语黑名单门禁）
npm run build      # 产物输出至 dist/（部署脚本自动拷贝至 runtime/web/）
```

### 2. 安装与使用 `lyonbruv` 开发者 CLI / TUI

**一键安装（macOS / Linux）**：

```bash
curl -fsSL "<runtime_url>/install.sh" | sh
lyonbruv
```

**一键安装（Windows PowerShell）**：

```powershell
irm "<runtime_url>/install.ps1" | iex
lyonbruv
```

> 安装脚本将 `lyonbruv` 与 `ws-daemon` 写入 `~/.local/bin`，并在 `~/.config/lyonbruv/config.json` 保留已有配置（支持只读回退迁移旧配置），**绝不修改 `~/.config/lyon/` 或宿主机个人 `lyon`/`lyonex` 二进制**。

**从源码编译（Go 1.24+）**：

```bash
cd harness
GOWORK=off go build -trimpath -o ~/.local/bin/lyonbruv ./cmd/lyonbruv
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 GOWORK=off go build -trimpath -o lyonbruv-skydive.exe ./cmd/lyonbruv-skydive
```

## 常用 CLI 与 TUI 指令

### 交互式会话（`agy` 风格）

- `lyonbruv` — 永远开启干净的新会话
- `lyonbruv -c` / `--continue` — 恢复当前目录最近一次会话
- `lyonbruv -r` / `--resume [session_id]` — 按 ID 或交互列表恢复历史会话

### TUI 16 个规范 `/` 命令

| 分组 | 规范命令（含常用别名） | 用途 |
| :--- | :--- | :--- |
| **会话** | `/new`（`/clear`）、`/resume`、`/compact`、`/copy` | 新建干净会话、恢复历史会话、压缩上下文、复制最新回复 |
| **协作与权限** | `/bot`（`/bots`）、`/inbox`（`/drawer`）、`/permissions`（`/yolo`、`/auto-approve`、`/skip-permissions`） | 管理多 Bot、打开审批收件箱（`Ctrl+Y`）、切换当前线程级免审批（`Shift+Tab`） |
| **能力与环境** | `/model`（`/models`）、`/connect`、`/market`（`/plugin`）、`/workspace`（`/ws`、`/local`、`/cloud`）、`/repo`、`/review` | 切换模型、接入 OpenAI 兼容提供商、能力市场、切换云/地工作区、Git 仓库管理、只读代码评审 |
| **设置与退出** | `/settings`（`/config`）、`/logout`、`/quit`（`/exit`） | 配置主题/密度/语言/思考与推理强度、登出并停止本机 daemon、退出 |

> 快捷键：`Ctrl+B` 切换侧栏 · `Ctrl+N` 新建 Bot · `Ctrl+O` 展开工具详情 · `Ctrl+Y` 打开审批收件箱 · `Shift+Tab` 切换线程级权限模式。

### CLI 核心子命令

```bash
# 认证、会话与诊断
lyonbruv login
lyonbruv logout
lyonbruv sessions [list | rm <id>]
lyonbruv status
lyonbruv doctor [--probe] [--json]
lyonbruv version

# 模型、插件市场与代码仓库
lyonbruv models list
lyonbruv models connect --name deepseek --base-url https://api.deepseek.com/v1 --api-key <key>
lyonbruv plugin market
lyonbruv plugin install browser
lyonbruv plugin install github:HoeTee/shipwright
lyonbruv plugin upload ./my-skill.zip
lyonbruv repo list

# 无头 / CI 单次执行与代码评审
lyonbruv -p "Summarize git status and open TODOs" --local . --output-format json
lyonbruv review --uncommitted --local .

# 高级自动化与本机 daemon 管理
lyonbruv help --all

# Windows SkyDive 浮窗桥
lyonbruv-skydive.exe --panel-dir "C:\path\to\dsh-skydive-win"
```

### 本机路径隔离与环境变量

- **配置文件**：`~/.config/lyonbruv/config.json`（只读迁移回退仅检查旧版同名隔离目录，严禁读写 `~/.config/lyon/` 或 `~/.lyon/`）。
- **本机 `ws-daemon` 状态**：`${XDG_STATE_HOME:-$HOME/.local/state}/lyonbruv/daemon/dirs/<sha256(absDir)[:12]>/`（按工作目录哈希隔离，避免多目录 PID 覆盖）。
- **环境变量覆盖**（优先级 `LYONBRUV_*` → `LYON_*`）：
  - `LYONBRUV_CONFIG_PATH`、`LYONBRUV_RUNTIME_URL`、`LYONBRUV_API_KEY`、`LYONBRUV_ADMIN_API_KEY`
  - `LYONBRUV_LANG`、`LYONBRUV_SHOW_THINKING`、`LYONBRUV_WS_DAEMON`、`LYONBRUV_DAEMON_DIR`

## 契约门禁与文档导航

执行 7 项全量契约、模块依赖隔离、`go vet` 与 `-race` 竞态测试门禁（预期输出 `7/7` + `CONTRACT_CHECK_ALL_PASS`）：

```bash
bash .agents/skills/lyon-v1-protocol/scripts/check_contract.sh
```

- 系统架构与完整修改计划：[DESIGN.md](./DESIGN.md)
- 架构决策记录：[adr/README.md](./adr/README.md)
- 权威契约：[contracts/v1/openapi.yaml](./contracts/v1/openapi.yaml)
- 文档总索引：[docs/README.md](./docs/README.md)
- CLI / TUI 操作手册：[docs/lyonbruv-tui-manual.md](./docs/lyonbruv-tui-manual.md)
- 开发、测试与部署运维手册：[docs/env-dev-test-deploy.md](./docs/env-dev-test-deploy.md)
- 过渡期 Go `runtime/` 编码级规范：[spec/00-overview.md](./spec/00-overview.md) ~ [spec/07-deploy-slices.md](./spec/07-deploy-slices.md)
