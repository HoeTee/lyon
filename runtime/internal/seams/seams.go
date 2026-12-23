package seams

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
)

var (
	ErrFenced                      = errors.New("lease fenced")
	ErrForbidden                   = errors.New("forbidden")
	ErrNotFound                    = errors.New("not found")
	ErrConflict                    = errors.New("conflict")
	ErrQuotaExceeded               = errors.New("quota exceeded")
	ErrWorkspaceOffline            = errors.New("workspace offline")
	ErrWorkspaceOfflinePreDispatch = fmt.Errorf("%w: not dispatched", ErrWorkspaceOffline)
	ErrParked                      = errors.New("turn parked")
)

type Origin string

const (
	OriginHuman Origin = "HUMAN_ORIGIN"
	OriginBot   Origin = "BOT_ORIGIN"
)

type Principal struct {
	UserID string
	Role   string // "user" | "admin"
	Origin Origin
	BotID  string
}

type SessionFeedEvent struct {
	FeedSeq    int64           `json:"feed_seq"`
	SessionID  string          `json:"session_id"`
	Kind       string          `json:"kind"`
	Payload    json.RawMessage `json:"payload"`
	OccurredAt time.Time       `json:"occurred_at"`
}

type DeltaEvent struct {
	TurnID  string          `json:"turn_id,omitempty"`
	StepID  string          `json:"step_id,omitempty"`
	Kind    string          `json:"kind"`
	Payload json.RawMessage `json:"payload"`
}

// 1. ChannelAdapter: REST + Dual-Plane SSE / CLI / future IM adapters.
type ChannelAdapter interface {
	Name() string
	PublishSessionEvent(ctx context.Context, sessionID string, evt SessionFeedEvent) error
	PublishThreadDelta(ctx context.Context, threadID string, delta DeltaEvent) error
}

// 2. AuthAndRBAC: APIKey/JWT + user isolation + HUMAN_ORIGIN guard.
type AuthAndRBAC interface {
	Authenticate(ctx context.Context, bearer string) (Principal, error)
	RequireHumanOrigin(p Principal) error
	AuthorizeResource(ctx context.Context, p Principal, kind, resourceID string) error
}

type PolicyDecision string

const (
	PolicyAllow            PolicyDecision = "ALLOW"
	PolicyAsk              PolicyDecision = "ASK"
	PolicyDeny             PolicyDecision = "DENY"
	PolicyFailClosedWorker PolicyDecision = "FAIL_CLOSED_WORKER"
)

type PolicyEvalReq struct {
	UserID        string
	SessionID     string
	ThreadID      string
	ThreadKind    string // BOT_MAIN | SWARM_WORKER | FORK
	ExecutionKind string // LOCAL | CLOUD
	PolicyProfile string
	ToolName      string
	ArgsJSON      json.RawMessage
}

type InboxItemSpec struct {
	UserID      string
	SessionID   string
	ThreadID    string
	BotID       string
	Kind        string // APPROVAL | QUESTION | MCP_TRUST | UNKNOWN_RECONCILE | BOT_ESCALATION
	Priority    int
	DedupKey    string
	Title       string
	PayloadJSON json.RawMessage
	LineageJSON json.RawMessage
}

// 3. PolicyAndApproval: declarative YAML rules + unified Needs You inbox.
type PolicyAndApproval interface {
	Evaluate(ctx context.Context, req PolicyEvalReq) (PolicyDecision, error)
	OpenInboxItem(ctx context.Context, item InboxItemSpec) (itemID string, err error)
	ResolveInboxItem(ctx context.Context, p Principal, itemID string, resolution []byte) error
}

type WorkspaceSpec struct {
	WorkspaceID   string
	UserID        string
	SessionID     string
	ExecutionKind string // LOCAL | CLOUD
	Provisioner   string // k8s-pod | incus | local-daemon
	ImageProfile  string // dev | browser
	TunnelAddr    string
	PairToken     string
}

type WorkspaceEndpoint struct {
	WorkspaceID string
	InstanceRef string
	Status      string
}

// 4. WorkspaceProvisioner: K8sPod / Incus / LocalDaemonRegistry.
type WorkspaceProvisioner interface {
	Kind() string
	EnsureRunning(ctx context.Context, ws WorkspaceSpec) (WorkspaceEndpoint, error)
	Hibernate(ctx context.Context, workspaceID string) error
	Destroy(ctx context.Context, workspaceID string) error
}

type ModelInfo struct {
	ID            string `json:"id"`
	Provider      string `json:"provider"`
	API           string `json:"api"`
	DisplayName   string `json:"display_name,omitempty"`
	ProviderID    string `json:"provider_id,omitempty"`
	ProviderName  string `json:"provider_name,omitempty"`
	UpstreamModel string `json:"upstream_model,omitempty"`
	ContextWindow int    `json:"context_window,omitempty"`
	IsDefault     bool   `json:"is_default,omitempty"`
	Scope         string `json:"scope,omitempty"`
	Source        string `json:"source,omitempty"`
	KeyHint       string `json:"key_hint,omitempty"`
}

