package cli

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"strings"
)

func cmdRepo(ctx context.Context, client *Client, cfg Config, gf globalFlags, args []string, out io.Writer) error {
	const rootUsage = "Usage: lyonbruv repo <list|connect|clone|use|push|pr> [--json]"
	if len(args) > 0 && isHelpArg(args[0]) {
		_, _ = fmt.Fprintln(out, rootUsage)
		return nil
	}
	if len(args) == 0 || args[0] == "list" || strings.HasPrefix(args[0], "-") {
		rest := args
		if len(args) > 0 && args[0] == "list" {
			rest = args[1:]
		}
		fs := newFlagSet("repo list")
		if help, err := parseSubFlags(fs, rest, nil, &gf, "Usage: lyonbruv repo [list] [--json]", out); help || err != nil {
			return err
		}
		if err := requireAuthHint(cfg); err != nil {
			return err
		}
		conns, err := client.ListGitConnections(ctx)
		if err != nil {
			return err
		}
		if gf.jsonOut {
			return writeJSON(out, map[string]any{"connections": conns})
		}
		if len(conns) == 0 {
			_, _ = fmt.Fprintln(out, "No Git connections yet. Run: lyonbruv repo connect --provider github --token <PAT>")
			return nil
		}
		_, _ = fmt.Fprintln(out, "Saved Git Connections:")
		for _, c := range conns {
			_, _ = fmt.Fprintf(out, "  %s  %s (%s)  @%s  token=%s  scopes=%s\n",
				c.ConnID, c.Provider, c.Host, c.Username, c.TokenHint, emptyDash(c.Scopes))
		}
		return nil
	}

	switch args[0] {
	case "connect":
		fs := newFlagSet("repo connect")
		provider := fs.String("provider", "github", "Provider: github|gitlab|gitee|generic")
		host := fs.String("host", "", "Optional self-hosted Git domain")
		token := fs.String("token", "", "Personal Access Token (PAT)")
		if help, err := parseSubFlags(fs, args[1:], nil, &gf, "Usage: lyonbruv repo connect [--provider github|gitlab|gitee|generic] [--host <domain>] [--token <PAT>] [--json]", out); help || err != nil {
			return err
		}
		if err := requireAuthHint(cfg); err != nil {
			return err
		}
		tok := strings.TrimSpace(*token)
		if tok == "" {
			var err error
			tok, err = readPasswordPrompt(out, fmt.Sprintf("%s Personal Access Token: ", *provider))
			if err != nil {
				return err
			}
		}
		conn, err := client.SaveGitConnection(ctx, *provider, *host, tok)
		if err != nil {
			return err
		}
		if gf.jsonOut {
			return writeJSON(out, conn)
		}
		_, _ = fmt.Fprintf(out, "Connected %s (%s) as @%s (id=%s · token=%s)\n",
			conn.Provider, conn.Host, conn.Username, conn.ConnID, conn.TokenHint)
		return nil

	case "clone":
		fs := newFlagSet("repo clone")
		wid := fs.String("workspace", "", "Target workspace ID")
		branch := fs.String("branch", "", "Branch to checkout")
		connID := fs.String("conn", "", "Optional Git connection ID")
		if help, err := parseSubFlags(fs, args[1:], nil, &gf, "Usage: lyonbruv repo clone --workspace <wid> <owner/repo|https://...> [--branch main] [--json]", out); help || err != nil {
			return err
		}
		if err := requireAuthHint(cfg); err != nil {
			return err
		}
		if fs.NArg() == 0 {
			return fmt.Errorf("usage: lyonbruv repo clone --workspace <wid> <owner/repo|https://...> [--branch main]")
		}
		targetWID := strings.TrimSpace(*wid)
		if targetWID == "" {
			return fmt.Errorf("--workspace is required (or run '/repo clone <owner/repo>' inside TUI)")
		}
		rp, err := client.CloneWorkspaceRepo(ctx, targetWID, fs.Arg(0), *branch, *connID)
		if err != nil {
			return err
		}
		if gf.jsonOut {
			return writeJSON(out, rp)
		}
		_, _ = fmt.Fprintf(out, "Mounted %s/%s@%s -> %s (active writable, other repos read-only)\n",
			rp.Owner, rp.Name, rp.ActiveBranch, rp.MountDir)
		return nil

	case "use":
		fs := newFlagSet("repo use")
		wid := fs.String("workspace", "", "Workspace ID")
		if help, err := parseSubFlags(fs, args[1:], nil, &gf, "Usage: lyonbruv repo use --workspace <wid> <repo_id|name> [--json]", out); help || err != nil {
			return err
		}
		if err := requireAuthHint(cfg); err != nil {
			return err
		}
		if *wid == "" || fs.NArg() == 0 {
			return fmt.Errorf("usage: lyonbruv repo use --workspace <wid> <repo_id|name>")
		}
		repos, err := client.SetActiveWorkspaceRepo(ctx, *wid, fs.Arg(0))
		if err != nil {
			return err
		}
		if gf.jsonOut {
			return writeJSON(out, repos)
		}
		for _, r := range repos {
			mark := "[RO]"
			if r.IsActive {
				mark = "[RW ★]"
			}
			_, _ = fmt.Fprintf(out, "  %s %s/%s@%s (%s)\n", mark, r.Owner, r.Name, r.ActiveBranch, r.MountDir)
		}
		return nil

	case "push":
		fs := newFlagSet("repo push")
		wid := fs.String("workspace", "", "Workspace ID")
		repoID := fs.String("repo", "", "Repo ID or name (defaults to active repo)")
		branch := fs.String("branch", "", "Target working branch")
		forceDef := fs.Bool("force-default", false, "Allow pushing to default branch")
		if help, err := parseSubFlags(fs, args[1:], map[string]bool{"force-default": true}, &gf, "Usage: lyonbruv repo push --workspace <wid> [--repo <id>] [--branch <name>] [--force-default] [--json]", out); help || err != nil {
			return err
		}
		if err := requireAuthHint(cfg); err != nil {
			return err
		}
		if *wid == "" {
			return fmt.Errorf("--workspace is required")
		}
		res, err := client.PushWorkspaceRepo(ctx, *wid, *repoID, *branch, *forceDef)
		if err != nil {
			return err
		}
		if gf.jsonOut {
			return writeJSON(out, res)
		}
		_, _ = fmt.Fprintf(out, "Pushed %v -> branch %v\n", res["repo"], res["branch"])
		return nil

	case "pr":
		fs := newFlagSet("repo pr")
		wid := fs.String("workspace", "", "Workspace ID")
		repoID := fs.String("repo", "", "Repo ID or name")
		title := fs.String("title", "", "Pull Request title")
		body := fs.String("body", "", "Pull Request description")
		head := fs.String("head", "", "Head branch")
		base := fs.String("base", "", "Base branch")
		if help, err := parseSubFlags(fs, args[1:], nil, &gf, `Usage: lyonbruv repo pr --workspace <wid> --title "..." [--head branch] [--base main] [--json]`, out); help || err != nil {
			return err
		}
		if err := requireAuthHint(cfg); err != nil {
			return err
		}
		if *wid == "" || strings.TrimSpace(*title) == "" {
			return fmt.Errorf("usage: lyonbruv repo pr --workspace <wid> --title \"...\" [--head branch] [--base main]")
		}
		res, err := client.CreateWorkspaceRepoPR(ctx, *wid, *repoID, *title, *body, *head, *base)
		if err != nil {
			return err
		}
		if gf.jsonOut {
			return writeJSON(out, res)
		}
		_, _ = fmt.Fprintf(out, "Created PR #%v: %v\n", res["number"], res["url"])
		return nil

	default:
		return fmt.Errorf("usage: lyonbruv repo <connect|list|clone|use|push|pr>")
	}
}

