# 06 · 铁契约 4：24 工具前缀、`sdk/pluginv1`、`pluginbus`、`:8081` MCP 池与无状态 Codemode

> 归属模块：`sdk/pluginv1/`、`runtime/internal/core/tools_catalog.go`、`runtime/internal/pluginbus/`、`runtime/internal/plugins/mcpclient/`、`runtime/internal/market/`、`runtime/internal/gateway/internal_ai.go`、`runtime/internal/seams/`、`runtime/internal/middleware/`、`runtime/internal/codemode/` · 依赖总纲：[00-overview.md](./00-overview.md) · 基线版本：v4.7 / v3.0（commit `dbc170e`）

---

## 1. 24 固定内置工具（不可变前缀）+ 动态延迟发现（D13 / PR-3）

> **System Prompt 两区放置铁律**（保证 L3 Prompt KV Cache 字节级稳定）：
> 1. **不可变前缀区（`FixedBuiltinToolNames` 索引 `0..23`）**：索引 **`0..22`（23 个工具）顺序与 Schema 保持严格不变**，在尾部索引 **`23`** 追加唯一统一插件入口 **`plugin_invoke`**，既零破坏现有 L3 KV Cache 命中率，又无需将海量外部插件 Schema 塞入 Prompt 前缀；
> 2. **动态延迟发现区**：工作区 `.mcp.json`、`managed_mcp.json`、远程 MCP 与动态注册插件统一由 `pluginbus.Registry` 与 Redis 热索引托管，按需经 `tools_search` → `tools_describe` → `plugin_invoke`（或 `codemode_exec` 编排）发现并调用。

| 索引范围 | 分组 | 工具名（按 `tools_catalog.go` 规范序） | 执行层归属 | 关键规则 |
| :---: | :--- | :--- | :--- | :--- |
| `0..7` | **工作区与产物 (8)** | `fs_read`、`fs_tree`、`fs_search`、`fs_write`、`apply_patch`、`exec`、`exec_pty`、`artifact_read` | 手层 `ws-daemon` + ArtifactStore | 支持 `workspace: AUTO\|LOCAL\|CLOUD`；`exec_pty` 轮询/写/缩放/杀后台 `keptPty`；`artifact_read` 分页或按关键词检索溢出产物与跨 Bot 报告 |
| `8..9` | **控制面搜索与抓取 (2)** | `web_search`、`web_fetch` | **控制面 `:8081`（绝不进工作区）** | 多源并行聚合搜索（支持 `time_range`/`topic`）；`web_fetch` 强制 `netguard` SSRF 防护 + Readability Markdown 与元数据提取 |
| `10..12` | **发现与编排 (3)** | `tools_search`、`tools_describe`、`codemode_exec` | Brain + `--role=codemode-worker` | 延迟发现动态 MCP / 插件并支持纯确定性 JS + PG Journal 重放编排 |
| `13..17` | **交互、多 Bot 与 Swarm (5)** | `ask_question`、`swarm_spawn`、`swarm_wait`、`swarm_cancel`、`bot_dispatch` | Brain（PG 同事务提交，免疫 `UNKNOWN`） | `ask_question` 限 Primary Bot；`bot_dispatch` 支持 `spawn/send/progress/list/create`（**严禁模型删 Bot**）；`swarm_*` 管短命工兵与 1:N Worktree |
| `18..22` | **账号级历史、记忆与技能 (5)** | `bot_read_history`、`memory_save`、`memory_recall`、`skill_load`、`skill_propose` | Brain 服务端鉴权（PG RLS） | 持久化 `USER`（跨 Bot 全局）与 `BOT` 私有记忆；`skill_propose` 落 `DRAFT` 交 Needs You 审批 |
| **`23`** | **统一插件总线尾入口 (1)** | **`plugin_invoke`** | Brain → `pluginbus.Invoker` | 按 `target`（`<plugin>.<tool>` 或 `mcp.<server>.<tool>`）经预编译双向 Schema 校验与 Hook 管线分发至 `:8081` 或 `ws-daemon` |
| — | **坚决淘汰** | ❌ 本地 `todo`、本地文件 `memory`、`undo`/`redo`、本地 `sandbox`、本地 `hooks` | 不进客户端 Harness | 进度归 `bots.progress_json`，记忆/技能/定时任务/Webhook 与外部 Hook 均由服务端托管 |

