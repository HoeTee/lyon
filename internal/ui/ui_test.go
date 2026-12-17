package ui

import (
	"bytes"
	"errors"
	"io"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/king-ly01/lyonex/internal/model"
	"github.com/king-ly01/lyonex/internal/permissions"
	"github.com/king-ly01/lyonex/internal/tools"
)

const badFD = ^uintptr(0)

var (
	decstbmRe = regexp.MustCompile(`\x1b\[[0-9;]*r`)
	altScreen = []string{"\x1b[?1049h", "\x1b[?1049l", "\x1b[?47h", "\x1b[?47l"}
)

func assertNoForbiddenSeqs(t *testing.T, out string) {
	t.Helper()
	if loc := decstbmRe.FindString(out); loc != "" {
		t.Fatalf("output contains DECSTBM sequence %q: %q", loc, out)
	}
	for _, seq := range altScreen {
		if strings.Contains(out, seq) {
			t.Fatalf("output contains alternate-screen sequence %q: %q", seq, out)
		}
	}
}

func TestRenderBanner(t *testing.T) {
	info := BannerInfo{
		Version:    "0.3.0",
		Provider:   "demo-provider",
		Model:      "demo-model",
		API:        "chat",
		Workspace:  "/workspace/sample",
		Mode:       "auto",
		Lang:       "en",
		Sandbox:    "workspace-write",
		MCPCount:   2,
		SkillCount: 5,
		Configured: false,
	}
	plain := RenderBanner(info, false)
	if strings.Contains(plain, "\x1b") {
		t.Fatalf("plain banner must not contain ANSI escapes: %q", plain)
	}
	for _, want := range []string{
		"Lyonex 0.3.0 · Go",
		"██",
		"demo-provider",
		"demo-model",
		"chat",
		"/workspace/sample",
		"auto",
		"workspace-write",
		"MCP: 2 · Skills: 5",
		"Type a message to start",
		"No model configured yet",
	} {
		if !strings.Contains(plain, want) {
			t.Errorf("plain banner missing %q:\n%s", want, plain)
		}
	}
	assertNoForbiddenSeqs(t, plain)

	colored := RenderBanner(info, true)
	if !strings.Contains(colored, "\x1b[") {
		t.Fatalf("colored banner should contain ANSI color codes")
	}
	for _, want := range []string{"Lyonex 0.3.0 · Go", "██", "▀", "/workspace/sample"} {
		if !strings.Contains(colored, want) {
			t.Errorf("colored banner missing %q:\n%s", want, colored)
		}
	}
	assertNoForbiddenSeqs(t, colored)

	configured := BannerInfo{Lang: "en", Configured: true}
	out := RenderBanner(configured, false)
	if !strings.Contains(out, "Lyonex 0.3.0 · Go") {
		t.Errorf("default version missing: %s", out)
	}
	if strings.Contains(out, "No model configured yet") {
		t.Errorf("configured banner should not show no-model hint: %s", out)
	}
}

func TestFuzzyMatchCommands(t *testing.T) {
	cmds := []SlashCommand{
		{Name: "connect", Aliases: []string{"conn"}, Description: "connect provider"},
		{Name: "permissions", Aliases: []string{"perm"}, Description: "permissions"},
		{Name: "language", Aliases: []string{"lang"}, Description: "language"},
		{Name: "tasks", Aliases: []string{"task"}, Description: "tasks"},
		{Name: "/help", Description: "help"},
	}
	cases := map[string]string{
		"/co":   "connect",
		"/conn": "connect",
		"/perm": "permissions",
		"/lg":   "language",
		"/lang": "language",
		"/tsk":  "tasks",
		"/help": "/help",
	}
	for query, wantFirst := range cases {
		got := FuzzyMatchCommands(query, cmds)
		if len(got) == 0 {
			t.Fatalf("query %q returned no matches", query)
		}
		if canonicalCommandName(got[0].Name) != canonicalCommandName(wantFirst) {
			t.Errorf("query %q first match = %q, want %q", query, got[0].Name, wantFirst)
		}
	}
	if got := FuzzyMatchCommands("/", cmds); len(got) != len(cmds) {
		t.Errorf("/ should return all %d commands, got %d", len(cmds), len(got))
	}
	if got := FuzzyMatchCommands("/zzzz", cmds); len(got) != 0 {
		t.Errorf("/zzzz should not match, got %v", got)
	}
}

