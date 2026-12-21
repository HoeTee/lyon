# `HoeTee/lyon` 热插拔体系、云端电脑沙箱与工程模块化定稿方案（v2.2）

> **基线提交**：`github.com/HoeTee/lyon` `main` @ `67af9e1`（`v4.5.0` · Go 1.24 · `runtime/` + `harness/` · `migrations/0001`–`0006`）  
> **运行环境实测**：`linyang@100.99.32.117`（3 节点 `radar-k3d`，30 GiB RAM / 当前可用 ~13 GiB，磁盘剩余 `466 GiB`，无私有镜像仓库，走 `docker save | ctr images import`；宿主机当前未装 `incus`，底座已预留 `provisioner/incus` 后端随时可切换）

---

## 1. 产品核心定位：平台替用户管好，点一下就能用

本次改造的**唯一核心目标**：让 Lyon 拥有一套**协议驱动的热插拔能力体系 + 像 Grok Bot 一样顺手的云端电脑沙箱**。拆三模块与修 9 项现网 Bug 都是为此铺路的地基。

### 1.1 用户体验三原则（彻底告别“让用户自己搭服务”）
1. **Skill / 能力包坐绝对 C 位（90% 场景，零服务部署）**：用户在 `/market` 点一下（如 `shipwright`、`grill-me` 或任意 GitHub 标准插件仓），能力包自动跟人走——无论是当前工作区还是之后新开的云端/本地工作区，上线自动同步到隔离目录，**无需在每个环境重复安装**。
2. **云端沙箱升级为“开箱即用的云端电脑”（平台托管，含无头浏览器）**：
   * 放弃“每装一个功能就动态拉 Docker 镜像起独立 K8s 服务 Pod（`SERVICE_POD`）”的蠢做法；
   * 改为直接把用户专属的 `lyon-workspace`（已有 5Gi 持久化 PVC）从极简 `alpine:3.20` 升级为 **完整 Debian Bookworm Linux 环境（glibc）**，开箱预装：**Chromium + Playwright 无头浏览器（含中文字体 `fonts-noto-cjk` 防截图乱码）**、Node.js/npm/npx、Python3/pip/venv/uv、git、curl、jq、ripgrep、sqlite3、zip/unzip、poppler-utils（PDF）等常用命令；
   * 未来若宿主机部署了 **Incus** 需要更接近完整虚拟机的系统容器，直接切 `PROVISIONER_BACKEND=incus`（现有 `runtime/internal/plugins/provisioner/incus/` 零重写复用）。
3. **MCP 退居幕后与高级选配（不禁止，但绝不强迫普通用户自建）**：
   * 托管工具包在后台用隔离目录/进程组自动启停，用户只点“安装”；
   * 保留“接入自定义远端 MCP（URL + 加密 Token）”作为二级高级入口，服务已有现成 MCP 的企业/高阶用户。

### 1.2 Lyon 全景冷热插拔边界（6 大热插拔 + 1 预留扩展槽 + 底座冷插拔）

| 能力类别 | 插拔模式 | 生效方式与隔离机制 | 状态 |
| :--- | :---: | :--- | :---: |
| **1. Skill 与 GitHub 标准插件仓**（`HoeTee/shipwright`、`mattpocock/grill-me`、自定义 `.zip`） | **热插拔** | 写 PG `skills`（带 `package_id`）+ COS 归档 + `HostFrame=22` 自动同步到工作区 `stateDir/pkgs/`，下一轮秒生效，一键整包卸载 | **本轮核心（PR 2）** |
| **2. 云端电脑内置工具 & 托管工具包**（无头浏览器 Playwright、Python/Node/CLI 包） | **热插拔** | 预置完整 Debian + Chromium/Playwright 沙箱；托管工具经 `HostFrame=22` 隔离解压/拉起/按 `-pgid` 进程组回收，用户零自建 | **本轮核心（PR 2）** |
| **3. 远端 MCP 连接器**（高级选配，含密钥代理） | **热插拔** | PG `mcp_servers` AES-256-GCM 加密存库，Brain 经 Control Plane `:8081` 代理转发，支持 `USER` / `GLOBAL` 秒级生效 | **本轮核心（PR 1A+2）** |
| **4. 大模型供应商与模型**（`/connect`、`/model`） | **热插拔** | PG 加密 + Redis 版本戳跨副本 1s 热重载 | `v4.5.0` 已落地 |
| **5. 远端 Git 多仓库**（`/repo`） | **热插拔** | 按工作区多仓挂载 + 非活跃仓 `chmod -R a-w` 只读围栏 | `v4.5.0` 已落地 |
| **6. 前端客户端 / Web / IM 机器人** | **热插拔** | 独立进程走 `/v1` REST + Dual-Plane SSE，多语言热替换 | `/v1` 协议已落地 |
| **（预留）外部可观测性与进程外 Hook 扩展** | **热插拔** | 标准 OTel OTLP 导出协议 + `sdk/pluginv1` 预留进程外 Webhook/gRPC Hook 契约（非 MCP 钩子未来随时热挂，绝不污染主进程内存） | 协议预留 / 后续按需启 |
| **底座核心基础设施**（PG、Redis、COS、K8s/Incus 编排器、核心鉴权、审批引擎、脱敏底层） | **冷插拔** | 进程内 Go Interface（`seams`）解耦，改配置或打包后通过 K8s 多副本滚动更新无断流切换 | 底座锁定（PR 1B 加固） |

