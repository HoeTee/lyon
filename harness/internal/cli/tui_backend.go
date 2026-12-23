package cli

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/king-ly01/lyon-harness/internal/i18n"
	"github.com/king-ly01/lyon-harness/internal/tui"
	"github.com/king-ly01/lyon-harness/internal/ui"
)

// Serialize session mutations, never the two long-lived subscriptions.
type tuiBackend struct {
	mu    sync.Mutex
	r     *REPL
	out   bytes.Buffer
	color bool
}

var _ tui.Backend = (*tuiBackend)(nil)
var _ tui.PlatformBackend = (*tuiBackend)(nil)
var _ tui.MarketBackend = (*tuiBackend)(nil)
var _ tui.SessionBackend = (*tuiBackend)(nil)
var _ tui.SettingsBackend = (*tuiBackend)(nil)
var _ tui.SkillBackend = (*tuiBackend)(nil)
var _ tui.MCPBackend = (*tuiBackend)(nil)

func newTUIBackend(o REPLOptions) *tuiBackend {
	b := &tuiBackend{color: o.Term.Color()}
	// No REPL command may enter raw mode or read the program's stdin.
	o.Term, o.In, o.Out, o.ErrOut = nil, nil, &b.out, &b.out
	b.r = NewREPL(o)
	b.r.term.SetDisplay("/density", firstNonEmpty(o.Config.Density, "rich"))
	if o.Config.Theme == "edge" || o.Config.Theme == "sigil" {
		b.r.term.SetDisplay("/theme", o.Config.Theme)
	}
	return b
}
func (b *tuiBackend) close() { b.mu.Lock(); defer b.mu.Unlock(); b.r.daemon.Stop() }
func (b *tuiBackend) session() tui.Session {
	r := b.r
	v := r.view()
	density, theme := r.term.Display()
	r.mu.Lock()
	botID := r.activeBotID
	slug := r.activeBotSlug
	threadID := r.activeThreadID
	model := firstNonEmpty(r.activeBotModel, r.defaultModel)
	lang := r.cfg.Lang
	effort := firstNonEmpty(r.effort, r.cfg.Effort, "none")
	showThinking := r.cfg.ShowThinking
	username := r.username
	userRole := r.userRole
	activeRepo := r.activeRepo
	mode := r.executionMode
	r.mu.Unlock()
	return tui.Session{
		BotID:        botID,
		Slug:         slug,
		ThreadID:     threadID,
		Model:        model,
		Theme:        theme,
		Density:      density,
		Lang:         lang,
		Effort:       effort,
		ShowThinking: showThinking,
		Username:     username,
		UserRole:     userRole,
		ActiveRepo:   activeRepo,
		Version:      Version,
		Workspace:    tui.WorkspaceSummary{Mode: mode, ThreadID: threadID, Local: v.LocalWorkspace, Cloud: v.CloudWorkspace},
	}
}
func (b *tuiBackend) Session() tui.Session { b.mu.Lock(); defer b.mu.Unlock(); return b.session() }
func (b *tuiBackend) InitialState(ctx context.Context) (tui.InitSnapshot, error) {
	r := b.r
	s := tui.InitSnapshot{Commands: r.slashCommands(), Color: b.color, AutoApprove: r.autoApprove}
	if me, err := r.client.AuthMe(ctx); err == nil && me != nil {
		r.username = cmp.Or(me.Username, me.UserID)
		r.userRole = me.Role
	}
	if wid := r.activeWorkspaceID(); wid != "" {
		if repos, err := r.client.ListWorkspaceRepos(ctx, wid); err == nil && len(repos) > 0 {
			for _, rp := range repos {
				if rp.IsActive {
					r.activeRepo = rp.Owner + "/" + rp.Name + "@" + rp.ActiveBranch
					break
				}
			}
			if r.activeRepo == "" {
				r.activeRepo = repos[0].Owner + "/" + repos[0].Name + "@" + repos[0].ActiveBranch
			}
		}
	}
	caps, err := r.client.GetCapabilities(ctx)
	if err != nil {
		return s, err
	}
	s.Capabilities = caps.Features
	r.defaultModel = firstNonEmpty(r.defaultModel, caps.Routing["default_model"], "gateway-managed")
	if s.Bots, err = b.ListBots(ctx); err != nil {
		return s, err
	}
	for _, bot := range s.Bots {
		if bot.ID == r.activeBotID && bot.Model != "" {
			r.mu.Lock()
			r.activeBotModel = bot.Model
			r.mu.Unlock()
			break
		}
	}
	s.Session = b.Session()
	if s.Inbox, err = b.ListInbox(ctx); err != nil {
		return s, err
	}
	s.History, err = b.LoadThreadHistory(ctx, s.ThreadID, 100)
	return s, err
}
func (b *tuiBackend) ListBots(ctx context.Context) ([]tui.BotItem, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	bots, err := b.r.roster(ctx)
	var items []tui.BotItem
	for _, bot := range bots {
		if !bot.Hidden || bot.IsPrimary || bot.BotID == b.r.activeBotID {
			st := "IDLE"
			summary := ""
			if len(bot.ProgressJSON) > 0 {
				var prog struct {
					Status  string `json:"status"`
					Summary string `json:"summary"`
				}
				if json.Unmarshal(bot.ProgressJSON, &prog) == nil {
					if strings.TrimSpace(prog.Status) != "" {
						st = strings.TrimSpace(prog.Status)
					}
					summary = strings.TrimSpace(prog.Summary)
				}
			}
			model, instr := "", ""
			if len(bot.ProfileJSON) > 0 {
				var prof struct {
					Model        string `json:"model"`
					Instructions string `json:"instructions"`
					RolePrompt   string `json:"role_prompt"`
				}
				if json.Unmarshal(bot.ProfileJSON, &prof) == nil {
					model = strings.TrimSpace(prof.Model)
					instr = firstNonEmpty(strings.TrimSpace(prof.Instructions), strings.TrimSpace(prof.RolePrompt))
				}
			}
			if model == "" {
				model = b.r.defaultModel
			}
			tid := firstNonEmpty(bot.ThreadID, bot.MainThreadID)
			items = append(items, tui.BotItem{
				ID:               bot.BotID,
				Slug:             bot.Slug,
				ThreadID:         tid,
				Status:           st,
				Model:            model,
				Instructions:     instr,
				ProgressSummary:  summary,
				ThreadPreview:    strings.TrimSpace(bot.ThreadPreview),
				IsPrimary:        bot.IsPrimary,
				ActiveSwarmCount: bot.ActiveSwarmCount,
			})
		}
	}
	return items, err
}

