package cli

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	xterm "github.com/charmbracelet/x/term"
	"github.com/king-ly01/lyon-harness/internal/tui"
)

type cliAuthGateBackend struct {
	client *Client
}

func (b *cliAuthGateBackend) RuntimeURL() string { return b.client.BaseURL }
func (b *cliAuthGateBackend) Version() string    { return Version }

func (b *cliAuthGateBackend) Methods(ctx context.Context) ([]tui.AuthMethodOption, error) {
	resp, err := b.client.AuthMethods(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]tui.AuthMethodOption, 0, len(resp.Methods))
	for _, m := range resp.Methods {
		if m.Enabled {
			out = append(out, tui.AuthMethodOption{ID: m.ID, Label: m.Label, Flow: m.Flow})
		}
	}
	return out, nil
}

func (b *cliAuthGateBackend) LoginPassword(ctx context.Context, username, password string) (tui.AuthResult, error) {
	resp, err := b.client.AuthLogin(ctx, username, password)
	if err != nil {
		return tui.AuthResult{}, err
	}
	return tui.AuthResult{Token: resp.Token, UserID: resp.User.UserID, Username: resp.User.Username, Role: resp.User.Role}, nil
}

func (b *cliAuthGateBackend) RegisterPassword(ctx context.Context, username, password, email string) (tui.AuthResult, error) {
	resp, err := b.client.AuthRegister(ctx, username, password, email, "")
	if err != nil {
		return tui.AuthResult{}, err
	}
	return tui.AuthResult{Token: resp.Token, UserID: resp.User.UserID, Username: resp.User.Username, Role: resp.User.Role}, nil
}

func (b *cliAuthGateBackend) StartGitHubDevice(ctx context.Context) (string, string, string, int, error) {
	resp, err := b.client.AuthGitHubStart(ctx)
	if err != nil {
		return "", "", "", 0, err
	}
	return resp.DeviceCode, resp.UserCode, resp.VerificationURI, resp.Interval, nil
}

func (b *cliAuthGateBackend) PollGitHubDevice(ctx context.Context, deviceCode string) (bool, tui.AuthResult, error) {
	resp, err := b.client.AuthGitHubPoll(ctx, deviceCode)
	if err != nil {
		return false, tui.AuthResult{}, err
	}
	if resp.Status != "completed" {
		return false, tui.AuthResult{}, nil
	}
	return true, tui.AuthResult{Token: resp.Token, UserID: resp.User.UserID, Username: resp.User.Username, Role: resp.User.Role}, nil
}

func (b *cliAuthGateBackend) StartOAuth(ctx context.Context, provider string) (string, string, error) {
	resp, err := b.client.AuthOAuthStart(ctx, provider)
	if err != nil {
		return "", "", err
	}
	return resp.State, resp.AuthURL, nil
}

func (b *cliAuthGateBackend) PollOAuth(ctx context.Context, state string) (bool, tui.AuthResult, error) {
	resp, err := b.client.AuthOAuthPoll(ctx, state)
	if err != nil {
		return false, tui.AuthResult{}, err
	}
	if resp.Status != "completed" {
		return false, tui.AuthResult{}, nil
	}
	return true, tui.AuthResult{Token: resp.Token, UserID: resp.User.UserID, Username: resp.User.Username, Role: resp.User.Role}, nil
}

// stopLocalDaemonForAccountChange terminates all lingering background ws-daemon processes
// across all working directories when the user signs out or switches accounts.
func stopLocalDaemonForAccountChange() {
	StopAllLocalDaemons()
}

