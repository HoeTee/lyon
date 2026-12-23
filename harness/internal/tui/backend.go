package tui

import (
	"context"
	"encoding/json"
	"time"

	"github.com/king-ly01/lyon-harness/internal/store"
	"github.com/king-ly01/lyon-harness/internal/ui"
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
	ReconcileStep(context.Context, string, string, string, string) error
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
	BotID, Slug, ThreadID, Model, Theme, Density, Lang, Effort string
	ShowThinking                                               bool
	Username, UserRole, ActiveRepo, Version                    string
	Workspace                                                  WorkspaceSummary
}

// SessionItem describes a historical session for the /resume picker modal.
type SessionItem struct {
	SessionID          string
	Status             string
	DefaultWorkspaceID string
	CloudWorkspaceID   string
	CreatedAt          string
	Preview            string `json:"preview,omitempty"`
}

// SessionBackend is an optional Backend extension for /new and /resume session switching.
type SessionBackend interface {
	CreateNewSession(ctx context.Context) (Session, error)
	ListSessions(ctx context.Context) ([]SessionItem, error)
	ResumeSession(ctx context.Context, sessionID string) (Session, error)
}

// SettingsUpdate carries UI preference updates persisted to ~/.config/lyonbruv/config.json.
type SettingsUpdate struct {
	Theme        string
	Density      string
	Lang         string
	ShowThinking bool
	Effort       string
}

// SettingsBackend is an optional Backend extension for /settings persistence.
type SettingsBackend interface {
	SaveSettings(ctx context.Context, upd SettingsUpdate) error
}

// ProviderPresetOption describes an OpenAI-compatible model provider preset returned by GET /v1/providers/presets.
type ProviderPresetOption struct {
	ID            string
	Name          string
	BaseURL       string
	APIType       string
	RequiresKey   bool
	Description   string
	DefaultModels []string
}

// ProviderProbeResult carries connectivity check & auto-discovered model IDs from POST /v1/providers/probe.
type ProviderProbeResult struct {
	OK               bool
	Method           string
	LatencyMs        int64
	DiscoveredModels []string
	Note             string
	Error            string
}

// ConnectProviderReq submits a new/updated provider + selected model IDs to POST /v1/providers.
type ConnectProviderReq struct {
	Name            string
	Slug            string
	Preset          string
	Scope           string // USER | GLOBAL
	BaseURL         string
	APIType         string
	APIKey          string
	ModelIDs        []string
	SetDefaultModel string
	ContextWindow   int
}

// PlatformBackend is an optional Backend extension for Phase 1 /connect & /model management.
type PlatformBackend interface {
	ListProviderPresets(context.Context) ([]ProviderPresetOption, error)
	ProbeProvider(ctx context.Context, baseURL, apiKey, apiType, testModel string) (ProviderProbeResult, error)
	UpsertProvider(ctx context.Context, req ConnectProviderReq) ([]string, error)
	SetDefaultModel(ctx context.Context, modelID string) error
	DeleteModel(ctx context.Context, modelID string) error
}

// MarketPresetItem describes a curated capability card in the /market modal.
type MarketPresetItem struct {
	ID               string
	Name             string
	DisplayName      string
	Kind             string
	Description      string
	SourceRef        string
	Installed        bool
	InstalledVersion string
	SkillCount       int
	SyncStatus       string
}

// MarketPackageItem describes an installed user/global capability package.
type MarketPackageItem struct {
	PackageID   string
	Kind        string
	Scope       string
	DisplayName string
	SourceRef   string
	Version     string
	SkillCount  int
	SyncStatus  string
}

// MarketInstallOption submits a preset, GitHub repo, generic URL, or remote MCP installation.
type MarketInstallOption struct {
	PresetID       string
	GitHubRef      string
	SourceURL      string
	MCPURL         string
	MCPName        string
	MCPTransport   string
	MCPServersJSON json.RawMessage
	AuthToken      string
	Scope          string
}

// MarketBackend is an optional Backend extension for the /market capability modal.
type MarketBackend interface {
	ListMarketPresets(context.Context) ([]MarketPresetItem, error)
	ListMarketPackages(context.Context) ([]MarketPackageItem, error)
	InstallMarketPackage(context.Context, MarketInstallOption) (MarketPackageItem, int, error)
	RemoveMarketPackage(context.Context, string) error
}

// SkillItem describes a cloud/installed skill or a local workspace SKILL.md discovered on disk.
type SkillItem struct {
	SkillID     string
	Name        string
	Slug        string
	Description string
	Version     string
	BindMode    string // ATTACHED | PINNED_ALWAYS | DISABLED | ""
	IsLocal     bool
	LocalPath   string
	LocalSource string
	BodyMD      string
}

// SkillBackend is an optional Backend extension for interactive /skill management and local SKILL.md sync.
type SkillBackend interface {
	ListSkills(ctx context.Context, botID string) ([]SkillItem, error)
	CreateSkill(ctx context.Context, name, description, bodyMD string) (SkillItem, error)
	BindBotSkill(ctx context.Context, botID, skillID, mode string) error
	InstallSkillURL(ctx context.Context, rawURL string) (string, error)
	AddLocalSkillFile(ctx context.Context, path string) (SkillItem, error)
	SyncLocalSkills(ctx context.Context) (int, error)
}

// MCPServerItem describes a connected/installed MCP server for the /mcp modal.
type MCPServerItem struct {
	ServerID           string
	Name               string
	Transport          string
	EndpointURL        string
	Placement          string
	EffectivePlacement string
	Enabled            bool
	Status             string
}

// MCPBackend is an optional Backend extension for interactive /mcp management.
type MCPBackend interface {
	ListMCPServers(ctx context.Context) ([]MCPServerItem, error)
	InstallMCPURL(ctx context.Context, rawURL, name string, useSourceURL bool) (string, error)
	DeleteMCPServer(ctx context.Context, serverID string) error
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
	Waiting                         bool
	WaitReason                      string
	Completed, Total                int
}
