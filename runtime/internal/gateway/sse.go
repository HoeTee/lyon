package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	rediscache "github.com/king-ly01/lyon-core/internal/plugins/cache/redis"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func prepareSSE(w http.ResponseWriter) http.Flusher {
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	fl, _ := w.(http.Flusher)
	if fl != nil {
		fl.Flush()
	}
	return fl
}

func writeSSEEvent(w http.ResponseWriter, fl http.Flusher, id, event string, data []byte) error {
	if id != "" {
		if _, err := fmt.Fprintf(w, "id: %s\n", id); err != nil {
			return err
		}
	}
	if event != "" {
		if _, err := fmt.Fprintf(w, "event: %s\n", event); err != nil {
			return err
		}
	}
	// Sanitize embedded newlines so SSE framing stays valid.
	line := strings.ReplaceAll(strings.TrimSpace(string(data)), "\n", " ")
	if _, err := fmt.Fprintf(w, "data: %s\n\n", line); err != nil {
		return err
	}
	if fl != nil {
		fl.Flush()
	}
	return nil
}

func writeSSEKeepalive(w http.ResponseWriter, fl http.Flusher) error {
	if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
		return err
	}
	if fl != nil {
		fl.Flush()
	}
	return nil
}

func parseCursorParam(r *http.Request) (cursor int64, provided bool, err error) {
	raw := strings.TrimSpace(r.Header.Get("Last-Event-ID"))
	if raw == "" {
		raw = strings.TrimSpace(r.URL.Query().Get("cursor"))
	}
	if raw == "" {
		return 0, false, nil
	}
	v, pErr := strconv.ParseInt(raw, 10, 64)
	if pErr != nil || v < 0 {
		return 0, true, fmt.Errorf("invalid cursor %q", raw)
	}
	return v, true, nil
}

// Plane 1: account and session feeds have independent sequence spaces.
func (s *PublicServer) handleFeedSSE(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	sid := r.PathValue("sid")
	ctx := r.Context()

	var sessLastFeedSeq int64
	if sid != "" {
		sess, err := s.repo.GetSession(ctx, p.UserID, sid)
		if err != nil {
			mapError(w, r, err)
			return
		}
		sessLastFeedSeq = sess.LastFeedSeq
	}
	cursor, _, err := parseCursorParam(r)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	if cursor == 0 && strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("from")), "tail") {
		if sid == "" {
			if latest, lErr := s.repo.LatestUserFeedSeq(ctx, p.UserID); lErr == nil {
				cursor = latest
			}
		} else {
			cursor = sessLastFeedSeq
		}
	}

	fl := prepareSSE(w)
	wakeCh, unsubWake := s.subscribeWake(ctx, seams.WakeFeedChannel(p.UserID))
	defer unsubWake()

	sendNew := func() error {
		if sid == "" {
			events, err := s.repo.ListUserFeed(ctx, p.UserID, cursor, 200)
			if err != nil {
				return err
			}
			for _, evt := range events {
				data, err := json.Marshal(evt)
				if err != nil {
					return err
				}
				if err := writeSSEEvent(w, fl, strconv.FormatInt(evt.FeedSeq, 10), "user_feed", data); err != nil {
					return err
				}
				cursor = evt.FeedSeq
			}
			return nil
		}
		events, lErr := s.repo.ListSessionFeed(ctx, p.UserID, sid, cursor, 200)
		if lErr != nil {
			return lErr
		}
		for _, evt := range events {
			data, mErr := json.Marshal(evt)
			if mErr != nil {
				continue
			}
			if wErr := writeSSEEvent(w, fl, strconv.FormatInt(evt.FeedSeq, 10), "session_feed", data); wErr != nil {
				return wErr
			}
			cursor = evt.FeedSeq
		}
		return nil
	}

	if err := sendNew(); err != nil {
		return
	}

	pollTicker := time.NewTicker(s.ssePollInterval)
	defer pollTicker.Stop()
	keepaliveTicker := time.NewTicker(s.sseKeepaliveInterval)
	defer keepaliveTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-s.shutdownCh:
			return
		case <-wakeCh:
			if err := sendNew(); err != nil {
				return
			}
		case <-pollTicker.C:
			if err := sendNew(); err != nil {
				return
			}
		case <-keepaliveTicker.C:
			if err := writeSSEKeepalive(w, fl); err != nil {
				return
			}
		}
	}
}

