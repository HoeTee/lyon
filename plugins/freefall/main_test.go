package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/king-ly01/lyon-sdk/pluginv1"
)

type rpcHarness struct {
	t       *testing.T
	inW     *io.PipeWriter
	scanner *bufio.Scanner
	done    chan error
	writeMu sync.Mutex
	nextID  int
}

func newRPCHarness(t *testing.T, version string) *rpcHarness {
	t.Helper()
	srv := buildServer(version)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()

	done := make(chan error, 1)
	go func() {
		done <- srv.Serve(context.Background(), inR, outW)
		_ = outW.Close()
	}()

	sc := bufio.NewScanner(outR)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)

	h := &rpcHarness{
		t:       t,
		inW:     inW,
		scanner: sc,
		done:    done,
	}
	t.Cleanup(func() {
		_ = inW.Close()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Serve returned unexpected error: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Errorf("Serve did not exit within timeout")
		}
	})
	return h
}

func (h *rpcHarness) sendRaw(id int, method string, params any) {
	h.t.Helper()
	var rawParams json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			h.t.Fatalf("marshal params for %s: %v", method, err)
		}
		rawParams = b
	}
	req := pluginv1.RPCRequest{
		JSONRPC: "2.0",
		ID:      json.RawMessage(strconv.Itoa(id)),
		Method:  method,
		Params:  rawParams,
	}
	line, err := json.Marshal(req)
	if err != nil {
		h.t.Fatalf("marshal rpc request: %v", err)
	}
	line = append(line, '\n')
	h.writeMu.Lock()
	_, err = h.inW.Write(line)
	h.writeMu.Unlock()
	if err != nil {
		h.t.Fatalf("write rpc request %s: %v", method, err)
	}
}

func (h *rpcHarness) recv() pluginv1.RPCResponse {
	h.t.Helper()
	if !h.scanner.Scan() {
		h.t.Fatalf("unexpected EOF reading rpc response (err=%v)", h.scanner.Err())
	}
	var resp pluginv1.RPCResponse
	if err := json.Unmarshal(h.scanner.Bytes(), &resp); err != nil {
		h.t.Fatalf("unmarshal rpc response: %v", err)
	}
	return resp
}

func (h *rpcHarness) call(method string, params any) pluginv1.RPCResponse {
	h.t.Helper()
	h.nextID++
	h.sendRaw(h.nextID, method, params)
	return h.recv()
}

func decodeResult[T any](t *testing.T, resp pluginv1.RPCResponse) T {
	t.Helper()
	if resp.Error != nil {
		t.Fatalf("unexpected RPC error: %+v", resp.Error)
	}
	raw, err := json.Marshal(resp.Result)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal result into %T: %v (raw=%s)", out, err, string(raw))
	}
	return out
}

func invokeTool[T any](t *testing.T, h *rpcHarness, req pluginv1.InvokeReq) (pluginv1.InvokeResp, T) {
	t.Helper()
	rpcResp := h.call("tool.invoke", req)
	invResp := decodeResult[pluginv1.InvokeResp](t, rpcResp)
	var data T
	if !invResp.IsError && len(invResp.Data) > 0 {
		if err := json.Unmarshal(invResp.Data, &data); err != nil {
			t.Fatalf("unmarshal tool %s data: %v (raw=%s)", req.ToolName, err, string(invResp.Data))
		}
	}
	return invResp, data
}

func invokeCommand(t *testing.T, h *rpcHarness, command, args string) pluginv1.CommandResp {
	t.Helper()
	rpcResp := h.call("command.invoke", pluginv1.CommandReq{
		Command: command,
		Args:    args,
		UserID:  "usr_cmd",
	})
	return decodeResult[pluginv1.CommandResp](t, rpcResp)
}

