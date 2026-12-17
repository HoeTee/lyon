package sandbox

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
)

// InternalExecFlag is passed as argv[1] when self-execing to apply Landlock before /bin/sh.
const InternalExecFlag = "__sandbox-exec"

// BuildShellCommand constructs an exec.Cmd configured to run command under mode inside workspace.
// A non-off mode the kernel cannot enforce fails here, before anything is spawned; it never
// silently degrades to ModeOff.
func BuildShellCommand(mode Mode, workspace, command string) (*exec.Cmd, error) {
	mode, err := ParseMode(string(mode))
	if err != nil {
		return nil, err
	}
	if err := EnsureSupported(mode); err != nil {
		return nil, err
	}
	var cmd *exec.Cmd
	if mode == ModeOff {
		cmd = exec.Command("/bin/sh", "-c", command)
	} else {
		exe, err := os.Executable()
		if err != nil {
			return nil, err
		}
		absWorkspace, err := filepath.Abs(workspace)
		if err != nil {
			return nil, err
		}
		cmd = exec.Command(exe, InternalExecFlag, string(mode), absWorkspace, command)
	}
	cmd.Dir = workspace
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return cmd, nil
}

func init() {
	if len(os.Args) < 5 || os.Args[1] != InternalExecFlag {
		return
	}
	// Landlock restricts the calling thread. Stay on it through exec.
	runtime.LockOSThread()
	mode, err := ParseMode(os.Args[2])
	if err == nil {
		err = ApplyLandlock(mode, os.Args[3])
	}
	if err == nil {
		err = syscall.Exec("/bin/sh", []string{"/bin/sh", "-c", os.Args[4]}, os.Environ())
	}
	fmt.Fprintln(os.Stderr, "sandbox: cannot start shell:", err)
	os.Exit(126)
}
