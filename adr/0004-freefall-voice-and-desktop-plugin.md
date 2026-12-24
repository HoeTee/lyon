# ADR-0004: `lyon/freefall` Go 插件与 `/freefall` 语音/桌面桥接设计

- **状态**：Accepted
- **日期**：2026-12-24

## 背景
当前 `new_lyon` 远端仓库缺少语音输入与桌面控制能力（仅 `lyon-business@53ce674` 有纯 Go Voice 2.0 与自研轻量 Lyonfall）。需要接入开源 `walidboulanouar/freefall`（MIT，原生支持 `freefall serve` WS、`freefall mcp` 与本地语音/控屏安全闸门），同时保证麦克风与桌面操控留在用户本机且不污染模型上下文。

## 决策
1. 以标准官方 **Go 插件** 形式交付 `plugins/freefall/`（`id: lyon/freefall`，`provides: ["lyon/freefall@v1"]`），作为全部 Go 插件的黄金样板。
2. 通过插件清单声明人类指令 **`/freefall`（短别名 `/ff`，`route: LOCAL_BRIDGE`）**，支持：`status`、`live`（全双工免提听写 + 口令触发 `STEER`/`stop`）、`mode [dry-run|background|drive|guide]`（`drive` 强制经 Brain 二次确认）、`observe`、`run <task>`、`connect [ws://...]`、`stop`（急停）、`doctor`。
3. **听写与控屏解耦**：
   - 用户仅使用 Freefall 语音输入（`exposeTools: false`）时，**不向模型暴露任何额外工具**，转写文本直接作为 `/v1` 输入提交；
   - 仅当开启桌面操控且本机 Freefall 在线时，Cordis 才将 `lyon__freefall__observe`、`run_task`、`act`、`stop` 纳入该用户的当步工具快照。
4. 与 `lyon-business` 纯 Go `/voice` 2.0 互补：本机未装 Freefall 时仍可用纯 Go 本地语音输入。

## 护栏
- 端到端测试必须同时验证 `exposeTools: true`（桌面工具受控暴露、热升级排空、卸载自动移除）与 `exposeTools: false`（`/freefall` 可用但模型工具零新增）。
