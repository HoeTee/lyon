package tools

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/king-ly01/lyonex/internal/permissions"
)

const (
	maxReadBytes = 256 * 1024
	maxReadLines = 800
)

// --- read_file ---

type ReadFileTool struct{}

func (t *ReadFileTool) Name() string                       { return "read_file" }
func (t *ReadFileTool) Capability() permissions.Capability { return permissions.CapRead }
func (t *ReadFileTool) Description() string {
	return "Read a text file inside the workspace, optionally specifying 1-indexed start_line and end_line."
}
func (t *ReadFileTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"path": {"type": "string", "description": "File path relative to workspace."},
			"start_line": {"type": "integer", "description": "1-indexed start line (inclusive)."},
			"end_line": {"type": "integer", "description": "1-indexed end line (inclusive)."}
		},
		"required": ["path"]
	}`)
}

func (t *ReadFileTool) Execute(ctx context.Context, raw json.RawMessage, env *Env) (string, error) {
	var args struct {
		Path      string `json:"path"`
		StartLine int    `json:"start_line"`
		EndLine   int    `json:"end_line"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	p, err := ResolveSafePath(env.Workspace, args.Path)
	if err != nil {
		return "", err
	}
	f, err := OpenReadNoFollow(p)
	if err != nil {
		return "", err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return "", fmt.Errorf("%q is a directory", args.Path)
	}

	start := args.StartLine
	if start < 1 {
		start = 1
	}
	end := args.EndLine

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)

	var out strings.Builder
	lineNum := 0
	shown := 0
	truncated := false
	for scanner.Scan() {
		lineNum++
		if lineNum < start {
			continue
		}
		if end > 0 && lineNum > end {
			break
		}
		if shown >= maxReadLines || out.Len() >= maxReadBytes {
			truncated = true
			break
		}
		fmt.Fprintf(&out, "%d: %s\n", lineNum, scanner.Text())
		shown++
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	if truncated {
		fmt.Fprintf(&out, "... (truncated at line %d; pass start_line/end_line to read more)\n", lineNum)
	}
	if shown == 0 {
		return "(empty or out of range)", nil
	}
	return out.String(), nil
}

// --- write_file ---

type WriteFileTool struct{}

func (t *WriteFileTool) Name() string                       { return "write_file" }
func (t *WriteFileTool) Capability() permissions.Capability { return permissions.CapWrite }
func (t *WriteFileTool) Description() string {
	return "Create or overwrite a file inside the workspace atomically."
}
func (t *WriteFileTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"path": {"type": "string", "description": "File path relative to workspace."},
			"content": {"type": "string", "description": "Full content to write."}
		},
		"required": ["path", "content"]
	}`)
}

func (t *WriteFileTool) Execute(ctx context.Context, raw json.RawMessage, env *Env) (string, error) {
	var args struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	p, err := ResolveSafePath(env.Workspace, args.Path)
	if err != nil {
		return "", err
	}
	perm := os.FileMode(0o644)
	if info, err := os.Lstat(p); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("refusing to write through symlink")
		}
		perm = info.Mode().Perm()
	}
	if err := AtomicWriteFile(p, []byte(args.Content), perm); err != nil {
		return "", err
	}
	return fmt.Sprintf("wrote %d bytes to %s", len(args.Content), args.Path), nil
}

// --- edit_file ---

type EditFileTool struct{}

func (t *EditFileTool) Name() string                       { return "edit_file" }
func (t *EditFileTool) Capability() permissions.Capability { return permissions.CapWrite }
func (t *EditFileTool) Description() string {
	return "Edit an existing file using exact text replacement (single target/replacement or edits array)."
}
func (t *EditFileTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"path": {"type": "string", "description": "File path relative to workspace."},
			"target": {"type": "string", "description": "Exact text to replace."},
			"replacement": {"type": "string", "description": "Replacement text."},
			"edits": {
				"type": "array",
				"description": "List of {target, replacement} pairs to apply.",
				"items": {
					"type": "object",
					"properties": {
						"target": {"type": "string"},
						"replacement": {"type": "string"}
					},
					"required": ["target", "replacement"]
				}
			}
		},
		"required": ["path"]
	}`)
}

