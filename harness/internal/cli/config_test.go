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
	for _, k := range []string{
		"LYSEN_RUNTIME_URL", "LYSEN_API_KEY", "LYSEN_ADMIN_API_KEY", "LYSEN_LANG", "LYSEN_SHOW_THINKING", "LYSEN_WS_DAEMON",
		"LYON_RUNTIME_URL", "LYON_API_KEY", "LYON_ADMIN_API_KEY", "LYON_LANG", "LYON_SHOW_THINKING", "LYON_WS_DAEMON",
	} {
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

	// Legacy LYON_* env overrides disk values when LYSEN_* is unset.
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

	// LYSEN_* env takes precedence over LYON_* env.
	t.Setenv("LYSEN_RUNTIME_URL", "https://lysen.example.test/")
	t.Setenv("LYSEN_API_KEY", "lysen_user_key")
	t.Setenv("LYSEN_ADMIN_API_KEY", "lysen_admin_key")
	t.Setenv("LYSEN_LANG", "zh-CN")
	t.Setenv("LYSEN_SHOW_THINKING", "true")
	t.Setenv("LYSEN_WS_DAEMON", "/opt/lysen/ws-daemon")
	lysenOverlaid, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig LYSEN_* overlay: %v", err)
	}
	if lysenOverlaid.RuntimeURL != "https://lysen.example.test" ||
		lysenOverlaid.UserAPIKey != "lysen_user_key" ||
		lysenOverlaid.AdminAPIKey != "lysen_admin_key" ||
		lysenOverlaid.Lang != "zh-CN" ||
		!lysenOverlaid.ShowThinking ||
		lysenOverlaid.WSDaemonBin != "/opt/lysen/ws-daemon" {
		t.Fatalf("LYSEN_* precedence mismatch: %+v", lysenOverlaid)
	}
}

func TestConfigDefaultPathAndLegacyLyonexFallback(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	for _, k := range []string{
		"LYSEN_CONFIG_PATH", "LYON_CONFIG_PATH",
		"LYSEN_RUNTIME_URL", "LYSEN_API_KEY", "LYSEN_ADMIN_API_KEY", "LYSEN_LANG", "LYSEN_SHOW_THINKING", "LYSEN_WS_DAEMON",
		"LYON_RUNTIME_URL", "LYON_API_KEY", "LYON_ADMIN_API_KEY", "LYON_LANG", "LYON_SHOW_THINKING", "LYON_WS_DAEMON",
	} {
		t.Setenv(k, "")
	}

	wantDefault := filepath.Join(xdg, "lysen", "config.json")
	if got := DefaultConfigPath(); got != wantDefault {
		t.Fatalf("DefaultConfigPath() = %q, want %q", got, wantDefault)
	}

	// 1. When ~/.config/lysen/config.json is absent, LoadConfig("") falls back to ~/.config/lyonex/config.json.
	legacyPath := filepath.Join(xdg, "lyonex", "config.json")
	if err := SaveConfig(legacyPath, Config{RuntimeURL: "https://legacy.example.test", UserAPIKey: "legacy_tok"}); err != nil {
		t.Fatalf("SaveConfig legacy: %v", err)
	}
	gotLegacy, err := LoadConfig("")
	if err != nil {
		t.Fatalf("LoadConfig fallback: %v", err)
	}
	if gotLegacy.RuntimeURL != "https://legacy.example.test" || gotLegacy.UserAPIKey != "legacy_tok" {
		t.Fatalf("expected legacy lyonex fallback config, got %+v", gotLegacy)
	}

	// 2. Once ~/.config/lysen/config.json exists, it takes precedence over legacy lyonex.
	if err := SaveConfig(wantDefault, Config{RuntimeURL: "https://lysen.example.test", UserAPIKey: "lysen_tok"}); err != nil {
		t.Fatalf("SaveConfig lysen: %v", err)
	}
	gotNew, err := LoadConfig("")
	if err != nil {
		t.Fatalf("LoadConfig lysen: %v", err)
	}
	if gotNew.RuntimeURL != "https://lysen.example.test" || gotNew.UserAPIKey != "lysen_tok" {
		t.Fatalf("expected lysen config to win over legacy, got %+v", gotNew)
	}

	// 3. LYSEN_CONFIG_PATH takes precedence over LYON_CONFIG_PATH.
	t.Setenv("LYON_CONFIG_PATH", "/tmp/from-lyon.json")
	if got := DefaultConfigPath(); got != "/tmp/from-lyon.json" {
		t.Fatalf("LYON_CONFIG_PATH fallback = %q", got)
	}
	t.Setenv("LYSEN_CONFIG_PATH", "/tmp/from-lysen.json")
	if got := DefaultConfigPath(); got != "/tmp/from-lysen.json" {
		t.Fatalf("LYSEN_CONFIG_PATH precedence = %q", got)
	}
}
