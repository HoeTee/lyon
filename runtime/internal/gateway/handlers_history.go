package gateway

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/king-ly01/lyon-core/internal/seams"
	"github.com/king-ly01/lyon-core/pkg/redact"
	"github.com/king-ly01/lyon-sdk/pointcontext"
)

type historyMessage struct {
	RequestID string           `json:"request_id,omitempty"`
	MessageID string           `json:"message_id,omitempty"`
	ReplyTo   *seams.ReplyTo   `json:"reply_to,omitempty"`
	Reactions []seams.Reaction `json:"reactions,omitempty"`
	*PeerMarker
	TurnID    string         `json:"turn_id,omitempty"`
	CreatedAt *time.Time     `json:"created_at,omitempty"`
	Artifacts []artifactCard `json:"artifacts,omitempty"`
	Seq       int64          `json:"seq"`
	Role      string         `json:"role"`
	Content   string         `json:"content"`
}

type PeerMarker struct {
	Kind            string `json:"kind"`
	PeerBotID       string `json:"peer_bot_id"`
	PeerSlug        string `json:"peer_slug"`
	PeerDisplayName string `json:"peer_display_name"`
	DeliveryID      string `json:"delivery_id"`
}

// History and live replay use the same allowlist. A legacy envelope is never
// an identity source, even when it appears to name a real account bot.
func publicRelay(e seams.ThreadEvent) (*historyMessage, bool) {
	kind := strings.ReplaceAll(e.Kind, ".", "_")
	var meta struct {
		Private bool   `json:"private"`
		Subtype string `json:"subtype"`
		Name    string `json:"name"`
	}
	_ = json.Unmarshal(e.Payload, &meta)
	if meta.Private {
		return nil, true
	}
	var p PeerMarker
	switch kind {
	case "bot_message":
		if meta.Subtype != "" {
			return nil, true
		}
		p.Kind = "message_from_bot"
	case "message_from_bot", "message_to_bot":
		if json.Unmarshal(e.Payload, &p) != nil || p.PeerBotID == "" || p.DeliveryID == "" {
			return nil, true
		}
		p.Kind = kind
		p.PeerSlug = redact.Text(p.PeerSlug)
		p.PeerDisplayName = redact.Text(p.PeerDisplayName)
	case "tool_result", "tool_completed", "tool_finished":
		return nil, meta.Name == "bot_dispatch"
	default:
		return nil, false
	}
	return &historyMessage{PeerMarker: &p, TurnID: e.TurnID, Seq: e.Seq, Role: "bot", CreatedAt: &e.CreatedAt}, true
}

type artifactCard struct {
	PointContext *pointcontext.PointContext `json:"point_context,omitempty"`
	ID           string                     `json:"artifact_id"`
	Filename     string                     `json:"filename"`
	MIME         string                     `json:"mime_type"`
	Size         int64                      `json:"size_bytes"`
	Kind         string                     `json:"kind"`
}

type threadArtifactItem struct {
	artifactCard
	Origin    string    `json:"origin"`
	TurnID    string    `json:"turn_id"`
	Seq       int64     `json:"seq"`
	CreatedAt time.Time `json:"created_at"`
}

func (a artifactCard) classify() string {
	switch strings.SplitN(strings.ToLower(a.MIME), "/", 2)[0] {
	case "image", "video", "audio":
		return "media"
	}
	switch strings.ToLower(path.Ext(a.Filename)) {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif", ".mp4", ".webm", ".mov", ".mp3", ".wav", ".ogg", ".m4a":
		return "media"
	}
	return "files"
}

type artifactPayload struct {
	artifactCard
	Artifacts   []artifactCard `json:"artifacts"`
	Attachments []string       `json:"attachment_artifact_ids"`
}

