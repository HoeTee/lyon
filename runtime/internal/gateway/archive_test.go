package gateway

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestVoiceRepoAcrossPodsAndFeedback(t *testing.T) {
	f, _ := waveFixture(t)
	repo := f.server.repo
	body := voiceBody(voiceBase + `,"timezone":"Asia/Shanghai","feedback":"up","feedback_comment":"useful","utterances":[{"role":"user","text":"复盘会"}]`)
	f.request("POST", voicePath, body, 200)
	if _, err := os.Stat(filepath.Join(f.server.speech.dir, "preferences", sha256Hex([]byte(f.user)), "voice-calls", sha256Hex([]byte("t"))+".json")); !os.IsNotExist(err) {
		t.Fatal("unexpected file archive", err)
	}
	other := NewPublicServer(PublicConfig{Auth: speechTestAuth{}, Repo: repo})
	other.speech.dir = t.TempDir()
	f.handler = other.Handler()
	patch := func(fields string) voiceCall {
		return waveDecode[voiceCall](t, f.request("PATCH", voicePath+"/c", voiceBody(fields), 200))
	}
	if c := patch(`"feedback":"down"`); c.FeedbackComment != "useful" || c.Revision != 2 || c.Timezone != "Asia/Shanghai" {
		t.Fatal(c)
	}
	patch(`"feedback_comment":""`)
	calls, err := repo.ListVoiceCalls(t.Context(), f.user, "t")
	if err != nil || len(calls) != 1 || calls[0].Feedback != "down" || calls[0].FeedbackComment != "" || calls[0].Utterances[0].Text != "复盘会" {
		t.Fatal(err, calls)
	}
	if c := waveDecode[voiceCall](t, f.request("POST", voicePath, body, 200)); c.Revision != 1 || c.FeedbackComment != "useful" {
		t.Fatal(c)
	}
}

func TestVoiceLegacyConflictPreservesFile(t *testing.T) {
	f, _ := waveFixture(t)
	path := filepath.Join(f.server.speech.dir, "preferences", sha256Hex([]byte(f.user)), "voice-calls", sha256Hex([]byte("t"))+".json")
	stored := voiceCall{ThreadID: "t", CallID: "stored", Revision: 1, TurnIDs: []string{"one"}}
	if _, err := f.server.repo.SaveVoiceCall(t.Context(), f.user, stored, 0, "", ""); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []voiceCall{{CallID: "stored", Revision: 2}, {CallID: "other", JobTurnIDs: []string{"one"}}, {CallID: "other", TurnIDs: []string{"two"}}} {
		archive := voiceCallState{Calls: []voiceCall{{CallID: "fresh", JobTurnIDs: []string{"two"}}, bad}}
		if err := saveSpeechJSON(path, archive); err != nil {
			t.Fatal(err)
		}
		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		f.request("GET", voicePath, "", 409)
		if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
			t.Fatal("legacy file changed", err)
		}
		if _, err := os.Stat(path + ".migrated"); !os.IsNotExist(err) {
			t.Fatal("unexpected migration marker", err)
		}
	}
}

func TestVoiceLegacyImport(t *testing.T) {
	f, _ := waveFixture(t)
	path := filepath.Join(f.server.speech.dir, "preferences", sha256Hex([]byte(f.user)), "voice-calls", sha256Hex([]byte("t"))+".json")
	old := voiceCall{CallID: "c", BotID: "b", ThreadID: "t", Revision: 9, StartedAt: time.Now().UTC(), Feedback: "down", Utterances: []voiceUtterance{{Role: "user", Text: "original"}}}
	archive := voiceCallState{Calls: []voiceCall{old}}
	archive.Remember("request", "digest", old)
	if err := saveSpeechJSON(path, archive); err != nil {
		t.Fatal(err)
	}
	if calls := waveDecode[voiceCallState](t, f.request("GET", voicePath, "", 200)).Calls; len(calls) != 1 || calls[0].Revision != 9 {
		t.Fatal(calls)
	}
	f.request("PATCH", voicePath+"/c", voiceBody(`"feedback":"up"`), 200)
	if err := saveSpeechJSON(path, archive); err != nil {
		t.Fatal(err)
	}
	f.request("GET", voicePath, "", 200)
	state, err := f.server.repo.LoadVoiceArchive(t.Context(), f.user, "t")
	if err != nil || len(state.Calls) != 1 || state.Calls[0].Revision != 10 || state.Calls[0].Feedback != "up" {
		t.Fatal(err, state)
	}
	replay, err := state.Replay("request", "digest")
	if err != nil || replay == nil || replay.Utterances[0].Text != "original" {
		t.Fatal(err, replay)
	}
}

func TestMemoryKindAPI(t *testing.T) {
	f, _ := waveFixture(t)
	const path = "/v1/me/memories"
	post := func(body string) seams.UserMemory {
		return waveDecode[seams.UserMemory](t, f.request("POST", path, body, 201))
	}
	if m := post(`{"key":"language","content":"Go"}`); m.Kind != "FACT" {
		t.Fatal(m)
	}
	m := post(`{"key":"prefix","content":"hi","kind":"RULE"}`)
	if m.Kind != "RULE" {
		t.Fatal(m)
	}
	id := path + "/" + m.MemoryID
	if saved := waveDecode[seams.UserMemory](t, f.request("PATCH", id, `{"content":"hello"}`, 200)); saved.Kind != "RULE" || saved.Content != "hello" {
		t.Fatal(saved)
	}
	for _, kind := range []string{"", "RULE", "FACT"} {
		url := path
		if kind != "" {
			url += "?kind=" + kind
		}
		items := waveDecode[struct{ Memories []seams.UserMemory }](t, f.request("GET", url, "", 200)).Memories
		if kind == "" && len(items) != 2 || kind != "" && (len(items) != 1 || items[0].Kind != kind) {
			t.Fatal(kind, items)
		}
	}
	if saved := waveDecode[seams.UserMemory](t, f.request("PATCH", id, `{"kind":"FACT"}`, 200)); saved.Kind != "FACT" {
		t.Fatal(saved)
	}
	f.request("GET", path+"?kind=bad", "", 400)
	f.request("POST", path, `{"key":"x","content":"y","kind":"bad"}`, 400)
	f.request("PATCH", id, `{"kind":"bad"}`, 400)
}
