# 05 · 铁契约 3：双执行面、`ws-daemon` 完整 Protobuf 与无头浏览器

> 归属模块：`api/proto/handsv1/`、`cmd/ws-daemon/`、`internal/plugins/exechost/tunnel/`、`internal/plugins/provisioner/` · 依赖总纲：[00-overview.md](./00-overview.md)

---

## 1. “工作区 > 执行沙箱”与单 Session 双执行面模型（D12）

* **核心定义**：**工作区（Workspace）** 是逻辑上的持久化文件与资产空间，大于 **执行沙箱（Execution Sandbox）**。
* **默认 Local + 按需 Cloud**：1 个 Session 可同时绑定 `LOCAL` 与 `CLOUD` 两个执行面——默认在 **`LOCAL`** 低延迟工作（由 `lyonex --local .` 拉起本机 `ws-daemon --mode=local --root .` 反向连入），需要 Docker、重编译、隔离测试或合盖长跑时按需拉起 **`CLOUD`** 云沙箱。
* **自由双通道同步（不写死）**：无论云端还是本地沙箱产出的文件均可归档或同步回工作区——同时原生支持 **OSS 预签名直传中转**（完全绕过脑层）与 **Git 远端分支 `push / clone / pull`**。

| 维度 | 默认本地沙箱（`LOCAL`） | 按需云端沙箱（`CLOUD`） |
| :--- | :--- | :--- |
| **启动与宿主** | 本机跑 `ws-daemon --mode=local --root <dir>`，反向连云端 `:9090` | `K8sPodProvisioner`（`radar-k3d` 主力）或 `IncusProvisioner` |
| **大脑与密钥** | **仍在云端 Brain + 控制面 `:8081`**（本机零 LLM/搜索 Key） | 云端 Brain + 控制面 `:8081` |
| **目录牢笼** | Go 1.24 `os.Root(<root>)` 锁死项目目录 | Go 1.24 `os.Root("/workspace")` + 容器/双 UID + `NetworkPolicy` |
| **默认审批策略** | 根内读写/`apply_patch` `Allow`；本机 `exec` 按白名单（只读/测试可 `Allow`，修改外部/未知/高危 `Ask`） | 常规构建测试 `Allow`；高危外写 `Ask`；极端破坏 `Deny` |
| **多工兵并行** | `<root>/.lyon-worktrees/<id>`（非 Git 降只读 `BORROWED_RO`） | `/workspace/.worktrees/<id>`（借用占 0 容器配额） |
| **断连与备份** | 在途非幂等写进 `UNKNOWN` 等重连核账；空闲置 `OFFLINE`；代码留本机不全盘传 OSS | 休眠前必刷 OSS 增量快照；休眠态只读 OSS `manifest.json` 零唤醒 |

---

## 2. 完整 `handsv1` Protobuf 契约（`api/proto/handsv1/tunnel.proto`）

云端与本地 `ws-daemon` 100% 共用同一份反向 gRPC 双向流协议；发送队列硬性实现 **控制帧（`priority=0`：`Cancel`/`Ping`）插队优先 + 4 MiB 背压限流**。

