package core

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/king-ly01/lyon-core/internal/seams"
)

type pgPageRepo struct{ seams.Repository }

type windowCheckingRepo struct{ seams.Repository }

func (r windowCheckingRepo) ListThreadEvents(ctx context.Context, id string, after int64, committed bool, limit int) ([]seams.ThreadEvent, error) {
	if after >= 1000 {
		cp, err := r.GetLatestCheckpoint(ctx, id)
		if err != nil || cp == nil || after-cp.Seq >= 1000 {
			return nil, fmt.Errorf("unbounded history before page at %d", after)
		}
	}
	return r.Repository.ListThreadEvents(ctx, id, after, committed, limit)
}

func TestContextRollingWindow(t *testing.T) {
	e := setupTestEnv(t, "CLOUD", nil)
	ctx := t.Context()
	e.brain.Repo = windowCheckingRepo{e.repo}
	lt := seams.LeasedThread{ThreadID: e.threadID, UserID: e.userID}
	for i := range 3501 {
		turn, content := "old", "history"
		if i == 3500 {
			turn, content = "active", "active question"
		}
		payload, _ := json.Marshal(ThreadEventPayload{Content: content})
		if _, err := e.repo.AppendThreadEvent(ctx, nil, seams.ThreadEvent{ThreadID: e.threadID, UserID: e.userID, TurnID: turn, Kind: "user_message", Status: "COMMITTED", Payload: payload}); err != nil {
			t.Fatal(err)
		}
	}
	th, _ := e.repo.GetThread(ctx, e.threadID)
	req, compacted, err := e.brain.buildContextAndCompactForTurn(ctx, nil, lt, th, nil, "active", false)
	if err != nil || !compacted || len(req.Messages) > 1002 || !strings.HasSuffix(req.Messages[len(req.Messages)-1].Content, "active question") {
		t.Fatalf("rolling compaction lost question or exceeded window: compacted=%v err=%v", compacted, err)
	}
}

func TestContextOversizedActiveTurn(t *testing.T) {
	for _, force := range []bool{false, true} {
		t.Run(fmt.Sprintf("force=%t", force), func(t *testing.T) {
			e := setupTestEnv(t, "CLOUD", func(c *BrainConfig) {
				if !force {
					c.ContextWindowTokens = 4096
				}
			})
			ctx := t.Context()
			lt := seams.LeasedThread{ThreadID: e.threadID, UserID: e.userID}
			add := func(kind string, p ThreadEventPayload) {
				t.Helper()
				payload, _ := json.Marshal(p)
				if _, err := e.repo.AppendThreadEvent(ctx, nil, seams.ThreadEvent{ThreadID: e.threadID, UserID: e.userID, TurnID: "active", Kind: kind, Status: "COMMITTED", Payload: payload}); err != nil {
					t.Fatal(err)
				}
			}
			add("system_event", ThreadEventPayload{Content: "baseline"})
			if err := e.repo.SaveCheckpoint(ctx, nil, seams.Checkpoint{ThreadID: e.threadID, UserID: e.userID, Seq: 1, StateJSON: json.RawMessage(`{"summary":"baseline"}`)}); err != nil {
				t.Fatal(err)
			}
			const question = "  Compare results.\nKeep the exact wording!  "
			add("user_message", ThreadEventPayload{Content: question})
			for i := range 8 {
				id := fmt.Sprint(i)
				add("assistant_message", ThreadEventPayload{ToolCalls: []seams.ModelToolCall{{ID: id, Name: "web_search", Arguments: json.RawMessage(`{}`)}}})
				add("tool_result", ThreadEventPayload{ToolCallID: id, Content: strings.Repeat("x", 3000)})
			}
			th, _ := e.repo.GetThread(ctx, e.threadID)
			for pass := range 2 {
				req, compacted, err := e.brain.buildContextAndCompactForTurn(ctx, nil, lt, th, nil, "active", force && pass == 0)
				if err != nil || compacted != (pass == 0) {
					t.Fatalf("pass=%d compacted=%v err=%v", pass, compacted, err)
				}
				msgs := req.Messages
				if len(msgs) < 5 || len(msgs) > 7 || msgs[2].Role != "user" || !strings.HasSuffix(msgs[2].Content, question) || msgs[len(msgs)-1].ToolCallID != "7" {
					t.Fatal("lost question or recent tool round")
				}
				for i := 3; i < len(msgs); i += 2 {
					if i+1 >= len(msgs) || len(msgs[i].ToolCalls) != 1 || msgs[i+1].Role != "tool" || msgs[i].ToolCalls[0].ID != msgs[i+1].ToolCallID {
						t.Fatal("broken tool pair")
					}
				}
			}
		})
	}
}

