package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/internal/seams"
)

func seedSessionAndBot(t *testing.T, st *Store, userID, sessID, botID, threadID, wsID string) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	var ws *seams.Workspace
	if wsID != "" {
		ws = &seams.Workspace{
			WorkspaceID:   wsID,
			UserID:        userID,
			SessionID:     sessID,
			ExecutionKind: "LOCAL",
			Provisioner:   "local-daemon",
			Status:        "RUNNING",
		}
	}
	err := st.CreateSessionWithPrimaryBot(ctx, userID,
		seams.Session{SessionID: sessID, UserID: userID, DefaultWorkspaceID: wsID, Status: "OPEN"},
		seams.Bot{BotID: botID, UserID: userID, SessionID: sessID, ThreadID: threadID, Slug: "primary", IsPrimary: true},
		seams.Thread{ThreadID: threadID, UserID: userID, SessionID: sessID, AgentName: "primary", Kind: "BOT_MAIN", LifecycleStatus: "ACTIVE", NextReadyAt: &now},
		ws,
	)
	if err != nil {
		t.Fatalf("CreateSessionWithPrimaryBot failed: %v", err)
	}
}

func TestConcurrentAppendSessionFeedZeroGaps(t *testing.T) {
	st := New()
	seedSessionAndBot(t, st, "u1", "s1", "b1", "th1", "ws1")

	const workers = 50
	var wg sync.WaitGroup
	seqs := make([]int64, workers)
	errs := make([]error, workers)

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			evt, err := st.AppendSessionFeed(context.Background(), "u1", "s1", "bot.updated", json.RawMessage(fmt.Sprintf(`{"i":%d}`, idx)))
			errs[idx] = err
			seqs[idx] = evt.FeedSeq
		}(i)
	}
	wg.Wait()

	seen := make(map[int64]bool, workers)
	for i := 0; i < workers; i++ {
		if errs[i] != nil {
			t.Fatalf("goroutine %d failed: %v", i, errs[i])
		}
		if seen[seqs[i]] {
			t.Fatalf("duplicate feed_seq %d", seqs[i])
		}
		seen[seqs[i]] = true
	}
	for seq := int64(1); seq <= workers; seq++ {
		if !seen[seq] {
			t.Fatalf("missing feed_seq %d (gap detected)", seq)
		}
	}

	list, err := st.ListSessionFeed(context.Background(), "u1", "s1", 0, 100)
	if err != nil {
		t.Fatalf("ListSessionFeed failed: %v", err)
	}
	if len(list) != workers {
		t.Fatalf("expected %d feed events, got %d", workers, len(list))
	}
	for i, e := range list {
		if e.FeedSeq != int64(i+1) {
			t.Fatalf("expected strictly monotonic seq %d at index %d, got %d", i+1, i, e.FeedSeq)
		}
	}
}

