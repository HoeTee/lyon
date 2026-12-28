package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/middleware"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestBlindTakeover(t *testing.T) {
	e := setupTestEnv(t, "CLOUD", nil)
	ctx := withToolExecCtx(t.Context(), &toolExecCtx{activeRun: &ActiveRun{}})
	opened, err := e.brain.execDesktop(ctx, &middleware.ToolReq{ExecutionKind: "CLOUD", WorkspaceID: e.wsID, ToolName: "desktop_action", ArgsJSON: json.RawMessage(`{"action":"open_url","url":"https://example.org"}`)})
	if err != nil || opened.IsError {
		t.Fatal(opened, err)
	}
	r, err := e.brain.execDesktop(ctx, &middleware.ToolReq{ExecutionKind: "CLOUD", WorkspaceID: e.wsID, ToolName: "desktop_action", ArgsJSON: json.RawMessage(`{"action":"request_takeover","reason":"login"}`)})
	if err != nil || !r.IsError || r.ErrorCode != "TAKEOVER_PRECONDITION_FAILED" || e.execHost.CallCount() != 1 {
		t.Fatal(r, err)
	}
}

func parkedDesktop(t *testing.T) (*testEnv, seams.UserInboxItem, map[string]string) {
	t.Helper()
	e := setupTestEnv(t, "CLOUD", nil)
	e.execHost.callFn = func(context.Context, string, *handsv1.HostFrame) (*seams.DaemonResult, error) {
		data, _ := json.Marshal([]byte("\x89PNG\r\n\x1a\n"))
		return &seams.DaemonResult{Status: "COMPLETED", PayloadJSON: data}, nil
	}
	e.model.OnCall(func(context.Context, seams.ModelReq, func(seams.ModelChunk) error) (*seams.ModelResp, error) {
		return &seams.ModelResp{ToolCalls: []seams.ModelToolCall{{Name: "desktop_screenshot", ID: "shot", Arguments: json.RawMessage(`{}`)}}}, nil
	})
	e.model.OnCall(func(context.Context, seams.ModelReq, func(seams.ModelChunk) error) (*seams.ModelResp, error) {
		return &seams.ModelResp{ToolCalls: []seams.ModelToolCall{{Name: "desktop_action", ID: "a", Arguments: json.RawMessage(`{"action":"request_takeover","reason":"2FA"}`)}}}, nil
	})
	runV43(t, e, "login")
	ev := waitV43Event(t, e, "turn.waiting")
	turn, err := e.repo.GetTurn(t.Context(), ev.TurnID)
	if err != nil || turn.RequestID != "submit" || turn.Status != "WAITING" {
		t.Fatal(turn, err)
	}
	for _, kind := range []string{"user_message", "assistant_message"} {
		ev := waitV43Event(t, e, kind)
		if !strings.Contains(string(ev.Payload), `"request_id":"submit"`) {
			t.Fatal(string(ev.Payload))
		}
	}
	items, err := e.repo.ListUserInboxItems(t.Context(), e.userID, "OPEN")
	if err != nil || len(items) != 1 || items[0].Kind != "DESKTOP_TAKEOVER" {
		t.Fatal(items, err)
	}
	var p map[string]string
	if json.Unmarshal(items[0].PayloadJSON, &p) != nil || p["reason"] != "2FA" || p["workspace_id"] != e.wsID || p["bot_id"] != e.botID || p["interaction_id"] == "" {
		t.Fatal(p)
	}
	return e, items[0], p
}

func TestDesktopTakeoverParksAndPreservesSubmission(t *testing.T) {
	e, item, p := parkedDesktop(t)
	if err := e.policy.ResolveInboxItem(t.Context(), seams.Principal{Origin: seams.OriginHuman, UserID: e.userID, Role: "user"}, item.ItemID, []byte(`{"decision":"RESUME"}`)); err != nil {
		t.Fatal(err)
	}
	waitV43Event(t, e, "turn.succeeded")
	step, err := e.repo.GetToolStep(t.Context(), p["step_id"])
	if err != nil || step.Status != "COMPLETED" || e.execHost.CallCount() != 1 {
		t.Fatal("takeover was redispatched", err, step)
	}
}

func TestDesktopExplicitSkip(t *testing.T) {
	e, item, p := parkedDesktop(t)
	if err := e.policy.ResolveInboxItem(t.Context(), seams.Principal{Origin: seams.OriginHuman, UserID: e.userID}, item.ItemID, []byte(`{"decision":"REJECT"}`)); err != nil {
		t.Fatal(err)
	}
	waitV43Event(t, e, "turn.succeeded")
	step, err := e.repo.GetToolStep(t.Context(), p["step_id"])
	if err != nil || !strings.Contains(step.ResultSummary, "without re-requesting takeover") || !strings.Contains(step.ResultSummary, "public") {
		t.Fatal(err, step)
	}
}

