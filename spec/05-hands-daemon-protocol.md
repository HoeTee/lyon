# 05 · 铁契约 3：双执行面、`ws-daemon` 完整 Protobuf、沙箱包管理与无头浏览器

> 归属模块：`runtime/api/proto/handsv1/`、`runtime/cmd/ws-daemon/`、`runtime/internal/hands/`、`runtime/internal/plugins/exechost/tunnel/`、`runtime/internal/plugins/provisioner/`、`harness/internal/cli/local_daemon.go` · 依赖总纲：[00-overview.md](./00-overview.md) · 基线版本：v4.7 / v3.0（commit `dbc170e`）

---

## 1. “工作区 > 执行沙箱”与单 Session 双执行面模型（D12）

* **核心定义**：**工作区（Workspace）** 是逻辑上的持久化文件与资产空间，大于 **执行沙箱（Execution Sandbox）**。
* **默认云 / 显式本地双执行面**：1 个账号 / Session 可同时绑定 `LOCAL` 与 `CLOUD` 两个执行面——本机开发时通过 **`lyonbruv --local .`**（Windows 桌面可用 `lyonbruv-skydive`）自动配对并拉起本机 `ws-daemon --mode=local --root <dir>` 反向连入控制面，同时按需唤醒共享 **`CLOUD`** 云沙箱承担 Docker 构建、重编译、隔离测试或合盖长跑；`Lyon Bruv` Web SPA 与 `lyonbruv` TUI 通过同一套 `/v1` 协议透传目标执行面。
* **自由双通道同步（不写死）**：无论云端还是本地沙箱产出的文件均可归档或同步回工作区——原生支持 **S3 / OSS / COS 预签名直传中转**（完全绕过脑层）与 **Git 远端分支 `push / clone / pull`**。

| 维度 | 本地沙箱（`LOCAL`） | 云端沙箱（`CLOUD`） |
| :--- | :--- | :--- |
| **启动与宿主** | `lyonbruv --local <dir>` 拉起本机 `ws-daemon --mode=local --root <dir>`，反向连入 `:9090`（或 HTTP 降级隧道 `/v1/tunnel`） | `K8sPodProvisioner`（`radar-k3d` / 生产 K8s 主力）或 `IncusProvisioner` |
| **本地进程托管** | 按工作目录哈希隔离状态至 `${XDG_STATE_HOME:-$HOME/.local/state}/lyonbruv/daemon/dirs/<sha256(absDir)[:12]>/`（`supervisor.json` + `ws-daemon.log`） | K8s Pod 生命周期由控制面 `WorkspaceMgr` 与闲置休眠器统一调度 |
| **大脑与密钥** | **仍在云端 Brain + 控制面 `:8081`**（本机零 LLM / 搜索 / 远程 MCP 密钥） | 云端 Brain + 控制面 `:8081` |
| **目录牢笼** | Go 1.24 `os.Root(<root>)` 锁死项目目录 | Go 1.24 `os.Root("/workspace")` + 双 UID + `NetworkPolicy` |
| **MCP 沙箱封装** | 默认按需启用，显式配置 `--sandbox-cmd` 或 `LYON_SANDBOX_WRAPPER` 时生效 | 优先 `LYON_SANDBOX_WRAPPER`，否则自动探测 `bwrap`；设 `LYON_MCP_SANDBOX_REQUIRED=true` 且不可用时 Fail-Closed 拒绝 |
| **默认审批策略** | 根内读写 / `apply_patch` `Allow`；本机 `exec` 按白名单（只读/测试 `Allow`，修改外部/未知/高危 `Ask`） | 常规构建测试 `Allow`；高危外写 `Ask`；极端破坏 `Deny` |
| **多工兵并行** | `<root>/.lyon-worktrees/<id>`（非 Git 降只读 `BORROWED_RO`） | `/workspace/.worktrees/<id>`（借用占 0 容器配额） |
| **断连与备份** | 在途非幂等写进 `UNKNOWN` 等重连核账；空闲置 `OFFLINE`；代码留本机不全盘传对象存储 | 休眠前必刷对象存储增量快照；休眠态只读 `manifest.json` 零唤醒 |

---

## 2. 完整 `handsv1` Protobuf 契约（`runtime/api/proto/handsv1/tunnel.proto`）

云端与本地 `ws-daemon` 100% 共用同一份反向 gRPC 双向流协议（并由 `.agents/skills/lyon-v1-protocol/scripts/check_contract.sh` 强制校核 `tunnel.proto` 与 `handsv1.go` 字段一致）；发送队列硬性实现 **控制帧（`priority=0`：`Cancel` / `Ping` / `RetireApproval`）插队优先 + 4 MiB 背压限流**。

