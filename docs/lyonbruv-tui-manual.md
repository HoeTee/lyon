# `lyonbruv` TUI 使用手册

`lyonbruv` 是 Lyon 平台的开发者终端客户端（CLI / 全屏 TUI）。所有模型与搜索凭据均托管在服务端 Control Plane，本机仅保存登录令牌与界面偏好至 `~/.config/lyonbruv/config.json`（权限 `0600`），绝不落盘任何 LLM 或 WebSearch API Key。

---

## 1. 快速启动与会话管理

### 1.1 启动与会话恢复（CLI）

```bash
# 1. 开启一个干净的新会话（未登录时在全屏终端自动弹出登录门禁）
lyonbruv

# 2. 恢复当前工作目录最近一次会话（记录于 ~/.config/lyonbruv/sessions.json）
lyonbruv -c
# 等价完整参数：lyonbruv --continue

# 3. 打开交互式历史会话选择器，或按 ID 直接恢复指定会话
lyonbruv -r
lyonbruv -r <session_id>
# 等价完整参数：lyonbruv --resume [session_id]

# 4. 查看或删除历史会话
lyonbruv sessions
lyonbruv sessions rm <session_id>
```

常用启动参数（可与上述命令组合）：

| 参数 | 说明 | 默认值 |
| :--- | :--- | :--- |
| `--local [dir]` | 挂载本地工作目录并优先本地执行（默认 `.`） | 自动检测 `ws-daemon` |
| `--cloud` | 纯云端电脑模式启动，并自动唤醒云端工作区 | 否（默认 `AUTO`） |
| `--model <id>` | 覆盖本次会话的模型 ID | 账号默认模型 |
| `--repo <owner/repo>` | 启动时自动向工作区挂载指定 Git 仓库 | 无 |
| `--runtime-url <url>` | 临时指定 Control Plane 地址（支持公网 HTTPS） | `config.json` 中的 `runtime_url` |
| `--inline` | 使用行式 REPL 而非全屏 AltScreen TUI | 否 |

> 提示：裸运行 `lyonbruv` 永远创建干净的新会话；需要继续上次对话时请使用 `lyonbruv -c` 或 `lyonbruv -r`。

### 1.2 TUI 内会话与退出指令

| 斜杠命令 | 别名 | 作用 |
| :--- | :--- | :--- |
| `/new` | `/clear` | 在 TUI 内立即开启干净的新会话，同时自动重置当前线程的自动批准状态 |
| `/resume [session_id]` | — | 不带参数弹出历史会话列表并展示**会话开头片段预览**，便于快速辨认对话；选中后按 `Enter` 恢复完整历史；带 ID 直接恢复 |
| `/compact` | — | 压缩当前线程上下文 |
| `/copy` | — | 通过 OSC-52 将最新一条助手回复复制到系统剪贴板 |
| `/logout` | — | **吊销当前设备令牌、停止所有本机后台 `ws-daemon`**、清除本地 `user_api_key` 并退出 |
| `/quit` | `/exit` | 退出 `lyonbruv` TUI（保留登录状态，下次可直接启动） |

---

## 2. 核心快捷键速查表

### 2.1 全局与导航快捷键

