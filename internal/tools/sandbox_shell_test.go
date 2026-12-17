package tools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/king-ly01/lyonex/internal/sandbox"
)

func TestShellToolLandlockSandboxKernelEnforcement(t *testing.T) {
	if !sandbox.Supported() {
		t.Skip("Landlock LSM not supported by running kernel")
	}

	ws := t.TempDir()
	outsideDir, err := os.MkdirTemp("/var/tmp", "lyonex-tools-ll-*")
	if err != nil {
		t.Fatalf("MkdirTemp /var/tmp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(outsideDir) })

	sh := &ShellTool{}
	ctx := context.Background()

	t.Run("workspace-write allows workspace and blocks outside write", func(t *testing.T) {
		env := &Env{Workspace: ws, Sandbox: sandbox.ModeWorkspaceWrite}

		argsOK, _ := json.Marshal(map[string]any{"command": "echo inside > inside.txt && cat inside.txt"})
		out, err := sh.Execute(ctx, argsOK, env)
		if err != nil {
			t.Fatalf("workspace write execute err: %v", err)
		}
		if strings.TrimSpace(out) != "inside" {
			t.Fatalf("unexpected workspace write out = %q", out)
		}

		blockedFile := filepath.Join(outsideDir, "escaped.txt")
		argsBlock, _ := json.Marshal(map[string]any{"command": "echo pwn > " + blockedFile})
		outBlock, err := sh.Execute(ctx, argsBlock, env)
		if err != nil {
			t.Fatalf("shell returned unexpected transport error: %v", err)
		}
		if !strings.HasPrefix(outBlock, "exit code ") || strings.HasPrefix(outBlock, "exit code 0") {
			t.Fatalf("expected non-zero exit when kernel blocked outside write, got: %q", outBlock)
		}
		if _, statErr := os.Stat(blockedFile); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("escaped file was created despite Landlock sandbox! stat=%v", statErr)
		}
	})

	t.Run("read-only blocks workspace write", func(t *testing.T) {
		env := &Env{Workspace: ws, Sandbox: sandbox.ModeReadOnly}
		roFile := filepath.Join(ws, "ro-denied.txt")
		argsRO, _ := json.Marshal(map[string]any{"command": "echo nope > " + roFile})
		out, err := sh.Execute(ctx, argsRO, env)
		if err != nil {
			t.Fatalf("shell returned unexpected transport error: %v", err)
		}
		if !strings.HasPrefix(out, "exit code ") || strings.HasPrefix(out, "exit code 0") {
			t.Fatalf("expected non-zero exit in read-only sandbox, got: %q", out)
		}
		if _, statErr := os.Stat(roFile); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("read-only file was created despite Landlock sandbox! stat=%v", statErr)
		}
	})

	t.Run("background_run enforces workspace-write sandbox", func(t *testing.T) {
		tm := NewTaskManager()
		defer tm.KillAll()

		bg := &BackgroundRunTool{}
		env := &Env{Workspace: ws, Tasks: tm, Sandbox: sandbox.ModeWorkspaceWrite}
		blockedFile := filepath.Join(outsideDir, "bg-escaped.txt")
		argsBG, _ := json.Marshal(map[string]any{"command": "echo bg > " + blockedFile})
		if _, err := bg.Execute(ctx, argsBG, env); err != nil {
			t.Fatalf("background_run execute err: %v", err)
		}

		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			snap, err := tm.Status("task-1")
			if err == nil && snap.Status != TaskRunning {
				if snap.Status != TaskFailed || snap.ExitCode == 0 {
					t.Fatalf("expected background task to fail under Landlock, got status=%s exit=%d out=%q", snap.Status, snap.ExitCode, snap.Output)
				}
				if _, statErr := os.Stat(blockedFile); !errors.Is(statErr, os.ErrNotExist) {
					t.Fatalf("background task bypassed Landlock! stat=%v", statErr)
				}
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatal("timed out waiting for background task")
	})
}
