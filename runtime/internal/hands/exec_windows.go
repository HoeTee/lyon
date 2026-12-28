//go:build windows

package hands

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

type procTreeHandle struct {
	mu      sync.Mutex
	pid     int
	job     windows.Handle
	procHdl windows.Handle
	closed  bool
}

func configureExecProc(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP,
	}
}

func configureDetachedHolderProc(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.DETACHED_PROCESS,
	}
}

// attachProcessTree creates a Windows Job Object with JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
// and assigns the started child process to it so Kill() terminates the entire process tree.
func attachProcessTree(cmd *exec.Cmd) (*procTreeHandle, error) {
	if cmd == nil || cmd.Process == nil {
		return &procTreeHandle{}, nil
	}
	pid := cmd.Process.Pid
	h := &procTreeHandle{pid: pid}

	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return h, nil
	}

	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	_, err = windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	)
	if err != nil {
		_ = windows.CloseHandle(job)
		return h, nil
	}

	procHdl, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		_ = windows.CloseHandle(job)
		return h, nil
	}
	if err := windows.AssignProcessToJobObject(job, procHdl); err != nil {
		_ = windows.CloseHandle(procHdl)
		_ = windows.CloseHandle(job)
		return h, nil
	}

	h.job = job
	h.procHdl = procHdl
	return h, nil
}

func (h *procTreeHandle) Kill() error {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.job != 0 && !h.closed {
		return windows.TerminateJobObject(h.job, 1)
	}
	if h.procHdl != 0 && !h.closed {
		return windows.TerminateProcess(h.procHdl, 1)
	}
	return killProcessGroup(h.pid)
}

func (h *procTreeHandle) Close() {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	h.closed = true
	if h.job != 0 {
		_ = windows.CloseHandle(h.job)
		h.job = 0
	}
	if h.procHdl != 0 {
		_ = windows.CloseHandle(h.procHdl)
		h.procHdl = 0
	}
}

func killProcessGroup(pid int) error {
	if pid <= 0 {
		return nil
	}
	_ = windows.GenerateConsoleCtrlEvent(windows.CTRL_BREAK_EVENT, uint32(pid))
	hdl, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return err
	}
	defer windows.CloseHandle(hdl)
	return windows.TerminateProcess(hdl, 1)
}

// resolveExecArgv adapts Unix sh -c / bash -c invocations on Windows to pwsh -> powershell.exe -> cmd.exe
// when a POSIX shell is not installed on PATH.
func resolveExecArgv(argv []string) []string {
	if len(argv) == 0 {
		return argv
	}
	if script, isPosixShell := extractShellScript(argv); isPosixShell {
		if _, err := exec.LookPath(argv[0]); err != nil {
			exe, prefix := ResolveWindowsShell(exec.LookPath)
			out := make([]string, 0, len(prefix)+2)
			out = append(out, exe)
			out = append(out, prefix...)
			out = append(out, script)
			return out
		}
	}
	return argv
}

func applySandboxWrapper(sandboxCmd, _ string, argv []string, private ...string) ([]string, error) {
	mode := strings.TrimSpace(sandboxCmd)
	if mode == "" || len(argv) == 0 {
		return argv, nil
	}
	bin, err := exec.LookPath(mode)
	if err != nil {
		return nil, newHandsError(CodeInternal, fmt.Sprintf("sandbox wrapper %q not found in PATH", mode), err)
	}
	wrapped := []string{bin}
	return append(wrapped, argv...), nil
}

func renameInRoot(srcRoot *os.Root, _ *os.File, oldName string, dstRoot *os.Root, _ *os.File, newName string) error {
	return os.Rename(filepath.Join(srcRoot.Name(), oldName), filepath.Join(dstRoot.Name(), newName))
}
