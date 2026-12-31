package seams

import (
	"encoding/json"
	"testing"
)

func TestPublicReplyIgnoresIntermediateText(t *testing.T) {
	for payload, want := range map[string]bool{
		`{"content":"answer"}`:                                   true,
		`{"content":"answer","tool_calls":[]}`:                   true,
		`{"content":"checking","tool_calls":[{"id":"pending"}]}`: false,
		`{"content":"private","private":true}`:                   false,
		`{"content":" ","tool_calls":null}`:                      false,
	} {
		event := ThreadEvent{Kind: "assistant_message", Status: "COMMITTED", Payload: json.RawMessage(payload)}
		if event.PublicReply() != want {
			t.Errorf("unexpected reply classification: %s", payload)
		}
		event.Status = "ABORTED"
		if event.PublicReply() {
			t.Error("aborted reply advanced cursor")
		}
	}
}

func TestClientCannotSetProgressDetail(t *testing.T) {
	data, err := PreserveReplyCursor(json.RawMessage(`{"last_reply_seq":7}`), json.RawMessage(`{"Progress_Detail":{"operation":"fake","subject":"untrusted"},"summary":"changed"}`))
	var got BotProgress
	if err != nil || json.Unmarshal(data, &got) != nil || got.ProgressDetail != nil || got.LastReplySeq != 7 || got.Summary != "changed" {
		t.Fatal(got, err)
	}
}