// persistAuthenticatedToken updates ONLY user_api_key in the on-disk config file
// (loaded via LoadDiskConfig so transient CLI flags or env vars are NEVER persisted).
func persistAuthenticatedToken(cfgPath string, cfg *Config, client *Client, token string) error {
	diskCfg, err := LoadDiskConfig(cfgPath)
	if err != nil {
		return err
	}
	if strings.TrimSpace(diskCfg.UserAPIKey) != "" && diskCfg.UserAPIKey != token {
		stopLocalDaemonForAccountChange()
	} else if cfg != nil && strings.TrimSpace(cfg.UserAPIKey) != "" && cfg.UserAPIKey != token {
		stopLocalDaemonForAccountChange()
	}
	diskCfg.UserAPIKey = token
	if cfg != nil {
		cfg.UserAPIKey = token
	}
	if client != nil {
		client.UserAPIKey = token
	}
	return SaveConfig(cfgPath, diskCfg)
}

func isUnauthorizedErr(err error) bool {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.StatusCode == 401 || apiErr.Code == "UNAUTHORIZED"
	}
	return false
}

func requireAuthHint(cfg Config) error {
	if strings.TrimSpace(cfg.UserAPIKey) == "" {
		return fmt.Errorf("请先运行 lyonbruv login（或通过 --api-key / LYONBRUV_API_KEY 提供令牌）")
	}
	return nil
}

// ensureInteractiveAuth verifies the caller's token before launching a session;
// if missing or expired on an interactive TTY, opens the iconic LYON TUI Login Gate seamlessly.
func ensureInteractiveAuth(ctx context.Context, client *Client, cfg *Config, gf globalFlags, fullScreen bool) error {
	if strings.TrimSpace(cfg.UserAPIKey) != "" {
		checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_, err := client.AuthMe(checkCtx)
		cancel()
		if err == nil || !isUnauthorizedErr(err) {
			return nil
		}
	}
	if !fullScreen || gf.inline {
		return fmt.Errorf("未登录或登录已过期，请先运行 'lyonbruv login'（或使用 --api-key / LYONBRUV_API_KEY）")
	}
	res, err := tui.RunAuthGate(ctx, &cliAuthGateBackend{client: client})
	if err != nil {
		return err
	}
	return persistAuthenticatedToken(gf.configPath, cfg, client, res.Token)
}