| 快捷键 | 作用域 | 作用 |
| :--- | :--- | :--- |
| `Ctrl+B` | 全局（非弹窗） | 展开/收起左侧 Bot 侧栏（终端宽度 `≥ 96` 列切分左右栏；`< 96` 列弹出底部浮动选择面板） |
| `Tab` | 输入框 / 侧栏 / 表单 | 输入 `/` 开头时补全命令；侧栏展开时在**输入框与侧栏**之间切换焦点；表单弹窗内切换输入项 |
| `Ctrl+N` | 全局（非弹窗） | 打开「新建独立 Bot」弹窗（聚焦侧栏时按 `n` 效果相同） |
| `Ctrl+Y` | 全局（非弹窗） | 打开/关闭 **Needs You** 待办审批与提问抽屉（对应 `/inbox`） |
| `Shift+Tab` | 全局（非弹窗） | 切换**当前线程级**自动批准开关（对应 `/permissions`，详见第 5.3 节） |
| `Shift+Enter` | 输入框 | 输入框内插入换行（亦支持 `Ctrl+J`、`Alt+Enter`，输入框最多自动增高至 5 行） |
| `Esc` | 全局 | 关闭当前弹窗/抽屉、取消 `/` 补全菜单、从侧栏返回输入框，或退出只读围观模式返回当前 Bot |
| `Ctrl+C` | 全局 | 逐级取消：优先关闭弹窗 → 若当前轮次运行中则立即中断（向服务端发 `CANCEL`）→ 收起浮层 → 清空输入框 → 退出 TUI |
| `Ctrl+O` | 全局（非弹窗） | 展开/折叠对话流中的工具调用入参和输出详情 |

### 2.2 滚动、编辑与插话

| 快捷键 / 操作 | 作用 |
| :--- | :--- |
| `Enter`（轮次运行中） | 在输入框发送非 `/` 文本时，直接向当前运行中的轮次实时插话（Steer），于下一步边界生效 |
| `PgUp` / `PgDown` / `Alt+↑` / `Alt+↓` / 鼠标滚轮 | 上下滚动对话视口（侧栏内滚轮用于移动侧栏高亮项） |
| `End` | 立即回到底部并恢复自动跟随输出 |
| `Shift+拖选` | 在支持鼠标捕获的终端（如 Windows Terminal、iTerm2）中直接框选复制文本 |
| `Ctrl+A` / `Ctrl+E`、`Ctrl+W`、`Ctrl+U` / `Ctrl+K`、`Ctrl+Z` / `Alt+Z` | 输入框行首/行尾跳转、删除前词、清至行首/行尾、撤销/重做 |

---

## 3. 多 Bot 协同：创建、切换、查看 Thread 详情与删除

Lyon 允许在同一会话中并行运行多个独立 Bot（每个 Bot 拥有独立主线程、模型配置与记忆）。你既可以用自然语言让主 Bot 自动派发多个协作 Bot 并行调研/编码（完成后主 Bot 会自动汇总结果），也可以手动创建、切换、围观与清理 Bot。

### 3.1 `Ctrl+B` 侧栏操作指南

按 `Ctrl+B` 展开左侧栏（宽屏自动聚焦侧栏，也可随时按 `Tab` 在侧栏与输入框间切焦点）。侧栏按紧急度固定排序：

1. **`★ Lyon Bruv`（主 Bot，永久置顶且受保护）**
2. `⚑ blocked`（有待你审批/回答的条目）
3. `working`（正在执行的 Bot）
4. `● done 未读`（后台刚完成、尚未切换查看的 Bot）
5. `○ idle`（空闲 Bot）
6. 其下挂载各 Bot 正在运行或已完成的 Swarm 子工兵、`+ 新建 Bot (Ctrl+N)` 以及 `⚑ Needs You (N)`。

侧栏聚焦时的核心键位：

| 键位 | 作用 |
| :--- | :--- |
| `↑` / `↓`（或 `k` / `j`） | 上下移动选中目标 Bot、Swarm 工兵或功能入口 |
| `Enter`（或鼠标单击） | **切换至选中 Bot 并加载其完整历史**，焦点回到输入框；若选中 Swarm 工兵，则进入只读围观视图 |
| `v` | **围观 / 查看选中 Bot 的 Thread 详情**（查看该 Bot 的线程上下文与实时执行明细，按 `Esc` 返回原 Bot） |
| `d` | **删除选中的非主 Bot（带二次确认）**：首次按 `d` 提示确认，再次确认后触发删除；如删除的是当前激活 Bot，将自动回退到主 Bot |
| `n` | 快速打开「新建独立 Bot」弹窗（填入 `@名称` 与可选人设，按 `Tab` 切换字段、`Enter` 创建） |
| `Esc` | 将焦点退回右侧输入框（或按 `Ctrl+B` 收起侧栏） |

