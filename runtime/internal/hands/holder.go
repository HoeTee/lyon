package hands

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	HolderRingBytes   = 4 * 1024 * 1024 // 4 MiB
	defaultHolderCols = 120
	defaultHolderRows = 36
	defaultGraceDur   = 5 * time.Minute
)

// RingBuffer stores the latest Cap bytes with a monotonic absolute byte offset.
type RingBuffer struct {
	mu       sync.Mutex
	buf      []byte
	cap      uint64
	absEnd   uint64
	closed   bool
	exitCode int32
	notify   chan struct{}
}

func NewRingBuffer(capacity int) *RingBuffer {
	if capacity <= 0 {
		capacity = HolderRingBytes
	}
	return &RingBuffer{
		buf:    make([]byte, capacity),
		cap:    uint64(capacity),
		notify: make(chan struct{}),
	}
}

func (rb *RingBuffer) Write(p []byte) (startOffset, endOffset uint64) {
	if len(p) == 0 {
		rb.mu.Lock()
		end := rb.absEnd
		rb.mu.Unlock()
		return end, end
	}
	rb.mu.Lock()
	startOffset = rb.absEnd
	data := p
	if uint64(len(data)) >= rb.cap {
		// Keep only the last rb.cap bytes, advancing absEnd by the full len(p).
		tail := data[uint64(len(data))-rb.cap:]
		rb.absEnd += uint64(len(p))
		startPos := (rb.absEnd - rb.cap) % rb.cap
		first := rb.cap - startPos
		if first >= rb.cap {
			copy(rb.buf, tail)
		} else {
			copy(rb.buf[startPos:], tail[:first])
			copy(rb.buf[:startPos], tail[first:])
		}
	} else {
		pos := rb.absEnd % rb.cap
		first := rb.cap - pos
		if uint64(len(data)) <= first {
			copy(rb.buf[pos:], data)
		} else {
			copy(rb.buf[pos:], data[:first])
			copy(rb.buf, data[first:])
		}
		rb.absEnd += uint64(len(data))
	}
	endOffset = rb.absEnd
	rb.broadcastLocked()
	rb.mu.Unlock()
	return startOffset, endOffset
}

func (rb *RingBuffer) Close(exitCode int32) {
	rb.mu.Lock()
	if !rb.closed {
		rb.closed = true
		rb.exitCode = exitCode
		rb.broadcastLocked()
	}
	rb.mu.Unlock()
}

func (rb *RingBuffer) broadcastLocked() {
	close(rb.notify)
	rb.notify = make(chan struct{})
}

func (rb *RingBuffer) Status() (absEnd uint64, closed bool, exitCode int32) {
	rb.mu.Lock()
	defer rb.mu.Unlock()
	return rb.absEnd, rb.closed, rb.exitCode
}

// ReadFrom returns available bytes starting from offset (clamped to earliest retained offset),
// along with the actual start offset, end offset, EOF flag, exit code, and a wait channel
// that closes when new data or EOF arrives.
func (rb *RingBuffer) ReadFrom(offset uint64) (chunk []byte, actualStart, nextOffset uint64, closed bool, exitCode int32, waitCh <-chan struct{}) {
	rb.mu.Lock()
	defer rb.mu.Unlock()

	earliest := uint64(0)
	if rb.absEnd > rb.cap {
		earliest = rb.absEnd - rb.cap
	}
	if offset < earliest {
		offset = earliest
	}
	if offset >= rb.absEnd {
		return nil, rb.absEnd, rb.absEnd, rb.closed, rb.exitCode, rb.notify
	}

	n := rb.absEnd - offset
	out := make([]byte, n)
	pos := offset % rb.cap
	first := rb.cap - pos
	if n <= first {
		copy(out, rb.buf[pos:pos+n])
	} else {
		copy(out[:first], rb.buf[pos:])
		copy(out[first:], rb.buf[:n-first])
	}
	return out, offset, rb.absEnd, rb.closed, rb.exitCode, rb.notify
}

// --- Linux PTY Helpers ---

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

// --- Holder Socket Protocol ---

