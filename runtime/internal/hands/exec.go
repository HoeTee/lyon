package hands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/pkg/redact"
)

const (
	MaxCommandOutputBytes = 256 << 10
	MaxInlineOutputBytes  = 64 * 1024 // 64 KiB
	previewHeadBytes      = 16 * 1024
	previewTailBytes      = 16 * 1024
)

type activeProcess struct {
	ThreadID   string
	StepID     string
	PGID       int
	Tree       *procTreeHandle
	HolderKey  string
	HolderSock string
	Cancel     context.CancelFunc
}

type holderMeta struct {
	Key        string `json:"key,omitempty"`
	TerminalID string `json:"terminal_id"`
	SocketPath string `json:"socket_path"`
	HolderPID  int    `json:"holder_pid"`
	ThreadID   string `json:"thread_id,omitempty"`
	StepID     string `json:"step_id,omitempty"`
}

// ProcessRegistry tracks running commands by (thread_id, step_id) for precise PGID cancellation
// and tracks keptPty holders by terminal_id.
type ProcessRegistry struct {
	mu       sync.Mutex
	procs    map[string]*activeProcess // key: threadID + "\x00" + stepID
	holders  map[string]*holderMeta    // key: terminal_id
	stateDir string
}

func NewProcessRegistry(stateDir string) *ProcessRegistry {
	return &ProcessRegistry{
		procs:    make(map[string]*activeProcess),
		holders:  make(map[string]*holderMeta),
		stateDir: stateDir,
	}
}

func procKey(threadID, stepID string) string {
	return threadID + "\x00" + stepID
}

func (r *ProcessRegistry) RegisterProc(p *activeProcess) {
	r.mu.Lock()
	r.procs[procKey(p.ThreadID, p.StepID)] = p
	r.mu.Unlock()
}

func (r *ProcessRegistry) UnregisterProc(threadID, stepID string) {
	r.mu.Lock()
	delete(r.procs, procKey(threadID, stepID))
	r.mu.Unlock()
}

func (r *ProcessRegistry) RegisterHolder(meta *holderMeta) {
	r.mu.Lock()
	r.holders[meta.TerminalID] = meta
	r.mu.Unlock()

	if r.stateDir != "" {
		dir := filepath.Join(r.stateDir, "pty")
		if err := os.MkdirAll(dir, 0o700); err == nil {
			if data, err := json.Marshal(meta); err == nil {
				_ = os.WriteFile(filepath.Join(dir, meta.TerminalID+".json"), data, 0o600)
			}
		}
	}
}

func (r *ProcessRegistry) LookupHolder(terminalID string) (*holderMeta, bool) {
	r.mu.Lock()
	m, ok := r.holders[terminalID]
	r.mu.Unlock()
	if ok {
		return m, true
	}
	if r.stateDir != "" && filepath.Base(terminalID) == terminalID && strings.HasPrefix(terminalID, "pty-") {
		p := filepath.Join(r.stateDir, "pty", terminalID+".json")
		if data, err := os.ReadFile(p); err == nil {
			var diskMeta holderMeta
			if json.Unmarshal(data, &diskMeta) == nil && diskMeta.SocketPath != "" {
				r.mu.Lock()
				r.holders[terminalID] = &diskMeta
				r.mu.Unlock()
				return &diskMeta, true
			}
		}
	}
	return nil, false
}

// CancelPrecise kills ONLY matching (targetThreadID, targetStepID) process groups
// (or all steps belonging to targetThreadID when targetStepID == ""), never harming sibling threads.
func (r *ProcessRegistry) CancelPrecise(targetThreadID, targetStepID string) int {
	r.mu.Lock()
	var targets []*activeProcess
	for _, p := range r.procs {
		if targetThreadID != "" && p.ThreadID != targetThreadID {
			continue
		}
		if targetStepID != "" && p.StepID != targetStepID {
			continue
		}
		if targetThreadID == "" && targetStepID == "" {
			continue
		}
		targets = append(targets, p)
	}
	r.mu.Unlock()

	killed := 0
	for _, p := range targets {
		if p.Cancel != nil {
			p.Cancel()
		}
		if p.HolderSock != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = holderKill(ctx, p.HolderSock, p.HolderKey)
			cancel()
			killed++
		} else if p.Tree != nil {
			_ = p.Tree.Kill()
			killed++
		} else if p.PGID > 0 {
			_ = killProcessGroup(p.PGID)
			killed++
		}
	}
	return killed
}

