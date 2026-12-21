//go:build windows

package hands

import "os/exec"

func setMCPCmdSysProcAttr(cmd *exec.Cmd) {}

// killCmdProcess terminates a child process on Windows.
func killCmdProcess(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
}
