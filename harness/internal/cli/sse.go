package cli

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/king-ly01/lyon-harness/internal/store"
)

// ErrStopStream may be returned by SSE callbacks to end streaming cleanly with nil error.
var ErrStopStream = errors.New("stop sse stream")

// SessionFeedEvent is a Plane-1 event delivered on GET /v1/sessions/{sid}/events.
type SessionFeedEvent struct {
	ThreadID   string          `json:"thread_id"`
	FeedSeq    int64           `json:"feed_seq"`
	SessionID  string          `json:"session_id"`
	Kind       string          `json:"kind"`
	Payload    json.RawMessage `json:"payload"`
	OccurredAt time.Time       `json:"occurred_at"`
}

// DurableThreadEvent is a persistent Plane-2 event (event: durable).
type DurableThreadEvent struct {
	Revision   int64                `json:"revision,omitempty"`
	Usage      *store.UsageSnapshot `json:"usage,omitempty"`
	Seq        int64                `json:"seq"`
	ThreadID   string               `json:"thread_id"`
	TurnID     string               `json:"turn_id,omitempty"`
	RunID      string               `json:"run_id,omitempty"`
	StepID     string               `json:"step_id,omitempty"`
	Kind       string               `json:"kind"`
	Status     string               `json:"status,omitempty"`
	Payload    json.RawMessage      `json:"payload,omitempty"`
	OccurredAt time.Time            `json:"occurred_at,omitempty"`
}

// ThreadDeltaEvent is an ephemeral Plane-2 event (event: delta).
type ThreadDeltaEvent struct {
	DeltaID string `json:"delta_id,omitempty"`
	store.UsageSnapshot
	TurnID          string          `json:"turn_id,omitempty"`
	StepID          string          `json:"step_id,omitempty"`
	Kind            string          `json:"kind"`
	Text            string          `json:"text,omitempty"`
	TokensIn        int             `json:"tokens_in,omitempty"`
	TokensOut       int             `json:"tokens_out,omitempty"`
	CacheReadTokens int             `json:"cache_read_tokens,omitempty"`
	WorkspaceID     string          `json:"workspace_id,omitempty"`
	Paths           []string        `json:"paths,omitempty"`
	Payload         json.RawMessage `json:"payload,omitempty"`
}

// ThreadResyncEvent instructs the client to re-fetch the thread projection snapshot (event: resync).
type ThreadResyncEvent struct {
	// The callback sets Snapshot to replace both resume positions, including zero.
	Snapshot    *ThreadSnapshot `json:"-"`
	Reason      string          `json:"reason"`
	SnapshotURL string          `json:"snapshot_url,omitempty"`
}

// ThreadSSEFrame wraps any Plane-2 frame received from GET /v1/threads/{tid}/events.
type ThreadSSEFrame struct {
	EventType string // "durable" | "delta" | "resync"
	ID        string
	Durable   *DurableThreadEvent
	Delta     *ThreadDeltaEvent
	Resync    *ThreadResyncEvent
	RawData   string
}

// SSEEvent represents a Server-Sent Event frame delivered by GET /v1/inbox/events.
type SSEEvent struct {
	ID        string
	EventType string
	Data      string
	Item      *InboxItem
}

type rawSSEMessage struct {
	ID    string
	Event string
	Data  string
	Retry int
}

