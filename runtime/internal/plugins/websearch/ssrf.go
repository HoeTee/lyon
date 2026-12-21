package websearch

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"time"

	"github.com/king-ly01/lyon-core/internal/netguard"
)

// ErrSSRFBlocked is returned whenever a web_fetch target violates SSRF rules.
var ErrSSRFBlocked = netguard.ErrSSRFBlocked

// CheckIPAllowed delegates to netguard.CheckIPAllowed.
func CheckIPAllowed(addr netip.Addr) error {
	return netguard.CheckIPAllowed(addr)
}

// ValidateURL delegates to netguard.ValidateURL.
func ValidateURL(rawURL string) (*url.URL, error) {
	return netguard.ValidateURL(rawURL)
}

// CheckHostAllowed delegates to netguard.CheckHostAllowed.
func CheckHostAllowed(ctx context.Context, resolver *net.Resolver, host string) ([]netip.Addr, error) {
	return netguard.CheckHostAllowed(ctx, resolver, host)
}

// NewSSRFProtectedClient delegates to netguard.NewSSRFProtectedClient.
func NewSSRFProtectedClient(timeout time.Duration, resolver *net.Resolver) *http.Client {
	return netguard.NewSSRFProtectedClient(timeout, resolver)
}