func (b *tuiBackend) CreateBot(ctx context.Context, slug, instructions string) (tui.BotItem, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	slug = strings.TrimPrefix(strings.TrimSpace(slug), "@")
	bot, err := b.r.client.CreateBot(ctx, b.r.sessionID, CreateBotReq{
		Slug:         slug,
		Instructions: strings.TrimSpace(instructions),
	})
	if err != nil {
		return tui.BotItem{}, err
	}
	tid := firstNonEmpty(bot.ThreadID, bot.MainThreadID)
	b.r.mu.Lock()
	b.r.activeBotID = bot.BotID
	b.r.activeBotSlug = bot.Slug
	b.r.activeBotModel = botProfileModel(bot.ProfileJSON)
	if tid != "" {
		b.r.activeThreadID = tid
	}
	b.r.activeTurnID = ""
	b.r.activeTurnRev = 0
	b.r.lastThreadSeq = 0
	b.r.autoApprove = false
	b.r.mu.Unlock()
	return tui.BotItem{
		ID:        bot.BotID,
		Slug:      bot.Slug,
		ThreadID:  tid,
		Status:    "IDLE",
		IsPrimary: bot.IsPrimary,
	}, nil
}
func (b *tuiBackend) ListInbox(ctx context.Context) ([]tui.InboxItem, error) {
	items, err := b.r.client.ListInbox(ctx, "OPEN")
	var out []tui.InboxItem
	for _, it := range items {
		out = append(out, tui.InboxItem{ItemID: it.ItemID, Kind: it.Kind, Title: it.Title, ThreadID: it.ThreadID, BotID: it.BotID, PayloadJSON: it.PayloadJSON, AutoAllowed: canAutoApprove(it)})
	}
	return out, err
}
func (b *tuiBackend) LoadThreadHistory(ctx context.Context, id string, limit int) ([]tui.HistoryEntry, error) {
	msgs, err := b.r.client.GetThreadHistory(ctx, id, 0, limit)
	if isNotFoundErr(err) {
		return nil, nil
	}
	var out []tui.HistoryEntry
	for _, m := range msgs {
		out = append(out, tui.HistoryEntry{Seq: m.Seq, Role: m.Role, Text: firstNonEmpty(m.Text, m.Content)})
	}
	return out, err
}
func (b *tuiBackend) StartPlane1(ctx context.Context, send func(tui.FeedMsg)) {
	err := b.r.client.StreamUserEventsFromTail(ctx, func(e SessionFeedEvent) error {
		send(tui.FeedMsg{Kind: e.Kind, ThreadID: e.ThreadID, Payload: e.Payload})
		return ctx.Err()
	})
	if err != nil && ctx.Err() == nil {
		send(tui.FeedMsg{Err: err})
	}
}
func (b *tuiBackend) StartThreadStream(ctx context.Context, id string, cursor int64, send func(tui.ThreadMsg)) {
	c := b.r.client
	err := c.StreamThreadEvents(ctx, id, cursor, func(f ThreadSSEFrame) error {
		m := tui.ThreadMsg{ThreadID: id}
		switch {
		case f.Resync != nil:
			snap, err := c.GetThreadSnapshot(ctx, id)
			if err != nil {
				return err
			}
			f.Resync.Snapshot = snap
			b.r.mu.Lock()
			if b.r.activeThreadID == id {
				b.r.activeTurnID = snap.TurnID
				b.r.activeTurnRev = snap.Revision
				b.r.lastThreadSeq = snap.LastSeq
			}
			b.r.mu.Unlock()
			m.Kind, m.Seq, m.TurnID, m.Text = "resync", snap.LastSeq, snap.TurnID, snap.Status
			m.History, err = b.LoadThreadHistory(ctx, id, 100)
			if err != nil {
				return err
			}
		case f.Delta != nil:
			d := f.Delta
			m.Kind, m.TurnID, m.StepID, m.Text, m.Payload = d.Kind, d.TurnID, d.StepID, d.Text, d.Payload
			if d.Kind == "turn.usage" {
				u := d.UsageSnapshot
				m.Usage = &u
			}
		case f.Durable != nil:
			d := f.Durable
			b.r.mu.Lock()
			if b.r.activeThreadID == id {
				if d.Seq > b.r.lastThreadSeq {
					b.r.lastThreadSeq = d.Seq
				}
				if d.Revision > 0 {
					b.r.activeTurnRev = d.Revision
				}
				switch d.Kind {
				case "turn.started", "turn.running", "turn.waiting", "turn.paused":
					if d.TurnID != "" {
						b.r.activeTurnID = d.TurnID
					}
				case "turn.succeeded", "turn.completed", "turn.done", "turn.failed", "turn_failed", "turn.cancelled", "turn.canceled":
					if b.r.activeTurnID == "" || d.TurnID == "" || b.r.activeTurnID == d.TurnID {
						b.r.activeTurnID = ""
					}
				}
			}
			b.r.mu.Unlock()
			m.Kind, m.TurnID, m.StepID, m.Seq, m.Payload, m.Usage = d.Kind, d.TurnID, d.StepID, d.Seq, d.Payload, d.Usage
		default:
			return nil
		}
		send(m)
		return ctx.Err()
	})
	if err != nil && ctx.Err() == nil {
		send(tui.ThreadMsg{ThreadID: id, Err: err})
	}
}
func (b *tuiBackend) SubmitTurn(ctx context.Context, id, input, mode string) (tui.TurnStarted, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	r := b.r
	res, err := r.client.SubmitTurn(ctx, id, SubmitTurnReq{
		Input:                 input,
		ExecutionHint:         mode,
		TargetWorkspaceID:     turnTarget(mode, r.localWorkspaceID, r.cloudWorkspaceID),
		Options:               turnOptionsForModel(r.modelOverride),
		AttachmentArtifactIDs: r.attachments,
	})
	if err != nil {
		return tui.TurnStarted{}, err
	}
	r.attachments = nil
	r.mu.Lock()
	if r.activeThreadID == id || r.activeThreadID == "" {
		r.activeTurnID = res.TurnID
		if res.Revision > 0 {
			r.activeTurnRev = res.Revision
		}
	}
	r.mu.Unlock()
	return tui.TurnStarted{TurnID: res.TurnID, Cursor: res.Cursor}, nil
}
func (b *tuiBackend) SteerTurn(ctx context.Context, id, turn, text string) error {
	_, err := b.r.client.ControlTurn(ctx, id, turn, ControlTurnReq{Kind: "STEER", Text: text})
	return err
}
func (b *tuiBackend) CancelTurn(ctx context.Context, id, turn string) error {
	_, err := b.r.client.ControlTurn(ctx, id, turn, ControlTurnReq{Kind: "CANCEL"})
	return err
}
func (b *tuiBackend) ResolveInbox(ctx context.Context, id, decision, comment, sha string) error {
	req := ResolveInboxReq{Decision: decision, Comment: comment, ConfigSHA256: sha}
	if decision == "ANSWER" {
		req = ResolveInboxReq{Answer: comment}
	}
	_, err := b.r.client.ResolveInbox(ctx, id, req)
	return err
}

