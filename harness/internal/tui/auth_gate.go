package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	l "github.com/charmbracelet/lipgloss"
	"github.com/king-ly01/lyon-harness/internal/ui"
)

// AuthMethodOption describes an enabled authentication channel returned by GET /v1/auth/methods.
type AuthMethodOption struct {
	ID    string // password | register | github | google | oidc
	Label string
	Flow  string // password | device | oauth_poll
}

// AuthResult carries the newly authenticated session back to runInteractive.
type AuthResult struct {
	Token    string
	UserID   string
	Username string
	Role     string
}

// AuthGateBackend abstracts Control Plane auth endpoints for the TUI login gate.
type AuthGateBackend interface {
	RuntimeURL() string
	Version() string
	Methods(ctx context.Context) ([]AuthMethodOption, error)
	LoginPassword(ctx context.Context, username, password string) (AuthResult, error)
	RegisterPassword(ctx context.Context, username, password, email string) (AuthResult, error)
	StartGitHubDevice(ctx context.Context) (deviceCode, userCode, verifyURI string, intervalSec int, err error)
	PollGitHubDevice(ctx context.Context, deviceCode string) (done bool, res AuthResult, err error)
	StartOAuth(ctx context.Context, provider string) (state, authURL string, err error)
	PollOAuth(ctx context.Context, state string) (done bool, res AuthResult, err error)
}

// ErrAuthAborted indicates the user exited the login gate with Esc or Ctrl+C.
var ErrAuthAborted = errors.New("login cancelled")

type authGateModel struct {
	ctx     context.Context
	backend AuthGateBackend
	styles  Styles
	spin    spinner.Model
	width   int
	height  int

	step     string // menu | password | register | github_wait | oauth_wait
	methods  []AuthMethodOption
	selected int
	busy     bool
	errText  string

	// Form inputs for password login / register
	fieldIdx int
	userIn   textinput.Model
	passIn   textinput.Model
	emailIn  textinput.Model

	// Async device / OAuth polling state
	ghDeviceCode string
	ghUserCode   string
	ghVerifyURI  string
	ghInterval   time.Duration
	oauthProv    string
	oauthState   string
	oauthURL     string

	done   bool
	result AuthResult
	abort  bool
}

type authResultMsg struct {
	res AuthResult
	err error
}

type authPollTickMsg struct{}

type authDeviceStartMsg struct {
	deviceCode, userCode, verifyURI string
	interval                        int
	err                             error
}

type authOAuthStartMsg struct {
	provider, state, authURL string
	err                      error
}

type authPollRespMsg struct {
	done bool
	res  AuthResult
	err  error
}

// RunAuthGate displays the iconic LYON banner + interactive login/register screen until the user authenticates or quits.
func RunAuthGate(ctx context.Context, b AuthGateBackend) (AuthResult, error) {
	methods, err := b.Methods(ctx)
	if err != nil || len(methods) == 0 {
		methods = []AuthMethodOption{
			{ID: "password", Label: "账号密码登录", Flow: "password"},
			{ID: "register", Label: "注册新账号", Flow: "password"},
		}
	}

	uIn := textinput.New()
	uIn.Placeholder = "用户名（如 linyang）"
	uIn.CharLimit = 32
	uIn.Width = 36

	pIn := textinput.New()
	pIn.Placeholder = "密码（至少 6 位）"
	pIn.EchoMode = textinput.EchoPassword
	pIn.EchoCharacter = '•'
	pIn.CharLimit = 128
	pIn.Width = 36

	eIn := textinput.New()
	eIn.Placeholder = "邮箱（可选，用于 Git 提交署名）"
	eIn.CharLimit = 96
	eIn.Width = 36

	m := &authGateModel{
		ctx:     ctx,
		backend: b,
		styles:  NewStyles(ThemeEdge),
		spin:    spinner.New(spinner.WithSpinner(spinner.Dot)),
		width:   96,
		height:  30,
		step:    "menu",
		methods: methods,
		userIn:  uIn,
		passIn:  pIn,
		emailIn: eIn,
	}
	p := tea.NewProgram(m, tea.WithAltScreen())
	final, runErr := p.Run()
	if runErr != nil {
		return AuthResult{}, runErr
	}
	fm := final.(*authGateModel)
	if fm.abort || !fm.done {
		return AuthResult{}, ErrAuthAborted
	}
	return fm.result, nil
}

func (m *authGateModel) Init() tea.Cmd { return m.spin.Tick }

func (m *authGateModel) focusFormField(idx int) {
	m.fieldIdx = idx
	m.userIn.Blur()
	m.passIn.Blur()
	m.emailIn.Blur()
	switch idx {
	case 0:
		m.userIn.Focus()
	case 1:
		m.passIn.Focus()
	case 2:
		m.emailIn.Focus()
	}
}