func (d *Daemon) handleExec(
	ctx context.Context,
	frame *handsv1.HostFrame,
	emit func(*handsv1.DaemonFrame, uint32),
) (*handsv1.ResultFrame, error) {
	req := frame.Exec
	if req == nil {
		return nil, newHandsError(CodeInvalidArg, "missing exec request", nil)
	}

	switch req.Op {
	case handsv1.ExecOpRun, "":
		return d.handleExecRun(ctx, frame, req, emit)
	case handsv1.ExecOpPtyAttach:
		return d.handlePtyAttach(ctx, frame, req, emit)
	case handsv1.ExecOpPtyWrite:
		return d.handlePtyWrite(ctx, req)
	case handsv1.ExecOpPtyResize:
		return d.handlePtyResize(ctx, req)
	default:
		return nil, newHandsError(CodeInvalidArg, fmt.Sprintf("unsupported exec op: %q", req.Op), nil)
	}
}

func (d *Daemon) handleExecRun(
	ctx context.Context,
	frame *handsv1.HostFrame,
	req *handsv1.ExecRequest,
	emit func(*handsv1.DaemonFrame, uint32),
) (*handsv1.ResultFrame, error) {
	if len(req.Argv) == 0 {
		return nil, newHandsError(CodeInvalidArg, "exec argv cannot be empty", nil)
	}

	// AST shell precheck + one-shot approval anti-replay verification.
	check := CheckCommand(d.mode, req.Argv)
	switch check.Decision {
	case RiskDeny:
		return nil, newHandsError(CodeEACCES, fmt.Sprintf("command denied by shell precheck: %s", check.Reason), nil)
	case RiskAsk:
		expectedSHA := ComputeActionSHA(req.Argv, req.CwdRel)
		authorized := false
		if strings.TrimSpace(frame.ApprovalID) == "" {
			cmdStr := commandStringForStanding(req.Argv)
			if authKind, ok := d.approvals.AuthorizeStanding(cmdStr, req.CwdRel); ok && authKind == AuthByStanding {
				authorized = true
			}
		}
		if !authorized {
			if err := d.approvals.VerifyAndConsume(frame.ApprovalID, frame.ActionSHA, expectedSHA); err != nil {
				return nil, err
			}
		}
	}

	// Open os.Root scope and validate cwd_rel inside the jail.
	root, scopeAbs, err := openScope(d.rootDir, d.mode, frame.WorktreeID)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	cwdRel, err := CleanRelPath(req.CwdRel, true)
	if err != nil {
		return nil, err
	}
	cwdInfo, statErr := root.Stat(cwdRel)
	if statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			return nil, newHandsError(CodeENOENT, fmt.Sprintf("cwd_rel %q does not exist", cwdRel), statErr)
		}
		return nil, mapRootErr(cwdRel, statErr)
	}
	if !cwdInfo.IsDir() {
		return nil, newHandsError(CodeInvalidArg, fmt.Sprintf("cwd_rel %q is not a directory", cwdRel), nil)
	}
	cwdAbs := scopeAbs
	if cwdRel != "." {
		cwdAbs = filepath.Join(scopeAbs, filepath.FromSlash(cwdRel))
	}

	env := buildExecEnv(req.EnvExtra)
	if d.mode == ModeCloud {
		for _, arg := range req.Argv {
			if d.stateDir != "" && strings.Contains(arg, d.stateDir) || strings.Contains(arg, "/var/lib/ws-daemon") || strings.Contains(arg, "/proc/1/environ") || strings.Contains(arg, ".sock") && strings.Contains(arg, "lyon-pty-") {
				return nil, newHandsError(CodeEACCES, "daemon control path denied", nil)
			}
		}
	}
	if sandbox := d.effectiveSandboxCmd(); sandbox != "" {
		wrapped, err := applySandboxWrapper(sandbox, cwdAbs, resolveExecArgv(req.Argv), d.stateDir)
		if err != nil {
			return nil, err
		}
		copyReq := *req
		copyReq.Argv = wrapped
		req = &copyReq
	}
	if d.cfg.IsolateExec {
		self, err := os.Executable()
		if err != nil {
			return nil, err
		}
		if d.selfBin != "" {
			self = d.selfBin
		}
		copyReq := *req
		copyReq.Argv = append([]string{self, "isolated-exec", d.stateDir}, req.Argv...)
		req = &copyReq
	}
	if req.KeepPty {
		return d.startKeptPty(ctx, frame, req, cwdAbs, env)
	}

	return d.runDirectExec(ctx, frame, req, cwdAbs, env, emit)
}

