package gateway

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/crypto/secretbox"
	"github.com/king-ly01/lyon-core/internal/netguard"
	"github.com/king-ly01/lyon-core/internal/seams"
	"github.com/king-ly01/lyon-core/pkg/redact"
)

var repoNameCleanRe = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

func sanitizeRepoDirComponent(s string) string {
	out := repoNameCleanRe.ReplaceAllString(strings.TrimSpace(s), "-")
	out = strings.Trim(out, ".-")
	if out == "" {
		return "repo"
	}
	return out
}

func gitProviderAPIBase(provider, host string) (base string, allowPrivate bool) {
	envAllow := strings.EqualFold(strings.TrimSpace(os.Getenv("ALLOW_PRIVATE_GIT_ENDPOINTS")), "true")
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "github":
		if override := strings.TrimSpace(os.Getenv("GITHUB_API_BASE_URL")); override != "" && (host == "" || host == "github.com") {
			return strings.TrimRight(override, "/"), true
		}
		if host == "" || host == "github.com" {
			return "https://api.github.com", envAllow
		}
		return "https://" + strings.TrimRight(host, "/") + "/api/v3", envAllow
	case "gitlab":
		if override := strings.TrimSpace(os.Getenv("GITLAB_API_BASE_URL")); override != "" {
			return strings.TrimRight(override, "/"), true
		}
		h := cmp.Or(strings.TrimRight(host, "/"), "gitlab.com")
		return "https://" + h + "/api/v4", envAllow
	case "gitee":
		h := cmp.Or(strings.TrimRight(host, "/"), "gitee.com")
		return "https://" + h + "/api/v5", envAllow
	default:
		return "", envAllow
	}
}

func newGitHTTPClient(allowPrivate bool, timeout time.Duration) *http.Client {
	if allowPrivate {
		return &http.Client{Timeout: timeout}
	}
	return netguard.NewSSRFProtectedClient(timeout, nil)
}

func probeGitToken(ctx context.Context, provider, host, token string) (username, email, scopes string, err error) {
	provider = cmp.Or(strings.ToLower(strings.TrimSpace(provider)), "github")
	apiBase, allowPrivate := gitProviderAPIBase(provider, host)
	if apiBase == "" {
		if strings.TrimSpace(token) == "" {
			return "", "", "", errors.New("token is required")
		}
		return "git", "", "generic", nil
	}
	if !allowPrivate {
		if _, _, err := netguard.ValidatePublicURL(ctx, nil, apiBase); err != nil {
			return "", "", "", err
		}
	}
	client := newGitHTTPClient(allowPrivate, 15*time.Second)
	var req *http.Request
	switch provider {
	case "github":
		req, _ = http.NewRequestWithContext(ctx, http.MethodGet, apiBase+"/user", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("User-Agent", "lyon-core")
	case "gitlab":
		req, _ = http.NewRequestWithContext(ctx, http.MethodGet, apiBase+"/user", nil)
		req.Header.Set("PRIVATE-TOKEN", token)
	case "gitee":
		req, _ = http.NewRequestWithContext(ctx, http.MethodGet, apiBase+"/user?access_token="+url.QueryEscape(token), nil)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", "", "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode >= 400 {
		return "", "", "", fmt.Errorf("%s authentication failed (HTTP %d)", provider, resp.StatusCode)
	}
	var u struct {
		Login    string `json:"login"`
		Username string `json:"username"`
		Email    string `json:"email"`
	}
	_ = json.Unmarshal(body, &u)
	username = cmp.Or(u.Login, u.Username)
	if username == "" {
		return "", "", "", fmt.Errorf("could not read %s username", provider)
	}
	scopes = strings.TrimSpace(resp.Header.Get("X-OAuth-Scopes"))
	return username, u.Email, scopes, nil
}

// POST /v1/git/connections/probe
func (s *PublicServer) handleProbeGitConnection(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Provider string `json:"provider"`
		Host     string `json:"host"`
		Token    string `json:"token"`
	}
	if err := decodeStrictJSON(r, &req, false); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	req.Provider = cmp.Or(strings.ToLower(strings.TrimSpace(req.Provider)), "github")
	req.Host = cmp.Or(strings.ToLower(strings.TrimSpace(req.Host)), defaultGitHost(req.Provider))
	if strings.TrimSpace(req.Token) == "" {
		writeError(w, r, http.StatusBadRequest, "INVALID", "token is required")
		return
	}
	username, email, scopes, err := probeGitToken(r.Context(), req.Provider, req.Host, strings.TrimSpace(req.Token))
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"provider": req.Provider,
		"host":     req.Host,
		"username": username,
		"email":    email,
		"scopes":   scopes,
	})
}

