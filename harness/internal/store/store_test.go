package store

import (
	"encoding/json"
	"testing"
)

func send(t *testing.T, s *Store, frames ...string) {
	t.Helper()
	for _, raw := range frames {
		var e Event
		if err := json.Unmarshal([]byte(raw), &e); err != nil {
			t.Fatal(err)
		}
		s.Reduce(e)
	}
}

func roster(t *testing.T) *Store {
	s := new(Store)
	send(t, s, `{"kind":"bot.created","payload":{"bot_id":"a","is_primary":true,"thread_id":"ta","slug":"assistant"}}`, `{"kind":"bot.created","payload":{"bot_id":"b","thread_id":"tb"}}`)
	return s
}

func TestSwitchAndResync(t *testing.T) {
	s := roster(t)
	s.Reduce(Event{Kind: "turn.started", TurnID: "one", Seq: 42, Revision: 3})
	s.Reduce(Event{Kind: "assistant.text.delta", TurnID: "one", Text: "first", DeltaCursor: "9-1"})
	s.Reduce(SelectBot{"b"})
	s.Reduce(Event{Kind: "assistant.text.delta", ThreadID: "ta", Text: "late"})
	if v := s.Snapshot(); v.Cursor != 0 || v.StreamingDraft != "" || v.ActiveTurnID != "" || v.DeltaCursor != "" {
		t.Fatal(v)
	}
	s.Reduce(Event{Kind: "turn.started", TurnID: "two", Seq: 1})
	s.Reduce(Event{Kind: "assistant.text.delta", Text: "second"})
	s.Reduce(SelectBot{"a"})
	if v := s.Snapshot(); v.Cursor != 42 || v.StreamingDraft != "first" || v.ActiveTurnRev != 3 || v.DeltaCursor != "9-1" {
		t.Fatal(v)
	}
	send(t, s, `{"kind":"resync","thread_id":"ta","payload":{"applied_seq":5,"delta_cursor":"2-0","turn_id":"new"}}`)
	s.Reduce(Event{Kind: "assistant.text.delta", TurnID: "one", Text: "stale"})
	if v := s.Snapshot(); v.Cursor != 5 || v.StreamingDraft != "" || v.ActiveTurnID != "new" || v.DeltaCursor != "2-0" {
		t.Fatal(v)
	}
	s.Reduce(Event{Kind: "assistant.message", Seq: 6, Text: "final"})
	s.Reduce(Event{Kind: "assistant.message", Seq: 6, Text: "duplicate"})
	if v := s.Snapshot(); len(v.Messages) != 1 || v.Messages[0].Text != "final" {
		t.Fatal(v)
	}
	s.Reduce(SelectBot{"b"})
	if v := s.Snapshot(); v.Cursor != 1 || v.StreamingDraft != "second" {
		t.Fatal(v)
	}
}

func TestSwarm(t *testing.T) {
	s := roster(t)
	for _, tc := range []struct {
		payload string
		want    int
	}{
		{`{"bot_id":"b","workers":[{"worker_id":"x"},{"worker_id":"y"},"z"]}`, 3},
		{`{"bot_id":"b","workers":[{"worker_id":"x"}]}`, 3},
		{`{"bot_id":"b","worker_id":"x","status":"SUCCEEDED"}`, 2},
		{`{"bot_id":"b","worker_id":"x"}`, 2},
		{`{"bot_id":"b","cancelled":["y",{"worker_id":"z"}]}`, 0},
	} {
		s.Reduce(Event{Kind: "swarm.updated", Payload: json.RawMessage(tc.payload)})
		v := s.Snapshot()
		if v.Bots[1].ActiveSwarmCount != tc.want || v.Bots[0].ActiveSwarmCount != 0 {
			t.Fatal(v.Bots)
		}
	}
}