### 1.3 明确砍掉的过度设计
* ❌ **`SERVICE_POD` 动态 K8s 控制器**：不做用户侧动态拉镜像起服，省掉集群爆内存与镜像仓库依赖。
* ❌ **`GOJA_HOOK` / `GOJA_TOOL` 进程内 JS 插件**：保留现有 `codemode`（并修复其环境变量泄露），不引入进程内共享内存插件风险。
* ❌ **平行双账本 `plugin_installs`**：市场安装直写 `0005` `skills` / `mcp_servers`，只补 1 张 `user_packages`（+ 工作区同步状态）作为整包溯源。
* ❌ **`icon_data_uri` 与强依赖公网 HTTPS 的第三方 SaaS OAuth 2.1**：数据层预留 `oauth_enc` 字段，本轮优先走加密 Token / Header。

---

## 2. 仓库三模块结构与构建/契约改造

> **为什么是「三模块 + `runtime/internal/` 编译器墙 + 根目录平铺 `plugins/`」？**  
> Go 依靠 `runtime/internal/` 在编译器层面硬拦截 `harness/` 或外部工具触碰数据库、密钥和引擎实现；把公共协议结构与纯标准库脱敏抽到零重依赖的顶层 `sdk/`，并把市场预置插件平铺到根目录 `plugins/`，兼顾 Go 编译安全隔离与插件生态直观性。

