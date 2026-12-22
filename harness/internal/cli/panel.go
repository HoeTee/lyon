package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/king-ly01/lyon-harness/internal/i18n"
	"github.com/king-ly01/lyon-harness/internal/store"
	"github.com/king-ly01/lyon-harness/internal/tui"
	"github.com/king-ly01/lyon-harness/internal/ui"
)

func (r *REPL) seedState() {
	r.updateBot(Bot{BotID: firstNonEmpty(r.activeBotID, r.activeThreadID), ThreadID: r.activeThreadID, Slug: r.activeBotSlug, IsPrimary: true})
	if r.localWorkspaceID != "" {
		r.workspace("LOCAL", r.localWorkspaceID, "ONLINE")
	}
	if r.cloudWorkspaceID != "" {
		r.workspace("CLOUD", r.cloudWorkspaceID, "ONLINE")
	}
}
func (r *REPL) workspace(kind, id, status string) {
	p, _ := json.Marshal(map[string]string{"execution_kind": kind, "workspace_id": id, "status": status})
	r.state.Reduce(store.Event{Kind: "workspace.status", Payload: p})
}
func (r *REPL) updateBot(value any) {
	payload, _ := json.Marshal(value)
	r.state.Reduce(store.Event{Kind: "bot.updated", Payload: payload})
}
func (r *REPL) roster(ctx context.Context) ([]Bot, error) {
	bots, err := r.client.ListAccountBots(ctx, true)
	if isNotFoundErr(err) {
		bots, err = r.client.ListBots(ctx, r.sessionID)
	}
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range bots {
		b := &bots[i]
		b.ThreadID = firstNonEmpty(b.ThreadID, b.MainThreadID)
		if b.BotID == r.activeBotID && r.activeThreadID != "" {
			b.ThreadID = r.activeThreadID
		}
		r.updateBot(b)
	}
	for _, b := range r.state.Snapshot().Bots {
		for i := range bots {
			if bots[i].BotID == b.ID {
				bots[i].ActiveSwarmCount = b.ActiveSwarmCount
				bots[i].LifecycleStatus = b.Status
			}
		}
	}
	return bots, nil
}
func (r *REPL) openInbox(ctx context.Context) ([]InboxItem, error) {
	items, err := r.client.ListInbox(ctx, "OPEN")
	if err != nil {
		return nil, err
	}
	var summaries store.ReplaceInbox
	for _, it := range items {
		summaries = append(summaries, store.InboxSummary{ItemID: it.ItemID, Kind: it.Kind, Title: it.Title, ThreadID: it.ThreadID, BotID: it.BotID, PayloadJSON: it.PayloadJSON})
	}
	r.reduce(summaries)
	return items, nil
}
func (r *REPL) removeInbox(id string) {
	payload, _ := json.Marshal(map[string]string{"item_id": id})
	r.reduce(store.Event{Kind: "inbox.resolved", Payload: payload})
}
func (r *REPL) reduce(action store.Action) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.state.Reduce(action)
}
func (r *REPL) view() store.UIState {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state.Snapshot()
}
func (r *REPL) docked() bool { return !r.inline && r.term.FullScreen() }
func (r *REPL) workspaceSummary() string {
	if r.localWorkspaceID == "" {
		return "cloud"
	}
	if r.cloudWorkspaceID != "" {
		return "local+cloud"
	}
	return "local"
}
func (r *REPL) dockStatusLeft() string {
	left := fmt.Sprintf("%s · %s · %s", r.activeBotSlug, firstNonEmpty(r.activeBotModel, r.defaultModel), r.workspaceSummary())
	if n := len(r.view().OpenInbox); n > 0 {
		left += fmt.Sprintf(" · Needs You(%d)", n)
	}
	return left
}
func (r *REPL) dockStatusRight() string {
	if r.cfg.Lang == "zh-CN" {
		return "就绪"
	}
	return "ready"
}

