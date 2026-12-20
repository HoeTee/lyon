package websearch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/king-ly01/lyon-core/internal/seams"
	"github.com/king-ly01/lyon-core/pkg/redact"
	xhtml "golang.org/x/net/html"
)

const defaultMaxFetchBytes int64 = 1 << 20 // 1 MiB

// Config configures the Control Plane WebSearchProvider.
type Config struct {
	Provider      string // empty or "auto" tries configured providers, then duckduckgo and wikipedia; mock is explicit only
	TavilyAPIKey  string
	TavilyURL     string
	BraveAPIKey   string
	BraveURL      string
	SearxngURL    string
	DuckDuckGoURL string
	BingURL       string
	WikipediaURL  string
	MaxFetchBytes int64
	HTTPTimeout   time.Duration
	MockHits      []seams.WebSearchHit

	// Optional test hooks (never set in production).
	SearchHTTPClient *http.Client
	FetchHTTPClient  *http.Client
	Resolver         *net.Resolver
}

// Service implements seams.WebSearchProvider inside Control Plane :8081.
type Service struct {
	cfg          Config
	searchClient *http.Client
	fetchClient  *http.Client
}

var _ seams.WebSearchProvider = (*Service)(nil)

// NewService constructs a WebSearchProvider with SSRF-protected FetchClean.
func NewService(cfg Config) *Service {
	if cfg.MaxFetchBytes <= 0 {
		cfg.MaxFetchBytes = defaultMaxFetchBytes
	}
	if cfg.HTTPTimeout <= 0 {
		cfg.HTTPTimeout = 20 * time.Second
	}
	if cfg.TavilyURL == "" {
		cfg.TavilyURL = "https://api.tavily.com/search"
	}
	if cfg.BraveURL == "" {
		cfg.BraveURL = "https://api.search.brave.com/res/v1/web/search"
	}
	if cfg.DuckDuckGoURL == "" {
		cfg.DuckDuckGoURL = "https://html.duckduckgo.com/html/"
	}
	if cfg.BingURL == "" {
		cfg.BingURL = "https://cn.bing.com/search"
	}
	if cfg.WikipediaURL == "" {
		cfg.WikipediaURL = "https://en.wikipedia.org/w/api.php"
	}
	sc := cfg.SearchHTTPClient
	if sc == nil {
		sc = NewSSRFProtectedClient(cfg.HTTPTimeout, cfg.Resolver)
	}
	fc := cfg.FetchHTTPClient
	if fc == nil {
		fc = NewSSRFProtectedClient(cfg.HTTPTimeout, cfg.Resolver)
	}
	return &Service{
		cfg:          cfg,
		searchClient: sc,
		fetchClient:  fc,
	}
}

