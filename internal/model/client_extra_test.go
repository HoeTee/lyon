package model

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestScanSSELinesSplitCRLF(t *testing.T) {
	r := io.MultiReader(strings.NewReader("a\r"), strings.NewReader("\nb\rc\nd\r"))
	s := bufio.NewScanner(r)
	s.Split(scanSSELines)
	var lines []string
	for s.Scan() {
		lines = append(lines, s.Text())
	}
	if err := s.Err(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(lines, []string{"a", "b", "c", "d"}) {
		t.Fatalf("unexpected lines: %q", lines)
	}
}

func TestSSELineEndingsAndBOM(t *testing.T) {
	for _, tc := range []struct {
		name  string
		parse func(io.Reader, func(StreamEvent)) (*ChatResponse, error)
		event string
	}{
		{"chat", parseChatSSE, `{"error":null,"choices":[{"delta":{"content":"%s"}}]}`},
		{"responses", parseResponsesSSE, `{"error":null,"type":"response.output_text.delta","delta":"%s","response":{"error":null}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := io.MultiReader(
				strings.NewReader("\ufeffdata: "+fmt.Sprintf(tc.event, "a")+"\r\rdata: \ufeff"+fmt.Sprintf(tc.event, "b")+"\r"),
				strings.NewReader("\n\r\ndata: "+fmt.Sprintf(tc.event, "c")),
			)
			resp, err := tc.parse(r, nil)
			if err != nil || resp.Content != "abc" {
				t.Fatalf("got %+v, %v; want abc", resp, err)
			}
		})
	}
}

func TestStreamChatHTTP200Errors(t *testing.T) {
	for _, tc := range []struct {
		name, api, contentType, body, code string
	}{
		{"JSON BOM and null", "chat", "application/json", "\ufeff" + `{"error": null, "choices":[{"message":{"content":"ok"}}]}`, ""},
		{"chat SSE BOM CR and null", "chat", "text/event-stream", "\ufeffdata: {\"error\":null,\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\r\rdata: [DONE]\r", ""},
		{"responses SSE BOM CR and null", "responses", "text/event-stream", "\ufeffdata: {\"error\":null,\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\rdata: {\"type\":\"response.completed\",\"response\":{\"error\":null}}\r", ""},
		{"JSON numeric code", "chat", "application/json", `{"error":{"code":123,"message":"failed"}}`, "123"},
		{"chat type", "chat", "text/event-stream", `data: {"error":{"type":"invalid_request","message":"failed"}}`, "invalid_request"},
		{"responses code", "responses", "text/event-stream", `data: {"error":{"code":"invalid","message":"failed"}}`, "invalid"},
		{"responses nested quota", "responses", "text/event-stream", `data: {"type":"response.failed","error":null,"response":{"error":{"code":"quota_exhausted","message":"failed"}}}`, "quota_exhausted"},
		{"chat string quota", "chat", "text/event-stream", `data: {"error":"quota_exhausted"}`, "quota_exhausted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			c := NewClient(srv.URL, "", tc.api, "en")
			resp, err := c.StreamChat(context.Background(), ChatRequest{}, nil)
			switch tc.code {
			case "":
				if err != nil || resp.Content != "ok" {
					t.Fatalf("got %+v, %v; want ok", resp, err)
				}
			case "quota_exhausted":
				var quota *QuotaError
				if !errors.As(err, &quota) || quota.Code != tc.code {
					t.Fatalf("want quota error, got %T: %v", err, err)
				}
			default:
				var api *APIError
				if !errors.As(err, &api) || api.StatusCode != http.StatusOK || api.Code != tc.code || api.Message != "failed" {
					t.Fatalf("want HTTP 200 APIError with code %q, got %T: %v", tc.code, err, err)
				}
			}
		})
	}
}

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

func TestReasoningEffortWirePayload(t *testing.T) {
	isolateXDGDirs(t)

	var mu sync.Mutex
	var capturedBody map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
		}
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("unmarshal body: %v", err)
		}
		mu.Lock()
		capturedBody = body
		mu.Unlock()

		switch r.URL.Path {
		case "/v1/chat/completions":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
		case "/v1/responses":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"analyzed\"}\n\n")
			_, _ = fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":5,\"output_tokens\":2,\"total_tokens\":7}}}\n\n")
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cases := []struct {
		name       string
		api        string
		effort     string
		wantEffort string // effort sent on the wire; "" sends no reasoning field at all
		wantText   string
	}{
		{"chat sends low", "chat", "low", "low", "ok"},
		{"responses sends low", "responses", "low", "low", "analyzed"},
		{"chat trims and lowercases", "chat", " Low ", "low", "ok"},
		{"responses lowercases", "responses", "LOW", "low", "analyzed"},
		{"chat omits none", "chat", "none", "", "ok"},
		{"responses omits none", "responses", "none", "", "analyzed"},
		{"chat omits spaced none", "chat", "  None  ", "", "ok"},
		{"responses omits whitespace", "responses", "   ", "", "analyzed"},
		{"chat omits empty", "chat", "", "", "ok"},
		{"responses omits empty", "responses", "", "", "analyzed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			capturedBody = nil
			mu.Unlock()

			c := NewClient(srv.URL+"/v1", "", tc.api, "en")
			resp, err := c.StreamChat(context.Background(), ChatRequest{
				Model:           "gpt-4o",
				Messages:        []Message{{Role: "user", Content: "ping"}},
				ReasoningEffort: tc.effort,
			}, nil)
			if err != nil {
				t.Fatalf("StreamChat %s: %v", tc.api, err)
			}
			if resp.Content != tc.wantText {
				t.Errorf("Content = %q, want %q", resp.Content, tc.wantText)
			}

			mu.Lock()
			body := capturedBody
			mu.Unlock()
			if body == nil {
				t.Fatal("the server captured no request body")
			}
			key, other := "reasoning_effort", "reasoning"
			if tc.api == "responses" {
				key, other = "reasoning", "reasoning_effort"
			}
			got, ok := body[key]
			switch {
			case tc.wantEffort == "":
				if ok {
					t.Errorf("%s body must omit %s, got %#v", tc.api, key, got)
				}
			case !ok:
				t.Errorf("%s body lacks %s, want %q", tc.api, key, tc.wantEffort)
			case tc.api == "responses":
				if want := map[string]any{"effort": tc.wantEffort}; !reflect.DeepEqual(got, want) {
					t.Errorf("reasoning = %#v, want %#v", got, want)
				}
			case got != tc.wantEffort:
				t.Errorf("reasoning_effort = %#v, want %q", got, tc.wantEffort)
			}
			if got, ok := body[other]; ok {
				t.Errorf("%s body must not carry %s, got %#v", tc.api, other, got)
			}
		})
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

func isolateXDGDirs(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
}

type failingRoundTripper struct {
	failures int32
	failure  error
	calls    atomic.Int32
	timesMu  sync.Mutex
	times    []time.Time
	next     http.RoundTripper
}

func (f *failingRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	f.timesMu.Lock()
	f.times = append(f.times, time.Now())
	f.timesMu.Unlock()
	if f.calls.Add(1) <= f.failures {
		return nil, f.failure
	}
	return f.next.RoundTrip(req)
}

func TestNewClientRetryDefaults(t *testing.T) {
	isolateXDGDirs(t)

	c := NewClient("", "", "", "en")
	if DefaultMaxRetries != 6 {
		t.Errorf("DefaultMaxRetries = %d, want 6", DefaultMaxRetries)
	}
	if c.MaxRetries != 6 {
		t.Errorf("MaxRetries = %d, want 6", c.MaxRetries)
	}
	if c.RetryBaseDelay != 500*time.Millisecond {
		t.Errorf("RetryBaseDelay = %v, want 500ms", c.RetryBaseDelay)
	}
}

func TestRetryBackoffProgression(t *testing.T) {
	isolateXDGDirs(t)
	for base, delaysMS := range map[time.Duration][]time.Duration{
		500 * time.Millisecond: {500, 1000, 2000, 4000, 8000, 16000, 16000},
		20 * time.Millisecond:  {20, 40, 80, 160, 320, 640, 1280, 2560, 5120, 10240, 16000},
		20 * time.Second:       {16000},
	} {
		for attempt, ms := range delaysMS {
			if got := retryBackoff(base, attempt, ""); got != ms*time.Millisecond {
				t.Errorf("base %v, attempt %d: got %v, want %dms", base, attempt, got, ms)
			}
		}
		if got := retryBackoff(base, 100, ""); got != 16*time.Second {
			t.Errorf("base %v, attempt 100: got %v, want 16s", base, got)
		}
	}
}

func TestRetryBackoffHonoursRetryAfterHeader(t *testing.T) {
	isolateXDGDirs(t)

	now := time.Now()
	in20s := now.Add(20 * time.Second).UTC().Format(http.TimeFormat)
	in5min := now.Add(5 * time.Minute).UTC().Format(http.TimeFormat)
	anHourAgo := now.Add(-time.Hour).UTC().Format(http.TimeFormat)

	cases := []struct {
		name    string
		base    time.Duration
		attempt int
		header  string
		min     time.Duration
		max     time.Duration
	}{
		{
			name:   "delta_seconds_larger_than_backoff_wins",
			base:   20 * time.Millisecond,
			header: "7",
			min:    7 * time.Second,
			max:    7 * time.Second,
		},
		{
			name:   "delta_seconds_capped_at_30s",
			base:   20 * time.Millisecond,
			header: "120",
			min:    30 * time.Second,
			max:    30 * time.Second,
		},
		{
			name:   "delta_seconds_beyond_uint64_capped_at_30s",
			base:   20 * time.Millisecond,
			header: "184467440737095516160",
			min:    30 * time.Second,
			max:    30 * time.Second,
		},
		{
			name:   "delta_seconds_overflowing_duration_capped_at_30s",
			base:   20 * time.Millisecond,
			header: "18446744074",
			min:    30 * time.Second,
			max:    30 * time.Second,
		},
		{
			name:   "delta_seconds_zero_loses_to_backoff",
			base:   20 * time.Millisecond,
			header: "0",
			min:    20 * time.Millisecond,
			max:    20 * time.Millisecond,
		},
		{
			name:    "delta_seconds_smaller_than_capped_backoff_loses",
			base:    20 * time.Millisecond,
			attempt: 10,
			header:  "7",
			min:     16 * time.Second,
			max:     16 * time.Second,
		},
		{
			name:    "delta_seconds_larger_than_capped_backoff_wins",
			base:    20 * time.Millisecond,
			attempt: 10,
			header:  "20",
			min:     20 * time.Second,
			max:     20 * time.Second,
		},
		{
			name:   "http_date_wins",
			base:   20 * time.Millisecond,
			header: in20s,
			min:    18 * time.Second, // HTTP dates omit fractional seconds.
			max:    20 * time.Second,
		},
		{
			name:   "http_date_capped_at_30s",
			base:   20 * time.Millisecond,
			header: in5min,
			min:    30 * time.Second,
			max:    30 * time.Second,
		},
		{
			name:   "http_date_in_the_past_loses_to_backoff",
			base:   20 * time.Millisecond,
			header: anHourAgo,
			min:    20 * time.Millisecond,
			max:    20 * time.Millisecond,
		},
		{
			name:   "empty_header_uses_backoff",
			base:   20 * time.Millisecond,
			header: "",
			min:    20 * time.Millisecond,
			max:    20 * time.Millisecond,
		},
		{
			name:   "malformed_header_uses_backoff",
			base:   20 * time.Millisecond,
			header: "soon",
			min:    20 * time.Millisecond,
			max:    20 * time.Millisecond,
		},
		{
			name:   "negative_delta_uses_backoff",
			base:   20 * time.Millisecond,
			header: "-3",
			min:    20 * time.Millisecond,
			max:    20 * time.Millisecond,
		},
		{
			name:   "fractional_delta_uses_backoff",
			base:   20 * time.Millisecond,
			header: "1.5",
			min:    20 * time.Millisecond,
			max:    20 * time.Millisecond,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := retryBackoff(tc.base, tc.attempt, tc.header)
			if got < tc.min || got > tc.max {
				t.Errorf("retryBackoff(%v, %d, %q) = %v, want [%v, %v]", tc.base, tc.attempt, tc.header, got, tc.min, tc.max)
			}
		})
	}
}

func TestRetrySixAlternating429And503ThenSuccess(t *testing.T) {
	isolateXDGDirs(t)

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		if n <= 6 {
			status := http.StatusTooManyRequests
			if n%2 == 0 {
				status = http.StatusServiceUnavailable
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":{"code":"try_later","message":"busy"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok-after-six"}}]}`))
	}))
	defer srv.Close()

	c := NewClient(srv.URL+"/v1", "", "chat", "en")
	c.RetryBaseDelay = time.Millisecond

	resp, err := c.StreamChat(context.Background(), ChatRequest{
		Model:    "m",
		Messages: []Message{{Role: "user", Content: "ping"}},
	}, nil)
	if err != nil {
		t.Fatalf("expected recovery on the 7th request, got: %v", err)
	}
	if resp.Content != "ok-after-six" {
		t.Errorf("Content = %q, want ok-after-six", resp.Content)
	}
	if got := hits.Load(); got != 7 {
		t.Errorf("hits = %d, want 7 (1 initial + 6 retries)", got)
	}
}

