# ADR-0002: 手脑分离下的 `lyon-business` `/` 指令四类路由对齐

- **状态**：Accepted
- **日期**：2026-12-24

## 背景
`king-ly01/lyon-business@53ce674` 是单体本机 CLI（UI、大脑、密钥、Git、文件、沙箱同进程），拥有完整的 54 条 `/` 指令与良好肌肉记忆；而本项目核心架构是严格的三端解耦（Harness 壳 / Brain 脑 / Hands 手）。若照搬单体实现，会直接破坏手脑分离。

## 决策
1. **范围收口**：CLI 只对齐 `lyon-business@53ce674` 的 `/` 指令体系 + 新增 `/freefall`（`/ff`），并修复 `/clear` 为“只清屏、保留当前会话”（不再等价 `/new`），不额外堆砌冗余指令。
2. **四类路由严守边界**：
   - `LOCAL_UI`（`/clear`、`/help`、`/?`、`/exit`、`/q`、`/theme`、`/density`、`/language`、`/verbose`、`/copy`、`/copy-mode`、`/export`、`/update`）：Harness 本地渲染与剪贴板操作；
   - `LOCAL_BRIDGE`（`/freefall`、`/voice`、`/desktop`）：本机外设采集，文本/意图走 `/v1`；
   - `BRAIN`（`/new`、`/sessions`、`/resume`、`/fork`、`/compact`、`/models`、`/connect`、`/permissions`、`/memory`、`/remember`、`/skills`、`/mcps`、`/plugins`、`/bot`、`/swarm`、`/workflow` 等）：Harness 薄壳发带 UUIDv7 `request_id` 的 `/v1` 请求（高危带 `HUMAN_ORIGIN`），Brain 为唯一状态权威；
   - `HANDS`（`/diff`、`/cd`、`/add-dir`、`/worktrees`、`/undo`、`/redo`、`/tasks`、`/sandbox`）：Harness → `/v1` → Brain 鉴权/只读不唤醒判断 → 派发给绑定的本机或云端 `ws-daemon`；
   - `AGGREGATE`（`/doctor`）：聚合本机 + Brain + Hands 诊断。
3. **动态发现**：服务端通过 `GET /v1/capabilities` 下发对齐指令与在线 Go 插件声明的 `cli_commands`。

## 护栏
- `harness/` 严禁 import `runtime/internal/*`、严禁持久化明文 LLM Key（`/connect` 凭据托管于服务端）、严禁直接 `exec.Command("git")`。
- 由自动化 Parity 测试强制锁定指令名、别名、路由分类与 `/clear` 行为。
