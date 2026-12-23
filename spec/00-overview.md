# `Lyon` 企业级 Workspace Agent Platform 架构总纲（Go + Web · v4.7 / v3.0）

> **版本**：v4.7 / v3.0（双产品矩阵 + 三模块 Go Monorepo + `pluginbus` 单热点总线下沉 + 独立 Web 客户端定稿） · **更新日期**：2026-12-23 · **基线提交**：`dbc170e`（分支 `feat/grok-bot-runtime`）  
> **目标仓库**：Go 1.24 **Multi-Module Monorepo**（`go.work` 含 `sdk/` + `runtime/` + `harness/`）+ 独立前端 `clients/lyon-bruv/web/` + 能力市场预设 `plugins/` + 协议契约 `contracts/v1/`  
> **部署基线**：生产 K8s（`K8sPod` + `Incus`）· 测试集群 3 节点 `radar-k3d`（独立 `lyon-core` namespace）· 支持 Control Plane `--web-dir` 同源直出 SPA  
> **产品定位**：以单一 `/v1` 线协议驱动**双产品形态**，面向多租户强隔离（PG17 `FORCE RLS` + `user_id`）：
> 1. **产品 A（开发者终端）**：`lyonbruv` 纯瘦分栏 TUI / Headless CLI（`harness/cmd/lyonbruv`）与 Windows 桌面浮窗桥接器 `lyonbruv-skydive`（`harness/cmd/lyonbruv-skydive`）；
> 2. **产品 B（独立图形 Web 客户端）**：**`Lyon Bruv`**（`clients/lyon-bruv/web/`，React 19 + TypeScript + Vite + Tailwind + Zustand），以 **`★ Lyon Bruv`** 为账号级常驻总管，面向非开发者与日常协作（零 TUI 术语泄漏、简易模式、5 类通用交互卡、多标签单 SSE 连接）。

---

## 1. 仓库四区拓扑与模块边界

| 目录 / 模块 | 标识 / 技术栈 | 职责与强边界约束 |
| :--- | :--- | :--- |
| **`sdk/`** | `github.com/king-ly01/lyon-sdk`（Go 1.24，**零第三方依赖**） | 共享协议与安全原语：`pluginv1/`（强类型 `Handle[Req,Resp]`、工具契约与钩子定义）、`redact/`（密钥脱敏）、`wirev1/`（公共线协议类型） |
| **`runtime/`** | `github.com/king-ly01/lyon-core`（Go 1.24） | 云端服务端与机械手：`cmd/lyon-core`（`--role=control\|brain\|codemode-worker\|all`）、`cmd/ws-daemon`、PG17 迁移 `migrations/0001..0009`、`internal/pluginbus/`、`internal/gateway/`、`internal/core/`、`internal/market/` |
| **`harness/`** | `github.com/king-ly01/lyon-harness`（Go 1.24） | 开发者纯瘦客户端：`cmd/lyonbruv`（Bubble Tea 分栏 TUI / `--inline` REPL / Headless）+ `cmd/lyonbruv-skydive`；**编译期禁止 `import runtime/internal/*`**，本机零 LLM/搜索密钥 |
| **`clients/lyon-bruv/web/`** | `lyon-bruv-web`（React 19 / TS / Vite / Tailwind / Zustand） | 独立图形化纯投影 Web SPA，仅通过 `/v1` REST + 双平面 SSE + `HttpOnly` Cookie 通信；可独立托管或通过 `lyon-core --web-dir` 同源直出 |
| **`plugins/`** | `plugins/index.yaml` + 能力包清单 | 能力市场内置与精选预设目录：`browser`（`TOOL_PACK`，内置云端无头浏览器）、`shipwright` / `grill-me`（GitHub `SKILL_PACK`）、`skydive-win`（Windows 桌面浮窗适配器） |
| **`contracts/v1/`** | `contracts/v1/openapi.yaml`（OpenAPI 3.1，Contract `1.1.0`） | `/v1` REST + 双平面 SSE 唯一权威契约，配合 `.agents/skills/lyon-v1-protocol/scripts/check_contract.sh` 守卫合约先行 |

