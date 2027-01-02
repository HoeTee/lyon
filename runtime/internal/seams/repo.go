package seams

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/king-ly01/lyon-sdk/pointcontext"
)

// InboxCursor is the keyset pagination cursor for user_inbox_items ordered by
// (priority DESC, created_at ASC, item_id ASC).
type InboxCursor struct {
	Priority  int       `json:"priority"`
	CreatedAt time.Time `json:"created_at"`
	ItemID    string    `json:"item_id"`
}

// Encode encodes an InboxCursor as an opaque URL-safe base64 token.
func (c InboxCursor) Encode() string {
	raw, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(raw)
}

// DecodeInboxCursor decodes an opaque base64url inbox keyset cursor.
func DecodeInboxCursor(raw string) (*InboxCursor, error) {
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return nil, errors.New("invalid inbox cursor encoding")
	}
	var c InboxCursor
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, errors.New("invalid inbox cursor payload")
	}
	if c.ItemID == "" || c.CreatedAt.IsZero() {
		return nil, errors.New("incomplete inbox cursor")
	}
	return &c, nil
}

// Domain entities matching the runtime migrations.

type Session struct {
	SessionID          string          `json:"session_id"`
	UserID             string          `json:"user_id"`
	DefaultWorkspaceID string          `json:"default_workspace_id,omitempty"`
	CloudWorkspaceID   string          `json:"cloud_workspace_id,omitempty"`
	ChannelJSON        json.RawMessage `json:"channel_json,omitempty"`
	Status             string          `json:"status"` // OPEN | CLOSED
	LastFeedSeq        int64           `json:"last_feed_seq"`
	Preview            string          `json:"preview,omitempty"`
	CreatedAt          time.Time       `json:"created_at"`
}

type Workspace struct {
	WorkspaceID   string     `json:"workspace_id"`
	UserID        string     `json:"user_id"`
	SessionID     string     `json:"session_id,omitempty"`
	ExecutionKind string     `json:"execution_kind"` // LOCAL | CLOUD
	Provisioner   string     `json:"provisioner"`    // local-daemon | k8s-pod | incus
	Status        string     `json:"status"`         // CREATING | RUNNING | DRAINING | SLEEPING | OFFLINE | DELETED
	LocalRootHint string     `json:"local_root_hint,omitempty"`
	OSArch        string     `json:"os_arch,omitempty"`
	PolicyProfile string     `json:"policy_profile"`
	LastSeenAt    *time.Time `json:"last_seen_at,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
}

type Thread struct {
	WorkspaceBindingKey string     `json:"workspace_binding_key,omitempty"`
	ThreadID            string     `json:"thread_id"`
	UserID              string     `json:"user_id"`
	SessionID           string     `json:"session_id"`
	ParentThreadID      string     `json:"parent_thread_id,omitempty"`
	AgentName           string     `json:"agent_name"`
	Kind                string     `json:"kind"`             // BOT_MAIN | SWARM_WORKER | FORK
	LifecycleStatus     string     `json:"lifecycle_status"` // ACTIVE | REMOVING | QUARANTINED_UNKNOWN | ARCHIVING | REMOVED
	OwnerBotID          string     `json:"owner_bot_id,omitempty"`
	ParentStepID        string     `json:"parent_step_id,omitempty"`
	LeaseOwner          string     `json:"lease_owner,omitempty"`
	LeaseEpoch          int64      `json:"lease_epoch"`
	LeaseExpiresAt      *time.Time `json:"lease_expires_at,omitempty"`
	NextReadyAt         *time.Time `json:"next_ready_at,omitempty"`
	BlockedUnknown      bool       `json:"blocked_unknown"`
	LastEventSeq        int64      `json:"last_event_seq"`
	CreatedAt           time.Time  `json:"created_at"`
}

type InboxResolution struct {
	Item          UserInboxItem
	InteractionID string
	Control       ControlInboxItem
	Bot           *Bot
	Thread        Thread
	Routine       *Routine
	Events        []SessionFeedEvent
}

type ProgressDetail struct {
	Operation string `json:"operation"`
	Subject   string `json:"subject,omitempty"`
}

type BotProgress struct {
	ProgressDetail *ProgressDetail `json:"progress_detail,omitempty"`
	TurnID         string          `json:"turn_id"`
	Status         string          `json:"status"`
	Action         string          `json:"current_action,omitempty"`
	Summary        string          `json:"summary"`
	UpdatedAt      time.Time       `json:"updated_at"`
	LastReplySeq   int64           `json:"last_reply_seq,omitempty"`
	LastReplyAt    string          `json:"last_reply_at,omitempty"`
}

// PublicReply reports whether an appended event advances the bot-wide unread cursor.
func (e ThreadEvent) PublicReply() bool {
	if e.Kind != "assistant_message" || (e.Status != "" && e.Status != "COMMITTED") {
		return false
	}
	var message struct {
		Private   bool
		Content   string
		ToolCalls []json.RawMessage `json:"tool_calls"`
	}
	return json.Unmarshal(e.Payload, &message) == nil && !message.Private && len(message.ToolCalls) == 0 && strings.TrimSpace(message.Content) != ""
}

// PreserveReplyCursor keeps the durable cursor and rejects client-supplied live detail.
func PreserveReplyCursor(current, replacement json.RawMessage) (json.RawMessage, error) {
	var old, next map[string]json.RawMessage
	if json.Unmarshal(replacement, &next) != nil || next == nil {
		return nil, ErrConflict
	}
	_ = json.Unmarshal(current, &old)
	for key := range next {
		if strings.EqualFold(key, "last_reply_seq") || strings.EqualFold(key, "last_reply_at") || strings.EqualFold(key, "progress_detail") {
			delete(next, key)
		}
	}
	for _, key := range []string{"last_reply_seq", "last_reply_at"} {
		if v := old[key]; v != nil {
			next[key] = v
		}
	}
	return json.Marshal(next)
}

// BotCreation groups the new bot and its setup with an immutable retry receipt.
type BotCreation struct {
	Scope             string
	MaxBotsPerSession int
	Bot               Bot
	Thread            Thread
	Memories          []UserMemory
	Routines          []Routine
	RequestID, Digest string
	Response          json.RawMessage
}

type Bot struct {
	Hidden          bool            `json:"hidden"`
	MainThreadID    string          `json:"main_thread_id"`
	BotID           string          `json:"bot_id"`
	UserID          string          `json:"user_id"`
	SessionID       string          `json:"session_id"`
	ThreadID        string          `json:"thread_id"`
	Slug            string          `json:"slug"`
	IsPrimary       bool            `json:"is_primary"`
	LifecycleStatus string          `json:"lifecycle_status"`
	ProfileJSON     json.RawMessage `json:"profile_json"`
	ProgressJSON    json.RawMessage `json:"progress_json"`
	BudgetMicros    *int64          `json:"budget_micros,omitempty"`
	CreatedAt       time.Time       `json:"created_at"`
	ThreadPreview   string          `json:"thread_preview,omitempty" db:"-"`
}

type UserFeedEvent struct {
	UserID    string          `json:"user_id" db:"user_id"`
	FeedSeq   int64           `json:"feed_seq" db:"feed_seq"`
	Kind      string          `json:"kind" db:"kind"`
	Payload   json.RawMessage `json:"payload" db:"payload"`
	CreatedAt time.Time       `json:"created_at" db:"created_at"`
}

type UserComputer struct {
	UserID           string    `json:"user_id" db:"user_id"`
	CloudWorkspaceID string    `json:"cloud_workspace_id,omitempty" db:"cloud_workspace_id"`
	State            string    `json:"state" db:"state"`
	UpdatedAt        time.Time `json:"updated_at" db:"updated_at"`
}

type BotDispatch struct {
	DispatchID       string     `json:"dispatch_id" db:"dispatch_id"`
	UserID           string     `json:"user_id" db:"user_id"`
	SenderBotID      string     `json:"sender_bot_id" db:"sender_bot_id"`
	SourceTurnID     string     `json:"source_turn_id" db:"source_turn_id"`
	TargetBotID      string     `json:"target_bot_id" db:"target_bot_id"`
	TargetTurnID     string     `json:"target_turn_id,omitempty" db:"target_turn_id"`
	RequestID        string     `json:"request_id" db:"request_id"`
	Status           string     `json:"status" db:"status"`
	ResultSummary    string     `json:"result_summary,omitempty" db:"result_summary"`
	ReportArtifactID string     `json:"report_artifact_id,omitempty" db:"report_artifact_id"`
	SharedPath       string     `json:"shared_path,omitempty" db:"shared_path"`
	DeadlineAt       *time.Time `json:"deadline_at,omitempty" db:"deadline_at"`
	OutcomeCode      string     `json:"outcome_code,omitempty" db:"outcome_code"`
	CreatedAt        time.Time  `json:"created_at" db:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at" db:"updated_at"`
}

