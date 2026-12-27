package gateway

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSPAGzipNegotiation(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "assets"), 0700); err != nil {
		t.Fatal(err)
	}
	raw := bytes.Repeat([]byte("console.log('hello');\n"), 100)
	for name, data := range map[string][]byte{"index.html": raw, "assets/app.js": raw, "assets/tiny.js": raw[:511], "assets/file.bin": raw} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	h := (&PublicServer{webDir: dir}).spaHandler()
	get := func(path, encoding, byteRange string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("Accept-Encoding", encoding)
		r.Header.Set("Range", byteRange)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	for _, path := range []string{"/assets/app.js", "/"} {
		w := get(path, "br, gzip;q=0.7", "")
		hdr := w.Result().Header
		if w.Code != 200 || hdr.Get("Content-Encoding") != "gzip" || hdr.Get("Vary") != "Accept-Encoding" || hdr.Get("Accept-Ranges") != "" || hdr.Get("Content-Length") != "" || w.Body.Len() >= len(raw) {
			t.Fatalf("bad compression: %v", hdr)
		}
		z, err := gzip.NewReader(w.Body)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(z)
		z.Close()
		if err != nil || !bytes.Equal(data, raw) {
			t.Fatal("gzip round trip failed")
		}
		if path == "/" {
			csp := hdr.Get("Content-Security-Policy")
			if !strings.Contains(csp, "connect-src 'self' https: http: ws: wss:;") || !strings.Contains(csp, "media-src 'self' blob:;") || hdr.Get("X-Frame-Options") != "DENY" {
				t.Fatal(hdr)
			}
		} else if hdr.Get("Cache-Control") != "public, max-age=31536000, immutable" {
			t.Fatal(hdr)
		}
	}
	for _, enc := range []string{"", "gzip;q=0.00, br", "xgzip"} {
		w := get("/assets/app.js", enc, "")
		if w.Header().Get("Content-Encoding") != "" || !bytes.Equal(w.Body.Bytes(), raw) {
			t.Fatal("expected raw JS")
		}
	}
	w := get("/assets/app.js", "gzip", "bytes=1-9")
	if w.Code != 206 || !bytes.Equal(w.Body.Bytes(), raw[1:10]) || w.Header().Get("Content-Encoding") != "" {
		t.Fatal("incorrect byte range")
	}
	for _, path := range []string{"/assets/tiny.js", "/assets/file.bin"} {
		if get(path, "gzip", "").Header().Get("Content-Encoding") != "" {
			t.Fatal(path)
		}
	}
}