func TestRetrySevenTransientFailuresReturnLastAPIError(t *testing.T) {
	isolateXDGDirs(t)

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		status := http.StatusServiceUnavailable
		if n%2 == 1 {
			status = http.StatusTooManyRequests
		}
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, `{"error":{"code":"try_later","message":"busy %d"}}`, n)
	}))
	defer srv.Close()

	c := NewClient(srv.URL+"/v1", "", "chat", "en")
	c.RetryBaseDelay = time.Millisecond

	_, err := c.StreamChat(context.Background(), ChatRequest{
		Model:    "m",
		Messages: []Message{{Role: "user", Content: "ping"}},
	}, nil)
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected *APIError after 7 failed requests, got %T: %v", err, err)
	}
	if apiErr.StatusCode != http.StatusTooManyRequests || apiErr.Message != "busy 7" {
		t.Errorf("expected the 7th and final error to surface, got %+v", apiErr)
	}
	if got := hits.Load(); got != 7 {
		t.Errorf("hits = %d, want 7 (1 initial + 6 retries)", got)
	}
}

func TestRetryTransportErrorsUsePlainBackoff(t *testing.T) {
	isolateXDGDirs(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok-after-transport"}}]}`))
	}))
	defer srv.Close()

	rt := &failingRoundTripper{failures: 2, failure: errors.New("connection refused"), next: http.DefaultTransport}
	c := NewClient(srv.URL+"/v1", "", "chat", "en")
	c.HTTPClient.Transport = rt
	c.RetryBaseDelay = 20 * time.Millisecond

	resp, err := c.StreamChat(context.Background(), ChatRequest{
		Model:    "m",
		Messages: []Message{{Role: "user", Content: "ping"}},
	}, nil)
	if err != nil {
		t.Fatalf("expected recovery after transport errors, got: %v", err)
	}
	if resp.Content != "ok-after-transport" {
		t.Errorf("Content = %q, want ok-after-transport", resp.Content)
	}
	if got := rt.calls.Load(); got != 3 {
		t.Errorf("RoundTrip calls = %d, want 3 (2 failures + 1 success)", got)
	}

	rt.timesMu.Lock()
	defer rt.timesMu.Unlock()
	if len(rt.times) != 3 {
		t.Fatalf("expected 3 RoundTrip timestamps, got %d", len(rt.times))
	}
	gap1 := rt.times[1].Sub(rt.times[0])
	gap2 := rt.times[2].Sub(rt.times[1])
	if gap1 < 15*time.Millisecond {
		t.Errorf("first retry backoff too short: %v (want >= 15ms)", gap1)
	}
	if gap2 < 30*time.Millisecond {
		t.Errorf("second retry backoff too short: %v (want >= 30ms)", gap2)
	}
}

