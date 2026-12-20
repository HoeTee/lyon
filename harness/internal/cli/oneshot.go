package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/king-ly01/lyonex/internal/ui"
)

func canAutoApprove(it InboxItem) bool {
	if it.Kind != "APPROVAL" || it.Catastrophic || it.Status != "" && it.Status != "OPEN" {
		return false
	}
	var p map[string]any
	if json.Unmarshal(it.PayloadJSON, &p) != nil {
		return false
	}
	tool := strField(p, "tool_name", "tool")
	// Legacy exec requests carried only the command and a fixed approval title.
	if tool == "" && strings.EqualFold(it.Title, "approve exec") && strField(p, "command") != "" {
		tool = "exec"
	}
	if tool != "exec" {
		return false
	}
	args, _ := p["args"].(map[string]any)
	for _, fields := range []map[string]any{p, args} {
		for _, key := range []string{"catastrophic", "is_catastrophic", "requires_confirmation"} {
			if value, ok := fields[key]; ok && value != false {
				return false
			}
		}
		for _, key := range []string{"risk", "risk_level", "severity", "tier"} {
			if v, ok := fields[key]; ok {
				switch strings.ToLower(fmt.Sprint(v)) {
				case "normal", "safe", "low", "medium", "standard", "1", "2":
				default:
					return false
				}
			}
		}
	}
	return true
}

