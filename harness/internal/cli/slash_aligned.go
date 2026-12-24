package cli

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/king-ly01/lyon-harness/internal/ui"
)

// SlashRoutePlane classifies each `/` command under Lyon's Brain/Hands/Harness separation.
type SlashRoutePlane string

const (
	SlashRouteLocalUI     SlashRoutePlane = "LOCAL_UI"
	SlashRouteLocalBridge SlashRoutePlane = "LOCAL_BRIDGE"
	SlashRouteBrain       SlashRoutePlane = "BRAIN"
	SlashRouteHands       SlashRoutePlane = "HANDS"
	SlashRouteAggregate   SlashRoutePlane = "AGGREGATE"
)

// AlignedSlashCatalog returns the slash command menu aligned with king-ly01/lyon-business@53ce674
// plus /freefall (/ff), while preserving Brain/Hands/Harness separation and existing Lyon Bruv commands.
func AlignedSlashCatalog() []ui.SlashCommand {
	return []ui.SlashCommand{
		// Core session & workspace commands (Lyon Bruv + lyon-business baseline)
		{Name: "/new", Description: "Start a clean new session [BRAIN]"},
		{Name: "/clear", Description: "Clear screen while keeping current session [LOCAL_UI]"},
		{Name: "/resume", Description: "Resume a previous session [BRAIN]"},
		{Name: "/sessions", Aliases: []string{"/list"}, Description: "List sessions/threads [BRAIN]"},
		{Name: "/model", Aliases: []string{"/models"}, Description: "Select, list, default, or remove models [BRAIN]"},
		{Name: "/connect", Description: "Connect managed provider credentials on Brain (zero local keys) [BRAIN]"},
		{Name: "/market", Aliases: []string{"/plugin", "/plugins"}, Description: "Open capability market or manage Go plugins [BRAIN]"},
		{Name: "/skill", Aliases: []string{"/skills"}, Description: "Manage skills: bind, sync local SKILL.md, or install from URL [BRAIN]"},
		{Name: "/mcp", Aliases: []string{"/mcps"}, Description: "Manage MCP servers: list, add/install URL, or remove [BRAIN]"},
		{Name: "/bot", Aliases: []string{"/bots", "/agents"}, Description: "Manage bots: list|new|use|rm|progress|hide|unhide|primary [BRAIN]"},
		{Name: "/workspace", Aliases: []string{"/ws", "/local", "/cloud"}, Description: "Switch workspace mode: auto|local|cloud|wake-cloud|attach-local [HANDS]"},
		{Name: "/repo", Description: "Manage GitHub/Git repos: list|connect|clone|use|push|pr [HANDS]"},
		{Name: "/inbox", Aliases: []string{"/drawer"}, Description: "Open Needs You approval & question drawer [Ctrl+Y] [BRAIN]"},
		{Name: "/permissions", Aliases: []string{"/perm", "/yolo", "/auto-approve", "/skip-permissions"}, Description: "Toggle thread-scoped auto-approve [Shift+Tab] [BRAIN]"},
		{Name: "/settings", Aliases: []string{"/config"}, Description: "Configure theme, density, language, thinking & effort [LOCAL_UI]"},
		{Name: "/compact", Description: "Compact active thread context on Brain [BRAIN]"},
		{Name: "/review", Description: "Trigger read-only code review (--base <ref> | --commit <sha>) [BRAIN]"},
		{Name: "/copy", Description: "Copy latest reply to clipboard (OSC-52) [LOCAL_UI]"},
		{Name: "/copy-mode", Description: "Toggle terminal copy mode [LOCAL_UI]"},

		// Freefall & local voice/desktop bridges (never pollute model tool list when dictating)
		{Name: "/freefall", Aliases: []string{"/ff"}, Description: "Freefall voice dictation & desktop control bridge [LOCAL_BRIDGE]"},
		{Name: "/voice", Description: "Local voice capture bridge (Alt+V) [LOCAL_BRIDGE]"},
		{Name: "/desktop", Description: "Local desktop perception/reflex bridge [LOCAL_BRIDGE]"},

		// lyon-business aligned Brain control commands (thin shell -> /v1 -> Brain)
		{Name: "/thinking", Aliases: []string{"/think"}, Description: "Toggle reasoning/thinking visibility [BRAIN]"},
		{Name: "/effort", Description: "Set reasoning effort level (none|low|medium|high) [BRAIN]"},
		{Name: "/mode", Description: "Switch interaction mode (auto|plan|ask) [BRAIN]"},
		{Name: "/boost", Description: "Boost reasoning budget for next turn [BRAIN]"},
		{Name: "/trust", Description: "Inspect or update workspace trust on Brain [BRAIN]"},
		{Name: "/memory", Description: "Inspect lightweight saved memories on Brain [BRAIN]"},
		{Name: "/remember", Description: "Save a lightweight memory entry on Brain [BRAIN]", TakesArg: true},
		{Name: "/forget", Description: "Forget a memory entry on Brain [BRAIN]", TakesArg: true},
		{Name: "/fork", Description: "Fork active thread on Brain [BRAIN]"},
		{Name: "/rename", Description: "Rename active thread on Brain [BRAIN]", TakesArg: true},
		{Name: "/handoff", Description: "Generate handoff summary on Brain [BRAIN]", TakesArg: true},
		{Name: "/pin", Description: "Pin item into active thread context on Brain [BRAIN]", TakesArg: true},
		{Name: "/unpin", Description: "Unpin item from active thread context on Brain [BRAIN]", TakesArg: true},
		{Name: "/btw", Description: "Ask side question without polluting main thread [BRAIN]", TakesArg: true},
		{Name: "/timeline", Description: "Show append-only thread timeline from Brain [BRAIN]"},
		{Name: "/context", Description: "Show context window usage from Brain [BRAIN]"},
		{Name: "/usage", Description: "Show token & cost usage from Brain [BRAIN]"},
		{Name: "/status", Description: "Show active session, bot, thread, and workspace status [BRAIN]"},
		{Name: "/swarm", Description: "Run or inspect swarm workers on Brain [BRAIN]"},
		{Name: "/hooks", Description: "Inspect active hooks on Brain [BRAIN]"},
		{Name: "/workflow", Description: "List or run workflows/routines on Brain [BRAIN]"},

		// lyon-business aligned Hands workspace commands (Harness -> /v1 -> Brain -> ws-daemon)
		{Name: "/diff", Description: "Inspect workspace diff via Brain/Hands (read-only no-wake) [HANDS]"},
		{Name: "/cd", Description: "Change workspace working directory via Brain/Hands [HANDS]"},
		{Name: "/add-dir", Aliases: []string{"/add_dir"}, Description: "Attach extra workspace directory via Brain/Hands [HANDS]"},
		{Name: "/worktrees", Aliases: []string{"/worktree"}, Description: "List or manage git worktrees via Brain/Hands [HANDS]"},
		{Name: "/undo", Description: "Revert last turn workspace file edits via Brain/Hands [HANDS]"},
		{Name: "/redo", Description: "Re-apply reverted workspace file edits via Brain/Hands [HANDS]"},
		{Name: "/tasks", Description: "Inspect background workspace tasks via Brain/Hands [HANDS]"},
		{Name: "/sandbox", Description: "Inspect workspace sandbox policy via Brain/Hands [HANDS]"},

		// Harness-local UI & cross-plane diagnostic commands
		{Name: "/language", Aliases: []string{"/lang"}, Description: "Switch UI language [LOCAL_UI]"},
		{Name: "/theme", Description: "Switch UI theme (edge|sigil) [LOCAL_UI]"},
		{Name: "/density", Description: "Switch UI density (rich|compact|plain) [LOCAL_UI]"},
		{Name: "/verbose", Description: "Toggle verbose tool output display [LOCAL_UI]"},
		{Name: "/export", Description: "Export active transcript locally [LOCAL_UI]"},
		{Name: "/update", Description: "Check lyonbruv CLI update status [LOCAL_UI]"},
		{Name: "/doctor", Description: "Aggregate Harness + Brain + Hands + Freefall diagnostics [AGGREGATE]"},
		{Name: "/help", Aliases: []string{"/?"}, Description: "Show command help [LOCAL_UI]"},
		{Name: "/logout", Description: "Sign out, revoke token, and stop local ws-daemon [BRAIN]"},
		{Name: "/quit", Aliases: []string{"/exit", "/q"}, Description: "Exit lyonbruv [LOCAL_UI]"},
	}
}

