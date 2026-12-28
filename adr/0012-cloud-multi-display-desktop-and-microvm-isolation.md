# ADR-0012: 云端多屏桌面、独占接管与外网多租户隔离

- **状态**：Accepted
- **日期**：2026-12-28

## 背景

同一用户希望多个 Bot 复用浏览器登录态，又能在其中一屏手动完成验证。共用一块屏会争抢焦点；为每个 Bot 常驻一个图形 Pod 则会增加空闲成本。桌面传输还须遵守 [ADR-0005](./0005-lease-fencing-and-cold-start-workspaces.md) 的冷启动与执行围栏约束，慢速观看者不能拖住工具调用或心跳。

## 决策

1. **按用户共享 Pod，按 Bot 懒启动屏幕。** `ws-daemon` 用 Xvfb 和 openbox 为每个活跃 `bot_id` 分配独立 `DISPLAY`。有头 Chromium 在工作区 PVC 的 `/workspace/.lyon-chrome-profile/<slot>` 下分别保存配置，避免多个进程争用同一目录锁。`open_url` 导航前，Playwright 通过管道在活跃浏览器间同步 Cookie 变更，复用同一用户的登录态。屏幕只隔开窗口与输入焦点，不构成租户安全边界。
2. **观看流独立背压。** 有人观看时才运行 `x11vnc`，仅绑定 `127.0.0.1:5900+slot`，最后一人离开即停止。每个观看者使用由 Hands 向外发起的 [handsv1 `DesktopStream`](../runtime/api/proto/handsv1/tunnel.proto) 双向 gRPC 流，独享有界收发队列和 HTTP/2 流控。工具与心跳继续走 `Connect`，工作区 `NetworkPolicy` 保持 Ingress=0。
3. **服务端裁决输入权。** 网关校验人类身份、云工作区归属和 WebSocket Origin。`Watching` 时按完整 RFB 消息丢弃 `KeyEvent(4)`、`PointerEvent(5)`、`ClientCutText(6)`；隧道转发前再次校验租约。只有该屏持有 `Take control` 租约的在线会话可输入。租期 15 秒，可心跳续租；主动交还或连接关闭立即释放，失联未续租则到期释放。
4. **人工接管与 Bot 操作互斥。** 隧道将授予控制权与该 Bot 的桌面动作串行化。接管期间暂停派发键鼠和浏览器导航等动作，释放后恢复。Bot 可用 `request_takeover` 挂起当前步骤并发出 Needs-You `DESKTOP_TAKEOVER` 请求。卡片本身不授予输入权，屏幕租约也不替代任务的 `Lease + LeaseEpoch`。
5. **只读预览不唤醒。** 打开实时桌面可显式唤醒；缩略图只读取在线工作区已有的屏幕。没有可用画面时返回 `204 No Content`，不为预览创建 Pod 或启动 X11。
6. **分层隔离外网租户。** `WORKSPACE_RUNTIME_CLASS` 选择工作区 Pod 的 Kubernetes RuntimeClass。空值沿用集群默认值。外网部署路线为 Kata Containers + Firecracker MicroVM（`kata-fc`）或 gVisor 用户态内核（`runsc`），须由集群预装并验证。Pod 内的 DSec 对 Shell 子进程使用环境白名单，限制访问内部控制套接字，并通过 Linux Landlock 隔离 `/proc`、守护进程状态和日志目录。每条命令的标准输出与错误输出合计最多采集 256 KiB。
7. **保留原始请求身份。** [迁移 0011_turn_request_id.sql](../runtime/migrations/0011_turn_request_id.sql) 增加 `turns.request_id`，按用户、线程和轮次从 `control_inbox` 的 `SUBMIT` 记录回填。历史、快照和 Plane-2 SSE 的用户与助手消息透传该轮原始提交标识。无法追溯时省略，不能用 [ADR-0011](./0011-public-progress-message-identity-and-speech-updates.md) 的 `message_id` 补造。

## 否决方案与护栏

不对外开放 VNC 端口，不将视频帧塞入 `Connect`，也不依赖客户端只读开关。接管冲突由服务端返回 `409`；其他观看者仍可看屏。运行时选项只声明调度要求，不能据此认定集群已经具备微虚拟机隔离。接口与能力标记见 [DESIGN §9](../DESIGN.md#9-wave-8云端多屏桌面与多租户隔离) 和 [OpenAPI v1](../contracts/v1/openapi.yaml)。