func (b *tuiBackend) ReconcileStep(ctx context.Context, threadID, stepID, decision, reason string) error {
	_, err := b.r.client.ReconcileStep(ctx, threadID, stepID, UserReconcileStepReq{
		RequestID: NewUUIDv7(),
		Decision:  decision,
		Reason:    reason,
	})
	return err
}
func (b *tuiBackend) ListModels(ctx context.Context) ([]tui.PickerOption, error) {
	models, err := b.r.client.ListModels(ctx)
	var opts []tui.PickerOption
	for _, m := range models {
		star := "  "
		if m.IsDefault {
			star = "★ "
		}
		prov := cmp.Or(m.ProviderName, m.Provider, "openai")
		scope := cmp.Or(m.Scope, m.Source, "env")
		cw := ""
		if m.ContextWindow > 0 {
			cw = fmt.Sprintf(" · %dk", m.ContextWindow/1000)
		}
		label := fmt.Sprintf("%s%-28s  [%s · %s%s]", star, m.ID, prov, scope, cw)
		opts = append(opts, tui.PickerOption{Label: label, Value: m.ID})
	}
	return opts, err
}

func (b *tuiBackend) ListProviderPresets(ctx context.Context) ([]tui.ProviderPresetOption, error) {
	presets, err := b.r.client.ListProviderPresets(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]tui.ProviderPresetOption, 0, len(presets))
	for _, p := range presets {
		out = append(out, tui.ProviderPresetOption{
			ID:            p.ID,
			Name:          p.Name,
			BaseURL:       p.BaseURL,
			APIType:       p.APIType,
			RequiresKey:   p.RequiresKey,
			Description:   p.Description,
			DefaultModels: p.DefaultModels,
		})
	}
	return out, nil
}

