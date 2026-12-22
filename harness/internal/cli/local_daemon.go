package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

// LocalDaemonOptions configures pairing and launching the local ws-daemon process.
type LocalDaemonOptions struct {
	SessionID   string
	RootDir     string
	FlagBinPath string
	CfgBinPath  string
	NoDaemon    bool
	Persistent  bool // Reuse or spawn detached background ws-daemon (do not kill on CLI exit)
	LogWriter   io.Writer
}

// LocalDaemon manages a local ws-daemon process bound to a paired local workspace.
type LocalDaemon struct {
	WorkspaceID string
	RootDir     string
	BinPath     string
	Persistent  bool
	PID         int
	cmd         *exec.Cmd
	done        chan struct{}
	stopOnce    sync.Once
	mu          sync.Mutex
	exitErr     error
	errBuf      *bytes.Buffer
}

// SupervisorState is persisted atomically at
// ${XDG_STATE_HOME:-$HOME/.local/state}/lyonbruv/daemon/dirs/<sha256(absDir)[:12]>/supervisor.json.
type SupervisorState struct {
	PID            int       `json:"pid"`
	WorkspaceID    string    `json:"workspace_id"`
	SessionID      string    `json:"session_id,omitempty"`
	RootDir        string    `json:"root_dir"`
	TunnelEndpoint string    `json:"tunnel_endpoint"`
	BinPath        string    `json:"bin_path,omitempty"`
	LogPath        string    `json:"log_path,omitempty"`
	Version        string    `json:"version"`
	StartedAt      time.Time `json:"started_at"`
}

// DaemonDir returns the local daemon state root directory:
// - LYONBRUV_DAEMON_DIR -> LYON_DAEMON_DIR env override
// - Windows: %LOCALAPPDATA%\lyonbruv\daemon
// - Unix/macOS: ${XDG_STATE_HOME:-$HOME/.local/state}/lyonbruv/daemon
// NEVER uses ~/.lyon/daemon or ~/.local/state/lyon/.
func DaemonDir() string {
	if override := firstEnv("LYONBRUV_DAEMON_DIR", "LYON_DAEMON_DIR"); override != "" {
		return override
	}
	if runtime.GOOS == "windows" {
		if localApp := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localApp != "" {
			return filepath.Join(localApp, "lyonbruv", "daemon")
		}
	}
	if xdgState := strings.TrimSpace(os.Getenv("XDG_STATE_HOME")); xdgState != "" {
		return filepath.Join(xdgState, "lyonbruv", "daemon")
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join(os.TempDir(), "lyonbruv-daemon")
	}
	return filepath.Join(home, ".local", "state", "lyonbruv", "daemon")
}

func canonicalDaemonRoot(rootDir string) string {
	dir := strings.TrimSpace(rootDir)
	if dir == "" {
		dir = "."
	}
	if abs, err := filepath.Abs(dir); err == nil {
		return filepath.Clean(abs)
	}
	return filepath.Clean(dir)
}

func dirHashKey(absDir string) string {
	sum := sha256.Sum256([]byte(canonicalDaemonRoot(absDir)))
	return hex.EncodeToString(sum[:])[:12]
}

// DaemonDirFor returns the isolated state directory for a specific working directory.
func DaemonDirFor(absDir string) string {
	return filepath.Join(DaemonDir(), "dirs", dirHashKey(absDir))
}

func supervisorFilePathFor(absDir string) string {
	return filepath.Join(DaemonDirFor(absDir), "supervisor.json")
}

func daemonLogPathFor(absDir string) string {
	return filepath.Join(DaemonDirFor(absDir), "ws-daemon.log")
}

// LoadSupervisorStateFor reads the supervisor.json for the given working directory.
func LoadSupervisorStateFor(absDir string) (*SupervisorState, error) {
	raw, err := os.ReadFile(supervisorFilePathFor(absDir))
	if err != nil {
		return nil, err
	}
	var st SupervisorState
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, err
	}
	return &st, nil
}

