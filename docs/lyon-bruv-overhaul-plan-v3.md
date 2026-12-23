# Lyon & Lyon Bruv 全面重构与泛化热插拔架构方案（v3.0）

- **基线提交（Baseline SHA）**：`9cfb9c868531c31feff214018118f78a77d96874` (`9cfb9c8`)
- **完成提交（Head SHA）**：`dbc170e`（2026-12-23 · 6 个主 PR + 集成终审修复已全部合入 `feat/grok-bot-runtime`）
- **分支**：`feat/grok-bot-runtime`
- **编制日期**：2026-12-22（**落地验收更新**：2026-12-23）
- **规划剧本**：`/shipwright-flow` → `playbooks/multi-phase-plan.md`（规划文档；全部阶段已按序落地并验收通过）
- **核心架构锁定**：
  1. **后端、工作区手脚、开发者 TUI**：坚定纯 **Go 1.24**（`sdk/` 零第三方依赖、`runtime/`、`harness/` 三模块解耦），不引入 Java。
  2. **双独立产品共享同一 `/v1` 后端**：
     - **产品 A（开发者终端）**：**`Lyon`** 平台 TUI / CLI，启动指令 **`lyonbruv`**（及 Windows 浮窗桥 `lyonbruv-skydive`），对标 `agy` / Claude Code。
     - **产品 B（面向客户的图形产品）**：**`Lyon Bruv`**（位于独立目录 `clients/lyon-bruv/`），对标 Grok Bot 的交互质感但轻 10 倍，**零 TUI 术语与斜杠命令泄漏**。
  3. **模块化热插拔**：内核冷模块保持 Go 编译期强类型，外围能力统一走 **进程外单一 `Invoke()` 泛化调用总线 + 单真源注册中心 + 宿主进程内预编译 Schema 强校验**。

---

## 实施状态（已全部落地）

> **门禁结论**：`bash .agents/skills/lyon-v1-protocol/scripts/check_contract.sh` 输出 **`7/7 CONTRACT_CHECK_ALL_PASS`**；`clients/lyon-bruv/web/` `typecheck` / `vitest` / `vite build`（~100.7KB gzip）全绿；已在 `linyang@100.99.32.117`（`radar-k3d` 集群 `lyon-core` namespace，Web 入口 `http://100.99.32.117:30808/` + `lyonbruv` CLI/TUI）完成实机部署与全链路验证。

| 阶段 / PR | 提交 SHA | 状态 | 交付摘要 |
| :--- | :--- | :--- | :--- |
| **PR-1（Phase 1A）** | `42183e4` | ✅ 已落地 | 统一 `Lyon` / `Lyon Bruv` / `lyonbruv` / `github.com/king-ly01/lyon-harness` 品牌与路径隔离；`agy` 风格会话生命周期（`-c`/`-r`/`sessions`/`status`/`doctor`）与 CLI 参数修复 |
| **PR-2（Phase 1B）** | `f92a8ce` | ✅ 已落地 | TUI 收口为 16 个规范 `/` 命令（`/new` 真正开新会话、线程级 `/permissions`），根治 6 项 P0 交互与审批 Bug |
| **PR-3（Phase 2）** | `4717c6e`（含迁移对齐 `d21ba76`） | ✅ 已落地 | `sdk/pluginv1` 零外依泛型封装、`runtime/internal/pluginbus` 单一 `Invoke()` + 无锁注册中心 + `jsonschema/v6` 预编译强校验、`yaml.v3` 市场解析、按租户 MCP Session 池、`ws-daemon` `<pkg>.prev` 原子回滚与迁移 `0009_plugin_output_schema.sql` |
| **PR-4（Phase 3）** | `3586858` | ✅ 已落地 | `bootstrap/secrets.go` Fail-Closed 密钥治理、边缘 MCP 沙箱与 `netguard` SSRF 防护、`:8081` 外呼全量审计、SSE `shutdownCh` 优雅排空 + Redis 唤醒、`/v1/inbox` keyset 分页、`PolicyEngine` 单 SQL 与 Relay 死连接驱逐 |
| **PR-5（Phase 4A）** | `13ad613` | ✅ 已落地 | `lyon-core` 同源 SPA 托管（`LYON_WEB_DIR`）与白名单 CORS、`HttpOnly + SameSite=Lax` Cookie + CSRF 防护、`GET /v1/workspaces`、`GET /v1/artifacts/{id}/download?inline=1` 安全 MIME 白名单 |
| **PR-6（Phase 4B）** | `304e03d` | ✅ 已落地 | 独立图形产品 `clients/lyon-bruv/web/`（React 19 + Vite + Tailwind v4，~100.7KB gzip，纯图形三栏工作台、5 类交互卡片、60s 引导与零 TUI 术语门禁） |
| **最终集成终审修复** | `dbc170e` | ✅ 已落地 | 修复 Helm `LYON_CREDENTIAL_KEY` 模板映射、`Dockerfile.core` 与 `deploy-remote.sh` Web SPA 自动构建注入 `/app/web`、`PluginRegistry` 同步循环、登录前 `cookie_auth` 探测与 OAuth `device_name` |
| **PR-7（可选 Phase 5）** | — | ⏸ 按需后续 | `clients/lyon-bruv/desktop/` Tauri v2 桌面壳（复用 `clients/lyon-bruv/web/dist`，非本次必需阻塞项） |

