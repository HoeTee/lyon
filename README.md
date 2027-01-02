<h1 align="center">Lyon / Lyon Bruv</h1>
<p align="center">多 Bot 工作台。用文字、语音或屏幕选区与 Bot 对话。</p>

## 工作台

| 要做什么 | 入口 | 行为 |
| :--- | :--- | :--- |
| 整理 Bot | 侧栏右键菜单 | 新建分组、移动或置顶 Bot。PostgreSQL 按账户保存布局，并强制执行[行级安全策略（RLS）](./runtime/migrations/0013_account_preferences.sql)。 |
| 围绕文件追问 | [Library](./clients/lyon-bruv/web/src/components/drawer/Library.tsx) → 文件预览 | 在归档中查看生成的文件和选区截图。在 [Message about](./clients/lyon-bruv/web/src/views/FullscreenFileViewer.tsx) 中提问时，系统会自动附上当前文件。 |
| 调整正在执行的任务 | [实时语音](./clients/lyon-bruv/web/src/utils/realtimeVoice.ts) | 可以改需求、问进度，或只调整播报方式。例如说「只说第一条，一句话」，无需重新搜索。 |
| 请 Bot 解释屏幕内容 | Windows → Point and Chat | 通话中确认选区后，Bot 主动发起一次视觉回复。无需再开口提问。 |

侧栏写入用 `expected_sidebar_revision` 做乐观并发控制（CAS）。如果另一台设备先保存了布局，服务端返回 `409 STALE_REVISION`。客户端拉取最新布局，合并修改后重试。见 [ADR-0013](./adr/0013-wave14-voice-bridge-pg-preferences-vision-and-shipwright-qa.md)。

### 实时语音与任务控制

浏览器加载 [AudioWorklet](./clients/lyon-bruv/web/public/voice-pcm.js)（`/voice-pcm.js?v=2`），通过 `/v1/audio/realtime` 发送音频。`server_vad` 在服务端检测说话起止。[PCM 播放器](./clients/lyon-bruv/web/src/utils/audioOutput.ts) 首次播放前预留 80 ms 缓冲。

语音桥只使用 4 个工具：`run_bot_task` 派发任务，`steer_bot_task` 调整任务，`check_task_status` 查询进度，`save_voice_rule` 保存规则。模型的 [27 个内置基础工具](./platform/packages/core/src/tool-registry.ts) 与用户输入的 `/` 指令分开管理。

### Windows 桌面端 LyonBot

LyonBot 用 Tauri v2 和 Rust 调用 Windows 接口。主窗通过 WebView2 加载工作台。按 `Alt+Space` 打开 Spotlight。

- **浮动头像**：眼睛跟随鼠标，思考时头像变形成三个动态圆点。主窗语音界面显示笑眼。右键菜单分三段：选区与语音、选择 Bot、设置与窗口操作。挂件独立绑定 Bot，切换时不改变主窗会话。
- **实时三合一选区**：透明覆盖层实时描边，不冻结桌面。Windows UIA/MSAA 定位控件；静态图片由[本地视觉块检测器](./clients/lyon-bruv/desktop/src-tauri/src/capture/visual_regions.rs)识别边界。也可以直接拖框裁剪。
- **提交范围**：用 `WDA_EXCLUDEFROMCAPTURE` 排除覆盖层。仅提交确认的局部图像和限长、脱敏的 [PointContext](./sdk/pointcontext/pointcontext.go)。悬停不发送。取消或挂断会丢弃待发选区。见 [ADR-0014](./adr/0014-desktop-tauri-point-and-chat-and-ci-qa-loop.md)。

## 架构与目录

**Harness** 接收输入并显示结果。客户端通过 [OpenAPI `/v1`](./contracts/v1/openapi.yaml) 与 **Brain** 通信。两路 SSE 分别传递用户级动态和线程事件。**Hands** 在云端或获授权的本机工作区执行文件、Git、Shell 和沙箱操作。

Brain 的 Go `lyon-core` 负责网关、会话、任务、审批与审计。TypeScript 平台用 `@deepseek-ai/cordis` 管理插件生命周期。每个 Go 插件有独立的 `go.mod`，作为独立进程运行。见 [系统设计](./DESIGN.md)、[控制面分工](./adr/0010-go-core-cordis-plugin-control-cloud-only-extensions.md)和[决策索引](./adr/README.md)。

