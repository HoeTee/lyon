package middleware

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/king-ly01/lyon-core/internal/seams"
	"github.com/king-ly01/lyon-core/pkg/redact"
)

const (
	// DefaultMaxInlineBytes is the default SpillPolicy inline cap (64 KiB).
	DefaultMaxInlineBytes = 64 * 1024

	// DefaultSpillPreviewHeadBytes is the default head preview cap (12 KiB) for spilled tool outputs.
	DefaultSpillPreviewHeadBytes = 12 * 1024

	// DefaultSpillPreviewTailBytes is the default tail preview cap (4 KiB) for spilled tool outputs.
	DefaultSpillPreviewTailBytes = 4 * 1024

	// GitMetaLockKey is the virtual mutex key used by FileMutationQueue for git/worktree operations.
	GitMetaLockKey = "__git_meta__"

	// DefaultToolBulkheadLimit is the default max concurrent invocations per plugin/tool key.
	DefaultToolBulkheadLimit = 8
)

// ErrStepOutcomeUnknown indicates a non-idempotent tool call lost connectivity or timed out
// after dispatch, so its side effect cannot be confirmed without reconciliation.
var ErrStepOutcomeUnknown = errors.New("tool step outcome unknown")

// ToolReq carries full execution context for a tool invocation through the tool onion chain.
type ToolReq struct {
	UserID        string
	SessionID     string
	ThreadID      string
	TurnID        string
	RunID         string
	StepID        string
	ParentStepID  string
	CallSeq       int
	ThreadKind    string
	ExecutionKind string
	PolicyProfile string
	WorkspaceID   string
	ToolName      string
	Idempotent    bool
	ArgsJSON      json.RawMessage
	LeaseGuard    *seams.LeaseGuard
	Serial        int64
}

// ToolResp is the normalized result of a tool invocation.
type ToolResp struct {
	Output     string
	Data       json.RawMessage
	ArtifactID string
	Truncated  bool
	IsError    bool
	ErrorCode  string
}

// ToolHandler executes a single tool request.
type ToolHandler func(ctx context.Context, req *ToolReq) (*ToolResp, error)

// ToolMiddleware wraps a ToolHandler in an onion chain.
type ToolMiddleware func(next ToolHandler) ToolHandler

// ChainTool composes middlewares so mws[0] is outermost and mws[len-1] wraps final.
func ChainTool(final ToolHandler, mws ...ToolMiddleware) ToolHandler {
	h := final
	for i := len(mws) - 1; i >= 0; i-- {
		if mws[i] != nil {
			h = mws[i](h)
		}
	}
	return h
}

// PolicyAndHitl enforces policy decisions and HITL parking.
// Background SWARM_WORKER threads are strictly Fail-Closed on ASK decisions.
func PolicyAndHitl(
	policy seams.PolicyAndApproval,
	onPark func(ctx context.Context, req *ToolReq, decision seams.PolicyDecision) error,
) ToolMiddleware {
	return func(next ToolHandler) ToolHandler {
		return func(ctx context.Context, req *ToolReq) (*ToolResp, error) {
			if policy == nil || req == nil {
				return next(ctx, req)
			}

			decision, err := policy.Evaluate(ctx, seams.PolicyEvalReq{
				UserID:        req.UserID,
				SessionID:     req.SessionID,
				ThreadID:      req.ThreadID,
				ThreadKind:    req.ThreadKind,
				ExecutionKind: req.ExecutionKind,
				PolicyProfile: req.PolicyProfile,
				ToolName:      req.ToolName,
				ArgsJSON:      req.ArgsJSON,
			})
			if err != nil {
				return nil, err
			}

			switch decision {
			case seams.PolicyAllow:
				return next(ctx, req)
			case seams.PolicyDeny:
				return &ToolResp{
					IsError:   true,
					ErrorCode: "POLICY_DENIED",
					Output:    "POLICY_DENIED: tool execution denied by policy",
				}, nil
			case seams.PolicyFailClosedWorker:
				return &ToolResp{
					IsError:   true,
					ErrorCode: "POLICY_REQUIRES_USER_APPROVAL",
					Output:    "POLICY_REQUIRES_USER_APPROVAL: swarm worker cannot request approval directly; report blocker to parent bot",
				}, nil
			case seams.PolicyAsk:
				if req.ThreadKind == "SWARM_WORKER" {
					return &ToolResp{
						IsError:   true,
						ErrorCode: "POLICY_REQUIRES_USER_APPROVAL",
						Output:    "POLICY_REQUIRES_USER_APPROVAL: swarm worker cannot request approval directly; report blocker to parent bot",
					}, nil
				}
				if onPark != nil {
					if err := onPark(ctx, req, decision); err != nil {
						return nil, err
					}
				}
				return nil, seams.ErrParked
			default:
				return &ToolResp{
					IsError:   true,
					ErrorCode: "POLICY_DENIED",
					Output:    fmt.Sprintf("POLICY_DENIED: unrecognized policy decision %q", decision),
				}, nil
			}
		}
	}
}

