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
	if DefaultRuntimeURL != "http://127.0.0.1:8080" {
		t.Fatalf("DefaultRuntimeURL = %q, want http://127.0.0.1:8080", DefaultRuntimeURL)
	}
	// Verify via reflection that Config contains ONLY allowed thin-client fields
	// and ZERO LLM or WebSearch API key fields.
	allowed := map[string]bool{
		"runtime_url":   true,
		"user_api_key":  true,
		"admin_api_key": true,
		"lang":          true,
		"theme":         true,
		"density":       true,
		"effort":        true,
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
	cfgPath := filepath.Join(dir, "lyonbruv", "config.json")
	orig := Config{
		RuntimeURL:   "https://runtime.example.test/",
		UserAPIKey:   "usr_key_123",
		AdminAPIKey:  "adm_key_456",
		Lang:         "en",
		Theme:        "sigil",
		Density:      "compact",
		Effort:       "medium",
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
		"LYONBRUV_RUNTIME_URL", "LYONBRUV_API_KEY", "LYONBRUV_ADMIN_API_KEY", "LYONBRUV_LANG", "LYONBRUV_SHOW_THINKING", "LYONBRUV_WS_DAEMON",
		"LYON_RUNTIME_URL", "LYON_API_KEY", "LYON_ADMIN_API_KEY", "LYON_LANG", "LYON_SHOW_THINKING", "LYON_WS_DAEMON",
		"LYSEN_RUNTIME_URL", "LYSEN_API_KEY", "LYSEN_ADMIN_API_KEY", "LYSEN_LANG", "LYSEN_SHOW_THINKING", "LYSEN_WS_DAEMON",
	} {
		t.Setenv(k, "")
	}
	loaded, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if loaded.RuntimeURL != "https://runtime.example.test" || loaded.UserAPIKey != "usr_key_123" ||
		loaded.AdminAPIKey != "adm_key_456" || loaded.Lang != "en" ||
		loaded.Theme != "sigil" || loaded.Density != "compact" || loaded.Effort != "medium" ||
		!loaded.ShowThinking || loaded.WSDaemonBin != "/usr/local/bin/ws-daemon" {
		t.Fatalf("loaded config mismatch: %+v", loaded)
	}

	// Deprecated LYSEN_* env vars are dropped and MUST NOT override disk values.
	t.Setenv("LYSEN_RUNTIME_URL", "https://ignored-lysen.example.test")
	t.Setenv("LYSEN_API_KEY", "ignored_lysen_key")
	noLysen, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig LYSEN_* ignored check: %v", err)
	}
	if noLysen.RuntimeURL != "https://runtime.example.test" || noLysen.UserAPIKey != "usr_key_123" {
		t.Fatalf("LYSEN_* env vars should be ignored, got %+v", noLysen)
	}

	// LYON_* env overrides disk values when LYONBRUV_* is unset.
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

	// LoadDiskConfig MUST ignore all env overlays.
	diskOnly, err := LoadDiskConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadDiskConfig: %v", err)
	}
	if diskOnly.RuntimeURL != "https://runtime.example.test" || diskOnly.UserAPIKey != "usr_key_123" || !diskOnly.ShowThinking {
		t.Fatalf("LoadDiskConfig must ignore env vars, got %+v", diskOnly)
	}

	// LYONBRUV_* env takes precedence over LYON_* env.
	t.Setenv("LYONBRUV_RUNTIME_URL", "https://lyonbruv.example.test/")
	t.Setenv("LYONBRUV_API_KEY", "lyonbruv_user_key")
	t.Setenv("LYONBRUV_ADMIN_API_KEY", "lyonbruv_admin_key")
	t.Setenv("LYONBRUV_LANG", "zh-CN")
	t.Setenv("LYONBRUV_SHOW_THINKING", "true")
	t.Setenv("LYONBRUV_WS_DAEMON", "/opt/lyonbruv/ws-daemon")
	bruvOverlaid, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig LYONBRUV_* overlay: %v", err)
	}
	if bruvOverlaid.RuntimeURL != "https://lyonbruv.example.test" ||
		bruvOverlaid.UserAPIKey != "lyonbruv_user_key" ||
		bruvOverlaid.AdminAPIKey != "lyonbruv_admin_key" ||
		bruvOverlaid.Lang != "zh-CN" ||
		!bruvOverlaid.ShowThinking ||
		bruvOverlaid.WSDaemonBin != "/opt/lyonbruv/ws-daemon" {
		t.Fatalf("LYONBRUV_* precedence mismatch: %+v", bruvOverlaid)
	}
}

