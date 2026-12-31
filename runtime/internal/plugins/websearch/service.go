package websearch

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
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
	"unicode/utf8"

	"github.com/king-ly01/lyon-core/internal/seams"
	"github.com/king-ly01/lyon-core/pkg/redact"
	xhtml "golang.org/x/net/html"
)

const (
	defaultMaxFetchBytes int64 = 1 << 20    // 1 MiB hard cap
	defaultCleanMaxBytes int64 = 24 * 1024  // 24 KiB default cleaned output cap
	minRawHTMLReadBytes  int64 = 512 * 1024 // 512 KiB raw HTML read window before readability

	defaultSearchLimit      = 10
	maxSearchLimit          = 20
	defaultProviderTimeout  = 8 * time.Second
	providerMergeWindow     = 150 * time.Millisecond
	jsShellRawHTMLThreshold = 15 * 1024
	jsShellCleanMDThreshold = 200

	chromeUserAgent      = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	chromeAcceptHeader   = "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,*/*;q=0.8"
	chromeAcceptLanguage = "en-US,en;q=0.9,zh-CN;q=0.8,zh;q=0.7"
	chromeAcceptEncoding = "gzip, deflate"
)

// BrowserFetcher is an optional headless browser fallback invoked when static HTTP fetch
// encounters 403/429 or returns a JS-rendered empty shell.
// FetchRendered returns (renderedHTML, finalURL, error).
type BrowserFetcher interface {
	FetchRendered(ctx context.Context, rawURL string) (string, string, error)
}

// SearchRequest aliases seams.WebSearchReq (with optional time_range and topic filters).
type SearchRequest = seams.WebSearchReq

// SearchHit aliases seams.WebSearchHit (with publication metadata and source provider).
type SearchHit = seams.WebSearchHit

// FetchPageResult aliases seams.WebFetchPageResult (pairing WebFetchResult with PageMetadata).
type FetchPageResult = seams.WebFetchPageResult

// Config configures the Control Plane WebSearchProvider.
type Config struct {
	Provider       string // empty or "auto" queries configured providers (in parallel when >1), then duckduckgo/bing; wikipedia and mock are explicit only
	TavilyAPIKey   string
	TavilyURL      string
	BraveAPIKey    string
	BraveURL       string
	SearxngURL     string
	DuckDuckGoURL  string
	BingURL        string
	WikipediaURL   string
	MaxFetchBytes  int64
	HTTPTimeout    time.Duration
	MockHits       []seams.WebSearchHit
	BrowserFetcher BrowserFetcher

	// Optional test hooks (never set in production).
	SearchHTTPClient *http.Client
	FetchHTTPClient  *http.Client
	Resolver         *net.Resolver
}

