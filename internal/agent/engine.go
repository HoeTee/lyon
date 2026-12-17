package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/king-ly01/lyonex/internal/agents"
	"github.com/king-ly01/lyonex/internal/hooks"
	"github.com/king-ly01/lyonex/internal/i18n"
	"github.com/king-ly01/lyonex/internal/model"
	"github.com/king-ly01/lyonex/internal/permissions"
	"github.com/king-ly01/lyonex/internal/sandbox"
	"github.com/king-ly01/lyonex/internal/skills"
	"github.com/king-ly01/lyonex/internal/store"
	"github.com/king-ly01/lyonex/internal/tools"
)

const MaxSteps = 64

const (
	maxPromptFileBytes     = 16 * 1024
	promptTruncationMarker = "\n...[truncated]"
)

type ApprovalChoice int

const (
	ApproveOnce ApprovalChoice = iota
	ApproveSession
	ApproveDeny
)

type ApproveFunc func(ctx context.Context, toolName string, cap permissions.Capability, args json.RawMessage) (ApprovalChoice, error)

type Hooks struct {
	OnThinkingDelta func(delta string)
	OnThinkingDone  func(totalChars int, elapsed time.Duration)
	OnTextDelta     func(delta string)
	OnToolStart     func(name string, args json.RawMessage)
	OnToolEnd       func(name string, output string, err error)
	OnUsage         func(u model.Usage)
}

type TurnResult struct {
	Response  string
	Reasoning string
	Steps     int
	Usage     model.Usage
}

type Engine struct {
	Client           *model.Client
	Registry         *tools.Registry
	Perms            *permissions.Manager
	Store            *store.Store
	SessionID        string
	Model            string
	Workspace        string
	Lang             string
	Skills           []skills.Skill
	Agents           []agents.AgentDef
	HooksManager     *hooks.Manager
	SystemOverride   string
	Tasks            *tools.TaskManager
	Todos            *tools.TodoStore
	AskQuestion      tools.QuestionHandler
	Approve          ApproveFunc
	Messages         []model.Message
	TotalUsage       model.Usage
	DelegateDepth    int
	MaxStepOverride  int
	AutoCompactChars int

	usageMu sync.Mutex
}

// BuildSystemPrompt assembles the system prompt for the engine.
func BuildSystemPrompt(workspace, lang string, loadedSkills []skills.Skill) string {
	var b strings.Builder

	b.WriteString("You are Lyonex, an AI coding agent working inside a local workspace.\n")
	b.WriteString("Use the available tools to inspect files, run commands, and complete the user's task accurately.\n")
	if workspace != "" {
		fmt.Fprintf(&b, "\nWorkspace: %s\n", workspace)
	}
	fmt.Fprintf(&b, "Platform: Linux (%s/%s). Use Linux/POSIX paths and shell commands.\n", runtime.GOOS, runtime.GOARCH)

	if hint := i18n.SystemPromptHint(lang); hint != "" {
		b.WriteString("\n")
		b.WriteString(hint)
		b.WriteString("\n")
	}

	if workspace != "" {
		for _, name := range []string{"AGENTS.md", "LYONEX.md"} {
			content, ok := readBoundedPromptFile(filepath.Join(workspace, name))
			if !ok {
				continue
			}
			content = strings.TrimSpace(content)
			if content == "" {
				continue
			}
			fmt.Fprintf(&b, "\n## %s\n\n%s\n", name, content)
		}
	}

	if catalog := skills.FormatPromptCatalog(loadedSkills); catalog != "" {
		b.WriteString("\n")
		b.WriteString(catalog)
	}

	return b.String()
}

