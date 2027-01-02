package memory

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/king-ly01/lyon-core/internal/seams"
)

const defaultLeaseTTL = 20 * time.Second

// Store is a thread-safe in-memory implementation of seams.Repository
// enforcing user_id isolation (PG RLS semantics) and all 4 concurrent SQL guards.
type Store struct {
	preferences   map[string]seams.PreferenceArchive
	voice         map[[2]string]seams.VoiceArchive
	feeds         map[string][]seams.UserFeedEvent
	computers     map[string]seams.UserComputer
	dispatches    map[string]seams.BotDispatch
	memories      map[string]seams.UserMemory
	botReceipts   map[[3]string]botReceipt
	routines      map[string]seams.Routine
	routineRuns   map[string]map[int64]seams.RoutineRun
	webhooks      map[string]seams.UserWebhook
	notifications map[string]seams.NotificationItem

	mu  sync.RWMutex
	now func() time.Time

	sessions    map[string]*seams.Session
	workspaces  map[string]*seams.Workspace
	mounts      map[string]*seams.WorkspaceMount
	threads     map[string]*seams.Thread
	bots        map[string]*seams.Bot
	inbox       map[int64]*seams.ControlInboxItem
	inboxByReq  map[string]int64 // key: threadID + "\x00" + requestID
	nextInboxID int64

	turns        map[string]*seams.Turn
	runs         map[string]*seams.Run
	checkpoints  map[string][]seams.Checkpoint // key: threadID
	events       map[string][]seams.ThreadEvent
	projections  map[string]*seams.Projection
	sessionFeeds map[string][]seams.SessionFeedEvent

	toolSteps    map[string]*seams.ToolStep
	interactions map[string]*seams.Interaction
	userInbox    map[string]*seams.UserInboxItem

	swarmJobs    map[string]*seams.SwarmJob
	swarmWorkers map[string]*seams.SwarmWorker

	artifacts      map[string]*seams.Artifact
	skills         map[string]*seams.Skill
	skillRevisions map[string][]seams.SkillRevision
	botSkills      map[string]seams.BotSkillBinding
	mcpBindings    map[string]*seams.MCPBinding
	mcpServers     map[string]*seams.MCPServer
	botMCPs        map[string]seams.BotMCPBinding
	mcpToolCache   map[string][]seams.MCPToolCacheEntry
	snapshots      map[string]*seams.WorkspaceSnapshot
	audits         []seams.AuditRecord

	// Phase 0/1/2 PlatformStore maps
	users          map[string]seams.User
	authIdentities map[string]seams.AuthIdentity // key: provider + "\x00" + subject
	userTokens     map[string]seams.UserToken    // key: token_hash
	llmProviders   map[string]seams.LLMProvider  // key: provider_id
	llmModels      map[string]seams.LLMModel     // key: model_uid
	gitConns       map[string]seams.GitConnection
	wsRepos        map[string]seams.WorkspaceRepo

	// PR 2 PackageStore maps
	userPackages   map[string]seams.UserPackage          // key: userID + "\x00" + packageID
	wsPackageSyncs map[string]seams.WorkspacePackageSync // key: workspaceID + "\x00" + packageID
}

var _ seams.Repository = (*Store)(nil)
var _ seams.PlatformStore = (*Store)(nil)
var _ seams.PackageStore = (*Store)(nil)

// New creates a new in-memory Repository.
func New() *Store {
	return &Store{
		preferences:   make(map[string]seams.PreferenceArchive),
		feeds:         make(map[string][]seams.UserFeedEvent),
		computers:     make(map[string]seams.UserComputer),
		dispatches:    make(map[string]seams.BotDispatch),
		voice:         make(map[[2]string]seams.VoiceArchive),
		memories:      make(map[string]seams.UserMemory),
		botReceipts:   make(map[[3]string]botReceipt),
		routines:      make(map[string]seams.Routine),
		routineRuns:   make(map[string]map[int64]seams.RoutineRun),
		webhooks:      make(map[string]seams.UserWebhook),
		notifications: make(map[string]seams.NotificationItem),

		now:            time.Now,
		sessions:       make(map[string]*seams.Session),
		workspaces:     make(map[string]*seams.Workspace),
		mounts:         make(map[string]*seams.WorkspaceMount),
		threads:        make(map[string]*seams.Thread),
		bots:           make(map[string]*seams.Bot),
		inbox:          make(map[int64]*seams.ControlInboxItem),
		inboxByReq:     make(map[string]int64),
		turns:          make(map[string]*seams.Turn),
		runs:           make(map[string]*seams.Run),
		checkpoints:    make(map[string][]seams.Checkpoint),
		events:         make(map[string][]seams.ThreadEvent),
		projections:    make(map[string]*seams.Projection),
		sessionFeeds:   make(map[string][]seams.SessionFeedEvent),
		toolSteps:      make(map[string]*seams.ToolStep),
		interactions:   make(map[string]*seams.Interaction),
		userInbox:      make(map[string]*seams.UserInboxItem),
		swarmJobs:      make(map[string]*seams.SwarmJob),
		swarmWorkers:   make(map[string]*seams.SwarmWorker),
		artifacts:      make(map[string]*seams.Artifact),
		skills:         make(map[string]*seams.Skill),
		skillRevisions: make(map[string][]seams.SkillRevision),
		botSkills:      make(map[string]seams.BotSkillBinding),
		mcpBindings:    make(map[string]*seams.MCPBinding),
		mcpServers:     make(map[string]*seams.MCPServer),
		botMCPs:        make(map[string]seams.BotMCPBinding),
		mcpToolCache:   make(map[string][]seams.MCPToolCacheEntry),
		snapshots:      make(map[string]*seams.WorkspaceSnapshot),
		users:          make(map[string]seams.User),
		authIdentities: make(map[string]seams.AuthIdentity),
		userTokens:     make(map[string]seams.UserToken),
		llmProviders:   make(map[string]seams.LLMProvider),
		llmModels:      make(map[string]seams.LLMModel),
		gitConns:       make(map[string]seams.GitConnection),
		wsRepos:        make(map[string]seams.WorkspaceRepo),
		userPackages:   make(map[string]seams.UserPackage),
		wsPackageSyncs: make(map[string]seams.WorkspacePackageSync),
	}
}

// SetClock overrides the clock used for lease/expiry calculations (for tests).
func (s *Store) SetClock(fn func() time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if fn == nil {
		s.now = time.Now
		return
	}
	s.now = fn
}

func (s *Store) currentTime() time.Time {
	if s.now != nil {
		return s.now().UTC()
	}
	return time.Now().UTC()
}

// memTx is a lightweight seams.Tx handle for StateStore compatibility.
type memTx struct {
	store  *Store
	userID string
}

func (t *memTx) Exec(ctx context.Context, sql string, args ...any) (int64, error) {
	return 0, errors.New("raw SQL exec not supported on memory store")
}

func (t *memTx) QueryRow(ctx context.Context, sql string, args ...any) seams.RowScanner {
	return errRowScanner{err: errors.New("raw SQL query not supported on memory store")}
}

type errRowScanner struct{ err error }

func (e errRowScanner) Scan(dest ...any) error { return e.err }

// --- StateStore ---

func (s *Store) WithUserTx(ctx context.Context, userID string, fn func(seams.Tx) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if userID == "" {
		return seams.ErrForbidden
	}
	return fn(&memTx{store: s, userID: userID})
}

func (s *Store) WithWorkerTx(ctx context.Context, fn func(seams.Tx) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return fn(&memTx{store: s})
}

func (s *Store) AcquireLease(ctx context.Context, nodeID string, limit int) ([]seams.LeasedThread, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit <= 0 {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.currentTime()
	type candidate struct {
		thread *seams.Thread
		sortAt time.Time
	}
	var cands []candidate
	for _, t := range s.threads {
		if t.LifecycleStatus != "ACTIVE" || t.BlockedUnknown {
			continue
		}
		readyUnleased := t.LeaseOwner == "" && t.NextReadyAt != nil && !t.NextReadyAt.After(now)
		expiredLease := t.LeaseExpiresAt != nil && t.LeaseExpiresAt.Before(now)
		if !readyUnleased && !expiredLease {
			continue
		}
		var sortAt time.Time
		if t.NextReadyAt != nil {
			sortAt = *t.NextReadyAt
		} else if t.LeaseExpiresAt != nil {
			sortAt = *t.LeaseExpiresAt
		}
		cands = append(cands, candidate{thread: t, sortAt: sortAt})
	}
	sort.Slice(cands, func(i, j int) bool {
		if !cands[i].sortAt.Equal(cands[j].sortAt) {
			return cands[i].sortAt.Before(cands[j].sortAt)
		}
		return cands[i].thread.ThreadID < cands[j].thread.ThreadID
	})
	if len(cands) > limit {
		cands = cands[:limit]
	}

	exp := now.Add(defaultLeaseTTL)
	res := make([]seams.LeasedThread, 0, len(cands))
	for _, c := range cands {
		c.thread.LeaseOwner = nodeID
		c.thread.LeaseEpoch++
		expCopy := exp
		c.thread.LeaseExpiresAt = &expCopy
		// Clear NextReadyAt upon acquiring the lease so concurrent MarkThreadReady calls
		// during execution are preserved when ReleaseLease(..., nil) runs.
		c.thread.NextReadyAt = nil
		res = append(res, seams.LeasedThread{
			ThreadID:   c.thread.ThreadID,
			UserID:     c.thread.UserID,
			SessionID:  c.thread.SessionID,
			LeaseEpoch: c.thread.LeaseEpoch,
		})
	}
	return res, nil
}

func (s *Store) VerifyAndExtendLease(ctx context.Context, _ seams.Tx, threadID, owner string, epoch int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.verifyGuardLocked(&seams.LeaseGuard{
		ThreadID:   threadID,
		OwnerNode:  owner,
		LeaseEpoch: epoch,
	})
}

// Guard #1: Fencing check & 20s lease extension.
func (s *Store) verifyGuardLocked(guard *seams.LeaseGuard) error {
	if guard == nil {
		return nil
	}
	t, ok := s.threads[guard.ThreadID]
	if !ok {
		return seams.ErrFenced
	}
	now := s.currentTime()
	if t.LeaseOwner != guard.OwnerNode ||
		t.LeaseEpoch != guard.LeaseEpoch ||
		t.LeaseExpiresAt == nil ||
		!t.LeaseExpiresAt.After(now) ||
		t.LifecycleStatus != "ACTIVE" {
		return seams.ErrFenced
	}
	exp := now.Add(defaultLeaseTTL)
	t.LeaseExpiresAt = &exp
	return nil
}

// --- AuditSink ---

func (s *Store) WriteRedacted(ctx context.Context, rec seams.AuditRecord) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := rec
	cp.RedactedJSON = cloneBytes(rec.RedactedJSON)
	s.audits = append(s.audits, cp)
	return nil
}

