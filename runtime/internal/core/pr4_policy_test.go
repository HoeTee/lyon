package core

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"

	"github.com/king-ly01/lyon-core/internal/plugins/store/memory"
	"github.com/king-ly01/lyon-core/internal/seams"
)

type countingPolicyRepo struct {
	*memory.Store
	listInboxCalls     atomic.Int32
	getInterCalls      atomic.Int32
	alwaysAllowCalls   atomic.Int32
}

func (c *countingPolicyRepo) ListUserInboxItems(ctx context.Context, userID, status string) ([]seams.UserInboxItem, error) {
	c.listInboxCalls.Add(1)
	return c.Store.ListUserInboxItems(ctx, userID, status)
}

func (c *countingPolicyRepo) GetInteraction(ctx context.Context, interactionID string) (*seams.Interaction, error) {
	c.getInterCalls.Add(1)
	return c.Store.GetInteraction(ctx, interactionID)
}

func (c *countingPolicyRepo) HasSessionAlwaysAllow(ctx context.Context, userID, sessionID, botID, workspaceID, toolName string) (bool, error) {
	c.alwaysAllowCalls.Add(1)
	return c.Store.HasSessionAlwaysAllow(ctx, userID, sessionID, botID, workspaceID, toolName)
}

func TestPR4_PolicyHasSessionAlwaysAllowSingleQueryNoNPlusOne(t *testing.T) {
	ctx := context.Background()
	mem := memory.New()
	repo := &countingPolicyRepo{Store: mem}

	// Seed 25 unrelated RESOLVED approval interactions + 1 matching ALWAYS_ALLOW_IN_SESSION.
	for i := 0; i < 25; i++ {
		id := "int_noise_" + string(rune('a'+i))
		_ = mem.CreateInteraction(ctx, nil, seams.Interaction{
			InteractionID: id,
			UserID:        "u1",
			ThreadID:      "th1",
			TurnID:        "turn1",
			Kind:          "APPROVAL",
			PromptJSON:    json.RawMessage(`{"bot_id":"bot1","workspace_id":"ws1"}`),
			Status:        "RESOLVED",
			DecisionJSON:  json.RawMessage(`{"decision":"ALLOW_ONCE"}`),
		})
		_, _ = mem.OpenUserInboxItem(ctx, seams.UserInboxItem{
			ItemID:      "inb_noise_" + string(rune('a'+i)),
			UserID:      "u1",
			SessionID:   "sess1",
			ThreadID:    "th1",
			BotID:       "bot1",
			Kind:        "APPROVAL",
			DedupKey:    "noise:" + id,
			Title:       "noise",
			PayloadJSON: json.RawMessage(`{"interaction_id":"` + id + `","tool_name":"exec","bot_id":"bot1","workspace_id":"ws1"}`),
			Status:      "OPEN",
		})
		_, _ = mem.ResolveUserInboxItem(ctx, "u1", "inb_noise_"+string(rune('a'+i)), "RESOLVED", "u1")
	}

	// Add the real ALWAYS_ALLOW_IN_SESSION grant for (u1, sess1, bot1, ws1, exec).
	if err := mem.CreateInteraction(ctx, nil, seams.Interaction{
		InteractionID: "int_grant_1",
		UserID:        "u1",
		ThreadID:      "th1",
		TurnID:        "turn1",
		Kind:          "APPROVAL",
		PromptJSON:    json.RawMessage(`{"bot_id":"bot1","workspace_id":"ws1"}`),
		Status:        "RESOLVED",
		DecisionJSON:  json.RawMessage(`{"decision":"ALWAYS_ALLOW_IN_SESSION"}`),
	}); err != nil {
		t.Fatalf("CreateInteraction: %v", err)
	}
	if _, err := mem.OpenUserInboxItem(ctx, seams.UserInboxItem{
		ItemID:      "inb_grant_1",
		UserID:      "u1",
		SessionID:   "sess1",
		ThreadID:    "th1",
		BotID:       "bot1",
		Kind:        "APPROVAL",
		DedupKey:    "grant:1",
		Title:       "Approve exec",
		PayloadJSON: json.RawMessage(`{"interaction_id":"int_grant_1","tool_name":"exec","bot_id":"bot1","workspace_id":"ws1"}`),
		Status:      "OPEN",
	}); err != nil {
		t.Fatalf("OpenUserInboxItem: %v", err)
	}
	if _, err := mem.ResolveUserInboxItem(ctx, "u1", "inb_grant_1", "RESOLVED", "u1"); err != nil {
		t.Fatalf("ResolveUserInboxItem: %v", err)
	}

	pe := NewPolicyEngine(repo, nil)
	rawArgs, _ := json.Marshal(map[string]string{"command": "git commit -m ok"})

	// Matching (user, session, bot, workspace, tool) -> PolicyAllow via single HasSessionAlwaysAllow call.
	tcMatch := &toolExecCtx{bot: &seams.Bot{BotID: "bot1"}, workspaceID: "ws1"}
	dec, err := pe.Evaluate(withToolExecCtx(ctx, tcMatch), seams.PolicyEvalReq{
		UserID:        "u1",
		SessionID:     "sess1",
		ToolName:      "exec",
		ArgsJSON:      rawArgs,
		ExecutionKind: "LOCAL",
		ThreadKind:    "BOT_MAIN",
	})
	if err != nil || dec != seams.PolicyAllow {
		t.Fatalf("expected PolicyAllow for matching scope, got %s (err=%v)", dec, err)
	}
	if repo.alwaysAllowCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 HasSessionAlwaysAllow call, got %d", repo.alwaysAllowCalls.Load())
	}
	if repo.listInboxCalls.Load() != 0 || repo.getInterCalls.Load() != 0 {
		t.Fatalf("expected 0 N+1 ListUserInboxItems/GetInteraction calls, got list=%d getInter=%d",
			repo.listInboxCalls.Load(), repo.getInterCalls.Load())
	}

	// Wrong bot -> must still ASK.
	tcWrongBot := &toolExecCtx{bot: &seams.Bot{BotID: "bot2"}, workspaceID: "ws1"}
	dec, err = pe.Evaluate(withToolExecCtx(ctx, tcWrongBot), seams.PolicyEvalReq{
		UserID: "u1", SessionID: "sess1", ToolName: "exec",
		ArgsJSON: rawArgs, ExecutionKind: "LOCAL", ThreadKind: "BOT_MAIN",
	})
	if err != nil || dec != seams.PolicyAsk {
		t.Fatalf("expected PolicyAsk for different bot, got %s (err=%v)", dec, err)
	}

	// Wrong workspace -> must still ASK.
	tcWrongWS := &toolExecCtx{bot: &seams.Bot{BotID: "bot1"}, workspaceID: "ws2"}
	dec, err = pe.Evaluate(withToolExecCtx(ctx, tcWrongWS), seams.PolicyEvalReq{
		UserID: "u1", SessionID: "sess1", ToolName: "exec",
		ArgsJSON: rawArgs, ExecutionKind: "LOCAL", ThreadKind: "BOT_MAIN",
	})
	if err != nil || dec != seams.PolicyAsk {
		t.Fatalf("expected PolicyAsk for different workspace, got %s (err=%v)", dec, err)
	}

	// Wrong user -> must still ASK.
	dec, err = pe.Evaluate(withToolExecCtx(ctx, tcMatch), seams.PolicyEvalReq{
		UserID: "u2", SessionID: "sess1", ToolName: "exec",
		ArgsJSON: rawArgs, ExecutionKind: "LOCAL", ThreadKind: "BOT_MAIN",
	})
	if err != nil || dec != seams.PolicyAsk {
		t.Fatalf("expected PolicyAsk for different user, got %s (err=%v)", dec, err)
	}

	// Catastrophic command -> ALWAYS DENY even with matching grant.
	catArgs, _ := json.Marshal(map[string]string{"command": "rm -rf /"})
	dec, err = pe.Evaluate(withToolExecCtx(ctx, tcMatch), seams.PolicyEvalReq{
		UserID: "u1", SessionID: "sess1", ToolName: "exec",
		ArgsJSON: catArgs, ExecutionKind: "LOCAL", ThreadKind: "BOT_MAIN",
	})
	if err != nil || dec != seams.PolicyDeny {
		t.Fatalf("expected PolicyDeny for catastrophic command, got %s (err=%v)", dec, err)
	}
}
