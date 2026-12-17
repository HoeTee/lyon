package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/king-ly01/lyonex/internal/agents"
	"github.com/king-ly01/lyonex/internal/config"
	"github.com/king-ly01/lyonex/internal/hooks"
	"github.com/king-ly01/lyonex/internal/i18n"
	"github.com/king-ly01/lyonex/internal/mcp"
	"github.com/king-ly01/lyonex/internal/skills"
	"github.com/king-ly01/lyonex/internal/tools"
	"github.com/king-ly01/lyonex/internal/ui"
)

func (a *app) selectAction(title string, items []ui.SelectItem) (int, error) {
	if !a.term.TTY() || len(items) == 0 {
		return -1, nil
	}
	index, _, cancel, err := a.term.SelectOne(title, items, false)
	if cancel || err != nil {
		return -1, err
	}
	return index, nil
}

func (a *app) confirmAction(label string) (bool, error) {
	index, err := a.selectAction(label, []ui.SelectItem{{Label: "Done"}, {Label: label}})
	return index == 1, err
}

func (a *app) reloadLocal() error {
	loaded, serr := skills.Discover(a.workspace)
	a.skills, a.engine.Skills = loaded, loaded
	defs, aerr := agents.Discover(a.workspace)
	a.agents, a.engine.Agents = defs, defs
	herr := a.hooks.Reload(a.workspace)
	if herr != nil && a.hooks.Workspace() != a.workspace {
		a.hooks, _ = hooks.LoadGlobal(a.workspace)
		if a.hooks == nil {
			a.hooks = &hooks.Manager{}
			a.hooks.SetWorkspace(a.workspace)
		}
		a.engine.HooksManager = a.hooks
	}
	return errors.Join(serr, aerr, herr)
}

