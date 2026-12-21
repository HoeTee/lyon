package cli

import (
	"context"
	"net/http"
	"net/url"
	"os"
)

// --- Phase 0: Auth DTOs & Client Methods ---

type AuthMethod struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Flow    string `json:"flow"`
	Enabled bool   `json:"enabled"`
}

type AuthMethodsResp struct {
	AllowRegister bool         `json:"allow_register"`
	Methods       []AuthMethod `json:"methods"`
}

type AuthUser struct {
	UserID      string `json:"user_id"`
	Username    string `json:"username"`
	DisplayName string `json:"display_name,omitempty"`
	Email       string `json:"email,omitempty"`
	Role        string `json:"role"`
	Status      string `json:"status,omitempty"`
}

type AuthSessionResp struct {
	Status string   `json:"status,omitempty"`
	Reason string   `json:"reason,omitempty"`
	Token  string   `json:"token,omitempty"`
	User   AuthUser `json:"user,omitempty"`
}

type AuthMeResp struct {
	UserID      string `json:"user_id"`
	Username    string `json:"username"`
	DisplayName string `json:"display_name,omitempty"`
	Email       string `json:"email,omitempty"`
	Role        string `json:"role"`
	Status      string `json:"status,omitempty"`
	Identities  []struct {
		Provider string `json:"provider"`
		Username string `json:"username,omitempty"`
		Email    string `json:"email,omitempty"`
	} `json:"identities,omitempty"`
}

type GitHubDeviceStartResp struct {
	DeviceCode      string `json:"device_code"`
	UserCode        string `json:"user_code"`
	VerificationURI string `json:"verification_uri"`
	ExpiresIn       int    `json:"expires_in"`
	Interval        int    `json:"interval"`
}

type OAuthStartResp struct {
	State       string `json:"state"`
	AuthURL     string `json:"auth_url"`
	RedirectURI string `json:"redirect_uri"`
	ExpiresIn   int    `json:"expires_in"`
}

func localDeviceName() string {
	h, err := os.Hostname()
	if err != nil || h == "" {
		return "cli"
	}
	return h
}

