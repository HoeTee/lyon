package hands

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"strings"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
)

const (
	defaultTreeLimit   = 2000
	defaultSearchLimit = 200
	maxSearchFileBytes = 4 * 1024 * 1024
)

var alwaysIgnoredDirs = map[string]struct{}{
	".git":            {},
	".worktrees":      {},
	".lyon-worktrees": {},
	".lyon-trash":     {},
}

func scopeLockKey(worktreeID, relPath string) string {
	return worktreeID + "\x00" + relPath
}

func (d *Daemon) handleFs(ctx context.Context, frame *handsv1.HostFrame) (*handsv1.ResultFrame, error) {
	req := frame.Fs
	if req == nil {
		return nil, newHandsError(CodeInvalidArg, "missing fs request", nil)
	}
	root, _, err := openScope(d.rootDir, d.mode, frame.WorktreeID)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	switch req.Op {
	case handsv1.FsOpRead:
		return d.handleFsRead(root, frame, req)
	case handsv1.FsOpTree:
		return d.handleFsTree(ctx, root, req)
	case handsv1.FsOpSearch:
		return d.handleFsSearch(ctx, root, req)
	case handsv1.FsOpWrite:
		return d.handleFsWrite(root, frame, req)
	case handsv1.FsOpPatch:
		return d.handleFsPatch(root, frame, req)
	case handsv1.FsOpDelete:
		return d.handleFsDelete(root, frame, req)
	default:
		return nil, newHandsError(CodeInvalidArg, fmt.Sprintf("unsupported fs op: %q", req.Op), nil)
	}
}

func (d *Daemon) handleFsRead(root *os.Root, frame *handsv1.HostFrame, req *handsv1.FsRequest) (*handsv1.ResultFrame, error) {
	rel, err := CleanRelPath(req.RelPath, false)
	if err != nil {
		return nil, err
	}
	data, _, err := rootReadFile(root, rel)
	if err != nil {
		return nil, err
	}
	etag := ComputeETag(data)
	d.views.RecordRead(frame.ThreadID, frame.WorktreeID, rel, etag)

	text := string(data)
	var lines []string
	if text == "" {
		lines = nil
	} else {
		trimmed := strings.TrimSuffix(text, "\n")
		lines = strings.Split(trimmed, "\n")
	}
	totalLines := len(lines)

	offset := int(req.Offset)
	if offset < 0 {
		offset = 0
	}
	end := totalLines
	if req.Limit > 0 && offset+int(req.Limit) < end {
		end = offset + int(req.Limit)
	}
	var sliceContent string
	truncated := false
	if offset < totalLines {
		sliceContent = strings.Join(lines[offset:end], "\n")
		if strings.HasSuffix(text, "\n") && end == totalLines {
			sliceContent += "\n"
		} else if end < totalLines {
			sliceContent += "\n"
			truncated = true
		}
	}

	payload, _ := json.Marshal(map[string]any{
		"rel_path":    rel,
		"content":     sliceContent,
		"offset":      offset,
		"limit":       req.Limit,
		"total_lines": totalLines,
		"size_bytes":  len(data),
		"truncated":   truncated,
	})
	return &handsv1.ResultFrame{
		Status:      "COMPLETED",
		ETag:        etag,
		PayloadJSON: payload,
	}, nil
}

type treeEntry struct {
	Path  string `json:"path"`
	IsDir bool   `json:"is_dir"`
	Size  int64  `json:"size,omitempty"`
}

