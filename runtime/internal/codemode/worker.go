package codemode

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/dop251/goja"
)

type parkedAbort struct {
	callSeq int
}

type ioAbort struct {
	err error
}

// RunWorker executes the deterministic codemode JS sandbox over stdin/stdout NDJSON.
// Typically invoked by `lyon-core --role=codemode-worker` inside an isolated subprocess.
func RunWorker(ctx context.Context, stdin io.Reader, stdout io.Writer) error {
	r := bufio.NewReaderSize(stdin, 64*1024)
	w := bufio.NewWriterSize(stdout, 64*1024)

	line, err := readNDJSONLine(r, maxFrameBytes)
	if err != nil {
		_ = writeNDJSON(w, errorFrame{
			Type:    frameTypeError,
			Code:    "PROTOCOL_ERROR",
			Message: fmt.Sprintf("failed reading run frame: %v", err),
		})
		return err
	}

	var req runFrame
	if err := json.Unmarshal(line, &req); err != nil || req.Type != frameTypeRun {
		msg := "invalid run frame"
		if err != nil {
			msg = fmt.Sprintf("invalid run frame: %v", err)
		}
		_ = writeNDJSON(w, errorFrame{
			Type:    frameTypeError,
			Code:    "PROTOCOL_ERROR",
			Message: msg,
		})
		return errors.New(msg)
	}

	vm := goja.New()
	if err := hardenSandbox(vm); err != nil {
		_ = writeNDJSON(w, errorFrame{
			Type:    frameTypeError,
			Code:    "SANDBOX_INIT_ERROR",
			Message: err.Error(),
		})
		return err
	}

	// Cancel JS execution if ctx is canceled.
	doneCh := make(chan struct{})
	defer close(doneCh)
	go func() {
		select {
		case <-ctx.Done():
			vm.Interrupt(ctx.Err())
		case <-doneCh:
		}
	}()

	var (
		callSeq   int
		parked    bool
		parkedSeq int
		ioErr     error
	)

	toolsObj := vm.NewObject()
	err = toolsObj.Set("call", func(call goja.FunctionCall) goja.Value {
		if len(call.Arguments) < 1 || goja.IsUndefined(call.Argument(0)) || goja.IsNull(call.Argument(0)) {
			panic(vm.NewTypeError("tools.call requires a tool name string as first argument"))
		}
		toolName := call.Argument(0).String()
		if toolName == "" {
			panic(vm.NewTypeError("tools.call tool name must be non-empty"))
		}

		argsRaw := json.RawMessage("{}")
		if len(call.Arguments) >= 2 && !goja.IsUndefined(call.Argument(1)) && !goja.IsNull(call.Argument(1)) {
			exported := call.Argument(1).Export()
			b, mErr := json.Marshal(exported)
			if mErr != nil {
				panic(vm.NewTypeError("tools.call failed to marshal args: %v", mErr))
			}
			argsRaw = b
		}

		callSeq++
		seq := callSeq

		if wErr := writeNDJSON(w, toolCallFrame{
			Type:     frameTypeToolCall,
			CallSeq:  seq,
			ToolName: toolName,
			Args:     argsRaw,
		}); wErr != nil {
			ioErr = wErr
			vm.Interrupt(ioAbort{err: wErr})
			return goja.Undefined()
		}

		replyLine, rErr := readNDJSONLine(r, maxFrameBytes)
		if rErr != nil {
			ioErr = rErr
			vm.Interrupt(ioAbort{err: rErr})
			return goja.Undefined()
		}

		var res toolResultFrame
		if uErr := json.Unmarshal(replyLine, &res); uErr != nil || res.Type != frameTypeToolResult || res.CallSeq != seq {
			pErr := fmt.Errorf("invalid tool_result for call_seq=%d", seq)
			if uErr != nil {
				pErr = fmt.Errorf("invalid tool_result for call_seq=%d: %w", seq, uErr)
			}
			ioErr = pErr
			vm.Interrupt(ioAbort{err: pErr})
			return goja.Undefined()
		}

		if res.Parked {
			parked = true
			parkedSeq = seq
			vm.Interrupt(parkedAbort{callSeq: seq})
			return goja.Undefined()
		}

		if !res.OK {
			errMsg := res.Error
			if errMsg == "" {
				errMsg = "tool call failed"
			}
			panic(vm.NewGoError(errors.New(errMsg)))
		}

		trimmed := bytes.TrimSpace(res.Data)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			return goja.Null()
		}
		var decoded any
		if dErr := json.Unmarshal(trimmed, &decoded); dErr != nil {
			panic(vm.NewGoError(fmt.Errorf("failed to decode tool result JSON: %w", dErr)))
		}
		return vm.ToValue(decoded)
	})
	if err != nil {
		return err
	}

	if err := vm.Set("tools", toolsObj); err != nil {
		return err
	}

	wrapped := "(function() {\n" + req.Script + "\n})()"
	val, runErr := vm.RunString(wrapped)

	if parked {
		_ = writeNDJSON(w, parkedFrame{
			Type:    frameTypeParked,
			CallSeq: parkedSeq,
		})
		return nil
	}
	if ioErr != nil {
		return ioErr
	}

	if runErr != nil {
		var intr *goja.InterruptedError
		if errors.As(runErr, &intr) {
			if pa, ok := intr.Value().(parkedAbort); ok {
				_ = writeNDJSON(w, parkedFrame{
					Type:    frameTypeParked,
					CallSeq: pa.callSeq,
				})
				return nil
			}
			if ia, ok := intr.Value().(ioAbort); ok {
				return ia.err
			}
		}
		_ = writeNDJSON(w, errorFrame{
			Type:    frameTypeError,
			Code:    "JS_EXCEPTION",
			Message: runErr.Error(),
		})
		return nil
	}

	resultRaw := json.RawMessage("null")
	if val != nil && !goja.IsUndefined(val) && !goja.IsNull(val) {
		b, mErr := json.Marshal(val.Export())
		if mErr != nil {
			_ = writeNDJSON(w, errorFrame{
				Type:    frameTypeError,
				Code:    "JS_EXCEPTION",
				Message: fmt.Sprintf("failed to serialize script return value: %v", mErr),
			})
			return nil
		}
		resultRaw = b
	}

	return writeNDJSON(w, doneFrame{
		Type:   frameTypeDone,
		Result: resultRaw,
	})
}

func hardenSandbox(vm *goja.Runtime) error {
	global := vm.GlobalObject()
	stripGlobals := []string{
		"Date",
		"setTimeout",
		"setInterval",
		"clearTimeout",
		"clearInterval",
		"setImmediate",
		"fetch",
		"require",
		"XMLHttpRequest",
		"WebSocket",
		"process",
	}
	for _, name := range stripGlobals {
		_ = global.Delete(name)
	}

	mathVal := global.Get("Math")
	if mathVal != nil && !goja.IsUndefined(mathVal) && !goja.IsNull(mathVal) {
		mathObj := mathVal.ToObject(vm)
		if err := mathObj.Delete("random"); err != nil {
			// Fallback: override with deterministic error-throwing stub if non-configurable.
			if setErr := mathObj.Set("random", func(goja.FunctionCall) goja.Value {
				panic(vm.NewTypeError("Math.random is disabled in deterministic codemode"))
			}); setErr != nil {
				return fmt.Errorf("disable Math.random: %w", setErr)
			}
		}
	}
	return nil
}