// parsePluginYAML parses the stdlib-compatible subset of YAML used in plugin.yaml
// so manifest parity tests enforce zero external dependencies.
func parsePluginYAML(t *testing.T, path string) pluginv1.PluginManifest {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}

	unquote := func(s string) string {
		s = strings.TrimSpace(s)
		if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
			if u, err := strconv.Unquote(s); err == nil {
				return u
			}
		}
		if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
			return s[1 : len(s)-1]
		}
		return s
	}

	parseInlineList := func(s string) []string {
		s = strings.TrimSpace(s)
		s = strings.TrimPrefix(s, "[")
		s = strings.TrimSuffix(s, "]")
		if strings.TrimSpace(s) == "" {
			return nil
		}
		parts := strings.Split(s, ",")
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			out = append(out, unquote(p))
		}
		return out
	}

	var m pluginv1.PluginManifest
	var section string
	var curCmd *pluginv1.CLICommandSpec

	flushCmd := func() {
		if curCmd != nil {
			m.CLICommands = append(m.CLICommands, *curCmd)
			curCmd = nil
		}
	}

	for _, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		if indent == 0 {
			flushCmd()
			section = ""
			k, v, ok := strings.Cut(trimmed, ":")
			if !ok {
				t.Fatalf("invalid yaml line %q", line)
			}
			k = strings.TrimSpace(k)
			v = strings.TrimSpace(v)
			switch k {
			case "id":
				m.ID = unquote(v)
			case "name":
				m.Name = unquote(v)
			case "display_name":
				m.DisplayName = unquote(v)
			case "version":
				m.Version = unquote(v)
			case "kind":
				m.Kind = unquote(v)
			case "description":
				m.Description = unquote(v)
			case "author":
				m.Author = unquote(v)
			case "homepage":
				m.Homepage = unquote(v)
			case "license":
				m.License = unquote(v)
			case "placement":
				m.Placement = unquote(v)
			case "tags":
				m.Tags = parseInlineList(v)
			case "provides", "requires", "cli_commands":
				section = k
			default:
				t.Fatalf("unexpected top-level key %q in plugin.yaml", k)
			}
			continue
		}

		switch section {
		case "provides":
			if strings.HasPrefix(trimmed, "- ") {
				m.Provides = append(m.Provides, unquote(strings.TrimPrefix(trimmed, "- ")))
			}
		case "requires":
			if strings.HasPrefix(trimmed, "- ") {
				m.Requires = append(m.Requires, unquote(strings.TrimPrefix(trimmed, "- ")))
			}
		case "cli_commands":
			if strings.HasPrefix(trimmed, "- ") {
				flushCmd()
				curCmd = &pluginv1.CLICommandSpec{}
				trimmed = strings.TrimSpace(strings.TrimPrefix(trimmed, "- "))
			}
			if curCmd == nil {
				t.Fatalf("cli_commands entry missing leading '-' at %q", line)
			}
			k, v, ok := strings.Cut(trimmed, ":")
			if !ok {
				t.Fatalf("invalid cli_commands line %q", line)
			}
			switch strings.TrimSpace(k) {
			case "name":
				curCmd.Name = unquote(v)
			case "aliases":
				curCmd.Aliases = parseInlineList(v)
			case "description":
				curCmd.Description = unquote(v)
			case "route":
				curCmd.Route = unquote(v)
			case "args_mode":
				curCmd.ArgsMode = unquote(v)
			default:
				t.Fatalf("unexpected cli_commands field %q", k)
			}
		}
	}
	flushCmd()
	return m
}