type UserMemory struct {
	Kind      string     `json:"kind,omitempty" db:"kind"`
	MemoryID  string     `json:"memory_id" db:"memory_id"`
	UserID    string     `json:"user_id" db:"user_id"`
	Scope     string     `json:"scope" db:"scope"`
	BotID     string     `json:"bot_id,omitempty" db:"bot_id"`
	Key       string     `json:"key" db:"key"`
	Content   string     `json:"content" db:"content"`
	Revision  int64      `json:"revision" db:"revision"`
	CreatedAt time.Time  `json:"created_at" db:"created_at"`
	UpdatedAt time.Time  `json:"updated_at" db:"updated_at"`
	DeletedAt *time.Time `json:"deleted_at,omitempty" db:"deleted_at"`
}

type Routine struct {
	RoutineID     string     `json:"routine_id" db:"routine_id"`
	UserID        string     `json:"user_id" db:"user_id"`
	BotID         string     `json:"bot_id" db:"bot_id"`
	CronExpr      string     `json:"cron_expr" db:"cron_expr"`
	Timezone      string     `json:"timezone" db:"timezone"`
	ExecutionHint string     `json:"execution_hint" db:"execution_hint"`
	Prompt        string     `json:"prompt" db:"prompt"`
	Enabled       bool       `json:"enabled" db:"enabled"`
	NextFireAt    time.Time  `json:"next_fire_at" db:"next_fire_at"`
	LastFireAt    *time.Time `json:"last_fire_at,omitempty" db:"last_fire_at"`
	Revision      int64      `json:"revision" db:"revision"`
	CreatedAt     time.Time  `json:"created_at" db:"created_at"`
}

type RoutineRun struct {
	RoutineID   string    `json:"routine_id" db:"routine_id"`
	ScheduledAt time.Time `json:"scheduled_at" db:"scheduled_at"`
	TurnID      string    `json:"turn_id,omitempty" db:"turn_id"`
	Status      string    `json:"status" db:"status"`
	CreatedAt   time.Time `json:"created_at" db:"created_at"`
}

type UserWebhook struct {
	WebhookID string    `json:"webhook_id" db:"webhook_id"`
	UserID    string    `json:"user_id" db:"user_id"`
	Channel   string    `json:"channel" db:"channel"`
	URL       string    `json:"url" db:"url"`
	SecretRef string    `json:"secret_ref,omitempty" db:"secret_ref"`
	Enabled   bool      `json:"enabled" db:"enabled"`
	UpdatedAt time.Time `json:"updated_at" db:"updated_at"`
}

type NotificationItem struct {
	WebhookID   string          `json:"webhook_id" db:"webhook_id"`
	NotifID     string          `json:"notif_id" db:"notif_id"`
	UserID      string          `json:"user_id" db:"user_id"`
	EventKind   string          `json:"event_kind" db:"event_kind"`
	Payload     json.RawMessage `json:"payload" db:"payload"`
	Attempts    int             `json:"attempts" db:"attempts"`
	NextTryAt   time.Time       `json:"next_try_at" db:"next_try_at"`
	DeliveredAt *time.Time      `json:"delivered_at,omitempty" db:"delivered_at"`
	CreatedAt   time.Time       `json:"created_at" db:"created_at"`
}

// BotPatch extends the legacy profile/budget update without clearing omitted flags.
type BotPatch struct {
	ExpectedProgress json.RawMessage
	ExpectedProfile  json.RawMessage
	PreserveBundles  bool
	Hidden           *bool
	IsPrimary        *bool
	LifecycleStatus  string
}

// PeerWrite commits the sender's timeline marker with an accepted delivery or reply.
type PeerWrite struct {
	Guard LeaseGuard
	Event ThreadEvent
}

