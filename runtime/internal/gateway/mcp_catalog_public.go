package gateway

import (
	"encoding/json"
	"regexp"

	"github.com/king-ly01/lyon-core/internal/seams"
)

type mcpTrustPayload struct {
	WorkspaceID  string          `json:"workspace_id"`
	ConfigSHA256 string          `json:"config_sha256"`
	Servers      json.RawMessage `json:"servers"`
}

type catalogSummary struct {
	Name      string `json:"name,omitempty"`
	Transport string `json:"transport,omitempty"`
}

var catalogIdentifier = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,128}$`)

func publicTransport(value string) string {
	switch value {
	case "stdio", "http", "sse", "streamable_http", "STDIO", "HTTP_SSE", "STREAMABLE_HTTP":
		return value
	}
	return ""
}

// The daemon's map and legacy array can contain private execution metadata.
// Project both shapes before caching and when reading pre-existing inbox rows.
func publicCatalogServers(raw []byte) json.RawMessage {
	var servers map[string]catalogSummary
	if json.Unmarshal(raw, &servers) == nil && servers != nil {
		for name, srv := range servers {
			if !catalogIdentifier.MatchString(name) {
				delete(servers, name)
				continue
			}
			servers[name] = catalogSummary{Transport: publicTransport(srv.Transport)}
		}
		out, _ := json.Marshal(servers)
		return out
	}
	var list []catalogSummary
	visible := []catalogSummary{}
	if json.Unmarshal(raw, &list) == nil {
		for _, srv := range list {
			if catalogIdentifier.MatchString(srv.Name) {
				srv.Transport = publicTransport(srv.Transport)
				visible = append(visible, srv)
			}
		}
	}
	out, _ := json.Marshal(visible)
	return out
}

func publicInboxItem(item seams.UserInboxItem) seams.UserInboxItem {
	if item.Kind == "MCP_TRUST" {
		var payload mcpTrustPayload
		if json.Unmarshal(item.PayloadJSON, &payload) != nil {
			payload = mcpTrustPayload{}
		}
		payload.Servers = publicCatalogServers(payload.Servers)
		item.PayloadJSON, _ = json.Marshal(payload)
	}
	return item
}