> **主 Bot 保护规则**：标有 `★` 的主 Bot **`★ Lyon Bruv`** 始终置顶并受保护，**不允许删除**（按 `d` 或执行 `/bot rm` 均会被拒绝）。删除非主 Bot 属于不可逆操作，会触发该 Bot 移除，请通过二次确认核对后再执行。

### 3.2 `/bot` 斜杠命令与 CLI 对应命令

在 TUI 输入框中可直接执行（别名 `/bots`）：

| 命令 | 用途 |
| :--- | :--- |
| `/bot` | 打开 Bot 交互选择器（含 `+ 新建 Bot` 与所有 Bot 列表） |
| `/bot list` | 列出当前会话所有 Bot 的 slug、ID、Thread ID、运行状态与活跃 Swarm 数 |
| `/bot new <slug> [prompt]` | 新建独立 Bot，可选附带人设或职责说明 |
| `/bot use <slug\|bot_id>` | 切换当前激活 Bot 并加载该 Bot 的完整主线程历史 |
| `/bot rm <slug\|bot_id>` | 移除指定非主 Bot（主 Bot 受保护不可删除） |
| `/bot progress <slug\|bot_id>` | 查看指定 Bot 的最新状态与进度摘要 |
| `/bot primary <slug>` | 将指定 Bot 设为新的主 Bot |
| `/bot hide\|unhide <slug>` | 在侧栏隐藏或恢复显示指定非主 Bot |

脚本/无头场景下也可使用 CLI 子命令：`lyonbruv bot list|new|rm|progress [--session <sid>] [--json]`。

---

## 4. Skills 与 MCP 管理（本地工作区 + 在线安装）

Lyon 的能力体系同时覆盖 **本地工作区技能扫描**、**云端账号级 Skills / MCP 托管** 与 **`/market` 能力市场**。已安装的能力包按账号“跟人走”，在线的云端与本地工作区会自动同步。

### 4.1 `/skill`：本地工作区扫描、按 Bot 绑定与在线安装

TUI 内支持以下 `/skill` 操作：

| 命令 / 操作 | 作用 |
| :--- | :--- |
| `/skill`（或 `/skill list`） | 查看已安装/云端可用 Skills 及本地扫描结果，并可在列表中**按当前 Bot 切换绑定模式** |
| **Bot 级挂载模式切换** | 每个 Skill 对单个 Bot 支持三种状态循环切换：<br>• `ATTACHED`：按需挂载（模型根据任务说明自动按需加载）<br>• `PINNED_ALWAYS`：常驻注入（该 Bot 每轮对话始终生效）<br>• `DISABLED`：对该 Bot 禁用（不影响其他 Bot） |
| **自动扫描本地目录** | 客户端会自动扫描以下 3 处路径下的 `SKILL.md`：<br>• 当前工作区 `.agents/skills/*/SKILL.md`<br>• 当前工作区 `.lyon/skills/*/SKILL.md`<br>• 本机用户目录 `~/.config/lyonbruv/skills/*/SKILL.md` |
| `/skill add <path>` | 从本地路径添加单个 `SKILL.md` 文件或技能目录（包含 `SKILL.md`） |
| `/skill sync` | 立即重新扫描上述工作区与用户目录中的本地 Skills 并同步 |
| `/skill install <url>` | 从支持的在线链接直接拉取并安装 Skill（格式见第 4.4 节） |

CLI 侧也支持直接上传或安装本地技能：

```bash
lyonbruv skill list
lyonbruv skill install ./path/to/my-skill/SKILL.md --bot @main --pinned
lyonbruv plugin upload ./my-skill.zip
```

### 4.2 `/mcp`：查看与管理 MCP Server