func (r pgPageRepo) ListThreadEvents(ctx context.Context, id string, after int64, committed bool, limit int) ([]seams.ThreadEvent, error) {
	if limit <= 0 {
		limit = 500
	}
	return r.Repository.ListThreadEvents(ctx, id, after, committed, limit)
}

func TestContextAfterCheckpointPGPages(t *testing.T) {
	for _, scenario := range []string{"question650", "pair500_501"} {
		t.Run(scenario, func(t *testing.T) {
			e := setupTestEnv(t, "CLOUD", nil)
			ctx := t.Context()
			e.brain.Repo = pgPageRepo{e.repo}
			lt := seams.LeasedThread{ThreadID: e.threadID, UserID: e.userID}
			appendEvent := func(turn, kind, payload string) {
				t.Helper()
				if _, err := e.repo.AppendThreadEvent(ctx, nil, seams.ThreadEvent{ThreadID: e.threadID, UserID: e.userID, TurnID: turn, Kind: kind, Status: "COMMITTED", Payload: json.RawMessage(payload)}); err != nil {
					t.Fatal(err)
				}
			}
			appendEvent("old", "user_message", `{"content":"before checkpoint"}`)
			if err := e.repo.SaveCheckpoint(ctx, nil, seams.Checkpoint{ThreadID: e.threadID, UserID: e.userID, Seq: 1, StateJSON: json.RawMessage(`{"summary":"baseline"}`)}); err != nil {
				t.Fatal(err)
			}
			pair := scenario == "pair500_501"
			count := 649
			if pair {
				count = 498
			}
			for range count {
				appendEvent("old", "user_message", `{"content":"earlier"}`)
			}
			appendEvent("active", "user_message", `{"content":"active question"}`)
			if pair {
				appendEvent("active", "assistant_message", `{"tool_calls":[{"id":"lookup","name":"web_search","arguments":{}}]}`)
				appendEvent("active", "tool_result", `{"tool_call_id":"lookup","content":"evidence"}`)
			}
			th, _ := e.repo.GetThread(ctx, e.threadID)
			bot, _ := e.repo.GetBotByThread(ctx, e.threadID)
			for pass, force := range []bool{false, true, false} {
				req, compacted, err := e.brain.buildContextAndCompactForTurn(ctx, nil, lt, th, bot, "active", force)
				if err != nil || compacted != force {
					t.Fatalf("force=%v compacted=%v err=%v", force, compacted, err)
				}
				msgs := req.Messages
				last := len(msgs) - 1
				if pair {
					if msgs[last].ToolCallID != "lookup" || msgs[last].Content != "evidence" || len(msgs[last-1].ToolCalls) != 1 || msgs[last-1].ToolCalls[0].ID != "lookup" {
						t.Fatal("lost tool pair across page boundary")
					}
					last -= 2
				}
				if msgs[last].Role != "user" || !strings.Contains(msgs[last].Content, "active question") {
					t.Fatal("lost active question")
				}
				if pass == 0 && (last != count+2 || !strings.Contains(msgs[1].Content, "baseline")) {
					t.Fatal("unexpected checkpoint or event count")
				}
			}
		})
	}
}