func TestHandshakeAndManifestParity(t *testing.T) {
	h := newRPCHarness(t, defaultVersion)

	resp := h.call("plugin.handshake", nil)
	hs := decodeResult[pluginv1.HandshakeResult](t, resp)

	if hs.ProtocolVersion != pluginv1.IPCProtocolVersion {
		t.Fatalf("protocol_version = %q, want %q", hs.ProtocolVersion, pluginv1.IPCProtocolVersion)
	}
	if !hs.Ready || hs.PID <= 0 {
		t.Fatalf("expected ready=true and pid>0, got ready=%v pid=%d", hs.Ready, hs.PID)
	}

	// Verify provides, requires, placement, kind
	if !reflect.DeepEqual(hs.Manifest.Provides, []string{"lyon/freefall@v1"}) {
		t.Fatalf("provides = %v, want [lyon/freefall@v1]", hs.Manifest.Provides)
	}
	if !reflect.DeepEqual(hs.Manifest.Requires, []string{"lyon/core@v1"}) {
		t.Fatalf("requires = %v, want [lyon/core@v1]", hs.Manifest.Requires)
	}
	if hs.Manifest.Placement != "shared" {
		t.Fatalf("placement = %q, want shared", hs.Manifest.Placement)
	}

	// Verify 4 tools in deterministic order and schema validity
	wantTools := []string{"observe", "run_task", "act", "stop"}
	if len(hs.Tools) != len(wantTools) {
		t.Fatalf("tool count = %d, want %d (%v)", len(hs.Tools), len(wantTools), hs.Tools)
	}
	for i, want := range wantTools {
		got := hs.Tools[i]
		if got.Name != want {
			t.Fatalf("tool[%d].Name = %q, want %q", i, got.Name, want)
		}
		if !json.Valid(got.InputSchema) {
			t.Fatalf("tool %q has invalid InputSchema: %s", got.Name, string(got.InputSchema))
		}
		if got.ToolLoading != "eager" {
			t.Fatalf("tool %q ToolLoading = %q, want eager", got.Name, got.ToolLoading)
		}
	}
	if !hs.Tools[0].ReadOnlyHint || hs.Tools[0].RiskLevel != "safe" {
		t.Fatalf("observe tool contract mismatch: %+v", hs.Tools[0])
	}
	if hs.Tools[1].RiskLevel != "confirm" {
		t.Fatalf("run_task RiskLevel = %q, want confirm", hs.Tools[1].RiskLevel)
	}
	if !hs.Tools[2].DestructiveHint || hs.Tools[2].RiskLevel != "confirm" {
		t.Fatalf("act tool contract mismatch: %+v", hs.Tools[2])
	}
	if hs.Tools[3].RiskLevel != "safe" {
		t.Fatalf("stop RiskLevel = %q, want safe", hs.Tools[3].RiskLevel)
	}

	// Verify /freefall + /ff cli_commands
	if len(hs.CLICommands) != 1 {
		t.Fatalf("cli_commands count = %d, want 1", len(hs.CLICommands))
	}
	cmd := hs.CLICommands[0]
	if cmd.Name != "/freefall" || !reflect.DeepEqual(cmd.Aliases, []string{"/ff"}) {
		t.Fatalf("cli_command mismatch: %+v", cmd)
	}
	if cmd.Route != "LOCAL_BRIDGE" || cmd.ArgsMode != "optional" {
		t.Fatalf("cli_command routing mismatch: %+v", cmd)
	}

	// Enforce 100% parity between plugin.yaml and main.go manifest
	yamlManifest := parsePluginYAML(t, "plugin.yaml")
	if !reflect.DeepEqual(hs.Manifest, yamlManifest) {
		t.Fatalf("manifest mismatch between main.go and plugin.yaml:\nmain.go:     %+v\nplugin.yaml: %+v", hs.Manifest, yamlManifest)
	}
}

func TestObserveToolAndProvenance(t *testing.T) {
	t.Setenv("LYON_FREEFALL_WS_URL", "ws://127.0.0.1:9988")
	fakeBin := filepath.Join(t.TempDir(), "freefall")
	if err := os.WriteFile(fakeBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write fake binary: %v", err)
	}
	t.Setenv("LYON_FREEFALL_BIN", fakeBin)

	h := newRPCHarness(t, "1.2.3")
	invResp, obs := invokeTool[observeResp](t, h, pluginv1.InvokeReq{
		ToolName:    "observe",
		UserID:      "usr_provenance_42",
		SessionID:   "sess_1",
		ThreadID:    "thr_1",
		TraceID:     "trace_abc",
		Arguments:   json.RawMessage(`{"include_screenshot":true}`),
	})
	if invResp.IsError {
		t.Fatalf("observe returned error: %+v", invResp)
	}
	if invResp.PluginID != "lyon/freefall" || invResp.ToolName != "observe" {
		t.Fatalf("unexpected invoke metadata: %+v", invResp)
	}
	if obs.UserID != "usr_provenance_42" {
		t.Fatalf("observe UserID = %q, want usr_provenance_42", obs.UserID)
	}
	if obs.PluginVersion != "1.2.3" {
		t.Fatalf("observe PluginVersion = %q, want 1.2.3", obs.PluginVersion)
	}
	if obs.Mode != "background" {
		t.Fatalf("observe Mode = %q, want background", obs.Mode)
	}
	if obs.BridgeWSURL != "ws://127.0.0.1:9988" {
		t.Fatalf("observe BridgeWSURL = %q, want ws://127.0.0.1:9988", obs.BridgeWSURL)
	}
	if !obs.BinaryFound || !strings.Contains(obs.Summary, fakeBin) {
		t.Fatalf("expected binary detected at %s, got found=%v summary=%q", fakeBin, obs.BinaryFound, obs.Summary)
	}
}