func TestReadPromptSlashMenuAndEditing(t *testing.T) {
	cmds := []SlashCommand{
		{Name: "connect", Aliases: []string{"conn"}},
		{Name: "permissions", Aliases: []string{"perm"}},
		{Name: "language", Aliases: []string{"lang"}},
		{Name: "tasks", Aliases: []string{"task"}},
		{Name: "help"},
	}
	t.Run("partial prefix down enter", func(t *testing.T) {
		var out bytes.Buffer
		term := NewTestTerminal(bytes.NewBufferString("/per\x1b[B\r"), &out, 80, 24, false)
		line, canceled, eof, err := term.ReadPrompt("❯ ", cmds, nil, "en")
		if err != nil || canceled || eof {
			t.Fatalf("unexpected result: line=%q canceled=%v eof=%v err=%v", line, canceled, eof, err)
		}
		if line != "/permissions" {
			t.Fatalf("line = %q, want /permissions", line)
		}
		assertNoForbiddenSeqs(t, out.String())
	})

	t.Run("menu navigation down enter", func(t *testing.T) {
		var out bytes.Buffer
		term := NewTestTerminal(bytes.NewBufferString("/\x1b[B\r"), &out, 80, 24, false)
		line, _, _, err := term.ReadPrompt("❯ ", cmds, nil, "en")
		if err != nil {
			t.Fatal(err)
		}
		if line != "/permissions" {
			t.Fatalf("line = %q, want /permissions", line)
		}
	})

	t.Run("tab completion", func(t *testing.T) {
		var out bytes.Buffer
		term := NewTestTerminal(bytes.NewBufferString("/co\t\r"), &out, 80, 24, false)
		line, _, _, err := term.ReadPrompt("❯ ", cmds, nil, "en")
		if err != nil {
			t.Fatal(err)
		}
		if line != "/connect" {
			t.Fatalf("line = %q, want /connect", line)
		}
	})

	t.Run("utf8 backspace", func(t *testing.T) {
		var out bytes.Buffer
		term := NewTestTerminal(bytes.NewBufferString("你好\x7f世\r"), &out, 80, 24, false)
		line, canceled, eof, err := term.ReadPrompt("❯ ", cmds, nil, "zh-CN")
		if err != nil || canceled || eof {
			t.Fatalf("unexpected result: %v %v %v", canceled, eof, err)
		}
		if line != "你世" {
			t.Fatalf("line = %q, want 你世", line)
		}
	})

	t.Run("ctrl-c cancels", func(t *testing.T) {
		var out bytes.Buffer
		term := NewTestTerminal(bytes.NewBufferString("/\x03"), &out, 80, 24, false)
		_, canceled, eof, err := term.ReadPrompt("❯ ", cmds, nil, "en")
		if err != nil || eof || !canceled {
			t.Fatalf("want canceled, got canceled=%v eof=%v err=%v", canceled, eof, err)
		}
	})

	t.Run("history up down", func(t *testing.T) {
		var out bytes.Buffer
		term := NewTestTerminal(bytes.NewBufferString("\x1b[A\r"), &out, 80, 24, false)
		line, _, _, err := term.ReadPrompt("❯ ", cmds, []string{"first", "second"}, "en")
		if err != nil {
			t.Fatal(err)
		}
		if line != "second" {
			t.Fatalf("history line = %q, want second", line)
		}
		term2 := NewTestTerminal(bytes.NewBufferString("\x1b[A\x1b[B\r"), &out, 80, 24, false)
		line2, _, _, err := term2.ReadPrompt("❯ ", cmds, []string{"first", "second"}, "en")
		if err != nil {
			t.Fatal(err)
		}
		if line2 != "" {
			t.Fatalf("history down restore = %q, want empty", line2)
		}
	})

	t.Run("non-tty fallback", func(t *testing.T) {
		var out bytes.Buffer
		term := NewTerminal(bytes.NewBufferString("hello world\n"), &out, badFD, badFD)
		if term.TTY() {
			t.Fatal("expected non-TTY terminal")
		}
		line, canceled, eof, err := term.ReadPrompt("❯ ", cmds, nil, "en")
		if err != nil || canceled || eof {
			t.Fatalf("unexpected: canceled=%v eof=%v err=%v", canceled, eof, err)
		}
		if line != "hello world" {
			t.Fatalf("line = %q", line)
		}
	})

	t.Run("menu lines truncated to width", func(t *testing.T) {
		var out bytes.Buffer
		term := NewTestTerminal(bytes.NewReader(nil), &out, 16, 24, true)
		lines := term.renderPromptMenu(FuzzyMatchCommands("/", cmds), 0)
		if len(lines) == 0 {
			t.Fatal("expected menu lines")
		}
		for _, l := range lines {
			if w := DisplayWidth(l); w > 15 {
				t.Errorf("menu line width %d exceeds 15: %q", w, l)
			}
		}
	})

	t.Run("slash command with arguments preserves full line", func(t *testing.T) {
		var out bytes.Buffer
		term := NewTestTerminal(bytes.NewBufferString("/help topic\r"), &out, 80, 24, false)
		line, canceled, eof, err := term.ReadPrompt("❯ ", cmds, nil, "en")
		if err != nil || canceled || eof || line != "/help topic" {
			t.Fatalf("got line=%q canceled=%v eof=%v err=%v", line, canceled, eof, err)
		}
	})

	t.Run("line editing keys and CJK horizontal scroll", func(t *testing.T) {
		var out bytes.Buffer
		// Type "hello world", Ctrl+W deletes "world", type "你", Home, Delete removes 'h', End, "a", Enter -> "ello 你a"
		seq := "hello world\x17你\x1b[H\x1b[3~\x1b[Fa\r"
		term := NewTestTerminal(bytes.NewBufferString(seq), &out, 12, 24, false)
		line, canceled, eof, err := term.ReadPrompt("❯ ", cmds, nil, "en")
		if err != nil || canceled || eof || line != "ello 你a" {
			t.Fatalf("got line=%q canceled=%v eof=%v err=%v", line, canceled, eof, err)
		}
		// Ctrl+A, Ctrl+E, Ctrl+U
		out.Reset()
		term2 := NewTestTerminal(bytes.NewBufferString("abcd\x01\x1b[C\x15\x05!\r"), &out, 80, 24, false)
		line2, _, _, err := term2.ReadPrompt("❯ ", cmds, nil, "en")
		if err != nil || line2 != "bcd!" {
			t.Fatalf("line2 = %q, err=%v", line2, err)
		}
	})
}

