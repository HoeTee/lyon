package ui

import (
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/king-ly01/lyonex/internal/i18n"
	"github.com/king-ly01/lyonex/internal/model"
)

const spinnerThrottle = 85 * time.Millisecond

var thinkingFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

type StreamPrinter struct {
	mu              sync.Mutex
	term            *Terminal
	lang            string
	showThinking    bool
	thinking        bool
	thinkingChars   int
	thinkingStart   time.Time
	thinkingBuf     strings.Builder
	spinnerIdx      int
	lastIndicatorAt time.Time
	indicatorOn     bool
	atLineStart     bool
	toolStart       time.Time
	usage           model.Usage
	hasUsage        bool
}

func NewStreamPrinter(term *Terminal, lang string, showThinking bool) *StreamPrinter {
	return &StreamPrinter{
		term:         term,
		lang:         lang,
		showThinking: showThinking,
		atLineStart:  true,
	}
}

func (sp *StreamPrinter) maxCols() int {
	if sp.term == nil {
		return 120
	}
	cols, _ := sp.term.Size()
	if cols < 20 {
		return 20
	}
	return cols - 1
}

func (sp *StreamPrinter) writeLocked(s string) {
	if sp.term == nil || s == "" {
		return
	}
	_ = sp.term.writeString(s)
}

func (sp *StreamPrinter) colorLocked(code, s string) string {
	if sp.term == nil {
		return s
	}
	return sp.term.colorize(code, s)
}

func (sp *StreamPrinter) ensureLineStartLocked() {
	if !sp.atLineStart {
		sp.writeLocked("\n")
		sp.atLineStart = true
	}
}

func (sp *StreamPrinter) renderIndicatorLocked() {
	if sp.term == nil || !sp.term.isInteractive() {
		return
	}
	if !sp.indicatorOn {
		sp.ensureLineStartLocked()
	}
	frame := thinkingFrames[sp.spinnerIdx%len(thinkingFrames)]
	sp.spinnerIdx++
	text := frame + " " + i18n.T(sp.lang, "thinking") + fmt.Sprintf(" (%d chars)", sp.thinkingChars)
	text = truncateWidth(text, sp.maxCols())
	text = sp.colorLocked("2", text)
	sp.writeLocked("\r\x1b[K" + text)
	sp.indicatorOn = true
	sp.atLineStart = false
}

func (sp *StreamPrinter) clearIndicatorLocked() {
	sp.thinking = false
	sp.thinkingChars = 0
	sp.thinkingBuf.Reset()
	if sp.indicatorOn {
		erase := "\r\x1b[2K"
		if sp.term != nil && sp.term.Color() {
			erase += "\x1b[0m"
		}
		sp.writeLocked(erase)
		sp.indicatorOn = false
		sp.atLineStart = true
	}
}

// Clear discards pending thinking text and erases the active indicator.
func (sp *StreamPrinter) Clear() {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.clearIndicatorLocked()
}

func (sp *StreamPrinter) finishThinkingLocked(chars int, elapsed time.Duration) error {
	wasThinking := sp.thinking
	if chars <= 0 && sp.thinkingChars > 0 {
		chars = sp.thinkingChars
	}
	if elapsed <= 0 && !sp.thinkingStart.IsZero() {
		elapsed = time.Since(sp.thinkingStart)
	}
	full := sp.thinkingBuf.String()
	sp.clearIndicatorLocked()
	if sp.showThinking {
		if full != "" {
			sp.ensureLineStartLocked()
			sp.writeLocked(sp.colorLocked("2", full))
			if !strings.HasSuffix(full, "\n") {
				sp.writeLocked("\n")
			}
			sp.atLineStart = true
		}
		return nil
	}
	if !wasThinking && chars == 0 && elapsed == 0 {
		return nil
	}
	sp.ensureLineStartLocked()
	summary := "▸ " + i18n.T(sp.lang, "thought_summary", chars, elapsed.Seconds())
	summary = sp.colorLocked("2", summary)
	sp.writeLocked(summary + "\n")
	sp.atLineStart = true
	return nil
}