// ListAudits returns a copy of recorded audit entries (helper for tests).
func (s *Store) ListAudits(userID string) []seams.AuditRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []seams.AuditRecord
	for _, a := range s.audits {
		if userID != "" && a.UserID != userID {
			continue
		}
		cp := a
		cp.RedactedJSON = cloneBytes(a.RedactedJSON)
		out = append(out, cp)
	}
	return out
}

// --- Sessions & Workspaces ---

func (s *Store) CreateSessionWithPrimaryBot(ctx context.Context, userID string, sess seams.Session, primaryBot seams.Bot, mainThread seams.Thread, ws *seams.Workspace) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	primaryBot.UserID = userID
	existingPrimary := s.bots[primaryBot.BotID]
	reusingPrimary := existingPrimary != nil && existingPrimary.UserID == userID && existingPrimary.IsPrimary && primaryBot.IsPrimary
	if (!reusingPrimary && (s.primaryConflict(primaryBot) || existingPrimary != nil)) || s.threads[mainThread.ThreadID] != nil {
		return seams.ErrConflict
	}
	if _, exists := s.sessions[sess.SessionID]; exists {
		return seams.ErrConflict
	}
	now := s.currentTime()
	sess.UserID = userID
	if sess.Status == "" {
		sess.Status = "OPEN"
	}
	if sess.CreatedAt.IsZero() {
		sess.CreatedAt = now
	}
	if len(sess.ChannelJSON) == 0 {
		sess.ChannelJSON = json.RawMessage(`{}`)
	}
	sessCopy := cloneSession(sess)
	s.sessions[sess.SessionID] = &sessCopy

	if ws != nil {
		w := cloneWorkspace(*ws)
		w.UserID = userID
		if w.SessionID == "" {
			w.SessionID = sess.SessionID
		}
		if w.PolicyProfile == "" {
			w.PolicyProfile = "default"
		}
		if w.CreatedAt.IsZero() {
			w.CreatedAt = now
		}
		s.workspaces[w.WorkspaceID] = &w
		if w.ExecutionKind == "CLOUD" && sess.CloudWorkspaceID == w.WorkspaceID {
			s.computers[userID] = seams.UserComputer{UserID: userID, CloudWorkspaceID: w.WorkspaceID, State: w.Status, UpdatedAt: now}
		}
	}

	th := cloneThread(mainThread)
	th.UserID = userID
	th.SessionID = sess.SessionID
	if th.Kind == "" {
		th.Kind = "BOT_MAIN"
	}
	if th.LifecycleStatus == "" {
		th.LifecycleStatus = "ACTIVE"
	}
	if th.AgentName == "" {
		th.AgentName = "default"
	}
	if th.CreatedAt.IsZero() {
		th.CreatedAt = now
	}
	s.threads[th.ThreadID] = &th

	if !reusingPrimary {
		b := cloneBot(primaryBot)
		b.UserID = userID
		b.SessionID = sess.SessionID
		b.ThreadID = th.ThreadID
		if b.MainThreadID == "" {
			b.MainThreadID = th.ThreadID
		}
		if b.LifecycleStatus == "" {
			b.LifecycleStatus = "ACTIVE"
		}
		if len(b.ProfileJSON) == 0 {
			b.ProfileJSON = json.RawMessage(`{}`)
		}
		if len(b.ProgressJSON) == 0 {
			b.ProgressJSON = json.RawMessage(`{}`)
		}
		if b.CreatedAt.IsZero() {
			b.CreatedAt = now
		}
		s.bots[b.BotID] = &b
	}
	return nil
}

func (s *Store) ListSessions(ctx context.Context, userID string) ([]seams.Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []seams.Session
	for _, sess := range s.sessions {
		if sess.UserID != userID || sess.Status == "DELETED" {
			continue
		}
		cp := cloneSession(*sess)
		cp.Preview = s.sessionPreviewLocked(cp.SessionID)
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].SessionID < out[j].SessionID
	})
	return out, nil
}

func (s *Store) sessionPreviewLocked(sessionID string) string {
	type threadCand struct {
		threadID  string
		isPrimary bool
		activeBot bool
		createdAt time.Time
	}
	primaryThreads := make(map[string]bool)
	activeBotThreads := make(map[string]bool)
	for _, b := range s.bots {
		if b.SessionID != sessionID {
			continue
		}
		tid := b.MainThreadID
		if tid == "" {
			tid = b.ThreadID
		}
		if b.IsPrimary {
			primaryThreads[tid] = true
			if b.ThreadID != "" {
				primaryThreads[b.ThreadID] = true
			}
		}
		if b.LifecycleStatus != "REMOVED" {
			activeBotThreads[tid] = true
			if b.ThreadID != "" {
				activeBotThreads[b.ThreadID] = true
			}
		}
	}
	var cands []threadCand
	for _, th := range s.threads {
		if th.SessionID != sessionID {
			continue
		}
		cands = append(cands, threadCand{
			threadID:  th.ThreadID,
			isPrimary: primaryThreads[th.ThreadID],
			activeBot: activeBotThreads[th.ThreadID],
			createdAt: th.CreatedAt,
		})
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].isPrimary != cands[j].isPrimary {
			return cands[i].isPrimary
		}
		if cands[i].activeBot != cands[j].activeBot {
			return cands[i].activeBot
		}
		if !cands[i].createdAt.Equal(cands[j].createdAt) {
			return cands[i].createdAt.Before(cands[j].createdAt)
		}
		return cands[i].threadID < cands[j].threadID
	})
	for _, c := range cands {
		evs := s.events[c.threadID]
		for _, ev := range evs {
			if ev.Kind != "user_message" && ev.Kind != "user.message" {
				continue
			}
			if ev.Status != "" && ev.Status != "COMMITTED" {
				continue
			}
			if preview := seams.ExtractSessionPreview(ev.Payload); preview != "" {
				return preview
			}
		}
	}
	return ""
}

func (s *Store) GetSession(ctx context.Context, userID, sessionID string) (*seams.Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	sess, ok := s.sessions[sessionID]
	if !ok || sess.UserID != userID || sess.Status == "DELETED" {
		return nil, seams.ErrNotFound
	}
	cp := cloneSession(*sess)
	return &cp, nil
}

func (s *Store) DeleteSession(ctx context.Context, userID, sessionID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[sessionID]
	if !ok || sess.UserID != userID || sess.Status == "DELETED" {
		return seams.ErrNotFound
	}
	sess.Status = "DELETED"
	return nil
}

func (s *Store) UpdateSessionWorkspaces(ctx context.Context, userID, sessionID, defaultWSID, cloudWSID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[sessionID]
	if !ok || sess.UserID != userID {
		return seams.ErrNotFound
	}
	if defaultWSID != "" {
		sess.DefaultWorkspaceID = defaultWSID
	}
	if cloudWSID != "" {
		sess.CloudWorkspaceID = cloudWSID
	}
	return nil
}

func (s *Store) CreateWorkspace(ctx context.Context, ws seams.Workspace) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.workspaces[ws.WorkspaceID]; exists {
		return seams.ErrConflict
	}
	cp := cloneWorkspace(ws)
	if cp.PolicyProfile == "" {
		cp.PolicyProfile = "default"
	}
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = s.currentTime()
	}
	s.workspaces[cp.WorkspaceID] = &cp
	return nil
}

func (s *Store) GetWorkspace(ctx context.Context, userID, workspaceID string) (*seams.Workspace, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	ws, ok := s.workspaces[workspaceID]
	if !ok || ws.UserID != userID {
		return nil, seams.ErrNotFound
	}
	cp := cloneWorkspace(*ws)
	return &cp, nil
}

func (s *Store) UpdateWorkspaceStatus(ctx context.Context, workspaceID, status string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ws, ok := s.workspaces[workspaceID]
	if !ok {
		return seams.ErrNotFound
	}
	ws.Status = status
	now := s.currentTime()
	ws.LastSeenAt = &now
	return nil
}

