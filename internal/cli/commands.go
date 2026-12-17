package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/king-ly01/lyonex/internal/config"
	"github.com/king-ly01/lyonex/internal/i18n"
	"github.com/king-ly01/lyonex/internal/model"
	"github.com/king-ly01/lyonex/internal/permissions"
	"github.com/king-ly01/lyonex/internal/sandbox"
	"github.com/king-ly01/lyonex/internal/store"
	"github.com/king-ly01/lyonex/internal/tools"
	"github.com/king-ly01/lyonex/internal/ui"
)

func (a *app) slashCommands() []ui.SlashCommand {
	return []ui.SlashCommand{
		{Name: "/help", Aliases: []string{"/?"}, Description: i18n.T(a.lang, "cmd_help")},
		{Name: "/connect", Description: i18n.T(a.lang, "cmd_connect")},
		{Name: "/models", Aliases: []string{"/model"}, Description: i18n.T(a.lang, "cmd_models")},
		{Name: "/permissions", Aliases: []string{"/perm"}, Description: i18n.T(a.lang, "cmd_permissions")},
		{Name: "/trust", Description: i18n.T(a.lang, "cmd_trust")},
		{Name: "/language", Aliases: []string{"/lang"}, Description: i18n.T(a.lang, "cmd_language")},
		{Name: "/mode", Description: i18n.T(a.lang, "cmd_mode")},
		{Name: "/new", Description: i18n.T(a.lang, "cmd_new")},
		{Name: "/sessions", Description: i18n.T(a.lang, "cmd_sessions")},
		{Name: "/resume", Description: i18n.T(a.lang, "cmd_resume")},
		{Name: "/compact", Description: i18n.T(a.lang, "cmd_compact")},
		{Name: "/diff", Description: i18n.T(a.lang, "cmd_diff")},
		{Name: "/cd", Description: i18n.T(a.lang, "cmd_cd")},
		{Name: "/tasks", Description: i18n.T(a.lang, "cmd_tasks")},
		{Name: "/skills", Description: i18n.T(a.lang, "skills_title")},
		{Name: "/hooks", Description: i18n.T(a.lang, "cmd_hooks")},
		{Name: "/agents", Description: i18n.T(a.lang, "cmd_agents")},
		{Name: "/mcps", Aliases: []string{"/mcp"}, Description: i18n.T(a.lang, "cmd_mcps")},
		{Name: "/swarm", Description: i18n.T(a.lang, "cmd_swarm")},
		{Name: "/plugins", Description: i18n.T(a.lang, "cmd_plugins")},
		{Name: "/memory", Description: i18n.T(a.lang, "cmd_memory")},
		{Name: "/remember", Description: i18n.T(a.lang, "cmd_remember")},
		{Name: "/forget", Description: i18n.T(a.lang, "cmd_forget")},
		{Name: "/undo", Description: i18n.T(a.lang, "cmd_undo")},
		{Name: "/redo", Description: i18n.T(a.lang, "cmd_redo")},
		{Name: "/fork", Description: i18n.T(a.lang, "cmd_fork")},
		{Name: "/pin", Description: i18n.T(a.lang, "cmd_pin")},
		{Name: "/unpin", Description: i18n.T(a.lang, "cmd_unpin")},
		{Name: "/export", Description: i18n.T(a.lang, "cmd_export")},
		{Name: "/worktrees", Description: i18n.T(a.lang, "cmd_worktrees")},
		{Name: "/update", Description: i18n.T(a.lang, "cmd_update")},
		{Name: "/clear", Description: i18n.T(a.lang, "cmd_clear")},
		{Name: "/status", Description: i18n.T(a.lang, "cmd_status")},
		{Name: "/exit", Aliases: []string{"/quit", "/q"}, Description: i18n.T(a.lang, "cmd_exit")},
	}
}

func normalizeCommandName(token string) string {
	cmd := strings.ToLower(strings.TrimSpace(token))
	switch cmd {
	case "/worktree":
		return "/worktrees"
	case "/mcp":
		return "/mcps"
	case "/?":
		return "/help"
	case "/model":
		return "/models"
	case "/perm":
		return "/permissions"
	case "/lang":
		return "/language"
	case "/quit", "/q":
		return "/exit"
	default:
		return cmd
	}
}

