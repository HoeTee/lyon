package cli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/king-ly01/lyon-harness/internal/i18n"
)

const DefaultRuntimeURL = "http://127.0.0.1:8080"

// Config holds the local thin-CLI client settings.
// IRON RULE: Local CLI config stores ONLY runtime endpoint, user/admin API keys,
// UI preferences, and optional ws-daemon path — ZERO LLM or WebSearch API keys.
type Config struct {
	RuntimeURL   string `json:"runtime_url,omitempty"`
	UserAPIKey   string `json:"user_api_key,omitempty"`
	AdminAPIKey  string `json:"admin_api_key,omitempty"`
	Lang         string `json:"lang,omitempty"`
	Theme        string `json:"theme,omitempty"`
	Density      string `json:"density,omitempty"`
	Effort       string `json:"effort,omitempty"`
	ShowThinking bool   `json:"show_thinking,omitempty"`
	WSDaemonBin  string `json:"ws_daemon_bin,omitempty"`
}

func firstEnv(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

func configBaseDir() string {
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return xdg
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ".config"
	}
	return filepath.Join(home, ".config")
}

// DefaultConfigPath returns the standard config file path (~/.config/lyonbruv/config.json),
// honoring LYONBRUV_CONFIG_PATH (falling back to LYON_CONFIG_PATH) and XDG_CONFIG_HOME overrides.
// Never reads or writes ~/.config/lyon/ or ~/.lyon/.
func DefaultConfigPath() string {
	if p := firstEnv("LYONBRUV_CONFIG_PATH", "LYON_CONFIG_PATH"); p != "" {
		return p
	}
	return filepath.Join(configBaseDir(), "lyonbruv", "config.json")
}

// LegacyConfigPaths returns read-only legacy config fallback paths in priority order:
// ~/.config/lysen/config.json -> ~/.config/lyonex/config.json.
// NEVER includes ~/.config/lyon/ or ~/.lyon/.
func LegacyConfigPaths() []string {
	base := configBaseDir()
	return []string{
		filepath.Join(base, "lysen", "config.json"),
		filepath.Join(base, "lyonex", "config.json"),
	}
}

// ResolveExistingConfigPath returns the config file path currently backing path
// (including read-only legacy fallback when path is empty and no override env is set).
func ResolveExistingConfigPath(path string) (string, bool) {
	defPath := DefaultConfigPath()
	useDefault := strings.TrimSpace(path) == "" || filepath.Clean(strings.TrimSpace(path)) == filepath.Clean(defPath)
	if strings.TrimSpace(path) == "" {
		path = defPath
	}
	if _, err := os.Stat(path); err == nil {
		return path, true
	}
	if useDefault && firstEnv("LYONBRUV_CONFIG_PATH", "LYON_CONFIG_PATH") == "" {
		for _, legacy := range LegacyConfigPaths() {
			if _, err := os.Stat(legacy); err == nil {
				return legacy, true
			}
		}
	}
	return path, false
}

// LoadDiskConfig reads ONLY the on-disk CLI config (with read-only legacy fallback
// lyonbruv -> lysen -> lyonex when path is empty), WITHOUT applying environment variables
// or CLI flags. Write paths (login/logout/settings) MUST use LoadDiskConfig so transient
// env vars or CLI flags are never persisted back into config.json.
func LoadDiskConfig(path string) (Config, error) {
	cfg := Config{
		RuntimeURL: DefaultRuntimeURL,
		Lang:       i18n.DefaultLang,
	}
	defPath := DefaultConfigPath()
	useDefault := strings.TrimSpace(path) == "" || filepath.Clean(strings.TrimSpace(path)) == filepath.Clean(defPath)
	if strings.TrimSpace(path) == "" {
		path = defPath
	}
	data, err := os.ReadFile(path)
	if err != nil && errors.Is(err, os.ErrNotExist) && useDefault && firstEnv("LYONBRUV_CONFIG_PATH", "LYON_CONFIG_PATH") == "" {
		for _, legacy := range LegacyConfigPaths() {
			if legacyData, lerr := os.ReadFile(legacy); lerr == nil {
				data, err = legacyData, nil
				break
			}
		}
	}
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return cfg, err
		}
	} else if len(strings.TrimSpace(string(data))) > 0 {
		dec := json.NewDecoder(strings.NewReader(string(data)))
		if err := dec.Decode(&cfg); err != nil {
			return cfg, err
		}
	}

	cfg.RuntimeURL = strings.TrimRight(strings.TrimSpace(cfg.RuntimeURL), "/")
	if cfg.RuntimeURL == "" {
		cfg.RuntimeURL = DefaultRuntimeURL
	}
	cfg.Lang = i18n.NormalizeLang(cfg.Lang)
	return cfg, nil
}

// LoadConfig loads CLI configuration from disk (with read-only legacy fallback
// lyonbruv -> lysen -> lyonex) and overlays environment variables (LYONBRUV_* -> LYON_*).
func LoadConfig(path string) (Config, error) {
	cfg, err := LoadDiskConfig(path)
	if err != nil {
		return cfg, err
	}

	if v := firstEnv("LYONBRUV_RUNTIME_URL", "LYON_RUNTIME_URL"); v != "" {
		cfg.RuntimeURL = v
	}
	if v := firstEnv("LYONBRUV_API_KEY", "LYON_API_KEY"); v != "" {
		cfg.UserAPIKey = v
	}
	if v := firstEnv("LYONBRUV_ADMIN_API_KEY", "LYON_ADMIN_API_KEY"); v != "" {
		cfg.AdminAPIKey = v
	}
	if v := firstEnv("LYONBRUV_LANG", "LYON_LANG"); v != "" {
		cfg.Lang = v
	}
	if v := firstEnv("LYONBRUV_SHOW_THINKING", "LYON_SHOW_THINKING"); v != "" {
		if b, perr := strconv.ParseBool(v); perr == nil {
			cfg.ShowThinking = b
		}
	}
	if v := firstEnv("LYONBRUV_WS_DAEMON", "LYON_WS_DAEMON"); v != "" {
		cfg.WSDaemonBin = v
	}

	cfg.RuntimeURL = strings.TrimRight(strings.TrimSpace(cfg.RuntimeURL), "/")
	if cfg.RuntimeURL == "" {
		cfg.RuntimeURL = DefaultRuntimeURL
	}
	cfg.Lang = i18n.NormalizeLang(cfg.Lang)
	return cfg, nil
}

// SaveConfig atomically writes Config to path (default ~/.config/lyonbruv/config.json) with 0600 permissions.
func SaveConfig(path string, cfg Config) error {
	if strings.TrimSpace(path) == "" {
		path = DefaultConfigPath()
	}
	cfg.RuntimeURL = strings.TrimRight(strings.TrimSpace(cfg.RuntimeURL), "/")
	if cfg.Lang != "" {
		cfg.Lang = i18n.NormalizeLang(cfg.Lang)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(dir, ".config-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, path)
}
