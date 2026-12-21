package hands

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
)

const (
	ModeCloud = "CLOUD"
	ModeLocal = "LOCAL"

	TrashDirName   = ".lyon-trash"
	GitMetaLockKey = "__git_meta__"

	CodeENOENT           = "ENOENT"
	CodeEACCES           = "EACCES"
	CodeETAGConflict     = "ETAG_CONFLICT"
	CodeTimeout          = "TIMEOUT"
	CodeAborted          = "ABORTED"
	CodeNotFound         = "NOT_FOUND"
	CodeReadOnly         = "READ_ONLY"
	CodeLocalUnsupported = "LOCAL_UNSUPPORTED"
	CodeNotGitRepo       = "NOT_GIT_REPO"
	CodeStaleEpoch       = "STALE_EPOCH"
	CodeInvalidArg       = "INVALID_ARG"
	CodeInternal         = "INTERNAL"
)

// HandsError carries a structured handsv1 ErrorFrame code.
type HandsError struct {
	Code    string
	Message string
	Err     error
}

func (e *HandsError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s: %s: %v", e.Code, e.Message, e.Err)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

func (e *HandsError) Unwrap() error { return e.Err }

func newHandsError(code, msg string, err error) *HandsError {
	return &HandsError{Code: code, Message: msg, Err: err}
}

func toErrorFrame(err error) *handsv1.ErrorFrame {
	if err == nil {
		return nil
	}
	var he *HandsError
	if errors.As(err, &he) {
		msg := he.Message
		if msg == "" && he.Err != nil {
			msg = he.Err.Error()
		}
		return &handsv1.ErrorFrame{Code: he.Code, Message: msg}
	}
	if errors.Is(err, os.ErrNotExist) {
		return &handsv1.ErrorFrame{Code: CodeENOENT, Message: err.Error()}
	}
	if errors.Is(err, os.ErrPermission) {
		return &handsv1.ErrorFrame{Code: CodeEACCES, Message: err.Error()}
	}
	return &handsv1.ErrorFrame{Code: CodeInternal, Message: err.Error()}
}

// NormalizeMode normalizes mode strings into ModeCloud or ModeLocal.
func NormalizeMode(mode string) string {
	if strings.EqualFold(strings.TrimSpace(mode), ModeCloud) {
		return ModeCloud
	}
	return ModeLocal
}

// WorktreeBaseDir returns the worktree parent directory name for the given mode.
func WorktreeBaseDir(mode string) string {
	if NormalizeMode(mode) == ModeCloud {
		return ".worktrees"
	}
	return ".lyon-worktrees"
}

// ValidateWorktreeID ensures a worktree ID is a safe single path segment.
func ValidateWorktreeID(id string) error {
	if id == "" || id == "." || id == ".." {
		return newHandsError(CodeInvalidArg, "invalid worktree_id", nil)
	}
	if len(id) > 128 {
		return newHandsError(CodeInvalidArg, "worktree_id too long", nil)
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		ok := (c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.'
		if !ok {
			return newHandsError(CodeInvalidArg, fmt.Sprintf("invalid character in worktree_id: %q", id), nil)
		}
	}
	if strings.Contains(id, "..") {
		return newHandsError(CodeInvalidArg, "worktree_id must not contain '..'", nil)
	}
	return nil
}

// openScope opens a Go 1.24 os.Root jail for either the workspace root or a specific worktree.
// Without worktreeID, it opens os.OpenRoot(rootDir).
// With worktreeID, it opens <rootDir>/.worktrees/<id> (CLOUD) or <rootDir>/.lyon-worktrees/<id> (LOCAL)
// via the parent os.Root so path traversal and symlink escapes are blocked at the kernel level.
func openScope(rootDir, mode, worktreeID string) (*os.Root, string, error) {
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, "", newHandsError(CodeInternal, "resolve root directory", err)
	}
	parentRoot, err := os.OpenRoot(absRoot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, "", newHandsError(CodeENOENT, "workspace root not found", err)
		}
		return nil, "", newHandsError(CodeEACCES, "open workspace root", err)
	}
	if worktreeID == "" {
		return parentRoot, absRoot, nil
	}
	defer parentRoot.Close()

	if err := ValidateWorktreeID(worktreeID); err != nil {
		return nil, "", err
	}
	subRel := path.Join(WorktreeBaseDir(mode), worktreeID)
	wtRoot, err := parentRoot.OpenRoot(subRel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, "", newHandsError(CodeENOENT, fmt.Sprintf("worktree %q not found", worktreeID), err)
		}
		return nil, "", newHandsError(CodeEACCES, fmt.Sprintf("open worktree %q", worktreeID), err)
	}
	return wtRoot, filepath.Join(absRoot, filepath.FromSlash(subRel)), nil
}

