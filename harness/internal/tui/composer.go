package tui

import (
	"slices"
	"strings"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/king-ly01/lyon-harness/internal/ui"
)

const (
	maxComposerLines = 5
	maxUndoDepth     = 64
)

type editSnapshot struct {
	buf []rune
	pos int
}

// composer is a lightweight 1..5 line auto-growing UTF-8/CJK-aware input editor
// supporting Readline + Windows/macOS word-jump, kill, and undo/redo shortcuts
// while reporting exact hardware cursor coordinates for Windows/macOS IME sync.
type composer struct {
	prompt      string
	placeholder string
	width       int
	buf         []rune
	pos         int
	focused     bool
	undo        []editSnapshot
	redo        []editSnapshot
}

func newComposer(prompt, placeholder string) composer {
	return composer{
		prompt:      prompt,
		placeholder: placeholder,
		width:       72,
		focused:     true,
	}
}

func (c *composer) Focus()                { c.focused = true }
func (c *composer) Blur()                 { c.focused = false }
func (c *composer) Value() string         { return string(c.buf) }
func (c *composer) Position() int         { return c.pos }
func (c *composer) CursorEnd()            { c.pos = len(c.buf) }
func (c *composer) SetWidth(w int)        { c.width = max(10, w) }
func (c *composer) SetPlaceholder(s string) { c.placeholder = s }

func (c *composer) Reset() {
	c.buf = nil
	c.pos = 0
	c.undo = nil
	c.redo = nil
}

func (c *composer) SetValue(s string) {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	c.buf = []rune(s)
	c.pos = len(c.buf)
}

func (c *composer) snapshotUndo() {
	cp := make([]rune, len(c.buf))
	copy(cp, c.buf)
	c.undo = append(c.undo, editSnapshot{buf: cp, pos: c.pos})
	if len(c.undo) > maxUndoDepth {
		c.undo = c.undo[len(c.undo)-maxUndoDepth:]
	}
	c.redo = nil
}

func (c *composer) Undo() bool {
	if len(c.undo) == 0 {
		return false
	}
	cur := make([]rune, len(c.buf))
	copy(cur, c.buf)
	c.redo = append(c.redo, editSnapshot{buf: cur, pos: c.pos})
	prev := c.undo[len(c.undo)-1]
	c.undo = c.undo[:len(c.undo)-1]
	c.buf = prev.buf
	c.pos = min(prev.pos, len(c.buf))
	return true
}

func (c *composer) Redo() bool {
	if len(c.redo) == 0 {
		return false
	}
	cur := make([]rune, len(c.buf))
	copy(cur, c.buf)
	c.undo = append(c.undo, editSnapshot{buf: cur, pos: c.pos})
	next := c.redo[len(c.redo)-1]
	c.redo = c.redo[:len(c.redo)-1]
	c.buf = next.buf
	c.pos = min(next.pos, len(c.buf))
	return true
}

func (c *composer) InsertNewline() {
	c.snapshotUndo()
	c.buf = slices.Insert(c.buf, c.pos, '\n')
	c.pos++
}

func (c *composer) IsMultiLine() bool {
	return slices.Contains(c.buf, '\n')
}

// runeClass categorizes runes for CJK + English word jumping:
// 0=whitespace, 1=ASCII/Latin word, 2=CJK ideograph/kana/hangul, 3=punctuation/symbol.
func runeClass(r rune) int {
	if r == ' ' || r == '\t' || r == '\n' || unicode.IsSpace(r) {
		return 0
	}
	if r == '_' || (r < 0x2E80 && (unicode.IsLetter(r) || unicode.IsDigit(r))) {
		return 1
	}
	if r >= 0x2E80 && (unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r)) {
		return 2
	}
	return 3
}

func (c *composer) wordLeftPos() int {
	p := c.pos
	if p == 0 {
		return 0
	}
	// If right after a newline, cross that newline first
	if c.buf[p-1] == '\n' {
		return p - 1
	}
	// Skip spaces/tabs on current line
	for p > 0 && (c.buf[p-1] == ' ' || c.buf[p-1] == '\t') {
		p--
	}
	if p == 0 || c.buf[p-1] == '\n' {
		return p
	}
	cls := runeClass(c.buf[p-1])
	for p > 0 && c.buf[p-1] != '\n' && runeClass(c.buf[p-1]) == cls {
		p--
	}
	return p
}