### 2.1 目标目录结构
```text
lyon/
├── go.work                               # use (./sdk, ./runtime, ./harness)
├── .dockerignore                         # ★ 新增：隔离 harness/、.git/、docs/，保住镜像层缓存
├── contracts/v1/openapi.yaml             # /v1 REST + SSE 唯一契约（新增 /v1/market/*）
│
├── sdk/                                  # ★ [新增·零重依赖公共标准模块]
│   ├── go.mod                            #   严格仅用 Go 标准库（禁止 grpc/pgx/redis/k8s/goja）
│   ├── redact/                           #   纯标准库脱敏底层（原 runtime/pkg/redact 迁入）
│   ├── pluginv1/                         #   标准插件/Skill 仓清单结构体 + 预留 Hook/Package 元数据结构
│   └── wirev1/                           #   隧道纯 JSON 数据帧结构体（不含 gRPC Stub）
│
├── harness/                              # [已有·纯瘦 CLI/TUI 模块] 零导入 runtime/、零 grpc/DB 依赖
│   ├── go.mod                            #   可安全依赖纯标准库 sdk/（不触发禁 grpc 门禁）
│   ├── cmd/
│   │   ├── lyon/main.go                  #   主入口
│   │   └── lyonex/main.go                #   兼容旧入口
│   └── internal/
│       ├── cli/                          #   新增 plugin_cmd.go（lyon plugin market|install|upload|list|remove）
│       ├── tui/                          #   新增 market_modal.go（TUI /market 弹窗：Skill 主页 + 二级自定义 MCP）
│       ├── ui/                           #   标志性 LYON / SIGIL 图标与排版
│       ├── store/
│       └── i18n/
│
├── runtime/                              # [已有·服务端核心模块] 保留 internal/ 编译器铁墙
│   ├── go.mod                            #   replace github.com/king-ly01/lyon-sdk => ../sdk
│   ├── api/proto/handsv1/                #   保留 gRPC 传输层与 tunnel.proto 原位（新增 HostFrame=22 WorkspacePkgReq）
│   ├── deploy/
│   │   ├── Dockerfile.core               #   构建上下文切到仓库根 .，适配 sdk/
│   │   └── Dockerfile.workspace          # ★ 升级为 Debian Bookworm + Chromium/Playwright + 中文字体 + Node/Python/CLI 全家桶
│   ├── cmd/
│   │   ├── lyon-core/main.go             #   瘦身 <100 行，委派 internal/bootstrap
│   │   └── ws-daemon/main.go             #   本地/云端统一执行手
│   ├── migrations/
│   │   ├── 0001..0006_*.sql              #   已有基线
│   │   └── 0007_user_packages.sql        # ★ 新增：user_packages + workspace_package_sync + 扩展 0005 skills/mcp_servers
│   └── internal/
│       ├── arch_test.go                  # ★ 新增：包级 DAG 依赖守卫单测
│       ├── bootstrap/                    # ★ 拆出原 main.go（514 行）为 app.go / control.go / brain.go
│       ├── netguard/                     # ★ 抽离原 plugins/websearch/ssrf.go 公共 SSRF 防护
│       ├── seams/                        #   核心接口 + 新增 ReloadableModelProvider / PackageStore
│       ├── core/                         #   package core 内拆 tools_dispatch.go（保 23 核心内置工具字节级不变）
│       ├── middleware/                   #   修正 SecretRedaction 位于 SpillPolicy 内层
│       ├── codemode/                     #   已有 AI goja 子进程（修复环境变量泄露与 GOMEMLIMIT 覆盖）
│       ├── market/                       # ★ 轻量市场与 GitHub 插件仓安装器（只跑在 Control Plane）
│       │   ├── index.go                  #     读取 plugins/index.yaml 预设目录
│       │   ├── github_fetch.go           #     解析 GitHub 标准 plugin.json + skills/*/SKILL.md + 整包归档
│       │   └── installer.go              #     统一写入 0005 skills / mcp_servers 并自动同步用户工作区
│       ├── gateway/                      #   新增 handlers_market.go + :8081 /internal/v1/mcp/call 代理 + Hello 自动同步
│       ├── hands/                        #   新增 workspace_pkg.go + 修复 mcpwatch.go 5 处冲突
│       └── plugins/                      #   底座插件实现（pg/memory/redis/s3/auth/openai/websearch/mcpclient/k8s/incus/tunnel）
│
└── plugins/                              # ★ [新增·根目录平铺预设目录] 每个一级目录 = 市场一张开箱卡片
    ├── index.yaml                        #   市场预设总清单（只读元数据）
    ├── browser/plugin.yaml               #   内置无头浏览器技能包（零部署，直接调用沙箱 Chromium/Playwright 截图、抓取、点击）
    ├── shipwright/plugin.yaml            #   指向 github:HoeTee/shipwright（55 技能工程流插件仓）
    └── grill-me/plugin.yaml              #   指向 github:mattpocock/grill-me（深度需求拷问 Skill 仓）
```

### 2.2 引入 `sdk/` 必须同步改造的 5 处构建与契约文件
1. **`runtime/deploy/Dockerfile.core` & `Dockerfile.workspace`**：构建上下文切换为仓库根目录 `.`，先 `COPY sdk/go.mod sdk/` 与 `COPY runtime/go.mod runtime/go.sum runtime/` 执行 `go mod download`，再分别 `COPY sdk/ sdk/`、`COPY runtime/ runtime/`。
2. **根目录 `.dockerignore`**：排除 `.git/`、`harness/`、`docs/`、`spec/`、临时文件，保住镜像层缓存。
3. **`scripts/deploy-remote.sh`**：调整 `docker build` 上下文为 `.`，统一构建主入口 `cmd/lyon`（保留 `lyonex` 软链）。
4. **`.agents/skills/lyon-v1-protocol/scripts/check_contract.sh`**：新增 `workspace_pkg` 协议字段对账与 `sdk/` 零重依赖守卫（禁止 `sdk/` 导入 `grpc`/`pgx`/`redis`/`goja`/`k8s.io`），且验证 `GOWORK=off` 下独立编译测试。
5. **`sdk/` 边界铁律**：`handsv1` 的 gRPC Stub 留在 `runtime/api/proto/handsv1/`，`sdk/` 永远仅含 Go 标准库。