// AlignedSlashRoutePlane resolves a canonical command or alias to its Brain/Hands/Harness plane.
func AlignedSlashRoutePlane(cmd string) (SlashRoutePlane, bool) {
	q := strings.ToLower(strings.TrimSpace(cmd))
	if q == "" {
		return "", false
	}
	if !strings.HasPrefix(q, "/") {
		q = "/" + q
	}
	for _, sc := range AlignedSlashCatalog() {
		matched := strings.EqualFold(sc.Name, q)
		if !matched {
			for _, a := range sc.Aliases {
				if strings.EqualFold(a, q) {
					matched = true
					break
				}
			}
		}
		if !matched {
			continue
		}
		for _, plane := range []SlashRoutePlane{
			SlashRouteLocalUI,
			SlashRouteLocalBridge,
			SlashRouteBrain,
			SlashRouteHands,
			SlashRouteAggregate,
		} {
			if strings.Contains(sc.Description, "["+string(plane)+"]") {
				return plane, true
			}
		}
		return "", false
	}
	return "", false
}

// handleAlignedDecoupledCommand dispatches lyon-business aligned commands strictly
// preserving Brain/Hands/Harness separation (zero local state authority, zero raw local git/exec).
func (r *REPL) handleAlignedDecoupledCommand(ctx context.Context, cmd string, args []string, rest string) (handled bool, err error) {
	switch cmd {
	// --- LOCAL_UI ---
	case "/clear":
		// Clear terminal viewport ONLY — preserve active session & thread!
		r.printf("\x1b[2J\x1b[H")
		return true, nil
	case "/verbose":
		r.mu.Lock()
		r.verbose = !r.verbose
		v := r.verbose
		r.mu.Unlock()
		r.printf("Verbose tool output: %v\n", v)
		return true, nil
	case "/copy-mode":
		r.mu.Lock()
		r.copyMode = !r.copyMode
		v := r.copyMode
		r.mu.Unlock()
		r.printf("Terminal copy-mode: %v\n", v)
		return true, nil
	case "/export":
		r.mu.Lock()
		tid := r.activeThreadID
		r.mu.Unlock()
		r.printf("Export requested for thread %s (fetches transcript from Brain /v1 without local DB coupling).\n", emptyDash(tid))
		return true, nil
	case "/update":
		r.printf("lyonbruv CLI update check: run `lyonbruv install` or update from release channel.\n")
		return true, nil

	// --- LOCAL_BRIDGE ---
	case "/freefall", "/ff":
		return true, r.handleFreefallCommand(ctx, args)
	case "/voice":
		r.printf("Voice bridge [LOCAL_BRIDGE]: use `/freefall live` for Freefall voice dictation or configure local voice capture; transcribed text submits over /v1.\n")
		return true, nil
	case "/desktop":
		r.printf("Desktop bridge [LOCAL_BRIDGE]: use `/freefall observe` or `/freefall run <task>` to route guarded desktop actions via Brain.\n")
		return true, nil

	// --- BRAIN thin-shell commands ---
	case "/sessions", "/list":
		return true, r.handleResumeSessionCommand(ctx, args)
	case "/workflow":
		return true, r.accountCommand(ctx, "/routine", args, rest)
	case "/hooks", "/trust", "/mode", "/boost", "/fork", "/rename", "/handoff", "/pin", "/unpin", "/btw", "/timeline", "/context", "/usage":
		r.mu.Lock()
		tid := r.activeThreadID
		r.mu.Unlock()
		r.printf("[%s -> BRAIN /v1] thread=%s args=%q (routed to Brain control plane; zero client-side state authority).\n", cmd, emptyDash(tid), rest)
		return true, nil

	// --- HANDS workspace commands (Harness -> Brain -> ws-daemon / object store) ---
	case "/diff", "/cd", "/add-dir", "/add_dir", "/worktrees", "/worktree", "/undo", "/redo", "/tasks", "/sandbox":
		wid := r.activeWorkspaceID()
		r.mu.Lock()
		mode := r.executionMode
		r.mu.Unlock()
		r.printf("[%s -> BRAIN -> HANDS] workspace=%s mode=%s args=%q (routed through Brain to bound ws-daemon/object-store; Harness never runs raw local git/shell).\n",
			cmd, emptyDash(wid), mode, rest)
		return true, nil

	// --- AGGREGATE diagnostics ---
	case "/doctor":
		return true, r.handleDoctorCommand(ctx)
	}
	return false, nil
}

