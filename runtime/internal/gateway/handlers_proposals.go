package gateway

import (
	"cmp"
	"context"
	"encoding/json"

	"github.com/king-ly01/lyon-core/internal/seams"
)

type inboxResolution struct {
	item                    seams.UserInboxItem
	interactionID, decision string
	control                 seams.ControlInboxItem
	bot                     *seams.Bot
	thread                  seams.Thread
	routine                 *seams.Routine
}

func (s *PublicServer) prepareProposal(ctx context.Context, res *inboxResolution) error {
	item := res.item
	th, err := s.repo.GetThread(ctx, item.ThreadID)
	if err != nil {
		return err
	}
	if th.UserID != item.UserID || th.SessionID != item.SessionID {
		return seams.ErrForbidden
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(item.PayloadJSON, &fields) != nil {
		return invalid("invalid proposal")
	}
	payload := item.PayloadJSON
	for _, key := range []string{"proposal", "bot", "routine", "args"} {
		if fields[key] != nil {
			payload = fields[key]
			break
		}
	}
	if item.Kind == "BOT_CREATE_PROPOSAL" {
		var req createBotReq
		if json.Unmarshal(payload, &req) != nil {
			return invalid("invalid bot proposal")
		}
		bot, thread, err := s.prepareBot(ctx, item.UserID, item.SessionID, req)
		if err != nil {
			return err
		}
		res.bot, res.thread = &bot, thread
		return nil
	}
	var req struct {
		scheduleReq
		BotID string `json:"bot_id"`
	}
	if json.Unmarshal(payload, &req) != nil {
		return invalid("invalid routine proposal")
	}
	bot, err := s.repo.GetBot(ctx, item.UserID, cmp.Or(req.BotID, item.BotID, th.OwnerBotID))
	if err != nil {
		return err
	}
	if bot.LifecycleStatus != "ACTIVE" {
		return seams.ErrConflict
	}
	rt := newRoutine(item.UserID, bot.BotID)
	if err := req.apply(&rt); err != nil {
		return err
	}
	res.routine = &rt
	return nil
}

func (res inboxResolution) events() []seams.SessionFeedEvent {
	var events []seams.SessionFeedEvent
	add := func(kind string, data any) {
		raw, _ := json.Marshal(data)
		events = append(events, seams.SessionFeedEvent{Kind: kind, Payload: raw})
	}
	if res.bot != nil {
		add("bot.created", botEvent(*res.bot))
	}
	if rt := res.routine; rt != nil {
		add("schedule.updated", map[string]any{"routine_id": rt.RoutineID, "bot_id": rt.BotID, "enabled": rt.Enabled})
	}
	it := res.item
	add("inbox.resolved", map[string]any{"item_id": it.ItemID, "item_kind": it.Kind, "thread_id": it.ThreadID, "resolved_by": it.UserID, "decision": res.decision})
	return events
}

func (s *PublicServer) commitResolution(ctx context.Context, res inboxResolution) error {
	if err := s.repo.CommitResolution(ctx, seams.InboxResolution{Item: res.item, InteractionID: res.interactionID, Control: res.control, Bot: res.bot, Thread: res.thread, Routine: res.routine, Events: res.events()}); err != nil {
		return err
	}
	s.publishWake(ctx, seams.WakeFeedChannel(res.item.UserID))
	return nil
}