func readPasswordPrompt(out io.Writer, prompt string) (string, error) {
	_, _ = fmt.Fprint(out, prompt)
	fd := os.Stdin.Fd()
	if xterm.IsTerminal(fd) {
		b, err := xterm.ReadPassword(fd)
		_, _ = fmt.Fprintln(out)
		if err != nil {
			return "", err
		}
		return string(b), nil
	}
	r := bufio.NewReader(os.Stdin)
	line, err := r.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func ensureAuthMethodEnabled(ctx context.Context, client *Client, methodID string) error {
	resp, err := client.AuthMethods(ctx)
	if err != nil {
		return fmt.Errorf("query auth methods: %w", err)
	}
	var enabled []string
	for _, m := range resp.Methods {
		if m.Enabled {
			enabled = append(enabled, m.ID)
			if strings.EqualFold(m.ID, methodID) {
				return nil
			}
		}
	}
	if len(enabled) == 0 {
		return fmt.Errorf("auth method %q is not enabled on %s", methodID, client.BaseURL)
	}
	return fmt.Errorf("auth method %q is not enabled on %s (enabled: %s)", methodID, client.BaseURL, strings.Join(enabled, ", "))
}

func cmdLogin(ctx context.Context, client *Client, cfg Config, gf globalFlags, args []string, out io.Writer) error {
	const loginUsage = `Usage: lyonbruv login [--username <name>] [--password <pass>] [--token <key>] [--json]

Options:
  --username string   Account username
  --password string   Account password (prefer interactive prompt)
  --token string      Authenticate directly with an existing bearer token (CI/scripting)
  --json              Output user profile as JSON`

	fs := newFlagSet("login")
	username := fs.String("username", "", "Username")
	password := fs.String("password", "", "Password (prefer interactive prompt)")
	token := fs.String("token", "", "Authenticate directly with an existing bearer token (CI/scripting)")
	useGitHub := fs.Bool("github", false, "")
	useGoogle := fs.Bool("google", false, "")
	useOIDC := fs.Bool("oidc", false, "")
	if help, err := parseSubFlags(fs, args, map[string]bool{"github": true, "google": true, "oidc": true}, &gf, loginUsage, out); help || err != nil {
		return err
	}

	if strings.TrimSpace(*token) != "" {
		client.UserAPIKey = strings.TrimSpace(*token)
		me, err := client.AuthMe(ctx)
		if err != nil {
			return fmt.Errorf("token invalid: %w", err)
		}
		if err := persistAuthenticatedToken(gf.configPath, &cfg, client, client.UserAPIKey); err != nil {
			return err
		}
		if gf.jsonOut {
			return writeJSON(out, me)
		}
		_, _ = fmt.Fprintf(out, "Logged in as @%s (%s · role=%s)\n", me.Username, me.UserID, me.Role)
		return nil
	}

	if *useGitHub {
		if err := ensureAuthMethodEnabled(ctx, client, "github"); err != nil {
			return err
		}
		start, err := client.AuthGitHubStart(ctx)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(out, "Open: %s\nCode: %s\nWaiting for browser authorization...\n", start.VerificationURI, start.UserCode)
		iv := time.Duration(max(3, start.Interval)) * time.Second
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(iv):
			}
			poll, err := client.AuthGitHubPoll(ctx, start.DeviceCode)
			if err != nil {
				return err
			}
			if poll.Status == "completed" {
				if err := persistAuthenticatedToken(gf.configPath, &cfg, client, poll.Token); err != nil {
					return err
				}
				if gf.jsonOut {
					return writeJSON(out, poll.User)
				}
				_, _ = fmt.Fprintf(out, "Logged in via GitHub as @%s (%s)\n", poll.User.Username, poll.User.UserID)
				return nil
			}
		}
	}

	if *useGoogle || *useOIDC {
		prov := "google"
		if *useOIDC {
			prov = "oidc"
		}
		if err := ensureAuthMethodEnabled(ctx, client, prov); err != nil {
			return err
		}
		start, err := client.AuthOAuthStart(ctx, prov)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(out, "Open in browser:\n  %s\nWaiting for browser callback...\n", start.AuthURL)
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(2 * time.Second):
			}
			poll, err := client.AuthOAuthPoll(ctx, start.State)
			if err != nil {
				return err
			}
			if poll.Status == "completed" {
				if err := persistAuthenticatedToken(gf.configPath, &cfg, client, poll.Token); err != nil {
					return err
				}
				if gf.jsonOut {
					return writeJSON(out, poll.User)
				}
				_, _ = fmt.Fprintf(out, "Logged in via %s as @%s (%s)\n", prov, poll.User.Username, poll.User.UserID)
				return nil
			}
		}
	}

	// Interactive TUI gate if no username specified and stdout is a terminal
	if *username == "" && *password == "" && xterm.IsTerminal(os.Stdin.Fd()) && xterm.IsTerminal(os.Stdout.Fd()) {
		res, err := tui.RunAuthGate(ctx, &cliAuthGateBackend{client: client})
		if err != nil {
			return err
		}
		if err := persistAuthenticatedToken(gf.configPath, &cfg, client, res.Token); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(out, "Logged in as @%s (%s · role=%s)\n", res.Username, res.UserID, res.Role)
		return nil
	}

	u := strings.TrimSpace(*username)
	if u == "" {
		_, _ = fmt.Fprint(out, "Username: ")
		r := bufio.NewReader(os.Stdin)
		line, _ := r.ReadString('\n')
		u = strings.TrimSpace(line)
	}
	pw := *password
	if pw == "" {
		var err error
		pw, err = readPasswordPrompt(out, "Password: ")
		if err != nil {
			return err
		}
	}
	resp, err := client.AuthLogin(ctx, u, pw)
	if err != nil {
		return err
	}
	if err := persistAuthenticatedToken(gf.configPath, &cfg, client, resp.Token); err != nil {
		return err
	}
	if gf.jsonOut {
		return writeJSON(out, resp.User)
	}
	_, _ = fmt.Fprintf(out, "Logged in as @%s (%s · role=%s)\n", resp.User.Username, resp.User.UserID, resp.User.Role)
	return nil
}