// CleanRelPath validates and normalizes a workspace-relative slash path.
// Rejects absolute paths, NUL bytes, and parent directory traversals (../).
func CleanRelPath(rel string, allowDot bool) (string, error) {
	if strings.ContainsRune(rel, 0) {
		return "", newHandsError(CodeEACCES, "path contains NUL byte", nil)
	}
	if rel == "" {
		if allowDot {
			return ".", nil
		}
		return "", newHandsError(CodeInvalidArg, "rel_path is required", nil)
	}
	if strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, "\\") || filepath.IsAbs(rel) {
		return "", newHandsError(CodeEACCES, fmt.Sprintf("absolute path rejected: %q", rel), nil)
	}
	slash := strings.ReplaceAll(rel, "\\", "/")
	for _, part := range strings.Split(slash, "/") {
		if part == ".." {
			return "", newHandsError(CodeEACCES, fmt.Sprintf("path traversal rejected: %q", rel), nil)
		}
	}
	cleaned := path.Clean(slash)
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", newHandsError(CodeEACCES, fmt.Sprintf("path escapes root: %q", rel), nil)
	}
	if cleaned == "." {
		if allowDot {
			return ".", nil
		}
		return "", newHandsError(CodeInvalidArg, "path must refer to a file or subdirectory", nil)
	}
	return cleaned, nil
}

// IsReadOnlyMutating reports whether a HostFrame with ReadOnly=true attempts a mutating operation.
func IsReadOnlyMutating(frame *handsv1.HostFrame) bool {
	if frame == nil || !frame.ReadOnly {
		return false
	}
	if frame.Fs != nil {
		switch frame.Fs.Op {
		case handsv1.FsOpWrite, handsv1.FsOpPatch, handsv1.FsOpDelete:
			return true
		}
	}
	if frame.Exec != nil {
		return true
	}
	if frame.Worktree != nil {
		switch frame.Worktree.Op {
		case handsv1.WorktreeOpCreate, handsv1.WorktreeOpApplyPatch, handsv1.WorktreeOpRemove:
			return true
		}
	}
	if frame.Snapshot != nil && frame.Snapshot.Op == handsv1.SnapshotOpRestore {
		return true
	}
	if frame.UploadGrant != nil && strings.EqualFold(frame.UploadGrant.Method, "GET") {
		return true
	}
	if frame.WorkspacePkg != nil {
		switch frame.WorkspacePkg.Op {
		case handsv1.WorkspacePkgOpInstall, handsv1.WorkspacePkgOpUninstall:
			return true
		}
	}
	return false
}

