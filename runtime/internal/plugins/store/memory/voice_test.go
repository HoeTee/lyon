package memory_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/internal/plugins/store/memory"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestHangupPreservesVoiceCapture(t *testing.T) {
	s, ctx := memory.New(), t.Context()
	if err := s.CreateSessionWithPrimaryBot(ctx, "u", seams.Session{SessionID: "s"}, seams.Bot{BotID: "b"}, seams.Thread{ThreadID: "t"}, nil); err != nil {
		t.Fatal(err)
	}
	c := seams.VoiceCall{ThreadID: "t", BotID: "b", CallID: "c", Status: "active", Revision: 1, TurnIDs: []string{"client"}}
	if _, err := s.SaveVoiceCall(ctx, "u", c, 0, "open", "digest"); err != nil {
		t.Fatal(err)
	}
	target, err := s.ActiveVoiceTarget(ctx, "u", "s")
	if err != nil {
		t.Fatal(err)
	}
	if _, inserted, err := s.EnqueueControl(ctx, seams.ControlInboxItem{
		UserID: "u", ThreadID: "t", RequestID: seams.VoiceCapturePrefix + "crop", TurnID: "capture", Kind: "SUBMIT",
		Payload:      []byte(`{"attachment_artifact_ids":["crop"]}`),
		VoiceCapture: &seams.VoiceCapture{VoiceTarget: target, SessionID: "s", ArtifactID: "crop"},
	}); err != nil || !inserted {
		t.Fatal("enqueue", err)
	}
	end := time.Now()
	c.EndedAt, c.Status, c.Revision, c.TurnIDs = &end, "completed", 3, []string{}
	saved, err := s.SaveVoiceCall(ctx, "u", c, 2, "hangup", "digest")
	if err != nil || len(saved.TurnIDs) != 1 || saved.TurnIDs[0] != "capture" {
		t.Fatal("hangup lost capture", saved, err)
	}
	calls, err := s.ListVoiceCalls(ctx, "u", "t")
	if err != nil || len(calls) != 1 || len(calls[0].TurnIDs) != 1 || calls[0].TurnIDs[0] != "capture" {
		t.Fatal(calls, err)
	}
}

func TestVoiceImportConflict(t *testing.T) {
	s := memory.New()
	c := seams.VoiceCall{ThreadID: "t", CallID: "stored", Revision: 2, JobTurnIDs: []string{"one"}, Utterances: []seams.VoiceCallUtterance{{Role: "user", Text: "original"}}}
	if err := s.ImportVoiceArchive(t.Context(), "u", "t", seams.VoiceArchive{Calls: []seams.VoiceCall{c}}); err != nil {
		t.Fatal(err)
	}
	newer := c.Clone()
	newer.Revision++
	changed := c.Clone()
	changed.Utterances[0].Text = "different"
	older := changed.Clone()
	older.Revision--
	fresh := seams.VoiceCall{CallID: "fresh", JobTurnIDs: []string{"two"}}
	for _, bad := range []seams.VoiceCall{newer, changed, older, {CallID: "collision", TurnIDs: []string{"one"}}, {CallID: "collision", TurnIDs: []string{"two"}}} {
		if err := s.ImportVoiceArchive(t.Context(), "u", "t", seams.VoiceArchive{Calls: []seams.VoiceCall{fresh, bad}}); err != seams.ErrConflict {
			t.Fatal(bad.CallID, err)
		}
	}
	if calls, err := s.ListVoiceCalls(t.Context(), "u", "t"); err != nil || len(calls) != 1 || calls[0].Revision != 2 || calls[0].Utterances[0].Text != "original" {
		t.Fatal(calls, err)
	}
}

func TestVoiceConcurrentCASAndReplay(t *testing.T) {
	s := memory.New()
	ctx := t.Context()
	c := seams.VoiceCall{ThreadID: "t", CallID: "c", Revision: 1, StartedAt: time.Now(), Utterances: []seams.VoiceCallUtterance{{Role: "user", Text: "original"}}}
	if _, err := s.SaveVoiceCall(ctx, "u", c, 0, "create", "digest"); err != nil {
		t.Fatal(err)
	}
	c.Utterances[0].Text = "replacement"
	replay, err := s.SaveVoiceCall(ctx, "u", c, 0, "create", "digest")
	if err != nil || replay.Utterances[0].Text != "original" {
		t.Fatal(err, replay)
	}
	c.Revision = 2
	results := make(chan error, 8)
	for i := range 8 {
		go func() { _, err := s.SaveVoiceCall(ctx, "u", c, 1, fmt.Sprint(i), "digest"); results <- err }()
	}
	success := 0
	for range 8 {
		if err := <-results; err == nil {
			success++
		} else if err != seams.ErrConflict {
			t.Fatal(err)
		}
	}
	if success != 1 {
		t.Fatal(success)
	}
	replay, err = s.SaveVoiceCall(ctx, "u", c, 0, "create", "digest")
	if err != nil || replay.Revision != 1 || len(replay.Utterances) != 0 {
		t.Fatal(err, replay)
	}
	if _, err = s.SaveVoiceCall(ctx, "u", c, 0, "create", "different"); err != seams.ErrConflict {
		t.Fatal(err)
	}
	if calls, err := s.ListVoiceCalls(ctx, "other", "t"); err != nil || len(calls) != 0 {
		t.Fatal(err, calls)
	}
}
