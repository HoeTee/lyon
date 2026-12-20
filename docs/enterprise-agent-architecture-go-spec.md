<!-- AUTO-MERGED FROM spec/00-overview.md .. spec/07-deploy-slices.md (v4.2) -->
> **说明**：本文件为单文件全量合并阅读版（便于手机阅读或单文件传输），与模块化目录 spec/00-overview.md ~ spec/07-deploy-slices.md 保持 100% 同步。日常开发或给 Coding Agent 派工请优先直接加载 spec/00-overview.md + 对应子规范。

---
# `lyon-core` 企业级 Workspace Agent Runtime 架构总纲（Go 方案 · v4.2）

> **版本**：v4.2（模块化编码级定稿） · **日期**：2026-12-18  
> **目标仓库**：`github.com/king-ly01/lyonex`（Go 1.24 · 单仓单 `go.mod`）  
> **部署基线**：生产 K8s（`K8sPod` + `Incus`）· 测试机 `linyang@100.99.32.117` 现有 3 节点 `radar-k3d`（独立 `lyon-core` namespace）  
> **产品定位**：面向**纯个人场景（单级 `user_id` 强隔离）**，最终产品形态对齐 **Grok Bot（平级持久化 Bot + 后台 Swarm 工兵 + 统一 "Needs You" 收件箱 + 默认本地 / 按需云端双执行面）**；**V1 全部通过 `lyonex` 纯瘦 Go CLI 落地验收**，桌面/移动端/IM/VNC/Routines 仅作架构与接口预留，V1 暂不开发。

---

## 1. 模块化规范导航与 Coding Agent 加载指南

本规范采用 `deepseek-harness`（按契约域）+ `pi`（按协议边界与垂直编码切片）混合组织法。**无论是人阅读还是给 Coding Agent 派工，只需加载 `00-overview.md` + 对应 1 份子规范即可开工**：

| 规范文件 | 覆盖范围与核心契约 | 派工加载场景 |
| :--- | :--- | :--- |
| **[00-overview.md](./00-overview.md)**（本文件） | 三条红线、D1–D15 决策总览、六层全景图、V1/V2 边界 | 所有任务的必读基线 |
| **[01-domain-lifecycle.md](./01-domain-lifecycle.md)** | 5 级执行内核、平级 Bot + 后台 Swarm、Turn 状态机、5 态销毁、5 条不变式与 `I1–I10` 断言 | 写 `internal/core/` 状态机、5 态销毁与不变量测试 |
| **[02-api-cli-contract.md](./02-api-cli-contract.md)** | 铁契约 1：REST API 完整端点与 JSON 示例、双平面 SSE、Needs You 收件箱、`lyonex` 瘦 CLI | 写 `internal/gateway/` HTTP/SSE 与 `cmd/lyonex/` |
| **[03-storage-cache-oss.md](./03-storage-cache-oss.md)** | 铁契约 2：PG `0001`(16表+RLS) + `0002`(6表)、并发护栏 SQL、Redis 边界、资产表与 OSS 备份 | 写 `migrations/`、`internal/plugins/store/pg/`、`cache/redis/`、`artifact/s3/` |
| **[04-brain-runtime.md](./04-brain-runtime.md)** | **脑层运行时**：双源调度循环、5s/20s Lease 看门狗、`activeRuns` 秒取消与 `serial`、单 Turn Agent Loop、85% 压缩与 250ms 合并唤醒 | 写 `cmd/lyon-core --role=brain` 与 `internal/core/` 主循环 |
| **[05-hands-daemon-protocol.md](./05-hands-daemon-protocol.md)** | 铁契约 3：工作区 > 双执行面、完整 `handsv1` Protobuf、`os.Root`、`keptPty`、Worktree、无头浏览器 | 写 `api/proto/handsv1/`、`cmd/ws-daemon/`、`exechost/tunnel/`、`provisioner/` |
| **[06-tools-seams-codemode.md](./06-tools-seams-codemode.md)** | 铁契约 4：16 工具平铺前缀 + 延迟发现、`web_search/fetch` SSRF、11 个 Go `seams` 签名、洋葱链、`goja` 子进程 JSON-RPC | 写 `internal/seams/`、`internal/middleware/`、`internal/codemode/`、`websearch/` |
| **[07-deploy-slices.md](./07-deploy-slices.md)** | 单仓目录、`radar-k3d` Helm 部署、M1(`S1–S6`) / M2(`S7–S10`) 垂直编码切片与 6 项硬验收剧本 | 建仓排期、写 `deploy/helm/` 与 `100.99.32.117` 实测验收 |
| **极简蓝图 HTML** | [architecture.html](./architecture.html)（六层全景图）· [flows.html](./flows.html)（容错与数据流专题图） | 架构评审与可视化对照 |

---

## 2. 三条不可违背的架构红线

1. **手脑物理分离**：Agent 推理循环、System Prompt、对话上下文、Bot 配置策略、全部 LLM API Key、`web_search` 与远程 MCP 密钥锁死在云端控制面（`:8081`）与脑层，**绝不进入任何云端或本地工作区**。
2. **手无智能（纯确定性机械手）**：云端与本地共用的纯 Go `ws-daemon` 不调大模型、不感知 `Bot` 概念、不存推理状态与平台密钥，只确定性执行 **4 组原子原语**（`fs.*` 含 `patch`、`exec/keptPty`、`mcp.proxy`、`cancel`）及运维帧（`QueryStep`、`Worktree`、`Snapshot`）。
3. **脑层 100% 无状态 + 数据分层物理隔离**：任意 Brain Pod 随时可 `kill -9`；热状态与实时广播放 Redis（随时可清空，不备份）；全部执行细节、Lease、Codemode Journal、收件箱、脱敏审计落 PostgreSQL（开 PITR + 双角色 RLS）；上传文件、已发布 Skill、大产物与云工作区备份落 OSS（`users/{user_id}/` 前缀硬隔离）。

---

## 3. 已拍板设计决策总览（D1–D15）

| 编号 | 决策主题 | 最终定案（详见对应子规范） |
| :---: | :--- | :--- |
| **D1** | 执行面与 Daemon | 纯 Go `ws-daemon` 单二进制反向 gRPC 接入，通吃云端与本地双执行面（[05](./05-hands-daemon-protocol.md)） |
| **D2** | 多角色拆分 | 单二进制 `lyon-core --role=control\|brain\|codemode-worker\|all`，K8s 拆双 Deployment（[04](./04-brain-runtime.md)、[07](./07-deploy-slices.md)） |
| **D3** | 云沙箱与无头浏览器 | `K8sPodProvisioner`（双 UID + `dind-rootless` + `/dev/shm` 256Mi）+ `IncusProvisioner`（保留代码单测）；云镜像预装懒启动 Chromium+Playwright（2–3m 回收）（[05](./05-hands-daemon-protocol.md)、[07](./07-deploy-slices.md)） |
| **D4** | 首期入口边界 | V1 交付标准 REST + 双平面 SSE + `lyonex` 纯瘦 Go CLI（零本地旧大脑）；UI/IM/VNC/Routines 留 V2（[02](./02-api-cli-contract.md)） |
| **D5** | 宕机防重与核账 | 非幂等写宕机不明标 `UNKNOWN` 并阻塞同 `Thread`，后台 `QueryStep` 最多探查 8 次，无果待管理员 `reconcile` 解锁（[01](./01-domain-lifecycle.md)、[04](./04-brain-runtime.md)） |
| **D6** | 鉴权与 AI 网关 | 控制面 `:8081` AI Gateway 为唯一 LLM/搜索密钥层（Brain 零密钥）；内置 APIKey/JWT + 三态熔断 + 限流与预算（[02](./02-api-cli-contract.md)、[06](./06-tools-seams-codemode.md)） |
| **D7** | 脱敏审计与可观测 | 第 10 接缝 `AuditSink`：V1 默认异步落 PG 脱敏分区表 `audit_transcripts` + OTel，生产零改动切 ClickHouse（[03](./03-storage-cache-oss.md)、[06](./06-tools-seams-codemode.md)） |
| **D8** | 自建 MCP 发现 | 混合模式：监听工作区根目录 `.mcp.json`（忽略 `.worktrees/`）按需 `openProcess` 拉起本地 MCP（首次须人类 `MCP_TRUST`）+ 平台 API 绑远程 MCP（[05](./05-hands-daemon-protocol.md)） |
| **D9** | 无状态 Codemode | V1 必含：纯 Go `goja` 跑在短命子进程 `lyon-core --role=codemode-worker`（`stdin/stdout` JSON-RPC，OS 硬限 16 MiB / 5s，单 Brain 并发 `<= 4`）+ PG Journal 重放（[06](./06-tools-seams-codemode.md)） |
| **D10** | 资产存放边界 | 内置原语编入二进制；已发布 Skill 存 OSS+PG `skills`；草稿与本地 MCP 存工作区盘；远程 MCP 密钥锁 Secret/Vault；工具热索引存 Redis（[03](./03-storage-cache-oss.md)） |
| **D11** | 纯个人隔离与 OSS | 纯 `user_id` 强隔离 + PG 双角色 RLS（`app_user` / `brain_worker`）；OSS 按 `users/{uid}/` 隔离且工作区无整桶 AK/SK；在线读热盘、云休眠读 OSS `manifest.json` + 增量备份（[03](./03-storage-cache-oss.md)） |
| **D12** | 工作区 > 双执行面 | 工作区大于沙箱；1 Session 同时关联 `LOCAL`（默认）与 `CLOUD`（按需启动）；Local ↔ Cloud 同时支持 OSS 预签名直传与 Git 远端分支；本地 `os.Root` 内读写 Allow、`exec` 白名单、断连写进 `UNKNOWN` 空闲置 `OFFLINE`（[05](./05-hands-daemon-protocol.md)） |
| **D13** | 工具收敛与 Web | 淘汰 `lyonex` 旧本地冗余工具；**16 核心工具完整平铺不可变前缀吃满缓存**（含复用 `patch.go` 的 `apply_patch` 与控制面 `:8081` 的 `web_search` + 防 SSRF `web_fetch`），仅动态 MCP 走 `tools_search`（[06](./06-tools-seams-codemode.md)） |
| **D14** | 平级 Bot 与 Swarm | 取消“子 Bot 血缘树”：持久化 Bot 全部平级（1 个 `is_primary` 总管，上限 `<= 8`，仅人类可删）；仅某 Bot 背后拉起的后台 Swarm 工兵有从属与级联销毁（1:N worktree，非 Git 降只读，产出 diff 待 `/swarm merge`）；落地 5 条闭环不变式 + 防伪来源信封 + `stalled` 熔断（[01](./01-domain-lifecycle.md)、[04](./04-brain-runtime.md)） |
| **D15** | 跨副本隧道与 M1/M2 | Control Plane 新增 Headless `:9091 TunnelRelay` 跨副本转发；复用 `100.99.32.117` 现有 `radar-k3d` 新建 `lyon-core` namespace；V1 拆 **M1（内核+双执行面过验收 1–5）** 与 **M2（多 Bot/Swarm/Needs You 过验收 6）** 两阶段交付（[07](./07-deploy-slices.md)） |

---

## 4. 六层全景架构图（v4.2）

