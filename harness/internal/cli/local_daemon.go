package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

// LocalDaemonOptions configures pairing and launching the local ws-daemon child process.
type LocalDaemonOptions struct {
	SessionID   string
	RootDir     string
	FlagBinPath string
	CfgBinPath  string
	NoDaemon    bool
	LogWriter   io.Writer
}

// LocalDaemon manages a spawned local ws-daemon process bound to a paired local workspace.
type LocalDaemon struct {
	WorkspaceID string
	RootDir     string
	BinPath     string
	cmd         *exec.Cmd
	done        chan struct{}
	stopOnce    sync.Once
	mu          sync.Mutex
	exitErr     error
	errBuf      *bytes.Buffer
}

// ResolveWSDaemonBinary locates the ws-daemon executable in priority order:
// 1) --ws-daemon flag, 2) LYON_WS_DAEMON env, 3) config ws_daemon_bin,
// 4) sibling of current lyonex executable, 5) PATH lookup.
func ResolveWSDaemonBinary(flagPath, cfgPath string) (string, error) {
	check := func(p string) (string, bool) {
		p = strings.TrimSpace(p)
		if p == "" {
			return "", false
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			return "", false
		}
		info, err := os.Stat(abs)
		if err != nil || info.IsDir() {
			return "", false
		}
		return abs, true
	}

	if p, ok := check(flagPath); ok {
		return p, nil
	}
	if p, ok := check(os.Getenv("LYON_WS_DAEMON")); ok {
		return p, nil
	}
	if p, ok := check(cfgPath); ok {
		return p, nil
	}
	if exe, err := os.Executable(); err == nil && exe != "" {
		sibling := filepath.Join(filepath.Dir(exe), "ws-daemon")
		if p, ok := check(sibling); ok {
			return p, nil
		}
	}
	if len(os.Args) > 0 && os.Args[0] != "" {
		sibling := filepath.Join(filepath.Dir(os.Args[0]), "ws-daemon")
		if p, ok := check(sibling); ok {
			return p, nil
		}
	}
	if p, err := exec.LookPath("ws-daemon"); err == nil {
		return p, nil
	}
	return "", fmt.Errorf("ws-daemon binary not found (set --ws-daemon, LYON_WS_DAEMON, or place ws-daemon alongside lyonex)")
}

// PairAndStartLocalDaemon calls POST /v1/workspaces/local/pair and, unless opts.NoDaemon is set,
// spawns `ws-daemon --mode=local --root <absDir> --tunnel <endpoint> --workspace-id <wid> --pair-token <tok>`.
func PairAndStartLocalDaemon(ctx context.Context, client *Client, opts LocalDaemonOptions) (*LocalDaemon, *PairLocalResp, error) {
	rootDir := strings.TrimSpace(opts.RootDir)
	if rootDir == "" {
		rootDir = "."
	}
	absDir, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, nil, fmt.Errorf("resolve local workspace dir: %w", err)
	}
	pairResp, err := client.PairLocalWorkspace(ctx, PairLocalReq{
		SessionID: opts.SessionID,
		RootHint:  absDir,
		OSArch:    runtime.GOOS + "/" + runtime.GOARCH,
	})
	if err != nil {
		return nil, nil, err
	}
	if opts.NoDaemon {
		return nil, pairResp, nil
	}

	binPath, err := ResolveWSDaemonBinary(opts.FlagBinPath, opts.CfgBinPath)
	if err != nil {
		return nil, pairResp, err
	}

	tunnelEndpoint := pairResp.TunnelEndpoint
	if override := strings.TrimSpace(os.Getenv("LYON_TUNNEL_ENDPOINT")); override != "" {
		tunnelEndpoint = override
	}
	args := []string{
		"--mode=local",
		"--root", absDir,
		"--tunnel", tunnelEndpoint,
		"--workspace-id", pairResp.WorkspaceID,
		"--pair-token", pairResp.PairToken,
	}
	cmd := exec.Command(binPath, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var errBuf bytes.Buffer
	if opts.LogWriter != nil {
		cmd.Stdout = opts.LogWriter
		cmd.Stderr = opts.LogWriter
	} else {
		cmd.Stdout = io.Discard
		cmd.Stderr = &errBuf
	}
	if err := cmd.Start(); err != nil {
		return nil, pairResp, fmt.Errorf("start ws-daemon: %w", err)
	}

	d := &LocalDaemon{
		WorkspaceID: pairResp.WorkspaceID,
		RootDir:     absDir,
		BinPath:     binPath,
		cmd:         cmd,
		done:        make(chan struct{}),
		errBuf:      &errBuf,
	}
	go func() {
		werr := cmd.Wait()
		d.mu.Lock()
		d.exitErr = werr
		d.mu.Unlock()
		close(d.done)
	}()
	return d, pairResp, nil
}

