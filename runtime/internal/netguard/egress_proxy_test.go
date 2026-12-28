package netguard

import (
	"bufio"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestWorkspaceEgressHTTPBodyTimeout(t *testing.T) {
	if !isolatedProxyTest(t) {
		return
	}
	operator := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "start")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
			io.WriteString(w, "late")
		}
	}))
	defer operator.Close()
	t.Setenv("HTTP_PROXY", operator.URL)
	h := NewWorkspaceEgressProxy(publicResolver(), 300*time.Millisecond)
	w := httptest.NewRecorder()
	start := time.Now()
	h.ServeHTTP(w, httptest.NewRequest("GET", "http://public.example/", nil))
	if w.Body.String() != "start" || time.Since(start) > 2*time.Second {
		t.Fatalf("forwarding exceeded body deadline or failed before headers: %q after %v", w.Body.String(), time.Since(start))
	}
}

func TestWorkspaceEgressProxy(t *testing.T) {
	if !isolatedProxyTest(t) {
		return
	}
	var hits atomic.Int32
	operator := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Header.Get("Proxy-Authorization") != "Basic "+base64.StdEncoding.EncodeToString([]byte("test:dummy")) {
			t.Error("incorrect upstream authentication")
		}
		if r.Method != http.MethodConnect {
			if r.URL.String() != "http://public.example/data?a=b" || r.Header.Get("X-Hop") != "" {
				t.Error("incorrect HTTP forwarding")
			}
			// net/http otherwise replaces Connection with close on a non-keepalive request.
			c, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			defer c.Close()
			io.WriteString(c, "HTTP/1.1 200 OK\r\nConnection: X-Hop\r\nX-Hop: remove\r\nProxy-Authenticate: remove\r\nContent-Length: 9\r\n\r\nforwarded")
			return
		}
		if r.Host != "public.example:443" || r.RequestURI != r.Host {
			t.Error("incorrect CONNECT authority")
		}
		c, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(5 * time.Second))
		io.WriteString(c, "HTTP/1.1 200 OK\r\n\r\nhello ")
		data, err := io.ReadAll(rw.Reader)
		if err != nil {
			t.Error(err)
			return
		}
		c.Write(data)
	}))
	defer operator.Close()
	u, _ := url.Parse(operator.URL)
	u.User = url.UserPassword("test", "dummy")
	t.Setenv("HTTP_PROXY", u.String())
	t.Setenv("HTTPS_PROXY", u.String())
	h := NewWorkspaceEgressProxy(publicResolver(), 3*time.Second)
	for _, host := range []string{"x.SVC.", "x.LOCAL.", "x.INTERNAL.", "x.cluster.local", " public.example", "public.example\t", "public.example\r\n", "user@public.example"} {
		req := httptest.NewRequest("CONNECT", "public.example:443", nil)
		req.URL.Host = host + ":443"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("CONNECT %q: got %d", host, w.Code)
		}
	}
	for _, authority := range []string{"localhost:80", "127.0.0.1:443", "10.0.0.1:8080", "172.18.0.1:80", "192.168.1.1:8443", "169.254.169.254:80", "100.64.0.1:80", "[::1]:443", "[fc00::1]:443", "x.svc:443", "x.local:80", "x.internal:80", "public.example:22", "public.example:5432", "public.example:6379", "public.example:8081", "public.example:9090", "public.example:9091"} {
		for _, req := range []*http.Request{httptest.NewRequest("CONNECT", authority, nil), httptest.NewRequest("GET", "http://"+authority, nil)} {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != 403 {
				t.Errorf("%s %s: got %d", req.Method, authority, w.Code)
			}
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("CONNECT", "public.example", nil))
	if w.Code != 403 || hits.Load() != 0 {
		t.Fatal("blocked target reached upstream or missing port accepted")
	}
	srv := httptest.NewServer(h)
	defer srv.Close()
	proxyURL, _ := url.Parse(srv.URL)
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}
	req, _ := http.NewRequest("GET", "http://public.example/data?a=b", nil)
	req.Header.Set("Connection", "X-Hop")
	req.Header.Set("X-Hop", "remove")
	req.Header.Set("Proxy-Authorization", "remove")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || string(body) != "forwarded" || resp.Header.Get("X-Hop") != "" || resp.Header.Get("Proxy-Authenticate") != "" {
		t.Fatalf("HTTP forwarding status=%d bytes=%d hop=%q hits=%d err=%v", resp.StatusCode, len(body), resp.Header.Get("X-Hop"), hits.Load(), err)
	}
	c, err := net.DialTimeout("tcp", proxyURL.Host, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprint(c, "CONNECT public.example:443 HTTP/1.1\r\nHost: public.example:443\r\n\r\nworld")
	br := bufio.NewReader(c)
	line, err := br.ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "HTTP/1.1 200 Connection Established") {
		t.Fatalf("CONNECT %q: %v", line, err)
	}
	c.(*net.TCPConn).CloseWrite()
	reply, err := io.ReadAll(br)
	if err != nil || string(reply) != "\r\nhello world" || hits.Load() != 2 {
		t.Fatalf("tunnel got %q: %v, hits=%d", reply, err, hits.Load())
	}
}
