package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"github.com/king-ly01/lyon-harness/internal/tui"
	"github.com/king-ly01/lyon-harness/internal/ui"
)

// Version is the thin lyonbruv CLI version matching contracts/v1/openapi.yaml.
var Version = "4.6.0"

// Main is the process entrypoint invoked by cmd/lyonbruv/main.go.
func Main(args []string) int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	return Run(ctx, args, os.Stdin, os.Stdout, os.Stderr)
}

type globalFlags struct {
	runtimeURL      string
	apiKey          string
	adminAPIKey     string
	configPath      string
	sessionID       string
	localDir        string
	localSet        bool
	cloud           bool
	inline          bool
	wsDaemonBin     string
	noDaemon        bool
	ephemeralDaemon bool
	jsonOut         bool
	printPrompt     string
	printMode       bool
	continueLast    bool
	resumeMode      bool
	resumeID        string
	autoApprove     bool
	outputFormat    string
	modelID         string
	repoSpec        string
}

var knownSubcommands = map[string]bool{
	"login":    true,
	"register": true,
	"status":   true,
	"whoami":   true,
	"logout":   true,
	"sessions": true,
	"repo":     true,
	"exec":     true,
	"review":   true,
	"doctor":   true,
	"session":  true,
	"ask":      true,
	"steer":    true,
	"cancel":   true,
	"pause":    true,
	"resume":   true,
	"compact":  true,
	"inbox":    true,
	"bot":      true,
	"swarm":    true,
	"cloud":    true,
	"attach":   true,
	"admin":    true,
	"models":   true,
	"plugin":   true,
	"snapshot": true,
	"skill":    true,
	"mcp":      true,
	"daemon":   true,
	"artifact": true,
	"wait":     true,
	"version":  true,
	"help":     true,
}

// Run parses CLI flags/subcommands and executes either a scripted subcommand or interactive REPL.
func Run(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) int {
	if out == nil {
		out = io.Discard
	}
	if errOut == nil {
		errOut = out
	}

	gf, subcmd, subArgs, err := parseLeadingGlobalFlags(args)
	if err != nil {
		_, _ = fmt.Fprintf(errOut, "error: %v\n", err)
		return 2
	}

	if subcmd == "version" {
		_, _ = fmt.Fprintf(out, "lyonbruv %s (%s/%s)\n", Version, runtime.GOOS, runtime.GOARCH)
		return 0
	}
	if subcmd == "help" {
		showAll := false
		for _, a := range subArgs {
			if a == "--all" || a == "-a" || a == "all" {
				showAll = true
			}
		}
		printRootUsage(out, showAll)
		return 0
	}

	cfg, err := LoadConfig(gf.configPath)
	if err != nil {
		_, _ = fmt.Fprintf(errOut, "error loading config: %v\n", err)
		return 1
	}
	if gf.runtimeURL != "" {
		cfg.RuntimeURL = strings.TrimRight(gf.runtimeURL, "/")
	}
	if gf.apiKey != "" {
		cfg.UserAPIKey = gf.apiKey
	}
	if gf.adminAPIKey != "" {
		cfg.AdminAPIKey = gf.adminAPIKey
	}
	if gf.wsDaemonBin != "" {
		cfg.WSDaemonBin = gf.wsDaemonBin
	}

	client := NewClient(cfg)

	if gf.printMode {
		if err := runOneShot(ctx, client, cfg, gf, gf.printPrompt, in, out, errOut); err != nil {
			_, _ = fmt.Fprintf(errOut, "error: %v\n", err)
			return 1
		}
		return 0
	}

	if subcmd == "exec" {
		if err := cmdExec(ctx, client, cfg, gf, subArgs, in, out, errOut); err != nil {
			_, _ = fmt.Fprintf(errOut, "error: %v\n", err)
			return 1
		}
		return 0
	}

	if subcmd == "review" {
		if err := cmdReview(ctx, client, cfg, gf, subArgs, in, out, errOut); err != nil {
			_, _ = fmt.Fprintf(errOut, "error: %v\n", err)
			return 1
		}
		return 0
	}

	if subcmd == "doctor" {
		if err := runDoctorCmd(ctx, client, cfg, gf, subArgs, out); err != nil {
			_, _ = fmt.Fprintf(errOut, "error: %v\n", err)
			return 1
		}
		return 0
	}

	if subcmd == "" {
		if err := runInteractive(ctx, client, cfg, gf, in, out, errOut); err != nil {
			_, _ = fmt.Fprintf(errOut, "error: %v\n", err)
			return 1
		}
		return 0
	}

	if err := dispatchSubcommand(ctx, client, cfg, gf, subcmd, subArgs, out); err != nil {
		_, _ = fmt.Fprintf(errOut, "error: %v\n", err)
		if errors.Is(err, errWaitTimeout) {
			return 124
		}
		return 1
	}
	return 0
}

func parseBoolFlag(hasEq bool, eqVal string) (bool, error) {
	if !hasEq {
		return true, nil
	}
	return strconv.ParseBool(strings.TrimSpace(eqVal))
}