```protobuf
syntax = "proto3";
package agent.hands.v1;
option go_package = "github.com/king-ly01/lyon-core/api/proto/handsv1;handsv1";

service WorkspaceTunnel {
  // ws-daemon (CLOUD or LOCAL) connects outbound to Control Plane :9090
  rpc Connect(stream DaemonFrame) returns (stream HostFrame);
}

service TunnelRelay {
  // Cross-replica internal forwarding between Brain/CP and tunnel-owning Control Plane :9091
  rpc Forward(stream HostFrame) returns (stream DaemonFrame);
}

message HostFrame {
  uint64 req_id        = 1;
  string step_id       = 2; // 全局幂等键（ws-daemon 本地 24h 去重防重跑）
  uint32 priority      = 3; // 0=CONTROL (Cancel/Ping/RetireApproval 插队), 1=NORMAL
  string thread_id     = 4; // 按 (thread_id, step_id) 精准隔离强杀进程组与租约护栏
  int64  lease_epoch   = 5; // 单调 Fencing 代际号，过期帧直接返回 FENCED
  string worktree_id   = 6; // 非空时 os.Root 锁死在 .worktrees/<id>（或 .lyon-worktrees/<id>）
  bool   read_only     = 7; // TRUE 时硬拒一切写操作、exec 与可写 MCP
  string workspace_id  = 8; // 经 :9091 TunnelRelay 转发时的目标工作区 ID
  string approval_id   = 9; // 可选手侧防重放审批回执 ID
  oneof body {
    Ping              ping            = 10;
    FsRequest         fs              = 11; // 原语 1: fs.* (含原子 patch 与 DELETE)
    ExecRequest       exec            = 12; // 原语 2: exec / keptPty
    McpProxyReq       mcp_proxy       = 13; // 原语 3: 透传根目录 .mcp.json 或 managed_mcp.json 本地 MCP
    CancelRequest     cancel          = 14; // 原语 4: 精准强杀 PGID / JobObject 进程树
    QueryStepReq      query_step      = 15; // D5: 核查 UNKNOWN step_id 本地执行真相
    UploadGrant       upload_grant    = 16; // 下发 15m 限定前缀对象存储预签名 URL
    SnapshotReq       snapshot        = 17; // D11: 云工作区增量备份 / 恢复 (LOCAL 硬拒)
    TrustMcpReq       trust_mcp       = 18; // 下发人类审批通过的 .mcp.json SHA-256 信任摘要
    WorktreeReq       worktree        = 19; // D12: 1:N git worktree 管理 (串行 __git_meta__)
    RetireApprovalReq retire_approval = 21; // 吊销手侧已下发审批回执或常驻规则
    WorkspacePkgReq   workspace_pkg   = 22; // PR-3: 市场能力包原子安装 / 卸载 / 状态 / 列表
  }
  string action_sha    = 20;
}

message DaemonFrame {
  uint64 req_id = 1;
  oneof body {
    Hello               hello             = 10;
    Pong                pong              = 11;
    ResultFrame         result            = 12;
    ErrorFrame          error             = 13;
    OutputEvent         output            = 14;
    McpCatalogEvt       mcp_catalog       = 15;
    FsChangedEvt        fs_changed        = 16;
    RequestUploadGrant  upload_req        = 17;
    WithdrawPresenceEvt withdraw_presence = 18;
  }
}

message Ping { int64 unix_ms = 1; }
message Pong { int64 unix_ms = 1; }

message Hello {
  string workspace_id                 = 1;
  string mode                         = 2; // "CLOUD" | "LOCAL"
  string pair_token                   = 3; // 首连一次性配对令牌，成功后晋升为持久化隧道凭据
  string os_arch                      = 4; // "linux/amd64" | "darwin/arm64" | "windows/amd64" ...
  string root_hint                    = 5; // 仅展示用
  repeated string caps                = 6;
  string presence_token               = 7; // 防止旧连接误撤回新连接在线态
  repeated string last_acked_step_ids = 8; // 重连握手同步最近终态 step_id
}

message FsRequest {
  enum Op {
    OP_UNSPECIFIED = 0;
    READ   = 1;
    TREE   = 2;
    SEARCH = 3; // 合并 glob + grep
    WRITE  = 4;
    PATCH  = 5; // 原子结构化 / unified diff 补丁（校验删除前像）
    DELETE = 6; // 安全删除（配合 refuse_unread / expected_etag）
  }
  Op     op             = 1;
  string rel_path       = 2; // 严格相对路径，经 os.Root 校验防穿越
  bytes  content        = 3; // WRITE 全文或 PATCH diff
  string expected_etag  = 4; // 乐观锁 sha256，防人和 Agent 同时写花
  string query_pattern  = 5; // SEARCH 关键词/正则
  string glob_filter    = 6; // SEARCH / TREE 过滤
  int64  offset         = 7; // 分页读起始行/字节
  int32  limit          = 8; // 最大返回行数/条目数
  bool   respect_ignore = 9; // 默认 true，遵循 .gitignore
  bool   refuse_unread  = 10; // 对已有文件默认启用未读保护
}

message ExecRequest {
  enum Op {
    OP_UNSPECIFIED = 0;
    RUN        = 1; // 普通命令或升格 keptPty
    PTY_ATTACH = 2; // 断线重连按 output_offset 续看 holder 4 MiB 环
    PTY_WRITE  = 3; // 向交互终端写入 stdin
    PTY_RESIZE = 4; // 调整终端行列
  }
  Op                  op            = 1;
  repeated string     argv          = 2;
  string              cwd_rel       = 3;
  map<string, string> env_extra     = 4;
  bool                keep_pty      = 5;
  string              terminal_id   = 6;
  uint64              output_offset = 7;
  uint32              timeout_sec   = 8;
  uint32              cols          = 9;
  uint32              rows          = 10;
  bytes               stdin_data    = 11;
}

message McpProxyReq {
  string server_name = 1; // 对应根目录 .mcp.json 或 managed_mcp.json 声明的服务名
  string method      = 2; // "tools/list" | "tools/call" | 裸工具名(自动封装为 tools/call)
  bytes  params_json = 3;
  uint32 timeout_sec = 4;
}

message CancelRequest {
  string target_thread_id = 1; // 精准隔离：绝不误杀同工作区其他工兵
  string target_step_id   = 2; // 为空则取消该 thread_id 全部在途进程组
  string reason           = 3;
}

message QueryStepReq {
  string target_step_id = 1;
}

message UploadGrant {
  string artifact_id    = 1;
  string presigned_url  = 2; // 15m 限定单对象或 users/{uid}/ 前缀 URL
  string method         = 3; // "PUT" | "GET"
  string local_rel_path = 4;
  int64  max_bytes      = 5;
}

message RequestUploadGrant {
  string step_id     = 1;
  string filename    = 2;
  string mime_type   = 3;
  int64  size_bytes  = 4;
  string content_sha = 5;
}

message SnapshotReq {
  enum Op {
    OP_UNSPECIFIED = 0;
    BACKUP  = 1; // 跳过 node_modules/.worktrees 等增量打包直传对象存储
    RESTORE = 2; // 从对象存储快照恢复工作区热盘
  }
  Op     op                   = 1;
  string snapshot_id          = 2;
  string parent_snapshot_id   = 3;
  string manifest_upload_url  = 4;
  string archive_transfer_url = 5;
}

message TrustMcpReq {
  string config_sha256 = 1;
}

message WorktreeReq {
  enum Op {
    OP_UNSPECIFIED = 0;
    CREATE      = 1;
    DIFF        = 2;
    APPLY_PATCH = 3;
    REMOVE      = 4;
  }
  Op     op          = 1;
  string worktree_id = 2;
  string base_ref    = 3;
  bytes  patch_bytes = 4;
}

message ResultFrame {
  int32  exit_code     = 1;
  string status        = 2; // COMPLETED | RUNNING | FAILED | CANCELLED | NOT_FOUND
  string remote_handle = 3; // keptPty terminal_id
  uint64 output_offset = 4;
  string etag          = 5; // fs.read/write 最新 sha256
  string artifact_id   = 6; // 超过 64 KiB 时直传对象存储的产物 ID
  bytes  payload_json  = 7; // 小结果或头尾预览 JSON
  string cwd_state     = 8; // exists | missing
}

message ErrorFrame {
  string code    = 1; // ENOENT|EACCES|ETAG_CONFLICT|FENCED|TIMEOUT|ABORTED|NOT_FOUND|READ_ONLY|LOCAL_UNSUPPORTED|NOT_GIT_REPO
  string message = 2;
}

message OutputEvent {
  string step_id     = 1;
  string terminal_id = 2;
  string stream      = 3; // stdout | stderr | pty
  uint64 abs_offset  = 4;
  bytes  chunk       = 5;
  bool   eof         = 6;
}

message McpCatalogEvt {
  string config_sha256 = 1; // 供人类在 Needs You 审批 MCP_TRUST 防仓库投毒
  bytes  servers_json  = 2; // 合并根目录 .mcp.json + managed_mcp.json 解析与发现后的工具目录
  bool   needs_trust   = 3; // TRUE 表示当前仓库 .mcp.json 尚未审批
}

message FsChangedEvt {
  repeated string rel_paths = 1; // fsnotify 200ms 防抖合批后的变更路径
  int64           unix_ms   = 2;
}

message RetireApprovalReq {
  string approval_id = 1;
  string reason      = 2;
}

message WithdrawPresenceEvt {
  string workspace_id   = 1;
  string presence_token = 2;
  string reason         = 3;
}

message WorkspacePkgReq {
  enum Op {
    OP_UNSPECIFIED = 0;
    INSTALL   = 1;
    UNINSTALL = 2;
    STATUS    = 3;
    LIST      = 4;
  }
  Op                  op             = 1;
  string              package_id     = 2; // ^[a-z0-9][a-z0-9._-]{0,63}$，禁 ".."
  string              version        = 3;
  string              download_url   = 4; // 经 netguard SSRF 校验（可选走内联 archive）
  string              archive_format = 5; // tar.gz | zip
  string              checksum_sha   = 6; // 必验 SHA-256
  bytes               inline_archive = 7; // <=512 KiB 小包可内联下发（上限 256 MiB）
  string              manager        = 8; // "" | npm（执行 npm install --ignore-scripts）
  bytes               mcp_spec_json  = 9; // 写入隔离的 stateDir/managed_mcp.json
  map<string, string> env            = 10;
  bool                read_only      = 11;
}
```