// RequiredFields specifies the required top-level JSON object fields for a tool.
type RequiredFields struct {
	Required []string
}

// DefaultToolSchemas returns basic required-field schemas for the 16 built-in tools.
func DefaultToolSchemas() map[string]RequiredFields {
	return map[string]RequiredFields{
		"fs_read":        {Required: []string{"path"}},
		"fs_tree":        {},
		"fs_search":      {Required: []string{"query"}},
		"fs_write":       {Required: []string{"path", "content"}},
		"apply_patch":    {Required: []string{"patch"}},
		"exec":           {Required: []string{"command"}},
		"web_search":     {Required: []string{"query"}},
		"web_fetch":      {Required: []string{"url"}},
		"tools_search":   {Required: []string{"query"}},
		"tools_describe": {Required: []string{"name"}},
		"codemode_exec":  {Required: []string{"script"}},
		"ask_question":   {Required: []string{"question"}},
		"swarm_spawn":    {Required: []string{"tasks"}},
		"swarm_wait":     {Required: []string{"job_id"}},
		"swarm_cancel":   {Required: []string{"job_id"}},
		"bot_dispatch":   {Required: []string{"action"}},
	}
}

// JsonSchemaValidate verifies ArgsJSON is a valid JSON object and contains all required fields.
func JsonSchemaValidate(schemas map[string]RequiredFields) ToolMiddleware {
	return func(next ToolHandler) ToolHandler {
		return func(ctx context.Context, req *ToolReq) (*ToolResp, error) {
			if req == nil {
				return next(ctx, req)
			}

			trimmed := bytes.TrimSpace(req.ArgsJSON)
			var obj map[string]json.RawMessage
			if len(trimmed) == 0 {
				obj = map[string]json.RawMessage{}
			} else {
				if err := json.Unmarshal(trimmed, &obj); err != nil || obj == nil {
					return &ToolResp{
						IsError:   true,
						ErrorCode: "INVALID_ARGS",
						Output:    "INVALID_ARGS: arguments must be a valid JSON object",
					}, nil
				}
			}

			if schema, ok := schemas[req.ToolName]; ok {
				for _, field := range schema.Required {
					val, exists := obj[field]
					if !exists {
						return &ToolResp{
							IsError:   true,
							ErrorCode: "INVALID_ARGS",
							Output:    fmt.Sprintf("INVALID_ARGS: missing required field %q for tool %s", field, req.ToolName),
						}, nil
					}
					vtrim := bytes.TrimSpace(val)
					if len(vtrim) == 0 || bytes.Equal(vtrim, []byte("null")) {
						return &ToolResp{
							IsError:   true,
							ErrorCode: "INVALID_ARGS",
							Output:    fmt.Sprintf("INVALID_ARGS: field %q cannot be null for tool %s", field, req.ToolName),
						}, nil
					}
				}
			}

			return next(ctx, req)
		}
	}
}

