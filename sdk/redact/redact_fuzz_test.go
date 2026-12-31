package redact

import (
	"bytes"
	"encoding/json"
	"testing"
)

func FuzzRedactJSON(f *testing.F) {
	f.Add("Go documentation", "https://example.org/search?q=go&id="+queryToken, "Authorization: Bearer example")
	f.Add("雪\x00☃", `https://example.org/?a=b&x=/path?y=z`, `a "quote" and C:\tmp`)
	f.Add("", "\x00", `literal \u0000`)
	f.Fuzz(func(t *testing.T, title, url, snippet string) {
		raw, err := json.Marshal(map[string]any{
			"tool":     "web_search",
			"hits":     []map[string]string{{"title": title, "url": url, "snippet": snippet, "api_key": snippet}},
			"metadata": map[string]string{title: snippet},
		})
		if err != nil {
			t.Fatal(err)
		}
		out, err := JSON(raw)
		if err != nil || !json.Valid(out) || bytes.IndexByte(out, 0) >= 0 {
			t.Fatalf("invalid redaction result (err: %v)", err)
		}
		// Ignore escaped backslashes: literal text `\u0000` is not a NUL.
		if bytes.Contains(bytes.ReplaceAll(out, []byte(`\\`), nil), []byte(`\u0000`)) {
			t.Fatal("escaped NUL survived redaction")
		}
		var result struct{ Hits []map[string]string }
		if err := json.Unmarshal(out, &result); err != nil || len(result.Hits) != 1 || result.Hits[0]["api_key"] != Placeholder {
			t.Fatal("redacted search hit did not round-trip")
		}
	})
}
