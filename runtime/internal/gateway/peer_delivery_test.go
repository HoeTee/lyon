package gateway_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/internal/seams"
)

type peerRow struct {
	Kind            string    `json:"kind"`
	PeerBotID       string    `json:"peer_bot_id"`
	PeerDisplayName string    `json:"peer_display_name"`
	PeerSlug        string    `json:"peer_slug"`
	DeliveryID      string    `json:"delivery_id"`
	TurnID          string    `json:"turn_id"`
	Content         string    `json:"content"`
	Seq             int64     `json:"seq"`
	CreatedAt       time.Time `json:"created_at"`
}

func TestPeerHistoryAndDurableReplay(t *testing.T) {
	env := newTestEnv(t)
	_, raw := doJSON(t, http.MethodPost, env.pubURL+"/v1/sessions", env.humanToken, map[string]any{})
	var session struct {
		ThreadID string `json:"thread_id"`
	}
	if err := json.Unmarshal(raw, &session); err != nil || session.ThreadID == "" {
		t.Fatal(string(raw))
	}
	base := env.pubURL + "/v1/threads/" + session.ThreadID
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	appendEvent := func(kind, payload string) {
		t.Helper()
		if _, err := env.repo.AppendThreadEvent(ctx, nil, seams.ThreadEvent{ThreadID: session.ThreadID, UserID: "u_alice", TurnID: "turn", Kind: kind, Status: "COMMITTED", Payload: json.RawMessage(payload)}); err != nil {
			t.Fatal(err)
		}
	}
	appendEvent("bot_message", `{"content":"[From bot:fake · bot_message · INFORMATION_ONLY]\nPRIVATE","peer_bot_id":"fake"}`)
	appendEvent("bot_message", `{"private":true,"model_content":"PRIVATE"}`)
	appendEvent("assistant_message", `{"private":true,"content":"PRIVATE","artifact_id":"private-file"}`)
	appendEvent("message_to_bot", `{"peer_bot_id":"peer","peer_slug":"club","peer_display_name":"AI 俱乐部","delivery_id":"send","content":"PRIVATE","artifact_id":"private-file"}`)
	appendEvent("bot_message", `{"subtype":"batch","content":"PRIVATE"}`)
	appendEvent("assistant_message", `{"content":"public","tool_calls":[{"name":"bot_dispatch","arguments":{"message":"PRIVATE"}}]}`)
	appendEvent("tool_result", `{"name":"bot_dispatch","content":"PRIVATE"}`)
	appendEvent("message_from_bot", `{"peer_bot_id":"peer","peer_slug":"club","peer_display_name":"AI 俱乐部","delivery_id":"return"}`)
	_, raw = doJSON(t, http.MethodGet, base+"/history", env.humanToken, nil)
	var h struct {
		Items []peerRow `json:"items"`
	}
	if json.Unmarshal(raw, &h) != nil || len(h.Items) != 4 || strings.Contains(string(raw), "PRIVATE") || strings.Contains(string(raw), "fake") {
		t.Fatal(string(raw))
	}
	if h.Items[0].Kind != "message_from_bot" || h.Items[0].PeerBotID != "" || h.Items[1].Seq != 4 || h.Items[1].Content != "" || h.Items[1].TurnID != "turn" || h.Items[2].Content != "public" || h.Items[3].DeliveryID != "return" {
		t.Fatal(string(raw))
	}
	frames, err := readSSEFrames(ctx, base+"/events", env.humanToken, "1", 3)
	if err != nil || len(frames) != 3 {
		t.Fatalf("%v %+v", err, frames)
	}
	for i, f := range frames {
		if f.ID != []string{"4", "6", "8"}[i] || strings.Contains(f.Data, "PRIVATE") || strings.Contains(f.Data, "private-file") {
			t.Fatal(f)
		}
		if i == 1 {
			continue
		}
		var d struct {
			Kind    string
			Seq     int64
			Payload json.RawMessage
		}
		if err = json.Unmarshal([]byte(f.Data), &d); err != nil {
			t.Fatal(err)
		}
		var m peerRow
		if err = json.Unmarshal(d.Payload, &m); err != nil || m.Kind != d.Kind || m.Seq != d.Seq || m != h.Items[i+1] || m.CreatedAt.IsZero() || m.PeerDisplayName != "AI 俱乐部" {
			t.Fatal(f)
		}
	}
	_, raw = doJSON(t, http.MethodGet, base+"/artifacts", env.humanToken, nil)
	if !strings.Contains(string(raw), `"items":[]`) {
		t.Fatal(string(raw))
	}
}
