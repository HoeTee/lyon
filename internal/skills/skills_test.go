package skills

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func findSkill(skills []Skill, name string) (Skill, bool) {
	for _, s := range skills {
		if s.Name == name {
			return s, true
		}
	}
	return Skill{}, false
}

func TestParseSkillFile(t *testing.T) {
	tests := []struct {
		name     string
		content  string
		dirName  string
		wantName string
		wantDesc string
		wantBody string
	}{
		{
			name:     "unquoted frontmatter",
			dirName:  "dir-name",
			content:  "---\nname: my-skill\ndescription: Does a useful thing\n---\n# Body\n\nContent here.\n",
			wantName: "my-skill",
			wantDesc: "Does a useful thing",
			wantBody: "# Body\n\nContent here.",
		},
		{
			name:     "double quoted values with crlf",
			dirName:  "dir-name",
			content:  "---\r\nname: \"quoted-skill\"\r\ndescription: \"Quoted: description\"\r\n---\r\nLine one\r\nLine two\r\n",
			wantName: "quoted-skill",
			wantDesc: "Quoted: description",
			wantBody: "Line one\nLine two",
		},
		{
			name:     "single quoted values",
			dirName:  "dir-name",
			content:  "---\nname: 'single-skill'\ndescription: 'It''s single quoted'\n---\nBody.\n",
			wantName: "single-skill",
			wantDesc: "It's single quoted",
			wantBody: "Body.",
		},
		{
			name:     "missing name falls back to directory name",
			dirName:  "fallback-name",
			content:  "---\ndescription: No name here\n---\nBody text.\n",
			wantName: "fallback-name",
			wantDesc: "No name here",
			wantBody: "Body text.",
		},
		{
			name:     "no frontmatter",
			dirName:  "plain-dir",
			content:  "# Plain Skill\n\nDo the thing.\n",
			wantName: "plain-dir",
			wantDesc: "",
			wantBody: "# Plain Skill\n\nDo the thing.",
		},
		{
			name:     "unterminated frontmatter treated as body",
			dirName:  "unterminated",
			content:  "---\nname: broken\nBody text.\n",
			wantName: "unterminated",
			wantDesc: "",
			wantBody: "---\nname: broken\nBody text.",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			name, desc, body := parseSkillFile(tt.content, tt.dirName)
			if name != tt.wantName {
				t.Errorf("name = %q, want %q", name, tt.wantName)
			}
			if desc != tt.wantDesc {
				t.Errorf("description = %q, want %q", desc, tt.wantDesc)
			}
			if body != tt.wantBody {
				t.Errorf("body = %q, want %q", body, tt.wantBody)
			}
		})
	}
}

