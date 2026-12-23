package core

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	handsv1 "github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/middleware"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestWorkspaceOfflineTurn(t *testing.T) {
	for _, tool := range []string{"fs_tree", "fs_write"} {
		t.Run(tool, func(t *testing.T) {
			e := setupTestEnv(t, "LOCAL", nil)
			ctx := t.Context()
			e.execHost.callFn = func(context.Context, string, *handsv1.HostFrame) (*seams.DaemonResult, error) {
				return nil, seams.ErrWorkspaceOffline
			}
			e.model.OnCall(func(context.Context, seams.ModelReq, func(seams.ModelChunk) error) (*seams.ModelResp, error) {
				return &seams.ModelResp{ToolCalls: []seams.ModelToolCall{{ID: "offline", Name: tool, Arguments: json.RawMessage(`{"path":"example","content":"test"}`)}}}, nil
			})
			if err := e.brain.Start(ctx); err != nil {
				t.Fatal(err)
			}
			defer e.brain.Shutdown(context.Background())
			enqueueSubmit(t, e.repo, e.userID, e.threadID, "offline", "test offline workspace")
			waitUntil(t, 3*time.Second, "turn completed or blocked", func() bool {
				th, _ := e.repo.GetThread(ctx, e.threadID)
				turns, _ := e.repo.ListTurnsByThread(ctx, e.threadID)
				return th.BlockedUnknown || len(turns) == 1 && turns[0].Status == string(TurnSucceeded)
			})
			th, _ := e.repo.GetThread(ctx, e.threadID)
			if th.BlockedUnknown != (tool == "fs_write") {
				t.Fatalf("%s blocked_unknown=%v", tool, th.BlockedUnknown)
			}
			if tool == "fs_tree" {
				events, err := e.repo.ListThreadEvents(ctx, e.threadID, 0, true, 100)
				if err != nil {
					t.Fatal(err)
				}
				for _, ev := range events {
					if ev.Kind == "tool_result" && strings.Contains(string(ev.Payload), "WORKSPACE_OFFLINE") {
						return
					}
				}
				t.Fatal("missing committed WORKSPACE_OFFLINE result")
			}
		})
	}
}

func TestDualWorkspaceRouting(t *testing.T) {
	e := setupTestEnv(t, "LOCAL", nil)
	ctx := t.Context()
	cloud := seams.Workspace{UserID: e.userID, SessionID: e.sessionID, WorkspaceID: "remote", ExecutionKind: "CLOUD", Status: "RUNNING"}
	if err := e.repo.CreateWorkspace(ctx, cloud); err != nil {
		t.Fatal(err)
	}
	if err := e.repo.UpsertUserComputer(ctx, seams.UserComputer{UserID: e.userID, CloudWorkspaceID: cloud.WorkspaceID}); err != nil {
		t.Fatal(err)
	}
	turn := &seams.Turn{TargetWorkspaceID: e.wsID}
	ctx = withToolExecCtx(ctx, &toolExecCtx{turn: turn})
	check := func(mode, want string) {
		t.Helper()
		ws, err := e.brain.resolveWorkspaceForArgs(ctx, e.userID, e.sessionID, json.RawMessage(`{"workspace":"`+mode+`"}`))
		if err != nil || ws.WorkspaceID != want {
			t.Fatalf("mode %s turn %+v: got %+v, %v; want %s", mode, turn, ws, err, want)
		}
	}
	check("CLOUD", "remote")
	turn.TargetWorkspaceID = "remote"
	check("LOCAL", e.wsID)
	check("AUTO", "remote")
	turn.TargetWorkspaceID = ""
	check("AUTO", e.wsID)
	turn.ExecutionHint = "CLOUD"
	check("AUTO", "remote")
	check("LOCAL", e.wsID)
	turn.ExecutionHint = "AUTO"
	if err := e.repo.UpdateWorkspaceStatus(ctx, e.wsID, "OFFLINE"); err != nil {
		t.Fatal(err)
	}
	check("AUTO", "remote")
}