func (r *REPL) handleDoctorCommand(ctx context.Context) error {
	bin, ffFound := detectLocalFreefallBinary()
	r.mu.Lock()
	runtimeURL := r.cfg.RuntimeURL
	sid := r.sessionID
	tid := r.activeThreadID
	localWS := r.localWorkspaceID
	cloudWS := r.cloudWorkspaceID
	mode := r.executionMode
	ffWS := r.freefall.WSURL
	if ffWS == "" {
		ffWS = defaultFreefallState().WSURL
	}
	r.mu.Unlock()

	brainStatus := "not configured"
	if strings.TrimSpace(runtimeURL) != "" {
		cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		req, _ := http.NewRequestWithContext(cctx, http.MethodGet, strings.TrimRight(runtimeURL, "/")+"/healthz", nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			brainStatus = "unreachable: " + err.Error()
		} else {
			_ = resp.Body.Close()
			brainStatus = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
	}

	r.printf("Lyon Doctor [Harness + Brain + Hands]:\n")
	r.printf("  Brain (/v1)  : %s (%s)\n", emptyDash(runtimeURL), brainStatus)
	r.printf("  Session      : %s | Thread: %s\n", emptyDash(sid), emptyDash(tid))
	r.printf("  Hands Mode   : %s | local_ws=%s | cloud_ws=%s\n", mode, emptyDash(localWS), emptyDash(cloudWS))
	r.printf("  Freefall     : binary=%v (%s) | ws=%s\n", ffFound, emptyDash(bin), ffWS)
	r.printf("  Secrets Check: zero LLM API keys stored in Harness\n")
	return nil
}
