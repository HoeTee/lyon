package tui

import (
	"bytes"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/king-ly01/lyon-harness/internal/store"
	"github.com/king-ly01/lyon-harness/internal/ui"
)

func sample(cols int) store.UIState {
	return store.UIState{Cols: cols, Rows: 14, ActiveBotID: "1", LocalWorkspace: store.Workspace{Status: "ONLINE"}, Bots: []store.BotSummary{
		{ID: "2", Slug: "测试机器人", Status: "WAITING", ProgressSummary: "正在检查"},
		{ID: "1", Slug: "assistant", Status: "RUNNING", IsPrimary: true, ActiveSwarmCount: 3},
		{ID: "3", Slug: "secret", Hidden: true},
	}, ThreadView: store.ThreadView{StreamingDraft: "# Hello\n**世界**"}}
}

func TestLayout(t *testing.T) {
	for _, width := range []int{96, 95, 140, 50, 20, 1} {
		v := sample(width)
		f := Render(v, false)
		text := strings.Join(f.Lines, "\n")
		if len(f.Lines) != v.Rows || strings.Contains(text, "secret") || strings.Contains(text, "\x1b") {
			t.Fatal(text)
		}
		if width >= 96 {
			for _, line := range f.Lines {
				left, _, found := strings.Cut(line, "│")
				if !found || ui.DisplayWidth(left) != 26 {
					t.Fatal(line)
				}
			}
			for _, want := range []string{"★ @assistant", "● Swarm 3", "@测试机器人", "Ctrl+Y", "◆  Hello", "世界", "└─ 正在检查", "› "} {
				if !strings.Contains(text, want) {
					t.Fatalf("missing %s:\n%s", want, text)
				}
			}
		} else if strings.Contains(text, "★") || strings.Contains(text, "│") || width == 95 && !strings.Contains(text, "@assistant · LOCAL online · Needs You 0 · Swarm 3") {
			t.Fatal(text)
		}
		v.StreamingDraft = "```go\n" + strings.Repeat("测试", 23) + "\n```\n" + strings.Repeat("长文本", 45)
		for _, line := range Render(v, true).Lines {
			if !utf8.ValidString(line) || ui.DisplayWidth(line) > width {
				t.Fatalf("width %d: %q", width, line)
			}
		}
	}
}

func TestDrawerKeys(t *testing.T) {
	var s store.Store
	s.Reduce(store.SetDimensions{Cols: 100, Rows: 12})
	kinds := []string{"APPROVAL", "QUESTION", "MCP_TRUST", "BOT_CREATE_PROPOSAL", "ROUTINE_CREATE_PROPOSAL", "UNKNOWN_RECONCILE", "BOT_ESCALATION"}
	for _, kind := range kinds {
		s.Reduce(store.Event{Kind: "inbox.opened", Payload: []byte(`{"item_id":"` + kind + `","item_kind":"` + kind + `","title":"请求"}`)})
	}
	press := func(k ui.KeyEvent) *InboxIntent {
		a, i := HandleKey(s.Snapshot(), k)
		if a != nil {
			s.Reduce(a)
		}
		return i
	}
	before := Render(s.Snapshot(), false)
	var out bytes.Buffer
	term := ui.NewTestTerminal(strings.NewReader("\t\x1b[B"), &out, 100, 12, true)
	rs := ui.NewRenderState(term)
	for range 2 {
		k, err := term.ReadKey()
		if err != nil {
			t.Fatal(err)
		}
		press(k)
	}
	f := Render(s.Snapshot(), false)
	if err := rs.RenderWithCursor(f.Lines, f.CursorRow, f.CursorCol); err != nil {
		t.Fatal(err)
	}
	for _, kind := range kinds {
		if !strings.Contains(out.String(), kind+" · 请求") {
			t.Fatal(out.String())
		}
	}
	for _, tc := range []struct {
		key  ui.KeyEvent
		want string
	}{{ui.KeyEvent{Kind: ui.KeyRune, Rune: 'a'}, "allow"}, {ui.KeyEvent{Kind: ui.KeyRune, Rune: 'd'}, "deny"}, {ui.KeyEvent{Kind: ui.KeyEnter}, "open"}} {
		if got := press(tc.key); got == nil || got.ItemID != "QUESTION" || got.Action != tc.want {
			t.Fatal(got)
		}
	}
	press(ui.KeyEvent{Kind: ui.KeyTab})
	after := Render(s.Snapshot(), false)
	if err := rs.RenderWithCursor(after.Lines, after.CursorRow, after.CursorCol); err != nil {
		t.Fatal(err)
	}
	if after.CursorRow != before.CursorRow || after.CursorCol != 29 || !strings.HasSuffix(out.String(), "› \r\x1b[29C") {
		t.Fatal(out.String())
	}
}

func TestNoColor(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	v := sample(96)
	v.Bots[0].Slug = "\033[31mpeer\033[0m"
	v.StreamingDraft += "\x1b[2J"
	for _, color := range []bool{false, true} {
		if text := strings.Join(Render(v, color).Lines, "\n"); strings.ContainsRune(text, '\x1b') || !strings.Contains(text, "世界") {
			t.Fatal(text)
		}
	}
}