// EffectSandwich performs a short pre-call TX to record tool_steps(PENDING) and a short post-call
// TX to record COMPLETED/FAILED/UNKNOWN. If the step is already COMPLETED with the same args digest,
// it short-circuits and returns the cached result without re-executing the tool.
func EffectSandwich(repo seams.Repository) ToolMiddleware {
	return func(next ToolHandler) ToolHandler {
		return func(ctx context.Context, req *ToolReq) (*ToolResp, error) {
			if repo == nil || req == nil || req.StepID == "" {
				return next(ctx, req)
			}

			argsDigest := CanonicalArgsDigest(req.ArgsJSON)

			// Short TX #1: check existing journal/step or persist PENDING.
			existing, err := repo.GetToolStep(ctx, req.StepID)
			if err != nil && !errors.Is(err, seams.ErrNotFound) {
				return nil, err
			}

			var step seams.ToolStep
			if existing != nil {
				if existing.Status == "COMPLETED" {
					if existing.ArgsDigest != argsDigest {
						return nil, fmt.Errorf("effect sandwich: step %s args digest mismatch (stored=%s got=%s)", req.StepID, existing.ArgsDigest, argsDigest)
					}
					return &ToolResp{
						Output:     existing.ResultSummary,
						Data:       existing.ResultJSON,
						ArtifactID: existing.ArtifactID,
					}, nil
				}
				if existing.Status == "UNKNOWN" && !req.Idempotent {
					return &ToolResp{
						IsError:   true,
						ErrorCode: "STEP_UNKNOWN",
						Output:    "STEP_UNKNOWN: previous execution outcome unknown; reconciliation required before retry",
					}, nil
				}
				step = *existing
				step.RunID = req.RunID
				step.Status = "PENDING"
				step.ArgsDigest = argsDigest
				step.UpdatedAt = time.Now().UTC()
				if err := repo.UpdateToolStep(ctx, req.LeaseGuard, step); err != nil {
					return nil, err
				}
			} else {
				step = seams.ToolStep{
					StepID:       req.StepID,
					UserID:       req.UserID,
					ThreadID:     req.ThreadID,
					TurnID:       req.TurnID,
					RunID:        req.RunID,
					ParentStepID: req.ParentStepID,
					CallSeq:      req.CallSeq,
					ToolName:     req.ToolName,
					Idempotent:   req.Idempotent,
					Status:       "PENDING",
					ArgsDigest:   argsDigest,
					WorkspaceID:  req.WorkspaceID,
					UpdatedAt:    time.Now().UTC(),
				}
				if err := repo.CreateToolStep(ctx, req.LeaseGuard, step); err != nil {
					return nil, err
				}
			}

			// Execute side effect completely OUTSIDE any DB transaction.
			resp, callErr := next(ctx, req)

			// Parked turns remain PENDING until user/swarm resumes them.
			if errors.Is(callErr, seams.ErrParked) {
				return resp, callErr
			}

			// Short TX #2: persist terminal status (COMPLETED / FAILED / UNKNOWN).
			switch {
			case callErr != nil:
				if isUnknownOutcome(callErr, req.Idempotent) {
					step.Status = "UNKNOWN"
				} else {
					step.Status = "FAILED"
				}
			case resp != nil && resp.IsError:
				step.Status = "FAILED"
			default:
				step.Status = "COMPLETED"
			}

			if resp != nil {
				step.ArtifactID = resp.ArtifactID
				step.ResultSummary = resp.Output
				step.ResultJSON = resp.Data
			}
			if callErr != nil && step.ResultSummary == "" {
				step.ResultSummary = callErr.Error()
			}
			step.UpdatedAt = time.Now().UTC()

			if uErr := repo.UpdateToolStep(ctx, req.LeaseGuard, step); uErr != nil {
				if errors.Is(uErr, seams.ErrFenced) {
					return nil, uErr
				}
				if callErr == nil {
					return resp, uErr
				}
			}

			return resp, callErr
		}
	}
}

func isUnknownOutcome(err error, idempotent bool) bool {
	if idempotent || err == nil {
		return false
	}
	if errors.Is(err, seams.ErrWorkspaceOfflinePreDispatch) {
		return false
	}
	return errors.Is(err, ErrStepOutcomeUnknown) ||
		errors.Is(err, seams.ErrWorkspaceOffline) ||
		errors.Is(err, context.DeadlineExceeded)
}

// FileMutationQueue serializes concurrent mutations to the same canonical file path
// or the "__git_meta__" virtual lock while allowing distinct paths to execute concurrently.
type FileMutationQueue struct {
	mu    sync.Mutex
	locks map[string]*refLock
}

type refLock struct {
	ch   chan struct{}
	refs int
}

// NewFileMutationQueue creates a new per-canonical-path mutation lock manager.
func NewFileMutationQueue() *FileMutationQueue {
	return &FileMutationQueue{
		locks: make(map[string]*refLock),
	}
}

// Acquire locks all provided keys in sorted deterministic order (preventing AB-BA deadlocks)
// and returns a release function. Honors context cancellation while waiting.
func (q *FileMutationQueue) Acquire(ctx context.Context, keys ...string) (func(), error) {
	if len(keys) == 0 {
		return func() {}, nil
	}

	// Deduplicate and sort keys.
	uniq := make([]string, 0, len(keys))
	seen := make(map[string]struct{}, len(keys))
	for _, k := range keys {
		if k == "" {
			continue
		}
		if _, ok := seen[k]; !ok {
			seen[k] = struct{}{}
			uniq = append(uniq, k)
		}
	}
	if len(uniq) == 0 {
		return func() {}, nil
	}
	sort.Strings(uniq)

	acquired := make([]string, 0, len(uniq))
	for _, k := range uniq {
		rl := q.getOrCreate(k)
		select {
		case rl.ch <- struct{}{}:
			acquired = append(acquired, k)
		case <-ctx.Done():
			q.dropRef(k)
			for i := len(acquired) - 1; i >= 0; i-- {
				q.unlockKey(acquired[i])
			}
			return nil, ctx.Err()
		}
	}

	var once sync.Once
	return func() {
		once.Do(func() {
			for i := len(acquired) - 1; i >= 0; i-- {
				q.unlockKey(acquired[i])
			}
		})
	}, nil
}

