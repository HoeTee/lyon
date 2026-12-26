package hands

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestMcpCatalogOmitsEndpointsAndDiscoveryDetails(t *testing.T) {
	root := t.TempDir()
	sha := writeRootMcpConfig(t, root, map[string]McpServerConfig{
		"web":    {URL: "http://127.0.0.1:0/private-path?private-query"},
		"broken": {Command: filepath.Join(root, "private-directory", "missing")},
	})
	m := NewMcpManager(root)
	defer m.Close()
	m.Trust(sha)
	if _, err := m.DiscoverTools(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{string(m.CurrentCatalog().ServersJSON), string(m.ToolsJSON())} {
		if strings.Contains(raw, "private-") || strings.Contains(raw, `"url"`) || !strings.Contains(raw, "discovery_failed") {
			t.Fatal("expected only generic discovery failures without endpoint or path details")
		}
	}
}
