package core

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestQuickLookupPrompt(t *testing.T) {
	prompt := BuildImmutableSystemPrompt(nil, nil)
	for _, rule := range []string{"weather, definitions, quick facts, current dates or prices", "authoritative and complete", "one web_search", "without web_fetch", "independent web_fetch calls in parallel", "no intermediate messages", "read primary sources in full"} {
		if !strings.Contains(prompt, rule) {
			t.Errorf("missing research guidance: %q", rule)
		}
	}
}

func TestIntentAndToolDetails(t *testing.T) {
	for input, want := range map[string]ProgressDetail{
		"12 × 4?": {Operation: "calculate"}, "what is 1 + 2?": {Operation: "calculate"},
		"北京今天天气怎么样？": {Operation: "weather_lookup", Subject: "北京"}, "Weather in New York today?": {Operation: "weather_lookup", Subject: "New York"},
	} {
		if got := intentDetail(input); got == nil || *got != want {
			t.Errorf("%s: %+v", input, got)
		}
	}
	for _, input := range []string{"check the latest posts", "please store 2+2", "review the weather app", "weather app design", "2026-12-31", "hello"} {
		if d := intentDetail(input); d != nil {
			t.Errorf("unexpected claim for %s: %+v", input, d)
		}
	}
	for _, tc := range []struct{ name, args, op, subject string }{
		{"web_search", `{"query":"site:x.com Ada Lovelace latest posts"}`, "social_search", "Ada Lovelace"},
		{"web_search", `{"query":"who is Grace Hopper"}`, "social_search", "Grace Hopper"},
		{"web_search", `{"query":"Paris weather"}`, "weather_lookup", "Paris"},
		{"web_search", `{"query":"latest space exploration news"}`, "web_search", ""},
		{"web_search", `{"query":"@ada_42 latest posts"}`, "social_search", "ada_42"},
		{"bot_read_history", `{"query":"sensitive","source":"voice"}`, "voice_history", ""},
		{"bot_read_history", `{"query":"sensitive"}`, "history_search", ""},
		{"bot_read_history", `{}`, "history_read", ""},
		{"bot_read_history", `{"source":"all","query":"sensitive"}`, "history_search", ""},
	} {
		if d := toolDetail(tc.name, json.RawMessage(tc.args)); d == nil || d.Operation != tc.op || d.Subject != tc.subject {
			t.Errorf("%s: %+v", tc.op, d)
		}
	}
	for op, names := range map[string][]string{
		"web_fetch":      {"web_fetch"},
		"memory_save":    {"memory_save"},
		"memory_recall":  {"memory_recall"},
		"image_read":     {"desktop_screenshot", "desktop_action"},
		"file_read":      {"fs_read", "fs_tree", "fs_search", "artifact_read"},
		"file_write":     {"fs_write", "apply_patch"},
		"run_command":    {"exec", "exec_pty"},
		"dispatch_peers": {"bot_dispatch", "swarm_spawn"},
	} {
		for _, name := range names {
			if d := toolDetail(name, json.RawMessage(`{"query":"sensitive","path":"/home/user","command":"echo hello"}`)); d == nil || d.Operation != op || d.Subject != "" {
				t.Errorf("%s: %+v", name, d)
			}
		}
	}
	for _, input := range []string{"https://x.com/person", "/home/user", "site:example.org hello", "cat /etc/hosts", "echo hello", "weather in secret city", "twitter bearer token", "a query with too many words", strings.Repeat("字", 49)} {
		if d := searchDetail(input); d.Subject != "" {
			t.Errorf("unsafe subject for %q", input)
		}
	}
}

func TestWebSearchOmitsSensitiveTopics(t *testing.T) {
	for _, query := range []string{"confidential acquisition plans", "latest confidential acquisition plans news", "search for employee medical records", "news about pending layoffs", "内部收购计划最新消息"} {
		args, _ := json.Marshal(map[string]string{"query": query})
		if got := toolDetail("web_search", args); got == nil || *got != (ProgressDetail{Operation: "web_search"}) {
			t.Errorf("unexpected search detail: %+v", got)
		}
	}
}