// WaitReady waits until the paired ws-daemon completes its reverse-tunnel registration
// (confirmed via PingWorkspace) or fails fast if the daemon exits prematurely.
func (d *LocalDaemon) WaitReady(ctx context.Context, client *Client, timeout time.Duration) error {
	if d == nil {
		return nil
	}
	if client == nil || d.WorkspaceID == "" {
		return d.WaitStartup(ctx, 350*time.Millisecond)
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	checkExited := func() error {
		d.mu.Lock()
		werr := d.exitErr
		stderr := ""
		if d.errBuf != nil {
			stderr = strings.TrimSpace(d.errBuf.String())
		}
		d.mu.Unlock()
		if stderr != "" {
			return fmt.Errorf("ws-daemon exited immediately (%v): %s", werr, stderr)
		}
		return fmt.Errorf("ws-daemon exited immediately: %v", werr)
	}

	for {
		probeCtx, cancel := context.WithTimeout(ctx, 1*time.Second)
		err := client.PingWorkspace(probeCtx, d.WorkspaceID)
		cancel()
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-d.done:
			return checkExited()
		case <-deadline.C:
			return fmt.Errorf("timed out waiting for local ws-daemon (%s) to come online: %w", d.WorkspaceID, err)
		case <-ticker.C:
		}
	}
}

// WaitStartup waits briefly for ws-daemon to establish its reverse tunnel and fails fast
// with captured stderr if the daemon exits prematurely on startup.
func (d *LocalDaemon) WaitStartup(ctx context.Context, grace time.Duration) error {
	if d == nil {
		return nil
	}
	if grace <= 0 {
		grace = 350 * time.Millisecond
	}
	timer := time.NewTimer(grace)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-d.done:
		d.mu.Lock()
		werr := d.exitErr
		stderr := ""
		if d.errBuf != nil {
			stderr = strings.TrimSpace(d.errBuf.String())
		}
		d.mu.Unlock()
		if stderr != "" {
			return fmt.Errorf("ws-daemon exited immediately (%v): %s", werr, stderr)
		}
		return fmt.Errorf("ws-daemon exited immediately: %v", werr)
	case <-timer.C:
		return nil
	}
}

// Stop gracefully terminates the local ws-daemon process group (SIGTERM then SIGKILL after 2s).
func (d *LocalDaemon) Stop() {
	if d == nil {
		return
	}
	d.stopOnce.Do(func() {
		if d.cmd == nil || d.cmd.Process == nil {
			return
		}
		pid := d.cmd.Process.Pid
		// Terminate the whole process group cleanly.
		_ = syscall.Kill(-pid, syscall.SIGTERM)
		select {
		case <-d.done:
			return
		case <-time.After(2 * time.Second):
		}
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		select {
		case <-d.done:
		case <-time.After(500 * time.Millisecond):
		}
	})
}

// Done returns a channel closed when the ws-daemon process exits.
func (d *LocalDaemon) Done() <-chan struct{} {
	if d == nil {
		ch := make(chan struct{})
		close(ch)
		return ch
	}
	return d.done
}