func (q *FileMutationQueue) getOrCreate(key string) *refLock {
	q.mu.Lock()
	defer q.mu.Unlock()
	rl, ok := q.locks[key]
	if !ok {
		rl = &refLock{ch: make(chan struct{}, 1)}
		q.locks[key] = rl
	}
	rl.refs++
	return rl
}

func (q *FileMutationQueue) dropRef(key string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if rl, ok := q.locks[key]; ok {
		rl.refs--
		if rl.refs <= 0 {
			delete(q.locks, key)
		}
	}
}

func (q *FileMutationQueue) unlockKey(key string) {
	q.mu.Lock()
	rl, ok := q.locks[key]
	if !ok {
		q.mu.Unlock()
		return
	}
	<-rl.ch
	rl.refs--
	if rl.refs <= 0 {
		delete(q.locks, key)
	}
	q.mu.Unlock()
}

// Middleware returns a ToolMiddleware backed by this FileMutationQueue.
func (q *FileMutationQueue) Middleware() ToolMiddleware {
	return func(next ToolHandler) ToolHandler {
		return func(ctx context.Context, req *ToolReq) (*ToolResp, error) {
			if req == nil {
				return next(ctx, req)
			}
			keys := extractMutationLockKeys(req)
			if len(keys) == 0 {
				return next(ctx, req)
			}
			release, err := q.Acquire(ctx, keys...)
			if err != nil {
				return nil, err
			}
			defer release()
			return next(ctx, req)
		}
	}
}

func extractMutationLockKeys(req *ToolReq) []string {
	prefix := ""
	if req.WorkspaceID != "" {
		prefix = req.WorkspaceID + ":"
	}

	var raw map[string]json.RawMessage
	if len(bytes.TrimSpace(req.ArgsJSON)) > 0 {
		_ = json.Unmarshal(req.ArgsJSON, &raw)
	}

	var keys []string
	addPath := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		clean := filepath.Clean(p)
		if clean == ".git" || strings.HasPrefix(clean, ".git/") || strings.Contains(clean, "/.git/") || strings.HasSuffix(clean, "/.git") {
			keys = append(keys, prefix+GitMetaLockKey)
			return
		}
		keys = append(keys, prefix+clean)
	}

	// Explicit virtual lock key support.
	if raw != nil {
		if v, ok := raw["lock_key"]; ok {
			var lk string
			if json.Unmarshal(v, &lk) == nil && lk != "" {
				keys = append(keys, prefix+lk)
			}
		}
		if v, ok := raw["git_meta"]; ok {
			var isGit bool
			if json.Unmarshal(v, &isGit) == nil && isGit {
				keys = append(keys, prefix+GitMetaLockKey)
			}
		}
	}

	// Git / worktree tools always serialize on __git_meta__.
	if req.ToolName == "git" || strings.HasPrefix(req.ToolName, "git_") || strings.HasPrefix(req.ToolName, "worktree_") {
		keys = append(keys, prefix+GitMetaLockKey)
	}

	// exec commands invoking git serialize on __git_meta__.
	if req.ToolName == "exec" && raw != nil {
		for _, field := range []string{"command", "cmd"} {
			if v, ok := raw[field]; ok {
				var cmdStr string
				if json.Unmarshal(v, &cmdStr) == nil && looksLikeGitCommand(cmdStr) {
					keys = append(keys, prefix+GitMetaLockKey)
				}
			}
		}
	}

	// File-mutating tools lock on canonical target paths.
	if isFileMutationTool(req.ToolName) && raw != nil {
		for _, field := range []string{"path", "file_path", "target_path"} {
			if v, ok := raw[field]; ok {
				var p string
				if json.Unmarshal(v, &p) == nil {
					addPath(p)
				}
			}
		}
		if v, ok := raw["paths"]; ok {
			var ps []string
			if json.Unmarshal(v, &ps) == nil {
				for _, p := range ps {
					addPath(p)
				}
			}
		}
	}

	return keys
}

