package cli

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// APIError represents the unified Control Plane error envelope from spec/02-api-cli-contract.md §1.
type APIError struct {
	StatusCode int    `json:"-"`
	Code       string `json:"code"`
	Message    string `json:"message"`
	TraceID    string `json:"trace_id,omitempty"`
}

func (e *APIError) Error() string {
	var parts []string
	if e.Code != "" {
		parts = append(parts, e.Code)
	} else if e.StatusCode > 0 {
		parts = append(parts, fmt.Sprintf("HTTP_%d", e.StatusCode))
	}
	if e.Message != "" {
		parts = append(parts, e.Message)
	}
	if e.TraceID != "" {
		parts = append(parts, "trace_id="+e.TraceID)
	}
	if len(parts) == 0 {
		return "api request failed"
	}
	return strings.Join(parts, ": ")
}

// NewUUIDv7 generates an RFC 9562 UUID v7 string for idempotent request_id headers/fields.
func NewUUIDv7() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	ms := uint64(time.Now().UnixMilli())
	b[0] = byte(ms >> 40)
	b[1] = byte(ms >> 32)
	b[2] = byte(ms >> 24)
	b[3] = byte(ms >> 16)
	b[4] = byte(ms >> 8)
	b[5] = byte(ms)
	// Version 7
	b[6] = (b[6] & 0x0f) | 0x70
	// RFC 4122 variant
	b[8] = (b[8] & 0x3f) | 0x80
	// Ensure non-zero random tie-breaker if entropy was mocked/zero
	if binary.BigEndian.Uint64(b[8:]) == 0x8000000000000000 {
		b[15] = 1
	}
	var out [36]byte
	hex.Encode(out[0:8], b[0:4])
	out[8] = '-'
	hex.Encode(out[9:13], b[4:6])
	out[13] = '-'
	hex.Encode(out[14:18], b[6:8])
	out[18] = '-'
	hex.Encode(out[19:23], b[8:10])
	out[23] = '-'
	hex.Encode(out[24:36], b[10:16])
	return string(out[:])
}

// Client is a pure net/http thin client for the lyon-core Control Plane REST + Dual-Plane SSE API.
type Client struct {
	SessionID         string // session feed fallback for pre-1.1 servers
	BaseURL           string
	UserAPIKey        string
	AdminAPIKey       string
	HTTPClient        *http.Client
	StreamHTTPClient  *http.Client
	ReconnectMinDelay time.Duration
	ReconnectMaxDelay time.Duration
}

// NewClient constructs a Client from Config.
func NewClient(cfg Config) *Client {
	base := strings.TrimRight(strings.TrimSpace(cfg.RuntimeURL), "/")
	if base == "" {
		base = DefaultRuntimeURL
	}
	return &Client{
		BaseURL:     base,
		UserAPIKey:  strings.TrimSpace(cfg.UserAPIKey),
		AdminAPIKey: strings.TrimSpace(cfg.AdminAPIKey),
		HTTPClient: &http.Client{
			Timeout: 30 * time.Second,
		},
		StreamHTTPClient: &http.Client{
			Timeout: 0, // SSE streams are long-lived; cancel via context.
		},
		ReconnectMinDelay: 250 * time.Millisecond,
		ReconnectMaxDelay: 5 * time.Second,
	}
}

func (c *Client) httpClient() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return http.DefaultClient
}

func (c *Client) streamClient() *http.Client {
	if c.StreamHTTPClient != nil {
		return c.StreamHTTPClient
	}
	return &http.Client{Timeout: 0}
}

func (c *Client) bearerFor(path string) string {
	if (strings.HasPrefix(path, "/admin/") || strings.HasPrefix(path, "/v1/admin/")) && c.AdminAPIKey != "" {
		return c.AdminAPIKey
	}
	return c.UserAPIKey
}

func (c *Client) doJSON(ctx context.Context, method, path string, reqBody any, out any) error {
	var bodyReader io.Reader
	if reqBody != nil {
		buf, err := json.Marshal(reqBody)
		if err != nil {
			return fmt.Errorf("encode request: %w", err)
		}
		bodyReader = bytes.NewReader(buf)
	}
	fullURL := strings.TrimRight(c.BaseURL, "/") + path
	req, err := http.NewRequestWithContext(ctx, method, fullURL, bodyReader)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if tok := c.bearerFor(path); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		apiErr := &APIError{StatusCode: resp.StatusCode}
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, apiErr)
		}
		if apiErr.Message == "" {
			apiErr.Message = strings.TrimSpace(string(raw))
		}
		if apiErr.Message == "" {
			apiErr.Message = http.StatusText(resp.StatusCode)
		}
		return apiErr
	}
	if out == nil || len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	if rawOut, ok := out.(*json.RawMessage); ok {
		*rawOut = append((*rawOut)[:0], raw...)
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("decode response from %s %s: %w", method, path, err)
	}
	return nil
}

// decodeList handles both bare JSON arrays `[...]` and wrapped objects `{"items":[...]}`, `{"sessions":[...]}`, etc.
func decodeList[T any](raw json.RawMessage, keys ...string) ([]T, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	if trimmed[0] == '[' {
		var items []T
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return nil, err
		}
		return items, nil
	}
	var env map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return nil, err
	}
	candidates := append(append([]string{}, keys...), "items", "data")
	for _, k := range candidates {
		if field, ok := env[k]; ok && len(bytes.TrimSpace(field)) > 0 && !bytes.Equal(bytes.TrimSpace(field), []byte("null")) {
			var items []T
			if err := json.Unmarshal(field, &items); err != nil {
				return nil, err
			}
			return items, nil
		}
	}
	return nil, nil
}