type ControlInboxItem struct {
	PointArtifactIDs []string        `json:"-" db:"-"`
	VoiceCapture     *VoiceCapture   `json:"-" db:"-"`
	ExpectedRevision *int64          `json:"-" db:"-"`
	ID               int64           `json:"id"`
	UserID           string          `json:"user_id"`
	ThreadID         string          `json:"thread_id"`
	RequestID        string          `json:"request_id"`
	PayloadSHA       string          `json:"payload_sha"`
	TurnID           string          `json:"turn_id,omitempty"`
	Kind             string          `json:"kind"`        // SUBMIT | STEER | CANCEL | PAUSE | RESUME | RESPOND | SYSTEM_EVENT | BOT_MESSAGE
	SenderKind       string          `json:"sender_kind"` // HUMAN | BOT | SWARM | SYSTEM
	SenderID         string          `json:"sender_id,omitempty"`
	HopCount         int             `json:"hop_count"`
	Payload          json.RawMessage `json:"payload"`
	ResponseJSON     json.RawMessage `json:"response_json,omitempty"`
	Status           string          `json:"status"` // PENDING | CONSUMED | REJECTED
	CreatedAt        time.Time       `json:"created_at"`
}

func (t Turn) Terminal() bool {
	switch t.Status {
	case "SUCCEEDED", "FAILED", "CANCELLED", "CANCELED", "COMPLETED":
		return true
	}
	return false
}

type ReplyTo struct {
	MessageID string `json:"message_id"`
	Excerpt   string `json:"excerpt"`
}

type Reaction struct {
	MessageID string `json:"message_id"`
	Emoji     string `json:"emoji"`
	UserID    string `json:"user_id"`
	Active    bool   `json:"active"`
}

type Turn struct {
	RequestID         string          `json:"request_id,omitempty"`
	TargetWorkspaceID string          `json:"target_workspace_id,omitempty"`
	ExecutionHint     string          `json:"execution_hint,omitempty"`
	OptionsJSON       json.RawMessage `json:"options_json,omitempty"`
	TurnID            string          `json:"turn_id"`
	UserID            string          `json:"user_id"`
	ThreadID          string          `json:"thread_id"`
	Status            string          `json:"status"` // QUEUED | RUNNING | WAITING | PAUSED | SUCCEEDED | FAILED | CANCELLED
	Revision          int64           `json:"revision"`
	Serial            int64           `json:"serial"`
	Failures          int             `json:"failures"`
	MaxRetries        int             `json:"max_retries"`
	NoProgressStreak  int             `json:"no_progress_streak"`
	LastErrorDigest   string          `json:"last_error_digest,omitempty"`
	SameErrorStreak   int             `json:"same_error_streak"`
	RetryAt           *time.Time      `json:"retry_at,omitempty"`
	CreatedAt         time.Time       `json:"created_at"`
	UpdatedAt         time.Time       `json:"updated_at"`
}

type Run struct {
	RunID         string     `json:"run_id"`
	UserID        string     `json:"user_id"`
	TurnID        string     `json:"turn_id"`
	PreviousRunID string     `json:"previous_run_id,omitempty"`
	OwnerNode     string     `json:"owner_node"`
	LeaseEpoch    int64      `json:"lease_epoch"`
	Status        string     `json:"status"` // RUNNING | STOPPED | COMPLETED | LOST | FAILED
	StartedAt     time.Time  `json:"started_at"`
	EndedAt       *time.Time `json:"ended_at,omitempty"`
}

type Checkpoint struct {
	ThreadID  string          `json:"thread_id"`
	Seq       int64           `json:"seq"`
	UserID    string          `json:"user_id"`
	StateJSON json.RawMessage `json:"state_json"`
	CreatedAt time.Time       `json:"created_at"`
}

type ToolStep struct {
	StepID            string          `json:"step_id"`
	UserID            string          `json:"user_id"`
	ThreadID          string          `json:"thread_id"`
	TurnID            string          `json:"turn_id"`
	RunID             string          `json:"run_id"`
	ParentStepID      string          `json:"parent_step_id,omitempty"`
	CallSeq           int             `json:"call_seq"`
	IsCodemode        bool            `json:"is_codemode"`
	ScriptSource      string          `json:"script_source,omitempty"`
	ToolName          string          `json:"tool_name"`
	Idempotent        bool            `json:"idempotent"`
	Status            string          `json:"status"` // PENDING | COMPLETED | FAILED | CANCELLED | UNKNOWN
	ArgsDigest        string          `json:"args_digest"`
	WorkspaceID       string          `json:"workspace_id,omitempty"`
	RemoteHandle      string          `json:"remote_handle,omitempty"`
	OutputOffset      int64           `json:"output_offset"`
	UnknownProbes     int             `json:"unknown_probes"`
	NextProbeAt       *time.Time      `json:"next_probe_at,omitempty"`
	ReconciledBy      string          `json:"reconciled_by,omitempty"`
	ReconcileEvidence string          `json:"reconcile_evidence,omitempty"`
	ArtifactID        string          `json:"artifact_id,omitempty"`
	ResultSummary     string          `json:"result_summary,omitempty"`
	ResultJSON        json.RawMessage `json:"result_json,omitempty"`
	UpdatedAt         time.Time       `json:"updated_at"`
}

type Interaction struct {
	InteractionID string          `json:"interaction_id"`
	UserID        string          `json:"user_id"`
	ThreadID      string          `json:"thread_id"`
	TurnID        string          `json:"turn_id"`
	StepID        string          `json:"step_id,omitempty"`
	Kind          string          `json:"kind"` // APPROVAL | QUESTION | MCP_TRUST
	PromptJSON    json.RawMessage `json:"prompt_json"`
	Status        string          `json:"status"` // PENDING | RESOLVED | CANCELLED
	DecisionJSON  json.RawMessage `json:"decision_json,omitempty"`
	ResolvedBy    string          `json:"resolved_by,omitempty"`
	CreatedAt     time.Time       `json:"created_at"`
	ResolvedAt    *time.Time      `json:"resolved_at,omitempty"`
}

type ThreadEvent struct {
	ThreadID  string          `json:"thread_id"`
	Seq       int64           `json:"seq"`
	UserID    string          `json:"user_id"`
	TurnID    string          `json:"turn_id,omitempty"`
	RunID     string          `json:"run_id,omitempty"`
	StepID    string          `json:"step_id,omitempty"`
	Kind      string          `json:"kind"`
	Status    string          `json:"status"` // COMMITTED | FAILED | ABORTED
	Payload   json.RawMessage `json:"payload"`
	CreatedAt time.Time       `json:"created_at"`
}

