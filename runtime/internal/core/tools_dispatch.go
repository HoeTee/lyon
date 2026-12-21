package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/codemode"
	"github.com/king-ly01/lyon-core/internal/middleware"
	"github.com/king-ly01/lyon-core/internal/seams"
)

const (
	maxActiveBotsPerSession         = 8
	maxActiveSwarmWorkersPerSession = 12
	maxBotMessageHopCount           = 8
)

// parkedStepMeta is persisted in tool_steps.ResultJSON when a tool parks the turn in WAITING.
type parkedStepMeta struct {
	InteractionID string          `json:"interaction_id,omitempty"`
	Kind          string          `json:"kind,omitempty"` // APPROVAL | QUESTION | SWARM_WAIT
	ToolCallID    string          `json:"tool_call_id,omitempty"`
	ToolName      string          `json:"tool_name,omitempty"`
	ArgsDigest    string          `json:"args_digest,omitempty"`
	ArgsJSON      json.RawMessage `json:"args_json,omitempty"`
	WaitingJobID  string          `json:"waiting_job_id,omitempty"`
	WaitAll       bool            `json:"wait_all,omitempty"`
}

// toolExecCtx carries per-dispatch context that tools and middlewares need without mutating seams.
type toolExecCtx struct {
	workspaceID   string
	thread        *seams.Thread
	bot           *seams.Bot
	turn          *seams.Turn
	activeRun     *ActiveRun
	toolCallID    string
	hopCount      int
	approvedSteps map[string]string // step_id -> approved args_digest (verified HUMAN_ORIGIN approval)
}

type toolExecCtxKey struct{}

func withToolExecCtx(ctx context.Context, tc *toolExecCtx) context.Context {
	return context.WithValue(ctx, toolExecCtxKey{}, tc)
}

func getToolExecCtx(ctx context.Context) *toolExecCtx {
	tc, _ := ctx.Value(toolExecCtxKey{}).(*toolExecCtx)
	return tc
}

// coreToolSchemas defines required JSON fields aligned with FixedBuiltinToolDefs().
func coreToolSchemas() map[string]middleware.RequiredFields {
	return map[string]middleware.RequiredFields{
		"fs_read":        {Required: []string{"path"}},
		"fs_tree":        {},
		"fs_search":      {}, // accepts either "pattern" or "query" (checked in executor)
		"fs_write":       {Required: []string{"path", "content"}},
		"apply_patch":    {Required: []string{"patch"}},
		"exec":           {}, // accepts either "command" or "argv" (checked in executor)
		"web_search":     {Required: []string{"query"}},
		"web_fetch":      {Required: []string{"url"}},
		"tools_search":   {Required: []string{"query"}},
		"tools_describe": {}, // accepts either "names" or "name" (checked in executor)
		"codemode_exec":  {Required: []string{"script"}},
		"ask_question":   {Required: []string{"question"}},
		"swarm_spawn":    {Required: []string{"tasks"}},
		"swarm_wait":     {Required: []string{"job_id"}},
		"swarm_cancel":   {}, // accepts "job_id" or "worker_id" (checked in executor)
		"bot_dispatch":   {Required: []string{"action"}},
	}
}

// approvalAwarePolicy wraps seams.PolicyAndApproval so an already human-approved
// (stepID, argsDigest) executes on resume without re-asking, while unapproved/rejected
// steps still strictly pass through PolicyAndApproval.
type approvalAwarePolicy struct {
	inner seams.PolicyAndApproval
}

func (p *approvalAwarePolicy) Evaluate(ctx context.Context, req seams.PolicyEvalReq) (seams.PolicyDecision, error) {
	if p.inner == nil {
		return seams.PolicyAllow, nil
	}
	dec, err := p.inner.Evaluate(ctx, req)
	if err != nil || dec != seams.PolicyAsk {
		return dec, err
	}
	// Check if this exact step + argsDigest was explicitly approved by HUMAN_ORIGIN.
	if tc := getToolExecCtx(ctx); tc != nil && len(tc.approvedSteps) > 0 {
		digest := middleware.CanonicalArgsDigest(req.ArgsJSON)
		for _, approvedDigest := range tc.approvedSteps {
			if approvedDigest == digest {
				return seams.PolicyAllow, nil
			}
		}
	}
	return dec, nil
}

func (p *approvalAwarePolicy) OpenInboxItem(ctx context.Context, item seams.InboxItemSpec) (string, error) {
	return p.inner.OpenInboxItem(ctx, item)
}

func (p *approvalAwarePolicy) ResolveInboxItem(ctx context.Context, pr seams.Principal, itemID string, resolution []byte) error {
	return p.inner.ResolveInboxItem(ctx, pr, itemID, resolution)
}

// buildToolChain constructs the full onion chain:
// ToolOtelMiddleware -> PolicyAndHitl -> JsonSchemaValidate -> EffectSandwich ->
// FileMutationQueue -> SpillPolicy -> SecretRedaction -> executor
// SecretRedaction is strictly INNER to SpillPolicy so >64 KiB outputs are fully
// redacted BEFORE spilling to COS/MinIO.
func (b *Brain) buildToolChain() middleware.ToolHandler {
	pol := b.Policy
	if pol == nil {
		pol = NewPolicyEngine(b.Repo, nil)
	}
	wrappedPolicy := &approvalAwarePolicy{inner: pol}

	return middleware.ChainTool(
		b.executeToolFinal,
		middleware.ToolOtelMiddleware(b.Logger, nil),
		middleware.PolicyAndHitl(wrappedPolicy, b.onApprovalPark),
		middleware.JsonSchemaValidate(coreToolSchemas()),
		middleware.EffectSandwich(b.Repo),
		b.mutationQueue.Middleware(),
		middleware.SpillPolicy(b.Repo, b.Artifacts, middleware.DefaultMaxInlineBytes),
		middleware.SecretRedaction(),
	)
}

func (b *Brain) appendFeed(ctx context.Context, userID, sessionID, kind string, payload json.RawMessage) {
	if b.Repo == nil {
		return
	}
	if sessionID != "" {
		_, _ = b.Repo.AppendSessionFeed(ctx, userID, sessionID, kind, payload)
	}
	if userID != "" {
		_, _ = b.Repo.AppendUserFeed(ctx, userID, kind, payload)
	}
}

func (b *Brain) onApprovalPark(ctx context.Context, req *middleware.ToolReq, _ seams.PolicyDecision) error {
	tc := getToolExecCtx(ctx)
	interID := "int_" + uuid.NewString()[:12]

	toolCallID := ""
	if tc != nil {
		toolCallID = tc.toolCallID
	}
	argsDigest := middleware.CanonicalArgsDigest(req.ArgsJSON)
	metaBytes, _ := json.Marshal(parkedStepMeta{
		InteractionID: interID,
		Kind:          "APPROVAL",
		ToolCallID:    toolCallID,
		ToolName:      req.ToolName,
		ArgsDigest:    argsDigest,
		ArgsJSON:      req.ArgsJSON,
	})
	step := seams.ToolStep{
		StepID:       req.StepID,
		UserID:       req.UserID,
		ThreadID:     req.ThreadID,
		TurnID:       req.TurnID,
		RunID:        req.RunID,
		ParentStepID: req.ParentStepID,
		CallSeq:      req.CallSeq,
		ToolName:     req.ToolName,
		Idempotent:   req.Idempotent,
		Status:       "WAITING_APPROVAL",
		ArgsDigest:   argsDigest,
		WorkspaceID:  req.WorkspaceID,
		ResultJSON:   metaBytes,
		UpdatedAt:    time.Now().UTC(),
	}
	// Persist tool_steps BEFORE interactions to satisfy PostgreSQL FK interactions_step_id_fkey.
	if _, err := b.Repo.GetToolStep(ctx, req.StepID); err == nil {
		if err := b.Repo.UpdateToolStep(ctx, req.LeaseGuard, step); err != nil {
			return err
		}
	} else {
		if err := b.Repo.CreateToolStep(ctx, req.LeaseGuard, step); err != nil {
			return err
		}
	}

	promptBytes, _ := json.Marshal(map[string]any{
		"tool_name":      req.ToolName,
		"args":           req.ArgsJSON,
		"execution_kind": req.ExecutionKind,
		"workspace_id":   req.WorkspaceID,
		"bot_id":         tc.botID(),
	})
	if err := b.Repo.CreateInteraction(ctx, req.LeaseGuard, seams.Interaction{
		InteractionID: interID,
		UserID:        req.UserID,
		ThreadID:      req.ThreadID,
		TurnID:        req.TurnID,
		StepID:        req.StepID,
		Kind:          "APPROVAL",
		PromptJSON:    promptBytes,
		Status:        "PENDING",
		CreatedAt:     time.Now().UTC(),
	}); err != nil {
		return err
	}

	botID := ""
	if tc != nil && tc.bot != nil {
		botID = tc.bot.BotID
	}
	inboxPayload, _ := json.Marshal(map[string]any{
		"interaction_id": interID,
		"turn_id":        req.TurnID,
		"step_id":        req.StepID, "bot_id": botID, "workspace_id": req.WorkspaceID,
		"tool_name": req.ToolName,
		"args":      req.ArgsJSON,
	})
	itemID, err := b.Policy.OpenInboxItem(ctx, seams.InboxItemSpec{
		UserID:      req.UserID,
		SessionID:   req.SessionID,
		ThreadID:    req.ThreadID,
		BotID:       botID,
		Kind:        "APPROVAL",
		Priority:    80,
		DedupKey:    "approval:" + req.StepID,
		Title:       fmt.Sprintf("Approve %s execution", req.ToolName),
		PayloadJSON: inboxPayload,
	})
	if err != nil {
		return err
	}

	feedPayload, _ := json.Marshal(map[string]any{
		"item_id":        itemID,
		"interaction_id": interID,
		"kind":           "APPROVAL",
		"thread_id":      req.ThreadID,
		"step_id":        req.StepID,
	})
	b.appendFeed(ctx, req.UserID, req.SessionID, "inbox.opened", feedPayload)
	return nil
}

