package core

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/king-ly01/lyon-core/internal/seams"
)

const (
	maxUnknownProbes = 8
	reconcileBatch   = 50
)

// runUnknownReconciler is Goroutine #4: periodically scans tool_steps(UNKNOWN)
// with unknown_probes < 8 and queries ExecHost.QueryStep to settle or escalate them.
func (b *Brain) runUnknownReconciler(ctx context.Context) {
	defer b.wg.Done()
	ticker := time.NewTicker(b.cfg.ReconcileInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_ = b.ReconcileOnce(ctx)
		}
	}
}

// ReconcileOnce runs a single pass of the UnknownReconciler over all due UNKNOWN steps.
// Exported for deterministic unit and invariant testing.
func (b *Brain) ReconcileOnce(ctx context.Context) error {
	if b.Repo == nil {
		return nil
	}
	now := time.Now().UTC()
	steps, err := b.Repo.ListUnknownStepsDue(ctx, now, maxUnknownProbes, reconcileBatch)
	if err != nil {
		return err
	}
	for _, st := range steps {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := b.reconcileStep(ctx, st, now); err != nil && b.Logger != nil {
			b.Logger.WarnContext(ctx, "unknown reconciler step error",
				"step_id", st.StepID, "thread_id", st.ThreadID, "error", err.Error())
		}
	}
	b.sweepExpiredBotDispatches(ctx, now)
	return nil
}

func (b *Brain) reconcileStep(ctx context.Context, st seams.ToolStep, now time.Time) error {
	th, err := b.Repo.GetThread(ctx, st.ThreadID)
	if err != nil {
		return err
	}

	var probe *seams.StepProbeResult
	var probeErr error
	if b.ExecHost != nil && st.WorkspaceID != "" {
		probe, probeErr = b.ExecHost.QueryStep(ctx, st.WorkspaceID, st.ThreadID, th.LeaseEpoch, st.StepID)
	} else {
		probeErr = seams.ErrWorkspaceOffline
	}

	if probeErr == nil && probe != nil {
		switch probe.Status {
		case "COMPLETED", "FAILED", "CANCELLED":
			st.Status = probe.Status
			st.OutputOffset = int64(probe.OutputOffset)
			if probe.RemoteHandle != "" {
				st.RemoteHandle = probe.RemoteHandle
			}
			if probe.ArtifactID != "" {
				st.ArtifactID = probe.ArtifactID
			}
			if len(probe.PayloadJSON) > 0 {
				st.ResultJSON = probe.PayloadJSON
				if st.ResultSummary == "" {
					st.ResultSummary = string(probe.PayloadJSON)
				}
			}
			st.NextProbeAt = nil
			st.UpdatedAt = now
			if err := b.Repo.UpdateToolStep(ctx, nil, st); err != nil {
				return err
			}
			return b.handleUnknownResolved(ctx, th)

		case "RUNNING":
			st.OutputOffset = int64(probe.OutputOffset)
			if probe.RemoteHandle != "" {
				st.RemoteHandle = probe.RemoteHandle
			}
			next := now.Add(b.probeBackoff(st.UnknownProbes))
			st.NextProbeAt = &next
			st.UpdatedAt = now
			return b.Repo.UpdateToolStep(ctx, nil, st)
		}
	}

	// Probe failed or returned NOT_FOUND / unconfirmed: increment probe counter.
	st.UnknownProbes++
	st.UpdatedAt = now
	if st.UnknownProbes >= maxUnknownProbes {
		st.NextProbeAt = nil
		if err := b.Repo.UpdateToolStep(ctx, nil, st); err != nil {
			return err
		}
		return b.openUnknownReconcileInbox(ctx, th, st)
	}

	next := now.Add(b.probeBackoff(st.UnknownProbes))
	st.NextProbeAt = &next
	return b.Repo.UpdateToolStep(ctx, nil, st)
}

func (b *Brain) probeBackoff(probes int) time.Duration {
	base := b.cfg.ReconcileInterval
	if base <= 0 {
		base = time.Second
	}
	// Keep fast test intervals snappy while backing off in production.
	if base < 200*time.Millisecond {
		return base
	}
	shift := probes
	if shift > 4 {
		shift = 4
	}
	d := base << shift
	if d > 30*time.Second {
		return 30 * time.Second
	}
	return d
}

