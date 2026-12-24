package pluginv1

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// IPCProtocolVersion identifies the NDJSON JSON-RPC 2.0 wire contract between the
// TypeScript Cordis GoPluginLoader and out-of-process Go plugin binaries.
const IPCProtocolVersion = "lyon-go-plugin/v1"

// IPC error codes returned over JSON-RPC.
const (
	ErrCodeParse         = -32700
	ErrCodeInvalidReq    = -32600
	ErrCodeMethodUnknown = -32601
	ErrCodeInvalidParams = -32602
	ErrCodeInternal      = -32603
	ErrCodeDraining      = -32001
	ErrCodeToolNotFound  = -32002
	ErrCodeCmdNotFound   = -32003
)

// RPCRequest is a single newline-delimited JSON-RPC 2.0 request frame.
type RPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// RPCError is a JSON-RPC 2.0 error payload.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// RPCResponse is a single newline-delimited JSON-RPC 2.0 response frame.
type RPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// HandshakeResult is returned by `plugin.handshake` so Cordis can validate manifest
// capabilities, dependencies, model tools, and CLI slash command specs.
type HandshakeResult struct {
	ProtocolVersion string           `json:"protocol_version"`
	Manifest        PluginManifest   `json:"manifest"`
	Tools           []ToolContract   `json:"tools"`
	CLICommands     []CLICommandSpec `json:"cli_commands,omitempty"`
	PID             int              `json:"pid"`
	Ready           bool             `json:"ready"`
}

// HealthResult is returned by `plugin.health`.
type HealthResult struct {
	Status   string `json:"status"` // HEALTHY | DRAINING
	InFlight int64  `json:"in_flight"`
}

// DrainParams configures how long `plugin.drain` waits for in-flight invocations.
type DrainParams struct {
	TimeoutMS int `json:"timeout_ms,omitempty"`
}

// DrainResult reports drain completion status.
type DrainResult struct {
	Drained   bool  `json:"drained"`
	Remaining int64 `json:"remaining"`
}

// CommandReq invokes a plugin-registered `/` command on the Brain side.
type CommandReq struct {
	Command     string `json:"command"`
	Args        string `json:"args,omitempty"`
	UserID      string `json:"user_id,omitempty"`
	SessionID   string `json:"session_id,omitempty"`
	ThreadID    string `json:"thread_id,omitempty"`
	WorkspaceID string `json:"workspace_id,omitempty"`
	TraceID     string `json:"trace_id,omitempty"`
}

// CommandResp is the result of a plugin-registered `/` command.
type CommandResp struct {
	Output  string          `json:"output"`
	Data    json.RawMessage `json:"data,omitempty"`
	IsError bool            `json:"is_error,omitempty"`
}

// CommandHandler handles a plugin-declared `/` slash command.
type CommandHandler func(ctx context.Context, req CommandReq) (CommandResp, error)

// InvocationMeta carries caller provenance from the TS Cordis host into Go tool handlers.
type InvocationMeta struct {
	UserID      string
	SessionID   string
	ThreadID    string
	TurnID      string
	StepID      string
	WorkspaceID string
	TraceID     string
}

type invocationMetaKey struct{}

// WithInvocationMeta attaches InvocationMeta to a context.
func WithInvocationMeta(ctx context.Context, meta InvocationMeta) context.Context {
	return context.WithValue(ctx, invocationMetaKey{}, meta)
}

// InvocationMetaFromContext extracts InvocationMeta if present.
func InvocationMetaFromContext(ctx context.Context) (InvocationMeta, bool) {
	v, ok := ctx.Value(invocationMetaKey{}).(InvocationMeta)
	return v, ok
}

type registeredTool struct {
	contract ToolContract
	handler  RawToolHandler
}

type registeredCommand struct {
	spec    CLICommandSpec
	handler CommandHandler
}

// Server hosts a single out-of-process Go plugin managed as a Cordis fiber by the
// TypeScript platform core. It supports concurrent tool invocations, graceful draining
// for zero-downtime hot upgrades, and clean shutdown with zero external dependencies.
type Server struct {
	manifest PluginManifest

	mu       sync.RWMutex
	tools    map[string]registeredTool
	toolOrd  []string
	commands map[string]registeredCommand
	cmdOrd   []string

	draining atomic.Bool
	inFlight atomic.Int64
	wg       sync.WaitGroup

	writeMu sync.Mutex
}