---

## 3. `ws-daemon` 核心保障与 PR-3 / PR-4 安全性能加固

### 3.1 路径牢笼、Fencing、保活终端与 Git 锁
1. **Go 1.24 `os.Root` 牢笼防逃逸**：无 `worktree_id` 时以 `os.OpenRoot(rootDir)` 锁死工作区根目录；有 `worktree_id` 时锁死 `.worktrees/<id>`（或本地 `.lyon-worktrees/<id>`），从内核路径解析层面阻断 `../` 与软链接穿越；`read_only=true` 硬拒写操作、`exec` 与可写 MCP；单调 `lease_epoch` 校验拦截脑裂旧帧返回 `FENCED`。
2. **删除前像与未读保护**：`apply_patch` 保留 unified diff 删除 hunks 并校验归一化前像；对已有文件默认启用 `refuse_unread` / `expected_etag` 校验，冲突原子回滚零落盘。
3. **`keptPty` 断线保活 + 精准进程树强杀**：长命令由独立 `ws-daemon hold` 子进程（Unix `setsid` / Windows JobObject）托管，维护 **4 MiB 环形缓冲 + 绝对 `output_offset`**；断连仅 `detach`，重连后凭 PG `output_offset` 调 `PTY_ATTACH` 无缝续看。`CancelRequest` 按 `(thread_id, step_id)` 精准强杀对应 PGID。
4. **Git 元数据串行锁 & 24h 幂等索引**：`WorktreeReq` 与 Git 写操作通过 `FileMutationQueue` 虚拟锁键 `"__git_meta__"` 串行化，非 Git 目录返 `NOT_GIT_REPO` 触发脑层自动降级 `BORROWED_RO`；`StepIndex` 持久化最近 24h `step_id` 终态记录至 `<stateDir>/steps.json` 供 `QueryStepReq` 与 `Hello.last_acked_step_ids` 核账。