func TestRunTaskGuardrails(t *testing.T) {
	h := newRPCHarness(t, defaultVersion)

	// 1. Blank instruction rejected
	invErr, _ := invokeTool[runTaskResp](t, h, pluginv1.InvokeReq{
		ToolName:  "run_task",
		Arguments: json.RawMessage(`{"instruction":"   "}`),
	})
	if !invErr.IsError || !strings.Contains(invErr.Output, "instruction is required") {
		t.Fatalf("expected instruction error, got %+v", invErr)
	}

	// 2. Normal execution in default background mode
	invResp, res := invokeTool[runTaskResp](t, h, pluginv1.InvokeReq{
		ToolName:  "run_task",
		UserID:    "usr_1",
		Arguments: json.RawMessage(`{"instruction":"open terminal"}`),
	})
	if invResp.IsError || !res.Accepted || res.RequiresHuman || res.Mode != "background" {
		t.Fatalf("normal run_task mismatch: inv=%+v res=%+v", invResp, res)
	}

	// 3. Drive mode requires human approval and is not auto-accepted
	invResp, res = invokeTool[runTaskResp](t, h, pluginv1.InvokeReq{
		ToolName:  "run_task",
		UserID:    "usr_1",
		Arguments: json.RawMessage(`{"instruction":"click submit","mode":"drive"}`),
	})
	if invResp.IsError || res.Accepted || !res.RequiresHuman || res.Mode != "drive" {
		t.Fatalf("drive run_task must require human approval: inv=%+v res=%+v", invResp, res)
	}

	// 4. Invalid mode returns error
	invErr, _ = invokeTool[runTaskResp](t, h, pluginv1.InvokeReq{
		ToolName:  "run_task",
		Arguments: json.RawMessage(`{"instruction":"x","mode":"turbo"}`),
	})
	if !invErr.IsError || !strings.Contains(invErr.Output, "unsupported freefall mode") {
		t.Fatalf("expected unsupported mode error, got %+v", invErr)
	}

	// 5. Emergency halt blocks run_task and cannot be bypassed by passing mode
	_, stopRes := invokeTool[stopResp](t, h, pluginv1.InvokeReq{
		ToolName:  "stop",
		Arguments: json.RawMessage(`{"reason":"double_esc"}`),
	})
	if !stopRes.Halted || stopRes.Reason != "double_esc" {
		t.Fatalf("stop mismatch: %+v", stopRes)
	}

	invResp, res = invokeTool[runTaskResp](t, h, pluginv1.InvokeReq{
		ToolName:  "run_task",
		Arguments: json.RawMessage(`{"instruction":"should fail","mode":"background"}`),
	})
	if invResp.IsError || res.Accepted || !strings.Contains(res.Message, "halted") {
		t.Fatalf("halted run_task should be rejected cleanly: inv=%+v res=%+v", invResp, res)
	}

	// Subsequent run_task must STILL be halted (previous call must not have cleared stopped)
	_, resAgain := invokeTool[runTaskResp](t, h, pluginv1.InvokeReq{
		ToolName:  "run_task",
		Arguments: json.RawMessage(`{"instruction":"still halted"}`),
	})
	if resAgain.Accepted || !strings.Contains(resAgain.Message, "halted") {
		t.Fatalf("halted state was unexpectedly cleared: %+v", resAgain)
	}

	// 6. Resuming via /freefall mode restores execution
	cmdResp := invokeCommand(t, h, "/freefall", "mode background")
	if cmdResp.IsError {
		t.Fatalf("resume mode failed: %+v", cmdResp)
	}
	_, resumed := invokeTool[runTaskResp](t, h, pluginv1.InvokeReq{
		ToolName:  "run_task",
		Arguments: json.RawMessage(`{"instruction":"resumed task"}`),
	})
	if !resumed.Accepted || resumed.RequiresHuman || resumed.Mode != "background" {
		t.Fatalf("expected resumed run_task to be accepted: %+v", resumed)
	}
}