func (a *app) handleSlashCommand(line string) bool {
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return false
	}
	cmd := normalizeCommandName(fields[0])
	arg := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), fields[0]))

	var err error
	switch cmd {
	case "/help":
		a.cmdHelp()
	case "/connect":
		a.cmdConnect()
	case "/models":
		a.cmdModels(arg)
	case "/permissions":
		a.cmdPermissions()
	case "/trust":
		a.cmdTrust(arg)
	case "/language":
		a.cmdLanguage(arg)
	case "/mode":
		a.cmdMode(arg)
	case "/new":
		a.cmdNew()
	case "/sessions":
		a.cmdSessions()
	case "/resume":
		a.cmdResume(arg)
	case "/compact":
		return a.cmdCompact()
	case "/diff":
		a.cmdDiff()
	case "/cd":
		a.cmdCD(arg)
	case "/tasks":
		a.cmdTasks(arg)
	case "/skills":
		a.cmdSkills()
	case "/hooks":
		err = a.cmdHooks(arg)
	case "/agents":
		err = a.cmdAgents()
	case "/mcps":
		err = a.cmdMCPs(arg)
	case "/swarm":
		err = a.cmdSwarm(arg)
	case "/plugins":
		err = a.cmdPlugins(arg)
	case "/memory", "/remember", "/forget":
		err = a.cmdMemory(cmd, arg)
	case "/undo":
		err = a.cmdHistory(false)
	case "/redo":
		err = a.cmdHistory(true)
	case "/fork":
		err = a.cmdFork(arg)
	case "/pin":
		err = a.cmdPin(arg, false)
	case "/unpin":
		err = a.cmdPin(arg, true)
	case "/export":
		err = a.cmdExport(arg)
	case "/worktrees":
		err = a.cmdWorktrees(arg)
	case "/update":
		err = a.cmdUpdate(arg)
	case "/clear":
		a.cmdClear()
	case "/status":
		a.cmdStatus()
	case "/exit":
		fmt.Fprintln(a.stdout, i18n.T(a.lang, "goodbye"))
		return true
	default:
		fmt.Fprintf(a.stdout, "Unknown command: %s. Use /help for available commands.\n", fields[0])
	}
	if err != nil {
		fmt.Fprintf(a.stdout, "%s: %v\n", cmd, err)
	}
	return false
}

func (a *app) cmdHelp() {
	fmt.Fprintln(a.stdout, i18n.T(a.lang, "help_title"))
	for _, cmd := range a.slashCommands() {
		names := cmd.Name
		if len(cmd.Aliases) > 0 {
			names += " (" + strings.Join(cmd.Aliases, ", ") + ")"
		}
		fmt.Fprintf(a.stdout, "  %-30s %s\n", names, cmd.Description)
	}
}

func (a *app) cmdLanguage(arg string) {
	if strings.TrimSpace(arg) != "" {
		a.setLanguage(i18n.NormalizeLang(arg))
		return
	}
	langs := i18n.AllLanguages()
	items := make([]ui.SelectItem, 0, len(langs))
	for _, l := range langs {
		items = append(items, ui.SelectItem{
			Label:       fmt.Sprintf("%s (%s)", l.NativeName, l.Code),
			Description: l.Name,
			Value:       l.Code,
			Selected:    l.Code == a.lang,
		})
	}
	_, item, canceled, err := a.term.SelectOne("Language", items, true)
	if err != nil {
		fmt.Fprintln(a.stdout, err.Error())
		return
	}
	if canceled {
		return
	}
	a.setLanguage(item.Value)
}

func (a *app) setLanguage(code string) {
	code = i18n.NormalizeLang(code)
	a.lang = code
	a.engine.Lang = code
	if c := a.engine.CurrentClient(); c != nil {
		c.Lang = code
	}
	if err := config.SaveLanguage(code); err != nil {
		fmt.Fprintf(a.stderr, "warning: save language: %v\n", err)
	}
	lookup := i18n.Lookup(code)
	fmt.Fprintln(a.stdout, i18n.T(code, "lang_switched", code, lookup.NativeName))
}

func (a *app) cmdMode(arg string) {
	if strings.TrimSpace(arg) != "" {
		mode := permissions.Mode(strings.ToLower(strings.TrimSpace(arg)))
		if mode != permissions.ModeAuto && mode != permissions.ModePlan {
			fmt.Fprintf(a.stdout, "Unknown mode: %s (use auto or plan)\n", arg)
			return
		}
		a.setMode(mode)
		return
	}
	current := a.perms.EffectiveMode()
	items := []ui.SelectItem{
		{Label: string(permissions.ModeAuto), Description: i18n.T(a.lang, "mode_auto_desc"), Value: string(permissions.ModeAuto), Selected: current == permissions.ModeAuto},
		{Label: string(permissions.ModePlan), Description: i18n.T(a.lang, "mode_plan_desc"), Value: string(permissions.ModePlan), Selected: current == permissions.ModePlan},
	}
	_, item, canceled, err := a.term.SelectOne(i18n.T(a.lang, "mode_title"), items, false)
	if err != nil {
		fmt.Fprintln(a.stdout, err.Error())
		return
	}
	if canceled {
		return
	}
	a.setMode(permissions.Mode(item.Value))
}

func (a *app) setMode(mode permissions.Mode) {
	a.perms.SetSessionMode(mode)
	fmt.Fprintln(a.stdout, i18n.T(a.lang, "mode_switched", string(mode)))
}

