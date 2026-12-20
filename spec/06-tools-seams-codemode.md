# 06 · 铁契约 4：工具面收敛、11 大 Go 接缝、洋葱链与无状态 Codemode

> 归属模块：`internal/seams/`、`internal/middleware/`、`internal/codemode/`、`internal/plugins/websearch/` · 依赖总纲：[00-overview.md](./00-overview.md)

---

## 1. 16 核心内置工具（平铺前缀）+ 动态延迟发现（D13）

> **System Prompt 两区放置铁律**（基于 OpenMausBot 真实 Prompt Cache Eval 结论）：
> 1. **不可变前缀区（100% 吃满 L3 KV Cache）**：下表 **16 个核心内置工具完整平铺放入**，每轮字节级不变，省 70%+ 输入费且基础工具零额外查找轮次；
> 2. **动态延迟发现区**：工作区 `.mcp.json` 自建 MCP 与大量企业远程 MCP 不塞进固定前缀，统一缓存于 Redis `rt:tools:{sid}`，按需通过 `tools_search` / `tools_describe` 发现。

| 分组 | 工具名 | 执行层归属 | 关键规则 |
| :--- | :--- | :--- | :--- |
| **工作区基础 (6)** | `fs_read`、`fs_tree`、`fs_search`、`fs_write`、`apply_patch`、`exec` | 手层 `ws-daemon`（云/本地统一） | 合并 `glob+grep`；复用 `lyonex` `patch.go`；本地 `os.Root` 读写 Allow、`exec` 白名单（高危/外写 Ask） |
| **控制面搜索与抓取 (2)** | `web_search`、`web_fetch` | **控制面 `:8081`（绝不进工作区）** | `WebSearchProvider` 接缝（多源自动降级：Tavily/Brave/SearXNG → 免 Key DuckDuckGo+Wikipedia，生产禁 Mock）；`web_fetch` 强制 DNS 解析后拦私网/Metadata CIDR 防 SSRF + `<= 1 MiB` 脱敏裁剪 |
| **发现与编排 (3)** | `tools_search`、`tools_describe`、`codemode_exec` | Brain + `--role=codemode-worker` | 发现动态 MCP 与受控 `brain.*` 服务并批量编排（纯确定性 JS + PG Journal 重放） |
| **交互与协同 (5)** | `ask_question`（仅主 Bot）、`swarm_spawn`、`swarm_wait`、`swarm_cancel`、`bot_dispatch` | Brain（纯 PG 同事务提交，免疫 `UNKNOWN`） | `bot_dispatch` 负责平级 Bot 委托/冷读进度/发起建 Bot 提案确认卡（**严禁模型暗中直接建/删持久 Bot**）；`swarm_*` 管当前 Bot 背后短命工兵 |
| **动态 `brain.*` 服务（不污染 16 工具前缀）** | `brain.bot_read_history`、`brain.bot_await_turn`、`brain.remember` / `recall_memory`、`brain.load_skill`、`brain.schedule`、`brain.manage_task`、`brain.view_image` | Brain 服务端鉴权（无需新增 Hands RPC） | 经 `tools_search` → `tools_describe` → `codemode_exec` 按需发现调用，守住 L3 Prompt KV Cache 字节稳定 |
| **浏览器** | `agent-browser` CLI 优先 + 可选标准 MCP | 云工作区 / 本机 | 截图走 `brain.view_image` 上传 Artifact 至 AI Gateway 视觉路由 |
| **坚决淘汰** | ❌ 本地 `todo`、本地文件 `memory`、`undo`/`redo`、本地 `sandbox`、`hooks` | 不进客户端 | 进度归 `bots.progress_json`，全局记忆与定时任务统一由服务端 PG 托管 |

---

## 2. 11 大核心 Go `seams` 接口签名（`internal/seams/`）

