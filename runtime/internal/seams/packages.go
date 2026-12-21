package seams

import (
	"context"
	"time"
)

// UserPackage represents a user- or global-scoped installed capability package
// (skill bundle or managed tool pack) that automatically follows the user across workspaces.
type UserPackage struct {
	UserID      string    `json:"user_id" db:"user_id"`
	PackageID   string    `json:"package_id" db:"package_id"`
	Kind        string    `json:"kind" db:"kind"`               // SKILL_PACK | TOOL_PACK
	Scope       string    `json:"scope" db:"scope"`             // USER | GLOBAL
	DisplayName string    `json:"display_name" db:"display_name"`
	SourceRef   string    `json:"source_ref" db:"source_ref"`
	Version     string    `json:"version" db:"version"`
	ArchiveKey  string    `json:"archive_key,omitempty" db:"archive_key"`
	ChecksumSHA string    `json:"checksum_sha,omitempty" db:"checksum_sha"`
	MCPSpecJSON string    `json:"mcp_spec_json,omitempty" db:"mcp_spec_json"`
	SkillCount  int       `json:"skill_count" db:"skill_count"`
	CreatedAt   time.Time `json:"created_at" db:"created_at"`
	UpdatedAt   time.Time `json:"updated_at" db:"updated_at"`
}

// WorkspacePackageSync tracks synchronization state of a capability package inside a workspace.
type WorkspacePackageSync struct {
	WorkspaceID string    `json:"workspace_id" db:"workspace_id"`
	UserID      string    `json:"user_id" db:"user_id"`
	PackageID   string    `json:"package_id" db:"package_id"`
	ChecksumSHA string    `json:"checksum_sha,omitempty" db:"checksum_sha"`
	Status      string    `json:"status" db:"status"` // PENDING | SYNCING | SYNCED | FAILED
	LastError   string    `json:"last_error,omitempty" db:"last_error"`
	UpdatedAt   time.Time `json:"updated_at" db:"updated_at"`
}

// PackageStore defines persistence operations for user capability packages and workspace sync states.
// Implemented by both pg.Store (with PG17 FORCE RLS via withUserPGX) and memory.Store.
type PackageStore interface {
	ListUserPackages(ctx context.Context, userID string) ([]UserPackage, error)
	GetUserPackage(ctx context.Context, userID, packageID string) (*UserPackage, error)
	UpsertUserPackage(ctx context.Context, pkg UserPackage) (*UserPackage, error)
	DeleteUserPackage(ctx context.Context, userID, packageID string, isAdmin bool) error

	UpsertWorkspacePackageSync(ctx context.Context, sync WorkspacePackageSync) (*WorkspacePackageSync, error)
	ListWorkspacePackageSyncs(ctx context.Context, userID, workspaceID string) ([]WorkspacePackageSync, error)
	DeleteWorkspacePackageSyncByPackage(ctx context.Context, userID, packageID string) error

	DeleteSkillsByPackage(ctx context.Context, userID, packageID string, isAdmin bool) (int64, error)
	DeleteMCPServersByPackage(ctx context.Context, userID, packageID string, isAdmin bool) (int64, error)
	ListWorkspacesByUser(ctx context.Context, userID string) ([]Workspace, error)
}
