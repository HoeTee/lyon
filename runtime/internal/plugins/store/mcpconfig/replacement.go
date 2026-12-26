// Package mcpconfig keeps the two stores' MCP replacement rules identical.
package mcpconfig

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"time"

	"github.com/king-ly01/lyon-core/internal/seams"
)

type probeRevision struct{}

// CacheProbe binds even an empty tools/list result to the configuration probed.
func CacheProbe(ctx context.Context, repo seams.Repository, server seams.MCPServer, tools []seams.MCPToolCacheEntry) error {
	ctx = context.WithValue(ctx, probeRevision{}, server.UpdatedAt)
	return repo.ReplaceMCPToolCache(ctx, server.UserID, server.ServerID, tools)
}

func StaleProbe(ctx context.Context, updatedAt time.Time) bool {
	revision, ok := ctx.Value(probeRevision{}).(time.Time)
	return ok && !revision.Equal(updatedAt)
}

// Merge runs under the server write lock. The result indicates stale tools.
func Merge(old seams.MCPServer, next *seams.MCPServer) (bool, error) {
	if old.PackageID != next.PackageID || old.TenantScope != next.TenantScope ||
		(next.ServerID != "" && next.ServerID != old.ServerID) ||
		(!next.UpdatedAt.IsZero() && !next.UpdatedAt.Equal(old.UpdatedAt)) {
		return false, seams.ErrConflict
	}
	next.ServerID = old.ServerID
	moved := DestinationChanged(old, *next)
	if moved {
		// A read-modify-write caller may have copied the entire original row.
		if sameJSON(old.HeadersJSON, next.HeadersJSON) {
			next.HeadersJSON = nil
		}
		if old.SecretRef == next.SecretRef {
			next.SecretRef = ""
		}
		if old.AuthEnc == next.AuthEnc {
			next.AuthEnc, next.AuthHint = "", ""
		}
		if old.OAuthEnc == next.OAuthEnc {
			next.OAuthEnc = ""
		}
	} else if next.SecretRef == "" && next.AuthEnc == "" && next.OAuthEnc == "" {
		next.SecretRef, next.AuthEnc, next.AuthHint, next.OAuthEnc = old.SecretRef, old.AuthEnc, old.AuthHint, old.OAuthEnc
	}
	if next.SecretRef != "" && next.SecretRef != old.SecretRef {
		next.AuthEnc, next.AuthHint, next.OAuthEnc = "", "", ""
	} else if next.AuthEnc != "" && next.AuthEnc != old.AuthEnc {
		next.SecretRef, next.OAuthEnc = "", ""
	}
	return moved, nil
}

func DestinationChanged(old, next seams.MCPServer) bool {
	return old.EndpointURL != next.EndpointURL || old.Transport != next.Transport || !sameJSON(old.CommandJSON, next.CommandJSON)
}

func sameJSON(a, b json.RawMessage) bool {
	if bytes.Equal(a, b) {
		return true
	}
	if len(a) == 0 {
		a = json.RawMessage(`{}`)
	}
	if len(b) == 0 {
		b = json.RawMessage(`{}`)
	}
	var left, right any
	return json.Unmarshal(a, &left) == nil && json.Unmarshal(b, &right) == nil && reflect.DeepEqual(left, right)
}