func (s *PublicServer) transcriptMessage(ctx context.Context, th *seams.Thread, e seams.ThreadEvent) (historyMessage, bool) {
	if e.ThreadID != th.ThreadID || e.UserID != "" && e.UserID != th.UserID {
		return historyMessage{}, false
	}
	if marker, relay := publicRelay(e); relay {
		if marker == nil {
			return historyMessage{}, false
		}
		return *marker, true
	}
	kind := strings.ReplaceAll(e.Kind, ".", "_")
	role := strings.TrimSuffix(kind, "_message")
	switch kind {
	case "user_message", "assistant_message":
	case "tool_result", "tool_completed", "tool_finished":
		role = "tool"
	default:
		return historyMessage{}, false
	}
	var m struct {
		RequestID               string         `json:"request_id"`
		ReplyTo                 *seams.ReplyTo `json:"reply_to"`
		Role, Text              string
		Content, Result, Output json.RawMessage
		artifactPayload
	}
	if json.Unmarshal(e.Payload, &m) != nil || (role != "tool" && m.Role != "" && m.Role != "user" && m.Role != "assistant" && m.Role != "bot") {
		return historyMessage{}, false
	}
	msg := historyMessage{Seq: e.Seq, Role: role, TurnID: e.TurnID}
	if !e.CreatedAt.IsZero() {
		msg.CreatedAt = &e.CreatedAt
	}
	if role != "tool" {
		msg.RequestID = s.originalRequestID(ctx, e, m.RequestID)
		msg.MessageID = strconv.FormatInt(e.Seq, 10)
		msg.ReplyTo = m.ReplyTo
		var content string
		_ = json.Unmarshal(m.Content, &content)
		msg.Content = redact.Text(cmp.Or(content, m.Text))
	}
	seen := map[string]bool{}
	add := func(a artifactCard) {
		if a.ID == "" || seen[a.ID] {
			return
		}
		seen[a.ID] = true
		// Event payloads (including tool output) cannot supply observations.
		a.PointContext = nil
		if stored, err := s.repo.GetArtifact(ctx, th.UserID, a.ID); err == nil && stored != nil {
			if stored.UserID != th.UserID || stored.ArtifactID != a.ID || stored.SessionID != "" && stored.SessionID != th.SessionID {
				return
			}
			if stored.SessionID != "" {
				a.PointContext = stored.PointContext
			}
			a.Filename = cmp.Or(a.Filename, stored.Filename)
			a.MIME = cmp.Or(a.MIME, stored.MimeType)
			a.Size = cmp.Or(a.Size, stored.SizeBytes)
		} else if role == "user" {
			return
		}
		a.Filename = redact.Text(a.Filename)
		a.Kind = a.classify()
		msg.Artifacts = append(msg.Artifacts, a)
	}
	collect := func(p artifactPayload) {
		for _, a := range p.Artifacts {
			add(a)
		}
		add(p.artifactCard)
		for _, id := range p.Attachments {
			add(artifactCard{ID: id})
		}
	}
	collect(m.artifactPayload)
	if role == "tool" {
		// Tool results commonly contain a JSON object encoded as a content string.
		for _, raw := range []json.RawMessage{m.Content, m.Result, m.Output} {
			var text string
			if json.Unmarshal(raw, &text) == nil {
				raw = []byte(text)
			}
			var p artifactPayload
			if json.Unmarshal(raw, &p) == nil {
				collect(p)
			}
		}
	}
	return msg, msg.Content != "" || len(msg.Artifacts) != 0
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
	if th.UserID != p.UserID {
		mapError(w, r, seams.ErrNotFound)
		return
	}
	s.historyPage(w, r, th, false)
}

func (s *PublicServer) handleThreadArtifacts(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	th, err := s.repo.GetThread(r.Context(), r.PathValue("tid"))
	if err != nil {
		mapError(w, r, err)
		return
	}
	if th.UserID != p.UserID {
		mapError(w, r, seams.ErrNotFound)
		return
	}
	s.historyPage(w, r, th, true)
}