func parseLeadingGlobalFlags(args []string) (globalFlags, string, []string, error) {
	var gf globalFlags
	i := 0
	for i < len(args) {
		a := args[i]
		if a == "--" {
			i++
			break
		}
		if !strings.HasPrefix(a, "-") {
			if knownSubcommands[a] {
				return gf, a, args[i+1:], nil
			}
			return gf, "", nil, fmt.Errorf("unknown command %q (run 'lyonbruv help')", a)
		}
		name, eqVal, hasEq := strings.Cut(strings.TrimLeft(a, "-"), "=")
		nextVal := func() (string, error) {
			if hasEq {
				return eqVal, nil
			}
			if i+1 >= len(args) {
				return "", fmt.Errorf("flag -%s requires a value", name)
			}
			i++
			return args[i], nil
		}
		switch name {
		case "h", "help":
			return gf, "help", args[i+1:], nil
		case "v", "version":
			return gf, "version", nil, nil
		case "runtime-url":
			v, err := nextVal()
			if err != nil {
				return gf, "", nil, err
			}
			gf.runtimeURL = v
		case "api-key":
			v, err := nextVal()
			if err != nil {
				return gf, "", nil, err
			}
			gf.apiKey = v
		case "admin-api-key":
			v, err := nextVal()
			if err != nil {
				return gf, "", nil, err
			}
			gf.adminAPIKey = v
		case "config":
			v, err := nextVal()
			if err != nil {
				return gf, "", nil, err
			}
			gf.configPath = v
		case "session":
			v, err := nextVal()
			if err != nil {
				return gf, "", nil, err
			}
			gf.sessionID = v
		case "ws-daemon":
			v, err := nextVal()
			if err != nil {
				return gf, "", nil, err
			}
			gf.wsDaemonBin = v
		case "inline":
			v, err := parseBoolFlag(hasEq, eqVal)
			if err != nil {
				return gf, "", nil, fmt.Errorf("invalid boolean value for --%s: %w", name, err)
			}
			gf.inline = v
		case "cloud":
			v, err := parseBoolFlag(hasEq, eqVal)
			if err != nil {
				return gf, "", nil, fmt.Errorf("invalid boolean value for --%s: %w", name, err)
			}
			gf.cloud = v
		case "no-daemon":
			v, err := parseBoolFlag(hasEq, eqVal)
			if err != nil {
				return gf, "", nil, fmt.Errorf("invalid boolean value for --%s: %w", name, err)
			}
			gf.noDaemon = v
		case "ephemeral-daemon":
			v, err := parseBoolFlag(hasEq, eqVal)
			if err != nil {
				return gf, "", nil, fmt.Errorf("invalid boolean value for --%s: %w", name, err)
			}
			gf.ephemeralDaemon = v
		case "json":
			v, err := parseBoolFlag(hasEq, eqVal)
			if err != nil {
				return gf, "", nil, fmt.Errorf("invalid boolean value for --%s: %w", name, err)
			}
			gf.jsonOut = v
		case "c", "continue":
			v, err := parseBoolFlag(hasEq, eqVal)
			if err != nil {
				return gf, "", nil, fmt.Errorf("invalid boolean value for --%s: %w", name, err)
			}
			gf.continueLast = v
		case "r", "resume":
			gf.resumeMode = true
			if hasEq {
				gf.resumeID = strings.TrimSpace(eqVal)
			} else if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") && !knownSubcommands[args[i+1]] {
				i++
				gf.resumeID = strings.TrimSpace(args[i])
			}
		case "y", "yes", "yolo", "auto-approve", "dangerously-skip-permissions":
			v, err := parseBoolFlag(hasEq, eqVal)
			if err != nil {
				return gf, "", nil, fmt.Errorf("invalid boolean value for --%s: %w", name, err)
			}
			gf.autoApprove = v
		case "output-format":
			v, err := nextVal()
			if err != nil {
				return gf, "", nil, err
			}
			gf.outputFormat = v
		case "model":
			v, err := nextVal()
			if err != nil {
				return gf, "", nil, err
			}
			gf.modelID = v
		case "repo":
			v, err := nextVal()
			if err != nil {
				return gf, "", nil, err
			}
			gf.repoSpec = v
		case "p", "print":
			gf.printMode = true
			if hasEq {
				gf.printPrompt = eqVal
			} else if i+1 < len(args) && (args[i+1] == "-" || !strings.HasPrefix(args[i+1], "-")) {
				i++
				gf.printPrompt = args[i]
			}
		case "local":
			gf.localSet = true
			if hasEq {
				gf.localDir = eqVal
			} else if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") && !knownSubcommands[args[i+1]] {
				i++
				gf.localDir = args[i]
			} else {
				gf.localDir = "."
			}
		default:
			return gf, "", nil, fmt.Errorf("unknown flag %q", a)
		}
		i++
	}
	if i < len(args) && knownSubcommands[args[i]] {
		return gf, args[i], args[i+1:], nil
	}
	return gf, "", nil, nil
}

func resolveResumeSession(ctx context.Context, client *Client, term *ui.Terminal, gf *globalFlags, in io.Reader, out io.Writer) error {
	if !gf.resumeMode {
		return nil
	}
	if strings.TrimSpace(gf.resumeID) != "" {
		gf.sessionID = strings.TrimSpace(gf.resumeID)
		return nil
	}
	sessions, err := client.ListSessions(ctx)
	if err != nil {
		return fmt.Errorf("list sessions for resume: %w", err)
	}
	if len(sessions) == 0 {
		return fmt.Errorf("no historical sessions found (run 'lyonbruv' to start a new session)")
	}
	if term != nil && term.TTY() {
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
			desc := strings.TrimSpace(fmt.Sprintf("%s  ·  %s  (%s)",
				ts, emptyDash(s.Status), s.SessionID))
			items = append(items, ui.SelectItem{
				Label:       preview,
				Description: desc,
				Value:       s.SessionID,
			})
		}
		_, chosen, cancelled, err := term.SelectOne("Resume session", items, false)
		if err != nil {
			return err
		}
		if cancelled {
			return fmt.Errorf("resume cancelled")
		}
		gf.sessionID = chosen.Value
		return nil
	}

	// Non-TTY fallback: display numbered list and read choice (defaults to latest session if empty/EOF).
	_, _ = fmt.Fprintln(out, "Select a session to resume:")
	for i, s := range sessions {
		ts := ""
		if !s.CreatedAt.IsZero() {
			ts = s.CreatedAt.Local().Format("2006-01-02 15:04")
		}
		preview := strings.TrimSpace(s.Preview)
		if preview == "" {
			preview = "(empty session)"
		}
		_, _ = fmt.Fprintf(out, "  [%d] %s  ·  %s  (%s)\n", i+1, preview, ts, s.SessionID)
	}
	if in != nil {
		br := bufio.NewReader(in)
		line, _ := br.ReadString('\n')
		choice := strings.TrimSpace(line)
		if choice != "" {
			if idx, perr := strconv.Atoi(choice); perr == nil && idx >= 1 && idx <= len(sessions) {
				gf.sessionID = sessions[idx-1].SessionID
				return nil
			}
			for _, s := range sessions {
				if s.SessionID == choice {
					gf.sessionID = s.SessionID
					return nil
				}
			}
			return fmt.Errorf("invalid session selection %q", choice)
		}
	}
	gf.sessionID = sessions[0].SessionID
	return nil
}

func runInteractive(ctx context.Context, client *Client, cfg Config, gf globalFlags, in io.Reader, out, errOut io.Writer) error {
	var inFD, outFD uintptr = ^uintptr(0), ^uintptr(0)
	if f, ok := in.(*os.File); ok {
		inFD = f.Fd()
	}
	if f, ok := out.(*os.File); ok {
		outFD = f.Fd()
	}
	probeTerm := ui.NewTerminal(in, out, inFD, outFD)
	if err := ensureInteractiveAuth(ctx, client, &cfg, gf, probeTerm.FullScreen()); err != nil {
		return err
	}
	if err := resolveResumeSession(ctx, client, probeTerm, &gf, in, out); err != nil {
		return err
	}
	opts, err := startSession(ctx, client, cfg, gf, true, errOut)
	if err != nil {
		return err
	}
	if strings.TrimSpace(gf.repoSpec) != "" {
		wid := opts.CloudWorkspaceID
		if wid == "" {
			wid = opts.LocalWorkspaceID
		}
		if wid != "" {
			if rp, cerr := client.CloneWorkspaceRepo(ctx, wid, gf.repoSpec, "", ""); cerr != nil {
				_, _ = fmt.Fprintf(errOut, "warn: clone repo %s failed: %v\n", gf.repoSpec, cerr)
			} else {
				_, _ = fmt.Fprintf(errOut, "mounted repo %s/%s@%s -> %s\n", rp.Owner, rp.Name, rp.ActiveBranch, rp.MountDir)
			}
		}
	}
	opts.Term = probeTerm
	opts.Out, opts.ErrOut = out, errOut
	if opts.Term.FullScreen() && !gf.inline {
		backend := newTUIBackend(opts)
		defer backend.close()
		return tui.RunApp(ctx, backend)
	}
	return NewREPL(opts).Run(ctx)
}

