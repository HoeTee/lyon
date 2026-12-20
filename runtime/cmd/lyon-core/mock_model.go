package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/king-ly01/lyon-core/internal/seams"
)

// builtInMockModel provides a zero-key deterministic ModelProvider for local development
// and automated radar-k3d acceptance testing when LLM_BASE_URL / LLM_API_KEY are unset.
// When a real LLM_BASE_URL + LLM_API_KEY are provided in values-k3d-local.yaml,
// Control Plane uses openai.NewAdapter instead.
type builtInMockModel struct {
	modelID string
}

func newBuiltInMockModel(modelID string) *builtInMockModel {
	if strings.TrimSpace(modelID) == "" {
		modelID = "lyon-mock-1"
	}
	return &builtInMockModel{modelID: modelID}
}

func (m *builtInMockModel) ListModels(_ context.Context, _ string) ([]seams.ModelInfo, error) {
	return []seams.ModelInfo{
		{ID: m.modelID, Provider: "lyon-mock", API: "chat"},
	}, nil
}

func (m *builtInMockModel) StreamChat(_ context.Context, req seams.ModelReq, onChunk func(seams.ModelChunk) error) (*seams.ModelResp, error) {
	// Find the last non-system message: if it's a tool result, summarize all trailing tool results and finish cleanly.
	lastNonSys := len(req.Messages) - 1
	for lastNonSys >= 0 && req.Messages[lastNonSys].Role == "system" {
		lastNonSys--
	}
	if lastNonSys >= 0 && req.Messages[lastNonSys].Role == "tool" {
		var parts []string
		for i := lastNonSys; i >= 0 && req.Messages[i].Role == "tool"; i-- {
			parts = append(parts, fmt.Sprintf("%s => %s", req.Messages[i].Name, req.Messages[i].Content))
		}
		reply := "Tool execution completed:\n" + strings.Join(parts, "\n")
		return m.emitText(reply, onChunk)
	}

	// Find latest user prompt and strip authoritative [From ...] provenance header line if present.
	lastUser := ""
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if req.Messages[i].Role == "user" {
			lastUser = strings.TrimSpace(req.Messages[i].Content)
			if strings.HasPrefix(lastUser, "[From ") {
				if idx := strings.IndexByte(lastUser, '\n'); idx >= 0 {
					lastUser = strings.TrimSpace(lastUser[idx+1:])
				}
			}
			if strings.HasPrefix(lastUser, "<runtime_context>") {
				if end := strings.Index(lastUser, "</runtime_context>"); end >= 0 {
					lastUser = strings.TrimSpace(lastUser[end+len("</runtime_context>"):])
				}
			}
			break
		}
	}

	if onChunk != nil {
		_ = onChunk(seams.ModelChunk{Kind: "thinking", Text: "Analyzing request in lyon-core runtime..."})
	}

	// Deterministic directive triggers for automated acceptance testing on radar-k3d:
	switch {
	case strings.HasPrefix(lastUser, "[EXEC] "):
		cmd := strings.TrimSpace(strings.TrimPrefix(lastUser, "[EXEC] "))
		args, _ := json.Marshal(map[string]any{"command": cmd})
		return m.emitTool("exec", args, onChunk)

	case strings.HasPrefix(lastUser, "[EXEC_PTY] "):
		cmd := strings.TrimSpace(strings.TrimPrefix(lastUser, "[EXEC_PTY] "))
		args, _ := json.Marshal(map[string]any{"command": cmd, "keep_pty": true})
		return m.emitTool("exec", args, onChunk)

	case strings.HasPrefix(lastUser, "[EXEC_CLOUD] "):
		cmd := strings.TrimSpace(strings.TrimPrefix(lastUser, "[EXEC_CLOUD] "))
		args, _ := json.Marshal(map[string]any{"command": cmd, "workspace": "CLOUD"})
		return m.emitTool("exec", args, onChunk)

	case strings.HasPrefix(lastUser, "[READ] "):
		p := strings.TrimSpace(strings.TrimPrefix(lastUser, "[READ] "))
		args, _ := json.Marshal(map[string]any{"path": p})
		return m.emitTool("fs_read", args, onChunk)

	case strings.HasPrefix(lastUser, "[WRITE] "):
		rest := strings.TrimSpace(strings.TrimPrefix(lastUser, "[WRITE] "))
		kv := strings.SplitN(rest, "=", 2)
		if len(kv) == 2 {
			args, _ := json.Marshal(map[string]any{"path": strings.TrimSpace(kv[0]), "content": kv[1]})
			return m.emitTool("fs_write", args, onChunk)
		}

	case strings.HasPrefix(lastUser, "[CODEMODE] "):
		script := strings.TrimSpace(strings.TrimPrefix(lastUser, "[CODEMODE] "))
		args, _ := json.Marshal(map[string]any{"script": script})
		return m.emitTool("codemode_exec", args, onChunk)

	case strings.HasPrefix(lastUser, "[WEB_FETCH] "):
		rawURL := strings.TrimSpace(strings.TrimPrefix(lastUser, "[WEB_FETCH] "))
		args, _ := json.Marshal(map[string]any{"url": rawURL})
		return m.emitTool("web_fetch", args, onChunk)

	case strings.HasPrefix(lastUser, "[SWARM] "):
		spec := strings.TrimSpace(strings.TrimPrefix(lastUser, "[SWARM] "))
		args, _ := json.Marshal(map[string]any{
			"tasks": []map[string]any{
				{"role": "worker-a", "prompt": spec + " (part A)"},
				{"role": "worker-b", "prompt": spec + " (part B)"},
			},
		})
		return m.emitTool("swarm_spawn", args, onChunk)

	case strings.HasPrefix(lastUser, "[ASK] "):
		q := strings.TrimSpace(strings.TrimPrefix(lastUser, "[ASK] "))
		args, _ := json.Marshal(map[string]any{"question": q})
		return m.emitTool("ask_question", args, onChunk)
	}

	reply := fmt.Sprintf("[lyon-mock:%s] Received: %s", m.modelID, lastUser)
	return m.emitText(reply, onChunk)
}

func (m *builtInMockModel) emitTool(name string, args json.RawMessage, onChunk func(seams.ModelChunk) error) (*seams.ModelResp, error) {
	if onChunk != nil {
		_ = onChunk(seams.ModelChunk{Kind: "usage", In: 64, Out: 24})
	}
	return &seams.ModelResp{
		Thinking: "Analyzing request in lyon-core runtime...",
		ToolCalls: []seams.ModelToolCall{
			{ID: "call_" + name + "_1", Name: name, Arguments: args},
		},
		TokensIn:  64,
		TokensOut: 24,
	}, nil
}

func (m *builtInMockModel) emitText(text string, onChunk func(seams.ModelChunk) error) (*seams.ModelResp, error) {
	if onChunk != nil {
		// Stream in two chunks to exercise live delta streaming.
		mid := len(text) / 2
		if mid > 0 {
			_ = onChunk(seams.ModelChunk{Kind: "text", Text: text[:mid]})
			_ = onChunk(seams.ModelChunk{Kind: "text", Text: text[mid:]})
		} else {
			_ = onChunk(seams.ModelChunk{Kind: "text", Text: text})
		}
		_ = onChunk(seams.ModelChunk{Kind: "usage", In: 80, Out: len(text)/4 + 10})
	}
	return &seams.ModelResp{
		Text:      text,
		TokensIn:  80,
		TokensOut: len(text)/4 + 10,
	}, nil
}
