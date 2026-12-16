package skills

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/king-ly01/lyonex/internal/config"
)

// Skill is a discovered agent skill loaded from a SKILL.md file.
type Skill struct {
	Name        string
	Description string
	Path        string
	Body        string
	Scope       string
}

// DirSpec pairs a skills container directory with its scope ("project" or "global").
type DirSpec struct {
	Dir   string
	Scope string
}

const (
	ScopeProject = "project"
	ScopeGlobal  = "global"

	maxPromptBodyBytes = 2000
)

// Discover loads project and global skills for a workspace. Project skills take
// precedence over global skills with the same name.
func Discover(workspace string) ([]Skill, error) {
	var specs []DirSpec
	workspace = strings.TrimSpace(workspace)
	if workspace != "" {
		specs = append(specs,
			DirSpec{Dir: filepath.Join(workspace, ".lyonex", "skills"), Scope: ScopeProject},
			DirSpec{Dir: filepath.Join(workspace, ".agents", "skills"), Scope: ScopeProject},
		)
	}
	if dir, err := config.ConfigDir(); err == nil && strings.TrimSpace(dir) != "" {
		specs = append(specs, DirSpec{Dir: filepath.Join(dir, "skills"), Scope: ScopeGlobal})
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		specs = append(specs, DirSpec{Dir: filepath.Join(home, ".agents", "skills"), Scope: ScopeGlobal})
	}
	return LoadFromDirs(specs)
}

// LoadFromDirs loads skills from each spec.Dir/*/SKILL.md. Missing or unreadable
// directories and invalid entries are skipped. Duplicate skill names keep the
// entry from the earliest directory.
func LoadFromDirs(dirs []DirSpec) ([]Skill, error) {
	var skills []Skill
	seen := make(map[string]struct{})

	for _, spec := range dirs {
		root := strings.TrimSpace(spec.Dir)
		if root == "" {
			continue
		}
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		sort.Slice(entries, func(i, j int) bool {
			return entries[i].Name() < entries[j].Name()
		})
		for _, entry := range entries {
			skillDir := filepath.Join(root, entry.Name())
			info, err := os.Stat(skillDir)
			if err != nil || !info.IsDir() {
				continue
			}
			skillPath := filepath.Join(skillDir, "SKILL.md")
			fileInfo, err := os.Stat(skillPath)
			if err != nil || fileInfo.IsDir() {
				continue
			}
			data, err := os.ReadFile(skillPath)
			if err != nil {
				continue
			}
			name, description, body := parseSkillFile(string(data), entry.Name())
			if name == "" {
				continue
			}
			if _, exists := seen[name]; exists {
				continue
			}
			seen[name] = struct{}{}
			skills = append(skills, Skill{
				Name:        name,
				Description: description,
				Path:        skillPath,
				Body:        body,
				Scope:       spec.Scope,
			})
		}
	}
	return skills, nil
}

// parseSkillFile parses optional YAML frontmatter and returns name, description,
// and body. If no name is present in frontmatter, dirName is used.
func parseSkillFile(content, dirName string) (name, description, body string) {
	content = strings.TrimPrefix(content, "\ufeff")
	content = strings.ReplaceAll(content, "\r\n", "\n")
	content = strings.ReplaceAll(content, "\r", "\n")

	name = strings.TrimSpace(dirName)
	body = strings.TrimSpace(content)

	if !strings.HasPrefix(content, "---\n") && content != "---" {
		return name, description, body
	}

	rest := strings.TrimPrefix(content, "---\n")
	if content == "---" {
		rest = ""
	}
	end := -1
	lines := strings.Split(rest, "\n")
	for i, line := range lines {
		if strings.TrimSpace(line) == "---" {
			end = i
			break
		}
	}
	if end == -1 {
		return name, description, body
	}

	frontmatter := lines[:end]
	bodyLines := lines[end+1:]
	body = strings.TrimSpace(strings.Join(bodyLines, "\n"))

	var parsedName, parsedDescription string
	for _, line := range frontmatter {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		key, value, ok := strings.Cut(trimmed, ":")
		if !ok {
			continue
		}
		key = strings.ToLower(strings.TrimSpace(key))
		value = unquoteYAML(strings.TrimSpace(value))
		switch key {
		case "name":
			parsedName = value
		case "description":
			parsedDescription = value
		}
	}

	if parsedName != "" {
		name = parsedName
	}
	description = parsedDescription
	return name, description, body
}

func unquoteYAML(value string) string {
	if len(value) < 2 {
		return value
	}
	if (value[0] == '"' && value[len(value)-1] == '"') || (value[0] == '\'' && value[len(value)-1] == '\'') {
		inner := value[1 : len(value)-1]
		if value[0] == '"' {
			inner = strings.ReplaceAll(inner, `\"`, `"`)
			inner = strings.ReplaceAll(inner, `\\`, `\`)
			inner = strings.ReplaceAll(inner, `\n`, "\n")
			inner = strings.ReplaceAll(inner, `\t`, "\t")
		} else {
			inner = strings.ReplaceAll(inner, "''", "'")
		}
		return strings.TrimSpace(inner)
	}
	return value
}

// FormatPromptCatalog renders skills for inclusion in a ReAct system prompt.
// Large bodies are truncated to a bounded preview that points back to Path.
func FormatPromptCatalog(skills []Skill) string {
	if len(skills) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("## Available Skills\n\n")
	b.WriteString("Skills are reusable instructions. Follow the relevant skill when its description matches the task.\n")

	for _, skill := range skills {
		b.WriteString("\n### ")
		b.WriteString(skill.Name)
		if skill.Scope != "" {
			b.WriteString(" (")
			b.WriteString(skill.Scope)
			b.WriteString(")")
		}
		b.WriteString("\nPath: ")
		b.WriteString(skill.Path)
		b.WriteString("\n")
		if skill.Description != "" {
			b.WriteString("Description: ")
			b.WriteString(skill.Description)
			b.WriteString("\n")
		}
		body := strings.TrimSpace(skill.Body)
		if body == "" {
			b.WriteString("\n")
			continue
		}
		b.WriteString("\n")
		if len(body) > maxPromptBodyBytes {
			preview := truncateUTF8(body, maxPromptBodyBytes)
			b.WriteString(preview)
			b.WriteString("\n...\n[truncated; read the full skill at ")
			b.WriteString(skill.Path)
			b.WriteString("]\n")
		} else {
			b.WriteString(body)
			b.WriteString("\n")
		}
	}
	return b.String()
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
