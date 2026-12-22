package skydive

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/king-ly01/lyonex/internal/cli"
)

// RunCLI executes the Skydive <-> Lysen /v1 NDJSON bridge CLI using progName for flag usage and diagnostics.
func RunCLI(progName string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if strings.TrimSpace(progName) == "" {
		progName = "lysen-skydive"
	}
	fs := flag.NewFlagSet(progName, flag.ContinueOnError)
	fs.SetOutput(stderr)

	panelDir := fs.String("panel-dir", "", "Directory containing HarnessPanel.exe and integrity.json")
	stdioMode := fs.Bool("stdio", false, "Connect NDJSON bridge directly to stdin/stdout (Linux/CI mock-panel mode)")
	serverURL := fs.String("server", "", "Lysen /v1 server URL (overrides config)")
	token := fs.String("token", "", "Lysen user Bearer token (overrides config)")
	configPath := fs.String("config", "", "Path to Lysen CLI config.json")
	modelLabel := fs.String("model", "", "Optional display model label in the floating panel")
	execHint := fs.String("execution-hint", "AUTO", "Turn execution hint: AUTO | LOCAL | CLOUD")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	if *stdioMode && strings.TrimSpace(*panelDir) != "" {
		_, _ = fmt.Fprintf(stderr, "%s: --stdio and --panel-dir are mutually exclusive\n", progName)
		return 2
	}
	if !*stdioMode && strings.TrimSpace(*panelDir) == "" {
		_, _ = fmt.Fprintf(stderr, "%s: specify either --panel-dir <path> or --stdio\n", progName)
		return 2
	}

	cfg, err := loadClientConfig(*configPath)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "%s: load config: %v\n", progName, err)
		return 1
	}
	if s := strings.TrimSpace(*serverURL); s != "" {
		cfg.RuntimeURL = strings.TrimRight(s, "/")
	}
	if t := strings.TrimSpace(*token); t != "" {
		cfg.UserAPIKey = t
	}

	client := cli.NewClient(cfg)
	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	opts := Options{
		Model:         strings.TrimSpace(*modelLabel),
		ExecutionHint: strings.TrimSpace(*execHint),
		Logger:        logger,
	}

	ctx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	if *stdioMode {
		bridge := NewBridge(client, stdin, stdout, opts)
		if err := bridge.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
			_, _ = fmt.Fprintf(stderr, "%s: %v\n", progName, err)
			return 1
		}
		return 0
	}

	return runPanelSubprocess(ctx, progName, strings.TrimSpace(*panelDir), client, opts, stderr)
}

func loadClientConfig(explicitPath string) (cli.Config, error) {
	path := strings.TrimSpace(explicitPath)
	if path == "" {
		def := cli.DefaultConfigPath()
		legacy := cli.LegacyConfigPath()
		if _, err := os.Stat(def); errors.Is(err, os.ErrNotExist) {
			if _, lErr := os.Stat(legacy); errors.Is(lErr, os.ErrNotExist) {
				if home, hErr := os.UserHomeDir(); hErr == nil && home != "" {
					alt := filepath.Join(home, ".lyon", "config.json")
					if _, aErr := os.Stat(alt); aErr == nil {
						path = alt
					}
				}
			}
		}
	}
	return cli.LoadConfig(path)
}

func runPanelSubprocess(sigCtx context.Context, progName, panelDir string, client *cli.Client, opts Options, stderr io.Writer) int {
	if err := VerifyPanelIntegrity(panelDir); err != nil {
		_, _ = fmt.Fprintf(stderr, "%s: %v\n", progName, err)
		return 1
	}

	exePath := filepath.Join(panelDir, PanelExecutableName)
	procCtx, cancelProc := context.WithCancel(context.Background())
	defer cancelProc()

	cmd := exec.CommandContext(procCtx, exePath, "--plugin")
	cmd.Dir = panelDir

	panelIn, err := cmd.StdinPipe()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "%s: panel stdin pipe: %v\n", progName, err)
		return 1
	}
	panelOut, err := cmd.StdoutPipe()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "%s: panel stdout pipe: %v\n", progName, err)
		return 1
	}

	if err := cmd.Start(); err != nil {
		_, _ = fmt.Fprintf(stderr, "%s: start %s: %v\n", progName, PanelExecutableName, err)
		return 1
	}

	bridgeCtx, cancelBridge := context.WithCancel(procCtx)
	defer cancelBridge()

	bridge := NewBridge(client, panelOut, panelIn, opts)
	bridgeDone := make(chan error, 1)
	go func() {
		bridgeDone <- bridge.Run(bridgeCtx)
	}()

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- cmd.Wait()
	}()

	select {
	case <-sigCtx.Done():
		// Graceful shutdown: ask HarnessPanel.exe to exit, stop the bridge so no
		// concurrent emit races with panelIn.Close(), then close stdin and wait.
		_ = bridge.SendControl("exit")
		cancelBridge()
		<-bridgeDone
		_ = panelIn.Close()
		select {
		case <-waitDone:
		case <-time.After(2 * time.Second):
			cancelProc()
			<-waitDone
		}
		return 0

	case err := <-waitDone:
		cancelBridge()
		<-bridgeDone
		_ = panelIn.Close()
		if err != nil && !errors.Is(err, context.Canceled) {
			_, _ = fmt.Fprintf(stderr, "%s: panel exited: %v\n", progName, err)
			return 1
		}
		return 0

	case err := <-bridgeDone:
		_ = bridge.SendControl("exit")
		_ = panelIn.Close()
		select {
		case <-waitDone:
		case <-time.After(2 * time.Second):
			cancelProc()
			<-waitDone
		}
		if err != nil && !errors.Is(err, context.Canceled) {
			_, _ = fmt.Fprintf(stderr, "%s: bridge error: %v\n", progName, err)
			return 1
		}
		return 0
	}
}
