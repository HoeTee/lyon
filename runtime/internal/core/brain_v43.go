package core

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/king-ly01/lyon-core/internal/seams"
	"github.com/king-ly01/lyon-core/pkg/redact"
)

type botProgress = seams.BotProgress
type ProgressDetail = seams.ProgressDetail

func publicPreview(text string) string {
	for line := range strings.SplitSeq(redact.Text(text), "\n") {
		line = strings.Join(strings.Fields(line), " ")
		if strings.Trim(line, "#>*_-`~| ") == "" {
			continue
		}
		r := []rune(line)
		return string(r[:min(len(r), 200)])
	}
	return ""
}

func toolPhase(name string) string {
	switch name {
	case "bot_dispatch", "swarm_spawn":
		return "dispatching_peers"
	case "fs_write", "apply_patch", "write_file", "artifact_write":
		return "writing_file"
	case "web_search", "web_fetch", "fs_search", "fs_read", "fs_tree", "search":
		return "searching"
	}
	return "thinking"
}

func (b *Brain) modelPhase(ctx context.Context, t *seams.Turn, synthesis bool) string {
	ds, _ := b.Repo.ListBotDispatchesBySourceTurn(ctx, t.UserID, t.TurnID)
	for _, d := range ds {
		if !isTerminalDispatchStatus(d.Status) {
			return "waiting_peers"
		}
	}
	if synthesis || len(ds) > 0 {
		return "synthesizing"
	}
	return "thinking"
}

func (b *Brain) progress(ctx context.Context, t *seams.Turn, status, summary string) {
	b.setProgress(ctx, t, status, "", summary, false)
}

// Main and project threads share one bot projection and feed order.
func (b *Brain) lockProgress(botID string) func() {
	mu := &b.progressLocks[int(sha256.Sum256([]byte(botID))[0])%len(b.progressLocks)]
	mu.Lock()
	return mu.Unlock
}

func (b *Brain) setProgress(ctx context.Context, t *seams.Turn, status, action, summary string, claim bool) {
	b.updateProgress(ctx, t, progressUpdate{status: status, action: action, summary: summary, claim: claim})
}

type progressUpdate struct {
	status, action, summary string
	claim                   bool
	reply                   *seams.ThreadEvent
	detail                  *ProgressDetail
	synthesisSource         string
}

func (b *Brain) updateProgress(ctx context.Context, t *seams.Turn, update progressUpdate) {
	if t == nil || t.TurnID == "" {
		return
	}
	bot, err := b.Repo.GetBotByThread(ctx, t.ThreadID)
	if err != nil || bot == nil || bot.UserID != t.UserID {
		return
	}
	defer b.lockProgress(bot.BotID)()
	b.setProgressLocked(ctx, t, update)
}

