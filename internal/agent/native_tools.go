package agent

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"

	"github.com/king-ly01/lyonex/internal/agents"
	"github.com/king-ly01/lyonex/internal/i18n"
	"github.com/king-ly01/lyonex/internal/permissions"
	"github.com/king-ly01/lyonex/internal/tools"
)

const (
	maxWorktreeDiffBytes = 8 * 1024
	maxDelegateDepth     = 2
	defaultChildSteps    = 24
)

type worktreeApprovedKey struct{}

func isWorktreeRequest(req tools.DelegateRequest) bool {
	return req.Worktree || strings.EqualFold(strings.TrimSpace(req.Mode), "worktree")
}

func (e *Engine) resolveDelegateReq(raw tools.DelegateRequest) (tools.DelegateRequest, *agents.AgentDef, error) {
	req := raw
	var matched *agents.AgentDef
	if name := strings.TrimSpace(req.Agent); name != "" {
		def, ok := agents.Find(e.Agents, name)
		if !ok {
			var avail []string
			for _, ag := range e.Agents {
				avail = append(avail, ag.Name)
			}
			sort.Strings(avail)
			if len(avail) == 0 {
				return req, nil, fmt.Errorf("custom agent %q not found (no custom agents loaded)", name)
			}
			return req, nil, fmt.Errorf("custom agent %q not found (available: %s)", name, strings.Join(avail, ", "))
		}
		matched = &def
		if !req.Worktree && strings.TrimSpace(req.Mode) == "" && def.Mode != "" {
			req.Mode = def.Mode
		}
		if req.MaxSteps == 0 && def.MaxSteps > 0 {
			req.MaxSteps = def.MaxSteps
		}
	}
	return req, matched, nil
}

func (e *Engine) isDelegateWorktree(tool tools.Tool, rawArgs json.RawMessage) bool {
	if tool == nil || tool.Name() != "delegate" {
		return false
	}
	var req tools.DelegateRequest
	if err := json.Unmarshal(rawArgs, &req); err != nil {
		return false
	}
	resolved, _, err := e.resolveDelegateReq(req)
	if err != nil {
		return isWorktreeRequest(req)
	}
	return isWorktreeRequest(resolved)
}

func (e *Engine) effectiveCapability(tool tools.Tool, rawArgs json.RawMessage) permissions.Capability {
	if tool == nil {
		return permissions.CapRead
	}
	if e.isDelegateWorktree(tool, rawArgs) {
		return permissions.CapWrite
	}
	return tool.Capability()
}

func (e *Engine) loadSkill(name string) (string, error) {
	requested := strings.TrimSpace(name)
	if requested == "" {
		return "", errors.New("skill name cannot be empty")
	}
	for i := range e.Skills {
		skill := e.Skills[i]
		if !strings.EqualFold(strings.TrimSpace(skill.Name), requested) {
			continue
		}

		body := skill.Body
		if strings.TrimSpace(body) == "" && strings.TrimSpace(skill.Path) != "" {
			data, err := os.ReadFile(skill.Path)
			if err != nil {
				return "", fmt.Errorf("read skill %q: %w", skill.Name, err)
			}
			body = string(data)
		}

		var b strings.Builder
		b.WriteString("Skill: ")
		b.WriteString(skill.Name)
		if scope := strings.TrimSpace(skill.Scope); scope != "" {
			b.WriteString(" (")
			b.WriteString(scope)
			b.WriteString(")")
		}
		b.WriteString("\n")
		fmt.Fprintf(&b, "Path: %s\n", skill.Path)
		if description := strings.TrimSpace(skill.Description); description != "" {
			fmt.Fprintf(&b, "Description: %s\n", skill.Description)
		}
		b.WriteString("\n")
		b.WriteString(body)
		return b.String(), nil
	}

	names := make([]string, 0, len(e.Skills))
	for _, skill := range e.Skills {
		if name := strings.TrimSpace(skill.Name); name != "" {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		return "", fmt.Errorf("skill %q not found (no skills loaded)", requested)
	}
	return "", fmt.Errorf("skill %q not found (available: %s)", requested, strings.Join(names, ", "))
}

func (e *Engine) runGit(ctx context.Context, dir string, args ...string) (string, error) {
	gitArgs := append([]string{"-C", dir}, args...)
	cmd := exec.CommandContext(ctx, "git", gitArgs...)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = strings.TrimSpace(stdout.String())
		}
		if detail != "" {
			return strings.TrimRight(stdout.String(), "\r\n"), fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, detail)
		}
		return strings.TrimRight(stdout.String(), "\r\n"), fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return strings.TrimRight(stdout.String(), "\r\n"), nil
}

