package websearch

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/internal/seams"
	"github.com/king-ly01/lyon-core/pkg/redact"
)

func TestInternationalBingDefault(t *testing.T) {
	if got := NewService(Config{}).cfg.BingURL; got != "https://www.bing.com/search" {
		t.Fatalf("unexpected Bing endpoint %q", got)
	}
}

func TestChartSearxng(t *testing.T) {
	const endpoint = "http://lyon-searxng:8080"
	svc := NewService(Config{Provider: "searxng", SearxngURL: endpoint, BingURL: "http://10.0.0.1/"})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "lyon-searxng:8080" || r.URL.Path != "/search" || r.URL.Query().Get("format") != "json" {
			t.Error("unexpected search request or followed redirect")
			return
		}
		if r.URL.Query().Get("q") == "redirect" {
			http.Redirect(w, r, "/other", http.StatusFound)
			return
		}
		io.WriteString(w, `{"results":[{"title":"Result","url":"https://example.org"}]}`)
	}))
	defer srv.Close()
	tr, ok := svc.searxngClient.Transport.(*http.Transport)
	if !ok || tr.Proxy != nil {
		t.Fatal("chart service must use direct transport")
	}
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr != "lyon-searxng:8080" {
			t.Error("unexpected destination")
		}
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}
	ctx := context.Background()
	hits, err := svc.Search(ctx, SearchRequest{Query: "test"})
	if err != nil || len(hits) != 1 || hits[0].Provider != "searxng" {
		t.Fatalf("chart search: %v, %v", hits, err)
	}
	if _, err := svc.Search(ctx, SearchRequest{Query: "redirect"}); err == nil || !strings.Contains(err.Error(), "HTTP 302") {
		t.Fatalf("expected redirect rejection, got %v", err)
	}
	if _, err := svc.searchBing(ctx, SearchRequest{Query: "test"}, 1); !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("Bing lost SSRF protection: %v", err)
	}
	for _, other := range []string{endpoint + "/other", "http://lyon-searxng:8081", "http://other:8080", "https://lyon-searxng:8080"} {
		s := NewService(Config{SearxngURL: other})
		if s.searxngClient != s.searchClient {
			t.Errorf("unexpected exception for %s", other)
		}
	}
	private := NewService(Config{Provider: "searxng", SearxngURL: "http://10.0.0.1:8080"})
	if _, err := private.Search(ctx, SearchRequest{Query: "test"}); !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("expected private address rejection, got %v", err)
	}
}

func TestSSRFBlocking(t *testing.T) {
	svc := NewService(Config{Provider: "mock"})
	ctx := context.Background()

	blockedURLs := []string{
		"http://127.0.0.1/admin",
		"http://127.0.0.1:8080/healthz",
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.1/internal",
		"http://172.16.0.1/secret",
		"http://192.168.1.1/router",
		"http://100.64.0.1/cgnat",
		"http://0.0.0.0/",
		"http://[::1]/",
		"http://[fe80::1]/",
		"http://[fc00::1]/",
		"http://[::ffff:127.0.0.1]/",
		"http://localhost/secret",
		"file:///etc/passwd",
		"gopher://127.0.0.1:6379/_INFO",
		"ftp://example.com/file",
	}

	for _, u := range blockedURLs {
		_, err := svc.FetchClean(ctx, u, 4096)
		if err == nil {
			t.Errorf("expected SSRF block for %q, got nil error", u)
			continue
		}
		if !errors.Is(err, ErrSSRFBlocked) || !errors.Is(err, seams.ErrForbidden) {
			t.Errorf("expected ErrSSRFBlocked/ErrForbidden for %q, got %v", u, err)
		}
	}
}