// ListIdleCloudWorkspaces returns active/creating CLOUD workspaces whose last activity
// precedes idleBefore and that have no active thread leases, no active/waiting/paused turns,
// and no recently updated turns across session, target_workspace_id, or user_computers bindings.
func (s *Store) ListIdleCloudWorkspaces(ctx context.Context, idleBefore time.Time, limit int) ([]seams.Workspace, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 50
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	now := s.currentTime()
	hasActiveWork := func(ws *seams.Workspace) bool {
		uc, hasUC := s.computers[ws.UserID]
		ucBound := hasUC && uc.CloudWorkspaceID == ws.WorkspaceID

		threadRelated := func(th *seams.Thread) bool {
			if th == nil || th.UserID != ws.UserID {
				return false
			}
			if ucBound {
				return true
			}
			if ws.SessionID != "" && th.SessionID == ws.SessionID {
				return true
			}
			if sess := s.sessions[th.SessionID]; sess != nil {
				if sess.CloudWorkspaceID == ws.WorkspaceID || sess.DefaultWorkspaceID == ws.WorkspaceID {
					return true
				}
			}
			return false
		}

		threadActive := func(th *seams.Thread) bool {
			if th == nil {
				return false
			}
			return th.LifecycleStatus == "" || th.LifecycleStatus == "ACTIVE"
		}

		// (a) Active leases directly on claimable ACTIVE threads (even if no turn row exists yet).
		for _, th := range s.threads {
			if !threadActive(th) || th.BlockedUnknown {
				continue
			}
			if th.LeaseOwner != "" && th.LeaseExpiresAt != nil && th.LeaseExpiresAt.After(now) {
				if threadRelated(th) {
					return true
				}
			}
		}

		// (b) Queued/running/waiting/paused turns on claimable ACTIVE threads OR recently updated turns on ACTIVE threads.
		for _, tu := range s.turns {
			if tu.UserID != ws.UserID {
				continue
			}
			th := s.threads[tu.ThreadID]
			if !threadActive(th) {
				continue
			}
			blockingStatus := !th.BlockedUnknown && (tu.Status == "QUEUED" || tu.Status == "RUNNING" || tu.Status == "WAITING" || tu.Status == "PAUSED")
			activityAt := tu.UpdatedAt
			if activityAt.IsZero() {
				activityAt = tu.CreatedAt
			}
			recentTurn := !activityAt.IsZero() && !activityAt.Before(idleBefore)
			if !blockingStatus && !recentTurn {
				continue
			}
			if tu.TargetWorkspaceID == ws.WorkspaceID {
				return true
			}
			if threadRelated(th) {
				return true
			}
		}
		return false
	}

	var out []seams.Workspace
	for _, ws := range s.workspaces {
		if ws.ExecutionKind != "CLOUD" {
			continue
		}
		if ws.Status != "RUNNING" && ws.Status != "CREATING" {
			continue
		}
		lastActive := ws.CreatedAt
		if ws.LastSeenAt != nil && !ws.LastSeenAt.IsZero() {
			lastActive = *ws.LastSeenAt
		}
		if !lastActive.Before(idleBefore) {
			continue
		}
		if hasActiveWork(ws) {
			continue
		}
		out = append(out, cloneWorkspace(*ws))
	}
	sort.Slice(out, func(i, j int) bool {
		ti, tj := out[i].CreatedAt, out[j].CreatedAt
		if out[i].LastSeenAt != nil {
			ti = *out[i].LastSeenAt
		}
		if out[j].LastSeenAt != nil {
			tj = *out[j].LastSeenAt
		}
		return ti.Before(tj)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *Store) ListActiveWorkspaceMounts(ctx context.Context, workspaceID string) ([]seams.WorkspaceMount, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []seams.WorkspaceMount
	for _, m := range s.mounts {
		if m.WorkspaceID == workspaceID && m.Status == "ACTIVE" {
			out = append(out, *m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

func (s *Store) CreateWorkspaceMount(ctx context.Context, m seams.WorkspaceMount) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.mounts[m.MountID]; exists {
		return seams.ErrConflict
	}
	if m.Alias == "" {
		m.Alias = "default"
	}
	for _, existing := range s.mounts {
		if existing.ThreadID == m.ThreadID && existing.Alias == m.Alias {
			return seams.ErrConflict
		}
	}
	if m.Status == "" {
		m.Status = "ACTIVE"
	}
	if m.CreatedAt.IsZero() {
		m.CreatedAt = s.currentTime()
	}
	cp := m
	s.mounts[cp.MountID] = &cp
	return nil
}

func (s *Store) UpdateWorkspaceMountStatus(ctx context.Context, userID, workspaceID, mountID, status string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.mounts[mountID]
	if !ok || m.UserID != userID || m.WorkspaceID != workspaceID {
		return seams.ErrNotFound
	}
	m.Status = status
	return nil
}

func (s *Store) GetWorkspaceMount(ctx context.Context, userID, workspaceID, mountID string) (*seams.WorkspaceMount, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	m, ok := s.mounts[mountID]
	if !ok || m.UserID != userID || m.WorkspaceID != workspaceID {
		return nil, seams.ErrNotFound
	}
	cp := *m
	return &cp, nil
}

// --- Bots & Threads ---

func (s *Store) botThreadPreviewLocked(botID, mainThreadID string) string {
	type cand struct {
		threadID  string
		createdAt time.Time
	}
	seen := map[string]bool{}
	var cands []cand
	for _, th := range s.threads {
		if (botID != "" && th.OwnerBotID == botID) || (mainThreadID != "" && th.ThreadID == mainThreadID) {
			if !seen[th.ThreadID] {
				seen[th.ThreadID] = true
				cands = append(cands, cand{threadID: th.ThreadID, createdAt: th.CreatedAt})
			}
		}
	}
	if mainThreadID != "" && !seen[mainThreadID] {
		cands = append(cands, cand{threadID: mainThreadID})
	}
	sort.Slice(cands, func(i, j int) bool {
		if !cands[i].createdAt.Equal(cands[j].createdAt) {
			return cands[i].createdAt.After(cands[j].createdAt)
		}
		return cands[i].threadID > cands[j].threadID
	})
	for _, c := range cands {
		for _, ev := range s.events[c.threadID] {
			if ev.Kind != "user_message" && ev.Kind != "user.message" {
				continue
			}
			if ev.Status != "" && ev.Status != "COMMITTED" {
				continue
			}
			if preview := seams.ExtractSessionPreview(ev.Payload); preview != "" {
				return preview
			}
		}
	}
	return ""
}

func (s *Store) ListBots(ctx context.Context, userID, sessionID string) ([]seams.Bot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []seams.Bot
	for _, b := range s.bots {
		if b.UserID != userID || b.SessionID != sessionID || b.LifecycleStatus == "REMOVED" {
			continue
		}
		cp := cloneBot(*b)
		tid := cp.MainThreadID
		if tid == "" {
			tid = cp.ThreadID
		}
		cp.ThreadPreview = s.botThreadPreviewLocked(cp.BotID, tid)
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].BotID < out[j].BotID
	})
	return out, nil
}

func (s *Store) CountActiveBots(ctx context.Context, sessionID string) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	n := 0
	for _, b := range s.bots {
		if b.SessionID == sessionID && b.LifecycleStatus != "REMOVED" {
			n++
		}
	}
	return n, nil
}

func (s *Store) CreateBot(ctx context.Context, bot seams.Bot, thread seams.Thread) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.createBotLocked(bot, thread)
}
func (s *Store) createBotLocked(bot seams.Bot, thread seams.Thread) error {
	if _, exists := s.bots[bot.BotID]; exists || s.primaryConflict(bot) {
		return seams.ErrConflict
	}
	if _, exists := s.threads[thread.ThreadID]; exists {
		return seams.ErrConflict
	}
	for _, b := range s.bots {
		if b.SessionID == bot.SessionID && b.Slug == bot.Slug && b.LifecycleStatus != "REMOVED" {
			return seams.ErrConflict
		}
	}
	now := s.currentTime()
	th := cloneThread(thread)
	th.UserID, th.SessionID = bot.UserID, bot.SessionID
	if th.Kind == "" {
		th.Kind = "BOT_MAIN"
	}
	if th.LifecycleStatus == "" {
		th.LifecycleStatus = "ACTIVE"
	}
	if th.AgentName == "" {
		th.AgentName = bot.Slug
	}
	if th.CreatedAt.IsZero() {
		th.CreatedAt = now
	}
	s.threads[th.ThreadID] = &th

	b := cloneBot(bot)
	b.ThreadID = th.ThreadID
	if b.MainThreadID == "" {
		b.MainThreadID = th.ThreadID
	}
	if b.LifecycleStatus == "" {
		b.LifecycleStatus = "ACTIVE"
	}
	if len(b.ProfileJSON) == 0 {
		b.ProfileJSON = json.RawMessage(`{}`)
	}
	if len(b.ProgressJSON) == 0 {
		b.ProgressJSON = json.RawMessage(`{}`)
	}
	if b.CreatedAt.IsZero() {
		b.CreatedAt = now
	}
	s.bots[b.BotID] = &b
	return nil
}

func (s *Store) GetBot(ctx context.Context, userID, botID string) (*seams.Bot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	b, ok := s.bots[botID]
	if !ok || b.UserID != userID {
		return nil, seams.ErrNotFound
	}
	cp := cloneBot(*b)
	return &cp, nil
}

func (s *Store) GetBotBySlug(ctx context.Context, userID, sessionID, slug string) (*seams.Bot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, b := range s.bots {
		if b.UserID == userID && b.SessionID == sessionID && b.Slug == slug && b.LifecycleStatus != "REMOVED" {
			cp := cloneBot(*b)
			return &cp, nil
		}
	}
	return nil, seams.ErrNotFound
}

func (s *Store) GetBotByThread(ctx context.Context, threadID string) (*seams.Bot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	b := s.botByThreadLocked(threadID)
	if b == nil {
		return nil, seams.ErrNotFound
	}
	cp := cloneBot(*b)
	return &cp, nil
}

func (s *Store) botByThreadLocked(threadID string) *seams.Bot {
	for _, b := range s.bots {
		if b.ThreadID == threadID || b.MainThreadID == threadID || (s.threads[threadID] != nil && (s.threads[threadID].Kind == "BOT_PROJECT" || s.threads[threadID].Kind == "BOT_MAIN") && s.threads[threadID].OwnerBotID == b.BotID) {
			return b
		}
	}
	return nil
}

func (s *Store) UpdateBot(ctx context.Context, userID, botID string, profileJSON, progressJSON json.RawMessage, budgetMicros *int64, patches ...seams.BotPatch) (*seams.Bot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.bots[botID]
	if !ok || b.UserID != userID {
		return nil, seams.ErrNotFound
	}
	if len(patches) > 1 {
		return nil, seams.ErrConflict
	}
	if len(progressJSON) > 0 && (len(patches) == 0 || patches[0].ExpectedProgress == nil) {
		var err error
		progressJSON, err = seams.PreserveReplyCursor(b.ProgressJSON, progressJSON)
		if err != nil {
			return nil, err
		}
	}
	if len(patches) == 1 {
		patch := patches[0]
		if patch.ExpectedProgress != nil && string(patch.ExpectedProgress) != string(b.ProgressJSON) {
			return nil, seams.ErrConflict
		}
		if patch.ExpectedProfile != nil && string(patch.ExpectedProfile) != string(b.ProfileJSON) {
			return nil, seams.ErrConflict
		}
		if patch.PreserveBundles && len(profileJSON) > 0 {
			var current, next map[string]json.RawMessage
			if json.Unmarshal(b.ProfileJSON, &current) != nil || json.Unmarshal(profileJSON, &next) != nil || next == nil {
				return nil, seams.ErrConflict
			}
			delete(next, "bundles")
			if raw := current["bundles"]; raw != nil {
				next["bundles"] = raw
			}
			profileJSON, _ = json.Marshal(next)
		}
		next := *b
		if patch.Hidden != nil {
			next.Hidden = *patch.Hidden
		}
		if patch.IsPrimary != nil {
			next.IsPrimary = *patch.IsPrimary
		}
		if patch.LifecycleStatus != "" {
			next.LifecycleStatus = patch.LifecycleStatus
		}
		if s.primaryConflict(next) {
			return nil, seams.ErrConflict
		}
		*b = next
	}
	if len(profileJSON) > 0 {
		b.ProfileJSON = cloneBytes(profileJSON)
	}
	if len(progressJSON) > 0 {
		b.ProgressJSON = cloneBytes(progressJSON)
	}
	if budgetMicros != nil {
		v := *budgetMicros
		b.BudgetMicros = &v
	}
	cp := cloneBot(*b)
	return &cp, nil
}

func (s *Store) SetBotLifecycle(ctx context.Context, botID, threadID, lifecycleStatus string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.bots[botID]
	if !ok {
		return seams.ErrNotFound
	}
	next := *b
	next.LifecycleStatus = lifecycleStatus
	if s.primaryConflict(next) {
		return seams.ErrConflict
	}
	b.LifecycleStatus = lifecycleStatus
	if threadID != "" {
		if t, ok := s.threads[threadID]; ok {
			t.LifecycleStatus = lifecycleStatus
		}
	}
	return nil
}

func (s *Store) GetThread(ctx context.Context, threadID string) (*seams.Thread, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	t, ok := s.threads[threadID]
	if !ok {
		return nil, seams.ErrNotFound
	}
	cp := cloneThread(*t)
	return &cp, nil
}

func (s *Store) ListThreadsBySession(ctx context.Context, sessionID string) ([]seams.Thread, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []seams.Thread
	for _, t := range s.threads {
		if t.SessionID == sessionID {
			out = append(out, cloneThread(*t))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ThreadID < out[j].ThreadID
	})
	return out, nil
}

func (s *Store) ReleaseLease(ctx context.Context, threadID, ownerNode string, epoch int64, nextReadyAt *time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.threads[threadID]
	if !ok {
		return seams.ErrNotFound
	}
	if t.LeaseOwner != ownerNode || t.LeaseEpoch != epoch {
		return seams.ErrFenced
	}
	t.LeaseOwner = ""
	t.LeaseExpiresAt = nil
	// Preserve any concurrent MarkThreadReady wakeup that arrived while leased.
	if nextReadyAt != nil {
		n := nextReadyAt.UTC()
		if t.NextReadyAt == nil || n.Before(*t.NextReadyAt) {
			t.NextReadyAt = &n
		}
	}
	return nil
}

func (s *Store) ExtendLease(ctx context.Context, guard seams.LeaseGuard) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.verifyGuardLocked(&guard)
}

