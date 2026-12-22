package cli

import (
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

	"github.com/king-ly01/lyonex/internal/tui"
	"github.com/king-ly01/lyonex/internal/ui"
)

// Version is the thin lysen CLI version matching contracts/v1/openapi.yaml.
var Version = "4.6.0"

// Main is the process entrypoint invoked by cmd/lysen/main.go (and legacy cmd/lyon/main.go, cmd/lyonex/main.go).
func Main(args []string) int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	return Run(ctx, args, os.Stdin, os.Stdout, os.Stderr)
}

type globalFlags struct {
	runtimeURL   string
	apiKey       string
	adminAPIKey  string
	configPath   string
	sessionID    string
	localDir     string
	localSet     bool
	cloud        bool
	inline       bool
	wsDaemonBin     string
	noDaemon        bool
	ephemeralDaemon bool
	jsonOut         bool
	printPrompt  string
	printMode    bool
	continueLast bool
	autoApprove  bool
	outputFormat string
	modelID      string
	repoSpec     string
}

var knownSubcommands = map[string]bool{
	"login":    true,
	"register": true,
	"whoami":   true,
	"logout":   true,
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
		_, _ = fmt.Fprintf(out, "lysen %s (%s/%s)\n", Version, runtime.GOOS, runtime.GOARCH)
		return 0
	}
	if subcmd == "help" {
		printRootUsage(out)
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
		if err := runDoctorCmd(ctx, client, cfg, gf, out); err != nil {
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
			return gf, "", nil, fmt.Errorf("unknown command %q (run 'lysen help')", a)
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
			return gf, "help", nil, nil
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
			gf.inline = true
			if hasEq {
				v, err := strconv.ParseBool(eqVal)
				if err != nil {
					return gf, "", nil, err
				}
				gf.inline = v
			}
		case "cloud":
			gf.cloud = true
		case "no-daemon":
			gf.noDaemon = true
		case "ephemeral-daemon":
			gf.ephemeralDaemon = true
		case "json":
			gf.jsonOut = true
		case "c", "continue":
			gf.continueLast = true
		case "y", "yes", "yolo", "auto-approve", "dangerously-skip-permissions":
			gf.autoApprove = true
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
	opts, err := startSession(ctx, client, cfg, gf, errOut)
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
	case "whoami":
		return cmdWhoami(ctx, client, gf, out)
	case "logout":
		return cmdLogout(ctx, client, cfg, gf, out)
	case "repo":
		return cmdRepo(ctx, client, cfg, gf, args, out)
	case "plugin":
		return cmdPlugin(ctx, client, gf, args, out)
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
		return cmdBot(ctx, client, gf, args, out)
	case "swarm":
		return cmdSwarm(ctx, client, gf, args, out)
	case "cloud":
		return cmdCloud(ctx, client, gf, args, out)
	case "attach":
		return cmdAttach(ctx, client, cfg, gf, args, out)
	case "admin":
		return cmdAdmin(ctx, client, gf, args, out)
	case "models":
		return cmdModels(ctx, client, gf, args, out)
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

func cmdSession(ctx context.Context, client *Client, cfg Config, gf globalFlags, args []string, out io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: lysen session <create|list>")
	}
	switch args[0] {
	case "list":
		sessions, err := client.ListSessions(ctx)
		if err != nil {
			return err
		}
		if gf.jsonOut {
			return writeJSON(out, sessions)
		}
		for _, s := range sessions {
			_, _ = fmt.Fprintf(out, "%s\tstatus=%s\tlocal=%s\tcloud=%s\n",
				s.SessionID, emptyDash(s.Status), emptyDash(s.DefaultWorkspaceID), emptyDash(s.CloudWorkspaceID))
		}
		return nil

	case "create":
		fs := newFlagSet("session create")
		localDir := fs.String("local", "", "Local workspace directory")
		cloud := fs.Bool("cloud", false, "Create pure cloud session")
		noDaemon := fs.Bool("no-daemon", gf.noDaemon, "Pair without spawning ws-daemon")
		if err := fs.Parse(reorderFlags(args[1:], map[string]bool{"cloud": true, "no-daemon": true})); err != nil {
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
		return fmt.Errorf("usage: lysen session <create|list>")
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
	wait := fs.Bool("wait", false, "Stream Plane-2 SSE events until turn finishes")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"wait": true})); err != nil {
		return err
	}
	prompt := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if prompt == "" {
		return fmt.Errorf("usage: lysen ask --thread <tid> [--wait] \"<prompt>\"")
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
	fs := newFlagSet(strings.ToLower(kind))
	threadID := fs.String("thread", "", "Thread ID")
	turnID := fs.String("turn", "", "Turn ID")
	rev := fs.Int64("revision", 0, "Expected revision (for RESUME)")
	if err := fs.Parse(reorderFlags(args, nil)); err != nil {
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
	if err := fs.Parse(reorderFlags(args, nil)); err != nil {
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
	if len(args) == 0 {
		return fmt.Errorf("usage: lysen inbox <list|resolve>")
	}
	switch args[0] {
	case "list":
		fs := newFlagSet("inbox list")
		status := fs.String("status", "OPEN", "Filter status")
		if err := fs.Parse(reorderFlags(args[1:], nil)); err != nil {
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
		if err := fs.Parse(reorderFlags(args[1:], nil)); err != nil {
			return err
		}
		pos := fs.Args()
		if len(pos) < 1 {
			return fmt.Errorf("usage: lysen inbox resolve <item_id> [--decision ...] [--answer ...] [--config-sha ...]")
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
		return fmt.Errorf("usage: lysen inbox <list|resolve>")
	}
}

func cmdBot(ctx context.Context, client *Client, gf globalFlags, args []string, out io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: lysen bot <list|new|rm|progress>")
	}
	switch args[0] {
	case "list":
		fs := newFlagSet("bot list")
		sid := fs.String("session", gf.sessionID, "Session ID")
		if err := fs.Parse(reorderFlags(args[1:], nil)); err != nil {
			return err
		}
		if *sid == "" {
			return fmt.Errorf("--session is required")
		}
		bots, err := client.ListBots(ctx, *sid)
		if err != nil {
			return err
		}
		if gf.jsonOut {
			return writeJSON(out, bots)
		}
		for _, b := range bots {
			_, _ = fmt.Fprintf(out, "%s\tslug=%s\tthread=%s\tstatus=%s\n", b.BotID, b.Slug, b.ThreadID, emptyDash(b.LifecycleStatus))
		}
		return nil

	case "new":
		fs := newFlagSet("bot new")
		sid := fs.String("session", gf.sessionID, "Session ID")
		slug := fs.String("slug", "", "Bot slug")
		prompt := fs.String("prompt", "", "Bot instructions")
		modelID := fs.String("model", "", "Model ID")
		if err := fs.Parse(reorderFlags(args[1:], nil)); err != nil {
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
			return fmt.Errorf("usage: lysen bot new --session <sid> --slug <slug> [--prompt <text>]")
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
		fs := flag.NewFlagSet("bot rm", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		sid := fs.String("session", gf.sessionID, "")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return fmt.Errorf("usage: lysen bot rm [--session <sid>] <bot_id_or_slug>")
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
		_, _ = fmt.Fprintf(out, "bot_id=%s status=REMOVING\n", target)
		return nil

	case "progress":
		if len(args) < 2 {
			return fmt.Errorf("usage: lysen bot progress <bot_id>")
		}
		prog, err := client.GetBotProgress(ctx, args[1])
		if err != nil {
			return err
		}
		if gf.jsonOut {
			return writeJSON(out, prog)
		}
		_, _ = fmt.Fprintf(out, "bot_id=%s slug=%s status=%s %s\n",
			firstNonEmpty(prog.BotID, args[1]), emptyDash(prog.Slug),
			emptyDash(firstNonEmpty(prog.LifecycleStatus, prog.Status)),
			firstNonEmpty(prog.Summary, string(prog.ProgressJSON), string(prog.Progress)))
		return nil

	default:
		return fmt.Errorf("usage: lysen bot <list|new|rm|progress>")
	}
}

func cmdSwarm(ctx context.Context, client *Client, gf globalFlags, args []string, out io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: lysen swarm <list|merge|discard>")
	}
	sub := args[0]
	fs := newFlagSet("swarm " + sub)
	wid := fs.String("workspace", "", "Workspace ID")
	if err := fs.Parse(reorderFlags(args[1:], nil)); err != nil {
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
			return fmt.Errorf("usage: lysen swarm merge --workspace <wid> <mount_id>")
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
			return fmt.Errorf("usage: lysen swarm discard --workspace <wid> <mount_id>")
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
		return fmt.Errorf("usage: lysen swarm <list|merge|discard>")
	}
}

func cmdCloud(ctx context.Context, client *Client, gf globalFlags, args []string, out io.Writer) error {
	if len(args) == 0 || args[0] != "wake" {
		return fmt.Errorf("usage: lysen cloud wake --session <sid>")
	}
	fs := newFlagSet("cloud wake")
	sid := fs.String("session", gf.sessionID, "Session ID")
	img := fs.String("image-profile", "", "Optional image profile (dev|browser)")
	if err := fs.Parse(reorderFlags(args[1:], nil)); err != nil {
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
	if err := fs.Parse(reorderFlags(args, map[string]bool{"once": true})); err != nil {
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
	if len(args) == 0 {
		return fmt.Errorf("usage: lysen admin <bootstrap|user|reconcile> ...")
	}
	switch args[0] {
	case "bootstrap":
		fs := newFlagSet("admin bootstrap")
		username := fs.String("username", "linyang", "Initial admin username")
		password := fs.String("password", "", "Initial admin password")
		email := fs.String("email", "", "Email (optional)")
		claimID := fs.String("claim-user-id", "user-1", "Legacy user_id to claim")
		if err := fs.Parse(reorderFlags(args[1:], nil)); err != nil {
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
		if len(args) < 2 || args[1] == "list" {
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
			if err := fs.Parse(reorderFlags(args[2:], nil)); err != nil {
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
			_, _ = fmt.Fprintf(out, "Created @%s (%s · role=%s)\n", u.Username, u.UserID, u.Role)
			return nil
		case "disable":
			if len(args) < 3 {
				return fmt.Errorf("usage: lysen admin user disable <user_id>")
			}
			u, err := client.AdminUpsertUser(ctx, map[string]any{"user_id": args[2], "status": "DISABLED"})
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintf(out, "Disabled @%s (%s)\n", u.Username, u.UserID)
			return nil
		default:
			return fmt.Errorf("usage: lysen admin user <list|add|disable>")
		}

	case "reconcile":
		fs := newFlagSet("admin reconcile")
		threadID := fs.String("thread", "", "Thread ID")
		stepID := fs.String("step", "", "Step ID")
		outcome := fs.String("outcome", "", "Outcome: COMPLETED | FAILED")
		evidence := fs.String("evidence", "", "Verification evidence")
		summary := fs.String("result-summary", "", "Optional result summary")
		if err := fs.Parse(reorderFlags(args[1:], nil)); err != nil {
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
		return fmt.Errorf("usage: lysen admin <bootstrap|user|reconcile> ...")
	}
}

func cmdSnapshot(ctx context.Context, client *Client, gf globalFlags, args []string, out io.Writer) error {
	fs := newFlagSet("snapshot")
	wid := fs.String("workspace", "", "Workspace ID")
	if err := fs.Parse(reorderFlags(args, nil)); err != nil {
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
	if len(args) == 0 || args[0] == "list" {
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
		if err := fs.Parse(reorderFlags(args[1:], nil)); err != nil {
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
	return fmt.Errorf("usage: lysen skill <list|publish|install>")
}

func cmdArtifact(ctx context.Context, client *Client, gf globalFlags, args []string, out io.Writer) error {
	if len(args) < 2 || args[0] != "download" {
		return fmt.Errorf("usage: lysen artifact download <artifact_id>")
	}
	resp, err := client.DownloadArtifact(ctx, args[1])
	if err != nil {
		return err
	}
	if gf.jsonOut {
		return writeJSON(out, resp)
	}
	_, _ = fmt.Fprintf(out, "artifact_id=%s download_url=%s\n", resp.ArtifactID, resp.DownloadURL)
	return nil
}

func newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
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
				if !boolFlags[name] && i+1 < len(args) {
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

func printRootUsage(out io.Writer) {
	_, _ = fmt.Fprintf(out, `lysen %s — Thin CLI Client for Lysen Workspace Agent Runtime

Interactive Usage:
  lysen [--inline] [--local [dir]] [-c|--continue] [--model ID] [--repo owner/name] [--runtime-url URL] [--api-key KEY]
  lysen --cloud [--repo owner/name] [--runtime-url URL]

Authentication & Account:
  lysen login [--github | --google | --oidc | --username <name> | --token <key>]
  lysen register [--username <name>] [--email <email>]
  lysen whoami
  lysen logout

Models, Plugins & Repositories:
  lysen models [list | connect --name <n> --base-url <url> --api-key <k> [--global] | default <id> | rm <id>]
  lysen plugin <market | list | install <preset|github:owner/repo> | upload <file> | remove <pkg_id>>
  lysen repo <connect | list | clone | use | push | pr>

One-Shot / Headless Usage (CI & Scripting):
  lysen -p "<prompt>" [--local dir] [-c|--continue] [-y|--yolo|--auto-approve] [--output-format text|json|stream-json]
  lysen exec [-y|--yolo|--auto-approve] [-c|--continue] [--output-format text|json|stream-json] "<prompt>"
  -y, --yolo, --auto-approve: allow non-catastrophic exec requests once
  lysen review [--uncommitted | --base <ref> | --commit <sha>] [--local dir] [--output-format text|json]
  echo "<prompt>" | lysen -p -
  lysen doctor

Daemon & Scripted Subcommands:
  lysen daemon start|stop|status|logs [--local <dir>]
  lysen wait [--thread <tid> | --bot <slug>] [--until idle|blocked|done|any] [--timeout 60s] [--json]
  lysen session create [--local <dir> | --cloud]
  lysen session list
  lysen ask --thread <tid> [--session <sid>] [--wait] "<prompt>"
  lysen steer --thread <tid> --turn <turn_id> "<text>"
  lysen cancel --thread <tid> --turn <turn_id>
  lysen pause --thread <tid> --turn <turn_id>
  lysen resume --thread <tid> --turn <turn_id> --revision <rev>
  lysen compact --thread <tid>
  lysen inbox list [--status OPEN]
  lysen inbox resolve <item_id> [--decision ...] [--answer ...] [--config-sha ...]
  lysen bot list|new|rm|progress ...
  lysen swarm list|merge|discard --workspace <wid> [mount_id]
  lysen cloud wake --session <sid>
  lysen attach --thread <tid> [--from-cursor <n>]
  lysen admin reconcile --thread <tid> --step <step_id> --outcome <COMPLETED|FAILED> --evidence "<text>"
  lysen models
  lysen snapshot --workspace <wid>
  lysen skill list|publish|install ...
  lysen artifact download <artifact_id>
  lysen version
`, Version)
}

// parseInt64Default is kept for safe flag/env parsing helpers if needed.
func parseInt64Default(s string, def int64) int64 {
	v, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil {
		return def
	}
	return v
}