type ChatMessage struct {
	ImageDataURLs    []string        `json:"image_data_urls,omitempty"`
	Role             string          `json:"role"`
	Content          string          `json:"content,omitempty"`
	ReasoningContent string          `json:"reasoning_content,omitempty"`
	ReasoningSource  string          `json:"reasoning_source,omitempty"`
	ToolCallID       string          `json:"tool_call_id,omitempty"`
	Name             string          `json:"name,omitempty"`
	ToolCalls        []ModelToolCall `json:"tool_calls,omitempty"`
}

type ModelToolDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type ModelToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type ModelReq struct {
	UserID          string         `json:"user_id"`
	BotID           string         `json:"bot_id,omitempty"`
	ThreadID        string         `json:"thread_id"`
	Model           string         `json:"model"`
	ReasoningEffort string         `json:"reasoning_effort,omitempty"`
	Messages        []ChatMessage  `json:"messages"`
	Tools           []ModelToolDef `json:"tools,omitempty"`
}

type ModelChunk struct {
	CachedTokens    int `json:"cached_tokens,omitempty"`
	ReasoningTokens int `json:"reasoning_tokens,omitempty"`
	TotalTokens     int `json:"total_tokens,omitempty"`

	Kind string `json:"kind"` // text | thinking | usage
	Text string `json:"text,omitempty"`
	In   int    `json:"tokens_in,omitempty"`
	Out  int    `json:"tokens_out,omitempty"`
}

type ModelUsage struct {
	TokensIn        int `json:"tokens_in"`
	TokensOut       int `json:"tokens_out"`
	CachedTokens    int `json:"cached_tokens"`
	ReasoningTokens int `json:"reasoning_tokens"`
	TotalTokens     int `json:"total_tokens"`
}

type ModelResp struct {
	ReasoningTokens int `json:"reasoning_tokens"`
	TotalTokens     int `json:"total_tokens"`

	Text            string          `json:"text"`
	Thinking        string          `json:"thinking,omitempty"`
	ReasoningSource string          `json:"reasoning_source,omitempty"`
	ToolCalls       []ModelToolCall `json:"tool_calls,omitempty"`
	TokensIn        int             `json:"tokens_in"`
	TokensOut       int             `json:"tokens_out"`
	CachedTokens    int             `json:"cached_tokens"`
	CostMicros      int64           `json:"cost_micros"`
}

// 5. ModelProvider: Brain calls Control Plane :8081 AI Gateway (zero LLM key in Brain).
type ModelProvider interface {
	ListModels(ctx context.Context, userID string) ([]ModelInfo, error)
	StreamChat(ctx context.Context, req ModelReq, onChunk func(ModelChunk) error) (*ModelResp, error)
}

// ReloadableModelProvider is implemented by dynamic model registries that support
// cross-replica hot reload without process restarts.
type ReloadableModelProvider interface {
	ModelProvider
	NotifyReload(ctx context.Context) error
}

type DaemonResult struct {
	ExitCode     int32
	Status       string
	RemoteHandle string
	OutputOffset uint64
	ETag         string
	ArtifactID   string
	PayloadJSON  []byte
	ErrorCode    string
	ErrorMessage string
	CwdState     string
}

type StepProbeResult struct {
	Status       string // COMPLETED | RUNNING | FAILED | CANCELLED | NOT_FOUND
	ExitCode     int32
	RemoteHandle string
	OutputOffset uint64
	ArtifactID   string
	PayloadJSON  []byte
}

// 6. ExecHost: dispatches HostFrame via TunnelRelay to target Control Plane / ws-daemon.
type ExecHost interface {
	Call(ctx context.Context, workspaceID string, frame *handsv1.HostFrame) (*DaemonResult, error)
	QueryStep(ctx context.Context, workspaceID, threadID string, leaseEpoch int64, stepID string) (*StepProbeResult, error)
	Cancel(ctx context.Context, workspaceID, threadID, stepID string) error
}

type LeasedThread struct {
	ThreadID   string
	UserID     string
	SessionID  string
	LeaseEpoch int64
}

// Tx abstracts a scoped database transaction (PG or in-memory test double).
type Tx interface {
	Exec(ctx context.Context, sql string, args ...any) (int64, error)
	QueryRow(ctx context.Context, sql string, args ...any) RowScanner
}

type RowScanner interface {
	Scan(dest ...any) error
}

// 7. StateStore: PostgreSQL authoritative ledger with dual roles (app_user RLS / brain_worker).
type StateStore interface {
	WithUserTx(ctx context.Context, userID string, fn func(Tx) error) error
	WithWorkerTx(ctx context.Context, fn func(Tx) error) error
	AcquireLease(ctx context.Context, nodeID string, limit int) ([]LeasedThread, error)
	VerifyAndExtendLease(ctx context.Context, tx Tx, threadID, owner string, epoch int64) error
}

