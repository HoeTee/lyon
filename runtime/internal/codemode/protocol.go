package codemode

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
)

const (
	frameTypeRun        = "run"
	frameTypeToolCall   = "tool_call"
	frameTypeToolResult = "tool_result"
	frameTypeDone       = "done"
	frameTypeError      = "error"
	frameTypeParked     = "parked"

	maxFrameBytes = 8 * 1024 * 1024 // 8 MiB generous NDJSON line cap
)

type runFrame struct {
	Type         string `json:"type"`
	ParentStepID string `json:"parent_step_id"`
	Script       string `json:"script"`
}

type toolCallFrame struct {
	Type     string          `json:"type"`
	CallSeq  int             `json:"call_seq"`
	ToolName string          `json:"tool_name"`
	Args     json.RawMessage `json:"args"`
}

type toolResultFrame struct {
	Type    string          `json:"type"`
	CallSeq int             `json:"call_seq"`
	OK      bool            `json:"ok"`
	Data    json.RawMessage `json:"data,omitempty"`
	Error   string          `json:"error,omitempty"`
	Parked  bool            `json:"parked,omitempty"`
}

type doneFrame struct {
	Type   string          `json:"type"`
	Result json.RawMessage `json:"result"`
}

type errorFrame struct {
	Type    string `json:"type"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

type parkedFrame struct {
	Type    string `json:"type"`
	CallSeq int    `json:"call_seq"`
}

// workerMsg is the union envelope emitted by codemode-worker over stdout.
type workerMsg struct {
	Type     string          `json:"type"`
	CallSeq  int             `json:"call_seq,omitempty"`
	ToolName string          `json:"tool_name,omitempty"`
	Args     json.RawMessage `json:"args,omitempty"`
	Result   json.RawMessage `json:"result,omitempty"`
	Code     string          `json:"code,omitempty"`
	Message  string          `json:"message,omitempty"`
}

// ChildStepID computes the deterministic SHA-256 hex step ID for a codemode child tool call.
func ChildStepID(parentStepID string, callSeq int) string {
	sum := sha256.Sum256([]byte(parentStepID + ":" + strconv.Itoa(callSeq)))
	return hex.EncodeToString(sum[:])
}

// CanonicalArgsDigest computes a deterministic SHA-256 hex digest of canonicalized JSON args.
func CanonicalArgsDigest(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		sum := sha256.Sum256([]byte("{}"))
		return hex.EncodeToString(sum[:])
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		sum := sha256.Sum256(trimmed)
		return hex.EncodeToString(sum[:])
	}
	canon, err := json.Marshal(v)
	if err != nil {
		sum := sha256.Sum256(trimmed)
		return hex.EncodeToString(sum[:])
	}
	sum := sha256.Sum256(canon)
	return hex.EncodeToString(sum[:])
}

func writeNDJSON(w *bufio.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if _, err := w.Write(b); err != nil {
		return err
	}
	if err := w.WriteByte('\n'); err != nil {
		return err
	}
	return w.Flush()
}

func readNDJSONLine(r *bufio.Reader, limit int) ([]byte, error) {
	if limit <= 0 {
		limit = maxFrameBytes
	}
	var buf []byte
	for {
		frag, isPrefix, err := r.ReadLine()
		if len(frag) > 0 {
			if len(buf)+len(frag) > limit {
				return nil, fmt.Errorf("ndjson frame exceeds %d bytes", limit)
			}
			buf = append(buf, frag...)
		}
		if err != nil {
			if errors.Is(err, io.EOF) && len(buf) > 0 {
				return buf, nil
			}
			return nil, err
		}
		if !isPrefix {
			return buf, nil
		}
	}
}
