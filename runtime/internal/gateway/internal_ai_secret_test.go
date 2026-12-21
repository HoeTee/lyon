package gateway

import "testing"

func TestResolveMCPSecretEnvAllowlist(t *testing.T) {
	t.Setenv("INTERNAL_AI_TOKEN", "top-secret-internal")
	t.Setenv("LLM_API_KEY", "sk-top-secret-llm")
	t.Setenv("LYON_MCP_SECRET_DEMO", "allowed-mcp-secret-42")

	if got := resolveMCPSecret(nil, "env:INTERNAL_AI_TOKEN"); got != "" {
		t.Fatalf("expected non-allowlisted env:INTERNAL_AI_TOKEN to return empty, got %q", got)
	}
	if got := resolveMCPSecret(nil, "env:LLM_API_KEY"); got != "" {
		t.Fatalf("expected non-allowlisted env:LLM_API_KEY to return empty, got %q", got)
	}
	if got := resolveMCPSecret(nil, "env:LYON_MCP_SECRET_DEMO"); got != "allowed-mcp-secret-42" {
		t.Fatalf("expected allowlisted LYON_MCP_SECRET_DEMO to resolve, got %q", got)
	}
}
