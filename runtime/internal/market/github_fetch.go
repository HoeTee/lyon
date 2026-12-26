package market

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"gopkg.in/yaml.v3"
	"io"
	"net/http"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/king-ly01/lyon-core/internal/netguard"
	"github.com/king-ly01/lyon-sdk/pluginv1"
)

const (
	maxFetchArchiveBytes  = 24 * 1024 * 1024 // 24 MiB compressed download/upload (safe for 512Mi CP pods)
	maxBundleUnpackedSize = 64 * 1024 * 1024 // 64 MiB unpacked
	maxBundleFiles        = 4000
)

var ghSegmentRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}$`)
var ghRefRe = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,128}$`)

// GitHubRef represents a parsed github:owner/repo[@ref] reference with optional subpath or skill filter.
type GitHubRef struct {
	Owner       string
	Repo        string
	Ref         string
	Subpath     string
	SkillFilter string
}

func (r GitHubRef) Canonical() string {
	base := fmt.Sprintf("github:%s/%s", r.Owner, r.Repo)
	if r.Subpath != "" {
		base += "/" + r.Subpath
	}
	if r.Ref != "" {
		base += "@" + r.Ref
	}
	if r.SkillFilter != "" {
		base += "#" + r.SkillFilter
	}
	return base
}

// ParseGitHubRef parses "github:owner/repo[@ref]", "https://github.com/owner/repo",
// "https://github.com/owner/repo/tree/<ref>[/<subpath>]", or
// "https://github.com/owner/repo/blob/<ref>/[<subpath>/]SKILL.md".
func ParseGitHubRef(raw string) (GitHubRef, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return GitHubRef{}, errUnsupportedSource("empty github reference")
	}
	s = strings.TrimSuffix(s, ".git")

	var owner, repo, ref, subpath string
	switch {
	case strings.HasPrefix(strings.ToLower(s), "github:"):
		rest := strings.TrimSpace(s[len("github:"):])
		if at := strings.IndexByte(rest, '@'); at >= 0 {
			ref = strings.TrimSpace(rest[at+1:])
			rest = strings.TrimSpace(rest[:at])
		}
		parts := strings.Split(strings.Trim(rest, "/"), "/")
		if len(parts) < 2 {
			return GitHubRef{}, errUnsupportedSource(fmt.Sprintf("invalid github ref %q: expected github:owner/repo[@ref]", raw))
		}
		owner, repo = parts[0], parts[1]
		if len(parts) > 2 {
			subpath = strings.Join(parts[2:], "/")
		}

	case strings.HasPrefix(s, "https://github.com/") || strings.HasPrefix(s, "http://github.com/") ||
		strings.HasPrefix(s, "https://www.github.com/") || strings.HasPrefix(s, "http://www.github.com/"):
		trimmed := strings.TrimPrefix(s, "https://www.github.com/")
		trimmed = strings.TrimPrefix(trimmed, "http://www.github.com/")
		trimmed = strings.TrimPrefix(trimmed, "https://github.com/")
		trimmed = strings.TrimPrefix(trimmed, "http://github.com/")
		if qIdx := strings.IndexAny(trimmed, "?#"); qIdx >= 0 {
			trimmed = trimmed[:qIdx]
		}
		trimmed = strings.Trim(trimmed, "/")
		if at := strings.IndexByte(trimmed, '@'); at >= 0 {
			ref = strings.TrimSpace(trimmed[at+1:])
			trimmed = strings.TrimSpace(trimmed[:at])
		}
		parts := strings.Split(trimmed, "/")
		if len(parts) < 2 {
			return GitHubRef{}, errUnsupportedSource(fmt.Sprintf("invalid github url %q", raw))
		}
		owner, repo = parts[0], strings.TrimSuffix(parts[1], ".git")
		if len(parts) >= 3 {
			switch parts[2] {
			case "tree":
				if len(parts) < 4 {
					return GitHubRef{}, errUnsupportedSource(fmt.Sprintf("invalid github tree url %q: missing branch/ref", raw))
				}
				ref = parts[3]
				if len(parts) > 4 {
					subpath = strings.Join(parts[4:], "/")
				}
			case "blob":
				if len(parts) < 5 {
					return GitHubRef{}, errUnsupportedSource(fmt.Sprintf("invalid github blob url %q: expected /blob/<ref>/.../SKILL.md", raw))
				}
				ref = parts[3]
				fileParts := parts[4:]
				if !strings.EqualFold(fileParts[len(fileParts)-1], "SKILL.md") {
					return GitHubRef{}, errUnsupportedSource(fmt.Sprintf("unsupported github blob url %q: only SKILL.md blob links are supported", raw))
				}
				if len(fileParts) > 1 {
					subpath = strings.Join(fileParts[:len(fileParts)-1], "/")
				}
			default:
				return GitHubRef{}, errUnsupportedSource(fmt.Sprintf("unsupported github url path %q (only repo root, /tree/<ref>/<subpath>, or /blob/<ref>/.../SKILL.md are supported)", raw))
			}
		}

	default:
		return GitHubRef{}, errUnsupportedSource(fmt.Sprintf("unsupported github ref %q: expected github:owner/repo[@ref] or https://github.com/owner/repo", raw))
	}

	if !ghSegmentRe.MatchString(owner) || !ghSegmentRe.MatchString(repo) || owner == "." || owner == ".." || repo == "." || repo == ".." {
		return GitHubRef{}, errUnsupportedSource(fmt.Sprintf("invalid github owner/repo in %q", raw))
	}
	if ref != "" && (!ghRefRe.MatchString(ref) || strings.Contains(ref, "..")) {
		return GitHubRef{}, errUnsupportedSource(fmt.Sprintf("invalid github ref %q", ref))
	}
	if subpath != "" {
		cleanSub, err := cleanArchiveMember(subpath)
		if err != nil || cleanSub == "" {
			return GitHubRef{}, errUnsupportedSource(fmt.Sprintf("invalid github subpath %q", subpath))
		}
		subpath = cleanSub
	}
	return GitHubRef{Owner: owner, Repo: repo, Ref: ref, Subpath: subpath}, nil
}

