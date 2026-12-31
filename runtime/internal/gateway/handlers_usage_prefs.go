package gateway

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/king-ly01/lyon-core/internal/seams"
	"github.com/king-ly01/lyon-core/pkg/redact"
)

func (s *PublicServer) loadPreferences(ctx context.Context, u string) (*seams.AccountPreferences, error) {
	current, err := s.repo.GetAccountPreferences(ctx, u)
	if !errors.Is(err, seams.ErrNotFound) {
		return current, err
	}
	path := filepath.Join(s.speech.dir, "preferences", sha256Hex([]byte(u))+".json")
	data, err := os.ReadFile(path)
	defaults := seams.DefaultAccountPreferences()
	if os.IsNotExist(err) {
		return &defaults, nil
	}
	if err != nil {
		return nil, err
	}
	legacy := seams.PreferenceArchive{AccountPreferences: defaults}
	if err := json.Unmarshal(data, &legacy); err != nil {
		return nil, err
	}
	return s.repo.SaveAccountPreferences(ctx, u, seams.PreferenceUpdate{Initial: &legacy})
}

type preferenceRequest seams.PreferenceUpdate

func (p *preferenceRequest) UnmarshalJSON(data []byte) error {
	// No field is nullable. Check before decoding null into an omitted CAS guard.
	dec := json.NewDecoder(bytes.NewReader(data))
	for {
		token, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil || token == nil {
			return seams.ErrInvalidPreferences
		}
	}
	dec = json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	return dec.Decode((*seams.PreferenceUpdate)(p))
}

func (s *PublicServer) handlePreferences(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	var req *seams.PreferenceUpdate
	if r.Method == http.MethodPut {
		if err := s.requireHumanOrigin(p); err != nil {
			mapError(w, r, err)
			return
		}
		var body preferenceRequest
		if decodeStrictJSON(r, &body, false) != nil {
			writeError(w, r, 400, "INVALID", "invalid preferences")
			return
		}
		req = (*seams.PreferenceUpdate)(&body)
		if req.RequestID != "" {
			id, err := uuid.Parse(req.RequestID)
			if err != nil || id.Version() != 7 {
				writeError(w, r, 400, "INVALID", "expected UUIDv7 request_id")
				return
			}
			req.RequestID = id.String()
			body, _ := json.Marshal(req)
			req.Digest = sha256Hex(body)
		}
	}
	if s.repo == nil {
		writeError(w, r, 503, "UNAVAILABLE", "preferences unavailable")
		return
	}
	state, err := s.loadPreferences(r.Context(), p.UserID)
	if err != nil {
		writeError(w, r, 500, "INTERNAL", "cannot read preferences")
		return
	}
	if req != nil {
		state, err = s.repo.SaveAccountPreferences(r.Context(), p.UserID, *req)
	}
	switch {
	case err == nil:
		writeJSON(w, 200, state)
	case errors.Is(err, seams.ErrConflict):
		writeError(w, r, 409, "CONFLICT", "request_id already used")
	case errors.Is(err, seams.ErrStaleRevision):
		writeJSON(w, 409, map[string]any{"code": "STALE_REVISION", "message": "sidebar revision conflict", "trace_id": traceIDFromContext(r.Context()), "preferences": state})
	case errors.Is(err, seams.ErrInvalidPreferences):
		writeError(w, r, 400, "INVALID", "invalid preferences")
	default:
		writeError(w, r, 500, "INTERNAL", "cannot save preferences")
	}
}

