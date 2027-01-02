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
| [0007](./0007-dedicated-speech-api-and-rtx-local-sidecar.md) | 独立语音协议 `/v1/speech/*`、本地 RTX GPU 语音 Sidecar 与双腿独立选路 | Accepted | 2026-12-27 |
| [0008](./0008-dsh-bundle-per-bot-isolation-and-mcp-dto.md) | DSH Bundle 单 Bot 能力隔离与 MCP 清单白名单公开 DTO | Accepted | 2026-12-27 |
| [0009](./0009-cross-bot-collaboration-and-voice-call-projection.md) | 跨 Bot 协作洁净时间线投影、`@Bot` 身份解析与持久化语音通话记录 | Accepted | 2026-12-27 |
| [0010](./0010-go-core-cordis-plugin-control-cloud-only-extensions.md) | Go 主控核心 + TS Cordis 专职插件热插拔控制 + 双层容器隔离 + 云端独占扩展边界 | Accepted | 2026-12-27 |
| [0011](./0011-public-progress-message-identity-and-speech-updates.md) | Bot 公开进度、消息身份与语音服务商原位编辑 | Accepted | 2026-12-28 |
| [0012](./0012-cloud-multi-display-desktop-and-microvm-isolation.md) | 云端多屏桌面、独占接管与外网多租户隔离 | Accepted | 2026-12-28 |
| [0013](./0013-wave14-voice-bridge-pg-preferences-vision-and-shipwright-qa.md) | 实时语音桥接、账户偏好同步、视觉附件与 Shipwright QA 隔离 | Accepted | 2027-01-02 |
| [0014](./0014-desktop-tauri-point-and-chat-and-ci-qa-loop.md) | LyonBot 原生桌面端、浮动头像、Point and Chat 与 CI 验证闭环 | Accepted | 2027-01-02 |
