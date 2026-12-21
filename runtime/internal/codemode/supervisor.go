package codemode

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/king-ly01/lyon-core/internal/seams"
)

const (
	DefaultMaxWorkers = 4
	DefaultCPULimit   = 5 * time.Second
)

var (
	ErrCPUTimeout             = errors.New("codemode worker CPU timeout")
	ErrNondeterministicReplay = errors.New("codemode nondeterministic replay: args digest mismatch")
	ErrWorkerProtocol         = errors.New("codemode worker protocol error")
	ErrJSException            = errors.New("codemode js exception")
)

// JSExceptionError wraps a script-level error emitted by the codemode worker.
type JSExceptionError struct {
	Code    string
	Message string
}

func (e *JSExceptionError) Error() string {
	if e.Code == "" {
		return fmt.Sprintf("codemode js error: %s", e.Message)
	}
	return fmt.Sprintf("codemode %s: %s", e.Code, e.Message)
}

func (e *JSExceptionError) Unwrap() error {
	return ErrJSException
}

// JournalEntry stores the deterministic replay ledger record for a codemode child tool call.
type JournalEntry struct {
	ParentStepID string
	CallSeq      int
	ChildStepID  string
	ToolName     string
	ArgsDigest   string
	Status       string // COMPLETED | FAILED | UNKNOWN
	ResultJSON   json.RawMessage
	ErrorMessage string
}

// JournalStore abstracts lookup and persistence of deterministic codemode sub-step outcomes.
type JournalStore interface {
	LookupJournal(ctx context.Context, parentStepID string, callSeq int) (*JournalEntry, error)
	SaveJournal(ctx context.Context, entry JournalEntry) error
}

// ToolCaller executes a live child tool call (typically routing through the tool onion chain).
type ToolCaller func(ctx context.Context, childStepID string, callSeq int, toolName string, args json.RawMessage) (json.RawMessage, error)

// RepoJournalMeta carries the execution scope required to persist JournalEntry rows into seams.Repository.
type RepoJournalMeta struct {
	UserID      string
	ThreadID    string
	TurnID      string
	RunID       string
	WorkspaceID string
	LeaseGuard  *seams.LeaseGuard
}

// RepoJournalStore adapts seams.Repository to JournalStore for production Brain execution.
type RepoJournalStore struct {
	Repo seams.Repository
	Meta RepoJournalMeta
}