func TestLeaseAcquireAndFencing(t *testing.T) {
	st := New()
	base := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	now := base
	st.SetClock(func() time.Time { return now })

	ctx := context.Background()
	seedSessionAndBot(t, st, "u1", "s1", "b1", "th1", "ws1")
	_ = st.MarkThreadReady(ctx, "th1", base)

	leased, err := st.AcquireLease(ctx, "brain-1", 5)
	if err != nil {
		t.Fatalf("AcquireLease failed: %v", err)
	}
	if len(leased) != 1 || leased[0].ThreadID != "th1" || leased[0].LeaseEpoch != 1 {
		t.Fatalf("unexpected lease result: %+v", leased)
	}

	// Second brain cannot acquire while lease is valid
	leased2, err := st.AcquireLease(ctx, "brain-2", 5)
	if err != nil {
		t.Fatalf("AcquireLease 2 failed: %v", err)
	}
	if len(leased2) != 0 {
		t.Fatalf("expected 0 leases while active, got %+v", leased2)
	}

	// Valid guard succeeds
	validGuard := &seams.LeaseGuard{ThreadID: "th1", OwnerNode: "brain-1", LeaseEpoch: 1}
	if _, err := st.AppendThreadEvent(ctx, validGuard, seams.ThreadEvent{ThreadID: "th1", Kind: "msg"}); err != nil {
		t.Fatalf("expected valid guard to pass, got: %v", err)
	}

	// Wrong owner -> ErrFenced
	wrongOwner := &seams.LeaseGuard{ThreadID: "th1", OwnerNode: "brain-2", LeaseEpoch: 1}
	if _, err := st.AppendThreadEvent(ctx, wrongOwner, seams.ThreadEvent{ThreadID: "th1", Kind: "msg"}); !errors.Is(err, seams.ErrFenced) {
		t.Fatalf("expected ErrFenced for wrong owner, got: %v", err)
	}

	// Wrong epoch -> ErrFenced
	wrongEpoch := &seams.LeaseGuard{ThreadID: "th1", OwnerNode: "brain-1", LeaseEpoch: 2}
	if _, err := st.AppendThreadEvent(ctx, wrongEpoch, seams.ThreadEvent{ThreadID: "th1", Kind: "msg"}); !errors.Is(err, seams.ErrFenced) {
		t.Fatalf("expected ErrFenced for wrong epoch, got: %v", err)
	}

	// Expire lease -> brain-2 steals lease (epoch 2); brain-1 fenced!
	now = base.Add(25 * time.Second)
	if _, err := st.AppendThreadEvent(ctx, validGuard, seams.ThreadEvent{ThreadID: "th1", Kind: "msg"}); !errors.Is(err, seams.ErrFenced) {
		t.Fatalf("expected ErrFenced after lease expiry, got: %v", err)
	}

	leased3, err := st.AcquireLease(ctx, "brain-2", 5)
	if err != nil {
		t.Fatalf("AcquireLease after expiry failed: %v", err)
	}
	if len(leased3) != 1 || leased3[0].LeaseEpoch != 2 {
		t.Fatalf("expected epoch 2 for brain-2, got %+v", leased3)
	}

	// Non-ACTIVE lifecycle -> ErrFenced
	_ = st.SetThreadLifecycle(ctx, "th1", "REMOVING")
	guard2 := &seams.LeaseGuard{ThreadID: "th1", OwnerNode: "brain-2", LeaseEpoch: 2}
	if err := st.ExtendLease(ctx, *guard2); !errors.Is(err, seams.ErrFenced) {
		t.Fatalf("expected ErrFenced for REMOVING lifecycle, got: %v", err)
	}
}

