package openai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/king-ly01/lyon-core/internal/model"
	"github.com/king-ly01/lyon-core/internal/seams"
)

// ModelEntry binds a public model ID to an upstream model.Client and optional pricing metadata.
type ModelEntry struct {
	Info              seams.ModelInfo
	Client            *model.Client
	UpstreamModel     string // if empty, Info.ID is sent upstream
	InputMicrosPer1K  int64  // optional cost estimate in micros per 1k prompt tokens
	OutputMicrosPer1K int64  // optional cost estimate in micros per 1k completion tokens
}

// Adapter wraps one or more internal/model.Client instances to implement seams.ModelProvider.
type Adapter struct {
	mu            sync.RWMutex
	defaultClient *model.Client
	defaultModel  string
	entries       map[string]ModelEntry
	order         []string
}

var _ seams.ModelProvider = (*Adapter)(nil)

// NewAdapter creates an Adapter backed by a single default model.Client and optional model catalog entries.
func NewAdapter(defaultClient *model.Client, entries ...ModelEntry) *Adapter {
	a := &Adapter{
		defaultClient: defaultClient,
		entries:       make(map[string]ModelEntry, len(entries)),
	}
	for _, e := range entries {
		a.Register(e)
	}
	return a
}

// Register adds or replaces a model entry in the adapter.
func (a *Adapter) Register(e ModelEntry) {
	id := strings.TrimSpace(e.Info.ID)
	if id == "" {
		return
	}
	if e.Info.Provider == "" {
		e.Info.Provider = "openai"
	}
	if e.Info.API == "" && e.Client != nil {
		e.Info.API = e.Client.API
	}
	if e.Info.API == "" {
		e.Info.API = "chat"
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, exists := a.entries[id]; !exists {
		a.order = append(a.order, id)
	}
	if a.defaultModel == "" {
		a.defaultModel = id
	}
	a.entries[id] = e
}

// ListModels returns configured models; if none are explicitly registered, queries defaultClient.ListModels.
func (a *Adapter) ListModels(ctx context.Context, _ string) ([]seams.ModelInfo, error) {
	a.mu.RLock()
	if len(a.entries) > 0 {
		out := make([]seams.ModelInfo, 0, len(a.order))
		for _, id := range a.order {
			out = append(out, a.entries[id].Info)
		}
		a.mu.RUnlock()
		return out, nil
	}
	dc := a.defaultClient
	a.mu.RUnlock()

	if dc == nil {
		return nil, nil
	}
	raw, err := dc.ListModels(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]seams.ModelInfo, 0, len(raw))
	for _, m := range raw {
		prov := m.OwnedBy
		if prov == "" {
			prov = "openai"
		}
		out = append(out, seams.ModelInfo{
			ID:       m.ID,
			Provider: prov,
			API:      dc.API,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// StreamChat maps seams.ModelReq to model.ChatRequest and streams chunks via onChunk.
func (a *Adapter) StreamChat(ctx context.Context, req seams.ModelReq, onChunk func(seams.ModelChunk) error) (*seams.ModelResp, error) {
	client, entry, upstreamModel, err := a.resolve(req.Model)
	if err != nil {
		return nil, err
	}

	msgs := make([]model.Message, 0, len(req.Messages))
	for _, m := range req.Messages {
		mm := model.Message{
			Role:             m.Role,
			Content:          m.Content,
			ReasoningContent: m.ReasoningContent,
			ReasoningSource:  m.ReasoningSource,
			ToolCallID:       m.ToolCallID,
			// Omit Name: modern OpenAI Chat / Codex Chat gateways reject messages[i].name
			// and identify tool results strictly via role="tool" + tool_call_id.
		}
		if len(m.ImageDataURLs) > 0 {
			mm.ContentParts = []model.ContentPart{{Type: "text", Text: m.Content}}
			for _, url := range m.ImageDataURLs {
				mm.ContentParts = append(mm.ContentParts, model.ContentPart{Type: "image_url", ImageURL: &model.ImageURL{URL: url}})
			}
		}
		if len(m.ToolCalls) > 0 {
			mm.ToolCalls = make([]model.ToolCall, 0, len(m.ToolCalls))
			for _, tc := range m.ToolCalls {
				args := strings.TrimSpace(string(tc.Arguments))
				if args == "" {
					args = "{}"
				}
				mm.ToolCalls = append(mm.ToolCalls, model.ToolCall{
					ID:   tc.ID,
					Type: "function",
					Function: model.FunctionCall{
						Name:      tc.Name,
						Arguments: args,
					},
				})
			}
		}
		msgs = append(msgs, mm)
	}

	tools := make([]model.ToolDef, 0, len(req.Tools))
	for _, td := range req.Tools {
		params := td.Parameters
		if len(params) == 0 {
			params = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		tools = append(tools, model.ToolDef{
			Type: "function",
			Function: model.FunctionDef{
				Name:        td.Name,
				Description: td.Description,
				Parameters:  params,
			},
		})
	}

	chatReq := model.ChatRequest{
		Model:           upstreamModel,
		Messages:        msgs,
		Tools:           tools,
		ReasoningEffort: req.ReasoningEffort,
		SessionID:       req.ThreadID,
	}

	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var cbErr error
	var cbOnce sync.Once
	var usage usageTransport
	resp, err := usage.client(client).StreamChat(streamCtx, chatReq, func(evt model.StreamEvent) {
		if onChunk == nil {
			return
		}
		var chunk seams.ModelChunk
		switch evt.Type {
		case model.StreamText:
			chunk = seams.ModelChunk{Kind: "text", Text: evt.Delta}
		case model.StreamThinking:
			chunk = seams.ModelChunk{Kind: "thinking", Text: evt.Delta}
		case model.StreamUsage:
			if evt.Usage == nil {
				return
			}
			u := usage.counts(*evt.Usage)
			chunk = seams.ModelChunk{Kind: "usage", In: u.TokensIn, Out: u.TokensOut, CachedTokens: u.CachedTokens, ReasoningTokens: u.ReasoningTokens, TotalTokens: u.TotalTokens}
		default:
			return
		}
		if e := onChunk(chunk); e != nil {
			cbOnce.Do(func() {
				cbErr = e
				cancel()
			})
		}
	})
	if cbErr != nil {
		return nil, cbErr
	}
	if err != nil {
		return nil, err
	}

	out := &seams.ModelResp{
		Text:            resp.Content,
		Thinking:        resp.ReasoningContent,
		ReasoningSource: resp.ReasoningSource,
	}
	applyUsage(out, usage.counts(resp.Usage))
	if entry != nil && (entry.InputMicrosPer1K > 0 || entry.OutputMicrosPer1K > 0) {
		out.CostMicros = (int64(out.TokensIn)*entry.InputMicrosPer1K + int64(out.TokensOut)*entry.OutputMicrosPer1K) / 1000
	}
	if len(resp.ToolCalls) > 0 {
		out.ToolCalls = make([]seams.ModelToolCall, 0, len(resp.ToolCalls))
		for _, tc := range resp.ToolCalls {
			rawArgs := json.RawMessage(strings.TrimSpace(tc.Function.Arguments))
			if len(rawArgs) == 0 || !json.Valid(rawArgs) {
				if len(rawArgs) == 0 {
					rawArgs = json.RawMessage(`{}`)
				} else {
					fallback, _ := json.Marshal(map[string]string{"_raw": string(rawArgs)})
					rawArgs = fallback
				}
			}
			out.ToolCalls = append(out.ToolCalls, seams.ModelToolCall{
				ID:        tc.ID,
				Name:      tc.Function.Name,
				Arguments: rawArgs,
			})
		}
	}
	return out, nil
}

func (a *Adapter) resolve(modelID string) (*model.Client, *ModelEntry, string, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()

	id := strings.TrimSpace(modelID)
	if id == "" || strings.EqualFold(id, "default") {
		id = a.defaultModel
	}
	if entry, ok := a.entries[id]; ok {
		c := entry.Client
		if c == nil {
			c = a.defaultClient
		}
		if c == nil {
			return nil, nil, "", fmt.Errorf("no client configured for model %q", id)
		}
		upstream := entry.UpstreamModel
		if upstream == "" {
			upstream = entry.Info.ID
		}
		ec := entry
		return c, &ec, upstream, nil
	}
	if a.defaultClient != nil {
		if id == "" {
			return nil, nil, "", errors.New("model name is required")
		}
		return a.defaultClient, nil, id, nil
	}
	return nil, nil, "", fmt.Errorf("unknown model %q and no default client configured", modelID)
}