// --- DTOs matching spec/02-api-cli-contract.md & api/openapi/v1.yaml ---

type Session struct {
	SessionID          string    `json:"session_id"`
	UserID             string    `json:"user_id,omitempty"`
	DefaultWorkspaceID string    `json:"default_workspace_id,omitempty"`
	CloudWorkspaceID   string    `json:"cloud_workspace_id,omitempty"`
	Status             string    `json:"status,omitempty"`
	Preview            string    `json:"preview,omitempty"`
	LastFeedSeq        int64     `json:"last_feed_seq,omitempty"`
	CreatedAt          time.Time `json:"created_at,omitempty"`
}

type Workspace struct {
	WorkspaceID   string    `json:"workspace_id"`
	SessionID     string    `json:"session_id,omitempty"`
	ExecutionKind string    `json:"execution_kind,omitempty"` // LOCAL | CLOUD
	Provisioner   string    `json:"provisioner,omitempty"`
	Status        string    `json:"status,omitempty"`
	LocalRootHint string    `json:"local_root_hint,omitempty"`
	OSArch        string    `json:"os_arch,omitempty"`
	PolicyProfile string    `json:"policy_profile,omitempty"`
	CreatedAt     time.Time `json:"created_at,omitempty"`
}

type Bot struct {
	Hidden           bool            `json:"hidden"`
	MainThreadID     string          `json:"main_thread_id,omitempty"`
	ActiveSwarmCount int             `json:"active_swarm_count,omitempty"`
	BotID            string          `json:"bot_id"`
	SessionID        string          `json:"session_id,omitempty"`
	ThreadID         string          `json:"thread_id,omitempty"`
	Slug             string          `json:"slug"`
	IsPrimary        bool            `json:"is_primary,omitempty"`
	LifecycleStatus  string          `json:"lifecycle_status,omitempty"`
	ProfileJSON      json.RawMessage `json:"profile_json,omitempty"`
	ProgressJSON     json.RawMessage `json:"progress_json,omitempty"`
	ThreadPreview    string          `json:"thread_preview,omitempty"`
	CreatedAt        time.Time       `json:"created_at,omitempty"`
}

type Thread struct {
	ThreadID        string `json:"thread_id"`
	SessionID       string `json:"session_id,omitempty"`
	AgentName       string `json:"agent_name,omitempty"`
	Kind            string `json:"kind,omitempty"`
	LifecycleStatus string `json:"lifecycle_status,omitempty"`
	BlockedUnknown  bool   `json:"blocked_unknown,omitempty"`
	LastEventSeq    int64  `json:"last_event_seq,omitempty"`
}

type CreateSessionReq struct {
	RequestID     string `json:"request_id,omitempty"`
	ExecutionMode string `json:"execution_kind,omitempty"` // LOCAL | CLOUD
	LocalRootHint string `json:"local_root_hint,omitempty"`
	OSArch        string `json:"os_arch,omitempty"`
	WakeCloud     bool   `json:"wake_cloud,omitempty"`
	Model         string `json:"model,omitempty"`
}

// CreateSessionResp supports both flat and nested session creation responses.
type CreateSessionResp struct {
	SessionID          string     `json:"session_id,omitempty"`
	ThreadID           string     `json:"thread_id,omitempty"`
	BotID              string     `json:"bot_id,omitempty"`
	DefaultWorkspaceID string     `json:"default_workspace_id,omitempty"`
	CloudWorkspaceID   string     `json:"cloud_workspace_id,omitempty"`
	WorkspaceID        string     `json:"workspace_id,omitempty"`
	Status             string     `json:"status,omitempty"`
	Session            *Session   `json:"session,omitempty"`
	PrimaryBot         *Bot       `json:"primary_bot,omitempty"`
	Thread             *Thread    `json:"thread,omitempty"`
	Workspace          *Workspace `json:"workspace,omitempty"`
}

func (r *CreateSessionResp) GetSessionID() string {
	if r.SessionID != "" {
		return r.SessionID
	}
	if r.Session != nil {
		return r.Session.SessionID
	}
	return ""
}

func (r *CreateSessionResp) GetThreadID() string {
	if r.ThreadID != "" {
		return r.ThreadID
	}
	if r.Thread != nil && r.Thread.ThreadID != "" {
		return r.Thread.ThreadID
	}
	if r.PrimaryBot != nil {
		return firstNonEmpty(r.PrimaryBot.ThreadID, r.PrimaryBot.MainThreadID)
	}
	return ""
}

func (r *CreateSessionResp) GetBotID() string {
	if r.BotID != "" {
		return r.BotID
	}
	if r.PrimaryBot != nil {
		return r.PrimaryBot.BotID
	}
	return ""
}

func (r *CreateSessionResp) GetWorkspaceID() string {
	if r.WorkspaceID != "" {
		return r.WorkspaceID
	}
	if r.DefaultWorkspaceID != "" {
		return r.DefaultWorkspaceID
	}
	if r.Workspace != nil && r.Workspace.WorkspaceID != "" {
		return r.Workspace.WorkspaceID
	}
	if r.Session != nil {
		if r.Session.DefaultWorkspaceID != "" {
			return r.Session.DefaultWorkspaceID
		}
		if r.Session.CloudWorkspaceID != "" {
			return r.Session.CloudWorkspaceID
		}
	}
	return r.CloudWorkspaceID
}

