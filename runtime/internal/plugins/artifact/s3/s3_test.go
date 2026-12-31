package s3

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestGetObjectLimited(t *testing.T) {
	ctx := t.Context()
	const key = "users/u1/uploads/test/file"
	mem := NewMemoryArtifactStore("http://mem")
	if err := mem.PutObject(ctx, "u1", key, []byte("abc")); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "abc")
	}))
	defer srv.Close()
	store, err := New(Config{Endpoint: srv.URL, Bucket: "test"})
	if err != nil {
		t.Fatal(err)
	}
	for name, read := range map[string]func(context.Context, string, string, int64) ([]byte, error){
		"memory": mem.GetObjectLimited, "s3": store.GetObjectLimited,
	} {
		t.Run(name, func(t *testing.T) {
			if data, err := read(ctx, "u1", key, 2); err == nil || data != nil {
				t.Fatalf("oversize: %q, %v", data, err)
			}
			if data, err := read(ctx, "u1", key, 3); err != nil || string(data) != "abc" {
				t.Fatalf("exact limit: %q, %v", data, err)
			}
		})
	}
}

func TestSigV4PresignAndCrossUserRejection(t *testing.T) {
	fixedTime := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	st, err := New(Config{
		Endpoint:  "http://minio.lyon-core.svc:9000",
		Region:    "us-east-1",
		Bucket:    "lyon-artifacts",
		AccessKey: "AKIAEXAMPLE",
		SecretKey: "super-secret-key",
		Now:       func() time.Time { return fixedTime },
	})
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}

	ctx := context.Background()
	putURL, err := st.PresignPut(ctx, "u1", "users/u1/workspaces/ws1/log.txt", 1024*1024, 15*time.Minute)
	if err != nil {
		t.Fatalf("PresignPut failed: %v", err)
	}
	u, err := url.Parse(putURL)
	if err != nil {
		t.Fatalf("parse presigned url: %v", err)
	}
	q := u.Query()
	if q.Get("X-Amz-Algorithm") != "AWS4-HMAC-SHA256" {
		t.Fatalf("missing X-Amz-Algorithm: %s", putURL)
	}
	if q.Get("X-Amz-Credential") != "AKIAEXAMPLE/20261218/us-east-1/s3/aws4_request" {
		t.Fatalf("unexpected credential: %s", q.Get("X-Amz-Credential"))
	}
	if q.Get("X-Amz-Date") != "20261218T100000Z" || q.Get("X-Amz-Expires") != "900" {
		t.Fatalf("unexpected date/expires: %s", putURL)
	}
	if q.Get("X-Amz-SignedHeaders") != "host" || len(q.Get("X-Amz-Signature")) != 64 {
		t.Fatalf("unexpected signature params: %s", putURL)
	}

	getURL, err := st.PresignGet(ctx, "u1", "users/u1/workspaces/ws1/log.txt", 5*time.Minute)
	if err != nil {
		t.Fatalf("PresignGet failed: %v", err)
	}
	if getURL == putURL {
		t.Fatalf("expected GET and PUT presigned URLs to have different signatures")
	}

	// Cross-user and path traversal rejections
	badKeys := []string{
		"users/u2/workspaces/ws1/log.txt",
		"users/u10/workspaces/ws1/log.txt",
		"users/u1/../u2/secret.txt",
		"../users/u1/log.txt",
		"/users/u1/log.txt",
		"other/u1/log.txt",
		"users/u1/",
		"users/u1",
		"users/u1/foo\\bar",
	}
	for _, k := range badKeys {
		if _, err := st.PresignPut(ctx, "u1", k, 1024, time.Minute); !errors.Is(err, seams.ErrForbidden) {
			t.Errorf("PresignPut(%q) expected ErrForbidden, got %v", k, err)
		}
		if _, err := st.PresignGet(ctx, "u1", k, time.Minute); !errors.Is(err, seams.ErrForbidden) {
			t.Errorf("PresignGet(%q) expected ErrForbidden, got %v", k, err)
		}
	}
	if err := st.DeletePrefix(ctx, "u1", "users/u2/workspaces/"); !errors.Is(err, seams.ErrForbidden) {
		t.Fatalf("DeletePrefix cross-user expected ErrForbidden, got %v", err)
	}
}

