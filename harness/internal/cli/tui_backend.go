package cli

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/king-ly01/lyon-harness/internal/tui"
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

func newTUIBackend(o REPLOptions) *tuiBackend {
	b := &tuiBackend{color: o.Term.Color()}
	// No REPL command may enter raw mode or read the program's stdin.
	o.Term, o.In, o.Out, o.ErrOut = nil, nil, &b.out, &b.out
	b.r = NewREPL(o)
	b.r.term.SetDisplay("/density", "rich")
	return b
}
func (b *tuiBackend) close() { b.mu.Lock(); defer b.mu.Unlock(); b.r.daemon.Stop() }
func (b *tuiBackend) session() tui.Session {
	r := b.r
	v := r.view()
	density, theme := r.term.Display()
	return tui.Session{
		BotID:      r.activeBotID,
		Slug:       r.activeBotSlug,
		ThreadID:   r.activeThreadID,
		Model:      r.defaultModel,
		Theme:      theme,
		Density:    density,
		Lang:       r.cfg.Lang,
		Username:   r.username,
		UserRole:   r.userRole,
		ActiveRepo: r.activeRepo,
		Version:    Version,
		Workspace:  tui.WorkspaceSummary{Mode: r.executionMode, ThreadID: r.activeThreadID, Local: v.LocalWorkspace, Cloud: v.CloudWorkspace},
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
	s.Session = b.Session()
	if s.Bots, err = b.ListBots(ctx); err != nil {
		return s, err
	}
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
	b.r.activeBotID = bot.BotID
	b.r.activeBotSlug = bot.Slug
	if tid != "" {
		b.r.activeThreadID = tid
	}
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
		RequestID:    NewUUIDv7(),
		PresetID:     opt.PresetID,
		GitHubRef:    opt.GitHubRef,
		MCPURL:       opt.MCPURL,
		MCPName:      opt.MCPName,
		MCPTransport: opt.MCPTransport,
		AuthToken:    opt.AuthToken,
		Scope:        opt.Scope,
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
		b.r.defaultModel = model
		b.r.modelOverride = ""
	}
	return err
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
		res, err := r.client.SubmitTurn(ctx, r.activeThreadID, SubmitTurnReq{
			Input:                 prompt,
			ExecutionHint:         r.executionMode,
			TargetWorkspaceID:     turnTarget(r.executionMode, r.localWorkspaceID, r.cloudWorkspaceID),
			Options:               turnOptionsForModel(r.modelOverride),
			AttachmentArtifactIDs: r.attachments,
		})
		if err != nil {
			return "", false, err
		}
		r.attachments = nil
		return "Review started: " + res.TurnID, false, nil
	}
	quit, err := r.HandleSlashCommand(ctx, line)
	return b.out.String(), quit, err
}