### 3.2 `WorkspacePkgReq`（`HostFrame=22`）原子回滚与 `netguard` SSRF 防护（`workspace_pkg.go`）
* **严格包边界校验**：`package_id` 必须匹配 `^[a-z0-9][a-z0-9._-]{0,63}$` 且不含 `..`；压缩包下载与解压硬限 **256 MiB / 5000 文件**，强校验 `checksum_sha`（SHA-256）；`extractTarGzSafe` / `extractZipSafe` 在 `os.OpenRoot(stageDir)` 内解压，硬拒绝对路径、`..`、symlink/hardlink 与 setuid/setgid 权限位；`manager=npm` 强制带 `--ignore-scripts`（3m 超时）防止安装期脚本执行。
* **双目录 `<pkg>.prev` + `managed_mcp.json` 原子回滚**：
  1. 先解压并写入 `.lyon-pkg-meta.json` 至 `<stateDir>/pkgs/.stage-<pkg>-<rand>`；
  2. 快照读取原 `<stateDir>/managed_mcp.json`，并将已存在的 `<stateDir>/pkgs/<pkg>` 重命名为 **`<pkg>.prev`**；
  3. 原子 `os.Rename(stageDir, dstDir)` 切入新包目录后，更新 `managed_mcp.json` 并执行 **`mcp.ReloadManagedChecked()`** 校验配置；
  4. **回滚不变量**：若 `upsertManagedMCPForPackage`、`removeManagedMCPForPackage` 或 `ReloadManagedChecked()` 任一步骤失败，`rollbackInstall()` 立即恢复原 `managed_mcp.json`（或删除新建文件）、清理损坏的新目录并将 **`<pkg>.prev`** 重命名回 `<pkg>`，随后调用 `mcp.ReloadManaged()` 恢复旧版本 MCP 会话，绝不留半成品状态。