func TestTransportQuotaErrorStopsRetries(t *testing.T) {
	isolateXDGDirs(t)
	rt := &failingRoundTripper{failures: 7, failure: &QuotaError{Code: "quota_exhausted"}}
	c := NewClient("http://example.invalid/v1", "", "chat", "en")
	c.HTTPClient.Transport = rt
	c.RetryBaseDelay = time.Millisecond
	_, err := c.ListModels(context.Background())
	var quota *QuotaError
	if !errors.As(err, &quota) || rt.calls.Load() != 1 {
		t.Fatalf("got %v after %d attempts, want quota error after one", err, rt.calls.Load())
	}
}

func TestRetryWaitsForRetryAfterHeader(t *testing.T) {
	isolateXDGDirs(t)

	var mu sync.Mutex
	var times []time.Time
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		times = append(times, time.Now())
		n := len(times)
		mu.Unlock()
		if n == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"message":"back in a second"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok-after-retry-after"}}]}`))
	}))
	defer srv.Close()

	c := NewClient(srv.URL+"/v1", "", "chat", "en")
	c.RetryBaseDelay = 20 * time.Millisecond

	resp, err := c.StreamChat(context.Background(), ChatRequest{
		Model:    "m",
		Messages: []Message{{Role: "user", Content: "ping"}},
	}, nil)
	if err != nil {
		t.Fatalf("expected recovery after Retry-After, got: %v", err)
	}
	if resp.Content != "ok-after-retry-after" {
		t.Errorf("Content = %q, want ok-after-retry-after", resp.Content)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(times) != 2 {
		t.Fatalf("expected 2 requests, got %d", len(times))
	}
	gap := times[1].Sub(times[0])
	if gap < time.Second {
		t.Errorf("second request arrived after %v, want >= 1s per Retry-After", gap)
	}
	if gap > 5*time.Second {
		t.Errorf("second request arrived after %v, want about 1s", gap)
	}
}