// parseSSEStream reads standard Server-Sent Events using bufio.Reader (no 64KB scanner line cap).
func parseSSEStream(r io.Reader, onMsg func(rawSSEMessage) error) error {
	br := bufio.NewReaderSize(r, 32*1024)
	var (
		id       string
		event    string
		dataBuf  []string
		retryMs  int
		hasField bool
	)

	dispatch := func() error {
		if !hasField {
			return nil
		}
		msg := rawSSEMessage{
			ID:    id,
			Event: event,
			Data:  strings.Join(dataBuf, "\n"),
			Retry: retryMs,
		}
		event = ""
		dataBuf = dataBuf[:0]
		retryMs = 0
		hasField = false
		if msg.Data == "" && msg.Event == "" && msg.ID == "" {
			return nil
		}
		return onMsg(msg)
	}

	for {
		line, err := br.ReadString('\n')
		if len(line) > 0 {
			line = strings.TrimRight(line, "\r\n")
			if line == "" {
				if derr := dispatch(); derr != nil {
					return derr
				}
			} else if strings.HasPrefix(line, ":") {
				// SSE comment / keepalive; ignore.
			} else {
				field, val, found := strings.Cut(line, ":")
				if found && strings.HasPrefix(val, " ") {
					val = val[1:]
				}
				switch field {
				case "id":
					if !strings.ContainsRune(val, '\x00') {
						id = val
						hasField = true
					}
				case "event":
					event = val
					hasField = true
				case "data":
					dataBuf = append(dataBuf, val)
					hasField = true
				case "retry":
					if n, perr := strconv.Atoi(strings.TrimSpace(val)); perr == nil && n >= 0 {
						retryMs = n
					}
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				if derr := dispatch(); derr != nil {
					return derr
				}
				return io.EOF
			}
			return err
		}
	}
}

func (c *Client) reconnectBounds() (time.Duration, time.Duration) {
	minD := c.ReconnectMinDelay
	if minD <= 0 {
		minD = 250 * time.Millisecond
	}
	maxD := c.ReconnectMaxDelay
	if maxD < minD {
		maxD = minD * 10
	}
	return minD, maxD
}

func (c *Client) openSSE(ctx context.Context, path, lastEventID string) (*http.Response, error) {
	fullURL := strings.TrimRight(c.BaseURL, "/") + path
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Cache-Control", "no-cache")
	if lastEventID != "" {
		req.Header.Set("Last-Event-ID", lastEventID)
	}
	if tok := c.bearerFor(path); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := c.streamClient().Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		apiErr := &APIError{StatusCode: resp.StatusCode}
		_ = json.Unmarshal(raw, apiErr)
		if apiErr.Message == "" {
			apiErr.Message = strings.TrimSpace(string(raw))
		}
		if apiErr.Message == "" {
			apiErr.Message = http.StatusText(resp.StatusCode)
		}
		return nil, apiErr
	}
	return resp, nil
}

// StreamSessionEvents subscribes to Plane-1 GET /v1/sessions/{sid}/events with automatic
// Last-Event-ID reconnection until ctx cancels or onEvent returns ErrStopStream/an error.
func (c *Client) StreamSessionEvents(ctx context.Context, sessionID string, cursor int64, onEvent func(SessionFeedEvent) error) error {
	return c.streamFeed(ctx, fmt.Sprintf("/v1/sessions/%s/events", url.PathEscape(sessionID)), cursor, false, onEvent)
}

// StreamInboxEvents subscribes to GET /v1/inbox/events with automatic Last-Event-ID
// reconnection until ctx cancels or a terminal HTTP error occurs.
func (c *Client) StreamInboxEvents(ctx context.Context, onEvent func(SSEEvent)) error {
	lastID := ""
	minDelay, maxDelay := c.reconnectBounds()
	backoff := minDelay

	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		resp, err := c.openSSE(ctx, "/v1/inbox/events", lastID)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if isTerminalHTTPStatus(err) {
				return err
			}
			if werr := sleepContext(ctx, backoff); werr != nil {
				return werr
			}
			backoff = nextBackoff(backoff, maxDelay)
			continue
		}

		backoff = minDelay
		streamErr := parseSSEStream(resp.Body, func(msg rawSSEMessage) error {
			if msg.Retry > 0 {
				backoff = time.Duration(msg.Retry) * time.Millisecond
			}
			if msg.ID != "" {
				lastID = msg.ID
			}
			if msg.Data == "" {
				return nil
			}
			evType := strings.TrimSpace(msg.Event)
			if evType == "" {
				evType = "inbox_item"
			}
			evt := SSEEvent{
				ID:        msg.ID,
				EventType: evType,
				Data:      msg.Data,
			}
			if evType == "inbox_item" {
				var item InboxItem
				if err := json.Unmarshal([]byte(msg.Data), &item); err == nil && item.ItemID != "" {
					evt.Item = &item
				}
			}
			if onEvent != nil {
				onEvent(evt)
			}
			if ctx.Err() != nil {
				return ErrStopStream
			}
			return nil
		})
		_ = resp.Body.Close()

		if errors.Is(streamErr, ErrStopStream) {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if werr := sleepContext(ctx, backoff); werr != nil {
			return werr
		}
		backoff = nextBackoff(backoff, maxDelay)
	}
}

