package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/king-ly01/lyon-core/internal/hands"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "hold" {
		if err := runHoldCmd(os.Args[2:]); err != nil {
			log.Fatalf("ws-daemon hold: %v", err)
		}
		return
	}
	if err := runDaemonCmd(os.Args[1:]); err != nil {
		log.Fatalf("ws-daemon: %v", err)
	}
}

func runHoldCmd(args []string) error {
	fs := flag.NewFlagSet("hold", flag.ContinueOnError)
	socketPath := fs.String("socket", "", "Unix domain socket path for holder control/attach")
	cwd := fs.String("cwd", "", "Working directory for child process")
	cols := fs.Uint("cols", 120, "Initial PTY columns")
	rows := fs.Uint("rows", 36, "Initial PTY rows")
	graceSec := fs.Int("grace-sec", 300, "Grace period in seconds to keep socket alive after exit")

	if err := fs.Parse(args); err != nil {
		return err
	}
	argv := fs.Args()
	if len(argv) > 0 && argv[0] == "--" {
		argv = argv[1:]
	}
	if len(argv) == 0 {
		return fmt.Errorf("missing command argv after --")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()

	return hands.RunHolder(ctx, hands.HolderOptions{
		SocketPath: *socketPath,
		Cwd:        *cwd,
		Argv:       argv,
		Cols:       uint16(*cols),
		Rows:       uint16(*rows),
		Env:        os.Environ(),
		Grace:      time.Duration(*graceSec) * time.Second,
	})
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func runDaemonCmd(args []string) error {
	fs := flag.NewFlagSet("ws-daemon", flag.ContinueOnError)
	mode := fs.String("mode", envOr("MODE", "local"), "Execution mode: cloud | local")
	root := fs.String("root", envOr("WORKSPACE_ROOT", "."), "Workspace root directory")
	tunnel := fs.String("tunnel", envOr("TUNNEL_ADDR", ""), "Control plane tunnel address (gRPC host:port or http(s)://...)")
	workspaceID := fs.String("workspace-id", envOr("WORKSPACE_ID", ""), "Workspace ID")
	pairToken := fs.String("pair-token", envOr("PAIR_TOKEN", ""), "Short-lived pairing token")
	stateDir := fs.String("state-dir", envOr("WS_STATE_DIR", ""), "State directory for 24h step index and keptPty metadata")

	if err := fs.Parse(args); err != nil {
		return err
	}

	d, err := hands.NewDaemon(hands.DaemonConfig{
		Mode:        *mode,
		RootDir:     *root,
		TunnelAddr:  *tunnel,
		WorkspaceID: *workspaceID,
		PairToken:   *pairToken,
		StateDir:    *stateDir,
	})
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	err = d.Run(ctx)
	if err == context.Canceled {
		return nil
	}
	return err
}
