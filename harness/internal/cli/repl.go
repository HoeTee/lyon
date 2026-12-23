package cli

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/king-ly01/lyon-harness/internal/i18n"
	"github.com/king-ly01/lyon-harness/internal/store"
	"github.com/king-ly01/lyon-harness/internal/ui"
)

// REPLOptions configures an interactive lyonbruv REPL session.
type REPLOptions struct {
	Inline           bool
	DefaultModel     string
	ModelOverride    string
	WSManual         bool
	WSBinary         string
	AutoApprove      bool
	Client           *Client
	Config           Config
	ConfigPath       string
	In               io.Reader
	Out              io.Writer
	ErrOut           io.Writer
	Term             *ui.Terminal
	SessionID        string
	ThreadID         string
	BotID            string
	BotSlug          string
	LocalWorkspaceID string
	CloudWorkspaceID string
	ExecutionMode    string // AUTO | LOCAL | CLOUD
	LocalRootDir     string
	LocalDaemon      *LocalDaemon
	DisablePlane1    bool
	InterruptCh      <-chan os.Signal // optional test override for Ctrl+C
}

// REPL drives the thin interactive terminal client over Dual-Plane SSE + REST.
type REPL struct {
	inline        bool
	defaultModel  string
	modelOverride string
	effort        string
	wsManual      bool
	wsBinary      string
	activity      *turnActivity
	state         store.Store
	autoApprove   bool
	attachments   []string
	client        *Client
	cfg           Config
	cfgPath       string
	term          *ui.Terminal
	out           io.Writer
	errOut        io.Writer
	sp            *ui.StreamPrinter
	daemon        *LocalDaemon
	interruptC    <-chan os.Signal

	mu                sync.Mutex
	sessionID         string
	username          string
	userRole          string
	activeRepo        string
	activeBotSlug     string
	activeBotID       string
	activeBotModel    string
	activeThreadID    string
	localWorkspaceID  string
	cloudWorkspaceID  string
	executionMode     string
	localRootDir      string
	activeTurnID      string
	activeTurnRev     int64
	lastFeedSeq       int64
	lastThreadSeq     int64
	lastAssistantText string
	history           []string
	disablePlane1     bool
}

func NewREPL(opts REPLOptions) *REPL {
	out := opts.Out
	if out == nil {
		out = io.Discard
	}
	errOut := opts.ErrOut
	if errOut == nil {
		errOut = out
	}
	term := opts.Term
	if term == nil {
		in := opts.In
		if in == nil {
			in = strings.NewReader("")
		}
		term = ui.NewTerminal(in, out, ^uintptr(0), ^uintptr(0))
	}
	slug := opts.BotSlug
	if slug == "" {
		slug = "main"
	}
	mode := strings.ToUpper(strings.TrimSpace(opts.ExecutionMode))
	if mode == "" {
		mode = "AUTO"
	}
	lang := i18n.NormalizeLang(opts.Config.Lang)
	opts.Config.Lang = lang

	r := &REPL{
		inline:           opts.Inline,
		defaultModel:     opts.DefaultModel,
		modelOverride:    opts.ModelOverride,
		effort:           firstNonEmpty(opts.Config.Effort, "none"),
		wsManual:         opts.WSManual,
		wsBinary:         opts.WSBinary,
		autoApprove:      opts.AutoApprove,
		client:           opts.Client,
		cfg:              opts.Config,
		cfgPath:          opts.ConfigPath,
		term:             term,
		out:              out,
		errOut:           errOut,
		sp:               ui.NewStreamPrinter(term, lang, opts.Config.ShowThinking),
		daemon:           opts.LocalDaemon,
		interruptC:       opts.InterruptCh,
		sessionID:        opts.SessionID,
		activeBotSlug:    slug,
		activeBotID:      opts.BotID,
		activeThreadID:   opts.ThreadID,
		localWorkspaceID: opts.LocalWorkspaceID,
		cloudWorkspaceID: opts.CloudWorkspaceID,
		executionMode:    mode,
		localRootDir:     opts.LocalRootDir,
		disablePlane1:    opts.DisablePlane1,
	}
	if opts.Config.Theme == "edge" || opts.Config.Theme == "sigil" {
		term.SetDisplay("/theme", opts.Config.Theme)
	}
	if opts.Config.Density == "rich" || opts.Config.Density == "compact" || opts.Config.Density == "plain" {
		term.SetDisplay("/density", opts.Config.Density)
	}
	r.seedState()
	return r
}

func (r *REPL) slashCommands() []ui.SlashCommand {
	return []ui.SlashCommand{
		{Name: "/new", Aliases: []string{"/clear"}, Description: "Start a clean new session"},
		{Name: "/resume", Description: "Resume a previous session"},
		{Name: "/model", Aliases: []string{"/models"}, Description: "Select, list, default, or remove models"},
		{Name: "/connect", Description: "Connect an OpenAI-compatible model provider"},
		{Name: "/market", Aliases: []string{"/plugin"}, Description: "Open capability market or manage plugins"},
		{Name: "/skill", Aliases: []string{"/skills"}, Description: "Manage skills: bind, sync local SKILL.md, or install from URL"},
		{Name: "/mcp", Aliases: []string{"/mcps"}, Description: "Manage MCP servers: list, add/install URL, or remove"},
		{Name: "/bot", Aliases: []string{"/bots"}, Description: "Manage bots: list|new|use|rm|progress|hide|unhide|primary"},
		{Name: "/workspace", Aliases: []string{"/ws", "/local", "/cloud"}, Description: "Switch workspace mode: auto|local|cloud|wake-cloud|attach-local"},
		{Name: "/repo", Description: "Manage GitHub/Git repos: list|connect|clone|use|push|pr"},
		{Name: "/inbox", Aliases: []string{"/drawer"}, Description: "Open Needs You approval & question drawer [Ctrl+Y]"},
		{Name: "/permissions", Aliases: []string{"/yolo", "/auto-approve", "/skip-permissions"}, Description: "Toggle thread-scoped auto-approve (non-catastrophic exec) [Shift+Tab]"},
		{Name: "/settings", Aliases: []string{"/config"}, Description: "Configure theme, density, language, thinking & reasoning effort"},
		{Name: "/compact", Description: "Compact active thread context"},
		{Name: "/review", Description: "Trigger read-only code review (--base <ref> | --commit <sha>)"},
		{Name: "/copy", Description: "Copy latest reply to clipboard (OSC-52)"},
		{Name: "/logout", Description: "Sign out, revoke token, and stop local ws-daemon"},
		{Name: "/quit", Aliases: []string{"/exit"}, Description: "Exit lyonbruv"},
	}
}

func (r *REPL) activeWorkspaceID() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.executionMode == "CLOUD" && r.cloudWorkspaceID != "" {
		return r.cloudWorkspaceID
	}
	if r.localWorkspaceID != "" {
		return r.localWorkspaceID
	}
	return r.cloudWorkspaceID
}

func (r *REPL) promptLabel() string {
	r.mu.Lock()
	slug := r.activeBotSlug
	mode := strings.ToLower(r.executionMode)
	r.mu.Unlock()
	if slug == "" {
		slug = "main"
	}
	return fmt.Sprintf("lyonbruv[%s:%s]> ", slug, mode)
}

func (r *REPL) printf(format string, args ...any) {
	_, _ = fmt.Fprintf(r.out, format, args...)
}

func (r *REPL) Run(ctx context.Context) error {
	defer func() { r.daemon.Stop() }()
	if r.client != nil {
		lookup, cancel := context.WithTimeout(ctx, 3*time.Second)
		if caps, err := r.client.GetCapabilities(lookup); err == nil {
			r.defaultModel = firstNonEmpty(r.defaultModel, caps.Routing["default_model"])
		}
		if models, err := r.client.ListModels(lookup); err == nil && len(models) > 0 {
			r.defaultModel = firstNonEmpty(r.defaultModel, models[0].ID)
		}
		cancel()
	}
	r.defaultModel = firstNonEmpty(r.defaultModel, "gateway-managed")
	if r.docked() {
		defer r.term.EnterScreen()()
	}
	cols, _ := r.term.Size()
	density, theme := r.term.Display()
	banner := ui.RenderBanner(ui.BannerInfo{Version: Version, Provider: "Lyon", Model: r.defaultModel, API: "v1.1",
		Workspace: firstNonEmpty(r.localRootDir, "cloud"), Mode: r.executionMode, Sandbox: r.workspaceSummary(), Lang: r.cfg.Lang,
		Width: cols, Theme: theme, Density: density, Docked: r.docked(), Configured: true}, r.term.Color())
	r.printf("%s", banner)

	// Start Plane-1 background session feed SSE subscriber.
	plane1Ctx, cancelPlane1 := context.WithCancel(ctx)
	var plane1WG sync.WaitGroup
	if !r.disablePlane1 && r.sessionID != "" && r.client != nil {
		_, _ = r.roster(ctx)
		_, _ = r.openInbox(ctx)
		feedClient := *r.client
		feedClient.SessionID = r.sessionID
		plane1WG.Add(1)
		go func() {
			defer plane1WG.Done()
			_ = feedClient.StreamUserEvents(plane1Ctx, r.lastFeedSeq, func(evt SessionFeedEvent) error {
				r.mu.Lock()
				r.state.Reduce(store.Event{Kind: evt.Kind, FeedSeq: evt.FeedSeq, ThreadID: evt.ThreadID, Payload: evt.Payload})
				if evt.FeedSeq > r.lastFeedSeq {
					r.lastFeedSeq = evt.FeedSeq
				}
				r.mu.Unlock()
				return nil
			})
		}()
	}
	defer func() {
		cancelPlane1()
		plane1WG.Wait()
	}()

	cmds := r.slashCommands()
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if cloud := r.view().CloudWorkspace.ID; cloud != "" {
			r.cloudWorkspaceID = cloud
		}
		r.term.SetStatus(r.dockStatusLeft(), r.dockStatusRight())
		label := r.promptLabel()
		if r.docked() {
			label = "› "
		}
		line, canceled, eof, err := r.term.ReadPromptDraft(ctx, label, "", cmds, r.history, r.cfg.Lang)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if eof {
			r.printf("%s\n", i18n.T(r.cfg.Lang, "goodbye"))
			return nil
		}
		if canceled {
			continue
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		r.history = append(r.history, line)

		if strings.HasPrefix(line, "/") {
			quit, herr := r.HandleSlashCommand(ctx, line)
			if herr != nil {
				r.printf("error: %v\n", herr)
			}
			if quit {
				r.printf("%s\n", i18n.T(r.cfg.Lang, "goodbye"))
				return nil
			}
			continue
		}

		if err := r.RunTurn(ctx, line); err != nil && !errors.Is(err, context.Canceled) {
			r.printf("error: %v\n", err)
		}
	}
}