func (c *Client) StreamUserEvents(ctx context.Context, cursor int64, onEvent func(SessionFeedEvent) error) error {
	err := c.streamFeed(ctx, "/v1/events", cursor, false, onEvent)
	if isNotFoundErr(err) && c.SessionID != "" {
		return c.StreamSessionEvents(ctx, c.SessionID, cursor, onEvent)
	}
	return err
}

// StreamUserEventsFromTail subscribes to Plane-1 GET /v1/events?from=tail so newly
// opened sessions do not replay historical account-level approvals or feed events.
func (c *Client) StreamUserEventsFromTail(ctx context.Context, onEvent func(SessionFeedEvent) error) error {
	err := c.streamFeed(ctx, "/v1/events", 0, true, onEvent)
	if isNotFoundErr(err) && c.SessionID != "" {
		return c.streamFeed(ctx, fmt.Sprintf("/v1/sessions/%s/events", url.PathEscape(c.SessionID)), 0, true, onEvent)
	}
	return err
}

func (c *Client) streamFeed(ctx context.Context, endpoint string, cursor int64, fromTail bool, onEvent func(SessionFeedEvent) error) error {
	lastID := ""
	if cursor > 0 {
		lastID = strconv.FormatInt(cursor, 10)
	}
	minDelay, maxDelay := c.reconnectBounds()
	backoff := minDelay

	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		path := endpoint
		if cursor > 0 {
			path += "?cursor=" + strconv.FormatInt(cursor, 10)
		} else if fromTail {
			path += "?from=tail"
		}
		resp, err := c.openSSE(ctx, path, lastID)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if isTerminalHTTPStatus(err) {
				return err
			}
			if werr := sleepContext(ctx, backoff); werr != nil {
				return werr
			}
			backoff = nextBackoff(backoff, maxDelay)
			continue
		}

		backoff = minDelay
		streamErr := parseSSEStream(resp.Body, func(msg rawSSEMessage) error {
			if msg.Retry > 0 {
				backoff = time.Duration(msg.Retry) * time.Millisecond
			}
			if msg.Data == "" {
				return nil
			}
			var evt SessionFeedEvent
			if err := json.Unmarshal([]byte(msg.Data), &evt); err != nil {
				return nil
			}
			if msg.ID != "" {
				lastID = msg.ID
				if seq, perr := strconv.ParseInt(msg.ID, 10, 64); perr == nil && seq > cursor {
					cursor = seq
				}
			}
			if evt.FeedSeq > cursor {
				cursor = evt.FeedSeq
				lastID = strconv.FormatInt(evt.FeedSeq, 10)
			}
			if onEvent != nil {
				if cbErr := onEvent(evt); cbErr != nil {
					if errors.Is(cbErr, ErrStopStream) {
						return ErrStopStream
					}
					return &sseCallbackError{err: cbErr}
				}
			}
			return nil
		})
		_ = resp.Body.Close()

		if errors.Is(streamErr, ErrStopStream) {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if isCallbackError(streamErr) {
			var ce *sseCallbackError
			if errors.As(streamErr, &ce) {
				return ce.err
			}
			return streamErr
		}
		if werr := sleepContext(ctx, backoff); werr != nil {
			return werr
		}
		backoff = nextBackoff(backoff, maxDelay)
	}
}

