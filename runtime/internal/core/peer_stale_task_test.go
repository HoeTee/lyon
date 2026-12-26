package core

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestPeerStaleTask(t *testing.T) {
	for _, mode := range []string{"swept", "expired", "missing", "wrong-source", "safe-point"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			e := setupTestEnv(t, "CLOUD", nil)
			peer := addTestPeer(t, e, "sender", "sender", "Sender")
			if err := e.repo.CreateTurn(ctx, nil, seams.Turn{TurnID: "source", UserID: e.userID, ThreadID: peer.ThreadID, Status: "SUCCEEDED"}); err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(-time.Minute)
			if mode == "wrong-source" {
				deadline = time.Now().Add(time.Hour)
			}
			if mode != "missing" {
				if _, err := e.repo.CreateBotDispatch(ctx, seams.BotDispatch{DispatchID: "d", UserID: e.userID, SenderBotID: peer.BotID, TargetBotID: e.botID, RequestID: "req", SourceTurnID: "source", Status: "QUEUED", DeadlineAt: &deadline}); err != nil {
					t.Fatal(err)
				}
			}
			origin := PeerOrigin{Subtype: "task", FromBotID: peer.BotID, ToBotID: e.botID, FromThreadID: peer.ThreadID, SourceTurnID: "source", RequestID: "req"}
			if mode == "wrong-source" {
				origin.SourceTurnID = "other"
			}
			payload, _ := json.Marshal(peerEnvelope{PeerOrigin: origin, Content: "expired work"})
			if err := e.repo.DeliverCrossBotMessage(ctx, peer.ThreadID, e.threadID, seams.ControlInboxItem{UserID: e.userID, RequestID: "req", SenderKind: "BOT", SenderID: peer.BotID, Kind: "BOT_MESSAGE", HopCount: 2, Payload: payload}); err != nil {
				t.Fatal(err)
			}
			if mode == "swept" {
				e.brain.sweepExpiredBotDispatches(ctx, time.Now())
				ds, err := e.repo.ListBotDispatchesBySourceTurn(ctx, e.userID, "source")
				if err != nil || len(ds) != 1 || ds[0].Status != "TIMED_OUT" {
					t.Fatalf("sweep: %+v %v", ds, err)
				}
			}
			lt := seams.LeasedThread{ThreadID: e.threadID, UserID: e.userID, SessionID: e.sessionID}
			th, err := e.repo.GetThread(ctx, e.threadID)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "safe-point" {
				tc := &toolExecCtx{}
				if _, err := e.brain.drainInboxAtSafePoint(ctx, nil, lt, th, &seams.Turn{TurnID: "active"}, tc); err != nil || tc.hopCount != 0 {
					t.Fatalf("hop=%d err=%v", tc.hopCount, err)
				}
			} else {
				plan, err := e.brain.claimOrResumeTurn(ctx, nil, lt, th, nil)
				if err != nil || !plan.stayParked || plan.turn != nil {
					t.Fatalf("plan=%+v err=%v", plan, err)
				}
			}
			items, err := e.repo.ListPendingInbox(ctx, e.threadID, 10)
			if err != nil || len(items) != 0 {
				t.Fatalf("pending=%d err=%v", len(items), err)
			}
			turns, err := e.repo.ListTurnsByThread(ctx, e.threadID)
			if err != nil || len(turns) != 0 {
				t.Fatalf("turns=%d err=%v", len(turns), err)
			}
			events, err := e.repo.ListThreadEvents(ctx, e.threadID, 0, true, 10)
			if err != nil || len(events) != 0 {
				t.Fatalf("events=%d err=%v", len(events), err)
			}
		})
	}
}