// RunTurn submits a prompt to the active thread and streams Plane-2 events until turn completion,
// wiring Ctrl+C (os.Interrupt) to immediately send POST .../control {kind:"CANCEL"}.
func (r *REPL) RunTurn(ctx context.Context, input string) error {
	r.mu.Lock()
	tid := r.activeThreadID
	mode := r.executionMode
	r.mu.Unlock()
	if tid == "" {
		return fmt.Errorf("no active thread; start or attach a session first")
	}

	r.sp.ResetTurn()
	started := time.Now()
	r.startActivity(started)
	defer r.stopActivity()
	target := turnTarget(mode, r.localWorkspaceID, r.cloudWorkspaceID)
	turnResp, err := r.client.SubmitTurn(ctx, tid, SubmitTurnReq{
		TargetWorkspaceID: target, AttachmentArtifactIDs: r.attachments,
		Options:       turnOptionsForModel(r.modelOverride),
		Input:         input,
		ExecutionHint: mode,
	})
	if err != nil {
		return err
	}

	r.mu.Lock()
	r.attachments = nil
	r.state.Reduce(store.UserMessage{Text: input})
	r.state.Reduce(store.Event{Kind: "turn.started", ThreadID: tid, TurnID: turnResp.TurnID, Revision: turnResp.Revision})
	r.activeTurnID = turnResp.TurnID
	if turnResp.Revision > 0 {
		r.activeTurnRev = turnResp.Revision
	}
	cursor := turnResp.Cursor
	if cursor == 0 {
		cursor = r.lastThreadSeq
	}
	r.mu.Unlock()

	turnCtx, cancelTurn := context.WithCancel(ctx)
	defer cancelTurn()

	// Listen for Ctrl+C during active turn execution and immediately send CANCEL control.
	var sigCh <-chan os.Signal
	var ownedSig chan os.Signal
	if r.interruptC != nil {
		sigCh = r.interruptC
	} else {
		ownedSig = make(chan os.Signal, 1)
		signal.Notify(ownedSig, os.Interrupt)
		defer signal.Stop(ownedSig)
		sigCh = ownedSig
	}

	cancelDone := make(chan struct{})
	go func() {
		defer close(cancelDone)
		select {
		case <-turnCtx.Done():
			return
		case <-sigCh:
			ctrlCtx, cCancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cCancel()
			_, _ = r.client.ControlTurn(ctrlCtx, tid, turnResp.TurnID, ControlTurnReq{Kind: "CANCEL"})
			cancelTurn()
		}
	}()

	for {
		err = streamAndRenderThread(turnCtx, r.client, r.sp, r.out, tid, turnResp.TurnID, cursor, true, r)
		if !errors.Is(err, errTurnWaiting) {
			break
		}

		r.setPhase("等待确认…")
		// Turn parked: check whether it needs human input (APPROVAL/QUESTION/MCP_TRUST) or swarm_wait.
		items, lerr := r.openInbox(turnCtx)
		if lerr != nil {
			err = fmt.Errorf("turn waiting — run /inbox to inspect: %w", lerr)
			break
		}
		var threadItems []InboxItem
		for _, it := range items {
			if it.ThreadID == tid {
				threadItems = append(threadItems, it)
			}
		}
		if len(threadItems) == 0 {
			status, checkErr := r.client.waitingStatus(turnCtx, tid, turnResp.TurnID)
			if checkErr != nil {
				err = checkErr
				break
			}
			if status != "WAITING" {
				r.stopActivity()
				if status == "SUCCEEDED" {
					r.sp.Finish()
				}
				err = nil
				break
			}
			r.setPhase("Swarm 后台协作中…")
			if err = sleepContext(turnCtx, 150*time.Millisecond); err != nil {
				break
			}
			r.mu.Lock()
			cursor = r.lastThreadSeq
			r.mu.Unlock()
			continue
		}
		r.stopActivity()
		resolvedAny, rerr := r.resolveInboxItemsInteractive(turnCtx, threadItems)
		if rerr != nil {
			err = rerr
			break
		}
		if !resolvedAny {
			err = nil
			break
		}
		r.startActivity(started)
		r.mu.Lock()
		cursor = r.lastThreadSeq
		r.mu.Unlock()
	}
	cancelTurn()
	<-cancelDone
	r.stopActivity()
	if errors.Is(err, errTurnBlockedUnknown) {
		r.sp.CloseOpenTools("blocked")
	} else if errors.Is(err, context.Canceled) {
		r.sp.CloseOpenTools("cancelled")
	} else {
		r.sp.CloseOpenTools("interrupted")
	}
	if errors.Is(err, context.Canceled) {
		r.sp.Clear()
		r.printf("\n%s\n", i18n.T(r.cfg.Lang, "cancelled"))
	}
	return err
}

// resolveInboxItemsInteractive prompts the user inline inside the REPL for APPROVAL, QUESTION,
// and MCP_TRUST inbox items using the terminal picker widgets, then resolves them so the turn resumes seamlessly.
func (r *REPL) resolveInboxItemsInteractive(ctx context.Context, items []InboxItem) (bool, error) {
	resolvedAny := false
	for _, it := range items {
		var payload map[string]any
		if len(it.PayloadJSON) > 0 {
			_ = json.Unmarshal(it.PayloadJSON, &payload)
		}
		switch it.Kind {
		case "APPROVAL":
			toolName := firstNonEmpty(strField(payload, "tool_name", "tool"), it.Title, "tool")
			detail := formatToolArgs(toolName, payload["args"])
			if detail == "" {
				detail = it.Title
			}
			choice := 0
			var err error
			if !r.autoApprove || !canAutoApprove(it) {
				choice, err = r.term.SelectApprovalContext(ctx, toolName, r.executionMode, detail, r.cfg.Lang)
			}
			if err != nil {
				return resolvedAny, err
			}
			decision := "DENY"
			switch choice {
			case 0:
				decision = "ALLOW_ONCE"
			case 1:
				decision = "ALWAYS_ALLOW_IN_SESSION"
			}
			if _, err := r.client.ResolveInbox(ctx, it.ItemID, ResolveInboxReq{Decision: decision}); err != nil {
				return resolvedAny, fmt.Errorf("resolve approval %s: %w", it.ItemID, err)
			}
			resolvedAny = true

		case "BOT_CREATE_PROPOSAL", "ROUTINE_CREATE_PROPOSAL":
			label := fmt.Sprintf("%s: %s — confirm? [Y/n] ", it.Kind, ui.NormalizePastedText(it.Title))
			answer, cancelled, err := r.term.ReadLineContext(ctx, label, "", false)
			if err != nil {
				return resolvedAny, err
			}
			if cancelled {
				continue
			}
			decision := "DENY"
			switch strings.ToLower(strings.TrimSpace(answer)) {
			case "", "y", "yes":
				decision = "APPROVE"
				if it.Kind == "ROUTINE_CREATE_PROPOSAL" {
					decision = "CONFIRM"
				}
			case "n", "no":
			default:
				r.printf("Expected y or n; left open.\n")
				continue
			}
			if _, err := r.client.ResolveInbox(ctx, it.ItemID, ResolveInboxReq{Decision: decision}); err != nil {
				return resolvedAny, err
			}
			resolvedAny = true
		case "UNKNOWN_RECONCILE":
			r.printf("%s requires admin reconcile.\n", it.ItemID)
			continue
		case "QUESTION", "BOT_ESCALATION":
			question := firstNonEmpty(strField(payload, "question"), it.Title)
			var opts []string
			if rawOpts, ok := payload["options"].([]any); ok {
				for _, o := range rawOpts {
					if s, ok := o.(string); ok && strings.TrimSpace(s) != "" {
						opts = append(opts, s)
					}
				}
			}
			multi, _ := payload["multi_select"].(bool)
			resp, err := r.term.AskQuestionContext(ctx, ui.QuestionRequest{
				Question:    question,
				Options:     opts,
				MultiSelect: multi,
			}, r.cfg.Lang)
			if err != nil {
				return resolvedAny, err
			}
			if resp.Canceled {
				r.printf("[question %s skipped — resolve later with /inbox resolve %s <answer>]\n", it.ItemID, it.ItemID)
				continue
			}
			answer := strings.TrimSpace(resp.Custom)
			if answer == "" && len(resp.Selected) > 0 {
				answer = strings.Join(resp.Selected, ", ")
			}
			if _, err := r.client.ResolveInbox(ctx, it.ItemID, ResolveInboxReq{Answer: answer}); err != nil {
				return resolvedAny, fmt.Errorf("resolve question %s: %w", it.ItemID, err)
			}
			resolvedAny = true

		case "MCP_TRUST":
			cfgSHA := firstNonEmpty(strField(payload, "config_sha256", "config_sha"))
			choice, err := r.term.SelectApprovalContext(ctx, "mcp_trust", "MCP", fmt.Sprintf("%s (sha=%s)", it.Title, cfgSHA), r.cfg.Lang)
			if err != nil {
				return resolvedAny, err
			}
			decision := "REJECT"
			if choice == 0 || choice == 1 {
				decision = "TRUST"
			}
			if _, err := r.client.ResolveInbox(ctx, it.ItemID, ResolveInboxReq{Decision: decision, ConfigSHA256: cfgSHA}); err != nil {
				return resolvedAny, fmt.Errorf("resolve mcp trust %s: %w", it.ItemID, err)
			}
			resolvedAny = true

		default:
			r.printf("\n[Needs You: %s] item_id=%s title=%q — resolve via /inbox resolve %s ...\n", it.Kind, it.ItemID, it.Title, it.ItemID)
			continue
		}
		r.removeInbox(it.ItemID)
	}
	return resolvedAny, nil
}