func (a *app) cmdPermissions() {
	scopes := []struct {
		label string
		scope permissions.Scope
	}{
		{label: "Project", scope: permissions.ScopeProject},
		{label: "Global", scope: permissions.ScopeGlobal},
		{label: "Session", scope: permissions.ScopeSession},
	}
	scopeItems := make([]ui.SelectItem, 0, len(scopes))
	for i, s := range scopes {
		scopeItems = append(scopeItems, ui.SelectItem{
			Label:    s.label,
			Value:    string(s.scope),
			Selected: i == 0,
		})
	}
	_, scopeItem, canceled, err := a.term.SelectOne(i18n.T(a.lang, "perm_scope_title"), scopeItems, false)
	if err != nil {
		fmt.Fprintln(a.stdout, err.Error())
		return
	}
	if canceled {
		return
	}
	scope := permissions.Scope(scopeItem.Value)

	capItems := make([]ui.SelectItem, 0, len(permissions.AllCapabilities))
	for _, cap := range permissions.AllCapabilities {
		capItems = append(capItems, ui.SelectItem{
			Label:       string(cap),
			Description: string(a.perms.EffectiveRule(cap)),
			Value:       string(cap),
		})
	}
	capItems = append(capItems, ui.SelectItem{Label: "sandbox", Value: "sandbox", Description: string(a.perms.EffectiveSandbox())})
	_, capItem, canceled, err := a.term.SelectOne(i18n.T(a.lang, "perm_cap_title", string(scope)), capItems, false)
	if err != nil {
		fmt.Fprintln(a.stdout, err.Error())
		return
	}
	if canceled {
		return
	}
	if capItem.Value == "sandbox" {
		var items []ui.SelectItem
		for _, mode := range []sandbox.Mode{sandbox.ModeWorkspaceWrite, sandbox.ModeReadOnly, sandbox.ModeOff} {
			items = append(items, ui.SelectItem{Label: string(mode), Value: string(mode), Selected: mode == a.perms.EffectiveSandbox()})
		}
		_, item, canceled, err := a.term.SelectOne("Sandbox", items, false)
		if err == nil && !canceled {
			err = a.perms.SetSandbox(scope, sandbox.Mode(item.Value))
		}
		if err != nil {
			fmt.Fprintln(a.stdout, err)
		} else if !canceled {
			fmt.Fprintln(a.stdout, i18n.T(a.lang, "perm_saved", string(scope), "sandbox", item.Value))
		}
		return
	}
	cap := permissions.Capability(capItem.Value)

	currentDecision := a.perms.EffectiveRule(cap)
	decisionItems := []ui.SelectItem{
		{Label: i18n.T(a.lang, "perm_allow"), Value: string(permissions.Allow), Selected: currentDecision == permissions.Allow},
		{Label: i18n.T(a.lang, "perm_ask"), Value: string(permissions.Ask), Selected: currentDecision == permissions.Ask},
		{Label: i18n.T(a.lang, "perm_deny"), Value: string(permissions.Deny), Selected: currentDecision == permissions.Deny},
	}
	_, decisionItem, canceled, err := a.term.SelectOne(i18n.T(a.lang, "perm_decision_title", string(cap), string(scope)), decisionItems, false)
	if err != nil {
		fmt.Fprintln(a.stdout, err.Error())
		return
	}
	if canceled {
		return
	}
	decision := permissions.Decision(decisionItem.Value)
	if err := a.perms.SetRule(scope, cap, decision); err != nil {
		fmt.Fprintf(a.stdout, "Failed to save permission: %v\n", err)
		return
	}
	fmt.Fprintln(a.stdout, i18n.T(a.lang, "perm_saved", string(scope), string(cap), string(decision)))
}

func (a *app) cmdTrust(arg string) {
	switch strings.ToLower(strings.TrimSpace(arg)) {
	case "allow", "yes", "trust", "on":
		a.applyTrust(true)
		return
	case "revoke", "deny", "untrust", "off", "remove":
		a.applyTrust(false)
		return
	case "":
	default:
		fmt.Fprint(a.stdout, "Usage: /trust [allow|revoke]\n")
		return
	}
	trusted := a.perms.IsTrusted()
	if trusted {
		fmt.Fprintln(a.stdout, i18n.T(a.lang, "trust_status_trusted", a.workspace))
	} else {
		fmt.Fprintln(a.stdout, i18n.T(a.lang, "trust_status_untrusted", a.workspace))
	}
	if a.term == nil || !a.term.TTY() {
		return
	}
	_, item, canceled, err := a.term.SelectOne(i18n.T(a.lang, "cmd_trust"), []ui.SelectItem{
		{Label: i18n.T(a.lang, "trust_action_allow"), Value: "allow", Selected: trusted},
		{Label: i18n.T(a.lang, "trust_action_revoke"), Value: "revoke", Selected: !trusted},
		{Label: "Done", Value: "__done__"},
	}, false)
	if err != nil {
		fmt.Fprintln(a.stdout, err.Error())
		return
	}
	if canceled || item.Value == "__done__" {
		return
	}
	a.applyTrust(item.Value == "allow")
}

func (a *app) applyTrust(allow bool) {
	apply, key := a.perms.RevokeCurrent, "trust_revoked"
	if allow {
		apply, key = a.perms.TrustCurrent, "trust_allowed"
	}
	if err := apply(); err != nil {
		fmt.Fprintln(a.stdout, strings.TrimSpace(err.Error()))
		return
	}
	fmt.Fprintln(a.stdout, i18n.T(a.lang, key, a.workspace))
}

