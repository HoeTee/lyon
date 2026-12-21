package hands

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMcpManagerTrustPersistsAcrossRestarts(t *testing.T) {
	rootDir := t.TempDir()
	stateDir := t.TempDir()

	mcpCfg := `{"mcpServers":{"demo":{"command":"echo","args":["hi"]}}}`
	if err := os.WriteFile(filepath.Join(rootDir, ".mcp.json"), []byte(mcpCfg), 0o644); err != nil {
		t.Fatalf("write .mcp.json: %v", err)
	}

	mgr1 := NewMcpManager(rootDir, stateDir)
	defer mgr1.Close()

	evt1, err := mgr1.ScanRoot()
	if err != nil || evt1 == nil {
		t.Fatalf("ScanRoot 1 failed: evt=%+v err=%v", evt1, err)
	}
	if !evt1.NeedsTrust {
		t.Fatal("expected initial .mcp.json to require trust")
	}

	mgr1.Trust(evt1.ConfigSHA256)
	if !mgr1.IsTrusted(evt1.ConfigSHA256) {
		t.Fatal("expected SHA to be trusted on mgr1")
	}
	if _, err := os.Stat(filepath.Join(stateDir, "trusted_mcp.json")); err != nil {
		t.Fatalf("expected trusted_mcp.json to be persisted in stateDir: %v", err)
	}

	// Simulate ws-daemon restart with a fresh McpManager sharing stateDir.
	mgr2 := NewMcpManager(rootDir, stateDir)
	defer mgr2.Close()

	if !mgr2.IsTrusted(evt1.ConfigSHA256) {
		t.Fatal("expected trust to survive daemon restart via stateDir/trusted_mcp.json")
	}
	evt2, err := mgr2.ScanRoot()
	if err != nil || evt2 == nil {
		t.Fatalf("ScanRoot 2 failed: evt=%+v err=%v", evt2, err)
	}
	if evt2.NeedsTrust {
		t.Fatal("expected persisted trusted SHA to emit NeedsTrust=false after restart")
	}
}