func cmdRegister(ctx context.Context, client *Client, cfg Config, gf globalFlags, args []string, out io.Writer) error {
	fs := newFlagSet("register")
	username := fs.String("username", "", "Username")
	password := fs.String("password", "", "Password")
	email := fs.String("email", "", "Email (optional)")
	invite := fs.String("invite", "", "Invite code (if required by server)")
	if help, err := parseSubFlags(fs, args, nil, &gf, "Usage: lyonbruv register [--username <name>] [--password <pass>] [--email <email>] [--invite <code>] [--json]", out); help || err != nil {
		return err
	}
	u := strings.TrimSpace(*username)
	if u == "" {
		_, _ = fmt.Fprint(out, "Username: ")
		r := bufio.NewReader(os.Stdin)
		line, _ := r.ReadString('\n')
		u = strings.TrimSpace(line)
	}
	pw := *password
	if pw == "" {
		var err error
		pw, err = readPasswordPrompt(out, "Password: ")
		if err != nil {
			return err
		}
	}
	resp, err := client.AuthRegister(ctx, u, pw, *email, *invite)
	if err != nil {
		return err
	}
	if err := persistAuthenticatedToken(gf.configPath, &cfg, client, resp.Token); err != nil {
		return err
	}
	if gf.jsonOut {
		return writeJSON(out, resp.User)
	}
	_, _ = fmt.Fprintf(out, "Registered & logged in as @%s (%s)\n", resp.User.Username, resp.User.UserID)
	return nil
}

func cmdStatus(ctx context.Context, client *Client, cfg Config, gf globalFlags, args []string, out io.Writer) error {
	fs := newFlagSet("status")
	if help, err := parseSubFlags(fs, args, nil, &gf, "Usage: lyonbruv status [--json]", out); help || err != nil {
		return err
	}

	status := map[string]any{
		"runtime_url": cfg.RuntimeURL,
		"logged_in":   false,
	}

	var me *AuthMeResp
	if strings.TrimSpace(cfg.UserAPIKey) != "" {
		if u, err := client.AuthMe(ctx); err == nil && u != nil {
			me = u
			status["logged_in"] = true
			status["account"] = u
		} else {
			status["auth_error"] = err.Error()
		}
	}

	var defaultModel string
	var caps *Capabilities
	if me != nil {
		if c, err := client.GetCapabilities(ctx); err == nil && c != nil {
			caps = c
			defaultModel = c.Routing["default_model"]
			status["capabilities"] = c
		}
		if models, err := client.ListModels(ctx); err == nil {
			for _, m := range models {
				if m.IsDefault {
					defaultModel = m.ID
					break
				}
			}
			if defaultModel == "" && len(models) > 0 {
				defaultModel = models[0].ID
			}
		}
	}
	status["default_model"] = defaultModel

	// Local ws-daemon status for current directory + total count
	absDir := canonicalDaemonRoot(firstNonEmpty(gf.localDir, "."))
	allStates := ListAllSupervisorStates()
	activeCount := 0
	for _, s := range allStates {
		if s.PID > 0 && isProcessAlive(s.PID) {
			activeCount++
		}
	}
	daemonSummary := "stopped"
	daemonInfo := map[string]any{
		"running":        false,
		"online":         false,
		"root_dir":       absDir,
		"active_daemons": activeCount,
	}
	if st, err := LoadSupervisorStateFor(absDir); err == nil && st != nil {
		alive := st.PID > 0 && isProcessAlive(st.PID)
		online := false
		if alive && st.WorkspaceID != "" && me != nil {
			probeCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
			online = client.PingWorkspace(probeCtx, st.WorkspaceID) == nil
			cancel()
		}
		daemonInfo["running"] = alive
		daemonInfo["online"] = online
		daemonInfo["pid"] = st.PID
		daemonInfo["workspace_id"] = st.WorkspaceID
		if alive && online {
			daemonSummary = fmt.Sprintf("online (pid=%d · %s)", st.PID, st.WorkspaceID)
		} else if alive {
			daemonSummary = fmt.Sprintf("running (pid=%d · reconnecting)", st.PID)
		}
	}
	status["daemon"] = daemonInfo

	if gf.jsonOut {
		return writeJSON(out, status)
	}

	_, _ = fmt.Fprintf(out, "lyonbruv status (v%s)\n", Version)
	if me != nil {
		_, _ = fmt.Fprintf(out, "  account      : @%s (user_id=%s · role=%s)\n", cmp.Or(me.Username, me.UserID), me.UserID, me.Role)
	} else if authErr, ok := status["auth_error"].(string); ok && authErr != "" {
		_, _ = fmt.Fprintf(out, "  account      : unauthorized (%s) — run 'lyonbruv login'\n", authErr)
	} else {
		_, _ = fmt.Fprintf(out, "  account      : not logged in — run 'lyonbruv login'\n")
	}
	_, _ = fmt.Fprintf(out, "  runtime_url  : %s\n", cfg.RuntimeURL)
	_, _ = fmt.Fprintf(out, "  default_model: %s\n", emptyDash(defaultModel))
	if activeCount > 0 {
		_, _ = fmt.Fprintf(out, "  local_daemon : %s (active total: %d)\n", daemonSummary, activeCount)
	} else {
		_, _ = fmt.Fprintf(out, "  local_daemon : %s\n", daemonSummary)
	}
	if caps != nil {
		_, _ = fmt.Fprintf(out, "  capabilities : contract v%s · runtime %s · web_search=%s\n",
			emptyDash(caps.ContractVersion), emptyDash(caps.RuntimeVersion), emptyDash(caps.Routing["web_search"]))
	} else {
		_, _ = fmt.Fprintf(out, "  capabilities : -\n")
	}
	return nil
}