type HolderOptions struct {
	SocketPath string
	Cwd        string
	Argv       []string
	Cols       uint16
	Rows       uint16
	Env        []string
	Grace      time.Duration
}

type holderRequest struct {
	Op     string `json:"op"` // attach | write | resize | status | kill
	Offset uint64 `json:"offset,omitempty"`
	Data   string `json:"data,omitempty"` // base64 for write
	Cols   uint16 `json:"cols,omitempty"`
	Rows   uint16 `json:"rows,omitempty"`
}

type holderResponse struct {
	Type      string `json:"type"` // data | eof | ok | status | error
	AbsOffset uint64 `json:"abs_offset,omitempty"`
	Data      string `json:"data,omitempty"` // base64
	ExitCode  int32  `json:"exit_code,omitempty"`
	Exited    bool   `json:"exited,omitempty"`
	Running   bool   `json:"running,omitempty"`
	PID       int    `json:"pid,omitempty"`
	PGID      int    `json:"pgid,omitempty"`
	Error     string `json:"error,omitempty"`
}

// HolderStatus summarizes the state of a running or exited holder.
type HolderStatus struct {
	PID       int
	PGID      int
	Running   bool
	Exited    bool
	ExitCode  int32
	AbsOffset uint64
}

// RunHolder starts the target command inside a PTY (falling back to pipes if PTY unavailable),
// buffers output in a 4 MiB RingBuffer, and serves attach/write/resize/status/kill over Unix socket.
func RunHolder(ctx context.Context, opts HolderOptions) error {
	if opts.SocketPath == "" {
		return errors.New("holder socket path is required")
	}
	if len(opts.Argv) == 0 {
		return errors.New("holder argv is required")
	}
	if opts.Cols == 0 {
		opts.Cols = defaultHolderCols
	}
	if opts.Rows == 0 {
		opts.Rows = defaultHolderRows
	}
	if opts.Grace <= 0 {
		opts.Grace = defaultGraceDur
	}

	if err := os.MkdirAll(filepath.Dir(opts.SocketPath), 0o700); err != nil {
		return fmt.Errorf("mkdir socket dir: %w", err)
	}
	_ = os.Remove(opts.SocketPath)

	ln, err := net.Listen("unix", opts.SocketPath)
	if err != nil {
		return fmt.Errorf("listen unix %s: %w", opts.SocketPath, err)
	}
	_ = os.Chmod(opts.SocketPath, 0o600)
	defer func() {
		_ = ln.Close()
		_ = os.Remove(opts.SocketPath)
	}()

	cmd := exec.Command(opts.Argv[0], opts.Argv[1:]...)
	if opts.Cwd != "" {
		cmd.Dir = opts.Cwd
	}
	if len(opts.Env) > 0 {
		cmd.Env = opts.Env
	}

	var (
		ptyMaster *os.File
		stdinW    io.WriteCloser
		outputR   io.ReadCloser
	)

	master, slave, ptyErr := openPTY(opts.Cols, opts.Rows)
	if ptyErr == nil {
		ptyMaster = master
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
	} else {
		// Pipe fallback if PTY device is unavailable.
		pr, pw, err := os.Pipe()
		if err != nil {
			return fmt.Errorf("pipe fallback: %w", err)
		}
		inR, inW, err := os.Pipe()
		if err != nil {
			_ = pr.Close()
			_ = pw.Close()
			return fmt.Errorf("stdin pipe fallback: %w", err)
		}
		stdinW = inW
		outputR = pr
		cmd.Stdin = inR
		cmd.Stdout = pw
		cmd.Stderr = pw
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		defer func() {
			_ = pw.Close()
			_ = inR.Close()
		}()
	}

	if err := cmd.Start(); err != nil {
		if slave != nil {
			_ = slave.Close()
		}
		if ptyMaster != nil {
			_ = ptyMaster.Close()
		}
		return fmt.Errorf("start child: %w", err)
	}
	if slave != nil {
		_ = slave.Close()
	}

	childPID := cmd.Process.Pid
	rb := NewRingBuffer(HolderRingBytes)

	var (
		writeMu sync.Mutex
		doneCh  = make(chan struct{})
	)

	// Pump child output into the 4 MiB ring buffer.
	go func() {
		buf := make([]byte, 16*1024)
		for {
			n, rerr := outputR.Read(buf)
			if n > 0 {
				rb.Write(buf[:n])
			}
			if rerr != nil {
				break
			}
		}
		_ = outputR.Close()
		waitErr := cmd.Wait()
		var exitCode int32
		if waitErr != nil {
			var ee *exec.ExitError
			if errors.As(waitErr, &ee) {
				exitCode = int32(ee.ExitCode())
			} else {
				exitCode = 1
			}
		}
		rb.Close(exitCode)
		close(doneCh)
	}()

	holderCtx, holderCancel := context.WithCancel(ctx)
	defer holderCancel()

	// Shutdown listener after grace period once child exits, or on context cancellation.
	go func() {
		select {
		case <-holderCtx.Done():
			_ = ln.Close()
		case <-doneCh:
			timer := time.NewTimer(opts.Grace)
			defer timer.Stop()
			select {
			case <-timer.C:
				holderCancel()
				_ = ln.Close()
			case <-holderCtx.Done():
				_ = ln.Close()
			}
		}
	}()

	for {
		conn, aerr := ln.Accept()
		if aerr != nil {
			if holderCtx.Err() != nil || errors.Is(aerr, net.ErrClosed) {
				return nil
			}
			return aerr
		}
		go handleHolderConn(holderCtx, conn, rb, ptyMaster, stdinW, &writeMu, childPID)
	}
}

