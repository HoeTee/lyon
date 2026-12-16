package model

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestStreamChatCompletionsMultimodalWirePayload(t *testing.T) {
	var mu sync.Mutex
	var capturedBody map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read body: %v", err)
		}
		mu.Lock()
		if err := json.Unmarshal(raw, &capturedBody); err != nil {
			mu.Unlock()
			t.Fatalf("unmarshal body: %v", err)
		}
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"saw image"}}]}`))
	}))
	defer srv.Close()

	c := NewClient(srv.URL+"/v1", "test-key", "chat", "en")
	resp, err := c.StreamChat(context.Background(), ChatRequest{
		Model: "vision-model",
		Messages: []Message{
			{
				Role: "user",
				ContentParts: []ContentPart{
					{Type: "text", Text: "What is in this screenshot?"},
					{
						Type: "image_url",
						ImageURL: &ImageURL{
							URL:    "data:image/png;base64,iVBORw0KGgo=",
							Detail: "high",
						},
					},
				},
			},
		},
	}, nil)
	if err != nil {
		t.Fatalf("StreamChat chat multimodal: %v", err)
	}
	if resp.Content != "saw image" {
		t.Errorf("resp.Content = %q, want saw image", resp.Content)
	}

	mu.Lock()
	defer mu.Unlock()
	msgs, ok := capturedBody["messages"].([]any)
	if !ok || len(msgs) != 1 {
		t.Fatalf("expected 1 wire message, got %#v", capturedBody["messages"])
	}
	msg0, ok := msgs[0].(map[string]any)
	if !ok {
		t.Fatalf("unexpected msg0 type: %T", msgs[0])
	}
	if _, hasContentParts := msg0["content_parts"]; hasContentParts {
		t.Errorf("wire message must serialize ContentParts under 'content', not 'content_parts'")
	}
	parts, ok := msg0["content"].([]any)
	if !ok || len(parts) != 2 {
		t.Fatalf("expected 2 content parts under 'content', got %#v", msg0["content"])
	}

	p0 := parts[0].(map[string]any)
	if p0["type"] != "text" || p0["text"] != "What is in this screenshot?" {
		t.Errorf("unexpected part[0]: %#v", p0)
	}
	p1 := parts[1].(map[string]any)
	imgObj, ok := p1["image_url"].(map[string]any)
	if p1["type"] != "image_url" || !ok {
		t.Fatalf("unexpected part[1]: %#v", p1)
	}
	if imgObj["url"] != "data:image/png;base64,iVBORw0KGgo=" || imgObj["detail"] != "high" {
		t.Errorf("unexpected image_url object: %#v", imgObj)
	}
}

func TestStreamResponsesMultimodalWirePayload(t *testing.T) {
	var mu sync.Mutex
	var capturedBody map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read body: %v", err)
		}
		mu.Lock()
		if err := json.Unmarshal(raw, &capturedBody); err != nil {
			mu.Unlock()
			t.Fatalf("unmarshal body: %v", err)
		}
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"analyzed\"}\n\n")
		_, _ = fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":5,\"output_tokens\":2,\"total_tokens\":7}}}\n\n")
	}))
	defer srv.Close()

	c := NewClient(srv.URL+"/v1", "test-key", "responses", "en")
	resp, err := c.StreamChat(context.Background(), ChatRequest{
		Model: "gpt-4o",
		Messages: []Message{
			{Role: "system", Content: "Be concise."},
			{
				Role: "user",
				ContentParts: []ContentPart{
					{Type: "text", Text: "Inspect this UI"},
					{Type: "text", Text: ""}, // empty text skipped
					{Type: "image_url", ImageURL: &ImageURL{URL: "data:image/png;base64,AAAA"}},
					{Type: "image_url", ImageURL: nil}, // nil ImageURL skipped
				},
			},
			{
				Role: "assistant",
				ToolCalls: []ToolCall{
					{ID: "call_9", Type: "function", Function: FunctionCall{Name: "read_file", Arguments: `{"path":"a.txt"}`}},
				},
			},
			{
				Role:       "tool",
				ToolCallID: "call_9",
				Content:    "file-body",
			},
		},
	}, nil)
	if err != nil {
		t.Fatalf("StreamChat responses multimodal: %v", err)
	}
	if resp.Content != "analyzed" || resp.Usage.TotalTokens != 7 {
		t.Errorf("unexpected response: %+v", resp)
	}

	mu.Lock()
	defer mu.Unlock()
	if capturedBody["instructions"] != "Be concise." {
		t.Errorf("instructions = %#v, want 'Be concise.'", capturedBody["instructions"])
	}
	inputItems, ok := capturedBody["input"].([]any)
	if !ok || len(inputItems) != 3 {
		t.Fatalf("expected 3 input items (user, function_call, function_call_output), got %#v", capturedBody["input"])
	}

	userItem := inputItems[0].(map[string]any)
	if userItem["role"] != "user" {
		t.Errorf("input[0].role = %#v", userItem["role"])
	}
	parts, ok := userItem["content"].([]any)
	if !ok || len(parts) != 2 {
		t.Fatalf("expected 2 non-empty multimodal parts in responses input, got %#v", userItem["content"])
	}
	tp := parts[0].(map[string]any)
	ip := parts[1].(map[string]any)
	if tp["type"] != "input_text" || tp["text"] != "Inspect this UI" {
		t.Errorf("unexpected input_text part: %#v", tp)
	}
	if ip["type"] != "input_image" || ip["image_url"] != "data:image/png;base64,AAAA" {
		t.Errorf("unexpected input_image part: %#v", ip)
	}

	fcItem := inputItems[1].(map[string]any)
	if fcItem["type"] != "function_call" || fcItem["call_id"] != "call_9" {
		t.Errorf("unexpected function_call item: %#v", fcItem)
	}
	fcoItem := inputItems[2].(map[string]any)
	if fcoItem["type"] != "function_call_output" || fcoItem["call_id"] != "call_9" || fcoItem["output"] != "file-body" {
		t.Errorf("unexpected function_call_output item: %#v", fcoItem)
	}
}

func TestRetry429WithBackoffVsQuotaNoRetry(t *testing.T) {
	t.Run("HTTP429TransientRetriesWithExponentialBackoff", func(t *testing.T) {
		var mu sync.Mutex
		var times []time.Time

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			times = append(times, time.Now())
			attempt := len(times)
			mu.Unlock()

			if attempt <= 2 {
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":{"code":"rate_limit_exceeded","message":"too many requests"}}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok-after-429"}}]}`))
		}))
		defer srv.Close()

		c := NewClient(srv.URL+"/v1", "k", "chat", "en")
		c.MaxRetries = 3
		c.RetryBaseDelay = 20 * time.Millisecond

		resp, err := c.StreamChat(context.Background(), ChatRequest{
			Model:    "m",
			Messages: []Message{{Role: "user", Content: "ping"}},
		}, nil)
		if err != nil {
			t.Fatalf("expected 429 transient recovery, got: %v", err)
		}
		if resp.Content != "ok-after-429" {
			t.Errorf("Content = %q, want ok-after-429", resp.Content)
		}

		mu.Lock()
		defer mu.Unlock()
		if len(times) != 3 {
			t.Fatalf("expected 3 attempts, got %d", len(times))
		}
		gap1 := times[1].Sub(times[0])
		gap2 := times[2].Sub(times[1])
		if gap1 < 15*time.Millisecond {
			t.Errorf("first retry backoff too short: %v (want >= 15ms)", gap1)
		}
		if gap2 < 30*time.Millisecond {
			t.Errorf("second retry backoff too short: %v (want >= 30ms)", gap2)
		}
	})

	t.Run("HTTP429ExhaustsMaxRetries", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"code":"rate_limit_exceeded","message":"still busy"}}`))
		}))
		defer srv.Close()

		c := NewClient(srv.URL+"/v1", "k", "chat", "en")
		c.MaxRetries = 2
		c.RetryBaseDelay = time.Millisecond

		_, err := c.StreamChat(context.Background(), ChatRequest{
			Model:    "m",
			Messages: []Message{{Role: "user", Content: "ping"}},
		}, nil)
		var apiErr *APIError
		if !errors.As(err, &apiErr) {
			t.Fatalf("expected *APIError after exhausting retries, got %T: %v", err, err)
		}
		if apiErr.StatusCode != http.StatusTooManyRequests || apiErr.Code != "rate_limit_exceeded" {
			t.Errorf("unexpected APIError: %+v", apiErr)
		}
		if hits.Load() != 3 {
			t.Errorf("expected 3 total hits (1 + 2 retries), got %d", hits.Load())
		}
	})

	quotaCases := []struct {
		name     string
		status   int
		body     string
		wantCode string
	}{
		{
			name:     "insufficient_balance_code",
			status:   http.StatusTooManyRequests,
			body:     `{"error":{"code":"insufficient_balance","message":"wallet balance empty"}}`,
			wantCode: "insufficient_balance",
		},
		{
			name:     "quota_exhausted_code",
			status:   http.StatusTooManyRequests,
			body:     `{"error":{"code":"quota_exhausted","message":"monthly limit reached"}}`,
			wantCode: "quota_exhausted",
		},
		{
			name:     "insufficient_balance_in_message_only",
			status:   http.StatusPaymentRequired,
			body:     `{"error":{"message":"Account error: insufficient_balance on current plan"}}`,
			wantCode: "insufficient_balance",
		},
		{
			name:     "quota_exhausted_in_message_only",
			status:   http.StatusTooManyRequests,
			body:     `{"message":"upstream quota_exhausted for key"}`,
			wantCode: "quota_exhausted",
		},
	}

	for _, tc := range quotaCases {
		t.Run("QuotaErrorNoRetry_"+tc.name, func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			c := NewClient(srv.URL+"/v1", "k", "chat", "en")
			c.MaxRetries = 3
			c.RetryBaseDelay = time.Millisecond

			_, err := c.StreamChat(context.Background(), ChatRequest{
				Model:    "m",
				Messages: []Message{{Role: "user", Content: "ping"}},
			}, nil)
			var qErr *QuotaError
			if !errors.As(err, &qErr) {
				t.Fatalf("expected *QuotaError, got %T: %v", err, err)
			}
			if qErr.Code != tc.wantCode {
				t.Errorf("QuotaError.Code = %q, want %q", qErr.Code, tc.wantCode)
			}
			if hits.Load() != 1 {
				t.Errorf("QuotaError must NOT retry, got %d hits", hits.Load())
			}
		})
	}
}

func TestNormalizeBaseURLDoubleAndTrailingPaths(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{
			in:   "  https://api.example.com/v1///  ",
			want: "https://api.example.com/v1",
		},
		{
			in:   "https://api.example.com/v1/chat/completions///",
			want: "https://api.example.com/v1",
		},
		{
			in:   "https://api.example.com/v1/CHAT/COMPLETIONS/",
			want: "https://api.example.com/v1",
		},
		{
			in:   "https://api.example.com/v1//chat/completions/",
			want: "https://api.example.com/v1",
		},
		{
			in:   "https://api.example.com/v1/models/chat/completions",
			want: "https://api.example.com/v1",
		},
		{
			in:   "https://api.example.com/proxy/v1/responses//",
			want: "https://api.example.com/proxy/v1",
		},
		{
			in:   "https://api.example.com/proxy/v1/models///",
			want: "https://api.example.com/proxy/v1",
		},
		{
			in:   "https://api.example.com/v1/v1/",
			want: "https://api.example.com/v1/v1",
		},
		{
			in:   "https://api.example.com/v1/chat/completions/responses",
			want: "https://api.example.com/v1/chat/completions",
		},
	}

	for _, tc := range cases {
		if got := NormalizeBaseURL(tc.in); got != tc.want {
			t.Errorf("NormalizeBaseURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestListModels404WhenV1ModelsMissing(t *testing.T) {
	t.Run("BareHostTriesModelsThenV1ModelsAndReturns404", func(t *testing.T) {
		var mu sync.Mutex
		var paths []string

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			paths = append(paths, r.URL.Path)
			mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"no models endpoint"}}`))
		}))
		defer srv.Close()

		c := NewClient(srv.URL, "k", "chat", "en")
		_, err := c.ListModels(context.Background())

		var apiErr *APIError
		if !errors.As(err, &apiErr) {
			t.Fatalf("expected *APIError, got %T: %v", err, err)
		}
		if apiErr.StatusCode != http.StatusNotFound || apiErr.Code != "not_found" {
			t.Errorf("unexpected APIError: %+v", apiErr)
		}

		mu.Lock()
		defer mu.Unlock()
		if len(paths) != 2 || paths[0] != "/models" || paths[1] != "/v1/models" {
			t.Errorf("expected requests [/models /v1/models], got %v", paths)
		}
	})

	t.Run("NonBareV1PathDoesNotDoubleV1On404", func(t *testing.T) {
		var mu sync.Mutex
		var paths []string

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			paths = append(paths, r.URL.Path)
			mu.Unlock()
			http.NotFound(w, r)
		}))
		defer srv.Close()

		c := NewClient(srv.URL+"/v1", "k", "chat", "en")
		_, err := c.ListModels(context.Background())

		var apiErr *APIError
		if !errors.As(err, &apiErr) {
			t.Fatalf("expected *APIError, got %T: %v", err, err)
		}
		if apiErr.StatusCode != http.StatusNotFound {
			t.Errorf("StatusCode = %d, want 404", apiErr.StatusCode)
		}

		mu.Lock()
		defer mu.Unlock()
		if len(paths) != 1 || paths[0] != "/v1/models" {
			t.Errorf("expected single request [/v1/models], got %v", paths)
		}
	})
}
