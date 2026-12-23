package core

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/king-ly01/lyon-core/internal/plugins/store/memory"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestBrainResolvesDefaultModelToConnectedUserModel(t *testing.T) {
	ctx := context.Background()
	repo := memory.New()

	b := NewBrain(BrainConfig{NodeID: "brain-def"}, BrainDeps{
		Repo: repo,
		Model: staticListModel{models: []seams.ModelInfo{
			{ID: "my-provider/gpt-5", Source: "db", IsDefault: false},
			{ID: "lyon-mock-1", Source: "env", IsDefault: false},
		}},
	})

	sess := seams.Session{SessionID: "s_def", UserID: "u_def", Status: "OPEN"}
	bot := seams.Bot{
		BotID:           "bot_def",
		UserID:          "u_def",
		SessionID:       "s_def",
		ThreadID:        "th_def",
		MainThreadID:    "th_def",
		Slug:            "main",
		IsPrimary:       true,
		LifecycleStatus: "ACTIVE",
		ProfileJSON:     json.RawMessage(`{"model":"default"}`),
	}
	th := seams.Thread{
		ThreadID:        "th_def",
		UserID:          "u_def",
		SessionID:       "s_def",
		AgentName:       "main",
		Kind:            "BOT_MAIN",
		LifecycleStatus: "ACTIVE",
		OwnerBotID:      "bot_def",
	}
	if err := repo.CreateSessionWithPrimaryBot(ctx, "u_def", sess, bot, th, nil); err != nil {
		t.Fatalf("CreateSessionWithPrimaryBot: %v", err)
	}

	req, _, err := b.buildContextAndCompactForTurn(ctx, nil, seams.LeasedThread{
		ThreadID: "th_def",
		UserID:   "u_def",
	}, &th, &bot, "", false)
	if err != nil {
		t.Fatalf("buildContextAndCompactForTurn: %v", err)
	}
	if req.Model != "my-provider/gpt-5" {
		t.Fatalf("expected \"default\" resolved to connected DB model my-provider/gpt-5, got %q", req.Model)
	}
}