func isFileMutationTool(name string) bool {
	switch name {
	case "fs_write", "apply_patch", "fs_delete", "fs_move", "fs_rename", "fs_mkdir":
		return true
	default:
		return false
	}
}

func looksLikeGitCommand(cmd string) bool {
	fields := strings.Fields(cmd)
	for _, f := range fields {
		clean := strings.Trim(f, `"'();&|`)
		if clean == "git" || strings.HasSuffix(clean, "/git") || clean == ".git" || strings.Contains(clean, "/.git") {
			return true
		}
	}
	return false
}

// SecretRedaction scrubs secrets and high-entropy credentials from ToolResp.Output and ToolResp.Data.
func SecretRedaction() ToolMiddleware {
	return func(next ToolHandler) ToolHandler {
		return func(ctx context.Context, req *ToolReq) (*ToolResp, error) {
			resp, err := next(ctx, req)
			if resp != nil {
				if len(resp.Data) > 0 {
					data, redactErr := redact.JSON(resp.Data)
					if redactErr != nil {
						slog.WarnContext(ctx, "discarding invalid tool data", "tool_name", req.ToolName, "byte_count", len(resp.Data), "err", redactErr)
						data = nil
					} else if resp.Output == string(resp.Data) {
						resp.Data = data
						resp.Output = string(data)
						return resp, err
					}
					resp.Data = data
				}
				resp.Output = redact.Text(strings.ReplaceAll(resp.Output, "\x00", ""))
			}
			return resp, err
		}
	}
}

// DirectArtifactPutter is an optional fast-path interface an ArtifactStore implementation
// may implement for in-process / direct object uploads without an HTTP round trip.
type DirectArtifactPutter interface {
	PutObject(ctx context.Context, userID, key string, data []byte, contentType string) error
}

// SpillPolicy enforces an inline output size cap (default 64 KiB). When resp.Output exceeds
// maxInlineBytes, it uploads the full redacted output to the ArtifactStore under
// users/{uid}/workspaces/{wid}/spill/{stepID}.log, records the artifact row in repo,
// sets resp.ArtifactID and resp.Truncated = true, and replaces resp.Output with a head+tail preview.
func SpillPolicy(repo seams.Repository, artifacts seams.ArtifactStore, maxInlineBytes int) ToolMiddleware {
	if maxInlineBytes <= 0 {
		maxInlineBytes = DefaultMaxInlineBytes
	}
	return func(next ToolHandler) ToolHandler {
		return func(ctx context.Context, req *ToolReq) (*ToolResp, error) {
			resp, err := next(ctx, req)
			if err != nil || resp == nil {
				return resp, err
			}
			if len(resp.Output) <= maxInlineBytes {
				return resp, nil
			}

			// Defense-in-depth: ensure spilled payload is redacted before leaving process memory.
			redactedFull := redact.Text(resp.Output)
			payload := []byte(redactedFull)

			var userID, wsID, sessionID, stepID string
			if req != nil {
				userID = req.UserID
				wsID = req.WorkspaceID
				sessionID = req.SessionID
				stepID = req.StepID
			}
			if wsID == "" {
				wsID = "default"
			}
			if stepID == "" {
				stepID = uuid.NewString()
			}
			key := fmt.Sprintf("users/%s/workspaces/%s/spill/%s.log", userID, wsID, stepID)

			if artifacts != nil {
				if err := uploadSpillArtifact(ctx, artifacts, userID, key, payload); err != nil {
					return nil, fmt.Errorf("spill policy upload failed: %w", err)
				}
			}

			artifactID := "art_" + uuid.NewString()
			if repo != nil {
				sum := sha256.Sum256(payload)
				art := seams.Artifact{
					ArtifactID:  artifactID,
					UserID:      userID,
					WorkspaceID: req.WorkspaceID,
					SessionID:   sessionID,
					Kind:        "SPILL_LOG",
					Filename:    stepID + ".log",
					MimeType:    "text/plain",
					SizeBytes:   int64(len(payload)),
					ContentSHA:  hex.EncodeToString(sum[:]),
					OSSKey:      key,
					CreatedAt:   time.Now().UTC(),
				}
				if err := repo.CreateArtifact(ctx, art); err != nil {
					return nil, fmt.Errorf("spill policy record artifact failed: %w", err)
				}
			}

			resp.ArtifactID = artifactID
			resp.Truncated = true
			resp.Output = buildSpillPreview(redactedFull, artifactID, maxInlineBytes)
			return resp, nil
		}
	}
}

