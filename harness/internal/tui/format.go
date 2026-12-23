package tui

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	l "github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/king-ly01/lyon-harness/internal/ui"
)

var (
	links         = regexp.MustCompile(`\[([^\]\n]+)\]\((https?://[^)\s]+)\)`)
	humanHeaderRe = regexp.MustCompile(`^\[From human:[^\]]*\]\s*\n?`)
	botHeaderRe   = regexp.MustCompile(`^\[From bot:([^\s\]]+)[^\]]*\]\s*\n?`)
)

func StripHumanProvenance(text string) string {
	return strings.TrimSpace(humanHeaderRe.ReplaceAllString(strings.TrimSpace(text), ""))
}

func ParseBotProvenance(text string) (sender string, body string) {
	trimmed := strings.TrimSpace(text)
	if m := botHeaderRe.FindStringSubmatch(trimmed); len(m) == 2 {
		return m[1], strings.TrimSpace(botHeaderRe.ReplaceAllString(trimmed, ""))
	}
	return "", trimmed
}

func FormatMarkdownClean(text string, width int, color bool) string {
	w := max(1, width)
	text = links.ReplaceAllString(text, "$1 ($2)")
	rendered := strings.TrimSuffix(ui.RenderMarkdown(text, w, color), "\n")
	// Prefer word-boundary wrapping for English prose, then hardwrap only overlong unbroken tokens/CJK.
	return ansi.Hardwrap(ansi.Wordwrap(rendered, w, ""), w, true)
}

type object map[string]any

