package websearch

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/king-ly01/lyon-core/internal/seams"
)

// FetchReq aliases seams.WebFetchReq for Control Plane :8081 /internal/v1/web/fetch.
type FetchReq = seams.WebFetchReq

// GatewayClient implements seams.WebSearchProvider by calling Control Plane :8081
// so Brain holds zero web search API keys and has zero direct internet egress.
type GatewayClient struct {
	BaseURL       string
	InternalToken string
	HTTPClient    *http.Client
}

var _ seams.WebSearchProvider = (*GatewayClient)(nil)

// NewGatewayClient creates a Brain-side web search/fetch client targeting Control Plane :8081.
func NewGatewayClient(baseURL, internalToken string) *GatewayClient {
	return &GatewayClient{
		BaseURL:       strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		InternalToken: strings.TrimSpace(internalToken),
		HTTPClient:    &http.Client{Timeout: 30 * time.Second},
	}
}

func (g *GatewayClient) httpClient() *http.Client {
	if g.HTTPClient != nil {
		return g.HTTPClient
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func (g *GatewayClient) Search(ctx context.Context, req seams.WebSearchReq) ([]seams.WebSearchHit, error) {
	return g.SearchWithOptions(ctx, req)
}

func (g *GatewayClient) SearchWithOptions(ctx context.Context, req seams.WebSearchReq) ([]seams.WebSearchHit, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, g.BaseURL+"/internal/v1/web/search", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if g.InternalToken != "" {
		httpReq.Header.Set("X-Internal-Token", g.InternalToken)
	}
	resp, err := g.httpClient().Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("gateway web search HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return nil, err
	}
	var wrapped struct {
		Hits []seams.WebSearchHit `json:"hits"`
	}
	if err := json.Unmarshal(raw, &wrapped); err == nil && wrapped.Hits != nil {
		return wrapped.Hits, nil
	}
	var direct []seams.WebSearchHit
	if err := json.Unmarshal(raw, &direct); err != nil {
		return nil, fmt.Errorf("decode gateway web search: %w", err)
	}
	return direct, nil
}

func (g *GatewayClient) FetchClean(ctx context.Context, rawURL string, maxBytes int64) (*seams.WebFetchResult, error) {
	page, err := g.FetchPage(ctx, rawURL, maxBytes)
	if err != nil {
		return nil, err
	}
	return &page.WebFetchResult, nil
}

func (g *GatewayClient) FetchPage(ctx context.Context, rawURL string, maxBytes int64) (*seams.WebFetchPageResult, error) {
	payload, err := json.Marshal(FetchReq{URL: rawURL, MaxBytes: maxBytes})
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, g.BaseURL+"/internal/v1/web/fetch", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if g.InternalToken != "" {
		httpReq.Header.Set("X-Internal-Token", g.InternalToken)
	}
	resp, err := g.httpClient().Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusForbidden {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("%w: %s", seams.ErrForbidden, strings.TrimSpace(string(raw)))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("gateway web fetch HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var res seams.WebFetchPageResult
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4*1024*1024)).Decode(&res); err != nil {
		return nil, fmt.Errorf("decode gateway web fetch: %w", err)
	}
	return &res, nil
}
