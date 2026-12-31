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
	synthesis     bool
	lastDeltaID   string
	delegated     bool
	workspaceID   string
	dispatched    bool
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
		"desktop_action": {Required: []string{"action"}}, "desktop_screenshot": {},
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
		"plugin_invoke":  {Required: []string{"target"}},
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
// FileMutationQueue -> ToolKeyedCircuitBreaker -> ToolBulkhead -> SpillPolicy ->
// SecretRedaction -> executor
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
		b.toolCircuitBreakers.Middleware(),
		b.toolBulkhead.Middleware(),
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
		b.publishWake(ctx, seams.WakeFeedChannel(userID))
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
	b.publishWake(ctx, seams.WakeInboxChannel(req.UserID))

	item, err := b.Repo.GetUserInboxItem(ctx, req.UserID, itemID)
	if err != nil {
		return err
	}
	feedPayload, _ := json.Marshal(item.DisplayFields())
	b.appendFeed(ctx, req.UserID, req.SessionID, "inbox.opened", feedPayload)
	return nil
}

func cloudWorkspaceTool(tool string) bool {
	switch tool {
	case "fs_read", "fs_tree", "fs_search", "fs_write", "apply_patch", "exec", "exec_pty", "desktop_action", "desktop_screenshot":
		return true
	default:
		return false
	}
}

func needsCloudWake(tool string, turn *seams.Turn, ws *seams.Workspace, err error) bool {
	if !cloudWorkspaceTool(tool) {
		return false
	}
	if err != nil {
		return errors.Is(err, seams.ErrWorkspaceOffline) || errors.Is(err, seams.ErrNotFound)
	}
	if ws == nil {
		return true
	}
	if ws.Status != "SLEEPING" && ws.Status != "OFFLINE" {
		return false
	}
	// AUTO can fall back to an offline local default when no cloud exists.
	return ws.ExecutionKind == "CLOUD" || (ws.ExecutionKind == "LOCAL" && turn.TargetWorkspaceID == "")
}

