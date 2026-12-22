// Package tui builds terminal frames and translates drawer keys without doing I/O.
package tui

import (
	"cmp"
	"fmt"
	"os"
	"strings"

	"github.com/king-ly01/lyon-harness/internal/store"
	"github.com/king-ly01/lyon-harness/internal/ui"
	"github.com/rivo/uniseg"
)

const sidebarWidth = 26

// Frame carries zero-based coordinates for ui.RenderState.RenderWithCursor.
// Plain writers can join Lines without emitting cursor controls.
type Frame struct {
	Lines                []string
	CursorRow, CursorCol int
}

func clean(s string) string { return strings.Join(strings.Fields(ui.NormalizePastedText(s)), " ") }
func clip(s string, width int) string {
	if ui.DisplayWidth(s) <= width {
		return s
	}
	s = ui.StripANSI(s)
	g := uniseg.NewGraphemes(s)
	for g.Next() {
		width -= ui.DisplayWidth(g.Str())
		if width < 0 {
			i, _ := g.Positions()
			return s[:i]
		}
	}
	return s
}

func pad(s string, width int) string {
	if width <= 0 {
		return ""
	}
	s = clip(s, width)
	return s + strings.Repeat(" ", width-ui.DisplayWidth(s))
}

func sidebar(v store.UIState) []string {
	lines := make([]string, v.Rows)
	row := 0
	for _, primary := range []bool{true, false} {
		for _, b := range v.Bots {
			if b.IsPrimary != primary || !primary && b.Hidden || row >= v.Rows-1 {
				continue
			}
			mark := "  "
			if primary {
				mark = "★ "
			}
			dot := map[string]string{"RUNNING": "●", "WAITING": "◐", "REMOVING": "×"}[b.Status]
			suffix := fmt.Sprintf(" %s Swarm %d", cmp.Or(dot, "○"), b.ActiveSwarmCount)
			lines[row] = pad(mark+"@"+clean(b.Slug), sidebarWidth-ui.DisplayWidth(suffix)) + suffix
			row++
		}
	}
	lines[v.Rows-1] = fmt.Sprintf("Ctrl+Y  Needs You %d", len(v.OpenInbox))
	return lines
}

func transcript(v store.UIState, width int, color bool) []string {
	var lines []string
	add := func(text string) {
		if text == "" {
			return
		}
		rendered := ui.RenderMarkdown(text, width, color)
		for _, line := range strings.Split(strings.TrimSuffix(rendered, "\n"), "\n") {
			if ui.DisplayWidth(line) <= width {
				lines = append(lines, line)
				continue
			}
			// Wrap long prose on grapheme boundaries; never split a style escape.
			g := uniseg.NewGraphemes(ui.StripANSI(line))
			var buf strings.Builder
			used := 0
			for g.Next() {
				w := ui.DisplayWidth(g.Str())
				if used+w > width {
					lines = append(lines, buf.String())
					buf.Reset()
					used = 0
				}
				if w <= width {
					buf.WriteString(g.Str())
					used += w
				}
			}
			lines = append(lines, buf.String())
		}
	}
	for _, m := range v.Messages {
		if m.Role == "user" {
			lines = append(lines, "▎ You")
		}
		add(m.Text)
	}
	add(v.StreamingDraft)
	for _, b := range v.Bots {
		if b.ProgressSummary != "" && (!b.Hidden || b.IsPrimary) {
			lines = append(lines, "┌─ @"+clean(b.Slug)+" · "+clean(b.Status), "└─ "+clean(b.ProgressSummary))
		}
	}
	if v.ActivityLabel != "" {
		lines = append(lines, "↳ "+clean(v.ActivityLabel))
	}
	return lines
}