// HandleSlashCommand executes a single interactive slash command. Returns quit=true on /quit or /exit.
func (r *REPL) HandleSlashCommand(ctx context.Context, raw string) (bool, error) {
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) == 0 {
		return false, nil
	}
	cmd := strings.ToLower(fields[0])
	rest := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), fields[0]))
	args := fields[1:]

	switch cmd {
	case "/theme", "/density", "/effort", "/lang":
		return false, r.preference(ctx, cmd, rest)
	case "/settings", "/config":
		return false, r.handleSettingsCommand(ctx, args)
	case "/permissions", "/yolo", "/auto-approve", "/skip-permissions":
		return false, r.handlePermissionsCommand(args)
	case "/connect":
		r.printf("Interactive provider wizard is available in full-screen TUI (/connect).\nIn inline/CLI mode, run: lyonbruv models connect --name <name> --base-url <url> [--api-key <key>] [--model m1,m2]\n")
		return false, nil
	case "/copy":
		return false, r.handleCopyCommand(ctx)
	case "/new", "/clear":
		return false, r.createNewSession(ctx)
	case "/memory", "/remember", "/forget", "/routine", "/webhook", "/history", "/attach", "/drawer":
		return false, r.accountCommand(ctx, cmd, args, rest)
	case "/quit", "/exit":
		return true, nil
	case "/logout":
		err := r.handleLogoutCommand(ctx)
		return err == nil, err
	case "/account":
		return false, r.handleAccountCommand(ctx)
	case "/repo":
		return false, r.handleRepoCommand(ctx, args)

	case "/", "/help":
		r.printf("%s:\n", i18n.T(r.cfg.Lang, "help_title"))
		for _, sc := range r.slashCommands() {
			r.printf("  %-14s %s\n", sc.Name, sc.Description)
		}
		r.printf("  %-14s %s\n", "/help", "Show this command list (also supports /status, /memory, /turn, /swarm, /attach)")
		return false, nil

	case "/status":
		r.mu.Lock()
		r.printf("Runtime: %s\nSession: %s\nBot: %s (%s)\nThread: %s\nMode: %s\nLocal Workspace: %s\nCloud Workspace: %s\nActive Turn: %s (rev=%d)\n",
			r.cfg.RuntimeURL, r.sessionID, r.activeBotSlug, r.activeBotID, r.activeThreadID,
			r.executionMode, emptyDash(r.localWorkspaceID), emptyDash(r.cloudWorkspaceID),
			emptyDash(r.activeTurnID), r.activeTurnRev)
		r.mu.Unlock()
		return false, nil

	case "/workspace", "/ws":
		return false, r.workspaceCommand(ctx, rest)
	case "/local":
		return false, r.useLocal(ctx, rest)
	case "/cloud":
		return false, r.cloudCommand(ctx, rest)

	case "/bot", "/bots":
		return false, r.handleBotCommand(ctx, args, rest)

	case "/swarm":
		return false, r.handleSwarmCommand(ctx, args)

	case "/inbox":
		return false, r.handleInboxCommand(ctx, args, rest)

	case "/model", "/models":
		return false, r.handleModelCommand(ctx, args)

	case "/turn":
		return false, r.handleTurnCommand(ctx, args)

	case "/steer":
		if rest == "" {
			return false, fmt.Errorf("usage: /steer <text>")
		}
		return false, r.handleTurnSteer(ctx, rest)

	case "/pause":
		return false, r.handleTurnPause(ctx)

	case "/resume":
		return false, r.handleResumeSessionCommand(ctx, args)

	case "/review":
		prompt := reviewPrompt(args)
		return false, r.RunTurn(ctx, prompt)

	case "/compact":
		r.mu.Lock()
		tid := r.activeThreadID
		r.mu.Unlock()
		if tid == "" {
			return false, fmt.Errorf("no active thread")
		}
		resp, err := r.client.CompactThread(ctx, tid)
		if err != nil {
			return false, err
		}
		r.printf("Compaction queued (thread=%s status=%s)\n", tid, emptyDash(resp.Status))
		return false, nil

	case "/snapshot":
		wid := r.activeWorkspaceID()
		if wid == "" {
			return false, fmt.Errorf("no active workspace")
		}
		snap, err := r.client.CreateSnapshot(ctx, wid)
		if err != nil {
			return false, err
		}
		r.printf("Snapshot created: %s (workspace=%s status=%s)\n", snap.SnapshotID, wid, emptyDash(snap.Status))
		return false, nil

	case "/skill", "/skills":
		return false, r.handleSkillCommand(ctx, args, rest)

	case "/mcp", "/mcps":
		return false, r.handleMCPCommand(ctx, args)

	case "/market", "/plugin":
		return false, r.handleMarketCommand(ctx, args)

	case "/thinking":
		if len(args) > 0 {
			switch strings.ToLower(args[0]) {
			case "on", "true", "1":
				r.cfg.ShowThinking = true
			case "off", "false", "0":
				r.cfg.ShowThinking = false
			default:
				return false, fmt.Errorf("usage: /thinking [on|off]")
			}
		} else {
			r.cfg.ShowThinking = !r.cfg.ShowThinking
		}
		r.sp = ui.NewStreamPrinter(r.term, r.cfg.Lang, r.cfg.ShowThinking)
		if err := r.persistPreferences(func(c *Config) { c.ShowThinking = r.cfg.ShowThinking }); err != nil {
			return false, err
		}
		if r.cfg.ShowThinking {
			r.printf("%s\n", i18n.T(r.cfg.Lang, "thinking_switched_on"))
		} else {
			r.printf("%s\n", i18n.T(r.cfg.Lang, "thinking_switched_off"))
		}
		return false, nil

	default:
		return false, fmt.Errorf("unknown command %q (type /help for commands)", cmd)
	}
}

func botProfileModel(profileJSON json.RawMessage) string {
	if len(profileJSON) == 0 {
		return ""
	}
	var prof struct {
		Model string `json:"model"`
	}
	if json.Unmarshal(profileJSON, &prof) == nil {
		return strings.TrimSpace(prof.Model)
	}
	return ""
}

func (r *REPL) handlePermissionsCommand(args []string) error {
	if len(args) > 0 {
		switch strings.ToLower(args[0]) {
		case "on", "true", "1", "enable":
			r.autoApprove = true
		case "off", "false", "0", "disable":
			r.autoApprove = false
		default:
			return fmt.Errorf("usage: /permissions [on|off]")
		}
	} else {
		r.autoApprove = !r.autoApprove
	}
	if r.autoApprove {
		r.printf("Auto-approve (skip-permissions) enabled for current thread (non-catastrophic APPROVAL only).\n")
	} else {
		r.printf("Auto-approve (skip-permissions) disabled.\n")
	}
	return nil
}