// NewServer creates a new out-of-process Go plugin server for the given manifest.
func NewServer(manifest PluginManifest) *Server {
	return &Server{
		manifest: manifest,
		tools:    make(map[string]registeredTool),
		commands: make(map[string]registeredCommand),
	}
}

// RegisterTool registers a typed or raw tool handler with its schema contract.
func (s *Server) RegisterTool(contract ToolContract, handler RawToolHandler) error {
	if contract.Name == "" {
		return errors.New("pluginv1: tool name is required")
	}
	if handler == nil {
		return fmt.Errorf("pluginv1: tool %q handler is nil", contract.Name)
	}
	if contract.ToolLoading == "" {
		contract.ToolLoading = "eager"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.tools[contract.Name]; !exists {
		s.toolOrd = append(s.toolOrd, contract.Name)
	}
	s.tools[contract.Name] = registeredTool{contract: contract, handler: handler}
	return nil
}

// RegisterCommand registers a human-facing `/` slash command handler.
func (s *Server) RegisterCommand(spec CLICommandSpec, handler CommandHandler) error {
	if spec.Name == "" {
		return errors.New("pluginv1: command name is required")
	}
	if handler == nil {
		return fmt.Errorf("pluginv1: command %q handler is nil", spec.Name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.commands[spec.Name]; !exists {
		s.cmdOrd = append(s.cmdOrd, spec.Name)
	}
	s.commands[spec.Name] = registeredCommand{spec: spec, handler: handler}
	return nil
}

// ServeStdio runs the NDJSON JSON-RPC loop over os.Stdin and os.Stdout.
func (s *Server) ServeStdio(ctx context.Context) error {
	return s.Serve(ctx, os.Stdin, os.Stdout)
}

// Serve runs the NDJSON JSON-RPC loop over an arbitrary reader/writer pair.
func (s *Server) Serve(ctx context.Context, r io.Reader, w io.Writer) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	scanner := bufio.NewScanner(r)
	// Support up to 8 MiB per JSON-RPC frame for rich tool payloads.
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)

	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var req RPCRequest
		if err := json.Unmarshal(line, &req); err != nil {
			_ = s.writeResp(w, RPCResponse{
				JSONRPC: "2.0",
				Error:   &RPCError{Code: ErrCodeParse, Message: err.Error()},
			})
			continue
		}

		switch req.Method {
		case "plugin.handshake":
			_ = s.writeResp(w, RPCResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result:  s.handshakeResult(),
			})
		case "plugin.health":
			status := "HEALTHY"
			if s.draining.Load() {
				status = "DRAINING"
			}
			_ = s.writeResp(w, RPCResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result:  HealthResult{Status: status, InFlight: s.inFlight.Load()},
			})
		case "plugin.drain":
			var p DrainParams
			_ = json.Unmarshal(req.Params, &p)
			res := s.drain(p.TimeoutMS)
			_ = s.writeResp(w, RPCResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result:  res,
			})
		case "plugin.shutdown":
			var p DrainParams
			_ = json.Unmarshal(req.Params, &p)
			res := s.drain(p.TimeoutMS)
			_ = s.writeResp(w, RPCResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result:  res,
			})
			cancel()
			return nil
		case "tool.invoke":
			s.dispatchAsync(runCtx, w, req, s.handleToolInvoke)
		case "command.invoke":
			s.dispatchAsync(runCtx, w, req, s.handleCommandInvoke)
		default:
			_ = s.writeResp(w, RPCResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &RPCError{Code: ErrCodeMethodUnknown, Message: "unknown method: " + req.Method},
			})
		}
	}

	s.wg.Wait()
	if err := scanner.Err(); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

func (s *Server) dispatchAsync(
	ctx context.Context,
	w io.Writer,
	req RPCRequest,
	fn func(context.Context, json.RawMessage) (any, *RPCError),
) {
	if s.draining.Load() {
		_ = s.writeResp(w, RPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &RPCError{Code: ErrCodeDraining, Message: "plugin is draining"},
		})
		return
	}
	s.inFlight.Add(1)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.inFlight.Add(-1)
		res, rpcErr := fn(ctx, req.Params)
		resp := RPCResponse{JSONRPC: "2.0", ID: req.ID}
		if rpcErr != nil {
			resp.Error = rpcErr
		} else {
			resp.Result = res
		}
		_ = s.writeResp(w, resp)
	}()
}