func TestDiscoverProjectOverridesGlobal(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	xdg := filepath.Join(root, "xdg")
	workspace := filepath.Join(root, "workspace")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", xdg)

	// Project skill in .lyonex/skills overrides global config skill.
	writeFile(t, filepath.Join(workspace, ".lyonex", "skills", "shared", "SKILL.md"),
		"---\nname: shared\ndescription: project version\n---\nproject body\n")
	// Project .agents skill is also discovered.
	writeFile(t, filepath.Join(workspace, ".agents", "skills", "agents-only", "SKILL.md"),
		"---\nname: agents-only\ndescription: from agents\n---\nagents body\n")
	// Global config skill with same name as project skill loses.
	writeFile(t, filepath.Join(xdg, "lyonex", "skills", "shared", "SKILL.md"),
		"---\nname: shared\ndescription: global version\n---\nglobal body\n")
	writeFile(t, filepath.Join(xdg, "lyonex", "skills", "global-only", "SKILL.md"),
		"---\nname: global-only\ndescription: global unique\n---\nglobal unique body\n")
	// Global home .agents skill is discovered too.
	writeFile(t, filepath.Join(home, ".agents", "skills", "home-skill", "SKILL.md"),
		"---\nname: home-skill\ndescription: home skill\n---\nhome body\n")

	skills, err := Discover(workspace)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(skills) != 4 {
		t.Fatalf("len(skills) = %d, want 4: %+v", len(skills), skills)
	}

	shared, ok := findSkill(skills, "shared")
	if !ok {
		t.Fatal("shared skill not found")
	}
	if shared.Scope != ScopeProject {
		t.Errorf("shared scope = %q, want project", shared.Scope)
	}
	if shared.Description != "project version" || shared.Body != "project body" {
		t.Errorf("shared = %+v, want project version", shared)
	}
	if !strings.HasPrefix(shared.Path, workspace) {
		t.Errorf("shared path = %q, want under workspace", shared.Path)
	}

	agents, ok := findSkill(skills, "agents-only")
	if !ok {
		t.Fatal("agents-only skill not found")
	}
	if agents.Scope != ScopeProject {
		t.Errorf("agents-only scope = %q, want project", agents.Scope)
	}

	global, ok := findSkill(skills, "global-only")
	if !ok {
		t.Fatal("global-only skill not found")
	}
	if global.Scope != ScopeGlobal {
		t.Errorf("global-only scope = %q, want global", global.Scope)
	}

	homeSkill, ok := findSkill(skills, "home-skill")
	if !ok {
		t.Fatal("home-skill not found")
	}
	if homeSkill.Scope != ScopeGlobal {
		t.Errorf("home-skill scope = %q, want global", homeSkill.Scope)
	}
}

func TestDiscoverEmptyWorkspace(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", filepath.Join(root, "home"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "xdg"))

	writeFile(t, filepath.Join(root, "home", ".agents", "skills", "home-only", "SKILL.md"),
		"---\nname: home-only\ndescription: works without workspace\n---\nbody\n")

	skills, err := Discover("")
	if err != nil {
		t.Fatalf("Discover empty workspace: %v", err)
	}
	if len(skills) != 1 || skills[0].Name != "home-only" {
		t.Fatalf("skills = %+v, want only home-only", skills)
	}
}

