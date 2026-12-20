//go:build windows

package hands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/windows"
)

const winPipePrefix = `\\.\pipe\lyon-pty-`

func chooseHolderEndpoint(_ string, termID string) string {
	return winPipePrefix + termID
}

func normalizePipeName(p string) string {
	if strings.HasPrefix(p, `\\.\pipe\`) {
		return p
	}
	// Sanitize path separators if a caller passed a non-pipe name.
	clean := strings.NewReplacer(`\`, "-", `/`, "-", ":", "-").Replace(p)
	return winPipePrefix + clean
}

type pipeAddr string

func (a pipeAddr) Network() string { return "pipe" }
func (a pipeAddr) String() string  { return string(a) }

type winPipeConn struct {
	h      windows.Handle
	addr   pipeAddr
	closed atomic.Bool
	mu     sync.Mutex
}

func (c *winPipeConn) Read(b []byte) (int, error) {
	if c.closed.Load() {
		return 0, net.ErrClosed
	}
	var n uint32
	err := windows.ReadFile(c.h, b, &n, nil)
	if err != nil {
		if errors.Is(err, windows.ERROR_BROKEN_PIPE) || errors.Is(err, windows.ERROR_PIPE_NOT_CONNECTED) {
			return int(n), io.EOF
		}
		if c.closed.Load() {
			return int(n), net.ErrClosed
		}
		return int(n), err
	}
	return int(n), nil
}

func (c *winPipeConn) Write(b []byte) (int, error) {
	if c.closed.Load() {
		return 0, net.ErrClosed
	}
	var n uint32
	err := windows.WriteFile(c.h, b, &n, nil)
	if err != nil {
		if c.closed.Load() {
			return int(n), net.ErrClosed
		}
		return int(n), err
	}
	return int(n), nil
}

func (c *winPipeConn) Close() error {
	if !c.closed.CompareAndSwap(false, true) {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	_ = windows.CancelIoEx(c.h, nil)
	return windows.CloseHandle(c.h)
}

func (c *winPipeConn) LocalAddr() net.Addr                { return c.addr }
func (c *winPipeConn) RemoteAddr() net.Addr               { return c.addr }
func (c *winPipeConn) SetDeadline(_ time.Time) error      { return nil }
func (c *winPipeConn) SetReadDeadline(_ time.Time) error  { return nil }
func (c *winPipeConn) SetWriteDeadline(_ time.Time) error { return nil }

type winPipeListener struct {
	name   string
	closed atomic.Bool
}

func listenHolder(socketPath string) (net.Listener, func(), error) {
	pipeName := normalizePipeName(socketPath)
	ln := &winPipeListener{name: pipeName}
	cleanup := func() {
		_ = ln.Close()
	}
	return ln, cleanup, nil
}

func (l *winPipeListener) Accept() (net.Conn, error) {
	if l.closed.Load() {
		return nil, net.ErrClosed
	}
	ptr, err := windows.UTF16PtrFromString(l.name)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateNamedPipe(
		ptr,
		windows.PIPE_ACCESS_DUPLEX,
		windows.PIPE_TYPE_BYTE|windows.PIPE_READMODE_BYTE|windows.PIPE_WAIT,
		windows.PIPE_UNLIMITED_INSTANCES,
		64*1024,
		64*1024,
		0,
		nil,
	)
	if err != nil {
		return nil, fmt.Errorf("CreateNamedPipe %s: %w", l.name, err)
	}
	err = windows.ConnectNamedPipe(h, nil)
	if err != nil && !errors.Is(err, windows.ERROR_PIPE_CONNECTED) {
		_ = windows.CloseHandle(h)
		if l.closed.Load() {
			return nil, net.ErrClosed
		}
		return nil, err
	}
	if l.closed.Load() {
		_ = windows.DisconnectNamedPipe(h)
		_ = windows.CloseHandle(h)
		return nil, net.ErrClosed
	}
	return &winPipeConn{h: h, addr: pipeAddr(l.name)}, nil
}

func (l *winPipeListener) Close() error {
	if !l.closed.CompareAndSwap(false, true) {
		return nil
	}
	// Wake up any goroutine blocked in ConnectNamedPipe by briefly connecting.
	if ptr, err := windows.UTF16PtrFromString(l.name); err == nil {
		if h, cerr := windows.CreateFile(
			ptr,
			windows.GENERIC_READ|windows.GENERIC_WRITE,
			0,
			nil,
			windows.OPEN_EXISTING,
			windows.FILE_ATTRIBUTE_NORMAL,
			0,
		); cerr == nil && h != windows.InvalidHandle {
			_ = windows.CloseHandle(h)
		}
	}
	return nil
}

func (l *winPipeListener) Addr() net.Addr { return pipeAddr(l.name) }

func dialHolder(ctx context.Context, socketPath string) (net.Conn, error) {
	pipeName := normalizePipeName(socketPath)
	ptr, err := windows.UTF16PtrFromString(pipeName)
	if err != nil {
		return nil, err
	}
	for {
		h, cerr := windows.CreateFile(
			ptr,
			windows.GENERIC_READ|windows.GENERIC_WRITE,
			0,
			nil,
			windows.OPEN_EXISTING,
			windows.FILE_ATTRIBUTE_NORMAL,
			0,
		)
		if cerr == nil && h != windows.InvalidHandle {
			return &winPipeConn{h: h, addr: pipeAddr(pipeName)}, nil
		}
		if !errors.Is(cerr, windows.ERROR_PIPE_BUSY) && !errors.Is(cerr, windows.ERROR_FILE_NOT_FOUND) {
			return nil, cerr
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(15 * time.Millisecond):
		}
	}
}

type holderChild struct {
	PID     int
	PGID    int
	stdinW  io.WriteCloser
	outputR io.ReadCloser
	cmd     *exec.Cmd
	tree    *procTreeHandle
	cleanup func()
}

func startHolderChild(opts HolderOptions) (*holderChild, error) {
	argv := resolveExecArgv(opts.Argv)
	cmd := exec.Command(argv[0], argv[1:]...)
	if opts.Cwd != "" {
		cmd.Dir = opts.Cwd
	}
	if len(opts.Env) > 0 {
		cmd.Env = opts.Env
	}
	configureExecProc(cmd)

	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("output pipe: %w", err)
	}
	inR, inW, err := os.Pipe()
	if err != nil {
		_ = pr.Close()
		_ = pw.Close()
		return nil, fmt.Errorf("stdin pipe: %w", err)
	}
	cmd.Stdin = inR
	cmd.Stdout = pw
	cmd.Stderr = pw

	if err := cmd.Start(); err != nil {
		_ = pr.Close()
		_ = pw.Close()
		_ = inR.Close()
		_ = inW.Close()
		return nil, fmt.Errorf("start child: %w", err)
	}
	// Close parent-side duplicates that belong to the child.
	_ = pw.Close()
	_ = inR.Close()

	tree, _ := attachProcessTree(cmd)
	pid := cmd.Process.Pid
	return &holderChild{
		PID:     pid,
		PGID:    pid,
		stdinW:  inW,
		outputR: pr,
		cmd:     cmd,
		tree:    tree,
		cleanup: func() {
			if tree != nil {
				tree.Close()
			}
			_ = inW.Close()
		},
	}, nil
}

func (c *holderChild) Resize(_, _ uint16) error {
	return nil
}

func (c *holderChild) Kill() error {
	if c.tree != nil {
		return c.tree.Kill()
	}
	return killProcessGroup(c.PID)
}

func (c *holderChild) Wait() error {
	err := c.cmd.Wait()
	if c.cleanup != nil {
		c.cleanup()
	}
	return err
}