```protobuf
syntax = "proto3";
package agent.hands.v1;
option go_package = "github.com/king-ly01/lyonex/api/proto/handsv1;handsv1";

service WorkspaceTunnel {
  rpc Connect(stream DaemonFrame) returns (stream HostFrame);
}

message HostFrame {
  uint64 req_id      = 1;
  string step_id     = 2; // 全局幂等键，Daemon 本地 24h 去重防重跑
  uint32 priority    = 3; // 0=CONTROL(Cancel/Ping 插队), 1=NORMAL
  string thread_id   = 4; // 按 (thread_id, step_id) 精准隔离与强杀进程组
  string worktree_id = 6; // 非空时 Go os.Root 锁死在该 worktree 子目录
  bool   read_only   = 7; // TRUE 时硬拒一切写操作与 exec
  oneof body {
    Ping          ping         = 10;
    FsRequest     fs           = 11; // 原语 1: fs.* (含原子 patch)
    ExecRequest   exec         = 12; // 原语 2: exec / keptPty
    McpProxyReq   mcp_proxy    = 13; // 原语 3: 透传根目录 .mcp.json 管理的本地 MCP
    CancelRequest cancel       = 14; // 原语 4: 精准强杀 PGID / JobObject 进程树
    QueryStepReq  query_step   = 15; // D5: 核查 UNKNOWN step_id 本地执行真相
    UploadGrant   upload_grant = 16; // 下发 15m 限定前缀 OSS 预签名 URL
    SnapshotReq   snapshot     = 17; // D11: 云工作区 OSS 增量备份 / 恢复 (LOCAL 硬拒)
    WorktreeReq   worktree     = 19; // D12: 1:N git worktree 管理 (串行 __git_meta__)
  }
}

message DaemonFrame {
  uint64 req_id = 1;
  oneof body {
    Hello         hello       = 10;
    Pong          pong        = 11;
    ResultFrame   result      = 12;
    ErrorFrame    error       = 13;
    OutputEvent   output      = 14;
    McpCatalogEvt mcp_catalog = 15;
    FsChangedEvt  fs_changed  = 16;
  }
}

message Ping { int64 unix_ms = 1; }
message Pong { int64 unix_ms = 1; }

message Hello {
  string workspace_id  = 1;
  string mode          = 2; // "CLOUD" | "LOCAL"
  string pair_token    = 3; // 短期令牌，控制面核验后以控制面记录的 user_id 为准
  string os_arch       = 4; // "linux/amd64" | "darwin/arm64" | "windows/amd64"
  string root_hint     = 5; // 仅展示用
  repeated string caps = 6; // e.g. "kept_pty", "git_worktree", "chromium_lazy", "oss_snapshot"
}

message FsRequest {
  enum Op {
    OP_UNSPECIFIED = 0;
    READ   = 1;
    TREE   = 2;
    SEARCH = 3; // 合并 glob + grep
    WRITE  = 4;
    PATCH  = 5; // 复用 lyonex internal/tools/patch.go 原子补丁
  }
  Op     op             = 1;
  string rel_path       = 2; // 严格相对路径，经 os.Root 校验防穿越
  bytes  content        = 3; // WRITE 全文或 PATCH unified/structured diff
  string expected_etag  = 4; // 乐观锁 sha256，防人和 Agent 同时写花
  string query_pattern  = 5; // SEARCH 关键词/正则
  string glob_filter    = 6; // SEARCH / TREE 过滤
  int64  offset         = 7; // 分页读起始行/字节
  int32  limit          = 8; // 最大返回行数/条目数
  bool   respect_ignore = 9; // 默认 true，遵循 .gitignore
}

message ExecRequest {
  enum Op {
    OP_UNSPECIFIED = 0;
    RUN        = 1; // 普通命令（短命令或自动升格 keptPty）
    PTY_ATTACH = 2; // 断线重连按 output_offset 续看 holder 4 MiB 环
    PTY_WRITE  = 3; // 向交互终端写入 stdin
    PTY_RESIZE = 4; // 调整终端行列
  }
  Op                  op              = 1;
  repeated string     argv            = 2; // 或 ["sh","-lc", cmd]
  string              cwd_rel         = 3;
  map<string, string> env_extra       = 4;
  bool                keep_pty        = 5; // true => 交 ws-daemon hold 独立进程保活
  string              terminal_id     = 6; // PTY_ATTACH / WRITE / RESIZE 目标句柄
  uint64              output_offset   = 7; // PTY_ATTACH 续看起始绝对字节偏移
  uint32              timeout_sec     = 8;
  uint32              cols            = 9;
  uint32              rows            = 10;
}

message McpProxyReq {
  string server_name = 1; // 对应根目录 .mcp.json 声明的服务名
  string method      = 2; // "tools/list" | "tools/call"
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
  string local_rel_path = 4; // 用于上传工作区文件或拉取用户上传文件入热盘
  int64  max_bytes      = 5;
}

message SnapshotReq {
  enum Op {
    OP_UNSPECIFIED = 0;
    BACKUP  = 1; // 跳过 node_modules/.worktrees 等增量打包直传 OSS
    RESTORE = 2; // 从 OSS 快照恢复工作区热盘
  }
  Op     op                   = 1;
  string snapshot_id          = 2;
  string parent_snapshot_id   = 3;
  string manifest_upload_url  = 4;
  string archive_transfer_url = 5;
}

message WorktreeReq {
  enum Op {
    OP_UNSPECIFIED = 0;
    CREATE      = 1;
    DIFF        = 2; // 产出 patch 文本或直传 OSS diff_artifact_id
    APPLY_PATCH = 3; // 合并审阅通过的工兵 patch 到主工作区
    REMOVE      = 4;
  }
  Op     op          = 1;
  string worktree_id = 2;
  string base_ref    = 3; // 默认 HEAD
  bytes  patch_bytes = 4; // APPLY_PATCH 输入
}

message ResultFrame {
  int32  exit_code     = 1;
  string status        = 2; // "COMPLETED" | "RUNNING" | "FAILED" | "CANCELLED" | "NOT_FOUND"
  string remote_handle = 3; // keptPty terminal_id
  uint64 output_offset = 4;
  string etag          = 5; // fs.read/write 最新 sha256
  string artifact_id   = 6; // 超过 64 KiB 时直传 OSS 的产物 ID
  bytes  payload_json  = 7; // 小结果或头尾预览 JSON
}

message ErrorFrame {
  string code    = 1; // ENOENT|EACCES|ETAG_CONFLICT|TIMEOUT|ABORTED|NOT_FOUND|READ_ONLY|LOCAL_UNSUPPORTED|NOT_GIT_REPO
  string message = 2;
}

message OutputEvent {
  string step_id       = 1;
  string terminal_id   = 2;
  string stream        = 3; // "stdout" | "stderr" | "pty"
  uint64 abs_offset    = 4; // 绝对字节偏移，供断线续看与去重
  bytes  chunk         = 5;
  bool   eof           = 6;
}

message McpCatalogEvt {
  string config_sha256 = 1; // 供人类在 Needs You 审批 MCP_TRUST 防仓库投毒
  bytes  servers_json  = 2; // 根目录 .mcp.json 解析出的本地服务与工具 Schema
}

message FsChangedEvt {
  repeated string rel_paths = 1; // fsnotify 200ms 防抖合批后的变更路径
  int64           unix_ms   = 2;
}
```

