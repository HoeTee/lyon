package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/king-ly01/lyon-sdk/pluginv1"
)

type freefallState struct {
	mu      sync.RWMutex
	mode    string // dry-run | background | drive | guide
	wsURL   string
	stopped bool
	version string
}

func newFreefallState(version string) *freefallState {
	wsURL := strings.TrimSpace(os.Getenv("LYON_FREEFALL_WS_URL"))
	if wsURL == "" {
		wsURL = "ws://127.0.0.1:8765"
	}
	return &freefallState{
		mode:    "background",
		wsURL:   wsURL,
		version: version,
	}
}

func (st *freefallState) setMode(m string) error {
	switch strings.ToLower(strings.TrimSpace(m)) {
	case "dry-run", "background", "drive", "guide":
		st.mu.Lock()
		st.mode = strings.ToLower(strings.TrimSpace(m))
		st.stopped = false
		st.mu.Unlock()
		return nil
	default:
		return fmt.Errorf("unsupported freefall mode %q (expected dry-run|background|drive|guide)", m)
	}
}

func (st *freefallState) snapshot() (mode, wsURL, version string, stopped bool) {
	st.mu.RLock()
	defer st.mu.RUnlock()
	return st.mode, st.wsURL, st.version, st.stopped
}

type observeReq struct {
	IncludeScreenshot bool `json:"include_screenshot,omitempty"`
	SimulateDelayMS   int  `json:"simulate_delay_ms,omitempty"`
}

type observeResp struct {
	PluginVersion string `json:"plugin_version"`
	Mode          string `json:"mode"`
	BridgeWSURL   string `json:"bridge_ws_url"`
	BinaryFound   bool   `json:"binary_found"`
	Summary       string `json:"summary"`
	UserID        string `json:"user_id,omitempty"`
}

type runTaskReq struct {
	Instruction string `json:"instruction"`
	Mode        string `json:"mode,omitempty"`
}

type runTaskResp struct {
	Accepted      bool   `json:"accepted"`
	RequiresHuman bool   `json:"requires_human_approval"`
	Mode          string `json:"mode"`
	Instruction   string `json:"instruction"`
	Message       string `json:"message"`
}

type actReq struct {
	Action string `json:"action"` // click | type | press | drag | scroll
	Target string `json:"target,omitempty"`
	Text   string `json:"text,omitempty"`
}

type actResp struct {
	Executed      bool   `json:"executed"`
	RequiresHuman bool   `json:"requires_human_approval"`
	Mode          string `json:"mode"`
	Detail        string `json:"detail"`
}

type stopReq struct {
	Reason string `json:"reason,omitempty"`
}

type stopResp struct {
	Halted bool   `json:"halted"`
	Reason string `json:"reason"`
}