type PairLocalReq struct {
	SessionID string `json:"session_id"`
	RootHint  string `json:"root_hint"`
	OSArch    string `json:"os_arch"`
}

type PairLocalResp struct {
	WorkspaceID      string `json:"workspace_id"`
	TunnelEndpoint   string `json:"tunnel_endpoint"`
	PairToken        string `json:"pair_token"`
	ExpiresInSeconds int    `json:"expires_in_seconds"`
}

type WakeCloudReq struct {
	RequestID    string `json:"request_id,omitempty"`
	ImageProfile string `json:"image_profile,omitempty"`
}

type WakeCloudResp struct {
	WorkspaceID   string     `json:"workspace_id,omitempty"`
	SessionID     string     `json:"session_id,omitempty"`
	ExecutionKind string     `json:"execution_kind,omitempty"`
	Provisioner   string     `json:"provisioner,omitempty"`
	Status        string     `json:"status,omitempty"`
	Workspace     *Workspace `json:"workspace,omitempty"`
}

func (r *WakeCloudResp) GetWorkspaceID() string {
	if r.WorkspaceID != "" {
		return r.WorkspaceID
	}
	if r.Workspace != nil {
		return r.Workspace.WorkspaceID
	}
	return ""
}

func (r *WakeCloudResp) GetStatus() string {
	if r.Status != "" {
		return r.Status
	}
	if r.Workspace != nil {
		return r.Workspace.Status
	}
	return ""
}

type CreateBotReq struct {
	RequestID       string          `json:"request_id,omitempty"`
	Slug            string          `json:"slug"`
	Instructions    string          `json:"instructions,omitempty"`
	Model           string          `json:"model,omitempty"`
	ReasoningEffort string          `json:"reasoning_effort,omitempty"`
	ProfileJSON     json.RawMessage `json:"profile_json,omitempty"`
}

type PatchBotReq struct {
	Hidden          *bool           `json:"hidden,omitempty"`
	BudgetMicros    *int64          `json:"budget_micros,omitempty"`
	Model           string          `json:"model,omitempty"`
	ReasoningEffort string          `json:"reasoning_effort,omitempty"`
	Instructions    string          `json:"instructions,omitempty"`
	ProfileJSON     json.RawMessage `json:"profile_json,omitempty"`
}

type BotProgress struct {
	BotID           string          `json:"bot_id,omitempty"`
	Slug            string          `json:"slug,omitempty"`
	ThreadID        string          `json:"thread_id,omitempty"`
	LifecycleStatus string          `json:"lifecycle_status,omitempty"`
	Status          string          `json:"status,omitempty"`
	Summary         string          `json:"summary,omitempty"`
	Progress        json.RawMessage `json:"progress,omitempty"`
	ProgressJSON    json.RawMessage `json:"progress_json,omitempty"`
}

type SubmitTurnReq struct {
	TargetWorkspaceID     string         `json:"target_workspace_id,omitempty"`
	Options               map[string]any `json:"options,omitempty"`
	RequestID             string         `json:"request_id"`
	Input                 string         `json:"input"`
	ExecutionHint         string         `json:"execution_hint,omitempty"` // AUTO | LOCAL | CLOUD
	AttachmentArtifactIDs []string       `json:"attachment_artifact_ids,omitempty"`
}

type SubmitTurnResp struct {
	TurnID   string `json:"turn_id"`
	ThreadID string `json:"thread_id"`
	Status   string `json:"status"`
	Cursor   int64  `json:"cursor"`
	Revision int64  `json:"revision,omitempty"`
}

type ControlTurnReq struct {
	RequestID        string `json:"request_id"`
	Kind             string `json:"kind"` // STEER | CANCEL | PAUSE | RESUME
	Text             string `json:"text,omitempty"`
	ExpectedRevision int64  `json:"expected_revision,omitempty"`
}

type ControlTurnResp struct {
	Status   string `json:"status"`
	TurnID   string `json:"turn_id,omitempty"`
	Revision int64  `json:"revision,omitempty"`
}

type CompactThreadReq struct {
	RequestID string `json:"request_id"`
}

type CompactThreadResp struct {
	Status   string `json:"status"`
	ThreadID string `json:"thread_id,omitempty"`
	Seq      int64  `json:"seq,omitempty"`
}

type ThreadSnapshot struct {
	BlockedUnknown bool            `json:"blocked_unknown,omitempty"`
	Reason         string          `json:"reason,omitempty"`
	DeltaCursor    string          `json:"delta_cursor,omitempty"`
	ThreadID       string          `json:"thread_id"`
	LastSeq        int64           `json:"last_seq"`
	Status         string          `json:"status,omitempty"`
	TurnID         string          `json:"turn_id,omitempty"`
	Revision       int64           `json:"revision,omitempty"`
	SnapshotJSON   json.RawMessage `json:"snapshot_json,omitempty"`
	UpdatedAt      time.Time       `json:"updated_at,omitempty"`
}