// FetchOptions configures GitHub bundle fetching.
type FetchOptions struct {
	APIBaseURL string
	BaseURL    string
	Token      string
	HTTPClient *http.Client
}

// FetchedBundle is a normalized, validated capability package ready for storage and workspace sync.
type FetchedBundle struct {
	PackageID   string
	DisplayName string
	Kind        string // SKILL_PACK | TOOL_PACK
	Version     string
	SourceRef   string
	Entrypoint  string
	Manager     string // "" | "npm"
	ArchiveTar  []byte
	ChecksumSHA string
	Manifest    *pluginv1.PluginManifest
	Skills      []ParsedSkill
	MCPSpecJSON string
	MCPServers  []pluginv1.MCPServerSpec
}

// FetchGitHubBundle downloads a GitHub repository tarball via an SSRF-protected client,
// discovers plugin manifests, skills (root SKILL.md & skills/*/SKILL.md), and optional .mcp.json,
// and repacks a clean normalized .tar.gz archive without the top-level GitHub prefix folder.
func FetchGitHubBundle(ctx context.Context, ref GitHubRef, opts FetchOptions) (*FetchedBundle, error) {
	apiBase := strings.TrimRight(strings.TrimSpace(opts.APIBaseURL), "/")
	if apiBase == "" {
		apiBase = strings.TrimRight(strings.TrimSpace(os.Getenv("GITHUB_API_BASE_URL")), "/")
	}
	if apiBase == "" {
		apiBase = "https://api.github.com"
	}
	baseURL := strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/")
	if baseURL == "" {
		baseURL = strings.TrimRight(strings.TrimSpace(os.Getenv("GITHUB_BASE_URL")), "/")
	}
	if baseURL == "" {
		baseURL = "https://github.com"
	}
	token := strings.TrimSpace(opts.Token)
	if token == "" {
		token = strings.TrimSpace(os.Getenv("GITHUB_TOKEN"))
	}

	client := opts.HTTPClient
	if client == nil {
		client = netguard.NewSSRFProtectedClient(60*time.Second, nil)
	}

	tarballURL := fmt.Sprintf("%s/repos/%s/%s/tarball", apiBase, ref.Owner, ref.Repo)
	if ref.Ref != "" {
		tarballURL += "/" + ref.Ref
	}

	archiveRaw, err := downloadTarball(ctx, client, tarballURL, token)
	if err != nil && baseURL != "" {
		// Fallback to archive URL if API endpoint returned non-2xx and ref is specified (or main).
		branch := ref.Ref
		if branch == "" {
			branch = "main"
		}
		fallbackURL := fmt.Sprintf("%s/%s/%s/archive/refs/heads/%s.tar.gz", baseURL, ref.Owner, ref.Repo, branch)
		if fbRaw, fbErr := downloadTarball(ctx, client, fallbackURL, token); fbErr == nil {
			archiveRaw = fbRaw
			err = nil
		}
	}
	if err != nil {
		if errors.Is(err, netguard.ErrSSRFBlocked) {
			return nil, errSSRFBlocked(err, fmt.Sprintf("fetch %s blocked by SSRF policy: %v", ref.Canonical(), err))
		}
		return nil, errInvalidPackage(fmt.Sprintf("fetch %s failed: %v", ref.Canonical(), err), err)
	}

	files, modes, err := unpackTarGzToMap(archiveRaw, true)
	archiveRaw = nil // Release compressed download buffer before repacking
	if err != nil {
		return nil, errInvalidPackage(fmt.Sprintf("unpack %s failed: %v", ref.Canonical(), err), err)
	}

	defaultPkgID := SanitizePackageID(ref.Repo)
	defaultDisplayName := ref.Repo
	if ref.Subpath != "" {
		files, modes, err = filterFilesBySubpath(files, modes, ref.Subpath)
		if err != nil {
			return nil, errInvalidPackage(fmt.Sprintf("subpath %q matched 0 files/skills in %s/%s", ref.Subpath, ref.Owner, ref.Repo), err)
		}
		seg := path.Base(ref.Subpath)
		defaultPkgID = SanitizePackageID(seg)
		defaultDisplayName = seg
	} else if ref.SkillFilter != "" {
		files, modes, err = filterFilesBySkill(files, modes, ref.SkillFilter)
		if err != nil {
			return nil, errInvalidPackage(fmt.Sprintf("skill %q matched 0 skills in %s/%s", ref.SkillFilter, ref.Owner, ref.Repo), err)
		}
		seg := path.Base(ref.SkillFilter)
		defaultPkgID = SanitizePackageID(seg)
		defaultDisplayName = seg
	}

	bundle, err := buildBundleFromFiles(files, modes, defaultPkgID, defaultDisplayName, ref.Canonical(), ref.Ref)
	if err != nil {
		return nil, err
	}
	if len(bundle.Skills) == 0 && bundle.Manifest == nil && len(bundle.MCPServers) == 0 {
		return nil, errInvalidPackage(fmt.Sprintf("repository %s contains no SKILL.md, plugin.yaml/plugin.json, or .mcp.json", ref.Canonical()), nil)
	}
	return bundle, nil
}