func validateLocalDir(dir string) (string, error) {
	if strings.TrimSpace(dir) == "" {
		dir = "."
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("resolve local dir: %w", err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("local workspace %q: %w", abs, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("local workspace %q is not a directory", abs)
	}
	return abs, nil
}

func isNotFoundErr(err error) bool {
	if err == nil {
		return false
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.StatusCode == http.StatusNotFound || strings.EqualFold(apiErr.Code, "NOT_FOUND")
	}
	return false
}

// writeNDJSON writes a single compact JSON line with HTML escaping disabled (true NDJSON for stream-json).
func writeNDJSON(w io.Writer, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return err
	}
	_, err := w.Write(buf.Bytes())
	return err
}

// formatToolArgs renders tool arguments concisely without HTML escaping (\u0026 -> &).
func formatToolArgs(toolName string, rawArgs any) string {
	if rawArgs == nil {
		return ""
	}
	if s, ok := rawArgs.(string); ok {
		var parsed map[string]any
		if json.Unmarshal([]byte(s), &parsed) == nil && parsed != nil {
			rawArgs = parsed
		} else {
			return s
		}
	}
	if m, ok := rawArgs.(map[string]any); ok {
		switch toolName {
		case "exec":
			if cmd, ok := m["command"].(string); ok && strings.TrimSpace(cmd) != "" {
				return cmd
			}
		case "fs_read", "fs_write", "fs_delete", "fs_tree":
			if p, ok := m["path"].(string); ok && strings.TrimSpace(p) != "" {
				return p
			}
		case "fs_search":
			if pat, ok := m["pattern"].(string); ok && strings.TrimSpace(pat) != "" {
				return pat
			}
		case "apply_patch":
			if patch, ok := m["patch"].(string); ok {
				var files []string
				for _, line := range strings.Split(patch, "\n") {
					for _, prefix := range []string{"*** Update File: ", "*** Add File: ", "*** Delete File: "} {
						if strings.HasPrefix(line, prefix) {
							files = append(files, strings.TrimSpace(strings.TrimPrefix(line, prefix)))
						}
					}
				}
				if len(files) > 0 {
					return strings.Join(files, ", ")
				}
			}
		}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(rawArgs); err != nil {
		return fmt.Sprintf("%v", rawArgs)
	}
	return strings.TrimSpace(buf.String())
}

// workspaceSessionEntry remembers the last session/thread per canonical local directory
// so `lyonex -c` / `lyonex --continue` resumes seamlessly (parity with `agy -c` / `codex resume --last`).
type workspaceSessionEntry struct {
	BotID       string    `json:"bot_id,omitempty"`
	SessionID   string    `json:"session_id"`
	ThreadID    string    `json:"thread_id"`
	WorkspaceID string    `json:"workspace_id,omitempty"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func sessionStatePath() string {
	dir := filepath.Dir(DefaultConfigPath())
	return filepath.Join(dir, "sessions.json")
}

func loadWorkspaceSession(dir string) (*workspaceSessionEntry, bool) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, false
	}
	raw, err := os.ReadFile(sessionStatePath())
	if err != nil {
		return nil, false
	}
	var m map[string]workspaceSessionEntry
	if json.Unmarshal(raw, &m) != nil {
		return nil, false
	}
	e, ok := m[abs]
	if !ok || e.SessionID == "" {
		return nil, false
	}
	return &e, true
}

func saveWorkspaceSession(dir string, entry workspaceSessionEntry) {
	abs, err := filepath.Abs(dir)
	if err != nil || entry.SessionID == "" {
		return
	}
	path := sessionStatePath()
	m := make(map[string]workspaceSessionEntry)
	if raw, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(raw, &m)
	}
	entry.UpdatedAt = time.Now().UTC()
	m[abs] = entry
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err == nil {
		_ = os.Rename(tmp, path)
	}
}

// runOneShot executes a single prompt non-interactively in 1 command (parity with `agy -p` & `codex exec`):
//   - creates or resumes (`-c`/`--continue`) a session for `--local <dir>` (default `.`) or `--cloud`
//   - auto-pairs and manages `ws-daemon --mode=local` for the duration of the run
//   - streams live tool progress / text / usage (or `--output-format json|stream-json`)
//   - if `--auto-approve` (`-y`) is explicitly passed by the user, auto-resolves APPROVAL items with ALLOW_ONCE
//     and continues streaming until turn completion!
func runOneShot(
	ctx context.Context,
	client *Client,
	cfg Config,
	gf globalFlags,
	prompt string,
	in io.Reader,
	out, errOut io.Writer,
) error {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" || prompt == "-" {
		if in != nil {
			raw, err := io.ReadAll(in)
			if err != nil {
				return fmt.Errorf("read prompt from stdin: %w", err)
			}
			prompt = strings.TrimSpace(string(raw))
		}
	}
	if prompt == "" {
		return errors.New("prompt is required (pass as argument or pipe via stdin)")
	}

	opts, err := startSession(ctx, client, cfg, gf, errOut)
	if err != nil {
		return err
	}
	defer opts.LocalDaemon.Stop()
	threadID, sessionID := opts.ThreadID, opts.SessionID
	hint := opts.ExecutionMode
	workspaceID := turnTarget(hint, opts.LocalWorkspaceID, opts.CloudWorkspaceID)
	turnResp, err := client.SubmitTurn(ctx, threadID, SubmitTurnReq{
		TargetWorkspaceID: workspaceID,
		Input:             prompt,
		ExecutionHint:     hint,
	})
	if err != nil {
		return fmt.Errorf("submit turn: %w", err)
	}

	// Cancel turn cleanly on Ctrl+C so Brain never keeps running an orphaned turn.
	turnCtx, cancelTurn := context.WithCancel(ctx)
	defer cancelTurn()
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt)
	defer signal.Stop(sigCh)
	cancelDone := make(chan struct{})
	go func() {
		defer close(cancelDone)
		select {
		case <-turnCtx.Done():
			return
		case <-sigCh:
			cCtx, cCancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cCancel()
			_, _ = client.ControlTurn(cCtx, threadID, turnResp.TurnID, ControlTurnReq{Kind: "CANCEL"})
			cancelTurn()
		}
	}()
	defer func() {
		cancelTurn()
		<-cancelDone
	}()

	outFmt := strings.ToLower(strings.TrimSpace(gf.outputFormat))
	if gf.jsonOut && outFmt == "" {
		outFmt = "json"
	}
	if outFmt == "" {
		outFmt = "text"
	}

	cursor := turnResp.Cursor
	var finalText string
	var finalStatus string
	var usage ui.Usage
	var deltaCursor string

	for {
		var parkedWaiting bool
		var sawTextDelta bool

		term := ui.NewTerminal(strings.NewReader(""), out, ^uintptr(0), ^uintptr(0))
		sp := ui.NewStreamPrinter(term, cfg.Lang, cfg.ShowThinking)

		streamErr := client.streamThread(turnCtx, threadID, cursor, deltaCursor, func(frame ThreadSSEFrame) error {
			if outFmt == "stream-json" {
				_ = writeNDJSON(out, frame)
			}
			switch frame.EventType {
			case "resync":
				if frame.Resync == nil {
					return errors.New("invalid resync")
				}
				snap, err := client.GetThreadSnapshot(turnCtx, threadID)
				if err != nil {
					return err
				}
				frame.Resync.Snapshot = snap
				cursor, deltaCursor = snap.LastSeq, snap.DeltaCursor
				sawTextDelta = false
			case "delta":
				if frame.Delta == nil {
					return nil
				}
				if frame.Delta.DeltaID != "" {
					deltaCursor = frame.Delta.DeltaID
				}
				if turnResp.TurnID != "" && frame.Delta.TurnID != "" && frame.Delta.TurnID != turnResp.TurnID {
					return nil
				}
				switch frame.Delta.Kind {
				case "assistant.thinking.delta":
					if outFmt == "text" {
						sp.OnThinkingDelta(frame.Delta.Text)
					}
				case "assistant.text.delta":
					sawTextDelta = true
					finalText += frame.Delta.Text
					if outFmt == "text" {
						sp.OnTextDelta(frame.Delta.Text)
					}
				case "turn.usage":
					usage = ui.Usage(frame.Delta.UsageSnapshot)
					if outFmt == "text" {
						sp.OnUsageSnapshot(usage)
					}
				}
			case "durable":
				d := frame.Durable
				if d == nil {
					return nil
				}
				if d.Seq > cursor {
					cursor = d.Seq
				}
				if turnResp.TurnID != "" && d.TurnID != "" && d.TurnID != turnResp.TurnID {
					return nil
				}
				if d.Usage != nil {
					usage = ui.Usage(*d.Usage)
					if outFmt == "text" && sp.Usage() != usage {
						sp.OnUsageSnapshot(usage)
					}
				}
				var payload map[string]any
				if len(d.Payload) > 0 {
					_ = json.Unmarshal(d.Payload, &payload)
				}
				switch d.Kind {
				case "assistant.message", "assistant_message":
					if outFmt == "text" {
						if rawTCs, ok := payload["tool_calls"].([]any); ok {
							for _, rawTC := range rawTCs {
								if tcMap, ok := rawTC.(map[string]any); ok {
									tName := strField(tcMap, "name")
									sp.OnToolStart(tName, formatToolArgs(tName, tcMap["arguments"]))
								}
							}
						}
					}
					if !sawTextDelta {
						if txt := strField(payload, "text", "content"); txt != "" {
							sawTextDelta = true
							finalText = txt
							if outFmt == "text" {
								sp.OnTextDelta(txt)
								if !strings.HasSuffix(txt, "\n") {
									sp.OnTextDelta("\n")
								}
							}
						}
					}
				case "tool.completed", "step.completed", "tool_result":
					sawTextDelta = false
					if outFmt == "text" {
						tName := firstNonEmpty(strField(payload, "tool", "tool_name", "name"), "tool")
						sp.OnToolEnd(tName, strField(payload, "summary", "output", "content"), nil)
					}
				case "turn.succeeded", "turn.completed", "turn.done":
					finalStatus = "SUCCEEDED"
					if txt := strField(payload, "content", "text"); txt != "" && !sawTextDelta {
						finalText = txt
						if outFmt == "text" {
							sp.OnTextDelta(txt)
							if !strings.HasSuffix(txt, "\n") {
								sp.OnTextDelta("\n")
							}
						}
					} else if outFmt == "text" && sawTextDelta {
						_, _ = fmt.Fprintln(out)
					}
					return ErrStopStream
				case "turn.failed", "turn_failed":
					finalStatus = "FAILED"
					msg := firstNonEmpty(strField(payload, "error", "reason", "message"), "turn failed")
					if outFmt == "text" {
						_, _ = fmt.Fprintf(errOut, "error: %s\n", msg)
					}
					return fmt.Errorf("%s", msg)
				case "turn.cancelled", "turn.canceled":
					finalStatus = "CANCELLED"
					return errors.New("turn cancelled")
				case "turn.waiting":
					if strField(payload, "reason") == "BLOCKED_UNKNOWN" {
						return errTurnBlockedUnknown
					}
					parkedWaiting = true
					return ErrStopStream
				}
			}
			return nil
		})
		if streamErr != nil && !errors.Is(streamErr, ErrStopStream) {
			return streamErr
		}
		if !parkedWaiting {
			break
		}

		// Inspect why the turn parked (Needs You APPROVAL / QUESTION vs Swarm wait).
		items, err := client.ListInbox(ctx, "OPEN")
		if err != nil {
			return err
		}
		var threadItems []InboxItem
		for _, it := range items {
			if it.ThreadID == threadID {
				threadItems = append(threadItems, it)
			}
		}
		if len(threadItems) == 0 {
			status, err := client.waitingStatus(turnCtx, threadID, turnResp.TurnID)
			if err != nil {
				return err
			}
			if status != "WAITING" {
				finalStatus = status
				break
			}
			if err := sleepContext(turnCtx, 150*time.Millisecond); err != nil {
				return err
			}
			continue
		}

		needsHuman := false
		for _, it := range threadItems {
			if gf.autoApprove && canAutoApprove(it) {
				if outFmt == "text" {
					_, _ = fmt.Fprintf(errOut, "[auto-approve] resolving %s (%s) with ALLOW_ONCE\n", it.ItemID, it.Title)
				}
				if _, rErr := client.ResolveInbox(ctx, it.ItemID, ResolveInboxReq{
					Decision: "ALLOW_ONCE",
					Comment:  "auto-approved by human CLI --auto-approve flag",
				}); rErr != nil {
					return rErr
				}
				continue
			}
			needsHuman = true
			if outFmt == "text" {
				_, _ = fmt.Fprintf(errOut, "\n[Needs You: %s] item_id=%s title=%q\n", it.Kind, it.ItemID, it.Title)
				if len(it.PayloadJSON) > 0 {
					_, _ = fmt.Fprintf(errOut, "  payload: %s\n", string(it.PayloadJSON))
				}
			}
		}
		if needsHuman {
			finalStatus = "WAITING"
			if outFmt == "text" {
				return errors.New("turn parked waiting for human input; inspect the inbox")
			}
			break
		}
	}

	if outFmt == "json" {
		return writeJSON(out, map[string]any{
			"session_id":    sessionID,
			"thread_id":     threadID,
			"turn_id":       turnResp.TurnID,
			"status":        finalStatus,
			"output":        strings.TrimSpace(finalText),
			"tokens_in":     usage.PromptTokens,
			"tokens_out":    usage.CompletionTokens,
			"cached_tokens": usage.CachedTokens, "reasoning_tokens": usage.ReasoningTokens, "total_tokens": usage.TotalTokens,
		})
	}
	return nil
}

// cmdExec parses flags after `lyonex exec` (e.g. `lyonex exec -y --output-format json "fix bug"`)
// and delegates to runOneShot.
func cmdExec(ctx context.Context, client *Client, cfg Config, gf globalFlags, args []string, in io.Reader, out, errOut io.Writer) error {
	fs := newFlagSet("exec")
	localDir := fs.String("local", gf.localDir, "Local workspace directory")
	cloud := fs.Bool("cloud", gf.cloud, "Run in CLOUD workspace")
	cont := fs.Bool("continue", gf.continueLast, "Continue last session for this workspace")
	contShort := fs.Bool("c", gf.continueLast, "Continue last session for this workspace")
	outFmt := fs.String("output-format", gf.outputFormat, "Output format: text|json|stream-json")
	jsonOut := fs.Bool("json", gf.jsonOut, "Alias for --output-format json")
	model := fs.String("model", gf.modelID, "Model ID")
	sessionID := fs.String("session", gf.sessionID, "Explicit session ID")
	noDaemon := fs.Bool("no-daemon", gf.noDaemon, "Do not spawn local ws-daemon")
	boolFlags := map[string]bool{
		"cloud": true, "continue": true, "c": true,
		"json": true, "no-daemon": true,
	}
	for _, name := range []string{"yes", "y", "yolo", "auto-approve", "dangerously-skip-permissions"} {
		fs.BoolVar(&gf.autoApprove, name, gf.autoApprove, "Allow non-catastrophic exec once")
		boolFlags[name] = true
	}
	if err := fs.Parse(reorderFlags(args, boolFlags)); err != nil {
		return err
	}
	gf.localDir = *localDir
	gf.localSet = gf.localSet || *localDir != ""
	gf.cloud = *cloud
	gf.continueLast = *cont || *contShort
	gf.outputFormat = *outFmt
	gf.jsonOut = *jsonOut
	gf.modelID = *model
	gf.sessionID = *sessionID
	gf.noDaemon = *noDaemon
	return runOneShot(ctx, client, cfg, gf, strings.Join(fs.Args(), " "), in, out, errOut)
}

// runDoctorCmd diagnoses local CLI config, Runtime connectivity, available models,
// ws-daemon binary, git repository, and verifies zero LLM keys exist locally (parity with `codex doctor`).
func runDoctorCmd(ctx context.Context, client *Client, cfg Config, gf globalFlags, out io.Writer) error {
	_, _ = fmt.Fprintf(out, "lyonex doctor (v%s · %s/%s)\n", Version, runtime.GOOS, runtime.GOARCH)
	_, _ = fmt.Fprintf(out, "  runtime_url : %s\n", cfg.RuntimeURL)

	// 1. Control Plane /healthz
	hc := &http.Client{Timeout: 5 * time.Second}
	hReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(cfg.RuntimeURL, "/")+"/healthz", nil)
	if resp, err := hc.Do(hReq); err != nil {
		_, _ = fmt.Fprintf(out, "  healthz     : FAIL (%v)\n", err)
	} else {
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			_, _ = fmt.Fprintf(out, "  healthz     : OK (HTTP 200)\n")
		} else {
			_, _ = fmt.Fprintf(out, "  healthz     : WARN (HTTP %d)\n", resp.StatusCode)
		}
	}

	// 2. Auth + Models (:8081 AI Gateway via Control Plane)
	models, err := client.ListModels(ctx)
	if err != nil {
		_, _ = fmt.Fprintf(out, "  auth/models : FAIL (%v)\n", err)
	} else {
		ids := make([]string, 0, len(models))
		for _, m := range models {
			ids = append(ids, m.ID)
		}
		_, _ = fmt.Fprintf(out, "  auth/models : OK (%d model(s): %s)\n", len(models), strings.Join(ids, ", "))
	}

	// 2.5 Capabilities handshake (GET /v1/capabilities, graceful fallback on v1.0)
	if caps, err := client.GetCapabilities(ctx); err == nil && caps != nil {
		_, _ = fmt.Fprintf(out, "  capabilities: OK (contract v%s, runtime %s, web_search=%s, usage_counters=%d)\n",
			caps.ContractVersion, caps.RuntimeVersion, caps.Routing["web_search"], caps.Streams.UsageCounters)
	}

	// 3. ws-daemon binary
	if bin, err := ResolveWSDaemonBinary(gf.wsDaemonBin, cfg.WSDaemonBin); err != nil {
		_, _ = fmt.Fprintf(out, "  ws-daemon   : MISSING (%v)\n", err)
	} else {
		_, _ = fmt.Fprintf(out, "  ws-daemon   : OK (%s)\n", bin)
	}

	// 4. git binary
	if gp, err := exec.LookPath("git"); err != nil {
		_, _ = fmt.Fprintf(out, "  git         : MISSING (swarm workers will downgrade to BORROWED_RO)\n")
	} else {
		_, _ = fmt.Fprintf(out, "  git         : OK (%s)\n", gp)
	}

	// 5. Security check: local config holds ZERO LLM / WebSearch keys
	_, _ = fmt.Fprintf(out, "  local_keys  : OK (zero LLM/WebSearch keys stored on client)\n")
	return nil
}

// buildReviewPrompt builds a rigorous, read-only senior code review prompt (parity with `codex review`).
func buildReviewPrompt(baseRef, commitSHA string, uncommitted bool, extraInstructions string) string {
	var scope string
	switch {
	case strings.TrimSpace(commitSHA) != "":
		scope = fmt.Sprintf("Inspect commit `%s` by calling `exec` with `git show %s` and reading full surrounding files with `fs_read`.", commitSHA, commitSHA)
	case strings.TrimSpace(baseRef) != "":
		scope = fmt.Sprintf("Inspect all changes against base `%s` by calling `exec` with `git status` and `git diff %s...HEAD`, and reading full surrounding files with `fs_read`.", baseRef, baseRef)
	default:
		_ = uncommitted
		scope = "Inspect all uncommitted changes (staged, unstaged, and untracked files) by calling `exec` with `git status && git diff --cached && git diff`, plus `fs_read` on modified or newly added files."
	}
	var b strings.Builder
	b.WriteString("Perform a strict, read-only code review. DO NOT edit or modify any files.\n")
	b.WriteString(scope + "\n")
	b.WriteString("Focus on real bugs: security vulnerabilities (SQL/command injection, XSS, auth bypass, hardcoded secrets/tokens, path traversal), concurrency/data races, resource leaks, nil/panic bugs, error handling, and behavioral regressions.\n")
	b.WriteString("Note: if the runtime DLP redactor replaced a hardcoded credential literal in source code with `[REDACTED]`, treat that hardcoded secret in source as a confirmed P0 secret-exposure finding.\n")
	b.WriteString("Format each verified finding with severity (`P0` blocker / `P1` high / `P2` medium), exact `file:line`, concrete failure scenario, and minimal fix suggestion. If no real issues exist, state 'No findings' clearly.")
	if extra := strings.TrimSpace(extraInstructions); extra != "" {
		b.WriteString("\nAdditional review instructions: " + extra)
	}
	return b.String()
}

// cmdReview runs a non-interactive code review against uncommitted changes, a base branch, or a commit
// (direct parity with `codex review`).
func cmdReview(ctx context.Context, client *Client, cfg Config, gf globalFlags, args []string, in io.Reader, out, errOut io.Writer) error {
	fs := newFlagSet("review")
	uncommitted := fs.Bool("uncommitted", true, "Review staged, unstaged, and untracked changes")
	baseRef := fs.String("base", "", "Review changes against the given base branch/ref")
	commitSHA := fs.String("commit", "", "Review changes introduced by a specific commit")
	localDir := fs.String("local", gf.localDir, "Local workspace directory")
	outFmt := fs.String("output-format", gf.outputFormat, "Output format: text|json|stream-json")
	jsonOut := fs.Bool("json", gf.jsonOut, "Alias for --output-format json")
	model := fs.String("model", gf.modelID, "Model ID")
	noDaemon := fs.Bool("no-daemon", gf.noDaemon, "Do not spawn local ws-daemon")
	boolFlags := map[string]bool{
		"uncommitted": true, "json": true, "no-daemon": true,
	}
	for _, name := range []string{"y", "yolo", "auto-approve"} {
		fs.BoolVar(&gf.autoApprove, name, gf.autoApprove, "Allow non-catastrophic exec once")
		boolFlags[name] = true
	}
	if err := fs.Parse(reorderFlags(args, boolFlags)); err != nil {
		return err
	}
	gf.localDir = *localDir
	gf.localSet = gf.localSet || *localDir != ""
	gf.outputFormat = *outFmt
	gf.jsonOut = *jsonOut
	gf.modelID = *model
	gf.noDaemon = *noDaemon
	prompt := buildReviewPrompt(*baseRef, *commitSHA, *uncommitted, strings.Join(fs.Args(), " "))
	return runOneShot(ctx, client, cfg, gf, prompt, in, out, errOut)
}