func defaultGitHost(provider string) string {
	switch provider {
	case "gitlab":
		return "gitlab.com"
	case "gitee":
		return "gitee.com"
	default:
		return "github.com"
	}
}

// GET /v1/git/connections & POST /v1/git/connections
func (s *PublicServer) handleGitConnections(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	ps, ok := s.platformStore()
	if !ok {
		writeError(w, r, http.StatusServiceUnavailable, "INTERNAL", "git store unavailable")
		return
	}
	if r.Method == http.MethodGet {
		list, err := ps.ListGitConnections(r.Context(), p.UserID)
		if err != nil {
			mapError(w, r, err)
			return
		}
		if list == nil {
			list = []seams.GitConnection{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"connections": list})
		return
	}
	if err := s.auth.RequireHumanOrigin(p); err != nil {
		mapError(w, r, err)
		return
	}
	var req struct {
		Provider string `json:"provider"`
		Host     string `json:"host"`
		Username string `json:"username"`
		Email    string `json:"email"`
		Token    string `json:"token"`
		SkipTest bool   `json:"skip_test"`
	}
	if err := decodeStrictJSON(r, &req, false); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	req.Provider = cmp.Or(strings.ToLower(strings.TrimSpace(req.Provider)), "github")
	req.Host = cmp.Or(strings.ToLower(strings.TrimSpace(req.Host)), defaultGitHost(req.Provider))
	tok := strings.TrimSpace(req.Token)
	if tok == "" {
		writeError(w, r, http.StatusBadRequest, "INVALID", "token is required")
		return
	}
	scopes := ""
	if !req.SkipTest && req.Provider != "generic" {
		uname, email, sc, err := probeGitToken(r.Context(), req.Provider, req.Host, tok)
		if err != nil {
			writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
			return
		}
		req.Username = cmp.Or(req.Username, uname)
		req.Email = cmp.Or(req.Email, email)
		scopes = sc
	}
	encTok, err := s.secretBox.Encrypt(tok)
	if err != nil {
		mapError(w, r, err)
		return
	}
	saved, err := ps.UpsertGitConnection(r.Context(), seams.GitConnection{
		UserID:    p.UserID,
		Provider:  req.Provider,
		Host:      req.Host,
		Username:  cmp.Or(strings.TrimSpace(req.Username), "git"),
		Email:     strings.TrimSpace(req.Email),
		TokenEnc:  encTok,
		TokenHint: secretbox.MaskSecret(tok),
		Scopes:    scopes,
	})
	if err != nil {
		mapError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"connection": saved})
}