func filterFilesBySubpath(files map[string][]byte, modes map[string]int64, subpath string) (map[string][]byte, map[string]int64, error) {
	prefix := strings.Trim(subpath, "/") + "/"
	outFiles := make(map[string][]byte)
	outModes := make(map[string]int64)
	for k, v := range files {
		if strings.HasPrefix(k, prefix) {
			rel := strings.TrimPrefix(k, prefix)
			if rel != "" {
				outFiles[rel] = v
				if modes != nil {
					outModes[rel] = modes[k]
				}
			}
		}
	}
	if len(outFiles) == 0 {
		return nil, nil, fmt.Errorf("subpath %q not found", subpath)
	}
	return outFiles, outModes, nil
}

func filterFilesBySkill(files map[string][]byte, modes map[string]int64, filter string) (map[string][]byte, map[string]int64, error) {
	want := strings.Trim(filter, "/")
	if want == "" {
		return files, modes, nil
	}
	// 1. Direct subpath matches: skills/<want> or <want>.
	for _, cand := range []string{"skills/" + want, want} {
		if subFiles, subModes, err := filterFilesBySubpath(files, modes, cand); err == nil {
			for k := range subFiles {
				if strings.EqualFold(path.Base(k), "SKILL.md") {
					return subFiles, subModes, nil
				}
			}
		}
	}
	// 2. Scan all SKILL.md entries for matching folder name or frontmatter name (case-insensitive).
	var skillFiles []string
	for rel := range files {
		if strings.EqualFold(path.Base(rel), "SKILL.md") {
			skillFiles = append(skillFiles, rel)
		}
	}
	sort.Strings(skillFiles)
	for _, rel := range skillFiles {
		dir := path.Dir(rel)
		dirBase := ""
		if dir != "." && dir != "" {
			dirBase = path.Base(dir)
		}
		parsed := ParseSkillMarkdown(files[rel], rel, dirBase)
		if strings.EqualFold(dirBase, want) || strings.EqualFold(parsed.Frontmatter.Name, want) || strings.EqualFold(dir, want) {
			if dir == "." || dir == "" {
				return files, modes, nil
			}
			return filterFilesBySubpath(files, modes, dir)
		}
	}
	return nil, nil, fmt.Errorf("skill %q not found", want)
}

