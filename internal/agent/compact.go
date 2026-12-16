package agent

import (
	"context"
	"fmt"
	"strings"

	"github.com/king-ly01/lyonex/internal/model"
)

const (
	compactRecentMessages   = 4
	DefaultAutoCompactChars = 200_000
)

func estimateMessageChars(msgs []model.Message) int {
	total := 0
	for _, m := range msgs {
		total += len(m.Content) + len(m.ReasoningContent)
		for _, tc := range m.ToolCalls {
			total += len(tc.Function.Name) + len(tc.Function.Arguments)
		}
		for _, cp := range m.ContentParts {
			total += len(cp.Text)
			if cp.ImageURL != nil {
				total += 4000
			}
		}
	}
	return total
}

func (e *Engine) maybeAutoCompact(ctx context.Context) {
	if len(e.Messages) <= 6 {
		return
	}
	threshold := e.AutoCompactChars
	if threshold <= 0 {
		threshold = DefaultAutoCompactChars
	}
	if estimateMessageChars(e.Messages) <= threshold {
		return
	}
	_, _, _ = e.Compact(ctx)
}

// Compact summarizes older messages and keeps the most recent messages intact.
func (e *Engine) Compact(ctx context.Context) (beforeCount int, afterCount int, err error) {
	beforeCount = len(e.Messages)
	if beforeCount <= 6 {
		return beforeCount, beforeCount, nil
	}

	split := beforeCount - compactRecentMessages
	for split > 1 && (e.Messages[split].Role == "tool" || (e.Messages[split].Role == "user" && len(e.Messages[split].ContentParts) > 0)) {
		split--
	}

	older := e.Messages[:split]
	recent := e.Messages[split:]

	summary := ""
	if e.Client != nil && strings.TrimSpace(e.Model) != "" {
		summary = e.summarizeWithModel(ctx, older)
	}
	if strings.TrimSpace(summary) == "" {
		summary = deterministicSummary(older)
	}

	compacted := make([]model.Message, 0, len(recent)+1)
	compacted = append(compacted, model.Message{Role: "system", Content: summary})
	compacted = append(compacted, recent...)

	if e.Store != nil && e.SessionID != "" {
		persisted := make([]model.Message, len(compacted))
		for i, m := range compacted {
			persisted[i] = persistableMessage(m)
		}
		if err := e.Store.ReplaceMessages(e.SessionID, persisted); err != nil {
			return beforeCount, beforeCount, err
		}
	}
	e.Messages = compacted
	return beforeCount, len(e.Messages), nil
}

func (e *Engine) summarizeWithModel(ctx context.Context, older []model.Message) string {
	transcript := formatTranscript(older)
	req := model.ChatRequest{
		Model: e.Model,
		Messages: []model.Message{
			{
				Role:    "system",
				Content: "Summarize the earlier conversation concisely. Preserve decisions, constraints, file paths, and open tasks.",
			},
			{
				Role:    "user",
				Content: "Summarize this conversation history:\n\n" + transcript,
			},
		},
	}
	resp, err := e.Client.StreamChat(ctx, req, nil)
	if err != nil || resp == nil {
		return ""
	}
	e.addUsage(resp.Usage)
	return strings.TrimSpace(resp.Content)
}

func formatTranscript(msgs []model.Message) string {
	var b strings.Builder
	for _, m := range msgs {
		line := messageLine(m)
		fmt.Fprintf(&b, "%s: %s\n", m.Role, line)
	}
	return strings.TrimRight(b.String(), "\n")
}

func messageLine(m model.Message) string {
	text := m.Content
	if strings.TrimSpace(text) == "" && len(m.ContentParts) > 0 {
		var parts []string
		for _, cp := range m.ContentParts {
			switch cp.Type {
			case "text":
				if cp.Text != "" {
					parts = append(parts, cp.Text)
				}
			case "image_url":
				parts = append(parts, "[image]")
			}
		}
		text = strings.Join(parts, " ")
	}
	if strings.TrimSpace(text) == "" && len(m.ToolCalls) > 0 {
		var names []string
		for _, tc := range m.ToolCalls {
			names = append(names, tc.Function.Name)
		}
		text = "tool_calls: " + strings.Join(names, ", ")
	}
	text = strings.Join(strings.Fields(text), " ")
	return truncateRunes(text, 200)
}

func truncateRunes(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "..."
}

func deterministicSummary(older []model.Message) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[Conversation summary: %d earlier messages compacted]\n", len(older))
	for _, m := range older {
		line := messageLine(m)
		if line == "" {
			fmt.Fprintf(&b, "- %s\n", m.Role)
			continue
		}
		fmt.Fprintf(&b, "- %s: %s\n", m.Role, line)
	}
	return strings.TrimRight(b.String(), "\n")
}
