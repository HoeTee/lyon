package bootstrap

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/king-ly01/lyon-core/internal/seams"
)

// IdleWorkspaceReaper periodically hibernates idle cloud workspaces that exceed
// IdleTTL and have no active or leased turns.
type IdleWorkspaceReaper struct {
	store    seams.IdleCloudWorkspaceStore
	prov     seams.WorkspaceProvisioner
	idleTTL  time.Duration
	interval time.Duration
	batch    int
	logger   *slog.Logger

	mu    sync.RWMutex
	nowFn func() time.Time
}

// NewIdleWorkspaceReaper constructs a periodic reaper for idle cloud workspaces.
func NewIdleWorkspaceReaper(
	store seams.IdleCloudWorkspaceStore,
	prov seams.WorkspaceProvisioner,
	idleTTL time.Duration,
	interval time.Duration,
	logger *slog.Logger,
) *IdleWorkspaceReaper {
	if interval <= 0 {
		interval = time.Minute
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &IdleWorkspaceReaper{
		store:    store,
		prov:     prov,
		idleTTL:  idleTTL,
		interval: interval,
		batch:    50,
		logger:   logger,
		nowFn:    time.Now,
	}
}

// SetClock overrides the internal clock (used for deterministic unit testing).
func (r *IdleWorkspaceReaper) SetClock(fn func() time.Time) {
	r.mu.Lock()
	r.nowFn = fn
	r.mu.Unlock()
}

func (r *IdleWorkspaceReaper) now() time.Time {
	r.mu.RLock()
	fn := r.nowFn
	r.mu.RUnlock()
	if fn != nil {
		return fn()
	}
	return time.Now()
}

// ReapOnce queries idle cloud workspaces beyond IdleTTL and invokes Provisioner.Hibernate
// on each one, marking successfully hibernated workspaces as SLEEPING.
func (r *IdleWorkspaceReaper) ReapOnce(ctx context.Context) (int, error) {
	if r == nil || r.store == nil || r.prov == nil || r.idleTTL <= 0 {
		return 0, nil
	}
	cutoff := r.now().Add(-r.idleTTL)
	candidates, err := r.store.ListIdleCloudWorkspaces(ctx, cutoff, r.batch)
	if err != nil {
		return 0, err
	}
	hibernated := 0
	for _, ws := range candidates {
		if ctx.Err() != nil {
			return hibernated, ctx.Err()
		}
		if err := r.prov.Hibernate(ctx, ws.WorkspaceID); err != nil {
			r.logger.Warn("idle cloud workspace hibernate failed", "workspace_id", ws.WorkspaceID, "err", err)
			continue
		}
		if err := r.store.UpdateWorkspaceStatus(ctx, ws.WorkspaceID, "SLEEPING"); err != nil {
			r.logger.Warn("idle cloud workspace status update failed", "workspace_id", ws.WorkspaceID, "err", err)
			continue
		}
		if uc, ucErr := r.store.GetUserComputer(ctx, ws.UserID); ucErr == nil && uc != nil && uc.CloudWorkspaceID == ws.WorkspaceID {
			if err := r.store.UpsertUserComputer(ctx, seams.UserComputer{
				UserID:           ws.UserID,
				CloudWorkspaceID: ws.WorkspaceID,
				State:            "SLEEPING",
			}); err != nil {
				r.logger.Warn("idle cloud workspace user_computers state sync failed", "workspace_id", ws.WorkspaceID, "user_id", ws.UserID, "err", err)
			}
		}
		hibernated++
		r.logger.Info("hibernated idle cloud workspace", "workspace_id", ws.WorkspaceID, "user_id", ws.UserID, "idle_ttl", r.idleTTL.String())
	}
	return hibernated, nil
}

// Run executes ReapOnce periodically until ctx is cancelled.
func (r *IdleWorkspaceReaper) Run(ctx context.Context) {
	if r == nil || r.idleTTL <= 0 {
		return
	}
	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := r.ReapOnce(ctx); err != nil && ctx.Err() == nil {
				r.logger.Warn("idle workspace reaper sweep failed", "err", err)
			}
		}
	}
}
