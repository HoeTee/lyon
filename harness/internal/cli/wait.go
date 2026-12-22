package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

var errWaitTimeout = errors.New("wait timed out")

type waitResult struct {
	ThreadID     string `json:"thread_id"`
	BotID        string `json:"bot_id,omitempty"`
	BotSlug      string `json:"bot_slug,omitempty"`
	Until        string `json:"until"`
	State        string `json:"state"`
	ThreadStatus string `json:"thread_status,omitempty"`
	TurnID       string `json:"turn_id,omitempty"`
	LastSeq      int64  `json:"last_seq,omitempty"`
	OpenInbox    int    `json:"open_inbox"`
	ElapsedMs    int64  `json:"elapsed_ms"`
}

func cmdWait(ctx context.Context, client *Client, gf globalFlags, args []string, out io.Writer) error {
	fs := newFlagSet("wait")
	threadID := fs.String("thread", "", "Thread ID to wait on")
	botRef := fs.String("bot", "", "Bot slug or ID to wait on (defaults to primary bot)")
	sessionID := fs.String("session", gf.sessionID, "Session ID when resolving --bot")
	until := fs.String("until", "idle", "Target state: idle | blocked | done | any")
	timeout := fs.Duration("timeout", 60*time.Second, "Maximum wait duration")
	interval := fs.Duration("interval", 500*time.Millisecond, "Polling interval")
	if help, err := parseSubFlags(fs, args, nil, &gf, "Usage: lyonbruv wait [--thread <tid> | --bot <slug>] [--until idle|blocked|done|any] [--timeout 60s] [--json]", out); help || err != nil {
		return err
	}

	want := strings.ToLower(strings.TrimSpace(*until))
	switch want {
	case "idle", "blocked", "done", "any":
	default:
		return fmt.Errorf("invalid --until %q (expected idle, blocked, done, or any)", *until)
	}
	if *interval <= 0 {
		*interval = 250 * time.Millisecond
	}

	tid := strings.TrimSpace(*threadID)
	var botID, botSlug string
	if tid == "" {
		sid := strings.TrimSpace(*sessionID)
		if sid == "" {
			sessions, err := client.ListSessions(ctx)
			if err != nil {
				return fmt.Errorf("list sessions: %w", err)
			}
			if len(sessions) == 0 {
				return fmt.Errorf("no active sessions found; pass --thread or create a session first")
			}
			sid = sessions[0].SessionID
		}
		bots, err := client.ListBots(ctx, sid)
		if err != nil {
			return fmt.Errorf("list bots for session %s: %w", sid, err)
		}
		ref := strings.TrimPrefix(strings.TrimSpace(*botRef), "@")
		var chosen *Bot
		for i := range bots {
			b := &bots[i]
			if ref != "" {
				if b.Slug == ref || b.BotID == ref {
					chosen = b
					break
				}
			} else if b.IsPrimary {
				chosen = b
				break
			}
		}
		if chosen == nil && ref == "" && len(bots) > 0 {
			chosen = &bots[0]
		}
		if chosen == nil {
			return fmt.Errorf("bot %q not found in session %s", ref, sid)
		}
		botID = chosen.BotID
		botSlug = chosen.Slug
		tid = firstNonEmpty(chosen.ThreadID, chosen.MainThreadID)
		if tid == "" {
			return fmt.Errorf("bot @%s has no bound thread_id", chosen.Slug)
		}
	}

	waitCtx := ctx
	var cancel context.CancelFunc
	if *timeout > 0 {
		waitCtx, cancel = context.WithTimeout(ctx, *timeout)
		defer cancel()
	}

	started := time.Now()
	check := func() (*waitResult, bool, error) {
		snap, err := client.GetThreadSnapshot(waitCtx, tid)
		if err != nil {
			return nil, false, err
		}
		inbox, err := client.ListInbox(waitCtx, "OPEN")
		if err != nil {
			return nil, false, err
		}
		openCount := 0
		for _, it := range inbox {
			if (it.ThreadID != "" && it.ThreadID == tid) || (botID != "" && it.BotID == botID) {
				openCount++
			}
		}
		st := classifyWaitState(snap, openCount)
		matched := false
		switch want {
		case "idle", "done":
			matched = st == "idle"
		case "blocked":
			matched = st == "blocked"
		case "any":
			matched = st == "idle" || st == "blocked"
		}
		res := &waitResult{
			ThreadID:     tid,
			BotID:        botID,
			BotSlug:      botSlug,
			Until:        want,
			State:        st,
			ThreadStatus: snap.Status,
			TurnID:       snap.TurnID,
			LastSeq:      snap.LastSeq,
			OpenInbox:    openCount,
			ElapsedMs:    time.Since(started).Milliseconds(),
		}
		return res, matched, nil
	}

	ticker := time.NewTicker(*interval)
	defer ticker.Stop()

	for {
		res, matched, err := check()
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
				return fmt.Errorf("%w after %s waiting for %s to become %s", errWaitTimeout, timeout.String(), tid, want)
			}
			return err
		}
		if matched {
			if gf.jsonOut {
				return writeJSON(out, res)
			}
			label := res.ThreadID
			if res.BotSlug != "" {
				label = "@" + res.BotSlug + " (" + res.ThreadID + ")"
			}
			_, _ = fmt.Fprintf(out, "%s\tstate=%s\tstatus=%s\topen_inbox=%d\tseq=%d\telapsed=%dms\n",
				label, res.State, emptyDash(res.ThreadStatus), res.OpenInbox, res.LastSeq, res.ElapsedMs)
			return nil
		}
		select {
		case <-waitCtx.Done():
			if errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
				return fmt.Errorf("%w after %s waiting for %s to become %s (last state=%s)", errWaitTimeout, timeout.String(), tid, want, res.State)
			}
			return waitCtx.Err()
		case <-ticker.C:
		}
	}
}

func classifyWaitState(snap *ThreadSnapshot, openInbox int) string {
	if snap == nil {
		return "idle"
	}
	status := strings.ToUpper(strings.TrimSpace(snap.Status))
	if snap.BlockedUnknown || status == "WAITING" || openInbox > 0 {
		return "blocked"
	}
	switch status {
	case "RUNNING", "QUEUED", "PENDING", "STARTING", "WORKING":
		return "working"
	default:
		return "idle"
	}
}
