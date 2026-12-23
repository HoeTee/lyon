package market

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/king-ly01/lyon-core/internal/netguard"
	"github.com/king-ly01/lyon-core/internal/seams"
	"github.com/king-ly01/lyon-sdk/pluginv1"
)

const maxRawSkillBytes = 2 * 1024 * 1024 // 2 MiB max for a direct SKILL.md download

type SourceKind string

const (
	SourceGitHub     SourceKind = "GITHUB"
	SourceRawSkillMD SourceKind = "RAW_SKILL_MD"
	SourceRemoteMCP  SourceKind = "REMOTE_MCP"
)

// ParsedSource is the normalized dispatch target resolved from InstallRequest.SourceURL.
type ParsedSource struct {
	Kind   SourceKind
	GitHub GitHubRef
	URL    string
}

// GitHub usernames cannot contain dots, which prevents bare domains like "example.com/foo"
// from being mistaken for shorthand "<owner>/<repo>[@<skill>]".
var shorthandOwnerRe = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,37}[A-Za-z0-9])?$`)
var skillFilterRe = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,128}$`)

// ParseSourceURL classifies a unified online source_url / shorthand reference into a
// supported capability source or returns a strict typed MarketError.
func ParseSourceURL(raw string, hasMCPHint bool) (*ParsedSource, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, errInvalidPackage("source_url is empty", nil)
	}

	lower := strings.ToLower(s)

	// 1. Explicit github: prefix.
	if strings.HasPrefix(lower, "github:") {
		ref, err := ParseGitHubRef(s)
		if err != nil {
			return nil, err
		}
		return &ParsedSource{Kind: SourceGitHub, GitHub: ref}, nil
	}

	// 2. Reject obviously disallowed non-http(s) URL schemes immediately.
	if idx := strings.Index(s, "://"); idx > 0 {
		scheme := strings.ToLower(s[:idx])
		if scheme != "http" && scheme != "https" {
			return nil, errUnsupportedSource(fmt.Sprintf("unsupported URL scheme %q in %q (only http/https and github: are allowed)", scheme, raw))
		}
	} else {
		for _, badScheme := range []string{"file:", "ftp:", "ssh:", "javascript:", "data:", "mailto:", "ws:", "wss:"} {
			if strings.HasPrefix(lower, badScheme) {
				return nil, errUnsupportedSource(fmt.Sprintf("unsupported URL scheme in %q (only http/https and github: are allowed)", raw))
			}
		}
	}

	// 3. HTTP / HTTPS URLs.
	if strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "http://") {
		u, err := url.Parse(s)
		if err != nil || u.Hostname() == "" {
			return nil, errUnsupportedSource(fmt.Sprintf("invalid URL %q", raw))
		}
		host := strings.ToLower(u.Hostname())

		// 3a. GitHub web repo / tree / blob URLs.
		if host == "github.com" || host == "www.github.com" {
			ref, err := ParseGitHubRef(s)
			if err != nil {
				return nil, err
			}
			return &ParsedSource{Kind: SourceGitHub, GitHub: ref}, nil
		}

		// 3b. skills.sh links: https://skills.sh/<owner>/<repo>[/<skill>]
		if host == "skills.sh" || host == "www.skills.sh" {
			ref, err := parseSkillsShURL(u, raw)
			if err != nil {
				return nil, err
			}
			return &ParsedSource{Kind: SourceGitHub, GitHub: ref}, nil
		}

		// 3c. Direct raw SKILL.md URL (raw.githubusercontent.com or any public https://.../SKILL.md).
		if isDirectSkillMDURL(u) {
			return &ParsedSource{Kind: SourceRawSkillMD, URL: s}, nil
		}

		// 3d. Remote MCP endpoint URL (explicit MCP hints or MCP/SSE host/path conventions).
		if hasMCPHint || looksLikeMCPEndpoint(u) {
			return &ParsedSource{Kind: SourceRemoteMCP, URL: s}, nil
		}

		// 3e. Check private/loopback IP literal or localhost BEFORE generic unsupported host,
		// so SSRF attempts always surface SSRF_BLOCKED cleanly.
		if isDisallowedHostLiteral(host) {
			return nil, errSSRFBlocked(netguard.ErrSSRFBlocked, fmt.Sprintf("URL %q targets a blocked private/loopback host", raw))
		}

		return nil, errUnsupportedSource(fmt.Sprintf("unsupported source URL %q: host %q / path %q is neither a GitHub repo, skills.sh link, direct SKILL.md URL, nor a recognized MCP endpoint (/mcp or /sse)", raw, host, u.Path))
	}

	// 4. Shorthand <owner>/<repo>[@<skill>].
	if ref, ok, err := parseShorthandRef(s, raw); ok {
		if err != nil {
			return nil, err
		}
		return &ParsedSource{Kind: SourceGitHub, GitHub: ref}, nil
	}

	return nil, errUnsupportedSource(fmt.Sprintf("unrecognized source %q", raw))
}