func TestActToolModesAndHalt(t *testing.T) {
	h := newRPCHarness(t, defaultVersion)

	// Invalid action returns error
	invErr, _ := invokeTool[actResp](t, h, pluginv1.InvokeReq{
		ToolName:  "act",
		Arguments: json.RawMessage(`{"action":"teleport","target":"moon"}`),
	})
	if !invErr.IsError || !strings.Contains(invErr.Output, "unsupported freefall action") {
		t.Fatalf("expected invalid action error, got %+v", invErr)
	}

	cases := []struct {
		mode          string
		wantExecuted  bool
		wantHuman     bool
		detailSubstr  string
	}{
		{mode: "dry-run", wantExecuted: false, wantHuman: false, detailSubstr: "[dry-run] planned action click"},
		{mode: "guide", wantExecuted: false, wantHuman: false, detailSubstr: "[guide] planned action click"},
		{mode: "background", wantExecuted: true, wantHuman: false, detailSubstr: "dispatched click"},
		{mode: "drive", wantExecuted: false, wantHuman: true, detailSubstr: "dispatched click"},
	}

	for _, tc := range cases {
		t.Run(tc.mode, func(t *testing.T) {
			cmdResp := invokeCommand(t, h, "/ff", "mode "+tc.mode)
			if cmdResp.IsError {
				t.Fatalf("set mode %s failed: %+v", tc.mode, cmdResp)
			}
			invResp, act := invokeTool[actResp](t, h, pluginv1.InvokeReq{
				ToolName:  "act",
				Arguments: json.RawMessage(`{"action":"click","target":"OK"}`),
			})
			if invResp.IsError {
				t.Fatalf("act(%s) returned error: %+v", tc.mode, invResp)
			}
			if act.Executed != tc.wantExecuted || act.RequiresHuman != tc.wantHuman || act.Mode != tc.mode {
				t.Fatalf("act(%s) = %+v, want executed=%v requires_human=%v", tc.mode, act, tc.wantExecuted, tc.wantHuman)
			}
			if !strings.Contains(act.Detail, tc.detailSubstr) {
				t.Fatalf("act(%s) detail = %q, want substring %q", tc.mode, act.Detail, tc.detailSubstr)
			}
		})
	}

	// Emergency stop via stop tool with default reason
	_, stopRes := invokeTool[stopResp](t, h, pluginv1.InvokeReq{
		ToolName:  "stop",
		Arguments: json.RawMessage(`{}`),
	})
	if !stopRes.Halted || stopRes.Reason != "user_requested_halt" {
		t.Fatalf("default stop mismatch: %+v", stopRes)
	}

	invResp, haltedAct := invokeTool[actResp](t, h, pluginv1.InvokeReq{
		ToolName:  "act",
		Arguments: json.RawMessage(`{"action":"type","target":"input","text":"hi"}`),
	})
	if invResp.IsError || haltedAct.Executed || haltedAct.RequiresHuman || !strings.Contains(haltedAct.Detail, "halted") {
		t.Fatalf("halted act mismatch: inv=%+v act=%+v", invResp, haltedAct)
	}
}