* **幂等性边界（`IsIdempotentTool`）**：`fs_read`、`fs_tree`、`fs_search`、`artifact_read`、`web_search`、`web_fetch`、`tools_search`、`tools_describe`、`ask_question`、`swarm_wait`、`bot_read_history`、`memory_recall`、`skill_load` 为无不可逆外部副作用工具；其余写操作与 `plugin_invoke`（非只读提示时）均受 `EffectSandwich` 与 `UNKNOWN` 核账护栏保护。

---

## 2. 零外部依赖契约模块：`sdk/pluginv1`（`github.com/king-ly01/lyon-sdk`）

* **零外部依赖红线**：`sdk/go.mod` 仅声明 `module github.com/king-ly01/lyon-sdk` 与 `go 1.24`，**零 `require` 指令**，由 `.agents/skills/lyon-v1-protocol/scripts/check_contract.sh` 步骤 2 强门禁校验（`runtime/`、`harness/` 与外部 Go 插件均可安全引用而零依赖传染）。
* **泛型强类型工具适配器（`sdk/pluginv1/handler.go`）**：
  ```go
  type RawToolHandler func(ctx context.Context, args json.RawMessage) (json.RawMessage, error)

  // 编译期强类型封装：插件作者在热路径上完全不接触 map[string]any
  func Handle[Req, Resp any](fn func(ctx context.Context, req Req) (Resp, error)) RawToolHandler
  ```
* **核心数据契约**：
  * **`ToolContract`**：声明 `Name`、`Description`、`InputSchema`（`json.RawMessage`）、`OutputSchema`（`json.RawMessage`，配合迁移 `0009_plugin_output_schema.sql`）、`ReadOnlyHint`、`DestructiveHint`、`TimeoutMS`，供宿主预编译校验与策略判定。
  * **动态注册与保活**：`RegisterReq`（`PluginID`、`TenantScope: GLOBAL|USER`、`OwnerUserID`、`Transport: STREAMABLE_HTTP|HTTP_SSE|STDIO`、`Placement: CLOUD_GATEWAY|CLOUD_WORKSPACE|LOCAL_DAEMON`、`EndpointURL`、`Headers`、`Tools []ToolContract`、`Hooks []HookSpec`、`TTLSeconds`）与 `HeartbeatReq`（`PluginID`、`Version`、`TTLSeconds`、`Status: HEALTHY|DEGRADED`）。
  * **统一调用与扩展信封**：`InvokeReq` / `InvokeResp`、`PluginManifest`、`MarketIndex` / `MarketPreset`、`SkillFrontmatter`、`MCPServerSpec`、`PackageSyncStatus`、`HookSpec` / `HookRequest` / `HookResponse`。

---

## 3. 统一插件总线：`runtime/internal/pluginbus/`（单一真相源 + 双向 Schema 校验）

`pluginbus` 将持久化市场能力与动态注册插件收敛为单一编译热路径，彻底消除多套注册表与散落分发逻辑：

1. **单一真相源 `Registry`（`registry.go`）**：
   * **持久化数据面**：通过 `SyncUserFromRepo` 从 PG17 RLS 表（`mcp_servers` + `mcp_tool_cache` 含 `output_schema_json` + `user_packages`）加载用户与全局能力。
   * **动态注册与心跳面**：通过 `Register` / `Heartbeat` / `Unregister` 托管进程外动态插件，写入 Redis 存活键 **`rt:plugin:hb:{plugin_id}`**（默认 `30s` TTL）并向 **`rt:plugin:ver`** 广播快照版本号。
   * **无锁读路径 `atomic.Pointer[RegistrySnapshot]`**：每次注册、心跳淘汰或库同步均构造全新不可变 `RegistrySnapshot`（按 `ToolsByTarget`、`HooksByEvent`、`Packages`、`DynamicIDs` 索引）并原子替换指针；Control Plane 启动后台 `StartSyncLoop(ctx, 3s)` 周期调用 `EvictExpired` 并检测跨副本 `rt:plugin:ver` 变更自动重刷。
   * **严格租户隔离**：`Snapshot.Lookup(userID, pluginID, toolName)` 优先命中调用者自有 `USER` 能力，其次回退 `GLOBAL`；若目标仅归属其他租户则返回 `otherTenant=true`，`Invoker` 直接拒返回 `FORBIDDEN`。