func (b *Brain) setProgressLocked(ctx context.Context, t *seams.Turn, update progressUpdate) {
	status, claim := update.status, update.claim
	for range 3 {
		bot, err := b.Repo.GetBotByThread(ctx, t.ThreadID)
		if err != nil || bot == nil || bot.UserID != t.UserID {
			return
		}
		var old botProgress
		_ = json.Unmarshal(bot.ProgressJSON, &old)
		if status == "QUEUED" {
			if old.Status == "RUNNING" || old.Status == "WAITING" || old.Status == "PAUSED" || old.TurnID == t.TurnID {
				return
			}
			if _, err := b.Repo.GetActiveTurn(ctx, t.ThreadID); !errors.Is(err, seams.ErrNotFound) {
				return
			}
			if _, err := b.Repo.GetTurn(ctx, t.TurnID); !errors.Is(err, seams.ErrNotFound) {
				return
			}
		} else if claim {
			owner, err := b.Repo.GetActiveTurn(ctx, t.ThreadID)
			if err != nil || owner.TurnID != t.TurnID || owner.Status != "RUNNING" {
				return
			}
		}
		// The event append already advanced the durable bot cursor. Publish it even
		// when another thread owns the live status, without stealing that status.
		publicReply := update.reply != nil && update.reply.PublicReply()
		owns := claim || status == "QUEUED" || ((old.TurnID == "" || old.TurnID == t.TurnID) && (status != "RUNNING" || old.Status == "RUNNING"))
		if !owns && !publicReply {
			return
		}
		next := old
		if owns {
			next.TurnID, next.Status, next.Action = t.TurnID, status, ""
			next.ProgressDetail = nil
			// A batch callback can continue its source task under a new turn ID.
			continuation := claim && update.action == "synthesizing" && update.synthesisSource != "" && update.synthesisSource == old.TurnID
			if (old.TurnID != t.TurnID && !continuation) || status == "QUEUED" {
				next.Summary = ""
			}
			if status == "RUNNING" {
				phase := update.action
				next.ProgressDetail = update.detail
				if phase == "" && old.TurnID == t.TurnID {
					phase, next.ProgressDetail = old.Action, old.ProgressDetail
				}
				switch phase {
				case "thinking", "searching", "dispatching_peers", "waiting_peers", "writing_file", "synthesizing":
					next.Action = phase
				default:
					return
				}
				if phase == "synthesizing" {
					next.ProgressDetail = &ProgressDetail{Operation: "synthesize"}
				}
			}
			if preview := publicPreview(update.summary); preview != "" {
				next.Summary = preview
			}
		}
		if old.ProgressDetail != nil && next.ProgressDetail != nil && *old.ProgressDetail == *next.ProgressDetail {
			next.ProgressDetail = old.ProgressDetail
		}
		if old == next && !publicReply {
			return
		}
		next.UpdatedAt = time.Now().UTC()
		if next.UpdatedAt.UnixMilli() <= old.UpdatedAt.UnixMilli() {
			next.UpdatedAt = old.UpdatedAt.Add(time.Millisecond)
		}
		data, _ := json.Marshal(next)
		if _, err = b.Repo.UpdateBot(ctx, t.UserID, bot.BotID, nil, data, nil, seams.BotPatch{ExpectedProgress: bot.ProgressJSON}); errors.Is(err, seams.ErrConflict) {
			continue
		} else if err != nil {
			return
		}
		data, _ = json.Marshal(struct {
			botProgress
			BotID    string `json:"bot_id"`
			ThreadID string `json:"thread_id"`
		}{next, bot.BotID, t.ThreadID})
		_, _ = b.Repo.AppendUserFeed(ctx, t.UserID, "bot.progress", data)
		b.publishWake(ctx, seams.WakeFeedChannel(t.UserID))
		return
	}
}

func (b *Brain) walkEvents(ctx context.Context, tid string, visit func(seams.ThreadEvent)) error {
	return b.walkEventsAfter(ctx, tid, 0, func(ev seams.ThreadEvent) error {
		visit(ev)
		return nil
	})
}

func (b *Brain) walkEventsAfter(ctx context.Context, tid string, cursor int64, visit func(seams.ThreadEvent) error) error {
	const page = 500
	for {
		events, err := b.Repo.ListThreadEvents(ctx, tid, cursor, true, page)
		if err != nil {
			return err
		}
		for _, ev := range events {
			if ev.Seq <= cursor {
				return errors.New("committed event cursor did not advance")
			}
			if err := visit(ev); err != nil {
				return err
			}
			cursor = ev.Seq
		}
		if len(events) < page {
			return nil
		}
	}
}

type turnMeter struct {
	synthesis       bool
	synthesisSource string
	delegated       bool
	hopCount        int
	Usage           seams.ModelUsage `json:"usage"`
	Cost            int64            `json:"cost_micros"`
	Calls           int              `json:"calls"`
	Steered         bool             `json:"steered"`
	request         string
	cancelled       bool
}

// A parked turn can resume on a different node. Recover the last cumulative
// sample, not a sum of cumulative samples or the volatile delta stream.
func (b *Brain) loadMeter(ctx context.Context, t *seams.Turn) (turnMeter, error) {
	var m turnMeter
	var public bool
	err := b.walkEvents(ctx, t.ThreadID, func(ev seams.ThreadEvent) {
		if ev.TurnID != t.TurnID {
			return
		}
		switch ev.Kind {
		case "turn.usage":
			_ = json.Unmarshal(ev.Payload, &m)
		case "turn.cancelled":
			m.cancelled = true
		case "bot_message":
			var p ThreadEventPayload
			_ = json.Unmarshal(ev.Payload, &p)
			m.hopCount = max(m.hopCount, p.HopCount)
			if p.Subtype == "batch" {
				m.synthesis, m.synthesisSource = true, p.SourceTurnID
			}
			public = public || p.Subtype == "batch"
			m.delegated = !public
		case "user_message":
			public = true
			m.delegated = false
			msg, _ := eventToChatMessage(ev)
			m.request = msg.Content
		}
	})
	return m, err
}

