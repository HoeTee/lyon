package core

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/internal/seams"
)

type pausedProgressRepo struct {
	seams.Repository
	queued, release chan struct{}
}

func (r *pausedProgressRepo) AppendUserFeed(ctx context.Context, user, kind string, payload []byte) (int64, error) {
	var p botProgress
	if kind == "bot.progress" && json.Unmarshal(payload, &p) == nil && p.Status == "QUEUED" {
		close(r.queued)
		select {
		case <-r.release:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	return r.Repository.AppendUserFeed(ctx, user, kind, payload)
}

func TestProgressPublicationFollowsCAS(t *testing.T) {
	e := setupTestEnv(t, "CLOUD", nil)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	r := &pausedProgressRepo{e.repo, make(chan struct{}), make(chan struct{})}
	e.brain.Repo = r
	turn := &seams.Turn{ThreadID: e.threadID, UserID: e.userID, TurnID: "peer", Status: "RUNNING"}
	go e.brain.progress(ctx, turn, "QUEUED", "")
	select {
	case <-r.queued:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := e.repo.CreateTurn(ctx, nil, *turn); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.brain.setProgress(ctx, turn, "RUNNING", "thinking", "", true)
	}()
	select {
	case <-done:
		t.Fatal("RUNNING overtook a pending QUEUED append")
	case <-time.After(50 * time.Millisecond):
	}
	close(r.release)
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	feed, _ := e.repo.ListUserFeed(ctx, e.userID, 0, 100)
	var got []botProgress
	for _, ev := range feed {
		var p botProgress
		if ev.Kind == "bot.progress" && json.Unmarshal(ev.Payload, &p) == nil {
			got = append(got, p)
		}
	}
	bot, _ := e.repo.GetBot(ctx, e.userID, e.botID)
	var stored botProgress
	if len(got) != 2 || got[0].Status != "QUEUED" || got[1].Status != "RUNNING" || !got[1].UpdatedAt.After(got[0].UpdatedAt) || json.Unmarshal(bot.ProgressJSON, &stored) != nil || stored != got[1] {
		t.Fatalf("progress feed diverged: %+v", got)
	}
}

func TestLiveProgressAndPeerStream(t *testing.T) {
	e := setupTestEnv(t, "CLOUD", nil)
	ctx := t.Context()
	peer := addTestPeer(t, e, "research", "research", "Research")
	release := make(chan struct{})
	e.model.OnThreadCall(peer.ThreadID, func(ctx context.Context, _ seams.ModelReq, emit func(seams.ModelChunk) error) (*seams.ModelResp, error) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-release:
		}
		_ = emit(seams.ModelChunk{Kind: "thinking", Text: "private thought"})
		return &seams.ModelResp{Text: "private completion"}, nil
	})
	for i, text := range []string{"\n  Looking   now\nsecond line", "Dispatched", "Final answer\nmore"} {
		e.model.OnThreadCall(e.threadID, func(_ context.Context, _ seams.ModelReq, emit func(seams.ModelChunk) error) (*seams.ModelResp, error) {
			_ = emit(seams.ModelChunk{Kind: "thinking", Text: "private thought"})
			_ = emit(seams.ModelChunk{Kind: "text", Text: text})
			resp := &seams.ModelResp{Text: text, Thinking: "private thought"}
			if i == 0 {
				resp.ToolCalls = []seams.ModelToolCall{{ID: "send", Name: "bot_dispatch", Arguments: json.RawMessage(`{"action":"spawn","bots":[{"slug":"research","task":"private task"}]}`)}}
			}
			if i == 1 {
				close(release)
			}
			return resp, nil
		})
	}
	runV43(t, e, "delegate")
	waitUntil(t, 4*time.Second, "synthesis", func() bool {
		bot, _ := e.repo.GetBot(ctx, e.userID, e.botID)
		return strings.Contains(string(bot.ProgressJSON), "Final answer")
	})
	feed, _ := e.repo.ListUserFeed(ctx, e.userID, 0, 100)
	phases := map[string][]string{}
	last := map[string]time.Time{}
	for _, ev := range feed {
		if ev.Kind != "bot.progress" {
			continue
		}
		var p struct {
			botProgress
			Bot string `json:"bot_id"`
		}
		if json.Unmarshal(ev.Payload, &p) != nil || strings.Contains(string(ev.Payload), "private") || !p.UpdatedAt.After(last[p.Bot]) || p.TurnID == "" {
			t.Fatal(string(ev.Payload))
		}
		last[p.Bot] = p.UpdatedAt
		phases[p.Bot] = append(phases[p.Bot], p.Status+":"+p.Action+":"+p.Summary)
	}
	parent := strings.Join(phases[e.botID], "|")
	child := strings.Join(phases[peer.BotID], "|")
	for _, want := range []string{"RUNNING:thinking:Looking now", "RUNNING:dispatching_peers:Looking now", "RUNNING:waiting_peers:Looking now", "RUNNING:synthesizing:Dispatched", "IDLE::Final answer"} {
		if !strings.Contains(parent, want) {
			t.Fatalf("missing %s: %v", want, phases)
		}
	}
	if !strings.HasPrefix(child, "QUEUED::|RUNNING:thinking:") || !strings.HasSuffix(child, "IDLE::Delegated task completed") {
		t.Fatal(child)
	}
	entries, _ := e.cache.ReadDeltaStream(ctx, e.threadID, "0-0", 0)
	var turns []string
	var kinds []string
	for _, v := range entries {
		var d struct {
			Kind string
			Turn string `json:"turn_id"`
		}
		_ = json.Unmarshal(v.Payload, &d)
		if strings.HasPrefix(d.Kind, "assistant.") {
			turns = append(turns, d.Turn)
			kinds = append(kinds, d.Kind)
		}
	}
	if len(turns) != 6 || turns[0] != turns[3] || turns[3] == turns[4] || strings.Join(kinds, ",") != strings.TrimSuffix(strings.Repeat("assistant.thinking.delta,assistant.text.delta,", 3), ",") {
		t.Fatal(turns, kinds)
	}
}

