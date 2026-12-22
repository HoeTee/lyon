package core

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/king-ly01/lyon-core/internal/seams"
)

// PolicyConfig holds injectable command classification rules for PolicyEngine.
type PolicyConfig struct {
	CatastrophicCmdPatterns []string
	LocalAskCmdPatterns     []string
	LocalSafePrefixes       []string
}

// DefaultPolicyConfig returns a copy of the default command policy rules.
func DefaultPolicyConfig() PolicyConfig {
	return PolicyConfig{
		CatastrophicCmdPatterns: []string{
			"rm -rf /",
			"rm -fr /",
			"mkfs.",
			"dd if=/dev/zero of=/dev/",
			":(){:|:&};:",
			"shutdown -h",
			"reboot",
		},
		LocalAskCmdPatterns: []string{
			"git push",
			"git reset --hard",
			"curl ",
			"wget ",
			"sudo ",
			"docker push",
			"kubectl delete",
			"kubectl apply",
			"helm uninstall",
			"rm -rf ",
			"chmod -R",
			"chown ",
		},
		LocalSafePrefixes: []string{
			"go test", "go vet", "go build", "go list", "go fmt", "go mod ", "gofmt",
			"git status", "git diff", "git log", "git branch", "git ls-files", "git show", "git rev-parse", "git remote -v",
			"ls", "pwd", "cat ", "head ", "tail ", "wc ", "echo ", "grep ", "rg ", "find ", "fd ", "tree",
			"which ", "uname", "date", "stat ", "file ", "du ", "df ", "jq ",
			"pytest", "npm test", "cargo test", "sleep ",
		},
	}
}

// PolicyEngine implements seams.PolicyAndApproval with LOCAL allowlist/ASK rules,
// CLOUD defaults, catastrophic DENY rules, and SWARM_WORKER Fail-Closed behavior.
type PolicyEngine struct {
	Repo seams.Repository
	Auth seams.AuthAndRBAC

	CatastrophicCmdPatterns []string
	LocalAskCmdPatterns     []string
	LocalSafePrefixes       []string
}

func NewPolicyEngine(repo seams.Repository, auth seams.AuthAndRBAC) *PolicyEngine {
	return NewPolicyEngineWithConfig(repo, auth, DefaultPolicyConfig())
}

func NewPolicyEngineWithConfig(repo seams.Repository, auth seams.AuthAndRBAC, cfg PolicyConfig) *PolicyEngine {
	def := DefaultPolicyConfig()
	catastrophic := cfg.CatastrophicCmdPatterns
	if catastrophic == nil {
		catastrophic = def.CatastrophicCmdPatterns
	}
	ask := cfg.LocalAskCmdPatterns
	if ask == nil {
		ask = def.LocalAskCmdPatterns
	}
	safe := cfg.LocalSafePrefixes
	if safe == nil {
		safe = def.LocalSafePrefixes
	}
	return &PolicyEngine{
		Repo:                    repo,
		Auth:                    auth,
		CatastrophicCmdPatterns: append([]string(nil), catastrophic...),
		LocalAskCmdPatterns:     append([]string(nil), ask...),
		LocalSafePrefixes:       append([]string(nil), safe...),
	}
}

func (p *PolicyEngine) catastrophicPatterns() []string {
	if p != nil && p.CatastrophicCmdPatterns != nil {
		return p.CatastrophicCmdPatterns
	}
	return DefaultPolicyConfig().CatastrophicCmdPatterns
}

func (p *PolicyEngine) localAskPatterns() []string {
	if p != nil && p.LocalAskCmdPatterns != nil {
		return p.LocalAskCmdPatterns
	}
	return DefaultPolicyConfig().LocalAskCmdPatterns
}

func (p *PolicyEngine) localSafePrefixes() []string {
	if p != nil && p.LocalSafePrefixes != nil {
		return p.LocalSafePrefixes
	}
	return DefaultPolicyConfig().LocalSafePrefixes
}