func (a *app) cmdConnect() {
	presets := config.BuiltinProviders()
	providerItems := make([]ui.SelectItem, 0, len(presets))
	for _, p := range presets {
		providerItems = append(providerItems, ui.SelectItem{
			Label:       p.DisplayName,
			Description: p.ID + " · " + p.DefaultURL,
			Value:       p.ID,
			Selected:    strings.EqualFold(p.ID, a.profile.Provider),
		})
	}
	_, providerItem, canceled, err := a.term.SelectOne(i18n.T(a.lang, "connect_title"), providerItems, true)
	if err != nil {
		fmt.Fprintln(a.stdout, err.Error())
		return
	}
	if canceled {
		return
	}
	preset := presets[0]
	for _, p := range presets {
		if p.ID == providerItem.Value {
			preset = p
			break
		}
	}

	name, canceled, err := a.term.ReadLine(i18n.T(a.lang, "connect_profile_name")+": ", preset.ID, false)
	if err != nil {
		fmt.Fprintln(a.stdout, err.Error())
		return
	}
	if canceled {
		return
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = preset.ID
	}

	sameProvider := strings.EqualFold(a.profile.Provider, preset.ID)
	defaultBaseURL := preset.DefaultURL
	if sameProvider && strings.TrimSpace(a.profile.BaseURL) != "" {
		defaultBaseURL = a.profile.BaseURL
	}
	baseURL, canceled, err := a.term.ReadLine(i18n.T(a.lang, "connect_base_url")+": ", defaultBaseURL, false)
	if err != nil {
		fmt.Fprintln(a.stdout, err.Error())
		return
	}
	if canceled {
		return
	}
	baseURL = model.NormalizeBaseURL(baseURL)
	if baseURL == "" {
		baseURL = model.NormalizeBaseURL(defaultBaseURL)
	}

	defaultAPI := preset.DefaultAPI
	if defaultAPI == "" {
		defaultAPI = "chat"
	}
	if sameProvider && strings.TrimSpace(a.profile.API) != "" {
		defaultAPI = a.profile.API
	}
	apiType, canceled, err := a.term.ReadLine(i18n.T(a.lang, "connect_api_type")+": ", defaultAPI, false)
	if err != nil {
		fmt.Fprintln(a.stdout, err.Error())
		return
	}
	if canceled {
		return
	}
	apiType = strings.ToLower(strings.TrimSpace(apiType))
	if apiType != "chat" && apiType != "responses" {
		apiType = defaultAPI
	}

	defaultModel := preset.DefaultModel
	if sameProvider && strings.TrimSpace(a.profile.Model) != "" {
		defaultModel = a.profile.Model
	}
	modelName, canceled, err := a.term.ReadLine(i18n.T(a.lang, "connect_model")+": ", defaultModel, false)
	if err != nil {
		fmt.Fprintln(a.stdout, err.Error())
		return
	}
	if canceled {
		return
	}
	modelName = strings.TrimSpace(modelName)
	if modelName == "" {
		modelName = defaultModel
	}

	apiKey, canceled, err := a.term.ReadLine(i18n.T(a.lang, "connect_api_key")+": ", "", true)
	if err != nil {
		fmt.Fprintln(a.stdout, err.Error())
		return
	}
	if canceled {
		return
	}
	apiKey = strings.TrimSpace(apiKey)
	if apiKey != "" {
		if err := config.SaveAPIKey(name, apiKey); err != nil {
			fmt.Fprintf(a.stderr, "warning: save API key: %v\n", err)
		}
	}

	p := config.Profile{
		Name:      name,
		Provider:  preset.ID,
		BaseURL:   baseURL,
		Model:     modelName,
		API:       apiType,
		APIKeyEnv: preset.DefaultKeyEnv,
	}
	if pf, err := config.LoadProfiles(); err == nil {
		pf.UpsertProfile(p)
		if err := config.SaveProfiles(pf); err != nil {
			fmt.Fprintf(a.stderr, "warning: save profiles: %v\n", err)
		}
	} else {
		fmt.Fprintf(a.stderr, "warning: load profiles: %v\n", err)
	}

	resolvedKey := apiKey
	if resolvedKey == "" {
		resolvedKey = config.ResolveAPIKey(p)
	}
	if resolvedKey == "" {
		resolvedKey = strings.TrimSpace(os.Getenv("LYONEX_API_KEY"))
	}
	a.profile = p
	a.client = model.NewClient(p.BaseURL, resolvedKey, p.API, a.lang)
	a.engine.SetClient(a.client)
	a.engine.SetModel(p.Model)
	fmt.Fprintln(a.stdout, i18n.T(a.lang, "connect_saved", p.Name, p.BaseURL, p.Model))
}

