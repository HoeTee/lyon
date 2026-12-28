package netguard

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"
	"unicode"
)

// NewWorkspaceEgressProxy serves absolute-form HTTP requests and CONNECT tunnels.
func NewWorkspaceEgressProxy(resolver *net.Resolver, timeout time.Duration) http.Handler {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	slots := make(chan struct{}, 128)
	forward := &httputil.ReverseProxy{
		Transport: NewSSRFProtectedTransport(timeout, resolver),
		Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.Host = r.Out.URL.Host
			r.Out.URL.RawQuery = r.In.URL.RawQuery
			r.Out.Header.Del("Proxy-Authorization")
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) { http.Error(w, "upstream unavailable", 502) },
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			http.Error(w, "proxy busy", http.StatusServiceUnavailable)
			return
		}
		u := *r.URL
		connect := r.Method == http.MethodConnect
		if connect {
			if _, _, err := net.SplitHostPort(u.Host); err != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
				http.Error(w, "invalid authority", http.StatusForbidden)
				return
			}
			u.Scheme = "https"
		}
		port := u.Port()
		if !connect && port == "" && !strings.HasSuffix(u.Host, ":") {
			port = "80"
		}
		if (!connect && u.Scheme != "http") || u.User != nil || u.Opaque != "" || u.Hostname() == "" ||
			strings.ContainsAny(u.Host, "%@/\\?#") || strings.IndexFunc(u.Host, unicode.IsSpace) >= 0 || r.Header.Get("Upgrade") != "" {
			http.Error(w, "invalid proxy request", 403)
			return
		}
		switch port {
		case "80", "443", "8080", "8443":
		default:
			http.Error(w, "forbidden port", 403)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		ips, err := CheckHostAllowed(ctx, resolver, u.Hostname())
		if err != nil {
			http.Error(w, "forbidden target", 403)
			return
		}
		if !connect {
			forward.ServeHTTP(w, r.WithContext(ctx))
			return
		}
		proxy, err := http.ProxyFromEnvironment(&http.Request{URL: &u})
		var upstream net.Conn
		var reader io.Reader
		if err == nil && proxy != nil {
			upstream, reader, err = connectUpstream(ctx, proxy, net.JoinHostPort(u.Hostname(), port))
		} else if err == nil {
			upstream, err = dialPublic(ctx, "tcp", ips, port)
			reader = upstream
		}
		if err != nil {
			http.Error(w, "upstream unavailable", 502)
			return
		}
		defer upstream.Close()
		client, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			http.Error(w, "cannot tunnel", 500)
			return
		}
		defer client.Close()
		stop := context.AfterFunc(r.Context(), func() { client.Close(); upstream.Close() })
		defer stop()
		refresh := func() {
			deadline := time.Now().Add(timeout)
			client.SetDeadline(deadline)
			upstream.SetDeadline(deadline)
		}
		refresh()
		if _, err = io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			return
		}
		// Reading past buffered data through net/http's reader cancels the
		// request on half-close, dropping replies still in flight.
		input := io.MultiReader(io.LimitReader(rw.Reader, int64(rw.Reader.Buffered())), client)
		done := make(chan struct{})
		go func() {
			defer close(done)
			io.Copy(activeWriter{client, refresh}, reader)
			client.Close()
			upstream.Close()
		}()
		_, err = io.Copy(activeWriter{upstream, refresh}, input)
		// Allow a final reply after client EOF, but never let a streaming
		// upstream keep a disconnected client's slot indefinitely.
		if half, ok := upstream.(interface{ CloseWrite() error }); ok && err == nil && half.CloseWrite() == nil {
			select {
			case <-done:
				return
			case <-time.After(min(timeout, time.Second)):
			}
		}
		client.Close()
		upstream.Close()
		<-done
	})
}

type activeWriter struct {
	w       io.Writer
	refresh func()
}

func (w activeWriter) Write(p []byte) (int, error) {
	w.refresh()
	return w.w.Write(p)
}

func connectUpstream(ctx context.Context, proxy *url.URL, target string) (net.Conn, io.Reader, error) {
	addr, err := proxySocket(proxy)
	if err != nil {
		return nil, nil, err
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, nil, err
	}
	if proxy.Scheme == "https" {
		conn = tls.Client(conn, &tls.Config{ServerName: proxy.Hostname()})
	}
	deadline, _ := ctx.Deadline()
	conn.SetDeadline(deadline)
	req := &http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: target}, Host: target, Header: make(http.Header)}
	if proxy.User != nil {
		pass, _ := proxy.User.Password()
		req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(proxy.User.Username()+":"+pass)))
	}
	if err := req.Write(conn); err != nil {
		conn.Close()
		return nil, nil, err
	}
	limited := &io.LimitedReader{R: conn, N: 64 << 10}
	br := bufio.NewReader(limited)
	resp, err := http.ReadResponse(br, req)
	if err != nil || resp.StatusCode != http.StatusOK {
		conn.Close()
		return nil, nil, errors.New("operator CONNECT failed")
	}
	// Preserve any tunnel bytes buffered while reading the response headers.
	return conn, io.MultiReader(io.LimitReader(br, int64(br.Buffered())), conn), nil
}
