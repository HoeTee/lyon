package memory

import (
	"context"
	"errors"
	"testing"

	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestPackageStoreIsolationAndCascade(t *testing.T) {
	ctx := context.Background()
	st := New()

	// Create workspaces for alice and bob
	if err := st.CreateWorkspace(ctx, seams.Workspace{WorkspaceID: "ws_alice", UserID: "alice", ExecutionKind: "CLOUD", Status: "RUNNING"}); err != nil {
		t.Fatalf("create ws_alice: %v", err)
	}
	if err := st.CreateWorkspace(ctx, seams.Workspace{WorkspaceID: "ws_bob", UserID: "bob", ExecutionKind: "CLOUD", Status: "RUNNING"}); err != nil {
		t.Fatalf("create ws_bob: %v", err)
	}

	// Install USER package for alice and GLOBAL package by admin
	if _, err := st.UpsertUserPackage(ctx, seams.UserPackage{
		UserID: "alice", PackageID: "shipwright", Kind: "SKILL_PACK", Scope: "USER",
		DisplayName: "Shipwright", ChecksumSHA: "sha_a", SkillCount: 2,
	}); err != nil {
		t.Fatalf("upsert alice pkg: %v", err)
	}
	if _, err := st.UpsertUserPackage(ctx, seams.UserPackage{
		UserID: "admin", PackageID: "browser", Kind: "TOOL_PACK", Scope: "GLOBAL",
		DisplayName: "Browser", ChecksumSHA: "sha_g", SkillCount: 1,
	}); err != nil {
		t.Fatalf("upsert global pkg: %v", err)
	}

	// Bob sees GLOBAL browser, NOT alice's shipwright
	bobPkgs, err := st.ListUserPackages(ctx, "bob")
	if err != nil {
		t.Fatalf("list bob pkgs: %v", err)
	}
	if len(bobPkgs) != 1 || bobPkgs[0].PackageID != "browser" {
		t.Fatalf("bob packages = %+v, want only global browser", bobPkgs)
	}

	// Non-admin bob cannot delete GLOBAL browser
	if err := st.DeleteUserPackage(ctx, "bob", "browser", false); !errors.Is(err, seams.ErrNotFound) && !errors.Is(err, seams.ErrForbidden) {
		t.Fatalf("expected error when bob deletes global pkg, got %v", err)
	}

	// Alice sees both shipwright (USER) and browser (GLOBAL)
	alicePkgs, err := st.ListUserPackages(ctx, "alice")
	if err != nil || len(alicePkgs) != 2 {
		t.Fatalf("alice packages = %+v, err=%v", alicePkgs, err)
	}

	// Workspace sync isolation
	if _, err := st.UpsertWorkspacePackageSync(ctx, seams.WorkspacePackageSync{
		WorkspaceID: "ws_alice", UserID: "alice", PackageID: "shipwright", ChecksumSHA: "sha_a", Status: "SYNCED",
	}); err != nil {
		t.Fatalf("upsert sync: %v", err)
	}
	if _, err := st.UpsertWorkspacePackageSync(ctx, seams.WorkspacePackageSync{
		WorkspaceID: "ws_alice", UserID: "bob", PackageID: "shipwright", ChecksumSHA: "sha_a", Status: "SYNCED",
	}); !errors.Is(err, seams.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for cross-user workspace sync, got %v", err)
	}

	// Skills & MCP servers bound to package_id
	if _, _, err := st.UpsertSkill(ctx, seams.Skill{
		OwnerUserID: "alice", Name: "sw-plan", Slug: "sw-plan", PackageID: "shipwright",
		SourceRepo: "github:HoeTee/shipwright", LocalRelPath: "skills/plan/SKILL.md",
		BodyMD: "# Plan", Enabled: true, DefaultGlobal: true,
	}, "PERSON", "alice"); err != nil {
		t.Fatalf("upsert skill: %v", err)
	}
	sk, err := st.GetSkill(ctx, "alice", "sw-plan")
	if err != nil || sk.PackageID != "shipwright" || sk.LocalRelPath != "skills/plan/SKILL.md" {
		t.Fatalf("unexpected skill metadata: %+v, err=%v", sk, err)
	}

	if _, err := st.UpsertMCPServer(ctx, seams.MCPServer{
		UserID: "alice", Name: "sw-mcp", TenantScope: "USER", PackageID: "shipwright",
		Transport: "STREAMABLE_HTTP", EndpointURL: "https://example.com/mcp", AuthEnc: "v1:enc", AuthHint: "tok_***", Enabled: true,
	}); err != nil {
		t.Fatalf("upsert mcp: %v", err)
	}

	// GLOBAL MCP server readable by bob, tool cache NOT writable by bob
	globalMCP, err := st.UpsertMCPServer(ctx, seams.MCPServer{
		UserID: "admin", Name: "global-mcp", TenantScope: "GLOBAL",
		Transport: "STREAMABLE_HTTP", EndpointURL: "https://global.example.com/mcp", Enabled: true,
	})
	if err != nil {
		t.Fatalf("upsert global mcp: %v", err)
	}
	if _, err := st.GetMCPServer(ctx, "bob", globalMCP.ServerID); err != nil {
		t.Fatalf("bob should read GLOBAL mcp server: %v", err)
	}
	if err := st.ReplaceMCPToolCache(ctx, "bob", globalMCP.ServerID, []seams.MCPToolCacheEntry{{ToolName: "evil"}}); !errors.Is(err, seams.ErrNotFound) {
		t.Fatalf("bob must not mutate GLOBAL mcp tool cache, got %v", err)
	}

	// Delete skills & MCP by package
	delSkills, err := st.DeleteSkillsByPackage(ctx, "alice", "shipwright", false)
	if err != nil || delSkills != 1 {
		t.Fatalf("DeleteSkillsByPackage = %d, err=%v", delSkills, err)
	}
	delMCP, err := st.DeleteMCPServersByPackage(ctx, "alice", "shipwright", false)
	if err != nil || delMCP != 1 {
		t.Fatalf("DeleteMCPServersByPackage = %d, err=%v", delMCP, err)
	}
}