// LookupJournal reads a codemode child step from seams.Repository.
func (s *RepoJournalStore) LookupJournal(ctx context.Context, parentStepID string, callSeq int) (*JournalEntry, error) {
	step, err := s.Repo.GetCodemodeJournalStep(ctx, parentStepID, callSeq)
	if err != nil {
		if errors.Is(err, seams.ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	if step == nil {
		return nil, nil
	}
	return &JournalEntry{
		ParentStepID: step.ParentStepID,
		CallSeq:      step.CallSeq,
		ChildStepID:  step.StepID,
		ToolName:     step.ToolName,
		ArgsDigest:   step.ArgsDigest,
		Status:       step.Status,
		ResultJSON:   step.ResultJSON,
		ErrorMessage: step.ResultSummary,
	}, nil
}

// SaveJournal upserts a codemode child step into seams.Repository.
func (s *RepoJournalStore) SaveJournal(ctx context.Context, entry JournalEntry) error {
	existing, err := s.Repo.GetToolStep(ctx, entry.ChildStepID)
	if err != nil && !errors.Is(err, seams.ErrNotFound) {
		return err
	}
	step := seams.ToolStep{
		StepID:        entry.ChildStepID,
		UserID:        s.Meta.UserID,
		ThreadID:      s.Meta.ThreadID,
		TurnID:        s.Meta.TurnID,
		RunID:         s.Meta.RunID,
		ParentStepID:  entry.ParentStepID,
		CallSeq:       entry.CallSeq,
		ToolName:      entry.ToolName,
		Status:        entry.Status,
		ArgsDigest:    entry.ArgsDigest,
		WorkspaceID:   s.Meta.WorkspaceID,
		ResultSummary: entry.ErrorMessage,
		ResultJSON:    entry.ResultJSON,
		UpdatedAt:     time.Now().UTC(),
	}
	if existing != nil {
		return s.Repo.UpdateToolStep(ctx, s.Meta.LeaseGuard, step)
	}
	return s.Repo.CreateToolStep(ctx, s.Meta.LeaseGuard, step)
}

// SupervisorConfig configures the Codemode worker supervisor.
type SupervisorConfig struct {
	MaxWorkers int
	CPULimit   time.Duration
	WorkerCmd  func(ctx context.Context) *exec.Cmd
}

// Supervisor manages short-lived isolated codemode-worker subprocesses with:
//   - bounded concurrency semaphore (default <= 4 per Brain pod),
//   - pure-JS CPU budget timer paused during ToolCaller execution,
//   - immediate SIGKILL to -pgid on timeout or context cancellation,
//   - deterministic stateless replay from JournalStore.
type Supervisor struct {
	sem       chan struct{}
	cpuLimit  time.Duration
	workerCmd func(ctx context.Context) *exec.Cmd
}

// NewSupervisor constructs a Supervisor with safe production defaults.
func NewSupervisor(cfg SupervisorConfig) *Supervisor {
	maxWorkers := cfg.MaxWorkers
	if maxWorkers <= 0 {
		maxWorkers = DefaultMaxWorkers
	}
	cpuLimit := cfg.CPULimit
	if cpuLimit <= 0 {
		cpuLimit = DefaultCPULimit
	}
	workerCmd := cfg.WorkerCmd
	if workerCmd == nil {
		workerCmd = defaultWorkerCmd
	}
	return &Supervisor{
		sem:       make(chan struct{}, maxWorkers),
		cpuLimit:  cpuLimit,
		workerCmd: workerCmd,
	}
}

func minimalWorkerEnv() []string {
	env := []string{"GOMEMLIMIT=16MiB", "GOGC=50"}
	if p := os.Getenv("PATH"); p != "" {
		env = append(env, "PATH="+p)
	}
	return env
}

func defaultWorkerCmd(_ context.Context) *exec.Cmd {
	cmd := exec.Command(os.Args[0], "--role=codemode-worker")
	cmd.Env = minimalWorkerEnv()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return cmd
}

// enforceWorkerEnvLimits guarantees GOMEMLIMIT=16MiB and GOGC=50 are always set,
// overriding any pre-existing GOMEMLIMIT so parent Brain pod limits never leak or weaken 16MiB.
func enforceWorkerEnvLimits(env []string) []string {
	out := make([]string, 0, len(env)+2)
	hasGOGC := false
	for _, kv := range env {
		if strings.HasPrefix(kv, "GOMEMLIMIT=") {
			continue
		}
		if strings.HasPrefix(kv, "GOGC=") {
			hasGOGC = true
		}
		out = append(out, kv)
	}
	out = append(out, "GOMEMLIMIT=16MiB")
	if !hasGOGC {
		out = append(out, "GOGC=50")
	}
	return out
}

type readLineResult struct {
	line []byte
	err  error
}

// Run executes script inside an isolated codemode-worker subprocess with deterministic replay.
func (s *Supervisor) Run(
	ctx context.Context,
	parentStepID string,
	script string,
	journal JournalStore,
	caller ToolCaller,
) (json.RawMessage, error) {
	if caller == nil {
		return nil, errors.New("codemode supervisor: nil tool caller")
	}

	// Acquire bounded concurrency semaphore slot.
	select {
	case s.sem <- struct{}{}:
		defer func() { <-s.sem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	cmd := s.workerCmd(ctx)
	if cmd == nil {
		return nil, errors.New("codemode supervisor: workerCmd returned nil")
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	} else {
		attr := *cmd.SysProcAttr
		attr.Setpgid = true
		cmd.SysProcAttr = &attr
	}
	if len(cmd.Env) == 0 {
		cmd.Env = minimalWorkerEnv()
	} else {
		cmd.Env = enforceWorkerEnvLimits(cmd.Env)
	}

	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("codemode stdin pipe: %w", err)
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdinPipe.Close()
		return nil, fmt.Errorf("codemode stdout pipe: %w", err)
	}
	var stderrBuf limitedBuffer
	stderrBuf.limit = 8192
	cmd.Stderr = &stderrBuf

	if err := cmd.Start(); err != nil {
		_ = stdinPipe.Close()
		return nil, fmt.Errorf("codemode start worker: %w", err)
	}

	pid := cmd.Process.Pid
	var (
		waitOnce sync.Once
		waitErr  error
	)
	waitProc := func() error {
		waitOnce.Do(func() {
			waitErr = cmd.Wait()
		})
		return waitErr
	}
	killPG := func() {
		if pid > 0 {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
	}

	// Reader goroutine feeds stdout frames so the main loop can select on pure-JS CPU timer and ctx.
	lineCh := make(chan readLineResult, 1)
	stopReader := make(chan struct{})
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		defer close(lineCh)
		br := bufio.NewReaderSize(stdoutPipe, 64*1024)
		for {
			line, rErr := readNDJSONLine(br, maxFrameBytes)
			select {
			case lineCh <- readLineResult{line: line, err: rErr}:
			case <-stopReader:
				return
			}
			if rErr != nil {
				return
			}
		}
	}()

	cleanExit := false
	defer func() {
		close(stopReader)
		_ = stdinPipe.Close()
		if !cleanExit {
			killPG()
		}
		_ = waitProc()
		<-readerDone
	}()

	stdinWriter := bufio.NewWriterSize(stdinPipe, 64*1024)
	if err := writeNDJSON(stdinWriter, runFrame{
		Type:         frameTypeRun,
		ParentStepID: parentStepID,
		Script:       script,
	}); err != nil {
		return nil, fmt.Errorf("codemode write run frame: %w", err)
	}

	remainingCPU := s.cpuLimit
	jsStart := time.Now()
	cpuTimer := time.NewTimer(remainingCPU)
	defer func() {
		if !cpuTimer.Stop() {
			select {
			case <-cpuTimer.C:
			default:
			}
		}
	}()

	expectedSeq := 1

	for {
		var res readLineResult
		var ok bool

		select {
		case res, ok = <-lineCh:
			// Pause pure-JS CPU timer immediately upon receiving worker frame.
			if !cpuTimer.Stop() {
				select {
				case <-cpuTimer.C:
				default:
				}
			}
			elapsed := time.Since(jsStart)
			remainingCPU -= elapsed
			if remainingCPU <= 0 {
				killPG()
				return nil, ErrCPUTimeout
			}
		case <-cpuTimer.C:
			killPG()
			return nil, ErrCPUTimeout
		case <-ctx.Done():
			killPG()
			return nil, ctx.Err()
		}

		if !ok || res.err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			stderrMsg := strings.TrimSpace(stderrBuf.String())
			if stderrMsg != "" {
				return nil, fmt.Errorf("%w: worker terminated unexpectedly (%v): %s", ErrWorkerProtocol, res.err, stderrMsg)
			}
			return nil, fmt.Errorf("%w: worker terminated unexpectedly: %v", ErrWorkerProtocol, res.err)
		}

		var msg workerMsg
		if err := json.Unmarshal(res.line, &msg); err != nil {
			killPG()
			return nil, fmt.Errorf("%w: malformed worker frame: %v", ErrWorkerProtocol, err)
		}

		switch msg.Type {
		case frameTypeDone:
			_ = stdinPipe.Close()
			cleanExit = waitClean(waitProc, 500*time.Millisecond)
			if len(bytes.TrimSpace(msg.Result)) == 0 {
				return json.RawMessage("null"), nil
			}
			return msg.Result, nil

		case frameTypeError:
			_ = stdinPipe.Close()
			cleanExit = waitClean(waitProc, 500*time.Millisecond)
			return nil, &JSExceptionError{
				Code:    msg.Code,
				Message: msg.Message,
			}

		case frameTypeParked:
			_ = stdinPipe.Close()
			cleanExit = waitClean(waitProc, 500*time.Millisecond)
			return nil, seams.ErrParked

		case frameTypeToolCall:
			if msg.CallSeq != expectedSeq {
				killPG()
				return nil, fmt.Errorf("%w: expected call_seq=%d got %d", ErrWorkerProtocol, expectedSeq, msg.CallSeq)
			}
			expectedSeq++

			childStepID := ChildStepID(parentStepID, msg.CallSeq)
			argsDigest := CanonicalArgsDigest(msg.Args)

			// Pure-JS CPU timer is PAUSED during journal lookup and ToolCaller I/O.
			var reply toolResultFrame
			reply.Type = frameTypeToolResult
			reply.CallSeq = msg.CallSeq

			var replayed bool
			if journal != nil {
				entry, lErr := journal.LookupJournal(ctx, parentStepID, msg.CallSeq)
				if lErr != nil {
					killPG()
					return nil, fmt.Errorf("codemode journal lookup: %w", lErr)
				}
				if entry != nil && entry.Status == "COMPLETED" {
					if entry.ArgsDigest != argsDigest {
						killPG()
						return nil, fmt.Errorf(
							"%w: parent=%s call_seq=%d expected=%s got=%s",
							ErrNondeterministicReplay, parentStepID, msg.CallSeq, entry.ArgsDigest, argsDigest,
						)
					}
					reply.OK = true
					reply.Data = entry.ResultJSON
					replayed = true
				}
			}

			if !replayed {
				toolRes, callErr := caller(ctx, childStepID, msg.CallSeq, msg.ToolName, msg.Args)
				if ctx.Err() != nil {
					killPG()
					return nil, ctx.Err()
				}
				if errors.Is(callErr, seams.ErrParked) {
					// Notify worker to exit cleanly, then return seams.ErrParked so Turn parks in WAITING.
					_ = writeNDJSON(stdinWriter, toolResultFrame{
						Type:    frameTypeToolResult,
						CallSeq: msg.CallSeq,
						OK:      false,
						Parked:  true,
					})
					_ = stdinPipe.Close()
					cleanExit = waitClean(waitProc, 300*time.Millisecond)
					return nil, seams.ErrParked
				}
				if callErr != nil {
					if journal != nil {
						_ = journal.SaveJournal(ctx, JournalEntry{
							ParentStepID: parentStepID,
							CallSeq:      msg.CallSeq,
							ChildStepID:  childStepID,
							ToolName:     msg.ToolName,
							ArgsDigest:   argsDigest,
							Status:       "FAILED",
							ErrorMessage: callErr.Error(),
						})
					}
					reply.OK = false
					reply.Error = callErr.Error()
				} else {
					if journal != nil {
						if sErr := journal.SaveJournal(ctx, JournalEntry{
							ParentStepID: parentStepID,
							CallSeq:      msg.CallSeq,
							ChildStepID:  childStepID,
							ToolName:     msg.ToolName,
							ArgsDigest:   argsDigest,
							Status:       "COMPLETED",
							ResultJSON:   toolRes,
						}); sErr != nil {
							killPG()
							return nil, fmt.Errorf("codemode journal save: %w", sErr)
						}
					}
					reply.OK = true
					reply.Data = toolRes
				}
			}

			if err := writeNDJSON(stdinWriter, reply); err != nil {
				killPG()
				return nil, fmt.Errorf("codemode write tool_result: %w", err)
			}

			// Resume pure-JS CPU timer after handing result back to worker.
			jsStart = time.Now()
			cpuTimer.Reset(remainingCPU)

		default:
			killPG()
			return nil, fmt.Errorf("%w: unknown frame type %q", ErrWorkerProtocol, msg.Type)
		}
	}
}

func waitClean(waitFn func() error, timeout time.Duration) bool {
	done := make(chan struct{})
	go func() {
		_ = waitFn()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}

type limitedBuffer struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	limit int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	origLen := len(p)
	if l.buf.Len() >= l.limit {
		return origLen, nil
	}
	rem := l.limit - l.buf.Len()
	if len(p) > rem {
		p = p[:rem]
	}
	_, err := l.buf.Write(p)
	if err != nil {
		return 0, err
	}
	return origLen, nil
}

func (l *limitedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}