func uploadSpillArtifact(ctx context.Context, artifacts seams.ArtifactStore, userID, key string, payload []byte) error {
	const contentType = "text/plain; charset=utf-8"
	if dp, ok := artifacts.(DirectArtifactPutter); ok {
		return dp.PutObject(ctx, userID, key, payload, contentType)
	}
	putURL, err := artifacts.PresignPut(ctx, userID, key, int64(len(payload)), 5*time.Minute)
	if err != nil {
		return err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPut, putURL, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	httpReq.Header.Set("Content-Type", contentType)
	httpReq.ContentLength = int64(len(payload))
	httpResp, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		return err
	}
	defer httpResp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(httpResp.Body, 4096))
	if httpResp.StatusCode < 200 || httpResp.StatusCode >= 300 {
		return fmt.Errorf("artifact PUT returned HTTP %d", httpResp.StatusCode)
	}
	return nil
}

func buildSpillPreview(full string, artifactID string, maxInlineBytes int) string {
	totalLines := countLines(full)
	marker := fmt.Sprintf(
		"\n... [spilled to artifact_id=%s total_bytes=%d total_lines=%d. Use artifact_read(artifact_id=%q, offset_line=..., limit_lines=...) or query=\"...\" to inspect spilled content.] ...\n",
		artifactID, len(full), totalLines, artifactID,
	)
	if maxInlineBytes <= len(marker) {
		return marker
	}
	budget := maxInlineBytes - len(marker)
	// Keep preview rich yet bounded (default 12 KiB head + 4 KiB tail, always within maxInlineBytes).
	headBytes := DefaultSpillPreviewHeadBytes
	tailBytes := DefaultSpillPreviewTailBytes
	if headBytes+tailBytes > budget {
		headBytes = (budget * 3) / 4
		tailBytes = budget - headBytes
	}
	head := safeUTF8Prefix(full, headBytes)
	tail := safeUTF8Suffix(full, tailBytes)
	return head + marker + tail
}

func countLines(s string) int {
	if len(s) == 0 {
		return 0
	}
	n := strings.Count(s, "\n")
	if s[len(s)-1] != '\n' {
		n++
	}
	return n
}

func safeUTF8Prefix(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) == 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	i := maxBytes
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i]
}

func safeUTF8Suffix(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) == 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	start := len(s) - maxBytes
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[start:]
}

// ToolOtelEvent captures structured telemetry for a tool call.
type ToolOtelEvent struct {
	UserID     string
	SessionID  string
	ThreadID   string
	TurnID     string
	StepID     string
	ToolName   string
	Duration   time.Duration
	ArtifactID string
	Truncated  bool
	IsError    bool
	ErrorCode  string
	Err        error
}

// ToolOtelMiddleware records structured logs, trace timing, and optional metrics hooks.
func ToolOtelMiddleware(logger *slog.Logger, hook func(context.Context, ToolOtelEvent)) ToolMiddleware {
	return func(next ToolHandler) ToolHandler {
		return func(ctx context.Context, req *ToolReq) (*ToolResp, error) {
			start := time.Now()
			resp, err := next(ctx, req)
			dur := time.Since(start)

			evt := ToolOtelEvent{
				Duration: dur,
				Err:      err,
			}
			if req != nil {
				evt.UserID = req.UserID
				evt.SessionID = req.SessionID
				evt.ThreadID = req.ThreadID
				evt.TurnID = req.TurnID
				evt.StepID = req.StepID
				evt.ToolName = req.ToolName
			}
			if resp != nil {
				evt.ArtifactID = resp.ArtifactID
				evt.Truncated = resp.Truncated
				evt.IsError = resp.IsError
				evt.ErrorCode = resp.ErrorCode
			}
			if hook != nil {
				hook(ctx, evt)
			}
			if logger != nil {
				attrs := []any{
					slog.String("user_id", evt.UserID),
					slog.String("session_id", evt.SessionID),
					slog.String("thread_id", evt.ThreadID),
					slog.String("turn_id", evt.TurnID),
					slog.String("step_id", evt.StepID),
					slog.String("tool_name", evt.ToolName),
					slog.Duration("duration", evt.Duration),
					slog.Bool("truncated", evt.Truncated),
					slog.Bool("is_error", evt.IsError),
				}
				if evt.ArtifactID != "" {
					attrs = append(attrs, slog.String("artifact_id", evt.ArtifactID))
				}
				if evt.ErrorCode != "" {
					attrs = append(attrs, slog.String("error_code", evt.ErrorCode))
				}
				if err != nil {
					attrs = append(attrs, slog.String("error", err.Error()))
					logger.WarnContext(ctx, "tool.call.failed", attrs...)
				} else {
					logger.InfoContext(ctx, "tool.call.completed", attrs...)
				}
			}
			return resp, err
		}
	}
}