// dispatchToolCall resolves workspace metadata and invokes the full tool onion chain.
func (b *Brain) dispatchToolCall(
	ctx context.Context,
	guard *seams.LeaseGuard,
	tc *toolExecCtx,
	stepID, parentStepID string,
	callSeq int,
	toolName string,
	argsJSON json.RawMessage,
) (*middleware.ToolResp, error) {
	if len(bytes.TrimSpace(argsJSON)) == 0 {
		argsJSON = json.RawMessage(`{}`)
	}

	ctx = withToolExecCtx(ctx, tc)
	ws, err := b.resolveWorkspaceForArgs(ctx, tc.thread.UserID, tc.thread.SessionID, argsJSON)
	if errors.Is(err, seams.ErrWorkspaceOffline) || errors.Is(err, seams.ErrNotFound) {
		switch toolName {
		case "fs_read", "fs_tree", "fs_search":
			return workspaceOfflineResponse(), nil
		case "swarm_spawn", "web_search", "web_fetch", "brain.bot_read_history", "brain.recall_memory", "brain.load_skill":
			// Control-plane tools do not require a workspace.
			err = nil
		}
	}
	if tc.turn.TargetWorkspaceID != "" && err != nil {
		return nil, err
	}
	wsID := ""
	execKind := "CLOUD"
	policyProfile := "default"
	if err == nil && ws != nil {
		wsID = ws.WorkspaceID
		execKind = ws.ExecutionKind
		policyProfile = ws.PolicyProfile
	}

	req := &middleware.ToolReq{
		UserID:        tc.thread.UserID,
		SessionID:     tc.thread.SessionID,
		ThreadID:      tc.thread.ThreadID,
		TurnID:        tc.turn.TurnID,
		RunID:         tc.activeRun.RunID,
		StepID:        stepID,
		ParentStepID:  parentStepID,
		CallSeq:       callSeq,
		ThreadKind:    tc.thread.Kind,
		ExecutionKind: execKind,
		PolicyProfile: policyProfile,
		WorkspaceID:   wsID,
		ToolName:      toolName,
		Idempotent:    IsIdempotentTool(toolName),
		ArgsJSON:      argsJSON,
		LeaseGuard:    guard,
		Serial:        tc.turn.Serial,
	}

	scoped := *tc
	scoped.workspaceID = wsID
	resp, callErr := b.toolChain(withToolExecCtx(ctx, &scoped), req)
	if callErr != nil && !req.Idempotent && isUnknownOutcomeErr(callErr) {
		_ = b.Repo.SetThreadBlockedUnknown(ctx, req.ThreadID, true)
	}
	return resp, callErr
}

func isUnknownOutcomeErr(err error) bool {
	return errors.Is(err, middleware.ErrStepOutcomeUnknown)
}

// Only classify transport failures as ambiguous after dispatching a mutation.
func ambiguousHostFailure(ctx context.Context, err error) bool {
	return ctx.Err() == nil || isUnknownOutcomeErr(err) || errors.Is(err, seams.ErrWorkspaceOffline) || errors.Is(err, context.DeadlineExceeded)
}

func workspaceOfflineResponse() *middleware.ToolResp {
	return &middleware.ToolResp{IsError: true, ErrorCode: "WORKSPACE_OFFLINE", Output: "WORKSPACE_OFFLINE: target workspace is currently offline (run /cloud to wake cloud computer, attach local workspace, or use web_search for web queries)"}
}

func (b *Brain) executeToolFinal(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
	switch req.ToolName {
	case "fs_read", "fs_tree", "fs_search", "fs_write", "apply_patch", "exec":
		return b.execWorkspaceTool(ctx, req)
	case "exec_pty":
		return b.execPtyTool(ctx, req)
	case "artifact_read":
		return b.execArtifactRead(ctx, req)
	case "web_search":
		return b.execWebSearchV7(ctx, req)
	case "web_fetch":
		return b.execWebFetchV7(ctx, req)
	case "tools_search":
		return b.execToolsSearch(ctx, req)
	case "tools_describe":
		return b.execToolsDescribe(ctx, req)
	case "codemode_exec":
		return b.execCodemode(ctx, req)
	case "ask_question":
		return b.execAskQuestion(ctx, req)
	case "swarm_spawn":
		return b.execSwarmSpawn(ctx, req)
	case "swarm_wait":
		return b.execSwarmWait(ctx, req)
	case "swarm_cancel":
		return b.execSwarmCancel(ctx, req)
	case "skill_load", "brain.load_skill":
		return b.execSkillLoad(ctx, req)
	case "skill_propose":
		return b.execSkillPropose(ctx, req)
	case "memory_save":
		cp := *req
		cp.ToolName = "brain.remember"
		return b.execBrainTool(ctx, &cp)
	case "memory_recall":
		cp := *req
		cp.ToolName = "brain.recall_memory"
		return b.execBrainTool(ctx, &cp)
	case "bot_read_history":
		cp := *req
		cp.ToolName = "brain.bot_read_history"
		return b.execBrainTool(ctx, &cp)
	case "brain.bot_read_history", "brain.remember", "brain.recall_memory", "brain.schedule":
		return b.execBrainTool(ctx, req)
	case "bot_dispatch":
		return b.execBotDispatch(ctx, req)
	default:
		return b.execDynamicMCPTool(ctx, req)
	}
}

// resolveWorkspaceForArgs resolves AUTO (prefer LOCAL if RUNNING, else CLOUD), explicit LOCAL, or explicit CLOUD.
func (b *Brain) resolveWorkspaceForArgs(ctx context.Context, userID, sessionID string, argsJSON json.RawMessage) (*seams.Workspace, error) {
	var pref struct {
		Workspace string `json:"workspace"`
	}
	_ = json.Unmarshal(argsJSON, &pref)
	mode := strings.ToUpper(strings.TrimSpace(pref.Workspace))
	var target string
	if tc := getToolExecCtx(ctx); tc != nil && tc.turn != nil {
		target = tc.turn.TargetWorkspaceID
		if mode != "LOCAL" && mode != "CLOUD" {
			if target != "" {
				return b.Repo.GetWorkspace(ctx, userID, target)
			}
			mode = tc.turn.ExecutionHint
		}
	}

	sess, err := b.Repo.GetSession(ctx, userID, sessionID)
	if err != nil {
		return nil, err
	}

	var defaultWS *seams.Workspace
	if sess.DefaultWorkspaceID != "" {
		defaultWS, err = b.Repo.GetWorkspace(ctx, userID, sess.DefaultWorkspaceID)
		if err != nil && !errors.Is(err, seams.ErrNotFound) {
			return nil, err
		}
	}
	if defaultWS != nil && defaultWS.ExecutionKind == "LOCAL" {
		if mode == "LOCAL" || (mode != "CLOUD" && (defaultWS.Status == "RUNNING" || defaultWS.Status == "ONLINE")) {
			return defaultWS, nil
		}
	}
	if mode != "LOCAL" {
		lookupCloud := func(id string) (*seams.Workspace, error) {
			if id == "" {
				return nil, nil
			}
			if defaultWS != nil && id == defaultWS.WorkspaceID && defaultWS.ExecutionKind == "CLOUD" {
				return defaultWS, nil
			}
			ws, err := b.Repo.GetWorkspace(ctx, userID, id)
			if errors.Is(err, seams.ErrNotFound) || (ws != nil && ws.ExecutionKind != "CLOUD") {
				return nil, nil
			}
			return ws, err
		}
		if ws, err := lookupCloud(sess.CloudWorkspaceID); ws != nil || err != nil {
			return ws, err
		}
		computer, err := b.Repo.GetUserComputer(ctx, userID)
		if err != nil && !errors.Is(err, seams.ErrNotFound) {
			return nil, err
		}
		if computer != nil {
			if ws, err := lookupCloud(computer.CloudWorkspaceID); ws != nil || err != nil {
				return ws, err
			}
		}
		if defaultWS != nil && (mode != "CLOUD" || defaultWS.ExecutionKind == "CLOUD") {
			return defaultWS, nil
		}
	}
	// Legacy single-workspace turns can have a pinned target but no cloud binding.
	if mode == "CLOUD" && target != "" {
		return b.Repo.GetWorkspace(ctx, userID, target)
	}
	return nil, seams.ErrWorkspaceOffline
}

func (b *Brain) resolveThreadMount(ctx context.Context, wsID, threadID string) (worktreeID string, readOnly bool) {
	if wsID == "" || threadID == "" {
		return "", false
	}
	mounts, err := b.Repo.ListActiveWorkspaceMounts(ctx, wsID)
	if err != nil {
		return "", false
	}
	for _, m := range mounts {
		if m.ThreadID == threadID && m.Status == "ACTIVE" {
			switch m.MountMode {
			case "BORROWED_RO":
				return "", true
			case "BORROWED_WORKTREE":
				wt := strings.TrimPrefix(m.WorktreeRelPath, ".worktrees/")
				if wt == "" {
					wt = m.MountID
				}
				return wt, false
			}
		}
	}
	return "", false
}

