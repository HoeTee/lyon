package store

import (
	"testing"

	"github.com/king-ly01/lyonex/internal/model"
)

func TestSessionPersistence(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	st, err := Open()
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	meta, err := st.Create("/tmp/ws", "gpt-4o", "")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := st.AppendMessage(meta.ID, model.Message{Role: "user", Content: "Fix the build error in main.go"}); err != nil {
		t.Fatalf("AppendMessage user: %v", err)
	}
	if err := st.AppendMessage(meta.ID, model.Message{Role: "assistant", Content: "Looking at main.go..."}); err != nil {
		t.Fatalf("AppendMessage assistant: %v", err)
	}

	msgs, err := st.LoadMessages(meta.ID)
	if err != nil {
		t.Fatalf("LoadMessages: %v", err)
	}
	if len(msgs) != 2 || msgs[0].Content != "Fix the build error in main.go" {
		t.Fatalf("unexpected messages: %+v", msgs)
	}

	list, err := st.List()
	if err != nil || len(list) != 1 {
		t.Fatalf("List: %v, len=%d", err, len(list))
	}
	if list[0].MessageCount != 2 || list[0].Title != "Fix the build error in main.go" {
		t.Errorf("unexpected meta: %+v", list[0])
	}

	// ReplaceMessages for /compact
	if err := st.ReplaceMessages(meta.ID, []model.Message{{Role: "user", Content: "[Compacted Summary] Fixed main.go"}}); err != nil {
		t.Fatalf("ReplaceMessages: %v", err)
	}
	msgs2, err := st.LoadMessages(meta.ID)
	if err != nil || len(msgs2) != 1 {
		t.Fatalf("after compact: %v, len=%d", err, len(msgs2))
	}
}