```text
+=========================================================================================================+
| [ 入口层 · Channel ]   V1: lyonex 纯瘦 Go CLI (REST + 双平面 SSE，--local 一键拉起本地 ws-daemon)       |
|                        V2 预留: Grok Bot 桌面/移动端 · Slack/Teams/飞书 · VNC TakeOver · Routines       |
+=======================================+==========================================+======================+
                                        | HTTPS / 双平面 SSE (Ingress / Traefik)   | 上传 / 大产物下载
                                        v                                          | (15m 预签名直连 OSS)
+==================================================================================+======================+
| [ ① 控制面 · Control Plane (lyon-core --role=control · replicas=2 · 唯一密钥层) ] |                      |
| • :8080 API / 双平面 SSE / 文件网关 : 读 Projection；云端在线读热盘/休眠读 OSS；本地直连 local ws-daemon|
| • Auth & 防自越权 (AuthAndRBAC)     : APIKey/JWT 解析 user_id (PG RLS app_user)；审批强制 HUMAN_ORIGIN  |
| • :8081 内网 AI GW & WebSearch/Fetch: 唯一 LLM/搜索密钥 · 熔断与预算 · web_fetch DNS 解析后拦截私网 SSRF|
| • Policy & Needs You 收件箱         : 云/本地双策略 · 5 类收件箱收敛 · Admin reconcile 解锁             |
| • Workspace Mgr & :9090/:9091 隧道  : K8sPod + Incus + Local 配对 · Headless TunnelRelay 跨副本转发     |
+=====================+===================================+========================+                      |
                      | 1. 先写 PG control_inbox (幂等)   | 2. 经 Redis 按门铃     |                      |
                      v                                   v    WakeUp / Cancel     |                      |
+==================================================================================+                      |
| [ ② 脑层 · Pure Brain Center (lyon-core --role=brain · replicas=3 · 100% 无状态 · 零 LLM/搜索密钥) ]    |
| • 跨机调度 & 防死锁  : PG Lease + Epoch · SKIP LOCKED(ACTIVE) · brain_worker 角色 · AB-BA 序锁          |
| • Supervisor & 熔断  : defer recover() · 连崩 3 次退避 · 连续 2 轮无成功工具/3 次同错 stalled 熔断      |
| • 平级 Bot + Swarm   : 防伪来源信封 [From...] · 协议帧零 LLM 消化 · 250ms 合并唤醒 · 5 态销毁兼容UNKNOWN|
| • 无状态 Codemode    : 拉起短命 --role=codemode-worker (goja · stdio RPC · 16MB/5s · <=4) + PG Journal  |
| • 2 条洋葱中间件链   : [模型链] OTel→限流预算→三态熔断→PrefixCache(16工具平铺前缀)→调内网 :8081         |
|                        [工具链] Policy/工兵Fail-Closed→校验→Sandwich→单文件/Git锁→ExecHost/MCP/Web→脱敏 |
+=====================+================================================+===========+                      |
                      | (PG 账本/编排表 · Redis 广播 · 调 :8081)       | (ExecHost 经 :9091 隧道转发)     |
                      v                                                v                                  |
+----------------------------------------------------+   +--------------------------------------------+   |
| [ ③ 缓存层 · Redis (对讲机 + 便利贴 · 不备份) ]    |   | ⛔ 红线: Agent/LLM Key/搜索 Key 禁入 ⛔    |   |
| • L1 本地内存: activeRuns 取消表 · 本机隧道句柄     |   |    云端 NetworkPolicy/Incus ACL:           |   |
| • L2 路由控制: owner路由 · tunnel路由 · PubSub     |   |    禁工作区互访 · 禁内网 · 禁 169.254      |   |
| • L2 流与目录: 15m SSE 补帧 · rt:tools 动态MCP索引  |   |    本地 --mode=local: os.Root + 白名单exec |   |
| • L2 个人/Bot限流 + L3 模型前缀 + L4 4MiB 环       |   +----------------------+---------------------+   |
+-------------------------+--------------------------+                          | (控制帧插队+4MB背压)    |
                          | (缓存失效全量回源 PG)                                v                         |
                          v                              +--------------------------------------------+   |
+----------------------------------------------------+   | [ ⑤ 手层 · ws-daemon (纯 Go · 云/本地共用) ]|   |
| [ ④ 持久化存储 · 纯 user_id 强隔离 (PG RLS + OSS) ]|   | • 零 Bot 感知 · 无平台密钥 · step_id 幂等   |   |
| • PostgreSQL (0001 16 表 + 0002 6 表 · 开 PITR)    |   | • --mode=cloud|local 统一反向 gRPC 接入     |   |
| • K8s Secret / Vault: LLM / WebSearch / 远程MCP密钥|   | • 4 组原语: fs.*(含patch+os.Root) / keptPty|   |
| • S3 / OSS / MinIO (k3d) <=========================+   |   mcp.proxy(忽略.worktrees) / 精准PGID强杀 |   |
|   users/{uid}/workspaces/{wid}/ & public/skills/   |   | • WorktreeReq(__git_meta__) · QueryStep    |   |
+----------------------------------------------------+   +----------------------+---------------------+   |
                                                                                | (本机 <1ms 读写热盘)     |
                                                                                v                         |
                                                         +--------------------------------------------+   |
                                                         | [ ⑥ 工作区 > 双执行沙箱 (默认LOCAL·按需CLOUD)]
                                                         | • LOCAL: os.Root 锁项目目录 + .lyon-worktrees
                                                         | • CLOUD: K8s(双UID+dind+懒启动Chromium+shm) |
                                                         |   或 Incus · 休眠前刷 OSS · 自由 OSS/Git同步|
                                                         +--------------------------------------------+---+
```

---

## 5. V1 实施范围 vs V2 架构预留（严防范围蔓延）

* **V1 · Milestone 1**：`0001` 16 表 + RLS + Control Plane 4 端口 + Brain 零密钥 + `web_search/fetch` + `codemode-worker` + 云/本地双执行面 + `lyonex` 瘦 CLI → `radar-k3d` 过**硬验收 1–5**。
* **V1 · Milestone 2**：`0002` 6 表 + 平级 Bot + 后台 Swarm 1:N Worktree + 统一 "Needs You" 收件箱 + 双平面 SSE + 5 态销毁 + `I1–I10` 假模型不变量测试套 → 过**硬验收 6**。
* **V2 仅在接口与契约预留（V1 暂不开发）**：Grok Bot 桌面/移动端图形 UI（可参考/剥离改造 OpenMausBot React 外壳）、Slack/Teams/飞书 IM 渠道、云电脑实时 VNC / "Take over"、定时/Webhook Routines、1Password Vault、Incus 生产实机部署、ClickHouse 审计切换。

---

# 01 · 领域模型、状态机与多 Bot 闭环不变式

> 归属模块：`internal/core/` · 依赖总纲：[00-overview.md](./00-overview.md)

---

## 1. 五级执行内核（不动）+ 外挂平级 `Bot` 与后台 `Swarm`

```text
  User (user_id · 唯一强隔离边界)
   └── Session (聚合工作台 · 持有双平面 session_feed 序号)
        ├── Workspace (逻辑文件与资产空间 > 执行沙箱；同时可关联默认 LOCAL 与按需 CLOUD)
        ├── Bot [1..N] (平级持久化角色：1 个 Primary Bot 总管 + 专职 Bot，1:1 绑定主 Thread，无子 Bot 套娃)
        │    └── Thread (分布式 Lease + Fencing Epoch · Checkpoint 时间线)
        │         ├── Turn (1 次用户/Bot 逻辑任务 · 统一收件箱控制目标 · 连崩/无进展熔断)
        │         │    ├── Run (单次进程执行段 · RunnerSupervisor 托管)
        │         │    │    └── Step (1 次 LLM / 工具 / Codemode 父子步 · Effect Sandwich & UNKNOWN)
        │         └── SwarmWorker [0..N] (该 Bot 背后的短命后台工兵进程 · 借用 worktree 占 0 容器配额)
        └── UserInboxItems ("Needs You" 统一收件箱 · 仅 HUMAN_ORIGIN 可审批/解锁)
```

### 1.1 五级内核职责边界（对齐 AS）

| 层级 | 定义与职责 | 关键持久化归属（PG） |
| :--- | :--- | :--- |
| **`Session`** | 顶层会话工作台，聚合用户一次目标下的默认本地/按需云端执行面与全部平级 Bot | `sessions`（持有 `last_feed_seq`） |
| **`Thread`** | 独立对话线，每个持久化 Bot 1:1 绑定主 `Thread`，每个后台 Swarm 工兵独占 1 条短命 `Thread` | `threads`（`Lease + Fencing Epoch`、`blocked_unknown`、`lifecycle_status`） |
| **`Turn`** | 1 次完整用户或跨 Bot 逻辑任务（≈ 1 条 Trajectory） | `turns`（状态机、`revision`、`serial`、`failures`、`retry_at`） |
| **`Run`** | 推进该 `Turn` 的单次 Brain 进程执行段（宕机接管或审批恢复产生新 `Run`） | `runs`（跨机接力审计、`activeRuns` 取消句柄单位） |
| **`Step`** | 单次 LLM 推理、工具调用或 Codemode 父/子调用 | `tool_steps`（`step_id` 全局幂等、Effect Sandwich、`UNKNOWN`、Codemode Journal） |

### 1.2 平级持久化 Bot vs 短命后台 Swarm 工兵（无“子 Bot 血缘树”）

* **平级持久化 Bot**：
  * 带唯一活跃 `slug`（如 `main`、`backend`、`reviewer`）、独立 `profile_json`（System Prompt、模型、effort、工具白名单）与结构化进度 `progress_json`（供冷读，不唤醒休眠容器）。
  * **彼此完全平等，没有父子血缘继承**（不设 `creator_bot_id` / `root_bot_id` / `spawn_depth`），仅设 1 个 `is_primary = true` 总管负责单入口接待用户并分工委托（淘汰烧 Token 的多 Bot 群聊）。
  * 允许用户或 Primary Bot 按需新增专职 Bot（单 Session 上限 `<= 8`），**绝对禁止任何 Bot 删除或强杀其他持久化 Bot（仅人类 Owner 可删）**。
* **短命后台 Swarm 工兵（不是 Bot，只是某 Bot 背后的临时工作进程）**：
  * 归属拉起它的 Bot 与特定 `swarm_job` / `Turn`，无独立侧边栏身份。
  * 拉起它的 Bot 可通过 `swarm_cancel` **随时程序化强杀**，所属 Bot 销毁时**级联清理全部工兵**。
  * 工兵在 `.worktrees/<id>` 改完代码**绝不自动覆盖主目录**，仅产出 `diff_artifact_id`（patch/diff）并保留 worktree，等待审阅或人类显式 `/swarm merge` 合并；目标目录非 Git 仓库时禁止并发写 worktree，自动降级为只读 `BORROWED_RO`。

---

## 2. `Turn` 集中状态机契约（`internal/core/statemachine.go`）

所有状态跳转必须集中收口到纯函数 `Transition(state, cmd) -> (nextState, effects, err)` 并附 100% 分支单测：

```go
type TurnStatus string

const (
    TurnQueued    TurnStatus = "QUEUED"    // 已入队，等待同 Thread 前序 Turn 结清
    TurnRunning   TurnStatus = "RUNNING"   // Brain 持有有效 Lease 正在推进
    TurnWaiting   TurnStatus = "WAITING"   // 等待外部工具 / HITL / swarm_wait / 退避 retry_at / UNKNOWN / LOCAL 重连
    TurnPaused    TurnStatus = "PAUSED"    // 用户显式暂停（不参与自动调度）
    TurnSucceeded TurnStatus = "SUCCEEDED" // 终态：成功
    TurnFailed    TurnStatus = "FAILED"    // 终态：不可重试失败、连崩达 max_retries 或触发 stalled 熔断
    TurnCancelled TurnStatus = "CANCELLED" // 终态：已确认取消
)
```

| 当前状态 | 允许目标状态 | 触发条件与硬性前置校验 |
| :--- | :--- | :--- |
| `QUEUED` | `RUNNING` | 队首认领且同 `Thread` 无 `blocked_unknown = true` |
| `QUEUED` | `CANCELLED` | 同事务取消，直接消费并关闭 |
| `RUNNING` | `WAITING` | 挂起工具 / `interactions(PENDING)` / `swarm_wait` / 退避 `retry_at` / 出现 `UNKNOWN` |
| `RUNNING` | `PAUSED` | 在安全步骤边界响应 `PAUSE` |
| `RUNNING` | `SUCCEEDED` | **必须先消费或结清所有已受理 `STEER` 指令** |
| `RUNNING` | `FAILED` / `CANCELLED` | 不可重试错误、连崩 3 次、触发 `stalled` 守卫、或响应 `CANCEL` |
| `WAITING` | `RUNNING` | 全部等待条件满足且**不存在任何未结清 `UNKNOWN` 步骤** |
| `WAITING` | `PAUSED` / `CANCELLED` | 取消时若存在 `UNKNOWN` 仍须保留核账锁定直至解锁 |
| `PAUSED` | `RUNNING` / `WAITING` | **仅当 `RESUME` 的 `expected_revision` 等于当前 `turns.revision`** |
| `PAUSED` | `CANCELLED` | 原子取消并清理挂起 `interactions(PENDING)` |
| 任意终态 | — | 除幂等重试与 `CANCEL` 外，一切控制指令一律返回 `409 CONFLICT` |

### 2.1 `BOT_MESSAGE` 跨 Bot 投递按目标态统一路由
向目标 Bot 投递 `control_inbox(kind='BOT_MESSAGE')` 时，禁止粗暴报 409，按目标 `Thread` 当前状态统一路由：
* 目标 `IDLE` → 同事务建新 `Turn(QUEUED)` 并写 `threads.next_ready_at = now()` 原子唤醒；
* 目标 `RUNNING` → 作为 `STEER` 语义在安全边界插入当前 Turn；
* 目标 `WAITING` / `PAUSED` → 落 `control_inbox(PENDING)` 保序排队，待恢复后按序消费。

---

## 3. 两阶段 5 态安全销毁状态机（兼容 D5 `UNKNOWN` + 消灭幽灵审批）

解决直接删除容器/Bot 导致 `ws-daemon` 24h `QueryStep` 索引丢失与永不过期审批卡变成幽灵的缺陷：