func readBoundedPromptFile(path string) (string, bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil || info.IsDir() {
		return "", false
	}

	data, err := io.ReadAll(io.LimitReader(f, maxPromptFileBytes+1))
	if err != nil {
		return "", false
	}
	if len(data) > maxPromptFileBytes {
		budget := maxPromptFileBytes - len(promptTruncationMarker)
		if budget < 0 {
			budget = 0
		}
		return truncateUTF8Bytes(string(data), budget) + promptTruncationMarker, true
	}
	return string(data), true
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func persistableMessage(msg model.Message) model.Message {
	if len(msg.ContentParts) == 0 {
		return msg
	}
	hasImage := false
	var summary []string
	for _, cp := range msg.ContentParts {
		switch cp.Type {
		case "text":
			if strings.TrimSpace(cp.Text) != "" {
				summary = append(summary, cp.Text)
			}
		case "image_url":
			hasImage = true
			summary = append(summary, "[image omitted from persisted session history]")
		}
	}
	if !hasImage {
		return msg
	}
	out := msg
	out.ContentParts = nil
	if strings.TrimSpace(out.Content) == "" {
		out.Content = strings.Join(summary, " ")
	}
	return out
}

func (e *Engine) appendMessage(msg model.Message) error {
	e.Messages = append(e.Messages, msg)
	if e.Store != nil && e.SessionID != "" {
		return e.Store.AppendMessage(e.SessionID, persistableMessage(msg))
	}
	return nil
}

func (e *Engine) ensureToolResponses(assistantIdx int, calls []model.ToolCall) {
	if len(calls) == 0 || assistantIdx < 0 || assistantIdx >= len(e.Messages) {
		return
	}
	answered := make(map[string]bool, len(calls))
	for _, m := range e.Messages[assistantIdx+1:] {
		if m.Role == "tool" && m.ToolCallID != "" {
			answered[m.ToolCallID] = true
		}
	}
	for _, tc := range calls {
		if answered[tc.ID] {
			continue
		}
		_ = e.appendMessage(model.Message{
			Role:       "tool",
			ToolCallID: tc.ID,
			Name:       tc.Function.Name,
			Content:    "Tool execution interrupted before completion.",
		})
	}
}

func (e *Engine) addUsage(u model.Usage) {
	e.usageMu.Lock()
	defer e.usageMu.Unlock()
	e.TotalUsage.PromptTokens += u.PromptTokens
	e.TotalUsage.CompletionTokens += u.CompletionTokens
	e.TotalUsage.TotalTokens += u.TotalTokens
}

func (e *Engine) snapshotUsage() model.Usage {
	e.usageMu.Lock()
	defer e.usageMu.Unlock()
	return e.TotalUsage
}

func (e *Engine) buildRequestMessages() []model.Message {
	systemPrompt := BuildSystemPrompt(e.Workspace, e.Lang, e.Skills)
	if len(e.Agents) > 0 {
		var ab strings.Builder
		ab.WriteString("\n## Custom Agents\n\nUse `delegate` with `agent` set to one of:\n")
		for _, ag := range e.Agents {
			fmt.Fprintf(&ab, "- %s (%s)", ag.Name, ag.Mode)
			if strings.TrimSpace(ag.Description) != "" {
				fmt.Fprintf(&ab, ": %s", ag.Description)
			}
			ab.WriteString("\n")
		}
		systemPrompt += ab.String()
	}
	if strings.TrimSpace(e.SystemOverride) != "" {
		systemPrompt += "\n## Custom Agent Instructions\n\n" + strings.TrimSpace(e.SystemOverride) + "\n"
	}

	reqMsgs := make([]model.Message, 0, len(e.Messages)+1)
	if len(e.Messages) > 0 && e.Messages[0].Role == "system" {
		first := e.Messages[0]
		if strings.TrimSpace(first.Content) == "" {
			first.Content = systemPrompt
		} else {
			first.Content = systemPrompt + "\n\n" + first.Content
		}
		reqMsgs = append(reqMsgs, first)
		reqMsgs = append(reqMsgs, e.Messages[1:]...)
		return reqMsgs
	}

	reqMsgs = append(reqMsgs, model.Message{Role: "system", Content: systemPrompt})
	reqMsgs = append(reqMsgs, e.Messages...)
	return reqMsgs
}

func formatToolResult(text string, err error) string {
	if err == nil {
		return text
	}
	if strings.TrimSpace(text) == "" {
		return "Error: " + err.Error()
	}
	return text + "\nError: " + err.Error()
}

func imageMessage(toolName string, images []tools.ImageAttachment) model.Message {
	parts := make([]model.ContentPart, 0, len(images)+1)
	parts = append(parts, model.ContentPart{
		Type: "text",
		Text: fmt.Sprintf("Image output from tool %s:", toolName),
	})
	for _, img := range images {
		mime := strings.TrimSpace(img.MIMEType)
		if mime == "" {
			mime = "image/png"
		}
		parts = append(parts, model.ContentPart{
			Type: "image_url",
			ImageURL: &model.ImageURL{
				URL: fmt.Sprintf("data:%s;base64,%s", mime, img.Base64Data),
			},
		})
	}
	return model.Message{Role: "user", ContentParts: parts}
}

type toolExecResult struct {
	text string
	rich tools.RichOutput
	err  error
}

type parallelToolCall struct {
	tc      model.ToolCall
	tool    tools.Tool
	rawArgs json.RawMessage
}

func normalizeToolArgs(arguments string) json.RawMessage {
	rawArgs := json.RawMessage(strings.TrimSpace(arguments))
	if len(rawArgs) == 0 {
		rawArgs = json.RawMessage(`{}`)
	}
	return rawArgs
}

func isParallelReadOnly(tool tools.Tool) bool {
	if tool == nil || tool.Capability() != permissions.CapRead {
		return false
	}
	switch tool.Name() {
	case "ask_question", "delegate", "task":
		return false
	default:
		return true
	}
}

func (e *Engine) toolEnv() *tools.Env {
	sbMode := sandbox.ModeWorkspaceWrite
	if e.Perms != nil {
		sbMode = e.Perms.EffectiveSandbox()
	}
	return &tools.Env{
		Workspace:   e.Workspace,
		Sandbox:     sbMode,
		Tasks:       e.Tasks,
		Todos:       e.Todos,
		AskQuestion: e.AskQuestion,
		LoadSkill:   e.loadSkill,
		Delegate:    e.delegate,
	}
}

func (e *Engine) executeToolCall(ctx context.Context, tool tools.Tool, rawArgs json.RawMessage) (string, tools.RichOutput, error) {
	env := e.toolEnv()
	if richTool, ok := tool.(tools.RichTool); ok {
		richOutput, err := richTool.ExecuteRich(ctx, rawArgs, env)
		return richOutput.Text, richOutput, err
	}
	resultText, err := tool.Execute(ctx, rawArgs, env)
	return resultText, tools.RichOutput{}, err
}

// RunTurn runs a single user turn through the model and tool loop.
func (e *Engine) RunTurn(ctx context.Context, userInput string, hooks Hooks) (*TurnResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if e.Todos == nil {
		e.Todos = tools.NewTodoStore()
	}
	if e.Client == nil {
		return nil, errors.New("model client is not configured")
	}

	maxSteps := MaxSteps
	if e.MaxStepOverride > 0 && e.MaxStepOverride < maxSteps {
		maxSteps = e.MaxStepOverride
	}

	if err := e.appendMessage(model.Message{Role: "user", Content: userInput}); err != nil {
		return nil, err
	}

	for step := 0; step < maxSteps; step++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		e.maybeAutoCompact(ctx)
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		req := model.ChatRequest{
			Model:    e.Model,
			Messages: e.buildRequestMessages(),
		}
		if e.Registry != nil {
			req.Tools = e.Registry.ToolDefs()
		}

		var (
			thinkingStarted bool
			thinkingDone    bool
			thinkingChars   int
			thinkingStart   time.Time
		)
		finishThinking := func() {
			if !thinkingStarted || thinkingDone {
				return
			}
			thinkingDone = true
			if hooks.OnThinkingDone != nil {
				hooks.OnThinkingDone(thinkingChars, time.Since(thinkingStart))
			}
		}

		resp, err := e.Client.StreamChat(ctx, req, func(ev model.StreamEvent) {
			switch ev.Type {
			case model.StreamThinking:
				if ev.Delta == "" {
					return
				}
				if !thinkingStarted {
					thinkingStarted = true
					thinkingStart = time.Now()
				}
				thinkingChars += utf8.RuneCountInString(ev.Delta)
				if hooks.OnThinkingDelta != nil {
					hooks.OnThinkingDelta(ev.Delta)
				}
			case model.StreamText:
				finishThinking()
				if ev.Delta != "" && hooks.OnTextDelta != nil {
					hooks.OnTextDelta(ev.Delta)
				}
			case model.StreamUsage:
				if ev.Usage != nil && hooks.OnUsage != nil {
					hooks.OnUsage(*ev.Usage)
				}
			}
		})
		finishThinking()
		if err != nil {
			return nil, err
		}
		if resp == nil {
			return nil, errors.New("empty model response")
		}

		e.addUsage(resp.Usage)

		assistantMsg := model.Message{
			Role:             "assistant",
			Content:          resp.Content,
			ReasoningContent: resp.ReasoningContent,
		}
		if len(resp.ToolCalls) > 0 {
			assistantMsg.ToolCalls = resp.ToolCalls
		}
		if err := e.appendMessage(assistantMsg); err != nil {
			return nil, err
		}
		assistantIdx := len(e.Messages) - 1

		if len(resp.ToolCalls) == 0 {
			return &TurnResult{
				Response:  resp.Content,
				Reasoning: resp.ReasoningContent,
				Steps:     step + 1,
				Usage:     e.snapshotUsage(),
			}, nil
		}

		var pendingImages []model.Message
		readAllowed := true
		if e.Perms != nil {
			if decision, _ := e.Perms.Evaluate(permissions.CapRead); decision != permissions.Allow {
				readAllowed = false
			}
		}

		calls := resp.ToolCalls
		for i := 0; i < len(calls); {
			if err := ctx.Err(); err != nil {
				e.ensureToolResponses(assistantIdx, calls)
				return nil, err
			}

			tc := calls[i]
			rawArgs := normalizeToolArgs(tc.Function.Arguments)
			tool, ok := e.lookupTool(tc.Function.Name)
			if !ok {
				if err := e.appendMessage(model.Message{
					Role:       "tool",
					ToolCallID: tc.ID,
					Name:       tc.Function.Name,
					Content:    "unknown tool: " + tc.Function.Name,
				}); err != nil {
					e.ensureToolResponses(assistantIdx, calls)
					return nil, err
				}
				i++
				continue
			}

			if len(calls) > 1 && readAllowed && isParallelReadOnly(tool) {
				batch := []parallelToolCall{{tc: tc, tool: tool, rawArgs: rawArgs}}
				j := i + 1
				for j < len(calls) {
					nextTC := calls[j]
					nextTool, nextOK := e.lookupTool(nextTC.Function.Name)
					if !nextOK || !isParallelReadOnly(nextTool) {
						break
					}
					batch = append(batch, parallelToolCall{
						tc:      nextTC,
						tool:    nextTool,
						rawArgs: normalizeToolArgs(nextTC.Function.Arguments),
					})
					j++
				}
				if len(batch) >= 2 {
					if err := e.runParallelToolBatch(ctx, batch, hooks, &pendingImages); err != nil {
						e.ensureToolResponses(assistantIdx, calls)
						return nil, err
					}
					i = j
					continue
				}
			}

			if err := e.runSequentialToolCall(ctx, tc, tool, rawArgs, hooks, &pendingImages); err != nil {
				e.ensureToolResponses(assistantIdx, calls)
				return nil, err
			}
			i++
		}

		for _, imgMsg := range pendingImages {
			if err := e.appendMessage(imgMsg); err != nil {
				return nil, err
			}
		}
	}

	return &TurnResult{
		Response: i18n.T(e.Lang, "max_steps_reached", maxSteps),
		Steps:    maxSteps,
		Usage:    e.snapshotUsage(),
	}, nil
}