func (s *Store) SetThreadBlockedUnknown(ctx context.Context, threadID string, blocked bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.threads[threadID]
	if !ok {
		return seams.ErrNotFound
	}
	t.BlockedUnknown = blocked
	return nil
}

func (s *Store) SetThreadLifecycle(ctx context.Context, threadID, lifecycle string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.threads[threadID]
	if !ok {
		return seams.ErrNotFound
	}
	t.LifecycleStatus = lifecycle
	return nil
}

func (s *Store) MarkThreadReady(ctx context.Context, threadID string, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.threads[threadID]
	if !ok {
		return seams.ErrNotFound
	}
	atUTC := at.UTC()
	if t.NextReadyAt == nil || atUTC.Before(*t.NextReadyAt) {
		t.NextReadyAt = &atUTC
	}
	return nil
}

// --- Control Inbox & Turns (Atomic Guards) ---

func inboxReqKey(threadID, requestID string) string {
	return threadID + "\x00" + requestID
}

func (s *Store) EnqueueControl(ctx context.Context, item seams.ControlInboxItem) (*seams.ControlInboxItem, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.enqueueControlLocked(item, true)
}

func (s *Store) enqueueControlLocked(item seams.ControlInboxItem, checkConflict bool) (*seams.ControlInboxItem, bool, error) {
	t, ok := s.threads[item.ThreadID]
	if !ok {
		return nil, false, seams.ErrNotFound
	}
	if item.PayloadSHA == "" {
		item.PayloadSHA = sha256Hex(item.Payload)
	}
	key := inboxReqKey(item.ThreadID, item.RequestID)
	if existingID, exists := s.inboxByReq[key]; exists {
		ex := s.inbox[existingID]
		if checkConflict && ex.PayloadSHA != item.PayloadSHA {
			return nil, false, seams.ErrConflict
		}
		cp := cloneInboxItem(*ex)
		return &cp, false, nil
	}

	if keys := item.CaptureKeys(); len(keys) > 0 {
		var winner *seams.ControlInboxItem
		for _, prior := range s.inbox {
			if prior.UserID != item.UserID || prior.ThreadID != item.ThreadID || prior.Kind != "SUBMIT" {
				continue
			}
			var p struct {
				IDs []string `json:"attachment_artifact_ids"`
			}
			if json.Unmarshal(prior.Payload, &p) == nil && slices.ContainsFunc(keys, func(id string) bool { return slices.Contains(p.IDs, id) }) && (winner == nil || prior.ID < winner.ID) {
				winner = prior
			}
		}
		if winner != nil {
			cp := cloneInboxItem(*winner)
			return &cp, false, nil
		}
		item.PointArtifactIDs = nil
	}
	if capture := item.VoiceCapture; capture != nil {
		target, err := s.activeVoiceTargetLocked(item.UserID, capture.SessionID)
		if err != nil || target != capture.VoiceTarget || target.ThreadID != item.ThreadID {
			return nil, false, seams.ErrConflict
		}
	}

	if item.Kind == "CANCEL" || item.Kind == "STEER" || item.Kind == "PAUSE" || item.Kind == "RESUME" {
		if item.TurnID == "" && item.Kind == "STEER" {
			for _, active := range s.turns {
				if active.ThreadID == item.ThreadID && isActiveTurnStatus(active.Status) {
					item.TurnID = active.TurnID
					break
				}
			}
		}
		turn := s.turnOrPendingLocked(item.UserID, item.ThreadID, item.TurnID)
		if turn == nil {
			return nil, false, seams.ErrNotFound
		}
		if turn.Terminal() || (item.ExpectedRevision != nil && turn.Revision != *item.ExpectedRevision) {
			return nil, false, seams.ErrConflict
		}
		if item.Kind == "CANCEL" {
			s.turns[turn.TurnID] = turn
			s.cancelTurnLocked(turn)
		}
	}
	s.nextInboxID++
	if capture := item.VoiceCapture; capture != nil {
		calls := s.voice[[2]string{item.UserID, item.ThreadID}].Calls
		for i := range calls {
			if calls[i].CallID == capture.CallID {
				calls[i].TurnIDs = append(calls[i].TurnIDs, item.TurnID)
				calls[i].CaptureTurnIDs = append(calls[i].CaptureTurnIDs, item.TurnID)
				calls[i].Revision++
				break
			}
		}
		item.VoiceCapture = nil
	}
	cp := cloneInboxItem(item)
	cp.ID = s.nextInboxID
	if cp.Status == "" {
		cp.Status = "PENDING"
	}
	if cp.SenderKind == "" {
		cp.SenderKind = "HUMAN"
	}
	if len(cp.Payload) == 0 {
		cp.Payload = json.RawMessage(`{}`)
	}
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = s.currentTime()
	}
	s.inbox[cp.ID] = &cp
	s.inboxByReq[key] = cp.ID

	if t.LifecycleStatus == "ACTIVE" {
		now := s.currentTime()
		if t.NextReadyAt == nil || now.Before(*t.NextReadyAt) {
			t.NextReadyAt = &now
		}
	}

	ret := cloneInboxItem(cp)
	return &ret, true, nil
}

// Guard #2: Cross-bot message delivery (atomic write + wake IDLE target thread).
func (s *Store) DeliverCrossBotMessage(ctx context.Context, fromThreadID, toThreadID string, item seams.ControlInboxItem, marker ...seams.PeerWrite) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if fromThreadID != "" {
		if from, ok := s.threads[fromThreadID]; !ok {
			return seams.ErrNotFound
		} else if from.UserID != item.UserID {
			return seams.ErrForbidden
		}
	}
	toThread, ok := s.threads[toThreadID]
	if !ok {
		return seams.ErrNotFound
	}
	if toThread.UserID != item.UserID {
		return seams.ErrForbidden
	}
	if toThread.LifecycleStatus != "ACTIVE" {
		return seams.ErrConflict
	}

	item.ThreadID = toThreadID
	if item.Kind == "" {
		item.Kind = "BOT_MESSAGE"
	}
	if item.SenderKind == "" {
		item.SenderKind = "BOT"
	}
	if len(marker) > 0 {
		if marker[0].Guard.ThreadID != fromThreadID || marker[0].Event.ThreadID != fromThreadID || marker[0].Event.UserID != item.UserID {
			return seams.ErrForbidden
		}
		if err := s.verifyGuardLocked(&marker[0].Guard); err != nil {
			return err
		}
	}
	if _, inserted, err := s.enqueueControlLocked(item, true); err != nil {
		return err
	} else if inserted && len(marker) > 0 {
		if _, err = s.appendThreadEventLocked(marker[0].Event); err != nil {
			return err
		}
	}
	now := s.currentTime()
	if toThread.NextReadyAt == nil || now.Before(*toThread.NextReadyAt) {
		toThread.NextReadyAt = &now
	}
	return nil
}

// Guard #3: Deterministic swarm_done:<workerID> dedup + parent wake.
func (s *Store) NotifySwarmWorkerDone(ctx context.Context, userID, parentThreadID, workerID string, payload json.RawMessage) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	parent, ok := s.threads[parentThreadID]
	if !ok {
		return seams.ErrNotFound
	}
	if len(payload) == 0 {
		payload = json.RawMessage(`{}`)
	}
	item := seams.ControlInboxItem{
		UserID:     userID,
		ThreadID:   parentThreadID,
		RequestID:  "swarm_done:" + workerID,
		PayloadSHA: sha256Hex(payload),
		Kind:       "SYSTEM_EVENT",
		SenderKind: "SWARM",
		SenderID:   workerID,
		Payload:    payload,
		Status:     "PENDING",
	}
	// ON CONFLICT (thread_id, request_id) DO NOTHING
	if _, _, err := s.enqueueControlLocked(item, false); err != nil {
		return err
	}
	if parent.LifecycleStatus == "ACTIVE" {
		now := s.currentTime()
		if parent.NextReadyAt == nil || now.Before(*parent.NextReadyAt) {
			parent.NextReadyAt = &now
		}
	}
	return nil
}