```go
package seams

import (
	"context"
	"time"
)

// 1. 入口适配接缝 (V1: REST + 双平面 SSE / lyonex; V2: 桌面/IM)
type ChannelAdapter interface {
	Name() string
	PublishSessionEvent(ctx context.Context, sessionID string, evt SessionFeedEvent) error
	PublishThreadDelta(ctx context.Context, threadID string, delta DeltaEvent) error
}

// 2. 鉴权、个人归属与防 LLM 自越权接缝
type AuthAndRBAC interface {
	Authenticate(ctx context.Context, bearer string) (Principal, error)
	RequireHumanOrigin(p Principal) error
	AuthorizeResource(ctx context.Context, p Principal, kind, resourceID string) error
}

// 3. 策略审批与统一 Needs You 收件箱接缝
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
	QueryStep(ctx context.Context, workspaceID, stepID string) (*StepProbeResult, error)
	Cancel(ctx context.Context, workspaceID, threadID, stepID string) error
}

// 7. PostgreSQL 权威状态存储接缝 (双 DB 角色: app_user RLS / brain_worker 调度)
type StateStore interface {
	WithUserTx(ctx context.Context, userID string, fn func(Tx) error) error
	WithWorkerTx(ctx context.Context, fn func(Tx) error) error
	AcquireLease(ctx context.Context, nodeID string, limit int) ([]LeasedThread, error)
	VerifyAndExtendLease(ctx context.Context, tx Tx, threadID, owner string, epoch int64) error // RowsAffected==0 => ErrFenced
}

// 8. Redis 广播与热态缓存接缝 (丢了可从 PG 重建)
type CacheAndSignal interface {
	SetRoute(ctx context.Context, key, val string, ttl time.Duration) error
	GetRoute(ctx context.Context, key string) (string, error)
	PublishBrainCtrl(ctx context.Context, nodeID string, env CtrlEnvelope) error
	SubscribeBrainCtrl(ctx context.Context, nodeID string, fn func(CtrlEnvelope)) error
	AppendDeltaStream(ctx context.Context, threadID string, payload []byte) (streamID string, err error)
	CheckAndConsumeQuota(ctx context.Context, scopeKey string, costMicros int64, limit int64) error
}

// 9. OSS / MinIO 产物与限定前缀预签名接缝
type ArtifactStore interface {
	PresignPut(ctx context.Context, userID, key string, maxBytes int64, ttl time.Duration) (string, error)
	PresignGet(ctx context.Context, userID, key string, ttl time.Duration) (string, error)
	DeletePrefix(ctx context.Context, userID, prefix string) error
}

// 10. 脱敏审计写入接缝 (V1: PG audit_transcripts 分区表; 生产可切 ClickHouse)
type AuditSink interface {
	WriteRedacted(ctx context.Context, rec AuditRecord) error
}

// 11. 控制面侧 Web 搜索与防 SSRF 抓取接缝 (API Key 与出口锁在控制面 :8081)
type WebSearchProvider interface {
	Search(ctx context.Context, req WebSearchReq) ([]WebSearchHit, error)
	FetchClean(ctx context.Context, rawURL string, maxBytes int64) (*WebFetchResult, error) // 强制 DNS 解析后拦截私网/Metadata IP
}
```

---

## 3. 2 条洋葱中间件链（`internal/middleware/`）

```go
type ModelHandler    func(ctx context.Context, req *ModelReq) (*ModelResp, error)
type ModelMiddleware func(next ModelHandler) ModelHandler

type ToolHandler    func(ctx context.Context, req *ToolReq) (*ToolResp, error)
type ToolMiddleware func(next ToolHandler) ToolHandler
```

* **模型链**：`OtelMiddleware` → `RateLimitAndSpendCap(user_id + bot_id)` → `CircuitBreaker(三态 CLOSED/OPEN/HALF-OPEN)` → `PrefixCacheGuard(锁死 16 核心工具不变前缀)` → `ModelProvider(:8081 AI Gateway)`。
* **工具链（Codemode 子步、远程 MCP、`.mcp.json`、`web_search/fetch` 100% 穿透）**：
  `PolicyAndHitl(后台工兵 Fail-Closed)` → `JsonSchemaValidate` → `EffectSandwich(2ms 短事务写 PENDING/COMPLETED)` → `FileMutationQueue(规范路径单文件锁 + "__git_meta__")` → `ExecHost / RemoteMCP / WebSearch` → `SecretRedaction(正则+熵值涂黑 [REDACTED])` → `SpillPolicy(>64KiB 直传 OSS 返预览 + artifact_id)` → `OtelMiddleware`。

---

## 4. 无状态 Codemode：`--role=codemode-worker` 子进程与 JSON-RPC 帧协议（D9 / D15）

### 4.1 进程隔离与资源硬限
* 底层引擎为纯 Go **`goja`**；Brain 每次执行 `codemode_exec` 时通过 `exec.CommandContext(ctx, selfBin, "--role=codemode-worker")` 按需拉起短命子进程，跑完即退出。
* **硬护栏**：
  * 沙箱内移除 `Date`、`Math.random`、`setTimeout`、任何文件/网络 API；
  * 子进程启动注入 `GOMEMLIMIT=16MiB` + Unix `RLIMIT_AS`；单 Brain Pod 通过信号量硬限并发 **`<= 4` 个 worker**（适配 `radar-k3d` 10 GiB 内存）；
  * Brain 维护 **纯 JS 计算 CPU 计时器（上限 `5s`）**：等待 `tool_call` 返回期间暂停计时，纯 JS 执行超 5s 或外层 `ctx.Done()` 立即 `SIGKILL` 子进程，绝不拖垮同机其他 Thread。

### 4.2 `stdin / stdout` 轻量 JSON-RPC 行协议（NDJSON，零额外端口）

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

* **跨 Pod 杀机 100% 复原**：Brain Pod #1 在 `call_seq=3` 时被强杀 → Brain Pod #2 抢占 Lease 后读出父 `tool_steps.script_source`，拉起全新空 `codemode-worker` 从第 1 行重跑 → `call_seq=1, 2` 直接命中 PG Journal 毫秒喂回旧结果，自动复原全部 JS 局部变量（如 `n=84, i=2`），在 `call_seq=3` 处无缝衔接 Effect Sandwich / `UNKNOWN` 核账继续跑完！