func downloadTarball(ctx context.Context, client *http.Client, rawURL, token string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "lyon-core-market/1.0")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("HTTP %d from %s: %s", resp.StatusCode, rawURL, strings.TrimSpace(string(snippet)))
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxFetchArchiveBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxFetchArchiveBytes {
		return nil, fmt.Errorf("archive exceeds max %d bytes", maxFetchArchiveBytes)
	}
	return data, nil
}

// ParseUploadedBundle turns a user-uploaded .zip, .tar.gz/.tgz, or raw SKILL.md into a normalized FetchedBundle.
func ParseUploadedBundle(filename string, raw []byte, packageID, displayName string) (*FetchedBundle, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("uploaded payload is empty")
	}
	if len(raw) > maxFetchArchiveBytes {
		return nil, fmt.Errorf("uploaded payload exceeds %d bytes", maxFetchArchiveBytes)
	}
	lower := strings.ToLower(strings.TrimSpace(filename))
	var (
		files map[string][]byte
		modes map[string]int64
		err   error
	)
	switch {
	case strings.HasSuffix(lower, ".zip") || (len(raw) >= 4 && raw[0] == 'P' && raw[1] == 'K'):
		files, modes, err = unpackZipToMap(raw)
		if err != nil {
			return nil, fmt.Errorf("unpack uploaded zip: %w", err)
		}
	case strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".tgz") || (len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b):
		files, modes, err = unpackTarGzToMap(raw, true)
		if err != nil {
			return nil, fmt.Errorf("unpack uploaded tar.gz: %w", err)
		}
	default:
		// Treat as a single SKILL.md file.
		files = map[string][]byte{"SKILL.md": raw}
		modes = map[string]int64{"SKILL.md": 0o644}
	}

	baseName := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(path.Base(lower), ".tar.gz"), ".tgz"), ".zip")
	baseName = strings.TrimSuffix(baseName, ".md")
	if baseName == "" || baseName == "skill" {
		baseName = "custom-skill"
	}
	if strings.TrimSpace(packageID) == "" {
		packageID = SanitizePackageID(baseName)
		if strings.HasSuffix(lower, ".md") || baseName == "custom-skill" {
			packageID = packageID[:min(len(packageID), 27)] + "-" + uuid.NewString()
		}
	} else {
		packageID = SanitizePackageID(packageID)
	}
	if strings.TrimSpace(displayName) == "" {
		displayName = packageID
	}
	return buildBundleFromFiles(files, modes, packageID, displayName, "upload:"+path.Base(filename), "custom")
}