// DELETE /v1/git/connections/{cid}
func (s *PublicServer) handleDeleteGitConnection(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	if err := s.auth.RequireHumanOrigin(p); err != nil {
		mapError(w, r, err)
		return
	}
	ps, ok := s.platformStore()
	if !ok {
		writeError(w, r, http.StatusServiceUnavailable, "INTERNAL", "git store unavailable")
		return
	}
	if err := ps.DeleteGitConnection(r.Context(), p.UserID, r.PathValue("cid")); err != nil {
		mapError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// GET /v1/git/connections/{cid}/repos?q=...
func (s *PublicServer) handleListRemoteRepos(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	ps, ok := s.platformStore()
	if !ok {
		writeError(w, r, http.StatusServiceUnavailable, "INTERNAL", "git store unavailable")
		return
	}
	conn, err := ps.GetGitConnection(r.Context(), p.UserID, r.PathValue("cid"))
	if err != nil {
		mapError(w, r, err)
		return
	}
	tok, err := s.secretBox.Decrypt(conn.TokenEnc)
	if err != nil {
		mapError(w, r, err)
		return
	}
	query := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	apiBase, allowPrivate := gitProviderAPIBase(conn.Provider, conn.Host)
	client := newGitHTTPClient(allowPrivate, 15*time.Second)

	type remoteRepo struct {
		FullName      string `json:"full_name"`
		CloneURL      string `json:"clone_url"`
		DefaultBranch string `json:"default_branch"`
		Private       bool   `json:"private"`
		Description   string `json:"description,omitempty"`
	}
	var out []remoteRepo
	switch conn.Provider {
	case "github":
		req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, apiBase+"/user/repos?per_page=50&sort=updated", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("User-Agent", "lyon-core")
		resp, err := client.Do(req)
		if err != nil {
			writeError(w, r, http.StatusBadGateway, "UPSTREAM_ERROR", err.Error())
			return
		}
		defer resp.Body.Close()
		var ghList []struct {
			FullName      string `json:"full_name"`
			CloneURL      string `json:"clone_url"`
			DefaultBranch string `json:"default_branch"`
			Private       bool   `json:"private"`
			Description   string `json:"description"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&ghList)
		for _, item := range ghList {
			if query != "" && !strings.Contains(strings.ToLower(item.FullName+" "+item.Description), query) {
				continue
			}
			out = append(out, remoteRepo{
				FullName:      item.FullName,
				CloneURL:      item.CloneURL,
				DefaultBranch: cmp.Or(item.DefaultBranch, "main"),
				Private:       item.Private,
				Description:   item.Description,
			})
		}
	case "gitlab":
		req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, apiBase+"/projects?membership=true&per_page=50&order_by=last_activity_at", nil)
		req.Header.Set("PRIVATE-TOKEN", tok)
		resp, err := client.Do(req)
		if err != nil {
			writeError(w, r, http.StatusBadGateway, "UPSTREAM_ERROR", err.Error())
			return
		}
		defer resp.Body.Close()
		var glList []struct {
			PathWithNamespace string `json:"path_with_namespace"`
			HTTPURLToRepo     string `json:"http_url_to_repo"`
			DefaultBranch     string `json:"default_branch"`
			Visibility        string `json:"visibility"`
			Description       string `json:"description"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&glList)
		for _, item := range glList {
			if query != "" && !strings.Contains(strings.ToLower(item.PathWithNamespace+" "+item.Description), query) {
				continue
			}
			out = append(out, remoteRepo{
				FullName:      item.PathWithNamespace,
				CloneURL:      item.HTTPURLToRepo,
				DefaultBranch: cmp.Or(item.DefaultBranch, "main"),
				Private:       item.Visibility != "public",
				Description:   item.Description,
			})
		}
	}
	if out == nil {
		out = []remoteRepo{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"repos": out})
}

func parseRepoURL(raw, defaultHost string) (cleanURL, owner, name, host string, err error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", "", "", errors.New("repo is required")
	}
	if !strings.Contains(s, "://") {
		// Allow "owner/repo" shorthand
		parts := strings.Split(strings.Trim(s, "/"), "/")
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			return "", "", "", "", errors.New("repo must be owner/name or https:// URL")
		}
		host = cmp.Or(defaultHost, "github.com")
		owner = parts[0]
		name = strings.TrimSuffix(parts[1], ".git")
		return fmt.Sprintf("https://%s/%s/%s.git", host, owner, name), owner, name, host, nil
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return "", "", "", "", errors.New("only http(s) repository URLs are supported")
	}
	if u.User != nil {
		return "", "", "", "", errors.New("credentials must NOT be embedded in repo_url; use /v1/git/connections instead")
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 2 {
		return "", "", "", "", errors.New("invalid repository path")
	}
	owner = parts[len(parts)-2]
	name = strings.TrimSuffix(parts[len(parts)-1], ".git")
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), owner, name, strings.ToLower(u.Hostname()), nil
}

