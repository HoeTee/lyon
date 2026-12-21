package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/middleware"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func (b *Brain) execSwarmSpawn(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
	var a struct {
		Tasks []struct {
			Role     string `json:"role"`
			Prompt   string `json:"prompt"`
			ReadOnly bool   `json:"read_only"`
		} `json:"tasks"`
		Workspace string `json:"workspace"`
	}
	if err := json.Unmarshal(req.ArgsJSON, &a); err != nil || len(a.Tasks) == 0 {
		return &middleware.ToolResp{IsError: true, ErrorCode: "INVALID_ARGS", Output: "INVALID_ARGS: tasks array is required"}, nil
	}

	activeCount, err := b.Repo.CountActiveSwarmWorkers(ctx, req.SessionID)
	if err != nil {
		return nil, err
	}
	if activeCount+len(a.Tasks) > maxActiveSwarmWorkersPerSession {
		return &middleware.ToolResp{
			IsError:   true,
			ErrorCode: "QUOTA_EXCEEDED",
			Output:    fmt.Sprintf("QUOTA_EXCEEDED: max_active_swarm_workers (%d) exceeded (active=%d requested=%d)", maxActiveSwarmWorkersPerSession, activeCount, len(a.Tasks)),
		}, nil
	}

	tc := getToolExecCtx(ctx)
	ownerBotID := ""
	ownerSlug := "bot"
	if tc != nil && tc.bot != nil {
		ownerBotID = tc.bot.BotID
		ownerSlug = tc.bot.Slug
	} else if tc != nil && tc.thread != nil {
		ownerBotID = tc.thread.OwnerBotID
	}

	ws, err := b.resolveWorkspaceForArgs(ctx, req.UserID, req.SessionID, req.ArgsJSON)
	if err != nil && !errors.Is(err, seams.ErrNotFound) && !errors.Is(err, seams.ErrWorkspaceOffline) {
		return nil, err
	}
	if ws == nil {
		for _, task := range a.Tasks {
			if !task.ReadOnly {
				return workspaceOfflineResponse(), nil
			}
		}
	}
	jobID := "job_" + uuid.NewString()[:12]
	now := time.Now().UTC()
	if err := b.Repo.CreateSwarmJob(ctx, seams.SwarmJob{
		JobID:          jobID,
		UserID:         req.UserID,
		SessionID:      req.SessionID,
		ParentThreadID: req.ThreadID,
		ParentTurnID:   req.TurnID,
		Status:         "RUNNING",
		CreatedAt:      now,
	}); err != nil {
		return nil, err
	}

	type spawnedWorkerInfo struct {
		WorkerID  string `json:"worker_id"`
		ThreadID  string `json:"thread_id"`
		Role      string `json:"role"`
		MountMode string `json:"mount_mode"`
		ReadOnly  bool   `json:"read_only"`
	}
	spawned := make([]spawnedWorkerInfo, 0, len(a.Tasks))

	for idx, task := range a.Tasks {
		workerID := "wrk_" + uuid.NewString()[:12]
		workerThreadID := "thr_w_" + uuid.NewString()[:12]

		mountID := ""
		mountMode := "BORROWED_RO"
		worktreeRel := ""
		readOnly := task.ReadOnly

		if ws != nil {
			if !task.ReadOnly && b.ExecHost != nil {
				// Serialize git worktree creation under "__git_meta__".
				lockKey := ws.WorkspaceID + ":" + middleware.GitMetaLockKey
				release, lErr := b.mutationQueue.Acquire(ctx, lockKey)
				if lErr != nil {
					return nil, lErr
				}
				var epoch int64
				if req.LeaseGuard != nil {
					epoch = req.LeaseGuard.LeaseEpoch
				}
				wtRes, wtErr := b.ExecHost.Call(ctx, ws.WorkspaceID, &handsv1.HostFrame{
					StepID:      fmt.Sprintf("%s:wt:%d", req.StepID, idx),
					ThreadID:    req.ThreadID,
					LeaseEpoch:  epoch,
					WorkspaceID: ws.WorkspaceID,
					Worktree: &handsv1.WorktreeReq{
						Op:         handsv1.WorktreeOpCreate,
						WorktreeID: workerID,
					},
				})
				release()

				if wtErr == nil && wtRes != nil && wtRes.ErrorCode == "" && wtRes.Status != "FAILED" {
					mountMode = "BORROWED_WORKTREE"
					worktreeRel = ".worktrees/" + workerID
					readOnly = false
				} else if isNotGitRepo(wtRes, wtErr) {
					// Automatic downgrade to read-only mount for non-git workspaces.
					mountMode = "BORROWED_RO"
					worktreeRel = ""
					readOnly = true
				} else {
					// Fallback safely to BORROWED_RO on worktree failure rather than corrupting main dir.
					errCode := ""
					errMsg := ""
					if wtRes != nil {
						errCode = wtRes.ErrorCode
						errMsg = wtRes.ErrorMessage
					}
					b.Logger.WarnContext(ctx, "swarm worktree create failed; downgrading to BORROWED_RO",
						"workspace_id", ws.WorkspaceID, "worker_id", workerID, "err", wtErr, "code", errCode, "msg", errMsg)
					mountMode = "BORROWED_RO"
					worktreeRel = ""
					readOnly = true
				}
			}
		}

		readyAt := now
		workerThread := seams.Thread{
			ThreadID:        workerThreadID,
			UserID:          req.UserID,
			SessionID:       req.SessionID,
			ParentThreadID:  req.ThreadID,
			AgentName:       task.Role,
			Kind:            "SWARM_WORKER",
			LifecycleStatus: string(LifecycleActive),
			OwnerBotID:      ownerBotID,
			ParentStepID:    req.StepID,
			NextReadyAt:     &readyAt,
			CreatedAt:       now,
		}
		worker := seams.SwarmWorker{
			WorkerID:  workerID,
			JobID:     jobID,
			UserID:    req.UserID,
			ThreadID:  workerThreadID,
			RoleDesc:  task.Role,
			Status:    "QUEUED",
			UpdatedAt: now,
		}
		// Persist worker thread & swarm_worker BEFORE workspace_mounts so PG FK constraints
		// (workspace_mounts.thread_id -> threads, swarm_workers.mount_id -> workspace_mounts) are satisfied.
		if err := b.Repo.CreateSwarmWorker(ctx, worker, workerThread); err != nil {
			return nil, err
		}

		if ws != nil {
			mountID = "mnt_" + uuid.NewString()[:12]
			if err := b.Repo.CreateWorkspaceMount(ctx, seams.WorkspaceMount{
				MountID:         mountID,
				UserID:          req.UserID,
				WorkspaceID:     ws.WorkspaceID,
				ThreadID:        workerThreadID,
				Alias:           "default",
				MountMode:       mountMode,
				WorktreeRelPath: worktreeRel,
				Status:          "ACTIVE",
				CreatedAt:       now,
			}); err != nil {
				return nil, err
			}
			worker.MountID = mountID
			if err := b.Repo.UpdateSwarmWorker(ctx, worker); err != nil {
				return nil, err
			}
		}

		if ws == nil {
			mountMode = ""
		}
		if err := b.appendWorkerProgress(ctx, req.LeaseGuard, req.UserID, req.ThreadID, req.TurnID, worker); err != nil {
			return nil, err
		}
		wrappedPrompt := WrapProvenance("bot:"+ownerSlug, "swarm_task", "INFORMATION_ONLY", task.Prompt)
		payload, _ := json.Marshal(map[string]any{
			"content":   wrappedPrompt,
			"job_id":    jobID,
			"worker_id": workerID,
			"role":      task.Role,
		})
		_, _, err := b.Repo.EnqueueControl(ctx, seams.ControlInboxItem{
			UserID:     req.UserID,
			ThreadID:   workerThreadID,
			RequestID:  "swarm_start:" + workerID,
			Kind:       "SUBMIT",
			SenderKind: "BOT",
			SenderID:   ownerBotID,
			Payload:    payload,
			Status:     "PENDING",
			CreatedAt:  now,
		})
		if err != nil {
			return nil, err
		}

		spawned = append(spawned, spawnedWorkerInfo{
			WorkerID:  workerID,
			ThreadID:  workerThreadID,
			Role:      task.Role,
			MountMode: mountMode,
			ReadOnly:  readOnly,
		})
	}

	feedPayload, _ := json.Marshal(map[string]any{
		"job_id":  jobID,
		"status":  "RUNNING",
		"workers": spawned,
	})
	_, _ = b.Repo.AppendSessionFeed(ctx, req.UserID, req.SessionID, "swarm.updated", feedPayload)
	b.triggerPoll()

	out, _ := json.Marshal(map[string]any{
		"job_id":  jobID,
		"workers": spawned,
	})
	return &middleware.ToolResp{Output: string(out), Data: out}, nil
}