// Service implements seams.WebSearchProvider inside Control Plane :8081.
type Service struct {
	cfg            Config
	searchClient   *http.Client
	searxngClient  *http.Client
	fetchClient    *http.Client
	BrowserFetcher BrowserFetcher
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
		cfg.BingURL = "https://www.bing.com/search"
	}
	if cfg.WikipediaURL == "" {
		cfg.WikipediaURL = "https://en.wikipedia.org/w/api.php"
	}
	sc := cfg.SearchHTTPClient
	if sc == nil {
		sc = NewSSRFProtectedClient(cfg.HTTPTimeout, cfg.Resolver)
	}
	// Only the chart's fixed service may resolve to a private IP. Bypass
	// environment proxies and never follow redirects off the search endpoint.
	searxng := sc
	if cfg.SearxngURL == "http://lyon-searxng:8080" {
		searxng = &http.Client{
			Timeout:       cfg.HTTPTimeout,
			Transport:     &http.Transport{IdleConnTimeout: 90 * time.Second},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	fc := cfg.FetchHTTPClient
	if fc == nil {
		fc = NewSSRFProtectedClient(cfg.HTTPTimeout, cfg.Resolver)
	}
	return &Service{
		cfg:            cfg,
		searchClient:   sc,
		searxngClient:  searxng,
		fetchClient:    fc,
		BrowserFetcher: cfg.BrowserFetcher,
	}
}

func (s *Service) Search(ctx context.Context, req seams.WebSearchReq) ([]seams.WebSearchHit, error) {
	hits, err := s.SearchWithOptions(ctx, req)
	if err != nil {
		return nil, err
	}
	out := make([]seams.WebSearchHit, 0, len(hits))
	for _, h := range hits {
		snippet := h.Snippet
		if h.PublishedDate != "" {
			if snippet != "" {
				snippet = fmt.Sprintf("[%s] %s", h.PublishedDate, snippet)
			} else {
				snippet = fmt.Sprintf("[%s]", h.PublishedDate)
			}
		}
		out = append(out, seams.WebSearchHit{
			Title:         h.Title,
			URL:           h.URL,
			Snippet:       snippet,
			PublishedDate: h.PublishedDate,
			Provider:      h.Provider,
		})
	}
	return out, nil
}

type searchProviderEntry struct {
	name   string
	config string
	fetch  func(context.Context, SearchRequest, int) ([]SearchHit, error)
}

func (p searchProviderEntry) search(ctx context.Context, req SearchRequest, limit int) ([]SearchHit, error) {
	hits, err := p.fetch(ctx, req, limit)
	return slices.DeleteFunc(hits, func(h SearchHit) bool {
		return strings.TrimSpace(h.URL) == "" && strings.TrimSpace(h.Title) == "" && strings.TrimSpace(h.Snippet) == ""
	}), err
}

// SearchWithOptions executes web search with optional TimeRange ("day"|"week"|"month"|"year")
// and Topic ("general"|"news"), querying multiple configured providers in parallel with
// canonical URL deduplication while never silently falling back to Wikipedia.
func (s *Service) SearchWithOptions(ctx context.Context, req SearchRequest) ([]SearchHit, error) {
	query := strings.TrimSpace(req.Query)
	if query == "" {
		return nil, errors.New("search query is required")
	}
	req.Query = query
	req.TimeRange = normalizeTimeRange(req.TimeRange)
	req.Topic = normalizeTopic(req.Topic)

	limit := req.MaxResults
	if limit <= 0 {
		limit = defaultSearchLimit
	}
	if limit > maxSearchLimit {
		limit = maxSearchLimit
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
		out := make([]SearchHit, 0, len(hits))
		for _, h := range hits {
			out = append(out, SearchHit{
				Title:    h.Title,
				URL:      h.URL,
				Snippet:  h.Snippet,
				Provider: "mock",
			})
		}
		return out, nil
	}

	// Search shares one deadline across all attempts; page fetches retain HTTPTimeout.
	ctx, cancel := context.WithTimeout(ctx, min(s.cfg.HTTPTimeout, defaultProviderTimeout))
	defer cancel()

	configuredProviders := []searchProviderEntry{
		{"tavily", s.cfg.TavilyAPIKey, s.searchTavily},
		{"brave", s.cfg.BraveAPIKey, s.searchBrave},
		{"searxng", s.cfg.SearxngURL, s.searchSearxng},
	}
	keylessProviders := []searchProviderEntry{
		{"duckduckgo", s.cfg.DuckDuckGoURL, s.searchDuckDuckGo},
		{"bing", s.cfg.BingURL, s.searchBing},
	}
	explicitOnlyProviders := []searchProviderEntry{
		{"wikipedia", s.cfg.WikipediaURL, s.searchWikipedia},
	}

	auto := provider == "" || provider == "auto"
	if !auto {
		all := append(append([]searchProviderEntry{}, configuredProviders...), keylessProviders...)
		all = append(all, explicitOnlyProviders...)
		for _, p := range all {
			if provider == p.name {
				hits, err := p.search(ctx, req, limit)
				if err != nil {
					return nil, err
				}
				return mergeSearchHits([][]SearchHit{hits}, limit), nil
			}
		}
		return nil, fmt.Errorf("unsupported web search provider %q", provider)
	}

	var activeConfigured []searchProviderEntry
	for _, p := range configuredProviders {
		if strings.TrimSpace(p.config) != "" {
			activeConfigured = append(activeConfigured, p)
		}
	}

	var failures []error

	// Reserve half the remaining budget for keyless fallback, even with a short caller deadline.
	deadline, _ := ctx.Deadline()
	if len(activeConfigured) > 0 {
		hits, errs := searchConfigured(ctx, activeConfigured, req, limit, time.Until(deadline)/2)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if len(hits) > 0 {
			return hits, nil
		}
		failures = append(failures, errs...)
	}

	// Keyless fallback: DuckDuckGo then Bing. NEVER silently fall back to Wikipedia.
	for i, p := range keylessProviders {
		if strings.TrimSpace(p.config) == "" {
			continue
		}
		budget := time.Until(deadline) / time.Duration(len(keylessProviders)-i)
		pctx, pcancel := context.WithTimeout(ctx, budget)
		hits, err := p.search(pctx, req, limit)
		pcancel()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err == nil && len(hits) > 0 {
			return mergeSearchHits([][]SearchHit{hits}, limit), nil
		}
		if err == nil {
			err = errors.New("no results")
		}
		failures = append(failures, fmt.Errorf("%s: %w", p.name, err))
	}

	if len(failures) == 0 {
		return nil, errors.New("no web search providers configured")
	}
	return nil, errors.Join(failures...)
}

// Merge near-simultaneous hits in provider order without waiting for stragglers.
func searchConfigured(parent context.Context, providers []searchProviderEntry, req SearchRequest, limit int, budget time.Duration) ([]SearchHit, []error) {
	ctx, cancel := context.WithTimeout(parent, budget)
	defer cancel()
	type result struct {
		index int
		hits  []SearchHit
		err   error
	}
	done := make(chan result, len(providers))
	for i, p := range providers {
		go func() {
			hits, err := p.search(ctx, req, limit)
			done <- result{i, hits, err}
		}()
	}
	lists := make([][]SearchHit, len(providers))
	var failures []error
	var cutoff <-chan time.Time
	for range providers {
		select {
		case r := <-done:
			if r.err != nil || len(r.hits) == 0 {
				if r.err == nil {
					r.err = errors.New("no results")
				}
				failures = append(failures, fmt.Errorf("%s: %w", providers[r.index].name, r.err))
				continue
			}
			lists[r.index] = r.hits
			if cutoff == nil {
				cutoff = time.After(providerMergeWindow)
			}
		case <-cutoff:
			return mergeSearchHits(lists, limit), nil
		case <-ctx.Done():
			return mergeSearchHits(lists, limit), append(failures, ctx.Err())
		}
	}
	return mergeSearchHits(lists, limit), failures
}

func normalizeTimeRange(tr string) string {
	switch strings.ToLower(strings.TrimSpace(tr)) {
	case "day", "week", "month", "year":
		return strings.ToLower(strings.TrimSpace(tr))
	default:
		return ""
	}
}

func normalizeTopic(topic string) string {
	switch strings.ToLower(strings.TrimSpace(topic)) {
	case "general", "news":
		return strings.ToLower(strings.TrimSpace(topic))
	default:
		return ""
	}
}

func mergeSearchHits(providerLists [][]SearchHit, limit int) []SearchHit {
	maxLen := 0
	for _, list := range providerLists {
		if len(list) > maxLen {
			maxLen = len(list)
		}
	}
	if maxLen == 0 {
		return nil
	}

	merged := make([]SearchHit, 0, min(maxLen*len(providerLists), limit))
	indexByCanon := make(map[string]int)

	// Round-robin interleave so every provider contributes top-ranked hits deterministically.
	for rank := 0; rank < maxLen; rank++ {
		for _, list := range providerLists {
			if rank >= len(list) {
				continue
			}
			hit := list[rank]
			key := canonicalizeURL(hit.URL)
			if key == "" {
				key = strings.ToLower(strings.TrimSpace(hit.Title))
			}
			if idx, exists := indexByCanon[key]; exists {
				if merged[idx].PublishedDate == "" && hit.PublishedDate != "" {
					merged[idx].PublishedDate = hit.PublishedDate
				}
				if merged[idx].Snippet == "" && hit.Snippet != "" {
					merged[idx].Snippet = hit.Snippet
				}
				if merged[idx].Title == "" && hit.Title != "" {
					merged[idx].Title = hit.Title
				}
				continue
			}
			indexByCanon[key] = len(merged)
			merged = append(merged, hit)
		}
	}

	if limit > 0 && len(merged) > limit {
		merged = merged[:limit]
	}
	return merged
}

func canonicalizeURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return strings.ToLower(trimmed)
	}
	host := strings.ToLower(u.Hostname())
	host = strings.TrimPrefix(host, "www.")
	port := u.Port()
	if (strings.EqualFold(u.Scheme, "http") && port == "80") ||
		(strings.EqualFold(u.Scheme, "https") && port == "443") {
		port = ""
	}
	if port != "" {
		host = host + ":" + port
	}
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	} else if len(path) > 1 {
		path = strings.TrimRight(path, "/")
	}
	q := u.Query()
	for k := range q {
		lk := strings.ToLower(k)
		if strings.HasPrefix(lk, "utm_") || lk == "fbclid" || lk == "gclid" ||
			lk == "mc_cid" || lk == "mc_eid" || lk == "ref" || lk == "si" {
			q.Del(k)
		}
	}
	canon := host + path
	if enc := q.Encode(); enc != "" {
		canon += "?" + enc
	}
	return canon
}