// BuildLocalBundle loads and packs a built-in plugin directory under plugins/<id>.
func BuildLocalBundle(dir string, preset pluginv1.MarketPreset) (*FetchedBundle, error) {
	_, _, files, err := PackLocalDir(dir)
	if err != nil {
		return nil, err
	}
	pkgID := preset.ID
	if pkgID == "" {
		pkgID = SanitizePackageID(preset.Name)
	}
	disp := preset.DisplayName
	if disp == "" {
		disp = preset.Name
	}
	bundle, err := buildBundleFromFiles(files, nil, pkgID, disp, preset.SourceRef, preset.Version)
	if err != nil {
		return nil, err
	}
	if preset.Kind != "" {
		bundle.Kind = preset.Kind
	}
	return bundle, nil
}

func buildBundleFromFiles(
	files map[string][]byte,
	modes map[string]int64,
	defaultPkgID, defaultDisplayName, sourceRef, defaultVersion string,
) (*FetchedBundle, error) {
	if len(files) == 0 {
		return nil, fmt.Errorf("bundle contains no files")
	}

	var manifest *pluginv1.PluginManifest
	var manifestPath string
	for _, candidate := range []string{"plugin.yaml", "plugin.json", ".claude-plugin/plugin.json"} {
		if raw, ok := files[candidate]; ok {
			if m, err := LoadPluginManifest(raw); err == nil {
				manifest = m
				manifestPath = candidate
				break
			}
		}
	}

	pkgID := defaultPkgID
	displayName := defaultDisplayName
	kind := pluginv1.PackageKindSkillPack
	version := defaultVersion
	if version == "" {
		version = "latest"
	}

	if manifest != nil {
		if pkgID == "" && manifest.ID != "" {
			pkgID = SanitizePackageID(manifest.ID)
		}
		if manifest.DisplayName != "" {
			displayName = manifest.DisplayName
		} else if displayName == "" && manifest.Name != "" {
			displayName = manifest.Name
		}
		if manifest.Kind != "" {
			kind = strings.ToUpper(strings.TrimSpace(manifest.Kind))
		}
		if manifest.Version != "" && version == "latest" {
			version = manifest.Version
		}
	}
	if !ValidPackageID(pkgID) {
		pkgID = SanitizePackageID(pkgID)
	}
	if displayName == "" {
		displayName = pkgID
	}

	// Discover skills: root SKILL.md AND skills/*/SKILL.md (or nested skills/**/SKILL.md).
	var skillPaths []string
	for rel := range files {
		base := path.Base(rel)
		if !strings.EqualFold(base, "SKILL.md") {
			continue
		}
		if rel == "SKILL.md" || (strings.HasPrefix(rel, "skills/") && !strings.HasPrefix(rel, "skills/deprecated/")) {
			skillPaths = append(skillPaths, rel)
		}
	}
	sort.Strings(skillPaths)

	skills := make([]ParsedSkill, 0, len(skillPaths))
	for _, sp := range skillPaths {
		fallback := pkgID
		if sp != "SKILL.md" {
			fallback = path.Base(path.Dir(sp))
		}
		skills = append(skills, ParseSkillMarkdown(files[sp], sp, fallback))
	}

	// Discover optional .mcp.json (or manifest.MCPServers).
	var entrypoint string
	if manifest != nil && strings.TrimSpace(manifest.Entrypoint) != "" {
		entrypoint = strings.TrimSpace(manifest.Entrypoint)
		if cleanEP, epErr := cleanArchiveMember(entrypoint); epErr == nil && cleanEP != "" {
			if _, exists := files[cleanEP]; exists {
				if modes == nil {
					modes = make(map[string]int64)
				}
				modes[cleanEP] = 0o755
			}
			entrypoint = cleanEP
		}
	}

	var manager string
	if _, hasPackageJSON := files["package.json"]; hasPackageJSON {
		manager = "npm"
	}

	var mcpServers []pluginv1.MCPServerSpec
	var mcpSpecJSON string
	if rawMCP, ok := files[".mcp.json"]; ok && len(bytes.TrimSpace(rawMCP)) > 0 {
		mcpServers = parseMCPJSONSpecs(rawMCP, pkgID)
	}
	if manifest != nil && len(manifest.MCPServers) > 0 {
		for _, srv := range manifest.MCPServers {
			srv.PackageID = pkgID
			if strings.TrimSpace(srv.Command) == "" && strings.TrimSpace(srv.URL) == "" && entrypoint != "" {
				cmd, args := entrypointCommand(entrypoint)
				srv.Command = cmd
				srv.Args = append(args, srv.Args...)
			}
			mcpServers = append(mcpServers, srv)
		}
	}
	if len(mcpServers) == 0 && entrypoint != "" && kind == pluginv1.PackageKindToolPack && len(skills) == 0 {
		cmd, args := entrypointCommand(entrypoint)
		mcpServers = append(mcpServers, pluginv1.MCPServerSpec{
			Name:      pkgID,
			Transport: "stdio",
			Command:   cmd,
			Args:      args,
			PackageID: pkgID,
			Enabled:   true,
		})
	}
	if len(mcpServers) > 0 {
		// Headers belong only in the encrypted gateway record, never in workspace sync.
		specs := append([]pluginv1.MCPServerSpec(nil), mcpServers...)
		hasHeaders := false
		for i := range specs {
			hasHeaders = hasHeaders || len(specs[i].Headers) > 0
			specs[i].Headers = nil
		}
		if hasHeaders {
			for _, name := range []string{".mcp.json", manifestPath} {
				if name == "" || len(files[name]) == 0 {
					continue
				}
				var doc map[string]any
				if err := yaml.Unmarshal(files[name], &doc); err != nil {
					return nil, fmt.Errorf("invalid MCP configuration")
				}
				for _, key := range []string{"mcpServers", "servers", "mcp_servers"} {
					switch servers := doc[key].(type) {
					case map[string]any:
						for _, entry := range servers {
							if m, ok := entry.(map[string]any); ok {
								delete(m, "headers")
							}
						}
					case []any:
						for _, entry := range servers {
							if m, ok := entry.(map[string]any); ok {
								delete(m, "headers")
							}
						}
					}
				}
				data, err := json.Marshal(doc)
				if err != nil {
					return nil, err
				}
				files[name] = data
			}
		}
		if b, err := json.Marshal(specs); err == nil {
			mcpSpecJSON = string(b)
		}
	}
	if len(mcpServers) > 0 && kind == pluginv1.PackageKindSkillPack && len(skills) == 0 {
		kind = pluginv1.PackageKindToolPack
	}

	archiveBytes, shaHex, err := packFilesTarGz(files, modes)
	if err != nil {
		return nil, fmt.Errorf("pack normalized archive: %w", err)
	}

	return &FetchedBundle{
		PackageID:   pkgID,
		DisplayName: displayName,
		Kind:        kind,
		Version:     version,
		SourceRef:   sourceRef,
		Entrypoint:  entrypoint,
		Manager:     manager,
		ArchiveTar:  archiveBytes,
		ChecksumSHA: shaHex,
		Manifest:    manifest,
		Skills:      skills,
		MCPSpecJSON: mcpSpecJSON,
		MCPServers:  mcpServers,
	}, nil
}