---

## 一、品牌、模块与本机路径隔离规范

宿主机实测确认：`~/.local/bin/lyon`、`~/.local/bin/lyonex`、`~/.config/lyon/`（含个人 `secrets/`）、`~/.local/state/lyon/` 均已被个人 Rust `lyon` 与 Go `lyonex` 占用。新体系严格分三层正交隔离：

| 层级 | 正式命名 | 代码 / 路径 / 展示落地 |
|---|---|---|
| **平台与 Go 内核层** | **`Lyon`** | `sdk/go.mod`（`github.com/king-ly01/lyon-sdk`）、`runtime/go.mod`（`github.com/king-ly01/lyon-core`）、`harness/go.mod`（从 `lyonex` 迁至 **`github.com/king-ly01/lyon-harness`**，仅内部 30 文件/41 行）、`Lyon /v1` 协议、恢复经典 4 字母 **`LYON`** ASCII Logo |
| **多 Bot 产品与主助手** | **`Lyon Bruv`** | 替换所有用户可见的 `Grok Bot` / `Lysen` / `LysenBot`；侧边栏置顶主助手显示 **`★ Lyon Bruv`**；独立图形产品命名为 **`Lyon Bruv`** |
| **CLI / TUI 可执行命名空间** | **`lyonbruv`** | 唯一终端启动命令 **`lyonbruv`**（`harness/cmd/lyonbruv/`）及 **`lyonbruv-skydive`**（`harness/cmd/lyonbruv-skydive/`） |

### 本机路径与环境变量硬隔离红线（D6）
1. **配置文件（读写）**：`~/.config/lyonbruv/config.json`（尊 `XDG_CONFIG_HOME` 与 `LYONBRUV_CONFIG_PATH`）。
2. **旧配置只读迁移回退**：`lyonbruv` → `lysen` → `lyonex`（首次写入原子落盘 `0600` 到 `~/.config/lyonbruv/config.json`，**代码与单测硬断言绝不读取或写入 `~/.config/lyon/` 及 `~/.lyon/`**）。
3. **清理越界探测**：删除 `harness/internal/skydive/cli.go:91-102` 探测 `~/.lyon/config.json` 的旧逻辑，统一复用 `cli.LoadConfig()`。
4. **本地 `ws-daemon` 状态目录**：从硬编码 `~/.lyon/daemon` 迁至 `${XDG_STATE_HOME:-$HOME/.local/state}/lyonbruv/daemon/dirs/<sha256(absDir)[:12]>/`（按目录哈希隔离，解决多目录互相覆盖 PID 导致孤儿进程的问题；Windows 落 `%LOCALAPPDATA%\lyonbruv\daemon`）。
5. **环境变量**：简化为两层 **`LYONBRUV_*` → `LYON_*`**（移除未对外发布过的 `LYSEN_*`），服务端平台变量 `LYON_*` 保持不变。
6. **契约门禁**：`.agents/skills/lyon-v1-protocol/scripts/check_contract.sh` 禁止目录扩展为 `cmd/{lyon,lyonex,lyon-skydive,lysen,lysen-skydive}`，仅允许 `cmd/lyonbruv` 与 `cmd/lyonbruv-skydive`。

---

## 二、总体落地依赖图与 PR 切分（6 个主 PR + 1 个可选桌面壳 PR）

