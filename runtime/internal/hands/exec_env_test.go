package hands

import (
	"strings"
	"testing"
)

func TestFilterExecEnvPreservesRuntimeVarsAndStripsSecrets(t *testing.T) {
	hostEnv := []string{
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"HOME=/home/workspace",
		"HTTP_PROXY=http://egress:9092",
		"HTTPS_PROXY=http://user@egress:9092",
		"NO_PROXY=localhost",
		"PLAYWRIGHT_BROWSERS_PATH=/opt/playwright-browsers",
		"NODE_PATH=/opt/playwright/node_modules",
		"CHROMIUM_FLAGS=--no-sandbox --disable-dev-shm-usage",
		"DOCKER_HOST=unix:///var/run/dind/docker.sock",
		"XDG_CACHE_HOME=/home/workspace/.cache",
		"OPENAI_API_KEY=sk-proj-secret-1234567890",
		"PAIR_TOKEN=pair_secret_1234567890",
		"GITHUB_TOKEN=ghp_secret_1234567890",
		"JWT_SECRET=super-secret-jwt",
		"PG_APP_DSN=postgres://app:secret@pg:5432/lyon",
		"PG_ADMIN_PASSWORD=pg-admin-secret",
		"AWS_SECRET_ACCESS_KEY=aws-secret",
	}

	got := filterExecEnv(hostEnv, map[string]string{
		"CUSTOM_OK":   "yes",
		"http_proxy":  "http://user@other",
		"LLM_API_KEY": "should-be-stripped",
	})
	envMap := make(map[string]string, len(got))
	for _, kv := range got {
		k, v, ok := strings.Cut(kv, "=")
		if ok {
			envMap[k] = v
		}
	}

	for key, want := range map[string]string{
		"PLAYWRIGHT_BROWSERS_PATH": "/opt/playwright-browsers",
		"NODE_PATH":                "/opt/playwright/node_modules",
		"CHROMIUM_FLAGS":           "--no-sandbox --disable-dev-shm-usage",
		"DOCKER_HOST":              "unix:///var/run/dind/docker.sock",
		"XDG_CACHE_HOME":           "/home/workspace/.cache",
		"CUSTOM_OK":                "yes",
		"HTTP_PROXY":               "http://egress:9092",
		"NO_PROXY":                 "localhost",
	} {
		if envMap[key] != want {
			t.Errorf("expected %s=%q preserved, got %q", key, want, envMap[key])
		}
	}

	for _, secretKey := range []string{
		"HTTPS_PROXY", "http_proxy",
		"OPENAI_API_KEY",
		"PAIR_TOKEN",
		"GITHUB_TOKEN",
		"JWT_SECRET",
		"PG_APP_DSN",
		"PG_ADMIN_PASSWORD",
		"AWS_SECRET_ACCESS_KEY",
		"LLM_API_KEY",
	} {
		if val, exists := envMap[secretKey]; exists {
			t.Errorf("expected secret env %s to be stripped, got %q", secretKey, val)
		}
	}
}
