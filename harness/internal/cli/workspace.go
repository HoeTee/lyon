package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/king-ly01/lyon-harness/internal/ui"
)

func turnTarget(mode, local, cloud string) string {
	switch mode {
	case "LOCAL":
		return local
	case "CLOUD":
		return cloud
	}
	return ""
}

func turnOptionsForModel(model string) map[string]any {
	model = strings.TrimSpace(model)
	if model == "" {
		return nil
	}
	return map[string]any{"model": model}
}

// Interactive and one-shot sessions share the same workspace and resume rules.
// Bare `lyonbruv` ALWAYS creates a clean new session (no implicit Project Thread hijack).
// persistAnchor controls whether sessions.json is updated for `-c`/`--continue` (true for
// interactive sessions or explicit `-c`/`--session`, false for isolated `-p`/`review` runs).
func startSession(ctx context.Context, c *Client, cfg Config, gf globalFlags, persistAnchor bool, notices io.Writer) (REPLOptions, error) {
	o := REPLOptions{
		Client: c, Config: cfg, ConfigPath: firstNonEmpty(gf.configPath, DefaultConfigPath()), AutoApprove: gf.autoApprove,
		Inline: gf.inline, DefaultModel: gf.modelID, ModelOverride: gf.modelID, SessionID: gf.sessionID,
		ExecutionMode: "AUTO", WSManual: gf.noDaemon, WSBinary: gf.wsDaemonBin,
	}
	kind := "LOCAL"
	if gf.cloud {
		kind = "CLOUD"
		o.ExecutionMode = "CLOUD"
	} else if gf.localSet {
		o.ExecutionMode = "LOCAL"
	}
	dir, err := filepath.Abs(gf.localDir)
	if !gf.cloud {
		dir, err = validateLocalDir(gf.localDir)
	}
	if err != nil {
		return o, err
	}
	cached := false
	if o.SessionID == "" && gf.continueLast {
		if saved, ok := loadWorkspaceSession(dir); ok {
			o.SessionID, o.BotID, o.ThreadID = saved.SessionID, saved.BotID, saved.ThreadID
			cached = true
		}
	}
	if o.SessionID != "" && (o.ThreadID == "" || o.BotID == "") {
		bots, err := c.ListBots(ctx, o.SessionID)
		if cached && isNotFoundErr(err) {
			fmt.Fprintf(notices, "[continue] cached session %s not found; starting a fresh session\n", o.SessionID)
			o.SessionID = ""
			cached = false
		} else if err != nil {
			return o, fmt.Errorf("list bots for session %s: %w", o.SessionID, err)
		} else {
			for _, b := range bots {
				if b.IsPrimary || o.BotID == "" {
					o.BotID, o.BotSlug, o.ThreadID = b.BotID, b.Slug, firstNonEmpty(b.ThreadID, b.MainThreadID)
					if b.IsPrimary {
						break
					}
				}
			}
		}
	}
	attach := !gf.cloud && (gf.localSet || !gf.noDaemon)
	if o.ExecutionMode == "AUTO" && attach {
		if _, err := ResolveWSDaemonBinary(gf.wsDaemonBin, cfg.WSDaemonBin); err != nil {
			msg := "ws-daemon not found · using cloud"
			if f, ok := notices.(*os.File); ok && ui.IsTTY(f.Fd()) {
				msg = "\x1b[2m" + msg + "\x1b[0m"
			}
			fmt.Fprintln(notices, msg)
			attach = false
		}
	}
	for {
		ready := false
		if o.SessionID == "" {
			req := CreateSessionReq{ExecutionMode: kind, OSArch: runtime.GOOS + "/" + runtime.GOARCH, WakeCloud: gf.cloud, Model: gf.modelID}
			if !gf.cloud {
				req.LocalRootHint = dir
			}
			resp, err := c.CreateSession(ctx, req)
			if err != nil {
				return o, fmt.Errorf("create session: %w", err)
			}
			o.SessionID, o.BotID, o.ThreadID = resp.GetSessionID(), resp.GetBotID(), resp.GetThreadID()
			o.CloudWorkspaceID = resp.CloudWorkspaceID
			if resp.Session != nil {
				o.CloudWorkspaceID = firstNonEmpty(o.CloudWorkspaceID, resp.Session.CloudWorkspaceID)
			}
			if gf.cloud || resp.Workspace != nil && resp.Workspace.ExecutionKind == "CLOUD" {
				o.CloudWorkspaceID = firstNonEmpty(o.CloudWorkspaceID, resp.GetWorkspaceID())
				status := resp.Status
				if resp.Workspace != nil {
					status = firstNonEmpty(resp.Workspace.Status, status)
				}
				ready = status == "RUNNING" && o.CloudWorkspaceID != ""
			}
		}
		if o.ThreadID == "" {
			return o, fmt.Errorf("could not resolve thread_id for session %s", o.SessionID)
		}
		if attach {
			local := LocalDaemonOptions{SessionID: o.SessionID, RootDir: dir, FlagBinPath: o.WSBinary, CfgBinPath: cfg.WSDaemonBin, NoDaemon: o.WSManual, Persistent: !gf.ephemeralDaemon}
			d, wid, tid, err := c.attachLocal(ctx, local, o.BotID, o.ThreadID)
			if cached && isNotFoundErr(err) {
				fmt.Fprintf(notices, "[continue] cached session %s expired; starting a fresh session\n", o.SessionID)
				cached = false
				o.SessionID = ""
				continue
			}
			if err != nil {
				return o, err
			}
			o.LocalDaemon, o.LocalWorkspaceID, o.ThreadID, o.LocalRootDir = d, wid, tid, dir
		} else if !ready && (gf.cloud || !gf.noDaemon) {
			ws, err := c.wakeReady(ctx, o.SessionID, o.CloudWorkspaceID, notices)
			if err != nil {
				return o, err
			}
			o.CloudWorkspaceID = ws.WorkspaceID
		}
		break
	}
	if persistAnchor {
		saveWorkspaceSession(dir, workspaceSessionEntry{SessionID: o.SessionID, BotID: o.BotID, ThreadID: o.ThreadID, WorkspaceID: firstNonEmpty(o.LocalWorkspaceID, o.CloudWorkspaceID)})
	}
	return o, nil
}