func (e *Engine) runSequentialToolCall(ctx context.Context, tc model.ToolCall, tool tools.Tool, rawArgs json.RawMessage, hooks Hooks, pendingImages *[]model.Message) error {
	blocked := false
	execCtx := ctx
	isWorktreeDelegate := e.isDelegateWorktree(tool, rawArgs)

	if e.Perms != nil {
		capability := e.effectiveCapability(tool, rawArgs)
		permToolName := tc.Function.Name
		planLabel := tc.Function.Name
		denyMsg := "Tool execution denied by permission policy."
		if isWorktreeDelegate {
			permToolName = "delegate"
			planLabel = "delegate(worktree)"
			denyMsg = "Error: worktree delegation denied by permission policy"
		}

		decision, blockedByPlan := e.Perms.Evaluate(capability)
		switch decision {
		case permissions.Deny:
			if blockedByPlan {
				denyMsg = i18n.T(e.Lang, "plan_mode_blocked", planLabel)
			}
			if err := e.appendMessage(model.Message{
				Role:       "tool",
				ToolCallID: tc.ID,
				Name:       tc.Function.Name,
				Content:    denyMsg,
			}); err != nil {
				return err
			}
			blocked = true
		case permissions.Ask:
			choice := ApproveDeny
			if e.Approve != nil {
				var err error
				choice, err = e.Approve(ctx, permToolName, capability, rawArgs)
				if err != nil {
					if ctx.Err() != nil || errors.Is(err, context.Canceled) {
						return err
					}
					choice = ApproveDeny
				}
			}
			switch choice {
			case ApproveSession:
				_ = e.Perms.SetRule(permissions.ScopeSession, capability, permissions.Allow)
			case ApproveOnce:
				if isWorktreeDelegate {
					execCtx = context.WithValue(ctx, worktreeApprovedKey{}, true)
				}
			default:
				if err := e.appendMessage(model.Message{
					Role:       "tool",
					ToolCallID: tc.ID,
					Name:       tc.Function.Name,
					Content:    i18n.T(e.Lang, "approval_denied_msg", permToolName),
				}); err != nil {
					return err
				}
				blocked = true
			}
		}
	}
	if blocked {
		return nil
	}

	if hooks.OnToolStart != nil {
		hooks.OnToolStart(tc.Function.Name, rawArgs)
	}

	if e.HooksManager != nil {
		if preErr := e.HooksManager.RunPreTool(execCtx, tc.Function.Name, rawArgs, e.Workspace); preErr != nil {
			errMsg := formatToolResult("", fmt.Errorf("blocked by pre_tool hook: %w", preErr))
			if hooks.OnToolEnd != nil {
				hooks.OnToolEnd(tc.Function.Name, errMsg, preErr)
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return e.appendMessage(model.Message{
				Role:       "tool",
				ToolCallID: tc.ID,
				Name:       tc.Function.Name,
				Content:    errMsg,
			})
		}
	}

	resultText, richOutput, execErr := e.executeToolCall(execCtx, tool, rawArgs)
	resultText = formatToolResult(resultText, execErr)

	if e.HooksManager != nil {
		notes := e.HooksManager.RunPostTool(execCtx, tc.Function.Name, rawArgs, resultText, execErr, e.Workspace)
		if len(notes) > 0 {
			resultText += "\n[post_tool hook]\n" + strings.Join(notes, "\n")
		}
	}

	if hooks.OnToolEnd != nil {
		hooks.OnToolEnd(tc.Function.Name, resultText, execErr)
	}

	if err := e.appendMessage(model.Message{
		Role:       "tool",
		ToolCallID: tc.ID,
		Name:       tc.Function.Name,
		Content:    resultText,
	}); err != nil {
		return err
	}

	if len(richOutput.Images) > 0 {
		*pendingImages = append(*pendingImages, imageMessage(tc.Function.Name, richOutput.Images))
	}
	if execErr != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return nil
}

func (e *Engine) runParallelToolBatch(ctx context.Context, batch []parallelToolCall, hooks Hooks, pendingImages *[]model.Message) error {
	for _, call := range batch {
		if hooks.OnToolStart != nil {
			hooks.OnToolStart(call.tc.Function.Name, call.rawArgs)
		}
	}

	results := make([]toolExecResult, len(batch))
	var wg sync.WaitGroup
	for k := range batch {
		wg.Add(1)
		go func(k int) {
			defer wg.Done()
			call := batch[k]
			if e.HooksManager != nil {
				if preErr := e.HooksManager.RunPreTool(ctx, call.tc.Function.Name, call.rawArgs, e.Workspace); preErr != nil {
					results[k] = toolExecResult{err: fmt.Errorf("blocked by pre_tool hook: %w", preErr)}
					return
				}
			}
			text, richOutput, execErr := e.executeToolCall(ctx, call.tool, call.rawArgs)
			if e.HooksManager != nil {
				notes := e.HooksManager.RunPostTool(ctx, call.tc.Function.Name, call.rawArgs, formatToolResult(text, execErr), execErr, e.Workspace)
				if len(notes) > 0 {
					if text != "" {
						text += "\n"
					}
					text += "[post_tool hook]\n" + strings.Join(notes, "\n")
				}
			}
			results[k] = toolExecResult{text: text, rich: richOutput, err: execErr}
		}(k)
	}
	wg.Wait()

	for k, call := range batch {
		result := results[k]
		resultText := formatToolResult(result.text, result.err)
		if hooks.OnToolEnd != nil {
			hooks.OnToolEnd(call.tc.Function.Name, resultText, result.err)
		}
		if err := e.appendMessage(model.Message{
			Role:       "tool",
			ToolCallID: call.tc.ID,
			Name:       call.tc.Function.Name,
			Content:    resultText,
		}); err != nil {
			return err
		}
		if len(result.rich.Images) > 0 {
			*pendingImages = append(*pendingImages, imageMessage(call.tc.Function.Name, result.rich.Images))
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return nil
}

func (e *Engine) lookupTool(name string) (tools.Tool, bool) {
	if e.Registry == nil {
		return nil, false
	}
	return e.Registry.Get(name)
}
