# ADR-0008: DSH Bundle 单 Bot 能力隔离与 MCP 清单白名单公开 DTO

- **状态**：Accepted
- **日期**：2026-12-27

## 背景
在多 Bot 与多租户场景下，插件/Skills/MCP 一旦按全局混装，会出现单个 Bot 能力污染与重复注册问题；同时审计发现 `/v1/mcp/servers` 直接序列化完整内部 `seams.MCPServer`（仅脱敏 `secret_ref`），若存在带私有 HTTP Header 的 `GLOBAL` MCP，其他账号打开 Vault 或 Knowledge 时会收到原始 Header。

## 决策
1. **公共能力库 + 单 Bot 独立挂载（DSH Bundle 模型）**：Skills、MCP 与插件包统一归档于账户/公共库，每个 Bot 通过 `/v1/bots/{bid}/bundles` 维护独立开关、禁用工具集、工具权限（`ALLOW`/`ASK`/`DENY`）与 `placement` 覆盖，零重复拷贝。
2. **权限读写对称**：`GET /v1/bots/{bid}/bundles` 必须完整投影持久化的 `tool_permissions`（无规则时显式 `{}`）与 `placement`，`PUT` 保留无关绑定字段并支持空映射清空单条或全部规则。
3. **MCP 清单严格白名单公开 DTO（P0 安全红线）**：`handleListMCPServers` 仅输出受控公开字段（身份、状态、placement、工具缓存、脱敏提示与布尔 `has_credentials`），严禁向任何调用方（含所有者与跨账号 `GLOBAL` 读）透出原始 HTTP Headers、含密命令参数或原始 `secret_ref`；HTTP Headers 在入库层加密保护。
4. **中文与匿名资源唯一标识**：Provider 创建与 `SKILL.md` 上传自动分配唯一 ID/slug，禁止中文名折叠为共享 `custom`/`custom-skill` 导致静默覆盖或旧密钥串用新端点。

## 护栏
- `runtime/internal/gateway/journey_reliability_test.go` 强制使用合成凭据标记校验 Owner 与跨账号 `GLOBAL` 列表零 Header 泄露。
- 任何客户端（Vault/Knowledge/Permissions）仅消费公开 DTO 的 `has_credentials` 与 `secret_hint`。
