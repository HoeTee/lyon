// Package wirev1 defines pure-stdlib JSON wire frame payloads shared across
// Lyon components without importing gRPC or protobuf runtime packages.
package wirev1

import (
	"encoding/json"
	"time"
)

// WorkspacePkgOp enumerates workspace capability package control operations
// carried over the workspace tunnel (HostFrame=22).
type WorkspacePkgOp string

const (
	WorkspacePkgOpInstall   WorkspacePkgOp = "INSTALL"
	WorkspacePkgOpUninstall WorkspacePkgOp = "UNINSTALL"
	WorkspacePkgOpStatus    WorkspacePkgOp = "STATUS"
	WorkspacePkgOpList      WorkspacePkgOp = "LIST"
)

// Valid reports whether op is a recognized WorkspacePkgOp value.
func (op WorkspacePkgOp) Valid() bool {
	switch op {
	case WorkspacePkgOpInstall, WorkspacePkgOpUninstall, WorkspacePkgOpStatus, WorkspacePkgOpList:
		return true
	default:
		return false
	}
}

// WorkspacePkgPayload is the pure-JSON request/response frame payload for
// managing isolated user capability packages in a workspace daemon.
type WorkspacePkgPayload struct {
	Op            WorkspacePkgOp      `json:"op"`
	PackageID     string              `json:"package_id,omitempty"`
	Version       string              `json:"version,omitempty"`
	ArchiveURL    string              `json:"archive_url,omitempty"`
	ArchiveFormat string              `json:"archive_format,omitempty"` // zip | tar.gz
	ChecksumSHA   string              `json:"checksum_sha,omitempty"`
	MCPSpecJSON   json.RawMessage     `json:"mcp_spec_json,omitempty"`
	Env           map[string]string   `json:"env,omitempty"`
	ReadOnly      bool                `json:"read_only,omitempty"`
	Packages      []WorkspacePkgState `json:"packages,omitempty"`
	Error         string              `json:"error,omitempty"`
}

// WorkspacePkgState describes the installed state of a single package inside a workspace.
type WorkspacePkgState struct {
	PackageID   string    `json:"package_id"`
	Version     string    `json:"version,omitempty"`
	ChecksumSHA string    `json:"checksum_sha,omitempty"`
	Status      string    `json:"status"` // SYNCED | PENDING | FAILED | REMOVED
	LocalPath   string    `json:"local_path,omitempty"`
	Error       string    `json:"error,omitempty"`
	UpdatedAt   time.Time `json:"updated_at,omitempty"`
}