func (b *Brain) openUnknownReconcileInbox(ctx context.Context, th *seams.Thread, st seams.ToolStep) error {
	botID := th.OwnerBotID
	if bot, err := b.Repo.GetBotByThread(ctx, th.ThreadID); err == nil && bot != nil {
		botID = bot.BotID
	}
	payload, _ := json.Marshal(map[string]any{
		"thread_id":    st.ThreadID,
		"turn_id":      st.TurnID,
		"step_id":      st.StepID,
		"tool_name":    st.ToolName,
		"workspace_id": st.WorkspaceID,
		"probes":       st.UnknownProbes,
	})
	item, err := b.Repo.OpenUserInboxItem(ctx, seams.UserInboxItem{
		ItemID:      "inb_" + uuid.NewString()[:12],
		UserID:      th.UserID,
		SessionID:   th.SessionID,
		ThreadID:    th.ThreadID,
		BotID:       botID,
		Kind:        "UNKNOWN_RECONCILE",
		Priority:    90,
		DedupKey:    "unknown_reconcile:" + st.StepID,
		Title:       fmt.Sprintf("Manual reconciliation required for step %s (%s)", st.StepID, st.ToolName),
		PayloadJSON: payload,
		Status:      "OPEN",
		CreatedAt:   time.Now().UTC(),
	})
	if err != nil {
		return err
	}
	feedPayload, _ := json.Marshal(map[string]any{
		"item_id":   item.ItemID,
		"kind":      item.Kind,
		"thread_id": item.ThreadID,
		"step_id":   st.StepID,
	})
	_, _ = b.Repo.AppendSessionFeed(ctx, th.UserID, th.SessionID, "inbox.opened", feedPayload)
	return nil
}

func (b *Brain) handleUnknownResolved(ctx context.Context, th *seams.Thread) error {
	rem, err := b.Repo.CountUnknownStepsForThread(ctx, th.ThreadID)
	if err != nil {
		return err
	}
	if rem > 0 {
		return nil
	}

	if err := b.Repo.SetThreadBlockedUnknown(ctx, th.ThreadID, false); err != nil {
		return err
	}

	switch LifecycleStatus(th.LifecycleStatus) {
	case LifecycleQuarantinedUnknown:
		return b.advanceQuarantinedThread(ctx, th)
	case LifecycleActive:
		_ = b.Repo.MarkThreadReady(ctx, th.ThreadID, time.Now().UTC())
		b.triggerPoll()
	}
	return nil
}

func (b *Brain) advanceQuarantinedThread(ctx context.Context, th *seams.Thread) error {
	next, err := TransitionLifecycle(LifecycleQuarantinedUnknown, EvUnknownCleared, false)
	if err != nil {
		return err
	}
	if err := b.setThreadAndBotLifecycle(ctx, th, string(next)); err != nil {
		return err
	}

	// Archive / release workspace mounts now that UNKNOWN steps are settled.
	b.discardThreadMounts(ctx, th)

	final, err := TransitionLifecycle(next, EvArchiveComplete, false)
	if err != nil {
		return err
	}
	return b.setThreadAndBotLifecycle(ctx, th, string(final))
}

func (b *Brain) setThreadAndBotLifecycle(ctx context.Context, th *seams.Thread, status string) error {
	if bot, err := b.Repo.GetBotByThread(ctx, th.ThreadID); err == nil && bot != nil {
		return b.Repo.SetBotLifecycle(ctx, bot.BotID, th.ThreadID, status)
	}
	return b.Repo.SetThreadLifecycle(ctx, th.ThreadID, status)
}

func (b *Brain) discardThreadMounts(ctx context.Context, th *seams.Thread) {
	sess, err := b.Repo.GetSession(ctx, th.UserID, th.SessionID)
	if err != nil {
		return
	}
	for _, wsID := range []string{sess.DefaultWorkspaceID, sess.CloudWorkspaceID} {
		if wsID == "" {
			continue
		}
		mounts, err := b.Repo.ListActiveWorkspaceMounts(ctx, wsID)
		if err != nil {
			continue
		}
		for _, m := range mounts {
			if m.ThreadID == th.ThreadID && m.Status == "ACTIVE" {
				_ = b.Repo.UpdateWorkspaceMountStatus(ctx, th.UserID, wsID, m.MountID, "DISCARDED")
			}
		}
	}
}

