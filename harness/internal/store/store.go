// Package store owns the single-writer projection of session and thread events.
package store

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
)

type BotSummary struct {
	ID               string `json:"bot_id"`
	Slug             string `json:"slug"`
	IsPrimary        bool   `json:"is_primary"`
	Hidden           bool   `json:"hidden"`
	ThreadID         string `json:"thread_id"`
	Status           string `json:"status"`
	Model            string `json:"model,omitempty"`
	Instructions     string `json:"instructions,omitempty"`
	ProgressSummary  string `json:"progress_summary"`
	ThreadPreview    string `json:"thread_preview,omitempty"`
	ActiveSwarmCount int    `json:"active_swarm_count"`
}

type Workspace struct {
	ID     string `json:"workspace_id"`
	Status string `json:"status"`
	Label  string `json:"label"`
}

type PackageSyncState struct {
	PackageID   string `json:"package_id"`
	WorkspaceID string `json:"workspace_id"`
	Status      string `json:"status"` // SYNCING | SYNCED | FAILED
	Error       string `json:"error,omitempty"`
}

type InboxSummary struct {
	ItemID      string          `json:"item_id"`
	Kind        string          `json:"kind"`
	Title       string          `json:"title"`
	ThreadID    string          `json:"thread_id"`
	BotID       string          `json:"bot_id"`
	PayloadJSON json.RawMessage `json:"payload_json"`
}

