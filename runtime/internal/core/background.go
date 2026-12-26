package core

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"time"

	"github.com/king-ly01/lyon-core/internal/netguard"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func (b *Brain) startLoop(ctx context.Context, poll func(context.Context, time.Time)) {
	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		ticker := time.NewTicker(b.cfg.PollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-b.stopAcquireCh:
				return
			case now := <-ticker.C:
				poll(ctx, now.UTC())
			}
		}
	}()
}
func (b *Brain) startRoutineLoop(ctx context.Context) { b.startLoop(ctx, b.pollRoutines) }
func (b *Brain) pollRoutines(ctx context.Context, now time.Time) {
	due, err := b.Repo.ListDueRoutines(ctx, now, 32)
	if err != nil {
		return
	}
	for _, r := range due {
		if ctx.Err() != nil {
			return
		}
		if err := b.fireRoutine(ctx, r, now); err != nil {
			b.Logger.WarnContext(ctx, "routine enqueue failed", "routine_id", r.RoutineID, "error", err)
		}
	}
}
func (b *Brain) fireRoutine(ctx context.Context, r seams.Routine, now time.Time) error {
	bot, err := b.Repo.GetBot(ctx, r.UserID, r.BotID)
	if err != nil {
		return err
	}
	if bot.LifecycleStatus != "ACTIVE" {
		return nil
	}
	next, err := nextFire(r.CronExpr, r.Timezone, now)
	if err != nil {
		return err
	}
	at := r.NextFireAt.UTC()
	key := "routine:" + r.RoutineID + ":" + at.Format(time.RFC3339Nano)
	id := "trn_" + hashDigest(key)[:24]
	// Both writes are idempotent. A crash after recording the slot must not
	// prevent a later poll from completing its control-inbox write.
	_, err = b.Repo.RecordRoutineRun(ctx, seams.RoutineRun{RoutineID: r.RoutineID, ScheduledAt: at, TurnID: id, Status: "QUEUED", CreatedAt: now})
	if err != nil {
		return err
	}
	payload := map[string]string{"content": r.Prompt, "routine_id": r.RoutineID}
	if r.ExecutionHint != "AUTO" {
		args, _ := json.Marshal(map[string]string{"workspace": r.ExecutionHint})
		if ws, err := b.resolveWorkspaceForArgs(ctx, r.UserID, bot.SessionID, args); err == nil && ws != nil {
			payload["target_workspace_id"] = ws.WorkspaceID
		}
	}
	data, _ := json.Marshal(payload)
	_, _, err = b.Repo.EnqueueControl(ctx, seams.ControlInboxItem{UserID: r.UserID, ThreadID: bot.ThreadID, TurnID: id, RequestID: key, Kind: "SUBMIT", SenderKind: "SYSTEM", SenderID: r.RoutineID, Payload: data, Status: "PENDING", CreatedAt: now})
	if err != nil {
		return err
	}
	b.triggerPoll()
	current, err := b.Repo.GetRoutine(ctx, r.UserID, r.RoutineID)
	if err != nil {
		return err
	}
	if current.Revision != r.Revision {
		return nil
	}
	r.LastFireAt = &at
	r.NextFireAt = next
	return b.Repo.UpdateRoutine(ctx, r)
}

// WebhookDelivery runs on the control plane, where credential decryption is available.
type WebhookDelivery struct {
	Repo    seams.Repository
	Decrypt func(string) (string, error)
}

func (b WebhookDelivery) Run(ctx context.Context) {
	client := netguard.NewSSRFProtectedClient(4*time.Second, nil)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			b.deliverNotifications(ctx, client, now)
		}
	}
}
func (b WebhookDelivery) deliverNotifications(ctx context.Context, client *http.Client, now time.Time) {
	items, err := b.Repo.ListPendingNotifications(ctx, now, 32)
	if err != nil {
		return
	}
	for _, item := range items {
		if ctx.Err() != nil {
			return
		}
		// Reserve this attempt before I/O, so a crash or a second worker cannot
		// immediately repeat the same delivery. The key survives retries.
		delay := 10 * time.Second << min(max(item.Attempts, 0), 8)
		attemptAt := time.Now().UTC()
		if now.After(attemptAt) {
			attemptAt = now
		}
		claimed, err := b.Repo.ClaimNotification(ctx, item.NotifID, item.Attempts, attemptAt, attemptAt.Add(delay))
		if err != nil || !claimed {
			continue
		}
		hooks, err := b.Repo.ListUserWebhooks(ctx, item.UserID)
		if err != nil {
			continue
		}
		var hook seams.UserWebhook
		for _, candidate := range hooks {
			if candidate.WebhookID == item.WebhookID {
				hook = candidate
				break
			}
		}
		if !hook.Enabled {
			_ = b.Repo.MarkNotificationDelivered(ctx, item.NotifID, now)
			continue
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, hook.URL, bytes.NewReader(item.Payload))
		if err != nil || req.URL.User != nil {
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", item.NotifID)
		req.Header.Set("X-Lyon-Event", item.EventKind)
		if hook.SecretRef != "" {
			if b.Decrypt == nil {
				continue
			}
			secret, err := b.Decrypt(hook.SecretRef)
			if err != nil || secret == "" {
				continue
			}
			mac := hmac.New(sha256.New, []byte(secret))
			mac.Write(item.Payload)
			req.Header.Set("X-Lyon-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		}
		res, err := client.Do(req)
		if err != nil {
			continue
		}
		res.Body.Close()
		if res.StatusCode >= 200 && res.StatusCode < 300 {
			_ = b.Repo.MarkNotificationDelivered(ctx, item.NotifID, now)
		}
	}
}