| 命令 | 作用 |
| :--- | :--- |
| `/mcp`（或 `/mcp status`） | 查看当前工作区与账号下已连接的 MCP Server（名称、传输协议、状态、工具数） |
| `/mcp add <url>` | 接入远端 MCP Server（支持 Streamable HTTP / SSE URL；如含鉴权 Token，将在 Control Plane 经 AES-256-GCM 加密存库并代理转发，本机不落盘密钥） |
| `/mcp rm <id>` | 按 Server ID 或名称移除已接入的 MCP Server |

CLI 侧对应命令：

```bash
lyonbruv mcp list
lyonbruv mcp add --name docs-mcp --transport STREAMABLE_HTTP --url https://mcp.example.com/mcp
lyonbruv mcp rm <server_id_or_name>
```

### 4.3 `/market`：逛内置预设与在线市场

输入 `/market`（别名 `/plugin`）打开能力市场弹窗。默认包含 4 个精选预设：

| 预设 ID | 类型 | 说明 |
| :--- | :--- | :--- |
| `browser` | `TOOL_PACK`（内置） | 云端 Chromium / Playwright 无头浏览器（动态网页抓取、正文提取、高清截图） |
| `shipwright` | `SKILL_PACK` | `github:HoeTee/shipwright` 完整工程流技能包 |
| `grill-me` | `SKILL_PACK` | `github:mattpocock/skills` 需求拷问与工程拆解技能包 |
| `skydive-win` | `SKILL_PACK`（内置） | Windows 桌面浮窗适配器（`lyonbruv-skydive.exe`） |

`/market` 弹窗内快捷键：

- `↑` / `↓`（或 `k` / `j`）：选择预设或已安装包
- `Enter`：一键安装或更新选中预设
- `g`：输入 GitHub 仓库/在线 Skill 链接安装
- `m`：打开自定义远端 MCP 表单（填写 URL、可选名称、掩码 Token，`Tab` 切字段、`Enter` 接入）
- `d`：整包卸载选中项
- `Esc`：从子表单返回市场列表，或关闭弹窗

### 4.4 支持的在线链接格式

| 类别 | 支持的格式示例 | 适用入口 |
| :--- | :--- | :--- |
| **GitHub 仓库 / 分支 / 子目录** | `github:owner/repo`<br>`github:owner/repo@v1.2.0`<br>`https://github.com/owner/repo`<br>`https://github.com/owner/repo/tree/main/skills/my-skill`<br>`https://github.com/owner/repo/blob/main/skills/my-skill/SKILL.md` | `/skill install <url>`、`/market` 按 `g`、`lyonbruv plugin install` |
| **Raw `SKILL.md` 直链** | `https://raw.githubusercontent.com/owner/repo/main/skills/foo/SKILL.md`<br>任意返回纯文本 Markdown 内容的 `.md` 直链 | `/skill install <url>` |
| **`skills.sh` 链接** | `https://skills.sh/<owner>/<repo>`<br>`https://skills.sh/<owner>/<repo>/<skill-name>` | `/skill install <url>`、`/market` 按 `g` |
| **远端 MCP（Streamable HTTP / SSE）** | `https://mcp.example.com/mcp`（Streamable HTTP）<br>`https://mcp.example.com/sse`（HTTP SSE） | `/mcp add <url>`、`/market` 按 `m`、`lyonbruv plugin install --mcp-url` |
| **`mcpServers` JSON** | 含标准 `"mcpServers": { "<name>": { ... } }` 结构的 JSON 配置或远端 JSON 链接 / 仓库 `.mcp.json` | `/mcp add`、工作区 `.mcp.json`、插件包内 `.mcp.json` |

### 4.5 不适配链接报错排查

