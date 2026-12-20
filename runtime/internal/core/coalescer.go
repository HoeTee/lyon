package core

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/king-ly01/lyon-core/internal/seams"
)

// SwarmDonePayload is the structured payload written into parent control_inbox
// on worker termination (request_id = "swarm_done:<workerID>").
type SwarmDonePayload struct {
	JobID          string `json:"job_id"`
	WorkerID       string `json:"worker_id"`
	ThreadID       string `json:"thread_id,omitempty"`
	RoleDesc       string `json:"role_desc,omitempty"`
	Status         string `json:"status"`
	SummaryText    string `json:"summary_text,omitempty"`
	DiffArtifactID string `json:"diff_artifact_id,omitempty"`
}

func (b *Brain) appendWorkerProgress(ctx context.Context, guard *seams.LeaseGuard, userID, parentID, turnID string, worker seams.SwarmWorker) error {
	payload, err := json.Marshal(SwarmDonePayload{
		JobID: worker.JobID, WorkerID: worker.WorkerID, ThreadID: worker.ThreadID, RoleDesc: worker.RoleDesc,
		Status: worker.Status, SummaryText: worker.SummaryText, DiffArtifactID: worker.DiffArtifactID,
	})
	if err != nil {
		return err
	}
	_, err = b.Repo.AppendThreadEvent(ctx, guard, seams.ThreadEvent{
		ThreadID: parentID, TurnID: turnID, UserID: userID,
		Kind: "swarm.worker.updated", Status: "COMMITTED", Payload: payload,
	})
	return err
}

// IsProtocolFrame reports whether a control_inbox item is a pure runtime protocol
// frame (ACK, NACK, REPLY_SKIP, STATE_EVENT) that must be digested in Go with ZERO LLM calls.
func IsProtocolFrame(item seams.ControlInboxItem) (string, bool) {
	switch strings.ToUpper(strings.TrimSpace(item.Kind)) {
	case "ACK", "NACK", "REPLY_SKIP", "STATE_EVENT":
		return strings.ToUpper(strings.TrimSpace(item.Kind)), true
	}
	if item.Kind == "SYSTEM_EVENT" || item.Kind == "BOT_MESSAGE" {
		var hdr struct {
			FrameType string `json:"frame_type"`
			Protocol  string `json:"protocol"`
			Type      string `json:"type"`
		}
		if len(item.Payload) > 0 && json.Unmarshal(item.Payload, &hdr) == nil {
			for _, cand := range []string{hdr.FrameType, hdr.Protocol, hdr.Type} {
				switch strings.ToUpper(strings.TrimSpace(cand)) {
				case "ACK", "NACK", "REPLY_SKIP", "STATE_EVENT":
					return strings.ToUpper(strings.TrimSpace(cand)), true
				}
			}
		}
	}
	return "", false
}

// IsCompactCommand reports whether a SYSTEM_EVENT requests manual history compaction.
func IsCompactCommand(item seams.ControlInboxItem) bool {
	if item.Kind != "SYSTEM_EVENT" || len(item.Payload) == 0 {
		return false
	}
	var hdr struct {
		Action string `json:"action"`
		Type   string `json:"type"`
	}
	if json.Unmarshal(item.Payload, &hdr) != nil {
		return false
	}
	return strings.EqualFold(hdr.Action, "compact") || strings.EqualFold(hdr.Type, "compact")
}

// SwarmBatchCoalescer coalesces multiple SWARM completion SYSTEM_EVENTs for the
// same (parentThreadID, jobID) within a 250-500ms window so the parent bot is
// woken at most once for a burst of finishing workers (Invariant I2).
type SwarmBatchCoalescer struct {
	window time.Duration
	onWake func(threadID string)

	mu      sync.Mutex
	batches map[string]*coalesceBatch // key = parentThreadID + "\x00" + jobID
	closed  bool
}

type coalesceBatch struct {
	threadID string
	jobID    string
	deadline time.Time
	ready    bool
	timer    *time.Timer
}

// NewSwarmBatchCoalescer creates a coalescer with the given batch window (default 300ms).
func NewSwarmBatchCoalescer(window time.Duration, onWake func(threadID string)) *SwarmBatchCoalescer {
	if window <= 0 {
		window = 300 * time.Millisecond
	}
	return &SwarmBatchCoalescer{
		window:  window,
		onWake:  onWake,
		batches: make(map[string]*coalesceBatch),
	}
}

func coalesceKey(threadID, jobID string) string {
	return threadID + "\x00" + jobID
}