func parse(raw []byte) object { var p object; _ = json.Unmarshal(raw, &p); return p }
func (p object) str(keys ...string) string {
	for _, k := range keys {
		if s, ok := p[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}
func (p object) list(k string) []any { a, _ := p[k].([]any); return a }
func (p object) raw(keys ...string) string {
	for _, k := range keys {
		if v := p[k]; v != nil {
			if s, ok := v.(string); ok {
				return s
			}
			b, _ := json.Marshal(v)
			return string(b)
		}
	}
	return ""
}
func summary(t ToolCallView) (string, string) {
	p := parse([]byte(t.Args))
	path := p.str("path", "file_path", "file")
	switch t.Name {
	case "web_search":
		return "Search", p.str("query", "q")
	case "web_fetch":
		v := p.str("url")
		if u, err := url.Parse(v); err == nil && u.Host != "" {
			v = u.Host + u.EscapedPath()
		}
		return "Fetch", v
	case "fs_read":
		return "Read", path
	case "fs_tree":
		return "Tree", cmp.Or(path, ".")
	case "fs_search":
		return "Grep", p.str("pattern", "query")
	case "fs_write", "apply_patch":
		if path == "" {
			for _, line := range strings.Split(p.str("patch", "input"), "\n") {
				if strings.HasPrefix(line, "*** ") && strings.Contains(line, "File: ") {
					_, path, _ = strings.Cut(line, "File: ")
					break
				}
			}
		}
		return "Edit", path
	case "exec":
		return "Exec", p.str("command", "cmd")
	case "bot_dispatch":
		act := strings.ToLower(p.str("action"))
		if act == "spawn" {
			var slugs []string
			for _, raw := range p.list("bots") {
				if m, ok := raw.(map[string]any); ok {
					if sl := object(m).str("slug"); sl != "" {
						slugs = append(slugs, "@"+strings.TrimPrefix(sl, "@"))
					}
				}
			}
			if len(slugs) > 0 {
				return "Bot", fmt.Sprintf("创建并启动 %d 个独立 Bot (%s)", len(slugs), strings.Join(slugs, " / "))
			}
		}
		return "Bot", strings.TrimSpace(p.str("action") + " " + p.str("target_slug", "target_bot_slug", "slug", "target"))
	case "swarm_spawn":
		var roles []string
		tasks := p.list("tasks")
		if len(tasks) == 0 {
			tasks = p.list("workers")
		}
		for _, w := range tasks {
			if m, ok := w.(map[string]any); ok {
				roles = append(roles, object(m).str("role_desc", "role", "name"))
			}
		}
		return "Swarm", fmt.Sprintf("派生 %d 个并发工兵 (%s)", len(roles), strings.Join(roles, " / "))
	case "swarm_wait":
		if !t.Done || strings.EqualFold(strings.TrimSpace(t.Output), "waiting") {
			return "◐ Swarm", fmt.Sprintf("等待工兵汇总 (%d/%d 已完成)", t.Completed, t.Total)
		}
		return "Swarm", "全部工兵已汇总"
	}
	return cmp.Or(t.Name, "Tool"), path
}
func FormatToolRow(t ToolCallView, width int, expanded bool, s Styles) string {
	name, detail := summary(t)
	out := strings.TrimSpace(t.Output)
	failed := t.IsError
	for _, p := range []string{"gateway web fetch HTTP 5", "WORKSPACE_OFFLINE", "EXEC_FAILED", "ERROR:"} {
		failed = failed || strings.HasPrefix(out, p)
	}
	elapsed := t.Elapsed
	if !t.Done && !t.Waiting && !t.Started.IsZero() {
		elapsed = time.Since(t.Started)
	}
	duration := elapsed.Round(time.Millisecond).String()
	tone, badge := s.Wait, cmp.Or(t.Spinner, "⠋")+" "+duration
	if !t.Done && t.Waiting {
		if strings.EqualFold(t.WaitReason, "BLOCKED_UNKNOWN") {
			tone, badge = s.Bad, "⚠ blocked "+duration
		} else {
			tone, badge = s.Wait, "⏸ waiting "+duration
		}
	}
	if t.Done && name != "◐ Swarm" {
		tone, badge = s.Good, duration+" ✓"
		if failed {
			tone, badge = s.Bad, duration+" ×"
			reason, _, _ := strings.Cut(out, "\n")
			if strings.HasPrefix(reason, "{") {
				reason = parse([]byte(reason)).str("error", "message")
			}
			detail = cmp.Or(reason, "failed") + " · " + detail
		} else if t.Name == "swarm_wait" {
			name = "✓ Swarm"
			badge = duration
		}
	}
	space := max(0, width-l.Width(badge)-1)
	label := ansi.Truncate(clean(name)+"  "+clean(detail), space, "…")
	row := tone.Render(label) + strings.Repeat(" ", max(1, space+1-l.Width(label))) + tone.Render(badge)
	if diff := renderColoredDiff(t, width, expanded, s); diff != "" {
		row += "\n" + diff
	}
	if expanded {
		for _, v := range []string{t.Args, out} {
			if v != "" {
				row += "\n" + s.Muted.Render("    "+ansi.Truncate(clean(v), max(1, width-4), "…"))
			}
		}
	}
	return row
}

// renderColoredDiff renders Codex-style +/- syntax-colored hunks for apply_patch / fs_write.
func renderColoredDiff(t ToolCallView, width int, expanded bool, s Styles) string {
	if t.Name != "apply_patch" && t.Name != "fs_write" {
		return ""
	}
	p := parse([]byte(t.Args))
	var rawLines []string
	if patch := p.str("patch", "input"); patch != "" {
		for _, ln := range strings.Split(strings.ReplaceAll(patch, "\r\n", "\n"), "\n") {
			if strings.HasPrefix(ln, "+") || strings.HasPrefix(ln, "-") || strings.HasPrefix(ln, "@@") {
				rawLines = append(rawLines, ln)
			}
		}
	} else if t.Name == "fs_write" {
		if content := p.str("content"); content != "" {
			for _, ln := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
				rawLines = append(rawLines, "+"+ln)
			}
		}
	}
	if len(rawLines) == 0 {
		return ""
	}
	limit := 10
	if expanded {
		limit = 60
	}
	maxW := max(12, width-4)
	var out []string
	for i, ln := range rawLines {
		if i >= limit {
			out = append(out, s.Muted.Render(fmt.Sprintf("    … (+%d 行，按 Ctrl+O 展开)", len(rawLines)-limit)))
			break
		}
		clipped := ansi.Truncate(ln, maxW, "…")
		switch {
		case strings.HasPrefix(ln, "@@"):
			out = append(out, "    "+s.Heading.Render(clipped))
		case strings.HasPrefix(ln, "+") && !strings.HasPrefix(ln, "+++"):
			out = append(out, "    "+s.Good.Render(clipped))
		case strings.HasPrefix(ln, "-") && !strings.HasPrefix(ln, "---"):
			out = append(out, "    "+s.Bad.Render(clipped))
		default:
			out = append(out, "    "+s.Muted.Render(clipped))
		}
	}
	return strings.Join(out, "\n")
}