func parseSkillsShURL(u *url.URL, raw string) (GitHubRef, error) {
	trimmed := strings.Trim(u.Path, "/")
	parts := strings.Split(trimmed, "/")
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return GitHubRef{}, errUnsupportedSource(fmt.Sprintf("invalid skills.sh URL %q: expected https://skills.sh/<owner>/<repo>[/<skill>]", raw))
	}
	owner, repo := parts[0], strings.TrimSuffix(parts[1], ".git")
	if !ghSegmentRe.MatchString(owner) || !ghSegmentRe.MatchString(repo) || owner == "." || owner == ".." || repo == "." || repo == ".." {
		return GitHubRef{}, errUnsupportedSource(fmt.Sprintf("invalid owner/repo in skills.sh URL %q", raw))
	}
	var skill string
	if len(parts) >= 3 {
		skill = strings.Trim(strings.Join(parts[2:], "/"), "/")
		if !skillFilterRe.MatchString(skill) || strings.Contains(skill, "..") {
			return GitHubRef{}, errUnsupportedSource(fmt.Sprintf("invalid skill filter %q in skills.sh URL %q", skill, raw))
		}
	}
	return GitHubRef{Owner: owner, Repo: repo, SkillFilter: skill}, nil
}

func parseShorthandRef(s, raw string) (GitHubRef, bool, error) {
	if strings.ContainsAny(s, " \t\r\n:") {
		return GitHubRef{}, false, nil
	}
	var skill string
	base := s
	if at := strings.IndexByte(s, '@'); at >= 0 {
		skill = strings.TrimSpace(s[at+1:])
		base = strings.TrimSpace(s[:at])
		if skill == "" {
			return GitHubRef{}, true, errUnsupportedSource(fmt.Sprintf("empty skill selector after '@' in %q", raw))
		}
	}
	parts := strings.Split(strings.Trim(base, "/"), "/")
	if len(parts) != 2 {
		return GitHubRef{}, false, nil
	}
	owner, repo := parts[0], strings.TrimSuffix(parts[1], ".git")
	if !shorthandOwnerRe.MatchString(owner) {
		return GitHubRef{}, false, nil
	}
	if !ghSegmentRe.MatchString(repo) || repo == "." || repo == ".." {
		return GitHubRef{}, true, errUnsupportedSource(fmt.Sprintf("invalid repository name in shorthand %q", raw))
	}
	if skill != "" && (!skillFilterRe.MatchString(skill) || strings.Contains(skill, "..")) {
		return GitHubRef{}, true, errUnsupportedSource(fmt.Sprintf("invalid skill filter %q in shorthand %q", skill, raw))
	}
	return GitHubRef{Owner: owner, Repo: repo, SkillFilter: skill}, true, nil
}

func isDirectSkillMDURL(u *url.URL) bool {
	base := strings.ToLower(path.Base(strings.TrimRight(u.Path, "/")))
	return base == "skill.md"
}

func looksLikeMCPEndpoint(u *url.URL) bool {
	host := strings.ToLower(u.Hostname())
	if strings.HasPrefix(host, "mcp.") || strings.Contains(host, ".mcp.") {
		return true
	}
	segs := strings.Split(strings.ToLower(strings.Trim(u.Path, "/")), "/")
	for _, seg := range segs {
		if seg == "mcp" || seg == "sse" {
			return true
		}
	}
	return false
}

