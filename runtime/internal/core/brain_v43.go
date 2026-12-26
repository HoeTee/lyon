package core

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/king-ly01/lyon-core/internal/seams"
	"github.com/king-ly01/lyon-core/pkg/redact"
)

func (b *Brain) progress(ctx context.Context, turn *seams.Turn, status, summary string) {
	bot, err := b.Repo.GetBotByThread(ctx, turn.ThreadID)
	if err != nil || bot == nil {
		return
	}
	fields := map[string]any{"turn_id": turn.TurnID, "status": status, "summary": trimRunesHeadTail(redact.Text(summary), 200), "updated_at": time.Now().UTC()}
	data, _ := json.Marshal(fields)
	if _, err = b.Repo.UpdateBot(ctx, turn.UserID, bot.BotID, nil, data, nil); err != nil {
		return
	}
	fields["bot_id"], fields["thread_id"] = bot.BotID, turn.ThreadID
	data, _ = json.Marshal(fields)
	_, _ = b.Repo.AppendUserFeed(ctx, turn.UserID, "bot.progress", data)
	b.publishWake(ctx, seams.WakeFeedChannel(turn.UserID))
}

func (b *Brain) walkEvents(ctx context.Context, tid string, visit func(seams.ThreadEvent)) error {
	const page = 500
	var cursor int64
	for {
		events, err := b.Repo.ListThreadEvents(ctx, tid, cursor, true, page)
		if err != nil {
			return err
		}
		for _, ev := range events {
			visit(ev)
			cursor = ev.Seq
		}
		if len(events) < page {
			return nil
		}
	}
}

type turnMeter struct {
	delegated bool
	hopCount  int
	Usage     seams.ModelUsage `json:"usage"`
	Cost      int64            `json:"cost_micros"`
	Calls     int              `json:"calls"`
	Steered   bool             `json:"steered"`
	request   string
	cancelled bool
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
		b.progress(ctx, turn, "IDLE", "Cancelled")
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
		b.progress(ctx, turn, "FAILED", reason)
	}
}
