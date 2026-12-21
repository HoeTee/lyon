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
	"strconv"
	"strings"
	"time"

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

// LoadIndex reads plugins/index.yaml into pluginv1.MarketIndex without external YAML deps.
func LoadIndex(pluginsDir string) (*pluginv1.MarketIndex, error) {
	dir := ResolvePluginsDir(pluginsDir)
	raw, err := os.ReadFile(filepath.Join(dir, "index.yaml"))
	if err != nil {
		return nil, fmt.Errorf("read market index: %w", err)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && trimmed[0] == '{' {
		var idx pluginv1.MarketIndex
		if err := json.Unmarshal(trimmed, &idx); err != nil {
			return nil, fmt.Errorf("parse json market index: %w", err)
		}
		return &idx, nil
	}
	return parseMarketIndexYAML(string(raw))
}

// LoadPluginManifest reads plugin.json or plugin.yaml from raw bytes.
func LoadPluginManifest(raw []byte) (*pluginv1.PluginManifest, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("empty plugin manifest")
	}
	if trimmed[0] == '{' {
		var m pluginv1.PluginManifest
		if err := json.Unmarshal(trimmed, &m); err != nil {
			return nil, err
		}
		return &m, nil
	}
	kv, lists := parseSimpleYAMLMap(string(raw))
	m := &pluginv1.PluginManifest{
		ID:          kv["id"],
		Name:        kv["name"],
		DisplayName: kv["display_name"],
		Version:     kv["version"],
		Kind:        kv["kind"],
		Description: kv["description"],
		Author:      kv["author"],
		Homepage:    kv["homepage"],
		License:     kv["license"],
		SourceRef:   kv["source_ref"],
		Entrypoint:  kv["entrypoint"],
		Tags:        lists["tags"],
		Skills:      lists["skills"],
	}
	if m.ID == "" {
		m.ID = m.Name
	}
	if m.Name == "" {
		m.Name = m.ID
	}
	return m, nil
}

// ParsedSkill represents a discovered SKILL.md entry inside a package bundle.
type ParsedSkill struct {
	Frontmatter  pluginv1.SkillFrontmatter
	BodyMD       string
	LocalRelPath string
}

