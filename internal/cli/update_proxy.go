package cli

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const (
	gsettingsProxyTimeout              = 1500 * time.Millisecond
	defaultUpdateDialTimeout           = 15 * time.Second
	defaultUpdateTLSHandshake          = 15 * time.Second
	defaultUpdateResponseHeaderTimeout = 20 * time.Second
)

type gnomeProxyConfig struct {
	Mode        string
	HTTPHost    string
	HTTPPort    int
	HTTPAuth    bool
	HTTPUser    string
	HTTPPass    string
	HTTPSHost   string
	HTTPSPort   int
	SOCKSHost   string
	SOCKSPort   int
	IgnoreHosts []string
}

var (
	gnomeSettingsQuery          = queryGSettingsValue
	updateDialTimeout           = defaultUpdateDialTimeout
	updateTLSHandshakeTimeout   = defaultUpdateTLSHandshake
	updateResponseHeaderTimeout = defaultUpdateResponseHeaderTimeout
)

func newUpdateHTTPClient() *http.Client {
	base, ok := http.DefaultTransport.(*http.Transport)
	var tr *http.Transport
	if ok && base != nil {
		tr = base.Clone()
	} else {
		tr = &http.Transport{}
	}
	dialer := &net.Dialer{
		Timeout:   updateDialTimeout,
		KeepAlive: 30 * time.Second,
	}
	tr.DialContext = dialer.DialContext
	tr.TLSHandshakeTimeout = updateTLSHandshakeTimeout
	tr.ResponseHeaderTimeout = updateResponseHeaderTimeout
	tr.Proxy = updateProxyFunc()
	return &http.Client{Transport: tr}
}

