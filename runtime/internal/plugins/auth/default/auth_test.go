package authdefault

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/internal/plugins/store/memory"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestAPIKeysAndHS256JWTAndBotOriginGuard(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	repo := memory.New()
	ctx := context.Background()
	_ = repo.CreateSessionWithPrimaryBot(ctx, "alice",
		seams.Session{SessionID: "s-alice", UserID: "alice"},
		seams.Bot{BotID: "b-alice", UserID: "alice", SessionID: "s-alice", ThreadID: "th-alice", Slug: "primary", IsPrimary: true},
		seams.Thread{ThreadID: "th-alice", UserID: "alice", SessionID: "s-alice", Kind: "BOT_MAIN", LifecycleStatus: "ACTIVE"},
		nil,
	)

	auth := New(Config{
		JWTSecret: "test-signing-secret-12345",
		StaticKeys: map[string]StaticKey{
			"sk-alice-key": {UserID: "alice", Role: "user"},
			"sk-admin-key": {UserID: "ops", Role: "admin"},
		},
		Repo: repo,
		Now:  func() time.Time { return now },
	})

	// 1. Static API key (user)
	pAlice, err := auth.Authenticate(ctx, "Bearer sk-alice-key")
	if err != nil {
		t.Fatalf("Authenticate static user key failed: %v", err)
	}
	if pAlice.UserID != "alice" || pAlice.Role != "user" || pAlice.Origin != seams.OriginHuman {
		t.Fatalf("unexpected principal: %+v", pAlice)
	}
	if err := auth.RequireHumanOrigin(pAlice); err != nil {
		t.Fatalf("RequireHumanOrigin should allow human user: %v", err)
	}
	if err := auth.RequireAdmin(pAlice); !errors.Is(err, seams.ErrForbidden) {
		t.Fatalf("RequireAdmin should reject non-admin: %v", err)
	}

	// 2. Static API key (admin)
	pAdmin, err := auth.Authenticate(ctx, "sk-admin-key")
	if err != nil {
		t.Fatalf("Authenticate static admin key failed: %v", err)
	}
	if err := auth.RequireAdmin(pAdmin); err != nil {
		t.Fatalf("RequireAdmin should allow admin: %v", err)
	}

	// 3. Human HS256 JWT
	humanJWT, err := auth.IssueHumanToken("bob", "user", time.Hour)
	if err != nil {
		t.Fatalf("IssueHumanToken failed: %v", err)
	}
	pBob, err := auth.Authenticate(ctx, "Bearer "+humanJWT)
	if err != nil {
		t.Fatalf("Authenticate human JWT failed: %v", err)
	}
	if pBob.UserID != "bob" || pBob.Origin != seams.OriginHuman {
		t.Fatalf("unexpected bob principal: %+v", pBob)
	}
	if err := auth.RequireHumanOrigin(pBob); err != nil {
		t.Fatalf("RequireHumanOrigin should allow human JWT: %v", err)
	}

	// Cross-user resource authorization check
	if err := auth.AuthorizeResource(ctx, pAlice, "session", "s-alice"); err != nil {
		t.Fatalf("alice should access own session: %v", err)
	}
	if err := auth.AuthorizeResource(ctx, pBob, "session", "s-alice"); !errors.Is(err, seams.ErrForbidden) {
		t.Fatalf("bob should be forbidden from alice session, got %v", err)
	}
	if err := auth.AuthorizeResource(ctx, pAdmin, "session", "s-alice"); err != nil {
		t.Fatalf("admin should access alice session: %v", err)
	}

	// 4. Bot HS256 JWT -> BLOCKED by RequireHumanOrigin (Invariant I6)
	botJWT, err := auth.IssueBotToken("alice", "b-alice", time.Hour)
	if err != nil {
		t.Fatalf("IssueBotToken failed: %v", err)
	}
	pBot, err := auth.Authenticate(ctx, "Bearer "+botJWT)
	if err != nil {
		t.Fatalf("Authenticate bot JWT failed: %v", err)
	}
	if pBot.Origin != seams.OriginBot || pBot.BotID != "b-alice" || pBot.UserID != "alice" {
		t.Fatalf("unexpected bot principal: %+v", pBot)
	}
	if err := auth.RequireHumanOrigin(pBot); !errors.Is(err, seams.ErrForbidden) {
		t.Fatalf("expected ErrForbidden for BOT_ORIGIN on RequireHumanOrigin, got %v", err)
	}

	// 5. Tampered JWT rejected
	if _, err := auth.Authenticate(ctx, "Bearer "+botJWT+"x"); err == nil {
		t.Fatalf("expected tampered JWT to be rejected")
	}

	// 6. Expired JWT rejected
	now = now.Add(2 * time.Hour)
	if _, err := auth.Authenticate(ctx, "Bearer "+humanJWT); err == nil {
		t.Fatalf("expected expired JWT to be rejected")
	}
}