* **包下载 `netguard` SSRF 防护 + `LYON_ARTIFACT_TRUSTED_HOSTS`**：
  * 默认所有 `download_url` 走 `netguard.ValidateURL` + `netguard.CheckHostAllowed` 与 `netguard.NewSSRFProtectedClient`（在 DNS 解析、拨号 `Control` 钩子、最多 5 次重定向三处同步拦截私网 / 回环 / 链路本地 IP）。
  * 面向集群内 MinIO / 内网制品库，仅支持通过环境变量 **`LYON_ARTIFACT_TRUSTED_HOSTS`**（逗号分隔 `host:port` 或 `host`，如 `minio.lyon-core.svc:9000`）显式放行指定内网目标。
  * **不可绕过的 Metadata 死线**：即使命中 `LYON_ARTIFACT_TRUSTED_HOSTS`，`checkNotMetadataIP` 与 `isMetadataHostName` 仍永久硬拒 `169.254.0.0/16`、`fe80::/10`、`fd00:ec2::254/128`（AWS IPv6 IMDS）、`100.100.100.200/32`（阿里云 IMDS）及 `metadata.google.internal` / `metadata` / `instance-data`。

### 3.3 本地 MCP 会话池、16 KiB `stderrRingBuffer`、并发发现与 `bwrap` 沙箱（`mcpwatch.go`）
* **双源隔离发现**：`McpManager` 同时监听工作区根目录 `.mcp.json`（强制忽略 `.worktrees/` 与 `.lyon-worktrees/`，200ms 防抖，首次需人类 `TrustMcpReq` 批准并持久化至 `<stateDir>/trusted_mcp.json`）与 `<stateDir>/managed_mcp.json`（仅由经人类批准的 `WorkspacePkgReq` 写入，与仓库配置互不覆盖）；上报目录时剥离敏感 `Env`。
* **16 KiB `stderrRingBuffer`**：每个长驻 `mcpStdioSession` 绑定固定容量 **16 KiB（`mcpStderrRingBytes = 16 * 1024`）** 并发安全环形缓冲采集子进程 `stderr`，读出时自动经 `redact.Text` 脱敏，在握手超时或子进程意外退出时将真实错误尾部直接附带回传给上层排查。
* **有界并行 `DiscoverTools`（信号量 = 4）**：调用 `DiscoverTools(ctx)` 时按排序后的服务器列表以 **`mcpDiscoverConcurrency = 4`** 信号量并发探测各服务器 `tools/list`（单服务器 30s 超时、分页上限 20 页），单点服务异常记录到对应条目 `error` 字段而不阻断其余健康服务发现。
* **`bwrap` MCP 沙箱封装（`LYON_SANDBOX_WRAPPER` / `LYON_MCP_SANDBOX_REQUIRED`）**：
  * `CLOUD` 模式启动 stdio MCP 子进程时，`resolveMCPSandboxCmd` 按优先级解析：`DaemonConfig.SandboxCmd` → 环境变量 **`LYON_SANDBOX_WRAPPER`** → 启动期一次性探针 `bwrap`（验证 `bwrap --ro-bind / / --dev /dev --proc /proc --unshare-net --die-with-parent -- /bin/true` 可运行）；
  * 当 `CLOUD` 模式下设置 **`LYON_MCP_SANDBOX_REQUIRED=true`** 且无任何可用沙箱包装器时，直接 Fail-Closed 返回 `EACCES` 拒绝裸奔拉起；
  * `LOCAL` 模式仅在显式配置 `SandboxCmd` 或 `LYON_SANDBOX_WRAPPER` 时启用包装器。