func (s *Service) searchTavily(ctx context.Context, req SearchRequest, limit int) ([]SearchHit, error) {
	payload := map[string]any{
		"api_key":     s.cfg.TavilyAPIKey,
		"query":       req.Query,
		"max_results": limit,
	}
	if req.TimeRange != "" {
		payload["time_range"] = req.TimeRange
	}
	if req.Topic != "" {
		payload["topic"] = req.Topic
	}
	body, err := json.Marshal(payload)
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
			Title         string `json:"title"`
			URL           string `json:"url"`
			Content       string `json:"content"`
			PublishedDate string `json:"published_date"`
		} `json:"results"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2*1024*1024)).Decode(&out); err != nil {
		return nil, err
	}
	hits := make([]SearchHit, 0, len(out.Results))
	for _, r := range out.Results {
		hits = append(hits, SearchHit{
			Title:         redact.Text(r.Title),
			URL:           r.URL,
			Snippet:       redact.Text(r.Content),
			PublishedDate: strings.TrimSpace(r.PublishedDate),
			Provider:      "tavily",
		})
		if len(hits) >= limit {
			break
		}
	}
	return hits, nil
}

func (s *Service) searchBrave(ctx context.Context, req SearchRequest, limit int) ([]SearchHit, error) {
	u, err := url.Parse(s.cfg.BraveURL)
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("q", req.Query)
	q.Set("count", fmt.Sprintf("%d", limit))
	switch req.TimeRange {
	case "day":
		q.Set("freshness", "pd")
	case "week":
		q.Set("freshness", "pw")
	case "month":
		q.Set("freshness", "pm")
	case "year":
		q.Set("freshness", "py")
	}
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
				PageAge     string `json:"page_age"`
				Age         string `json:"age"`
			} `json:"results"`
		} `json:"web"`
		News struct {
			Results []struct {
				Title       string `json:"title"`
				URL         string `json:"url"`
				Description string `json:"description"`
				PageAge     string `json:"page_age"`
				Age         string `json:"age"`
			} `json:"results"`
		} `json:"news"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2*1024*1024)).Decode(&out); err != nil {
		return nil, err
	}
	hits := make([]SearchHit, 0, len(out.Web.Results)+len(out.News.Results))
	appendBrave := func(title, link, desc, pageAge, age string) {
		if len(hits) >= limit {
			return
		}
		pub := strings.TrimSpace(pageAge)
		if pub == "" {
			pub = strings.TrimSpace(age)
		}
		hits = append(hits, SearchHit{
			Title:         redact.Text(title),
			URL:           link,
			Snippet:       redact.Text(desc),
			PublishedDate: pub,
			Provider:      "brave",
		})
	}
	if req.Topic == "news" {
		for _, r := range out.News.Results {
			appendBrave(r.Title, r.URL, r.Description, r.PageAge, r.Age)
		}
	}
	for _, r := range out.Web.Results {
		appendBrave(r.Title, r.URL, r.Description, r.PageAge, r.Age)
	}
	if req.Topic != "news" {
		for _, r := range out.News.Results {
			appendBrave(r.Title, r.URL, r.Description, r.PageAge, r.Age)
		}
	}
	return hits, nil
}