```text
                ┌─► PR-1 (Phase 1A: 品牌/模块统一 + agy 风格 lyonbruv CLI/Session)   [MED]
                │       └─► PR-2 (Phase 1B: TUI 16 规范 / 命令 + 6 项 P0 止血)       [MED]
基线 9cfb9c8 ───┼─► PR-3 (Phase 2: Go 单一 Invoke() 泛化总线 + 注册中心 + 强校验)     [HIGH]
                │       └─► PR-4 (Phase 3: 安全合规红线 + SSE/生产性能加固)           [HIGH]
                └─► PR-5 (Phase 4A: Lyon Bruv 图形端 4 项极小 /v1 增量前置)           [MED]
                        └─► PR-6 (Phase 4B: clients/lyon-bruv/web 纯图形 SPA MVP)    [HIGH]
                                └─► PR-7 (可选 Phase 5: clients/lyon-bruv/desktop Tauri v2)
```

> **并行与落地纪律**：无依赖的 PR 可走 `1 PR = 1 worktree = 1 branch` 并行开发，按依赖序本地合入并清理临时 worktree；**所有 PR 本地验证并经你确认后再按需同步到 `100.99.32.117`，未得明确指示绝不推送 GitHub。**

---

## 三、分阶段详细实施清单

### PR-1（Phase 1A · Gate Tier: `MED`）— 品牌切换 + `agy` 风格 `lyonbruv` CLI 与会话重构

#### 拟解决的问题
- 旧 `lysen` 品牌与 `harness/go.mod` (`lyonex`) 语义割裂；`skydive` 越界探测 `~/.lyon/config.json`。
- 裸启动强制走 `GetOrCreateProjectThread` 劫持旧目录线程并泄漏孤儿 session；启动从 `Plane-1(cursor=0)` 全量回放导致老审批弹窗弹出。
- `lysen logout --help` 真登出、`plugin remove --help` 发 `DELETE`；布尔全局参数带 `=false` 反变 `true`；`--model` 对老账号静默失效；默认端口 `:18240` 与服务端 `:8080` 错配；`whoami` 含义不清、`daemon` 暴露底层细节、`login --help` 展示未启用的 OAuth 选项、`doctor` 恒退出 0 且假检 `local_keys`；`login`/`logout` 把临时 env/flag 持久化写回 `config.json`；多目录 `ws-daemon` 单 PID 文件覆盖孤儿化；安装脚本重装清配置。

#### 改动清单
1. **品牌与模块重命名（38 活跃文件）**：
   - `harness/go.mod` 改为 `github.com/king-ly01/lyon-harness`，更新内部 30 文件 41 行 import。
   - `harness/cmd/{lysen,lysen-skydive}/` → `harness/cmd/{lyonbruv,lyonbruv-skydive}/`。
   - `harness/internal/ui/banner.go` 恢复 4 字母 `LYON` Logo + `Lyon Bruv` 标题；`harness/internal/tui/{view.go,auth_gate.go}` 主 Bot 显示 **`★ Lyon Bruv`**；`runtime/internal/model/client.go:819` `"lyonex:"` → `"lyon:"`。
   - 同步 `runtime/internal/gateway/handlers_install.go`（`/install.sh`、`/install.ps1` 重装保留已有字段并正确 JSON 转义；下载白名单切为 `lyonbruv`/`lyonbruv-skydive`/`ws-daemon`）、`scripts/deploy-remote.sh`、`.github/workflows/release.yml`、`contracts/v1/openapi.yaml`、`plugins/`、`README.md`、`.agents/skills/lyon-v1-protocol/scripts/check_contract.sh`。
2. **对齐 `agy` 会话生命周期**：
   - 先更新 `contracts/v1/openapi.yaml`：新增 `DELETE /v1/sessions/{sid}`（`capabilities.features.session_delete: true`）与 `GET /v1/events?from=tail`；在 `runtime/internal/gateway/` 与 `seams`/`pg`/`memory` 实现。
   - `harness/internal/cli/workspace.go` & `repl.go`：移除裸启动对 `GetOrCreateProjectThread` 的隐式劫持——**裸敲 `lyonbruv` 永远创建干净新会话**；`tui_backend.go` `StartPlane1` 从当前 tail 游标启动，杜绝老审批弹窗。
   - 支持 `lyonbruv -c/--continue`（续当前目录最近会话）、`lyonbruv -r/--resume [id]`（指定或交互列表选择历史会话）、`lyonbruv sessions [list|rm <id>]`；`-p` 独立运行不覆写当前目录 `-c` 锚点。
