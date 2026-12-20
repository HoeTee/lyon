package gateway

import (
	"cmp"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/king-ly01/lyon-core/internal/seams"
	"github.com/king-ly01/lyon-core/pkg/redact"
)

type historyMessage struct {
	Seq     int64  `json:"seq"`
	Role    string `json:"role"`
	Content string `json:"content"`
}

func transcriptMessage(e seams.ThreadEvent) (historyMessage, bool) {
	var m struct{ Role, Text, Content string }
	if json.Unmarshal(e.Payload, &m) != nil {
		return historyMessage{}, false
	}
	role := strings.TrimSuffix(strings.ReplaceAll(e.Kind, ".", "_"), "_message")
	switch e.Kind {
	case "user_message", "user.message", "assistant_message", "assistant.message", "bot_message", "bot.message":
	default:
		return historyMessage{}, false
	}
	if m.Role != "" && m.Role != "user" && m.Role != "assistant" && m.Role != "bot" {
		return historyMessage{}, false
	}
	text := cmp.Or(m.Content, m.Text)
	if text == "" {
		return historyMessage{}, false
	}
	return historyMessage{Seq: e.Seq, Role: role, Content: redact.Text(text)}, true
}

func (s *PublicServer) handleHistory(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := principalFromContext(ctx)
	tid := r.PathValue("tid")
	if bid := r.PathValue("bid"); bid != "" {
		b, err := s.repo.GetBot(ctx, p.UserID, bid)
		if err != nil {
			mapError(w, r, err)
			return
		}
		tid = cmp.Or(b.MainThreadID, b.ThreadID)
	}
	th, err := s.getAuthorizedThread(ctx, p, tid)
	if err != nil {
		mapError(w, r, err)
		return
	}
	q := r.URL.Query()
	limit, err := strconv.Atoi(cmp.Or(q.Get("limit"), "50"))
	before, bErr := strconv.ParseInt(cmp.Or(q.Get("before_seq"), "0"), 10, 64)
	if err != nil || bErr != nil || limit < 1 || before < 0 {
		writeError(w, r, 400, "INVALID", "invalid history bounds")
		return
	}
	limit = min(limit, 200)
	end := th.LastEventSeq
	if before > 0 {
		end = min(end, before-1)
	}
	items := make([]historyMessage, 0, limit+1)
	// Repository reads forward; walk disjoint sequence windows from the requested end.
	for end > 0 && len(items) <= limit {
		start := max(0, end-256)
		events, err := s.repo.ListThreadEvents(ctx, tid, start, true, int(end-start))
		if err != nil {
			mapError(w, r, err)
			return
		}
		for _, e := range slices.Backward(events) {
			if e.Seq > end {
				continue
			}
			if m, ok := transcriptMessage(e); ok {
				items = append(items, m)
				if len(items) > limit {
					break
				}
			}
		}
		end = start
	}
	var next int64
	if len(items) > limit {
		items = items[:limit]
		next = items[limit-1].Seq
	}
	slices.Reverse(items)
	writeJSON(w, 200, map[string]any{"thread_id": tid, "items": items, "next_before_seq": next})
}
