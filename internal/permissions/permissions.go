package permissions

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/king-ly01/lyonex/internal/config"
	"github.com/king-ly01/lyonex/internal/sandbox"
)

type Mode string

const (
	ModeAuto Mode = "auto"
	ModePlan Mode = "plan"
)

type Decision string

const (
	Allow Decision = "allow"
	Ask   Decision = "ask"
	Deny  Decision = "deny"
)

type Capability string

const (
	CapRead  Capability = "read"
	CapWrite Capability = "write"
	CapShell Capability = "shell"
	CapWeb   Capability = "web"
	CapMCP   Capability = "mcp"
)

var AllCapabilities = []Capability{CapRead, CapWrite, CapShell, CapWeb, CapMCP}

type Scope string

const (
	ScopeSession Scope = "session"
	ScopeProject Scope = "project"
	ScopeGlobal  Scope = "global"
)

type PolicyFile struct {
	Mode    Mode                    `json:"mode,omitempty"`
	Sandbox sandbox.Mode            `json:"sandbox,omitempty"`
	Rules   map[Capability]Decision `json:"rules,omitempty"`
}

type CLIOverrides struct {
	Plan       bool
	AllowWrite bool
	AllowShell bool
	AllowWeb   bool
	Sandbox    sandbox.Mode
}

type Manager struct {
	workspace string
	global    PolicyFile
	project   PolicyFile
	cli       PolicyFile
	session   PolicyFile
}

func DefaultPolicy() PolicyFile {
	return PolicyFile{
		Mode: ModeAuto,
		Rules: map[Capability]Decision{
			CapRead:  Allow,
			CapWrite: Ask,
			CapShell: Ask,
			CapWeb:   Ask,
			CapMCP:   Ask,
		},
	}
}

func loadPolicyFile(path string) (PolicyFile, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return PolicyFile{}, nil
	}
	if err != nil {
		return PolicyFile{}, err
	}
	var pf PolicyFile
	if err := json.Unmarshal(data, &pf); err != nil {
		return PolicyFile{}, err
	}
	return pf, nil
}

