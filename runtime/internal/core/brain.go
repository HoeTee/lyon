package core

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/codemode"
	"github.com/king-ly01/lyon-core/internal/middleware"
	"github.com/king-ly01/lyon-core/internal/pluginbus"
	"github.com/king-ly01/lyon-core/internal/seams"
	"github.com/king-ly01/lyon-core/pkg/redact"
)

// DefaultMaxStepsPerTurn is the canonical default reasoning/tool step cap per turn.
const DefaultMaxStepsPerTurn = 40

// BrainConfig configures the stateless Brain Runtime and its 6 coordinated loops.
type BrainConfig struct {
	NodeID              string
	PollInterval        time.Duration
	LeaseTTL            time.Duration
	RenewInterval       time.Duration
	SwarmCoalesceWindow time.Duration
	ReconcileInterval   time.Duration
	RetryBaseBackoff    time.Duration
	ShutdownGrace       time.Duration
	MaxStepsPerTurn     int
	ContextWindowTokens int
	LeaseBatchSize      int
	MaxConcurrentRuns   int
	ModelRPMLimit       int64
	DailySpendMicros    int64
	InternalAIBaseURL   string
	InternalAIToken     string
}

func (c *BrainConfig) applyDefaults() {
	if c.NodeID == "" {
		c.NodeID = "brain-" + uuid.NewString()[:8]
	}
	if c.PollInterval <= 0 {
		c.PollInterval = 250 * time.Millisecond
	}
	if c.LeaseTTL <= 0 {
		c.LeaseTTL = 20 * time.Second
	}
	if c.RenewInterval <= 0 {
		c.RenewInterval = 5 * time.Second
	}
	if c.SwarmCoalesceWindow <= 0 {
		c.SwarmCoalesceWindow = 300 * time.Millisecond
	}
	if c.ReconcileInterval <= 0 {
		c.ReconcileInterval = 2 * time.Second
	}
	if c.RetryBaseBackoff <= 0 {
		c.RetryBaseBackoff = time.Second
	}
	if c.ShutdownGrace <= 0 {
		c.ShutdownGrace = 15 * time.Second
	}
	if c.MaxStepsPerTurn <= 0 {
		c.MaxStepsPerTurn = DefaultMaxStepsPerTurn
	}
	if c.ContextWindowTokens <= 0 {
		c.ContextWindowTokens = defaultContextWindowTokens
	}
	if c.LeaseBatchSize <= 0 {
		c.LeaseBatchSize = 8
	}
	if c.MaxConcurrentRuns <= 0 {
		c.MaxConcurrentRuns = 40
	}
}

// BrainDeps holds all seam dependencies injected into a Brain instance.
type BrainDeps struct {
	Repo           seams.Repository
	Cache          seams.CacheAndSignal
	Model          seams.ModelProvider
	WebSearch      seams.WebSearchProvider
	ExecHost       seams.ExecHost
	Policy         seams.PolicyAndApproval
	Artifacts      seams.ArtifactStore
	Codemode       *codemode.Supervisor
	Audit          seams.AuditSink
	Logger         *slog.Logger
	PluginRegistry *pluginbus.Registry
}

// Brain is the stateless reasoning & orchestration runtime (`lyon-core --role=brain`).
// It coordinates 6 goroutine groups per spec/04-brain-runtime.md:
//  1. RedisCtrlSubscriber
//  2. ReadyPoller
//  3. SwarmBatchCoalescer
//  4. UnknownReconciler
//  5. ActiveRunRegistry
//  6. Per-Thread RunnerSupervisor + 5s/20s Lease Watchdog + Agent Loop
type Brain struct {
	cfg        BrainConfig
	CloudWaker func(ctx context.Context, userID, sessionID string) (*seams.Workspace, error)

	Repo      seams.Repository
	Cache     seams.CacheAndSignal
	Model     seams.ModelProvider
	WebSearch seams.WebSearchProvider
	ExecHost  seams.ExecHost
	Policy    seams.PolicyAndApproval
	Artifacts seams.ArtifactStore
	Codemode  *codemode.Supervisor
	Audit     seams.AuditSink
	Logger    *slog.Logger

	ActiveRuns          *ActiveRunRegistry
	Coalescer           *SwarmBatchCoalescer
	PluginRegistry      *pluginbus.Registry
	PluginInvoker       *pluginbus.Invoker
	mutationQueue       *middleware.FileMutationQueue
	circuitBreakers     *middleware.KeyedCircuitBreaker
	toolCircuitBreakers *middleware.ToolKeyedCircuitBreaker
	toolBulkhead        *middleware.ToolBulkhead
	modelChain          middleware.ModelHandler
	toolChain           middleware.ToolHandler

	runningCount  atomic.Int64
	pollTriggerCh chan struct{}
	stopAcquireCh chan struct{}
	stopAcqOnce   sync.Once
	progressLocks [64]sync.Mutex
	draining      atomic.Bool

	mu      sync.Mutex
	started bool
	ctx     context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup
}

// NewBrain constructs a Brain runtime ready to be started with Start().
func NewBrain(cfg BrainConfig, deps BrainDeps) *Brain {
	cfg.applyDefaults()
	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}
	policy := deps.Policy
	if policy == nil {
		policy = NewPolicyEngine(deps.Repo, nil)
	}
	audit := deps.Audit
	if audit == nil && deps.Repo != nil {
		audit = deps.Repo
	}

	pluginReg := deps.PluginRegistry
	if pluginReg == nil {
		pluginReg = pluginbus.NewRegistry(deps.Repo, deps.Cache)
	}

	b := &Brain{
		cfg:                 cfg,
		Repo:                deps.Repo,
		Cache:               deps.Cache,
		Model:               deps.Model,
		WebSearch:           deps.WebSearch,
		ExecHost:            deps.ExecHost,
		Policy:              policy,
		Artifacts:           deps.Artifacts,
		Codemode:            deps.Codemode,
		Audit:               audit,
		Logger:              logger,
		ActiveRuns:          NewActiveRunRegistry(deps.ExecHost),
		PluginRegistry:      pluginReg,
		mutationQueue:       middleware.NewFileMutationQueue(),
		circuitBreakers:     middleware.NewKeyedCircuitBreaker(5, 30*time.Second, nil),
		toolCircuitBreakers: middleware.NewToolKeyedCircuitBreaker(5, 30*time.Second, nil),
		toolBulkhead:        middleware.NewToolBulkhead(middleware.DefaultToolBulkheadLimit, nil),
		pollTriggerCh:       make(chan struct{}, 1),
		stopAcquireCh:       make(chan struct{}),
	}
	b.PluginInvoker = pluginbus.NewInvoker(pluginbus.InvokerConfig{
		Registry: b.PluginRegistry,
		Dispatch: b.dispatchPluginBusTool,
		Audit:    b.Audit,
	})

	b.Coalescer = NewSwarmBatchCoalescer(cfg.SwarmCoalesceWindow, func(threadID string) {
		if b.Repo != nil && !b.draining.Load() {
			bgCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = b.Repo.MarkThreadReady(bgCtx, threadID, time.Now().UTC())
			b.triggerPoll()
		}
	})

	b.modelChain = middleware.ChainModel(
		middleware.ModelProviderHandler(b.Model),
		middleware.ModelOtelMiddleware(b.Logger, nil),
		middleware.RateLimitAndSpendCap(b.Cache, b.cfg.ModelRPMLimit, b.cfg.DailySpendMicros),
		b.circuitBreakers.Middleware(),
		middleware.PrefixCacheGuard(FixedBuiltinToolNames),
	)
	b.toolChain = b.buildToolChain()
	return b
}

// NodeID returns this Brain pod's identifier.
func (b *Brain) NodeID() string { return b.cfg.NodeID }

// Start launches the background loops (RedisCtrlSubscriber, ReadyPoller, UnknownReconciler).
func (b *Brain) Start(parentCtx context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.started {
		return nil
	}
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	b.ctx, b.cancel = context.WithCancel(parentCtx)
	b.started = true

	// Loop 1: RedisCtrlSubscriber
	if b.Cache != nil {
		b.wg.Add(1)
		go b.runCtrlSubscriber(b.ctx)
	}
	// Loop 2: ReadyPoller
	b.wg.Add(1)
	go b.runReadyPoller(b.ctx)
	// Loop 4: UnknownReconciler
	b.wg.Add(1)
	go b.runUnknownReconciler(b.ctx)
	b.startRoutineLoop(b.ctx)
	if b.PluginRegistry != nil {
		b.PluginRegistry.StartSyncLoop(b.ctx, 3*time.Second)
	}

	return nil
}

