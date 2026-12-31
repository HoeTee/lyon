package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/king-ly01/lyon-core/internal/seams"
	"github.com/king-ly01/lyon-core/pkg/redact"
)

const (
	defaultDispatchTimeout  = 600 * time.Second
	reportArtifactThreshold = 2000  // M4: auto-persist peer/swarm reports > 2000 runes as REPORT Artifact
	maxDispatchSummaryRunes = 16000 // M4: raised from 4000 -> 16000 runes
)

func (b *Brain) recordBotDispatch(ctx context.Context, userID, senderBotID, sourceTurnID, targetBotID, requestID string, timeoutSec ...int) (*seams.BotDispatch, error) {
	if userID == "" || senderBotID == "" || sourceTurnID == "" || targetBotID == "" || senderBotID == targetBotID {
		return nil, seams.ErrForbidden
	}
	dur := defaultDispatchTimeout
	if len(timeoutSec) > 0 && timeoutSec[0] > 0 {
		dur = time.Duration(timeoutSec[0]) * time.Second
	}
	deadline := time.Now().UTC().Add(dur)
	return b.Repo.CreateBotDispatch(ctx, seams.BotDispatch{
		DispatchID:   "dsp_" + uuid.NewString()[:12],
		UserID:       userID,
		SenderBotID:  senderBotID,
		SourceTurnID: sourceTurnID,
		TargetBotID:  targetBotID,
		RequestID:    requestID,
		Status:       "QUEUED",
		DeadlineAt:   &deadline,
	})
}

func isTerminalDispatchStatus(st string) bool {
	switch strings.ToUpper(strings.TrimSpace(st)) {
	case "SUCCEEDED", "FAILED", "CANCELLED", "CANCELED", "COMPLETED", "TIMED_OUT":
		return true
	default:
		return false
	}
}

func dispatchOutcomeCode(status string) string {
	switch strings.ToUpper(strings.TrimSpace(status)) {
	case "SUCCEEDED", "COMPLETED":
		return "OK"
	case "TIMED_OUT":
		return "TIMED_OUT"
	case "CANCELLED", "CANCELED":
		return "CANCELLED"
	default:
		return "FAILED"
	}
}

// persistReportArtifact saves a full Markdown report (>2000 runes) to the ArtifactStore + artifacts table
// so the synthesizing Bot can inspect the lossless full text via `artifact_read(artifact_id=...)`.
func (b *Brain) persistReportArtifact(ctx context.Context, userID, sessionID, label, content string) string {
	if b.Repo == nil || b.Artifacts == nil || len([]rune(content)) <= reportArtifactThreshold {
		return ""
	}
	artID := "art_" + uuid.NewString()[:12]
	safeLabel := strings.NewReplacer("/", "_", " ", "_", ":", "_").Replace(strings.TrimSpace(label))
	if safeLabel == "" {
		safeLabel = "report"
	}
	filename := fmt.Sprintf("%s-%s.md", safeLabel, artID[4:10])
	key := fmt.Sprintf("users/%s/reports/%s/%s", userID, artID, filename)
	raw := []byte(content)
	if err := putArtifactObject(ctx, b.Artifacts, userID, key, raw, "text/markdown"); err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	exp := time.Now().UTC().Add(7 * 24 * time.Hour)
	err := b.Repo.CreateArtifact(ctx, seams.Artifact{
		ArtifactID: artID,
		UserID:     userID,
		SessionID:  sessionID,
		Kind:       "REPORT",
		Filename:   filename,
		MimeType:   "text/markdown",
		SizeBytes:  int64(len(raw)),
		ContentSHA: hex.EncodeToString(sum[:]),
		OSSKey:     key,
		ExpiresAt:  &exp,
		CreatedAt:  time.Now().UTC(),
	})
	if err != nil {
		return ""
	}
	return artID
}

func putArtifactObject(ctx context.Context, store seams.ArtifactStore, userID, key string, data []byte, contentType string) error {
	if store == nil {
		return fmt.Errorf("artifact store not configured")
	}
	type directPutterWithCT interface {
		PutObject(ctx context.Context, userID, key string, data []byte, contentType string) error
	}
	type directPutterSimple interface {
		PutObject(ctx context.Context, userID, key string, data []byte) error
	}
	if p, ok := store.(directPutterWithCT); ok {
		return p.PutObject(ctx, userID, key, data, contentType)
	}
	if p, ok := store.(directPutterSimple); ok {
		return p.PutObject(ctx, userID, key, data)
	}
	return fmt.Errorf("artifact store does not support direct PutObject")
}