func dispatchSubcommand(ctx context.Context, client *Client, cfg Config, gf globalFlags, subcmd string, args []string, out io.Writer) error {
	switch subcmd {
	case "login":
		return cmdLogin(ctx, client, cfg, gf, args, out)
	case "register":
		return cmdRegister(ctx, client, cfg, gf, args, out)
	case "status":
		return cmdStatus(ctx, client, cfg, gf, args, out)
	case "whoami":
		return cmdWhoami(ctx, client, cfg, gf, args, out)
	case "logout":
		return cmdLogout(ctx, client, cfg, gf, args, out)
	case "sessions":
		return cmdSessions(ctx, client, cfg, gf, args, out)
	case "repo":
		return cmdRepo(ctx, client, cfg, gf, args, out)
	case "plugin":
		return cmdPlugin(ctx, client, cfg, gf, args, out)
	case "session":
		return cmdSession(ctx, client, cfg, gf, args, out)
	case "ask":
		return cmdAsk(ctx, client, cfg, gf, args, out)
	case "steer":
		return cmdTurnControl(ctx, client, gf, "STEER", args, out)
	case "cancel":
		return cmdTurnControl(ctx, client, gf, "CANCEL", args, out)
	case "pause":
		return cmdTurnControl(ctx, client, gf, "PAUSE", args, out)
	case "resume":
		return cmdTurnControl(ctx, client, gf, "RESUME", args, out)
	case "compact":
		return cmdCompact(ctx, client, gf, args, out)
	case "inbox":
		return cmdInbox(ctx, client, gf, args, out)
	case "bot":
		return cmdBot(ctx, client, cfg, gf, args, out)
	case "swarm":
		return cmdSwarm(ctx, client, gf, args, out)
	case "cloud":
		return cmdCloud(ctx, client, gf, args, out)
	case "attach":
		return cmdAttach(ctx, client, cfg, gf, args, out)
	case "admin":
		return cmdAdmin(ctx, client, gf, args, out)
	case "models":
		return cmdModels(ctx, client, cfg, gf, args, out)
	case "snapshot":
		return cmdSnapshot(ctx, client, gf, args, out)
	case "skill":
		return cmdSkill(ctx, client, gf, args, out)
	case "mcp":
		return cmdMCP(ctx, client, gf, args, out)
	case "daemon":
		return cmdDaemon(ctx, client, cfg, gf, args, out)
	case "artifact":
		return cmdArtifact(ctx, client, gf, args, out)
	case "wait":
		return cmdWait(ctx, client, gf, args, out)
	default:
		return fmt.Errorf("unknown subcommand %q", subcmd)
	}
}

func cmdSessions(ctx context.Context, client *Client, cfg Config, gf globalFlags, args []string, out io.Writer) error {
	const rootUsage = `Usage:
  lyonbruv sessions [list] [--json]
  lyonbruv sessions rm <session_id> [--json]`

	if len(args) > 0 && isHelpArg(args[0]) {
		_, _ = fmt.Fprintln(out, rootUsage)
		return nil
	}

	if len(args) == 0 || args[0] == "list" || args[0] == "ls" || strings.HasPrefix(args[0], "-") {
		rest := args
		if len(args) > 0 && (args[0] == "list" || args[0] == "ls") {
			rest = args[1:]
		}
		fs := newFlagSet("sessions list")
		if help, err := parseSubFlags(fs, rest, nil, &gf, "Usage: lyonbruv sessions [list] [--json]", out); help || err != nil {
			return err
		}
		if err := requireAuthHint(cfg); err != nil {
			return err
		}
		sessions, err := client.ListSessions(ctx)
		if err != nil {
			return err
		}
		if gf.jsonOut {
			return writeJSON(out, sessions)
		}
		if len(sessions) == 0 {
			_, _ = fmt.Fprintln(out, "No sessions found. Run 'lyonbruv' to start a new session.")
			return nil
		}
		for _, s := range sessions {
			ts := "-"
			if !s.CreatedAt.IsZero() {
				ts = s.CreatedAt.Local().Format("2006-01-02 15:04")
			}
			preview := strings.TrimSpace(s.Preview)
			if preview != "" {
				_, _ = fmt.Fprintf(out, "%s\tstatus=%s\tcreated=%s\tpreview=%s\n",
					s.SessionID, emptyDash(s.Status), ts, preview)
			} else {
				_, _ = fmt.Fprintf(out, "%s\tstatus=%s\tlocal=%s\tcloud=%s\tcreated=%s\n",
					s.SessionID, emptyDash(s.Status), emptyDash(s.DefaultWorkspaceID), emptyDash(s.CloudWorkspaceID), ts)
			}
		}
		return nil
	}

	switch args[0] {
	case "rm", "delete", "remove":
		fs := newFlagSet("sessions rm")
		if help, err := parseSubFlags(fs, args[1:], nil, &gf, "Usage: lyonbruv sessions rm <session_id> [--json]", out); help || err != nil {
			return err
		}
		if err := requireAuthHint(cfg); err != nil {
			return err
		}
		if fs.NArg() < 1 || strings.TrimSpace(fs.Arg(0)) == "" {
			return fmt.Errorf("usage: lyonbruv sessions rm <session_id>")
		}
		sid := strings.TrimSpace(fs.Arg(0))
		if err := client.DeleteSession(ctx, sid); err != nil {
			return err
		}
		removeWorkspaceSessionByID(sid)
		if gf.jsonOut {
			return writeJSON(out, map[string]any{"deleted": sid})
		}
		_, _ = fmt.Fprintf(out, "Deleted session %s\n", sid)
		return nil

	default:
		return fmt.Errorf("usage: lyonbruv sessions [list | rm <session_id>]")
	}
}