type ChatMessage struct{ Role, Text string }
type UsageSnapshot struct {
	PromptTokens     int `json:"prompt_tokens"`
	CachedTokens     int `json:"cached_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	ReasoningTokens  int `json:"reasoning_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

type ThreadView struct {
	ActiveTurnID                  string
	ActiveTurnRev, Cursor         int64
	DeltaCursor                   string
	Messages                      []ChatMessage
	StreamingDraft, ActivityLabel string
	Usage                         UsageSnapshot
}

type UIState struct {
	Bots                           []BotSummary
	LocalWorkspace, CloudWorkspace Workspace
	PackageSyncs                   map[string]PackageSyncState
	OpenInbox                      []InboxSummary
	ActiveBotID, ActiveThreadID    string
	ThreadView
	DrawerOpen, SidebarCollapsed bool
	DrawerIndex, Cols, Rows      int
	FeedSeq                      int64
}

// Store's zero value is ready for use. Only snapshots cross the writer boundary.
type Store struct {
	state   UIState
	threads map[string]ThreadView
	workers map[string]map[string]bool
}

func (s *Store) Snapshot() UIState {
	v := s.state
	v.Bots = slices.Clone(v.Bots)
	v.Messages = slices.Clone(v.Messages)
	v.OpenInbox = slices.Clone(v.OpenInbox)
	if len(s.state.PackageSyncs) > 0 {
		v.PackageSyncs = make(map[string]PackageSyncState, len(s.state.PackageSyncs))
		for k, val := range s.state.PackageSyncs {
			v.PackageSyncs[k] = val
		}
	}
	for i := range v.OpenInbox {
		v.OpenInbox[i].PayloadJSON = slices.Clone(v.OpenInbox[i].PayloadJSON)
	}
	return v
}

type Action interface{ apply(*Store) }

func (s *Store) Reduce(a Action) { a.apply(s) }

type SelectBot struct{ BotID string }
type UserMessage struct{ Text string }

func (a UserMessage) apply(s *Store) {
	s.state.Messages = append(s.state.Messages, ChatMessage{Role: "user", Text: a.Text})
}

type ReplaceInbox []InboxSummary

func (a ReplaceInbox) apply(s *Store) { s.state.OpenInbox = slices.Clone(a); MoveDrawer{}.apply(s) }

type ToggleDrawer struct{}
type MoveDrawer struct{ By int }
type SetDimensions struct{ Cols, Rows int }
type ResetForResync struct {
	ThreadID string
	View     ThreadView
}

func (a SetDimensions) apply(s *Store) {
	s.state.Cols, s.state.Rows = a.Cols, a.Rows
	s.state.SidebarCollapsed = a.Cols < 96
}

func (ToggleDrawer) apply(s *Store) { s.state.DrawerOpen = !s.state.DrawerOpen }
func (a MoveDrawer) apply(s *Store) {
	v := &s.state
	v.DrawerIndex = max(0, min(len(v.OpenInbox)-1, v.DrawerIndex+a.By))
}

func (a ResetForResync) apply(s *Store) {
	if a.ThreadID != "" && a.ThreadID != s.state.ActiveThreadID {
		return
	}
	a.View.Messages = slices.Clone(a.View.Messages)
	s.state.ThreadView = a.View
}

func (s *Store) bot(id string) int {
	return slices.IndexFunc(s.state.Bots, func(b BotSummary) bool { return b.ID == id })
}

func (a SelectBot) apply(s *Store) {
	i := s.bot(a.BotID)
	if i < 0 {
		return
	}
	v := &s.state
	if s.threads == nil {
		s.threads = make(map[string]ThreadView)
	}
	if v.ActiveThreadID != "" {
		s.threads[v.ActiveThreadID] = v.ThreadView
	}
	v.ActiveBotID, v.ActiveThreadID = a.BotID, v.Bots[i].ThreadID
	v.ThreadView = s.threads[v.ActiveThreadID]
	delete(s.threads, v.ActiveThreadID)
}

// Event accepts session_feed, durable and delta envelopes. Bind threadless
// deltas to the originating subscription's ThreadID before dispatch.
type Event struct {
	Kind        string `json:"kind"`
	FeedSeq     int64  `json:"feed_seq"`
	Seq         int64  `json:"seq"`
	ThreadID    string `json:"thread_id"`
	TurnID      string `json:"turn_id"`
	Revision    int64  `json:"revision"`
	DeltaCursor string `json:"delta_cursor"`
	Text        string `json:"text"`
	UsageSnapshot
	TokensIn  int             `json:"tokens_in"`
	TokensOut int             `json:"tokens_out"`
	CacheRead int             `json:"cache_read_tokens"`
	Payload   json.RawMessage `json:"payload"`
}

func (e Event) apply(s *Store) {
	if e.FeedSeq > 0 && e.FeedSeq <= s.state.FeedSeq {
		return
	}
	switch e.Kind {
	case "bot.created", "bot.updated", "bot.progress", "bot.removed", "swarm.updated":
		s.roster(e)
	case "inbox.opened", "inbox.resolved", "inbox.cancelled":
		s.inbox(e)
	case "workspace.status":
		var p struct {
			Workspace
			ExecutionKind string `json:"execution_kind"`
		}
		if json.Unmarshal(e.Payload, &p) != nil {
			return
		}
		if p.Status == "RUNNING" {
			p.Status = "ONLINE"
		}
		switch strings.ToUpper(cmp.Or(p.ExecutionKind, p.Label)) {
		case "CLOUD":
			s.state.CloudWorkspace = p.Workspace
		case "LOCAL":
			s.state.LocalWorkspace = p.Workspace
		default:
			if p.ID != "" && p.ID == s.state.CloudWorkspace.ID {
				s.state.CloudWorkspace.Status = p.Status
			} else if p.ID != "" && p.ID == s.state.LocalWorkspace.ID {
				s.state.LocalWorkspace.Status = p.Status
			}
		}
	case "workspace.package.sync":
		var p PackageSyncState
		if json.Unmarshal(e.Payload, &p) != nil || p.PackageID == "" {
			return
		}
		if s.state.PackageSyncs == nil {
			s.state.PackageSyncs = make(map[string]PackageSyncState)
		}
		s.state.PackageSyncs[p.PackageID] = p
	default:
		s.thread(e)
		return
	}
	s.state.FeedSeq = max(e.FeedSeq, s.state.FeedSeq)
}

func (s *Store) roster(e Event) {
	var p struct {
		ID             string `json:"bot_id"`
		MainThreadID   string `json:"main_thread_id"`
		ThreadID       string `json:"thread_id"`
		Summary        string `json:"summary"`
		Lifecycle      string `json:"lifecycle_status"`
		ParentBotID    string `json:"parent_bot_id"`
		ParentThreadID string `json:"parent_thread_id"`
	}
	if json.Unmarshal(e.Payload, &p) != nil {
		return
	}
	v := &s.state
	p.ID = cmp.Or(p.ID, p.ParentBotID)
	p.ThreadID = cmp.Or(p.ParentThreadID, p.ThreadID, e.ThreadID)
	if p.ID == "" && p.ThreadID != "" {
		for _, b := range v.Bots {
			if b.ThreadID == p.ThreadID {
				p.ID = b.ID
				break
			}
		}
	}
	if p.ID == "" {
		return
	}
	i := s.bot(p.ID)
	if i < 0 {
		if e.Kind != "bot.created" && e.Kind != "bot.updated" {
			return
		}
		i = len(v.Bots)
		v.Bots = append(v.Bots, BotSummary{ID: p.ID, Status: "IDLE"})
	}
	b := v.Bots[i]
	switch e.Kind {
	case "bot.removed":
		v.Bots = slices.Delete(v.Bots, i, i+1)
		delete(s.workers, b.ID)
		delete(s.threads, b.ThreadID)
		if b.ID == v.ActiveBotID {
			v.ActiveBotID, v.ActiveThreadID, v.ThreadView = "", "", ThreadView{}
			for _, peer := range v.Bots {
				if peer.IsPrimary || (!peer.Hidden && v.ActiveBotID == "") {
					SelectBot{peer.ID}.apply(s)
				}
			}
		}
	case "swarm.updated":
		s.swarm(&v.Bots[i], e.Payload)
	default:
		// Decode over the previous value so a partial update can explicitly clear flags.
		if json.Unmarshal(e.Payload, &b) != nil {
			return
		}
		b.ProgressSummary = cmp.Or(p.Summary, b.ProgressSummary)
		b.ThreadID = cmp.Or(p.ThreadID, p.MainThreadID, b.ThreadID)
		if b.IsPrimary {
			for j := range v.Bots {
				v.Bots[j].IsPrimary = false
			}
		}
		switch status := cmp.Or(p.Lifecycle, b.Status); status {
		case "IDLE", "WAITING", "RUNNING", "REMOVING":
			b.Status = status
		default:
			b.Status = v.Bots[i].Status
		}
		v.Bots[i] = b
		if (v.ActiveBotID == "" && b.IsPrimary) || (v.ActiveBotID == b.ID && b.ThreadID != v.ActiveThreadID) {
			SelectBot{b.ID}.apply(s)
		}
	}
}

type worker struct {
	ID     string `json:"worker_id"`
	Status string `json:"status"`
}

func (w *worker) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '"' {
		return json.Unmarshal(data, &w.ID)
	}
	type object worker
	return json.Unmarshal(data, (*object)(w))
}

