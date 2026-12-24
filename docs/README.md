# Lyon 文档索引

> 历史调研、v1–v6 迭代草稿与单文件旧规范已清理（可在 Git 历史中查阅）；所有当前架构设计与决策均已收口至根目录 [DESIGN.md](../DESIGN.md) 与 [adr/](../adr/README.md)。

## 权威文档导航

| 文档 | 定位 |
| :--- | :--- |
| **[../DESIGN.md](../DESIGN.md)** | **系统架构设计与完整项目修改计划（唯一真源）**：三端手脑分离、TS Cordis 核心 + Go 插件宿主、工具与 `/` 指令分层、`lyon/freefall`、冷启动云电脑与 Phase 0–6 实施计划 |
| **[../adr/README.md](../adr/README.md)** | **架构决策记录（ADR-0001 ~ ADR-0006）**：逐条记录关键技术选型、否决方案与落地护栏 |
| **[../contracts/v1/openapi.yaml](../contracts/v1/openapi.yaml)** | **对外唯一协议铁契约（OpenAPI 3.1）**：`/v1` REST 与双平面 SSE 协议规范 |
| **[lyonbruv-tui-manual.md](./lyonbruv-tui-manual.md)** | `lyonbruv` 开发者 CLI / TUI 操作手册 |
| **[env-dev-test-deploy.md](./env-dev-test-deploy.md)** | 开发、测试与 `radar-k3d` 部署运维手册 |
| **[../spec/00-overview.md](../spec/00-overview.md) ~ [../spec/07-deploy-slices.md](../spec/07-deploy-slices.md)** | 现有 Go `runtime/`（`lyon-core`）过渡期编码级参考规范（PG 迁移 `0001–0009`、Hands 协议、状态机） |