func cmdSession(ctx context.Context, client *Client, cfg Config, gf globalFlags, args []string, out io.Writer) error {
	const rootUsage = "Usage: lyonbruv session <create|list|rm> [--json]"
	if len(args) == 0 || isHelpArg(args[0]) {
		_, _ = fmt.Fprintln(out, rootUsage)
		return nil
	}
	switch args[0] {
	case "list":
		return cmdSessions(ctx, client, cfg, gf, args, out)
	case "rm", "delete", "remove":
		return cmdSessions(ctx, client, cfg, gf, args, out)
	case "create":
		fs := newFlagSet("session create")
		localDir := fs.String("local", "", "Local workspace directory")
		cloud := fs.Bool("cloud", false, "Create pure cloud session")
		noDaemon := fs.Bool("no-daemon", gf.noDaemon, "Pair without spawning ws-daemon")
		if help, err := parseSubFlags(fs, args[1:], map[string]bool{"cloud": true, "no-daemon": true}, &gf,
			"Usage: lyonbruv session create [--local <dir> | --cloud] [--no-daemon] [--json]", out); help || err != nil {
			return err
		}
		mode := "LOCAL"
		if *cloud {
			mode = "CLOUD"
		}
		rootHint := ""
		if mode == "LOCAL" {
			dir := *localDir
			if dir == "" {
				dir = "."
			}
			rootHint, _ = filepath.Abs(dir)
		}
		resp, err := client.CreateSession(ctx, CreateSessionReq{
			ExecutionMode: mode,
			LocalRootHint: rootHint,
			OSArch:        runtime.GOOS + "/" + runtime.GOARCH,
			WakeCloud:     mode == "CLOUD",
		})
		if err != nil {
			return err
		}
		var pairResp *PairLocalResp
		if mode == "LOCAL" && *localDir != "" {
			d, pr, perr := PairAndStartLocalDaemon(ctx, client, LocalDaemonOptions{
				SessionID:   resp.GetSessionID(),
				RootDir:     rootHint,
				FlagBinPath: gf.wsDaemonBin,
				CfgBinPath:  cfg.WSDaemonBin,
				NoDaemon:    *noDaemon || true, // scripted `session create` exits immediately, so never leave orphan daemon
			})
			if perr != nil {
				return perr
			}
			if d != nil {
				d.Stop()
			}
			pairResp = pr
		}
		if gf.jsonOut {
			return writeJSON(out, map[string]any{
				"session_id":   resp.GetSessionID(),
				"thread_id":    resp.GetThreadID(),
				"bot_id":       resp.GetBotID(),
				"workspace_id": firstNonEmpty(pairWorkspaceID(pairResp), resp.GetWorkspaceID()),
				"pair":         pairResp,
			})
		}
		_, _ = fmt.Fprintf(out, "session_id=%s thread_id=%s bot_id=%s workspace_id=%s\n",
			resp.GetSessionID(), resp.GetThreadID(), resp.GetBotID(), firstNonEmpty(pairWorkspaceID(pairResp), resp.GetWorkspaceID()))
		return nil

	default:
		return fmt.Errorf("usage: lyonbruv session <create|list|rm>")
	}
}

func pairWorkspaceID(p *PairLocalResp) string {
	if p == nil {
		return ""
	}
	return p.WorkspaceID
}

func cmdAsk(ctx context.Context, client *Client, cfg Config, gf globalFlags, args []string, out io.Writer) error {
	fs := newFlagSet("ask")
	threadID := fs.String("thread", "", "Target thread ID")
	sessionID := fs.String("session", gf.sessionID, "Session ID (used if --thread omitted)")
	execHint := fs.String("execution-hint", "AUTO", "Execution hint: AUTO|LOCAL|CLOUD")
	modelID := fs.String("model", gf.modelID, "Model ID override")
	wait := fs.Bool("wait", false, "Stream Plane-2 SSE events until turn finishes")
	if help, err := parseSubFlags(fs, args, map[string]bool{"wait": true}, &gf,
		`Usage: lyonbruv ask --thread <tid> [--session <sid>] [--model <id>] [--wait] [--json] "<prompt>"`, out); help || err != nil {
		return err
	}
	prompt := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if prompt == "" {
		return fmt.Errorf("usage: lyonbruv ask --thread <tid> [--wait] \"<prompt>\"")
	}
	tid := strings.TrimSpace(*threadID)
	if tid == "" && strings.TrimSpace(*sessionID) != "" {
		bots, err := client.ListBots(ctx, *sessionID)
		if err != nil {
			return err
		}
		for _, b := range bots {
			if b.IsPrimary || tid == "" {
				tid = firstNonEmpty(b.ThreadID, b.MainThreadID)
				if b.IsPrimary {
					break
				}
			}
		}
	}
	if tid == "" {
		return fmt.Errorf("--thread (or --session) is required")
	}

	turnResp, err := client.SubmitTurn(ctx, tid, SubmitTurnReq{
		Input:         prompt,
		ExecutionHint: strings.ToUpper(strings.TrimSpace(*execHint)),
		Options:       turnOptionsForModel(*modelID),
	})
	if err != nil {
		return err
	}
	if !*wait {
		if gf.jsonOut {
			return writeJSON(out, turnResp)
		}
		_, _ = fmt.Fprintf(out, "turn_id=%s thread_id=%s status=%s cursor=%d\n",
			turnResp.TurnID, turnResp.ThreadID, turnResp.Status, turnResp.Cursor)
		return nil
	}

	term := ui.NewTerminal(strings.NewReader(""), out, ^uintptr(0), ^uintptr(0))
	sp := ui.NewStreamPrinter(term, cfg.Lang, cfg.ShowThinking)
	err = streamAndRenderThread(ctx, client, sp, out, tid, turnResp.TurnID, turnResp.Cursor, true, nil)
	if errors.Is(err, errTurnWaiting) {
		_, _ = fmt.Fprintf(out, "\n[turn waiting for inbox resolution]\n")
		return nil
	}
	return err
}

func cmdTurnControl(ctx context.Context, client *Client, gf globalFlags, kind string, args []string, out io.Writer) error {
	name := strings.ToLower(kind)
	fs := newFlagSet(name)
	threadID := fs.String("thread", "", "Thread ID")
	turnID := fs.String("turn", "", "Turn ID")
	rev := fs.Int64("revision", 0, "Expected revision (for RESUME)")
	usage := fmt.Sprintf("Usage: lyonbruv %s --thread <tid> --turn <turn_id> [--revision <rev>] [--json]", name)
	if kind == "STEER" {
		usage = `Usage: lyonbruv steer --thread <tid> --turn <turn_id> "<text>" [--json]`
	}
	if help, err := parseSubFlags(fs, args, nil, &gf, usage, out); help || err != nil {
		return err
	}
	if *threadID == "" || *turnID == "" {
		return fmt.Errorf("--thread and --turn are required")
	}
	req := ControlTurnReq{
		Kind:             kind,
		ExpectedRevision: *rev,
	}
	if kind == "STEER" {
		req.Text = strings.TrimSpace(strings.Join(fs.Args(), " "))
		if req.Text == "" {
			return fmt.Errorf("steer text is required")
		}
	}
	resp, err := client.ControlTurn(ctx, *threadID, *turnID, req)
	if err != nil {
		return err
	}
	if gf.jsonOut {
		return writeJSON(out, resp)
	}
	_, _ = fmt.Fprintf(out, "turn_id=%s kind=%s status=%s revision=%d\n",
		*turnID, kind, emptyDash(resp.Status), resp.Revision)
	return nil
}

func cmdCompact(ctx context.Context, client *Client, gf globalFlags, args []string, out io.Writer) error {
	fs := newFlagSet("compact")
	threadID := fs.String("thread", "", "Thread ID")
	if help, err := parseSubFlags(fs, args, nil, &gf, "Usage: lyonbruv compact --thread <tid> [--json]", out); help || err != nil {
		return err
	}
	if *threadID == "" {
		return fmt.Errorf("--thread is required")
	}
	resp, err := client.CompactThread(ctx, *threadID)
	if err != nil {
		return err
	}
	if gf.jsonOut {
		return writeJSON(out, resp)
	}
	_, _ = fmt.Fprintf(out, "thread_id=%s status=%s\n", *threadID, emptyDash(resp.Status))
	return nil
}

