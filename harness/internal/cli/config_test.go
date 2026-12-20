package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestConfigZeroLLMKeysAndRoundtrip(t *testing.T) {
	// Verify via reflection that Config contains ONLY allowed thin-client fields
	// and ZERO LLM or WebSearch API key fields.
	allowed := map[string]bool{
		"runtime_url":   true,
		"user_api_key":  true,
		"admin_api_key": true,
		"lang":          true,
		"show_thinking": true,
		"ws_daemon_bin": true,
	}
	forbiddenSubstrings := []string{"llm", "openai", "anthropic", "deepseek", "gemini", "search", "tavily", "brave", "provider", "model"}

	rt := reflect.TypeOf(Config{})
	if rt.NumField() != len(allowed) {
		t.Fatalf("Config has %d fields, want %d allowed thin-CLI fields", rt.NumField(), len(allowed))
	}
	for i := 0; i < rt.NumField(); i++ {
		f := rt.Field(i)
		tag := strings.Split(f.Tag.Get("json"), ",")[0]
		if !allowed[tag] {
			t.Fatalf("unexpected Config json field %q (field %s)", tag, f.Name)
		}
		lower := strings.ToLower(f.Name + "_" + tag)
		for _, bad := range forbiddenSubstrings {
			if strings.Contains(lower, bad) {
				t.Fatalf("Config field %s (%q) must not contain forbidden LLM/search token %q", f.Name, tag, bad)
			}
		}
	}

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "lyonex", "config.json")
	orig := Config{
		RuntimeURL:   "https://runtime.example.test/",
		UserAPIKey:   "usr_key_123",
		AdminAPIKey:  "adm_key_456",
		Lang:         "en",
		ShowThinking: true,
		WSDaemonBin:  "/usr/local/bin/ws-daemon",
	}
	if err := SaveConfig(cfgPath, orig); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	// Verify file permissions are 0600 and JSON has only allowed keys.
	info, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatalf("stat config: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("config perm = %o, want 0600", perm)
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal saved config: %v", err)
	}
	for k := range m {
		if !allowed[k] {
			t.Fatalf("saved config JSON contains forbidden key %q", k)
		}
	}

	// Clear env vars that might interfere, then load from disk.
	for _, k := range []string{"LYON_RUNTIME_URL", "LYON_API_KEY", "LYON_ADMIN_API_KEY", "LYON_LANG", "LYON_SHOW_THINKING", "LYON_WS_DAEMON"} {
		t.Setenv(k, "")
	}
	loaded, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if loaded.RuntimeURL != "https://runtime.example.test" || loaded.UserAPIKey != "usr_key_123" ||
		loaded.AdminAPIKey != "adm_key_456" || loaded.Lang != "en" || !loaded.ShowThinking ||
		loaded.WSDaemonBin != "/usr/local/bin/ws-daemon" {
		t.Fatalf("loaded config mismatch: %+v", loaded)
	}

	// Env overrides disk values.
	t.Setenv("LYON_RUNTIME_URL", "http://127.0.0.1:19999/")
	t.Setenv("LYON_API_KEY", "env_user_key")
	t.Setenv("LYON_ADMIN_API_KEY", "env_admin_key")
	t.Setenv("LYON_SHOW_THINKING", "false")
	overlaid, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig env overlay: %v", err)
	}
	if overlaid.RuntimeURL != "http://127.0.0.1:19999" || overlaid.UserAPIKey != "env_user_key" ||
		overlaid.AdminAPIKey != "env_admin_key" || overlaid.ShowThinking {
		t.Fatalf("env overlay mismatch: %+v", overlaid)
	}
}
