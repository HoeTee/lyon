package sandbox

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestDetectABIAndSupported(t *testing.T) {
	abi, err := DetectABI()
	if err != nil {
		t.Fatalf("DetectABI() error = %v", err)
	}
	if abi < 1 {
		t.Fatalf("DetectABI() = %d, want >= 1", abi)
	}
	if !Supported() {
		t.Fatal("Supported() = false, want true")
	}
}

func TestModeHelpers(t *testing.T) {
	parseCases := []struct {
		raw     string
		want    Mode
		wantErr bool
	}{
		{raw: "", want: ModeWorkspaceWrite},
		{raw: "   ", want: ModeWorkspaceWrite},
		{raw: "workspace-write", want: ModeWorkspaceWrite},
		{raw: "WORKSPACE-WRITE", want: ModeWorkspaceWrite},
		{raw: " Workspace-Write ", want: ModeWorkspaceWrite},
		{raw: "read-only", want: ModeReadOnly},
		{raw: "Read-Only", want: ModeReadOnly},
		{raw: "off", want: ModeOff},
		{raw: " OFF ", want: ModeOff},
		{raw: "invalid", wantErr: true},
		{raw: "unrestricted", wantErr: true},
	}

	for _, tc := range parseCases {
		got, err := ParseMode(tc.raw)
		if tc.wantErr {
			if err == nil {
				t.Errorf("ParseMode(%q) error = nil, want non-nil", tc.raw)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseMode(%q) unexpected error = %v", tc.raw, err)
			continue
		}
		if got != tc.want {
			t.Errorf("ParseMode(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}

	strictCases := []struct {
		mode Mode
		want int
	}{
		{mode: ModeOff, want: 0},
		{mode: ModeWorkspaceWrite, want: 1},
		{mode: ModeReadOnly, want: 2},
		{mode: Mode("unknown"), want: 0},
	}
	for _, tc := range strictCases {
		if got := Strictness(tc.mode); got != tc.want {
			t.Errorf("Strictness(%q) = %d, want %d", tc.mode, got, tc.want)
		}
	}

	stricterCases := []struct {
		a, b, want Mode
	}{
		{ModeOff, ModeWorkspaceWrite, ModeWorkspaceWrite},
		{ModeWorkspaceWrite, ModeOff, ModeWorkspaceWrite},
		{ModeWorkspaceWrite, ModeReadOnly, ModeReadOnly},
		{ModeReadOnly, ModeWorkspaceWrite, ModeReadOnly},
		{ModeOff, ModeReadOnly, ModeReadOnly},
		{ModeReadOnly, ModeReadOnly, ModeReadOnly},
		{ModeOff, ModeOff, ModeOff},
	}
	for _, tc := range stricterCases {
		if got := Stricter(tc.a, tc.b); got != tc.want {
			t.Errorf("Stricter(%q, %q) = %q, want %q", tc.a, tc.b, got, tc.want)
		}
	}
}

func runSandboxedShell(t *testing.T, mode Mode, workspace, command string) (string, error) {
	t.Helper()
	cmd, err := BuildShellCommand(mode, workspace, command)
	if err != nil {
		t.Fatalf("BuildShellCommand(%q, %q, %q) error = %v", mode, workspace, command, err)
	}
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setpgid {
		t.Fatalf("BuildShellCommand(%q) did not configure Setpgid: true", mode)
	}
	out, runErr := cmd.CombinedOutput()
	return string(out), runErr
}

func assertPermissionDenied(t *testing.T, out string, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected non-zero exit error, got nil (output: %q)", out)
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() == 0 {
		t.Fatalf("expected non-zero *exec.ExitError, got %v (output: %q)", err, out)
	}
	if !strings.Contains(strings.ToLower(out), "permission denied") {
		t.Fatalf("expected permission denied output, got %q", out)
	}
}

func TestKernelSandboxWorkspaceWrite(t *testing.T) {
	if !Supported() {
		t.Fatal("Landlock must be supported on this host")
	}

	ws := t.TempDir()
	outsideDir, err := os.MkdirTemp("/var/tmp", "lyonex-ll-out-*")
	if err != nil {
		t.Fatalf("os.MkdirTemp(/var/tmp) error = %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(outsideDir) })

	if out, err := runSandboxedShell(t, ModeWorkspaceWrite, ws, "echo ok > inside.txt"); err != nil {
		t.Fatalf("workspace write failed: %v (output: %q)", err, out)
	}
	data, err := os.ReadFile(filepath.Join(ws, "inside.txt"))
	if err != nil {
		t.Fatalf("read inside.txt error = %v", err)
	}
	if strings.TrimSpace(string(data)) != "ok" {
		t.Fatalf("inside.txt = %q, want %q", string(data), "ok\n")
	}

	// Verify overwrite/truncate and rename inside workspace work on ABI >= 2/3.
	if out, err := runSandboxedShell(t, ModeWorkspaceWrite, ws, "echo next > inside.txt && mv inside.txt moved.txt"); err != nil {
		t.Fatalf("workspace truncate/rename failed: %v (output: %q)", err, out)
	}
	if _, err := os.Stat(filepath.Join(ws, "moved.txt")); err != nil {
		t.Fatalf("stat moved.txt error = %v", err)
	}

	blockedPath := filepath.Join(outsideDir, "blocked.txt")
	out, err := runSandboxedShell(t, ModeWorkspaceWrite, ws, "echo pwn > "+blockedPath)
	assertPermissionDenied(t, out, err)
	if _, statErr := os.Stat(blockedPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("blocked.txt stat error = %v, want os.ErrNotExist", statErr)
	}

	tmpDir, err := os.MkdirTemp("/tmp", "lyonex-ll-tmp-*")
	if err != nil {
		t.Fatalf("os.MkdirTemp(/tmp) error = %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })

	tmpFile := filepath.Join(tmpDir, "tmp.txt")
	if out, err := runSandboxedShell(t, ModeWorkspaceWrite, ws, "echo tmpok > "+tmpFile); err != nil {
		t.Fatalf("/tmp write failed: %v (output: %q)", err, out)
	}
	tmpData, err := os.ReadFile(tmpFile)
	if err != nil {
		t.Fatalf("read tmp.txt error = %v", err)
	}
	if strings.TrimSpace(string(tmpData)) != "tmpok" {
		t.Fatalf("tmp.txt = %q, want %q", string(tmpData), "tmpok\n")
	}

	if out, err := runSandboxedShell(t, ModeWorkspaceWrite, ws, "echo hi > /dev/null"); err != nil {
		t.Fatalf("/dev/null redirect failed: %v (output: %q)", err, out)
	}

	// Prove the workspace rule itself allows writes outside /tmp while sibling /var/tmp stays blocked.
	wsOutsideTmp, err := os.MkdirTemp("/var/tmp", "lyonex-ll-ws-*")
	if err != nil {
		t.Fatalf("os.MkdirTemp(/var/tmp) workspace error = %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(wsOutsideTmp) })

	if out, err := runSandboxedShell(t, ModeWorkspaceWrite, wsOutsideTmp, "echo wsok > ok.txt"); err != nil {
		t.Fatalf("workspace write outside /tmp failed: %v (output: %q)", err, out)
	}
	sibBlocked := filepath.Join(outsideDir, "sib_blocked.txt")
	out, err = runSandboxedShell(t, ModeWorkspaceWrite, wsOutsideTmp, "echo pwn > "+sibBlocked)
	assertPermissionDenied(t, out, err)
	if _, statErr := os.Stat(sibBlocked); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("sib_blocked.txt stat error = %v, want os.ErrNotExist", statErr)
	}
}

func TestKernelSandboxReadOnly(t *testing.T) {
	if !Supported() {
		t.Fatal("Landlock must be supported on this host")
	}

	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "inside.txt"), []byte("ok\n"), 0o644); err != nil {
		t.Fatalf("seed inside.txt error = %v", err)
	}

	roPath := filepath.Join(ws, "ro.txt")
	out, err := runSandboxedShell(t, ModeReadOnly, ws, "echo fail > ro.txt")
	assertPermissionDenied(t, out, err)
	if _, statErr := os.Stat(roPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("ro.txt stat error = %v, want os.ErrNotExist", statErr)
	}

	tmpDir, err := os.MkdirTemp("/tmp", "lyonex-ll-ro-*")
	if err != nil {
		t.Fatalf("os.MkdirTemp(/tmp) error = %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })

	tmpBlocked := filepath.Join(tmpDir, "ro_tmp.txt")
	out, err = runSandboxedShell(t, ModeReadOnly, ws, "echo fail > "+tmpBlocked)
	assertPermissionDenied(t, out, err)
	if _, statErr := os.Stat(tmpBlocked); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("ro_tmp.txt stat error = %v, want os.ErrNotExist", statErr)
	}

	out, err = runSandboxedShell(t, ModeReadOnly, ws, "ls . >/dev/null && cat inside.txt")
	if err != nil {
		t.Fatalf("read-only read failed: %v (output: %q)", err, out)
	}
	if strings.TrimSpace(out) != "ok" {
		t.Fatalf("read-only output = %q, want %q", out, "ok\n")
	}
}

func TestKernelSandboxModeOff(t *testing.T) {
	ws := t.TempDir()
	outsideDir, err := os.MkdirTemp("/var/tmp", "lyonex-ll-off-*")
	if err != nil {
		t.Fatalf("os.MkdirTemp(/var/tmp) error = %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(outsideDir) })

	allowedPath := filepath.Join(outsideDir, "allowed.txt")
	if out, err := runSandboxedShell(t, ModeOff, ws, "echo ok > "+allowedPath); err != nil {
		t.Fatalf("ModeOff write failed: %v (output: %q)", err, out)
	}
	data, err := os.ReadFile(allowedPath)
	if err != nil {
		t.Fatalf("read allowed.txt error = %v", err)
	}
	if strings.TrimSpace(string(data)) != "ok" {
		t.Fatalf("allowed.txt = %q, want %q", string(data), "ok\n")
	}
}

func TestBuildShellCommandAndValidation(t *testing.T) {
	ws := t.TempDir()

	if _, err := BuildShellCommand(Mode("invalid"), ws, "echo hi"); err == nil {
		t.Fatal("BuildShellCommand(invalid) error = nil, want non-nil")
	}

	cmdDefault, err := BuildShellCommand("", ws, "echo hi")
	if err != nil {
		t.Fatalf("BuildShellCommand(\"\") error = %v", err)
	}
	if len(cmdDefault.Args) < 5 || cmdDefault.Args[1] != InternalExecFlag || cmdDefault.Args[2] != string(ModeWorkspaceWrite) {
		t.Fatalf("unexpected default args: %v", cmdDefault.Args)
	}

	cmdOff, err := BuildShellCommand(ModeOff, ws, "echo hi")
	if err != nil {
		t.Fatalf("BuildShellCommand(ModeOff) error = %v", err)
	}
	if cmdOff.Path == "" || len(cmdOff.Args) < 3 || cmdOff.Args[0] != "/bin/sh" {
		t.Fatalf("unexpected ModeOff args: %v", cmdOff.Args)
	}

	if err := ApplyLandlock(ModeWorkspaceWrite, ""); err == nil {
		t.Fatal("ApplyLandlock(ModeWorkspaceWrite, \"\") error = nil, want non-nil")
	}
	if err := ApplyLandlock(ModeOff, ""); err != nil {
		t.Fatalf("ApplyLandlock(ModeOff, \"\") error = %v, want nil", err)
	}

	// Verify symlinked workspace in /var/tmp works while sibling /var/tmp stays blocked.
	realWS, err := os.MkdirTemp("/var/tmp", "lyonex-ll-real-*")
	if err != nil {
		t.Fatalf("os.MkdirTemp(/var/tmp) realWS error = %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(realWS) })
	linkParent := t.TempDir()
	symWS := filepath.Join(linkParent, "sym-ws")
	if err := os.Symlink(realWS, symWS); err != nil {
		t.Fatalf("os.Symlink error = %v", err)
	}
	if out, err := runSandboxedShell(t, ModeWorkspaceWrite, symWS, "echo sym > sym.txt"); err != nil {
		t.Fatalf("symlink workspace write failed: %v (output: %q)", err, out)
	}
	if _, err := os.Stat(filepath.Join(realWS, "sym.txt")); err != nil {
		t.Fatalf("stat sym.txt via realWS error = %v", err)
	}

	// Verify self-exec wrapper exits 126 with clear stderr when ApplyLandlock fails.
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable error = %v", err)
	}
	badWS := filepath.Join(ws, "does-not-exist")
	failCmd := exec.Command(exe, InternalExecFlag, string(ModeWorkspaceWrite), badWS, "echo never")
	out, err := failCmd.CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 126 {
		t.Fatalf("expected exit code 126 on invalid workspace, got err=%v output=%q", err, string(out))
	}
	if !strings.Contains(string(out), "sandbox:") {
		t.Fatalf("expected clear sandbox stderr message, got %q", string(out))
	}
}
