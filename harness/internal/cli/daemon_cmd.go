package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// --- M5 & M6 Client Extensions ---

type CreateSkillV2Req struct {
	Name                   string   `json:"name"`
	Slug                   string   `json:"slug,omitempty"`
	Description            string   `json:"description,omitempty"`
	BodyMD                 string   `json:"body_md"`
	DefaultGlobal          bool     `json:"default_global,omitempty"`
	Environments           []string `json:"environments,omitempty"`
	DisableModelInvocation bool     `json:"disable_model_invocation,omitempty"`
	Source                 string   `json:"source,omitempty"`
}

type CreateSkillV2Resp struct {
	SkillID  string `json:"skill_id"`
	Slug     string `json:"slug"`
	Revision int    `json:"revision"`
	Skill    *Skill `json:"skill,omitempty"`
}

func (c *Client) CreateSkillV2(ctx context.Context, req CreateSkillV2Req) (*CreateSkillV2Resp, error) {
	var resp CreateSkillV2Resp
	if err := c.doJSON(ctx, http.MethodPost, "/v1/skills", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) BindBotSkill(ctx context.Context, botID, skillID, mode string) error {
	path := fmt.Sprintf("/v1/bots/%s/skills/%s", url.PathEscape(botID), url.PathEscape(skillID))
	var raw json.RawMessage
	return c.doJSON(ctx, http.MethodPut, path, map[string]any{"mode": mode}, &raw)
}

type MCPServerView struct {
	ServerID           string `json:"server_id"`
	Name               string `json:"name"`
	ScopeDefault       string `json:"scope_default"`
	Transport          string `json:"transport"`
	Placement          string `json:"placement"`
	EffectivePlacement string `json:"effective_placement"`
	EndpointURL        string `json:"endpoint_url,omitempty"`
	Enabled            bool   `json:"enabled"`
}

type UpsertMCPServerReq struct {
	Name         string          `json:"name"`
	ScopeDefault string          `json:"scope_default,omitempty"`
	Transport    string          `json:"transport"`
	Placement    string          `json:"placement,omitempty"`
	EndpointURL  string          `json:"endpoint_url,omitempty"`
	CommandJSON  json.RawMessage `json:"command_json,omitempty"`
	SecretRef    string          `json:"secret_ref,omitempty"`
}

func (c *Client) ListMCPServers(ctx context.Context) ([]MCPServerView, error) {
	var raw json.RawMessage
	if err := c.doJSON(ctx, http.MethodGet, "/v1/mcp/servers", nil, &raw); err != nil {
		return nil, err
	}
	return decodeList[MCPServerView](raw, "servers")
}

func (c *Client) UpsertMCPServer(ctx context.Context, req UpsertMCPServerReq) (json.RawMessage, error) {
	var raw json.RawMessage
	if err := c.doJSON(ctx, http.MethodPost, "/v1/mcp/servers", req, &raw); err != nil {
		return nil, err
	}
	return raw, nil
}

func (c *Client) DeleteMCPServer(ctx context.Context, serverID string) error {
	path := fmt.Sprintf("/v1/mcp/servers/%s", url.PathEscape(serverID))
	return c.doJSON(ctx, http.MethodDelete, path, nil, nil)
}

// --- M7: `lyonbruv daemon start|stop|status|logs` ---

func cmdDaemon(ctx context.Context, client *Client, cfg Config, gf globalFlags, args []string, out io.Writer) error {
	const rootUsage = "Usage: lyonbruv daemon <start|stop|status|logs> [--dir <path>] [--all] [--json]"
	if len(args) == 0 || isHelpArg(args[0]) {
		_, _ = fmt.Fprintln(out, rootUsage)
		return nil
	}
	switch args[0] {
	case "start":
		fs := newFlagSet("daemon start")
		dir := fs.String("dir", firstNonEmpty(gf.localDir, "."), "Local workspace directory to expose")
		sid := fs.String("session", gf.sessionID, "Optional session ID")
		if help, err := parseSubFlags(fs, args[1:], nil, &gf, "Usage: lyonbruv daemon start [--dir <path>] [--session <sid>] [--json]", out); help || err != nil {
			return err
		}
		absDir, err := filepath.Abs(*dir)
		if err != nil {
			return err
		}
		sessionID := strings.TrimSpace(*sid)
		if sessionID == "" {
			resp, err := client.CreateSession(ctx, CreateSessionReq{
				ExecutionMode: "LOCAL",
				LocalRootHint: absDir,
				OSArch:        runtime.GOOS + "/" + runtime.GOARCH,
			})
			if err != nil {
				return fmt.Errorf("create session for daemon: %w", err)
			}
			sessionID = resp.GetSessionID()
		}
		d, pair, err := PairAndStartLocalDaemon(ctx, client, LocalDaemonOptions{
			SessionID:   sessionID,
			RootDir:     absDir,
			FlagBinPath: gf.wsDaemonBin,
			CfgBinPath:  cfg.WSDaemonBin,
			Persistent:  true,
		})
		if err != nil {
			return err
		}
		if err := d.WaitReady(ctx, client, 8*time.Second); err != nil {
			d.ForceStop()
			ClearSupervisorStateFor(absDir)
			return err
		}
		logPath := daemonLogPathFor(absDir)
		if gf.jsonOut {
			return writeJSON(out, map[string]any{
				"status":       "running",
				"pid":          d.PID,
				"workspace_id": pair.WorkspaceID,
				"root_dir":     absDir,
				"log_path":     logPath,
			})
		}
		_, _ = fmt.Fprintf(out, "ws-daemon running (pid=%d workspace_id=%s root=%s log=%s)\n",
			d.PID, pair.WorkspaceID, absDir, logPath)
		return nil

	case "stop":
		fs := newFlagSet("daemon stop")
		dir := fs.String("dir", firstNonEmpty(gf.localDir, "."), "Target workspace directory")
		all := fs.Bool("all", false, "Stop all per-directory ws-daemon processes")
		if help, err := parseSubFlags(fs, args[1:], map[string]bool{"all": true}, &gf, "Usage: lyonbruv daemon stop [--dir <path> | --all] [--json]", out); help || err != nil {
			return err
		}
		if *all {
			stopped := StopAllLocalDaemons()
			if gf.jsonOut {
				return writeJSON(out, map[string]any{"status": "stopped", "count": len(stopped), "daemons": stopped})
			}
			if len(stopped) == 0 {
				_, _ = fmt.Fprintln(out, "no ws-daemon processes running")
				return nil
			}
			for _, st := range stopped {
				_, _ = fmt.Fprintf(out, "ws-daemon stopped (pid=%d workspace_id=%s root=%s)\n", st.PID, st.WorkspaceID, st.RootDir)
			}
			return nil
		}
		absDir := canonicalDaemonRoot(*dir)
		st, err := LoadSupervisorStateFor(absDir)
		if err != nil {
			if gf.jsonOut {
				return writeJSON(out, map[string]any{"status": "not_running", "root_dir": absDir})
			}
			_, _ = fmt.Fprintln(out, "ws-daemon is not running")
			return nil
		}
		if isProcessAlive(st.PID) {
			terminateDaemonProcess(st.PID, nil)
		}
		ClearSupervisorStateFor(absDir)
		if gf.jsonOut {
			return writeJSON(out, map[string]any{"status": "stopped", "pid": st.PID, "root_dir": st.RootDir})
		}
		_, _ = fmt.Fprintf(out, "ws-daemon stopped (pid=%d workspace_id=%s root=%s)\n", st.PID, st.WorkspaceID, st.RootDir)
		return nil

	case "status":
		fs := newFlagSet("daemon status")
		dir := fs.String("dir", firstNonEmpty(gf.localDir, "."), "Target workspace directory")
		all := fs.Bool("all", false, "Show status of all per-directory ws-daemon processes")
		if help, err := parseSubFlags(fs, args[1:], map[string]bool{"all": true}, &gf, "Usage: lyonbruv daemon status [--dir <path> | --all] [--json]", out); help || err != nil {
			return err
		}
		probeState := func(st SupervisorState) map[string]any {
			alive := st.PID > 0 && isProcessAlive(st.PID)
			online := false
			if alive && st.WorkspaceID != "" && client != nil {
				probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
				online = client.PingWorkspace(probeCtx, st.WorkspaceID) == nil
				cancel()
			}
			return map[string]any{
				"running":      alive,
				"online":       online,
				"pid":          st.PID,
				"workspace_id": st.WorkspaceID,
				"root_dir":     st.RootDir,
				"log_path":     st.LogPath,
				"started_at":   st.StartedAt,
			}
		}
		if *all {
			states := ListAllSupervisorStates()
			rows := make([]map[string]any, 0, len(states))
			for _, st := range states {
				rows = append(rows, probeState(st))
			}
			if gf.jsonOut {
				return writeJSON(out, map[string]any{"daemons": rows})
			}
			if len(rows) == 0 {
				_, _ = fmt.Fprintln(out, "ws-daemon: stopped (no active directory daemons)")
				return nil
			}
			for _, row := range rows {
				stateStr := "stopped (stale)"
				if row["running"] == true && row["online"] == true {
					stateStr = "online"
				} else if row["running"] == true {
					stateStr = "running (reconnecting)"
				}
				_, _ = fmt.Fprintf(out, "ws-daemon: %s · pid=%v · workspace=%v · root=%v\n",
					stateStr, row["pid"], row["workspace_id"], row["root_dir"])
			}
			return nil
		}
		absDir := canonicalDaemonRoot(*dir)
		st, err := LoadSupervisorStateFor(absDir)
		if err != nil {
			if gf.jsonOut {
				return writeJSON(out, map[string]any{"running": false, "root_dir": absDir})
			}
			_, _ = fmt.Fprintln(out, "ws-daemon: stopped")
			return nil
		}
		row := probeState(*st)
		if gf.jsonOut {
			return writeJSON(out, row)
		}
		stateStr := "stopped (stale supervisor.json)"
		if row["running"] == true && row["online"] == true {
			stateStr = "online"
		} else if row["running"] == true {
			stateStr = "running (reconnecting)"
		}
		_, _ = fmt.Fprintf(out, "ws-daemon: %s · pid=%d · workspace=%s · root=%s\n",
			stateStr, st.PID, st.WorkspaceID, st.RootDir)
		return nil

	case "logs":
		fs := newFlagSet("daemon logs")
		dir := fs.String("dir", firstNonEmpty(gf.localDir, "."), "Target workspace directory")
		lines := fs.Int("lines", 80, "Number of trailing log lines")
		if help, err := parseSubFlags(fs, args[1:], nil, &gf, "Usage: lyonbruv daemon logs [--dir <path>] [--lines 80]", out); help || err != nil {
			return err
		}
		logPath := daemonLogPathFor(canonicalDaemonRoot(*dir))
		raw, err := os.ReadFile(logPath)
		if err != nil {
			return fmt.Errorf("read daemon logs (%s): %w", logPath, err)
		}
		all := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
		start := 0
		if *lines > 0 && len(all) > *lines {
			start = len(all) - *lines
		}
		for _, ln := range all[start:] {
			_, _ = fmt.Fprintln(out, ln)
		}
		return nil

	default:
		return fmt.Errorf("usage: lyonbruv daemon <start|stop|status|logs>")
	}
}

// --- M5: `lyon skill install <path|md> [--global | --bot @slug]` ---

func cmdSkillInstall(ctx context.Context, client *Client, gf globalFlags, args []string, out io.Writer) error {
	fs := newFlagSet("skill install")
	name := fs.String("name", "", "Skill name (defaults to filename or frontmatter)")
	desc := fs.String("description", "", "Short skill description")
	global := fs.Bool("global", false, "Install as default_global for all Bots")
	botTarget := fs.String("bot", "", "Attach to specific Bot (@slug or bot_id)")
	pinned := fs.Bool("pinned", false, "Bind as PINNED_ALWAYS when attaching to --bot")
	if help, err := parseSubFlags(fs, args, map[string]bool{"global": true, "pinned": true}, &gf, "Usage: lyonbruv skill install <path|SKILL.md> [--global] [--bot @slug] [--pinned] [--json]", out); help || err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("usage: lyonbruv skill install <path|SKILL.md> [--global] [--bot @slug] [--pinned]")
	}
	src := fs.Arg(0)
	info, err := os.Stat(src)
	if err != nil {
		return fmt.Errorf("stat skill source %q: %w", src, err)
	}
	mdPath := src
	if info.IsDir() {
		mdPath = filepath.Join(src, "SKILL.md")
	}
	raw, err := os.ReadFile(mdPath)
	if err != nil {
		return fmt.Errorf("read skill markdown %q: %w", mdPath, err)
	}
	body := string(raw)
	inferredName, inferredDesc := parseSkillFrontmatter(body)
	skillName := firstNonEmpty(strings.TrimSpace(*name), inferredName, strings.TrimSuffix(filepath.Base(src), filepath.Ext(src)))
	skillDesc := firstNonEmpty(strings.TrimSpace(*desc), inferredDesc, "Installed skill "+skillName)

	resp, err := client.CreateSkillV2(ctx, CreateSkillV2Req{
		Name:          skillName,
		Description:   skillDesc,
		BodyMD:        body,
		DefaultGlobal: *global || strings.TrimSpace(*botTarget) == "",
		Source:        "USER",
	})
	if err != nil {
		return err
	}
	if target := strings.TrimPrefix(strings.TrimSpace(*botTarget), "@"); target != "" {
		botID := target
		if !strings.HasPrefix(target, "bot_") {
			if bots, bErr := client.ListAccountBots(ctx, true); bErr == nil {
				for _, b := range bots {
					if b.Slug == target || b.BotID == target {
						botID = b.BotID
						break
					}
				}
			}
		}
		mode := "ATTACHED"
		if *pinned {
			mode = "PINNED_ALWAYS"
		}
		if err := client.BindBotSkill(ctx, botID, resp.SkillID, mode); err != nil {
			return fmt.Errorf("skill created (%s) but failed binding to bot %s: %w", resp.SkillID, botID, err)
		}
	}
	if gf.jsonOut {
		return writeJSON(out, resp)
	}
	_, _ = fmt.Fprintf(out, "installed skill_id=%s slug=%s rev=%d\n", resp.SkillID, resp.Slug, resp.Revision)
	return nil
}