func TestResetAndReplay(t *testing.T) {
	s := roster(t)
	view := ThreadView{Cursor: 80, DeltaCursor: "10-2", Messages: []ChatMessage{{"user", "hello"}}}
	s.Reduce(ResetForResync{ThreadID: "ta", View: view})
	view.Messages[0].Text = "mutated"
	for _, id := range []string{"9-8", "10-1", "10-2", "10-3", "10-3"} {
		s.Reduce(Event{Kind: "assistant.text.delta", Text: "x", DeltaCursor: id})
	}
	if v := s.Snapshot(); v.StreamingDraft != "x" || v.Messages[0].Text != "hello" {
		t.Fatal(v)
	}
	s.Reduce(ResetForResync{ThreadID: "ta", View: ThreadView{Cursor: 2}})
	if v := s.Snapshot(); v.Cursor != 2 || v.StreamingDraft != "" || len(v.Messages) != 0 {
		t.Fatal(v)
	}
}

func TestInboxReplayAndIsolation(t *testing.T) {
	s := roster(t)
	const open = `{"kind":"inbox.opened","payload":{"item_id":"i","item_kind":"QUESTION","payload_json":{"v":1}}}`
	send(t, s, open, open)
	v := s.Snapshot()
	if len(v.OpenInbox) != 1 || v.OpenInbox[0].Kind != "QUESTION" {
		t.Fatal(v)
	}
	v.OpenInbox[0].PayloadJSON[0] = '!'
	v.Bots[0].ID = "changed"
	if got := s.Snapshot(); got.Bots[0].ID != "a" || !json.Valid(got.OpenInbox[0].PayloadJSON) {
		t.Fatal(got)
	}
	send(t, s, `{"kind":"inbox.resolved","payload":{"item_id":"i"}}`)
	if len(s.Snapshot().OpenInbox) != 0 {
		t.Fatal("still open")
	}
	send(t, s, open, `{"kind":"inbox.cancelled","payload":{"item_id":"i"}}`)
	if len(s.Snapshot().OpenInbox) != 0 {
		t.Fatal("still open")
	}
}

func TestTurnUsageAndActivity(t *testing.T) {
	s := roster(t)
	send(t, s, `{"kind":"turn.started","turn_id":"t"}`, `{"kind":"tool.started","payload":{"tool":"read"}}`)
	if v := s.Snapshot(); v.ActivityLabel != "read" || v.Bots[0].Status != "RUNNING" {
		t.Fatal(v)
	}
	send(t, s, `{"kind":"tool.completed"}`, `{"kind":"turn.waiting"}`)
	if s.Snapshot().Bots[0].Status != "WAITING" {
		t.Fatal("expected waiting")
	}
	const usage = `{"kind":"turn.usage","tokens_in":20,"tokens_out":10,"cache_read_tokens":6,"reasoning_tokens":3,"total_tokens":30}`
	send(t, s, usage, usage)
	if got := s.Snapshot().Usage; got != (UsageSnapshot{20, 6, 10, 3, 30}) {
		t.Fatal(got)
	}
	send(t, s, `{"kind":"turn.succeeded","payload":{"usage":{"prompt_tokens":21,"cached_tokens":7,"completion_tokens":12,"reasoning_tokens":4,"total_tokens":33}}}`)
	if v := s.Snapshot(); v.Usage != (UsageSnapshot{21, 7, 12, 4, 33}) || v.ActiveTurnID != "" || v.ActivityLabel != "" || v.Bots[0].Status != "IDLE" {
		t.Fatal(v)
	}
}

func TestRosterAndWorkspaces(t *testing.T) {
	s := roster(t)
	send(t, s, `{"kind":"bot.updated","payload":{"bot_id":"b","slug":"peer"}}`, `{"kind":"bot.progress","payload":{"bot_id":"b","summary":"testing"}}`, `{"kind":"workspace.status","payload":{"execution_kind":"LOCAL","status":"ONLINE"}}`, `{"kind":"workspace.status","payload":{"execution_kind":"CLOUD","status":"STARTING"}}`)
	s.Reduce(SelectBot{"b"})
	if v := s.Snapshot(); v.ActiveThreadID != "tb" || v.Bots[1].Slug != "peer" || v.Bots[1].ProgressSummary != "testing" || v.LocalWorkspace.Status != "ONLINE" || v.CloudWorkspace.Status != "STARTING" {
		t.Fatal(v)
	}
	send(t, s, `{"kind":"bot.removed","payload":{"bot_id":"b"}}`)
	if v := s.Snapshot(); len(v.Bots) != 1 || v.ActiveBotID != "a" {
		t.Fatal(v)
	}
}
