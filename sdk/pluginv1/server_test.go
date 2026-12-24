package pluginv1

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"testing"
	"time"
)

func TestServerHandshakeInvokeDrainShutdown(t *testing.T) {
	srv := NewServer(PluginManifest{
		ID:        "lyon/test-echo",
		Name:      "test-echo",
		Version:   "1.0.0",
		Provides:  []string{"lyon/test-echo@v1"},
		Placement: "shared",
	})

	type echoReq struct {
		Text    string `json:"text"`
		DelayMS int    `json:"delay_ms,omitempty"`
	}
	type echoResp struct {
		Echo   string `json:"echo"`
		UserID string `json:"user_id"`
	}

	if err := srv.RegisterTool(ToolContract{
		Name:         "echo",
		Description:  "Echo input text",
		ReadOnlyHint: true,
	}, Handle(func(ctx context.Context, req echoReq) (echoResp, error) {
		if req.DelayMS > 0 {
			time.Sleep(time.Duration(req.DelayMS) * time.Millisecond)
		}
		meta, _ := InvocationMetaFromContext(ctx)
		return echoResp{Echo: req.Text, UserID: meta.UserID}, nil
	})); err != nil {
		t.Fatalf("RegisterTool: %v", err)
	}

	if err := srv.RegisterCommand(CLICommandSpec{
		Name:        "/echo",
		Aliases:     []string{"/ec"},
		Description: "Echo command",
		Route:       "BRAIN",
		ArgsMode:    "optional",
	}, func(ctx context.Context, req CommandReq) (CommandResp, error) {
		return CommandResp{Output: "cmd:" + req.Args}, nil
	}); err != nil {
		t.Fatalf("RegisterCommand: %v", err)
	}

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()

	done := make(chan error, 1)
	go func() {
		done <- srv.Serve(context.Background(), inR, outW)
		_ = outW.Close()
	}()

	scanner := bufio.NewScanner(outR)
	send := func(req RPCRequest) {
		req.JSONRPC = "2.0"
		raw, _ := json.Marshal(req)
		raw = append(raw, '\n')
		if _, err := inW.Write(raw); err != nil {
			t.Fatalf("write req: %v", err)
		}
	}
	recv := func() RPCResponse {
		if !scanner.Scan() {
			t.Fatalf("unexpected EOF waiting for response")
		}
		var resp RPCResponse
		if err := json.Unmarshal(scanner.Bytes(), &resp); err != nil {
			t.Fatalf("decode resp: %v", err)
		}
		return resp
	}

	// 1. Handshake
	send(RPCRequest{ID: json.RawMessage(`1`), Method: "plugin.handshake"})
	hsResp := recv()
	if hsResp.Error != nil {
		t.Fatalf("handshake error: %+v", hsResp.Error)
	}
	hsRaw, _ := json.Marshal(hsResp.Result)
	var hs HandshakeResult
	if err := json.Unmarshal(hsRaw, &hs); err != nil {
		t.Fatalf("unmarshal handshake: %v", err)
	}
	if hs.ProtocolVersion != IPCProtocolVersion || len(hs.Tools) != 1 || len(hs.CLICommands) != 1 {
		t.Fatalf("unexpected handshake: %+v", hs)
	}

	// 2. Concurrent in-flight tool call + drain guarantees in-flight finishes while new calls get ErrCodeDraining
	slowParams, _ := json.Marshal(InvokeReq{
		ToolName:  "echo",
		UserID:    "usr_1",
		Arguments: json.RawMessage(`{"text":"in-flight","delay_ms":80}`),
	})
	send(RPCRequest{ID: json.RawMessage(`2`), Method: "tool.invoke", Params: slowParams})

	// Test command alias before drain
	cmdParams, _ := json.Marshal(CommandReq{Command: "/ec", Args: "hello"})
	send(RPCRequest{ID: json.RawMessage(`3`), Method: "command.invoke", Params: cmdParams})

	// Give goroutines a moment to enter in-flight, then drain
	time.Sleep(20 * time.Millisecond)
	send(RPCRequest{ID: json.RawMessage(`4`), Method: "plugin.drain", Params: json.RawMessage(`{"timeout_ms":2000}`)})

	// Collect 3 responses (ids 2, 3, 4) in arrival order
	got := map[string]RPCResponse{}
	for range 3 {
		r := recv()
		got[string(r.ID)] = r
	}
	if got["2"].Error != nil {
		t.Fatalf("in-flight tool failed: %+v", got["2"].Error)
	}
	if got["3"].Error != nil {
		t.Fatalf("command alias failed: %+v", got["3"].Error)
	}
	if got["4"].Error != nil {
		t.Fatalf("drain failed: %+v", got["4"].Error)
	}

	// 3. New call after drain must be rejected with ErrCodeDraining
	send(RPCRequest{ID: json.RawMessage(`5`), Method: "tool.invoke", Params: slowParams})
	afterDrain := recv()
	if afterDrain.Error == nil || afterDrain.Error.Code != ErrCodeDraining {
		t.Fatalf("expected ErrCodeDraining, got %+v", afterDrain)
	}

	// 4. Shutdown exits cleanly
	send(RPCRequest{ID: json.RawMessage(`6`), Method: "plugin.shutdown"})
	_ = recv()
	_ = inW.Close()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Serve did not exit after shutdown")
	}
}