func TestSelectApproval(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  int
	}{
		{"down enter allow session", "\x1b[B\r", 1},
		{"enter allow once", "\r", 0},
		{"y once", "y", 0},
		{"a session", "a", 1},
		{"n deny", "n", 2},
		{"esc deny", "\x1b", 2},
		{"ctrl-c deny", "\x03", 2},
		{"digit 2", "2", 1},
		{"digit 3", "3", 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			term := NewTestTerminal(bytes.NewBufferString(tc.input), &out, 80, 24, false)
			got, err := term.SelectApproval("shell", permissions.CapShell, "echo hello", "en")
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("choice = %d, want %d", got, tc.want)
			}
			text := out.String()
			if !strings.Contains(text, "shell") {
				t.Errorf("output missing tool name: %q", text)
			}
			if !strings.Contains(text, "capability: shell") {
				t.Errorf("output missing capability: %q", text)
			}
			assertNoForbiddenSeqs(t, text)
			lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
			if len(lines) < 2 {
				t.Errorf("expected popup plus summary lines, got %q", text)
			}
		})
	}

	t.Run("non-tty", func(t *testing.T) {
		var out bytes.Buffer
		term := NewTerminal(bytes.NewBufferString("a\n"), &out, badFD, badFD)
		got, err := term.SelectApproval("write_file", permissions.CapWrite, "file", "en")
		if err != nil || got != 1 {
			t.Fatalf("got %d err %v", got, err)
		}
	})

	t.Run("long detail wraps within column budget", func(t *testing.T) {
		var out bytes.Buffer
		term := NewTestTerminal(bytes.NewBufferString("y"), &out, 20, 24, false)
		longDetail := strings.Repeat("x", 100)
		got, err := term.SelectApproval("shell", permissions.CapShell, longDetail, "en")
		if err != nil || got != 0 {
			t.Fatalf("got %d err %v", got, err)
		}
		assertNoForbiddenSeqs(t, out.String())
		// Every logical line written inside the first render block must fit <= cols-1 (19).
		for _, seg := range strings.Split(out.String(), "\r\n") {
			clean := strings.TrimLeft(seg, "\r")
			// Stop before erase sequences if combined
			if idx := strings.Index(clean, "\x1b"); idx >= 0 {
				clean = clean[:idx]
			}
			if w := DisplayWidth(clean); w > 19 {
				t.Errorf("segment width %d exceeds 19: %q", w, clean)
			}
		}
	})
}

