package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/king-ly01/lyonex/internal/i18n"
	"github.com/king-ly01/lyonex/internal/model"
	"github.com/king-ly01/lyonex/internal/permissions"
	"github.com/king-ly01/lyonex/internal/skills"
	"github.com/king-ly01/lyonex/internal/tools"
)

type slowReadTestTool struct {
	delay time.Duration
}

func (*slowReadTestTool) Name() string                       { return "slow_read" }
func (*slowReadTestTool) Description() string                { return "Sleep then return text." }
func (*slowReadTestTool) Capability() permissions.Capability { return permissions.CapRead }
func (*slowReadTestTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}}}`)
}
func (t *slowReadTestTool) Execute(_ context.Context, raw json.RawMessage, _ *tools.Env) (string, error) {
	var args struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return "", err
	}
	time.Sleep(t.delay)
	return "slow:" + args.Text, nil
}

func findToolMessage(t *testing.T, e *Engine, id string) model.Message {
	t.Helper()
	for _, msg := range e.Messages {
		if msg.Role == "tool" && msg.ToolCallID == id {
			return msg
		}
	}
	t.Fatalf("tool message %q not found in %+v", id, e.Messages)
	return model.Message{}
}

func toolMessages(e *Engine) []model.Message {
	out := make([]model.Message, 0, len(e.Messages))
	for _, msg := range e.Messages {
		if msg.Role == "tool" {
			out = append(out, msg)
		}
	}
	return out
}

func runGitTest(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func initGitTestRepo(t *testing.T, ws string) {
	t.Helper()
	runGitTest(t, "init", ws)
	runGitTest(t, "-C", ws, "config", "user.email", "test@example.com")
	runGitTest(t, "-C", ws, "config", "user.name", "Test User")
	runGitTest(t, "-C", ws, "config", "commit.gpgsign", "false")
	if err := os.WriteFile(filepath.Join(ws, "README.md"), []byte("base\n"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}
	runGitTest(t, "-C", ws, "add", "README.md")
	runGitTest(t, "-C", ws, "commit", "-m", "initial commit")
}

func worktreeTempEntries(t *testing.T) map[string]bool {
	t.Helper()
	entries, err := os.ReadDir(os.TempDir())
	if err != nil {
		t.Fatalf("read temp dir: %v", err)
	}
	out := make(map[string]bool)
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "lyonex-wt-") {
			out[entry.Name()] = true
		}
	}
	return out
}

type waveProbe struct {
	echoTool
	name       string
	capability permissions.Capability
	run        func(json.RawMessage) tools.RichOutput
}

func (p waveProbe) Name() string                       { return p.name }
func (p waveProbe) Capability() permissions.Capability { return p.capability }
func (p waveProbe) ExecuteRich(_ context.Context, args json.RawMessage, _ *tools.Env) (tools.RichOutput, error) {
	return p.run(args), nil
}

func TestToolWaves(t *testing.T) {
	write := makeToolCall("a", "write_file", `{"path":"a"}`)
	edit := makeToolCall("b", "edit_file", `{"path":"b"}`)
	for _, test := range []struct {
		name   string
		calls  []model.ToolCall
		askCap permissions.Capability
		serial bool
	}{
		{"read and web", []model.ToolCall{makeToolCall("r", "read_file", `{}`), makeToolCall("w", "web_fetch", `{}`)}, "", false},
		{"read and web_search", []model.ToolCall{makeToolCall("r", "read_file", `{}`), makeToolCall("s", "web_search", `{}`)}, "", false},
		{"disjoint writes", []model.ToolCall{write, edit}, "", false},
		{"same target", []model.ToolCall{write, makeToolCall("b", "edit_file", `{"path":"./a"}`)}, "", true},
		{"outside workspace", []model.ToolCall{write, makeToolCall("b", "edit_file", `{"path":"../b"}`)}, "", true},
		{"missing target", []model.ToolCall{write, makeToolCall("b", "edit_file", `{}`)}, "", true},
		{"write session approval", []model.ToolCall{makeToolCall("first", "write_file", `{"path":"first"}`), write, edit}, permissions.CapWrite, false},
		{"web session approval", []model.ToolCall{makeToolCall("first", "web_fetch", `{"path":"first"}`), makeToolCall("r", "read_file", `{}`), makeToolCall("w", "web_fetch", `{}`)}, permissions.CapWeb, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			isolateAgentTest(t)
			ws := t.TempDir()
			perms, err := permissions.NewManager(ws, permissions.CLIOverrides{
				AllowWrite: test.askCap != permissions.CapWrite,
				AllowWeb:   test.askCap != permissions.CapWeb,
			})
			if err != nil {
				t.Fatal(err)
			}
			fs := newFakeServer(t, respondChat("", "", test.calls, model.Usage{}), respondChat("done", "", nil, model.Usage{}))
			e := &Engine{Client: fs.client(), Model: "mock-model", Workspace: ws, Perms: perms, Registry: tools.NewRegistry()}
			prompts := 0
			e.Approve = func(_ context.Context, _ string, cap permissions.Capability, _ json.RawMessage) (ApprovalChoice, error) {
				prompts++
				if test.askCap == "" || cap != test.askCap || prompts != 1 {
					t.Error("unexpected permission prompt")
				}
				return ApproveSession, nil
			}
			// Neither member of a parallel pair can finish until both have entered ExecuteRich.
			var ready atomic.Int32
			var wroteA atomic.Bool
			both := make(chan struct{})
			run := func(args json.RawMessage) tools.RichOutput {
				if test.serial {
					if string(args) == write.Function.Arguments {
						defer wroteA.Store(true)
					} else if !wroteA.Load() {
						t.Error("edit started before write finished")
					}
				} else if string(args) != `{"path":"first"}` {
					if ready.Add(1) == 2 {
						close(both)
					}
					select {
					case <-both:
					case <-time.After(2 * time.Second):
						t.Error("tools did not overlap")
					}
				}
				return tools.RichOutput{Text: string(args)}
			}
			for name, cap := range map[string]permissions.Capability{"read_file": permissions.CapRead, "web_fetch": permissions.CapWeb, "web_search": permissions.CapWeb, "write_file": permissions.CapWrite, "edit_file": permissions.CapWrite} {
				e.Registry.Register(waveProbe{name: name, capability: cap, run: run})
			}
			var events []string
			_, err = e.RunTurn(context.Background(), "run tools", Hooks{
				OnToolStart: func(name string, _ json.RawMessage) { events = append(events, "+"+name) },
				OnToolEnd:   func(name, _ string, _ error) { events = append(events, "-"+name) },
			})
			if err != nil {
				t.Fatal(err)
			}
			pair := test.calls[len(test.calls)-2:]
			a, b := pair[0].Function.Name, pair[1].Function.Name
			want := []string{"+" + a, "+" + b, "-" + a, "-" + b}
			if test.serial {
				want = []string{"+" + a, "-" + a, "+" + b, "-" + b}
			}
			if test.askCap != "" {
				first := test.calls[0].Function.Name
				want = append([]string{"+" + first, "-" + first}, want...)
			}
			if !reflect.DeepEqual(events, want) || (prompts == 1) != (test.askCap != "") {
				t.Fatalf("events %v, prompts %d; want %v, ask=%v", events, prompts, want, test.askCap)
			}
			msgs := toolMessages(e)
			if len(msgs) != len(test.calls) {
				t.Fatalf("got %d tool messages", len(msgs))
			}
			for i, call := range test.calls {
				if msgs[i].ToolCallID != call.ID || msgs[i].Content != call.Function.Arguments {
					t.Fatalf("unexpected result %d: %+v", i, msgs[i])
				}
			}
		})
	}

	t.Run("real fs tools serialize same path and parallelize disjoint paths", func(t *testing.T) {
		isolateAgentTest(t)
		ws := t.TempDir()
		perms, err := permissions.NewManager(ws, permissions.CLIOverrides{AllowWrite: true})
		if err != nil {
			t.Fatal(err)
		}
		fs := newFakeServer(t,
			respondChat("", "", []model.ToolCall{
				makeToolCall("w1", "write_file", `{"path":"sub/one.txt","content":"alpha"}`),
				makeToolCall("w2", "write_file", `{"path":"sub/two.txt","content":"beta"}`),
				makeToolCall("e1", "edit_file", `{"path":"./sub/one.txt","target":"alpha","replacement":"omega"}`),
			}, model.Usage{}),
			respondChat("done", "", nil, model.Usage{}),
		)
		var events []string
		e := &Engine{
			Client:    fs.client(),
			Registry:  tools.NewDefaultRegistry(),
			Perms:     perms,
			Model:     "mock-model",
			Workspace: ws,
			Lang:      "en",
		}
		if _, err := e.RunTurn(context.Background(), "write and edit", Hooks{
			OnToolStart: func(name string, _ json.RawMessage) { events = append(events, "+"+name) },
			OnToolEnd:   func(name, _ string, _ error) { events = append(events, "-"+name) },
		}); err != nil {
			t.Fatalf("RunTurn: %v", err)
		}
		wantEvents := []string{"+write_file", "+write_file", "-write_file", "-write_file", "+edit_file", "-edit_file"}
		if !reflect.DeepEqual(events, wantEvents) {
			t.Fatalf("events = %v, want %v", events, wantEvents)
		}
		oneData, err := os.ReadFile(filepath.Join(ws, "sub", "one.txt"))
		if err != nil || string(oneData) != "omega" {
			t.Fatalf("sub/one.txt = %q, err=%v; want omega", string(oneData), err)
		}
		twoData, err := os.ReadFile(filepath.Join(ws, "sub", "two.txt"))
		if err != nil || string(twoData) != "beta" {
			t.Fatalf("sub/two.txt = %q, err=%v; want beta", string(twoData), err)
		}
	})
}

func TestLiveReasoningEffortAndElapsed(t *testing.T) {
	isolateAgentTest(t)
	fs := newFakeServer(t, respondChat("", "", []model.ToolCall{makeToolCall("one", "echo", `{}`)}, model.Usage{}), respondChat("done", "thinking", nil, model.Usage{}))
	e := &Engine{Client: fs.client(), Workspace: t.TempDir(), Model: "mock-model", Registry: tools.NewRegistry()}
	e.Registry.Register(echoTool{})
	var elapsed time.Duration
	_, err := e.RunTurn(context.Background(), "think", Hooks{
		OnToolEnd:       func(string, string, error) { e.SetReasoningEffort("high") },
		OnThinkingDelta: func(string) { time.Sleep(3 * time.Millisecond) },
		OnThinkingDone:  func(_ int, d time.Duration) { elapsed = d },
	})
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"", "high"} {
		var body map[string]any
		if err := json.Unmarshal(fs.requestBody(i), &body); err != nil {
			t.Fatal(err)
		}
		if got, ok := body["reasoning_effort"]; ok != (want != "") || ok && got != want {
			t.Fatalf("request %d effort = %v, want %q", i, got, want)
		}
	}
	last := e.Messages[len(e.Messages)-1]
	if last.Role != "assistant" || elapsed.Milliseconds() <= 0 || last.LyonElapsedMS != elapsed.Milliseconds() {
		t.Fatalf("assistant elapsed = %d ms, hook reported %v", last.LyonElapsedMS, elapsed)
	}
}

func TestTurnSessionCacheKey(t *testing.T) {
	isolateAgentTest(t)
	fs := newFakeServer(t, func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		writeSSE(w, map[string]any{"type": "response.output_text.delta", "delta": "done"}, map[string]any{"type": "response.completed"})
	})
	client := fs.client()
	client.API = "responses"
	e := &Engine{Client: client, Workspace: t.TempDir(), Model: "mock-model", SessionID: "turn-session"}
	if _, err := e.RunTurn(context.Background(), "hello", Hooks{}); err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(fs.requestBody(0), &body); err != nil {
		t.Fatal(err)
	}
	if got := body["prompt_cache_key"]; got != "lyonex:turn-session" {
		t.Fatalf("prompt_cache_key = %v", got)
	}
}

func TestStructuredToolFailure(t *testing.T) {
	isolateAgentTest(t)
	e := &Engine{Workspace: t.TempDir()}
	for _, out := range []tools.RichOutput{{Text: "exit code 2"}, {IsError: true}} {
		tool := waveProbe{name: "shell", capability: permissions.CapShell, run: func(json.RawMessage) tools.RichOutput { return out }}
		result := e.runApprovedTool(context.Background(), makeToolCall("one", "shell", `{}`), tool, json.RawMessage(`{}`))
		if isToolFailure(result, false) != out.IsError || !isToolFailure(result, true) {
			t.Fatalf("incorrect failure classification for %+v", out)
		}
	}
}

func TestEngineConcurrentReadOnlyTools(t *testing.T) {
	t.Run("three reads execute concurrently", func(t *testing.T) {
		t.Setenv("XDG_CONFIG_HOME", t.TempDir())
		ws := t.TempDir()
		perms, err := permissions.NewManager(ws, permissions.CLIOverrides{})
		if err != nil {
			t.Fatalf("permissions.NewManager: %v", err)
		}
		reg := tools.NewRegistry()
		reg.Register(&slowReadTestTool{delay: 80 * time.Millisecond})
		fs := newFakeServer(t,
			respondChat("", "", []model.ToolCall{
				makeToolCall("r1", "slow_read", `{"text":"one"}`),
				makeToolCall("r2", "slow_read", `{"text":"two"}`),
				makeToolCall("r3", "slow_read", `{"text":"three"}`),
			}, model.Usage{}),
			respondChat("all done", "", nil, model.Usage{}),
		)
		e := &Engine{
			Client:    fs.client(),
			Registry:  reg,
			Perms:     perms,
			Model:     "mock-model",
			Workspace: ws,
			Lang:      "en",
		}

		started := time.Now()
		res, err := e.RunTurn(context.Background(), "read three things", Hooks{})
		elapsed := time.Since(started)
		if err != nil {
			t.Fatalf("RunTurn: %v", err)
		}
		if res.Response != "all done" {
			t.Fatalf("Response = %q, want all done", res.Response)
		}
		if elapsed >= 200*time.Millisecond {
			t.Fatalf("elapsed = %v, want < 200ms for concurrent reads", elapsed)
		}

		msgs := toolMessages(e)
		if len(msgs) != 3 {
			t.Fatalf("tool messages = %d, want 3", len(msgs))
		}
		wantIDs := []string{"r1", "r2", "r3"}
		wantContents := []string{"slow:one", "slow:two", "slow:three"}
		for i := range msgs {
			if msgs[i].ToolCallID != wantIDs[i] || msgs[i].Content != wantContents[i] {
				t.Errorf("tool message %d = id %q content %q, want id %q content %q",
					i, msgs[i].ToolCallID, msgs[i].Content, wantIDs[i], wantContents[i])
			}
		}
	})

	t.Run("mixed batch ordering", func(t *testing.T) {
		t.Setenv("XDG_CONFIG_HOME", t.TempDir())
		ws := t.TempDir()
		perms, err := permissions.NewManager(ws, permissions.CLIOverrides{AllowWrite: true})
		if err != nil {
			t.Fatalf("permissions.NewManager: %v", err)
		}
		reg := tools.NewDefaultRegistry()
		reg.Register(&slowReadTestTool{delay: 80 * time.Millisecond})
		fs := newFakeServer(t,
			respondChat("", "", []model.ToolCall{
				makeToolCall("a1", "slow_read", `{"text":"a1"}`),
				makeToolCall("a2", "slow_read", `{"text":"a2"}`),
				makeToolCall("w1", "write_file", `{"path":"mixed.txt","content":"written"}`),
				makeToolCall("b1", "slow_read", `{"text":"b1"}`),
				makeToolCall("b2", "slow_read", `{"text":"b2"}`),
			}, model.Usage{}),
			respondChat("mixed done", "", nil, model.Usage{}),
		)
		var endOrder []string
		e := &Engine{
			Client:    fs.client(),
			Registry:  reg,
			Perms:     perms,
			Model:     "mock-model",
			Workspace: ws,
			Lang:      "en",
		}

		res, err := e.RunTurn(context.Background(), "mixed batch", Hooks{
			OnToolEnd: func(name string, _ string, _ error) {
				endOrder = append(endOrder, name)
			},
		})
		if err != nil {
			t.Fatalf("RunTurn: %v", err)
		}
		if res.Response != "mixed done" {
			t.Fatalf("Response = %q, want mixed done", res.Response)
		}

		msgs := toolMessages(e)
		wantIDs := []string{"a1", "a2", "w1", "b1", "b2"}
		if len(msgs) != len(wantIDs) {
			t.Fatalf("tool messages = %d, want %d", len(msgs), len(wantIDs))
		}
		for i, id := range wantIDs {
			if msgs[i].ToolCallID != id {
				t.Errorf("tool message %d id = %q, want %q", i, msgs[i].ToolCallID, id)
			}
		}
		for id, want := range map[string]string{"a1": "slow:a1", "a2": "slow:a2", "b1": "slow:b1", "b2": "slow:b2"} {
			if got := findToolMessage(t, e, id).Content; got != want {
				t.Errorf("tool %s content = %q, want %q", id, got, want)
			}
		}
		wantEndOrder := []string{"slow_read", "slow_read", "write_file", "slow_read", "slow_read"}
		if !reflect.DeepEqual(endOrder, wantEndOrder) {
			t.Errorf("OnToolEnd order = %v, want %v", endOrder, wantEndOrder)
		}
		data, err := os.ReadFile(filepath.Join(ws, "mixed.txt"))
		if err != nil {
			t.Fatalf("read mixed.txt: %v", err)
		}
		if string(data) != "written" {
			t.Errorf("mixed.txt = %q, want written", string(data))
		}
	})
}

func TestEngineDelegateReadonlyModes(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	t.Run("delegate readonly blocks writes and accumulates usage", func(t *testing.T) {
		ws := t.TempDir()
		perms, err := permissions.NewManager(ws, permissions.CLIOverrides{})
		if err != nil {
			t.Fatalf("permissions.NewManager: %v", err)
		}
		fs := newFakeServer(t,
			respondChat("", "", []model.ToolCall{
				makeToolCall("d1", "delegate", `{"prompt":"explore workspace"}`),
			}, model.Usage{PromptTokens: 1, CompletionTokens: 1, TotalTokens: 2}),
			respondChat("", "", []model.ToolCall{
				makeToolCall("cw1", "write_file", `{"path":"child-blocked.txt","content":"no"}`),
			}, model.Usage{PromptTokens: 2, CompletionTokens: 2, TotalTokens: 4}),
			respondChat("child exploration complete", "", nil, model.Usage{PromptTokens: 3, CompletionTokens: 3, TotalTokens: 6}),
			respondChat("parent done", "", nil, model.Usage{PromptTokens: 4, CompletionTokens: 4, TotalTokens: 8}),
		)
		e := &Engine{
			Client:    fs.client(),
			Registry:  tools.NewDefaultRegistry(),
			Perms:     perms,
			Model:     "mock-model",
			Workspace: ws,
			Lang:      "en",
		}

		res, err := e.RunTurn(context.Background(), "delegate exploration", Hooks{})
		if err != nil {
			t.Fatalf("RunTurn: %v", err)
		}
		if res.Response != "parent done" {
			t.Fatalf("Response = %q, want parent done", res.Response)
		}
		if _, err := os.Stat(filepath.Join(ws, "child-blocked.txt")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("child wrote file in readonly mode (stat err = %v)", err)
		}
		toolMsg := findToolMessage(t, e, "d1")
		if toolMsg.Content != "child exploration complete" {
			t.Errorf("delegate tool result = %q, want child exploration complete", toolMsg.Content)
		}
		wantPlanBlock := i18n.T("en", "plan_mode_blocked", "write_file")
		if !strings.Contains(string(fs.requestBody(2)), wantPlanBlock) {
			t.Errorf("child model request missing plan mode block message %q", wantPlanBlock)
		}
		wantUsage := model.Usage{PromptTokens: 10, CompletionTokens: 10, TotalTokens: 20}
		if res.Usage != wantUsage {
			t.Errorf("result usage = %+v, want %+v", res.Usage, wantUsage)
		}
		if got := e.snapshotUsage(); got != wantUsage {
			t.Errorf("snapshotUsage = %+v, want %+v", got, wantUsage)
		}
		if fs.callCount() != 4 {
			t.Errorf("model calls = %d, want 4", fs.callCount())
		}
	})

	t.Run("task alias delegates in readonly mode", func(t *testing.T) {
		ws := t.TempDir()
		perms, err := permissions.NewManager(ws, permissions.CLIOverrides{})
		if err != nil {
			t.Fatalf("permissions.NewManager: %v", err)
		}
		fs := newFakeServer(t,
			respondChat("", "", []model.ToolCall{
				makeToolCall("t1", "task", `{"prompt":"inspect files"}`),
			}, model.Usage{}),
			respondChat("task alias result", "", nil, model.Usage{}),
			respondChat("alias done", "", nil, model.Usage{}),
		)
		e := &Engine{
			Client:    fs.client(),
			Registry:  tools.NewDefaultRegistry(),
			Perms:     perms,
			Model:     "mock-model",
			Workspace: ws,
			Lang:      "en",
		}

		res, err := e.RunTurn(context.Background(), "use task alias", Hooks{})
		if err != nil {
			t.Fatalf("RunTurn: %v", err)
		}
		if res.Response != "alias done" {
			t.Fatalf("Response = %q, want alias done", res.Response)
		}
		toolMsg := findToolMessage(t, e, "t1")
		if toolMsg.Name != "task" || toolMsg.Content != "task alias result" {
			t.Errorf("task tool message = %+v", toolMsg)
		}
		if !strings.Contains(string(fs.requestBody(1)), "inspect files") {
			t.Errorf("child request did not include task prompt")
		}
	})

	t.Run("delegate depth limit", func(t *testing.T) {
		ws := t.TempDir()
		perms, err := permissions.NewManager(ws, permissions.CLIOverrides{})
		if err != nil {
			t.Fatalf("permissions.NewManager: %v", err)
		}
		fs := newFakeServer(t,
			respondChat("", "", []model.ToolCall{
				makeToolCall("d1", "delegate", `{"prompt":"too deep"}`),
			}, model.Usage{}),
			respondChat("depth handled", "", nil, model.Usage{}),
		)
		e := &Engine{
			Client:        fs.client(),
			Registry:      tools.NewDefaultRegistry(),
			Perms:         perms,
			Model:         "mock-model",
			Workspace:     ws,
			Lang:          "en",
			DelegateDepth: 2,
		}

		res, err := e.RunTurn(context.Background(), "try deep delegate", Hooks{})
		if err != nil {
			t.Fatalf("RunTurn: %v", err)
		}
		if res.Response != "depth handled" {
			t.Fatalf("Response = %q, want depth handled", res.Response)
		}
		toolMsg := findToolMessage(t, e, "d1")
		if !strings.Contains(toolMsg.Content, "delegate depth limit reached (max depth 2)") {
			t.Errorf("depth tool result = %q", toolMsg.Content)
		}

		direct := &Engine{DelegateDepth: 2, Workspace: ws, Lang: "en"}
		_, err = direct.delegate(context.Background(), tools.DelegateRequest{Prompt: "x"})
		if err == nil || !strings.Contains(err.Error(), "delegate depth limit reached (max depth 2)") {
			t.Errorf("direct delegate err = %v", err)
		}
	})
}

func TestEngineDelegateWorktreeMode(t *testing.T) {
	isolateAgentTest(t)

	t.Run("writes in isolated worktree and returns diff", func(t *testing.T) {
		ws := t.TempDir()
		initGitTestRepo(t, ws)
		beforeTemp := worktreeTempEntries(t)

		perms, err := permissions.NewManager(ws, permissions.CLIOverrides{})
		if err != nil {
			t.Fatalf("permissions.NewManager: %v", err)
		}
		fs := newFakeServer(t,
			respondChat("", "", []model.ToolCall{
				makeToolCall("d1", "delegate", `{"prompt":"create feature","mode":"worktree","max_steps":5}`),
			}, model.Usage{PromptTokens: 1, CompletionTokens: 1, TotalTokens: 2}),
			respondChat("", "", []model.ToolCall{
				makeToolCall("w1", "write_file", `{"path":"feature.txt","content":"feature-body-marker"}`),
			}, model.Usage{PromptTokens: 2, CompletionTokens: 2, TotalTokens: 4}),
			respondChat("child created feature", "", nil, model.Usage{PromptTokens: 3, CompletionTokens: 3, TotalTokens: 6}),
			respondChat("parent done", "", nil, model.Usage{PromptTokens: 4, CompletionTokens: 4, TotalTokens: 8}),
		)

		approveCalls := 0
		var approvedAt, startedAt, endedAt time.Time
		e := &Engine{
			Client:    fs.client(),
			Registry:  tools.NewDefaultRegistry(),
			Perms:     perms,
			Model:     "mock-model",
			Workspace: ws,
			Lang:      "en",
			Approve: func(context.Context, string, permissions.Capability, json.RawMessage) (ApprovalChoice, error) {
				approveCalls++
				time.Sleep(500 * time.Millisecond)
				approvedAt = time.Now()
				return ApproveOnce, nil
			},
		}

		res, err := e.RunTurn(context.Background(), "delegate worktree task", Hooks{
			OnToolStart: func(name string, _ json.RawMessage) {
				if name == "delegate" {
					startedAt = time.Now()
				}
			},
			OnToolEnd: func(name string, _ string, _ error) {
				if name == "delegate" {
					endedAt = time.Now()
				}
			},
		})
		if err != nil {
			t.Fatalf("RunTurn: %v", err)
		}
		if res.Response != "parent done" {
			t.Fatalf("Response = %q, want parent done", res.Response)
		}
		if _, err := os.Stat(filepath.Join(ws, "feature.txt")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("main workspace contains feature.txt (stat err = %v)", err)
		}
		if approveCalls != 1 {
			t.Errorf("approveCalls = %d, want 1", approveCalls)
		}
		if startedAt.Before(approvedAt) {
			t.Errorf("OnToolStart (%v) fired before approval completed (%v)", startedAt, approvedAt)
		}
		if elapsed := endedAt.Sub(startedAt); elapsed >= 400*time.Millisecond {
			t.Errorf("delegate elapsed = %v, approval wait should be excluded", elapsed)
		}

		toolMsg := findToolMessage(t, e, "d1")
		for _, want := range []string{"child created feature", "feature.txt", "+feature-body-marker", "Worktree changes"} {
			if !strings.Contains(toolMsg.Content, want) {
				t.Errorf("worktree tool result missing %q:\n%s", want, toolMsg.Content)
			}
		}

		worktreeList := runGitTest(t, "-C", ws, "worktree", "list", "--porcelain")
		count := 0
		for _, line := range strings.Split(worktreeList, "\n") {
			if strings.HasPrefix(line, "worktree ") {
				count++
			}
		}
		if count != 1 {
			t.Errorf("git worktree list has %d worktrees, want 1:\n%s", count, worktreeList)
		}
		for entry := range worktreeTempEntries(t) {
			if !beforeTemp[entry] {
				t.Errorf("worktree temp dir %q was not cleaned up", entry)
			}
		}
	})

	t.Run("plan mode blocks worktree delegation", func(t *testing.T) {
		ws := t.TempDir()
		initGitTestRepo(t, ws)
		beforeTemp := worktreeTempEntries(t)

		perms, err := permissions.NewManager(ws, permissions.CLIOverrides{Plan: true})
		if err != nil {
			t.Fatalf("permissions.NewManager: %v", err)
		}
		fs := newFakeServer(t,
			respondChat("", "", []model.ToolCall{
				makeToolCall("d1", "delegate", `{"prompt":"write file","worktree":true}`),
			}, model.Usage{}),
			respondChat("blocked done", "", nil, model.Usage{}),
		)
		approveCalls := 0
		toolStarts := 0
		e := &Engine{
			Client:    fs.client(),
			Registry:  tools.NewDefaultRegistry(),
			Perms:     perms,
			Model:     "mock-model",
			Workspace: ws,
			Lang:      "en",
			Approve: func(context.Context, string, permissions.Capability, json.RawMessage) (ApprovalChoice, error) {
				approveCalls++
				return ApproveOnce, nil
			},
		}

		res, err := e.RunTurn(context.Background(), "blocked worktree", Hooks{
			OnToolStart: func(string, json.RawMessage) { toolStarts++ },
		})
		if err != nil {
			t.Fatalf("RunTurn: %v", err)
		}
		if res.Response != "blocked done" {
			t.Fatalf("Response = %q, want blocked done", res.Response)
		}
		if approveCalls != 0 {
			t.Errorf("approveCalls = %d, want 0", approveCalls)
		}
		if toolStarts != 0 {
			t.Errorf("toolStarts = %d, want 0", toolStarts)
		}
		want := i18n.T("en", "plan_mode_blocked", "delegate(worktree)")
		toolMsg := findToolMessage(t, e, "d1")
		if toolMsg.Content != want {
			t.Errorf("tool result = %q, want %q", toolMsg.Content, want)
		}
		for entry := range worktreeTempEntries(t) {
			if !beforeTemp[entry] {
				t.Errorf("worktree temp dir %q was created in plan mode", entry)
			}
		}
	})
}

func TestEngineNativeToolsWiring(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ws := t.TempDir()
	skillPath := filepath.Join(ws, "skills", "PathSkill.md")
	if err := os.MkdirAll(filepath.Dir(skillPath), 0o755); err != nil {
		t.Fatalf("mkdir skills: %v", err)
	}
	if err := os.WriteFile(skillPath, []byte("DISK-SKILL-BODY-987\nline2"), 0o644); err != nil {
		t.Fatalf("write skill file: %v", err)
	}
	loadedSkills := []skills.Skill{
		{
			Name:        "BodySkill",
			Description: "Body description",
			Scope:       "project",
			Body:        "BODY-SKILL-MARKER-123",
			Path:        filepath.Join(ws, "skills", "BodySkill.md"),
		},
		{
			Name:        "PathSkill",
			Description: "Path description",
			Scope:       "global",
			Path:        skillPath,
		},
		{
			Name: "NoScopeSkill",
			Body: "Noscope body marker",
		},
	}

	perms, err := permissions.NewManager(ws, permissions.CLIOverrides{AllowWrite: true})
	if err != nil {
		t.Fatalf("permissions.NewManager: %v", err)
	}
	fs := newFakeServer(t,
		respondChat("", "", []model.ToolCall{
			makeToolCall("l1", "load_skill", `{"name":"  bodyskill  "}`),
			makeToolCall("l2", "load_skill", `{"name":"PATHSKILL"}`),
			makeToolCall("l3", "load_skill", `{"name":"missing"}`),
			makeToolCall("l4", "load_skill", `{"name":"NoScopeSkill"}`),
		}, model.Usage{}),
		respondChat("", "", []model.ToolCall{
			makeToolCall("m1", "remember", `{"key":"preference","content":"Use tabs for Go","tags":["style"]}`),
			makeToolCall("r1", "recall_memory", `{"key":"preference"}`),
		}, model.Usage{}),
		respondChat("", "", []model.ToolCall{
			makeToolCall("t1", "update_tasks", `{"todos":[{"id":"task-1","content":"Write engine tests","status":"in_progress","priority":"high"},{"id":"task-2","content":"Run verification","status":"pending"}]}`),
		}, model.Usage{}),
		respondChat("", "", []model.ToolCall{
			makeToolCall("tr1", "read_tasks", `{}`),
		}, model.Usage{}),
		respondChat("native tools done", "", nil, model.Usage{}),
	)
	e := &Engine{
		Client:    fs.client(),
		Registry:  tools.NewDefaultRegistry(),
		Perms:     perms,
		Model:     "mock-model",
		Workspace: ws,
		Lang:      "en",
		Skills:    loadedSkills,
	}
	res, err := e.RunTurn(context.Background(), "exercise native tools", Hooks{})
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if res.Response != "native tools done" {
		t.Fatalf("Response = %q, want native tools done", res.Response)
	}
	if e.Todos == nil {
		t.Fatalf("Engine.Todos was not auto-initialized")
	}

	bodyMsg := findToolMessage(t, e, "l1")
	for _, want := range []string{
		"Skill: BodySkill (project)",
		"Description: Body description",
		"BODY-SKILL-MARKER-123",
	} {
		if !strings.Contains(bodyMsg.Content, want) {
			t.Errorf("BodySkill result missing %q:\n%s", want, bodyMsg.Content)
		}
	}
	pathMsg := findToolMessage(t, e, "l2")
	for _, want := range []string{
		"Skill: PathSkill (global)",
		"Description: Path description",
		"DISK-SKILL-BODY-987",
		"line2",
	} {
		if !strings.Contains(pathMsg.Content, want) {
			t.Errorf("PathSkill result missing %q:\n%s", want, pathMsg.Content)
		}
	}
	missingMsg := findToolMessage(t, e, "l3")
	if !strings.Contains(missingMsg.Content, `not found`) ||
		!strings.Contains(missingMsg.Content, "available: BodySkill, NoScopeSkill, PathSkill") {
		t.Errorf("missing skill result = %q", missingMsg.Content)
	}
	noScopeMsg := findToolMessage(t, e, "l4")
	if !strings.HasPrefix(noScopeMsg.Content, "Skill: NoScopeSkill\n") ||
		strings.Contains(noScopeMsg.Content, "Description:") ||
		!strings.Contains(noScopeMsg.Content, "Noscope body marker") {
		t.Errorf("NoScopeSkill result = %q", noScopeMsg.Content)
	}

	rememberMsg := findToolMessage(t, e, "m1")
	if !strings.Contains(rememberMsg.Content, `remembered "preference"`) {
		t.Errorf("remember result = %q", rememberMsg.Content)
	}
	recallMsg := findToolMessage(t, e, "r1")
	if !strings.Contains(recallMsg.Content, "Use tabs for Go") || !strings.Contains(recallMsg.Content, "style") {
		t.Errorf("recall result = %q", recallMsg.Content)
	}

	updateMsg := findToolMessage(t, e, "t1")
	if !strings.Contains(updateMsg.Content, "Write engine tests") || !strings.Contains(updateMsg.Content, "[~]") {
		t.Errorf("update_tasks result = %q", updateMsg.Content)
	}
	readMsg := findToolMessage(t, e, "tr1")
	if !strings.Contains(readMsg.Content, "Write engine tests") ||
		!strings.Contains(readMsg.Content, "Run verification") ||
		!strings.Contains(readMsg.Content, "[~]") {
		t.Errorf("read_tasks result = %q", readMsg.Content)
	}

	empty := &Engine{}
	if _, err := empty.loadSkill("anything"); err == nil ||
		err.Error() != `skill "anything" not found (no skills loaded)` {
		t.Errorf("no-skills error = %v", err)
	}
}

func TestEngineEdgeCases(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	t.Run("MaxStepOverride caps steps", func(t *testing.T) {
		ws := t.TempDir()
		perms, err := permissions.NewManager(ws, permissions.CLIOverrides{})
		if err != nil {
			t.Fatalf("permissions.NewManager: %v", err)
		}
		reg := tools.NewRegistry()
		reg.Register(echoTool{})
		fs := newFakeServer(t,
			respondChat("", "", []model.ToolCall{makeToolCall("c1", "echo", `{"text":"1"}`)}, model.Usage{}),
			respondChat("", "", []model.ToolCall{makeToolCall("c2", "echo", `{"text":"2"}`)}, model.Usage{}),
		)
		e := &Engine{
			Client:          fs.client(),
			Registry:        reg,
			Perms:           perms,
			Model:           "mock-model",
			Workspace:       ws,
			Lang:            "en",
			MaxStepOverride: 2,
		}
		res, err := e.RunTurn(context.Background(), "cap steps", Hooks{})
		if err != nil {
			t.Fatalf("RunTurn: %v", err)
		}
		want := i18n.T("en", "max_steps_reached", 2)
		if res.Response != want || res.Steps != 2 {
			t.Fatalf("got (%q, %d), want (%q, 2)", res.Response, res.Steps, want)
		}
	})

	t.Run("load_skill returns full untruncated body", func(t *testing.T) {
		longBody := "START-SKILL-" + strings.Repeat("A", 3500) + "-END-SKILL"
		e := &Engine{
			Skills: []skills.Skill{
				{Name: "LargeSkill", Scope: "project", Path: "SKILL.md", Body: longBody},
			},
		}
		out, err := e.loadSkill("largeskill")
		if err != nil {
			t.Fatalf("loadSkill: %v", err)
		}
		if !strings.Contains(out, "-END-SKILL") || len(out) < 3500 {
			t.Errorf("loadSkill truncated output (len=%d)", len(out))
		}
	})

	t.Run("worktree requires git repository and enforces CapWrite Deny", func(t *testing.T) {
		emptyWs := &Engine{Workspace: ""}
		if _, err := emptyWs.delegate(context.Background(), tools.DelegateRequest{Prompt: "x", Worktree: true}); err == nil ||
			!strings.Contains(err.Error(), "worktree mode requires a git repository") {
			t.Errorf("empty workspace err = %v", err)
		}

		nonGitWs := t.TempDir()
		nonGit := &Engine{Workspace: nonGitWs}
		if _, err := nonGit.delegate(context.Background(), tools.DelegateRequest{Prompt: "x", Worktree: true}); err == nil ||
			!strings.Contains(err.Error(), "worktree mode requires a git repository") {
			t.Errorf("non-git workspace err = %v", err)
		}

		ws := t.TempDir()
		initGitTestRepo(t, ws)
		perms, err := permissions.NewManager(ws, permissions.CLIOverrides{})
		if err != nil {
			t.Fatalf("permissions.NewManager: %v", err)
		}
		if err := perms.SetRule(permissions.ScopeSession, permissions.CapWrite, permissions.Deny); err != nil {
			t.Fatalf("SetRule: %v", err)
		}
		fs := newFakeServer(t,
			respondChat("", "", []model.ToolCall{
				makeToolCall("d1", "delegate", `{"prompt":"write","worktree":true}`),
			}, model.Usage{}),
			respondChat("denied ok", "", nil, model.Usage{}),
		)
		e := &Engine{
			Client:    fs.client(),
			Registry:  tools.NewDefaultRegistry(),
			Perms:     perms,
			Model:     "mock-model",
			Workspace: ws,
			Lang:      "en",
		}
		res, err := e.RunTurn(context.Background(), "worktree denied", Hooks{})
		if err != nil {
			t.Fatalf("RunTurn: %v", err)
		}
		if res.Response != "denied ok" {
			t.Fatalf("Response = %q, want denied ok", res.Response)
		}
		msg := findToolMessage(t, e, "d1")
		if !strings.Contains(msg.Content, "worktree delegation denied by permission policy") {
			t.Errorf("tool msg = %q, want policy denial", msg.Content)
		}
	})

	t.Run("worktree diff bounds output at 8KB UTF-8 safely", func(t *testing.T) {
		ws := t.TempDir()
		initGitTestRepo(t, ws)
		perms, err := permissions.NewManager(ws, permissions.CLIOverrides{AllowWrite: true})
		if err != nil {
			t.Fatalf("permissions.NewManager: %v", err)
		}
		bigContent := strings.Repeat("界", 4000) // 12,000 UTF-8 bytes
		argsJSON, _ := json.Marshal(map[string]any{"path": "big.txt", "content": bigContent})
		fs := newFakeServer(t,
			respondChat("", "", []model.ToolCall{
				makeToolCall("d1", "delegate", `{"prompt":"write big","worktree":true}`),
			}, model.Usage{}),
			respondChat("", "", []model.ToolCall{
				makeToolCall("w1", "write_file", string(argsJSON)),
			}, model.Usage{}),
			respondChat("big done", "", nil, model.Usage{}),
			respondChat("parent big done", "", nil, model.Usage{}),
		)
		e := &Engine{
			Client:    fs.client(),
			Registry:  tools.NewDefaultRegistry(),
			Perms:     perms,
			Model:     "mock-model",
			Workspace: ws,
			Lang:      "en",
		}
		res, err := e.RunTurn(context.Background(), "big worktree", Hooks{})
		if err != nil {
			t.Fatalf("RunTurn: %v", err)
		}
		if res.Response != "parent big done" {
			t.Fatalf("Response = %q", res.Response)
		}
		msg := findToolMessage(t, e, "d1")
		if !strings.Contains(msg.Content, "[truncated]") {
			t.Errorf("expected diff truncation marker in:\n%s", msg.Content)
		}
		if !utf8.ValidString(msg.Content) {
			t.Errorf("truncated worktree output is not valid UTF-8")
		}
	})
}

// mcpProbeTool stands in for an MCP tool so tests can observe the mcp capability.
type mcpProbeTool struct{}

func (mcpProbeTool) Name() string                       { return "mcp_probe" }
func (mcpProbeTool) Description() string                { return "Stand-in for an MCP tool." }
func (mcpProbeTool) Capability() permissions.Capability { return permissions.CapMCP }
func (mcpProbeTool) Parameters() json.RawMessage        { return json.RawMessage(`{"type":"object"}`) }
func (mcpProbeTool) Execute(context.Context, json.RawMessage, *tools.Env) (string, error) {
	return "mcp-probe-ran", nil
}

const policyDenial = "Tool execution denied by permission policy."

func writeGlobalPolicy(t *testing.T, body string) {
	t.Helper()
	path := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "lyonex", "permissions.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// toolResultsByID maps every tool call ID in a model request body to the result the
// engine reported for it, which is the only view a test gets of a child engine.
func toolResultsByID(t *testing.T, body []byte) map[string]string {
	t.Helper()
	rawMsgs, ok := decodeRequest(t, body)["messages"].([]any)
	if !ok {
		t.Fatalf("request has no messages array: %s", string(body))
	}
	out := make(map[string]string)
	for _, raw := range rawMsgs {
		msg, _ := raw.(map[string]any)
		id, _ := msg["tool_call_id"].(string)
		if id != "" {
			content, _ := msg["content"].(string)
			out[id] = content
		}
	}
	return out
}

type delegateApproval struct {
	tool string
	cap  permissions.Capability
}

func TestEngineDelegatePermissionCeiling(t *testing.T) {
	t.Run("plan mode still applies after worktree approval", func(t *testing.T) {
		isolateAgentTest(t)
		ws := t.TempDir()
		initGitTestRepo(t, ws)
		perms, err := permissions.NewManager(ws, permissions.CLIOverrides{Plan: true, AllowWrite: true, AllowShell: true})
		if err != nil {
			t.Fatal(err)
		}
		fs := newFakeServer(t,
			respondChat("", "", []model.ToolCall{
				makeToolCall("w", "write_file", `{"path":"child.txt","content":"blocked"}`),
				makeToolCall("s", "shell", `{"command":"true"}`),
			}, model.Usage{}),
			respondChat("done", "", nil, model.Usage{}),
		)
		e := &Engine{Client: fs.client(), Model: "model-a", Workspace: ws, Lang: "en", Perms: perms, Registry: tools.NewDefaultRegistry()}
		ctx := context.WithValue(t.Context(), worktreeApprovedKey{}, true)
		if _, err := e.delegate(ctx, tools.DelegateRequest{Mode: "worktree", Prompt: "try both"}); err != nil {
			t.Fatal(err)
		}
		results := toolResultsByID(t, fs.requestBody(1))
		for id, tool := range map[string]string{"w": "write_file", "s": "shell"} {
			if results[id] != i18n.T("en", "plan_mode_blocked", tool) {
				t.Errorf("worktree %s escaped plan mode: %q", tool, results[id])
			}
		}
	})

	t.Run("worktree child keeps a global shell deny despite write allow", func(t *testing.T) {
		isolateAgentTest(t)
		ws := t.TempDir()
		initGitTestRepo(t, ws)
		writeGlobalPolicy(t, `{"rules":{"shell":"deny"}}`)
		perms, err := permissions.NewManager(ws, permissions.CLIOverrides{AllowWrite: true})
		if err != nil {
			t.Fatalf("permissions.NewManager: %v", err)
		}
		fs := newFakeServer(t,
			respondChat("", "", []model.ToolCall{
				makeToolCall("d1", "delegate", `{"prompt":"write and run","worktree":true}`),
			}, model.Usage{}),
			respondChat("", "", []model.ToolCall{
				makeToolCall("w1", "write_file", `{"path":"feature.txt","content":"feature-body-marker"}`),
				makeToolCall("s1", "shell", `{"command":"touch shell-ran.txt"}`),
			}, model.Usage{}),
			respondChat("child done", "", nil, model.Usage{}),
			respondChat("parent done", "", nil, model.Usage{}),
		)
		approveCalls := 0
		e := &Engine{
			Client:    fs.client(),
			Registry:  tools.NewDefaultRegistry(),
			Perms:     perms,
			Model:     "mock-model",
			Workspace: ws,
			Lang:      "en",
			Approve: func(context.Context, string, permissions.Capability, json.RawMessage) (ApprovalChoice, error) {
				approveCalls++
				return ApproveOnce, nil
			},
		}

		res, err := e.RunTurn(context.Background(), "delegate worktree", Hooks{})
		if err != nil {
			t.Fatalf("RunTurn: %v", err)
		}
		if res.Response != "parent done" {
			t.Fatalf("Response = %q, want parent done", res.Response)
		}
		if approveCalls != 0 {
			t.Errorf("approveCalls = %d, want 0: a denied shell is never asked", approveCalls)
		}
		results := toolResultsByID(t, fs.requestBody(2))
		if got := results["s1"]; got != policyDenial {
			t.Errorf("child shell result = %q, want %q", got, policyDenial)
		}
		if got := results["w1"]; !strings.Contains(got, "feature.txt") {
			t.Errorf("child write result = %q, want the worktree write to succeed", got)
		}
		toolMsg := findToolMessage(t, e, "d1")
		if !strings.Contains(toolMsg.Content, "+feature-body-marker") {
			t.Errorf("delegate result missing the worktree write:\n%s", toolMsg.Content)
		}
		if strings.Contains(toolMsg.Content, "shell-ran.txt") {
			t.Errorf("delegate result shows the denied shell command ran:\n%s", toolMsg.Content)
		}
	})

	t.Run("worktree child asks for shell and inherits web, read and session mcp denies", func(t *testing.T) {
		isolateAgentTest(t)
		ws := t.TempDir()
		initGitTestRepo(t, ws)
		writeGlobalPolicy(t, `{"rules":{"web":"deny","read":"deny"}}`)
		perms, err := permissions.NewManager(ws, permissions.CLIOverrides{AllowWrite: true})
		if err != nil {
			t.Fatalf("permissions.NewManager: %v", err)
		}
		if err := perms.SetRule(permissions.ScopeSession, permissions.CapMCP, permissions.Deny); err != nil {
			t.Fatalf("SetRule: %v", err)
		}
		reg := tools.NewDefaultRegistry()
		reg.Register(mcpProbeTool{})
		fs := newFakeServer(t,
			respondChat("", "", []model.ToolCall{
				makeToolCall("d1", "delegate", `{"prompt":"try everything","worktree":true}`),
			}, model.Usage{}),
			respondChat("", "", []model.ToolCall{
				makeToolCall("s1", "shell", `{"command":"touch shell-ran.txt"}`),
				makeToolCall("f1", "web_fetch", `{"url":"https://example.invalid/"}`),
				makeToolCall("r1", "read_file", `{"path":"README.md"}`),
				makeToolCall("m1", "mcp_probe", `{}`),
				makeToolCall("w1", "write_file", `{"path":"feature.txt","content":"feature-body-marker"}`),
			}, model.Usage{}),
			respondChat("child done", "", nil, model.Usage{}),
			respondChat("parent done", "", nil, model.Usage{}),
		)
		var approvals []delegateApproval
		e := &Engine{
			Client:    fs.client(),
			Registry:  reg,
			Perms:     perms,
			Model:     "mock-model",
			Workspace: ws,
			Lang:      "en",
			Approve: func(_ context.Context, tool string, cap permissions.Capability, _ json.RawMessage) (ApprovalChoice, error) {
				approvals = append(approvals, delegateApproval{tool, cap})
				return ApproveDeny, nil
			},
		}

		res, err := e.RunTurn(context.Background(), "delegate worktree", Hooks{})
		if err != nil {
			t.Fatalf("RunTurn: %v", err)
		}
		if res.Response != "parent done" {
			t.Fatalf("Response = %q, want parent done", res.Response)
		}
		wantApprovals := []delegateApproval{{"shell", permissions.CapShell}}
		if !reflect.DeepEqual(approvals, wantApprovals) {
			t.Errorf("approvals = %+v, want only %+v: shell asks, denies never do", approvals, wantApprovals)
		}
		results := toolResultsByID(t, fs.requestBody(2))
		if got, want := results["s1"], i18n.T("en", "approval_denied_msg", "shell"); got != want {
			t.Errorf("child shell result = %q, want %q", got, want)
		}
		for _, id := range []string{"f1", "r1", "m1"} {
			if got := results[id]; got != policyDenial {
				t.Errorf("child %s result = %q, want %q", id, got, policyDenial)
			}
		}
		if got := results["w1"]; !strings.Contains(got, "feature.txt") {
			t.Errorf("child write result = %q, want the worktree write to succeed", got)
		}
		toolMsg := findToolMessage(t, e, "d1")
		if !strings.Contains(toolMsg.Content, "+feature-body-marker") || strings.Contains(toolMsg.Content, "shell-ran.txt") {
			t.Errorf("delegate result should carry only the worktree write:\n%s", toolMsg.Content)
		}
		if got := perms.EffectiveRule(permissions.CapShell); got != permissions.Ask {
			t.Errorf("parent shell after the child asked = %s, want ask", got)
		}
		if got := perms.EffectiveRule(permissions.CapMCP); got != permissions.Deny {
			t.Errorf("parent mcp after the child ran = %s, want deny", got)
		}
	})

	t.Run("plan child is capped below a parent that allows write and shell", func(t *testing.T) {
		isolateAgentTest(t)
		ws := t.TempDir()
		writeGlobalPolicy(t, `{"rules":{"web":"deny"}}`)
		perms, err := permissions.NewManager(ws, permissions.CLIOverrides{})
		if err != nil {
			t.Fatalf("permissions.NewManager: %v", err)
		}
		for _, cap := range []permissions.Capability{permissions.CapWrite, permissions.CapShell} {
			if err := perms.SetRule(permissions.ScopeSession, cap, permissions.Allow); err != nil {
				t.Fatalf("SetRule(%s): %v", cap, err)
			}
		}
		if err := perms.SetRule(permissions.ScopeSession, permissions.CapMCP, permissions.Deny); err != nil {
			t.Fatalf("SetRule(mcp): %v", err)
		}
		reg := tools.NewDefaultRegistry()
		reg.Register(mcpProbeTool{})
		fs := newFakeServer(t,
			respondChat("", "", []model.ToolCall{
				makeToolCall("d1", "delegate", `{"prompt":"write and run"}`),
			}, model.Usage{}),
			respondChat("", "", []model.ToolCall{
				makeToolCall("w1", "write_file", `{"path":"child.txt","content":"nope"}`),
				makeToolCall("s1", "shell", `{"command":"touch shell-ran.txt"}`),
				makeToolCall("m1", "mcp_probe", `{}`),
				makeToolCall("f1", "web_fetch", `{"url":"https://example.invalid/"}`),
			}, model.Usage{}),
			respondChat("child done", "", nil, model.Usage{}),
			respondChat("parent done", "", nil, model.Usage{}),
		)
		approveCalls := 0
		e := &Engine{
			Client:    fs.client(),
			Registry:  reg,
			Perms:     perms,
			Model:     "mock-model",
			Workspace: ws,
			Lang:      "en",
			Approve: func(context.Context, string, permissions.Capability, json.RawMessage) (ApprovalChoice, error) {
				approveCalls++
				return ApproveOnce, nil
			},
		}

		res, err := e.RunTurn(context.Background(), "delegate plan", Hooks{})
		if err != nil {
			t.Fatalf("RunTurn: %v", err)
		}
		if res.Response != "parent done" {
			t.Fatalf("Response = %q, want parent done", res.Response)
		}
		if approveCalls != 0 {
			t.Errorf("approveCalls = %d, want 0: plan mode and denies never ask", approveCalls)
		}
		results := toolResultsByID(t, fs.requestBody(2))
		wantResults := map[string]string{
			"w1": i18n.T("en", "plan_mode_blocked", "write_file"),
			"s1": i18n.T("en", "plan_mode_blocked", "shell"),
			"m1": policyDenial,
			"f1": policyDenial,
		}
		for id, want := range wantResults {
			if got := results[id]; got != want {
				t.Errorf("child %s result = %q, want %q", id, got, want)
			}
		}
		for _, name := range []string{"child.txt", "shell-ran.txt"} {
			if _, err := os.Stat(filepath.Join(ws, name)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("plan child created %s (stat err = %v)", name, err)
			}
		}
		// The parent keeps the rights the child was denied.
		for _, cap := range []permissions.Capability{permissions.CapWrite, permissions.CapShell} {
			if d, blocked := perms.Evaluate(cap); d != permissions.Allow || blocked {
				t.Errorf("parent Evaluate(%s) = (%s, %v), want (allow, false)", cap, d, blocked)
			}
		}
	})

	t.Run("nil parent permissions fall back to a fresh manager", func(t *testing.T) {
		isolateAgentTest(t)
		ws := t.TempDir()
		initGitTestRepo(t, ws)
		var approvals []delegateApproval
		approve := func(_ context.Context, tool string, cap permissions.Capability, _ json.RawMessage) (ApprovalChoice, error) {
			approvals = append(approvals, delegateApproval{tool, cap})
			return ApproveOnce, nil
		}

		// Worktree: the fallback manager asks for the write, and approving it lands
		// the file in the worktree only.
		fs := newFakeServer(t,
			respondChat("", "", []model.ToolCall{
				makeToolCall("d1", "delegate", `{"prompt":"write","worktree":true}`),
			}, model.Usage{}),
			respondChat("", "", []model.ToolCall{
				makeToolCall("w1", "write_file", `{"path":"feature.txt","content":"feature-body-marker"}`),
			}, model.Usage{}),
			respondChat("child done", "", nil, model.Usage{}),
			respondChat("parent done", "", nil, model.Usage{}),
		)
		e := &Engine{
			Client:    fs.client(),
			Registry:  tools.NewDefaultRegistry(),
			Model:     "mock-model",
			Workspace: ws,
			Lang:      "en",
			Approve:   approve,
		}
		res, err := e.RunTurn(context.Background(), "delegate worktree", Hooks{})
		if err != nil {
			t.Fatalf("RunTurn: %v", err)
		}
		if res.Response != "parent done" {
			t.Fatalf("Response = %q, want parent done", res.Response)
		}
		if want := []delegateApproval{{"write_file", permissions.CapWrite}}; !reflect.DeepEqual(approvals, want) {
			t.Errorf("approvals = %+v, want %+v", approvals, want)
		}
		if toolMsg := findToolMessage(t, e, "d1"); !strings.Contains(toolMsg.Content, "+feature-body-marker") {
			t.Errorf("delegate result missing the worktree write:\n%s", toolMsg.Content)
		}
		if _, err := os.Stat(filepath.Join(ws, "feature.txt")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("main workspace contains feature.txt (stat err = %v)", err)
		}

		// Plan: the fallback manager is in plan mode, so the write is blocked and
		// nothing is asked.
		fsPlan := newFakeServer(t,
			respondChat("", "", []model.ToolCall{
				makeToolCall("d2", "delegate", `{"prompt":"write"}`),
			}, model.Usage{}),
			respondChat("", "", []model.ToolCall{
				makeToolCall("w2", "write_file", `{"path":"child.txt","content":"nope"}`),
			}, model.Usage{}),
			respondChat("child done", "", nil, model.Usage{}),
			respondChat("parent done", "", nil, model.Usage{}),
		)
		ePlan := &Engine{
			Client:    fsPlan.client(),
			Registry:  tools.NewDefaultRegistry(),
			Model:     "mock-model",
			Workspace: ws,
			Lang:      "en",
			Approve:   approve,
		}
		res, err = ePlan.RunTurn(context.Background(), "delegate plan", Hooks{})
		if err != nil {
			t.Fatalf("RunTurn(plan): %v", err)
		}
		if res.Response != "parent done" {
			t.Fatalf("Response = %q, want parent done", res.Response)
		}
		results := toolResultsByID(t, fsPlan.requestBody(2))
		if got, want := results["w2"], i18n.T("en", "plan_mode_blocked", "write_file"); got != want {
			t.Errorf("plan child write result = %q, want %q", got, want)
		}
		if got, want := len(approvals), 1; got != want {
			t.Errorf("approvals after plan child = %d, want still %d", got, want)
		}
		if _, err := os.Stat(filepath.Join(ws, "child.txt")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("plan child created child.txt (stat err = %v)", err)
		}
	})
}
