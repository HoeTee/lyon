# Lysen

**Lysen v4.6.0** is a multi-bot durable AI agent platform built in Go 1.24 with strict head/foot decoupling over the versioned `/v1` REST + Dual-Plane SSE contract.

```text
    ╱╱    ╲╲   ╱╱  ╱─────╱  ╱─────╱  ╷╲    ╷
   ╱╱      ╲╲ ╱╱  ╱╱       ╱╱        │ ╲╲  │
  ╱╱        ╲╱╱   ╲─────╲  ╱────╱    │  ╲╲ │
 ╱╱         ╱╱         ╱╱  ╱╱        │   ╲╲│
 ╰─────╱   ╱╱     ╱─────╱  ╰─────╱   ╵     ╵
```

## Highlights

- **Multi-Bot Durable Runtime**: Run a Primary Bot alongside parallel Peer Bots and Swarm sub-workers with durable PostgreSQL state, server-side approval inbox (`HUMAN_ORIGIN`), step-boundary `STEER` / `CANCEL` / `PAUSE` / `RESUME`, and Dual-Plane SSE cursor recovery (`Last-Event-ID`, `delta_cursor`, `resync`).
- **Strict Head / Foot `/v1` Separation**: `harness/` clients (CLI/TUI, Windows SkyDive overlay, or future Web/Mobile/IM frontends) speak exclusively to `/v1` REST + SSE and store **zero LLM or WebSearch API keys** locally.
- **Managed Cloud Computer + Local `ws-daemon`**: Every user gets a persistent Debian Bookworm cloud workspace pre-equipped with Chromium + Playwright (including CJK fonts), Node.js, Python3, Git, and CLI tooling — or seamlessly pairs their local workstation via `ws-daemon` reverse tunnel.
- **Hot-Pluggable Capability Market (`/market`)**: One-click installation of built-in tool packs (`browser`), GitHub skill packs (`shipwright`, `grill-me`, or any `github:owner/repo`), uploaded archives/skills, and encrypted remote MCP connectors — synced automatically to user workspaces.
- **Windows SkyDive Floating Overlay (`lysen-skydive.exe`)**: Pure-Go NDJSON bridge connecting stock `HarnessPanel.exe` (`dsh-skydive-win`, MIT) with SHA-256 integrity verification, native step-boundary `STEER`, Tailscale remote access, and cross-device approval dismissal.

## Repository Layout (3 Independent Go Modules)

```text
.
├── contracts/v1/openapi.yaml   # Single source of truth for /v1 REST + Dual-Plane SSE
├── sdk/                        # Zero-external-dependency Go stdlib module (redact, pluginv1, wirev1)
├── runtime/                    # Control Plane, Brain, ws-daemon, K8s/Incus provisioner, Helm & Dockerfiles
├── harness/                    # Thin CLI/TUI & SkyDive bridge (cmd/lysen, cmd/lysen-skydive)
└── plugins/                    # Built-in /market presets (browser, shipwright, grill-me, skydive-win)
```

## Quickstart

### One-Line Install (macOS / Linux)

```bash
curl -fsSL "<runtime_url>/install.sh" | sh
lysen
```

### One-Line Install (Windows PowerShell)

```powershell
irm "<runtime_url>/install.ps1" | iex
lysen
```

> Installs `lysen` + `ws-daemon` into `~/.local/bin` and stores thin-client config in `~/.config/lysen/config.json` (automatically migrating `user_api_key` from legacy `~/.config/lyonex/config.json` if present, without touching any existing `lyon` binary).

### Build from Source (Go 1.24+)

```bash
# Primary CLI & Windows SkyDive bridge
cd harness
GOWORK=off go build -trimpath -o ~/.local/bin/lysen ./cmd/lysen
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 GOWORK=off go build -trimpath -o lysen-skydive.exe ./cmd/lysen-skydive
```

## Key CLI & TUI Commands

### Interactive TUI (`lysen`)

| Command / Shortcut | Purpose |
| --- | --- |
| `/market` | Browse & install Skills, Tool Packs (`browser`, `shipwright`, `grill-me`, `skydive-win`), GitHub repos, or remote MCP servers |
| `/connect` | Connect OpenAI-compatible model providers (keys encrypted server-side) |
| `/model` | Switch default or active session model |
| `/repo` | Connect GitHub/Git providers, clone, switch active repo, push, or open PRs |
| `Ctrl+B` / `Ctrl+N` / `Ctrl+O` / `Ctrl+Y` | Toggle sidebar / create peer Bot / inspect tool details / open approval inbox |

### CLI Subcommands

```bash
# Auth & diagnostics
lysen login
lysen whoami
lysen doctor
lysen version

# Models, Plugins & Repositories
lysen models list
lysen models connect --name deepseek --base-url https://api.deepseek.com/v1 --api-key <key>
lysen plugin market
lysen plugin install browser
lysen plugin install github:HoeTee/shipwright
lysen plugin upload ./my-skill.zip
lysen repo list

# Headless / CI one-shot execution
lysen -p "Summarize git status and open TODOs" --local . --output-format json
lysen review --uncommitted --local .

# Windows SkyDive floating overlay bridge
lysen-skydive.exe --panel-dir "C:\path\to\dsh-skydive-win"
```

### Configuration & Environment Variables

- Default config path: `~/.config/lysen/config.json` (auto-falls back to `~/.config/lyonex/config.json` if the new path does not yet exist).
- Supported env overrides (each falls back to the legacy `LYON_*` name for backward compatibility):
  - `LYSEN_CONFIG_PATH`, `LYSEN_RUNTIME_URL`, `LYSEN_API_KEY`, `LYSEN_ADMIN_API_KEY`
  - `LYSEN_LANG`, `LYSEN_SHOW_THINKING`, `LYSEN_WS_DAEMON`, `LYSEN_DAEMON_DIR`

## Verification & Contract Gate

Run the full 7-step contract, module isolation, `go vet`, and `-race` test suite:

```bash
bash .agents/skills/lyon-v1-protocol/scripts/check_contract.sh
```
