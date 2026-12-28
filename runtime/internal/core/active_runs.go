package core

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/king-ly01/lyon-core/internal/seams"
)

// ActiveRun tracks a live per-thread execution inside a Brain process (L1 volatile state).
// Losing this map on pod crash has zero correctness impact because PG holds authoritative state.
type ActiveRun struct {
	desktopObserved atomic.Pointer[desktopObservation]
	screenshot      atomic.Pointer[string]
	ThreadID        string
	TurnID          string
	RunID           string
	LeaseEpoch      int64
	Serial          int64              // aligned with PG turns.serial; monotonic on cancel/retry
	Cancel          context.CancelFunc // cancels LLM SSE stream & tool waits in milliseconds
	InFlight        sync.Map           // step_id (string) -> workspace_id (string)
}

// ActiveRunRegistry is the process-local L1 registry of active runs, providing
// millisecond cancellation, Priority-0 workspace PGID kills, and serial/epoch callback guards.
type ActiveRunRegistry struct {
	mu       sync.RWMutex
	runs     map[string]*ActiveRun // key = thread_id
	execHost seams.ExecHost
}

// NewActiveRunRegistry creates an ActiveRunRegistry bound to an optional ExecHost
// used to dispatch Priority-0 cancellation frames for in-flight workspace steps.
func NewActiveRunRegistry(execHost seams.ExecHost) *ActiveRunRegistry {
	return &ActiveRunRegistry{
		runs:     make(map[string]*ActiveRun),
		execHost: execHost,
	}
}

// Register records an active run for its thread.
func (r *ActiveRunRegistry) Register(run *ActiveRun) {
	if run == nil || run.ThreadID == "" {
		return
	}
	r.mu.Lock()
	r.runs[run.ThreadID] = run
	r.mu.Unlock()
}

// Unregister removes the active run for threadID if its RunID matches (or runID is empty).
func (r *ActiveRunRegistry) Unregister(threadID, runID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cur, ok := r.runs[threadID]
	if !ok {
		return
	}
	if runID == "" || cur.RunID == runID {
		delete(r.runs, threadID)
	}
}

// Get returns the active run for threadID if present.
func (r *ActiveRunRegistry) Get(threadID string) (*ActiveRun, bool) {
	r.mu.RLock()
	run, ok := r.runs[threadID]
	r.mu.RUnlock()
	return run, ok
}

// Count returns the number of currently active runs on this Brain node.
func (r *ActiveRunRegistry) Count() int {
	r.mu.RLock()
	n := len(r.runs)
	r.mu.RUnlock()
	return n
}

// Snapshot returns a slice of all currently registered active runs.
func (r *ActiveRunRegistry) Snapshot() []*ActiveRun {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]*ActiveRun, 0, len(r.runs))
	for _, run := range r.runs {
		out = append(out, run)
	}
	return out
}

// CancelThread cancels run.Cancel() in milliseconds and sends Priority-0
// ExecHost.Cancel(workspaceID, threadID, stepID) for every in-flight step.
func (r *ActiveRunRegistry) CancelThread(ctx context.Context, threadID string) (*ActiveRun, bool) {
	return r.cancelRun(ctx, threadID, "")
}

func (r *ActiveRunRegistry) cancelRun(ctx context.Context, threadID, turnID string) (*ActiveRun, bool) {
	r.mu.RLock()
	run, ok := r.runs[threadID]
	execHost := r.execHost
	r.mu.RUnlock()
	if !ok || run == nil || (turnID != "" && run.TurnID != turnID) {
		return nil, false
	}

	// Cancelling the context unblocks tool calls, whose deferred cleanup
	// removes their IDs before the remote cancellation can be sent.
	steps := make(map[string]string)
	if execHost != nil {
		run.InFlight.Range(func(key, val any) bool {
			stepID, _ := key.(string)
			workspaceID, _ := val.(string)
			if workspaceID != "" {
				steps[stepID] = workspaceID
			}
			return true
		})
	}
	if run.Cancel != nil {
		run.Cancel()
	}
	for stepID, workspaceID := range steps {
		_ = execHost.Cancel(ctx, workspaceID, threadID, stepID)
	}

	return run, true
}

// VerifySerial checks that an incoming async callback still belongs to the
// active turn serial and lease epoch for threadID, preventing stale callbacks
// from contaminating a new turn or fenced run.
func (r *ActiveRunRegistry) VerifySerial(threadID string, serial, leaseEpoch int64) bool {
	r.mu.RLock()
	run, ok := r.runs[threadID]
	r.mu.RUnlock()
	if !ok || run == nil {
		return false
	}
	return run.Serial == serial && run.LeaseEpoch == leaseEpoch
}