// ReconcileAdmin settles an UNKNOWN step with explicit human-admin evidence,
// enforces HUMAN_ORIGIN + admin RBAC (Invariant I6), clears blocked_unknown,
// and advances QUARANTINED_UNKNOWN threads to ARCHIVING -> REMOVED (Invariant I8).
func (b *Brain) ReconcileAdmin(
	ctx context.Context,
	principal seams.Principal,
	threadID, stepID, outcome, evidence, resultSummary string,
) error {
	if principal.Origin != seams.OriginHuman || principal.Role != "admin" {
		return seams.ErrForbidden
	}
	if outcome != "COMPLETED" && outcome != "FAILED" && outcome != "CANCELLED" {
		return fmt.Errorf("%w: invalid reconcile outcome %q", seams.ErrConflict, outcome)
	}
	if err := b.Repo.ReconcileUnknownStep(ctx, threadID, stepID, outcome, principal.UserID, evidence, resultSummary); err != nil {
		return err
	}
	th, err := b.Repo.GetThread(ctx, threadID)
	if err != nil {
		return err
	}
	return b.handleUnknownResolved(ctx, th)
}

// DeleteBot executes the 5-state safe teardown FSM for a persistent Bot (spec/01 §3).
// Strictly enforces HUMAN_ORIGIN (Invariant I6) and freezes mounts/QueryStep index
// in QUARANTINED_UNKNOWN if any unsettled UNKNOWN step exists (Invariant I8).
func (b *Brain) DeleteBot(ctx context.Context, principal seams.Principal, botID string) (LifecycleStatus, error) {
	if principal.Origin != seams.OriginHuman {
		return "", seams.ErrForbidden
	}
	bot, err := b.Repo.GetBot(ctx, principal.UserID, botID)
	if err != nil {
		return "", err
	}
	th, err := b.Repo.GetThread(ctx, bot.ThreadID)
	if err != nil {
		return "", err
	}

	cur := LifecycleStatus(th.LifecycleStatus)
	next, err := TransitionLifecycle(cur, EvBeginRemove, false)
	if err != nil {
		return cur, err
	}
	if err := b.Repo.SetBotLifecycle(ctx, bot.BotID, th.ThreadID, string(next)); err != nil {
		return cur, err
	}
	if next == LifecycleRemoved {
		return next, nil
	}

	// Cancel in-flight run, active turn, pending interactions & open inbox items (no ghost approvals).
	_, _ = b.ActiveRuns.CancelThread(ctx, th.ThreadID)
	if activeTurn, err := b.Repo.GetActiveTurn(ctx, th.ThreadID); err == nil && activeTurn != nil {
		_, _ = b.Repo.IncrementTurnSerialAndCancel(ctx, nil, th.ThreadID, activeTurn.TurnID)
	}
	_ = b.Repo.CancelPendingInteractionsForThread(ctx, th.ThreadID)
	_ = b.Repo.CancelOpenInboxItemsForThread(ctx, th.ThreadID)

	// Cascade cleanup any background swarm workers owned by this bot.
	hasUnknown := false
	if threads, err := b.Repo.ListThreadsBySession(ctx, bot.SessionID); err == nil {
		for _, wth := range threads {
			if wth.Kind == "SWARM_WORKER" && wth.OwnerBotID == bot.BotID && wth.LifecycleStatus != string(LifecycleRemoved) {
				if w, wErr := b.Repo.GetSwarmWorkerByThread(ctx, wth.ThreadID); wErr == nil && w != nil {
					wLife, _ := b.cancelSingleSwarmWorker(ctx, w, "owner bot deleted")
					if wLife == LifecycleQuarantinedUnknown {
						hasUnknown = true
					}
				}
			}
		}
	}

	unkCount, err := b.Repo.CountUnknownStepsForThread(ctx, th.ThreadID)
	if err != nil {
		return next, err
	}
	if unkCount > 0 {
		hasUnknown = true
	}

	evalState, err := TransitionLifecycle(next, EvEvaluateUnknown, hasUnknown)
	if err != nil {
		return next, err
	}
	if err := b.Repo.SetBotLifecycle(ctx, bot.BotID, th.ThreadID, string(evalState)); err != nil {
		return next, err
	}

	if evalState == LifecycleQuarantinedUnknown {
		// Invariant I8: freeze container/worktree mounts and QueryStep index until reconciled!
		return LifecycleQuarantinedUnknown, nil
	}

	// Clean path: ARCHIVING -> discard mounts -> REMOVED.
	b.discardThreadMounts(ctx, th)
	finalState, err := TransitionLifecycle(evalState, EvArchiveComplete, false)
	if err != nil {
		return evalState, err
	}
	if err := b.Repo.SetBotLifecycle(ctx, bot.BotID, th.ThreadID, string(finalState)); err != nil {
		return evalState, err
	}
	return finalState, nil
}
