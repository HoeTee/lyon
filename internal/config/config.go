package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/king-ly01/lyonex/internal/i18n"
)

const (
	DirMode  = 0o700
	FileMode = 0o600
)

type MCPServerConfig struct {
	Command   string            `json:"command,omitempty"`
	Args      []string          `json:"args,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	URL       string            `json:"url,omitempty"`
	BearerEnv string            `json:"bearer_env,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
	Disabled  bool              `json:"disabled,omitempty"`
}

type MCPConfig struct {
	MCPServers map[string]MCPServerConfig `json:"mcpServers"`
}

type ProviderPreset struct {
	ID            string
	DisplayName   string
	DefaultURL    string
	DefaultModel  string
	DefaultAPI    string // "chat" or "responses"
	DefaultKeyEnv string
	KeyOptional   bool
}

// BuiltinProviders returns the standard public provider presets.
func BuiltinProviders() []ProviderPreset {
	return []ProviderPreset{
		{
			ID:            "openai",
			DisplayName:   "OpenAI",
			DefaultURL:    "https://api.openai.com/v1",
			DefaultModel:  "gpt-4o",
			DefaultAPI:    "chat",
			DefaultKeyEnv: "OPENAI_API_KEY",
		},
		{
			ID:            "deepseek",
			DisplayName:   "DeepSeek",
			DefaultURL:    "https://api.deepseek.com/v1",
			DefaultModel:  "deepseek-chat",
			DefaultAPI:    "chat",
			DefaultKeyEnv: "DEEPSEEK_API_KEY",
		},
		{
			ID:            "openrouter",
			DisplayName:   "OpenRouter",
			DefaultURL:    "https://openrouter.ai/api/v1",
			DefaultModel:  "openai/gpt-4o-mini",
			DefaultAPI:    "chat",
			DefaultKeyEnv: "OPENROUTER_API_KEY",
		},
		{
			ID:            "ollama",
			DisplayName:   "Ollama (Local)",
			DefaultURL:    "http://localhost:11434/v1",
			DefaultModel:  "qwen2.5-coder:7b",
			DefaultAPI:    "chat",
			DefaultKeyEnv: "OLLAMA_API_KEY",
			KeyOptional:   true,
		},
		{
			ID:            "custom",
			DisplayName:   "Custom OpenAI-Compatible",
			DefaultURL:    "https://api.openai.com/v1",
			DefaultModel:  "gpt-4o-mini",
			DefaultAPI:    "chat",
			DefaultKeyEnv: "OPENAI_API_KEY",
		},
	}
}

type Profile struct {
	Name      string `json:"name"`
	Provider  string `json:"provider"`
	BaseURL   string `json:"base_url"`
	Model     string `json:"model"`
	API       string `json:"api,omitempty"` // "chat" | "responses"
	APIKeyEnv string `json:"api_key_env,omitempty"`
}

type ProfilesFile struct {
	Active      string    `json:"active"`
	LastProfile string    `json:"last_profile,omitempty"`
	LastModel   string    `json:"last_model,omitempty"`
	Profiles    []Profile `json:"profiles"`
}

// ConfigDir returns $XDG_CONFIG_HOME/lyonex or ~/.config/lyonex.
func ConfigDir() (string, error) {
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "lyonex"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "lyonex"), nil
}

// DataDir returns $XDG_DATA_HOME/lyonex or ~/.local/share/lyonex.
func DataDir() (string, error) {
	if xdg := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdg != "" {
		return filepath.Join(xdg, "lyonex"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "share", "lyonex"), nil
}

// EnsureDir creates a directory with 0700 permissions.
func EnsureDir(dir string) error {
	if err := os.MkdirAll(dir, DirMode); err != nil {
		return err
	}
	return os.Chmod(dir, DirMode)
}

// WriteFileSecure atomically writes data to path with 0600 permissions.
func WriteFileSecure(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := EnsureDir(dir); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(FileMode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return os.Chmod(path, FileMode)
}

func sanitizeKeyName(name string) (string, error) {
	n := strings.TrimSpace(name)
	if n == "" {
		return "", errors.New("profile name cannot be empty")
	}
	for _, r := range n {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			continue
		}
		return "", fmt.Errorf("invalid character %q in profile name", r)
	}
	if strings.Contains(n, "..") {
		return "", errors.New("invalid profile name")
	}
	return n, nil
}

// LoadProfiles reads profiles.json from ConfigDir. Returns an empty ProfilesFile if not found.
func LoadProfiles() (*ProfilesFile, error) {
	dir, err := ConfigDir()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "profiles.json")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return &ProfilesFile{}, nil
	}
	if err != nil {
		return nil, err
	}
	var pf ProfilesFile
	if err := json.Unmarshal(data, &pf); err != nil {
		return nil, err
	}
	return &pf, nil
}