func Render(v store.UIState, color bool) Frame {
	_, off := os.LookupEnv("NO_COLOR")
	color = color && !off && os.Getenv("TERM") != "dumb"
	if v.Cols <= 0 || v.Rows <= 0 {
		return Frame{}
	}
	var active store.BotSummary
	for _, b := range v.Bots {
		if b.ID == v.ActiveBotID {
			active = b
			break
		}
	}
	width := v.Cols
	var left []string
	if width >= 96 && !v.SidebarCollapsed {
		left = sidebar(v)
		width -= sidebarWidth + 1
	}
	lines := make([]string, v.Rows)
	name := "@" + clean(cmp.Or(active.Slug, "assistant"))
	lines[0] = name + " · " + clean(cmp.Or(active.Status, "IDLE"))
	if u := v.Usage; u != (store.UsageSnapshot{}) {
		lines[0] += fmt.Sprintf(" · %d in · %d cached · %d out · %d reasoning · %d total", u.PromptTokens, u.CachedTokens, u.CompletionTokens, u.ReasoningTokens, u.TotalTokens)
	}
	if v.Rows > 3 {
		body := transcript(v, width, color)
		copy(lines[1:], body[max(0, len(body)-(v.Rows-3)):])
	}
	if v.Rows >= 2 {
		status := fmt.Sprintf("%s · LOCAL %s · Needs You %d · Swarm %d", name, strings.ToLower(clean(cmp.Or(v.LocalWorkspace.Status, "OFFLINE"))), len(v.OpenInbox), active.ActiveSwarmCount)
		if v.CloudWorkspace.Status != "" {
			status += " · CLOUD " + strings.ToLower(clean(v.CloudWorkspace.Status))
		}
		lines[v.Rows-2] = ui.RenderDockStatus(status, "", width, color)
	}
	lines[v.Rows-1] = "› "
	f := Frame{Lines: lines, CursorRow: v.Rows - 1, CursorCol: 2}
	if v.DrawerOpen {
		f.drawer(v)
	}
	for i, line := range lines {
		lines[i] = clip(line, width)
		if left != nil {
			lines[i] = pad(left[i], sidebarWidth) + "│" + lines[i]
		}
	}
	f.CursorCol = min(v.Cols-1, v.Cols-width+f.CursorCol)
	return f
}

func (f *Frame) drawer(v store.UIState) {
	clear(f.Lines)
	f.Lines[0] = fmt.Sprintf("Needs You %d · Ctrl+Y close", len(v.OpenInbox))
	f.CursorRow, f.CursorCol = 0, 0
	if v.Rows < 2 {
		return
	}
	f.Lines[v.Rows-1] = "a Allow/confirm · d Deny · Enter Open"
	if v.Rows < 3 {
		return
	}
	if len(v.OpenInbox) == 0 {
		f.Lines[1] = "No open items"
		return
	}
	start := max(0, v.DrawerIndex-(v.Rows-3))
	for i := start; i < min(len(v.OpenInbox), start+v.Rows-2); i++ {
		it := v.OpenInbox[i]
		row := 1 + i - start
		prefix := "  "
		if i == v.DrawerIndex {
			prefix = "› "
			f.CursorRow = row
		}
		f.Lines[row] = prefix + clean(it.Kind) + " · " + clean(it.Title)
	}
}

// InboxIntent is for the controller. Only feed acknowledgements remove items.
type InboxIntent struct{ ItemID, Action string }

func HandleKey(v store.UIState, key ui.KeyEvent) (store.Action, *InboxIntent) {
	if key.Kind == ui.KeyTab || v.DrawerOpen && key.Kind == ui.KeyEsc {
		return store.ToggleDrawer{}, nil
	}
	if !v.DrawerOpen || v.DrawerIndex < 0 || v.DrawerIndex >= len(v.OpenInbox) {
		return nil, nil
	}
	var action string
	switch key.Kind {
	case ui.KeyUp:
		return store.MoveDrawer{By: -1}, nil
	case ui.KeyDown:
		return store.MoveDrawer{By: 1}, nil
	case ui.KeyEnter:
		action = "open"
	case ui.KeyRune:
		switch key.Rune {
		case 'a':
			action = "allow"
		case 'd':
			action = "deny"
		}
	}
	if action == "" {
		return nil, nil
	}
	return nil, &InboxIntent{v.OpenInbox[v.DrawerIndex].ItemID, action}
}
