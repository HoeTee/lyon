# Lyon / Lyon Bruv

**Lyon v4.6.0** (**Lyon Bruv**) is a multi-bot durable AI agent platform built in Go 1.24 with strict head/foot decoupling over the versioned `/v1` REST + Dual-Plane SSE contract.

```text
    ╱╱       ╲╲    ╱╱   ╱─────╲   ╷╲     ╷
   ╱╱         ╲╲  ╱╱   ╱╱     ╱╱  │ ╲╲   │
  ╱╱           ╲╲╱╱   ╱╱     ╱╱   │  ╲╲  │
 ╱╱             ╱╱   ╱╱     ╱╱    │   ╲╲ │
 ╰───────╱     ╱╱    ╲─────╱      ╵     ╲╵
```

## Highlights

- **Multi-Bot Durable Runtime**: Run **Lyon Bruv** (Primary Bot) alongside parallel Peer Bots and Swarm sub-workers with durable PostgreSQL state, server-side approval inbox (`HUMAN_ORIGIN`), step-boundary `STEER` / `CANCEL` / `PAUSE` / `RESUME`, and Dual-Plane SSE cursor recovery (`Last-Event-ID`, `delta_cursor`, `resync`, `from=tail`).
- **Strict Head / Foot `/v1` Separation**: `harness/` clients (`lyonbruv` CLI/TUI, `lyonbruv-skydive.exe` Windows overlay, or future Web/Desktop/Mobile/IM frontends) speak exclusively to `/v1` REST + SSE and store **zero LLM or WebSearch API keys** locally.
- **Managed Cloud Computer + Local `ws-daemon`**: Every user gets a persistent Debian Bookworm cloud workspace pre-equipped with Chromium + Playwright (including CJK fonts), Node.js, Python3, Git, and CLI tooling — or seamlessly pairs their local workstation via per-directory isolated `ws-daemon` reverse tunnels.
- **Hot-Pluggable Capability Market (`/market`)**: One-click installation of built-in tool packs (`browser`), GitHub skill packs (`shipwright`, `grill-me`, or any `github:owner/repo`), uploaded archives/skills, and encrypted remote MCP connectors — synced automatically to user workspaces.
- **Windows SkyDive Floating Overlay (`lyonbruv-skydive.exe`)**: Pure-Go NDJSON bridge connecting stock `HarnessPanel.exe` (`dsh-skydive-win`, MIT) with SHA-256 integrity verification, native step-boundary `STEER`, Tailscale remote access, and cross-device approval dismissal.

## Repository Layout (3 Independent Go Modules)

```text
.
├── contracts/v1/openapi.yaml   # Single source of truth for /v1 REST + Dual-Plane SSE
├── sdk/                        # Zero-external-dependency Go stdlib module (redact, pluginv1, wirev1)
├── runtime/                    # Control Plane, Brain, ws-daemon, K8s/Incus provisioner, Helm & Dockerfiles
├── harness/                    # Thin CLI/TUI & SkyDive bridge (cmd/lyonbruv, cmd/lyonbruv-skydive)
└── plugins/                    # Built-in /market presets (browser, shipwright, grill-me, skydive-win)
```

## Quickstart

### One-Line Install (macOS / Linux)

```bash
curl -fsSL "<runtime_url>/install.sh" | sh
lyonbruv
```

### One-Line Install (Windows PowerShell)

```powershell
irm "<runtime_url>/install.ps1" | iex
lyonbruv
```

> Installs `lyonbruv` + `ws-daemon` into `~/.local/bin` and stores thin-client config in `~/.config/lyonbruv/config.json` (preserving existing fields and migrating legacy `lysen`/`lyonex` config if present, without touching `~/.config/lyon/` or any personal `lyon`/`lyonex` binaries).

### Build from Source (Go 1.24+)

```bash
# Primary CLI & Windows SkyDive bridge
cd harness
GOWORK=off go build -trimpath -o ~/.local/bin/lyonbruv ./cmd/lyonbruv
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 GOWORK=off go build -trimpath -o lyonbruv-skydive.exe ./cmd/lyonbruv-skydive
```

## Key CLI & TUI Commands

### Interactive TUI (`lyonbruv`)

- `lyonbruv` — always starts a clean new session
- `lyonbruv -c` / `--continue` — resumes the latest session for the current directory
- `lyonbruv -r` / `--resume [session_id]` — resumes a session by ID or interactive picker

| Command / Shortcut | Purpose |
| --- | --- |
| `/market` | Browse & install Skills, Tool Packs (`browser`, `shipwright`, `grill-me`, `skydive-win`), GitHub repos, or remote MCP servers |
| `/connect` | Connect OpenAI-compatible model providers (keys encrypted server-side) |
| `/model` | Switch default or active session model |
| `/repo` | Connect GitHub/Git providers, clone, switch active repo, push, or open PRs |
| `Ctrl+B` / `Ctrl+N` / `Ctrl+O` / `Ctrl+Y` | Toggle sidebar / create peer Bot / inspect tool details / open approval inbox |

### CLI Subcommands

```bash
# Auth, sessions & diagnostics
lyonbruv login
lyonbruv status
lyonbruv sessions [list | rm <id>]
lyonbruv doctor [--probe] [--json]
lyonbruv version

# Models, Plugins & Repositories
lyonbruv models list
lyonbruv models connect --name deepseek --base-url https://api.deepseek.com/v1 --api-key <key>
lyonbruv plugin market
lyonbruv plugin install browser
lyonbruv plugin install github:HoeTee/shipwright
lyonbruv plugin upload ./my-skill.zip
lyonbruv repo list

# Headless / CI one-shot execution
lyonbruv -p "Summarize git status and open TODOs" --local . --output-format json
lyonbruv review --uncommitted --local .

# Advanced automation & daemon commands
lyonbruv help --all

# Windows SkyDive floating overlay bridge
lyonbruv-skydive.exe --panel-dir "C:\path\to\dsh-skydive-win"
```

### Configuration & Environment Variables

- Default config path: `~/.config/lyonbruv/config.json` (read-only fallback order `lyonbruv` → `lysen` → `lyonex`; never touches `~/.config/lyon/` or `~/.lyon/`).
- Default daemon state path: `${XDG_STATE_HOME:-$HOME/.local/state}/lyonbruv/daemon/dirs/<sha256(absDir)[:12]>/`.
- Supported env overrides (`LYONBRUV_*` → `LYON_*`):
  - `LYONBRUV_CONFIG_PATH`, `LYONBRUV_RUNTIME_URL`, `LYONBRUV_API_KEY`, `LYONBRUV_ADMIN_API_KEY`
  - `LYONBRUV_LANG`, `LYONBRUV_SHOW_THINKING`, `LYONBRUV_WS_DAEMON`, `LYONBRUV_DAEMON_DIR`

## Verification & Contract Gate

Run the full 7-step contract, module isolation, `go vet`, and `-race` test suite:

```bash
bash .agents/skills/lyon-v1-protocol/scripts/check_contract.sh
```
