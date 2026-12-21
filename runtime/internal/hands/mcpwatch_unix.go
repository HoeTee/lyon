//go:build unix

package hands

import (
	"os/exec"
	"syscall"
)

func setMCPCmdSysProcAttr(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// killCmdProcess terminates the entire process group (-pgid) on Unix so child
// processes (such as headless browsers, Node, or Python workers) are never orphaned.
func killCmdProcess(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	if pid > 0 {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}
	_ = cmd.Process.Kill()
}