func (a *app) cmdModels(arg string) {
	if strings.TrimSpace(arg) != "" {
		a.applyModel(arg)
		return
	}
	client := a.engine.CurrentClient()
	if client == nil {
		fmt.Fprintln(a.stdout, i18n.T(a.lang, "no_model_hint"))
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	a.signals.setCancel(cancel)
	if a.signals.isTerminated() {
		a.signals.clearCancel()
		cancel()
		return
	}
	fmt.Fprintln(a.stdout, i18n.T(a.lang, "models_fetching"))
	models, err := client.ListModels(ctx)
	cancelled := ctx.Err() == context.Canceled || errors.Is(err, context.Canceled)
	a.signals.clearCancel()
	cancel()

	if a.signals.isTerminated() {
		return
	}
	if cancelled {
		fmt.Fprintln(a.stdout, i18n.T(a.lang, "cancelled"))
		return
	}

	if err == nil && len(models) > 0 {
		items := make([]ui.SelectItem, 0, len(models)+1)
		current := a.engine.CurrentModel()
		if current == "" {
			current = a.profile.Model
		}
		for _, m := range models {
			items = append(items, ui.SelectItem{
				Label:       m.ID,
				Description: m.OwnedBy,
				Value:       m.ID,
				Selected:    m.ID == current,
			})
		}
		items = append(items, ui.SelectItem{
			Label: i18n.T(a.lang, "question_custom"),
			Value: "__custom__",
		})
		_, item, canceled, selErr := a.term.SelectOne(i18n.T(a.lang, "models_title"), items, true)
		if selErr != nil {
			fmt.Fprintln(a.stdout, selErr.Error())
			return
		}
		if canceled {
			return
		}
		if item.Value == "__custom__" {
			a.promptCustomModel()
			return
		}
		a.applyModel(item.Value)
		return
	}

	reason := "no models returned"
	if err != nil {
		reason = err.Error()
	}
	fmt.Fprintln(a.stdout, i18n.T(a.lang, "models_fallback", reason))

	items := a.fallbackModelItems()
	items = append(items, ui.SelectItem{
		Label: i18n.T(a.lang, "question_custom"),
		Value: "__custom__",
	})
	_, item, canceled, selErr := a.term.SelectOne(i18n.T(a.lang, "models_title"), items, true)
	if selErr != nil {
		fmt.Fprintln(a.stdout, selErr.Error())
		return
	}
	if canceled {
		return
	}
	if item.Value == "__custom__" {
		a.promptCustomModel()
		return
	}
	a.applyModel(item.Value)
}

func (a *app) promptCustomModel() {
	value, lineCanceled, lineErr := a.term.ReadLine(i18n.T(a.lang, "models_manual_prompt")+": ", a.engine.CurrentModel(), false)
	if lineErr != nil {
		fmt.Fprintln(a.stdout, lineErr.Error())
		return
	}
	if lineCanceled {
		return
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return
	}
	a.applyModel(value)
}

func (a *app) fallbackModelItems() []ui.SelectItem {
	seen := make(map[string]struct{})
	var items []ui.SelectItem
	add := func(id, desc string, selected bool) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		items = append(items, ui.SelectItem{Label: id, Description: desc, Value: id, Selected: selected})
	}
	current := a.engine.CurrentModel()
	if current == "" {
		current = a.profile.Model
	}
	add(current, a.profile.Provider, true)
	for _, p := range config.BuiltinProviders() {
		if strings.EqualFold(p.ID, a.profile.Provider) {
			add(p.DefaultModel, p.DisplayName, len(items) == 0)
			break
		}
	}
	if len(items) == 0 {
		for _, p := range config.BuiltinProviders() {
			add(p.DefaultModel, p.DisplayName, len(items) == 0)
		}
	}
	return items
}

func (a *app) applyModel(newModel string) {
	newModel = strings.TrimSpace(newModel)
	if newModel == "" {
		return
	}
	// Live switch: the engine picks the new model up before its next request.
	// Messages, tasks and the session id stay as they are.
	a.engine.SetModel(newModel)
	a.profile.Model = newModel
	if pf, err := config.LoadProfiles(); err == nil {
		updated := false
		if len(pf.Profiles) > 0 {
			active := pf.Active
			if active == "" {
				active = pf.Profiles[0].Name
			}
			for i := range pf.Profiles {
				if pf.Profiles[i].Name == active || (a.profile.Name != "" && pf.Profiles[i].Name == a.profile.Name) {
					pf.Profiles[i].Model = newModel
					pf.Active = pf.Profiles[i].Name
					updated = true
					break
				}
			}
		}
		if !updated && strings.TrimSpace(a.profile.BaseURL) != "" {
			p := a.profile
			if strings.TrimSpace(p.Name) == "" {
				if strings.TrimSpace(p.Provider) != "" {
					p.Name = p.Provider
				} else {
					p.Name = "default"
				}
			}
			if strings.TrimSpace(p.Provider) == "" {
				p.Provider = "custom"
			}
			pf.UpsertProfile(p)
			a.profile = p
			updated = true
		}
		if updated {
			if serr := config.SaveProfiles(pf); serr != nil {
				fmt.Fprintf(a.stderr, "warning: save profiles: %v\n", serr)
			}
		}
	}
	if a.store != nil && strings.TrimSpace(a.engine.SessionID) != "" {
		if err := a.store.UpdateModel(a.engine.SessionID, newModel); err != nil && !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(a.stderr, "warning: update session model: %v\n", err)
		}
	}
	fmt.Fprintln(a.stdout, i18n.T(a.lang, "models_switched", newModel))
}