func handleHolderConn(
	ctx context.Context,
	conn net.Conn,
	rb *RingBuffer,
	ptyMaster *os.File,
	stdinW io.WriteCloser,
	writeMu *sync.Mutex,
	childPID int,
) {
	defer conn.Close()

	dec := json.NewDecoder(conn)
	enc := json.NewEncoder(conn)

	var req holderRequest
	if err := dec.Decode(&req); err != nil {
		return
	}

	switch req.Op {
	case "status":
		absEnd, closed, exitCode := rb.Status()
		_ = enc.Encode(holderResponse{
			Type:      "status",
			AbsOffset: absEnd,
			Running:   !closed,
			Exited:    closed,
			ExitCode:  exitCode,
			PID:       childPID,
			PGID:      childPID,
		})

	case "write":
		data, err := base64.StdEncoding.DecodeString(req.Data)
		if err != nil {
			_ = enc.Encode(holderResponse{Type: "error", Error: "invalid base64"})
			return
		}
		writeMu.Lock()
		_, werr := stdinW.Write(data)
		writeMu.Unlock()
		if werr != nil {
			_ = enc.Encode(holderResponse{Type: "error", Error: werr.Error()})
			return
		}
		_ = enc.Encode(holderResponse{Type: "ok"})

	case "resize":
		if ptyMaster != nil {
			if err := resizePTY(ptyMaster, req.Cols, req.Rows); err != nil {
				_ = enc.Encode(holderResponse{Type: "error", Error: err.Error()})
				return
			}
		}
		_ = enc.Encode(holderResponse{Type: "ok"})

	case "kill":
		_ = syscall.Kill(-childPID, syscall.SIGKILL)
		_ = enc.Encode(holderResponse{Type: "ok"})

	case "attach":
		offset := req.Offset
		for {
			chunk, actualStart, nextOffset, closed, exitCode, waitCh := rb.ReadFrom(offset)
			if len(chunk) > 0 {
				if err := enc.Encode(holderResponse{
					Type:      "data",
					AbsOffset: actualStart,
					Data:      base64.StdEncoding.EncodeToString(chunk),
				}); err != nil {
					return
				}
				offset = nextOffset
				continue
			}
			if closed {
				_ = enc.Encode(holderResponse{
					Type:      "eof",
					AbsOffset: nextOffset,
					Exited:    true,
					ExitCode:  exitCode,
				})
				return
			}
			select {
			case <-waitCh:
			case <-ctx.Done():
				return
			}
		}

	default:
		_ = enc.Encode(holderResponse{Type: "error", Error: fmt.Sprintf("unknown op %q", req.Op)})
	}
}