var allowedExecEnvKeys = map[string]bool{
	"HTTP_PROXY":               true,
	"HTTPS_PROXY":              true,
	"NO_PROXY":                 true,
	"PATH":                     true,
	"HOME":                     true,
	"USER":                     true,
	"LOGNAME":                  true,
	"SHELL":                    true,
	"LANG":                     true,
	"LC_ALL":                   true,
	"LC_CTYPE":                 true,
	"TERM":                     true,
	"TMPDIR":                   true,
	"TEMP":                     true,
	"TMP":                      true,
	"GOPATH":                   true,
	"GOROOT":                   true,
	"GOMODCACHE":               true,
	"GOCACHE":                  true,
	"CARGO_HOME":               true,
	"RUSTUP_HOME":              true,
	"NODE_ENV":                 true,
	"NODE_PATH":                true,
	"PLAYWRIGHT_BROWSERS_PATH": true,
	"CHROMIUM_FLAGS":           true,
	"DOCKER_HOST":              true,
	"XDG_CACHE_HOME":           true,
	"VIRTUAL_ENV":              true,
	"SYSTEMROOT":               true,
	"COMSPEC":                  true,
	"USERPROFILE":              true,
	"APPDATA":                  true,
	"LOCALAPPDATA":             true,
	"PROGRAMFILES":             true,
	"WINDIR":                   true,
	"PATHEXT":                  true,
	"NO_COLOR":                 true,
	"COLORTERM":                true,
	"TZ":                       true,
}

func isSensitiveEnvKey(key string) bool {
	k := strings.ToUpper(strings.TrimSpace(key))
	if k == "" {
		return false
	}
	switch k {
	case "GH_TOKEN", "GITHUB_TOKEN", "LYON_API_KEY", "DATABASE_URL":
		return true
	}
	for _, suf := range []string{"_API_KEY", "_SECRET", "_TOKEN", "_PASSWORD"} {
		if strings.HasSuffix(k, suf) {
			return true
		}
	}
	for _, pre := range []string{"LD_", "DYLD_", "LYON_", "TUNNEL_", "WS_", "AWS_", "OPENAI_", "ANTHROPIC_", "GEMINI_"} {
		if strings.HasPrefix(k, pre) {
			return true
		}
	}
	return false
}

// buildExecEnv constructs a minimal allowlisted child environment from os.Environ(),
// explicitly stripping sensitive host secrets before applying caller-specified extra vars.
func buildExecEnv(extra map[string]string) []string {
	return filterExecEnv(os.Environ(), extra)
}

// buildManagedMCPEnv constructs a clean allowlisted base environment from hostEnv (never
// leaking host secrets), then overlays all explicit managed MCP env vars including secrets
// scoped to that specific MCP server.
func buildManagedMCPEnv(hostEnv []string, explicitEnv map[string]string) []string {
	out := filterExecEnv(hostEnv, nil)
	if len(explicitEnv) == 0 {
		return out
	}
	idxByUpper := make(map[string]int, len(out))
	for i, kv := range out {
		if k, _, ok := strings.Cut(kv, "="); ok {
			idxByUpper[strings.ToUpper(k)] = i
		}
	}
	for k, v := range explicitEnv {
		if strings.TrimSpace(k) == "" {
			continue
		}
		up := strings.ToUpper(k)
		entry := k + "=" + v
		if idx, exists := idxByUpper[up]; exists {
			out[idx] = entry
		} else {
			idxByUpper[up] = len(out)
			out = append(out, entry)
		}
	}
	return out
}