func cmdWhoami(ctx context.Context, client *Client, cfg Config, gf globalFlags, args []string, out io.Writer) error {
	fs := newFlagSet("whoami")
	if help, err := parseSubFlags(fs, args, nil, &gf, "Usage: lyonbruv whoami [--json]  (alias of 'lyonbruv status')", out); help || err != nil {
		return err
	}
	if err := requireAuthHint(cfg); err != nil {
		return err
	}
	me, err := client.AuthMe(ctx)
	if err != nil {
		return err
	}
	if gf.jsonOut {
		return writeJSON(out, me)
	}
	_, _ = fmt.Fprintf(out, "@%s (user_id=%s · role=%s", cmp.Or(me.Username, me.UserID), me.UserID, me.Role)
	if me.Email != "" {
		_, _ = fmt.Fprintf(out, " · email=%s", me.Email)
	}
	_, _ = fmt.Fprintln(out, ")")
	for _, id := range me.Identities {
		_, _ = fmt.Fprintf(out, "  linked: %s (%s)\n", id.Provider, cmp.Or(id.Username, id.Email))
	}
	return nil
}

func cmdLogout(ctx context.Context, client *Client, cfg Config, gf globalFlags, args []string, out io.Writer) error {
	fs := newFlagSet("logout")
	if help, err := parseSubFlags(fs, args, nil, &gf, "Usage: lyonbruv logout [--json]", out); help || err != nil {
		return err
	}
	if strings.TrimSpace(cfg.UserAPIKey) != "" {
		_ = client.AuthLogout(ctx)
	}
	stopLocalDaemonForAccountChange()
	diskCfg, err := LoadDiskConfig(gf.configPath)
	if err != nil {
		return err
	}
	diskCfg.UserAPIKey = ""
	if err := SaveConfig(gf.configPath, diskCfg); err != nil {
		return err
	}
	if gf.jsonOut {
		return writeJSON(out, map[string]any{"status": "logged_out"})
	}
	_, _ = fmt.Fprintln(out, "Logged out (device token revoked and local ws-daemon stopped).")
	return nil
}
