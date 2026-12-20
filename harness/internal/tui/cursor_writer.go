package tui

import (
	"bytes"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
)

// cursorTarget encodes where the real hardware terminal cursor should be parked
// relative to the bottom-left corner of Bubble Tea's inline rendered block so
// Windows Terminal / macOS CJK IME candidate windows follow the typing cursor.
type cursorTarget struct {
	up   atomic.Int32 // rows up from bottom (inline mode)
	row  atomic.Int32 // 1-based screen row (AltScreen absolute mode; >0 enables absolute CUP)
	col  atomic.Int32 // 1-based terminal column
	show atomic.Int32 // 1 when hardware cursor should be visible
}

func (c *cursorTarget) Set(up, col int, show bool) {
	c.row.Store(0)
	c.up.Store(int32(max(0, up)))
	c.col.Store(int32(max(1, col)))
	if show {
		c.show.Store(1)
	} else {
		c.show.Store(0)
	}
}

func (c *cursorTarget) SetAbs(row, col int, show bool) {
	c.up.Store(0)
	c.row.Store(int32(max(1, row)))
	c.col.Store(int32(max(1, col)))
	if show {
		c.show.Store(1)
	} else {
		c.show.Store(0)
	}
}

type ttyFile interface {
	io.ReadWriteCloser
	Fd() uintptr
}

type cursorSyncWriter struct {
	mu              sync.Mutex
	out             io.Writer
	file            ttyFile
	target          *cursorTarget
	hasWritten      bool
	lastUp          int
	lastRow         int
	lastCol         int
	lastShow        bool
	pendingReflowUp int
}

func newCursorSyncWriter(out io.Writer, target *cursorTarget) *cursorSyncWriter {
	var f ttyFile
	if tf, ok := out.(ttyFile); ok {
		f = tf
	}
	return &cursorSyncWriter{out: out, file: f, target: target}
}

// Fd, Read, and Close satisfy github.com/charmbracelet/x/term.File so Bubble Tea v1
// recognizes os.Stdout as a real TTY, queries initial window size, and listens to SIGWINCH.
func (w *cursorSyncWriter) Fd() uintptr {
	if w.file != nil {
		return w.file.Fd()
	}
	return ^uintptr(0)
}

func (w *cursorSyncWriter) Read(p []byte) (int, error) {
	if w.file != nil {
		return w.file.Read(p)
	}
	return 0, io.EOF
}

func (w *cursorSyncWriter) Close() error {
	// Never close os.Stdout from a wrapper.
	return nil
}

// AdjustForReflow records extra visual rows produced by terminal line-wrapping
// when the user shrinks the terminal window width in Inline Mode.
func (w *cursorSyncWriter) AdjustForReflow(extraRows int) {
	if extraRows <= 0 {
		return
	}
	w.mu.Lock()
	w.pendingReflowUp += extraRows
	w.mu.Unlock()
}

func (w *cursorSyncWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	var buf bytes.Buffer
	if w.lastUp > 0 {
		// Restore hardware cursor to the exact bottom-left origin Bubble Tea expects
		// before it emits CursorUp(linesRendered - 1) for the next frame or tea.Println.
		fmt.Fprintf(&buf, "\x1b[%dB\r", w.lastUp)
		w.lastUp = 0
	}
	if w.pendingReflowUp > 0 {
		fmt.Fprintf(&buf, "\x1b[%dA", w.pendingReflowUp)
		w.pendingReflowUp = 0
	}
	buf.Write(p)
	// Clear any leftover wrapped fragments below the current inline view.
	buf.WriteString("\x1b[0J")

	if w.target != nil && w.target.show.Load() == 1 {
		row := int(w.target.row.Load())
		up := int(w.target.up.Load())
		col := int(w.target.col.Load())
		if row > 0 {
			// AltScreen absolute positioning: immune to relative drift or resize reflow!
			fmt.Fprintf(&buf, "\x1b[%d;%dH\x1b[?25h", row, col)
			w.lastUp = 0
			w.lastRow = row
		} else {
			if up > 0 {
				fmt.Fprintf(&buf, "\x1b[%dA", up)
			}
			fmt.Fprintf(&buf, "\x1b[%dG\x1b[?25h", col)
			w.lastUp = up
			w.lastRow = 0
		}
		w.lastCol = col
		w.lastShow = true
	} else {
		w.lastRow = 0
		w.lastCol = 1
		w.lastShow = false
	}
	w.hasWritten = true

	if _, err := w.out.Write(buf.Bytes()); err != nil {
		return 0, err
	}
	return len(p), nil
}

// Sync immediately moves the hardware cursor when cursor position changed without
// changing the rendered View() text (e.g., Left/Right/Up/Down/Home/End inside composer).
func (w *cursorSyncWriter) Sync() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.hasWritten {
		return
	}
	show := w.target != nil && w.target.show.Load() == 1
	row, up, col := 0, 0, 1
	if show {
		row = int(w.target.row.Load())
		up = int(w.target.up.Load())
		col = int(w.target.col.Load())
	}
	if show == w.lastShow && row == w.lastRow && up == w.lastUp && col == w.lastCol {
		return
	}
	var buf bytes.Buffer
	if w.lastUp > 0 {
		fmt.Fprintf(&buf, "\x1b[%dB\r", w.lastUp)
		w.lastUp = 0
	}
	if show {
		if row > 0 {
			fmt.Fprintf(&buf, "\x1b[%d;%dH\x1b[?25h", row, col)
			w.lastRow = row
		} else {
			if up > 0 {
				fmt.Fprintf(&buf, "\x1b[%dA", up)
			}
			fmt.Fprintf(&buf, "\x1b[%dG\x1b[?25h", col)
			w.lastUp = up
			w.lastRow = 0
		}
	} else {
		w.lastRow = 0
	}
	w.lastCol = col
	w.lastShow = show
	if buf.Len() > 0 {
		_, _ = w.out.Write(buf.Bytes())
	}
}

// Cleanup restores cursor back to bottom before program exit so the shell prompt lands cleanly.
func (w *cursorSyncWriter) Cleanup() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.lastUp > 0 {
		_, _ = fmt.Fprintf(w.out, "\x1b[%dB\r\x1b[?25h\n", w.lastUp)
		w.lastUp = 0
	} else {
		_, _ = io.WriteString(w.out, "\x1b[?25h")
	}
}
