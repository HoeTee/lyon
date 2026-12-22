package ui

import (
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/king-ly01/lyon-harness/internal/i18n"
)

type Usage struct {
	PromptTokens     int
	CachedTokens     int
	CompletionTokens int
	ReasoningTokens  int
	TotalTokens      int
}

const spinnerThrottle = 85 * time.Millisecond

var thinkingFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

type openTool struct {
	name    string
	started time.Time
}

// StreamPrinter serializes transient status updates and streamed output.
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
	tools           []openTool
	started         time.Time
	md              markdown
	density         string
	usage           Usage
	hasUsage        bool
}

func NewStreamPrinter(term *Terminal, lang string, showThinking bool) *StreamPrinter {
	d := "plain"
	if term != nil {
		d, _ = term.Display()
	}
	return &StreamPrinter{started: time.Now(), density: d,
		term:         term,
		lang:         lang,
		showThinking: showThinking,
		atLineStart:  true,
	}
}

// ResetTurn discards any unfinished output and refreshes the display settings.
func (sp *StreamPrinter) ResetTurn() {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.eraseIndicator()
	sp.clearIndicatorLocked()
	sp.started = time.Now()
	sp.usage, sp.hasUsage = Usage{}, false
	sp.md, sp.tools = markdown{}, nil
	sp.atLineStart, sp.spinnerIdx = true, 0
	if sp.term != nil && sp.density != "diagnostic" {
		sp.density, _ = sp.term.Display()
	}
}

// Headless diagnostics go exclusively to stderr, outside the plain answer stream.
func NewDiagnostics(term *Terminal, lang string, show bool) *StreamPrinter {
	sp := NewStreamPrinter(term, lang, show)
	sp.density = "diagnostic"
	return sp
}

func (sp *StreamPrinter) maxCols() int {
	if sp.term == nil {
		return 120
	}
	cols, _ := sp.term.Size()
	if cols >= 120 {
		return 104
	}
	if cols >= 96 {
		return 92
	}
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

// ShowWaiting advances the spinner without starting a reasoning block.
func (sp *StreamPrinter) ShowWaiting(text string) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.showWaitingLocked(text)
}
func (sp *StreamPrinter) showWaitingLocked(text string) {
	frame := thinkingFrames[sp.spinnerIdx%len(thinkingFrames)]
	sp.spinnerIdx++
	sp.setStatusLineLocked(frame + " " + text)
}

// SetStatusLine replaces the transient row. An empty string clears it.
func (sp *StreamPrinter) SetStatusLine(text string) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.setStatusLineLocked(text)
}
func (sp *StreamPrinter) setStatusLineLocked(text string) {
	if sp.term == nil || !sp.term.isInteractive() || (sp.density != "rich" && sp.density != "compact") {
		return
	}
	sp.term.stateMu.Lock()
	docked := sp.term.screenRows != 0
	sp.term.stateMu.Unlock()
	if docked {
		return
	}
	text = collapseWhitespace(cleanText(StripANSI(text)))
	if text == "" {
		sp.eraseIndicator()
		return
	}
	if !sp.indicatorOn {
		sp.ensureLineStartLocked()
	}
	text = truncateWidth(text, sp.maxCols())
	text = sp.colorLocked("2", text)
	sp.writeLocked("\r\x1b[K" + text)
	sp.indicatorOn = true
	sp.atLineStart = false
}

func (sp *StreamPrinter) clearIndicatorLocked() {
	sp.thinking = false
	sp.thinkingStart = time.Time{}
	sp.thinkingChars = 0
	sp.thinkingBuf.Reset()
	sp.eraseIndicator()
}

func (sp *StreamPrinter) eraseIndicator() {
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
	sp.md = markdown{}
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
	if sp.showThinking && sp.density != "compact" {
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
	if sp.density == "compact" {
		summary = fmt.Sprintf("Thinking · %.1fs", elapsed.Seconds())
	}
	summary = sp.colorLocked("2", summary)
	sp.writeLocked(summary + "\n")
	sp.atLineStart = true
	return nil
}

func (sp *StreamPrinter) OnThinkingDelta(delta string) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.density == "plain" {
		return
	}
	if delta == "" {
		return
	}
	if !sp.thinking {
		sp.eraseIndicator()
		sp.thinking = true
		sp.thinkingStart = time.Now()
		sp.thinkingChars = 0
		sp.thinkingBuf.Reset()
		sp.spinnerIdx = 0
		sp.lastIndicatorAt = time.Time{}
	}
	sp.thinkingChars += utf8.RuneCountInString(delta)
	if sp.showThinking && sp.density != "compact" {
		sp.thinkingBuf.WriteString(delta)
		return
	}
	if sp.term != nil && sp.term.isInteractive() {
		now := time.Now()
		if now.Sub(sp.lastIndicatorAt) >= spinnerThrottle {
			sp.showWaitingLocked(fmt.Sprintf("%s (%d chars)", i18n.T(sp.lang, "thinking"), sp.thinkingChars))
			sp.lastIndicatorAt = now
		}
	}
}

func (sp *StreamPrinter) OnThinkingDone(chars int, elapsed time.Duration) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.thinkingDoneLocked(chars, elapsed)
}
func (sp *StreamPrinter) thinkingDoneLocked(chars int, elapsed time.Duration) {
	if sp.density == "plain" {
		return
	}
	if !sp.thinking && !sp.indicatorOn && sp.thinkingBuf.Len() == 0 && chars == 0 && elapsed == 0 {
		return
	}
	_ = sp.finishThinkingLocked(chars, elapsed)
}

