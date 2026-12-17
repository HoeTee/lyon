package model

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/king-ly01/lyonex/internal/i18n"
)

// QuotaError indicates a non-retryable quota or upstream account restriction error.
type QuotaError struct {
	Code    string
	Message string
	Advice  string
}

func (e *QuotaError) Error() string {
	if e.Advice != "" {
		return e.Advice
	}
	return fmt.Sprintf("quota error (%s): %s", e.Code, e.Message)
}

// APIError represents an HTTP error from the model provider.
type APIError struct {
	StatusCode int
	Code       string
	Message    string
}

func (e *APIError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("HTTP %d (%s): %s", e.StatusCode, e.Code, e.Message)
	}
	return fmt.Sprintf("HTTP %d: %s", e.StatusCode, e.Message)
}

const DefaultMaxRetries = 6

const (
	maxRetryDelay      = 16 * time.Second
	maxRetryAfterDelay = 30 * time.Second
)

type Client struct {
	BaseURL        string
	APIKey         string
	API            string // "chat" (default) or "responses"
	Lang           string
	HTTPClient     *http.Client
	MaxRetries     int
	RetryBaseDelay time.Duration
}

func NewClient(baseURL, apiKey, api, lang string) *Client {
	if api == "" {
		api = "chat"
	}
	return &Client{
		BaseURL:        NormalizeBaseURL(baseURL),
		APIKey:         strings.TrimSpace(apiKey),
		API:            strings.ToLower(strings.TrimSpace(api)),
		Lang:           i18n.NormalizeLang(lang),
		HTTPClient:     &http.Client{Timeout: 5 * time.Minute},
		MaxRetries:     DefaultMaxRetries,
		RetryBaseDelay: 500 * time.Millisecond,
	}
}

// NormalizeBaseURL trims whitespace/slashes and strips accidental endpoint suffixes.
func NormalizeBaseURL(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimRight(s, "/")
	suffixes := []string{
		"/chat/completions",
		"/responses",
		"/models",
	}
	for _, suf := range suffixes {
		if strings.HasSuffix(strings.ToLower(s), suf) {
			s = s[:len(s)-len(suf)]
			s = strings.TrimRight(s, "/")
		}
	}
	return s
}

func isBareHostPath(base string) bool {
	u, err := url.Parse(base)
	if err != nil {
		return false
	}
	p := strings.Trim(u.Path, "/")
	return p == ""
}

func (c *Client) doWithRetry(ctx context.Context, buildReq func() (*http.Request, error)) (*http.Response, error) {
	retries := c.MaxRetries
	if retries < 0 {
		retries = 0
	}
	baseDelay := c.RetryBaseDelay
	if baseDelay <= 0 {
		baseDelay = 500 * time.Millisecond
	}

	var lastErr error
	for attempt := 0; attempt <= retries; attempt++ {
		req, err := buildReq()
		if err != nil {
			return nil, err
		}
		resp, err := c.HTTPClient.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			var quota *QuotaError
			if errors.As(err, &quota) {
				return nil, err
			}
			lastErr = err
			if attempt < retries {
				if err := sleepCtx(ctx, retryBackoff(baseDelay, attempt, "")); err != nil {
					return nil, err
				}
				continue
			}
			return nil, lastErr
		}

		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return resp, nil
		}

		bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		_ = resp.Body.Close()

		parsedErr := c.parseHTTPError(resp.StatusCode, bodyBytes)
		var qErr *QuotaError
		if errors.As(parsedErr, &qErr) {
			return nil, parsedErr
		}

		if isTransientStatus(resp.StatusCode) && attempt < retries {
			lastErr = parsedErr
			if err := sleepCtx(ctx, retryBackoff(baseDelay, attempt, resp.Header.Get("Retry-After"))); err != nil {
				return nil, err
			}
			continue
		}
		return nil, parsedErr
	}
	return nil, lastErr
}