```text
  ACTIVE ──(用户删除 Bot / 级联清理工兵)──> REMOVING
                                              │  1. 立派生栅栏：lifecycle_status='REMOVING'，
                                              │     idx_threads_ready 立即排除，拒新入站与迟到工兵
                                              │  2. 原子取消该 Bot 及全部工兵的 interactions(PENDING)
                                              │     与 user_inbox_items(OPEN)（消灭幽灵审批）
                                              │  3. 发 Cancel 强杀在途 PGID 并向等待方写 NACK
                                              ▼
                                 ┌────────────┴────────────┐
                      (存在未核账 UNKNOWN)             (无 UNKNOWN)
                                 ▼                         ▼
                        QUARANTINED_UNKNOWN            ARCHIVING
                        (冻结关联容器/worktree与        (释放 workspace_mounts 挂载;
                         QueryStep 24h 索引;            云独占容器触发最终 OSS 快照;
                         在收件箱保留核账条目           清理短期令牌与本地临时状态)
                         直至核账或 reconcile 清零)        │
                                 │                         ▼
                          (核账清零后)                  REMOVED
                                 └───────────────────> (墓碑归档，释放 slug 供新 Bot 复用)
```

---

## 4. `RunnerSupervisor`、D5 `UNKNOWN` 核账与实战熔断守卫

### 4.1 `RunnerSupervisor`（~80 行无状态托管壳）
1. **本机防炸**：每条 `Run` 协程最外层 `defer recover()` 捕获 `panic` 绝不拖垮整台 Brain Pod。
2. **跨机持久重试与熔断**：非预期崩退出写入 PG `turns.failures + 1`，按 `1s → 4s → 16s` 指数退避设 `retry_at`，满 `max_retries = 3` 标 `FAILED` 止损。
3. **无进展死循环守卫（`stalled` guard）**：跟踪同 Turn 连续推理轮次的客观执行证据——**连续 2 轮没有任何成功工具调用，或连续 3 轮工具/模型报错文案完全一致**，立即终结为 `FAILED(stalled)` 止损省币。
4. **优雅停机**：收到 `SIGTERM` 后停止领新任务，主动释放本机活跃 `Thread` 的 PG Lease（`terminationGracePeriodSeconds: 45`）。

### 4.2 D5 `UNKNOWN` 自动核账协程（`UnknownReconciler`）
* 后台独立协程定期扫描 `idx_tool_steps_unknown`（`status = 'UNKNOWN' AND unknown_probes < 8`），调用 `ExecHost.QueryStep(step_id)`：
  * 确认远端已结束 → 回写 `COMPLETED`/`FAILED`，若该 `Thread` 无剩余 `UNKNOWN` 则解除 `blocked_unknown = false` 恢复调度（若 `Thread` 处于 `QUARANTINED_UNKNOWN` 则推进到 `ARCHIVING`）；
  * 确认仍在 `keptPty` 运行 → 按 `output_offset` 接回日志流继续等待；
  * 连续 8 次仍无法确认 → 停止自动探测，在 `user_inbox_items` 写入 `kind = 'UNKNOWN_RECONCILE'` 触发运维/用户告警，等待授权管理员调 `POST /admin/threads/{tid}/steps/{step_id}/reconcile` 提交证据解锁。

---

## 5. 平级 Bot 与后台 Swarm 协同 5 条闭环不变式 + `I1–I10` 断言套

### 5.1 运行时 5 条硬不变式
1. **协议帧与对话帧分离（消灭“空致谢风暴”）**：`ACK`、`NACK`、`STATE_EVENT`、`REPLY_SKIP` 在 Runtime 层消化，绝不触发 LLM 礼貌回复轮次；同批工兵完成在 **250–500ms** 窗口内合并为单次唤醒。
2. **入队与唤醒原子化（消灭 Lost Wakeup）**：向 `IDLE` Bot 投递消息或工兵终态通知所属 Bot，必须在同一 PG 事务内用确定性 `request_id` 写入 `control_inbox` 并对目标 `turns` 做 `FOR UPDATE` 检查与更新 `threads.next_ready_at`。
3. **防伪造来源信封 + 人类唯一审批权**：
   * 所有跨 Bot `BOT_MESSAGE`、工兵汇报与外部输入由脑层统一拼装权威来源头：`[From <who> · <what> · HUMAN_ORIGIN | INFORMATION_ONLY]`，并转义模型/用户输入中的仿写方括号标签，防 Prompt Injection 冒充人类；
   * `APPROVAL` / `MCP_TRUST` / `UNKNOWN_RECONCILE` 仅允许 `HUMAN_ORIGIN` 在收件箱批复；后台 Swarm 工兵命中 `Ask` 走 **Fail-Closed** 返回 `POLICY_REQUIRES_USER_APPROVAL` 交由所属 Bot 处理，严禁直接轰炸用户。
4. **防死锁与防失控硬配额**：跨 `threads` 事务严格按 `ORDER BY thread_id ASC` 加锁防 PG `40P01` AB-BA 死锁；硬限单 Session `max_active_bots = 8`、`max_active_swarm_workers = 12`、`hop_count <= 8`、禁止 `@everyone` 广播、工兵预算受限于所属 Bot 剩余预算。
5. **两阶段 5 态安全销毁**：见 §3。

### 5.2 M2 假模型全场景硬不变量测试套（`internal/core/invariants_test.go`）
在 CI 中使用确定性假 LLM 与假 `ExecHost` 对每项并发场景运行完毕后，强制断言以下 10 条不变量全绿：
* **I1**：不存在无主悬挂的非终态 Turn/SwarmWorker（每个非终态必有有效 Lease、排队位、挂起审批或等待父任务）。
* **I2**：每个已终结且要求回报的工兵/委派恰好生成 1 次汇报、至多触发 1 次有效唤醒。
* **I3**：同一个 `step_id` / `request_id` 绝不被重复投递或二次执行非幂等写副作用。
* **I4**：强杀 Brain / 重启后，带有已执行外部写的 `PENDING` 步骤绝不重跑，必进 `UNKNOWN` 核账流。
* **I5**：超时、取消或拒绝的审批项绝不可伪装成 `APPROVED` 继续执行。
* **I6**：任何 Bot/Swarm 令牌调用人类专属端点（批复、删持久 Bot、reconcile）100% 返回 `403`。
* **I7**：`session_feed.feed_seq` 在高并发写入下严格连续单调递增，零跳号。
* **I8**：`QUARANTINED_UNKNOWN` 状态下关联云容器与 `QueryStep` 索引保持冻结不被清理。
* **I9**：连续 2 轮无成功工具调用或 3 次同报错必触发 `FAILED(stalled)`，绝不无限烧币。
* **I10**：来源信封转义覆盖所有跨 Bot 消息，模型输出中的伪造 `[From ...]` 全部被无害化。

---

# 02 · 铁契约 1：对外 REST API、双平面 SSE 与 `lyonex` 瘦 CLI

> 归属模块：`api/openapi/v1.yaml`、`internal/gateway/`、`cmd/lyonex/` · 依赖总纲：[00-overview.md](./00-overview.md)

---

## 1. 通用协议与鉴权规范

* **路径前缀与编解码**：所有业务端点以 `/v1/...` 开头，运维核账端点以 `/admin/...` 开头；严格 JSON 解析（`json.Decoder.DisallowUnknownFields()`）。
* **鉴权头与来源分离**：
  * `Authorization: Bearer <api_key_or_jwt>` 由 `AuthAndRBAC` 解析出 `Principal{UserID, Role("user"|"admin"), Origin("HUMAN_ORIGIN"|"BOT_ORIGIN")}`。
  * 所有用户数据查询在 PG `app_user` 角色下通过 RLS 强限 `user_id`；`POST /v1/inbox/{id}/resolve`、`DELETE /v1/bots/{bid}`、`POST /admin/.../reconcile` 强制要求 `Origin == "HUMAN_ORIGIN"`（或 `Role == "admin"`），Bot/Swarm 调取一律返回 `403 FORBIDDEN`。
* **写操作幂等契约**：所有写请求必带 `request_id`（客户端 UUID v7）；同 `(thread_id, request_id)` 同 `payload_sha` 重试返回原回执（`200/202`），摘要变更返回 `409 CONFLICT`。
* **统一错误体**：
```json
{
  "code": "CONFLICT | NOT_FOUND | INVALID | FORBIDDEN | QUOTA_EXCEEDED | CURSOR_EXPIRED | WORKSPACE_OFFLINE",
  "message": "人类可读错误描述",
  "trace_id": "4bf92f3577b34da6a3ce929d0e0e4736"
}
```

---

## 2. REST API 完整端点目录

| 分组 | Method & Path | 职责与权限要求 |
| :--- | :--- | :--- |
| **会话管理** | `GET /v1/sessions`<br>`POST /v1/sessions` | 列出当前用户会话；创建 Session 并原子建 `main`（`is_primary=true`）Bot 与主 Thread，可同时绑定默认 `LOCAL` 与按需 `CLOUD` 执行面 |
| **双平面 SSE (1)** | `GET /v1/sessions/{sid}/events?cursor=` | **低频看板与控制流**：读 `session_feed(feed_seq)` 严格保序（支持 `Last-Event-ID`），推 `bot.*`、`swarm.*`、`inbox.*`、`workspace.status` |
| **平级 Bot 管理** | `GET /v1/sessions/{sid}/bots`<br>`POST /v1/sessions/{sid}/bots`<br>`GET /v1/bots/{bid}` · `PATCH /v1/bots/{bid}`<br>`DELETE /v1/bots/{bid}` *(仅 `HUMAN_ORIGIN`)*<br>`GET /v1/bots/{bid}/progress` | 列出/新建/改配/触发 5 态安全销毁平级持久化 Bot；`progress` 冷读 `bots.progress_json`（**绝不唤醒休眠容器**） |
| **Turn 与控制** | `POST /v1/threads/{tid}/turns`<br>`POST /v1/threads/{tid}/turns/{turn_id}/control`<br>`POST /v1/threads/{tid}/compact` | 提交任务入 `control_inbox(SUBMIT)`；统一控制（`STEER / CANCEL / PAUSE / RESUME(expected_revision)`）；显式触发上下文压缩 |
| **双平面 SSE (2)** | `GET /v1/threads/{tid}/snapshot`<br>`GET /v1/threads/{tid}/events?cursor=` | 一致性首屏快照 `Projection`；**高频单 Thread 详情流**（`durable` 游标补帧 + Redis `delta` 吐字/`thinking.delta`/`turn.usage`/终端流/文件变更） |
| **Needs You 收件箱** | `GET /v1/inbox?status=OPEN`<br>`GET /v1/inbox/events`<br>`POST /v1/inbox/{item_id}/resolve` *(仅 `HUMAN_ORIGIN`)* | 聚合 5 类待人工处理项（`APPROVAL / QUESTION / MCP_TRUST / UNKNOWN_RECONCILE / BOT_ESCALATION`）并统一批复/解锁 |
| **双执行面与 Worktree** | `POST /v1/workspaces/local/pair`<br>`POST /v1/sessions/{sid}/workspaces/cloud/wake`<br>`GET /v1/workspaces/{wid}/fs/tree?path=`<br>`GET /v1/workspaces/{wid}/fs/read?path=`<br>`PUT /v1/workspaces/{wid}/fs/write`<br>`GET /v1/workspaces/{wid}/worktrees`<br>`POST /v1/workspaces/{wid}/worktrees/{mid}/merge`<br>`POST /v1/workspaces/{wid}/worktrees/{mid}/discard` | 签发一次性本地 `ws-daemon --mode=local` 配对令牌；按需拉起/唤醒 Session 关联的云端沙箱；在线读热盘（写带 `etag` 锁过单文件队列）、云休眠读 OSS `manifest.json`；审阅/合并/丢弃 Swarm 工兵 worktree |
| **上传/Skill/快照/模型** | `POST /v1/uploads/presign`<br>`GET /v1/artifacts/{artifact_id}/download`<br>`GET /v1/skills` · `POST /v1/skills/publish`<br>`POST /v1/workspaces/{wid}/snapshots`<br>`GET /v1/models`<br>`GET /v1/workspaces/{wid}/mcp/status`<br>`POST /v1/sessions/{sid}/mcps` | 15m 限定前缀 `users/{uid}/` OSS 预签名上传/下载；Skill 列表与发布；手动快照/回滚；动态查询可用模型与 MCP 状态；绑定远程 MCP |
| **特权核账 (Admin)** | `POST /admin/threads/{tid}/steps/{step_id}/reconcile` | 仅 `admin`：提交 `{outcome, evidence, result_summary}` 原子解锁 D5 `UNKNOWN`（同步关闭对应收件箱项） |

---

## 3. 核心请求 / 响应 JSON 契约示例

