package gateway

import (
	"testing"

	"github.com/king-ly01/lyon-core/internal/crypto/secretbox"
)

func TestResolveMCPSecretEnvAllowlistAndNoPlaintext(t *testing.T) {
	t.Setenv("INTERNAL_AI_TOKEN", "top-secret-internal")
	t.Setenv("LLM_API_KEY", "sk-top-secret-llm")
	t.Setenv("LYON_MCP_SECRET_DEMO", "allowed-mcp-secret-42")

	if got, err := resolveMCPSecret(nil, "env:INTERNAL_AI_TOKEN"); err == nil || got != "" {
		t.Fatalf("expected non-allowlisted env:INTERNAL_AI_TOKEN to fail, got (%q, %v)", got, err)
	}
	if got, err := resolveMCPSecret(nil, "env:LLM_API_KEY"); err == nil || got != "" {
		t.Fatalf("expected non-allowlisted env:LLM_API_KEY to fail, got (%q, %v)", got, err)
	}
	if got, err := resolveMCPSecret(nil, "env:LYON_MCP_SECRET_DEMO"); err != nil || got != "allowed-mcp-secret-42" {
		t.Fatalf("expected allowlisted LYON_MCP_SECRET_DEMO to resolve, got (%q, %v)", got, err)
	}
	if got, err := resolveMCPSecret(nil, "sk-raw-plaintext-token"); err == nil || got != "" {
		t.Fatalf("expected plaintext secret_ref to be rejected, got (%q, %v)", got, err)
	}
	if got, err := resolveMCPSecret(nil, ""); err != nil || got != "" {
		t.Fatalf("expected empty secret_ref to succeed empty, got (%q, %v)", got, err)
	}

	box, err := secretbox.New("test-mcp-secret-box-key")
	if err != nil {
		t.Fatalf("secretbox.New: %v", err)
	}
	enc, err := box.Encrypt("super-secret-bearer")
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	if got, err := resolveMCPSecret(box, enc); err != nil || got != "super-secret-bearer" {
		t.Fatalf("expected v1: ciphertext to decrypt, got (%q, %v)", got, err)
	}
	if got, err := resolveMCPSecret(nil, enc); err == nil || got != "" {
		t.Fatalf("expected v1: ciphertext without SecretBox to fail, got (%q, %v)", got, err)
	}
}
