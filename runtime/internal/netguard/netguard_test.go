package netguard

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/internal/seams"
	"golang.org/x/net/dns/dnsmessage"
)

// ProxyFromEnvironment caches its first lookup for the lifetime of the process.
func isolatedProxyTest(t *testing.T) bool {
	if os.Getenv("NETGUARD_CHILD") == t.Name() {
		return true
	}
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$")
	cmd.Env = append(os.Environ(), "NETGUARD_CHILD="+t.Name(), "NO_PROXY=10.0.0.2", "REQUEST_METHOD=")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return false
}

func publicResolver() *net.Resolver {
	return &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		c, s := net.Pipe()
		go func() {
			defer s.Close()
			var size [2]byte
			if _, err := io.ReadFull(s, size[:]); err != nil {
				return
			}
			buf := make([]byte, int(size[0])*256+int(size[1]))
			var m dnsmessage.Message
			if _, err := io.ReadFull(s, buf); err != nil || m.Unpack(buf) != nil {
				return
			}
			m.Response = true
			q := m.Questions[0]
			if q.Type == dnsmessage.TypeA {
				m.Answers = []dnsmessage.Resource{{Header: dnsmessage.ResourceHeader{Name: q.Name, Class: q.Class, Type: q.Type}, Body: &dnsmessage.AResource{A: [4]byte{8, 8, 8, 8}}}}
			}
			buf, _ = m.Pack()
			s.Write(append([]byte{byte(len(buf) >> 8), byte(len(buf))}, buf...))
		}()
		return c, nil
	}}
}

func TestOperatorProxy(t *testing.T) {
	if !isolatedProxyTest(t) {
		return
	}
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.String() != "http://public.example/test" {
			t.Error("wrong target")
		}
		w.WriteHeader(204)
	}))
	defer srv.Close()
	t.Setenv("HTTP_PROXY", srv.URL)
	client := NewSSRFProtectedClient(2*time.Second, publicResolver())
	for _, target := range []string{srv.URL, "http://127.0.0.1", "http://localhost", "http://169.254.169.254", "http://10.0.0.1", "http://10.0.0.2", "http://app.svc", "http://app.local", "http://app.internal"} {
		if _, err := client.Get(target); !errors.Is(err, ErrSSRFBlocked) {
			t.Errorf("%s: %v", target, err)
		}
	}
	if hits.Load() != 0 {
		t.Fatal("proxy received blocked request")
	}
	resp, err := client.Get("http://public.example/test")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 204 || hits.Load() != 1 {
		t.Fatal("expected one proxied request")
	}
}

func TestValidatePublicURLAndBlockedTargets(t *testing.T) {
	ctx := context.Background()

	blocked := []string{
		"http://127.0.0.1/admin",
		"http://127.0.0.1:8081/internal/v1/models",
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
		"http://sub.localhost/secret",
		"file:///etc/passwd",
		"gopher://127.0.0.1:6379/_INFO",
		"ftp://8.8.8.8/file",
		"http:///no-host",
	}
	for _, raw := range blocked {
		if _, _, err := ValidatePublicURL(ctx, nil, raw); err == nil {
			t.Errorf("expected SSRF block for %q, got nil", raw)
		} else if !errors.Is(err, ErrSSRFBlocked) || !errors.Is(err, seams.ErrForbidden) {
			t.Errorf("expected ErrSSRFBlocked/ErrForbidden for %q, got %v", raw, err)
		}
	}

	u, ips, err := ValidatePublicURL(ctx, nil, "https://8.8.8.8/dns-query")
	if err != nil {
		t.Fatalf("expected public IP literal to pass, got %v", err)
	}
	if u.Hostname() != "8.8.8.8" || len(ips) != 1 || ips[0] != netip.MustParseAddr("8.8.8.8") {
		t.Fatalf("unexpected ValidatePublicURL result: u=%v ips=%v", u, ips)
	}
}

func TestSSRFProtectedClientBlocksLoopbackAndRedirects(t *testing.T) {
	// 1. Direct loopback target is blocked at dialer level.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := NewSSRFProtectedClient(2*time.Second, nil)
	if _, err := client.Get(srv.URL); err == nil {
		t.Fatalf("expected SSRF client to block direct loopback %s", srv.URL)
	} else if !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("expected ErrSSRFBlocked, got %v", err)
	}

	// 2. CheckRedirect blocks 302 redirect to metadata / loopback / disallowed scheme.
	redirectTargets := []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://127.0.0.1:8081/internal/v1/models",
		"http://localhost:9091/",
		"file:///etc/passwd",
	}
	for _, target := range redirectTargets {
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, target, nil)
		err := client.CheckRedirect(req, []*http.Request{req})
		if err == nil {
			t.Errorf("expected CheckRedirect to block %q", target)
		} else if !errors.Is(err, ErrSSRFBlocked) {
			t.Errorf("expected ErrSSRFBlocked from CheckRedirect for %q, got %v", target, err)
		}
	}

	// 3. CheckRedirect blocks excessive redirect chains (>=5 hops).
	pubReq, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://8.8.8.8/", nil)
	via := make([]*http.Request, 5)
	if err := client.CheckRedirect(pubReq, via); !errors.Is(err, ErrSSRFBlocked) {
		t.Errorf("expected ErrSSRFBlocked on >=5 redirects, got %v", err)
	}
}