func TestProgressOwnershipAndReplyPayload(t *testing.T) {
	e := setupTestEnv(t, "CLOUD", nil)
	ctx := t.Context()
	turn := &seams.Turn{ThreadID: e.threadID, UserID: e.userID, TurnID: "current", Status: "RUNNING"}
	if err := e.repo.CreateTurn(ctx, nil, *turn); err != nil {
		t.Fatal(err)
	}
	e.brain.setProgress(ctx, turn, "RUNNING", "thinking", "", true)
	for _, action := range []string{"searching", "searching", "writing_file", "unsafe"} {
		e.brain.setProgress(ctx, turn, "RUNNING", action, "", false)
	}
	stale := *turn
	stale.TurnID = "other"
	e.brain.progress(ctx, &stale, "IDLE", "stale")
	e.brain.progress(ctx, turn, "PAUSED", "")
	e.brain.setProgress(ctx, turn, "RUNNING", "thinking", "", false)
	feed, _ := e.repo.ListUserFeed(ctx, e.userID, 0, 50)
	var got []string
	for _, event := range feed {
		if event.Kind == "bot.progress" {
			var p botProgress
			_ = json.Unmarshal(event.Payload, &p)
			got = append(got, p.Status+":"+p.Action)
		}
	}
	if strings.Join(got, ",") != "RUNNING:thinking,RUNNING:searching,RUNNING:writing_file,PAUSED:" {
		t.Fatal(got)
	}
	lt := seams.LeasedThread{ThreadID: e.threadID, UserID: e.userID}
	if err := e.brain.appendUserMessageEvent(ctx, nil, lt, turn.TurnID, "user_message", "body", 0, json.RawMessage(`{"reply_to":{"message_id":"1","excerpt":"quoted"}}`)); err != nil {
		t.Fatal(err)
	}
	ev := waitV43Event(t, e, "user_message")
	var p ThreadEventPayload
	if json.Unmarshal(ev.Payload, &p) != nil || p.ReplyTo == nil || p.ReplyTo.MessageID != "1" || p.ReplyTo.Excerpt != "quoted" || p.Content != "body" {
		t.Fatal(string(ev.Payload))
	}
}