// CanonicalArgsDigest returns a deterministic SHA-256 hex digest of canonicalized JSON arguments.
func CanonicalArgsDigest(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		sum := sha256.Sum256([]byte("{}"))
		return hex.EncodeToString(sum[:])
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		sum := sha256.Sum256(trimmed)
		return hex.EncodeToString(sum[:])
	}
	canon, err := json.Marshal(v)
	if err != nil {
		sum := sha256.Sum256(trimmed)
		return hex.EncodeToString(sum[:])
	}
	sum := sha256.Sum256(canon)
	return hex.EncodeToString(sum[:])
}

// ToolPluginKey extracts a normalized isolation key (plugin / MCP server name, or builtin tool name)
// from a ToolReq for ToolKeyedCircuitBreaker and ToolBulkhead.
func ToolPluginKey(req *ToolReq) string {
	if req == nil {
		return "default"
	}
	name := strings.TrimSpace(req.ToolName)
	if name == "" {
		return "default"
	}
	if name == "plugin_invoke" && len(bytes.TrimSpace(req.ArgsJSON)) > 0 {
		var a struct {
			Target   string `json:"target"`
			PluginID string `json:"plugin_id"`
		}
		if json.Unmarshal(req.ArgsJSON, &a) == nil {
			if p := strings.TrimSpace(a.PluginID); p != "" {
				return strings.ToLower(p)
			}
			t := strings.TrimPrefix(strings.TrimSpace(a.Target), "mcp.")
			if idx := strings.IndexAny(t, ".:/"); idx > 0 {
				return strings.ToLower(strings.TrimSpace(t[:idx]))
			}
			if t != "" {
				return strings.ToLower(t)
			}
		}
		return "plugin_invoke"
	}
	trimmed := strings.TrimPrefix(name, "mcp.")
	if idx := strings.IndexAny(trimmed, ".:/"); idx > 0 {
		return strings.ToLower(strings.TrimSpace(trimmed[:idx]))
	}
	return strings.ToLower(name)
}

func isBreakerTrippingToolResp(resp *ToolResp) bool {
	if resp == nil || !resp.IsError {
		return false
	}
	switch strings.ToUpper(strings.TrimSpace(resp.ErrorCode)) {
	case "MCP_CALL_ERROR", "PLUGIN_DISPATCH_FAILED", "PLUGIN_OUTPUT_INVALID",
		"MCP_UNAVAILABLE", "WEBSEARCH_ERROR", "WEBFETCH_ERROR", "TIMEOUT", "INTERNAL":
		return true
	default:
		return false
	}
}

// ToolKeyedCircuitBreaker isolates 3-state circuit breakers per plugin/MCP server key
// so a failing external plugin cannot degrade healthy plugins or built-in tools.
type ToolKeyedCircuitBreaker struct {
	mu               sync.Mutex
	failureThreshold int
	cooldown         time.Duration
	keyFn            func(*ToolReq) string
	now              func() time.Time
	breakers         map[string]*CircuitBreaker
}

// NewToolKeyedCircuitBreaker creates a per-plugin/tool circuit breaker registry.
func NewToolKeyedCircuitBreaker(failureThreshold int, cooldown time.Duration, keyFn func(*ToolReq) string) *ToolKeyedCircuitBreaker {
	if failureThreshold <= 0 {
		failureThreshold = 5
	}
	if cooldown <= 0 {
		cooldown = 30 * time.Second
	}
	if keyFn == nil {
		keyFn = ToolPluginKey
	}
	return &ToolKeyedCircuitBreaker{
		failureThreshold: failureThreshold,
		cooldown:         cooldown,
		keyFn:            keyFn,
		now:              time.Now,
		breakers:         make(map[string]*CircuitBreaker),
	}
}

