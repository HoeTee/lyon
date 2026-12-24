# ADR-0006: 文件夹划界、硬门禁驱动与真实环境验证的多 Agent 研发流程

- **状态**：Accepted
- **日期**：2026-12-24

## 背景
前期巨型单会话（195 轮、8.5 MB）跨多模块混改，容易出现上下文漂移、模块膨胀与规则靠口头反复纠偏的问题。参考 Grok Android 团队的工程实践（*Bringing order to agents: 6,806 PRs in a month*）与本机已装 Shipwright 的 `shipwright-no-prose` / `shipwright-swarm` 理念，需要建立更清晰、免人工瓶颈的研发秩序。

## 决策
1. **按文件夹划界 + 临时 `git worktree` 并行**：仓库划分为 5 个目录责任区（`contracts/+sdk/`、`platform/`、`plugins/*`、`harness/`、`deploy/+scripts/`）；多 Agent 并行时各自在独立 worktree 中开发，禁止越界修改他区目录；公共契约冻结后上下游完全并行。
2. **规则编码进门禁，不堆长篇散文**：将目录越界检查、手脑分离检查、工具纯净检查、Parity 校验与 Go 插件包纯净检查全部固化进自动化门禁脚本与测试；清理仓库历史冗余规划文档，仅保留 `DESIGN.md`、`adr/` 与活的运维/使用手册。
3. **坏样例清零**：发现反模式时同步清除仓库内旧范例并新增阻断测试，保持 `plugins/freefall/` 等黄金样板清晰可读。
4. **真实环境闭环验证**：TS↔Go 集成测试必须真实编译并拉起 Go 插件二进制；CLI 对齐必须覆盖真实终端交互；容量与回收必须在 `100.99.32.117` 实机验证。
5. **本项目特例授权**：经项目负责人显式授权，本项目内当硬门禁测试与独立 AI Review 全部通过时允许自动合并 PR，不阻塞在逐个 PR 人工审批上（不修改全局 Shipwright 规则）。

## 护栏
- 不强行迁移构建系统到 Bazel，复用 Go 多 `go.mod` + pnpm workspace + `scripts/verify-guardrails.sh` 即可达到同等边界约束。
