# `new_lyon` 架构规范、实施计划与调研文档索引

> **分支与基线**：`feat/grok-bot-runtime`（不触碰 `origin/main` 单机版历史） · **定稿日期**：2026-12-20  
> **目标形态**：面向个人的 **Grok Bot** 平台——采用 **Go Multi-Module Monorepo**（`runtime/` `github.com/king-ly01/lyon-core` + `harness/` `github.com/king-ly01/lyonex` + `contracts/v1/`），账号级常驻 Primary Bot + 按本地目录自动挂载独立 Project Thread + 账号级 `GET /v1/events` 看板 + 5 模块分栏 TUI + 后台 Swarm + 全局记忆/技能 + 定时 Routine & Webhook 推送，在 `100.99.32.117` 的 `radar-k3d` 集群验收。

## 核心权威文档（最新定稿 · 2026-12-20）

| 文档 | 内容说明 |
| :--- | :--- |
| **[grok-bot-adaptation-plan-v6.md](./grok-bot-adaptation-plan-v6.md)** | **最新双侧改造总方案（v6 定稿）**：含 `/grill-me` 锁定的全部 5 项决策、Monorepo 拓扑、P0/P1 全量改造清单与 M0–M5 里程碑 |
| **[../contracts/v1/openapi.yaml](../contracts/v1/openapi.yaml)** | **对外铁契约 OpenAPI 3.1（v1.1.0）**：`/v1/capabilities`、账号级 `/v1/events`、`/v1/bots`、Project Thread、历史冷读、全局记忆、定时 Routine、离线 Webhook |
| **[../spec/00-overview.md](../spec/00-overview.md)** ~ **[../spec/07-deploy-slices.md](../spec/07-deploy-slices.md)** | **`lyon-core` 模块化编码级规范（已同步至 v4.3 / v6）**：覆盖领域模型、API/分栏 TUI、PG `0001–0003`、Brain 增强、Hands 协议、工具面与 Monorepo 部署 |
| **[env-dev-test-deploy.md](./env-dev-test-deploy.md)** | 本机开发与远程测试/部署机（`linyang@100.99.32.117:/home/linyang/lyon_go`）实测环境画像、`radar-k3d` 拓扑与部署工作流 |

## 调研与历史归档

| 文档 | 内容说明 |
| :--- | :--- |
| [grok-bot-architecture-analysis.md](./grok-bot-architecture-analysis.md) | Grok Bot（`sand` v1.9.0）REA 静态逆向分析报告（手脑分离、6 步本机通道、`ExecServerMessage` 与云/地三层存储证据） |
| [grok-bot-research.md](./grok-bot-research.md) | Grok Bot 官方文档与 `xai-org/grok-build` 源码调研（常驻 Primary Bot、路径 A vs 路径 B 机制、用户 5 阶段动作矩阵与闭环不变式） |
| [enterprise-agent-architecture-go-spec.md](./enterprise-agent-architecture-go-spec.md) | 早期合并版 Go 主规范（历史归档，最新模块化规范请以 `spec/00..07` 与 `v6` 计划为准） |
| [implementation-plan-v5.md](./implementation-plan-v5.md) | 早期 v5.0 工程实施计划（历史归档，已被 `grok-bot-adaptation-plan-v6.md` 取代） |
| [enterprise-agent-architecture-go-spec.html](./enterprise-agent-architecture-go-spec.html) | 早期 v4.2 规范 HTML 可视化版（历史参考） |
| [lyon-core-integration-design.md](./lyon-core-integration-design.md) | 早期 v3.4 接入调研记录（历史参考） |
