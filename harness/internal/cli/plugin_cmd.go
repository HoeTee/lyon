package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

func cmdPlugin(ctx context.Context, client *Client, cfg Config, gf globalFlags, args []string, out io.Writer) error {
	const rootUsage = `Usage:
  lyonbruv plugin market                                      List curated capability presets
  lyonbruv plugin list                                        List installed capability packages
  lyonbruv plugin install <preset|github:owner/repo[@ref]> [--scope USER|GLOBAL]
  lyonbruv plugin install --mcp-url <url> [--name <n>] [--auth-token <tok>] [--transport STREAMABLE_HTTP|HTTP_SSE] [--scope USER|GLOBAL]
  lyonbruv plugin upload <file.zip|file.tar.gz|SKILL.md> [--id <pkg_id>] [--name <display>] [--scope USER|GLOBAL]
  lyonbruv plugin remove <pkg_id>`

	if len(args) == 0 || isHelpArg(args[0]) {
		_, _ = fmt.Fprintln(out, rootUsage)
		return nil
	}

	sub := strings.ToLower(args[0])
	rest := args[1:]

	switch sub {
	case "market", "presets":
		fs := newFlagSet("plugin market")
		if help, err := parseSubFlags(fs, rest, nil, &gf, "Usage: lyonbruv plugin market [--json]", out); help || err != nil {
			return err
		}
		if err := requireAuthHint(cfg); err != nil {
			return err
		}
		presets, err := client.ListMarketPresets(ctx)
		if err != nil {
			return err
		}
		if gf.jsonOut {
			return writeJSONOut(out, map[string]any{"presets": presets})
		}
		if len(presets) == 0 {
			_, _ = fmt.Fprintln(out, "No curated presets available.")
			return nil
		}
		for _, p := range presets {
			status := "[未安装]"
			if p.Installed {
				status = "[已安装"
				if p.SyncStatus != "" {
					status += " · " + p.SyncStatus
				}
				status += "]"
			}
			title := cmp.Or(p.DisplayName, p.Name, p.ID)
			_, _ = fmt.Fprintf(out, "  %-14s %-12s %s\n", p.ID, status, title)
			if p.Description != "" {
				_, _ = fmt.Fprintf(out, "                 %s\n", p.Description)
			}
		}
		return nil

	case "list", "ls":
		fs := newFlagSet("plugin list")
		if help, err := parseSubFlags(fs, rest, nil, &gf, "Usage: lyonbruv plugin list [--json]", out); help || err != nil {
			return err
		}
		if err := requireAuthHint(cfg); err != nil {
			return err
		}
		pkgs, err := client.ListMarketPackages(ctx)
		if err != nil {
			return err
		}
		if gf.jsonOut {
			return writeJSONOut(out, map[string]any{"packages": pkgs})
		}
		if len(pkgs) == 0 {
			_, _ = fmt.Fprintln(out, "No packages installed. Run 'lyonbruv plugin market' or open /market in TUI.")
			return nil
		}
		for _, pkg := range pkgs {
			syncSummary := "pending"
			if len(pkg.WorkspaceSyncs) > 0 {
				var parts []string
				for _, st := range pkg.WorkspaceSyncs {
					parts = append(parts, st.WorkspaceID+":"+st.Status)
				}
				syncSummary = strings.Join(parts, ",")
			} else if strings.HasPrefix(pkg.SourceRef, "http://") || strings.HasPrefix(pkg.SourceRef, "https://") {
				syncSummary = "remote"
			}
			_, _ = fmt.Fprintf(out, "  %-16s %-10s %-6s skills=%-2d sync=%s  (%s)\n",
				pkg.PackageID, pkg.Kind, pkg.Scope, pkg.SkillCount, syncSummary, cmp.Or(pkg.DisplayName, pkg.SourceRef))
		}
		return nil

	case "install", "add":
		fs := newFlagSet("plugin install")
		scope := fs.String("scope", "", "Scope: USER|GLOBAL")
		global := fs.Bool("global", false, "Install with GLOBAL scope (admin only)")
		mcpURL := fs.String("mcp-url", "", "Remote MCP server URL")
		mcpName := fs.String("name", "", "MCP server name")
		mcpNameAlias := fs.String("mcp-name", "", "Alias for --name")
		authToken := fs.String("auth-token", "", "Auth token for remote MCP")
		tokenAlias := fs.String("token", "", "Alias for --auth-token")
		transport := fs.String("transport", "", "MCP transport: STREAMABLE_HTTP|HTTP_SSE")
		if help, err := parseSubFlags(fs, rest, map[string]bool{"global": true}, &gf,
			"Usage: lyonbruv plugin install <preset|github:owner/repo[@ref]> [--scope USER|GLOBAL] [--json]\n       lyonbruv plugin install --mcp-url <url> [--name <n>] [--auth-token <tok>] [--transport STREAMABLE_HTTP|HTTP_SSE]", out); help || err != nil {
			return err
		}
		if err := requireAuthHint(cfg); err != nil {
			return err
		}
		req := MarketInstallReq{
			RequestID:    NewUUIDv7(),
			Scope:        strings.ToUpper(strings.TrimSpace(*scope)),
			MCPURL:       strings.TrimSpace(*mcpURL),
			MCPName:      firstNonEmpty(strings.TrimSpace(*mcpName), strings.TrimSpace(*mcpNameAlias)),
			AuthToken:    firstNonEmpty(strings.TrimSpace(*authToken), strings.TrimSpace(*tokenAlias)),
			MCPTransport: strings.TrimSpace(*transport),
		}
		if *global {
			req.Scope = "GLOBAL"
		}
		pos := fs.Args()
		if len(pos) > 1 {
			return fmt.Errorf("unexpected extra argument %q", pos[1])
		}
		target := ""
		if len(pos) == 1 {
			target = pos[0]
		}
		if req.MCPURL == "" {
			if target == "" {
				return fmt.Errorf("usage: lyonbruv plugin install <preset|github:owner/repo[@ref]> [--scope USER|GLOBAL]")
			}
			if strings.HasPrefix(strings.ToLower(target), "github:") || strings.HasPrefix(target, "https://github.com/") || strings.Contains(target, "/") {
				if !strings.HasPrefix(strings.ToLower(target), "github:") && !strings.HasPrefix(target, "http") {
					target = "github:" + target
				}
				req.GitHubRef = target
			} else {
				req.PresetID = target
			}
		}
		resp, err := client.InstallMarketPackage(ctx, req)
		if err != nil {
			return err
		}
		if gf.jsonOut {
			return writeJSONOut(out, resp)
		}
		_, _ = fmt.Fprintf(out, "Installed package %s (%s, scope=%s, skills=%d, synced_workspaces=%d)\n",
			resp.Package.PackageID, resp.Package.Kind, resp.Package.Scope, resp.SkillsCount, len(resp.WorkspaceSyncs))
		return nil

	case "upload":
		fs := newFlagSet("plugin upload")
		pkgID := fs.String("id", "", "Package ID")
		displayName := fs.String("name", "", "Display name")
		scope := fs.String("scope", "", "Scope: USER|GLOBAL")
		global := fs.Bool("global", false, "Upload with GLOBAL scope (admin only)")
		if help, err := parseSubFlags(fs, rest, map[string]bool{"global": true}, &gf,
			"Usage: lyonbruv plugin upload <file.zip|file.tar.gz|SKILL.md> [--id <pkg_id>] [--name <display>] [--scope USER|GLOBAL] [--json]", out); help || err != nil {
			return err
		}
		if err := requireAuthHint(cfg); err != nil {
			return err
		}
		pos := fs.Args()
		if len(pos) < 1 {
			return fmt.Errorf("usage: lyonbruv plugin upload <file.zip|file.tar.gz|SKILL.md> [--id <pkg_id>] [--name <display>]")
		}
		if len(pos) > 1 {
			return fmt.Errorf("unexpected extra argument %q", pos[1])
		}
		filePath := pos[0]
		effScope := strings.ToUpper(strings.TrimSpace(*scope))
		if *global {
			effScope = "GLOBAL"
		}
		raw, err := os.ReadFile(filePath)
		if err != nil {
			return fmt.Errorf("read %s: %w", filePath, err)
		}
		resp, err := client.UploadMarketPackage(ctx, MarketUploadReq{
			RequestID:   NewUUIDv7(),
			PackageID:   *pkgID,
			DisplayName: *displayName,
			Filename:    filepath.Base(filePath),
			Data:        raw,
			Scope:       effScope,
		})
		if err != nil {
			return err
		}
		if gf.jsonOut {
			return writeJSONOut(out, resp)
		}
		_, _ = fmt.Fprintf(out, "Uploaded & installed %s (skills=%d, synced_workspaces=%d)\n",
			resp.Package.PackageID, resp.SkillsCount, len(resp.WorkspaceSyncs))
		return nil

	case "remove", "rm", "uninstall":
		fs := newFlagSet("plugin remove")
		if help, err := parseSubFlags(fs, rest, nil, &gf, "Usage: lyonbruv plugin remove <pkg_id> [--json]", out); help || err != nil {
			return err
		}
		if err := requireAuthHint(cfg); err != nil {
			return err
		}
		if fs.NArg() < 1 || strings.TrimSpace(fs.Arg(0)) == "" {
			return fmt.Errorf("usage: lyonbruv plugin remove <pkg_id>")
		}
		pkgID := strings.TrimSpace(fs.Arg(0))
		if err := client.RemoveMarketPackage(ctx, pkgID); err != nil {
			return err
		}
		if gf.jsonOut {
			return writeJSONOut(out, map[string]any{"removed": pkgID})
		}
		_, _ = fmt.Fprintf(out, "Removed package %s\n", pkgID)
		return nil

	default:
		return fmt.Errorf("unknown plugin subcommand %q (expected: market|list|install|upload|remove)", sub)
	}
}

func writeJSONOut(out io.Writer, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, string(b))
	return err
}