func buildEphemeralGitEnv(provider, username, token string) map[string]string {
	env := map[string]string{
		"GIT_TERMINAL_PROMPT": "0",
	}
	if strings.TrimSpace(token) == "" {
		return env
	}
	user := cmp.Or(strings.TrimSpace(username), "x-access-token")
	if provider == "github" {
		user = "x-access-token"
	} else if provider == "gitlab" {
		user = "oauth2"
	}
	b64 := base64.StdEncoding.EncodeToString([]byte(user + ":" + token))
	env["GIT_CONFIG_COUNT"] = "1"
	env["GIT_CONFIG_KEY_0"] = "http.extraHeader"
	env["GIT_CONFIG_VALUE_0"] = "AUTHORIZATION: basic " + b64
	return env
}

// applyWorkspaceRepoWriteFence enforces OS-level read-only permissions (chmod -R a-w) on all inactive repos
// so even bash shell_exec commands cannot accidentally modify another mounted repository.
func (s *PublicServer) applyWorkspaceRepoWriteFence(ctx context.Context, wid string, repos []seams.WorkspaceRepo) {
	if s.execHost == nil || len(repos) <= 1 {
		return
	}
	for _, r := range repos {
		if r.MountDir == "" || r.MountDir == "." {
			continue
		}
		mode := "a-w"
		if r.IsActive {
			mode = "u+w"
		}
		_, _ = s.execHost.Call(ctx, wid, &handsv1.HostFrame{
			Priority:    handsv1.PriorityNormal,
			WorkspaceID: wid,
			Exec: &handsv1.ExecRequest{
				Op:         handsv1.ExecOpRun,
				Argv:       []string{"chmod", "-R", mode, r.MountDir},
				TimeoutSec: 20,
			},
		})
	}
}

// GET /v1/workspaces/{wid}/repos
func (s *PublicServer) handleListWorkspaceRepos(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	wid := r.PathValue("wid")
	if _, err := s.repo.GetWorkspace(r.Context(), p.UserID, wid); err != nil {
		mapError(w, r, err)
		return
	}
	ps, ok := s.platformStore()
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{"repos": []seams.WorkspaceRepo{}})
		return
	}
	repos, err := ps.ListWorkspaceRepos(r.Context(), p.UserID, wid)
	if err != nil {
		mapError(w, r, err)
		return
	}
	if repos == nil {
		repos = []seams.WorkspaceRepo{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"repos": repos})
}

