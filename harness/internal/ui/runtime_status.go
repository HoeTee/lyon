package ui

import (
	"fmt"
	"strings"
)

// OnUsageStats records token usage including prompt cache reads from Plane-2 turn.usage frames.
func (sp *StreamPrinter) OnUsageStats(tokensIn, tokensOut, cacheRead int) {
	sp.OnUsageSnapshot(Usage{
		PromptTokens:     tokensIn,
		CachedTokens:     cacheRead,
		CompletionTokens: tokensOut,
		TotalTokens:      tokensIn + tokensOut,
	})
}
func (sp *StreamPrinter) OnUsageSnapshot(u Usage) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.usage = u
	sp.hasUsage = true
	if u == (Usage{}) || sp.density == "rich" || sp.density == "compact" {
		return
	}
	tokensIn, tokensOut, cacheRead, total := u.PromptTokens, u.CompletionTokens, u.CachedTokens, u.TotalTokens
	sp.eraseIndicator()
	sp.renderLocked("", true)
	sp.ensureLineStartLocked()
	var line string
	if u.ReasoningTokens > 0 {
		line = fmt.Sprintf("⛁ Tokens: %d in, %d out, %d cache read, %d reasoning (%d total)", tokensIn, tokensOut, cacheRead, u.ReasoningTokens, total)
	} else if cacheRead > 0 {
		line = fmt.Sprintf("⛁ Tokens: %d in, %d out, %d cache read (%d total)", tokensIn, tokensOut, cacheRead, total)
	} else {
		line = fmt.Sprintf("⛁ Tokens: %d in, %d out (%d total)", tokensIn, tokensOut, total)
	}
	line = truncateWidth(line, sp.maxCols())
	sp.writeLocked(sp.colorLocked("2", line) + "\n")
	sp.atLineStart = true
}

// OnSessionFeed renders a concise dual-plane status notice for Plane-1 session_feed
// events (e.g. inbox.opened, swarm.updated, bot.created, workspace.status).
func (sp *StreamPrinter) OnSessionFeed(kind, summary string) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	kind = strings.TrimSpace(kind)
	summary = collapseWhitespace(strings.TrimSpace(summary))
	if kind == "" && summary == "" {
		return
	}
	sp.eraseIndicator()
	sp.renderLocked("", true)
	sp.ensureLineStartLocked()

	icon, color := "●", "2"
	switch {
	case strings.HasPrefix(kind, "inbox."):
		icon, color = "⚑", "33"
	case strings.HasPrefix(kind, "swarm."):
		icon, color = "◈", "36"
	case strings.HasPrefix(kind, "bot."):
		icon, color = "◉", "35"
	case strings.HasPrefix(kind, "workspace."):
		icon, color = "⬡", "34"
	}

	plain := fmt.Sprintf("%s [%s]", icon, kind)
	if summary != "" {
		plain += " " + summary
	}
	plain = truncateWidth(plain, sp.maxCols())
	sp.writeLocked(sp.colorLocked(color, plain) + "\n")
	sp.atLineStart = true
}

// OnWorkerProgress renders structured telemetry for a background Swarm worker.
func (sp *StreamPrinter) OnWorkerProgress(role, status, summary string) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	role = strings.TrimSpace(role)
	if role == "" {
		role = "worker"
	}
	status = strings.ToUpper(strings.TrimSpace(status))
	if status == "" {
		status = "RUNNING"
	}
	summary = collapseWhitespace(strings.TrimSpace(summary))

	sp.eraseIndicator()
	sp.renderLocked("", true)
	sp.ensureLineStartLocked()

	color := "2"
	switch status {
	case "SUCCEEDED", "COMPLETED", "MERGED":
		color = "32"
	case "FAILED", "CANCELLED", "ERROR":
		color = "31"
	case "RUNNING", "QUEUED":
		color = "33"
	}

	plain := fmt.Sprintf("  ↳ [%s] %s", role, status)
	if summary != "" {
		plain += " · " + summary
	}
	plain = truncateWidth(plain, sp.maxCols())
	sp.writeLocked(sp.colorLocked(color, plain) + "\n")
	sp.atLineStart = true
}
