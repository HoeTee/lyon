package core

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/king-ly01/lyon-core/internal/middleware"
	"github.com/king-ly01/lyon-core/internal/seams"
	"github.com/king-ly01/lyon-core/pkg/redact"
)

type historyFilter struct {
	source, query, slug, bot, thread string
	before                           int64
	limit                            int
}

func (b *Brain) historyThreads(ctx context.Context, req *middleware.ToolReq, f historyFilter) ([]seams.Thread, error) {
	uid := req.UserID
	if f.slug == "" && f.bot == "" {
		th, err := b.Repo.GetThread(ctx, cmp.Or(f.thread, req.ThreadID))
		if err != nil {
			return nil, err
		}
		if th.UserID != uid {
			return nil, seams.ErrForbidden
		}
		return []seams.Thread{*th}, nil
	}
	var bots []seams.Bot
	if f.slug == "*" {
		var err error
		bots, err = b.Repo.ListBotsByUser(ctx, uid, true)
		if err != nil {
			return nil, err
		}
	} else {
		var bot *seams.Bot
		var err error
		if f.bot != "" {
			bot, err = b.Repo.GetBot(ctx, uid, f.bot)
		} else {
			bot, err = b.resolveBot(ctx, req, f.slug, false)
		}
		if err != nil {
			return nil, err
		}
		bots = []seams.Bot{*bot}
	}
	// Project threads can belong to a different session than the Bot's main thread.
	allowed := map[string]bool{}
	main := map[string]string{}
	for _, bt := range bots {
		if bt.UserID == uid && bt.LifecycleStatus == "ACTIVE" {
			allowed[bt.BotID] = true
			main[bt.ThreadID] = bt.BotID
			main[bt.MainThreadID] = bt.BotID
		}
	}
	sessions, err := b.Repo.ListSessions(ctx, uid)
	if err != nil {
		return nil, err
	}
	var targets []seams.Thread
	for _, session := range sessions {
		if session.UserID != uid {
			continue
		}
		threads, err := b.Repo.ListThreadsBySession(ctx, session.SessionID)
		if err != nil {
			return nil, err
		}
		for _, th := range threads {
			if th.UserID != uid || f.thread != "" && th.ThreadID != f.thread {
				continue
			}
			if id := main[th.ThreadID]; id != "" {
				th.OwnerBotID = id
			} else if !allowed[th.OwnerBotID] || th.Kind != "BOT_PROJECT" {
				continue
			}
			targets = append(targets, th)
		}
	}
	if len(targets) == 0 {
		return nil, seams.ErrNotFound
	}
	return targets, nil
}

type historyHit struct {
	at         time.Time
	Source     string `json:"source"`
	ThreadID   string `json:"thread_id"`
	BotID      string `json:"bot_id,omitempty"`
	Seq        int64  `json:"seq,omitempty"`
	Role       string `json:"role,omitempty"`
	Content    string `json:"content,omitempty"`
	ArtifactID string `json:"artifact_id,omitempty"`
	*voiceHit
}

type voiceHit struct {
	CallID             string                     `json:"call_id"`
	StartedAt          time.Time                  `json:"started_at"`
	EndedAt            *time.Time                 `json:"ended_at"`
	Timezone           string                     `json:"timezone"`
	Title              string                     `json:"title"`
	Summary            string                     `json:"summary,omitempty"`
	Utterances         []seams.VoiceCallUtterance `json:"utterances"`
	TotalUtterances    int                        `json:"total_utterances"`
	ReturnedUtterances int                        `json:"returned_utterances"`
	Truncated          bool                       `json:"truncated"`
}

func compareHit(a, b historyHit) int {
	return cmp.Or(a.at.Compare(b.at), strings.Compare(a.ThreadID, b.ThreadID), cmp.Compare(a.Seq, b.Seq))
}

func (b *Brain) readHistory(ctx context.Context, req *middleware.ToolReq, f historyFilter) (*middleware.ToolResp, error) {
	if f.source != "voice" && f.source != "all" && f.source != "conversation" || f.before < 0 || f.slug != "" && f.bot != "" {
		return invalidBrainArgs("invalid history source, cursor or target")
	}
	targets, err := b.historyThreads(ctx, req, f)
	if err != nil {
		return nil, err
	}
	hits := make([]historyHit, 0, f.limit+1)
	// Merge independent thread timelines without retaining an unbounded match set.
	add := func(h historyHit) {
		i, _ := slices.BinarySearchFunc(hits, h, compareHit)
		hits = slices.Insert(hits, i, h)
		if len(hits) > f.limit {
			hits = slices.Delete(hits, 0, 1)
		}
	}
	matches := func(text string) bool { return f.query == "" || strings.Contains(strings.ToLower(text), f.query) }
	for _, th := range targets {
		if f.source != "voice" {
			err = b.walkEvents(ctx, th.ThreadID, func(ev seams.ThreadEvent) {
				if ev.UserID != req.UserID || f.before > 0 && ev.Seq >= f.before {
					return
				}
				switch ev.Kind {
				case "assistant_message", "user_message", "bot_message", "user.message", "assistant.message":
				case "tool_result":
					if f.before == 0 && f.query == "" {
						return
					}
				default:
					return
				}
				var p ThreadEventPayload
				if json.Unmarshal(ev.Payload, &p) != nil || p.Private || p.Content == "" || !matches(p.Content) {
					return
				}
				role := p.Role
				if role == "" {
					role = "user"
				}
				if ev.Kind == "assistant_message" || ev.Kind == "assistant.message" {
					role = "assistant"
				} else if ev.Kind == "tool_result" {
					role = "tool"
				}
				add(historyHit{at: ev.CreatedAt, Source: "conversation", ThreadID: th.ThreadID, BotID: th.OwnerBotID, Seq: ev.Seq, Role: role, Content: p.Content, ArtifactID: p.ArtifactID})
			})
			if err != nil {
				return nil, err
			}
		}
		if f.source != "conversation" {
			calls, err := b.Repo.ListVoiceCalls(ctx, req.UserID, th.ThreadID)
			if err != nil {
				return nil, err
			}
			for _, c := range calls {
				v := &voiceHit{CallID: c.CallID, StartedAt: c.StartedAt, EndedAt: c.EndedAt, Timezone: cmp.Or(c.Timezone, c.StartedAt.Format("-07:00")), Title: redact.Text(c.Title), Summary: historyExcerpt(redact.Text(c.Summary), f.query)}
				v.TotalUtterances = len(c.Utterances)
				for _, u := range c.Utterances {
					if (u.Role == "user" || u.Role == "assistant") && matches(u.Text) {
						if len(v.Utterances) == 16 {
							v.Truncated = true
							break
						}
						u.Text = historyExcerpt(redact.Text(u.Text), f.query)
						v.Utterances = append(v.Utterances, u)
					}
				}
				v.ReturnedUtterances = len(v.Utterances)
				if len(v.Utterances) > 0 || matches(c.Title) || matches(c.Summary) {
					add(historyHit{at: c.StartedAt, Source: "voice", ThreadID: th.ThreadID, BotID: c.BotID, voiceHit: v})
				}
			}
		}
	}
	for i := range hits {
		hits[i].Content = redact.Text(hits[i].Content)
	}
	return brainResult(hits, nil)
}

func historyExcerpt(text, q string) string {
	const size = 512
	runes := []rune(text)
	if len(runes) <= size {
		return text
	}
	lower := strings.ToLower(text)
	start := 0
	if i := strings.Index(lower, q); i >= 0 {
		start = max(0, len([]rune(lower[:i]))-100)
	}
	return string(runes[start:min(start+size, len(runes))])
}