func filterRegistryTools(reg *tools.Registry, allow []string) *tools.Registry {
	if reg == nil || len(allow) == 0 {
		return reg
	}
	out := tools.NewRegistry()
	for _, name := range allow {
		if t, ok := reg.Get(strings.TrimSpace(name)); ok {
			out.Register(t)
		}
	}
	return out
}

func (e *Engine) delegate(ctx context.Context, rawReq tools.DelegateRequest) (string, error) {
	if e.DelegateDepth >= maxDelegateDepth {
		return "", errors.New("delegate depth limit reached (max depth 2)")
	}
	req, customAgent, err := e.resolveDelegateReq(rawReq)
	if err != nil {
		return "", err
	}
	isWorktree := isWorktreeRequest(req)
	isAuto := strings.EqualFold(strings.TrimSpace(req.Mode), "auto")

	if isWorktree && ctx.Value(worktreeApprovedKey{}) == nil && e.Perms != nil {
		decision, blockedByPlan := e.Perms.Evaluate(permissions.CapWrite)
		switch decision {
		case permissions.Deny:
			if blockedByPlan {
				return "", errors.New(i18n.T(e.Lang, "plan_mode_blocked", "delegate(worktree)"))
			}
			return "", errors.New("worktree delegation denied by permission policy")
		case permissions.Ask:
			choice := ApproveDeny
			if e.Approve != nil {
				rawArgs, _ := json.Marshal(req)
				var err error
				choice, err = e.Approve(ctx, "delegate", permissions.CapWrite, rawArgs)
				if err != nil {
					if ctx.Err() != nil || errors.Is(err, context.Canceled) {
						return "", err
					}
					choice = ApproveDeny
				}
			}
			switch choice {
			case ApproveSession:
				_ = e.Perms.SetRule(permissions.ScopeSession, permissions.CapWrite, permissions.Allow)
			case ApproveOnce:
				// Approved for this call.
			default:
				return "", errors.New(i18n.T(e.Lang, "approval_denied_msg", "delegate"))
			}
		}
	}

	childSteps := defaultChildSteps
	if req.MaxSteps > 0 && req.MaxSteps < childSteps {
		childSteps = req.MaxSteps
	}

	childReg := tools.NewRegistry()
	if e.Registry != nil {
		childReg = e.Registry.CloneWithout("delegate", "task", "ask_question")
	}
	var modelOverride, childSys string
	if customAgent != nil {
		modelOverride = strings.TrimSpace(customAgent.Model)
		childSys = customAgent.SystemPrompt
		if len(customAgent.Tools) > 0 {
			childReg = filterRegistryTools(childReg, customAgent.Tools)
		}
	}

	if !isWorktree {
		childPerms := e.Perms
		if !isAuto {
			var sbOverride permissions.CLIOverrides
			sbOverride.Plan = true
			if e.Perms != nil {
				sbOverride.Sandbox = e.Perms.EffectiveSandbox()
			}
			var perr error
			childPerms, perr = permissions.NewManager(e.Workspace, sbOverride)
			if perr != nil {
				return "", perr
			}
		}
		child := &Engine{
			Client:          e.CurrentClient(),
			Model:           cmp.Or(modelOverride, e.CurrentModel()),
			Workspace:       e.Workspace,
			Lang:            e.Lang,
			Skills:          e.Skills,
			Agents:          e.Agents,
			HooksManager:    e.HooksManager,
			SystemOverride:  childSys,
			Perms:           childPerms,
			Registry:        childReg,
			Approve:         e.Approve,
			DelegateDepth:   e.DelegateDepth + 1,
			MaxStepOverride: childSteps,
		}
		defer func() { e.addUsage(child.snapshotUsage()) }()
		res, err := child.RunTurn(ctx, req.Prompt, Hooks{})
		if err != nil {
			return "", err
		}
		if res == nil {
			return "", errors.New("child agent returned no result")
		}
		return res.Response, nil
	}

	if strings.TrimSpace(e.Workspace) == "" {
		return "", errors.New("worktree mode requires a git repository")
	}
	repoRoot, err := e.runGit(ctx, e.Workspace, "rev-parse", "--show-toplevel")
	if err != nil || strings.TrimSpace(repoRoot) == "" {
		return "", errors.New("worktree mode requires a git repository")
	}
	repoRoot = strings.TrimSpace(repoRoot)

	head, err := e.runGit(ctx, repoRoot, "rev-parse", "--verify", "HEAD")
	if err != nil || strings.TrimSpace(head) == "" {
		if err != nil {
			return "", fmt.Errorf("worktree mode requires a git commit: %w", err)
		}
		return "", errors.New("worktree mode requires a git commit")
	}
	baseHead := strings.TrimSpace(head)

	wtDir, err := os.MkdirTemp("", "lyonex-wt-*")
	if err != nil {
		return "", err
	}
	if _, err := e.runGit(ctx, repoRoot, "worktree", "add", "--detach", wtDir, "HEAD"); err != nil {
		_ = os.RemoveAll(wtDir)
		return "", err
	}
	defer func() {
		_, _ = e.runGit(context.Background(), repoRoot, "worktree", "remove", "--force", wtDir)
		_ = os.RemoveAll(wtDir)
		_, _ = e.runGit(context.Background(), repoRoot, "worktree", "prune")
	}()

	allowWeb := e.Perms != nil && e.Perms.EffectiveRule(permissions.CapWeb) == permissions.Allow
	sbOverride := permissions.CLIOverrides{
		AllowWrite: true,
		AllowShell: true,
		AllowWeb:   allowWeb,
	}
	if e.Perms != nil {
		sbOverride.Sandbox = e.Perms.EffectiveSandbox()
	}
	childPerms, err := permissions.NewManager(wtDir, sbOverride)
	if err != nil {
		return "", err
	}
	childTasks := tools.NewTaskManager()
	defer childTasks.KillAll()

	child := &Engine{
		Client:          e.CurrentClient(),
		Model:           cmp.Or(modelOverride, e.CurrentModel()),
		Workspace:       wtDir,
		Lang:            e.Lang,
		Skills:          e.Skills,
		Agents:          e.Agents,
		HooksManager:    e.HooksManager,
		SystemOverride:  childSys,
		Perms:           childPerms,
		Registry:        childReg,
		Tasks:           childTasks,
		DelegateDepth:   e.DelegateDepth + 1,
		MaxStepOverride: childSteps,
	}
	defer func() { e.addUsage(child.snapshotUsage()) }()

	res, err := child.RunTurn(ctx, req.Prompt, Hooks{})
	if err != nil {
		return "", err
	}
	if res == nil {
		return "", errors.New("child agent returned no result")
	}

	status, _ := e.runGit(ctx, wtDir, "status", "--short")
	_, _ = e.runGit(ctx, wtDir, "add", "-N", "--", ".")
	diff, diffErr := e.runGit(ctx, wtDir, "diff", baseHead)
	if diffErr != nil {
		diff = ""
	}
	if len(diff) > maxWorktreeDiffBytes {
		budget := maxWorktreeDiffBytes - len(promptTruncationMarker)
		if budget < 0 {
			budget = 0
		}
		diff = truncateUTF8Bytes(diff, budget) + promptTruncationMarker
	}

	var b strings.Builder
	b.WriteString(res.Response)
	b.WriteString("\n\nWorktree changes:\n")
	if strings.TrimSpace(status) == "" {
		b.WriteString("Status: (clean)\n")
	} else {
		b.WriteString("Status:\n")
		b.WriteString(status)
		b.WriteString("\n")
	}
	b.WriteString("Diff:\n")
	if strings.TrimSpace(diff) == "" {
		b.WriteString("(no changes)")
	} else {
		b.WriteString(diff)
	}
	return b.String(), nil
}
