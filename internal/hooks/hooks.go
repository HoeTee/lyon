// Package hooks runs user-defined shell commands before and after tool calls.
// Rules come from the global config dir and from <workspace>/.lyonex/hooks.json.
package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/king-ly01/lyonex/internal/config"
)

const (
	ScopeGlobal  = "global"
	ScopeProject = "project"

	EventPreTool  = "pre_tool"
	EventPostTool = "post_tool"

	// Every hook gets these three variables. Inherited copies are dropped first.
	EnvHookEvent = "LYONEX_HOOK_EVENT"
	EnvToolName  = "LYONEX_TOOL_NAME"
	EnvWorkspace = "LYONEX_WORKSPACE"

	// DefaultTimeout bounds a hook that sets no timeout_ms.
	DefaultTimeout = 5 * time.Second

	maxHookOutputBytes = 64 * 1024
)

// ErrUntrustedProjectHook is returned when refusing to run a project-scoped hook
// in an untrusted workspace.
var ErrUntrustedProjectHook = errors.New("refusing to execute project hook in untrusted workspace")

// HookRule is one hook command from hooks.json.
type HookRule struct {
	Matcher   string `json:"matcher"`
	Command   string `json:"command"`
	TimeoutMS int    `json:"timeout_ms,omitempty"`
	Disabled  bool   `json:"disabled,omitempty"`
}

// HooksFile is the hooks.json document.
type HooksFile struct {
	PreTool  []HookRule `json:"pre_tool,omitempty"`
	PostTool []HookRule `json:"post_tool,omitempty"`
}

// LoadedRule is a HookRule together with the scope and file it came from.
type LoadedRule struct {
	HookRule
	Scope      string `json:"scope"`
	SourcePath string `json:"source_path"`
}

// Manager holds the loaded rules. They are never edited in place; Load and
// Reload build a new set and the mutex only guards the swap.
type Manager struct {
	mu             sync.RWMutex
	preTool        []LoadedRule
	postTool       []LoadedRule
	workspace      string
	trustCheck     func() bool
	projectAllowed bool
}

// HasProjectFile reports whether <workspace>/.lyonex/hooks.json exists as a non-directory file.
func HasProjectFile(workspace string) bool {
	if strings.TrimSpace(workspace) == "" {
		return false
	}
	info, err := os.Stat(filepath.Join(workspace, ".lyonex", "hooks.json"))
	return err == nil && !info.IsDir()
}

// LoadGlobal loads only global rules and runs them in workspace by default.
func LoadGlobal(workspace string) (*Manager, error) {
	m := &Manager{workspace: workspace}
	if dir, err := config.ConfigDir(); err == nil && strings.TrimSpace(dir) != "" {
		pre, post, err := loadFile(filepath.Join(dir, "hooks.json"), ScopeGlobal)
		if err != nil {
			return nil, err
		}
		m.preTool, m.postTool = pre, post
	}
	return m, nil
}

// Load reads global rules followed by rules from <workspace>/.lyonex/hooks.json.
func Load(workspace string) (*Manager, error) {
	return LoadWithTrust(workspace, true)
}

// LoadWithTrust loads global rules and, when projectTrusted is true, also loads
// rules from <workspace>/.lyonex/hooks.json.
func LoadWithTrust(workspace string, projectTrusted bool) (*Manager, error) {
	m, err := LoadGlobal(workspace)
	if err != nil || !projectTrusted {
		return m, err
	}
	m.projectAllowed = true
	if workspace != "" {
		pre, post, err := loadFile(filepath.Join(workspace, ".lyonex", "hooks.json"), ScopeProject)
		if err != nil {
			return nil, err
		}
		m.preTool = append(m.preTool, pre...)
		m.postTool = append(m.postTool, post...)
	}
	return m, nil
}

// Reload preserves both rules and workspace on failure. Call SetWorkspace to
// reuse the previous rules in a new directory or LoadGlobal to drop project rules.
func (m *Manager) Reload(workspace string) error {
	if m == nil {
		return errors.New("hooks: reload of nil manager")
	}
	m.mu.RLock()
	check := m.trustCheck
	m.mu.RUnlock()
	return m.ReloadWithTrust(workspace, check == nil || check())
}

// ReloadWithTrust reloads rules for workspace using the explicit projectTrusted flag,
// preserving trustCheck across reloads and preserving prior state on failure.
func (m *Manager) ReloadWithTrust(workspace string, projectTrusted bool) error {
	if m == nil {
		return errors.New("hooks: reload of nil manager")
	}
	next, err := LoadWithTrust(workspace, projectTrusted)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.preTool, m.postTool, m.workspace = next.preTool, next.postTool, next.workspace
	m.projectAllowed = next.projectAllowed
	m.mu.Unlock()
	return nil
}