func (b *tuiBackend) ProbeProvider(ctx context.Context, baseURL, apiKey, apiType, testModel string) (tui.ProviderProbeResult, error) {
	pr, err := b.r.client.ProbeProvider(ctx, baseURL, apiKey, apiType, testModel)
	if err != nil {
		return tui.ProviderProbeResult{}, err
	}
	return tui.ProviderProbeResult{
		OK:               pr.OK,
		Method:           pr.Method,
		LatencyMs:        pr.LatencyMs,
		DiscoveredModels: pr.DiscoveredModels,
		Note:             pr.Note,
		Error:            pr.Error,
	}, nil
}

func (b *tuiBackend) UpsertProvider(ctx context.Context, req tui.ConnectProviderReq) ([]string, error) {
	_, saved, err := b.r.client.UpsertProvider(ctx, UpsertProviderReq{
		Name:            req.Name,
		Slug:            req.Slug,
		Preset:          req.Preset,
		Scope:           req.Scope,
		BaseURL:         req.BaseURL,
		APIType:         req.APIType,
		APIKey:          req.APIKey,
		ModelIDs:        req.ModelIDs,
		SetDefaultModel: req.SetDefaultModel,
		ContextWindow:   req.ContextWindow,
	})
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(saved))
	for _, m := range saved {
		ids = append(ids, m.ID)
	}
	if len(ids) > 0 {
		b.mu.Lock()
		b.r.defaultModel = ids[0]
		b.mu.Unlock()
	}
	return ids, nil
}

