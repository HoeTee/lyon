package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/king-ly01/lyonex/internal/permissions"
	"github.com/king-ly01/lyonex/internal/sandbox"
)

const (
	defaultShellTimeoutSec = 30
	maxShellTimeoutSec     = 300
	maxShellOutputBytes    = 64 * 1024

	// MaxBackgroundTasks caps the background tasks a TaskManager keeps in TaskRunning.
	MaxBackgroundTasks = 16

	// sandboxStartupExit is the exit code the self-exec wrapper uses when Landlock
	// could not be applied; see sandbox/exec_linux.go.
	sandboxStartupExit = 126
)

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
	if b.buf.Len()+len(p) > b.max {
		// Copy into a fresh buffer before resetting to avoid slice aliasing.
		existing := b.buf.Bytes()
		combined := make([]byte, 0, len(existing)+len(p))
		combined = append(combined, existing...)
		combined = append(combined, p...)
		if len(combined) > b.max {
			combined = combined[len(combined)-b.max:]
		}
		b.buf.Reset()
		_, _ = b.buf.Write(combined)
		return len(p), nil
	}
	return b.buf.Write(p)
}

func (b *boundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// --- shell ---

type ShellTool struct{}

func (t *ShellTool) Name() string                       { return "shell" }
func (t *ShellTool) Capability() permissions.Capability { return permissions.CapShell }
func (t *ShellTool) Description() string {
	return "Execute a Linux shell command (/bin/sh -c) in the workspace with timeout and full process-group cleanup."
}
func (t *ShellTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"command": {"type": "string", "description": "Shell command to execute."},
			"timeout_seconds": {"type": "integer", "description": "Timeout in seconds (default 30, max 300)."}
		},
		"required": ["command"]
	}`)
}

func (t *ShellTool) Execute(ctx context.Context, raw json.RawMessage, env *Env) (string, error) {
	var args struct {
		Command        string `json:"command"`
		TimeoutSeconds int    `json:"timeout_seconds"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	if strings.TrimSpace(args.Command) == "" {
		return "", errors.New("command cannot be empty")
	}
	timeoutSec := args.TimeoutSeconds
	if timeoutSec <= 0 {
		timeoutSec = defaultShellTimeoutSec
	}
	if timeoutSec > maxShellTimeoutSec {
		timeoutSec = maxShellTimeoutSec
	}

	runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
	defer cancel()

	var ws string
	var sbMode sandbox.Mode
	if env != nil {
		ws = env.Workspace
		sbMode = env.Sandbox
	}
	mode, err := sandbox.ParseMode(string(sbMode))
	if err != nil {
		return "", fmt.Errorf("invalid sandbox mode: %w", err)
	}
	cmd, err := sandbox.BuildShellCommand(mode, ws, args.Command)
	if err != nil {
		return "", fmt.Errorf("build sandbox shell: %w", err)
	}

	outBuf := newBoundedBuffer(maxShellOutputBytes)
	cmd.Stdout = outBuf
	cmd.Stderr = outBuf

	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("start shell: %w", err)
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
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		waitErr = <-done
	}

	output := strings.TrimSpace(outBuf.String())
	if timedOut {
		if ctx.Err() != nil {
			return output, fmt.Errorf("command cancelled (process group killed)")
		}
		return output, fmt.Errorf("command timed out after %ds (process group killed)\n%s", timeoutSec, output)
	}
	if waitErr != nil {
		exitCode := 1
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		}
		// The wrapper could not apply Landlock in the child even though the parent
		// probe passed (for example a workspace the child cannot open as a rule).
		if mode != sandbox.ModeOff && exitCode == sandboxStartupExit && strings.Contains(output, "sandbox:") {
			return "", fmt.Errorf("sandboxed shell did not start (exit code %d): %s; re-run with --sandbox off or set sandbox=off to run without a sandbox", exitCode, output)
		}
		if output == "" {
			return fmt.Sprintf("exit code %d", exitCode), nil
		}
		return fmt.Sprintf("exit code %d\n%s", exitCode, output), nil
	}
	if output == "" {
		return "(no output, exit code 0)", nil
	}
	return output, nil
}

// --- Background TaskManager ---

type TaskStatus string

const (
	TaskRunning TaskStatus = "running"
	TaskDone    TaskStatus = "done"
	TaskFailed  TaskStatus = "failed"
	TaskKilled  TaskStatus = "killed"
)

type BackgroundTask struct {
	ID        string
	Command   string
	StartedAt time.Time
	EndedAt   time.Time
	Status    TaskStatus
	ExitCode  int
	PID       int

	mu     sync.Mutex
	cmd    *exec.Cmd
	output *boundedBuffer
}