func (a *app) cmdNew() {
	meta, err := a.store.Create(a.workspace, a.engine.CurrentModel(), "")
	if err != nil {
		fmt.Fprintf(a.stdout, "Failed to create session: %v\n", err)
		return
	}
	a.engine.SessionID = meta.ID
	a.engine.Messages = nil
	a.engine.TotalUsage = model.Usage{}
	a.undoStack, a.redoStack = nil, nil
	a.engine.Todos = tools.NewTodoStore()
	fmt.Fprintln(a.stdout, i18n.T(a.lang, "session_created", meta.ID))
}

func (a *app) cmdSessions() {
	list, err := a.store.List()
	if err != nil {
		fmt.Fprintf(a.stdout, "Failed to list sessions: %v\n", err)
		return
	}
	if len(list) == 0 {
		fmt.Fprintln(a.stdout, i18n.T(a.lang, "no_sessions"))
		return
	}
	fmt.Fprintln(a.stdout, i18n.T(a.lang, "sessions_title"))
	for _, m := range list {
		title := strings.TrimSpace(m.Title)
		if title == "" {
			title = "(untitled)"
		}
		marker := " "
		if m.ID == a.engine.SessionID {
			marker = "*"
		}
		fmt.Fprintf(a.stdout, "%s %s  %s  [%s]  %d msgs\n", marker, m.ID, title, m.Model, m.MessageCount)
	}
}

func (a *app) cmdResume(arg string) {
	var meta *store.SessionMeta
	if strings.TrimSpace(arg) != "" {
		m, err := a.store.Get(strings.TrimSpace(arg))
		if err != nil {
			fmt.Fprintf(a.stdout, "Failed to resume session %q: %v\n", arg, err)
			return
		}
		meta = m
	} else {
		list, err := a.store.List()
		if err != nil {
			fmt.Fprintf(a.stdout, "Failed to list sessions: %v\n", err)
			return
		}
		if len(list) == 0 {
			fmt.Fprintln(a.stdout, i18n.T(a.lang, "no_sessions"))
			return
		}
		items := make([]ui.SelectItem, 0, len(list))
		for _, m := range list {
			items = append(items, ui.SelectItem{
				Label:       m.ID,
				Description: fmt.Sprintf("%s · %s · %d msgs", m.Title, m.Model, m.MessageCount),
				Value:       m.ID,
				Selected:    m.ID == a.engine.SessionID,
			})
		}
		_, item, canceled, err := a.term.SelectOne(i18n.T(a.lang, "resume_title"), items, true)
		if err != nil {
			fmt.Fprintln(a.stdout, err.Error())
			return
		}
		if canceled {
			return
		}
		m, err := a.store.Get(item.Value)
		if err != nil {
			fmt.Fprintf(a.stdout, "Failed to resume session %q: %v\n", item.Value, err)
			return
		}
		meta = m
	}

	msgs, recovered, err := a.store.RecoverWAL(meta.ID)
	if err != nil {
		fmt.Fprintf(a.stdout, "Failed to load session %q: %v\n", meta.ID, err)
		return
	}
	if len(recovered) > 0 {
		fmt.Fprintf(a.stdout, "Recovered %d interrupted tool WAL record(s) for session %s.\n", len(recovered), meta.ID)
	}
	a.engine.SessionID = meta.ID
	a.engine.Messages = msgs
	a.engine.TotalUsage = model.Usage{}
	a.undoStack, a.redoStack = nil, nil
	if strings.TrimSpace(a.engine.CurrentModel()) == "" && strings.TrimSpace(meta.Model) != "" {
		a.engine.SetModel(meta.Model)
	}
	fmt.Fprintln(a.stdout, i18n.T(a.lang, "session_resumed", meta.ID, len(msgs)))
}

func (a *app) cmdCompact() bool {
	turnCtx, cancel := context.WithCancel(context.Background())
	a.signals.setCancel(cancel)
	before, after, err := a.engine.Compact(turnCtx)
	cancelled := turnCtx.Err() != nil || errors.Is(err, context.Canceled)
	a.signals.clearCancel()
	cancel()

	if a.signals.isTerminated() {
		return true
	}
	if cancelled {
		fmt.Fprintln(a.stdout, i18n.T(a.lang, "cancelled"))
		return false
	}
	if err != nil {
		fmt.Fprintf(a.stdout, "Failed to compact session: %v\n", err)
		return false
	}
	if before == after {
		fmt.Fprintln(a.stdout, i18n.T(a.lang, "compact_nothing"))
		return false
	}
	fmt.Fprintln(a.stdout, i18n.T(a.lang, "session_compacted", before, after))
	return false
}