func (s *Store) ListPendingInbox(ctx context.Context, threadID string, limit int, prioritizeTurn ...string) ([]seams.ControlInboxItem, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []seams.ControlInboxItem
	for _, it := range s.inbox {
		if it.ThreadID == threadID && it.Status == "PENDING" {
			out = append(out, cloneInboxItem(*it))
		}
	}
	priority := func(it seams.ControlInboxItem) bool {
		return len(prioritizeTurn) > 0 && prioritizeTurn[0] != "" && it.Kind != "SUBMIT" && (it.TurnID == prioritizeTurn[0] || it.Kind == "RESPOND" && it.TurnID == "")
	}
	sort.Slice(out, func(i, j int) bool {
		if priority(out[i]) != priority(out[j]) {
			return priority(out[i])
		}
		return out[i].ID < out[j].ID
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *Store) MarkInboxStatus(ctx context.Context, guard *seams.LeaseGuard, id int64, status string, responseJSON json.RawMessage) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.verifyGuardLocked(guard); err != nil {
		return err
	}
	it, ok := s.inbox[id]
	if !ok {
		return seams.ErrNotFound
	}
	it.Status = status
	if len(responseJSON) > 0 {
		it.ResponseJSON = cloneBytes(responseJSON)
	}
	return nil
}

func isActiveTurnStatus(status string) bool {
	return status == "RUNNING" || status == "WAITING" || status == "PAUSED"
}

func (s *Store) CreateTurn(ctx context.Context, guard *seams.LeaseGuard, turn seams.Turn) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.verifyGuardLocked(guard); err != nil {
		return err
	}
	if _, exists := s.turns[turn.TurnID]; exists {
		return seams.ErrConflict
	}
	if isActiveTurnStatus(turn.Status) {
		for _, existing := range s.turns {
			if existing.ThreadID == turn.ThreadID && isActiveTurnStatus(existing.Status) {
				return seams.ErrConflict
			}
		}
	}
	now := s.currentTime()
	cp := cloneTurn(turn)
	if cp.Revision == 0 {
		cp.Revision = 1
	}
	if cp.MaxRetries == 0 {
		cp.MaxRetries = 3
	}
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = now
	}
	cp.UpdatedAt = now
	s.turns[cp.TurnID] = &cp
	return nil
}

func (s *Store) GetTurn(ctx context.Context, turnID string) (*seams.Turn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	t, ok := s.turns[turnID]
	if !ok {
		return nil, seams.ErrNotFound
	}
	cp := cloneTurn(*t)
	return &cp, nil
}

func (s *Store) turnOrPendingLocked(userID, threadID, turnID string) *seams.Turn {
	if turnID == "" {
		return nil
	}
	if t := s.turns[turnID]; t != nil {
		if t.ThreadID == threadID && t.UserID == userID {
			return t
		}
		return nil
	}
	for _, it := range s.inbox {
		if it.Kind == "SUBMIT" && it.Status == "PENDING" && it.UserID == userID && it.ThreadID == threadID && it.TurnID == turnID {
			return &seams.Turn{RequestID: it.RequestID, UserID: userID, ThreadID: threadID, TurnID: turnID, Status: "QUEUED", Revision: 1, MaxRetries: 3, CreatedAt: it.CreatedAt, UpdatedAt: it.CreatedAt}
		}
	}
	return nil
}

func (s *Store) GetTurnOrPending(ctx context.Context, userID, threadID, turnID string) (*seams.Turn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	t := s.turnOrPendingLocked(userID, threadID, turnID)
	if t == nil {
		return nil, seams.ErrNotFound
	}
	cp := cloneTurn(*t)
	return &cp, nil
}

func (s *Store) GetActiveTurn(ctx context.Context, threadID string) (*seams.Turn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, t := range s.turns {
		if t.ThreadID == threadID && isActiveTurnStatus(t.Status) {
			cp := cloneTurn(*t)
			return &cp, nil
		}
	}
	return nil, seams.ErrNotFound
}

func (s *Store) ListTurnsByThread(ctx context.Context, threadID string) ([]seams.Turn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []seams.Turn
	for _, t := range s.turns {
		if t.ThreadID == threadID {
			out = append(out, cloneTurn(*t))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].TurnID < out[j].TurnID
	})
	return out, nil
}

func (s *Store) UpdateTurn(ctx context.Context, guard *seams.LeaseGuard, turn seams.Turn) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.verifyGuardLocked(guard); err != nil {
		return err
	}
	ex, ok := s.turns[turn.TurnID]
	if !ok {
		return seams.ErrNotFound
	}
	if ex.Terminal() && ex.Status != turn.Status {
		return seams.ErrConflict
	}
	if isActiveTurnStatus(turn.Status) {
		for _, other := range s.turns {
			if other.TurnID != turn.TurnID && other.ThreadID == ex.ThreadID && isActiveTurnStatus(other.Status) {
				return seams.ErrConflict
			}
		}
	}
	cp := cloneTurn(turn)
	cp.RequestID = ex.RequestID
	cp.CreatedAt = ex.CreatedAt
	cp.UpdatedAt = s.currentTime()
	s.turns[turn.TurnID] = &cp
	if cp.Terminal() {
		s.notifyLocked(seams.TurnNotification(cp))
		s.retireTurnControlsLocked(&cp)
	}
	return nil
}

func (s *Store) IncrementTurnSerialAndCancel(ctx context.Context, guard *seams.LeaseGuard, threadID, turnID string) (*seams.Turn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.verifyGuardLocked(guard); err != nil {
		return nil, err
	}
	t, ok := s.turns[turnID]
	if !ok || t.ThreadID != threadID {
		return nil, seams.ErrNotFound
	}
	if !t.Terminal() {
		s.cancelTurnLocked(t)
	}
	cp := cloneTurn(*t)
	return &cp, nil
}

func (s *Store) cancelTurnLocked(t *seams.Turn) {
	threadID := t.ThreadID
	now := s.currentTime()
	t.Serial++
	t.Revision++
	t.Status = "CANCELLED"
	t.UpdatedAt = now

	for _, inter := range s.interactions {
		if inter.ThreadID == threadID && inter.TurnID == t.TurnID && inter.Status == "PENDING" {
			inter.Status = "CANCELLED"
			n := now
			inter.ResolvedAt = &n
		}
	}
	for _, item := range s.userInbox {
		var meta struct {
			TurnID string `json:"turn_id"`
		}
		if item.ThreadID == threadID && item.Status == "OPEN" && json.Unmarshal(item.PayloadJSON, &meta) == nil && meta.TurnID == t.TurnID {
			item.Status = "CANCELLED"
			n := now
			item.ResolvedAt = &n
		}
	}
	s.retireTurnControlsLocked(t)
}

func (s *Store) retireTurnControlsLocked(t *seams.Turn) {
	for _, it := range s.inbox {
		if it.ThreadID != t.ThreadID || it.TurnID != t.TurnID || it.Status != "PENDING" {
			continue
		}
		switch it.Kind {
		case "SUBMIT", "STEER", "PAUSE", "RESUME", "RESPOND":
			it.Status = "CONSUMED"
		}
	}
}

func (s *Store) CreateRun(ctx context.Context, run seams.Run) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.runs[run.RunID]; exists {
		return seams.ErrConflict
	}
	cp := cloneRun(run)
	if cp.StartedAt.IsZero() {
		cp.StartedAt = s.currentTime()
	}
	s.runs[cp.RunID] = &cp
	return nil
}

func (s *Store) UpdateRunStatus(ctx context.Context, runID, status string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[runID]
	if !ok {
		return seams.ErrNotFound
	}
	r.Status = status
	if status != "RUNNING" {
		now := s.currentTime()
		r.EndedAt = &now
	}
	return nil
}

// --- Checkpoints, Events, Projections ---

func (s *Store) SaveCheckpoint(ctx context.Context, guard *seams.LeaseGuard, cp seams.Checkpoint) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.verifyGuardLocked(guard); err != nil {
		return err
	}
	c := seams.Checkpoint{
		ThreadID:  cp.ThreadID,
		Seq:       cp.Seq,
		UserID:    cp.UserID,
		StateJSON: cloneBytes(cp.StateJSON),
		CreatedAt: cp.CreatedAt,
	}
	if c.CreatedAt.IsZero() {
		c.CreatedAt = s.currentTime()
	}
	list := s.checkpoints[cp.ThreadID]
	for i := range list {
		if list[i].Seq == c.Seq {
			list[i] = c
			s.checkpoints[cp.ThreadID] = list
			return nil
		}
	}
	list = append(list, c)
	sort.Slice(list, func(i, j int) bool { return list[i].Seq < list[j].Seq })
	s.checkpoints[cp.ThreadID] = list
	return nil
}

func (s *Store) GetLatestCheckpoint(ctx context.Context, threadID string) (*seams.Checkpoint, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	list := s.checkpoints[threadID]
	if len(list) == 0 {
		return nil, seams.ErrNotFound
	}
	last := list[len(list)-1]
	cp := seams.Checkpoint{
		ThreadID:  last.ThreadID,
		Seq:       last.Seq,
		UserID:    last.UserID,
		StateJSON: cloneBytes(last.StateJSON),
		CreatedAt: last.CreatedAt,
	}
	return &cp, nil
}

func (s *Store) ToggleReaction(ctx context.Context, tid, requestID string, r seams.Reaction) (seams.Reaction, error) {
	if err := ctx.Err(); err != nil {
		return r, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if th := s.threads[tid]; th == nil || th.UserID != r.UserID {
		return r, seams.ErrNotFound
	}
	r.Active = true
	found := false
	for i := len(s.events[tid]) - 1; i >= 0; i-- {
		e := s.events[tid][i]
		if e.Kind != "message.reaction" || e.Status != "COMMITTED" || e.UserID != r.UserID {
			continue
		}
		var prior seams.Reaction
		if err := json.Unmarshal(e.Payload, &prior); err != nil {
			return r, err
		}
		same := prior.MessageID == r.MessageID && prior.Emoji == r.Emoji
		if requestID != "" && e.StepID == requestID {
			if !same {
				return r, seams.ErrConflict
			}
			return prior, nil
		}
		if same && !found {
			r.Active = !prior.Active
			found = true
			if requestID == "" {
				break
			}
		}
	}
	payload, _ := json.Marshal(r)
	_, err := s.appendThreadEventLocked(seams.ThreadEvent{ThreadID: tid, UserID: r.UserID, Kind: "message.reaction", Status: "COMMITTED", StepID: requestID, Payload: payload})
	return r, err
}

func (s *Store) AppendThreadEvent(ctx context.Context, guard *seams.LeaseGuard, evt seams.ThreadEvent) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.verifyGuardLocked(guard); err != nil {
		return 0, err
	}
	return s.appendThreadEventLocked(evt)
}

