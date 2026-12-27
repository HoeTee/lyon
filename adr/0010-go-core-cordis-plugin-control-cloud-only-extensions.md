# ADR-0010: Go 主控核心 + TS Cordis 专职插件热插拔控制 + 双层容器隔离 + 云端独占扩展与本机纯工作区边界

- **状态**：Accepted（修订并明确 [ADR-0001](./0001-ts-cordis-core-with-go-plugins.md) 的职责划分）
- **日期**：2026-12-27

## 背景
经过 Wave 1–5 实机演进与全链路架构评审（`/grill-me`），出现三个必须明确拍板的架构分叉：
1. 线上运行的 Go `runtime/` 已稳定承载认证、PG16、SSE、Brain、云电脑、语音、DSH Bundles、跨 Bot 协作（整套 ~50 MB 内存、316+ 测试全绿），若按原 Phase 4 将全部业务重写迁移到 TS 将消耗数周且引入高回归风险；同时又需要保留 TS Cordis 的运行时依赖图、树形 Fiber 级联清理与零停服热插拔控制优势；
2. 旧市场安装逻辑（`market/installer.go` 的 `fanoutInstall`）会把云端安装的 Skill/插件包推送到在线的本机 `ws-daemon` 解压，导致“云端工具 vs 本机工作区”边界混淆；
3. 语音通话需从“等整条回复写完再合成”的串行 12–15 秒模式，升级为支持**~1 秒流式逐句并发播报 + 开口打断**及**原生 Realtime WebSocket（兼容阿里百炼 Qwen-Omni-Realtime / 智谱 / 阶跃 / OpenAI）**双模。

## 决策
1. **Go 核心 + TS Cordis 专职插件控制面**：
   - **Go `runtime/`** 定为唯一主控与核心业务引擎（不再向 TS 重写认证、存储、SSE、Brain、语音、云电脑与跨 Bot 引擎）；
   - **TS Cordis（`platform/`）** 专职作为**云端插件热插拔控制模块（Plugin Control Plane）**，负责插件加载、`provides`/`requires` 依赖图、零停服 `v1→v2` 热升级、崩溃隔离与 `Fiber` 级联回收。
2. **全面开放插件生态 + 双层云端隔离**：
   - 统一插件线协议为 `lyon-plugin/v1`（6 方法 NDJSON JSON-RPC 2.0，兼容 `lyon-go-plugin/v1`）；
   - **官方受信任 Go 插件**运行于 Cordis 托管的受控子进程；
   - **用户上传的任意语言（Go/Python/Rust/Node）JSON-RPC 插件**必须由 Cordis 拉起在**独立无特权沙箱容器**（零 DB 凭证、零主控 API Key、CPU/内存/出网限额）中，经同一协议热插拔并按 DSH Bundle 挂载至指定 Bot。
3. **100% 云端独占扩展 + 本机纯净工作区机械臂**：
   - 所有通过界面或市场安装的 **MCP、Skills、Cordis 插件** 100% 仅存储在远端（PG + MinIO）且**仅在云端执行**（云端网关直连或云端沙箱/云电脑）；
   - `market/installer.go` 的 `fanoutInstall` **严格过滤仅投递 `CLOUD` 工作区**，绝不向用户本机 `LOCAL` `ws-daemon` 推送解压市场包；市场 MCP 不再默认落入 `LOCAL_DAEMON`；
   - **本机绝不是第二个 Agent**，仅在用户显式配对授权后作为极薄“机械臂”（`os.Root` 授权目录读写、Git、受审批命令、麦克风及可选 Freefall 桌面桥接）。
4. **双模实时语音与静态资源提速（Wave 6）**：
   - 网关 `spaHandler()` 开启 Gzip 静态压缩，前端按语种懒加载 `i18n`；
   - 级联语音通话升级为 **LLM 流式首句即播（并发 TTS 队列）+ 通话口语短 Prompt + ~480ms VAD + 硬件回声消除开口打断（Barge-in）**；
   - 新增服务端 WebSocket 桥接 `/v1/audio/realtime`（凭据仅存服务端），支持 OpenAI Realtime 兼容上游（阿里百炼 `Qwen-Omni-Realtime`、智谱 `GLM-Realtime`、阶跃、OpenAI Realtime）。

## 护栏
- 单元测试强制验证：安装市场包时在线 `LOCAL` 工作区收到 `0` 次 `WorkspacePkgReq`，仅 `CLOUD` 工作区同步；市场 MCP `ResolveMCPPlacement` 绝不将市场远程/云端包落到本机；
- `/v1/audio/realtime` 强制通过服务端加密 Vault 读取密钥，绝不向前端下发明文上游 Key；
- `spaHandler()` 单测强制验证 `Accept-Encoding: gzip` 返回 `Content-Encoding: gzip` 与 `Vary: Accept-Encoding`。
