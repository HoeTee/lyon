package netguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"

	"github.com/king-ly01/lyon-core/internal/seams"
)

// ErrSSRFBlocked is returned whenever an outbound target violates SSRF rules.
var ErrSSRFBlocked = fmt.Errorf("%w: ssrf target blocked", seams.ErrForbidden)

var blockedCIDRs = mustParseCIDRs([]string{
	"0.0.0.0/8",
	"10.0.0.0/8",
	"100.64.0.0/10",
	"127.0.0.0/8",
	"169.254.0.0/16",
	"172.16.0.0/12",
	"192.168.0.0/16",
	"224.0.0.0/4",
	"240.0.0.0/4",
	"::/128",
	"::1/128",
	"fc00::/7",
	"fe80::/10",
	"ff00::/8",
})

func mustParseCIDRs(list []string) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(list))
	for _, s := range list {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}

// CheckIPAllowed returns ErrSSRFBlocked if addr falls inside any loopback, RFC1918 private,
// link-local/metadata, CGNAT, unspecified, unique-local IPv6, or multicast range.
func CheckIPAllowed(addr netip.Addr) error {
	if !addr.IsValid() {
		return fmt.Errorf("%w: invalid IP", ErrSSRFBlocked)
	}
	ip := addr.Unmap()
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() || ip.IsInterfaceLocalMulticast() {
		return fmt.Errorf("%w: restricted address %s", ErrSSRFBlocked, ip)
	}
	for _, pfx := range blockedCIDRs {
		if pfx.Contains(ip) {
			return fmt.Errorf("%w: address %s in blocked CIDR %s", ErrSSRFBlocked, ip, pfx)
		}
	}
	return nil
}

// ValidateURL parses rawURL and ensures only http/https schemes with non-empty host are accepted.
func ValidateURL(rawURL string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, fmt.Errorf("%w: invalid url: %v", ErrSSRFBlocked, err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("%w: disallowed scheme %q", ErrSSRFBlocked, u.Scheme)
	}
	if u.Hostname() == "" {
		return nil, fmt.Errorf("%w: empty hostname", ErrSSRFBlocked)
	}
	return u, nil
}

// CheckHostAllowed resolves host (or parses IP literal) and verifies every IP is public.
func CheckHostAllowed(ctx context.Context, resolver *net.Resolver, host string) ([]netip.Addr, error) {
	clean := strings.TrimSpace(strings.TrimSuffix(host, "."))
	if clean == "" {
		return nil, fmt.Errorf("%w: empty host", ErrSSRFBlocked)
	}
	lower := strings.ToLower(clean)
	for _, suffix := range []string{"localhost", "local", "internal", "svc"} {
		if lower == suffix || strings.HasSuffix(lower, "."+suffix) {
			return nil, fmt.Errorf("%w: restricted hostname", ErrSSRFBlocked)
		}
	}
	if ip, err := netip.ParseAddr(clean); err == nil {
		if err := CheckIPAllowed(ip); err != nil {
			return nil, err
		}
		return []netip.Addr{ip.Unmap()}, nil
	}
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	ips, err := resolver.LookupNetIP(ctx, "ip", clean)
	if err != nil {
		return nil, fmt.Errorf("resolve host %s: %w", clean, err)
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("%w: no DNS records for %s", ErrSSRFBlocked, clean)
	}
	allowed := make([]netip.Addr, 0, len(ips))
	for _, ip := range ips {
		if err := CheckIPAllowed(ip); err != nil {
			return nil, err
		}
		allowed = append(allowed, ip.Unmap())
	}
	return allowed, nil
}

// ValidatePublicURL validates both URL syntax/scheme and resolves the host to ensure
// every resolved IP is publicly routable (not loopback, private, link-local, or metadata).
func ValidatePublicURL(ctx context.Context, resolver *net.Resolver, rawURL string) (*url.URL, []netip.Addr, error) {
	u, err := ValidateURL(rawURL)
	if err != nil {
		return nil, nil, err
	}
	ips, err := CheckHostAllowed(ctx, resolver, u.Hostname())
	if err != nil {
		return nil, nil, err
	}
	return u, ips, nil
}

// ProtectedTransport binds the proxy exception to a single validated request.
// A socket allowlist alone would also exempt direct NO_PROXY and raw websocket dials.
type ProtectedTransport struct{ *http.Transport }
type proxySocketKey struct{}

func proxySocket(u *url.URL) (string, error) {
	port := u.Port()
	switch u.Scheme {
	case "http":
		if port == "" {
			port = "80"
		}
	case "https":
		if port == "" {
			port = "443"
		}
	default:
		return "", errors.New("unsupported operator proxy scheme")
	}
	return net.JoinHostPort(u.Hostname(), port), nil
}

func (t *ProtectedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	proxy, err := http.ProxyFromEnvironment(req)
	var socket string
	if err == nil && proxy != nil {
		socket, err = proxySocket(proxy)
	}
	if err != nil {
		if req.Body != nil {
			req.Body.Close()
		}
		return nil, err
	}
	ctx := context.WithValue(req.Context(), proxySocketKey{}, socket)
	resp, err := t.Transport.RoundTrip(req.WithContext(ctx))
	if resp != nil {
		resp.Request = req
	}
	return resp, err
}

// NewSSRFProtectedTransport builds an http.Transport hardened against SSRF and DNS rebinding
// using pinned DNS resolution in DialContext and net.Dialer.Control IP validation.
func NewSSRFProtectedTransport(timeout time.Duration, resolver *net.Resolver) *ProtectedTransport {
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	return &ProtectedTransport{&http.Transport{
		Proxy: func(req *http.Request) (*url.URL, error) {
			proxy, err := http.ProxyFromEnvironment(req)
			if err != nil || proxy == nil {
				return nil, err
			}
			if req.URL.Opaque != "" || (req.Host != "" && req.Host != req.URL.Host) {
				return nil, ErrSSRFBlocked
			}
			if _, _, err := ValidatePublicURL(req.Context(), resolver, req.URL.String()); err != nil {
				return nil, err
			}
			return proxy, nil
		},
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if ctx.Value(proxySocketKey{}) == addr {
				return (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, network, addr)
			}
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, fmt.Errorf("%w: invalid target %q", ErrSSRFBlocked, addr)
			}
			ips, err := CheckHostAllowed(ctx, resolver, host)
			if err != nil {
				return nil, err
			}
			return dialPublic(ctx, network, ips, port)
		},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: timeout,
		DisableKeepAlives:     true,
	}}
}

func dialPublic(ctx context.Context, network string, ips []netip.Addr, port string) (net.Conn, error) {
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
		Control: func(network, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return fmt.Errorf("%w: bad dial address %q", ErrSSRFBlocked, address)
			}
			ip, err := netip.ParseAddr(host)
			if err != nil {
				return fmt.Errorf("%w: non-IP dial address %q", ErrSSRFBlocked, address)
			}
			return CheckIPAllowed(ip)
		},
	}

	var lastErr error
	for _, ip := range ips {
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errors.New("dial failed")
	}
	return nil, lastErr
}

// NewSSRFProtectedClient builds an http.Client hardened against SSRF, DNS rebinding,
// and 302 redirect bypasses using pinned DNS resolution, net.Dialer.Control, and CheckRedirect.
func NewSSRFProtectedClient(timeout time.Duration, resolver *net.Resolver) *http.Client {
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: NewSSRFProtectedTransport(timeout, resolver),
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("%w: too many redirects", ErrSSRFBlocked)
			}
			if _, _, err := ValidatePublicURL(req.Context(), resolver, req.URL.String()); err != nil {
				return err
			}
			return nil
		},
	}
}