type TaskSnapshot struct {
	ID        string     `json:"id"`
	Command   string     `json:"command"`
	Status    TaskStatus `json:"status"`
	ExitCode  int        `json:"exit_code"`
	PID       int        `json:"pid"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   time.Time  `json:"ended_at,omitempty"`
	Output    string     `json:"output,omitempty"`
}

type TaskManager struct {
	mu     sync.Mutex
	nextID int
	// active counts tasks in TaskRunning. Lock order is always tm.mu before bt.mu, so
	// a slot is reserved before spawn and released exactly once when a task leaves
	// TaskRunning, whichever of Kill or wait gets there first.
	active int
	tasks  map[string]*BackgroundTask
	order  []string
}

func NewTaskManager() *TaskManager {
	return &TaskManager{
		tasks: make(map[string]*BackgroundTask),
	}
}

func (tm *TaskManager) Start(workDir, command string) (*TaskSnapshot, error) {
	return tm.StartWithSandbox(workDir, command, sandbox.ModeWorkspaceWrite)
}

// reserve takes a running slot before spawn so concurrent starters cannot exceed MaxBackgroundTasks.
func (tm *TaskManager) reserve() error {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	if tm.active >= MaxBackgroundTasks {
		return fmt.Errorf("background task limit reached (%d/%d running); kill one with manage_task and retry", MaxBackgroundTasks, MaxBackgroundTasks)
	}
	tm.active++
	return nil
}

// releaseLocked gives a running slot back. The caller holds tm.mu, so active equals
// the number of TaskRunning tasks whenever tm.mu is held.
func (tm *TaskManager) releaseLocked() {
	tm.active--
}

func (tm *TaskManager) StartWithSandbox(workDir, command string, mode sandbox.Mode) (*TaskSnapshot, error) {
	mode, err := sandbox.ParseMode(string(mode))
	if err != nil {
		return nil, err
	}
	cmd, err := sandbox.BuildShellCommand(mode, workDir, command)
	if err != nil {
		return nil, err
	}
	if err := tm.reserve(); err != nil {
		return nil, err
	}
	outBuf := newBoundedBuffer(maxShellOutputBytes)
	cmd.Stdout = outBuf
	cmd.Stderr = outBuf

	if err := cmd.Start(); err != nil {
		tm.mu.Lock()
		tm.releaseLocked()
		tm.mu.Unlock()
		return nil, err
	}

	tm.mu.Lock()
	defer tm.mu.Unlock()
	tm.nextID++
	id := fmt.Sprintf("task-%d", tm.nextID)
	bt := &BackgroundTask{
		ID:        id,
		Command:   command,
		StartedAt: time.Now().UTC(),
		Status:    TaskRunning,
		PID:       cmd.Process.Pid,
		cmd:       cmd,
		output:    outBuf,
	}
	tm.tasks[id] = bt
	tm.order = append(tm.order, id)
	go tm.wait(bt)

	snap := bt.snapshot(false)
	return &snap, nil
}

// wait records how a started task ended. Kill may have claimed the transition already.
func (tm *TaskManager) wait(bt *BackgroundTask) {
	err := bt.cmd.Wait()
	tm.mu.Lock()
	defer tm.mu.Unlock()
	bt.mu.Lock()
	defer bt.mu.Unlock()
	if bt.Status == TaskKilled {
		return
	}
	bt.EndedAt = time.Now().UTC()
	tm.releaseLocked()
	if err != nil {
		bt.Status = TaskFailed
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			bt.ExitCode = exitErr.ExitCode()
		} else {
			bt.ExitCode = 1
		}
		return
	}
	bt.Status = TaskDone
	bt.ExitCode = 0
}

func (bt *BackgroundTask) snapshot(includeOutput bool) TaskSnapshot {
	bt.mu.Lock()
	defer bt.mu.Unlock()
	s := TaskSnapshot{
		ID:        bt.ID,
		Command:   bt.Command,
		Status:    bt.Status,
		ExitCode:  bt.ExitCode,
		PID:       bt.PID,
		StartedAt: bt.StartedAt,
		EndedAt:   bt.EndedAt,
	}
	if includeOutput {
		s.Output = bt.output.String()
	}
	return s
}

func (tm *TaskManager) List() []TaskSnapshot {
	tm.mu.Lock()
	ids := append([]string(nil), tm.order...)
	tasks := make([]*BackgroundTask, 0, len(ids))
	for _, id := range ids {
		if t, ok := tm.tasks[id]; ok {
			tasks = append(tasks, t)
		}
	}
	tm.mu.Unlock()

	out := make([]TaskSnapshot, 0, len(tasks))
	for _, t := range tasks {
		out = append(out, t.snapshot(false))
	}
	return out
}

func (tm *TaskManager) Status(id string) (*TaskSnapshot, error) {
	tm.mu.Lock()
	bt, ok := tm.tasks[id]
	tm.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("task %q not found", id)
	}
	snap := bt.snapshot(true)
	return &snap, nil
}

func (tm *TaskManager) Kill(id string) error {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	bt, ok := tm.tasks[id]
	if !ok {
		return fmt.Errorf("task %q not found", id)
	}
	bt.mu.Lock()
	defer bt.mu.Unlock()
	if bt.Status != TaskRunning {
		return nil
	}
	bt.Status = TaskKilled
	bt.EndedAt = time.Now().UTC()
	tm.releaseLocked()
	if bt.PID > 0 {
		_ = syscall.Kill(-bt.PID, syscall.SIGKILL)
	}
	return nil
}

func (tm *TaskManager) KillAll() {
	for _, s := range tm.List() {
		if s.Status == TaskRunning {
			_ = tm.Kill(s.ID)
		}
	}
}

// --- background_run ---

type BackgroundRunTool struct{}

func (t *BackgroundRunTool) Name() string                       { return "background_run" }
func (t *BackgroundRunTool) Capability() permissions.Capability { return permissions.CapShell }
func (t *BackgroundRunTool) Description() string {
	return "Start a long-running shell command asynchronously in the background and return its task_id."
}
func (t *BackgroundRunTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"command": {"type": "string", "description": "Shell command to run in the background."}
		},
		"required": ["command"]
	}`)
}

