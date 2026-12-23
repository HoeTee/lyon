package seams

import (
	"cmp"
	"encoding/json"
	"strings"
)

const MaxSessionPreviewRunes = 48

// ExtractSessionPreview extracts a single-line opening snippet (max 48 runes)
// from a user_message / user.message thread event JSON payload.
func ExtractSessionPreview(payload json.RawMessage) string {
	if len(payload) == 0 {
		return ""
	}
	var m struct {
		Content string `json:"content"`
		Text    string `json:"text"`
		Input   string `json:"input"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(payload, &m); err != nil {
		return ""
	}
	return FormatSessionPreview(cmp.Or(m.Content, m.Text, m.Input, m.Message))
}

// FormatSessionPreview strips any leading [From ...] provenance line, collapses
// whitespace/newlines to single spaces, and truncates cleanly by runes to at most
// MaxSessionPreviewRunes characters (appending "…" if truncated).
func FormatSessionPreview(raw string) string {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "[From ") {
		if _, rest, ok := strings.Cut(s, "\n"); ok {
			s = strings.TrimSpace(rest)
		} else if end := strings.IndexByte(s, ']'); end >= 0 {
			s = strings.TrimSpace(s[end+1:])
		}
	}
	// Strip any injected <runtime_context>...</runtime_context> block if present.
	if start := strings.Index(s, "<runtime_context>"); start >= 0 {
		if end := strings.Index(s[start:], "</runtime_context>"); end >= 0 {
			s = strings.TrimSpace(s[:start] + " " + s[start+end+len("</runtime_context>"):])
		}
	}
	collapsed := strings.Join(strings.Fields(s), " ")
	if collapsed == "" {
		return ""
	}
	runes := []rune(collapsed)
	if len(runes) <= MaxSessionPreviewRunes {
		return collapsed
	}
	trimmed := strings.TrimSpace(string(runes[:MaxSessionPreviewRunes-1]))
	if trimmed == "" {
		return string(runes[:MaxSessionPreviewRunes-1]) + "…"
	}
	return trimmed + "…"
}
