package hands

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/desktopconfig"
)

const (
	SendQueueMaxBytes  = 4 * 1024 * 1024 // 4 MiB backpressure limit
	StepIndexRetention = 24 * time.Hour
	minReconnectDelay  = 250 * time.Millisecond
	maxReconnectDelay  = 30 * time.Second
)

// DaemonConfig configures a ws-daemon instance.
type DaemonConfig struct {
	IsolateExec bool   // Linux ws-daemon child with Landlock support
	Mode        string // CLOUD | LOCAL
	RootDir     string
	TunnelAddr  string // gRPC host:port or http(s)://... for HTTP NDJSON fallback
	WorkspaceID string
	PairToken   string
	StateDir    string
	SelfBin     string // Path to ws-daemon binary for spawning `hold` (defaults to os.Executable)
	TLS         bool   // Force TLS for gRPC tunnel connections
	CACertPath  string // Optional custom root CA PEM path for TLS verification
	InsecureDev bool   // Explicitly allow plaintext gRPC/HTTP for dev/loopback
	SandboxCmd  string // Optional sandbox wrapper (e.g. "bwrap" or "sandbox-exec")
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

// AckedStepIDs returns up to limit recently completed/terminal step IDs for reconnect handshake sync.
func (s *StepIndex) AckedStepIDs(limit int) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked()
	if len(s.records) == 0 {
		return nil
	}
	type item struct {
		id string
		at time.Time
	}
	list := make([]item, 0, len(s.records))
	for _, rec := range s.records {
		if rec.Status == "COMPLETED" || rec.Status == "FAILED" || rec.Status == "CANCELLED" {
			list = append(list, item{id: rec.StepID, at: rec.UpdatedAt})
		}
	}
	if len(list) == 0 {
		return nil
	}
	sort.Slice(list, func(i, j int) bool {
		if !list[i].at.Equal(list[j].at) {
			return list[i].at.After(list[j].at)
		}
		return list[i].id < list[j].id
	})
	if limit > 0 && len(list) > limit {
		list = list[:limit]
	}
	out := make([]string, len(list))
	for i, it := range list {
		out[i] = it.id
	}
	return out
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
	desktop       *desktopManager
	cfg           DaemonConfig
	mode          string
	rootDir       string
	stateDir      string
	selfBin       string
	presenceToken string
	mutQueue      *FileMutationQueue
	views         *AgentViewTracker
	approvals     *ApprovalLedger
	procs         *ProcessRegistry
	steps         *StepIndex
	mcp           *McpManager

	epochMu     sync.Mutex
	leaseEpochs map[string]int64
	pkgMu       sync.Mutex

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
	mcpMgr := newMcpManager(absRoot, mode == ModeCloud, stateDir)
	mcpMgr.SetSandboxPolicy(mode, cfg.SandboxCmd)
	return &Daemon{
		desktop:       newDesktopManager(absRoot),
		cfg:           cfg,
		mode:          mode,
		rootDir:       absRoot,
		stateDir:      stateDir,
		selfBin:       cfg.SelfBin,
		presenceToken: "pres_" + randomHex(12),
		mutQueue:      NewFileMutationQueue(),
		views:         NewAgentViewTracker(),
		approvals:     NewPersistentApprovalLedger(stateDir),
		procs:         NewProcessRegistry(stateDir),
		steps:         NewStepIndex(stateDir),
		mcp:           mcpMgr,
		leaseEpochs:   make(map[string]int64),
		uploadGrants:  make(map[string]*handsv1.UploadGrant),
		grantWaiters:  make(map[string]chan *handsv1.UploadGrant),
	}, nil
}

// PresenceToken returns the daemon instance's unique presence token.
func (d *Daemon) PresenceToken() string { return d.presenceToken }