### 3.1 提交任务（`POST /v1/threads/{tid}/turns`）
```json
// Request
{
  "request_id": "0194b8c1-7d2a-7000-8a11-000000000001",
  "input": "在本地改完 API 后，启动云端沙箱跑 docker build 和集成测试",
  "execution_hint": "AUTO", // AUTO | LOCAL | CLOUD
  "attachment_artifact_ids": ["art_01J..."]
}

// Response (202 Accepted)
{
  "turn_id": "tn_01J...",
  "thread_id": "th_01J...",
  "status": "QUEUED",
  "cursor": 1041
}
```

### 3.2 统一强类型控制（`POST /v1/threads/{tid}/turns/{turn_id}/control`）
```json
// 示例 A: 毫秒级取消
{ "request_id": "req_02", "kind": "CANCEL" }

// 示例 B: 安全点纠偏
{ "request_id": "req_03", "kind": "STEER", "text": "基础镜像换 alpine:3.21" }

// 示例 C: 乐观锁恢复暂停
{ "request_id": "req_04", "kind": "RESUME", "expected_revision": 4 }
```

### 3.3 统一 "Needs You" 收件箱批复（`POST /v1/inbox/{item_id}/resolve`）
```json
// 示例 A: 审批高危命令 (APPROVAL)
{
  "request_id": "req_05",
  "decision": "ALLOW_ONCE", // ALLOW_ONCE | ALWAYS_ALLOW_IN_SESSION | DENY
  "comment": "确认仅推送到 feature 分支"
}

// 示例 B: 回答主 Bot 提问 (QUESTION)
{
  "request_id": "req_06",
  "answer": "使用 PostgreSQL 16，不要加外键级联删除"
}

// 示例 C: 首次信任工作区 .mcp.json (MCP_TRUST)
{
  "request_id": "req_07",
  "decision": "TRUST", // TRUST | REJECT
  "config_sha256": "e3b0c44298fc1c149afbf4c8996fb924..."
}
```

### 3.4 本地工作区配对（`POST /v1/workspaces/local/pair`）
```json
// Request
{ "session_id": "s_01J...", "root_hint": "~/projects/demo", "os_arch": "linux/amd64" }

// Response (200 OK)
{
  "workspace_id": "ws_loc_01J...",
  "tunnel_endpoint": "grpcs://tunnel.lyon.internal:9090",
  "pair_token": "pt_short_lived_120s_...",
  "expires_in_seconds": 120
}
```

---

## 4. 双平面 SSE 事件帧规范

### 4.1 平面 1：`GET /v1/sessions/{sid}/events`（低频控制与看板流，零 MVCC 跳号）
```text
id: 42
event: session_feed
data: {"feed_seq":42,"session_id":"s_01","kind":"inbox.opened","payload":{"item_id":"inb_9","item_kind":"APPROVAL","bot_slug":"main","title":"本地 exec: git push origin feat/auth"},"occurred_at":"2026-12-18T02:10:00Z"}

id: 43
event: session_feed
data: {"feed_seq":43,"session_id":"s_01","kind":"swarm.updated","payload":{"job_id":"job_3","running":1,"succeeded":1,"failed":0},"occurred_at":"2026-12-18T02:10:04Z"}
```

### 4.2 平面 2：`GET /v1/threads/{tid}/events`（高频单 Thread 详情流）
```text
id: 1042
event: durable
data: {"seq":1042,"thread_id":"th_1","turn_id":"tn_9","run_id":"rn_2","step_id":"st_3","kind":"tool.completed","payload":{"tool":"apply_patch","summary":"updated 2 files"},"occurred_at":"2026-12-18T02:10:05Z"}

event: delta
data: {"turn_id":"tn_9","kind":"assistant.text.delta","text":"正在切换到云端沙箱跑 Docker 构建..."}

event: delta
data: {"turn_id":"tn_9","kind":"assistant.thinking.delta","text":"需要确认 Dockerfile 路径..."}

event: delta
data: {"turn_id":"tn_9","kind":"turn.usage","tokens_in":3200,"tokens_out":480,"cache_read_tokens":2800}

event: delta
data: {"kind":"workspace.fs.changed","workspace_id":"ws_loc_01","paths":["api/server.go","go.mod"]}

event: resync
data: {"reason":"CURSOR_EXPIRED","snapshot_url":"/v1/threads/th_1/snapshot"}
```
* 规则：`event: durable` 与 `event: session_feed` 带单调持久 `id`，断线经 `Last-Event-ID` 100% 补帧；`event: delta` 经 Redis Stream 实时转发（保留 15m），过期下发 `event: resync` 引导客户端重拉快照。

---

## 5. `lyonex` 纯瘦 Go CLI 契约（`cmd/lyonex`）

* **瘦身铁律**：彻底移除旧本地 `agent.Engine`、Landlock、本地 JSONL/WAL、本地 `sharing`、`undo`/`redo`、`todo`；`cmd/lyonex` 零 import 服务端重包，仅复用现有 `internal/ui`、`internal/i18n`、`internal/cli`；本机配置仅存 `runtime_url`、`user_api_key`（及可选 `admin_api_key`），**本机零 LLM / 搜索 API Key**。

| 命令 / 交互动作 | 底层 API / 机制 | 说明 |
| :--- | :--- | :--- |
| `lyonex` / `lyonex --local .` | `POST /v1/sessions` + `POST /v1/workspaces/local/pair` | 默认本地模式：一键换配对码并在后台拉起同版本 `ws-daemon --mode=local --root .` 反向连入云端控制面 |
| `lyonex --cloud` | `POST /v1/sessions` + `wake` | 纯云端模式，不拉起本地 `ws-daemon` |
| `/cloud wake` | `POST /v1/sessions/{sid}/workspaces/cloud/wake` | 在本地会话中按需拉起该 Session 的云端沙箱（跑 Docker/重编译） |
| `/bot list\|new\|use\|rm` | `/v1/sessions/{sid}/bots` & `/v1/bots/{bid}` | 切换/新建/安全销毁平级持久化 Bot |
| `/swarm` · `/swarm merge <mid>` · `/swarm discard <mid>` | `/v1/workspaces/{wid}/worktrees*` | 查看后台工兵结构化遥测与 diff，人工确认后合并或丢弃 worktree |
| `/inbox` | `GET /v1/inbox` + `POST /v1/inbox/{id}/resolve` | 终端内处理 5 类 "Needs You"（审批、提问、`.mcp.json` 信任、`UNKNOWN` 核账、上报） |
| `/models` · `/steer` · `/compact` · `/snapshot` · `/skill publish` | 对应 `/v1/...` 端点 | 动态切换网关模型、运行中纠偏、手动压缩、快照与发布 Skill |
| `Ctrl+C` | `POST .../control {kind:"CANCEL"}` | 毫秒级打断在途 Turn 并精准强杀工作区进程组 |

---

# 03 · 铁契约 2：PostgreSQL 分层 Schema、并发 SQL、Redis 与 OSS 备份

> 归属模块：`migrations/`、`internal/plugins/store/pg/`、`cache/redis/`、`artifact/s3/` · 依赖总纲：[00-overview.md](./00-overview.md)

---

## 1. PostgreSQL 分层迁移设计

严格分为 **`0001_init.sql`（16 张单 Thread 强一致内核表 + 双角色 RLS）** 与 **`0002_bots_swarm_inbox.sql`（6 张 Grok Bot 编排增量表）**，保证 M1 内核可独立构建验收、M2 零破坏平滑叠加。

### 1.1 `migrations/0001_init.sql`（16 张核心表 + PG RLS）