func cmdInbox(ctx context.Context, client *Client, gf globalFlags, args []string, out io.Writer) error {
	if len(args) == 0 || isHelpArg(args[0]) {
		_, _ = fmt.Fprintln(out, "Usage: lyonbruv inbox <list|resolve> [--json]")
		return nil
	}
	switch args[0] {
	case "list":
		fs := newFlagSet("inbox list")
		status := fs.String("status", "OPEN", "Filter status")
		if help, err := parseSubFlags(fs, args[1:], nil, &gf, "Usage: lyonbruv inbox list [--status OPEN] [--json]", out); help || err != nil {
			return err
		}
		items, err := client.ListInbox(ctx, *status)
		if err != nil {
			return err
		}
		if gf.jsonOut {
			return writeJSON(out, items)
		}
		for _, it := range items {
			_, _ = fmt.Fprintf(out, "%s\tkind=%s\tstatus=%s\t%s\n", it.ItemID, it.Kind, it.Status, it.Title)
		}
		return nil

	case "resolve":
		fs := newFlagSet("inbox resolve")
		decision := fs.String("decision", "", "Decision: ALLOW_ONCE|ALWAYS_ALLOW_IN_SESSION|DENY|TRUST|REJECT")
		answer := fs.String("answer", "", "Answer text for QUESTION item")
		comment := fs.String("comment", "", "Optional comment")
		configSHA := fs.String("config-sha", "", "SHA-256 of .mcp.json for MCP_TRUST")
		if help, err := parseSubFlags(fs, args[1:], nil, &gf, "Usage: lyonbruv inbox resolve <item_id> [--decision ...] [--answer ...] [--config-sha ...] [--json]", out); help || err != nil {
			return err
		}
		pos := fs.Args()
		if len(pos) < 1 {
			return fmt.Errorf("usage: lyonbruv inbox resolve <item_id> [--decision ...] [--answer ...] [--config-sha ...]")
		}
		itemID := pos[0]
		req := ResolveInboxReq{
			Decision:     strings.TrimSpace(*decision),
			Answer:       strings.TrimSpace(*answer),
			Comment:      strings.TrimSpace(*comment),
			ConfigSHA256: strings.TrimSpace(*configSHA),
		}
		resp, err := client.ResolveInbox(ctx, itemID, req)
		if err != nil {
			return err
		}
		if gf.jsonOut {
			return writeJSON(out, resp)
		}
		_, _ = fmt.Fprintf(out, "item_id=%s status=%s\n", itemID, emptyDash(firstNonEmpty(resp.Status, "RESOLVED")))
		return nil

	default:
		return fmt.Errorf("usage: lyonbruv inbox <list|resolve>")
	}
}

func cmdBot(ctx context.Context, client *Client, cfg Config, gf globalFlags, args []string, out io.Writer) error {
	if len(args) == 0 || isHelpArg(args[0]) {
		_, _ = fmt.Fprintln(out, "Usage: lyonbruv bot <list|new|rm|progress> [--json]")
		return nil
	}
	switch args[0] {
	case "list":
		fs := newFlagSet("bot list")
		sid := fs.String("session", gf.sessionID, "Session ID")
		if help, err := parseSubFlags(fs, args[1:], nil, &gf, "Usage: lyonbruv bot list [--session <sid>] [--json]", out); help || err != nil {
			return err
		}
		if err := requireAuthHint(cfg); err != nil {
			return err
		}
		var (
			bots []Bot
			err  error
		)
		if strings.TrimSpace(*sid) != "" {
			bots, err = client.ListBots(ctx, *sid)
		} else {
			bots, err = client.ListAccountBots(ctx, false)
		}
		if err != nil {
			return err
		}
		if gf.jsonOut {
			return writeJSON(out, bots)
		}
		for _, b := range bots {
			_, _ = fmt.Fprintf(out, "%s\tslug=%s\tthread=%s\tstatus=%s\n", b.BotID, b.Slug, firstNonEmpty(b.ThreadID, b.MainThreadID), emptyDash(b.LifecycleStatus))
		}
		return nil

	case "new":
		fs := newFlagSet("bot new")
		sid := fs.String("session", gf.sessionID, "Session ID")
		slug := fs.String("slug", "", "Bot slug")
		prompt := fs.String("prompt", "", "Bot instructions")
		modelID := fs.String("model", "", "Model ID")
		if help, err := parseSubFlags(fs, args[1:], nil, &gf, "Usage: lyonbruv bot new --session <sid> --slug <slug> [--prompt <text>] [--model <id>] [--json]", out); help || err != nil {
			return err
		}
		if err := requireAuthHint(cfg); err != nil {
			return err
		}
		pos := fs.Args()
		if *slug == "" && len(pos) > 0 {
			*slug = pos[0]
			pos = pos[1:]
		}
		if *prompt == "" && len(pos) > 0 {
			*prompt = strings.Join(pos, " ")
		}
		if *sid == "" || *slug == "" {
			return fmt.Errorf("usage: lyonbruv bot new --session <sid> --slug <slug> [--prompt <text>]")
		}
		bot, err := client.CreateBot(ctx, *sid, CreateBotReq{
			Slug:         *slug,
			Instructions: *prompt,
			Model:        *modelID,
		})
		if err != nil {
			return err
		}
		if gf.jsonOut {
			return writeJSON(out, bot)
		}
		_, _ = fmt.Fprintf(out, "bot_id=%s slug=%s thread_id=%s\n", bot.BotID, bot.Slug, bot.ThreadID)
		return nil

	case "rm":
		fs := newFlagSet("bot rm")
		sid := fs.String("session", gf.sessionID, "Session ID")
		if help, err := parseSubFlags(fs, args[1:], nil, &gf, "Usage: lyonbruv bot rm [--session <sid>] <bot_id_or_slug> [--json]", out); help || err != nil {
			return err
		}
		if err := requireAuthHint(cfg); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return fmt.Errorf("usage: lyonbruv bot rm [--session <sid>] <bot_id_or_slug>")
		}
		target := fs.Arg(0)
		if *sid != "" && !strings.HasPrefix(target, "bot_") {
			if bots, lerr := client.ListBots(ctx, *sid); lerr == nil {
				for _, b := range bots {
					if b.Slug == target || b.BotID == target {
						target = b.BotID
						break
					}
				}
			}
		}
		if err := client.DeleteBot(ctx, target); err != nil {
			return err
		}
		if gf.jsonOut {
			return writeJSON(out, map[string]any{"bot_id": target, "status": "REMOVING"})
		}
		_, _ = fmt.Fprintf(out, "bot_id=%s status=REMOVING\n", target)
		return nil

	case "progress":
		fs := newFlagSet("bot progress")
		if help, err := parseSubFlags(fs, args[1:], nil, &gf, "Usage: lyonbruv bot progress <bot_id> [--json]", out); help || err != nil {
			return err
		}
		if err := requireAuthHint(cfg); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return fmt.Errorf("usage: lyonbruv bot progress <bot_id>")
		}
		bid := fs.Arg(0)
		prog, err := client.GetBotProgress(ctx, bid)
		if err != nil {
			return err
		}
		if gf.jsonOut {
			return writeJSON(out, prog)
		}
		_, _ = fmt.Fprintf(out, "bot_id=%s slug=%s status=%s %s\n",
			firstNonEmpty(prog.BotID, bid), emptyDash(prog.Slug),
			emptyDash(firstNonEmpty(prog.LifecycleStatus, prog.Status)),
			firstNonEmpty(prog.Summary, string(prog.ProgressJSON), string(prog.Progress)))
		return nil

	default:
		return fmt.Errorf("usage: lyonbruv bot <list|new|rm|progress>")
	}
}