func filterExecEnv(hostEnv []string, extra map[string]string) []string {
	out := make([]string, 0, len(allowedExecEnvKeys)+len(extra))
	idxByUpper := make(map[string]int, len(allowedExecEnvKeys)+len(extra))

	for _, kv := range hostEnv {
		k, _, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			continue
		}
		if strings.Contains(k, "=") || isSensitiveEnvKey(k) {
			continue
		}
		up := strings.ToUpper(k)
		if !allowedExecEnvKeys[up] || (strings.HasSuffix(up, "_PROXY") && strings.Contains(kv, "@")) {
			continue
		}
		if idx, exists := idxByUpper[up]; exists {
			out[idx] = kv
		} else {
			idxByUpper[up] = len(out)
			out = append(out, kv)
		}
	}

	for k, v := range extra {
		if strings.TrimSpace(k) == "" {
			continue
		}
		if strings.Contains(k, "=") || isSensitiveEnvKey(k) {
			continue
		}
		up := strings.ToUpper(k)
		if strings.HasSuffix(up, "_PROXY") && strings.Contains(v, "@") {
			continue
		}
		entry := k + "=" + v
		if idx, exists := idxByUpper[up]; exists {
			out[idx] = entry
		} else {
			idxByUpper[up] = len(out)
			out = append(out, entry)
		}
	}
	return out
}

// ResolveWindowsShell picks the preferred available Windows shell in order:
// pwsh -> powershell.exe -> cmd.exe.
func ResolveWindowsShell(lookPath func(string) (string, error)) (exe string, argsPrefix []string) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	if p, err := lookPath("pwsh"); err == nil && p != "" {
		return p, []string{"-NoProfile", "-NonInteractive", "-Command"}
	}
	if p, err := lookPath("powershell.exe"); err == nil && p != "" {
		return p, []string{"-NoProfile", "-NonInteractive", "-Command"}
	}
	if p, err := lookPath("cmd.exe"); err == nil && p != "" {
		return p, []string{"/C"}
	}
	return "cmd.exe", []string{"/C"}
}

func (d *Daemon) startKeptPty(
	ctx context.Context,
	frame *handsv1.HostFrame,
	req *handsv1.ExecRequest,
	cwdAbs string,
	env []string,
) (*handsv1.ResultFrame, error) {
	selfBin := d.selfBin
	if selfBin == "" {
		exe, err := os.Executable()
		if err != nil {
			return nil, newHandsError(CodeInternal, "resolve ws-daemon executable", err)
		}
		selfBin = exe
	}

	termID := "pty-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	sockPath := d.chooseHolderSocketPath(termID)
	key := randomHex(32)

	cols := req.Cols
	if cols == 0 {
		cols = defaultHolderCols
	}
	rows := req.Rows
	if rows == 0 {
		rows = defaultHolderRows
	}

	args := []string{
		"hold", "--auth-stdin",
		"--socket", sockPath,
		"--cwd", cwdAbs,
		"--cols", strconv.FormatUint(uint64(cols), 10),
		"--rows", strconv.FormatUint(uint64(rows), 10),
		"--",
	}
	args = append(args, req.Argv...)

	// Detached independent holder process so it survives tunnel/daemon disconnect.
	cmd := exec.Command(selfBin, args...)
	cmd.Dir = cwdAbs
	cmd.Env = env
	cmd.Stdin = strings.NewReader(key)
	configureDetachedHolderProc(cmd)
	if err := cmd.Start(); err != nil {
		return nil, newHandsError(CodeInternal, "start keptPty holder process", err)
	}
	holderPID := cmd.Process.Pid
	// Reap zombie if daemon outlives holder; does not block or kill holder on disconnect.
	go func() {
		_ = cmd.Wait()
	}()

	// Wait until holder IPC endpoint (Unix socket or Windows named pipe) is listening.
	deadline := time.Now().Add(5 * time.Second)
	var ready bool
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			break
		}
		stCtx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
		st, err := holderStatus(stCtx, sockPath, key)
		cancel()
		if err == nil && st != nil {
			ready = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !ready {
		_ = killProcessGroup(holderPID)
		return nil, newHandsError(CodeInternal, "keptPty holder did not become ready in time", nil)
	}

	meta := &holderMeta{Key: key,
		TerminalID: termID,
		SocketPath: sockPath,
		HolderPID:  holderPID,
		ThreadID:   frame.ThreadID,
		StepID:     frame.StepID,
	}
	d.procs.RegisterHolder(meta)
	d.procs.RegisterProc(&activeProcess{
		ThreadID:   frame.ThreadID,
		StepID:     frame.StepID,
		PGID:       holderPID,
		HolderSock: sockPath, HolderKey: key,
	})

	res := &handsv1.ResultFrame{
		Status:       "RUNNING",
		RemoteHandle: termID,
		OutputOffset: 0,
		CwdState:     "exists",
	}
	if frame.StepID != "" {
		d.steps.Put(StepRecord{
			StepID:       frame.StepID,
			ThreadID:     frame.ThreadID,
			Status:       "RUNNING",
			RemoteHandle: termID,
			OutputOffset: 0,
			CwdState:     "exists",
		})
	}
	return res, nil
}

