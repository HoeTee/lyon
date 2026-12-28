//go:build !windows

package hands

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

type procTreeHandle struct {
	pgid int
}

func configureExecProc(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid: true,
	}
}

func configureDetachedHolderProc(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setsid: true,
	}
}

func attachProcessTree(cmd *exec.Cmd) (*procTreeHandle, error) {
	if cmd == nil || cmd.Process == nil {
		return &procTreeHandle{}, nil
	}
	return &procTreeHandle{pgid: cmd.Process.Pid}, nil
}

func (h *procTreeHandle) Kill() error {
	if h == nil || h.pgid <= 0 {
		return nil
	}
	return syscall.Kill(-h.pgid, syscall.SIGKILL)
}

func (h *procTreeHandle) Close() {}

func killProcessGroup(pid int) error {
	if pid <= 0 {
		return nil
	}
	return syscall.Kill(-pid, syscall.SIGKILL)
}

func resolveExecArgv(argv []string) []string {
	return argv
}

// applySandboxWrapper optionally wraps argv in bwrap (Linux) or sandbox-exec (macOS)
// when explicitly configured via DaemonConfig.SandboxCmd or LYON_SANDBOX_WRAPPER.
func applySandboxWrapper(sandboxCmd, cwdAbs string, argv []string, private ...string) ([]string, error) {
	mode := strings.TrimSpace(sandboxCmd)
	if mode == "" || len(argv) == 0 {
		return argv, nil
	}
	switch strings.ToLower(mode) {
	case "bwrap":
		bwrapBin, err := exec.LookPath("bwrap")
		if err != nil {
			return nil, newHandsError(CodeInternal, "sandbox wrapper bwrap not found in PATH", err)
		}
		wrapped := []string{
			bwrapBin,
			"--ro-bind", "/", "/",
			"--bind", cwdAbs, cwdAbs,
			"--dev", "/dev",
			"--proc", "/proc",
			"--unshare-net", "--unshare-pid", "--tmpfs", "/tmp",
			"--die-with-parent",
		}
		for _, dir := range private {
			if dir != "" {
				wrapped = append(wrapped, "--tmpfs", dir)
			}
		}
		wrapped = append(wrapped, "--")
		return append(wrapped, argv...), nil

	case "sandbox-exec":
		sbBin, err := exec.LookPath("sandbox-exec")
		if err != nil {
			return nil, newHandsError(CodeInternal, "sandbox wrapper sandbox-exec not found in PATH", err)
		}
		profile := fmt.Sprintf(`(version 1)(allow default)(deny network*)(allow file-write* (subpath %q))`, cwdAbs)
		wrapped := []string{sbBin, "-p", profile}
		return append(wrapped, argv...), nil

	default:
		bin, err := exec.LookPath(mode)
		if err != nil {
			return nil, newHandsError(CodeInternal, fmt.Sprintf("sandbox wrapper %q not found in PATH", mode), err)
		}
		wrapped := []string{bin}
		return append(wrapped, argv...), nil
	}
}

func renameInRoot(_ *os.Root, srcDirFile *os.File, oldName string, _ *os.Root, dstDirFile *os.File, newName string) error {
	return unix.Renameat(int(srcDirFile.Fd()), oldName, int(dstDirFile.Fd()), newName)
}