func (s *Store) appendThreadEventLocked(evt seams.ThreadEvent) (int64, error) {
	t, ok := s.threads[evt.ThreadID]
	if !ok {
		return 0, seams.ErrNotFound
	}
	t.LastEventSeq++
	seq := t.LastEventSeq
	cp := seams.ThreadEvent{
		ThreadID:  evt.ThreadID,
		Seq:       seq,
		UserID:    evt.UserID,
		TurnID:    evt.TurnID,
		RunID:     evt.RunID,
		StepID:    evt.StepID,
		Kind:      evt.Kind,
		Status:    evt.Status,
		Payload:   cloneBytes(evt.Payload),
		CreatedAt: evt.CreatedAt,
	}
	if cp.Status == "" {
		cp.Status = "COMMITTED"
	}
	if cp.UserID == "" {
		cp.UserID = t.UserID
	}
	if len(cp.Payload) == 0 {
		cp.Payload = json.RawMessage(`{}`)
	}
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = s.currentTime()
	}
	if cp.PublicReply() {
		if bot := s.botByThreadLocked(cp.ThreadID); bot != nil && bot.UserID == cp.UserID {
			var progress map[string]json.RawMessage
			if json.Unmarshal(bot.ProgressJSON, &progress) != nil || progress == nil {
				progress = make(map[string]json.RawMessage)
			}
			var seq int64
			_ = json.Unmarshal(progress["last_reply_seq"], &seq)
			progress["last_reply_seq"], _ = json.Marshal(seq + 1)
			progress["last_reply_at"], _ = json.Marshal(cp.CreatedAt.Format(time.RFC3339Nano))
			bot.ProgressJSON, _ = json.Marshal(progress)
		}
	}
	s.events[evt.ThreadID] = append(s.events[evt.ThreadID], cp)
	return seq, nil
}

func (s *Store) ListThreadEvents(ctx context.Context, threadID string, afterSeq int64, committedOnly bool, limit int) ([]seams.ThreadEvent, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	list := s.events[threadID]
	var out []seams.ThreadEvent
	for _, e := range list {
		if e.Seq <= afterSeq {
			continue
		}
		if committedOnly && e.Status != "COMMITTED" {
			continue
		}
		cp := e
		cp.Payload = cloneBytes(e.Payload)
		out = append(out, cp)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (s *Store) UpsertProjection(ctx context.Context, guard *seams.LeaseGuard, proj seams.Projection) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.verifyGuardLocked(guard); err != nil {
		return err
	}
	cp := seams.Projection{
		ThreadID:     proj.ThreadID,
		UserID:       proj.UserID,
		LastSeq:      proj.LastSeq,
		SnapshotJSON: cloneBytes(proj.SnapshotJSON),
		UpdatedAt:    s.currentTime(),
	}
	s.projections[proj.ThreadID] = &cp
	return nil
}

func (s *Store) GetProjection(ctx context.Context, userID, threadID string) (*seams.Projection, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, ok := s.projections[threadID]
	if !ok || p.UserID != userID {
		return nil, seams.ErrNotFound
	}
	cp := seams.Projection{
		ThreadID:     p.ThreadID,
		UserID:       p.UserID,
		LastSeq:      p.LastSeq,
		SnapshotJSON: cloneBytes(p.SnapshotJSON),
		UpdatedAt:    p.UpdatedAt,
	}
	return &cp, nil
}

// --- Session Feed (Guard #4: strict monotonic last_feed_seq + 1) ---

func (s *Store) AppendSessionFeed(ctx context.Context, userID, sessionID, kind string, payload json.RawMessage) (seams.SessionFeedEvent, error) {
	if err := ctx.Err(); err != nil {
		return seams.SessionFeedEvent{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.appendSessionFeedLocked(userID, sessionID, kind, payload)
}

func (s *Store) appendSessionFeedLocked(userID, sessionID, kind string, payload json.RawMessage) (seams.SessionFeedEvent, error) {
	sess, ok := s.sessions[sessionID]
	if !ok || (userID != "" && sess.UserID != userID) {
		return seams.SessionFeedEvent{}, seams.ErrNotFound
	}
	sess.LastFeedSeq++
	if len(payload) == 0 {
		payload = json.RawMessage(`{}`)
	}
	evt := seams.SessionFeedEvent{
		FeedSeq:    sess.LastFeedSeq,
		SessionID:  sessionID,
		Kind:       kind,
		Payload:    cloneBytes(payload),
		OccurredAt: s.currentTime(),
	}
	s.sessionFeeds[sessionID] = append(s.sessionFeeds[sessionID], evt)
	ret := evt
	ret.Payload = cloneBytes(evt.Payload)
	return ret, nil
}

func (s *Store) ListSessionFeed(ctx context.Context, userID, sessionID string, afterSeq int64, limit int) ([]seams.SessionFeedEvent, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	sess, ok := s.sessions[sessionID]
	if !ok || sess.UserID != userID {
		return nil, seams.ErrNotFound
	}
	list := s.sessionFeeds[sessionID]
	var out []seams.SessionFeedEvent
	for _, e := range list {
		if e.FeedSeq <= afterSeq {
			continue
		}
		cp := e
		cp.Payload = cloneBytes(e.Payload)
		out = append(out, cp)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

// --- Tool Steps & Codemode Journal & UNKNOWN ---

func (s *Store) CreateToolStep(ctx context.Context, guard *seams.LeaseGuard, step seams.ToolStep) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.verifyGuardLocked(guard); err != nil {
		return err
	}
	if _, exists := s.toolSteps[step.StepID]; exists {
		return seams.ErrConflict
	}
	if step.ParentStepID != "" {
		for _, ex := range s.toolSteps {
			if ex.ParentStepID == step.ParentStepID && ex.CallSeq == step.CallSeq {
				return seams.ErrConflict
			}
		}
	}
	cp := cloneToolStep(step)
	cp.UpdatedAt = s.currentTime()
	s.toolSteps[cp.StepID] = &cp
	return nil
}

func (s *Store) GetToolStep(ctx context.Context, stepID string) (*seams.ToolStep, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	st, ok := s.toolSteps[stepID]
	if !ok {
		return nil, seams.ErrNotFound
	}
	cp := cloneToolStep(*st)
	return &cp, nil
}

func (s *Store) GetCodemodeJournalStep(ctx context.Context, parentStepID string, callSeq int) (*seams.ToolStep, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, st := range s.toolSteps {
		if st.ParentStepID == parentStepID && st.CallSeq == callSeq {
			cp := cloneToolStep(*st)
			return &cp, nil
		}
	}
	return nil, seams.ErrNotFound
}

func (s *Store) UpdateToolStep(ctx context.Context, guard *seams.LeaseGuard, step seams.ToolStep) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.verifyGuardLocked(guard); err != nil {
		return err
	}
	if _, ok := s.toolSteps[step.StepID]; !ok {
		return seams.ErrNotFound
	}
	cp := cloneToolStep(step)
	cp.UpdatedAt = s.currentTime()
	s.toolSteps[step.StepID] = &cp
	return nil
}

func (s *Store) ListPendingStepsForTurn(ctx context.Context, turnID string) ([]seams.ToolStep, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []seams.ToolStep
	for _, st := range s.toolSteps {
		if st.TurnID == turnID && (st.Status == "PENDING" || st.Status == "WAITING_APPROVAL") {
			out = append(out, cloneToolStep(*st))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].StepID < out[j].StepID })
	return out, nil
}

func (s *Store) ListUnknownStepsDue(ctx context.Context, now time.Time, maxProbes, limit int) ([]seams.ToolStep, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []seams.ToolStep
	for _, st := range s.toolSteps {
		if st.Status != "UNKNOWN" || st.UnknownProbes >= maxProbes {
			continue
		}
		if st.NextProbeAt != nil && st.NextProbeAt.After(now) {
			continue
		}
		out = append(out, cloneToolStep(*st))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].NextProbeAt != nil && out[j].NextProbeAt != nil && !out[i].NextProbeAt.Equal(*out[j].NextProbeAt) {
			return out[i].NextProbeAt.Before(*out[j].NextProbeAt)
		}
		return out[i].StepID < out[j].StepID
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *Store) CountUnknownStepsForThread(ctx context.Context, threadID string) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.countUnknownLocked(threadID), nil
}

func (s *Store) countUnknownLocked(threadID string) int {
	n := 0
	for _, st := range s.toolSteps {
		if st.ThreadID == threadID && st.Status == "UNKNOWN" {
			n++
		}
	}
	return n
}

func (s *Store) ReconcileUnknownStep(ctx context.Context, threadID, stepID, outcome, adminUser, evidence, resultSummary string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.toolSteps[stepID]
	if !ok || st.ThreadID != threadID {
		return seams.ErrNotFound
	}
	now := s.currentTime()
	st.Status = outcome
	st.ReconciledBy = adminUser
	st.ReconcileEvidence = evidence
	st.ResultSummary = resultSummary
	st.UpdatedAt = now

	if s.countUnknownLocked(threadID) == 0 {
		if t, ok := s.threads[threadID]; ok {
			t.BlockedUnknown = false
			if t.LifecycleStatus == "ACTIVE" {
				n := now
				t.NextReadyAt = &n
			}
		}
		for _, item := range s.userInbox {
			if item.ThreadID == threadID && item.Kind == "UNKNOWN_RECONCILE" && item.Status == "OPEN" {
				item.Status = "RESOLVED"
				item.ResolvedBy = adminUser
				n := now
				item.ResolvedAt = &n
			}
		}
	}
	return nil
}

// --- Interactions & Unified User Inbox ---

func (s *Store) CreateInteraction(ctx context.Context, guard *seams.LeaseGuard, inter seams.Interaction) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.verifyGuardLocked(guard); err != nil {
		return err
	}
	if _, exists := s.interactions[inter.InteractionID]; exists {
		return seams.ErrConflict
	}
	cp := cloneInteraction(inter)
	if cp.Status == "" {
		cp.Status = "PENDING"
	}
	if len(cp.PromptJSON) == 0 {
		cp.PromptJSON = json.RawMessage(`{}`)
	}
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = s.currentTime()
	}
	s.interactions[cp.InteractionID] = &cp
	s.notifyLocked(seams.InteractionNotification(cp))
	return nil
}

func (s *Store) GetInteraction(ctx context.Context, interactionID string) (*seams.Interaction, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	inter, ok := s.interactions[interactionID]
	if !ok {
		return nil, seams.ErrNotFound
	}
	cp := cloneInteraction(*inter)
	return &cp, nil
}