func (b *Brain) execWorkspaceTool(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
	if b.ExecHost == nil || req.WorkspaceID == "" {
		if req.Idempotent {
			return workspaceOfflineResponse(), nil
		}
		return nil, fmt.Errorf("%w: %v", middleware.ErrStepOutcomeUnknown, seams.ErrWorkspaceOffline)
	}

	tc := getToolExecCtx(ctx)
	worktreeID, readOnly := b.resolveThreadMount(ctx, req.WorkspaceID, req.ThreadID)
	if (req.ThreadKind == "SWARM_WORKER" || (tc != nil && tc.thread != nil && tc.thread.Kind == "SWARM_WORKER")) && !readOnly && worktreeID == "" {
		return nil, errors.New("SWARM_WORKER: missing or inaccessible active workspace_mount")
	}
	if readOnly && (req.ToolName == "fs_write" || req.ToolName == "apply_patch") {
		return &middleware.ToolResp{
			IsError:   true,
			ErrorCode: "READ_ONLY_MOUNT",
			Output:    "READ_ONLY_MOUNT: cannot mutate files on a BORROWED_RO workspace mount",
		}, nil
	}

	var epoch int64
	if req.LeaseGuard != nil {
		epoch = req.LeaseGuard.LeaseEpoch
	}
	frame := &handsv1.HostFrame{
		StepID:      req.StepID,
		Priority:    handsv1.PriorityNormal,
		ThreadID:    req.ThreadID,
		LeaseEpoch:  epoch,
		WorktreeID:  worktreeID,
		ReadOnly:    readOnly,
		WorkspaceID: req.WorkspaceID,
	}

	switch req.ToolName {
	case "fs_read":
		var a struct {
			Path   string `json:"path"`
			Offset int64  `json:"offset"`
			Limit  int32  `json:"limit"`
		}
		_ = json.Unmarshal(req.ArgsJSON, &a)
		frame.Fs = &handsv1.FsRequest{Op: handsv1.FsOpRead, RelPath: a.Path, Offset: a.Offset, Limit: a.Limit}
	case "fs_tree":
		var a struct {
			Path  string `json:"path"`
			Glob  string `json:"glob"`
			Limit int32  `json:"limit"`
		}
		_ = json.Unmarshal(req.ArgsJSON, &a)
		frame.Fs = &handsv1.FsRequest{Op: handsv1.FsOpTree, RelPath: a.Path, GlobFilter: a.Glob, Limit: a.Limit, RespectIgnore: true}
	case "fs_search":
		var a struct {
			Pattern string `json:"pattern"`
			Query   string `json:"query"`
			Glob    string `json:"glob"`
			Path    string `json:"path"`
			Limit   int32  `json:"limit"`
		}
		_ = json.Unmarshal(req.ArgsJSON, &a)
		pat := a.Pattern
		if pat == "" {
			pat = a.Query
		}
		if pat == "" {
			return &middleware.ToolResp{IsError: true, ErrorCode: "INVALID_ARGS", Output: "INVALID_ARGS: pattern is required for fs_search"}, nil
		}
		frame.Fs = &handsv1.FsRequest{Op: handsv1.FsOpSearch, RelPath: a.Path, QueryPattern: pat, GlobFilter: a.Glob, Limit: a.Limit, RespectIgnore: true}
	case "fs_write":
		var a struct {
			Path         string `json:"path"`
			Content      string `json:"content"`
			ExpectedETag string `json:"expected_etag"`
		}
		_ = json.Unmarshal(req.ArgsJSON, &a)
		frame.Fs = &handsv1.FsRequest{Op: handsv1.FsOpWrite, RelPath: a.Path, Content: []byte(a.Content), ExpectedETag: a.ExpectedETag}
	case "apply_patch":
		var a struct {
			Patch string `json:"patch"`
		}
		_ = json.Unmarshal(req.ArgsJSON, &a)
		frame.Fs = &handsv1.FsRequest{Op: handsv1.FsOpPatch, RefuseUnread: true, Content: []byte(a.Patch)}
	case "exec":
		var a struct {
			Command    string   `json:"command"`
			Argv       []string `json:"argv"`
			Cwd        string   `json:"cwd"`
			KeepPty    bool     `json:"keep_pty"`
			TimeoutSec uint32   `json:"timeout_sec"`
		}
		_ = json.Unmarshal(req.ArgsJSON, &a)
		argv := a.Argv
		if len(argv) == 0 && strings.TrimSpace(a.Command) != "" {
			argv = []string{"sh", "-c", a.Command}
		}
		if len(argv) == 0 {
			return &middleware.ToolResp{IsError: true, ErrorCode: "INVALID_ARGS", Output: "INVALID_ARGS: command or argv is required for exec"}, nil
		}
		frame.Exec = &handsv1.ExecRequest{
			Op:         handsv1.ExecOpRun,
			Argv:       argv,
			CwdRel:     a.Cwd,
			KeepPty:    a.KeepPty,
			TimeoutSec: a.TimeoutSec,
		}
		stepApproved := tc != nil && tc.approvedSteps[req.StepID] != ""
		if !stepApproved {
			if pe, ok := b.Policy.(*PolicyEngine); ok {
				stepApproved = pe.hasSessionAlwaysAllow(ctx, req.UserID, req.SessionID, "exec")
			}
		}
		if stepApproved {
			frame.ApprovalID = "apr_" + req.StepID
			frame.ActionSHA = computeExecActionSHA(argv, a.Cwd)
		}
	}

	if tc != nil && tc.activeRun != nil {
		tc.activeRun.InFlight.Store(req.StepID, req.WorkspaceID)
		defer tc.activeRun.InFlight.Delete(req.StepID)
	}

	res, err := b.ExecHost.Call(ctx, req.WorkspaceID, frame)
	if err != nil {
		if req.Idempotent && errors.Is(err, seams.ErrWorkspaceOffline) {
			return workspaceOfflineResponse(), nil
		}
		if !req.Idempotent && ambiguousHostFailure(ctx, err) {
			// Any transport/offline/timeout error after PENDING on a non-idempotent step
			// yields UNKNOWN so it is NEVER blindly re-executed (D5 / Invariant I4).
			return nil, fmt.Errorf("%w: %v", middleware.ErrStepOutcomeUnknown, err)
		}
		return nil, err
	}
	if res == nil {
		return &middleware.ToolResp{Output: "ok"}, nil
	}

	out := formatDaemonResult(res)
	if res.ErrorCode != "" || res.Status == "FAILED" || res.ExitCode != 0 {
		code := res.ErrorCode
		if code == "" {
			code = "EXEC_FAILED"
		}
		return &middleware.ToolResp{
			IsError:    true,
			ErrorCode:  code,
			Output:     out,
			Data:       res.PayloadJSON,
			ArtifactID: res.ArtifactID,
		}, nil
	}
	return &middleware.ToolResp{
		Output:     out,
		Data:       res.PayloadJSON,
		ArtifactID: res.ArtifactID,
	}, nil
}

// computeExecActionSHA matches hands.ComputeActionSHA(argv, cwdRel) byte-for-byte
// so human-approved exec frames pass ws-daemon's one-shot approval anti-replay verification.
func computeExecActionSHA(argv []string, cwdRel string) string {
	b, _ := json.Marshal(struct {
		Argv   []string `json:"argv"`
		CwdRel string   `json:"cwd_rel"`
	}{
		Argv:   argv,
		CwdRel: cwdRel,
	})
	return hashDigest(string(b))
}

func formatDaemonResult(res *seams.DaemonResult) string {
	if res == nil {
		return ""
	}
	if len(res.PayloadJSON) > 0 {
		return string(res.PayloadJSON)
	}
	if res.ErrorMessage != "" {
		return res.ErrorMessage
	}
	if res.ErrorCode != "" {
		return res.ErrorCode
	}
	if res.ETag != "" {
		return fmt.Sprintf(`{"status":"%s","etag":"%s"}`, res.Status, res.ETag)
	}
	return fmt.Sprintf(`{"status":"%s","exit_code":%d}`, res.Status, res.ExitCode)
}

func (b *Brain) execWebSearch(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
	if b.WebSearch == nil {
		return &middleware.ToolResp{IsError: true, ErrorCode: "WEBSEARCH_UNAVAILABLE", Output: "web_search provider not configured"}, nil
	}
	var a struct {
		Query      string `json:"query"`
		MaxResults int    `json:"max_results"`
	}
	_ = json.Unmarshal(req.ArgsJSON, &a)
	hits, err := b.WebSearch.Search(ctx, seams.WebSearchReq{Query: a.Query, MaxResults: a.MaxResults})
	if err != nil {
		return &middleware.ToolResp{IsError: true, ErrorCode: "WEBSEARCH_ERROR", Output: err.Error()}, nil
	}
	data, _ := json.Marshal(hits)
	return &middleware.ToolResp{Output: string(data), Data: data}, nil
}

func (b *Brain) execWebFetch(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
	if b.WebSearch == nil {
		return &middleware.ToolResp{IsError: true, ErrorCode: "WEBFETCH_UNAVAILABLE", Output: "web_fetch provider not configured"}, nil
	}
	var a struct {
		URL      string `json:"url"`
		MaxBytes int64  `json:"max_bytes"`
	}
	_ = json.Unmarshal(req.ArgsJSON, &a)
	res, err := b.WebSearch.FetchClean(ctx, a.URL, a.MaxBytes)
	if err != nil {
		return &middleware.ToolResp{IsError: true, ErrorCode: "WEBFETCH_ERROR", Output: err.Error()}, nil
	}
	data, _ := json.Marshal(res)
	return &middleware.ToolResp{Output: string(data), Data: data}, nil
}