3. **CLI 瘦身与 P0 参数修复**：
   - 根帮助聚焦高频 6 入口：`lyonbruv`（含 `-c`/`-r`/`-p`）、`login` / `logout`（隐藏未启用的 `--google`/`--github`/`--oidc`，按 `/v1/auth/methods` 动态展示）、`sessions`、`status`（替代 `whoami`：账号 + 后端 + 模型 + 本地连接状态一眼看清）、`doctor`（真探针 + 真实非零退出码 + 可选 `--probe` + 去假 `local_keys`）、`version`。
   - 登录后次级命令（`models`/`plugin`/`repo`/`bot`/`review`）未登录统一友好提示先运行 `lyonbruv login`；`daemon` 及底层脚本原语折叠进 `Advanced`（`lyonbruv help --all`）。
   - 修复 `cli.go` 布尔 flag `=false` 误判；抽取统一 `parseSubFlags` 支持全部子命令 `--help` 与后置 `--json`；`DefaultRuntimeURL` 改为 `http://127.0.0.1:8080`；新增 `LoadDiskConfig` 修复 `login`/`logout` 污染配置；`--model` 经 `SubmitTurnReq.Options["model"]` 在 `runtime/internal/core/context.go` 优先于 Bot 默认模型生效；按目录哈希隔离 `ws-daemon` supervisor 状态。

#### 验收门禁
- `bash .agents/skills/lyon-v1-protocol/scripts/check_contract.sh` 输出 `7/7 CONTRACT_CHECK_ALL_PASS`。
- `config_test.go` 与 `pr1a_gateway_test.go` 断言绝不触碰 `~/.config/lyon/`、`${BIN_DIR}/lyon`、`${BIN_DIR}/lyonex`。
- 真机验证：`lyonbruv` 干净开新会话、`-c` / `-r` / `sessions` 正常、`lyonbruv logout --help` 仅打帮助不登出、`lyonbruv --yolo=false` 不启用 YOLO。

---

### PR-2（Phase 1B · Gate Tier: `MED` · 依赖 PR-1）— TUI 16 规范 `/` 命令 + 6 项 P0 止血

#### 拟解决的问题
- 欢迎页 `/resume 恢复会话` 与实际 `/resume <rev>` 自相矛盾；隐藏 `/new` 竟是新建 Bot；39 个 `/` 指令严重重叠。
- `/drawer <任意参数>` 走无 TTY `RunSlashFallback` 读 EOF 静默 `DENY`（或残留 `autoApprove=true` 静默放行）全账号审批。
- `Shift+Tab` 等全局键穿透弹窗劫持 `/connect`、`/market` 表单；`/model` 0 模型时按 `c` 死锁；YOLO 跨线程放行全账号审批；`/logout` 吞错；`r.activeTurnID` 永不刷新；窄屏 `panelRowMap` 点击无效；补全忽略别名；fallback 后输入框占位符退回 `@main`。

#### 改动清单
1. **收口为 16 个规范 `/` 指令**（`harness/internal/tui/modals.go`, `harness/internal/cli/repl.go`）：
   - **会话**：`/new`（别名 `/clear`，真正开干净新会话）、`/resume`（历史会话选择器）、`/compact`、`/status`
   - **协作与权限**：`/bot`（别名 `/bots`）、`/inbox`（别名 `/drawer`）、`/permissions`（别名 `/yolo`、`/auto-approve`、`/skip-permissions`，**严格按 `m.main.id` 线程级隔离**，严格遵守 Rule 4 仅放行非灾难性 `APPROVAL`）
   - **能力与环境**：`/model`（别名 `/models`）、`/connect`、`/market`（别名 `/plugin`）、`/workspace`（合并 `/local` `/cloud`，`WAKE_CLOUD` 仅唤醒不偷偷切模式）、`/repo`、`/memory`（合并 `/remember` `/forget`）
   - **设置与辅助**：`/settings`（别名 `/config`，整合 `theme`/`density`/`lang`/`thinking`/`effort` 并经 `LoadDiskConfig` 持久化到 `config.json`）、`/logout`（保留并修吞报错）、`/copy`、`/review`、`/help`、`/quit`（别名 `/exit`）
   - 从主补全菜单下线 `/skill`、`/mcp`、`/history`、`/snapshot`。
2. **修复 6 项 TUI P0 Bug**：
   - `/inbox` 与 `/drawer` 无论是否带参均由 TUI 原生接管，同时在 `panel.go` 禁止非 TTY 静默 resolve。
   - `tui/app.go` 按键路由中仅 `ctrl+c` 在弹窗之前（或优先关闭弹窗），`shift+tab`/`ctrl+y`/`ctrl+n`/`ctrl+b`/`ctrl+o` 全部移至 `if m.modal != ""` 之后。
   - `tui/modals.go` `/model` 弹窗将 `case "c"` 提至 `if n == 0` 之前。
   - `repl.go` `/logout` 仅在 `err == nil` 返回 `quit=true`，`modals.go` 先判 `err != nil` 再退出。
   - `tui_backend.go` 在 `SubmitTurn` 写入 `b.r.activeTurnID` 并在终态事件清零。
   - `tui/app.go` `mouse()` 接入 `m.panelRowMap` 窄屏点击；`menu()` 同时匹配 `c.Aliases`；`modals.go:315` 占位符统一使用 `botDisplayName`（保持 `Message Lyon Bruv`）。