// ComputeETag computes a lowercase hex SHA-256 digest of content.
func ComputeETag(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// FileMutationQueue serializes concurrent mutations on the same canonical path or "__git_meta__"
// while allowing mutations on distinct files to execute in parallel.
type FileMutationQueue struct {
	mu    sync.Mutex
	locks map[string]*refMutex
}

type refMutex struct {
	mu   sync.Mutex
	refs int
}

func NewFileMutationQueue() *FileMutationQueue {
	return &FileMutationQueue{
		locks: make(map[string]*refMutex),
	}
}

func (q *FileMutationQueue) Lock(key string) func() {
	q.mu.Lock()
	rm, ok := q.locks[key]
	if !ok {
		rm = &refMutex{}
		q.locks[key] = rm
	}
	rm.refs++
	q.mu.Unlock()

	rm.mu.Lock()
	return func() {
		rm.mu.Unlock()
		q.mu.Lock()
		rm.refs--
		if rm.refs == 0 {
			delete(q.locks, key)
		}
		q.mu.Unlock()
	}
}

// LockMulti acquires locks for all unique keys in sorted order to avoid deadlocks.
func (q *FileMutationQueue) LockMulti(keys []string) func() {
	if len(keys) == 0 {
		return func() {}
	}
	unique := make([]string, 0, len(keys))
	seen := make(map[string]struct{}, len(keys))
	for _, k := range keys {
		if _, ok := seen[k]; !ok {
			seen[k] = struct{}{}
			unique = append(unique, k)
		}
	}
	sort.Strings(unique)
	unlocks := make([]func(), 0, len(unique))
	for _, k := range unique {
		unlocks = append(unlocks, q.Lock(k))
	}
	return func() {
		for i := len(unlocks) - 1; i >= 0; i-- {
			unlocks[i]()
		}
	}
}

// AgentViewTracker tracks per-(thread_id, scope, rel_path) ETags seen during READ
// to enforce refuse_unread_changes on WRITE and PATCH operations.
type AgentViewTracker struct {
	mu    sync.RWMutex
	views map[string]string
}

func NewAgentViewTracker() *AgentViewTracker {
	return &AgentViewTracker{
		views: make(map[string]string),
	}
}

func viewKey(threadID, worktreeID, relPath string) string {
	return threadID + "\x00" + worktreeID + "\x00" + relPath
}

func (t *AgentViewTracker) RecordRead(threadID, worktreeID, relPath, etag string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.views[viewKey(threadID, worktreeID, relPath)] = etag
}

func (t *AgentViewTracker) LastRead(threadID, worktreeID, relPath string) (string, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	v, ok := t.views[viewKey(threadID, worktreeID, relPath)]
	return v, ok
}

// VerifyWrite enforces ExpectedETag and RefuseUnread preconditions.
func (t *AgentViewTracker) VerifyWrite(threadID, worktreeID, relPath, expectedETag, currentETag string, exists, refuseUnread bool) error {
	if expectedETag != "" && (!exists || currentETag != expectedETag) {
		return newHandsError(CodeETAGConflict, fmt.Sprintf("etag mismatch for %q: expected %q, current %q", relPath, expectedETag, currentETag), nil)
	}
	if refuseUnread && exists {
		seen, ok := t.LastRead(threadID, worktreeID, relPath)
		if !ok || seen != currentETag {
			return newHandsError(CodeETAGConflict, fmt.Sprintf("refusing unread or stale modification to %q", relPath), nil)
		}
	}
	return nil
}

func mapRootErr(relPath string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return newHandsError(CodeENOENT, fmt.Sprintf("path %q not found", relPath), err)
	}
	if errors.Is(err, os.ErrPermission) || strings.Contains(strings.ToLower(err.Error()), "escapes from parent") || strings.Contains(strings.ToLower(err.Error()), "invalid") {
		return newHandsError(CodeEACCES, fmt.Sprintf("access denied for %q: %v", relPath, err), err)
	}
	return newHandsError(CodeEACCES, fmt.Sprintf("root operation failed for %q: %v", relPath, err), err)
}

func rootMkdirAll(r *os.Root, relDir string, perm os.FileMode) error {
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
			cur = cur + "/" + p
		}
		info, err := r.Lstat(cur)
		if err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				return newHandsError(CodeEACCES, fmt.Sprintf("refusing symlink directory component %q", cur), nil)
			}
			if !info.IsDir() {
				return newHandsError(CodeInvalidArg, fmt.Sprintf("%q exists and is not a directory", cur), nil)
			}
			continue
		}
		if !errors.Is(err, os.ErrNotExist) {
			return mapRootErr(cur, err)
		}
		if err := r.Mkdir(cur, perm); err != nil && !errors.Is(err, os.ErrExist) {
			return mapRootErr(cur, err)
		}
	}
	return nil
}