| 现象 / 报错特征 | 常见原因 | 解决办法 |
| :--- | :--- | :--- |
| 解析失败 / 返回 HTML 页面而非 Markdown 或 JSON-RPC | 粘贴了普通文档网页、登录跳转页或官网首页，而非原始 `SKILL.md`、GitHub 仓、`skills.sh` 或 MCP 端点 | GitHub 文件改用 `raw.githubusercontent.com` 或仓库 `/tree/...` 地址；MCP 改用真实 `/mcp` 或 `/sse` 服务端点 |
| `HTTP 401` / `HTTP 403` / `HTTP 404` | 指向私有 GitHub 仓库、需要鉴权的链接，或分支名/子路径拼写错误 | 核对分支与路径；私有仓库请下载到本地后执行 `/skill add <path>` 或 `lyonbruv plugin upload <file.zip>` |
| 校验拒绝内网地址 / SSRF 拦截 | URL 指向 `127.0.0.1`、`localhost`、内网私有网段或云元数据地址（如 `169.254.169.254`） | 远端在线链接必须是公网可达 HTTPS 地址；本机脚本或本地服务请改走本地工作区 `.mcp.json` 或 `/skill add <path>` |
| 粘贴 `npx` / `uvx` 等 `stdio` 命令报错 | `/mcp add <url>` 在线入口仅接受远端 HTTP/SSE URL，不直接执行裸命令行 | 改用标准 `mcpServers` JSON（或写入项目 `.mcp.json`），并在 `Ctrl+Y` Needs You 中完成 `MCP_TRUST` 审批 |
| 安装成功但技能数为 `0` / 提示找不到 `SKILL.md` | 仓库根目录及 `skills/` 下不存在 `SKILL.md`（或仅有普通 `README.md`） | 确认目标目录包含规范 `SKILL.md`，或直接指定含 `SKILL.md` 的子目录链接 |
| `archive exceeds max` 体积超限 | 在线拉取或上传的压缩包超过服务端上限（压缩包 24 MiB / 解压 64 MiB / 4000 文件） | 仅指向技能所在子目录链接，或剔除大体积二进制与缓存目录后重新打包上传 |

---

## 5. 模型、偏好设置与权限

### 5.1 模型接入与切换：`/connect` 与 `/model`

**接入新供应商（`/connect`）**：

1. 在 TUI 内输入 `/connect`（或在 `/model` 弹窗中按 `c`）。
2. 选择 OpenAI 兼容预设（OpenAI、DeepSeek、OpenRouter、Gemini、SiliconFlow、Ollama 或 `custom`自定义网关）并按 `Enter`。
3. 填写供应商名称、Base URL、API Key（掩码输入，仅在服务端加密存库）和上下文窗口（默认 `128000`）；管理员可按 `Space` 切换「仅个人可见 `USER`」或「团队全局共享 `GLOBAL`」。
4. 按 `Enter` 自动探测连通性并发现上游模型列表。
5. 用 `↑`/`↓` 移动、`Space` 勾选要启用的模型（上游不支持 `/v1/models` 时可逗号分隔手动输入），按 `Enter` 保存并热生效。

> CLI 侧等价命令：`lyonbruv models connect --name deepseek --base-url https://api.deepseek.com/v1 --api-key <key>`。

**切换与管理模型（`/model`，别名 `/models`）**：

- `/model`：打开模型选择弹窗：
  - `↑`/`↓` 选择、`Enter` 为当前 Bot 切换模型
  - `c` 跳转 `/connect` 接入新供应商
  - `s` 设为账号默认模型（列表中标 `★`）
  - `d` 删除选中模型
  - `Esc` 关闭
- 命令行快捷写法：
  - `/model <model_id>`：为当前 Bot 切换模型
  - `/model list`：列出可用模型
  - `/model default <model_id>`：设置账号默认模型
  - `/model rm <model_id>`：删除模型

### 5.2 偏好设置：`/settings`

输入 `/settings`（别名 `/config`）打开偏好设置面板。所有改动**实时生效并自动保存至 `~/.config/lyonbruv/config.json`**，无需手动点保存，按 `Esc` 关闭。