func TestProgressTurnIsolation(t *testing.T) {
	for _, status := range []string{"QUEUED", "RUNNING"} {
		t.Run(status, func(t *testing.T) {
			e := setupTestEnv(t, "CLOUD", nil)
			ctx := t.Context()
			old := botProgress{TurnID: "prior", Status: "IDLE", Summary: "previous", ProgressDetail: &ProgressDetail{Operation: "file_read"}, UpdatedAt: time.Now().UTC().Add(time.Hour)}
			data, _ := json.Marshal(old)
			bot, err := e.repo.GetBot(ctx, e.userID, e.botID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := e.repo.UpdateBot(ctx, e.userID, e.botID, nil, data, nil, seams.BotPatch{ExpectedProgress: bot.ProgressJSON}); err != nil {
				t.Fatal(err)
			}
			if _, err := e.repo.AppendThreadEvent(ctx, nil, seams.ThreadEvent{ThreadID: e.threadID, Kind: "assistant_message", Payload: json.RawMessage(`{"content":"reply"}`)}); err != nil {
				t.Fatal(err)
			}
			read := func() botProgress {
				t.Helper()
				bot, err := e.repo.GetBot(ctx, e.userID, e.botID)
				var p botProgress
				if err != nil || json.Unmarshal(bot.ProgressJSON, &p) != nil {
					t.Fatal("progress unavailable", err)
				}
				return p
			}
			prior := read()
			turn := &seams.Turn{ThreadID: e.threadID, TurnID: "new", UserID: e.userID, Status: "RUNNING"}
			if status == "QUEUED" {
				e.brain.progress(ctx, turn, status, "")
			} else {
				if err := e.repo.CreateTurn(ctx, nil, *turn); err != nil {
					t.Fatal(err)
				}
				e.brain.setProgress(ctx, turn, status, "thinking", "", true)
			}
			got := read()
			if got.Status != status || got.TurnID != "new" || got.Summary != "" || got.ProgressDetail != nil || got.LastReplySeq != 1 || got.LastReplyAt != prior.LastReplyAt || !got.UpdatedAt.After(prior.UpdatedAt) {
				t.Fatal(got)
			}
			if status == "RUNNING" {
				e.brain.setProgress(ctx, turn, status, "searching", "working", false)
				e.brain.setProgress(ctx, turn, status, "synthesizing", "", false)
				if p := read(); p.Summary != "working" || p.ProgressDetail == nil || p.ProgressDetail.Operation != "synthesize" {
					t.Fatal(p)
				}
				e.brain.progress(ctx, turn, "FAILED", "")
				if p := read(); p.Action != "" || p.ProgressDetail != nil {
					t.Fatal(p)
				}
			}
		})
	}
}

func TestEvidenceProgressThroughModelReturn(t *testing.T) {
	e := setupTestEnv(t, "CLOUD", nil)
	e.model.OnThreadCall(e.threadID, func(context.Context, seams.ModelReq, func(seams.ModelChunk) error) (*seams.ModelResp, error) {
		return &seams.ModelResp{Text: "Checking", ToolCalls: []seams.ModelToolCall{{ID: "read", Name: "fs_read", Arguments: json.RawMessage(`{"path":"notes.txt"}`)}}}, nil
	})
	runV43(t, e, "2+2")
	waitV43Event(t, e, "turn.succeeded")
	feed, err := e.repo.ListUserFeed(t.Context(), e.userID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var ops []string
	for _, event := range feed {
		if event.Kind != "bot.progress" {
			continue
		}
		var p botProgress
		if err := json.Unmarshal(event.Payload, &p); err != nil {
			t.Fatal(err)
		}
		if p.Status == "RUNNING" {
			if p.ProgressDetail == nil || p.LastReplySeq != 0 {
				t.Fatal(p)
			}
			ops = append(ops, p.Action+":"+p.ProgressDetail.Operation)
		} else if p.Status == "IDLE" && (p.ProgressDetail != nil || p.Action != "" || p.LastReplySeq != 1) {
			t.Fatal(p)
		}
	}
	if strings.Join(ops, "|") != "thinking:calculate|thinking:calculate|searching:file_read|synthesizing:synthesize" {
		t.Fatal(ops)
	}
}

func TestTimeoutProgressBoundToTarget(t *testing.T) {
	e := setupTestEnv(t, "CLOUD", nil)
	ctx := t.Context()
	peer := addTestPeer(t, e, "research", "research", "Research")
	if _, err := e.repo.UpdateBot(ctx, e.userID, peer.BotID, nil, json.RawMessage(`{"turn_id":"matching","summary":"  partial   result\nextra","other":"hidden"}`), nil); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for turn, want := range map[string]string{"matching": "(timed out; last progress: partial result)", "different": "(timed out before completion)", "": "(timed out before completion)"} {
		d, err := e.repo.CreateBotDispatch(ctx, seams.BotDispatch{UserID: e.userID, SenderBotID: e.botID, TargetBotID: peer.BotID, TargetTurnID: turn, Status: "RUNNING", RequestID: "req" + turn, DeadlineAt: &now})
		if err != nil {
			t.Fatal(err)
		}
		e.brain.sweepExpiredBotDispatches(ctx, now)
		got, err := e.repo.GetBotDispatch(ctx, d.DispatchID)
		if err != nil || got.Status != "TIMED_OUT" || got.ResultSummary != want {
			t.Fatalf("%s: %+v %v", turn, got, err)
		}
	}
}

func TestPromptDeduplicatesLegacyRoles(t *testing.T) {
	for _, profile := range []string{`{"instructions":"unique role","role_prompt":" unique role "}`, `{"system_prompt":"unique role","role_prompt":"unique role"}`, `{"instructions":"task","role_prompt":"unique role"}`} {
		prompt := BuildImmutableSystemPrompt(&seams.Bot{ProfileJSON: json.RawMessage(profile)}, nil)
		if strings.Count(prompt, "unique role") != 1 || !strings.Contains(prompt, "at most ONE") || !strings.Contains(prompt, "ZERO intermediate messages") || strings.Contains(prompt, "800–1500") {
			t.Fatal("incorrect role or response guidance")
		}
	}
}