func (c *Client) attachLocal(ctx context.Context, opts LocalDaemonOptions, _, thread string) (*LocalDaemon, string, string, error) {
	d, pair, err := PairAndStartLocalDaemon(ctx, c, opts)
	if err != nil {
		return nil, "", "", fmt.Errorf("pair/start local workspace: %w", err)
	}
	if pairWorkspaceID(pair) == "" {
		d.Stop()
		return nil, "", "", errors.New("missing local workspace ID")
	}
	if err = d.WaitReady(ctx, c, 5*time.Second); err != nil {
		d.Stop()
		return nil, "", "", err
	}
	return d, pair.WorkspaceID, thread, nil
}

func (c *Client) GetWorkspace(ctx context.Context, id string) (*Workspace, error) {
	var result struct {
		Workspace
		Nested *Workspace `json:"workspace"`
	}
	err := c.doJSON(ctx, "GET", "/v1/workspaces/"+url.PathEscape(id), nil, &result)
	if isNotFoundErr(err) {
		// Earlier gateways expose the read-only tree probe, but no workspace detail route.
		err = c.PingWorkspace(ctx, id)
		var api *APIError
		if err == nil {
			return &Workspace{WorkspaceID: id, Status: "RUNNING"}, nil
		}
		if errors.As(err, &api) && api.Code == "WORKSPACE_OFFLINE" {
			return &Workspace{WorkspaceID: id, Status: "OFFLINE"}, nil
		}
	}
	if err != nil {
		return nil, err
	}
	if result.Nested != nil {
		result.Workspace = *result.Nested
	}
	result.WorkspaceID = firstNonEmpty(result.WorkspaceID, id)
	return &result.Workspace, nil
}

func (c *Client) wakeReady(ctx context.Context, sid, id string, out io.Writer) (*Workspace, error) {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	fmt.Fprintln(out, "正在唤醒云电脑…")
	resp, err := c.wakeComputer(ctx, sid)
	if err != nil {
		return nil, fmt.Errorf("wake cloud workspace: %w", err)
	}
	id = firstNonEmpty(resp.GetWorkspaceID(), id)
	if id == "" {
		return nil, errors.New("cloud wake response missing workspace ID")
	}
	ws := &Workspace{WorkspaceID: id, Status: resp.GetStatus()}
	last := ""
	for {
		switch ws.Status {
		case "RUNNING", "ONLINE":
			return ws, nil
		case "ERROR", "FAILED", "DELETED", "TERMINATED":
			return nil, fmt.Errorf("cloud workspace %s: %s", id, ws.Status)
		}
		if last != ws.Status {
			fmt.Fprintf(out, "Cloud %s: %s\n", id, ws.Status)
			last = ws.Status
		}
		if err := sleepContext(ctx, 500*time.Millisecond); err != nil {
			return nil, fmt.Errorf("cloud workspace %s (%s): %w", id, last, err)
		}
		ws, err = c.GetWorkspace(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("cloud workspace %s: %w", id, err)
		}
	}
}

