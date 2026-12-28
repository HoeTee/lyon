package gateway

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestQueuedVoiceMembershipAndHangup(t *testing.T) {
	f, _ := waveFixture(t)
	ctx, repo := t.Context(), f.server.repo
	if err := repo.CreateTurn(ctx, nil, seams.Turn{UserID: f.user, ThreadID: "t", TurnID: "other-tab", Status: "RUNNING"}); err != nil {
		t.Fatal(err)
	}
	const path = "/v1/threads/t/turns"
	const submit = `{"input":"voice input","request_id":"voice-submit"}`
	id := waveDecode[createTurnResp](t, f.request("POST", path, submit, 202)).TurnID
	for _, scope := range [][2]string{{"foreign", "t"}, {f.user, "wrong-thread"}} {
		if _, err := repo.GetTurnOrPending(ctx, scope[0], scope[1], id); !errors.Is(err, seams.ErrNotFound) {
			t.Fatal(scope, err)
		}
	}
	call := `{"request_id":"` + uuid.Must(uuid.NewV7()).String() + `","call_id":"call","started_at":"2026-01-01T00:00:00Z","turn_ids":["` + id + `"]}`
	f.request("POST", "/v1/threads/t/voice-calls", call, 200)
	control := path + "/" + id + "/control"
	f.request("POST", control, `{"kind":"CANCEL","request_id":"wrong-rev","expected_revision":2}`, 409)
	receipt := waveDecode[map[string]any](t, f.request("POST", control, `{"kind":"STEER","text":"also stop this","request_id":"steer"}`, 200))
	if receipt["request_id"] != "steer" {
		t.Fatal(receipt)
	}
	for range 2 {
		f.request("POST", control, `{"kind":"CANCEL","request_id":"hangup","expected_revision":1}`, 200)
	}
	if replay := waveDecode[createTurnResp](t, f.request("POST", path, submit, 202)); replay.TurnID != id {
		t.Fatal(replay)
	}
	if cancelled, err := repo.GetTurn(ctx, id); err != nil || cancelled.Status != "CANCELLED" || cancelled.Revision != 2 {
		t.Fatal(cancelled, err)
	}
	if live, err := repo.GetActiveTurn(ctx, "t"); err != nil || live.TurnID != "other-tab" {
		t.Fatal(live, err)
	}
	pending, err := repo.ListPendingInbox(ctx, "t", 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range pending {
		if it.Kind != "CANCEL" {
			t.Fatalf("pending after hangup: %s", it.Kind)
		}
	}
}
