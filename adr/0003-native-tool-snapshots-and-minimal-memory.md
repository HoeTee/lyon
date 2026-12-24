# ADR-0003: Cordis 每步原生工具快照、淘汰 `plugin_invoke` 与极简基础记忆

- **状态**：Accepted
- **日期**：2026-12-24

## 背景
早期实现通过 `tools_search → tools_describe → plugin_invoke` 三步泛化间接调用插件，既反复浪费上下文，又让模型在插件依赖断开后仍尝试调用导致报错并丢失 Cordis 可追溯性；同时早期草稿计划引入重型三路融合 + 向量数据库 + 后台整理记忆引擎，带来不必要的模型依赖与复杂度。

## 决策
1. **严格区分模型工具（Tools）与人类 `/` 指令**：`/` 指令给人用，绝不进入模型 Tool Schema。
2. **精简内置基础工具**：模型侧基础工具以 `king-ly01/lyon-business@53ce674` 的 **27 个实用基础工具**为基准（含轻量 `remember`/`recall_memory` 与文件搜索工具），**不新建重型向量记忆库引擎，不引入额外 Embedding 模型**。
3. **每步不可变工具快照（参考 DSH）**：
   - 彻底淘汰 `tools_search`、`tools_describe`、`plugin_invoke`；
   - 每步调用模型前按当前 Cordis 作用域、依赖运行状态与权限生成不可变 `ToolSnapshot`；依赖未满足或已卸载的工具不出现；
   - 内置工具固定在前、插件工具按 `命名空间__插件__工具` 排序在后以稳定 Prompt Cache；
   - 工具多的插件支持 `tool_loading: on-demand`，多步处理支持程序化调用；
   - 每次调用写入完整溯源记录（`snapshot_id`、`fiber_uid`、`plugin_id/version/sha256`、`realm`、`policy_applied`、`caller_chain`、`args_digest`、`result_digest`）。

## 护栏
- `platform/` 单元测试强断言默认 `ToolSnapshot` 精确包含 27 个基础工具，且禁止出现 `plugin_invoke`、`tools_search`、`tools_describe`。