func (r *REPL) workspaceCommand(ctx context.Context, arg string) error {
	if arg == "" {
		if !r.term.TTY() {
			r.printf("Workspace: %s · %s (auto | local | cloud | wake-cloud | attach-local)\n", r.executionMode, r.workspaceSummary())
			return nil
		}
		items := []ui.SelectItem{{Label: "auto", Value: "auto", Description: "Local + Cloud 共存"}, {Label: "local", Value: "local", Description: "优先本机目录"}, {Label: "cloud", Value: "cloud", Description: "优先云电脑并自动唤醒"}, {Label: "wake-cloud", Value: "wake-cloud", Description: "立即唤醒云电脑"}, {Label: "attach-local", Value: "attach-local", Description: "挂载当前目录"}}
		for i := range items {
			items[i].Selected = strings.EqualFold(items[i].Value, r.executionMode)
		}
		_, item, cancel, err := r.term.SelectOne("/workspace", items, false)
		if cancel || err != nil {
			return err
		}
		arg = item.Value
	}
	switch strings.ToLower(arg) {
	case "auto":
		r.executionMode = "AUTO"
		r.printf("Workspace: AUTO · %s\n", r.workspaceSummary())
		return nil
	case "local":
		return r.useLocal(ctx, "")
	case "attach-local":
		return r.useLocal(ctx, ".")
	case "cloud":
		return r.wakeCloudWorkspace(ctx, true)
	case "wake-cloud":
		return r.wakeCloudWorkspace(ctx, false)
	}
	return errors.New("usage: /workspace auto|local|cloud|wake-cloud|attach-local")
}

func (r *REPL) wakeCloudWorkspace(ctx context.Context, switchMode bool) error {
	ws, err := r.client.wakeReady(ctx, r.sessionID, r.cloudWorkspaceID, r.out)
	if err != nil {
		return err
	}
	r.mu.Lock()
	if switchMode {
		r.executionMode = "CLOUD"
	}
	r.cloudWorkspaceID = ws.WorkspaceID
	r.workspace("CLOUD", ws.WorkspaceID, ws.Status)
	r.mu.Unlock()
	r.printf("Cloud workspace ready: %s (%s)\n", ws.WorkspaceID, ws.Status)
	return nil
}

func (r *REPL) cloudCommand(ctx context.Context, arg string) error {
	switch strings.ToLower(arg) {
	case "status":
		if r.cloudWorkspaceID == "" {
			r.printf("Cloud workspace not attached; run /cloud to wake it.\n")
			return nil
		}
		ws, err := r.client.GetWorkspace(ctx, r.cloudWorkspaceID)
		if err != nil {
			return err
		}
		r.printf("Cloud workspace: %s (%s)\n", ws.WorkspaceID, ws.Status)
		return nil
	case "", "wake":
		return r.wakeCloudWorkspace(ctx, true)
	}
	return errors.New("usage: /cloud [wake|status]")
}

func (r *REPL) useLocal(ctx context.Context, dir string) error {
	if dir != "" || r.localWorkspaceID == "" {
		root, err := validateLocalDir(strings.Trim(dir, `"'`))
		if err != nil {
			return err
		}
		if r.localWorkspaceID == "" || root != r.localRootDir {
			opts := LocalDaemonOptions{SessionID: r.sessionID, RootDir: root, FlagBinPath: r.wsBinary, CfgBinPath: r.cfg.WSDaemonBin, NoDaemon: r.wsManual}
			d, wid, tid, err := r.client.attachLocal(ctx, opts, r.activeBotID, r.activeThreadID)
			if err != nil {
				return err
			}
			r.daemon.Stop()
			r.mu.Lock()
			r.daemon, r.localWorkspaceID, r.localRootDir = d, wid, root
			if tid != r.activeThreadID {
				r.activeThreadID = tid
				r.activeTurnID = ""
				r.lastThreadSeq, r.activeTurnRev = 0, 0
				r.updateBot(Bot{BotID: r.activeBotID, Slug: r.activeBotSlug, ThreadID: tid})
			}
			r.workspace("LOCAL", wid, "ONLINE")
			r.mu.Unlock()
		}
	}
	r.executionMode = "LOCAL"
	r.printf("Local workspace: %s (%s)\n", r.localWorkspaceID, r.localRootDir)
	return nil
}