func isDisallowedHostLiteral(host string) bool {
	clean := strings.TrimSpace(strings.TrimSuffix(host, "."))
	if strings.EqualFold(clean, "localhost") || strings.HasSuffix(strings.ToLower(clean), ".localhost") {
		return true
	}
	if ip, err := netip.ParseAddr(clean); err == nil {
		return netguard.CheckIPAllowed(ip) != nil
	}
	return false
}

// FetchRawSkillBundle downloads a single direct SKILL.md URL with SSRF protection,
// size capping, and strict UTF-8 / non-HTML validation.
func FetchRawSkillBundle(ctx context.Context, rawURL string, opts FetchOptions) (*FetchedBundle, error) {
	allowPrivate := strings.EqualFold(strings.TrimSpace(os.Getenv("ALLOW_PRIVATE_MARKET_ENDPOINTS")), "true")
	if opts.HTTPClient == nil && !allowPrivate {
		if _, _, err := netguard.ValidatePublicURL(ctx, nil, rawURL); err != nil {
			if errors.Is(err, netguard.ErrSSRFBlocked) {
				return nil, errSSRFBlocked(err, fmt.Sprintf("blocked unsafe SKILL.md URL %q: %v", rawURL, err))
			}
			return nil, errInvalidPackage(fmt.Sprintf("resolve SKILL.md URL %q failed: %v", rawURL, err), err)
		}
	} else {
		if _, err := netguard.ValidateURL(rawURL); err != nil {
			return nil, errUnsupportedSource(fmt.Sprintf("invalid SKILL.md URL %q: %v", rawURL, err))
		}
	}

	client := opts.HTTPClient
	if client == nil {
		client = netguard.NewSSRFProtectedClient(30*time.Second, nil)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, errUnsupportedSource(fmt.Sprintf("invalid SKILL.md URL %q: %v", rawURL, err))
	}
	req.Header.Set("Accept", "text/markdown, text/plain;q=0.9, */*;q=0.1")
	req.Header.Set("User-Agent", "lyon-core-market/1.0")

	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, netguard.ErrSSRFBlocked) {
			return nil, errSSRFBlocked(err, fmt.Sprintf("blocked unsafe redirect/target for %q: %v", rawURL, err))
		}
		return nil, errInvalidPackage(fmt.Sprintf("failed to download SKILL.md from %q: %v", rawURL, err), err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, errInvalidPackage(fmt.Sprintf("failed to download SKILL.md from %q: upstream returned HTTP %d", rawURL, resp.StatusCode), nil)
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxRawSkillBytes+1))
	if err != nil {
		return nil, errInvalidPackage(fmt.Sprintf("read SKILL.md body from %q failed: %v", rawURL, err), err)
	}
	if len(raw) > maxRawSkillBytes {
		return nil, errInvalidPackage(fmt.Sprintf("SKILL.md from %q exceeds max %d bytes", rawURL, maxRawSkillBytes), nil)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, errInvalidPackage(fmt.Sprintf("SKILL.md from %q is empty", rawURL), nil)
	}
	if !utf8.Valid(raw) {
		return nil, errInvalidPackage(fmt.Sprintf("SKILL.md from %q is not valid UTF-8 Markdown", rawURL), nil)
	}
	if looksLikeHTMLDocument(resp.Header.Get("Content-Type"), raw) {
		return nil, errInvalidPackage(fmt.Sprintf("URL %q returned an HTML page instead of raw SKILL.md Markdown (check the raw file URL or login wall)", rawURL), nil)
	}

	fallbackName := deriveSkillNameFromURL(rawURL)
	parsed := ParseSkillMarkdown(raw, "SKILL.md", fallbackName)
	pkgID := SanitizePackageID(cmp.Or(parsed.Frontmatter.Name, fallbackName))
	displayName := cmp.Or(parsed.Frontmatter.Name, fallbackName, pkgID)

	files := map[string][]byte{"SKILL.md": raw}
	modes := map[string]int64{"SKILL.md": 0o644}
	return buildBundleFromFiles(files, modes, pkgID, displayName, rawURL, cmp.Or(parsed.Frontmatter.Version, "1.0.0"))
}