func (b *tuiBackend) SetDefaultModel(ctx context.Context, modelID string) error {
	if err := b.r.client.SetDefaultModel(ctx, modelID); err != nil {
		return err
	}
	b.mu.Lock()
	b.r.defaultModel = modelID
	b.mu.Unlock()
	return nil
}

func (b *tuiBackend) DeleteModel(ctx context.Context, modelID string) error {
	return b.r.client.DeleteModel(ctx, modelID)
}

func (b *tuiBackend) ListMarketPresets(ctx context.Context) ([]tui.MarketPresetItem, error) {
	presets, err := b.r.client.ListMarketPresets(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]tui.MarketPresetItem, 0, len(presets))
	for _, p := range presets {
		out = append(out, tui.MarketPresetItem{
			ID:               p.ID,
			Name:             p.Name,
			DisplayName:      p.DisplayName,
			Kind:             p.Kind,
			Description:      p.Description,
			SourceRef:        p.SourceRef,
			Installed:        p.Installed,
			InstalledVersion: p.InstalledVersion,
			SkillCount:       p.SkillCount,
			SyncStatus:       p.SyncStatus,
		})
	}
	return out, nil
}

func (b *tuiBackend) ListMarketPackages(ctx context.Context) ([]tui.MarketPackageItem, error) {
	pkgs, err := b.r.client.ListMarketPackages(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]tui.MarketPackageItem, 0, len(pkgs))
	for _, pkg := range pkgs {
		syncSt := ""
		for _, ws := range pkg.WorkspaceSyncs {
			if syncSt == "" || ws.Status == "SYNCED" || (syncSt != "SYNCED" && ws.Status == "SYNCING") {
				syncSt = ws.Status
			}
		}
		out = append(out, tui.MarketPackageItem{
			PackageID:   pkg.PackageID,
			Kind:        pkg.Kind,
			Scope:       pkg.Scope,
			DisplayName: pkg.DisplayName,
			SourceRef:   pkg.SourceRef,
			Version:     pkg.Version,
			SkillCount:  pkg.SkillCount,
			SyncStatus:  syncSt,
		})
	}
	return out, nil
}

func (b *tuiBackend) InstallMarketPackage(ctx context.Context, opt tui.MarketInstallOption) (tui.MarketPackageItem, int, error) {
	resp, err := b.r.client.InstallMarketPackage(ctx, MarketInstallReq{
		RequestID:      NewUUIDv7(),
		PresetID:       opt.PresetID,
		GitHubRef:      opt.GitHubRef,
		SourceURL:      opt.SourceURL,
		MCPURL:         opt.MCPURL,
		MCPName:        opt.MCPName,
		MCPTransport:   opt.MCPTransport,
		MCPServersJSON: opt.MCPServersJSON,
		AuthToken:      opt.AuthToken,
		Scope:          opt.Scope,
	})
	if err != nil {
		return tui.MarketPackageItem{}, 0, err
	}
	syncSt := ""
	for _, ws := range resp.WorkspaceSyncs {
		if syncSt == "" || ws.Status == "SYNCED" {
			syncSt = ws.Status
		}
	}
	return tui.MarketPackageItem{
		PackageID:   resp.Package.PackageID,
		Kind:        resp.Package.Kind,
		Scope:       resp.Package.Scope,
		DisplayName: resp.Package.DisplayName,
		SourceRef:   resp.Package.SourceRef,
		Version:     resp.Package.Version,
		SkillCount:  resp.SkillsCount,
		SyncStatus:  syncSt,
	}, resp.SkillsCount, nil
}