2. **预编译 `jsonschema/v6` 双向校验（`schema.go`）**：
   * 在注册 / 同步阶段即调用 `github.com/santhosh-tekuri/jsonschema/v6` 将 `InputSchema` 与非空 `OutputSchema` 预编译为并发安全的 `*CompiledSchema`（空对象 `{}` 视为无约束、零开销）。
   * 调用期零编译开销：入参违规在**网络分发前**拦截并返回 `INVALID_ARGS`；出参违规返回 `PLUGIN_OUTPUT_INVALID`。
3. **单一线协议调用器 `Invoker.Invoke()`（`invoker.go`）**：
   1. 无锁 `RegistrySnapshot.Lookup`（缺失时按需触发一次 `SyncUserFromRepo` 懒加载）+ 租户隔离 + 动态心跳过期即时兜底检查；
   2. 预编译 `InputValidator.Validate` 拦截非法参数；
   3. 执行注册的进程外 **`pre_tool` `HookSpec`**（默认经 `netguard.NewSSRFProtectedClient` 发 Webhook，默认 3s / 上限 10s 超时、响应上限 256 KiB；支持 `allow`/`deny`/`modify` 与 `FailOpen` 控制；`modify` 后强制重新校验 `InputSchema`）；
   4. **单一 MCP / Hook 线协议分发**：根据 `CompiledTool.Placement` 统一路由至 `:8081` 远程 MCP 连接池或 `ws-daemon` gRPC `McpProxy` 隧道（叠加 `Contract.TimeoutMS` 有界超时）；
   5. 若声明了 `OutputSchema` 且非错误响应，执行预编译 `OutputValidator.Validate` 强校验；
   6. 执行 **`post_tool` `HookSpec`**（若 `modify` 同样复检 `OutputSchema`），经 `redact` 涂黑输出并写入 `AuditSink`（`kind="plugin.invoke"`）。

---

## 4. 控制面 `:8081` 网关、租户隔离 `mcpclient.Pool` 与 `market` 安全门禁

### 4.1 `:8081` 内网唯一密钥层（`runtime/internal/gateway/internal_ai.go`）
* **全端点 Fail-Closed 鉴权**：`/internal/*` 全部受 `internalTokenMiddleware` 保护，必须校验 `X-Internal-Token` 与 `INTERNAL_AI_TOKEN` 恒定时间相等（未配置直接返 `401`）：
  * `GET /internal/v1/models`、`POST /internal/v1/chat/stream`（NDJSON 流式推理 + 审计 `llm.chat`）
  * `POST /internal/v1/web/search`、`POST /internal/v1/web/fetch`（防 SSRF 抓取 + Readability 抽取）
  * `POST /internal/v1/mcp/call`（远程 MCP 工具代理）
  * `POST /internal/v1/registry/register`、`POST /internal/v1/registry/heartbeat`（动态插件注册与 TTL 续租）
* **禁止明文 `resolveMCPSecret`**：远程 MCP 鉴权仅允许两类合法引用——`v1:`（经 `LYON_CREDENTIAL_KEY` 派生的 `secretbox` 密文）或 `env:LYON_MCP_SECRET_*` 白名单环境变量；**硬拒任何明文 `secret_ref` 与非 `LYON_MCP_SECRET_*` 环境变量**（杜绝借配置读取 `LLM_API_KEY`、`INTERNAL_AI_TOKEN`、`JWT_SECRET`、`PG_ADMIN_DSN`）。
* **全量 `AuditSink` 覆盖**：除 `llm.chat` 与 `plugin.invoke` 外，`:8081` 将每一次 **`web.search`**、**`web.fetch`** 与 **`mcp.call`** 的成功与失败（含脱敏后 query/url/endpoint/output、状态码、延迟 `latency_ms` 与结构化 `error_code`）全量异步写入 `AuditSink`。