func firstEnv(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

func hasProxyEnvVars() bool {
	return firstEnv(
		"HTTPS_PROXY", "https_proxy",
		"HTTP_PROXY", "http_proxy",
		"ALL_PROXY", "all_proxy",
	) != ""
}

func envProxyForRequest(req *http.Request) (*url.URL, error) {
	if req == nil || req.URL == nil {
		return nil, nil
	}
	if noProxy := firstEnv("NO_PROXY", "no_proxy"); noProxy != "" {
		var rules []string
		for _, item := range strings.Split(noProxy, ",") {
			if r := strings.TrimSpace(item); r != "" {
				rules = append(rules, r)
			}
		}
		if gnomeHostIgnored(req.URL, rules) {
			return nil, nil
		}
	}
	var raw string
	switch strings.ToLower(req.URL.Scheme) {
	case "https":
		raw = firstEnv("HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy")
	case "http":
		raw = firstEnv("HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy")
	default:
		raw = firstEnv("ALL_PROXY", "all_proxy")
	}
	if raw == "" {
		return nil, nil
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	return url.Parse(raw)
}

// updateProxyFunc resolves proxies from standard environment variables first,
// falling back to Linux GNOME desktop proxy settings via gsettings when no
// HTTP/HTTPS/ALL proxy env var is configured.
func updateProxyFunc() func(*http.Request) (*url.URL, error) {
	if hasProxyEnvVars() {
		return envProxyForRequest
	}
	cfg, ok := loadGNOMEProxyConfig()
	if !ok {
		return envProxyForRequest
	}
	return func(req *http.Request) (*url.URL, error) {
		if req == nil || req.URL == nil {
			return nil, nil
		}
		if gnomeHostIgnored(req.URL, cfg.IgnoreHosts) {
			return nil, nil
		}
		return cfg.proxyForScheme(req.URL.Scheme), nil
	}
}

func (c gnomeProxyConfig) proxyForScheme(scheme string) *url.URL {
	switch strings.ToLower(strings.TrimSpace(scheme)) {
	case "https":
		if u := buildProxyURL("http", c.HTTPSHost, c.HTTPSPort, "", ""); u != nil {
			return u
		}
		if u := c.httpProxyURL(); u != nil {
			return u
		}
		return buildProxyURL("socks5", c.SOCKSHost, c.SOCKSPort, "", "")
	case "http":
		if u := c.httpProxyURL(); u != nil {
			return u
		}
		return buildProxyURL("socks5", c.SOCKSHost, c.SOCKSPort, "", "")
	default:
		return buildProxyURL("socks5", c.SOCKSHost, c.SOCKSPort, "", "")
	}
}

func (c gnomeProxyConfig) httpProxyURL() *url.URL {
	user, pass := "", ""
	if c.HTTPAuth {
		user, pass = c.HTTPUser, c.HTTPPass
	}
	return buildProxyURL("http", c.HTTPHost, c.HTTPPort, user, pass)
}

func buildProxyURL(defaultScheme, rawHost string, port int, user, pass string) *url.URL {
	host := strings.TrimSpace(rawHost)
	if host == "" || port <= 0 || port > 65535 {
		return nil
	}
	scheme := defaultScheme
	if strings.Contains(host, "://") {
		if parsed, err := url.Parse(host); err == nil && parsed.Hostname() != "" {
			if parsed.Scheme != "" {
				scheme = parsed.Scheme
			}
			host = parsed.Hostname()
		}
	}
	host = strings.Trim(host, "[]")
	if host == "" {
		return nil
	}
	u := &url.URL{
		Scheme: scheme,
		Host:   net.JoinHostPort(host, strconv.Itoa(port)),
	}
	if user != "" {
		if pass != "" {
			u.User = url.UserPassword(user, pass)
		} else {
			u.User = url.User(user)
		}
	}
	return u
}

func loadGNOMEProxyConfig() (gnomeProxyConfig, bool) {
	if _, err := exec.LookPath("gsettings"); err != nil {
		return gnomeProxyConfig{}, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), gsettingsProxyTimeout)
	defer cancel()

	modeRaw, err := gnomeSettingsQuery(ctx, "org.gnome.system.proxy", "mode")
	if err != nil {
		return gnomeProxyConfig{}, false
	}
	mode := parseGSettingsString(modeRaw)
	if !strings.EqualFold(mode, "manual") {
		return gnomeProxyConfig{}, false
	}

	cfg := gnomeProxyConfig{Mode: mode}
	if raw, err := gnomeSettingsQuery(ctx, "org.gnome.system.proxy", "ignore-hosts"); err == nil {
		cfg.IgnoreHosts = parseGSettingsStringList(raw)
	}
	if raw, err := gnomeSettingsQuery(ctx, "org.gnome.system.proxy.https", "host"); err == nil {
		cfg.HTTPSHost = parseGSettingsString(raw)
	}
	if raw, err := gnomeSettingsQuery(ctx, "org.gnome.system.proxy.https", "port"); err == nil {
		cfg.HTTPSPort = parseGSettingsInt(raw)
	}
	if raw, err := gnomeSettingsQuery(ctx, "org.gnome.system.proxy.http", "host"); err == nil {
		cfg.HTTPHost = parseGSettingsString(raw)
	}
	if raw, err := gnomeSettingsQuery(ctx, "org.gnome.system.proxy.http", "port"); err == nil {
		cfg.HTTPPort = parseGSettingsInt(raw)
	}
	if raw, err := gnomeSettingsQuery(ctx, "org.gnome.system.proxy.http", "use-authentication"); err == nil {
		cfg.HTTPAuth = strings.EqualFold(strings.TrimSpace(raw), "true")
	}
	if cfg.HTTPAuth {
		if raw, err := gnomeSettingsQuery(ctx, "org.gnome.system.proxy.http", "authentication-user"); err == nil {
			cfg.HTTPUser = parseGSettingsString(raw)
		}
		if raw, err := gnomeSettingsQuery(ctx, "org.gnome.system.proxy.http", "authentication-password"); err == nil {
			cfg.HTTPPass = parseGSettingsString(raw)
		}
	}
	if raw, err := gnomeSettingsQuery(ctx, "org.gnome.system.proxy.socks", "host"); err == nil {
		cfg.SOCKSHost = parseGSettingsString(raw)
	}
	if raw, err := gnomeSettingsQuery(ctx, "org.gnome.system.proxy.socks", "port"); err == nil {
		cfg.SOCKSPort = parseGSettingsInt(raw)
	}
	return cfg, true
}

func queryGSettingsValue(ctx context.Context, schema, key string) (string, error) {
	out, err := exec.CommandContext(ctx, "gsettings", "get", schema, key).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func parseGSettingsString(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) >= 2 && ((s[0] == '\'' && s[len(s)-1] == '\'') || (s[0] == '"' && s[len(s)-1] == '"')) {
		s = s[1 : len(s)-1]
	}
	return strings.TrimSpace(s)
}

func parseGSettingsInt(raw string) int {
	s := strings.TrimSpace(raw)
	// Strip optional GVariant type prefix like "int32 8080".
	if fields := strings.Fields(s); len(fields) > 1 {
		s = fields[len(fields)-1]
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0
	}
	return n
}

func parseGSettingsStringList(raw string) []string {
	s := strings.TrimSpace(raw)
	if s == "" || strings.HasPrefix(s, "@as ") || s == "@as []" {
		return nil
	}
	s = strings.TrimPrefix(s, "[")
	s = strings.TrimSuffix(s, "]")
	if strings.TrimSpace(s) == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(s, ",") {
		item := parseGSettingsString(part)
		if item != "" {
			out = append(out, item)
		}
	}
	return out
}

func gnomeHostIgnored(target *url.URL, ignore []string) bool {
	if target == nil || len(ignore) == 0 {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(target.Hostname()))
	if host == "" {
		return false
	}
	targetIP := net.ParseIP(host)
	for _, rule := range ignore {
		r := strings.ToLower(strings.TrimSpace(rule))
		if r == "" {
			continue
		}
		if r == "*" {
			return true
		}
		if targetIP != nil {
			if _, ipNet, err := net.ParseCIDR(r); err == nil && ipNet.Contains(targetIP) {
				return true
			}
			if ip := net.ParseIP(strings.Trim(r, "[]")); ip != nil && ip.Equal(targetIP) {
				return true
			}
		}
		if host == r {
			return true
		}
		if suffix, ok := strings.CutPrefix(r, "*."); ok && suffix != "" {
			if host == suffix || strings.HasSuffix(host, "."+suffix) {
				return true
			}
		}
		if strings.HasPrefix(r, ".") && strings.HasSuffix(host, r) {
			return true
		}
	}
	return false
}
