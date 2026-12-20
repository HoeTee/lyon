package openai

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/king-ly01/lyon-core/internal/seams"
)

// StreamFrame is the NDJSON wire envelope exchanged between Control Plane :8081
// /internal/v1/chat/stream and Brain's GatewayClient.
type StreamFrame struct {
	Type  string            `json:"type"` // "chunk" | "final" | "error"
	Chunk *seams.ModelChunk `json:"chunk,omitempty"`
	Resp  *seams.ModelResp  `json:"resp,omitempty"`
	Error string            `json:"error,omitempty"`
}

// GatewayClient implements seams.ModelProvider by calling Control Plane :8081
// so Brain holds zero LLM API keys.
type GatewayClient struct {
	BaseURL       string
	InternalToken string
	HTTPClient    *http.Client
}

var _ seams.ModelProvider = (*GatewayClient)(nil)

// NewGatewayClient creates a Brain-side AI Gateway client targeting baseURL (e.g. "http://control-plane:8081").
func NewGatewayClient(baseURL, internalToken string) *GatewayClient {
	return &GatewayClient{
		BaseURL:       strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		InternalToken: strings.TrimSpace(internalToken),
		HTTPClient:    &http.Client{Timeout: 5 * time.Minute},
	}
}

func (g *GatewayClient) httpClient() *http.Client {
	if g.HTTPClient != nil {
		return g.HTTPClient
	}
	return &http.Client{Timeout: 5 * time.Minute}
}

func (g *GatewayClient) applyHeaders(req *http.Request, userID string) {
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/x-ndjson, application/json")
	if g.InternalToken != "" {
		req.Header.Set("X-Internal-Token", g.InternalToken)
	}
	if userID != "" {
		req.Header.Set("X-User-ID", userID)
	}
}

func (g *GatewayClient) ListModels(ctx context.Context, userID string) ([]seams.ModelInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.BaseURL+"/internal/v1/models", nil)
	if err != nil {
		return nil, err
	}
	g.applyHeaders(req, userID)

	resp, err := g.httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("gateway list models HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var wrapped struct {
		Models []seams.ModelInfo `json:"models"`
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &wrapped); err == nil && wrapped.Models != nil {
		return wrapped.Models, nil
	}
	var direct []seams.ModelInfo
	if err := json.Unmarshal(raw, &direct); err != nil {
		return nil, fmt.Errorf("decode gateway models: %w", err)
	}
	return direct, nil
}

func (g *GatewayClient) StreamChat(ctx context.Context, req seams.ModelReq, onChunk func(seams.ModelChunk) error) (*seams.ModelResp, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, g.BaseURL+"/internal/v1/chat/stream", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	g.applyHeaders(httpReq, req.UserID)

	resp, err := g.httpClient().Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		return nil, fmt.Errorf("gateway stream chat HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	var finalResp *seams.ModelResp
	var textBuf strings.Builder
	var thinkBuf strings.Builder
	var usage seams.ModelUsage

	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var frame StreamFrame
		if err := json.Unmarshal(line, &frame); err != nil {
			return nil, fmt.Errorf("decode gateway stream frame: %w", err)
		}
		switch frame.Type {
		case "chunk":
			if frame.Chunk == nil {
				continue
			}
			switch frame.Chunk.Kind {
			case "text":
				textBuf.WriteString(frame.Chunk.Text)
			case "thinking":
				thinkBuf.WriteString(frame.Chunk.Text)
			case "usage":
				c := frame.Chunk
				usage = seams.ModelUsage{TokensIn: c.In, TokensOut: c.Out, CachedTokens: c.CachedTokens, ReasoningTokens: c.ReasoningTokens, TotalTokens: c.TotalTokens}
			}
			if onChunk != nil {
				if err := onChunk(*frame.Chunk); err != nil {
					return nil, err
				}
			}
		case "final":
			if frame.Resp != nil {
				cp := *frame.Resp
				finalResp = &cp
			}
		case "error":
			return nil, errors.New(frame.Error)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if finalResp != nil {
		return finalResp, nil
	}
	out := &seams.ModelResp{Text: textBuf.String(), Thinking: thinkBuf.String()}
	applyUsage(out, usage)
	return out, nil
}
