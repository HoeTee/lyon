package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/king-ly01/lyonex/internal/permissions"
)

type DelegateTool struct{}

func (t *DelegateTool) Name() string                       { return "delegate" }
func (t *DelegateTool) Capability() permissions.Capability { return permissions.CapRead }
func (t *DelegateTool) Description() string {
	return "Delegate a scoped subtask to an isolated child agent (supports read-only exploration or isolated git worktree execution)."
}
func (t *DelegateTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"prompt": {"type": "string", "description": "Clear task description for the child agent."},
			"agent": {"type": "string", "description": "Optional custom agent name from .lyonex/agents/*.md or global agents."},
			"mode": {"type": "string", "enum": ["readonly", "worktree"], "description": "Execution mode: readonly (default) or worktree (isolated git worktree writable sandbox)."},
			"worktree": {"type": "boolean", "description": "Shorthand for mode='worktree'."},
			"max_steps": {"type": "integer", "description": "Optional step cap for child agent (default 24)."}
		},
		"required": ["prompt"]
	}`)
}

func (t *DelegateTool) Execute(ctx context.Context, raw json.RawMessage, env *Env) (string, error) {
	var args DelegateRequest
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	if strings.TrimSpace(args.Prompt) == "" {
		return "", errors.New("prompt cannot be empty")
	}
	if args.Worktree || strings.EqualFold(strings.TrimSpace(args.Mode), "worktree") {
		args.Mode = "worktree"
		args.Worktree = true
	} else {
		args.Mode = "readonly"
		args.Worktree = false
	}
	if env == nil || env.Delegate == nil {
		return "", errors.New("sub-agent delegation is not configured in this environment")
	}
	return env.Delegate(ctx, args)
}