func (b *tuiBackend) RemoveMarketPackage(ctx context.Context, pkgID string) error {
	return b.r.client.RemoveMarketPackage(ctx, pkgID)
}
func (b *tuiBackend) SwitchModel(ctx context.Context, id, model string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, err := b.r.client.PatchBot(ctx, id, PatchBotReq{Model: model})
	if err == nil {
		b.r.mu.Lock()
		if id == b.r.activeBotID {
			b.r.activeBotModel = model
			b.r.modelOverride = ""
		}
		b.r.mu.Unlock()
	}
	return err
}

func (b *tuiBackend) CreateNewSession(ctx context.Context) (tui.Session, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.out.Reset()
	if err := b.r.createNewSession(ctx); err != nil {
		return tui.Session{}, err
	}
	return b.session(), nil
}

func (b *tuiBackend) ListSessions(ctx context.Context) ([]tui.SessionItem, error) {
	sessions, err := b.r.client.ListSessions(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]tui.SessionItem, 0, len(sessions))
	for _, s := range sessions {
		ts := ""
		if !s.CreatedAt.IsZero() {
			ts = s.CreatedAt.Local().Format("2006-01-02 15:04")
		}
		out = append(out, tui.SessionItem{
			SessionID:          s.SessionID,
			Status:             s.Status,
			DefaultWorkspaceID: s.DefaultWorkspaceID,
			CloudWorkspaceID:   s.CloudWorkspaceID,
			CreatedAt:          ts,
			Preview:            s.Preview,
		})
	}
	return out, nil
}

func (b *tuiBackend) ResumeSession(ctx context.Context, sessionID string) (tui.Session, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.out.Reset()
	if err := b.r.resumeSession(ctx, sessionID); err != nil {
		return tui.Session{}, err
	}
	return b.session(), nil
}

func (b *tuiBackend) SaveSettings(ctx context.Context, upd tui.SettingsUpdate) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	r := b.r
	if upd.Theme == "edge" || upd.Theme == "sigil" {
		r.term.SetDisplay("/theme", upd.Theme)
		r.cfg.Theme = upd.Theme
	}
	if upd.Density == "rich" || upd.Density == "compact" || upd.Density == "plain" {
		r.term.SetDisplay("/density", upd.Density)
		r.cfg.Density = upd.Density
	}
	if upd.Lang != "" {
		r.cfg.Lang = i18n.NormalizeLang(upd.Lang)
	}
	r.cfg.ShowThinking = upd.ShowThinking
	if upd.Effort != "" {
		if r.client != nil && r.activeBotID != "" && upd.Effort != r.effort {
			if _, err := r.client.PatchBot(ctx, r.activeBotID, PatchBotReq{ReasoningEffort: upd.Effort}); err != nil {
				return err
			}
		}
		r.mu.Lock()
		r.effort = upd.Effort
		r.cfg.Effort = upd.Effort
		r.mu.Unlock()
	}
	r.sp = ui.NewStreamPrinter(r.term, r.cfg.Lang, r.cfg.ShowThinking)
	return r.persistPreferences(func(disk *Config) {
		if upd.Theme != "" {
			disk.Theme = upd.Theme
		}
		if upd.Density != "" {
			disk.Density = upd.Density
		}
		if upd.Lang != "" {
			disk.Lang = i18n.NormalizeLang(upd.Lang)
		}
		disk.ShowThinking = upd.ShowThinking
		if upd.Effort != "" {
			disk.Effort = upd.Effort
		}
	})
}