type Projection struct {
	ThreadID     string          `json:"thread_id"`
	UserID       string          `json:"user_id"`
	LastSeq      int64           `json:"last_seq"`
	SnapshotJSON json.RawMessage `json:"snapshot_json"`
	UpdatedAt    time.Time       `json:"updated_at"`
}

type WorkspaceMount struct {
	MountID         string    `json:"mount_id"`
	UserID          string    `json:"user_id"`
	WorkspaceID     string    `json:"workspace_id"`
	ThreadID        string    `json:"thread_id"`
	Alias           string    `json:"alias"`
	MountMode       string    `json:"mount_mode"` // OWNED | BORROWED_WORKTREE | BORROWED_RO
	WorktreeRelPath string    `json:"worktree_rel_path,omitempty"`
	BaseCommit      string    `json:"base_commit,omitempty"`
	Status          string    `json:"status"` // ACTIVE | MERGED | DISCARDED
	CreatedAt       time.Time `json:"created_at"`
}

type SwarmJob struct {
	JobID          string     `json:"job_id"`
	UserID         string     `json:"user_id"`
	SessionID      string     `json:"session_id"`
	ParentThreadID string     `json:"parent_thread_id"`
	ParentTurnID   string     `json:"parent_turn_id"`
	Status         string     `json:"status"` // RUNNING | COMPLETED | PARTIAL | CANCELLED
	CreatedAt      time.Time  `json:"created_at"`
	EndedAt        *time.Time `json:"ended_at,omitempty"`
}

type SwarmWorker struct {
	WorkerID         string          `json:"worker_id"`
	JobID            string          `json:"job_id"`
	UserID           string          `json:"user_id"`
	ThreadID         string          `json:"thread_id"`
	MountID          string          `json:"mount_id,omitempty"`
	RoleDesc         string          `json:"role_desc"`
	Status           string          `json:"status"` // QUEUED | RUNNING | SUCCEEDED | FAILED | CANCELLED | TIMED_OUT
	TelemetryJSON    json.RawMessage `json:"telemetry_json"`
	SummaryText      string          `json:"summary_text,omitempty"`
	DiffArtifactID   string          `json:"diff_artifact_id,omitempty"`
	ReportArtifactID string          `json:"report_artifact_id,omitempty"`
	SharedPath       string          `json:"shared_path,omitempty"`
	DeadlineAt       *time.Time      `json:"deadline_at,omitempty"`
	OutcomeCode      string          `json:"outcome_code,omitempty"`
	UpdatedAt        time.Time       `json:"updated_at"`
}

type UserInboxItem struct {
	ItemID      string          `json:"item_id"`
	UserID      string          `json:"user_id"`
	SessionID   string          `json:"session_id"`
	ThreadID    string          `json:"thread_id"`
	BotID       string          `json:"bot_id,omitempty"`
	Kind        string          `json:"kind"` // APPROVAL | QUESTION | MCP_TRUST | UNKNOWN_RECONCILE | BOT_ESCALATION
	Priority    int             `json:"priority"`
	DedupKey    string          `json:"dedup_key"`
	Title       string          `json:"title"`
	PayloadJSON json.RawMessage `json:"payload_json"`
	LineageJSON json.RawMessage `json:"lineage_json"`
	Status      string          `json:"status"` // OPEN | RESOLVED | CANCELLED
	ResolvedBy  string          `json:"resolved_by,omitempty"`
	CreatedAt   time.Time       `json:"created_at"`
	ResolvedAt  *time.Time      `json:"resolved_at,omitempty"`
}

// DisplayFields keeps identity authoritative and exposes only display data from the payload.
func (it UserInboxItem) DisplayFields() map[string]any {
	out := map[string]any{"item_id": it.ItemID, "kind": it.Kind, "item_kind": it.Kind, "thread_id": it.ThreadID, "session_id": it.SessionID, "bot_id": it.BotID, "title": it.Title, "status": it.Status, "priority": it.Priority}
	var payload map[string]json.RawMessage
	_ = json.Unmarshal(it.PayloadJSON, &payload)
	for _, k := range []string{"interaction_id", "turn_id", "step_id", "workspace_id", "config_sha256", "question", "prompt", "options", "tool_name", "tool", "command"} {
		if v, ok := payload[k]; ok {
			out[k] = v
		}
	}
	if out["prompt"] == nil && out["question"] != nil {
		out["prompt"] = out["question"]
	}
	if out["tool"] == nil && out["tool_name"] != nil {
		out["tool"] = out["tool_name"]
	}
	var args map[string]json.RawMessage
	if out["command"] == nil && json.Unmarshal(payload["args"], &args) == nil && args["command"] != nil {
		out["command"] = args["command"]
	}
	return out
}

type Artifact struct {
	PointContext *pointcontext.PointContext `json:"point_context,omitempty"`
	ArtifactID   string                     `json:"artifact_id"`
	UserID       string                     `json:"user_id"`
	WorkspaceID  string                     `json:"workspace_id,omitempty"`
	SessionID    string                     `json:"session_id,omitempty"`
	Kind         string                     `json:"kind"` // UPLOAD | SPILL_LOG | GENERATED_FILE | SWARM_DIFF | SYNC_BUNDLE
	Filename     string                     `json:"filename"`
	MimeType     string                     `json:"mime_type,omitempty"`
	SizeBytes    int64                      `json:"size_bytes"`
	ContentSHA   string                     `json:"content_sha"`
	OSSKey       string                     `json:"oss_key"`
	ExpiresAt    *time.Time                 `json:"expires_at,omitempty"`
	CreatedAt    time.Time                  `json:"created_at"`
}

func (a Artifact) IsPointCapture() bool {
	return a.PointContext != nil || a.Kind == "POINT_AND_CHAT" || a.Kind == "POINT_CHAT"
}

