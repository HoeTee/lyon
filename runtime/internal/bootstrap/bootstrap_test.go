package bootstrap

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/internal/plugins/store/memory"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestDiscoverMigrations(t *testing.T) {
	t.Run("empty dir fails", func(t *testing.T) {
		dir := t.TempDir()
		if _, err := DiscoverMigrations(dir); err == nil {
			t.Fatal("expected error for empty migrations dir")
		}
	})

	t.Run("sorted NNNN_*.sql discovery includes 0010+ and ignores non-matching files", func(t *testing.T) {
		dir := t.TempDir()
		for _, name := range []string{"0010_test.sql", "0003_c.sql", "0001_a.sql", "README.md", "0002_b.sql", "helper.sql", "0001_.sql", "123_short.sql"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte("-- sql\n"), 0o644); err != nil {
				t.Fatalf("write %s: %v", name, err)
			}
		}
		got, err := DiscoverMigrations(dir)
		if err != nil {
			t.Fatalf("DiscoverMigrations: %v", err)
		}
		want := []string{"0001_a.sql", "0002_b.sql", "0003_c.sql", "0010_test.sql"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("real runtime migrations directory", func(t *testing.T) {
		got, err := DiscoverMigrations(filepath.Join("..", "..", "migrations"))
		if err != nil {
			t.Fatalf("DiscoverMigrations(real): %v", err)
		}
		if len(got) < 6 || got[0] != "0001_init.sql" {
			t.Fatalf("unexpected real migrations: %v", got)
		}
	})
}

func TestInitProvisionerBackends(t *testing.T) {
	t.Run("default k8s without cluster env returns nil cleanly", func(t *testing.T) {
		t.Setenv("PROVISIONER_BACKEND", "")
		t.Setenv("KUBERNETES_SERVICE_HOST", "")
		t.Setenv("K8S_API_SERVER", "")
		prov, err := InitProvisioner(nil)
		if err != nil || prov != nil {
			t.Fatalf("expected (nil, nil), got (%v, %v)", prov, err)
		}
	})

	t.Run("k8s backend with K8S_API_SERVER", func(t *testing.T) {
		t.Setenv("PROVISIONER_BACKEND", "k8s")
		t.Setenv("K8S_API_SERVER", "https://127.0.0.1:6443")
		prov, err := InitProvisioner(nil)
		if err != nil {
			t.Fatalf("InitProvisioner(k8s): %v", err)
		}
		if prov == nil || prov.Kind() != "k8s-pod" {
			t.Fatalf("expected k8s-pod provisioner, got %v", prov)
		}
	})

	t.Run("incus backend requires endpoint", func(t *testing.T) {
		t.Setenv("PROVISIONER_BACKEND", "incus")
		t.Setenv("INCUS_ENDPOINT", "")
		if _, err := InitProvisioner(nil); err == nil {
			t.Fatal("expected error when INCUS_ENDPOINT is empty")
		}
	})

	t.Run("incus backend wired cleanly", func(t *testing.T) {
		t.Setenv("PROVISIONER_BACKEND", "incus")
		t.Setenv("INCUS_ENDPOINT", "https://10.0.0.5:8443")
		t.Setenv("INCUS_PROJECT", "lyon")
		prov, err := InitProvisioner(nil)
		if err != nil {
			t.Fatalf("InitProvisioner(incus): %v", err)
		}
		if prov == nil || prov.Kind() != "incus" {
			t.Fatalf("expected incus provisioner, got %v", prov)
		}
	})

	t.Run("unknown backend rejected", func(t *testing.T) {
		t.Setenv("PROVISIONER_BACKEND", "nomad")
		if _, err := InitProvisioner(nil); err == nil {
			t.Fatal("expected error for unsupported provisioner backend")
		}
	})
}

type fakeProvisioner struct {
	mu         sync.Mutex
	hibernated []string
	failIDs    map[string]error
}

func (f *fakeProvisioner) Kind() string { return "fake" }
func (f *fakeProvisioner) EnsureRunning(context.Context, seams.WorkspaceSpec) (seams.WorkspaceEndpoint, error) {
	return seams.WorkspaceEndpoint{}, nil
}
func (f *fakeProvisioner) Destroy(context.Context, string) error { return nil }
func (f *fakeProvisioner) Hibernate(_ context.Context, workspaceID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err, ok := f.failIDs[workspaceID]; ok {
		return err
	}
	f.hibernated = append(f.hibernated, workspaceID)
	return nil
}

func TestIdleWorkspaceReaper(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	idleTime := now.Add(-45 * time.Minute)
	freshTime := now.Add(-5 * time.Minute)
	leaseFuture := now.Add(5 * time.Minute)

	store := memory.New()
	store.SetClock(func() time.Time { return now })

	// 1. Idle CLOUD workspace bound via user_computers with NO active turns -> MUST hibernate & sync user_computers.state=SLEEPING.
	if err := store.CreateWorkspace(ctx, seams.Workspace{
		WorkspaceID:   "ws-cloud-idle",
		UserID:        "u1",
		SessionID:     "sess-idle",
		ExecutionKind: "CLOUD",
		Provisioner:   "k8s-pod",
		Status:        "RUNNING",
		LastSeenAt:    &idleTime,
		CreatedAt:     idleTime,
	}); err != nil {
		t.Fatalf("create ws-cloud-idle: %v", err)
	}
	if err := store.UpsertUserComputer(ctx, seams.UserComputer{
		UserID:           "u1",
		CloudWorkspaceID: "ws-cloud-idle",
		State:            "RUNNING",
	}); err != nil {
		t.Fatalf("upsert u1 user_computer: %v", err)
	}

	// 2. Recently active CLOUD workspace -> MUST NOT hibernate.
	if err := store.CreateWorkspace(ctx, seams.Workspace{
		WorkspaceID:   "ws-cloud-fresh",
		UserID:        "u1",
		SessionID:     "sess-fresh",
		ExecutionKind: "CLOUD",
		Provisioner:   "k8s-pod",
		Status:        "RUNNING",
		LastSeenAt:    &freshTime,
		CreatedAt:     freshTime,
	}); err != nil {
		t.Fatalf("create ws-cloud-fresh: %v", err)
	}

	// 3. Idle LOCAL workspace -> MUST NOT hibernate.
	if err := store.CreateWorkspace(ctx, seams.Workspace{
		WorkspaceID:   "ws-local-idle",
		UserID:        "u1",
		SessionID:     "sess-local",
		ExecutionKind: "LOCAL",
		Provisioner:   "local-daemon",
		Status:        "RUNNING",
		LastSeenAt:    &idleTime,
		CreatedAt:     idleTime,
	}); err != nil {
		t.Fatalf("create ws-local-idle: %v", err)
	}

	// 4. Idle CLOUD workspace WITH an active leased/running turn -> MUST NOT hibernate.
	busyWS := seams.Workspace{
		WorkspaceID:   "ws-cloud-busy",
		UserID:        "u2",
		SessionID:     "sess-busy",
		ExecutionKind: "CLOUD",
		Provisioner:   "k8s-pod",
		Status:        "RUNNING",
		LastSeenAt:    &idleTime,
		CreatedAt:     idleTime,
	}
	if err := store.CreateSessionWithPrimaryBot(ctx, "u2",
		seams.Session{SessionID: "sess-busy", UserID: "u2", CloudWorkspaceID: "ws-cloud-busy", Status: "OPEN"},
		seams.Bot{BotID: "bot-busy", UserID: "u2", SessionID: "sess-busy", ThreadID: "th-busy", Slug: "primary", IsPrimary: true, LifecycleStatus: "ACTIVE", MainThreadID: "th-busy"},
		seams.Thread{ThreadID: "th-busy", UserID: "u2", SessionID: "sess-busy", Kind: "BOT_MAIN", LifecycleStatus: "ACTIVE", LeaseOwner: "brain-1", LeaseExpiresAt: &leaseFuture},
		&busyWS,
	); err != nil {
		t.Fatalf("create busy session/ws: %v", err)
	}
	if err := store.CreateTurn(ctx, nil, seams.Turn{
		TurnID:   "turn-busy-1",
		UserID:   "u2",
		ThreadID: "th-busy",
		Status:   "RUNNING",
	}); err != nil {
		t.Fatalf("create busy turn: %v", err)
	}

	// 5. Idle CLOUD workspace with a RECENTLY COMPLETED turn (updated_at >= cutoff) -> MUST NOT hibernate.
	recentTime := now.Add(-10 * time.Minute)
	store.SetClock(func() time.Time { return recentTime })
	recentWS := seams.Workspace{
		WorkspaceID:   "ws-cloud-recent-turn",
		UserID:        "u4",
		SessionID:     "sess-recent",
		ExecutionKind: "CLOUD",
		Provisioner:   "k8s-pod",
		Status:        "RUNNING",
		LastSeenAt:    &idleTime,
		CreatedAt:     idleTime,
	}
	if err := store.CreateSessionWithPrimaryBot(ctx, "u4",
		seams.Session{SessionID: "sess-recent", UserID: "u4", CloudWorkspaceID: "ws-cloud-recent-turn", Status: "OPEN"},
		seams.Bot{BotID: "bot-recent", UserID: "u4", SessionID: "sess-recent", ThreadID: "th-recent", Slug: "primary", IsPrimary: true, LifecycleStatus: "ACTIVE", MainThreadID: "th-recent"},
		seams.Thread{ThreadID: "th-recent", UserID: "u4", SessionID: "sess-recent", Kind: "BOT_MAIN", LifecycleStatus: "ACTIVE"},
		&recentWS,
	); err != nil {
		t.Fatalf("create recent-turn session/ws: %v", err)
	}
	if err := store.CreateTurn(ctx, nil, seams.Turn{
		TurnID:   "turn-recent-done",
		UserID:   "u4",
		ThreadID: "th-recent",
		Status:   "SUCCEEDED",
	}); err != nil {
		t.Fatalf("create recent completed turn: %v", err)
	}

	// 6. Idle CLOUD workspace with an old WAITING turn -> MUST NOT hibernate.
	store.SetClock(func() time.Time { return idleTime })
	waitingWS := seams.Workspace{
		WorkspaceID:   "ws-cloud-waiting",
		UserID:        "u5",
		SessionID:     "sess-waiting",
		ExecutionKind: "CLOUD",
		Provisioner:   "k8s-pod",
		Status:        "RUNNING",
		LastSeenAt:    &idleTime,
		CreatedAt:     idleTime,
	}
	if err := store.CreateSessionWithPrimaryBot(ctx, "u5",
		seams.Session{SessionID: "sess-waiting", UserID: "u5", CloudWorkspaceID: "ws-cloud-waiting", Status: "OPEN"},
		seams.Bot{BotID: "bot-waiting", UserID: "u5", SessionID: "sess-waiting", ThreadID: "th-waiting", Slug: "primary", IsPrimary: true, LifecycleStatus: "ACTIVE", MainThreadID: "th-waiting"},
		seams.Thread{ThreadID: "th-waiting", UserID: "u5", SessionID: "sess-waiting", Kind: "BOT_MAIN", LifecycleStatus: "ACTIVE"},
		&waitingWS,
	); err != nil {
		t.Fatalf("create waiting session/ws: %v", err)
	}
	if err := store.CreateTurn(ctx, nil, seams.Turn{
		TurnID:   "turn-waiting-1",
		UserID:   "u5",
		ThreadID: "th-waiting",
		Status:   "WAITING",
	}); err != nil {
		t.Fatalf("create waiting turn: %v", err)
	}

	// 7. Idle CLOUD workspace bound via user_computers with a leased thread that has ZERO turns -> MUST NOT hibernate.
	store.SetClock(func() time.Time { return now })
	leasedWS := seams.Workspace{
		WorkspaceID:   "ws-cloud-leased-turnless",
		UserID:        "u6",
		SessionID:     "sess-other",
		ExecutionKind: "CLOUD",
		Provisioner:   "k8s-pod",
		Status:        "RUNNING",
		LastSeenAt:    &idleTime,
		CreatedAt:     idleTime,
	}
	if err := store.CreateSessionWithPrimaryBot(ctx, "u6",
		seams.Session{SessionID: "sess-u6-main", UserID: "u6", Status: "OPEN"},
		seams.Bot{BotID: "bot-u6", UserID: "u6", SessionID: "sess-u6-main", ThreadID: "th-u6-leased", Slug: "primary", IsPrimary: true, LifecycleStatus: "ACTIVE", MainThreadID: "th-u6-leased"},
		seams.Thread{ThreadID: "th-u6-leased", UserID: "u6", SessionID: "sess-u6-main", Kind: "BOT_MAIN", LifecycleStatus: "ACTIVE", LeaseOwner: "brain-2", LeaseExpiresAt: &leaseFuture},
		&leasedWS,
	); err != nil {
		t.Fatalf("create turnless-leased session/ws: %v", err)
	}
	if err := store.UpsertUserComputer(ctx, seams.UserComputer{
		UserID:           "u6",
		CloudWorkspaceID: "ws-cloud-leased-turnless",
		State:            "RUNNING",
	}); err != nil {
		t.Fatalf("upsert u6 user_computer: %v", err)
	}

	// 8. Idle CLOUD workspace whose Hibernate call fails -> stays RUNNING.
	if err := store.CreateWorkspace(ctx, seams.Workspace{
		WorkspaceID:   "ws-cloud-fail",
		UserID:        "u3",
		SessionID:     "sess-fail",
		ExecutionKind: "CLOUD",
		Provisioner:   "k8s-pod",
		Status:        "RUNNING",
		LastSeenAt:    &idleTime,
		CreatedAt:     idleTime,
	}); err != nil {
		t.Fatalf("create ws-cloud-fail: %v", err)
	}

	prov := &fakeProvisioner{
		failIDs: map[string]error{"ws-cloud-fail": errors.New("k8s api timeout")},
	}
	reaper := NewIdleWorkspaceReaper(store, prov, 30*time.Minute, 10*time.Millisecond, nil)
	reaper.SetClock(func() time.Time { return now })

	count, err := reaper.ReapOnce(ctx)
	if err != nil {
		t.Fatalf("ReapOnce: %v", err)
	}
	if count != 1 {
		t.Fatalf("expected 1 hibernated workspace, got %d (hibernated=%v)", count, prov.hibernated)
	}
	if !reflect.DeepEqual(prov.hibernated, []string{"ws-cloud-idle"}) {
		t.Fatalf("expected only ws-cloud-idle hibernated, got %v", prov.hibernated)
	}

	wsIdle, err := store.GetWorkspace(ctx, "u1", "ws-cloud-idle")
	if err != nil || wsIdle.Status != "SLEEPING" {
		t.Fatalf("expected ws-cloud-idle status SLEEPING, got %+v err=%v", wsIdle, err)
	}
	ucIdle, err := store.GetUserComputer(ctx, "u1")
	if err != nil || ucIdle == nil || ucIdle.State != "SLEEPING" {
		t.Fatalf("expected u1 user_computers.state synced to SLEEPING, got %+v err=%v", ucIdle, err)
	}
	wsBusy, err := store.GetWorkspace(ctx, "u2", "ws-cloud-busy")
	if err != nil || wsBusy.Status != "RUNNING" {
		t.Fatalf("expected ws-cloud-busy to remain RUNNING, got %+v err=%v", wsBusy, err)
	}
	wsRecent, err := store.GetWorkspace(ctx, "u4", "ws-cloud-recent-turn")
	if err != nil || wsRecent.Status != "RUNNING" {
		t.Fatalf("expected ws-cloud-recent-turn to remain RUNNING, got %+v err=%v", wsRecent, err)
	}
	wsWaiting, err := store.GetWorkspace(ctx, "u5", "ws-cloud-waiting")
	if err != nil || wsWaiting.Status != "RUNNING" {
		t.Fatalf("expected ws-cloud-waiting to remain RUNNING, got %+v err=%v", wsWaiting, err)
	}
	wsLeased, err := store.GetWorkspace(ctx, "u6", "ws-cloud-leased-turnless")
	if err != nil || wsLeased.Status != "RUNNING" {
		t.Fatalf("expected ws-cloud-leased-turnless to remain RUNNING, got %+v err=%v", wsLeased, err)
	}
	wsFail, err := store.GetWorkspace(ctx, "u3", "ws-cloud-fail")
	if err != nil || wsFail.Status != "RUNNING" {
		t.Fatalf("expected ws-cloud-fail to remain RUNNING on error, got %+v err=%v", wsFail, err)
	}
}

// TestIdleWorkspaceReaper_IgnoresRemovedAndBlockedUnknownThreads reproduces the
// 100.99.32.117 production incident where ws_cld_01a293154dfb7a93 stayed RUNNING
// for 4+ days because a REMOVED + blocked_unknown thread (th_01a293154dfb7a8d)
// still had an orphaned QUEUED turn (tn_01a293337fff72f3) that Brain can never claim.
func TestIdleWorkspaceReaper_IgnoresRemovedAndBlockedUnknownThreads(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 24, 14, 30, 0, 0, time.UTC)
	fourDaysAgo := now.Add(-96 * time.Hour)
	recentTime := now.Add(-5 * time.Minute)
	leaseFuture := now.Add(5 * time.Minute)

	store := memory.New()
	store.SetClock(func() time.Time { return fourDaysAgo })

	// 1. Exact reproduction of ws_cld_01a293154dfb7a93 on 100.99.32.117:
	//    REMOVED thread + blocked_unknown=true with an orphaned 4-day-old QUEUED turn.
	//    Brain's AcquireLease never claims non-ACTIVE or blocked_unknown threads -> MUST hibernate.
	wsRemoved := seams.Workspace{
		WorkspaceID:   "ws-cloud-removed-thread",
		UserID:        "u-removed",
		SessionID:     "sess-removed",
		ExecutionKind: "CLOUD",
		Provisioner:   "k8s-pod",
		Status:        "RUNNING",
		LastSeenAt:    &fourDaysAgo,
		CreatedAt:     fourDaysAgo,
	}
	if err := store.CreateSessionWithPrimaryBot(ctx, "u-removed",
		seams.Session{SessionID: "sess-removed", UserID: "u-removed", CloudWorkspaceID: "ws-cloud-removed-thread", DefaultWorkspaceID: "ws-cloud-removed-thread", Status: "OPEN"},
		seams.Bot{BotID: "bot-removed", UserID: "u-removed", SessionID: "sess-removed", ThreadID: "th-removed", Slug: "main", IsPrimary: true, LifecycleStatus: "REMOVED", MainThreadID: "th-removed"},
		seams.Thread{ThreadID: "th-removed", UserID: "u-removed", SessionID: "sess-removed", Kind: "BOT_MAIN", LifecycleStatus: "REMOVED", BlockedUnknown: true},
		&wsRemoved,
	); err != nil {
		t.Fatalf("create removed-thread session/ws: %v", err)
	}
	if err := store.UpsertUserComputer(ctx, seams.UserComputer{
		UserID:           "u-removed",
		CloudWorkspaceID: "ws-cloud-removed-thread",
		State:            "RUNNING",
	}); err != nil {
		t.Fatalf("upsert u-removed user_computer: %v", err)
	}
	if err := store.CreateTurn(ctx, nil, seams.Turn{
		TurnID:        "tn-orphaned-queued",
		UserID:        "u-removed",
		ThreadID:      "th-removed",
		Status:        "QUEUED",
		ExecutionHint: "CLOUD",
	}); err != nil {
		t.Fatalf("create orphaned queued turn: %v", err)
	}

	// 2. QUARANTINED_UNKNOWN thread with stale WAITING turn and stale lease -> MUST hibernate.
	wsQuarantined := seams.Workspace{
		WorkspaceID:   "ws-cloud-quarantined",
		UserID:        "u-quarantined",
		SessionID:     "sess-quarantined",
		ExecutionKind: "CLOUD",
		Provisioner:   "k8s-pod",
		Status:        "RUNNING",
		LastSeenAt:    &fourDaysAgo,
		CreatedAt:     fourDaysAgo,
	}
	if err := store.CreateSessionWithPrimaryBot(ctx, "u-quarantined",
		seams.Session{SessionID: "sess-quarantined", UserID: "u-quarantined", CloudWorkspaceID: "ws-cloud-quarantined", Status: "OPEN"},
		seams.Bot{BotID: "bot-quarantined", UserID: "u-quarantined", SessionID: "sess-quarantined", ThreadID: "th-quarantined", Slug: "main", IsPrimary: true, LifecycleStatus: "QUARANTINED_UNKNOWN", MainThreadID: "th-quarantined"},
		seams.Thread{ThreadID: "th-quarantined", UserID: "u-quarantined", SessionID: "sess-quarantined", Kind: "BOT_MAIN", LifecycleStatus: "QUARANTINED_UNKNOWN", BlockedUnknown: true, LeaseOwner: "stale-brain", LeaseExpiresAt: &leaseFuture},
		&wsQuarantined,
	); err != nil {
		t.Fatalf("create quarantined session/ws: %v", err)
	}
	if err := store.CreateTurn(ctx, nil, seams.Turn{
		TurnID:   "tn-quarantined-waiting",
		UserID:   "u-quarantined",
		ThreadID: "th-quarantined",
		Status:   "WAITING",
	}); err != nil {
		t.Fatalf("create quarantined waiting turn: %v", err)
	}

	// 3. ACTIVE thread with blocked_unknown=true and stale QUEUED turn -> MUST hibernate.
	wsBlocked := seams.Workspace{
		WorkspaceID:   "ws-cloud-blocked-stale",
		UserID:        "u-blocked",
		SessionID:     "sess-blocked",
		ExecutionKind: "CLOUD",
		Provisioner:   "k8s-pod",
		Status:        "RUNNING",
		LastSeenAt:    &fourDaysAgo,
		CreatedAt:     fourDaysAgo,
	}
	if err := store.CreateSessionWithPrimaryBot(ctx, "u-blocked",
		seams.Session{SessionID: "sess-blocked", UserID: "u-blocked", CloudWorkspaceID: "ws-cloud-blocked-stale", Status: "OPEN"},
		seams.Bot{BotID: "bot-blocked", UserID: "u-blocked", SessionID: "sess-blocked", ThreadID: "th-blocked", Slug: "main", IsPrimary: true, LifecycleStatus: "ACTIVE", MainThreadID: "th-blocked"},
		seams.Thread{ThreadID: "th-blocked", UserID: "u-blocked", SessionID: "sess-blocked", Kind: "BOT_MAIN", LifecycleStatus: "ACTIVE", BlockedUnknown: true},
		&wsBlocked,
	); err != nil {
		t.Fatalf("create blocked session/ws: %v", err)
	}
	if err := store.CreateTurn(ctx, nil, seams.Turn{
		TurnID:   "tn-blocked-queued",
		UserID:   "u-blocked",
		ThreadID: "th-blocked",
		Status:   "QUEUED",
	}); err != nil {
		t.Fatalf("create blocked queued turn: %v", err)
	}

	// 4. ACTIVE thread with blocked_unknown=true BUT recent turn update (< idleTTL) -> MUST NOT hibernate yet.
	store.SetClock(func() time.Time { return recentTime })
	wsBlockedRecent := seams.Workspace{
		WorkspaceID:   "ws-cloud-blocked-recent",
		UserID:        "u-blocked-recent",
		SessionID:     "sess-blocked-recent",
		ExecutionKind: "CLOUD",
		Provisioner:   "k8s-pod",
		Status:        "RUNNING",
		LastSeenAt:    &fourDaysAgo,
		CreatedAt:     fourDaysAgo,
	}
	if err := store.CreateSessionWithPrimaryBot(ctx, "u-blocked-recent",
		seams.Session{SessionID: "sess-blocked-recent", UserID: "u-blocked-recent", CloudWorkspaceID: "ws-cloud-blocked-recent", Status: "OPEN"},
		seams.Bot{BotID: "bot-blocked-recent", UserID: "u-blocked-recent", SessionID: "sess-blocked-recent", ThreadID: "th-blocked-recent", Slug: "main", IsPrimary: true, LifecycleStatus: "ACTIVE", MainThreadID: "th-blocked-recent"},
		seams.Thread{ThreadID: "th-blocked-recent", UserID: "u-blocked-recent", SessionID: "sess-blocked-recent", Kind: "BOT_MAIN", LifecycleStatus: "ACTIVE", BlockedUnknown: true},
		&wsBlockedRecent,
	); err != nil {
		t.Fatalf("create blocked-recent session/ws: %v", err)
	}
	if err := store.CreateTurn(ctx, nil, seams.Turn{
		TurnID:   "tn-blocked-recent",
		UserID:   "u-blocked-recent",
		ThreadID: "th-blocked-recent",
		Status:   "PAUSED",
	}); err != nil {
		t.Fatalf("create blocked-recent turn: %v", err)
	}

	store.SetClock(func() time.Time { return now })
	prov := &fakeProvisioner{}
	reaper := NewIdleWorkspaceReaper(store, prov, 30*time.Minute, 10*time.Millisecond, nil)
	reaper.SetClock(func() time.Time { return now })

	count, err := reaper.ReapOnce(ctx)
	if err != nil {
		t.Fatalf("ReapOnce: %v", err)
	}
	if count != 3 {
		t.Fatalf("expected 3 hibernated workspaces (removed, quarantined, blocked-stale), got %d (hibernated=%v)", count, prov.hibernated)
	}
	gotSet := make(map[string]bool, len(prov.hibernated))
	for _, id := range prov.hibernated {
		gotSet[id] = true
	}
	for _, wantID := range []string{"ws-cloud-removed-thread", "ws-cloud-quarantined", "ws-cloud-blocked-stale"} {
		if !gotSet[wantID] {
			t.Fatalf("expected %s to be hibernated, got %v", wantID, prov.hibernated)
		}
	}
	if gotSet["ws-cloud-blocked-recent"] {
		t.Fatalf("expected ws-cloud-blocked-recent to stay RUNNING while turn updated within idleTTL, got %v", prov.hibernated)
	}

	wsRemAfter, err := store.GetWorkspace(ctx, "u-removed", "ws-cloud-removed-thread")
	if err != nil || wsRemAfter.Status != "SLEEPING" {
		t.Fatalf("expected ws-cloud-removed-thread status SLEEPING, got %+v err=%v", wsRemAfter, err)
	}
	ucRemAfter, err := store.GetUserComputer(ctx, "u-removed")
	if err != nil || ucRemAfter == nil || ucRemAfter.State != "SLEEPING" {
		t.Fatalf("expected u-removed user_computers.state=SLEEPING, got %+v err=%v", ucRemAfter, err)
	}
	wsRecAfter, err := store.GetWorkspace(ctx, "u-blocked-recent", "ws-cloud-blocked-recent")
	if err != nil || wsRecAfter.Status != "RUNNING" {
		t.Fatalf("expected ws-cloud-blocked-recent to stay RUNNING, got %+v err=%v", wsRecAfter, err)
	}
}