func (d *Daemon) effectiveSandboxCmd() string {
	if s := strings.TrimSpace(d.cfg.SandboxCmd); s != "" {
		return s
	}
	return strings.TrimSpace(os.Getenv("LYON_SANDBOX_WRAPPER"))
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
	caps := []string{"kept_pty", "git_worktree", "mcp_watch", "retire_approval", "withdraw_presence"}
	if d.mode == ModeCloud {
		caps = append(caps, "oss_snapshot", "workspace_pkg")
		if desktopconfig.Enabled() {
			caps = append(caps, "desktop")
		}
	}
	return &handsv1.DaemonFrame{
		Hello: &handsv1.Hello{
			WorkspaceID:      d.cfg.WorkspaceID,
			Mode:             d.mode,
			PairToken:        d.cfg.PairToken,
			OSArch:           runtime.GOOS + "/" + runtime.GOARCH,
			RootHint:         d.rootDir,
			Caps:             caps,
			PresenceToken:    d.presenceToken,
			LastAckedStepIDs: d.steps.AckedStepIDs(64),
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

	case frame.RetireApproval != nil:
		if err := d.approvals.RetireWithReason(frame.RetireApproval.ApprovalID, frame.RetireApproval.Reason); err != nil {
			replyErr(err, handsv1.PriorityControl)
			return
		}
		payload, _ := json.Marshal(map[string]any{
			"retired":     true,
			"approval_id": frame.RetireApproval.ApprovalID,
			"reason":      frame.RetireApproval.Reason,
		})
		emit(&handsv1.DaemonFrame{
			ReqID: frame.ReqID,
			Result: &handsv1.ResultFrame{
				Status:      "COMPLETED",
				PayloadJSON: payload,
			},
		}, handsv1.PriorityControl)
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

	// Step deduplication for idempotent operations (exclude interactive PTY attach/write/resize
	// and WorkspacePkg ops so transient download errors retry cleanly).
	dedupEligible := frame.StepID != "" &&
		frame.WorkspacePkg == nil && (frame.Desktop == nil || frame.Desktop.Op == "action") &&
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
	case frame.Desktop != nil:
		res, err = d.handleDesktop(ctx, frame)
	case frame.WorkspacePkg != nil:
		res, err = d.handleWorkspacePkg(ctx, frame)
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
			st, err := holderStatus(stCtx, meta.SocketPath, meta.Key)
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
		httpClient, err := buildHTTPClient(d.cfg)
		if err != nil {
			return nil, newHandsError(CodeInternal, "configure HTTP client", err)
		}
		resp, err := httpClient.Do(req)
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
		httpClient, err := buildHTTPClient(d.cfg)
		if err != nil {
			return nil, newHandsError(CodeInternal, "configure HTTP client", err)
		}
		resp, err := httpClient.Do(req)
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

	if d.mode == ModeCloud && desktopconfig.Enabled() {
		defer d.desktop.expire(time.Now(), true)
		idleCtx, idleCancel := context.WithCancel(ctx)
		defer idleCancel()
		go d.desktop.run(idleCtx)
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

func isEnvTruthy(key string) bool {
	v := strings.TrimSpace(os.Getenv(key))
	return v == "1" || strings.EqualFold(v, "true") || strings.EqualFold(v, "yes")
}

func extractEndpointHost(endpoint string) string {
	ep := strings.TrimSpace(endpoint)
	if ep == "" {
		return ""
	}
	if strings.Contains(ep, "://") {
		if u, err := url.Parse(ep); err == nil && u.Hostname() != "" {
			return strings.ToLower(u.Hostname())
		}
	}
	// Strip any path segment if present.
	if idx := strings.IndexByte(ep, '/'); idx >= 0 {
		ep = ep[:idx]
	}
	if h, _, err := net.SplitHostPort(ep); err == nil {
		return strings.ToLower(strings.Trim(h, "[]"))
	}
	return strings.ToLower(strings.Trim(ep, "[]"))
}

// isLoopbackOrPrivateDevEndpoint reports whether endpoint targets loopback (127.0.0.1/localhost/::1)
// or a known local cluster dev address (k3d 172.18.x.x / *.svc / *.svc.cluster.local / host.docker.internal).
func isLoopbackOrPrivateDevEndpoint(endpoint string) bool {
	host := extractEndpointHost(endpoint)
	if host == "" {
		return false
	}
	if host == "localhost" || host == "127.0.0.1" || host == "::1" || host == "host.docker.internal" {
		return true
	}
	if strings.HasSuffix(host, ".svc") || strings.HasSuffix(host, ".svc.cluster.local") || strings.HasSuffix(host, ".local") {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() {
			return true
		}
		if strings.HasPrefix(host, "172.18.") {
			return true
		}
		// Tailscale CGNAT overlay (100.64.0.0/10) is already WireGuard-encrypted end-to-end.
		if ip4 := ip.To4(); ip4 != nil && ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127 {
			return true
		}
	}
	return false
}

func loadTLSConfig(caCertPath string) (*tls.Config, error) {
	cfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
	}
	if strings.TrimSpace(caCertPath) == "" {
		return cfg, nil
	}
	pemBytes, err := os.ReadFile(caCertPath)
	if err != nil {
		return nil, fmt.Errorf("read ca cert %q: %w", caCertPath, err)
	}
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(pemBytes) {
		return nil, fmt.Errorf("parse ca cert PEM %q: no valid certificates found", caCertPath)
	}
	cfg.RootCAs = pool
	return cfg, nil
}

// buildDialCredentials selects gRPC transport credentials with TLS as the default for remote endpoints,
// custom CA support via CACertPath, and plaintext fallback only for loopback/dev or explicit InsecureDev.
func buildDialCredentials(endpoint string, cfg DaemonConfig) (credentials.TransportCredentials, error) {
	if strings.TrimSpace(cfg.CACertPath) != "" {
		tlsCfg, err := loadTLSConfig(cfg.CACertPath)
		if err != nil {
			return nil, err
		}
		return credentials.NewTLS(tlsCfg), nil
	}
	lower := strings.ToLower(strings.TrimSpace(endpoint))
	if cfg.TLS || strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "grpcs://") {
		return credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS12}), nil
	}
	allowPlaintext := cfg.InsecureDev || isEnvTruthy("LYON_TUNNEL_INSECURE") || isLoopbackOrPrivateDevEndpoint(endpoint)
	if !allowPlaintext && NormalizeMode(cfg.Mode) == ModeCloud {
		if ip := net.ParseIP(extractEndpointHost(endpoint)); ip != nil && ip.IsPrivate() {
			allowPlaintext = true
		}
	}
	if !allowPlaintext {
		return credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS12}), nil
	}
	return insecure.NewCredentials(), nil
}