func TestFetchCleanHTMLStrippingRedactionAndSizeCap(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html>
<html>
<head><title>Secret Page</title><script>alert("xss")</script><style>body{color:red}</style></head>
<body>
  <h1>Hello World</h1>
  <p>Token is sk-proj-1234567890abcdef1234567890 and more text ` + strings.Repeat("A", 500) + `</p>
</body>
</html>`))
	}))
	defer srv.Close()

	// Inject srv.Client() ONLY for this valid-content test to exercise HTML cleaning, redaction, and size cap.
	svc := NewService(Config{
		Provider:        "mock",
		FetchHTTPClient: srv.Client(),
	})

	ctx := context.Background()
	res, err := svc.FetchClean(ctx, srv.URL, 1024*1024)
	if err != nil {
		t.Fatalf("FetchClean failed: %v", err)
	}
	if res.StatusCode != 200 || res.Truncated {
		t.Fatalf("unexpected status/truncated: %+v", res)
	}
	if strings.Contains(res.Body, "alert(") || strings.Contains(res.Body, "<script>") || strings.Contains(res.Body, "color:red") {
		t.Fatalf("HTML script/style not stripped: %q", res.Body)
	}
	if !strings.Contains(res.Body, "Hello World") {
		t.Fatalf("expected body text missing: %q", res.Body)
	}
	if strings.Contains(res.Body, "sk-proj-1234567890abcdef1234567890") || !strings.Contains(res.Body, redact.Placeholder) {
		t.Fatalf("expected secret to be redacted: %q", res.Body)
	}

	// Size cap truncation
	small, err := svc.FetchClean(ctx, srv.URL, 120)
	if err != nil {
		t.Fatalf("FetchClean small cap failed: %v", err)
	}
	if !small.Truncated {
		t.Fatalf("expected Truncated=true for 120 byte cap")
	}
	if len(small.Body) > 120 {
		t.Fatalf("expected Body <= 120 bytes, got %d", len(small.Body))
	}
}

func TestReadabilityStrippingMarkdownAndMetadata(t *testing.T) {
	rawHTML := `<!doctype html>
<html>
<head>
  <title>Fallback Title | Tech Blog</title>
  <meta property="og:title" content="OG Title">
  <meta property="article:published_time" content="2026-03-10T08:00:00Z">
  <meta name="author" content="Meta Author">
  <meta name="description" content="Deep dive into Go 1.24 features.">
  <link rel="canonical" href="/posts/go-124-deep-dive">
  <script type="application/ld+json">
  {
    "@context": "https://schema.org",
    "@type": "TechArticle",
    "headline": "Go 1.24 Release Deep Dive",
    "datePublished": "2026-03-12T10:30:00Z",
    "author": [{"@type": "Person", "name": "Alice Smith"}, {"@type": "Person", "name": "Bob Jones"}]
  }
  </script>
  <style>.hero { display: flex; }</style>
  <script>console.log("tracking-script-noise");</script>
</head>
<body>
  <header><span>SITE_HEADER_NOISE</span></header>
  <nav><a href="/home">NAV_HOME_NOISE</a><a href="/pricing">NAV_PRICING_NOISE</a></nav>
  <div class="cookie-banner">COOKIE_CONSENT_NOISE Accept all cookies</div>
  <div class="ad-slot">SPONSORED_AD_NOISE Buy now!</div>
  <div style="display: none">HIDDEN_TEXT_NOISE</div>
  <noscript>NOSCRIPT_NOISE</noscript>
  <svg><text>SVG_NOISE</text></svg>
  <aside>SIDEBAR_NOISE</aside>
  <main>
    <h1>Go 1.24 Release Deep Dive</h1>
    <p>This comprehensive engineering report examines the major improvements landed in Go 1.24, including filesystem traversal isolation via <code>os.Root</code>, faster Swiss-table maps, and improved runtime performance across multi-core Linux deployments. Read the <a href="/docs/os-root">official os.Root guide</a> or the <a href="https://go.dev/doc/go1.24">release notes</a> and ignore <a href="javascript:void(0)">JS Link</a>.</p>
    <h2>Benchmark Comparison</h2>
    <table>
      <thead>
        <tr><th>Benchmark</th><th>Go 1.23</th><th>Go 1.24</th></tr>
      </thead>
      <tbody>
        <tr><td>MapLookup</td><td>18.2 ns/op</td><td>12.1 ns/op</td></tr>
        <tr><td>RootOpen</td><td>N/A</td><td>450 ns/op</td></tr>
      </tbody>
    </table>
    <h3>Code Example</h3>
    <pre><code class="language-go">root, err := os.OpenRoot("/workspace")
if err != nil {
    panic(err)
}</code></pre>
    <blockquote>
      <p>Security boundaries should be enforced by the OS kernel whenever possible.</p>
    </blockquote>
    <ul>
      <li>Swiss table maps reduce CPU overhead</li>
      <li>Weak pointers enable canonicalization caches</li>
    </ul>
    <ol>
      <li>Upgrade toolchain</li>
      <li>Run race detector</li>
    </ol>
    <form><input type="email" placeholder="FORM_NOISE"><button>Subscribe</button></form>
    <iframe src="https://ads.example/frame">IFRAME_NOISE</iframe>
  </main>
  <footer>FOOTER_COPYRIGHT_NOISE</footer>
</body>
</html>`

	md, meta, err := ExtractReadableMarkdown(rawHTML, "https://blog.example.com/2026/03/go-124")
	if err != nil {
		t.Fatalf("ExtractReadableMarkdown failed: %v", err)
	}

	// Verify metadata extraction (JSON-LD + link canonical resolved against baseURL).
	if meta.Title != "Go 1.24 Release Deep Dive" {
		t.Errorf("meta.Title = %q, want %q", meta.Title, "Go 1.24 Release Deep Dive")
	}
	if meta.PublishedAt != "2026-03-12T10:30:00Z" {
		t.Errorf("meta.PublishedAt = %q, want %q", meta.PublishedAt, "2026-03-12T10:30:00Z")
	}
	if meta.Author != "Alice Smith, Bob Jones" {
		t.Errorf("meta.Author = %q, want %q", meta.Author, "Alice Smith, Bob Jones")
	}
	if meta.CanonicalURL != "https://blog.example.com/posts/go-124-deep-dive" {
		t.Errorf("meta.CanonicalURL = %q, want %q", meta.CanonicalURL, "https://blog.example.com/posts/go-124-deep-dive")
	}

	// Verify boilerplate/noise is completely stripped.
	for _, noise := range []string{
		"SITE_HEADER_NOISE",
		"NAV_HOME_NOISE",
		"COOKIE_CONSENT_NOISE",
		"SPONSORED_AD_NOISE",
		"HIDDEN_TEXT_NOISE",
		"NOSCRIPT_NOISE",
		"SVG_NOISE",
		"SIDEBAR_NOISE",
		"FOOTER_COPYRIGHT_NOISE",
		"IFRAME_NOISE",
		"tracking-script-noise",
		"display: flex",
	} {
		if strings.Contains(md, noise) {
			t.Errorf("expected boilerplate %q to be stripped from markdown:\n%s", noise, md)
		}
	}

	// Verify structured Markdown preservation.
	for _, want := range []string{
		"# Go 1.24 Release Deep Dive",
		"## Benchmark Comparison",
		"### Code Example",
		"[official os.Root guide](https://blog.example.com/docs/os-root)",
		"[release notes](https://go.dev/doc/go1.24)",
		"| Benchmark | Go 1.23 | Go 1.24 |",
		"| --- | --- | --- |",
		"| MapLookup | 18.2 ns/op | 12.1 ns/op |",
		"```go\nroot, err := os.OpenRoot(\"/workspace\")",
		"> Security boundaries should be enforced by the OS kernel whenever possible.",
		"- Swiss table maps reduce CPU overhead",
		"1. Upgrade toolchain",
		"2. Run race detector",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("expected markdown to contain %q, got:\n%s", want, md)
		}
	}
	if strings.Contains(md, "javascript:void(0)") {
		t.Errorf("expected javascript: href to be stripped, got:\n%s", md)
	}
}