func (t *EditFileTool) Execute(ctx context.Context, raw json.RawMessage, env *Env) (string, error) {
	type editPair struct {
		Target      string `json:"target"`
		Replacement string `json:"replacement"`
	}
	var args struct {
		Path        string     `json:"path"`
		Target      string     `json:"target"`
		Replacement string     `json:"replacement"`
		Edits       []editPair `json:"edits"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	edits := args.Edits
	if len(edits) == 0 {
		if args.Target == "" {
			return "", errors.New("either target or edits must be provided")
		}
		edits = []editPair{{Target: args.Target, Replacement: args.Replacement}}
	}

	p, err := ResolveSafePath(env.Workspace, args.Path)
	if err != nil {
		return "", err
	}
	f, err := OpenReadNoFollow(p)
	if err != nil {
		return "", err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return "", err
	}
	origBytes, err := io.ReadAll(f)
	_ = f.Close()
	if err != nil {
		return "", err
	}

	content := string(origBytes)
	// Validate all targets exist before applying any edit
	for i, e := range edits {
		if e.Target == "" {
			return "", fmt.Errorf("edit[%d]: empty target", i)
		}
		if !strings.Contains(content, e.Target) {
			return "", fmt.Errorf("edit[%d]: target not found in %s", i, args.Path)
		}
	}
	totalReplacements := 0
	for _, e := range edits {
		count := strings.Count(content, e.Target)
		content = strings.ReplaceAll(content, e.Target, e.Replacement)
		totalReplacements += count
	}

	if err := AtomicWriteFile(p, []byte(content), info.Mode().Perm()); err != nil {
		return "", err
	}
	return fmt.Sprintf("applied %d edit(s) (%d replacement(s)) to %s", len(edits), totalReplacements, args.Path), nil
}

// --- list_dir ---

type ListDirTool struct{}

func (t *ListDirTool) Name() string                       { return "list_dir" }
func (t *ListDirTool) Capability() permissions.Capability { return permissions.CapRead }
func (t *ListDirTool) Description() string {
	return "List entries in a workspace directory."
}
func (t *ListDirTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"path": {"type": "string", "description": "Directory path relative to workspace (default '.')."}
		}
	}`)
}

func (t *ListDirTool) Execute(ctx context.Context, raw json.RawMessage, env *Env) (string, error) {
	var args struct {
		Path string `json:"path"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	p, err := ResolveSafePath(env.Workspace, args.Path)
	if err != nil {
		return "", err
	}
	entries, err := os.ReadDir(p)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() {
			name += "/"
		}
		fmt.Fprintln(&out, name)
	}
	if out.Len() == 0 {
		return "(empty directory)", nil
	}
	return out.String(), nil
}

// --- find_files ---

type FindFilesTool struct{}

func (t *FindFilesTool) Name() string                       { return "find_files" }
func (t *FindFilesTool) Capability() permissions.Capability { return permissions.CapRead }
func (t *FindFilesTool) Description() string {
	return "Find files inside the workspace matching a glob pattern (matched against filename or relative path)."
}
func (t *FindFilesTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"path": {"type": "string", "description": "Search root relative to workspace (default '.')."},
			"pattern": {"type": "string", "description": "Glob pattern such as '*.go' or '*test*'."}
		}
	}`)
}