func (p *PolicyEngine) Evaluate(ctx context.Context, req seams.PolicyEvalReq) (seams.PolicyDecision, error) {
	// Bot delete is NEVER allowed via bot_dispatch
	if req.ToolName == "bot_dispatch" {
		var args struct {
			Action string `json:"action"`
		}
		_ = json.Unmarshal(req.ArgsJSON, &args)
		args.Action = strings.TrimSpace(args.Action)
		if req.ThreadKind == "SWARM_WORKER" && (strings.EqualFold(args.Action, "create") || strings.EqualFold(args.Action, "spawn")) {
			return seams.PolicyFailClosedWorker, nil
		}
		if strings.EqualFold(args.Action, "delete") || strings.EqualFold(args.Action, "remove") {
			return seams.PolicyDeny, nil
		}
		return seams.PolicyAllow, nil
	}

	// Read-only & internal orchestration tools are allowed by default
	switch req.ToolName {
	case "fs_read", "fs_tree", "fs_search", "artifact_read", "web_search", "web_fetch",
		"tools_search", "tools_describe", "codemode_exec",
		"swarm_spawn", "swarm_wait", "swarm_cancel":
		return seams.PolicyAllow, nil
	case "brain.bot_read_history", "brain.recall_memory", "brain.load_skill",
		"bot_read_history", "memory_recall", "skill_load":
		return seams.PolicyAllow, nil
	case "ask_question", "brain.schedule", "brain.remember", "memory_save", "skill_propose":
		if req.ThreadKind == "SWARM_WORKER" {
			return seams.PolicyFailClosedWorker, nil
		}
		return seams.PolicyAllow, nil
	case "fs_write", "apply_patch", "exec_pty":
		return seams.PolicyAllow, nil
	case "exec":
		dec := p.evalExec(req)
		if dec == seams.PolicyAsk && p.hasSessionAlwaysAllow(ctx, req.UserID, req.SessionID, "exec") {
			return seams.PolicyAllow, nil
		}
		return dec, nil
	default:
		// M6: Check bot_mcp_bindings.tool_permissions_json + MCP annotations (readOnlyHint / destructiveHint).
		if dec, matched := p.evalMCPToolPolicy(ctx, req); matched {
			if dec == seams.PolicyAsk && req.ThreadKind == "SWARM_WORKER" {
				return seams.PolicyFailClosedWorker, nil
			}
			if dec == seams.PolicyAsk && p.hasSessionAlwaysAllow(ctx, req.UserID, req.SessionID, req.ToolName) {
				return seams.PolicyAllow, nil
			}
			return dec, nil
		}
		// Dynamic MCP tools default to Allow in CLOUD, Ask in LOCAL unless safe
		if req.ExecutionKind == "LOCAL" {
			if req.ThreadKind == "SWARM_WORKER" {
				return seams.PolicyFailClosedWorker, nil
			}
			if p.hasSessionAlwaysAllow(ctx, req.UserID, req.SessionID, req.ToolName) {
				return seams.PolicyAllow, nil
			}
			return seams.PolicyAsk, nil
		}
		return seams.PolicyAllow, nil
	}
}

// hasSessionAlwaysAllow checks durable RESOLVED APPROVAL inbox items for the same
// session and tool so ALWAYS_ALLOW_IN_SESSION survives Brain restarts & multi-replica routing.
func (p *PolicyEngine) hasSessionAlwaysAllow(ctx context.Context, userID, sessionID, toolName string) bool {
	if p == nil || p.Repo == nil || userID == "" || sessionID == "" || toolName == "" {
		return false
	}
	tc := getToolExecCtx(ctx)
	var workspace string
	if tc != nil {
		workspace = tc.workspaceID
		if workspace == "" || tc.botID() == "" {
			return false
		}
	}
	items, err := p.Repo.ListUserInboxItems(ctx, userID, "RESOLVED")
	if err != nil {
		return false
	}
	for _, it := range items {
		if it.SessionID != sessionID || it.Kind != "APPROVAL" {
			continue
		}
		var payload struct {
			InteractionID string `json:"interaction_id"`
			ToolName      string `json:"tool_name"`
			BotID         string `json:"bot_id"`
			WorkspaceID   string `json:"workspace_id"`
		}
		if json.Unmarshal(it.PayloadJSON, &payload) != nil {
			continue
		}
		if !strings.EqualFold(payload.ToolName, toolName) || payload.InteractionID == "" {
			continue
		}
		inter, err := p.Repo.GetInteraction(ctx, payload.InteractionID)
		if err != nil || inter == nil {
			continue
		}
		var prompt struct {
			BotID       string `json:"bot_id"`
			WorkspaceID string `json:"workspace_id"`
		}
		if len(inter.PromptJSON) > 0 && json.Unmarshal(inter.PromptJSON, &prompt) != nil {
			continue
		}
		if (it.BotID != "" && it.BotID != tc.botID()) || (prompt.BotID != "" && prompt.BotID != tc.botID()) || (prompt.WorkspaceID != "" && prompt.WorkspaceID != workspace) {
			continue
		}
		if payload.BotID == "" {
			payload.BotID = it.BotID
		}
		if payload.BotID == "" {
			payload.BotID = prompt.BotID
		}
		if payload.WorkspaceID == "" {
			payload.WorkspaceID = prompt.WorkspaceID
		}
		if payload.BotID != tc.botID() || payload.WorkspaceID != workspace {
			continue
		}
		var res struct {
			Decision string `json:"decision"`
		}
		if json.Unmarshal(inter.DecisionJSON, &res) == nil &&
			strings.EqualFold(strings.TrimSpace(res.Decision), "ALWAYS_ALLOW_IN_SESSION") {
			return true
		}
	}
	return false
}

