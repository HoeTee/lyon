package hands

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
)

type patchOpKind int

const (
	patchOpAdd patchOpKind = iota
	patchOpUpdate
	patchOpDelete
)

type hunkLine struct {
	prefix byte // ' ', '+', '-'
	text   string
}

type patchHunk struct {
	lines []hunkLine
}

type filePatchOp struct {
	kind         patchOpKind
	relPath      string
	addLines     []string
	hunks        []patchHunk
	verifyDelete bool
}

type plannedPatchChange struct {
	relPath     string
	kind        patchOpKind
	newContent  []byte
	hadOriginal bool
	origContent []byte
	origPerm    os.FileMode
}

type patchFileResult struct {
	Path string `json:"path"`
	Op   string `json:"op"`
	ETag string `json:"etag,omitempty"`
}

func (d *Daemon) handleFsPatch(root *os.Root, frame *handsv1.HostFrame, req *handsv1.FsRequest) (*handsv1.ResultFrame, error) {
	patchText := string(req.Content)
	if strings.TrimSpace(patchText) == "" {
		return nil, newHandsError(CodeInvalidArg, "patch content cannot be empty", nil)
	}

	var ops []filePatchOp
	var err error
	if strings.Contains(patchText, "*** Begin Patch") {
		ops, err = parseCodexPatch(patchText)
	} else {
		ops, err = parseUnifiedPatch(patchText)
	}
	if err != nil {
		return nil, newHandsError(CodeInvalidArg, "parse patch failed", err)
	}
	if len(ops) == 0 {
		return nil, newHandsError(CodeInvalidArg, "no file operations found in patch", nil)
	}

	// Clean and validate all paths up-front and compute lock keys.
	lockKeys := make([]string, 0, len(ops))
	for i := range ops {
		cleaned, err := CleanRelPath(ops[i].relPath, false)
		if err != nil {
			return nil, err
		}
		ops[i].relPath = cleaned
		lockKeys = append(lockKeys, scopeLockKey(frame.WorktreeID, cleaned))
	}

	unlock := d.mutQueue.LockMulti(lockKeys)
	defer unlock()

	// Stage and validate all changes in memory first via *os.Root.
	planned := make([]plannedPatchChange, 0, len(ops))
	for _, op := range ops {
		pc := plannedPatchChange{
			relPath:  op.relPath,
			kind:     op.kind,
			origPerm: 0o644,
		}

		switch op.kind {
		case patchOpAdd:
			if _, err := root.Lstat(op.relPath); err == nil {
				return nil, newHandsError(CodeETAGConflict, fmt.Sprintf("add file %q: file already exists", op.relPath), nil)
			} else if !errors.Is(err, os.ErrNotExist) {
				return nil, mapRootErr(op.relPath, err)
			}
			content := strings.Join(op.addLines, "\n")
			if len(op.addLines) > 0 {
				content += "\n"
			}
			pc.newContent = []byte(content)

		case patchOpDelete, patchOpUpdate:
			orig, perm, err := rootReadFile(root, op.relPath)
			if err != nil {
				return nil, err
			}
			curETag := ComputeETag(orig)
			expected := ""
			if len(ops) == 1 || req.RelPath == op.relPath {
				expected = req.ExpectedETag
			}
			if err := d.views.VerifyWrite(frame.ThreadID, frame.WorktreeID, op.relPath, expected, curETag, true, req.RefuseUnread); err != nil {
				return nil, err
			}
			pc.hadOriginal = true
			pc.origContent = orig
			pc.origPerm = perm
			if op.kind == patchOpDelete {
				if op.verifyDelete && !matchesDeletePreimage(string(orig), op.hunks) {
					return nil, newHandsError(CodeETAGConflict, fmt.Sprintf("delete file %q: preimage mismatch", op.relPath), nil)
				}
				break
			}
			updated, err := applyHunks(string(orig), op.hunks)
			if err != nil {
				return nil, newHandsError(CodeETAGConflict, fmt.Sprintf("update file %q: %v", op.relPath, err), err)
			}
			pc.newContent = []byte(updated)
		}
		planned = append(planned, pc)
	}

	// Commit with atomic rollback on failure.
	applied := 0
	rollback := func() {
		for i := applied - 1; i >= 0; i-- {
			c := planned[i]
			if c.hadOriginal {
				_ = rootAtomicWrite(root, c.relPath, c.origContent, c.origPerm)
			} else {
				_ = root.Remove(c.relPath)
			}
		}
	}

	var summary []string
	fileResults := make([]patchFileResult, 0, len(planned))
	var lastETag string

	for _, c := range planned {
		switch c.kind {
		case patchOpAdd:
			if err := rootAtomicWrite(root, c.relPath, c.newContent, 0o644); err != nil {
				rollback()
				return nil, err
			}
			etag := ComputeETag(c.newContent)
			lastETag = etag
			summary = append(summary, "A "+c.relPath)
			fileResults = append(fileResults, patchFileResult{Path: c.relPath, Op: "A", ETag: etag})

		case patchOpUpdate:
			if err := rootAtomicWrite(root, c.relPath, c.newContent, c.origPerm); err != nil {
				rollback()
				return nil, err
			}
			etag := ComputeETag(c.newContent)
			lastETag = etag
			summary = append(summary, "M "+c.relPath)
			fileResults = append(fileResults, patchFileResult{Path: c.relPath, Op: "M", ETag: etag})

		case patchOpDelete:
			if err := root.Remove(c.relPath); err != nil {
				rollback()
				return nil, mapRootErr(c.relPath, err)
			}
			summary = append(summary, "D "+c.relPath)
			fileResults = append(fileResults, patchFileResult{Path: c.relPath, Op: "D"})
		}
		applied++
	}

	// Update agent view tracker after all commits succeeded.
	for _, fr := range fileResults {
		if fr.ETag != "" {
			d.views.RecordRead(frame.ThreadID, frame.WorktreeID, fr.Path, fr.ETag)
		}
	}

	payload, _ := json.Marshal(map[string]any{
		"summary": summary,
		"files":   fileResults,
	})
	return &handsv1.ResultFrame{
		Status:      "COMPLETED",
		ETag:        lastETag,
		PayloadJSON: payload,
	}, nil
}