### 4.2 租户隔离远程 MCP 会话池（`runtime/internal/plugins/mcpclient/pool.go`）
* **三元组强隔离键**：`SessionPoolKey{UserID, ServerID, ConfigFingerprint}`，其中 `ConfigFingerprint` 对 `endpoint`、`transport`、`bearer`、排序后的 `headers` 及 `allowPrivateHosts` 计算 SHA-256，**物理杜绝跨租户或跨凭据复用会话**。
* **高并发与弹性回收**：
  * 同键并发初始化走 **singleflight** 防连接风暴；
  * 默认空闲 TTL **15 分钟（`DefaultPoolIdleTTL`）** 后台定时回收，池上限 **256 会话（`DefaultPoolMaxSessions`）** 满载时优先淘汰超时项再按空闲 LRU 驱逐；
  * `CallTool` / `ListTools` 复用连接遇传输 EOF 或 404 会话过期自动驱逐并无感重连一次；配置变更或卸载时调用 `EvictServer(userID, serverID)` 立即清理。

### 4.3 能力市场解析与远程 MCP 预提交探针（`runtime/internal/market/`）
* **标准 `yaml.v3` 解析（`index.go`）**：`LoadIndex`（读取 `plugins/index.yaml`）、`LoadPluginManifest`（读取 `plugin.yaml`/`plugin.json`，完整保留嵌套 `mcp_servers` 与 `hooks`）与 `ParseSkillMarkdown`（解析 `SKILL.md` Frontmatter）统一采用 `gopkg.in/yaml.v3`。
* **`installRemoteMCP` 10s 预提交 `ListTools()` 探针（`installer.go`）**：
  1. 强制经 `netguard.ValidatePublicURL` 拦截私网 / Metadata SSRF（仅在 `ALLOW_PRIVATE_MCP_ENDPOINTS=true` 时允许内网测试地址）；
  2. `AuthToken` 与敏感请求头必须经 `secretbox` 加密存储（`SecretBox == nil` 时硬拒明文落盘）；
  3. **写 PG 前先执行 10 秒超时（`remoteMCPProbeTimeout = 10s`）真实 `ListTools()` 探针**——探测失败或服务端返回 **0 个工具** 直接中止安装，不污染 `mcp_servers` / `user_packages`；
  4. 探针通过后原子写入 `mcp_servers`、`mcp_tool_cache`（含 `annotations` 与 `output_schema_json`）与 `user_packages`，并调用 `Registry.BumpVersion` 触发跨副本快照刷新。

---

## 5. 核心 Go `seams` 接口与 2 条洋葱中间件链

### 5.1 核心 Go `seams` 接口（`runtime/internal/seams/`）