func (s *Service) searchSearxng(ctx context.Context, req SearchRequest, limit int) ([]SearchHit, error) {
	base := strings.TrimRight(strings.TrimSpace(s.cfg.SearxngURL), "/")
	if !strings.HasSuffix(base, "/search") {
		base += "/search"
	}
	u, err := url.Parse(base)
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("q", req.Query)
	q.Set("format", "json")
	if req.TimeRange != "" {
		q.Set("time_range", req.TimeRange)
	}
	if req.Topic == "news" {
		q.Set("categories", "news")
	}
	u.RawQuery = q.Encode()

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Accept", "application/json")
	resp, err := s.searxngClient.Do(httpReq)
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
			Title         string `json:"title"`
			URL           string `json:"url"`
			Content       string `json:"content"`
			PublishedDate string `json:"publishedDate"`
			PubDate       string `json:"pubdate"`
		} `json:"results"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2*1024*1024)).Decode(&out); err != nil {
		return nil, err
	}
	hits := make([]SearchHit, 0, len(out.Results))
	for _, r := range out.Results {
		pub := strings.TrimSpace(r.PublishedDate)
		if pub == "" {
			pub = strings.TrimSpace(r.PubDate)
		}
		hits = append(hits, SearchHit{
			Title:         redact.Text(r.Title),
			URL:           r.URL,
			Snippet:       redact.Text(r.Content),
			PublishedDate: pub,
			Provider:      "searxng",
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
	setBrowserHeaders(req)
	resp, err := s.searchClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	raw, _, err := readDecodedBody(resp, 2<<20)
	return raw, err
}

func (s *Service) searchBing(ctx context.Context, req SearchRequest, limit int) ([]SearchHit, error) {
	params := url.Values{"q": {req.Query}}
	body, err := s.keylessGET(ctx, s.cfg.BingURL, params)
	if err != nil {
		return nil, err
	}
	doc, err := xhtml.Parse(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	var hits []SearchHit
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
		hits = append(hits, SearchHit{Title: title, URL: href, Snippet: snippet, Provider: "bing"})
		if len(hits) == limit {
			break
		}
	}
	return hits, nil
}

func (s *Service) searchDuckDuckGo(ctx context.Context, req SearchRequest, limit int) ([]SearchHit, error) {
	params := url.Values{"q": {req.Query}}
	switch req.TimeRange {
	case "day":
		params.Set("df", "d")
	case "week":
		params.Set("df", "w")
	case "month":
		params.Set("df", "m")
	case "year":
		params.Set("df", "y")
	}
	body, err := s.keylessGET(ctx, s.cfg.DuckDuckGoURL, params)
	if err != nil {
		return nil, err
	}
	doc, err := xhtml.Parse(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	var hits []SearchHit
	var current *SearchHit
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
			hits = append(hits, SearchHit{Title: resultText(n), URL: href, Provider: "duckduckgo"})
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

func (s *Service) searchWikipedia(ctx context.Context, req SearchRequest, limit int) ([]SearchHit, error) {
	body, err := s.keylessGET(ctx, s.cfg.WikipediaURL, url.Values{
		"action": {"opensearch"}, "format": {"json"}, "search": {req.Query}, "limit": {strconv.Itoa(limit)},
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
	var hits []SearchHit
	for i, title := range titles {
		if _, err := ValidateURL(urls[i]); err != nil {
			continue
		}
		hit := SearchHit{Title: redact.Text(title), URL: urls[i], Provider: "wikipedia"}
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

func setBrowserHeaders(req *http.Request) {
	req.Header.Set("User-Agent", chromeUserAgent)
	req.Header.Set("Accept", chromeAcceptHeader)
	req.Header.Set("Accept-Language", chromeAcceptLanguage)
	req.Header.Set("Accept-Encoding", chromeAcceptEncoding)
	req.Header.Set("Upgrade-Insecure-Requests", "1")
	req.Header.Set("Sec-Fetch-Dest", "document")
	req.Header.Set("Sec-Fetch-Mode", "navigate")
	req.Header.Set("Sec-Fetch-Site", "none")
}

func readDecodedBody(resp *http.Response, limit int64) ([]byte, bool, error) {
	enc := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Encoding")))
	// Cap raw compressed input to defend against decompression bombs.
	compressedCap := limit * 4
	if compressedCap < 2<<20 {
		compressedCap = 2 << 20
	}
	var reader io.Reader = resp.Body
	switch enc {
	case "gzip", "x-gzip":
		gz, err := gzip.NewReader(io.LimitReader(resp.Body, compressedCap))
		if err != nil {
			return nil, false, fmt.Errorf("gunzip response: %w", err)
		}
		defer gz.Close()
		reader = gz
	case "deflate":
		rawCompressed, err := io.ReadAll(io.LimitReader(resp.Body, compressedCap))
		if err != nil {
			return nil, false, err
		}
		if zr, zErr := zlib.NewReader(bytes.NewReader(rawCompressed)); zErr == nil {
			defer zr.Close()
			reader = zr
		} else {
			fr := flate.NewReader(bytes.NewReader(rawCompressed))
			defer fr.Close()
			reader = fr
		}
	}

	raw, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, false, err
	}
	if int64(len(raw)) > limit {
		return raw[:limit], true, nil
	}
	return raw, false, nil
}

func (s *Service) FetchClean(ctx context.Context, rawURL string, maxBytes int64) (*seams.WebFetchResult, error) {
	page, err := s.FetchPage(ctx, rawURL, maxBytes)
	if err != nil {
		return nil, err
	}
	return &page.WebFetchResult, nil
}

// FetchPage performs an SSRF-protected fetch, transparently decompresses gzip/deflate,
// runs Readability + Markdown extraction on HTML (leaving plain text/JSON/XML raw),
// optionally falls back to BrowserFetcher on 403/429 or JS-rendered empty shells,
// redacts secrets, and enforces the output size cap.
func (s *Service) FetchPage(ctx context.Context, rawURL string, maxBytes int64) (*FetchPageResult, error) {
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

	outputLimit := maxBytes
	if outputLimit <= 0 {
		outputLimit = defaultCleanMaxBytes
	}
	if outputLimit > s.cfg.MaxFetchBytes {
		outputLimit = s.cfg.MaxFetchBytes
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	setBrowserHeaders(req)

	resp, err := s.fetchClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	ct := resp.Header.Get("Content-Type")
	rawReadLimit := outputLimit
	if !isExplicitNonHTMLContentType(ct) {
		if rawReadLimit < minRawHTMLReadBytes {
			rawReadLimit = minRawHTMLReadBytes
		}
		if s.cfg.MaxFetchBytes > 0 && rawReadLimit > s.cfg.MaxFetchBytes {
			rawReadLimit = s.cfg.MaxFetchBytes
		}
	}

	raw, rawTruncated, err := readDecodedBody(resp, rawReadLimit)
	if err != nil {
		return nil, err
	}

	finalURL := u.String()
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}

	statusCode := resp.StatusCode
	rawText := string(raw)
	isHTML := isHTMLContent(ct, rawText)

	var (
		cleanMD string
		meta    PageMetadata
	)
	if isHTML {
		if md, m, parseErr := ExtractReadableMarkdown(rawText, finalURL); parseErr == nil {
			cleanMD = md
			meta = m
		} else {
			cleanMD = StripHTML(rawText)
		}
	}

	// Optional headless browser fallback on 403/429 or JS-rendered empty shell.
	browser := s.BrowserFetcher
	if browser == nil {
		browser = s.cfg.BrowserFetcher
	}
	needsBrowser := browser != nil && (statusCode == http.StatusForbidden ||
		statusCode == http.StatusTooManyRequests ||
		(isHTML && len(raw) > jsShellRawHTMLThreshold && len(strings.TrimSpace(cleanMD)) < jsShellCleanMDThreshold))

	if needsBrowser {
		renderedHTML, renderedURL, bErr := browser.FetchRendered(ctx, finalURL)
		if bErr == nil && strings.TrimSpace(renderedHTML) != "" {
			if strings.TrimSpace(renderedURL) != "" {
				finalURL = strings.TrimSpace(renderedURL)
			}
			if md, m, parseErr := ExtractReadableMarkdown(renderedHTML, finalURL); parseErr == nil {
				cleanMD = md
				meta = m
			} else {
				cleanMD = StripHTML(renderedHTML)
			}
			isHTML = true
			if statusCode == http.StatusForbidden || statusCode == http.StatusTooManyRequests {
				statusCode = http.StatusOK
			}
			if ct == "" {
				ct = "text/html; charset=utf-8"
			}
			rawTruncated = false
		}
	}

	var text string
	if isHTML {
		meta.Title = redact.Text(meta.Title)
		meta.Author = redact.Text(meta.Author)
		meta.Description = redact.Text(meta.Description)
		text = FormatMetadataHeader(meta) + cleanMD
	} else {
		text = rawText
	}

	text = redact.Text(text)
	text, outTruncated := truncateUTF8Bytes(text, outputLimit)

	return &FetchPageResult{
		WebFetchResult: seams.WebFetchResult{
			URL:         finalURL,
			StatusCode:  statusCode,
			ContentType: ct,
			Body:        text,
			Truncated:   rawTruncated || outTruncated,
		},
		Metadata: meta,
	}, nil
}

func truncateUTF8Bytes(s string, maxBytes int64) (string, bool) {
	if maxBytes <= 0 || int64(len(s)) <= maxBytes {
		return s, false
	}
	i := int(maxBytes)
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i], true
}

var (
	reScriptStyle = regexp.MustCompile(`(?is)<(script|style|noscript|svg|head)\b[^>]*>.*?</(script|style|noscript|svg|head)>`)
	reHTMLComment = regexp.MustCompile(`(?s)<!--.*?-->`)
	reHTMLTag     = regexp.MustCompile(`(?s)<[^>]+>`)
	reMultiSpace  = regexp.MustCompile(`[ \t\r\f\v]+`)
	reMultiLine   = regexp.MustCompile(`\n{3,}`)
)

func isExplicitNonHTMLContentType(contentType string) bool {
	ct := strings.ToLower(strings.TrimSpace(contentType))
	if ct == "" {
		return false
	}
	if strings.Contains(ct, "text/html") || strings.Contains(ct, "application/xhtml") {
		return false
	}
	return strings.Contains(ct, "application/json") ||
		strings.Contains(ct, "text/plain") ||
		strings.Contains(ct, "application/xml") ||
		strings.Contains(ct, "text/xml") ||
		strings.Contains(ct, "text/markdown") ||
		strings.Contains(ct, "text/csv") ||
		strings.Contains(ct, "application/yaml")
}

func isHTMLContent(contentType, body string) bool {
	ct := strings.ToLower(contentType)
	if strings.Contains(ct, "text/html") || strings.Contains(ct, "application/xhtml") {
		return true
	}
	if isExplicitNonHTMLContentType(contentType) {
		return false
	}
	trimmed := strings.TrimSpace(body)
	lower := strings.ToLower(trimmed)
	return strings.HasPrefix(lower, "<!doctype html") ||
		strings.HasPrefix(lower, "<html")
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