func buildHTTPClient(cfg DaemonConfig) (*http.Client, error) {
	if strings.TrimSpace(cfg.CACertPath) == "" {
		return http.DefaultClient, nil
	}
	tlsCfg, err := loadTLSConfig(cfg.CACertPath)
	if err != nil {
		return nil, err
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = tlsCfg
	return &http.Client{Transport: tr}, nil
}

// The receiver registers desktop work before spawning it. Drain this generation
// after cancellation and before reconnecting, even if the transport changes.
func (d *Daemon) dispatchConnected(ctx context.Context, q *SendQueue, ops *sync.WaitGroup, frame *handsv1.HostFrame) {
	if frame.Desktop != nil {
		ops.Add(1)
	}
	go func() {
		if frame.Desktop != nil {
			defer ops.Done()
		}
		d.HandleFrame(ctx, frame, func(df *handsv1.DaemonFrame, prio uint32) { _ = q.Enqueue(ctx, df, prio) })
	}()
}

func (d *Daemon) connectGRPC(ctx context.Context) error {
	addr := strings.TrimPrefix(d.cfg.TunnelAddr, "grpcs://")
	addr = strings.TrimPrefix(addr, "grpc://")
	creds, err := buildDialCredentials(d.cfg.TunnelAddr, d.cfg)
	if err != nil {
		return err
	}
	conn, err := grpc.NewClient(
		addr,
		grpc.WithTransportCredentials(creds),
		grpc.WithDefaultCallOptions(handsv1.CallOptionForceCodec()),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{
			Time:                15 * time.Second,
			Timeout:             5 * time.Second,
			PermitWithoutStream: true,
		}),
	)
	if err != nil {
		return err
	}
	defer conn.Close()

	// Decouple streamCtx from ctx so graceful ctx cancellation can flush WithdrawPresence before closing.
	streamCtx, streamCancel := context.WithCancel(context.Background())
	defer streamCancel()

	workCtx, workCancel := context.WithCancel(ctx)
	defer workCancel()

	client := handsv1.NewWorkspaceTunnelClient(conn)
	stream, err := client.Connect(streamCtx)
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
	if err := q.Enqueue(workCtx, d.helloFrame(), handsv1.PriorityControl); err != nil {
		return err
	}
	// If root .mcp.json already exists, advertise catalog on connect.
	if evt := d.mcp.CurrentCatalog(); evt != nil {
		_ = q.Enqueue(workCtx, &handsv1.DaemonFrame{McpCatalog: evt}, handsv1.PriorityNormal)
	}

	senderDone := make(chan error, 1)
	recvDone := make(chan error, 1)

	// Sender goroutine draining Priority-0 before Priority-1.
	go func() {
		for {
			df, derr := q.Dequeue(streamCtx)
			if derr != nil {
				senderDone <- derr
				return
			}
			if serr := stream.Send(df); serr != nil {
				senderDone <- serr
				return
			}
			if df.WithdrawPresence != nil {
				_ = stream.CloseSend()
				senderDone <- nil
				return
			}
		}
	}()

	// Receiver goroutine dispatching incoming HostFrames concurrently.
	var desktopOps sync.WaitGroup
	receiverStopped := make(chan struct{})
	go func() {
		defer close(receiverStopped)
		for {
			hf, rerr := stream.Recv()
			if rerr != nil {
				recvDone <- rerr
				return
			}
			if hf.Desktop != nil && hf.Desktop.Op == "attach" && d.mode == ModeCloud && hf.WorkspaceID == d.cfg.WorkspaceID {
				go d.streamDesktop(workCtx, client, hf.Desktop)
				continue
			}
			d.dispatchConnected(workCtx, q, &desktopOps, hf)
		}
	}()

	var retErr error
	select {
	case <-ctx.Done():
		// Graceful shutdown: notify Control Plane to mark workspace OFFLINE immediately.
		wCtx, wCancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		_ = q.Enqueue(wCtx, &handsv1.DaemonFrame{
			WithdrawPresence: &handsv1.WithdrawPresenceEvt{
				WorkspaceID:   d.cfg.WorkspaceID,
				PresenceToken: d.presenceToken,
				Reason:        "shutdown",
			},
		}, handsv1.PriorityControl)
		wCancel()
		q.Close()
		select {
		case <-senderDone:
		case <-time.After(500 * time.Millisecond):
		}
		retErr = ctx.Err()
	case serr := <-senderDone:
		retErr = serr
	case rerr := <-recvDone:
		retErr = rerr
	}

	workCancel()
	streamCancel()
	q.Close()
	// Do not advertise a new connection generation while old X11 work can still run.
	<-receiverStopped
	desktopOps.Wait()
	return retErr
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

	httpClient, err := buildHTTPClient(d.cfg)
	if err != nil {
		cancel()
		q.Close()
		return err
	}
	resp, err := httpClient.Do(req)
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

	var desktopOps sync.WaitGroup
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
		d.dispatchConnected(connCtx, q, &desktopOps, &hf)
	}
	cancel()
	q.Close()
	desktopOps.Wait()
	return scanner.Err()
}