func (s *Store) swarm(b *BotSummary, data []byte) {
	var p struct {
		Workers, Cancelled []worker
		WorkerID           string `json:"worker_id"`
		Status             string
	}
	if json.Unmarshal(data, &p) != nil {
		return
	}
	if s.workers == nil {
		s.workers = make(map[string]map[string]bool)
	}
	active := s.workers[b.ID]
	if active == nil {
		active = make(map[string]bool)
		s.workers[b.ID] = active
	}
	for _, w := range p.Workers {
		switch w.Status {
		case "SUCCEEDED", "FAILED", "CANCELLED", "COMPLETED":
			delete(active, w.ID)
		default:
			if w.ID == "" {
				continue
			}
			active[w.ID] = true
		}
	}
	if p.WorkerID != "" {
		switch p.Status {
		case "RUNNING", "QUEUED":
			active[p.WorkerID] = true
		default:
			delete(active, p.WorkerID)
		}
	}
	for _, w := range p.Cancelled {
		delete(active, w.ID)
	}
	b.ActiveSwarmCount = len(active)
}

func (s *Store) inbox(e Event) {
	var p struct {
		InboxSummary
		ItemKind string `json:"item_kind"`
	}
	if json.Unmarshal(e.Payload, &p) != nil || p.ItemID == "" {
		return
	}
	p.Kind = cmp.Or(p.ItemKind, p.Kind)
	v := &s.state
	i := slices.IndexFunc(v.OpenInbox, func(it InboxSummary) bool { return it.ItemID == p.ItemID })
	if e.Kind == "inbox.opened" {
		if i < 0 {
			v.OpenInbox = append(v.OpenInbox, p.InboxSummary)
		} else {
			v.OpenInbox[i] = p.InboxSummary
		}
	} else if i >= 0 {
		v.OpenInbox = slices.Delete(v.OpenInbox, i, i+1)
		if i < v.DrawerIndex {
			v.DrawerIndex--
		}
		MoveDrawer{}.apply(s)
	}
}
