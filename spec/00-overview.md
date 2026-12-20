# `lyon-core` 企业级 Workspace Agent Runtime 架构总纲（Go 方案 · v4.3 / v6 定稿）

> **版本**：v4.3（Grok Bot 适配与 Multi-Module Monorepo 定稿，详参 [grok-bot-adaptation-plan-v6.md](../docs/grok-bot-adaptation-plan-v6.md)） · **更新日期**：2026-12-20  
> **目标仓库**：Go 1.24 **Multi-Module Monorepo**（`runtime/` `github.com/king-ly01/lyon-core` + `harness/` `github.com/king-ly01/lyonex` + `contracts/v1/`，专用分支 `feat/grok-bot-runtime`，预留 `git subtree split` 分推发布）  
> **部署基线**：生产 K8s（`K8sPod` + `Incus`）· 测试机 `linyang@100.99.32.117` 现有 3 节点 `radar-k3d`（独立 `lyon-core` namespace）  
> **产品定位**：面向**纯个人场景（单级 `user_id` 强隔离）**，最终产品形态对齐 **Grok Bot（账号级常驻 Primary Bot + 按目录隔离 Project Thread + 后台 Swarm 工兵 + 统一 "Needs You" 收件箱 + 全局记忆/技能 + 定时 Routine & 离线 Webhook + 默认云/显式本地双执行面）**；通过 5 模块纯瘦分栏 TUI + Headless CLI (`lyonex`) 验收，未来任意 Web/App/IM 前端遵守 `/v1` 协议即插即用。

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
| **D16** | v4.3 Grok Bot 适配与 Monorepo | 采用 `runtime/` + `harness/` + `contracts/v1/` 双模块 Monorepo（编译期禁止跨内部包引用）；`bots` 与共享云电脑升格为账号级（`user_id`），常驻 Primary Bot 不可直删、按本地目录挂独立 `Project Thread`（`workspace_binding_key`）、`bots.hidden` 软隐藏、`GET /v1/events` 账号级看板、Turn 显式 `target_workspace_id`；`lyonex` 升级为 5 模块分栏 TUI（左 Bot 侧边栏 + 右富 Markdown + `Ctrl+I` 抽屉 + Headless）；3 档确认 + `--yolo` 边界；多源真实搜索降级 + `view_image` + `agent-browser` + 定时 Routine & Webhook 推送（[v6 方案](../docs/grok-bot-adaptation-plan-v6.md)） |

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
