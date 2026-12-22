package cli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/king-ly01/lyonex/internal/i18n"
)

const DefaultRuntimeURL = "http://127.0.0.1:18240"

// Config holds the local thin-CLI client settings.
// IRON RULE: Local CLI config stores ONLY runtime endpoint, user/admin API keys,
// UI preferences, and optional ws-daemon path — ZERO LLM or WebSearch API keys.
type Config struct {
	RuntimeURL   string `json:"runtime_url,omitempty"`
	UserAPIKey   string `json:"user_api_key,omitempty"`
	AdminAPIKey  string `json:"admin_api_key,omitempty"`
	Lang         string `json:"lang,omitempty"`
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

// DefaultConfigPath returns the standard config file path (~/.config/lysen/config.json),
// honoring LYSEN_CONFIG_PATH (falling back to LYON_CONFIG_PATH) and XDG_CONFIG_HOME overrides.
func DefaultConfigPath() string {
	if p := firstEnv("LYSEN_CONFIG_PATH", "LYON_CONFIG_PATH"); p != "" {
		return p
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "lysen", "config.json")
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return filepath.Join(".config", "lysen", "config.json")
	}
	return filepath.Join(home, ".config", "lysen", "config.json")
}

// LegacyConfigPath returns the legacy ~/.config/lyonex/config.json path used before the Lysen rebrand.
func LegacyConfigPath() string {
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "lyonex", "config.json")
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return filepath.Join(".config", "lyonex", "config.json")
	}
	return filepath.Join(home, ".config", "lyonex", "config.json")
}

// LoadConfig loads CLI configuration from disk (if it exists) and overlays
// environment variables (LYSEN_* with backward-compatible LYON_* fallbacks).
// When path is empty and the default ~/.config/lysen/config.json does not exist,
// LoadConfig automatically falls back to reading ~/.config/lyonex/config.json if present.
func LoadConfig(path string) (Config, error) {
	cfg := Config{
		RuntimeURL: DefaultRuntimeURL,
		Lang:       i18n.DefaultLang,
	}
	useDefault := strings.TrimSpace(path) == ""
	if useDefault {
		path = DefaultConfigPath()
	}
	data, err := os.ReadFile(path)
	if err != nil && errors.Is(err, os.ErrNotExist) && useDefault && firstEnv("LYSEN_CONFIG_PATH", "LYON_CONFIG_PATH") == "" {
		if legacyData, lerr := os.ReadFile(LegacyConfigPath()); lerr == nil {
			data, err = legacyData, nil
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

	if v := firstEnv("LYSEN_RUNTIME_URL", "LYON_RUNTIME_URL"); v != "" {
		cfg.RuntimeURL = v
	}
	if v := firstEnv("LYSEN_API_KEY", "LYON_API_KEY"); v != "" {
		cfg.UserAPIKey = v
	}
	if v := firstEnv("LYSEN_ADMIN_API_KEY", "LYON_ADMIN_API_KEY"); v != "" {
		cfg.AdminAPIKey = v
	}
	if v := firstEnv("LYSEN_LANG", "LYON_LANG"); v != "" {
		cfg.Lang = v
	}
	if v := firstEnv("LYSEN_SHOW_THINKING", "LYON_SHOW_THINKING"); v != "" {
		if b, perr := strconv.ParseBool(v); perr == nil {
			cfg.ShowThinking = b
		}
	}
	if v := firstEnv("LYSEN_WS_DAEMON", "LYON_WS_DAEMON"); v != "" {
		cfg.WSDaemonBin = v
	}

	cfg.RuntimeURL = strings.TrimRight(strings.TrimSpace(cfg.RuntimeURL), "/")
	if cfg.RuntimeURL == "" {
		cfg.RuntimeURL = DefaultRuntimeURL
	}
	cfg.Lang = i18n.NormalizeLang(cfg.Lang)
	return cfg, nil
}

// SaveConfig atomically writes Config to path with 0600 permissions.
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