---

## 2. 模块化规范导航与 Coding Agent 加载指南

本规范按契约域与协议边界拆分为 8 份子文档。**无论是人阅读还是给 Coding Agent 派工，只需加载 `00-overview.md` + 对应 1 份子规范即可开工**：

| 规范文件 | 覆盖范围与核心契约 | 派工加载场景 |
| :--- | :--- | :--- |
| **[00-overview.md](./00-overview.md)**（本文件） | 仓库拓扑、三条红线、双产品矩阵、`pluginbus` 总线、D1–D18 决策总览、六层全景图 | 所有任务的必读基线 |
| **[01-domain-lifecycle.md](./01-domain-lifecycle.md)** | 5 级执行内核、多租户 `user_id` + `FORCE RLS`、`agy` 风格 Session 生命周期、平级 Bot + Swarm、Turn 状态机、5 态销毁、`pluginbus` 能力生命周期与 `I1–I10` 断言 | 写 `runtime/internal/core/`、`runtime/internal/pluginbus/` 状态机与不变量测试 |
| **[02-api-cli-contract.md](./02-api-cli-contract.md)** | 铁契约 1：OpenAPI `1.1.0` 完整端点、Bearer + Cookie 双鉴权与 CSRF、双平面 SSE、`?inline=1` 预览、`/v1/market/*`、`--web-dir` SPA、`lyonbruv` 16 条标准 `/` 命令与 `Lyon Bruv` Web SPA 规范 | 写 `runtime/internal/gateway/`、`harness/internal/cli\|tui/`、`clients/lyon-bruv/web/` |
| **[03-storage-cache-oss.md](./03-storage-cache-oss.md)** | 铁契约 2：PG17 全量 9 份迁移（`0001..0009`）+ `FORCE RLS`、`HasSessionAlwaysAllow` 单 SQL、Inbox Keyset 游标分页、Redis `WakePubSub`/`rt:plugin:*` 与 COS/S3 产物安全约束 | 写 `runtime/migrations/`、`internal/plugins/store/pg/`、`cache/redis/`、`artifact/s3/` |
| **[04-brain-runtime.md](./04-brain-runtime.md)** | **脑层运行时**：7 类后台协程（含 `PluginRegistry.StartSyncLoop`）、`turns.options_json` 模型优先级、`PolicyEngine` 单 SQL、`ToolKeyedCircuitBreaker` + `ToolBulkhead` 与 `plugin_invoke` 链路 | 写 `runtime/cmd/lyon-core --role=brain`、`internal/core/`、`internal/middleware/` |
| **[05-hands-daemon-protocol.md](./05-hands-daemon-protocol.md)** | 铁契约 3：工作区 > 双执行面、完整 `handsv1` Protobuf、`os.Root`、`keptPty`、Worktree、无头浏览器 | 写 `runtime/api/proto/handsv1/`、`cmd/ws-daemon/`、`exechost/tunnel/`、`provisioner/` |
| **[06-tools-seams-codemode.md](./06-tools-seams-codemode.md)** | 铁契约 4：24 核心工具平铺前缀 + 延迟发现、`web_search/fetch` SSRF、Go `seams` 签名、洋葱链、`goja` 子进程 JSON-RPC | 写 `runtime/internal/seams/`、`internal/middleware/`、`internal/codemode/`、`websearch/` |
| **[07-deploy-slices.md](./07-deploy-slices.md)** | 目录结构、`radar-k3d` Helm 部署与端到端验收剧本 | 部署排期、写 `runtime/deploy/helm/` 与实机验收 |
| **极简蓝图 HTML** | [architecture.html](./architecture.html) · [flows.html](./flows.html) | 架构评审与可视化对照 |

---

## 3. 三条不可违背的架构红线

