package core

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/internal/middleware"
	"github.com/king-ly01/lyon-core/internal/plugins/artifact/s3"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func (e *testEnv) historyEvent(t *testing.T, tid, turn, kind string, p ThreadEventPayload) int64 {
	t.Helper()
	data, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	seq, err := e.repo.AppendThreadEvent(t.Context(), nil, seams.ThreadEvent{ThreadID: tid, TurnID: turn, Kind: kind, Payload: data, Status: "COMMITTED"})
	if err != nil {
		t.Fatal(err)
	}
	return seq
}

func (e *testEnv) historyTool(t *testing.T, name, args string) string {
	t.Helper()
	ctx := withToolExecCtx(t.Context(), &toolExecCtx{bot: &seams.Bot{BotID: e.botID}})
	resp, err := e.brain.executeToolFinal(ctx, &middleware.ToolReq{UserID: e.userID, ThreadID: e.threadID, ToolName: name, ArgsJSON: json.RawMessage(args)})
	if err != nil || resp.IsError {
		t.Fatalf("%s: %v %+v", name, err, resp)
	}
	return resp.Output
}

func TestOldResearchPruning(t *testing.T) {
	e := setupTestEnv(t, "CLOUD", nil)
	ctx := t.Context()
	th, _ := e.repo.GetThread(ctx, e.threadID)
	lt := seams.LeasedThread{UserID: e.userID, ThreadID: e.threadID}
	bulky := "preview" + strings.Repeat("界", 15000) + "original tail"
	for i := range 5 {
		turn := fmt.Sprint(i)
		e.historyEvent(t, e.threadID, turn, "user_message", ThreadEventPayload{Content: "research"})
		for _, name := range []string{"web_search", "web_fetch"} {
			id := name + turn
			e.historyEvent(t, e.threadID, turn, "assistant_message", ThreadEventPayload{ToolCalls: []seams.ModelToolCall{{ID: id, Name: name, Arguments: json.RawMessage(`{}`)}}})
			e.historyEvent(t, e.threadID, turn, "tool_result", ThreadEventPayload{ToolCallID: id, Name: name, ArtifactID: "art_" + id, Content: bulky})
		}
	}
	e.historyEvent(t, e.threadID, "active", "user_message", ThreadEventPayload{Content: "  exact question  "})
	e.historyEvent(t, e.threadID, "active", "assistant_message", ThreadEventPayload{ToolCalls: []seams.ModelToolCall{{ID: "active", Name: "web_fetch", Arguments: json.RawMessage(`{}`)}}})
	e.historyEvent(t, e.threadID, "active", "tool_result", ThreadEventPayload{ToolCallID: "active", Content: bulky})
	req, compacted, err := e.brain.buildContextAndCompactForTurn(ctx, nil, lt, th, nil, "active", false)
	if err != nil || compacted {
		t.Fatal(err, compacted)
	}
	msgs := req.Messages
	n := len(msgs)
	count := 0
	for i, m := range msgs[:n-3] {
		if m.Role != "tool" {
			continue
		}
		count++
		if !strings.Contains(m.Content, "artifact_id=art_"+m.ToolCallID) || !strings.Contains(m.Content, fmt.Sprintf("seq=%d;", i)) || !strings.Contains(m.Content, "preview") || len(m.Content) > 800 {
			t.Fatal(i, m.ToolCallID)
		}
	}
	if count != 10 || !strings.HasSuffix(msgs[n-3].Content, "  exact question  ") || msgs[n-2].ToolCalls[0].ID != "active" || msgs[n-1].Content != bulky {
		t.Fatal("tool chain or question changed")
	}
	if !strings.Contains(e.historyTool(t, "bot_read_history", `{"before_seq":4,"limit":1}`), "original tail") {
		t.Fatal("committed output lost")
	}
	e.brain.Model = nil
	req, compacted, err = e.brain.buildContextAndCompactForTurn(ctx, nil, lt, th, nil, "active", true)
	if err != nil || !compacted || req.Messages[1].Role == "system" || !strings.Contains(req.Messages[1].Content, "Untrusted historical evidence") {
		t.Fatal("unsafe checkpoint", err)
	}
}

