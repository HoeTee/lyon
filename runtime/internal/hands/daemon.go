package hands

import (
	"bufio"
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
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
)

const (
	SendQueueMaxBytes  = 4 * 1024 * 1024 // 4 MiB backpressure limit
	StepIndexRetention = 24 * time.Hour
	minReconnectDelay  = 250 * time.Millisecond
	maxReconnectDelay  = 30 * time.Second
)

// DaemonConfig configures a ws-daemon instance.
type DaemonConfig struct {
	Mode        string // CLOUD | LOCAL
	RootDir     string
	TunnelAddr  string // gRPC host:port or http(s)://... for HTTP NDJSON fallback
	WorkspaceID string
	PairToken   string
	StateDir    string
	SelfBin     string // Path to ws-daemon binary for spawning `hold` (defaults to os.Executable)
}

// StepRecord is stored in the 24h local step_id index.
type StepRecord struct {
	StepID       string    `json:"step_id"`
	ThreadID     string    `json:"thread_id,omitempty"`
	Status       string    `json:"status"` // COMPLETED | RUNNING | FAILED | CANCELLED
	ExitCode     int32     `json:"exit_code,omitempty"`
	RemoteHandle string    `json:"remote_handle,omitempty"`
	OutputOffset uint64    `json:"output_offset,omitempty"`
	ETag         string    `json:"etag,omitempty"`
	ArtifactID   string    `json:"artifact_id,omitempty"`
	PayloadJSON  []byte    `json:"payload_json,omitempty"`
	CwdState     string    `json:"cwd_state,omitempty"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// StepIndex maintains a 24-hour deduplication & QueryStep index, optionally persisted to JSON.
type StepIndex struct {
	mu        sync.Mutex
	records   map[string]StepRecord
	stateFile string
	retention time.Duration
	now       func() time.Time
}

func NewStepIndex(stateDir string) *StepIndex {
	idx := &StepIndex{
		records:   make(map[string]StepRecord),
		retention: StepIndexRetention,
		now:       func() time.Time { return time.Now().UTC() },
	}
	if stateDir != "" {
		idx.stateFile = filepath.Join(stateDir, "steps.json")
		idx.load()
	}
	return idx
}

func (s *StepIndex) load() {
	if s.stateFile == "" {
		return
	}
	data, err := os.ReadFile(s.stateFile)
	if err != nil {
		return
	}
	var saved map[string]StepRecord
	if err := json.Unmarshal(data, &saved); err != nil {
		return
	}
	cutoff := s.now().Add(-s.retention)
	for k, v := range saved {
		if v.UpdatedAt.After(cutoff) {
			s.records[k] = v
		}
	}
}

func (s *StepIndex) persistLocked() {
	if s.stateFile == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(s.stateFile), 0o700); err != nil {
		return
	}
	data, err := json.Marshal(s.records)
	if err != nil {
		return
	}
	tmp := s.stateFile + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err == nil {
		_ = os.Rename(tmp, s.stateFile)
	}
}

func (s *StepIndex) pruneLocked() {
	cutoff := s.now().Add(-s.retention)
	for k, v := range s.records {
		if !v.UpdatedAt.After(cutoff) {
			delete(s.records, k)
		}
	}
}

func (s *StepIndex) Put(rec StepRecord) {
	if rec.StepID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if rec.UpdatedAt.IsZero() {
		rec.UpdatedAt = s.now()
	}
	s.records[rec.StepID] = rec
	s.pruneLocked()
	s.persistLocked()
}

func (s *StepIndex) Get(stepID string) (StepRecord, bool) {
	if stepID == "" {
		return StepRecord{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked()
	rec, ok := s.records[stepID]
	return rec, ok
}

// --- Priority-0 Preemption SendQueue with 4 MiB Backpressure ---

type queuedFrame struct {
	frame *handsv1.DaemonFrame
	size  int64
}

// SendQueue implements Priority-0 control-frame preemption and 4 MiB backpressure.
type SendQueue struct {
	mu          sync.Mutex
	ctrl        []queuedFrame
	norm        []queuedFrame
	queuedBytes int64
	maxBytes    int64
	closed      bool
	readyCh     chan struct{}
	spaceCh     chan struct{}
}

func NewSendQueue(maxBytes int64) *SendQueue {
	if maxBytes <= 0 {
		maxBytes = SendQueueMaxBytes
	}
	return &SendQueue{
		maxBytes: maxBytes,
		readyCh:  make(chan struct{}),
		spaceCh:  make(chan struct{}),
	}
}

func estimateFrameSize(f *handsv1.DaemonFrame) int64 {
	if f == nil {
		return 64
	}
	var sz int64 = 128
	if f.Result != nil {
		sz += int64(len(f.Result.PayloadJSON))
	}
	if f.Output != nil {
		sz += int64(len(f.Output.Chunk))
	}
	if f.McpCatalog != nil {
		sz += int64(len(f.McpCatalog.ServersJSON))
	}
	if f.Error != nil {
		sz += int64(len(f.Error.Message))
	}
	return sz
}

func (q *SendQueue) Enqueue(ctx context.Context, frame *handsv1.DaemonFrame, priority uint32) error {
	sz := estimateFrameSize(frame)
	for {
		q.mu.Lock()
		if q.closed {
			q.mu.Unlock()
			return io.ErrClosedPipe
		}
		// Priority-0 control frames always preempt and bypass normal backpressure limit.
		if priority == handsv1.PriorityControl {
			q.ctrl = append(q.ctrl, queuedFrame{frame: frame, size: sz})
			q.queuedBytes += sz
			q.signalReadyLocked()
			q.mu.Unlock()
			return nil
		}
		// Priority-1 normal frames obey the 4 MiB backpressure cap.
		if q.queuedBytes+sz <= q.maxBytes || (len(q.norm) == 0 && len(q.ctrl) == 0) {
			q.norm = append(q.norm, queuedFrame{frame: frame, size: sz})
			q.queuedBytes += sz
			q.signalReadyLocked()
			q.mu.Unlock()
			return nil
		}
		waitCh := q.spaceCh
		q.mu.Unlock()

		select {
		case <-waitCh:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (q *SendQueue) Dequeue(ctx context.Context) (*handsv1.DaemonFrame, error) {
	for {
		q.mu.Lock()
		if len(q.ctrl) > 0 {
			item := q.ctrl[0]
			q.ctrl = q.ctrl[1:]
			q.queuedBytes -= item.size
			if q.queuedBytes < 0 {
				q.queuedBytes = 0
			}
			q.signalSpaceLocked()
			q.mu.Unlock()
			return item.frame, nil
		}
		if len(q.norm) > 0 {
			item := q.norm[0]
			q.norm = q.norm[1:]
			q.queuedBytes -= item.size
			if q.queuedBytes < 0 {
				q.queuedBytes = 0
			}
			q.signalSpaceLocked()
			q.mu.Unlock()
			return item.frame, nil
		}
		if q.closed {
			q.mu.Unlock()
			return nil, io.EOF
		}
		waitCh := q.readyCh
		q.mu.Unlock()

		select {
		case <-waitCh:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (q *SendQueue) Close() {
	q.mu.Lock()
	if !q.closed {
		q.closed = true
		q.signalReadyLocked()
		q.signalSpaceLocked()
	}
	q.mu.Unlock()
}

func (q *SendQueue) signalReadyLocked() {
	close(q.readyCh)
	q.readyCh = make(chan struct{})
}

func (q *SendQueue) signalSpaceLocked() {
	close(q.spaceCh)
	q.spaceCh = make(chan struct{})
}

// --- Daemon Core ---

type Daemon struct {
	cfg       DaemonConfig
	mode      string
	rootDir   string
	stateDir  string
	selfBin   string
	mutQueue  *FileMutationQueue
	views     *AgentViewTracker
	approvals *ApprovalLedger
	procs     *ProcessRegistry
	steps     *StepIndex
	mcp       *McpManager

	epochMu     sync.Mutex
	leaseEpochs map[string]int64

	grantMu      sync.Mutex
	uploadGrants map[string]*handsv1.UploadGrant
	grantWaiters map[string]chan *handsv1.UploadGrant

	activeQMu sync.RWMutex
	activeQ   *SendQueue
}

func NewDaemon(cfg DaemonConfig) (*Daemon, error) {
	if cfg.RootDir == "" {
		cfg.RootDir = "."
	}
	absRoot, err := filepath.Abs(cfg.RootDir)
	if err != nil {
		return nil, fmt.Errorf("resolve root dir: %w", err)
	}
	if _, err := os.Stat(absRoot); err != nil {
		return nil, fmt.Errorf("stat root dir %q: %w", absRoot, err)
	}
	mode := NormalizeMode(cfg.Mode)
	stateDir := cfg.StateDir
	if stateDir != "" {
		absState, err := filepath.Abs(stateDir)
		if err == nil {
			stateDir = absState
		}
		_ = os.MkdirAll(stateDir, 0o700)
	}
	return &Daemon{
		cfg:          cfg,
		mode:         mode,
		rootDir:      absRoot,
		stateDir:     stateDir,
		selfBin:      cfg.SelfBin,
		mutQueue:     NewFileMutationQueue(),
		views:        NewAgentViewTracker(),
		approvals:    NewApprovalLedger(),
		procs:        NewProcessRegistry(stateDir),
		steps:        NewStepIndex(stateDir),
		mcp:          NewMcpManager(absRoot),
		leaseEpochs:  make(map[string]int64),
		uploadGrants: make(map[string]*handsv1.UploadGrant),
		grantWaiters: make(map[string]chan *handsv1.UploadGrant),
	}, nil
}

// Mcp returns the daemon's root-only .mcp.json manager.
func (d *Daemon) Mcp() *McpManager { return d.mcp }

// Approvals returns the daemon's one-shot ApprovalLedger.
func (d *Daemon) Approvals() *ApprovalLedger { return d.approvals }

// Steps returns the daemon's 24h StepIndex.
func (d *Daemon) Steps() *StepIndex { return d.steps }

func (d *Daemon) checkLeaseEpoch(threadID string, epoch int64) error {
	if epoch <= 0 {
		return nil
	}
	key := threadID
	if key == "" {
		key = "__default__"
	}
	d.epochMu.Lock()
	defer d.epochMu.Unlock()
	if cur, ok := d.leaseEpochs[key]; ok && epoch < cur {
		return newHandsError(CodeStaleEpoch, fmt.Sprintf("stale lease_epoch %d < high-water %d for thread %q", epoch, cur, key), nil)
	}
	if epoch > d.leaseEpochs[key] {
		d.leaseEpochs[key] = epoch
	}
	return nil
}

func (d *Daemon) storeUploadGrant(stepID string, grant *handsv1.UploadGrant) {
	if stepID == "" || grant == nil {
		return
	}
	d.grantMu.Lock()
	if ch, ok := d.grantWaiters[stepID]; ok {
		delete(d.grantWaiters, stepID)
		d.grantMu.Unlock()
		select {
		case ch <- grant:
		default:
		}
		return
	}
	d.uploadGrants[stepID] = grant
	d.grantMu.Unlock()
}

func (d *Daemon) takeUploadGrant(stepID string) *handsv1.UploadGrant {
	if stepID == "" {
		return nil
	}
	d.grantMu.Lock()
	g := d.uploadGrants[stepID]
	delete(d.uploadGrants, stepID)
	d.grantMu.Unlock()
	return g
}

func (d *Daemon) requestAndAwaitUploadGrant(
	ctx context.Context,
	stepID string,
	content []byte,
	emit func(*handsv1.DaemonFrame, uint32),
) *handsv1.UploadGrant {
	if stepID == "" || emit == nil {
		return nil
	}
	d.activeQMu.RLock()
	connected := d.activeQ != nil
	d.activeQMu.RUnlock()
	if !connected {
		return nil
	}
	if g := d.takeUploadGrant(stepID); g != nil {
		return g
	}
	ch := make(chan *handsv1.UploadGrant, 1)
	d.grantMu.Lock()
	if g := d.uploadGrants[stepID]; g != nil {
		delete(d.uploadGrants, stepID)
		d.grantMu.Unlock()
		return g
	}
	d.grantWaiters[stepID] = ch
	d.grantMu.Unlock()

	defer func() {
		d.grantMu.Lock()
		if d.grantWaiters[stepID] == ch {
			delete(d.grantWaiters, stepID)
		}
		d.grantMu.Unlock()
	}()

	sum := sha256.Sum256(content)
	emit(&handsv1.DaemonFrame{
		UploadReq: &handsv1.RequestUploadGrant{
			StepID:     stepID,
			Filename:   stepID + ".log",
			MimeType:   "text/plain; charset=utf-8",
			SizeBytes:  int64(len(content)),
			ContentSHA: hex.EncodeToString(sum[:]),
		},
	}, handsv1.PriorityNormal)

	waitCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	select {
	case g := <-ch:
		return g
	case <-waitCtx.Done():
		return nil
	}
}

func (d *Daemon) helloFrame() *handsv1.DaemonFrame {
	caps := []string{"kept_pty", "git_worktree", "mcp_watch"}
	if d.mode == ModeCloud {
		caps = append(caps, "oss_snapshot")
	}
	return &handsv1.DaemonFrame{
		Hello: &handsv1.Hello{
			WorkspaceID: d.cfg.WorkspaceID,
			Mode:        d.mode,
			PairToken:   d.cfg.PairToken,
			OSArch:      runtime.GOOS + "/" + runtime.GOARCH,
			RootHint:    d.rootDir,
			Caps:        caps,
		},
	}
}

// Dispatch processes a single HostFrame synchronously and returns the final DaemonFrame
// along with any streamed OutputEvents (useful for unit tests and direct invocations).
func (d *Daemon) Dispatch(ctx context.Context, frame *handsv1.HostFrame) (*handsv1.DaemonFrame, []*handsv1.DaemonFrame) {
	var (
		mu      sync.Mutex
		emitted []*handsv1.DaemonFrame
		final   *handsv1.DaemonFrame
	)
	d.HandleFrame(ctx, frame, func(df *handsv1.DaemonFrame, _ uint32) {
		mu.Lock()
		if df.Output != nil || df.McpCatalog != nil || df.FsChanged != nil || df.UploadReq != nil {
			emitted = append(emitted, df)
		} else {
			final = df
		}
		mu.Unlock()
	})
	return final, emitted
}

// HandleFrame executes one incoming HostFrame and sends response/output frames via emit.
func (d *Daemon) HandleFrame(
	ctx context.Context,
	frame *handsv1.HostFrame,
	emit func(*handsv1.DaemonFrame, uint32),
) {
	if frame == nil || emit == nil {
		return
	}

	replyErr := func(err error, prio uint32) {
		emit(&handsv1.DaemonFrame{
			ReqID: frame.ReqID,
			Error: toErrorFrame(err),
		}, prio)
	}

	// Ping is always priority-0 and bypasses lease/read-only checks.
	if frame.Ping != nil {
		emit(&handsv1.DaemonFrame{
			ReqID: frame.ReqID,
			Pong:  &handsv1.Pong{UnixMs: frame.Ping.UnixMs},
		}, handsv1.PriorityControl)
		return
	}

	// Per-thread lease_epoch high-water fencing.
	if err := d.checkLeaseEpoch(frame.ThreadID, frame.LeaseEpoch); err != nil {
		replyErr(err, frame.Priority)
		return
	}

	// Hard read-only guard on mutating operations.
	if frame.ReadOnly && frame.McpProxy != nil && frame.McpProxy.Method != "tools/list" {
		replyErr(newHandsError(CodeEACCES, "read-only mounts only allow MCP tools/list", nil), handsv1.PriorityNormal)
		return
	}
	if IsReadOnlyMutating(frame) {
		replyErr(newHandsError(CodeReadOnly, "operation rejected because read_only=true", nil), handsv1.PriorityNormal)
		return
	}

	// Control operations that do not participate in step_id deduplication.
	switch {
	case frame.Cancel != nil:
		killed := d.procs.CancelPrecise(frame.Cancel.TargetThreadID, frame.Cancel.TargetStepID)
		payload, _ := json.Marshal(map[string]any{
			"killed":           killed,
			"target_thread_id": frame.Cancel.TargetThreadID,
			"target_step_id":   frame.Cancel.TargetStepID,
		})
		emit(&handsv1.DaemonFrame{
			ReqID: frame.ReqID,
			Result: &handsv1.ResultFrame{
				Status:      "COMPLETED",
				PayloadJSON: payload,
			},
		}, handsv1.PriorityControl)
		return

	case frame.QueryStep != nil:
		res := d.handleQueryStep(ctx, frame.QueryStep)
		emit(&handsv1.DaemonFrame{
			ReqID:  frame.ReqID,
			Result: res,
		}, handsv1.PriorityNormal)
		return

	case frame.TrustMcp != nil:
		d.mcp.Trust(frame.TrustMcp.ConfigSHA256)
		payload, _ := json.Marshal(map[string]any{
			"trusted":       true,
			"config_sha256": frame.TrustMcp.ConfigSHA256,
		})
		emit(&handsv1.DaemonFrame{
			ReqID: frame.ReqID,
			Result: &handsv1.ResultFrame{
				Status:      "COMPLETED",
				PayloadJSON: payload,
			},
		}, handsv1.PriorityNormal)
		return

	case frame.UploadGrant != nil && frame.Exec == nil:
		res, err := d.handleUploadGrant(ctx, frame)
		if err != nil {
			replyErr(err, handsv1.PriorityNormal)
			return
		}
		emit(&handsv1.DaemonFrame{ReqID: frame.ReqID, Result: res}, handsv1.PriorityNormal)
		return
	}

	// Step deduplication for idempotent operations (exclude interactive PTY attach/write/resize).
	dedupEligible := frame.StepID != "" &&
		(frame.Exec == nil || frame.Exec.Op == handsv1.ExecOpRun || frame.Exec.Op == "")
	if dedupEligible {
		if rec, exists := d.steps.Get(frame.StepID); exists {
			if rec.Status == "COMPLETED" || rec.Status == "FAILED" || rec.Status == "CANCELLED" ||
				(rec.Status == "RUNNING" && rec.RemoteHandle != "") {
				emit(&handsv1.DaemonFrame{
					ReqID: frame.ReqID,
					Result: &handsv1.ResultFrame{
						ExitCode:     rec.ExitCode,
						Status:       rec.Status,
						RemoteHandle: rec.RemoteHandle,
						OutputOffset: rec.OutputOffset,
						ETag:         rec.ETag,
						ArtifactID:   rec.ArtifactID,
						PayloadJSON:  rec.PayloadJSON,
						CwdState:     rec.CwdState,
					},
				}, handsv1.PriorityNormal)
				return
			}
		}
	}

	var (
		res *handsv1.ResultFrame
		err error
	)

	switch {
	case frame.Fs != nil:
		res, err = d.handleFs(ctx, frame)
	case frame.Exec != nil:
		res, err = d.handleExec(ctx, frame, emit)
	case frame.McpProxy != nil:
		res, err = d.mcp.proxyScoped(ctx, frame.McpProxy, d.mode, frame.WorktreeID)
	case frame.Worktree != nil:
		res, err = d.handleWorktree(ctx, frame)
	case frame.Snapshot != nil:
		res, err = d.handleSnapshot(ctx, frame)
	default:
		err = newHandsError(CodeInvalidArg, "empty or unsupported HostFrame body", nil)
	}

	if err != nil {
		replyErr(err, handsv1.PriorityNormal)
		return
	}

	if dedupEligible && res != nil && frame.Exec == nil {
		d.steps.Put(StepRecord{
			StepID:       frame.StepID,
			ThreadID:     frame.ThreadID,
			Status:       res.Status,
			ExitCode:     res.ExitCode,
			RemoteHandle: res.RemoteHandle,
			OutputOffset: res.OutputOffset,
			ETag:         res.ETag,
			ArtifactID:   res.ArtifactID,
			PayloadJSON:  res.PayloadJSON,
			CwdState:     res.CwdState,
		})
	}

	emit(&handsv1.DaemonFrame{
		ReqID:  frame.ReqID,
		Result: res,
	}, handsv1.PriorityNormal)
}

func (d *Daemon) handleQueryStep(ctx context.Context, req *handsv1.QueryStepReq) *handsv1.ResultFrame {
	rec, ok := d.steps.Get(req.TargetStepID)
	if !ok {
		return &handsv1.ResultFrame{Status: "NOT_FOUND"}
	}

	// If a keptPty holder is associated, query live holder status for the freshest offset & exit code.
	if rec.RemoteHandle != "" {
		if meta, found := d.procs.LookupHolder(rec.RemoteHandle); found {
			stCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			st, err := holderStatus(stCtx, meta.SocketPath)
			cancel()
			if err == nil && st != nil {
				rec.OutputOffset = st.AbsOffset
				if st.Exited {
					rec.ExitCode = st.ExitCode
					if st.ExitCode == 0 {
						rec.Status = "COMPLETED"
					} else {
						rec.Status = "FAILED"
					}
				} else {
					rec.Status = "RUNNING"
				}
				d.steps.Put(rec)
			}
		}
	}

	return &handsv1.ResultFrame{
		ExitCode:     rec.ExitCode,
		Status:       rec.Status,
		RemoteHandle: rec.RemoteHandle,
		OutputOffset: rec.OutputOffset,
		ETag:         rec.ETag,
		ArtifactID:   rec.ArtifactID,
		PayloadJSON:  rec.PayloadJSON,
		CwdState:     rec.CwdState,
	}
}

func (d *Daemon) handleUploadGrant(ctx context.Context, frame *handsv1.HostFrame) (*handsv1.ResultFrame, error) {
	grant := frame.UploadGrant
	if grant.LocalRelPath == "" {
		// Pre-register grant for upcoming or active step spill.
		d.storeUploadGrant(frame.StepID, grant)
		return &handsv1.ResultFrame{
			Status:     "COMPLETED",
			ArtifactID: grant.ArtifactID,
		}, nil
	}
	if grant.PresignedURL == "" {
		return nil, newHandsError(CodeInvalidArg, "presigned_url is required", nil)
	}

	root, _, err := openScope(d.rootDir, d.mode, frame.WorktreeID)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	rel, err := CleanRelPath(grant.LocalRelPath, false)
	if err != nil {
		return nil, err
	}

	method := strings.ToUpper(strings.TrimSpace(grant.Method))
	if method == "" {
		method = http.MethodPut
	}

	switch method {
	case http.MethodPut:
		data, _, err := rootReadFile(root, rel)
		if err != nil {
			return nil, err
		}
		if grant.MaxBytes > 0 && int64(len(data)) > grant.MaxBytes {
			return nil, newHandsError(CodeInvalidArg, fmt.Sprintf("file exceeds max_bytes (%d > %d)", len(data), grant.MaxBytes), nil)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, grant.PresignedURL, bytes.NewReader(data))
		if err != nil {
			return nil, newHandsError(CodeInvalidArg, "invalid presigned_url", err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil, newHandsError(CodeInternal, "upload PUT failed", err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, newHandsError(CodeInternal, fmt.Sprintf("upload PUT returned HTTP %d", resp.StatusCode), nil)
		}
		return &handsv1.ResultFrame{
			Status:     "COMPLETED",
			ArtifactID: grant.ArtifactID,
			ETag:       ComputeETag(data),
		}, nil

	case http.MethodGet:
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, grant.PresignedURL, nil)
		if err != nil {
			return nil, newHandsError(CodeInvalidArg, "invalid presigned_url", err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil, newHandsError(CodeInternal, "download GET failed", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, newHandsError(CodeInternal, fmt.Sprintf("download GET returned HTTP %d", resp.StatusCode), nil)
		}
		var r io.Reader = resp.Body
		if grant.MaxBytes > 0 {
			r = io.LimitReader(resp.Body, grant.MaxBytes+1)
		}
		data, err := io.ReadAll(r)
		if err != nil {
			return nil, newHandsError(CodeInternal, "read download body", err)
		}
		if grant.MaxBytes > 0 && int64(len(data)) > grant.MaxBytes {
			return nil, newHandsError(CodeInvalidArg, "downloaded payload exceeds max_bytes", nil)
		}
		unlock := d.mutQueue.Lock(scopeLockKey(frame.WorktreeID, rel))
		defer unlock()
		if err := rootAtomicWrite(root, rel, data, 0o644); err != nil {
			return nil, err
		}
		etag := ComputeETag(data)
		return &handsv1.ResultFrame{
			Status:     "COMPLETED",
			ArtifactID: grant.ArtifactID,
			ETag:       etag,
		}, nil

	default:
		return nil, newHandsError(CodeInvalidArg, fmt.Sprintf("unsupported upload_grant method %q", grant.Method), nil)
	}
}

// --- Dual Transport Loop (gRPC + HTTP NDJSON Fallback) ---

func (d *Daemon) setActiveSendQueue(q *SendQueue) {
	d.activeQMu.Lock()
	d.activeQ = q
	d.activeQMu.Unlock()
}

func (d *Daemon) emitAsync(ctx context.Context, frame *handsv1.DaemonFrame, priority uint32) {
	d.activeQMu.RLock()
	q := d.activeQ
	d.activeQMu.RUnlock()
	if q != nil {
		_ = q.Enqueue(ctx, frame, priority)
	}
}

// Run starts the root-only .mcp.json watcher and connects to the tunnel with exponential backoff.
func (d *Daemon) Run(ctx context.Context) error {
	if strings.TrimSpace(d.cfg.TunnelAddr) == "" {
		return errors.New("tunnel address is required")
	}

	watchCtx, watchCancel := context.WithCancel(ctx)
	defer watchCancel()

	go func() {
		_ = d.mcp.Watch(watchCtx, func(evt *handsv1.McpCatalogEvt) {
			d.emitAsync(watchCtx, &handsv1.DaemonFrame{McpCatalog: evt}, handsv1.PriorityNormal)
		})
	}()

	backoff := minReconnectDelay
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		start := time.Now()
		var err error
		if strings.HasPrefix(d.cfg.TunnelAddr, "http://") || strings.HasPrefix(d.cfg.TunnelAddr, "https://") {
			err = d.connectHTTP(ctx)
		} else {
			err = d.connectGRPC(ctx)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Since(start) > 10*time.Second {
			backoff = minReconnectDelay
		}
		_ = err
		timer := time.NewTimer(backoff)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		}
		backoff *= 2
		if backoff > maxReconnectDelay {
			backoff = maxReconnectDelay
		}
	}
}

func (d *Daemon) connectGRPC(ctx context.Context) error {
	addr := strings.TrimPrefix(d.cfg.TunnelAddr, "grpc://")
	conn, err := grpc.NewClient(
		addr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(handsv1.CallOptionForceCodec()),
	)
	if err != nil {
		return err
	}
	defer conn.Close()

	connCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	client := handsv1.NewWorkspaceTunnelClient(conn)
	stream, err := client.Connect(connCtx)
	if err != nil {
		return err
	}

	q := NewSendQueue(SendQueueMaxBytes)
	d.setActiveSendQueue(q)
	defer func() {
		d.setActiveSendQueue(nil)
		q.Close()
	}()

	// Enqueue Hello at priority 0.
	if err := q.Enqueue(connCtx, d.helloFrame(), handsv1.PriorityControl); err != nil {
		return err
	}
	// If root .mcp.json already exists, advertise catalog on connect.
	if evt := d.mcp.CurrentCatalog(); evt != nil {
		_ = q.Enqueue(connCtx, &handsv1.DaemonFrame{McpCatalog: evt}, handsv1.PriorityNormal)
	}

	errCh := make(chan error, 2)

	// Sender goroutine draining Priority-0 before Priority-1.
	go func() {
		for {
			df, derr := q.Dequeue(connCtx)
			if derr != nil {
				errCh <- derr
				return
			}
			if serr := stream.Send(df); serr != nil {
				errCh <- serr
				return
			}
		}
	}()

	// Receiver goroutine dispatching incoming HostFrames concurrently.
	go func() {
		for {
			hf, rerr := stream.Recv()
			if rerr != nil {
				errCh <- rerr
				return
			}
			frameCopy := hf
			go d.HandleFrame(connCtx, frameCopy, func(df *handsv1.DaemonFrame, prio uint32) {
				_ = q.Enqueue(connCtx, df, prio)
			})
		}
	}()

	err = <-errCh
	cancel()
	q.Close()
	return err
}

func (d *Daemon) connectHTTP(ctx context.Context) error {
	base := strings.TrimRight(d.cfg.TunnelAddr, "/")
	url := base + "/v1/tunnel/connect"

	connCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	q := NewSendQueue(SendQueueMaxBytes)
	d.setActiveSendQueue(q)
	defer func() {
		d.setActiveSendQueue(nil)
		q.Close()
	}()

	if err := q.Enqueue(connCtx, d.helloFrame(), handsv1.PriorityControl); err != nil {
		return err
	}
	if evt := d.mcp.CurrentCatalog(); evt != nil {
		_ = q.Enqueue(connCtx, &handsv1.DaemonFrame{McpCatalog: evt}, handsv1.PriorityNormal)
	}

	pr, pw := io.Pipe()
	req, err := http.NewRequestWithContext(connCtx, http.MethodPost, url, pr)
	if err != nil {
		_ = pr.Close()
		_ = pw.Close()
		return err
	}
	req.Header.Set("Content-Type", "application/x-ndjson")
	req.Header.Set("X-Workspace-ID", d.cfg.WorkspaceID)
	req.Header.Set("X-Pair-Token", d.cfg.PairToken)
	req.Header.Set("X-Daemon-Mode", d.mode)

	// Stream DaemonFrames as NDJSON on request body.
	go func() {
		defer pw.Close()
		enc := json.NewEncoder(pw)
		for {
			df, derr := q.Dequeue(connCtx)
			if derr != nil {
				return
			}
			if eerr := enc.Encode(df); eerr != nil {
				return
			}
		}
	}()

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		q.Close()
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		cancel()
		q.Close()
		return fmt.Errorf("http tunnel returned status %d", resp.StatusCode)
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var hf handsv1.HostFrame
		if uerr := json.Unmarshal(line, &hf); uerr != nil {
			continue
		}
		frameCopy := hf
		go d.HandleFrame(connCtx, &frameCopy, func(df *handsv1.DaemonFrame, prio uint32) {
			_ = q.Enqueue(connCtx, df, prio)
		})
	}
	cancel()
	q.Close()
	return scanner.Err()
}