```go
package seams

import (
	"context"
	"time"
)

// 1. 入口适配接缝 (REST + 双平面 SSE / lyonbruv TUI / Lyon Bruv Web SPA / 未来 IM)
type ChannelAdapter interface {
	Name() string
	PublishSessionEvent(ctx context.Context, sessionID string, evt SessionFeedEvent) error
	PublishThreadDelta(ctx context.Context, threadID string, delta DeltaEvent) error
}

// 2. 鉴权、个人归属与防 LLM 自越权接缝 (Bearer + HttpOnly Cookie + HUMAN_ORIGIN)
type AuthAndRBAC interface {
	Authenticate(ctx context.Context, bearer string) (Principal, error)
	RequireHumanOrigin(p Principal) error
	AuthorizeResource(ctx context.Context, p Principal, kind, resourceID string) error
}

// 3. 策略审批与统一 Needs You 收件箱接缝 (单 SQL 策略判定 + Keyset 分页收件箱)
type PolicyAndApproval interface {
	Evaluate(ctx context.Context, req PolicyEvalReq) (PolicyDecision, error) // ALLOW | ASK | DENY | FAIL_CLOSED_WORKER
	OpenInboxItem(ctx context.Context, item InboxItemSpec) (itemID string, err error)
	ResolveInboxItem(ctx context.Context, p Principal, itemID string, resolution []byte) error
}

// 4. 工作区与双执行面编排接缝 (K8sPod / Incus / LocalDaemonRegistry)
type WorkspaceProvisioner interface {
	Kind() string // "k8s-pod" | "incus" | "local-daemon"
	EnsureRunning(ctx context.Context, ws WorkspaceSpec) (WorkspaceEndpoint, error)
	Hibernate(ctx context.Context, workspaceID string) error
	Destroy(ctx context.Context, workspaceID string) error
}

// 5. 模型提供方接缝 (Brain 仅调用控制面 :8081 内网 AI Gateway，Brain 进程零 LLM Key)
type ModelProvider interface {
	ListModels(ctx context.Context, userID string) ([]ModelInfo, error)
	StreamChat(ctx context.Context, req ModelReq, onChunk func(ModelChunk) error) (*ModelResp, error)
}

// 6. 远端执行宿主接缝 (经 :9091 TunnelRelay 透明路由到目标 Control Plane 的反向 gRPC 流)
type ExecHost interface {
	Call(ctx context.Context, workspaceID string, frame HostFrame) (*DaemonResult, error)
	QueryStep(ctx context.Context, workspaceID, threadID string, leaseEpoch int64, stepID string) (*StepProbeResult, error)
	Cancel(ctx context.Context, workspaceID, threadID, stepID string) error
}

// 7. PostgreSQL 权威状态存储接缝 (PG17 双角色 FORCE RLS: app_user / brain_worker + PackageStore)
type StateStore interface {
	WithUserTx(ctx context.Context, userID string, fn func(Tx) error) error
	WithWorkerTx(ctx context.Context, fn func(Tx) error) error
	AcquireLease(ctx context.Context, nodeID string, limit int) ([]LeasedThread, error)
	VerifyAndExtendLease(ctx context.Context, tx Tx, threadID, owner string, epoch int64) error // RowsAffected==0 => ErrFenced
}

// 8. Redis 广播与热态缓存接缝 (含 WakePubSub 门铃、rt:plugin:hb/ver 与 15m Delta 流)
type CacheAndSignal interface {
	SetRoute(ctx context.Context, key, val string, ttl time.Duration) error
	GetRoute(ctx context.Context, key string) (string, error)
	PublishBrainCtrl(ctx context.Context, nodeID string, env CtrlEnvelope) error
	SubscribeBrainCtrl(ctx context.Context, nodeID string, fn func(CtrlEnvelope)) error
	AppendDeltaStream(ctx context.Context, threadID string, payload []byte) (streamID string, err error)
	CheckAndConsumeQuota(ctx context.Context, scopeKey string, costMicros int64, limit int64) error
}

// 9. S3 / OSS / COS / MinIO 产物与限定前缀预签名接缝
type ArtifactStore interface {
	PresignPut(ctx context.Context, userID, key string, maxBytes int64, ttl time.Duration) (string, error)
	PresignGet(ctx context.Context, userID, key string, ttl time.Duration) (string, error)
	DeletePrefix(ctx context.Context, userID, prefix string) error
}

// 10. 脱敏审计写入接缝 (覆盖 llm.chat / web.search / web.fetch / mcp.call / plugin.invoke)
type AuditSink interface {
	WriteRedacted(ctx context.Context, rec AuditRecord) error
}

// 11. 控制面侧 Web 搜索与防 SSRF 抓取接缝 (API Key 与出口锁在控制面 :8081)
type WebSearchProvider interface {
	SearchWithOptions(ctx context.Context, req WebSearchReq) ([]WebSearchHit, error)
	FetchPage(ctx context.Context, rawURL string, maxBytes int64) (*WebFetchResult, error)
}
```

### 5.2 2 条洋葱中间件链（`runtime/internal/middleware/`）

```go
type ModelHandler    func(ctx context.Context, req *ModelReq) (*ModelResp, error)
type ModelMiddleware func(next ModelHandler) ModelHandler

type ToolHandler    func(ctx context.Context, req *ToolReq) (*ToolResp, error)
type ToolMiddleware func(next ToolHandler) ToolHandler
```