func (r *REPL) persistPreferences(mutate func(*Config)) error {
	if r.cfgPath == "" && firstEnv("LYONBRUV_CONFIG_PATH", "LYON_CONFIG_PATH", "XDG_CONFIG_HOME") == "" {
		return nil
	}
	diskCfg, err := LoadDiskConfig(r.cfgPath)
	if err != nil {
		return err
	}
	mutate(&diskCfg)
	return SaveConfig(r.cfgPath, diskCfg)
}

func (r *REPL) preference(ctx context.Context, cmd, value string) error {
	density, theme := r.term.Display()
	current := theme
	choices := []string{"edge", "sigil"}
	previews := []string{"╱╱ LYON BRUV", "◥ ◤  L Y O N"}
	var items []ui.SelectItem
	switch cmd {
	case "/density":
		current = density
		choices = []string{"rich", "compact", "plain"}
		previews = []string{"◆  Title   ╭─ code ─╮", "Read  ✓  31ms", "Text"}
	case "/effort":
		current = r.effort
		choices = []string{"none", "low", "medium", "high"}
		previews = []string{"use model default", "light reasoning", "balanced reasoning", "deep reasoning"}
	case "/lang":
		current = r.cfg.Lang
		choices = nil
		for _, l := range i18n.AllLanguages() {
			choices = append(choices, l.Code)
			items = append(items, ui.SelectItem{Label: fmt.Sprintf("%s (%s)", l.NativeName, l.Code), Description: l.Name, Value: l.Code, Selected: l.Code == current})
		}
	}
	if value == "" {
		if !r.term.TTY() {
			r.printf("%s: %s (%s)\n", cmd[1:], current, strings.Join(choices, " | "))
			return nil
		}
		if len(items) == 0 {
			for i, v := range choices {
				items = append(items, ui.SelectItem{Label: v, Value: v, Description: previews[i], Selected: v == current})
			}
		}
		_, item, cancel, err := r.term.SelectOne(cmd, items, false)
		if err != nil || cancel {
			return err
		}
		value = item.Value
	}
	if cmd == "/lang" {
		value = i18n.NormalizeLang(value)
	}
	if !slices.Contains(choices, value) {
		return fmt.Errorf("usage: %s %s", cmd, strings.Join(choices, "|"))
	}
	switch cmd {
	case "/effort":
		if r.client != nil && r.activeBotID != "" {
			if _, err := r.client.PatchBot(ctx, r.activeBotID, PatchBotReq{ReasoningEffort: value}); err != nil {
				return err
			}
		}
		r.effort = value
		r.cfg.Effort = value
		if err := r.persistPreferences(func(c *Config) { c.Effort = value }); err != nil {
			return err
		}
	case "/lang":
		r.cfg.Lang = value
		r.sp = ui.NewStreamPrinter(r.term, value, r.cfg.ShowThinking)
		if err := r.persistPreferences(func(c *Config) { c.Lang = value }); err != nil {
			return err
		}
		r.printf("%s\n", i18n.T(value, "lang_switched", value, i18n.Lookup(value).NativeName))
		return nil
	case "/theme":
		r.term.SetDisplay(cmd, value)
		r.cfg.Theme = value
		if err := r.persistPreferences(func(c *Config) { c.Theme = value }); err != nil {
			return err
		}
	case "/density":
		r.term.SetDisplay(cmd, value)
		r.cfg.Density = value
		if err := r.persistPreferences(func(c *Config) { c.Density = value }); err != nil {
			return err
		}
	default:
		r.term.SetDisplay(cmd, value)
	}
	r.printf("%s: %s\n", cmd[1:], value)
	return nil
}