// SaveSupervisorStateFor atomically writes supervisor.json for the given working directory.
func SaveSupervisorStateFor(absDir string, st SupervisorState) error {
	dir := DaemonDirFor(absDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	target := supervisorFilePathFor(absDir)
	tmp := target + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	_ = f.Sync()
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, target)
}

// ClearSupervisorStateFor removes supervisor.json for the given working directory.
func ClearSupervisorStateFor(absDir string) {
	_ = os.Remove(supervisorFilePathFor(absDir))
}

// LoadSupervisorState reads the supervisor.json for the current working directory.
func LoadSupervisorState() (*SupervisorState, error) {
	return LoadSupervisorStateFor(".")
}

// SaveSupervisorState atomically writes supervisor.json for st.RootDir (or cwd if empty).
func SaveSupervisorState(st SupervisorState) error {
	return SaveSupervisorStateFor(st.RootDir, st)
}

// ClearSupervisorState removes supervisor.json for the current working directory.
func ClearSupervisorState() {
	ClearSupervisorStateFor(".")
}

type supervisorEntry struct {
	FilePath string
	State    SupervisorState
}

func listSupervisorEntries() []supervisorEntry {
	pattern := filepath.Join(DaemonDir(), "dirs", "*", "supervisor.json")
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return nil
	}
	sort.Strings(matches)
	var out []supervisorEntry
	for _, p := range matches {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var st SupervisorState
		if json.Unmarshal(raw, &st) == nil {
			out = append(out, supervisorEntry{FilePath: p, State: st})
		}
	}
	return out
}

// ListAllSupervisorStates returns all per-directory supervisor states under DaemonDir().
func ListAllSupervisorStates() []SupervisorState {
	entries := listSupervisorEntries()
	out := make([]SupervisorState, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.State)
	}
	return out
}

// StopAllLocalDaemons terminates every tracked per-directory ws-daemon process and clears their state files.
func StopAllLocalDaemons() []SupervisorState {
	entries := listSupervisorEntries()
	var stopped []SupervisorState
	for _, e := range entries {
		if e.State.PID > 0 && isProcessAlive(e.State.PID) {
			terminateDaemonProcess(e.State.PID, nil)
		}
		_ = os.Remove(e.FilePath)
		stopped = append(stopped, e.State)
	}
	return stopped
}

// ResolveWSDaemonBinary locates the ws-daemon executable in priority order:
// 1) --ws-daemon flag, 2) LYONBRUV_WS_DAEMON / LYON_WS_DAEMON env, 3) config ws_daemon_bin,
// 4) sibling of current lyonbruv executable, 5) PATH lookup.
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
	if p, ok := check(firstEnv("LYONBRUV_WS_DAEMON", "LYON_WS_DAEMON")); ok {
		return p, nil
	}
	if p, ok := check(cfgPath); ok {
		return p, nil
	}
	names := daemonBinaryNames()
	if exe, err := os.Executable(); err == nil && exe != "" {
		for _, name := range names {
			if p, ok := check(filepath.Join(filepath.Dir(exe), name)); ok {
				return p, nil
			}
		}
	}
	if len(os.Args) > 0 && os.Args[0] != "" {
		for _, name := range names {
			if p, ok := check(filepath.Join(filepath.Dir(os.Args[0]), name)); ok {
				return p, nil
			}
		}
	}
	for _, name := range names {
		if p, err := exec.LookPath(name); err == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("ws-daemon binary not found (set --ws-daemon, LYONBRUV_WS_DAEMON, or place ws-daemon alongside lyonbruv)")
}