func (s *Service) Search(ctx context.Context, req seams.WebSearchReq) ([]seams.WebSearchHit, error) {
	query := strings.TrimSpace(req.Query)
	if query == "" {
		return nil, errors.New("search query is required")
	}
	limit := req.MaxResults
	if limit <= 0 {
		limit = 5
	}
	if limit > 20 {
		limit = 20
	}

	provider := strings.ToLower(strings.TrimSpace(s.cfg.Provider))
	if provider == "mock" {
		hits := s.cfg.MockHits
		if len(hits) == 0 {
			hits = []seams.WebSearchHit{
				{Title: "Mock Result: " + query, URL: "https://example.com/search?q=" + url.QueryEscape(query), Snippet: "Mock search snippet for " + query},
			}
		}
		if len(hits) > limit {
			hits = hits[:limit]
		}
		out := make([]seams.WebSearchHit, len(hits))
		copy(out, hits)
		return out, nil
	}

	ctx, cancel := context.WithTimeout(ctx, s.cfg.HTTPTimeout)
	defer cancel()
	auto := provider == "" || provider == "auto"
	perProviderTimeout := 4 * time.Second
	if s.cfg.HTTPTimeout > 0 && s.cfg.HTTPTimeout < perProviderTimeout {
		perProviderTimeout = s.cfg.HTTPTimeout
	}
	var failures []error
	for _, p := range []struct {
		name, config string
		search       func(context.Context, string, int) ([]seams.WebSearchHit, error)
	}{
		{"tavily", s.cfg.TavilyAPIKey, s.searchTavily},
		{"brave", s.cfg.BraveAPIKey, s.searchBrave},
		{"searxng", s.cfg.SearxngURL, s.searchSearxng},
		{"duckduckgo", s.cfg.DuckDuckGoURL, s.searchDuckDuckGo},
		{"bing", s.cfg.BingURL, s.searchBing},
		{"wikipedia", s.cfg.WikipediaURL, s.searchWikipedia},
	} {
		if provider == p.name {
			return p.search(ctx, query, limit)
		}
		if !auto || strings.TrimSpace(p.config) == "" {
			continue
		}
		pctx, pcancel := context.WithTimeout(ctx, perProviderTimeout)
		hits, err := p.search(pctx, query, limit)
		pcancel()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err == nil && len(hits) > 0 {
			return hits, nil
		}
		if err == nil {
			err = errors.New("no results")
		}
		failures = append(failures, fmt.Errorf("%s: %w", p.name, err))
	}
	if len(failures) == 0 {
		return nil, fmt.Errorf("unsupported web search provider %q", provider)
	}
	return nil, errors.Join(failures...)
}

func (s *Service) searchTavily(ctx context.Context, query string, limit int) ([]seams.WebSearchHit, error) {
	body, err := json.Marshal(map[string]any{
		"api_key":     s.cfg.TavilyAPIKey,
		"query":       query,
		"max_results": limit,
	})
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, s.cfg.TavilyURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := s.searchClient.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("tavily HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out struct {
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content string `json:"content"`
		} `json:"results"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2*1024*1024)).Decode(&out); err != nil {
		return nil, err
	}
	hits := make([]seams.WebSearchHit, 0, len(out.Results))
	for _, r := range out.Results {
		hits = append(hits, seams.WebSearchHit{
			Title:   redact.Text(r.Title),
			URL:     r.URL,
			Snippet: redact.Text(r.Content),
		})
		if len(hits) >= limit {
			break
		}
	}
	return hits, nil
}

func (s *Service) searchBrave(ctx context.Context, query string, limit int) ([]seams.WebSearchHit, error) {
	u, err := url.Parse(s.cfg.BraveURL)
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("q", query)
	q.Set("count", fmt.Sprintf("%d", limit))
	u.RawQuery = q.Encode()

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Accept", "application/json")
	httpReq.Header.Set("X-Subscription-Token", s.cfg.BraveAPIKey)
	resp, err := s.searchClient.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("brave HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out struct {
		Web struct {
			Results []struct {
				Title       string `json:"title"`
				URL         string `json:"url"`
				Description string `json:"description"`
			} `json:"results"`
		} `json:"web"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2*1024*1024)).Decode(&out); err != nil {
		return nil, err
	}
	hits := make([]seams.WebSearchHit, 0, len(out.Web.Results))
	for _, r := range out.Web.Results {
		hits = append(hits, seams.WebSearchHit{
			Title:   redact.Text(r.Title),
			URL:     r.URL,
			Snippet: redact.Text(r.Description),
		})
		if len(hits) >= limit {
			break
		}
	}
	return hits, nil
}