// SetTrustCheck registers an optional runtime predicate consulted before
// executing or reloading project-scoped hooks.
func (m *Manager) SetTrustCheck(fn func() bool) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.trustCheck = fn
	m.mu.Unlock()
}

// ProjectAllowed reports whether project-scoped hooks are currently allowed to run.
func (m *Manager) ProjectAllowed() bool {
	if m == nil {
		return false
	}
	m.mu.RLock()
	allowed, check := m.projectAllowed, m.trustCheck
	m.mu.RUnlock()
	return allowed && (check == nil || check())
}

// Rules returns copies of the loaded pre_tool and post_tool rules in run order.
func (m *Manager) Rules() (pre, post []LoadedRule) {
	if m == nil {
		return nil, nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return append([]LoadedRule(nil), m.preTool...), append([]LoadedRule(nil), m.postTool...)
}

// SetWorkspace changes the default working directory without reloading rules.
func (m *Manager) SetWorkspace(workspace string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.workspace = workspace
	m.mu.Unlock()
}

// Workspace returns the default working directory for hooks.
func (m *Manager) Workspace() string {
	if m == nil {
		return ""
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.workspace
}

// RunPreTool runs the matching pre_tool hooks in order and stops at the first
// failure, including a hook that cannot start, times out or is cancelled. The
// returned error carries the hook's trimmed output.
func (m *Manager) RunPreTool(ctx context.Context, toolName string, args json.RawMessage, workspace string) error {
	if m == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	rules, ws, allowProject := m.snapshot(false, workspace)
	event := hookEvent{
		Event:     EventPreTool,
		Tool:      toolName,
		Arguments: normalizeJSON(args),
		Workspace: ws,
	}
	for _, rule := range rules {
		if !rule.appliesTo(toolName) {
			continue
		}
		out, err := runHook(ctx, rule, event, allowProject)
		if err != nil {
			return hookError(EventPreTool, rule.HookRule, out, err)
		}
	}
	return nil
}

// RunPostTool runs the matching post_tool hooks in order and returns the
// trimmed output of each. A failing hook adds a warning instead and the
// remaining hooks still run.
func (m *Manager) RunPostTool(ctx context.Context, toolName string, args json.RawMessage, output string, execErr error, workspace string) []string {
	if m == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	rules, ws, allowProject := m.snapshot(true, workspace)
	errText := ""
	if execErr != nil {
		errText = execErr.Error()
	}
	event := hookEvent{
		Event:     EventPostTool,
		Tool:      toolName,
		Arguments: normalizeJSON(args),
		Workspace: ws,
		Output:    &output,
		Error:     &errText,
	}
	var results []string
	for _, rule := range rules {
		if !rule.appliesTo(toolName) {
			continue
		}
		out, err := runHook(ctx, rule, event, allowProject)
		if err != nil {
			results = append(results, hookError(EventPostTool, rule.HookRule, out, err).Error())
			continue
		}
		if out != "" {
			results = append(results, out)
		}
	}
	return results
}

// snapshot returns the rules of one phase and the directory to run them in.
// The rule slices are immutable, so they are safe to use after the unlock.
// An empty workspace uses the manager's current default.
func (m *Manager) snapshot(post bool, workspace string) ([]LoadedRule, string, bool) {
	m.mu.RLock()
	allowed, check := m.projectAllowed, m.trustCheck
	rules := m.preTool
	if post {
		rules = m.postTool
	}
	if workspace == "" {
		workspace = m.workspace
	}
	m.mu.RUnlock()
	return rules, workspace, allowed && (check == nil || check())
}

// loadFile reads one hooks.json. Only a missing file is tolerated.
func loadFile(path, scope string) (pre, post []LoadedRule, err error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", path, err)
	}
	var hf HooksFile
	if err := json.Unmarshal(data, &hf); err != nil {
		return nil, nil, fmt.Errorf("parse %s: %w", path, err)
	}
	for _, r := range hf.PreTool {
		pre = append(pre, LoadedRule{HookRule: r, Scope: scope, SourcePath: path})
	}
	for _, r := range hf.PostTool {
		post = append(post, LoadedRule{HookRule: r, Scope: scope, SourcePath: path})
	}
	return pre, post, nil
}

// appliesTo reports whether the rule runs for toolName.
func (r LoadedRule) appliesTo(toolName string) bool {
	return !r.Disabled && strings.TrimSpace(r.Command) != "" && MatchTool(r.Matcher, toolName)
}

// MatchTool reports whether matcher selects toolName. An empty matcher or "*"
// selects every tool. A matcher containing a regular expression
// metacharacter is tried as the anchored expression ^(?:matcher)$. Otherwise
// the match is a case-insensitive exact or glob comparison.
func MatchTool(matcher, toolName string) bool {
	matcher = strings.TrimSpace(matcher)
	if matcher == "" || matcher == "*" {
		return true
	}
	if strings.ContainsAny(matcher, "^$.*+?()[]{}|") {
		if re, err := regexp.Compile(`^(?:` + matcher + `)$`); err == nil {
			return re.MatchString(toolName)
		}
	}
	if strings.EqualFold(matcher, toolName) {
		return true
	}
	matched, err := filepath.Match(strings.ToLower(matcher), strings.ToLower(toolName))
	return err == nil && matched
}

// hookEvent is the JSON document every hook receives on stdin. Output and
// Error are nil for pre_tool and always set for post_tool, even when empty.
type hookEvent struct {
	Event     string          `json:"event"`
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
	Workspace string          `json:"workspace"`
	Output    *string         `json:"output,omitempty"`
	Error     *string         `json:"error,omitempty"`
}

// normalizeJSON turns empty, missing or invalid input into null so the event
// always encodes.
func normalizeJSON(raw json.RawMessage) json.RawMessage {
	if !json.Valid(raw) {
		return json.RawMessage("null")
	}
	return raw
}

// hookEnv returns the inherited environment with the three hook variables
// replaced, so a hook never sees a stale LYONEX_* value from its parent.
func hookEnv(event, tool, workspace string) []string {
	env := make([]string, 0, len(os.Environ())+3)
	for _, kv := range os.Environ() {
		if key, _, _ := strings.Cut(kv, "="); key == EnvHookEvent || key == EnvToolName || key == EnvWorkspace {
			continue
		}
		env = append(env, kv)
	}
	return append(env,
		EnvHookEvent+"="+event,
		EnvToolName+"="+tool,
		EnvWorkspace+"="+workspace,
	)
}

// hookError describes a failed hook, with its trimmed output when it has any.
func hookError(event string, rule HookRule, output string, err error) error {
	if output == "" {
		return fmt.Errorf("%s hook %q: %w", event, rule.Command, err)
	}
	return fmt.Errorf("%s hook %q: %w\n%s", event, rule.Command, err, output)
}

// runHook runs one hook with /bin/sh -c in workspace, feeds it the event on
// stdin and returns its trimmed combined output. The whole process group is
// killed when the hook exceeds its timeout or the context ends.
func runHook(ctx context.Context, rule LoadedRule, event hookEvent, allowProject bool) (string, error) {
	if rule.Scope == ScopeProject && !allowProject {
		return "", fmt.Errorf("%w: %s", ErrUntrustedProjectHook, rule.SourcePath)
	}
	payload, err := json.Marshal(event)
	if err != nil {
		return "", fmt.Errorf("encode event: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("cancelled before start: %w", err)
	}

	timeout := DefaultTimeout
	if rule.TimeoutMS > 0 {
		timeout = time.Duration(rule.TimeoutMS) * time.Millisecond
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.Command("/bin/sh", "-c", rule.Command)
	cmd.Dir = event.Workspace
	cmd.Stdin = bytes.NewReader(payload)
	cmd.Env = hookEnv(event.Event, event.Tool, event.Workspace)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 250 * time.Millisecond
	outBuf := newBoundedBuffer(maxHookOutputBytes)
	cmd.Stdout = outBuf
	cmd.Stderr = outBuf

	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("start: %w", err)
	}

	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()

	var waitErr error
	timedOut := false
	select {
	case waitErr = <-done:
	case <-runCtx.Done():
		timedOut = true
		if cmd.Process != nil && cmd.Process.Pid > 0 {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		waitErr = <-done
	}

	output := strings.TrimSpace(outBuf.String())
	switch {
	case timedOut && ctx.Err() != nil:
		return output, fmt.Errorf("cancelled (process group killed): %w", ctx.Err())
	case timedOut:
		return output, fmt.Errorf("timed out after %s (process group killed)", timeout)
	case waitErr != nil:
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) && exitErr.ExitCode() >= 0 {
			return output, fmt.Errorf("exited with code %d", exitErr.ExitCode())
		}
		return output, fmt.Errorf("%w", waitErr)
	}
	return output, nil
}

// boundedBuffer is a writer shared by stdout and stderr that keeps at most
// max bytes, so a flooding hook cannot grow the result without limit.
type boundedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
	max int
}

func newBoundedBuffer(max int) *boundedBuffer {
	return &boundedBuffer{max: max}
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if room := b.max - b.buf.Len(); room > 0 {
		b.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (b *boundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