func (a *app) cmdDiff() {
	if _, err := runGit(a.workspace, "rev-parse", "--is-inside-work-tree"); err != nil {
		fmt.Fprintln(a.stdout, i18n.T(a.lang, "diff_no_git"))
		return
	}
	status, _ := runGit(a.workspace, "status", "-s")
	stat, statErr := runGit(a.workspace, "diff", "HEAD", "--stat")
	if statErr != nil {
		stat, _ = runGit(a.workspace, "diff", "--stat")
	}
	diffOut, diffErr := runGit(a.workspace, "diff", "HEAD")
	if diffErr != nil {
		diffOut, _ = runGit(a.workspace, "diff")
	}
	status = strings.TrimRight(status, "\n")
	stat = strings.TrimRight(stat, "\n")
	diffOut = strings.TrimRight(diffOut, "\n")
	if strings.TrimSpace(status) == "" && strings.TrimSpace(stat) == "" && strings.TrimSpace(diffOut) == "" {
		fmt.Fprintln(a.stdout, i18n.T(a.lang, "diff_title"))
		fmt.Fprintln(a.stdout, i18n.T(a.lang, "diff_empty"))
		return
	}
	fmt.Fprintln(a.stdout, i18n.T(a.lang, "diff_title"))
	if status != "" {
		fmt.Fprintln(a.stdout, status)
	}
	if stat != "" {
		fmt.Fprintln(a.stdout, stat)
	}
	if diffOut != "" {
		const maxDiffBytes = 8192
		if len(diffOut) > maxDiffBytes {
			cut := maxDiffBytes
			for cut > 0 && !utf8.RuneStart(diffOut[cut]) {
				cut--
			}
			diffOut = diffOut[:cut] + "\n...[diff truncated]"
		}
		fmt.Fprintln(a.stdout, diffOut)
	}
}

func runGit(workspace string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	fullArgs := append([]string{"-C", workspace}, args...)
	out, err := exec.CommandContext(ctx, "git", fullArgs...).Output()
	return string(out), err
}

func (a *app) cmdCD(arg string) {
	target := strings.TrimSpace(arg)
	if target == "" {
		val, canceled, err := a.term.ReadLine("Directory: ", a.workspace, false)
		if err != nil {
			fmt.Fprintln(a.stdout, err.Error())
			return
		}
		if canceled {
			return
		}
		target = strings.TrimSpace(val)
	}
	if target == "" {
		return
	}
	if target == "~" || strings.HasPrefix(target, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			if target == "~" {
				target = home
			} else {
				target = filepath.Join(home, target[2:])
			}
		}
	} else if !filepath.IsAbs(target) {
		target = filepath.Join(a.workspace, target)
	}
	newWS, err := resolveWorkspace(target)
	if err != nil {
		fmt.Fprintln(a.stdout, err.Error())
		return
	}
	if err := a.perms.ReloadWorkspace(newWS); err != nil {
		fmt.Fprintf(a.stdout, "Failed to reload project permissions: %v\n", err)
		return
	}
	if a.workspace != newWS {
		a.undoStack, a.redoStack = nil, nil
	}
	a.workspace = newWS
	a.engine.Workspace = newWS
	if err := a.reloadLocal(); err != nil {
		fmt.Fprintf(a.stderr, "warning: %v\n", err)
	}
	fmt.Fprintln(a.stdout, i18n.T(a.lang, "cd_switched", newWS))
}

func (a *app) cmdTasks(arg string) {
	fields := strings.Fields(arg)
	if len(fields) >= 1 {
		switch fields[0] {
		case "kill":
			if len(fields) < 2 {
				fmt.Fprintln(a.stdout, "Usage: /tasks kill <task_id>")
				return
			}
			if err := a.tasks.Kill(fields[1]); err != nil {
				fmt.Fprintln(a.stdout, err.Error())
				return
			}
			fmt.Fprintf(a.stdout, "killed %s\n", fields[1])
			return
		case "status":
			if len(fields) < 2 {
				fmt.Fprintln(a.stdout, "Usage: /tasks status <task_id>")
				return
			}
			snap, err := a.tasks.Status(fields[1])
			if err != nil {
				fmt.Fprintln(a.stdout, err.Error())
				return
			}
			fmt.Fprintf(a.stdout, "%s [%s] exit=%d pid=%d cmd=%q\n", snap.ID, snap.Status, snap.ExitCode, snap.PID, snap.Command)
			if out := strings.TrimSpace(snap.Output); out != "" {
				fmt.Fprintln(a.stdout, out)
			}
			return
		}
	}
	list := a.tasks.List()
	if len(list) == 0 {
		fmt.Fprintln(a.stdout, i18n.T(a.lang, "no_tasks"))
		return
	}
	fmt.Fprintln(a.stdout, i18n.T(a.lang, "tasks_title"))
	for _, snap := range list {
		fmt.Fprintf(a.stdout, "  %s [%s] pid=%d exit=%d cmd=%q\n", snap.ID, snap.Status, snap.PID, snap.ExitCode, snap.Command)
	}
	if a.term == nil || !a.term.TTY() {
		return
	}
	items := make([]ui.SelectItem, 0, len(list)+1)
	for _, snap := range list {
		items = append(items, ui.SelectItem{
			Label:       fmt.Sprintf("%s [%s]", snap.ID, snap.Status),
			Description: fmt.Sprintf("pid=%d %s", snap.PID, snap.Command),
			Value:       snap.ID,
		})
	}
	items = append(items, ui.SelectItem{Label: "Done", Value: "__done__"})
	_, sel, canceled, err := a.term.SelectOne(i18n.T(a.lang, "tasks_title"), items, false)
	if err != nil || canceled || sel.Value == "__done__" {
		return
	}
	snap, err := a.tasks.Status(sel.Value)
	if err != nil {
		fmt.Fprintln(a.stdout, err.Error())
		return
	}
	fmt.Fprintf(a.stdout, "%s [%s] exit=%d pid=%d cmd=%q\n", snap.ID, snap.Status, snap.ExitCode, snap.PID, snap.Command)
	if out := strings.TrimSpace(snap.Output); out != "" {
		fmt.Fprintln(a.stdout, out)
	}
	if snap.Status == tools.TaskRunning {
		actions := []ui.SelectItem{
			{Label: "Kill task", Value: "kill"},
			{Label: "Back", Value: "back"},
		}
		_, act, actCanceled, actErr := a.term.SelectOne(snap.ID, actions, false)
		if actErr == nil && !actCanceled && act.Value == "kill" {
			if kerr := a.tasks.Kill(snap.ID); kerr != nil {
				fmt.Fprintln(a.stdout, kerr.Error())
			} else {
				fmt.Fprintf(a.stdout, "killed %s\n", snap.ID)
			}
		}
	}
}