func TestPreDispatchWorkspaceOfflineDoesNotBlockUnknown(t *testing.T) {
	cases := []struct {
		name     string
		setupErr func(e *testEnv)
	}{
		{
			name: "nil_exec_host",
			setupErr: func(e *testEnv) {
				e.brain.ExecHost = nil
			},
		},
		{
			name: "hub_pre_dispatch_offline",
			setupErr: func(e *testEnv) {
				e.execHost.callFn = func(context.Context, string, *handsv1.HostFrame) (*seams.DaemonResult, error) {
					return nil, seams.ErrWorkspaceOfflinePreDispatch
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := setupTestEnv(t, "LOCAL", nil)
			ctx := t.Context()
			tc.setupErr(e)

			callNum := 0
			e.model.OnCall(func(_ context.Context, req seams.ModelReq, _ func(seams.ModelChunk) error) (*seams.ModelResp, error) {
				callNum++
				if callNum == 1 {
					return &seams.ModelResp{ToolCalls: []seams.ModelToolCall{{
						ID:        "tc_write_offline",
						Name:      "fs_write",
						Arguments: json.RawMessage(`{"path":"out.txt","content":"hello"}`),
					}}}, nil
				}
				sawOffline := false
				for _, m := range req.Messages {
					if m.Role == "tool" && strings.Contains(m.Content, "WORKSPACE_OFFLINE") {
						sawOffline = true
					}
				}
				if !sawOffline {
					t.Errorf("expected model to receive WORKSPACE_OFFLINE tool result")
				}
				return &seams.ModelResp{Text: "workspace is offline, please connect daemon"}, nil
			})

			if err := e.brain.Start(ctx); err != nil {
				t.Fatal(err)
			}
			defer e.brain.Shutdown(context.Background())

			enqueueSubmit(t, e.repo, e.userID, e.threadID, "pre_off_"+tc.name, "write a file")
			waitUntil(t, 3*time.Second, "turn succeeds without blocking UNKNOWN", func() bool {
				turns, _ := e.repo.ListTurnsByThread(ctx, e.threadID)
				return len(turns) == 1 && turns[0].Status == string(TurnSucceeded)
			})

			th, _ := e.repo.GetThread(ctx, e.threadID)
			if th.BlockedUnknown {
				t.Fatalf("pre-dispatch offline must NOT set blocked_unknown=true")
			}
			unknownCount, _ := e.repo.CountUnknownStepsForThread(ctx, e.threadID)
			if unknownCount != 0 {
				t.Fatalf("expected 0 UNKNOWN tool steps for pre-dispatch offline, got %d", unknownCount)
			}
		})
	}
}

func TestResearchSwarmProgress(t *testing.T) {
	e := setupTestEnv(t, "LOCAL", nil)
	ctx := t.Context()
	if err := e.repo.UpdateSessionWorkspaces(ctx, e.userID, e.sessionID, "missing", ""); err != nil {
		t.Fatal(err)
	}
	th, _ := e.repo.GetThread(ctx, e.threadID)
	ctx = withToolExecCtx(ctx, &toolExecCtx{thread: th})
	resp, err := e.brain.execSwarmSpawn(ctx, &middleware.ToolReq{UserID: e.userID, SessionID: e.sessionID, ThreadID: e.threadID, TurnID: "parent", ArgsJSON: json.RawMessage(`{"tasks":[{"role":"research","prompt":"search web","read_only":true},{"role":"review","prompt":"check sources","read_only":true}]}`)})
	if err != nil || resp.IsError {
		t.Fatalf("spawn: %+v %v", resp, err)
	}
	var result struct {
		Workers []struct {
			ThreadID string `json:"thread_id"`
			WorkerID string `json:"worker_id"`
		} `json:"workers"`
	}
	if err := json.Unmarshal(resp.Data, &result); err != nil || len(result.Workers) != 2 {
		t.Fatal(resp.Output)
	}
	for i, w := range result.Workers {
		child, err := e.repo.GetThread(ctx, w.ThreadID)
		if err != nil || child.Kind != "SWARM_WORKER" {
			t.Fatalf("child: %+v %v", child, err)
		}
		e.brain.finalizeSwarmWorker(ctx, seams.LeasedThread{}, child, []string{"SUCCEEDED", "FAILED"}[i], "report", "")
	}
	events, err := e.repo.ListThreadEvents(ctx, e.threadID, 0, true, 100)
	if err != nil || len(events) != 4 {
		t.Fatalf("parent events: %d, %v", len(events), err)
	}
	for i, ev := range events {
		var update SwarmDonePayload
		if ev.Kind != "swarm.worker.updated" || json.Unmarshal(ev.Payload, &update) != nil || update.WorkerID != result.Workers[i%2].WorkerID || update.RoleDesc == "" || update.Status != []string{"QUEUED", "QUEUED", "SUCCEEDED", "FAILED"}[i] {
			t.Fatalf("event %d: %s %s", i, ev.Kind, ev.Payload)
		}
	}
}