func cmdSwarm(ctx context.Context, client *Client, gf globalFlags, args []string, out io.Writer) error {
	if len(args) == 0 || isHelpArg(args[0]) {
		_, _ = fmt.Fprintln(out, "Usage: lyonbruv swarm <list|merge|discard> --workspace <wid> [mount_id] [--json]")
		return nil
	}
	sub := args[0]
	fs := newFlagSet("swarm " + sub)
	wid := fs.String("workspace", "", "Workspace ID")
	if help, err := parseSubFlags(fs, args[1:], nil, &gf, fmt.Sprintf("Usage: lyonbruv swarm %s --workspace <wid> [mount_id] [--json]", sub), out); help || err != nil {
		return err
	}
	if *wid == "" {
		return fmt.Errorf("--workspace is required")
	}
	switch sub {
	case "list":
		mounts, err := client.ListWorktrees(ctx, *wid)
		if err != nil {
			return err
		}
		if gf.jsonOut {
			return writeJSON(out, mounts)
		}
		for _, m := range mounts {
			_, _ = fmt.Fprintf(out, "%s\tstatus=%s\tmode=%s\tpath=%s\n",
				m.MountID, emptyDash(m.Status), emptyDash(m.MountMode), emptyDash(m.WorktreeRelPath))
		}
		return nil
	case "merge":
		pos := fs.Args()
		if len(pos) < 1 {
			return fmt.Errorf("usage: lyonbruv swarm merge --workspace <wid> <mount_id>")
		}
		resp, err := client.MergeWorktree(ctx, *wid, pos[0])
		if err != nil {
			return err
		}
		if gf.jsonOut {
			return writeJSON(out, resp)
		}
		_, _ = fmt.Fprintf(out, "mount_id=%s status=%s\n", pos[0], emptyDash(firstNonEmpty(resp.Status, "MERGED")))
		return nil
	case "discard":
		pos := fs.Args()
		if len(pos) < 1 {
			return fmt.Errorf("usage: lyonbruv swarm discard --workspace <wid> <mount_id>")
		}
		resp, err := client.DiscardWorktree(ctx, *wid, pos[0])
		if err != nil {
			return err
		}
		if gf.jsonOut {
			return writeJSON(out, resp)
		}
		_, _ = fmt.Fprintf(out, "mount_id=%s status=%s\n", pos[0], emptyDash(firstNonEmpty(resp.Status, "DISCARDED")))
		return nil
	default:
		return fmt.Errorf("usage: lyonbruv swarm <list|merge|discard>")
	}
}

func cmdCloud(ctx context.Context, client *Client, gf globalFlags, args []string, out io.Writer) error {
	if len(args) == 0 || isHelpArg(args[0]) {
		_, _ = fmt.Fprintln(out, "Usage: lyonbruv cloud wake --session <sid> [--image-profile dev|browser] [--json]")
		return nil
	}
	if args[0] != "wake" {
		return fmt.Errorf("usage: lyonbruv cloud wake --session <sid>")
	}
	fs := newFlagSet("cloud wake")
	sid := fs.String("session", gf.sessionID, "Session ID")
	img := fs.String("image-profile", "", "Optional image profile (dev|browser)")
	if help, err := parseSubFlags(fs, args[1:], nil, &gf, "Usage: lyonbruv cloud wake --session <sid> [--image-profile dev|browser] [--json]", out); help || err != nil {
		return err
	}
	if *sid == "" {
		return fmt.Errorf("--session is required")
	}
	resp, err := client.WakeCloudWorkspace(ctx, *sid, WakeCloudReq{ImageProfile: *img})
	if err != nil {
		return err
	}
	if gf.jsonOut {
		return writeJSON(out, resp)
	}
	_, _ = fmt.Fprintf(out, "workspace_id=%s status=%s\n", resp.GetWorkspaceID(), emptyDash(firstNonEmpty(resp.GetStatus(), "RUNNING")))
	return nil
}