func (sp *StreamPrinter) OnThinkingDelta(delta string) {
	if delta == "" {
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if !sp.thinking {
		sp.thinking = true
		sp.thinkingStart = time.Now()
		sp.thinkingChars = 0
		sp.thinkingBuf.Reset()
		sp.spinnerIdx = 0
		sp.lastIndicatorAt = time.Time{}
		sp.indicatorOn = false
	}
	sp.thinkingChars += utf8.RuneCountInString(delta)
	if sp.showThinking {
		sp.thinkingBuf.WriteString(delta)
		return
	}
	if sp.term != nil && sp.term.isInteractive() {
		now := time.Now()
		if !sp.indicatorOn || now.Sub(sp.lastIndicatorAt) >= spinnerThrottle {
			sp.renderIndicatorLocked()
			sp.lastIndicatorAt = now
		}
	}
}

func (sp *StreamPrinter) OnThinkingDone(chars int, elapsed time.Duration) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if !sp.thinking && !sp.indicatorOn && sp.thinkingBuf.Len() == 0 && chars == 0 && elapsed == 0 {
		return
	}
	_ = sp.finishThinkingLocked(chars, elapsed)
}

func (sp *StreamPrinter) OnTextDelta(delta string) {
	if delta == "" {
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.thinking || sp.indicatorOn || (sp.showThinking && sp.thinkingBuf.Len() > 0) {
		elapsed := time.Duration(0)
		if !sp.thinkingStart.IsZero() {
			elapsed = time.Since(sp.thinkingStart)
		}
		_ = sp.finishThinkingLocked(sp.thinkingChars, elapsed)
	}
	sp.writeLocked(delta)
	if strings.HasSuffix(delta, "\n") {
		sp.atLineStart = true
	} else {
		sp.atLineStart = false
	}
}

func collapseWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func (sp *StreamPrinter) OnToolStart(name, args string) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.thinking || sp.indicatorOn || (sp.showThinking && sp.thinkingBuf.Len() > 0) {
		elapsed := time.Duration(0)
		if !sp.thinkingStart.IsZero() {
			elapsed = time.Since(sp.thinkingStart)
		}
		_ = sp.finishThinkingLocked(sp.thinkingChars, elapsed)
	}
	sp.ensureLineStartLocked()
	sp.toolStart = time.Now()
	prefix := "⚙ " + i18n.T(sp.lang, "tool_running", name)
	plain := prefix
	if argStr := collapseWhitespace(strings.TrimSpace(args)); argStr != "" {
		room := sp.maxCols() - DisplayWidth(prefix) - 3
		if room < 4 {
			room = 4
		}
		plain = prefix + " · " + truncateWidth(argStr, room)
	}
	plain = truncateWidth(plain, sp.maxCols())
	sp.writeLocked(sp.colorLocked("36", plain) + "\n")
	sp.atLineStart = true
}

func (sp *StreamPrinter) OnToolEnd(name, output string, err error) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.ensureLineStartLocked()
	durStr := ""
	if !sp.toolStart.IsZero() {
		durStr = fmt.Sprintf(" (%.1fs)", time.Since(sp.toolStart).Seconds())
		sp.toolStart = time.Time{}
	}
	if err != nil {
		plain := truncateWidth("✗ "+name+durStr+": "+collapseWhitespace(err.Error()), sp.maxCols())
		sp.writeLocked(sp.colorLocked("31", plain) + "\n")
	} else {
		plain := truncateWidth("✓ "+i18n.T(sp.lang, "tool_done", name)+durStr, sp.maxCols())
		sp.writeLocked(sp.colorLocked("32", plain) + "\n")
	}
	sp.atLineStart = true
	if out := collapseWhitespace(output); out != "" {
		room := sp.maxCols() - 2
		if room < 4 {
			room = 4
		}
		line := "  " + truncateWidth(out, room)
		sp.writeLocked(sp.colorLocked("2", line) + "\n")
		sp.atLineStart = true
	}
}

func (sp *StreamPrinter) OnUsage(usage model.Usage) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.usage = usage
	sp.hasUsage = true
	if usage.PromptTokens == 0 && usage.CompletionTokens == 0 && usage.TotalTokens == 0 {
		return
	}
	sp.ensureLineStartLocked()
	line := "⛁ " + sp.formatUsageLocked()
	line = sp.colorLocked("2", line)
	sp.writeLocked(line + "\n")
	sp.atLineStart = true
}

func (sp *StreamPrinter) Usage() model.Usage {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.usage
}

func (sp *StreamPrinter) FormatUsage() string {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.formatUsageLocked()
}

func (sp *StreamPrinter) formatUsageLocked() string {
	u := sp.usage
	total := u.TotalTokens
	if total == 0 {
		total = u.PromptTokens + u.CompletionTokens
	}
	return fmt.Sprintf("Tokens: %d prompt, %d completion, %d total", u.PromptTokens, u.CompletionTokens, total)
}