func TestReadabilityMetaFallbackAndGraphJSONLD(t *testing.T) {
	// Test <meta> fallback when no JSON-LD is present.
	metaOnlyHTML := `<!doctype html><html><head>
		<title>Plain Title</title>
		<meta property="og:title" content="OG Headline">
		<meta property="article:published_time" content="2026-02-01">
		<meta name="author" content="Jane Doe">
	</head><body><article><p>` + strings.Repeat("Article content word ", 25) + `</p></article></body></html>`

	_, meta, err := ExtractReadableMarkdown(metaOnlyHTML, "https://news.example.org/item")
	if err != nil {
		t.Fatalf("ExtractReadableMarkdown failed: %v", err)
	}
	if meta.Title != "OG Headline" || meta.PublishedAt != "2026-02-01" || meta.Author != "Jane Doe" {
		t.Fatalf("unexpected meta fallback: %+v", meta)
	}

	// Test JSON-LD @graph extraction.
	graphHTML := `<!doctype html><html><head>
		<script type="application/ld+json">{"@graph":[{"@type":"WebSite","name":"Site"},{"@type":"NewsArticle","headline":"Graph Story","datePublished":"2026-04-01","author":{"@type":"Person","name":"Reporter X"}}]}</script>
	</head><body><p>Story body</p></body></html>`
	_, gmeta, err := ExtractReadableMarkdown(graphHTML, "https://news.example.org/graph")
	if err != nil {
		t.Fatalf("ExtractReadableMarkdown graph failed: %v", err)
	}
	if gmeta.Title != "Graph Story" || gmeta.PublishedAt != "2026-04-01" || gmeta.Author != "Reporter X" {
		t.Fatalf("unexpected @graph meta: %+v", gmeta)
	}
}

