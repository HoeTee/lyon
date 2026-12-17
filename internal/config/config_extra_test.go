package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func isolateConfigEnv(t *testing.T) string {
	t.Helper()
	cfgHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfgHome)
	for _, k := range []string{
		"LYONEX_BASE_URL",
		"LYONEX_MODEL",
		"LYONEX_API",
		"LYONEX_API_KEY",
		"OPENAI_BASE_URL",
		"OPENAI_API_KEY",
		"DEEPSEEK_API_KEY",
		"OPENROUTER_API_KEY",
	} {
		t.Setenv(k, "")
	}
	return cfgHome
}

func TestScopedMCPConfigs(t *testing.T) {
	home, ws := isolateConfigEnv(t), t.TempDir()
	if got, err := LoadGlobalMCPConfigs(); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("missing global: %v, %v", got, err)
	}
	for _, dir := range []string{"", " \t", ws} {
		if got, err := LoadProjectMCPConfigs(dir); err != nil || got == nil || len(got) != 0 || HasProjectMCPConfig(dir) {
			t.Fatalf("missing project %q: %v, %v", dir, got, err)
		}
	}
	project := filepath.Join(ws, ".lyonex", "mcp.json")
	if err := os.MkdirAll(project, 0700); err != nil {
		t.Fatal(err)
	}
	if HasProjectMCPConfig(ws) {
		t.Fatal("directory reported as file")
	}
	if err := os.Remove(project); err != nil {
		t.Fatal(err)
	}
	globalPath := filepath.Join(home, "lyonex", "mcp.json")
	for path, name := range map[string]string{globalPath: "global", project: "project"} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(`{"mcpServers":{"`+name+`":{"command":"echo"}," ":{}}}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := LoadGlobalMCPConfigs(); err != nil || len(got) != 1 || got["global"].Command != "echo" {
		t.Fatalf("global: %v, %v", got, err)
	}
	if got, err := LoadProjectMCPConfigs(ws); err != nil || len(got) != 1 || got["project"].Command != "echo" || !HasProjectMCPConfig(ws) {
		t.Fatalf("project: %v, %v", got, err)
	}

	// Scope isolation: malformed project config does not affect LoadGlobalMCPConfigs, and vice versa.
	if err := os.WriteFile(project, []byte(`{broken`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadProjectMCPConfigs(ws); err == nil || !strings.Contains(err.Error(), "parse") {
		t.Fatalf("expected parse error from LoadProjectMCPConfigs, got: %v", err)
	}
	if got, err := LoadGlobalMCPConfigs(); err != nil || len(got) != 1 || got["global"].Command != "echo" {
		t.Fatalf("LoadGlobalMCPConfigs affected by project file: %v, %v", got, err)
	}

	if err := os.WriteFile(project, []byte(`{"mcpServers":{"project":{"command":"proj"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(globalPath, []byte(`{broken`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadGlobalMCPConfigs(); err == nil || !strings.Contains(err.Error(), "parse") {
		t.Fatalf("expected parse error from LoadGlobalMCPConfigs, got: %v", err)
	}
	if got, err := LoadProjectMCPConfigs(ws); err != nil || len(got) != 1 || got["project"].Command != "proj" {
		t.Fatalf("LoadProjectMCPConfigs affected by global file: %v, %v", got, err)
	}
}

func TestLoadMCPConfigs(t *testing.T) {
	t.Run("HTTPOverrideKeepsOnlyEnvironmentName", func(t *testing.T) {
		home, ws := isolateConfigEnv(t), t.TempDir()
		t.Setenv("TEST_MCP_TOKEN", "runtime-only-value")
		files := map[string]string{
			filepath.Join(home, "lyonex", "mcp.json"): `{"mcpServers":{"local":{"command":"helper"},"shared":{"command":"old"}}}`,
			filepath.Join(ws, ".lyonex", "mcp.json"):  `{"mcpServers":{"shared":{"url":"https://example.com/mcp","bearer_env":"TEST_MCP_TOKEN","headers":{"X-Project":"demo"}}}}`,
		}
		for path, data := range files {
			if err := os.MkdirAll(filepath.Dir(path), DirMode); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(data), FileMode); err != nil {
				t.Fatal(err)
			}
		}
		got, err := LoadMCPConfigs(ws)
		if err != nil {
			t.Fatal(err)
		}
		want := MCPServerConfig{URL: "https://example.com/mcp", BearerEnv: "TEST_MCP_TOKEN", Headers: map[string]string{"X-Project": "demo"}}
		if !reflect.DeepEqual(got["shared"], want) || got["local"].Command != "helper" {
			t.Fatal("HTTP override did not replace the old server or preserve the local server")
		}
		data, err := json.Marshal(got)
		if err != nil || strings.Contains(string(data), os.Getenv("TEST_MCP_TOKEN")) || !strings.Contains(string(data), `"bearer_env":"TEST_MCP_TOKEN"`) {
			t.Fatalf("config serialization failed or exposed a runtime value: %v", err)
		}
		for path, original := range files {
			if data, err := os.ReadFile(path); err != nil || string(data) != original {
				t.Fatalf("config changed during load: %s (%v)", path, err)
			}
		}
	})

	t.Run("MissingFilesReturnsEmptyMap", func(t *testing.T) {
		isolateConfigEnv(t)
		ws := t.TempDir()

		got, err := LoadMCPConfigs(ws)
		if err != nil {
			t.Fatalf("LoadMCPConfigs missing files: %v", err)
		}
		if len(got) != 0 {
			t.Fatalf("expected empty map, got %+v", got)
		}
	})

	t.Run("GlobalAndProjectMergeWithProjectOverride", func(t *testing.T) {
		cfgHome := isolateConfigEnv(t)
		ws := t.TempDir()

		globalDir := filepath.Join(cfgHome, "lyonex")
		if err := os.MkdirAll(globalDir, 0o700); err != nil {
			t.Fatal(err)
		}
		globalJSON := `{
			"mcpServers": {
				"global-srv": {
					"command": "mcp-global",
					"args": ["--mode", "global"],
					"env": {"G": "1"}
				},
				"shared": {
					"command": "mcp-shared-global",
					"args": ["--old"],
					"disabled": false
				},
				"   ": {
					"command": "should-be-ignored"
				}
			}
		}`
		if err := os.WriteFile(filepath.Join(globalDir, "mcp.json"), []byte(globalJSON), 0o600); err != nil {
			t.Fatal(err)
		}

		projDir := filepath.Join(ws, ".lyonex")
		if err := os.MkdirAll(projDir, 0o755); err != nil {
			t.Fatal(err)
		}
		projJSON := `{
			"mcpServers": {
				"shared": {
					"command": "mcp-shared-project",
					"args": ["--new"],
					"env": {"P": "2"},
					"disabled": true
				},
				"proj-srv": {
					"command": "mcp-proj"
				}
			}
		}`
		if err := os.WriteFile(filepath.Join(projDir, "mcp.json"), []byte(projJSON), 0o600); err != nil {
			t.Fatal(err)
		}

		got, err := LoadMCPConfigs(ws)
		if err != nil {
			t.Fatalf("LoadMCPConfigs merge: %v", err)
		}
		if len(got) != 3 {
			t.Fatalf("expected 3 servers (blank key skipped), got %d: %+v", len(got), got)
		}

		wantShared := MCPServerConfig{
			Command:  "mcp-shared-project",
			Args:     []string{"--new"},
			Env:      map[string]string{"P": "2"},
			Disabled: true,
		}
		if !reflect.DeepEqual(got["shared"], wantShared) {
			t.Errorf("shared server = %+v, want %+v", got["shared"], wantShared)
		}
		if got["global-srv"].Command != "mcp-global" {
			t.Errorf("global-srv = %+v", got["global-srv"])
		}
		if got["proj-srv"].Command != "mcp-proj" {
			t.Errorf("proj-srv = %+v", got["proj-srv"])
		}

		// Empty workspace only reads global config cleanly.
		globalOnly, err := LoadMCPConfigs("")
		if err != nil {
			t.Fatalf("LoadMCPConfigs empty workspace: %v", err)
		}
		if len(globalOnly) != 2 || globalOnly["shared"].Command != "mcp-shared-global" {
			t.Errorf("unexpected globalOnly map: %+v", globalOnly)
		}
	})

	t.Run("InvalidGlobalJSONReturnsError", func(t *testing.T) {
		cfgHome := isolateConfigEnv(t)
		globalDir := filepath.Join(cfgHome, "lyonex")
		if err := os.MkdirAll(globalDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(globalDir, "mcp.json"), []byte(`{"mcpServers": {broken`), 0o600); err != nil {
			t.Fatal(err)
		}

		if _, err := LoadMCPConfigs(t.TempDir()); err == nil || !strings.Contains(err.Error(), "parse") {
			t.Fatalf("expected parse error for invalid global JSON, got: %v", err)
		}
	})

	t.Run("InvalidProjectJSONReturnsError", func(t *testing.T) {
		isolateConfigEnv(t)
		ws := t.TempDir()
		projDir := filepath.Join(ws, ".lyonex")
		if err := os.MkdirAll(projDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(projDir, "mcp.json"), []byte(`not json`), 0o600); err != nil {
			t.Fatal(err)
		}

		if _, err := LoadMCPConfigs(ws); err == nil || !strings.Contains(err.Error(), "parse") {
			t.Fatalf("expected parse error for invalid project JSON, got: %v", err)
		}
	})
}

func TestLastSelectionAfterRestart(t *testing.T) {
	isolateConfigEnv(t)
	t.Setenv("LYONEX_BASE_URL", "https://env.invalid")
	t.Setenv("LYONEX_MODEL", "env-model")
	pf := &ProfilesFile{
		Active:      "first",
		LastProfile: "work",
		LastModel:   "selected",
		Profiles: []Profile{
			{Name: "first", Model: "first-model"},
			{Name: "work", BaseURL: "https://work.invalid", Model: "default", API: "chat"},
		},
	}
	if err := SaveProfiles(pf); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadProfiles()
	if err != nil {
		t.Fatal(err)
	}
	if loaded.LastProfile != "work" || loaded.LastModel != "selected" {
		t.Fatalf("restored selection: %+v", loaded)
	}
	p, _, ok := ResolveActiveConnection("", "", "")
	if !ok || p.Name != "work" || p.BaseURL != "https://work.invalid" || p.Model != "selected" {
		t.Fatalf("resolved selection: %+v (configured=%v)", p, ok)
	}
	p, _, ok = ResolveActiveConnection("https://cli.invalid", "cli-model", "responses")
	if !ok || p.Name != "work" || p.BaseURL != "https://cli.invalid" || p.Model != "cli-model" || p.API != "responses" {
		t.Fatalf("CLI overrides: %+v (configured=%v)", p, ok)
	}

	// Recording a new selection and saving persists across a fresh load/resolve.
	loaded.RecordLastSelection("first", "first-v2")
	if err := SaveProfiles(loaded); err != nil {
		t.Fatal(err)
	}
	reloaded, err := LoadProfiles()
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.LastProfile != "first" || reloaded.LastModel != "first-v2" || reloaded.Active != "first" {
		t.Fatalf("reloaded after RecordLastSelection: %+v", reloaded)
	}
	p, _, ok = ResolveActiveConnection("", "", "")
	if !ok || p.Name != "first" || p.Model != "first-v2" {
		t.Fatalf("resolved after RecordLastSelection restart: %+v (configured=%v)", p, ok)
	}
}

func TestRecordLastSelection(t *testing.T) {
	isolateConfigEnv(t)
	var pf ProfilesFile
	pf.UpsertProfile(Profile{Name: "first", Model: "one"})
	pf.UpsertProfile(Profile{Name: "second", Model: "two"})
	if pf.LastProfile != "second" || pf.LastModel != "two" {
		t.Fatalf("upsert selection: %+v", pf)
	}
	pf.RecordLastSelection("first", "   ")
	if pf.Active != "first" || pf.LastModel != "" || pf.Profiles[0].Model != "one" {
		t.Fatalf("blank model: %+v", pf)
	}
	pf.RecordLastSelection(" second ", " new ")
	if pf.Active != "second" || pf.LastProfile != "second" || pf.LastModel != "new" || pf.Profiles[1].Model != "new" {
		t.Fatalf("matching selection: %+v", pf)
	}
	pf.RecordLastSelection("missing", "other")
	if pf.LastProfile != "missing" || pf.LastModel != "other" || pf.Active != "second" {
		t.Fatalf("missing selection: %+v", pf)
	}
	if p, ok := pf.ActiveProfile(); !ok || p.Name != "second" || p.Model != "new" {
		t.Fatalf("active fallback: %+v", p)
	}
	pf.Active = "removed"
	if p, ok := pf.ActiveProfile(); !ok || p.Name != "first" || p.Model != "one" {
		t.Fatalf("first fallback: %+v", p)
	}
}

func TestActiveProfileReturnsCopy(t *testing.T) {
	isolateConfigEnv(t)
	original := Profile{Name: "work", Model: "default"}
	pf := ProfilesFile{Profiles: []Profile{original}, LastModel: " selected "}
	p, ok := pf.ActiveProfile()
	if !ok || p.Model != "selected" {
		t.Fatalf("model-only selection: %+v", p)
	}
	p.Name = "changed"
	if pf.Profiles[0] != original {
		t.Fatalf("stored profile changed: %+v", pf.Profiles[0])
	}
}

func TestResolveActiveConnection(t *testing.T) {
	t.Run("UnconfiguredWhenNoProfileEnvOrOverrides", func(t *testing.T) {
		isolateConfigEnv(t)

		p, key, ok := ResolveActiveConnection("", "", "")
		if ok {
			t.Fatalf("expected configured=false, got true with profile %+v", p)
		}
		if key != "" {
			t.Errorf("expected empty key, got %q", key)
		}
		if p.API != "chat" {
			t.Errorf("default API = %q, want chat", p.API)
		}
	})

	t.Run("ProfileTakesPriorityOverEnvVars", func(t *testing.T) {
		isolateConfigEnv(t)

		pf := &ProfilesFile{}
		pf.UpsertProfile(Profile{
			Name:      "saved-main",
			Provider:  "openai",
			BaseURL:   "https://saved.example.invalid/v1",
			Model:     "saved-model",
			API:       "responses",
			APIKeyEnv: "TEST_PROFILE_KEY_ENV",
		})
		if err := SaveProfiles(pf); err != nil {
			t.Fatalf("SaveProfiles: %v", err)
		}
		if err := SaveAPIKey("saved-main", "dummy-saved-key"); err != nil {
			t.Fatalf("SaveAPIKey: %v", err)
		}

		// Set competing env vars; saved profile and saved key should still win.
		t.Setenv("LYONEX_BASE_URL", "https://env.example.invalid/v1")
		t.Setenv("LYONEX_MODEL", "env-model")
		t.Setenv("LYONEX_API", "chat")
		t.Setenv("LYONEX_API_KEY", "dummy-lyonex-env-key")
		t.Setenv("OPENAI_API_KEY", "dummy-openai-env-key")

		p, key, ok := ResolveActiveConnection("", "", "")
		if !ok {
			t.Fatalf("expected configured=true")
		}
		if p.Name != "saved-main" || p.BaseURL != "https://saved.example.invalid/v1" || p.Model != "saved-model" || p.API != "responses" {
			t.Errorf("unexpected resolved profile: %+v", p)
		}
		if key != "dummy-saved-key" {
			t.Errorf("key = %q, want dummy-saved-key", key)
		}

		// If profile's custom APIKeyEnv is set, it takes precedence over key file.
		t.Setenv("TEST_PROFILE_KEY_ENV", "dummy-profile-env-key")
		_, keyFromEnv, ok := ResolveActiveConnection("", "", "")
		if !ok || keyFromEnv != "dummy-profile-env-key" {
			t.Errorf("keyFromEnv = %q (ok=%v), want dummy-profile-env-key", keyFromEnv, ok)
		}
	})

	t.Run("ProfileFallsBackToLyonexAPIKeyWhenNoSavedKey", func(t *testing.T) {
		isolateConfigEnv(t)

		pf := &ProfilesFile{}
		pf.UpsertProfile(Profile{
			Name:     "nokey-profile",
			Provider: "custom",
			BaseURL:  "https://custom.example.invalid/v1",
			Model:    "custom-model",
			API:      "chat",
		})
		if err := SaveProfiles(pf); err != nil {
			t.Fatalf("SaveProfiles: %v", err)
		}
		t.Setenv("LYONEX_API_KEY", "dummy-fallback-lyonex-key")

		p, key, ok := ResolveActiveConnection("", "", "")
		if !ok {
			t.Fatalf("expected configured=true")
		}
		if p.Name != "nokey-profile" || key != "dummy-fallback-lyonex-key" {
			t.Errorf("got profile=%+v key=%q", p, key)
		}
	})

	t.Run("EnvVarFallbacks", func(t *testing.T) {
		cases := []struct {
			name         string
			env          map[string]string
			wantProvider string
			wantURL      string
			wantModel    string
			wantAPI      string
			wantKey      string
			wantOK       bool
		}{
			{
				name: "LYONEX_BASE_URL_with_LYONEX_MODEL_and_KEY",
				env: map[string]string{
					"LYONEX_BASE_URL": "https://lyonex.example.invalid/v1",
					"LYONEX_MODEL":    "lyonex-model",
					"LYONEX_API":      "responses",
					"LYONEX_API_KEY":  "dummy-lyonex-key",
					"OPENAI_API_KEY":  "dummy-openai-ignored",
				},
				wantProvider: "custom",
				wantURL:      "https://lyonex.example.invalid/v1",
				wantModel:    "lyonex-model",
				wantAPI:      "responses",
				wantKey:      "dummy-lyonex-key",
				wantOK:       true,
			},
			{
				name: "OPENAI_BASE_URL_with_LYONEX_MODEL_and_OPENAI_API_KEY",
				env: map[string]string{
					"OPENAI_BASE_URL": "https://openai-proxy.example.invalid/v1",
					"LYONEX_MODEL":    "gpt-4o-mini",
					"OPENAI_API_KEY":  "dummy-openai-key",
				},
				wantProvider: "openai",
				wantURL:      "https://openai-proxy.example.invalid/v1",
				wantModel:    "gpt-4o-mini",
				wantAPI:      "chat",
				wantKey:      "dummy-openai-key",
				wantOK:       true,
			},
			{
				name: "OPENAI_API_KEY_preset",
				env: map[string]string{
					"OPENAI_API_KEY": "dummy-openai-only",
				},
				wantProvider: "openai",
				wantURL:      "https://api.openai.com/v1",
				wantModel:    "gpt-4o",
				wantAPI:      "chat",
				wantKey:      "dummy-openai-only",
				wantOK:       true,
			},
			{
				name: "DEEPSEEK_API_KEY_preset",
				env: map[string]string{
					"DEEPSEEK_API_KEY": "dummy-deepseek-only",
				},
				wantProvider: "deepseek",
				wantURL:      "https://api.deepseek.com/v1",
				wantModel:    "deepseek-chat",
				wantAPI:      "chat",
				wantKey:      "dummy-deepseek-only",
				wantOK:       true,
			},
			{
				name: "OPENROUTER_API_KEY_preset",
				env: map[string]string{
					"OPENROUTER_API_KEY": "dummy-openrouter-only",
				},
				wantProvider: "openrouter",
				wantURL:      "https://openrouter.ai/api/v1",
				wantModel:    "openai/gpt-4o-mini",
				wantAPI:      "chat",
				wantKey:      "dummy-openrouter-only",
				wantOK:       true,
			},
			{
				name: "LYONEX_BASE_URL_without_model_not_configured",
				env: map[string]string{
					"LYONEX_BASE_URL": "https://incomplete.example.invalid/v1",
				},
				wantProvider: "custom",
				wantURL:      "https://incomplete.example.invalid/v1",
				wantModel:    "",
				wantAPI:      "chat",
				wantKey:      "",
				wantOK:       false,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				isolateConfigEnv(t)
				for k, v := range tc.env {
					t.Setenv(k, v)
				}
				p, key, ok := ResolveActiveConnection("", "", "")
				if ok != tc.wantOK {
					t.Fatalf("configured = %v, want %v (profile=%+v)", ok, tc.wantOK, p)
				}
				if p.Provider != tc.wantProvider {
					t.Errorf("Provider = %q, want %q", p.Provider, tc.wantProvider)
				}
				if p.BaseURL != tc.wantURL {
					t.Errorf("BaseURL = %q, want %q", p.BaseURL, tc.wantURL)
				}
				if p.Model != tc.wantModel {
					t.Errorf("Model = %q, want %q", p.Model, tc.wantModel)
				}
				if p.API != tc.wantAPI {
					t.Errorf("API = %q, want %q", p.API, tc.wantAPI)
				}
				if key != tc.wantKey {
					t.Errorf("key = %q, want %q", key, tc.wantKey)
				}
			})
		}
	})

	t.Run("FlagOverridesWinOverProfileAndEnv", func(t *testing.T) {
		isolateConfigEnv(t)

		pf := &ProfilesFile{}
		pf.UpsertProfile(Profile{
			Name:     "base-profile",
			Provider: "openai",
			BaseURL:  "https://saved.example.invalid/v1",
			Model:    "saved-model",
			API:      "chat",
		})
		if err := SaveProfiles(pf); err != nil {
			t.Fatal(err)
		}
		if err := SaveAPIKey("base-profile", "dummy-profile-key"); err != nil {
			t.Fatal(err)
		}

		t.Setenv("LYONEX_BASE_URL", "https://env.example.invalid/v1")
		t.Setenv("LYONEX_MODEL", "env-model")
		t.Setenv("LYONEX_API", "chat")

		p, key, ok := ResolveActiveConnection(
			"  https://override.example.invalid/v1  ",
			"  override-model ",
			"  RESPONSES ",
		)
		if !ok {
			t.Fatalf("expected configured=true")
		}
		if p.BaseURL != "https://override.example.invalid/v1" {
			t.Errorf("BaseURL = %q", p.BaseURL)
		}
		if p.Model != "override-model" {
			t.Errorf("Model = %q", p.Model)
		}
		if p.API != "responses" {
			t.Errorf("API = %q, want responses", p.API)
		}
		if key != "dummy-profile-key" {
			t.Errorf("key = %q, want dummy-profile-key", key)
		}

		// Overrides alone without profile/env set Provider & Name to "custom".
		isolateConfigEnv(t)
		t.Setenv("LYONEX_API_KEY", "dummy-override-env-key")
		p2, key2, ok2 := ResolveActiveConnection("https://flag-only.example.invalid/v1", "flag-model", "")
		if !ok2 {
			t.Fatalf("expected configured=true with flag overrides")
		}
		if p2.Provider != "custom" || p2.Name != "custom" || p2.API != "chat" || key2 != "dummy-override-env-key" {
			t.Errorf("unexpected flag-only profile=%+v key=%q", p2, key2)
		}
	})
}