func (t *FindFilesTool) Execute(ctx context.Context, raw json.RawMessage, env *Env) (string, error) {
	var args struct {
		Path    string `json:"path"`
		Pattern string `json:"pattern"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	root, err := ResolveSafePath(env.Workspace, args.Path)
	if err != nil {
		return "", err
	}
	pattern := strings.TrimSpace(args.Pattern)
	if pattern == "" {
		pattern = "*"
	}

	var matches []string
	const maxMatches = 200
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, werr error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if werr != nil {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "node_modules" || name == "vendor" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		okName, _ := filepath.Match(pattern, d.Name())
		okRel, _ := filepath.Match(pattern, rel)
		if okName || okRel {
			matches = append(matches, rel)
			if len(matches) >= maxMatches {
				return filepath.SkipAll
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, filepath.SkipAll) {
		return "", err
	}
	sort.Strings(matches)
	if len(matches) == 0 {
		return "(no matching files)", nil
	}
	return strings.Join(matches, "\n") + "\n", nil
}

// --- grep_search ---

type GrepSearchTool struct{}

func (t *GrepSearchTool) Name() string                       { return "grep_search" }
func (t *GrepSearchTool) Capability() permissions.Capability { return permissions.CapRead }
func (t *GrepSearchTool) Description() string {
	return "Search for text or regex matches across files inside the workspace."
}
func (t *GrepSearchTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"query": {"type": "string", "description": "Substring or regex to search for."},
			"path": {"type": "string", "description": "Directory or file relative to workspace (default '.')."},
			"regex": {"type": "boolean", "description": "Treat query as a Go regular expression."},
			"case_insensitive": {"type": "boolean", "description": "Case-insensitive search."}
		},
		"required": ["query"]
	}`)
}

func (t *GrepSearchTool) Execute(ctx context.Context, raw json.RawMessage, env *Env) (string, error) {
	var args struct {
		Query           string `json:"query"`
		Path            string `json:"path"`
		Regex           bool   `json:"regex"`
		CaseInsensitive bool   `json:"case_insensitive"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	if args.Query == "" {
		return "", errors.New("query cannot be empty")
	}
	root, err := ResolveSafePath(env.Workspace, args.Path)
	if err != nil {
		return "", err
	}

	var re *regexp.Regexp
	if args.Regex {
		expr := args.Query
		if args.CaseInsensitive {
			expr = "(?i)" + expr
		}
		re, err = regexp.Compile(expr)
		if err != nil {
			return "", fmt.Errorf("invalid regex: %w", err)
		}
	}
	needle := args.Query
	if args.CaseInsensitive {
		needle = strings.ToLower(needle)
	}

	var out strings.Builder
	hits := 0
	const maxHits = 100

	searchFile := func(fullPath string) {
		f, err := OpenReadNoFollow(fullPath)
		if err != nil {
			return
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil || info.IsDir() || info.Size() > 2*1024*1024 {
			return
		}
		rel, _ := filepath.Rel(env.Workspace, fullPath)
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		lineNum := 0
		for scanner.Scan() {
			lineNum++
			line := scanner.Text()
			if strings.ContainsRune(line, '\x00') {
				return // skip binary file
			}
			matched := false
			if re != nil {
				matched = re.MatchString(line)
			} else if args.CaseInsensitive {
				matched = strings.Contains(strings.ToLower(line), needle)
			} else {
				matched = strings.Contains(line, needle)
			}
			if matched {
				fmt.Fprintf(&out, "%s:%d: %s\n", rel, lineNum, line)
				hits++
				if hits >= maxHits {
					return
				}
			}
		}
	}

	info, err := os.Lstat(root)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		searchFile(root)
	} else {
		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, werr error) error {
			if ctx.Err() != nil || hits >= maxHits {
				return filepath.SkipAll
			}
			if werr != nil || d.Type()&os.ModeSymlink != 0 {
				return nil
			}
			if d.IsDir() {
				name := d.Name()
				if name == ".git" || name == "node_modules" || name == "vendor" {
					return filepath.SkipDir
				}
				return nil
			}
			searchFile(path)
			return nil
		})
	}

	if hits == 0 {
		return "(no matches)", nil
	}
	if hits >= maxHits {
		fmt.Fprintf(&out, "... (capped at %d matches)\n", maxHits)
	}
	return out.String(), nil
}