// PairAndStartLocalDaemon pairs a local workspace and starts (or reuses, when Persistent=true) ws-daemon.
func PairAndStartLocalDaemon(ctx context.Context, client *Client, opts LocalDaemonOptions) (*LocalDaemon, *PairLocalResp, error) {
	rootDir := strings.TrimSpace(opts.RootDir)
	if rootDir == "" {
		rootDir = "."
	}
	absDir, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, nil, fmt.Errorf("resolve local workspace dir: %w", err)
	}
	absDir = filepath.Clean(absDir)

	// If persistent mode is enabled, check whether an existing background ws-daemon
	// is already alive for this directory and reachable from the Control Plane.
	if opts.Persistent && !opts.NoDaemon && client != nil {
		if st, loadErr := LoadSupervisorStateFor(absDir); loadErr == nil && st != nil && st.PID > 0 && st.WorkspaceID != "" {
			if filepath.Clean(st.RootDir) == absDir && isProcessAlive(st.PID) {
				probeCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
				pingErr := client.PingWorkspace(probeCtx, st.WorkspaceID)
				cancel()
				if pingErr == nil {
					return &LocalDaemon{
							WorkspaceID: st.WorkspaceID,
							RootDir:     st.RootDir,
							BinPath:     st.BinPath,
							Persistent:  true,
							PID:         st.PID,
							done:        make(chan struct{}),
						}, &PairLocalResp{
							WorkspaceID:    st.WorkspaceID,
							TunnelEndpoint: st.TunnelEndpoint,
						}, nil
				}
			}
		}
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
	if override := firstEnv("LYONBRUV_TUNNEL_ENDPOINT", "LYON_TUNNEL_ENDPOINT"); override != "" {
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
	configureDaemonProc(cmd, opts.Persistent)

	var errBuf bytes.Buffer
	var logFile *os.File
	logPath := ""
	if opts.Persistent && opts.LogWriter == nil {
		stateDir := DaemonDirFor(absDir)
		if mkErr := os.MkdirAll(stateDir, 0o700); mkErr == nil {
			logPath = daemonLogPathFor(absDir)
			if lf, openErr := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); openErr == nil {
				logFile = lf
				cmd.Stdout = lf
				cmd.Stderr = lf
			}
		}
	}
	if logFile == nil {
		if opts.LogWriter != nil {
			cmd.Stdout = opts.LogWriter
			cmd.Stderr = opts.LogWriter
		} else {
			cmd.Stdout = io.Discard
			cmd.Stderr = &errBuf
		}
	}
	if err := cmd.Start(); err != nil {
		if logFile != nil {
			_ = logFile.Close()
		}
		return nil, pairResp, fmt.Errorf("start ws-daemon: %w", err)
	}
	if logFile != nil {
		_ = logFile.Close()
	}

	d := &LocalDaemon{
		WorkspaceID: pairResp.WorkspaceID,
		RootDir:     absDir,
		BinPath:     binPath,
		Persistent:  opts.Persistent,
		PID:         cmd.Process.Pid,
		cmd:         cmd,
		done:        make(chan struct{}),
		errBuf:      &errBuf,
	}
	if opts.Persistent {
		_ = SaveSupervisorStateFor(absDir, SupervisorState{
			PID:            cmd.Process.Pid,
			WorkspaceID:    pairResp.WorkspaceID,
			SessionID:      opts.SessionID,
			RootDir:        absDir,
			TunnelEndpoint: tunnelEndpoint,
			BinPath:        binPath,
			LogPath:        logPath,
			Version:        Version,
			StartedAt:      time.Now().UTC(),
		})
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

// Stop terminates ephemeral local daemons. Persistent background daemons stay online
// across CLI exits (use `lyonbruv daemon stop` to stop them explicitly).
func (d *LocalDaemon) Stop() {
	if d == nil || d.Persistent {
		return
	}
	d.ForceStop()
}

// ForceStop terminates the daemon process regardless of Persistent mode.
func (d *LocalDaemon) ForceStop() {
	if d == nil {
		return
	}
	d.stopOnce.Do(func() {
		pid := d.PID
		if pid <= 0 && d.cmd != nil && d.cmd.Process != nil {
			pid = d.cmd.Process.Pid
		}
		if pid <= 0 {
			return
		}
		terminateDaemonProcess(pid, d.done)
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
