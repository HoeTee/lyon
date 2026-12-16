package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/king-ly01/lyonex/internal/permissions"
)

type LoadSkillTool struct{}

func (t *LoadSkillTool) Name() string                       { return "load_skill" }
func (t *LoadSkillTool) Capability() permissions.Capability { return permissions.CapRead }
func (t *LoadSkillTool) Description() string {
	return "Load the full SKILL.md instructions for a named project or global skill."
}
func (t *LoadSkillTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"name": {"type": "string", "description": "Skill name to load."}
		},
		"required": ["name"]
	}`)
}

func (t *LoadSkillTool) Execute(_ context.Context, raw json.RawMessage, env *Env) (string, error) {
	var args struct {
		Name string `json:"name"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	name := strings.TrimSpace(args.Name)
	if name == "" {
		return "", errors.New("skill name cannot be empty")
	}
	if env != nil && env.LoadSkill != nil {
		return env.LoadSkill(name)
	}
	if env == nil || strings.TrimSpace(env.Workspace) == "" {
		return "", fmt.Errorf("skill %q not found (no workspace or skill loader configured)", name)
	}
	return loadWorkspaceSkillFallback(env.Workspace, name)
}

func loadWorkspaceSkillFallback(workspace, name string) (string, error) {
	roots := []string{
		filepath.Join(workspace, ".lyonex", "skills"),
		filepath.Join(workspace, ".agents", "skills"),
	}
	var available []string
	for _, root := range roots {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			skillPath := filepath.Join(root, e.Name(), "SKILL.md")
			data, err := os.ReadFile(skillPath)
			if err != nil {
				continue
			}
			available = append(available, e.Name())
			if strings.EqualFold(e.Name(), name) {
				return fmt.Sprintf("Skill: %s\nPath: %s\n\n%s", e.Name(), skillPath, strings.TrimSpace(string(data))), nil
			}
		}
	}
	sort.Strings(available)
	if len(available) == 0 {
		return "", fmt.Errorf("skill %q not found (no skills available)", name)
	}
	return "", fmt.Errorf("skill %q not found (available: %s)", name, strings.Join(available, ", "))
}