type Skill struct {
	SkillID                string    `json:"skill_id" db:"skill_id"`
	OwnerUserID            string    `json:"owner_user_id,omitempty" db:"owner_user_id"`
	Name                   string    `json:"name" db:"name"`
	Slug                   string    `json:"slug,omitempty" db:"slug"`
	Version                string    `json:"version" db:"version"`
	ContentSHA             string    `json:"content_sha" db:"content_sha"`
	ArtifactURI            string    `json:"artifact_uri" db:"artifact_uri"`
	Summary                string    `json:"summary" db:"summary"`
	Description            string    `json:"description,omitempty" db:"description"`
	BodyMD                 string    `json:"body_md,omitempty" db:"body_md"`
	DefaultGlobal          bool      `json:"default_global" db:"default_global"`
	Environments           []string  `json:"environments,omitempty" db:"environments"`
	DisableModelInvocation bool      `json:"disable_model_invocation" db:"disable_model_invocation"`
	Source                 string    `json:"source,omitempty" db:"source"` // SYSTEM | USER | BOT_DRAFT | GIT
	Status                 string    `json:"status,omitempty" db:"status"` // ACTIVE | DRAFT | ARCHIVED
	PackageID              string    `json:"package_id,omitempty" db:"package_id"`
	SourceRepo             string    `json:"source_repo,omitempty" db:"source_repo"`
	LocalRelPath           string    `json:"local_rel_path,omitempty" db:"local_rel_path"`
	Enabled                bool      `json:"enabled" db:"enabled"`
	CreatedAt              time.Time `json:"created_at" db:"created_at"`
	UpdatedAt              time.Time `json:"updated_at,omitempty" db:"updated_at"`
}

// RestrictPackageEnv also covers packages installed before CLOUD-only fanout.
func (s *Skill) RestrictPackageEnv() {
	if s.PackageID != "" {
		s.Environments = []string{"CLOUD"}
	}
}

type SkillRevision struct {
	SkillID     string    `json:"skill_id" db:"skill_id"`
	Revision    int       `json:"revision" db:"revision"`
	AuthorKind  string    `json:"author_kind" db:"author_kind"` // PERSON | BOT
	AuthorID    string    `json:"author_id,omitempty" db:"author_id"`
	Description string    `json:"description,omitempty" db:"description"`
	BodyMD      string    `json:"body_md" db:"body_md"`
	ContentSHA  string    `json:"content_sha" db:"content_sha"`
	CreatedAt   time.Time `json:"created_at" db:"created_at"`
}

type BotSkillBinding struct {
	UserID    string    `json:"user_id" db:"user_id"`
	BotID     string    `json:"bot_id" db:"bot_id"`
	SkillID   string    `json:"skill_id" db:"skill_id"`
	Mode      string    `json:"mode" db:"mode"` // ATTACHED | PINNED_ALWAYS | DISABLED
	PinnedRev *int      `json:"pinned_rev,omitempty" db:"pinned_rev"`
	UpdatedAt time.Time `json:"updated_at" db:"updated_at"`
}

// WithMarketPlacement constrains registered STDIO and package servers, including
// legacy rows and bot overrides. Workspace-native catalogs bypass registration.
func (s MCPServer) WithMarketPlacement(placement string) string {
	if strings.EqualFold(strings.TrimSpace(s.Transport), "STDIO") {
		return "CLOUD_WORKSPACE"
	}
	if s.PackageID == "" {
		return placement
	}
	if placement == "CLOUD_WORKSPACE" {
		return "CLOUD_WORKSPACE"
	}
	return "CLOUD_GATEWAY"
}

type MCPServer struct {
	ServerID           string          `json:"server_id" db:"server_id"`
	UserID             string          `json:"user_id" db:"user_id"`
	Name               string          `json:"name" db:"name"`
	ScopeDefault       string          `json:"scope_default" db:"scope_default"`         // GLOBAL | OPT_IN
	TenantScope        string          `json:"tenant_scope,omitempty" db:"tenant_scope"` // USER | GLOBAL
	PackageID          string          `json:"package_id,omitempty" db:"package_id"`
	Transport          string          `json:"transport" db:"transport"` // STDIO | STREAMABLE_HTTP | HTTP_SSE
	Placement          string          `json:"placement" db:"placement"` // AUTO | CLOUD_GATEWAY | CLOUD_WORKSPACE | LOCAL_DAEMON
	EndpointURL        string          `json:"endpoint_url,omitempty" db:"endpoint_url"`
	CommandJSON        json.RawMessage `json:"command_json,omitempty" db:"command_json"`
	HeadersJSON        json.RawMessage `json:"headers_json,omitempty" db:"headers_json"`
	SecretRef          string          `json:"secret_ref,omitempty" db:"secret_ref"`
	AuthEnc            string          `json:"-" db:"auth_enc"`
	AuthHint           string          `json:"auth_hint,omitempty" db:"auth_hint"`
	OAuthEnc           string          `json:"-" db:"oauth_enc"`
	CustomInstructions string          `json:"custom_instructions,omitempty" db:"custom_instructions"`
	ConfigSHA256       string          `json:"config_sha256,omitempty" db:"config_sha256"`
	Enabled            bool            `json:"enabled" db:"enabled"`
	CreatedAt          time.Time       `json:"created_at" db:"created_at"`
	UpdatedAt          time.Time       `json:"updated_at" db:"updated_at"`
}

type BotMCPBinding struct {
	UserID              string          `json:"user_id" db:"user_id"`
	BotID               string          `json:"bot_id" db:"bot_id"`
	ServerID            string          `json:"server_id" db:"server_id"`
	Enabled             bool            `json:"enabled" db:"enabled"`
	PlacementOverride   string          `json:"placement_override,omitempty" db:"placement_override"`
	DisabledTools       []string        `json:"disabled_tools,omitempty" db:"disabled_tools"`
	ToolPermissionsJSON json.RawMessage `json:"tool_permissions_json,omitempty" db:"tool_permissions_json"`
	UpdatedAt           time.Time       `json:"updated_at" db:"updated_at"`
}

type MCPToolCacheEntry struct {
	ServerID         string          `json:"server_id" db:"server_id"`
	ToolName         string          `json:"tool_name" db:"tool_name"`
	Description      string          `json:"description,omitempty" db:"description"`
	InputSchemaJSON  json.RawMessage `json:"input_schema_json,omitempty" db:"input_schema_json"`
	OutputSchemaJSON json.RawMessage `json:"output_schema_json,omitempty" db:"output_schema_json"`
	AnnotationsJSON  json.RawMessage `json:"annotations_json,omitempty" db:"annotations_json"`
	FetchedAt        time.Time       `json:"fetched_at" db:"fetched_at"`
}

type MCPBinding struct {
	BindingID   string    `json:"binding_id"`
	ScopeKind   string    `json:"scope_kind"` // GLOBAL | USER | SESSION
	ScopeID     string    `json:"scope_id"`
	UserID      string    `json:"user_id,omitempty"`
	Name        string    `json:"name"`
	Transport   string    `json:"transport"` // HTTP_SSE | STREAMABLE_HTTP
	EndpointURL string    `json:"endpoint_url"`
	SecretRef   string    `json:"secret_ref,omitempty"`
	Enabled     bool      `json:"enabled"`
	CreatedAt   time.Time `json:"created_at"`
}

