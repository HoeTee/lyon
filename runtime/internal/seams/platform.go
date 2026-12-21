package seams

import (
	"context"
	"time"
)

// --- Phase 0: Multi-User Auth Entities ---

type User struct {
	UserID       string    `json:"user_id" db:"user_id"`
	Username     string    `json:"username" db:"username"`
	Email        string    `json:"email,omitempty" db:"email"`
	DisplayName  string    `json:"display_name,omitempty" db:"display_name"`
	PasswordHash string    `json:"-" db:"password_hash"`
	Role         string    `json:"role" db:"role"`     // user | admin
	Status       string    `json:"status" db:"status"` // ACTIVE | DISABLED
	CreatedAt    time.Time `json:"created_at" db:"created_at"`
	UpdatedAt    time.Time `json:"updated_at" db:"updated_at"`
}

type AuthIdentity struct {
	IdentityID      string    `json:"identity_id" db:"identity_id"`
	UserID          string    `json:"user_id" db:"user_id"`
	Provider        string    `json:"provider" db:"provider"` // github | google | oidc
	ProviderSubject string    `json:"provider_subject" db:"provider_subject"`
	Username        string    `json:"username,omitempty" db:"username"`
	Email           string    `json:"email,omitempty" db:"email"`
	AccessTokenEnc  string    `json:"-" db:"access_token_enc"`
	CreatedAt       time.Time `json:"created_at" db:"created_at"`
	UpdatedAt       time.Time `json:"updated_at" db:"updated_at"`
}

type UserToken struct {
	TokenID    string     `json:"token_id" db:"token_id"`
	UserID     string     `json:"user_id" db:"user_id"`
	DeviceName string     `json:"device_name" db:"device_name"`
	TokenHash  string     `json:"-" db:"token_hash"`
	LastUsedAt time.Time  `json:"last_used_at" db:"last_used_at"`
	ExpiresAt  time.Time  `json:"expires_at" db:"expires_at"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty" db:"revoked_at"`
	CreatedAt  time.Time  `json:"created_at" db:"created_at"`
}

// --- Phase 1: Dynamic OpenAI-Compatible Provider & Model Entities ---

type LLMProvider struct {
	ProviderID string    `json:"provider_id" db:"provider_id"`
	UserID     string    `json:"user_id" db:"user_id"`
	Scope      string    `json:"scope" db:"scope"` // USER | GLOBAL
	Slug       string    `json:"slug" db:"slug"`
	Name       string    `json:"name" db:"name"`
	Preset     string    `json:"preset" db:"preset"`
	BaseURL    string    `json:"base_url" db:"base_url"`
	APIType    string    `json:"api_type" db:"api_type"` // chat | responses
	APIKeyEnc  string    `json:"-" db:"api_key_enc"`
	KeyHint    string    `json:"key_hint" db:"key_hint"`
	Enabled    bool      `json:"enabled" db:"enabled"`
	CreatedAt  time.Time `json:"created_at" db:"created_at"`
	UpdatedAt  time.Time `json:"updated_at" db:"updated_at"`
}

type LLMModel struct {
	ModelUID       string     `json:"model_uid" db:"model_uid"`
	ModelID        string     `json:"model_id" db:"model_id"`
	ProviderID     string     `json:"provider_id" db:"provider_id"`
	UserID         string     `json:"user_id" db:"user_id"`
	Scope          string     `json:"scope" db:"scope"` // USER | GLOBAL
	UpstreamModel  string     `json:"upstream_model" db:"upstream_model"`
	DisplayName    string     `json:"display_name,omitempty" db:"display_name"`
	ContextWindow  int        `json:"context_window" db:"context_window"`
	IsDefault      bool       `json:"is_default" db:"is_default"`
	Enabled        bool       `json:"enabled" db:"enabled"`
	LastVerifiedAt *time.Time `json:"last_verified_at,omitempty" db:"last_verified_at"`
	CreatedAt      time.Time  `json:"created_at" db:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at" db:"updated_at"`
}

// --- Phase 2: Multi-Repo Git Connection & Workspace Binding Entities ---