func TestAskQuestion(t *testing.T) {
	t.Run("single select", func(t *testing.T) {
		var out bytes.Buffer
		term := NewTestTerminal(bytes.NewBufferString("\x1b[B\r"), &out, 80, 24, false)
		resp, err := term.AskQuestion(tools.QuestionRequest{Question: "Pick", Options: []string{"Alpha", "Beta"}}, "en")
		if err != nil {
			t.Fatal(err)
		}
		if resp.Canceled || len(resp.Selected) != 1 || resp.Selected[0] != "Beta" {
			t.Fatalf("resp = %+v", resp)
		}
		assertNoForbiddenSeqs(t, out.String())
	})

	t.Run("multi select click toggles and enter submits checked", func(t *testing.T) {
		var out bytes.Buffer
		// Space toggles Alpha, Down to Beta, Space toggles Beta, Enter submits both.
		term := NewTestTerminal(bytes.NewBufferString(" \x1b[B \r"), &out, 80, 24, false)
		resp, err := term.AskQuestion(tools.QuestionRequest{Question: "Pick", Options: []string{"A", "B", "C"}, MultiSelect: true}, "en")
		if err != nil {
			t.Fatal(err)
		}
		if len(resp.Selected) != 2 || resp.Selected[0] != "A" || resp.Selected[1] != "B" {
			t.Fatalf("resp = %+v", resp)
		}
		if !strings.Contains(out.String(), "[x]") {
			t.Errorf("expected checked marker in output: %q", out.String())
		}
	})

	t.Run("multi select submit item", func(t *testing.T) {
		var out bytes.Buffer
		// Space toggles A, Down x2 to "Submit selection", Enter.
		term := NewTestTerminal(bytes.NewBufferString(" \x1b[B\x1b[B\r"), &out, 80, 24, false)
		resp, err := term.AskQuestion(tools.QuestionRequest{Question: "Pick", Options: []string{"A", "B"}, MultiSelect: true}, "en")
		if err != nil {
			t.Fatal(err)
		}
		if len(resp.Selected) != 1 || resp.Selected[0] != "A" {
			t.Fatalf("resp = %+v", resp)
		}
	})

	t.Run("single select enter picks current when none checked", func(t *testing.T) {
		var out bytes.Buffer
		term := NewTestTerminal(bytes.NewBufferString("\x1b[B\x1b[B\r"), &out, 80, 24, false)
		resp, err := term.AskQuestion(tools.QuestionRequest{Question: "Pick", Options: []string{"A", "B", "C"}, MultiSelect: true}, "en")
		if err != nil {
			t.Fatal(err)
		}
		if len(resp.Selected) != 1 || resp.Selected[0] != "C" {
			t.Fatalf("resp = %+v", resp)
		}
	})

	t.Run("custom input", func(t *testing.T) {
		var out bytes.Buffer
		// Options A, B then Custom input is index 2 for single-select.
		term := NewTestTerminal(bytes.NewBufferString("\x1b[B\x1b[B\rmy answer\r"), &out, 80, 24, false)
		resp, err := term.AskQuestion(tools.QuestionRequest{Question: "Pick", Options: []string{"A", "B"}}, "en")
		if err != nil {
			t.Fatal(err)
		}
		if resp.Canceled || resp.Custom != "my answer" || len(resp.Selected) != 0 {
			t.Fatalf("resp = %+v", resp)
		}
		if !strings.Contains(out.String(), "Enter custom response") {
			t.Errorf("expected custom prompt in output: %q", out.String())
		}
		assertNoForbiddenSeqs(t, out.String())
	})

	t.Run("cancel", func(t *testing.T) {
		var out bytes.Buffer
		term := NewTestTerminal(bytes.NewBufferString("\x1b"), &out, 80, 24, false)
		resp, err := term.AskQuestion(tools.QuestionRequest{Question: "Pick", Options: []string{"A"}}, "en")
		if err != nil {
			t.Fatal(err)
		}
		if !resp.Canceled {
			t.Fatalf("expected canceled, got %+v", resp)
		}
		assertNoForbiddenSeqs(t, out.String())
	})

	t.Run("windowing on short terminal", func(t *testing.T) {
		var in bytes.Buffer
		for i := 0; i < 6; i++ {
			in.WriteString("\x1b[B")
		}
		in.WriteString("\r")
		var out bytes.Buffer
		term := NewTestTerminal(&in, &out, 80, 6, false)
		opts := []string{"o0", "o1", "o2", "o3", "o4", "o5", "o6", "o7"}
		resp, err := term.AskQuestion(tools.QuestionRequest{Question: "Pick", Options: opts}, "en")
		if err != nil || resp.Canceled || len(resp.Selected) != 1 || resp.Selected[0] != "o6" {
			t.Fatalf("resp=%+v err=%v", resp, err)
		}
	})
}