type usageGroup struct {
	Source      string `json:"source,omitempty"`
	BotID       string `json:"bot_id,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
	Tokens      int64  `json:"tokens"`
	Turns       int    `json:"turns"`
}
type usageDay struct {
	Date     string `json:"date"`
	You      int64  `json:"you_tokens"`
	Routines int64  `json:"routines_tokens"`
	Bot      int64  `json:"bot_tokens"`
	Total    int64  `json:"total_tokens"`
}
type accountUsage struct {
	Start    string        `json:"window_start"`
	End      string        `json:"window_end"`
	Total    int64         `json:"total_tokens"`
	Input    int64         `json:"input_tokens"`
	Output   int64         `json:"output_tokens"`
	Turns    int           `json:"turns"`
	BySource []usageGroup  `json:"by_source"`
	ByBot    []*usageGroup `json:"by_bot"`
	Daily    []usageDay    `json:"daily"`
}

type usageOrigin struct {
	Source   string `json:"source"`
	Origin   string `json:"origin"`
	Routine  string `json:"routine_id"`
	Schedule string `json:"schedule_id"`
	Sender   string `json:"sender_kind"`
}

func (o usageOrigin) source() string {
	if o.Routine != "" || o.Schedule != "" {
		return "routines"
	}
	switch strings.ToLower(cmp.Or(o.Source, o.Origin, o.Sender)) {
	case "scheduled", "schedule", "cron", "routine", "routines":
		return "routines"
	case "autonomous", "callback", "bot", "bot_message", "system", "swarm":
		return "bot"
	case "you", "user", "human", "human_origin":
		return "you"
	}
	return ""
}

type usageCounters struct {
	Input  int64 `json:"input_tokens"`
	Output int64 `json:"output_tokens"`
	In     int64 `json:"tokens_in"`
	Out    int64 `json:"tokens_out"`
	Total  int64 `json:"total_tokens"`
}

type turnSample struct {
	usageCounters
	source string
	date   string
}

func (s *PublicServer) threadSamples(ctx context.Context, th seams.Thread, start, now time.Time) (map[string]*turnSample, error) {
	samples := map[string]*turnSample{}
	pending := 0
	err := s.reverseEvents(ctx, th.ThreadID, th.LastEventSeq, func(e seams.ThreadEvent) bool {
		if e.CreatedAt.Before(start) && pending == 0 {
			return false
		}
		if e.TurnID == "" || e.CreatedAt.After(now) {
			return true
		}
		sample := samples[e.TurnID]
		if e.Kind == "turn.usage" && sample == nil && !e.CreatedAt.Before(start) {
			// Brain persists a nested cumulative meter. Older samples have flat counters.
			var m struct {
				usageOrigin
				usageCounters
				Usage    *usageCounters `json:"usage"`
				Metadata usageOrigin    `json:"metadata"`
			}
			if json.Unmarshal(e.Payload, &m) != nil {
				return true
			}
			if m.Usage != nil {
				m.usageCounters = *m.Usage
			}
			m.Input = cmp.Or(m.Input, m.In)
			m.Output = cmp.Or(m.Output, m.Out)
			m.Total = cmp.Or(m.Total, m.Input+m.Output)
			sample = &turnSample{m.usageCounters, cmp.Or(m.source(), m.Metadata.source()), e.CreatedAt.UTC().Format(time.DateOnly)}
			samples[e.TurnID] = sample
			if sample.source == "" {
				pending++
			}
		}
		// Reverse traversal: the oldest initiating message wins over later steering.
		if sample == nil {
			return true
		}
		previous := sample.source
		switch e.Kind {
		case "bot_message", "bot.message", "swarm_report":
			sample.source = "bot"
		case "user_message", "user.message", "turn.started", "turn.created":
			var meta struct {
				usageOrigin
				Content  string
				Metadata usageOrigin `json:"metadata"`
			}
			_ = json.Unmarshal(e.Payload, &meta)
			sample.source = cmp.Or(meta.source(), meta.Metadata.source())
			if sample.source == "" && strings.HasPrefix(meta.Content, "[From system:rt_") {
				sample.source = "routines"
			}
			if sample.source == "" && strings.HasPrefix(meta.Content, "[From bot:") {
				sample.source = "bot"
			}
			if sample.source == "" && (strings.HasPrefix(meta.Content, "[From human") || e.Kind == "user_message" || e.Kind == "user.message") {
				sample.source = "you"
			}
			sample.source = cmp.Or(sample.source, previous)
		}
		if previous == "" && sample.source != "" {
			pending--
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	for id, sample := range samples {
		if sample.source != "" {
			continue
		}
		t, err := s.repo.GetTurn(ctx, id)
		if err != nil && !errors.Is(err, seams.ErrNotFound) {
			return nil, err
		}
		var meta usageOrigin
		if t != nil && t.ThreadID == th.ThreadID {
			_ = json.Unmarshal(t.OptionsJSON, &meta)
		}
		sample.source = meta.source()
		if sample.source == "" && th.Kind == "SWARM_WORKER" {
			sample.source = "bot"
		}
		sample.source = cmp.Or(sample.source, "you")
	}
	return samples, nil
}

func (s *PublicServer) handleUsage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := principalFromContext(ctx)
	days, err := strconv.Atoi(cmp.Or(r.URL.Query().Get("days"), "7"))
	if err != nil {
		writeError(w, r, 400, "INVALID", "invalid days")
		return
	}
	days = min(30, max(1, days))
	now := time.Now().UTC()
	start := now.Truncate(24*time.Hour).AddDate(0, 0, 1-days)
	out := accountUsage{Start: start.Format(time.DateOnly), End: now.Format(time.DateOnly), Daily: make([]usageDay, days), BySource: []usageGroup{{Source: "you"}, {Source: "routines"}, {Source: "bot"}}, ByBot: []*usageGroup{}}
	daily := map[string]*usageDay{}
	for i := range out.Daily {
		d := &out.Daily[i]
		d.Date = start.AddDate(0, 0, i).Format(time.DateOnly)
		daily[d.Date] = d
	}
	bots, err := s.repo.ListBotsByUser(ctx, p.UserID, true)
	if err != nil {
		mapError(w, r, err)
		return
	}
	names := map[string]string{}
	owners := map[string]string{}
	for _, b := range bots {
		var profile struct {
			Name string `json:"display_name"`
		}
		_ = json.Unmarshal(b.ProfileJSON, &profile)
		names[b.BotID] = redact.Text(cmp.Or(profile.Name, b.Slug, b.BotID))
		owners[b.ThreadID] = b.BotID
		owners[b.MainThreadID] = b.BotID
	}
	sessions, err := s.repo.ListSessions(ctx, p.UserID)
	if err != nil {
		mapError(w, r, err)
		return
	}
	groups := map[string]*usageGroup{}
	seen := map[string]bool{}
	for _, session := range sessions {
		threads, err := s.repo.ListThreadsBySession(ctx, session.SessionID)
		if err != nil {
			mapError(w, r, err)
			return
		}
		for _, th := range threads {
			if th.UserID == p.UserID && th.OwnerBotID != "" {
				owners[th.ThreadID] = th.OwnerBotID
			}
		}
		for _, th := range threads {
			if th.UserID != p.UserID {
				continue
			}
			samples, err := s.threadSamples(ctx, th, start, now)
			if err != nil {
				mapError(w, r, err)
				return
			}
			bid := owners[th.ThreadID]
			if bid == "" && th.ParentThreadID != "" {
				bid = owners[th.ParentThreadID]
			}
			for id, m := range samples {
				if seen[id] {
					continue
				}
				seen[id] = true
				out.Input += m.Input
				out.Output += m.Output
				out.Total += m.Total
				out.Turns++
				d := daily[m.date]
				d.Total += m.Total
				switch m.source {
				case "routines":
					d.Routines += m.Total
				case "bot":
					d.Bot += m.Total
				default:
					d.You += m.Total
				}
				for i := range out.BySource {
					g := &out.BySource[i]
					if g.Source == m.source {
						g.Tokens += m.Total
						g.Turns++
					}
				}
				if bid != "" {
					if groups[bid] == nil {
						groups[bid] = &usageGroup{BotID: bid, DisplayName: cmp.Or(names[bid], bid)}
						out.ByBot = append(out.ByBot, groups[bid])
					}
					groups[bid].Tokens += m.Total
					groups[bid].Turns++
				}
			}
		}
	}
	slices.SortFunc(out.ByBot, func(a, b *usageGroup) int { return strings.Compare(a.BotID, b.BotID) })
	writeJSON(w, 200, out)
}
