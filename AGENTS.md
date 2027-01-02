# Lyon Agent Standing Rulings (`AGENTS.md`)

> 1 页常驻铁律。凡是能由代码/测试强制的规则已全部写入 `scripts/verify-guardrails.sh`；详见 [DESIGN.md](./DESIGN.md) 与 [adr/](./adr/README.md)。

## 1. 三端解耦红线（手脑分离）
- **Harness（`harness/`、`clients/`）**：只负责 UI、输入与本机外设桥接（`/voice`、`/freefall`）；绝不存明文 LLM Key、绝不建本地权威状态、绝不 import `runtime/internal/*`、绝不直接执行 raw `git`。
- **Brain（`platform/`，TS + `@deepseek-ai/cordis`）**：唯一会话、任务、`Lease + LeaseEpoch`、`EffectSandwich`、工具快照、审批与审计权威。
- **Hands（`ws-daemon`，Go）**：唯一接触文件、Git、Shell、沙箱的执行面。

## 2. 文件夹责任区（单 PR 严禁越界）
| Zone | 允许修改目录 |
| :--- | :--- |
| `docs` | `DESIGN.md`、`adr/`、`docs/`、`README.md`、`AGENTS.md`、`.gitignore`、`scripts/verify-guardrails.sh`、`.github/workflows/` |
| `contracts` | `contracts/v1/`、`sdk/` |
| `platform` | `platform/`、`.gitignore` |
| `plugins` | `plugins/<name>/`（每个插件独立子目录与 `go.mod`，包内严禁夹带 `GOCACHE`） |
| `harness` | `harness/` |
| `web` | `clients/lyon-bruv/web/` |
| `desktop` | `clients/lyon-bruv/desktop/`（Tauri v2，Windows CI 执行 Cargo 检查与测试） |
| `ops` | `runtime/`、`scripts/`、`deploy/` |
| `qa` | `.shipwright/e2e/`、`.shipwright/formal/`、`.agents/skills/verify-lyon/`（Holdout，普通功能与修复 PR 只读；删除 `.shipwright/` 零影响） |

## 3. 核心架构铁律
1. **平台核心 TS + `@deepseek-ai/cordis`，所有业务插件用 Go 独立进程（`sdk/pluginv1`）**；端侧 `lyonbruv` 与 `ws-daemon` 保留 Go（ADR-0001）。
2. **工具 ≠ `/` 指令**：模型内置工具沿用 `king-ly01/lyon-business@53ce674` 的 27 个基础工具（轻量 `remember`/`recall_memory`，不建重型向量记忆引擎），彻底淘汰 `tools_search`/`tools_describe`/`plugin_invoke`；CLI 只对齐 `lyon-business` `/` 指令 + `/freefall`（ADR-0002、0003、0004）。
3. **保留 `Lease + LeaseEpoch` 围栏令牌**，云电脑冷启动 + 只读不唤醒 + DSec 越权防护（ADR-0005）。
4. **坏样例清零 + 真环境闭环验证**：发现反模式必须清掉旧示例并补测试；Go 插件测试必须真实编译并拉起子进程（ADR-0006）。
5. **敏感信息绝不入库/入日志**：任何 Token、API Key、代理节点凭据仅引用路径，严禁写入代码、文档、PR 描述或证据文件。
6. 架构/协议/Schema 变更必须同步更新 `DESIGN.md` 并新增或更新对应 `adr/NNNN-*.md`。
7. 无哈希 `public/*.js`（如 AudioWorklet）修改消息协议时必须升版本号破缓存，并保持向后兼容。

## 4. 合并前必跑门禁
```bash
bash scripts/verify-guardrails.sh --zone <zone> --base hoetee/feat/grok-bot-runtime
```