func isNotGitRepo(res *seams.DaemonResult, err error) bool {
	if res != nil && (strings.EqualFold(res.ErrorCode, "NOT_GIT_REPO") || strings.Contains(strings.ToUpper(res.ErrorMessage), "NOT_GIT_REPO")) {
		return true
	}
	if err != nil && strings.Contains(strings.ToUpper(err.Error()), "NOT_GIT_REPO") {
		return true
	}
	return false
}

func (b *Brain) execSwarmWait(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
	var a struct {
		JobID   string `json:"job_id"`
		WaitAll *bool  `json:"wait_all"`
	}
	_ = json.Unmarshal(req.ArgsJSON, &a)
	waitAll := true
	if a.WaitAll != nil {
		waitAll = *a.WaitAll
	}

	workers, allTerm, anyTerm, err := CheckJobTerminal(ctx, b.Repo, a.JobID)
	if err != nil {
		return &middleware.ToolResp{IsError: true, ErrorCode: "SWARM_NOT_FOUND", Output: err.Error()}, nil
	}

	ready := allTerm
	if !waitAll {
		ready = anyTerm
	}
	if ready {
		// Consume any already-delivered SWARM completion inbox items for this job so they
		// do not trigger a redundant follow-up turn after swarm_wait already returned them.
		if items, lErr := b.Repo.ListPendingInbox(ctx, req.ThreadID, 50); lErr == nil {
			for _, it := range items {
				if p, ok := ParseSwarmDonePayload(it); ok && p.JobID == a.JobID {
					_ = b.Repo.MarkInboxStatus(ctx, req.LeaseGuard, it.ID, "CONSUMED", nil)
				}
			}
		}
		summary := FormatSwarmBatchSummary(a.JobID, workers)
		data, _ := json.Marshal(map[string]any{
			"job_id":  a.JobID,
			"workers": workers,
			"summary": summary,
		})
		return &middleware.ToolResp{Output: summary, Data: data}, nil
	}

	// Park parent turn in WAITING (zero Brain memory while waiting).
	tc := getToolExecCtx(ctx)
	toolCallID := ""
	if tc != nil {
		toolCallID = tc.toolCallID
	}
	metaBytes, _ := json.Marshal(parkedStepMeta{
		Kind:         "SWARM_WAIT",
		ToolCallID:   toolCallID,
		ToolName:     "swarm_wait",
		WaitingJobID: a.JobID,
		WaitAll:      waitAll,
	})
	if st, err := b.Repo.GetToolStep(ctx, req.StepID); err == nil && st != nil {
		st.ResultJSON = metaBytes
		st.UpdatedAt = time.Now().UTC()
		_ = b.Repo.UpdateToolStep(ctx, req.LeaseGuard, *st)
	}
	return nil, seams.ErrParked
}