func looksLikeHTMLDocument(contentType string, raw []byte) bool {
	ct := strings.ToLower(strings.TrimSpace(contentType))
	if strings.Contains(ct, "text/html") || strings.Contains(ct, "application/xhtml+xml") {
		return true
	}
	head := raw
	if len(head) > 512 {
		head = head[:512]
	}
	trimmed := strings.ToLower(strings.TrimSpace(string(head)))
	if strings.HasPrefix(trimmed, "<!doctype html") ||
		strings.HasPrefix(trimmed, "<html") ||
		strings.HasPrefix(trimmed, "<head") ||
		strings.HasPrefix(trimmed, "<body") {
		return true
	}
	if strings.HasPrefix(trimmed, "<!--") && strings.Contains(trimmed, "<html") {
		return true
	}
	return false
}

func deriveSkillNameFromURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "remote-skill"
	}
	dir := strings.Trim(path.Dir(u.Path), "/")
	if dir != "" && dir != "." {
		seg := path.Base(dir)
		if seg != "" && seg != "." && seg != "/" && !strings.EqualFold(seg, "main") && !strings.EqualFold(seg, "master") {
			return seg
		}
	}
	if h := strings.TrimSpace(u.Hostname()); h != "" {
		return h
	}
	return "remote-skill"
}

type mcpServerSnippetEntry struct {
	URL       string            `json:"url"`
	Type      string            `json:"type"`
	Transport string            `json:"transport"`
	Headers   map[string]string `json:"headers"`
	Command   string            `json:"command"`
	Args      []string          `json:"args"`
	Env       map[string]string `json:"env"`
	Cwd       string            `json:"cwd"`
}

func parseMCPServersSnippet(rawJSON string) (map[string]mcpServerSnippetEntry, error) {
	trimmed := strings.TrimSpace(rawJSON)
	if trimmed == "" {
		return nil, errInvalidPackage("mcp_servers_json is empty", nil)
	}
	var parsed struct {
		MCPServers map[string]mcpServerSnippetEntry `json:"mcpServers"`
		Servers    map[string]mcpServerSnippetEntry `json:"servers"`
	}
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return nil, errInvalidPackage(fmt.Sprintf("malformed mcp_servers_json: %v", err), err)
	}
	combined := make(map[string]mcpServerSnippetEntry)
	for k, v := range parsed.Servers {
		combined[strings.TrimSpace(k)] = v
	}
	for k, v := range parsed.MCPServers {
		combined[strings.TrimSpace(k)] = v
	}
	if len(combined) == 0 {
		return nil, errInvalidPackage("mcp_servers_json must contain a non-empty \"mcpServers\" (or \"servers\") object", nil)
	}
	for name, cfg := range combined {
		if name == "" {
			return nil, errInvalidPackage("mcpServers contains an entry with an empty server name", nil)
		}
		if strings.TrimSpace(cfg.URL) == "" && strings.TrimSpace(cfg.Command) == "" {
			return nil, errInvalidPackage(fmt.Sprintf("mcpServers entry %q must specify either \"url\" (remote MCP) or \"command\" (stdio MCP)", name), nil)
		}
		if strings.TrimSpace(cfg.Command) != "" {
			if err := validateStdioCommand(name, cfg.Command, cfg.Args); err != nil {
				return nil, err
			}
		}
	}
	return combined, nil
}

func validateStdioCommand(name, command string, args []string) error {
	cmd := strings.TrimSpace(command)
	if cmd == "" || strings.ContainsAny(cmd, "\x00\r\n") {
		return errInvalidPackage(fmt.Sprintf("mcpServers entry %q has an invalid stdio command", name), nil)
	}
	for _, a := range args {
		if strings.ContainsRune(a, '\x00') {
			return errInvalidPackage(fmt.Sprintf("mcpServers entry %q has invalid NUL byte in args", name), nil)
		}
	}
	return nil
}

func normalizeSnippetTransport(transport, typ string) string {
	raw := strings.ToUpper(strings.TrimSpace(cmp.Or(transport, typ)))
	switch raw {
	case "", "HTTP", "STREAMABLE_HTTP", "STREAMABLE-HTTP":
		return "STREAMABLE_HTTP"
	case "SSE", "HTTP_SSE", "HTTP-SSE":
		return "HTTP_SSE"
	default:
		return raw
	}
}