func (s *Store) SupersedeDesktopTakeover(ctx context.Context, guard *seams.LeaseGuard, steerID int64, interactionID, summary string, ev seams.ThreadEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if guard == nil || guard.ThreadID != ev.ThreadID {
		return seams.ErrFenced
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.verifyGuardLocked(guard); err != nil {
		return err
	}
	turn, steer, step, inter := s.turns[ev.TurnID], s.inbox[steerID], s.toolSteps[ev.StepID], s.interactions[interactionID]
	if turn == nil || turn.Status != "WAITING" || turn.ThreadID != ev.ThreadID || turn.UserID != ev.UserID ||
		steer == nil || steer.TurnID != ev.TurnID || steer.ThreadID != ev.ThreadID || steer.Kind != "STEER" || steer.Status != "PENDING" ||
		step == nil || step.TurnID != ev.TurnID || step.Status != "WAITING_APPROVAL" || step.ToolName != "desktop_action" ||
		inter == nil || inter.StepID != ev.StepID || inter.TurnID != ev.TurnID || inter.UserID != ev.UserID || inter.ThreadID != ev.ThreadID || inter.Kind != "DESKTOP_TAKEOVER" || inter.Status != "PENDING" {
		return seams.ErrConflict
	}
	for _, other := range s.toolSteps {
		if other.ThreadID == ev.ThreadID && other.Status == "UNKNOWN" || other.TurnID == ev.TurnID && other.StepID != ev.StepID && (other.Status == "PENDING" || other.Status == "WAITING_APPROVAL") {
			return seams.ErrConflict
		}
	}
	for _, it := range s.userInbox {
		if it.UserID != ev.UserID || it.ThreadID != ev.ThreadID || it.Kind != "DESKTOP_TAKEOVER" || it.Status != "OPEN" || it.DedupKey != "DESKTOP_TAKEOVER:"+ev.StepID {
			continue
		}
		var ref struct {
			ID string `json:"interaction_id"`
		}
		if json.Unmarshal(it.PayloadJSON, &ref) != nil || ref.ID != interactionID {
			continue
		}
		payload := seams.TakeoverClosedPayload(it.ItemID, ev.ThreadID)
		if _, err := s.appendSessionFeedLocked(ev.UserID, it.SessionID, "inbox.resolved", payload); err != nil {
			return err
		}
		now := s.currentTime()
		it.Status, it.ResolvedAt = "CANCELLED", &now
		inter.Status, inter.DecisionJSON, inter.ResolvedAt = "CANCELLED", json.RawMessage(seams.SupersededTakeover), &now
		step.Status, step.ResultSummary, step.ResultJSON, step.UpdatedAt = "COMPLETED", summary, json.RawMessage(seams.SupersededTakeover), now
		if _, err := s.appendThreadEventLocked(ev); err != nil {
			return err
		}
		_, err := s.appendUserFeedLocked(ev.UserID, "inbox.resolved", payload)
		return err
	}
	return seams.ErrConflict
}

func (s *Store) ResolveInteraction(ctx context.Context, interactionID, status, resolvedBy string, decisionJSON json.RawMessage) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	inter, ok := s.interactions[interactionID]
	if !ok {
		return seams.ErrNotFound
	}
	if inter.Kind == "DESKTOP_TAKEOVER" && inter.Status != "PENDING" {
		return seams.ErrConflict
	}
	inter.Status = status
	inter.ResolvedBy = resolvedBy
	if len(decisionJSON) > 0 {
		inter.DecisionJSON = cloneBytes(decisionJSON)
	}
	now := s.currentTime()
	inter.ResolvedAt = &now
	return nil
}

func (s *Store) CancelPendingInteractionsForThread(ctx context.Context, threadID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.currentTime()
	for _, inter := range s.interactions {
		if inter.ThreadID == threadID && inter.Status == "PENDING" {
			inter.Status = "CANCELLED"
			n := now
			inter.ResolvedAt = &n
		}
	}
	return nil
}

func (s *Store) OpenUserInboxItem(ctx context.Context, item seams.UserInboxItem) (*seams.UserInboxItem, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ex := range s.userInbox {
		if ex.UserID == item.UserID && ex.DedupKey == item.DedupKey && ex.Status == "OPEN" {
			cp := cloneUserInboxItem(*ex)
			return &cp, nil
		}
	}
	cp := cloneUserInboxItem(item)
	cp.Status = "OPEN"
	if cp.Priority == 0 {
		cp.Priority = 50
	}
	if len(cp.PayloadJSON) == 0 {
		cp.PayloadJSON = json.RawMessage(`{}`)
	}
	if len(cp.LineageJSON) == 0 {
		cp.LineageJSON = json.RawMessage(`{}`)
	}
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = s.currentTime()
	}
	s.userInbox[cp.ItemID] = &cp
	ret := cloneUserInboxItem(cp)
	return &ret, nil
}

func (s *Store) GetUserInboxItem(ctx context.Context, userID, itemID string) (*seams.UserInboxItem, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	it, ok := s.userInbox[itemID]
	if !ok || it.UserID != userID {
		return nil, seams.ErrNotFound
	}
	cp := cloneUserInboxItem(*it)
	return &cp, nil
}

func (s *Store) ListUserInboxItems(ctx context.Context, userID, status string) ([]seams.UserInboxItem, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []seams.UserInboxItem
	for _, it := range s.userInbox {
		if it.UserID != userID {
			continue
		}
		if status != "" && it.Status != status {
			continue
		}
		out = append(out, cloneUserInboxItem(*it))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Priority != out[j].Priority {
			return out[i].Priority > out[j].Priority
		}
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ItemID < out[j].ItemID
	})
	return out, nil
}

func (s *Store) ListUserInboxItemsPage(ctx context.Context, userID, status string, after *seams.InboxCursor, limit int) ([]seams.UserInboxItem, *seams.InboxCursor, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	all, err := s.ListUserInboxItems(ctx, userID, status)
	if err != nil {
		return nil, nil, err
	}
	filtered := all
	if after != nil {
		filtered = make([]seams.UserInboxItem, 0, len(all))
		for _, it := range all {
			if it.Priority < after.Priority ||
				(it.Priority == after.Priority && it.CreatedAt.After(after.CreatedAt)) ||
				(it.Priority == after.Priority && it.CreatedAt.Equal(after.CreatedAt) && it.ItemID > after.ItemID) {
				filtered = append(filtered, it)
			}
		}
	}
	var next *seams.InboxCursor
	if len(filtered) > limit {
		filtered = filtered[:limit]
		last := filtered[limit-1]
		next = &seams.InboxCursor{
			Priority:  last.Priority,
			CreatedAt: last.CreatedAt,
			ItemID:    last.ItemID,
		}
	}
	return filtered, next, nil
}

func (s *Store) HasSessionAlwaysAllow(ctx context.Context, userID, sessionID, botID, workspaceID, toolName string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if userID == "" || sessionID == "" || toolName == "" {
		return false, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, it := range s.userInbox {
		if it.UserID != userID || it.SessionID != sessionID || it.Kind != "APPROVAL" || it.Status != "RESOLVED" {
			continue
		}
		var payload struct {
			InteractionID string `json:"interaction_id"`
			ToolName      string `json:"tool_name"`
			BotID         string `json:"bot_id"`
			WorkspaceID   string `json:"workspace_id"`
		}
		if json.Unmarshal(it.PayloadJSON, &payload) != nil {
			continue
		}
		if !strings.EqualFold(payload.ToolName, toolName) || payload.InteractionID == "" {
			continue
		}
		inter, ok := s.interactions[payload.InteractionID]
		if !ok || inter == nil || (inter.UserID != "" && inter.UserID != userID) {
			continue
		}
		var prompt struct {
			BotID       string `json:"bot_id"`
			WorkspaceID string `json:"workspace_id"`
		}
		if len(inter.PromptJSON) > 0 && json.Unmarshal(inter.PromptJSON, &prompt) != nil {
			continue
		}
		if (it.BotID != "" && it.BotID != botID) || (prompt.BotID != "" && prompt.BotID != botID) || (prompt.WorkspaceID != "" && prompt.WorkspaceID != workspaceID) {
			continue
		}
		effBot := payload.BotID
		if effBot == "" {
			effBot = it.BotID
		}
		if effBot == "" {
			effBot = prompt.BotID
		}
		effWS := payload.WorkspaceID
		if effWS == "" {
			effWS = prompt.WorkspaceID
		}
		if effBot != botID || effWS != workspaceID {
			continue
		}
		var res struct {
			Decision string `json:"decision"`
		}
		if json.Unmarshal(inter.DecisionJSON, &res) == nil &&
			strings.EqualFold(strings.TrimSpace(res.Decision), "ALWAYS_ALLOW_IN_SESSION") {
			return true, nil
		}
	}
	return false, nil
}

func (s *Store) ResolveUserInboxItem(ctx context.Context, userID, itemID, status, resolvedBy string) (*seams.UserInboxItem, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	it, ok := s.userInbox[itemID]
	if !ok || it.UserID != userID {
		return nil, seams.ErrNotFound
	}
	if it.Kind == "DESKTOP_TAKEOVER" && it.Status != "OPEN" {
		return nil, seams.ErrConflict
	}
	it.Status = status
	it.ResolvedBy = resolvedBy
	now := s.currentTime()
	it.ResolvedAt = &now
	cp := cloneUserInboxItem(*it)
	return &cp, nil
}

func (s *Store) CancelOpenInboxItemsForThread(ctx context.Context, threadID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.currentTime()
	for _, it := range s.userInbox {
		if it.ThreadID == threadID && it.Status == "OPEN" {
			it.Status = "CANCELLED"
			n := now
			it.ResolvedAt = &n
		}
	}
	return nil
}

// --- Swarm ---

func (s *Store) CreateSwarmJob(ctx context.Context, job seams.SwarmJob) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.swarmJobs[job.JobID]; exists {
		return seams.ErrConflict
	}
	cp := job
	cp.EndedAt = cloneTimePtr(job.EndedAt)
	if cp.Status == "" {
		cp.Status = "RUNNING"
	}
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = s.currentTime()
	}
	s.swarmJobs[cp.JobID] = &cp
	return nil
}

func (s *Store) GetSwarmJob(ctx context.Context, jobID string) (*seams.SwarmJob, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	j, ok := s.swarmJobs[jobID]
	if !ok {
		return nil, seams.ErrNotFound
	}
	cp := *j
	cp.EndedAt = cloneTimePtr(j.EndedAt)
	return &cp, nil
}