type WorkspaceSnapshot struct {
	SnapshotID  string    `json:"snapshot_id"`
	UserID      string    `json:"user_id"`
	WorkspaceID string    `json:"workspace_id"`
	TriggerKind string    `json:"trigger_kind"`
	ParentID    string    `json:"parent_id,omitempty"`
	ManifestKey string    `json:"manifest_key"`
	ArchiveKey  string    `json:"archive_key"`
	FileCount   int       `json:"file_count"`
	SizeBytes   int64     `json:"size_bytes"`
	CreatedAt   time.Time `json:"created_at"`
}

const SupersededTakeover = `{"decision":"SUPERSEDED","reason":"user_steer"}`

func TakeoverClosedPayload(itemID, threadID string) json.RawMessage {
	payload, _ := json.Marshal(map[string]string{"item_id": itemID, "item_kind": "DESKTOP_TAKEOVER", "thread_id": threadID, "decision": "SUPERSEDED", "status": "CANCELLED"})
	return payload
}

// LeaseGuard identifies the caller holding a Thread's distributed lease.
type LeaseGuard struct {
	ThreadID   string
	OwnerNode  string
	LeaseEpoch int64
}

type SidebarSection struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	BotIDs    []string `json:"bot_ids"`
	Collapsed bool     `json:"collapsed"`
}

type SidebarPreferences struct {
	Revision     int              `json:"revision"`
	Sections     []SidebarSection `json:"sections"`
	PinnedBotIDs []string         `json:"pinned_bot_ids"`
}

type AccountPreferences struct {
	Timezone   string             `json:"timezone"`
	Accent     string             `json:"accent"`
	Language   string             `json:"language"`
	SpellCheck bool               `json:"spell_check"`
	Sidebar    SidebarPreferences `json:"sidebar"`
	UpdatedAt  string             `json:"updated_at,omitempty"`
}

type PreferenceReceipt struct {
	Digest string             `json:"digest"`
	Value  AccountPreferences `json:"value"`
}

type PreferenceArchive struct {
	AccountPreferences
	Receipts map[string]PreferenceReceipt `json:"receipts"`
}

type SidebarUpdate struct {
	Sections     []SidebarSection `json:"sections"`
	PinnedBotIDs []string         `json:"pinned_bot_ids"`
}

// Keep the first five fields in legacy digest order. A nil slice means omitted;
// a non-nil empty slice clears the corresponding collection.
type PreferenceUpdate struct {
	RequestID               string             `json:"request_id"`
	Timezone                *string            `json:"timezone"`
	Accent                  *string            `json:"accent"`
	Language                *string            `json:"language"`
	SpellCheck              *bool              `json:"spell_check"`
	Sidebar                 *SidebarUpdate     `json:"sidebar,omitempty"`
	ExpectedSidebarRevision *int               `json:"expected_sidebar_revision,omitempty"`
	Digest                  string             `json:"-"`
	Initial                 *PreferenceArchive `json:"-"` // Insert-only legacy import.
}