func TestFetchCleanGzipBrowserHeadersAndRawPlainJSON(t *testing.T) {
	var gotUA, gotAcceptEnc, gotAcceptLang string
	largeHeadNoise := "<script>" + strings.Repeat("var x = 1234567890;\n", 2500) + "</script>" // ~50 KiB in <head>

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		gotAcceptEnc = r.Header.Get("Accept-Encoding")
		gotAcceptLang = r.Header.Get("Accept-Language")

		switch r.URL.Path {
		case "/gzip-page":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Content-Encoding", "gzip")
			var buf bytes.Buffer
			gz := gzip.NewWriter(&buf)
			_, _ = gz.Write([]byte(`<!doctype html><html><head><title>Gzipped Report</title>` +
				`<meta name="author" content="Gzip Author">` +
				largeHeadNoise +
				`</head><body><nav>IGNORE_NAV</nav><main><h1>Gzipped Body Heading</h1><p>Read <a href="/details">full details</a> after huge head block.</p></main></body></html>`))
			_ = gz.Close()
			_, _ = w.Write(buf.Bytes())
		case "/api.json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"version":"1.2.3","items":[1,2,3]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	svc := NewService(Config{FetchHTTPClient: srv.Client()})

	// Fetch gzipped HTML with default maxBytes=0 (24 KiB cleaned cap, 512 KiB raw read window).
	page, err := svc.FetchPage(context.Background(), srv.URL+"/gzip-page", 0)
	if err != nil {
		t.Fatalf("FetchPage gzip failed: %v", err)
	}
	if !strings.Contains(gotUA, "Chrome/") {
		t.Errorf("expected modern Chrome User-Agent, got %q", gotUA)
	}
	if !strings.Contains(gotAcceptEnc, "gzip") {
		t.Errorf("expected Accept-Encoding to include gzip, got %q", gotAcceptEnc)
	}
	if gotAcceptLang == "" {
		t.Errorf("expected non-empty Accept-Language header")
	}
	if page.Truncated {
		t.Errorf("expected cleaned gzipped page not to be truncated despite 50 KiB <head>")
	}
	if !strings.Contains(page.Body, "# Gzipped Body Heading") ||
		!strings.Contains(page.Body, "[full details]("+srv.URL+"/details)") ||
		strings.Contains(page.Body, "IGNORE_NAV") {
		t.Fatalf("unexpected cleaned gzip body:\n%s", page.Body)
	}
	if page.Metadata.Title != "Gzipped Report" || page.Metadata.Author != "Gzip Author" {
		t.Fatalf("unexpected page metadata: %+v", page.Metadata)
	}

	// Plain JSON must remain raw as-is.
	jsonRes, err := svc.FetchClean(context.Background(), srv.URL+"/api.json", 0)
	if err != nil {
		t.Fatalf("FetchClean JSON failed: %v", err)
	}
	if jsonRes.Body != `{"version":"1.2.3","items":[1,2,3]}` {
		t.Fatalf("expected raw JSON untouched, got %q", jsonRes.Body)
	}
}

type fakeBrowserFetcher struct {
	mu          sync.Mutex
	calls       int
	lastURL     string
	html        string
	renderedURL string
	err         error
}

func (f *fakeBrowserFetcher) FetchRendered(_ context.Context, rawURL string) (string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.lastURL = rawURL
	return f.html, f.renderedURL, f.err
}

func TestFetchCleanBrowserFetcherFallback(t *testing.T) {
	jsShellHTML := `<!doctype html><html><head><title>SPA</title><script>` +
		strings.Repeat("window.__CHUNK__='abcdefghij';\n", 700) +
		`</script></head><body><div id="root"></div><noscript>Enable JS</noscript></body></html>`
	renderedHTML := `<!doctype html><html><head><title>Rendered SPA</title><meta property="article:published_time" content="2026-04-05"></head><body><main><h1>Hydrated Content</h1><p>This content was rendered by headless Chromium with <a href="/source">primary link</a>.</p></main></body></html>`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/blocked-403":
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, "<html><body>Access Denied</body></html>")
		case "/blocked-429":
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, "<html><body>Rate limited</body></html>")
		case "/js-shell":
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, jsShellHTML)
		case "/normal":
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, `<!doctype html><html><body><main><h1>Normal Page</h1><p>`+strings.Repeat("Real readable sentence. ", 20)+`</p></main></body></html>`)
		}
	}))
	defer srv.Close()

	t.Run("403 triggers BrowserFetcher fallback", func(t *testing.T) {
		bf := &fakeBrowserFetcher{html: renderedHTML, renderedURL: srv.URL + "/blocked-403"}
		svc := NewService(Config{FetchHTTPClient: srv.Client(), BrowserFetcher: bf})
		res, err := svc.FetchClean(context.Background(), srv.URL+"/blocked-403", 0)
		if err != nil {
			t.Fatalf("FetchClean failed: %v", err)
		}
		if bf.calls != 1 {
			t.Fatalf("expected 1 BrowserFetcher call, got %d", bf.calls)
		}
		if res.StatusCode != http.StatusOK {
			t.Fatalf("expected status 200 after browser fallback, got %d", res.StatusCode)
		}
		if !strings.Contains(res.Body, "# Hydrated Content") || !strings.Contains(res.Body, "[primary link]("+srv.URL+"/source)") {
			t.Fatalf("expected readability output from browser HTML, got:\n%s", res.Body)
		}
	})

	t.Run("429 triggers BrowserFetcher fallback", func(t *testing.T) {
		bf := &fakeBrowserFetcher{html: renderedHTML}
		svc := NewService(Config{FetchHTTPClient: srv.Client()})
		svc.BrowserFetcher = bf // verify exported field works directly
		res, err := svc.FetchClean(context.Background(), srv.URL+"/blocked-429", 0)
		if err != nil {
			t.Fatalf("FetchClean failed: %v", err)
		}
		if bf.calls != 1 || res.StatusCode != http.StatusOK || !strings.Contains(res.Body, "Hydrated Content") {
			t.Fatalf("expected 429 fallback to succeed, calls=%d res=%+v", bf.calls, res)
		}
	})

	t.Run("JS shell (>15KB raw HTML, <200 clean MD) triggers BrowserFetcher fallback", func(t *testing.T) {
		bf := &fakeBrowserFetcher{html: renderedHTML}
		svc := NewService(Config{FetchHTTPClient: srv.Client(), BrowserFetcher: bf})
		res, err := svc.FetchClean(context.Background(), srv.URL+"/js-shell", 0)
		if err != nil {
			t.Fatalf("FetchClean failed: %v", err)
		}
		if bf.calls != 1 {
			t.Fatalf("expected BrowserFetcher call for JS shell, got %d", bf.calls)
		}
		if !strings.Contains(res.Body, "# Hydrated Content") || !strings.Contains(res.Body, "Published: 2026-04-05") {
			t.Fatalf("expected hydrated content and metadata, got:\n%s", res.Body)
		}
	})

	t.Run("normal page skips BrowserFetcher", func(t *testing.T) {
		bf := &fakeBrowserFetcher{html: renderedHTML}
		svc := NewService(Config{FetchHTTPClient: srv.Client(), BrowserFetcher: bf})
		res, err := svc.FetchClean(context.Background(), srv.URL+"/normal", 0)
		if err != nil {
			t.Fatalf("FetchClean failed: %v", err)
		}
		if bf.calls != 0 {
			t.Fatalf("expected 0 BrowserFetcher calls for normal page, got %d", bf.calls)
		}
		if !strings.Contains(res.Body, "# Normal Page") {
			t.Fatalf("unexpected normal body: %q", res.Body)
		}
	})
}

func TestSearchProvidersAndGatewayClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/tavily":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{{"title": "Go 1.24", "url": "https://go.dev", "content": "os.Root added"}},
			})
		case "/internal/v1/web/search":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"hits": []seams.WebSearchHit{{Title: "GW Hit", URL: "https://example.com", Snippet: "ok"}},
			})
		case "/internal/v1/web/fetch":
			_ = json.NewEncoder(w).Encode(seams.WebFetchResult{URL: "https://example.com", StatusCode: 200, Body: "clean"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	svc := NewService(Config{
		Provider:         "tavily",
		SearchHTTPClient: srv.Client(),
		TavilyAPIKey:     "tvly-test",
		TavilyURL:        srv.URL + "/tavily",
	})
	hits, err := svc.Search(context.Background(), seams.WebSearchReq{Query: "go 1.24", MaxResults: 3})
	if err != nil || len(hits) != 1 || hits[0].Title != "Go 1.24" {
		t.Fatalf("tavily search failed: %+v err=%v", hits, err)
	}

	gc := NewGatewayClient(srv.URL, "internal-tok")
	ghits, err := gc.Search(context.Background(), seams.WebSearchReq{Query: "test"})
	if err != nil || len(ghits) != 1 || ghits[0].Title != "GW Hit" {
		t.Fatalf("gateway search failed: %+v err=%v", ghits, err)
	}
	fres, err := gc.FetchClean(context.Background(), "https://example.com", 4096)
	if err != nil || fres.Body != "clean" {
		t.Fatalf("gateway fetch failed: %+v err=%v", fres, err)
	}
}

func TestEmptyHitsDoNotStartMergeWindow(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/tavily":
			io.WriteString(w, `{"results":[{}]}`)
		case "/brave":
			time.Sleep(200 * time.Millisecond)
			io.WriteString(w, `{"web":{"results":[{"url":"https://example.org","title":"Found"}]}}`)
		default:
			t.Errorf("unexpected fallback %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	svc := NewService(Config{SearchHTTPClient: srv.Client(), TavilyAPIKey: "key", TavilyURL: srv.URL + "/tavily",
		BraveAPIKey: "key", BraveURL: srv.URL + "/brave", DuckDuckGoURL: srv.URL + "/ddg", BingURL: srv.URL + "/bing"})
	hits, err := svc.SearchWithOptions(t.Context(), SearchRequest{Query: "example"})
	if err != nil || len(hits) != 1 || hits[0].Title != "Found" {
		t.Fatalf("hits=%v err=%v", hits, err)
	}
}