func (s *Store) UpdateSwarmJobStatus(ctx context.Context, jobID, status string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	j, ok := s.swarmJobs[jobID]
	if !ok {
		return seams.ErrNotFound
	}
	j.Status = status
	if status != "RUNNING" {
		now := s.currentTime()
		j.EndedAt = &now
	}
	return nil
}

func (s *Store) CreateSwarmWorker(ctx context.Context, worker seams.SwarmWorker, thread seams.Thread) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.swarmWorkers[worker.WorkerID]; exists {
		return seams.ErrConflict
	}
	if _, exists := s.threads[thread.ThreadID]; exists {
		return seams.ErrConflict
	}
	now := s.currentTime()
	th := cloneThread(thread)
	if th.Kind == "" {
		th.Kind = "SWARM_WORKER"
	}
	if th.LifecycleStatus == "" {
		th.LifecycleStatus = "ACTIVE"
	}
	if th.CreatedAt.IsZero() {
		th.CreatedAt = now
	}
	s.threads[th.ThreadID] = &th

	w := cloneSwarmWorker(worker)
	w.ThreadID = th.ThreadID
	if w.Status == "" {
		w.Status = "QUEUED"
	}
	if len(w.TelemetryJSON) == 0 {
		w.TelemetryJSON = json.RawMessage(`{}`)
	}
	w.UpdatedAt = now
	s.swarmWorkers[w.WorkerID] = &w
	return nil
}

func (s *Store) GetSwarmWorker(ctx context.Context, workerID string) (*seams.SwarmWorker, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	w, ok := s.swarmWorkers[workerID]
	if !ok {
		return nil, seams.ErrNotFound
	}
	cp := cloneSwarmWorker(*w)
	return &cp, nil
}

func (s *Store) GetSwarmWorkerByThread(ctx context.Context, threadID string) (*seams.SwarmWorker, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, w := range s.swarmWorkers {
		if w.ThreadID == threadID {
			cp := cloneSwarmWorker(*w)
			return &cp, nil
		}
	}
	return nil, seams.ErrNotFound
}

func (s *Store) ListSwarmWorkersByJob(ctx context.Context, jobID string) ([]seams.SwarmWorker, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []seams.SwarmWorker
	for _, w := range s.swarmWorkers {
		if w.JobID == jobID {
			out = append(out, cloneSwarmWorker(*w))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].WorkerID < out[j].WorkerID })
	return out, nil
}

func (s *Store) CountActiveSwarmWorkers(ctx context.Context, sessionID string) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	n := 0
	for _, w := range s.swarmWorkers {
		if w.Status != "QUEUED" && w.Status != "RUNNING" {
			continue
		}
		if j, ok := s.swarmJobs[w.JobID]; ok && j.SessionID == sessionID {
			n++
		}
	}
	return n, nil
}

func (s *Store) UpdateSwarmWorker(ctx context.Context, worker seams.SwarmWorker) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.swarmWorkers[worker.WorkerID]; !ok {
		return seams.ErrNotFound
	}
	cp := cloneSwarmWorker(worker)
	cp.UpdatedAt = s.currentTime()
	s.swarmWorkers[worker.WorkerID] = &cp
	return nil
}

// --- Artifacts, Skills, MCP Bindings, Snapshots ---

func (s *Store) CreateArtifact(ctx context.Context, art seams.Artifact) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.artifacts[art.ArtifactID]; exists {
		return seams.ErrConflict
	}
	cp := art
	if art.PointContext != nil {
		pc := *art.PointContext
		cp.PointContext = &pc
	}
	cp.ExpiresAt = cloneTimePtr(art.ExpiresAt)
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = s.currentTime()
	}
	s.artifacts[cp.ArtifactID] = &cp
	return nil
}

func (s *Store) GetArtifact(ctx context.Context, userID, artifactID string) (*seams.Artifact, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	a, ok := s.artifacts[artifactID]
	if !ok || a.UserID != userID {
		return nil, seams.ErrNotFound
	}
	cp := *a
	if a.PointContext != nil {
		pc := *a.PointContext
		cp.PointContext = &pc
	}
	cp.ExpiresAt = cloneTimePtr(a.ExpiresAt)
	return &cp, nil
}

func (s *Store) ListSkills(ctx context.Context, userID string) ([]seams.Skill, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []seams.Skill
	for _, sk := range s.skills {
		if !sk.Enabled || sk.Status == "ARCHIVED" {
			continue
		}
		if sk.OwnerUserID == "" || sk.OwnerUserID == userID {
			cp := cloneSkill(*sk)
			if cp.Slug == "" {
				cp.Slug = normalizeSkillSlug("", cp.Name)
			}
			if cp.Description == "" {
				cp.Description = cp.Summary
			}
			if len(cp.Environments) == 0 {
				cp.Environments = []string{"CLOUD", "LOCAL"}
			}
			if cp.Status == "" {
				cp.Status = "ACTIVE"
			}
			out = append(out, cp)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Version < out[j].Version
	})
	return out, nil
}

func (s *Store) PublishSkill(ctx context.Context, skill seams.Skill) error {
	skill.DefaultGlobal = true
	_, _, err := s.UpsertSkill(ctx, skill, "PERSON", skill.OwnerUserID)
	return err
}

func (s *Store) ListMCPBindings(ctx context.Context, userID, sessionID string) ([]seams.MCPBinding, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []seams.MCPBinding
	for _, b := range s.mcpBindings {
		if !b.Enabled {
			continue
		}
		switch b.ScopeKind {
		case "GLOBAL":
			out = append(out, *b)
		case "USER":
			if b.ScopeID == userID || b.UserID == userID {
				out = append(out, *b)
			}
		case "SESSION":
			if b.ScopeID == sessionID && (b.UserID == "" || b.UserID == userID) {
				out = append(out, *b)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (s *Store) CreateMCPBinding(ctx context.Context, b seams.MCPBinding) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.mcpBindings[b.BindingID]; exists {
		return seams.ErrConflict
	}
	for _, ex := range s.mcpBindings {
		if ex.ScopeKind == b.ScopeKind && ex.ScopeID == b.ScopeID && ex.Name == b.Name {
			return seams.ErrConflict
		}
	}
	cp := b
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = s.currentTime()
	}
	s.mcpBindings[cp.BindingID] = &cp
	return nil
}

func (s *Store) CreateWorkspaceSnapshot(ctx context.Context, snap seams.WorkspaceSnapshot) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.snapshots[snap.SnapshotID]; exists {
		return seams.ErrConflict
	}
	cp := snap
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = s.currentTime()
	}
	s.snapshots[cp.SnapshotID] = &cp
	return nil
}

func (s *Store) ListWorkspaceSnapshots(ctx context.Context, userID, workspaceID string) ([]seams.WorkspaceSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []seams.WorkspaceSnapshot
	for _, sn := range s.snapshots {
		if sn.UserID == userID && sn.WorkspaceID == workspaceID {
			out = append(out, *sn)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].SnapshotID < out[j].SnapshotID
	})
	return out, nil
}

// --- Deep copy helpers ---

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func cloneBytes(b []byte) []byte {
	if b == nil {
		return nil
	}
	cp := make([]byte, len(b))
	copy(cp, b)
	return cp
}

func cloneTimePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	cp := *t
	return &cp
}

func cloneInt64Ptr(p *int64) *int64 {
	if p == nil {
		return nil
	}
	cp := *p
	return &cp
}

func cloneSession(v seams.Session) seams.Session {
	v.ChannelJSON = cloneBytes(v.ChannelJSON)
	return v
}

func cloneWorkspace(v seams.Workspace) seams.Workspace {
	v.LastSeenAt = cloneTimePtr(v.LastSeenAt)
	return v
}

func cloneThread(v seams.Thread) seams.Thread {
	v.LeaseExpiresAt = cloneTimePtr(v.LeaseExpiresAt)
	v.NextReadyAt = cloneTimePtr(v.NextReadyAt)
	return v
}

func cloneBot(v seams.Bot) seams.Bot {
	v.ProfileJSON = cloneBytes(v.ProfileJSON)
	v.ProgressJSON = cloneBytes(v.ProgressJSON)
	v.BudgetMicros = cloneInt64Ptr(v.BudgetMicros)
	return v
}

func cloneInboxItem(v seams.ControlInboxItem) seams.ControlInboxItem {
	v.Payload = cloneBytes(v.Payload)
	v.ResponseJSON = cloneBytes(v.ResponseJSON)
	return v
}

func cloneTurn(v seams.Turn) seams.Turn {
	v.RetryAt = cloneTimePtr(v.RetryAt)
	v.OptionsJSON = cloneBytes(v.OptionsJSON)
	return v
}

func cloneRun(v seams.Run) seams.Run {
	v.EndedAt = cloneTimePtr(v.EndedAt)
	return v
}

func cloneToolStep(v seams.ToolStep) seams.ToolStep {
	v.NextProbeAt = cloneTimePtr(v.NextProbeAt)
	v.ResultJSON = cloneBytes(v.ResultJSON)
	return v
}

func cloneInteraction(v seams.Interaction) seams.Interaction {
	v.PromptJSON = cloneBytes(v.PromptJSON)
	v.DecisionJSON = cloneBytes(v.DecisionJSON)
	v.ResolvedAt = cloneTimePtr(v.ResolvedAt)
	return v
}

func cloneUserInboxItem(v seams.UserInboxItem) seams.UserInboxItem {
	v.PayloadJSON = cloneBytes(v.PayloadJSON)
	v.LineageJSON = cloneBytes(v.LineageJSON)
	v.ResolvedAt = cloneTimePtr(v.ResolvedAt)
	return v
}

func cloneSwarmWorker(v seams.SwarmWorker) seams.SwarmWorker {
	v.TelemetryJSON = cloneBytes(v.TelemetryJSON)
	v.DeadlineAt = cloneTimePtr(v.DeadlineAt)
	return v
}

func (s *Store) HasCompletedScreenshot(ctx context.Context, userID, threadID, turnID, workspaceID string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, st := range s.toolSteps {
		if st.UserID == userID && st.ThreadID == threadID && st.TurnID == turnID && st.WorkspaceID == workspaceID && st.ToolName == "desktop_screenshot" && st.Status == "COMPLETED" {
			return true, nil
		}
	}
	return false, nil
}