func (s *Server) handleToolInvoke(ctx context.Context, params json.RawMessage) (any, *RPCError) {
	var req InvokeReq
	if err := json.Unmarshal(params, &req); err != nil {
		return nil, &RPCError{Code: ErrCodeInvalidParams, Message: err.Error()}
	}
	s.mu.RLock()
	rt, ok := s.tools[req.ToolName]
	s.mu.RUnlock()
	if !ok {
		return nil, &RPCError{Code: ErrCodeToolNotFound, Message: "unknown tool: " + req.ToolName}
	}

	callCtx := WithInvocationMeta(ctx, InvocationMeta{
		UserID:      req.UserID,
		SessionID:   req.SessionID,
		ThreadID:    req.ThreadID,
		TurnID:      req.TurnID,
		StepID:      req.StepID,
		WorkspaceID: req.WorkspaceID,
		TraceID:     req.TraceID,
	})
	var cancel context.CancelFunc
	if rt.contract.TimeoutMS > 0 {
		callCtx, cancel = context.WithTimeout(callCtx, time.Duration(rt.contract.TimeoutMS)*time.Millisecond)
		defer cancel()
	}

	start := time.Now()
	raw, err := rt.handler(callCtx, req.Arguments)
	dur := time.Since(start).Milliseconds()
	if err != nil {
		return InvokeResp{
			PluginID:   s.manifest.ID,
			ToolName:   req.ToolName,
			Output:     err.Error(),
			IsError:    true,
			ErrorCode:  "TOOL_EXECUTION_ERROR",
			DurationMS: dur,
		}, nil
	}
	return InvokeResp{
		PluginID:   s.manifest.ID,
		ToolName:   req.ToolName,
		Output:     string(raw),
		Data:       raw,
		IsError:    false,
		DurationMS: dur,
	}, nil
}

func (s *Server) handleCommandInvoke(ctx context.Context, params json.RawMessage) (any, *RPCError) {
	var req CommandReq
	if err := json.Unmarshal(params, &req); err != nil {
		return nil, &RPCError{Code: ErrCodeInvalidParams, Message: err.Error()}
	}
	s.mu.RLock()
	rc, ok := s.commands[req.Command]
	if !ok {
		for _, cand := range s.commands {
			for _, alias := range cand.spec.Aliases {
				if alias == req.Command {
					rc = cand
					ok = true
					break
				}
			}
			if ok {
				break
			}
		}
	}
	s.mu.RUnlock()
	if !ok {
		return nil, &RPCError{Code: ErrCodeCmdNotFound, Message: "unknown command: " + req.Command}
	}
	resp, err := rc.handler(ctx, req)
	if err != nil {
		return CommandResp{Output: err.Error(), IsError: true}, nil
	}
	return resp, nil
}

func (s *Server) handshakeResult() HandshakeResult {
	s.mu.RLock()
	defer s.mu.RUnlock()
	tools := make([]ToolContract, 0, len(s.toolOrd))
	for _, name := range s.toolOrd {
		tools = append(tools, s.tools[name].contract)
	}
	cmds := make([]CLICommandSpec, 0, len(s.cmdOrd))
	for _, name := range s.cmdOrd {
		cmds = append(cmds, s.commands[name].spec)
	}
	if len(cmds) == 0 && len(s.manifest.CLICommands) > 0 {
		cmds = append(cmds, s.manifest.CLICommands...)
	}
	return HandshakeResult{
		ProtocolVersion: IPCProtocolVersion,
		Manifest:        s.manifest,
		Tools:           tools,
		CLICommands:     cmds,
		PID:             os.Getpid(),
		Ready:           true,
	}
}

func (s *Server) drain(timeoutMS int) DrainResult {
	s.draining.Store(true)
	if timeoutMS <= 0 {
		timeoutMS = 5000
	}
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return DrainResult{Drained: true, Remaining: 0}
	case <-time.After(time.Duration(timeoutMS) * time.Millisecond):
		return DrainResult{Drained: false, Remaining: s.inFlight.Load()}
	}
}

func (s *Server) writeResp(w io.Writer, resp RPCResponse) error {
	raw, err := json.Marshal(resp)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err = w.Write(raw)
	return err
}