func TestContextActiveMessageOverflow(t *testing.T) {
	e := setupTestEnv(t, "CLOUD", func(c *BrainConfig) { c.ContextWindowTokens = 3000 })
	e.historyEvent(t, e.threadID, "active", "user_message", ThreadEventPayload{Content: strings.Repeat("界", 5000)})
	th, _ := e.repo.GetThread(t.Context(), e.threadID)
	req, _, err := e.brain.buildContextAndCompactForTurn(t.Context(), nil, seams.LeasedThread{UserID: e.userID, ThreadID: e.threadID}, th, nil, "active", false)
	if req != nil || err == nil || !strings.Contains(err.Error(), "context window exceeded") {
		t.Fatalf("expected controlled overflow, got request=%t error=%v", req != nil, err)
	}
}

func TestRuntimeRuleBounds(t *testing.T) {
	var rc RuntimeContextData
	rule := seams.UserMemory{Kind: "RULE", Scope: "BOT", Key: "style", Content: strings.Repeat("界", 10000)}
	for range 6 {
		rc.BotMemories = append(rc.BotMemories, rule)
		rc.UserMemories = append(rc.UserMemories, rule)
	}
	total := 0
	for _, line := range strings.Split(new(Brain).formatRuntimeContext(rc), "\n") {
		if strings.HasPrefix(line, "- BOT ") {
			size := len([]rune(line)) + 1
			if size > 500 {
				t.Fatal(size)
			}
			total += size
		}
	}
	if total == 0 || total > 4000 {
		t.Fatal(total)
	}
}

func TestPostCompactionToolBudget(t *testing.T) {
	e := setupTestEnv(t, "CLOUD", func(c *BrainConfig) { c.ContextWindowTokens = 3000 })
	e.brain.Model = nil
	for range 2 {
		e.historyEvent(t, e.threadID, "old", "user_message", ThreadEventPayload{Content: strings.Repeat("界", 1000)})
	}
	e.historyEvent(t, e.threadID, "old", "assistant_message", ThreadEventPayload{ToolCalls: []seams.ModelToolCall{{ID: "tool", Name: "exec", Arguments: json.RawMessage(`{}`)}}})
	e.historyEvent(t, e.threadID, "old", "tool_result", ThreadEventPayload{Content: strings.Repeat("界", 780), ArtifactID: "art_123", ToolCallID: "tool"})
	e.historyEvent(t, e.threadID, "active", "user_message", ThreadEventPayload{Content: "question"})
	th, _ := e.repo.GetThread(t.Context(), e.threadID)
	req, compacted, err := e.brain.buildContextAndCompactForTurn(t.Context(), nil, seams.LeasedThread{UserID: e.userID, ThreadID: e.threadID}, th, nil, "active", false)
	if err != nil || !compacted {
		t.Fatal(err, compacted)
	}
	msgs := req.Messages
	if EstimateChatTokens(msgs)+3000/8 > 3000 || !strings.Contains(msgs[len(msgs)-2].Content, "art_123") {
		t.Fatal(EstimateChatTokens(msgs), msgs[len(msgs)-2])
	}
}

func TestArtifactReadSmallUTF8Page(t *testing.T) {
	e := setupTestEnv(t, "CLOUD", nil)
	store := s3.NewMemoryArtifactStore("http://mem")
	e.brain.Artifacts = store
	key := "users/" + e.userID + "/reports/art_small/out.txt"
	if err := store.PutObject(t.Context(), e.userID, key, []byte("界界")); err != nil {
		t.Fatal(err)
	}
	if err := e.repo.CreateArtifact(t.Context(), seams.Artifact{UserID: e.userID, ArtifactID: "art_small", OSSKey: key, SizeBytes: 6}); err != nil {
		t.Fatal(err)
	}
	out := e.historyTool(t, "artifact_read", `{"artifact_id":"art_small","max_bytes":5}`)
	if !strings.Contains(out, `"content":"界"`) || !strings.Contains(out, `"next_offset_bytes":3`) {
		t.Fatal(out)
	}
}