func (d *Daemon) chooseHolderSocketPath(termID string) string {
	return chooseHolderEndpoint(d.stateDir, termID)
}

func (d *Daemon) runDirectExec(
	ctx context.Context,
	frame *handsv1.HostFrame,
	req *handsv1.ExecRequest,
	cwdAbs string,
	env []string,
	emit func(*handsv1.DaemonFrame, uint32),
) (*handsv1.ResultFrame, error) {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var timedOut bool
	if req.TimeoutSec > 0 {
		var tCancel context.CancelFunc
		runCtx, tCancel = context.WithTimeout(runCtx, time.Duration(req.TimeoutSec)*time.Second)
		defer tCancel()
	}

	execArgv := resolveExecArgv(req.Argv)
	cmd := exec.Command(execArgv[0], execArgv[1:]...)
	cmd.Dir = cwdAbs
	cmd.Env = env
	configureExecProc(cmd)

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, newHandsError(CodeInternal, "stdout pipe", err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return nil, newHandsError(CodeInternal, "stderr pipe", err)
	}
	if len(req.StdinData) > 0 {
		cmd.Stdin = bytes.NewReader(req.StdinData)
	}

	if err := cmd.Start(); err != nil {
		return nil, newHandsError(CodeInternal, fmt.Sprintf("start %q", execArgv[0]), err)
	}
	pgid := cmd.Process.Pid
	tree, _ := attachProcessTree(cmd)
	defer tree.Close()

	proc := &activeProcess{
		ThreadID: frame.ThreadID,
		StepID:   frame.StepID,
		PGID:     pgid,
		Tree:     tree,
		Cancel:   cancel,
	}
	d.procs.RegisterProc(proc)
	defer d.procs.UnregisterProc(frame.ThreadID, frame.StepID)

	if frame.StepID != "" {
		d.steps.Put(StepRecord{
			StepID:   frame.StepID,
			ThreadID: frame.ThreadID,
			Status:   "RUNNING",
			CwdState: "exists",
		})
	}

	// Kill the process tree if runCtx is cancelled or times out.
	killDone := make(chan struct{})
	var canceledByUser bool
	var cancelMu sync.Mutex
	go func() {
		select {
		case <-runCtx.Done():
			cancelMu.Lock()
			if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
				timedOut = true
			} else {
				canceledByUser = true
			}
			cancelMu.Unlock()
			_ = tree.Kill()
		case <-killDone:
		}
	}()

	var (
		outMu     sync.Mutex
		combined  bytes.Buffer
		absOffset uint64
		wg        sync.WaitGroup
	)

	pump := func(streamName string, r io.Reader) {
		defer wg.Done()
		buf := make([]byte, 8192)
		for {
			n, rerr := r.Read(buf)
			if n > 0 {
				redacted := redact.Bytes(buf[:n])
				outMu.Lock()
				remaining := MaxCommandOutputBytes - combined.Len()
				overflow := len(redacted) > remaining
				if overflow {
					redacted = redacted[:remaining]
				}
				startOff := absOffset
				absOffset += uint64(len(redacted))
				combined.Write(redacted)
				outMu.Unlock()
				if overflow {
					_ = tree.Kill()
				}
				if len(redacted) == 0 {
					return
				}

				if emit != nil {
					emit(&handsv1.DaemonFrame{
						ReqID: frame.ReqID,
						Output: &handsv1.OutputEvent{
							StepID:    frame.StepID,
							Stream:    streamName,
							AbsOffset: startOff,
							Chunk:     redacted,
						},
					}, handsv1.PriorityNormal)
				}
			}
			if rerr != nil {
				break
			}
		}
	}

	wg.Add(2)
	go pump("stdout", stdoutPipe)
	go pump("stderr", stderrPipe)
	wg.Wait()

	waitErr := cmd.Wait()
	close(killDone)

	if emit != nil {
		emit(&handsv1.DaemonFrame{
			ReqID: frame.ReqID,
			Output: &handsv1.OutputEvent{
				StepID:    frame.StepID,
				Stream:    "stdout",
				AbsOffset: absOffset,
				EOF:       true,
			},
		}, handsv1.PriorityNormal)
	}

	cancelMu.Lock()
	wasTimeout := timedOut
	wasCanceled := canceledByUser
	cancelMu.Unlock()

	if wasTimeout {
		if frame.StepID != "" {
			d.steps.Put(StepRecord{
				StepID:       frame.StepID,
				ThreadID:     frame.ThreadID,
				Status:       "FAILED",
				ExitCode:     -1,
				OutputOffset: absOffset,
				CwdState:     "exists",
			})
		}
		return nil, newHandsError(CodeTimeout, fmt.Sprintf("command timed out after %ds", req.TimeoutSec), nil)
	}

	var exitCode int32
	status := "COMPLETED"
	if wasCanceled {
		status = "CANCELLED"
		exitCode = -1
	} else if waitErr != nil {
		status = "FAILED"
		var ee *exec.ExitError
		if errors.As(waitErr, &ee) {
			exitCode = int32(ee.ExitCode())
		} else {
			exitCode = 1
		}
	}

	fullOutput := redact.Bytes(combined.Bytes())
	fullOutput = fullOutput[:min(len(fullOutput), MaxCommandOutputBytes)]
	grant := frame.UploadGrant
	if grant == nil && frame.StepID != "" {
		grant = d.takeUploadGrant(frame.StepID)
	}
	if grant == nil && len(fullOutput) > MaxInlineOutputBytes && frame.StepID != "" && emit != nil {
		grant = d.requestAndAwaitUploadGrant(ctx, frame.StepID, fullOutput, emit)
	}

	payloadJSON, artifactID := buildExecOutputPayload(ctx, fullOutput, grant)

	res := &handsv1.ResultFrame{
		ExitCode:     exitCode,
		Status:       status,
		OutputOffset: absOffset,
		ArtifactID:   artifactID,
		PayloadJSON:  payloadJSON,
		CwdState:     "exists",
	}
	if frame.StepID != "" {
		d.steps.Put(StepRecord{
			StepID:       frame.StepID,
			ThreadID:     frame.ThreadID,
			Status:       status,
			ExitCode:     exitCode,
			OutputOffset: absOffset,
			ArtifactID:   artifactID,
			PayloadJSON:  payloadJSON,
			CwdState:     "exists",
		})
	}
	return res, nil
}