// POST /v1/workspaces/{wid}/repo/clone
func (s *PublicServer) handleCloneWorkspaceRepo(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	if err := s.auth.RequireHumanOrigin(p); err != nil {
		mapError(w, r, err)
		return
	}
	wid := r.PathValue("wid")
	ws, err := s.repo.GetWorkspace(r.Context(), p.UserID, wid)
	if err != nil {
		mapError(w, r, err)
		return
	}
	ps, ok := s.platformStore()
	if !ok {
		writeError(w, r, http.StatusServiceUnavailable, "INTERNAL", "repo store unavailable")
		return
	}
	var req struct {
		Repo     string `json:"repo"` // "owner/repo" or "https://..."
		Branch   string `json:"branch"`
		ConnID   string `json:"conn_id"`
		MountDir string `json:"mount_dir"`
	}
	if err := decodeStrictJSON(r, &req, false); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}

	var conn *seams.GitConnection
	if strings.TrimSpace(req.ConnID) != "" {
		c, err := ps.GetGitConnection(r.Context(), p.UserID, req.ConnID)
		if err != nil {
			mapError(w, r, err)
			return
		}
		conn = c
	} else if conns, err := ps.ListGitConnections(r.Context(), p.UserID); err == nil && len(conns) > 0 {
		// Auto-match connection by host
		c := conns[0]
		conn = &c
	}

	defaultHost := "github.com"
	if conn != nil && conn.Host != "" {
		defaultHost = conn.Host
	}
	cleanURL, owner, name, host, err := parseRepoURL(req.Repo, defaultHost)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	// If auto-selected connection host doesn't match repo host, try finding a matching connection
	if conn != nil && conn.Host != host {
		conn = nil
		if conns, err := ps.ListGitConnections(r.Context(), p.UserID); err == nil {
			for _, c := range conns {
				if strings.EqualFold(c.Host, host) {
					cc := c
					conn = &cc
					break
				}
			}
		}
	}

	mountDir := strings.TrimSpace(req.MountDir)
	if mountDir == "" {
		mountDir = "repos/" + sanitizeRepoDirComponent(owner) + "--" + sanitizeRepoDirComponent(name)
	}
	if strings.Contains(mountDir, "..") || strings.HasPrefix(mountDir, "/") {
		writeError(w, r, http.StatusBadRequest, "INVALID", "mount_dir must be a safe relative path")
		return
	}

	var tokenPlain, provider, gitUser, gitEmail string
	if conn != nil {
		provider = conn.Provider
		gitUser = conn.Username
		gitEmail = conn.Email
		if conn.TokenEnc != "" && s.secretBox != nil {
			tokenPlain, _ = s.secretBox.Decrypt(conn.TokenEnc)
		}
	}
	if gitUser == "" || gitEmail == "" {
		if u, err := ps.GetUserByID(r.Context(), p.UserID); err == nil && u != nil {
			gitUser = cmp.Or(gitUser, u.DisplayName, u.Username)
			gitEmail = cmp.Or(gitEmail, u.Email, u.Username+"@lyon.local")
		}
	}

	branch := strings.TrimSpace(req.Branch)
	if s.execHost != nil && ws.ExecutionKind == "CLOUD" {
		gitEnv := buildEphemeralGitEnv(provider, gitUser, tokenPlain)
		cloneArgv := []string{"git", "clone", "--depth", "50"}
		if branch != "" {
			cloneArgv = append(cloneArgv, "--branch", branch)
		}
		cloneArgv = append(cloneArgv, cleanURL, mountDir)

		// Ensure parent dir exists and clone (or fetch if already present)
		_, _ = s.execHost.Call(r.Context(), wid, &handsv1.HostFrame{
			Priority:    handsv1.PriorityNormal,
			WorkspaceID: wid,
			Exec: &handsv1.ExecRequest{
				Op:         handsv1.ExecOpRun,
				Argv:       []string{"mkdir", "-p", "repos"},
				TimeoutSec: 15,
			},
		})
		res, err := s.execHost.Call(r.Context(), wid, &handsv1.HostFrame{
			Priority:    handsv1.PriorityNormal,
			WorkspaceID: wid,
			Exec: &handsv1.ExecRequest{
				Op:         handsv1.ExecOpRun,
				Argv:       cloneArgv,
				EnvExtra:   gitEnv,
				TimeoutSec: 120,
			},
		})
		if err != nil {
			mapError(w, r, err)
			return
		}
		if res.ExitCode != 0 {
			safeMsg := redact.Text(cmp.Or(res.ErrorMessage, string(res.PayloadJSON)))
			writeError(w, r, http.StatusBadGateway, "UPSTREAM_ERROR", "git clone failed: "+safeMsg)
			return
		}
		// Set repo-local commit author so commits never fail with "Author identity unknown"
		if gitUser != "" {
			_, _ = s.execHost.Call(r.Context(), wid, &handsv1.HostFrame{
				Priority:    handsv1.PriorityNormal,
				WorkspaceID: wid,
				Exec: &handsv1.ExecRequest{
					Op:         handsv1.ExecOpRun,
					CwdRel:     mountDir,
					Argv:       []string{"git", "config", "user.name", gitUser},
					TimeoutSec: 10,
				},
			})
		}
		if gitEmail != "" {
			_, _ = s.execHost.Call(r.Context(), wid, &handsv1.HostFrame{
				Priority:    handsv1.PriorityNormal,
				WorkspaceID: wid,
				Exec: &handsv1.ExecRequest{
					Op:         handsv1.ExecOpRun,
					CwdRel:     mountDir,
					Argv:       []string{"git", "config", "user.email", gitEmail},
					TimeoutSec: 10,
				},
			})
		}
	}

	now := time.Now().UTC()
	connID := ""
	if conn != nil {
		connID = conn.ConnID
	}
	saved, err := ps.UpsertWorkspaceRepo(r.Context(), seams.WorkspaceRepo{
		WorkspaceID:   wid,
		UserID:        p.UserID,
		ConnID:        connID,
		MountDir:      mountDir,
		RepoURL:       cleanURL,
		Owner:         owner,
		Name:          name,
		DefaultBranch: cmp.Or(branch, "main"),
		ActiveBranch:  cmp.Or(branch, "main"),
		IsActive:      true,
		LastSyncedAt:  &now,
	})
	if err != nil {
		mapError(w, r, err)
		return
	}

	if allRepos, err := ps.ListWorkspaceRepos(r.Context(), p.UserID, wid); err == nil {
		s.applyWorkspaceRepoWriteFence(r.Context(), wid, allRepos)
	}
	writeJSON(w, http.StatusCreated, map[string]any{"repo": saved})
}