// --- Holder Client ---

func dialHolder(ctx context.Context, socketPath string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "unix", socketPath)
}

func holderStatus(ctx context.Context, socketPath string) (*HolderStatus, error) {
	conn, err := dialHolder(ctx, socketPath)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	} else {
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	}
	if err := json.NewEncoder(conn).Encode(holderRequest{Op: "status"}); err != nil {
		return nil, err
	}
	var resp holderResponse
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return nil, err
	}
	if resp.Type == "error" {
		return nil, errors.New(resp.Error)
	}
	return &HolderStatus{
		PID:       resp.PID,
		PGID:      resp.PGID,
		Running:   resp.Running,
		Exited:    resp.Exited,
		ExitCode:  resp.ExitCode,
		AbsOffset: resp.AbsOffset,
	}, nil
}

func holderWrite(ctx context.Context, socketPath string, data []byte) error {
	conn, err := dialHolder(ctx, socketPath)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if err := json.NewEncoder(conn).Encode(holderRequest{
		Op:   "write",
		Data: base64.StdEncoding.EncodeToString(data),
	}); err != nil {
		return err
	}
	var resp holderResponse
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return err
	}
	if resp.Type == "error" {
		return errors.New(resp.Error)
	}
	return nil
}

func holderResize(ctx context.Context, socketPath string, cols, rows uint16) error {
	conn, err := dialHolder(ctx, socketPath)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if err := json.NewEncoder(conn).Encode(holderRequest{
		Op:   "resize",
		Cols: cols,
		Rows: rows,
	}); err != nil {
		return err
	}
	var resp holderResponse
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return err
	}
	if resp.Type == "error" {
		return errors.New(resp.Error)
	}
	return nil
}

func holderKill(ctx context.Context, socketPath string) error {
	conn, err := dialHolder(ctx, socketPath)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if err := json.NewEncoder(conn).Encode(holderRequest{Op: "kill"}); err != nil {
		return err
	}
	var resp holderResponse
	_ = json.NewDecoder(conn).Decode(&resp)
	return nil
}

// holderAttach streams ring-buffered and live bytes from offset until EOF or ctx cancellation.
func holderAttach(
	ctx context.Context,
	socketPath string,
	offset uint64,
	onChunk func(absOffset uint64, data []byte),
) (endOffset uint64, exited bool, exitCode int32, err error) {
	conn, err := dialHolder(ctx, socketPath)
	if err != nil {
		return offset, false, 0, err
	}
	defer conn.Close()

	// Unblock reader promptly when ctx cancels (tunnel disconnect or bounded attach timeout).
	stopClose := context.AfterFunc(ctx, func() {
		_ = conn.Close()
	})
	defer stopClose()

	if err := json.NewEncoder(conn).Encode(holderRequest{Op: "attach", Offset: offset}); err != nil {
		return offset, false, 0, err
	}

	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	endOffset = offset

	for scanner.Scan() {
		var resp holderResponse
		if uerr := json.Unmarshal(scanner.Bytes(), &resp); uerr != nil {
			return endOffset, false, 0, uerr
		}
		switch resp.Type {
		case "data":
			raw, derr := base64.StdEncoding.DecodeString(resp.Data)
			if derr != nil {
				return endOffset, false, 0, derr
			}
			endOffset = resp.AbsOffset + uint64(len(raw))
			if onChunk != nil && len(raw) > 0 {
				onChunk(resp.AbsOffset, raw)
			}
		case "eof":
			if resp.AbsOffset > endOffset {
				endOffset = resp.AbsOffset
			}
			return endOffset, true, resp.ExitCode, nil
		case "error":
			return endOffset, false, 0, errors.New(resp.Error)
		}
	}
	if ctx.Err() != nil {
		return endOffset, false, 0, ctx.Err()
	}
	if serr := scanner.Err(); serr != nil {
		return endOffset, false, 0, serr
	}
	return endOffset, false, 0, nil
}
