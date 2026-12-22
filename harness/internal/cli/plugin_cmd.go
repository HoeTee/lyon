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

func cmdPlugin(ctx context.Context, client *Client, gf globalFlags, args []string, out io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		_, _ = fmt.Fprintln(out, `Usage:
  lysen plugin market                                      List curated capability presets
  lysen plugin list                                        List installed capability packages
  lysen plugin install <preset|github:owner/repo[@ref]> [--scope USER|GLOBAL]
  lysen plugin install --mcp-url <url> [--name <n>] [--auth-token <tok>] [--transport STREAMABLE_HTTP|HTTP_SSE] [--scope USER|GLOBAL]
  lysen plugin upload <file.zip|file.tar.gz|SKILL.md> [--id <pkg_id>] [--name <display>] [--scope USER|GLOBAL]
  lysen plugin remove <pkg_id>`)
		return nil
	}

	sub := strings.ToLower(args[0])
	rest := args[1:]

	switch sub {
	case "market", "presets":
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
		pkgs, err := client.ListMarketPackages(ctx)
		if err != nil {
			return err
		}
		if gf.jsonOut {
			return writeJSONOut(out, map[string]any{"packages": pkgs})
		}
		if len(pkgs) == 0 {
			_, _ = fmt.Fprintln(out, "No packages installed. Run 'lysen plugin market' or open /market in TUI.")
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
		req := MarketInstallReq{RequestID: NewUUIDv7()}
		var target string
		for i := 0; i < len(rest); i++ {
			a := rest[i]
			switch {
			case a == "--scope" && i+1 < len(rest):
				i++
				req.Scope = strings.ToUpper(strings.TrimSpace(rest[i]))
			case a == "--global":
				req.Scope = "GLOBAL"
			case a == "--mcp-url" && i+1 < len(rest):
				i++
				req.MCPURL = rest[i]
			case (a == "--name" || a == "--mcp-name") && i+1 < len(rest):
				i++
				req.MCPName = rest[i]
			case (a == "--auth-token" || a == "--token") && i+1 < len(rest):
				i++
				req.AuthToken = rest[i]
			case a == "--transport" && i+1 < len(rest):
				i++
				req.MCPTransport = rest[i]
			case !strings.HasPrefix(a, "-") && target == "":
				target = a
			default:
				return fmt.Errorf("unknown flag or extra arg %q", a)
			}
		}
		if req.MCPURL == "" {
			if target == "" {
				return fmt.Errorf("usage: lysen plugin install <preset|github:owner/repo[@ref]> [--scope USER|GLOBAL]")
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
		var filePath, pkgID, displayName, scope string
		for i := 0; i < len(rest); i++ {
			a := rest[i]
			switch {
			case a == "--id" && i+1 < len(rest):
				i++
				pkgID = rest[i]
			case a == "--name" && i+1 < len(rest):
				i++
				displayName = rest[i]
			case a == "--scope" && i+1 < len(rest):
				i++
				scope = strings.ToUpper(strings.TrimSpace(rest[i]))
			case a == "--global":
				scope = "GLOBAL"
			case !strings.HasPrefix(a, "-") && filePath == "":
				filePath = a
			default:
				return fmt.Errorf("unknown flag or extra arg %q", a)
			}
		}
		if filePath == "" {
			return fmt.Errorf("usage: lysen plugin upload <file.zip|file.tar.gz|SKILL.md> [--id <pkg_id>] [--name <display>]")
		}
		raw, err := os.ReadFile(filePath)
		if err != nil {
			return fmt.Errorf("read %s: %w", filePath, err)
		}
		resp, err := client.UploadMarketPackage(ctx, MarketUploadReq{
			RequestID:   NewUUIDv7(),
			PackageID:   pkgID,
			DisplayName: displayName,
			Filename:    filepath.Base(filePath),
			Data:        raw,
			Scope:       scope,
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
		if len(rest) == 0 || strings.TrimSpace(rest[0]) == "" {
			return fmt.Errorf("usage: lysen plugin remove <pkg_id>")
		}
		pkgID := strings.TrimSpace(rest[0])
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
