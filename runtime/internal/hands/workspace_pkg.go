package hands

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/netguard"
	"github.com/king-ly01/lyon-sdk/pluginv1"
	"github.com/king-ly01/lyon-sdk/wirev1"
)

const (
	pkgDirName           = "pkgs"
	pkgMetaFileName      = ".lyon-pkg-meta.json"
	maxPkgUnpackedBytes  = 256 * 1024 * 1024 // 256 MiB
	maxPkgUnpackedFiles  = 5000
	maxPkgArchiveBytes   = 256 * 1024 * 1024
	pkgDownloadTimeout   = 2 * time.Minute
	pkgNpmInstallTimeout = 3 * time.Minute
)

var pkgIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

func validPackageID(id string) bool {
	if !pkgIDRe.MatchString(id) {
		return false
	}
	if id == "." || id == ".." || strings.Contains(id, "..") {
		return false
	}
	return true
}

type installedPkgMeta struct {
	PackageID   string    `json:"package_id"`
	Version     string    `json:"version,omitempty"`
	ChecksumSHA string    `json:"checksum_sha,omitempty"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func (d *Daemon) handleWorkspacePkg(ctx context.Context, frame *handsv1.HostFrame) (*handsv1.ResultFrame, error) {
	if d.mode != ModeCloud {
		return nil, newHandsError(CodeEACCES, "workspace packages require a cloud daemon", nil)
	}
	req := frame.WorkspacePkg
	if req == nil {
		return nil, newHandsError(CodeInvalidArg, "workspace_pkg request is nil", nil)
	}
	if strings.TrimSpace(d.stateDir) == "" {
		return nil, newHandsError(CodeEACCES, "workspace_pkg requires non-empty daemon state_dir", nil)
	}

	switch req.Op {
	case handsv1.WorkspacePkgOpInstall:
		return d.installWorkspacePkg(ctx, req)
	case handsv1.WorkspacePkgOpUninstall:
		return d.uninstallWorkspacePkg(req)
	case handsv1.WorkspacePkgOpStatus:
		return d.statusWorkspacePkg(req)
	case handsv1.WorkspacePkgOpList:
		return d.listWorkspacePkgs()
	default:
		return nil, newHandsError(CodeInvalidArg, fmt.Sprintf("unsupported workspace_pkg op %q", req.Op), nil)
	}
}

func (d *Daemon) installWorkspacePkg(ctx context.Context, req *handsv1.WorkspacePkgReq) (*handsv1.ResultFrame, error) {
	if !validPackageID(req.PackageID) {
		return nil, newHandsError(CodeInvalidArg, fmt.Sprintf("invalid package_id %q", req.PackageID), nil)
	}

	d.pkgMu.Lock()
	defer d.pkgMu.Unlock()

	archiveBytes, err := d.loadPackageArchive(ctx, req)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(archiveBytes)
	actualSHA := hex.EncodeToString(sum[:])
	if want := strings.ToLower(strings.TrimSpace(req.ChecksumSHA)); want != "" && want != actualSHA {
		return nil, newHandsError(CodeInvalidArg, fmt.Sprintf("package checksum mismatch: got %s want %s", actualSHA, want), nil)
	}

	pkgsRoot := filepath.Join(d.stateDir, pkgDirName)
	if err := os.MkdirAll(pkgsRoot, 0o755); err != nil {
		return nil, newHandsError(CodeInternal, "create pkgs directory", err)
	}

	stageDir := filepath.Join(pkgsRoot, fmt.Sprintf(".stage-%s-%s", req.PackageID, randomHex(6)))
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		return nil, newHandsError(CodeInternal, "create package stage dir", err)
	}
	cleanupStage := true
	defer func() {
		if cleanupStage {
			_ = os.RemoveAll(stageDir)
		}
	}()

	format := detectArchiveFormat(req.ArchiveFormat, archiveBytes)
	switch format {
	case "tar.gz":
		if err := extractTarGzSafe(stageDir, archiveBytes); err != nil {
			return nil, err
		}
	case "zip":
		if err := extractZipSafe(stageDir, archiveBytes); err != nil {
			return nil, err
		}
	default:
		return nil, newHandsError(CodeInvalidArg, fmt.Sprintf("unsupported package archive format %q", req.ArchiveFormat), nil)
	}

	if strings.EqualFold(strings.TrimSpace(req.Manager), "npm") {
		npmCtx, cancel := context.WithTimeout(ctx, pkgNpmInstallTimeout)
		defer cancel()
		cmd := exec.CommandContext(npmCtx, "npm", "install", "--ignore-scripts")
		cmd.Dir = stageDir
		cmd.Env = buildExecEnv(nil)
		out, nErr := cmd.CombinedOutput()
		if nErr != nil {
			return nil, newHandsError(CodeInternal, fmt.Sprintf("npm install --ignore-scripts failed: %s", strings.TrimSpace(string(out))), nErr)
		}
	}

	now := time.Now().UTC()
	meta := installedPkgMeta{
		PackageID:   req.PackageID,
		Version:     req.Version,
		ChecksumSHA: actualSHA,
		UpdatedAt:   now,
	}
	metaBytes, _ := json.MarshalIndent(meta, "", "  ")
	if err := os.WriteFile(filepath.Join(stageDir, pkgMetaFileName), metaBytes, 0o644); err != nil {
		return nil, newHandsError(CodeInternal, "write package metadata", err)
	}

	managedPath := filepath.Join(d.stateDir, managedMCPFileName)
	prevManagedRaw, prevManagedErr := os.ReadFile(managedPath)
	hadPrevManaged := prevManagedErr == nil

	dstDir := filepath.Join(pkgsRoot, req.PackageID)
	prevDir := filepath.Join(pkgsRoot, req.PackageID+".prev")
	hasPrevDir := false
	if _, statErr := os.Stat(dstDir); statErr == nil {
		_ = os.RemoveAll(prevDir)
		if err := os.Rename(dstDir, prevDir); err != nil {
			return nil, newHandsError(CodeInternal, "backup previous package dir", err)
		}
		hasPrevDir = true
	}
	if err := os.Rename(stageDir, dstDir); err != nil {
		if hasPrevDir {
			_ = os.Rename(prevDir, dstDir)
		}
		return nil, newHandsError(CodeInternal, "swap staged package into place", err)
	}
	cleanupStage = false

	rollbackInstall := func() {
		if hadPrevManaged {
			_ = d.writeManagedMCPRaw(prevManagedRaw)
		} else {
			_ = os.Remove(managedPath)
		}
		_ = os.RemoveAll(dstDir)
		if hasPrevDir {
			_ = os.Rename(prevDir, dstDir)
		}
		if d.mcp != nil {
			d.mcp.ReloadManaged()
		}
	}

	if len(bytes.TrimSpace(req.MCPSpecJSON)) > 0 {
		if err := d.upsertManagedMCPForPackage(req.PackageID, req.MCPSpecJSON, req.Env); err != nil {
			rollbackInstall()
			return nil, err
		}
		if d.mcp != nil {
			if _, err := d.mcp.ReloadManagedChecked(); err != nil {
				rollbackInstall()
				return nil, err
			}
		}
	} else {
		if err := d.removeManagedMCPForPackage(req.PackageID); err != nil {
			rollbackInstall()
			return nil, err
		}
		if d.mcp != nil {
			if _, err := d.mcp.ReloadManagedChecked(); err != nil {
				rollbackInstall()
				return nil, err
			}
		}
	}

	state := wirev1.WorkspacePkgState{
		PackageID:   req.PackageID,
		Version:     req.Version,
		ChecksumSHA: actualSHA,
		Status:      pluginv1.SyncStatusSynced,
		LocalPath:   dstDir,
		UpdatedAt:   now,
	}
	payload, _ := json.Marshal(state)
	return &handsv1.ResultFrame{
		Status:      "COMPLETED",
		PayloadJSON: payload,
	}, nil
}

func (d *Daemon) uninstallWorkspacePkg(req *handsv1.WorkspacePkgReq) (*handsv1.ResultFrame, error) {
	if !validPackageID(req.PackageID) {
		return nil, newHandsError(CodeInvalidArg, fmt.Sprintf("invalid package_id %q", req.PackageID), nil)
	}

	d.pkgMu.Lock()
	defer d.pkgMu.Unlock()

	if err := d.removeManagedMCPForPackage(req.PackageID); err != nil {
		return nil, err
	}
	if d.mcp != nil {
		d.mcp.ReloadManaged()
	}

	dstDir := filepath.Join(d.stateDir, pkgDirName, req.PackageID)
	if err := os.RemoveAll(dstDir); err != nil {
		return nil, newHandsError(CodeInternal, "remove package directory", err)
	}
	_ = os.RemoveAll(dstDir + ".prev")

	state := wirev1.WorkspacePkgState{
		PackageID: req.PackageID,
		Status:    "REMOVED",
		UpdatedAt: time.Now().UTC(),
	}
	payload, _ := json.Marshal(state)
	return &handsv1.ResultFrame{
		Status:      "COMPLETED",
		PayloadJSON: payload,
	}, nil
}

func (d *Daemon) statusWorkspacePkg(req *handsv1.WorkspacePkgReq) (*handsv1.ResultFrame, error) {
	if !validPackageID(req.PackageID) {
		return nil, newHandsError(CodeInvalidArg, fmt.Sprintf("invalid package_id %q", req.PackageID), nil)
	}
	dstDir := filepath.Join(d.stateDir, pkgDirName, req.PackageID)
	raw, err := os.ReadFile(filepath.Join(dstDir, pkgMetaFileName))
	if err != nil {
		if os.IsNotExist(err) {
			state := wirev1.WorkspacePkgState{
				PackageID: req.PackageID,
				Status:    "NOT_FOUND",
			}
			payload, _ := json.Marshal(state)
			return &handsv1.ResultFrame{Status: "COMPLETED", PayloadJSON: payload}, nil
		}
		return nil, newHandsError(CodeInternal, "read package metadata", err)
	}
	var meta installedPkgMeta
	_ = json.Unmarshal(raw, &meta)
	state := wirev1.WorkspacePkgState{
		PackageID:   req.PackageID,
		Version:     meta.Version,
		ChecksumSHA: meta.ChecksumSHA,
		Status:      pluginv1.SyncStatusSynced,
		LocalPath:   dstDir,
		UpdatedAt:   meta.UpdatedAt,
	}
	payload, _ := json.Marshal(state)
	return &handsv1.ResultFrame{Status: "COMPLETED", PayloadJSON: payload}, nil
}

func (d *Daemon) listWorkspacePkgs() (*handsv1.ResultFrame, error) {
	pkgsRoot := filepath.Join(d.stateDir, pkgDirName)
	entries, err := os.ReadDir(pkgsRoot)
	var list []wirev1.WorkspacePkgState
	if err == nil {
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") || strings.HasSuffix(e.Name(), ".prev") || !validPackageID(e.Name()) {
				continue
			}
			dir := filepath.Join(pkgsRoot, e.Name())
			var meta installedPkgMeta
			if raw, rErr := os.ReadFile(filepath.Join(dir, pkgMetaFileName)); rErr == nil {
				_ = json.Unmarshal(raw, &meta)
			}
			list = append(list, wirev1.WorkspacePkgState{
				PackageID:   e.Name(),
				Version:     meta.Version,
				ChecksumSHA: meta.ChecksumSHA,
				Status:      pluginv1.SyncStatusSynced,
				LocalPath:   dir,
				UpdatedAt:   meta.UpdatedAt,
			})
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].PackageID < list[j].PackageID })
	payload, _ := json.Marshal(map[string]any{"packages": list})
	return &handsv1.ResultFrame{Status: "COMPLETED", PayloadJSON: payload}, nil
}

var (
	awsIPv6IMDSPrefix  = netip.MustParsePrefix("fd00:ec2::254/128")
	alibabaIMDSPrefix  = netip.MustParsePrefix("100.100.100.200/32")
	ipv4LinkLocalRange = netip.MustParsePrefix("169.254.0.0/16")
	ipv6LinkLocalRange = netip.MustParsePrefix("fe80::/10")
)

func checkNotMetadataIP(addr netip.Addr) error {
	if !addr.IsValid() {
		return newHandsError(CodeEACCES, "download_url invalid IP", nil)
	}
	ip := addr.Unmap()
	if ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() ||
		ip.IsUnspecified() ||
		ip.IsInterfaceLocalMulticast() ||
		ipv4LinkLocalRange.Contains(ip) ||
		ipv6LinkLocalRange.Contains(ip) ||
		awsIPv6IMDSPrefix.Contains(ip) ||
		alibabaIMDSPrefix.Contains(ip) {
		return newHandsError(CodeEACCES, fmt.Sprintf("download_url blocked metadata/link-local IP %s", ip), nil)
	}
	return nil
}

func isMetadataHostName(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	return h == "metadata.google.internal" || h == "metadata" || h == "instance-data"
}

func parseTrustedArtifactHosts() []string {
	raw := strings.TrimSpace(os.Getenv("LYON_ARTIFACT_TRUSTED_HOSTS"))
	if raw == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func effectiveURLPort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if strings.EqualFold(u.Scheme, "https") {
		return "443"
	}
	return "80"
}

func isTrustedArtifactTarget(host, port string, trusted []string) bool {
	cleanHost := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	cleanPort := strings.TrimSpace(port)
	if cleanHost == "" || isMetadataHostName(cleanHost) {
		return false
	}
	if ip, err := netip.ParseAddr(cleanHost); err == nil {
		if checkNotMetadataIP(ip) != nil {
			return false
		}
	}
	for _, entry := range trusted {
		e := strings.TrimSpace(entry)
		if e == "" {
			continue
		}
		if eh, ep, err := net.SplitHostPort(e); err == nil {
			eh = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(eh), "."))
			if eh == cleanHost && strings.TrimSpace(ep) == cleanPort {
				return true
			}
			continue
		}
		// Allow host-only allowlist entry (e.g. "minio.lyon-core.svc") when no port was specified.
		eh := strings.ToLower(strings.TrimSuffix(strings.Trim(e, "[]"), "."))
		if eh == cleanHost {
			return true
		}
	}
	return false
}

func resolvePackageTargetIPs(ctx context.Context, resolver *net.Resolver, host, port string, trusted []string) ([]netip.Addr, error) {
	cleanHost := strings.TrimSpace(strings.TrimSuffix(host, "."))
	if cleanHost == "" {
		return nil, newHandsError(CodeInvalidArg, "download_url missing host", nil)
	}
	if isMetadataHostName(cleanHost) {
		return nil, newHandsError(CodeEACCES, fmt.Sprintf("download_url blocked metadata host %q", cleanHost), nil)
	}
	if isTrustedArtifactTarget(cleanHost, port, trusted) {
		if ip, err := netip.ParseAddr(cleanHost); err == nil {
			if err := checkNotMetadataIP(ip); err != nil {
				return nil, err
			}
			return []netip.Addr{ip.Unmap()}, nil
		}
		if resolver == nil {
			resolver = net.DefaultResolver
		}
		ips, err := resolver.LookupNetIP(ctx, "ip", cleanHost)
		if err != nil {
			return nil, newHandsError(CodeInternal, fmt.Sprintf("resolve trusted artifact host %q", cleanHost), err)
		}
		if len(ips) == 0 {
			return nil, newHandsError(CodeEACCES, fmt.Sprintf("no DNS records for trusted artifact host %q", cleanHost), nil)
		}
		allowed := make([]netip.Addr, 0, len(ips))
		for _, ip := range ips {
			if err := checkNotMetadataIP(ip); err != nil {
				return nil, err
			}
			allowed = append(allowed, ip.Unmap())
		}
		return allowed, nil
	}
	ips, err := netguard.CheckHostAllowed(ctx, resolver, cleanHost)
	if err != nil {
		return nil, newHandsError(CodeEACCES, err.Error(), err)
	}
	return ips, nil
}

func validatePackageDownloadURL(ctx context.Context, rawURL string) error {
	return validatePackageDownloadURLWithResolver(ctx, nil, rawURL, parseTrustedArtifactHosts())
}

func validatePackageDownloadURLWithResolver(ctx context.Context, resolver *net.Resolver, rawURL string, trusted []string) error {
	u, err := netguard.ValidateURL(rawURL)
	if err != nil {
		return newHandsError(CodeEACCES, err.Error(), err)
	}
	_, err = resolvePackageTargetIPs(ctx, resolver, u.Hostname(), effectiveURLPort(u), trusted)
	return err
}

func newPackageDownloadClient(timeout time.Duration, resolver *net.Resolver, trusted []string, baseClient *http.Client) *http.Client {
	if timeout <= 0 {
		timeout = pkgDownloadTimeout
	}
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	var baseTLS *http.Transport
	if baseClient != nil {
		baseTLS, _ = baseClient.Transport.(*http.Transport)
	}
	if len(trusted) == 0 {
		cl := netguard.NewSSRFProtectedClient(timeout, resolver)
		if tr, ok := cl.Transport.(*netguard.ProtectedTransport); ok && baseTLS != nil && baseTLS.TLSClientConfig != nil {
			tr.TLSClientConfig = baseTLS.TLSClientConfig.Clone()
		}
		return cl
	}

	trustedDialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
		Control: func(network, address string, _ syscall.RawConn) error {
			h, _, err := net.SplitHostPort(address)
			if err != nil {
				return newHandsError(CodeEACCES, fmt.Sprintf("bad dial address %q", address), err)
			}
			ip, err := netip.ParseAddr(h)
			if err != nil {
				return newHandsError(CodeEACCES, fmt.Sprintf("non-IP dial address %q", address), err)
			}
			return checkNotMetadataIP(ip)
		},
	}
	publicDialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
		Control: func(network, address string, _ syscall.RawConn) error {
			h, _, err := net.SplitHostPort(address)
			if err != nil {
				return fmt.Errorf("%w: bad dial address %q", netguard.ErrSSRFBlocked, address)
			}
			ip, err := netip.ParseAddr(h)
			if err != nil {
				return fmt.Errorf("%w: non-IP dial address %q", netguard.ErrSSRFBlocked, address)
			}
			return netguard.CheckIPAllowed(ip)
		},
	}

	tr := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, newHandsError(CodeEACCES, fmt.Sprintf("invalid dial target %q", addr), err)
			}
			ips, err := resolvePackageTargetIPs(ctx, resolver, host, port, trusted)
			if err != nil {
				return nil, err
			}
			dialer := publicDialer
			if isTrustedArtifactTarget(host, port, trusted) {
				dialer = trustedDialer
			}
			var lastErr error
			for _, ip := range ips {
				conn, dErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
				if dErr == nil {
					return conn, nil
				}
				lastErr = dErr
			}
			if lastErr == nil {
				lastErr = fmt.Errorf("dial %s failed", addr)
			}
			return nil, lastErr
		},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: timeout,
		DisableKeepAlives:     true,
	}
	if baseTLS != nil && baseTLS.TLSClientConfig != nil {
		tr.TLSClientConfig = baseTLS.TLSClientConfig.Clone()
	}

	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return newHandsError(CodeEACCES, "package download exceeded max 5 redirects", nil)
			}
			return validatePackageDownloadURLWithResolver(r.Context(), resolver, r.URL.String(), trusted)
		},
	}
}

func (d *Daemon) loadPackageArchive(ctx context.Context, req *handsv1.WorkspacePkgReq) ([]byte, error) {
	if len(req.InlineArchive) > 0 {
		if len(req.InlineArchive) > maxPkgArchiveBytes {
			return nil, newHandsError(CodeInvalidArg, "inline archive exceeds max size", nil)
		}
		return req.InlineArchive, nil
	}
	dlURL := strings.TrimSpace(req.DownloadURL)
	if dlURL == "" {
		return nil, newHandsError(CodeInvalidArg, "either download_url or inline_archive is required", nil)
	}
	dlCtx, cancel := context.WithTimeout(ctx, pkgDownloadTimeout)
	defer cancel()
	trusted := parseTrustedArtifactHosts()
	if err := validatePackageDownloadURLWithResolver(dlCtx, nil, dlURL, trusted); err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(dlCtx, http.MethodGet, dlURL, nil)
	if err != nil {
		return nil, newHandsError(CodeInvalidArg, "invalid download_url", err)
	}
	baseClient, err := buildHTTPClient(d.cfg)
	if err != nil {
		return nil, newHandsError(CodeInternal, "configure package download HTTP client", err)
	}
	client := newPackageDownloadClient(pkgDownloadTimeout, nil, trusted, baseClient)
	resp, err := client.Do(httpReq)
	if err != nil {
		if he, ok := err.(*HandsError); ok {
			return nil, he
		}
		return nil, newHandsError(CodeInternal, "download package archive", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, newHandsError(CodeInternal, fmt.Sprintf("download package archive: HTTP %d", resp.StatusCode), nil)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxPkgArchiveBytes+1))
	if err != nil {
		return nil, newHandsError(CodeInternal, "read package archive response", err)
	}
	if len(data) > maxPkgArchiveBytes {
		return nil, newHandsError(CodeInvalidArg, "downloaded archive exceeds 256 MiB limit", nil)
	}
	return data, nil
}

func detectArchiveFormat(hint string, data []byte) string {
	switch strings.ToLower(strings.TrimSpace(hint)) {
	case "tar.gz", "tgz", "application/gzip":
		return "tar.gz"
	case "zip", "application/zip":
		return "zip"
	}
	if len(data) >= 2 && data[0] == 0x1f && data[1] == 0x8b {
		return "tar.gz"
	}
	if len(data) >= 4 && data[0] == 'P' && data[1] == 'K' {
		return "zip"
	}
	return ""
}

func sanitizeArchiveRelPath(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	slash := strings.ReplaceAll(raw, "\\", "/")
	if strings.HasPrefix(slash, "/") || (len(slash) >= 2 && slash[1] == ':') {
		return "", newHandsError(CodeEACCES, fmt.Sprintf("absolute path rejected in archive: %q", raw), nil)
	}
	for _, part := range strings.Split(slash, "/") {
		if part == ".." {
			return "", newHandsError(CodeEACCES, fmt.Sprintf("path traversal rejected in archive: %q", raw), nil)
		}
	}
	cleaned := path.Clean(strings.TrimPrefix(slash, "./"))
	if cleaned == "." || cleaned == "" {
		return "", nil
	}
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", newHandsError(CodeEACCES, fmt.Sprintf("unsafe archive path rejected: %q", raw), nil)
	}
	return cleaned, nil
}

func mkdirAllInRoot(root *os.Root, relDir string) error {
	if relDir == "" || relDir == "." {
		return nil
	}
	parts := strings.Split(relDir, "/")
	cur := ""
	for _, p := range parts {
		if p == "" || p == "." {
			continue
		}
		if cur == "" {
			cur = p
		} else {
			cur += "/" + p
		}
		if err := root.Mkdir(cur, 0o755); err != nil && !os.IsExist(err) {
			if st, sErr := root.Stat(cur); sErr == nil && st.IsDir() {
				continue
			}
			return err
		}
	}
	return nil
}

func extractTarGzSafe(stageDir string, archiveBytes []byte) error {
	gzr, err := gzip.NewReader(bytes.NewReader(archiveBytes))
	if err != nil {
		return newHandsError(CodeInvalidArg, "invalid gzip archive", err)
	}
	defer gzr.Close()

	root, err := os.OpenRoot(stageDir)
	if err != nil {
		return newHandsError(CodeInternal, "open stage root", err)
	}
	defer root.Close()

	tr := tar.NewReader(gzr)
	var totalBytes int64
	var fileCount int

	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return newHandsError(CodeInvalidArg, "corrupt tar archive", err)
		}
		// Reject symlinks, hardlinks, devices, fifos.
		switch hdr.Typeflag {
		case tar.TypeSymlink, tar.TypeLink:
			return newHandsError(CodeEACCES, fmt.Sprintf("symlink/hardlink rejected in archive: %q", hdr.Name), nil)
		case tar.TypeXHeader, tar.TypeXGlobalHeader, tar.TypeGNULongName, tar.TypeGNULongLink:
			continue
		case tar.TypeDir, tar.TypeReg, tar.TypeRegA:
		default:
			return newHandsError(CodeEACCES, fmt.Sprintf("unsupported tar entry type %q for %q", hdr.Typeflag, hdr.Name), nil)
		}
		if hdr.Mode&(0o4000|0o2000) != 0 {
			return newHandsError(CodeEACCES, fmt.Sprintf("setuid/setgid mode rejected in archive: %q", hdr.Name), nil)
		}

		cleanRel, err := sanitizeArchiveRelPath(hdr.Name)
		if err != nil {
			return err
		}
		if cleanRel == "" {
			continue
		}
		if hdr.Typeflag == tar.TypeDir {
			if err := mkdirAllInRoot(root, cleanRel); err != nil {
				return newHandsError(CodeInternal, "create archive dir", err)
			}
			continue
		}

		fileCount++
		if fileCount > maxPkgUnpackedFiles {
			return newHandsError(CodeInvalidArg, fmt.Sprintf("archive exceeds max %d files", maxPkgUnpackedFiles), nil)
		}
		if dir := path.Dir(cleanRel); dir != "." && dir != "" {
			if err := mkdirAllInRoot(root, dir); err != nil {
				return newHandsError(CodeInternal, "create archive parent dir", err)
			}
		}

		perm := os.FileMode(hdr.Mode) & 0o755
		if perm == 0 {
			perm = 0o644
		}
		f, err := root.OpenFile(cleanRel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
		if err != nil {
			return newHandsError(CodeInternal, fmt.Sprintf("open extracted file %q", cleanRel), err)
		}
		remaining := maxPkgUnpackedBytes - totalBytes
		n, copyErr := io.Copy(f, io.LimitReader(tr, remaining+1))
		closeErr := f.Close()
		if copyErr != nil {
			return newHandsError(CodeInternal, fmt.Sprintf("write extracted file %q", cleanRel), copyErr)
		}
		if closeErr != nil {
			return newHandsError(CodeInternal, fmt.Sprintf("close extracted file %q", cleanRel), closeErr)
		}
		totalBytes += n
		if totalBytes > maxPkgUnpackedBytes {
			return newHandsError(CodeInvalidArg, "archive exceeds 256 MiB unpacked size limit", nil)
		}
	}
	return nil
}

func extractZipSafe(stageDir string, archiveBytes []byte) error {
	zr, err := zip.NewReader(bytes.NewReader(archiveBytes), int64(len(archiveBytes)))
	if err != nil {
		return newHandsError(CodeInvalidArg, "invalid zip archive", err)
	}
	root, err := os.OpenRoot(stageDir)
	if err != nil {
		return newHandsError(CodeInternal, "open stage root", err)
	}
	defer root.Close()

	var totalBytes int64
	var fileCount int

	for _, zf := range zr.File {
		mode := zf.Mode()
		if mode&os.ModeSymlink != 0 {
			return newHandsError(CodeEACCES, fmt.Sprintf("symlink rejected in zip: %q", zf.Name), nil)
		}
		if mode&(os.ModeSetuid|os.ModeSetgid) != 0 {
			return newHandsError(CodeEACCES, fmt.Sprintf("setuid/setgid mode rejected in zip: %q", zf.Name), nil)
		}
		cleanRel, err := sanitizeArchiveRelPath(zf.Name)
		if err != nil {
			return err
		}
		if cleanRel == "" {
			continue
		}
		if zf.FileInfo().IsDir() || strings.HasSuffix(zf.Name, "/") {
			if err := mkdirAllInRoot(root, cleanRel); err != nil {
				return newHandsError(CodeInternal, "create zip dir", err)
			}
			continue
		}

		fileCount++
		if fileCount > maxPkgUnpackedFiles {
			return newHandsError(CodeInvalidArg, fmt.Sprintf("zip exceeds max %d files", maxPkgUnpackedFiles), nil)
		}
		if dir := path.Dir(cleanRel); dir != "." && dir != "" {
			if err := mkdirAllInRoot(root, dir); err != nil {
				return newHandsError(CodeInternal, "create zip parent dir", err)
			}
		}

		rc, err := zf.Open()
		if err != nil {
			return newHandsError(CodeInternal, fmt.Sprintf("open zip member %q", cleanRel), err)
		}
		perm := mode.Perm() & 0o755
		if perm == 0 {
			perm = 0o644
		}
		f, err := root.OpenFile(cleanRel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
		if err != nil {
			_ = rc.Close()
			return newHandsError(CodeInternal, fmt.Sprintf("create extracted zip file %q", cleanRel), err)
		}
		remaining := maxPkgUnpackedBytes - totalBytes
		n, copyErr := io.Copy(f, io.LimitReader(rc, remaining+1))
		_ = rc.Close()
		closeErr := f.Close()
		if copyErr != nil {
			return newHandsError(CodeInternal, fmt.Sprintf("write extracted zip file %q", cleanRel), copyErr)
		}
		if closeErr != nil {
			return newHandsError(CodeInternal, fmt.Sprintf("close extracted zip file %q", cleanRel), closeErr)
		}
		totalBytes += n
		if totalBytes > maxPkgUnpackedBytes {
			return newHandsError(CodeInvalidArg, "zip exceeds 256 MiB unpacked size limit", nil)
		}
	}
	return nil
}

func (d *Daemon) readManagedMCPConfig() mcpConfigFile {
	cfg := mcpConfigFile{MCPServers: make(map[string]McpServerConfig)}
	if d.stateDir == "" {
		return cfg
	}
	raw, err := os.ReadFile(filepath.Join(d.stateDir, managedMCPFileName))
	if err != nil {
		return cfg
	}
	var parsed mcpConfigFile
	if json.Unmarshal(raw, &parsed) == nil {
		cfg.MCPServers = parsed.allServers()
	}
	return cfg
}

func (d *Daemon) writeManagedMCPRaw(data []byte) error {
	if err := os.MkdirAll(d.stateDir, 0o700); err != nil {
		return newHandsError(CodeInternal, "create state_dir for managed_mcp.json", err)
	}
	dst := filepath.Join(d.stateDir, managedMCPFileName)
	tmpFile, err := os.CreateTemp(d.stateDir, "managed_mcp-*.tmp")
	if err != nil {
		return newHandsError(CodeInternal, "create temp managed_mcp.json", err)
	}
	tmpName := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		return newHandsError(CodeInternal, "write managed_mcp.json", err)
	}
	if err := tmpFile.Close(); err != nil {
		return newHandsError(CodeInternal, "close temp managed_mcp.json", err)
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		return newHandsError(CodeInternal, "chmod managed_mcp.json", err)
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return newHandsError(CodeInternal, "rename managed_mcp.json", err)
	}
	cleanupTmp = false
	return nil
}

func (d *Daemon) writeManagedMCPConfig(cfg mcpConfigFile) error {
	data, err := json.MarshalIndent(mcpConfigFile{MCPServers: cfg.MCPServers}, "", "  ")
	if err != nil {
		return newHandsError(CodeInternal, "marshal managed_mcp.json", err)
	}
	return d.writeManagedMCPRaw(data)
}

func (d *Daemon) upsertManagedMCPForPackage(pkgID string, specJSON []byte, extraEnv map[string]string) error {
	trimmed := bytes.TrimSpace(specJSON)
	if len(trimmed) == 0 {
		return nil
	}
	if !json.Valid(trimmed) {
		return newHandsError(CodeInvalidArg, fmt.Sprintf("invalid mcp_spec_json for package %q", pkgID), nil)
	}
	servers := make(map[string]McpServerConfig)

	// Format 1: {"mcpServers": {...}} or {"servers": {...}}
	var cfgFile mcpConfigFile
	if json.Unmarshal(trimmed, &cfgFile) == nil && (len(cfgFile.MCPServers) > 0 || len(cfgFile.Servers) > 0) {
		servers = cfgFile.allServers()
	} else {
		// Format 2: []pluginv1.MCPServerSpec
		var specs []pluginv1.MCPServerSpec
		if json.Unmarshal(trimmed, &specs) == nil && len(specs) > 0 {
			for _, sp := range specs {
				if strings.TrimSpace(sp.Name) == "" {
					continue
				}
				servers[sp.Name] = McpServerConfig{
					Command:   sp.Command,
					Args:      sp.Args,
					Env:       sp.Env,
					Cwd:       sp.WorkDir,
					URL:       sp.URL,
					Transport: sp.Transport,
					Headers:   sp.Headers,
				}
			}
		} else {
			// Format 3: single pluginv1.MCPServerSpec
			var sp pluginv1.MCPServerSpec
			if json.Unmarshal(trimmed, &sp) == nil && (sp.Command != "" || sp.URL != "") {
				name := strings.TrimSpace(sp.Name)
				if name == "" {
					name = pkgID
				}
				servers[name] = McpServerConfig{
					Command:   sp.Command,
					Args:      sp.Args,
					Env:       sp.Env,
					Cwd:       sp.WorkDir,
					URL:       sp.URL,
					Transport: sp.Transport,
					Headers:   sp.Headers,
				}
			}
		}
	}

	if len(servers) == 0 {
		return nil
	}
	for name, srv := range servers {
		if !srv.isHTTP() && strings.TrimSpace(srv.Command) == "" {
			return newHandsError(CodeInvalidArg, fmt.Sprintf("managed mcp server %q in package %q missing command/url", name, pkgID), nil)
		}
	}

	existing := d.readManagedMCPConfig()
	// Remove any stale entries from previous version of this package.
	for name, srv := range existing.MCPServers {
		if srv.PackageID == pkgID {
			delete(existing.MCPServers, name)
		}
	}
	for name, srv := range servers {
		srv.PackageID = pkgID
		srv.Managed = true
		if len(extraEnv) > 0 {
			merged := make(map[string]string, len(srv.Env)+len(extraEnv))
			for k, v := range srv.Env {
				merged[k] = v
			}
			for k, v := range extraEnv {
				merged[k] = v
			}
			srv.Env = merged
		}
		existing.MCPServers[name] = srv
	}
	return d.writeManagedMCPConfig(existing)
}

func (d *Daemon) removeManagedMCPForPackage(pkgID string) error {
	existing := d.readManagedMCPConfig()
	changed := false
	for name, srv := range existing.MCPServers {
		if srv.PackageID == pkgID {
			delete(existing.MCPServers, name)
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return d.writeManagedMCPConfig(existing)
}
