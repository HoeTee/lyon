package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/king-ly01/lyonex/internal/i18n"
)

var releaseAPIURL = "https://api.github.com/repos/king-ly01/lyonex/releases/latest"
var executablePath = os.Executable

const (
	releaseCheckTimeout    = 30 * time.Second
	releaseDownloadTimeout = 5 * time.Minute
	maxReleaseMetadataSize = 1 << 20
	maxReleaseBinarySize   = 256 << 20
)

type githubRelease struct {
	TagName string        `json:"tag_name"`
	Assets  []githubAsset `json:"assets"`
}

type githubAsset struct {
	Name               string `json:"name"`
	Size               int64  `json:"size"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

func (r githubRelease) downloadable(name string) (githubAsset, error) {
	for _, asset := range r.Assets {
		if asset.Name != name {
			continue
		}
		if asset.BrowserDownloadURL == "" {
			return githubAsset{}, fmt.Errorf("release %s asset %s has no download URL", r.TagName, name)
		}
		return asset, nil
	}
	return githubAsset{}, fmt.Errorf("release %s has no %s asset", r.TagName, name)
}

func (a *app) cmdUpdate(arg string) error {
	raw := strings.TrimSpace(arg)
	apply := strings.EqualFold(raw, "apply")
	if raw != "" && !apply {
		return fmt.Errorf("unknown argument %q (usage: /update [apply])", raw)
	}

	ctx, cancel := context.WithCancel(context.Background())
	a.signals.setCancel(cancel)
	defer func() {
		a.signals.clearCancel()
		cancel()
	}()
	err := a.updateRelease(ctx, apply)
	if err != nil && ctx.Err() != nil {
		fmt.Fprintln(a.stdout, i18n.T(a.lang, "cancelled"))
		return nil
	}
	return err
}

func (a *app) updateRelease(ctx context.Context, apply bool) error {
	fmt.Fprintln(a.stdout, "Checking for updates...")
	rel, err := fetchRelease(ctx)
	if err != nil {
		return err
	}
	latest := strings.TrimPrefix(strings.TrimSpace(rel.TagName), "v")
	if latest == "" {
		return errors.New("release metadata has no tag_name")
	}
	version, err := releaseVersion(latest)
	if err != nil {
		return err
	}
	installed, err := releaseVersion(Version)
	if err != nil {
		return err
	}

	fmt.Fprintf(a.stdout, "Latest release: %s (installed %s)\n", rel.TagName, Version)
	switch slices.Compare(version, installed) {
	case 0:
		fmt.Fprintln(a.stdout, "Lyonex is up to date.")
		return nil
	case -1:
		fmt.Fprintf(a.stdout, "Installed %s is newer than release %s.\n", Version, latest)
		return nil
	}

	assetName := "lyonex-" + runtime.GOOS + "-" + runtime.GOARCH
	binary, err := rel.downloadable(assetName)
	if err != nil {
		return err
	}
	sums, err := rel.downloadable("SHA256SUMS")
	if err != nil {
		return err
	}

	fmt.Fprintf(a.stdout, "Update available: %s -> %s\n", Version, latest)
	if binary.Size > 0 {
		fmt.Fprintf(a.stdout, "Asset: %s (%.1f MB)\n", assetName, float64(binary.Size)/(1<<20))
	} else {
		fmt.Fprintf(a.stdout, "Asset: %s\n", assetName)
	}

	if !apply {
		if a.term == nil || !a.term.TTY() {
			fmt.Fprintln(a.stdout, "Run /update apply to install.")
			return nil
		}
		confirm, err := a.confirmAction("Install " + latest)
		if err != nil {
			return err
		}
		if !confirm {
			fmt.Fprintln(a.stdout, i18n.T(a.lang, "cancelled"))
			return nil
		}
	}

	if err := a.installRelease(ctx, binary, sums); err != nil {
		return err
	}
	fmt.Fprintf(a.stdout, "Updated Lyonex %s -> %s. Restart Lyonex to use the new version.\n", Version, latest)
	return nil
}

func (a *app) installRelease(ctx context.Context, binary, sums githubAsset) error {
	if binary.Size > maxReleaseBinarySize {
		return fmt.Errorf("release asset %s exceeds maximum size (%d bytes)", binary.Name, binary.Size)
	}
	exePath, err := executablePath()
	if err != nil {
		return fmt.Errorf("locate executable: %w", err)
	}
	info, err := os.Stat(exePath)
	if err != nil {
		return fmt.Errorf("stat %s: %w", exePath, err)
	}
	perm := info.Mode().Perm()
	if perm&0o100 == 0 {
		perm |= 0o755
	}
	sumsData, err := releaseGetBytes(ctx, sums.BrowserDownloadURL, "application/octet-stream")
	if err != nil {
		return fmt.Errorf("download SHA256SUMS: %w", err)
	}
	want, ok := checksumFor(sumsData, binary.Name)
	if !ok {
		return fmt.Errorf("SHA256SUMS has no entry for %s", binary.Name)
	}

	tmp, err := os.CreateTemp(filepath.Dir(exePath), ".lyonex-update-*")
	if err != nil {
		return fmt.Errorf("stage update next to %s: %w", exePath, err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	fmt.Fprintf(a.stdout, "Downloading %s...\n", binary.Name)
	err = stageRelease(ctx, tmp, binary, want, perm)
	if closeErr := tmp.Close(); err != nil || closeErr != nil {
		return errors.Join(err, closeErr)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, exePath); err != nil {
		return fmt.Errorf("replace %s: %w", exePath, err)
	}
	fmt.Fprintf(a.stdout, "Verified SHA256 %s\nInstalled to %s\n", want, exePath)
	return nil
}

func stageRelease(ctx context.Context, tmp *os.File, binary githubAsset, want string, mode os.FileMode) error {
	limit := int64(maxReleaseBinarySize)
	if binary.Size > 0 && binary.Size < maxReleaseBinarySize {
		// Allow +1 byte so MaxBytesReader does not error when EOF arrives on a follow-up Read.
		limit = binary.Size + 1
	}
	hash := sha256.New()
	n, err := releaseGet(ctx, binary.BrowserDownloadURL, "application/octet-stream", releaseDownloadTimeout, limit, io.MultiWriter(tmp, hash))
	if err != nil {
		return fmt.Errorf("download %s: %w", binary.Name, err)
	}
	if binary.Size > 0 && n != binary.Size {
		return fmt.Errorf("download %s: size mismatch (expected %d bytes, got %d)", binary.Name, binary.Size, n)
	}
	if got := hex.EncodeToString(hash.Sum(nil)); got != want {
		return fmt.Errorf("SHA256 mismatch for %s: expected %s, got %s", binary.Name, want, got)
	}
	if err := tmp.Chmod(mode); err != nil {
		return err
	}
	return tmp.Sync()
}

func fetchRelease(ctx context.Context) (githubRelease, error) {
	var rel githubRelease
	data, err := releaseGetBytes(ctx, releaseAPIURL, "application/vnd.github+json")
	if err != nil {
		return rel, fmt.Errorf("check for updates: %w", err)
	}
	if err := json.Unmarshal(data, &rel); err != nil {
		return rel, fmt.Errorf("parse release metadata: %w", err)
	}
	return rel, nil
}

func releaseGetBytes(ctx context.Context, url, accept string) ([]byte, error) {
	var data bytes.Buffer
	_, err := releaseGet(ctx, url, accept, releaseCheckTimeout, maxReleaseMetadataSize, &data)
	return data.Bytes(), err
}

func releaseGet(ctx context.Context, url, accept string, timeout time.Duration, limit int64, dst io.Writer) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", "lyonex/"+Version)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		detail := ""
		if snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512)); len(snippet) > 0 {
			detail = ": " + collapsePreview(string(snippet))
		}
		return 0, fmt.Errorf("GET %s: %s%s", url, resp.Status, detail)
	}
	var body io.Reader = resp.Body
	if limit > 0 {
		body = http.MaxBytesReader(nil, resp.Body, limit)
	}
	return io.Copy(dst, body)
}

func checksumFor(sums []byte, name string) (string, bool) {
	for _, line := range strings.Split(string(sums), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || filepath.Base(strings.TrimPrefix(fields[1], "*")) != name {
			continue
		}
		sum := strings.ToLower(fields[0])
		if len(sum) != 64 {
			continue
		}
		if _, err := hex.DecodeString(sum); err != nil {
			continue
		}
		return sum, true
	}
	return "", false
}

func releaseVersion(tag string) ([]int, error) {
	parts := strings.Split(tag, ".")
	if len(parts) != 3 {
		return nil, fmt.Errorf("invalid release version %q", tag)
	}
	version := make([]int, 3)
	for i, part := range parts {
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 || strconv.Itoa(n) != part {
			return nil, fmt.Errorf("invalid release version %q", tag)
		}
		version[i] = n
	}
	return version, nil
}