type dynamicToolEntry struct {
	Name        string          `json:"name"`
	Server      string          `json:"server,omitempty"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

type toolCatalogReader interface {
	GetToolCatalog(ctx context.Context, sessionID string) ([]byte, error)
}

func (b *Brain) loadDynamicToolCatalog(ctx context.Context, userID, sessionID string) []dynamicToolEntry {
	entries := brainTools()
	seen := make(map[string]struct{})
	tc := getToolExecCtx(ctx)
	botID := tc.botID()
	workspaceID := ""
	if tc != nil {
		workspaceID = tc.workspaceID
	}

	// M6: Load Effective MCP Servers + real mcp_tool_cache entries (normalized as mcp.<server>.<tool>).
	for _, eff := range b.EffectiveMCPServers(ctx, userID, botID) {
		for _, t := range eff.Tools {
			fullName := "mcp." + eff.Server.Name + "." + t.ToolName
			if _, ok := seen[fullName]; ok {
				continue
			}
			seen[fullName] = struct{}{}
			schema := t.InputSchemaJSON
			if len(schema) == 0 {
				schema = json.RawMessage(`{"type":"object"}`)
			}
			entries = append(entries, dynamicToolEntry{
				Name:        fullName,
				Server:      eff.Server.Name,
				Description: t.Description,
				Parameters:  schema,
			})
		}
	}

	if cr, ok := b.Cache.(toolCatalogReader); ok && cr != nil {
		appendCatalogBlob := func(raw []byte) {
			if len(raw) == 0 {
				return
			}
			var list []dynamicToolEntry
			if json.Unmarshal(raw, &list) == nil {
				for _, e := range list {
					if e.Name != "" && !strings.HasPrefix(e.Name, "brain.") {
						if _, dup := seen[e.Name]; !dup {
							seen[e.Name] = struct{}{}
							entries = append(entries, e)
						}
					}
				}
				return
			}
			var wrapped struct {
				Tools []dynamicToolEntry `json:"tools"`
			}
			if json.Unmarshal(raw, &wrapped) == nil {
				for _, e := range wrapped.Tools {
					if e.Name != "" && !strings.HasPrefix(e.Name, "brain.") {
						if _, dup := seen[e.Name]; !dup {
							seen[e.Name] = struct{}{}
							entries = append(entries, e)
						}
					}
				}
			}
		}

		// Read workspace-scoped catalog first (so LOCAL/CLOUD never clobber each other),
		// then fallback to legacy sessionID key.
		loadedWorkspace := false
		if workspaceID != "" {
			if raw, err := cr.GetToolCatalog(ctx, workspaceID); err == nil && len(raw) > 0 {
				appendCatalogBlob(raw)
				loadedWorkspace = true
			}
		}
		if !loadedWorkspace && sessionID != "" && sessionID != workspaceID {
			if raw, err := cr.GetToolCatalog(ctx, sessionID); err == nil && len(raw) > 0 {
				appendCatalogBlob(raw)
			}
		}
	}

	if bindings, err := b.Repo.ListMCPBindings(ctx, userID, sessionID); err == nil {
		for _, bind := range bindings {
			if _, ok := seen[bind.Name]; !ok && !strings.HasPrefix(bind.Name, "brain.") {
				seen[bind.Name] = struct{}{}
				entries = append(entries, dynamicToolEntry{
					Name:        bind.Name,
					Server:      bind.Name,
					Description: fmt.Sprintf("MCP binding (%s) at %s", bind.Transport, bind.EndpointURL),
					Parameters:  json.RawMessage(`{"type":"object"}`),
				})
			}
		}
	}
	return entries
}

func (b *Brain) execToolsSearch(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
	var a struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}
	_ = json.Unmarshal(req.ArgsJSON, &a)
	if a.Limit <= 0 {
		a.Limit = 10
	}
	q := strings.ToLower(strings.TrimSpace(a.Query))
	all := b.loadDynamicToolCatalog(ctx, req.UserID, req.SessionID)
	matches := make([]dynamicToolEntry, 0)
	for _, e := range all {
		if q == "" || strings.Contains(strings.ToLower(e.Name), q) ||
			strings.Contains(strings.ToLower(e.Description), q) ||
			strings.Contains(strings.ToLower(e.Server), q) {
			matches = append(matches, dynamicToolEntry{
				Name:        e.Name,
				Server:      e.Server,
				Description: e.Description,
			})
			if len(matches) >= a.Limit {
				break
			}
		}
	}
	data, _ := json.Marshal(matches)
	return &middleware.ToolResp{Output: string(data), Data: data}, nil
}

func (b *Brain) execToolsDescribe(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
	var a struct {
		Names []string `json:"names"`
		Name  string   `json:"name"`
	}
	_ = json.Unmarshal(req.ArgsJSON, &a)
	if len(a.Names) == 0 && a.Name != "" {
		a.Names = []string{a.Name}
	}
	if len(a.Names) == 0 {
		return &middleware.ToolResp{IsError: true, ErrorCode: "INVALID_ARGS", Output: "INVALID_ARGS: names is required for tools_describe"}, nil
	}
	want := make(map[string]struct{}, len(a.Names))
	for _, n := range a.Names {
		want[n] = struct{}{}
	}
	all := b.loadDynamicToolCatalog(ctx, req.UserID, req.SessionID)
	var found []dynamicToolEntry
	for _, e := range all {
		if _, ok := want[e.Name]; ok {
			found = append(found, e)
		}
	}
	data, _ := json.Marshal(found)
	return &middleware.ToolResp{Output: string(data), Data: data}, nil
}

// safeCodemodeJournal wraps RepoJournalStore so an UNKNOWN child step is never overwritten as FAILED.
type safeCodemodeJournal struct {
	inner *codemode.RepoJournalStore
	repo  seams.Repository
}

func (s *safeCodemodeJournal) LookupJournal(ctx context.Context, parentStepID string, callSeq int) (*codemode.JournalEntry, error) {
	return s.inner.LookupJournal(ctx, parentStepID, callSeq)
}

func (s *safeCodemodeJournal) SaveJournal(ctx context.Context, entry codemode.JournalEntry) error {
	if existing, err := s.repo.GetToolStep(ctx, entry.ChildStepID); err == nil && existing != nil {
		if existing.Status == "UNKNOWN" && entry.Status == "FAILED" {
			return nil
		}
	}
	return s.inner.SaveJournal(ctx, entry)
}

func (b *Brain) execCodemode(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
	if b.Codemode == nil {
		return &middleware.ToolResp{IsError: true, ErrorCode: "CODEMODE_UNAVAILABLE", Output: "codemode supervisor not configured"}, nil
	}
	var a struct {
		Script string `json:"script"`
	}
	_ = json.Unmarshal(req.ArgsJSON, &a)

	// Mark parent step with is_codemode=true & script_source for crash/restart replay.
	if st, err := b.Repo.GetToolStep(ctx, req.StepID); err == nil && st != nil {
		st.IsCodemode = true
		st.ScriptSource = a.Script
		st.UpdatedAt = time.Now().UTC()
		_ = b.Repo.UpdateToolStep(ctx, req.LeaseGuard, *st)
	}

	return b.runCodemodeScript(ctx, req.LeaseGuard, getToolExecCtx(ctx), req.StepID, req.WorkspaceID, a.Script)
}

func (b *Brain) runCodemodeScript(
	ctx context.Context,
	guard *seams.LeaseGuard,
	tc *toolExecCtx,
	parentStepID, workspaceID, script string,
) (*middleware.ToolResp, error) {
	journal := &safeCodemodeJournal{
		repo: b.Repo,
		inner: &codemode.RepoJournalStore{
			Repo: b.Repo,
			Meta: codemode.RepoJournalMeta{
				UserID:      tc.thread.UserID,
				ThreadID:    tc.thread.ThreadID,
				TurnID:      tc.turn.TurnID,
				RunID:       tc.activeRun.RunID,
				WorkspaceID: workspaceID,
				LeaseGuard:  guard,
			},
		},
	}

	var hitUnknown error
	caller := func(cctx context.Context, childStepID string, callSeq int, toolName string, args json.RawMessage) (json.RawMessage, error) {
		if toolName == "codemode_exec" {
			return nil, errors.New("nested codemode_exec is forbidden")
		}
		resp, err := b.dispatchToolCall(cctx, guard, tc, childStepID, parentStepID, callSeq, toolName, args)
		if err != nil {
			if isUnknownOutcomeErr(err) {
				hitUnknown = err
			}
			return nil, err
		}
		if resp == nil {
			return json.RawMessage(`null`), nil
		}
		if resp.IsError {
			return nil, errors.New(resp.Output)
		}
		if len(bytes.TrimSpace(resp.Data)) > 0 && json.Valid(resp.Data) {
			return resp.Data, nil
		}
		outJSON, _ := json.Marshal(map[string]any{
			"output":      resp.Output,
			"artifact_id": resp.ArtifactID,
			"truncated":   resp.Truncated,
		})
		return outJSON, nil
	}

	res, err := b.Codemode.Run(ctx, parentStepID, script, journal, caller)
	if hitUnknown != nil {
		return nil, hitUnknown
	}
	if err != nil {
		if errors.Is(err, seams.ErrParked) {
			return nil, seams.ErrParked
		}
		return &middleware.ToolResp{
			IsError:   true,
			ErrorCode: "CODEMODE_ERROR",
			Output:    err.Error(),
		}, nil
	}
	return &middleware.ToolResp{
		Output: string(res),
		Data:   res,
	}, nil
}

func (b *Brain) execAskQuestion(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
	if req.ThreadKind == "SWARM_WORKER" {
		return &middleware.ToolResp{
			IsError:   true,
			ErrorCode: "POLICY_REQUIRES_USER_APPROVAL",
			Output:    "POLICY_REQUIRES_USER_APPROVAL: swarm worker cannot invoke ask_question",
		}, nil
	}
	tc := getToolExecCtx(ctx)
	if tc != nil && tc.bot != nil && !tc.bot.IsPrimary {
		return &middleware.ToolResp{
			IsError:   true,
			ErrorCode: "PRIMARY_BOT_ONLY",
			Output:    "PRIMARY_BOT_ONLY: only the primary bot may invoke ask_question",
		}, nil
	}

	var a struct {
		Question string   `json:"question"`
		Options  []string `json:"options"`
	}
	_ = json.Unmarshal(req.ArgsJSON, &a)

	interID := "int_" + uuid.NewString()[:12]
	if err := b.Repo.CreateInteraction(ctx, req.LeaseGuard, seams.Interaction{
		InteractionID: interID,
		UserID:        req.UserID,
		ThreadID:      req.ThreadID,
		TurnID:        req.TurnID,
		StepID:        req.StepID,
		Kind:          "QUESTION",
		PromptJSON:    req.ArgsJSON,
		Status:        "PENDING",
		CreatedAt:     time.Now().UTC(),
	}); err != nil {
		return nil, err
	}

	botID := ""
	toolCallID := ""
	if tc != nil {
		if tc.bot != nil {
			botID = tc.bot.BotID
		}
		toolCallID = tc.toolCallID
	}
	payload, _ := json.Marshal(map[string]any{
		"interaction_id": interID,
		"turn_id":        req.TurnID,
		"step_id":        req.StepID,
		"question":       a.Question,
		"options":        a.Options,
	})
	item, err := b.Repo.OpenUserInboxItem(ctx, seams.UserInboxItem{
		ItemID:      "inb_" + uuid.NewString()[:12],
		UserID:      req.UserID,
		SessionID:   req.SessionID,
		ThreadID:    req.ThreadID,
		BotID:       botID,
		Kind:        "QUESTION",
		Priority:    60,
		DedupKey:    "question:" + req.StepID,
		Title:       a.Question,
		PayloadJSON: payload,
		Status:      "OPEN",
		CreatedAt:   time.Now().UTC(),
	})
	if err != nil {
		return nil, err
	}
	feedPayload, _ := json.Marshal(map[string]any{
		"item_id":        item.ItemID,
		"interaction_id": interID,
		"kind":           "QUESTION",
		"thread_id":      req.ThreadID,
	})
	b.appendFeed(ctx, req.UserID, req.SessionID, "inbox.opened", feedPayload)

	metaBytes, _ := json.Marshal(parkedStepMeta{
		InteractionID: interID,
		Kind:          "QUESTION",
		ToolCallID:    toolCallID,
		ToolName:      "ask_question",
		ArgsDigest:    middleware.CanonicalArgsDigest(req.ArgsJSON),
		ArgsJSON:      req.ArgsJSON,
	})
	if st, err := b.Repo.GetToolStep(ctx, req.StepID); err == nil && st != nil {
		st.Status = "WAITING_APPROVAL"
		st.ResultJSON = metaBytes
		st.UpdatedAt = time.Now().UTC()
		_ = b.Repo.UpdateToolStep(ctx, req.LeaseGuard, *st)
	}

	return nil, seams.ErrParked
}

func (b *Brain) execSwarmSpawn(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
	var a struct {
		Tasks []struct {
			Role     string `json:"role"`
			Prompt   string `json:"prompt"`
			ReadOnly bool   `json:"read_only"`
		} `json:"tasks"`
		Workspace string `json:"workspace"`
	}
	if err := json.Unmarshal(req.ArgsJSON, &a); err != nil || len(a.Tasks) == 0 {
		return &middleware.ToolResp{IsError: true, ErrorCode: "INVALID_ARGS", Output: "INVALID_ARGS: tasks array is required"}, nil
	}

	activeCount, err := b.Repo.CountActiveSwarmWorkers(ctx, req.SessionID)
	if err != nil {
		return nil, err
	}
	if activeCount+len(a.Tasks) > maxActiveSwarmWorkersPerSession {
		return &middleware.ToolResp{
			IsError:   true,
			ErrorCode: "QUOTA_EXCEEDED",
			Output:    fmt.Sprintf("QUOTA_EXCEEDED: max_active_swarm_workers (%d) exceeded (active=%d requested=%d)", maxActiveSwarmWorkersPerSession, activeCount, len(a.Tasks)),
		}, nil
	}

	tc := getToolExecCtx(ctx)
	ownerBotID := ""
	ownerSlug := "bot"
	if tc != nil && tc.bot != nil {
		ownerBotID = tc.bot.BotID
		ownerSlug = tc.bot.Slug
	} else if tc != nil && tc.thread != nil {
		ownerBotID = tc.thread.OwnerBotID
	}

	ws, err := b.resolveWorkspaceForArgs(ctx, req.UserID, req.SessionID, req.ArgsJSON)
	if err != nil && !errors.Is(err, seams.ErrNotFound) && !errors.Is(err, seams.ErrWorkspaceOffline) {
		return nil, err
	}
	if ws == nil {
		for _, task := range a.Tasks {
			if !task.ReadOnly {
				return workspaceOfflineResponse(), nil
			}
		}
	}
	jobID := "job_" + uuid.NewString()[:12]
	now := time.Now().UTC()
	if err := b.Repo.CreateSwarmJob(ctx, seams.SwarmJob{
		JobID:          jobID,
		UserID:         req.UserID,
		SessionID:      req.SessionID,
		ParentThreadID: req.ThreadID,
		ParentTurnID:   req.TurnID,
		Status:         "RUNNING",
		CreatedAt:      now,
	}); err != nil {
		return nil, err
	}

	type spawnedWorkerInfo struct {
		WorkerID  string `json:"worker_id"`
		ThreadID  string `json:"thread_id"`
		Role      string `json:"role"`
		MountMode string `json:"mount_mode"`
		ReadOnly  bool   `json:"read_only"`
	}
	spawned := make([]spawnedWorkerInfo, 0, len(a.Tasks))

	for idx, task := range a.Tasks {
		workerID := "wrk_" + uuid.NewString()[:12]
		workerThreadID := "thr_w_" + uuid.NewString()[:12]

		mountID := ""
		mountMode := "BORROWED_RO"
		worktreeRel := ""
		readOnly := task.ReadOnly

		if ws != nil {
			if !task.ReadOnly && b.ExecHost != nil {
				// Serialize git worktree creation under "__git_meta__".
				lockKey := ws.WorkspaceID + ":" + middleware.GitMetaLockKey
				release, lErr := b.mutationQueue.Acquire(ctx, lockKey)
				if lErr != nil {
					return nil, lErr
				}
				var epoch int64
				if req.LeaseGuard != nil {
					epoch = req.LeaseGuard.LeaseEpoch
				}
				wtRes, wtErr := b.ExecHost.Call(ctx, ws.WorkspaceID, &handsv1.HostFrame{
					StepID:      fmt.Sprintf("%s:wt:%d", req.StepID, idx),
					ThreadID:    req.ThreadID,
					LeaseEpoch:  epoch,
					WorkspaceID: ws.WorkspaceID,
					Worktree: &handsv1.WorktreeReq{
						Op:         handsv1.WorktreeOpCreate,
						WorktreeID: workerID,
					},
				})
				release()

				if wtErr == nil && wtRes != nil && wtRes.ErrorCode == "" && wtRes.Status != "FAILED" {
					mountMode = "BORROWED_WORKTREE"
					worktreeRel = ".worktrees/" + workerID
					readOnly = false
				} else if isNotGitRepo(wtRes, wtErr) {
					// Automatic downgrade to read-only mount for non-git workspaces.
					mountMode = "BORROWED_RO"
					worktreeRel = ""
					readOnly = true
				} else {
					// Fallback safely to BORROWED_RO on worktree failure rather than corrupting main dir.
					errCode := ""
					errMsg := ""
					if wtRes != nil {
						errCode = wtRes.ErrorCode
						errMsg = wtRes.ErrorMessage
					}
					b.Logger.WarnContext(ctx, "swarm worktree create failed; downgrading to BORROWED_RO",
						"workspace_id", ws.WorkspaceID, "worker_id", workerID, "err", wtErr, "code", errCode, "msg", errMsg)
					mountMode = "BORROWED_RO"
					worktreeRel = ""
					readOnly = true
				}
			}
		}

		readyAt := now
		workerThread := seams.Thread{
			ThreadID:        workerThreadID,
			UserID:          req.UserID,
			SessionID:       req.SessionID,
			ParentThreadID:  req.ThreadID,
			AgentName:       task.Role,
			Kind:            "SWARM_WORKER",
			LifecycleStatus: string(LifecycleActive),
			OwnerBotID:      ownerBotID,
			ParentStepID:    req.StepID,
			NextReadyAt:     &readyAt,
			CreatedAt:       now,
		}
		worker := seams.SwarmWorker{
			WorkerID:  workerID,
			JobID:     jobID,
			UserID:    req.UserID,
			ThreadID:  workerThreadID,
			RoleDesc:  task.Role,
			Status:    "QUEUED",
			UpdatedAt: now,
		}
		// Persist worker thread & swarm_worker BEFORE workspace_mounts so PG FK constraints
		// (workspace_mounts.thread_id -> threads, swarm_workers.mount_id -> workspace_mounts) are satisfied.
		if err := b.Repo.CreateSwarmWorker(ctx, worker, workerThread); err != nil {
			return nil, err
		}

		if ws != nil {
			mountID = "mnt_" + uuid.NewString()[:12]
			if err := b.Repo.CreateWorkspaceMount(ctx, seams.WorkspaceMount{
				MountID:         mountID,
				UserID:          req.UserID,
				WorkspaceID:     ws.WorkspaceID,
				ThreadID:        workerThreadID,
				Alias:           "default",
				MountMode:       mountMode,
				WorktreeRelPath: worktreeRel,
				Status:          "ACTIVE",
				CreatedAt:       now,
			}); err != nil {
				return nil, err
			}
			worker.MountID = mountID
			if err := b.Repo.UpdateSwarmWorker(ctx, worker); err != nil {
				return nil, err
			}
		}

		if ws == nil {
			mountMode = ""
		}
		if err := b.appendWorkerProgress(ctx, req.LeaseGuard, req.UserID, req.ThreadID, req.TurnID, worker); err != nil {
			return nil, err
		}
		wrappedPrompt := WrapProvenance("bot:"+ownerSlug, "swarm_task", "INFORMATION_ONLY", task.Prompt)
		payload, _ := json.Marshal(map[string]any{
			"content":   wrappedPrompt,
			"job_id":    jobID,
			"worker_id": workerID,
			"role":      task.Role,
		})
		_, _, err := b.Repo.EnqueueControl(ctx, seams.ControlInboxItem{
			UserID:     req.UserID,
			ThreadID:   workerThreadID,
			RequestID:  "swarm_start:" + workerID,
			Kind:       "SUBMIT",
			SenderKind: "BOT",
			SenderID:   ownerBotID,
			Payload:    payload,
			Status:     "PENDING",
			CreatedAt:  now,
		})
		if err != nil {
			return nil, err
		}

		spawned = append(spawned, spawnedWorkerInfo{
			WorkerID:  workerID,
			ThreadID:  workerThreadID,
			Role:      task.Role,
			MountMode: mountMode,
			ReadOnly:  readOnly,
		})
	}

	feedPayload, _ := json.Marshal(map[string]any{
		"job_id":  jobID,
		"status":  "RUNNING",
		"workers": spawned,
	})
	_, _ = b.Repo.AppendSessionFeed(ctx, req.UserID, req.SessionID, "swarm.updated", feedPayload)
	b.triggerPoll()

	out, _ := json.Marshal(map[string]any{
		"job_id":  jobID,
		"workers": spawned,
	})
	return &middleware.ToolResp{Output: string(out), Data: out}, nil
}

func isNotGitRepo(res *seams.DaemonResult, err error) bool {
	if res != nil && (strings.EqualFold(res.ErrorCode, "NOT_GIT_REPO") || strings.Contains(strings.ToUpper(res.ErrorMessage), "NOT_GIT_REPO")) {
		return true
	}
	if err != nil && strings.Contains(strings.ToUpper(err.Error()), "NOT_GIT_REPO") {
		return true
	}
	return false
}

func (b *Brain) execSwarmWait(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
	var a struct {
		JobID   string `json:"job_id"`
		WaitAll *bool  `json:"wait_all"`
	}
	_ = json.Unmarshal(req.ArgsJSON, &a)
	waitAll := true
	if a.WaitAll != nil {
		waitAll = *a.WaitAll
	}

	workers, allTerm, anyTerm, err := CheckJobTerminal(ctx, b.Repo, a.JobID)
	if err != nil {
		return &middleware.ToolResp{IsError: true, ErrorCode: "SWARM_NOT_FOUND", Output: err.Error()}, nil
	}

	ready := allTerm
	if !waitAll {
		ready = anyTerm
	}
	if ready {
		// Consume any already-delivered SWARM completion inbox items for this job so they
		// do not trigger a redundant follow-up turn after swarm_wait already returned them.
		if items, lErr := b.Repo.ListPendingInbox(ctx, req.ThreadID, 50); lErr == nil {
			for _, it := range items {
				if p, ok := ParseSwarmDonePayload(it); ok && p.JobID == a.JobID {
					_ = b.Repo.MarkInboxStatus(ctx, req.LeaseGuard, it.ID, "CONSUMED", nil)
				}
			}
		}
		summary := FormatSwarmBatchSummary(a.JobID, workers)
		data, _ := json.Marshal(map[string]any{
			"job_id":  a.JobID,
			"workers": workers,
			"summary": summary,
		})
		return &middleware.ToolResp{Output: summary, Data: data}, nil
	}

	// Park parent turn in WAITING (zero Brain memory while waiting).
	tc := getToolExecCtx(ctx)
	toolCallID := ""
	if tc != nil {
		toolCallID = tc.toolCallID
	}
	metaBytes, _ := json.Marshal(parkedStepMeta{
		Kind:         "SWARM_WAIT",
		ToolCallID:   toolCallID,
		ToolName:     "swarm_wait",
		WaitingJobID: a.JobID,
		WaitAll:      waitAll,
	})
	if st, err := b.Repo.GetToolStep(ctx, req.StepID); err == nil && st != nil {
		st.ResultJSON = metaBytes
		st.UpdatedAt = time.Now().UTC()
		_ = b.Repo.UpdateToolStep(ctx, req.LeaseGuard, *st)
	}
	return nil, seams.ErrParked
}

func (b *Brain) execSwarmCancel(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
	var a struct {
		JobID    string `json:"job_id"`
		WorkerID string `json:"worker_id"`
		Reason   string `json:"reason"`
	}
	_ = json.Unmarshal(req.ArgsJSON, &a)
	if a.JobID == "" && a.WorkerID == "" {
		return &middleware.ToolResp{IsError: true, ErrorCode: "INVALID_ARGS", Output: "INVALID_ARGS: job_id or worker_id is required"}, nil
	}

	var targets []seams.SwarmWorker
	if a.WorkerID != "" {
		w, err := b.Repo.GetSwarmWorker(ctx, a.WorkerID)
		if err != nil {
			return &middleware.ToolResp{IsError: true, ErrorCode: "SWARM_NOT_FOUND", Output: err.Error()}, nil
		}
		targets = append(targets, *w)
		if a.JobID == "" {
			a.JobID = w.JobID
		}
	} else {
		list, err := b.Repo.ListSwarmWorkersByJob(ctx, a.JobID)
		if err != nil {
			return &middleware.ToolResp{IsError: true, ErrorCode: "SWARM_NOT_FOUND", Output: err.Error()}, nil
		}
		targets = list
	}

	type cancelResult struct {
		WorkerID  string `json:"worker_id"`
		ThreadID  string `json:"thread_id"`
		Lifecycle string `json:"lifecycle"`
	}
	results := make([]cancelResult, 0, len(targets))
	for i := range targets {
		w := targets[i]
		life, _ := b.cancelSingleSwarmWorker(ctx, &w, a.Reason)
		results = append(results, cancelResult{
			WorkerID:  w.WorkerID,
			ThreadID:  w.ThreadID,
			Lifecycle: string(life),
		})
	}

	if a.JobID != "" {
		workers, allTerm, _, err := CheckJobTerminal(ctx, b.Repo, a.JobID)
		if err == nil && allTerm {
			_ = b.Repo.UpdateSwarmJobStatus(ctx, a.JobID, computeSwarmJobStatus(workers))
		}
	}

	feedPayload, _ := json.Marshal(map[string]any{
		"job_id":    a.JobID,
		"cancelled": results,
		"reason":    a.Reason,
	})
	_, _ = b.Repo.AppendSessionFeed(ctx, req.UserID, req.SessionID, "swarm.updated", feedPayload)

	out, _ := json.Marshal(map[string]any{"cancelled": results})
	return &middleware.ToolResp{Output: string(out), Data: out}, nil
}

func (b *Brain) cancelSingleSwarmWorker(ctx context.Context, w *seams.SwarmWorker, reason string) (LifecycleStatus, error) {
	th, err := b.Repo.GetThread(ctx, w.ThreadID)
	if err != nil {
		return LifecycleRemoved, err
	}

	// 1. Transition lifecycle to REMOVING fence.
	cur := LifecycleStatus(th.LifecycleStatus)
	next, err := TransitionLifecycle(cur, EvBeginRemove, false)
	if err != nil {
		return cur, err
	}
	_ = b.Repo.SetThreadLifecycle(ctx, w.ThreadID, string(next))

	// 2. Cancel active run & kill PGID via ExecHost.Cancel.
	_, hadActive := b.ActiveRuns.CancelThread(ctx, w.ThreadID)
	if !hadActive && b.ExecHost != nil {
		if sess, sErr := b.Repo.GetSession(ctx, th.UserID, th.SessionID); sErr == nil {
			for _, wsID := range []string{sess.DefaultWorkspaceID, sess.CloudWorkspaceID} {
				if wsID != "" {
					_ = b.ExecHost.Cancel(ctx, wsID, w.ThreadID, "")
				}
			}
		}
	}

	// 3. Cancel active turn, pending interactions & open inbox items.
	if activeTurn, err := b.Repo.GetActiveTurn(ctx, w.ThreadID); err == nil && activeTurn != nil {
		_, _ = b.Repo.IncrementTurnSerialAndCancel(ctx, nil, w.ThreadID, activeTurn.TurnID)
	}
	_ = b.Repo.CancelPendingInteractionsForThread(ctx, w.ThreadID)
	_ = b.Repo.CancelOpenInboxItemsForThread(ctx, w.ThreadID)

	// 4. Mark worker CANCELLED if not already terminal.
	if !isWorkerTerminal(w.Status) {
		w.Status = "CANCELLED"
		if reason != "" {
			w.SummaryText = "cancelled: " + reason
		}
		_ = b.Repo.UpdateSwarmWorker(ctx, *w)
	}

	// 5. Evaluate UNKNOWN steps -> QUARANTINED_UNKNOWN or ARCHIVING -> REMOVED.
	unkCount, _ := b.Repo.CountUnknownStepsForThread(ctx, w.ThreadID)
	evalState, err := TransitionLifecycle(next, EvEvaluateUnknown, unkCount > 0)
	if err != nil {
		return next, err
	}
	_ = b.Repo.SetThreadLifecycle(ctx, w.ThreadID, string(evalState))
	if evalState == LifecycleQuarantinedUnknown {
		return LifecycleQuarantinedUnknown, nil
	}

	b.discardThreadMounts(ctx, th)
	finalState, err := TransitionLifecycle(evalState, EvArchiveComplete, false)
	if err != nil {
		return evalState, err
	}
	_ = b.Repo.SetThreadLifecycle(ctx, w.ThreadID, string(finalState))
	return finalState, nil
}

func (b *Brain) listAccountBots(ctx context.Context, userID, sessionID string) ([]seams.Bot, error) {
	bots, err := b.Repo.ListBotsByUser(ctx, userID, true)
	if err == nil && len(bots) > 0 {
		active := make([]seams.Bot, 0, len(bots))
		for _, bt := range bots {
			if bt.LifecycleStatus == "ACTIVE" || bt.LifecycleStatus == "" {
				active = append(active, bt)
			}
		}
		if len(active) > 0 {
			return active, nil
		}
	}
	return b.Repo.ListBots(ctx, userID, sessionID)
}

func (b *Brain) findAccountBotBySlug(ctx context.Context, userID, sessionID, ref string) (*seams.Bot, error) {
	slug := strings.TrimPrefix(strings.TrimSpace(ref), "@")
	if slug == "" {
		return nil, seams.ErrNotFound
	}
	if bt, err := b.Repo.GetBotBySlug(ctx, userID, sessionID, slug); err == nil && bt != nil && bt.LifecycleStatus == "ACTIVE" {
		return bt, nil
	}
	bots, err := b.Repo.ListBotsByUser(ctx, userID, true)
	if err != nil {
		return nil, err
	}
	var match *seams.Bot
	for i := range bots {
		bt := bots[i]
		if bt.LifecycleStatus != "ACTIVE" && bt.LifecycleStatus != "" {
			continue
		}
		if strings.EqualFold(bt.Slug, slug) || bt.BotID == slug {
			cp := bt
			match = &cp
		}
	}
	if match != nil {
		return match, nil
	}
	return nil, seams.ErrNotFound
}

func (b *Brain) execBotDispatch(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
	type spawnBotSpec struct {
		Slug            string `json:"slug"`
		Instructions    string `json:"instructions"`
		RolePrompt      string `json:"role_prompt"`
		Task            string `json:"task"`
		Message         string `json:"message"`
		Model           string `json:"model"`
		ReasoningEffort string `json:"reasoning_effort"`
	}
	var a struct {
		Action          string         `json:"action"`
		TargetSlug      string         `json:"target_slug"`
		Instructions    string         `json:"instructions"`
		ReasoningEffort string         `json:"reasoning_effort"`
		Message         string         `json:"message"`
		Task            string         `json:"task"`
		RolePrompt      string         `json:"role_prompt"`
		Model           string         `json:"model"`
		TimeoutSec      int            `json:"timeout_sec"`
		Bots            []spawnBotSpec `json:"bots"`
	}
	_ = json.Unmarshal(req.ArgsJSON, &a)
	action := strings.ToLower(strings.TrimSpace(a.Action))

	// Hard guard: bots may NEVER delete or remove peer persistent bots (Invariant I6).
	if action == "delete" || action == "remove" {
		return &middleware.ToolResp{
			IsError:   true,
			ErrorCode: "POLICY_DENIED",
			Output:    "POLICY_DENIED: deleting persistent bots is restricted to HUMAN_ORIGIN",
		}, nil
	}

	switch action {
	case "list":
		bots, err := b.listAccountBots(ctx, req.UserID, req.SessionID)
		if err != nil {
			return nil, err
		}
		type botInfo struct {
			BotID           string `json:"bot_id"`
			Slug            string `json:"slug"`
			ThreadID        string `json:"thread_id"`
			IsPrimary       bool   `json:"is_primary"`
			LifecycleStatus string `json:"lifecycle_status"`
		}
		out := make([]botInfo, 0, len(bots))
		for _, bt := range bots {
			out = append(out, botInfo{
				BotID:           bt.BotID,
				Slug:            bt.Slug,
				ThreadID:        bt.ThreadID,
				IsPrimary:       bt.IsPrimary,
				LifecycleStatus: bt.LifecycleStatus,
			})
		}
		data, _ := json.Marshal(out)
		return &middleware.ToolResp{Output: string(data), Data: data}, nil

	case "progress":
		// Cold-read bots.progress_json directly from PG (ZERO workspace wake!).
		if a.TargetSlug != "" {
			bt, err := b.findAccountBotBySlug(ctx, req.UserID, req.SessionID, a.TargetSlug)
			if err != nil {
				return &middleware.ToolResp{IsError: true, ErrorCode: "BOT_NOT_FOUND", Output: err.Error()}, nil
			}
			data, _ := json.Marshal(map[string]any{
				"slug":     bt.Slug,
				"bot_id":   bt.BotID,
				"progress": bt.ProgressJSON,
			})
			return &middleware.ToolResp{Output: string(data), Data: data}, nil
		}
		bots, err := b.listAccountBots(ctx, req.UserID, req.SessionID)
		if err != nil {
			return nil, err
		}
		all := make([]map[string]any, 0, len(bots))
		for _, bt := range bots {
			all = append(all, map[string]any{
				"slug":     bt.Slug,
				"bot_id":   bt.BotID,
				"progress": bt.ProgressJSON,
			})
		}
		data, _ := json.Marshal(all)
		return &middleware.ToolResp{Output: string(data), Data: data}, nil

	case "spawn":
		specs := a.Bots
		if len(specs) == 0 && strings.TrimSpace(a.TargetSlug) != "" {
			specs = []spawnBotSpec{{
				Slug:            a.TargetSlug,
				Instructions:    a.Instructions,
				RolePrompt:      a.RolePrompt,
				Task:            a.Task,
				Message:         a.Message,
				Model:           a.Model,
				ReasoningEffort: a.ReasoningEffort,
			}}
		}
		if len(specs) == 0 {
			return &middleware.ToolResp{IsError: true, ErrorCode: "INVALID_ARGS", Output: "INVALID_ARGS: bots array or target_slug is required for spawn"}, nil
		}
		tc := getToolExecCtx(ctx)
		nextHop := 1
		senderSlug := "main"
		senderID := req.ThreadID
		senderBotID := ""
		if tc != nil {
			nextHop = tc.hopCount + 1
			if tc.bot != nil {
				senderSlug = tc.bot.Slug
				senderID = tc.bot.BotID
				senderBotID = tc.bot.BotID
			}
		}
		if nextHop > maxBotMessageHopCount {
			return &middleware.ToolResp{
				IsError:   true,
				ErrorCode: "HOP_LIMIT_EXCEEDED",
				Output:    fmt.Sprintf("HOP_LIMIT_EXCEEDED: max hop_count (%d) exceeded", maxBotMessageHopCount),
			}, nil
		}

		activeCount, err := b.Repo.CountActiveBots(ctx, req.SessionID)
		if err != nil {
			return nil, err
		}

		type spawnedItem struct {
			BotID      string `json:"bot_id"`
			Slug       string `json:"slug"`
			ThreadID   string `json:"thread_id"`
			Created    bool   `json:"created"`
			Dispatched bool   `json:"dispatched"`
		}
		results := make([]spawnedItem, 0, len(specs))
		dispatchedAny := false

		for idx, sp := range specs {
			slug := strings.TrimPrefix(strings.TrimSpace(sp.Slug), "@")
			if slug == "" || strings.EqualFold(slug, "everyone") || slug == "*" {
				return &middleware.ToolResp{IsError: true, ErrorCode: "INVALID_ARGS", Output: fmt.Sprintf("INVALID_ARGS: invalid slug at index %d", idx)}, nil
			}
			var target *seams.Bot
			created := false
			if existing, gErr := b.findAccountBotBySlug(ctx, req.UserID, req.SessionID, slug); gErr == nil && existing != nil {
				target = existing
			} else {
				if activeCount >= maxActiveBotsPerSession {
					return &middleware.ToolResp{
						IsError:   true,
						ErrorCode: "QUOTA_EXCEEDED",
						Output:    fmt.Sprintf("QUOTA_EXCEEDED: max_active_bots (%d) reached", maxActiveBotsPerSession),
					}, nil
				}
				instr := strings.TrimSpace(sp.Instructions)
				if instr == "" {
					instr = strings.TrimSpace(sp.RolePrompt)
				}
				prof := map[string]any{}
				if sp.Model != "" {
					prof["model"] = sp.Model
				}
				if sp.ReasoningEffort != "" {
					prof["reasoning_effort"] = sp.ReasoningEffort
				}
				if instr != "" {
					prof["instructions"] = instr
					prof["role_prompt"] = instr
				}
				profJSON, _ := json.Marshal(prof)
				now := time.Now().UTC()
				botID := "bot_" + uuid.NewString()[:12]
				threadID := "th_" + uuid.NewString()[:12]
				newBot := seams.Bot{
					BotID:           botID,
					UserID:          req.UserID,
					SessionID:       req.SessionID,
					ThreadID:        threadID,
					MainThreadID:    threadID,
					Slug:            slug,
					IsPrimary:       false,
					LifecycleStatus: "ACTIVE",
					ProfileJSON:     profJSON,
					ProgressJSON:    json.RawMessage(`{"status":"IDLE"}`),
					CreatedAt:       now,
				}
				newThread := seams.Thread{
					ThreadID:        threadID,
					UserID:          req.UserID,
					SessionID:       req.SessionID,
					AgentName:       slug,
					Kind:            "BOT_MAIN",
					LifecycleStatus: "ACTIVE",
					OwnerBotID:      botID,
					CreatedAt:       now,
				}
				if err := b.Repo.CreateBot(ctx, newBot, newThread); err != nil {
					return &middleware.ToolResp{IsError: true, ErrorCode: "BOT_CREATE_FAILED", Output: err.Error()}, nil
				}
				activeCount++
				created = true
				target = &newBot

				evPayload, _ := json.Marshal(map[string]any{
					"bot_id":     newBot.BotID,
					"thread_id":  newBot.ThreadID,
					"slug":       newBot.Slug,
					"session_id": newBot.SessionID,
				})
				_, _ = b.Repo.AppendSessionFeed(ctx, req.UserID, req.SessionID, "bot.created", evPayload)
				_, _ = b.Repo.AppendUserFeed(ctx, req.UserID, "bot.created", evPayload)
			}

			taskText := strings.TrimSpace(sp.Task)
			if taskText == "" {
				taskText = strings.TrimSpace(sp.Message)
			}
			dispatched := false
			if taskText != "" {
				reqID := fmt.Sprintf("botspawn:%s:%d", req.StepID, idx)
				b.recordBotDispatch(ctx, req.UserID, senderBotID, req.TurnID, target.BotID, reqID, a.TimeoutSec)
				wrapped := WrapProvenance("bot:"+senderSlug, "bot_message", "INFORMATION_ONLY", taskText)
				msgPayload, _ := json.Marshal(map[string]any{
					"content":        wrapped,
					"from_slug":      senderSlug,
					"from_thread_id": req.ThreadID,
					"hop_count":      nextHop,
				})
				if err := b.Repo.DeliverCrossBotMessage(ctx, req.ThreadID, target.ThreadID, seams.ControlInboxItem{
					UserID:     req.UserID,
					ThreadID:   target.ThreadID,
					RequestID:  reqID,
					Kind:       "BOT_MESSAGE",
					SenderKind: "BOT",
					SenderID:   senderID,
					HopCount:   nextHop,
					Payload:    msgPayload,
					Status:     "PENDING",
					CreatedAt:  time.Now().UTC(),
				}); err != nil {
					return &middleware.ToolResp{IsError: true, ErrorCode: "BOT_SEND_FAILED", Output: err.Error()}, nil
				}
				dispatched = true
				dispatchedAny = true
			}

			results = append(results, spawnedItem{
				BotID:      target.BotID,
				Slug:       target.Slug,
				ThreadID:   target.ThreadID,
				Created:    created,
				Dispatched: dispatched,
			})
		}
		if dispatchedAny {
			b.triggerPoll()
		}
		data, _ := json.Marshal(map[string]any{"bots": results})
		return &middleware.ToolResp{Output: string(data), Data: data}, nil

	case "create":
		slug := strings.TrimSpace(a.TargetSlug)
		if slug == "" || strings.EqualFold(slug, "@everyone") || slug == "*" {
			return &middleware.ToolResp{IsError: true, ErrorCode: "INVALID_ARGS", Output: "INVALID_ARGS: valid target_slug is required"}, nil
		}
		activeCount, err := b.Repo.CountActiveBots(ctx, req.SessionID)
		if err != nil {
			return nil, err
		}
		if activeCount >= maxActiveBotsPerSession {
			return &middleware.ToolResp{
				IsError:   true,
				ErrorCode: "QUOTA_EXCEEDED",
				Output:    fmt.Sprintf("QUOTA_EXCEEDED: max_active_bots (%d) reached", maxActiveBotsPerSession),
			}, nil
		}
		if a.Instructions == "" {
			a.Instructions = a.RolePrompt
		}
		return b.parkProposal(ctx, req, "BOT_CREATE_PROPOSAL", "Create persistent Bot: "+slug, map[string]any{"slug": slug, "instructions": a.Instructions, "model": a.Model, "reasoning_effort": a.ReasoningEffort})

	case "send":
		slug := strings.TrimSpace(a.TargetSlug)
		if slug == "" || strings.EqualFold(slug, "@everyone") || slug == "*" {
			return &middleware.ToolResp{IsError: true, ErrorCode: "BROADCAST_FORBIDDEN", Output: "BROADCAST_FORBIDDEN: @everyone broadcast is forbidden"}, nil
		}
		if strings.TrimSpace(a.Message) == "" {
			return &middleware.ToolResp{IsError: true, ErrorCode: "INVALID_ARGS", Output: "INVALID_ARGS: message is required for send"}, nil
		}
		target, err := b.findAccountBotBySlug(ctx, req.UserID, req.SessionID, slug)
		if err != nil {
			return &middleware.ToolResp{IsError: true, ErrorCode: "BOT_NOT_FOUND", Output: err.Error()}, nil
		}

		tc := getToolExecCtx(ctx)
		nextHop := 1
		senderSlug := "bot"
		senderID := req.ThreadID
		senderBotID := ""
		if tc != nil {
			nextHop = tc.hopCount + 1
			if tc.bot != nil {
				senderSlug = tc.bot.Slug
				senderID = tc.bot.BotID
				senderBotID = tc.bot.BotID
			}
		}
		if nextHop > maxBotMessageHopCount {
			return &middleware.ToolResp{
				IsError:   true,
				ErrorCode: "HOP_LIMIT_EXCEEDED",
				Output:    fmt.Sprintf("HOP_LIMIT_EXCEEDED: max hop_count (%d) exceeded", maxBotMessageHopCount),
			}, nil
		}

		reqID := "botmsg:" + req.StepID
		b.recordBotDispatch(ctx, req.UserID, senderBotID, req.TurnID, target.BotID, reqID, a.TimeoutSec)

		// Wrap body with anti-spoof provenance envelope (Invariant I10).
		wrapped := WrapProvenance("bot:"+senderSlug, "bot_message", "INFORMATION_ONLY", a.Message)
		msgPayload, _ := json.Marshal(map[string]any{
			"content":        wrapped,
			"from_slug":      senderSlug,
			"from_thread_id": req.ThreadID,
			"hop_count":      nextHop,
		})
		err = b.Repo.DeliverCrossBotMessage(ctx, req.ThreadID, target.ThreadID, seams.ControlInboxItem{
			UserID:     req.UserID,
			ThreadID:   target.ThreadID,
			RequestID:  reqID,
			Kind:       "BOT_MESSAGE",
			SenderKind: "BOT",
			SenderID:   senderID,
			HopCount:   nextHop,
			Payload:    msgPayload,
			Status:     "PENDING",
			CreatedAt:  time.Now().UTC(),
		})
		if err != nil {
			return &middleware.ToolResp{IsError: true, ErrorCode: "BOT_SEND_FAILED", Output: err.Error()}, nil
		}
		b.triggerPoll()
		out, _ := json.Marshal(map[string]any{
			"delivered":  true,
			"target":     target.Slug,
			"thread_id":  target.ThreadID,
			"hop_count":  nextHop,
			"request_id": "botmsg:" + req.StepID,
		})
		return &middleware.ToolResp{Output: string(out), Data: out}, nil

	default:
		return &middleware.ToolResp{
			IsError:   true,
			ErrorCode: "INVALID_ARGS",
			Output:    fmt.Sprintf("INVALID_ARGS: unsupported bot_dispatch action %q", a.Action),
		}, nil
	}
}

func (b *Brain) execDynamicMCPTool(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
	serverName, toolName := parseMCPToolName(req.ToolName)
	botID := getToolExecCtx(ctx).botID()

	// M6: Resolve via three-dimensional EffectiveMCPServers (Scope x Placement x Per-Tool Permissions).
	for _, eff := range b.EffectiveMCPServers(ctx, req.UserID, botID) {
		if !strings.EqualFold(eff.Server.Name, serverName) {
			continue
		}
		if eff.DisabledTools[toolName] {
			return &middleware.ToolResp{
				IsError:   true,
				ErrorCode: "MCP_TOOL_DISABLED",
				Output:    fmt.Sprintf("MCP tool %s.%s is disabled for this bot", eff.Server.Name, toolName),
			}, nil
		}
		if eff.EffectivePlacement == "CLOUD_GATEWAY" {
			return b.execRemoteMCPViaGateway(ctx, eff.Server, toolName, req.ArgsJSON)
		}
		// Route to LOCAL_DAEMON or CLOUD_WORKSPACE via ws-daemon persistent McpSessionPool.
		targetHint := "LOCAL"
		if eff.EffectivePlacement == "CLOUD_WORKSPACE" {
			targetHint = "CLOUD"
		}
		wsID := req.WorkspaceID
		if ws, wErr := b.resolveWorkspaceForArgs(ctx, req.UserID, req.SessionID, json.RawMessage(fmt.Sprintf(`{"workspace":%q}`, targetHint))); wErr == nil && ws != nil {
			wsID = ws.WorkspaceID
		}
		if b.ExecHost == nil || wsID == "" {
			return &middleware.ToolResp{
				IsError:   true,
				ErrorCode: "MCP_UNAVAILABLE",
				Output:    fmt.Sprintf("MCP server %q requires %s workspace which is offline", eff.Server.Name, eff.EffectivePlacement),
			}, nil
		}
		var epoch int64
		if req.LeaseGuard != nil {
			epoch = req.LeaseGuard.LeaseEpoch
		}
		callParams, _ := json.Marshal(map[string]any{
			"name":      toolName,
			"arguments": json.RawMessage(req.ArgsJSON),
		})
		res, err := b.ExecHost.Call(ctx, wsID, &handsv1.HostFrame{
			StepID:      req.StepID,
			ThreadID:    req.ThreadID,
			LeaseEpoch:  epoch,
			WorkspaceID: wsID,
			McpProxy: &handsv1.McpProxyReq{
				ServerName: eff.Server.Name,
				Method:     "tools/call",
				ParamsJSON: callParams,
			},
		})
		if err != nil {
			if !req.Idempotent && ambiguousHostFailure(ctx, err) {
				return nil, fmt.Errorf("%w: %v", middleware.ErrStepOutcomeUnknown, err)
			}
			return nil, err
		}
		if res == nil {
			return &middleware.ToolResp{Output: "ok"}, nil
		}
		out := formatDaemonResult(res)
		if res.ErrorCode != "" || res.Status == "FAILED" {
			return &middleware.ToolResp{IsError: true, ErrorCode: res.ErrorCode, Output: out, Data: res.PayloadJSON}, nil
		}
		return &middleware.ToolResp{Output: out, Data: res.PayloadJSON, ArtifactID: res.ArtifactID}, nil
	}

	// Legacy fallback: workspace .mcp.json stdio server or session binding
	if b.ExecHost == nil || req.WorkspaceID == "" {
		return &middleware.ToolResp{
			IsError:   true,
			ErrorCode: "MCP_UNAVAILABLE",
			Output:    fmt.Sprintf("MCP tool %q unavailable: no active workspace exec host", req.ToolName),
		}, nil
	}
	var epoch int64
	if req.LeaseGuard != nil {
		epoch = req.LeaseGuard.LeaseEpoch
	}
	res, err := b.ExecHost.Call(ctx, req.WorkspaceID, &handsv1.HostFrame{
		StepID:      req.StepID,
		ThreadID:    req.ThreadID,
		LeaseEpoch:  epoch,
		WorkspaceID: req.WorkspaceID,
		McpProxy: &handsv1.McpProxyReq{
			ServerName: serverName,
			Method:     toolName,
			ParamsJSON: req.ArgsJSON,
		},
	})
	if err != nil {
		if !req.Idempotent && ambiguousHostFailure(ctx, err) {
			return nil, fmt.Errorf("%w: %v", middleware.ErrStepOutcomeUnknown, err)
		}
		return nil, err
	}
	if res == nil {
		return &middleware.ToolResp{Output: "ok"}, nil
	}
	out := formatDaemonResult(res)
	if res.ErrorCode != "" || res.Status == "FAILED" {
		return &middleware.ToolResp{IsError: true, ErrorCode: res.ErrorCode, Output: out, Data: res.PayloadJSON}, nil
	}
	return &middleware.ToolResp{Output: out, Data: res.PayloadJSON, ArtifactID: res.ArtifactID}, nil
}
