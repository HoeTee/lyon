package cli

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// LocalSkill describes a SKILL.md discovered on the local filesystem.
type LocalSkill struct {
	Name        string
	Slug        string
	Description string
	BodyMD      string
	Path        string
	SourceDir   string
}

// DiscoverLocalSkills scans standard workspace and user-config skill directories:
//  1. <localRootDir>/.agents/skills/*/SKILL.md
//  2. <localRootDir>/.lyon/skills/*/SKILL.md
//  3. ~/.config/lyonbruv/skills/*/SKILL.md
//
// Results are deduplicated by normalized slug (project-local takes precedence over user-global).
func DiscoverLocalSkills(localRootDir string) []LocalSkill {
	root := strings.TrimSpace(localRootDir)
	if root == "" {
		if cwd, err := os.Getwd(); err == nil {
			root = cwd
		}
	}

	type scanSpec struct {
		dir   string
		label string
	}
	var specs []scanSpec
	if root != "" {
		specs = append(specs,
			scanSpec{dir: filepath.Join(root, ".agents", "skills"), label: ".agents/skills"},
			scanSpec{dir: filepath.Join(root, ".lyon", "skills"), label: ".lyon/skills"},
		)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		specs = append(specs, scanSpec{
			dir:   filepath.Join(home, ".config", "lyonbruv", "skills"),
			label: "~/.config/lyonbruv/skills",
		})
	}

	seen := map[string]bool{}
	var out []LocalSkill
	for _, sp := range specs {
		matches, err := filepath.Glob(filepath.Join(sp.dir, "*", "SKILL.md"))
		if err != nil || len(matches) == 0 {
			continue
		}
		sort.Strings(matches)
		for _, p := range matches {
			sk, err := ParseLocalSkillFile(p, sp.label)
			if err != nil {
				continue
			}
			key := strings.ToLower(strings.TrimSpace(sk.Slug))
			if key == "" {
				key = strings.ToLower(strings.TrimSpace(sk.Name))
			}
			if key == "" || seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, sk)
		}
	}
	return out
}

// ParseLocalSkillFile reads a SKILL.md file (or directory containing SKILL.md) and parses its YAML frontmatter.
func ParseLocalSkillFile(path string, sourceLabel string) (LocalSkill, error) {
	info, err := os.Stat(path)
	if err != nil {
		return LocalSkill{}, err
	}
	mdPath := path
	fallbackName := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	if info.IsDir() {
		mdPath = filepath.Join(path, "SKILL.md")
		fallbackName = filepath.Base(path)
	} else if strings.EqualFold(filepath.Base(path), "SKILL.md") {
		parent := filepath.Base(filepath.Dir(path))
		if parent != "" && parent != "." && parent != string(filepath.Separator) {
			fallbackName = parent
		}
	}
	raw, err := os.ReadFile(mdPath)
	if err != nil {
		return LocalSkill{}, err
	}
	name, desc := parseSkillFrontmatterSafe(string(raw))
	if name == "" {
		name = fallbackName
	}
	if desc == "" {
		desc = "Local skill " + name
	}
	slug := normalizeSkillSlug(name)
	if sourceLabel == "" {
		sourceLabel = filepath.Base(filepath.Dir(mdPath))
	}
	return LocalSkill{
		Name:        name,
		Slug:        slug,
		Description: desc,
		BodyMD:      string(raw),
		Path:        mdPath,
		SourceDir:   sourceLabel,
	}, nil
}

// parseSkillFrontmatterSafe extracts name and description from YAML frontmatter,
// supporting single-line strings, quoted values, and multi-line folded/literal scalars (> / |).
func parseSkillFrontmatterSafe(md string) (name, desc string) {
	norm := strings.ReplaceAll(md, "\r\n", "\n")
	trimmed := strings.TrimSpace(norm)
	if !strings.HasPrefix(trimmed, "---") {
		return "", ""
	}
	lines := strings.Split(trimmed, "\n")
	if len(lines) < 3 || strings.TrimSpace(lines[0]) != "---" {
		return "", ""
	}
	endIdx := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			endIdx = i
			break
		}
	}
	if endIdx < 0 {
		return "", ""
	}

	fmLines := lines[1:endIdx]
	for i := 0; i < len(fmLines); i++ {
		ln := fmLines[i]
		if strings.TrimSpace(ln) == "" || strings.HasPrefix(strings.TrimSpace(ln), "#") {
			continue
		}
		if len(ln) > 0 && (ln[0] == ' ' || ln[0] == '\t') {
			continue
		}
		k, v, ok := strings.Cut(ln, ":")
		if !ok {
			continue
		}
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.TrimSpace(v)
		if v == ">" || v == "|" || v == ">-" || v == "|-" {
			var block []string
			for i+1 < len(fmLines) {
				next := fmLines[i+1]
				if len(next) == 0 || (next[0] != ' ' && next[0] != '\t') {
					break
				}
				i++
				if s := strings.TrimSpace(next); s != "" {
					block = append(block, s)
				}
			}
			v = strings.Join(block, " ")
		} else {
			v = strings.Trim(v, `"'`)
		}
		switch k {
		case "name":
			name = strings.TrimSpace(v)
		case "description":
			desc = strings.TrimSpace(v)
		}
	}
	return name, desc
}

func normalizeSkillSlug(name string) string {
	s := strings.ToLower(strings.TrimSpace(name))
	var b strings.Builder
	prevDash := false
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	return strings.Trim(b.String(), "-")
}