func TestFreefallAndFFCommands(t *testing.T) {
	t.Setenv("LYON_FREEFALL_WS_URL", "ws://127.0.0.1:8765")
	h := newRPCHarness(t, defaultVersion)

	// status via /freefall and empty args via /ff
	for _, tc := range []struct {
		cmd  string
		args string
	}{
		{"/freefall", "status"},
		{"/ff", ""},
		{"/ff", "status"},
	} {
		resp := invokeCommand(t, h, tc.cmd, tc.args)
		if resp.IsError {
			t.Fatalf("%s %q error: %+v", tc.cmd, tc.args, resp)
		}
		if !strings.Contains(resp.Output, "v1.0.0") || !strings.Contains(resp.Output, "state=ready") || !strings.Contains(resp.Output, "mode=background") {
			t.Fatalf("%s %q unexpected output: %q", tc.cmd, tc.args, resp.Output)
		}
	}

	// mode query without arg
	resp := invokeCommand(t, h, "/freefall", "mode")
	if resp.IsError || !strings.Contains(resp.Output, "Current Freefall mode: background") {
		t.Fatalf("mode query unexpected: %+v", resp)
	}

	// mode valid via /ff and /freefall
	resp = invokeCommand(t, h, "/ff", "mode GUIDE")
	if resp.IsError || resp.Output != "Freefall mode set to guide" {
		t.Fatalf("mode guide unexpected: %+v", resp)
	}
	resp = invokeCommand(t, h, "/freefall", "mode dry-run")
	if resp.IsError || resp.Output != "Freefall mode set to dry-run" {
		t.Fatalf("mode dry-run unexpected: %+v", resp)
	}

	// mode invalid
	resp = invokeCommand(t, h, "/ff", "mode invalid-mode")
	if !resp.IsError || !strings.Contains(resp.Output, "unsupported freefall mode") {
		t.Fatalf("invalid mode should set IsError=true, got: %+v", resp)
	}

	// stop via /ff
	resp = invokeCommand(t, h, "/ff", "stop")
	if resp.IsError || !strings.Contains(resp.Output, "emergency stop") {
		t.Fatalf("stop command unexpected: %+v", resp)
	}
	statusAfterStop := invokeCommand(t, h, "/freefall", "status")
	if !strings.Contains(statusAfterStop.Output, "state=halted") {
		t.Fatalf("expected state=halted after /ff stop, got %q", statusAfterStop.Output)
	}

	// doctor via /freefall and /ff
	for _, cmd := range []string{"/freefall", "/ff"} {
		doc := invokeCommand(t, h, cmd, "doctor")
		if doc.IsError || !strings.Contains(doc.Output, "Freefall doctor (v1.0.0)") || !strings.Contains(doc.Output, "bridge=ws://127.0.0.1:8765") {
			t.Fatalf("%s doctor unexpected: %+v", cmd, doc)
		}
	}

	// unknown subcommand returns usage
	usage := invokeCommand(t, h, "/freefall", "help")
	if usage.IsError || !strings.Contains(usage.Output, "Usage: /freefall") {
		t.Fatalf("usage fallback unexpected: %+v", usage)
	}
}