func parseCodexPatch(patch string) ([]filePatchOp, error) {
	lines := strings.Split(strings.ReplaceAll(patch, "\r\n", "\n"), "\n")
	i := 0
	for i < len(lines) && strings.TrimSpace(lines[i]) != "*** Begin Patch" {
		i++
	}
	if i >= len(lines) {
		return nil, errors.New("missing '*** Begin Patch'")
	}
	i++

	var ops []filePatchOp
	for i < len(lines) {
		line := lines[i]
		if strings.TrimSpace(line) == "*** End Patch" {
			break
		}
		switch {
		case strings.HasPrefix(line, "*** Add File: "):
			rel := strings.TrimSpace(strings.TrimPrefix(line, "*** Add File: "))
			i++
			var addLines []string
			for i < len(lines) && !strings.HasPrefix(lines[i], "*** ") {
				if strings.HasPrefix(lines[i], "+") {
					addLines = append(addLines, lines[i][1:])
				} else if lines[i] != "" {
					addLines = append(addLines, lines[i])
				}
				i++
			}
			ops = append(ops, filePatchOp{kind: patchOpAdd, relPath: rel, addLines: addLines})

		case strings.HasPrefix(line, "*** Delete File: "):
			rel := strings.TrimSpace(strings.TrimPrefix(line, "*** Delete File: "))
			i++
			ops = append(ops, filePatchOp{kind: patchOpDelete, relPath: rel})

		case strings.HasPrefix(line, "*** Update File: "):
			rel := strings.TrimSpace(strings.TrimPrefix(line, "*** Update File: "))
			i++
			var hunks []patchHunk
			var cur *patchHunk
			for i < len(lines) && !strings.HasPrefix(lines[i], "*** ") {
				l := lines[i]
				if strings.HasPrefix(l, "@@") {
					if cur != nil && len(cur.lines) > 0 {
						hunks = append(hunks, *cur)
					}
					cur = &patchHunk{}
					i++
					continue
				}
				if len(l) > 0 && (l[0] == ' ' || l[0] == '+' || l[0] == '-') {
					if cur == nil {
						cur = &patchHunk{}
					}
					cur.lines = append(cur.lines, hunkLine{prefix: l[0], text: l[1:]})
				}
				i++
			}
			if cur != nil && len(cur.lines) > 0 {
				hunks = append(hunks, *cur)
			}
			ops = append(ops, filePatchOp{kind: patchOpUpdate, relPath: rel, hunks: hunks})

		default:
			i++
		}
	}
	return ops, nil
}

