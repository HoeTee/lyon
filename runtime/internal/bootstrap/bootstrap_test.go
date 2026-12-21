package bootstrap

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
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