func (c *composer) wordRightPos() int {
	p := c.pos
	n := len(c.buf)
	if p >= n {
		return n
	}
	if c.buf[p] == '\n' {
		return p + 1
	}
	cls := runeClass(c.buf[p])
	if cls == 0 {
		for p < n && (c.buf[p] == ' ' || c.buf[p] == '\t') {
			p++
		}
		return p
	}
	for p < n && c.buf[p] != '\n' && runeClass(c.buf[p]) == cls {
		p++
	}
	for p < n && (c.buf[p] == ' ' || c.buf[p] == '\t') {
		p++
	}
	return p
}

// Update handles standard Readline + Windows/macOS editing keys:
// - Arrows, Ctrl/Alt+Left/Right, Alt+B/F (CJK + English word jumps)
// - Home/End, Ctrl+A/E, Ctrl+Home/Ctrl+End
// - Backspace/Delete, Ctrl+W/Alt+Backspace/Ctrl+Backspace (delete prev word), Alt+D/Ctrl+Delete (delete next word)
// - Ctrl+U (kill to line start), Ctrl+K (kill to line end)
// - Ctrl+Z / Ctrl+_ (undo), Alt+Z (redo)
// - Ctrl+J / Shift+Enter / Alt+Enter (newline)
func (c *composer) Update(k tea.KeyMsg) bool {
	switch k.String() {
	case "left":
		if c.pos > 0 {
			c.pos--
		}
		return true
	case "right":
		if c.pos < len(c.buf) {
			c.pos++
		}
		return true
	case "ctrl+left", "alt+left", "alt+b":
		c.pos = c.wordLeftPos()
		return true
	case "ctrl+right", "alt+right", "alt+f":
		c.pos = c.wordRightPos()
		return true
	case "home", "ctrl+a":
		for c.pos > 0 && c.buf[c.pos-1] != '\n' {
			c.pos--
		}
		return true
	case "end", "ctrl+e":
		for c.pos < len(c.buf) && c.buf[c.pos] != '\n' {
			c.pos++
		}
		return true
	case "ctrl+home":
		c.pos = 0
		return true
	case "ctrl+end":
		c.pos = len(c.buf)
		return true
	case "backspace":
		if c.pos > 0 {
			c.snapshotUndo()
			c.buf = append(c.buf[:c.pos-1], c.buf[c.pos:]...)
			c.pos--
		}
		return true
	case "delete":
		if c.pos < len(c.buf) {
			c.snapshotUndo()
			c.buf = append(c.buf[:c.pos], c.buf[c.pos+1:]...)
		}
		return true
	case "ctrl+u":
		start := c.pos
		for start > 0 && c.buf[start-1] != '\n' {
			start--
		}
		if start < c.pos {
			c.snapshotUndo()
			c.buf = append(c.buf[:start], c.buf[c.pos:]...)
			c.pos = start
		}
		return true
	case "ctrl+k":
		end := c.pos
		for end < len(c.buf) && c.buf[end] != '\n' {
			end++
		}
		if end > c.pos {
			c.snapshotUndo()
			c.buf = append(c.buf[:c.pos], c.buf[end:]...)
		}
		return true
	case "ctrl+w", "alt+backspace", "ctrl+backspace":
		start := c.wordLeftPos()
		if start < c.pos {
			c.snapshotUndo()
			c.buf = append(c.buf[:start], c.buf[c.pos:]...)
			c.pos = start
		}
		return true
	case "alt+d", "ctrl+delete", "alt+delete":
		end := c.wordRightPos()
		if end > c.pos {
			c.snapshotUndo()
			c.buf = append(c.buf[:c.pos], c.buf[end:]...)
		}
		return true
	case "ctrl+z", "ctrl+_":
		c.Undo()
		return true
	case "alt+z":
		c.Redo()
		return true
	case "ctrl+j", "shift+enter", "alt+enter":
		c.InsertNewline()
		return true
	}

	if k.Type == tea.KeySpace {
		c.snapshotUndo()
		c.buf = slices.Insert(c.buf, c.pos, ' ')
		c.pos++
		return true
	}
	if k.Type == tea.KeyRunes && len(k.Runes) > 0 && !k.Alt {
		c.snapshotUndo()
		ins := make([]rune, 0, len(k.Runes))
		for _, r := range k.Runes {
			if r == '\r' {
				ins = append(ins, '\n')
			} else if r == '\t' {
				ins = append(ins, ' ', ' ')
			} else {
				ins = append(ins, r)
			}
		}
		c.buf = slices.Insert(c.buf, c.pos, ins...)
		c.pos += len(ins)
		return true
	}
	return false
}

