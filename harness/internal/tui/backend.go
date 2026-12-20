package tui

import (
	"context"
	"encoding/json"
	"time"

	"github.com/king-ly01/lyonex/internal/store"
	"github.com/king-ly01/lyonex/internal/ui"
)

// Backend owns the session and all I/O. Stream callbacks run until cancellation.
type Backend interface {
	InitialState(context.Context) (InitSnapshot, error)
	ListBots(context.Context) ([]BotItem, error)
	CreateBot(context.Context, string, string) (BotItem, error)
	ListInbox(context.Context) ([]InboxItem, error)
	LoadThreadHistory(context.Context, string, int) ([]HistoryEntry, error)
	StartPlane1(context.Context, func(FeedMsg))
	StartThreadStream(context.Context, string, int64, func(ThreadMsg))
	SubmitTurn(context.Context, string, string, string) (TurnStarted, error)
	SteerTurn(context.Context, string, string, string) error
	CancelTurn(context.Context, string, string) error
	ResolveInbox(context.Context, string, string, string, string) error
	ListModels(context.Context) ([]PickerOption, error)
	SwitchModel(context.Context, string, string) error
	SwitchWorkspaceMode(context.Context, string) (WorkspaceSummary, error)
	RunSlashFallback(context.Context, string) (string, bool, error)
}

type BotItem = store.BotSummary
type InboxItem struct {
	ItemID, Kind, Title, ThreadID, BotID string
	PayloadJSON                          json.RawMessage
	AutoAllowed                          bool
}
type WorkspaceSummary struct {
	Mode, ThreadID string
	Local, Cloud   store.Workspace
}
type Session struct {
	BotID, Slug, ThreadID, Model, Theme, Density, Lang string
	Workspace                                          WorkspaceSummary
}
type InitSnapshot struct {
	Session
	Bots               []BotItem
	Inbox              []InboxItem
	History            []HistoryEntry
	Capabilities       map[string]bool
	Commands           []ui.SlashCommand
	AutoApprove, Color bool
}
type PickerOption struct{ Label, Value string }
type HistoryEntry struct {
	Seq        int64
	Role, Text string
	Tool       *ToolCallView
}
type TurnStarted struct {
	TurnID string
	Cursor int64
}
type FeedMsg struct {
	Kind, ThreadID string
	Payload        json.RawMessage
	Err            error
}
type ThreadMsg struct {
	Kind, ThreadID, TurnID, StepID, Text string
	Seq                                  int64
	Payload                              json.RawMessage
	History                              []HistoryEntry
	Usage                                *store.UsageSnapshot
	Err                                  error
}
type ToolCallView struct {
	ID, Name, Args, Output, Spinner string
	Started                         time.Time
	Elapsed                         time.Duration
	Done, IsError                   bool
	Completed, Total                int
}