func cmdAttach(ctx context.Context, client *Client, cfg Config, gf globalFlags, args []string, out io.Writer) error {
	fs := newFlagSet("attach")
	threadID := fs.String("thread", "", "Thread ID")
	fromCursor := fs.Int64("from-cursor", 0, "Resume from durable cursor sequence")
	stopOnDone := fs.Bool("once", false, "Stop after next terminal turn event")
	if help, err := parseSubFlags(fs, args, map[string]bool{"once": true}, &gf, "Usage: lyonbruv attach --thread <tid> [--from-cursor <n>] [--once]", out); help || err != nil {
		return err
	}
	if *threadID == "" {
		return fmt.Errorf("--thread is required")
	}
	term := ui.NewTerminal(strings.NewReader(""), out, ^uintptr(0), ^uintptr(0))
	sp := ui.NewStreamPrinter(term, cfg.Lang, cfg.ShowThinking)
	err := streamAndRenderThread(ctx, client, sp, out, *threadID, "", *fromCursor, *stopOnDone, nil)
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

func cmdAdmin(ctx context.Context, client *Client, gf globalFlags, args []string, out io.Writer) error {
	if len(args) == 0 || isHelpArg(args[0]) {
		_, _ = fmt.Fprintln(out, "Usage: lyonbruv admin <bootstrap|user|reconcile> ...")
		return nil
	}
	switch args[0] {
	case "bootstrap":
		fs := newFlagSet("admin bootstrap")
		username := fs.String("username", "linyang", "Initial admin username")
		password := fs.String("password", "", "Initial admin password")
		email := fs.String("email", "", "Email (optional)")
		claimID := fs.String("claim-user-id", "user-1", "Legacy user_id to claim")
		if help, err := parseSubFlags(fs, args[1:], nil, &gf, "Usage: lyonbruv admin bootstrap [--username <name>] [--password <pass>] [--email <email>] [--claim-user-id <id>] [--json]", out); help || err != nil {
			return err
		}
		pw := *password
		if pw == "" {
			var err error
			pw, err = readPasswordPrompt(out, "Initial Admin Password: ")
			if err != nil {
				return err
			}
		}
		u, err := client.AdminBootstrap(ctx, *username, pw, *email, *claimID)
		if err != nil {
			return err
		}
		if gf.jsonOut {
			return writeJSON(out, u)
		}
		_, _ = fmt.Fprintf(out, "Bootstrapped admin @%s (user_id=%s · role=%s)\n", u.Username, u.UserID, u.Role)
		return nil

	case "user":
		if len(args) > 1 && isHelpArg(args[1]) {
			_, _ = fmt.Fprintln(out, "Usage: lyonbruv admin user <list|add|disable> [--json]")
			return nil
		}
		if len(args) < 2 || args[1] == "list" {
			rest := []string(nil)
			if len(args) >= 2 && args[1] == "list" {
				rest = args[2:]
			}
			fs := newFlagSet("admin user list")
			if help, err := parseSubFlags(fs, rest, nil, &gf, "Usage: lyonbruv admin user list [--json]", out); help || err != nil {
				return err
			}
			users, err := client.AdminListUsers(ctx)
			if err != nil {
				return err
			}
			if gf.jsonOut {
				return writeJSON(out, users)
			}
			for _, u := range users {
				_, _ = fmt.Fprintf(out, "%s\t@%-16s\trole=%-6s\tstatus=%s\t%s\n", u.UserID, u.Username, u.Role, u.Status, u.Email)
			}
			return nil
		}
		switch args[1] {
		case "add":
			fs := newFlagSet("admin user add")
			username := fs.String("username", "", "Username")
			password := fs.String("password", "", "Password")
			role := fs.String("role", "user", "Role: user|admin")
			email := fs.String("email", "", "Email")
			if help, err := parseSubFlags(fs, args[2:], nil, &gf, "Usage: lyonbruv admin user add --username <name> [--password <pass>] [--role user|admin] [--email <email>] [--json]", out); help || err != nil {
				return err
			}
			if *username == "" {
				return fmt.Errorf("--username is required")
			}
			u, err := client.AdminUpsertUser(ctx, map[string]any{
				"username": *username, "password": *password, "role": *role, "email": *email,
			})
			if err != nil {
				return err
			}
			if gf.jsonOut {
				return writeJSON(out, u)
			}
			_, _ = fmt.Fprintf(out, "Created @%s (%s · role=%s)\n", u.Username, u.UserID, u.Role)
			return nil
		case "disable":
			fs := newFlagSet("admin user disable")
			if help, err := parseSubFlags(fs, args[2:], nil, &gf, "Usage: lyonbruv admin user disable <user_id> [--json]", out); help || err != nil {
				return err
			}
			if fs.NArg() < 1 {
				return fmt.Errorf("usage: lyonbruv admin user disable <user_id>")
			}
			u, err := client.AdminUpsertUser(ctx, map[string]any{"user_id": fs.Arg(0), "status": "DISABLED"})
			if err != nil {
				return err
			}
			if gf.jsonOut {
				return writeJSON(out, u)
			}
			_, _ = fmt.Fprintf(out, "Disabled @%s (%s)\n", u.Username, u.UserID)
			return nil
		default:
			return fmt.Errorf("usage: lyonbruv admin user <list|add|disable>")
		}

	case "reconcile":
		fs := newFlagSet("admin reconcile")
		threadID := fs.String("thread", "", "Thread ID")
		stepID := fs.String("step", "", "Step ID")
		outcome := fs.String("outcome", "", "Outcome: COMPLETED | FAILED")
		evidence := fs.String("evidence", "", "Verification evidence")
		summary := fs.String("result-summary", "", "Optional result summary")
		if help, err := parseSubFlags(fs, args[1:], nil, &gf, `Usage: lyonbruv admin reconcile --thread <tid> --step <step_id> --outcome <COMPLETED|FAILED> --evidence "<text>" [--json]`, out); help || err != nil {
			return err
		}
		if *threadID == "" || *stepID == "" || *outcome == "" || *evidence == "" {
			return fmt.Errorf("--thread, --step, --outcome, and --evidence are required")
		}
		resp, err := client.AdminReconcileStep(ctx, *threadID, *stepID, ReconcileStepReq{
			Outcome:       strings.ToUpper(strings.TrimSpace(*outcome)),
			Evidence:      *evidence,
			ResultSummary: *summary,
		})
		if err != nil {
			return err
		}
		if gf.jsonOut {
			return writeJSON(out, resp)
		}
		_, _ = fmt.Fprintf(out, "thread_id=%s step_id=%s outcome=%s status=%s\n",
			*threadID, *stepID, firstNonEmpty(resp.Outcome, *outcome), emptyDash(firstNonEmpty(resp.Status, "RECONCILED")))
		return nil

	default:
		return fmt.Errorf("usage: lyonbruv admin <bootstrap|user|reconcile> ...")
	}
}

func cmdSnapshot(ctx context.Context, client *Client, gf globalFlags, args []string, out io.Writer) error {
	fs := newFlagSet("snapshot")
	wid := fs.String("workspace", "", "Workspace ID")
	if help, err := parseSubFlags(fs, args, nil, &gf, "Usage: lyonbruv snapshot --workspace <wid> [--json]", out); help || err != nil {
		return err
	}
	if *wid == "" {
		return fmt.Errorf("--workspace is required")
	}
	snap, err := client.CreateSnapshot(ctx, *wid)
	if err != nil {
		return err
	}
	if gf.jsonOut {
		return writeJSON(out, snap)
	}
	_, _ = fmt.Fprintf(out, "snapshot_id=%s workspace_id=%s status=%s\n", snap.SnapshotID, *wid, emptyDash(snap.Status))
	return nil
}

func cmdSkill(ctx context.Context, client *Client, gf globalFlags, args []string, out io.Writer) error {
	if len(args) > 0 && isHelpArg(args[0]) {
		_, _ = fmt.Fprintln(out, "Usage: lyonbruv skill <list|publish|install> [--json]")
		return nil
	}
	if len(args) == 0 || args[0] == "list" {
		rest := args
		if len(args) > 0 && args[0] == "list" {
			rest = args[1:]
		}
		fs := newFlagSet("skill list")
		if help, err := parseSubFlags(fs, rest, nil, &gf, "Usage: lyonbruv skill list [--json]", out); help || err != nil {
			return err
		}
		skills, err := client.ListSkills(ctx)
		if err != nil {
			return err
		}
		if gf.jsonOut {
			return writeJSON(out, skills)
		}
		for _, s := range skills {
			_, _ = fmt.Fprintf(out, "%s@%s\t%s\n", s.Name, s.Version, s.Summary)
		}
		return nil
	}
	if args[0] == "publish" {
		fs := newFlagSet("skill publish")
		name := fs.String("name", "", "Skill name")
		version := fs.String("version", "", "Skill version")
		summary := fs.String("summary", "", "Skill summary")
		if help, err := parseSubFlags(fs, args[1:], nil, &gf, "Usage: lyonbruv skill publish --name <name> --version <ver> [--summary <text>] [--json]", out); help || err != nil {
			return err
		}
		if *name == "" || *version == "" {
			return fmt.Errorf("--name and --version are required")
		}
		sk, err := client.PublishSkill(ctx, PublishSkillReq{Name: *name, Version: *version, Summary: *summary})
		if err != nil {
			return err
		}
		if gf.jsonOut {
			return writeJSON(out, sk)
		}
		_, _ = fmt.Fprintf(out, "skill_id=%s name=%s version=%s\n", emptyDash(sk.SkillID), sk.Name, sk.Version)
		return nil
	}
	if args[0] == "install" {
		return cmdSkillInstall(ctx, client, gf, args[1:], out)
	}
	return fmt.Errorf("usage: lyonbruv skill <list|publish|install>")
}

func cmdArtifact(ctx context.Context, client *Client, gf globalFlags, args []string, out io.Writer) error {
	if len(args) == 0 || isHelpArg(args[0]) {
		_, _ = fmt.Fprintln(out, "Usage: lyonbruv artifact download <artifact_id> [--json]")
		return nil
	}
	if args[0] != "download" {
		return fmt.Errorf("usage: lyonbruv artifact download <artifact_id>")
	}
	fs := newFlagSet("artifact download")
	if help, err := parseSubFlags(fs, args[1:], nil, &gf, "Usage: lyonbruv artifact download <artifact_id> [--json]", out); help || err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("usage: lyonbruv artifact download <artifact_id>")
	}
	resp, err := client.DownloadArtifact(ctx, fs.Arg(0))
	if err != nil {
		return err
	}
	if gf.jsonOut {
		return writeJSON(out, resp)
	}
	_, _ = fmt.Fprintf(out, "artifact_id=%s download_url=%s\n", resp.ArtifactID, resp.DownloadURL)
	return nil
}