1. **手脑物理分离**：Agent 推理循环、System Prompt、对话上下文、Bot 策略、全部 LLM API Key、`web_search` 与远程 MCP/Git 凭证锁死在云端控制面（`:8081`）与加密存储（`secretbox`），**绝不进入任何云端/本地工作区或客户端配置**。
2. **手无智能（纯确定性机械手）**：云端与本地共用的纯 Go `ws-daemon` 不调大模型、不感知 `Bot` 概念、不存推理状态与平台密钥，只确定性执行 **4 组原子原语**（`fs.*` 含 `patch`、`exec/keptPty`、`mcp.proxy`、`cancel`）及运维帧（`QueryStep`、`Worktree`、`Snapshot`、`workspace_pkg` 包同步）。
3. **脑层 100% 无状态 + 数据分层物理隔离**：任意 Brain Pod 随时可 `kill -9`；热状态、门铃（`WakePubSub`）、实时流与插件心跳放 Redis（随时可清空，不备份）；全部执行账本、Lease、Codemode Journal、收件箱、多租户凭证与审计落 PostgreSQL 17（`FORCE RLS` + 双角色隔离 + PITR）；上传文件、能力包归档、大产物与云工作区备份落 COS/S3/MinIO（`users/{user_id}/` 前缀硬隔离）。

---

## 4. 双产品解耦架构与 `pluginbus` 单热点总线

### 4.1 同一 `/v1` 协议支撑双产品矩阵
`lyon-core` 通过版本化的 `/v1` REST + 双平面 SSE 契约，无差别服务两类产品（未来 App/IM 端同样即插即用）：
* **产品 A · `lyonbruv` 开发者 CLI / TUI（`harness/`）**：
  * 面向工程师的终端工作台，配置独立落盘于 `~/.config/lyonbruv/config.json`（与 `~/.config/lyon/` 零冲突）；
  * 裸执行 `lyonbruv` 遵循 `agy` 风格始终创建干净新 Session，`-c`/`-r` 续接或选会话，`-p`/`exec`/`review`/`doctor`/`status`/`sessions` 支撑脚本与 CI；
  * 16 条标准 `/` 命令 + 线程级 `/permissions`（`Shift+Tab`）+ 自动拉起并托管本地 `ws-daemon`；另提供 `lyonbruv-skydive` 对接 Windows 桌面浮窗。
* **产品 B · `Lyon Bruv` 独立 Web SPA（`clients/lyon-bruv/web/`）**：
  * 面向通用用户的图形化工作台，默认总管显示为 **`★ Lyon Bruv`**，通过自动化 `noTuiLeak.test.ts` 守卫彻底屏蔽 TUI 与线协议内部术语；
  * 纯浏览器 `HttpOnly SameSite=Lax` Cookie 鉴权（`cookie_only: true`、`Sec-Fetch-Site`/`Origin` CSRF 防护，零 `localStorage` 令牌）；
  * 跨标签页通过 `Web Locks` + `BroadcastChannel` 共享**唯一 1 条**平面 1 SSE（`GET /v1/events?from=tail`），5 类通用交互卡 + 简易模式（Easy Mode）+ 严格 `<iframe sandbox="allow-scripts">` 产物沙箱预览。