#### 验收门禁
- `harness/internal/tui` 与 `harness/internal/cli` 全量 `-race` 单测覆盖上述 6 项 P0 回归 + 真机交互验收。

---

### PR-3（Phase 2 · Gate Tier: `HIGH`）— Go 模块化：单一编译式 `Invoke()` + 插件注册中心 + 进程内强 Schema 校验

#### 架构总拓扑（冷模块编译期强类型 + 热模块进程外泛化调用）

```text
+==============================================================================+
| ① 内核冷模块（Go 编译期强接口 seams/，永不泛化，K8s 滚动更新）                 |
|   PG17 FORCE RLS 事务 & 4大守卫 · Redis · COS/S3 · Auth · K8s/Incus · 隧道    |
+======================================+=======================================+
                                       │
                 Brain 工具表尾部索引 23 固定挂 1 个泛化入口（保 L3 KV Cache）:
                 plugin_invoke(target, arguments, workspace)
                                       │
                                       ▼
+==============================================================================+
| ② 统一泛化调用总线 runtime/internal/pluginbus/（PR-3 新增核心模块）           |
|                                                                              |
|  A. 注册中心（Plugin Registry · 单真源 + 无锁热快照）                         |
|   • 持久化单真源：复用现有 PG17 RLS 表 (mcp_servers / mcp_tool_cache /       |
|     user_packages)，新增 output_schema_json，绝不造第二套会漂移的表          |
|   • 活性与自注册：:8081 /internal/v1/registry/{register,heartbeat}           |
|     写入 Redis TTL (rt:plugin:hb:{id}, 30s 失联自动摘除)                     |
|   • 跨副本热更新：Redis 广播版本号 -> 后台重建快照并预编译全部 Schema ->     |
|     atomic.Pointer[RegistrySnapshot].Store(next) 读路径 0 锁 O(1) 原子切换   |
|                                                                              |
|  B. 唯一编译期入口：Invoker.Invoke(ctx, InvokeReq) (InvokeResp, error)       |
|   1. 快照无锁寻址 + 租户权限隔离校验（GLOBAL 或本人安装）                     |
|   2. 宿主进程内强类型校验（预编译 jsonschema/v6 校验入参，不合法直接拒掉）    |
|   3. PolicyEngine + HITL（ReadOnlyHint 自动免批 / 写入或高危弹审批卡）       |
|   4. ToolKeyedCircuitBreaker 按 plugin_id 隔离熔断 + ToolBulkhead(并发=8)    |
|   5. 唯一线缆转发 -> 出参 OutputSchema 强校验 -> 脱敏 -> AuditSink 审计      |
+=====================+====================================+===================+
                      │ 唯一线缆协议（MCP + HookSpec）       │
         ┌────────────┴────────────┐                       ▼
         ▼                         ▼               [进程外 Hook 插件]
 [远端 / 常驻插件]         [工作区本地/云插件]       PreTool / PostTool / Audit
 :8081 MCP Session Pool    gRPC 隧道 McpProxyReq    (超时隔离 + 失败降级)
 (按 userID+serverID 隔离) (ws-daemon 沙箱+热回滚)
         │                         │
         ▼                         ▼
 独立进程插件（Go / TS / Python / 外部 REST·gRPC·Dubbo 桥接壳）
```

#### 核心工程设计与精确改动清单
1. **`sdk/pluginv1/handler.go`（零外部依赖，守住 `sdk/go.mod` 无 `require` 红线）**：
   - 提供 `RawToolHandler`、`Handle[Req, Resp any]` 强类型泛型包装（插件作者写 100% 编译期强类型 struct，零 `map[string]any`）、`ToolContract`（显式声明 `InputSchema`/`OutputSchema`/`ReadOnlyHint`/`DestructiveHint`/`TimeoutMS`，不做 500 行易错反射编译器）、`RegisterReq`/`HeartbeatReq`/`InvokeReq`/`InvokeResp`。
