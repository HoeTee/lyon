# Architecture Decision Records (ADR)

本目录记录 Lyon 项目的关键架构拍板。每条 ADR 保持简短，只记录**背景、最终决策、否决方案与落地护栏**；可由代码或测试强制执行的规则同步固化在门禁脚本与单元测试中。

| ID | 标题 | 状态 | 日期 |
| :--- | :--- | :--- | :--- |
| [0001](./0001-ts-cordis-core-with-go-plugins.md) | 平台核心采用 TS + Cordis，业务插件全部采用 Go 独立进程 | Accepted | 2026-12-24 |
| [0002](./0002-brain-hands-harness-slash-routing.md) | 手脑分离下的 `lyon-business` `/` 指令四类路由对齐 | Accepted | 2026-12-24 |
| [0003](./0003-native-tool-snapshots-and-minimal-memory.md) | Cordis 每步原生工具快照、淘汰 `plugin_invoke` 与极简基础记忆 | Accepted | 2026-12-24 |
| [0004](./0004-freefall-voice-and-desktop-plugin.md) | `lyon/freefall` Go 插件与 `/freefall` 语音/桌面桥接设计 | Accepted | 2026-12-24 |
| [0005](./0005-lease-fencing-and-cold-start-workspaces.md) | 保留 Lease 围栏令牌与云电脑冷启动 / DSec 安全加固 | Accepted | 2026-12-24 |
| [0006](./0006-folder-bounded-agent-workflow.md) | 文件夹划界、硬门禁驱动与真实环境验证的多 Agent 研发流程 | Accepted | 2026-12-24 |
