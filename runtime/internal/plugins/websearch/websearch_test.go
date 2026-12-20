package websearch

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/internal/seams"
	"github.com/king-ly01/lyon-core/pkg/redact"
)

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

func TestSearchAuto(t *testing.T) {
	for _, tc := range []struct {
		name, provider, ddg, bing, wiki, order, title string
	}{
		{"keyless", "", `<a class="result__a" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fexample.org%2F">Go &amp; <b>Co</b></a>
		<a class="result__snippet">A <b>snippet</b></a><a class="result__a" href="https://extra.org">extra</a>`, "", "", "/ddg", "Go & Co"},
		{"bing fallback", "", "", `<ol><li class="b_algo"><h2><a href="https://example.org/">Go Bing</a></h2><p>A snippet</p></li></ol>`, "", "/ddg /bing", "Go Bing"},
		{"configured fallback", "auto", `<html>no results</html>`, `<html>no bing</html>`, `["go lang",["Go","extra"],["A snippet"],["https://example.org/","https://extra.org/"]]`, "/tavily /brave /search /ddg /bing /wiki", "Go"},
		{"exhausted", "auto", "", "", `["go lang",["Go"],[],[]]`, "/tavily /brave /search /ddg /bing /wiki", ""},
		{"default exhausted", "", "", "", `[]`, "/ddg /bing /wiki", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls = append(calls, r.URL.Path)
				q := r.URL.Query()
				switch r.URL.Path {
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
					if q.Get("action") != "opensearch" || q.Get("search") != "go lang" || q.Get("limit") != "1" || q.Get("format") != "json" {
						t.Errorf("bad OpenSearch query: %v", q)
					}
					_, _ = io.WriteString(w, tc.wiki)
				default:
					w.WriteHeader(http.StatusBadGateway)
				}
			}))
			defer srv.Close()
			cfg := Config{Provider: tc.provider, SearchHTTPClient: srv.Client(), DuckDuckGoURL: srv.URL + "/ddg", BingURL: srv.URL + "/bing", WikipediaURL: srv.URL + "/wiki",
				TavilyURL: srv.URL + "/tavily", BraveURL: srv.URL + "/brave"}
			if tc.provider == "auto" {
				cfg.TavilyAPIKey, cfg.BraveAPIKey, cfg.SearxngURL = "key", "key", srv.URL
			}
			hits, err := NewService(cfg).Search(context.Background(), seams.WebSearchReq{Query: "go lang", MaxResults: 1})
			if got := strings.Join(calls, " "); got != tc.order {
				t.Errorf("order %q, want %q", got, tc.order)
			}
			if tc.title == "" {
				if len(hits) != 0 || err == nil || !strings.Contains(err.Error(), "duckduckgo") || !strings.Contains(err.Error(), "bing") || !strings.Contains(err.Error(), "wikipedia") {
					t.Fatalf("expected all provider errors, got %v, %v", hits, err)
				}
			} else if err != nil || len(hits) != 1 || hits[0].Title != tc.title || hits[0].URL != "https://example.org/" || hits[0].Snippet != "A snippet" {
				t.Fatalf("unexpected results: %+v, %v", hits, err)
			}
		})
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
