package pg

import (
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/king-ly01/lyon-core/internal/seams"
	"github.com/king-ly01/lyon-sdk/pointcontext"
)

// Use only a disposable PostgreSQL database: the test installs the runtime schema.
func TestVoiceAndMemoryPostgres(t *testing.T) {
	dsn := os.Getenv("LYON_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("requires disposable LYON_TEST_PG_DSN")
	}
	ctx := t.Context()
	admin, err := NewPool(dsn, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	if err = Migrate(ctx, admin, "../../../../migrations"); err != nil {
		t.Fatal(err)
	}
	// Bypass schema_migrations so the DDL itself runs again.
	raw, err := os.ReadFile("../../../../migrations/0012_voice_calls_and_memory_kind.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = admin.Exec(ctx, string(raw)); err != nil {
		t.Fatal("repeat 0012", err)
	}
	var cascades int
	if err = admin.QueryRow(ctx, `SELECT count(*) FROM pg_constraint WHERE contype='f' AND confdeltype='c' AND (conrelid,confrelid) IN (('voice_calls'::regclass,'threads'::regclass),('voice_call_receipts'::regclass,'voice_calls'::regclass))`).Scan(&cascades); err != nil || cascades != 2 {
		t.Fatal("voice cascade constraints", cascades, err)
	}
	var tables, indexes int
	if err := admin.QueryRow(ctx, `SELECT count(*) FROM pg_class WHERE relname IN ('voice_calls','voice_call_receipts','voice_call_utterances') AND relrowsecurity AND relforcerowsecurity`).Scan(&tables); err != nil || tables != 3 {
		t.Fatal("voice RLS", tables, err)
	}
	if err := admin.QueryRow(ctx, `SELECT count(*) FROM pg_indexes WHERE schemaname=current_schema() AND indexname IN ('voice_calls_thread','voice_calls_bot','user_memories_live_key')`).Scan(&indexes); err != nil || indexes != 3 {
		t.Fatal("archive indexes", indexes, err)
	}
	app, err := NewPool(dsn, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	app.cfg.RuntimeParams["role"] = "app_user"
	s := New(app, admin)
	u := uuid.NewString()
	tid := "t" + u
	bid := "b" + u
	if err = s.CreateSessionWithPrimaryBot(ctx, u, seams.Session{SessionID: "s" + u}, seams.Bot{BotID: bid, Slug: "helper", UserID: u, SessionID: "s" + u, ThreadID: tid}, seams.Thread{ThreadID: tid, UserID: u, SessionID: "s" + u}, nil); err != nil {
		t.Fatal(err)
	}
	pc := pointcontext.PointContext{SelectionMode: "snap", AppName: "Editor", ControlName: "Save"}
	for _, observation := range []*pointcontext.PointContext{nil, &pc} {
		id := uuid.NewString()
		if err := s.CreateArtifact(ctx, seams.Artifact{UserID: u, SessionID: "s" + u, ArtifactID: id, Filename: "crop.png", PointContext: observation}); err != nil {
			t.Fatal(err)
		}
		got, err := s.GetArtifact(ctx, u, id)
		if err != nil || (got.PointContext == nil) != (observation == nil) || observation != nil && *got.PointContext != pc {
			t.Fatal("artifact JSONB round trip", err)
		}
		if _, err := s.GetArtifact(ctx, uuid.NewString(), id); err != seams.ErrNotFound {
			t.Fatal("foreign artifact", err)
		}
	}
	for _, scope := range []string{"USER", "BOT"} {
		m := seams.UserMemory{UserID: u, Scope: scope, Key: "Style", Content: "one"}
		if scope == "BOT" {
			m.BotID = bid
		}
		a, err := s.UpsertUserMemory(ctx, m)
		if err != nil || a.Kind != "FACT" {
			t.Fatal(err, a)
		}
		m.Key = "style"
		m.Content = "two"
		m.Kind = "RULE"
		b, err := s.UpsertUserMemory(ctx, m)
		if err != nil || b.MemoryID != a.MemoryID || b.Revision != 2 {
			t.Fatal(err, b)
		}
		if _, err = s.UpsertUserMemory(ctx, *b); err != nil {
			t.Fatal(err)
		}
		items, err := s.ListUserMemories(ctx, u, scope, m.BotID, "two", 20)
		if err != nil || len(items) != 1 || items[0].Kind != "RULE" {
			t.Fatal(err, items)
		}
	}
	if rules, err := s.ListUserMemories(ctx, u, "", "", "", 200, "RULE"); err != nil || len(rules) != 2 {
		t.Fatal(err, rules)
	}
	if facts, err := s.ListUserMemories(ctx, u, "", "", "", 200, "FACT"); err != nil || len(facts) != 0 {
		t.Fatal(err, facts)
	}
	c := seams.VoiceCall{ThreadID: tid, BotID: bid, CallID: "call", StartedAt: time.Now().UTC().Truncate(time.Microsecond), Timezone: "Asia/Shanghai", Revision: 1, TurnIDs: []string{"one"}, Utterances: []seams.VoiceCallUtterance{{Role: "user", Text: "复盘会"}, {Role: "assistant", Text: "OK", PlayedMS: 3}}}
	legacy := seams.VoiceArchive{Calls: []seams.VoiceCall{c}}
	legacy.Remember("old", "legacy", c)
	if err = s.ImportVoiceArchive(ctx, u, tid, legacy); err != nil {
		t.Fatal(err)
	}
	newer := c.Clone()
	newer.Revision++
	changed := c.Clone()
	changed.Utterances[0].Text = "changed"
	fresh := seams.VoiceCall{CallID: "fresh", TurnIDs: []string{"two"}, Revision: 1, StartedAt: c.StartedAt}
	for _, bad := range []seams.VoiceCall{newer, changed, {CallID: "collision", JobTurnIDs: []string{"one"}}, {CallID: "collision", JobTurnIDs: []string{"two"}}} {
		if err := s.ImportVoiceArchive(ctx, u, tid, seams.VoiceArchive{Calls: []seams.VoiceCall{fresh, bad}}); err != seams.ErrConflict {
			t.Fatal(bad.CallID, err)
		}
	}
	c.Revision++
	c.FeedbackComment = "good"
	if _, err = s.SaveVoiceCall(ctx, u, c, 1, "req", "digest"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.SaveVoiceCall(ctx, u, c, 1, "req", "different"); err != seams.ErrConflict {
		t.Fatal(err)
	}
	if _, err = s.SaveVoiceCall(ctx, u, c, 1, "other", "digest"); err != seams.ErrConflict {
		t.Fatal(err)
	}
	c.Revision++
	c.FeedbackComment = ""
	if _, err = s.SaveVoiceCall(ctx, u, c, 2, "req2", "digest"); err != nil {
		t.Fatal(err)
	}
	r, err := s.SaveVoiceCall(ctx, u, c, 1, "req", "digest")
	if err != nil || r.Revision != 2 || len(r.Utterances) != 2 || r.FeedbackComment != "good" {
		t.Fatal(err, r)
	}
	a, err := s.LoadVoiceArchive(ctx, u, tid)
	if err != nil || len(a.Calls) != 1 || len(a.Receipts) != 3 || a.Calls[0].FeedbackComment != "" || a.Calls[0].Utterances[1].PlayedMS != 3 {
		t.Fatal(err, a)
	}
	if calls, err := s.ListVoiceCalls(ctx, "other", tid); err != nil || len(calls) != 0 {
		t.Fatal(err, calls)
	}

	if err = s.ImportVoiceArchive(ctx, u, tid, legacy); err != nil {
		t.Fatal(err)
	}
	c.Revision = 4
	results := make(chan error, 2)
	for _, id := range []string{"race-a", "race-b"} {
		go func() { _, err := s.SaveVoiceCall(ctx, u, c, 3, id, "digest"); results <- err }()
	}
	first, second := <-results, <-results
	if !(first == nil && second == seams.ErrConflict || second == nil && first == seams.ErrConflict) {
		t.Fatal(first, second)
	}
	c.CallID = "other"
	c.Revision = 1
	if _, err = s.SaveVoiceCall(ctx, u, c, 0, "duplicate-turn", "digest"); err != seams.ErrConflict {
		t.Fatal(err)
	}
	c.TurnIDs = nil
	c.Utterances = nil
	c.Status = "active"
	if _, err = s.SaveVoiceCall(ctx, u, c, 0, "new", "digest"); err != nil {
		t.Fatal(err)
	}
	target, err := s.ActiveVoiceTarget(ctx, u, "s"+u)
	if err != nil || target.ThreadID != tid || target.BotID != bid || target.CallID != c.CallID {
		t.Fatal("active voice target", err)
	}
	item := seams.ControlInboxItem{
		UserID: u, ThreadID: tid, RequestID: seams.VoiceCapturePrefix + "crop", TurnID: uuid.NewString(), Kind: "SUBMIT", SenderID: u,
		Payload:      []byte(`{"attachment_artifact_ids":["crop"],"options":{"voice_mode":true}}`),
		VoiceCapture: &seams.VoiceCapture{VoiceTarget: target, SessionID: "s" + u, ArtifactID: "crop"},
	}
	if _, inserted, err := s.EnqueueControl(ctx, item); err != nil || !inserted {
		t.Fatal("voice capture enqueue", err)
	}
	bridge := item
	bridge.RequestID, bridge.TurnID = uuid.NewString(), uuid.NewString()
	bridge.VoiceCapture, bridge.PointArtifactIDs = nil, []string{"crop"}
	if got, inserted, err := s.EnqueueControl(ctx, bridge); err != nil || inserted || got.TurnID != item.TurnID {
		t.Fatal("late bridge did not reuse capture", got, err)
	}
	bridge.RequestID, bridge.TurnID = uuid.NewString(), uuid.NewString()
	bridge.PointArtifactIDs = []string{"second"}
	bridge.Payload = []byte(`{"attachment_artifact_ids":["second"]}`)
	if _, inserted, err := s.EnqueueControl(ctx, bridge); err != nil || !inserted {
		t.Fatal("bridge enqueue", err)
	}
	watcher := bridge
	watcher.RequestID, watcher.TurnID = seams.VoiceCapturePrefix+"second", uuid.NewString()
	watcher.PointArtifactIDs = nil
	watcher.VoiceCapture = &seams.VoiceCapture{VoiceTarget: target, SessionID: "s" + u, ArtifactID: "second"}
	if got, inserted, err := s.EnqueueControl(ctx, watcher); err != nil || inserted || got.TurnID != bridge.TurnID {
		t.Fatal("late watcher did not reuse bridge", got, err)
	}
	c.Revision, c.TurnIDs = 3, []string{bridge.TurnID}
	updated, err := s.SaveVoiceCall(ctx, u, c, 2, "subset", "digest")
	if err != nil || len(updated.TurnIDs) != 2 || updated.TurnIDs[0] != bridge.TurnID || updated.TurnIDs[1] != item.TurnID {
		t.Fatal("subset lost capture", updated, err)
	}
	end := time.Now().UTC()
	c.EndedAt, c.Status, c.Revision, c.TurnIDs = &end, "completed", 4, []string{}
	saved, err := s.SaveVoiceCall(ctx, u, c, 3, "hangup", "digest")
	if err != nil || len(saved.TurnIDs) != 1 || saved.TurnIDs[0] != item.TurnID {
		t.Fatal("hangup lost capture", saved, err)
	}
	calls, err := s.ListVoiceCalls(ctx, u, tid)
	if err != nil || len(calls) != 2 {
		t.Fatal(err, calls)
	}
	for _, call := range calls {
		if call.CallID == c.CallID && (call.Revision != 4 || len(call.TurnIDs) != 1 || call.TurnIDs[0] != item.TurnID) {
			t.Fatal("capture membership not persisted")
		}
	}
}