---

## 3. `ws-daemon` 内部六大核心保障

1. **Go 1.24 `os.Root` 牢笼防逃逸**：无 `worktree_id` 时以 `os.OpenRoot(rootDir)` 锁死工作区根目录；有 `worktree_id` 时锁死 `.worktrees/<id>`（或本地 `.lyon-worktrees/<id>`），从内核路径解析层面阻断 `../` 与软链接穿越，物理隔绝主目录与兄弟 worktree；`read_only=true` 硬拒写与 `exec`。
2. **`keptPty` 断线保活 + 精准进程树强杀**：长命令由独立 `ws-daemon hold` 子进程（Unix `setsid` / Windows JobObject）托管，维护 **4 MiB 环形缓冲 + 绝对 `offset`**；隧道断连仅 `detach`，重连后新 Brain 凭 PG `output_offset` 调 `PTY_ATTACH` 无缝续看。`CancelRequest` 严格按 `(thread_id, step_id)` 强杀对应 PGID，绝不误伤同容器其他工兵。
3. **`.mcp.json` 自动发现与防投毒**：`fsnotify` 仅监听工作区根目录 `.mcp.json`，**强制忽略 `.worktrees/` 内任何 `.mcp.json`**；变更上报 `McpCatalogEvt(config_sha256)`，首次引入新配置必须经人类在 "Needs You" 收件箱 `MCP_TRUST` 批准后才允许 `openProcess`（独立 PGID 防 `npx` 僵尸进程）拉起。
4. **Git 元数据串行锁**：`WorktreeReq` 与 Git 写操作在 `FileMutationQueue` 中通过虚拟锁键 `"__git_meta__"` 串行化，根除 `.git/index.lock` 并发撞锁；目标目录无 `.git` 时返回 `NOT_GIT_REPO` 触发脑层自动降级为 `BORROWED_RO`。
5. **`step_id` 24h 本地幂等索引（配合 D5）**：持久化最近 24h `step_id → {status, remote_handle, exit_code, output_offset, artifact_id}` 供 `QueryStepReq` 核查 `UNKNOWN` 真相。
6. **休眠保护与多副本 `TunnelRelay`**：存在任何 `ACTIVE` `workspace_mounts` 时控制面禁止父云容器休眠；Control Plane 多副本间通过 Headless Service `:9091 TunnelRelay` 按 Redis `rt:ws:tunnel:{wid}` 透明转发 gRPC 帧。
7. **v4.3 安全与协议补强**：
   * **协议字段对齐**：`tunnel.proto` 与 `handsv1.go` 严格同步 `HostFrame.action_sha=20`、`FsRequest.Op.DELETE=6`、`FsRequest.refuse_unread=10`、`ExecRequest.stdin_data=11`。
   * **删除前像与未读保护**：`apply_patch` 保留 unified diff 删除 hunks 并校验完整归一化前像；对已有文件默认启用 `RefuseUnread`/ETag 校验，冲突原子回滚零落盘。
   * **受控 MCP 脱敏与标准 `tools/call`**：配置上报剥离 `Env` 密钥；执行统一走标准 `tools/list` + `tools/call`；`read_only=true` 挂载硬拒可写 MCP；崩溃遗留临时目录借鉴 `session_reap_linux` 仅清理受控自有临时目录。

---

## 4. 云/地浏览器（`agent-browser` 优先 + 可选标准 MCP）

* **定位分工**：普通静态网页/文档/API 走控制面 `:8081` 的 **`web_fetch`**（100ms，不唤醒云容器）；需要 JS 动态渲染、前端点击自测、页面截图验收时，优先在云工作区/本机直接通过 **`agent-browser` CLI** 操作并截屏，截图经 `brain.view_image` / `UploadGrant` 上传为 Artifact 送 AI Gateway 视觉模型查看；同时保留标准 MCP 挂口（未来可按需即插即用 Playwright MCP / `visual-mcp` 长驻会话 Actor）。
* **4 条必守资源与安全护栏**：
  1. **严禁开机常驻**：Chromium 单实例消耗 300–500 MiB，必须**按需懒启动、闲置 2–3 分钟自动释放内存**（适配 `radar-k3d` 10 GiB 余量）；
  2. **挂载 `/dev/shm`（256 MiB 内存卷）**：`K8sPodProvisioner` 模板强制挂载，避免默认 64 MiB 导致 Tab Crash；
  3. **网络与容器防崩**：出口受 `NetworkPolicy` 严禁访问内网与 `169.254.169.254`；保留只读 `/sys/devices/system/cpu/online`；
  4. **大产物直传 OSS**：页面截图与录屏直接经 `UploadGrant` 直传 OSS，脑层仅收 `artifact_id`（绝不写 Base64 进事件日志）。
