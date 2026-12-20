package core

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/king-ly01/lyon-core/internal/seams"
	"github.com/king-ly01/lyon-core/pkg/redact"
)

func (b *Brain) recordBotDispatch(ctx context.Context, userID, senderBotID, sourceTurnID, targetBotID, requestID string) {
	if userID == "" || senderBotID == "" || sourceTurnID == "" || targetBotID == "" || senderBotID == targetBotID {
		return
	}
	_, _ = b.Repo.CreateBotDispatch(ctx, seams.BotDispatch{
		DispatchID:   "dsp_" + uuid.NewString()[:12],
		UserID:       userID,
		SenderBotID:  senderBotID,
		SourceTurnID: sourceTurnID,
		TargetBotID:  targetBotID,
		RequestID:    requestID,
		Status:       "QUEUED",
	})
}

func isTerminalDispatchStatus(st string) bool {
	switch strings.ToUpper(strings.TrimSpace(st)) {
	case "SUCCEEDED", "FAILED", "CANCELLED", "CANCELED", "COMPLETED":
		return true
	default:
		return false
	}
}

// finalizeBotDispatches closes the Grok Bot multi-bot loop:
// 1. If the finished bot was executing one or more dispatched tasks, mark them terminal with their ResultSummary.
// 2. For each affected sourceTurnID (plus this turn itself in case peers finished before the sender's turn ended),
//    if ALL peer dispatches from that sourceTurnID are now terminal and the sender turn has finished dispatching,
//    automatically wake the sender's exact thread ONCE with a consolidated batch report for final synthesis.
func (b *Brain) finalizeBotDispatches(ctx context.Context, lt seams.LeasedThread, th *seams.Thread, bot *seams.Bot, turnID, status, summary string) {
	if th != nil && th.Kind == "SWARM_WORKER" {
		return
	}
	botID := ""
	if bot != nil {
		botID = bot.BotID
	} else if th != nil && th.OwnerBotID != "" {
		botID = th.OwnerBotID
	} else {
		if bt, err := b.Repo.GetBotByThread(ctx, lt.ThreadID); err == nil && bt != nil {
			botID = bt.BotID
		}
	}

	seenSources := map[string]bool{}
	if botID != "" {
		pending, err := b.Repo.ListBotDispatchesByTarget(ctx, lt.UserID, botID)
		if err == nil {
			cleanSummary := trimRunesHeadTail(redact.Text(strings.TrimSpace(summary)), 4000)
			for _, d := range pending {
				d.TargetTurnID = turnID
				d.Status = status
				d.ResultSummary = cleanSummary
				if err := b.Repo.UpdateBotDispatch(ctx, d); err == nil && d.SourceTurnID != "" {
					seenSources[d.SourceTurnID] = true
				}
			}
		}
	}
	if turnID != "" {
		seenSources[turnID] = true
	}

	for sourceTurnID := range seenSources {
		b.maybeDeliverBotBatchReport(ctx, lt.UserID, lt.ThreadID, sourceTurnID)
	}
}

func (b *Brain) maybeDeliverBotBatchReport(ctx context.Context, userID, fromThreadID, sourceTurnID string) {
	if userID == "" || sourceTurnID == "" {
		return
	}
	sourceTurn, err := b.Repo.GetTurn(ctx, sourceTurnID)
	if err != nil || sourceTurn == nil {
		return
	}
	// Wait until the dispatching turn itself is no longer actively creating more dispatches.
	switch strings.ToUpper(strings.TrimSpace(sourceTurn.Status)) {
	case "QUEUED", "RUNNING":
		return
	}

	dispatches, err := b.Repo.ListBotDispatchesBySourceTurn(ctx, userID, sourceTurnID)
	if err != nil || len(dispatches) == 0 {
		return
	}
	for _, d := range dispatches {
		if !isTerminalDispatchStatus(d.Status) {
			return
		}
	}

	// Build slug lookup for human-readable consolidated batch report.
	slugByID := map[string]string{}
	if bots, err := b.Repo.ListBotsByUser(ctx, userID, true); err == nil {
		for _, bt := range bots {
			slugByID[bt.BotID] = bt.Slug
		}
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "你此前派发的 %d 个独立 Bot 已全部完成，请立即为用户整合、交叉核对以下结果并输出最终结构化总结报告（不要再向这些 Bot 重复派发任务）：\n", len(dispatches))
	for _, d := range dispatches {
		slug := slugByID[d.TargetBotID]
		if slug == "" {
			slug = d.TargetBotID
		}
		res := strings.TrimSpace(d.ResultSummary)
		if res == "" {
			res = "(无文本摘要)"
		}
		fmt.Fprintf(&sb, "\n### @%s [%s]\n%s\n", slug, d.Status, res)
	}

	wrapped := WrapProvenance("bot:dispatch", "bot_batch_report", "INFORMATION_ONLY", sb.String())
	msgPayload, _ := json.Marshal(map[string]any{
		"content":        wrapped,
		"from_slug":      "dispatch",
		"from_thread_id": fromThreadID,
		"source_turn_id": sourceTurnID,
		"is_callback":    true,
		"hop_count":      1,
	})

	// Deterministic RequestID ("botbatch:<sourceTurnID>") guarantees idempotent single wakeup
	// even if multiple peer Bots finish simultaneously across different Brain replicas.
	err = b.Repo.DeliverCrossBotMessage(ctx, fromThreadID, sourceTurn.ThreadID, seams.ControlInboxItem{
		UserID:     userID,
		ThreadID:   sourceTurn.ThreadID,
		RequestID:  "botbatch:" + sourceTurnID,
		Kind:       "BOT_MESSAGE",
		SenderKind: "BOT",
		SenderID:   "dispatch",
		HopCount:   1,
		Payload:    msgPayload,
		Status:     "PENDING",
		CreatedAt:  time.Now().UTC(),
	})
	if err == nil {
		b.triggerPoll()
	}
}