func (s *Service) searchSearxng(ctx context.Context, query string, limit int) ([]seams.WebSearchHit, error) {
	base := strings.TrimRight(strings.TrimSpace(s.cfg.SearxngURL), "/")
	if !strings.HasSuffix(base, "/search") {
		base += "/search"
	}
	u, err := url.Parse(base)
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("q", query)
	q.Set("format", "json")
	u.RawQuery = q.Encode()

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Accept", "application/json")
	resp, err := s.searchClient.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("searxng HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out struct {
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content string `json:"content"`
		} `json:"results"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2*1024*1024)).Decode(&out); err != nil {
		return nil, err
	}
	hits := make([]seams.WebSearchHit, 0, len(out.Results))
	for _, r := range out.Results {
		hits = append(hits, seams.WebSearchHit{
			Title:   redact.Text(r.Title),
			URL:     r.URL,
			Snippet: redact.Text(r.Content),
		})
		if len(hits) >= limit {
			break
		}
	}
	return hits, nil
}

func (s *Service) keylessGET(ctx context.Context, endpoint string, params url.Values) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.URL.RawQuery = params.Encode()
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9,zh-CN;q=0.8")
	resp, err := s.searchClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 2<<20))
}

func (s *Service) searchBing(ctx context.Context, query string, limit int) ([]seams.WebSearchHit, error) {
	body, err := s.keylessGET(ctx, s.cfg.BingURL, url.Values{"q": {query}})
	if err != nil {
		return nil, err
	}
	doc, err := xhtml.Parse(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	var hits []seams.WebSearchHit
	for n := range doc.Descendants() {
		if n.Type != xhtml.ElementNode || n.Data != "li" {
			continue
		}
		var class string
		for _, attr := range n.Attr {
			if attr.Key == "class" {
				class = attr.Val
				break
			}
		}
		if !slices.Contains(strings.Fields(class), "b_algo") {
			continue
		}
		var title, href, snippet string
		for child := range n.Descendants() {
			if child.Type != xhtml.ElementNode {
				continue
			}
			if child.Data == "a" && href == "" && child.Parent != nil && child.Parent.Data == "h2" {
				for _, attr := range child.Attr {
					if attr.Key == "href" {
						href = strings.TrimSpace(attr.Val)
						break
					}
				}
				title = resultText(child)
			} else if child.Data == "p" && snippet == "" {
				snippet = resultText(child)
			}
		}
		if href == "" || title == "" {
			continue
		}
		if _, err := ValidateURL(href); err != nil {
			continue
		}
		hits = append(hits, seams.WebSearchHit{Title: title, URL: href, Snippet: snippet})
		if len(hits) == limit {
			break
		}
	}
	return hits, nil
}

func (s *Service) searchDuckDuckGo(ctx context.Context, query string, limit int) ([]seams.WebSearchHit, error) {
	body, err := s.keylessGET(ctx, s.cfg.DuckDuckGoURL, url.Values{"q": {query}})
	if err != nil {
		return nil, err
	}
	doc, err := xhtml.Parse(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	var hits []seams.WebSearchHit
	var current *seams.WebSearchHit
	for n := range doc.Descendants() {
		var class, href string
		for _, attr := range n.Attr {
			switch attr.Key {
			case "class":
				class = attr.Val
			case "href":
				href = attr.Val
			}
		}
		classes := strings.Fields(class)
		switch {
		case slices.Contains(classes, "result__a"):
			if len(hits) == limit {
				return hits, nil
			}
			current = nil
			u, err := url.Parse(href)
			if err != nil {
				continue
			}
			if target := u.Query().Get("uddg"); u.Path == "/l/" && target != "" {
				href = target
			}
			if _, err := ValidateURL(href); err != nil {
				continue
			}
			hits = append(hits, seams.WebSearchHit{Title: resultText(n), URL: href})
			current = &hits[len(hits)-1]
		case current != nil && slices.Contains(classes, "result__snippet"):
			current.Snippet = resultText(n)
		}
	}
	return hits, nil
}

func resultText(n *xhtml.Node) string {
	var text strings.Builder
	for child := range n.Descendants() {
		if child.Type == xhtml.TextNode {
			text.WriteString(child.Data)
		}
	}
	return redact.Text(strings.Join(strings.Fields(text.String()), " "))
}

func (s *Service) searchWikipedia(ctx context.Context, query string, limit int) ([]seams.WebSearchHit, error) {
	body, err := s.keylessGET(ctx, s.cfg.WikipediaURL, url.Values{
		"action": {"opensearch"}, "format": {"json"}, "search": {query}, "limit": {strconv.Itoa(limit)},
	})
	if err != nil {
		return nil, err
	}
	var fields []json.RawMessage
	var titles, snippets, urls []string
	if json.Unmarshal(body, &fields) != nil || len(fields) != 4 ||
		json.Unmarshal(fields[1], &titles) != nil || json.Unmarshal(fields[2], &snippets) != nil ||
		json.Unmarshal(fields[3], &urls) != nil || len(titles) != len(urls) {
		return nil, errors.New("invalid Wikipedia OpenSearch response")
	}
	var hits []seams.WebSearchHit
	for i, title := range titles {
		if _, err := ValidateURL(urls[i]); err != nil {
			continue
		}
		hit := seams.WebSearchHit{Title: redact.Text(title), URL: urls[i]}
		if i < len(snippets) {
			hit.Snippet = redact.Text(snippets[i])
		}
		hits = append(hits, hit)
		if len(hits) == limit {
			break
		}
	}
	return hits, nil
}

func (s *Service) FetchClean(ctx context.Context, rawURL string, maxBytes int64) (*seams.WebFetchResult, error) {
	u, err := ValidateURL(rawURL)
	if err != nil {
		return nil, err
	}
	if s.cfg.FetchHTTPClient == nil {
		// Pre-validate host before dialing as an immediate fast-fail guard.
		if _, err := CheckHostAllowed(ctx, s.cfg.Resolver, u.Hostname()); err != nil {
			return nil, err
		}
	}

	limit := maxBytes
	if limit <= 0 || limit > s.cfg.MaxFetchBytes {
		limit = s.cfg.MaxFetchBytes
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "LyonCore-WebFetch/1.0")
	req.Header.Set("Accept", "text/html, text/plain, application/json;q=0.9")

	resp, err := s.fetchClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	truncated := false
	if int64(len(raw)) > limit {
		raw = raw[:limit]
		truncated = true
	}

	ct := resp.Header.Get("Content-Type")
	text := string(raw)
	if isHTMLContent(ct, text) {
		text = StripHTML(text)
	}
	text = redact.Text(text)

	finalURL := u.String()
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	return &seams.WebFetchResult{
		URL:         finalURL,
		StatusCode:  resp.StatusCode,
		ContentType: ct,
		Body:        text,
		Truncated:   truncated,
	}, nil
}

var (
	reScriptStyle = regexp.MustCompile(`(?is)<(script|style|noscript|svg|head)\b[^>]*>.*?</(script|style|noscript|svg|head)>`)
	reHTMLComment = regexp.MustCompile(`(?s)<!--.*?-->`)
	reHTMLTag     = regexp.MustCompile(`(?s)<[^>]+>`)
	reMultiSpace  = regexp.MustCompile(`[ \t\r\f\v]+`)
	reMultiLine   = regexp.MustCompile(`\n{3,}`)
)

func isHTMLContent(contentType, body string) bool {
	ct := strings.ToLower(contentType)
	if strings.Contains(ct, "text/html") || strings.Contains(ct, "application/xhtml") {
		return true
	}
	trimmed := strings.TrimSpace(body)
	return strings.HasPrefix(strings.ToLower(trimmed), "<!doctype html") ||
		strings.HasPrefix(strings.ToLower(trimmed), "<html")
}

// StripHTML removes scripts/styles/comments/tags and collapses whitespace into clean text.
func StripHTML(in string) string {
	s := reScriptStyle.ReplaceAllString(in, " ")
	s = reHTMLComment.ReplaceAllString(s, " ")
	s = reHTMLTag.ReplaceAllString(s, "\n")
	s = html.UnescapeString(s)
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(reMultiSpace.ReplaceAllString(line, " "))
		if line != "" {
			out = append(out, line)
		}
	}
	return strings.TrimSpace(reMultiLine.ReplaceAllString(strings.Join(out, "\n"), "\n\n"))
}