// SaveProfiles writes profiles.json with 0600 permissions.
func SaveProfiles(pf *ProfilesFile) error {
	dir, err := ConfigDir()
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(pf, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return WriteFileSecure(filepath.Join(dir, "profiles.json"), data)
}

func (pf *ProfilesFile) profileByName(name string) *Profile {
	if name == "" {
		return nil
	}
	for i := range pf.Profiles {
		if pf.Profiles[i].Name == name {
			return &pf.Profiles[i]
		}
	}
	return nil
}

// RecordLastSelection remembers the selection and updates a matching profile.
func (pf *ProfilesFile) RecordLastSelection(profileName, modelID string) {
	if pf == nil {
		return
	}
	pf.LastProfile = strings.TrimSpace(profileName)
	pf.LastModel = strings.TrimSpace(modelID)
	if p := pf.profileByName(pf.LastProfile); p != nil {
		pf.Active = p.Name
		if pf.LastModel != "" {
			p.Model = pf.LastModel
		}
	}
}

// ActiveProfile returns a copy of the selected profile with its effective model.
func (pf *ProfilesFile) ActiveProfile() (*Profile, bool) {
	if pf == nil || len(pf.Profiles) == 0 {
		return nil, false
	}
	lastProfile := strings.TrimSpace(pf.LastProfile)
	p := pf.profileByName(lastProfile)
	if p == nil {
		p = pf.profileByName(pf.Active)
	}
	if p == nil {
		p = &pf.Profiles[0]
	}
	prof := *p
	if model := strings.TrimSpace(pf.LastModel); model != "" && (lastProfile == "" || lastProfile == prof.Name) {
		prof.Model = model
	}
	return &prof, true
}

// UpsertProfile adds or updates a profile and sets it active.
func (pf *ProfilesFile) UpsertProfile(p Profile) {
	if pf == nil {
		return
	}
	if p.API == "" {
		p.API = "chat"
	}
	pf.Active = p.Name
	pf.LastProfile = p.Name
	pf.LastModel = p.Model
	for i := range pf.Profiles {
		if pf.Profiles[i].Name == p.Name {
			pf.Profiles[i] = p
			return
		}
	}
	pf.Profiles = append(pf.Profiles, p)
}

// SaveAPIKey stores an API key in keys/<name>.key with 0600 permissions.
func SaveAPIKey(profileName, key string) error {
	safe, err := sanitizeKeyName(profileName)
	if err != nil {
		return err
	}
	dir, err := ConfigDir()
	if err != nil {
		return err
	}
	keyPath := filepath.Join(dir, "keys", safe+".key")
	return WriteFileSecure(keyPath, []byte(strings.TrimSpace(key)+"\n"))
}

// ResolveAPIKey resolves the API key from the profile's env var first, then keys/<name>.key.
func ResolveAPIKey(p Profile) string {
	if p.APIKeyEnv != "" {
		if v := strings.TrimSpace(os.Getenv(p.APIKeyEnv)); v != "" {
			return v
		}
	}
	safe, err := sanitizeKeyName(p.Name)
	if err != nil {
		return ""
	}
	dir, err := ConfigDir()
	if err != nil {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(dir, "keys", safe+".key"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// LoadLanguage reads the persisted language code from ConfigDir/language.
func LoadLanguage() string {
	dir, err := ConfigDir()
	if err != nil {
		return i18n.DefaultLang
	}
	data, err := os.ReadFile(filepath.Join(dir, "language"))
	if err != nil {
		return i18n.DefaultLang
	}
	return i18n.NormalizeLang(string(data))
}

// SaveLanguage writes the normalized language code to ConfigDir/language (0600).
func SaveLanguage(lang string) error {
	dir, err := ConfigDir()
	if err != nil {
		return err
	}
	norm := i18n.NormalizeLang(lang)
	return WriteFileSecure(filepath.Join(dir, "language"), []byte(norm+"\n"))
}

// LoadGlobalMCPConfigs loads MCP server definitions from $XDG_CONFIG_HOME/lyonex/mcp.json only.
func LoadGlobalMCPConfigs() (map[string]MCPServerConfig, error) {
	dir, err := ConfigDir()
	if err != nil {
		return nil, err
	}
	dst := make(map[string]MCPServerConfig)
	if err := loadMCPFileInto(filepath.Join(dir, "mcp.json"), dst); err != nil {
		return nil, err
	}
	return dst, nil
}

// LoadProjectMCPConfigs loads MCP server definitions from <workspace>/.lyonex/mcp.json only.
func LoadProjectMCPConfigs(workspace string) (map[string]MCPServerConfig, error) {
	dst := make(map[string]MCPServerConfig)
	if strings.TrimSpace(workspace) == "" {
		return dst, nil
	}
	if err := loadMCPFileInto(filepath.Join(workspace, ".lyonex", "mcp.json"), dst); err != nil {
		return nil, err
	}
	return dst, nil
}

// HasProjectMCPConfig reports whether <workspace>/.lyonex/mcp.json exists as a non-directory file.
func HasProjectMCPConfig(workspace string) bool {
	if strings.TrimSpace(workspace) == "" {
		return false
	}
	info, err := os.Stat(filepath.Join(workspace, ".lyonex", "mcp.json"))
	return err == nil && !info.IsDir()
}

func loadMCPFileInto(path string, dst map[string]MCPServerConfig) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var cfg MCPConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	for name, srv := range cfg.MCPServers {
		if strings.TrimSpace(name) == "" {
			continue
		}
		dst[name] = srv
	}
	return nil
}

// LoadMCPConfigs loads and merges global ($XDG_CONFIG_HOME/lyonex/mcp.json)
// and project (<workspace>/.lyonex/mcp.json) MCP server definitions.
func LoadMCPConfigs(workspace string) (map[string]MCPServerConfig, error) {
	merged := make(map[string]MCPServerConfig)
	if dir, err := ConfigDir(); err == nil {
		if err := loadMCPFileInto(filepath.Join(dir, "mcp.json"), merged); err != nil {
			return nil, err
		}
	}
	if workspace != "" {
		if err := loadMCPFileInto(filepath.Join(workspace, ".lyonex", "mcp.json"), merged); err != nil {
			return nil, err
		}
	}
	return merged, nil
}

// ResolveActiveConnection resolves the effective profile and API key from profiles.json,
// environment fallbacks, and explicit CLI flag overrides.
func ResolveActiveConnection(overrideBaseURL, overrideModel, overrideAPI string) (Profile, string, bool) {
	var p Profile
	if pf, err := LoadProfiles(); err == nil {
		if act, ok := pf.ActiveProfile(); ok {
			p = *act
		}
	}

	if p.BaseURL == "" {
		if v := strings.TrimSpace(os.Getenv("LYONEX_BASE_URL")); v != "" {
			p.BaseURL = v
			if p.Provider == "" {
				p.Provider = "custom"
			}
		} else if v := strings.TrimSpace(os.Getenv("OPENAI_BASE_URL")); v != "" {
			p.BaseURL = v
			p.Provider = "openai"
			if p.APIKeyEnv == "" {
				p.APIKeyEnv = "OPENAI_API_KEY"
			}
		} else if strings.TrimSpace(os.Getenv("OPENAI_API_KEY")) != "" {
			p.Provider = "openai"
			p.BaseURL = "https://api.openai.com/v1"
			p.Model = "gpt-4o"
			p.APIKeyEnv = "OPENAI_API_KEY"
		} else if strings.TrimSpace(os.Getenv("DEEPSEEK_API_KEY")) != "" {
			p.Provider = "deepseek"
			p.BaseURL = "https://api.deepseek.com/v1"
			p.Model = "deepseek-chat"
			p.APIKeyEnv = "DEEPSEEK_API_KEY"
		} else if strings.TrimSpace(os.Getenv("OPENROUTER_API_KEY")) != "" {
			p.Provider = "openrouter"
			p.BaseURL = "https://openrouter.ai/api/v1"
			p.Model = "openai/gpt-4o-mini"
			p.APIKeyEnv = "OPENROUTER_API_KEY"
		}
	}

	if p.Model == "" {
		if v := strings.TrimSpace(os.Getenv("LYONEX_MODEL")); v != "" {
			p.Model = v
		}
	}
	if p.API == "" {
		if v := strings.TrimSpace(os.Getenv("LYONEX_API")); v != "" {
			p.API = v
		} else {
			p.API = "chat"
		}
	}

	if strings.TrimSpace(overrideBaseURL) != "" {
		p.BaseURL = strings.TrimSpace(overrideBaseURL)
		if p.Provider == "" {
			p.Provider = "custom"
		}
	}
	if strings.TrimSpace(overrideModel) != "" {
		p.Model = strings.TrimSpace(overrideModel)
	}
	if strings.TrimSpace(overrideAPI) != "" {
		p.API = strings.ToLower(strings.TrimSpace(overrideAPI))
	}
	if p.Name == "" && p.Provider != "" {
		p.Name = p.Provider
	}

	key := ""
	if p.Name != "" {
		key = ResolveAPIKey(p)
	}
	if key == "" {
		key = strings.TrimSpace(os.Getenv("LYONEX_API_KEY"))
	}
	if key == "" && p.APIKeyEnv != "" {
		key = strings.TrimSpace(os.Getenv(p.APIKeyEnv))
	}

	configured := strings.TrimSpace(p.BaseURL) != "" && strings.TrimSpace(p.Model) != ""
	return p, key, configured
}

type PinnedFile struct {
	Items []string `json:"items"`
}

// LoadPinned returns persisted pinned entries from ConfigDir/pinned.json.
func LoadPinned() ([]string, error) {
	dir, err := ConfigDir()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(dir, "pinned.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var pf PinnedFile
	if err := json.Unmarshal(data, &pf); err != nil {
		return nil, err
	}
	return pf.Items, nil
}

// SavePinned writes pinned entries to ConfigDir/pinned.json with 0600 permissions.
func SavePinned(items []string) error {
	dir, err := ConfigDir()
	if err != nil {
		return err
	}
	seen := make(map[string]struct{}, len(items))
	clean := make([]string, 0, len(items))
	for _, it := range items {
		it = strings.TrimSpace(it)
		if it == "" {
			continue
		}
		if _, dup := seen[it]; dup {
			continue
		}
		seen[it] = struct{}{}
		clean = append(clean, it)
	}
	data, err := json.MarshalIndent(PinnedFile{Items: clean}, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return WriteFileSecure(filepath.Join(dir, "pinned.json"), data)
}