func (b *Brain) wakeCloud(ctx context.Context, user, session, target string) *seams.Workspace {
	ws, err := b.CloudWaker(ctx, user, session)
	if err != nil || ws == nil || ws.ExecutionKind != "CLOUD" || ws.WorkspaceID == "" || (target != "" && ws.WorkspaceID != target) {
		return nil
	}
	return ws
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
	snapshot := b.snapshot(ctx, tc.thread.UserID, tc.botID())
	if snapshot.disabled[toolName] || snapshot.failed {
		return &middleware.ToolResp{IsError: true, ErrorCode: "TOOL_DISABLED", Output: "Tool unavailable for this bot"}, nil
	}
	ctx = context.WithValue(ctx, bundleSnapshotKey{}, snapshot)
	routing := argsJSON
	if toolName == "desktop_screenshot" || toolName == "desktop_action" {
		if strings.EqualFold(tc.turn.ExecutionHint, "LOCAL") {
			return &middleware.ToolResp{IsError: true, ErrorCode: "CLOUD_ONLY", Output: "Desktop requires a cloud workspace"}, nil
		}
		routing = json.RawMessage(`{}`)
		if tc.turn.TargetWorkspaceID == "" {
			routing = json.RawMessage(`{"workspace":"CLOUD"}`)
		}
	}
	ws, err := b.resolveWorkspaceForArgs(ctx, tc.thread.UserID, tc.thread.SessionID, routing)
	var pref struct {
		Workspace string `json:"workspace"`
	}
	argsErr := json.Unmarshal(argsJSON, &pref)
	local := strings.EqualFold(strings.TrimSpace(pref.Workspace), "LOCAL") || strings.EqualFold(tc.turn.ExecutionHint, "LOCAL")
	wake := b.CloudWaker != nil && !local && argsErr == nil && needsCloudWake(toolName, tc.turn, ws, err)
	if !wake && (errors.Is(err, seams.ErrWorkspaceOffline) || errors.Is(err, seams.ErrNotFound)) {
		switch toolName {
		case "fs_read", "fs_tree", "fs_search":
			return workspaceOfflineResponse(), nil
		case "swarm_spawn", "web_search", "web_fetch", "plugin_invoke", "bot_read_history", "brain.bot_read_history", "brain.recall_memory", "brain.load_skill":
			// Control-plane tools do not require a workspace.
			err = nil
		}
	}
	if !wake && tc.turn.TargetWorkspaceID != "" && err != nil {
		return nil, err
	}
	execKind := "CLOUD"
	if !wake && err == nil && ws != nil {
		execKind = ws.ExecutionKind
	} else if local {
		execKind = "LOCAL"
	}
	payload, marshalErr := json.Marshal(map[string]any{
		"step_id": stepID, "tool_name": toolName, "args": argsJSON, "execution_kind": execKind,
	})
	if marshalErr != nil {
		return nil, marshalErr
	}
	if _, startErr := b.Repo.AppendThreadEvent(ctx, guard, seams.ThreadEvent{
		ThreadID: tc.thread.ThreadID, UserID: tc.thread.UserID, TurnID: tc.turn.TurnID,
		RunID: tc.activeRun.RunID, StepID: stepID, Kind: "tool.started", Status: "COMMITTED", Payload: payload,
	}); startErr != nil {
		return nil, startErr
	}
	b.publishWake(ctx, seams.WakeThreadChannel(tc.thread.ThreadID))

	if wake {
		ws = b.wakeCloud(ctx, tc.thread.UserID, tc.thread.SessionID, tc.turn.TargetWorkspaceID)
		if ws == nil {
			return workspaceOfflineNotDispatchedResponse(), nil
		}
		err = nil
	}
	wsID := ""
	policyProfile := "default"
	if err == nil && ws != nil {
		wsID = ws.WorkspaceID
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
	scoped.dispatched = false
	resp, callErr := b.toolChain(withToolExecCtx(ctx, &scoped), req)
	if !wake && !local && argsErr == nil && execKind == "CLOUD" && b.CloudWaker != nil && cloudWorkspaceTool(toolName) &&
		!scoped.dispatched && callErr == nil && resp != nil && resp.IsError && resp.ErrorCode == "WORKSPACE_OFFLINE" && ctx.Err() == nil {
		awake := b.wakeCloud(ctx, tc.thread.UserID, tc.thread.SessionID, tc.turn.TargetWorkspaceID)
		// The effect journal may already bind this step to the original workspace.
		if awake != nil && (wsID == "" || awake.WorkspaceID == wsID) && ctx.Err() == nil {
			req.WorkspaceID, req.PolicyProfile = awake.WorkspaceID, awake.PolicyProfile
			scoped.workspaceID = awake.WorkspaceID
			resp, callErr = b.toolChain(withToolExecCtx(ctx, &scoped), req)
		}
	}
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
	if errors.Is(err, seams.ErrWorkspaceOfflinePreDispatch) {
		return false
	}
	return ctx.Err() == nil || isUnknownOutcomeErr(err) || errors.Is(err, seams.ErrWorkspaceOffline) || errors.Is(err, context.DeadlineExceeded)
}

func workspaceOfflineResponse() *middleware.ToolResp {
	return &middleware.ToolResp{IsError: true, ErrorCode: "WORKSPACE_OFFLINE", Output: "WORKSPACE_OFFLINE: target workspace is currently offline (run /cloud to wake cloud computer, attach local workspace, or use web_search for web queries)"}
}

func workspaceOfflineNotDispatchedResponse() *middleware.ToolResp {
	return &middleware.ToolResp{
		IsError:   true,
		ErrorCode: "WORKSPACE_OFFLINE",
		Output:    "WORKSPACE_OFFLINE: workspace offline (not dispatched; start local ws-daemon or switch to /workspace cloud)",
	}
}

func (b *Brain) executeToolFinal(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
	switch req.ToolName {
	case "desktop_screenshot", "desktop_action":
		return b.execDesktop(ctx, req)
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
	case "plugin_invoke":
		return b.execPluginInvoke(ctx, req)
	default:
		return b.execDynamicMCPTool(ctx, req)
	}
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
	feedPayload, _ := json.Marshal(item.DisplayFields())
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