func (b *tuiBackend) ListSkills(ctx context.Context, botID string) ([]tui.SkillItem, error) {
	cloudSkills, err := b.r.client.ListSkillsForBot(ctx, botID)
	if err != nil {
		return nil, err
	}
	b.r.mu.Lock()
	localRoot := b.r.localRootDir
	b.r.mu.Unlock()

	var out []tui.SkillItem
	cloudByKey := map[string]bool{}
	for _, s := range cloudSkills {
		mode := strings.ToUpper(strings.TrimSpace(firstNonEmpty(s.BindMode, s.Mode)))
		if mode == "" && s.Enabled {
			mode = "ATTACHED"
		}
		slug := firstNonEmpty(s.Slug, normalizeSkillSlug(s.Name))
		if slug != "" {
			cloudByKey[strings.ToLower(slug)] = true
		}
		if s.Name != "" {
			cloudByKey[strings.ToLower(strings.TrimSpace(s.Name))] = true
		}
		out = append(out, tui.SkillItem{
			SkillID:     firstNonEmpty(s.SkillID, slug, s.Name),
			Name:        s.Name,
			Slug:        slug,
			Description: firstNonEmpty(s.Description, s.Summary),
			Version:     s.Version,
			BindMode:    mode,
			IsLocal:     false,
		})
	}
	for _, ls := range DiscoverLocalSkills(localRoot) {
		if cloudByKey[strings.ToLower(ls.Slug)] || cloudByKey[strings.ToLower(ls.Name)] {
			continue
		}
		out = append(out, tui.SkillItem{
			Name:        ls.Name,
			Slug:        ls.Slug,
			Description: ls.Description,
			IsLocal:     true,
			LocalPath:   ls.Path,
			LocalSource: ls.SourceDir,
			BodyMD:      ls.BodyMD,
		})
	}
	return out, nil
}

func (b *tuiBackend) CreateSkill(ctx context.Context, name, description, bodyMD string) (tui.SkillItem, error) {
	resp, err := b.r.client.CreateSkillV2(ctx, CreateSkillV2Req{
		Name:          name,
		Slug:          normalizeSkillSlug(name),
		Description:   description,
		BodyMD:        bodyMD,
		DefaultGlobal: true,
		Source:        "USER",
	})
	if err != nil {
		return tui.SkillItem{}, err
	}
	return tui.SkillItem{
		SkillID:     resp.SkillID,
		Name:        name,
		Slug:        firstNonEmpty(resp.Slug, normalizeSkillSlug(name)),
		Description: description,
		BindMode:    "ATTACHED",
	}, nil
}

func (b *tuiBackend) BindBotSkill(ctx context.Context, botID, skillID, mode string) error {
	return b.r.client.BindBotSkill(ctx, botID, skillID, mode)
}

func (b *tuiBackend) InstallSkillURL(ctx context.Context, rawURL string) (string, error) {
	rawURL = strings.TrimSpace(rawURL)
	req := MarketInstallReq{RequestID: NewUUIDv7()}
	if strings.HasPrefix(strings.ToLower(rawURL), "http://") || strings.HasPrefix(strings.ToLower(rawURL), "https://") {
		req.SourceURL = rawURL
	} else if strings.HasPrefix(strings.ToLower(rawURL), "github:") || strings.Contains(rawURL, "/") {
		if !strings.HasPrefix(strings.ToLower(rawURL), "github:") {
			rawURL = "github:" + rawURL
		}
		req.GitHubRef = rawURL
	} else {
		req.SourceURL = rawURL
	}
	resp, err := b.r.client.InstallMarketPackage(ctx, req)
	if err != nil {
		return "", err
	}
	label := firstNonEmpty(resp.Package.DisplayName, resp.Package.PackageID, rawURL)
	return fmt.Sprintf("%s (%d skill(s))", label, resp.SkillsCount), nil
}