func (d *Daemon) handleFsTree(ctx context.Context, root *os.Root, req *handsv1.FsRequest) (*handsv1.ResultFrame, error) {
	startRel, err := CleanRelPath(req.RelPath, true)
	if err != nil {
		return nil, err
	}
	limit := int(req.Limit)
	if limit <= 0 {
		limit = defaultTreeLimit
	}

	var ign *ignoreMatcher
	if req.RespectIgnore {
		ign = loadRootGitIgnore(root)
	}

	entries := make([]treeEntry, 0, 64)
	truncated := false
	errStop := errors.New("limit reached")

	walkErr := fs.WalkDir(root.FS(), startRel, func(p string, de fs.DirEntry, werr error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if werr != nil {
			// Skip unreadable entries but report error if root itself is missing.
			if p == startRel {
				return werr
			}
			return nil
		}
		if p == "." || p == startRel {
			if de.IsDir() {
				return nil
			}
		}
		name := de.Name()
		if de.IsDir() {
			if _, skip := alwaysIgnoredDirs[name]; skip {
				return fs.SkipDir
			}
		}
		if ign != nil && ign.Matches(p, de.IsDir()) {
			if de.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if req.GlobFilter != "" && !de.IsDir() && !matchGlob(req.GlobFilter, p) {
			return nil
		}
		if len(entries) >= limit {
			truncated = true
			return errStop
		}
		var sz int64
		if !de.IsDir() {
			if info, ierr := de.Info(); ierr == nil {
				sz = info.Size()
			}
		}
		entries = append(entries, treeEntry{
			Path:  p,
			IsDir: de.IsDir(),
			Size:  sz,
		})
		return nil
	})
	if walkErr != nil && !errors.Is(walkErr, errStop) {
		return nil, mapRootErr(startRel, walkErr)
	}

	payload, _ := json.Marshal(map[string]any{
		"root":      startRel,
		"entries":   entries,
		"total":     len(entries),
		"truncated": truncated,
	})
	return &handsv1.ResultFrame{
		Status:      "COMPLETED",
		PayloadJSON: payload,
	}, nil
}

type searchMatch struct {
	Path string `json:"path"`
	Line int    `json:"line,omitempty"`
	Text string `json:"text,omitempty"`
}

func (d *Daemon) handleFsSearch(ctx context.Context, root *os.Root, req *handsv1.FsRequest) (*handsv1.ResultFrame, error) {
	startRel, err := CleanRelPath(req.RelPath, true)
	if err != nil {
		return nil, err
	}
	limit := int(req.Limit)
	if limit <= 0 {
		limit = defaultSearchLimit
	}

	var re *regexp.Regexp
	literalSub := ""
	if req.QueryPattern != "" {
		compiled, cerr := regexp.Compile(req.QueryPattern)
		if cerr != nil {
			literalSub = req.QueryPattern
		} else {
			re = compiled
		}
	}

	var ign *ignoreMatcher
	if req.RespectIgnore {
		ign = loadRootGitIgnore(root)
	}

	matches := make([]searchMatch, 0, 32)
	truncated := false
	errStop := errors.New("limit reached")

	walkErr := fs.WalkDir(root.FS(), startRel, func(p string, de fs.DirEntry, werr error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if werr != nil {
			if p == startRel {
				return werr
			}
			return nil
		}
		if de.IsDir() {
			if p != "." && p != startRel {
				if _, skip := alwaysIgnoredDirs[de.Name()]; skip {
					return fs.SkipDir
				}
				if ign != nil && ign.Matches(p, true) {
					return fs.SkipDir
				}
			}
			return nil
		}
		if ign != nil && ign.Matches(p, false) {
			return nil
		}
		if req.GlobFilter != "" && !matchGlob(req.GlobFilter, p) {
			return nil
		}
		// Glob-only search when QueryPattern is empty.
		if req.QueryPattern == "" {
			if len(matches) >= limit {
				truncated = true
				return errStop
			}
			matches = append(matches, searchMatch{Path: p})
			return nil
		}

		info, ierr := de.Info()
		if ierr != nil || !info.Mode().IsRegular() || info.Size() > maxSearchFileBytes {
			return nil
		}
		f, oerr := root.Open(p)
		if oerr != nil {
			return nil
		}
		defer f.Close()

		// Peek first 8 KiB for binary detection (NUL byte).
		var head [8192]byte
		n, rerr := f.Read(head[:])
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			return nil
		}
		if bytes.IndexByte(head[:n], 0) >= 0 {
			return nil
		}
		reader := io.MultiReader(bytes.NewReader(head[:n]), f)
		scanner := bufio.NewScanner(reader)
		scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		lineNo := 0
		for scanner.Scan() {
			lineNo++
			line := scanner.Text()
			matched := false
			if re != nil {
				matched = re.MatchString(line)
			} else if literalSub != "" {
				matched = strings.Contains(line, literalSub)
			}
			if matched {
				if len(matches) >= limit {
					truncated = true
					return errStop
				}
				matches = append(matches, searchMatch{
					Path: p,
					Line: lineNo,
					Text: line,
				})
			}
		}
		return nil
	})
	if walkErr != nil && !errors.Is(walkErr, errStop) {
		return nil, mapRootErr(startRel, walkErr)
	}

	payload, _ := json.Marshal(map[string]any{
		"matches":   matches,
		"total":     len(matches),
		"truncated": truncated,
	})
	return &handsv1.ResultFrame{
		Status:      "COMPLETED",
		PayloadJSON: payload,
	}, nil
}

func (d *Daemon) handleFsWrite(root *os.Root, frame *handsv1.HostFrame, req *handsv1.FsRequest) (*handsv1.ResultFrame, error) {
	rel, err := CleanRelPath(req.RelPath, false)
	if err != nil {
		return nil, err
	}

	unlock := d.mutQueue.Lock(scopeLockKey(frame.WorktreeID, rel))
	defer unlock()

	var currentETag string
	var exists bool
	perm := os.FileMode(0o644)
	if existing, existingPerm, rerr := rootReadFile(root, rel); rerr == nil {
		exists = true
		currentETag = ComputeETag(existing)
		perm = existingPerm
	} else {
		var he *HandsError
		if !errors.As(rerr, &he) || he.Code != CodeENOENT {
			return nil, rerr
		}
	}

	if err := d.views.VerifyWrite(frame.ThreadID, frame.WorktreeID, rel, req.ExpectedETag, currentETag, exists, req.RefuseUnread); err != nil {
		return nil, err
	}

	if err := rootAtomicWrite(root, rel, req.Content, perm); err != nil {
		return nil, err
	}

	newETag := ComputeETag(req.Content)
	d.views.RecordRead(frame.ThreadID, frame.WorktreeID, rel, newETag)

	payload, _ := json.Marshal(map[string]any{
		"rel_path":   rel,
		"size_bytes": len(req.Content),
		"etag":       newETag,
	})
	return &handsv1.ResultFrame{
		Status:      "COMPLETED",
		ETag:        newETag,
		PayloadJSON: payload,
	}, nil
}

