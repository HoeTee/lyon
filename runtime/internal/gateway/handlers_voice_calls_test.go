package gateway

import (
	"bytes"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestVoiceCallProjection(t *testing.T) {
	f, _ := waveFixture(t)
	repo := f.server.repo
	for _, id := range []string{"first", "typed", "last"} {
		if err := repo.CreateTurn(t.Context(), nil, seams.Turn{ThreadID: "t", TurnID: id, UserID: f.user, Status: "SUCCEEDED"}); err != nil {
			t.Fatal(err)
		}
	}
	const path = "/v1/threads/t/voice-calls"
	body := func(fields string) string {
		return `{"request_id":"` + uuid.Must(uuid.NewV7()).String() + `",` + fields + `}`
	}
	const base = `"call_id":"c","started_at":"2026-01-01T00:00:00Z"`
	f.request("POST", path, body(base+`,"turn_ids":["missing"]`), 404)
	f.request("POST", path, body(base), 200)
	final := body(base + `,"ended_at":"2026-01-01T00:00:31Z","turn_ids":["first","last"]`)
	receipt := f.request("POST", path, final, 200)
	f.request("PATCH", path+"/c", body(`"feedback":"bad"`), 400)
	f.request("PATCH", path+"/c", body(`"feedback":"up","title":"Demo","summary":"Review"`), 200)
	f.handler = NewPublicServer(PublicConfig{Auth: speechTestAuth{}, Repo: repo}).Handler()
	if !bytes.Equal(receipt, f.request("POST", path, final, 200)) {
		t.Fatal("replay changed receipt")
	}
	f.request("POST", path, strings.Replace(final, "31Z", "32Z", 1), 409)
	calls := waveDecode[struct{ Calls []voiceCall }](t, f.request("GET", path, "", 200)).Calls
	if len(calls) != 1 {
		t.Fatal(calls)
	}
	c := calls[0]
	if c.ThreadID != "t" || c.BotID != "b" || c.Duration != 31 || c.Status != "completed" || strings.Join(c.TurnIDs, ",") != "first,last" || c.Feedback != "up" || c.Title != "Demo" || c.Summary != "Review" {
		t.Fatal(c)
	}
	if waveDecode[voiceCall](t, f.request("PATCH", path+"/c", body(`"feedback":""`), 200)).Feedback != "" {
		t.Fatal("feedback not cleared")
	}
	f.user = "another"
	f.request("GET", path, "", 404)
	f.request("POST", path, final, 404)
	f.request("PATCH", path+"/c", body(`"feedback":"down"`), 404)
}