| 设置项 | 可选值 | 默认值 | 说明 |
| :--- | :--- | :--- | :--- |
| 主题 `theme` | `edge` \| `sigil` | `edge` | 切换终端配色方案 |
| 排版密度 `density` | `rich` \| `compact` \| `plain` | `rich` | 控制 Markdown 渲染与信息密度 |
| 界面语言 `lang` | `zh-CN`（简中） \| `en`（English）等 | `zh-CN` | **中英文界面实时切换**（底层支持 12 种语言码，`zh` 自动归一化为 `zh-CN`） |
| 显示思考 `thinking` | `on` \| `off` | `off` | 是否在对话流中实时显示模型思考过程 |
| 推理强度 `effort` | `none` \| `low` \| `medium` \| `high` | `none` | 控制模型推理深度，并同步至当前 Bot |

面板快捷键：`↑`/`↓` 选行、`←`/`→` 或 `Space`/`Enter` 切换选项并即时落盘、`Esc` 关闭。

也可以直接带参数修改（同样自动持久化）：

```text
/settings theme sigil
/settings density compact
/settings lang en
/settings lang zh
/settings thinking on
/settings effort high
```

### 5.3 线程级权限放行：`/permissions`（`Shift+Tab`）

输入 `/permissions [on|off]`（别名 `/yolo`、`/auto-approve`、`/skip-permissions`）或直接按 `Shift+Tab` 切换当前线程的自动放行状态：

- **仅作用于当前线程**：开启后状态栏显示放行开启标记，仅对**当前线程**的非毁灭性工具审批（普通 `APPROVAL`）自动放行一次（`ALLOW_ONCE`）。
- **硬安全边界**：即使开启自动放行，**毁灭性/高风险命令**、`BOT_CREATE_PROPOSAL`、`ROUTINE_CREATE_PROPOSAL`、`MCP_TRUST`、`QUESTION`、`BOT_ESCALATION` 和 `UNKNOWN_RECONCILE` 仍会强制进入 `Ctrl+Y` Needs You 抽屉等待人工确认。
- **自动重置**：切换 Bot 线程、执行 `/new` 或 `/resume` 恢复其他会话时，该开关自动复位为关闭。

---

## 6. 工作区与常见排障

### 6.1 工作区模式切换（`/workspace`）

在 TUI 内输入 `/workspace`（别名 `/ws`）弹出工作区菜单，或直接跟子命令：

| 命令 | 说明 |
| :--- | :--- |
| `/workspace auto` | Local 与 Cloud 双工作区共存，由系统按任务自动路由 |
| `/workspace local`（或 `/local`） | 优先在当前本机目录执行（通过按目录哈希隔离的 `ws-daemon` 反向隧道） |
| `/workspace cloud`（或 `/cloud`） | 切换至云端电脑（Debian Bookworm + Chromium/Playwright），休眠时自动唤醒 |
| `/workspace wake-cloud` | 立即唤醒云端电脑，同时保持当前执行模式不变 |
| `/workspace attach-local` | 将当前本机目录重新配对并挂载为本地工作区 |

### 6.2 环境自检：`lyonbruv doctor`

遇到连接、登录、模型或本地隧道异常时，优先在终端执行：

```bash
# 基础体检（检查 healthz / auth / models / capabilities / ws-daemon / git / config_security）
lyonbruv doctor

# 附加实测本机 ws-daemon 反向隧道连通性
lyonbruv doctor --probe

# 机器可读 JSON 输出
lyonbruv doctor --probe --json
```

关键检查项说明：
- `healthz` / `capabilities`：验证 Control Plane 地址可达与协议版本匹配。
- `auth`：校验当前 Token 有效；失败时执行 `lyonbruv login` 重新登录。
- `models`：确认至少存在 1 个可用模型；为空时在 TUI 内执行 `/connect`。
- `config_security`：核查 `~/.config/lyonbruv/config.json` 权限为 `0600` 且不含任何本地 LLM / WebSearch 密钥。
- `tunnel_probe`（仅 `--probe`）：实测当前目录对应的 `ws-daemon` 存活且控制面可反向 ping 通。