type GitConnection struct {
	ConnID    string    `json:"conn_id" db:"conn_id"`
	UserID    string    `json:"user_id" db:"user_id"`
	Provider  string    `json:"provider" db:"provider"` // github | gitlab | gitee | generic
	Host      string    `json:"host" db:"host"`
	Username  string    `json:"username,omitempty" db:"username"`
	Email     string    `json:"email,omitempty" db:"email"`
	TokenEnc  string    `json:"-" db:"token_enc"`
	TokenHint string    `json:"token_hint" db:"token_hint"`
	Scopes    string    `json:"scopes,omitempty" db:"scopes"`
	CreatedAt time.Time `json:"created_at" db:"created_at"`
	UpdatedAt time.Time `json:"updated_at" db:"updated_at"`
}

type WorkspaceRepo struct {
	RepoID        string     `json:"repo_id" db:"repo_id"`
	WorkspaceID   string     `json:"workspace_id" db:"workspace_id"`
	UserID        string     `json:"user_id" db:"user_id"`
	ConnID        string     `json:"conn_id,omitempty" db:"conn_id"`
	MountDir      string     `json:"mount_dir" db:"mount_dir"`
	RepoURL       string     `json:"repo_url" db:"repo_url"`
	Owner         string     `json:"owner,omitempty" db:"owner"`
	Name          string     `json:"name,omitempty" db:"name"`
	DefaultBranch string     `json:"default_branch" db:"default_branch"`
	ActiveBranch  string     `json:"active_branch" db:"active_branch"`
	IsActive      bool       `json:"is_active" db:"is_active"`
	LastSyncedAt  *time.Time `json:"last_synced_at,omitempty" db:"last_synced_at"`
	CreatedAt     time.Time  `json:"created_at" db:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at" db:"updated_at"`
}

// PlatformStore defines optional persistence operations for Auth, Dynamic LLM Providers/Models,
// and Multi-Repo Git Connections/Bindings (implemented by memory.Store and pg.Store).
type PlatformStore interface {
	// Users, Identities & Revocable Device Tokens
	CreateUser(ctx context.Context, u User) (*User, error)
	GetUserByID(ctx context.Context, userID string) (*User, error)
	GetUserByUsername(ctx context.Context, username string) (*User, error)
	ListUsers(ctx context.Context) ([]User, error)
	UpdateUserStatus(ctx context.Context, userID, status, role string) error
	UpsertAuthIdentity(ctx context.Context, id AuthIdentity) (*AuthIdentity, error)
	GetAuthIdentity(ctx context.Context, provider, subject string) (*AuthIdentity, error)
	ListAuthIdentitiesByUser(ctx context.Context, userID string) ([]AuthIdentity, error)
	CreateUserToken(ctx context.Context, tok UserToken) (*UserToken, error)
	LookupUserToken(ctx context.Context, tokenHash string) (*UserToken, *User, error)
	TouchUserToken(ctx context.Context, tokenID string, now, newExpires time.Time) error
	RevokeUserToken(ctx context.Context, tokenHash string) error

	// Dynamic LLM Providers & Models
	UpsertLLMProvider(ctx context.Context, p LLMProvider) (*LLMProvider, error)
	ListLLMProviders(ctx context.Context, userID string, includeAll bool) ([]LLMProvider, error)
	DeleteLLMProvider(ctx context.Context, userID, providerID string, isAdmin bool) error
	UpsertLLMModel(ctx context.Context, m LLMModel) (*LLMModel, error)
	ListLLMModels(ctx context.Context, userID string, includeAll bool) ([]LLMModel, error)
	SetDefaultLLMModel(ctx context.Context, userID, modelID string, isAdmin bool) error
	DeleteLLMModel(ctx context.Context, userID, modelID string, isAdmin bool) error

	// Git Connections & Workspace Multi-Repo Bindings
	UpsertGitConnection(ctx context.Context, c GitConnection) (*GitConnection, error)
	GetGitConnection(ctx context.Context, userID, connID string) (*GitConnection, error)
	ListGitConnections(ctx context.Context, userID string) ([]GitConnection, error)
	DeleteGitConnection(ctx context.Context, userID, connID string) error
	UpsertWorkspaceRepo(ctx context.Context, r WorkspaceRepo) (*WorkspaceRepo, error)
	ListWorkspaceRepos(ctx context.Context, userID, workspaceID string) ([]WorkspaceRepo, error)
	SetActiveWorkspaceRepo(ctx context.Context, userID, workspaceID, repoID string) error
	DeleteWorkspaceRepo(ctx context.Context, userID, workspaceID, repoID string) error
}