func (m *authGateModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch x := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = max(40, x.Width)
		m.height = max(14, x.Height)
	case spinner.TickMsg:
		var cmd tea.Cmd
		m.spin, cmd = m.spin.Update(x)
		return m, cmd
	case authResultMsg:
		m.busy = false
		if x.err != nil {
			m.errText = x.err.Error()
			return m, nil
		}
		m.done = true
		m.result = x.res
		return m, tea.Quit
	case authDeviceStartMsg:
		m.busy = false
		if x.err != nil {
			m.step = "menu"
			m.errText = x.err.Error()
			return m, nil
		}
		m.step = "github_wait"
		m.ghDeviceCode = x.deviceCode
		m.ghUserCode = x.userCode
		m.ghVerifyURI = x.verifyURI
		iv := max(3, x.interval)
		m.ghInterval = time.Duration(iv) * time.Second
		return m, tea.Tick(m.ghInterval, func(time.Time) tea.Msg { return authPollTickMsg{} })
	case authOAuthStartMsg:
		m.busy = false
		if x.err != nil {
			m.step = "menu"
			m.errText = x.err.Error()
			return m, nil
		}
		m.step = "oauth_wait"
		m.oauthProv = x.provider
		m.oauthState = x.state
		m.oauthURL = x.authURL
		return m, tea.Tick(2*time.Second, func(time.Time) tea.Msg { return authPollTickMsg{} })
	case authPollTickMsg:
		if m.step == "github_wait" && m.ghDeviceCode != "" {
			code := m.ghDeviceCode
			ctx, b := m.ctx, m.backend
			return m, func() tea.Msg {
				done, res, err := b.PollGitHubDevice(ctx, code)
				return authPollRespMsg{done: done, res: res, err: err}
			}
		}
		if m.step == "oauth_wait" && m.oauthState != "" {
			st := m.oauthState
			ctx, b := m.ctx, m.backend
			return m, func() tea.Msg {
				done, res, err := b.PollOAuth(ctx, st)
				return authPollRespMsg{done: done, res: res, err: err}
			}
		}
	case authPollRespMsg:
		if x.err != nil {
			m.step = "menu"
			m.errText = x.err.Error()
			return m, nil
		}
		if x.done {
			m.done = true
			m.result = x.res
			return m, tea.Quit
		}
		delay := 2 * time.Second
		if m.step == "github_wait" && m.ghInterval > 0 {
			delay = m.ghInterval
		}
		return m, tea.Tick(delay, func(time.Time) tea.Msg { return authPollTickMsg{} })
	case tea.KeyMsg:
		k := x.String()
		if k == "ctrl+c" {
			m.abort = true
			return m, tea.Quit
		}
		if k == "esc" {
			if m.step != "menu" {
				m.step = "menu"
				m.busy = false
				m.errText = ""
				return m, nil
			}
			m.abort = true
			return m, tea.Quit
		}
		switch m.step {
		case "menu":
			switch k {
			case "up", "k":
				if m.selected > 0 {
					m.selected--
				}
			case "down", "j":
				if m.selected+1 < len(m.methods) {
					m.selected++
				}
			case "enter":
				if m.busy || len(m.methods) == 0 {
					return m, nil
				}
				return m, m.activateMethod(m.methods[m.selected])
			}
		case "password", "register":
			maxFields := 2
			if m.step == "register" {
				maxFields = 3
			}
			switch k {
			case "tab", "down":
				m.focusFormField((m.fieldIdx + 1) % maxFields)
				return m, nil
			case "shift+tab", "up":
				m.focusFormField((m.fieldIdx - 1 + maxFields) % maxFields)
				return m, nil
			case "enter":
				if m.fieldIdx+1 < maxFields && (m.step == "password" && m.passIn.Value() == "" || m.step == "register" && m.fieldIdx < 1) {
					m.focusFormField(m.fieldIdx + 1)
					return m, nil
				}
				return m, m.submitPasswordForm()
			}
			var cmd tea.Cmd
			switch m.fieldIdx {
			case 0:
				m.userIn, cmd = m.userIn.Update(x)
			case 1:
				m.passIn, cmd = m.passIn.Update(x)
			case 2:
				m.emailIn, cmd = m.emailIn.Update(x)
			}
			return m, cmd
		}
	}
	return m, nil
}