func TestSelectOne(t *testing.T) {
	items := []SelectItem{
		{Label: "alpha", Value: "a"},
		{Label: "gamma", Description: "third", Value: "g", Selected: true},
		{Label: "beta", Value: "b"},
	}

	t.Run("initial selection and navigation", func(t *testing.T) {
		var out bytes.Buffer
		term := NewTestTerminal(bytes.NewBufferString("\x1b[B\r"), &out, 80, 24, false)
		idx, item, canceled, err := term.SelectOne("Pick", items, false)
		if err != nil || canceled {
			t.Fatalf("err=%v canceled=%v", err, canceled)
		}
		if idx != 2 || item.Label != "beta" {
			t.Fatalf("got idx=%d item=%+v", idx, item)
		}
		assertNoForbiddenSeqs(t, out.String())
	})

	t.Run("filtering", func(t *testing.T) {
		var out bytes.Buffer
		term := NewTestTerminal(bytes.NewBufferString("ga\r"), &out, 80, 24, false)
		idx, item, canceled, err := term.SelectOne("Pick", items, true)
		if err != nil || canceled {
			t.Fatalf("err=%v canceled=%v", err, canceled)
		}
		if idx != 1 || item.Label != "gamma" {
			t.Fatalf("got idx=%d item=%+v", idx, item)
		}
		assertNoForbiddenSeqs(t, out.String())
	})

	t.Run("filter then backspace", func(t *testing.T) {
		var out bytes.Buffer
		term := NewTestTerminal(bytes.NewBufferString("zz\x7f\x7fbe\r"), &out, 80, 24, false)
		idx, item, _, err := term.SelectOne("Pick", items, true)
		if err != nil {
			t.Fatal(err)
		}
		if idx != 2 || item.Label != "beta" {
			t.Fatalf("got idx=%d item=%+v", idx, item)
		}
	})

	t.Run("cancel", func(t *testing.T) {
		var out bytes.Buffer
		term := NewTestTerminal(bytes.NewBufferString("\x1b"), &out, 80, 24, false)
		idx, _, canceled, err := term.SelectOne("Pick", items, true)
		if err != nil {
			t.Fatal(err)
		}
		if !canceled || idx != -1 {
			t.Fatalf("idx=%d canceled=%v", idx, canceled)
		}
	})

	t.Run("windowed scrolling", func(t *testing.T) {
		many := make([]SelectItem, 15)
		for i := range many {
			many[i] = SelectItem{Label: string(rune('a' + i))}
		}
		var input bytes.Buffer
		for i := 0; i < 11; i++ {
			input.WriteString("\x1b[B")
		}
		input.WriteString("\r")
		var out bytes.Buffer
		term := NewTestTerminal(&input, &out, 80, 24, false)
		idx, item, canceled, err := term.SelectOne("Pick", many, false)
		if err != nil || canceled || idx != 11 || item.Label != "l" {
			t.Fatalf("idx=%d item=%+v canceled=%v err=%v", idx, item, canceled, err)
		}
	})

	t.Run("non-tty", func(t *testing.T) {
		var out bytes.Buffer
		term := NewTerminal(bytes.NewBufferString("2\n"), &out, badFD, badFD)
		idx, item, canceled, err := term.SelectOne("Pick", items, false)
		if err != nil || canceled || idx != 1 || item.Label != "gamma" {
			t.Fatalf("idx=%d item=%+v canceled=%v err=%v", idx, item, canceled, err)
		}
	})

	t.Run("empty items", func(t *testing.T) {
		var out bytes.Buffer
		term := NewTestTerminal(bytes.NewReader(nil), &out, 80, 24, false)
		idx, _, canceled, err := term.SelectOne("Pick", nil, true)
		if err != nil || !canceled || idx != -1 {
			t.Fatalf("idx=%d canceled=%v err=%v", idx, canceled, err)
		}
	})
}