func parseSkillFrontmatter(md string) (name, desc string) {
	trimmed := strings.TrimSpace(md)
	if !strings.HasPrefix(trimmed, "---") {
		return "", ""
	}
	rest := trimmed[3:]
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return "", ""
	}
	for _, ln := range strings.Split(rest[:end], "\n") {
		k, v, ok := strings.Cut(ln, ":")
		if !ok {
			continue
		}
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		switch k {
		case "name":
			name = v
		case "description":
			desc = v
		}
	}
	return name, desc
}

// --- M6: `lyonbruv mcp list|add|rm` ---

func cmdMCP(ctx context.Context, client *Client, gf globalFlags, args []string, out io.Writer) error {
	if len(args) > 0 && isHelpArg(args[0]) {
		_, _ = fmt.Fprintln(out, "Usage: lyonbruv mcp <list|add|rm> [--json]")
		return nil
	}
	if len(args) == 0 || args[0] == "list" {
		rest := args
		if len(args) > 0 && args[0] == "list" {
			rest = args[1:]
		}
		fs := newFlagSet("mcp list")
		if help, err := parseSubFlags(fs, rest, nil, &gf, "Usage: lyonbruv mcp list [--json]", out); help || err != nil {
			return err
		}
		servers, err := client.ListMCPServers(ctx)
		if err != nil {
			return err
		}
		if gf.jsonOut {
			return writeJSON(out, servers)
		}
		for _, s := range servers {
			_, _ = fmt.Fprintf(out, "%s\tname=%s\ttransport=%s\tplacement=%s\tenabled=%v\t%s\n",
				s.ServerID, s.Name, s.Transport, s.EffectivePlacement, s.Enabled, s.EndpointURL)
		}
		return nil
	}
	switch args[0] {
	case "add":
		fs := newFlagSet("mcp add")
		name := fs.String("name", "", "MCP server name")
		transport := fs.String("transport", "STREAMABLE_HTTP", "STDIO|STREAMABLE_HTTP|HTTP_SSE")
		endpoint := fs.String("url", "", "Endpoint URL (for HTTP transports)")
		placement := fs.String("placement", "AUTO", "AUTO|CLOUD_GATEWAY|CLOUD_WORKSPACE|LOCAL_DAEMON")
		scope := fs.String("scope", "GLOBAL", "GLOBAL|OPT_IN")
		if help, err := parseSubFlags(fs, args[1:], nil, &gf, "Usage: lyonbruv mcp add --name <name> --transport <STDIO|STREAMABLE_HTTP|HTTP_SSE> [--url <endpoint>]", out); help || err != nil {
			return err
		}
		if *name == "" {
			return fmt.Errorf("usage: lyonbruv mcp add --name <name> --transport <STDIO|STREAMABLE_HTTP|HTTP_SSE> [--url <endpoint>]")
		}
		raw, err := client.UpsertMCPServer(ctx, UpsertMCPServerReq{
			Name:         *name,
			ScopeDefault: *scope,
			Transport:    *transport,
			Placement:    *placement,
			EndpointURL:  *endpoint,
		})
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintln(out, string(raw))
		return nil
	case "rm":
		fs := newFlagSet("mcp rm")
		if help, err := parseSubFlags(fs, args[1:], nil, &gf, "Usage: lyonbruv mcp rm <server_id_or_name>", out); help || err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return fmt.Errorf("usage: lyonbruv mcp rm <server_id_or_name>")
		}
		target := fs.Arg(0)
		if err := client.DeleteMCPServer(ctx, target); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(out, "deleted mcp server %s\n", target)
		return nil
	default:
		return fmt.Errorf("usage: lyonbruv mcp <list|add|rm>")
	}
}