```sql
-- 1. 会话容器（纯个人 user_id 强隔离）
CREATE TABLE sessions (
    session_id           TEXT PRIMARY KEY,
    user_id              TEXT NOT NULL,
    default_workspace_id TEXT,
    cloud_workspace_id   TEXT,
    channel_json         JSONB NOT NULL DEFAULT '{}'::jsonb,
    status               TEXT NOT NULL DEFAULT 'OPEN', -- OPEN / CLOSED
    created_at           TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_sessions_user ON sessions (user_id, created_at DESC);

-- 2. 工作区执行面注册表（D12：统一 LOCAL 与 CLOUD 双执行面）
CREATE TABLE workspaces (
    workspace_id    TEXT PRIMARY KEY,
    user_id         TEXT NOT NULL,
    session_id      TEXT REFERENCES sessions(session_id),
    execution_kind  TEXT NOT NULL,                    -- LOCAL / CLOUD
    provisioner     TEXT NOT NULL,                    -- local-daemon / k8s-pod / incus
    status          TEXT NOT NULL,                    -- CREATING / RUNNING / DRAINING / SLEEPING / OFFLINE / DELETED
    local_root_hint TEXT,                             -- LOCAL 模式本机目录名（仅展示）
    os_arch         TEXT,                             -- linux/amd64, darwin/arm64, windows/amd64
    policy_profile  TEXT NOT NULL DEFAULT 'default',  -- CLOUD: default; LOCAL: local_whitelist
    last_seen_at    TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_workspaces_user_status ON workspaces (user_id, status);

-- 3. Thread 对话线（分布式 Lease + Fencing Epoch 归属单位）
CREATE TABLE threads (
    thread_id        TEXT PRIMARY KEY,
    user_id          TEXT NOT NULL,
    session_id       TEXT NOT NULL REFERENCES sessions(session_id),
    parent_thread_id TEXT,
    agent_name       TEXT NOT NULL,
    lease_owner      TEXT,
    lease_epoch      BIGINT NOT NULL DEFAULT 0,
    lease_expires_at TIMESTAMPTZ,
    next_ready_at    TIMESTAMPTZ,
    blocked_unknown  BOOLEAN NOT NULL DEFAULT FALSE,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_threads_ready ON threads (next_ready_at)
    WHERE next_ready_at IS NOT NULL AND blocked_unknown = FALSE;

-- 4. 统一持久化收件箱（幂等去重）
CREATE TABLE control_inbox (
    id          BIGSERIAL PRIMARY KEY,
    user_id     TEXT NOT NULL,
    thread_id   TEXT NOT NULL REFERENCES threads(thread_id),
    request_id  TEXT NOT NULL,
    payload_sha TEXT NOT NULL,
    turn_id     TEXT,
    kind        TEXT NOT NULL, -- SUBMIT/STEER/CANCEL/PAUSE/RESUME/RESPOND/SYSTEM_EVENT/BOT_MESSAGE
    payload     JSONB NOT NULL,
    status      TEXT NOT NULL DEFAULT 'PENDING', -- PENDING/CONSUMED/REJECTED
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (thread_id, request_id)
);
CREATE INDEX idx_inbox_thread_pending ON control_inbox (thread_id, id) WHERE status = 'PENDING';

-- 5. Turn 逻辑任务（跨机连崩熔断 + 无进展追踪）
CREATE TABLE turns (
    turn_id                TEXT PRIMARY KEY,
    user_id                TEXT NOT NULL,
    thread_id              TEXT NOT NULL REFERENCES threads(thread_id),
    status                 TEXT NOT NULL, -- QUEUED/RUNNING/WAITING/PAUSED/SUCCEEDED/FAILED/CANCELLED
    revision               BIGINT NOT NULL DEFAULT 1,
    serial                 BIGINT NOT NULL DEFAULT 0,
    failures               INT NOT NULL DEFAULT 0,
    max_retries            INT NOT NULL DEFAULT 3,
    no_progress_streak     INT NOT NULL DEFAULT 0,    -- 连续无成功工具调用计数 (>=2 触发 stalled)
    last_error_digest      TEXT,
    same_error_streak      INT NOT NULL DEFAULT 0,    -- 连续同错误计数 (>=3 触发 stalled)
    retry_at               TIMESTAMPTZ,
    created_at             TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at             TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_turns_thread_created ON turns (thread_id, created_at);

-- 6. Run 单次进程执行段
CREATE TABLE runs (
    run_id          TEXT PRIMARY KEY,
    user_id         TEXT NOT NULL,
    turn_id         TEXT NOT NULL REFERENCES turns(turn_id),
    previous_run_id TEXT,
    owner_node      TEXT NOT NULL,
    lease_epoch     BIGINT NOT NULL,
    status          TEXT NOT NULL, -- RUNNING/STOPPED/COMPLETED/LOST/FAILED
    started_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    ended_at        TIMESTAMPTZ
);

-- 7. Checkpoint 断点基线
CREATE TABLE checkpoints (
    thread_id   TEXT NOT NULL REFERENCES threads(thread_id),
    seq         BIGINT NOT NULL,
    user_id     TEXT NOT NULL,
    state_json  JSONB NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (thread_id, seq)
);

-- 8. Effect Sandwich 防重、Codemode Journal 重放与 D5 UNKNOWN 核账表
CREATE TABLE tool_steps (
    step_id            TEXT PRIMARY KEY,
    user_id            TEXT NOT NULL,
    thread_id          TEXT NOT NULL REFERENCES threads(thread_id),
    turn_id            TEXT NOT NULL REFERENCES turns(turn_id),
    run_id             TEXT NOT NULL REFERENCES runs(run_id),
    parent_step_id     TEXT REFERENCES tool_steps(step_id), -- Codemode 子步指向外层脚本
    call_seq           INT NOT NULL DEFAULT 0,
    is_codemode        BOOLEAN NOT NULL DEFAULT FALSE,
    script_source      TEXT,
    tool_name          TEXT NOT NULL,
    idempotent         BOOLEAN NOT NULL DEFAULT FALSE,
    status             TEXT NOT NULL, -- PENDING/COMPLETED/FAILED/CANCELLED/UNKNOWN
    args_digest        TEXT NOT NULL,
    remote_handle      TEXT,
    output_offset      BIGINT NOT NULL DEFAULT 0,
    unknown_probes     INT NOT NULL DEFAULT 0,
    next_probe_at      TIMESTAMPTZ,
    reconciled_by      TEXT,
    reconcile_evidence TEXT,
    artifact_id        TEXT,
    result_summary     TEXT,
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_tool_steps_unknown ON tool_steps (next_probe_at)
    WHERE status = 'UNKNOWN' AND unknown_probes < 8;
CREATE UNIQUE INDEX idx_tool_steps_journal ON tool_steps (parent_step_id, call_seq)
    WHERE parent_step_id IS NOT NULL;

-- 9. HITL 交互挂起表（审批 / 提问 / MCP 首次信任）
CREATE TABLE interactions (
    interaction_id TEXT PRIMARY KEY,
    user_id        TEXT NOT NULL,
    thread_id      TEXT NOT NULL REFERENCES threads(thread_id),
    turn_id        TEXT NOT NULL REFERENCES turns(turn_id),
    step_id        TEXT REFERENCES tool_steps(step_id),
    kind           TEXT NOT NULL, -- APPROVAL / QUESTION / MCP_TRUST
    prompt_json    JSONB NOT NULL,
    status         TEXT NOT NULL DEFAULT 'PENDING', -- PENDING / RESOLVED / CANCELLED
    decision_json  JSONB,
    resolved_by    TEXT,          -- 强制 HUMAN_ORIGIN
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    resolved_at    TIMESTAMPTZ
);
CREATE INDEX idx_interactions_thread_pending ON interactions (thread_id) WHERE status = 'PENDING';

-- 10. 持久事件流（单 Thread 游标回放）
CREATE TABLE events (
    thread_id   TEXT NOT NULL REFERENCES threads(thread_id),
    seq         BIGINT NOT NULL,
    user_id     TEXT NOT NULL,
    turn_id     TEXT,
    run_id      TEXT,
    step_id     TEXT,
    kind        TEXT NOT NULL,
    status      TEXT NOT NULL DEFAULT 'COMMITTED',
    payload     JSONB NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (thread_id, seq)
);

-- 11. 前端/CLI 展示投影快照
CREATE TABLE projections (
    thread_id     TEXT PRIMARY KEY REFERENCES threads(thread_id),
    user_id       TEXT NOT NULL,
    last_seq      BIGINT NOT NULL DEFAULT 0,
    snapshot_json JSONB NOT NULL,
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 12. V1 默认脱敏审计分区表（D7 AuditSink 默认后端）
CREATE TABLE audit_transcripts (
    id          BIGSERIAL,
    user_id     TEXT NOT NULL,
    session_id  TEXT NOT NULL,
    thread_id   TEXT NOT NULL,
    turn_id     TEXT,
    trace_id    TEXT,
    kind        TEXT NOT NULL,
    redacted    JSONB NOT NULL,
    tokens_in   INT DEFAULT 0,
    tokens_out  INT DEFAULT 0,
    cost_micros BIGINT DEFAULT 0,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (id, created_at)
) PARTITION BY RANGE (created_at);

-- 13. 公共/个人远程 MCP 登记表（D8 / D10）
CREATE TABLE mcp_bindings (
    binding_id   TEXT PRIMARY KEY,
    scope_kind   TEXT NOT NULL, -- GLOBAL / USER / SESSION
    scope_id     TEXT NOT NULL,
    user_id      TEXT,
    name         TEXT NOT NULL,
    transport    TEXT NOT NULL, -- HTTP_SSE / STREAMABLE_HTTP
    endpoint_url TEXT NOT NULL,
    secret_ref   TEXT,          -- 仅存 Secret/Vault 引用，禁入工作区
    enabled      BOOLEAN NOT NULL DEFAULT TRUE,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 14. 平台公共 / 个人已发布 Skill 内容寻址目录表
CREATE TABLE skills (
    skill_id      TEXT PRIMARY KEY,
    owner_user_id TEXT, -- NULL=平台公共只读 Skill；非空=个人私有 Skill
    name          TEXT NOT NULL,
    version       TEXT NOT NULL,
    content_sha   TEXT NOT NULL,
    artifact_uri  TEXT NOT NULL,
    summary       TEXT NOT NULL,
    enabled       BOOLEAN NOT NULL DEFAULT TRUE,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (owner_user_id, name, version)
);

-- 15. 上传文件与大产物索引表（实体直传 OSS users/{user_id}/...）
CREATE TABLE artifacts (
    artifact_id  TEXT PRIMARY KEY,
    user_id      TEXT NOT NULL,
    workspace_id TEXT,
    session_id   TEXT,
    kind         TEXT NOT NULL, -- UPLOAD / SPILL_LOG / GENERATED_FILE / SWARM_DIFF / SYNC_BUNDLE
    filename     TEXT NOT NULL,
    mime_type    TEXT,
    size_bytes   BIGINT NOT NULL,
    content_sha  TEXT NOT NULL,
    oss_key      TEXT NOT NULL,
    expires_at   TIMESTAMPTZ,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_artifacts_user_ws ON artifacts (user_id, workspace_id, created_at DESC);

-- 16. 云工作区增量备份快照表
CREATE TABLE workspace_snapshots (
    snapshot_id  TEXT PRIMARY KEY,
    user_id      TEXT NOT NULL,
    workspace_id TEXT NOT NULL REFERENCES workspaces(workspace_id),
    trigger_kind TEXT NOT NULL, -- SLEEP / PERIODIC / MANUAL / PRE_RISKY_OP
    parent_id    TEXT REFERENCES workspace_snapshots(snapshot_id),
    manifest_key TEXT NOT NULL,
    archive_key  TEXT NOT NULL,
    file_count   INT NOT NULL DEFAULT 0,
    size_bytes   BIGINT NOT NULL DEFAULT 0,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_ws_snapshots_user_ws ON workspace_snapshots (user_id, workspace_id, created_at DESC);

-- ★ 双角色 RLS 防水平越权（app_user 强制 RLS；brain_worker BYPASSRLS 专司后台调度）
DO $$
DECLARE tbl TEXT;
BEGIN
  FOREACH tbl IN ARRAY ARRAY[
    'sessions','workspaces','threads','control_inbox','turns','runs',
    'checkpoints','tool_steps','interactions','events','projections',
    'audit_transcripts','artifacts','workspace_snapshots'
  ] LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', tbl);
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', tbl);
    EXECUTE format(
      'CREATE POLICY p_%I_user_iso ON %I FOR ALL TO app_user '
      'USING (user_id = current_setting(''app.current_user_id'', true)) '
      'WITH CHECK (user_id = current_setting(''app.current_user_id'', true))',
      tbl, tbl
    );
  END LOOP;
END $$;
```

### 1.2 `migrations/0002_bots_swarm_inbox.sql`（6 张 Grok Bot 编排表 · 平级 Bot）

```sql
ALTER TABLE sessions ADD COLUMN last_feed_seq BIGINT NOT NULL DEFAULT 0;
ALTER TABLE threads
    ADD COLUMN kind             TEXT NOT NULL DEFAULT 'BOT_MAIN', -- BOT_MAIN / SWARM_WORKER / FORK
    ADD COLUMN lifecycle_status TEXT NOT NULL DEFAULT 'ACTIVE',   -- ACTIVE/REMOVING/QUARANTINED_UNKNOWN/ARCHIVING/REMOVED
    ADD COLUMN owner_bot_id     TEXT,
    ADD COLUMN parent_step_id   TEXT;
DROP INDEX idx_threads_ready;
CREATE INDEX idx_threads_ready ON threads (next_ready_at)
    WHERE next_ready_at IS NOT NULL AND blocked_unknown = FALSE AND lifecycle_status = 'ACTIVE';

ALTER TABLE control_inbox
    ADD COLUMN sender_kind TEXT NOT NULL DEFAULT 'HUMAN', -- HUMAN / BOT / SWARM / SYSTEM
    ADD COLUMN sender_id   TEXT,
    ADD COLUMN hop_count   INT NOT NULL DEFAULT 0;

ALTER TABLE audit_transcripts ADD COLUMN bot_id TEXT;

-- 17. 平级持久化 Bot 身份表（1:1 绑定主 Thread，无子 Bot 血缘嵌套列）
CREATE TABLE bots (
    bot_id           TEXT PRIMARY KEY,
    user_id          TEXT NOT NULL,
    session_id       TEXT NOT NULL REFERENCES sessions(session_id),
    thread_id        TEXT NOT NULL UNIQUE REFERENCES threads(thread_id),
    slug             TEXT NOT NULL,
    is_primary       BOOLEAN NOT NULL DEFAULT FALSE,
    lifecycle_status TEXT NOT NULL DEFAULT 'ACTIVE',
    profile_json     JSONB NOT NULL DEFAULT '{}'::jsonb,
    progress_json    JSONB NOT NULL DEFAULT '{}'::jsonb,
    budget_micros    BIGINT,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX idx_bots_active_slug ON bots (session_id, slug) WHERE lifecycle_status <> 'REMOVED';

-- 18. 工作区与 Worktree 挂载表（1:N worktree，借用占 0 容器配额）
CREATE TABLE workspace_mounts (
    mount_id          TEXT PRIMARY KEY,
    user_id           TEXT NOT NULL,
    workspace_id      TEXT NOT NULL REFERENCES workspaces(workspace_id),
    thread_id         TEXT NOT NULL REFERENCES threads(thread_id),
    alias             TEXT NOT NULL DEFAULT 'default',
    mount_mode        TEXT NOT NULL, -- OWNED / BORROWED_WORKTREE / BORROWED_RO
    worktree_rel_path TEXT,
    base_commit       TEXT,
    status            TEXT NOT NULL DEFAULT 'ACTIVE', -- ACTIVE / MERGED / DISCARDED
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_ws_mounts_active ON workspace_mounts (workspace_id) WHERE status = 'ACTIVE';

-- 19. 后台 Swarm 并行作业主表
CREATE TABLE swarm_jobs (
    job_id           TEXT PRIMARY KEY,
    user_id          TEXT NOT NULL,
    session_id       TEXT NOT NULL REFERENCES sessions(session_id),
    parent_thread_id TEXT NOT NULL REFERENCES threads(thread_id),
    parent_turn_id   TEXT NOT NULL REFERENCES turns(turn_id),
    status           TEXT NOT NULL, -- RUNNING / COMPLETED / PARTIAL / CANCELLED
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    ended_at         TIMESTAMPTZ
);

-- 20. 后台 Swarm 工兵明细表（短命，所属 Bot 可随时强杀）
CREATE TABLE swarm_workers (
    worker_id        TEXT PRIMARY KEY,
    job_id           TEXT NOT NULL REFERENCES swarm_jobs(job_id),
    user_id          TEXT NOT NULL,
    thread_id        TEXT NOT NULL UNIQUE REFERENCES threads(thread_id),
    mount_id         TEXT REFERENCES workspace_mounts(mount_id),
    role_desc        TEXT NOT NULL,
    status           TEXT NOT NULL, -- QUEUED / RUNNING / SUCCEEDED / FAILED / CANCELLED
    telemetry_json   JSONB NOT NULL DEFAULT '{}'::jsonb,
    summary_text     TEXT,
    diff_artifact_id TEXT REFERENCES artifacts(artifact_id),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 21. 统一 "Needs You" 收件箱（收口 5 类人工介入项）
CREATE TABLE user_inbox_items (
    item_id      TEXT PRIMARY KEY,
    user_id      TEXT NOT NULL,
    session_id   TEXT NOT NULL REFERENCES sessions(session_id),
    thread_id    TEXT NOT NULL REFERENCES threads(thread_id),
    bot_id       TEXT REFERENCES bots(bot_id),
    kind         TEXT NOT NULL, -- APPROVAL / QUESTION / MCP_TRUST / UNKNOWN_RECONCILE / BOT_ESCALATION
    priority     INT NOT NULL DEFAULT 50,
    dedup_key    TEXT NOT NULL,
    title        TEXT NOT NULL,
    payload_json JSONB NOT NULL,
    lineage_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    status       TEXT NOT NULL DEFAULT 'OPEN', -- OPEN / RESOLVED / CANCELLED
    resolved_by  TEXT,                         -- 强制 HUMAN_ORIGIN
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    resolved_at  TIMESTAMPTZ,
    UNIQUE (user_id, dedup_key)
);
CREATE INDEX idx_inbox_user_open ON user_inbox_items (user_id, priority DESC, created_at ASC) WHERE status = 'OPEN';

-- 22. 双平面 SSE 平面 1：严格行锁保序低频事件流（零 MVCC 跳号）
CREATE TABLE session_feed (
    session_id  TEXT NOT NULL REFERENCES sessions(session_id),
    feed_seq    BIGINT NOT NULL,
    user_id     TEXT NOT NULL,
    kind        TEXT NOT NULL,
    payload     JSONB NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (session_id, feed_seq)
);
-- (对 bots / workspace_mounts / swarm_jobs / swarm_workers / user_inbox_items / session_feed 同样施加 RLS 策略)
```

