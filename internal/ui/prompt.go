package ui

import (
	"errors"
	"io"
	"sort"
	"strings"
)

type SlashCommand struct {
	Name        string
	Aliases     []string
	Description string
}

func canonicalCommandName(name string) string {
	return "/" + strings.TrimPrefix(strings.TrimSpace(name), "/")
}

// FuzzyMatchCommands returns commands matching query ordered by relevance.
func FuzzyMatchCommands(query string, cmds []SlashCommand) []SlashCommand {
	q := strings.TrimSpace(query)
	q = strings.TrimPrefix(q, "/")
	q = strings.ToLower(q)
	if strings.ContainsAny(q, " \t\r\n") {
		return nil
	}
	if q == "" {
		out := make([]SlashCommand, len(cmds))
		copy(out, cmds)
		return out
	}
	type scored struct {
		cmd   SlashCommand
		score int
		order int
	}
	var matches []scored
	for i, cmd := range cmds {
		best := scoreCandidate(strings.TrimPrefix(cmd.Name, "/"), q)
		for _, alias := range cmd.Aliases {
			if s := scoreCandidate(strings.TrimPrefix(alias, "/"), q); s > best {
				best = s
			}
		}
		if best > 0 {
			matches = append(matches, scored{cmd: cmd, score: best, order: i})
		}
	}
	sort.SliceStable(matches, func(i, j int) bool {
		if matches[i].score != matches[j].score {
			return matches[i].score > matches[j].score
		}
		return matches[i].order < matches[j].order
	})
	out := make([]SlashCommand, len(matches))
	for i, m := range matches {
		out[i] = m.cmd
	}
	return out
}

func scoreCandidate(cand, q string) int {
	cr := []rune(strings.ToLower(cand))
	qr := []rune(strings.ToLower(q))
	if len(qr) == 0 {
		return 1
	}
	if len(cr) == 0 {
		return 0
	}
	if string(cr) == string(qr) {
		return 1200
	}
	if strings.HasPrefix(string(cr), string(qr)) {
		return 1000 - (len(cr) - len(qr))
	}
	qi := 0
	prev := -2
	first := -1
	last := -1
	score := 0
	for i, r := range cr {
		if qi < len(qr) && r == qr[qi] {
			if first < 0 {
				first = i
			}
			if prev == i-1 {
				score += 25
			} else {
				score += 5
			}
			if i == 0 || cr[i-1] == '-' || cr[i-1] == '_' {
				score += 10
			}
			prev = i
			last = i
			qi++
		}
	}
	if qi < len(qr) {
		return 0
	}
	score += 200 + len(qr)*10 - (last - first) - (len(cr) - len(qr))
	if score < 1 {
		score = 1
	}
	return score
}

func cloneRunes(r []rune) []rune {
	out := make([]rune, len(r))
	copy(out, r)
	return out
}

func applyLineEdit(buf []rune, cursor int, ke KeyEvent) (newBuf []rune, newCursor int, handled bool, edited bool) {
	switch ke.Kind {
	case KeyLeft:
		if cursor > 0 {
			cursor--
		}
		return buf, cursor, true, false
	case KeyRight:
		if cursor < len(buf) {
			cursor++
		}
		return buf, cursor, true, false
	case KeyHome, KeyCtrlA:
		return buf, 0, true, false
	case KeyEnd, KeyCtrlE:
		return buf, len(buf), true, false
	case KeyBackspace:
		if cursor > 0 {
			buf = append(buf[:cursor-1], buf[cursor:]...)
			cursor--
			return buf, cursor, true, true
		}
		return buf, cursor, true, false
	case KeyDelete:
		if cursor < len(buf) {
			buf = append(buf[:cursor], buf[cursor+1:]...)
			return buf, cursor, true, true
		}
		return buf, cursor, true, false
	case KeyCtrlU:
		if cursor > 0 {
			buf = append([]rune{}, buf[cursor:]...)
			return buf, 0, true, true
		}
		return buf, cursor, true, false
	case KeyCtrlW:
		if cursor > 0 {
			start := cursor
			for start > 0 && (buf[start-1] == ' ' || buf[start-1] == '\t') {
				start--
			}
			for start > 0 && buf[start-1] != ' ' && buf[start-1] != '\t' {
				start--
			}
			buf = append(buf[:start], buf[cursor:]...)
			return buf, start, true, true
		}
		return buf, cursor, true, false
	case KeyRune, KeySpace:
		r := ke.Rune
		if ke.Kind == KeySpace {
			r = ' '
		}
		if r != 0 {
			next := make([]rune, 0, len(buf)+1)
			next = append(next, buf[:cursor]...)
			next = append(next, r)
			next = append(next, buf[cursor:]...)
			return next, cursor + 1, true, true
		}
		return buf, cursor, true, false
	}
	return buf, cursor, false, false
}

