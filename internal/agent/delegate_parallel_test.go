package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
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
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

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
				time.Sleep(250 * time.Millisecond)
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
		if elapsed := endedAt.Sub(startedAt); elapsed >= 180*time.Millisecond {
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