type CtrlEnvelope struct {
	EventID      string    `json:"event_id"`
	Type         string    `json:"type"` // WAKE_UP | CANCEL | PAUSE | RESUME | APPROVAL_RESOLVED | RECONCILED
	UserID       string    `json:"user_id"`
	SessionID    string    `json:"session_id"`
	ThreadID     string    `json:"thread_id"`
	TurnID       string    `json:"turn_id,omitempty"`
	ActiveSerial int64     `json:"active_serial,omitempty"`
	TraceID      string    `json:"trace_id,omitempty"`
	OccurredAt   time.Time `json:"occurred_at"`
}

// 8. CacheAndSignal: Redis routing, directed wake/cancel, 15m delta streams & quotas.
type CacheAndSignal interface {
	SetRoute(ctx context.Context, key, val string, ttl time.Duration) error
	GetRoute(ctx context.Context, key string) (string, error)
	PublishBrainCtrl(ctx context.Context, nodeID string, env CtrlEnvelope) error
	SubscribeBrainCtrl(ctx context.Context, nodeID string, fn func(CtrlEnvelope)) error
	AppendDeltaStream(ctx context.Context, threadID string, payload []byte) (streamID string, err error)
	CheckAndConsumeQuota(ctx context.Context, scopeKey string, costMicros int64, limit int64) error
}

// WakePubSub provides low-latency best-effort SSE wakeup notifications backed by Redis Pub/Sub
// (or an in-process broadcaster in single-instance / test mode).
type WakePubSub interface {
	PublishWake(ctx context.Context, channel string) error
	SubscribeWake(ctx context.Context, channel string) (ch <-chan struct{}, unsubscribe func(), err error)
}

// WakeFeedChannel returns the Plane-1 user feed wakeup channel name.
func WakeFeedChannel(userID string) string { return "rt:wake:feed:" + userID }

// WakeThreadChannel returns the Plane-2 thread event wakeup channel name.
func WakeThreadChannel(threadID string) string { return "rt:wake:thread:" + threadID }

// WakeInboxChannel returns the unified inbox wakeup channel name.
func WakeInboxChannel(userID string) string { return "rt:wake:inbox:" + userID }

// 9. ArtifactStore: S3/OSS/MinIO scoped-prefix presigned transfers.
type ArtifactStore interface {
	PresignPut(ctx context.Context, userID, key string, maxBytes int64, ttl time.Duration) (string, error)
	PresignGet(ctx context.Context, userID, key string, ttl time.Duration) (string, error)
	DeletePrefix(ctx context.Context, userID, prefix string) error
}

type AuditRecord struct {
	UserID       string
	SessionID    string
	ThreadID     string
	BotID        string
	TurnID       string
	TraceID      string
	Model        string
	Kind         string
	RedactedJSON []byte
	TokensIn     int
	TokensOut    int
	CachedTokens int
	CostMicros   int64
}

// 10. AuditSink: redacted audit storage (PG partitioned table in V1; ClickHouse-swappable).
type AuditSink interface {
	WriteRedacted(ctx context.Context, rec AuditRecord) error
}

type WebSearchReq struct {
	Query      string `json:"query"`
	MaxResults int    `json:"max_results,omitempty"`
	TimeRange  string `json:"time_range,omitempty"` // "day" | "week" | "month" | "year"
	Topic      string `json:"topic,omitempty"`      // "general" | "news"
}

type WebSearchHit struct {
	Title         string `json:"title"`
	URL           string `json:"url"`
	Snippet       string `json:"snippet"`
	PublishedDate string `json:"published_date,omitempty"`
	Provider      string `json:"provider,omitempty"`
}

type WebPageMetadata struct {
	Title        string `json:"title,omitempty"`
	PublishedAt  string `json:"published_at,omitempty"`
	Author       string `json:"author,omitempty"`
	CanonicalURL string `json:"canonical_url,omitempty"`
	Description  string `json:"description,omitempty"`
}

type WebFetchReq struct {
	URL      string `json:"url"`
	MaxBytes int64  `json:"max_bytes,omitempty"`
}

type WebFetchResult struct {
	URL         string `json:"url"`
	StatusCode  int    `json:"status_code"`
	ContentType string `json:"content_type"`
	Body        string `json:"body"`
	Truncated   bool   `json:"truncated"`
}

type WebFetchPageResult struct {
	WebFetchResult
	Metadata WebPageMetadata `json:"metadata,omitempty"`
}

// 11. WebSearchProvider: Control Plane :8081 search & SSRF-protected web fetch.
type WebSearchProvider interface {
	Search(ctx context.Context, req WebSearchReq) ([]WebSearchHit, error)
	SearchWithOptions(ctx context.Context, req WebSearchReq) ([]WebSearchHit, error)
	FetchClean(ctx context.Context, rawURL string, maxBytes int64) (*WebFetchResult, error)
	FetchPage(ctx context.Context, rawURL string, maxBytes int64) (*WebFetchPageResult, error)
}