// ParseSkillMarkdown parses YAML frontmatter (--- ... ---) and body from SKILL.md.
func ParseSkillMarkdown(raw []byte, relPath, fallbackName string) ParsedSkill {
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	var fm pluginv1.SkillFrontmatter
	body := text

	if strings.HasPrefix(text, "---\n") {
		rest := text[4:]
		endIdx := strings.Index(rest, "\n---\n")
		if endIdx < 0 && strings.HasSuffix(rest, "\n---") {
			endIdx = len(rest) - 4
		}
		if endIdx >= 0 {
			fmText := rest[:endIdx]
			after := rest[endIdx+4:]
			body = strings.TrimLeft(after, "\n")
			kv, lists := parseSimpleYAMLMap(fmText)
			fm.Name = strings.TrimSpace(kv["name"])
			fm.Description = strings.TrimSpace(kv["description"])
			fm.Version = strings.TrimSpace(kv["version"])
			fm.Trigger = strings.TrimSpace(kv["trigger"])
			fm.Tags = lists["tags"]
			fm.AllowedTools = lists["allowed_tools"]
			fm.ReadOnly = strings.EqualFold(strings.TrimSpace(kv["read_only"]), "true")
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

// --- Lightweight stdlib-only YAML subset parsers (zero external YAML deps) ---

func unquoteYAML(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 {
		if s[0] == '"' && s[len(s)-1] == '"' {
			if u, err := strconv.Unquote(s); err == nil {
				return u
			}
			return s[1 : len(s)-1]
		}
		if s[0] == '\'' && s[len(s)-1] == '\'' {
			return strings.ReplaceAll(s[1:len(s)-1], "''", "'")
		}
	}
	// Strip trailing inline comment for unquoted values.
	if idx := strings.Index(s, " #"); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}
	return s
}

func parseInlineYAMLList(s string) []string {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "[") || !strings.HasSuffix(s, "]") {
		return nil
	}
	inner := strings.TrimSpace(s[1 : len(s)-1])
	if inner == "" {
		return nil
	}
	parts := strings.Split(inner, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		v := unquoteYAML(p)
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

func parseSimpleYAMLMap(raw string) (map[string]string, map[string][]string) {
	kv := make(map[string]string)
	lists := make(map[string][]string)
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")

	var curListKey string
	var curBlockKey string
	var curBlockFold bool
	var curBlockIndent int
	var blockBuf []string

	flushBlock := func() {
		if curBlockKey == "" {
			return
		}
		if curBlockFold {
			kv[curBlockKey] = strings.TrimSpace(strings.Join(blockBuf, " "))
		} else {
			kv[curBlockKey] = strings.TrimSpace(strings.Join(blockBuf, "\n"))
		}
		curBlockKey = ""
		blockBuf = nil
	}

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		indent := len(line) - len(strings.TrimLeft(line, " "))

		if curBlockKey != "" {
			if trimmed == "" {
				blockBuf = append(blockBuf, "")
				continue
			}
			if indent > curBlockIndent {
				blockBuf = append(blockBuf, trimmed)
				continue
			}
			flushBlock()
		}

		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(trimmed, "- ") && curListKey != "" {
			v := unquoteYAML(strings.TrimPrefix(trimmed, "- "))
			if v != "" {
				lists[curListKey] = append(lists[curListKey], v)
			}
			continue
		}
		curListKey = ""

		colon := strings.IndexByte(trimmed, ':')
		if colon <= 0 {
			continue
		}
		key := strings.TrimSpace(trimmed[:colon])
		val := strings.TrimSpace(trimmed[colon+1:])
		if val == ">" || val == ">-" || val == "|" || val == "|-" {
			curBlockKey = key
			curBlockFold = strings.HasPrefix(val, ">")
			curBlockIndent = indent
			blockBuf = nil
			continue
		}
		if val == "" {
			curListKey = key
			continue
		}
		if strings.HasPrefix(val, "[") && strings.HasSuffix(val, "]") {
			lists[key] = parseInlineYAMLList(val)
			continue
		}
		kv[key] = unquoteYAML(val)
	}
	flushBlock()
	return kv, lists
}

func parseMarketIndexYAML(raw string) (*pluginv1.MarketIndex, error) {
	idx := &pluginv1.MarketIndex{}
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")

	inPresets := false
	var cur *pluginv1.MarketPreset
	var curListField string

	applyPresetKV := func(p *pluginv1.MarketPreset, k, v string) {
		switch k {
		case "id":
			p.ID = unquoteYAML(v)
		case "name":
			p.Name = unquoteYAML(v)
		case "display_name":
			p.DisplayName = unquoteYAML(v)
		case "kind":
			p.Kind = unquoteYAML(v)
		case "description":
			p.Description = unquoteYAML(v)
		case "source_ref":
			p.SourceRef = unquoteYAML(v)
		case "version":
			p.Version = unquoteYAML(v)
		case "plugin_file":
			p.PluginFile = unquoteYAML(v)
		case "tags":
			if strings.HasPrefix(strings.TrimSpace(v), "[") {
				p.Tags = parseInlineYAMLList(v)
			} else if v == "" {
				curListField = "tags"
			}
		case "featured":
			p.Featured = strings.EqualFold(unquoteYAML(v), "true")
		case "builtin":
			p.Builtin = strings.EqualFold(unquoteYAML(v), "true")
		}
	}

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		if indent == 0 {
			if cur != nil {
				idx.Presets = append(idx.Presets, *cur)
				cur = nil
			}
			curListField = ""
			inPresets = false
			if colon := strings.IndexByte(trimmed, ':'); colon > 0 {
				k := strings.TrimSpace(trimmed[:colon])
				v := strings.TrimSpace(trimmed[colon+1:])
				switch k {
				case "version":
					idx.Version = unquoteYAML(v)
				case "updated_at":
					idx.UpdatedAt = unquoteYAML(v)
				case "presets":
					inPresets = true
				}
			}
			continue
		}

		if !inPresets {
			continue
		}

		if strings.HasPrefix(trimmed, "- ") && indent <= 4 {
			if cur != nil {
				idx.Presets = append(idx.Presets, *cur)
			}
			cur = &pluginv1.MarketPreset{}
			curListField = ""
			rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "- "))
			if colon := strings.IndexByte(rest, ':'); colon > 0 {
				applyPresetKV(cur, strings.TrimSpace(rest[:colon]), strings.TrimSpace(rest[colon+1:]))
			}
			continue
		}

		if cur == nil {
			continue
		}
		if strings.HasPrefix(trimmed, "- ") && curListField == "tags" {
			if v := unquoteYAML(strings.TrimPrefix(trimmed, "- ")); v != "" {
				cur.Tags = append(cur.Tags, v)
			}
			continue
		}
		curListField = ""
		if colon := strings.IndexByte(trimmed, ':'); colon > 0 {
			applyPresetKV(cur, strings.TrimSpace(trimmed[:colon]), strings.TrimSpace(trimmed[colon+1:]))
		}
	}
	if cur != nil {
		idx.Presets = append(idx.Presets, *cur)
	}
	return idx, nil
}