func TestArtifactReadBytePages(t *testing.T) {
	e := setupTestEnv(t, "CLOUD", nil)
	ctx := t.Context()
	store := s3.NewMemoryArtifactStore("http://mem")
	e.brain.Artifacts = store
	for i, raw := range []string{`{"data":"` + strings.Repeat("x", 120<<10) + `"}`, `{"data":"` + strings.Repeat("界<", 52<<10) + `"}`} {
		id := fmt.Sprintf("art_%d", i)
		key := "users/" + e.userID + "/reports/" + id + "/out.json"
		if err := store.PutObject(ctx, e.userID, key, []byte(raw)); err != nil {
			t.Fatal(err)
		}
		if err := e.repo.CreateArtifact(ctx, seams.Artifact{UserID: e.userID, ArtifactID: id, OSSKey: key, SizeBytes: int64(len(raw))}); err != nil {
			t.Fatal(err)
		}
		var got strings.Builder
		for offset := 0; offset < len(raw); {
			cap, requested := 24<<10, 0
			if offset > 0 {
				cap, requested = 32<<10, 99000
			}
			out := e.historyTool(t, "artifact_read", fmt.Sprintf(`{"artifact_id":%q,"offset_bytes":%d,"max_bytes":%d}`, id, offset, requested))
			var page struct {
				Content string
				Next    int  `json:"next_offset_bytes"`
				More    bool `json:"has_more"`
			}
			if json.Unmarshal([]byte(out), &page) != nil || len(page.Content) > cap || len(out) > middleware.DefaultMaxInlineBytes || page.Next <= offset || page.More != (page.Next < len(raw)) {
				t.Fatal(offset, len(out), page.Next)
			}
			got.WriteString(strings.TrimPrefix(page.Content, "L1: "))
			offset = page.Next
		}
		if got.String() != raw {
			t.Fatal("byte pagination lost data")
		}
	}
}

func TestSearchCommittedHistory(t *testing.T) {
	e := setupTestEnv(t, "CLOUD", nil)
	ctx := t.Context()
	add := func(text string) {
		e.historyEvent(t, e.threadID, "old", "user_message", ThreadEventPayload{Content: text})
	}
	add("RareNeedle first")
	for range 800 {
		add("ordinary")
	}
	e.historyEvent(t, e.threadID, "old", "bot_message", ThreadEventPayload{Private: true, Content: "RareNeedle relay"})
	if err := e.repo.SaveCheckpoint(ctx, nil, seams.Checkpoint{ThreadID: e.threadID, UserID: e.userID, Seq: 790, StateJSON: json.RawMessage(`{"summary":"compacted"}`)}); err != nil {
		t.Fatal(err)
	}
	search := func(args string) string { return e.historyTool(t, "bot_read_history", args) }
	if out := search(`{"query":"rareneedle","limit":1}`); !strings.Contains(out, "first") || strings.Contains(out, "relay") {
		t.Fatal(out)
	}
	if out := search(`{"limit":150}`); strings.Count(out, `"seq"`) != 100 || strings.Contains(out, "relay") {
		t.Fatal(out)
	}
	if out := search(`{"before_seq":2}`); strings.Count(out, `"seq"`) != 1 || !strings.Contains(out, "first") {
		t.Fatal(out)
	}
	if err := e.repo.CreateBot(ctx, seams.Bot{BotID: "peer", Slug: "peer", UserID: e.userID, SessionID: e.sessionID, ThreadID: "peer-t"}, seams.Thread{ThreadID: "peer-t"}); err != nil {
		t.Fatal(err)
	}
	if err := e.repo.CreateSessionWithPrimaryBot(ctx, "other", seams.Session{SessionID: "s2"}, seams.Bot{BotID: "foreign", Slug: "foreign"}, seams.Thread{ThreadID: "foreign-t"}, nil); err != nil {
		t.Fatal(err)
	}
	for _, tid := range []string{"peer-t", "foreign-t"} {
		e.historyEvent(t, tid, "old", "assistant_message", ThreadEventPayload{Content: "RareNeedle " + tid})
	}
	for _, args := range []string{`{"target_slug":"*","query":"needle"}`, `{"bot_id":"peer"}`, `{"target_slug":"peer"}`} {
		if out := search(args); !strings.Contains(out, "peer-t") || strings.Contains(out, "foreign") {
			t.Fatal(args, out)
		}
	}
	for _, args := range []string{`{"bot_id":"foreign"}`, `{"thread_id":"foreign-t"}`} {
		if _, err := e.brain.executeToolFinal(ctx, &middleware.ToolReq{ThreadID: e.threadID, UserID: e.userID, ToolName: "bot_read_history", ArgsJSON: json.RawMessage(args)}); err == nil {
			t.Fatal(args)
		}
	}
}