func getArtifactObject(ctx context.Context, store seams.ArtifactStore, userID, key string) ([]byte, error) {
	if store == nil {
		return nil, fmt.Errorf("artifact store not configured")
	}
	type directGetter interface {
		GetObject(ctx context.Context, userID, key string) ([]byte, error)
	}
	if g, ok := store.(directGetter); ok {
		return g.GetObject(ctx, userID, key)
	}
	return nil, fmt.Errorf("artifact store does not support direct GetObject")
}

// finalizeBotDispatches closes the Grok Bot multi-bot loop with M4 dual-channel delivery:
//  1. Saves full reports (>2000 runes) as durable REPORT Artifacts and keeps up to 16,000 runes inline.
//  2. Marks affected peer dispatches terminal with OutcomeCode + ReportArtifactID.
//  3. When ALL peer dispatches from a sourceTurnID are terminal (including TIMED_OUT) and the sender turn
//     has finished dispatching, wakes the sender ONCE with a consolidated batch report for final synthesis.
func (b *Brain) finalizeBotDispatches(ctx context.Context, lt seams.LeasedThread, th *seams.Thread, bot *seams.Bot, turnID, status, summary string) {
	if th != nil && th.Kind == "SWARM_WORKER" {
		return
	}
	botID := ""
	botSlug := ""
	if bot != nil {
		botID = bot.BotID
		botSlug = bot.Slug
	} else if th != nil && th.OwnerBotID != "" {
		botID = th.OwnerBotID
	} else {
		if bt, err := b.Repo.GetBotByThread(ctx, lt.ThreadID); err == nil && bt != nil {
			botID = bt.BotID
			botSlug = bt.Slug
		}
	}

	seenSources := map[string]bool{}
	if botID != "" {
		pending, err := b.Repo.ListBotDispatchesByTarget(ctx, lt.UserID, botID)
		if err == nil {
			for _, d := range pending {
				if turnID == "" || d.TargetTurnID != turnID {
					continue
				}
				d.Status = status
				result := summary
				if d.ResultSummary != "" && d.Status == "SUCCEEDED" {
					result = d.ResultSummary
				}
				if d.DeadlineAt != nil && !time.Now().Before(*d.DeadlineAt) {
					d.Status = "TIMED_OUT"
					result = "(timed out before completion)"
				}
				full := redact.Text(strings.TrimSpace(result))
				d.ReportArtifactID = b.persistReportArtifact(ctx, lt.UserID, lt.SessionID, "bot-"+botSlug, full)
				d.ResultSummary = trimRunesHeadTail(full, maxDispatchSummaryRunes)
				if d.ReportArtifactID != "" && len([]rune(full)) > maxDispatchSummaryRunes {
					d.ResultSummary += fmt.Sprintf("\n\n[Full lossless report (%d bytes) saved as artifact_id=%s; call artifact_read(artifact_id=%q) to inspect every section]", len(full), d.ReportArtifactID, d.ReportArtifactID)
				}
				d.OutcomeCode = dispatchOutcomeCode(d.Status)
				var markers []seams.PeerWrite
				if d.OutcomeCode == "OK" && full != "" && lt.LeaseEpoch != 0 {
					guard := seams.LeaseGuard{ThreadID: lt.ThreadID, OwnerNode: b.cfg.NodeID, LeaseEpoch: lt.LeaseEpoch}
					if peer, err := b.Repo.GetBot(ctx, lt.UserID, d.SenderBotID); err == nil {
						markers = append(markers, peerWrite(guard, turnID, "message_to_bot", peer, "return:"+d.DispatchID))
					}
				}
				if err := b.Repo.UpdateBotDispatch(ctx, d, markers...); err != nil {
					continue
				}
				if len(markers) > 0 {
					b.publishWake(ctx, seams.WakeThreadChannel(lt.ThreadID))
				}
				seenSources[d.SourceTurnID] = true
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

// sweepExpiredBotDispatches is called periodically by UnknownReconciler (M4):
// marks expired QUEUED/RUNNING dispatches as TIMED_OUT with partial progress and triggers partial batch synthesis.
func (b *Brain) sweepExpiredBotDispatches(ctx context.Context, now time.Time) {
	if b.Repo == nil {
		return
	}
	expired, err := b.Repo.ListExpiredBotDispatches(ctx, now, 50)
	if err != nil || len(expired) == 0 {
		return
	}
	type sourceKey struct {
		userID       string
		sourceTurnID string
		fromThreadID string
	}
	sources := map[string]sourceKey{}
	for _, d := range expired {
		partial := strings.TrimSpace(d.ResultSummary)
		fromThreadID := ""
		if targetBot, bErr := b.Repo.GetBot(ctx, d.UserID, d.TargetBotID); bErr == nil && targetBot != nil {
			fromThreadID = targetBot.ThreadID
			targetTurnID := d.TargetTurnID
			if targetTurnID == "" {
				targetTurnID = "trn_" + d.DispatchID
			}
			var progress botProgress
			if partial == "" && json.Unmarshal(targetBot.ProgressJSON, &progress) == nil && progress.TurnID == targetTurnID {
				if summary := publicPreview(progress.Summary); summary != "" {
					partial = fmt.Sprintf("(timed out; last progress: %s)", summary)
				}
			}
		}
		if partial == "" {
			partial = "(timed out before completion)"
		}
		d.Status = "TIMED_OUT"
		d.OutcomeCode = "TIMED_OUT"
		d.ResultSummary = partial
		if err := b.Repo.UpdateBotDispatch(ctx, d); err == nil && d.SourceTurnID != "" {
			if d.TargetTurnID == "" && fromThreadID != "" {
				b.progress(ctx, &seams.Turn{ThreadID: fromThreadID, UserID: d.UserID, TurnID: "trn_" + d.DispatchID}, "FAILED", "Delegated task timed out")
			}
			if fromThreadID == "" {
				if st, tErr := b.Repo.GetTurn(ctx, d.SourceTurnID); tErr == nil && st != nil {
					fromThreadID = st.ThreadID
				}
			}
			sources[d.UserID+"|"+d.SourceTurnID] = sourceKey{
				userID:       d.UserID,
				sourceTurnID: d.SourceTurnID,
				fromThreadID: fromThreadID,
			}
		}
	}
	for _, sk := range sources {
		b.maybeDeliverBotBatchReport(ctx, sk.userID, sk.fromThreadID, sk.sourceTurnID)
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
	case "QUEUED", "RUNNING", "WAITING", "PAUSED":
		return
	}

	dispatches, err := b.Repo.ListBotDispatchesBySourceTurn(ctx, userID, sourceTurnID)
	if err != nil || len(dispatches) == 0 {
		return
	}
	timedOutCount := 0
	failedCount := 0
	for _, d := range dispatches {
		if !isTerminalDispatchStatus(d.Status) {
			return
		}
		switch strings.ToUpper(d.Status) {
		case "TIMED_OUT":
			timedOutCount++
		case "FAILED", "CANCELLED", "CANCELED":
			failedCount++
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
	if timedOutCount > 0 || failedCount > 0 {
		fmt.Fprintf(&sb, "你此前派发的 %d 个独立 Bot 已全部结单（其中 %d 个超时、%d 个失败）。请立即基于已完成的报告为用户整合结构化总结，并明确标注未完成/超时部分（不要重复派发任务）：\n",
			len(dispatches), timedOutCount, failedCount)
	} else {
		fmt.Fprintf(&sb, "你此前派发的 %d 个独立 Bot 已全部完成，请立即为用户整合、交叉核对以下结果并输出最终结构化总结报告（如有 report_artifact_id 且摘要不完整，可调用 artifact_read 精读全文；不要再向这些 Bot 重复派发任务）：\n", len(dispatches))
	}
	for _, d := range dispatches {
		slug := slugByID[d.TargetBotID]
		if slug == "" {
			slug = d.TargetBotID
		}
		res := strings.TrimSpace(d.ResultSummary)
		if res == "" {
			res = "(无文本摘要)"
		}
		header := fmt.Sprintf("\n### @%s [%s", slug, d.Status)
		if d.OutcomeCode != "" {
			header += " · " + d.OutcomeCode
		}
		if d.ReportArtifactID != "" {
			header += " · report_artifact_id=" + d.ReportArtifactID
		}
		if d.SharedPath != "" {
			header += " · shared_path=" + d.SharedPath
		}
		header += "]\n"
		sb.WriteString(header)
		sb.WriteString(res)
		sb.WriteString("\n")
	}

	wrapped := WrapProvenance("bot:dispatch", "bot_batch_report", "INFORMATION_ONLY", sb.String())
	msgPayload, _ := json.Marshal(map[string]any{
		"content":         wrapped,
		"from_slug":       "dispatch",
		"from_bot_id":     "dispatch",
		"to_bot_id":       dispatches[0].SenderBotID,
		"request_id":      "botbatch:" + sourceTurnID,
		"origin":          "INFORMATION_ONLY",
		"subtype":         "batch",
		"source_turn_id":  sourceTurnID,
		"is_callback":     true,
		"is_winding_down": true,
		"hop_count":       1,
	})

	if fromThreadID == "" {
		fromThreadID = sourceTurn.ThreadID
	}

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
