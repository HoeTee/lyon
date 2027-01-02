# ADR-0014: LyonBot 原生桌面端、浮动头像、Point and Chat 与 CI 验证闭环

- **状态**：Accepted
- **日期**：2027-01-02

## 背景与取舍

桌面挂件常驻，主窗与浏览器需要同步更新。保留 Tauri v2：Rust 调用 Windows 原生接口，WebView2 复用系统浏览器，避免 Electron 随包分发 Chromium 和 Node.js。目标是同等负载下内存约为 Electron 的 1/5、NSIS 安装包小于 10 MB，需在 Windows 实机验收。主窗直接加载远程 Web SPA，零分叉。原生 IPC 按窗口、精确 HTTPS 来源（协议、主机、端口）和命令设白名单；跳转到其他来源即失去权限。桌面端只采集输入，会话与任务仍由 Brain 裁决。

## 决策

1. **浮动桌面头像**。442×176 逻辑像素透明窗口随指针动态缩放、倾斜和转动眼睛。右键菜单分三段：Point and Chat 与语音入口、Bot 单选、设置与打开主窗或隐藏挂件。挂件独立绑定 Bot，两种入口均指向该 Bot，不改主窗会话。思考时头像 Morph 为三点动画，挂断时 VoicePill 平滑回到 PAC 入口；主窗 Voice 使用笑眼。
2. **三合一选区**。Win32 透明 Overlay 实时描边，不冻结桌面；用 `WDA_EXCLUDEFROMCAPTURE` 排除覆盖层。Per-Monitor DPI V2 下统一用物理像素 `PhysicalRect` 命中、绘制和裁剪。先用 Windows UIA/MSAA 定位控件；静态图片等无语义区域在本机分析光标附近像素边界，吸附视觉块；用户随时可自由拖框覆盖候选。排除覆盖层失败或选区失效时停止采集，不退回全屏截图。
3. **结构化 PointContext**。只允许选区类型、控件角色、限长脱敏摘要和选区附件引用。沿用 [ADR-0013](./0013-wave14-voice-bridge-pg-preferences-vision-and-shipwright-qa.md) 的归属、大小、格式与轮次预算。拒绝全屏选区；不得传输或记录全屏画面、URL、本地路径、原始 HWND、PID 或屏幕坐标。预览及候选像素仅留在本机内存，敏感内容无法遮蔽时拒绝提交。
4. **主动语音视觉轮次**。用户在语音中确认局部选区时，按绑定 Bot、线程与当前通话校验后主动提交一次视觉轮次。悬停不发送；切换 Bot、取消或挂断即丢弃待发输入，防止迟到回调串话。

## 验证与发布护栏

仅检查目录结构无法发现失效的测试。`qa` 门禁及涉及形式化模型、Web 或 runtime 的全区门禁运行每个 `check_*.mjs`，正常模型须通过，支持注入的模型须检出反例。Web 或 QA 变更在 CI 构建 SPA 并运行 Chromium Playwright。`.shipwright/` 下两套验证独立可选，删除后不影响产品构建。仅桌面变更触发 Windows `cargo check` 与 `cargo test`。发布始终提供 NSIS `.exe`，配置签名私钥时另发签名和 `latest.json`。