func isHelpArg(a string) bool {
	return a == "-h" || a == "--help" || a == "help"
}

func newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

// parseSubFlags parses subcommand flags with consistent support for:
// - `-h` / `--help` (prints usage and returns helpShown=true, err=nil without executing)
// - trailing `--json` (updates gf.jsonOut even when placed after positional args)
// - flags appearing after positional arguments
func parseSubFlags(fs *flag.FlagSet, args []string, boolFlags map[string]bool, gf *globalFlags, usage string, out io.Writer) (bool, error) {
	bf := make(map[string]bool, len(boolFlags)+4)
	for k, v := range boolFlags {
		bf[k] = v
	}
	bf["h"] = true
	bf["help"] = true
	bf["json"] = true

	var jsonVal *bool
	if fs.Lookup("json") == nil {
		def := false
		if gf != nil {
			def = gf.jsonOut
		}
		jsonVal = fs.Bool("json", def, "Output as JSON")
	}

	reordered := reorderFlags(args, bf)
	for _, a := range reordered {
		if a == "--" {
			break
		}
		if a == "-h" || a == "--help" {
			if out != nil && strings.TrimSpace(usage) != "" {
				_, _ = fmt.Fprintln(out, usage)
			}
			return true, nil
		}
	}

	if err := fs.Parse(reordered); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			if out != nil && strings.TrimSpace(usage) != "" {
				_, _ = fmt.Fprintln(out, usage)
			}
			return true, nil
		}
		return false, err
	}
	if gf != nil && jsonVal != nil {
		gf.jsonOut = *jsonVal
	}
	return false, nil
}

// reorderFlags moves flags before positional arguments so Go's flag.FlagSet accepts both orders.
func reorderFlags(args []string, boolFlags map[string]bool) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i:]...)
			break
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			flags = append(flags, a)
			if !strings.Contains(a, "=") {
				name := strings.TrimLeft(a, "-")
				if name != "h" && name != "help" && !boolFlags[name] && i+1 < len(args) {
					i++
					flags = append(flags, args[i])
				}
			}
			continue
		}
		pos = append(pos, a)
	}
	return append(flags, pos...)
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func printRootUsage(out io.Writer, showAll bool) {
	_, _ = fmt.Fprintf(out, `lyonbruv %s — Lyon Bruv Developer CLI & Multi-Bot Terminal

Interactive Usage:
  lyonbruv [flags]                     Start a clean new interactive session
  lyonbruv -c | --continue             Resume the latest session for this directory
  lyonbruv -r | --resume [session_id]  Resume a session by ID or interactive picker
  lyonbruv --local [dir] | --cloud     Select local workspace or cloud computer
  lyonbruv --model <id> [--repo o/r]   Override model or mount Git repo

One-Shot / Review:
  lyonbruv -p "<prompt>" [-c] [-y|--yolo] [--model <id>] [--output-format text|json|stream-json]
  echo "<prompt>" | lyonbruv -p -
  lyonbruv review [--uncommitted | --base <ref> | --commit <sha>] [--local dir] [--json]

Core Commands:
  login      Sign in to Lyon (--username / --token)
  logout     Sign out, revoke token, and stop local ws-daemon processes
  register   Create a new account
  sessions   List or remove sessions (lyonbruv sessions [list | rm <id>])
  status     Show account, runtime_url, default model, daemon & capabilities
  doctor     Run connectivity, auth, model, config & optional --probe checks
  models     List, connect, set default, or remove models
  plugin     Browse market, install, upload, or remove capability packages
  repo       Manage Git connections, clone, switch, push, and create PRs
  bot        Manage persistent peer bots (list | new | rm | progress)
  version    Print lyonbruv version
`, Version)

	if !showAll {
		_, _ = fmt.Fprintln(out, "\nRun 'lyonbruv help --all' for advanced automation & daemon commands.")
		return
	}

	_, _ = fmt.Fprintln(out, `
Advanced (Automation, Scripting & Local Daemon):
  exec       One-shot prompt execution (alias of -p)
  daemon     Manage per-directory ws-daemon (start | stop [--all] | status [--all] | logs)
  session    Low-level session management (create | list | rm)
  ask        Submit a turn to a specific --thread / --session [--wait]
  steer      Inject live steering instructions into an active turn
  cancel     Cancel an active turn
  pause      Pause an active turn
  resume     Resume a paused turn (--revision <rev>)
  compact    Trigger context compaction on a thread
  inbox      List or resolve Needs You inbox items (list | resolve)
  swarm      Inspect, merge, or discard swarm worktrees
  cloud      Wake cloud computer (lyonbruv cloud wake --session <sid>)
  attach     Stream Plane-2 SSE events for a thread
  snapshot   Create a workspace snapshot
  artifact   Get download URL for an artifact
  wait       Block until a thread/bot reaches idle|blocked|done|any
  skill      List, publish, or install skills directly
  mcp        List, add, or remove MCP servers directly
  admin      Admin bootstrap, user management & UNKNOWN step reconcile
  whoami     Compatibility alias for 'lyonbruv status'`)
}

// parseInt64Default is kept for safe flag/env parsing helpers if needed.
func parseInt64Default(s string, def int64) int64 {
	v, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil {
		return def
	}
	return v
}