// Repository is the typed persistence seam backed by PostgreSQL (pgx/v5 with dual roles)
// or the in-memory store for deterministic unit/invariant testing.
type Repository interface {
	GetAccountPreferences(ctx context.Context, userID string) (*AccountPreferences, error)
	// SaveAccountPreferences checks receipts before CAS and returns current preferences on ErrStaleRevision.
	SaveAccountPreferences(ctx context.Context, userID string, req PreferenceUpdate) (*AccountPreferences, error)
	// LoadVoiceArchive includes the bounded replay window. ListVoiceCalls omits receipts.
	LoadVoiceArchive(ctx context.Context, userID, threadID string) (*VoiceArchive, error)
	ListVoiceCalls(ctx context.Context, userID, threadID string) ([]VoiceCall, error)
	// ActiveVoiceTarget returns only a unique live call bound to an active session thread.
	ActiveVoiceTarget(ctx context.Context, userID, sessionID string) (VoiceTarget, error)
	// SaveVoiceCall checks receipts before CAS. An empty requestID denotes an internal title update.
	SaveVoiceCall(ctx context.Context, userID string, call VoiceCall, expectedRevision int, requestID, digest string) (*VoiceCall, error)
	ImportVoiceArchive(ctx context.Context, userID, threadID string, archive VoiceArchive) error
	// SaveBotBundle commits a profile compare-and-swap and its optional legacy binding together.
	SaveBotBundle(ctx context.Context, bot Bot, profile json.RawMessage, skill *BotSkillBinding, server *BotMCPBinding) error
	ListBotsByUser(ctx context.Context, userID string, includeHidden bool) ([]Bot, error)
	SetPrimaryBot(ctx context.Context, userID, botID string) error
	GetOrCreateProjectThread(ctx context.Context, userID, sessionID, botID, bindingKey string) (*Thread, error)
	AppendUserFeed(ctx context.Context, userID, kind string, payload []byte) (int64, error)
	ListUserFeed(ctx context.Context, userID string, afterSeq int64, limit int) ([]UserFeedEvent, error)
	LatestUserFeedSeq(ctx context.Context, userID string) (int64, error)
	GetUserComputer(ctx context.Context, userID string) (*UserComputer, error)
	UpsertUserComputer(ctx context.Context, uc UserComputer) error
	CreateBotDispatch(ctx context.Context, d BotDispatch) (*BotDispatch, error)
	GetBotDispatch(ctx context.Context, dispatchID string) (*BotDispatch, error)
	UpdateBotDispatch(ctx context.Context, d BotDispatch, marker ...PeerWrite) error
	ListBotDispatchesByTarget(ctx context.Context, userID, targetBotID string) ([]BotDispatch, error)
	ListBotDispatchesBySourceTurn(ctx context.Context, userID, sourceTurnID string) ([]BotDispatch, error)
	ListExpiredBotDispatches(ctx context.Context, now time.Time, limit int) ([]BotDispatch, error)
	ListUserMemories(ctx context.Context, userID, scope, botID, query string, limit int, kinds ...string) ([]UserMemory, error)
	UpsertUserMemory(ctx context.Context, m UserMemory) (*UserMemory, error)
	DeleteUserMemory(ctx context.Context, userID, memoryID string) error
	ListRoutines(ctx context.Context, userID, botID string) ([]Routine, error)
	GetRoutine(ctx context.Context, userID, routineID string) (*Routine, error)
	CreateRoutine(ctx context.Context, r Routine) (*Routine, error)
	UpdateRoutine(ctx context.Context, r Routine) error
	DeleteRoutine(ctx context.Context, userID, routineID string) error
	ListDueRoutines(ctx context.Context, now time.Time, limit int) ([]Routine, error)
	RecordRoutineRun(ctx context.Context, run RoutineRun) (bool, error)
	ListUserWebhooks(ctx context.Context, userID string) ([]UserWebhook, error)
	DeleteUserWebhook(ctx context.Context, userID, webhookID string) error
	UpsertUserWebhook(ctx context.Context, wh UserWebhook) (*UserWebhook, error)
	EnqueueNotification(ctx context.Context, n NotificationItem) error
	ListPendingNotifications(ctx context.Context, now time.Time, limit int) ([]NotificationItem, error)
	ClaimNotification(ctx context.Context, notifID string, attempts int, now, retryAt time.Time) (bool, error)
	MarkNotificationDelivered(ctx context.Context, notifID string, deliveredAt time.Time) error

	StateStore
	AuditSink

	// Sessions & Workspaces
	CreateSessionWithPrimaryBot(ctx context.Context, userID string, sess Session, primaryBot Bot, mainThread Thread, ws *Workspace) error
	ListSessions(ctx context.Context, userID string) ([]Session, error)
	GetSession(ctx context.Context, userID, sessionID string) (*Session, error)
	DeleteSession(ctx context.Context, userID, sessionID string) error
	UpdateSessionWorkspaces(ctx context.Context, userID, sessionID, defaultWSID, cloudWSID string) error

	CreateWorkspace(ctx context.Context, ws Workspace) error
	GetWorkspace(ctx context.Context, userID, workspaceID string) (*Workspace, error)
	UpdateWorkspaceStatus(ctx context.Context, workspaceID, status string) error
	ListActiveWorkspaceMounts(ctx context.Context, workspaceID string) ([]WorkspaceMount, error)
	CreateWorkspaceMount(ctx context.Context, m WorkspaceMount) error
	UpdateWorkspaceMountStatus(ctx context.Context, userID, workspaceID, mountID, status string) error
	GetWorkspaceMount(ctx context.Context, userID, workspaceID, mountID string) (*WorkspaceMount, error)

	// Bots & Threads
	ListBots(ctx context.Context, userID, sessionID string) ([]Bot, error)
	CountActiveBots(ctx context.Context, sessionID string) (int, error)
	CreateBot(ctx context.Context, bot Bot, thread Thread) error
	BotCreationReceipt(ctx context.Context, userID, scope, requestID, digest string) (json.RawMessage, error)
	CommitBotCreation(ctx context.Context, creation BotCreation) (response json.RawMessage, created bool, err error)
	GetBot(ctx context.Context, userID, botID string) (*Bot, error)
	GetBotBySlug(ctx context.Context, userID, sessionID, slug string) (*Bot, error)
	GetBotByThread(ctx context.Context, threadID string) (*Bot, error)
	UpdateBot(ctx context.Context, userID, botID string, profileJSON, progressJSON json.RawMessage, budgetMicros *int64, patches ...BotPatch) (*Bot, error)
	SetBotLifecycle(ctx context.Context, botID, threadID, lifecycleStatus string) error

	GetThread(ctx context.Context, threadID string) (*Thread, error)
	ListThreadsBySession(ctx context.Context, sessionID string) ([]Thread, error)
	ReleaseLease(ctx context.Context, threadID, ownerNode string, epoch int64, nextReadyAt *time.Time) error
	ExtendLease(ctx context.Context, guard LeaseGuard) error
	SetThreadBlockedUnknown(ctx context.Context, threadID string, blocked bool) error
	SetThreadLifecycle(ctx context.Context, threadID, lifecycle string) error
	MarkThreadReady(ctx context.Context, threadID string, at time.Time) error

	// Control Inbox & Turns (Atomic guards)
	EnqueueControl(ctx context.Context, item ControlInboxItem) (existing *ControlInboxItem, inserted bool, err error)
	// DeliverCrossBotMessage locks threads ORDER BY thread_id ASC to prevent AB-BA deadlocks,
	// writes control_inbox(BOT_MESSAGE) and wakes IDLE target thread atomically.
	DeliverCrossBotMessage(ctx context.Context, fromThreadID, toThreadID string, item ControlInboxItem, marker ...PeerWrite) error
	// NotifySwarmWorkerDone writes deterministic swarm_done:<workerID> into parent control_inbox
	// and updates parent next_ready_at in the same transaction.
	NotifySwarmWorkerDone(ctx context.Context, userID, parentThreadID, workerID string, payload json.RawMessage) error
	ListPendingInbox(ctx context.Context, threadID string, limit int, prioritizeTurn ...string) ([]ControlInboxItem, error)
	MarkInboxStatus(ctx context.Context, guard *LeaseGuard, id int64, status string, responseJSON json.RawMessage) error

	CreateTurn(ctx context.Context, guard *LeaseGuard, turn Turn) error
	GetTurn(ctx context.Context, turnID string) (*Turn, error)
	// GetTurnOrPending also resolves an accepted SUBMIT before Brain creates its turn.
	GetTurnOrPending(ctx context.Context, userID, threadID, turnID string) (*Turn, error)
	GetActiveTurn(ctx context.Context, threadID string) (*Turn, error)
	ListTurnsByThread(ctx context.Context, threadID string) ([]Turn, error)
	UpdateTurn(ctx context.Context, guard *LeaseGuard, turn Turn) error
	IncrementTurnSerialAndCancel(ctx context.Context, guard *LeaseGuard, threadID, turnID string) (*Turn, error)

	CreateRun(ctx context.Context, run Run) error
	UpdateRunStatus(ctx context.Context, runID, status string) error

	// Checkpoints, Events, Projections
	SaveCheckpoint(ctx context.Context, guard *LeaseGuard, cp Checkpoint) error
	GetLatestCheckpoint(ctx context.Context, threadID string) (*Checkpoint, error)
	ToggleReaction(ctx context.Context, threadID, requestID string, reaction Reaction) (Reaction, error)
	AppendThreadEvent(ctx context.Context, guard *LeaseGuard, evt ThreadEvent) (int64, error)
	ListThreadEvents(ctx context.Context, threadID string, afterSeq int64, committedOnly bool, limit int) ([]ThreadEvent, error)
	UpsertProjection(ctx context.Context, guard *LeaseGuard, proj Projection) error
	GetProjection(ctx context.Context, userID, threadID string) (*Projection, error)

	// Session Feed (Guard #4: strict row-locked monotonic feed_seq)
	AppendSessionFeed(ctx context.Context, userID, sessionID, kind string, payload json.RawMessage) (SessionFeedEvent, error)
	ListSessionFeed(ctx context.Context, userID, sessionID string, afterSeq int64, limit int) ([]SessionFeedEvent, error)

	// Tool Steps & Codemode Journal & UNKNOWN
	CreateToolStep(ctx context.Context, guard *LeaseGuard, step ToolStep) error
	GetToolStep(ctx context.Context, stepID string) (*ToolStep, error)
	GetCodemodeJournalStep(ctx context.Context, parentStepID string, callSeq int) (*ToolStep, error)
	UpdateToolStep(ctx context.Context, guard *LeaseGuard, step ToolStep) error
	HasCompletedScreenshot(ctx context.Context, userID, threadID, turnID, workspaceID string) (bool, error)
	ListPendingStepsForTurn(ctx context.Context, turnID string) ([]ToolStep, error)
	ListUnknownStepsDue(ctx context.Context, now time.Time, maxProbes, limit int) ([]ToolStep, error)
	CountUnknownStepsForThread(ctx context.Context, threadID string) (int, error)
	ReconcileUnknownStep(ctx context.Context, threadID, stepID, outcome, adminUser, evidence, resultSummary string) error

	// Interactions & Unified User Inbox
	CreateInteraction(ctx context.Context, guard *LeaseGuard, inter Interaction) error
	GetInteraction(ctx context.Context, interactionID string) (*Interaction, error)
	ResolveInteraction(ctx context.Context, interactionID, status, resolvedBy string, decisionJSON json.RawMessage) error
	SupersedeDesktopTakeover(ctx context.Context, guard *LeaseGuard, steerID int64, interactionID, summary string, result ThreadEvent) error
	CancelPendingInteractionsForThread(ctx context.Context, threadID string) error

	OpenUserInboxItem(ctx context.Context, item UserInboxItem) (*UserInboxItem, error)
	GetUserInboxItem(ctx context.Context, userID, itemID string) (*UserInboxItem, error)
	ListUserInboxItems(ctx context.Context, userID, status string) ([]UserInboxItem, error)
	ListUserInboxItemsPage(ctx context.Context, userID, status string, after *InboxCursor, limit int) ([]UserInboxItem, *InboxCursor, error)
	HasSessionAlwaysAllow(ctx context.Context, userID, sessionID, botID, workspaceID, toolName string) (bool, error)
	CommitResolution(ctx context.Context, resolution InboxResolution) error
	ResolveUserInboxItem(ctx context.Context, userID, itemID, status, resolvedBy string) (*UserInboxItem, error)
	CancelOpenInboxItemsForThread(ctx context.Context, threadID string) error

	// Swarm
	CreateSwarmJob(ctx context.Context, job SwarmJob) error
	GetSwarmJob(ctx context.Context, jobID string) (*SwarmJob, error)
	UpdateSwarmJobStatus(ctx context.Context, jobID, status string) error
	CreateSwarmWorker(ctx context.Context, worker SwarmWorker, thread Thread) error
	GetSwarmWorker(ctx context.Context, workerID string) (*SwarmWorker, error)
	GetSwarmWorkerByThread(ctx context.Context, threadID string) (*SwarmWorker, error)
	ListSwarmWorkersByJob(ctx context.Context, jobID string) ([]SwarmWorker, error)
	CountActiveSwarmWorkers(ctx context.Context, sessionID string) (int, error)
	UpdateSwarmWorker(ctx context.Context, worker SwarmWorker) error

	// Artifacts, Skills, MCP Bindings, Snapshots
	CreateArtifact(ctx context.Context, art Artifact) error
	GetArtifact(ctx context.Context, userID, artifactID string) (*Artifact, error)
	ListSkills(ctx context.Context, userID string) ([]Skill, error)
	GetSkill(ctx context.Context, userID, idOrSlug string) (*Skill, error)
	PublishSkill(ctx context.Context, skill Skill) error
	UpsertSkill(ctx context.Context, skill Skill, authorKind, authorID string) (*Skill, int, error)
	ListSkillRevisions(ctx context.Context, userID, skillID string) ([]SkillRevision, error)
	RevertSkill(ctx context.Context, userID, skillID string, revision int, authorID string) (*Skill, error)
	UpsertBotSkillBinding(ctx context.Context, b BotSkillBinding) (*BotSkillBinding, error)
	ListBotSkillBindings(ctx context.Context, userID, botID string) ([]BotSkillBinding, error)

	ListMCPBindings(ctx context.Context, userID, sessionID string) ([]MCPBinding, error)
	CreateMCPBinding(ctx context.Context, b MCPBinding) error
	ListMCPServers(ctx context.Context, userID string) ([]MCPServer, error)
	GetMCPServer(ctx context.Context, userID, serverID string) (*MCPServer, error)
	UpsertMCPServer(ctx context.Context, srv MCPServer) (*MCPServer, error)
	DeleteMCPServer(ctx context.Context, userID, serverID string) error
	UpsertBotMCPBinding(ctx context.Context, b BotMCPBinding) (*BotMCPBinding, error)
	ListBotMCPBindings(ctx context.Context, userID, botID string) ([]BotMCPBinding, error)
	ReplaceMCPToolCache(ctx context.Context, userID, serverID string, tools []MCPToolCacheEntry) error
	ListMCPToolCache(ctx context.Context, userID, serverID string) ([]MCPToolCacheEntry, error)
	CreateWorkspaceSnapshot(ctx context.Context, snap WorkspaceSnapshot) error
	ListWorkspaceSnapshots(ctx context.Context, userID, workspaceID string) ([]WorkspaceSnapshot, error)
}

// IdleCloudWorkspaceStore is an optional Repository extension implemented by
// PostgreSQL and in-memory stores to support automatic idle cloud workspace hibernation.
type IdleCloudWorkspaceStore interface {
	ListIdleCloudWorkspaces(ctx context.Context, idleBefore time.Time, limit int) ([]Workspace, error)
	UpdateWorkspaceStatus(ctx context.Context, workspaceID, status string) error
	GetUserComputer(ctx context.Context, userID string) (*UserComputer, error)
	UpsertUserComputer(ctx context.Context, uc UserComputer) error
}
