# `new_lyon` 架构规范、实施计划与调研文档索引

> **分支与基线**：`feat/grok-bot-runtime` @ `dbc170e`（不触碰 `origin/main` 单机版历史） · **更新日期**：2026-12-23  
> **当前架构形态**：**Lyon** 多 Bot 持久化 AI Agent 平台（`v4.6.0`）——采用 Go 1.24 3 模块 Monorepo（`sdk/` `github.com/king-ly01/lyon-sdk` 零外依 + `runtime/` `github.com/king-ly01/lyon-core` + `harness/` `github.com/king-ly01/lyon-harness`）+ `contracts/v1/` 单一契约真源 + 独立图形前端 `clients/lyon-bruv/web/`，通过同一 `/v1` 协议同时驱动 **`Lyon Bruv` 图形 Web 客户端**与 **`lyonbruv` / `lyonbruv-skydive` 开发者 CLI/TUI**，在 `100.99.32.117` 的 `radar-k3d` 集群（`lyon-core` namespace）验收落地。

## 核心权威文档（当前基线 · 2026-12-23 · `dbc170e`）

| 文档 | 内容说明 |
| :--- | :--- |
| **[../contracts/v1/openapi.yaml](../contracts/v1/openapi.yaml)** | **对外铁契约 OpenAPI 3.1（`v1.1.0`）**：`/v1/capabilities`（含 `cookie_auth`）、Bearer + `HttpOnly` Cookie 认证、账号级 `/v1/events`（含 `from=tail`）、`/v1/sessions/{sid}`、`/v1/bots`、`/v1/workspaces`、`/v1/inbox` keyset 分页、`/v1/artifacts/{id}/download?inline=1`、全局记忆、定时 Routine 与 Webhook |
| **[../spec/00-overview.md](../spec/00-overview.md)** ~ **[../spec/07-deploy-slices.md](../spec/07-deploy-slices.md)** | **`lyon-core` 模块化编码级规范（v4.7 / v3.0 架构基线）**：覆盖领域模型、API/CLI 契约、PG `0001–0009`（FORCE RLS）、Brain 运行时、Hands gRPC 隧道、工具面/Seam 与 K8s/Incus 部署切分 |
| **[lyon-full-architecture-v6.md](./lyon-full-architecture-v6.md)** | **Lyon 完整架构设计 v6（当前权威）**：平台核心改为 TypeScript 并以 `@deepseek-ai/cordis` 为内核（借鉴 DSH 思想）、插件全部用 Go 写并由 Cordis 管理、按 Cordis 状态生成每步工具快照与调用溯源、云电脑冷启动与对象存储、`100.99.32.117` 单机 100 并发与准入控制、`lyon-business` CLI 1:1 基线、超过 Grok Bot 的量化目标、扩展到 1 万 agent、M0–M6 逐步迁移计划 |
| [lyon-full-architecture-v5.md](./lyon-full-architecture-v5.md) | 完整架构设计 v5（Go 平台核心版本，已被 v6 取代） |
| **[lyon-bruv-overhaul-plan-v3.md](./lyon-bruv-overhaul-plan-v3.md)** | **Lyon & Lyon Bruv 全面重构与泛化热插拔架构方案（v3.0 · 全部 6 PR + `dbc170e` 已落地）**：品牌与本机路径隔离、`agy` 会话与 16 规范 `/` 命令、Go `pluginbus` 单一 `Invoke()` + `jsonschema/v6` 校验、安全与 SSE 加固、`/v1` Web 前置与 `clients/lyon-bruv/web/` SPA |
| **[env-dev-test-deploy.md](./env-dev-test-deploy.md)** | 本机开发、远程测试与 `radar-k3d`（`linyang@100.99.32.117:/home/linyang/lyon_go`）实测部署运维手册：Web SPA 构建、Fail-Closed 密钥治理、MinIO/腾讯云 COS、安全滚动重启与验收流程 |
| **[lyonbruv-tui-manual.md](./lyonbruv-tui-manual.md)** | **`lyonbruv` TUI 中文使用手册**：覆盖快速启动与会话管理、核心快捷键速查、多 Bot 协同（侧栏 `Enter`/`v`/`d` 与 `/bot`）、本地与在线 Skills/MCP 及 `/market` 支持链接与排障、模型/设置/线程级权限、工作区与 `WORKSPACE_OFFLINE` / `UNKNOWN_RECONCILE` / 公网 HTTPS 排障 |

## 历史演进与调研归档（只读参考，已被 v3.0 / spec v4.7 取代）

> 以下文档记录了早期版本架构演进、技术预研及外部产品对标分析，仅供溯源参考；当前开发、使用与排障请一律以上方核心权威文档和代码基线为准。

| 文档 | 历史阶段 / 归档说明 |
| :--- | :--- |
| [lyon-plugin-modularization-plan-v2.1.md](./lyon-plugin-modularization-plan-v2.1.md) | 热插拔体系与云端沙箱模块化中期方案（v2.2，核心热插拔总线已演进并合入 `v3.0` PR-3） |
| [lyon-comprehensive-overhaul-plan.md](./lyon-comprehensive-overhaul-plan.md) | 早期全面重构升级方案（v7，已被 `lyon-bruv-overhaul-plan-v3.md` 取代） |
| [grok-bot-adaptation-plan-v6.md](./grok-bot-adaptation-plan-v6.md) | 早期双侧适配改造方案（v6，曾沿用旧模块名，已被 `v3.0` 全量取代） |
| [grok-bot-architecture-analysis.md](./grok-bot-architecture-analysis.md) | 外部竞品参考：Grok Bot（`sand` v1.9.0）静态逆向架构分析报告（手脑分离与云地存储对标） |
| [grok-bot-client-investigation.md](./grok-bot-client-investigation.md) | 外部竞品参考：Grok Bot 客户端交互、多 Bot 编排与深度执行调研清单 |
| [grok-bot-research.md](./grok-bot-research.md) | 外部竞品参考：Grok Bot 交互机制与用户操作全动作调研报告 |
| [enterprise-agent-architecture-go-spec.md](./enterprise-agent-architecture-go-spec.md) | 早期单文件合并版 Go 架构规范（v4.2 归档，请以模块化 `spec/00..07` 为准） |
| [enterprise-agent-architecture-go-spec.html](./enterprise-agent-architecture-go-spec.html) | 早期 v4.2 规范 HTML 可视化归档 |
| [implementation-plan-v5.md](./implementation-plan-v5.md) | 早期 v5.0 工程实施计划（已被 `v3.0` 取代） |
| [lyon-core-integration-design.md](./lyon-core-integration-design.md) | 早期 v3.4 接入调研与闭环缺口记录 |