func TestPR4_FailClosedSecretsAndDevModeOptIn(t *testing.T) {
	clearSecretEnvs := func(t *testing.T) {
		t.Helper()
		for _, k := range []string{
			"LYON_DEV_MODE",
			"JWT_SECRET",
			"LYON_CREDENTIAL_KEY",
			"INTERNAL_AI_TOKEN",
			"USER_API_KEY",
			"ADMIN_API_KEY",
			"MINIO_ENDPOINT",
			"OSS_ENDPOINT",
			"MINIO_ROOT_USER",
			"OSS_ACCESS_KEY_ID",
			"MINIO_ROOT_PASSWORD",
			"OSS_ACCESS_KEY_SECRET",
		} {
			t.Setenv(k, "")
		}
	}

	t.Run("production mode refuses missing JWT_SECRET and LYON_CREDENTIAL_KEY", func(t *testing.T) {
		clearSecretEnvs(t)
		if IsDevMode() {
			t.Fatal("expected IsDevMode() == false when unset")
		}
		if err := ValidateSecrets("all"); err == nil || !strings.Contains(err.Error(), "JWT_SECRET") || !strings.Contains(err.Error(), "LYON_CREDENTIAL_KEY") {
			t.Fatalf("expected error mentioning JWT_SECRET and LYON_CREDENTIAL_KEY, got %v", err)
		}
		if _, err := ResolveJWTSecret(nil); err == nil {
			t.Fatal("expected ResolveJWTSecret to fail closed outside dev mode")
		}
		if _, err := ResolveCredentialKey(nil); err == nil {
			t.Fatal("expected ResolveCredentialKey to fail closed outside dev mode")
		}
		// Static dev keys must NEVER be registered outside dev mode.
		keys := ResolveStaticAPIKeys(nil)
		if len(keys) != 0 {
			t.Fatalf("expected 0 static keys in prod when USER_API_KEY/ADMIN_API_KEY unset, got %+v", keys)
		}
	})

	t.Run("production split roles require INTERNAL_AI_TOKEN", func(t *testing.T) {
		clearSecretEnvs(t)
		t.Setenv("JWT_SECRET", "prod-jwt-secret")
		t.Setenv("LYON_CREDENTIAL_KEY", "prod-cred-key")

		if err := ValidateSecrets("control"); err == nil || !strings.Contains(err.Error(), "INTERNAL_AI_TOKEN") {
			t.Fatalf("expected control role to require INTERNAL_AI_TOKEN, got %v", err)
		}
		if err := ValidateSecrets("brain"); err == nil || !strings.Contains(err.Error(), "INTERNAL_AI_TOKEN") {
			t.Fatalf("expected brain role to require INTERNAL_AI_TOKEN, got %v", err)
		}
		if _, err := ResolveInternalToken("control", nil); err == nil {
			t.Fatal("expected ResolveInternalToken(control) to fail closed")
		}
		// Combined role "all" generates ephemeral random token cleanly.
		if err := ValidateSecrets("all"); err != nil {
			t.Fatalf("expected role=all with explicit JWT+CRED to pass, got %v", err)
		}
		tok, err := ResolveInternalToken("all", nil)
		if err != nil || !strings.HasPrefix(tok, "int_") {
			t.Fatalf("expected role=all to generate ephemeral internal token, got (%q, %v)", tok, err)
		}
	})

	t.Run("production mode refuses MINIO_ENDPOINT without explicit credentials", func(t *testing.T) {
		clearSecretEnvs(t)
		t.Setenv("JWT_SECRET", "prod-jwt-secret")
		t.Setenv("LYON_CREDENTIAL_KEY", "prod-cred-key")
		t.Setenv("MINIO_ENDPOINT", "http://minio.lyon-core.svc:9000")

		if err := ValidateSecrets("all"); err == nil || !strings.Contains(err.Error(), "MINIO_ROOT_USER") {
			t.Fatalf("expected error for missing MinIO credentials, got %v", err)
		}
		if _, _, err := ResolveMinIOCredentials(nil); err == nil {
			t.Fatal("expected ResolveMinIOCredentials to fail closed outside dev mode")
		}
		t.Setenv("MINIO_ROOT_USER", "prod-minio-user")
		t.Setenv("MINIO_ROOT_PASSWORD", "prod-minio-pass")
		if err := ValidateSecrets("all"); err != nil {
			t.Fatalf("expected ValidateSecrets to pass with explicit MinIO creds, got %v", err)
		}
		u, p, err := ResolveMinIOCredentials(nil)
		if err != nil || u != "prod-minio-user" || p != "prod-minio-pass" {
			t.Fatalf("unexpected MinIO creds: (%q, %q, %v)", u, p, err)
		}
	})

	t.Run("LYON_DEV_MODE=true allows dev fallbacks and emits WARN logs", func(t *testing.T) {
		clearSecretEnvs(t)
		t.Setenv("LYON_DEV_MODE", "true")
		t.Setenv("MINIO_ENDPOINT", "http://127.0.0.1:9000")

		if !IsDevMode() {
			t.Fatal("expected IsDevMode() == true")
		}
		if err := ValidateSecrets("control"); err != nil {
			t.Fatalf("expected ValidateSecrets to succeed in dev mode, got %v", err)
		}
		var logBuf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))

		jwt, err := ResolveJWTSecret(logger)
		if err != nil || jwt != devJWTSecret {
			t.Fatalf("expected dev JWT fallback, got (%q, %v)", jwt, err)
		}
		cred, err := ResolveCredentialKey(logger)
		if err != nil || cred != devCredentialKey {
			t.Fatalf("expected dev cred fallback, got (%q, %v)", cred, err)
		}
		mu, mp, err := ResolveMinIOCredentials(logger)
		if err != nil || mu != devMinIOAccessKey || mp != devMinIOSecretKey {
			t.Fatalf("expected dev MinIO fallback, got (%q, %q, %v)", mu, mp, err)
		}
		keys := ResolveStaticAPIKeys(logger)
		if _, ok := keys[devUserAPIKey]; !ok {
			t.Fatalf("expected dev user static key in dev mode, got %+v", keys)
		}
		if _, ok := keys[devAdminAPIKey]; !ok {
			t.Fatalf("expected dev admin static key in dev mode, got %+v", keys)
		}
		if !strings.Contains(logBuf.String(), "level=WARN") {
			t.Fatalf("expected WARN logs for dev secret fallbacks, got %q", logBuf.String())
		}
	})
}