func (a *app) cmdSkills() {
	fmt.Fprintln(a.stdout, i18n.T(a.lang, "skills_title"))
	if len(a.skills) == 0 {
		fmt.Fprintln(a.stdout, i18n.T(a.lang, "no_skills"))
		return
	}
	for _, skill := range a.skills {
		line := "  " + skill.Name
		if skill.Scope != "" {
			line += " [" + skill.Scope + "]"
		}
		if skill.Description != "" {
			line += " — " + skill.Description
		}
		if skill.Path != "" {
			line += " (" + skill.Path + ")"
		}
		fmt.Fprintln(a.stdout, line)
	}
}

func (a *app) cmdClear() {
	fmt.Fprint(a.stdout, "\x1b[H\x1b[2J")
	fmt.Fprint(a.stdout, ui.RenderBanner(a.bannerInfo(), a.term.Color()))
}

func (a *app) cmdStatus() {
	fmt.Fprintln(a.stdout, i18n.T(a.lang, "status_title"))
	fmt.Fprintf(a.stdout, "  Version: %s\n", Version)
	provider := strings.TrimSpace(a.profile.Provider)
	if provider == "" {
		provider = "(none)"
	}
	fmt.Fprintf(a.stdout, "  Provider: %s\n", provider)
	fmt.Fprintf(a.stdout, "  Model: %s\n", a.engine.CurrentModel())
	apiMode := strings.TrimSpace(a.profile.API)
	if apiMode == "" {
		apiMode = "chat"
	}
	fmt.Fprintf(a.stdout, "  API: %s\n", apiMode)
	if strings.TrimSpace(a.profile.BaseURL) != "" {
		fmt.Fprintf(a.stdout, "  Base URL: %s\n", a.profile.BaseURL)
	}
	fmt.Fprintf(a.stdout, "  Workspace: %s\n", a.workspace)
	if a.perms.IsTrusted() {
		fmt.Fprintln(a.stdout, "  Trust: trusted")
	} else {
		fmt.Fprintln(a.stdout, "  Trust: untrusted")
	}
	fmt.Fprintf(a.stdout, "  Mode: %s\n", a.perms.EffectiveMode())
	pre, post := a.hooks.Rules()
	fmt.Fprintf(a.stdout, "  Sandbox: %s\n  Hooks: %d pre_tool, %d post_tool\n  Agents: %d\n", a.perms.EffectiveSandbox(), len(pre), len(post), len(a.agents))
	summary := a.perms.EffectiveSummary()
	permParts := make([]string, 0, len(permissions.AllCapabilities))
	for _, cap := range permissions.AllCapabilities {
		permParts = append(permParts, fmt.Sprintf("%s=%s", cap, summary[cap]))
	}
	fmt.Fprintf(a.stdout, "  Permissions: %s\n", strings.Join(permParts, " "))
	fmt.Fprintf(a.stdout, "  Language: %s\n", a.lang)
	fmt.Fprintf(a.stdout, "  Session: %s (%d messages)\n", a.engine.SessionID, len(a.engine.Messages))
	fmt.Fprintf(a.stdout, "  Tokens: %d prompt, %d completion, %d total\n",
		a.engine.TotalUsage.PromptTokens, a.engine.TotalUsage.CompletionTokens, a.engine.TotalUsage.TotalTokens)
	fmt.Fprintf(a.stdout, "  Skills: %d\n", len(a.skills))
	if a.mcp == nil || len(a.mcp.ServerStatuses()) == 0 {
		fmt.Fprintf(a.stdout, "  MCP: %s\n", i18n.T(a.lang, "no_mcp"))
	} else {
		fmt.Fprintln(a.stdout, "  "+i18n.T(a.lang, "mcp_title")+":")
		for _, status := range a.mcp.ServerStatuses() {
			state := "disconnected"
			if status.Disabled {
				state = "disabled"
			} else if status.Connected {
				state = fmt.Sprintf("connected (%d tools)", status.ToolCount)
				if status.Transport != "" {
					state += " [" + status.Transport + "]"
				}
			} else if status.Error != "" {
				state = "error: " + status.Error
			}
			fmt.Fprintf(a.stdout, "    %s: %s\n", status.Name, state)
		}
	}
}