func TestS3PutGetDeletePrefixHTTP(t *testing.T) {
	var mu sync.Mutex
	objs := make(map[string][]byte)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=ak/") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		trimmed := strings.TrimPrefix(r.URL.Path, "/mybucket")
		key := strings.TrimPrefix(trimmed, "/")

		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			objs[key] = b
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			if r.URL.Query().Get("list-type") == "2" {
				prefix := r.URL.Query().Get("prefix")
				var sb strings.Builder
				sb.WriteString(`<ListBucketResult><IsTruncated>false</IsTruncated>`)
				for k := range objs {
					if strings.HasPrefix(k, prefix) {
						fmt.Fprintf(&sb, `<Contents><Key>%s</Key></Contents>`, k)
					}
				}
				sb.WriteString(`</ListBucketResult>`)
				w.Header().Set("Content-Type", "application/xml")
				_, _ = w.Write([]byte(sb.String()))
				return
			}
			b, ok := objs[key]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write(b)
		case http.MethodDelete:
			delete(objs, key)
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()

	st, err := New(Config{
		Endpoint:  srv.URL,
		Region:    "us-east-1",
		Bucket:    "mybucket",
		AccessKey: "ak",
		SecretKey: "sk",
	})
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}

	ctx := context.Background()
	k1 := "users/u1/ws1/a.txt"
	k2 := "users/u1/ws1/b.txt"
	if err := st.PutObject(ctx, "u1", k1, []byte("hello"), "text/plain"); err != nil {
		t.Fatalf("PutObject k1 failed: %v", err)
	}
	if err := st.PutObject(ctx, "u1", k2, []byte("world"), "text/plain"); err != nil {
		t.Fatalf("PutObject k2 failed: %v", err)
	}
	got, err := st.GetObject(ctx, "u1", k1)
	if err != nil || string(got) != "hello" {
		t.Fatalf("GetObject got %q err=%v", string(got), err)
	}
	if err := st.DeletePrefix(ctx, "u1", "users/u1/ws1"); err != nil {
		t.Fatalf("DeletePrefix failed: %v", err)
	}
	if _, err := st.GetObject(ctx, "u1", k1); !errors.Is(err, seams.ErrNotFound) {
		t.Fatalf("expected ErrNotFound after DeletePrefix, got %v", err)
	}
}

func TestMemoryArtifactStore(t *testing.T) {
	m := NewMemoryArtifactStore("")
	ctx := context.Background()
	if err := m.PutObject(ctx, "u1", "users/u1/a.txt", []byte("abc")); err != nil {
		t.Fatalf("PutObject failed: %v", err)
	}
	if _, err := m.GetObject(ctx, "u2", "users/u1/a.txt"); !errors.Is(err, seams.ErrForbidden) {
		t.Fatalf("expected ErrForbidden for cross-user read, got %v", err)
	}
	b, err := m.GetObject(ctx, "u1", "users/u1/a.txt")
	if err != nil || string(b) != "abc" {
		t.Fatalf("GetObject failed: %q %v", string(b), err)
	}
	if err := m.DeletePrefix(ctx, "u1", "users/u1"); err != nil {
		t.Fatalf("DeletePrefix failed: %v", err)
	}
	if _, err := m.GetObject(ctx, "u1", "users/u1/a.txt"); !errors.Is(err, seams.ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
}

func TestTencentCOSVirtualHostStyle(t *testing.T) {
	st, err := New(Config{
		Endpoint:  "https://cos.ap-shanghai.myqcloud.com",
		Bucket:    "demo-123456",
		AccessKey: "test-ak",
		SecretKey: "test-sk",
		Now:       func() time.Time { return time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatalf("New COS store: %v", err)
	}
	if st.region != "ap-shanghai" {
		t.Fatalf("expected inferred region ap-shanghai, got %q", st.region)
	}
	if !st.virtualHostStyle || st.endpoint.Host != "demo-123456.cos.ap-shanghai.myqcloud.com" {
		t.Fatalf("expected virtual-hosted endpoint, got vh=%v host=%q", st.virtualHostStyle, st.endpoint.Host)
	}
	u, err := st.PresignGet(context.Background(), "u1", "users/u1/reports/r1.md", 15*time.Minute)
	if err != nil {
		t.Fatalf("PresignGet: %v", err)
	}
	wantPrefix := "https://demo-123456.cos.ap-shanghai.myqcloud.com/users/u1/reports/r1.md?"
	if !strings.HasPrefix(u, wantPrefix) {
		t.Fatalf("expected virtual-hosted URL %q, got %q", wantPrefix, u)
	}
	if !strings.Contains(u, "ap-shanghai%2Fs3%2Faws4_request") {
		t.Fatalf("expected ap-shanghai credential scope in %q", u)
	}
}