func TestSearchMultiProviderParallelMergeAndDedup(t *testing.T) {
	// Barrier proves Tavily, Brave, and SearXNG execute concurrently (would deadlock if sequential).
	var arrived atomic.Int32
	allArrived := make(chan struct{})

	var (
		mu             sync.Mutex
		tavilyPayload  map[string]any
		braveFreshness string
		searxTimeRange string
		searxCategory  string
		wikiCalled     atomic.Bool
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/wiki" {
			wikiCalled.Store(true)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}

		if arrived.Add(1) == 3 {
			close(allArrived)
		}
		select {
		case <-allArrived:
		case <-time.After(2 * time.Second):
			t.Errorf("providers did not run in parallel; timed out waiting at %s", r.URL.Path)
			w.WriteHeader(http.StatusGatewayTimeout)
			return
		}

		switch r.URL.Path {
		case "/tavily":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			tavilyPayload = body
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					{
						"title":   "Shared Story (Tavily)",
						"url":     "https://www.example.com/blog/release/?utm_source=tavily#top",
						"content": "Primary release announcement.",
					},
					{
						"title":          "Tavily Unique",
						"url":            "https://tavily-only.example/article",
						"content":        "Unique from Tavily.",
						"published_date": "2026-03-14",
					},
				},
			})
		case "/brave":
			mu.Lock()
			braveFreshness = r.URL.Query().Get("freshness")
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"web": map[string]any{
					"results": []map[string]any{
						{
							"title":       "Shared Story (Brave)",
							"url":         "http://example.com/blog/release",
							"description": "Same story with date.",
							"page_age":    "2026-03-15T12:00:00",
						},
						{
							"title":       "Brave Unique",
							"url":         "https://brave-only.example/news",
							"description": "Unique from Brave.",
							"age":         "2 days ago",
						},
					},
				},
			})
		case "/search":
			mu.Lock()
			searxTimeRange = r.URL.Query().Get("time_range")
			searxCategory = r.URL.Query().Get("categories")
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					{
						"title":         "SearXNG Unique",
						"url":           "https://searx-only.example/post",
						"content":       "Unique from SearXNG.",
						"publishedDate": "2026-03-13",
					},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	svc := NewService(Config{
		Provider:         "auto",
		SearchHTTPClient: srv.Client(),
		TavilyAPIKey:     "tvly-k",
		TavilyURL:        srv.URL + "/tavily",
		BraveAPIKey:      "brave-k",
		BraveURL:         srv.URL + "/brave",
		SearxngURL:       srv.URL,
		WikipediaURL:     srv.URL + "/wiki",
	})

	// Leave MaxResults=0 to also verify default limit raised to 10.
	hits, err := svc.SearchWithOptions(context.Background(), SearchRequest{
		Query:     "ai agents",
		TimeRange: "week",
		Topic:     "news",
	})
	if err != nil {
		t.Fatalf("SearchWithOptions failed: %v", err)
	}
	if wikiCalled.Load() {
		t.Fatalf("wikipedia must never be called in auto mode")
	}

	// Verify TimeRange, Topic, and default limit=10 propagation.
	mu.Lock()
	defer mu.Unlock()
	if tavilyPayload["time_range"] != "week" || tavilyPayload["topic"] != "news" {
		t.Errorf("unexpected tavily params: %+v", tavilyPayload)
	}
	if tavilyPayload["max_results"] != float64(10) {
		t.Errorf("expected default max_results=10, got %v", tavilyPayload["max_results"])
	}
	if braveFreshness != "pw" {
		t.Errorf("expected brave freshness=pw, got %q", braveFreshness)
	}
	if searxTimeRange != "week" || searxCategory != "news" {
		t.Errorf("expected searxng time_range=week categories=news, got %q %q", searxTimeRange, searxCategory)
	}

	// 5 total hits across 3 providers, 1 canonical duplicate -> 4 unique hits.
	if len(hits) != 4 {
		t.Fatalf("expected 4 deduplicated hits, got %d: %+v", len(hits), hits)
	}

	// Canonical duplicate must keep PublishedDate from Brave even though Tavily arrived first without one!
	if hits[0].Title != "Shared Story (Tavily)" {
		t.Errorf("expected hits[0] to be Tavily shared hit, got %+v", hits[0])
	}
	if hits[0].PublishedDate != "2026-03-15T12:00:00" {
		t.Errorf("expected deduplicated hit to preserve PublishedDate from Brave, got %+v", hits[0])
	}
}

