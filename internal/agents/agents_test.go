package agents

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestAgentFrontmatter(t *testing.T) {
	tools := []string{"read_file", "grep_search"}
	tests := []struct {
		name    string
		content string
		want    AgentDef
	}{
		{
			name:    "comma tools and metadata",
			content: "---\nname: 'Reviewer'\ndescription: \"Review: code\"\nmodel: gpt-4o\nmode: WorkTree\ntools: read_file, grep_search\nmax_steps: 12\n---\n\n Review changes. \n",
			want: AgentDef{
				Name: "Reviewer", Description: "Review: code", Model: "gpt-4o", Mode: "worktree",
				Tools: tools, MaxSteps: 12, SystemPrompt: "Review changes.",
			},
		},
		{
			name:    "quoted comma tools and filename fallback",
			content: "---\ntools: \"read_file, grep_search\"\nmode: AUTO\nmax_steps: invalid\n---\nBody",
			want:    AgentDef{Name: "fallback", Mode: "auto", Tools: tools, SystemPrompt: "Body"},
		},
		{
			name:    "inline tools and unknown mode",
			content: "---\ntools: ['read_file', \"grep_search\"]\nmode: unknown\nmax_steps: -1\n---",
			want:    AgentDef{Name: "fallback", Mode: "readonly", Tools: tools},
		},
		{
			name:    "bullet tools with BOM and CRLF",
			content: "\ufeff---  \r\ntools:\r\n  - read_file\r\n  - 'grep_search'\r\nmax_steps: 7\r\nmode: auto\r\n---\r\nOne\r\n---\r\nTwo\r\n",
			want:    AgentDef{Name: "fallback", Mode: "auto", Tools: tools, MaxSteps: 7, SystemPrompt: "One\n---\nTwo"},
		},
		{
			name:    "empty inline tools and quoted fallback escape",
			content: "---\ndescription: \"match \\w+\"\ntools: []\n---\nBody",
			want:    AgentDef{Name: "fallback", Description: `match \w+`, Mode: "readonly", SystemPrompt: "Body"},
		},
		{
			name:    "plain markdown",
			content: "\n# Heading\n\nBody\n",
			want:    AgentDef{Name: "fallback", Mode: "readonly", SystemPrompt: "# Heading\n\nBody"},
		},
		{
			name:    "unterminated frontmatter",
			content: "---\nname: broken\nmode: auto\nBody\n",
			want:    AgentDef{Name: "fallback", Mode: "readonly", SystemPrompt: "---\nname: broken\nmode: auto\nBody"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			tt.want.Path = filepath.Join(dir, "fallback.md")
			tt.want.Scope = ScopeProject
			writeFile(t, tt.want.Path, tt.content)
			got, err := LoadFromDirs([]DirSpec{{Dir: dir, Scope: ScopeProject}})
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, []AgentDef{tt.want}) {
				t.Errorf("got %+v, want [%+v]", got, tt.want)
			}
		})
	}
}

func TestDiscoverProjectOverridesGlobal(t *testing.T) {
	workspace := t.TempDir()
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	project := filepath.Join(workspace, ".lyonex", "agents", "local.md")
	global := filepath.Join(xdg, "lyonex", "agents")
	writeFile(t, project, "---\nname: Reviewer\n---\nproject")
	writeFile(t, filepath.Join(global, "reviewer.md"), "global")
	writeFile(t, filepath.Join(global, "writer.md"), "write")

	got, err := Discover(workspace)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Name != "Reviewer" || got[0].Path != project || got[0].Scope != ScopeProject ||
		got[0].SystemPrompt != "project" || got[1].Name != "writer" || got[1].Scope != ScopeGlobal {
		t.Fatalf("expected project Reviewer and global writer, got %+v", got)
	}
	got, err = Discover("")
	if err != nil || len(got) != 2 || got[0].Scope != ScopeGlobal || got[0].SystemPrompt != "global" {
		t.Fatalf("expected global agents only, got %+v, %v", got, err)
	}
}

func TestDiscoverDefaultHomeConfigDir(t *testing.T) {
	home := t.TempDir()
	workspace := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("HOME", home)

	globalFile := filepath.Join(home, ".config", "lyonex", "agents", "auditor.md")
	writeFile(t, globalFile, "---\nmode: readonly\n---\naudit")

	got, err := Discover(workspace)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "auditor" || got[0].Scope != ScopeGlobal || got[0].Path != globalFile {
		t.Fatalf("expected default home global agent, got %+v", got)
	}
}

func TestLoadFromDirsToleranceAndSymlinks(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "agents")
	source := filepath.Join(root, "source.txt")
	writeFile(t, source, "linked")
	writeFile(t, filepath.Join(dir, "ignored.txt"), "ignored")
	writeFile(t, filepath.Join(dir, "sub.md", "nested.md"), "nested")
	writeFile(t, filepath.Join(dir, "z.md"), "---\nname: ALPHA\n---\nlate")
	writeFile(t, filepath.Join(dir, "b.md"), "---\nname: alpha\n---\nfirst")
	for name, target := range map[string]string{
		"a.md":      source,
		"dir.md":    filepath.Join(dir, "sub.md"),
		"broken.md": filepath.Join(root, "missing"),
	} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	got, err := LoadFromDirs([]DirSpec{
		{}, {Dir: filepath.Join(root, "missing")}, {Dir: source}, {Dir: dir, Scope: ScopeProject},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Name != "a" || got[0].SystemPrompt != "linked" ||
		got[1].Name != "alpha" || got[1].SystemPrompt != "first" {
		t.Fatalf("expected linked agent then first alpha, got %+v", got)
	}
}

func TestFind(t *testing.T) {
	list := []AgentDef{{Name: ""}, {Name: "Writer"}, {Name: "Reviewer", SystemPrompt: "review"}}
	if got, ok := Find(list, " rEvIeWeR "); !ok || got.SystemPrompt != "review" {
		t.Errorf("Find returned %+v, %v", got, ok)
	}
	if _, ok := Find(list, ""); ok {
		t.Error("Find matched an empty query")
	}
	if _, ok := Find(list, "missing"); ok {
		t.Error("Find matched a missing agent")
	}
}