func (sp *StreamPrinter) OnTextDelta(delta string) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if delta == "" {
		return
	}
	sp.thinkingDoneLocked(0, 0)
	sp.renderLocked(delta, false)
}
func (sp *StreamPrinter) renderLocked(delta string, finish bool) {
	if sp.term == nil {
		return
	}
	s := sp.md.push(delta, finish, sp.maxCols(), sp.density, sp.term.Color())
	if s != "" {
		sp.writeLocked(s)
		sp.atLineStart = strings.HasSuffix(s, "\n")
	}
}
func (sp *StreamPrinter) Flush() {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.eraseIndicator()
	sp.renderLocked("", true)
}
func (sp *StreamPrinter) Finish(background ...int) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.thinkingDoneLocked(0, 0)
	sp.renderLocked("", true)
	if sp.density == "plain" || sp.term == nil {
		return
	}
	sp.ensureLineStartLocked()
	u := sp.usage
	total := u.TotalTokens
	if total == 0 {
		total = u.PromptTokens + u.CompletionTokens
	}
	v := fmt.Sprintf("──── %.1fs", time.Since(sp.started).Seconds())
	if total > 0 {
		v += fmt.Sprintf(" · %d tokens", total)
	}
	if sp.density == "rich" {
		if u.CachedTokens > 0 && u.PromptTokens > 0 {
			v += fmt.Sprintf(" · 缓存 %d%%", min(100, u.CachedTokens*100/u.PromptTokens))
		}
		if len(background) > 0 && background[0] > 0 {
			v += fmt.Sprintf(" · 后台 %d", background[0])
		}
	}
	sp.writeLocked(paint(fit(v, sp.maxCols()), 1, sp.term.Color()) + "\n")
}

func collapseWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func (sp *StreamPrinter) OnToolStart(name, args string) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.thinkingDoneLocked(0, 0)
	sp.renderLocked("", true)
	sp.ensureLineStartLocked()
	if sp.density == "diagnostic" {
		sp.writeLocked(i18n.T(sp.lang, "tool_running", name) + "\n")
	}
	sp.tools = append(sp.tools, openTool{name, time.Now()})
	if sp.density == "rich" {
		sp.writeLocked(sp.colorLocked("94", fit("┌─ "+name+"  "+collapseWhitespace(cleanText(args)), sp.maxCols())) + "\n")
	}
}

// CloseOpenTools marks outstanding calls as interrupted in their original order.
func (sp *StreamPrinter) CloseOpenTools(reason string) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if len(sp.tools) == 0 {
		return
	}
	sp.eraseIndicator()
	sp.renderLocked("", true)
	sp.ensureLineStartLocked()
	reason = collapseWhitespace(cleanText(reason))
	if reason == "" {
		reason = "interrupted"
	}
	for _, tool := range sp.tools {
		if sp.density == "rich" {
			sp.writeLocked(fit("╰─ "+cleanText(tool.name)+" [ × "+reason+" ]", sp.maxCols()) + "\n")
		}
	}
	sp.tools = nil
}

func (sp *StreamPrinter) OnToolEnd(name, output string, err error) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.eraseIndicator()
	sp.ensureLineStartLocked()
	elapsed := ""
	// The engine publishes each parallel batch in call order, including repeated names.
	for i, tool := range sp.tools {
		if tool.name == name {
			elapsed = fmt.Sprintf(" · %dms", time.Since(tool.started).Milliseconds())
			sp.tools = append(sp.tools[:i], sp.tools[i+1:]...)
			break
		}
	}
	mark, tone := "✓", 7
	summary := collapseWhitespace(cleanText(output))
	if err != nil {
		mark, tone = "×", 9
		summary = collapseWhitespace(cleanText(err.Error()))
	}
	if sp.density == "diagnostic" || sp.density == "plain" {
		sp.writeLocked(cleanText(name) + " " + mark + elapsed + " " + fit(summary, 72) + "\n")
		return
	}
	label := ""
	if sp.density == "rich" {
		label = "╰─ "
		if err != nil {
			sp.writeLocked(fit("├─ "+summary, sp.maxCols()) + "\n")
			summary = ""
		}
	}
	badge := "[ " + mark + elapsed + " ]"
	room := sp.maxCols() - cells(badge) - 1
	sp.writeLocked(fit(strings.TrimSpace(label+name+" "+summary), room) + " " + paint(badge, tone, sp.term != nil && sp.term.Color()) + "\n")
}
func (sp *StreamPrinter) OnUsage(u Usage) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.density == "diagnostic" {
		sp.usage = u
		sp.writeLocked("⛁ " + sp.formatUsageLocked() + "\n")
		return
	}
	if !sp.hasUsage {
		sp.usage = u
		sp.hasUsage = true
		return
	}
	sp.usage.PromptTokens += u.PromptTokens
	sp.usage.CompletionTokens += u.CompletionTokens
	sp.usage.CachedTokens += u.CachedTokens
	sp.usage.ReasoningTokens += u.ReasoningTokens
	sp.usage.TotalTokens += u.TotalTokens
}

func (sp *StreamPrinter) Usage() Usage {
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