```text
.
├── harness/cmd/              # 2 个 Go 入口
│   ├── lyonbruv/             # CLI / TUI
│   └── lyonbruv-skydive/     # Windows 桥接
├── clients/lyon-bruv/
│   ├── web/                  # React + Vite SPA
│   ├── desktop/src-tauri/    # Windows 桌面端
│   └── mobile/app/           # Android APK
├── runtime/
│   ├── cmd/lyon-core/        # Go 控制面
│   ├── internal/gateway/     # HTTP 网关
│   ├── cmd/ws-daemon/        # Go 执行面
│   └── migrations/           # 14 个 SQL 迁移
├── platform/packages/core/   # TypeScript + Cordis
├── plugins/freefall/         # 1 个独立 Go 插件
├── contracts/v1/openapi.yaml
├── sdk/                      # 1 个 Go 模块，4 个包
│   ├── pluginv1/             # 插件协议
│   ├── wirev1/               # 传输类型
│   ├── redact/               # 脱敏
│   └── pointcontext/         # 选区元数据校验
├── adr/                      # 14 条架构决策
└── .shipwright/              # 可选验证
    ├── formal/               # 有界模型检查
    └── e2e/                  # Chromium 浏览器测试
```

## 快速开始

### Windows x86-64

从 [GitHub Releases](https://github.com/HoeTee/lyon/releases) 下载 `LyonBot-windows-x86_64.exe`。在下载目录打开 PowerShell，运行 NSIS 安装程序：

```powershell
.\LyonBot-windows-x86_64.exe
```

[发布流程](./.github/workflows/release.yml)在 `v*` 标签构建成功后发布 Windows 安装包、Android APK 和命令行程序。

### CLI（Go 1.24.2 或更高版本）

以下各节从仓库根目录开始。登录需要可访问的 Lyon 服务。使用自建服务时，将 `LYONBRUV_RUNTIME_URL` 设为服务地址。

```bash
cd harness
GOWORK=off go build -trimpath -o lyonbruv ./cmd/lyonbruv
./lyonbruv help
./lyonbruv login
./lyonbruv
```

### Web（Node.js 24）

```bash
cd clients/lyon-bruv/web
npm install
npm run dev
```

打开 `http://localhost:5173`。[Vite](./clients/lyon-bruv/web/vite.config.ts) 默认将 `/v1` 和 `/healthz` 转发到 `http://127.0.0.1:8080`。可用 `VITE_API_TARGET` 指定其他后端。停止开发服务器后，在同一目录运行：

```bash
npm run typecheck
npm test
npm run build
```

### 文档门禁与可选 QA

文档变更使用本地已有的 `hoetee/feat/grok-bot-runtime` 引用作为比较基线：

```bash
bash scripts/verify-guardrails.sh --zone docs --base hoetee/feat/grok-bot-runtime
```

先构建 Web，再运行以下检查。浏览器测试默认使用本地模拟服务，无需登录。

```bash
node .shipwright/formal/check_voice_brain.mjs
cd .shipwright/e2e
npm ci
npx playwright install --with-deps chromium
npx playwright test --reporter=list
```

## 验证证据

本地实测使用提交 `95160e7` 的源码。Windows 行列出 CI 配置。

| 范围 | 检查方式 | 结果或执行条件 |
| :--- | :--- | :--- |
| [Voice ↔ Brain 有界模型](./.shipwright/formal/check_voice_brain.mjs) | 枚举两轮对话，检查 5 条不变量 | **10,076 个可达状态，0 次违反**。注入过期播报和策略错误后，分别检出 Inv3、Inv4 反例。 |
| Go 竞态检测 | `go test -race` | 6/6 个包通过：SDK 的 4 个包、runtime 的网关和 PostgreSQL 存储包。 |
| Go 模糊测试 | [选区校验](./sdk/pointcontext/pointcontext_test.go)、[JSON 脱敏](./sdk/redact/redact_fuzz_test.go)、[工具结果中的空字节](./runtime/internal/plugins/store/pg/store_test.go) | 4/4 个目标通过，每个目标使用 `-fuzztime=2s -parallel=2`。 |
| [Chromium E2E](./.shipwright/e2e/lyon-smoke.spec.ts) | [本地服务](./.shipwright/e2e/mock.mjs)加载 Vite 编译的 `dist`，模拟 API 与 WebSocket | 6/6 通过，页面异常和控制台错误均为 0。覆盖工作台启动、侧栏分组和麦克风音频帧等。 |
| [Windows MSVC CI](./.github/workflows/guardrails.yml) | `windows-latest` 先构建 Web，再运行 `cargo check` 和 `cargo test` | 桌面端文件变更时触发。 |

## 常见问题

- **为什么能打开开发页面，却无法登录？** Vite 只提供前端。检查 `VITE_API_TARGET` 指向的 Lyon 服务是否可用。
- **切换挂件的 Bot 会切换主窗吗？** 不会。挂件的语音和选区入口使用挂件绑定的 Bot。
- **构建需要 `.shipwright/` 吗？** 不需要。删除该目录不影响产品构建或 CI。门禁按目录是否存在启用相应的可选检查。

**许可证**：仓库根目录没有 `LICENSE` 文件。[LyonBot 桌面端 Rust 包](./clients/lyon-bruv/desktop/src-tauri/Cargo.toml)声明使用 MIT 许可证。