// buildInputLine lays out a prompt label plus an editable buffer, scrolling the
// buffer horizontally when needed. It returns the rendered line and the display
// column for the cursor. All widths are display-width aware.
func (t *Terminal) buildInputLine(label string, buf []rune, cursor int, secret bool) (string, int) {
	cols, _ := t.Size()
	maxLine := cols - 1
	if maxLine < 1 {
		maxLine = 1
	}
	labelW := DisplayWidth(label)
	if labelW > maxLine {
		label = truncateWidth(label, maxLine)
		labelW = DisplayWidth(label)
	}
	if maxLine > 4 && labelW > maxLine-4 {
		label = truncateWidth(label, maxLine-4)
		labelW = DisplayWidth(label)
	}
	avail := maxLine - labelW
	if avail < 0 {
		avail = 0
	}

	var disp []rune
	if secret {
		disp = make([]rune, len(buf))
		for i := range disp {
			disp[i] = '*'
		}
	} else {
		disp = buf
	}
	if cursor < 0 {
		cursor = 0
	}
	if cursor > len(disp) {
		cursor = len(disp)
	}
	pref := make([]int, len(disp)+1)
	for i, r := range disp {
		pref[i+1] = pref[i] + RuneWidth(r)
	}
	totalW := pref[len(disp)]
	cursorW := pref[cursor]
	start := 0
	if totalW > avail && cursorW >= avail {
		target := cursorW - avail + 1
		for start < len(disp) && pref[start] < target {
			start++
		}
	}
	end := start
	for end < len(disp) && pref[end+1]-pref[start] <= avail {
		end++
	}
	visible := string(disp[start:end])
	cursorCol := labelW + (cursorW - pref[start])
	if cursorCol < 0 {
		cursorCol = 0
	}
	if cursorCol > maxLine {
		cursorCol = maxLine
	}
	shownLabel := label
	if t.Color() {
		shownLabel = "\x1b[1;36m" + label + "\x1b[0m"
	}
	return shownLabel + visible, cursorCol
}

func (t *Terminal) renderPromptMenu(matches []SlashCommand, sel int) []string {
	if len(matches) == 0 {
		return nil
	}
	cols, _ := t.Size()
	maxCols := cols - 1
	if maxCols < 1 {
		maxCols = 1
	}
	const maxItems = 8
	start := 0
	if sel >= maxItems {
		start = sel - maxItems + 1
	}
	end := start + maxItems
	if end > len(matches) {
		end = len(matches)
	}
	lines := make([]string, 0, end-start)
	for i := start; i < end; i++ {
		cmd := matches[i]
		marker := "  "
		if i == sel {
			marker = "› "
		}
		text := canonicalCommandName(cmd.Name)
		if cmd.Description != "" {
			text += "  " + cmd.Description
		}
		plain := truncateWidth(marker+text, maxCols)
		if i == sel && t.Color() {
			plain = "\x1b[7m" + plain + "\x1b[0m"
		}
		lines = append(lines, plain)
	}
	return lines
}

