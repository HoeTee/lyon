package market

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/king-ly01/lyon-sdk/pluginv1"
)

var validPkgIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// ValidPackageID reports whether id conforms to ^[a-z0-9][a-z0-9._-]{0,63}$ without "..".
func ValidPackageID(id string) bool {
	if !validPkgIDRe.MatchString(id) {
		return false
	}
	return id != "." && id != ".." && !strings.Contains(id, "..")
}

// SanitizePackageID derives a valid lowercase package ID from an arbitrary string.
func SanitizePackageID(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), ".-_")
	for strings.Contains(out, "..") {
		out = strings.ReplaceAll(out, "..", ".")
	}
	for strings.Contains(out, "--") {
		out = strings.ReplaceAll(out, "--", "-")
	}
	if len(out) > 64 {
		out = strings.TrimRight(out[:64], ".-_")
	}
	if !ValidPackageID(out) {
		sum := sha256Sum([]byte(raw))
		return "pkg-" + hex.EncodeToString(sum[:4])
	}
	return out
}

func sha256Sum(b []byte) [32]byte {
	return sha256.Sum256(b)
}

// ResolvePluginsDir locates the plugins/ directory containing index.yaml.
func ResolvePluginsDir(explicit string) string {
	candidates := []string{
		strings.TrimSpace(explicit),
		strings.TrimSpace(os.Getenv("LYON_PLUGINS_DIR")),
		"./plugins",
		"../plugins",
		"../../plugins",
		"../../../plugins",
		"/app/plugins",
	}
	for _, c := range candidates {
		if c == "" {
			continue
		}
		if st, err := os.Stat(filepath.Join(c, "index.yaml")); err == nil && !st.IsDir() {
			return c
		}
	}
	if explicit != "" {
		return explicit
	}
	if env := strings.TrimSpace(os.Getenv("LYON_PLUGINS_DIR")); env != "" {
		return env
	}
	return "./plugins"
}

// LoadIndex reads plugins/index.yaml (YAML or JSON) into pluginv1.MarketIndex using yaml.v3.
func LoadIndex(pluginsDir string) (*pluginv1.MarketIndex, error) {
	dir := ResolvePluginsDir(pluginsDir)
	raw, err := os.ReadFile(filepath.Join(dir, "index.yaml"))
	if err != nil {
		return nil, fmt.Errorf("read market index: %w", err)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return &pluginv1.MarketIndex{}, nil
	}
	if trimmed[0] == '{' {
		var idx pluginv1.MarketIndex
		if err := json.Unmarshal(trimmed, &idx); err != nil {
			return nil, fmt.Errorf("parse json market index: %w", err)
		}
		return &idx, nil
	}
	var idx pluginv1.MarketIndex
	if err := yaml.Unmarshal(raw, &idx); err != nil {
		return nil, fmt.Errorf("parse yaml market index: %w", err)
	}
	return &idx, nil
}

// LoadPluginManifest reads plugin.json or plugin.yaml from raw bytes using yaml.v3,
// preserving nested structures such as mcp_servers and hooks.
func LoadPluginManifest(raw []byte) (*pluginv1.PluginManifest, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("empty plugin manifest")
	}
	var m pluginv1.PluginManifest
	if trimmed[0] == '{' {
		if err := json.Unmarshal(trimmed, &m); err != nil {
			return nil, fmt.Errorf("parse json plugin manifest: %w", err)
		}
	} else {
		if err := yaml.Unmarshal(raw, &m); err != nil {
			return nil, fmt.Errorf("parse yaml plugin manifest: %w", err)
		}
	}
	if m.ID == "" {
		m.ID = m.Name
	}
	if m.Name == "" {
		m.Name = m.ID
	}
	return &m, nil
}

// ParsedSkill represents a discovered SKILL.md entry inside a package bundle.
type ParsedSkill struct {
	Frontmatter  pluginv1.SkillFrontmatter
	BodyMD       string
	LocalRelPath string
}

// ParseSkillMarkdown parses YAML frontmatter (--- ... ---) via yaml.v3 and body from SKILL.md.
func ParseSkillMarkdown(raw []byte, relPath, fallbackName string) ParsedSkill {
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	var fm pluginv1.SkillFrontmatter
	body := text

	if strings.HasPrefix(text, "---\n") {
		rest := text[4:]
		endIdx := strings.Index(rest, "\n---\n")
		delimiterLen := 5
		if endIdx < 0 && strings.HasSuffix(rest, "\n---") {
			endIdx = len(rest) - 4
			delimiterLen = 4
		}
		if endIdx >= 0 {
			fmText := rest[:endIdx]
			after := rest[endIdx+delimiterLen:]
			body = strings.TrimLeft(after, "\n")
			_ = yaml.Unmarshal([]byte(fmText), &fm)
			fm.Name = strings.TrimSpace(fm.Name)
			fm.Description = strings.TrimSpace(fm.Description)
			fm.Version = strings.TrimSpace(fm.Version)
			fm.Trigger = strings.TrimSpace(fm.Trigger)
		}
	}

	if fm.Name == "" {
		fm.Name = strings.TrimSpace(fallbackName)
	}
	if fm.Name == "" {
		dir := filepath.Base(filepath.Dir(relPath))
		if dir != "." && dir != "/" && dir != "" {
			fm.Name = dir
		} else {
			fm.Name = strings.TrimSuffix(filepath.Base(relPath), filepath.Ext(relPath))
		}
	}
	if fm.Description == "" {
		for _, line := range strings.Split(body, "\n") {
			line = strings.TrimSpace(strings.TrimLeft(line, "#"))
			if line != "" {
				if len(line) > 200 {
					line = line[:200]
				}
				fm.Description = line
				break
			}
		}
	}
	return ParsedSkill{
		Frontmatter:  fm,
		BodyMD:       body,
		LocalRelPath: filepath.ToSlash(relPath),
	}
}

// PackLocalDir deterministically packs a local built-in plugin directory into .tar.gz and returns (bytes, sha256Hex).
func PackLocalDir(dir string) ([]byte, string, map[string][]byte, error) {
	files := make(map[string][]byte)
	modes := make(map[string]int64)
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") && p != dir {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		files[rel] = raw
		modes[rel] = int64(info.Mode().Perm() & 0o755)
		return nil
	})
	if err != nil {
		return nil, "", nil, err
	}
	archive, sha, err := packFilesTarGz(files, modes)
	if err != nil {
		return nil, "", nil, err
	}
	return archive, sha, files, nil
}

func packFilesTarGz(files map[string][]byte, modes map[string]int64) ([]byte, string, error) {
	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var buf bytes.Buffer
	gzw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gzw)
	fixedTime := time.Unix(0, 0).UTC()

	for _, rel := range keys {
		data := files[rel]
		mode := int64(0o644)
		if modes != nil && modes[rel] != 0 {
			mode = modes[rel] & 0o755
		} else if strings.HasSuffix(rel, ".sh") || strings.HasSuffix(rel, ".mjs") || strings.HasSuffix(rel, ".py") {
			mode = 0o755
		}
		hdr := &tar.Header{
			Name:     rel,
			Mode:     mode,
			Size:     int64(len(data)),
			ModTime:  fixedTime,
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, "", err
		}
		if _, err := tw.Write(data); err != nil {
			return nil, "", err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, "", err
	}
	if err := gzw.Close(); err != nil {
		return nil, "", err
	}
	raw := buf.Bytes()
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:]), nil
}