func (s *PublicServer) historyPage(w http.ResponseWriter, r *http.Request, th *seams.Thread, library bool) {
	q := r.URL.Query()
	kind, search := cmp.Or(q.Get("kind"), "all"), strings.ToLower(q.Get("q"))
	if library && kind != "all" && kind != "media" && kind != "files" {
		writeError(w, r, 400, "INVALID", "invalid artifact kind")
		return
	}
	limit, err := strconv.Atoi(cmp.Or(q.Get("limit"), "50"))
	before, bErr := strconv.ParseInt(cmp.Or(q.Get("before_seq"), "0"), 10, 64)
	if err != nil || bErr != nil || limit < 1 || before < 0 {
		writeError(w, r, 400, "INVALID", "invalid history bounds")
		return
	}
	limit = min(limit, 200)
	if !library {
		items, err := s.recentMessages(r.Context(), th, before, limit+1)
		if err != nil {
			mapError(w, r, err)
			return
		}
		var next int64
		if len(items) > limit {
			items = items[1:]
			next = items[0].Seq
		}
		writeJSON(w, 200, map[string]any{"thread_id": th.ThreadID, "items": items, "next_before_seq": next})
		return
	}
	end := th.LastEventSeq
	cards := []threadArtifactItem{}
	seen := map[string]bool{}
	more := false
	err = s.reverseEvents(r.Context(), th.ThreadID, end, func(e seams.ThreadEvent) bool {
		m, ok := s.transcriptMessage(r.Context(), th, e)
		if !ok {
			return true
		}
		for _, a := range m.Artifacts {
			if seen[a.ID] {
				continue
			}
			seen[a.ID] = true
			if before > 0 && e.Seq >= before || kind != "all" && a.Kind != kind || !strings.Contains(strings.ToLower(a.Filename), search) {
				continue
			}
			if len(cards) >= limit && cards[len(cards)-1].Seq != e.Seq {
				more = true
				return false
			}
			cards = append(cards, threadArtifactItem{a, m.Role, e.TurnID, e.Seq, e.CreatedAt})
		}
		return true
	})
	if err != nil {
		mapError(w, r, err)
		return
	}
	page := map[string]any{"thread_id": th.ThreadID, "items": cards, "has_more": more}
	if more {
		page["next_before_seq"] = cards[len(cards)-1].Seq
	}
	writeJSON(w, 200, page)
}

// Scan from the head even for older pages: reactions can postdate the page boundary.
func (s *PublicServer) recentMessages(ctx context.Context, th *seams.Thread, before int64, limit int) ([]historyMessage, error) {
	items := make([]historyMessage, 0, limit)
	seen := map[[3]string]bool{}
	active := map[string][]seams.Reaction{}
	err := s.reverseEvents(ctx, th.ThreadID, th.LastEventSeq, func(e seams.ThreadEvent) bool {
		if e.Kind == "message.reaction" {
			var r seams.Reaction
			if json.Unmarshal(e.Payload, &r) == nil {
				key := [3]string{r.MessageID, r.UserID, r.Emoji}
				if !seen[key] && r.Active {
					active[r.MessageID] = append(active[r.MessageID], r)
				}
				seen[key] = true
			}
			return true
		}
		if before > 0 && e.Seq >= before {
			return true
		}
		if m, ok := s.transcriptMessage(ctx, th, e); ok {
			m.Reactions = active[m.MessageID]
			items = append(items, m)
		}
		return len(items) < limit
	})
	slices.Reverse(items)
	return items, err
}

// Repository reads forward; walk disjoint sequence windows from the requested end.
func (s *PublicServer) reverseEvents(ctx context.Context, tid string, end int64, visit func(seams.ThreadEvent) bool) error {
	for end > 0 {
		start := max(0, end-256)
		events, err := s.repo.ListThreadEvents(ctx, tid, start, true, int(end-start))
		if err != nil {
			return err
		}
		for _, e := range slices.Backward(events) {
			if e.Seq <= end && !visit(e) {
				return nil
			}
		}
		end = start
	}
	return nil
}
