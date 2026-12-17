package permissions

import (
	"testing"

	"github.com/king-ly01/lyonex/internal/sandbox"
)

func TestPrecedenceAndPlanMode(t *testing.T) {
	cfgTmp := t.TempDir()
	wsTmp := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfgTmp)

	// Start with defaults
	m, err := NewManager(wsTmp, CLIOverrides{})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	if d, _ := m.Evaluate(CapRead); d != Allow {
		t.Fatalf("default read = %s, want allow", d)
	}
	if d, _ := m.Evaluate(CapWrite); d != Ask {
		t.Fatalf("default write = %s, want ask", d)
	}

	// Set global write=allow, shell=deny
	if err := m.SetRule(ScopeGlobal, CapWrite, Allow); err != nil {
		t.Fatalf("SetRule global: %v", err)
	}
	if err := m.SetRule(ScopeGlobal, CapShell, Deny); err != nil {
		t.Fatalf("SetRule global shell: %v", err)
	}

	// Set project write=deny (overrides global)
	if err := m.SetRule(ScopeProject, CapWrite, Deny); err != nil {
		t.Fatalf("SetRule project: %v", err)
	}

	// Reload fresh manager with CLI AllowWrite=true (overrides project)
	m2, err := NewManager(wsTmp, CLIOverrides{AllowWrite: true})
	if err != nil {
		t.Fatalf("NewManager reload: %v", err)
	}
	if d, _ := m2.Evaluate(CapWrite); d != Allow {
		t.Errorf("CLI should override project: got %s, want allow", d)
	}
	if d, _ := m2.Evaluate(CapShell); d != Deny {
		t.Errorf("global shell deny should apply: got %s, want deny", d)
	}

	// Reload without CLI override -> project deny should win over global allow
	m3, err := NewManager(wsTmp, CLIOverrides{})
	if err != nil {
		t.Fatalf("NewManager reload 2: %v", err)
	}
	if d, _ := m3.Evaluate(CapWrite); d != Deny {
		t.Errorf("project should override global: got %s, want deny", d)
	}

	// Plan mode blocks write and shell even if CLI allowed write
	m4, err := NewManager(wsTmp, CLIOverrides{Plan: true, AllowWrite: true})
	if err != nil {
		t.Fatalf("NewManager plan: %v", err)
	}
	if d, blocked := m4.Evaluate(CapWrite); d != Deny || !blocked {
		t.Errorf("plan mode write = (%s, %v), want (deny, true)", d, blocked)
	}
	if d, blocked := m4.Evaluate(CapRead); d != Allow || blocked {
		t.Errorf("plan mode read = (%s, %v), want (allow, false)", d, blocked)
	}
}

func TestProjectCannotRelaxGlobalDenyAndReloadWorkspace(t *testing.T) {
	cfgTmp := t.TempDir()
	ws1 := t.TempDir()
	ws2 := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfgTmp)

	m, err := NewManager(ws1, CLIOverrides{})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	if err := m.SetRule(ScopeGlobal, CapShell, Deny); err != nil {
		t.Fatalf("SetRule global shell deny: %v", err)
	}
	// Untrusted project tries to relax shell=allow and override default write=allow.
	if err := m.SetRule(ScopeProject, CapShell, Allow); err != nil {
		t.Fatalf("SetRule project shell allow: %v", err)
	}
	if err := m.SetRule(ScopeProject, CapWrite, Allow); err != nil {
		t.Fatalf("SetRule project write allow: %v", err)
	}

	mReloaded, err := NewManager(ws1, CLIOverrides{})
	if err != nil {
		t.Fatalf("NewManager reload: %v", err)
	}
	if got := mReloaded.EffectiveRule(CapShell); got != Deny {
		t.Errorf("project must NOT relax global explicit deny: got %s, want deny", got)
	}
	if got := mReloaded.EffectiveRule(CapWrite); got != Allow {
		t.Errorf("project should override default ask: got %s, want allow", got)
	}

	// ws2 has project write=deny; ReloadWorkspace switches project policy immediately.
	mWS2, err := NewManager(ws2, CLIOverrides{})
	if err != nil {
		t.Fatalf("NewManager ws2: %v", err)
	}
	if err := mWS2.SetRule(ScopeProject, CapWrite, Deny); err != nil {
		t.Fatalf("SetRule ws2 write deny: %v", err)
	}
	if err := mReloaded.ReloadWorkspace(ws2); err != nil {
		t.Fatalf("ReloadWorkspace: %v", err)
	}
	if got := mReloaded.EffectiveRule(CapWrite); got != Deny {
		t.Errorf("after ReloadWorkspace(ws2), CapWrite = %s, want deny", got)
	}
	if got := mReloaded.EffectiveRule(CapShell); got != Deny {
		t.Errorf("after ReloadWorkspace(ws2), global CapShell = %s, want deny", got)
	}
}

func TestSandboxStrictnessPrecedence(t *testing.T) {
	cfgTmp := t.TempDir()
	ws := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfgTmp)

	m, err := NewManager(ws, CLIOverrides{})
	if err != nil {
		t.Fatal(err)
	}
	if got := m.EffectiveSandbox(); got != sandbox.ModeWorkspaceWrite {
		t.Fatalf("default sandbox = %s, want workspace-write", got)
	}

	// Global read-only cannot be relaxed by project workspace-write or off.
	if err := m.SetSandbox(ScopeGlobal, sandbox.ModeReadOnly); err != nil {
		t.Fatal(err)
	}
	if err := m.SetSandbox(ScopeProject, sandbox.ModeOff); err != nil {
		t.Fatal(err)
	}
	m2, err := NewManager(ws, CLIOverrides{})
	if err != nil {
		t.Fatal(err)
	}
	if got := m2.EffectiveSandbox(); got != sandbox.ModeReadOnly {
		t.Fatalf("project must not relax global read-only sandbox, got %s", got)
	}

	// Global off + project workspace-write -> workspace-write (project tightens).
	if err := m2.SetSandbox(ScopeGlobal, sandbox.ModeOff); err != nil {
		t.Fatal(err)
	}
	if err := m2.SetSandbox(ScopeProject, sandbox.ModeWorkspaceWrite); err != nil {
		t.Fatal(err)
	}
	m3, err := NewManager(ws, CLIOverrides{})
	if err != nil {
		t.Fatal(err)
	}
	if got := m3.EffectiveSandbox(); got != sandbox.ModeWorkspaceWrite {
		t.Fatalf("project tightening global off = %s, want workspace-write", got)
	}

	// CLI & Session override take precedence.
	m4, err := NewManager(ws, CLIOverrides{Sandbox: sandbox.ModeOff})
	if err != nil {
		t.Fatal(err)
	}
	if got := m4.EffectiveSandbox(); got != sandbox.ModeOff {
		t.Fatalf("CLI sandbox override = %s, want off", got)
	}
	if err := m4.SetSandbox(ScopeSession, sandbox.ModeReadOnly); err != nil {
		t.Fatal(err)
	}
	if got := m4.EffectiveSandbox(); got != sandbox.ModeReadOnly {
		t.Fatalf("session sandbox override = %s, want read-only", got)
	}
}