func entrypointCommand(entrypoint string) (string, []string) {
	lower := strings.ToLower(strings.TrimSpace(entrypoint))
	switch {
	case strings.HasSuffix(lower, ".js"), strings.HasSuffix(lower, ".mjs"), strings.HasSuffix(lower, ".cjs"):
		return "node", []string{entrypoint}
	case strings.HasSuffix(lower, ".py"):
		return "python3", []string{entrypoint}
	case strings.HasSuffix(lower, ".sh"):
		return "sh", []string{entrypoint}
	default:
		if strings.HasPrefix(entrypoint, "./") || strings.HasPrefix(entrypoint, "/") {
			return entrypoint, nil
		}
		return "./" + entrypoint, nil
	}
}

func archiveHasPackageJSON(archiveBytes []byte) bool {
	if len(archiveBytes) < 2 || archiveBytes[0] != 0x1f || archiveBytes[1] != 0x8b {
		return false
	}
	gzr, err := gzip.NewReader(bytes.NewReader(archiveBytes))
	if err != nil {
		return false
	}
	defer gzr.Close()
	tr := tar.NewReader(gzr)
	for {
		hdr, err := tr.Next()
		if err != nil {
			return false
		}
		clean, cErr := cleanArchiveMember(hdr.Name)
		if cErr == nil && clean == "package.json" {
			return true
		}
	}
}