2. **`runtime/internal/pluginbus/{registry,invoker,schema,pluginbus_test}.go`（新建，严禁 import `gateway`/`websearch`）**：
   - 在 `runtime/go.mod` 引入 `github.com/santhosh-tekuri/jsonschema/v6`；快照构建期预编译每项能力的 `InputSchema` & `OutputSchema`，热路径 `Invoke()` 零编译开销完成双向强类型校验（错误当场返回 `INVALID_ARGS` / `PLUGIN_OUTPUT_INVALID`）。
   - `Registry` 以现有 PG17 RLS 表为单真源 + Redis TTL 心跳 + Redis 版本广播 + `atomic.Pointer[RegistrySnapshot]` 无锁热切换。
   - **只认单一线缆协议（MCP HTTP/SSE & stdio + 进程外 `HookSpec`）**，拒绝在内核塞 4 套协议驱动；企业存量 REST/OpenAPI/gRPC/Dubbo 服务通过独立适配插件注册到同一总线。
3. **修复市场解析器与预检断链**：
   - `runtime/go.mod` 引入 `gopkg.in/yaml.v3`，重写 `runtime/internal/market/index.go` 替换手写 `parseSimpleYAMLMap`（根治 `plugin.yaml` 吞 `mcp_servers`/`hooks`）。
   - `runtime/internal/market/{github_fetch,installer}.go`：打通 `manifest.Entrypoint` 与 `WorkspacePkgReq.Manager = "npm"`；`installRemoteMCP` 在落库前强制执行 10s `ListTools()` 探活，0 工具或不通拒绝入库（根治“装了但 0 工具”）；成功则立即写缓存并广播版本。
4. **Brain、连接池、熔断与 `ws-daemon` 原子回滚**：
   - `runtime/internal/core/tools_catalog.go` 尾部索引 `23` 追加 `plugin_invoke`（前 23 个工具字节级不动，保 L3 KV Cache；同步 `statemachine_test.go:148`）；`tools_dispatch.go` 接入 `pluginbus.Invoker` 与 `ToolKeyedCircuitBreaker` + `ToolBulkhead`。
   - 新增 `runtime/internal/plugins/mcpclient/pool.go` 并接入 `gateway/internal_ai.go`：按 `(userID, serverID, configFingerprint)` 复用长会话（15m 空闲驱逐，严禁跨租户复用），消灭每次调用 3 轮 RTT 重握手；`:8081` 开放 `/internal/v1/registry/{register,heartbeat}`（受 `internalTokenMiddleware` 保护）。
   - `runtime/internal/hands/workspace_pkg.go`：保留 `<pkg>.prev` + `managed_mcp.json` 快照，新版本 `ReloadManaged()` 或探活失败时自动原子回滚；`mcpwatch.go` 用 16KiB `stderrRingBuffer` 替代 `io.Discard`，`DiscoverTools` 改为有界并发=4。

#### 验收门禁
- `arch_test.go` + `check_contract.sh` 7/7 全绿（`sdk/` 零外依、`harness/` 零 runtime/yaml/jsonschema）。
- `100.99.32.117` 实测：安装远端 MCP 立即发现工具；传错类型参数被宿主进程内 `INVALID_ARGS` 拦回；故意损坏插件包触发 `<pkg>.prev` 自动回滚并在错误日志看到 stderr。

---

### PR-4（Phase 3 · Gate Tier: `HIGH` · 依赖 PR-3）— 安全合规红线 + 生产性能加固

#### 改动清单
1. **Fail-Closed 密钥治理**：新增 `runtime/internal/bootstrap/secrets.go`，移除 `control.go` / `server.go` / `public.go` / `app.go` 生产默认硬编码回退密钥（仅 `LYON_DEV_MODE=true` 显式开启本地开发回退并打 WARN；同步更新测试 helper）；`market/installer.go:310` 删除 `SecretBox==nil` 明文落库兜底。
2. **边缘沙箱与 SSRF 防护**：`hands/mcpwatch.go` 接入 `applySandboxWrapper`（Cloud 强制 `bwrap` Fail-Closed，Local 遵循 `LYON_SANDBOX_WRAPPER`）；`hands/workspace_pkg.go` 下载校验接入 `netguard`（Pinned DNS + 封禁私网/回环/元数据），并增加 **`LYON_ARTIFACT_TRUSTED_HOSTS` 显式白名单**以放行集群内 MinIO 预签名地址（同时仍硬封 `169.254.169.254`）。
3. **外呼审计与禁明文 Secret**：`gateway/internal_ai.go` 的 `web.search` / `web.fetch` / `mcp.call` 全部补齐 `AuditSink.WriteRedacted`；`resolveMCPSecret` 删除末尾 `return ref` 明文直通。
4. **SSE 优雅停机 + Redis 事件唤醒**：`PublicServer` 新增 `shutdownCh` + `BeginShutdown()`，在 `ControlPlane.Shutdown` 先关闭 `shutdownCh` 让全部 SSE 秒级排空，彻底解决滚动升级卡死 35s 暴力掐断隧道的问题；`plugins/cache/redis` 增加 `PublishWake`/`SubscribeWake`，SSE 兜底轮询降至 `5s`。
5. **消除数据库/连接退化**：`openapi.yaml` + `handlers_inbox_admin.go` + `pg/repo_methods.go` 为 `GET /v1/inbox` 增加 keyset 游标分页（`?limit=&cursor=` + `next_cursor`）；`core/policy.go` `hasSessionAlwaysAllow` 改单 SQL `EXISTS` 彻底消 N+1；`tunnel/hub.go` 遇到断连及 60s 巡检自动关闭驱逐死 Pod Relay 连接。