func mcpConfigFingerprint(cfg map[string]config.MCPServerConfig) string {
	names := make([]string, 0, len(cfg))
	for name := range cfg {
		names = append(names, name)
	}
	slices.Sort(names)

	type canonicalServer struct {
		Name      string   `json:"name"`
		Command   string   `json:"command,omitempty"`
		Args      []string `json:"args,omitempty"`
		Env       []string `json:"env,omitempty"`
		URL       string   `json:"url,omitempty"`
		BearerEnv string   `json:"bearer_env,omitempty"`
		Headers   []string `json:"headers,omitempty"`
		Disabled  bool     `json:"disabled,omitempty"`
	}
	entries := make([]canonicalServer, 0, len(names))
	for _, name := range names {
		srv := cfg[name]
		envPairs := make([]string, 0, len(srv.Env))
		for k, v := range srv.Env {
			envPairs = append(envPairs, k+"="+v)
		}
		slices.Sort(envPairs)
		headerPairs := make([]string, 0, len(srv.Headers))
		for k, v := range srv.Headers {
			headerPairs = append(headerPairs, k+":"+v)
		}
		slices.Sort(headerPairs)
		entries = append(entries, canonicalServer{
			Name:      name,
			Command:   srv.Command,
			Args:      srv.Args,
			Env:       envPairs,
			URL:       srv.URL,
			BearerEnv: srv.BearerEnv,
			Headers:   headerPairs,
			Disabled:  srv.Disabled,
		})
	}
	raw, _ := json.Marshal(entries)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (a *app) syncMCP(force bool) error {
	cfg, err := config.LoadMCPConfigs(a.workspace)
	fp := ""
	if err == nil {
		fp = mcpConfigFingerprint(cfg)
		if !force && a.mcpLoaded && a.mcp != nil && fp == a.mcpFingerprint {
			return nil
		}
	}
	if err != nil {
		err = fmt.Errorf("load MCP config: %w", err)
	}
	if closeErr := a.mcp.Close(); closeErr != nil {
		fmt.Fprintf(a.stderr, "warning: close MCP: %v\n", closeErr)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	mgr, errs := mcp.StartAll(ctx, cfg)
	for _, startErr := range errs {
		err = errors.Join(err, fmt.Errorf("MCP server: %w", startErr))
	}
	a.mcp = mgr
	if fp != "" {
		a.mcpFingerprint = fp
		a.mcpLoaded = true
	} else {
		a.mcpFingerprint = ""
		a.mcpLoaded = false
	}
	a.registry = tools.NewDefaultRegistry()
	mgr.RegisterTools(a.registry)
	a.engine.Registry = a.registry
	return err
}

func (a *app) reloadMCP() error {
	return a.syncMCP(true)
}

func (a *app) cmdHooks(arg string) error {
	if !strings.EqualFold(strings.TrimSpace(arg), "reload") {
		pre, post := a.hooks.Rules()
		show := func(event string, rules []hooks.LoadedRule) {
			fmt.Fprintf(a.stdout, "%s (%d)\n", event, len(rules))
			for _, r := range rules {
				fmt.Fprintf(a.stdout, "  [%s] matcher=%q command=%q timeout_ms=%d disabled=%t\n", r.Scope, r.Matcher, r.Command, r.TimeoutMS, r.Disabled)
			}
		}
		show("pre_tool", pre)
		show("post_tool", post)
		if ok, err := a.confirmAction("Reload hooks"); !ok {
			return err
		}
	}
	if err := a.hooks.Reload(a.workspace); err != nil {
		return err
	}
	fmt.Fprintln(a.stdout, "Hooks reloaded")
	return nil
}

func (a *app) cmdAgents() error {
	fmt.Fprintf(a.stdout, "Custom Agents (%d)\n", len(a.agents))
	var items []ui.SelectItem
	for _, def := range a.agents {
		fmt.Fprintf(a.stdout, "  %s [%s] mode=%s model=%s tools=%s\n    %s (%s)\n", def.Name, def.Scope, def.Mode, def.Model, strings.Join(def.Tools, ", "), def.Description, def.Path)
		items = append(items, ui.SelectItem{Label: def.Name, Description: def.Description})
	}
	i, err := a.selectAction("View agent system prompt", items)
	if i >= 0 {
		fmt.Fprintln(a.stdout, a.agents[i].SystemPrompt)
	}
	return err
}

func (a *app) cmdMCPs(arg string) error {
	if !strings.EqualFold(strings.TrimSpace(arg), "reload") {
		statuses := a.mcp.ServerStatuses()
		fmt.Fprintf(a.stdout, "MCP servers (%d)\n", len(statuses))
		var items []ui.SelectItem
		for _, s := range statuses {
			line := fmt.Sprintf("  %s: connected=%t disabled=%t tools=%d", s.Name, s.Connected, s.Disabled, s.ToolCount)
			if s.Transport != "" {
				line += " transport=" + s.Transport
			}
			if redacted := redactURL(s.URL); redacted != "" {
				line += " url=" + redacted
			}
			fmt.Fprintf(a.stdout, "%s error=%q\n", line, s.Error)
			items = append(items, ui.SelectItem{Label: s.Name})
		}
		items = append(items, ui.SelectItem{Label: "Reload MCP servers"})
		i, err := a.selectAction("MCP servers", items)
		if i < 0 {
			return err
		}
		if i < len(statuses) {
			server := regexp.MustCompile(`[^a-zA-Z0-9_-]`).ReplaceAllString(statuses[i].Name, "_")
			for _, name := range a.registry.Names() {
				if strings.HasPrefix(name, "mcp__"+server+"__") {
					if tool, ok := a.registry.Get(name); ok && tool != nil {
						fmt.Fprintf(a.stdout, "  %s: %s\n", name, tool.Description())
					}
				}
			}
			return nil
		}
	}
	if err := a.reloadMCP(); err != nil {
		return err
	}
	fmt.Fprintln(a.stdout, "MCP servers reloaded")
	return nil
}

func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	u.User = nil
	return u.String()
}

func (a *app) cmdPlugins(arg string) error {
	if !strings.EqualFold(strings.TrimSpace(arg), "reload") {
		pre, post := a.hooks.Rules()
		fmt.Fprintf(a.stdout, "Lyonex native extensions\n  MCP servers: %d (/mcps)\n  Hooks: %d pre_tool, %d post_tool (/hooks)\n  Custom Agents: %d (/agents)\n  Skills: %d (/skills)\n", len(a.mcp.ServerStatuses()), len(pre), len(post), len(a.agents), len(a.skills))
		if ok, err := a.confirmAction("Reload all extensions"); !ok {
			return err
		}
	}
	err := errors.Join(a.reloadLocal(), a.reloadMCP())
	if err == nil {
		fmt.Fprintln(a.stdout, "Lyonex extensions reloaded")
	}
	return err
}

func (a *app) cmdSwarm(goal string) error {
	if a.engine.CurrentClient() == nil {
		fmt.Fprintln(a.stdout, i18n.T(a.lang, "no_model_hint"))
		return nil
	}
	if goal == "" {
		if !a.term.TTY() {
			return errors.New("usage: /swarm <goal>")
		}
		value, cancel, err := a.term.ReadLine("Swarm goal: ", "", false)
		if err != nil || cancel || strings.TrimSpace(value) == "" {
			return err
		}
		goal = strings.TrimSpace(value)
	}
	a.runAgentTurn(`Act as the swarm coordinator.
1. Break the goal into sub-tasks and track them with update_tasks.
2. Use delegate for independent workers in parallel, using worktree isolation for edits as needed.
3. Review and integrate worker findings, verify the result, and update task status.
4. Report consolidated results and any unresolved issues.

Goal: ` + goal)
	return nil
}