* **模型链**：`OtelMiddleware` → `RateLimitAndSpendCap(user_id + bot_id)` → `CircuitBreaker(按 provider/model 分键三态 CLOSED/OPEN/HALF-OPEN)` → `PrefixCacheGuard(锁死 24 固定工具不变前缀)` → `ModelProvider(:8081 AI Gateway)`。
* **工具链（Codemode 子步、`plugin_invoke`、远程 MCP、`.mcp.json`、`web_search/fetch` 100% 穿透）**：
  `PolicyAndHitl(后台工兵 Fail-Closed)` → `JsonSchemaValidate` → `EffectSandwich(2ms 短事务写 PENDING/COMPLETED)` → `FileMutationQueue(规范路径单文件锁 + "__git_meta__")` → `ExecHost / pluginbus.Invoker / WebSearch` → `SecretRedaction(正则+熵值涂黑 [REDACTED])` → `SpillPolicy(>64KiB 直传对象存储返预览 + artifact_id)` → `OtelMiddleware`。

---

## 6. 无状态 Codemode：`--role=codemode-worker` 子进程与 JSON-RPC 帧协议（D9 / D15）

### 6.1 进程隔离与资源硬限
* 底层引擎为纯 Go **`goja`**；Brain 每次执行 `codemode_exec` 时通过 `exec.CommandContext(ctx, selfBin, "--role=codemode-worker")` 按需拉起短命子进程，跑完即退出。
* **硬护栏**：
  * 沙箱内移除 `Date`、`Math.random`、`setTimeout`、任何文件/网络 API；
  * 子进程启动注入 `GOMEMLIMIT=16MiB` + Unix `RLIMIT_AS`；单 Brain Pod 通过信号量硬限并发 **`<= 4` 个 worker**（适配 `radar-k3d` 10 GiB 内存余量）；
  * Brain 维护 **纯 JS 计算 CPU 计时器（上限 `5s`）**：等待 `tool_call` 返回期间暂停计时，纯 JS 执行超 5s 或外层 `ctx.Done()` 立即 `SIGKILL` 子进程，绝不拖垮同机其他 Thread。

### 6.2 `stdin / stdout` 轻量 JSON-RPC 行协议（NDJSON，零额外端口）

```jsonc
// 1. Brain -> Worker (stdin): 下发确定性脚本与元信息
{"type":"run","parent_step_id":"st_cm_01","script":"let n=0; for(let i=0;i<3;i++){ const r=tools.call('fs_read',{path:'a.txt'}); n+=r.len; } return {total:n};"}

// 2. Worker -> Brain (stdout): 脚本内每次同步调用 tools.call(name, args)
{"type":"tool_call","call_seq":1,"tool_name":"fs_read","args":{"path":"a.txt"}}

// 3. Brain 处理流程（核心无状态重放）:
//    a) 计算确定性子 step_id = sha256(parent_step_id + ":" + call_seq) 与 args_digest
//    b) 查 PG tool_steps(parent_step_id, call_seq):
//       - 若已 COMPLETED 且 args_digest 一致 => 0.1ms 直接返回保存的 result_summary (零重复执行!)
//       - 若不存在/未完成 => 穿透完整工具洋葱链执行（含审批/Sandwich/SpillPolicy <=64KiB/UNKNOWN）
//       - 若命中审批/swarm_wait 挂起 => Brain 返回 ErrParked 并安全关闭 Worker，Turn 转 WAITING
//    c) Brain -> Worker (stdin): 回传子调用结果
{"type":"tool_result","call_seq":1,"ok":true,"data":{"len":42,"truncated":false}}

// 4. Worker -> Brain (stdout): 脚本正常结束返回最终聚合结果
{"type":"done","result":{"total":126}}
// 或脚本异常 / 越界
{"type":"error","code":"JS_EXCEPTION | OOM | CPU_TIMEOUT","message":"..."}
```

* **跨 Pod 杀机 100% 复原**：Brain Pod #1 在 `call_seq=3` 时被强杀 → Brain Pod #2 抢占 Lease 后读出父 `tool_steps.script_source`，拉起全新空 `codemode-worker` 从第 1 行重跑 → `call_seq=1, 2` 直接命中 PG Journal 毫秒喂回旧结果，自动复原全部 JS 局部变量（如 `n=84, i=2`），在 `call_seq=3` 处无缝衔接 Effect Sandwich / `UNKNOWN` 核账继续跑完。
