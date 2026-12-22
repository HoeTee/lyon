---
name: skydive-win
description: "Guide and workflow for connecting the stock Windows WPF floating overlay HarnessPanel.exe (from lzx6133-cloud-all/dsh-skydive-win, MIT) to Lyon /v1 via lyonbruv-skydive.exe."
version: "1.0.0"
tags: ["windows", "overlay", "desktop", "voice", "skydive"]
---

# Skydive Windows 桌面浮窗 (`skydive-win`)

本技能说明如何将上游开源 Windows 悬浮球/语音浮窗 `HarnessPanel.exe`（[`lzx6133-cloud-all/dsh-skydive-win`](https://github.com/lzx6133-cloud-all/dsh-skydive-win)，MIT License，Copyright (c) 2026 txyiloveyou）原封不动地通过 `lyonbruv-skydive.exe` 接入 Lyon `/v1` 控制面。

## 架构与隔离原则

- **零改写原版浮窗**：直接复用官方 `HarnessPanel.exe --plugin` 的标准输入/输出 NDJSON 协议，并在启动前使用 `integrity.json` 校验 `HarnessPanel.exe` 的 SHA-256 摘要，防篡改。
- **零本地模型密钥**：`lyonbruv-skydive.exe` 严格遵循 Lyon Harness 隔离约束，本地仅读取 `~/.config/lyonbruv/config.json`（兼容旧版 `lysen`/`lyonex` 配置，绝不触碰 `~/.config/lyon/`，或 `--server` / `--token`）中的 `runtime_url` 与用户 Bearer Token，不保存任何 LLM / WebSearch API Key。
- **全量 `/v1` 映射**：
  - `send` → `POST /v1/sessions`（按需）+ `POST /v1/threads/{tid}/turns`（带 UUIDv7 `request_id`、`execution_hint: "AUTO"` 及可选应用偏好前缀）
  - `steer` → 原生 `POST /v1/threads/{tid}/turns/{turn_id}/control` (`kind: "STEER"`)；空闲或遇到 `409 TURN_ALREADY_TERMINAL` 时自动回退为新回合 `SubmitTurn`
  - `interrupt` / `stop` / `takeover` → `POST /v1/threads/{tid}/turns/{turn_id}/control` (`kind: "CANCEL"`)
  - `new` → 轮换新会话并重绑 Plane-2 SSE (`GET /v1/threads/{tid}/events`)
  - `answer` → `POST /v1/inbox/{item_id}/resolve`（覆盖 `APPROVAL`、`QUESTION`、`BOT_ESCALATION`、`BOT_CREATE_PROPOSAL`、`ROUTINE_CREATE_PROPOSAL`、`SKILL_CREATE_PROPOSAL`、`MCP_TRUST`；遇到 `UNKNOWN_RECONCILE` 严格拒绝调用普通 resolve 并提示管理员执行 `/admin reconcile`）
  - `guide` → 遵循无本地密钥约束优雅降级提示

## 在 Windows 10/11 上启动

1. 从 Lyon 控制面下载 `lyonbruv-skydive.exe`（`<runtime_url>/downloads/windows-amd64/lyonbruv-skydive.exe`）或自行交叉编译：
   ```bash
   cd harness && GOOS=windows GOARCH=amd64 CGO_ENABLED=0 GOWORK=off go build -o lyonbruv-skydive.exe ./cmd/lyonbruv-skydive
   ```
2. 准备原版 `dsh-skydive-win` 目录（包含 `HarnessPanel.exe`、`panel.xaml`、`whale-pointer.ico`、`integrity.json` 等文件）。
3. 确保已运行 `lyonbruv` 登录（生成 `~/.config/lyonbruv/config.json`），然后启动：
   ```powershell
   .\lyonbruv-skydive.exe --panel-dir "C:\path\to\dsh-skydive-win"
   ```
   也可显式覆盖地址与令牌（支持 Tailscale 内网地址）：
   ```powershell
   .\lyonbruv-skydive.exe --panel-dir "C:\path\to\dsh-skydive-win" --server "http://100.x.y.z:8080" --token "<user_bearer_token>"
   ```

## Linux / CI 无界面自测 (`--stdio`)

在 Linux 或 CI 环境中无需 Windows WPF 即可验证完整协议链路：

```bash
lyonbruv-skydive --stdio --server http://127.0.0.1:8080 --token "<user_bearer_token>"
```

向标准输入发送 NDJSON 行（例如 `{"kind":"send","key":"k1","text":"你好"}`），标准输出实时返回 `ack`、`state`、`question`、`dismiss`、`guided`、`control` 帧。

## 在 Lyon 上的原生优势

- **原生步骤边界 `STEER`**：无需子进程 IPC 或强制重启代理即可在工具步骤边界实时插话。
- **Tailscale / 远程控制面**：Windows 笔记本仅运行轻量浮窗，大脑与云端沙箱可部署在任意远程 K8s / Linux 节点。
- **多端审批实时同步 (`GET /v1/inbox/events`)**：当你在手机、Web 或终端 TUI 批准/拒绝某项审批时，浮窗上的弹窗卡片会自动收到 `dismiss` 并关闭，避免重复操作。

## 平台与能力边界

- `HarnessPanel.exe` 依赖 **Windows 10/11 + WPF (.NET Framework)**，本地语音听写依赖 Windows 中文语音包或上游 SenseVoice 运行时。
- 如需让 Agent 直接操控本地 Windows 桌面窗口（鼠标点击/键盘输入/UI Automation），需在 Windows 主机侧配合具备 Windows CUA 工具能力的执行端；云端 Linux 沙箱仅提供文件、终端与无头浏览器工具。
- 只读窗口控件引导（`guide`）当前因 Harness 零密钥隔离原则暂未启用，待服务端提供无工具引导端点后开放。