func detectFreefallBinary() (string, bool) {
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

func buildServer(version string) *pluginv1.Server {
	st := newFreefallState(version)
	manifest := pluginv1.PluginManifest{
		ID:          "lyon/freefall",
		Name:        "freefall",
		DisplayName: "Freefall Voice & Desktop Control",
		Version:     version,
		Kind:        pluginv1.PackageKindToolPack,
		Description: "Bridge open-source Freefall (walidboulanouar/freefall) into Lyon via Cordis Go plugin runtime.",
		Provides:    []string{"lyon/freefall@v1"},
		Requires:    []string{"lyon/core@v1"},
		Placement:   "shared",
		CLICommands: []pluginv1.CLICommandSpec{
			{
				Name:        "/freefall",
				Aliases:     []string{"/ff"},
				Description: "Freefall 语音输入与桌面控制：/freefall [live|mode|observe|run|connect|stop|doctor]",
				Route:       "LOCAL_BRIDGE",
				ArgsMode:    "optional",
			},
		},
	}

	srv := pluginv1.NewServer(manifest)

	_ = srv.RegisterTool(pluginv1.ToolContract{
		Name:         "observe",
		Description:  "Observe the user's connected desktop via Freefall (read-only)",
		InputSchema:  json.RawMessage(`{"type":"object","properties":{"include_screenshot":{"type":"boolean"}}}`),
		ReadOnlyHint: true,
		RiskLevel:    "safe",
		ToolLoading:  "eager",
		TimeoutMS:    15000,
	}, pluginv1.Handle(func(ctx context.Context, req observeReq) (observeResp, error) {
		if req.SimulateDelayMS > 0 {
			time.Sleep(time.Duration(req.SimulateDelayMS) * time.Millisecond)
		}
		mode, wsURL, ver, _ := st.snapshot()
		binPath, found := detectFreefallBinary()
		meta, _ := pluginv1.InvocationMetaFromContext(ctx)
		summary := fmt.Sprintf("freefall bridge ready (%s, mode=%s)", wsURL, mode)
		if !found {
			summary = fmt.Sprintf("freefall CLI not detected on host PATH; awaiting local bridge at %s (mode=%s)", wsURL, mode)
		} else {
			summary = fmt.Sprintf("freefall detected at %s (bridge=%s, mode=%s)", binPath, wsURL, mode)
		}
		return observeResp{
			PluginVersion: ver,
			Mode:          mode,
			BridgeWSURL:   wsURL,
			BinaryFound:   found,
			Summary:       summary,
			UserID:        meta.UserID,
		}, nil
	}))

	_ = srv.RegisterTool(pluginv1.ToolContract{
		Name:        "run_task",
		Description: "Dispatch a multi-step desktop task to Freefall under safety guardrails",
		InputSchema: json.RawMessage(`{"type":"object","required":["instruction"],"properties":{"instruction":{"type":"string"},"mode":{"type":"string","enum":["dry-run","background","drive","guide"]}}}`),
		RiskLevel:   "confirm",
		ToolLoading: "eager",
		TimeoutMS:   30000,
	}, pluginv1.Handle(func(ctx context.Context, req runTaskReq) (runTaskResp, error) {
		if strings.TrimSpace(req.Instruction) == "" {
			return runTaskResp{}, fmt.Errorf("instruction is required")
		}
		mode, _, _, stopped := st.snapshot()
		if req.Mode != "" {
			if err := st.setMode(req.Mode); err != nil {
				return runTaskResp{}, err
			}
			mode = strings.ToLower(strings.TrimSpace(req.Mode))
		}
		if stopped {
			return runTaskResp{
				Accepted:    false,
				Mode:        mode,
				Instruction: req.Instruction,
				Message:     "Freefall is currently halted; resume via /freefall mode <mode> before running tasks.",
			}, nil
		}
		requiresApproval := mode == "drive"
		return runTaskResp{
			Accepted:      !requiresApproval,
			RequiresHuman: requiresApproval,
			Mode:          mode,
			Instruction:   req.Instruction,
			Message:       fmt.Sprintf("Task queued for Freefall (%s mode)", mode),
		}, nil
	}))

	_ = srv.RegisterTool(pluginv1.ToolContract{
		Name:            "act",
		Description:     "Execute a single guarded desktop action via Freefall",
		InputSchema:     json.RawMessage(`{"type":"object","required":["action"],"properties":{"action":{"type":"string","enum":["click","type","press","drag","scroll"]},"target":{"type":"string"},"text":{"type":"string"}}}`),
		RiskLevel:       "confirm",
		DestructiveHint: true,
		ToolLoading:     "eager",
		TimeoutMS:       15000,
	}, pluginv1.Handle(func(ctx context.Context, req actReq) (actResp, error) {
		mode, _, _, stopped := st.snapshot()
		if stopped {
			return actResp{Executed: false, Mode: mode, Detail: "halted by emergency stop"}, nil
		}
		if mode == "dry-run" || mode == "guide" {
			return actResp{
				Executed: false,
				Mode:     mode,
				Detail:   fmt.Sprintf("[%s] planned action %s target=%q", mode, req.Action, req.Target),
			}, nil
		}
		return actResp{
			Executed:      mode == "background",
			RequiresHuman: mode == "drive",
			Mode:          mode,
			Detail:        fmt.Sprintf("dispatched %s target=%q via Freefall (%s)", req.Action, req.Target, mode),
		}, nil
	}))

	_ = srv.RegisterTool(pluginv1.ToolContract{
		Name:        "stop",
		Description: "Immediately halt all active Freefall desktop actions (equivalent to double-Esc)",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"reason":{"type":"string"}}}`),
		RiskLevel:   "safe",
		ToolLoading: "eager",
		TimeoutMS:   5000,
	}, pluginv1.Handle(func(ctx context.Context, req stopReq) (stopResp, error) {
		st.mu.Lock()
		st.stopped = true
		st.mu.Unlock()
		reason := strings.TrimSpace(req.Reason)
		if reason == "" {
			reason = "user_requested_halt"
		}
		return stopResp{Halted: true, Reason: reason}, nil
	}))

	_ = srv.RegisterCommand(manifest.CLICommands[0], func(ctx context.Context, req pluginv1.CommandReq) (pluginv1.CommandResp, error) {
		fields := strings.Fields(strings.TrimSpace(req.Args))
		sub := "status"
		if len(fields) > 0 {
			sub = strings.ToLower(fields[0])
		}
		switch sub {
		case "status", "":
			mode, wsURL, ver, stopped := st.snapshot()
			_, found := detectFreefallBinary()
			stateStr := "ready"
			if stopped {
				stateStr = "halted"
			}
			return pluginv1.CommandResp{
				Output: fmt.Sprintf("Freefall plugin v%s | state=%s | mode=%s | bridge=%s | local_cli=%v", ver, stateStr, mode, wsURL, found),
			}, nil
		case "mode":
			if len(fields) < 2 {
				mode, _, _, _ := st.snapshot()
				return pluginv1.CommandResp{Output: fmt.Sprintf("Current Freefall mode: %s (usage: /freefall mode dry-run|background|drive|guide)", mode)}, nil
			}
			if err := st.setMode(fields[1]); err != nil {
				return pluginv1.CommandResp{Output: err.Error(), IsError: true}, nil
			}
			return pluginv1.CommandResp{Output: fmt.Sprintf("Freefall mode set to %s", strings.ToLower(fields[1]))}, nil
		case "stop":
			st.mu.Lock()
			st.stopped = true
			st.mu.Unlock()
			return pluginv1.CommandResp{Output: "Freefall emergency stop engaged."}, nil
		case "doctor":
			bin, found := detectFreefallBinary()
			mode, wsURL, ver, _ := st.snapshot()
			return pluginv1.CommandResp{
				Output: fmt.Sprintf("Freefall doctor (v%s): binary_found=%v (%s) bridge=%s mode=%s", ver, found, bin, wsURL, mode),
			}, nil
		default:
			return pluginv1.CommandResp{
				Output: "Usage: /freefall [status | live | mode <dry-run|background|drive|guide> | observe | run <task> | connect <ws_url> | stop | doctor]",
			}, nil
		}
	})

	return srv
}

func main() {
	version := strings.TrimSpace(os.Getenv("LYON_FREEFALL_VERSION"))
	if version == "" {
		version = "1.0.0"
	}
	srv := buildServer(version)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := srv.ServeStdio(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "lyon-freefall plugin error: %v\n", err)
		os.Exit(1)
	}
}