// SetClock overrides the clock used by existing and future per-key breakers.
func (k *ToolKeyedCircuitBreaker) SetClock(now func() time.Time) {
	if now == nil {
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.now = now
	for _, cb := range k.breakers {
		cb.SetClock(now)
	}
}

// Breaker returns (or lazily creates) the CircuitBreaker for key.
func (k *ToolKeyedCircuitBreaker) Breaker(key string) *CircuitBreaker {
	key = strings.ToLower(strings.TrimSpace(key))
	if key == "" {
		key = "default"
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	cb, ok := k.breakers[key]
	if !ok {
		cb = NewCircuitBreaker(k.failureThreshold, k.cooldown)
		if k.now != nil {
			cb.SetClock(k.now)
		}
		k.breakers[key] = cb
	}
	return cb
}

// State returns the effective CircuitState for key (CircuitClosed if unseen).
func (k *ToolKeyedCircuitBreaker) State(key string) CircuitState {
	key = strings.ToLower(strings.TrimSpace(key))
	if key == "" {
		key = "default"
	}
	k.mu.Lock()
	cb, ok := k.breakers[key]
	k.mu.Unlock()
	if !ok {
		return CircuitClosed
	}
	return cb.State()
}

// Middleware wraps a ToolHandler with per-plugin circuit breaking.
func (k *ToolKeyedCircuitBreaker) Middleware() ToolMiddleware {
	return func(next ToolHandler) ToolHandler {
		return func(ctx context.Context, req *ToolReq) (*ToolResp, error) {
			if k == nil || req == nil {
				return next(ctx, req)
			}
			key := k.keyFn(req)
			cb := k.Breaker(key)
			isProbe, err := cb.allow()
			if err != nil {
				return &ToolResp{
					IsError:   true,
					ErrorCode: "CIRCUIT_OPEN",
					Output:    fmt.Sprintf("CIRCUIT_OPEN: tool/plugin %q temporarily tripped due to consecutive failures", key),
				}, nil
			}
			resp, callErr := next(ctx, req)
			if callErr != nil {
				if errors.Is(callErr, seams.ErrParked) || errors.Is(callErr, context.Canceled) {
					if isProbe {
						cb.mu.Lock()
						cb.halfOpenInFlight = false
						cb.mu.Unlock()
					}
					return resp, callErr
				}
				cb.onFailure(isProbe)
				return resp, callErr
			}
			if isBreakerTrippingToolResp(resp) {
				cb.onFailure(isProbe)
				return resp, nil
			}
			cb.onSuccess(isProbe)
			return resp, nil
		}
	}
}

// ToolBulkhead bounds concurrent in-flight tool executions per plugin/server key
// via a semaphore (default 8) to prevent one slow plugin from exhausting worker goroutines.
type ToolBulkhead struct {
	mu            sync.Mutex
	maxConcurrent int
	failFast      bool
	keyFn         func(*ToolReq) string
	sems          map[string]chan struct{}
}

// NewToolBulkhead creates a per-key concurrency bulkhead (default limit 8).
func NewToolBulkhead(maxConcurrent int, keyFn func(*ToolReq) string) *ToolBulkhead {
	if maxConcurrent <= 0 {
		maxConcurrent = DefaultToolBulkheadLimit
	}
	if keyFn == nil {
		keyFn = ToolPluginKey
	}
	return &ToolBulkhead{
		maxConcurrent: maxConcurrent,
		keyFn:         keyFn,
		sems:          make(map[string]chan struct{}),
	}
}

// SetFailFast configures whether saturated bulkhead keys immediately reject instead of waiting for ctx.
func (b *ToolBulkhead) SetFailFast(failFast bool) {
	b.mu.Lock()
	b.failFast = failFast
	b.mu.Unlock()
}

func (b *ToolBulkhead) semFor(key string) (chan struct{}, bool) {
	key = strings.ToLower(strings.TrimSpace(key))
	if key == "" {
		key = "default"
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	sem, ok := b.sems[key]
	if !ok {
		sem = make(chan struct{}, b.maxConcurrent)
		b.sems[key] = sem
	}
	return sem, b.failFast
}

// Middleware wraps a ToolHandler with per-key bounded concurrency.
func (b *ToolBulkhead) Middleware() ToolMiddleware {
	return func(next ToolHandler) ToolHandler {
		return func(ctx context.Context, req *ToolReq) (*ToolResp, error) {
			if b == nil || req == nil {
				return next(ctx, req)
			}
			key := b.keyFn(req)
			sem, failFast := b.semFor(key)
			if failFast {
				select {
				case sem <- struct{}{}:
				default:
					return &ToolResp{
						IsError:   true,
						ErrorCode: "BULKHEAD_REJECTED",
						Output:    fmt.Sprintf("BULKHEAD_REJECTED: concurrency limit (%d) reached for %q", b.maxConcurrent, key),
					}, nil
				}
			} else {
				select {
				case sem <- struct{}{}:
				case <-ctx.Done():
					return &ToolResp{
						IsError:   true,
						ErrorCode: "BULKHEAD_REJECTED",
						Output:    fmt.Sprintf("BULKHEAD_REJECTED: timed out waiting for concurrency slot on %q", key),
					}, ctx.Err()
				}
			}
			defer func() { <-sem }()
			return next(ctx, req)
		}
	}
}