func TestDrainInFlightObserveAndPostDrainRejection(t *testing.T) {
	h := newRPCHarness(t, defaultVersion)

	// Health before drain
	healthBefore := decodeResult[pluginv1.HealthResult](t, h.call("plugin.health", nil))
	if healthBefore.Status != "HEALTHY" || healthBefore.InFlight != 0 {
		t.Fatalf("unexpected initial health: %+v", healthBefore)
	}

	// Start in-flight observe with simulate_delay_ms
	h.sendRaw(10, "tool.invoke", pluginv1.InvokeReq{
		ToolName:  "observe",
		UserID:    "usr_inflight",
		Arguments: json.RawMessage(`{"simulate_delay_ms":100}`),
	})

	// Wait briefly so observe is guaranteed in-flight, then trigger plugin.drain
	time.Sleep(25 * time.Millisecond)
	h.sendRaw(11, "plugin.drain", pluginv1.DrainParams{TimeoutMS: 2000})

	// Collect both responses (id 10 = observe, id 11 = drain)
	got := make(map[string]pluginv1.RPCResponse, 2)
	for range 2 {
		r := h.recv()
		got[string(r.ID)] = r
	}

	obsInv := decodeResult[pluginv1.InvokeResp](t, got["10"])
	if obsInv.IsError {
		t.Fatalf("in-flight observe failed during drain: %+v", obsInv)
	}
	var obs observeResp
	if err := json.Unmarshal(obsInv.Data, &obs); err != nil {
		t.Fatalf("unmarshal in-flight observe data: %v", err)
	}
	if obs.UserID != "usr_inflight" {
		t.Fatalf("in-flight observe UserID = %q, want usr_inflight", obs.UserID)
	}

	drainRes := decodeResult[pluginv1.DrainResult](t, got["11"])
	if !drainRes.Drained || drainRes.Remaining != 0 {
		t.Fatalf("unexpected drain result: %+v", drainRes)
	}

	// Health reports DRAINING
	healthAfter := decodeResult[pluginv1.HealthResult](t, h.call("plugin.health", nil))
	if healthAfter.Status != "DRAINING" || healthAfter.InFlight != 0 {
		t.Fatalf("unexpected health after drain: %+v", healthAfter)
	}

	// Post-drain tool.invoke must be rejected with ErrCodeDraining
	postTool := h.call("tool.invoke", pluginv1.InvokeReq{
		ToolName:  "observe",
		UserID:    "usr_after",
		Arguments: json.RawMessage(`{}`),
	})
	if postTool.Error == nil || postTool.Error.Code != pluginv1.ErrCodeDraining {
		t.Fatalf("expected ErrCodeDraining (%d) for post-drain tool, got %+v", pluginv1.ErrCodeDraining, postTool)
	}

	// Post-drain command.invoke must also be rejected with ErrCodeDraining
	postCmd := h.call("command.invoke", pluginv1.CommandReq{
		Command: "/freefall",
		Args:    "status",
	})
	if postCmd.Error == nil || postCmd.Error.Code != pluginv1.ErrCodeDraining {
		t.Fatalf("expected ErrCodeDraining (%d) for post-drain command, got %+v", pluginv1.ErrCodeDraining, postCmd)
	}

	// Shutdown exits cleanly
	shutResp := h.call("plugin.shutdown", pluginv1.DrainParams{TimeoutMS: 1000})
	shutRes := decodeResult[pluginv1.DrainResult](t, shutResp)
	if !shutRes.Drained || shutRes.Remaining != 0 {
		t.Fatalf("unexpected shutdown result: %+v", shutRes)
	}
}

func TestConcurrentToolsAndCommandsRace(t *testing.T) {
	h := newRPCHarness(t, defaultVersion)

	const total = 24
	var wg sync.WaitGroup
	for i := 1; i <= total; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			switch id % 6 {
			case 0:
				h.sendRaw(id, "tool.invoke", pluginv1.InvokeReq{
					ToolName:  "observe",
					UserID:    "usr_race",
					Arguments: json.RawMessage(`{"simulate_delay_ms":5}`),
				})
			case 1:
				h.sendRaw(id, "tool.invoke", pluginv1.InvokeReq{
					ToolName:  "run_task",
					Arguments: json.RawMessage(`{"instruction":"check status"}`),
				})
			case 2:
				h.sendRaw(id, "tool.invoke", pluginv1.InvokeReq{
					ToolName:  "act",
					Arguments: json.RawMessage(`{"action":"click","target":"btn"}`),
				})
			case 3:
				h.sendRaw(id, "tool.invoke", pluginv1.InvokeReq{
					ToolName:  "stop",
					Arguments: json.RawMessage(`{"reason":"race_test"}`),
				})
			case 4:
				h.sendRaw(id, "command.invoke", pluginv1.CommandReq{
					Command: "/ff",
					Args:    "mode background",
				})
			case 5:
				h.sendRaw(id, "command.invoke", pluginv1.CommandReq{
					Command: "/freefall",
					Args:    "status",
				})
			}
		}(i)
	}

	received := 0
	for received < total {
		r := h.recv()
		if r.Error != nil {
			t.Fatalf("concurrent request %s returned RPC error: %+v", string(r.ID), r.Error)
		}
		received++
	}
	wg.Wait()
}