### 3.4 本地 per-dir Supervisor 状态管理（`harness/internal/cli/local_daemon.go`）
* `lyonbruv` CLI 为每个本地工作目录维护完全隔离的后台守护进程状态目录，避免多项目切换互相覆盖或误杀：
  * **Unix / macOS**：`${XDG_STATE_HOME:-$HOME/.local/state}/lyonbruv/daemon/dirs/<sha256(absDir)[:12]>/`（含原子写入的 `supervisor.json` 与 `ws-daemon.log`）；
  * **Windows**：`%LOCALAPPDATA%\lyonbruv\daemon\dirs\<sha256(absDir)[:12]>\`；
  * 支持环境变量 `LYONBRUV_DAEMON_DIR` / `LYON_DAEMON_DIR` 覆盖，**严禁**写入旧路径 `~/.lyon/daemon` 或 `~/.local/state/lyon/`；支持多目录状态枚举（`ListAllSupervisorStates`）与全量停止（`StopAllLocalDaemons`）。

### 3.5 `:9091 TunnelRelay` 跨副本转发与死连接淘汰（`runtime/internal/plugins/exechost/tunnel/hub.go`）
* **双向鉴权与路由**：`WorkspaceTunnel`（`:9090`）首连校验一次性 `pair_token` 后立即晋升为持久化 `rt:ws:auth:{wid}` 并消费旧配对码，多副本下调用 `RevokeWorkspaceAuth` 即刻全局生效；内部转发口 **`TunnelRelay`（`:9091`）** 强制 Fail-Closed gRPC 拦截器校验元数据 `x-lyon-internal-token`（`INTERNAL_AI_TOKEN`）。同时保留 HTTP 隧道降级端点（`/v1/tunnel`、`/poll`、`/reply`）以兼容仅支持 HTTP 的 Ingress。
* **死连接与空闲连接主动淘汰（Dead-Peer Eviction）**：
  * `Hub` 在 `peers` 映射中缓存到对端 Control Plane Pod `:9091` 的 `grpc.ClientConn`（开启 15s/5s Keepalive）。
  * `relayToPeer` 在建流、发送或接收遇到 `io.EOF`、`codes.Unavailable` 或 `codes.DeadlineExceeded`（`isDeadPeerErr`）时，立即调用 `evictPeerConn` 从池中移除并关闭该失效连接，防止向已销毁 Pod IP 持续失败重试。
  * `getPeerConn` 复用前先检查连接状态非 `Shutdown` / `TransientFailure`；后台清理协程（`ensurePeerCleanupLoop`，默认间隔 **60s**）周期扫描并关闭处于 `TransientFailure` / `Shutdown` 或空闲超过 **`10m`（`defaultPeerIdleTTL`）** 的对端连接。

---

## 4. 云 / 地浏览器（`agent-browser` 优先 + 可选标准 MCP）

* **定位分工**：普通静态网页 / 文档 / API 走控制面 `:8081` 的 **`web_fetch`**（不唤醒云容器，内建 Readability 提取与 SSRF 防护）；需要 JS 动态渲染、前端点击自测、页面截图验收时，优先在云工作区 / 本机通过内置插件 **`plugins/browser`**（`agent-browser` CLI）操作并截屏，截图经 `UploadGrant` 上传为 Artifact 送 AI Gateway 视觉模型查看；同时保留标准 MCP 挂口（可按需启用 Playwright MCP）。
* **4 条必守资源与安全护栏**：
  1. **严禁开机常驻**：Chromium 单实例消耗 300–500 MiB，必须**按需懒启动、闲置 2–3 分钟自动释放内存**；
  2. **挂载 `/dev/shm` 内存卷**：`K8sPodProvisioner` 模板强制挂载 `emptyDir(medium: Memory)`（Helm `WORKSPACE_SHM_SIZE` 默认 **`512Mi`**，最低不低于 256 MiB），避免默认 64 MiB 导致 Tab Crash；
  3. **网络与容器防崩**：出口受 `NetworkPolicy` 严禁访问内网与 `169.254.169.254`；保留只读 `/sys/devices/system/cpu/online`；
  4. **大产物直传对象存储**：页面截图与录屏直接经 `UploadGrant` 直传 S3 / OSS / COS / MinIO，脑层仅收 `artifact_id`（绝不写 Base64 进事件日志）。
