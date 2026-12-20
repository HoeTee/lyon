package openai

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/king-ly01/lyon-core/internal/model"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestAdapterStreamChatAndListModels(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/chat/completions" {
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			chunks := []string{
				`{"choices":[{"delta":{"reasoning_content":"plan..."}}]}`,
				`{"choices":[{"delta":{"content":"Hello "}}]}`,
				`{"choices":[{"delta":{"content":"world!"}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"fs_read","arguments":"{\"path\":\"a.txt\"}"}}]}}]}`,
				`{"choices":[],"usage":{"prompt_tokens":100,"completion_tokens":50,"total_tokens":150}}`,
			}
			for _, c := range chunks {
				fmt.Fprintf(w, "data: %s\n\n", c)
				if fl != nil {
					fl.Flush()
				}
			}
			fmt.Fprintf(w, "data: [DONE]\n\n")
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	mc := model.NewClient(srv.URL+"/v1", "sk-test", "chat", "en")
	adapter := NewAdapter(mc, ModelEntry{
		Info:              seams.ModelInfo{ID: "gpt-4o", Provider: "openai", API: "chat"},
		Client:            mc,
		InputMicrosPer1K:  2500,
		OutputMicrosPer1K: 10000,
	})

	ctx := context.Background()
	models, err := adapter.ListModels(ctx, "u1")
	if err != nil || len(models) != 1 || models[0].ID != "gpt-4o" {
		t.Fatalf("ListModels failed: %+v err=%v", models, err)
	}

	var gotChunks []seams.ModelChunk
	resp, err := adapter.StreamChat(ctx, seams.ModelReq{
		UserID:   "u1",
		ThreadID: "th1",
		Model:    "gpt-4o",
		Messages: []seams.ChatMessage{{Role: "user", Content: "hi"}},
		Tools:    []seams.ModelToolDef{{Name: "fs_read", Description: "read file"}},
	}, func(c seams.ModelChunk) error {
		gotChunks = append(gotChunks, c)
		return nil
	})
	if err != nil {
		t.Fatalf("StreamChat failed: %v", err)
	}
	if resp.Text != "Hello world!" || resp.Thinking != "plan..." {
		t.Fatalf("unexpected text/thinking: %+v", resp)
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Name != "fs_read" || string(resp.ToolCalls[0].Arguments) != `{"path":"a.txt"}` {
		t.Fatalf("unexpected tool calls: %+v", resp.ToolCalls)
	}
	if resp.TokensIn != 100 || resp.TokensOut != 50 || resp.CostMicros != 750 {
		t.Fatalf("unexpected usage/cost: %+v", resp)
	}
	if len(gotChunks) < 3 {
		t.Fatalf("expected streamed chunks, got %+v", gotChunks)
	}
}

func TestGatewayClientNDJSONStreaming(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/internal/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"models": []seams.ModelInfo{{ID: "grok-3", Provider: "xai", API: "chat"}},
			})
		case "/internal/v1/chat/stream":
			w.Header().Set("Content-Type", "application/x-ndjson")
			enc := json.NewEncoder(w)
			_ = enc.Encode(StreamFrame{Type: "chunk", Chunk: &seams.ModelChunk{Kind: "thinking", Text: "hmm"}})
			_ = enc.Encode(StreamFrame{Type: "chunk", Chunk: &seams.ModelChunk{Kind: "text", Text: "answer"}})
			_ = enc.Encode(StreamFrame{Type: "final", Resp: &seams.ModelResp{Text: "answer", Thinking: "hmm", TokensIn: 40, TokensOut: 12}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	gc := NewGatewayClient(srv.URL, "internal-secret")
	ctx := context.Background()

	models, err := gc.ListModels(ctx, "u1")
	if err != nil || len(models) != 1 || models[0].ID != "grok-3" {
		t.Fatalf("GatewayClient.ListModels failed: %+v err=%v", models, err)
	}

	var chunks []seams.ModelChunk
	resp, err := gc.StreamChat(ctx, seams.ModelReq{UserID: "u1", Model: "grok-3"}, func(c seams.ModelChunk) error {
		chunks = append(chunks, c)
		return nil
	})
	if err != nil {
		t.Fatalf("GatewayClient.StreamChat failed: %v", err)
	}
	if resp.Text != "answer" || resp.Thinking != "hmm" || resp.TokensIn != 40 || len(chunks) != 2 {
		t.Fatalf("unexpected gateway response: resp=%+v chunks=%+v", resp, chunks)
	}
}