func (r *REPL) handleSettingsCommand(ctx context.Context, args []string) error {
	density, theme := r.term.Display()
	if len(args) == 0 {
		r.printf("Settings:\n  theme: %s\n  density: %s\n  lang: %s\n  thinking: %t\n  effort: %s\n",
			theme, density, r.cfg.Lang, r.cfg.ShowThinking, firstNonEmpty(r.effort, "none"))
		return nil
	}
	key := strings.ToLower(args[0])
	val := ""
	if len(args) > 1 {
		val = args[1]
	}
	switch key {
	case "theme", "density", "lang", "effort":
		return r.preference(ctx, "/"+key, val)
	case "thinking", "show_thinking":
		_, err := r.HandleSlashCommand(ctx, strings.TrimSpace("/thinking "+val))
		return err
	default:
		return fmt.Errorf("usage: /settings [theme|density|lang|thinking|effort <value>]")
	}
}

func (r *REPL) handleCopyCommand(ctx context.Context) error {
	r.mu.Lock()
	text := strings.TrimSpace(r.lastAssistantText)
	tid := r.activeThreadID
	r.mu.Unlock()
	if text == "" && r.client != nil && tid != "" {
		if msgs, err := r.client.GetThreadHistory(ctx, tid, 0, 30); err == nil {
			for i := len(msgs) - 1; i >= 0; i-- {
				if msgs[i].Role == "assistant" {
					if t := strings.TrimSpace(firstNonEmpty(msgs[i].Text, msgs[i].Content)); t != "" {
						text = t
						break
					}
				}
			}
		}
	}
	if text == "" {
		r.printf("No reply available to copy yet.\n")
		return nil
	}
	seq := "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte(text)) + "\x07"
	if r.term != nil && r.term.TTY() {
		r.printf("%s", seq)
	}
	r.printf("Copied latest reply (%d chars).\n", len([]rune(text)))
	return nil
}

func (r *REPL) handleModelCommand(ctx context.Context, args []string) error {
	if len(args) > 0 {
		switch strings.ToLower(args[0]) {
		case "list":
			models, err := r.client.ListModels(ctx)
			if err != nil {
				return err
			}
			if len(models) == 0 {
				r.printf("No models available.\n")
				return nil
			}
			for _, m := range models {
				mark := " "
				if m.IsDefault {
					mark = "★"
				}
				r.printf("  %s %s (%s / %s)\n", mark, m.ID, emptyDash(m.Provider), emptyDash(m.API))
			}
			return nil
		case "default":
			if len(args) < 2 {
				return fmt.Errorf("usage: /model default <model_id>")
			}
			target := args[1]
			if err := r.client.SetDefaultModel(ctx, target); err != nil {
				return err
			}
			r.mu.Lock()
			r.defaultModel = target
			r.mu.Unlock()
			r.printf("Default model set to %s\n", target)
			return nil
		case "rm", "delete":
			if len(args) < 2 {
				return fmt.Errorf("usage: /model rm <model_id>")
			}
			target := args[1]
			if err := r.client.DeleteModel(ctx, target); err != nil {
				return err
			}
			r.printf("Removed model %s\n", target)
			return nil
		}
	}

	models, err := r.client.ListModels(ctx)
	if err != nil {
		return err
	}
	if len(args) == 0 && r.term.TTY() && len(models) > 0 {
		var items []ui.SelectItem
		curModel := firstNonEmpty(r.activeBotModel, r.defaultModel)
		for _, m := range models {
			items = append(items, ui.SelectItem{Label: m.ID, Value: m.ID, Description: strings.TrimSpace(m.Provider + " " + m.API), Selected: m.ID == curModel})
		}
		_, item, cancel, err := r.term.SelectOne("/model", items, false)
		if err != nil || cancel {
			return err
		}
		args = []string{item.Value}
	}
	if len(args) > 0 {
		if r.activeBotID == "" {
			return errors.New("no active bot")
		}
		target := args[0]
		if _, err := r.client.PatchBot(ctx, r.activeBotID, PatchBotReq{Model: target}); err != nil {
			return err
		}
		r.mu.Lock()
		r.activeBotModel = target
		r.defaultModel = target
		r.modelOverride = ""
		r.mu.Unlock()
		r.printf("%s\n", i18n.T(r.cfg.Lang, "models_switched", target))
		return nil
	}
	if len(models) == 0 {
		r.printf("No models available.\n")
		return nil
	}
	for _, m := range models {
		r.printf("  - %s (%s / %s)\n", m.ID, emptyDash(m.Provider), emptyDash(m.API))
	}
	return nil
}

func (r *REPL) handleTurnCommand(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: /turn resume [revision] | /turn pause | /turn steer <text>")
	}
	switch strings.ToLower(args[0]) {
	case "resume":
		return r.handleTurnResume(ctx, args[1:])
	case "pause":
		return r.handleTurnPause(ctx)
	case "steer":
		if len(args) < 2 {
			return fmt.Errorf("usage: /turn steer <text>")
		}
		return r.handleTurnSteer(ctx, strings.Join(args[1:], " "))
	default:
		return fmt.Errorf("usage: /turn resume [revision] | /turn pause | /turn steer <text>")
	}
}

func (r *REPL) handleTurnSteer(ctx context.Context, text string) error {
	tid, turnID, err := r.resolveActiveTurn(ctx)
	if err != nil {
		return fmt.Errorf("no active turn to steer")
	}
	resp, err := r.client.ControlTurn(ctx, tid, turnID, ControlTurnReq{Kind: "STEER", Text: text})
	if err != nil {
		return err
	}
	r.printf("Steer accepted (turn=%s status=%s)\n", turnID, emptyDash(resp.Status))
	return nil
}

func (r *REPL) handleTurnPause(ctx context.Context) error {
	tid, turnID, err := r.resolveActiveTurn(ctx)
	if err != nil {
		return fmt.Errorf("no active turn to pause")
	}
	resp, err := r.client.ControlTurn(ctx, tid, turnID, ControlTurnReq{Kind: "PAUSE"})
	if err != nil {
		return err
	}
	r.mu.Lock()
	if resp.Revision > 0 {
		r.activeTurnRev = resp.Revision
	}
	r.mu.Unlock()
	r.printf("Turn paused (turn=%s revision=%d)\n", turnID, resp.Revision)
	return nil
}

func (r *REPL) handleTurnResume(ctx context.Context, args []string) error {
	tid, turnID, err := r.resolveActiveTurn(ctx)
	if err != nil {
		return fmt.Errorf("no active turn to resume")
	}
	r.mu.Lock()
	rev := r.activeTurnRev
	r.mu.Unlock()
	if len(args) > 0 {
		parsed, err := strconv.ParseInt(args[0], 10, 64)
		if err != nil {
			return fmt.Errorf("usage: /turn resume <revision>")
		}
		rev = parsed
	}
	resp, err := r.client.ControlTurn(ctx, tid, turnID, ControlTurnReq{Kind: "RESUME", ExpectedRevision: rev})
	if err != nil {
		return err
	}
	r.printf("Turn resumed (turn=%s revision=%d status=%s)\n", turnID, resp.Revision, emptyDash(resp.Status))
	return nil
}

func (r *REPL) createNewSession(ctx context.Context) error {
	r.mu.Lock()
	mode := r.executionMode
	localRoot := r.localRootDir
	modelOverride := r.modelOverride
	r.mu.Unlock()

	kind := "LOCAL"
	if mode == "CLOUD" {
		kind = "CLOUD"
	}
	req := CreateSessionReq{
		ExecutionMode: kind,
		OSArch:        runtime.GOOS + "/" + runtime.GOARCH,
		WakeCloud:     kind == "CLOUD",
		LocalRootHint: localRoot,
		Model:         modelOverride,
	}
	resp, err := r.client.CreateSession(ctx, req)
	if err != nil {
		return fmt.Errorf("create new session: %w", err)
	}
	sid := resp.GetSessionID()
	bid := resp.GetBotID()
	tid := resp.GetThreadID()
	slug := "main"
	botModel := ""
	if (bid == "" || tid == "") && sid != "" {
		if bots, berr := r.client.ListBots(ctx, sid); berr == nil {
			for _, b := range bots {
				if b.IsPrimary || bid == "" {
					bid, slug, tid = b.BotID, firstNonEmpty(b.Slug, "main"), firstNonEmpty(b.MainThreadID, b.ThreadID)
					botModel = botProfileModel(b.ProfileJSON)
					if b.IsPrimary {
						break
					}
				}
			}
		}
	}
	r.mu.Lock()
	r.sessionID = sid
	r.activeBotID = bid
	r.activeBotSlug = slug
	r.activeBotModel = botModel
	r.activeThreadID = tid
	r.activeTurnID = ""
	r.activeTurnRev = 0
	r.lastThreadSeq = 0
	r.lastAssistantText = ""
	r.attachments = nil
	r.autoApprove = false
	if resp.CloudWorkspaceID != "" {
		r.cloudWorkspaceID = resp.CloudWorkspaceID
	} else if resp.Session != nil && resp.Session.CloudWorkspaceID != "" {
		r.cloudWorkspaceID = resp.Session.CloudWorkspaceID
	}
	r.state = store.Store{}
	r.seedState()
	wsID := firstNonEmpty(r.localWorkspaceID, r.cloudWorkspaceID)
	r.mu.Unlock()

	if localRoot != "" && sid != "" {
		saveWorkspaceSession(localRoot, workspaceSessionEntry{SessionID: sid, BotID: bid, ThreadID: tid, WorkspaceID: wsID})
	}
	r.printf("Started new session %s (thread=%s)\n", sid, tid)
	return nil
}