func savePolicyFile(path string, pf PolicyFile) error {
	data, err := json.MarshalIndent(pf, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return config.WriteFileSecure(path, data)
}

// NewManager loads global and project permissions and applies CLI overrides.
func NewManager(workspace string, cli CLIOverrides) (*Manager, error) {
	m := &Manager{
		workspace: workspace,
		session:   PolicyFile{Rules: make(map[Capability]Decision)},
		cli:       PolicyFile{Rules: make(map[Capability]Decision)},
	}

	if cfgDir, err := config.ConfigDir(); err == nil {
		if g, err := loadPolicyFile(filepath.Join(cfgDir, "permissions.json")); err == nil {
			m.global = g
		}
	}
	if workspace != "" {
		if p, err := loadPolicyFile(filepath.Join(workspace, ".lyonex", "permissions.json")); err == nil {
			m.project = p
		}
	}

	if cli.Plan {
		m.cli.Mode = ModePlan
	}
	if cli.AllowWrite {
		m.cli.Rules[CapWrite] = Allow
	}
	if cli.AllowShell {
		m.cli.Rules[CapShell] = Allow
	}
	if cli.AllowWeb {
		m.cli.Rules[CapWeb] = Allow
	}
	if cli.Sandbox != "" {
		if parsed, serr := sandbox.ParseMode(string(cli.Sandbox)); serr == nil {
			m.cli.Sandbox = parsed
		}
	}

	return m, nil
}

// EffectiveMode returns the resolved mode using precedence:
// Session > CLI > Project > Global > Default (auto).
func (m *Manager) EffectiveMode() Mode {
	if m.session.Mode != "" {
		return m.session.Mode
	}
	if m.cli.Mode != "" {
		return m.cli.Mode
	}
	if m.project.Mode != "" {
		return m.project.Mode
	}
	if m.global.Mode != "" {
		return m.global.Mode
	}
	return ModeAuto
}

// SetSessionMode sets the mode for the current session.
func (m *Manager) SetSessionMode(mode Mode) {
	m.session.Mode = mode
}

// EffectiveRule returns the resolved decision for a capability (ignoring plan-mode override).
// Precedence: Session > CLI > Global Deny > Project > Global > Default.
// Project policy can tighten or override default Ask, but cannot relax an explicit global Deny.
func (m *Manager) EffectiveRule(cap Capability) Decision {
	if d, ok := m.session.Rules[cap]; ok && d != "" {
		return d
	}
	if d, ok := m.cli.Rules[cap]; ok && d != "" {
		return d
	}
	globalRule, hasGlobal := m.global.Rules[cap]
	if hasGlobal && globalRule == Deny {
		return Deny
	}
	if d, ok := m.project.Rules[cap]; ok && d != "" {
		return d
	}
	if hasGlobal && globalRule != "" {
		return globalRule
	}
	def := DefaultPolicy()
	if d, ok := def.Rules[cap]; ok {
		return d
	}
	return Ask
}

// ReloadWorkspace switches the active workspace and reloads project-level permissions
// while preserving session, CLI, and global rules.
func (m *Manager) ReloadWorkspace(workspace string) error {
	m.workspace = workspace
	m.project = PolicyFile{}
	if workspace != "" {
		p, err := loadPolicyFile(filepath.Join(workspace, ".lyonex", "permissions.json"))
		if err != nil {
			return err
		}
		m.project = p
	}
	return nil
}

// Evaluate checks whether cap is allowed, requires asking, or is denied, taking plan mode into account.
// Returns (decision, blockedByPlanMode).
func (m *Manager) Evaluate(cap Capability) (Decision, bool) {
	if m.EffectiveMode() == ModePlan {
		if cap == CapWrite || cap == CapShell {
			return Deny, true
		}
	}
	return m.EffectiveRule(cap), false
}

// SetRule sets a capability rule in the specified scope and persists if project or global.
func (m *Manager) SetRule(scope Scope, cap Capability, dec Decision) error {
	switch scope {
	case ScopeSession:
		if m.session.Rules == nil {
			m.session.Rules = make(map[Capability]Decision)
		}
		m.session.Rules[cap] = dec
		return nil
	case ScopeProject:
		if m.project.Rules == nil {
			m.project.Rules = make(map[Capability]Decision)
		}
		m.project.Rules[cap] = dec
		if m.workspace == "" {
			return errors.New("no workspace configured for project permissions")
		}
		return savePolicyFile(filepath.Join(m.workspace, ".lyonex", "permissions.json"), m.project)
	case ScopeGlobal:
		if m.global.Rules == nil {
			m.global.Rules = make(map[Capability]Decision)
		}
		m.global.Rules[cap] = dec
		cfgDir, err := config.ConfigDir()
		if err != nil {
			return err
		}
		return savePolicyFile(filepath.Join(cfgDir, "permissions.json"), m.global)
	default:
		return errors.New("unknown permission scope")
	}
}

// EffectiveSummary returns a map of all capabilities to their effective decisions.
func (m *Manager) EffectiveSummary() map[Capability]Decision {
	out := make(map[Capability]Decision, len(AllCapabilities))
	for _, c := range AllCapabilities {
		d, _ := m.Evaluate(c)
		out[c] = d
	}
	return out
}

func normalizedSandboxOrEmpty(raw sandbox.Mode) sandbox.Mode {
	if raw == "" {
		return ""
	}
	parsed, err := sandbox.ParseMode(string(raw))
	if err != nil {
		return ""
	}
	return parsed
}

// EffectiveSandbox returns the resolved Linux kernel sandbox mode.
// Precedence: Session > CLI > Stricter(GlobalBaseline, Project), where GlobalBaseline
// defaults to workspace-write if unset so untrusted project configs cannot disable isolation.
func (m *Manager) EffectiveSandbox() sandbox.Mode {
	if s := normalizedSandboxOrEmpty(m.session.Sandbox); s != "" {
		return s
	}
	if s := normalizedSandboxOrEmpty(m.cli.Sandbox); s != "" {
		return s
	}
	baseline := normalizedSandboxOrEmpty(m.global.Sandbox)
	if baseline == "" {
		baseline = sandbox.ModeWorkspaceWrite
	}
	if proj := normalizedSandboxOrEmpty(m.project.Sandbox); proj != "" {
		return sandbox.Stricter(baseline, proj)
	}
	return baseline
}

// SetSandbox sets the sandbox mode in the specified scope and persists if project or global.
func (m *Manager) SetSandbox(scope Scope, mode sandbox.Mode) error {
	parsed, err := sandbox.ParseMode(string(mode))
	if err != nil {
		return err
	}
	switch scope {
	case ScopeSession:
		m.session.Sandbox = parsed
		return nil
	case ScopeProject:
		m.project.Sandbox = parsed
		if m.workspace == "" {
			return errors.New("no workspace configured for project permissions")
		}
		return savePolicyFile(filepath.Join(m.workspace, ".lyonex", "permissions.json"), m.project)
	case ScopeGlobal:
		m.global.Sandbox = parsed
		cfgDir, err := config.ConfigDir()
		if err != nil {
			return err
		}
		return savePolicyFile(filepath.Join(cfgDir, "permissions.json"), m.global)
	default:
		return errors.New("unknown permission scope")
	}
}