func (c *Client) AuthMethods(ctx context.Context) (*AuthMethodsResp, error) {
	var resp AuthMethodsResp
	if err := c.doJSON(ctx, http.MethodGet, "/v1/auth/methods", nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) AuthRegister(ctx context.Context, username, password, email, inviteCode string) (*AuthSessionResp, error) {
	var resp AuthSessionResp
	err := c.doJSON(ctx, http.MethodPost, "/v1/auth/register", map[string]any{
		"username":    username,
		"password":    password,
		"email":       email,
		"invite_code": inviteCode,
		"device_name": localDeviceName(),
	}, &resp)
	if err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) AuthLogin(ctx context.Context, username, password string) (*AuthSessionResp, error) {
	var resp AuthSessionResp
	err := c.doJSON(ctx, http.MethodPost, "/v1/auth/login", map[string]any{
		"username":    username,
		"password":    password,
		"device_name": localDeviceName(),
	}, &resp)
	if err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) AuthMe(ctx context.Context) (*AuthMeResp, error) {
	var resp AuthMeResp
	if err := c.doJSON(ctx, http.MethodGet, "/v1/auth/me", nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) AuthLogout(ctx context.Context) error {
	return c.doJSON(ctx, http.MethodPost, "/v1/auth/logout", nil, nil)
}

func (c *Client) AuthGitHubStart(ctx context.Context) (*GitHubDeviceStartResp, error) {
	var resp GitHubDeviceStartResp
	if err := c.doJSON(ctx, http.MethodPost, "/v1/auth/github/start", nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) AuthGitHubPoll(ctx context.Context, deviceCode string) (*AuthSessionResp, error) {
	var resp AuthSessionResp
	err := c.doJSON(ctx, http.MethodPost, "/v1/auth/github/poll", map[string]any{
		"device_code": deviceCode,
		"device_name": localDeviceName(),
	}, &resp)
	if err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) AuthOAuthStart(ctx context.Context, provider string) (*OAuthStartResp, error) {
	var resp OAuthStartResp
	err := c.doJSON(ctx, http.MethodPost, "/v1/auth/oauth/"+url.PathEscape(provider)+"/start", map[string]any{
		"device_name": localDeviceName(),
	}, &resp)
	if err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) AuthOAuthPoll(ctx context.Context, state string) (*AuthSessionResp, error) {
	var resp AuthSessionResp
	if err := c.doJSON(ctx, http.MethodGet, "/v1/auth/oauth-poll/"+url.PathEscape(state), nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) AdminBootstrap(ctx context.Context, username, password, email, claimUserID string) (*AuthUser, error) {
	var resp struct {
		User AuthUser `json:"user"`
	}
	err := c.doJSON(ctx, http.MethodPost, "/v1/admin/bootstrap", map[string]any{
		"username":      username,
		"password":      password,
		"email":         email,
		"claim_user_id": claimUserID,
	}, &resp)
	if err != nil {
		return nil, err
	}
	return &resp.User, nil
}

func (c *Client) AdminListUsers(ctx context.Context) ([]AuthUser, error) {
	var resp struct {
		Users []AuthUser `json:"users"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/v1/admin/users", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Users, nil
}

func (c *Client) AdminUpsertUser(ctx context.Context, body map[string]any) (*AuthUser, error) {
	var resp struct {
		User AuthUser `json:"user"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/v1/admin/users", body, &resp); err != nil {
		return nil, err
	}
	return &resp.User, nil
}

// --- Phase 1: Dynamic OpenAI-Compatible Providers & Models ---

type ProviderPreset struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	BaseURL       string   `json:"base_url"`
	APIType       string   `json:"api_type"`
	RequiresKey   bool     `json:"requires_key"`
	AdminOnly     bool     `json:"admin_only,omitempty"`
	Description   string   `json:"description"`
	DefaultModels []string `json:"default_models,omitempty"`
}

type ProviderProbeResp struct {
	OK               bool     `json:"ok"`
	Method           string   `json:"method"`
	LatencyMs        int64    `json:"latency_ms"`
	DiscoveredModels []string `json:"discovered_models"`
	Note             string   `json:"note,omitempty"`
	Error            string   `json:"error,omitempty"`
}

type LLMProviderView struct {
	ProviderID string `json:"provider_id"`
	Scope      string `json:"scope"`
	Slug       string `json:"slug"`
	Name       string `json:"name"`
	Preset     string `json:"preset"`
	BaseURL    string `json:"base_url"`
	APIType    string `json:"api_type"`
	KeyHint    string `json:"key_hint"`
}

type UpsertProviderReq struct {
	Name            string   `json:"name"`
	Slug            string   `json:"slug,omitempty"`
	Preset          string   `json:"preset,omitempty"`
	Scope           string   `json:"scope,omitempty"`
	BaseURL         string   `json:"base_url"`
	APIType         string   `json:"api_type,omitempty"`
	APIKey          string   `json:"api_key,omitempty"`
	ModelIDs        []string `json:"model_ids"`
	SetDefaultModel string   `json:"set_default_model,omitempty"`
	ContextWindow   int      `json:"context_window,omitempty"`
}

func (c *Client) ListProviderPresets(ctx context.Context) ([]ProviderPreset, error) {
	var resp struct {
		Presets []ProviderPreset `json:"presets"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/v1/providers/presets", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Presets, nil
}

func (c *Client) ProbeProvider(ctx context.Context, baseURL, apiKey, apiType, testModel string) (*ProviderProbeResp, error) {
	var resp ProviderProbeResp
	err := c.doJSON(ctx, http.MethodPost, "/v1/providers/probe", map[string]any{
		"base_url":   baseURL,
		"api_key":    apiKey,
		"api_type":   apiType,
		"test_model": testModel,
	}, &resp)
	if err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) ListProviders(ctx context.Context) ([]LLMProviderView, error) {
	var resp struct {
		Providers []LLMProviderView `json:"providers"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/v1/providers", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Providers, nil
}

func (c *Client) UpsertProvider(ctx context.Context, req UpsertProviderReq) (*LLMProviderView, []ModelInfo, error) {
	var resp struct {
		Provider LLMProviderView `json:"provider"`
		Models   []ModelInfo     `json:"models"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/v1/providers", req, &resp); err != nil {
		return nil, nil, err
	}
	return &resp.Provider, resp.Models, nil
}

func (c *Client) DeleteProvider(ctx context.Context, providerID string) error {
	return c.doJSON(ctx, http.MethodDelete, "/v1/providers/"+url.PathEscape(providerID), nil, nil)
}

func (c *Client) SetDefaultModel(ctx context.Context, modelID string) error {
	return c.doJSON(ctx, http.MethodPatch, "/v1/models/default?id="+url.QueryEscape(modelID), nil, nil)
}

func (c *Client) DeleteModel(ctx context.Context, modelID string) error {
	return c.doJSON(ctx, http.MethodDelete, "/v1/models?id="+url.QueryEscape(modelID), nil, nil)
}

// --- Phase 2: Multi-Repo Git Connections & Workspace Bindings ---

type GitConnectionView struct {
	ConnID    string `json:"conn_id"`
	Provider  string `json:"provider"`
	Host      string `json:"host"`
	Username  string `json:"username"`
	Email     string `json:"email,omitempty"`
	TokenHint string `json:"token_hint"`
	Scopes    string `json:"scopes,omitempty"`
}

type RemoteRepoView struct {
	FullName      string `json:"full_name"`
	CloneURL      string `json:"clone_url"`
	DefaultBranch string `json:"default_branch"`
	Private       bool   `json:"private"`
	Description   string `json:"description,omitempty"`
}

type WorkspaceRepoView struct {
	RepoID        string `json:"repo_id"`
	WorkspaceID   string `json:"workspace_id"`
	ConnID        string `json:"conn_id,omitempty"`
	MountDir      string `json:"mount_dir"`
	RepoURL       string `json:"repo_url"`
	Owner         string `json:"owner"`
	Name          string `json:"name"`
	DefaultBranch string `json:"default_branch"`
	ActiveBranch  string `json:"active_branch"`
	IsActive      bool   `json:"is_active"`
}

func (c *Client) ListGitConnections(ctx context.Context) ([]GitConnectionView, error) {
	var resp struct {
		Connections []GitConnectionView `json:"connections"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/v1/git/connections", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Connections, nil
}

func (c *Client) SaveGitConnection(ctx context.Context, provider, host, token string) (*GitConnectionView, error) {
	var resp struct {
		Connection GitConnectionView `json:"connection"`
	}
	err := c.doJSON(ctx, http.MethodPost, "/v1/git/connections", map[string]any{
		"provider": provider,
		"host":     host,
		"token":    token,
	}, &resp)
	if err != nil {
		return nil, err
	}
	return &resp.Connection, nil
}

func (c *Client) DeleteGitConnection(ctx context.Context, connID string) error {
	return c.doJSON(ctx, http.MethodDelete, "/v1/git/connections/"+url.PathEscape(connID), nil, nil)
}

func (c *Client) ListRemoteRepos(ctx context.Context, connID, query string) ([]RemoteRepoView, error) {
	path := "/v1/git/connections/" + url.PathEscape(connID) + "/repos"
	if query != "" {
		path += "?q=" + url.QueryEscape(query)
	}
	var resp struct {
		Repos []RemoteRepoView `json:"repos"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &resp); err != nil {
		return nil, err
	}
	return resp.Repos, nil
}

func (c *Client) ListWorkspaceRepos(ctx context.Context, workspaceID string) ([]WorkspaceRepoView, error) {
	var resp struct {
		Repos []WorkspaceRepoView `json:"repos"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/v1/workspaces/"+url.PathEscape(workspaceID)+"/repos", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Repos, nil
}

func (c *Client) CloneWorkspaceRepo(ctx context.Context, workspaceID, repo, branch, connID string) (*WorkspaceRepoView, error) {
	var resp struct {
		Repo WorkspaceRepoView `json:"repo"`
	}
	err := c.doJSON(ctx, http.MethodPost, "/v1/workspaces/"+url.PathEscape(workspaceID)+"/repo/clone", map[string]any{
		"repo":    repo,
		"branch":  branch,
		"conn_id": connID,
	}, &resp)
	if err != nil {
		return nil, err
	}
	return &resp.Repo, nil
}

func (c *Client) SetActiveWorkspaceRepo(ctx context.Context, workspaceID, repoID string) ([]WorkspaceRepoView, error) {
	var resp struct {
		Repos []WorkspaceRepoView `json:"repos"`
	}
	if err := c.doJSON(ctx, http.MethodPatch, "/v1/workspaces/"+url.PathEscape(workspaceID)+"/repo/"+url.PathEscape(repoID)+"/active", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Repos, nil
}

func (c *Client) DeleteWorkspaceRepo(ctx context.Context, workspaceID, repoID string) error {
	return c.doJSON(ctx, http.MethodDelete, "/v1/workspaces/"+url.PathEscape(workspaceID)+"/repo/"+url.PathEscape(repoID), nil, nil)
}

func (c *Client) PushWorkspaceRepo(ctx context.Context, workspaceID, repoID, branch string, forceDefault bool) (map[string]any, error) {
	var resp map[string]any
	err := c.doJSON(ctx, http.MethodPost, "/v1/workspaces/"+url.PathEscape(workspaceID)+"/repo/push", map[string]any{
		"repo_id":              repoID,
		"branch":               branch,
		"force_default_branch": forceDefault,
	}, &resp)
	return resp, err
}

func (c *Client) CreateWorkspaceRepoPR(ctx context.Context, workspaceID, repoID, title, body, head, base string) (map[string]any, error) {
	var resp map[string]any
	err := c.doJSON(ctx, http.MethodPost, "/v1/workspaces/"+url.PathEscape(workspaceID)+"/repo/pr", map[string]any{
		"repo_id": repoID,
		"title":   title,
		"body":    body,
		"head":    head,
		"base":    base,
	}, &resp)
	return resp, err
}