// MoveVertical moves cursor up (dir=-1) or down (dir=+1) across lines when multi-line.
// Returns false if already on the first/last logical line so caller can cycle history.
func (c *composer) MoveVertical(dir int) bool {
	if !c.IsMultiLine() {
		return false
	}
	lines, curLine, curCol := c.logicalCursor()
	nextLine := curLine + dir
	if nextLine < 0 || nextLine >= len(lines) {
		return false
	}
	offset := 0
	for i := 0; i < nextLine; i++ {
		offset += len(lines[i]) + 1
	}
	c.pos = offset + min(curCol, len(lines[nextLine]))
	return true
}

func (c *composer) logicalCursor() ([][]rune, int, int) {
	var lines [][]rune
	start := 0
	curLine, curCol := 0, 0
	for i, r := range c.buf {
		if i == c.pos {
			curLine = len(lines)
			curCol = i - start
		}
		if r == '\n' {
			lines = append(lines, c.buf[start:i])
			start = i + 1
		}
	}
	if c.pos == len(c.buf) {
		curLine = len(lines)
		curCol = len(c.buf) - start
	}
	lines = append(lines, c.buf[start:])
	return lines, curLine, curCol
}

// Render returns the visible 1..maxComposerLines lines plus cursor position
// (visRow: 0-based row within returned lines, visCol: 0-based display col within line).
func (c *composer) Render(muted Styles) (rendered string, totalRows int, visRow int, visCol int) {
	promptW := ui.DisplayWidth(c.prompt)
	avail := max(4, c.width-promptW)
	if len(c.buf) == 0 {
		line := c.prompt + muted.Muted.Render(clip(c.placeholder, avail))
		return line, 1, 0, promptW
	}
	lines, curLine, curCol := c.logicalCursor()
	// Window visible rows around curLine (cap at maxComposerLines)
	start := 0
	if len(lines) > maxComposerLines {
		start = max(0, min(curLine-maxComposerLines+1, len(lines)-maxComposerLines))
		if curLine < start {
			start = curLine
		}
	}
	end := min(len(lines), start+maxComposerLines)
	vis := make([]string, 0, end-start)
	for i := start; i < end; i++ {
		prefix := c.prompt
		if i > 0 {
			prefix = strings.Repeat(" ", promptW)
		}
		rowRunes := lines[i]
		// Horizontal pan on the active line if longer than avail
		rowStr := string(rowRunes)
		colOffset := 0
		if i == curLine {
			before := string(rowRunes[:min(curCol, len(rowRunes))])
			bw := ui.DisplayWidth(before)
			if bw >= avail {
				// Trim left until cursor fits within avail-1
				trim := 0
				for trim < len(rowRunes) && ui.DisplayWidth(string(rowRunes[trim:curCol])) >= avail {
					trim++
				}
				rowStr = string(rowRunes[trim:])
				colOffset = ui.DisplayWidth(string(rowRunes[trim:curCol]))
			} else {
				colOffset = bw
			}
			visRow = i - start
			visCol = promptW + colOffset
		}
		vis = append(vis, prefix+clip(rowStr, avail))
	}
	return strings.Join(vis, "\n"), len(vis), visRow, visCol
}