func buildExecOutputPayload(ctx context.Context, redactedOutput []byte, grant *handsv1.UploadGrant) (payloadJSON []byte, artifactID string) {
	if len(redactedOutput) <= MaxInlineOutputBytes {
		b, _ := json.Marshal(map[string]any{
			"output":      string(redactedOutput),
			"total_bytes": len(redactedOutput),
			"truncated":   false,
		})
		return b, ""
	}

	// Spill > 64 KiB output via UploadGrant PUT when available.
	if grant != nil && grant.PresignedURL != "" && (grant.Method == "" || strings.EqualFold(grant.Method, http.MethodPut)) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, grant.PresignedURL, bytes.NewReader(redactedOutput))
		if err == nil {
			req.Header.Set("Content-Type", "text/plain; charset=utf-8")
			resp, derr := http.DefaultClient.Do(req)
			if derr == nil {
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
				if resp.StatusCode >= 200 && resp.StatusCode < 300 {
					artifactID = grant.ArtifactID
				}
			}
		}
	}

	head := string(redactedOutput[:previewHeadBytes])
	tail := string(redactedOutput[len(redactedOutput)-previewTailBytes:])
	b, _ := json.Marshal(map[string]any{
		"head":        head,
		"tail":        tail,
		"total_bytes": len(redactedOutput),
		"truncated":   true,
		"artifact_id": artifactID,
	})
	return b, artifactID
}