func addUsage(a, b seams.ModelUsage) seams.ModelUsage {
	if b.TotalTokens == 0 {
		b.TotalTokens = b.TokensIn + b.TokensOut
	}
	a.TokensIn += b.TokensIn
	a.TokensOut += b.TokensOut
	a.CachedTokens += b.CachedTokens
	a.ReasoningTokens += b.ReasoningTokens
	a.TotalTokens += b.TotalTokens
	return a
}
func (b *Brain) usageDelta(ctx context.Context, t *seams.Turn, u seams.ModelUsage) {
	if b.Cache == nil {
		return
	}
	payload, _ := json.Marshal(struct {
		TurnID string `json:"turn_id"`
		Kind   string `json:"kind"`
		seams.ModelUsage
	}{t.TurnID, "turn.usage", u})
	_, _ = b.Cache.AppendDeltaStream(ctx, t.ThreadID, payload)
}

var commandRequest = regexp.MustCompile("(?i)^(?:(?:please|can you|could you) +)*(?:(?:run|execute|invoke) +(?:.+)|(?:执行|运行|请运行|请执行).+|(?:go test|go vet|npm test|pytest|git status|cargo test)\\b)")
var shellClaim = regexp.MustCompile("(?i)(?:\\b(?:ran|executed|running|passed|succeeded|completed|exit code|output|done|executing|run now)\\b|```(?:bash|sh|shell|console)|(?:^|\\n)\\$ |已执行|已运行|执行完|通过|输出)")

func narratedShell(request, answer string) bool {
	if strings.HasPrefix(request, "[From ") {
		_, request, _ = strings.Cut(request, "\n")
	}
	return commandRequest.MatchString(strings.TrimSpace(request)) && shellClaim.MatchString(answer)
}

func (b *Brain) cancelTurn(ctx context.Context, guard *seams.LeaseGuard, tid, id string) error {
	turn, err := b.Repo.GetTurn(ctx, id)
	if err != nil {
		return err
	}
	if turn.ThreadID != tid {
		return seams.ErrForbidden
	}
	if turn.Terminal() && turn.Status != "CANCELLED" {
		return nil
	}
	if turn.Status != "CANCELLED" {
		turn, err = b.Repo.IncrementTurnSerialAndCancel(ctx, guard, tid, id)
		if err != nil {
			return err
		}
	}
	if turn.Status != "CANCELLED" {
		return nil
	}
	meter, err := b.loadMeter(ctx, turn)
	if err != nil || meter.cancelled {
		return err
	}
	data, _ := json.Marshal(map[string]any{"revision": turn.Revision, "usage": meter.Usage})
	_, err = b.Repo.AppendThreadEvent(ctx, guard, seams.ThreadEvent{ThreadID: tid, TurnID: id, UserID: turn.UserID, Kind: "turn.cancelled", Status: "COMMITTED", Payload: data})
	if err == nil {
		b.publishWake(ctx, seams.WakeThreadChannel(tid))
		b.progress(ctx, turn, "IDLE", "")
	}
	return err
}

func (b *Brain) recordFailure(ctx context.Context, guard *seams.LeaseGuard, turn *seams.Turn, reason, code string) {
	meter, _ := b.loadMeter(ctx, turn)
	fields := map[string]any{"revision": turn.Revision, "reason": reason, "usage": meter.Usage}
	if code != "" {
		fields["code"] = code
	}
	data, _ := json.Marshal(fields)
	if _, err := b.Repo.AppendThreadEvent(ctx, guard, seams.ThreadEvent{ThreadID: turn.ThreadID, UserID: turn.UserID, TurnID: turn.TurnID, Kind: "turn.failed", Status: "COMMITTED", Payload: data}); err == nil {
		b.publishWake(ctx, seams.WakeThreadChannel(turn.ThreadID))
		b.progress(ctx, turn, "FAILED", "")
	}
}