// ReadPrompt reads one line of input with interactive editing and an inline
// fuzzy slash-command menu.
func (t *Terminal) ReadPrompt(promptLabel string, cmds []SlashCommand, history []string, lang string) (line string, canceled bool, eof bool, err error) {
	_ = lang
	if !t.isInteractive() {
		l, _, rerr := t.readPlainLine()
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				return "", false, true, nil
			}
			return "", false, false, rerr
		}
		if l == "\x03" {
			return "", true, false, nil
		}
		return l, false, false, nil
	}

	restore := t.beginInteractive()
	defer restore()

	rs := NewRenderState(t)
	defer rs.Clear()

	buf := []rune{}
	cursor := 0
	histIdx := len(history)
	histSaved := []rune{}
	menuSel := 0

	for {
		lineText, cursorCol := t.buildInputLine(promptLabel, buf, cursor, false)
		menuOpen := strings.HasPrefix(string(buf), "/")
		var matches []SlashCommand
		if menuOpen {
			matches = FuzzyMatchCommands(string(buf), cmds)
			if len(matches) == 0 {
				menuSel = 0
			} else if menuSel >= len(matches) {
				menuSel = 0
			}
		} else {
			menuSel = 0
		}
		lines := []string{lineText}
		lines = append(lines, t.renderPromptMenu(matches, menuSel)...)
		if rerr := rs.RenderWithCursor(lines, 0, cursorCol); rerr != nil {
			return "", false, false, rerr
		}

		ke, kerr := t.ReadKey()
		if kerr != nil {
			_ = rs.Clear()
			if errors.Is(kerr, io.EOF) {
				return "", false, true, nil
			}
			return "", false, false, kerr
		}

		edited := false
		navigatedMenu := false
		switch ke.Kind {
		case KeyCtrlC, KeyEsc:
			_ = rs.Clear()
			return "", true, false, nil
		case KeyCtrlD:
			if len(buf) == 0 {
				_ = rs.Clear()
				return "", false, true, nil
			}
			if cursor < len(buf) {
				buf = append(buf[:cursor], buf[cursor+1:]...)
				edited = true
			}
		case KeyEnter:
			submit := string(buf)
			if menuOpen && len(matches) > 0 && menuSel >= 0 && menuSel < len(matches) {
				submit = canonicalCommandName(matches[menuSel].Name)
			}
			_ = rs.Clear()
			outLabel := promptLabel
			if t.Color() {
				outLabel = "\x1b[1;36m" + outLabel + "\x1b[0m"
			}
			if werr := t.writeString(outLabel + submit + "\n"); werr != nil {
				return submit, false, false, werr
			}
			return submit, false, false, nil
		case KeyTab:
			if menuOpen && len(matches) > 0 && menuSel >= 0 && menuSel < len(matches) {
				buf = []rune(canonicalCommandName(matches[menuSel].Name))
				cursor = len(buf)
				menuSel = 0
				edited = true
			}
		case KeyUp:
			if menuOpen && len(matches) > 0 {
				menuSel--
				if menuSel < 0 {
					menuSel = len(matches) - 1
				}
				navigatedMenu = true
			} else if !menuOpen {
				if histIdx > 0 {
					if histIdx == len(history) {
						histSaved = cloneRunes(buf)
					}
					histIdx--
					buf = []rune(history[histIdx])
					cursor = len(buf)
					menuSel = 0
				}
			}
		case KeyDown:
			if menuOpen && len(matches) > 0 {
				menuSel++
				if menuSel >= len(matches) {
					menuSel = 0
				}
				navigatedMenu = true
			} else if !menuOpen {
				if histIdx < len(history)-1 {
					histIdx++
					buf = []rune(history[histIdx])
					cursor = len(buf)
					menuSel = 0
				} else if histIdx == len(history)-1 {
					histIdx = len(history)
					buf = cloneRunes(histSaved)
					cursor = len(buf)
					menuSel = 0
				}
			}
		default:
			var handled, didEdit bool
			buf, cursor, handled, didEdit = applyLineEdit(buf, cursor, ke)
			if handled && didEdit {
				edited = true
			}
		}
		if edited {
			menuSel = 0
			histIdx = len(history)
			histSaved = cloneRunes(buf)
		}
		_ = navigatedMenu
	}
}