func (r *REPL) drawer(ctx context.Context) error {
	items, err := r.openInbox(ctx)
	if err != nil {
		return err
	}
	r.reduce(store.ToggleDrawer{})
	defer r.reduce(store.ToggleDrawer{})
	cols, rows := r.term.Size()
	r.reduce(store.SetDimensions{Cols: cols, Rows: min(rows, max(4, len(items)+2))})
	if !r.term.TTY() {
		// P0 #1: NEVER call resolveInboxItemsInteractive on a non-TTY reader (EOF would auto-DENY/auto-ALLOW).
		frame := tui.Render(r.view(), false)
		r.printf("%s\n", strings.Join(frame.Lines, "\n"))
		return nil
	}
	rs := ui.NewRenderState(r.term)
	defer rs.Clear()
	for {
		v := r.view()
		f := tui.Render(v, r.term.Color())
		if err := rs.RenderWithCursor(f.Lines, f.CursorRow, f.CursorCol); err != nil {
			return err
		}
		key, err := r.term.ReadInteractiveKey(ctx)
		if err != nil {
			return err
		}
		if key.Kind == ui.KeyCtrlC || key.Kind == ui.KeyEsc || key.Kind == ui.KeyTab || key.Kind == ui.KeyCtrlD {
			return nil
		}
		a, intent := tui.HandleKey(v, key)
		if a != nil {
			r.reduce(a)
		}
		if intent == nil {
			continue
		}
		_ = rs.Clear()
		for _, it := range items {
			if it.ItemID != intent.ItemID {
				continue
			}
			if intent.Action != "open" && (it.Kind == "APPROVAL" || it.Kind == "BOT_CREATE_PROPOSAL" || it.Kind == "ROUTINE_CREATE_PROPOSAL" || it.Kind == "MCP_TRUST") {
				decision := map[string]string{"APPROVAL": "ALLOW_ONCE", "BOT_CREATE_PROPOSAL": "APPROVE", "ROUTINE_CREATE_PROPOSAL": "CONFIRM", "MCP_TRUST": "TRUST"}[it.Kind]
				req := ResolveInboxReq{Decision: decision}
				if intent.Action == "deny" {
					req.Decision = "DENY"
				}
				if it.Kind == "MCP_TRUST" {
					var p map[string]any
					_ = json.Unmarshal(it.PayloadJSON, &p)
					req.ConfigSHA256 = strField(p, "config_sha256", "config_sha")
					if intent.Action == "deny" {
						req.Decision = "REJECT"
					}
				}
				if _, err := r.client.ResolveInbox(ctx, it.ItemID, req); err != nil {
					return err
				}
				r.removeInbox(it.ItemID)
			} else if _, err := r.resolveInboxItemsInteractive(ctx, []InboxItem{it}); err != nil {
				return err
			}
			break
		}
		if len(r.view().OpenInbox) == 0 {
			return nil
		}
	}
}

func (r *REPL) applyThread(e store.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.state.Reduce(e)
	if e.Kind == "resync" {
		r.lastThreadSeq = e.Seq
		r.activeTurnRev = e.Revision
	} else {
		r.lastThreadSeq = max(r.lastThreadSeq, e.Seq)
	}
	if e.Revision > 0 {
		r.activeTurnRev = e.Revision
	}
	switch e.Kind {
	case "turn.succeeded", "turn.completed", "turn.done", "turn.failed", "turn_failed", "turn.cancelled", "turn.canceled":
		r.activeTurnID = ""
	case "resync":
		r.activeTurnID = e.TurnID
	}
}