func TestDesktopSteer(t *testing.T) {
	e, item, p := parkedDesktop(t)
	ctx := t.Context()
	for i := range 60 {
		id := fmt.Sprintf("queued-%d", i)
		if _, _, err := e.repo.EnqueueControl(ctx, seams.ControlInboxItem{UserID: e.userID, ThreadID: e.threadID, TurnID: id, RequestID: id, Kind: "SUBMIT", Payload: []byte(`{"text":"later"}`)}); err != nil {
			t.Fatal(err)
		}
	}
	_, _, err := e.repo.EnqueueControl(ctx, seams.ControlInboxItem{UserID: e.userID, ThreadID: e.threadID, TurnID: p["turn_id"], Kind: "STEER", RequestID: "redirect", Payload: []byte(`{"text":"use public sources"}`)})
	if err != nil {
		t.Fatal(err)
	}
	waitV43Event(t, e, "turn.succeeded")
	inter, err := e.repo.GetInteraction(ctx, p["interaction_id"])
	if err != nil || inter.Status != "CANCELLED" || !strings.Contains(string(inter.DecisionJSON), "SUPERSEDED") {
		t.Fatal(inter, err)
	}
	closed, err := e.repo.GetUserInboxItem(ctx, e.userID, item.ItemID)
	if err != nil || closed.Status != "CANCELLED" {
		t.Fatal(closed, err)
	}
	step, err := e.repo.GetToolStep(ctx, p["step_id"])
	if err != nil || step.Status != "COMPLETED" {
		t.Fatal(step, err)
	}
	feed, _ := e.repo.ListUserFeed(ctx, e.userID, 0, 100)
	var closures, results, messages int
	for _, ev := range feed {
		if ev.Kind == "inbox.resolved" && strings.Contains(string(ev.Payload), item.ItemID) {
			closures++
		}
	}
	events, _ := e.repo.ListThreadEvents(ctx, e.threadID, 0, true, 100)
	for _, ev := range events {
		if ev.Kind == "tool_result" && ev.StepID == step.StepID {
			results++
			if !strings.Contains(string(ev.Payload), "DESKTOP_TAKEOVER_SKIPPED_BY_USER_MESSAGE") {
				t.Fatal(string(ev.Payload))
			}
		}
		if ev.Kind == "user_message" && strings.Contains(string(ev.Payload), "use public sources") {
			messages++
			if results != 1 || !strings.Contains(string(ev.Payload), `"request_id":"redirect"`) {
				t.Fatal(string(ev.Payload))
			}
		}
	}
	if closures != 1 || results != 1 || messages != 1 {
		t.Fatal(closures, results, messages)
	}
}