func TestGlobalDir(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	xdg := filepath.Join(root, "xdg")

	tests := []struct {
		name string
		home string
		xdg  string
		want string
	}{
		{
			name: "default under HOME when XDG_CONFIG_HOME is empty",
			home: home,
			xdg:  "",
			want: filepath.Join(home, ".config", "lyonex", "skills"),
		},
		{
			name: "default under HOME when XDG_CONFIG_HOME is blank",
			home: home,
			xdg:  "  \t",
			want: filepath.Join(home, ".config", "lyonex", "skills"),
		},
		{
			name: "custom XDG_CONFIG_HOME wins over HOME",
			home: home,
			xdg:  xdg,
			want: filepath.Join(xdg, "lyonex", "skills"),
		},
		{
			name: "literal fallback when neither config nor home resolves",
			home: "",
			xdg:  "",
			want: "~/.config/lyonex/skills",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("HOME", tt.home)
			t.Setenv("XDG_CONFIG_HOME", tt.xdg)
			if got := GlobalDir(); got != tt.want {
				t.Errorf("GlobalDir() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestProjectDir(t *testing.T) {
	ws := filepath.Join(t.TempDir(), "workspace")

	tests := []struct {
		name      string
		workspace string
		want      string
	}{
		{name: "workspace", workspace: ws, want: filepath.Join(ws, ".lyonex", "skills")},
		{name: "blank padded workspace", workspace: "  " + ws + "\n", want: filepath.Join(ws, ".lyonex", "skills")},
		{name: "empty workspace", workspace: "", want: ".lyonex/skills"},
		{name: "whitespace only workspace", workspace: " \t ", want: ".lyonex/skills"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ProjectDir(tt.workspace); got != tt.want {
				t.Errorf("ProjectDir(%q) = %q, want %q", tt.workspace, got, tt.want)
			}
		})
	}
}

// The system prompt advertises GlobalDir and ProjectDir as the places to install
// skills, so Discover must scan exactly those directories.
func TestDiscoverScansGlobalDirAndProjectDir(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ws := filepath.Join(t.TempDir(), "workspace")

	writeFile(t, filepath.Join(ProjectDir(ws), "from-project", "SKILL.md"),
		"---\nname: from-project\ndescription: project\n---\nbody\n")
	writeFile(t, filepath.Join(GlobalDir(), "from-global", "SKILL.md"),
		"---\nname: from-global\ndescription: global\n---\nbody\n")

	got, err := Discover(ws)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("len(skills) = %d, want 2: %+v", len(got), got)
	}
	if s, ok := findSkill(got, "from-project"); !ok || s.Scope != ScopeProject {
		t.Errorf("from-project = %+v (found %v), want project scope", s, ok)
	}
	if s, ok := findSkill(got, "from-global"); !ok || s.Scope != ScopeGlobal {
		t.Errorf("from-global = %+v (found %v), want global scope", s, ok)
	}
}

func TestCompatGlobalDirs(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home")
	xdg := filepath.Join(t.TempDir(), "xdg")

	tests := []struct {
		name string
		home string
		xdg  string
		want []string
	}{
		{
			name: "default global dir under HOME, then the shared vendor dirs",
			home: home,
			want: []string{
				filepath.Join(home, ".config", "lyonex", "skills"),
				filepath.Join(home, ".agents", "skills"),
				filepath.Join(home, ".codex", "skills"),
				filepath.Join(home, ".claude", "skills"),
			},
		},
		{
			name: "XDG_CONFIG_HOME wins over HOME for the global dir",
			home: home,
			xdg:  xdg,
			want: []string{
				filepath.Join(xdg, "lyonex", "skills"),
				filepath.Join(home, ".agents", "skills"),
				filepath.Join(home, ".codex", "skills"),
				filepath.Join(home, ".claude", "skills"),
			},
		},
		{
			name: "no HOME keeps only the XDG global dir, never the literal ~ fallback",
			home: "",
			xdg:  xdg,
			want: []string{filepath.Join(xdg, "lyonex", "skills")},
		},
		{
			name: "neither HOME nor XDG_CONFIG_HOME yields no directories",
			home: "",
			xdg:  "",
			want: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("HOME", tt.home)
			t.Setenv("XDG_CONFIG_HOME", tt.xdg)
			got := CompatGlobalDirs()
			if !slices.Equal(got, tt.want) {
				t.Errorf("CompatGlobalDirs() = %q, want %q", got, tt.want)
			}
			for _, dir := range got {
				if !filepath.IsAbs(dir) || strings.HasPrefix(dir, "~") {
					t.Errorf("CompatGlobalDirs() returned unresolved path %q", dir)
				}
			}
		})
	}
}

// skillRoots lists every directory Discover scans, highest priority first.
func skillRoots(workspace, home, xdg string) []string {
	return []string{
		filepath.Join(workspace, ".lyonex", "skills"),
		filepath.Join(workspace, ".agents", "skills"),
		filepath.Join(xdg, "lyonex", "skills"),
		filepath.Join(home, ".agents", "skills"),
		filepath.Join(home, ".codex", "skills"),
		filepath.Join(home, ".claude", "skills"),
	}
}

// The same skill name in every root resolves to the earliest root, and removing
// that winner promotes the next root in order, which proves the full priority.
func TestDiscoverPriorityAcrossAllDirs(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	xdg := filepath.Join(root, "xdg")
	ws := filepath.Join(root, "workspace")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", xdg)
	roots := skillRoots(ws, home, xdg)

	for i, dir := range roots {
		writeFile(t, filepath.Join(dir, "shared", "SKILL.md"),
			fmt.Sprintf("---\nname: shared\ndescription: root %d\n---\nroot %d body\n", i, i))
		writeFile(t, filepath.Join(dir, fmt.Sprintf("only-%d", i), "SKILL.md"),
			fmt.Sprintf("---\nname: only-%d\ndescription: unique to root %d\n---\nbody\n", i, i))
	}

	for winner, dir := range roots {
		skills, err := Discover(ws)
		if err != nil {
			t.Fatalf("Discover: %v", err)
		}
		if len(skills) != len(roots)+1 {
			t.Fatalf("len(skills) = %d, want one shared skill plus %d unique ones: %+v", len(skills), len(roots), skills)
		}
		shared, ok := findSkill(skills, "shared")
		if !ok {
			t.Fatal("shared skill not found")
		}
		wantScope := ScopeGlobal
		if winner < 2 {
			wantScope = ScopeProject
		}
		if shared.Path != filepath.Join(dir, "shared", "SKILL.md") || shared.Description != fmt.Sprintf("root %d", winner) {
			t.Errorf("shared = %+v, want the copy in root %d (%s)", shared, winner, dir)
		}
		if shared.Scope != wantScope {
			t.Errorf("shared scope = %q, want %q", shared.Scope, wantScope)
		}
		for i, unique := range roots {
			uniqueScope := ScopeGlobal
			if i < 2 {
				uniqueScope = ScopeProject
			}
			s, ok := findSkill(skills, fmt.Sprintf("only-%d", i))
			if !ok || s.Path != filepath.Join(unique, fmt.Sprintf("only-%d", i), "SKILL.md") {
				t.Errorf("only-%d = %+v (found %v), want the copy in %s", i, s, ok, unique)
			} else if s.Scope != uniqueScope {
				t.Errorf("only-%d scope = %q, want %q", i, s.Scope, uniqueScope)
			}
		}
		if err := os.RemoveAll(filepath.Join(dir, "shared")); err != nil {
			t.Fatalf("remove shared from %s: %v", dir, err)
		}
	}

	skills, err := Discover(ws)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if _, ok := findSkill(skills, "shared"); ok || len(skills) != len(roots) {
		t.Errorf("after removing every shared copy, skills = %+v", skills)
	}
}

func TestLoadFromDirsSkipsDotPrefixedEntries(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{".system", ".git", ".DS_Store", ".hidden-skill"} {
		writeFile(t, filepath.Join(root, name, "SKILL.md"), "---\nname: "+strings.TrimPrefix(name, ".")+"\n---\nbody\n")
	}
	writeFile(t, filepath.Join(root, "visible", "SKILL.md"), "---\nname: visible\n---\nbody\n")

	skills, err := LoadFromDirs([]DirSpec{{Dir: root, Scope: ScopeProject}})
	if err != nil {
		t.Fatalf("LoadFromDirs: %v", err)
	}
	if len(skills) != 1 || skills[0].Name != "visible" {
		t.Fatalf("skills = %+v, want only the visible skill", skills)
	}
}

func TestSkillFormat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "frontmatter-only", "SKILL.md")
	writeFile(t, path, "---\nname: frontmatter-only\n---\n")

	tests := []struct {
		name  string
		skill Skill
		want  string
	}{
		{
			name:  "header and body",
			skill: Skill{Name: "demo", Description: "Does things", Path: "/skills/demo/SKILL.md", Body: "Step one.", Scope: ScopeProject},
			want:  "Skill: demo (project)\nPath: /skills/demo/SKILL.md\nDescription: Does things\n\nStep one.",
		},
		{
			name:  "description and scope are optional",
			skill: Skill{Name: "demo", Path: "/skills/demo/SKILL.md", Body: "Step one."},
			want:  "Skill: demo\nPath: /skills/demo/SKILL.md\n\nStep one.",
		},
		{
			name:  "empty body falls back to the raw file",
			skill: Skill{Name: "frontmatter-only", Path: path, Scope: ScopeGlobal},
			want:  "Skill: frontmatter-only (global)\nPath: " + path + "\n\n---\nname: frontmatter-only\n---\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.skill.Format()
			if err != nil || got != tt.want {
				t.Errorf("Format() = (%q, %v), want (%q, nil)", got, err, tt.want)
			}
		})
	}

	if _, err := (Skill{Name: "gone", Path: filepath.Join(t.TempDir(), "missing", "SKILL.md")}).Format(); err == nil {
		t.Errorf("Format() with an unreadable path and empty body succeeded, want an error")
	}
}