### 4.2 `pluginbus` 单 `Invoke()` 热插拔能力总线
为避免每增加一个插件或 MCP 能力都要改 Brain 核心代码，`runtime/internal/pluginbus/` 将持久化与动态插件收敛到**唯一热点调用路径 `Invoker.Invoke(ctx, pluginv1.InvokeReq)`**：
* **统一注册与无锁读快照（`Registry`）**：融合 PG17 RLS 持久化表（`mcp_servers` + `mcp_tool_cache` 含 `output_schema_json` + `user_packages`）与动态插件注册（`:8081 /internal/v1/registry/register` & `/heartbeat`，Redis 心跳键 `rt:plugin:hb:{id}` 默认 30s TTL，跨副本版本广播 `rt:plugin:ver`）；所有查询走 `atomic.Pointer[RegistrySnapshot]` 无锁读，并由 Brain 后台 `StartSyncLoop(3s)` 定期逐出过期心跳与拉取跨副本版本变更。
* **强校验 + 进程外钩子 + 单线派发（`Invoker.Invoke`）**：依次执行 ① 无锁租户隔离查表（`USER` 覆盖同名 `GLOBAL`）→ ② 预编译 `InputSchema` 校验 → ③ 进程外 `pre_tool` Webhook 钩子（带超时与 fail-open/closed）→ ④ 单线协议派发（`CLOUD_GATEWAY` 走 `:8081` 远程 MCP 池，工作区插件走 gRPC 隧道 `McpProxyReq`）→ ⑤ 预编译 `OutputSchema` 强校验 → ⑥ `post_tool`/`audit` 钩子 + 脱敏 + `AuditSink`。

---

## 5. 已拍板核心设计决策总览（D1–D18）

