package store

import (
	"cmp"
	"encoding/json"
	"strconv"
	"strings"
)

type threadPayload struct {
	UsageSnapshot
	Usage               *UsageSnapshot `json:"usage"`
	Text, Content, Tool string
	ToolName            string `json:"tool_name"`
	Revision            int64
	AppliedSeq          int64  `json:"applied_seq"`
	DeltaCursor         string `json:"delta_cursor"`
	TurnID              string `json:"turn_id"`
	Messages            []ChatMessage
	Turn                struct {
		ID       string `json:"turn_id"`
		Revision int64  `json:"revision"`
	} `json:"turn"`
}

// Stream IDs sort numerically by millisecond and sequence, not lexically.
func Replayed(id, cursor string) bool {
	if id == "" || cursor == "" {
		return false
	}
	if id == cursor {
		return true
	}
	ms, seq, _ := strings.Cut(id, "-")
	prev, last, _ := strings.Cut(cursor, "-")
	a, errA := strconv.ParseUint(ms, 10, 64)
	b, errB := strconv.ParseUint(prev, 10, 64)
	if errA != nil || errB != nil {
		return false
	}
	if a != b {
		return a < b
	}
	x, errX := strconv.ParseUint(seq, 10, 64)
	y, errY := strconv.ParseUint(last, 10, 64)
	return errX == nil && errY == nil && x <= y
}

func (s *Store) thread(e Event) {
	v := &s.state
	if v.ActiveThreadID == "" || e.ThreadID != "" && e.ThreadID != v.ActiveThreadID {
		return
	}
	var p threadPayload
	if len(e.Payload) > 0 && json.Unmarshal(e.Payload, &p) != nil {
		return
	}
	usage := cmp.Or(e.UsageSnapshot, p.UsageSnapshot)
	if p.Usage != nil {
		usage = *p.Usage
	}
	usage.PromptTokens = cmp.Or(usage.PromptTokens, e.TokensIn)
	usage.CompletionTokens = cmp.Or(usage.CompletionTokens, e.TokensOut)
	usage.CachedTokens = cmp.Or(usage.CachedTokens, e.CacheRead)
	if e.Kind == "resync" {
		v.ThreadView = ThreadView{
			Cursor: cmp.Or(p.AppliedSeq, e.Seq), DeltaCursor: cmp.Or(p.DeltaCursor, e.DeltaCursor),
			ActiveTurnID: cmp.Or(p.Turn.ID, p.TurnID, e.TurnID), ActiveTurnRev: cmp.Or(p.Turn.Revision, p.Revision, e.Revision),
			Messages: p.Messages, Usage: usage,
		}
		return
	}
	if e.Seq > 0 && e.Seq <= v.Cursor || Replayed(e.DeltaCursor, v.DeltaCursor) {
		return
	}
	if e.Kind != "turn.started" && e.TurnID != "" && e.TurnID != v.ActiveTurnID {
		return
	}
	v.Cursor = max(v.Cursor, e.Seq)
	v.DeltaCursor = cmp.Or(e.DeltaCursor, v.DeltaCursor)
	rev := cmp.Or(e.Revision, p.Revision)
	v.ActiveTurnRev = max(v.ActiveTurnRev, rev)
	b := &v.Bots[s.bot(v.ActiveBotID)]
	text := cmp.Or(e.Text, p.Text, p.Content)
	switch e.Kind {
	case "turn.started":
		v.ActiveTurnID, v.ActiveTurnRev = e.TurnID, rev
		v.StreamingDraft, v.ActivityLabel, v.Usage = "", "", UsageSnapshot{}
		b.Status = "RUNNING"
	case "assistant.text.delta":
		v.StreamingDraft += text
	case "assistant.message", "assistant_message":
		if content := cmp.Or(text, v.StreamingDraft); content != "" {
			v.Messages = append(v.Messages, ChatMessage{"assistant", content})
		}
		v.StreamingDraft = ""
	case "tool.started":
		v.ActivityLabel = cmp.Or(p.Tool, p.ToolName, "tool")
	case "tool.completed", "tool.failed":
		v.ActivityLabel = ""
	case "turn.waiting":
		b.Status = "WAITING"
		v.ActivityLabel = "Waiting"
	case "turn.succeeded", "turn.completed", "turn.done", "turn.failed", "turn_failed", "turn.cancelled", "turn.canceled":
		success := e.Kind == "turn.succeeded" || e.Kind == "turn.completed" || e.Kind == "turn.done"
		if success && (v.StreamingDraft != "" || text != "" && (len(v.Messages) == 0 || v.Messages[len(v.Messages)-1].Role != "assistant")) {
			v.Messages = append(v.Messages, ChatMessage{"assistant", cmp.Or(text, v.StreamingDraft)})
		}
		b.Status = "IDLE"
		v.ActiveTurnID, v.StreamingDraft, v.ActivityLabel = "", "", ""
	}
	if e.Kind == "turn.usage" || strings.HasPrefix(e.Kind, "turn.") && (p.Usage != nil || usage != (UsageSnapshot{})) {
		v.Usage = usage
	}
}