func TestLoadFromDirsToleranceAndSymlinks(t *testing.T) {
	root := t.TempDir()
	skillsRoot := filepath.Join(root, "skills")
	realSkillDir := filepath.Join(root, "real-sources", "linked-skill")
	writeFile(t, filepath.Join(realSkillDir, "SKILL.md"),
		"---\nname: linked-skill\ndescription: via symlink\n---\nlinked body\n")
	if err := os.MkdirAll(skillsRoot, 0o755); err != nil {
		t.Fatalf("mkdir skills root: %v", err)
	}
	if err := os.Symlink(realSkillDir, filepath.Join(skillsRoot, "linked-skill")); err != nil {
		t.Fatalf("symlink skill dir: %v", err)
	}

	// Invalid entries: a directory without SKILL.md, a regular file in place of a
	// skill dir, and a broken symlink.
	if err := os.MkdirAll(filepath.Join(skillsRoot, "empty-dir"), 0o755); err != nil {
		t.Fatalf("mkdir empty-dir: %v", err)
	}
	writeFile(t, filepath.Join(skillsRoot, "not-a-dir"), "stray file")
	if err := os.Symlink(filepath.Join(root, "does-not-exist"), filepath.Join(skillsRoot, "broken-link")); err != nil {
		t.Fatalf("broken symlink: %v", err)
	}

	specs := []DirSpec{
		{Dir: filepath.Join(root, "missing-dir"), Scope: ScopeProject},
		{Dir: "", Scope: ScopeGlobal},
		{Dir: skillsRoot, Scope: ScopeProject},
	}

	skills, err := LoadFromDirs(specs)
	if err != nil {
		t.Fatalf("LoadFromDirs: %v", err)
	}
	if len(skills) != 1 {
		t.Fatalf("len(skills) = %d, want 1: %+v", len(skills), skills)
	}
	got := skills[0]
	if got.Name != "linked-skill" || got.Description != "via symlink" || got.Body != "linked body" {
		t.Errorf("skill = %+v", got)
	}
	if got.Scope != ScopeProject {
		t.Errorf("scope = %q, want project", got.Scope)
	}
}