| 编号 | 决策主题 | 最终定案（详见对应子规范） |
| :---: | :--- | :--- |
| **D1** | 执行面与 Daemon | 纯 Go `ws-daemon` 单二进制反向 gRPC/HTTP 隧道接入，通吃云端与本地双执行面（[05](./05-hands-daemon-protocol.md)） |
| **D2** | 多角色拆分 | 单二进制 `lyon-core --role=control\|brain\|codemode-worker\|all`，K8s 拆双 Deployment（[04](./04-brain-runtime.md)、[07](./07-deploy-slices.md)） |
| **D3** | 云沙箱与无头浏览器 | `K8sPodProvisioner`（双 UID + `dind-rootless` + `/dev/shm` 256Mi）+ `IncusProvisioner`；内置 `browser` 能力包支持云端懒启动 Chromium+Playwright（[05](./05-hands-daemon-protocol.md)） |
| **D4** | 双产品解耦边界 | 同一 `/v1` 协议同时支撑开发者终端 `lyonbruv`（`harness/`）与独立图形 Web SPA `Lyon Bruv`（`clients/lyon-bruv/web/`），客户端均零大脑、零模型密钥（[02](./02-api-cli-contract.md)） |
| **D5** | 宕机防重与核账 | 非幂等写宕机不明标 `UNKNOWN` 并阻塞同 `Thread`，后台 `QueryStep` 最多探查 8 次，无果进收件箱待管理员 `/admin/.../reconcile` 解锁（[01](./01-domain-lifecycle.md)、[04](./04-brain-runtime.md)） |
| **D6** | 多租户鉴权与 AI 网关 | 控制面 `:8081` AI Gateway 为唯一 LLM/搜索/远程 MCP 密钥层（Brain 零密钥）；`0006` 落地多用户密码/GitHub Device Flow/Google/OIDC + 动态 Provider/Model 加密托管 + Bearer/Cookie 双鉴权与 CSRF 防护（[02](./02-api-cli-contract.md)、[03](./03-storage-cache-oss.md)） |
| **D7** | 脱敏审计与可观测 | `AuditSink` 默认异步落 PG 分区表 `audit_transcripts` + OTel；工具链严格保证 `SecretRedaction` 位于 `SpillPolicy` 内层，>64 KiB 产物先脱敏再落对象存储（[03](./03-storage-cache-oss.md)、[04](./04-brain-runtime.md)） |
| **D8** | 三维 MCP 与本地发现 | `0005`/`0007` 落地 `Scope × Placement × Per-Tool Permissions` 三维 MCP，兼容工作区 `.mcp.json`（忽略 `.worktrees/`，首次须 `HUMAN_ORIGIN` `MCP_TRUST`）与平台远程 MCP（[03](./03-storage-cache-oss.md)、[05](./05-hands-daemon-protocol.md)） |
| **D9** | 无状态 Codemode | 纯 Go `goja` 运行于短命子进程 `lyon-core --role=codemode-worker`（`stdin/stdout` JSON-RPC，OS 硬限 16 MiB / 5s，单 Brain 并发 `<= 4`）+ PG Journal 重放（[06](./06-tools-seams-codemode.md)） |
| **D10** | 资产与三层技能边界 | 内置原语编入二进制；`0005`/`0007` 落地三层 Skills（全局默认 + 按 Bot 绑定 + 版本修订）与用户级能力包 `user_packages`；密钥锁 `secretbox`/Vault；工具目录与心跳热存 Redis（[03](./03-storage-cache-oss.md)） |
| **D11** | 多租户强隔离与对象存储 | 多用户 `user_id` 强隔离 + PG17 全量 `FORCE RLS`（`app_user` / `brain_worker`）；COS/S3/MinIO 按 `users/{uid}/` 前缀隔离 + 15m 预签名 + `?inline=1` 20 MiB 白名单沙箱预览（[02](./02-api-cli-contract.md)、[03](./03-storage-cache-oss.md)） |
| **D12** | 工作区 > 双执行面 | 1 Session 可同时关联 `LOCAL` 与账号级共享 `CLOUD` 云电脑；支持多 Git 仓库托管（`0006` `git_connections`/`workspace_repos`，默认分支保护 + 零残留临时凭证）与 Worktree 隔离（[03](./03-storage-cache-oss.md)、[05](./05-hands-daemon-protocol.md)） |
| **D13** | 24 核心工具平铺前缀 | 24 个不可变内置核心工具平铺固定前缀吃满 L3 Prompt KV Cache（含 `apply_patch`、`exec_pty`、`artifact_read`、`web_search/fetch`、记忆/技能工具与 `plugin_invoke`），动态 MCP/插件延迟发现（[04](./04-brain-runtime.md)、[06](./06-tools-seams-codemode.md)） |
| **D14** | 平级 Bot 与后台 Swarm | 持久化 Bot 账号级常驻、全部平级（1 个 `is_primary` 总管 `★ Lyon Bruv`，上限 `<= 8`，换主前不可删）；后台 Swarm 工兵短命级联清理、1:N worktree、Fail-Closed + 5 条不变式 + `I1–I10`（[01](./01-domain-lifecycle.md)） |
| **D15** | 跨副本隧道与唤醒优化 | Headless `:9091 TunnelRelay` 跨副本转发；Redis `WakePubSub`（`rt:wake:feed\|thread\|inbox:*`）驱动控制面 SSE 毫秒级推送，替代高频轮询（[03](./03-storage-cache-oss.md)、[07](./07-deploy-slices.md)） |
| **D16** | 多模块 Monorepo 与解耦 | 升级为 `sdk/`（零依赖）+ `runtime/` + `harness/` 三 Go 模块 + `clients/lyon-bruv/web/` 独立 SPA + `contracts/v1/`；`lyon-sdk` 共享 `pluginv1/redact/wirev1`，严禁 `harness/` 引用 `runtime/internal/*` |
| **D17** | `pluginbus` 与能力市场 | `0007` + `0009` 落地 `/v1/market/*` 一键装包/上传/卸载、`ws-daemon` 上线自动同步 `workspace_package_sync`，并经 `pluginbus` 单 `Invoke()` 路径执行预编译入出参校验与进程外 Hooks（[01](./01-domain-lifecycle.md)、[04](./04-brain-runtime.md)） |
| **D18** | 工具韧性与单次模型覆写 | Brain 工具洋葱链内置 `ToolKeyedCircuitBreaker`（按插件/工具隔离熔断）与 `ToolBulkhead`（每键并发隔离上限 8）；`0008` 新增 `turns.options_json` 支持单 Turn 模型/推理力度覆写；`PolicyEngine` 改单 SQL `HasSessionAlwaysAllow`（[03](./03-storage-cache-oss.md)、[04](./04-brain-runtime.md)） |

---

## 6. 六层全景架构图（v4.7）