// PATCH /v1/workspaces/{wid}/repo/{rid}/active
func (s *PublicServer) handleSetActiveWorkspaceRepo(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	if err := s.auth.RequireHumanOrigin(p); err != nil {
		mapError(w, r, err)
		return
	}
	wid := r.PathValue("wid")
	rid := r.PathValue("rid")
	if _, err := s.repo.GetWorkspace(r.Context(), p.UserID, wid); err != nil {
		mapError(w, r, err)
		return
	}
	ps, ok := s.platformStore()
	if !ok {
		writeError(w, r, http.StatusServiceUnavailable, "INTERNAL", "repo store unavailable")
		return
	}
	if err := ps.SetActiveWorkspaceRepo(r.Context(), p.UserID, wid, rid); err != nil {
		mapError(w, r, err)
		return
	}
	repos, err := ps.ListWorkspaceRepos(r.Context(), p.UserID, wid)
	if err == nil {
		s.applyWorkspaceRepoWriteFence(r.Context(), wid, repos)
	}
	writeJSON(w, http.StatusOK, map[string]any{"repos": repos})
}

// DELETE /v1/workspaces/{wid}/repo/{rid}
func (s *PublicServer) handleDeleteWorkspaceRepo(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	if err := s.auth.RequireHumanOrigin(p); err != nil {
		mapError(w, r, err)
		return
	}
	wid := r.PathValue("wid")
	rid := r.PathValue("rid")
	if _, err := s.repo.GetWorkspace(r.Context(), p.UserID, wid); err != nil {
		mapError(w, r, err)
		return
	}
	ps, ok := s.platformStore()
	if !ok {
		writeError(w, r, http.StatusServiceUnavailable, "INTERNAL", "repo store unavailable")
		return
	}
	if err := ps.DeleteWorkspaceRepo(r.Context(), p.UserID, wid, rid); err != nil {
		mapError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// POST /v1/workspaces/{wid}/repo/push — enforces default-branch protection & ephemeral zero-trace credentials
func (s *PublicServer) handlePushWorkspaceRepo(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	if err := s.auth.RequireHumanOrigin(p); err != nil {
		mapError(w, r, err)
		return
	}
	wid := r.PathValue("wid")
	if _, err := s.repo.GetWorkspace(r.Context(), p.UserID, wid); err != nil {
		mapError(w, r, err)
		return
	}
	ps, ok := s.platformStore()
	if !ok {
		writeError(w, r, http.StatusServiceUnavailable, "INTERNAL", "repo store unavailable")
		return
	}
	var req struct {
		RepoID             string `json:"repo_id"`
		Branch             string `json:"branch"`
		ForceDefaultBranch bool   `json:"force_default_branch"`
	}
	_ = decodeStrictJSON(r, &req, true)

	repos, err := ps.ListWorkspaceRepos(r.Context(), p.UserID, wid)
	if err != nil || len(repos) == 0 {
		writeError(w, r, http.StatusNotFound, "NOT_FOUND", "no repository mounted in this workspace")
		return
	}
	target := repos[0]
	for _, rp := range repos {
		if req.RepoID != "" && (rp.RepoID == req.RepoID || rp.Name == req.RepoID) {
			target = rp
			break
		}
		if req.RepoID == "" && rp.IsActive {
			target = rp
			break
		}
	}
	branch := cmp.Or(strings.TrimSpace(req.Branch), target.ActiveBranch, target.DefaultBranch)
	if !req.ForceDefaultBranch && (branch == "main" || branch == "master" || branch == target.DefaultBranch) {
		writeError(w, r, http.StatusConflict, "DEFAULT_BRANCH_PROTECTED",
			fmt.Sprintf("direct push to default branch %q is blocked; specify a working branch (e.g. lyon/work) or pass force_default_branch=true", branch))
		return
	}
	if s.execHost == nil {
		writeError(w, r, http.StatusServiceUnavailable, "WORKSPACE_OFFLINE", "workspace offline")
		return
	}

	var tokenPlain, provider, gitUser string
	if target.ConnID != "" {
		if conn, err := ps.GetGitConnection(r.Context(), p.UserID, target.ConnID); err == nil && conn != nil {
			provider = conn.Provider
			gitUser = conn.Username
			tokenPlain, _ = s.secretBox.Decrypt(conn.TokenEnc)
		}
	}
	gitEnv := buildEphemeralGitEnv(provider, gitUser, tokenPlain)
	res, err := s.execHost.Call(r.Context(), wid, &handsv1.HostFrame{
		Priority:    handsv1.PriorityNormal,
		WorkspaceID: wid,
		Exec: &handsv1.ExecRequest{
			Op:         handsv1.ExecOpRun,
			CwdRel:     target.MountDir,
			Argv:       []string{"git", "push", "-u", "origin", "HEAD:" + branch},
			EnvExtra:   gitEnv,
			TimeoutSec: 90,
		},
	})
	if err != nil {
		mapError(w, r, err)
		return
	}
	if res.ExitCode != 0 {
		safeMsg := redact.Text(cmp.Or(res.ErrorMessage, string(res.PayloadJSON)))
		writeError(w, r, http.StatusBadGateway, "UPSTREAM_ERROR", "git push failed: "+safeMsg)
		return
	}
	target.ActiveBranch = branch
	now := time.Now().UTC()
	target.LastSyncedAt = &now
	_, _ = ps.UpsertWorkspaceRepo(r.Context(), target)
	writeJSON(w, http.StatusOK, map[string]any{
		"repo_id": target.RepoID,
		"repo":    target.Owner + "/" + target.Name,
		"branch":  branch,
		"pushed":  true,
	})
}

// POST /v1/workspaces/{wid}/repo/pr — creates PR directly via Control Plane Git API (Brain/Sandbox never touch token)
func (s *PublicServer) handleCreateWorkspaceRepoPR(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	if err := s.auth.RequireHumanOrigin(p); err != nil {
		mapError(w, r, err)
		return
	}
	wid := r.PathValue("wid")
	if _, err := s.repo.GetWorkspace(r.Context(), p.UserID, wid); err != nil {
		mapError(w, r, err)
		return
	}
	ps, ok := s.platformStore()
	if !ok {
		writeError(w, r, http.StatusServiceUnavailable, "INTERNAL", "repo store unavailable")
		return
	}
	var req struct {
		RepoID string `json:"repo_id"`
		Title  string `json:"title"`
		Body   string `json:"body"`
		Head   string `json:"head"`
		Base   string `json:"base"`
	}
	if err := decodeStrictJSON(r, &req, false); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID", err.Error())
		return
	}
	if strings.TrimSpace(req.Title) == "" {
		writeError(w, r, http.StatusBadRequest, "INVALID", "title is required")
		return
	}
	repos, err := ps.ListWorkspaceRepos(r.Context(), p.UserID, wid)
	if err != nil || len(repos) == 0 {
		writeError(w, r, http.StatusNotFound, "NOT_FOUND", "no repository mounted in this workspace")
		return
	}
	target := repos[0]
	for _, rp := range repos {
		if req.RepoID != "" && (rp.RepoID == req.RepoID || rp.Name == req.RepoID) {
			target = rp
			break
		}
		if req.RepoID == "" && rp.IsActive {
			target = rp
			break
		}
	}
	if target.ConnID == "" {
		writeError(w, r, http.StatusBadRequest, "INVALID", "repository has no linked git connection; run /repo connect first")
		return
	}
	conn, err := ps.GetGitConnection(r.Context(), p.UserID, target.ConnID)
	if err != nil {
		mapError(w, r, err)
		return
	}
	tok, err := s.secretBox.Decrypt(conn.TokenEnc)
	if err != nil {
		mapError(w, r, err)
		return
	}
	head := cmp.Or(strings.TrimSpace(req.Head), target.ActiveBranch)
	base := cmp.Or(strings.TrimSpace(req.Base), target.DefaultBranch, "main")
	if head == "" || head == base {
		writeError(w, r, http.StatusBadRequest, "INVALID", "head branch must differ from base branch")
		return
	}

	apiBase, allowPrivate := gitProviderAPIBase(conn.Provider, conn.Host)
	client := newGitHTTPClient(allowPrivate, 20*time.Second)
	switch conn.Provider {
	case "github":
		payload, _ := json.Marshal(map[string]any{
			"title": req.Title,
			"body":  req.Body,
			"head":  head,
			"base":  base,
		})
		prURL := fmt.Sprintf("%s/repos/%s/%s/pulls", apiBase, url.PathEscape(target.Owner), url.PathEscape(target.Name))
		hReq, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, prURL, bytes.NewReader(payload))
		hReq.Header.Set("Authorization", "Bearer "+tok)
		hReq.Header.Set("Accept", "application/vnd.github+json")
		hReq.Header.Set("Content-Type", "application/json")
		hReq.Header.Set("User-Agent", "lyon-core")
		resp, err := client.Do(hReq)
		if err != nil {
			writeError(w, r, http.StatusBadGateway, "UPSTREAM_ERROR", err.Error())
			return
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 128<<10))
		if resp.StatusCode >= 400 {
			writeError(w, r, http.StatusBadGateway, "UPSTREAM_ERROR", fmt.Sprintf("GitHub PR error (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw))))
			return
		}
		var pr struct {
			Number  int    `json:"number"`
			HTMLURL string `json:"html_url"`
			State   string `json:"state"`
		}
		_ = json.Unmarshal(raw, &pr)
		writeJSON(w, http.StatusCreated, map[string]any{
			"number": pr.Number,
			"url":    pr.HTMLURL,
			"state":  pr.State,
			"repo":   target.Owner + "/" + target.Name,
			"head":   head,
			"base":   base,
		})
	case "gitlab":
		payload, _ := json.Marshal(map[string]any{
			"title":         req.Title,
			"description":   req.Body,
			"source_branch": head,
			"target_branch": base,
		})
		proj := url.PathEscape(target.Owner + "/" + target.Name)
		mrURL := fmt.Sprintf("%s/projects/%s/merge_requests", apiBase, proj)
		hReq, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, mrURL, bytes.NewReader(payload))
		hReq.Header.Set("PRIVATE-TOKEN", tok)
		hReq.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(hReq)
		if err != nil {
			writeError(w, r, http.StatusBadGateway, "UPSTREAM_ERROR", err.Error())
			return
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 128<<10))
		if resp.StatusCode >= 400 {
			writeError(w, r, http.StatusBadGateway, "UPSTREAM_ERROR", fmt.Sprintf("GitLab MR error (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw))))
			return
		}
		var mr struct {
			IID    int    `json:"iid"`
			WebURL string `json:"web_url"`
			State  string `json:"state"`
		}
		_ = json.Unmarshal(raw, &mr)
		writeJSON(w, http.StatusCreated, map[string]any{
			"number": mr.IID,
			"url":    mr.WebURL,
			"state":  mr.State,
			"repo":   target.Owner + "/" + target.Name,
			"head":   head,
			"base":   base,
		})
	default:
		writeError(w, r, http.StatusNotImplemented, "UNAVAILABLE", "PR creation is supported for github and gitlab connections")
	}
}