func (p *PolicyEngine) evalExec(req seams.PolicyEvalReq) seams.PolicyDecision {
	var args struct {
		Command string   `json:"command"`
		Argv    []string `json:"argv"`
	}
	_ = json.Unmarshal(req.ArgsJSON, &args)
	cmd := strings.TrimSpace(args.Command)
	if cmd == "" && len(args.Argv) > 0 {
		cmd = strings.Join(args.Argv, " ")
	}
	lower := strings.ToLower(cmd)

	for _, bad := range p.catastrophicPatterns() {
		if strings.Contains(lower, bad) {
			return seams.PolicyDeny
		}
	}

	isAsk := false
	for _, risky := range p.localAskPatterns() {
		if strings.Contains(lower, risky) {
			isAsk = true
			break
		}
	}

	if !isAsk && req.ExecutionKind == "LOCAL" {
		if cmd != "" && !p.isSafeLocalCompoundCommand(lower) {
			isAsk = true
		}
	}

	if isAsk {
		if req.ThreadKind == "SWARM_WORKER" {
			return seams.PolicyFailClosedWorker
		}
		return seams.PolicyAsk
	}
	return seams.PolicyAllow
}

// isSafeLocalCompoundCommand allows read/format/test compound shell pipelines
// (e.g. "gofmt -l . && go vet ./... && go test -race ./...") ONLY when every
// segment matches localSafePrefixes and there is no output redirection, subshell,
// newline injection, or backgrounding.
func (p *PolicyEngine) isSafeLocalCompoundCommand(lower string) bool {
	if strings.ContainsAny(lower, "><`\n\r") || strings.Contains(lower, "$(") {
		return false
	}
	// Split on &&, ||, ;, | (reject bare '&' backgrounding after stripping '&&')
	normalized := strings.NewReplacer("&&", "\n", "||", "\n", ";", "\n", "|", "\n").Replace(lower)
	if strings.Contains(normalized, "&") {
		return false
	}
	safePrefixes := p.localSafePrefixes()
	segments := strings.Split(normalized, "\n")
	seen := 0
	for _, seg := range segments {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		seen++
		ok := false
		for _, pref := range safePrefixes {
			if strings.HasPrefix(seg, pref) || seg == strings.TrimSpace(pref) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	return seen > 0
}

func (p *PolicyEngine) evalMCPToolPolicy(ctx context.Context, req seams.PolicyEvalReq) (seams.PolicyDecision, bool) {
	if p == nil || p.Repo == nil || req.UserID == "" {
		return seams.PolicyAllow, false
	}
	serverName, toolName := parseMCPToolName(req.ToolName)
	srv, err := p.Repo.GetMCPServer(ctx, req.UserID, serverName)
	if err != nil || srv == nil {
		return seams.PolicyAllow, false
	}
	if botID := getToolExecCtx(ctx).botID(); botID != "" {
		if binds, bErr := p.Repo.ListBotMCPBindings(ctx, req.UserID, botID); bErr == nil {
			for _, bind := range binds {
				if bind.ServerID != srv.ServerID {
					continue
				}
				if !bind.Enabled {
					return seams.PolicyDeny, true
				}
				for _, dt := range bind.DisabledTools {
					if dt == toolName {
						return seams.PolicyDeny, true
					}
				}
				if len(bind.ToolPermissionsJSON) > 0 {
					var perms map[string]string
					if json.Unmarshal(bind.ToolPermissionsJSON, &perms) == nil {
						if perm, ok := perms[toolName]; ok {
							switch strings.ToUpper(strings.TrimSpace(perm)) {
							case "DENY":
								return seams.PolicyDeny, true
							case "ASK":
								return seams.PolicyAsk, true
							case "ALLOW":
								return seams.PolicyAllow, true
							}
						}
					}
				}
			}
		}
	}
	if cached, cErr := p.Repo.ListMCPToolCache(ctx, req.UserID, srv.ServerID); cErr == nil {
		for _, t := range cached {
			if t.ToolName != toolName {
				continue
			}
			var ann struct {
				ReadOnlyHint    bool `json:"readOnlyHint"`
				DestructiveHint bool `json:"destructiveHint"`
			}
			if len(t.AnnotationsJSON) > 0 && json.Unmarshal(t.AnnotationsJSON, &ann) == nil {
				if ann.DestructiveHint {
					return seams.PolicyAsk, true
				}
				if ann.ReadOnlyHint {
					return seams.PolicyAllow, true
				}
			}
		}
	}
	return seams.PolicyAllow, false
}

func (p *PolicyEngine) OpenInboxItem(ctx context.Context, spec seams.InboxItemSpec) (string, error) {
	if p.Repo == nil {
		return "", fmt.Errorf("policy engine has no repository")
	}
	itemID := "inb_" + uuid.NewString()[:12]
	item, err := p.Repo.OpenUserInboxItem(ctx, seams.UserInboxItem{
		ItemID:      itemID,
		UserID:      spec.UserID,
		SessionID:   spec.SessionID,
		ThreadID:    spec.ThreadID,
		BotID:       spec.BotID,
		Kind:        spec.Kind,
		Priority:    spec.Priority,
		DedupKey:    spec.DedupKey,
		Title:       spec.Title,
		PayloadJSON: spec.PayloadJSON,
		LineageJSON: spec.LineageJSON,
		Status:      "OPEN",
		CreatedAt:   time.Now().UTC(),
	})
	if err != nil {
		return "", err
	}
	return item.ItemID, nil
}

func (p *PolicyEngine) ResolveInboxItem(ctx context.Context, principal seams.Principal, itemID string, resolution []byte) error {
	if p.Auth != nil {
		if err := p.Auth.RequireHumanOrigin(principal); err != nil {
			return err
		}
	} else if principal.Origin != seams.OriginHuman && principal.Role != "admin" {
		return seams.ErrForbidden
	}
	item, err := p.Repo.ResolveUserInboxItem(ctx, principal.UserID, itemID, "RESOLVED", principal.UserID)
	if err != nil {
		return err
	}
	// If payload references an interaction_id, resolve it and wake thread.
	var payload struct {
		InteractionID string `json:"interaction_id"`
		TurnID        string `json:"turn_id"`
	}
	_ = json.Unmarshal(item.PayloadJSON, &payload)
	if payload.InteractionID != "" {
		_ = p.Repo.ResolveInteraction(ctx, payload.InteractionID, "RESOLVED", principal.UserID, resolution)
	}
	// Enqueue RESPOND into thread control_inbox and mark thread ready.
	_, _, _ = p.Repo.EnqueueControl(ctx, seams.ControlInboxItem{
		UserID:     item.UserID,
		ThreadID:   item.ThreadID,
		RequestID:  "inbox_resolved:" + item.ItemID,
		PayloadSHA: item.ItemID,
		TurnID:     payload.TurnID,
		Kind:       "RESPOND",
		SenderKind: "HUMAN",
		SenderID:   principal.UserID,
		Payload:    resolution,
		Status:     "PENDING",
		CreatedAt:  time.Now().UTC(),
	})
	_ = p.Repo.MarkThreadReady(ctx, item.ThreadID, time.Now().UTC())
	return nil
}