func (d *Daemon) handleFsDelete(root *os.Root, frame *handsv1.HostFrame, req *handsv1.FsRequest) (*handsv1.ResultFrame, error) {
	rel, err := CleanRelPath(req.RelPath, false)
	if err != nil {
		return nil, err
	}

	unlock := d.mutQueue.Lock(scopeLockKey(frame.WorktreeID, rel))
	defer unlock()

	if req.ExpectedETag != "" || req.RefuseUnread {
		existing, _, rerr := rootReadFile(root, rel)
		if rerr != nil {
			return nil, rerr
		}
		curETag := ComputeETag(existing)
		if err := d.views.VerifyWrite(frame.ThreadID, frame.WorktreeID, rel, req.ExpectedETag, curETag, true, req.RefuseUnread); err != nil {
			return nil, err
		}
	}

	trashPath, err := SoftDelete(root, rel)
	if err != nil {
		return nil, err
	}

	payload, _ := json.Marshal(map[string]any{
		"deleted":    rel,
		"trash_path": trashPath,
	})
	return &handsv1.ResultFrame{
		Status:      "COMPLETED",
		PayloadJSON: payload,
	}, nil
}

// --- .gitignore & glob helpers ---

type ignoreRule struct {
	pattern string
	negate  bool
	dirOnly bool
	rooted  bool
}

type ignoreMatcher struct {
	rules []ignoreRule
}

func loadRootGitIgnore(root *os.Root) *ignoreMatcher {
	data, _, err := rootReadFile(root, ".gitignore")
	if err != nil {
		return nil
	}
	var rules []ignoreRule
	for _, rawLine := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		r := ignoreRule{}
		if strings.HasPrefix(line, "!") {
			r.negate = true
			line = strings.TrimPrefix(line, "!")
		}
		if strings.HasSuffix(line, "/") {
			r.dirOnly = true
			line = strings.TrimSuffix(line, "/")
		}
		if strings.HasPrefix(line, "/") {
			r.rooted = true
			line = strings.TrimPrefix(line, "/")
		} else if strings.Contains(line, "/") {
			r.rooted = true
		}
		if line == "" {
			continue
		}
		r.pattern = line
		rules = append(rules, r)
	}
	if len(rules) == 0 {
		return nil
	}
	return &ignoreMatcher{rules: rules}
}

func (m *ignoreMatcher) Matches(relPath string, isDir bool) bool {
	if m == nil {
		return false
	}
	relPath = strings.TrimPrefix(relPath, "./")
	ignored := false
	for _, r := range m.rules {
		if r.dirOnly && !isDir {
			// Also match files inside an ignored directory.
			parts := strings.Split(relPath, "/")
			matchedAncestor := false
			for i := 1; i < len(parts); i++ {
				anc := strings.Join(parts[:i], "/")
				if r.matchPath(anc) {
					matchedAncestor = true
					break
				}
			}
			if !matchedAncestor {
				continue
			}
		} else if !r.matchPath(relPath) {
			continue
		}
		ignored = !r.negate
	}
	return ignored
}

func (r ignoreRule) matchPath(relPath string) bool {
	if r.rooted {
		return matchGlob(r.pattern, relPath)
	}
	if matchGlob(r.pattern, path.Base(relPath)) {
		return true
	}
	return matchGlob(r.pattern, relPath)
}

// matchGlob supports '*', '?', and '**' over slash-separated paths.
func matchGlob(pattern, target string) bool {
	pattern = strings.ReplaceAll(pattern, "\\", "/")
	target = strings.TrimPrefix(strings.ReplaceAll(target, "\\", "/"), "./")

	if !strings.Contains(pattern, "/") && strings.Contains(target, "/") {
		if ok, _ := path.Match(pattern, path.Base(target)); ok {
			return true
		}
	}
	if !strings.Contains(pattern, "**") {
		ok, _ := path.Match(pattern, target)
		return ok
	}
	return matchDoubleStar(strings.Split(pattern, "/"), strings.Split(target, "/"))
}

func matchDoubleStar(patParts, tgtParts []string) bool {
	if len(patParts) == 0 {
		return len(tgtParts) == 0
	}
	if patParts[0] == "**" {
		if matchDoubleStar(patParts[1:], tgtParts) {
			return true
		}
		if len(tgtParts) > 0 {
			return matchDoubleStar(patParts, tgtParts[1:])
		}
		return false
	}
	if len(tgtParts) == 0 {
		return false
	}
	ok, _ := path.Match(patParts[0], tgtParts[0])
	if !ok {
		return false
	}
	return matchDoubleStar(patParts[1:], tgtParts[1:])
}