func (b *Brain) execSwarmCancel(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
	var a struct {
		JobID    string `json:"job_id"`
		WorkerID string `json:"worker_id"`
		Reason   string `json:"reason"`
	}
	_ = json.Unmarshal(req.ArgsJSON, &a)
	if a.JobID == "" && a.WorkerID == "" {
		return &middleware.ToolResp{IsError: true, ErrorCode: "INVALID_ARGS", Output: "INVALID_ARGS: job_id or worker_id is required"}, nil
	}

	var targets []seams.SwarmWorker
	if a.WorkerID != "" {
		w, err := b.Repo.GetSwarmWorker(ctx, a.WorkerID)
		if err != nil {
			return &middleware.ToolResp{IsError: true, ErrorCode: "SWARM_NOT_FOUND", Output: err.Error()}, nil
		}
		targets = append(targets, *w)
		if a.JobID == "" {
			a.JobID = w.JobID
		}
	} else {
		list, err := b.Repo.ListSwarmWorkersByJob(ctx, a.JobID)
		if err != nil {
			return &middleware.ToolResp{IsError: true, ErrorCode: "SWARM_NOT_FOUND", Output: err.Error()}, nil
		}
		targets = list
	}

	type cancelResult struct {
		WorkerID  string `json:"worker_id"`
		ThreadID  string `json:"thread_id"`
		Lifecycle string `json:"lifecycle"`
	}
	results := make([]cancelResult, 0, len(targets))
	for i := range targets {
		w := targets[i]
		life, _ := b.cancelSingleSwarmWorker(ctx, &w, a.Reason)
		results = append(results, cancelResult{
			WorkerID:  w.WorkerID,
			ThreadID:  w.ThreadID,
			Lifecycle: string(life),
		})
	}

	if a.JobID != "" {
		workers, allTerm, _, err := CheckJobTerminal(ctx, b.Repo, a.JobID)
		if err == nil && allTerm {
			_ = b.Repo.UpdateSwarmJobStatus(ctx, a.JobID, computeSwarmJobStatus(workers))
		}
	}

	feedPayload, _ := json.Marshal(map[string]any{
		"job_id":    a.JobID,
		"cancelled": results,
		"reason":    a.Reason,
	})
	_, _ = b.Repo.AppendSessionFeed(ctx, req.UserID, req.SessionID, "swarm.updated", feedPayload)

	out, _ := json.Marshal(map[string]any{"cancelled": results})
	return &middleware.ToolResp{Output: string(out), Data: out}, nil
}