func (s *Service) installMCPServersJSON(ctx context.Context, userID string, isAdmin bool, scope string, req InstallRequest) (*InstallResult, error) {
	entries, err := parseMCPServersSnippet(req.MCPServersJSON)
	if err != nil {
		return nil, err
	}
	ps, err := s.pkgStore()
	if err != nil {
		return nil, err
	}

	names := make([]string, 0, len(entries))
	for k := range entries {
		names = append(names, k)
	}
	sort.Strings(names)

	var (
		lastPkg     *seams.UserPackage
		savedMCP    []seams.MCPServer
		allSyncs    []seams.WorkspacePackageSync
	)

	for _, name := range names {
		cfg := entries[name]
		if rawURL := strings.TrimSpace(cfg.URL); rawURL != "" {
			mergedHeaders := make(map[string]string, len(cfg.Headers)+len(req.Headers))
			for k, v := range cfg.Headers {
				mergedHeaders[k] = v
			}
			for k, v := range req.Headers {
				mergedHeaders[k] = v
			}
			subReq := InstallRequest{
				RequestID:    req.RequestID,
				MCPURL:       rawURL,
				MCPName:      name,
				MCPTransport: normalizeSnippetTransport(cfg.Transport, cfg.Type),
				AuthToken:    req.AuthToken,
				Headers:      mergedHeaders,
				Scope:        scope,
			}
			res, err := s.installRemoteMCP(ctx, userID, scope, subReq)
			if err != nil {
				return nil, err
			}
			lastPkg = res.Package
			savedMCP = append(savedMCP, res.MCPServers...)
			continue
		}

		// Stdio workspace MCP entry
		pkgID := SanitizePackageID("mcp-" + name)
		spec := pluginv1.MCPServerSpec{
			Name:      name,
			Transport: "stdio",
			Command:   strings.TrimSpace(cfg.Command),
			Args:      cfg.Args,
			Env:       cfg.Env,
			WorkDir:   strings.TrimSpace(cfg.Cwd),
			PackageID: pkgID,
			Enabled:   true,
		}
		specBytes, _ := json.Marshal([]pluginv1.MCPServerSpec{spec})
		cmdJSON, _ := json.Marshal(map[string]any{
			"command":  spec.Command,
			"args":     spec.Args,
			"env":      spec.Env,
			"work_dir": spec.WorkDir,
		})
		srv, err := s.Repo.UpsertMCPServer(ctx, seams.MCPServer{
			UserID:       userID,
			Name:         name,
			ScopeDefault: "GLOBAL",
			TenantScope:  scope,
			PackageID:    pkgID,
			Transport:    "STDIO",
			Placement:    "CLOUD_WORKSPACE",
			CommandJSON:  cmdJSON,
			Enabled:      true,
		})
		if err != nil {
			return nil, fmt.Errorf("register stdio mcp server %q: %w", name, err)
		}
		pkg, err := ps.UpsertUserPackage(ctx, seams.UserPackage{
			UserID:      userID,
			PackageID:   pkgID,
			Kind:        pluginv1.PackageKindToolPack,
			Scope:       scope,
			DisplayName: name,
			SourceRef:   "mcp-json:" + name,
			Version:     "stdio",
			MCPSpecJSON: string(specBytes),
			SkillCount:  0,
		})
		if err != nil {
			return nil, fmt.Errorf("save stdio mcp package %q: %w", name, err)
		}
		lastPkg = pkg
		savedMCP = append(savedMCP, *srv)
	}

	if s.Registry != nil {
		_, _ = s.Registry.BumpVersion(ctx)
	}

	return &InstallResult{
		Package:        lastPkg,
		MCPServers:     savedMCP,
		WorkspaceSyncs: allSyncs,
	}, nil
}

func formatMCPProbeHint(err error) string {
	if err == nil {
		return ""
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "401") || strings.Contains(msg, "unauthorized"):
		return " (HTTP 401 Unauthorized — please provide an Auth Token or Authorization header)"
	case strings.Contains(msg, "403") || strings.Contains(msg, "forbidden"):
		return " (HTTP 403 Forbidden — verify Auth Token permissions)"
	case strings.Contains(msg, "404") || strings.Contains(msg, "not found"):
		return " (HTTP 404 Not Found — verify the MCP endpoint URL and transport)"
	case errors.Is(err, context.DeadlineExceeded) || strings.Contains(msg, "timeout") || strings.Contains(msg, "deadline exceeded"):
		return " (timed out after 10s — verify endpoint reachability)"
	default:
		return ""
	}
}
