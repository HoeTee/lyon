package core

import (
	"testing"

	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestTargetedControlsAcrossTurns(t *testing.T) {
	e := setupTestEnv(t, "CLOUD", nil)
	ctx := t.Context()
	lt := seams.LeasedThread{ThreadID: e.threadID, UserID: e.userID}
	turn := seams.Turn{ThreadID: e.threadID, UserID: e.userID, TurnID: "current", Status: "RUNNING"}
	if err := e.repo.CreateTurn(ctx, nil, turn); err != nil {
		t.Fatal(err)
	}
	var steerID int64
	for _, pair := range [][2]string{{"future", "SUBMIT"}, {"future", "STEER"}, {"future", "PAUSE"}, {"current", "STEER"}, {"current", "RESUME"}} {
		item, _, err := e.repo.EnqueueControl(ctx, seams.ControlInboxItem{UserID: e.userID, ThreadID: e.threadID, TurnID: pair[0], Kind: pair[1], RequestID: pair[0] + pair[1], Payload: []byte(`{"text":"instruction"}`)})
		if err != nil {
			t.Fatal(err)
		}
		if item.TurnID == "current" && item.Kind == "STEER" {
			steerID = item.ID
		}
	}
	turn.Status = "SUCCEEDED"
	if err := e.repo.UpdateTurn(ctx, nil, turn); err != nil {
		t.Fatal(err)
	}
	items, err := e.repo.ListPendingInbox(ctx, e.threadID, 50)
	if err != nil || len(items) != 3 {
		t.Fatal(items, err)
	}
	// Simulate a pre-upgrade stale instruction by reopening a consumed control.
	if err := e.repo.MarkInboxStatus(ctx, nil, steerID, "PENDING", nil); err != nil {
		t.Fatal(err)
	}
	turn.TurnID, turn.Status = "next", "RUNNING"
	if err := e.repo.CreateTurn(ctx, nil, turn); err != nil {
		t.Fatal(err)
	}
	if stop, err := e.brain.drainInboxAtSafePoint(ctx, nil, lt, nil, &turn, &toolExecCtx{}); err != nil || stop != "" {
		t.Fatal(stop, err)
	}
	if e.brain.hasPendingSteer(ctx, e.threadID, turn.TurnID) {
		t.Fatal("other turn blocks success")
	}
	items, err = e.repo.ListPendingInbox(ctx, e.threadID, 50)
	if err != nil || len(items) != 3 {
		t.Fatal(items, err)
	}
	for _, it := range items {
		if it.TurnID != "future" {
			t.Fatal(it)
		}
	}
	events, err := e.repo.ListThreadEvents(ctx, e.threadID, 0, true, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if event.Kind == "user_message" {
			t.Fatal("foreign instruction entered context")
		}
	}
}