func parseMCPJSONSpecs(raw []byte, pkgID string) []pluginv1.MCPServerSpec {
	var parsed struct {
		MCPServers map[string]struct {
			Command   string            `json:"command"`
			Args      []string          `json:"args"`
			Env       map[string]string `json:"env"`
			Cwd       string            `json:"cwd"`
			URL       string            `json:"url"`
			Transport string            `json:"transport"`
			Headers   map[string]string `json:"headers"`
		} `json:"mcpServers"`
		Servers map[string]struct {
			Command   string            `json:"command"`
			Args      []string          `json:"args"`
			Env       map[string]string `json:"env"`
			Cwd       string            `json:"cwd"`
			URL       string            `json:"url"`
			Transport string            `json:"transport"`
			Headers   map[string]string `json:"headers"`
		} `json:"servers"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil
	}
	combined := make(map[string]pluginv1.MCPServerSpec)
	for name, cfg := range parsed.Servers {
		combined[name] = pluginv1.MCPServerSpec{
			Name:      name,
			Transport: cfg.Transport,
			Command:   cfg.Command,
			Args:      cfg.Args,
			Env:       cfg.Env,
			URL:       cfg.URL,
			Headers:   cfg.Headers,
			WorkDir:   cfg.Cwd,
			PackageID: pkgID,
			Enabled:   true,
		}
	}
	for name, cfg := range parsed.MCPServers {
		combined[name] = pluginv1.MCPServerSpec{
			Name:      name,
			Transport: cfg.Transport,
			Command:   cfg.Command,
			Args:      cfg.Args,
			Env:       cfg.Env,
			URL:       cfg.URL,
			Headers:   cfg.Headers,
			WorkDir:   cfg.Cwd,
			PackageID: pkgID,
			Enabled:   true,
		}
	}
	names := make([]string, 0, len(combined))
	for k := range combined {
		names = append(names, k)
	}
	sort.Strings(names)
	out := make([]pluginv1.MCPServerSpec, 0, len(names))
	for _, n := range names {
		out = append(out, combined[n])
	}
	return out
}

func cleanArchiveMember(name string) (string, error) {
	slash := strings.ReplaceAll(name, "\\", "/")
	if strings.HasPrefix(slash, "/") || (len(slash) >= 2 && slash[1] == ':') {
		return "", fmt.Errorf("absolute path rejected: %q", name)
	}
	for _, part := range strings.Split(slash, "/") {
		if part == ".." {
			return "", fmt.Errorf("path traversal rejected: %q", name)
		}
	}
	cleaned := path.Clean(strings.TrimPrefix(slash, "./"))
	if cleaned == "." || cleaned == "" {
		return "", nil
	}
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", fmt.Errorf("unsafe archive path rejected: %q", name)
	}
	return cleaned, nil
}

func stripCommonTopDir(files map[string][]byte, modes map[string]int64) (map[string][]byte, map[string]int64) {
	if len(files) == 0 {
		return files, modes
	}
	var common string
	for k := range files {
		idx := strings.IndexByte(k, '/')
		if idx <= 0 {
			return files, modes
		}
		top := k[:idx]
		if common == "" {
			common = top
		} else if common != top {
			return files, modes
		}
	}
	if common == "" || common == "skills" || common == "scripts" {
		return files, modes
	}
	prefix := common + "/"
	outFiles := make(map[string][]byte, len(files))
	outModes := make(map[string]int64, len(modes))
	for k, v := range files {
		rel := strings.TrimPrefix(k, prefix)
		if rel != "" {
			outFiles[rel] = v
			if modes != nil {
				outModes[rel] = modes[k]
			}
		}
	}
	return outFiles, outModes
}

func unpackTarGzToMap(raw []byte, maybeStripTop bool) (map[string][]byte, map[string]int64, error) {
	gzr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, nil, err
	}
	defer gzr.Close()
	tr := tar.NewReader(gzr)
	files := make(map[string][]byte)
	modes := make(map[string]int64)
	var totalBytes int64

	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, err
		}
		if hdr.Typeflag == tar.TypeSymlink || hdr.Typeflag == tar.TypeLink {
			continue // Skip symlinks safely when normalizing GitHub repos
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			continue
		}
		rel, err := cleanArchiveMember(hdr.Name)
		if err != nil {
			return nil, nil, err
		}
		if rel == "" {
			continue
		}
		if len(files) >= maxBundleFiles {
			return nil, nil, fmt.Errorf("archive exceeds max %d files", maxBundleFiles)
		}
		remaining := maxBundleUnpackedSize - totalBytes
		data, err := io.ReadAll(io.LimitReader(tr, remaining+1))
		if err != nil {
			return nil, nil, err
		}
		totalBytes += int64(len(data))
		if totalBytes > maxBundleUnpackedSize {
			return nil, nil, fmt.Errorf("archive exceeds max %d unpacked bytes", maxBundleUnpackedSize)
		}
		files[rel] = data
		modes[rel] = hdr.Mode & 0o755
	}
	if maybeStripTop {
		files, modes = stripCommonTopDir(files, modes)
	}
	return files, modes, nil
}

func unpackZipToMap(raw []byte) (map[string][]byte, map[string]int64, error) {
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, nil, err
	}
	files := make(map[string][]byte)
	modes := make(map[string]int64)
	var totalBytes int64

	for _, zf := range zr.File {
		if zf.Mode()&os.ModeSymlink != 0 {
			return nil, nil, fmt.Errorf("symlink rejected in uploaded zip: %q", zf.Name)
		}
		if zf.FileInfo().IsDir() || strings.HasSuffix(zf.Name, "/") {
			continue
		}
		rel, err := cleanArchiveMember(zf.Name)
		if err != nil {
			return nil, nil, err
		}
		if rel == "" {
			continue
		}
		if len(files) >= maxBundleFiles {
			return nil, nil, fmt.Errorf("zip exceeds max %d files", maxBundleFiles)
		}
		rc, err := zf.Open()
		if err != nil {
			return nil, nil, err
		}
		remaining := maxBundleUnpackedSize - totalBytes
		data, readErr := io.ReadAll(io.LimitReader(rc, remaining+1))
		_ = rc.Close()
		if readErr != nil {
			return nil, nil, readErr
		}
		totalBytes += int64(len(data))
		if totalBytes > maxBundleUnpackedSize {
			return nil, nil, fmt.Errorf("zip exceeds max %d unpacked bytes", maxBundleUnpackedSize)
		}
		files[rel] = data
		modes[rel] = int64(zf.Mode().Perm() & 0o755)
	}
	files, modes = stripCommonTopDir(files, modes)
	return files, modes, nil
}