#### 验收门禁
- 全量 `-race` + `check_contract.sh` 7/7；`100.99.32.117` 滚动重启 `deploy/lyon-control-plane` 验证 SSE 秒级优雅收尾、隧道零强杀；空载 SSE PG QPS 下降 >80%。

---

### PR-5（Phase 4A · Gate Tier: `MED`）— `Lyon Bruv` 图形客户端的 4 项极小 `/v1` 增量前置

#### 改动清单（纯 Go，~250 行，100% 向后兼容）
1. **同源 SPA 托管 + 可选开发期 CORS**：`lyon-core` 新增 `--web-dir` / `LYON_WEB_DIR`（永不劫持 `/v1/` `/admin/` `/healthz` `/readyz` `/downloads/` `/install.*`，带 `immutable`/`no-cache` 与严格安全响应头）及精确白名单 `--cors-origins`（绝不在 `Allow-Credentials: true` 时返回 `*`）。
2. **`HttpOnly + SameSite=Lax` Session Cookie + CSRF 防护**：`authMiddleware` 保持 `Authorization: Bearer` 绝对优先，回退读 `lyon_session` Cookie；Cookie 写操作强制校验 `Sec-Fetch-Site` + `Origin`；登出同步撤销 DB Token 并清 Cookie；OAuth 回调支持 `device=web` 直接 `302` 回应用；`GET /v1/capabilities` 声明 `features.cookie_auth: true`。
3. **`GET /v1/workspaces` 聚合列表**：在 `openapi.yaml` 补全 `/v1/workspaces` 与已实现的 `/v1/workspaces/{wid}`（清理 `route_parity_test.go:30` legacy 豁免），复用现有 `PackageStore.ListWorkspacesByUser` + 实时 `workspaceOnline` 校正。
4. **`GET /v1/artifacts/{artifact_id}/download?inline=1`**：限 20MiB 上限 + 严格安全 MIME 白名单（仅图片/PDF/纯文本/Markdown/CSV/JSON 允许 inline，**严禁同源 inline `text/html` / `image/svg+xml`**）+ `nosniff` + 沙箱 CSP；同时在 Helm/MinIO 配置补充 Bucket `PUT` CORS（防浏览器直传预签名 URL 预检失败）。

#### 验收门禁
- `route_parity_test.go` + Cookie/CSRF/Bearer/inline-MIME/SPA-404 单测全绿 + `check_contract.sh` 7/7。

---

### PR-6（Phase 4B · Gate Tier: `HIGH` · 依赖 PR-5）— 独立图形产品 `clients/lyon-bruv/web/`（零 TUI 泄漏）

#### 产品边界与工程规范
- **完全隔离**：位于 `clients/lyon-bruv/web/`，在 `go.work`、`harness/`、`runtime/` 与 `Dockerfile.core`（仅可选拷贝静态产物 `/app/web`，零 Node.js 运行时）之外。
- **极简依赖预算（14 个运行时包，<150KB gzip）**：`react 19` + `zustand` + `wouter` + `lucide-react` + `marked` + `dompurify` + 懒加载 `shiki` + `@floating-ui/react-dom` + `@tanstack/react-virtual` + `cronstrue` + `sonner` + Tailwind v4 + `openapi-typescript`（dev，从 `contracts/v1/openapi.yaml` 自动生成强类型客户端）。
- **纯 Grok-Bot 风格界面与交互**：
  - **左栏（助手通讯录）**：`★ Lyon Bruv` 置顶 + 状态灯 + 人话进度 + 顶部橙色 **`待你处理`** 聚合 + 底部 **`插件商店`** & **`简易模式`** 开关（默认开启，隐藏模型参数/Token/工作区黑话）。
  - **中栏（纯净对话流）**：工具默认折叠为单行自然语言进度 + **5 类通用交互卡片**（操作确认 / 澄清提问 / 提议审批 / 文件与成果预览 / 多助手协作进度）+ 悬浮异步任务条（直接输入插话 / 停止）+ `@` 提及（助手 + 带实时同步状态的插件胶囊）。
  - **右栏（可折叠详情抽屉）**：`概览` / `文件与页面` / `定时任务（可视化周期表单）` / `电脑（云电脑唤醒 + 本机连接）`。
  - **60 秒角色模板 Onboarding**：选 1–3 岗位模板 → 静默唤醒云电脑 + 装推荐能力 → 3 张示例卡秒出成果；建会话显式传 `execution_kind: "CLOUD"`（不继承 TUI 的 `LOCAL` 默认值）。
