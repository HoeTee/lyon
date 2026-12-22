# Skydive Windows 桌面浮窗适配器 (`skydive-win`)

本插件目录为 Lyon `/v1` 控制面提供针对开源 Windows 桌面悬浮窗项目 [`lzx6133-cloud-all/dsh-skydive-win`](https://github.com/lzx6133-cloud-all/dsh-skydive-win) 的集成指南与适配说明。

## 开源归属 (Attribution)

- 上游项目：`lzx6133-cloud-all/dsh-skydive-win`
- 许可证：**MIT License** — Copyright (c) 2026 txyiloveyou
- Lyon 侧适配实现：`harness/internal/skydive/` 与 `harness/cmd/lyonbruv-skydive/`（纯 Go、零第三方重依赖、零服务端内部包耦合）

## 工作原理

```text
HarnessPanel.exe --plugin (Windows WPF 浮窗 / 语音 / 热键)
        │  stdin / stdout NDJSON (7-in / 6-out)
        ▼
lyonbruv-skydive.exe (SHA-256 完整性校验 + 纯 Go 协议桥接)
        │  HTTPS / Tailscale — Lyon /v1 REST + Dual-Plane SSE + Inbox SSE
        ▼
lyon-core (Control Plane + Brain + Cloud / Local Workspace)
```

1. **启动前完整性校验**：`lyonbruv-skydive.exe` 读取 `--panel-dir` 下的 `integrity.json`（自动兼容 UTF-8 BOM），校验 `HarnessPanel.exe` 的 64 位小写 SHA-256 摘要；任何篡改或缺失都会直接拒绝启动。
2. **协议 1:1 映射**：完整支持上游 `visibility`、`send`、`steer`、`interrupt`、`stop`、`new`、`takeover`、`answer`、`guide`、`cancel-guide` 输入帧与 `state`、`ack`、`question`、`dismiss`、`guided`、`control` 输出帧。
3. **优雅退出**：收到 `SIGINT`/`SIGTERM` 时自动向 `HarnessPanel.exe` 发送 `{"kind":"control","op":"exit"}` 并等待窗口清理退出。

## 相比上游独立运行，在 Lyon 上更强的能力

| 能力 | 上游本地模式 | Lyon `/v1` 适配模式 |
| --- | --- | --- |
| 运行中插话 (`steer`) | 依赖子进程 IPC 注入或重启接管 | **原生 `POST /v1/threads/{tid}/turns/{turn_id}/control` (`STEER`)**，步骤边界无损生效；若回合刚结束 (`409 TURN_ALREADY_TERMINAL`) 自动回退为新回合 |
| 远程与跨网访问 | 仅限本机运行 | 支持 **Tailscale / HTTPS 远程连接**集群内 `lyon-core`，本机不存任何 LLM API Key |
| 多端审批同步 | 单机浮窗独占 | 订阅 `GET /v1/inbox/events`，在 TUI/Web/其他设备处理审批后，浮窗**自动 `dismiss`** 同步关闭 |
| 断线游标恢复 | 无服务端持久游标 | 完整支持 Plane-2 `Last-Event-ID`、`delta_cursor` 及 `event: resync` 快照重置 |
| 安全护栏 | 本地确认 | 严格区分 `APPROVAL` / `QUESTION` / `MCP_TRUST` / 各类 `PROPOSAL`，且**绝不**对 `UNKNOWN_RECONCILE` 调用普通 resolve |

## 环境要求与诚实说明

- **操作系统**：运行 `HarnessPanel.exe` 需要 **Windows 10 / Windows 11**（WPF 桌面环境）。Linux / macOS 仅支持 `--stdio` 无头协议模式用于自动化集成测试。
- **桌面 GUI 自动化 (Windows CUA)**：`lyonbruv-skydive.exe` 本身只负责 UI 浮窗与 Lyon `/v1` 的通信桥接，不包含本地桌面点击驱动。若需要 Agent 直接操控 Windows 本地窗口，需要配合支持 Windows CUA 工具的本地执行端；连接默认云端沙箱时可执行代码、终端、搜索及无头浏览器任务。
- **只读引导 (`guide`)**：根据 Lyon Harness 零本地模型密钥原则，`guide` 当前会返回清晰降级提示（`只读引导需服务端无工具端点，暂未启用`），不会在客户端直连任何大模型 API。

## 快速开始

### Windows (真实浮窗)

```powershell
# 1. 下载或构建 lyonbruv-skydive.exe（也可从 <runtime_url>/downloads/windows-amd64/lyonbruv-skydive.exe 下载）
# 2. 使用已登录的 ~/.config/lyonbruv/config.json（自动兼容旧版 ~/.config/lysen 与 ~/.config/lyonex）启动：
.\lyonbruv-skydive.exe --panel-dir "C:\path\to\dsh-skydive-win"
```

### Linux / CI (`--stdio` 模拟浮窗)

```bash
cd harness
GOWORK=off go run ./cmd/lyonbruv-skydive --stdio --server http://127.0.0.1:8080 --token "<user_token>"
```