辅助查看本机 daemon 与日志：

```bash
lyonbruv status
lyonbruv daemon status --all
lyonbruv daemon logs --lines 80
lyonbruv daemon stop --all
```

### 6.3 常见故障自救

#### 1) `WORKSPACE_OFFLINE`（工作区离线）

- **典型原因**：本机 `ws-daemon` 进程退出/网络切换断连，或云端电脑闲置超过 30 分钟进入自动休眠。
- **排查与恢复**：
  1. **云端工作区离线**：在 TUI 内直接执行 `/workspace wake-cloud` 或 `/workspace cloud`，等待云端电脑恢复 `RUNNING` 后重试。
  2. **本地工作区离线**：
     - 在另一个终端运行 `lyonbruv doctor --probe` 与 `lyonbruv daemon status` 检查状态；
     - 若进程已停，执行 `lyonbruv daemon start` 或在 TUI 内运行 `/workspace attach-local` 重新挂载；
     - 若持续 `reconnecting`，查看 `lyonbruv daemon logs` 确认网络是否可连到控制面 gRPC 隧道端口。

#### 2) 罕见 `UNKNOWN_RECONCILE`（`BLOCKED_UNKNOWN` 对账阻塞）

- **触发机制**：某次有副作用的工具步骤执行中途发生断连或超时，服务端多次自动探活后仍无法确定该操作到底已生效还是未执行。为避免重复执行造成数据损坏，线程会停在 `BLOCKED_UNKNOWN` 并在 Needs You 生成 `UNKNOWN_RECONCILE` 条目（不可被自动放行）。
- **在 `Ctrl+Y` Needs You 抽屉自救步骤**：
  1. 按 `Ctrl+Y` 打开 **Needs You** 抽屉，选中该 `UNKNOWN_RECONCILE` 条目，核对详情中的 `thread_id`、`step_id` 与命令信息。
  2. 先在目标工作区确认该操作实际是否已经执行完成（例如检查文件/命令结果）。
  3. 在 `Ctrl+Y` 抽屉内按屏幕提示提交对账结论（标明该步骤实际结果为 `COMPLETED` 或 `FAILED` 并填写核查说明），提交后线程即解除阻塞并继续运行。
  4. 若当前账号无对账权限或需命令行批量处置，管理员可执行：

```bash
lyonbruv admin reconcile \
  --thread <thread_id> \
  --step <step_id> \
  --outcome COMPLETED \
  --evidence "已核查目标文件状态，步骤实际已执行成功"
```

### 6.4 通过公网 HTTPS 访问

如果服务端部署在公网域名（例如 `https://lyon.example.com`），按以下任一方式接入即可：

1. **通过公网安装脚本初始化（推荐）**：

```bash
curl -fsSL "https://lyon.example.com/install.sh" | sh
lyonbruv login
lyonbruv doctor
```

2. **临时或持久切换已有客户端的 Control Plane 地址**：

```bash
# 临时覆盖（不改写本地 config.json）
lyonbruv --runtime-url https://lyon.example.com status
# 或使用环境变量
export LYONBRUV_RUNTIME_URL="https://lyon.example.com"
```

如需持久生效，将 `~/.config/lyonbruv/config.json` 中的 `"runtime_url"` 改为 `"https://lyon.example.com"`，并重新运行 `lyonbruv login` 获取对应环境的设备令牌。

> **公网使用本地工作区的网络说明**：普通对话、云端电脑（`/workspace cloud`）、模型与市场能力均只走 HTTPS `443` 端口；若同时需要挂载本机目录（`--local`），请确认服务端已配置外部可达的 `PUBLIC_TUNNEL_ENDPOINT` 且本地网络放行对应的 gRPC 隧道端口，并用 `lyonbruv doctor --probe` 验证隧道连通。