func TestNotifySwarmWorkerDoneIdempotency(t *testing.T) {
	st := New()
	ctx := context.Background()
	seedSessionAndBot(t, st, "u1", "s1", "b1", "th-parent", "ws1")

	// Clear parent next_ready_at to simulate IDLE parent
	_ = st.ReleaseLease(ctx, "th-parent", "", 0, nil)
	st.mu.Lock()
	st.threads["th-parent"].NextReadyAt = nil
	st.mu.Unlock()

	payload := json.RawMessage(`{"worker_id":"wk-1","status":"SUCCEEDED"}`)
	if err := st.NotifySwarmWorkerDone(ctx, "u1", "th-parent", "wk-1", payload); err != nil {
		t.Fatalf("NotifySwarmWorkerDone 1 failed: %v", err)
	}
	// Repeat notification (even with slightly different payload) must dedup cleanly via swarm_done:wk-1
	if err := st.NotifySwarmWorkerDone(ctx, "u1", "th-parent", "wk-1", json.RawMessage(`{"worker_id":"wk-1","status":"SUCCEEDED","dup":true}`)); err != nil {
		t.Fatalf("NotifySwarmWorkerDone 2 failed: %v", err)
	}

	items, err := st.ListPendingInbox(ctx, "th-parent", 10)
	if err != nil {
		t.Fatalf("ListPendingInbox failed: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("expected 1 deduped inbox item, got %d", len(items))
	}
	if items[0].RequestID != "swarm_done:wk-1" || items[0].SenderKind != "SWARM" {
		t.Fatalf("unexpected inbox item: %+v", items[0])
	}

	parent, _ := st.GetThread(ctx, "th-parent")
	if parent.NextReadyAt == nil {
		t.Fatalf("expected parent thread next_ready_at to be set")
	}
}

func TestUserIsolationAndInboxDedup(t *testing.T) {
	st := New()
	ctx := context.Background()
	seedSessionAndBot(t, st, "alice", "s-alice", "b-alice", "th-alice", "ws-alice")
	seedSessionAndBot(t, st, "bob", "s-bob", "b-bob", "th-bob", "ws-bob")

	// Cross-user isolation checks
	if _, err := st.GetSession(ctx, "bob", "s-alice"); !errors.Is(err, seams.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for cross-user GetSession, got %v", err)
	}
	if _, err := st.GetWorkspace(ctx, "bob", "ws-alice"); !errors.Is(err, seams.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for cross-user GetWorkspace, got %v", err)
	}
	if _, err := st.GetBot(ctx, "bob", "b-alice"); !errors.Is(err, seams.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for cross-user GetBot, got %v", err)
	}
	bots, _ := st.ListBots(ctx, "bob", "s-alice")
	if len(bots) != 0 {
		t.Fatalf("expected 0 bots for bob in alice session, got %d", len(bots))
	}

	// OpenUserInboxItem dedup & isolation
	it1, err := st.OpenUserInboxItem(ctx, seams.UserInboxItem{
		ItemID: "inb-1", UserID: "alice", SessionID: "s-alice", ThreadID: "th-alice",
		Kind: "APPROVAL", DedupKey: "step:1", Title: "Approve exec",
	})
	if err != nil {
		t.Fatalf("OpenUserInboxItem 1 failed: %v", err)
	}
	it2, err := st.OpenUserInboxItem(ctx, seams.UserInboxItem{
		ItemID: "inb-2", UserID: "alice", SessionID: "s-alice", ThreadID: "th-alice",
		Kind: "APPROVAL", DedupKey: "step:1", Title: "Approve exec dup",
	})
	if err != nil {
		t.Fatalf("OpenUserInboxItem 2 failed: %v", err)
	}
	if it2.ItemID != it1.ItemID {
		t.Fatalf("expected dedup to return %s, got %s", it1.ItemID, it2.ItemID)
	}
	if _, err := st.GetUserInboxItem(ctx, "bob", "inb-1"); !errors.Is(err, seams.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for cross-user inbox item, got %v", err)
	}
	// Resolve allows opening same dedup_key again later
	if _, err := st.ResolveUserInboxItem(ctx, "alice", "inb-1", "RESOLVED", "alice"); err != nil {
		t.Fatalf("ResolveUserInboxItem failed: %v", err)
	}
	it3, err := st.OpenUserInboxItem(ctx, seams.UserInboxItem{
		ItemID: "inb-3", UserID: "alice", SessionID: "s-alice", ThreadID: "th-alice",
		Kind: "APPROVAL", DedupKey: "step:1", Title: "Re-opened",
	})
	if err != nil || it3.ItemID != "inb-3" {
		t.Fatalf("expected new item inb-3 after resolve, got %+v err=%v", it3, err)
	}
}

func TestEnqueueControlIdempotencyAndConflict(t *testing.T) {
	st := New()
	ctx := context.Background()
	seedSessionAndBot(t, st, "u1", "s1", "b1", "th1", "ws1")

	item := seams.ControlInboxItem{
		UserID:     "u1",
		ThreadID:   "th1",
		RequestID:  "req-1",
		PayloadSHA: "sha-aaa",
		Kind:       "SUBMIT",
		Payload:    json.RawMessage(`{"text":"hello"}`),
	}
	ex1, inserted1, err := st.EnqueueControl(ctx, item)
	if err != nil || !inserted1 || ex1 == nil {
		t.Fatalf("first EnqueueControl failed: ex=%+v inserted=%v err=%v", ex1, inserted1, err)
	}

	// Same request_id + same payload_sha -> returns existing, inserted=false
	ex2, inserted2, err := st.EnqueueControl(ctx, item)
	if err != nil || inserted2 || ex2.ID != ex1.ID {
		t.Fatalf("second EnqueueControl expected existing ID %d, got ex=%+v inserted=%v err=%v", ex1.ID, ex2, inserted2, err)
	}

	// Same request_id + different payload_sha -> ErrConflict
	conflictItem := item
	conflictItem.PayloadSHA = "sha-bbb"
	conflictItem.Payload = json.RawMessage(`{"text":"tampered"}`)
	if _, _, err := st.EnqueueControl(ctx, conflictItem); !errors.Is(err, seams.ErrConflict) {
		t.Fatalf("expected ErrConflict on mismatched payload_sha, got %v", err)
	}
}

func TestDeliverCrossBotMessageWakesIdleTarget(t *testing.T) {
	st := New()
	ctx := context.Background()
	seedSessionAndBot(t, st, "u1", "s1", "b1", "th1", "ws1")
	err := st.CreateBot(ctx,
		seams.Bot{BotID: "b2", UserID: "u1", SessionID: "s1", ThreadID: "th2", Slug: "reviewer"},
		seams.Thread{ThreadID: "th2", UserID: "u1", SessionID: "s1", AgentName: "reviewer", Kind: "BOT_MAIN", LifecycleStatus: "ACTIVE"},
	)
	if err != nil {
		t.Fatalf("CreateBot failed: %v", err)
	}

	err = st.DeliverCrossBotMessage(ctx, "th1", "th2", seams.ControlInboxItem{
		UserID:    "u1",
		RequestID: "botmsg-1",
		SenderID:  "b1",
		Payload:   json.RawMessage(`{"text":"please review"}`),
	})
	if err != nil {
		t.Fatalf("DeliverCrossBotMessage failed: %v", err)
	}
	th2, _ := st.GetThread(ctx, "th2")
	if th2.NextReadyAt == nil {
		t.Fatalf("expected IDLE target thread th2 to be woken")
	}
	inbox, _ := st.ListPendingInbox(ctx, "th2", 10)
	if len(inbox) != 1 || inbox[0].Kind != "BOT_MESSAGE" {
		t.Fatalf("expected 1 BOT_MESSAGE in th2 inbox, got %+v", inbox)
	}
}

func TestResolutionRacesTurnCancellation(t *testing.T) {
	ctx := t.Context()
	for range 100 {
		s := New()
		seedSessionAndBot(t, s, "u", "s", "b", "th", "")
		if err := s.CreateTurn(ctx, nil, seams.Turn{TurnID: "turn", UserID: "u", ThreadID: "th", Status: "WAITING"}); err != nil {
			t.Fatal(err)
		}
		if err := s.CreateInteraction(ctx, nil, seams.Interaction{InteractionID: "i", UserID: "u", ThreadID: "th", TurnID: "turn", Kind: "DESKTOP_TAKEOVER", Status: "PENDING"}); err != nil {
			t.Fatal(err)
		}
		item, err := s.OpenUserInboxItem(ctx, seams.UserInboxItem{ItemID: "item", UserID: "u", SessionID: "s", ThreadID: "th", Kind: "DESKTOP_TAKEOVER", PayloadJSON: json.RawMessage(`{"turn_id":"turn","interaction_id":"i"}`)})
		if err != nil {
			t.Fatal(err)
		}
		res := seams.InboxResolution{Item: *item, InteractionID: "i", Control: seams.ControlInboxItem{UserID: "u", ThreadID: "th", TurnID: "turn", RequestID: "respond", Kind: "RESPOND", Payload: json.RawMessage(`{"decision":"RESUME"}`)}, Events: []seams.SessionFeedEvent{{Kind: "inbox.resolved", Payload: json.RawMessage(`{}`)}}}
		start := make(chan struct{})
		done := make(chan error)
		go func() { <-start; done <- s.CommitResolution(ctx, res) }()
		cancelDone := make(chan error)
		go func() {
			<-start
			_, _, err := s.EnqueueControl(ctx, seams.ControlInboxItem{UserID: "u", ThreadID: "th", TurnID: "turn", RequestID: "cancel", Kind: "CANCEL"})
			cancelDone <- err
		}()
		close(start)
		if err := <-cancelDone; err != nil {
			t.Fatal(err)
		}
		err = <-done
		inter, _ := s.GetInteraction(ctx, "i")
		item, _ = s.GetUserInboxItem(ctx, "u", "item")
		feed, _ := s.ListUserFeed(ctx, "u", 0, 10)
		if inter.Status != item.Status || (err == nil && (item.Status != "RESOLVED" || len(feed) != 1)) || (err != nil && (!errors.Is(err, seams.ErrConflict) || item.Status != "CANCELLED" || len(feed) != 0)) {
			t.Fatal(err, inter.Status, item.Status, len(feed))
		}
	}
}
