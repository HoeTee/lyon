//go:build !windows

package hands

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

func chooseHolderEndpoint(stateDir, termID string) string {
	if stateDir != "" {
		candidate := filepath.Join(stateDir, "pty", termID+".sock")
		// Linux sun_path limit is 108 bytes.
		if len(candidate) < 95 {
			return candidate
		}
	}
	return filepath.Join(os.TempDir(), "lyon-"+termID+".sock")
}

func listenHolder(socketPath string) (net.Listener, func(), error) {
	if err := os.MkdirAll(filepath.Dir(socketPath), 0o700); err != nil {
		return nil, nil, fmt.Errorf("mkdir socket dir: %w", err)
	}
	_ = os.Remove(socketPath)

	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		return nil, nil, fmt.Errorf("listen unix %s: %w", socketPath, err)
	}
	_ = os.Chmod(socketPath, 0o600)
	cleanup := func() {
		_ = ln.Close()
		_ = os.Remove(socketPath)
	}
	return ln, cleanup, nil
}

func dialHolder(ctx context.Context, socketPath string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "unix", socketPath)
}

func openPTY(cols, rows uint16) (master *os.File, slave *os.File, err error) {
	master, err = os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	// Unlock slave PTY.
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		_ = master.Close()
		return nil, nil, fmt.Errorf("unlock ptmx: %w", err)
	}
	ptyNum, err := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		_ = master.Close()
		return nil, nil, fmt.Errorf("get ptn: %w", err)
	}
	slaveName := fmt.Sprintf("/dev/pts/%d", ptyNum)
	slave, err = os.OpenFile(slaveName, os.O_RDWR|syscall.O_NOCTTY|syscall.O_CLOEXEC, 0)
	if err != nil {
		_ = master.Close()
		return nil, nil, fmt.Errorf("open %s: %w", slaveName, err)
	}
	if cols > 0 && rows > 0 {
		_ = resizePTY(master, cols, rows)
	}
	return master, slave, nil
}

func resizePTY(master *os.File, cols, rows uint16) error {
	if master == nil {
		return nil
	}
	if cols == 0 {
		cols = defaultHolderCols
	}
	if rows == 0 {
		rows = defaultHolderRows
	}
	return unix.IoctlSetWinsize(int(master.Fd()), unix.TIOCSWINSZ, &unix.Winsize{
		Row: rows,
		Col: cols,
	})
}

type holderChild struct {
	PID       int
	PGID      int
	stdinW    io.WriteCloser
	outputR   io.ReadCloser
	ptyMaster *os.File
	cmd       *exec.Cmd
	cleanup   func()
}

func startHolderChild(opts HolderOptions) (*holderChild, error) {
	cmd := exec.Command(opts.Argv[0], opts.Argv[1:]...)
	if opts.Cwd != "" {
		cmd.Dir = opts.Cwd
	}
	if len(opts.Env) > 0 {
		cmd.Env = opts.Env
	}

	var (
		ptyMaster *os.File
		slave     *os.File
		stdinW    io.WriteCloser
		outputR   io.ReadCloser
		cleanup   func()
	)

	master, sl, ptyErr := openPTY(opts.Cols, opts.Rows)
	if ptyErr == nil {
		ptyMaster = master
		slave = sl
		stdinW = master
		outputR = master
		cmd.Stdin = slave
		cmd.Stdout = slave
		cmd.Stderr = slave
		cmd.SysProcAttr = &syscall.SysProcAttr{
			Setsid:  true,
			Setctty: true,
			Ctty:    0,
		}
		cleanup = func() {}
	} else {
		// Pipe fallback if PTY device is unavailable.
		pr, pw, err := os.Pipe()
		if err != nil {
			return nil, fmt.Errorf("pipe fallback: %w", err)
		}
		inR, inW, err := os.Pipe()
		if err != nil {
			_ = pr.Close()
			_ = pw.Close()
			return nil, fmt.Errorf("stdin pipe fallback: %w", err)
		}
		stdinW = inW
		outputR = pr
		cmd.Stdin = inR
		cmd.Stdout = pw
		cmd.Stderr = pw
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		cleanup = func() {
			_ = pw.Close()
			_ = inR.Close()
		}
	}

	if err := cmd.Start(); err != nil {
		if slave != nil {
			_ = slave.Close()
		}
		if ptyMaster != nil {
			_ = ptyMaster.Close()
		}
		if cleanup != nil {
			cleanup()
		}
		return nil, fmt.Errorf("start child: %w", err)
	}
	if slave != nil {
		_ = slave.Close()
	}

	pid := cmd.Process.Pid
	return &holderChild{
		PID:       pid,
		PGID:      pid,
		stdinW:    stdinW,
		outputR:   outputR,
		ptyMaster: ptyMaster,
		cmd:       cmd,
		cleanup:   cleanup,
	}, nil
}

func (c *holderChild) Resize(cols, rows uint16) error {
	if c.ptyMaster == nil {
		return nil
	}
	return resizePTY(c.ptyMaster, cols, rows)
}

func (c *holderChild) Kill() error {
	return syscall.Kill(-c.PID, syscall.SIGKILL)
}

func (c *holderChild) Wait() error {
	err := c.cmd.Wait()
	if c.cleanup != nil {
		c.cleanup()
	}
	return err
}