func (r *REPL) handleResumeSessionCommand(ctx context.Context, args []string) error {
	if len(args) == 0 {
		sessions, err := r.client.ListSessions(ctx)
		if err != nil {
			return err
		}
		if len(sessions) == 0 {
			r.printf("No historical sessions found. Run /new to start one.\n")
			return nil
		}
		if r.term.TTY() {
			items := make([]ui.SelectItem, 0, len(sessions))
			for _, s := range sessions {
				ts := ""
				if !s.CreatedAt.IsZero() {
					ts = s.CreatedAt.Local().Format("2006-01-02 15:04")
				}
				preview := strings.TrimSpace(s.Preview)
				if preview == "" {
					preview = "(empty session)"
				}
				items = append(items, ui.SelectItem{
					Label:       preview,
					Description: strings.TrimSpace(ts + "  (" + s.SessionID + ")"),
					Value:       s.SessionID,
					Selected:    s.SessionID == r.sessionID,
				})
			}
			_, chosen, cancel, err := r.term.SelectOne("/resume", items, false)
			if err != nil || cancel {
				return err
			}
			return r.resumeSession(ctx, chosen.Value)
		}
		for _, s := range sessions {
			ts := ""
			if !s.CreatedAt.IsZero() {
				ts = s.CreatedAt.Local().Format("2006-01-02 15:04")
			}
			preview := strings.TrimSpace(s.Preview)
			if preview != "" {
				r.printf("  - %s · %s (%s)\n", preview, ts, s.SessionID)
			} else {
				r.printf("  - %s (%s) %s\n", s.SessionID, emptyDash(s.Status), ts)
			}
		}
		return nil
	}
	return r.resumeSession(ctx, args[0])
}

func (r *REPL) resumeSession(ctx context.Context, sessionID string) error {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return fmt.Errorf("usage: /resume <session_id>")
	}
	bots, err := r.client.ListBots(ctx, sessionID)
	if err != nil {
		return fmt.Errorf("resume session %s: %w", sessionID, err)
	}
	if len(bots) == 0 {
		return fmt.Errorf("session %s has no bots", sessionID)
	}
	chosen := bots[0]
	for _, b := range bots {
		if b.IsPrimary {
			chosen = b
			break
		}
	}
	tid := firstNonEmpty(chosen.MainThreadID, chosen.ThreadID)
	r.mu.Lock()
	r.sessionID = sessionID
	r.activeBotID = chosen.BotID
	r.activeBotSlug = firstNonEmpty(chosen.Slug, "main")
	r.activeBotModel = botProfileModel(chosen.ProfileJSON)
	r.activeThreadID = tid
	r.activeTurnID = ""
	r.activeTurnRev = 0
	r.lastThreadSeq = 0
	r.lastAssistantText = ""
	r.attachments = nil
	r.autoApprove = false
	r.state = store.Store{}
	r.seedState()
	localRoot := r.localRootDir
	wsID := firstNonEmpty(r.localWorkspaceID, r.cloudWorkspaceID)
	r.mu.Unlock()

	if localRoot != "" {
		saveWorkspaceSession(localRoot, workspaceSessionEntry{SessionID: sessionID, BotID: chosen.BotID, ThreadID: tid, WorkspaceID: wsID})
	}
	r.printf("Resumed session %s (bot=%s thread=%s)\n", sessionID, chosen.Slug, tid)
	return nil
}

func (r *REPL) switchBot(ctx context.Context, b Bot) error {
	b.ThreadID = firstNonEmpty(b.MainThreadID, b.ThreadID)
	// Keep the primary bot bound to the local project thread when attached locally,
	// while peer bots always open their canonical main thread where cross-bot tasks run.
	if b.IsPrimary && r.executionMode != "CLOUD" && r.localWorkspaceID != "" {
		var err error
		b.ThreadID, err = r.client.localThread(ctx, b.BotID, r.sessionID, b.ThreadID, r.localRootDir)
		if err != nil {
			return err
		}
	}
	r.mu.Lock()
	prevThread := r.activeThreadID
	r.updateBot(b)
	r.activeBotSlug = b.Slug
	r.activeBotID = b.BotID
	r.activeBotModel = botProfileModel(b.ProfileJSON)
	r.activeThreadID = b.ThreadID
	r.state.Reduce(store.SelectBot{BotID: b.BotID})
	v := r.state.Snapshot()
	r.activeTurnRev, r.lastThreadSeq = v.ActiveTurnRev, v.Cursor
	if b.ThreadID != prevThread {
		r.activeTurnID = ""
		r.autoApprove = false
	} else {
		r.activeTurnID = v.ActiveTurnID
	}
	r.mu.Unlock()
	r.printf("Switched active bot to %s (thread=%s)\n", b.Slug, b.ThreadID)
	return nil
}

func (r *REPL) handleBotCommand(ctx context.Context, args []string, rest string) error {
	if len(args) == 0 || strings.ToLower(args[0]) == "list" {
		bots, err := r.roster(ctx)
		if err != nil {
			return err
		}
		if len(bots) == 0 {
			r.printf("No bots in session %s.\n", r.sessionID)
			return nil
		}
		if len(args) == 0 && len(bots) > 1 && r.term.TTY() {
			var choices []ui.SelectItem
			for _, b := range bots {
				choices = append(choices, ui.SelectItem{Label: b.Slug, Value: b.BotID, Description: b.LifecycleStatus, Selected: b.BotID == r.activeBotID})
			}
			idx, _, cancel, err := r.term.SelectOne("/bot", choices, false)
			if err != nil || cancel {
				return err
			}
			return r.switchBot(ctx, bots[idx])
		}
		r.mu.Lock()
		activeSlug := r.activeBotSlug
		r.mu.Unlock()
		for _, b := range bots {
			mark := " "
			if b.Slug == activeSlug {
				mark = "*"
			}
			r.printf("%s %-14s id=%s thread=%s status=%s primary=%t hidden=%t Swarm %d\n", mark, b.Slug, b.BotID, b.ThreadID, emptyDash(b.LifecycleStatus), b.IsPrimary, b.Hidden, b.ActiveSwarmCount)
		}
		return nil
	}

	sub := strings.ToLower(args[0])
	switch sub {
	case "hide", "unhide", "primary":
		if len(args) != 2 {
			return fmt.Errorf("usage: /bot %s <slug>", sub)
		}
		id, err := r.resolveBotID(ctx, args[1])
		if err != nil {
			return err
		}
		hidden := sub == "hide"
		if sub == "primary" {
			err = r.client.SetPrimaryBot(ctx, id)
		} else {
			_, err = r.client.PatchBot(ctx, id, PatchBotReq{Hidden: &hidden})
		}
		if err != nil {
			return err
		}
		r.mu.Lock()
		for _, b := range r.state.Snapshot().Bots {
			if sub == "primary" {
				r.updateBot(map[string]any{"bot_id": b.ID, "is_primary": b.ID == id})
			} else if b.ID == id {
				r.updateBot(map[string]any{"bot_id": id, "hidden": hidden})
			}
		}
		r.mu.Unlock()
		r.printf("Bot %s: %s\n", args[1], sub)
		return nil
	case "new":
		if len(args) < 2 {
			return fmt.Errorf("usage: /bot new <slug> [prompt]")
		}
		slug := args[1]
		prompt := ""
		if idx := strings.Index(rest, slug); idx >= 0 {
			prompt = strings.TrimSpace(rest[idx+len(slug):])
		}
		bot, err := r.client.CreateBot(ctx, r.sessionID, CreateBotReq{
			Slug:         slug,
			Instructions: prompt,
		})
		if err != nil {
			return err
		}
		r.printf("Created bot %s (id=%s thread=%s)\n", bot.Slug, bot.BotID, bot.ThreadID)
		return nil

	case "use":
		if len(args) < 2 {
			return fmt.Errorf("usage: /bot use <slug>")
		}
		target := args[1]
		bots, err := r.roster(ctx)
		if err != nil {
			return err
		}
		for _, b := range bots {
			if b.Slug == target || b.BotID == target {
				return r.switchBot(ctx, b)
			}
		}
		return fmt.Errorf("bot %q not found in session %s", target, r.sessionID)

	case "rm":
		if len(args) < 2 {
			return fmt.Errorf("usage: /bot rm <slug>")
		}
		botID, err := r.resolveBotID(ctx, args[1])
		if err != nil {
			return err
		}
		if err := r.client.DeleteBot(ctx, botID); err != nil {
			return err
		}
		r.printf("Removal triggered for bot %s (%s)\n", args[1], botID)
		r.mu.Lock()
		wasActive := r.activeBotID == botID
		r.mu.Unlock()
		if wasActive {
			if bots, rerr := r.roster(ctx); rerr == nil {
				var fallback *Bot
				for i := range bots {
					if bots[i].BotID == botID {
						continue
					}
					if bots[i].IsPrimary {
						fallback = &bots[i]
						break
					}
					if fallback == nil {
						fallback = &bots[i]
					}
				}
				if fallback != nil {
					_ = r.switchBot(ctx, *fallback)
				}
			}
		}
		return nil

	case "progress":
		if len(args) < 2 {
			return fmt.Errorf("usage: /bot progress <slug>")
		}
		botID, err := r.resolveBotID(ctx, args[1])
		if err != nil {
			return err
		}
		prog, err := r.client.GetBotProgress(ctx, botID)
		if err != nil {
			return err
		}
		summary := prog.Summary
		if summary == "" && len(prog.ProgressJSON) > 0 {
			summary = string(prog.ProgressJSON)
		} else if summary == "" && len(prog.Progress) > 0 {
			summary = string(prog.Progress)
		}
		r.printf("Bot %s (%s): status=%s %s\n", emptyDash(prog.Slug), botID, emptyDash(firstNonEmpty(prog.LifecycleStatus, prog.Status)), summary)
		return nil

	default:
		return fmt.Errorf("usage: /bot list|new|use|rm|progress|hide|unhide|primary")
	}
}