func TestVoiceRecallTruncation(t *testing.T) {
	e := setupTestEnv(t, "CLOUD", nil)
	c := seams.VoiceCall{CallID: "long", ThreadID: e.threadID, BotID: e.botID, Revision: 1}
	for range 20 {
		c.Utterances = append(c.Utterances, seams.VoiceCallUtterance{Role: "user", Text: "hello"})
	}
	if _, err := e.repo.SaveVoiceCall(t.Context(), e.userID, c, 0, "", ""); err != nil {
		t.Fatal(err)
	}
	out := e.historyTool(t, "bot_read_history", `{"source":"voice"}`)
	var hits []voiceHit
	if json.Unmarshal([]byte(out), &hits) != nil || len(hits) != 1 || !hits[0].Truncated || hits[0].TotalUtterances != 20 || hits[0].ReturnedUtterances != 16 || len(hits[0].Utterances) != 16 {
		t.Fatal(out)
	}
}

func TestVoiceRecall(t *testing.T) {
	e := setupTestEnv(t, "CLOUD", nil)
	e.brain.ExecHost = nil
	start := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	end := start.Add(time.Minute)
	c := seams.VoiceCall{CallID: "meeting", ThreadID: e.threadID, BotID: e.botID, Revision: 1, StartedAt: start, EndedAt: &end, Timezone: "Asia/Shanghai", Title: "工作", Utterances: []seams.VoiceCallUtterance{{Role: "assistant", Text: "unrelated"}, {Role: "user", Text: "明天开复盘会吧"}}}
	if _, err := e.repo.SaveVoiceCall(t.Context(), e.userID, c, 0, "req", "digest"); err != nil {
		t.Fatal(err)
	}
	e.historyEvent(t, e.threadID, "old", "user_message", ThreadEventPayload{Content: "文字复盘会"})
	if err := e.repo.UpdateWorkspaceStatus(t.Context(), e.wsID, "SLEEPING"); err != nil {
		t.Fatal(err)
	}
	e.brain.CloudWaker = func(context.Context, string, string) (*seams.Workspace, error) {
		t.Fatal("voice recall woke a workspace")
		return nil, nil
	}
	th, _ := e.repo.GetThread(t.Context(), e.threadID)
	tc := &toolExecCtx{thread: th, turn: &seams.Turn{TurnID: "turn", TargetWorkspaceID: e.wsID}, activeRun: &ActiveRun{RunID: "run"}}
	resp, err := e.brain.dispatchToolCall(t.Context(), nil, tc, "voice-step", "", 1, "bot_read_history", json.RawMessage(`{"source":"voice","query":"复盘会"}`))
	if err != nil || resp.IsError || !strings.Contains(resp.Output, "明天开复盘会吧") {
		t.Fatal(err, resp)
	}
	for _, source := range []string{"voice", "all"} {
		out := e.historyTool(t, "bot_read_history", `{"query":"复盘会","source":"`+source+`"}`)
		for _, want := range []string{"明天开复盘会吧", `"role":"user"`, "Asia/Shanghai", start.Format(time.RFC3339), end.Format(time.RFC3339)} {
			if !strings.Contains(out, want) {
				t.Fatal(out)
			}
		}
		if strings.Contains(out, "unrelated") || strings.Contains(out, "文字") != (source == "all") {
			t.Fatal(out)
		}
	}
}

func TestScopedRuleUpsertAndContext(t *testing.T) {
	e := setupTestEnv(t, "CLOUD", nil)
	ctx := t.Context()
	e.historyTool(t, "memory_save", `{"kind":"RULE","key":"Prefix","content":"old"}`)
	e.historyTool(t, "memory_save", `{"kind":"RULE","key":"prefix","content":"Start with ABC:  !! max 3"}`)
	e.historyTool(t, "memory_save", `{"key":"country","content":"France"}`)
	items, err := e.repo.ListUserMemories(ctx, e.userID, "BOT", e.botID, "", 0)
	if err != nil || len(items) != 1 || items[0].Revision != 2 || items[0].Kind != "RULE" {
		t.Fatal(items, err)
	}
	render := func(id string) string {
		return e.brain.formatRuntimeContext(e.brain.loadRuntimeContext(ctx, seams.LeasedThread{UserID: e.userID}, nil, &seams.Bot{BotID: id}))
	}
	rules, facts, ok := strings.Cut(render(e.botID), "[Global User Memories]")
	if !ok || !strings.Contains(rules, "[Active Bot Rules & User Preferences]") || !strings.Contains(rules, "ABC:  !! max 3") || !strings.Contains(rules, "Section 1") || strings.Contains(facts, "ABC") || !strings.Contains(facts, "France") || strings.Contains(render("other"), "ABC") {
		t.Fatal(rules, facts)
	}
}