// handleRepoCommand handles `/repo ...` inside the interactive TUI/REPL.
func (r *REPL) handleRepoCommand(ctx context.Context, args []string) error {
	wid := r.activeWorkspaceID()
	if len(args) == 0 || args[0] == "list" {
		conns, _ := r.client.ListGitConnections(ctx)
		if len(conns) > 0 {
			r.printf("已绑定 Git 账号:\n")
			for _, c := range conns {
				r.printf("  - %s (%s) @%s [%s]\n", c.Provider, c.Host, c.Username, c.TokenHint)
			}
		} else {
			r.printf("尚未绑定 Git 账号（可使用 /repo connect github <PAT>）\n")
		}
		if wid != "" {
			repos, err := r.client.ListWorkspaceRepos(ctx, wid)
			if err == nil && len(repos) > 0 {
				r.printf("当前工作区 (%s) 已挂载仓库:\n", wid)
				for _, rp := range repos {
					perm := "只读 [RO]"
					if rp.IsActive {
						perm = "可写 ★ [RW]"
					}
					r.printf("  - %s/%s@%s  (%s)  %s\n", rp.Owner, rp.Name, rp.ActiveBranch, rp.MountDir, perm)
				}
				return nil
			}
		}
		r.printf("当前工作区暂无挂载仓库。使用 /repo clone <owner/repo> [branch] 挂载。\n")
		return nil
	}

	switch strings.ToLower(args[0]) {
	case "connect":
		if len(args) < 2 {
			return fmt.Errorf("usage: /repo connect [github|gitlab|gitee] <PAT>")
		}
		prov, tok := "github", args[1]
		if len(args) >= 3 {
			prov, tok = strings.ToLower(args[1]), args[2]
		}
		conn, err := r.client.SaveGitConnection(ctx, prov, "", tok)
		if err != nil {
			return err
		}
		r.printf("✓ 已加密绑定 %s (@%s · %s)\n", conn.Provider, conn.Username, conn.TokenHint)
		return nil

	case "clone":
		if len(args) < 2 {
			return fmt.Errorf("usage: /repo clone <owner/repo|https://...> [branch]")
		}
		targetWID := r.cloudWorkspaceID
		if r.executionMode == "LOCAL" && r.localWorkspaceID != "" {
			targetWID = r.localWorkspaceID
		}
		if targetWID == "" {
			// Wake cloud workspace on demand when cloning into cloud
			if err := r.cloudCommand(ctx, "wake"); err != nil {
				return fmt.Errorf("wake cloud workspace for clone: %w", err)
			}
			targetWID = r.cloudWorkspaceID
		}
		branch := ""
		if len(args) >= 3 {
			branch = args[2]
		}
		rp, err := r.client.CloneWorkspaceRepo(ctx, targetWID, args[1], branch, "")
		if err != nil {
			return err
		}
		r.mu.Lock()
		r.activeRepo = rp.Owner + "/" + rp.Name + "@" + rp.ActiveBranch
		r.mu.Unlock()
		r.printf("✓ 已挂载 %s/%s@%s -> %s（当前可写，同工作区其余仓库自动只读保护）\n",
			rp.Owner, rp.Name, rp.ActiveBranch, rp.MountDir)
		return nil

	case "use":
		if len(args) < 2 {
			return fmt.Errorf("usage: /repo use <repo_name|repo_id>")
		}
		if wid == "" {
			return fmt.Errorf("no active workspace")
		}
		repos, err := r.client.SetActiveWorkspaceRepo(ctx, wid, args[1])
		if err != nil {
			return err
		}
		for _, rp := range repos {
			if rp.IsActive {
				r.mu.Lock()
				r.activeRepo = rp.Owner + "/" + rp.Name + "@" + rp.ActiveBranch
				r.mu.Unlock()
				r.printf("✓ 已切换活跃可写仓库为 %s/%s@%s（其余仓库已设为只读）\n", rp.Owner, rp.Name, rp.ActiveBranch)
				return nil
			}
		}
		return nil

	case "push":
		if wid == "" {
			return fmt.Errorf("no active workspace")
		}
		branch := ""
		if len(args) >= 2 {
			branch = args[1]
		}
		res, err := r.client.PushWorkspaceRepo(ctx, wid, "", branch, false)
		if err != nil {
			return err
		}
		r.printf("✓ 已推送 %v -> 分支 %v\n", res["repo"], res["branch"])
		return nil

	case "pr":
		if len(args) < 2 {
			return fmt.Errorf("usage: /repo pr <PR标题>")
		}
		if wid == "" {
			return fmt.Errorf("no active workspace")
		}
		title := strings.Join(args[1:], " ")
		res, err := r.client.CreateWorkspaceRepoPR(ctx, wid, "", title, "", "", "")
		if err != nil {
			return err
		}
		r.printf("✓ 已创建 PR #%v: %v\n", res["number"], res["url"])
		return nil

	default:
		return fmt.Errorf("usage: /repo [list | connect <github|gitlab|gitee> <PAT> | clone <owner/repo> [branch] | use <name> | push [branch] | pr <title>]")
	}
}

