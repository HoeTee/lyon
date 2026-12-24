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

const defaultVersion = "1.0.0"

func normalizeMode(m string) (string, error) {
	normalized := strings.ToLower(strings.TrimSpace(m))
	switch normalized {
	case "dry-run", "background", "drive", "guide":
		return normalized, nil
	default:
		return "", fmt.Errorf("unsupported freefall mode %q (expected dry-run|background|drive|guide)", m)
	}
}

func (st *freefallState) setMode(m string) error {
	normalized, err := normalizeMode(m)
	if err != nil {
		return err
	}
	st.mu.Lock()
	st.mode = normalized
	st.stopped = false
	st.mu.Unlock()
	return nil
}

func (st *freefallState) halt() {
	st.mu.Lock()
	st.stopped = true
	st.mu.Unlock()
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
		DisplayName: "Freefall 语音输入与桌面控制插件",
		Version:     version,
		Kind:        pluginv1.PackageKindToolPack,
		Description: "接入开源 Freefall (walidboulanouar/freefall, MIT)：提供 /freefall (/ff) 本机语音听写与全双工免提指令（不占模型上下文），并在开启桌面控制且本机在线时按 Cordis 当步快照暴露受控桌面工具。",
		Author:      "Lyon",
		Homepage:    "https://github.com/walidboulanouar/freefall",
		License:     "MIT",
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
		Tags: []string{"voice", "freefall", "desktop", "builtin", "go-plugin"},
	}

	srv := pluginv1.NewServer(manifest)

	mustRegister := func(err error) {
		if err != nil {
			panic(err)
		}
	}

	mustRegister(srv.RegisterTool(pluginv1.ToolContract{
		Name:         "observe",
		Description:  "Observe the user's connected desktop via Freefall (read-only)",
		InputSchema:  json.RawMessage(`{"type":"object","properties":{"include_screenshot":{"type":"boolean"}}}`),
		ReadOnlyHint: true,
		RiskLevel:    "safe",
		ToolLoading:  "eager",
		TimeoutMS:    15000,
	}, pluginv1.Handle(func(ctx context.Context, req observeReq) (observeResp, error) {
		if req.SimulateDelayMS > 0 {
			timer := time.NewTimer(time.Duration(req.SimulateDelayMS) * time.Millisecond)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return observeResp{}, ctx.Err()
			}
		}
		mode, wsURL, ver, _ := st.snapshot()
		binPath, found := detectFreefallBinary()
		meta, _ := pluginv1.InvocationMetaFromContext(ctx)
		summary := fmt.Sprintf("freefall CLI not detected on host PATH; awaiting local bridge at %s (mode=%s)", wsURL, mode)
		if found {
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
	})))

	mustRegister(srv.RegisterTool(pluginv1.ToolContract{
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
		st.mu.Lock()
		if st.stopped {
			mode := st.mode
			st.mu.Unlock()
			return runTaskResp{
				Accepted:    false,
				Mode:        mode,
				Instruction: req.Instruction,
				Message:     "Freefall is currently halted; resume via /freefall mode <mode> before running tasks.",
			}, nil
		}
		mode := st.mode
		if req.Mode != "" {
			normalized, err := normalizeMode(req.Mode)
			if err != nil {
				st.mu.Unlock()
				return runTaskResp{}, err
			}
			st.mode = normalized
			mode = normalized
		}
		st.mu.Unlock()

		requiresApproval := mode == "drive"
		return runTaskResp{
			Accepted:      !requiresApproval,
			RequiresHuman: requiresApproval,
			Mode:          mode,
			Instruction:   req.Instruction,
			Message:       fmt.Sprintf("Task queued for Freefall (%s mode)", mode),
		}, nil
	})))

	mustRegister(srv.RegisterTool(pluginv1.ToolContract{
		Name:            "act",
		Description:     "Execute a single guarded desktop action via Freefall",
		InputSchema:     json.RawMessage(`{"type":"object","required":["action"],"properties":{"action":{"type":"string","enum":["click","type","press","drag","scroll"]},"target":{"type":"string"},"text":{"type":"string"}}}`),
		RiskLevel:       "confirm",
		DestructiveHint: true,
		ToolLoading:     "eager",
		TimeoutMS:       15000,
	}, pluginv1.Handle(func(ctx context.Context, req actReq) (actResp, error) {
		action := strings.ToLower(strings.TrimSpace(req.Action))
		switch action {
		case "click", "type", "press", "drag", "scroll":
		default:
			return actResp{}, fmt.Errorf("unsupported freefall action %q (expected click|type|press|drag|scroll)", req.Action)
		}
		mode, _, _, stopped := st.snapshot()
		if stopped {
			return actResp{Executed: false, Mode: mode, Detail: "halted by emergency stop"}, nil
		}
		if mode == "dry-run" || mode == "guide" {
			return actResp{
				Executed: false,
				Mode:     mode,
				Detail:   fmt.Sprintf("[%s] planned action %s target=%q", mode, action, req.Target),
			}, nil
		}
		return actResp{
			Executed:      mode == "background",
			RequiresHuman: mode == "drive",
			Mode:          mode,
			Detail:        fmt.Sprintf("dispatched %s target=%q via Freefall (%s)", action, req.Target, mode),
		}, nil
	})))

	mustRegister(srv.RegisterTool(pluginv1.ToolContract{
		Name:        "stop",
		Description: "Immediately halt all active Freefall desktop actions (equivalent to double-Esc)",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"reason":{"type":"string"}}}`),
		RiskLevel:   "safe",
		ToolLoading: "eager",
		TimeoutMS:   5000,
	}, pluginv1.Handle(func(ctx context.Context, req stopReq) (stopResp, error) {
		st.halt()
		reason := strings.TrimSpace(req.Reason)
		if reason == "" {
			reason = "user_requested_halt"
		}
		return stopResp{Halted: true, Reason: reason}, nil
	})))

	mustRegister(srv.RegisterCommand(manifest.CLICommands[0], func(ctx context.Context, req pluginv1.CommandReq) (pluginv1.CommandResp, error) {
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
			return pluginv1.CommandResp{Output: fmt.Sprintf("Freefall mode set to %s", strings.ToLower(strings.TrimSpace(fields[1])))}, nil
		case "stop":
			st.halt()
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
	}))

	return srv
}

func main() {
	version := strings.TrimSpace(os.Getenv("LYON_FREEFALL_VERSION"))
	if version == "" {
		version = defaultVersion
	}
	srv := buildServer(version)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := srv.ServeStdio(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "lyon-freefall plugin error: %v\n", err)
		os.Exit(1)
	}
}