func retryBackoff(base time.Duration, attempt int, retryAfterHeader string) time.Duration {
	d := max(base, 0)
	for ; attempt > 0 && d > 0 && d < maxRetryDelay; attempt-- {
		d *= 2
	}
	d = min(d, maxRetryDelay)
	header := strings.TrimSpace(retryAfterHeader)
	if header == "" {
		return d
	}
	if secs, err := strconv.ParseUint(header, 10, 64); err == nil || errors.Is(err, strconv.ErrRange) {
		secs = min(secs, uint64(maxRetryAfterDelay/time.Second))
		return max(d, time.Duration(secs)*time.Second)
	}
	if at, err := http.ParseTime(header); err == nil {
		return max(d, min(time.Until(at), maxRetryAfterDelay))
	}
	return d
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func isTransientStatus(code int) bool {
	switch code {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

func (c *Client) parseHTTPError(status int, body []byte) error {
	var payload struct {
		Error struct {
			Message string `json:"message"`
			Type    string `json:"type"`
			Code    string `json:"code"`
		} `json:"error"`
		Message string `json:"message"`
		Code    string `json:"code"`
	}
	_ = json.Unmarshal(body, &payload)

	code := payload.Error.Code
	if code == "" {
		code = payload.Error.Type
	}
	if code == "" {
		code = payload.Code
	}
	msg := payload.Error.Message
	if msg == "" {
		msg = payload.Message
	}
	if msg == "" {
		msg = strings.TrimSpace(string(body))
	}

	lowerAll := strings.ToLower(code + " " + msg)
	quotaTokens := []string{
		"upstream_account_restricted",
		"quota_exhausted",
		"insufficient_quota",
		"insufficient_balance",
		"billing_hard_limit_reached",
		"exceeded your current quota",
	}
	for _, tok := range quotaTokens {
		if strings.Contains(lowerAll, tok) {
			reason := code
			if reason == "" {
				reason = tok
			}
			return &QuotaError{
				Code:    reason,
				Message: msg,
				Advice:  i18n.T(c.Lang, "quota_error_advice", reason),
			}
		}
	}

	return &APIError{
		StatusCode: status,
		Code:       code,
		Message:    msg,
	}
}

func (c *Client) setHeaders(req *http.Request) {
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream, application/json")
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
}

// ListModels discovers available models from <base>/models, retrying <base>/v1/models on 404 for bare hosts.
func (c *Client) ListModels(ctx context.Context) ([]ModelInfo, error) {
	base := NormalizeBaseURL(c.BaseURL)
	models, err := c.fetchModelsURL(ctx, base+"/models")
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound && isBareHostPath(base) {
			return c.fetchModelsURL(ctx, base+"/v1/models")
		}
		return nil, err
	}
	return models, nil
}

func (c *Client) fetchModelsURL(ctx context.Context, endpoint string) ([]ModelInfo, error) {
	resp, err := c.doWithRetry(ctx, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		c.setHeaders(req)
		return req, nil
	})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var out struct {
		Data []ModelInfo `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4*1024*1024)).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode models response: %w", err)
	}
	sort.Slice(out.Data, func(i, j int) bool {
		return out.Data[i].ID < out.Data[j].ID
	})
	return out.Data, nil
}

// StreamChat streams a chat completion using either Chat Completions API or Responses API.
func (c *Client) StreamChat(ctx context.Context, req ChatRequest, onEvent func(StreamEvent)) (*ChatResponse, error) {
	if c.API == "responses" {
		return c.streamResponses(ctx, req, onEvent)
	}
	return c.streamChatCompletions(ctx, req, onEvent)
}

func (c *Client) streamChatCompletions(ctx context.Context, req ChatRequest, onEvent func(StreamEvent)) (*ChatResponse, error) {
	endpoint := NormalizeBaseURL(c.BaseURL) + "/chat/completions"

	wireMsgs := make([]map[string]any, 0, len(req.Messages))
	for _, m := range req.Messages {
		wm := map[string]any{
			"role": m.Role,
		}
		if len(m.ContentParts) > 0 {
			wm["content"] = m.ContentParts
		} else if m.Content != "" || len(m.ToolCalls) == 0 {
			wm["content"] = m.Content
		}
		if m.ReasoningContent != "" {
			wm["reasoning_content"] = m.ReasoningContent
		}
		if len(m.ToolCalls) > 0 {
			wm["tool_calls"] = m.ToolCalls
		}
		if m.ToolCallID != "" {
			wm["tool_call_id"] = m.ToolCallID
		}
		if m.Name != "" {
			wm["name"] = m.Name
		}
		wireMsgs = append(wireMsgs, wm)
	}

	bodyMap := map[string]any{
		"model":    req.Model,
		"messages": wireMsgs,
		"stream":   true,
		"stream_options": map[string]any{
			"include_usage": true,
		},
	}
	if len(req.Tools) > 0 {
		bodyMap["tools"] = req.Tools
	}
	if req.Temperature != nil {
		bodyMap["temperature"] = *req.Temperature
	}

	payload, err := json.Marshal(bodyMap)
	if err != nil {
		return nil, err
	}

	resp, err := c.doWithRetry(ctx, func() (*http.Request, error) {
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		c.setHeaders(httpReq)
		return httpReq, nil
	})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	// Handle non-streaming JSON fallback if server returned application/json
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ct, "application/json") && !strings.Contains(ct, "text/event-stream") {
		return parseNonStreamingChat(resp.Body, onEvent)
	}

	return parseChatSSE(resp.Body, onEvent)
}

func parseNonStreamingChat(r io.Reader, onEvent func(StreamEvent)) (*ChatResponse, error) {
	var raw struct {
		Choices []struct {
			Message Message `json:"message"`
		} `json:"choices"`
		Usage Usage `json:"usage"`
	}
	if err := json.NewDecoder(r).Decode(&raw); err != nil {
		return nil, err
	}
	res := &ChatResponse{Usage: raw.Usage}
	if len(raw.Choices) > 0 {
		m := raw.Choices[0].Message
		res.Content = m.Content
		res.ReasoningContent = m.ReasoningContent
		res.ToolCalls = m.ToolCalls
		if onEvent != nil {
			if m.ReasoningContent != "" {
				onEvent(StreamEvent{Type: StreamThinking, Delta: m.ReasoningContent})
			}
			if m.Content != "" {
				onEvent(StreamEvent{Type: StreamText, Delta: m.Content})
			}
		}
	}
	if onEvent != nil && res.Usage.TotalTokens > 0 {
		u := res.Usage
		onEvent(StreamEvent{Type: StreamUsage, Usage: &u})
	}
	return res, nil
}

func parseChatSSE(r io.Reader, onEvent func(StreamEvent)) (*ChatResponse, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)

	var contentBuf strings.Builder
	var reasonBuf strings.Builder
	toolMap := make(map[int]*ToolCall)
	var usage Usage

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			break
		}

		var chunk struct {
			Choices []struct {
				Delta struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
					Reasoning        string `json:"reasoning"`
					ToolCalls        []struct {
						Index    int    `json:"index"`
						ID       string `json:"id"`
						Type     string `json:"type"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
			Usage *Usage `json:"usage"`
		}
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			continue
		}
		if chunk.Usage != nil {
			usage = *chunk.Usage
			if onEvent != nil {
				u := usage
				onEvent(StreamEvent{Type: StreamUsage, Usage: &u})
			}
		}
		for _, ch := range chunk.Choices {
			reason := ch.Delta.ReasoningContent
			if reason == "" {
				reason = ch.Delta.Reasoning
			}
			if reason != "" {
				reasonBuf.WriteString(reason)
				if onEvent != nil {
					onEvent(StreamEvent{Type: StreamThinking, Delta: reason})
				}
			}
			if ch.Delta.Content != "" {
				contentBuf.WriteString(ch.Delta.Content)
				if onEvent != nil {
					onEvent(StreamEvent{Type: StreamText, Delta: ch.Delta.Content})
				}
			}
			for _, tc := range ch.Delta.ToolCalls {
				existing, ok := toolMap[tc.Index]
				if !ok {
					existing = &ToolCall{Type: "function"}
					toolMap[tc.Index] = existing
				}
				if tc.ID != "" {
					existing.ID = tc.ID
				}
				if tc.Type != "" {
					existing.Type = tc.Type
				}
				if tc.Function.Name != "" {
					existing.Function.Name += tc.Function.Name
				}
				if tc.Function.Arguments != "" {
					existing.Function.Arguments += tc.Function.Arguments
				}
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}

	indices := make([]int, 0, len(toolMap))
	for idx := range toolMap {
		indices = append(indices, idx)
	}
	sort.Ints(indices)
	toolCalls := make([]ToolCall, 0, len(indices))
	for _, idx := range indices {
		tc := *toolMap[idx]
		if tc.ID == "" {
			tc.ID = fmt.Sprintf("call_%d", idx)
		}
		toolCalls = append(toolCalls, tc)
	}

	return &ChatResponse{
		Content:          contentBuf.String(),
		ReasoningContent: reasonBuf.String(),
		ToolCalls:        toolCalls,
		Usage:            usage,
	}, nil
}

// streamResponses implements OpenAI Responses API (/responses) SSE streaming.
func (c *Client) streamResponses(ctx context.Context, req ChatRequest, onEvent func(StreamEvent)) (*ChatResponse, error) {
	endpoint := NormalizeBaseURL(c.BaseURL) + "/responses"

	inputItems := make([]map[string]any, 0, len(req.Messages))
	var instructions strings.Builder
	for _, m := range req.Messages {
		switch m.Role {
		case "system":
			if instructions.Len() > 0 {
				instructions.WriteString("\n\n")
			}
			instructions.WriteString(m.Content)
		case "tool":
			inputItems = append(inputItems, map[string]any{
				"type":    "function_call_output",
				"call_id": m.ToolCallID,
				"output":  m.Content,
			})
		case "assistant":
			if m.Content != "" {
				inputItems = append(inputItems, map[string]any{
					"role":    "assistant",
					"content": m.Content,
				})
			}
			for _, tc := range m.ToolCalls {
				inputItems = append(inputItems, map[string]any{
					"type":      "function_call",
					"call_id":   tc.ID,
					"name":      tc.Function.Name,
					"arguments": tc.Function.Arguments,
				})
			}
		default:
			if len(m.ContentParts) > 0 {
				parts := make([]map[string]any, 0, len(m.ContentParts))
				for _, cp := range m.ContentParts {
					switch cp.Type {
					case "image_url":
						if cp.ImageURL != nil && cp.ImageURL.URL != "" {
							parts = append(parts, map[string]any{
								"type":      "input_image",
								"image_url": cp.ImageURL.URL,
							})
						}
					default:
						if cp.Text != "" {
							parts = append(parts, map[string]any{
								"type": "input_text",
								"text": cp.Text,
							})
						}
					}
				}
				inputItems = append(inputItems, map[string]any{
					"role":    m.Role,
					"content": parts,
				})
			} else {
				inputItems = append(inputItems, map[string]any{
					"role":    m.Role,
					"content": m.Content,
				})
			}
		}
	}

	respTools := make([]map[string]any, 0, len(req.Tools))
	for _, t := range req.Tools {
		respTools = append(respTools, map[string]any{
			"type":        "function",
			"name":        t.Function.Name,
			"description": t.Function.Description,
			"parameters":  t.Function.Parameters,
		})
	}

	bodyMap := map[string]any{
		"model":  req.Model,
		"input":  inputItems,
		"stream": true,
	}
	if instructions.Len() > 0 {
		bodyMap["instructions"] = instructions.String()
	}
	if len(respTools) > 0 {
		bodyMap["tools"] = respTools
	}

	payload, err := json.Marshal(bodyMap)
	if err != nil {
		return nil, err
	}

	resp, err := c.doWithRetry(ctx, func() (*http.Request, error) {
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		c.setHeaders(httpReq)
		return httpReq, nil
	})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	return parseResponsesSSE(resp.Body, onEvent)
}

func parseResponsesSSE(r io.Reader, onEvent func(StreamEvent)) (*ChatResponse, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)

	var contentBuf strings.Builder
	var reasonBuf strings.Builder
	toolByItemID := make(map[string]*ToolCall)
	var toolOrder []string
	var usage Usage

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}

		var ev struct {
			Type   string `json:"type"`
			Delta  string `json:"delta"`
			ItemID string `json:"item_id"`
			Item   *struct {
				ID        string `json:"id"`
				Type      string `json:"type"`
				CallID    string `json:"call_id"`
				Name      string `json:"name"`
				Arguments string `json:"arguments"`
			} `json:"item"`
			Response *struct {
				Usage *struct {
					InputTokens  int `json:"input_tokens"`
					OutputTokens int `json:"output_tokens"`
					TotalTokens  int `json:"total_tokens"`
				} `json:"usage"`
			} `json:"response"`
		}
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			continue
		}

		switch ev.Type {
		case "response.output_text.delta":
			contentBuf.WriteString(ev.Delta)
			if onEvent != nil && ev.Delta != "" {
				onEvent(StreamEvent{Type: StreamText, Delta: ev.Delta})
			}
		case "response.reasoning_summary_text.delta", "response.reasoning.delta":
			reasonBuf.WriteString(ev.Delta)
			if onEvent != nil && ev.Delta != "" {
				onEvent(StreamEvent{Type: StreamThinking, Delta: ev.Delta})
			}
		case "response.output_item.added":
			if ev.Item != nil && ev.Item.Type == "function_call" {
				id := ev.Item.CallID
				if id == "" {
					id = ev.Item.ID
				}
				tc := &ToolCall{
					ID:   id,
					Type: "function",
					Function: FunctionCall{
						Name:      ev.Item.Name,
						Arguments: ev.Item.Arguments,
					},
				}
				key := ev.Item.ID
				if key == "" {
					key = id
				}
				toolByItemID[key] = tc
				toolOrder = append(toolOrder, key)
			}
		case "response.function_call_arguments.delta":
			if tc, ok := toolByItemID[ev.ItemID]; ok {
				tc.Function.Arguments += ev.Delta
			}
		case "response.completed":
			if ev.Response != nil && ev.Response.Usage != nil {
				u := ev.Response.Usage
				usage = Usage{
					PromptTokens:     u.InputTokens,
					CompletionTokens: u.OutputTokens,
					TotalTokens:      u.TotalTokens,
				}
				if onEvent != nil {
					uc := usage
					onEvent(StreamEvent{Type: StreamUsage, Usage: &uc})
				}
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}

	toolCalls := make([]ToolCall, 0, len(toolOrder))
	for _, k := range toolOrder {
		toolCalls = append(toolCalls, *toolByItemID[k])
	}

	return &ChatResponse{
		Content:          contentBuf.String(),
		ReasoningContent: reasonBuf.String(),
		ToolCalls:        toolCalls,
		Usage:            usage,
	}, nil
}
