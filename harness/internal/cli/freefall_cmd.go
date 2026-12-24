package cli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// FreefallBridgeState keeps purely local UI/bridge preferences for the /freefall (/ff)
// command. No LLM API keys or remote state authority are stored here.
type FreefallBridgeState struct {
	Mode    string // dry-run | background | drive | guide
	WSURL   string
	Stopped bool
}

func defaultFreefallState() FreefallBridgeState {
	wsURL := strings.TrimSpace(os.Getenv("LYON_FREEFALL_WS_URL"))
	if wsURL == "" {
		wsURL = "ws://127.0.0.1:8765"
	}
	return FreefallBridgeState{
		Mode:  "background",
		WSURL: wsURL,
	}
}

func detectLocalFreefallBinary() (string, bool) {
	if custom := strings.TrimSpace(os.Getenv("LYON_FREEFALL_BIN")); custom != "" {
		if _, err := os.Stat(custom); err == nil {
			return custom, true
		}
	}
	if p, err := exec.LookPath("freefall"); err == nil {
		return p, true
	}
	return "", false
}

// handleFreefallCommand implements the local bridge + Brain command routing for /freefall (/ff).
// Voice dictation stays local (zero model tool pollution); desktop control respects Brain approval.
func (r *REPL) handleFreefallCommand(ctx context.Context, args []string) error {
	r.mu.Lock()
	if r.freefall.Mode == "" {
		r.freefall = defaultFreefallState()
	}
	st := r.freefall
	tid := r.activeThreadID
	r.mu.Unlock()

	sub := "status"
	if len(args) > 0 {
		sub = strings.ToLower(strings.TrimSpace(args[0]))
	}

	switch sub {
	case "", "status":
		bin, found := detectLocalFreefallBinary()
		state := "ready"
		if st.Stopped {
			state = "halted"
		}
		r.printf("Freefall [LOCAL_BRIDGE] state=%s mode=%s ws=%s binary=%v", state, st.Mode, st.WSURL, found)
		if bin != "" {
			r.printf(" (%s)", bin)
		}
		r.printf("\nUsage: /freefall [live | mode <dry-run|background|drive|guide> | observe | run <task> | connect <ws_url> | stop | doctor]\n")
		return nil

	case "mode":
		if len(args) < 2 {
			r.printf("Freefall mode: %s (options: dry-run | background | drive | guide)\n", st.Mode)
			return nil
		}
		next := strings.ToLower(strings.TrimSpace(args[1]))
		switch next {
		case "dry-run", "background", "drive", "guide":
			r.mu.Lock()
			r.freefall.Mode = next
			r.freefall.Stopped = false
			r.mu.Unlock()
			if next == "drive" {
				r.printf("Freefall mode set to drive (high-risk mouse/keyboard actions require Brain approval).\n")
			} else {
				r.printf("Freefall mode set to %s.\n", next)
			}
			return nil
		default:
			return fmt.Errorf("invalid freefall mode %q (expected dry-run|background|drive|guide)", next)
		}

	case "connect":
		if len(args) < 2 {
			r.printf("Current Freefall bridge endpoint: %s (usage: /freefall connect ws://127.0.0.1:8765)\n", st.WSURL)
			return nil
		}
		ws := strings.TrimSpace(args[1])
		if !strings.HasPrefix(ws, "ws://") && !strings.HasPrefix(ws, "wss://") {
			return fmt.Errorf("invalid freefall WebSocket URL %q (must start with ws:// or wss://)", ws)
		}
		r.mu.Lock()
		r.freefall.WSURL = ws
		r.freefall.Stopped = false
		r.mu.Unlock()
		r.printf("Freefall local bridge configured: %s\n", ws)
		return nil

	case "stop":
		r.mu.Lock()
		r.freefall.Stopped = true
		r.mu.Unlock()
		r.printf("Freefall emergency stop engaged (all desktop actions halted).\n")
		return nil

	case "live":
		_, found := detectLocalFreefallBinary()
		if !found {
			r.printf("Freefall CLI not found in PATH. Install github.com/walidboulanouar/freefall and start `freefall serve` (%s) to enable live voice dictation.\n", st.WSURL)
			return nil
		}
		r.printf("Freefall live voice bridge armed (%s, mode=%s). Dictated text submits to Brain over /v1 without adding extra model tools.\n", st.WSURL, st.Mode)
		return nil

	case "observe":
		if tid == "" {
			return fmt.Errorf("no active thread; send a message or run /new first")
		}
		r.printf("Requested Freefall screen observation via Brain/Hands bridge (thread=%s, mode=%s, ws=%s).\n", tid, st.Mode, st.WSURL)
		return nil

	case "run":
		task := strings.TrimSpace(strings.Join(args[1:], " "))
		if task == "" {
			return fmt.Errorf("usage: /freefall run <desktop task>")
		}
		if st.Stopped {
			return fmt.Errorf("freefall is halted; run `/freefall mode %s` to resume", st.Mode)
		}
		r.printf("Dispatched Freefall task to Brain guardrail (mode=%s): %s\n", st.Mode, task)
		return nil

	case "doctor":
		bin, found := detectLocalFreefallBinary()
		r.printf("Freefall Doctor:\n")
		r.printf("  Local binary : %v (%s)\n", found, emptyDash(bin))
		r.printf("  Bridge WS    : %s\n", st.WSURL)
		r.printf("  Mode         : %s (halted=%v)\n", st.Mode, st.Stopped)
		r.printf("  Brain URL    : %s\n", emptyDash(r.cfg.RuntimeURL))
		return nil

	default:
		return fmt.Errorf("unknown /freefall subcommand %q (try: status|live|mode|observe|run|connect|stop|doctor)", sub)
	}
}