type durableSSEFrame struct {
	Seq        int64           `json:"seq"`
	ThreadID   string          `json:"thread_id"`
	TurnID     string          `json:"turn_id,omitempty"`
	RunID      string          `json:"run_id,omitempty"`
	StepID     string          `json:"step_id,omitempty"`
	Kind       string          `json:"kind"`
	Payload    json.RawMessage `json:"payload"`
	OccurredAt time.Time       `json:"occurred_at"`
}

func withoutDispatchArgs(raw json.RawMessage) json.RawMessage {
	var p map[string]json.RawMessage
	var calls []seams.ModelToolCall
	if json.Unmarshal(raw, &p) != nil || json.Unmarshal(p["tool_calls"], &calls) != nil {
		return raw
	}
	kept := calls[:0]
	for _, call := range calls {
		if call.Name != "bot_dispatch" {
			kept = append(kept, call)
		}
	}
	if len(kept) == len(calls) {
		return raw
	}
	if len(kept) == 0 {
		delete(p, "tool_calls")
	} else {
		p["tool_calls"], _ = json.Marshal(kept)
	}
	out, _ := json.Marshal(p)
	return out
}

// Plane 2 SSE: GET /v1/threads/{tid}/events?cursor=
func (s *PublicServer) handleThreadEventsSSE(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	tid := r.PathValue("tid")
	ctx := r.Context()

	th, err := s.getAuthorizedThread(ctx, p, tid)
	if err != nil {
		mapError(w, r, err)
		return
	}

	cursor, provided, cursorErr := parseCursorParam(r)
	if cursorErr != nil || (provided && cursor > th.LastEventSeq) {
		fl := prepareSSE(w)
		resyncBytes, _ := json.Marshal(map[string]string{
			"reason":       "CURSOR_EXPIRED",
			"snapshot_url": fmt.Sprintf("/v1/threads/%s/snapshot", tid),
		})
		_ = writeSSEEvent(w, fl, "", "resync", resyncBytes)
		return
	}

	deltaCursor := strings.TrimSpace(r.URL.Query().Get("delta_cursor"))
	if deltaCursor == "$" && s.cacheExt != nil {
		deltaCursor, err = s.cacheExt.DeltaStreamTail(ctx, tid)
		if err != nil {
			writeError(w, r, 503, "UNAVAILABLE", "cannot resolve delta stream tail")
			return
		}
	}
	if deltaCursor == "" || deltaCursor == "$" {
		deltaCursor = "0-0"
	}
	wakeCh, unsubWake := s.subscribeWake(ctx, seams.WakeThreadChannel(tid))
	defer unsubWake()

	terminalTurns := map[string]bool{}
	if turns, tErr := s.repo.ListTurnsByThread(ctx, tid); tErr == nil {
		for _, tn := range turns {
			switch strings.ToUpper(tn.Status) {
			case "SUCCEEDED", "FAILED", "CANCELLED", "CANCELED", "COMPLETED":
				terminalTurns[tn.TurnID] = true
			}
		}
	}

	fl := prepareSSE(w)
	sendDelta := func(entry rediscache.DeltaStreamEntry) error {
		if rediscache.CompareStreamID(entry.ID, deltaCursor) <= 0 {
			return nil
		}
		deltaCursor = entry.ID
		if len(entry.Payload) == 0 {
			return nil
		}
		var payload map[string]json.RawMessage
		if json.Unmarshal(entry.Payload, &payload) != nil || payload == nil {
			return nil
		}
		if rawTID, ok := payload["turn_id"]; ok {
			var dTurnID string
			if json.Unmarshal(rawTID, &dTurnID) == nil && dTurnID != "" && terminalTurns[dTurnID] {
				return nil
			}
		}
		payload["delta_id"], _ = json.Marshal(entry.ID)
		data, _ := json.Marshal(payload)
		return writeSSEEvent(w, fl, "", "delta", data)
	}
	// A durable wake can overtake the asynchronous reader. Drain through the
	// committed watermark before replacing a live draft, never on historical replay.
	flushThrough := func(end string) error {
		if s.cacheExt == nil || end == "" {
			return nil
		}
		for rediscache.CompareStreamID(deltaCursor, end) < 0 {
			entries, err := s.cacheExt.ReadDeltaStream(ctx, tid, deltaCursor, 0)
			if err != nil || len(entries) == 0 {
				return nil
			}
			for _, entry := range entries {
				if rediscache.CompareStreamID(entry.ID, end) > 0 {
					return nil
				}
				if err := sendDelta(entry); err != nil {
					return err
				}
			}
		}
		return nil
	}
	sendDurable := func() error {
		events, lErr := s.repo.ListThreadEvents(ctx, tid, cursor, true, 500)
		if lErr != nil {
			return lErr
		}
		for _, evt := range events {
			switch evt.Kind {
			case "turn.succeeded", "turn.completed", "turn.done", "turn.failed", "turn_failed", "turn.cancelled", "turn.canceled":
				if evt.TurnID != "" {
					terminalTurns[evt.TurnID] = true
				}
			}
			payload := evt.Payload
			if marker, relay := publicRelay(evt); relay {
				if marker == nil {
					cursor = evt.Seq
					continue
				}
				evt.Kind = marker.Kind
				payload, _ = json.Marshal(marker)
			} else if evt.Kind == "assistant_message" || evt.Kind == "assistant.message" {
				var fence struct {
					Cursor string `json:"delta_cursor"`
				}
				if json.Unmarshal(payload, &fence) == nil && rediscache.CompareStreamID(fence.Cursor, deltaCursor) > 0 {
					if evt.Seq <= th.LastEventSeq {
						deltaCursor = fence.Cursor
					} else if !terminalTurns[evt.TurnID] {
						if err := flushThrough(fence.Cursor); err != nil {
							return err
						}
					}
				}
				payload = withoutDispatchArgs(payload)
			}
			switch evt.Kind {
			case "assistant_message", "assistant.message", "user_message", "user.message":
				var fields map[string]json.RawMessage
				if json.Unmarshal(payload, &fields) == nil && fields != nil {
					if _, ok := fields["request_id"]; !ok {
						if id := s.originalRequestID(ctx, evt, ""); id != "" {
							fields["request_id"], _ = json.Marshal(id)
						}
					}
					fields["message_id"], _ = json.Marshal(strconv.FormatInt(evt.Seq, 10))
					payload, _ = json.Marshal(fields)
				}
			}
			if len(payload) == 0 {
				payload = json.RawMessage(`{}`)
			}
			frame := durableSSEFrame{
				Seq:        evt.Seq,
				ThreadID:   evt.ThreadID,
				TurnID:     evt.TurnID,
				RunID:      evt.RunID,
				StepID:     evt.StepID,
				Kind:       evt.Kind,
				Payload:    payload,
				OccurredAt: evt.CreatedAt,
			}
			data, mErr := json.Marshal(frame)
			if mErr != nil {
				continue
			}
			if wErr := writeSSEEvent(w, fl, strconv.FormatInt(evt.Seq, 10), "durable", data); wErr != nil {
				return wErr
			}
			cursor = evt.Seq
		}
		return nil
	}

	// Finish historical pages before starting the reader at the replay floor.
	for {
		before := cursor
		if err := sendDurable(); err != nil {
			return
		}
		if cursor >= th.LastEventSeq || cursor == before {
			break
		}
	}

	// Step 2: Concurrent delta stream reader feeding deltaCh so only this goroutine writes to w.
	deltaCh := make(chan rediscache.DeltaStreamEntry, 64)
	streamCtx, cancelStream := context.WithCancel(ctx)
	defer cancelStream()
	if s.shutdownCh != nil {
		go func() {
			select {
			case <-s.shutdownCh:
				cancelStream()
			case <-streamCtx.Done():
			}
		}()
	}

	if s.cacheExt != nil {
		go func(lastID string) {
			defer close(deltaCh)
			for {
				if streamCtx.Err() != nil {
					return
				}
				entries, rErr := s.cacheExt.ReadDeltaStream(streamCtx, tid, lastID, 200*time.Millisecond)
				if rErr != nil {
					if streamCtx.Err() != nil {
						return
					}
					select {
					case <-streamCtx.Done():
						return
					case <-time.After(100 * time.Millisecond):
						continue
					}
				}
				for _, entry := range entries {
					lastID = entry.ID
					select {
					case deltaCh <- entry:
					case <-streamCtx.Done():
						return
					}
				}
			}
		}(deltaCursor)
	} else {
		close(deltaCh)
	}

	pollTicker := time.NewTicker(s.ssePollInterval)
	defer pollTicker.Stop()
	keepaliveTicker := time.NewTicker(s.sseKeepaliveInterval)
	defer keepaliveTicker.Stop()
	lastDurableCheck := time.Now()

	for {
		// Prioritize durable terminal events (e.g. turn.cancelled / turn.succeeded) over a full deltaCh burst.
		if time.Since(lastDurableCheck) >= 120*time.Millisecond {
			if err := sendDurable(); err != nil {
				return
			}
			lastDurableCheck = time.Now()
		}
		select {
		case <-ctx.Done():
			return
		case <-s.shutdownCh:
			return
		case <-wakeCh:
			if err := sendDurable(); err != nil {
				return
			}
			lastDurableCheck = time.Now()
		case <-pollTicker.C:
			if err := sendDurable(); err != nil {
				return
			}
			lastDurableCheck = time.Now()
		case entry, ok := <-deltaCh:
			if !ok {
				deltaCh = nil
				continue
			}
			if err := sendDelta(entry); err != nil {
				return
			}
		case <-keepaliveTicker.C:
			if err := writeSSEKeepalive(w, fl); err != nil {
				return
			}
		}
	}
}

