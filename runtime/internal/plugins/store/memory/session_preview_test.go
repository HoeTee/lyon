package memory

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestListSessionsPopulatesOpeningPreview(t *testing.T) {
	ctx := context.Background()
	s := New()
	t0 := time.Now().UTC().Add(-2 * time.Minute)
	t1 := t0.Add(time.Minute)

	// Session 1: has primary bot thread with provenance-wrapped opening user message and a second message.
	if err := s.CreateSessionWithPrimaryBot(ctx, "u1",
		seams.Session{SessionID: "s_1", UserID: "u1", Status: "OPEN", CreatedAt: t0},
		seams.Bot{BotID: "b_1", UserID: "u1", SessionID: "s_1", ThreadID: "th_1", MainThreadID: "th_1", Slug: "main", IsPrimary: true, LifecycleStatus: "ACTIVE", CreatedAt: t0},
		seams.Thread{ThreadID: "th_1", UserID: "u1", SessionID: "s_1", Kind: "BOT_MAIN", LifecycleStatus: "ACTIVE", CreatedAt: t0},
		nil,
	); err != nil {
		t.Fatalf("CreateSessionWithPrimaryBot s_1: %v", err)
	}
	if _, err := s.AppendThreadEvent(ctx, nil, seams.ThreadEvent{
		UserID:   "u1",
		ThreadID: "th_1",
		Kind:     "user_message",
		Status:   "COMMITTED",
		Payload:  json.RawMessage(`{"content":"[From human:u1 · submit · HUMAN_ORIGIN]\nBuild   an   online\nmarketplace adapter"}`),
	}); err != nil {
		t.Fatalf("append first user_message: %v", err)
	}
	if _, err := s.AppendThreadEvent(ctx, nil, seams.ThreadEvent{
		UserID:   "u1",
		ThreadID: "th_1",
		Kind:     "user_message",
		Status:   "COMMITTED",
		Payload:  json.RawMessage(`{"content":"second message should not override opening preview"}`),
	}); err != nil {
		t.Fatalf("append second user_message: %v", err)
	}

	// Session 2: no user message yet -> preview must be empty (non-primary bot in same account).
	if err := s.CreateSessionWithPrimaryBot(ctx, "u1",
		seams.Session{SessionID: "s_2", UserID: "u1", Status: "OPEN", CreatedAt: t1},
		seams.Bot{BotID: "b_2", UserID: "u1", SessionID: "s_2", ThreadID: "th_2", MainThreadID: "th_2", Slug: "secondary", IsPrimary: false, LifecycleStatus: "ACTIVE", CreatedAt: t1},
		seams.Thread{ThreadID: "th_2", UserID: "u1", SessionID: "s_2", Kind: "BOT_MAIN", LifecycleStatus: "ACTIVE", CreatedAt: t1},
		nil,
	); err != nil {
		t.Fatalf("CreateSessionWithPrimaryBot s_2: %v", err)
	}

	sessions, err := s.ListSessions(ctx, "u1")
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(sessions) != 2 {
		t.Fatalf("expected 2 sessions, got %d", len(sessions))
	}
	byID := map[string]seams.Session{}
	for _, sess := range sessions {
		byID[sess.SessionID] = sess
	}
	if got := byID["s_1"].Preview; got != "Build an online marketplace adapter" {
		t.Fatalf("s_1 preview = %q, want %q", got, "Build an online marketplace adapter")
	}
	if got := byID["s_2"].Preview; got != "" {
		t.Fatalf("s_2 preview = %q, want empty", got)
	}

	bots, err := s.ListBotsByUser(ctx, "u1", true)
	if err != nil {
		t.Fatalf("ListBotsByUser: %v", err)
	}
	botByID := map[string]seams.Bot{}
	for _, b := range bots {
		botByID[b.BotID] = b
	}
	if got := botByID["b_1"].ThreadPreview; got != "Build an online marketplace adapter" {
		t.Fatalf("b_1 thread_preview = %q, want %q", got, "Build an online marketplace adapter")
	}
	if got := botByID["b_2"].ThreadPreview; got != "" {
		t.Fatalf("b_2 thread_preview = %q, want empty", got)
	}
}
