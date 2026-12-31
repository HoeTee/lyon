package redact

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

const fuzzSecret = "sk-test-" + queryToken

var rawSecret = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{16,}\b|(?i:authorization\s*[:=]\s*(?:bearer|basic)\s+)[^\s"',;\[]`)

func checkRedactedJSON(t *testing.T, out []byte) {
	t.Helper()
	if !json.Valid(out) {
		t.Fatal("invalid JSON output")
	}
	// Token visits decoded keys and values, including literal backslash escapes.
	dec := json.NewDecoder(bytes.NewReader(out))
	dec.UseNumber()
	next := func() json.Token {
		token, err := dec.Token()
		if err != nil {
			t.Fatal(err)
		}
		if s, ok := token.(string); ok && (strings.ContainsRune(s, 0) || rawSecret.MatchString(s)) {
			t.Fatal("decoded NUL or secret survived in a key or value")
		}
		return token
	}
	var checkValue func(bool)
	checkValue = func(sensitive bool) {
		switch token := next(); token {
		case json.Delim('{'):
			for dec.More() {
				key := next().(string)
				checkValue(sensitive || sensitiveKey(key))
			}
			next() // }
		case json.Delim('['):
			for dec.More() {
				checkValue(sensitive)
			}
			next() // ]
		default:
			if n, ok := token.(json.Number); ok && !validNumber(n) {
				t.Fatal("out-of-range number survived redaction")
			}
			if sensitive && token != nil && token != Placeholder {
				t.Fatal("sensitive key retained an unredacted scalar")
			}
		}
	}
	checkValue(false)
}

func FuzzRedactJSON(f *testing.F) {
	f.Add("Go documentation", "https://example.org/search?q=go&id="+queryToken, "Authorization: Bearer example")
	f.Add("雪\x00☃", `https://example.org/?a=b&x=/path?y=z`, `a "quote" and C:\tmp`)
	f.Add("", "\x00", `literal \u0000`)
	f.Fuzz(func(t *testing.T, title, url, snippet string) {
		raw, err := json.Marshal(map[string]any{
			"tool":     "web_search",
			"query":    "?id=" + queryToken,
			"hits":     []map[string]string{{"title": title, "url": url, "snippet": snippet + " " + fuzzSecret, "api_key": snippet}},
			"metadata": map[string]string{title + " " + fuzzSecret: snippet},
		})
		if err != nil {
			t.Fatal(err)
		}
		out, err := JSON(raw)
		if err != nil {
			t.Fatal(err)
		}
		checkRedactedJSON(t, out)
		if bytes.Contains(out, []byte(queryToken)) {
			t.Fatal("injected query token survived redaction")
		}
		var result struct{ Hits []map[string]string }
		if err := json.Unmarshal(out, &result); err != nil || len(result.Hits) != 1 || result.Hits[0]["api_key"] != Placeholder {
			t.Fatal("redacted search hit did not round-trip")
		}
	})
}

func FuzzRedactRawJSON(f *testing.F) {
	for _, seed := range []string{
		`{"note":"` + fuzzSecret + `","` + fuzzSecret + `":true}`,
		`{"Authorization: Bea\u0000rer example":["\u0000","\\u0000"]}`,
		`[null,42,1e16000,{"accessToken":false}]`, `1e131072`, `{`, "", "\xff",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		out, err := JSON(raw)
		if err != nil {
			return
		}
		if len(bytes.Trim(raw, " \r\n\t")) == 0 && out == nil {
			return // Empty input represents an absent document.
		}
		checkRedactedJSON(t, out)
	})
}