func TestReadLine(t *testing.T) {
	t.Run("plain", func(t *testing.T) {
		var out bytes.Buffer
		term := NewTestTerminal(bytes.NewBufferString("hello\r"), &out, 80, 24, false)
		val, canceled, err := term.ReadLine("Name: ", "", false)
		if err != nil || canceled || val != "hello" {
			t.Fatalf("val=%q canceled=%v err=%v", val, canceled, err)
		}
		if !strings.Contains(out.String(), "Name: ") || !strings.Contains(out.String(), "hello") {
			t.Errorf("output missing prompt/value: %q", out.String())
		}
		assertNoForbiddenSeqs(t, out.String())
	})

	t.Run("secret masking", func(t *testing.T) {
		var out bytes.Buffer
		term := NewTestTerminal(bytes.NewBufferString("topsecret\r"), &out, 80, 24, false)
		val, canceled, err := term.ReadLine("Key: ", "", true)
		if err != nil || canceled || val != "topsecret" {
			t.Fatalf("val=%q canceled=%v err=%v", val, canceled, err)
		}
		if strings.Contains(out.String(), "topsecret") {
			t.Fatalf("secret leaked into output: %q", out.String())
		}
		if !strings.Contains(out.String(), "*") {
			t.Errorf("expected masked echo in output: %q", out.String())
		}
	})

	t.Run("default value", func(t *testing.T) {
		var out bytes.Buffer
		term := NewTestTerminal(bytes.NewBufferString("\r"), &out, 80, 24, false)
		val, canceled, err := term.ReadLine("Name: ", "fallback", false)
		if err != nil || canceled || val != "fallback" {
			t.Fatalf("val=%q canceled=%v err=%v", val, canceled, err)
		}
	})

	t.Run("cancel", func(t *testing.T) {
		var out bytes.Buffer
		term := NewTestTerminal(bytes.NewBufferString("abc\x03"), &out, 80, 24, false)
		val, canceled, err := term.ReadLine("Name: ", "", false)
		if err != nil || !canceled || val != "" {
			t.Fatalf("val=%q canceled=%v err=%v", val, canceled, err)
		}
	})

	t.Run("non-tty", func(t *testing.T) {
		var out bytes.Buffer
		term := NewTerminal(bytes.NewBufferString("\n"), &out, badFD, badFD)
		val, canceled, err := term.ReadLine("Name: ", "fallback", false)
		if err != nil || canceled || val != "fallback" {
			t.Fatalf("val=%q canceled=%v err=%v", val, canceled, err)
		}
	})
}

func TestStreamPrinter(t *testing.T) {
	t.Run("thinking folded", func(t *testing.T) {
		var out bytes.Buffer
		term := NewTestTerminal(bytes.NewReader(nil), &out, 80, 24, false)
		sp := NewStreamPrinter(term, "en", false)
		sp.OnThinkingDelta("abcdef")
		sp.OnThinkingDone(6, 1500*time.Millisecond)
		text := out.String()
		if !strings.Contains(text, "▸") || !strings.Contains(text, "Thought (6 chars, 1.5s)") {
			t.Fatalf("missing folded summary: %q", text)
		}
		if strings.Contains(text, "abcdef") {
			t.Fatalf("folded thinking should not print raw text: %q", text)
		}
		assertNoForbiddenSeqs(t, text)
	})

	t.Run("interactive spinner updates single line and auto fills counts", func(t *testing.T) {
		var out bytes.Buffer
		term := NewTestTerminal(bytes.NewReader(nil), &out, 80, 24, false)
		sp := NewStreamPrinter(term, "en", false)
		sp.OnThinkingDelta("abc")
		time.Sleep(90 * time.Millisecond)
		sp.OnThinkingDelta("defg")
		beforeDone := out.String()
		if strings.Contains(beforeDone, "\n") {
			t.Fatalf("spinner updates must not emit newlines: %q", beforeDone)
		}
		if strings.Count(beforeDone, "\r\x1b[K") < 2 {
			t.Fatalf("expected two single-line spinner updates, got: %q", beforeDone)
		}
		sp.OnThinkingDone(0, 0)
		afterDone := out.String()
		if !strings.Contains(afterDone, "7 chars") {
			t.Fatalf("expected auto char count 7, got: %q", afterDone)
		}
		assertNoForbiddenSeqs(t, afterDone)
	})

	t.Run("show thinking prints full text", func(t *testing.T) {
		var out bytes.Buffer
		term := NewTestTerminal(bytes.NewReader(nil), &out, 80, 24, false)
		sp := NewStreamPrinter(term, "en", true)
		sp.OnThinkingDelta("step one ")
		sp.OnThinkingDelta("step two")
		sp.OnThinkingDone(16, time.Second)
		text := out.String()
		if !strings.Contains(text, "step one step two") {
			t.Fatalf("expected full thinking: %q", text)
		}
	})

	t.Run("text streaming folds active thinking", func(t *testing.T) {
		var out bytes.Buffer
		term := NewTestTerminal(bytes.NewReader(nil), &out, 80, 24, false)
		sp := NewStreamPrinter(term, "en", false)
		sp.OnThinkingDelta("hidden thought")
		sp.OnTextDelta("Hello ")
		sp.OnTextDelta("world")
		text := out.String()
		if strings.Contains(text, "hidden thought") {
			t.Fatalf("thinking leaked: %q", text)
		}
		if !strings.Contains(text, "▸") || !strings.Contains(text, "Hello world") {
			t.Fatalf("unexpected text output: %q", text)
		}
		assertNoForbiddenSeqs(t, text)
	})

	t.Run("tool start and end", func(t *testing.T) {
		var out bytes.Buffer
		term := NewTestTerminal(bytes.NewReader(nil), &out, 80, 24, false)
		sp := NewStreamPrinter(term, "en", false)
		sp.OnToolStart("read_file", `{"path":"a.go"}`)
		sp.OnToolEnd("read_file", "file contents here", nil)
		sp.OnToolEnd("shell", "", errors.New("boom"))
		text := out.String()
		for _, want := range []string{"read_file", "file contents here", "shell", "boom"} {
			if !strings.Contains(text, want) {
				t.Errorf("tool output missing %q: %q", want, text)
			}
		}
		assertNoForbiddenSeqs(t, text)
	})

	t.Run("usage", func(t *testing.T) {
		var out bytes.Buffer
		term := NewTestTerminal(bytes.NewReader(nil), &out, 80, 24, false)
		sp := NewStreamPrinter(term, "en", false)
		u := model.Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15}
		sp.OnUsage(u)
		if got := sp.Usage(); got != u {
			t.Fatalf("Usage() = %+v, want %+v", got, u)
		}
		formatted := sp.FormatUsage()
		for _, want := range []string{"10", "5", "15", "Tokens"} {
			if !strings.Contains(formatted, want) {
				t.Errorf("FormatUsage missing %q: %q", want, formatted)
			}
		}
		if !strings.Contains(out.String(), "15") {
			t.Errorf("usage output missing total: %q", out.String())
		}
		assertNoForbiddenSeqs(t, out.String())

		sp2 := NewStreamPrinter(NewTestTerminal(bytes.NewReader(nil), io.Discard, 80, 24, false), "en", false)
		sp2.OnUsage(model.Usage{PromptTokens: 2, CompletionTokens: 3})
		if f := sp2.FormatUsage(); !strings.Contains(f, "5 total") {
			t.Errorf("FormatUsage should compute total: %q", f)
		}
	})
}