func rootReadFile(r *os.Root, relPath string) ([]byte, os.FileMode, error) {
	f, err := r.Open(relPath)
	if err != nil {
		return nil, 0, mapRootErr(relPath, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, 0, mapRootErr(relPath, err)
	}
	if info.IsDir() {
		return nil, 0, newHandsError(CodeInvalidArg, fmt.Sprintf("%q is a directory", relPath), nil)
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, 0, newHandsError(CodeInternal, fmt.Sprintf("read %q", relPath), err)
	}
	return data, info.Mode().Perm(), nil
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// rootAtomicWrite writes data to relPath atomically inside the os.Root jail using
// a temp file created in the confined parentRoot and kernel renameat on the directory fd.
func rootAtomicWrite(r *os.Root, relPath string, data []byte, perm os.FileMode) error {
	if perm == 0 {
		perm = 0o644
	}
	parentDir := path.Dir(relPath)
	baseName := path.Base(relPath)

	if err := rootMkdirAll(r, parentDir, 0o755); err != nil {
		return err
	}

	var parentRoot *os.Root
	var err error
	if parentDir == "." {
		parentRoot = r
	} else {
		parentRoot, err = r.OpenRoot(parentDir)
		if err != nil {
			return mapRootErr(parentDir, err)
		}
		defer parentRoot.Close()
	}

	// Refuse overwriting a symlink directly to prevent unexpected link replacement.
	if info, lerr := parentRoot.Lstat(baseName); lerr == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return newHandsError(CodeEACCES, fmt.Sprintf("refusing to write through symlink %q", relPath), nil)
		}
		if info.IsDir() {
			return newHandsError(CodeInvalidArg, fmt.Sprintf("%q is a directory", relPath), nil)
		}
	} else if !errors.Is(lerr, os.ErrNotExist) {
		return mapRootErr(relPath, lerr)
	}

	tmpName := fmt.Sprintf(".lyon-tmp-%s", randomHex(8))
	f, err := parentRoot.OpenFile(tmpName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
	if err != nil {
		return mapRootErr(relPath, err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = parentRoot.Remove(tmpName)
		return newHandsError(CodeInternal, fmt.Sprintf("write temp file for %q", relPath), err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = parentRoot.Remove(tmpName)
		return newHandsError(CodeInternal, fmt.Sprintf("sync temp file for %q", relPath), err)
	}
	if err := f.Close(); err != nil {
		_ = parentRoot.Remove(tmpName)
		return newHandsError(CodeInternal, fmt.Sprintf("close temp file for %q", relPath), err)
	}

	dirFile, err := parentRoot.Open(".")
	if err != nil {
		_ = parentRoot.Remove(tmpName)
		return mapRootErr(parentDir, err)
	}
	defer dirFile.Close()

	if err := renameInRoot(parentRoot, dirFile, tmpName, parentRoot, dirFile, baseName); err != nil {
		_ = parentRoot.Remove(tmpName)
		return newHandsError(CodeInternal, fmt.Sprintf("atomic rename %q", relPath), err)
	}
	return nil
}

// SoftDelete moves relPath into .lyon-trash/<timestamp>-<escaped> inside the os.Root jail.
func SoftDelete(r *os.Root, relPath string) (string, error) {
	cleaned, err := CleanRelPath(relPath, false)
	if err != nil {
		return "", err
	}
	if cleaned == TrashDirName || strings.HasPrefix(cleaned, TrashDirName+"/") ||
		cleaned == ".git" || strings.HasPrefix(cleaned, ".git/") {
		return "", newHandsError(CodeEACCES, fmt.Sprintf("cannot delete protected path %q", cleaned), nil)
	}

	if _, err := r.Lstat(cleaned); err != nil {
		return "", mapRootErr(cleaned, err)
	}

	if err := rootMkdirAll(r, TrashDirName, 0o755); err != nil {
		return "", err
	}

	parentDir := path.Dir(cleaned)
	baseName := path.Base(cleaned)

	var srcRoot *os.Root
	if parentDir == "." {
		srcRoot = r
	} else {
		srcRoot, err = r.OpenRoot(parentDir)
		if err != nil {
			return "", mapRootErr(parentDir, err)
		}
		defer srcRoot.Close()
	}

	trashRoot, err := r.OpenRoot(TrashDirName)
	if err != nil {
		return "", mapRootErr(TrashDirName, err)
	}
	defer trashRoot.Close()

	srcDirFile, err := srcRoot.Open(".")
	if err != nil {
		return "", mapRootErr(parentDir, err)
	}
	defer srcDirFile.Close()

	trashDirFile, err := trashRoot.Open(".")
	if err != nil {
		return "", mapRootErr(TrashDirName, err)
	}
	defer trashDirFile.Close()

	escaped := strings.ReplaceAll(cleaned, "/", "__")
	trashName := fmt.Sprintf("%d-%s-%s", time.Now().UTC().UnixNano(), randomHex(4), escaped)
	if err := renameInRoot(srcRoot, srcDirFile, baseName, trashRoot, trashDirFile, trashName); err != nil {
		return "", newHandsError(CodeInternal, fmt.Sprintf("soft-delete %q", cleaned), err)
	}
	return path.Join(TrashDirName, trashName), nil
}