func (b *tuiBackend) AddLocalSkillFile(ctx context.Context, path string) (tui.SkillItem, error) {
	ls, err := ParseLocalSkillFile(strings.TrimSpace(path), "")
	if err != nil {
		return tui.SkillItem{}, err
	}
	return b.CreateSkill(ctx, ls.Name, ls.Description, ls.BodyMD)
}

func (b *tuiBackend) SyncLocalSkills(ctx context.Context) (int, error) {
	b.r.mu.Lock()
	localRoot := b.r.localRootDir
	b.r.mu.Unlock()
	locals := DiscoverLocalSkills(localRoot)
	synced := 0
	for _, ls := range locals {
		if _, err := b.CreateSkill(ctx, ls.Name, ls.Description, ls.BodyMD); err != nil {
			return synced, fmt.Errorf("sync %s: %w", ls.Name, err)
		}
		synced++
	}
	return synced, nil
}

func (b *tuiBackend) ListMCPServers(ctx context.Context) ([]tui.MCPServerItem, error) {
	servers, err := b.r.client.ListMCPServers(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]tui.MCPServerItem, 0, len(servers))
	for _, s := range servers {
		st := "enabled"
		if !s.Enabled {
			st = "disabled"
		}
		out = append(out, tui.MCPServerItem{
			ServerID:           firstNonEmpty(s.ServerID, s.Name),
			Name:               s.Name,
			Transport:          s.Transport,
			EndpointURL:        s.EndpointURL,
			Placement:          s.Placement,
			EffectivePlacement: s.EffectivePlacement,
			Enabled:            s.Enabled,
			Status:             st,
		})
	}
	return out, nil
}

func (b *tuiBackend) InstallMCPURL(ctx context.Context, rawURL, name string, useSourceURL bool) (string, error) {
	req := MarketInstallReq{
		RequestID: NewUUIDv7(),
		MCPName:   strings.TrimSpace(name),
	}
	if useSourceURL {
		req.SourceURL = strings.TrimSpace(rawURL)
	} else {
		req.MCPURL = strings.TrimSpace(rawURL)
	}
	resp, err := b.r.client.InstallMarketPackage(ctx, req)
	if err != nil {
		return "", err
	}
	return firstNonEmpty(resp.Package.DisplayName, name, resp.Package.PackageID, rawURL), nil
}

func (b *tuiBackend) DeleteMCPServer(ctx context.Context, serverID string) error {
	return b.r.client.DeleteMCPServer(ctx, serverID)
}

func (b *tuiBackend) SwitchWorkspaceMode(ctx context.Context, mode string) (tui.WorkspaceSummary, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.out.Reset()
	err := b.r.workspaceCommand(ctx, strings.ReplaceAll(mode, "_", "-"))
	return b.session().Workspace, err
}
func (b *tuiBackend) RunSlashFallback(ctx context.Context, line string) (string, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.out.Reset()
	r := b.r
	if f := strings.Fields(line); len(f) > 0 && strings.EqualFold(f[0], "/review") {
		prompt := reviewPrompt(f[1:])
		r.mu.Lock()
		tid := r.activeThreadID
		mode := r.executionMode
		r.mu.Unlock()
		res, err := r.client.SubmitTurn(ctx, tid, SubmitTurnReq{
			Input:                 prompt,
			ExecutionHint:         mode,
			TargetWorkspaceID:     turnTarget(mode, r.localWorkspaceID, r.cloudWorkspaceID),
			Options:               turnOptionsForModel(r.modelOverride),
			AttachmentArtifactIDs: r.attachments,
		})
		if err != nil {
			return "", false, err
		}
		r.attachments = nil
		r.mu.Lock()
		r.activeTurnID = res.TurnID
		if res.Revision > 0 {
			r.activeTurnRev = res.Revision
		}
		r.mu.Unlock()
		return "Review started: " + res.TurnID, false, nil
	}
	quit, err := r.HandleSlashCommand(ctx, line)
	return b.out.String(), quit, err
}
