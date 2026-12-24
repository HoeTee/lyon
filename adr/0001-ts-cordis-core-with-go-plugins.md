# ADR-0001: 平台核心采用 TypeScript + `@deepseek-ai/cordis`，业务插件全部采用 Go 独立进程

- **状态**：Accepted
- **日期**：2026-12-24

## 背景
Lyon 需要完整产品级的模块热插拔、依赖传播、LIFO 自动清理栈、多租户作用域隔离与在途调用零中断热升级，同时已有大量 Go 基础设施与业务资产（`runtime/`、`harness/`、`ws-daemon`、`sdk/`）。

## 决策
1. **平台核心（`platform/`）**：使用 **TypeScript（Node 24+）** 并直接引入 MIT 协议的 **`@deepseek-ai/cordis`** 作为微内核，负责 `/v1` 网关、多租户作用域、Go 插件加载器、agent 循环、状态机、每步工具快照与溯源。
2. **业务插件（`plugins/*`）**：**全部使用 Go 编写**，每个插件为独立进程，基于纯标准库的 `sdk/pluginv1`（NDJSON JSON-RPC 2.0 over stdio/UDS）映射为一个 Cordis Fiber，支持握手校验、依赖门控、在途排空热升级与卸载回收。
3. **端侧独立程序**：`lyonbruv` CLI 与 `ws-daemon` 保持为独立 Go 二进制，不走服务端插件形态。
4. **插件包纯净规则**：插件包仅包含清单与静态编译产物，严禁打入 `GOCACHE` / `GOMODCACHE` 或构建机路径。

## 否决的方案与原因
- **Go 官方 `plugin.Open`**：静态编译语言不支持进程内动态卸载代码，旧代码永久滞留内存，且 ABI/Go 版本绑定苛刻、不支持 Windows。
- **Java / JVM `ClassLoader`**：空载内存高（500 MB–1.5 GB，挤压单机 100 云电脑预算）、易发 Metaspace 泄露、无现成 Cordis 且与现有 Go/TS 资产零复用。
- **在 Brain 主进程内嵌 V8 / goja**：单插件异常或 OOM 可能拖垮主进程。
- **复制 DSH 业务包**：只借鉴 DSH 的设计思想，使用 `@deepseek-ai/cordis` 内核库，业务自研以匹配多租户云端场景。

## 后果与护栏
- 跨语言调用存在本机毫秒级 IPC 边界，因此通过 `sdk/pluginv1.Server` 统一封装协议，业务插件只写强类型 handler。
- `platform/` 端到端测试必须真实编译并拉起 Go 插件二进制验证热装、排空热升级与卸载回收。