---

## 2. 4 段核心并发护栏 SQL（必须逐行照落）

```sql
-- 护栏 1：Fencing 写推进（每次 Brain 改状态或写 Sandwich 事务首句必执行）
UPDATE threads
   SET lease_expires_at = now() + interval '20 seconds'
 WHERE thread_id = $1 AND lease_owner = $2 AND lease_epoch = $3
   AND lease_expires_at > now() AND lifecycle_status = 'ACTIVE';
-- RowsAffected == 0 => 立即 ROLLBACK 并返回 ErrFenced！

-- 护栏 2：跨 Bot 发消息按 thread_id ASC 加锁防 PG 40P01 AB-BA 死锁
SELECT thread_id, lifecycle_status FROM threads
 WHERE thread_id IN ($1, $2) ORDER BY thread_id ASC FOR NO KEY UPDATE;

-- 护栏 3：工兵终态同事务原子写父收件箱防 Lost Wakeup
INSERT INTO control_inbox (user_id, thread_id, request_id, payload_sha, kind, sender_kind, sender_id, payload)
VALUES ($1, $2, 'swarm_done:' || $3, $4, 'SYSTEM_EVENT', 'SWARM', $3, $5)
ON CONFLICT (thread_id, request_id) DO NOTHING;
UPDATE threads SET next_ready_at = LEAST(COALESCE(next_ready_at, now()), now())
 WHERE thread_id = $2 AND lifecycle_status = 'ACTIVE';

-- 护栏 4：session_feed 严格无跳号序列分配（消灭 BIGSERIAL MVCC 乱序漏推）
UPDATE sessions SET last_feed_seq = last_feed_seq + 1
 WHERE session_id = $1 RETURNING last_feed_seq;
-- 同事务 INSERT INTO session_feed (session_id, feed_seq, ...) VALUES ($1, $returning, ...);
```

---

## 3. Redis 与 PG 边界（对讲机 + 便利贴 · 不备份）

**金标准**：假设立刻 `FLUSHALL` 清空 Redis，凡是丢了会造成数据错乱、任务重跑、历史缺失的必进 PG；丢了最多慢半秒或回源重拉的才放 Redis。**只有 Control Plane 和 Brain 主动连 Redis**（PG、OSS、工作区、`ws-daemon` 均不碰 Redis）。

| 层级 | Redis Key / 原语 | TTL | 失效兜底 |
| :--- | :--- | :--- | :--- |
| **L1 本机内存** | `activeRuns[tid]`、本机 gRPC 隧道句柄 | 随 Run/连接 | 他机凭 PG Lease 接管；Daemon 自动重连 |
| **L2 门铃与路由** | `rt:thread:owner:{tid}`、`rt:ws:tunnel:{wid}`（供 `:9091 TunnelRelay` 查目标 CP）、Pub/Sub `rt:brain:ctrl:{node}` | 30s / 瞬时 | Brain 200~500ms 扫 PG 自愈；Daemon 心跳重建 |
| **L2 实时流与目录** | Stream `rt:delta:{tid}`（MAXLEN ~500，高频吐字/补帧/文件变更）、`rt:tools:{sid}`（动态 MCP 目录） | 15m / 10m | 超期发 `event: resync` 读 PG `projections`；工具目录回源 PG + Daemon 重报 |
| **L2 个人/Bot 计数** | `rt:rl:{uid}:{min}`、`rt:spend:{uid\|bid}:{day}` | 60s / 24h | 回源 PG `audit_transcripts` 当日聚合 |
| **L3 + L4 端侧** | 模型固定前缀 KV Cache；`ws-daemon holder` 4 MiB 环 | 供应商 / 24h | 重连带 `output_offset` 续看 |

---

## 4. 资产存放总表与 OSS 个人隔离/备份契约（D10 / D11）

| 资产类型 | 实体存放 | 权威元数据 | 密钥归属 |
| :--- | :--- | :--- | :--- |
| 内置 4 原语 | `ws-daemon` 单二进制 | `lyon-core` 代码/YAML | 无 |
| `web_search/fetch` / 公共远程 MCP | 控制面 `:8081` / 独立内网服务 | PG `mcp_bindings` | K8s Secret / Vault（禁入工作区） |
| 公共 / 个人已发布 Skill | OSS SHA-256 包（只读挂 `/skills/`） | PG `skills` | 无 |
| 上传文件 / 大日志溢出 / 工兵 Diff | OSS `users/{uid}/workspaces/{wid}/...` | PG `artifacts` | 15m 限定前缀预签名 URL |
| 云工作区增量备份 | OSS 增量快照 + Incus ZFS 快照 | PG `workspace_snapshots` | 限定前缀 STS（工作区零全局 AK/SK） |
| 本地工作区代码 / 草稿 Skill / `.mcp.json` | 用户本机目录（默认不全盘传 OSS） | 本机盘 / Daemon 上报 Redis | 仅本机用户环境，无平台密钥 |

### 4.1 云工作区 OSS 备份与成本治理
* **排除列表**：默认跳过 `node_modules/`、`.venv/`、`target/`、`__pycache__/`、`.worktrees/`、`/tmp/` 与 Docker 镜像缓存。
* **3 个触发时机**：① 休眠/销毁前必刷（保证容器回收零丢失）；② 活跃期防抖/定时增量（编辑停止 15–30s 或每 15–30m 有 dirty 改动才刷）；③ 手动或高危批改前快照。
* **GFS 保留与灾备**：近 24h 每小时、近 7 天每天、近 30 天每周，超 30 天沉降 OSS 低频归档；PG 开启 WAL PITR 连续归档，OSS 开启版本控制 + SSE-KMS 加密；Redis 纯热态无需备份。

---

# 04 · 脑层运行时工程设计（`lyon-core --role=brain`）

> 归属模块：`internal/core/`（调度器、Agent Loop、上下文工程、`RunnerSupervisor`、核账器） · 依赖总纲：[00-overview.md](./00-overview.md) · 状态机契约：[01-domain-lifecycle.md](./01-domain-lifecycle.md)

---

## 1. Brain 进程定位与内部协程拓扑

**定位**：`lyon-core --role=brain` 是 **100% 无状态、零 LLM/搜索密钥、可随时 `kill -9`** 的纯推理编排服务（`radar-k3d` 默认 `replicas: 3`）。它只通过 **内网 `:8081` AI Gateway** 调模型和搜索，通过 **`:9091 TunnelRelay`** 驱动手层 `ws-daemon`，全部权威状态落 PG，全部实时广播走 Redis。

```text
  [ lyon-core --role=brain (单 Pod 内部 6 类常驻/按需协程) ]
  +-----------------------------------------------------------------------------------+
  | 1. RedisCtrlSubscriber   : 长连 SUBSCRIBE rt:brain:ctrl:{node_id} (毫秒门铃/取消) |
  | 2. ReadyPoller           : 每 250ms 扫 PG idx_threads_ready (SKIP LOCKED 领租约)  |
  | 3. SwarmBatchCoalescer   : 250–500ms 窗口合并同批工兵完成唤醒，消化 ACK/NACK 帧   |
  | 4. UnknownReconciler     : 后台定时扫 idx_tool_steps_unknown，调 QueryStep×8 核账 |
  | 5. ActiveRuns Registry   : L1 内存表 map[threadID]*ActiveRun {cancel, serial, ...}|
  | 6. Per-Thread Run 协程   : RunnerSupervisor 托管 + 5s Lease 看门狗 + Agent Loop   |
  |      └─ 按需拉起短命子进程 --role=codemode-worker (goja · 单 Pod 信号量 <= 4)     |
  +-----------------------------------------------------------------------------------+
```

---

## 2. 双源调度循环、Lease 看门狗与优雅停机

### 2.1 双源领任务（Redis 毫秒加速 + PG 扫库绝对兜底）
Brain 绝不依赖单点调度器，所有 Brain 副本对等竞争：
1. **快速通道（~2ms）**：`RedisCtrlSubscriber` 收到 `WAKE_UP` 门铃后，立即向内部带缓冲通道 `pollTriggerCh` 发送非阻塞信号，立刻触发一次领租约；
2. **兜底通道（250ms）**：即使 Redis 门铃丢失或重启，`ReadyPoller` 每 `250ms` 执行一次 PG 扫库，同时顺带回收过期 Lease（`lease_expires_at < now()`）的孤儿 `Thread`；
3. **PG 原子抢占 SQL（`brain_worker` 角色）**：
```sql
WITH picked AS (
  SELECT thread_id
    FROM threads
   WHERE lifecycle_status = 'ACTIVE'
     AND blocked_unknown = FALSE
     AND (
       (lease_owner IS NULL AND next_ready_at <= now())
       OR (lease_expires_at IS NOT NULL AND lease_expires_at < now())
     )
   ORDER BY COALESCE(next_ready_at, lease_expires_at) ASC
   LIMIT $2
   FOR UPDATE SKIP LOCKED
)
UPDATE threads t
   SET lease_owner      = $1, -- 当前 Brain Pod node_id
       lease_epoch      = t.lease_epoch + 1,
       lease_expires_at = now() + interval '20 seconds'
  FROM picked
 WHERE t.thread_id = picked.thread_id
RETURNING t.thread_id, t.user_id, t.session_id, t.lease_epoch;
```
4. **刷路由便签**：抢占成功后，立即异步写 Redis `SET rt:thread:owner:{tid} {node_id} EX 30`（供控制面精准按门铃）。

### 2.2 5s / 20s Lease 续租看门狗（防脑裂写脏）
每条活跃 `Run` 启动时伴生 1 个轻量看门狗协程：
* **续租节奏**：租约 TTL 为 **`20s`**，看门狗每 **`5s`** 执行一次 `VerifyAndExtendLease(threadID, nodeID, leaseEpoch)` 并刷新 Redis `rt:thread:owner:{tid}`（EX 30s）；
* **丢租即杀（铁律）**：若连续续租返回 **`ErrFenced`**（`RowsAffected == 0`，说明因 GC 卡顿/网络分区已被他机抢走 `epoch+1` 或 Bot 已进入 `REMOVING`），看门狗**立刻调用该 Run 的 `cancelRun(ErrFenced)` 掐断本机 LLM 流与工具等待**，后续任何未提交写入全部丢弃，彻底杜绝双活写脏！

### 2.3 `SIGTERM` 优雅停机（`terminationGracePeriodSeconds: 45`）
1. 收到 `SIGTERM` → 置 `draining = true`，`ReadyPoller` 停止领新 `Thread`；
2. 给本机 `activeRuns` 留最多 `15s` 冲刺到最近安全边界（完成当前 2ms 短事务写 `Checkpoint`，不等待长工具）；
3. 批量调用每个活跃 Run 的 `cancelRun(ErrNodeDraining)` 并在 PG 主动释放 Lease（`lease_owner = NULL, lease_expires_at = NULL, next_ready_at = now()`），**让同集群其他 Brain Pod 在 1 秒内无痛接管，不用干等 20s 租约超时**。

---

## 3. `activeRuns` 秒级取消表与 `serial` 防旧回调串台

### 3.1 L1 本地内存结构（丢了零影响）
```go
type ActiveRun struct {
    ThreadID   string
    TurnID     string
    RunID      string
    LeaseEpoch int64
    Serial     int64              // 与 PG turns.serial 对齐，每次取消/重试单调 +1
    Cancel     context.CancelFunc // 毫秒级掐断 LLM 流与工具调用
    InFlight   sync.Map           // step_id -> workspace_id，用于同步下发高优 Cancel 帧
}

// 进程内唯一取消注册表（替代冗余的内存双队列）
type ActiveRunRegistry struct {
    mu   sync.RWMutex
    runs map[string]*ActiveRun // key = thread_id
}
```