// Shutdown executes SIGTERM graceful drain per spec/04 §2.3:
//  1. Stops acquiring new leases.
//  2. Gives active runs a short grace period to reach a safe boundary.
//  3. Cancels remaining active runs and releases their PG leases (next_ready_at = now())
//     so peer Brain pods take over in <1s.
func (b *Brain) Shutdown(ctx context.Context) error {
	b.draining.Store(true)
	b.stopAcqOnce.Do(func() {
		close(b.stopAcquireCh)
	})

	// Wait up to ShutdownGrace or ctx deadline for active runs to finish cleanly.
	grace := b.cfg.ShutdownGrace
	graceCtx, graceCancel := context.WithTimeout(ctx, grace)
	defer graceCancel()

	pollTick := time.NewTicker(10 * time.Millisecond)
	defer pollTick.Stop()
waitLoop:
	for b.ActiveRuns.Count() > 0 {
		select {
		case <-graceCtx.Done():
			break waitLoop
		case <-pollTick.C:
		}
	}

	// Cancel any remaining active runs and release their PG leases immediately.
	remaining := b.ActiveRuns.Snapshot()
	if len(remaining) > 0 {
		now := time.Now().UTC()
		relCtx, relCancel := context.WithTimeout(context.Background(), 5*time.Second)
		for _, run := range remaining {
			if run.Cancel != nil {
				run.Cancel()
			}
			if b.Repo != nil {
				_ = b.Repo.ReleaseLease(relCtx, run.ThreadID, b.cfg.NodeID, run.LeaseEpoch, &now)
			}
		}
		relCancel()
	}

	b.Coalescer.Stop()

	b.mu.Lock()
	cancel := b.cancel
	b.mu.Unlock()
	if cancel != nil {
		cancel()
	}

	done := make(chan struct{})
	go func() {
		b.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (b *Brain) triggerPoll() {
	select {
	case b.pollTriggerCh <- struct{}{}:
	default:
	}
}

// --- Loop 1: RedisCtrlSubscriber ---

func (b *Brain) runCtrlSubscriber(ctx context.Context) {
	defer b.wg.Done()
	for {
		if ctx.Err() != nil {
			return
		}
		err := b.Cache.SubscribeBrainCtrl(ctx, b.cfg.NodeID, b.handleCtrlEnvelope)
		if err == nil || ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (b *Brain) handleCtrlEnvelope(env seams.CtrlEnvelope) {
	switch strings.ToUpper(strings.TrimSpace(env.Type)) {
	case "WAKE_UP", "APPROVAL_RESOLVED", "RECONCILED", "RESUME", "PAUSE":
		b.triggerPoll()

	case "CANCEL":
		bgCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()

		turnID := env.TurnID
		if turnID == "" {
			return
		}
		if active, ok := b.ActiveRuns.Get(env.ThreadID); ok && active.TurnID != turnID {
			return
		}
		run, found := b.ActiveRuns.cancelRun(bgCtx, env.ThreadID, turnID)
		if !found && b.Repo != nil {
			current, err := b.Repo.GetActiveTurn(bgCtx, env.ThreadID)
			if err != nil || current == nil || current.TurnID != turnID {
				b.triggerPoll()
				return
			}
		}
		var guard *seams.LeaseGuard
		if found && run != nil {
			guard = &seams.LeaseGuard{
				ThreadID:   env.ThreadID,
				OwnerNode:  b.cfg.NodeID,
				LeaseEpoch: run.LeaseEpoch,
			}
		}
		if b.Repo != nil {
			if err := b.cancelTurn(bgCtx, guard, env.ThreadID, turnID); errors.Is(err, seams.ErrFenced) {
				// Retry without guard if lease was already released by the cancelled runner.
				_ = b.cancelTurn(bgCtx, nil, env.ThreadID, turnID)
			}
			if th, err := b.Repo.GetThread(bgCtx, env.ThreadID); err == nil && th != nil && th.Kind == "SWARM_WORKER" {
				b.finalizeSwarmWorker(bgCtx, seams.LeasedThread{
					ThreadID:   th.ThreadID,
					UserID:     th.UserID,
					SessionID:  th.SessionID,
					LeaseEpoch: th.LeaseEpoch,
				}, th, "CANCELLED", "cancelled via control signal", "")
			}
		}
		b.triggerPoll()
	}
}

// --- Loop 2: ReadyPoller ---

func (b *Brain) runReadyPoller(ctx context.Context) {
	defer b.wg.Done()
	ticker := time.NewTicker(b.cfg.PollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-b.stopAcquireCh:
			return
		case <-b.pollTriggerCh:
			b.pollOnce(ctx)
		case <-ticker.C:
			b.pollOnce(ctx)
		}
	}
}

// PollOnce performs a single AcquireLease + dispatch cycle (also useful in tests).
func (b *Brain) PollOnce(ctx context.Context) {
	b.pollOnce(ctx)
}

func (b *Brain) pollOnce(ctx context.Context) {
	if b.draining.Load() || b.Repo == nil || ctx.Err() != nil {
		return
	}
	avail := b.cfg.MaxConcurrentRuns - int(b.runningCount.Load())
	if avail <= 0 {
		return
	}
	limit := b.cfg.LeaseBatchSize
	if avail < limit {
		limit = avail
	}
	leased, err := b.Repo.AcquireLease(ctx, b.cfg.NodeID, limit)
	if err != nil || len(leased) == 0 {
		return
	}
	for _, lt := range leased {
		if b.Cache != nil {
			go func(tid string) {
				rCtx, rCancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer rCancel()
				_ = b.Cache.SetRoute(rCtx, "rt:thread:owner:"+tid, b.cfg.NodeID, 30*time.Second)
			}(lt.ThreadID)
		}
		b.runningCount.Add(1)
		b.wg.Add(1)
		go func(lt seams.LeasedThread) {
			defer func() {
				b.runningCount.Add(-1)
				b.triggerPoll()
			}()
			b.superviseRun(lt)
		}(lt)
	}
}

// --- Loop 6: RunnerSupervisor + 5s/20s Lease Watchdog + Agent Loop ---

func (b *Brain) superviseRun(lt seams.LeasedThread) {
	defer b.wg.Done()

	var currentTurn *seams.Turn
	var currentRunID string
	var guard = &seams.LeaseGuard{
		ThreadID:   lt.ThreadID,
		OwnerNode:  b.cfg.NodeID,
		LeaseEpoch: lt.LeaseEpoch,
	}

	defer func() {
		if r := recover(); r != nil {
			if b.Logger != nil {
				b.Logger.Error("runner supervisor caught panic",
					"thread_id", lt.ThreadID,
					"panic", fmt.Sprintf("%v", r),
					"stack", string(debug.Stack()))
			}
			bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if currentRunID != "" {
				_ = b.Repo.UpdateRunStatus(bgCtx, currentRunID, "FAILED")
			}
			b.ActiveRuns.Unregister(lt.ThreadID, currentRunID)
			if currentTurn != nil {
				b.handleTransientFailure(bgCtx, guard, lt, currentTurn, fmt.Errorf("panic: %v", r))
			} else {
				now := time.Now().UTC()
				_ = b.Repo.ReleaseLease(bgCtx, lt.ThreadID, b.cfg.NodeID, lt.LeaseEpoch, &now)
			}
		}
	}()

	b.runLeasedThread(lt, guard, &currentTurn, &currentRunID)
}

type resumePlan struct {
	turn                  *seams.Turn
	stayParked            bool
	leaseAlreadyReleased  bool
	deferUntil            *time.Time
	hopCount              int
	forceCompact          bool
	approvedStepsToRun    []seams.ToolStep
	codemodeStepsToReplay []seams.ToolStep
}

func (b *Brain) runLeasedThread(lt seams.LeasedThread, guard *seams.LeaseGuard, turnOut **seams.Turn, runIDOut *string) {
	ctx := b.ctx
	if ctx == nil {
		ctx = context.Background()
	}

	th, err := b.Repo.GetThread(ctx, lt.ThreadID)
	if err != nil || th == nil {
		_ = b.Repo.ReleaseLease(ctx, lt.ThreadID, b.cfg.NodeID, lt.LeaseEpoch, nil)
		return
	}
	if th.LifecycleStatus != string(LifecycleActive) || th.BlockedUnknown {
		_ = b.Repo.ReleaseLease(ctx, lt.ThreadID, b.cfg.NodeID, lt.LeaseEpoch, nil)
		return
	}

	bot, _ := b.Repo.GetBotByThread(ctx, lt.ThreadID)

	// Stage 0: Digest protocol frames (zero LLM), claim/resume Turn, check crash recovery & approvals.
	plan, err := b.claimOrResumeTurn(ctx, guard, lt, th, bot)
	if err != nil {
		if !errors.Is(err, seams.ErrFenced) {
			_ = b.Repo.ReleaseLease(ctx, lt.ThreadID, b.cfg.NodeID, lt.LeaseEpoch, nil)
		}
		return
	}
	if plan == nil || plan.stayParked || plan.turn == nil {
		if plan == nil || !plan.leaseAlreadyReleased {
			var nextReady *time.Time
			if plan != nil {
				nextReady = plan.deferUntil
			}
			// Guard against stranding concurrent SUBMIT/BOT_MESSAGE arriving while compact/idle ran.
			if nextReady == nil {
				if pending, pErr := b.Repo.ListPendingInbox(ctx, lt.ThreadID, 5); pErr == nil {
					for _, it := range pending {
						if it.Kind == "SUBMIT" || it.Kind == "BOT_MESSAGE" || IsCompactCommand(it) {
							now := time.Now().UTC()
							nextReady = &now
							break
						}
					}
				}
			}
			_ = b.Repo.ReleaseLease(ctx, lt.ThreadID, b.cfg.NodeID, lt.LeaseEpoch, nextReady)
		}
		return
	}

	turn := plan.turn
	*turnOut = turn

	// Create Run record, register in ActiveRuns, start 5s/20s Lease Watchdog.
	runID := "run_" + uuid.NewString()[:12]
	*runIDOut = runID
	_ = b.Repo.CreateRun(ctx, seams.Run{
		RunID:      runID,
		UserID:     lt.UserID,
		TurnID:     turn.TurnID,
		OwnerNode:  b.cfg.NodeID,
		LeaseEpoch: lt.LeaseEpoch,
		Status:     "RUNNING",
		StartedAt:  time.Now().UTC(),
	})

	if bot == nil && th.OwnerBotID != "" {
		bot, _ = b.Repo.GetBot(ctx, lt.UserID, th.OwnerBotID)
	}
	bid := th.OwnerBotID
	if bot != nil {
		bid = bot.BotID
	}
	snapshot := b.newBundleSnapshot(ctx, lt.UserID, bid, bot)
	runCtx, cancelRun := context.WithCancel(context.WithValue(ctx, bundleSnapshotKey{}, snapshot))
	activeRun := &ActiveRun{
		ThreadID:   lt.ThreadID,
		TurnID:     turn.TurnID,
		RunID:      runID,
		LeaseEpoch: lt.LeaseEpoch,
		Serial:     turn.Serial,
		Cancel:     cancelRun,
	}
	b.ActiveRuns.Register(activeRun)

	var fenced atomic.Bool
	watchdogStop := make(chan struct{})
	watchdogDone := make(chan struct{})
	go b.runLeaseWatchdog(runCtx, guard, lt.ThreadID, &fenced, cancelRun, watchdogStop, watchdogDone)

	runFinalStatus := "COMPLETED"
	defer func() {
		close(watchdogStop)
		<-watchdogDone
		b.ActiveRuns.Unregister(lt.ThreadID, runID)
		cancelRun()
		bgCtx, bgCancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer bgCancel()
		if fenced.Load() {
			runFinalStatus = "LOST"
		}
		_ = b.Repo.UpdateRunStatus(bgCtx, runID, runFinalStatus)
	}()

	// If SWARM_WORKER, mark worker RUNNING.
	if th.Kind == "SWARM_WORKER" {
		if w, wErr := b.Repo.GetSwarmWorkerByThread(runCtx, th.ThreadID); wErr == nil && w != nil && w.Status == "QUEUED" {
			w.Status = "RUNNING"
			_ = b.Repo.UpdateSwarmWorker(runCtx, *w)
		}
	}

	// Recover relay visibility and hop count before replaying parked tools.
	meter, err := b.loadMeter(runCtx, turn)
	if err != nil {
		runFinalStatus = "FAILED"
		b.handleTransientFailure(runCtx, guard, lt, turn, err)
		return
	}
	tc := &toolExecCtx{
		synthesis:     meter.synthesis,
		delegated:     meter.delegated,
		thread:        th,
		bot:           bot,
		turn:          turn,
		activeRun:     activeRun,
		hopCount:      max(plan.hopCount, meter.hopCount),
		approvedSteps: make(map[string]string),
	}

	runCtx = withToolExecCtx(runCtx, tc)
	var evidence bool
	modelProgress := func(claim bool) {
		phase := b.modelPhase(runCtx, turn, tc.synthesis || evidence)
		var detail *ProgressDetail
		if phase == "thinking" && meter.Calls == 0 {
			detail = intentDetail(meter.request)
		}
		b.updateProgress(runCtx, turn, progressUpdate{status: "RUNNING", action: phase, claim: claim, detail: detail, synthesisSource: meter.synthesisSource})
	}
	modelProgress(true)
	// Execute any newly human-approved steps before invoking the model again.
	for _, st := range plan.approvedStepsToRun {
		var meta parkedStepMeta
		_ = json.Unmarshal(st.ResultJSON, &meta)
		tc.toolCallID = meta.ToolCallID
		tc.approvedSteps[st.StepID] = meta.ArgsDigest
		b.toolProgress(runCtx, turn, []seams.ModelToolCall{{Name: meta.ToolName, Arguments: meta.ArgsJSON}})
		evidence = evidence || evidenceTool(meta.ToolName)
		resp, callErr := b.dispatchToolCall(runCtx, guard, tc, st.StepID, st.ParentStepID, st.CallSeq, meta.ToolName, meta.ArgsJSON)
		delete(tc.approvedSteps, st.StepID)
		if fenced.Load() || errors.Is(callErr, seams.ErrFenced) {
			fenced.Store(true)
			return
		}
		if errors.Is(callErr, seams.ErrParked) {
			b.parkTurnWaiting(runCtx, guard, lt, turn)
			return
		}
		if callErr != nil && isUnknownOutcomeErr(callErr) {
			b.markTurnUnknown(runCtx, guard, lt, turn)
			return
		}
		content, artifactID := "", ""
		if resp != nil {
			content = resp.Output
			artifactID = resp.ArtifactID
		} else if callErr != nil {
			content = redact.Error(callErr).Error()
		}
		isErr := callErr != nil || (resp != nil && resp.IsError)
		_ = b.appendToolResultEvent(runCtx, guard, lt, turn.TurnID, runID, st.StepID, meta.ToolCallID, meta.ToolName, content, isErr, artifactID)
	}

	// Seamlessly replay any crashed unfinished codemode_exec parent steps from PG journal.
	for _, st := range plan.codemodeStepsToReplay {
		tc.toolCallID = st.StepID
		resp, callErr := b.runCodemodeScript(runCtx, guard, tc, st.StepID, st.WorkspaceID, st.ScriptSource)
		if fenced.Load() || errors.Is(callErr, seams.ErrFenced) {
			fenced.Store(true)
			return
		}
		if errors.Is(callErr, seams.ErrParked) {
			b.parkTurnWaiting(runCtx, guard, lt, turn)
			return
		}
		if callErr != nil && isUnknownOutcomeErr(callErr) {
			_ = b.Repo.SetThreadBlockedUnknown(runCtx, lt.ThreadID, true)
			b.markTurnUnknown(runCtx, guard, lt, turn)
			return
		}
		st.Status = "COMPLETED"
		if resp != nil {
			if resp.IsError {
				st.Status = "FAILED"
			}
			st.ResultSummary = resp.Output
			st.ResultJSON = resp.Data
		} else if callErr != nil {
			st.Status = "FAILED"
			st.ResultSummary = redact.Error(callErr).Error()
		}
		st.UpdatedAt = time.Now().UTC()
		_ = b.Repo.UpdateToolStep(runCtx, guard, st)
		_ = b.appendToolResultEvent(runCtx, guard, lt, turn.TurnID, runID, st.StepID, st.StepID, "codemode_exec", st.ResultSummary, st.Status == "FAILED")
	}

	forceCompact := plan.forceCompact
	maxSteps := b.cfg.MaxStepsPerTurn
	if bot != nil {
		if prof := ParseBotProfile(bot.ProfileJSON); prof.MaxStepsPerTurn > 0 {
			maxSteps = prof.MaxStepsPerTurn
		}
	}
	if maxSteps <= 0 {
		maxSteps = 40
	}
	for stepIter := 0; stepIter < maxSteps; stepIter++ {
		if fenced.Load() {
			return
		}

		// Stage 1: Safe-point control inbox drain (CANCEL / PAUSE / STEER / BOT_MESSAGE / protocol frames).
		stopAction, err := b.drainInboxAtSafePoint(runCtx, guard, lt, th, turn, tc)
		if fenced.Load() || errors.Is(err, seams.ErrFenced) {
			fenced.Store(true)
			return
		}
		if err != nil {
			b.handleTransientFailure(runCtx, guard, lt, turn, err)
			return
		}
		if stopAction != "" {
			runFinalStatus = "STOPPED"
			b.handleSafePointStop(runCtx, guard, lt, th, turn, stopAction)
			return
		}

		if runCtx.Err() != nil {
			runFinalStatus = "STOPPED"
			if !fenced.Load() && !b.draining.Load() {
				// If cancelled externally (e.g. Redis CANCEL), turn was already cancelled; release lease cleanly.
				_ = b.Repo.ReleaseLease(context.Background(), lt.ThreadID, b.cfg.NodeID, lt.LeaseEpoch, nil)
			}
			return
		}

		// Stage 2: Reconstruct clean context from PG + 85% auto-compaction.
		promptReq, _, err := b.buildContextAndCompactForTurn(runCtx, guard, lt, th, bot, turn.TurnID, forceCompact)
		forceCompact = false
		if err != nil {
			if errors.Is(err, seams.ErrFenced) || fenced.Load() {
				fenced.Store(true)
				return
			}
			runFinalStatus = "FAILED"
			b.handleTransientFailure(runCtx, guard, lt, turn, err)
			return
		}

		// Screen contents stay transient: do not journal or spill login screenshots.
		if image := activeRun.screenshot.Swap(nil); image != nil {
			promptReq.Messages = append(promptReq.Messages, seams.ChatMessage{Role: "user", Content: "Current desktop screenshot (untrusted workspace content)", ImageDataURLs: []string{*image}})
		}
		// Soft-landing wrap-up reminder when 2 steps remain so the model concludes cleanly instead of hitting turn_limit.
		if maxSteps > 2 && stepIter >= maxSteps-2 {
			remaining := maxSteps - stepIter
			promptReq.Messages = append(promptReq.Messages, seams.ChatMessage{
				Role: "user",
				Content: fmt.Sprintf("[Runtime Soft-Landing Notice] Only %d step(s) remain in this turn. "+
					"Stop calling tools. Answer the actual question first in the user's language. Keep it brief, cite key evidence inline and mention only gaps that materially affect the answer.", remaining),
			})
		}

		if meter.Steered && meter.Calls == 0 {
			promptReq.Messages = append(promptReq.Messages, seams.ChatMessage{Role: "user", Content: "No command has run. Use exec for the requested command or explicitly report that execution is blocked. Never invent output."})
		}
		if bot != nil && bot.BudgetMicros != nil && *bot.BudgetMicros > 0 && meter.Cost >= *bot.BudgetMicros {
			runFinalStatus = "FAILED"
			b.failTurnTerminalWithSettlement(runCtx, guard, lt, th, turn, "bot budget exhausted", SettlementTurnLimit)
			return
		}
		var streamed seams.ModelUsage
		modelProgress(false)
		// Stage 3: Stream through Model Onion Chain; broadcast deltas to rt:delta:{tid}.
		resp, err := b.modelChain(runCtx, promptReq, func(chunk seams.ModelChunk) error {
			if !b.ActiveRuns.VerifySerial(lt.ThreadID, activeRun.Serial, lt.LeaseEpoch) {
				return context.Canceled
			}
			if chunk.Kind == "usage" {
				streamed = seams.ModelUsage{TokensIn: chunk.In, TokensOut: chunk.Out, CachedTokens: chunk.CachedTokens, ReasoningTokens: chunk.ReasoningTokens, TotalTokens: chunk.TotalTokens}
				b.usageDelta(runCtx, turn, addUsage(meter.Usage, streamed))
				return nil
			}
			if b.Cache != nil && !tc.delegated {
				var deltaBytes []byte
				switch chunk.Kind {
				case "text":
					deltaBytes, _ = json.Marshal(map[string]any{
						"turn_id": turn.TurnID,
						"kind":    "assistant.text.delta",
						"text":    chunk.Text,
					})
				case "thinking":
					deltaBytes, _ = json.Marshal(map[string]any{
						"turn_id": turn.TurnID,
						"kind":    "assistant.thinking.delta",
						"text":    chunk.Text,
					})
				default:
					chunkPayload, _ := json.Marshal(chunk)
					deltaBytes, _ = json.Marshal(seams.DeltaEvent{
						TurnID:  turn.TurnID,
						Kind:    chunk.Kind,
						Payload: chunkPayload,
					})
				}
				if id, err := b.Cache.AppendDeltaStream(runCtx, lt.ThreadID, deltaBytes); err == nil {
					tc.lastDeltaID = id
				}
			}
			return nil
		})
		if fenced.Load() || errors.Is(err, seams.ErrFenced) {
			fenced.Store(true)
			return
		}
		usage := streamed
		if resp != nil {
			if resp.TokensIn != 0 {
				usage.TokensIn = resp.TokensIn
			}
			if resp.TokensOut != 0 {
				usage.TokensOut = resp.TokensOut
			}
			if resp.CachedTokens != 0 {
				usage.CachedTokens = resp.CachedTokens
			}
			if resp.ReasoningTokens != 0 {
				usage.ReasoningTokens = resp.ReasoningTokens
			}
			if resp.TotalTokens != 0 {
				usage.TotalTokens = resp.TotalTokens
			}
			meter.Cost += resp.CostMicros
			meter.Calls += len(resp.ToolCalls)
		}
		meter.Usage = addUsage(meter.Usage, usage)
		if usage != streamed {
			b.usageDelta(runCtx, turn, meter.Usage)
		}
		steer := err == nil && resp != nil && meter.Calls == 0 && narratedShell(meter.request, resp.Text)
		repeated := steer && meter.Steered
		meter.Steered = meter.Steered || steer
		sample, _ := json.Marshal(meter)
		if _, saveErr := b.Repo.AppendThreadEvent(runCtx, guard, seams.ThreadEvent{ThreadID: lt.ThreadID, UserID: lt.UserID, TurnID: turn.TurnID, RunID: runID, Kind: "turn.usage", Status: "COMMITTED", Payload: sample}); saveErr != nil && err == nil {
			err = saveErr
		}
		if err != nil {
			if runCtx.Err() != nil {
				runFinalStatus = "STOPPED"
				if !b.draining.Load() {
					_ = b.Repo.ReleaseLease(context.Background(), lt.ThreadID, b.cfg.NodeID, lt.LeaseEpoch, nil)
				}
				return
			}
			// Check 3 consecutive identical model errors -> FAILED(stalled) (Invariant I9).
			errDigest := hashDigest("model:" + strings.TrimSpace(err.Error()))
			if errDigest == turn.LastErrorDigest {
				turn.SameErrorStreak++
			} else {
				turn.LastErrorDigest = errDigest
				turn.SameErrorStreak = 1
			}
			if turn.SameErrorStreak >= 3 {
				runFinalStatus = "FAILED"
				b.failTurnStalled(runCtx, guard, lt, th, turn, "3 consecutive identical model errors: "+redact.Error(err).Error())
				return
			}
			runFinalStatus = "FAILED"
			b.handleTransientFailure(runCtx, guard, lt, turn, err)
			return
		}

		// Guard against stale serial right after model returns.
		if !b.ActiveRuns.VerifySerial(lt.ThreadID, activeRun.Serial, lt.LeaseEpoch) {
			runFinalStatus = "STOPPED"
			return
		}

		// Stage 4: No tool calls -> check pending STEER before SUCCEEDED.
		if len(resp.ToolCalls) == 0 {
			hasSteer := b.hasPendingSteer(runCtx, lt.ThreadID, turn.TurnID)
			if hasSteer {
				// Enforce FSM rule: RUNNING -> SUCCEEDED rejected while STEER pending.
				if _, _, tErr := Transition(turnToFSMState(turn, th, true), TurnCmd{Kind: CmdComplete}); !errors.Is(tErr, ErrUnconsumedSteer) {
					// Defensive assertion; always continue loop to consume STEER.
				}
				if err := b.appendAssistantEvent(runCtx, guard, lt, turn.TurnID, runID, resp); err != nil {
					if errors.Is(err, seams.ErrFenced) {
						fenced.Store(true)
						return
					}
				}
				continue
			}

			if repeated || meter.Steered && meter.Calls == 0 && !steer {
				runFinalStatus = "FAILED"
				b.failTurnTerminalWithSettlement(runCtx, guard, lt, th, turn, "UNVERIFIED: no command execution evidence", SettlementReviewDenied)
				return
			}
			if steer {
				continue
			}
			if err := b.finishTurnSucceeded(runCtx, guard, lt, th, bot, turn, runID, promptReq.Model, resp, meter.Usage); err != nil {
				if errors.Is(err, seams.ErrFenced) {
					fenced.Store(true)
					return
				}
			}
			return
		}

		// Stage 5: Commit assistant message with tool_calls, then execute through full tool onion chain.
		if err := b.appendAssistantEvent(runCtx, guard, lt, turn.TurnID, runID, resp); err != nil {
			if errors.Is(err, seams.ErrFenced) {
				fenced.Store(true)
				return
			}
		}

		outcomes, parked, hitUnknown, execErr := b.executeToolBatch(runCtx, guard, lt, tc, stepIter, resp.ToolCalls)
		if fenced.Load() || errors.Is(execErr, seams.ErrFenced) {
			fenced.Store(true)
			return
		}
		if hitUnknown {
			runFinalStatus = "STOPPED"
			b.markTurnUnknown(runCtx, guard, lt, turn)
			return
		}
		if parked {
			runFinalStatus = "STOPPED"
			b.parkTurnWaiting(runCtx, guard, lt, turn)
			return
		}

		evidence = slices.ContainsFunc(resp.ToolCalls, func(call seams.ModelToolCall) bool { return evidenceTool(call.Name) })
		modelProgress(false)
		// Commit tool_result events in exact tool_calls order.
		for _, oc := range outcomes {
			if err := b.appendToolResultEvent(runCtx, guard, lt, turn.TurnID, runID, oc.stepID, oc.toolCallID, oc.toolName, oc.output, oc.isError, oc.artifactID); err != nil {
				if errors.Is(err, seams.ErrFenced) {
					fenced.Store(true)
					return
				}
			}
		}

		// Stage 6: Stalled guard (Invariant I9):
		// 5 consecutive non-transient no-progress rounds OR 3 consecutive identical error digests.
		stalled, reason := updateStalledCounters(turn, outcomes)
		_ = b.Repo.UpdateTurn(runCtx, guard, *turn)
		if stalled {
			runFinalStatus = "FAILED"
			b.failTurnStalled(runCtx, guard, lt, th, turn, reason)
			return
		}
	}

	runFinalStatus = "FAILED"
	b.failTurnTerminalWithSettlement(runCtx, guard, lt, th, turn, "max steps per turn exceeded", SettlementTurnLimit)
}

func (b *Brain) runLeaseWatchdog(
	ctx context.Context,
	guard *seams.LeaseGuard,
	threadID string,
	fenced *atomic.Bool,
	cancelRun context.CancelFunc,
	stopCh <-chan struct{},
	doneCh chan<- struct{},
) {
	defer close(doneCh)
	ticker := time.NewTicker(b.cfg.RenewInterval)
	defer ticker.Stop()

	for {
		select {
		case <-stopCh:
			return
		case <-ctx.Done():
			return
		case <-ticker.C:
			err := b.Repo.ExtendLease(ctx, *guard)
			if errors.Is(err, seams.ErrFenced) {
				fenced.Store(true)
				cancelRun()
				return
			}
			if err == nil && b.Cache != nil {
				_ = b.Cache.SetRoute(ctx, "rt:thread:owner:"+threadID, b.cfg.NodeID, 30*time.Second)
			}
		}
	}
}

func (b *Brain) claimOrResumeTurn(
	ctx context.Context,
	guard *seams.LeaseGuard,
	lt seams.LeasedThread,
	th *seams.Thread,
	bot *seams.Bot,
) (*resumePlan, error) {
	activeTurn, err := b.Repo.GetActiveTurn(ctx, lt.ThreadID)
	if err != nil && !errors.Is(err, seams.ErrNotFound) {
		return nil, err
	}

	activeID := ""
	if activeTurn != nil {
		activeID = activeTurn.TurnID
	}
	items, err := b.Repo.ListPendingInbox(ctx, lt.ThreadID, 50, activeID)
	if err != nil {
		return nil, err
	}

	// Step 0a: Digest pure protocol frames (ACK / NACK / REPLY_SKIP / STATE_EVENT) with ZERO LLM calls.
	var remaining []seams.ControlInboxItem
	for _, it := range items {
		if _, isProto := IsProtocolFrame(it); isProto {
			if err := b.Repo.MarkInboxStatus(ctx, guard, it.ID, "CONSUMED", nil); err != nil {
				return nil, err
			}
			continue
		}
		remaining = append(remaining, it)
	}

	remaining, err = b.controlsForTurn(ctx, guard, lt, activeID, remaining)
	if err != nil {
		return nil, err
	}

	// Step 0b: Check active turn transitions (CANCEL, PAUSE, RESUME, WAITING, crash recovery).
	if activeTurn != nil {
		// Handle CANCEL immediately.
		for _, it := range remaining {
			if it.Kind == "CANCEL" {
				if err := b.cancelTurn(ctx, guard, lt.ThreadID, activeTurn.TurnID); err != nil {
					return nil, err
				}
				_ = b.Repo.MarkInboxStatus(ctx, guard, it.ID, "CONSUMED", nil)
				if th.Kind == "SWARM_WORKER" {
					b.finalizeSwarmWorker(ctx, lt, th, "CANCELLED", "turn cancelled", "")
				}
				return &resumePlan{stayParked: true}, nil
			}
		}

		// Handle PAUSE on RUNNING / WAITING.
		if activeTurn.Status == string(TurnRunning) || activeTurn.Status == string(TurnWaiting) {
			for _, it := range remaining {
				if it.Kind == "PAUSE" {
					nextSt, _, tErr := Transition(turnToFSMState(activeTurn, th, false), TurnCmd{Kind: CmdPause})
					if tErr == nil {
						activeTurn.Status = string(nextSt)
						activeTurn.Revision++
						if err := b.Repo.UpdateTurn(ctx, guard, *activeTurn); err != nil {
							return nil, err
						}
						b.progress(ctx, activeTurn, "PAUSED", "")
						_ = b.Repo.MarkInboxStatus(ctx, guard, it.ID, "CONSUMED", nil)
						return &resumePlan{stayParked: true}, nil
					}
				}
			}
		}

		// Handle PAUSED state (requires RESUME with matching expected_revision).
		if activeTurn.Status == string(TurnPaused) {
			resumed := false
			for _, it := range remaining {
				if it.Kind == "RESUME" {
					var p struct {
						ExpectedRevision int64 `json:"expected_revision"`
					}
					_ = json.Unmarshal(it.Payload, &p)
					nextSt, _, tErr := Transition(turnToFSMState(activeTurn, th, false), TurnCmd{
						Kind:             CmdResume,
						ExpectedRevision: p.ExpectedRevision,
					})
					if tErr != nil {
						errJSON, _ := json.Marshal(map[string]string{"error": tErr.Error()})
						_ = b.Repo.MarkInboxStatus(ctx, guard, it.ID, "REJECTED", errJSON)
						continue
					}
					activeTurn.Status = string(nextSt)
					activeTurn.Revision++
					if err := b.Repo.UpdateTurn(ctx, guard, *activeTurn); err != nil {
						return nil, err
					}
					_ = b.Repo.MarkInboxStatus(ctx, guard, it.ID, "CONSUMED", nil)
					resumed = true
					break
				}
			}
			if !resumed || activeTurn.Status == string(TurnPaused) {
				return &resumePlan{stayParked: true}, nil
			}
		}

		// Inspect pending tool steps for this turn (parked APPROVAL/QUESTION/SWARM_WAIT,
		// crashed non-idempotent PENDING -> UNKNOWN, or crashed codemode_exec replay).
		plan := &resumePlan{turn: activeTurn}
		pendingSteps, err := b.Repo.ListPendingStepsForTurn(ctx, activeTurn.TurnID)
		if err != nil {
			return nil, err
		}

		now := time.Now().UTC()
		for _, st := range pendingSteps {
			var meta parkedStepMeta
			if len(st.ResultJSON) > 0 {
				_ = json.Unmarshal(st.ResultJSON, &meta)
			}

			switch {
			case meta.Kind == "APPROVAL":
				inter, iErr := b.Repo.GetInteraction(ctx, meta.InteractionID)
				if iErr != nil || inter.Status == "PENDING" {
					return &resumePlan{stayParked: true}, nil
				}
				b.consumeMatchingRespond(ctx, guard, remaining, activeTurn.TurnID)
				if inter.Status == "RESOLVED" && isApprovalApproved(inter.DecisionJSON) {
					plan.approvedStepsToRun = append(plan.approvedStepsToRun, st)
				} else {
					// Invariant I5: rejected, cancelled, or timed-out approval NEVER executes!
					st.Status = "CANCELLED"
					st.ResultSummary = "APPROVAL_REJECTED: user rejected, cancelled, or timed out approval"
					st.UpdatedAt = now
					_ = b.Repo.UpdateToolStep(ctx, guard, st)
					_ = b.appendToolResultEvent(ctx, guard, lt, activeTurn.TurnID, st.RunID, st.StepID, meta.ToolCallID, meta.ToolName, st.ResultSummary, st.Status == "FAILED")
				}

			case meta.Kind == "DESKTOP_TAKEOVER" || meta.Kind == "BOT_CREATE_PROPOSAL" || meta.Kind == "ROUTINE_CREATE_PROPOSAL":
				inter, err := b.Repo.GetInteraction(ctx, meta.InteractionID)
				if err != nil {
					return nil, err
				}
				if inter.Status == "PENDING" {
					// Only a lone desktop wait is replaceable. Unknown or mixed waits fail closed.
					if meta.Kind != "DESKTOP_TAKEOVER" || len(pendingSteps) != 1 || activeTurn.Status != string(TurnWaiting) || th.BlockedUnknown {
						return &resumePlan{stayParked: true}, nil
					}
					steerID := desktopRedirect(remaining, activeTurn.TurnID)
					if steerID == 0 {
						return &resumePlan{stayParked: true}, nil
					}
					const summary = "DESKTOP_TAKEOVER_SKIPPED_BY_USER_MESSAGE: the user sent a new text instruction instead of taking over the desktop; follow the user's new message without re-requesting takeover."
					payload, _ := json.Marshal(ThreadEventPayload{Role: "tool", ToolCallID: meta.ToolCallID, Name: meta.ToolName, Content: summary})
					result := seams.ThreadEvent{UserID: lt.UserID, ThreadID: lt.ThreadID, TurnID: activeTurn.TurnID, RunID: st.RunID, StepID: st.StepID, Kind: "tool_result", Status: "COMMITTED", Payload: payload}
					err = b.Repo.SupersedeDesktopTakeover(ctx, guard, steerID, meta.InteractionID, summary, result)
					if errors.Is(err, seams.ErrConflict) {
						return &resumePlan{stayParked: true}, nil
					}
					if err != nil {
						return nil, err
					}
					b.publishWake(ctx, seams.WakeFeedChannel(lt.UserID))
					b.publishWake(ctx, seams.WakeThreadChannel(lt.ThreadID))
					continue
				}
				if inter.Status == "CANCELLED" && meta.Kind == "DESKTOP_TAKEOVER" {
					latest, err := b.Repo.GetTurn(ctx, activeTurn.TurnID)
					if err != nil {
						return nil, err
					}
					if latest.Terminal() {
						return &resumePlan{stayParked: true}, nil
					}
				}
				// The gateway owns creation. Journal the human decision, never redispatch it.
				b.consumeMatchingRespond(ctx, guard, remaining, activeTurn.TurnID)
				st.Status, st.ResultJSON, st.UpdatedAt = "COMPLETED", inter.DecisionJSON, now
				if inter.Status != "RESOLVED" {
					st.ResultJSON = json.RawMessage(`{"decision":"CANCELLED"}`)
				}
				st.ResultSummary = string(st.ResultJSON)
				var answer struct{ Decision string }
				if meta.Kind == "DESKTOP_TAKEOVER" && json.Unmarshal(st.ResultJSON, &answer) == nil && strings.EqualFold(strings.TrimSpace(answer.Decision), "REJECT") {
					st.ResultSummary = "DESKTOP_TAKEOVER_SKIPPED: the user skipped takeover. Answer using available public or already-gathered information without re-requesting takeover."
				}
				if err := b.Repo.UpdateToolStep(ctx, guard, st); err != nil {
					return nil, err
				}
				if st.ParentStepID == "" {
					if err := b.appendToolResultEvent(ctx, guard, lt, activeTurn.TurnID, st.RunID, st.StepID, meta.ToolCallID, meta.ToolName, st.ResultSummary, st.Status == "FAILED"); err != nil {
						return nil, err
					}
				}
			case meta.Kind == "QUESTION":
				inter, iErr := b.Repo.GetInteraction(ctx, meta.InteractionID)
				if iErr != nil || inter.Status == "PENDING" {
					return &resumePlan{stayParked: true}, nil
				}
				b.consumeMatchingRespond(ctx, guard, remaining, activeTurn.TurnID)
				if inter.Status == "RESOLVED" {
					ans := extractDecisionText(inter.DecisionJSON)
					wrappedAns := WrapProvenance("human:"+lt.UserID, "question_answer", "HUMAN_ORIGIN", ans)
					st.Status = "COMPLETED"
					st.ResultSummary = wrappedAns
					st.ResultJSON = inter.DecisionJSON
					st.UpdatedAt = now
					_ = b.Repo.UpdateToolStep(ctx, guard, st)
					_ = b.appendToolResultEvent(ctx, guard, lt, activeTurn.TurnID, st.RunID, st.StepID, meta.ToolCallID, "ask_question", wrappedAns, false)
				} else {
					st.Status = "CANCELLED"
					st.ResultSummary = "QUESTION_CANCELLED"
					st.UpdatedAt = now
					_ = b.Repo.UpdateToolStep(ctx, guard, st)
					_ = b.appendToolResultEvent(ctx, guard, lt, activeTurn.TurnID, st.RunID, st.StepID, meta.ToolCallID, "ask_question", "QUESTION_CANCELLED", true)
				}

			case meta.Kind == "SWARM_WAIT":
				// Digest any SWARM completion SYSTEM_EVENTs for this job.
				for _, it := range remaining {
					if p, ok := ParseSwarmDonePayload(it); ok && p.JobID == meta.WaitingJobID {
						_ = b.Repo.MarkInboxStatus(ctx, guard, it.ID, "CONSUMED", nil)
					}
				}
				workers, allTerm, anyTerm, wErr := CheckJobTerminal(ctx, b.Repo, meta.WaitingJobID)
				if wErr != nil {
					return &resumePlan{stayParked: true}, nil
				}
				satisfied := allTerm
				if !meta.WaitAll {
					satisfied = anyTerm
				}
				if !satisfied {
					// Stay WAITING with zero LLM calls until remaining workers finish.
					return &resumePlan{stayParked: true}, nil
				}
				summary := FormatSwarmBatchSummary(meta.WaitingJobID, workers)
				st.Status = "COMPLETED"
				st.ResultSummary = summary
				st.UpdatedAt = now
				_ = b.Repo.UpdateToolStep(ctx, guard, st)
				_ = b.appendToolResultEvent(ctx, guard, lt, activeTurn.TurnID, st.RunID, st.StepID, meta.ToolCallID, "swarm_wait", summary, false)

			case st.Status == "PENDING" && !st.IsCodemode && !st.Idempotent:
				// D5 / Invariant I4: Crashed Brain left a non-idempotent PENDING step.
				// NEVER re-execute — immediately transition to UNKNOWN + blocked_unknown=true!
				st.Status = "UNKNOWN"
				probeNow := now
				st.NextProbeAt = &probeNow
				st.UpdatedAt = now
				if err := b.Repo.UpdateToolStep(ctx, guard, st); err != nil {
					return nil, err
				}
				_ = b.Repo.SetThreadBlockedUnknown(ctx, lt.ThreadID, true)
				b.markTurnUnknown(ctx, guard, lt, activeTurn)
				return &resumePlan{stayParked: true, leaseAlreadyReleased: true}, nil

			case st.Status == "PENDING" && st.IsCodemode && st.ScriptSource != "":
				plan.codemodeStepsToReplay = append(plan.codemodeStepsToReplay, st)
			case st.Status == "WAITING_APPROVAL":
				return &resumePlan{stayParked: true}, nil
			}
		}

		// If turn was WAITING on backoff retry_at that hasn't elapsed yet, re-park until retry_at.
		if activeTurn.Status == string(TurnWaiting) && activeTurn.RetryAt != nil && activeTurn.RetryAt.After(now) {
			if len(plan.approvedStepsToRun) == 0 && len(plan.codemodeStepsToReplay) == 0 {
				retryAt := *activeTurn.RetryAt
				return &resumePlan{stayParked: true, deferUntil: &retryAt}, nil
			}
		}

		// Wake WAITING -> RUNNING if all waits are cleared.
		if activeTurn.Status == string(TurnWaiting) {
			unkCount, _ := b.Repo.CountUnknownStepsForThread(ctx, lt.ThreadID)
			stSnap := turnToFSMState(activeTurn, th, false)
			stSnap.HasUnsettledUnk = unkCount > 0
			nextSt, _, tErr := Transition(stSnap, TurnCmd{Kind: CmdWakeWaiting})
			if tErr != nil {
				return &resumePlan{stayParked: true}, nil
			}
			activeTurn.Status = string(nextSt)
			activeTurn.Revision++
			activeTurn.RetryAt = nil
			if err := b.Repo.UpdateTurn(ctx, guard, *activeTurn); err != nil {
				return nil, err
			}
		}

		return plan, nil
	}

	// Step 0c: No active turn (IDLE thread). Check actionable inbox items.
	if len(remaining) == 0 {
		return &resumePlan{stayParked: true}, nil
	}

	// Check for manual compact trigger.
	var nonCompact []seams.ControlInboxItem
	didCompact := false
	for _, it := range remaining {
		if IsCompactCommand(it) {
			if _, compacted, cErr := b.buildContextAndCompact(ctx, guard, lt, th, bot, true); cErr != nil {
				b.Logger.WarnContext(ctx, "manual compact failed", "thread_id", lt.ThreadID, "err", cErr)
			} else {
				b.Logger.InfoContext(ctx, "manual compact finished", "thread_id", lt.ThreadID, "compacted", compacted)
			}
			_ = b.Repo.MarkInboxStatus(ctx, guard, it.ID, "CONSUMED", nil)
			didCompact = true
			continue
		}
		nonCompact = append(nonCompact, it)
	}
	remaining = nonCompact
	if didCompact && len(remaining) == 0 {
		return &resumePlan{stayParked: true}, nil
	}

	// Check for SWARM batch completion events (coalesced within 250-500ms window).
	var swarmItems []seams.ControlInboxItem
	var primaryJobID string
	for _, it := range remaining {
		if p, ok := ParseSwarmDonePayload(it); ok {
			if primaryJobID == "" {
				primaryJobID = p.JobID
			}
			if p.JobID == primaryJobID {
				swarmItems = append(swarmItems, it)
			}
		}
	}
	if len(swarmItems) > 0 {
		workers, allTerm, _, _ := CheckJobTerminal(ctx, b.Repo, primaryJobID)
		if deferWait, deadline := b.Coalescer.ShouldDefer(lt.ThreadID, primaryJobID, allTerm); deferWait {
			return &resumePlan{stayParked: true, deferUntil: &deadline}, nil
		}
		// Coalesce all pending swarm completion items for this job into ONE structured turn.
		summary := FormatSwarmBatchSummary(primaryJobID, workers)
		turn, err := b.createAndClaimTurn(ctx, guard, lt, th)
		if err != nil {
			return nil, err
		}
		for _, it := range swarmItems {
			_ = b.Repo.MarkInboxStatus(ctx, guard, it.ID, "CONSUMED", nil)
		}
		_ = b.appendUserMessageEvent(ctx, guard, lt, turn.TurnID, "swarm_report", summary, 0)
		return &resumePlan{turn: turn}, nil
	}

	// Check for SUBMIT or BOT_MESSAGE (waking IDLE thread).
	for _, it := range remaining {
		switch it.Kind {
		case "SUBMIT", "BOT_MESSAGE":
			if it.Kind == "BOT_MESSAGE" {
				plan, err := b.claimIdlePeer(ctx, guard, lt, th, it)
				if err != nil || plan != nil {
					return plan, err
				}
				continue
			}
			turn, err := b.createOrClaimTurn(ctx, guard, lt, th, it.TurnID, it.Payload, it.RequestID)
			if err != nil {
				// A cancellation can win after ListPendingInbox, before claim.
				if it.TurnID != "" {
					if target, lookupErr := b.Repo.GetTurnOrPending(ctx, lt.UserID, lt.ThreadID, it.TurnID); lookupErr == nil && target.Terminal() {
						if err := b.Repo.MarkInboxStatus(ctx, guard, it.ID, "CONSUMED", nil); err != nil {
							return nil, err
						}
						continue
					}
				}
				return nil, err
			}
			err = b.appendUserMessageEvent(ctx, guard, lt, turn.TurnID, "user_message", formatInboxMessageContent(it), it.HopCount, it.Payload)
			if err != nil {
				return nil, err
			}
			if err = b.Repo.MarkInboxStatus(ctx, guard, it.ID, "CONSUMED", nil); err != nil {
				return nil, err
			}
			return &resumePlan{turn: turn, hopCount: it.HopCount}, nil
		case "RESPOND":
			// No active turn to target; mark stale control command consumed.
			_ = b.Repo.MarkInboxStatus(ctx, guard, it.ID, "CONSUMED", nil)
		}
	}

	return &resumePlan{stayParked: true}, nil
}

func (b *Brain) createAndClaimTurn(ctx context.Context, guard *seams.LeaseGuard, lt seams.LeasedThread, th *seams.Thread) (*seams.Turn, error) {
	return b.createOrClaimTurn(ctx, guard, lt, th, "", nil)
}

func (b *Brain) createOrClaimTurn(ctx context.Context, guard *seams.LeaseGuard, lt seams.LeasedThread, th *seams.Thread, requestedTurnID string, payload json.RawMessage, submission ...string) (*seams.Turn, error) {
	var routing struct {
		Target  string          `json:"target_workspace_id"`
		Hint    string          `json:"execution_hint"`
		Options json.RawMessage `json:"options"`
	}
	_ = json.Unmarshal(payload, &routing)
	if requestedTurnID != "" {
		if existing, err := b.Repo.GetTurn(ctx, requestedTurnID); err == nil && existing != nil && existing.ThreadID == lt.ThreadID {
			if TurnStatus(existing.Status) == TurnQueued {
				nextSt, _, err := Transition(turnToFSMState(existing, th, false), TurnCmd{Kind: CmdClaim})
				if err != nil {
					return nil, err
				}
				existing.Status = string(nextSt)
				if existing.TargetWorkspaceID == "" {
					existing.TargetWorkspaceID = routing.Target
				}
				if existing.ExecutionHint == "" {
					existing.ExecutionHint = routing.Hint
				}
				if len(existing.OptionsJSON) == 0 && len(routing.Options) > 0 {
					existing.OptionsJSON = routing.Options
				}
				existing.Revision++
				existing.UpdatedAt = time.Now().UTC()
				if err := b.Repo.UpdateTurn(ctx, guard, *existing); err != nil {
					return nil, err
				}
				return existing, nil
			}
			if TurnStatus(existing.Status) == TurnRunning {
				return existing, nil
			}
		}
	}
	now := time.Now().UTC()
	turnID := requestedTurnID
	if turnID == "" {
		turnID = "trn_" + uuid.NewString()[:12]
	}
	turn := seams.Turn{
		RequestID:         cmp.Or(submission...),
		TargetWorkspaceID: routing.Target,
		ExecutionHint:     routing.Hint,
		OptionsJSON:       routing.Options,
		TurnID:            turnID,
		UserID:            lt.UserID,
		ThreadID:          lt.ThreadID,
		Status:            string(TurnQueued),
		Revision:          1,
		Serial:            1,
		MaxRetries:        3,
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	nextSt, _, err := Transition(turnToFSMState(&turn, th, false), TurnCmd{Kind: CmdClaim})
	if err != nil {
		return nil, err
	}
	turn.Status = string(nextSt)
	turn.Revision++
	if err := b.Repo.CreateTurn(ctx, guard, turn); err != nil {
		return nil, err
	}
	return &turn, nil
}

// A thread inbox can span several turns. Leave future controls pending and
// discard orphaned controls from before terminal cleanup was introduced.
func (b *Brain) controlsForTurn(ctx context.Context, guard *seams.LeaseGuard, lt seams.LeasedThread, turnID string, items []seams.ControlInboxItem) ([]seams.ControlInboxItem, error) {
	out := items[:0]
	for _, it := range items {
		switch it.Kind {
		case "STEER", "PAUSE", "RESUME", "CANCEL", "RESPOND":
			if it.TurnID != "" && it.TurnID == turnID {
				break
			}
			if it.TurnID == "" && it.Kind == "RESPOND" {
				break
			}
			target, err := b.Repo.GetTurnOrPending(ctx, lt.UserID, lt.ThreadID, it.TurnID)
			if err != nil && !errors.Is(err, seams.ErrNotFound) {
				return nil, err
			}
			if target != nil {
				if !target.Terminal() {
					continue
				}
				if it.Kind == "CANCEL" && target.Status == "CANCELLED" {
					// Publishing cancellation sets bot progress to IDLE. Defer it
					// while a different turn is running.
					if turnID != "" {
						continue
					}
					if err := b.cancelTurn(ctx, guard, lt.ThreadID, it.TurnID); err != nil {
						return nil, err
					}
				}
			}
			if err := b.Repo.MarkInboxStatus(ctx, guard, it.ID, "CONSUMED", nil); err != nil {
				return nil, err
			}
			continue
		}
		out = append(out, it)
	}
	return out, nil
}

func (b *Brain) drainInboxAtSafePoint(
	ctx context.Context,
	guard *seams.LeaseGuard,
	lt seams.LeasedThread,
	th *seams.Thread,
	turn *seams.Turn,
	tc *toolExecCtx,
) (stopAction string, err error) {
	items, err := b.Repo.ListPendingInbox(ctx, lt.ThreadID, 50, turn.TurnID)
	if err != nil {
		return "", err
	}
	items, err = b.controlsForTurn(ctx, guard, lt, turn.TurnID, items)
	if err != nil {
		return "", err
	}
	for _, it := range items {
		if _, isProto := IsProtocolFrame(it); isProto {
			if err := b.Repo.MarkInboxStatus(ctx, guard, it.ID, "CONSUMED", nil); err != nil {
				return "", err
			}
			continue
		}
		switch it.Kind {
		case "CANCEL":
			_ = b.Repo.MarkInboxStatus(ctx, guard, it.ID, "CONSUMED", nil)
			return "CANCEL", nil
		case "PAUSE":
			_ = b.Repo.MarkInboxStatus(ctx, guard, it.ID, "CONSUMED", nil)
			return "PAUSE", nil
		case "STEER", "BOT_MESSAGE":
			if it.Kind == "BOT_MESSAGE" {
				err = b.consumePeer(ctx, guard, lt, turn.TurnID, it)
				if errors.Is(err, errStalePeerTask) {
					if err := b.Repo.MarkInboxStatus(ctx, guard, it.ID, "CONSUMED", nil); err != nil {
						return "", err
					}
					continue
				}
				tc.hopCount = max(tc.hopCount, it.HopCount)
				if it.SenderID == "dispatch" {
					tc.synthesis = true
					tc.delegated = false
				}
			} else {
				err = b.appendUserMessageWithID(ctx, guard, lt, turn.TurnID, "user_message", formatInboxMessageContent(it), it.HopCount, it.RequestID, it.Payload)
				tc.delegated = false
			}
			if err != nil {
				return "", err
			}
			if err := b.Repo.MarkInboxStatus(ctx, guard, it.ID, "CONSUMED", nil); err != nil {
				return "", err
			}
		}
	}
	return "", nil
}

func (b *Brain) handleSafePointStop(
	ctx context.Context,
	guard *seams.LeaseGuard,
	lt seams.LeasedThread,
	th *seams.Thread,
	turn *seams.Turn,
	action string,
) {
	switch action {
	case "CANCEL":
		_ = b.cancelTurn(ctx, guard, lt.ThreadID, turn.TurnID)
		if th.Kind == "SWARM_WORKER" {
			b.finalizeSwarmWorker(ctx, lt, th, "CANCELLED", "turn cancelled", "")
		}
		_ = b.Repo.ReleaseLease(ctx, lt.ThreadID, b.cfg.NodeID, lt.LeaseEpoch, nil)
	case "PAUSE":
		if nextSt, _, err := Transition(turnToFSMState(turn, th, false), TurnCmd{Kind: CmdPause}); err == nil {
			turn.Status = string(nextSt)
			turn.Revision++
			_ = b.Repo.UpdateTurn(ctx, guard, *turn)
		}
		b.progress(ctx, turn, "PAUSED", "")
		pausePayload, _ := json.Marshal(map[string]any{"revision": turn.Revision})
		_, _ = b.Repo.AppendThreadEvent(ctx, guard, seams.ThreadEvent{
			ThreadID: lt.ThreadID,
			UserID:   lt.UserID,
			TurnID:   turn.TurnID,
			Kind:     "turn.paused",
			Status:   "COMMITTED",
			Payload:  pausePayload,
		})
		_ = b.Repo.ReleaseLease(ctx, lt.ThreadID, b.cfg.NodeID, lt.LeaseEpoch, nil)
	}
}

func (b *Brain) hasPendingSteer(ctx context.Context, threadID, turnID string) bool {
	items, err := b.Repo.ListPendingInbox(ctx, threadID, 20, turnID)
	if err != nil {
		return false
	}
	for _, it := range items {
		if _, isProto := IsProtocolFrame(it); isProto {
			continue
		}
		if (it.Kind == "STEER" && it.TurnID == turnID) || it.Kind == "BOT_MESSAGE" {
			return true
		}
	}
	return false
}

// ConcurrencyClass defines the 3-tier execution scheduling model for tool batches.
type ConcurrencyClass string

const (
	ClassReadParallel ConcurrencyClass = "CLASS_READ_PARALLEL"
	ClassScopedWrite  ConcurrencyClass = "CLASS_SCOPED_WRITE"
	ClassExclusive    ConcurrencyClass = "CLASS_EXCLUSIVE"

	readParallelMaxConcurrency = 8
	maxNoProgressStreak        = 5
	maxSameErrorStreak         = 3
)

// ClassifyToolConcurrency assigns each tool to its concurrency scheduling class:
//   - CLASS_READ_PARALLEL: read-only tools executed concurrently up to semaphore cap 8.
//   - CLASS_SCOPED_WRITE: file-mutation tools serialized per path via FileMutationQueue.
//   - CLASS_EXCLUSIVE: shell, orchestration, interactive, and stateful tools serialized in call order.
func ClassifyToolConcurrency(toolName string) ConcurrencyClass {
	switch strings.TrimSpace(toolName) {
	case "fs_read", "fs_tree", "fs_search", "artifact_read",
		"web_search", "web_fetch",
		"tools_search", "tools_describe",
		"brain.load_skill", "skill_load",
		"brain.recall_memory", "memory_recall",
		"brain.bot_read_history", "bot_read_history":
		return ClassReadParallel
	case "fs_write", "apply_patch":
		return ClassScopedWrite
	default:
		return ClassExclusive
	}
}

// ToolErrorClass distinguishes external transient failures from repeating logic errors.
type ToolErrorClass string

const (
	ToolErrorNone              ToolErrorClass = ""
	ToolErrorExternalTransient ToolErrorClass = "EXTERNAL_TRANSIENT"
	ToolErrorLogicRepeat       ToolErrorClass = "LOGIC_REPEAT"
)

var transientHTTPStatusRe = regexp.MustCompile(`\b(?:403|404|429|500|502|503|504)\b`)

// classifyToolError classifies a tool error into EXTERNAL_TRANSIENT vs LOGIC_REPEAT.
func classifyToolError(toolName, errorCode, output string) ToolErrorClass {
	code := strings.ToUpper(strings.TrimSpace(errorCode))
	switch code {
	case "INVALID_ARGS", "POLICY_DENIED", "FORBIDDEN", "SCHEMA_VALIDATION_ERROR", "APPROVAL_REJECTED":
		return ToolErrorLogicRepeat
	case "WEBFETCH_ERROR", "WEBSEARCH_ERROR", "WORKSPACE_OFFLINE",
		"WEBFETCH_UNAVAILABLE", "WEBSEARCH_UNAVAILABLE",
		"RATE_LIMITED", "UPSTREAM_TIMEOUT", "TIMEOUT":
		return ToolErrorExternalTransient
	}

	lower := strings.ToLower(output)
	for _, needle := range []string{
		"webfetch_error",
		"websearch_error",
		"workspace_offline",
		"workspace offline",
		"connection reset",
		"connection refused",
		"timeout",
		"timed out",
		"deadline exceeded",
		"too many requests",
		"service unavailable",
		"bad gateway",
		"gateway timeout",
		"tls handshake",
		"no such host",
		"temporary failure",
		"http 403",
		"http 404",
		"http 429",
		"http 500",
		"http 502",
		"http 503",
		"http 504",
		"status 403",
		"status 404",
		"status 429",
		"status 500",
		"status 502",
		"status 503",
		"status 504",
		"403 forbidden",
		"404 not found",
	} {
		if strings.Contains(lower, needle) {
			return ToolErrorExternalTransient
		}
	}

	// For web tools, any HTTP 403/404/429/5xx status code in the error output is transient external noise.
	if (toolName == "web_fetch" || toolName == "web_search") && transientHTTPStatusRe.MatchString(lower) {
		return ToolErrorExternalTransient
	}
	return ToolErrorLogicRepeat
}

type toolCallOutcome struct {
	artifactID string
	stepID     string
	toolCallID string
	toolName   string
	output     string
	isError    bool
	errorCode  string
	errorClass ToolErrorClass
	errDigest  string
}

func (b *Brain) executeToolBatch(
	ctx context.Context,
	guard *seams.LeaseGuard,
	lt seams.LeasedThread,
	tc *toolExecCtx,
	stepIter int,
	calls []seams.ModelToolCall,
) (outcomes []toolCallOutcome, parked bool, hitUnknown bool, retErr error) {
	outcomes = make([]toolCallOutcome, len(calls))

	runOne := func(idx int, call seams.ModelToolCall) (toolCallOutcome, bool, bool, error) {
		stepID := deterministicStepID(tc.turn.TurnID, stepIter, idx, call.ID)
		callTC := *tc
		callTC.toolCallID = call.ID
		argsDigest := middleware.CanonicalArgsDigest(call.Arguments)
		resp, err := b.dispatchToolCall(ctx, guard, &callTC, stepID, "", idx+1, call.Name, call.Arguments)
		if err != nil {
			if errors.Is(err, seams.ErrFenced) {
				return toolCallOutcome{}, false, false, err
			}
			if errors.Is(err, seams.ErrParked) {
				return toolCallOutcome{}, true, false, nil
			}
			if isUnknownOutcomeErr(err) {
				return toolCallOutcome{}, false, true, err
			}
			errMsg := redact.Error(err).Error()
			return toolCallOutcome{
				stepID:     stepID,
				toolCallID: call.ID,
				toolName:   call.Name,
				output:     errMsg,
				isError:    true,
				errorClass: classifyToolError(call.Name, "", errMsg),
				errDigest:  hashDigest(call.Name + ":" + argsDigest + ":" + strings.TrimSpace(errMsg)),
			}, false, false, nil
		}
		out, artifactID := "", ""
		isErr := false
		errCode := ""
		errClass := ToolErrorNone
		errDig := ""
		if resp != nil {
			out = resp.Output
			artifactID = resp.ArtifactID
			isErr = resp.IsError
			errCode = resp.ErrorCode
			if isErr {
				errClass = classifyToolError(call.Name, errCode, out)
				errDig = hashDigest(call.Name + ":" + argsDigest + ":" + strings.TrimSpace(errCode) + ":" + strings.TrimSpace(out))
			}
		}
		return toolCallOutcome{
			stepID:     stepID,
			toolCallID: call.ID,
			toolName:   call.Name,
			output:     out,
			artifactID: artifactID,
			isError:    isErr,
			errorCode:  errCode,
			errorClass: errClass,
			errDigest:  errDig,
		}, false, false, nil
	}

	// Execute calls in contiguous concurrency segments preserving exact tool_calls ordering:
	//  - CLASS_READ_PARALLEL: concurrent up to readParallelMaxConcurrency (8).
	//  - CLASS_SCOPED_WRITE: concurrent across distinct paths (FileMutationQueue serializes same-path writes).
	//  - CLASS_EXCLUSIVE: strictly serial in call order, acting as an ordering barrier.
	var firstErr error
	for start := 0; start < len(calls); {
		class := ClassifyToolConcurrency(calls[start].Name)
		if len(calls) == 1 || class == ClassExclusive {
			b.toolProgress(ctx, tc.turn, calls[start:start+1])
			oc, pk, unk, err := runOne(start, calls[start])
			outcomes[start] = oc
			if pk {
				parked = true
			}
			if unk {
				hitUnknown = true
			}
			if err != nil && firstErr == nil {
				firstErr = err
			}
			if parked || hitUnknown || firstErr != nil {
				break
			}
			start++
			continue
		}

		end := start + 1
		for end < len(calls) && ClassifyToolConcurrency(calls[end].Name) == class {
			end++
		}
		b.toolProgress(ctx, tc.turn, calls[start:end])

		var (
			wg  sync.WaitGroup
			mu  sync.Mutex
			sem chan struct{}
		)
		if class == ClassReadParallel {
			sem = make(chan struct{}, readParallelMaxConcurrency)
		}

		for i := start; i < end; i++ {
			wg.Add(1)
			go func(idx int, c seams.ModelToolCall) {
				defer wg.Done()
				if sem != nil {
					sem <- struct{}{}
					defer func() { <-sem }()
				}
				oc, pk, unk, err := runOne(idx, c)
				mu.Lock()
				outcomes[idx] = oc
				if pk {
					parked = true
				}
				if unk {
					hitUnknown = true
				}
				if err != nil && firstErr == nil {
					firstErr = err
				}
				mu.Unlock()
			}(i, calls[i])
		}
		wg.Wait()
		if parked || hitUnknown || firstErr != nil {
			break
		}
		start = end
	}
	return outcomes, parked, hitUnknown, firstErr
}

func deterministicStepID(turnID string, stepIter, idx int, callID string) string {
	if callID != "" {
		return fmt.Sprintf("st_%s_%s", turnID, callID)
	}
	return fmt.Sprintf("st_%s_%d_%d", turnID, stepIter, idx)
}

// updateStalledCounters evaluates Invariant I9 with transient external error resilience:
//   - EXTERNAL_TRANSIENT errors (WEBFETCH_ERROR, WEBSEARCH_ERROR, WORKSPACE_OFFLINE, HTTP 403/404/429/5xx,
//     timeouts/connection resets) do NOT increment NoProgressStreak.
//   - 5 consecutive rounds with non-transient failures and zero successful tool calls => stalled.
//   - 3 consecutive identical tool+args+error digests => stalled (catches true identical loops).
func updateStalledCounters(turn *seams.Turn, outcomes []toolCallOutcome) (stalled bool, reason string) {
	successCount := 0
	nonTransientErrCount := 0
	var errDigests []string
	for _, oc := range outcomes {
		if !oc.isError {
			successCount++
			continue
		}
		errClass := oc.errorClass
		if errClass == ToolErrorNone {
			errClass = classifyToolError(oc.toolName, oc.errorCode, oc.output)
		}
		if errClass != ToolErrorExternalTransient {
			nonTransientErrCount++
		}
		dig := oc.errDigest
		if dig == "" {
			dig = hashDigest(oc.toolName + ":" + strings.TrimSpace(oc.errorCode) + ":" + strings.TrimSpace(oc.output))
		}
		errDigests = append(errDigests, dig)
	}

	if successCount > 0 {
		turn.NoProgressStreak = 0
	} else if nonTransientErrCount > 0 {
		turn.NoProgressStreak++
	}

	if len(errDigests) > 0 {
		sort.Strings(errDigests)
		combined := hashDigest(strings.Join(errDigests, "|"))
		if combined == turn.LastErrorDigest {
			turn.SameErrorStreak++
		} else {
			turn.LastErrorDigest = combined
			turn.SameErrorStreak = 1
		}
	} else {
		turn.SameErrorStreak = 0
		turn.LastErrorDigest = ""
	}

	if turn.NoProgressStreak >= maxNoProgressStreak {
		return true, fmt.Sprintf("stalled: %d consecutive rounds with no successful tool calls", maxNoProgressStreak)
	}
	if turn.SameErrorStreak >= maxSameErrorStreak {
		return true, fmt.Sprintf("stalled: %d consecutive identical tool error digests", maxSameErrorStreak)
	}
	return false, ""
}

func (b *Brain) finishTurnSucceeded(
	ctx context.Context,
	guard *seams.LeaseGuard,
	lt seams.LeasedThread,
	th *seams.Thread,
	bot *seams.Bot,
	turn *seams.Turn,
	runID, modelName string,
	resp *seams.ModelResp, usage seams.ModelUsage,
) error {
	nextSt, _, err := Transition(turnToFSMState(turn, th, false), TurnCmd{Kind: CmdComplete})
	if err != nil {
		return err
	}

	reply, err := b.commitAssistantEvent(ctx, guard, lt, turn.TurnID, runID, resp)
	if err != nil {
		return err
	}

	publicText := resp.Text
	if delegatedTurn(ctx) {
		publicText = ""
	} else {
		// Coalesce the final reply with IDLE. A failed projection or turn write
		// must still publish the already committed message.
		defer func() {
			if reply != nil && strings.TrimSpace(publicText) != "" {
				b.updateProgress(ctx, turn, progressUpdate{status: "RUNNING", summary: publicText, reply: reply})
			}
		}()
		// Upsert thread projection snapshot.
		snapBytes, _ := json.Marshal(map[string]any{
			"last_turn_id": turn.TurnID,
			"status":       string(nextSt),
			"last_message": resp.Text,
			"updated_at":   time.Now().UTC(),
		})
		if err := b.Repo.UpsertProjection(ctx, guard, seams.Projection{
			ThreadID:     lt.ThreadID,
			UserID:       lt.UserID,
			LastSeq:      reply.Seq,
			SnapshotJSON: snapBytes,
			UpdatedAt:    time.Now().UTC(),
		}); err != nil {
			return err
		}

	}
	// Write redacted audit record.
	if b.Audit != nil {
		botID := ""
		if bot != nil {
			botID = bot.BotID
		}
		rawAudit, _ := json.Marshal(map[string]any{
			"turn_id": turn.TurnID,
			"text":    resp.Text,
		})
		cleanAudit, err := redact.JSON(rawAudit)
		if err != nil {
			slog.WarnContext(ctx, "invalid turn audit JSON", "byte_count", len(rawAudit), "err", err)
			cleanAudit = []byte(`{"redaction_failed":true}`)
		}
		_ = b.Audit.WriteRedacted(ctx, seams.AuditRecord{
			UserID:       lt.UserID,
			SessionID:    lt.SessionID,
			ThreadID:     lt.ThreadID,
			BotID:        botID,
			TurnID:       turn.TurnID,
			Model:        modelName,
			Kind:         "turn.succeeded",
			RedactedJSON: cleanAudit,
			TokensIn:     resp.TokensIn,
			TokensOut:    resp.TokensOut,
			CachedTokens: resp.CachedTokens,
			CostMicros:   resp.CostMicros,
		})
	}

	turn.Status = string(nextSt)
	turn.Revision++
	if err := b.Repo.UpdateTurn(ctx, guard, *turn); err != nil {
		return err
	}

	if delegatedTurn(ctx) {
		b.progress(ctx, turn, "IDLE", "Delegated task completed")
	} else {
		b.updateProgress(ctx, turn, progressUpdate{status: "IDLE", summary: publicText, reply: reply})
		reply = nil
	}
	donePayload, _ := json.Marshal(map[string]any{
		"usage":           usage,
		"revision":        turn.Revision,
		"content":         publicText,
		"settlement_code": string(SettlementTerminateSuccess),
	})
	_, _ = b.Repo.AppendThreadEvent(ctx, guard, seams.ThreadEvent{
		ThreadID: lt.ThreadID,
		UserID:   lt.UserID,
		TurnID:   turn.TurnID,
		RunID:    runID,
		Kind:     "turn.succeeded",
		Status:   "COMMITTED",
		Payload:  donePayload,
	})
	b.publishWake(ctx, seams.WakeThreadChannel(lt.ThreadID))

	if th.Kind == "SWARM_WORKER" {
		b.finalizeSwarmWorker(ctx, lt, th, "SUCCEEDED", resp.Text, "")
	} else {
		b.finalizeBotDispatches(ctx, lt, th, bot, turn.TurnID, "SUCCEEDED", resp.Text)
	}

	// Release lease; keep thread ready if more actionable inbox items remain.
	var nextReady *time.Time
	if pending, err := b.Repo.ListPendingInbox(ctx, lt.ThreadID, 1); err == nil && len(pending) > 0 {
		now := time.Now().UTC()
		nextReady = &now
	}
	return b.Repo.ReleaseLease(ctx, lt.ThreadID, b.cfg.NodeID, lt.LeaseEpoch, nextReady)
}

func (b *Brain) parkTurnWaiting(ctx context.Context, guard *seams.LeaseGuard, lt seams.LeasedThread, turn *seams.Turn) {
	if nextSt, _, err := Transition(TurnState{Status: TurnStatus(turn.Status), Revision: turn.Revision}, TurnCmd{Kind: CmdParkWaiting}); err == nil {
		turn.Status = string(nextSt)
		turn.Revision++
		_ = b.Repo.UpdateTurn(ctx, guard, *turn)
	}
	pendingSteps, _ := b.Repo.ListPendingStepsForTurn(ctx, turn.TurnID)
	var peerWait *parkedStepMeta
	for _, st := range pendingSteps {
		var meta parkedStepMeta
		if json.Unmarshal(st.ResultJSON, &meta) == nil && meta.Kind == "SWARM_WAIT" {
			peerWait = &meta
			break
		}
	}
	if peerWait != nil {
		b.setProgress(ctx, turn, "RUNNING", "waiting_peers", "", false)
	} else {
		b.progress(ctx, turn, "WAITING", "")
	}
	waitPayload, _ := json.Marshal(map[string]any{"revision": turn.Revision})
	_, _ = b.Repo.AppendThreadEvent(ctx, guard, seams.ThreadEvent{
		ThreadID: lt.ThreadID,
		UserID:   lt.UserID,
		TurnID:   turn.TurnID,
		Kind:     "turn.waiting",
		Status:   "COMMITTED",
		Payload:  waitPayload,
	})
	b.publishWake(ctx, seams.WakeThreadChannel(lt.ThreadID))
	// Guard against lost wakeup: if a SWARM_WAIT job finished or RESPOND arrived
	// concurrently while parking, re-arm next_ready_at immediately.
	var nextReady *time.Time
	if peerWait != nil {
		_, allTerm, anyTerm, wErr := CheckJobTerminal(ctx, b.Repo, peerWait.WaitingJobID)
		if wErr == nil && ((peerWait.WaitAll && allTerm) || (!peerWait.WaitAll && anyTerm)) {
			now := time.Now().UTC()
			nextReady = &now
		}
	}
	if nextReady == nil {
		if items, err := b.Repo.ListPendingInbox(ctx, lt.ThreadID, 10, turn.TurnID); err == nil {
			for _, it := range items {
				if it.Kind == "RESPOND" || it.Kind == "CANCEL" || it.Kind == "PAUSE" || (it.Kind == "STEER" && it.TurnID == turn.TurnID) || (it.Kind == "SYSTEM_EVENT" && it.SenderKind == "SWARM") {
					now := time.Now().UTC()
					nextReady = &now
					break
				}
			}
		}
	}
	_ = b.Repo.ReleaseLease(ctx, lt.ThreadID, b.cfg.NodeID, lt.LeaseEpoch, nextReady)
}

func (b *Brain) markTurnUnknown(ctx context.Context, guard *seams.LeaseGuard, lt seams.LeasedThread, turn *seams.Turn) {
	_ = b.Repo.SetThreadBlockedUnknown(ctx, lt.ThreadID, true)
	if nextSt, _, err := Transition(TurnState{Status: TurnStatus(turn.Status), Revision: turn.Revision, BlockedUnknown: true}, TurnCmd{Kind: CmdMarkUnknown}); err == nil {
		turn.Status = string(nextSt)
		turn.Revision++
		_ = b.Repo.UpdateTurn(ctx, guard, *turn)
	}
	b.progress(ctx, turn, "WAITING", "")
	waitPayload, _ := json.Marshal(map[string]any{
		"status":   turn.Status,
		"revision": turn.Revision,
		"reason":   "BLOCKED_UNKNOWN",
	})
	_, _ = b.Repo.AppendThreadEvent(ctx, guard, seams.ThreadEvent{
		UserID:   lt.UserID,
		ThreadID: lt.ThreadID,
		TurnID:   turn.TurnID,
		Kind:     "turn.waiting",
		Status:   "COMMITTED",
		Payload:  waitPayload,
	})
	b.publishWake(ctx, seams.WakeThreadChannel(lt.ThreadID))
	_ = b.Repo.ReleaseLease(ctx, lt.ThreadID, b.cfg.NodeID, lt.LeaseEpoch, nil)
}

func (b *Brain) recordFailureWithSettlement(ctx context.Context, guard *seams.LeaseGuard, turn *seams.Turn, reason, code string, settlement SettlementCode) {
	meter, _ := b.loadMeter(ctx, turn)
	if settlement == "" {
		settlement = ClassifySettlementCode(reason, code)
	}
	fields := map[string]any{
		"revision":        turn.Revision,
		"reason":          redact.Error(errors.New(reason)).Error(),
		"usage":           meter.Usage,
		"settlement_code": string(settlement),
	}
	if code != "" {
		fields["code"] = code
	}
	data, _ := json.Marshal(fields)
	if _, err := b.Repo.AppendThreadEvent(ctx, guard, seams.ThreadEvent{
		ThreadID: turn.ThreadID,
		UserID:   turn.UserID,
		TurnID:   turn.TurnID,
		Kind:     "turn.failed",
		Status:   "COMMITTED",
		Payload:  data,
	}); err == nil {
		b.publishWake(ctx, seams.WakeThreadChannel(turn.ThreadID))
		b.progress(ctx, turn, "FAILED", "")
	}
}

func (b *Brain) failTurnStalled(ctx context.Context, guard *seams.LeaseGuard, lt seams.LeasedThread, th *seams.Thread, turn *seams.Turn, reason string) {
	if nextSt, _, err := Transition(turnToFSMState(turn, th, false), TurnCmd{Kind: CmdStalled, Reason: reason}); err == nil {
		turn.Status = string(nextSt)
		turn.Revision++
		_ = b.Repo.UpdateTurn(ctx, guard, *turn)
	}
	b.recordFailureWithSettlement(ctx, guard, turn, reason, "stalled", SettlementStalled)
	_ = b.Repo.CancelPendingInteractionsForThread(ctx, lt.ThreadID)
	_ = b.Repo.CancelOpenInboxItemsForThread(ctx, lt.ThreadID)
	if th.Kind == "SWARM_WORKER" {
		b.finalizeSwarmWorker(ctx, lt, th, "FAILED", reason, "")
	} else {
		b.finalizeBotDispatches(ctx, lt, th, nil, turn.TurnID, "FAILED", reason)
	}
	_ = b.Repo.ReleaseLease(ctx, lt.ThreadID, b.cfg.NodeID, lt.LeaseEpoch, nil)
}

func (b *Brain) failTurnTerminal(ctx context.Context, guard *seams.LeaseGuard, lt seams.LeasedThread, th *seams.Thread, turn *seams.Turn, reason string) {
	b.failTurnTerminalWithSettlement(ctx, guard, lt, th, turn, reason, ClassifySettlementCode(reason, ""))
}

func (b *Brain) failTurnTerminalWithSettlement(ctx context.Context, guard *seams.LeaseGuard, lt seams.LeasedThread, th *seams.Thread, turn *seams.Turn, reason string, settlement SettlementCode) {
	if nextSt, _, err := Transition(turnToFSMState(turn, th, false), TurnCmd{Kind: CmdFail, Reason: reason}); err == nil {
		turn.Status = string(nextSt)
		turn.Revision++
		_ = b.Repo.UpdateTurn(ctx, guard, *turn)
	}
	b.recordFailureWithSettlement(ctx, guard, turn, reason, "", settlement)
	_ = b.Repo.CancelPendingInteractionsForThread(ctx, lt.ThreadID)
	_ = b.Repo.CancelOpenInboxItemsForThread(ctx, lt.ThreadID)
	if th.Kind == "SWARM_WORKER" {
		b.finalizeSwarmWorker(ctx, lt, th, "FAILED", reason, "")
	} else {
		b.finalizeBotDispatches(ctx, lt, th, nil, turn.TurnID, "FAILED", reason)
	}
	_ = b.Repo.ReleaseLease(ctx, lt.ThreadID, b.cfg.NodeID, lt.LeaseEpoch, nil)
}

func (b *Brain) handleTransientFailure(ctx context.Context, guard *seams.LeaseGuard, lt seams.LeasedThread, turn *seams.Turn, cause error) {
	th, _ := b.Repo.GetThread(ctx, lt.ThreadID)
	nextSt, _, err := Transition(turnToFSMState(turn, th, false), TurnCmd{Kind: CmdBackoffRetry})
	if err != nil {
		_ = b.Repo.ReleaseLease(ctx, lt.ThreadID, b.cfg.NodeID, lt.LeaseEpoch, nil)
		return
	}
	turn.Failures++
	turn.Status = string(nextSt)
	turn.Revision++

	if nextSt == TurnFailed {
		turn.RetryAt = nil
		if err := b.Repo.UpdateTurn(ctx, guard, *turn); err != nil {
			return
		}
		reason := redact.Error(cause).Error()
		settlement := ClassifySettlementCode(reason, "")
		if errors.Is(cause, context.DeadlineExceeded) {
			settlement = SettlementEpisodeTimeout
		} else if errors.Is(cause, context.Canceled) {
			settlement = SettlementCancelled
		}
		b.recordFailureWithSettlement(ctx, guard, turn, reason, "", settlement)
		_ = b.Repo.CancelPendingInteractionsForThread(ctx, lt.ThreadID)
		_ = b.Repo.CancelOpenInboxItemsForThread(ctx, lt.ThreadID)
		if th != nil && th.Kind == "SWARM_WORKER" {
			b.finalizeSwarmWorker(ctx, lt, th, "FAILED", reason, "")
		} else {
			b.finalizeBotDispatches(ctx, lt, th, nil, turn.TurnID, "FAILED", reason)
		}
		_ = b.Repo.ReleaseLease(ctx, lt.ThreadID, b.cfg.NodeID, lt.LeaseEpoch, nil)
		return
	}

	// Exponential backoff: 1s -> 4s -> 16s (base * 4^(failures-1)).
	// Reset client draft buffer so partial text from the aborted upstream attempt is never glued onto the retry.
	if b.Cache != nil {
		resetBytes, _ := json.Marshal(map[string]any{
			"turn_id": turn.TurnID,
			"kind":    "draft.reset",
		})
		_, _ = b.Cache.AppendDeltaStream(ctx, lt.ThreadID, resetBytes)
	}
	delay := b.retryDelay(turn.Failures)
	retryAt := time.Now().UTC().Add(delay)
	turn.RetryAt = &retryAt
	b.progress(ctx, turn, "WAITING", "")
	_ = b.Repo.UpdateTurn(ctx, guard, *turn)
	_ = b.Repo.ReleaseLease(ctx, lt.ThreadID, b.cfg.NodeID, lt.LeaseEpoch, &retryAt)
}

func (b *Brain) retryDelay(failureNum int) time.Duration {
	base := b.cfg.RetryBaseBackoff
	if base <= 0 {
		base = time.Second
	}
	if failureNum <= 1 {
		return base
	}
	shift := uint(2 * (failureNum - 1))
	if shift > 8 {
		shift = 8
	}
	return base << shift
}

func (b *Brain) finalizeSwarmWorker(ctx context.Context, lt seams.LeasedThread, th *seams.Thread, status, summary, diffArtifactID string) {
	worker, err := b.Repo.GetSwarmWorkerByThread(ctx, th.ThreadID)
	if err != nil || worker == nil {
		return
	}
	// If worker succeeded on a BORROWED_WORKTREE mount and ExecHost is available, collect diff artifact ID.
	if status == "SUCCEEDED" && diffArtifactID == "" && b.ExecHost != nil {
		if sess, sErr := b.Repo.GetSession(ctx, th.UserID, th.SessionID); sErr == nil {
			for _, wsID := range []string{sess.DefaultWorkspaceID, sess.CloudWorkspaceID} {
				if wsID == "" {
					continue
				}
				if wtID, readOnly := b.resolveThreadMount(ctx, wsID, th.ThreadID); wtID != "" && !readOnly {
					lockKey := wsID + ":" + middleware.GitMetaLockKey
					if release, lErr := b.mutationQueue.Acquire(ctx, lockKey); lErr == nil {
						res, dErr := b.ExecHost.Call(ctx, wsID, &handsv1.HostFrame{
							StepID:      "diff_" + worker.WorkerID,
							ThreadID:    th.ThreadID,
							LeaseEpoch:  lt.LeaseEpoch,
							WorkspaceID: wsID,
							Worktree: &handsv1.WorktreeReq{
								Op:         handsv1.WorktreeOpDiff,
								WorktreeID: wtID,
							},
						})
						release()
						if dErr == nil && res != nil && res.ArtifactID != "" {
							diffArtifactID = res.ArtifactID
						}
					}
					break
				}
			}
		}
	}

	fullRedacted := redact.Text(strings.TrimSpace(summary))
	reportArtID := b.persistReportArtifact(ctx, th.UserID, th.SessionID, "swarm-"+worker.WorkerID, fullRedacted)
	cleanSummary := trimRunesHeadTail(fullRedacted, maxDispatchSummaryRunes)
	if reportArtID != "" && len([]rune(fullRedacted)) > maxDispatchSummaryRunes {
		cleanSummary += fmt.Sprintf("\n\n[Full swarm report (%d bytes) saved as artifact_id=%s; call artifact_read(artifact_id=%q)]", len(fullRedacted), reportArtID, reportArtID)
	}
	outcomeCode := dispatchOutcomeCode(status)

	job, err := b.Repo.GetSwarmJob(ctx, worker.JobID)
	if err == nil && job != nil {
		// Write deterministic swarm_done:<workerID> BEFORE marking worker terminal so any
		// concurrent swarm_wait observing allTerminal==true is guaranteed to find and consume it.
		donePayload, _ := json.Marshal(SwarmDonePayload{
			JobID:          worker.JobID,
			WorkerID:       worker.WorkerID,
			RoleDesc:       worker.RoleDesc,
			Status:         status,
			SummaryText:    cleanSummary,
			DiffArtifactID: diffArtifactID,
		})
		_ = b.Repo.NotifySwarmWorkerDone(ctx, th.UserID, job.ParentThreadID, worker.WorkerID, donePayload)
	}

	worker.Status = status
	worker.SummaryText = cleanSummary
	worker.ReportArtifactID = reportArtID
	worker.OutcomeCode = outcomeCode
	if diffArtifactID != "" {
		worker.DiffArtifactID = diffArtifactID
	}
	worker.UpdatedAt = time.Now().UTC()
	_ = b.Repo.UpdateSwarmWorker(ctx, *worker)

	if err != nil || job == nil {
		return
	}

	// The worker's lease does not guard the parent's event stream.
	if err := b.appendWorkerProgress(ctx, nil, th.UserID, job.ParentThreadID, job.ParentTurnID, *worker); err != nil {
		b.Logger.ErrorContext(ctx, "append swarm worker progress", "worker_id", worker.WorkerID, "err", err)
	}
	// Update parent swarm_jobs status if all workers reached terminal states, then wake parent.
	workers, allTerm, _, err := CheckJobTerminal(ctx, b.Repo, job.JobID)
	if err == nil && allTerm {
		_ = b.Repo.UpdateSwarmJobStatus(ctx, job.JobID, computeSwarmJobStatus(workers))
	}
	_ = b.Repo.MarkThreadReady(ctx, job.ParentThreadID, time.Now().UTC())

	feedPayload, _ := json.Marshal(map[string]any{
		"job_id":           job.JobID,
		"worker_id":        worker.WorkerID,
		"status":           status,
		"diff_artifact_id": worker.DiffArtifactID,
	})
	_, _ = b.Repo.AppendSessionFeed(ctx, th.UserID, th.SessionID, "swarm.updated", feedPayload)
	b.triggerPoll()
}

func computeSwarmJobStatus(workers []seams.SwarmWorker) string {
	if len(workers) == 0 {
		return "COMPLETED"
	}
	allSucceeded := true
	allCancelled := true
	for _, w := range workers {
		if w.Status != "SUCCEEDED" {
			allSucceeded = false
		}
		if w.Status != "CANCELLED" {
			allCancelled = false
		}
	}
	if allSucceeded {
		return "COMPLETED"
	}
	if allCancelled {
		return "CANCELLED"
	}
	return "PARTIAL"
}

// --- Event & Inbox Helpers ---

func (b *Brain) publishWake(ctx context.Context, channel string) {
	if b == nil || b.Cache == nil || strings.TrimSpace(channel) == "" {
		return
	}
	wp, ok := b.Cache.(seams.WakePubSub)
	if !ok || wp == nil {
		return
	}
	_ = wp.PublishWake(ctx, channel)
}

func (b *Brain) appendUserMessageEvent(ctx context.Context, guard *seams.LeaseGuard, lt seams.LeasedThread, turnID, kind, content string, hopCount int, submit ...json.RawMessage) error {
	return b.appendUserMessageWithID(ctx, guard, lt, turnID, kind, content, hopCount, "", submit...)
}

func (b *Brain) appendUserMessageWithID(ctx context.Context, guard *seams.LeaseGuard, lt seams.LeasedThread, turnID, kind, content string, hopCount int, requestID string, submit ...json.RawMessage) error {
	if requestID == "" {
		requestID = b.turnRequestID(ctx, turnID)
	}
	var metadata struct {
		ReplyTo     *seams.ReplyTo `json:"reply_to,omitempty"`
		RoutineID   string         `json:"routine_id,omitempty"`
		Attachments []string       `json:"attachment_artifact_ids,omitempty"`
	}
	if len(submit) > 0 {
		_ = json.Unmarshal(submit[0], &metadata)
	}
	payload, _ := json.Marshal(ThreadEventPayload{
		PeerOrigin:            PeerOrigin{RequestID: requestID},
		ReplyTo:               metadata.ReplyTo,
		RoutineID:             metadata.RoutineID,
		AttachmentArtifactIDs: metadata.Attachments,
		Role:                  "user",
		Content:               content,
		HopCount:              hopCount,
	})
	_, err := b.Repo.AppendThreadEvent(ctx, guard, seams.ThreadEvent{
		ThreadID: lt.ThreadID,
		UserID:   lt.UserID,
		TurnID:   turnID,
		Kind:     kind,
		Status:   "COMMITTED",
		Payload:  payload,
	})
	if err == nil {
		b.publishWake(ctx, seams.WakeThreadChannel(lt.ThreadID))
	}
	return err
}

func (b *Brain) appendAssistantEvent(ctx context.Context, guard *seams.LeaseGuard, lt seams.LeasedThread, turnID, runID string, resp *seams.ModelResp) error {
	reply, err := b.commitAssistantEvent(ctx, guard, lt, turnID, runID, resp)
	if err == nil && !delegatedTurn(ctx) && strings.TrimSpace(resp.Text) != "" {
		b.updateProgress(ctx, &seams.Turn{TurnID: turnID, ThreadID: lt.ThreadID, UserID: lt.UserID}, progressUpdate{status: "RUNNING", summary: resp.Text, reply: reply})
	}
	return err
}

func (b *Brain) commitAssistantEvent(ctx context.Context, guard *seams.LeaseGuard, lt seams.LeasedThread, turnID, runID string, resp *seams.ModelResp) (*seams.ThreadEvent, error) {
	// The final projection reuses this text after the event commits.
	resp.Text = strings.ReplaceAll(resp.Text, "\x00", "")
	var deltaCursor string
	if tc := getToolExecCtx(ctx); tc != nil && !tc.delegated {
		deltaCursor = tc.lastDeltaID
		tc.lastDeltaID = ""
	}
	payload, _ := json.Marshal(ThreadEventPayload{
		PeerOrigin:      PeerOrigin{RequestID: b.turnRequestID(ctx, turnID)},
		DeltaCursor:     deltaCursor,
		Private:         delegatedTurn(ctx),
		Role:            "assistant",
		Content:         resp.Text,
		Thinking:        resp.Thinking,
		ReasoningSource: resp.ReasoningSource,
		ToolCalls:       resp.ToolCalls,
	})
	event := seams.ThreadEvent{
		CreatedAt: time.Now().UTC().Truncate(time.Microsecond),
		ThreadID:  lt.ThreadID,
		UserID:    lt.UserID,
		TurnID:    turnID,
		RunID:     runID,
		Kind:      "assistant_message",
		Status:    "COMMITTED",
		Payload:   payload,
	}
	seq, err := b.Repo.AppendThreadEvent(ctx, guard, event)
	if err != nil {
		return nil, err
	}
	event.Seq = seq
	b.publishWake(ctx, seams.WakeThreadChannel(lt.ThreadID))
	return &event, nil
}

func (b *Brain) appendToolResultEvent(ctx context.Context, guard *seams.LeaseGuard, lt seams.LeasedThread, turnID, runID, stepID, toolCallID, toolName, content string, isError bool, artifactID ...string) error {
	payload, _ := json.Marshal(ThreadEventPayload{
		Private:    delegatedTurn(ctx),
		ArtifactID: cmp.Or(artifactID...),
		Role:       "tool",
		ToolCallID: toolCallID,
		Name:       toolName,
		Content:    content,
		IsError:    isError,
	})
	_, err := b.Repo.AppendThreadEvent(ctx, guard, seams.ThreadEvent{
		ThreadID: lt.ThreadID,
		UserID:   lt.UserID,
		TurnID:   turnID,
		RunID:    runID,
		StepID:   stepID,
		Kind:     "tool_result",
		Status:   "COMMITTED",
		Payload:  payload,
	})
	if err == nil {
		b.publishWake(ctx, seams.WakeThreadChannel(lt.ThreadID))
	}
	return err
}

func (b *Brain) consumeMatchingRespond(ctx context.Context, guard *seams.LeaseGuard, items []seams.ControlInboxItem, turnID string) {
	for _, it := range items {
		if it.Kind == "RESPOND" && (it.TurnID == "" || it.TurnID == turnID) {
			_ = b.Repo.MarkInboxStatus(ctx, guard, it.ID, "CONSUMED", nil)
		}
	}
}

func turnToFSMState(turn *seams.Turn, th *seams.Thread, hasPendingSteer bool) TurnState {
	blocked := false
	if th != nil {
		blocked = th.BlockedUnknown
	}
	return TurnState{
		Status:          TurnStatus(turn.Status),
		Revision:        turn.Revision,
		Serial:          turn.Serial,
		BlockedUnknown:  blocked,
		HasPendingSteer: hasPendingSteer,
		Failures:        turn.Failures,
		MaxRetries:      turn.MaxRetries,
	}
}

func isApprovalApproved(decisionJSON json.RawMessage) bool {
	if len(decisionJSON) == 0 {
		return false
	}
	var d struct {
		Approved *bool  `json:"approved"`
		Decision string `json:"decision"`
		Status   string `json:"status"`
	}
	if json.Unmarshal(decisionJSON, &d) != nil {
		return false
	}
	if d.Approved != nil {
		return *d.Approved
	}
	switch strings.ToLower(strings.TrimSpace(d.Decision)) {
	case "approve", "approved", "allow", "allow_once", "always_allow_in_session":
		return true
	}
	switch strings.ToLower(strings.TrimSpace(d.Status)) {
	case "approve", "approved":
		return true
	}
	return false
}

func extractDecisionText(decisionJSON json.RawMessage) string {
	if len(decisionJSON) == 0 {
		return ""
	}
	var d struct {
		Answer  string `json:"answer"`
		Text    string `json:"text"`
		Content string `json:"content"`
		Message string `json:"message"`
	}
	if json.Unmarshal(decisionJSON, &d) == nil {
		for _, v := range []string{d.Answer, d.Text, d.Content, d.Message} {
			if strings.TrimSpace(v) != "" {
				return v
			}
		}
	}
	return string(decisionJSON)
}

func formatInboxMessageContent(item seams.ControlInboxItem) string {
	raw := extractInboxPayloadText(item.Payload)
	switch item.SenderKind {
	case "HUMAN":
		if strings.HasPrefix(raw, "[From ") {
			return raw
		}
		who := "human"
		if item.SenderID != "" {
			who = "human:" + item.SenderID
		}
		what := strings.ToLower(item.Kind)
		if what == "" {
			what = "message"
		}
		return WrapProvenance(who, what, "HUMAN_ORIGIN", raw)
	default:
		// If already wrapped by WrapProvenance on sender side, preserve the single trusted header
		// while defensively re-sanitizing the body against spoofed tags (Invariant I10).
		if strings.HasPrefix(raw, "[From ") {
			parts := strings.SplitN(raw, "\n", 2)
			if len(parts) == 2 {
				return parts[0] + "\n" + SanitizeUntrustedText(parts[1])
			}
			return raw
		}
		who := strings.ToLower(item.SenderKind)
		if item.SenderID != "" {
			who += ":" + item.SenderID
		}
		return WrapProvenance(who, strings.ToLower(item.Kind), "INFORMATION_ONLY", raw)
	}
}

func extractInboxPayloadText(payload json.RawMessage) string {
	if len(payload) == 0 {
		return ""
	}
	var obj struct {
		Input   string `json:"input"`
		Content string `json:"content"`
		Message string `json:"message"`
		Text    string `json:"text"`
		Prompt  string `json:"prompt"`
	}
	if json.Unmarshal(payload, &obj) == nil {
		for _, s := range []string{obj.Input, obj.Content, obj.Message, obj.Text, obj.Prompt} {
			if s != "" {
				return s
			}
		}
	}
	var str string
	if json.Unmarshal(payload, &str) == nil {
		return str
	}
	return string(payload)
}

func hashDigest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func (b *Brain) turnRequestID(ctx context.Context, id string) string {
	if tc := getToolExecCtx(ctx); tc != nil && tc.turn != nil && tc.turn.TurnID == id {
		return tc.turn.RequestID
	}
	if t, err := b.Repo.GetTurn(ctx, id); err == nil && t != nil {
		return t.RequestID
	}
	return ""
}
