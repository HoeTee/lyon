package core

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/king-ly01/lyon-core/internal/middleware"
)

type dynamicToolEntry struct {
	Name        string          `json:"name"`
	Server      string          `json:"server,omitempty"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

type toolCatalogReader interface {
	GetToolCatalog(ctx context.Context, sessionID string) ([]byte, error)
}

func (b *Brain) loadDynamicToolCatalog(ctx context.Context, userID, sessionID string) []dynamicToolEntry {
	entries := brainTools()
	seen := make(map[string]struct{})
	tc := getToolExecCtx(ctx)
	botID := tc.botID()
	workspaceID := ""
	if tc != nil {
		workspaceID = tc.workspaceID
	}

	// M6: Load Effective MCP Servers + real mcp_tool_cache entries (normalized as mcp.<server>.<tool>).
	snapshot := b.snapshot(ctx, userID, botID)
	for _, eff := range snapshot.servers {
		for _, t := range eff.Tools {
			fullName := "mcp." + eff.Server.Name + "." + t.ToolName
			if _, ok := seen[fullName]; ok {
				continue
			}
			seen[fullName] = struct{}{}
			schema := t.InputSchemaJSON
			if len(schema) == 0 {
				schema = json.RawMessage(`{"type":"object"}`)
			}
			entries = append(entries, dynamicToolEntry{
				Name:        fullName,
				Server:      eff.Server.Name,
				Description: t.Description,
				Parameters:  schema,
			})
		}
	}

	legacyStart := len(entries)
	if cr, ok := b.Cache.(toolCatalogReader); ok && cr != nil {
		appendCatalogBlob := func(raw []byte) {
			if len(raw) == 0 {
				return
			}
			var list []dynamicToolEntry
			if json.Unmarshal(raw, &list) == nil {
				for _, e := range list {
					if e.Name != "" && !strings.HasPrefix(e.Name, "brain.") {
						if _, dup := seen[e.Name]; !dup {
							seen[e.Name] = struct{}{}
							entries = append(entries, e)
						}
					}
				}
				return
			}
			var wrapped struct {
				Tools []dynamicToolEntry `json:"tools"`
			}
			if json.Unmarshal(raw, &wrapped) == nil {
				for _, e := range wrapped.Tools {
					if e.Name != "" && !strings.HasPrefix(e.Name, "brain.") {
						if _, dup := seen[e.Name]; !dup {
							seen[e.Name] = struct{}{}
							entries = append(entries, e)
						}
					}
				}
			}
		}

		// Read workspace-scoped catalog first (so LOCAL/CLOUD never clobber each other),
		// then fallback to legacy sessionID key.
		loadedWorkspace := false
		if workspaceID != "" {
			if raw, err := cr.GetToolCatalog(ctx, workspaceID); err == nil && len(raw) > 0 {
				appendCatalogBlob(raw)
				loadedWorkspace = true
			}
		}
		if !loadedWorkspace && sessionID != "" && sessionID != workspaceID {
			if raw, err := cr.GetToolCatalog(ctx, sessionID); err == nil && len(raw) > 0 {
				appendCatalogBlob(raw)
			}
		}
	}

	if bindings, err := b.Repo.ListMCPBindings(ctx, userID, sessionID); err == nil {
		for _, bind := range bindings {
			if _, ok := seen[bind.Name]; !ok && !strings.HasPrefix(bind.Name, "brain.") {
				seen[bind.Name] = struct{}{}
				entries = append(entries, dynamicToolEntry{
					Name:        bind.Name,
					Server:      bind.Name,
					Description: fmt.Sprintf("MCP binding (%s) at %s", bind.Transport, bind.EndpointURL),
					Parameters:  json.RawMessage(`{"type":"object"}`),
				})
			}
		}
	}
	visible := entries[:0]
	for i, e := range entries {
		if snapshot.disabled[e.Name] {
			continue
		}
		if i >= legacyStart {
			server, name := parseMCPToolName(e.Name)
			if e.Name == e.Server {
				server = e.Server
			}
			if !snapshot.allowsLegacy(server) || (e.Server != "" && !snapshot.allowsLegacy(e.Server)) || snapshot.disabled[name] {
				continue
			}
		}
		visible = append(visible, e)
	}
	return visible
}

func (b *Brain) execToolsSearch(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
	var a struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}
	_ = json.Unmarshal(req.ArgsJSON, &a)
	if a.Limit <= 0 {
		a.Limit = 10
	}
	q := strings.ToLower(strings.TrimSpace(a.Query))
	all := b.loadDynamicToolCatalog(ctx, req.UserID, req.SessionID)
	matches := make([]dynamicToolEntry, 0)
	for _, e := range all {
		if q == "" || strings.Contains(strings.ToLower(e.Name), q) ||
			strings.Contains(strings.ToLower(e.Description), q) ||
			strings.Contains(strings.ToLower(e.Server), q) {
			matches = append(matches, dynamicToolEntry{
				Name:        e.Name,
				Server:      e.Server,
				Description: e.Description,
			})
			if len(matches) >= a.Limit {
				break
			}
		}
	}
	data, _ := json.Marshal(matches)
	return &middleware.ToolResp{Output: string(data), Data: data}, nil
}

func (b *Brain) execToolsDescribe(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
	var a struct {
		Names []string `json:"names"`
		Name  string   `json:"name"`
	}
	_ = json.Unmarshal(req.ArgsJSON, &a)
	if len(a.Names) == 0 && a.Name != "" {
		a.Names = []string{a.Name}
	}
	if len(a.Names) == 0 {
		return &middleware.ToolResp{IsError: true, ErrorCode: "INVALID_ARGS", Output: "INVALID_ARGS: names is required for tools_describe"}, nil
	}
	want := make(map[string]struct{}, len(a.Names))
	for _, n := range a.Names {
		want[n] = struct{}{}
	}
	all := b.loadDynamicToolCatalog(ctx, req.UserID, req.SessionID)
	var found []dynamicToolEntry
	for _, e := range all {
		if _, ok := want[e.Name]; ok {
			found = append(found, e)
		}
	}
	data, _ := json.Marshal(found)
	return &middleware.ToolResp{Output: string(data), Data: data}, nil
}