func TestConfigDefaultPathLegacyFallbackAndNeverTouchesPersonalLyonDir(t *testing.T) {
	home := t.TempDir()
	xdg := filepath.Join(home, ".config")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", xdg)
	for _, k := range []string{
		"LYONBRUV_CONFIG_PATH", "LYON_CONFIG_PATH", "LYSEN_CONFIG_PATH",
		"LYONBRUV_RUNTIME_URL", "LYONBRUV_API_KEY", "LYONBRUV_ADMIN_API_KEY", "LYONBRUV_LANG", "LYONBRUV_SHOW_THINKING", "LYONBRUV_WS_DAEMON",
		"LYON_RUNTIME_URL", "LYON_API_KEY", "LYON_ADMIN_API_KEY", "LYON_LANG", "LYON_SHOW_THINKING", "LYON_WS_DAEMON",
	} {
		t.Setenv(k, "")
	}

	wantDefault := filepath.Join(xdg, "lyonbruv", "config.json")
	if got := DefaultConfigPath(); got != wantDefault {
		t.Fatalf("DefaultConfigPath() = %q, want %q", got, wantDefault)
	}

	// Hard isolation: plant personal ~/.config/lyon/config.json and ~/.lyon/config.json
	// and assert LoadConfig("") NEVER reads them!
	personalXDG := filepath.Join(xdg, "lyon", "config.json")
	personalDot := filepath.Join(home, ".lyon", "config.json")
	if err := SaveConfig(personalXDG, Config{RuntimeURL: "https://personal-xdg-lyon.invalid", UserAPIKey: "personal_secret_1"}); err != nil {
		t.Fatalf("plant personalXDG: %v", err)
	}
	if err := SaveConfig(personalDot, Config{RuntimeURL: "https://personal-dot-lyon.invalid", UserAPIKey: "personal_secret_2"}); err != nil {
		t.Fatalf("plant personalDot: %v", err)
	}
	cleanCfg, err := LoadConfig("")
	if err != nil {
		t.Fatalf("LoadConfig with only personal lyon dirs: %v", err)
	}
	if cleanCfg.UserAPIKey != "" || cleanCfg.RuntimeURL != DefaultRuntimeURL {
		t.Fatalf("SECURITY VIOLATION: LoadConfig touched personal ~/.config/lyon or ~/.lyon: %+v", cleanCfg)
	}

	// 1. Legacy fallback order: lyonex -> lysen -> lyonbruv
	legacyLyonex := filepath.Join(xdg, "lyonex", "config.json")
	if err := SaveConfig(legacyLyonex, Config{RuntimeURL: "https://lyonex.example.test", UserAPIKey: "lyonex_tok"}); err != nil {
		t.Fatalf("SaveConfig legacy lyonex: %v", err)
	}
	got1, err := LoadConfig("")
	if err != nil {
		t.Fatalf("LoadConfig lyonex fallback: %v", err)
	}
	if got1.RuntimeURL != "https://lyonex.example.test" || got1.UserAPIKey != "lyonex_tok" {
		t.Fatalf("expected legacy lyonex fallback, got %+v", got1)
	}

	// 2. lysen takes precedence over lyonex
	legacyLysen := filepath.Join(xdg, "lysen", "config.json")
	if err := SaveConfig(legacyLysen, Config{RuntimeURL: "https://lysen.example.test", UserAPIKey: "lysen_tok"}); err != nil {
		t.Fatalf("SaveConfig legacy lysen: %v", err)
	}
	got2, err := LoadConfig("")
	if err != nil {
		t.Fatalf("LoadConfig lysen fallback: %v", err)
	}
	if got2.RuntimeURL != "https://lysen.example.test" || got2.UserAPIKey != "lysen_tok" {
		t.Fatalf("expected legacy lysen to win over lyonex, got %+v", got2)
	}

	// 3. lyonbruv takes precedence over both lysen and lyonex
	if err := SaveConfig(wantDefault, Config{RuntimeURL: "https://lyonbruv.example.test", UserAPIKey: "lyonbruv_tok"}); err != nil {
		t.Fatalf("SaveConfig lyonbruv: %v", err)
	}
	got3, err := LoadConfig("")
	if err != nil {
		t.Fatalf("LoadConfig lyonbruv: %v", err)
	}
	if got3.RuntimeURL != "https://lyonbruv.example.test" || got3.UserAPIKey != "lyonbruv_tok" {
		t.Fatalf("expected lyonbruv config to win, got %+v", got3)
	}

	// 4. LYONBRUV_CONFIG_PATH takes precedence over LYON_CONFIG_PATH
	t.Setenv("LYON_CONFIG_PATH", "/tmp/from-lyon.json")
	if got := DefaultConfigPath(); got != "/tmp/from-lyon.json" {
		t.Fatalf("LYON_CONFIG_PATH fallback = %q", got)
	}
	t.Setenv("LYONBRUV_CONFIG_PATH", "/tmp/from-lyonbruv.json")
	if got := DefaultConfigPath(); got != "/tmp/from-lyonbruv.json" {
		t.Fatalf("LYONBRUV_CONFIG_PATH precedence = %q", got)
	}
}