func parseUnifiedPatch(patch string) ([]filePatchOp, error) {
	lines := strings.Split(strings.ReplaceAll(patch, "\r\n", "\n"), "\n")
	var ops []filePatchOp
	i := 0
	for i < len(lines) {
		if !strings.HasPrefix(lines[i], "--- ") {
			i++
			continue
		}
		if i+1 >= len(lines) || !strings.HasPrefix(lines[i+1], "+++ ") {
			i++
			continue
		}
		oldPath := cleanDiffPath(strings.TrimPrefix(lines[i], "--- "))
		newPath := cleanDiffPath(strings.TrimPrefix(lines[i+1], "+++ "))
		i += 2

		var hunks []patchHunk
		var cur *patchHunk
		for i < len(lines) {
			l := lines[i]
			if strings.HasPrefix(l, "diff --git ") || (strings.HasPrefix(l, "--- ") && i+1 < len(lines) && strings.HasPrefix(lines[i+1], "+++ ")) {
				break
			}
			if strings.HasPrefix(l, "@@") {
				if cur != nil && len(cur.lines) > 0 {
					hunks = append(hunks, *cur)
				}
				cur = &patchHunk{}
				i++
				continue
			}
			if strings.HasPrefix(l, `\ No newline at end of file`) {
				i++
				continue
			}
			if cur != nil && len(l) > 0 && (l[0] == ' ' || l[0] == '+' || l[0] == '-') {
				cur.lines = append(cur.lines, hunkLine{prefix: l[0], text: l[1:]})
			}
			i++
		}
		if cur != nil && len(cur.lines) > 0 {
			hunks = append(hunks, *cur)
		}

		switch {
		case oldPath == "/dev/null" && newPath != "/dev/null":
			var addLines []string
			for _, h := range hunks {
				for _, hl := range h.lines {
					if hl.prefix == '+' {
						addLines = append(addLines, hl.text)
					}
				}
			}
			ops = append(ops, filePatchOp{kind: patchOpAdd, relPath: newPath, addLines: addLines})
		case newPath == "/dev/null" && oldPath != "/dev/null":
			ops = append(ops, filePatchOp{kind: patchOpDelete, relPath: oldPath, hunks: hunks, verifyDelete: true})
		default:
			ops = append(ops, filePatchOp{kind: patchOpUpdate, relPath: newPath, hunks: hunks})
		}
	}
	return ops, nil
}

func matchesDeletePreimage(original string, hunks []patchHunk) bool {
	remaining := strings.ReplaceAll(original, "\r\n", "\n")
	for _, h := range hunks {
		for _, line := range h.lines {
			if line.prefix != '-' || remaining == "" {
				return false
			}
			text, rest, _ := strings.Cut(remaining, "\n")
			if text != line.text {
				return false
			}
			remaining = rest
		}
	}
	return remaining == ""
}

func cleanDiffPath(s string) string {
	s = strings.TrimSpace(s)
	if idx := strings.IndexByte(s, '\t'); idx >= 0 {
		s = s[:idx]
	}
	s = strings.TrimPrefix(s, "a/")
	s = strings.TrimPrefix(s, "b/")
	return s
}

func applyHunks(original string, hunks []patchHunk) (string, error) {
	if len(hunks) == 0 {
		return original, nil
	}
	hasTrailingNewline := strings.HasSuffix(original, "\n")
	rawLines := strings.Split(strings.TrimSuffix(original, "\n"), "\n")
	if original == "" {
		rawLines = nil
	}

	searchStart := 0
	for hi, h := range hunks {
		var oldBlock []string
		var newBlock []string
		for _, hl := range h.lines {
			switch hl.prefix {
			case ' ':
				oldBlock = append(oldBlock, hl.text)
				newBlock = append(newBlock, hl.text)
			case '-':
				oldBlock = append(oldBlock, hl.text)
			case '+':
				newBlock = append(newBlock, hl.text)
			}
		}

		if len(oldBlock) == 0 {
			updated := make([]string, 0, len(rawLines)+len(newBlock))
			updated = append(updated, rawLines[:searchStart]...)
			updated = append(updated, newBlock...)
			updated = append(updated, rawLines[searchStart:]...)
			rawLines = updated
			searchStart += len(newBlock)
			continue
		}

		idx := findLineSequence(rawLines, oldBlock, searchStart)
		if idx < 0 {
			idx = findLineSequence(rawLines, oldBlock, 0)
		}
		if idx < 0 {
			return "", fmt.Errorf("hunk %d did not match file content", hi+1)
		}
		updated := make([]string, 0, len(rawLines)-len(oldBlock)+len(newBlock))
		updated = append(updated, rawLines[:idx]...)
		updated = append(updated, newBlock...)
		updated = append(updated, rawLines[idx+len(oldBlock):]...)
		rawLines = updated
		searchStart = idx + len(newBlock)
	}

	result := strings.Join(rawLines, "\n")
	if hasTrailingNewline || len(rawLines) > 0 {
		result += "\n"
	}
	return result, nil
}

func findLineSequence(haystack, needle []string, start int) int {
	if len(needle) == 0 || len(needle) > len(haystack) {
		return -1
	}
	if start < 0 {
		start = 0
	}
	for i := start; i <= len(haystack)-len(needle); i++ {
		match := true
		for j := range needle {
			if haystack[i+j] != needle[j] {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}