```text
+===========================================================================================================+
| [ 入口层 · Channels ]                                                                                     |
|  • 产品 A: lyonbruv CLI/TUI (harness/ · Bearer · ~/.config/lyonbruv/config.json · 16 `/` 命令 · --local)  |
|            lyonbruv-skydive (Windows 桌面浮窗适配器)                                                       |
|  • 产品 B: Lyon Bruv Web SPA (clients/lyon-bruv/web/ · HttpOnly Cookie · Web Locks 单 SSE · 5 通用卡)     |
+========================================+==========================================+=======================+
                                         | HTTPS / 双平面 SSE / --web-dir SPA       | 上传 / 产物直传
                                         v                                          | (15m 预签名 / ?inline=1)
+===================================================================================+=======================+
| [ ① 控制面 · Control Plane (lyon-core --role=control · replicas=2 · 唯一密钥层) ]  |                       |
| • :8080 REST + 双平面 SSE + SPA托管 : Bearer/Cookie 双鉴权 + CSRF 防护 · WakePubSub 实时推 · ?inline=1 沙箱|
| • Auth & 多租户隔离                 : 密码/GitHub/Google/OIDC · PG17 FORCE RLS (app_user) · HUMAN_ORIGIN  |
| • :8081 内网 AI GW / MCP池 / 插件注册: LLM/搜索/远程MCP密钥 · /internal/v1/registry/register|heartbeat    |
| • 能力市场 & Policy & Needs You     : /v1/market/* · Keyset 分页收件箱 · Admin reconcile 解锁              |
| • Workspace Mgr & :9090/:9091 隧道  : K8sPod + Incus + Local 配对 · Headless TunnelRelay 跨副本转发       |
+======================+====================================+=======================+                       |
                       | 1. 先写 PG control_inbox (幂等)    | 2. 经 Redis 按门铃     |                       |
                       v                                    v    Ctrl / WakePubSub  |                       |
+===================================================================================+                       |
| [ ② 脑层 · Pure Brain Center (lyon-core --role=brain · replicas=3 · 100% 无状态 · 零 LLM/搜索密钥) ]     |
| • 7 类后台协程       : RedisCtrlSubscriber · ReadyPoller(250ms) · SwarmBatchCoalescer · UnknownReconciler |
|                        RoutineLoop · WebhookLoop · PluginRegistry.StartSyncLoop(3s)                       |
| • 上下文与单Turn覆写 : 5段不可变提示 + 24核心工具前缀 · turn.OptionsJSON["model"] 覆盖 Bot/默认模型      |
| • 无状态 Codemode    : 短命子进程 --role=codemode-worker (goja · stdio RPC · 16MiB/5s · <=4) + PG Journal |
| • 2 条洋葱中间件链   : [模型链] OTel→限流预算→KeyedCB→PrefixCache(24工具)→调内网 :8081                     |
|                        [工具链] OTel→Policy(单SQL)→Schema→Sandwich→FileQueue→ToolKeyedCB→ToolBulkhead→    |
|                                 Spill(>64KiB)→SecretRedaction→执行器(含 plugin_invoke -> pluginbus)        |
+======================+=================================================+==========+                       |
                       | (PG 账本/编排/能力表 · Redis 广播 · 调 :8081)    | (ExecHost 经 :9091 隧道转发)     |
                       v                                                 v                                  |
+-----------------------------------------------------+   +---------------------------------------------+   |
| [ ③ 缓存层 · Redis (对讲机 + 便利贴 · 不备份) ]     |   | ⛔ 红线: Agent/LLM Key/搜索 Key 禁入 ⛔     |   |
| • L1 本地内存: activeRuns · RegistrySnapshot 原子指针|   |    云端 NetworkPolicy/Incus ACL:            |   |
| • L2 路由门铃: rt:thread:owner · rt:ws:tunnel       |   |    禁工作区互访 · 禁内网 · 禁 169.254       |   |
|   WakePubSub(rt:wake:*) · rt:brain:ctrl:{node}      |   |    本地 --mode=local: os.Root + 白名单exec  |   |
| • L2 流/插件: rt:delta(15m) · rt:tools(10m)         |   +-----------------------+---------------------+   |
|   rt:plugin:hb:{id}(30s) · rt:plugin:ver(24h)       |                           | (控制帧插队+4MB背压)    |
+--------------------------+--------------------------+                           v                         |
                           | (缓存失效全量回源 PG)        +---------------------------------------------+   |
                           v                              | [ ⑤ 手层 · ws-daemon (纯 Go · 云/本地共用) ] |   |
+-----------------------------------------------------+   | • 零 Bot 感知 · 无平台密钥 · step_id 幂等   |   |
| [ ④ 持久化存储 · 多租户 PG17 FORCE RLS + COS/S3 ]   |   | • --mode=cloud|local 统一反向隧道接入       |   |
| • PostgreSQL 17 (migrations/0001..0009 · 开 PITR)   |   | • 4 组原语: fs.*(含patch+os.Root) / keptPty |   |
| • secretbox 加密列 / K8s Secret / Vault             |   |   mcp.proxy(忽略.worktrees) / 精准PGID强杀  |   |
| • COS / S3 / MinIO (纯Go SigV4, 自动 Virtual-Host) <=+  | • WorktreeReq · QueryStep · workspace_pkg   |   |
|   users/{uid}/uploads|snapshots|packages/...        |   +-----------------------+---------------------+   |
+-----------------------------------------------------+                           | (本机 <1ms 读写热盘)     |
                                                                                  v                         |
                                                          +---------------------------------------------+   |
                                                          | [ ⑥ 工作区 > 双执行沙箱 (LOCAL + 共享CLOUD) ]|
                                                          | • LOCAL: os.Root 锁项目目录 + .lyon-worktrees|
                                                          | • CLOUD: K8s(双UID+dind+Chromium) 或 Incus  |
                                                          |   休眠前刷 COS/S3 · 多仓 Git 零残留凭据同步  |
                                                          +---------------------------------------------+---+
```

