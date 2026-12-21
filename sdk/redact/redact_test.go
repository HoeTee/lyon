package redact

import (
	"bytes"
	"strings"
	"testing"
)

func TestTextRedactsKnownSecrets(t *testing.T) {
	cases := []struct {
		name     string
		input    string
		mustHide string
		mustKeep string
	}{
		{
			name:     "openai_key",
			input:    "OPENAI_API_KEY=sk-proj-AbCdEf1234567890GhIjKlMnOpQrStUv",
			mustHide: "sk-proj-AbCdEf",
			mustKeep: "OPENAI_API_KEY=",
		},
		{
			name:     "xai_key",
			input:    "key xai-AbCdEf1234567890GhIjKlMnOp",
			mustHide: "xai-AbCdEf",
			mustKeep: Placeholder,
		},
		{
			name:     "anthropic_key",
			input:    "key sk-ant-AbCdEf1234567890GhIjKlMnOp",
			mustHide: "sk-ant-AbCdEf",
			mustKeep: Placeholder,
		},
		{
			name:     "github_pat",
			input:    "tok ghp_AbCdEf1234567890GhIjKlMnOpQr",
			mustHide: "ghp_AbCdEf",
			mustKeep: Placeholder,
		},
		{
			name:     "aws_access_key",
			input:    "aws AKIAIOSFODNN7EXAMPLE",
			mustHide: "AKIAIOSFODNN7EXAMPLE",
			mustKeep: Placeholder,
		},
		{
			name:     "bearer_header",
			input:    "Authorization: Bearer my-super-secret-token-value-99",
			mustHide: "my-super-secret-token-value-99",
			mustKeep: "Authorization: Bearer ",
		},
		{
			name:     "basic_header",
			input:    "Authorization: Basic dXNlcjpwYXNzd29yZA==",
			mustHide: "dXNlcjpwYXNzd29yZA==",
			mustKeep: "Authorization: Basic ",
		},
		{
			name:     "postgres_dsn",
			input:    "postgres://lyon:S3cr3tPass!@pg.internal:5432/lyon",
			mustHide: "S3cr3tPass!",
			mustKeep: "postgres://lyon:[REDACTED]@pg.internal:5432/lyon",
		},
		{
			name:     "jwt",
			input:    "token=eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJ1XzAxIn0.SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c",
			mustHide: "eyJhbGciOiJIUzI1NiJ9",
			mustKeep: Placeholder,
		},
		{
			name:     "pem_key",
			input:    "-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEA\n-----END RSA PRIVATE KEY-----",
			mustHide: "MIIEowIBAAKCAQEA",
			mustKeep: Placeholder,
		},
		{
			name:     "lyon_user_token",
			input:    "user_api_key=lyon_u_AbCdEf1234567890_xyz",
			mustHide: "lyon_u_AbCdEf",
			mustKeep: Placeholder,
		},
		{
			name:     "pair_token",
			input:    "PAIR_TOKEN=pair_0123456789abcdef0123456789abcdef",
			mustHide: "pair_0123456789",
			mustKeep: Placeholder,
		},
		{
			name:     "high_entropy_token",
			input:    "raw=9aB3cD4eF5gH6iJ7kL8mN9oP0qR1sT2uV3wX4yZ5",
			mustHide: "9aB3cD4eF5",
			mustKeep: Placeholder,
		},
		{
			name:     "preserves_git_sha",
			input:    "commit 2589614ec291894cd2ffec6585d6558b1cf0b145 passed",
			mustHide: "",
			mustKeep: "2589614ec291894cd2ffec6585d6558b1cf0b145",
		},
		{
			name:     "preserves_file_path",
			input:    "open /workspace/src/internal/gateway/handlers_account.go",
			mustHide: "",
			mustKeep: "/workspace/src/internal/gateway/handlers_account.go",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Text(tc.input)
			if tc.mustHide != "" && strings.Contains(got, tc.mustHide) {
				t.Fatalf("secret leaked: got %q", got)
			}
			if tc.mustKeep != "" && !strings.Contains(got, tc.mustKeep) {
				t.Fatalf("expected %q in %q", tc.mustKeep, got)
			}
		})
	}
}

func TestBytesRedactsAndCopies(t *testing.T) {
	if got := Bytes(nil); got != nil {
		t.Fatalf("expected nil for empty input, got %q", got)
	}
	in := []byte("Authorization: Bearer lyon_u_AbCdEf1234567890_secret")
	got := Bytes(in)
	if bytes.Contains(got, []byte("lyon_u_AbCdEf")) {
		t.Fatalf("Bytes leaked secret: %q", string(got))
	}
	if !bytes.Contains(got, []byte(Placeholder)) {
		t.Fatalf("expected placeholder in %q", string(got))
	}
}