func (t *BackgroundRunTool) Execute(ctx context.Context, raw json.RawMessage, env *Env) (string, error) {
	var args struct {
		Command string `json:"command"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	if strings.TrimSpace(args.Command) == "" {
		return "", errors.New("command cannot be empty")
	}
	if env == nil || env.Tasks == nil {
		return "", errors.New("task manager not initialized")
	}
	sbMode := sandbox.ModeWorkspaceWrite
	if env.Sandbox != "" {
		sbMode = env.Sandbox
	}
	snap, err := env.Tasks.StartWithSandbox(env.Workspace, args.Command, sbMode)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("started %s (pid=%d): %s", snap.ID, snap.PID, snap.Command), nil
}

// --- manage_task ---

type ManageTaskTool struct{}

func (t *ManageTaskTool) Name() string                       { return "manage_task" }
func (t *ManageTaskTool) Capability() permissions.Capability { return permissions.CapShell }
func (t *ManageTaskTool) Description() string {
	return "Manage background tasks: list all tasks, inspect status/output of a task, or kill a running task."
}
func (t *ManageTaskTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"action": {"type": "string", "enum": ["list", "status", "kill"], "description": "Action to perform."},
			"task_id": {"type": "string", "description": "Task ID (required for status and kill)."}
		},
		"required": ["action"]
	}`)
}

func (t *ManageTaskTool) Execute(ctx context.Context, raw json.RawMessage, env *Env) (string, error) {
	var args struct {
		Action string `json:"action"`
		TaskID string `json:"task_id"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	if env == nil || env.Tasks == nil {
		return "", errors.New("task manager not initialized")
	}

	switch args.Action {
	case "list":
		list := env.Tasks.List()
		if len(list) == 0 {
			return "(no background tasks)", nil
		}
		var out strings.Builder
		for _, s := range list {
			fmt.Fprintf(&out, "%s [%s] pid=%d cmd=%q\n", s.ID, s.Status, s.PID, s.Command)
		}
		return out.String(), nil
	case "status":
		if args.TaskID == "" {
			return "", errors.New("task_id is required for status")
		}
		s, err := env.Tasks.Status(args.TaskID)
		if err != nil {
			return "", err
		}
		out := strings.TrimSpace(s.Output)
		if out == "" {
			out = "(no output yet)"
		}
		return fmt.Sprintf("%s [%s] exit=%d pid=%d\n%s", s.ID, s.Status, s.ExitCode, s.PID, out), nil
	case "kill":
		if args.TaskID == "" {
			return "", errors.New("task_id is required for kill")
		}
		if err := env.Tasks.Kill(args.TaskID); err != nil {
			return "", err
		}
		return fmt.Sprintf("killed %s", args.TaskID), nil
	default:
		return "", fmt.Errorf("unknown action %q (expected list, status, or kill)", args.Action)
	}
}