func (r *REPL) resolveActiveTurn(ctx context.Context) (string, string, error) {
	r.mu.Lock()
	tid, turnID := r.activeThreadID, r.activeTurnID
	r.mu.Unlock()
	if tid == "" {
		return "", "", fmt.Errorf("no active thread")
	}
	if turnID != "" {
		return tid, turnID, nil
	}
	snap, err := r.client.GetThreadSnapshot(ctx, tid)
	if err != nil || snap == nil || snap.TurnID == "" {
		return "", "", fmt.Errorf("no active turn")
	}
	r.mu.Lock()
	r.activeTurnID = snap.TurnID
	if snap.Revision > 0 {
		r.activeTurnRev = snap.Revision
	}
	r.mu.Unlock()
	return tid, snap.TurnID, nil
}

func (r *REPL) resolveBotID(ctx context.Context, slugOrID string) (string, error) {
	bots, err := r.roster(ctx)
	if err != nil {
		return "", err
	}
	for _, b := range bots {
		if b.Slug == slugOrID || b.BotID == slugOrID {
			return b.BotID, nil
		}
	}
	return slugOrID, nil
}

func (r *REPL) handleSwarmCommand(ctx context.Context, args []string) error {
	wid := r.activeWorkspaceID()
	if wid == "" {
		return fmt.Errorf("no active workspace")
	}
	if len(args) == 0 || strings.ToLower(args[0]) == "list" {
		mounts, err := r.client.ListWorktrees(ctx, wid)
		if err != nil {
			return err
		}
		if len(mounts) == 0 {
			r.printf("No active swarm worktrees on workspace %s.\n", wid)
			return nil
		}
		for _, m := range mounts {
			role := firstNonEmpty(m.RoleDesc, m.Alias, m.MountID)
			summary := firstNonEmpty(m.SummaryText, m.WorktreeRelPath)
			r.sp.OnWorkerProgress(role, firstNonEmpty(m.Status, "ACTIVE"), fmt.Sprintf("mount=%s %s", m.MountID, summary))
		}
		return nil
	}
	sub := strings.ToLower(args[0])
	if len(args) < 2 {
		return fmt.Errorf("usage: /swarm %s <mount_id>", sub)
	}
	mid := args[1]
	switch sub {
	case "merge":
		resp, err := r.client.MergeWorktree(ctx, wid, mid)
		if err != nil {
			return err
		}
		r.printf("Merged worktree %s (status=%s %s)\n", mid, emptyDash(resp.Status), resp.Summary)
		return nil
	case "discard":
		resp, err := r.client.DiscardWorktree(ctx, wid, mid)
		if err != nil {
			return err
		}
		r.printf("Discarded worktree %s (status=%s)\n", mid, emptyDash(resp.Status))
		return nil
	default:
		return fmt.Errorf("usage: /swarm [list|merge <mount_id>|discard <mount_id>]")
	}
}

func (r *REPL) handleInboxCommand(ctx context.Context, args []string, rest string) error {
	if len(args) == 0 || strings.ToLower(args[0]) == "list" {
		items, err := r.openInbox(ctx)
		if err != nil {
			return err
		}
		if len(items) == 0 {
			r.printf("No open inbox items.\n")
			return nil
		}
		if len(args) == 0 && r.term.TTY() {
			_, err := r.resolveInboxItemsInteractive(ctx, items)
			return err
		}
		for _, it := range items {
			r.printf("  [%s] %s (%s) — %s\n", it.Kind, it.ItemID, it.Status, it.Title)
		}
		return nil
	}
	if strings.ToLower(args[0]) != "resolve" || len(args) < 3 {
		return fmt.Errorf("usage: /inbox resolve <item_id> <ALLOW_ONCE|ALWAYS_ALLOW_IN_SESSION|DENY|TRUST|REJECT|answer...>")
	}
	itemID := args[1]
	payloadStr := strings.TrimSpace(rest)
	if idx := strings.Index(payloadStr, itemID); idx >= 0 {
		payloadStr = strings.TrimSpace(payloadStr[idx+len(itemID):])
	}
	req := buildInboxResolveReq(payloadStr)
	resp, err := r.client.ResolveInbox(ctx, itemID, req)
	if err != nil {
		return err
	}
	r.printf("Resolved inbox item %s (status=%s)\n", itemID, emptyDash(firstNonEmpty(resp.Status, "RESOLVED")))
	r.removeInbox(itemID)
	return nil
}

func buildInboxResolveReq(arg string) ResolveInboxReq {
	parts := strings.Fields(arg)
	if len(parts) == 0 {
		return ResolveInboxReq{}
	}
	upper := strings.ToUpper(parts[0])
	switch upper {
	case "ALLOW_ONCE", "ALWAYS_ALLOW_IN_SESSION", "DENY", "TRUST", "REJECT", "APPROVE", "CONFIRM":
		req := ResolveInboxReq{Decision: upper}
		rem := strings.TrimSpace(strings.TrimPrefix(arg, parts[0]))
		if strings.HasPrefix(rem, "sha256:") || (len(rem) == 64 && isHex(rem)) {
			req.ConfigSHA256 = strings.TrimPrefix(rem, "sha256:")
		} else if rem != "" {
			req.Comment = rem
		}
		return req
	default:
		return ResolveInboxReq{Answer: arg}
	}
}

func isHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return len(s) > 0
}