func (m *authGateModel) activateMethod(opt AuthMethodOption) tea.Cmd {
	m.errText = ""
	switch opt.ID {
	case "password", "register":
		m.step = opt.ID
		m.userIn.Reset()
		m.passIn.Reset()
		m.emailIn.Reset()
		m.focusFormField(0)
		return nil
	case "github":
		m.busy = true
		ctx, b := m.ctx, m.backend
		return func() tea.Msg {
			dc, uc, uri, iv, err := b.StartGitHubDevice(ctx)
			return authDeviceStartMsg{deviceCode: dc, userCode: uc, verifyURI: uri, interval: iv, err: err}
		}
	case "google", "oidc":
		m.busy = true
		prov := opt.ID
		ctx, b := m.ctx, m.backend
		return func() tea.Msg {
			st, u, err := b.StartOAuth(ctx, prov)
			return authOAuthStartMsg{provider: prov, state: st, authURL: u, err: err}
		}
	}
	return nil
}

func (m *authGateModel) submitPasswordForm() tea.Cmd {
	if m.busy {
		return nil
	}
	u := strings.TrimSpace(m.userIn.Value())
	p := m.passIn.Value()
	if u == "" || p == "" {
		m.errText = "请输入用户名和密码"
		return nil
	}
	m.busy = true
	m.errText = ""
	step, email := m.step, strings.TrimSpace(m.emailIn.Value())
	ctx, b := m.ctx, m.backend
	return func() tea.Msg {
		var res AuthResult
		var err error
		if step == "register" {
			res, err = b.RegisterPassword(ctx, u, p, email)
		} else {
			res, err = b.LoginPassword(ctx, u, p)
		}
		return authResultMsg{res: res, err: err}
	}
}

func (m *authGateModel) View() string {
	s := m.styles
	banner := ui.RenderBanner(ui.BannerInfo{
		Version:    m.backend.Version(),
		Model:      "Multi-Bot Agent Workbench",
		API:        m.backend.RuntimeURL(),
		Workspace:  "Sign in required",
		Mode:       "AUTH",
		Sandbox:    "Client-Zero-Secrets",
		Lang:       "zh-CN",
		Width:      min(82, m.width-2),
		Theme:      "edge",
		Density:    "rich",
		Docked:     true,
		Configured: true,
	}, true)

	var body []string
	switch m.step {
	case "menu":
		body = append(body, s.Heading.Render("登录 Lyon Bruv"), s.Muted.Render("↑↓ 选择登录方式 · Enter 确认 · Esc 退出"), "")
		for i, opt := range m.methods {
			prefix := "   "
			line := opt.Label
			if i == m.selected {
				prefix = " ▸ "
				line = s.Active.Render(prefix + line)
			} else {
				line = prefix + line
			}
			body = append(body, line)
		}
		if m.busy {
			body = append(body, "", s.Wait.Render(m.spin.View()+" 正在初始化登录通道…"))
		}
	case "password", "register":
		title := "账号密码登录"
		if m.step == "register" {
			title = "注册新账号（创建个人独立工作区与云端电脑）"
		}
		body = append(body, s.Heading.Render(title), s.Muted.Render("Tab 切换输入框 · Enter 提交 · Esc 返回"), "")
		body = append(body, s.Muted.Render("用户名："), "  "+m.userIn.View(), "")
		body = append(body, s.Muted.Render("密码："), "  "+m.passIn.View())
		if m.step == "register" {
			body = append(body, "", s.Muted.Render("邮箱（可选）："), "  "+m.emailIn.View())
		}
		if m.busy {
			body = append(body, "", s.Wait.Render(m.spin.View()+" 正在验证身份…"))
		}
	case "github_wait":
		body = append(body,
			s.Heading.Render("GitHub 账号登录"),
			"",
			"1. 请在浏览器打开： "+s.Active.Render(m.ghVerifyURI),
			"2. 输入一次性验证码： "+l.NewStyle().Bold(true).Foreground(l.Color("214")).Render(" "+m.ghUserCode+" "),
			"",
			s.Wait.Render(m.spin.View()+" 等待浏览器完成授权… (Esc 返回)"),
		)
	case "oauth_wait":
		body = append(body,
			s.Heading.Render(fmt.Sprintf("%s 浏览器授权登录", strings.ToUpper(m.oauthProv))),
			"",
			"请在浏览器打开以下链接完成登录：",
			s.Active.Render(m.oauthURL),
			"",
			s.Wait.Render(m.spin.View()+" 等待浏览器回调确认… (Esc 返回)"),
		)
	}

	if m.errText != "" {
		body = append(body, "", s.Bad.Render("× "+m.errText))
	}

	card := l.NewStyle().
		Border(l.RoundedBorder()).
		BorderForeground(l.Color("63")).
		Padding(1, 2).
		Width(min(78, max(36, m.width-4))).
		Render(strings.Join(body, "\n"))

	return "\n" + banner + "\n" + card + "\n"
}
