package core

import (
	"context"
	"encoding/json"
	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/seams"
	"strings"
	"testing"
)

func TestDesktopTakeoverParksAndPreservesSubmission(t *testing.T) {
	e := setupTestEnv(t, "CLOUD", nil)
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
	if err := e.policy.ResolveInboxItem(t.Context(), seams.Principal{Origin: seams.OriginHuman, UserID: e.userID, Role: "user"}, items[0].ItemID, []byte(`{"decision":"RESUME"}`)); err != nil {
		t.Fatal(err)
	}
	waitV43Event(t, e, "turn.succeeded")
	step, err := e.repo.GetToolStep(t.Context(), p["step_id"])
	if err != nil || step.Status != "COMPLETED" || e.execHost.CallCount() != 0 {
		t.Fatal("takeover was redispatched", err, step)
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