---

## 7. 当前已落地能力基线（`dbc170e`）与后续演进边界

* **已完整落地并具备测试守卫的基线（v4.7 / v3.0）**：
  * `migrations/0001..0009` 全量 Schema + PG17 `FORCE RLS` + 单 SQL `HasSessionAlwaysAllow` + Keyset 分页；
  * 控制面 Bearer/Cookie 双鉴权、CSRF 防护、密码/GitHub/Google/OIDC 登录、动态 LLM Provider/Model 托管、多 Git 仓库绑定与默认分支保护、`/v1/market/*` 能力市场、`?inline=1` 沙箱预览、`--web-dir` SPA 同源托管；
  * Brain 7 类协程、24 核心工具前缀、5 段不可变系统提示、6 段无损 85% 压缩、`turns.options_json` 单次模型覆写、`ToolKeyedCircuitBreaker` + `ToolBulkhead`、`pluginbus` 单 `Invoke()` 总线、双平面 SSE + `WakePubSub`；
  * 产品 A `lyonbruv` 完整 TUI/REPL/Headless CLI（16 标准 `/` 命令）+ `lyonbruv-skydive` Windows 桥接器；
  * 产品 B `Lyon Bruv` 独立 Web SPA（`clients/lyon-bruv/web/`，Web Locks 单 Plane-1 SSE、5 通用卡、简易模式、`noTuiLeak` 守卫、沙箱 `<iframe>`）。
* **后续可选演进预留（接口已就位）**：
  * 原生桌面/移动端 App 与 Slack/Teams/飞书双向 IM Channel（直连 `/v1`）；
  * 云电脑实时 VNC / "Take over" 交互；
  * ClickHouse 大规模审计存储后端切换（替换 `AuditSink` 默认 PG 分区表实现）；
  * 1Password / 外部企业 KMS 密钥托管适配器与生产级 Incus 实机集群编排。
