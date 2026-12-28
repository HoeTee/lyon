package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/king-ly01/lyon-core/internal/hands"
)

func main() {
	if len(os.Args) >= 4 && os.Args[1] == "isolated-exec" {
		if err := isolatedExec(os.Args[2], os.Args[3:]); err != nil {
			log.Fatal("cloud exec isolation failed: ", err)
		}
		return
	}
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
	auth := fs.Bool("auth-stdin", false, "read holder IPC capability from stdin")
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

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var key string
	if *auth {
		buf := make([]byte, 64)
		if _, err := io.ReadFull(os.Stdin, buf); err != nil {
			return err
		}
		key = string(buf)
	}
	return hands.RunHolder(ctx, hands.HolderOptions{Key: key,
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

func envBool(k string) bool {
	v := strings.TrimSpace(os.Getenv(k))
	return v == "1" || strings.EqualFold(v, "true") || strings.EqualFold(v, "yes")
}

func runDaemonCmd(args []string) error {
	fs := flag.NewFlagSet("ws-daemon", flag.ContinueOnError)
	mode := fs.String("mode", envOr("MODE", "local"), "Execution mode: cloud | local")
	root := fs.String("root", envOr("WORKSPACE_ROOT", "."), "Workspace root directory")
	tunnel := fs.String("tunnel", envOr("TUNNEL_ADDR", ""), "Control plane tunnel address (gRPC host:port or http(s)://...)")
	workspaceID := fs.String("workspace-id", envOr("WORKSPACE_ID", ""), "Workspace ID")
	pairToken := fs.String("pair-token", envOr("PAIR_TOKEN", ""), "Short-lived pairing token")
	stateDir := fs.String("state-dir", envOr("WS_STATE_DIR", ""), "State directory for 24h step index, approvals, and keptPty metadata")
	useTLS := fs.Bool("tls", envBool("LYON_TUNNEL_TLS"), "Force TLS for gRPC tunnel connection")
	caCert := fs.String("ca-cert", envOr("LYON_CA_CERT", ""), "Path to custom root CA PEM file for TLS verification")
	insecureDev := fs.Bool("insecure-dev", envBool("LYON_TUNNEL_INSECURE"), "Allow plaintext gRPC/HTTP connections for development")
	sandboxCmd := fs.String("sandbox", envOr("LYON_SANDBOX_WRAPPER", ""), "Optional exec sandbox wrapper (e.g. bwrap, sandbox-exec)")

	if err := fs.Parse(args); err != nil {
		return err
	}

	d, err := hands.NewDaemon(hands.DaemonConfig{
		Mode:        *mode,
		IsolateExec: runtime.GOOS == "linux" && hands.NormalizeMode(*mode) == hands.ModeCloud && !strings.EqualFold(strings.TrimSpace(*sandboxCmd), "bwrap"),
		RootDir:     *root,
		TunnelAddr:  *tunnel,
		WorkspaceID: *workspaceID,
		PairToken:   *pairToken,
		StateDir:    *stateDir,
		TLS:         *useTLS,
		CACertPath:  *caCert,
		InsecureDev: *insecureDev,
		SandboxCmd:  *sandboxCmd,
	})
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	err = d.Run(ctx)
	if err == context.Canceled {
		return nil
	}
	return err
}