func TestDesktopSteerLosesToDecisionOrCancellation(t *testing.T) {
	for _, kind := range []string{"RESPOND", "CANCEL"} {
		t.Run(kind, func(t *testing.T) {
			e, item, p := parkedDesktop(t)
			ctx := t.Context()
			if err := e.brain.Shutdown(ctx); err != nil {
				t.Fatal(err)
			}
			steer, _, err := e.repo.EnqueueControl(ctx, seams.ControlInboxItem{UserID: e.userID, ThreadID: e.threadID, TurnID: p["turn_id"], Kind: "STEER", RequestID: "redirect", Payload: []byte(`{"text":"new"}`)})
			if err != nil {
				t.Fatal(err)
			}
			leases, err := e.repo.AcquireLease(ctx, "new-owner", 1)
			if err != nil || len(leases) != 1 {
				t.Fatal(leases, err)
			}
			guard := &seams.LeaseGuard{ThreadID: e.threadID, OwnerNode: "new-owner", LeaseEpoch: leases[0].LeaseEpoch - 1}
			attempt := func() error {
				return e.repo.SupersedeDesktopTakeover(ctx, guard, steer.ID, p["interaction_id"], "skipped", seams.ThreadEvent{ThreadID: e.threadID, TurnID: p["turn_id"], UserID: e.userID, StepID: p["step_id"], Kind: "tool_result"})
			}
			if err := attempt(); !errors.Is(err, seams.ErrFenced) {
				t.Fatal(err)
			}
			guard.LeaseEpoch++
			if kind == "RESPOND" {
				err = e.policy.ResolveInboxItem(ctx, seams.Principal{Origin: seams.OriginHuman, UserID: e.userID}, item.ItemID, []byte(`{"decision":"RESUME"}`))
			} else {
				_, _, err = e.repo.EnqueueControl(ctx, seams.ControlInboxItem{UserID: e.userID, ThreadID: e.threadID, TurnID: p["turn_id"], Kind: "CANCEL", RequestID: "stop"})
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := attempt(); !errors.Is(err, seams.ErrConflict) {
				t.Fatal(err)
			}
			th, _ := e.repo.GetThread(ctx, e.threadID)
			if _, err = e.brain.claimOrResumeTurn(ctx, guard, leases[0], th, nil); err != nil {
				t.Fatal(err)
			}
			events, _ := e.repo.ListThreadEvents(ctx, e.threadID, 0, true, 100)
			count := 0
			for _, ev := range events {
				if ev.Kind == "tool_result" && ev.StepID == p["step_id"] {
					count++
					if !strings.Contains(string(ev.Payload), "RESUME") {
						t.Fatal(string(ev.Payload))
					}
				}
			}
			if kind == "RESPOND" && count != 1 || kind == "CANCEL" && count != 0 {
				t.Fatal(count)
			}
		})
	}
}

func TestDesktopScreenshotBoundAndTransient(t *testing.T) {
	e := setupTestEnv(t, "CLOUD", nil)
	e.execHost.callFn = func(_ context.Context, w string, f *handsv1.HostFrame) (*seams.DaemonResult, error) {
		if w != e.wsID || f.Desktop == nil || f.Desktop.BotID != e.botID || f.LeaseEpoch == 0 {
			t.Error("wrong binding")
		}
		data, _ := json.Marshal([]byte("\x89PNG\r\n\x1a\n"))
		return &seams.DaemonResult{Status: "COMPLETED", PayloadJSON: data}, nil
	}
	e.model.OnCall(func(context.Context, seams.ModelReq, func(seams.ModelChunk) error) (*seams.ModelResp, error) {
		return &seams.ModelResp{ToolCalls: []seams.ModelToolCall{{Name: "desktop_screenshot", ID: "s", Arguments: json.RawMessage(`{"bot_id":"other"}`)}}}, nil
	})
	e.model.OnCall(func(_ context.Context, r seams.ModelReq, _ func(seams.ModelChunk) error) (*seams.ModelResp, error) {
		if len(r.Messages[len(r.Messages)-1].ImageDataURLs) != 1 {
			t.Error("no screenshot")
		}
		return &seams.ModelResp{Text: "observed"}, nil
	})
	runV43(t, e, "look")
	ev := waitV43Event(t, e, "tool_result")
	if strings.Contains(string(ev.Payload), "base64") || e.execHost.CallCount() != 1 {
		t.Fatal(string(ev.Payload))
	}
	waitV43Event(t, e, "turn.succeeded")
}

func TestResumedDesktopTakeoverRequiresMatchingScreenshot(t *testing.T) {
	e := setupTestEnv(t, "CLOUD", nil)
	ctx := t.Context()
	bot, err := e.repo.GetBot(ctx, e.userID, e.botID)
	if err != nil {
		t.Fatal(err)
	}
	req := middleware.ToolReq{UserID: e.userID, SessionID: e.sessionID, ThreadID: e.threadID, TurnID: "turn", RunID: "resumed", StepID: "request", ExecutionKind: "CLOUD", WorkspaceID: e.wsID, ToolName: "desktop_action", ArgsJSON: json.RawMessage(`{"action":"request_takeover","reason":"login"}`)}
	if err := e.repo.CreateToolStep(ctx, nil, seams.ToolStep{StepID: req.StepID, Status: "PENDING", TurnID: req.TurnID, ThreadID: req.ThreadID, UserID: req.UserID}); err != nil {
		t.Fatal(err)
	}
	for i, tc := range []struct{ turn, ws, status string }{{"other", e.wsID, "COMPLETED"}, {"turn", "other", "COMPLETED"}, {"turn", e.wsID, "FAILED"}, {"turn", e.wsID, "COMPLETED"}} {
		step := seams.ToolStep{StepID: fmt.Sprint(i), RunID: "before", UserID: e.userID, ThreadID: e.threadID, TurnID: tc.turn, WorkspaceID: tc.ws, ToolName: "desktop_screenshot", Status: tc.status}
		if err := e.repo.CreateToolStep(ctx, nil, step); err != nil {
			t.Fatal(err)
		}
		resp, err := e.brain.execDesktop(withToolExecCtx(ctx, &toolExecCtx{bot: bot, activeRun: &ActiveRun{}}), &req)
		if i == 3 {
			if !errors.Is(err, seams.ErrParked) {
				t.Fatal(resp, err)
			}
		} else if err != nil || resp.ErrorCode != "TAKEOVER_PRECONDITION_FAILED" {
			t.Fatal(tc, resp, err)
		}
	}
}
