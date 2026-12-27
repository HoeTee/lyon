package memory_test

import (
	"encoding/json"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/king-ly01/lyon-core/internal/plugins/store/memory"
	"github.com/king-ly01/lyon-core/internal/plugins/store/pg"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestAccountStore(t *testing.T) {
	t.Run("memory", func(t *testing.T) { testAccount(t, memory.New()) })
	// Optional parity check against an isolated, migrated test database.
	t.Run("postgres", func(t *testing.T) {
		if os.Getenv("LYON_TEST_APP_DSN") == "" {
			t.Skip("set LYON_TEST_APP_DSN and LYON_TEST_WORKER_DSN for PostgreSQL")
		}
		pool := func(key string) *pg.Pool {
			dsn := os.Getenv(key)
			if dsn == "" {
				t.Fatal(key + " is required")
			}
			p, err := pg.NewPool(dsn, 4)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(p.Close)
			return p
		}
		testAccount(t, pg.New(pool("LYON_TEST_APP_DSN"), pool("LYON_TEST_WORKER_DSN")))
	})
}

func testAccount(t *testing.T, s seams.Repository) {
	ctx := t.Context()
	u := uuid.NewString()
	sid, bid, peer := u+"s", u+"b", u+"p"
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(s.CreateSessionWithPrimaryBot(ctx, u, seams.Session{SessionID: sid}, seams.Bot{BotID: bid, Slug: "main", IsPrimary: true}, seams.Thread{ThreadID: u + "main"}, &seams.Workspace{WorkspaceID: u, ExecutionKind: "CLOUD", Provisioner: "k8s-pod", Status: "RUNNING"}))
	check(s.CreateBot(ctx, seams.Bot{BotID: peer, UserID: u, SessionID: sid, Slug: "peer", Hidden: true}, seams.Thread{ThreadID: u + "peer"}))
	t.Run("progress fencing", func(t *testing.T) {
		bot, err := s.GetBot(ctx, u, bid)
		check(err)
		patch := seams.BotPatch{ExpectedProgress: bot.ProgressJSON}
		_, err = s.UpdateBot(ctx, u, bid, nil, json.RawMessage(`{"status":"RUNNING"}`), nil, patch)
		check(err)
		if _, err = s.UpdateBot(ctx, u, bid, nil, json.RawMessage(`{"status":"IDLE"}`), nil, patch); !errors.Is(err, seams.ErrConflict) {
			t.Fatal("stale projection accepted", err)
		}
	})
	t.Run("serialized reaction toggles", func(t *testing.T) {
		tid := u + "main"
		seq, err := s.AppendThreadEvent(ctx, nil, seams.ThreadEvent{UserID: u, ThreadID: tid, Kind: "user_message", Payload: json.RawMessage(`{"content":"hello"}`)})
		if err != nil || seq != 1 {
			t.Fatal(seq, err)
		}
		reaction := seams.Reaction{UserID: u, MessageID: "1", Emoji: "👍"}
		id := uuid.NewString()
		var wg sync.WaitGroup
		for i := range 20 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				key := ""
				if i%2 == 0 {
					key = id
				}
				if _, err := s.ToggleReaction(ctx, tid, key, reaction); err != nil {
					t.Error(err)
				}
			}()
		}
		wg.Wait()
		events, err := s.ListThreadEvents(ctx, tid, 1, true, 100)
		if err != nil || len(events) != 11 {
			t.Fatal(len(events), err)
		}
		for i, e := range events {
			var r seams.Reaction
			if e.Kind != "message.reaction" || json.Unmarshal(e.Payload, &r) != nil || r.Active != (i%2 == 0) || r.MessageID != "1" || r.Emoji != reaction.Emoji || r.UserID != u {
				t.Fatal(i, r)
			}
		}
		reaction.Emoji = "🎉"
		if _, err := s.ToggleReaction(ctx, tid, id, reaction); !errors.Is(err, seams.ErrConflict) {
			t.Fatal(err)
		}
	})
	t.Run("atomic cancel and replay", func(t *testing.T) {
		tid, id := u+"main", u+"cancel"
		if err := s.CreateTurn(ctx, nil, seams.Turn{UserID: u, ThreadID: tid, TurnID: id, Status: "WAITING", Revision: 2}); err != nil {
			t.Fatal(err)
		}
		rev := int64(1)
		item := seams.ControlInboxItem{UserID: u, ThreadID: tid, TurnID: id, Kind: "CANCEL", RequestID: id, ExpectedRevision: &rev, Payload: []byte(`{}`)}
		if _, _, err := s.EnqueueControl(ctx, item); !errors.Is(err, seams.ErrConflict) {
			t.Fatal("stale cancel", err)
		}
		rev = 2
		for _, want := range []bool{true, false} {
			if _, inserted, err := s.EnqueueControl(ctx, item); err != nil || inserted != want {
				t.Fatalf("inserted=%t: %v", inserted, err)
			}
		}
		if turn, err := s.GetTurn(ctx, id); err != nil || turn.Status != "CANCELLED" || turn.Revision != 3 || turn.Serial != 1 {
			t.Fatal(turn, err)
		}
	})
	t.Run("queued cancellation while busy", func(t *testing.T) {
		tid, id := u+"main", u+"queued"
		active := seams.Turn{UserID: u, ThreadID: tid, TurnID: u + "busy", Status: "RUNNING", Revision: 1}
		if err := s.CreateTurn(ctx, nil, active); err != nil {
			t.Fatal(err)
		}
		for _, kind := range []string{"SUBMIT", "STEER", "PAUSE", "RESUME", "CANCEL"} {
			item := seams.ControlInboxItem{UserID: u, ThreadID: tid, TurnID: id, Kind: kind, RequestID: id + kind, Payload: []byte(`{}`)}
			if _, inserted, err := s.EnqueueControl(ctx, item); err != nil || !inserted {
				t.Fatal(kind, err)
			}
			if kind == "SUBMIT" {
				if got, err := s.GetTurnOrPending(ctx, u, tid, id); err != nil || got.Status != "QUEUED" {
					t.Fatal(got, err)
				}
			}
		}
		if got, err := s.GetTurn(ctx, id); err != nil || got.Status != "CANCELLED" {
			t.Fatal(got, err)
		}
		items, err := s.ListPendingInbox(ctx, tid, 50)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range items {
			if item.TurnID == id && item.Kind != "CANCEL" {
				t.Fatal("stale control", item.Kind)
			}
		}
		if got, err := s.GetActiveTurn(ctx, tid); err != nil || got.TurnID != active.TurnID {
			t.Fatal(got, err)
		}
		active.Status = "SUCCEEDED"
		if err := s.UpdateTurn(ctx, nil, active); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("MCP destination replacement", func(t *testing.T) {
		row, err := s.UpsertMCPServer(ctx, seams.MCPServer{UserID: u, Name: "docs", PackageID: "docs", Transport: "STREAMABLE_HTTP", EndpointURL: "https://example.org/a", SecretRef: "old", HeadersJSON: []byte(`{"X-Test":"old"}`)})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.ReplaceMCPToolCache(ctx, u, row.ServerID, []seams.MCPToolCacheEntry{{ToolName: "read"}}); err != nil {
			t.Fatal(err)
		}
		row.EndpointURL = "https://example.org/b"
		saved, err := s.UpsertMCPServer(ctx, *row)
		if err != nil {
			t.Fatal(err)
		}
		if saved.SecretRef != "" || len(saved.HeadersJSON) > 2 || saved.ServerID != row.ServerID {
			t.Fatal("unsafe replacement")
		}
		if tools, err := s.ListMCPToolCache(ctx, u, row.ServerID); err != nil || len(tools) > 0 {
			t.Fatal(tools, err)
		}
		saved.PackageID = "other"
		if _, err := s.UpsertMCPServer(ctx, *saved); !errors.Is(err, seams.ErrConflict) {
			t.Fatal("package collision", err)
		}
	})
	t.Run("primary and visibility", func(t *testing.T) {
		visible, err := s.ListBotsByUser(ctx, u, false)
		if err != nil || len(visible) != 1 || visible[0].MainThreadID != u+"main" {
			t.Fatal(visible, err)
		}
		if err = s.SetPrimaryBot(ctx, u, peer); err != nil {
			t.Fatal(err)
		}
		if !errors.Is(s.SetPrimaryBot(ctx, u, "missing"), seams.ErrNotFound) {
			t.Fatal("missing bot promoted")
		}
		all, err := s.ListBotsByUser(ctx, u, true)
		if err != nil || len(all) != 2 {
			t.Fatal(all, err)
		}
		for _, b := range all {
			if b.IsPrimary != (b.BotID == peer) {
				t.Fatal(b)
			}
		}
		flag := false
		b, err := s.UpdateBot(ctx, u, peer, []byte(`{"n":1}`), []byte(`{"ok":true}`), nil, seams.BotPatch{Hidden: &flag, IsPrimary: &flag, LifecycleStatus: "ARCHIVING"})
		if err != nil || b.Hidden || b.IsPrimary || b.LifecycleStatus != "ARCHIVING" {
			t.Fatal(b, err)
		}
	})
	t.Run("project and feed concurrency", func(t *testing.T) {
		const n = 12
		ids := make(chan string, n)
		var wg sync.WaitGroup
		for range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				th, err := s.GetOrCreateProjectThread(ctx, u, sid, bid, "dir")
				if err != nil {
					t.Error(err)
					return
				}
				ids <- th.ThreadID
				if _, err := s.AppendUserFeed(ctx, u, "update", []byte(`{"v":1}`)); err != nil {
					t.Error(err)
				}
			}()
		}
		wg.Wait()
		close(ids)
		id := <-ids
		for next := range ids {
			if next != id {
				t.Fatal("duplicate project")
			}
		}
		th, err := s.GetThread(ctx, id)
		if err != nil || th.WorkspaceBindingKey != "dir" {
			t.Fatal(th, err)
		}
		b, err := s.GetBotByThread(ctx, id)
		if err != nil || b.BotID != bid {
			t.Fatal(b, err)
		}
		other, err := s.GetOrCreateProjectThread(ctx, u, sid, bid, "other")
		if err != nil || other.ThreadID == id {
			t.Fatal(other, err)
		}
		if _, err := s.GetOrCreateProjectThread(ctx, "other", sid, bid, "dir"); err == nil {
			t.Fatal("foreign thread")
		}
		events, err := s.ListUserFeed(ctx, u, 2, 3)
		if err != nil || len(events) != 3 || events[0].FeedSeq != 3 || events[2].FeedSeq != 5 {
			t.Fatal(events, err)
		}
		events, err = s.ListUserFeed(ctx, u, 0, 0)
		if err != nil || len(events) != n || events[n-1].FeedSeq != n {
			t.Fatal(events, err)
		}
		seq, err := s.AppendUserFeed(ctx, u+"other", "event", nil)
		if err != nil || seq != 1 {
			t.Fatal(seq, err)
		}
	})
	check(s.UpsertUserComputer(ctx, seams.UserComputer{UserID: u, CloudWorkspaceID: u}))
	c, err := s.GetUserComputer(ctx, u)
	check(err)
	if c.CloudWorkspaceID != u || c.State != "STOPPED" {
		t.Fatal(c)
	}
	d, err := s.CreateBotDispatch(ctx, seams.BotDispatch{UserID: u, SenderBotID: bid, TargetBotID: peer, SourceTurnID: "t", RequestID: "req"})
	check(err)
	d.Status = "DONE"
	check(s.UpdateBotDispatch(ctx, *d))
	got, err := s.GetBotDispatch(ctx, d.DispatchID)
	check(err)
	if got.Status != "DONE" {
		t.Fatal(got)
	}
	m, err := s.UpsertUserMemory(ctx, seams.UserMemory{UserID: u, Key: "topic", Content: "Hello"})
	check(err)
	m.Content = "World"
	m, err = s.UpsertUserMemory(ctx, *m)
	check(err)
	if m.Revision != 2 {
		t.Fatal(m)
	}
	found, err := s.ListUserMemories(ctx, u, "USER", "", "woR", 1)
	check(err)
	if len(found) != 1 {
		t.Fatal(found)
	}
	if s.DeleteUserMemory(ctx, "other", m.MemoryID) == nil {
		t.Fatal("foreign delete")
	}
	check(s.DeleteUserMemory(ctx, u, m.MemoryID))
	found, err = s.ListUserMemories(ctx, u, "", "", "", 1)
	check(err)
	if len(found) != 0 {
		t.Fatal(found)
	}
	now := time.Now().UTC().Truncate(time.Second)
	r, err := s.CreateRoutine(ctx, seams.Routine{UserID: u, BotID: bid, Enabled: true, NextFireAt: now, CronExpr: "0 9 * * *"})
	check(err)
	due, err := s.ListDueRoutines(ctx, now, 1)
	check(err)
	if len(due) != 1 || due[0].RoutineID != r.RoutineID {
		t.Fatal(due)
	}
	for _, want := range []bool{true, false} {
		inserted, err := s.RecordRoutineRun(ctx, seams.RoutineRun{RoutineID: r.RoutineID, ScheduledAt: now, Status: "QUEUED"})
		check(err)
		if inserted != want {
			t.Fatal(inserted)
		}
	}
	r.Enabled = false
	check(s.UpdateRoutine(ctx, *r))
	due, err = s.ListDueRoutines(ctx, now, 1)
	check(err)
	if len(due) != 0 {
		t.Fatal(due)
	}
	rs, err := s.ListRoutines(ctx, u, bid)
	check(err)
	if len(rs) != 1 || rs[0].Revision != 2 {
		t.Fatal(rs)
	}
	check(s.DeleteRoutine(ctx, u, r.RoutineID))
	if _, err = s.GetRoutine(ctx, u, r.RoutineID); !errors.Is(err, seams.ErrNotFound) {
		t.Fatal(err)
	}
	wh, err := s.UpsertUserWebhook(ctx, seams.UserWebhook{UserID: u, Channel: "http", URL: "https://example.org", Enabled: true})
	check(err)
	wh.Enabled = false
	_, err = s.UpsertUserWebhook(ctx, *wh)
	check(err)
	hooks, err := s.ListUserWebhooks(ctx, u)
	check(err)
	if len(hooks) != 1 || hooks[0].Enabled {
		t.Fatal(hooks)
	}
	check(s.EnqueueNotification(ctx, seams.NotificationItem{NotifID: u, UserID: u, EventKind: "done", NextTryAt: now}))
	for _, tc := range []struct {
		at    time.Time
		count int
	}{{now.Add(-time.Second), 0}, {now, 1}, {now, 0}} {
		pending, err := s.ListPendingNotifications(ctx, tc.at, 1)
		check(err)
		if len(pending) != tc.count {
			t.Fatal(pending)
		}
		if tc.count == 1 {
			check(s.MarkNotificationDelivered(ctx, u, now))
		}
	}
}
