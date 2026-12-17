package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/king-ly01/lyonex/internal/config"
	"github.com/king-ly01/lyonex/internal/permissions"
	"github.com/king-ly01/lyonex/internal/tools"
)

type ServerStatus struct {
	Name      string
	Command   string
	URL       string
	Transport string
	Disabled  bool
	Connected bool
	ToolCount int
	Error     string
}

type Manager struct {
	clients  map[string]*Client
	toolsBy  map[string][]MCPToolInfo
	statuses map[string]ServerStatus
}

func StartAll(ctx context.Context, servers map[string]config.MCPServerConfig) (*Manager, []error) {
	m := &Manager{
		clients:  make(map[string]*Client),
		toolsBy:  make(map[string][]MCPToolInfo),
		statuses: make(map[string]ServerStatus),
	}

	names := make([]string, 0, len(servers))
	for name := range servers {
		names = append(names, name)
	}
	sort.Strings(names)

	var errs []error
	for _, name := range names {
		cfg := servers[name]
		status := ServerStatus{
			Name:      name,
			Command:   cfg.Command,
			URL:       cfg.URL,
			Transport: transportKind(cfg),
			Disabled:  cfg.Disabled,
		}
		if cfg.Disabled {
			m.statuses[name] = status
			continue
		}

		client, err := StartClient(ctx, name, cfg)
		if err != nil {
			status.Error = err.Error()
			m.statuses[name] = status
			errs = append(errs, err)
			continue
		}

		toolList, err := client.ListTools(ctx)
		if err != nil {
			_ = client.Close()
			status.Error = err.Error()
			m.statuses[name] = status
			errs = append(errs, fmt.Errorf("mcp server %q: list tools: %w", name, err))
			continue
		}

		m.clients[name] = client
		m.toolsBy[name] = toolList
		status.Connected = true
		status.ToolCount = len(toolList)
		m.statuses[name] = status
	}

	return m, errs
}

func sanitizeToolName(name string) string {
	var b strings.Builder
	b.Grow(len(name))
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

func (m *Manager) RegisterTools(reg *tools.Registry) int {
	if m == nil || reg == nil {
		return 0
	}
	names := make([]string, 0, len(m.clients))
	for name := range m.clients {
		names = append(names, name)
	}
	sort.Strings(names)

	count := 0
	for _, server := range names {
		client := m.clients[server]
		for _, info := range m.toolsBy[server] {
			schema := info.InputSchema
			if len(schema) == 0 {
				schema = json.RawMessage(defaultInputSchema)
			}
			reg.Register(&mcpTool{
				name:        sanitizeToolName("mcp__" + server + "__" + info.Name),
				origName:    info.Name,
				description: info.Description,
				schema:      schema,
				client:      client,
			})
			count++
		}
	}
	return count
}

func (m *Manager) ServerStatuses() []ServerStatus {
	out := make([]ServerStatus, 0, len(m.statuses))
	names := make([]string, 0, len(m.statuses))
	for name := range m.statuses {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		out = append(out, m.statuses[name])
	}
	return out
}

func (m *Manager) Close() error {
	if m == nil {
		return nil
	}
	names := make([]string, 0, len(m.clients))
	for name := range m.clients {
		names = append(names, name)
	}
	sort.Strings(names)

	var errs []error
	for _, name := range names {
		if err := m.clients[name].Close(); err != nil {
			errs = append(errs, fmt.Errorf("mcp server %q: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

type mcpTool struct {
	name        string
	origName    string
	description string
	schema      json.RawMessage
	client      *Client
}

var (
	_ tools.Tool     = (*mcpTool)(nil)
	_ tools.RichTool = (*mcpTool)(nil)
)

func (t *mcpTool) Name() string                       { return t.name }
func (t *mcpTool) Description() string                { return t.description }
func (t *mcpTool) Capability() permissions.Capability { return permissions.CapMCP }
func (t *mcpTool) Parameters() json.RawMessage        { return t.schema }

func (t *mcpTool) ExecuteRich(ctx context.Context, args json.RawMessage, env *tools.Env) (tools.RichOutput, error) {
	out, isErr, err := t.client.CallTool(ctx, t.origName, args)
	if err != nil {
		return out, err
	}
	if isErr {
		msg := out.Text
		if strings.TrimSpace(msg) == "" {
			msg = "MCP tool returned an error"
		}
		return out, fmt.Errorf("%s", msg)
	}
	return out, nil
}

func (t *mcpTool) Execute(ctx context.Context, args json.RawMessage, env *tools.Env) (string, error) {
	out, err := t.ExecuteRich(ctx, args, env)
	return out.Text, err
}