func (r *REPL) handleAccountCommand(ctx context.Context) error {
	me, err := r.client.AuthMe(ctx)
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.username = cmp.Or(me.Username, me.UserID)
	r.userRole = me.Role
	r.mu.Unlock()
	r.printf("当前账号: @%s (user_id=%s · role=%s)\n", cmp.Or(me.Username, me.UserID), me.UserID, me.Role)
	if me.Email != "" {
		r.printf("邮箱: %s\n", me.Email)
	}
	for _, id := range me.Identities {
		r.printf("已绑定: %s (%s)\n", id.Provider, cmp.Or(id.Username, id.Email))
	}
	return nil
}

func (r *REPL) handleLogoutCommand(ctx context.Context) error {
	if r.client != nil && strings.TrimSpace(r.cfg.UserAPIKey) != "" {
		_ = r.client.AuthLogout(ctx)
	}
	r.daemon.Stop()
	stopLocalDaemonForAccountChange()
	r.cfg.UserAPIKey = ""
	diskCfg, err := LoadDiskConfig(r.cfgPath)
	if err != nil {
		return err
	}
	diskCfg.UserAPIKey = ""
	if err := SaveConfig(r.cfgPath, diskCfg); err != nil {
		return err
	}
	r.printf("已退出登录并停止本地 ws-daemon，下次运行 lyonbruv 将重新登录。\n")
	return nil
}