func TestSearchAutoSlowProviders(t *testing.T) {
	for _, fast := range []string{"configured", "bing"} {
		t.Run(fast, func(t *testing.T) {
			canceled := make(chan struct{})
			started := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/brave":
					close(started)
					<-r.Context().Done()
					close(canceled)
				case "/search":
					select {
					case <-started:
					case <-r.Context().Done():
						return
					}
					io.WriteString(w, `{"results":[{"title":"Forecast","url":"https://example.org","content":"Sunny"}]}`)
				case "/ddg":
					if fast == "configured" {
						t.Error("unexpected fallback")
					}
					<-r.Context().Done()
				case "/bing":
					io.WriteString(w, `<li class="b_algo"><h2><a href="https://example.org/">Forecast</a></h2><p>Sunny</p></li>`)
				}
			}))
			defer srv.Close()
			cfg := Config{HTTPTimeout: time.Second, SearchHTTPClient: srv.Client(), BraveAPIKey: "test", BraveURL: srv.URL + "/brave", DuckDuckGoURL: srv.URL + "/ddg", BingURL: srv.URL + "/bing"}
			if fast == "configured" {
				cfg.SearxngURL = srv.URL
			}
			hits, err := NewService(cfg).SearchWithOptions(t.Context(), SearchRequest{Query: "北京今天天气怎么样？"})
			if err != nil || len(hits) != 1 || hits[0].Snippet != "Sunny" {
				t.Fatalf("hits=%v err=%v", hits, err)
			}
			select {
			case <-canceled:
			case <-time.After(time.Second):
				t.Fatal("slow request not canceled")
			}
		})
	}
}