---

## 3. PR 1A：现网 9 项必修 Bug 与安全隐患（先止血再搭热插拔）

### A. 源码核查确认的 5 项现网 Bug
1. **`websearch/ssrf.go` 隐藏耦合 + 分离模式静默降级**：抽离公共 SSRF 至 `runtime/internal/netguard/`；补齐 `seams.WebSearchProvider` 与 Control Plane `:8081` 的 `SearchWithOptions` / `FetchPage`。
2. **`onDaemonMcpCatalog` 多副本 Brain 断链**：在 [gateway/public.go:783-845](file:///home/ap_14292/new_lyon/runtime/internal/gateway/public.go#L783-L845) 将 `McpCatalogEvt.ServersJSON` 转换为 `[]dynamicToolEntry` 并写入 Redis `SetToolCatalog`（按工作区/执行模式隔离），有关联 `mcp_servers` 行再同步 `mcp_tool_cache`。
3. **`ws-daemon` 信任态重启丢失 + 仅认 `.mcp.json`**：向 [hands/daemon.go:405](file:///home/ap_14292/new_lyon/runtime/internal/hands/daemon.go#L405) `NewMcpManager` 传入 `stateDir`，持久化 `trusted_mcp.json` 与 `managed_mcp.json`。
4. **解除 Control Plane 对 `*openai.DynamicRegistry` 的具体类型断言**：新增 `seams.ReloadableModelProvider` 接口替换 [gateway/server.go:102](file:///home/ap_14292/new_lyon/runtime/internal/gateway/server.go#L102) 与 [handlers_models.go:71](file:///home/ap_14292/new_lyon/runtime/internal/gateway/handlers_models.go#L71)。
5. **`PolicyEngine` 硬编码规则整理**：将 [core/policy.go:26-56](file:///home/ap_14292/new_lyon/runtime/internal/core/policy.go#L26-L56) 默认规则切片收口为结构体可注入配置。

### B. 4 路审计新发现的 4 项安全/稳定性隐患
6. **`mcp_servers.secret_ref` 未解密 + Brain 直连远端 MCP（D6 缺口）**：远程 MCP 凭据用 `secretbox` 加密存库（`auth_enc` / `auth_hint`），Brain 统一经 Control Plane `:8081/internal/v1/mcp/call` 代理转发，守住 Brain 零密钥铁律（D6）。
7. **`codemode-worker` 泄露 Brain 环境变量 & 跳过 `16MiB` 内存上限**：[codemode/supervisor.go:177-192](file:///home/ap_14292/new_lyon/runtime/internal/codemode/supervisor.go#L177-L192) 改为最小干净环境 `cmd.Env = []string{"GOMEMLIMIT=16MiB", "GOGC=50"}`。
8. **`SecretRedaction` 与 `SpillPolicy` 顺序反了**：[tools_dispatch.go:128-137](file:///home/ap_14292/new_lyon/runtime/internal/core/tools_dispatch.go#L128-L137) 将 `SecretRedaction` 调整到 `SpillPolicy` 内层，防止 `>64 KiB` 输出绕过完整脱敏直接落盘 COS。
9. **`provisioner/k8s` ServiceAccount Token 1 小时轮转过期**：[provisioner.go:104-109](file:///home/ap_14292/new_lyon/runtime/internal/plugins/provisioner/k8s/provisioner.go#L104-L109) 改为按 60s TTL / 遇 401 自动重新读取 token 文件。

---

## 4. 数据模型：`0007_user_packages.sql`（包跟人走 + 唯一真账 + PG17 FORCE RLS）

核心升级：**包归属跟人走（`user_packages`）**，工作区上线自动同步（`workspace_package_sync`），同时继续把 `0005` `skills` / `mcp_servers` 作为唯一能力真账（并在 `memory.Store` 中提供 100% 等价实现）。

```sql
-- migrations/0007_user_packages.sql

-- 1. 给 0005 skills 补充整包溯源与沙箱隔离目录相对路径
ALTER TABLE skills
  ADD COLUMN IF NOT EXISTS package_id     TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS source_repo    TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS local_rel_path TEXT NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS idx_skills_package_id
  ON skills (COALESCE(owner_user_id, ''), package_id)
  WHERE package_id <> '';

-- 2. 给 0005 mcp_servers 补充 scope（支持管理员 GLOBAL 共享）与加密凭据（修复 D6 缺口）
ALTER TABLE mcp_servers
  ADD COLUMN IF NOT EXISTS scope      TEXT NOT NULL DEFAULT 'USER', -- USER | GLOBAL
  ADD COLUMN IF NOT EXISTS package_id TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS auth_enc   TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS auth_hint  TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS oauth_enc  TEXT NOT NULL DEFAULT '';

-- 3. 用户级已装能力包表（装一次，自动跟人走：所有本地/云端工作区上线自动同步）
CREATE TABLE IF NOT EXISTS user_packages (
  user_id      TEXT NOT NULL,
  package_id   TEXT NOT NULL,                   -- 例如 "browser" / "shipwright" / "grill-me" / "my-tool"
  kind         TEXT NOT NULL DEFAULT 'SKILL_PACK', -- SKILL_PACK | TOOL_PACK
  scope        TEXT NOT NULL DEFAULT 'USER',    -- USER | GLOBAL
  display_name TEXT NOT NULL DEFAULT '',
  source_ref   TEXT NOT NULL DEFAULT '',        -- "builtin:browser" / "github:HoeTee/shipwright@<sha>" / "oss:..."
  version      TEXT NOT NULL DEFAULT 'latest',
  archive_key  TEXT NOT NULL DEFAULT '',        -- COS 对象键（含 playbooks/references/scripts 或工具包）
  checksum_sha TEXT NOT NULL DEFAULT '',
  mcp_spec_json TEXT NOT NULL DEFAULT '',       -- 可选：托管本地 MCP 声明（后台自动启停，用户无感）
  skill_count  INTEGER NOT NULL DEFAULT 0,
  created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, package_id)
);

-- 4. 工作区同步状态表（追踪每个工作区是否已把用户的包同步到 stateDir/pkgs/<package_id>/）
CREATE TABLE IF NOT EXISTS workspace_package_sync (
  workspace_id TEXT NOT NULL REFERENCES workspaces(workspace_id) ON DELETE CASCADE,
  user_id      TEXT NOT NULL,
  package_id   TEXT NOT NULL,
  checksum_sha TEXT NOT NULL DEFAULT '',
  status       TEXT NOT NULL DEFAULT 'PENDING', -- PENDING | SYNCED | FAILED
  last_error   TEXT NOT NULL DEFAULT '',
  updated_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (workspace_id, package_id)
);

-- 5. Dual-Role Grants & PG17 FORCE RLS（严格使用 app.current_user_id）
GRANT SELECT, INSERT, UPDATE, DELETE ON user_packages, workspace_package_sync TO app_user, brain_worker;

ALTER TABLE user_packages ENABLE ROW LEVEL SECURITY;
ALTER TABLE user_packages FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS p_user_packages_select ON user_packages;
DROP POLICY IF EXISTS p_user_packages_write ON user_packages;
CREATE POLICY p_user_packages_select ON user_packages
  FOR SELECT TO app_user
  USING (scope = 'GLOBAL' OR user_id = current_setting('app.current_user_id', true));
CREATE POLICY p_user_packages_write ON user_packages
  FOR ALL TO app_user
  USING (scope = 'USER' AND user_id = current_setting('app.current_user_id', true))
  WITH CHECK (scope = 'USER' AND user_id = current_setting('app.current_user_id', true));

ALTER TABLE workspace_package_sync ENABLE ROW LEVEL SECURITY;
ALTER TABLE workspace_package_sync FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS p_workspace_package_sync_iso ON workspace_package_sync;
CREATE POLICY p_workspace_package_sync_iso ON workspace_package_sync
  FOR ALL TO app_user
  USING (user_id = current_setting('app.current_user_id', true))
  WITH CHECK (user_id = current_setting('app.current_user_id', true));

DROP POLICY IF EXISTS p_mcp_servers_user_iso ON mcp_servers;
DROP POLICY IF EXISTS p_mcp_servers_select ON mcp_servers;
DROP POLICY IF EXISTS p_mcp_servers_write ON mcp_servers;
CREATE POLICY p_mcp_servers_select ON mcp_servers
  FOR SELECT TO app_user
  USING (scope = 'GLOBAL' OR user_id = current_setting('app.current_user_id', true));
CREATE POLICY p_mcp_servers_write ON mcp_servers
  FOR ALL TO app_user
  USING (scope = 'USER' AND user_id = current_setting('app.current_user_id', true))
  WITH CHECK (scope = 'USER' AND user_id = current_setting('app.current_user_id', true));
```

---

## 5. 云端电脑沙箱 + 无头浏览器 + `HostFrame=22` 自动同步规范

### 5.1 升级 `Dockerfile.workspace`：真正能干活的“云端电脑”
从极简 `alpine:3.20` 升级为 **`debian:bookworm-slim`（完整 glibc Linux）**：
* **预装无头浏览器**：Chromium + Playwright（Node & Python 均可用）+ `fonts-noto-cjk`（中文网页截图无乱码）+ `PLAYWRIGHT_BROWSERS_PATH=/opt/playwright-browsers`（只读共享，不占用户 PVC 空间）。
* **预装全套常用命令**：`git`, `bash`, `curl`, `wget`, `jq`, `ripgrep`, `fd-find`, `tree`, `zip`, `unzip`, `tar`, `openssh-client`, `sqlite3`, `procps`, `poppler-utils`（`pdftotext`/`pdftoppm`）, `python3` + `python3-venv` + `pip` + `uv`, `nodejs` + `npm` + `npx`, `ca-certificates`。
* **内置 `browser` 技能包（`plugins/browser/`）**：自带 `SKILL.md` 与轻量 `scripts/browse.mjs`（支持打开网页、等待 JS 渲染、提取正文/DOM、全页或视口截图、点击/填表交互），在云端沙箱里 **0 秒开箱即用，无需搭建任何外部浏览器服务**。
* **保留原有双 UID 安全模型**：`lyon-daemon (10001)` 管隧道与受管包，`workspace (10002)` 跑用户命令与脚本，5Gi PVC 持久化 `/workspace` 与 `/var/lib/ws-daemon`。

### 5.2 标准 GitHub 插件/Skill 仓热安装 + 工作区上线自动同步
1. **一键安装**：用户点 `/market` 预置卡片（`browser` / `shipwright` / `grill-me`）或输入任意 `github:owner/repo[@ref]` / 上传本地 `.zip`：
   * Control Plane 拉取并计算 `sha256` 存入 COS；
   * 自动解析 `plugin.json`、`SKILL.md`、`skills/*/SKILL.md`，渐进式写入 `0005` `skills`（全部绑定 `package_id` 与 `local_rel_path`）；
   * 立即向该用户所有在线工作区下发 `HostFrame=22`（`WorkspacePkgReq`），解压到 `stateDir/pkgs/<package_id>/`（保留完整 `playbooks/`、`references/`、`scripts/`）。
2. **上线自动同步（包跟人走）**：任何新的云端沙箱或重连的本地 `ws-daemon` 发起 `Daemon.Hello`（携带 `"workspace_pkg"` 能力）时，Control Plane 自动比对 `user_packages` 与 `workspace_package_sync`，把缺失或过期的包自动下发同步到位。
3. **安全铁律与 `mcpwatch.go` 5 处修复**：
   * 强制 `RequireHumanOrigin(p)`（严禁 Bot 自装插件）；人点即信任生效（不再二次弹窗），`frame.ReadOnly == true` 硬拒绝；
   * 强制 `--state-dir` 非空，解压全程使用 Go 1.24 `os.OpenRoot(pkgDir)` 防 Zip Slip / 符号链接 / 256MiB & 5000 文件炸弹；`npm` 强制 `--ignore-scripts`；
   * `mcpwatch.go` 修复：持久化 `trusted_mcp.json` & `managed_mcp.json`（独立 SHA / 独立信任表）、监听 `managed_mcp.json`、`proxyScoped` 按 `stateDir/pkgs/<pkgID>` 打开根目录、托管 MCP 凭据环境变量定向透传、`killCmdProcess` 按 `-pgid` 强杀杜绝孤儿进程。

---

## 6. REST API、TUI `/market` 与 `lyon plugin` CLI 契约

### 6.1 新增 `/v1/market/*` 路由（先写 `contracts/v1/openapi.yaml`）
| 路由 | 权限 | 说明 |
| :--- | :--- | :--- |
| `GET /v1/market/presets` | 登录用户 | 返回 `plugins/index.yaml` 预设能力卡片 + 实时安装状态（零双账本） |
| `GET /v1/market/packages` | 登录用户 | 列出当前用户已装的能力包与各工作区同步状态 |
| `POST /v1/market/install` | `HUMAN_ORIGIN` | 一键安装：`preset_id`、`github:owner/repo[@ref]`，或高级选配的远端 MCP（URL + 加密 Token） |
| `POST /v1/market/upload` | `HUMAN_ORIGIN` | 上传本地 `SKILL.md` / `.zip` / `.tar.gz` 能力包到 COS 并自动同步工作区 |
| `DELETE /v1/market/packages/{pkg_id}` | `HUMAN_ORIGIN` | 整包卸载（连带删除 `skills`、`mcp_servers`、COS 归档并扇出清理所有工作区 `stateDir/pkgs/<pkg_id>/` 与进程组） |

### 6.2 TUI `/market` & CLI 体验（Skill 主页，零术语负担）
* **TUI `/market` 弹窗**：
  * 主视图直接展示开箱即用的能力卡片：**`无头浏览器 (browser)`**、**`Shipwright 工程流 (55 技能)`**、**`Grill-Me 需求拷问`** + 已装列表；
  * `Enter` 一键安装/更新；`g` 粘贴任意 GitHub Skill/Plugin 仓一键装；`d` 整包卸载；`m` 进入二级“高级：接入自定义远端 MCP”。
* **CLI 命令**：
  * `lyon plugin market` / `lyon plugin list`
  * `lyon plugin install browser` / `lyon plugin install shipwright` / `lyon plugin install github:mattpocock/grill-me`
  * `lyon plugin upload ./my-skill-or-tool.zip`
  * `lyon plugin remove shipwright`

---

## 7. 3 个独立 PR 切片与硬验收门禁

| PR 切片 | 核心交付范围 | 硬验收门禁 |
| :---: | :--- | :--- |
| **PR 1A**<br>止血修复 + D6 安全闭环 | 修复 §3 全部 **9 项** 现网 Bug 与安全隐患 | `check_contract.sh` 全绿（`-race`）；多副本 Brain 秒见工作区 MCP；`codemode-worker` 环境零密钥；`>64KiB` 溢写日志完整脱敏 |
| **PR 1B**<br>三模块 `sdk/` + 模块化 + 云端电脑沙箱镜像 | 建零重依赖 `sdk/`；更新 `.dockerignore` / `Dockerfile.core` / `check_contract.sh` / `deploy-remote.sh`；**升级 `Dockerfile.workspace` 为 Debian Bookworm + Chromium/Playwright + 中文字体 + Node/Python/CLI 全家桶**；`package core` 内拆 `tools_dispatch.go`；`main.go → bootstrap/`；抽 `internal/netguard`；加 `arch_test.go` | `check_contract.sh` 全绿；`sdk/` 零重依赖；`harness/` 零 `grpc`/`runtime` 依赖；在 `100.99.32.117` 实测云端沙箱能直接运行 `playwright` 打开真实网页并输出中文无乱码截图 |
| **PR 2**<br>`/market` 热插拔市场 + GitHub 插件仓 + 包跟人走自动同步 | `0007_user_packages.sql`（PG + `memory.Store` 等价）+ `HostFrame=22` & `mcpwatch.go` 5 处修复 + `Daemon.Hello` 自动同步 + `internal/market/` + `/v1/market/*` + TUI `/market` & `lyon plugin` + 预置 `browser` / `shipwright` / `grill-me` + 重编 5 平台安装包 | 在 `100.99.32.117` 实机验收：① 一键装 `browser`，直接让 Bot 打开网页截图并总结内容；② 一键装 `github:HoeTee/shipwright` 一次注册 55 技能且完整 `playbooks/`/`scripts/` 落地隔离目录（Git 仓零污染）；③ 一键装 `github:mattpocock/grill-me` 下一轮即可触发；④ 新开云端工作区自动同步已装包；⑤ `lyon plugin remove` 后数据库、COS、磁盘、进程组全零残留 |