- **零 TUI 术语红线（CI 单元测试强制拦截）**：`clients/lyon-bruv/web/src/i18n/` 严禁出现 `ws-daemon`、`/compact`、`/steer`、`Turn`、`Thread`、`ETag`、`TOOL_PACK`、`SLUG` 等内部词。
- **前端工程硬指标**：Web Locks + `BroadcastChannel` 多 Tab 全局单条 Plane-1 SSE；90 行 `fetch` ReadableStream Plane-2 SSE（双游标 + `resync` 无条件用 `/snapshot` 覆写）；rAF 16ms 合批 + 分块冻结 Markdown（万字流式稳 60fps）；HTML 产物预览强制 `<iframe sandbox="allow-scripts" srcDoc={...}>`（**严禁 `allow-same-origin`**）。

#### 可选 PR-7（Phase 5 · `clients/lyon-bruv/desktop/`）
- 极薄 **Tauri v2** 桌面壳（~8–12MB 安装包，复用 `../web/dist`），提供系统托盘红点通知、OS 钥匙串令牌、一键托管本机 `ws-daemon` Sidecar 与全局快捷呼出。

---

## 四、8 大总体设计维度终审记分卡

| 维度 | 结论 | 本方案已前置化解的核心风险 |
|---|---|---|
| **1. 必要性** | ✅ 聚焦清晰 | 砍掉内核 4 协议膨胀、砍掉 Grok Bot 80% 消费/原生重资产；开发者 TUI 与客户图形端各服务明确人群。 |
| **2. 技术栈** | ✅ 最优分工 | 后端/手脚/TUI 纯 Go（30MB 控制面 + 15MB daemon）；图形端独立 React 19 + TS + Vite（<150KB gzip），零侵入 `go.work` 与 `Dockerfile.core`。 |
| **3. 语义抽象** | ✅ 边界正交 | 三层品牌隔离（`Lyon` / `Lyon Bruv` / `lyonbruv`）；冷模块强类型不泛化，热模块单真源 + 单一 `Invoke()`；前端纯投影零客户端同步引擎。 |
| **4. 性能约束** | ✅ 无超线性坑 | SSE 改 Redis Pub/Sub 唤醒 + Web 多 Tab 单 Plane-1 连接；`PolicyEngine` 单 SQL 消 N+1；MCP Session 池消 3-RTT；前端 rAF + 分块冻结 Markdown + 虚拟滚动。 |
| **5. 生产健壮性** | ✅ 闭环可控 | SSE `shutdownCh` 优雅排空；`ws-daemon` `.prev` + `managed_mcp.json` 双原子回滚 + stderr 环形缓冲 + 并行发现；`toolChain` 熔断+舱壁；Relay 死连接驱逐。 |
| **6. 安全合规** | ✅ 守死红线 | 物理隔离宿主机 `~/.config/lyon/secrets`；Fail-Closed 密钥；`netguard` + `LYON_ARTIFACT_TRUSTED_HOSTS` 兼顾防 SSRF 与内网 MinIO；`:8081` 全量外呼审计；Web `HttpOnly` Cookie + CSRF + `<iframe sandbox>`。 |
| **7. 用户体验** | ✅ 双端纯粹 | TUI 对齐 `agy` 零劫持 + 16 规范 `/` 命令；图形端 `Lyon Bruv` 术语黑名单 CI 门禁 + 60s 模板引导 + 简易模式 + 显式 `CLOUD` 会话。 |
| **8. 可扩展性** | ✅ 契约驱动 | 全部新接口严格先改 `contracts/v1/openapi.yaml` 并过 `route_parity_test.go` + `check_contract.sh`；`sdk/` 零外依；`Lyon Bruv` 无缝升级 Tauri v2。 |