func TestFormatPromptCatalog(t *testing.T) {
	if got := FormatPromptCatalog(nil); got != "" {
		t.Fatalf("FormatPromptCatalog(nil) = %q, want empty", got)
	}
	if got := FormatPromptCatalog([]Skill{}); got != "" {
		t.Fatalf("FormatPromptCatalog(empty) = %q, want empty", got)
	}

	small := Skill{
		Name:        "small-skill",
		Description: "Concise instructions",
		Path:        "/fake/path/small/SKILL.md",
		Body:        "Short body content.",
		Scope:       ScopeProject,
	}
	largeBody := strings.Repeat("x", maxPromptBodyBytes+500)
	large := Skill{
		Name:        "large-skill",
		Description: "Large instructions",
		Path:        "/fake/path/large/SKILL.md",
		Body:        largeBody,
		Scope:       ScopeGlobal,
	}

	out := FormatPromptCatalog([]Skill{small, large})
	for _, want := range []string{
		"small-skill",
		"project",
		small.Path,
		small.Description,
		small.Body,
		"large-skill",
		"global",
		large.Path,
		large.Description,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("catalog missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, largeBody) {
		t.Error("catalog contains full large body, want bounded preview")
	}
	if !strings.Contains(out, "truncated") || !strings.Contains(out, large.Path) {
		t.Errorf("catalog missing truncation note with path:\n%s", out)
	}
	if len(out) >= len(largeBody) {
		t.Errorf("catalog length %d not smaller than large body %d", len(out), len(largeBody))
	}
}