// StreamThreadEvents subscribes to Plane-2 GET /v1/threads/{tid}/events handling
// event: durable, event: delta, and event: resync with automatic Last-Event-ID reconnect.
func (c *Client) StreamThreadEvents(ctx context.Context, threadID string, cursor int64, onFrame func(ThreadSSEFrame) error) error {
	return c.streamThread(ctx, threadID, cursor, "", onFrame)
}
func (c *Client) streamThread(ctx context.Context, threadID string, cursor int64, deltaCursor string, onFrame func(ThreadSSEFrame) error) error {
	lastID := ""
	if cursor > 0 {
		lastID = strconv.FormatInt(cursor, 10)
	}
	minDelay, maxDelay := c.reconnectBounds()
	backoff := minDelay

	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		path := fmt.Sprintf("/v1/threads/%s/events", url.PathEscape(threadID))
		q := url.Values{}
		if cursor > 0 {
			q.Set("cursor", strconv.FormatInt(cursor, 10))
		}
		if deltaCursor != "" {
			q.Set("delta_cursor", deltaCursor)
		}
		if len(q) > 0 {
			path += "?" + q.Encode()
		}
		resp, err := c.openSSE(ctx, path, lastID)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if isTerminalHTTPStatus(err) {
				return err
			}
			if werr := sleepContext(ctx, backoff); werr != nil {
				return werr
			}
			backoff = nextBackoff(backoff, maxDelay)
			continue
		}

		backoff = minDelay
		streamErr := parseSSEStream(resp.Body, func(msg rawSSEMessage) error {
			if msg.Retry > 0 {
				backoff = time.Duration(msg.Retry) * time.Millisecond
			}
			if msg.Data == "" {
				return nil
			}
			evType := strings.TrimSpace(msg.Event)
			if evType == "" {
				evType = "durable"
			}
			frame := ThreadSSEFrame{
				EventType: evType,
				ID:        msg.ID,
				RawData:   msg.Data,
			}

			switch evType {
			case "durable":
				var d DurableThreadEvent
				if err := json.Unmarshal([]byte(msg.Data), &d); err == nil {
					if strings.HasPrefix(d.Kind, "turn.") && d.Usage == nil {
						if u := parseUsageFromPayload(d.Payload); u != nil {
							d.Usage = u
						}
					}
					frame.Durable = &d
					if d.Seq > cursor {
						cursor = d.Seq
						lastID = strconv.FormatInt(d.Seq, 10)
					}
				}
				if msg.ID != "" {
					lastID = msg.ID
					if seq, perr := strconv.ParseInt(msg.ID, 10, 64); perr == nil && seq > cursor {
						cursor = seq
					}
				}
			case "delta":
				var dl ThreadDeltaEvent
				if err := json.Unmarshal([]byte(msg.Data), &dl); err == nil {
					// Support both flat fields (per spec §4.2) and nested payload fields.
					hydrateDeltaFromPayload(&dl)
					if dl.DeltaID != "" {
						if store.Replayed(dl.DeltaID, deltaCursor) {
							return nil
						}
						deltaCursor = dl.DeltaID
					}
					frame.Delta = &dl
				}
			case "resync":
				var rs ThreadResyncEvent
				if err := json.Unmarshal([]byte(msg.Data), &rs); err == nil {
					frame.Resync = &rs
				}
			default:
				// Treat unknown event types gracefully by inspecting payload.
				var d DurableThreadEvent
				if err := json.Unmarshal([]byte(msg.Data), &d); err == nil && d.Kind != "" {
					frame.Durable = &d
				}
				if msg.ID != "" {
					lastID = msg.ID
				}
			}

			if onFrame != nil {
				if cbErr := onFrame(frame); cbErr != nil {
					if errors.Is(cbErr, ErrStopStream) {
						return ErrStopStream
					}
					return &sseCallbackError{err: cbErr}
				}
			}
			if frame.Resync != nil && frame.Resync.Snapshot != nil {
				snap := frame.Resync.Snapshot
				cursor, deltaCursor = snap.LastSeq, snap.DeltaCursor
				lastID = ""
				if cursor > 0 {
					lastID = strconv.FormatInt(cursor, 10)
				}
			}
			return nil
		})
		_ = resp.Body.Close()

		if errors.Is(streamErr, ErrStopStream) {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if isCallbackError(streamErr) {
			var ce *sseCallbackError
			if errors.As(streamErr, &ce) {
				return ce.err
			}
			return streamErr
		}
		if werr := sleepContext(ctx, backoff); werr != nil {
			return werr
		}
		backoff = nextBackoff(backoff, maxDelay)
	}
}

type wireUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	TokensIn         int `json:"tokens_in"`
	CachedTokens     int `json:"cached_tokens"`
	CacheReadTokens  int `json:"cache_read_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TokensOut        int `json:"tokens_out"`
	ReasoningTokens  int `json:"reasoning_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

func (w wireUsage) toSnapshot() *store.UsageSnapshot {
	snap := store.UsageSnapshot{
		PromptTokens:     cmp.Or(w.PromptTokens, w.TokensIn),
		CachedTokens:     cmp.Or(w.CachedTokens, w.CacheReadTokens),
		CompletionTokens: cmp.Or(w.CompletionTokens, w.TokensOut),
		ReasoningTokens:  w.ReasoningTokens,
		TotalTokens:      w.TotalTokens,
	}
	if snap.TotalTokens == 0 {
		snap.TotalTokens = snap.PromptTokens + snap.CompletionTokens
	}
	if snap == (store.UsageSnapshot{}) {
		return nil
	}
	return &snap
}

func parseUsageFromPayload(raw json.RawMessage) *store.UsageSnapshot {
	if len(raw) == 0 {
		return nil
	}
	var p struct {
		wireUsage
		Usage *wireUsage `json:"usage"`
	}
	if json.Unmarshal(raw, &p) != nil {
		return nil
	}
	if p.Usage != nil {
		if snap := p.Usage.toSnapshot(); snap != nil {
			return snap
		}
	}
	return p.wireUsage.toSnapshot()
}

func hydrateDeltaFromPayload(dl *ThreadDeltaEvent) {
	var p ThreadDeltaEvent
	if len(dl.Payload) > 0 {
		_ = json.Unmarshal(dl.Payload, &p)
	}
	dl.DeltaID = cmp.Or(dl.DeltaID, p.DeltaID)
	dl.PromptTokens = cmp.Or(dl.PromptTokens, p.PromptTokens, dl.TokensIn, p.TokensIn)
	dl.CompletionTokens = cmp.Or(dl.CompletionTokens, p.CompletionTokens, dl.TokensOut, p.TokensOut)
	dl.CachedTokens = cmp.Or(dl.CachedTokens, p.CachedTokens, dl.CacheReadTokens, p.CacheReadTokens)
	dl.ReasoningTokens = cmp.Or(dl.ReasoningTokens, p.ReasoningTokens)
	dl.TotalTokens = cmp.Or(dl.TotalTokens, p.TotalTokens, dl.PromptTokens+dl.CompletionTokens)
	dl.TokensIn, dl.TokensOut, dl.CacheReadTokens = dl.PromptTokens, dl.CompletionTokens, dl.CachedTokens
	if dl.Text == "" && p.Text != "" {
		dl.Text = p.Text
	}
	if dl.WorkspaceID == "" && p.WorkspaceID != "" {
		dl.WorkspaceID = p.WorkspaceID
	}
	if len(dl.Paths) == 0 && len(p.Paths) > 0 {
		dl.Paths = p.Paths
	}
}

type sseCallbackError struct {
	err error
}

func (e *sseCallbackError) Error() string { return e.err.Error() }
func (e *sseCallbackError) Unwrap() error { return e.err }

func isCallbackError(err error) bool {
	var ce *sseCallbackError
	return errors.As(err, &ce)
}

func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func nextBackoff(cur, maxD time.Duration) time.Duration {
	cur *= 2
	if cur > maxD {
		return maxD
	}
	return cur
}