func (r *REPL) accountCommand(ctx context.Context, cmd string, args []string, rest string) error {
	switch cmd {
	case "/drawer":
		return r.drawer(ctx)
	case "/memory":
		if len(args) > 0 {
			switch strings.ToLower(args[0]) {
			case "add", "set", "remember":
				if len(args) < 3 {
					return errors.New("usage: /memory add <key> <content>")
				}
				tail := strings.TrimSpace(strings.TrimPrefix(rest, args[0]))
				content := strings.TrimSpace(strings.TrimPrefix(tail, args[1]))
				m, err := r.client.CreateMemory(ctx, args[1], content, "USER", "")
				if err != nil {
					return err
				}
				r.printf("Remembered %s %s\n", args[1], m.ID)
				return nil
			case "rm", "del", "delete", "forget":
				if len(args) != 2 {
					return errors.New("usage: /memory rm <memory_id>")
				}
				return r.client.DeleteMemory(ctx, args[1])
			}
		}
		memories, err := r.client.ListMemories(ctx, rest)
		if err != nil {
			return err
		}
		for _, m := range memories {
			r.printf("%s %s: %s\n", m.ID, m.Key, ui.NormalizePastedText(m.Content))
		}
	case "/remember":
		if len(args) < 2 {
			return errors.New("usage: /remember <key> <content>")
		}
		m, err := r.client.CreateMemory(ctx, args[0], strings.TrimSpace(rest[len(args[0]):]), "USER", "")
		if err != nil {
			return err
		}
		r.printf("Remembered %s %s\n", args[0], m.ID)
	case "/forget":
		if len(args) != 1 {
			return errors.New("usage: /forget <memory_id>")
		}
		return r.client.DeleteMemory(ctx, rest)
	case "/webhook":
		if len(args) == 3 && args[0] == "set" {
			return r.client.UpsertWebhook(ctx, args[1], args[2], "")
		}
		if rest != "" && rest != "list" {
			return errors.New("usage: /webhook list | set <channel> <url>")
		}
		hooks, err := r.client.ListWebhooks(ctx)
		if err != nil {
			return err
		}
		for _, h := range hooks {
			r.printf("%s %s\n", h.Channel, h.URL)
		}
	case "/routine":
		return r.routine(ctx, args)
	case "/attach":
		if rest == "" {
			return errors.New("usage: /attach <filepath>")
		}
		id, err := r.client.UploadAttachmentFile(ctx, r.sessionID, r.activeWorkspaceID(), strings.Trim(rest, `"'`))
		if err != nil {
			return err
		}
		r.attachments = append(r.attachments, id)
		r.printf("Queued attachment %s\n", id)
	case "/history":
		limit := int(parseInt64Default(rest, 0))
		if rest == "" {
			limit = 30
		}
		if limit < 1 {
			return errors.New("usage: /history [positive limit]")
		}
		limit = min(limit, 200)
		msgs, err := r.client.GetThreadHistory(ctx, r.activeThreadID, 0, limit)
		if err != nil {
			return err
		}
		for _, m := range msgs[max(0, len(msgs)-limit):] {
			r.printf("%s: %s\n", ui.NormalizePastedText(m.Role), ui.NormalizePastedText(firstNonEmpty(m.Text, m.Content)))
		}
	}
	return nil
}

func (r *REPL) routine(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] == "list" {
		list, err := r.client.ListSchedules(ctx, r.activeBotID)
		if err != nil {
			return err
		}
		for _, s := range list {
			r.printf("%s %s %s enabled=%t %s\n", firstNonEmpty(s.ID, s.RoutineID), s.CronExpr, s.Timezone, s.Enabled, ui.NormalizePastedText(s.Prompt))
		}
		return nil
	}
	if len(args) == 2 {
		switch args[0] {
		case "pause", "resume":
			return r.client.UpdateSchedule(ctx, args[1], args[0] == "resume")
		case "rm":
			return r.client.DeleteSchedule(ctx, args[1])
		}
	}
	if args[0] != "add" || len(args) < 8 {
		return errors.New("usage: /routine list | add <5-field cron> <timezone> [CLOUD|LOCAL|AUTO] <prompt> | pause|resume|rm <id>")
	}
	cron := strings.Trim(strings.Join(args[1:6], " "), `"'`)
	hint := "CLOUD"
	prompt := args[7:]
	switch h := strings.ToUpper(prompt[0]); h {
	case "CLOUD", "LOCAL", "AUTO":
		hint = h
		prompt = prompt[1:]
	}
	if len(prompt) == 0 {
		return errors.New("routine prompt required")
	}
	s, err := r.client.CreateSchedule(ctx, r.activeBotID, cron, args[6], hint, strings.Join(prompt, " "))
	if err != nil {
		return err
	}
	r.printf("Created routine %s\n", firstNonEmpty(s.ID, s.RoutineID))
	return nil
}