func (r *REPL) handleSkillCommand(ctx context.Context, args []string, rest string) error {
	if len(args) == 0 || strings.ToLower(args[0]) == "list" {
		r.mu.Lock()
		botID := r.activeBotID
		localRoot := r.localRootDir
		r.mu.Unlock()
		skills, err := r.client.ListSkillsForBot(ctx, botID)
		if err != nil {
			return err
		}
		locals := DiscoverLocalSkills(localRoot)
		if len(skills) == 0 && len(locals) == 0 {
			r.printf("%s\n", i18n.T(r.cfg.Lang, "no_skills"))
			r.printf("Tip: /skill install <url> · /skill add <path/to/SKILL.md> · /skill sync · /market\n")
			return nil
		}
		for _, s := range skills {
			desc := firstNonEmpty(s.Description, s.Summary)
			mode := firstNonEmpty(s.BindMode, s.Mode)
			if mode != "" {
				r.printf("  - %s [%s] — %s\n", s.Name, mode, desc)
			} else if s.Version != "" {
				r.printf("  - %s@%s — %s\n", s.Name, s.Version, desc)
			} else {
				r.printf("  - %s — %s\n", s.Name, desc)
			}
		}
		for _, l := range locals {
			r.printf("  - %s [LOCAL · %s] — %s\n", l.Name, l.SourceDir, l.Description)
		}
		r.printf("Tip: /skill install <url> · /skill add <path/to/SKILL.md> · /skill sync\n")
		return nil
	}
	sub := strings.ToLower(args[0])
	switch sub {
	case "install":
		if len(args) < 2 {
			return fmt.Errorf("usage: /skill install <url|github:owner/repo>")
		}
		rawURL := strings.TrimSpace(args[1])
		req := MarketInstallReq{RequestID: NewUUIDv7()}
		if strings.HasPrefix(strings.ToLower(rawURL), "http://") || strings.HasPrefix(strings.ToLower(rawURL), "https://") {
			req.SourceURL = rawURL
		} else if strings.HasPrefix(strings.ToLower(rawURL), "github:") || strings.Contains(rawURL, "/") {
			if !strings.HasPrefix(strings.ToLower(rawURL), "github:") {
				rawURL = "github:" + rawURL
			}
			req.GitHubRef = rawURL
		} else {
			req.SourceURL = rawURL
		}
		resp, err := r.client.InstallMarketPackage(ctx, req)
		if err != nil {
			return err
		}
		r.printf("Installed skill package %s (skills=%d)\n", firstNonEmpty(resp.Package.DisplayName, resp.Package.PackageID), resp.SkillsCount)
		return nil
	case "add":
		if len(args) < 2 {
			return fmt.Errorf("usage: /skill add <path/to/SKILL.md>")
		}
		srcPath := strings.TrimSpace(strings.TrimPrefix(rest, args[0]))
		sk, err := ParseLocalSkillFile(srcPath, "")
		if err != nil {
			return err
		}
		resp, err := r.client.CreateSkillV2(ctx, CreateSkillV2Req{
			Name:          sk.Name,
			Slug:          sk.Slug,
			Description:   sk.Description,
			BodyMD:        sk.BodyMD,
			DefaultGlobal: true,
			Source:        "USER",
		})
		if err != nil {
			return err
		}
		r.printf("Imported skill %s (id=%s rev=%d)\n", sk.Name, emptyDash(resp.SkillID), resp.Revision)
		return nil
	case "sync":
		r.mu.Lock()
		localRoot := r.localRootDir
		r.mu.Unlock()
		locals := DiscoverLocalSkills(localRoot)
		if len(locals) == 0 {
			r.printf("No local SKILL.md files found under .agents/skills, .lyon/skills, or ~/.config/lyonbruv/skills.\n")
			return nil
		}
		synced := 0
		for _, sk := range locals {
			if _, err := r.client.CreateSkillV2(ctx, CreateSkillV2Req{
				Name:          sk.Name,
				Slug:          sk.Slug,
				Description:   sk.Description,
				BodyMD:        sk.BodyMD,
				DefaultGlobal: true,
				Source:        "USER",
			}); err != nil {
				return fmt.Errorf("sync skill %s: %w", sk.Name, err)
			}
			synced++
		}
		r.printf("Synced %d local skill(s) to Lyon.\n", synced)
		return nil
	case "publish":
		if len(args) < 4 {
			return fmt.Errorf("usage: /skill publish <name> <version> <summary>")
		}
		name := args[1]
		ver := args[2]
		summary := strings.Join(args[3:], " ")
		if idx := strings.Index(rest, ver); idx >= 0 {
			if tail := strings.TrimSpace(rest[idx+len(ver):]); tail != "" {
				summary = tail
			}
		}
		sk, err := r.client.PublishSkill(ctx, PublishSkillReq{
			Name:    name,
			Version: ver,
			Summary: summary,
		})
		if err != nil {
			return err
		}
		r.printf("Published skill %s@%s (id=%s)\n", sk.Name, sk.Version, emptyDash(sk.SkillID))
		return nil
	}
	return fmt.Errorf("usage: /skill [list | install <url> | add <path/to/SKILL.md> | sync | publish <name> <version> <summary>]")
}

func (r *REPL) handleMCPCommand(ctx context.Context, args []string) error {
	if len(args) == 0 || strings.ToLower(args[0]) == "list" {
		servers, err := r.client.ListMCPServers(ctx)
		if err != nil {
			// Fallback to legacy workspace status if /v1/mcp/servers is unavailable on older server
			if isNotFoundErr(err) {
				if wid := r.activeWorkspaceID(); wid != "" {
					return r.handleMCPCommand(ctx, []string{"status"})
				}
			}
			return err
		}
		if len(servers) == 0 {
			r.printf("%s\n", i18n.T(r.cfg.Lang, "no_mcp"))
			r.printf("Tip: /mcp add <url> [name] · /mcp install <url> · /market\n")
			return nil
		}
		for _, srv := range servers {
			st := "enabled"
			if !srv.Enabled {
				st = "disabled"
			}
			r.printf("  - %s (%s · %s · %s) %s\n", srv.Name, emptyDash(srv.Transport), emptyDash(srv.EffectivePlacement), st, srv.EndpointURL)
		}
		r.printf("Tip: /mcp add <url> [name] · /mcp install <url> · /mcp rm <id>\n")
		return nil
	}
	sub := strings.ToLower(args[0])
	switch sub {
	case "status":
		wid := r.activeWorkspaceID()
		if wid == "" {
			return fmt.Errorf("no active workspace")
		}
		st, err := r.client.GetMCPStatus(ctx, wid)
		if err != nil {
			return err
		}
		r.printf("MCP workspace=%s trusted=%v servers=%d\n", wid, st.Trusted, len(st.Servers))
		for _, srv := range st.Servers {
			r.printf("  - %s (%s) status=%s tools=%d\n", srv.Name, emptyDash(srv.Transport), emptyDash(srv.Status), srv.ToolCount)
		}
		r.printf("Tip: /mcp add <url> [name] · /mcp install <url>\n")
		return nil
	case "add":
		if len(args) < 2 {
			return fmt.Errorf("usage: /mcp add <url> [name]")
		}
		rawURL := strings.TrimSpace(args[1])
		name := ""
		if len(args) >= 3 {
			name = strings.TrimSpace(args[2])
		}
		resp, err := r.client.InstallMarketPackage(ctx, MarketInstallReq{
			RequestID: NewUUIDv7(),
			MCPURL:    rawURL,
			MCPName:   name,
		})
		if err != nil {
			return err
		}
		r.printf("Connected MCP server %s (%s)\n", firstNonEmpty(resp.Package.DisplayName, name, rawURL), resp.Package.PackageID)
		return nil
	case "install":
		if len(args) < 2 {
			return fmt.Errorf("usage: /mcp install <url> [name]")
		}
		rawURL := strings.TrimSpace(args[1])
		name := ""
		if len(args) >= 3 {
			name = strings.TrimSpace(args[2])
		}
		resp, err := r.client.InstallMarketPackage(ctx, MarketInstallReq{
			RequestID: NewUUIDv7(),
			SourceURL: rawURL,
			MCPName:   name,
		})
		if err != nil {
			return err
		}
		r.printf("Installed MCP package %s (%s)\n", firstNonEmpty(resp.Package.DisplayName, name, resp.Package.PackageID), resp.Package.PackageID)
		return nil
	case "rm", "delete", "remove":
		if len(args) < 2 {
			return fmt.Errorf("usage: /mcp rm <server_id>")
		}
		if err := r.client.DeleteMCPServer(ctx, args[1]); err != nil {
			return err
		}
		r.printf("Removed MCP server %s\n", args[1])
		return nil
	case "bind":
		if len(args) >= 3 {
			b, err := r.client.BindMCP(ctx, r.sessionID, BindMCPReq{
				Name:        args[1],
				EndpointURL: args[2],
			})
			if err != nil {
				return err
			}
			r.printf("Bound MCP server %s (id=%s)\n", b.Name, b.BindingID)
			return nil
		}
	}
	return fmt.Errorf("usage: /mcp [list | status | add <url> [name] | install <url> | rm <server_id> | bind <name> <endpoint_url>]")
}

func (r *REPL) handleMarketCommand(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return cmdPlugin(ctx, r.client, r.cfg, globalFlags{}, []string{"market"}, r.out)
	}
	return cmdPlugin(ctx, r.client, r.cfg, globalFlags{}, args, r.out)
}

// streamAndRenderThread consumes Plane-2 SSE events for a thread and renders them using StreamPrinter.
// When stopOnTurnEnd is true, it returns nil once a terminal durable turn event is received.
var errTurnWaiting = errors.New("turn waiting")
var errTurnBlockedUnknown = errors.New("turn stopped (BLOCKED_UNKNOWN): tool outcome is unknown; check /inbox for reconciliation or /cloud to reconnect before retrying")

func (c *Client) waitingStatus(ctx context.Context, thread, turn string) (string, error) {
	snap, err := c.GetThreadSnapshot(ctx, thread)
	if err != nil {
		return "", fmt.Errorf("check waiting turn: %w", err)
	}
	if snap.BlockedUnknown || snap.Reason == "BLOCKED_UNKNOWN" || snap.Status == "BLOCKED_UNKNOWN" {
		return "", errTurnBlockedUnknown
	}
	if snap.TurnID != "" && snap.TurnID != turn {
		return "", errors.New("waiting turn was superseded; inspect /history")
	}
	switch snap.Status {
	case "FAILED", "CANCELLED", "CANCELED":
		return "", fmt.Errorf("turn stopped: %s", snap.Status)
	}
	return snap.Status, nil
}