func TestDisplayWidthAndRuneWidth(t *testing.T) {
	cases := []struct {
		s    string
		want int
	}{
		{"abc", 3},
		{"你好", 4},
		{"こんにちは", 10},
		{"カナ", 4},
		{"한글", 4},
		{"ＡＢ", 4},
		{"┌─┐", 3},
		{"⣿⣿", 2},
		{"e\u0301", 1},
		{"a你b", 4},
		{"\x1b[31mred\x1b[0m", 3},
		{"\x1b[1;36m错误\x1b[0m", 4},
	}
	for _, tc := range cases {
		if got := DisplayWidth(tc.s); got != tc.want {
			t.Errorf("DisplayWidth(%q) = %d, want %d", tc.s, got, tc.want)
		}
	}
	if RuneWidth('你') != 2 || RuneWidth('a') != 1 || RuneWidth('\n') != 0 || RuneWidth('\u0301') != 0 {
		t.Errorf("RuneWidth unexpected values")
	}
	if got := RuneWidth('\u200d'); got != 0 {
		t.Errorf("RuneWidth(ZWJ) = %d, want 0", got)
	}
}

func TestKeyDecoding(t *testing.T) {
	input := "\x1b[A\x1b[B\x1b[C\x1b[D\x1bOA\x1bOB\x1bOC\x1bOD" +
		"\x1b[H\x1bOH\x1b[1~\x1b[7~\x1b[F\x1bOF\x1b[4~\x1b[8~" +
		"\x1b[5~\x1b[6~\x1b[3~\r\n\t\x7f\x08\x03\x04\x01\x05\x15\x17 " +
		"你a\x1b[99Zx"
	want := []KeyKind{
		KeyUp, KeyDown, KeyRight, KeyLeft, KeyUp, KeyDown, KeyRight, KeyLeft,
		KeyHome, KeyHome, KeyHome, KeyHome, KeyEnd, KeyEnd, KeyEnd, KeyEnd,
		KeyPageUp, KeyPageDown, KeyDelete, KeyEnter, KeyEnter, KeyTab,
		KeyBackspace, KeyBackspace, KeyCtrlC, KeyCtrlD, KeyCtrlA, KeyCtrlE,
		KeyCtrlU, KeyCtrlW, KeySpace, KeyRune, KeyRune, KeyUnknown, KeyRune,
	}
	var out bytes.Buffer
	term := NewTestTerminal(bytes.NewBufferString(input), &out, 80, 24, false)
	for i, wk := range want {
		ke, err := term.ReadKey()
		if err != nil {
			t.Fatalf("key %d: %v", i, err)
		}
		if ke.Kind != wk {
			t.Fatalf("key %d kind = %v, want %v (rune %q)", i, ke.Kind, wk, ke.Rune)
		}
		if wk == KeyRune && i == 31 && ke.Rune != '你' {
			t.Fatalf("expected CJK rune 你, got %q", ke.Rune)
		}
		if wk == KeyRune && i == 32 && ke.Rune != 'a' {
			t.Fatalf("expected rune a, got %q", ke.Rune)
		}
		if wk == KeyRune && i == 34 && ke.Rune != 'x' {
			t.Fatalf("expected stray byte consumed and x returned, got %q", ke.Rune)
		}
	}
	if _, err := term.ReadKey(); !errors.Is(err, io.EOF) {
		t.Fatalf("expected EOF, got %v", err)
	}
}