// Unified Inbox SSE: GET /v1/inbox/events
func (s *PublicServer) handleInboxEventsSSE(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	ctx := r.Context()

	fl := prepareSSE(w)
	wakeCh, unsubWake := s.subscribeWake(ctx, seams.WakeInboxChannel(p.UserID))
	defer unsubWake()
	seen := make(map[string]string) // item_id -> status

	sendUpdates := func(initial bool) error {
		statusFilter := ""
		if initial {
			statusFilter = "OPEN"
		}
		items, err := s.repo.ListUserInboxItems(ctx, p.UserID, statusFilter)
		if err != nil {
			return err
		}
		for _, item := range items {
			prevStatus, exists := seen[item.ItemID]
			if !exists && !initial && item.Status != "OPEN" {
				// Ignore historical already-closed items we never sent.
				seen[item.ItemID] = item.Status
				continue
			}
			if exists && prevStatus == item.Status {
				continue
			}
			seen[item.ItemID] = item.Status
			data, mErr := json.Marshal(item)
			if mErr != nil {
				continue
			}
			if wErr := writeSSEEvent(w, fl, item.ItemID, "inbox_item", data); wErr != nil {
				return wErr
			}
		}
		return nil
	}

	if err := sendUpdates(true); err != nil {
		return
	}

	pollTicker := time.NewTicker(s.ssePollInterval)
	defer pollTicker.Stop()
	keepaliveTicker := time.NewTicker(s.sseKeepaliveInterval)
	defer keepaliveTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-s.shutdownCh:
			return
		case <-wakeCh:
			if err := sendUpdates(false); err != nil {
				return
			}
		case <-pollTicker.C:
			if err := sendUpdates(false); err != nil {
				return
			}
		case <-keepaliveTicker.C:
			if err := writeSSEKeepalive(w, fl); err != nil {
				return
			}
		}
	}
}