### 3.2 秒级取消与防旧回调串台精确流程
1. 控制面先将 `CANCEL` 写入 PG `control_inbox` 并 `COMMIT`，再查 Redis `rt:thread:owner:{tid}` 推送 `CANCEL` 门铃到 `rt:brain:ctrl:{ownerNode}`；
2. `RedisCtrlSubscriber` 收到后，从 `ActiveRunRegistry` 查出 `run`：
   * 第一时间在 PG 事务（带 Fencing 校验）中推进 `turns.serial = turns.serial + 1` 并标记 `CANCELLED`（同时原子取消该 Turn 下所有 `interactions(PENDING)` 与 `user_inbox_items(OPEN)`）；
   * 立即调用 **`run.Cancel()`**（毫秒级中断 `:8081` LLM SSE 流与等待态）；
   * 遍历 `run.InFlight` 向对应 `workspace_id` 下发 `priority=0` 的 `CancelRequest(target_thread_id, target_step_id)` 经 `:9091 TunnelRelay` 精准强杀工作区进程组。
3. **防旧回调串台（`serial` 门禁）**：所有异步工具回包、流式 chunk 与状态回写前，必须校验 `callback.Serial == currentTurn.Serial && callback.LeaseEpoch == currentThread.LeaseEpoch`；不匹配直接静默丢弃并打一条 debug 日志，彻底消灭旧输出污染新对话。

---

## 4. 单 Turn 完整 Agent Loop 端到端执行流水线

```go
// 跑在 RunnerSupervisor 的 defer recover() 保护壳内
func (b *Brain) runTurn(ctx context.Context, leased LeasedThread) error {
    // 阶段 0：消费收件箱协议帧（零 LLM 消耗）& 选出队首 Turn
    //   - 遇到 ACK / NACK / STATE_EVENT => 直接更新状态并标记 CONSUMED，不触发 LLM！
    //   - 若有未结清 UNKNOWN => 保持 blocked_unknown=true 并立即退出
    turn, run, err := b.claimOrResumeTurn(ctx, leased)
    if err != nil || turn == nil { return err }

    // 注册进 activeRuns + 启动 5s/20s Lease 看门狗
    runCtx, cancel := context.WithCancel(ctx)
    defer b.unregisterAndStopWatchdog(leased.ThreadID, cancel)

    for stepIter := 0; stepIter < maxStepsPerTurn; stepIter++ {
        // 阶段 1：安全边界检查外部控制指令（CANCEL / PAUSE / STEER）
        ctrl, err := b.drainInboxAtSafePoint(runCtx, leased, turn)
        if ctrl.ShouldStop() { return b.transitionAndExit(runCtx, leased, turn, ctrl) }

        // 阶段 2：从 PG 重建干净上下文 + 85% 窗口自动压缩（见 §5）
        promptReq, err := b.buildContextAndCompactIfNeeded(runCtx, leased, turn)

        // 阶段 3：过【模型洋葱链】流式调用控制面 :8081 AI Gateway（Brain 零 LLM Key）
        //   ★ 兵分两路：
        //     - 路线 A（过程直播）：每收到 text/thinking delta 立刻 XADD 进 Redis rt:delta:{tid}
        //     - 路线 B（留底定稿）：同步在内存 strings.Builder 拼完整回复与 tool_calls
        resp, err := b.modelChain(runCtx, promptReq, func(chunk ModelChunk) error {
            return b.cache.AppendDeltaStream(runCtx, leased.ThreadID, chunk.Encode())
        })
        if err != nil { return b.handleModelErr(runCtx, leased, turn, err) }

        // 阶段 4：若无 tool_calls，须先确认无未消费 STEER 再落最终定稿
        if len(resp.ToolCalls) == 0 {
            if hasSteer := b.hasPendingSteer(runCtx, leased.ThreadID); hasSteer {
                b.commitAssistantEvent(runCtx, leased, turn, resp) // 落盘后继续循环消费 STEER
                continue
            }
            return b.finishTurnSucceeded(runCtx, leased, turn, resp) // 写 PG events + projections + 脱敏审计
        }

        // 阶段 5：执行工具调用（只读/独立工具可并行；同文件/Git 写由 FileMutationQueue 自动串行）
        //   - 每个 tool_call 穿透完整【工具洋葱链】：
        //     Policy/工兵Fail-Closed -> JSON校验 -> Effect Sandwich(2ms PENDING) -> 事务外执行 ->
        //     Secret Redaction -> SpillPolicy(>64KiB直传OSS) -> 2ms COMPLETED + PG events
        //   - 命中 HITL 审批 / ask_question / swarm_wait => 返 ErrParked，Turn 转 WAITING 释放 Brain 内存！
        outcomes, parked, err := b.executeToolCalls(runCtx, leased, turn, run, resp.ToolCalls)
        if parked { return b.parkTurnWaiting(runCtx, leased, turn) }

        // 阶段 6：无进展死循环守卫（stalled guard）
        //   - 连续 2 轮无任何成功工具调用，或连续 3 轮报错摘要完全一致 => 立刻 FAILED(stalled) 止损！
        if stalled := b.updateStalledGuard(runCtx, leased, turn, outcomes); stalled {
            return b.failTurnStalled(runCtx, leased, turn)
        }
    }
    return b.failTurnMaxSteps(runCtx, leased, turn)
}
```

### 4.1 关键执行原则（绝不可违背）
* **事务外全异步 I/O**：绝不在 PostgreSQL 事务打开期间调用 `:8081` LLM、等待 `ws-daemon` 或等待 `web_search`；所有 PG 写入都是 `< 5ms` 的短事务，每次写入首句必带 Fencing SQL 校验 `lease_epoch`。
* **无内存挂起**：一旦进入 `WAITING`（等人工审批、等 `ask_question`、等 `swarm_wait`、等本地 `OFFLINE` 重连），**立刻释放 PG Lease 并退出当前 Run 协程**，Brain Pod 内存占用归零；事件到达时任意一台 Brain Pod 重新领租无缝续跑。

---

## 5. 上下文工程、前缀缓存保护与 85% 自动压缩

### 5.1 固定前缀 + 历史重建顺序（吃满 L3 Prompt KV Cache）
每次拼装 `ModelReq` 严格遵守不可变前缀顺序：
1. **不可变前缀区（每轮字节级完全一致，命中 70%+ 缓存折扣）**：
   * `System Prompt`（含 Bot 角色设定 `bots.profile_json` 与安全护栏）
   * **16 个固定核心工具完整 JSON Schema**（平铺放入，绝不随 `.mcp.json` 变动）
2. **动态上下文重建区（从 PG 读取，绝不依赖 Pod 本地内存）**：
   * 读取最新 1 条 `checkpoints(thread_id, seq)` 作为压缩摘要基线；
   * 顺序加载 `events(thread_id, seq > checkpoint.seq)`，**强制过滤 `WHERE status = 'COMMITTED'`**，彻底剔除 `FAILED`/`ABORTED` 脏步骤与残缺输出；
   * 跨 Bot `BOT_MESSAGE` 与工兵回报均已套上不可伪造来源信封 `[From <who> · <what> · HUMAN_ORIGIN|INFORMATION_ONLY]`；
   * 动态 `.mcp.json` / 远程 MCP 仅在尾部附极简提示“可用 `tools_search` 发现扩展工具”，绝不污染不可变前缀。

### 5.2 85% 窗口自动压缩与 `Checkpoint` 落盘（复用 `lyonex` `compact.go`）
* **触发条件**：当前上下文估算 Token 达到所选模型窗口的 **85%**（或用户手动触发 `POST /v1/threads/{tid}/compact`）。
* **安全边界**：只在“上一轮全部 `tool_calls` 均已收到对应 `tool_result`”的完整边界触发，绝不在半截工具调用中间截断。
* **落盘步骤**：
  1. 保留最近 N 轮（如最近 4 轮完整交互）原文不压缩，把更早历史送 `:8081` 生成结构化摘要（保留目标、已改文件清单、关键约束、未决事项与重要 `artifact_id`）；
  2. 在 1 笔带 Fencing 校验的 PG 短事务内写入新 `checkpoints(thread_id, last_compacted_seq, state_json)`；
  3. 原始 `events` 永远不删（供审计、前端历史回看和任意位点 `fork`）。

---

## 6. 250–500ms 后台 Swarm 合并唤醒与协议帧零 LLM 消化

* **为什么必须做合并唤醒**：如果 Primary Bot 派生了 4 个后台 Swarm 工兵，它们在 100ms 内先后结束，若每结束 1 个就唤醒一次父 Bot，会白烧 4 轮大模型推理。
* **Brain 侧实现机制**：
  1. 每个工兵终态在 PG 同事务写父 `control_inbox(kind='SYSTEM_EVENT', sender_kind='SWARM')`；
  2. 若父 `swarm_job` 仍有其他工兵在跑且父处于 `swarm_wait(wait_all=true)`，Brain 在 `claimOrResumeTurn` 阶段消化该 `SYSTEM_EVENT` 并更新计数，**保持 `TurnWaiting` 零 LLM 消耗**；
  3. 当全部工兵到达终态，或在非全等模式下收到首批终态事件时，`SwarmBatchCoalescer` 在 **`250–500ms` 滑动合并窗口**内把同一 `job_id` 的所有已完成工兵摘要 + `diff_artifact_id` 聚合成一条结构化回报，**只唤醒所属 Bot 执行 1 次 LLM 汇总**！
  4. 对于 `ACK`、`NACK`、`REPLY_SKIP` 等纯协议控制帧，一律在阶段 0 由 Go 代码直接消费更新状态，**永远不送进大模型**。

---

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

---

## 4. 云工作区懒启动无头浏览器（Chromium + Playwright · D3）

* **定位分工**：普通静态网页/文档/API 走控制面 `:8081` 的 **`web_fetch`**（100ms，不唤醒云容器）；需要 JS 动态渲染、前端点击自测、页面截图验收时，才使用云工作区内置无头浏览器。
* **零新增内核工具**：预装在云工作区 `BaseImage` 只读层，Agent 通过 `exec` 跑 Playwright 测试，或通过云端预配的本地 Playwright MCP（走 `ws-daemon mcp.proxy`）调用。
* **4 条必守资源与安全护栏**：
  1. **严禁开机常驻**：Chromium 单实例消耗 300–500 MiB，必须**按需懒启动、闲置 2–3 分钟自动杀进程释放内存**（适配 `radar-k3d` 10 GiB 余量）；
  2. **挂载 `/dev/shm`（256 MiB 内存卷）**：`K8sPodProvisioner` 模板强制挂载，避免默认 64 MiB 导致 Chromium Tab Crash；
  3. **网络与容器防崩**：出口受 `NetworkPolicy` 严禁访问内网与 `169.254.169.254`；保留只读 `/sys/devices/system/cpu/online` 防启动闪退；禁止覆写 `PLAYWRIGHT_BROWSERS_PATH`；
  4. **大产物直传 OSS**：页面截图与录屏直接经 `UploadGrant` 直传 OSS，脑层仅收 `artifact_id`。

---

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
| **控制面搜索与抓取 (2)** | `web_search`、`web_fetch` | **控制面 `:8081`（绝不进工作区）** | `WebSearchProvider` 接缝（V1 适配 Tavily/Brave/SearXNG）；`web_fetch` 强制 DNS 解析后拦私网/Metadata CIDR 防 SSRF + `<= 1 MiB` 脱敏裁剪 |
| **发现与编排 (3)** | `tools_search`、`tools_describe`、`codemode_exec` | Brain + `--role=codemode-worker` | 发现动态 MCP 并批量编排（纯确定性 JS + PG Journal 重放） |
| **交互与协同 (5)** | `ask_question`（仅主 Bot）、`swarm_spawn`、`swarm_wait`、`swarm_cancel`、`bot_dispatch` | Brain（纯 PG 同事务提交，免疫 `UNKNOWN`） | `bot_dispatch` 负责平级 Bot 委托/冷读进度/受控创建；`swarm_*` 管当前 Bot 背后短命工兵；**严禁 Bot 删持久化 Bot** |
| **云无头浏览器** | 预装 Chromium + Playwright（零新增内核工具） | 云工作区 `BaseImage`（懒启动） | `exec` 或本地 Playwright MCP，专责 JS 渲染与前端截图验收 |
| **坚决淘汰** | ❌ `todo`、本地 `memory`、`undo`/`redo`、`sandbox`、`hooks` | 不进内核 | 进度归 `bots.progress_json`，记忆/外部业务走远程 MCP |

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

---

# 07 · 真实部署拓扑、M1/M2 垂直编码切片与 6 项硬验收剧本

> 归属模块：`cmd/`、`deploy/helm/` · 对齐实测环境：[env-dev-test-deploy.md](../docs/env-dev-test-deploy.md) · 依赖总纲：[00-overview.md](./00-overview.md)

---

## 1. 单仓单 `go.mod` 目录结构（`github.com/king-ly01/lyonex` · Go 1.24）