func TestEscTimeoutAndTerminalHelpers(t *testing.T) {
	pr, pw := io.Pipe()
	var out bytes.Buffer
	term := NewTestTerminal(pr, &out, 80, 24, false)
	go func() {
		_, _ = pw.Write([]byte{0x1b})
	}()
	start := time.Now()
	ke, err := term.ReadKey()
	elapsed := time.Since(start)
	_ = pw.Close()
	if err != nil {
		t.Fatal(err)
	}
	if ke.Kind != KeyEsc {
		t.Fatalf("kind = %v, want KeyEsc", ke.Kind)
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("standalone Esc took too long: %v", elapsed)
	}

	// ESC followed by a regular key reports Esc and keeps the key.
	term2 := NewTestTerminal(bytes.NewBufferString("\x1bA"), io.Discard, 80, 24, false)
	if ke, err := term2.ReadKey(); err != nil || ke.Kind != KeyEsc {
		t.Fatalf("first = %+v err %v", ke, err)
	}
	if ke, err := term2.ReadKey(); err != nil || ke.Kind != KeyRune || ke.Rune != 'A' {
		t.Fatalf("second = %+v err %v", ke, err)
	}

	if IsTTY(badFD) {
		t.Fatal("invalid fd must not be a TTY")
	}
	if _, ok := MakeRaw(badFD); ok == nil {
		t.Fatal("MakeRaw on invalid fd should fail")
	}
	cols, rows := TermSize(badFD)
	if cols != 80 || rows != 24 {
		t.Fatalf("TermSize fallback = %dx%d", cols, rows)
	}
	t.Setenv("NO_COLOR", "1")
	if ColorEnabled(badFD) {
		t.Fatal("NO_COLOR should disable color")
	}
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "dumb")
	if ColorEnabled(badFD) {
		t.Fatal("TERM=dumb should disable color")
	}
}

func TestRenderStateInlineErase(t *testing.T) {
	var out bytes.Buffer
	term := NewTestTerminal(bytes.NewReader(nil), &out, 80, 24, false)
	rs := NewRenderState(term)
	if err := rs.Render("line one\nline two"); err != nil {
		t.Fatal(err)
	}
	if rs.Lines() != 2 {
		t.Fatalf("lines = %d, want 2", rs.Lines())
	}
	if err := rs.Render("replacement"); err != nil {
		t.Fatal(err)
	}
	if rs.Lines() != 1 {
		t.Fatalf("lines = %d, want 1", rs.Lines())
	}
	if err := rs.Clear(); err != nil {
		t.Fatal(err)
	}
	if rs.Lines() != 0 {
		t.Fatalf("lines = %d, want 0", rs.Lines())
	}
	text := out.String()
	if !strings.Contains(text, "\x1b[1A") || !strings.Contains(text, "\x1b[2K") {
		t.Errorf("expected inline erase sequences: %q", text)
	}
	assertNoForbiddenSeqs(t, text)
}

func TestFDKeyDecoderAndUTF8Recovery(t *testing.T) {
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	defer pw.Close()

	dec := newFDKeyDecoder(pr, pr.Fd())
	if _, err := pw.Write([]byte{0x1b}); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	ke, err := dec.readKey()
	elapsed := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	if ke.Kind != KeyEsc {
		t.Fatalf("got %v, want KeyEsc", ke.Kind)
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("FD Esc timeout took too long: %v", elapsed)
	}

	if _, err := pw.Write([]byte("\x1b[3;5~\xe4a")); err != nil {
		t.Fatal(err)
	}
	keDel, err := dec.readKey()
	if err != nil || keDel.Kind != KeyDelete {
		t.Fatalf("modified delete = %+v err %v", keDel, err)
	}
	keBad, err := dec.readKey()
	if err != nil || keBad.Kind != KeyRune || keBad.Rune != utf8.RuneError {
		t.Fatalf("bad utf8 = %+v err %v", keBad, err)
	}
	keA, err := dec.readKey()
	if err != nil || keA.Kind != KeyRune || keA.Rune != 'a' {
		t.Fatalf("recovered rune = %+v err %v", keA, err)
	}
}