func (s *ThreadSnapshot) UnmarshalJSON(data []byte) error {
	type legacy ThreadSnapshot
	var wire struct {
		legacy
		AppliedSeq *int64          `json:"applied_seq"`
		Snapshot   json.RawMessage `json:"snapshot"`
		Turn       *legacy         `json:"turn"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	*s = ThreadSnapshot(wire.legacy)
	if wire.AppliedSeq != nil {
		s.LastSeq = *wire.AppliedSeq
	}
	if wire.Snapshot != nil {
		s.SnapshotJSON = wire.Snapshot
	}
	if t := wire.Turn; t != nil {
		s.TurnID, s.Status, s.Revision = firstNonEmpty(t.TurnID, s.TurnID), firstNonEmpty(t.Status, s.Status), t.Revision
		s.BlockedUnknown = s.BlockedUnknown || t.BlockedUnknown
		s.Reason = firstNonEmpty(t.Reason, s.Reason)
	}
	return nil
}

type InboxItem struct {
	Catastrophic bool            `json:"catastrophic,omitempty"`
	ItemID       string          `json:"item_id"`
	SessionID    string          `json:"session_id,omitempty"`
	ThreadID     string          `json:"thread_id,omitempty"`
	BotID        string          `json:"bot_id,omitempty"`
	Kind         string          `json:"kind"` // APPROVAL | QUESTION | MCP_TRUST | UNKNOWN_RECONCILE | BOT_ESCALATION
	Priority     int             `json:"priority,omitempty"`
	Title        string          `json:"title"`
	PayloadJSON  json.RawMessage `json:"payload_json,omitempty"`
	Status       string          `json:"status"` // OPEN | RESOLVED | CANCELLED
	CreatedAt    time.Time       `json:"created_at,omitempty"`
}

type ResolveInboxReq struct {
	RequestID    string `json:"request_id"`
	Decision     string `json:"decision,omitempty"`
	Answer       string `json:"answer,omitempty"`
	Comment      string `json:"comment,omitempty"`
	ConfigSHA256 string `json:"config_sha256,omitempty"`
}

type ResolveInboxResp struct {
	ItemID string `json:"item_id,omitempty"`
	Status string `json:"status,omitempty"`
}

type WorktreeMount struct {
	MountID         string    `json:"mount_id"`
	WorkspaceID     string    `json:"workspace_id,omitempty"`
	ThreadID        string    `json:"thread_id,omitempty"`
	Alias           string    `json:"alias,omitempty"`
	MountMode       string    `json:"mount_mode,omitempty"`
	WorktreeRelPath string    `json:"worktree_rel_path,omitempty"`
	BaseCommit      string    `json:"base_commit,omitempty"`
	Status          string    `json:"status,omitempty"`
	RoleDesc        string    `json:"role_desc,omitempty"`
	SummaryText     string    `json:"summary_text,omitempty"`
	DiffArtifactID  string    `json:"diff_artifact_id,omitempty"`
	CreatedAt       time.Time `json:"created_at,omitempty"`
}

type WorktreeActionResp struct {
	MountID string `json:"mount_id,omitempty"`
	Status  string `json:"status,omitempty"`
	Summary string `json:"summary,omitempty"`
}

type ModelInfo struct {
	ID            string `json:"id"`
	Provider      string `json:"provider,omitempty"`
	API           string `json:"api,omitempty"`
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

type WorkspaceSnapshot struct {
	SnapshotID  string    `json:"snapshot_id"`
	WorkspaceID string    `json:"workspace_id,omitempty"`
	TriggerKind string    `json:"trigger_kind,omitempty"`
	Status      string    `json:"status,omitempty"`
	ManifestKey string    `json:"manifest_key,omitempty"`
	FileCount   int       `json:"file_count,omitempty"`
	SizeBytes   int64     `json:"size_bytes,omitempty"`
	CreatedAt   time.Time `json:"created_at,omitempty"`
}

type Skill struct {
	SkillID       string    `json:"skill_id,omitempty"`
	Name          string    `json:"name"`
	Slug          string    `json:"slug,omitempty"`
	Description   string    `json:"description,omitempty"`
	Version       string    `json:"version"`
	ContentSHA    string    `json:"content_sha,omitempty"`
	ArtifactURI   string    `json:"artifact_uri,omitempty"`
	Summary       string    `json:"summary,omitempty"`
	Enabled       bool      `json:"enabled,omitempty"`
	DefaultGlobal bool      `json:"default_global,omitempty"`
	Mode          string    `json:"mode,omitempty"`
	BindMode      string    `json:"bind_mode,omitempty"`
	CreatedAt     time.Time `json:"created_at,omitempty"`
}

type PublishSkillReq struct {
	RequestID   string `json:"request_id,omitempty"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	Summary     string `json:"summary"`
	Content     string `json:"content,omitempty"`
	ArtifactURI string `json:"artifact_uri,omitempty"`
}

type PresignUploadReq struct {
	Filename    string `json:"filename"`
	MimeType    string `json:"mime_type,omitempty"`
	SizeBytes   int64  `json:"size_bytes,omitempty"`
	SessionID   string `json:"session_id,omitempty"`
	WorkspaceID string `json:"workspace_id,omitempty"`
}

type PresignUploadResp struct {
	ArtifactID       string `json:"artifact_id"`
	UploadURL        string `json:"upload_url"`
	OSSKey           string `json:"oss_key,omitempty"`
	ExpiresInSeconds int    `json:"expires_in_seconds,omitempty"`
}

type ArtifactDownloadResp struct {
	ArtifactID       string `json:"artifact_id"`
	DownloadURL      string `json:"download_url"`
	Filename         string `json:"filename,omitempty"`
	SizeBytes        int64  `json:"size_bytes,omitempty"`
	ExpiresInSeconds int    `json:"expires_in_seconds,omitempty"`
}

type MCPServerStatus struct {
	Name      string `json:"name"`
	Transport string `json:"transport,omitempty"`
	Status    string `json:"status,omitempty"`
	Trusted   bool   `json:"trusted,omitempty"`
	ToolCount int    `json:"tool_count,omitempty"`
}

type MCPStatusResp struct {
	WorkspaceID  string            `json:"workspace_id,omitempty"`
	Trusted      bool              `json:"trusted,omitempty"`
	ConfigSHA256 string            `json:"config_sha256,omitempty"`
	Servers      []MCPServerStatus `json:"servers,omitempty"`
}

type BindMCPReq struct {
	RequestID   string `json:"request_id,omitempty"`
	Name        string `json:"name"`
	Transport   string `json:"transport,omitempty"` // STREAMABLE_HTTP | HTTP_SSE
	EndpointURL string `json:"endpoint_url"`
	SecretRef   string `json:"secret_ref,omitempty"`
}

type MCPBinding struct {
	BindingID   string `json:"binding_id"`
	Name        string `json:"name"`
	Transport   string `json:"transport,omitempty"`
	EndpointURL string `json:"endpoint_url,omitempty"`
	Enabled     bool   `json:"enabled,omitempty"`
}

type ReconcileStepReq struct {
	RequestID     string `json:"request_id,omitempty"`
	Outcome       string `json:"outcome"` // COMPLETED | FAILED
	Evidence      string `json:"evidence"`
	ResultSummary string `json:"result_summary,omitempty"`
}

// UserReconcileStepReq is the owner HUMAN_ORIGIN self-rescue request for POST /v1/threads/{tid}/steps/{step_id}/reconcile.
type UserReconcileStepReq struct {
	RequestID string `json:"request_id"`
	Decision  string `json:"decision"` // MARK_FAILED | MARK_COMPLETED
	Reason    string `json:"reason,omitempty"`
}

type ReconcileStepResp struct {
	ThreadID string `json:"thread_id,omitempty"`
	StepID   string `json:"step_id,omitempty"`
	Outcome  string `json:"outcome,omitempty"`
	Decision string `json:"decision,omitempty"`
	Status   string `json:"status,omitempty"`
}

// --- REST Endpoints ---

func (c *Client) Healthz(ctx context.Context) error {
	return c.doJSON(ctx, http.MethodGet, "/healthz", nil, nil)
}

func (c *Client) CreateSession(ctx context.Context, req CreateSessionReq) (*CreateSessionResp, error) {
	if req.RequestID == "" {
		req.RequestID = NewUUIDv7()
	}
	var resp CreateSessionResp
	if err := c.doJSON(ctx, http.MethodPost, "/v1/sessions", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) ListSessions(ctx context.Context) ([]Session, error) {
	var raw json.RawMessage
	if err := c.doJSON(ctx, http.MethodGet, "/v1/sessions", nil, &raw); err != nil {
		return nil, err
	}
	return decodeList[Session](raw, "sessions")
}

func (c *Client) DeleteSession(ctx context.Context, sessionID string) error {
	path := fmt.Sprintf("/v1/sessions/%s", url.PathEscape(sessionID))
	return c.doJSON(ctx, http.MethodDelete, path, nil, nil)
}

func (c *Client) PairLocalWorkspace(ctx context.Context, req PairLocalReq) (*PairLocalResp, error) {
	var resp PairLocalResp
	if err := c.doJSON(ctx, http.MethodPost, "/v1/workspaces/local/pair", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) WakeCloudWorkspace(ctx context.Context, sessionID string, req WakeCloudReq) (*WakeCloudResp, error) {
	if req.RequestID == "" {
		req.RequestID = NewUUIDv7()
	}
	path := fmt.Sprintf("/v1/sessions/%s/workspaces/cloud/wake", url.PathEscape(sessionID))
	var resp WakeCloudResp
	if err := c.doJSON(ctx, http.MethodPost, path, req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) ListBots(ctx context.Context, sessionID string) ([]Bot, error) {
	path := fmt.Sprintf("/v1/sessions/%s/bots", url.PathEscape(sessionID))
	var raw json.RawMessage
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return nil, err
	}
	return decodeList[Bot](raw, "bots")
}

func (c *Client) CreateBot(ctx context.Context, sessionID string, req CreateBotReq) (*Bot, error) {
	if req.RequestID == "" {
		req.RequestID = NewUUIDv7()
	}
	path := fmt.Sprintf("/v1/sessions/%s/bots", url.PathEscape(sessionID))
	var raw json.RawMessage
	if err := c.doJSON(ctx, http.MethodPost, path, req, &raw); err != nil {
		return nil, err
	}
	var wrapped struct {
		Bot *Bot `json:"bot"`
	}
	if err := json.Unmarshal(raw, &wrapped); err == nil && wrapped.Bot != nil && wrapped.Bot.BotID != "" {
		return wrapped.Bot, nil
	}
	var bot Bot
	if err := json.Unmarshal(raw, &bot); err != nil {
		return nil, err
	}
	return &bot, nil
}

func (c *Client) GetBot(ctx context.Context, botID string) (*Bot, error) {
	path := fmt.Sprintf("/v1/bots/%s", url.PathEscape(botID))
	var bot Bot
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &bot); err != nil {
		return nil, err
	}
	return &bot, nil
}

func (c *Client) PatchBot(ctx context.Context, botID string, req PatchBotReq) (*Bot, error) {
	path := fmt.Sprintf("/v1/bots/%s", url.PathEscape(botID))
	var bot Bot
	if err := c.doJSON(ctx, http.MethodPatch, path, req, &bot); err != nil {
		return nil, err
	}
	return &bot, nil
}

func (c *Client) DeleteBot(ctx context.Context, botID string) error {
	path := fmt.Sprintf("/v1/bots/%s", url.PathEscape(botID))
	return c.doJSON(ctx, http.MethodDelete, path, nil, nil)
}

func (c *Client) GetBotProgress(ctx context.Context, botID string) (*BotProgress, error) {
	path := fmt.Sprintf("/v1/bots/%s/progress", url.PathEscape(botID))
	var prog BotProgress
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &prog); err != nil {
		return nil, err
	}
	return &prog, nil
}

func (c *Client) SubmitTurn(ctx context.Context, threadID string, req SubmitTurnReq) (*SubmitTurnResp, error) {
	if req.RequestID == "" {
		req.RequestID = NewUUIDv7()
	}
	if req.ExecutionHint == "" {
		req.ExecutionHint = "AUTO"
	}
	path := fmt.Sprintf("/v1/threads/%s/turns", url.PathEscape(threadID))
	var resp SubmitTurnResp
	if err := c.doJSON(ctx, http.MethodPost, path, req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) ControlTurn(ctx context.Context, threadID, turnID string, req ControlTurnReq) (*ControlTurnResp, error) {
	if req.RequestID == "" {
		req.RequestID = NewUUIDv7()
	}
	path := fmt.Sprintf("/v1/threads/%s/turns/%s/control", url.PathEscape(threadID), url.PathEscape(turnID))
	var resp ControlTurnResp
	if err := c.doJSON(ctx, http.MethodPost, path, req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) CompactThread(ctx context.Context, threadID string) (*CompactThreadResp, error) {
	path := fmt.Sprintf("/v1/threads/%s/compact", url.PathEscape(threadID))
	var resp CompactThreadResp
	if err := c.doJSON(ctx, http.MethodPost, path, CompactThreadReq{RequestID: NewUUIDv7()}, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) GetThreadSnapshot(ctx context.Context, threadID string) (*ThreadSnapshot, error) {
	path := fmt.Sprintf("/v1/threads/%s/snapshot", url.PathEscape(threadID))
	var snap ThreadSnapshot
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &snap); err != nil {
		return nil, err
	}
	return &snap, nil
}

func (c *Client) ListInbox(ctx context.Context, status string) ([]InboxItem, error) {
	path := "/v1/inbox"
	if strings.TrimSpace(status) != "" {
		path += "?status=" + url.QueryEscape(status)
	}
	var raw json.RawMessage
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return nil, err
	}
	return decodeList[InboxItem](raw, "inbox", "inbox_items")
}

func (c *Client) ResolveInbox(ctx context.Context, itemID string, req ResolveInboxReq) (*ResolveInboxResp, error) {
	if req.RequestID == "" {
		req.RequestID = NewUUIDv7()
	}
	path := fmt.Sprintf("/v1/inbox/%s/resolve", url.PathEscape(itemID))
	var resp ResolveInboxResp
	if err := c.doJSON(ctx, http.MethodPost, path, req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) ListWorktrees(ctx context.Context, workspaceID string) ([]WorktreeMount, error) {
	path := fmt.Sprintf("/v1/workspaces/%s/worktrees", url.PathEscape(workspaceID))
	var raw json.RawMessage
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return nil, err
	}
	type nestedEntry struct {
		Mount  *WorktreeMount `json:"mount,omitempty"`
		Worker *struct {
			WorkerID       string `json:"worker_id,omitempty"`
			RoleDesc       string `json:"role_desc,omitempty"`
			Status         string `json:"status,omitempty"`
			SummaryText    string `json:"summary_text,omitempty"`
			DiffArtifactID string `json:"diff_artifact_id,omitempty"`
		} `json:"worker,omitempty"`
		// Flat fields fallback
		WorktreeMount
	}
	items, err := decodeList[nestedEntry](raw, "worktrees", "mounts")
	if err != nil {
		return nil, err
	}
	out := make([]WorktreeMount, 0, len(items))
	for _, it := range items {
		var m WorktreeMount
		if it.Mount != nil && it.Mount.MountID != "" {
			m = *it.Mount
		} else {
			m = it.WorktreeMount
		}
		if it.Worker != nil {
			if m.RoleDesc == "" {
				m.RoleDesc = it.Worker.RoleDesc
			}
			if m.SummaryText == "" {
				m.SummaryText = it.Worker.SummaryText
			}
			if m.DiffArtifactID == "" {
				m.DiffArtifactID = it.Worker.DiffArtifactID
			}
		}
		out = append(out, m)
	}
	return out, nil
}

func (c *Client) MergeWorktree(ctx context.Context, workspaceID, mountID string) (*WorktreeActionResp, error) {
	path := fmt.Sprintf("/v1/workspaces/%s/worktrees/%s/merge", url.PathEscape(workspaceID), url.PathEscape(mountID))
	var resp WorktreeActionResp
	if err := c.doJSON(ctx, http.MethodPost, path, map[string]string{"request_id": NewUUIDv7()}, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) DiscardWorktree(ctx context.Context, workspaceID, mountID string) (*WorktreeActionResp, error) {
	path := fmt.Sprintf("/v1/workspaces/%s/worktrees/%s/discard", url.PathEscape(workspaceID), url.PathEscape(mountID))
	var resp WorktreeActionResp
	if err := c.doJSON(ctx, http.MethodPost, path, map[string]string{"request_id": NewUUIDv7()}, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) ListModels(ctx context.Context) ([]ModelInfo, error) {
	var raw json.RawMessage
	if err := c.doJSON(ctx, http.MethodGet, "/v1/models", nil, &raw); err != nil {
		return nil, err
	}
	return decodeList[ModelInfo](raw, "models")
}

func (c *Client) CreateSnapshot(ctx context.Context, workspaceID string) (*WorkspaceSnapshot, error) {
	path := fmt.Sprintf("/v1/workspaces/%s/snapshots", url.PathEscape(workspaceID))
	var resp WorkspaceSnapshot
	body := map[string]string{
		"request_id":   NewUUIDv7(),
		"trigger_kind": "MANUAL",
	}
	if err := c.doJSON(ctx, http.MethodPost, path, body, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) ListSkills(ctx context.Context) ([]Skill, error) {
	return c.ListSkillsForBot(ctx, "")
}

func (c *Client) ListSkillsForBot(ctx context.Context, botID string) ([]Skill, error) {
	path := "/v1/skills"
	if strings.TrimSpace(botID) != "" {
		path += "?bot_id=" + url.QueryEscape(strings.TrimSpace(botID))
	}
	var raw json.RawMessage
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return nil, err
	}
	return decodeList[Skill](raw, "skills")
}

func (c *Client) PublishSkill(ctx context.Context, req PublishSkillReq) (*Skill, error) {
	if req.RequestID == "" {
		req.RequestID = NewUUIDv7()
	}
	var resp Skill
	if err := c.doJSON(ctx, http.MethodPost, "/v1/skills/publish", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) PresignUpload(ctx context.Context, req PresignUploadReq) (*PresignUploadResp, error) {
	var resp PresignUploadResp
	if err := c.doJSON(ctx, http.MethodPost, "/v1/uploads/presign", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) DownloadArtifact(ctx context.Context, artifactID string) (*ArtifactDownloadResp, error) {
	path := fmt.Sprintf("/v1/artifacts/%s/download", url.PathEscape(artifactID))
	var resp ArtifactDownloadResp
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) GetMCPStatus(ctx context.Context, workspaceID string) (*MCPStatusResp, error) {
	path := fmt.Sprintf("/v1/workspaces/%s/mcp/status", url.PathEscape(workspaceID))
	var resp MCPStatusResp
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) BindMCP(ctx context.Context, sessionID string, req BindMCPReq) (*MCPBinding, error) {
	if req.RequestID == "" {
		req.RequestID = NewUUIDv7()
	}
	if req.Transport == "" {
		req.Transport = "STREAMABLE_HTTP"
	}
	path := fmt.Sprintf("/v1/sessions/%s/mcps", url.PathEscape(sessionID))
	var resp MCPBinding
	if err := c.doJSON(ctx, http.MethodPost, path, req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) AdminReconcileStep(ctx context.Context, threadID, stepID string, req ReconcileStepReq) (*ReconcileStepResp, error) {
	if req.RequestID == "" {
		req.RequestID = NewUUIDv7()
	}
	path := fmt.Sprintf("/admin/threads/%s/steps/%s/reconcile", url.PathEscape(threadID), url.PathEscape(stepID))
	var resp ReconcileStepResp
	if err := c.doJSON(ctx, http.MethodPost, path, req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// ReconcileStep calls owner HUMAN_ORIGIN self-rescue POST /v1/threads/{tid}/steps/{step_id}/reconcile.
func (c *Client) ReconcileStep(ctx context.Context, threadID, stepID string, req UserReconcileStepReq) (*ReconcileStepResp, error) {
	if req.RequestID == "" {
		req.RequestID = NewUUIDv7()
	}
	path := fmt.Sprintf("/v1/threads/%s/steps/%s/reconcile", url.PathEscape(threadID), url.PathEscape(stepID))
	var resp ReconcileStepResp
	if err := c.doJSON(ctx, http.MethodPost, path, req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// PingWorkspace probes GET /v1/workspaces/{wid}/fs/tree?path=.&limit=1 to verify that
// the paired local ws-daemon has finished registering its reverse tunnel with Control Plane.
func (c *Client) PingWorkspace(ctx context.Context, workspaceID string) error {
	path := fmt.Sprintf("/v1/workspaces/%s/fs/tree?path=.&limit=1", url.PathEscape(workspaceID))
	var raw json.RawMessage
	return c.doJSON(ctx, http.MethodGet, path, nil, &raw)
}

// --- Capability Market & Hot-Pluggable Packages (/v1/market/*) ---

type MarketPreset struct {
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	DisplayName      string   `json:"display_name,omitempty"`
	Kind             string   `json:"kind"`
	Description      string   `json:"description,omitempty"`
	SourceRef        string   `json:"source_ref,omitempty"`
	Version          string   `json:"version,omitempty"`
	Tags             []string `json:"tags,omitempty"`
	Featured         bool     `json:"featured,omitempty"`
	Builtin          bool     `json:"builtin,omitempty"`
	Installed        bool     `json:"installed"`
	InstalledVersion string   `json:"installed_version,omitempty"`
	SkillCount       int      `json:"skill_count,omitempty"`
	SyncStatus       string   `json:"sync_status,omitempty"`
}

type WorkspacePackageSync struct {
	WorkspaceID string `json:"workspace_id"`
	UserID      string `json:"user_id,omitempty"`
	PackageID   string `json:"package_id"`
	ChecksumSHA string `json:"checksum_sha,omitempty"`
	Status      string `json:"status"`
	LastError   string `json:"last_error,omitempty"`
}

type MarketPackage struct {
	UserID         string                 `json:"user_id,omitempty"`
	PackageID      string                 `json:"package_id"`
	Kind           string                 `json:"kind"`
	Scope          string                 `json:"scope"`
	DisplayName    string                 `json:"display_name,omitempty"`
	SourceRef      string                 `json:"source_ref,omitempty"`
	Version        string                 `json:"version,omitempty"`
	ChecksumSHA    string                 `json:"checksum_sha,omitempty"`
	SkillCount     int                    `json:"skill_count"`
	WorkspaceSyncs []WorkspacePackageSync `json:"workspace_syncs,omitempty"`
}

type MarketInstallReq struct {
	RequestID      string            `json:"request_id"`
	PresetID       string            `json:"preset_id,omitempty"`
	GitHubRef      string            `json:"github_ref,omitempty"`
	SourceURL      string            `json:"source_url,omitempty"`
	MCPURL         string            `json:"mcp_url,omitempty"`
	MCPName        string            `json:"mcp_name,omitempty"`
	MCPTransport   string            `json:"mcp_transport,omitempty"`
	MCPServersJSON string            `json:"mcp_servers_json,omitempty"`
	AuthToken      string            `json:"auth_token,omitempty"`
	Headers        map[string]string `json:"headers,omitempty"`
	Scope          string            `json:"scope,omitempty"`
}

type MarketInstallResp struct {
	Package        MarketPackage          `json:"package"`
	SkillsCount    int                    `json:"skills_count"`
	WorkspaceSyncs []WorkspacePackageSync `json:"workspace_syncs,omitempty"`
}

type MarketUploadReq struct {
	RequestID   string
	PackageID   string
	DisplayName string
	Filename    string
	Data        []byte
	Scope       string
}

func (c *Client) ListMarketPresets(ctx context.Context) ([]MarketPreset, error) {
	var resp struct {
		Presets []MarketPreset `json:"presets"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/v1/market/presets", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Presets, nil
}

func (c *Client) ListMarketPackages(ctx context.Context) ([]MarketPackage, error) {
	var resp struct {
		Packages []MarketPackage `json:"packages"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/v1/market/packages", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Packages, nil
}

func (c *Client) InstallMarketPackage(ctx context.Context, req MarketInstallReq) (*MarketInstallResp, error) {
	if req.RequestID == "" {
		req.RequestID = NewUUIDv7()
	}
	var resp MarketInstallResp
	if err := c.doJSON(ctx, http.MethodPost, "/v1/market/install", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) UploadMarketPackage(ctx context.Context, req MarketUploadReq) (*MarketInstallResp, error) {
	if req.RequestID == "" {
		req.RequestID = NewUUIDv7()
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("request_id", req.RequestID)
	if req.PackageID != "" {
		_ = mw.WriteField("package_id", req.PackageID)
	}
	if req.DisplayName != "" {
		_ = mw.WriteField("display_name", req.DisplayName)
	}
	if req.Scope != "" {
		_ = mw.WriteField("scope", req.Scope)
	}
	fname := req.Filename
	if fname == "" {
		fname = "SKILL.md"
	}
	fw, err := mw.CreateFormFile("file", fname)
	if err != nil {
		return nil, err
	}
	if _, err := fw.Write(req.Data); err != nil {
		return nil, err
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/v1/market/upload", &buf)
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", mw.FormDataContentType())
	httpReq.Header.Set("Accept", "application/json")
	if tok := c.bearerFor("/v1/market/upload"); tok != "" {
		httpReq.Header.Set("Authorization", "Bearer "+tok)
	}

	httpResp, err := c.httpClient().Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer httpResp.Body.Close()
	bodyBytes, err := io.ReadAll(io.LimitReader(httpResp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if httpResp.StatusCode < 200 || httpResp.StatusCode >= 300 {
		var apiErr APIError
		_ = json.Unmarshal(bodyBytes, &apiErr)
		apiErr.StatusCode = httpResp.StatusCode
		if apiErr.Message == "" {
			apiErr.Message = strings.TrimSpace(string(bodyBytes))
		}
		return nil, &apiErr
	}
	var resp MarketInstallResp
	if err := json.Unmarshal(bodyBytes, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) RemoveMarketPackage(ctx context.Context, pkgID string) error {
	path := fmt.Sprintf("/v1/market/packages/%s", url.PathEscape(pkgID))
	return c.doJSON(ctx, http.MethodDelete, path, nil, nil)
}

// isTerminalHTTPStatus reports whether an API error should stop SSE reconnection.
func isTerminalHTTPStatus(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	switch apiErr.StatusCode {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return true
	}
	return false
}