```text
new_lyon/
├── cmd/
│   ├── lyon-core/            # 单二进制多角色 (--role=control|brain|codemode-worker|all)
│   ├── ws-daemon/            # 云端容器 & 本地工作区共用 (--mode=cloud|local --root <dir> | hold)
│   └── lyonex/               # V1 纯瘦 Go CLI (REST + 双平面 SSE，零 import 服务端重包)
├── api/
│   ├── openapi/v1.yaml       # 铁契约 1: REST + 双平面 SSE + Needs You + Admin Reconcile
│   └── proto/handsv1/        # 铁契约 3: Cloud & Local 统一双向流 Protobuf
├── pkg/redact/               # 共享脱敏库 (正则 + 熵值涂黑 [REDACTED])
├── internal/
│   ├── cli/  ui/  i18n/      # 改造复用现有 lyonex 纯远程交互界面
│   ├── core/                 # 五级内核 / Turn状态机 / Supervisor / stalled守卫 / UnknownReconciler / 平级Bot&Swarm
│   ├── seams/                # 11 大接缝 Go interface
│   ├── middleware/           # 2 条洋葱中间件链 (含工兵 Fail-Closed / __git_meta__ 锁 / SpillPolicy)
│   ├── gateway/              # 控制面 :8080 REST/双平面SSE / :8081 内网AI+WebSearch / :9090 Tunnel / :9091 Relay
│   ├── codemode/             # --role=codemode-worker (goja + stdin/stdout JSON-RPC + PG Journal 重放)
│   └── plugins/
│       ├── store/pg/         # pgx/v5 + sqlc (0001+0002) + 双角色 RLS + AuditSink
│       ├── cache/redis/      # go-redis 路由、跨机取消、15m 实时流与热目录
│       ├── artifact/s3/      # OSS / MinIO 限定前缀预签名直传与只读 Skill
│       ├── provisioner/k8s/  # client-go 双 UID + dind-rootless + /dev/shm 256Mi Pod 编排
│       ├── provisioner/incus/# incus/v6 代码与单测（生产主力，测试机未装 Incus 不实测）
│       ├── exechost/tunnel/  # 反向 gRPC 网关 + TunnelRelay + LocalDaemonRegistry
│       ├── auth/default/     # APIKey/JWT + HUMAN_ORIGIN 防自越权
│       ├── llm/openai/       # 复用现有 internal/model SSE / 重试 / 三态熔断
│       ├── mcp/              # 复用现有 internal/mcp 远程/本地代理
│       └── websearch/        # 控制面侧 WebSearchProvider (Tavily/Brave/SearXNG + DNS SSRF 拦截)
├── migrations/
│   ├── 0001_init.sql         # 16 张核心内核表 + 双角色 PG RLS
│   └── 0002_bots_swarm_inbox.sql # 6 张 Grok Bot 编排增量表
└── deploy/helm/              # values-k3d.yaml / values-prod.yaml (+ .gitignore values-k3d-local.yaml)
```

---

## 2. 真实开发 / 测试 / 部署环境约束（对齐 `100.99.32.117`）

* **本机开发**：`/home/ap_14292/new_lyon`（Linux `amd64`，Go `1.24.13`），跑 `gofmt`、`go vet ./...`、`go test -race ./...`。
* **测试部署机**：`linyang@100.99.32.117:/home/linyang/lyon_go`（20 核 / 30 GiB RAM，剩余约 **10 GiB**；已装 `go 1.24.3`、`docker 29.5.3`、`k3d`、`kubectl`、`helm`、`psql`；**未装 `incus`**）。
* **集群隔离策略**：复用现有 3 节点 `radar-k3d`（HTTP Ingress `127.0.0.1:18240 -> 80`，StorageClass `local-path`），新建独立 **`lyon-core` namespace**。

### 2.1 `lyon-core` Namespace 组件清单与防崩护栏
1. **有状态底座**：PostgreSQL（初始化 `app_user` 受 RLS 约束 + `brain_worker` 调度角色）、Redis（不持久化）、MinIO。
2. **`control-plane` Deployment**（`--role=control`，`replicas: 2`）：
   * `:8080` REST / 双平面 SSE / 文件网关（挂 Ingress）；
   * `:8081` ClusterIP 内网 AI Gateway & WebSearch/Fetch（**全集群唯一注入 LLM/搜索 Secret 的组件**）；
   * `:9090` `WorkspaceTunnel` gRPC 入口（供云端与本地 `ws-daemon` 反向连入）；
   * `:9091` Headless Service `TunnelRelay`（跨 Control Plane 副本透明转发隧道帧）。
3. **`brain` Deployment**（`--role=brain`，`replicas: 3`，**零 LLM/搜索密钥注入**，`terminationGracePeriodSeconds: 45`）：按需拉起 `--role=codemode-worker`（单 Pod 并发 `<= 4`）。
4. **云工作区 Pod 模板（`K8sPodProvisioner`）**：
   * 主容器双 UID 隔离（`ws-daemon` 跑独立系统 UID `lyon-daemon`，用户命令降权跑 `workspace` UID）；
   * `docker:27-dind-rootless` Sidecar（`seccompProfile: Unconfined` + `/dev/fuse`，共享 `/var/run/dind` socket）；
   * `BaseImage` 只读层预装懒启动 Chromium + Playwright（闲置 2–3 分钟自动退出释放 300–500 MiB）；
   * 强制挂载 **`/dev/shm`（`emptyDir`, `medium: Memory`, `sizeLimit: 256Mi`）** 防 Chromium 崩溃；
   * 保留只读 **`/sys/devices/system/cpu/online`** 防 TCMalloc/Chromium 闪退；若重定向 `npm`/`pip` 缓存，**严禁覆写 `GOMODCACHE`、`PLAYWRIGHT_BROWSERS_PATH`、`XDG_CACHE_HOME`**。

### 2.2 标准发布流（零明文密钥入库）
```sh
# 1. 本机自检并增量同步到测试机
gofmt -l . && go vet ./... && go test -race ./...
rsync -az --exclude='.git' --exclude='values-k3d-local.yaml' ./ linyang@100.99.32.117:/home/linyang/lyon_go/

# 2. 远程构建镜像并导入 radar-k3d
docker build -f deploy/Dockerfile.core -t lyon-core:dev .
docker build -f deploy/Dockerfile.workspace -t lyon-workspace:dev .
k3d image import -c radar-k3d lyon-core:dev lyon-workspace:dev

# 3. Helm 部署（测试 API Key / JWT / 上游 LLM 与搜索密钥全放 .gitignore 的 values-k3d-local.yaml）
helm upgrade --install lyon-core ./deploy/helm -n lyon-core --create-namespace \
  -f deploy/helm/values-k3d.yaml -f deploy/helm/values-k3d-local.yaml
```

---

## 3. V1 两里程碑垂直编码切片（借鉴 `pi` Slice 模式）

### Milestone 1：内核底座 + 双执行面单 Bot 闭环（覆盖硬验收 1–5）
| 切片 | 目标模块 | 交付与验证门禁 |
| :---: | :--- | :--- |
| **S1** | 铁契约落仓（`migrations/0001_init.sql` + `handsv1` proto + `internal/seams/`） | `sqlc` 生成通过、PG 双角色 RLS 单测证明越权查不到行、`protoc` 编译通过 |
| **S2** | `ws-daemon` 双模式（`--mode=cloud\|local`、`os.Root`、`fs.*`+`patch.go`、`keptPty`、`QueryStep`） | 本机集成测试通过断连 `output_offset` 续看、`../` 逃逸拦截、精准 PGID 强杀 |
| **S3** | Control Plane（`:8080` REST/SSE、`:8081` AI Gateway + `web_search/fetch` SSRF 拦截、`:9090/:9091 TunnelRelay`） | 2 副本跨节点 `TunnelRelay` 单测全绿、`web_fetch` 拦截私网/Metadata CIDR 单测全绿 |
| **S4** | Brain 内核（Lease/Fencing、`Turn` 状态机、`RunnerSupervisor` + `stalled` 守卫、2 条洋葱链、`UNKNOWN` 8 次核账、MinIO `SpillPolicy`） | 强杀 Brain 模拟测试证明非幂等写零重跑、进入 `UNKNOWN` 且可 `reconcile` 解锁 |
| **S5** | 无状态 Codemode（`--role=codemode-worker` `goja` + `stdin/stdout` JSON-RPC + PG Journal 重放） | 单测验证 `call_seq=1..2` 命中 PG 重放零重跑、死循环 5s 被 OS `SIGKILL` 不伤 Brain |
| **S6** | `K8sPodProvisioner` + `lyonex` 瘦 CLI（默认 `--local .` + `/cloud wake`）+ `radar-k3d` 部署 | **在 `100.99.32.117` 实测通过硬验收 1–5** |

### Milestone 2：Grok Bot 编排闭环（覆盖硬验收 6 + `I1–I10`）
| 切片 | 目标模块 | 交付与验证门禁 |
| :---: | :--- | :--- |
| **S7** | `migrations/0002_bots_swarm_inbox.sql` + 平级 `bots` + `session_feed` 行锁保序双平面 SSE | 并发压力单测证明 `feed_seq` 零跳号、平级 Bot 仅人类可删 |
| **S8** | `workspace_mounts` + `WorktreeReq`（`__git_meta__` 锁）+ 异步 `swarm_spawn/wait/cancel` + 250ms 合并唤醒 | 2 工兵同容器 `.worktrees/` 并行零锁冲突、非 Git 目录自动降级 `BORROWED_RO` |
| **S9** | `bot_dispatch`（AB-BA 序锁 + 防伪来源信封）+ 统一 "Needs You" 收件箱 + 5 态销毁兼容 `UNKNOWN` | **假模型全场景硬不变量测试套 `I1–I10` 100% 通过** |
| **S10** | `lyonex` CLI 补齐 `/bot`、`/swarm`、`/inbox` 与双平面状态栏 + `radar-k3d` 联调 | **在 `100.99.32.117` 实测通过硬验收 6** |

---

## 4. `radar-k3d`（`100.99.32.117`）6 项硬验收剧本

在 `lyon-core` namespace 拉起 **PG + Redis + MinIO + 2 副本 Control Plane + 3 副本 Brain**，用 `lyonex` CLI 实测通过全部 6 项：

1. **硬验收 1 — 跨副本秒取消 + `TunnelRelay` 转发**：长命令跑在 Brain #1、隧道连在 CP #1，向 CP #2 发 `CANCEL` → `<200ms` 精准强杀该 `(thread_id, step_id)` 进程组且不误伤同容器其他工兵，新 Turn `serial+1` 无旧输出串台。
2. **硬验收 2 — 强杀 Brain Pod + D5 `UNKNOWN` 管理员核账**：非幂等写刚写 `PENDING` 瞬间 `kubectl delete pod --force` → Brain #2 接管标 `UNKNOWN` 并向 `user_inbox_items` 落核账条目；管理员执行 `reconcile` 提交证据后原子解锁。
3. **硬验收 3 — 断网 `keptPty` 续看 + `SpillPolicy` 直传 MinIO**：重启隧道 Pod 期间云工作区长编译不断，重连按 `output_offset` 补齐；>64 KiB 大日志直传 MinIO 绕过 Brain，`lyonex` 凭预签名完整下载。
4. **硬验收 4 — Codemode 跨 Pod 强杀无状态重放**：5 步 Codemode 脚本在 `call_seq=3` 时强杀 Brain #1 → Brain #2 起新 `codemode-worker` 重放，前 2 步命中 PG Journal 零重跑、JS 变量 100% 复原并跑完第 3~5 步；恶意死循环 5s 内被 OS `SIGKILL` 强杀不伤 Brain 主进程。
5. **硬验收 5 — 默认本地 + 按需云端双执行面与安全护栏**：`lyonex --local ./demo` 自动拉起本机 `ws-daemon --mode=local` 反向连入，验证本机零 LLM Key、`../` 逃逸被 `os.Root` 拦截、高危 `exec` 进 Needs You 审批、断连置 `OFFLINE`；再执行 `/cloud wake` 拉起云端沙箱完成 Docker 构建与产物回传。
6. **硬验收 6 — 平级 Bot / 异步 Swarm Worktree 并行 + 5 态销毁 + `I1–I10`**：Primary Bot 委托平级专职 Bot 并拉起 2 个后台 Swarm 工兵在同容器 `.worktrees/` 并行改码无 `.git/index.lock` 冲突，完成后 250ms 合并唤醒并经 `/swarm merge` 审阅合并；验证后台工兵命中 `Ask` 走 Fail-Closed、来源信封转义仿写注入、删除带 `UNKNOWN` 步骤的 Bot 进入 `QUARANTINED_UNKNOWN` 保留核账索引直至解锁后清理，且假模型不变量测试套 `I1–I10` 全绿。

---