func TestSearchAuto(t *testing.T) {
	for _, tc := range []struct {
		name, provider, ddg, bing, title string
		wantPaths                        []string
	}{
		{
			name: "keyless",
			ddg: `<a class="result__a" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fexample.org%2F">Go &amp; <b>Co</b></a>
			<a class="result__snippet">A <b>snippet</b></a><a class="result__a" href="https://extra.org">extra</a>`,
			title:     "Go & Co",
			wantPaths: []string{"/ddg"},
		},
		{
			name:      "bing fallback",
			bing:      `<ol><li class="b_algo"><h2><a href="https://example.org/">Go Bing</a></h2><p>A snippet</p></li></ol>`,
			title:     "Go Bing",
			wantPaths: []string{"/ddg", "/bing"},
		},
		{
			name:      "configured fallback to bing without wikipedia",
			provider:  "auto",
			ddg:       `<html>no results</html>`,
			bing:      `<ol><li class="b_algo"><h2><a href="https://example.org/">Go Bing</a></h2><p>A snippet</p></li></ol>`,
			title:     "Go Bing",
			wantPaths: []string{"/tavily", "/brave", "/search", "/ddg", "/bing"},
		},
		{
			name:      "exhausted auto never calls wikipedia",
			provider:  "auto",
			wantPaths: []string{"/tavily", "/brave", "/search", "/ddg", "/bing"},
		},
		{
			name:      "default exhausted never calls wikipedia",
			wantPaths: []string{"/ddg", "/bing"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var (
				mu    sync.Mutex
				calls []string
			)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				calls = append(calls, r.URL.Path)
				mu.Unlock()
				q := r.URL.Query()
				switch r.URL.Path {
				case "/tavily":
					_, _ = io.WriteString(w, `{"results":[{"title":"  "}]}`)
				case "/brave":
					_, _ = io.WriteString(w, `{"web":{"results":[]}}`)
				case "/ddg":
					if q.Get("q") != "go lang" {
						t.Errorf("bad query: %v", q)
					}
					if tc.ddg == "" {
						w.WriteHeader(http.StatusTooManyRequests)
					}
					_, _ = io.WriteString(w, tc.ddg)
				case "/bing":
					if q.Get("q") != "go lang" {
						t.Errorf("bad bing query: %v", q)
					}
					if tc.bing == "" {
						w.WriteHeader(http.StatusBadGateway)
					}
					_, _ = io.WriteString(w, tc.bing)
				case "/wiki":
					t.Errorf("wikipedia MUST NOT be called silently in auto mode")
					w.WriteHeader(http.StatusInternalServerError)
				default:
					w.WriteHeader(http.StatusBadGateway)
				}
			}))
			defer srv.Close()
			cfg := Config{
				Provider:         tc.provider,
				SearchHTTPClient: srv.Client(),
				DuckDuckGoURL:    srv.URL + "/ddg",
				BingURL:          srv.URL + "/bing",
				WikipediaURL:     srv.URL + "/wiki",
				TavilyURL:        srv.URL + "/tavily",
				BraveURL:         srv.URL + "/brave",
			}
			if tc.provider == "auto" {
				cfg.TavilyAPIKey, cfg.BraveAPIKey, cfg.SearxngURL = "key", "key", srv.URL
			}
			hits, err := NewService(cfg).Search(context.Background(), seams.WebSearchReq{Query: "go lang", MaxResults: 1})

			mu.Lock()
			gotCalls := append([]string(nil), calls...)
			mu.Unlock()

			if slices.Contains(gotCalls, "/wiki") {
				t.Fatalf("wikipedia was called unexpectedly in auto mode: %v", gotCalls)
			}
			for _, want := range tc.wantPaths {
				if !slices.Contains(gotCalls, want) {
					t.Errorf("expected path %q to be called; got %v", want, gotCalls)
				}
			}
			if len(gotCalls) != len(tc.wantPaths) {
				t.Errorf("called paths %v, want set %v", gotCalls, tc.wantPaths)
			}

			if tc.title == "" {
				if len(hits) != 0 || err == nil || !strings.Contains(err.Error(), "duckduckgo") || !strings.Contains(err.Error(), "bing") {
					t.Fatalf("expected provider errors without wikipedia, got %v, %v", hits, err)
				}
				if strings.Contains(err.Error(), "wikipedia") {
					t.Fatalf("auto mode error must not mention wikipedia: %v", err)
				}
			} else if err != nil || len(hits) != 1 || hits[0].Title != tc.title || hits[0].URL != "https://example.org/" || hits[0].Snippet != "A snippet" {
				t.Fatalf("unexpected results: %+v, %v", hits, err)
			}
		})
	}
}

func TestSearchExplicitWikipedia(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("action") != "opensearch" || q.Get("search") != "go lang" || q.Get("limit") != "1" || q.Get("format") != "json" {
			t.Errorf("bad OpenSearch query: %v", q)
		}
		_, _ = io.WriteString(w, `["go lang",["Go","extra"],["A snippet"],["https://example.org/","https://extra.org/"]]`)
	}))
	defer srv.Close()

	svc := NewService(Config{
		Provider:         "wikipedia",
		SearchHTTPClient: srv.Client(),
		WikipediaURL:     srv.URL,
	})
	hits, err := svc.Search(context.Background(), seams.WebSearchReq{Query: "go lang", MaxResults: 1})
	if err != nil || len(hits) != 1 || hits[0].Title != "Go" || hits[0].URL != "https://example.org/" || hits[0].Snippet != "A snippet" {
		t.Fatalf("explicit wikipedia search failed: %+v, err=%v", hits, err)
	}
}

func TestSearchExplicitMock(t *testing.T) {
	svc := NewService(Config{Provider: "mock", MockHits: []seams.WebSearchHit{{Title: "fixture"}}})
	hits, err := svc.Search(t.Context(), seams.WebSearchReq{Query: "test"})
	if err != nil || len(hits) != 1 || hits[0].Title != "fixture" {
		t.Fatalf("explicit mock: %v, %v", hits, err)
	}
}

func TestSearchProtectedClient(t *testing.T) {
	svc := NewService(Config{DuckDuckGoURL: "http://127.0.0.1/", BingURL: "http://127.0.0.1/", WikipediaURL: "http://localhost/", HTTPTimeout: time.Second})
	_, err := svc.Search(context.Background(), seams.WebSearchReq{Query: "test"})
	if !errors.Is(err, ErrSSRFBlocked) || svc.searchClient.Timeout != time.Second {
		t.Fatalf("search protection: timeout=%v, err=%v", svc.searchClient.Timeout, err)
	}
}