// ShouldDefer checks whether a parent thread waking on SWARM completion events for jobID
// should wait until the coalesce window elapses (when other workers in the job are still running).
// If allWorkersTerminal is true, it marks the batch ready immediately and returns (false, zero).
// If deferring, it schedules a wakeup timer and returns (true, deadline).
func (c *SwarmBatchCoalescer) ShouldDefer(threadID, jobID string, allWorkersTerminal bool) (bool, time.Time) {
	if jobID == "" {
		return false, time.Time{}
	}
	key := coalesceKey(threadID, jobID)
	now := time.Now().UTC()

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return false, time.Time{}
	}

	b, exists := c.batches[key]
	if allWorkersTerminal {
		if exists && b.timer != nil {
			b.timer.Stop()
		}
		delete(c.batches, key)
		return false, time.Time{}
	}

	if exists {
		if b.ready || !now.Before(b.deadline) {
			if b.timer != nil {
				b.timer.Stop()
			}
			delete(c.batches, key)
			return false, time.Time{}
		}
		return true, b.deadline
	}

	deadline := now.Add(c.window)
	batch := &coalesceBatch{
		threadID: threadID,
		jobID:    jobID,
		deadline: deadline,
	}
	batch.timer = time.AfterFunc(c.window, func() {
		c.fire(key, threadID)
	})
	c.batches[key] = batch
	return true, deadline
}

func (c *SwarmBatchCoalescer) fire(key, threadID string) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	if b, ok := c.batches[key]; ok {
		b.ready = true
	}
	cb := c.onWake
	c.mu.Unlock()

	if cb != nil {
		cb(threadID)
	}
}

// Stop cancels all pending timers cleanly on Brain shutdown.
func (c *SwarmBatchCoalescer) Stop() {
	c.mu.Lock()
	c.closed = true
	for k, b := range c.batches {
		if b.timer != nil {
			b.timer.Stop()
		}
		delete(c.batches, k)
	}
	c.mu.Unlock()
}

// FormatSwarmBatchSummary builds a single provenance-wrapped summary from completed workers.
func FormatSwarmBatchSummary(jobID string, workers []seams.SwarmWorker) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Swarm job %s report (%d worker(s)):\n", jobID, len(workers))
	for _, w := range workers {
		line := fmt.Sprintf("- worker=%s role=%s status=%s", w.WorkerID, w.RoleDesc, w.Status)
		if w.OutcomeCode != "" {
			line += fmt.Sprintf(" outcome=%s", w.OutcomeCode)
		}
		if w.DiffArtifactID != "" {
			line += fmt.Sprintf(" diff_artifact_id=%s", w.DiffArtifactID)
		}
		if w.ReportArtifactID != "" {
			line += fmt.Sprintf(" report_artifact_id=%s", w.ReportArtifactID)
		}
		if strings.TrimSpace(w.SummaryText) != "" {
			line += fmt.Sprintf("\n  summary: %s", strings.TrimSpace(w.SummaryText))
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return WrapProvenance("swarm:"+jobID, "swarm_batch_report", "INFORMATION_ONLY", strings.TrimSpace(b.String()))
}

// ParseSwarmDonePayload extracts SwarmDonePayload from a SWARM SYSTEM_EVENT inbox item.
func ParseSwarmDonePayload(item seams.ControlInboxItem) (SwarmDonePayload, bool) {
	if item.Kind != "SYSTEM_EVENT" || item.SenderKind != "SWARM" {
		return SwarmDonePayload{}, false
	}
	var p SwarmDonePayload
	if err := json.Unmarshal(item.Payload, &p); err != nil {
		return SwarmDonePayload{}, false
	}
	if p.WorkerID == "" {
		p.WorkerID = item.SenderID
	}
	return p, true
}

// CheckJobTerminal inspects workers for jobID and reports whether all workers or any worker
// have reached terminal status.
func CheckJobTerminal(ctx context.Context, repo seams.Repository, jobID string) (workers []seams.SwarmWorker, allTerminal bool, anyTerminal bool, err error) {
	workers, err = repo.ListSwarmWorkersByJob(ctx, jobID)
	if err != nil {
		return nil, false, false, err
	}
	if len(workers) == 0 {
		return workers, true, false, nil
	}
	allTerminal = true
	for _, w := range workers {
		if isWorkerTerminal(w.Status) {
			anyTerminal = true
		} else {
			allTerminal = false
		}
	}
	return workers, allTerminal, anyTerminal, nil
}

func isWorkerTerminal(status string) bool {
	return status == "SUCCEEDED" || status == "FAILED" || status == "CANCELLED" || status == "TIMED_OUT"
}