func streamAndRenderThread(
	ctx context.Context,
	client *Client,
	sp *ui.StreamPrinter,
	out io.Writer,
	threadID string,
	turnID string,
	cursor int64,
	stopOnTurnEnd bool,
	repl *REPL,
) error {
	defer sp.Flush()
	sawTextDelta := false

	var deltaCursor string
	if repl != nil {
		deltaCursor = repl.view().DeltaCursor
	}
	err := client.streamThread(ctx, threadID, cursor, deltaCursor, func(frame ThreadSSEFrame) error {
		switch frame.EventType {
		case "delta":
			dl := frame.Delta
			if dl == nil {
				return nil
			}
			if turnID != "" && dl.TurnID != "" && dl.TurnID != turnID {
				return nil
			}
			if repl != nil {
				repl.applyThread(store.Event{Kind: dl.Kind, ThreadID: threadID, TurnID: dl.TurnID, DeltaCursor: dl.DeltaID, Text: dl.Text, UsageSnapshot: dl.UsageSnapshot, Payload: dl.Payload})
			}
			switch dl.Kind {
			case "assistant.thinking.delta":
				sp.OnThinkingDelta(dl.Text)
			case "assistant.text.delta":
				if repl != nil {
					repl.mu.Lock()
					if !sawTextDelta {
						repl.lastAssistantText = dl.Text
					} else {
						repl.lastAssistantText += dl.Text
					}
					repl.mu.Unlock()
				}
				sawTextDelta = true
				sp.OnTextDelta(dl.Text)
			case "turn.usage":
				sp.OnUsageSnapshot(ui.Usage(dl.UsageSnapshot))
			case "workspace.fs.changed":
				summary := dl.WorkspaceID
				if len(dl.Paths) > 0 {
					summary = fmt.Sprintf("%s (%s)", dl.WorkspaceID, strings.Join(dl.Paths, ", "))
				}
				sp.OnSessionFeed("workspace.fs.changed", summary)
			case "tool.output.delta", "terminal.delta":
				if dl.Text != "" {
					sp.OnTextDelta(dl.Text)
				}
			}
			return nil

		case "resync":
			reason := "CURSOR_EXPIRED"
			if frame.Resync != nil && frame.Resync.Reason != "" {
				reason = frame.Resync.Reason
			}
			snap, serr := client.GetThreadSnapshot(ctx, threadID)
			if serr != nil {
				return fmt.Errorf("resync snapshot: %w", serr)
			}
			if frame.Resync == nil {
				return errors.New("invalid resync")
			}
			frame.Resync.Snapshot = snap
			sawTextDelta = false
			if repl != nil {
				repl.applyThread(store.Event{Kind: "resync", ThreadID: threadID, TurnID: firstNonEmpty(snap.TurnID, turnID), Seq: snap.LastSeq, Revision: snap.Revision, DeltaCursor: snap.DeltaCursor, Payload: snap.SnapshotJSON})
			}
			sp.OnSessionFeed("resync", fmt.Sprintf("%s (synced snapshot seq=%d)", reason, snap.LastSeq))
			return nil

		case "durable":
			d := frame.Durable
			if d == nil {
				return nil
			}
			var payload map[string]any
			if len(d.Payload) > 0 {
				_ = json.Unmarshal(d.Payload, &payload)
			}
			rev := d.Revision
			if v, ok := payload["revision"].(float64); ok {
				rev = int64(v)
			}
			if turnID != "" && d.TurnID != "" && d.TurnID != turnID {
				return nil
			}
			e := store.Event{Kind: d.Kind, ThreadID: threadID, TurnID: d.TurnID, Seq: d.Seq, Revision: rev, Payload: d.Payload}
			if d.Usage != nil {
				e.UsageSnapshot = *d.Usage
				if sp.Usage() != ui.Usage(*d.Usage) {
					sp.OnUsageSnapshot(ui.Usage(*d.Usage))
				}
			}
			if repl != nil {
				repl.applyThread(e)
			}

			switch d.Kind {
			case "tool.started", "step.started":
				name := firstNonEmpty(strField(payload, "tool", "tool_name", "name"), "tool")
				repl.setPhase("运行 " + name + "…")
				sp.OnToolStart(name, strField(payload, "args", "summary"))
			case "tool.completed", "step.completed", "tool_result":
				sawTextDelta = false
				tName := firstNonEmpty(strField(payload, "tool", "tool_name", "name"), "tool")
				repl.setPhase("思考中…")
				sp.OnToolEnd(tName, strField(payload, "summary", "output", "content"), nil)
			case "tool.failed", "step.failed":
				sawTextDelta = false
				msg := firstNonEmpty(strField(payload, "error", "message"), "failed")
				repl.setPhase("思考中…")
				sp.OnToolEnd(strField(payload, "tool", "tool_name"), strField(payload, "summary"), errors.New(msg))
			case "swarm.worker.updated", "worker.progress":
				repl.setPhase("Swarm 后台协作中…")
				sp.OnWorkerProgress(
					strField(payload, "role", "role_desc", "worker_id"),
					strField(payload, "status"),
					strField(payload, "summary", "summary_text"),
				)
			case "inbox.opened", "interaction.opened":
				repl.setPhase("等待确认…")
				sp.OnSessionFeed("inbox.opened", firstNonEmpty(strField(payload, "title", "item_id"), d.Kind))
			case "assistant.message", "assistant_message":
				if rawTCs, ok := payload["tool_calls"].([]any); ok && len(rawTCs) > 0 {
					for _, rawTC := range rawTCs {
						if tcMap, ok := rawTC.(map[string]any); ok {
							tName := strField(tcMap, "name")
							repl.setPhase("运行 " + tName + "…")
							sp.OnToolStart(tName, formatToolArgs(tName, tcMap["arguments"]))
						}
					}
				}
				if !sawTextDelta {
					if txt := strField(payload, "text", "content"); txt != "" {
						if repl != nil {
							repl.mu.Lock()
							repl.lastAssistantText = txt
							repl.mu.Unlock()
						}
						sawTextDelta = true
						sp.OnTextDelta(txt)
						if !strings.HasSuffix(txt, "\n") {
							sp.OnTextDelta("\n")
						}
					}
				}
			case "turn.succeeded", "turn.completed", "turn.done":
				repl.stopActivity()
				sp.OnThinkingDone(0, 0)
				sp.CloseOpenTools("interrupted")
				if !sawTextDelta {
					if txt := strField(payload, "content", "text"); txt != "" {
						sp.OnTextDelta(txt)
						if !strings.HasSuffix(txt, "\n") {
							sp.OnTextDelta("\n")
						}
					}
				}
				sp.Finish()
				if stopOnTurnEnd {
					return ErrStopStream
				}
			case "turn.failed", "turn_failed":
				repl.stopActivity()
				sp.OnThinkingDone(0, 0)
				sp.CloseOpenTools("failed")
				msg := firstNonEmpty(strField(payload, "error", "reason", "message"), "turn failed")
				_, _ = fmt.Fprintf(out, "\nerror: %s\n", msg)
				if stopOnTurnEnd {
					return ErrStopStream
				}
			case "turn.cancelled", "turn.canceled":
				repl.stopActivity()
				sp.OnThinkingDone(0, 0)
				sp.CloseOpenTools("cancelled")
				_, _ = fmt.Fprintf(out, "\n[turn cancelled]\n")
				if stopOnTurnEnd {
					return ErrStopStream
				}
			case "turn.paused":
				repl.stopActivity()
				sp.OnThinkingDone(0, 0)
				sp.CloseOpenTools("paused")
				_, _ = fmt.Fprintf(out, "\n[turn paused rev=%d]\n", rev)
				if stopOnTurnEnd {
					return ErrStopStream
				}
			case "turn.waiting":
				sp.OnThinkingDone(0, 0)
				if strField(payload, "reason") == "BLOCKED_UNKNOWN" {
					sp.CloseOpenTools("blocked")
					return errTurnBlockedUnknown
				}
				sp.CloseOpenTools("waiting")
				if stopOnTurnEnd {
					return errTurnWaiting
				}
				_, _ = fmt.Fprintf(out, "\n[turn waiting for inbox resolution]\n")
			}
			return nil
		}
		return nil
	})
	return err
}

func formatSessionFeedSummary(evt SessionFeedEvent) string {
	var p map[string]any
	if len(evt.Payload) > 0 {
		_ = json.Unmarshal(evt.Payload, &p)
	}
	switch evt.Kind {
	case "inbox.opened":
		return strings.TrimSpace(fmt.Sprintf("%s %s %s",
			strField(p, "item_kind", "kind"),
			strField(p, "item_id"),
			strField(p, "title")))
	case "swarm.updated":
		return strings.TrimSpace(fmt.Sprintf("job=%s running=%v succeeded=%v failed=%v",
			strField(p, "job_id"), p["running"], p["succeeded"], p["failed"]))
	case "bot.created", "bot.updated", "bot.removed":
		return strings.TrimSpace(fmt.Sprintf("%s (%s)", strField(p, "slug", "bot_id"), strField(p, "status", "lifecycle_status")))
	case "workspace.status":
		return strings.TrimSpace(fmt.Sprintf("%s %s", strField(p, "workspace_id"), strField(p, "status")))
	default:
		if len(evt.Payload) > 0 {
			return string(evt.Payload)
		}
		return evt.SessionID
	}
}

func strField(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return s
			}
		}
	}
	return ""
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func emptyDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

func reviewPrompt(args []string) string {
	var baseRef, commitSHA string
	var extra []string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--base":
			if i+1 < len(args) {
				i++
				baseRef = args[i]
			}
		case "--commit":
			if i+1 < len(args) {
				i++
				commitSHA = args[i]
			}
		case "--uncommitted":
		default:
			extra = append(extra, args[i])
		}
	}
	return buildReviewPrompt(baseRef, commitSHA, baseRef == "" && commitSHA == "", strings.Join(extra, " "))
}