func TestRetryWaitIsCancellable(t *testing.T) {
	isolateXDGDirs(t)

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"message":"back in 30s"}}`))
	}))
	defer srv.Close()

	c := NewClient(srv.URL+"/v1", "", "chat", "en")
	c.RetryBaseDelay = time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	timer := time.AfterFunc(200*time.Millisecond, cancel)
	defer timer.Stop()

	start := time.Now()
	_, err := c.StreamChat(ctx, ChatRequest{
		Model:    "m",
		Messages: []Message{{Role: "user", Content: "ping"}},
	}, nil)
	elapsed := time.Since(start)

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %T: %v", err, err)
	}
	if elapsed > 5*time.Second {
		t.Errorf("StreamChat took %v to return; cancellation during the Retry-After wait was not honoured", elapsed)
	}
	if got := hits.Load(); got != 1 {
		t.Errorf("hits = %d, want 1 (no retry after cancellation)", got)
	}
}

func TestLyonThinkingStrippedFromRequests(t *testing.T) {
	isolateXDGDirs(t)

	msg := Message{
		Role:         "assistant",
		Content:      "done",
		LyonThinking: "private replay scratchpad",
	}
	marshaled, err := json.Marshal(msg)
	if err != nil {
		t.Fatalf("marshal message: %v", err)
	}
	if !strings.Contains(string(marshaled), `"lyon_thinking":"private replay scratchpad"`) {
		t.Fatalf("expected lyon_thinking in serialized Message for storage, got %s", marshaled)
	}

	var bodies []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bodyBytes, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(bodyBytes))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if strings.HasSuffix(r.URL.Path, "/responses") {
			_, _ = fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n")
			_, _ = fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":1,\"output_tokens\":1,\"total_tokens\":2}}}\n\n")
			return
		}
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	req := ChatRequest{
		Model: "m",
		Messages: []Message{
			{Role: "user", Content: "hi"},
			msg,
			{Role: "user", Content: "next"},
		},
	}

	for _, api := range []string{"chat", "responses"} {
		c := NewClient(srv.URL+"/v1", "k", api, "en")
		if _, err := c.StreamChat(context.Background(), req, nil); err != nil {
			t.Fatalf("%s StreamChat failed: %v", api, err)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 {
		t.Fatalf("got %d requests, want 2", len(bodies))
	}
	for i, body := range bodies {
		if strings.Contains(body, "lyon_thinking") || strings.Contains(body, "private replay scratchpad") {
			t.Errorf("request %d leaked lyon_thinking onto the wire: %s", i, body)
		}
	}
}