func (d *Daemon) handlePtyAttach(
	ctx context.Context,
	frame *handsv1.HostFrame,
	req *handsv1.ExecRequest,
	emit func(*handsv1.DaemonFrame, uint32),
) (*handsv1.ResultFrame, error) {
	if req.TerminalID == "" {
		return nil, newHandsError(CodeInvalidArg, "terminal_id is required for PTY_ATTACH", nil)
	}
	meta, ok := d.procs.LookupHolder(req.TerminalID)
	if !ok {
		return nil, newHandsError(CodeNotFound, fmt.Sprintf("terminal %q not found", req.TerminalID), nil)
	}

	attachCtx := ctx
	var cancel context.CancelFunc
	if req.TimeoutSec > 0 {
		attachCtx, cancel = context.WithTimeout(ctx, time.Duration(req.TimeoutSec)*time.Second)
		defer cancel()
	}

	var collected bytes.Buffer
	endOffset, exited, exitCode, err := holderAttach(attachCtx, meta.SocketPath, meta.Key, req.OutputOffset, func(absOff uint64, data []byte) {
		redacted := redact.Bytes(data)
		redacted = redacted[:min(len(redacted), MaxCommandOutputBytes-collected.Len())]
		collected.Write(redacted)
		if emit != nil {
			emit(&handsv1.DaemonFrame{
				ReqID: frame.ReqID,
				Output: &handsv1.OutputEvent{
					StepID:     frame.StepID,
					TerminalID: req.TerminalID,
					Stream:     "pty",
					AbsOffset:  absOff,
					Chunk:      redacted,
				},
			}, handsv1.PriorityNormal)
		}
	})
	if err != nil && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
		return nil, newHandsError(CodeNotFound, fmt.Sprintf("attach to terminal %q failed", req.TerminalID), err)
	}

	if exited && emit != nil {
		emit(&handsv1.DaemonFrame{
			ReqID: frame.ReqID,
			Output: &handsv1.OutputEvent{
				StepID:     frame.StepID,
				TerminalID: req.TerminalID,
				Stream:     "pty",
				AbsOffset:  endOffset,
				EOF:        true,
			},
		}, handsv1.PriorityNormal)
	}

	status := "RUNNING"
	if exited {
		if exitCode == 0 {
			status = "COMPLETED"
		} else {
			status = "FAILED"
		}
	}

	payloadJSON, artifactID := buildExecOutputPayload(ctx, redact.Bytes(collected.Bytes()), frame.UploadGrant)
	return &handsv1.ResultFrame{
		ExitCode:     exitCode,
		Status:       status,
		RemoteHandle: req.TerminalID,
		OutputOffset: endOffset,
		ArtifactID:   artifactID,
		PayloadJSON:  payloadJSON,
	}, nil
}

func (d *Daemon) handlePtyWrite(ctx context.Context, req *handsv1.ExecRequest) (*handsv1.ResultFrame, error) {
	if req.TerminalID == "" {
		return nil, newHandsError(CodeInvalidArg, "terminal_id is required for PTY_WRITE", nil)
	}
	meta, ok := d.procs.LookupHolder(req.TerminalID)
	if !ok {
		return nil, newHandsError(CodeNotFound, fmt.Sprintf("terminal %q not found", req.TerminalID), nil)
	}
	if err := holderWrite(ctx, meta.SocketPath, meta.Key, req.StdinData); err != nil {
		return nil, newHandsError(CodeInternal, "pty write failed", err)
	}
	return &handsv1.ResultFrame{
		Status:       "COMPLETED",
		RemoteHandle: req.TerminalID,
	}, nil
}

func (d *Daemon) handlePtyResize(ctx context.Context, req *handsv1.ExecRequest) (*handsv1.ResultFrame, error) {
	if req.TerminalID == "" {
		return nil, newHandsError(CodeInvalidArg, "terminal_id is required for PTY_RESIZE", nil)
	}
	meta, ok := d.procs.LookupHolder(req.TerminalID)
	if !ok {
		return nil, newHandsError(CodeNotFound, fmt.Sprintf("terminal %q not found", req.TerminalID), nil)
	}
	if err := holderResize(ctx, meta.SocketPath, meta.Key, uint16(req.Cols), uint16(req.Rows)); err != nil {
		return nil, newHandsError(CodeInternal, "pty resize failed", err)
	}
	return &handsv1.ResultFrame{
		Status:       "COMPLETED",
		RemoteHandle: req.TerminalID,
	}, nil
}