func (b *Brain) cancelSingleSwarmWorker(ctx context.Context, w *seams.SwarmWorker, reason string) (LifecycleStatus, error) {
	th, err := b.Repo.GetThread(ctx, w.ThreadID)
	if err != nil {
		return LifecycleRemoved, err
	}

	// 1. Transition lifecycle to REMOVING fence.
	cur := LifecycleStatus(th.LifecycleStatus)
	next, err := TransitionLifecycle(cur, EvBeginRemove, false)
	if err != nil {
		return cur, err
	}
	_ = b.Repo.SetThreadLifecycle(ctx, w.ThreadID, string(next))

	// 2. Cancel active run & kill PGID via ExecHost.Cancel.
	_, hadActive := b.ActiveRuns.CancelThread(ctx, w.ThreadID)
	if !hadActive && b.ExecHost != nil {
		if sess, sErr := b.Repo.GetSession(ctx, th.UserID, th.SessionID); sErr == nil {
			for _, wsID := range []string{sess.DefaultWorkspaceID, sess.CloudWorkspaceID} {
				if wsID != "" {
					_ = b.ExecHost.Cancel(ctx, wsID, w.ThreadID, "")
				}
			}
		}
	}

	// 3. Cancel active turn, pending interactions & open inbox items.
	if activeTurn, err := b.Repo.GetActiveTurn(ctx, w.ThreadID); err == nil && activeTurn != nil {
		_, _ = b.Repo.IncrementTurnSerialAndCancel(ctx, nil, w.ThreadID, activeTurn.TurnID)
	}
	_ = b.Repo.CancelPendingInteractionsForThread(ctx, w.ThreadID)
	_ = b.Repo.CancelOpenInboxItemsForThread(ctx, w.ThreadID)

	// 4. Mark worker CANCELLED if not already terminal.
	if !isWorkerTerminal(w.Status) {
		w.Status = "CANCELLED"
		if reason != "" {
			w.SummaryText = "cancelled: " + reason
		}
		_ = b.Repo.UpdateSwarmWorker(ctx, *w)
	}

	// 5. Evaluate UNKNOWN steps -> QUARANTINED_UNKNOWN or ARCHIVING -> REMOVED.
	unkCount, _ := b.Repo.CountUnknownStepsForThread(ctx, w.ThreadID)
	evalState, err := TransitionLifecycle(next, EvEvaluateUnknown, unkCount > 0)
	if err != nil {
		return next, err
	}
	_ = b.Repo.SetThreadLifecycle(ctx, w.ThreadID, string(evalState))
	if evalState == LifecycleQuarantinedUnknown {
		return LifecycleQuarantinedUnknown, nil
	}

	b.discardThreadMounts(ctx, th)
	finalState, err := TransitionLifecycle(evalState, EvArchiveComplete, false)
	if err != nil {
		return evalState, err
	}
	_ = b.Repo.SetThreadLifecycle(ctx, w.ThreadID, string(finalState))
	return finalState, nil
}
